import test from 'node:test'
import assert from 'node:assert/strict'
import { getCurrentInstance, h, nextTick, ref } from 'vue'
import { splitSQL } from '../src/database/sqlScript.ts'
import { reviewWrites } from '../src/database/writeReview.ts'
import { isProduction } from '../src/database/production.ts'
import { useProductionCheck } from '../src/database/useProductionCheck.ts'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const inspect = (sql, engine = 'mysql', production = true) => {
  const stmts = splitSQL(sql, engine)
  return reviewWrites(engine, stmts.filter(s => s.write || (production && s.sideEffect)), stmts.length === 1, production, 'orders-prod')
}

test('production reviews function calls and sequences without treating ordinary names as invocations', () => {
  for (const [dialect, sql] of [
    ['mysql', "SELECT GET_LOCK /* test */ ('name', 1)"],
    ['postgresql', 'SELECT pg_catalog."pg_notify" (\'name\', \'text\')'],
    ['postgresql', "SELECT set_config('timezone', 'UTC', false)"],
    ['postgresql', 'SELECT pg_try_advisory_xact_lock(1)'],
    ['tsql', 'SELECT NEXT /* id */ VALUE FOR seq'],
  ]) {
    const review = inspect(sql, dialect)
    assert.match(review.warnings.join(''), /副作用/, sql)
    assert.equal(review.confirmation, 'orders-prod')
    assert.equal(review.preview, undefined)
    assert.equal(inspect(sql, dialect, false).inspected, 0, sql)
  }
  for (const sql of [
    "SELECT 'GET_LOCK()', get_lock, pg_notify FROM logs", 'SELECT "pg_notify" FROM logs',
    'SELECT NEXT VALUE FROM numbers', 'SELECT next, value FOR XML AUTO',
    'SELECT get_lock /* ( */ FROM logs', 'SELECT set_config FROM t; SELECT (1)',
  ]) assert.equal(inspect(sql, 'postgresql').inspected, 0, sql)
})

test('DML previews only send the target and simple predicate, never the SET list', () => {
  const review = inspect("UPDATE ops.orders SET name='it''s here',amount=-1.25 WHERE id >= 3 AND note IS NOT NULL;")
  assert.equal(review.confirmation, 'ops.orders')
  assert.equal(review.preview.sample, 'SELECT * FROM ops.orders WHERE id >= 3 AND note IS NOT NULL LIMIT 11')
  assert.equal(review.preview.count, 'SELECT COUNT(*) FROM (SELECT 1 FROM ops.orders WHERE id >= 3 AND note IS NOT NULL LIMIT 10001) ws_match')
  assert.deepEqual(review.preview.changes, [{ column: 'name', after: "'it''s here'" }, { column: 'amount', after: '-1.25' }])
  assert.deepEqual(review.warnings, [])
  const del = inspect('DELETE FROM "My Table" WHERE "col" = 0', 'postgresql')
  assert.equal(del.preview.sample, 'SELECT * FROM "My Table" WHERE "col" = 0 LIMIT 11')
  assert.equal(inspect('delete from t where id = 2', 'mysql', false).confirmation, '')
  assert.equal(isProduction({ id: 'production' }), false)
})

test('comments, literals and nested predicates cannot conceal a missing top-level WHERE', () => {
  for (const sql of [
    "UPDATE t SET v = 'WHERE id=1'", 'DELETE FROM t /* WHERE */',
    "UPDATE t SET v=(SELECT count(*) FROM t2 WHERE a=2)", 'delete from t -- WHERE pk=2',
  ]) assert.match(inspect(sql).warnings.join(''), /缺少外层 WHERE/, sql)
  assert.match(inspect('TRUNCATE TABLE t').warnings.join(''), /清空/)
  assert.match(inspect('DROP TABLE t').warnings.join(''), /删除/)
  assert.equal(inspect('DELETE FROM t').preview.sample, 'SELECT * FROM t LIMIT 11')
})

