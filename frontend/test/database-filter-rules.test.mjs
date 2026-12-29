import test from 'node:test'
import assert from 'node:assert/strict'
import { filterOperators, filterValueCount, formatFilter, parseFilter } from '../src/database/filterRules.ts'

const id = { name: 'id', type: 'BIGINT', jdbcType: -5 }
const title = { name: 'title', type: 'VARCHAR', jdbcType: 12 }
const columns = [id, title, { name: 'ok', type: 'BOOLEAN', jdbcType: 16 }, { name: 'blob', type: 'BINARY', jdbcType: -2 }]
const rule = (field, op, value = '', upper = '') => ({ field, op, value, upper })
const filter = (rules, engine = 'doris', join = 'AND') => formatFilter(engine, rules, join, columns)

test('filter rules preserve numeric precision and keep values separate from SQL syntax', () => {
  assert.equal(filter([]), '')
  assert.deepEqual(parseFilter('doris', '  ', columns), { rules: [], join: 'AND' })
  const rules = [rule('id', 'BETWEEN', '-.25e2', '9007199254740993'), rule('title', '=', "O'Brien OR 1 = 1"),
    rule('title', 'IS NOT NULL', 'ignored'), rule('id', 'NOT IN', '1, 2,-3'), rule('title', '<>', '')]
  assert.equal(filter(rules, 'doris', 'OR'),
    "id BETWEEN -.25e2 AND 9007199254740993 OR title = 'O''Brien OR 1 = 1' OR title IS NOT NULL OR id NOT IN (1, 2, -3) OR title <> ''")
  assert.equal(filter([rule('title', 'IN', '001, null, 四月')]), "title IN ('001', 'null', '四月')")
  assert.equal(filter([rule('title', '=', "x\\' AND 1=1 --")]), "title = 'x\\\\'' AND 1=1 --'")
  assert.equal(filter([rule('title', '=', 'x\\y')], 'mysql'), "title = CONVERT(X'785c79' USING utf8mb4)")
  assert.equal(filter([rule('title', 'LIKE', 'a%_')]), "title LIKE 'a%_'")
  assert.equal(filter([rule('title', 'CONTAINS', 'a%_')]), "title LIKE ('%a\\\\%\\\\_%')")
  assert.equal(filter([rule('title', 'STARTS WITH', 'a[%')], 'sqlserver'), "title LIKE N'a![!%%' ESCAPE '!'")
  assert.deepEqual(['=', 'BETWEEN', 'IS NULL', 'IS NOT NULL'].map(filterValueCount), [1, 2, 0, 0])
})

test('filter validation identifies the row and rejects ambiguous inputs before querying', () => {
  const invalid = [
    [rule('', '='), /字段/], [rule('id) --', 'IS NULL'), /字段/], [rule('id', 'OR 1=1', '0'), /运算符/],
    [rule('id', 'IN', '1,0 OR 1=1'), /数字/], [rule('id', '='), /数字/], [rule('id', 'BETWEEN', '1'), /数字/],
    [rule('title', 'NOT IN', 'a, ,b'), /空项/], [rule('ok', '=', 'possibly'), /布尔/],
    [rule('title', '=', '\0'), /NUL/], [rule('blob', '=', '0x1'), /十六进制/],
  ]
  for (const [bad, reason] of invalid)
    assert.throws(() => filter([rule('title', 'IS NULL'), bad]), err => /第 2 条/.test(err.message) && reason.test(err.message))
  assert.throws(() => filter([rule('id', '=', '1')], 'mysql', 'OR 1=1'), /条件/)
  assert.throws(() => filter([rule('title', '=', '${hivevar:test}')], 'hive'), /Hive/)
  assert.throws(() => formatFilter('sqlite', [rule('id', 'IS NULL')], 'AND', [id, id]), /重名/)
})

test('reopening generated filters reconstructs operators, ranges, escaped identifiers and typed values across dialects', () => {
  const field = '奇怪."列]名`'
  const metadata = [...columns, { ...title, name: field }, { name: 'created', type: 'DATE', jdbcType: 91 }]
  const rules = filterOperators.map(({ op }) => {
    if (!filterValueCount(op)) return rule(field, op)
    if (op === 'BETWEEN') return rule('id', op, '-1.25', '+9E10')
    if (op === 'IN' || op === 'NOT IN') return rule('title', op, "x, y AND z, O'Brian")
    return rule(field, op, "x%_! AND [中文] \\ 'a,b' OR")
  })
  for (const engine of ['mysql', 'mariadb', 'tidb', 'doris', 'starrocks', 'hive', 'clickhouse', 'sqlite', 'postgresql',
    'opengauss', 'opengauss-b', 'sqlserver', 'duckdb', 'oracle', 'dm', 'db2', 'h2', 'trino']) {
    const sql = formatFilter(engine, rules, 'OR', metadata)
    assert.deepEqual(parseFilter(engine, sql, metadata), { rules, join: 'OR' }, engine)
    const typed = formatFilter(engine, [rule('blob', '=', '0xAB12'), rule('created', '>=', '2026-01-02'), rule('ok', '=', 'false')], 'AND', metadata)
    const parsed = parseFilter(engine, typed, metadata)
    assert.ok(parsed, engine)
    assert.equal(formatFilter(engine, parsed.rules, parsed.join, metadata), typed, engine)
  }
})

test('parser keeps advanced SQL and unrepresentable lists intact', () => {
  assert.deepEqual(parseFilter('mysql', "`id`>10 and title in ('O''Brien','OR')", columns),
    { rules: [rule('id', '>', '10'), rule('title', 'IN', "O'Brien, OR")], join: 'AND' })
  for (const sql of ['id=1 OR id=2 AND id=3', '(id=1)', 'unknown IS NULL', 'id = 1 -- test', 'id=1;', 'id=1 AND',
    'id BETWEEN 1 OR 3', 'id > other', 'id IN (1,)', 'id IN ()', 'id IN (SELECT id FROM t)', 'title = NOW()',
    "title = 'unfinished", "title IN ('a,b')", "title IN (' a')", "title LIKE '%abc' ESCAPE '#'", "id = '123'",
    "title = 'a' || 'b'", "title = NULL", "title = CONVERT(X'ff' USING utf8mb4)"]) {
    assert.equal(parseFilter('mysql', sql, columns), undefined, sql)
  }
})

test('SQLite executes literal wildcard matches, injection-shaped text, nulls and compound ranges as intended', t => {
  const { DatabaseSync } = process.getBuiltinModule('node:sqlite')
  const db = new DatabaseSync(':memory:')
  t.after(() => db.close())
  db.exec('CREATE TABLE books (id INTEGER, title TEXT)')
  const values = ["100%_! done", '100xyz! done', "' OR 1=1 --", '', null]
  values.forEach((value, i) => db.prepare('INSERT INTO books VALUES (?, ?)').run(i + 1, value))
  function ids(...rules) {
    return db.prepare('SELECT id FROM books WHERE ' + filter(rules, 'sqlite') + ' ORDER BY id').all().map(row => row.id)
  }
  assert.deepEqual(ids(rule('title', 'CONTAINS', '%_!')), [1])
  assert.deepEqual(ids(rule('title', 'LIKE', '100%_!%')), [1, 2])
  assert.deepEqual(ids(rule('title', '=', values[2])), [3])
  assert.deepEqual(ids(rule('title', '=', '')), [4])
  assert.deepEqual(ids(rule('title', 'IS NULL')), [5])
  assert.deepEqual(ids(rule('id', 'BETWEEN', '1', '3'), rule('title', 'ENDS WITH', 'done'), rule('id', 'NOT IN', '1,5')), [2])
})
