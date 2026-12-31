import assert from 'node:assert/strict'
import test from 'node:test'
import { h, nextTick, ref, shallowRef } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const profile = (id,engine='postgresql') => ({id,name:'Connection '+id,engine,agentId:'local',database:'app'})
const connection = id => ({sessionId:id,catalog:'app',schema:'public',readOnly:true,inTransaction:false})
const selected = (id,sessionId,table='',engine='postgresql') => ({
  profile:profile(id,engine),connection:connection(sessionId),schema:'public',catalog:'app',table,
})
async function ready(predicate) {
  for (let i=0;!predicate() && i<250;i++) await new Promise(resolve=>setTimeout(resolve,8))
  assert.ok(predicate())
}
const studio = 'export const errorText=e=>e.message, api=globalThis.toolsTest'
const api = 'export const db=globalThis.toolsTest, localDatabaseID="local"'
const cls = (el,name) => el.props.class?.split(' ').includes(name)

async function side(t, handlers={}, environment) {
  const calls=[], watchers=new Set(),reading=[]
  const model=shallowRef(),visible=ref(true),disabled=ref(false)
  const profiles=shallowRef([profile('dev'),profile('qa')])
  globalThis.toolsTest={
    inspect: async id=>connection(id+'-sid'),
    async cancel(id){calls.push(['cancel',id])},
    async close(id){calls.push(['close',id])},
    onExpired(listener){watchers.add(listener);return ()=>watchers.delete(listener)},
    ...handlers,
  }
  const Target=await databaseComponent(t,'DatabaseTarget',{
    '../studio':studio,'./api':api,'./ScopePicker.vue':'export default "scope-picker"',
  })
  const ui=mountClient(t,()=>visible.value?h(Target,{
    modelValue:model.value,'onUpdate:modelValue':v=>{model.value=v},onReading:v=>reading.push(v),
    label:'源端',profiles:profiles.value,agents:new Map(),initialProfile:'dev',disabled:disabled.value,allTables:true,environment,
  }):null,app=>{
    app.component('el-select',(_, {attrs,slots})=>h('select',attrs,slots.default?.()))
    app.component('el-option',(_, {attrs})=>h('option',attrs))
  })
  t.after(()=>{delete globalThis.toolsTest})
  const button=title=>ui.all().find(n=>n.props['aria-label']===title)
  const picker=action=>ui.all().find(n=>n.type==='scope-picker' && n.props.action===action)
  const connect=async()=>{ await button('连接源端').props.onClick(); await nextTick() }
  const expire=id=>watchers.forEach(w=>w(id))
  const request=req=>picker('tables').props.request(req)
  return {...ui,button,connect,model,calls,picker,reading,request,visible,disabled,watchers,expire,profiles}
}

test('a project-bound target connects only to its exact revision and locks the scope while selecting tables',async t=>{
  const requests=[]
  const e={projectId:'project',profileId:'qa',revision:'rev',id:'env',engine:'postgresql',scope:'staging',production:true}
  const ui=await side(t,{
    inspect:async()=>{throw Error('should not connect by profile alone')},
    inspectEnvironment:async(...args)=>{requests.push(args); return connection('bound')},
  },e)
  await ready(()=>ui.model.value)
  assert.deepEqual(requests,[['project','env','rev']])
  assert.equal(ui.model.value.profile.id,'qa')
  assert.equal(ui.model.value.profile.production,true)
  assert.equal(ui.picker('schemas'),undefined)
  assert.equal(ui.picker('catalogs'),undefined)
  assert.equal(ui.picker('tables').props.schema,'staging')
  ui.picker('tables').props['onUpdate:modelValue'](['orders'])
  assert.equal(ui.model.value.table,'orders')
  ui.expire('bound')
  assert.equal(ui.model.value,undefined)
})

test('inspection selector refuses writable, transactional or missing handles and closes rejected sessions',async t=>{
  const queue=[{...connection('write'),readOnly:false},{...connection('tx'),inTransaction:true},connection('')]
  const ui=await side(t,{inspect:async()=>queue.shift()})
  for(let i=0;i<3;i++){
    await ui.connect()
    assert.equal(ui.role('alert').length,1)
    assert.equal(ui.model.value,undefined)
    assert.equal(ui.picker('tables'),undefined)
  }
  assert.deepEqual(ui.calls,[['close','write'],['close','tx']])
})

