import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import {
  columnTitle, detailPage, displayCell, listPage, middlewareRequest, warningCell,
} from '../src/middleware/browser.ts'

const profile = (engine, name, agentId = 'local') => ({
  id: engine, engine, name, agentId, driverId: engine + '@builtin', host: '127.0.0.1', port: 9999,
  database: '', group: '工具', readOnly: true,
})
const kafka = profile('kafka', '事件总线')
const nacos = profile('nacos', '注册中心', 'node')
const rabbit = profile('rabbitmq', '任务通知')
const rocket = profile('rocketmq', '交易路由')
const sql = profile('postgresql', '报表数据库')
const data = (cols, rows, more = false, message = '') => ({
  columns: cols.map(name => ({ name })), rows, more, message, elapsedMs: 6,
})
const connected = id => ({ sessionId: 'session-' + id, version: '1.0', readOnly: true })
function deferred() {
  let resolve, reject
  const promise = new Promise((r, j) => { resolve = r; reject = j })
  return { promise, resolve, reject }
}

test('fixed middleware operations, page limits and string counters', () => {
  const queries = [
    ['kafka', 'groups'], ['rocketmq', 'brokers'], ['rabbitmq', 'exchanges'], ['nacos', 'configs'],
  ]
  for (const [product, tab] of queries) {
    const request = middlewareRequest(product, { ...listPage(tab), search: ' x ', offset: 50 })
    assert.deepEqual(request, { action: 'nativeRead', sql: tab, search: 'x', limit: 50, offset: 50 })
  }
  assert.throws(() => middlewareRequest('nacos', listPage('queues')))
  assert.throws(() => middlewareRequest('kafka', listPage('produce')))
  assert.throws(() => middlewareRequest('kafka', { ...listPage(), offset: 17 }))
  assert.throws(() => middlewareRequest('rocketmq', { ...listPage('topics'), selected: { name: '' } }))
  assert.equal(detailPage(listPage('services'), ['x', '（已隐藏）']), undefined)
  assert.equal(detailPage(listPage('queues'), ['（已省略）']), undefined)
  assert.equal(detailPage(listPage('services'), ['x', '']).selected.group, 'DEFAULT_GROUP')
  assert.equal(columnTitle('underReplicated'), '副本同步不足')
  assert.equal(displayCell('服务名', 'true'), 'true')
  assert.equal(displayCell('消息数', '99999999999999999'), '99999999999999999')
  assert.equal(displayCell('健康', 'false'), '否')
  assert.equal(displayCell('消息数', '0'), '0')
  assert.equal(displayCell('消息数', null), '—')
  assert.equal(warningCell('offlineReplicas', '[]'), false)
  assert.equal(warningCell('leader', '-1'), true)
  assert.equal(warningCell('磁盘告警', 'true'), true)
})

