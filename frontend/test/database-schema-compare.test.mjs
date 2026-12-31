import assert from 'node:assert/strict'
import test from 'node:test'
import { h, nextTick, reactive } from 'vue'
import { comparisonSides, readSchema } from '../src/database/schemaSnapshot.ts'
import { compareSchemas, reviewScript } from '../src/database/schemaDiff.ts'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

function target(sessionId,engine='postgresql',table='') {
  return { profile:{ id:sessionId, name:sessionId, engine },
    connection:{ sessionId, readOnly:true, schema:sessionId, catalog:engine==='mysql' ? sessionId : 'app' },
    schema:sessionId,catalog:engine==='mysql' ? sessionId : 'app',table }
}
const sides = comparisonSides(target('src'),target('dest'))
const tableRow = t => [t,'table','heap',null,'','']
const col = (t,name,at,type='integer',value=null) => [t,name,String(at),type,'YES',value,'','','','',null,'pg_catalog']
const index = (t,name,at,c,kind='index',direction='ASC') => [t,name,String(at),kind,c,null,direction,null,'BTREE','','','']
const foreign = (t,scope,at,c,rule='CASCADE') => [t,'parent_fk',String(at),c,scope,t,c,'NO ACTION',rule,'SIMPLE','']
function model(name,scope) {
  return {
    tables:[tableRow(name)],
    columns:[col(name,'qty',2,'numeric(12,2)','0'),col(name,'id',1)],
    indexes:[index(name,name+'_pkey',2,'qty','primary'),index(name,name+'_pkey',1,'id','primary')],
    foreignKeys:[foreign(name,scope,2,'qty'),foreign(name,scope,1,'id')],
    checks:[[name,'positive','CHECK (qty > 0)','YES']],
  }
}
const page = rows => ({ rows, more:false, cursor:'',truncated:false,error:'' })
function fakeReader(model) {
  return {
    async first(_,section,tables) { return page((model[section] || []).filter(r => !tables.length || tables.includes(r[0]))) },
    async fetch() { throw new Error('unexpected fetch') },
    async release() { throw new Error('unexpected release') },
  }
}
const read = (side,model) => readSchema(side,fakeReader(model),new AbortController().signal)
const diff = async (a,b,pair=sides) => compareSchemas(await read(pair[0],a),await read(pair[1],b))

test('schema comparison requires two independent read-only sessions and matching scope kinds', () => {
  assert.throws(() => comparisonSides(target('left'),target('left')), /独立/)
  assert.throws(() => comparisonSides(target('a'),target('b','mysql')), /相同/)
  assert.throws(() => comparisonSides(target('a'),target('b','h2')), /支持/)
  assert.throws(() => comparisonSides(target('a'),target('b','postgresql','books')), /都选表/)
  const readonly = target('a')
  readonly.connection.readOnly = false
  assert.throws(() => comparisonSides(readonly,target('b')), /只读/)
  assert.throws(() => comparisonSides({...target('a'),catalog:'another'},target('b')), /选中的数据库/)
})

test('a 129-table schema uses bounded groups with composite key order independent of page splits', async () => {
  const names = Array.from({length:129},(_,i) => 't'+i)
  const data = { tables:[...names.map(tableRow),['view','v',null,null,null,null]],
    columns:names.flatMap(name => [col(name,'b',2),col(name,'a',1)]),
    indexes:names.flatMap(name => [index(name,'ix',2,'b'),index(name,'ix',1,'a')]) }
  const reader = fakeReader(data)
  const batches = []
  const first = reader.first
  let tail
  reader.first = async (side,section,tables) => {
    const res = await first(side,section,tables)
    if (section==='columns') batches.push(tables.length)
    if (section==='indexes' && res.rows.length>2) {
      tail=res.rows.slice(1)
      return {...page(res.rows.slice(0,1)),cursor:'c',more:true}
    }
    return res
  }
  reader.fetch = async (_,cursor) => { assert.equal(cursor,'c'); return page(tail) }
  const snapshot = await readSchema(sides[0],reader,new AbortController().signal)
  assert.deepEqual(batches,[64,64,1])
  assert.equal(snapshot.reserved.get('view'),'v')
  assert.deepEqual([...snapshot.tables.get('t0').columns.keys()],['a','b'])
  assert.deepEqual(snapshot.tables.get('t0').indexes.get('ix').parts.map(p=>p.column),['a','b'])
})

