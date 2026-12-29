import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, nextTick } from 'vue'
import { agentSettings, settingsContent, settingsIssue, supportsRemoteConfig } from '../src/remoteAgentConfig.ts'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const worker = { id: 'w', name: 'worker', address: 'https://worker:18765', sshCredentialId: 'ssh', management: 'ENABLED',
  connection: 'OFFLINE', capabilities: { platform: { os: 'linux' } } }
const ssh = { id: 'ssh', revision: 'key-v1', username: 'builder', host: 'worker:22' }
const request = { nodeId: worker.id, address: worker.address, credentialId: ssh.id, revision: ssh.revision,
  confirmedFingerprint: '', expectedVersion: '', enrollOnly: false }
const settings = { maxConcurrency: 10, workDir: '/srv/build', authorizedDirectories: { logs: '/srv/logs' },
  redactEnv: ['TOKEN'], systemTools: ['git'], shell: { enabled: false, allowlistEnabled: true, directory: '' },
  database: { enabled: true, allowedHosts: ['[::1]:5432'], readOnly: true, fileAccess: false, maxSessions: 12, idleMinutes: 30 } }
const initial = { content: JSON.stringify(settings), revision: 'file-v1', fingerprint: '', warning: '' }

test('only enabled Linux nodes with addresses offer SSH config, independently of Agent connectivity', () => {
  assert.ok(supportsRemoteConfig(worker))
  for (const change of [{ management: 'DISABLED' }, { address: '' }, { capabilities: { platform: { os: 'windows' } } }])
    assert.equal(supportsRemoteConfig({ ...worker, ...change }), false)
})

test('configuration shortcut opens the selected node from the management card only', async t => {
  const Cards = await databaseComponent(t, '../components/AgentCards', { './RemoteListToolbar.vue': 'export default () => null' })
  const host = { ...worker, health: { runningTasks: 0 } }
  const events = []
  const client = mountClient(t, () => h(Cards, {
    nodes: [host, { ...host, id: 'b', name: 'disabled', management: 'DISABLED' }], loading: false,
    onConfigure: item => events.push(item.id), onOpen: () => events.push('open'),
  }), app => {
    app.component('ElCheckbox', () => null)
    app.component('ElButton', (_, { attrs, slots }) => h('button', attrs, slots.default?.()))
  })
  const actions = client.all().filter(el => el.props.title === '远程配置 · agent.json')
  assert.equal(actions.length, 1)
  assert.equal(actions[0].props['aria-label'], '远程配置 · worker')
  actions[0].props.onClick()
  assert.deepEqual(events, ['w'])
})

test('remote settings round trip through form fields without accepting incomplete policy or duplicate aliases', () => {
  const draft = agentSettings(initial.content)
  assert.deepEqual(JSON.parse(settingsContent(draft)), settings)
  for (const invalid of ['bad JSON', 'null', '{}', JSON.stringify({ ...settings, systemTools: [false] }),
    JSON.stringify({ ...settings, database: { enabled: true } }), JSON.stringify({ ...settings, authorizedDirectories: { logs: 1 } })])
    assert.throws(() => agentSettings(invalid), /格式不完整/)
  for (const change of [{ maxConcurrency: undefined }, { workDir: './build' }, { redactEnv: ['VAR=secret'] }, { systemTools: ['bad/name'] },
    { shell: { ...draft.shell, directory: 'relative' } }, { database: { ...draft.database, enabled: false, allowedHosts: ['*'] } }])
    assert.ok(settingsIssue({ ...draft, ...change }))
  draft.authorizedDirectories.push({ alias: 'logs', path: '/tmp/logs' })
  assert.throws(() => settingsContent(draft), /别名不能重复/)
})

async function mount(t, overrides) {
  const events = []
  globalThis.remoteConfigAPI = { AgentUpdateCredentials: async () => [ssh], ReadRemoteAgentConfig: async () => initial, ...overrides }
  t.after(() => { delete globalThis.remoteConfigAPI })
  const Dialog = await databaseComponent(t, '../components/AgentRemoteConfigDialog', {
    '../studio': 'export const api = globalThis.remoteConfigAPI, errorText = e => e.message',
    './Modal.vue': 'export default (_, { slots }) => [slots.default(), slots.footer()]',
    'element-plus': "import { h } from 'vue'; export const ElInputTag = (_, { attrs }) => h('tags', attrs)",
  })
  const client = mountClient(t, () => h(Dialog, {
    node: worker, onClose: () => events.push('closed'), onSaved: () => events.push('saved'),
  }), app => {
    for (const tag of ['Button', 'Input', 'Select', 'Option', 'Form', 'FormItem', 'InputNumber', 'Checkbox', 'Switch'])
      app.component('El' + tag, (_, { attrs, slots }) => h(tag.toLowerCase(), attrs, slots.default?.()))
  })
  const text = el => client.all(el).map(node => node.text).join('').trim()
  const field = name => client.all().find(el => el.props['aria-label'] === name)
  const button = name => client.all().find(el => el.type === 'button' && (text(el) === name || el.props['aria-label'] === name))
  const click = async name => {
    const el = button(name)
    assert.ok(el && !el.props.disabled, name)
    el.props.onClick()
    await settle()
  }
  const change = async (name, value) => {
    field(name).props['onUpdate:modelValue'](value)
    await nextTick()
  }
  await settle()
  return { events, text, field, button, click, change }
}