async function setup(t) {
  const active = ref(true)
  const calls = [], closes = [], cancels = [], opens = [], removes = [], listeners = []
  const env = globalThis.middlewareViewTest = {
    profiles: [sql, kafka, nacos, rabbit, rocket],
    api: { Agents: async () => [{ id: 'node', name: '北区' }] },
    db: {
      async profiles() { return env.profiles },
      async open(id) { opens.push(id); return connected(id) },
      async close(id) { closes.push(id) },
      async cancel(id) { cancels.push(id) },
      async remove(id) { removes.push(id); env.profiles = env.profiles.filter(p => p.id !== id) },
      onExpired(callback) { listeners.push(callback); return () => { listeners.pop() } },
      async run(id, q) {
        calls.push({ id, ...q })
        switch (q.sql) {
          case 'summary': return data(['endpoint', 'brokers'], [[id, '2']])
          case 'topics': return data(['topic', 'partitions'], [[q.offset ? 'orders-2' : 'orders', '3']], !q.offset)
          case 'topic': return data(['partition', 'replicas'], [['0', '[1,2]']])
          case 'groups': return data(['group'], [], false, '当前 Broker')
          case 'brokers': return data(['brokerId'], [['4']])
          case 'services': return data(['服务名', '分组'], [['router', 'custom-group']])
          case 'instances': return data(['IP', '健康'], [['127.0.0.1', 'true']])
          case 'queues': return data(['队列'], [['abc/q']])
          case 'queue': return data(['队列', '消息数'], [['abc/q', '99999999999999999']])
          default: return data([], [])
        }
      },
    },
  }
  const read = env.db.run
  env.db.run = async (id, q) => ({ sessionId: id, readOnly: true, ...await read(id, q) })
  t.after(() => { delete globalThis.middlewareViewTest })
  const View = await databaseComponent(t, '../views/Middleware', {
    '../studio': 'export const api=globalThis.middlewareViewTest.api,errorText=e=>e.message',
    '../database/api': 'export const db=globalThis.middlewareViewTest.db,localDatabaseID="local"',
    '../components/Modal.vue': 'import {h} from "vue";export default (_, {attrs,slots})=>h("modal",attrs,[slots.default?.(),slots.footer?.()])',
    '../middleware/MiddlewareConnection.vue': 'import {h} from "vue";export default (_, {attrs})=>h("editor",attrs)',
  })
  const ui = mountClient(t, () => active.value && h(View), app => {
    for (const name of ['input', 'button']) app.component('el-' + name, (_, { attrs, slots }) => h(name, attrs, slots.default?.()))
  })
  const text = el => ui.all(el).map(n => n.text).join('').trim()
  const by = label => ui.all().find(n => n.props['aria-label'] === label || n.type === 'button' && text(n) === label)
  const click = async label => {
    const el = by(label)
    assert.ok(el, 'missing control ' + label)
    assert.ok(!el.props.disabled, 'disabled control ' + label)
    el.props.onClick()
    await settle()
  }
  const input = async (label, value) => {
    by(label).props['onUpdate:modelValue'](value)
    await settle()
  }
  await settle()
  return { env, active, calls, closes, cancels, opens, removes, listeners, ui, text, by, click, input }
}

test('connection inventory only exposes middleware, and editing or deletion needs a disconnected profile', async t => {
  const u = await setup(t)
  assert.doesNotMatch(u.text(), /报表数据库/)
  assert.match(u.text(), /本机直连/)
  assert.match(u.text(), /Agent · 北区/)
  assert.equal(u.opens.length, 0)
  await u.input('搜索中间件连接', '北区')
  assert.ok(u.by('连接 注册中心'))
  assert.ok(!u.by('连接 事件总线'))
  await u.input('搜索中间件连接', '')
  await u.click('编辑 注册中心')
  const editor = () => u.ui.all().find(n => n.type === 'editor')
  assert.equal(editor().props.profile.id, 'nacos')
  assert.equal(editor().props.agents[0].id, 'node')
  editor().props.onClose()
  await settle()
  await u.click('删除 任务通知')
  assert.equal(u.removes.length, 0)
  await u.click('确认删除')
  assert.deepEqual(u.removes, ['rabbitmq'])
  assert.ok(!u.by('连接 任务通知'))
  await u.click('新建连接')
  assert.equal(editor().props.profile, undefined)
  editor().props.onSaved(kafka, true)
  await settle()
  assert.deepEqual(u.opens, ['kafka'])
  assert.ok(u.by('编辑 事件总线').props.disabled)
  assert.ok(u.by('删除 事件总线').props.disabled)
  await u.click('断开')
  assert.deepEqual(u.closes, ['session-kafka'])
  assert.ok(!u.by('编辑 事件总线').props.disabled)
})

test('Kafka and RocketMQ browse only on demand, filter, change pages and return to the list snapshot', async t => {
  const u = await setup(t)
  await u.click('连接 事件总线')
  assert.deepEqual(u.calls.map(c => c.sql), ['summary'])
  assert.match(u.text(), /连接地址session-kafkaBroker 数2/)
  await u.click('主题')
  await u.input('查询关键字', ' orders ')
  assert.equal(u.calls.length, 2)
  assert.ok(u.by('下一页').props.disabled)
  await u.click('查询')
  assert.deepEqual(u.calls.at(-1), { id: 'session-kafka', action: 'nativeRead', sql: 'topics', limit: 50, offset: 0, search: 'orders' })
  await u.click('下一页')
  assert.equal(u.calls.at(-1).offset, 50)
  assert.match(u.text(), /第 2 页/)
  await u.click('查看分区 orders-2')
  assert.deepEqual(u.calls.at(-1), { id: 'session-kafka', action: 'nativeRead', sql: 'topic', limit: 50, offset: 0, table: 'orders-2' })
  const total = u.calls.length
  await u.click('返回主题')
  assert.equal(u.calls.length, total)
  assert.equal(u.by('查询关键字').props.modelValue, 'orders')
  assert.match(u.text(), /第 2 页/)
  await u.click('上一页')
  assert.equal(u.calls.at(-1).offset, 0)
  await u.click('消费组')
  assert.match(u.text(), /当前 Broker/)
  assert.match(u.text(), /暂无可见记录/)
  await u.click('连接 交易路由')
  assert.deepEqual(u.closes, ['session-kafka'])
  assert.ok(!u.by('消费组'))
  await u.click('主题')
  await u.input('查询关键字', 'w-feed')
  await u.click('按全名查看')
  assert.equal(u.calls.at(-1).table, 'w-feed')
  assert.equal(u.calls.at(-1).id, 'session-rocketmq')
  assert.match(u.text(), /主题路由/)
  assert.ok(u.calls.every(c => c.action === 'nativeRead' && c.limit === 50))
  await u.click('刷新')
  assert.equal(u.calls.at(-1).table, 'w-feed')
})

