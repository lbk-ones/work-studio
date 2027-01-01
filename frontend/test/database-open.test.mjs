import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, nextTick, ref, vShow } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { scopeSelection } from '../src/database/scopeSelection.ts'
import { metadataTemplate } from '../src/database/engineTemplate.ts'
import { defaultEditorScope, editorScope } from '../src/database/editorScope.ts'

const connection = sessionId => ({ sessionId, inTransaction: false, readOnly: true })
const restored = { drafts: [{ sql: 'SELECT 1' }] }

async function workbench(t, engine = 'mysql') {
  const active = ref(true)
  const listeners = new Set(), closes = [], notices = [], reads = []
  const env = globalThis.openTest = {
    async profiles() {
      return ['a','b'].map(id => ({ id, name: id, engine, driverId: engine+'@1', database: 'before', agentId: 'node' }))
    },
    async Agents() { return [{ id: 'node', name: 'test', connection: 'ONLINE' }] },
    async DatabaseRecovery(id) { reads.push(id); return restored },
    async open(id) { return connection(id+'-session') },
    async close(id) { closes.push(id) },
    onExpired(fn) { listeners.add(fn); return () => listeners.delete(fn) },
    tell(text) { notices.push(text) },
  }
  const placeholder = 'export default () => null'
  const View = await databaseComponent(t, '../views/AgentDatabase', {
    'element-plus': 'export const ElPopover={inheritAttrs:false, render(){return [this.$slots.reference(),this.$slots.default()]}}',
    'vue-router': 'export const useRoute=()=>({path:"/agent-database",query:{}})',
    '../studio': 'export const api=globalThis.openTest, useStudio=()=>api, errorText=e=>e.message',
    '../windowControls': 'export const workspaceExpanded=false, titleDoubleClick=()=>{}',
    '../database/api': 'export const db=globalThis.openTest,localDatabaseID="local"',
    '../database/connection': 'export const connectionMatches=()=>true,connectionEngineName=p=>p.engine',
    '../database/workspace': 'export const canAutoReconnect=()=>false',
    '../database/ConnectionDialog.vue': 'import {h} from "vue"; export default (_, {attrs}) => h("edit",attrs)',
    '../database/workbench.css': '',
    '../database/DbEngineIcon.vue': placeholder,
    '../database/RefreshTasks.vue': placeholder,
    '../components/Modal.vue': placeholder,
    '../components/ClientSignature.vue': placeholder,
    '../components/WindowControls.vue': placeholder,
    '../database/SessionTabs.vue': 'import {h} from "vue"; export default (_, {attrs}) => h("tabs",attrs)',
    '../database/SessionPanel.vue': 'import {h} from "vue"; export default (_, {attrs}) => h("session",attrs)',
  })
  // v-show needs a style object on the test renderer's lightweight nodes.
  t.mock.method(vShow, 'beforeMount', el => { el.style = {} })
  const ui = mountClient(t, () => active.value && h(View), app => {
    for (const name of ['ElInput','ElButton','ElSelect','ElOption','RouterLink'])
      app.component(name, (_, {attrs, slots}) => h('control',attrs,slots.default?.()))
  })
  t.after(() => { delete globalThis.openTest })
  await settle()
  const open = i => ui.all().filter(n => n.props.class === 'profile-name')[i].props.onClick()
  const expire = id => listeners.forEach(fn => fn(id))
  const sessions = () => ui.all().find(n => n.type === 'tabs').props.sessions
  const panel = async () => {
    for (let i = 0; i < 200; i++) {
      const item = ui.all().find(n => n.type === 'session')
      if (item) return item
      await new Promise(resolve => setTimeout(resolve, 5))
    }
    assert.fail('expected an attached editor')
  }
  const hide = async () => { active.value = false; await nextTick() }
  return { env, ui, open, sessions, panel, expire, hide, listeners, closes, notices, reads }
}

