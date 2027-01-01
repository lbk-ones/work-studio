import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const page = (cols, rows, more = false) => ({ columns: cols.map(name => ({ name })), rows, more, elapsedMs: 12 })
const schema = milvus => page(['类型', '字段名', '数据类型', '维数', '度量', '索引', '说明'], [
  ['dense', milvus ? 'embedding' : '', 'FloatVector', '4', 'COSINE', milvus ? 'idx_vec' : 'HNSW', null],
  ['sparse', 'tokens', 'SparseVector', null, null, null, null],
])
const points = (n, start = 0, more = false) => page(['ID','分数','元数据'], Array.from({length:n},(_,i) => [String(i+start),'0.9','{"tag":"blue"}']),more)
function deferred() {
  let resolve
  const promise = new Promise(r => { resolve=r })
  return { promise, resolve }
}

async function setup(t, engine = 'qdrant', params = {}) {
  for (const type of ['Document', 'ShadowRoot']) {
    if (type in globalThis) continue
    globalThis[type] = class {}
    t.after(() => { delete globalThis[type] })
  }
  const props = ref({
    profile: { id:engine, engine, driverId:engine+'@builtin', database:engine==='milvus'?'default':'' },
    connection:{ sessionId:'s1',product:engine,readOnly:true }, active:true, expired:false, ...params,
  })
  const mounted = ref(true), calls = [], busy = [], cancels = [], events = []
  const db = globalThis.vectorClientTest = {
    async cancel(id) { cancels.push(id) },
    async run(id,q) {
      calls.push({id,...q})
      switch(q.sql) {
        case 'collections': return page(['集合'],[['docs'],['archive']])
        case 'describe': return schema(engine==='milvus')
        case 'browse':
          if (q.offset || q.params?.[0]?.includes('after')) return points(1,25)
          return {...points(25,0,true),objects:[{type:'NEXT_POINT',name:'18446744073709551615'}]}
        case 'search': return points(26,1)
        case 'index': return page(['索引类型','状态'],[['HNSW','Finished']])
        case 'detail': return page(['ID','分数','元数据'],[['25',null,'{"count":18446744073709551615}']])
        default: throw new Error('unknown operation')
      }
    },
  }
  t.after(() => {delete globalThis.vectorClientTest})
  const View = await databaseComponent(t,'VectorWorkspace',{
    '../studio':'export const errorText=e=>e.message',
    './api':'export const db=globalThis.vectorClientTest',
    '../components/Modal.vue':'import { h } from "vue"; export default (_, {attrs,slots})=>h("modal",attrs,slots.default?.())',
  })
  const ui = mountClient(t, () => mounted.value && h(View,{
    ...props.value, onBusy:value=>busy.push(value), onDisconnect:()=>events.push('disconnect'), onReconnect:()=>events.push('reconnect'),
  }),app => app.component('el-button',(_, {attrs,slots})=>h('button',attrs,slots.default?.())))
  const text = el=>ui.all(el).map(n=>n.text).join('').trim()
  const by = label=>ui.all().find(n=>n.props['aria-label']===label || n.type==='button' && text(n)===label)
  async function click(label) {
    const node = by(label)
    assert.ok(node,'missing '+label)
    assert.ok(!node.props.disabled,'disabled '+label)
    node.props.onClick()
    await settle()
  }
  async function input(label,value) {
    by(label).props['onUpdate:modelValue'](value)
    await settle()
  }
  const latest = ()=>calls.at(-1)
  const options = ()=>JSON.parse(latest().params[0])
  await settle()
  return { props,mounted,calls,busy,cancels,events,db,ui,text,by,click,input,latest,options }
}

test('Qdrant exact point continuation, metadata detail and back navigation',async t=>{
  const u=await setup(t)
  assert.equal(u.latest().sql,'collections')
  await u.click('选择集合 docs')
  assert.equal(u.latest().sql,'describe')
  assert.match(u.text(),/默认向量/)
  await u.click('浏览')
  assert.equal(u.latest().limit,25)
  await u.click('下一页记录')
  assert.equal(u.options().after,'18446744073709551615')
  assert.equal(u.latest().offset,0)
  await u.click('查看详情 25')
  assert.equal(u.options().id,'25')
  assert.match(u.text(),/18446744073709551615/)
  u.ui.all().find(n=>n.type==='modal').props.onClose()
  await settle()
  await u.click('上一页记录')
  assert.equal(u.options().after, undefined)
  assert.ok(u.calls.every(q=>q.action==='nativeRead'))
  assert.ok(u.by('上一页记录').props.disabled)
})

