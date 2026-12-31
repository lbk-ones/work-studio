import assert from 'node:assert/strict'
import test from 'node:test'
import { getCurrentInstance, h, nextTick, reactive, ref } from 'vue'
import { deleteRowsPlan } from '../src/database/gridEdit.ts'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const table = { type: 'TABLE', catalog: 'sales', schema: '', name: 'books' }
const id = { name: 'id', type: 'INTEGER', primaryKey: true }
const name = { name: 'name', type: 'VARCHAR' }
const columns = [id, name]
const rows = [['1', 'one'], ['2', 'two'], ['3', 'three'], ['4', 'four']]
const edit = { mode: 'delete', engine: 'mysql', table, columns, result: { columns, rows } }

test('multi-row delete aligns composite keys and guards every original value including mixed and constant NULLs', () => {
  const tenant = { name: 'tenant', type: 'VARCHAR', primaryKey: true }
  const extra = { name: 'extra', type: 'VARCHAR' }
  const untrusted = "x' OR 1=1 --"
  const result = {
    columns: [name, id, extra, tenant],
    rows: [[null, '1', null, 'west'], ['skip', '2', null, 'west'], [untrusted, '1', null, 'east']],
  }
  const { request, keys, identities } = deleteRowsPlan({ ...edit, columns: [tenant, id, name, extra], result }, [0, 2])
  assert.deepEqual(keys, ['tenant', 'id'])
  assert.deepEqual(identities, [{ row: 0, values: ['west', '1'] }, { row: 2, values: ['east', '1'] }])
  assert.equal(request.action, 'deleteRows')
  assert.equal(request.sql, 'DELETE FROM `sales`.`books` WHERE CAST(tenant AS BINARY) = CAST(? AS BINARY) AND ' +
    'id = ? AND (CAST(name AS BINARY) = CAST(? AS BINARY) OR (name IS NULL AND ? = 1)) AND extra IS NULL')
  assert.deepEqual(request.paramTypes, ['VARCHAR', 'INTEGER', 'VARCHAR', 'INTEGER'])
  assert.deepEqual(request.batch, [['west', '1', null, '1'], ['east', '1', untrusted, '0']])
})

test('multi-row delete refuses unsafe or incomplete snapshots before sending SQL', () => {
  const unsafe = changes => deleteRowsPlan({ ...edit, ...changes }, [0, 1])
  assert.throws(() => unsafe({ table: { ...table, type: 'VIEW' } }), /基础表/)
  assert.throws(() => unsafe({ engine: 'doris' }), /排序键/)
  assert.throws(() => unsafe({ result: { ...edit.result, readOnly: true } }), /只读/)
  assert.throws(() => unsafe({ result: { ...edit.result, truncated: true } }), /截断/)
  assert.throws(() => unsafe({ columns: [id] }), /表结构不一致/)
  assert.throws(() => unsafe({ result: { columns, rows: [rows[0], rows[0]] } }), /重复主键/)
  assert.throws(() => unsafe({ result: { columns, rows: [rows[0], [null, 'x']] } }), /第 2 行.*主键包含 NULL/)
  assert.throws(() => unsafe({ result: { columns, rows: [rows[0]] } }), /第 2 行.*缺少/)
  assert.throws(() => unsafe({ columns: [{ ...id, primaryKey: false }, name] }), /未找到数据库主键/)
})

