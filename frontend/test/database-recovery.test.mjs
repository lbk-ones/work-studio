import { test, after } from 'node:test'
import assert from 'node:assert/strict'
import { fileURLToPath } from 'node:url'
import { setImmediate as settle } from 'node:timers/promises'
import { effectScope, reactive, nextTick, h } from 'vue'
import { createServer } from 'vite'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const server = await createServer({
  root: fileURLToPath(new URL('../', import.meta.url)), configFile: false, logLevel: 'silent',
  server: { middlewareMode: true, hmr: false, watch: null }, optimizeDeps: { noDiscovery: true },
  plugins: [{
    name: 'recovery-test', enforce: 'pre',
    resolveId(id) {
      if (id === './api' || id === 'mock:db') return '\0mock:db'
      if (id === '../studio' || id === 'mock:studio') return '\0mock:studio'
    },
    load(id) {
      if (id === '\0mock:db') return 'export const db = {}, localDatabaseID = "local"; export class DatabaseError extends Error {}'
      if (id === '\0mock:studio') return 'export const api = {}, errorText = e => e.message'
    },
  }],
})
after(() => server.close())
const { useWorkspace } = await server.ssrLoadModule('/src/database/workspace.ts')
const { flushRecoveries, onRecoveryActive } = await server.ssrLoadModule('/src/database/recoveryLifecycle.ts')
const { defaultView, draftDelta } = await server.ssrLoadModule('/src/database/recovery.ts')
const { api } = await server.ssrLoadModule('mock:studio')
const { db } = await server.ssrLoadModule('mock:db')
const enabled = { draftDays: 7, historyDays: 30, historyLimit: 500 }
const disabled = { draftDays: 0, historyDays: 0, historyLimit: 100 }
const entry = () => ({ time: Date.now(), duration: 0.5, sql: 'SELECT 1;', scope: 'demo', mode: 'statement', inTransaction: true, error: 'secret error details' })
function workspace(t, recovery) {
  const calls = []
  const session = reactive({
    profile: { id: 'p', engine: 'mysql', name: 'Work', user: 'machine-account' },
    connection: { sessionId: 'abc', catalog: 'demo', inTransaction: false },
    busy: '', expired: false, transaction: false, recovery,
  })
  const scope = effectScope()
  t.after(() => scope.stop())
  db.run = () => assert.fail('Opening the workspace must not execute any query')
  api.DatabaseRecoveredHistory = () => assert.fail('History was requested before opening the pane')
  api.DatabaseSaveRecovery = async (id, delta) => {
    assert.equal(id, 'p')
    calls.push(JSON.parse(JSON.stringify(delta)))
    return 'revision-' + calls.length
  }
  return { session, calls, ...scope.run(() => useWorkspace(session)) }
}

test('the default never writes SQL and opt-in autosaves only changes, including a cleared draft', async t => {
  const activity = []
  onRecoveryActive(enabled => activity.push(enabled))
  t.after(() => onRecoveryActive())
  const ws = workspace(t)
  const item = ws.tab.value
  item.sql = 'SELECT 99'
  ws.recovery.record(entry())
  await ws.session.saveRecovery()
  assert.equal(ws.calls.length, 0)
  await ws.recovery.flush(enabled)
  assert.equal(ws.calls[0].drafts[0].sql, item.sql)
  assert.deepEqual(ws.calls[0].history, [])
  assert.deepEqual(activity, [false, true])
  item.results = [{ id: 2, cursor: 'server cursor', rows: [['sensitive data']] }]
  item.transaction = true
  await flushRecoveries()
  assert.equal(ws.calls.length, 1, 'transient result and transaction changes must not trigger autosave')
  item.viewState = { ...defaultView(), ratio: 42 }
  await flushRecoveries()
  assert.equal(ws.calls.length, 2)
  assert.equal(ws.calls[1].revision, 'revision-1')
  assert.equal(ws.calls[1].drafts[0].id, ws.calls[0].drafts[0].id)
  assert.equal(ws.calls[1].drafts[0].ratio, 42)
  assert.ok(!('sql' in ws.calls[1].drafts[0]), 'position changes must omit unchanged SQL')
  for (let i = 0; i < 80; i++) { item.sql = 'SELECT ' + i; await nextTick() }
  assert.equal(ws.calls.length, 2)
  item.sql = ''
  const log = entry()
  ws.recovery.record(log)
  await ws.session.saveRecovery()
  assert.equal(ws.calls[2].drafts[0].sql, '')
  assert.equal(ws.calls[2].history[0].failed, true)
  assert.equal(ws.calls[2].history[0].id, log.id)
  assert.doesNotMatch(JSON.stringify(ws.calls), /sensitive data|server cursor|machine-account|secret error details|transaction/i)
  await ws.recovery.flush(disabled)
  item.sql = 'SELECT 789'
  await flushRecoveries()
  await ws.session.saveRecovery()
  assert.equal(ws.calls.length, 4)
  assert.deepEqual(activity, [false, true, false])
})

