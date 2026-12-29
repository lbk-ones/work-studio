import assert from 'node:assert/strict'
import test from 'node:test'
import { h, nextTick, ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

test('窄侧栏分组可独立收起，凭证和设置仍可访问，切换宽度和重载后保留状态', async t => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  const storage = new Map()
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value),
  } })
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, 'localStorage', previous)
    else delete globalThis.localStorage
  })

  const Sidebar = await databaseComponent(t, '../components/AppSidebar')
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:path(.*)', component: {} }] })
  await router.push('/')
  const key = ref(0)
  const { all, find } = mountClient(t, () => h(Sidebar, { path: router.currentRoute.value.path, key: key.value }),
    app => app.use(router))
  const hasClass = (el, name) => el.props.class?.split(' ').includes(name)
  const headings = () => all().filter(el => el.type === 'button' && hasClass(el, 'nav-heading'))
  const heading = id => headings().find(el => el.props['aria-controls'] === 'nav-' + id)
  const click = async el => { await el.props.onClick({ preventDefault() {} }); await nextTick() }
  function check(compact, ...folded) {
    assert.equal(hasClass(find('sidebar'), 'compact-nav'), compact)
    assert.equal(headings().length, 3)
    for (const id of ['cicd', 'database', 'remote']) {
      const collapsed = folded.includes(id)
      assert.equal(heading(id).props['aria-expanded'], !collapsed, id)
      const panel = all().find(el => hasClass(el, 'nav-fold') && el.props.id === 'nav-' + id)
      assert.equal(panel.props.inert, collapsed, id)
      assert.equal(panel.props['aria-hidden'], collapsed, id)
      assert.ok(all(panel).some(el => hasClass(el, 'nav-links')), id)
    }
  }

  check(true)
  await click(heading('database'))
  check(true, 'database')
  await click(heading('remote'))
  check(true, 'database', 'remote')
  await click(heading('cicd'))
  check(true, 'cicd', 'database', 'remote')
  assert.ok(hasClass(heading('cicd'), 'selected'))
  for (const path of ['/credentials', '/settings']) {
    const link = all().find(el => el.props.href === path)
    assert.ok(link, path)
    for (let el = link; el; el = el.parent) assert.ok(!el.props.inert, path)
    await click(link)
    assert.equal(router.currentRoute.value.path, path)
    assert.ok(hasClass(link, 'selected'))
    assert.ok(!headings().some(el => hasClass(el, 'selected')))
  }
  await click(heading('database'))
  check(true, 'cicd', 'remote')
  await click(find('nav-toggle'))
  check(false, 'cicd', 'remote')
  key.value++
  await nextTick()
  check(false, 'cicd', 'remote')
  await click(find('nav-toggle'))
  check(true, 'cicd', 'remote')
})