test('dense search validates dimensions and numbers, uses transient parameters and pages one result locally', async t => {
  const u=await setup(t)
  await u.click('选择集合 docs')
  await u.click('相似检索')
  const before=u.calls.length
  await u.input('查询向量','[1,0]')
  await u.click('执行检索')
  assert.match(u.text(),/需要 4 维/)
  await u.input('查询向量','[1,0,0,null]')
  await u.click('执行检索')
  assert.match(u.text(),/单精度数值/)
  await u.input('查询向量','[0,0,0,0]')
  await u.click('执行检索')
  assert.match(u.text(),/非零向量/)
  await u.input('查询向量','[1,0,0,0]')
  await u.input('过滤条件','[{"must":[]}]')
  await u.click('执行检索')
  assert.match(u.text(),/JSON 对象/)
  assert.equal(u.calls.length,before)
  const filter='{"must":[{"key":"value","match":{"value":9007199254740993}}]}'
  await u.input('过滤条件',filter)
  await u.input('Top K',26)
  await u.click('执行检索')
  assert.equal(u.latest().sql,'search')
  assert.equal(u.latest().limit,26)
  assert.deepEqual(u.options(),{field:'',metric:'COSINE',filter,vector:[1,0,0,0]})
  assert.match(u.text(),/分数越高越相似/)
  await u.click('下一页记录')
  assert.equal(u.calls.length,before+1)
  assert.ok(u.by('查看详情 26'))
  await u.input('过滤条件','')
  assert.ok(!u.by('查看详情 26'))
  await u.click('选择集合 archive')
  await u.click('相似检索')
  assert.equal(u.by('查询向量').props.modelValue,'')
})

test('vector input rejects nonzero underflow without normalizing negative zero or subnormal components', async t => {
  const u = await setup(t, 'milvus')
  await u.click('选择集合 docs')
  await u.click('相似检索')
  const before = u.calls.length
  for (const input of ['[1e-400,1,0,0]', '[-1e-400,1,0,0]', '[1e-46,1,0,0]', '[3.4028236e38,1,0,0]']) {
    await u.input('查询向量', input)
    await u.click('执行检索')
    assert.equal(u.calls.length, before)
    assert.match(u.text(), /单精度数值/)
  }
  await u.input('查询向量', ' [3.4028235e38, 1e-45, -0.00e-400, 0e+20] ')
  await u.click('执行检索')
  assert.equal(u.latest().sql, 'search')
  assert.deepEqual(u.options().vector, [3.4028235e38, 1e-45, -0, 0])
})

test('Milvus method and scope remain fixed while browser advances using checked offsets',async t=>{
  const u=await setup(t,'milvus')
  assert.match(u.text(),/milvus · default/)
  await u.click('选择集合 docs')
  await u.click('查看索引 idx_vec')
  assert.equal(u.latest().sql,'index')
  assert.equal(u.options().id,'idx_vec')
  assert.match(u.text(),/Finished/)
  u.ui.all().find(n=>n.type==='modal').props.onClose()
  await settle()
  await u.click('浏览')
  await u.input('过滤条件','tag == "alpha"')
  await u.click('查询实体')
  await u.click('下一页记录')
  assert.equal(u.latest().offset,25)
  assert.deepEqual(u.options(),{filter:'tag == "alpha"'})
  await u.click('相似检索')
  await u.input('查询向量','[0,1,0,0]')
  await u.click('执行检索')
  assert.equal(u.latest().table,'docs')
  assert.equal(u.options().field,'embedding')
  assert.equal(u.options().filter,'tag == "alpha"')
})

test('inactive and expired sessions never load; delayed results are discarded on reconnect',async t=>{
  const u=await setup(t,'qdrant',{active:false})
  assert.equal(u.calls.length,0)
  u.props.value.active=true
  await settle()
  assert.deepEqual(u.busy,[true,false])
  const old=deferred()
  const {run}=u.db
  u.db.run=(id,q)=>q.sql==='describe'?old.promise:run(id,q)
  await u.click('选择集合 docs')
  assert.ok(u.by('断开').props.disabled)
  assert.equal(u.busy.at(-1),true)
  u.props.value.expired=true
  await settle()
  assert.equal(u.busy.at(-1),false)
  await u.click('重新连接')
  assert.deepEqual(u.events,['reconnect'])
  Object.assign(u.props.value,{expired:false,connection:{sessionId:'s2',product:'Qdrant',readOnly:true}})
  await settle()
  assert.equal(u.latest().id,'s2')
  assert.equal(u.latest().sql,'collections')
  old.resolve(schema(false))
  await settle()
  assert.doesNotMatch(u.text(),/默认向量/)
  assert.deepEqual(u.cancels,['s1'])
  await u.click('断开')
  assert.deepEqual(u.events,['reconnect','disconnect'])
})

test('active cancellation waits for settlement, leaving the component cancels but never owns close',async t=>{
  const u=await setup(t)
  await u.click('选择集合 docs')
  const delayed=deferred()
  u.db.run=()=>delayed.promise
  await u.click('浏览')
  await u.click('取消读取')
  assert.ok(u.by('断开').props.disabled)
  assert.equal(u.busy.at(-1),true)
  delayed.resolve(points(1))
  await settle()
  assert.match(u.text(),/读取已取消/)
  assert.equal(u.busy.at(-1),false)
  assert.ok(!u.by('查看详情 0'))
  const late=deferred()
  u.db.run=()=>late.promise
  await u.click('查询点')
  u.mounted.value=false
  await settle()
  assert.deepEqual(u.cancels,['s1','s1'])
  assert.equal(u.busy.at(-1),false)
  late.resolve(points(1))
  await settle()
  assert.deepEqual(u.events,[])
})

test('unexpected writable connection is rejected before the first collection request',async t=>{
  const u=await setup(t,'milvus',{connection:{sessionId:'bad',readOnly:false,product:'Milvus'}})
  assert.equal(u.calls.length,0)
  assert.match(u.text(),/仅接受只读连接/)
})