async function grid(t, run) {
  globalThis.Document = globalThis.ShadowRoot = class {}
  t.after(() => { delete globalThis.Document; delete globalThis.ShadowRoot })
  const guard = { editing: ref(false), disabled: ref(false), running: ref(false), active: ref(true), visible: ref(true) }
  const props = reactive({
    profile: { engine: 'mysql' }, sessionId: 'session', table, description: { columns }, gridEdits: true,
    busy: false, page: 1, inTransaction: false, canPrevious: false, result: { columns, rows },
  })
  const calls = [], events = []
  globalThis.window = new EventTarget()
  globalThis.ResizeObserver = class { observe() {} disconnect() {} }
  globalThis.gridTest = {
    copy: text => events.push(text),
    async run(...args) {
      calls.push(args)
      return run?.(...args) ?? { inTransaction: false, affected: 2 }
    },
  }
  const Grid = await databaseComponent(t, 'DataGrid', {
    '../studio': 'export const copyText=globalThis.gridTest.copy, errorText=e=>e.message, useStudio=()=>({tell(message){globalThis.gridTest.notice = message}})',
    './api': 'export class DatabaseError extends Error {}; export const db=globalThis.gridTest',
    './workspace': 'export {completeColumns} from "/src/database/descriptionCache.ts"',
    '../components/Modal.vue': 'export default (_, {slots}) => [slots.default?.(), slots.footer?.()]',
    './TransferDialog.vue': 'export default () => null',
    './SortChoice.vue': 'export default () => null',
    './PageSizeSelect.vue': 'export default () => null',
  })
  const ui = mountClient(t, () => {
    const components = getCurrentInstance().appContext.components
    components['el-button'] ??= (_, { slots, attrs }) => h('button', attrs, slots.default?.())
    components['el-input'] ??= () => null
    components['el-checkbox'] ??= () => null
    return h(Grid, { ...props, busy: props.busy || guard.editing.value, onRunning: active => events.push(active), onRefresh: () => events.push('refresh') })
  }, app => app.provide('databaseGridDraft', guard).provide('databaseActive', guard.active).provide('databaseVisible', guard.visible))
  t.after(() => { delete globalThis.gridTest; delete globalThis.window; delete globalThis.ResizeObserver })
  const viewport = ui.find('viewport')
  Object.assign(viewport, { clientHeight: 400, scrollTop: 0 })
  viewport.props.onScroll()
  await nextTick()
  const button = label => ui.all().find(el => el.props['aria-label'] === label)
  const clickRow = (number, modifiers = {}) => button('选择第 ' + number + ' 行').props.onClick(modifiers)
  const key = (key, modifiers = {}) => viewport.props.onKeydown({ key, preventDefault() {}, stopPropagation() {}, ...modifiers })
  const selected = () => ui.role('gridcell').filter(cell => cell.props['aria-selected']).map(cell => cell.text)
  const confirm = () => ui.all().find(el => el.type === 'button' && el.props.type === 'danger')
  async function opened(find = confirm) {
    // The editors are loaded on demand so reading a table requires no dialog code.
    await nextTick()
    for (let i = 0; !find() && i < 500; i++) await new Promise(resolve => setTimeout(resolve, 5))
    assert.ok(find(), 'the editor should finish loading')
  }
  const paste = text => viewport.props.onPaste({
    clipboardData: { getData: () => text }, preventDefault() {}, stopPropagation() {},
  })
  return { ...ui, button, clickRow, key, selected, confirm, opened, props, events, calls, paste, guard }
}

test('Shift range follows its anchor in both directions and Ctrl / Cmd toggles disjoint rows for copy and delete', async t => {
  const ui = await grid(t)
  ui.clickRow(3)
  ui.clickRow(1, { shiftKey: true })
  await nextTick()
  assert.deepEqual(ui.selected(), rows.slice(0, 3).flat())
  ui.key('ArrowDown', { shiftKey: true })
  await nextTick()
  assert.deepEqual(ui.selected(), rows.slice(1, 3).flat())
  ui.clickRow(1, { metaKey: true })
  ui.clickRow(2, { ctrlKey: true })
  await nextTick()
  assert.deepEqual(ui.selected(), [...rows[0], ...rows[2]])
  ui.key('c', { ctrlKey: true })
  assert.deepEqual(ui.events, ['1\tone\r\n3\tthree'])
  ui.button('删除选中的 2 行').props.onClick()
  await ui.opened()
  assert.equal(ui.calls.length, 0)
  assert.deepEqual(ui.all(ui.find('delete-preview')).filter(el => el.type === 'td').map(el => el.text), ['1', '3'])
  await ui.confirm().props.onClick()
  await nextTick()
  assert.equal(ui.calls.length, 1)
  assert.equal(ui.calls[0][0], 'session')
  assert.equal(ui.calls[0][1].action, 'deleteRows')
  assert.deepEqual(ui.calls[0][1].batch, [rows[0], rows[2]])
  assert.deepEqual(ui.events.slice(1), [true, false, 'refresh'])
  assert.equal(ui.find('delete-preview'), undefined)
})

