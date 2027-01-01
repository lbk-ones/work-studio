import assert from 'node:assert/strict'
import test from 'node:test'
import { h, nextTick, reactive, Teleport, vShow } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { engineNames, engineTemplate } from '../src/database/engineTemplate.ts'
import { splitSQL } from '../src/database/sqlScript.ts'

const stub = tag => `import { h } from 'vue'; export default { render: () => h('${tag}') }`
const children = `SortChoice PageSizeSelect ScopePicker StructurePreview ConnectionManager TransactionButtons TabStrip
  DbEngineIcon ObjectDetails SqlCleanupButtons ResultPane ResultTablePicker ResizeHandle ScriptLibrary ScriptSidebar ClauseInput`
const mocks = {
  ...Object.fromEntries(children.split(/\s+/).map(name => ['./' + name + '.vue', stub('div')])),
  '../components/Modal.vue': 'export default () => null',
  'element-plus': 'export const ElDropdown = (_, { slots }) => slots.default?.(), ElDropdownItem = ElDropdown, ElDropdownMenu = ElDropdown',
  '../studio': 'export const api = {}, copyText = String, errorText = String, useStudio = () => ({})',
  './api': 'export const db = { scripts: async () => [] }, localDatabaseID = "local"; export class DatabaseError extends Error {}',
  './workspace': `import { inject } from 'vue'
    import { useWorkspace as create } from '/src/database/workspace.ts'
    export * from '/src/database/workspace.ts'
    export function useWorkspace(...args) { return Object.assign(inject('workspace'), create(...args)) }`,
  './ObjectBrowser.vue': stub('browser'),
  './WriteReview.vue': stub('review'),
  './SessionViews.vue': "import { h } from 'vue'; export default (props, { slots }) => h('views', props, slots.default())",
  './SqlTemplateMenu.vue': stub('templates'),
  // Only trace which document receives each edit. CodeMirror expansion is tested separately.
  './SqlEditor.vue': `import { h } from 'vue'
    export default { setup(_, { attrs, emit, expose }) {
      const insert = input => emit('change', attrs.doc.sql + (input.text ?? input))
      expose({ focus() {}, insert, insertQuery: insert })
      return () => h('editor')
    } }`,
}

async function mountSession(t) {
  const Panel = await databaseComponent(t, 'SessionPanel', mocks)
  const session = reactive({ profile: { engine: 'mysql' }, connection: { sessionId: 's', catalog: 'db', schema: 'public' } })
  const ws = {}
  // The in-memory renderer has neither element styles nor a document body.
  const beforeMount = vShow.beforeMount
  t.mock.method(vShow, 'beforeMount', (el, ...args) => { el.style = {}; beforeMount(el, ...args) })
  const teleport = Teleport.process
  t.mock.method(Teleport, 'process', (prev, node, ...args) => {
    node.props = { disabled: true }
    teleport(prev, node, ...args)
  })
  const originalWindow = globalThis.window
  globalThis.window ??= new EventTarget()
  const { all } = mountClient(t, () => h(Panel, { session, active: true, agent: 'local' }), app => {
    app.provide('workspace', ws)
    for (const type of ['ElInput', 'ElCheckbox', 'ElSelect', 'ElOption']) app.component(type, () => null)
  })
  t.after(() => { if (!originalWindow) delete globalThis.window })
  const props = tag => all().find(el => el.type === tag).props
  return { ws, props, session, all }
}

test('SQL toolbar keeps a highlighted AI label with its icon and full accessible name', async t => {
  const { all, session } = await mountSession(t)
  const button = () => all().find(node => node.type === 'button' && node.props['aria-label'] === 'SQLAI助手')
  const entry = button()
  assert.ok(entry)
  assert.match(entry.props.title, /SQLAI助手.*J/)
  assert.ok(entry.children.some(node => node.type === 'svg'))
  assert.ok(entry.children.some(node => node.type === 'strong' && node.text === 'AI'))
  session.profile.engine = 'redis'
  await nextTick()
  assert.equal(button(), undefined)
})

test('production editor routes a side-effecting SELECT to review before dispatch', async t => {
  const { ws, props, session, all } = await mountSession(t)
  Object.assign(session.profile, { production: true, name: 'prod' })
  const sql = "SELECT GET_LOCK('test', 1)"
  ws.tab.value.sql = sql
  await nextTick()
  props('editor').onRun('statement', splitSQL(sql, 'mysql'))
  for (let i = 0; i < 200 && !all().some(el => el.type === 'review'); i++) await new Promise(resolve => setTimeout(resolve, 5))
  assert.equal(props('review').writes[0].sql, sql)
  assert.equal(props('review').name, 'prod')
  assert.equal(ws.tab.value.results.length, 0)
})