test('SSH confirmation is scoped to the selected credential and changes across form groups preserve untouched values', async t => {
  const reads = [], saves = []
  const ui = await mount(t, {
    AgentUpdateCredentials: async () => [{ ...ssh, id: 'another' }, ssh],
    async ReadRemoteAgentConfig(req) {
      reads.push(req)
      return req.confirmedFingerprint ? initial : { fingerprint: 'SHA256:worker' }
    },
    async SaveRemoteAgentConfig(req, revision, content, restart) {
      saves.push({ req, revision, content: JSON.parse(content), restart })
      return { ...initial, content, revision: 'file-v2' }
    },
  })
  assert.equal(ui.field('SSH 凭证').props['model-value'], ssh.id)
  assert.equal(reads.length, 0)
  await ui.click('读取配置')
  assert.match(ui.text(), /worker:22.*SHA256:worker/)
  assert.equal(ui.field('工作目录'), undefined)
  await ui.click('指纹一致，继续读取')
  const trusted = { ...request, confirmedFingerprint: 'SHA256:worker' }
  assert.deepEqual(reads, [request, trusted])
  assert.equal(ui.field('工作目录').props.modelValue, settings.workDir)
  assert.ok(ui.button('仅保存').props.disabled)
  await ui.change('并发上限', 5)
  await ui.change('日志脱敏变量', ['TOKEN', 'SECRET'])
  await ui.click('授权目录')
  await ui.click('添加目录')
  await ui.change('目录别名 2', 'logs')
  await ui.change('授权路径 2', '/srv/output')
  assert.match(ui.text(), /别名不能重复/)
  assert.ok(ui.button('仅保存').props.disabled)
  await ui.change('目录别名 2', 'output')
  await ui.click('Agent Shell')
  await ui.change('开启 Agent Shell', true)
  await ui.click('数据库中转')
  await ui.change('空闲断开时间', 20)
  await ui.click('仅保存')
  const content = { ...settings, maxConcurrency: 5, redactEnv: ['TOKEN', 'SECRET'],
    authorizedDirectories: { ...settings.authorizedDirectories, output: '/srv/output' },
    shell: { ...settings.shell, enabled: true }, database: { ...settings.database, idleMinutes: 20 } }
  assert.deepEqual(saves, [{ req: trusted, revision: initial.revision, content, restart: false }])
  assert.deepEqual(ui.events, ['saved'])
  assert.match(ui.text(), /已保存.*重启 Agent/)
  await ui.change('物理连接上限', 8)
  await ui.click('保存并重启')
  assert.equal(saves.length, 1)
  await ui.click('确认保存并重启')
  assert.equal(saves[1].restart, true)
  assert.equal(saves[1].revision, 'file-v2')
  assert.match(ui.text(), /已重启并通过连接测试/)
  await ui.change('SSH 凭证', 'another')
  await ui.click('读取配置')
  assert.deepEqual(reads.at(-1), { ...request, credentialId: 'another' })
})

test('save conflicts and failed reloads keep local edits, and closing or replacing edits needs confirmation', async t => {
  let reads = 0
  const ui = await mount(t, {
    async ReadRemoteAgentConfig() {
      if (++reads === 2) throw Error('读取失败')
      return initial
    },
    async SaveRemoteAgentConfig() { throw Error('远端 agent.json 已变化') },
  })
  await ui.click('读取配置')
  await ui.change('工作目录', '/edited')
  await ui.click('仅保存')
  assert.match(ui.text(), /远端 agent.json 已变化/)
  await ui.click('重新读取')
  assert.equal(reads, 1)
  await ui.click('放弃修改并重新读取')
  assert.match(ui.text(), /读取失败/)
  assert.equal(ui.field('工作目录').props.modelValue, '/edited')
  await ui.click('关闭')
  await ui.click('取消')
  assert.deepEqual(ui.events, [])
  await ui.click('关闭')
  await ui.click('放弃修改并关闭')
  assert.deepEqual(ui.events, ['closed'])
})

test('saved SSH credentials cannot silently fall back to another user, missing credentials can be retried', async t => {
  let attempts = 0
  const ui = await mount(t, { AgentUpdateCredentials: async () => ++attempts === 1 ? [] : [{ ...ssh, id: 'different' }] })
  assert.match(ui.text(), /缺少同一主机的 SSH 凭证/)
  await ui.click('重试')
  assert.equal(ui.field('SSH 凭证').props['model-value'], '')
  assert.ok(ui.button('读取配置').props.disabled)
})
