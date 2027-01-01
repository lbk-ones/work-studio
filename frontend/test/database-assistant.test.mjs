import assert from 'node:assert/strict'
import test from 'node:test'
import { EditorSelection, EditorState } from '@codemirror/state'
import { h, nextTick, reactive, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { assistantSelection } from '../src/database/assistantSelection.ts'
import {
  assistantDraft, assistantFields, assistantInput, assistantProblem, scrubAssistantSQL,
} from '../src/database/assistant.ts'

const flush = async () => { await new Promise(resolve => setImmediate(resolve)); await nextTick() }
const pending = () => {
  let resolve, reject
  const promise = new Promise((yes, no) => { resolve = yes; reject = no })
  return { resolve, reject, promise }
}
const cfg = {
  endpoint: 'http://127.0.0.1:1234/v1/chat/completions', model: 'model', timeout: 45, revision: 'revision',
  hasKey: true, unavailable: false,
}
const table = { catalog: 'private_db', schema: 'private_schema', name: 'invoices', type: 'TABLE', comment: 'not-for-model' }
const fields = [
  { name: 'id', type: 'BIGINT', comment: 'private', default: 'private-default' },
  { name: 'total', type: 'DECIMAL(12, 2)' },
  { name: 'status', type: "enum('private-value')" },
  { name: 'bad name /* injected */', type: 'text' },
]
const bars = node => [node.text || '', ...node.childNodes.map(bars)].join('').trim()

async function assistant(t, options = {}) {
  const calls = [], reviews = [], close = []
  let ticket = 0
  const props = reactive({
    engine: 'mysql', production: true, blocked: !!options.blocked, selection: options.selection ?? '',
    tables: [table, { ...table, name: 'view', type: 'VIEW' }, { ...table, name: 'invalid-table' }],
    async loadDescription(item) {
      calls.push(['metadata', item.name])
      if (options.columns) return options.columns()
      return { columns: fields, rows: [['private-row']], message: 'private', ddl: 'private-ddl' }
    },
  })
  const active = ref(true)
  globalThis.assistantTestAPI = {
    async DatabaseAssistantConfig() { calls.push(['config']); return options.config || cfg },
    async DatabaseAssistantSave(input) {
      calls.push(['save', structuredClone(input)])
      return options.save ? options.save(input) : cfg
    },
    async DatabaseAssistantClear(revision) { calls.push(['clear', revision]) },
    async DatabaseAssistantPreview(input) {
      calls.push(['preview', structuredClone(input)])
      const value = { ...cfg, id: 'ticket-' + (++ticket), expires: Date.now() + 300000, payload: JSON.stringify(input) }
      return options.preview ? options.preview(value) : value
    },
    async DatabaseAssistantSend(input, id, approved) {
      calls.push(['send', structuredClone(input), id, approved])
      return options.send ? options.send() : 'SELECT COUNT(*) FROM invoices'
    },
    async DatabaseAssistantCancel(id) { calls.push(['cancel', id]) },
  }
  t.after(() => { delete globalThis.assistantTestAPI })
  const Panel = await databaseComponent(t, 'SQLAssistant', {
    '../studio': 'export const api = globalThis.assistantTestAPI',
    '../components/Modal.vue': 'import {h} from "vue"; export default (_, {attrs,slots})=>h("modal",attrs,slots.default?.())',
  })
  const ui = mountClient(t, () => active.value ? h(Panel, { ...props,
    onClose: () => close.push(true), onReview: (sql, title) => reviews.push({ sql, title }),
  }) : h('aside'))
  const el = name => ui.all().find(node => node.props['aria-label'] === name)
  const button = name => ui.all().find(node => node.type === 'button' && bars(node).startsWith(name))
  const content = () => bars(ui.all()[0])
  function prepareDOM() {
    for (const node of ui.all()) node.getRootNode ||= () => ({ activeElement: null })
  }
  const click = async name => {
    prepareDOM()
    const target = button(name)
    assert.ok(target, 'button ' + name)
    assert.ok(!target.props.disabled, 'disabled button ' + name)
    void target.props.onClick()
    await flush()
  }
  const change = async (name, value) => {
    prepareDOM()
    const node = el(name)
    assert.ok(node, 'field ' + name)
    assert.ok(!node.props.disabled, 'disabled field ' + name)
    if (typeof value === 'boolean') node.checked = value
    else node.value = value
    node.props['onUpdate:modelValue']?.(value)
    node.props.onInput?.({ target: node })
    node.props.onChange?.({ target: node })
    await flush()
  }
  await flush()
  return { ...ui, el, content, calls, reviews, close, button, click, change, props, active }
}

test('empty SQL selection never falls back to a script and large or multiple CodeMirror ranges are refused', () => {
  const doc = 'private text\nSELECT 1\nother private text'
  const state = selection => EditorState.create({ doc, selection, extensions: [EditorState.allowMultipleSelections.of(true)] })
  assert.equal(assistantSelection(undefined), '')
  assert.equal(assistantSelection(state({ anchor: 15 })), '')
  assert.equal(assistantSelection(state({ anchor: 21, head: 13 })), 'SELECT 1')
  assert.equal(assistantSelection(state(EditorSelection.create([EditorSelection.range(0, 1), EditorSelection.range(14, 15)]))), null)
  const large = 'x'.repeat(24577)
  assert.equal(assistantSelection(EditorState.create({ doc: large, selection: { anchor: 0, head: large.length } })), null)
})

test('SQL scrubber masks literals, long numbers, quoted bodies and comments, and refuses ambiguous or hidden content', () => {
  const raw = "SELECT 'pri''vate', \"private\", 0xBAD, 12345678, $$private$$, $tag$private$tag$ /* a /*private*/x*/ FROM \x60invoices\x60 -- private\n WHERE id=2 # private"
  const result = scrubAssistantSQL(raw)
  assert.equal(result.problem, '')
  assert.equal(result.masked, true)
  assert.doesNotMatch(result.text, /priv|0xBAD|12345678|\/\*|--|#/)
  assert.match(result.text, /FROM \x60invoices\x60/)
  assert.match(result.text, /WHERE id=2/)
  assert.equal(scrubAssistantSQL('SELECT id FROM t').masked, false)
  for (const input of [null, '', '-- only', "SELECT 'unclosed", 'SELECT $q$hidden', 'SELECT /* unclosed', 'SELECT \\', 'SELECT \u200b', 'x'.repeat(24577)]) {
    assert.ok(scrubAssistantSQL(input).problem)
    assert.equal(scrubAssistantSQL(input).text, '')
  }
})

test('Oracle alternative quotes mask internal apostrophes without exposing literal fragments', () => {
  for (const literal of ["q'[a'private'b]'", "NQ'<a'private'b>'", "Q'!a'private'b!'", "q'【a'private'b【'"]) {
    const result = scrubAssistantSQL('SELECT ' + literal + ', id FROM t')
    assert.equal(result.problem, '')
    assert.equal(result.text, 'SELECT ?, id FROM t')
  }
  for (const literal of ["q'[a'private'b'", "nq'!unclosed'", "q' 'private' '"]) {
    const result = scrubAssistantSQL('SELECT ' + literal)
    assert.ok(result.problem)
    assert.equal(result.text, '')
  }
})

test('schema and task projection explicitly selects names and approved types, never ancillary driver fields', () => {
  const projected = assistantFields(fields)
  assert.equal(projected.length, 3)
  assert.equal(projected[2].type, '')
  projected[0].include = projected[1].include = true
  projected[1].includeType = true
  const input = assistantInput('r', 'generate', 'question', 'private-sql', '', [{ table, fields: projected }])
  assert.deepEqual(input.tables, [{ name: 'invoices', columns: [{ name: 'id' }, { name: 'total', type: 'DECIMAL(12, 2)' }] }])
  assert.doesNotMatch(JSON.stringify(input), /private|not-for-model|BIGINT|enum/)
  assert.equal(assistantInput('r', 'explain', 'private-question', 'SELECT 1', '', []).question, '')
  assert.doesNotMatch(assistantProblem(new Error('private-key-123')), /private/)
})

test('raw replies can never trigger additional queries, scripts or commands and explanatory text remains commented', () => {
  assert.equal(assistantDraft(' SELECT * FROM invoices; ', 'generate', 'mysql'), 'SELECT * FROM invoices;')
  assert.equal(assistantDraft('WITH lines AS (SELECT 1 AS id) SELECT * FROM lines', 'optimize', 'postgresql'),
    'WITH lines AS (SELECT 1 AS id) SELECT * FROM lines')
  for (const sql of ['DROP TABLE t', 'SELECT 1; DELETE FROM t', 'SELECT 1; SELECT 2', 'SELECT 1 /*x*/', 'SELECT pg_sleep(3)',
    "SELECT load_file('/private')", 'WITH t AS (DELETE FROM x RETURNING *) SELECT * FROM t', 'SELECT \u202evalue', 'SELECT 1\n-- next',
    '<script>alert(1)</script>', 'SELECT 1 INTO OUTFILE x', 'SELECT BENCHMARK(10,1)']) {
    assert.equal(assistantDraft(sql, 'generate', 'mysql'), '')
  }
  assert.equal(assistantDraft('one\rDROP TABLE x\r\nSELECT 1', 'explain', 'mysql'), '-- one\n-- DROP TABLE x\n-- SELECT 1')
})

test('no service is configured by default, the password is cleared while saving and a changed address never inherits a key', async t => {
  const save = pending()
  const ui = await assistant(t, {
    config: { ...cfg, revision: '', model: '', endpoint: '', hasKey: false }, save: () => save.promise,
  })
  assert.deepEqual(ui.calls, [['config']])
  assert.equal(ui.button('确认发送'), undefined)
  await ui.change('模型服务地址', cfg.endpoint)
  await ui.change('模型标识', cfg.model)
  await ui.change('认证方式', 'new')
  assert.equal(ui.el('API 密钥').props.type, 'password')
  await ui.change('API 密钥', 'fake-only')
  await ui.click('保存到本机')
  assert.deepEqual(ui.calls[1], ['save', { revision: '', endpoint: cfg.endpoint, model: cfg.model, timeout: 45, keepKey: false, apiKey: 'fake-only' }])
  assert.equal(ui.el('API 密钥').value, '')
  save.resolve(cfg)
  await flush()
  await ui.click('模型设置')
  assert.equal(ui.el('API 密钥'), undefined)
  await ui.change('模型服务地址', 'https://models.example.invalid/v1/chat/completions')
  assert.ok(ui.button('保存到本机').props.disabled)
  assert.ok(ui.el('API 密钥'))
  await ui.click('清除设置')
  assert.equal(ui.calls.length, 2)
  await ui.click('确认清除')
  assert.deepEqual(ui.calls[2], ['clear', cfg.revision])
  assert.ok(ui.el('模型服务地址'))
  assert.doesNotMatch(ui.content(), /fake-only/)
})

test('generation requires a preview and fresh consent, excludes unselected context, and creates a review tab only after a separate click', async t => {
  const ui = await assistant(t, { selection: "SELECT 'private-row' FROM hidden_table" })
  assert.deepEqual(ui.calls, [['config']])
  assert.match(ui.content(), /生产环境/)
  await ui.change('查询需求', '统计发票数量')
  await ui.click('预览发送内容')
  assert.equal(ui.calls.length, 2)
  assert.deepEqual(ui.calls[1], ['preview', { revision: cfg.revision, action: 'generate', question: '统计发票数量', sql: '', dialect: '', tables: [] }])
  assert.equal(ui.el('请求目标').text, 'POST ' + cfg.endpoint)
  assert.equal(ui.el('最终请求正文').text, JSON.stringify(ui.calls[1][1]))
  assert.doesNotMatch(ui.content(), /private|hidden_table/)
  assert.ok(ui.button('确认发送').props.disabled)
  await ui.button('确认发送').props.onClick()
  assert.equal(ui.calls.length, 2)
  await ui.change('同意本次发送', true)
  await ui.click('返回编辑')
  assert.deepEqual(ui.calls.at(-1), ['cancel', 'ticket-1'])
  await ui.click('预览发送内容')
  assert.ok(ui.button('确认发送').props.disabled)
  await ui.change('同意本次发送', true)
  await ui.click('确认发送')
  assert.deepEqual(ui.calls.at(-1), ['send', ui.calls[1][1], 'ticket-2', true])
  assert.equal(ui.el('模型回复').text, 'SELECT COUNT(*) FROM invoices')
  assert.deepEqual(ui.reviews, [])
  assert.ok(ui.button('送到新 SQL 页审查').props.disabled)
  await ui.change('确认人工审查', true)
  ui.props.blocked = true
  await nextTick()
  assert.ok(ui.button('送到新 SQL 页审查').props.disabled)
  ui.props.blocked = false
  await nextTick()
  await ui.click('送到新 SQL 页审查')
  assert.deepEqual(ui.reviews, [{ sql: 'SELECT COUNT(*) FROM invoices', title: 'SQL 建议 · 待审查' }])
})

test('column loading is manual, isolated from a busy transaction and uses individual name and type checkboxes', async t => {
  const ui = await assistant(t, { blocked: true, selection: "SELECT id FROM invoices WHERE status = 'private-row' -- private-comment" })
  await ui.click('优化选区')
  assert.doesNotMatch(ui.el('待发送的 SQL 选区').props.modelValue, /private/)
  await ui.change('附加 SQL 方言', true)
  await ui.click('选择表和字段')
  assert.equal(ui.el('添加表 private_db / private_schema / view'), undefined)
  await ui.change('添加表 private_db / private_schema / invoices', true)
  assert.deepEqual(ui.calls, [['config']])
  assert.ok(ui.button('读取可选字段').props.disabled)
  await ui.button('读取可选字段').props.onClick()
  assert.deepEqual(ui.calls, [['config']])
  ui.props.blocked = false
  await nextTick()
  await ui.click('读取可选字段')
  assert.deepEqual(ui.calls[1], ['metadata', 'invoices'])
  assert.ok(ui.el('类型 invoices.total').props.disabled)
  assert.equal(ui.el('类型 invoices.status'), undefined)
  await ui.change('字段 invoices.id', true)
  await ui.change('字段 invoices.total', true)
  await ui.change('类型 invoices.total', true)
  await ui.click('预览发送内容')
  const input = ui.calls.at(-1)[1]
  assert.equal(input.action, 'optimize')
  assert.equal(input.dialect, 'mysql')
  assert.equal(input.question, '')
  assert.deepEqual(input.tables, [{ name: 'invoices', columns: [{ name: 'id' }, { name: 'total', type: 'DECIMAL(12, 2)' }] }])
  assert.doesNotMatch(ui.el('最终请求正文').text, /private|not-for-model|BIGINT|enum/)
})

test('no selection disables explanation, malicious model text stays inert, cancellation and late completions cannot open a tab', async t => {
  const result = pending()
  const ui = await assistant(t, { send: () => result.promise })
  assert.ok(ui.button('解释选区').props.disabled)
  assert.ok(ui.button('优化选区').props.disabled)
  await ui.change('查询需求', '生成一个查询')
  await ui.click('预览发送内容')
  await ui.change('同意本次发送', true)
  await ui.click('确认发送')
  await ui.click('停止请求')
  assert.deepEqual(ui.calls.at(-1), ['cancel', 'ticket-1'])
  result.resolve('<script>alert(1)</script>')
  await flush()
  assert.equal(ui.el('模型回复'), undefined)
  await ui.click('预览发送内容')
  await ui.change('同意本次发送', true)
  await ui.click('确认发送')
  assert.match(ui.el('模型回复').text, /<script>/)
  assert.equal(ui.all().some(node => node.type === 'script'), false)
  assert.ok(ui.button('送到新 SQL 页审查').props.disabled)
  assert.deepEqual(ui.reviews, [])
})

test('closing while waiting for a preview revokes its late token and suppresses all UI updates', async t => {
  const later = pending()
  const ui = await assistant(t, { preview: value => later.promise.then(() => value) })
  await ui.change('查询需求', '描述')
  await ui.click('预览发送内容')
  ui.active.value = false
  await nextTick()
  later.resolve()
  await flush()
  assert.deepEqual(ui.calls.at(-1), ['cancel', 'ticket-1'])
  assert.ok(!ui.calls.some(([name]) => name === 'send'))
})

test('unexpected RPC errors and changed targets are never echoed into a preview or forwarded', async t => {
  let wrong = true
  const ui = await assistant(t, { preview(value) {
    if (wrong) return { ...value, endpoint: 'https://private.example.invalid/v1/chat/completions' }
    throw new Error('private-api-key-123')
  } })
  await ui.change('查询需求', '描述')
  await ui.click('预览发送内容')
  assert.deepEqual(ui.calls.at(-1), ['cancel', 'ticket-1'])
  assert.equal(ui.el('最终请求正文'), undefined)
  wrong = false
  await ui.click('预览发送内容')
  assert.match(ui.content(), /未完成操作/)
  assert.doesNotMatch(ui.content(), /private/)
})

test('explicit explanation sends only its scrubbed selection and can enter a new editor only as line comments', async t => {
  const ui = await assistant(t, {
    selection: "SELECT id FROM invoices WHERE region='private-region' /* do not disclose */",
    send: () => "按地区查询。\r\nDROP TABLE other;\rSELECT 1;",
  })
  await ui.change('查询需求', 'private question')
  await ui.click('解释选区')
  await ui.click('预览发送内容')
  const input = ui.calls.at(-1)[1]
  assert.equal(input.action, 'explain')
  assert.equal(input.question, '')
  assert.deepEqual(input.tables, [])
  assert.equal(input.sql.trim(), 'SELECT id FROM invoices WHERE region=?')
  assert.doesNotMatch(ui.content(), /private|do not disclose/)
  await ui.change('同意本次发送', true)
  await ui.click('确认发送')
  await ui.change('确认人工审查', true)
  await ui.click('送到新 SQL 页审查')
  assert.deepEqual(ui.reviews, [{ sql: '-- 按地区查询。\n-- DROP TABLE other;\n-- SELECT 1;', title: 'SQL 解释 · 注释' }])
})

test('closing an active request interrupts only the assistant, late data cannot create a draft or another request', async t => {
  const later = pending()
  const ui = await assistant(t, { send: () => later.promise })
  await ui.change('查询需求', '描述')
  await ui.click('预览发送内容')
  await ui.change('同意本次发送', true)
  await ui.click('确认发送')
  ui.active.value = false
  await nextTick()
  assert.deepEqual(ui.calls.at(-1), ['cancel', 'ticket-1'])
  later.resolve('SELECT 1')
  await flush()
  assert.equal(ui.calls.length, 4)
  assert.deepEqual(ui.reviews, [])
})

test('metadata failures are generic and never add a partial type, schema, comment or result', async t => {
  const ui = await assistant(t, { columns: async () => { throw new Error('JDBC private credentials') } })
  await ui.click('选择表和字段')
  await ui.change('添加表 private_db / private_schema / invoices', true)
  await ui.click('读取可选字段')
  assert.match(ui.content(), /读取字段失败/)
  assert.doesNotMatch(ui.content(), /JDBC|credentials/)
  await ui.change('查询需求', '描述')
  await ui.click('预览发送内容')
  assert.deepEqual(ui.calls.at(-1)[1].tables, [{ name: 'invoices', columns: [] }])
  assert.doesNotMatch(ui.content(), /private|JDBC|credentials/)
})
