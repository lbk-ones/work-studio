import type { Column } from './api'
import { dialect, forceQuote, quote } from './dialect.ts'
import { numericColumn } from './grid.ts'
import { literal } from './gridSql.ts'
import { yashanLob } from './yashan.ts'

export type FilterRule = { field: string, op: string, value: string, upper: string }
type Join = 'AND' | 'OR'

export const filterOperators = [
  { op: '=', label: '等于' },
  { op: '<>', label: '不等于' },
  { op: '>', label: '大于' },
  { op: '>=', label: '大于等于' },
  { op: '<', label: '小于' },
  { op: '<=', label: '小于等于' },
  { op: 'CONTAINS', label: '包含' },
  { op: 'STARTS WITH', label: '开头是' },
  { op: 'ENDS WITH', label: '结尾是' },
  { op: 'LIKE', label: '匹配模式' },
  { op: 'NOT LIKE', label: '不匹配模式' },
  { op: 'IN', label: '在列表中' },
  { op: 'NOT IN', label: '不在列表中' },
  { op: 'BETWEEN', label: '介于' },
  { op: 'IS NULL', label: '为空值' },
  { op: 'IS NOT NULL', label: '不为空值' },
]

export function filterValueCount(op: string): 0 | 1 | 2 {
  if (op === 'IS NULL' || op === 'IS NOT NULL') return 0
  return op === 'BETWEEN' ? 2 : 1
}

const matches = ['CONTAINS', 'STARTS WITH', 'ENDS WITH']
const backslashLike = new Set(['doris', 'starrocks', 'clickhouse', 'hive'])
const numberToken = /^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?/
const encodedToken = /^(?:CONVERT\(X'(?:[\da-f]{2})+' USING utf8mb4\)|decode\('[\da-fA-F]*', 'hex'\)|(?:unhex|HEXTORAW)\('[\da-fA-F]*'\)|0x[\da-fA-F]*)/
const yashanZoneToken = /^TO_TIMESTAMP_TZ\('[\d :.+-]{26,36}', 'YYYY-MM-DD HH24:MI:SS(?:\.FF)? TZH:TZM'\)/
const scalarToken = /^(?:TRUE\b|FALSE\b|(?:[BENX]|DATE |TIMESTAMP )?'(?:''|[^'])*')/

function valueSQL(engine: string, column: Column, value: string, pattern = false) {
  if (pattern) return literal(engine, { ...column, type: 'VARCHAR', jdbcType: 12 }, value, false)
  if (numericColumn(column)) {
    value = value.trim()
    if (numberToken.exec(value)?.[0] !== value) throw new Error('请输入有效的数字')
  } else if (/^(?:BIT|VARBIT)\b/i.test(column.type) && dialect(engine).formatter === 'postgresql') {
    if (!/^[01]+$/.test(value)) throw new Error('位串只能由 0 和 1 组成')
  } else if (column.jdbcType === 16 || column.jdbcType === -7 || /^(?:BOOL|BOOLEAN|BIT)\b/i.test(column.type)) {
    value = value.trim()
    if (!/^(?:true|false|t|f|0|1)$/i.test(value)) throw new Error('布尔值请输入 true、false、1 或 0')
  }
  return literal(engine, column, value, false)
}

