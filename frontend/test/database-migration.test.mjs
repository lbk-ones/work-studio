import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const mysql = { id: 'sales', name: 'sales', engine: 'mysql', readOnly: true, agentId: 'local' }
const postgres = { id: 'archive', name: 'archive', engine: 'postgresql', production: true, agentId: 'agent' }
const file = { id: 'file', name: 'file', engine: 'sqlite', database: 'work.db', agentId: 'local' }
const profiles = [mysql, postgres, file, { ...file, id: 'mem', database: ':memory:' }, { engine: 'redis', id: 'redis' }]
const side = (profile, table) => ({
  profile, connection: { sessionId: profile.id, readOnly: true, inTransaction: false },
  catalog: profile.engine === 'sqlite' ? 'main' : 'db', schema: profile.engine === 'postgresql' ? 'public' : '', table,
})
const metadata = sessionId => ({
  sessionId, readOnly: true, inTransaction: false, columns: sessionId === 'sales'
    ? [{ name: 'ID', type: 'BIGINT' }, { name: 'body', type: 'VARCHAR', nullable: true }]
    : [{ name: 'id', type: 'BIGINT' }, { name: 'title', type: 'VARCHAR', nullable: true }, { name: 'gen', type: 'INT', generated: true }],
})
const result = { status: 'completed', elapsedMs: 2350, message: '', sessionId: 'sales', committed: 1005, rows: 1005, outcome: 'committed' }
function pending() {
  let resolve
  const promise = new Promise(r => { resolve = r })
  return { promise, resolve }
}

async function setup(t, to = postgres, prepare) {
  const active = ref(true), busy = [], sends = [], events = [], stops = [], cancels = [], reads = [], closes = []
  const env = globalThis.migrationTest = {
    api: {
      async DatabaseMigrationPreview(req) {
        sends.push(['preview', req])
        const columns = req.mapping.map(m => m.target)
        return {
          columns, token: 'preview-token', targetName: to.name + ' / target', batchSize: req.batchSize,
          rows: [['9007199254740993', ''], ['4', null]].map(row => row.slice(0, columns.length)),
          more: true, clipped: true, warnings: ['将显式写入编号'], production: to.production,
        }
      },
      async DatabaseMigrate(req) { sends.push(['write', req]); return result },
      async DatabaseStopTransfer(id) { stops.push(id) },
    },
    db: {
      async run(id, req) { reads.push([id, req]); return metadata(id) },
      async cancel(id) { cancels.push(id) },
      async close(id) { closes.push(id) },
    },
    on(name, listener) { assert.equal(name, 'database:migration'); events.push(listener); return () => events.pop() },
  }
  prepare?.(env)
  t.after(() => { delete globalThis.migrationTest })
  const View = await databaseComponent(t, 'DatabaseMigration', {
    '../studio': 'export const api=globalThis.migrationTest.api, errorText=e=>e.message',
    './api': 'export const db=globalThis.migrationTest.db',
    './DatabaseTarget.vue': 'import {h} from "vue"; export default (_, {attrs})=>h("picker", attrs)',
    '@wailsio/runtime': 'export const Events={On:globalThis.migrationTest.on}',
  })
  const ui = mountClient(t, () => active.value && h(View, { profiles, agents: new Map(), initialProfile: 'sales', onBusy: value => busy.push(value) }), app => {
    for (const c of ['input', 'select', 'checkbox', 'option']) app.component('el-' + c, (_, { attrs, slots }) => h('mock-' + c, attrs, slots.default?.()))
  })
  const text = el => ui.all(el).map(n => n.text).join('').trim()
  const by = name => ui.all().find(n => n.props['aria-label'] === name || n.type === 'button' && text(n) === name)
  const pick = label => ui.all().find(n => n.type === 'picker' && n.props.label === label)
  const select = async (label, value) => { pick(label).props['onUpdate:modelValue'](value); await settle() }
  const set = async (name, value) => { by(name).props['onUpdate:modelValue'](value); await settle() }
  const click = async name => {
    const el = by(name)
    assert.ok(el, 'action missing ' + name)
    assert.ok(!el.props.disabled, 'disabled ' + name)
    el.props.onClick()
    await settle()
  }
  const approve = async () => {
    ui.all().find(el => el.type === 'mock-checkbox').props['onUpdate:modelValue'](true)
    if (to.production) await set('生产传输确认表名','target')
    await settle()
  }
  await select('源端', side(mysql, 'source'))
  await select('目标端', side(to, 'target'))
  return { active, busy, sends, events, stops, cancels, reads, closes, env, text, by, pick, select, set, click, approve }
}