test('the database header manages independent font sizes and resets one or both without opening a connection', async t => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  const storage = new Map([['work-studio.sql.font-size', '17']])
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value),
  } })
  t.after(() => { if (previous) Object.defineProperty(globalThis, 'localStorage', previous); else delete globalThis.localStorage })
  const { ui, sessions } = await workbench(t)
  const control = label => ui.all().find(node => node.props['aria-label'] === label).props
  const browser = () => control('对象浏览器字号')
  const editor = () => control('SQL 编辑器字号')
  const css = () => ui.find('database-studio').props.style['--db-browser-font-size']
  const reset = () => control('全部恢复默认字号')
  assert.ok(control('数据库字号设置'))
  assert.deepEqual([browser().modelValue, editor().modelValue, css()], [12, 17, '12px'])
  browser()['onUpdate:modelValue'](20)
  editor()['onUpdate:modelValue'](23)
  await nextTick()
  assert.deepEqual([css(), editor().modelValue], ['20px', 23])
  assert.equal(storage.get('work-studio.database.browser.font-size'), '20')
  assert.equal(storage.get('work-studio.sql.font-size'), '23')
  control('恢复对象浏览器默认字号').onClick()
  await nextTick()
  assert.deepEqual([css(), editor().modelValue], ['12px', 23])
  assert.ok(control('恢复对象浏览器默认字号').disabled)
  browser()['onUpdate:modelValue'](16)
  await nextTick()
  reset().onClick()
  await nextTick()
  assert.deepEqual([browser().modelValue, editor().modelValue, css()], [12, 13, '12px'])
  assert.equal(storage.get('work-studio.database.browser.font-size'), '12')
  assert.equal(storage.get('work-studio.sql.font-size'), '13')
  assert.ok(reset().disabled)
  assert.equal(sessions().length, 0)
})

test('changing or clearing the database or changing drivers drops both remembered scopes only for that profile', async t => {
  const storage = new Map()
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value), removeItem: key => storage.delete(key),
  } })
  t.after(() => { if (previous) Object.defineProperty(globalThis, 'localStorage', previous); else delete globalThis.localStorage })
  const u = await workbench(t)
  const levels = metadataTemplate('mysql').namespaces
  const selection = profile => scopeSelection(profile, 'mysql', levels, { catalog: profile.database, schema: '' })
  const [original, other] = await u.env.profiles()
  const remembered = { catalog: 'previous_choice', schema: '' }
  selection(other).rememberEditor(remembered)
  for (const patch of [{ name: 'Display', group: 'Group', color: '#123456', pool: { idleMinutes: 5 } },
    { database: 'after' }, { database: '' }, { driverId: 'mysql@2' }]) {
    selection(original).save([remembered])
    selection(original).rememberEditor(remembered)
    u.ui.all().find(n => n.props['aria-label'] === '编辑 a').props.onClick()
    let dialog
    for (let i = 0; i < 200 && !dialog; i++) {
      await new Promise(resolve => setTimeout(resolve, 5))
      dialog = u.ui.all().find(n => n.type === 'edit')
    }
    assert.ok(dialog)
    const profile = { ...dialog.props.profile, ...patch }
    await dialog.props.onSaved(profile, false)
    await nextTick()
    const saved = selection(profile)
    assert.deepEqual(selection(other).editorDefault(), remembered)
    if (patch.name) {
      assert.deepEqual(saved.restore(), [remembered])
      assert.deepEqual(saved.editorDefault(), remembered)
      continue
    }
    assert.deepEqual(saved.restore(), [{ catalog: profile.database, schema: '' }])
    assert.equal(saved.editorDefault(), undefined)
    if (!profile.database) {
      const target = await defaultEditorScope(editorScope('mysql', levels), { catalog: '', schema: '' }, '',
        saved.editorDefault(), saved.restore(), async () => ({ objects: [{ name: 'fresh' }] }))
      assert.equal(target.catalog, 'fresh')
    }
  }
})

test('leaving the workspace mid-refresh prevents a saved connection from opening after unmount', async t => {
  const u = await workbench(t)
  const profiles = await u.env.profiles()
  u.ui.all().find(n => n.props['aria-label'] === '编辑 a').props.onClick()
  const dialog = () => u.ui.all().find(n => n.type === 'edit')
  for (let i = 0; i < 200 && !dialog(); i++) await new Promise(resolve => setTimeout(resolve, 5))
  const pending = Promise.withResolvers()
  let opened = 0
  u.env.profiles = () => pending.promise
  u.env.open = async id => { opened++; return connection(id) }
  const save = dialog().props.onSaved(profiles[0], true)
  await u.hide()
  pending.resolve(profiles)
  await save
  assert.equal(opened, 0)
  assert.equal(u.reads.length, 0)
})

