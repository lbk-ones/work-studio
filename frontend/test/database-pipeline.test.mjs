import assert from 'node:assert/strict'
import test from 'node:test'
import { h, nextTick, reactive } from 'vue'
import { databaseCheckID, databaseCheckProject, prepareDatabaseCheck } from '../src/databaseCheck.ts'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const flush = async () => { await new Promise(resolve => setImmediate(resolve)); await nextTick() }
const env = (projectId, extra = {}) => ({
  id: projectId + '-env', projectId, name: projectId + ' stage', stage: 'test', production: false,
  scope: 'sales', engine: 'mysql', pipelineId: 'owned', pipelineVersion: 8, problem: '',
  profileId: 'hidden-profile', revision: 'hidden-revision', ...extra,
})
const step = projectId => ({
  component: databaseCheckID, name: 'Check', timeout: 30,
  settings: { projectId, environmentId: projectId + '-env', table: '', columns: '' },
})
const content = ui => ui.all().map(node => node.text).join('')
const projects = [{ id: 'a', name: 'First', path: 'hidden-project-path' }, { id: 'b', name: 'Second' }]
function elements(app) {
  for (const name of ['el-select', 'el-option', 'el-form-item', 'el-input', 'el-button']) {
    app.component(name, {
      inheritAttrs: false,
      setup: (_, { attrs, slots }) => () => h(name, { ...attrs }, slots.default?.()),
    })
  }
}

async function editor(t, options = {}) {
  const calls = []
  globalThis.pipelineEnvironmentTest = {
    async Projects() {
      calls.push('projects')
      return projects
    },
    async DatabaseEnvironments(id) {
      calls.push(id)
      return options.environments ? options.environments(id) : [env(id)]
    },
  }
  t.after(() => { delete globalThis.pipelineEnvironmentTest })
  const Fields = await databaseComponent(t, '../components/DatabaseCheckFields', {
    '../studio': 'export const api = globalThis.pipelineEnvironmentTest, errorText = reason => reason.message, requiredField = () => []',
  })
  const state = reactive({
    step: step('a'), localBuild: true, pipelineId: 'owned', pipelineVersion: 8, projectId: options.fixed,
  })
  const ui = mountClient(t, () => h('main', [
    h(Fields, { path: 'main', ...state }),
    ...(options.second ? [h(Fields, { path: 'post', ...state, step: options.second })] : []),
  ]), elements)
  await flush()
  const label = text => ui.all().find(node => node.props['aria-label'] === text)
  const update = async (name, value) => {
    await label(name).props['onUpdate:modelValue'](value)
    await flush()
  }
  const refresh = async () => {
    await ui.all().find(node => node.type === 'el-button').props.onClick()
    await flush()
  }
  const captions = () => ui.all().filter(node => node.type === 'el-option').map(node => node.props.label)
  return { ...ui, calls, state, label, update, refresh, captions }
}

test('database step replaces hidden tool, credential, script and local-prefix settings without altering post actions', () => {
  const draft = {
    component: 'shell-script', settings: { source: 'inline', script: 'hidden-script' }, command: 'hidden-command',
    argsText: 'hidden-args', credentialId: 'hidden-secret', toolVersion: 'hidden-version', workDir: 'hidden-path',
    pattern: 'hidden-glob', selectedTool: 'hidden-tool', timeout: 300, local: true, post: { component: 'notify' },
  }
  prepareDatabaseCheck(draft, 'a')
  assert.equal(draft.component, databaseCheckID)
  assert.equal(draft.timeout, 30)
  assert.equal(draft.local, false)
  assert.equal(draft.post.component, 'notify')
  assert.deepEqual(draft.settings, { projectId: 'a', environmentId: '', table: '', columns: '' })
  assert.doesNotMatch(JSON.stringify(draft), /hidden-/)
  const owner = (...steps) => databaseCheckProject({ stages: [{ steps }] })
  assert.equal(owner({ component: 'process' }), '')
  assert.equal(owner(draft), 'a')
  assert.equal(owner({ component: 'process', post: step('b') }), 'b')
  assert.equal(owner(draft, { component: 'process', post: step('b') }), '')
  assert.equal(owner(draft, step('a')), 'a')
})