test('truncation, inconsistent catalogs and invalid cursor state never authorize partial scripts', async () => {
  const control = new AbortController()
  const released=[]
  const reader = { async first(){ return {...page([tableRow('t')]),truncated:true,more:true,cursor:'stale'} },
    async release(_,cursor){released.push(cursor)} }
  await assert.rejects(readSchema(sides[0],reader,control.signal),/截断/)
  assert.deepEqual(released,['stale'])
  reader.first = async () => ({...page([tableRow('t')]),more:true})
  await assert.rejects(readSchema(sides[0],reader,control.signal),/不完整/)
  const data = model('t','src')
  data.indexes.pop()
  await assert.rejects(read(sides[0],data),/不完整/)
  const unstable = fakeReader(model('t','src'))
  const first = unstable.first
  let catalogReads=0
  unstable.first = async (...args) => args[1]==='tables' && ++catalogReads===2 ? page([]) : first(...args)
  await assert.rejects(readSchema(sides[0],unstable,control.signal),/不完整/)
  await assert.rejects(read(sides[0],{tables:Array.from({length:4001},(_,i)=>tableRow(String(i)))}),/上限/)
})

test('cancel after the driver returns a live cursor releases it before any next fetch',async () => {
  const control = new AbortController()
  const closed=[]
  const reader={async first(){control.abort();return {...page([tableRow('t')]),more:true,cursor:'open'}},
    async release(_,cursor){closed.push(cursor)}}
  await assert.rejects(readSchema(sides[0],reader,control.signal),e=>e.name==='AbortError')
  assert.deepEqual(closed,['open'])
})

test('cross-schema or renamed tables match their own references and standard primary key names',async () => {
  const pair=comparisonSides(target('src','postgresql','orders'),target('dest','postgresql','orders_copy'))
  const a=model('orders','src'), b=model('orders_copy','dest')
  assert.deepEqual((await diff(a,b,pair)).differences,[])
  a.foreignKeys.forEach(row => {row[8]='RESTRICT'})
  const {differences:[entry]}=await diff(a,b,pair)
  assert.equal(entry.kind,'foreignKey')
  assert.match(entry.proposal.sql,/REFERENCES "dest"."orders_copy" \("id", "qty"\) ON UPDATE NO ACTION ON DELETE RESTRICT/)
  assert.ok(entry.proposal.sql.split('\n').every(l=>l.startsWith('-- ')))
  a.foreignKeys.forEach(row => {row[4]='external'})
  assert.equal((await diff(a,b,pair)).differences[0].proposal.kind,'manual')
})

test('detects changes in defaults, scale, nullability, generated expressions, ordered keys, CHECK and partial indexes', async () => {
  const a=model('t','src'), b=model('t','dest')
  a.columns[0][3]='numeric(11,3)'
  a.columns[0][5]='8.25'
  a.columns[0][4]='NO'
  a.columns.push(col('t','total',3))
  b.columns.push(col('t','total',3))
  a.columns[2][7]='qty * 2'
  a.indexes.forEach(r=>{r[2]=String(3-Number(r[2]))})
  a.indexes.push(index('t','ix',1,'qty','index','DESC'))
  b.indexes.push(index('t','ix',1,'qty'))
  b.indexes.at(-1)[9]='qty > 5'
  a.checks[0][2]='CHECK (qty > 3)'
  const out=await diff(a,b)
  assert.equal(out.changedTables,1)
  assert.deepEqual(out.differences.map(d=>d.kind),['column','column','primary','index','check'])
  const sql=out.differences[0].proposal.sql
  assert.match(sql,/ALTER COLUMN "qty" TYPE numeric\(11,3\)/)
  assert.match(sql,/SET DEFAULT 8.25/)
  assert.match(sql,/SET NOT NULL/)
  assert.equal(out.differences[1].proposal.kind,'manual')
  assert.match(out.differences[2].proposal.sql,/PRIMARY KEY \("qty", "id"\)/)
  assert.match(out.differences[3].target,/过滤条件 qty > 5/)
  assert.equal(out.differences.at(-1).proposal.kind,'manual')
  assert.ok(reviewScript(out.differences).split('\n').filter(Boolean).every(line=>line.startsWith('-- ')))
})