test('scope changes clear a selected table, explicit disconnect cancels and closes just the owned session',async t=>{
  const ui=await side(t)
  await ui.connect()
  assert.equal(ui.model.value.connection.sessionId,'dev-sid')
  const pick=(key,value)=>ui.picker(key).props['onUpdate:modelValue'](value)
  pick('tables',['titles'])
  assert.equal(ui.model.value.table,'titles')
  pick('schemas',['archive'])
  assert.equal(ui.model.value.table,'')
  assert.equal(ui.model.value.schema,'archive')
  pick('schemas',[])
  assert.equal(ui.model.value.schema,'public')
  ui.expire('unrelated')
  assert.ok(ui.model.value)
  ui.disabled.value=true
  await nextTick()
  ui.button('断开源端').props.onClick()
  assert.ok(ui.model.value)
  ui.disabled.value=false
  await nextTick()
  ui.button('断开源端').props.onClick()
  await ready(()=>ui.calls.length===2)
  assert.deepEqual(ui.calls,[['cancel','dev-sid'],['close','dev-sid']])
  assert.equal(ui.model.value,undefined)
})

test('an expired or detached selector never adopts a late inspection result',async t=>{
  const a=Promise.withResolvers(),b=Promise.withResolvers(),opens=[a,b]
  const ui=await side(t,{inspect:()=>opens.shift().promise})
  const first=ui.connect()
  ui.expire('old')
  a.resolve(connection('old'))
  await first
  assert.equal(ui.model.value,undefined)
  assert.match(ui.role('alert')[0].text,/过期/)
  const second=ui.connect()
  ui.visible.value=false
  await nextTick()
  assert.equal(ui.watchers.size,0)
  b.resolve(connection('late'))
  await second
  assert.equal(ui.model.value,undefined)
  assert.deepEqual(ui.calls,[['close','late']])
})

test('picker reads run one at a time on a dedicated session, including after a failed request',async t=>{
  const calls=[],first=Promise.withResolvers()
  const ui=await side(t,{inspect:async id=>({...connection(id+'-sid'),pooled:true,maxConnections:1}),run:async(id,req)=>{
    calls.push([id,req.action,req.lane,req.timeout])
    if(calls.length===1) return first.promise
    return {...connection(id),objects:[]}
  }})
  await ui.connect()
  const one=ui.request({action:'schemas'})
  const two=ui.request({action:'tables'})
  assert.deepEqual(calls,[['dev-sid','schemas','meta',15]])
  assert.deepEqual(ui.reading,[true])
  first.reject(new Error('metadata unavailable'))
  await assert.rejects(one,/unavailable/)
  await two
  assert.deepEqual(calls[1],['dev-sid','tables','meta',15])
  assert.deepEqual(ui.reading,[true,false])
  assert.ok(ui.model.value)
})

test('legacy read-only selectors omit named lanes and keep serial reads and reply checks',async t=>{
  const calls=[],first=Promise.withResolvers()
  const ui=await side(t,{run:async(id,req)=>{
    assert.ok(!('lane' in req))
    calls.push([id,req.action,req.timeout])
    if(calls.length===1) return first.promise
    return {...connection(id),objects:[],readOnly:false}
  }})
  await ui.connect()
  const one=ui.request({action:'schemas'})
  const two=ui.request({action:'tables',lane:'meta'})
  assert.deepEqual(calls,[['dev-sid','schemas',15]])
  first.resolve({...connection('dev-sid'),objects:[]})
  await one
  await assert.rejects(two,/只读检查连接已失效/)
  assert.deepEqual(calls[1],['dev-sid','tables',15])
  assert.equal(ui.model.value,undefined)
  await ready(()=>ui.calls.length===2)
  assert.deepEqual(ui.calls,[['cancel','dev-sid'],['close','dev-sid']])
})

test('expiry clears pending picker state immediately and drops queued calls across reconnect',async t=>{
  const pending=Promise.withResolvers(),sent=[]
  let open=0
  const ui=await side(t,{inspect:async()=>connection('conn'+ ++open),run:async(id)=>{
    sent.push(id)
    return id==='conn1'?pending.promise:{...connection(id),objects:[]}
  }})
  await ui.connect()
  const reads=Promise.allSettled([ui.request({action:'tables'}),ui.request({action:'schemas'})])
  ui.expire('conn1')
  await nextTick()
  assert.equal(ui.model.value,undefined)
  assert.deepEqual(ui.reading,[true,false])
  await ui.connect()
  await ui.request({action:'tables'})
  pending.resolve({...connection('conn1'),objects:[]})
  const replies=await reads
  assert.ok(replies.every(item=>item.status==='rejected'))
  assert.deepEqual(sent,['conn1','conn2'])
  assert.equal(ui.model.value.connection.sessionId,'conn2')
  assert.deepEqual(ui.reading,[true,false,true,false])
})