test('restore is local, preserves layout and closed tabs and cannot replay SQL or switch scope', async t => {
  const layout = { ...defaultView(), activeRight: true, ratio: 61, right: { top: 88, left: 42, anchor: 3, head: 4 } }
  const draft = { ...layout, id: 'first', title: '查询 4', scope: 'old / app', sql: 'SELECT 4', split: true }
  const ws = workspace(t, { revision: 'prev', options: enabled, drafts: [
    draft, { ...draft, id: 'second', title: 'my saved query', scriptId: 'original', revision: 'script1', active: true },
    { ...draft, id: 'third', title: 'dangerous', closed: true, sql: 'DROP TABLE t' },
  ] })
  await nextTick()
  assert.equal(ws.tab.value.title, 'my saved query')
  assert.equal(ws.tab.value.script.id, 'original')
  assert.equal(ws.tab.value.origin, 'old / app')
  assert.equal(ws.tab.value.split, true)
  assert.deepEqual(ws.tab.value.viewState, layout)
  assert.equal(ws.closedScripts.value[0].sql, 'DROP TABLE t')
  assert.equal(ws.session.connection.catalog, 'demo')
  assert.equal(ws.session.drafts, true)
  assert.equal(ws.history.value.length, 0)
  assert.equal(ws.tab.value.results.length, 0)
  assert.equal(ws.calls.length, 0)
  await ws.session.saveRecovery()
  assert.equal(ws.calls.length, 0)
  ws.forgetScript(ws.closedScripts.value[0])
  const tab = ws.newTab('query')
  assert.equal(tab.title, '查询 5')
  await ws.session.saveRecovery()
  assert.deepEqual(ws.calls[0].drafts.map(row => row.sql), [undefined, undefined, ''])
  assert.equal(ws.calls[0].revision, 'prev')
})

test('a burst of typing triggers just one local write and idle workspaces stop cleanly', async t => {
  t.mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 10000 })
  const ws = workspace(t, { revision: 'initial', options: enabled, drafts: null })
  for (let i = 0; i < 6; i++) {
    ws.tab.value.sql = 'SELECT ' + i
    await nextTick()
    t.mock.timers.tick(100)
  }
  assert.equal(ws.calls.length, 0)
  t.mock.timers.tick(651)
  await settle()
  assert.equal(ws.calls.length, 1)
  assert.equal(ws.calls[0].drafts[0].sql, 'SELECT 5')
  assert.equal(ws.recovery.state.pending, false)
  t.mock.timers.tick(10000)
  await settle()
  assert.equal(ws.calls.length, 1)
})