test('new tables and columns use qualified target names, preserve quotes and keep dangerous operations commented', async () => {
  const a=model('New"Table','src')
  a.indexes.push(index('New"Table','ix',1,'qty'))
  a.tables.push(tableRow('old'))
  a.columns.push(col('old','id',1),col('old','new field',2,'character varying(8)',"'a''b'::character varying"))
  const b={tables:[tableRow('old'),tableRow('orphan')],columns:[col('old','id',1),col('old','removed',2),col('orphan','id',1)]}
  const {differences}=await diff(a,b)
  const sql=reviewScript(differences)
  assert.match(sql,/CREATE TABLE "dest"."New""Table"/)
  assert.match(sql,/CREATE INDEX "ix" ON "dest"."New""Table" \("qty"\)/)
  assert.match(sql,/ALTER TABLE "dest"."old" ADD COLUMN "new field" character varying\(8\) DEFAULT 'a''b'::character varying;/)
  assert.match(sql,/-- ALTER TABLE "dest"."old" DROP COLUMN "removed";/)
  assert.match(sql,/-- DROP TABLE "dest"."orphan";/)
  assert.ok(sql.indexOf('CREATE TABLE')<sql.indexOf('CREATE INDEX'))
  assert.doesNotMatch(sql,/^DROP /m)
})

test('untrusted expressions, newline identifiers, view collisions and names differing only by case are manual',async () => {
  const a=model('x','src')
  a.columns[0][5]='0; DROP TABLE unrelated;'
  const result=await diff(a,{})
  assert.ok(result.differences.every(d=>d.proposal.kind==='manual'))
  assert.doesNotMatch(reviewScript(result.differences),/DROP TABLE unrelated/)
  const bad='a\nDELETE FROM leaked'
  const script=reviewScript((await diff(model(bad,'src'),{})).differences)
  assert.ok(script.split('\n').filter(Boolean).every(l=>l.startsWith('-- ')))
  const conflict=await diff(a,{tables:[['x','v',null,null,null,null]]})
  assert.equal(conflict.differences[0].proposal.kind,'manual')
  const pair=comparisonSides(target('src','mysql'),target('dest','mysql'))
  assert.ok((await diff(model('book','src'),model('Book','dest'),pair)).differences
    .filter(row=>row.kind==='table').every(row=>row.proposal.kind==='manual'))
})

test('MySQL retains unsigned auto-increment, charset, comments, literal defaults, index prefixes and column order', async () => {
  const pair=comparisonSides(target('src','mysql'),target('dest','mysql'))
  const a={tables:[['books','table','InnoDB','utf8mb4_bin',"author's",'']],
    columns:[['books','id','1','int unsigned','NO',null,'auto_increment','',null,'',null,null],
      ['books','title','2','varchar(60)','YES',"Joe's",'','','utf8mb4_bin','书名','utf8mb4',null]],
    indexes:[index('books','PRIMARY',1,'id','primary'),index('books','ix',1,'title','index','DESC')]}
  a.indexes[1][7]='12'
  const q=String.fromCharCode(96)
  const sql=reviewScript((await diff(a,{},pair)).differences).replaceAll(q,'')
  assert.match(sql,/CREATE TABLE dest.books/)
  assert.match(sql,/id int unsigned NOT NULL auto_increment/)
  assert.match(sql,/CHARACTER SET utf8mb4 COLLATE utf8mb4_bin DEFAULT 'Joe''s' COMMENT '书名'/)
  assert.match(sql,/PRIMARY KEY \(id\)/)
  assert.match(sql,/title\(12\) DESC/)
  assert.match(sql,/ENGINE=InnoDB COLLATE=utf8mb4_bin COMMENT='author''s'/)
  const b=structuredClone(a)
  b.columns.pop()
  b.indexes.pop()
  const added=reviewScript((await diff(a,b,pair)).differences).replaceAll(q,'')
  assert.match(added,/ADD COLUMN title .* AFTER id;/)
})

