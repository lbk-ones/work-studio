import type { DatabaseAssistantInput, DatabaseAssistantTable } from '../../bindings/work-studio/internal/studio/models'
import type { AssistantAction } from './assistantScenes.ts'
import type { Column, DBObject } from './api'
import { dialect } from './engineTemplate.ts'
import { splitSQL } from './sqlScript.ts'

export const assistantFieldLimit = 1024
export type AssistantField = { name: string; type: string; include: boolean; includeType: boolean }
export type AssistantPick = { table: DBObject; fields?: AssistantField[]; filter: string; page?: number; skipped?: number; error?: string; restored?: boolean }
export type AssistantComposerState = {
  revision: string; threadId: string; version: string; action: AssistantAction; question: string; followup?: string
  sql: string; masked: boolean; useDialect: boolean; tables: DatabaseAssistantTable[] | null
}
export const assistantName = (value: string) => /^[\p{L}_][\p{L}\p{M}\p{N}_$]{0,127}$/u.test(value)
export const encodedSize = (value: string) => new TextEncoder().encode(value).length
// Keep the same closed set as the request validator. Never include literal type arguments.
const typeName = /^(?:bit|bool(?:ean)?|tinyint|smallint|mediumint|int(?:eger|2|4)?|u?int(?:8|16|32|64|128|256)|bigint|largeint|serial|bigserial|decimal(?:v[23]|32|64|128|256)?|dec|numeric|number|money|float(?:4|8|32|64)?|binary_(?:float|double)|real|double(?: precision)?|date(?:v2|32)?|time(?:tz)?|datetime(?:2|64|v2| year to second)?|timestamp(?:tz)?|interval|year|uuid|jsonb?|xml|bytea?|raw|binary|varbinary|(?:tiny|medium|long)?(?:text|blob)|n?clob|n?char(?:acter)?(?: varying)?|n?varchar2?|(?:fixed)?string|inet|cidr|uniqueidentifier)(?:\([0-9]{1,6}(?:, ?[0-9]{1,6})?\))?(?: unsigned| with(?:out)? time zone)?(?:\[\])?$/i
const wrappedType = /^(?:Nullable|LowCardinality|Array)\((.+)\)$/i
function canIncludeType(type: string) {
  if (!type || type.length > 80) return false
  return typeName.test(wrappedType.exec(type)?.[1] ?? type)
}
const hidden = /[\p{Cf}\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f\u2028\u2029\ufffd]/u
const dollarQuote = /\$(?:[\p{L}_][\p{L}\p{N}_]*)?\$/uy
const largeNumber = /(?:0x[0-9a-f]+|\d{6,})/iy
const alternativeQuote = /n?q'/iy
const pairedDelimiters: Record<string, string> = { '[': ']', '(': ')', '{': '}', '<': '>' }