test('cell ranges still copy rectangles, Ctrl-click extends them to disjoint rows, and single-row delete is unchanged', async t => {
  const ui = await grid(t, () => ({ affected: 1, inTransaction: false }))
  const select = (index, modifiers = {}) => ui.role('gridcell')[index].props.onPointerdown({
    button: 0, preventDefault() {}, ...modifiers,
  })
  select(1)
  select(3, { shiftKey: true })
  ui.key('c', { ctrlKey: true })
  assert.equal(ui.events[0], 'one\r\ntwo')
  select(6, { ctrlKey: true })
  await nextTick()
  assert.deepEqual(ui.selected(), [...rows[0], ...rows[1], ...rows[3]])
  ui.clickRow(2)
  ui.key('Delete')
  await ui.opened()
  await ui.confirm().props.onClick()
  assert.equal(ui.calls.length, 1)
  assert.equal(ui.calls[0][1].action, 'query')
  assert.deepEqual(ui.calls[0][1].params, rows[1])
})

test('Delete ignores column-only and read-only selections, and a refreshed result invalidates an open confirmation', async t => {
  const ui = await grid(t)
  ui.role('columnheader')[0].props.onClick()
  ui.key('Delete')
  await nextTick()
  assert.equal(ui.confirm(), undefined)
  ui.props.profile.readOnly = true
  await nextTick()
  ui.clickRow(1)
  ui.clickRow(3, { shiftKey: true })
  ui.key('Delete')
  await nextTick()
  assert.equal(ui.confirm(), undefined)
  ui.props.profile.readOnly = false
  await nextTick()
  ui.key('Delete')
  await ui.opened()
  assert.ok(ui.confirm())
  ui.props.result = { columns, rows: [...rows].reverse() }
  await nextTick()
  await ui.confirm().props.onClick()
  await nextTick()
  assert.equal(ui.calls.length, 0)
  assert.equal(ui.confirm().props.disabled, true)
})

test('a page replaced while the delete dialog loads cannot retarget its request', async t => {
  const ui = await grid(t)
  ui.clickRow(1)
  ui.clickRow(2, { shiftKey: true })
  ui.key('Delete')
  ui.props.result = { columns, rows: [...rows].reverse() }
  await ui.opened()
  assert.deepEqual(ui.all(ui.find('delete-preview')).filter(el => el.type === 'td').map(el => el.text), ['1', '2'])
  assert.equal(ui.confirm().props.disabled, true)
  await ui.confirm().props.onClick()
  assert.equal(ui.calls.length, 0)
})

test('legacy Agents retain single-row editing and multi-row deletion without enabling editRows', async t => {
  const ui = await grid(t)
  ui.props.profile.agentId = 'legacy'
  ui.props.gridEdits = false
  await nextTick()
  const button = ui.button('批量编辑')
  assert.equal(button.props.disabled, true)
  assert.equal(button.props.title, '当前 Agent 不支持批量编辑，请先升级 Agent')
  button.props.onClick()
  ui.paste('edited')
  assert.equal(globalThis.gridTest.notice, button.props.title)
  ui.role('gridcell')[1].props.onDblclick()
  await nextTick()
  assert.equal(ui.guard.editing.value, false)
  assert.equal(ui.button('编辑单元格'), undefined)
  assert.equal(ui.button('编辑行').props.disabled, false)
  ui.clickRow(1)
  ui.clickRow(2, { shiftKey: true })
  ui.key('Delete')
  await ui.opened()
  await ui.confirm().props.onClick()
  assert.deepEqual(ui.calls.map(([, request]) => request.action), ['deleteRows'])
})

