import assert from 'node:assert/strict'
import test from 'node:test'
import { setImmediate as settle } from 'node:timers/promises'
import { h, reactive } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { keyPage, keyRequest, redisTTL, validateKeyChange } from '../src/database/redisKey.ts'

const frame = (value, next = '', field = 'city') => ({
  columns: ['type', 'ttl', 'total', 'next', 'field', 'value', 'score'].map(name => ({ name })),
  rows: [['hash', '-1', '2', next, field, value, '']],
})

test('key pages keep empty strings, opaque cursors, field names and the selected database', () => {
  const read = { op: 'read', key: ' a:"b"\n', cursor: '127:18' }
  const request = keyRequest('4', read)
  assert.equal(request.action, 'nativeRead')
  assert.equal(request.catalog, '4')
  assert.deepEqual(JSON.parse(request.sql), read)
  assert.throws(() => keyRequest('1 foo', read))
  assert.deepEqual(keyPage(frame('', '31:7', '')).rows, [{ field: '', value: '', score: '' }])
  assert.deepEqual(keyPage(frame(null)).rows, [])
  assert.equal(keyPage(frame('v', '31:7')).next, '31:7')
  assert.throws(() => keyPage({ ...frame('v'), truncated: true }), /不完整/)
  assert.throws(() => keyPage({ columns: [], rows: [] }), /Agent/)
  assert.equal(redisTTL(-1), '永久')
  assert.equal(redisTTL(86463), '1 天 1 分 3 秒')
})

test('key edits reject unsafe TTLs, invalid members and identical rename targets', () => {
  const base = { op: 'create', type: 'string', key: 'a', value: '', ttl: -1 }
  for (const ttl of [0, -2, NaN, 0.5, 2147483648]) assert.match(validateKeyChange({ ...base, ttl }), /有效期/)
  for (const ttl of [1, 2147483647, -1]) assert.equal(validateKeyChange({ ...base, ttl }), '')
  assert.match(validateKeyChange({ ...base, op: 'rename', newKey: 'a' }), /相同/)
  assert.match(validateKeyChange({ ...base, type: 'zset', score: 'NaN' }), /分值/)
  for (const value of ['bad', '[]', '{}', '{"x":[]}']) assert.match(validateKeyChange({ ...base, type: 'stream', value }), /JSON/)
  assert.equal(validateKeyChange({ ...base, type: 'stream', value: '{"x":"Hi","y":5}' }), '')
})

async function detail(t, request, write) {
  const Detail = await databaseComponent(t, 'RedisKeyDetail', {
    '../studio': 'export const useStudio = () => ({tell() {}}), formatBytes = String, copyText = String, errorText = e => e.message',
  })
  const state = reactive({ target: { catalog: '3', key: 'profile' }, active: true, readOnly: false })
  const restored = [], changed = []
  const ui = mountClient(t, () => h(Detail, { ...state, request, write, catalog: '0', busy: false,
    onRestore: target => restored.push(target), onChanged: (...args) => changed.push(args) }), app => {
    for (const name of ['form', 'form-item', 'input', 'input-number', 'option', 'select', 'tag', 'button', 'table'])
      app.component('el-' + name, (props, { slots }) => h(name, props, slots.default?.()))
    app.component('el-table-column', () => null)
  })
  const text = el => ui.all(el).map(node => node.text).join('').trim()
  const find = label => ui.all().find(el => el.props['aria-label'] === label || (el.type === 'button' && text(el) === label))
  const click = async label => {
    const el = find(label)
    assert.ok(el && !el.props.disabled, label)
    el.props.onClick()
    await settle()
  }
  const save = async () => {
    ui.all().find(el => el.type === 'form').props.onSubmit({ preventDefault() {} })
    await settle()
  }
  await settle()
  return { state, click, find, save, text, restored, changed }
}

test('paging, editing, draft protection, write errors and read-only state remain scoped to one key', async t => {
  const sent = []
  const view = await detail(t, async req => {
    assert.equal(req.catalog, '3')
    return JSON.parse(req.sql).cursor ? frame('Shanghai', '', 'region') : frame('Beijing', '42:3')
  }, async (db, change) => {
    sent.push([db, change])
    if (sent.length === 1) throw Error('值已变化')
  })
  const { state, click, find, save, text } = view
  await click('下一页')
  assert.equal(text(find('当前值')), 'Shanghai')
  await click('修改值')
  find('键值').props['onUpdate:modelValue']('Hangzhou')
  state.active = false
  await settle()
  state.active = true
  state.target = { catalog: '4', key: 'profile' }
  await settle()
  assert.equal(find('键值').props.modelValue, 'Hangzhou')
  await click('继续编辑')
  assert.deepEqual(view.restored, [{ catalog: '3', key: 'profile' }])
  await save()
  assert.match(text(), /值已变化/)
  assert.equal(find('键值').props.modelValue, 'Hangzhou')
  assert.deepEqual(sent[0], ['3', { op: 'update', key: 'profile', type: 'hash', field: 'region', previous: 'Shanghai', value: 'Hangzhou' }])
  await click('取消')
  await click('修改有效期')
  find('有效期单位').props['onUpdate:modelValue'](0)
  await save()
  assert.deepEqual(sent[1], ['3', { op: 'expire', key: 'profile', type: 'hash', ttl: -1 }])
  await click('重命名')
  find('新键名').props['onUpdate:modelValue']('profile:2')
  await save()
  assert.deepEqual(view.changed, [['3', 'profile:2']])
  state.readOnly = true
  await settle()
  for (const name of ['新建键', '修改值', '重命名', '修改有效期', '添加成员', '移除成员']) assert.ok(!find(name), name)
})

test('a late key response cannot replace the newer key or become its edit target', async t => {
  const old = Promise.withResolvers()
  const view = await detail(t, async req => req.catalog === '3' ? old.promise : frame('latest'), () => assert.fail())
  view.state.target = { catalog: '5', key: 'other' }
  await settle()
  old.resolve(frame('outdated'))
  await settle()
  assert.equal(view.text(view.find('当前值')), 'latest')
  await view.click('修改值')
  assert.equal(view.find('键值').props.modelValue, 'latest')
  view.state.target = { catalog: '5' }
  await settle()
  await view.click('放弃并切换')
  assert.equal(view.find('键名').props.modelValue, '')
})