async function mount(t,first) {
  const props=reactive({ source:target('src'),target:target('dest') })
  const busy=[], copied=[], cancelled=[], released=[]
  globalThis.schemaTest={
    async DatabaseSchemaPage(id, catalog, schema, section, names) {return first(id,section,names)},
    async run(id,req){assert.equal(req.action,'release');released.push([id,req.cursor])},
    async cancel(id){cancelled.push(id)},
    async copy(value){copied.push(value)},
  }
  const Component=await databaseComponent(t,'SchemaCompare',{
    '../studio':'export const api=globalThis.schemaTest, copyText=api.copy, errorText=e=>e.message, useStudio=()=>({tell(){}})',
    './api':'export const db=globalThis.schemaTest',
  })
  const ui=mountClient(t,()=>h(Component,{...props,onBusy:v=>busy.push(v)}))
  t.after(()=>{delete globalThis.schemaTest})
  const button=label=>ui.all().find(node=>node.props['aria-label']===label)
  const start=()=>button('开始结构对比').props.onClick()
  return {...ui,props,busy,copied,cancelled,released,button,start}
}

test('comparison UI only reads metadata, paginates differences, copies on request and clears stale results', async t => {
  const names=Array.from({length:42},(_,i)=>'T'+i)
  const ui=await mount(t, async (id,section)=>page(id==='dest'?[]:
    section==='tables'?names.map(tableRow):section==='columns'?names.map(n=>col(n,'id',1)):[]))
  await ui.start()
  await nextTick()
  assert.deepEqual(ui.busy,[true,false])
  assert.equal(ui.copied.length,0)
  assert.equal(ui.find('difference-list').children.length,40)
  ui.button('下一页结构差异').props.onClick()
  await nextTick()
  assert.equal(ui.find('difference-list').children.length,2)
  await ui.button('复制当前审核草案').props.onClick()
  assert.match(ui.copied[0],/CREATE TABLE "dest"/)
  ui.props.target.schema='other'
  await nextTick()
  assert.equal(ui.find('difference-list'),undefined)
  assert.equal(ui.button('复制全部审核草案'),undefined)
})

test('cancel waits for both outstanding replies, releases cursors and suppresses late comparison results', async t => {
  const requests=[]
  const ui=await mount(t,(id)=>new Promise(resolve=>requests.push(()=>resolve({...page([tableRow('books')]),cursor:id+'-cursor',more:true}))))
  const done=ui.start()
  await nextTick()
  assert.equal(requests.length,2)
  ui.button('取消结构对比').props.onClick()
  assert.deepEqual(ui.cancelled,['src','dest'])
  assert.deepEqual(ui.busy,[true])
  requests.forEach(reply=>reply())
  await done
  await nextTick()
  assert.deepEqual(ui.released,[['src','src-cursor'],['dest','dest-cursor']])
  assert.deepEqual(ui.busy,[true,false])
  assert.equal(ui.find('difference-list'),undefined)
  assert.equal(ui.role('alert').length,0)
})

test('nullable empty Wails results are valid, while missing rows or a driver error fail closed', async t => {
  let state='empty'
  const ui=await mount(t,async (id,section)=>{
    if (id==='src' && section==='tables') return page([tableRow('items')])
    if (id==='src' && section==='columns') {
      if (state==='broken') return page([null])
      if (state==='error') return {...page(null),error:'metadata denied'}
      return page([col('items','id',1)])
    }
    return page(null)
  })
  await ui.start()
  await nextTick()
  assert.ok(ui.button('复制全部审核草案'))
  for (state of ['broken','error']) {
    await ui.start()
    await nextTick()
    assert.equal(ui.role('alert').length,1)
    assert.equal(ui.button('复制全部审核草案'),undefined)
  }
})

test('a replaced side during a scan cancels the old sessions and permanently invalidates their results',async t=>{
  const releases=[]
  const ui=await mount(t,()=>new Promise(resolve=>releases.push(resolve)))
  const done=ui.start()
  ui.props.target=target('newer')
  await nextTick()
  assert.deepEqual(ui.cancelled,['src','dest'])
  releases.forEach(resolve=>resolve(page([])))
  await done
  await nextTick()
  assert.equal(ui.find('difference-list'),undefined)
  assert.equal(ui.button('复制全部审核草案'),undefined)
  assert.deepEqual(ui.busy,[true,false])
})
