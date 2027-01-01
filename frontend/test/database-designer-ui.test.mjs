import assert from 'node:assert/strict'
import test from 'node:test'
import { h, nextTick, reactive } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const text = node => [node.text ?? '', ...node.childNodes.map(text)].join('').trim()

async function designer(t, engine, catalog = '', schema = '', copy) {
  const copied = [], opened = []
  const props = reactive({ engine, catalog, schema })
  globalThis.designerCopy = async sql => { copied.push(sql); return copy?.() }
  t.after(() => { delete globalThis.designerCopy })
  const Designer = await databaseComponent(t, 'TableDesigner', {
    '../studio': 'export const copyText = globalThis.designerCopy, errorText = String',
  })
  const ui = mountClient(t, () => h(Designer, { ...props, onSql: sql => opened.push(sql) }), app => {
    app.component('ElDialog', (_, { slots }) => h('dialog', [slots.default(), slots.footer()]))
  })
  const label = name => ui.all().find(n => n.props['aria-label'] === name)
  const button = name => label(name) ?? ui.all().find(n => n.type === 'button' && text(n) === name)
  const click = async name => {
    const target = button(name)
    assert.ok(target && !target.props.disabled, 'enabled button ' + name)
    await target.props.onClick()
    await nextTick()
  }
  const input = async (name, value) => {
    const target = label(name)
    assert.ok(target && !target.props.disabled, 'enabled field ' + name)
    target.value = value
    target.props['onUpdate:modelValue'](value)
    await nextTick()
  }
  return {
    props, copied, opened, button, label, click, input,
    preview: () => text(label('DDL 预览')),
    content: () => text(ui.all()[0]),
  }
}

test('字段备注跟随复制与上下移动，预览、复制 SQL 和转到查询编辑器使用同一完整脚本', async t => {
  const ui = await designer(t, 'postgresql', '', 'app')
  assert.ok(ui.button('复制 SQL').props.disabled && ui.button('转到查询编辑器').props.disabled)
  await ui.input('表名', 'invoices')
  assert.doesNotMatch(ui.content(), /运行脚本/)
  await ui.input('第 1 列备注', "客户's id")
  await ui.click('复制第 1 列设置')
  assert.equal(ui.label('第 2 列备注').props.modelValue, "客户's id")
  assert.ok(ui.button('转到查询编辑器').props.disabled)
  await ui.input('第 2 列字段名', 'amount')
  await ui.input('第 2 列备注', '订单金额')
  await ui.click('上移第 2 列')
  assert.equal(ui.label('第 1 列备注').props.modelValue, '订单金额')
  assert.equal(ui.label('第 2 列备注').props.modelValue, "客户's id")
  const ddl = ui.preview()
  assert.match(ddl, /^CREATE TABLE app\.invoices \(\s+amount BIGINT/)
  assert.ok(ddl.endsWith("COMMENT ON COLUMN app.invoices.amount IS '订单金额';\nCOMMENT ON COLUMN app.invoices.id IS '客户''s id';"))
  assert.match(ui.content(), /运行脚本/)
  await ui.click('复制 SQL')
  assert.deepEqual(ui.copied, [ddl])
  assert.deepEqual(ui.opened, [])
  await ui.click('转到查询编辑器')
  assert.deepEqual(ui.opened, [ddl])
})

test('更改备注后，旧 SQL 的复制结果不会覆盖当前预览的提示', async t => {
  const requests = []
  const ui = await designer(t, 'mysql', 'sales', '', () => {
    const pending = Promise.withResolvers()
    requests.push(pending)
    return pending.promise
  })
  await ui.input('表名', 'invoices')
  await ui.input('第 1 列备注', '原始编号')
  const first = ui.click('复制 SQL')
  await ui.input('第 1 列备注', '修改编号')
  requests[0].resolve()
  await first
  assert.match(ui.copied[0], /COMMENT '原始编号'/)
  assert.match(ui.preview(), /COMMENT '修改编号'/)
  assert.ok(ui.button('复制 SQL'))
  const second = ui.click('复制 SQL')
  await ui.input('第 1 列备注', '最终编号')
  requests[1].reject(new Error('旧复制失败'))
  await second
  assert.match(ui.preview(), /COMMENT '最终编号'/)
  assert.doesNotMatch(ui.content(), /旧复制失败|已复制/)
})

test('SelectDB 按 Doris 模板生成行内备注，切换到 SQL Server 后核对架构与扩展属性', async t => {
  const ui = await designer(t, 'selectdb', 'sales')
  await ui.input('表名', 'invoices')
  await ui.input('第 1 列备注', '发票编号')
  assert.match(ui.preview(), /id BIGINT NOT NULL COMMENT '发票编号'/)
  assert.match(ui.preview(), /UNIQUE KEY \(id\)\nDISTRIBUTED BY HASH \(id\)/)
  assert.doesNotMatch(ui.content(), /运行脚本/)
  ui.props.engine = 'sqlserver'
  await nextTick()
  assert.equal(ui.label('第 1 列备注').props.modelValue, '')
  await ui.input('表名', 'invoices')
  await ui.input('第 1 列备注', '发票编号')
  assert.match(ui.content(), /请先选择 SQL Server 表架构/)
  assert.ok(ui.button('复制 SQL').props.disabled && ui.button('转到查询编辑器').props.disabled)
  ui.props.schema = 'dbo'
  await nextTick()
  assert.match(ui.preview(), /EXEC sales\.sys\.sp_addextendedproperty .*@value=N'发票编号'/)
  assert.match(ui.preview(), /@level2name=N'id';$/)
  assert.match(ui.content(), /运行脚本/)
})

test('TDengine 预置时间戳和数据列，添加字段不覆盖预置列，文本备注明确提示存储范围', async t => {
  const ui = await designer(t, 'tdengine', 'metrics')
  await ui.input('表名', 'events_log')
  assert.match(ui.preview(), /ts TIMESTAMP,\s+reading DOUBLE/)
  assert.ok(ui.label('第 1 列允许空值').props.disabled && ui.label('第 2 列主键').props.disabled)
  await ui.input('第 2 列备注', '传感器读数')
  await ui.click('添加字段')
  assert.deepEqual([1, 2, 3].map(i => ui.label('第 ' + i + ' 列字段名').props['data-field']), [1, 2, 3])
  await ui.input('第 3 列字段名', 'area')
  assert.equal(ui.label('第 3 列备注').props.modelValue, '')
  assert.match(ui.preview(), /reading DOUBLE \/\* 传感器读数 \*\/,\s+area VARCHAR/)
  assert.match(ui.content(), /不写入字段元数据/)
  await ui.click('上移第 2 列')
  assert.match(ui.content(), /首列必须是 TIMESTAMP/)
  assert.ok(ui.button('转到查询编辑器').props.disabled)
})
