import test from 'node:test'
import assert from 'node:assert/strict'
import { h, nextTick, shallowRef } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const profile = {id:'pg',engine:'postgresql',database:'orders',agentId:'local',name:'Orders',production:true}
const target = {id:'mysql',engine:'mysql',database:'staging',agentId:'agent',name:'Temporary'}
const draft = {id:'db1',projectId:'p',profileId:'pg',name:'Live',engine:'postgresql',scope:'public',stage:'dev',
  revision:'v1',pipelineId:'flow1',pipelineVersion:3,production:true}
const pipelines = [
  {id:'flow1',name:'Release',version:4,projectId:'p'}, {id:'flow2',name:'Shared',version:2},
  {id:'other',name:'Foreign',version:9,projectId:'foreign'}, {id:'template',name:'Default',builtin:true,version:1},
]
async function ready(predicate) {
  for (let i=0;!predicate() && i<200;i++) await new Promise(resolve=>setTimeout(resolve,8))
  assert.ok(predicate())
}
test('version changes require a new explicit grant, and a change of destination clears confirmation',async t=>{
  for (const key of ['Document','ShadowRoot']) {
    if (!(key in globalThis)) {
      globalThis[key]=class {}
      t.after(()=>{delete globalThis[key]})
    }
  }
  const Form=await databaseComponent(t,'EnvironmentBinding')
  const saves=[]
  const flows=shallowRef(pipelines), connections=shallowRef([profile,target])
  const ui=mountClient(t,()=>h(Form,{draft,profiles:connections.value,agents:new Map(),pipelines:flows.value,disabled:false,onSave:value=>saves.push(value)}))
  const controls=type=>ui.all().filter(n=>n.type===type)
  const value=async(el,v)=>{el.props['onUpdate:modelValue'](v);await nextTick()}
  const grant=()=>controls('input').find(el=>el.props.type==='checkbox')
  const button=()=>controls('button').find(n=>n.props.type==='submit')
  const submit=()=>controls('form')[0].props.onSubmit({preventDefault(){}})
  const options=controls('select')[2].options.map(o=>o.props.value)
  assert.deepEqual(options,['','flow1','flow2'])
  assert.ok(button().props.disabled)
  await value(grant(),true)
  assert.ok(button().props.disabled)
  await value(controls('input').at(-1),'Live')
  assert.equal(button().props.disabled,false)
  await value(controls('input')[1],'finance')
  submit()
  assert.equal(saves.length,0)
  await value(grant(),true)
  assert.ok(button().props.disabled)
  await value(controls('input').at(-1),'Live')
  submit()
  assert.equal(saves[0].scope,'finance')
  assert.equal(saves[0].pipelineVersion,4)
  assert.equal(saves[0].revision,'v1')
  flows.value=pipelines.map(p=>p.id==='flow1'?{...p,version:5}:p)
  await nextTick()
  submit()
  assert.equal(saves.length,1,'the old checkbox cannot grant the newly listed version')
  assert.ok(button().props.disabled)
  await value(grant(),true)
  assert.ok(button().props.disabled)
  await value(controls('input').at(-1),'Live')
  assert.equal(button().props.disabled,false)
  connections.value=[{...profile,database:'other'},target]
  await nextTick()
  submit()
  assert.equal(saves.length,1,'a retargeted connection requires new confirmation')
  assert.ok(button().props.disabled)
  await value(controls('select')[1],'mysql')
  submit()
  assert.equal(saves.length,1)
  await value(controls('select')[2],'')
  submit()
  assert.equal(saves[1].scope,'staging')
  assert.equal(saves[1].pipelineVersion,0)
  assert.equal(saves[1].pipelineId,'')
  assert.equal(saves[1].approval,'')
})

test('the project view isolates peers, paginates history, only checks on request and handles cancellation',async t=>{
  const events=[], requests=[], busy=[], comparisons=[]
  const items = [draft,{...draft,id:'db2',scope:'other',name:'Peer'},{...draft,id:'db3',name:'Same'},
    {...draft,id:'db4',scope:'obsolete',problem:'Stale'},{...draft,id:'db5',engine:'mysql',profileId:'mysql'}]
  globalThis.projectView={
    Projects:async()=>[{id:'p',name:'Example'}],Pipelines:async()=>pipelines,
    DatabaseEnvironments:async()=>items,
    DatabaseReleaseHistory:async(project,id)=>{
      events.push([project,id])
      return Array.from({length:200},(_,i)=>({summary:'Check '+i,at:100+i,status:'SUCCEEDED',kind:'monitor',revision:'v1',elapsedMs:12,metrics:{queries:10}}))
    },
    DatabaseCheckEnvironment(...args){
      requests.push(args)
      let stop
      const p=new Promise((_,reject)=>{stop=()=>reject(new Error('cancelled'))})
      p.cancel=stop
      return p
    },
  }
  t.after(()=>{delete globalThis.projectView})
  const View=await databaseComponent(t,'DatabaseEnvironments',{
    '../studio':'export const statuses={},errorText=e=>e.message, api=globalThis.projectView',
  })
  const ui=mountClient(t,()=>h(View,{initialProject:'p',profiles:[profile,target],agents:new Map(),onBusy:v=>busy.push(v),onCompare:(...args)=>comparisons.push(args)}),
    app=>app.component('RouterLink','a'))
  const text=n=>(n.text??'')+n.childNodes.map(text).join('')
  const button=label=>ui.all().find(n=>n.type==='button'&& text(n).trim()===label)
  await ready(()=>ui.find('peers'))
  assert.deepEqual(requests,[])
  assert.deepEqual(events,[['p','db1']])
  assert.deepEqual(busy,[true,false])
  assert.equal(ui.all().filter(n=>n.type==='li').length,20)
  button('显示更早的 20 条').props.onClick()
  await nextTick()
  assert.equal(ui.all().filter(n=>n.type==='li').length,40)
  const peers=ui.find('peers').children.find(n=>n.type==='select')
  assert.deepEqual(peers.options.map(o=>o.props.value),['','db2'])
  peers.props['onUpdate:modelValue']('db2')
  await nextTick()
  button('连接并对比结构').props.onClick()
  assert.equal(comparisons[0][1].id,'db2')
  const task=button('监控快照').props.onClick()
  await nextTick()
  assert.equal(button('发布前校验').props.disabled,true)
  assert.deepEqual(requests,[['p','db1','v1',true]])
  button('取消检查').props.onClick()
  await task
  await nextTick()
  assert.equal(events.length,2)
  assert.deepEqual(busy,[true,false,true,false])
  assert.equal(ui.role('alert').length,0)
  assert.match(text(ui.role('status')[0]),/取消/)
})
