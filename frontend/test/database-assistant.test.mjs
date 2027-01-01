import assert from 'node:assert/strict'
import test from 'node:test'
import { EditorSelection, EditorState } from '@codemirror/state'
import { h, nextTick, reactive, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { assistantCommands } from '../src/database/assistantCommands.ts'
import { assistantReply, assistantTokens } from '../src/database/assistantReply.ts'
import { assistantText } from '../src/database/assistantText.ts'
import { assistantExamples, assistantScenes, sceneGroups } from '../src/database/assistantScenes.ts'
import { assistantSelection, assistantStatement } from '../src/database/assistantSelection.ts'
import {
  assistantDraft, assistantFieldLimit, assistantFields, assistantInput, assistantProblem, scrubAssistantSQL,
} from '../src/database/assistant.ts'

const flush = async () => { await new Promise(resolve => setImmediate(resolve)); await nextTick() }
const pending = () => {
  let resolve, reject
  const promise = new Promise((yes, no) => { resolve = yes; reject = no })
  return { resolve, reject, promise }
}
const profile = { id: 'local', name: '工作区模型', endpoint: 'http://127.0.0.1:1234/v1/chat/completions', model: 'model', timeout: 45, hasKey: true }
const cfg = { ...profile, unavailable: false, revision: 'revision', profiles: [profile] }
const empty = { ...cfg, id: '', name: '', revision: '', model: '', endpoint: '', hasKey: false, profiles: [] }
const table = { catalog: 'private_db', schema: 'private_schema', name: 'invoices', type: 'TABLE', comment: 'not-for-model' }
const fields = [
  { name: 'id', type: 'BIGINT', comment: 'private', default: 'private-default' },
  { name: 'total', type: 'DECIMAL(12, 2)' },
  { name: 'status', type: "enum('private-value')" },
  { name: 'bad name /* injected */', type: 'text' },
]
const textContent = node => [node.text || '', ...node.childNodes.map(textContent)].join('')
const bars = node => textContent(node).trim()

async function assistant(t, options = {}) {
  const calls = [], reviews = [], close = []
  const drafts = [], copied = [], history = new Map(), opened = []
  let version = 0
  const request = () => calls.filter(c => c[0] === 'chat').at(-1)?.[1]
  const sends = () => calls.filter(c => c[0] === 'chat').length
  const props = reactive({
    engine: 'mysql', production: true, blocked: !!options.blocked, selection: options.selection ?? '',
    profileId: 'connection', catalog: 'private_db', schema: 'private_schema', draft: options.draft, lookup: options.lookup,
    readSelection: options.readSelection, readStatement: options.readStatement, reference: options.reference, editorId: 1,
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
    async DatabaseAssistantSwitch(revision, id) {
      calls.push(['switch', revision, id])
      return options.switch(revision, id)
    },
    async DatabaseAssistantDelete(revision) {
      calls.push(['delete', revision])
      return options.remove ? options.remove(revision) : empty
    },
    async DatabaseAssistantSave(input) {
      calls.push(['save', structuredClone(input)])
      return options.save ? options.save(input) : cfg
    },
    async DatabaseAssistantClear(revision) { calls.push(['clear', revision]) },
    async DatabaseAssistantOpenThread(scope, id) {
      opened.push([scope, id])
      if (options.open) return options.open(scope, id)
      return history.get(id) || { id: '', title: '', version: '', turns: null, tables: null }
    },
    async DatabaseAssistantThreads(scope) {
      calls.push(['history', scope])
      return Array.from(history.values(), t => ({ id: t.id, title: t.title, count: t.turns.length, updatedAt: Date.now(), version: t.version }))
    },
    async DatabaseAssistantDeleteThread(scope, id, version) {
      calls.push(['remove', id, version])
      history.delete(id)
    },
    async DatabaseAssistantChat(req) {
      calls.push(['chat', structuredClone(req)])
      const input = req.input
      const answer = options.send ? await options.send(req) : 'SELECT COUNT(*) FROM invoices'
      const record = history.get(req.threadId) || { id: 'thread-' + (history.size + 1), turns: [], title: input.question || input.sql || '数据字典' }
      const turn = { at: Date.now(), question: input.question, sql: input.sql, action: input.action, dialect: input.dialect, answer,
        tableNames: input.tables.map(t => t.name), fields: input.tables.reduce((n, t) => n+t.columns.length,0), contextTurns: record.turns.length }
      record.turns = [...record.turns, turn]
      record.tables = input.tables
      record.version = String(++version)
      if (!options.unsaved) history.set(record.id, record)
      return { threadId: record.id, version: record.version, title: record.title, retained: record.turns.length, turn, saved: !options.unsaved }
    },
    async copyText(text) { copied.push(text) },
    async DatabaseAssistantCancel(id) { calls.push(['cancel', id]) },
  }
  t.after(() => { delete globalThis.assistantTestAPI })
  const Panel = await databaseComponent(t, 'SQLAssistant', {
    '../studio': 'export const api = globalThis.assistantTestAPI, copyText = api.copyText, errorText = String',
    '@wailsio/runtime': 'export const Events = {}',
  })
  const ui = mountClient(t, () => active.value ? h(Panel, { ...props,
    onRemember: draft => drafts.push(draft), onClose: () => close.push(true), onReview: (sql, title) => reviews.push({ sql, title }),
  }) : h('aside'))
  const el = name => ui.all().find(node => node.props['aria-label'] === name)
  const button = name => ui.all().find(node => node.type === 'button' && (node.props['aria-label'] === name || bars(node) === name)) ||
    ui.all().find(node => node.type === 'button' && bars(node).startsWith(name))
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
  return { ...ui, el, content, calls, reviews, close, button, click, change, props, active, opened, drafts, copied, request, sends, history }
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

test('schema projection defaults to safe names and types without ancillary driver fields', () => {
  const projected = assistantFields(fields)
  assert.equal(projected.length, 3)
  assert.equal(projected[2].type, '')
  assert.ok(projected.every(col => col.include && col.includeType === !!col.type))
  projected[0].includeType = false
  projected[2].include = false
  const input = assistantInput('r', 'generate', 'question', '', '', [{ table, fields: projected }])
  assert.deepEqual(input.tables, [{ name: 'invoices', columns: [{ name: 'id' }, { name: 'total', type: 'DECIMAL(12, 2)' }] }])
  assert.doesNotMatch(JSON.stringify(input), /private|not-for-model|BIGINT|enum/)
  assert.equal(assistantInput('r', 'explain', '补充问题', 'SELECT 1', '', []).question, '补充问题')
  assert.doesNotMatch(assistantProblem(new Error('private-key-123')), /private/)
  assert.match(assistantProblem('请填写有效的配置名称，最多 64 个字符'), /配置名称/)
  assert.match(assistantProblem('最多保存 32 个模型配置'), /32 个模型配置/)
  assert.match(assistantProblem('发送内容超过 80 KiB，请缩小选区或减少结构信息'), /80 KiB/)
})

test('only a single column-based CREATE TABLE is eligible for a table review tab', () => {
  for (const [engine, sql] of [
    ['mysql', "CREATE TABLE IF NOT EXISTS \x60orders\x60 (\x60id\x60 BIGINT COMMENT '订单号', amount DECIMAL(10,2)) ENGINE=InnoDB DEFAULT CHARACTER SET utf8mb4;"],
    ['postgresql', 'CREATE TABLE "public"."orders" (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY);'],
    ['sqlserver', 'CREATE TABLE [dbo].[orders] ([id] BIGINT PRIMARY KEY, customer_id INT REFERENCES customers(id) ON DELETE CASCADE);'],
    ['doris', 'CREATE TABLE t (id BIGINT) ENGINE=OLAP DUPLICATE KEY(id) DISTRIBUTED BY HASH(id) BUCKETS 8;'],
    ['hive', 'CREATE TABLE events (id BIGINT, title STRING) STORED AS ORC;'],
  ]) {
    assert.equal(assistantDraft(sql, 'create_table', engine), sql)
    assert.equal(assistantDraft(sql, 'generate', engine), '')
    assert.equal(assistantDraft(sql, 'optimize', engine), '')
  }
  for (const sql of ['CREATE TABLE', 'SELECT id FROM t', 'CREATE TABLE t AS SELECT * FROM a',
    'CREATE TABLE t (id INT) AS SELECT * FROM a', 'CREATE OR REPLACE TABLE t (id INT)',
    'CREATE TABLE t (id BIGINT); DROP TABLE t', 'CREATE TABLE t (id INT)\nEXEC some_proc',
    'CREATE TABLE t (id INT DEFAULT pg_sleep(100))', 'CREATE TABLE t (id INT) /*comment*/', 'CREATE TABLE t (id INT',
    'CREATE TABLE t (id INT); CREATE TABLE u (id INT)', 'CREATE TABLE t LIKE users', 'CREATE TABLE t (LIKE users)',
    'CREATE TABLE x (id INT)\nGO\nDROP TABLE y', '建表语句如下 CREATE TABLE x (id INT)', 'CREATE TABLE x (id INT)\n表已建好']) {
    assert.equal(assistantDraft(sql, 'create_table', 'sqlserver'), '', sql)
  }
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
    config: empty, save: () => save.promise,
  })
  assert.deepEqual(ui.calls, [['config']])
  assert.equal(ui.button('确认发送'), undefined)
  await ui.change('模型服务地址', cfg.endpoint)
  await ui.change('模型标识', cfg.model)
  await ui.change('认证方式', 'new')
  assert.equal(ui.el('API 密钥').props.type, 'password')
  await ui.change('API 密钥', 'fake-only')
  await ui.click('保存到本机')
  assert.deepEqual(ui.calls[1], ['save', { revision: '', name: '', create: false, endpoint: cfg.endpoint, model: cfg.model, timeout: 45, keepKey: false, apiKey: 'fake-only' }])
  assert.equal(ui.el('API 密钥').value, '')
  save.resolve(cfg)
  await flush()
  await ui.click('模型设置')
  assert.equal(ui.el('API 密钥'), undefined)
  await ui.change('模型服务地址', 'https://models.example.invalid/v1/chat/completions')
  assert.ok(ui.button('保存到本机').props.disabled)
  assert.ok(ui.el('API 密钥'))
  await ui.click('删除模型')
  assert.equal(ui.calls.length, 2)
  await ui.click('确认删除')
  assert.deepEqual(ui.calls[2], ['delete', cfg.revision])
  assert.ok(ui.el('模型服务地址'))
  assert.doesNotMatch(ui.content(), /fake-only/)
})

test('vendor fields include numeric and wrapped types but never enum values or expressions', () => {
  const values = ['INT64', 'UInt64', 'Float32', 'LARGEINT', 'DATEV2', 'DATETIMEV2(3)', 'Nullable(Decimal(12, 2))',
    'LowCardinality(String)', 'Array(UInt32)', 'RAW(16)', 'TIMESTAMPTZ', 'BINARY_DOUBLE']
  const unsafe = ["enum('private')", "Nullable(Enum8('private' = 1))", "DateTime64(3, 'private')", 'Array(INT) DEFAULT 1']
  const fields = assistantFields([...values, ...unsafe].map((type, i) => ({ type, name: 'f' + i })))
  assert.deepEqual(fields.filter(f => f.includeType).map(f => f.type), values)
  assert.ok(fields.every(f => f.include))
  assert.doesNotMatch(JSON.stringify(fields), /private|DEFAULT/)
})

test('one explicit reference picks only the cursor statement and never scans a huge script or falls back from multiple ranges', () => {
  const doc = 'SELECT private_1; SELECT safe; SELECT private_2;'
  const state = EditorState.create({ doc, selection: { anchor: 23 } })
  assert.equal(assistantSelection(state), '')
  assert.equal(assistantStatement(state, 'sql'), 'SELECT safe')
  assert.equal(assistantStatement(EditorState.create({ doc: 'x'.repeat(524289) }), 'sql'), null)
  const ranges = EditorSelection.create([EditorSelection.range(1, 2), EditorSelection.range(5, 6)])
  assert.equal(assistantStatement(EditorState.create({ doc, selection: ranges, extensions: [EditorState.allowMultipleSelections.of(true)] }), 'sql'), null)
})

test('safe fenced answers open one SQL draft, multi-command replies and HTML stay inert', () => {
  const code = (sql, lang = 'sql') => '说明\n```' + lang + '\n' + sql + '\n```\n补充'
  const reply = assistantReply(code('SELECT 1;'), 'chat', 'mysql')
  assert.equal(reply.draft, 'SELECT 1;')
  assert.equal(reply.parts.length, 3)
  assert.equal(reply.parts[1].code, true)
  const tokens = assistantTokens(reply.parts[1], 'mysql')
  assert.equal(tokens.map(t => t.text).join(''), 'SELECT 1;')
  assert.ok(tokens.some(t => t.style))
  assert.deepEqual(assistantTokens({ code: true, text: 'SELECT '.repeat(1300) }, 'mysql'), [])
  assert.deepEqual(assistantTokens({ code: true, text: 'SELECT ' + '1,'.repeat(600) }, 'mysql'), [])
  assert.equal(assistantReply(code('CREATE TABLE x (id INT)'), 'chat', 'mysql').draft, 'CREATE TABLE x (id INT)')
  for (const text of [code('DELETE FROM t'), code('SELECT a FROM b; DROP TABLE x'), code('SELECT 1', 'js'),
    code('SELECT 1') + '\n' + code('SELECT 2'), '<script>bad()</script>', '说明\n```sql\nSELECT 1']) {
    assert.equal(assistantReply(text, 'chat', 'mysql').draft, '')
  }
  assert.equal(assistantReply(code('SELECT 1').repeat(20), 'chat', 'mysql').draft, '')
  assert.equal(assistantReply(('\n' + code('SELECT 1')).repeat(20), 'chat', 'mysql').parts.length, 1)
  assert.deepEqual(sceneGroups.flatMap(g => g.actions).sort(), Object.keys(assistantScenes).sort())
  assert.ok(assistantExamples.length >= 10)
})

test('one send continues a versioned thread without preview, consent checkboxes or implicit editor actions', async t => {
  const ui = await assistant(t)
  assert.deepEqual(ui.calls, [['config']])
  assert.deepEqual(ui.opened[0], [{ profileId: 'connection', catalog: 'private_db', engine: 'mysql', schema: 'private_schema', revision: cfg.revision }, ''])
  assert.equal(ui.el('附带方言').props.modelValue, true)
  assert.doesNotMatch(ui.content(), /最终请求正文|确认发送|同意本次发送|预览发送内容/)
  await ui.change('输入问题', '按月份统计发票数量')
  assert.equal(ui.sends(), 0)
  await ui.click('发送')
  const first = ui.request()
  assert.match(first.requestId, /^[a-f0-9]{32}$/)
  assert.equal(first.threadId, '')
  assert.equal(first.version, '')
  assert.deepEqual(first.input, { revision: cfg.revision, question: '按月份统计发票数量', action: 'chat', sql: '', dialect: 'mysql', tables: [] })
  assert.equal(ui.sends(), 1)
  assert.deepEqual(ui.reviews, [])
  assert.match(ui.content(), /SELECT COUNT/)
  await ui.click('复制代码')
  assert.deepEqual(ui.copied, ['SELECT COUNT(*) FROM invoices'])
  await ui.click('新 SQL 页')
  assert.deepEqual(ui.reviews, [{ sql: 'SELECT COUNT(*) FROM invoices', title: 'SQL 建议 · 待审查' }])
  assert.deepEqual(ui.close, [])
  await ui.change('输入问题', '分地区')
  await ui.click('发送')
  const next = ui.request()
  assert.notEqual(first.requestId, next.requestId)
  assert.equal(next.threadId, 'thread-1')
  assert.equal(next.version, '1')
  assert.equal(next.input.question, '分地区')
  assert.doesNotMatch(JSON.stringify(next), /按月份|COUNT/)
  assert.match(ui.content(), /参考 1 轮/)
  assert.equal(ui.sends(), 2)
  await ui.click('进一步优化')
  assert.equal(ui.request().version, '2')
  assert.equal(ui.request().input.question, '进一步优化')
  assert.equal(ui.sends(), 3)
})

test('IME, Shift+Enter, key repeat and duplicate clicks never accidentally send', async t => {
  const response = pending()
  const ui = await assistant(t, { send: () => response.promise })
  await ui.change('输入问题', '示例')
  const key = ui.el('输入问题').props.onKeydown
  let prevented = 0
  for (const extra of [{ isComposing: true }, { shiftKey: true }, { repeat: true }, { keyCode: 229 }, { defaultPrevented: true }])
    key({ key: 'Enter', preventDefault: () => prevented++, ...extra })
  assert.equal(ui.sends(), 0)
  const button = ui.button('发送')
  key({ key: 'Enter', preventDefault: () => prevented++ })
  void button.props.onClick()
  await flush()
  assert.equal(ui.sends(), 1)
  assert.equal(prevented, 2)
  assert.ok(ui.el('切换模型').props.disabled)
  response.resolve('SELECT 1')
  await flush()
  assert.equal(ui.el('输入问题').props.modelValue, '')
})

test('explicit statement attachment, refresh, edit, removal and tab changes do not read text implicitly', async t => {
  let reads = 0, selection = ''
  const ui = await assistant(t, { readSelection: () => selection, readStatement: () => { reads++; return "SELECT 'private' FROM a" } })
  assert.equal(reads, 0)
  await ui.click('引用 SQL')
  assert.equal(reads, 1)
  assert.doesNotMatch(ui.content(), /private/)
  await ui.click('查看引用 SQL')
  assert.equal(ui.el('引用 SQL 副本').props.modelValue, 'SELECT ? FROM a')
  await ui.change('引用 SQL 副本', 'SELECT ? FROM b')
  await ui.click('移除引用')
  assert.ok(ui.button('发送').props.disabled)
  selection = 'SELECT 1'
  await ui.click('引用 SQL')
  assert.equal(reads, 1)
  selection = null
  await ui.click('引用 SQL')
  assert.equal(ui.el('查看引用 SQL'), undefined)
  assert.ok(ui.button('发送').props.disabled)
  selection = 'SELECT 2'
  await ui.click('引用 SQL')
  ui.props.editorId = 2
  await flush()
  assert.equal(ui.el('查看引用 SQL'), undefined)
  assert.equal(ui.sends(), 0)
})

test('selection shortcuts use a scrubbed copy, explanations always open as comments', async t => {
  const ui = await assistant(t, { selection: "SELECT 'private' FROM invoices -- private", send: () => '第一行\nDROP TABLE x' })
  assert.equal(ui.sends(), 0)
  assert.doesNotMatch(ui.content(), /private/)
  await ui.click('解释 SQL')
  assert.equal(ui.sends(), 1)
  assert.deepEqual(ui.request().input, { revision: cfg.revision, question: '', sql: 'SELECT ? FROM invoices', action: 'explain', dialect: 'mysql', tables: [] })
  assert.deepEqual(ui.reviews, [])
  await ui.click('转为注释')
  assert.equal(ui.reviews[0].sql, '-- 第一行\n-- DROP TABLE x')
  await ui.click('复用')
  assert.ok(ui.el('查看引用 SQL'))
  assert.equal(ui.sends(), 1)
})

test('table generation includes only enabled metadata, remembers it for follow-ups, and new chat clears it', async t => {
  const sql = 'CREATE TABLE sales (id INT PRIMARY KEY)'
  const ui = await assistant(t, { send: () => sql })
  await ui.click('生成建表语句')
  await ui.change('输入问题', '创建销售表')
  await ui.click('选择表和字段')
  assert.equal(ui.el('添加表 private_db / private_schema / view'), undefined)
  await ui.change('添加表 private_db / private_schema / invoices', true)
  assert.equal(ui.el('类型 invoices.total').props.modelValue, true)
  assert.equal(ui.el('字段 invoices.status').props.modelValue, true)
  assert.equal(ui.el('类型 invoices.status'), undefined)
  await ui.change('类型 invoices.id', false)
  await ui.change('字段 invoices.status', false)
  await ui.click('返回对话')
  await ui.change('附带方言', false)
  assert.equal(ui.sends(), 0)
  await ui.click('发送')
  const input = ui.request().input
  assert.equal(input.action, 'create_table')
  assert.equal(input.dialect, '')
  assert.deepEqual(input.tables, [{ name: 'invoices', columns: [{ name: 'id' }, { name: 'total', type: 'DECIMAL(12, 2)' }] }])
  assert.doesNotMatch(JSON.stringify(input), /private|not-for-model|BIGINT|enum/)
  assert.deepEqual(ui.reviews, [])
  await ui.click('新 SQL 页')
  assert.deepEqual(ui.reviews, [{ sql, title: '建表语句 · 待审查' }])
  await ui.change('输入问题', '补充备注')
  await ui.click('发送')
  assert.deepEqual(ui.request().input.tables, input.tables)
  assert.equal(ui.request().input.action, 'chat')
  await ui.click('新对话')
  assert.equal(ui.el('附带方言').props.modelValue, true)
  assert.doesNotMatch(ui.content(), /CREATE TABLE sales/)
  await ui.change('输入问题', '独立提问')
  await ui.click('发送')
  assert.equal(ui.request().threadId, '')
  assert.deepEqual(ui.request().input.tables, [])
})

test('wide tables select all pages, show the total limit and can be narrowed before sending', async t => {
  const columns = Array.from({ length: assistantFieldLimit + 1 }, (_, i) => ({ name: 'f' + i, type: 'INT' }))
  const ui = await assistant(t, { columns: () => ({ columns }) })
  await ui.change('输入问题', '统计')
  await ui.click('选择表和字段')
  await ui.change('添加表 private_db / private_schema / invoices', true)
  assert.equal(ui.sends(), 0)
  assert.match(ui.content(), /字段总数超过/)
  assert.equal(ui.el('字段 invoices.f48'), undefined)
  ui.el('invoices 字段分页').props['onUpdate:currentPage'](2)
  await nextTick()
  assert.equal(ui.el('字段 invoices.f48').props.modelValue, true)
  await ui.click('清空字段')
  assert.equal(ui.el('类型 invoices.f48').props.modelValue, false)
  await ui.click('全选字段')
  assert.equal(ui.el('类型 invoices.f48').props.modelValue, true)
  await ui.change('筛选可选字段', 'f1024')
  await ui.change('字段 invoices.f1024', false)
  assert.ok(ui.el('类型 invoices.f1024').props.disabled)
  await ui.click('返回对话')
  await ui.click('发送')
  assert.deepEqual(ui.request().input.tables[0].columns, columns.slice(0, assistantFieldLimit))
})

test('switching, adding and deleting models preserves the question without reusing another destination’s thread or key', async t => {
  const second = { ...profile, id: 'second', name: '开发', endpoint: 'https://model.example.invalid/chat/completions', model: 'demo', hasKey: false }
  const added = { ...second, profiles: [profile, second], revision: 'added' }
  const ui = await assistant(t, { save: () => added, switch: () => ({ ...cfg, profiles: added.profiles, revision: 'switched' }),
    remove: () => ({ ...added, profiles: [second], revision: 'removed' }) })
  await ui.change('输入问题', '原问题')
  await ui.click('发送')
  await ui.change('输入问题', '统计行数')
  await ui.click('新增模型')
  assert.equal(ui.el('认证方式').props.modelValue, 'none')
  assert.equal(ui.el('模型服务地址').props.modelValue, '')
  await ui.change('配置名称', second.name)
  await ui.change('模型服务地址', second.endpoint)
  await ui.change('模型标识', second.model)
  await ui.click('保存到本机')
  assert.deepEqual(ui.calls.at(-1), ['save', { revision: cfg.revision, name: second.name, create: true,
    endpoint: second.endpoint, model: second.model, timeout: 45, keepKey: false, apiKey: '' }])
  assert.equal(ui.el('切换模型').props.modelValue, second.id)
  assert.doesNotMatch(ui.content(), /原问题/)
  assert.equal(ui.opened.at(-1)[0].revision, 'added')
  await ui.change('切换模型', profile.id)
  assert.deepEqual(ui.calls.at(-1), ['switch', 'added', profile.id])
  assert.equal(ui.el('切换模型').props.modelValue, profile.id)
  await ui.click('模型设置')
  await ui.click('删除模型')
  assert.match(ui.content(), /永久删除.*对话/)
  await ui.click('确认删除')
  assert.deepEqual(ui.calls.at(-1), ['delete', 'switched'])
  assert.equal(ui.el('切换模型').props.modelValue, second.id)
  assert.equal(ui.el('输入问题').props.modelValue, '统计行数')
  await ui.click('发送')
  assert.equal(ui.request().threadId, '')
  assert.equal(ui.request().scope.revision, 'removed')
  assert.equal(ui.request().input.revision, 'removed')
})

test('failed model switching keeps the prior destination visible without exposing provider errors', async t => {
  const ui = await assistant(t, {
    config: { ...cfg, profiles: [profile, { ...profile, id: 'other' }] },
    switch: () => { throw new Error('sensitive model failure') },
  })
  await ui.change('切换模型', 'other')
  assert.equal(ui.el('切换模型').props.modelValue, profile.id)
  assert.doesNotMatch(ui.content(), /sensitive/)
  assert.match(ui.content(), /未完成操作/)
})

test('scene examples edit locally, optional question text accompanies SQL, and table-only dictionary is one click', async t => {
  const ui = await assistant(t, { reference: { table } })
  assert.deepEqual(ui.calls.at(-1), ['metadata', table.name])
  assert.equal(ui.sends(), 0)
  await ui.click('数据字典')
  assert.equal(ui.sends(), 1)
  assert.equal(ui.request().input.action, 'dictionary')
  assert.equal(ui.request().input.question, '')
  assert.equal(ui.request().input.tables[0].columns.length, 3)
  await ui.click('选择场景')
  await ui.click('订单对账')
  assert.equal(ui.sends(), 1)
  assert.match(ui.el('输入问题').props.modelValue, /订单号/)
  await ui.click('发送')
  assert.equal(ui.request().input.action, 'quality')
  assert.equal(ui.request().input.tables.length, 1)
  ui.props.readSelection = () => 'SELECT id FROM invoices'
  await nextTick()
  await ui.click('引用 SQL')
  await ui.click('选择场景')
  await ui.click('转换方言')
  await ui.change('输入问题', '请改成 PostgreSQL')
  await ui.click('发送')
  assert.equal(ui.request().input.action, 'rewrite')
  assert.equal(ui.request().input.sql, 'SELECT id FROM invoices')
  assert.equal(ui.request().input.question, '请改成 PostgreSQL')
})

test('history search, open and delete preserve version and restore only explicitly selected fields', async t => {
  const ui = await assistant(t)
  await ui.change('输入问题', '第一条')
  await ui.click('选择表和字段')
  await ui.change('添加表 private_db / private_schema / invoices', true)
  await ui.change('字段 invoices.status', false)
  await ui.click('返回对话')
  await ui.change('附带方言', false)
  await ui.click('发送')
  await ui.click('新对话')
  await ui.change('输入问题', '第二条')
  await ui.click('发送')
  await ui.click('历史对话')
  await ui.change('搜索对话', '第一')
  assert.equal(ui.el('删除对话 第二条'), undefined)
  await ui.click('第一条')
  assert.equal(ui.sends(), 2)
  assert.equal(ui.el('附带方言').props.modelValue, false)
  assert.equal(ui.opened.at(-1)[1], 'thread-1')
  await ui.click('选择表和字段')
  assert.equal(ui.el('字段 invoices.status'), undefined)
  assert.equal(ui.el('字段 invoices.total').props.modelValue, true)
  await ui.click('返回对话')
  await ui.change('输入问题', '继续')
  await ui.click('发送')
  assert.equal(ui.request().threadId, 'thread-1')
  assert.equal(ui.request().version, '1')
  await ui.click('历史对话')
  await ui.click('删除对话 第一条')
  assert.equal(ui.history.size, 2)
  await ui.click('删除对话')
  assert.deepEqual(ui.calls.at(-1), ['remove', 'thread-1', '3'])
  assert.equal(ui.history.size, 1)
  await ui.click('返回对话')
  assert.doesNotMatch(ui.content(), /第一条|继续提问/)
  assert.equal(ui.sends(), 3)
})

test('busy transactions never read metadata or open SQL tabs, an explicit retry succeeds later', async t => {
  const ui = await assistant(t, { blocked: true })
  await ui.click('选择表和字段')
  await ui.change('添加表 private_db / private_schema / invoices', true)
  assert.deepEqual(ui.calls, [['config']])
  assert.ok(ui.button('读取可选字段').props.disabled)
  await ui.button('读取可选字段').props.onClick()
  assert.deepEqual(ui.calls, [['config']])
  ui.props.blocked = false
  await nextTick()
  await ui.click('读取可选字段')
  assert.deepEqual(ui.calls[1], ['metadata', 'invoices'])
  await ui.click('返回对话')
  await ui.change('输入问题', '统计')
  await ui.click('发送')
  ui.props.blocked = true
  await nextTick()
  assert.ok(ui.button('新 SQL 页').props.disabled)
  await ui.button('新 SQL 页').props.onClick()
  assert.deepEqual(ui.reviews, [])
})

test('a pending description blocks sending and model switching, then ignores results after unmount', async t => {
  const pendingFields = pending()
  const ui = await assistant(t, { columns: () => pendingFields.promise })
  await ui.change('输入问题', '统计')
  await ui.click('选择表和字段')
  await ui.change('添加表 private_db / private_schema / invoices', true)
  assert.ok(ui.button('移除表').props.disabled)
  assert.ok(ui.button('模型设置').props.disabled)
  assert.ok(ui.el('切换模型').props.disabled)
  await ui.click('返回对话')
  assert.ok(ui.button('发送').props.disabled)
  await ui.button('发送').props.onClick()
  ui.active.value = false
  await nextTick()
  pendingFields.resolve({ columns: fields })
  await flush()
  assert.equal(ui.sends(), 0)
  assert.doesNotMatch(ui.content(), /private/)
})

test('metadata failures never add partial fields, comments, driver errors or result data', async t => {
  const ui = await assistant(t, { columns: async () => { throw new Error('JDBC private credentials') } })
  await ui.click('选择表和字段')
  await ui.change('添加表 private_db / private_schema / invoices', true)
  await ui.click('读取可选字段')
  assert.match(ui.content(), /读取字段失败/)
  assert.doesNotMatch(ui.content(), /JDBC|credentials/)
  await ui.click('返回对话')
  await ui.change('输入问题', '描述')
  await ui.click('发送')
  assert.deepEqual(ui.request().input.tables, [{ name: 'invoices', columns: [] }])
  assert.doesNotMatch(ui.content(), /private|JDBC|credentials/)
})

test('cancel or closing an in-flight request never delivers a late reply, and user can retry once', async t => {
  const first = pending(), second = pending()
  let n = 0
  const ui = await assistant(t, { send: () => (++n === 1 ? first : second).promise })
  await ui.change('输入问题', '问题')
  await ui.click('发送')
  const id = ui.request().requestId
  await ui.click('停止生成')
  assert.deepEqual(ui.calls.at(-1), ['cancel', id])
  assert.equal(ui.el('输入问题').props.modelValue, '问题')
  await ui.click('发送')
  first.resolve('SELECT late_first')
  await flush()
  assert.doesNotMatch(ui.content(), /late_first/)
  assert.ok(ui.button('停止生成'))
  await ui.click('关闭 SQLAI助手')
  assert.deepEqual(ui.calls.at(-1), ['cancel', ui.request().requestId])
  assert.notEqual(id, ui.request().requestId)
  assert.equal(ui.drafts[0].question, '问题')
  second.resolve('SELECT late_second')
  await flush()
  assert.equal(ui.close.length, 1)
  assert.equal(ui.sends(), 2)
  assert.doesNotMatch(ui.content(), /late_first|late_second/)
  assert.deepEqual(ui.reviews, [])
})

test('errors remain generic and leave a retryable draft, unsaved answers do not advance context', async t => {
  let n = 0
  const ui = await assistant(t, { send: () => { if (n++ === 0) throw Error('raw-private-error'); return '<img src=x>DROP TABLE x' }, unsaved: true })
  await ui.change('输入问题', '我有问题')
  await ui.click('发送')
  assert.match(ui.content(), /未完成操作/)
  assert.doesNotMatch(ui.content(), /raw-private/)
  assert.equal(ui.el('输入问题').props.modelValue, '我有问题')
  assert.equal(ui.sends(), 1)
  await ui.click('发送')
  assert.match(ui.content(), /本轮未保存/)
  assert.equal(ui.all().some(e => e.type === 'img'), false)
  assert.equal(ui.button('新 SQL 页'), undefined)
  assert.deepEqual(ui.reviews, [])
  assert.equal(ui.sends(), 2)
  await ui.change('输入问题', '后续提问')
  await ui.click('发送')
  assert.equal(ui.request().threadId, '')
  assert.equal(ui.request().version, '')
})

test('restores a saved conversation and local unsent input without reading the database or contacting a model', async t => {
  const turn = { at: 10, answer: 'SELECT 1', question: '上次问题', action: 'chat', sql: '', dialect: 'mysql', fields: 0, contextTurns: 0 }
  const ui = await assistant(t, {
    draft: { revision: cfg.revision, threadId: 'old', version: 'v1', question: '还没发', sql: '', action: 'chat', masked: false, useDialect: false, tables: [] },
    open: () => ({ id: 'old', title: '上次问题', version: 'v1', turns: [turn], tables: [] }),
  })
  assert.equal(ui.opened[0][1], 'old')
  assert.deepEqual(ui.calls, [['config']])
  assert.match(ui.content(), /上次问题/)
  assert.equal(ui.el('输入问题').props.modelValue, '还没发')
  assert.equal(ui.el('附带方言').props.modelValue, false)
  await ui.click('发送')
  assert.equal(ui.request().threadId, 'old')
  assert.equal(ui.request().version, 'v1')
})

test('oversized user text cannot send and no selection cannot explain', async t => {
  const ui = await assistant(t)
  await ui.change('输入问题', '中'.repeat(1366))
  assert.ok(ui.button('发送').props.disabled)
  await ui.button('发送').props.onClick()
  assert.equal(ui.sends(), 0)
  await ui.click('选择场景')
  await ui.click('解读执行计划')
  assert.ok(!ui.button('发送').props.disabled)
  await ui.change('输入问题', 'x'.repeat(16385))
  assert.ok(ui.button('发送').props.disabled)
  await ui.change('输入问题', '说明')
  await ui.click('选择场景')
  await ui.click('解释 SQL')
  assert.ok(ui.button('发送').props.disabled)
  assert.match(ui.content(), /请先引用/)
})

test('slash and table completions are local, limited and keyboard selectable without sending', async t => {
  const tables = Array.from({ length: 5000 }, (_, i) => ({ ...table, name: 'example_' + i }))
  assert.equal(assistantCommands('mail@example', tables, []), undefined)
  assert.equal(assistantCommands('查询@inv', [table], []).choices[0].table, table)
  assert.equal(assistantCommands('a/b', tables, []), undefined)
  assert.equal(assistantCommands('查询 @example', tables, []).choices.length, 8)
  assert.equal(assistantCommands('@example_4999', tables, [{ table: tables[4999] }]), undefined)
  assert.equal(assistantCommands('/create_table', [], []).choices[0].action, 'create_table')
  const ui = await assistant(t)
  const key = async value => {
    ui.el('输入问题').props.onKeydown({ key: value, stopPropagation() {}, preventDefault() {} })
    await flush()
  }
  await ui.change('输入问题', '/对账')
  assert.ok(ui.el('选择 订单对账'))
  await key('ArrowDown')
  await key('Enter')
  assert.match(ui.el('输入问题').props.modelValue, /订单号/)
  assert.equal(ui.sends(), 0)
  await ui.change('输入问题', '查重 @inv')
  await key('Tab')
  assert.equal(ui.el('输入问题').props.modelValue, '查重 ')
  assert.deepEqual(ui.calls.at(-1), ['metadata', 'invoices'])
  assert.equal(ui.sends(), 0)
  await key('Enter')
  assert.equal(ui.request().input.tables[0].columns.length, 3)
  assert.equal(ui.request().input.action, 'quality')
  await ui.click('移除表 invoices')
  assert.equal(ui.el('移除表 invoices'), undefined)
  await ui.change('输入问题', '/explain')
  await key('Escape')
  assert.equal(ui.el('快捷输入'), undefined)
  assert.equal(ui.close.length, 0)
})

test('gallery filters templates and never sends a model request just for choosing a prompt', async t => {
  const ui = await assistant(t)
  await ui.click('选择场景')
  await ui.change('搜索场景', '迁移核对')
  assert.ok(ui.button('迁移核对'))
  assert.equal(ui.button('订单对账'), undefined)
  await ui.click('迁移核对')
  assert.match(ui.el('输入问题').props.modelValue, /主键差集/)
  assert.equal(ui.sends(), 0)
})

test('table lookup debounces explicit searches, ignores stale responses and never contacts the model', async t => {
  const requests = [], first = pending()
  const ui = await assistant(t, { lookup: (path, exact, scope) => {
    requests.push([path, exact, scope])
    return requests.length === 1 ? first.promise : Promise.resolve([{ ...table, name: 'sales' }])
  } })
  const settle = () => new Promise(resolve => setTimeout(resolve, 275))
  await ui.change('输入问题', '描述需求')
  await settle()
  assert.equal(requests.length, 0)
  await ui.change('输入问题', '@p')
  await ui.change('输入问题', '@products')
  await settle()
  assert.deepEqual(requests, [[['products'], false, { catalog: 'private_db', schema: 'private_schema' }]])
  await ui.change('输入问题', '@sales')
  await settle()
  assert.ok(ui.el('选择 sales'))
  first.resolve([{ ...table, name: 'products' }])
  await flush()
  assert.ok(ui.el('选择 sales'))
  assert.equal(ui.el('选择 products'), undefined)
  assert.deepEqual(ui.calls, [['config']])
  await ui.change('输入问题', '')
  ui.props.blocked = true
  await ui.click('选择表和字段')
  await ui.change('搜索表', 'sales')
  await settle()
  assert.equal(requests.length, 2)
  ui.props.blocked = false
  await nextTick()
  await settle()
  assert.equal(requests.length, 3)
  await ui.change('添加表 private_db / private_schema / sales', true)
  assert.deepEqual(ui.calls.at(-1), ['metadata', 'sales'])
  assert.equal(ui.sends(), 0)
})

test('formats headings, bold, inline code and table text safely and bounds model-controlled markup', () => {
  const blocks = assistantText('### 数据字典\n\n| 字段 | 类型 |\n| --- | :---: |\n| `id` | **BIGINT** |\n| <img> | TEXT |\n\n**备注** 参考 `id`。')
  assert.equal(blocks[0].kind, 'heading')
  assert.deepEqual(blocks[1], { kind: 'table', headers: ['字段', '类型'], rows: [['id', 'BIGINT'], ['<img>', 'TEXT']] })
  assert.equal(blocks[2].fragments[0].kind, 'strong')
  assert.equal(blocks[2].fragments[2].kind, 'code')
  const huge = '| a | b |\n| --- | --- |\n' + '| a | b |\n'.repeat(300)
  assert.equal(assistantText(huge)[0].fragments[0].text, huge)
})

test('stale conversation reload preserves a retryable draft and binds the latest version only on explicit send', async t => {
  let attempts = 0
  const previous = { at: 1, answer: 'SELECT 1', question: '上次问题', action: 'chat', sql: '', dialect: 'mysql', fields: 0, contextTurns: 0 }
  const ui = await assistant(t, {
    open: () => ({ id: 'old', title: '上次问题', version: attempts ? 'v2' : 'v1', turns: [previous], tables: [] }),
    send: () => { if (!attempts++) throw new Error('对话已更新、过期或被删除，请重新加载对话'); return 'SELECT 2' },
  })
  await ui.change('输入问题', '按月分析')
  await ui.click('发送')
  assert.equal(ui.request().version, 'v1')
  await ui.click('重新加载对话')
  assert.equal(ui.sends(), 1)
  assert.equal(ui.el('输入问题').props.modelValue, '按月分析')
  await ui.click('发送')
  assert.equal(ui.request().version, 'v2')
})

test('changing only timeout keeps the active conversation and field choices', async t => {
  const ui = await assistant(t, { save: () => ({ ...cfg, revision: 'edited', timeout: 60 }) })
  await ui.change('输入问题', '第一条')
  await ui.click('发送')
  await ui.change('输入问题', '后续问题')
  await ui.click('选择表和字段')
  await ui.change('添加表 private_db / private_schema / invoices', true)
  await ui.change('字段 invoices.status', false)
  await ui.click('返回对话')
  await ui.click('模型设置')
  await ui.change('模型超时', 60)
  await ui.click('保存到本机')
  assert.equal(ui.opened.length, 1)
  assert.match(ui.content(), /第一条/)
  assert.equal(ui.el('输入问题').props.modelValue, '后续问题')
  await ui.click('发送')
  assert.equal(ui.request().threadId, 'thread-1')
  assert.equal(ui.request().input.revision, 'edited')
  assert.deepEqual(ui.request().input.tables[0].columns.map(c => c.name), ['id','total'])
})

test('writing a follow-up during generation never queues a request, cancel keeps both drafts', async t => {
  const first = pending(), second = pending()
  let n = 0
  const ui = await assistant(t, { send: () => (++n === 1 ? first : second).promise })
  await ui.change('输入问题', '第一条')
  await ui.click('发送')
  assert.equal(ui.el('输入问题').props.modelValue, '')
  await ui.change('输入问题', '第二条')
  ui.el('输入问题').props.onKeydown({ key: 'Enter', preventDefault() {} })
  assert.equal(ui.sends(), 1)
  assert.equal(ui.request().input.question, '第一条')
  first.resolve('SELECT 1')
  await flush()
  assert.equal(ui.sends(), 1)
  assert.equal(ui.el('输入问题').props.modelValue, '第二条')
  await ui.click('发送')
  await ui.change('输入问题', '第三条')
  await ui.click('停止生成')
  assert.equal(ui.el('输入问题').props.modelValue, '第二条')
  assert.ok(ui.el('使用下一条草稿'))
  await ui.click('使用下一条草稿')
  assert.equal(ui.el('输入问题').props.modelValue, '第三条')
  second.resolve('SELECT stale')
  await flush()
  assert.equal(ui.sends(), 2)
  assert.equal(ui.el('输入问题').props.modelValue, '第三条')
})
