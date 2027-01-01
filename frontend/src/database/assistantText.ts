type Fragment = { text: string; kind?: 'strong' | 'code' }
type Block = { kind: 'paragraph' | 'heading'; fragments: Fragment[] } |
  { kind: 'table'; headers: string[]; rows: string[][] }

function fragments(text: string): Fragment[] {
  const result: Fragment[] = []
  const markup = /`([^`\r\n]{1,240})`|\*\*([^*\r\n]{1,240})\*\*/g
  let start = 0
  for (const match of text.matchAll(markup)) {
    if (result.length >= 96) break
    if (match.index > start) result.push({ text: text.slice(start, match.index) })
    result.push({ text: match[1] ?? match[2], kind: match[1] ? 'code' : 'strong' })
    start = match.index + match[0].length
  }
  if (start < text.length) result.push({ text: text.slice(start) })
  return result
}
function cells(line: string | undefined) {
  if (!line?.includes('|') || line.includes('\\|')) return []
  const values = line.trim().replace(/^\||\|$/g, '').split('|', 13)
  return values.length > 12 ? [] : values.map(value => value.trim())
}
const label = (value: string) => value.replace(/^`([^`]+)`$|^\*\*([^*]+)\*\*$/, '$1$2')

// A small presentation-only subset. Model output can only become Vue text
// nodes, never HTML, a URL, a style, an event handler or a component name.
export function assistantText(text: string): Block[] {
  const plain: Block[] = [{ kind: 'paragraph', fragments: [{ text }] }]
  const lines = text.split(/\r\n?|\n/, 1025)
  if (lines.length > 1024) return plain
  const blocks: Block[] = []
  let paragraph: string[] = [], nodes = 0
  function flush() {
    if (!paragraph.length) return
    const content = fragments(paragraph.join('\n'))
    blocks.push({ kind: 'paragraph', fragments: content })
    nodes += content.length
    paragraph = []
  }
  for (let i = 0; i < lines.length; i++) {
    if (nodes > 400 || blocks.length > 100) return plain
    const line = lines[i]
    if (!line.trim()) { flush(); continue }
    const heading = /^#{1,6}\s+(.+)$/.exec(line)
    if (heading) {
      flush()
      const content = fragments(heading[1])
      nodes += content.length
      blocks.push({ kind: 'heading', fragments: content })
      continue
    }
    const divider = cells(lines[i + 1])
    if (divider.length > 1 && divider.every(cell => /^:?-{2,}:?$/.test(cell))) {
      const headers = cells(line)
      if (headers.length === divider.length) {
        flush()
        const rows: string[][] = []
        i++
        nodes += headers.length
        while (i + 1 < lines.length) {
          const row = cells(lines[i + 1])
          if (row.length !== headers.length) break
          if ((nodes += row.length) > 400) return plain
          rows.push(row.map(label))
          i++
        }
        blocks.push({ kind: 'table', headers: headers.map(label), rows })
        continue
      }
    }
    paragraph.push(line.replace(/^(\s*)[-*]\s+/, '$1• '))
  }
  flush()
  return nodes > 400 ? plain : blocks
}