test('complex, side-effecting, ambiguous or oversized writes cannot trigger preview', () => {
  for (const sql of [
    'UPDATE t SET v=now() WHERE id=5', 'UPDATE t SET n=n+1 WHERE id=5',
    'UPDATE t SET n=1 WHERE id=foo()', 'UPDATE t SET n=1 WHERE id=?',
    'UPDATE t SET a=3; DELETE FROM t', 'SELECT 1; DELETE FROM t', 'DELETE t FROM t JOIN s ON s.id=t.id',
    'DELETE FROM t WHERE a=1 OR b IN (2,3)', 'DELETE FROM t LIMIT 10',
    'DELETE FROM t /* note */ WHERE a=1', "DELETE FROM t WHERE a='abc\\def'",
    "DELETE FROM t WHERE a='oops", 'DELETE FROM ' + 'n'.repeat(8192),
    'WITH x AS (SELECT 1) DELETE FROM t', 'DELETE FROM t WHERE id=1 RETURNING *',
  ]) {
    const review = inspect(sql)
    assert.equal(review.preview, undefined, sql)
    assert.equal(review.confirmation, 'orders-prod')
  }
  assert.equal(inspect('UPDATE t SET n=0', 'oracle').preview, undefined)
})

test('production confirmations expire whenever the form or target changes', t => {
  const payload = ref('a'), target = ref('db-1')
  let guard
  mountClient(t, { setup() {
    guard = useProductionCheck(payload)
    return () => h('span')
  } }, app => app.provide('productionProfile', target))
  assert.equal(guard.verified.value, false)
  guard.typedName.value = 'db-1'
  assert.equal(guard.verified.value, true)
  payload.value = 'b'
  assert.equal(guard.verified.value, false)
  guard.typedName.value = 'db-1'
  target.value = 'db-2'
  assert.equal(guard.verified.value, false)
  target.value = ''
  assert.equal(guard.verified.value, true)
})

test('production review reads only on request and requires the explicit target before submission', async t => {
  const Dialog = await databaseComponent(t, 'WriteReview', {
    '../studio': 'export const errorText = e => e.message',
    '../components/Modal.vue': 'export default (_, { slots }) => [slots.default(), slots.footer()]',
  })
  const statements = splitSQL('UPDATE user_log SET active=0 WHERE id=1', 'mysql')
  const original = statements[0].sql
  let sqlReads = 0
  Object.defineProperty(statements[0], 'sql', { get() { sqlReads++; return original } })
  let submitted = 0
  const calls = []
  const ui = mountClient(t, () => {
    const c = getCurrentInstance().appContext.components
    c['el-button'] ??= (_, { slots, attrs }) => h('button', attrs, slots.default?.())
    c['el-input'] ??= (_, { attrs }) => h('input', attrs)
    return h(Dialog, {
      engine: 'mysql', name: 'prod', destination: 'Prod mysql', production: true, native: false,
      writes: statements, total: 1, transaction: false, valid: () => true, run: () => submitted++,
      read: async sql => { calls.push(sql); return { columns: [{ name: 'id' }], rows: [['1']] } },
    })
  })
  const buttons = () => ui.all().filter(el => el.type === 'button')
  const initialReads = sqlReads
  assert.equal(calls.length, 0)
  buttons().at(-1).props.onClick()
  assert.equal(submitted, 0)
  buttons()[0].props.onClick()
  await nextTick()
  await nextTick()
  assert.deepEqual(calls, ['SELECT * FROM user_log WHERE id = 1 LIMIT 11'])
  ui.all().find(el => el.type === 'input').props['onUpdate:modelValue']('user_log')
  await nextTick()
  assert.equal(sqlReads, initialReads, 'preview and confirmation should reuse the displayed SQL')
  buttons().at(-1).props.onClick()
  assert.equal(submitted, 1)
})
