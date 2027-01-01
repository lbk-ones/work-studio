import { assistantDraft } from './assistant.ts'
import type { AssistantAction } from './assistantScenes.ts'
import { highlightTree } from '@lezer/highlight'
import { parserFor } from './sqlCompletion.ts'
import { sqlHighlightStyle } from './sqlHighlight.ts'

export type ReplyPart = { text: string; code: boolean; language?: string }
const sqlFence = /^(?:sql|mysql|postgres(?:ql)?|sqlite|mssql|tsql|plsql|clickhouse|doris|hive|oracle|mariadb)?$/i

// Reuse the editor grammar and colors without mounting an editor per reply.
// Bound both parsing cost and the number of spans in long conversations.
export function assistantTokens(part: ReplyPart, engine: string) {
  const tokens: { text: string; style?: string }[] = []
  if (!part.code || part.text.length > 8192 || !sqlFence.test(part.language || '')) return tokens
  let offset = 0
  const tree = parserFor(engine).language.parser.parse(part.text)
  highlightTree(tree, sqlHighlightStyle, (from, to, style) => {
    if (tokens.length >= 256) return
    if (offset < from) tokens.push({ text: part.text.slice(offset, from) })
    tokens.push({ text: part.text.slice(from, to), style })
    offset = to
  })
  if (tokens.length >= 256) return []
  if (offset < part.text.length) tokens.push({ text: part.text.slice(offset) })
  return tokens
}

// Deliberately parse only fenced code, without interpreting HTML, links,
// external media or inline scripts. Bound the number of DOM blocks per reply.
export function assistantReply(text: string, action: AssistantAction, engine: string) {
  const plain = (content: string): ReplyPart => ({ text: content, code: false })
  const parts: ReplyPart[] = []
  let start = 0, code = -1, language = '', fences = 0
  const fence = /^[ \t]*```([\w-]*)[ \t]*\r?$/gm
  let match
  while ((match = fence.exec(text)) !== null) {
    if (++fences > 32) return { parts: [plain(text)], draft: '' }
    if (code === -1) {
      const before = text.slice(start, match.index).trim()
      if (before) parts.push(plain(before))
      code = fence.lastIndex
      language = match[1]
    } else {
      if (match[1]) return { parts: [plain(text)], draft: '' }
      parts.push({ text: text.slice(code, match.index).trim(), code: true, language })
      start = fence.lastIndex
      code = -1
    }
  }
  if (code !== -1) return { parts: [plain(text)], draft: '' }
  if (!fences) {
    const draft = assistantDraft(text, action, engine)
    const isSQL = action !== 'explain' && (!!draft || /^(?:SELECT|WITH|CREATE TABLE)\b/i.test(text.trim()))
    return { parts: [isSQL ? { text, code: true, language: 'sql' } : plain(text)], draft }
  }
  const after = text.slice(start).trim()
  if (after) parts.push(plain(after))
  const blocks = parts.filter(part => part.code)
  const draft = action === 'explain' ? assistantDraft(text, action, engine) :
    blocks.length === 1 && sqlFence.test(blocks[0].language || '') ? assistantDraft(blocks[0].text, action, engine) : ''
  return { parts, draft }
}
