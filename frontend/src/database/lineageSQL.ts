import { dialect } from './engineTemplate.ts'
import { lineageLimits } from './lineageRequest.ts'
import { splitSQL } from './sqlScript.ts'

// These are proposals, never executable statements. Preserve names as separate
// components so "sales.2026"."A.B" cannot collide with sales.2026.A.B.
export interface LineagePosition { line: number; column: number }
export interface Projection {
  at: LineagePosition
  source?: string[]
  column?: string
  output?: string
  problem?: string
}
export interface LineageStatement {
  at: LineagePosition
  kind: 'select' | 'view' | 'create' | 'insert'
  target?: string[]
  tables: string[][]
  projections: Projection[]
  problem?: string
  contextChanged: boolean
}
type Token = NonNullable<Parameters<typeof splitSQL>[2]>[number]
type Table = { path: string[], alias?: string }

function readName(tokens: Token[], start: number, max = 3) {
  const parts: string[] = []
  let end = start
  while (end < tokens.length && tokens[end].name && parts.length < max) {
    parts.push(tokens[end++].name!)
    if (tokens[end]?.word !== '.') break
    end++
    if (!tokens[end]?.name || parts.length === max) return
  }
  if (parts.length) return { parts, end }
}

function columnNames(tokens: Token[], start: number) {
  if (tokens[start]?.word !== '(') return
  const names: string[] = []
  let i = start + 1
  while (tokens[i]?.name) {
    names.push(tokens[i++].name!)
    if (tokens[i]?.word === ')') return { names, end: i + 1 }
    if (tokens[i++]?.word !== ',') break
  }
}

const endFrom = /^(WHERE|GROUP|HAVING|ORDER|LIMIT|OFFSET|FETCH|FOR|WINDOW|QUALIFY|RETURNING)$/
const nextJoin = /^(JOIN|INNER|CROSS|LEFT|RIGHT|FULL|OUTER|NATURAL)$/
const relationEnd = /^(ON|USING|,)$/

function fromTables(tokens: Token[], start: number) {
  // pg_get_viewdef wraps joins in parentheses. Drop only a wrapper around
  // the entire FROM expression. Aliases on a join introduce another scope.
  if (tokens[start]?.word === '(') {
    let end = tokens.findIndex((t, i) => i >= start && !t.depth && endFrom.test(t.word))
    if (end < 0) end = tokens.length
    if (tokens[end - 1]?.word !== ')' || tokens[end - 1]?.depth !== 1 ||
        tokens.slice(start + 1, end - 1).some(t => !t.depth || (t.depth === 1 && t.word === ')'))) return
    tokens = tokens.slice(start + 1, end - 1).map(t => ({ ...t, depth: t.depth - 1 }))
    start = 0
  }
  const tables: Table[] = []
  let i = start
  while (i < tokens.length && tables.length < 16) {
    if (/^(ONLY|LATERAL|UNNEST|VALUES)$/.test(tokens[i].word)) return
    const parsed = readName(tokens, i)
    if (!parsed) return
    i = parsed.end
    const item: Table = { path: parsed.parts }
    const as = tokens[i]?.word === 'AS'
    if (as) i++
    if (tokens[i]?.name && !nextJoin.test(tokens[i].word) && !endFrom.test(tokens[i].word) &&
        !relationEnd.test(tokens[i].word)) item.alias = tokens[i++].name
    else if (as) return
    tables.push(item)
    if (/^(ON|USING)$/.test(tokens[i]?.word)) {
      i++
      while (i < tokens.length) {
        const token = tokens[i]
        if (!token.depth && (nextJoin.test(token.word) || endFrom.test(token.word) || token.word === ',')) break
        i++
      }
    }
    if (i >= tokens.length || endFrom.test(tokens[i].word)) return tables
    if (tokens[i].word === ',') { i++; continue }
    while (i < tokens.length && nextJoin.test(tokens[i].word) && tokens[i].word !== 'JOIN') i++
    if (tokens[i++]?.word !== 'JOIN') return
  }
}

function resolveTable(qualifier: string[], tables: Table[]) {
  if (!qualifier.length) return tables.length === 1 ? tables[0].path : undefined
  const matches = tables.filter(({ path, alias }) => alias ? qualifier.length === 1 && qualifier[0] === alias
    : qualifier.length <= path.length && qualifier.every((part, i) => part === path[path.length - qualifier.length + i]))
  if (matches.length === 1) return matches[0].path
}

