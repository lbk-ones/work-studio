import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { graphData, graphName, graphLimit } from '../src/database/graph.ts'

const typed = ($type, _value) => ({ $type, _value })
const str = s => typed('String',s)
const int = i => typed('Integer', i)
const data = values => ({
  rows: [values.map(v=>JSON.stringify(v))],
  columns: values.map((_,i)=>({name:'c'+i})),
})
const node = id=>typed('Node',{
  _element_id:'n:'+id, _labels:['User','Guest'],
  _properties:{ name:str('Name'+id), code:int('9223372036854775807') },
})
const link = (id,from,to)=>typed('Relationship',{
  _element_id:'r:'+id, _start_node_element_id:'n:'+from, _end_node_element_id:'n:'+to,
  _type:'LIKES', _properties:{ weight:typed('Float','0.45') },
})

test('typed Neo4j paths keep element IDs and direction, deduplicate and resolve endpoint placeholders', () => {
  const result=data([link(1,2,1),typed('Path',[node(1),link(1,2,1),node(2)]),node(1),link(2,2,3)])
  const {scene,rows}=graphData(result)
  assert.equal(scene.nodes.length,3)
  assert.equal(scene.edges.length,2)
  assert.equal(scene.nodes[0].caption,'Name2')
  assert.equal(scene.nodes[0].properties[1][1],'9223372036854775807')
  assert.deepEqual(scene.edges.map(x=>[x.source,x.target]),[['n:2','n:1'],['n:2','n:3']])
  assert.ok(scene.nodes[2].placeholder)
  assert.equal(scene.clipped,false)
  assert.match(rows[0][1],/Name1.*LIKES.*Name2/)
  assert.deepEqual(graphData(result).scene, scene)
})

test('parallel and self relationships have distinct finite SVG paths', () => {
  const result=data([node(1),node(2),link(1,1,2),link(2,2,1),link(3,1,2),link(4,1,1),link(5,1,1)])
  const { scene }=graphData(result)
  assert.equal(new Set(scene.edges.map(x=>x.path)).size,5)
  for (const x of [...scene.nodes,...scene.edges]) {
    assert.ok(Number.isFinite(x.x) && Number.isFinite(x.y))
    if (x.path) assert.doesNotMatch(x.path,/NaN|Infinity/)
  }
  assert.deepEqual(graphData({rows:[],columns:[]}).scene,{nodes:[],edges:[],clipped:false})
})

test('typed scalars, mixed lists and maps preserve nulls and integer precision, with malformed results rejected', () => {
  const val=typed('Map',{ raw:typed('Null',null), bool:typed('Boolean',false), items:typed('List',[str('<img>'),int('-9223372036854775808')]) })
  assert.equal(graphData(data([val])).rows[0][0],'{raw: NULL, bool: false, items: [<img>, -9223372036854775808]}')
  assert.equal(graphName(JSON.stringify(str('a:b'))),'a:b')
  assert.throws(()=>graphName(JSON.stringify(int('12'))))
  assert.throws(()=>graphData({columns:[],rows:[[null]]}),/列数/)
  assert.throws(()=>graphData(data([{name:'untyped'}])),/类型/)
  assert.throws(()=>graphData(data([typed('Node',{_properties:{}})])),/标识/)
  assert.throws(()=>graphData(data([typed('Relationship',{_properties:{},_element_id:'r'})])),/方向/)
})

test('graph memory and layout limits cover dense results, deep values and high-degree nodes', () => {
  const values=[...Array.from({length:graphLimit.nodes+15},(_,i)=>node(i)),
    ...Array.from({length:graphLimit.edges+50},(_,i)=>link(i,i%100,(i*19+1)%100))]
  const scene = graphData(data([typed('List',values)])).scene
  assert.equal(scene.nodes.length,graphLimit.nodes)
  assert.equal(scene.edges.length,graphLimit.edges)
  assert.ok(scene.clipped)
  for (const edge of scene.edges) assert.ok(!edge.path.includes('NaN'))
  let val=str('deep')
  for (let i=0;i<20;i++) val=typed('List',[val])
  assert.equal(graphData(data([val])).scene.clipped,true)
  assert.equal(graphData(data([typed('List',Array(graphLimit.values+1).fill(int('1')))])).scene.clipped,true)
  const large = node(0)
  large._value._properties=Object.fromEntries(Array.from({length:300},(_,i)=>['p'+i,int('3')]))
  const limit=graphData(data([large])).scene
  assert.equal(limit.nodes[0].properties.length,graphLimit.properties)
  assert.equal(limit.clipped,true)
})