test('Nacos service drilldown retains its group and RabbitMQ detail never requests messages', async t => {
  const u = await setup(t)
  await u.click('连接 注册中心')
  await u.click('服务')
  await u.input('Nacos 分组', ' G ')
  await u.input('查询关键字', 'route')
  await u.click('查询')
  assert.equal(u.calls.at(-1).schema, 'G')
  await u.click('查看服务实例 router')
  assert.deepEqual(u.calls.at(-1), { id: 'session-nacos', action: 'nativeRead', sql: 'instances', table: 'router', schema: 'custom-group', limit: 50, offset: 0 })
  assert.ok(!u.by('Nacos 分组'))
  await u.input('查询关键字', '127.')
  await u.click('查询')
  assert.equal(u.calls.at(-1).schema, 'custom-group')
  assert.equal(u.calls.at(-1).search, '127.')
  await u.click('返回服务')
  assert.equal(u.by('Nacos 分组').props.modelValue, 'G')
  await u.click('配置')
  assert.equal(u.calls.at(-1).schema, undefined)
  await u.click('连接 任务通知')
  await u.click('队列')
  await u.click('查看队列详情 abc/q')
  assert.deepEqual(u.calls.at(-1), { id: 'session-rabbitmq', action: 'nativeRead', sql: 'queue', table: 'abc/q', limit: 50, offset: 0 })
  assert.match(u.text(), /消息数99999999999999999/)
  assert.ok(!u.by('查询关键字'))
  await u.click('交换器')
  await u.click('集群节点')
  assert.deepEqual(u.calls.slice(-2).map(c => c.sql), ['exchanges', 'nodes'])
})

test('switch and expiration retire old results, with no automatic reconnect or replay', async t => {
  const u = await setup(t)
  const delayed = deferred()
  const { run } = u.env.db
  u.env.db.run = (id, q) => q.sql === 'topics' ? delayed.promise : run(id, q)
  await u.click('连接 事件总线')
  await u.click('主题')
  await u.click('连接 注册中心')
  assert.deepEqual(u.cancels, ['session-kafka'])
  assert.deepEqual(u.closes, ['session-kafka'])
  delayed.resolve(data(['topic'], [['stale-topic']]))
  await settle()
  assert.doesNotMatch(u.text(), /stale-topic/)
  assert.match(u.text(), /session-nacos/)
  u.listeners[0]('session-kafka')
  await settle()
  assert.match(u.text(), /session-nacos/)
  u.listeners[0]('session-nacos')
  await settle()
  assert.match(u.text(), /连接已过期/)
  assert.doesNotMatch(u.text(), /session-nacos/)
  assert.deepEqual(u.opens, ['kafka', 'nacos'])
  await u.click('重新连接')
  assert.deepEqual(u.opens, ['kafka', 'nacos', 'nacos'])
  u.active.value = false
  await settle()
  assert.deepEqual(u.closes, ['session-kafka', 'session-nacos'])
  assert.equal(u.listeners.length, 0)
})

