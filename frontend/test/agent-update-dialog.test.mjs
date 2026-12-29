import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, nextTick } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const worker = { id: 'a', name: 'worker', address: 'https://worker:18765', version: '1.0.0', capabilities: {} }
const ssh = { id: 'ssh', revision: 'rev', username: 'builder', host: 'worker:22' }
const request = { nodeId: worker.id, address: worker.address, credentialId: ssh.id, revision: ssh.revision,
  confirmedFingerprint: '', expectedVersion: '', enrollOnly: false }

async function mount(t, props, api) {
  const closed = [], listeners = new Map()
  globalThis.agentUpdateMock = {
    api: { AgentUpdateCredentials: async () => [ssh], ...api },
    Events: { On(key, fn) { listeners.set(key, fn); return () => listeners.delete(key) } },
  }
  t.after(() => { delete globalThis.agentUpdateMock })
  const Dialog = await databaseComponent(t, '../components/AgentUpdateDialog', {
    '../studio': 'export const { api } = globalThis.agentUpdateMock, errorText = e => e.message',
    '@wailsio/runtime': 'export const { Events } = globalThis.agentUpdateMock',
    './Modal.vue': 'export default (_, { slots }) => [slots.default(), slots.footer()]',
  })
  const client = mountClient(t, () => h(Dialog, {
    nodes: [worker], mode: 'update', ...props, onClose: ids => closed.push(ids),
  }), app => {
    for (const tag of ['Button', 'Select', 'Option', 'Checkbox']) {
      app.component('El' + tag, (_, { attrs, slots }) => h(tag.toLowerCase(), attrs, slots.default?.()))
    }
  })
  const text = el => client.all(el).map(node => node.text).join('').trim()
  const click = async name => {
    const button = client.all().find(el => el.type === 'button' && text(el) === name)
    assert.ok(button && !button.props.disabled, name)
    await button.props.onClick()
    await nextTick()
  }
  await settle()
  return { closed, listeners, text, click }
}

test('single update closes on enqueue and guards against duplicate submissions', async t => {
  const accepted = Promise.withResolvers(), calls = []
  const ui = await mount(t, {}, {
    StartAgentUpdates(requests) { calls.push(requests); return accepted.promise },
  })
  assert.match(ui.text(), /后台运行.*远程 Agent.*主页/)
  assert.equal(ui.listeners.size, 0)
  const first = ui.click('一键更新')
  await ui.click('一键更新')
  assert.deepEqual(calls, [[request]])
  assert.deepEqual(ui.closed, [])
  accepted.resolve('batch-id')
  await first
  assert.deepEqual(ui.closed, [['a']])
})

test('batch update submits eligible nodes in order with their own credentials and version guards', async t => {
  const calls = []
  const second = { ...worker, id: 'b', address: 'https://b', version: '1.1.0', versionStatus: 'current', sshCredentialId: 'saved' }
  const ui = await mount(t, { mode: 'batch', nodes: [worker, { ...worker, id: 'skip' }, second] }, {
    AgentUpdateCredentials: async id => id === 'a' ? [ssh] : id === 'skip' ? [] : [ssh, { ...ssh, id: 'saved', revision: 'new' }],
    StartAgentUpdates: async requests => { calls.push(requests); return 'id' },
  })
  assert.match(ui.text(), /重新安装并重启.*缺少同一主机.*待提交 2.*跳过 1/)
  await ui.click('一键更新（2）')
  assert.deepEqual(calls, [[
    { ...request, expectedVersion: worker.version },
    { ...request, nodeId: second.id, address: second.address, credentialId: 'saved', revision: 'new', expectedVersion: second.version },
  ]])
  assert.deepEqual(ui.closed, [['a', 'b']])
})

test('certificate-only retry preserves the mode and leaves the dialog open on submission error', async t => {
  const calls = []
  const ui = await mount(t, { enrollOnly: true }, {
    async StartAgentUpdates(requests) {
      calls.push(requests)
      if (calls.length === 1) throw Error('已有 Agent 更新任务')
      return 'id'
    },
  })
  await ui.click('仅登记证书')
  assert.deepEqual(ui.closed, [])
  assert.match(ui.text(), /已有 Agent 更新任务/)
  await ui.click('仅登记证书')
  assert.deepEqual(calls, [[{ ...request, enrollOnly: true }], [{ ...request, enrollOnly: true }]])
  assert.deepEqual(ui.closed, [['a']])
})

test('restart still waits for explicit SSH confirmation and reports progress in the dialog', async t => {
  const done = Promise.withResolvers(), calls = []
  const ui = await mount(t, { mode: 'restart' }, {
    async RestartAgent(req) { calls.push(req); return calls.length === 1 ? { fingerprint: 'SHA256:key' } : done.promise },
  })
  await ui.click('确认重启')
  assert.match(ui.text(), /worker:22.*SHA256:key/)
  const running = ui.click('指纹一致，继续重启')
  assert.deepEqual(calls, [request, { ...request, confirmedFingerprint: 'SHA256:key' }])
  ui.listeners.get('agent:restart')({ data: { id: worker.id, stage: '验证服务' } })
  await nextTick()
  assert.match(ui.text(), /验证服务/)
  done.resolve({ version: '1.0.0' })
  await running
  assert.match(ui.text(), /已重启并通过连接测试.*1\.0\.0/)
  assert.deepEqual(ui.closed, [])
  await ui.click('完成')
  assert.deepEqual(ui.closed, [['a']])
})