test('credentials, private URIs and excessive text never enter the bridge', async t => {
  const ws = workspace(t, { revision: 'x', options: enabled })
  ws.tab.value.sql = "alter user x identified BY 'new-password'"
  ws.newTab('query', 'SELECT 1 FROM t', undefined, 'password')
  ws.newTab('query', 'SELECT * FROM t')
  ws.newTab('query', '大'.repeat(2800000))
  for (const sql of ['AUTH x', "select 'mysql://user:pass@localhost'", "SET TOKEN='x'", 'x'.repeat(262145)])
    ws.recovery.record({ ...entry(), sql })
  await assert.rejects(ws.session.saveRecovery(), /3 个查询标签/)
  assert.deepEqual(ws.calls[0].drafts.map(row => row.sql), ['SELECT * FROM t'])
  assert.equal(ws.calls[0].history.length, 0)
  assert.equal(ws.recovery.state.skippedLogs, 4)
  assert.equal(ws.recovery.state.skipped, 3)
})

test('Unicode in credential markers or a URI cannot reject unrelated drafts and history', async t => {
  const ws = workspace(t, { revision: 'x', options: enabled })
  const safe = 'SELECT to\u212Aen_count, pa\u017F\u017Fword_count FROM metrics'
  const rejected = [
    'SELECT to\u212Aen FROM t', 'SELECT pa\u017F\u017Fword FROM t', 'SELECT acce\u017Fs_\u212Aey FROM t',
    'SELECT ' + ' '.repeat(4096) + 'MA\u017FTERAuth FROM t',
    "SELECT 'test://u:p\u00A0p@localhost'",
  ]
  ws.tab.value.sql = safe
  ws.recovery.record({ ...entry(), sql: safe })
  for (const sql of rejected) {
    ws.newTab('query', sql)
    ws.recovery.record({ ...entry(), sql })
  }
  await assert.rejects(ws.session.saveRecovery(), /5 个查询标签/)
  assert.deepEqual(ws.calls[0].drafts.map(row => row.sql), [safe])
  assert.deepEqual(ws.calls[0].history.map(row => row.sql), [safe])
  assert.equal(ws.recovery.state.skippedLogs, rejected.length)
})

test('layout saves skip the full tail of a workspace without visiting any extra SQL', () => {
  const open = Array.from({ length: 64 }, (_, i) => ({ recoveryId: 'open-' + i, title: '', origin: '', sql: 'SELECT ' + i }))
  let scans = 0
  const body = 'x'.repeat(1 << 20)
  const closed = Array.from({ length: 16 }, (_, i) => ({
    recoveryId: 'closed-' + i, title: '', origin: '', get sql() { scans++; return body },
  }))
  let prior = draftDelta(open, closed, open[0], new Map()).kept
  for (let i = 0; i < 20; i++) {
    open[0].viewState = { ...defaultView(), ratio: i + 30 }
    const delta = draftDelta(open, closed, open[0], prior)
    assert.equal(delta.drafts.length, 64)
    assert.equal(delta.skipped, 16)
    assert.ok(delta.drafts.every(d => !('sql' in d)))
    prior = delta.kept
  }
  assert.equal(scans, 0)
  const more = draftDelta(open.slice(1), closed, open[1], prior)
  assert.equal(more.skipped, 15)
  assert.equal(more.drafts.at(-1).sql, body)
  assert.equal(more.drafts.at(-1).closed, true)
})

test('only measure rejected large UTF-8 bodies again on a text change, never acknowledge skipped SQL', t => {
  const mib = 1 << 20
  const large = reactive({ recoveryId: 'large', title: '', origin: '', sql: 'x'.repeat(6 * mib) })
  const tail = reactive({ recoveryId: 'tail', title: '', origin: '', sql: '大'.repeat(mib) })
  const noSpace = reactive({ recoveryId: 'extra', title: '', origin: '', sql: 'x'.repeat(3 * mib) })
  const encode = TextEncoder.prototype.encode
  const measurements = []
  t.mock.method(TextEncoder.prototype, 'encode', function(text) {
    if (text?.length >= mib) measurements.push(text.length / mib)
    return encode.call(this, text)
  })
  let prior = new Map()
  function save() {
    const result = draftDelta([large], [tail, noSpace], large, prior)
    prior = result.kept
    return result
  }
  for (let i = 0; i < 10; i++) {
    tail.viewState = { ...defaultView(), ratio: i + 30 }
    assert.equal(save().skipped, 2)
    assert.deepEqual([...prior.keys()], ['large'])
  }
  assert.deepEqual(measurements, [6, 1])
  // Same UTF-16 length, different byte length. The previously rejected
  // body must be included in full now that it fits.
  tail.sql = 'a'.repeat(mib)
  assert.equal(save().drafts[1].sql, tail.sql)
  assert.deepEqual(measurements, [6, 1, 1])
  tail.sql = 'AUTH ' + 'a'.repeat(mib - 5)
  assert.equal(save().skipped, 2)
  assert.ok(!prior.has('tail'))
  tail.sql = 'a'.repeat(mib)
  assert.equal(save().drafts[1].sql, tail.sql)
  large.sql = ''
  assert.equal(save().drafts[2].sql, noSpace.sql)
  assert.deepEqual(measurements, [6, 1, 1, 1, 3])
})