// LIKE accepts a pattern. The three convenience operators match literal text,
// even when it contains a wildcard, the escape character or a SQL Server '['.
function matchPattern(engine: string, op: string, value: string) {
  const slash = backslashLike.has(engine)
  const specials = slash ? /[\\%_]/g : engine === 'sqlserver' ? /[!%_\[]/g : /[!%_]/g
  const escaped = value.replace(specials, (slash ? '\\' : '!') + '$&')
  return (op === 'STARTS WITH' ? '' : '%') + escaped + (op === 'ENDS WITH' ? '' : '%')
}

function filterColumn(engine: string, field: string, columns: Column[]) {
  const found = columns.filter(c => c.name === field)
  if (!field || !found.length) throw new Error('请选择表中已有的字段')
  if (found.length > 1) throw new Error('字段重名，请改用 SQL 表达式')
  if (field.includes('\0') || (dialect(engine).quote === '`' && field.includes('\\')))
    throw new Error('字段名含不支持的字符')
  return found[0]
}

function condition(engine: string, { field, op, value, upper }: FilterRule, columns: Column[]) {
  const column = filterColumn(engine, field, columns)
  if (!filterOperators.some(option => option.op === op)) throw new Error('请选择有效的运算符')
  const name = quote(engine, field)
  const sql = (v: string) => valueSQL(engine, column, v, op === 'LIKE' || op === 'NOT LIKE' || matches.includes(op))
  if (!filterValueCount(op)) return name + ' ' + op
  if (engine === 'yashandb' && (!value || (op === 'BETWEEN' && !upper)))
    throw new Error('崖山默认模式将空字符串视为 NULL，请选择 IS NULL 或 IS NOT NULL')
  if (engine === 'yashandb' && yashanLob(column)) {
    if (op !== '=' && op !== '<>') throw new Error('崖山大对象仅支持等于、不等于和空值筛选，其他条件请使用 SQL 表达式')
    return 'DBMS_LOB.COMPARE(' + name + ', ' + sql(value) + ') ' + op + ' 0'
  }
  if (op === 'BETWEEN') return name + ' BETWEEN ' + sql(value) + ' AND ' + sql(upper)
  if (op === 'IN' || op === 'NOT IN') {
    const values = value.split(',').map(v => v.trim())
    if (values.includes('')) throw new Error('请用英文逗号分隔列表，不能有空项')
    return name + ' ' + op + ' (' + values.map(sql).join(', ') + ')'
  }
  if (matches.includes(op)) {
    const pattern = sql(matchPattern(engine, op, value))
    // These engines use a fixed backslash escape. Parentheses also distinguish
    // our literal match from a manually entered LIKE when reopening the editor.
    return name + ' LIKE ' + (backslashLike.has(engine) ? '(' + pattern + ')' : pattern + " ESCAPE '!'")
  }
  return name + ' ' + op + ' ' + sql(value)
}

export function formatFilter(engine: string, rules: FilterRule[], join: Join, columns: Column[]) {
  if (join !== 'AND' && join !== 'OR') throw new Error('请选择全部或任一条件')
  return rules.map((rule, index) => {
    try {
      const clause = condition(engine, rule, columns)
      if (engine === 'hive' && clause.includes('${')) throw new Error('筛选条件不支持 Hive 变量替换')
      return clause
    } catch (error) {
      throw new Error('第 ' + (index + 1) + ' 条筛选条件：' + (error instanceof Error ? error.message : '请检查输入'))
    }
  }).join(' ' + join + ' ')
}

// Decode only the literal forms emitted by gridSql.literal. Never interpret a
// function call, expression, identifier, comment or parameter as a text value.
function decodeValue(engine: string, source: string) {
  if (engine === 'yashandb' && source.startsWith("TO_TIMESTAMP_TZ('")) return source.split("'")[1]
  if (source.startsWith("CONVERT(X'")) {
    const hex = source.split("'")[1]
    const bytes = Uint8Array.from(hex.match(/../g)!, pair => parseInt(pair, 16))
    return new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(bytes)
  }
  if (/^(?:X|(?:unhex|HEXTORAW|decode)\()'/.test(source)) return '0x' + source.split("'")[1]
  if (!source.endsWith("'")) return source
  const value = source.slice(source.indexOf("'") + 1, -1).replaceAll("''", "'")
  return source.startsWith("E'") || backslashLike.has(engine) ? value.replaceAll('\\\\', '\\') : value
}

function readPattern(engine: string, rule: FilterRule) {
  for (const op of matches) {
    const inner = rule.value.slice(op === 'STARTS WITH' ? 0 : 1, op === 'ENDS WITH' ? undefined : -1)
    const value = inner.replace(backslashLike.has(engine) ? /\\(.)/gs : /!(.)/gs, '$1')
    if (matchPattern(engine, op, value) === rule.value) {
      rule.op = op
      rule.value = value
      return true
    }
  }
  return false
}

export function parseFilter(engine: string, clause: string, columns: Column[]): { rules: FilterRule[], join: Join } | undefined {
  if (engine === 'hive' && clause.includes('${')) return
  const rules: FilterRule[] = []
  let join: Join | undefined
  let rest = clause.trim()
  function take(regex: RegExp) {
    const token = regex.exec(rest)?.[0]
    if (token) rest = rest.slice(token.length).trimStart()
    return token
  }
  // Only flat AND or OR expressions can be represented. Consume each term
  // left-to-right so that BETWEEN's AND and quoted 'AND' remain part of it.
  try {
    while (rest) {
      const lobCompare = engine === 'yashandb' && take(/^DBMS_LOB\.COMPARE\(/)
      const name = take(/^(?:"(?:""|[^"])+"|\[(?:\]\]|[^\]])+\]|`(?:``|[^`])+`|[a-zA-Z_][a-zA-Z_0-9]*)/)
      if (!name) return
      const field = /^[a-zA-Z_]/.test(name) ? name : name.slice(1, -1).replaceAll(name.at(-1)!.repeat(2), name.at(-1)!)
      const column = filterColumn(engine, field, columns)
      if (quote(engine, field) !== name && forceQuote(engine, field) !== name) return
      const read = (pattern = false) => {
        const raw = take(encodedToken) || take(numberToken) || take(scalarToken) || (engine === 'yashandb' && take(yashanZoneToken))
        if (!raw) throw new Error()
        const value = decodeValue(engine, raw)
        if (valueSQL(engine, column, value, pattern) !== raw) throw new Error()
        return value
      }
      // Recognize only the exact scalar form emitted above, never an
      // arbitrary function, expression, third argument or alternate package.
      let compared = ''
      if (lobCompare) {
        if (!yashanLob(column) || !take(/^,/)) return
        compared = read()
        if (!take(/^\)/)) return
      }
      const op = take(/^(?:IS (?:NOT )?NULL\b|(?:NOT )?(?:IN|LIKE)\b|BETWEEN\b|<>|<=|>=|[=<>])/i)?.toUpperCase()
      if (!op) return
      const rule = { field, op, value: '', upper: '' }
      if (lobCompare) {
        if ((op !== '=' && op !== '<>') || !take(/^0\b/)) return
        rule.value = compared
      } else if (engine === 'yashandb' && yashanLob(column) && filterValueCount(op)) return
      else if (op === 'IN' || op === 'NOT IN') {
        if (!take(/^\(/)) return
        const list = [read()]
        while (take(/^,/)) list.push(read())
        if (!take(/^\)/) || list.some(v => !v || v.trim() !== v || v.includes(','))) return
        rule.value = list.join(', ')
      } else if (filterValueCount(op)) {
        const wrapped = op === 'LIKE' && backslashLike.has(engine) && take(/^\(/)
        rule.value = read(op === 'LIKE' || op === 'NOT LIKE')
        if (op === 'BETWEEN') {
          if (!take(/^AND\b/i)) return
          rule.upper = read()
        } else if (wrapped) {
          if (!take(/^\)/) || !readPattern(engine, rule)) return
        } else if (op === 'LIKE' && !backslashLike.has(engine) && take(/^ESCAPE\s+'!'/i)) {
          if (!readPattern(engine, rule)) return
        }
      }
      rules.push(rule)
      if (!rest) break
      const next = take(/^(?:AND|OR)\b/i)?.toUpperCase() as Join | undefined
      if (!next || !rest || (join && join !== next)) return
      join = next
    }
    return { rules, join: join ?? 'AND' }
  } catch {
    return undefined
  }
}
