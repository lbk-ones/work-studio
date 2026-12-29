import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, nextTick, reactive, shallowRef } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const modal = 'export default (_, { slots }) => [slots.default(), slots.footer?.()]'
const studio = `export const { api, copyText } = globalThis.agentSetupMock
  export const useStudio = () => ({ tell() {} }), errorText = e => e.message, formatBytes = String, formatTime = String`

function controls(app) {
  for (const name of ['ElTag', 'RouterLink', 'ElTableColumn', 'ElTable', 'ElProgress', 'ElPagination', 'ElRadioButton', 'ElRadioGroup'])
    app.component(name, () => null)
  for (const [name, tag] of Object.entries({ Button: 'button', Input: 'field', InputNumber: 'number', Form: 'form',
    FormItem: 'div', Select: 'select', Option: 'option', Switch: 'switch', Checkbox: 'label' })) {
    app.component('El' + name, (_, { attrs, slots }) => h(tag, attrs, slots.default?.()))
  }
}

async function mount(t, path, props, api, mocks = {}) {
  const copied = []
  globalThis.agentSetupMock = { api, copyText: text => copied.push(text) }
  t.after(() => { delete globalThis.agentSetupMock })
  const Component = await databaseComponent(t, '../' + path, {
    '../studio': studio, './Modal.vue': modal, './AgentConfigHelp.vue': 'export default () => null', ...mocks,
  })
  const client = mountClient(t, () => h(Component, props()), controls)
  const text = el => client.all(el).map(node => node.text).join('').trim()
  const find = (type, name) => client.all().find(el => el.type === type && (!name || text(el) === name || el.props['aria-label'] === name))
  const click = async name => {
    const button = find('button', name)
    assert.ok(button && !button.props.disabled, name)
    await button.props.onClick()
    await nextTick()
  }
  await settle()
  return { ...client, copied, text, find, click }
}

const node = { id: 'job', name: 'worker', address: 'https://worker:18765', startedAt: 500, sshHost: 'builder@worker:22',
  steps: [{ stage: '验证 SSH 主机并登录', startedAt: 500 }], result: {} }

test('fingerprint confirmation is explicit, tied to the current task, and cancellation never approves a key', async t => {
  const answers = [], tasks = shallowRef([{ ...node, stage: '等待核对', status: 'WAITING', overwrite: true, fingerprint: 'SHA256:AB/c' }])
  const ui = await mount(t, 'components/AgentSetupTasks', () => ({ tasks: tasks.value, loadError: '' }), {
    AnswerAgentSetup: async (...args) => answers.push(args),
  })
  assert.match(ui.text(), /builder@worker:22.*3 分钟.*SHA256:AB\/c/)
  assert.deepEqual(answers, [])
  assert.equal(ui.find('button', '关闭接入任务 worker'), undefined)
  await ui.click('指纹一致，继续覆盖部署')
  tasks.value = [{ ...tasks.value[0], id: 'new', fingerprint: 'SHA256:other' }]
  await nextTick()
  await ui.click('取消部署')
  assert.deepEqual(answers, [['job', 'SHA256:AB/c'], ['new', '']])
})

test('failed tasks retain stage, elapsed time, selectable details and warnings, with a per-node connection retry', async t => {
  const actions = []
  const tasks = [
    { ...node, stage: '上传程序', status: 'FAILED', finishedAt: 62500, problem: '目录没有写入权限', result: { warning: '原服务已恢复' } },
    { ...node, id: 'retry', status: 'UNREACHABLE', finishedAt: 2500, stage: '验证证书', steps: null,
      result: { nodeId: 'registered', testError: '连接超时' } },
  ]
  let attempts = 0
  const ui = await mount(t, 'components/AgentSetupTasks', () => ({ tasks, loadError: '', onOpen: id => actions.push(id) }), {
    TestAgent: async id => { assert.equal(id, 'registered'); if (++attempts === 1) throw Error('端口不可达') },
    DismissAgentSetup: async id => actions.push(id),
  })
  assert.match(ui.text(), /接入失败.*上传程序.*1 分 2 秒.*目录没有写入权限.*原服务已恢复/)
  assert.match(ui.text(), /已登记.*首次连接失败.*连接超时/)
  await ui.all().find(el => el.props.class === 'summary').props.onClick()
  await nextTick()
  assert.match(ui.text(), /验证 SSH 主机并登录/)
  await ui.click('查看节点')
  await ui.click('重新测试')
  assert.match(ui.text(), /重新测试失败.*端口不可达/)
  await ui.click('重新测试')
  assert.doesNotMatch(ui.text(), /端口不可达/)
  assert.match(ui.text(), /重新测试通过/)
  await ui.click('关闭接入任务 worker')
  assert.deepEqual(actions, ['registered', 'job'])
})