test('URI filtering preserves every previous credential split including repeated colons', () => {
  const old = /:\/\/[^\s/@]+:[^\s/@]+@/
  const item = { recoveryId: 'x', title: '', origin: '', sql: '' }
  const skipped = sql => {
    item.sql = sql
    return draftDelta([item], [], item, new Map()).skipped === 1
  }
  for (const a of ['a', ':', '', 'a:', '::', 'a b', '/a', '@a']) {
    for (const b of ['b', ':', '', 'b:', '::', 'b c', 'b/c', 'b@c']) {
      const sql = "SELECT 'test://" + a + ':' + b + "@host'"
      assert.equal(skipped(sql), old.test(sql), sql)
    }
  }
  const long = 'test://localhost?at=' + '10:10:10,'.repeat(8192)
  assert.equal(skipped(long), false)
  assert.equal(skipped(long + '@host'), true)
})

test('serializes a concurrent save, retries failed writes and leaves later history intact', async t => {
  const ws = workspace(t, { revision: 'prior', options: enabled })
  const barrier = Promise.withResolvers()
  const store = api.DatabaseSaveRecovery
  api.DatabaseSaveRecovery = async (id,delta) => {
    const result = await store(id, delta)
    if (ws.calls.length === 1) await barrier.promise
    return result
  }
  ws.tab.value.sql = 'SELECT 1'
  ws.recovery.record(entry())
  const first = ws.recovery.flush()
  await settle()
  ws.tab.value.sql = 'SELECT 2'
  ws.recovery.record({ ...entry(), sql: 'SELECT 2' })
  const second = flushRecoveries()
  await settle()
  assert.equal(ws.calls.length, 1)
  barrier.resolve()
  await Promise.all([first, second])
  assert.equal(ws.calls[1].revision, 'revision-1')
  assert.equal(ws.calls[1].drafts[0].sql, 'SELECT 2')
  assert.deepEqual(ws.calls[1].history.map(row => row.sql), ['SELECT 2'])
  ws.tab.value.sql = 'SELECT 3'
  api.DatabaseSaveRecovery = async () => { throw new Error('write error') }
  await assert.rejects(flushRecoveries(), /write error/)
  assert.equal(ws.recovery.state.error, 'write error')
  api.DatabaseSaveRecovery = store
  await flushRecoveries()
  assert.equal(ws.calls[2].revision, 'revision-2')
  assert.equal(ws.calls[2].drafts[0].sql, 'SELECT 3')
  assert.equal(ws.recovery.state.error, '')
  api.DatabaseRecoveredHistory = async () => ws.calls.flatMap(delta => delta.history).reverse()
  const records = await ws.recovery.load()
  assert.deepEqual(records.map(row => row.sql), ['SELECT 2', 'SELECT 1;'])
  assert.match(records[0].error, /执行失败/)
  assert.equal(records[0].inTransaction, false)
  await ws.recovery.flush(undefined, true)
  assert.equal(ws.calls[3].clearHistory, true)
  assert.equal(ws.calls[3].replaceDrafts, false)
})