test('Redis status and key navigation share one view and keep the active command draft and results', async t => {
  const { ws, props, session } = await mountSession(t)
  session.profile.engine = 'redis'
  const command = ws.tab.value
  command.sql = 'GET "profile"'
  command.results.push({ id: 1, pages: [], page: 0 })
  await nextTick()
  assert.equal(props('views').modelValue, 'command')
  props('views')['onUpdate:modelValue']('status')
  await nextTick()
  assert.equal(props('views').modelValue, 'status')
  for (const target of [{ catalog: '0', key: 'profile' }, { catalog: '3', key: 'profile' }, { catalog: '3' }]) {
    props('browser').onRedisKey(target)
    await nextTick()
    assert.equal(props('views').modelValue, 'key')
    assert.deepEqual(props('views').target, target)
    assert.equal(ws.tabs.value.length, 1)
  }
  props('views')['onUpdate:modelValue']('command')
  await nextTick()
  assert.equal(ws.tab.value, command)
  assert.equal(command.sql, 'GET "profile"')
  assert.equal(command.results.length, 1)
})

test('templates reuse the open script while browser shortcuts only reuse an active query', async t => {
  const { ws, props, session } = await mountSession(t)
  const choose = async (index = 0) => {
    const { items, disabled, onChoose } = props('templates')
    assert.ok(!disabled && items.length, session.profile.engine)
    await onChoose(items[index])
    await nextTick()
    return items[index].text
  }
  const draft = ws.tab.value
  draft.results.push({ id: 1, pages: [], page: 0 })
  for (const engine of Object.keys(engineNames)) {
    session.profile.engine = engine
    for (const mode of ['', ...Object.keys(engineTemplate(engine).compatibility ?? {})]) {
      session.connection.compatibility = mode
      await nextTick()
      const { items } = props('templates')
      if (engineTemplate(engine).workspace) {
        assert.deepEqual(items, [], 'dedicated clients must not offer SQL insertion')
        continue
      }
      assert.ok(items.length, engine)
      for (const [index, item] of items.entries()) {
        draft.sql = 'draft'
        const text = await choose(index)
        const name = [engine, mode, item.label].join(' ')
        assert.equal(ws.tabs.value.length, 1, name)
        assert.equal(ws.tab.value, draft, name)
        assert.equal(draft.sql, 'draft' + text, name)
        assert.equal(draft.results.length, 1, name)
      }
    }
  }

  session.profile.engine = 'postgresql'
  session.connection.compatibility = ''
  const table = { name: 'orders', type: 'TABLE', schema: 'public' }
  for (const kind of ['table', 'object']) {
    ws.newTab(kind, '', table)
    await nextTick()
    assert.equal(props('templates').target, draft.title)
    const before = draft.sql
    const text = await choose()
    assert.equal(ws.tab.value, draft)
    assert.equal(draft.sql, before + text)
    assert.equal(ws.scripts.value.length, 1)
  }
  for (const [event, input, expected] of [
    ['onGenerate', 'SELECT * FROM orders', 'SELECT * FROM orders'],
    ['onGenerate', 'SELECT COUNT(*) FROM orders', 'SELECT COUNT(*) FROM orders'],
    ['onInsert', 'Order ID', '"Order ID"'],
  ]) {
    for (const kind of ['query', 'table', 'object', 'empty']) {
      const original = ws.tab.value
      const before = original.sql
      if (kind === 'empty') {
        for (const item of [...ws.tabs.value]) ws.closeTab(item)
      } else if (kind !== 'query') ws.newTab(kind, '', table)
      await nextTick()
      if (kind === 'empty') assert.equal(props('templates').disabled, true)
      const count = ws.tabs.value.length
      await props('browser')[event](input)
      await nextTick()
      const reuse = kind === 'query'
      assert.equal(ws.tabs.value.length, count + (reuse ? 0 : 1), kind)
      assert.equal(ws.tab.value.kind, 'query')
      assert.equal(ws.tab.value === original, reuse)
      assert.equal(original.sql, before + (reuse ? expected : ''))
      assert.equal(ws.tab.value.sql, (reuse ? before : '') + expected)
    }
  }
  const saved = ws.tab.value.sql
  const pending = props('browser').onInsert('stale')
  props('browser').onQuery('')
  await pending
  await nextTick()
  assert.equal(ws.tabs.value.length, 2)
  assert.equal(ws.tabs.value[0].sql, saved)
  assert.equal(ws.tab.value.sql, '')
})