// This is deliberately conservative across dialects. Quoted identifiers may
// also become placeholders. Never copy the full document on an empty range.
export function scrubAssistantSQL(input: string | null) {
  const blocked = { text: '', masked: false, problem: '选区含不明确的引号、注释、隐藏字符或反斜杠，请先手动脱敏再选择。' }
  if (input == null || encodedSize(input) > 24 * 1024)
    return { ...blocked, problem: '请只选择一段不超过 24 KiB 的 SQL。' }
  if (!input.trim()) return { ...blocked, problem: '解释或优化前，请先在 SQL 编辑器选中一段文本。' }
  if (hidden.test(input) || input.includes('\\')) return blocked
  let text = '', i = 0
  while (i < input.length) {
    const ch = input[i]
    if (ch === '#' || input.startsWith('--', i)) {
      while (i < input.length && input[i] !== '\r' && input[i] !== '\n') i++
      text += ' '
      continue
    }
    if (input.startsWith('/*', i)) {
      i += 2
      let depth = 1
      while (i < input.length && depth) {
        if (input.startsWith('/*', i)) { depth++; i += 2 }
        else if (input.startsWith('*/', i)) { depth--; i += 2 }
        else i++
      }
      if (depth) return blocked
      text += ' '
      continue
    }
    if (input.startsWith('*/', i)) return blocked
    // Q and NQ literals allow *unescaped* apostrophes inside. Splitting
    // those as ordinary SQL strings would leave the middle of a value visible.
    if (ch === 'q' || ch === 'Q' || ch === 'n' || ch === 'N') {
      alternativeQuote.lastIndex = i
      if (alternativeQuote.test(input)) {
        const start = alternativeQuote.lastIndex
        const point = input.codePointAt(start)
        if (point == null) return blocked
        const open = String.fromCodePoint(point)
        if (/[\s']/u.test(open)) return blocked
        const close = (pairedDelimiters[open] ?? open) + "'"
        const end = input.indexOf(close, start + open.length)
        if (end < 0) return blocked
        i = end + close.length
        text += '?'
        continue
      }
    }
    if (ch === "'" || ch === '"' || ch === '\x60') {
      const start = i++
      while (i < input.length) {
        if (input[i] !== ch) { i++; continue }
        if (input[i + 1] !== ch) break
        i += 2
      }
      if (i >= input.length) return blocked
      const simple = ch === '\x60' && assistantName(input.slice(start + 1, i))
      i++
      text += simple ? input.slice(start, i) : '?'
      continue
    }
    if (ch === '$') {
      dollarQuote.lastIndex = i
      const marker = dollarQuote.exec(input)?.[0]
      if (marker) {
        const end = input.indexOf(marker, i + marker.length)
        if (end < 0) return blocked
        i = end + marker.length
        text += '?'
        continue
      }
    }
    if (ch >= '0' && ch <= '9' && !/[\p{L}\p{N}_]/u.test(input[i - 1] || '')) {
      largeNumber.lastIndex = i
      if (largeNumber.exec(input)) {
        i = largeNumber.lastIndex
        text += '?'
        continue
      }
    }
    text += ch
    i++
  }
  if (!text.trim()) return { ...blocked, problem: '选区内没有可用 SQL。' }
  return { text, masked: text !== input, problem: '' }
}

// No defaults, comments, metadata extras or driver result objects cross
// the boundary, even if a later API starts returning additional properties.
export function assistantFields(columns: Column[]) {
  const seen = new Set<string>()
  const fields: AssistantField[] = []
  for (const { name, type } of columns) {
    if (!name || !assistantName(name) || seen.has(name)) continue
    seen.add(name)
    const safeType = canIncludeType(type) ? type : ''
    fields.push({ name, type: safeType, include: true, includeType: !!safeType })
  }
  return fields
}

export function restoredPicks(tables: DatabaseAssistantTable[] | null): AssistantPick[] {
  return (tables ?? []).map(item => ({
    table: { name: item.name, type: 'TABLE', catalog: '', schema: '', comment: '' },
    fields: (item.columns ?? []).map(col => ({ name: col.name, type: col.type || '', include: true, includeType: !!col.type })),
    filter: '', page: 1, restored: true,
  }))
}

export function assistantInput(revision: string, action: AssistantAction, question: string, sql: string, dialect: string, picks: AssistantPick[]): DatabaseAssistantInput {
  return {
    revision, action, dialect, question, sql,
    tables: picks.map(item => ({
      name: item.table.name,
      columns: (item.fields || []).filter(f => f.include)
        .map(f => f.includeType && f.type ? { name: f.name, type: f.type } : { name: f.name }),
    })),
  }
}

const tableOption = /^(?:ENGINE|DEFAULT|CHARACTER|CHARSET|COLLATE|COMMENT|AUTO_INCREMENT|TABLESPACE|IN|ON|USING|WITH|WITHOUT|STRICT|PARTITION|PARTITIONED|CLUSTERED|DISTRIBUTED|DUPLICATE|UNIQUE|PRIMARY|AGGREGATE|ORDER|PROPERTIES|STORED|ROW|ORGANIZE)$/
const extraCommand = /^(?:CREATE|ALTER|DROP|DELETE|UPDATE|INSERT|TRUNCATE|MERGE|REPLACE|EXEC|EXECUTE|CALL|GRANT|REVOKE|COPY|LOAD|USE|GO|LOCATION|\))$/

// Only offer a column-based CREATE TABLE for manual review. Use the editor's
// tokenizer so quoted names, inline column comments and nested types work.
function tableDraft(sql: string, engine: string) {
  if (!/^CREATE\s+TABLE\s+/i.test(sql) || sql.includes('\\')) return ''
  const tokens: NonNullable<Parameters<typeof splitSQL>[2]> = []
  const statements = splitSQL(sql, dialect(engine).language, tokens)
  if (statements.length !== 1 || statements[0].unsafeReplay || statements[0].verb !== 'CREATE') return ''
  let i = 2
  if (tokens[i]?.word === 'IF') {
    if (tokens[i + 1]?.word !== 'NOT' || tokens[i + 2]?.word !== 'EXISTS') return ''
    i += 3
  }
  if (!tokens[i++]?.name) return ''
  while (tokens[i]?.word === '.') {
    if (!tokens[i + 1]?.name) return ''
    i += 2
  }
  if (tokens[i]?.word !== '(' || !tokens[i + 1]?.name) return ''
  let closed = false
  for (i++; i < tokens.length; i++) {
    const { word, depth } = tokens[i]
    if (word === ')' && depth === 1 && !closed) {
      closed = true
      // Permit table options such as ENGINE=... and DISTRIBUTED BY, but
      // leave trailing explanations and unrecognized syntax in the preview.
      const option = tokens[i + 1]
      if (option && !tableOption.test(option.word)) return ''
    }
    if (word === 'SELECT' || word === 'EXTERNAL' ||
      (word === 'LIKE' && depth === 1 && ['(', ','].includes(tokens[i - 1].word))) return ''
    // Some engines accept a second command without a semicolon. ON DELETE
    // and ON UPDATE inside a foreign key definition remain valid.
    if (depth) continue
    if (extraCommand.test(word) || (word === 'SET' && tokens[i - 1].word !== 'CHARACTER') ||
      (word === 'AS' && tokens[i - 1].word !== 'STORED')) return ''
  }
  return closed ? sql : ''
}

export function assistantDraft(text: string, action: AssistantAction, engine: string) {
  if (!text.trim() || encodedSize(text) > 64 * 1024 || hidden.test(text)) return ''
  if (action === 'explain') return text.split(/\r\n?|\n/).map(line => '-- ' + line).join('\n')
  const sql = text.trim()
  if (/(?:--|\/\*|\*\/|#|\x60\x60\x60|:\/\/)/.test(sql)) return ''
  if (/\b(?:pg_read_(?:binary_)?file|pg_ls_dir|load_file|dblink|openrowset|opendatasource|pg_sleep|sleep|benchmark|read_csv|read_parquet|http_get|url|remote|file)\s*\(/i.test(sql)) return ''
  if (action === 'create_table' || (action === 'chat' && /^CREATE\s+TABLE\s+/i.test(sql))) return tableDraft(sql, engine)
  if (!/^(SELECT|WITH)\b/i.test(sql)) return ''
  const statements = splitSQL(sql, dialect(engine).language)
  if (statements.length !== 1 || statements[0].write || statements[0].unsafeReplay || statements[0].sideEffect) return ''
  return sql
}

// Never echo a native bridge exception that may contain arguments, model
// headers, raw JDBC errors or the provider's response body.
export function assistantProblem(reason: unknown) {
  const s = reason instanceof Error ? reason.message : typeof reason === 'string' ? reason : ''
  if (s.includes('模型请求超时')) return '模型请求超时，请调整时限后重试。'
  if (s.includes('模型请求已取消')) return '当前请求已取消。'
  if (s.includes('已拒绝重定向')) return '已拒绝重定向，请直接填写最终接口地址。'
  if (s.includes('拒绝授权')) return '服务拒绝授权，请检查密钥及模型访问权限。'
  if (s.includes('服务限流')) return '服务限流，请稍后再发送。'
  if (s.includes('模型响应超过限制')) return '响应超出大小限制，请缩小任务后重试。'
  if (s.includes('单条纯文本')) return '模型未返回一条完整的纯文本回复，请检查兼容接口。'
  if (s.includes('TLS 证书')) return '无法连接，请核对服务地址和 TLS 证书。'
  if (s.includes('模型服务请求失败')) return '模型服务请求失败，请核对地址和模型名称。'
  if (s.includes('接口地址')) return '请使用完整的 HTTPS 接口地址或本机回环 HTTP 地址，以 /chat/completions 结尾，移除账号和查询参数。'
  if (s.includes('模型标识')) return '请检查模型标识，使用字母、数字和常用分隔符，最多 128 个字符。'
  if (s.includes('最多保存 32 个模型配置')) return '最多保存 32 个模型配置，请先删除不用的配置。'
  if (s.includes('请填写有效的配置名称')) return '请填写有效的配置名称，最多 64 个字符。'
  if (s.includes('其他模型请求')) return '请先取消或等待其他模型请求结束。'
  if (s.includes('密钥格式')) return '请填写 Bearer 密钥本身，移除前缀和空白。'
  if (s.includes('凭据') || s.includes('请勿将密钥')) return '可能包含凭据、链接或敏感内容，请先移除。'
  if (s.includes('核对表和字段')) return '请核对勾选的简单表名、字段和类型，最多 8 张表和 ' + assistantFieldLimit + ' 个字段。'
  if (s.includes('方言')) return '可取消勾选方言后重试。'
  if (s.includes('引号或注释')) return '请删除注释，并用 ? 替换引号中的内容。'
  if (s.includes('80 KiB')) return '请求超过 80 KiB，请减少所选字段或缩短文本。'
  if (s.includes('KiB')) return '内容过长，请缩小选区或减少所选字段。'
  if (s.includes('模型设置已变化')) return '模型设置已变化，请重新加载设置。'
  if (s.includes('对话已更新')) return '对话已更新、过期或被删除，请重新加载对话。'
  if (s.includes('无法读取本机对话')) return '无法读取本机对话，请切换或新建对话。'
  if (s.includes('数据库连接不可用')) return '连接已变更，请重新打开数据库连接。'
  if (s.includes('隐藏字符')) return '请删除不可见字符并核对输入。'
  return '未完成操作。请核对本机配置、输入和模型可用性后重试。'
}