const constant = /^(NULL|TRUE|FALSE|DEFAULT|CASE|USER|CURRENT_DATE|CURRENT_TIME|CURRENT_TIMESTAMP|CURRENT_USER|CURRENT_SCHEMA|CURRENT_ROLE|SESSION_USER|SYSTEM_USER|LOCALTIME|LOCALTIMESTAMP|SYSDATE|SYSTIMESTAMP|ROWNUM|ROWID)$/

function projection(tokens: Token[], tables: Table[], at: LineagePosition): Projection {
  const path = readName(tokens, 0, 4)
  let output: string | undefined
  const last = tokens.at(-1)
  const as = tokens.at(-2)?.word === 'AS'
  if (last?.name && as) output = last.name
  if (path && last?.name && !as && path.end === tokens.length - 1 &&
      !/^(ISNULL|NOTNULL|NULL|ASC|DESC)$/.test(last.word)) output = last.name
  if (!path || (path.parts.length === 1 && constant.test(tokens[0].word)) ||
      path.end + (output ? (as ? 2 : 1) : 0) !== tokens.length)
    return { at, output, problem: '表达式、函数或常量，未确定直接来源' }
  const column = path.parts.at(-1)!
  const qualifier = path.parts.slice(0, -1)
  const source = resolveTable(qualifier, tables)
  if (!source) return { at, output: output ?? column,
    problem: qualifier.length ? '字段的表名或别名无法唯一匹配' : '多表查询的裸列未消歧' }
  return { at, source, column, output: output ?? column }
}

function parseStatement(tokens: Token[], statement: LineageStatement, position: (offset: number) => LineagePosition) {
  const fail = (problem: string) => { statement.problem = problem }
  const select = tokens.findIndex(t => !t.depth && t.word === 'SELECT')
  const from = tokens.findIndex((t, i) => i > select && !t.depth && t.word === 'FROM')
  const verb = tokens[0]?.word
  if (verb === 'WITH' || tokens.some((t, i) => i < select && t.word === 'WITH'))
    return fail('CTE 或附加选项的列作用域未展开')
  if (tokens.some(t => /^[\[\]{}]$/.test(t.word))) return fail('数组或复合取值表达式未展开')
  if (!/^(SELECT|INSERT|CREATE|ALTER)$/.test(verb)) return fail('未覆盖此类 SQL 语句')
  let columns: string[] | undefined
  if (verb !== 'SELECT') {
    const insert = verb === 'INSERT'
    const marker = tokens.findIndex(t => !t.depth && (insert ? t.word === 'INTO' : /^(VIEW|TABLE)$/.test(t.word)))
    if (marker < 1 || (!insert && tokens[marker].word === 'TABLE' && verb !== 'CREATE'))
      return fail('无法识别目标表或视图')
    statement.kind = insert ? 'insert' : tokens[marker].word === 'VIEW' ? 'view' : 'create'
    const target = readName(tokens, marker + 1)
    if (!target) return fail('目标对象路径不明确')
    statement.target = target.parts
    const list = columnNames(tokens, target.end)
    if (list) columns = list.names
    const after = list?.end ?? target.end
    if (insert && !columns) return fail('INSERT 未显式列出目标字段')
    if (select < after || (insert ? after !== select : tokens[select - 1]?.word !== 'AS') ||
        (!insert && after !== select - 1)) return fail('未覆盖此类目标定义或写入语法')
  }
  if (select < 0 || from <= select + 1) return fail('缺少可解析的 SELECT 和 FROM')
  if (tokens.some((t, i) => (t.word === 'SELECT' && i !== select) || /^(UNION|EXCEPT|INTERSECT|WITH)$/.test(t.word)))
    return fail('子查询、集合运算或 CTE 未展开')
  if (tokens.some((t, i) => i > select && /^(INTO|CONFLICT|DUPLICATE|OUTFILE|RETURNING)$/.test(t.word)))
    return fail('未覆盖此类写入或返回语法')
  const tables = fromTables(tokens, from + 1)
  if (!tables?.length) return fail('FROM 包含无法确认的表、别名或派生对象')
  statement.tables = tables.map(t => t.path)
  const names = tables.map(t => t.alias || t.path.at(-1))
  if (new Set(names).size !== names.length) return fail('存在重复表名或别名，无法唯一匹配')
  let start = select + 1
  if (/^(DISTINCT|ALL)$/.test(tokens[start].word)) start++
  if (tokens[start]?.word === 'ON') return fail('未展开 DISTINCT ON 列表')
  const projections: Projection[] = []
  for (let i = start; i <= from; i++) {
    if (i !== from && (tokens[i].word !== ',' || tokens[i].depth)) continue
    const group = tokens.slice(start, i)
    if (!group.length || projections.length >= lineageLimits.projections) return fail('输出字段为空或过多')
    if (group.at(-1)?.word === '*' && (group.length === 1 || group.at(-2)?.word === '.'))
      return fail('通配符未展开，不能按列序推断')
    const item = projection(group, tables, position(group[0].from))
    if (columns) item.output = columns[projections.length]
    projections.push(item)
    start = i + 1
  }
  if (columns && (columns.length !== projections.length || new Set(columns).size !== columns.length))
    return fail('目标列数量不符或列名重复')
  const outputs = projections.flatMap(p => p.output ? [p.output] : [])
  if (statement.target && new Set(outputs).size !== outputs.length) return fail('目标列名重复，无法匹配')
  statement.projections = projections
}