test('background updates keep fingerprint approval, stop and retry scoped to the intended host or batch', async t => {
  const actions = []
  const update = { ...node, batchId: 'group', kind: 'update', status: 'WAITING', fingerprint: 'SHA256:abc' }
  const queued = { ...update, id: 'next', name: 'second', status: 'QUEUED', fingerprint: '' }
  const tasks = shallowRef([update, queued])
  const ui = await mount(t, 'components/AgentSetupTasks', () => ({
    tasks: tasks.value, loadError: '', onRetry: rows => actions.push(rows.map(row => row.id)),
  }), {
    AnswerAgentSetup: async (...args) => actions.push(args),
    StopAgentUpdates: async id => actions.push(id),
  })
  assert.match(ui.text(), /批量更新.*待确认 1.*更新待确认.*SHA256:abc.*更新排队中/)
  assert.equal(ui.find('button', '关闭更新任务 second'), undefined)
  await ui.click('指纹一致，继续更新')
  await ui.click('停止后续更新')
  const failed = { ...queued, status: 'FAILED', stage: '上传新版 Agent 程序', problem: '空间不足', finishedAt: 2300, result: { nodeId: 'b' } }
  tasks.value = [
    { ...update, status: 'SUCCEEDED', version: '2.1.0', finishedAt: 2000, result: { nodeId: 'a' } },
    failed,
    { ...failed, id: 'third', result: { nodeId: 'c' } },
    { ...failed, batchId: '', id: 'single', kind: 'enroll', result: { nodeId: 'd' } },
  ]
  await nextTick()
  assert.match(ui.text(), /更新成功.*2\.1\.0.*更新失败.*上传新版 Agent 程序.*空间不足.*登记证书失败/)
  assert.equal(ui.find('button', '停止后续更新'), undefined)
  await ui.click('重试失败节点')
  await ui.click('重试')
  assert.deepEqual(actions, [['job', 'SHA256:abc'], 'group', ['next', 'third'], ['next']])
})

function setupAPI(submitted) {
  return {
    Credentials: async () => [{ id: 'ssh', revision: 'rev', kind: 'ssh', host: 'worker:22', username: 'builder' }],
    GenerateAgentCertificate: async host => ({ host, pem: 'cert', certificatePath: 'server.crt', keyPath: 'server.key' }),
    CreateAgentConfig: async () => JSON.stringify({ agentId: 'generated', password: 'private-value', shell: { enabled: false } }),
    StartAgentSetup: async req => { submitted.push(req); return submitted.length === 1 ? 'job' : 'next' },
  }
}

test('SSH setup waits for overwrite confirmation, closes on enqueue and never submits a preset fingerprint', async t => {
  const submitted = [], events = []
  const ui = await mount(t, 'components/AgentSetupDialog', () => ({
    tasks: [], onStarted: () => events.push('started'), onClose: () => events.push('closed'),
  }), setupAPI(submitted))
  ui.find('select').props['onUpdate:modelValue']('ssh')
  await nextTick()
  ui.find('label', '覆盖已有服务').props['onUpdate:modelValue'](true)
  await nextTick()
  await ui.click('核对覆盖部署')
  assert.deepEqual(submitted, [])
  assert.match(ui.text(), /确认覆盖/)
  await ui.click('确认清空并部署')
  assert.deepEqual(events, ['started', 'closed'])
  assert.equal(submitted[0].overwrite, true)
  assert.equal(submitted[0].credentialId, 'ssh')
  assert.equal(submitted[0].revision, 'rev')
  assert.equal(submitted[0].confirmedFingerprint, '')
  assert.equal(submitted[0].node.password, 'private-value')
  assert.doesNotMatch(ui.text(), /private-value/)
})

test('manual creation keeps the full configuration available to copy and unlocks the form after a failed task', async t => {
  const submitted = [], tasks = shallowRef([]), events = []
  const ui = await mount(t, 'components/AgentSetupDialog', () => ({
    tasks: tasks.value, onStarted: () => events.push('started'), onClose: () => events.push('closed'),
  }), setupAPI(submitted))
  ui.find('field').props['onUpdate:modelValue']('worker')
  await nextTick()
  await ui.click('生成证书')
  await ui.click('后台添加节点')
  assert.deepEqual(events, ['started'])
  assert.equal(submitted[0].credentialId, '')
  assert.equal(submitted[0].autostart, false)
  assert.doesNotMatch(ui.text(), /private-value/)
  await ui.click('复制配置')
  assert.equal(JSON.parse(ui.copied[0]).password, 'private-value')
  tasks.value = [{ ...node, status: 'FAILED', problem: '保存节点失败' }]
  await nextTick()
  assert.match(ui.text(), /保存节点失败/)
  await ui.click('后台添加节点')
  assert.equal(submitted.length, 2)
  await ui.click('关闭并查看后台任务')
  assert.deepEqual(events, ['started', 'started', 'closed'])
})