async function mount(t, options={}) {
  for (const name of ['Document','ShadowRoot']) if (!(name in globalThis)) {
    globalThis[name] = class {}
    t.after(()=>{delete globalThis[name]})
  }
  const props=ref({profile:{id:'one',engine:'neo4j',database:'neo4j'},active:true,
    connection:{sessionId:'db1',readOnly:true,product:'Neo4j'},...options})
  const calls=[],cancels=[],busy=[],events=[]
  const db=globalThis.graphTestDB={
    async cancel(id) { cancels.push(id) },
    async run(id,q) {
      calls.push({id,...q})
      const value = q.sql==='labels'?str('User'):q.sql==='relationships'?str('LIKES'):
        q.sql==='indexes'?str('my-index'):q.sql==='cypher'&&q.offset?int('42'):
        q.sql==='nodes'? node(1) : typed('Path',[node(1),link(1,1,2),node(2)])
      return {sessionId:id,readOnly:true,elapsedMs:9,more:q.sql==='cypher' && !q.offset,...data([value])}
    },
  }
  t.after(()=>{delete globalThis.graphTestDB})
  const View=await databaseComponent(t,'GraphWorkspace',{
    '../studio':'export const errorText=e=>e.message',
    './api':'export const db=globalThis.graphTestDB',
  })
  const ui=mountClient(t,()=>h(View,{...props.value,onBusy:v=>busy.push(v),onDisconnect:()=>events.push('disconnect'),onReconnect:()=>events.push('reconnect')}))
  const text=el=>ui.all(el).map(x=>x.text).join('').trim()
  const by=label=>ui.all().find(n=>n.props['aria-label']===label || n.type==='button' && text(n)===label)
  async function click(label) {
    const button=by(label)
    assert.ok(button,'missing '+label)
    assert.ok(!button.props.disabled,'disabled '+label)
    button.props.onClick()
    await settle()
  }
  const input=async v=>{by('Cypher 只读查询').props['onUpdate:modelValue'](v);await settle()}
  await settle()
  return {props,calls,cancels,busy,events,db,ui,text,by,click,input}
}

test('graph workspace makes no implicit data query, walks a single hop and restores the prior snapshot locally',async t=>{
  const u=await mount(t)
  assert.deepEqual(u.calls.map(q=>q.sql),['labels'])
  await u.click('User')
  assert.equal(u.calls.at(-1).table,'User')
  assert.equal(u.calls.at(-1).sql,'nodes')
  assert.ok(u.by('节点 Name1'))
  assert.ok(!u.by('节点 Name2'))
  await u.click('查看相邻节点')
  assert.equal(u.calls.at(-1).sql,'neighbors')
  assert.equal(u.calls.at(-1).table,'n:1')
  assert.ok(u.by('关系 LIKES'))
  assert.ok(u.by('节点 Name2'))
  await u.click('原结果')
  assert.equal(u.calls.length,3)
  assert.ok(!u.by('节点 Name2'))
  await u.click('关系类型')
  await u.click('LIKES')
  assert.equal(u.calls.at(-1).sql,'edges')
  await u.click('表格')
  assert.match(u.text(),/9223372036854775807/)
  await u.click('索引')
  assert.match(u.text(),/my-index/)
  assert.ok(u.calls.every(q=>q.action==='nativeRead'&&q.timeout===12))
})

test('Cypher is transient, edited queries cannot advance old results, bounded paging preserves the old query limit',async t=>{
  const u=await mount(t)
  const statement='MATCH (a) RETURN a ORDER BY a.number'
  await u.input(statement)
  await u.click('运行查询')
  assert.equal(u.calls.at(-1).sql,'cypher')
  assert.deepEqual(u.calls.at(-1).params,[statement])
  await u.input(statement+' LIMIT 1')
  assert.ok(u.by('图结果下一页').props.disabled)
  await u.input(statement)
  u.by('下一次查询每页条数').props['onUpdate:modelValue'](100)
  await u.click('图结果下一页')
  assert.equal(u.calls.at(-1).offset,25)
  assert.equal(u.calls.at(-1).limit,25)
  assert.ok(u.by('图结果下一页').props.disabled)
  assert.match(u.text(),/42/)
  await u.click('图结果上一页')
  assert.equal(u.calls.at(-1).offset,0)
  await u.click('运行查询')
  assert.equal(u.calls.at(-1).limit,100)
})

test('cancel, tab deactivation, read-only and expired session guards discard stale requests and never auto-run Cypher',async t=>{
  const u=await mount(t,{active:false})
  assert.equal(u.calls.length,0)
  const run=u.db.run
  let done
  u.db.run=async(id,q)=>{const res=await run(id,q);return new Promise(resolve=>{done=()=>resolve(res)})}
  u.props.value.active=true
  await settle()
  await u.click('停止')
  done()
  await settle()
  assert.deepEqual(u.cancels,['db1'])
  assert.equal(u.calls.length,1)
  assert.ok(!u.by('User'))
  await u.click('运行查询')
  u.props.value.active=false
  await settle()
  assert.deepEqual(u.cancels,['db1','db1'])
  done()
  await settle()
  u.db.run=run
  u.props.value.connection={sessionId:'db2',readOnly:false}
  u.props.value.active=true
  await settle()
  assert.equal(u.calls.length,2)
  u.props.value.connection.readOnly=true
  await settle()
  assert.deepEqual(u.calls.map(q=>q.sql),['labels','cypher','labels'])
  assert.ok(!u.by('节点 Name1'))
  assert.ok(u.by('User'))
  u.props.value.expired=true
  await settle()
  await u.click('重新连接')
  assert.deepEqual(u.events,['reconnect'])
  assert.deepEqual(u.busy,[true,false,true,false,true,false])
})

test('incomplete or cross-session responses never replace an existing successful result',async t=>{
  const u=await mount(t)
  await u.click('User')
  const run=u.db.run
  for (const override of [{readOnly:false},{inTransaction:true},{sessionId:'other'},{cursor:'wrong'},{lost:true},{truncated:true}]) {
    u.db.run=async(id,q)=>({...await run(id,q),...override})
    await u.click('运行查询')
    assert.ok(u.by('节点 Name1'))
    assert.ok(!u.by('节点 Name2'))
    assert.match(u.text(),/上次成功/)
  }
})