test('migration maps named columns, never offers read-only or memory destinations and requires exact production approval', async t => {
  const ui = await setup(t)
  assert.deepEqual(ui.pick('目标端').props.profiles.map(p => p.id), ['archive', 'file'])
  assert.deepEqual(ui.pick('源端').props.profiles.map(p => p.id), ['sales', 'archive', 'file'])
  assert.deepEqual(ui.busy, [true, false])
  assert.deepEqual(ui.reads.map(([id, req]) => [id, req.action]), [['sales','describe'], ['archive','describe']])
  assert.equal(ui.by('传输映射 ID').props['model-value'], 'id')
  assert.ok(!ui.by('传输映射 body').props['model-value'])
  await ui.set('传输映射 body', 'title')
  await ui.click('校验并预览')
  assert.match(ui.text(), /9007199254740993/)
  assert.match(ui.text(), /空字符串NULL/)
  assert.match(ui.text(), /生产环境/)
  assert.ok(ui.by('开始传输').props.disabled)
  await ui.approve()
  await ui.set('生产传输确认表名','TARGET')
  ui.by('开始传输').props.onClick()
  await settle()
  assert.equal(ui.sends.length, 1)
  await ui.set('生产传输确认表名','target')
  await ui.click('开始传输')
  const [kind, req] = ui.sends.at(-1)
  assert.equal(kind, 'write')
  assert.equal(req.token, 'preview-token')
  assert.equal(req.sourceProfileId, 'sales')
  assert.equal(req.targetProfileId, 'archive')
  assert.equal(req.confirmed, true)
  assert.deepEqual(req.mapping, [{ source: 'ID', target: 'id' }, { source: 'body', target: 'title' }])
  assert.match(ui.text(), /传输完成/)
  assert.ok(!ui.by('开始传输'))
})

test('changing mode, mapping or the selected table invalidates a migration preview and previous approval', async t => {
  const ui = await setup(t)
  await ui.click('校验并预览')
  await ui.approve()
  await ui.set('传输事务模式','batch')
  assert.ok(!ui.by('开始传输'))
  assert.match(ui.text(), /之前的批次仍会保留/)
  await ui.click('全部跳过')
  assert.ok(ui.by('校验并预览').props.disabled)
  await ui.click('按顺序')
  await ui.click('校验并预览')
  assert.ok(ui.by('开始传输').props.disabled)
  assert.equal(ui.sends.at(-1)[1].mode, 'batch')
  await ui.select('目标端',side(postgres,'replacement'))
  assert.ok(!ui.by('开始传输'))
  assert.equal(ui.reads.at(-1)[1].table,'replacement')
})

test('migration cancellation waits for the actual write outcome, including a completed final commit', async t => {
  const ui = await setup(t)
  await ui.click('校验并预览')
  await ui.approve()
  const op = pending()
  ui.env.api.DatabaseMigrate = () => op.promise
  await ui.click('开始传输')
  ui.events[0]({data:{ ...result, sessionId:'other', stage:'无关事件' }})
  await settle()
  assert.doesNotMatch(ui.text(), /无关事件/)
  ui.events[0]({data:{ ...result, committed:0, stage:'目标事务' }})
  await settle()
  assert.match(ui.text(), /目标事务/)
  await ui.click('取消传输')
  assert.deepEqual(ui.stops,['sales'])
  assert.equal(ui.busy.at(-1),true)
  op.resolve(result)
  await settle()
  assert.equal(ui.busy.at(-1),false)
  assert.match(ui.text(), /传输完成/)
})

test('partial writes and lost responses are explicit; file target releases its retired inspection', async t => {
  const ui = await setup(t,file)
  ui.env.api.DatabaseMigrate = async () => ({ ...result, status:'failed', outcome:'partial', rows:40, committed:40, message:'冲突', targetClosed:true })
  await ui.click('校验并预览')
  await ui.approve()
  await ui.click('开始传输')
  assert.match(ui.text(), /已提交的批次仍保留/)
  assert.match(ui.text(), /已确认提交 40 行/)
  assert.match(ui.text(), /检查连接已释放/)
  assert.equal(ui.pick('目标端').props.modelValue,undefined)
  await ui.select('目标端',side(file,'target'))
  await ui.click('校验并预览')
  await ui.approve()
  ui.env.api.DatabaseMigrate = async () => { throw new Error('失联') }
  await ui.click('开始传输')
  assert.match(ui.text(), /结果不确定/)
  assert.match(ui.text(), /失联/)
})

test('late previews do not survive target changes and unmount closes inspectors after cancellation', async t => {
  const ui = await setup(t)
  const op = pending()
  ui.env.api.DatabaseMigrationPreview = () => op.promise
  await ui.click('校验并预览')
  await ui.select('目标端',side(postgres,'changed'))
  op.resolve({token:'obsolete'})
  await settle()
  assert.deepEqual(ui.stops,['sales'])
  assert.ok(!ui.by('开始传输'))
  assert.equal(ui.reads.at(-1)[1].table,'changed')
  const pendingAgain = pending()
  ui.env.api.DatabaseMigrationPreview = () => pendingAgain.promise
  await ui.click('校验并预览')
  ui.active.value=false
  await settle()
  assert.equal(ui.events.length,0)
  assert.deepEqual(ui.closes,[])
  pendingAgain.resolve({})
  await settle()
  assert.deepEqual(ui.closes,['sales','archive'])
})
