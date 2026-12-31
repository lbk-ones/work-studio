import assert from 'node:assert/strict'
import test from 'node:test'
import { setImmediate as settle } from 'node:timers/promises'
import { h, reactive } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const table = { type: 'TABLE', catalog: 'sales', schema: '', name: 'items' }
const columns = [{ name: 'id', type: 'BIGINT', primaryKey: true }, { name: 'title', type: 'VARCHAR', nullable: true }]
const rows = [['9007199254740993', '=D2']]
const preview = (sheet, header, token) => ({
  token, name: 'items.xlsx', sheets: ['cover', 'data'], options: { format: 'xlsx', sheet, header },
  ...sheet === 'cover' ? { sheetError: '空封面', rows: null, columns: null } : {
    columns: header ? ['id', 'title'] : ['列 1', '列 2'], rows,
  },
})

async function dialog(t, mode = 'import') {
  const calls = [], forget = []
  const props = reactive({
    mode, profile: { id: 'test', engine: 'mysql', production: true, name: 'warehouse' },
    sessionId: 'session1', result: { rows, columns }, sourceSql: 'SELECT * FROM items WHERE id = 1',
    table, columns, selection: { columns: ['title'], rows: [['=D2']] }, inTransaction: false,
  })
  const api = globalThis.dbTransferTest = {
    async DatabasePreview(options) { assert.equal(options.format, 'xlsx'); return preview('cover', true, 'first') },
    async DatabasePreviewSheet(token, sheet, header) {
      calls.push([token, sheet, header]); return preview(sheet, header, 'sheet-' + header)
    },
    async DatabaseForgetFile(token) { forget.push(token) },
    async DatabaseImport(req) { calls.push(req); return { rows: 1 } },
    async DatabaseExport(req) { calls.push(req); return { rows: 1 } },
  }
  t.after(() => { delete globalThis.dbTransferTest })
  const Dialog = await databaseComponent(t, 'TransferDialog', {
    '../studio': 'export const api=globalThis.dbTransferTest, errorText=e=>e.message, useStudio=()=>({tell(){}}), formatBytes=String',
    '../components/Modal.vue': 'export default (_, {slots}) => [slots.default(), slots.footer()]',
    './api': 'export const db = {}',
    '@wailsio/runtime': 'export const Events={On:()=>()=>{}}',
  })
  const ui = mountClient(t, () => h(Dialog, props), app => {
    for (const name of ['input', 'select', 'option', 'button', 'checkbox', 'radio', 'radio-button', 'radio-group']) {
      app.component('el-' + name, (_, { slots, attrs }) => h('mock-' + name, attrs, slots.default?.()))
    }
  })
  const text = el => ui.all(el).map(node => node.text).join('').trim()
  const find = (name, label) => ui.all().find(el => el.type === 'mock-' + name && (text(el) === label || el.props['aria-label'] === label))
  const set = async (name, label, value) => { find(name, label).props['onUpdate:modelValue'](value); await settle() }
  const click = async label => { find('button', label).props.onClick(); await settle() }
  await set('radio-group', '文件格式', 'xlsx')
  return { ...ui, api, props, set, calls, forget, find, click, text }
}

test('XLSX sheet selection replaces the file grant and resets production approval on changes', async t => {
  const ui = await dialog(t)
  const start = () => ui.find('button', '开始导入').props
  const approve = value => ui.set('input', '生产环境导入确认表名', value)
  await ui.click('选择文件')
  assert.match(ui.text(), /空封面/)
  assert.equal(start().disabled, true)
  ui.find('select', '导入工作表').props.onChange('data')
  await settle()
  assert.deepEqual(ui.calls, [['first', 'data', true]])
  assert.deepEqual(ui.forget, ['first'])
  assert.match(ui.text(), /warehouse/)
  await approve('another')
  await ui.click('开始导入')
  assert.equal(ui.calls.length, 1)
  await approve('items')
  assert.equal(start().disabled, false)
  ui.find('checkbox', '首行为列名').props.onChange(false)
  await settle()
  assert.deepEqual(ui.calls.at(-1), ['sheet-true', 'data', false])
  assert.equal(start().disabled, true)
  assert.deepEqual(ui.forget, ['first', 'sheet-true'])
  await approve('items')
  await ui.click('开始导入')
  assert.equal(ui.calls.at(-1).token, 'sheet-false')
  assert.equal(ui.calls.at(-1).mode, 'atomic')
  assert.deepEqual(ui.calls.at(-1).mapping, ['id', 'title'])
  assert.equal(ui.forget.at(-1), 'sheet-false')
})

test('XLSX import still honors read-only, ignores cancelled previews, and releases stale tokens', async t => {
  const ui = await dialog(t)
  let resolve
  const pending = new Promise(r => { resolve = r })
  let cancelled = false
  pending.cancel = () => { cancelled = true }
  ui.api.DatabasePreview = () => pending
  await ui.click('选择文件')
  await ui.click('停止预览')
  assert.ok(cancelled)
  resolve(preview('data', true, 'cancelled'))
  await settle()
  assert.deepEqual(ui.forget, ['cancelled'])
  ui.props.profile.readOnly = true
  ui.api.DatabasePreview = async () => preview('data', true, 'read-only')
  await ui.click('选择文件')
  await ui.set('input', '生产环境导入确认表名', 'items')
  await ui.click('开始导入')
  assert.equal(ui.calls.length, 0)
  await ui.set('radio-group', '文件格式', 'csv')
  assert.deepEqual(ui.forget, ['cancelled', 'read-only'])
})

test('XLSX exports a selection without replay and requires explicit approval for the full query', async t => {
  const ui = await dialog(t, 'export')
  await ui.set('radio-group', '导出范围', 'selection')
  await ui.click('选择保存位置')
  const req = ui.calls.at(-1)
  assert.equal(req.options.format, 'xlsx')
  assert.equal(req.sql, '')
  assert.deepEqual(req.rows, [['=D2']])
  await ui.set('radio-group', '导出范围', 'query')
  await ui.click('选择保存位置')
  assert.equal(ui.calls.length, 1)
  await ui.set('checkbox', '确认重新执行上方 SELECT 并导出', true)
  await ui.click('选择保存位置')
  assert.equal(ui.calls.at(-1).sql, ui.props.sourceSql)
  assert.deepEqual(ui.calls.at(-1).rows, [])
  ui.props.result.truncated = true
  await ui.set('radio-group', '导出范围', 'page')
  await ui.click('选择保存位置')
  assert.equal(ui.calls.length, 2)
})

test('a changed connection or scope invalidates whole-query approval but keeps cached rows exportable', async t => {
  const ui = await dialog(t, 'export')
  await ui.set('radio-group', '导出范围', 'query')
  await ui.set('checkbox', '确认重新执行上方 SELECT 并导出', true)
  ui.props.replayBlocked = true
  await settle()
  assert.doesNotMatch(ui.text(), /全部查询结果|整张表/)
  assert.match(ui.text(), /仅可导出缓存数据/)
  await ui.click('选择保存位置')
  assert.equal(ui.calls.length, 0)
  ui.props.replayBlocked = false
  await settle()
  await ui.click('选择保存位置')
  assert.equal(ui.calls.length, 0, 'returning to the original scope still needs a new confirmation')
  ui.props.result.sessionId = 'old'
  await ui.set('radio-group', '导出范围', 'table')
  await ui.click('选择保存位置')
  assert.equal(ui.calls.length, 0)
  await ui.set('radio-group', '导出范围', 'page')
  await ui.click('选择保存位置')
  assert.deepEqual(ui.calls[0].rows, rows)
  assert.equal(ui.calls[0].sql, '')
})