test('editing a value after production approval requires confirming again, including on an older Agent', async t => {
  const ui = await grid(t, () => ({ affected: 1, inTransaction: false }))
  Object.assign(ui.props.profile, { production: true, agentId: 'legacy' })
  ui.props.gridEdits = false
  await nextTick()
  ui.key('F2')
  await ui.opened()
  const approve = () => ui.button('输入生产表名确认').props['onUpdate:modelValue']('books')
  const edit = value => ui.button('name').props.onInput({ target: { value } })
  edit('new')
  approve()
  await nextTick()
  assert.equal(ui.confirm().props.disabled, false)
  edit('other')
  await nextTick()
  assert.equal(ui.confirm().props.disabled, true)
  await ui.confirm().props.onClick()
  assert.equal(ui.calls.length, 0)
  approve()
  await nextTick()
  await ui.confirm().props.onClick()
  assert.equal(ui.calls.length, 1)
  assert.match(ui.calls[0][1].sql, /^UPDATE /)
})

test('single-row writes require production table confirmation as well', async t => {
  const ui = await grid(t, () => ({ affected: 1, inTransaction: false }))
  ui.props.profile.production = true
  await nextTick()
  ui.clickRow(2)
  ui.key('Delete')
  await ui.opened()
  assert.equal(ui.confirm().props.disabled, true)
  await ui.confirm().props.onClick()
  assert.equal(ui.calls.length, 0)
  const input = ui.button('输入生产表名确认')
  input.value = 'books'
  input.props['onUpdate:modelValue'](input.value)
  await nextTick()
  assert.equal(ui.confirm().props.disabled, false)
  await ui.confirm().props.onClick()
  assert.deepEqual(ui.calls[0][1].params, rows[1])
})

test('failed transport after confirmation prevents retry with an unknown commit state', async t => {
  const ui = await grid(t, () => { throw new Error('connection lost') })
  ui.clickRow(1)
  ui.clickRow(2, { shiftKey: true })
  ui.key('Delete')
  await ui.opened()
  await ui.confirm().props.onClick()
  await nextTick()
  assert.equal(ui.confirm().props.disabled, true)
  assert.ok(ui.role('alert').length)
  await ui.confirm().props.onClick()
  assert.equal(ui.calls.length, 1)
  assert.deepEqual(ui.events, [true, false])
})

test('inline editing, undo, redo and multiline paste update only the draft until explicit review', async t => {
  const ui = await grid(t)
  ui.role('gridcell')[1].props.onDblclick()
  await nextTick()
  const input = ui.button('编辑单元格')
  assert.equal(ui.guard.editing.value,true)
  assert.equal(input.props.value,'one')
  input.props.onInput({target:{value:'draft'}})
  input.props.onKeydown({key:'Enter', stopPropagation(){}, preventDefault(){}})
  await nextTick()
  assert.equal(ui.role('gridcell')[1].text,'draft')
  assert.match(ui.role('gridcell')[1].props.class, /\bedited\b/)
  assert.equal(ui.props.result.rows[0][1],'one')
  assert.equal(ui.button('下一页'),undefined)
  ui.key('z',{ctrlKey:true})
  await nextTick()
  assert.equal(ui.role('gridcell')[1].text,'one')
  ui.key('y',{ctrlKey:true})
  await nextTick()
  assert.equal(ui.role('gridcell')[1].text,'draft')
  ui.paste('a\r\nb\r\n')
  await nextTick()
  assert.equal(ui.role('gridcell')[3].text,'b')
  ui.button('核对网格变更').props.onClick()
  await ui.opened(() => ui.button('确认网格变更'))
  assert.equal(ui.calls.length,0)
  assert.equal(ui.button('确认网格变更').props.disabled,false)
  await ui.button('确认网格变更').props.onClick()
  await nextTick()
  assert.equal(ui.calls.length,1)
  const request = ui.calls[0][1]
  assert.equal(request.action,'editRows')
  assert.deepEqual(request.edits[0].rows,[['a','1','one'],['b','2','two']])
  assert.equal(ui.guard.editing.value,false)
  assert.deepEqual(ui.events,[true,false,'refresh'])
})

