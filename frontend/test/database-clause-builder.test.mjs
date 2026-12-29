import assert from 'node:assert/strict'
import test from 'node:test'
import { CompletionContext } from '@codemirror/autocomplete'
import { EditorState } from '@codemirror/state'
import { h, nextTick } from 'vue'
import { clauseCompletion } from '../src/database/clauseCompletion.ts'
import { parserFor } from '../src/database/sqlCompletion.ts'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const columns = [
  { name: 'id', type: 'INT', jdbcType: 4 },
  { name: 'order', type: 'VARCHAR', jdbcType: 12, comment: '订单编号' },
  { name: 'user name', type: 'CHAR', jdbcType: 1 },
]

test('clause completion quotes identifiers, replaces the word at the caret and skips SQL strings', async () => {
  async function complete(doc, order = false, pos = doc.length, explicit = false) {
    const state = EditorState.create({ doc, extensions: parserFor('mysql').extension })
    return clauseCompletion('mysql', order, () => columns)(new CompletionContext(state, pos, explicit))
  }
  const result = await complete('id > 1 AND ord')
  assert.equal(result.from, 11)
  assert.equal(result.options[1].apply, '\x60order\x60')
  assert.match(result.options[1].detail, /订单编号/)
  assert.equal((await complete('id ASC, other', true, 9)).to, 13)
  assert.equal((await complete('id d', true)).options[1].label, 'DESC')
  assert.deepEqual((await complete('id IS N')).options.map(o => o.label), ['NULL', 'NOT NULL'])
  assert.equal(await complete('id IS NOT NULL'), null)
  assert.equal(await complete("name = 'abc"), null)
  assert.equal(await complete('id = 3 -- test'), null)
  assert.equal((await complete('', false, 0, true)).options.length, 3)
})

async function mount(t, clause, order = false, disabled = false) {
  const Builder = await databaseComponent(t, 'ClauseBuilder')
  const filled = []
  let cancelled = false
  const view = mountClient(t, () => h(Builder, { columns, engine: 'mysql', clause, order, disabled,
    onFill: (value, run) => filled.push([value, run]), onCancel: () => { cancelled = true },
  }), app => {
    app.component('el-select', (p, { slots }) => h('field', p, slots.default()))
    app.component('el-option', () => null)
  })
  const field = name => view.all().find(el => el.props['aria-label'] === name)
  const set = async (name, value) => {
    const el = field(name)
    el.value = value
    el.props['onUpdate:modelValue'](value)
    await nextTick()
  }
  const click = async cls => { view.find(cls).props.onClick(); await nextTick() }
  return { ...view, set, click, field, filled, cancelled: () => cancelled }
}

test('visual conditions preserve complex SQL and distinguish editing, cancelling and applying', async t => {
  const source = 'LOWER(name) = \'abc\' OR id = 4 -- custom'
  const { click, field, filled, set, cancelled, find } = await mount(t, source)
  assert.ok(find('raw'))
  await click('add')
  await click('apply')
  assert.ok(find('invalid'))
  assert.equal(filled.length, 0)
  await set('第 1 项字段', 'id')
  await set('第 1 项运算符', 'BETWEEN')
  await set('第 1 项条件值', '1')
  await set('第 1 项结束值', '15')
  await click('draft')
  assert.deepEqual(filled, [['(' + source + '\n) AND (id BETWEEN 1 AND 15)', false]])
  await set('第 1 项运算符', 'IS NOT NULL')
  assert.equal(field('第 1 项条件值'), undefined)
  await click('apply')
  assert.deepEqual(filled.at(-1), ['(' + source + '\n) AND (id IS NOT NULL)', true])
  await click('cancel')
  assert.equal(cancelled(), true)
  assert.equal(filled.length, 2)
})

test('visual ordering preserves priority, supports reordering and blocks applying during a running query', async t => {
  const { click, field, filled, find } = await mount(t, 'id DESC, \x60order\x60 ASC', true, true)
  assert.equal(field('第 1 项字段').props.modelValue, 'id')
  assert.equal(field('第 2 项字段').props.modelValue, 'order')
  field('上移第 2 项').props.onClick()
  await nextTick()
  await click('apply')
  assert.equal(find('apply').props.disabled, true)
  assert.equal(filled.length, 0)
  await click('draft')
  assert.deepEqual(filled, [['\x60order\x60 ASC, id DESC', false]])
})