test('rapid searches skip superseded queued reads on the same picker',async t=>{
  const first=Promise.withResolvers(), searches=[]
  const ui=await side(t,{run:async(id,req)=>{
    searches.push(req.search)
    if (searches.length===1) return first.promise
    return {...connection(id),objects:[]}
  }})
  await ui.connect()
  const reads=Promise.allSettled(['a','ab','abc','abcd'].map(search=>ui.request({action:'tables',search})))
  assert.deepEqual(searches,['a'])
  first.resolve({...connection('dev-sid'),objects:[]})
  const replies=await reads
  assert.deepEqual(searches,['a','abcd'])
  assert.deepEqual(replies.map(r=>r.status),['fulfilled','rejected','rejected','fulfilled'])
  assert.deepEqual(ui.reading,[true,false])
})

test('inspection selector detaches a session if metadata no longer confirms its read-only identity',async t=>{
  const ui=await side(t,{run:async()=>connection('wrong-session')})
  await ui.connect()
  await assert.rejects(ui.request({action:'tables'}),/失效/)
  await ready(()=>ui.calls.length===2)
  assert.equal(ui.model.value,undefined)
  assert.deepEqual(ui.reading,[true,false])
  assert.deepEqual(ui.calls,[['cancel','dev-sid'],['close','dev-sid']])
})

async function tools(t) {
  globalThis.toolsTest={
    profiles:async()=>[profile('a'),profile('b'),profile('h','h2'),profile('other','sqlite'),profile('broker','kafka')],
    Agents:async()=>null,
  }
  const Component=await databaseComponent(t,'DatabaseTools',{
    '../studio':studio,'./api':api,'./DatabaseTarget.vue':'export default "db-target"',
    '../components/Modal.vue':'import {h} from "vue"; export default (_, {attrs,slots})=>h("modal",attrs,slots.default?.())',
    './SchemaCompare.vue':'import {h} from "vue"; export default (_, {attrs})=>h("schema-tool",attrs)',
    './DataCompare.vue':'import {h} from "vue"; export default (_, {attrs})=>h("data-tool",attrs)',
    ...Object.fromEntries(['DatabaseBackup','DatabaseMigration','DatabaseLargeScript','DatabaseFileQuery','DatabaseEnvironments'].map(key =>
      ['./'+key+'.vue', 'import {h} from "vue"; export default (_, {attrs})=>h("'+key+'",attrs)'])),
  })
  const close=[]
  const ui=mountClient(t,()=>h(Component,{initialProfile:'a',onClose:()=>close.push(true)}))
  t.after(()=>{delete globalThis.toolsTest})
  const element=name=>ui.all().find(el=>el.type===name)
  const picker=label=>ui.all().find(el=>el.type==='db-target' && el.props.label===label)
  await ready(()=>picker('源端')?.props.profiles?.length)
  const pick=async(label,value)=>{picker(label).props['onUpdate:modelValue'](value);await nextTick()}
  return {...ui,close,element,picker,pick,mode:()=>ui.find('modes').children.filter(n=>n.type==='button')}
}

test('two environments on the same PostgreSQL profile serialize opening but retain independent handles', async t=>{
  const ui=await tools(t)
  ui.mode()[6].props.onClick()
  await ready(()=>ui.element('DatabaseEnvironments'))
  const form=ui.element('DatabaseEnvironments')
  assert.deepEqual(form.props.profiles.map(p=>p.id),['a','b','h','other'])
  const a={id:'a1',profileId:'a',projectId:'p',scope:'public',engine:'postgresql'}
  const b={...a,id:'a2',scope:'qa'}
  form.props.onCompare(a,b,'schema')
  await nextTick()
  assert.equal(ui.picker('源端').props.environment.id,'a1')
  assert.equal(ui.picker('目标端'),undefined)
  await ui.pick('源端',selected('a','left'))
  assert.equal(ui.picker('目标端').props.environment.id,'a2')
  await ui.pick('目标端',{...selected('a','right'),schema:'qa'})
  await ready(()=>ui.element('schema-tool'))
  ui.mode()[6].props.onClick()
  await ready(()=>ui.element('DatabaseEnvironments'))
  assert.equal(ui.element('DatabaseEnvironments').props['initial-project'],'p')
})

test('utilities receive the complete profile list and lock both closing and switching until tasks settle',async t=>{
  const ui=await tools(t)
  await ui.pick('源端',selected('a','left'))
  await ui.pick('目标端',selected('b','right'))
  for (const [i,name] of ['DatabaseBackup','DatabaseMigration','DatabaseLargeScript','DatabaseFileQuery'].entries()) {
    ui.mode()[2+i].props.onClick()
    await ready(()=>ui.element(name))
    assert.equal(ui.picker('源端'),undefined)
    const pane=ui.element(name)
    if(i!==3) assert.deepEqual(pane.props.profiles.map(p=>p.id),['a','b','h','other'])
    pane.props.onBusy(true)
    await nextTick()
    assert.ok(ui.mode().every(b=>b.props.disabled))
    ui.mode()[0].props.onClick()
    ui.element('modal').props.onClose()
    await nextTick()
    assert.ok(ui.element(name))
    assert.equal(ui.close.length,0)
    pane.props.onBusy(false)
    await nextTick()
  }
  ui.mode()[0].props.onClick()
  await nextTick()
  assert.equal(ui.picker('源端').props.modelValue,undefined)
})

