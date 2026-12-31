import assert from 'node:assert/strict'
import test from 'node:test'
import { GridDraft, gridClipboard } from '../src/database/gridDraft.ts'
import { copyRange, gridLayout } from '../src/database/grid.ts'

const columns = [
  { name: 'id', type: 'BIGINT', primaryKey: true, autoIncrement: true },
  { name: 'title', type: 'VARCHAR', nullable: true },
  { name: 'qty', type: 'INTEGER', nullable: true },
  { name: 'calculated', type: 'VARCHAR', generated: true },
]
const rows = [['1','a','2','b'],['2','c',null,'d'],['3','e','4','f']]
const table = { catalog: 'test', schema: '', name: 'order details', type: 'TABLE' }
const source = { sessionId: 's', engine: 'mysql', table, columns, result: { columns, rows }, inTransaction: false }
const value = text => ({ kind: 'value', text })

test('Excel TSV accepts quoted newlines, quotes, blank cells and Work Studio clipboard escapes', () => {
  assert.deepEqual(gridClipboard('"one\t1"\t"two\r\nlines"\t""\r\n"say ""hi"""\t\\N\t\\\\N\r\n'),
    [['one\t1','two\r\nlines',''],['say "hi"', null,'\\N']])
  assert.deepEqual(gridClipboard('a\t\r\n\t\r\n'),[['a',''],['','']])
  assert.deepEqual(gridClipboard('x\n\nz\n'),[['x'],[''],['z']])
  assert.deepEqual(gridClipboard('NULL\t"\\N"'),[['NULL','\\N']])
  const copied = [[null,'a\nb','\\N',''], ['💡房',' 12\t ', '"', '\\test']]
  const layout = gridLayout(columns, [], new Set(), -1)
  const text = copyRange(copied, layout.fields, {top:0,bottom:1,left:0,right:3},'value')
  assert.deepEqual(gridClipboard(text), copied)
  assert.throws(() => gridClipboard('one\ttwo\nthree\n'),/列数/)
  assert.throws(() => gridClipboard('"open'),/引号/)
  assert.throws(() => gridClipboard('"closed"x'),/引号/)
  assert.throws(() => gridClipboard('x\n'.repeat(1001)),/1000/)
  assert.throws(() => gridClipboard('x'.repeat(2800 * 1024 + 1)),/过大/)
})

test('staging is atomic, original rows remain unchanged and undo is per user action', () => {
  const d = new GridDraft(source)
  const original = structuredClone(rows)
  d.paste(0,[1,2],'new\t10\nsecond\t11\n')
  assert.deepEqual(d.current.rows.slice(0,2), [['1','new','10','b'], ['2','second','11','d']])
  const first = d.current
  assert.equal(first.rows[2],rows[2])
  assert.throws(() => d.paste(0,[1,2],'a\t2\nb\tinvalid'),/第 2 行.*qty/)
  assert.throws(() => d.paste(1,[1,2],'1\n2\n3'),/超出本页/)
  assert.throws(() => d.paste(0,[1],'1\t2'),/可见列/)
  assert.throws(() => d.fill([0],0,value('7')),/主键/)
  assert.throws(() => d.fill([0],3,value('abc')),/生成列/)
  assert.equal(d.current,first)
  d.fill([0,2],1,{kind:'null',text:''})
  assert.deepEqual(d.current.rows.map(r=>r[1]),[null,'second',null])
  d.undo()
  assert.equal(d.current,first)
  d.redo()
  assert.deepEqual(d.current.rows.map(r=>r[1]),[null,'second',null])
  d.undo()
  d.remove([1])
  assert.equal(d.canRedo,false)
  assert.equal(d.current.changes.get(1).mode,'delete')
  assert.throws(() => d.fill([1],1,value('x')),/已标记删除/)
  d.undo()
  d.undo()
  assert.equal(d.current.changes.size,0)
  assert.deepEqual(rows,original)
  assert.throws(() => d.plan(),/没有待提交/)
})

test('large TSV detaches only changed strings and preserves Unicode, quoting, undo and redo', t => {
  const text = '\uFEFF💡汉字 e\u0301 "quoted"\r\nline\tend'
  const escaped = '"' + text.replaceAll('"', '""') + '"'
  const long = ' unchanged '.repeat(4096)
  const columns = [source.columns[0], ...['a','b','c'].map(name => ({name,type:'VARCHAR',nullable:true}))]
  const rows = [['1','before',long,'old'],['2','keep',long,null]]
  const d = new GridDraft({...source, columns, result:{columns,rows}})
  const copy = t.mock.method(globalThis,'structuredClone')
  d.paste(0,[1,2,3],escaped+'\t'+long+'\t🧭\nkeep\t'+long+'\t\\N')
  assert.equal(copy.mock.calls.length,1)
  assert.deepEqual(copy.mock.calls[0].arguments[0],[text,'🧭'])
  assert.deepEqual(d.current.rows[0],['1',text,long,'🧭'])
  assert.equal(d.current.rows[1],rows[1])
  d.undo()
  assert.equal(d.current.rows,rows)
  d.redo()
  assert.deepEqual(d.plan().request.edits[0].rows[0].slice(0,2),[text,'🧭'])
  d.paste(0,[1],'small')
  assert.equal(copy.mock.calls.length,1,'a small paste does not need a clone')
  d.fill([0],1,{kind:'null',text:long})
  assert.equal(d.current.changes.get(0).fields[1].text,'','unused text must not stay in the undo stack')
})

