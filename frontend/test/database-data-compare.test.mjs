import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, reactive } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

function side(name) {
  return {
    profile: { id: name, name, engine: 'mysql', production: name === 'prod' },
    connection: { sessionId: name, readOnly: true, inTransaction: false }, catalog: 'db', schema: '', table: 'rows',
  }
}
function metadata(sessionId) {
  return {
    sessionId, readOnly: true, columns: [{ name: 'ID', type: 'BIGINT', primaryKey: true }, { name: 'TITLE', type: 'VARCHAR' }],
    indexes: [{ name: 'u_title', unique: true, columns: ['TITLE'] }],
  }
}
const diff = {
  sourceRows: 3, targetRows: 3, equal: 1, sourceOnly: 1, different: 1, targetOnly: 1, elapsedMs: 150,
  preview: [
    { kind: 'different', key: 'ID = 9007199254740993', fields: [{ column: 'TITLE', source: '', target: null }] },
    { kind: 'target', key: 'ID = 2', fields: [{ column: 'TITLE', source: null, target: 'old', clipped: true }], omitted: 3 },
  ],
  sql: 'INSERT INTO review', deletes: 'DELETE FROM review',
}
function pending() {
  let resolve
  const promise = new Promise(r => { resolve = r })
  return { promise, resolve }
}
async function setup(t, change) {
  const events = [], busy = [], descriptions = [], calls = [], stops = [], copy = [], saves = [], cancels = []
  const props = reactive({ source: side('dev'), target: side('prod') })
  const env = globalThis.rowCompareTest = {
    api: {
      async DatabaseCompareRows(req) { calls.push(req); return diff },
      async DatabaseStopTransfer(id) { stops.push(id) },
      async DatabaseSaveScript(req) { saves.push(req); return 'review.sql' },
    },
    db: {
      async run(id, req) { descriptions.push([id, req.table]); return metadata(id) },
      async cancel(id) { cancels.push(id) },
    },
    on(key, listener) { assert.equal(key, 'database:compare-rows'); events.push(listener); return () => events.pop() },
    async copy(text) { copy.push(text) },
  }
  t.after(() => { delete globalThis.rowCompareTest })
  change?.(props, env)
  const Dialog = await databaseComponent(t, 'DataCompare', {
    '../studio': 'const x=globalThis.rowCompareTest; export const api=x.api, copyText=x.copy, errorText=e=>e.message, useStudio=()=>({tell(){}})',
    './api': 'export const db=globalThis.rowCompareTest.db',
    '@wailsio/runtime': 'export const Events={On:globalThis.rowCompareTest.on}',
  })
  const ui = mountClient(t, () => h(Dialog, { ...props, onBusy: active => busy.push(active) }))
  await settle()
  const text = el => ui.all(el).map(node => node.text).join('').trim()
  const by = label => ui.all().find(el => el.props['aria-label'] === label || el.type === 'button' && text(el) === label)
  const click = async label => {
    const el = by(label)
    assert.ok(el, 'missing action ' + label)
    assert.ok(!el.props.disabled, 'disabled ' + label)
    el.props.onClick()
    await settle()
  }
  const set = async (label, value) => {
    const el = by(label)
    if (el.type === 'input') el.value = value
    el.props['onUpdate:modelValue'](value)
    await settle()
  }
  return { props, env, events, busy, descriptions, calls, stops, copy, saves, cancels, text, by, click, set }
}

test('row comparison chooses a primary key, distinguishes missing/empty/NULL and isolates delete review', async t => {
  const ui = await setup(t)
  assert.deepEqual(ui.busy, [true, false])
  assert.deepEqual(ui.descriptions, [['dev', 'rows'], ['prod', 'rows']])
  await ui.click('开始数据对比')
  assert.deepEqual(ui.calls[0].keys, ['ID'])
  assert.equal(ui.calls[0].limit, 100000)
  assert.match(ui.text(), /空字符串NULL/)
  assert.match(ui.text(), /9007199254740993/)
  await ui.set('样本类型', 'target')
  assert.match(ui.text(), /—old/)
  assert.match(ui.text(), /3 个字段未预览/)
  assert.ok(!ui.by('待审核 SQL'))
  await ui.click('新增与更新 SQL')
  assert.match(ui.text(), /生产环境/)
  await ui.click('复制 SQL')
  await ui.click('单独审核删除 SQL')
  assert.match(ui.text(), /级联影响/)
  await ui.click('另存 SQL')
  assert.deepEqual(ui.copy, [diff.sql])
  assert.deepEqual(ui.saves, [{ name: 'rows-delete-review.sql', sql: diff.deletes }])
  ui.props.target.table = 'next'
  await settle()
  assert.ok(!ui.by('待审核 SQL'))
  assert.ok(!ui.by('复制 SQL'))
  assert.deepEqual(ui.descriptions.at(-1), ['prod', 'next'])
})