test('staged additions and deletes can be abandoned without dispatch, including after session expiry', async t => {
  const ui = await grid(t)
  ui.button('批量编辑').props.onClick()
  await nextTick()
  ui.button('暂存新行').props.onClick()
  await nextTick()
  const input = ui.button('编辑单元格')
  input.props.onInput({target:{value:'99'}})
  input.props.onKeydown({key:'Enter',stopPropagation(){},preventDefault(){}})
  ui.clickRow(3)
  ui.key('Delete')
  await nextTick()
  assert.match(ui.role('gridcell')[4].props.class, /removed/)
  assert.match(ui.role('gridcell')[8].props.class, /inserted/)
  ui.guard.active.value = false
  ui.guard.disabled.value = true
  ui.guard.running.value = true
  await nextTick()
  assert.equal(ui.button('核对网格变更').props.disabled,true)
  assert.equal(ui.button('退出批量编辑').props.disabled,true)
  ui.button('退出批量编辑').props.onClick()
  await nextTick()
  assert.equal(ui.button('确认放弃网格变更'),undefined)
  ui.guard.running.value = false
  await nextTick()
  ui.button('退出批量编辑').props.onClick()
  await nextTick()
  assert.ok(ui.button('确认放弃网格变更'))
  ui.guard.visible.value = false
  await nextTick()
  assert.equal(ui.button('确认放弃网格变更'),undefined)
  ui.guard.visible.value = true
  await nextTick()
  ui.button('确认放弃网格变更').props.onClick()
  await nextTick()
  assert.equal(ui.role('gridcell').length,8)
  assert.equal(ui.guard.editing.value,false)
  assert.equal(ui.calls.length,0)
})

test('stale session or transaction invalidates a reviewed draft and production requires its exact table name', async t => {
  const ui = await grid(t)
  ui.props.profile.production = true
  await nextTick()
  ui.key('ArrowRight')
  ui.paste('edited')
  await nextTick()
  ui.button('核对网格变更').props.onClick()
  await ui.opened(() => ui.button('确认网格变更'))
  const confirm = ui.button('确认网格变更')
  assert.equal(confirm.props.disabled,true)
  await confirm.props.onClick()
  const input = ui.button('输入生产表名确认')
  input.value = 'other'
  input.props['onUpdate:modelValue'](input.value)
  await nextTick()
  assert.equal(confirm.props.disabled,true)
  input.value = 'books'
  input.props['onUpdate:modelValue'](input.value)
  await nextTick()
  assert.equal(confirm.props.disabled,false)
  ui.props.inTransaction=true
  await nextTick()
  assert.equal(confirm.props.disabled,true)
  await confirm.props.onClick()
  assert.equal(ui.calls.length,0)
})

test('ambiguous grid write outcome blocks replay after reopening the review', async t => {
  const ui = await grid(t, () => { throw new Error('connection lost') })
  ui.key('ArrowRight')
  ui.paste('edited')
  await nextTick()
  ui.button('核对网格变更').props.onClick()
  await ui.opened(() => ui.button('确认网格变更'))
  await ui.button('确认网格变更').props.onClick()
  await nextTick()
  assert.equal(ui.calls.length,1)
  assert.equal(ui.button('确认网格变更').props.disabled,true)
  assert.equal(ui.button('核对网格变更').props.disabled,true)
  assert.ok(ui.role('alert').length)
  await ui.button('确认网格变更').props.onClick()
  assert.equal(ui.calls.length,1)
})
