import test from 'node:test'
import assert from 'node:assert/strict'
import { h, nextTick, reactive } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const modal = 'export default (_, { slots }) => [slots.default(), slots.footer?.()]'
function controls(app) {
  app.component('ElButton', (props, { slots }) => h('button', props, slots.default?.()))
  app.component('ElInput', props => h('field', props))
}

test('connection properties save labels only and leave the live connection untouched until success', async t => {
  const Properties = await databaseComponent(t, 'ConnectionProperties', {
    '../components/Modal.vue': modal,
    './api': `export const localDatabaseID = 'local'
      export const db = { rename: async (...args) => args }`,
  })
  const session = reactive({
    profile: { id: 'profile', name: 'Old', group: '销售', engine: 'sqlite', agentId: 'local', options: { token: 'private' } },
    connection: { sessionId: 'session', readOnly: true },
  })
  const actions = []
  const { all } = mountClient(t, () => h(Properties, { session, agent: '', onSaved: data => actions.push(data),
    onClose: () => actions.push('closed') }), controls)
  await all().find(el => el.props.class === 'db-btn').props.onClick()
  await nextTick()
  const fields = all().filter(el => el.type === 'field')
  assert.deepEqual(fields.map(el => el.props.modelValue), ['Old', '销售'])
  fields[0].props['onUpdate:modelValue']('  ')
  const submit = () => all().find(el => el.type === 'form').props.onSubmit({ preventDefault() {} })
  await submit()
  assert.deepEqual(actions, [])
  fields[0].props['onUpdate:modelValue']('  New ')
  fields[1].props['onUpdate:modelValue'](' ')
  await submit()
  assert.deepEqual(actions, [['profile', 'New', ''], 'closed'])
  assert.equal(session.profile.name, 'Old')
  assert.equal(session.connection.sessionId, 'session')
})

test('table export uses the original table and one INSERT formatter per page, including on a read-only Agent', async t => {
  const listeners = new Map(), written = [], notices = [], activity = []
  const table = { catalog: 'db', schema: 'public', name: 'test.table', type: 'TABLE' }
  globalThis.tableExportMock = {
    Events: { On(name, fn) { listeners.set(name, fn); return () => listeners.delete(name) } },
    store: { tell: message => notices.push(message) },
    api: {
      async DatabaseExportTable(id, target, method) {
        assert.equal(id, 'session')
        assert.deepEqual(target, table)
        assert.equal(method, 'insert')
        for (const key of ['first', 'second']) await listeners.get('database:insert:session')({ data: key })
        return { rows: 2 }
      },
      async DatabaseReadInsertPage(token) {
        return { columns: [{ name: 'msg', type: 'VARCHAR' }, { name: 'calc', generated: true }],
          rows: [[token === 'first' ? "a'b" : null, 'ignored']] }
      },
      async DatabaseWriteInsertPage(...args) { written.push(args) },
    },
  }
  t.after(() => { delete globalThis.tableExportMock })
  const Dialog = await databaseComponent(t, 'TableExportDialog', {
    '../components/Modal.vue': modal,
    './api': 'export const localDatabaseID = "local"',
    '@wailsio/runtime': 'export const { Events } = globalThis.tableExportMock',
    '../studio': `export const { api } = globalThis.tableExportMock
      export const useStudio = () => globalThis.tableExportMock.store, errorText = e => e.message`,
  })
  const session = { profile: { agentId: 'agent', readOnly: true }, connection: { sessionId: 'session' } }
  const { all } = mountClient(t, () => h(Dialog, {
    session, engine: 'postgresql', table, busy: false, onRunning: state => activity.push(state),
  }), controls)
  assert.equal(all().find(el => el.type === 'input' && el.props.value === 'tool').props.disabled, true)
  await all().find(el => el.type === 'button' && el.props.type === 'primary').props.onClick()
  assert.deepEqual(written, [
    ['first', `INSERT INTO public."test.table" (msg) VALUES ('a''b');\n`, false, ''],
    ['second', 'INSERT INTO public."test.table" (msg) VALUES (NULL);\n', false, ''],
  ])
  assert.equal(listeners.size, 0)
  assert.deepEqual(activity, [true, false])
  assert.match(notices[0], /已导出 2 行.*跳过 1 个/)
})
