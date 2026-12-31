import { dialect, nativeEngine } from './engineTemplate.ts'
import { splitSQL, type Statement } from './sqlScript.ts'

export type WritePreview = {
  table: string
  sample: string
  count: string
  changes: { column: string, after: string }[]
}
export type WriteReview = {
  warnings: string[]
  preview?: WritePreview
  confirmation: string
  inspected: number
}

// This is deliberately a tiny grammar, separate from the write classifier.
// Never run user expressions, subqueries, comments, functions, wildcards,
// placeholders or table aliases as part of the read-only preview.
function simplePreview(sql: string, engine: string): WritePreview | undefined {
  if (!['mysql', 'mariadb', 'tidb', 'postgresql', 'highgo', 'yashandb', 'sqlite', 'h2', 'duckdb'].includes(engine) || sql.length > 8192) return
  const mysql = ['mysql', 'mariadb', 'tidb'].includes(engine)
  const lex = /\s+|[\p{L}_][\p{L}\p{N}_]*|[\x60][\p{L}\p{N}_ ]+[\x60]|"[\p{L}\p{N}_ ]+"|'(?:[^'\\\x00-\x1f]|'')*'|-?\d+(?:\.\d+)?|[,.]|!=|<>|<=|>=|[=<>]/uy
  const parts: string[] = []
  for (let i = 0; i < sql.length;) {
    lex.lastIndex = i
    const s = lex.exec(sql)?.[0]
    if (!s || parts.length > 256) return
    i += s.length
    if (s.trim()) parts.push(s)
  }
  let i = 0
  function accept(word: string) {
    if (parts[i]?.toUpperCase() !== word) return false
    i++
    return true
  }
  function identifier() {
    const text = parts[i]
    if (!text || (!/^[\p{L}_]/u.test(text) && !text.startsWith(mysql ? '\x60' : '"'))) return
    if (/^(DEFAULT|CURRENT_(USER|DATE|TIME|TIMESTAMP)|SESSION_USER|USER|TRUE|FALSE|NULL|NEXTVAL|WHERE|RETURNING|USING|LIMIT|SET|SELECT|FROM|AS|JOIN)$/i.test(text)) return
    return parts[i++]
  }
  function literal() {
    if (parts[i] && /^(?:'|-?\d|NULL$|TRUE$|FALSE$)/i.test(parts[i])) return parts[i++]
  }
  const update = accept('UPDATE')
  if (!update && !(accept('DELETE') && accept('FROM'))) return
  const first = identifier()
  if (!first) return
  let table = first
  if (accept('.')) {
    const second = identifier()
    if (!second) return
    table += '.' + second
  }
  const changes: WritePreview['changes'] = []
  if (update) {
    if (!accept('SET')) return
    do {
      const column = identifier()
      if (!column || !accept('=')) return
      const after = literal()
      if (!after) return
      changes.push({ column, after })
    } while (accept(','))
  }
  const filters: string[] = []
  if (accept('WHERE')) {
    do {
      const column = identifier()
      if (!column) return
      if (accept('IS')) {
        const negated = accept('NOT')
        if (!accept('NULL')) return
        filters.push(column + (negated ? ' IS NOT NULL' : ' IS NULL'))
      } else {
        const op = parts[i++]
        if (!['=', '!=', '<>', '<=', '>=', '<', '>'].includes(op)) return
        const value = literal()
        if (!value) return
        filters.push(column + ' ' + op + ' ' + value)
      }
    } while (accept('AND'))
  }
  if (i !== parts.length) return
  const from = ' FROM ' + table + (filters.length ? ' WHERE ' + filters.join(' AND ') : '')
  return { table, changes, sample: 'SELECT *' + from + ' LIMIT 11',
    count: 'SELECT COUNT(*) FROM (SELECT 1' + from + ' LIMIT 10001) ws_match' }
}

export function reviewWrites(engine: string, writes: Statement[], onlyStatement: boolean, production: boolean, name: string): WriteReview {
  const warnings = new Set<string>()
  let inspected = 0
  let preview: WritePreview | undefined
  let budget = 128 * 1024
  for (const stmt of writes) {
    budget -= stmt.sql.length
    if (budget < 0 || inspected >= 128) {
      warnings.add('脚本较大，仅检查了部分语句，请人工核对全部写入。')
      break
    }
    inspected++
    if (nativeEngine(engine)) {
      if (/^(DROP|DELETE|DEL|UNLINK|DROPINDEXES)$/i.test(stmt.verb)) warnings.add('此命令可能删除对象或数据。')
      continue
    }
    if (stmt.sideEffect) warnings.add('语句可能分配序列值、改变会话或调用有副作用的函数。')
    if (/^(DROP|TRUNCATE)$/.test(stmt.verb)) warnings.add('删除或清空对象，数据可能无法恢复。')
    if (stmt.verb === 'ALTER') warnings.add('结构变更可能持有锁或隐式提交事务。')
    if (!/^(UPDATE|DELETE|WITH)$/.test(stmt.verb)) continue
    const tokens: NonNullable<Parameters<typeof splitSQL>[2]> = []
    splitSQL(stmt.sql, dialect(engine).language, tokens)
    const words = tokens.filter(t => !t.depth && t.word).map(t => t.word)
    if (words.some(w => w === 'UPDATE' || w === 'DELETE') && !words.includes('WHERE'))
      warnings.add('UPDATE 或 DELETE 缺少外层 WHERE，可能影响整张表。')
    if (onlyStatement && writes.length === 1) preview = simplePreview(stmt.sql, engine)
  }
  return { warnings: [...warnings], preview, inspected,
    confirmation: production ? (preview?.table ?? name) : '' }
}
