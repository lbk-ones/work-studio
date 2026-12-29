import assert from 'node:assert/strict'
import test from 'node:test'
import { setImmediate as settle } from 'node:timers/promises'
import { h, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { mergeHistory, metric, summary, trend, uptime } from '../src/database/redisMonitor.ts'

const result = {
  columns: ['node', 'instantaneous_ops_per_sec', 'used_memory', 'keyspace_hits', 'keyspace_misses',
    'connected_clients', 'keys', 'uptime_in_seconds', 'maxmemory', 'redis_version', 'role',
    'instantaneous_input_kbps', 'instantaneous_output_kbps'].map(name => ({ name })),
  rows: [
    ['primary-a', '20', '300', '90', '10', '4', '25', '1234', '0', '7.4', 'master', '2.5', '7'],
    ['primary-b', '15', '400', '0', '10', '2', '34', '3456', '800', '7.4', 'master', '0.5', '3'],
  ],
}
const snapshot = (time = Date.now()) => ({
  time, nodes: result.rows.map(row => Object.fromEntries(result.columns.map(({ name }, index) => [name, row[index]]))),
})

test('connection form saves Sentinel settings separately and resets them when switching to Cluster', async t => {
  const Dialog = await databaseComponent(t, 'ConnectionDialog', {
    '../components/Modal.vue': 'export default (_, { slots }) => [slots.default(), slots.footer()]',
    '../studio': 'export const api = {}, errorText = e => e.message, formatBytes = String',
    '@wailsio/runtime': 'export const Browser = {}',
    './api': `export const localDatabaseID = 'local', db = {
      drivers: async () => ({ drivers: [{ id: 'redis@builtin', kind: 'builtin', engine: 'redis', installed: true, port: 6379 }], jdks: [] }),
      onProgress: () => () => {}, save: async settings => settings,
    }`,
  })
  const profile = { id: 'p', engine: 'redis', name: 'test', agentId: 'local', driverId: 'redis@builtin',
    host: 'localhost', port: 6379, database: '2', user: '', hasPassword: false }
  let saved
  const { all } = mountClient(t, () => h(Dialog, { profile, onSaved: settings => { saved = settings } }), app => {
    for (const name of ['button', 'checkbox', 'form', 'form-item', 'input', 'input-number', 'option', 'progress', 'radio', 'radio-group', 'select']) {
      app.component('el-' + name, (props, { slots }) => h('mock-' + name, props, slots.default?.()))
    }
  })
  await settle()
  const text = el => all(el).map(node => node.text).join('')
  const find = (name, label) => all().find(el => el.type === 'mock-' + name && (!label || text(el) === label))
  const field = label => all().find(el => el.type === 'mock-form-item' && el.props.label === label).children[0]
  const save = async () => { find('button', '保存').props.onClick(); await settle() }
  find('radio-group').props.onChange('sentinel')
  await settle()
  field('主节点名称（Master Name）').props['onUpdate:modelValue']('mymaster')
  find('checkbox', 'Sentinel 需要认证').props.onChange(true)
  await settle()
  field('Sentinel 密码').props['onUpdate:modelValue']('independent')
  await save()
  assert.equal(saved.profile.port, 26379)
  assert.deepEqual(saved.profile.options, { redisMode: 'sentinel', redisMaster: 'mymaster', sentinelAuth: 'true' })
  assert.equal(saved.sentinelPassword, 'independent')
  assert.equal(saved.password, '')
  find('radio-group').props.onChange('cluster')
  await settle()
  await save()
  assert.equal(saved.profile.database, '0')
  assert.equal(saved.profile.port, 6379)
  assert.deepEqual(saved.profile.options, { redisMode: 'cluster' })
  assert.equal(saved.sentinelPassword, undefined)
  assert.equal(profile.database, '2')
})

test('Redis monitoring sums primary metrics and weights hit rate by request count', () => {
  const frame = snapshot()
  const all = summary(frame, '')
  assert.equal(all.ops, 35)
  assert.equal(all.clients, 6)
  assert.equal(all.memory, 700)
  assert.equal(all.keys, 59)
  assert.equal(all.uptime, 1234)
  assert.equal(all.input, 3)
  assert.equal(all.output, 10)
  assert.equal(uptime(all.uptime), '20 分钟')
  assert.equal(uptime(230 * 86400 + 500), '230 天')
  assert.equal(uptime(NaN), '—')
  assert.equal(metric(all.hitRate, '%'), '81.82%')
  assert.equal(metric(all.evicted), '—')
  assert.equal(summary(frame, 'primary-a').hitRate, 90)
  assert.equal(summary(frame, 'primary-b').ops, 15)
})

test('Redis charts share the time and traffic scales and do not bridge missing samples or long pauses', () => {
  const readings = [
    { time: 0, input: 0, output: 8 }, { time: 5000, input: 0, output: NaN },
    { time: 10000, input: 4, output: 8 }, { time: 60000, input: 8, output: 10 },
  ]
  const chart = trend(readings, ['input', 'output'])
  assert.equal(chart.x(15000), 25)
  assert.ok(chart.ceiling >= 10)
  assert.equal(chart.lines[0].length, 2)
  assert.equal(chart.lines[1].length, 3)
  assert.doesNotMatch(JSON.stringify(chart.lines), /NaN|Infinity|null/)
  assert.equal(trend([{ time: 0, ops: 0 }], ['ops']).y(0), 100)
})

test('incremental history expires old samples and replaces the same bucket without bridging outages', () => {
  const bucket = 240000
  const start = 721 * bucket
  const old = [snapshot(100), snapshot(start), snapshot(start + bucket)]
  const history = mergeHistory(old, [snapshot(start + bucket + 5000), snapshot(start + bucket * 3)], 2880, start + bucket * 3)
  assert.deepEqual(history.map(sample => sample.time), [start, start + bucket + 5000, start + bucket * 3])
  assert.equal(trend(history.map(frame => summary(frame, '')), ['ops'], 2880).lines[0].length, 2)
})

async function mountMonitor(t, readHistory) {
  const Monitor = await databaseComponent(t, 'RedisMonitor', {
    '../studio': 'export const errorText = e => e.message, formatBytes = n => n + " B"',
  })
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const visible = ref(true), active = ref(true)
  const ui = mountClient(t, () => visible.value ? h(Monitor, {
    mode: 'cluster', name: 'test', readHistory, active: active.value,
  }) : null, app => {
    for (const name of ['button', 'tag', 'tabs', 'tab-pane', 'select', 'option'])
      app.component('el-' + name, (_, { attrs, slots }) => h(name, attrs, slots.default?.()))
  })
  const text = el => ui.all(el).map(node => node.text).join('')
  const button = label => ui.all().find(el => el.type === 'button' && text(el).trim() === label)
  await settle()
  return { ...ui, visible, active, text, button }
}

test('monitor reads local history incrementally while visible and retains the last sample on collection errors', async t => {
  const calls = []
  const first = snapshot()
  const { all, role, active, visible, text, button } = await mountMonitor(t, async (...q) => {
    calls.push(q)
    if (calls.length === 2) return { samples: [], problem: 'temporarily unavailable' }
    return { samples: [first], problem: '' }
  })
  assert.equal(calls.length, 1)
  assert.deepEqual(calls[0], [5, 0, false])
  assert.match(text(), /35 \/s/)
  assert.match(text(), /最短运行时长20 分钟/)
  assert.match(text(), /v7\.4clustermaster/)
  assert.equal(role('group').length, 4)
  assert.equal(all().filter(el => el.type === 'linearGradient').length, 5)
  button('暂停').props.onClick()
  await settle()
  t.mock.timers.tick(6000)
  assert.equal(calls.length, 1)
  button('继续').props.onClick()
  await settle()
  assert.equal(role('alert').length, 1)
  assert.deepEqual(calls[1], [5, first.time + 1, false])
  assert.match(text(), /35 \/s/)
  t.mock.timers.tick(5000)
  await settle()
  assert.equal(calls.length, 3)
  assert.equal(role('alert').length, 0)
  all().find(el => el.type === 'select').props['onUpdate:modelValue']('primary-b')
  await settle()
  assert.match(text(), /15 \/s/)
  assert.match(text(), /运行时长57 分钟/)
  active.value = false
  await settle()
  t.mock.timers.tick(16000)
  assert.equal(calls.length, 3)
  assert.match(text(), /15 \/s/)
  active.value = true
  await settle()
  assert.equal(calls.length, 4)
  all().find(el => el.type === 'select' && el.props['aria-label'] === '历史范围').props['onUpdate:modelValue'](2880)
  await settle()
  assert.deepEqual(calls[4], [2880, 0, false])
  visible.value = false
  await settle()
  t.mock.timers.tick(10000)
  assert.equal(calls.length, 5)
})

test('an in-flight sample does not restart a hidden monitor and a paused monitor can refresh manually', async t => {
  const first = Promise.withResolvers()
  let calls = 0
  const forced = []
  const frame = { samples: [snapshot()], problem: '' }
  const { active, button, text } = await mountMonitor(t, (minutes, since, force) => {
    calls++
    forced.push(force)
    return calls === 1 ? first.promise : frame
  })
  active.value = false
  await settle()
  first.resolve(frame)
  await settle()
  t.mock.timers.tick(10000)
  assert.equal(calls, 1)
  active.value = true
  await settle()
  assert.equal(calls, 2)
  button('暂停').props.onClick()
  await settle()
  await button('刷新').props.onClick()
  t.mock.timers.tick(10000)
  assert.equal(calls, 3)
  assert.deepEqual(forced, [false, false, true])
  assert.match(text(), /已暂停/)
})