export function parseLineageSQL(engine: string, text: string) {
  const statements: LineageStatement[] = []
  const reject = (problem: string) => ({ statements, problem })
  if (text.length > lineageLimits.characters) return reject('文本超过单份上限，已整份跳过')
  if (/\/\*(?:M!|!|T!)|\$\{|^[\t ]*DELIMITER\b/im.test(text)) return reject('包含可执行注释、动态模板或自定义分隔符')
  const { language } = dialect(engine)
  const tokens: Token[] = []
  const chunks = splitSQL(text, language, tokens)
  if (tokens.length > lineageLimits.tokens || chunks.length > lineageLimits.statements)
    return reject('词元或语句超过单份上限，已整份跳过')
  const upper = engine === 'h2' || /^(plsql|db2|dm)$/.test(language)
  const ambiguousQuotes = /^(mysql|mariadb|tidb|starrocks|doris|hive|sqlite)$/.test(language)
  const lines = [0]
  for (let i = 0; i < text.length; i++) if (text[i] === '\n') lines.push(i + 1)
  const position = (offset: number) => {
    let lo = 0, hi = lines.length
    while (lo + 1 < hi) {
      const mid = (lo + hi) >> 1
      if (lines[mid] <= offset) lo = mid
      else hi = mid
    }
    return { line: lo + 1, column: offset - lines[lo] + 1 }
  }
  let cursor = 0, contextChanged = false
  for (const chunk of chunks) {
    const start = cursor
    while (cursor < tokens.length && tokens[cursor].from < chunk.end) cursor++
    const part = tokens.slice(start, cursor)
    if (!part.length) continue
    const statement: LineageStatement = { at: position(part[0].from), kind: 'select', tables: chunk.references,
      projections: [], contextChanged }
    statements.push(statement)
    const changes = /^(SET|RESET|USE|ATTACH|DETACH|EXEC|EXECUTE|CALL|DO|ALTER|SWITCH)$/.test(chunk.verb)
    contextChanged ||= changes || part.some(t => /^(SET_CONFIG|TEMP|TEMPORARY)$/.test(t.word))
    let depth = 0
    for (const t of part) {
      if (t.word === '(') depth++
      else if (t.word === ')' && --depth < 0) { statement.problem = '括号不匹配'; break }
      if (t.name === undefined) continue
      if (t.word && upper) t.name = t.word
      if (t.name.length > 512 || !t.name || /[\u0000-\u001f]/.test(t.name) || (!t.word &&
          ((ambiguousQuotes && text[t.from] === '"') || text[t.to - 1] !== (text[t.from] === '[' ? ']' : text[t.from])))) {
        statement.problem = '标识符格式或引号含义不明确'
        break
      }
    }
    if (depth) statement.problem ||= '括号不匹配'
    if (!statement.problem) parseStatement(part, statement, position)
  }
  return { statements, problem: '' }
}