test('agent page queues ordinary additions, recovers tasks after navigation, and rejects stale refreshes', async t => {
  const requests = [], listeners = new Map(), first = Promise.withResolvers()
  const api = {
    Agents: async () => [],
    AgentSetupTasks: () => first.promise,
    StartAgentSetup: async req => { requests.push(req); return node.id },
    listen(key, fn) { listeners.set(key, fn); return () => listeners.delete(key) },
  }
  const ui = await mount(t, 'views/Agents', () => ({}), api, {
    '@wailsio/runtime': 'export const Events = { On: globalThis.agentSetupMock.api.listen }',
    'vue-router': 'export const useRoute = () => ({query:{}}), useRouter = () => ({})',
    '../router': 'export const returnToPath = () => {}',
    '../components/Modal.vue': modal,
    ...Object.fromEntries(['AgentCards', 'AgentCertificateDialog', 'AgentConfigHelp', 'AgentDownloadDialog',
      'AgentSetupDialog', 'AgentUpdateDialog', 'Status'].map(name => ['../components/' + name + '.vue', 'export default () => null'])),
  })
  await ui.click('添加节点')
  const password = () => ui.all().find(el => el.props.type === 'password')
  password().props['onUpdate:modelValue']('form-password')
  api.AgentSetupTasks = async () => [{ ...node, status: 'RUNNING', stage: '登记节点' }]
  await ui.find('form').props.onSubmit({ preventDefault() {} })
  await settle()
  assert.equal(requests.length, 1)
  const { node: submitted, ...settings } = requests[0]
  assert.equal(submitted.password, 'form-password')
  assert.deepEqual(settings, { credentialId: '', revision: '', confirmedFingerprint: '', autostart: false })
  assert.equal(ui.find('form'), undefined)
  assert.match(ui.text(), /登记节点/)
  const failed = { ...node, status: 'FAILED', problem: '此地址已登记', stage: '登记节点', finishedAt: 2600 }
  api.AgentSetupTasks = async () => [failed]
  listeners.get('agent:setup')({ data: failed })
  await settle()
  first.resolve([])
  await settle()
  assert.match(ui.text(), /此地址已登记/)
  assert.doesNotMatch(ui.text(), /form-password/)
  await ui.click('添加节点')
  assert.equal(password().props.modelValue, '')
})

test('only the Agent home subscribes to tasks, including after starting an update from node details', async t => {
  const route = reactive({ query: { agent: 'host' } })
  const listeners = new Map()
  let reads = 0
  const host = { id: 'host', name: 'worker', address: node.address, management: 'ENABLED', version: '1.0.0',
    capabilities: { platform: { os: 'linux' } }, health: { resources: { cpuUsage: 0 } } }
  const api = {
    route, Agents: async () => [host], AgentOperations: async () => ({}), AgentExecutions: async () => ({}),
    AgentUpdateCredentials: async () => [{ id: 'key', revision: 'v1', host: 'worker', username: 'tester' }],
    StartAgentUpdates: async () => 'update',
    AgentSetupTasks: async () => {
      reads++
      return [
        { ...node, id: 'update', kind: 'update', status: 'RUNNING', stage: '上传新版 Agent 程序' },
        { ...node, id: 'setup', kind: 'setup', status: 'SUCCEEDED', result: { nodeId: 'host' }, finishedAt: 1800 },
      ]
    },
    listen(key, fn) { listeners.set(key, fn); return () => listeners.delete(key) },
  }
  const ui = await mount(t, 'views/Agents', () => ({}), api, {
    '@wailsio/runtime': 'export const Events = { On: globalThis.agentSetupMock.api.listen }',
    'vue-router': `export const useRoute = () => globalThis.agentSetupMock.api.route
      export const useRouter = () => ({ push: ({query}) => { useRoute().query = query } })`,
    '../router': 'export const returnToPath = () => { globalThis.agentSetupMock.api.route.query = {} }',
    '../components/Modal.vue': modal,
    ...Object.fromEntries(['AgentCards', 'AgentCertificateDialog', 'AgentConfigHelp', 'AgentDownloadDialog',
      'AgentSetupDialog', 'Status'].map(name => ['../components/' + name + '.vue', 'export default () => null'])),
  })
  assert.equal(reads, 0)
  assert.equal(listeners.has('agent:setup'), false)
  await ui.click('一键更新 Agent')
  await settle()
  await ui.click('一键更新')
  await settle()
  assert.equal(listeners.has('agent:setup'), true)
  assert.match(ui.text(), /后台任务.*更新中.*上传新版 Agent 程序.*接入成功/)
  await ui.click('查看节点')
  assert.equal(listeners.has('agent:setup'), false)
  assert.doesNotMatch(ui.text(), /后台任务|上传新版 Agent 程序|接入成功/)
  await ui.click('返回列表')
  await settle()
  assert.equal(reads, 2)
  assert.match(ui.text(), /后台任务.*上传新版 Agent 程序.*接入成功/)
})
