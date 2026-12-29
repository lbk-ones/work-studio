import assert from 'node:assert/strict'
import test from 'node:test'
import { setImmediate as settle } from 'node:timers/promises'
import { h, nextTick } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { agentDownloadURL, agentReleaseOptions, releaseTag } from '../src/releases.ts'

const releases = 'https://github.com/lbk-ones/work-studio/releases'

test('Agent downloads use official release assets for all six targets, even without a version list', () => {
  for (const os of ['windows', 'darwin', 'linux']) {
    for (const arch of ['amd64', 'arm64']) {
      const name = 'workstudio-agent-' + os + '-' + arch + (os === 'windows' ? '.exe' : '.tar.gz')
      assert.equal(agentDownloadURL('latest', os, arch), releases + '/latest/download/' + name)
      for (const version of ['1.0.32', ' v1.0.32 '])
        assert.equal(agentDownloadURL(version, os, arch), releases + '/download/v1.0.32/' + name)
    }
  }
})

test('release links reject invalid tags, platforms and paths', () => {
  for (const version of ['', 'v1', 'v1.01.0', '1.0.3-rc1', '1.2.3/other', '../latest', 'https://example.com']) {
    assert.equal(releaseTag(version), '')
    assert.equal(agentDownloadURL(version, 'linux', 'arm64'), '')
  }
  assert.equal(agentDownloadURL('latest', 'linux', '../arm64'), '')
  assert.equal(agentDownloadURL('latest', 'other', 'amd64'), '')
})

const linux = 'workstudio-agent-linux-amd64.tar.gz'
const arm = 'workstudio-agent-linux-arm64.tar.gz'
const windows = 'workstudio-agent-windows-amd64.exe'
const recent = [
  { tag: 'v2.11.0', prerelease: true, assets: [windows, linux + '.sha256'] },
  { tag: 'v2.10.0', prerelease: true, assets: [linux] },
  { tag: 'v2.9.0', prerelease: false, assets: [linux, arm] },
  { tag: 'v2.8.0', prerelease: false, assets: null },
  { tag: 'v2.7.0', prerelease: true, assets: [arm] },
]

test('Agent release options preserve server version order and require an exact uploaded asset for the target', () => {
  const options = (system, cpu, include = false) =>
    agentReleaseOptions([...recent, { tag: 'v2.5.0/../', assets: [linux], prerelease: false }], system, cpu, include).map(item => item.tag)
  assert.deepEqual(options('linux', 'amd64'), ['v2.9.0'])
  assert.deepEqual(options('linux', 'amd64', true), ['v2.10.0', 'v2.9.0'])
  assert.deepEqual(options('linux', 'arm64', true), ['v2.9.0', 'v2.7.0'])
  assert.deepEqual(options('windows', 'amd64'), [])
  assert.deepEqual(options('windows', 'amd64', true), ['v2.11.0'])
  assert.deepEqual(options('darwin', 'arm64', true), [])
})

async function downloadDialog(t, fetch) {
  const opened = []
  globalThis.agentDownloadMock = { api: { AgentReleases: fetch }, Browser: { OpenURL: url => opened.push(url) } }
  t.after(() => { delete globalThis.agentDownloadMock })
  const Dialog = await databaseComponent(t, '../components/AgentDownloadDialog', {
    '../studio': 'export const { api } = globalThis.agentDownloadMock, errorText = e => e.message',
    '@wailsio/runtime': 'export const { Browser } = globalThis.agentDownloadMock',
    './Modal.vue': 'export default (_, { slots }) => slots.default()',
  })
  const { all, role } = mountClient(t, () => h(Dialog, { platform: 'linux', arch: 'amd64' }), app => {
    for (const [name, tag] of Object.entries({ Button: 'button', Checkbox: 'checkbox', Form: 'form', FormItem: 'div',
      Select: 'select', Option: 'option' }))
      app.component('El' + name, (_, { attrs, slots }) => h(tag, attrs, slots.default?.()))
  })
  const find = name => all().find(el => el.props['aria-label'] === name || el.type === name)
  const change = async (name, value) => {
    find(name).props['onUpdate:modelValue'](value)
    await nextTick()
  }
  await settle()
  return {
    opened, change, find, role,
    options: () => find('Agent 版本').options.map(option => option.props.label),
    disabled: () => all().find(el => el.props.nativeType === 'submit' || el.props['native-type'] === 'submit').props.disabled,
    submit: () => find('form').props.onSubmit({ preventDefault() {} }),
    retry: () => all().find(el => el.type === 'button' && el.props.text !== undefined).props.onClick(),
  }
}

test('including prereleases pins latest to the newest available build, and invalid explicit choices never fall back', async t => {
  const ui = await downloadDialog(t, async () => recent)
  assert.equal(ui.find('checkbox').props.modelValue, false)
  assert.deepEqual(ui.options(), ['最新版（正式版）', 'v2.9.0 · 正式版'])
  await ui.submit()
  assert.equal(ui.opened.pop(), releases + '/latest/download/' + linux)
  await ui.change('checkbox', true)
  assert.match(ui.options()[0], /v2\.10\.0.*预发布版/)
  await ui.submit()
  assert.equal(ui.opened.pop(), releases + '/download/v2.10.0/' + linux)
  await ui.change('CPU 架构', 'arm64')
  assert.match(ui.options()[0], /v2\.9\.0.*正式版/)
  await ui.submit()
  assert.equal(ui.opened.pop(), releases + '/download/v2.9.0/' + arm)
  await ui.change('Agent 版本', 'v2.7.0')
  await ui.change('checkbox', false)
  assert.equal(ui.disabled(), true)
  assert.match(ui.role('alert')[0].text, /v2\.7\.0.*预发布版/)
  await ui.submit()
  await ui.change('checkbox', true)
  await ui.change('目标系统', 'windows')
  assert.equal(ui.disabled(), true)
  assert.match(ui.role('alert')[0].text, /尚未提供/)
  await ui.submit()
  await ui.change('Agent 版本', 'latest')
  assert.match(ui.role('alert')[0].text, /没有适用/)
  await ui.submit()
  assert.deepEqual(ui.opened, [])
  await ui.change('Agent 版本', '1.0.32')
  await ui.submit()
  assert.equal(ui.opened.pop(), releases + '/download/v1.0.32/workstudio-agent-windows-arm64.exe')
})

test('release loading or failure never redirects prerelease latest to stable, and retry can restore it', async t => {
  const pending = Promise.withResolvers()
  let count = 0
  const ui = await downloadDialog(t, async () => ++count === 1 ? pending.promise : recent)
  assert.equal(ui.disabled(), false)
  await ui.change('checkbox', true)
  assert.equal(ui.disabled(), true)
  pending.reject(Error('offline'))
  await settle()
  assert.equal(ui.disabled(), true)
  await ui.submit()
  assert.deepEqual(ui.opened, [])
  await ui.change('Agent 版本', 'v1.0.32')
  await ui.submit()
  assert.equal(ui.opened.pop(), releases + '/download/v1.0.32/' + linux)
  await ui.change('Agent 版本', 'latest')
  await ui.retry()
  await ui.submit()
  assert.equal(ui.opened.pop(), releases + '/download/v2.10.0/' + linux)
})