test('mixed edits reuse adjacent statement shapes and guard exact original values, never interpolate clipboard text', () => {
  const result = { columns, rows:[rows[0], ['2','c','4','d'], rows[2]] }
  const d = new GridDraft({ ...source, result, inTransaction:true })
  const untrusted = "x' OR 1=1 --"
  d.fill([0,1],1,value(untrusted))
  d.remove([2])
  d.paste(0,[1,2],'one\t1\ntwo\t2',true)
  const { request, entries } = d.plan()
  assert.equal(request.action,'editRows')
  assert.equal(request.expectTransaction,true)
  assert.equal(request.table,table.name)
  assert.deepEqual(entries.map(e => e.row),[0,1,2,3,4])
  assert.equal(request.edits.length,3)
  const [update,remove,add] = request.edits
  assert.match(update.sql,/^UPDATE .test.\..order details. SET title = \? WHERE id = \?/)
  assert.ok(!update.sql.includes(untrusted))
  assert.deepEqual(update.rows, [[untrusted,'1','a','2','b'],[untrusted,'2','c','4','d']])
  assert.match(remove.sql,/^DELETE FROM .test.\..order details. WHERE /)
  assert.deepEqual(remove.rows,[rows[2]])
  assert.match(add.sql,/^INSERT INTO .test.\..order details. \(title, qty\) VALUES \(\?, \?\)/)
  assert.deepEqual(add.rows,[['one','1'],['two','2']])
  d.remove([3])
  assert.equal(d.current.rows.length,4)
  assert.deepEqual(d.plan().request.edits.at(-1).rows,[['two','2']])
  assert.equal(request.edits.at(-1).rows.length,2, 'preview is immutable')
  d.remove([3])
  assert.equal(d.current.rows.length,3)
})

test('new rows, default and NULL values are distinct, and the original key remains protected', () => {
  const d = new GridDraft(source)
  d.add()
  assert.equal(d.current.changes.get(3).fields[0].kind,'default')
  d.fill([3],1,value(''))
  d.fill([0],1,{kind:'default',text:''})
  d.fill([1],1,{kind:'null',text:''})
  const { edits } = d.plan().request
  assert.match(edits[0].sql,/SET title = DEFAULT/)
  assert.equal(edits[1].rows[0][0],null)
  assert.equal(edits[2].rows[0][0],'')
  d.fill([0],1,value('a'))
  assert.ok(!d.current.changes.has(0))
  const sqlite = new GridDraft({...source,engine:'sqlite'})
  assert.throws(() => sqlite.fill([0],1,{kind:'default',text:''}),/SQLite/)
})

test('column identities survive metadata reordering and case folding; unsafe pages are rejected', () => {
  const d = new GridDraft({ ...source, columns:[...columns].reverse(), result:{ rows,
    columns: columns.map(c => ({...c,name:c.name.toUpperCase()})) } })
  d.fill([0],2,value('18'))
  assert.deepEqual(d.plan().request.edits[0].rows[0],['18','1','a','2','b'])
  const unsafe = opts => new GridDraft({...source,...opts})
  assert.throws(() => unsafe({table:{...table,type:'VIEW'}}),/基础表/)
  assert.throws(() => unsafe({engine:'doris'}),/事务/)
  assert.throws(() => unsafe({engine:'trino'}),/事务/)
  assert.throws(() => unsafe({result:{...source.result,readOnly:true}}),/只读/)
  assert.throws(() => unsafe({result:{...source.result,truncated:true}}),/截断/)
  assert.throws(() => unsafe({columns:columns.map(c => ({...c,primaryKey:false}))}),/主键/)
  assert.throws(() => unsafe({columns:columns.slice(0,2)}),/不一致/)
  assert.throws(() => unsafe({result:{rows,columns:[columns[0],columns[1],columns[2],columns[2]]}}),/匹配/)
  assert.throws(() => unsafe({result:{columns,rows:[[null,'a','2','b']]}}).fill([0],1,value('x')),/主键包含 NULL/)
  const dup = unsafe({result:{columns,rows:[rows[0],rows[0]]}})
  dup.remove([0,1])
  assert.throws(() => dup.plan(),/重复主键/)
})

test('1000-row changes stay grouped and oversized edits fail before dispatch', () => {
  const rows = Array.from({length:1000},(_,i) => [String(i),'unchanged','0','meta'])
  const indexes = rows.map((_,i) => i)
  const d = new GridDraft({...source,result:{columns,rows}})
  d.fill(indexes,1,value('ok'))
  const { request } = d.plan()
  assert.equal(request.edits.length,1)
  assert.equal(request.edits[0].rows.length,1000)
  assert.throws(() => d.add(), /过大/)
  assert.throws(() => d.fill(indexes,1,value('x'.repeat(3000))), /过大/)
  d.fill(indexes,1,value('世'.repeat(1200)))
  assert.throws(() => d.plan(), /过大/)
  d.undo()
  assert.equal(d.current.rows[0][1],'ok')
})
