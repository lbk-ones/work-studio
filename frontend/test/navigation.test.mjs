import assert from 'node:assert/strict'
import test from 'node:test'
import { activeNavigation, groups, loadNavigation } from '../src/navigation.ts'

test('默认折叠侧栏，保留用户明确选择的展开方式和可折叠分组', t => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, 'localStorage', previous)
    else delete globalThis.localStorage
  })
  let value = null
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: { getItem: () => value } })
  assert.deepEqual(loadNavigation(), { compact: true, folded: [] })
  value = JSON.stringify({ compact: false, folded: ['remote', 'credentials', 'workspace', 'delivery'] })
  assert.deepEqual(loadNavigation(), { compact: false, folded: ['remote'] })
  value = JSON.stringify({ compact: true, folded: ['database'] })
  assert.deepEqual(loadNavigation(), { compact: true, folded: ['database'] })
  value = 'invalid'
  assert.deepEqual(loadNavigation(), { compact: true, folded: [] })
})

test('侧栏每个入口只出现一次，本地和 Agent 数据库共享分组，凭证管理可直接打开', () => {
  const entries = groups.flatMap(group => group.items)
  assert.equal(entries.length, 16)
  assert.equal(new Set(entries.map(item => item.path)).size, entries.length)
  for (const item of entries) {
    assert.equal(activeNavigation(item.path).item, item)
    assert.ok(item.lines.length === 1 || item.lines.length === 2)
    for (const line of item.lines) assert.match(line, /^\p{Script=Han}{2}$/u)
  }
  assert.equal(new Set(entries.map(item => item.lines.join(''))).size, entries.length)
  assert.deepEqual(activeNavigation('/projects').item.lines, ['项目'])
  assert.equal(activeNavigation('/projects').item.name, '项目管理')
  assert.deepEqual(activeNavigation('/agent-shell').item.lines, ['节点', '终端'])
  assert.deepEqual(activeNavigation('/ssh-shell').item.lines, ['直连', '终端'])
  assert.deepEqual(activeNavigation('/').item.lines, ['总览'])

  for (const path of ['/database', '/agent-database', '/middleware']) assert.equal(activeNavigation(path).section, '数据库')
  assert.equal(activeNavigation('/middleware').item.name, '中间件')
  assert.notEqual(activeNavigation('/database').item.icon, activeNavigation('/agent-database').item.icon)
  for (const path of ['/agents', '/agent-monitor', '/agent-shell', '/ssh-shell']) {
    assert.equal(activeNavigation(path).section, '远程运维')
  }
  assert.equal(activeNavigation('/credentials').item.name, '凭证管理')
  assert.equal(activeNavigation('/credentials').section, undefined)
})

test('标题栏和侧栏使用同一分组，构建详情选中执行中心，设置页不误选工作台', () => {
  for (const path of ['/', '/projects', '/pipelines', '/parameters', '/tools', '/components', '/artifacts', '/executions/123']) {
    assert.equal(activeNavigation(path).section, 'CI/CD')
  }
  assert.equal(activeNavigation('/executions/123').item.path, '/executions')
  assert.equal(activeNavigation('/settings'), undefined)
  assert.equal(activeNavigation('/executions-archive'), undefined)
})