test('an expired reply never becomes live while restoring drafts, even when another profile opens', async t => {
  const u = await workbench(t)
  const slow = Promise.withResolvers()
  const recover = u.env.DatabaseRecovery
  u.env.DatabaseRecovery = id => id === 'a' ? slow.promise : recover(id)
  const first = u.open(0)
  await settle()
  u.expire('a-session')
  await u.open(1)
  slow.resolve(restored)
  await first
  await u.panel()
  assert.deepEqual(u.sessions().map(s => s.profile.id), ['b'])
  assert.equal(u.notices.length, 1)
  assert.equal(u.ui.role('alert').length, 1)
  assert.deepEqual(u.closes, [])
  u.expire('b-session')
  assert.equal(u.sessions()[0].expired, true)
})

test('expiry before a reply and failed opens leave no stale IDs or reconnect state', async t => {
  const u = await workbench(t)
  const slow = Promise.withResolvers()
  u.env.open = () => slow.promise
  const first = u.open(0)
  u.expire('unrelated')
  u.expire('before')
  slow.resolve(connection('before'))
  await first
  assert.equal(u.sessions().length, 0)
  u.env.open = async () => { throw Error('cancelled') }
  await u.open(0)
  assert.equal(u.sessions().length, 0)
  // A synthetic ID reuse makes the lifetime of the temporary set observable.
  u.env.open = async () => connection('before')
  await u.open(0)
  const live = u.sessions()[0]
  assert.equal(live.expired, false)
  assert.equal(live.recovery.drafts[0].sql, 'SELECT 1')
  u.expire('before')
  const panel = await u.panel()
  const reconnect = () => panel.props.onReconnect()
  const retry = Promise.withResolvers()
  u.env.open = () => retry.promise
  const pending = reconnect()
  assert.equal(live.reconnecting, true)
  u.expire('retry')
  retry.resolve(connection('retry'))
  await pending
  assert.equal(live.reconnecting, false)
  assert.equal(live.expired, true)
  assert.equal(live.connection.sessionId, 'before')
  u.env.open = async () => connection('fresh')
  await reconnect()
  assert.equal(live.expired, false)
  assert.equal(live.connection.sessionId, 'fresh')
  assert.equal(u.reads.length, 3, 'a reconnect never overwrites the editor from disk')
  await u.hide()
  assert.deepEqual(u.closes, ['fresh'])
})

test('unmount closes a returned connection without waiting for recovery and releases late replies once', async t => {
  const u = await workbench(t)
  const slow = Promise.withResolvers(), opening = Promise.withResolvers()
  u.env.DatabaseRecovery = id => id === 'a' ? slow.promise : Promise.resolve(restored)
  u.env.open = id => id === 'a' ? Promise.resolve(connection('own')) : opening.promise
  const first = u.open(0), second = u.open(1)
  await settle()
  await u.hide()
  assert.equal(u.listeners.size, 0)
  assert.deepEqual(u.closes, ['own'])
  slow.reject(Error('read failed'))
  opening.resolve(connection('late'))
  await Promise.all([first,second])
  assert.deepEqual(u.closes, ['own','late'])
  assert.equal(u.notices.length, 0)
})

test('invalid model handles are released even on a failed close and never start draft recovery', async t => {
  const u = await workbench(t, 'qdrant')
  let attempt = 0
  u.env.open = async () => ({...connection('rejected-'+ ++attempt), readOnly: false})
  const close = u.env.close
  u.env.close = async id => { await close(id); throw Error('lost') }
  await u.open(0)
  u.env.close = close
  await u.open(0)
  assert.deepEqual(u.closes, ['rejected-1','rejected-2'])
  assert.equal(u.sessions().length, 0)
  assert.equal(u.reads.length, 0)
})

test('a failed draft save keeps a live editor, but cannot orphan its closing connection on unmount', async t => {
  const u = await workbench(t)
  await u.open(0)
  const panel = await u.panel()
  const session = u.sessions()[0]
  session.saveRecovery = async () => { throw Error('storage unavailable') }
  panel.props.onDisconnect()
  await settle()
  assert.equal(u.ui.role('alert').length, 1)
  assert.equal(session.closing, false)
  assert.deepEqual(u.closes, [])
  const saving = Promise.withResolvers()
  session.saveRecovery = () => saving.promise
  panel.props.onDisconnect()
  assert.equal(session.closing, true)
  await u.hide()
  saving.reject(Error('storage unavailable'))
  await settle()
  assert.deepEqual(u.closes, ['a-session'])
})
