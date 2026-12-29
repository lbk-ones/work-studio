import test from 'node:test'
import assert from 'node:assert/strict'
import { h, nextTick, reactive } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const modal = 'export default (_, { slots }) => [slots.default(), slots.footer?.()]'
function controls(app) {
  app.component('ElButton', (props, { slots }) => h('button', props, slots.default?.()))
  app.component('ElInput', props => h('field', props))
  app.component('ElRadioGroup', (props, { slots }) => h('radiogroup', props, slots.default?.()))
  app.component('ElRadio', (props, { slots }) => h('radio', props, slots.default?.()))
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
  const { all, focused } = mountClient(t, () => h(Properties, { session, agent: '', onSaved: data => actions.push(data),
    onClose: () => actions.push('closed') }), controls)
  const edit = all().find(el => el.type === 'button' && all(el).some(child => child.text === '编辑名称和分组'))
  assert.equal(edit.props.type, 'primary')
  await edit.props.onClick()
  await nextTick()
  const fields = all().filter(el => el.type === 'field')
  assert.equal(fields[0].props['aria-label'], '连接名称')
  assert.equal(focused(), fields[0])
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

async function mountExport(t, target, api, agentId = 'agent') {
  const listeners = new Map(), notices = [], activity = []
  globalThis.tableExportMock = {
    Events: { On(name, fn) { listeners.set(name, fn); return () => listeners.delete(name) } },
    store: { tell: message => notices.push(message) },
    api,
  }
  t.after(() => { delete globalThis.tableExportMock })
  const Dialog = await databaseComponent(t, 'TableExportDialog', {
    '../components/Modal.vue': modal,
    './api': 'export const localDatabaseID = "local"',
    '@wailsio/runtime': 'export const { Events } = globalThis.tableExportMock',
    '../studio': `export const { api } = globalThis.tableExportMock
      export const useStudio = () => globalThis.tableExportMock.store, errorText = e => e.message`,
  })
  const session = { profile: { agentId, readOnly: true }, connection: { sessionId: 'session' } }
  const { all, role } = mountClient(t, () => h(Dialog, {
    session, engine: 'postgresql', target, busy: false, onRunning: state => activity.push(state),
  }), controls)
  const content = el => all(el).map(node => node.text).join('').trim()
  const button = type => all().find(el => el.type === 'button' && el.props.type === type)
  return { all, role, content, button, listeners, notices, activity }
}

test('table export uses the original table and one INSERT formatter per page, including on a read-only Agent', async t => {
  const written = []
  const table = { catalog: 'db', schema: 'public', name: 'test.table', type: 'TABLE' }
  const { all, button, listeners, notices, activity } = await mountExport(t, table, {
    async DatabaseExportTable(id, target, method) {
      assert.equal(id, 'session')
      assert.deepEqual(target, table)
      assert.equal(method, 'insert')
      for (const key of ['first', 'second']) await listeners.get('database:insert:session')({ data: key })
      return { rows: 2 }
    },
    async DatabaseReadInsertPage(token) {
      return { table, columns: [{ name: 'msg', type: 'VARCHAR' }, { name: 'calc', generated: true }],
        rows: [[token === 'first' ? "a'b" : null, 'ignored']] }
    },
    async DatabaseWriteInsertPage(...args) { written.push(args) },
  })
  assert.equal(all().find(el => el.type === 'radio' && el.props.value === 'tool').props.disabled, true)
  await button('primary').props.onClick()
  assert.deepEqual(written, [
    ['first', `INSERT INTO public."test.table" (msg) VALUES ('a''b');\n`, false, ''],
    ['second', 'INSERT INTO public."test.table" (msg) VALUES (NULL);\n', false, ''],
  ])
  assert.equal(listeners.size, 0)
  assert.deepEqual(activity, [true, false])
  assert.match(notices[0], /已导出 2 行.*跳过 1 个/)
})

test('a folder export opens one file and formats each page for its own table, without multiplying skipped columns', async t => {
  const scope = { catalog: 'db', schema: 'sales.2026' }
  const calls = [], written = []
  const { all, content, button, listeners, notices, activity } = await mountExport(t, scope, {
    async DatabaseExportTables(...args) {
      calls.push(args)
      for (const key of ['first', 'second', 'third']) await listeners.get('database:insert:session')({ data: key })
      return { rows: 3, tables: 2 }
    },
    async DatabaseReadInsertPage(token) {
      const table = { ...scope, type: 'TABLE', name: token === 'third' ? 'other' : 'test.table' }
      const columns = [{ name: 'msg', type: 'TEXT' }]
      if (token !== 'third') columns.push({ name: 'calc', generated: true })
      return { table, columns, rows: [[token]] }
    },
    async DatabaseWriteInsertPage(token, sql) { written.push(sql) },
  })
  assert.equal(content(all().find(el => el.type === 'strong')), 'db / "sales.2026"')
  assert.match(content(), /一个 SQL 文件，不含视图/)
  await button('primary').props.onClick()
  assert.deepEqual(calls, [['session', 'db', 'sales.2026', 'insert']])
  assert.deepEqual(written, [
    `INSERT INTO "sales.2026"."test.table" (msg) VALUES ('first');\n`,
    `INSERT INTO "sales.2026"."test.table" (msg) VALUES ('second');\n`,
    `INSERT INTO "sales.2026".other (msg) VALUES ('third');\n`,
  ])
  assert.equal(listeners.size, 0)
  assert.deepEqual(activity, [true, false])
  assert.match(notices[0], /2 张表.*3 行.*跳过自动生成列/)
})

test('official folder export reports only its own progress, supports stop and releases busy state for retry', async t => {
  const pending = Promise.withResolvers(), calls = []
  const { all, role, content, button, listeners, notices, activity } = await mountExport(t, { catalog: 'db', schema: 'ops' }, {
    async DatabaseExportTables(...args) {
      calls.push(args)
      if (calls.length === 1) return pending.promise
      if (calls.length === 2) throw Error('pg_dump failed')
      return { tables: 2 }
    },
    async DatabaseStopTransfer(id) {
      assert.equal(id, 'session')
      pending.reject(Error('cancelled'))
    },
  }, 'local')
  const tool = all().find(el => el.type === 'radio' && el.props.value === 'tool')
  assert.equal(tool.props.disabled, false)
  all().find(el => el.type === 'radiogroup').props['onUpdate:modelValue']('tool')
  await nextTick()
  const run = button('primary').props.onClick()
  const progress = listeners.get('database:file')
  progress({ data: { sessionId: 'session', table: 'books', tables: 1, totalTables: 2 } })
  progress({ data: { sessionId: 'other', table: 'ignored' } })
  await nextTick()
  assert.deepEqual(calls, [['session', 'db', 'ops', 'tool']])
  assert.match(content(role('status')[0]), /books.*1 \/ 2 张表/)
  assert.equal(button('primary').props.disabled, true)
  await button('danger').props.onClick()
  await run
  assert.match(content(role('alert')[0]), /已停止导出/)
  assert.deepEqual(activity, [true, false])
  assert.equal(listeners.size, 0)
  await button('primary').props.onClick()
  assert.match(content(role('alert')[0]), /pg_dump failed/)
  await button('primary').props.onClick()
  assert.match(notices[0], /pg_dump.*2 张表/)
  assert.equal(listeners.size, 0)
})