test('tool shell blocks identical objects, mixed engines, incomplete selections and reused sessions',async t=>{
  const ui=await tools(t)
  assert.deepEqual(ui.picker('源端').props.profiles.map(p=>p.id),['a','b','h'])
  await ui.pick('源端',selected('a','left'))
  await ui.pick('目标端',selected('a','right'))
  const hint=()=>ui.find('tools-hint')?.childNodes.find(n=>n.type==='#text' && n.text?.trim())?.text
  assert.match(hint(),/相同对象/)
  await ui.pick('目标端',selected('b','left'))
  assert.match(hint(),/独立/)
  await ui.pick('目标端',selected('h','other','','h2'))
  assert.match(hint(),/相同类型/)
  await ui.pick('目标端',selected('b','other','items'))
  assert.match(hint(),/同时指定/)
  await ui.pick('目标端',{...selected('a','right'),schema:'archive'})
  await ready(()=>ui.element('schema-tool'))
  ui.element('schema-tool').props.onBusy(true)
  await nextTick()
  assert.equal(ui.picker('源端').props.disabled,true)
  ui.element('modal').props.onClose()
  assert.equal(ui.close.length,0)
  await ui.pick('源端',undefined)
  assert.equal(ui.element('schema-tool'),undefined)
  assert.equal(ui.picker('目标端').props.disabled,false)
  ui.element('modal').props.onClose()
  assert.deepEqual(ui.close,[true])
})

test('tool shell defers data metadata during a scope read, preserving an existing result while browsing',async t=>{
  const ui=await tools(t)
  ui.mode()[1].props.onClick()
  await ui.pick('源端',selected('a','left','orders'))
  ui.picker('源端').props.onReading(true)
  await ui.pick('目标端',selected('b','right','archive'))
  assert.equal(ui.element('data-tool'),undefined)
  assert.equal(ui.mode()[0].props.disabled,true)
  ui.picker('源端').props.onReading(false)
  await ready(()=>ui.element('data-tool'))
  const active=ui.element('data-tool')
  ui.picker('目标端').props.onReading(true)
  await nextTick()
  assert.equal(ui.element('data-tool'),active)
  assert.equal(ui.find('tool-content').props.inert,true)
  ui.picker('目标端').props.onReading(false)
  await nextTick()
  assert.equal(ui.find('tool-content').props.inert,false)
})

test('comparison table picker keeps only listed tables in the requested scope and preserves server offsets',async t=>{
  const Picker=await databaseComponent(t,'ScopePicker',{
    '../studio':'export const errorText=e=>e.message',
    'element-plus':'export const ElPopover={inheritAttrs:false,emits:["before-enter","before-leave"],mounted(){this.$emit("before-enter")},methods:{hide(){this.$emit("before-leave")}},render(){return [this.$slots.reference(),this.$slots.default()]}}',
  })
  const requests=[],applied=[]
  const ui=mountClient(t,()=>h(Picker,{
    modelValue:[],action:'tables',label:'表',selectionLabel:'全部表',listedOnly:true,catalog:'app',schema:'public',
    disabled:false,revision:1,
    request:async req=>{
      requests.push(req)
      return req.offset ? {objects:[{name:'last',type:'TABLE'}]} :
        {objects:[{name:'view',type:'VIEW'},{name:'wrong',type:'TABLE',schema:'private'},
          {name:'first',type:'BASE TABLE'},{name:'first',type:'BASE TABLE'}],more:true}
    },
    'onUpdate:modelValue':names=>applied.push(names),
  }))
  const options=()=>ui.all().filter(el=>cls(el,'scope-option')).map(el=>el.props.title)
  await ready(()=>options().length)
  assert.deepEqual(options(),['first'])
  assert.deepEqual(requests[0],{action:'tables',catalog:'app',schema:'public',objectType:'TABLE',search:'',limit:150,offset:0})
  const input=ui.all().find(el=>el.type==='input')
  input.value='unknown'
  input.props['onUpdate:modelValue'](input.value)
  await nextTick()
  input.props.onKeydown({key:'Enter'})
  assert.deepEqual(applied,[])
  assert.equal(ui.find('manual'),undefined)
  ui.all().find(el=>el.props['aria-label']==='下一页名称').props.onClick()
  await ready(()=>options()[0]==='last')
  assert.equal(requests[1].offset,4)
  ui.find('scope-option').props.onClick()
  assert.deepEqual(applied,[['last']])
})