test('typed key filters preserve big integers, switching keys and limits invalidates old data', async t => {
  const ui = await setup(t)
  await ui.click('添加筛选')
  assert.ok(ui.by('开始数据对比').props.disabled)
  await ui.set('筛选运算符 1', '>=')
  await ui.set('筛选值 1', '9007199254740993')
  await ui.click('开始数据对比')
  assert.deepEqual(ui.calls[0].filters, [{ column: 'ID', operator: '>=', value: '9007199254740993' }])
  await ui.set('单表行数上限', 50000)
  assert.ok(!ui.by('差异样本'))
  ui.by('选用主键或唯一索引').props.onChange(1)
  await settle()
  assert.ok(!ui.by('筛选值 1'))
  await ui.click('开始数据对比')
  assert.deepEqual(ui.calls[1].keys, ['TITLE'])
  assert.equal(ui.calls[1].limit, 50000)
  await ui.click('移除键字段 TITLE')
  assert.ok(ui.by('开始数据对比').props.disabled)
})

test('the key picker accepts field names, disables existing keys and permits re-adding a removed field', async t => {
  const ui = await setup(t)
  const picker = () => ui.by('添加键字段').props
  const disabled = name => picker().options.find(o => o.value === name).disabled
  assert.ok(disabled('ID'))
  assert.ok(!disabled('TITLE'))
  picker().onChange('TITLE')
  await settle()
  assert.ok(disabled('TITLE'))
  await ui.click('移除键字段 TITLE')
  assert.ok(!disabled('TITLE'))
  picker().onChange('TITLE')
  await settle()
  await ui.click('开始数据对比')
  assert.deepEqual(ui.calls[0].keys, ['ID', 'TITLE'])
})

test('progress is session scoped, cancellation and target changes suppress late responses until both settle', async t => {
  const ui = await setup(t)
  const op = pending(), stop = pending()
  ui.env.api.DatabaseCompareRows = () => op.promise
  ui.env.api.DatabaseStopTransfer = id => { ui.stops.push(id); return stop.promise }
  await ui.click('开始数据对比')
  const event = sessionId => ui.events[0]({ data: { sessionId, stage: '已读分批', sourceRows: 501, targetRows: 503, differences: 2, elapsedMs: 100 } })
  event('other')
  await settle()
  assert.doesNotMatch(ui.text(), /已读分批/)
  event('dev')
  await settle()
  assert.match(ui.text(), /已读分批/)
  await ui.click('取消数据对比')
  ui.props.target.table = 'another'
  op.resolve(diff)
  await settle()
  assert.equal(ui.busy.at(-1), true)
  assert.equal(ui.descriptions.length, 2)
  assert.deepEqual(ui.stops, ['dev'])
  stop.resolve()
  await settle()
  assert.equal(ui.busy.at(-1), false)
  assert.deepEqual(ui.descriptions.at(-1), ['prod', 'another'])
  assert.ok(!ui.by('差异样本'))
})

test('invalid and transactional sessions cannot start; missing metadata and failed comparison can retry', async t => {
  const ui = await setup(t, props => { props.target.connection.inTransaction = true })
  assert.equal(ui.descriptions.length, 0)
  assert.match(ui.text(), /没有活动事务/)
  ui.env.db.run = async () => { throw new Error('metadata unavailable') }
  ui.props.target.connection.inTransaction = false
  await settle()
  assert.match(ui.text(), /metadata unavailable/)
  ui.env.db.run = async id => metadata(id)
  await ui.click('重新读取字段')
  ui.env.api.DatabaseCompareRows = async () => { throw new Error('重复键') }
  await ui.click('开始数据对比')
  assert.match(ui.text(), /重复键/)
  assert.ok(!ui.by('差异样本'))
  assert.equal(ui.busy.at(-1), false)
})

test('stopping metadata reads cancels both inspection sessions without starting data comparison', async t => {
  const op = pending()
  const ui = await setup(t, (_, env) => { env.db.run = () => op.promise })
  await ui.click('取消数据对比')
  assert.deepEqual(ui.cancels, ['dev', 'prod'])
  op.resolve(metadata('dev'))
  await settle()
  assert.match(ui.text(), /已停止/)
  assert.equal(ui.calls.length, 0)
  assert.equal(ui.busy.at(-1), false)
})
