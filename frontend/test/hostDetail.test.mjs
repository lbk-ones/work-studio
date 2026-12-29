import assert from 'node:assert/strict'
import test from 'node:test'
import { setImmediate as settle } from 'node:timers/promises'
import { h, shallowRef } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const now = Date.now()
function point(minutes, cpuUsage) {
  return {
    at: now - minutes * 60000, runningTasks: 0, maxConcurrency: 1,
    resources: { cpuUsage, cpuCount: 4, memoryTotal: 1024, memoryAvailable: 512, diskTotal: 1024, diskAvailable: 512 },
    host: { processes: 12, interfaces: [], volumes: [{ mount: '/data', total: 1024, available: 700 }] },
  }
}
async function mount(t, read, diagnostics) {
  globalThis.monitorTestApi = { AgentMonitorHistory: read }
  t.after(() => { delete globalThis.monitorTestApi })
  const Detail = await databaseComponent(t, '../components/HostDetail', {
    '../studio': `export const api = globalThis.monitorTestApi, useStudio = () => ({ tell() {} }),
      errorText = e => e.message, formatBytes = String, copyText = () => {}`,
  })
  const clock = shallowRef(now)
  const node = shallowRef({ id: 'test', name: 'sample', management: 'ENABLED', connection: 'OFFLINE',
    capabilities: { platform: { os: 'linux' } }, health: point(1, 23), metricAt: point(1, 23).at })
  const { all } = mountClient(t, () => h(Detail, { node: node.value, now: clock.value, diagnostics }), app => {
    app.component('ElButton', (_, { attrs, slots }) => h('button', attrs, slots.default?.()))
    app.component('ElPagination', () => null)
  })
  await settle()
  const text = el => all(el).map(item => item.text).join('').trim()
  async function click(label) {
    const item = all().find(el => el.type === 'button' && (label instanceof RegExp ? label.test(text(el)) : text(el) === label))
    assert.ok(item, label)
    item.props.onClick()
    await settle()
  }
  return { node, clock, click, text }
}

test('离线可从历史异常回看单机快照，设备与诊断随动，过期后恢复最后快照', async t => {
  const calls = []
  const ui = await mount(t, async (id, since) => {
    calls.push({ id, since })
    return [point(1700, 98), point(1, 23)].filter(p => p.at >= since)
  }, true)
  assert.match(ui.text(), /节点离线/)
  await ui.click('48 小时')
  assert.equal(calls[1].id, 'test')
  assert.ok(calls[1].since <= now - 2879 * 60000)
  assert.match(ui.text(), /高占用CPU/)
  await ui.click(/采样间断.*回看快照/)
  assert.match(ui.text(), /近期采样有间断/)
  await ui.click(/高占用CPU回看快照/)
  assert.match(ui.text(), /历史快照/)
  assert.match(ui.text(), /CPU 使用率偏高/)
  assert.doesNotMatch(ui.text(), /节点离线/)
  await ui.click('磁盘与网卡')
  assert.match(ui.text(), /\/data/)
  assert.match(ui.text(), /98.0%/)
  ui.clock.value += 48 * 3600000
  await settle()
  assert.doesNotMatch(ui.text(), /历史快照/)
  assert.match(ui.text(), /23.0%/)
})

test('读取失败后可重试，新增心跳只读取新样本，缩短窗口不显示过期样本', async t => {
  const calls = []
  const ui = await mount(t, async (id, since) => {
    calls.push(since)
    if (calls.length === 1) throw new Error('历史读取失败')
    return [point(15, 99), point(1, 23), ...(calls.length > 2 ? [point(0, 45)] : [])].filter(p => p.at >= since)
  }, false)
  assert.match(ui.text(), /历史读取失败/)
  ui.clock.value++
  await settle()
  assert.match(ui.text(), /2 个样本/)
  ui.node.value = { ...ui.node.value, connection: 'ONLINE', health: point(0, 45), metricAt: now }
  await settle()
  assert.equal(calls.at(-1), now - 60000 + 1)
  assert.match(ui.text(), /3 个样本/)
  await ui.click('5 分钟')
  assert.match(ui.text(), /2 个样本/)
})