test('the final flush waits for edits and history arriving during its own desktop write', async t => {
  const ws = workspace(t, { revision: 'prior', options: enabled })
  const started = Promise.withResolvers(), done = Promise.withResolvers()
  const store = api.DatabaseSaveRecovery
  api.DatabaseSaveRecovery = async (id, delta) => {
    const response = await store(id, delta)
    if (ws.calls.length === 1) { started.resolve(); await done.promise }
    return response
  }
  ws.tab.value.sql = 'SELECT 1'
  const closing = flushRecoveries()
  await started.promise
  ws.tab.value.sql = 'SELECT 2'
  ws.recovery.record({ ...entry(), sql: 'SELECT 2' })
  done.resolve()
  await closing
  assert.equal(ws.calls.length, 2)
  assert.equal(ws.calls[1].revision, 'revision-1')
  assert.equal(ws.calls[1].drafts[0].sql, 'SELECT 2')
  assert.deepEqual(ws.calls[1].history.map(row => row.sql), ['SELECT 2'])
  assert.equal(ws.recovery.state.pending, false)
})

async function notebook(t, history, recovery) {
  const Notebook = await databaseComponent(t, 'Notebook', {
    './api': 'export const db = { notes: async () => "" }',
    '../studio': 'export const useStudio=()=>({}), errorText=String, copyText=()=>{}',
    '../components/Modal.vue': 'import { h } from "vue"; export default (_, {slots}) => h("modal", [slots.default(),slots.footer()])',
  })
  const { all, find } = mountClient(t, () => h(Notebook, {
    profile: { id: 'p', name: 'test' }, initial: 'history', sql: '', history, recovery, scope: 'demo', origin: '',
    onClear: () => history.splice(0),
  }), app => {
    app.component('ElButton', (_, { slots, attrs }) => h('action', attrs, slots.default?.()))
    app.component('ElInput', () => null)
  })
  const content = node => (node.text || '') + node.childNodes.map(content).join('')
  const click = async text => {
    const button = all().find(node => node.type === 'action' && content(node).includes(text))
    assert.ok(button, text)
    await button.props.onClick()
    await settle()
  }
  await settle()
  return { all, find, click }
}

test('retention changes discard older history responses even when they arrive after saving', async t => {
  const first = Promise.withResolvers()
  let reads = 0
  const recovery = {
    state: reactive({ options: enabled }),
    load: async () => ++reads === 1 ? first.promise : [],
    flush: async options => { recovery.state.options = options },
  }
  const { all, find, click } = await notebook(t, [], recovery)
  await click('本地记录设置')
  const days = all().find(node => node.props['aria-label'] === '历史保留时间')
  days.props['onUpdate:modelValue'](0)
  await nextTick()
  await click('保存设置')
  await click('确认更改并删除旧副本')
  first.resolve([{ ...entry(), id: 'removed' }])
  await settle()
  assert.equal(reads, 2)
  assert.equal(find('record-list').children.some(node => node.type === 'button'), false)
  assert.equal(find('note-detail'), undefined)
})

test('notebook merges and filters history without duplicate records, then clears both stores', async t => {
  const history = reactive([{ ...entry(), id: 'one' }])
  const calls = []
  const recovery = {
    state: { options: enabled },
    load: async () => history.length ? [history[0], { ...entry(), id: 'two', sql: 'SELECT 2', error: '' }] : [],
    flush: async (...args) => calls.push(args),
  }
  const { all, find, click } = await notebook(t, history, recovery)
  assert.equal(find('record-list').children.length, 2)
  const status = all().find(node => node.props['aria-label'] === '执行状态')
  status.props['onUpdate:modelValue']('failed')
  await nextTick()
  assert.equal(find('record-list').children.length, 1)
  await click('清空历史')
  await click('确认清空')
  assert.equal(history.length, 0)
  assert.deepEqual(calls, [[undefined, true]])
  await click('本地记录设置')
  const days = all().find(node => node.props['aria-label'] === '恢复查询草稿')
  days.props['onUpdate:modelValue'](0)
  await nextTick()
  await click('保存设置')
  assert.equal(calls.length, 1)
  await click('确认更改并删除旧副本')
  assert.equal(calls[1][0].draftDays, 0)
})