test('a delayed cancellation cannot reach the next read, even when the old read succeeds', async t => {
  const u = await setup(t)
  const request = deferred(), stop = deferred()
  await u.click('连接 注册中心')
  u.env.db.run = () => request.promise
  u.env.db.cancel = () => stop.promise
  await u.click('配置')
  await u.click('取消读取')
  request.resolve(data(['配置 ID'], [['after-cancel']]))
  await settle()
  assert.ok(u.by('取消中').props.disabled)
  assert.ok(u.by('服务').props.disabled)
  stop.resolve()
  await settle()
  assert.match(u.text(), /已取消读取/)
  assert.doesNotMatch(u.text(), /after-cancel/)
  assert.ok(!u.by('服务').props.disabled)
})

test('a failed close never releases the old session for a new query before cancellation has settled', async t => {
  const u = await setup(t)
  const request = deferred(), stop = deferred()
  await u.click('连接 注册中心')
  const { run } = u.env.db
  u.env.db.run = () => request.promise
  u.env.db.cancel = () => stop.promise
  u.env.db.close = async () => { throw new Error('failed to close') }
  await u.click('配置')
  await u.click('连接 事件总线')
  request.resolve(data(['配置 ID'], [['retired']]))
  await settle()
  assert.match(u.text(), /failed to close/)
  assert.ok(u.by('服务').props.disabled)
  stop.resolve()
  await settle()
  assert.doesNotMatch(u.text(), /retired/)
  u.env.db.run = run
  await u.click('服务')
  assert.match(u.text(), /router/)
})

test('middleware ignores a mismatched, no longer read-only or oversized page', async t => {
  const u = await setup(t)
  await u.click('连接 事件总线')
  for (const invalid of [
    { sessionId: 'other' }, { readOnly: false }, { inTransaction: true }, { resetRequired: true },
    { rows: Array.from({ length: 51 }, () => ['unexpected']) }, { rows: [['unexpected', 'other']] },
  ]) {
    u.env.db.run = async () => ({ ...connected('kafka'), ...data(['topic'], [['unexpected']]), ...invalid })
    await u.click('刷新')
    assert.match(u.text(), /只读会话或返回数据无效/)
    assert.doesNotMatch(u.text(), /unexpected/)
  }
})

test('cancelled and unmounted opening requests always release their late sessions', async t => {
  const u = await setup(t)
  const first = deferred(), second = deferred()
  u.env.db.open = id => id === 'nacos' ? first.promise : second.promise
  await u.click('连接 注册中心')
  await u.click('放弃连接')
  assert.match(u.text(), /等待连接完成，成功后会自动断开/)
  first.resolve(connected('nacos'))
  await settle()
  assert.deepEqual(u.closes, ['session-nacos'])
  await u.click('连接 任务通知')
  u.active.value = false
  await settle()
  second.resolve(connected('rabbitmq'))
  await settle()
  assert.deepEqual(u.closes, ['session-nacos', 'session-rabbitmq'])
  assert.equal(u.calls.length, 0)
})

test('close failure prevents switching and an unexpectedly writable session is rejected', async t => {
  const u = await setup(t)
  await u.click('连接 事件总线')
  const { close } = u.env.db
  u.env.db.close = async () => { throw new Error('failed to close') }
  await u.click('连接 交易路由')
  assert.match(u.text(), /failed to close/)
  assert.deepEqual(u.opens, ['kafka'])
  assert.ok(u.by('编辑 事件总线').props.disabled)
  u.env.db.close = close
  u.env.db.open = async id => ({ ...connected(id), readOnly: false })
  await u.click('连接 交易路由')
  assert.deepEqual(u.closes, ['session-kafka', 'session-rocketmq'])
  assert.match(u.text(), /仅允许只读连接/)
  assert.equal(u.calls.length, 1)
})

test('abandoned sessions with a failed automatic close remain blocked until explicitly released', async t => {
  const u = await setup(t)
  const late = deferred()
  const { close } = u.env.db
  u.env.db.open = () => late.promise
  u.env.db.close = async () => { throw new Error('offline') }
  await u.click('连接 注册中心')
  await u.click('放弃连接')
  late.resolve(connected('nacos'))
  await settle()
  assert.ok(u.by('连接 事件总线').props.disabled)
  assert.ok(u.by('删除 注册中心').props.disabled)
  assert.match(u.text(), /断开失败/)
  u.env.db.close = close
  await u.click('重试断开')
  assert.deepEqual(u.closes, ['session-nacos'])
  assert.ok(!u.by('连接 事件总线').props.disabled)
  assert.equal(u.calls.length, 0)
})