test('editor shares pending reads, locks the owning project, and refreshes stale authorizations', async t => {
  let current = env('b', { production: true })
  const ui = await editor(t, { fixed: 'b', second: reactive(step('b')), environments: () => [current, env('a')] })
  assert.deepEqual(ui.calls, ['projects', 'b'])
  assert.equal(ui.state.step.settings.projectId, 'b')
  assert.equal(ui.state.step.settings.environmentId, '')
  assert.equal(ui.label('校验项目').props.disabled, true)
  await ui.update('校验项目', 'a')
  assert.equal(ui.state.step.settings.projectId, 'b')
  assert.ok(ui.captions().includes('b stage · 生产 · mysql · sales'))
  assert.ok(ui.captions().every(item => !item.includes('a stage')))
  await ui.update('数据库环境', 'b-env')
  assert.match(content(ui), /当前已授权 v8/)
  await ui.update('校验基础表', 'items')
  await ui.update('必需字段', 'id bigint\nname varchar(50)')
  await ui.update('最少行数', '2')
  await ui.update('最多行数', '100')
  assert.deepEqual(ui.state.step.settings, {
    projectId: 'b', environmentId: 'b-env', table: 'items', columns: 'id bigint\nname varchar(50)', minRows: '2', maxRows: '100',
  })
  assert.deepEqual(ui.calls, ['projects', 'b'])
  current = env('b', { problem: '需要重新授权' })
  await ui.refresh()
  assert.match(content(ui), /需要重新授权/)
  assert.deepEqual(ui.calls, ['projects', 'b', 'projects', 'b'])
  assert.doesNotMatch(content(ui) + JSON.stringify(ui.captions()) + JSON.stringify(ui.state.step), /hidden-/)
})

test('switching the project clears the environment and ignores late responses and stale choices', async t => {
  let resolveFirst
  const late = new Promise(resolve => { resolveFirst = resolve })
  const ui = await editor(t, { environments: id => id === 'a' ? late : [env('b', { pipelineId: '' })] })
  assert.equal(ui.label('数据库环境').props.disabled, true)
  await ui.update('校验项目', 'b')
  assert.equal(ui.state.step.settings.environmentId, '')
  await ui.update('数据库环境', 'a-env')
  assert.equal(ui.state.step.settings.environmentId, '')
  await ui.update('数据库环境', 'b-env')
  assert.match(content(ui), /暂未授权/)
  resolveFirst([env('a')])
  await flush()
  assert.ok(ui.captions().includes('b stage · 测试 · mysql · sales'))
  assert.ok(ui.captions().every(option => !option.includes('a stage')))
  assert.equal(ui.state.step.settings.environmentId, 'b-env')
  assert.match(content(ui), /暂未授权/)
  ui.state.localBuild = false
  await nextTick()
  assert.match(content(ui), /执行节点切换为本机/)
})

test('expired grants, deleted environments and offline refresh failures have distinct notices', async t => {
  let values = [env('a', { pipelineVersion: 7 })]
  const ui = await editor(t, { environments() {
    if (values instanceof Error) throw values
    return values
  } })
  assert.match(content(ui), /授权版本不匹配/)
  values = [env('a', { pipelineId: 'another' })]
  await ui.refresh()
  assert.match(content(ui), /授权给另一条流水线/)
  values = [env('a', { id: 'different' })]
  await ui.refresh()
  assert.match(content(ui), /原环境已不可用/)
  values = new Error('环境暂时不可用')
  await ui.refresh()
  assert.equal(ui.role('alert')[0].text, '环境暂时不可用')
  assert.ok(ui.captions().every(option => !option.includes('a stage')))
  values = null
  await ui.refresh()
  assert.match(content(ui), /配置数据库环境/)
})

test('execution details render commented suggestions only as inert review text on a completed mismatch', async t => {
  const Report = await databaseComponent(t, '../components/DatabaseCheckReport')
  const check = reactive({
    review: 'required', summary: '需检查字段', environment: 'Live', production: true, engine: 'mysql',
    scope: 'orders', table: 'items', missing: ['note'], mismatched: ['id bigint'],
    suggestions: ['-- ALTER TABLE items ADD COLUMN note TEXT NULL;', '<script>alert(1)</script>'],
  })
  const ui = mountClient(t, () => h(Report, { name: 'Check', check }))
  assert.match(content(ui), /生产环境.*待人工审核/)
  assert.match(content(ui), /缺少字段 · note/)
  assert.match(content(ui), /id bigint/)
  assert.match(ui.all().find(node => node.type === 'pre').text, /<script>/)
  assert.ok(!ui.all().some(node => ['button', 'a', 'script'].includes(node.type)))
  for (const [review, label] of [['blocked', '未能完成'], ['cancelled', '已取消'], ['timeout', '已超时'], ['passed', '校验通过']]) {
    check.review = review
    await nextTick()
    assert.ok(content(ui).includes(label))
    assert.doesNotMatch(content(ui), /ALTER TABLE|note|bigint|script/)
  }
})
