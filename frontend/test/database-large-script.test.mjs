import { test } from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, nextTick, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { canRunScript, scriptPercent, validScriptOptions } from '../src/database/largeScript.ts'

const options = {profileId:'prod',batchSize:100,timeout:60}
const review = {...options, grant:'grant',profileName:'生产连接',database:'demo',engine:'mysql',agentId:'local',
  host:'127.0.0.1',port:3306,expiry:Date.now()+1800000,digest:'0123456789abcdef',
  total:3,dangerous:1,production:true,confirmation:'生产执行 demo 01234567',
  counts:{INSERT:2,DELETE:1},markers:[{page:2,line:7,verb:'DELETE',number:3,danger:true}]}

test('options, typed approval, expiry and progress distinguish executed from committed work', () => {
  assert.ok(validScriptOptions(options))
  for (const patch of [{profileId:''},{batchSize:0},{batchSize:501},{timeout:1.2},{timeout:601}])
    assert.equal(validScriptOptions({...options,...patch}),false)
  assert.equal(canRunScript(options,review,true,review.confirmation),true)
  assert.equal(canRunScript(options,review,true,review.confirmation,review.expiry),false)
  assert.equal(canRunScript(options,review,true,review.confirmation+' '),false)
  assert.equal(canRunScript(options,review,false,review.confirmation),false)
  assert.equal(canRunScript({...options,batchSize:5},review,true,review.confirmation),false)
  assert.equal(canRunScript(options,{...review,confirmation:''},true,''),false)
  assert.equal(scriptPercent({status:'checking',readBytes:9,bytes:10,total:11}),90)
  assert.equal(scriptPercent({status:'running',committed:2,completed:4,total:5}),40)
})

async function setup(t) {
  const calls = []
  const api = globalThis.__fileScript = {
    select:async()=>({name:'example.sql',bytes:50000,pages:2,token:'picker'}),
    check:async(token,opts)=>{calls.push(['check',token,opts]);return review},
    page:async(token,page)=>{calls.push(['page',token,page]);return {page,text:'<sql>'+page}},
    run:async(token,approval)=>{calls.push(['run',token,approval]);return {token,status:'failed',stage:'执行批次',page:2,line:7,
      number:3,completed:2,committed:1,batches:1,total:3,partial:true,rolledBack:true,message:'唯一键冲突',elapsedMs:120}},
    forget:async token=>{calls.push(['forget',token])},
    cancel:async token=>{calls.push(['cancel',token]);api.finish?.()},
  }
  const component=await databaseComponent(t,'DatabaseLargeScript',{
    '../studio':'export const errorText=String',
    '@wailsio/runtime':'export const Events={On(name,fn){ const api=globalThis.__fileScript; api.event=fn; return ()=>{api.event=undefined} }}',
    '../../bindings/work-studio/internal/desktop/service':`
      const api=globalThis.__fileScript
      export const DatabaseLargeScriptSelect=()=>api.select(), DatabaseLargeScriptPage=(...a)=>api.page(...a),
        DatabaseLargeScriptCheck=(...a)=>api.check(...a), DatabaseLargeScriptRun=(...a)=>api.run(...a),
        DatabaseLargeScriptCancel=(...a)=>api.cancel(...a), DatabaseLargeScriptForget=(...a)=>api.forget(...a)
    `,
  })
  const shown=ref(true), locks=[]
  const profiles=[{id:'prod',agentId:'local',name:'生产连接',engine:'mysql',production:true,database:'demo'},
    {id:'ro',name:'只读',engine:'postgresql',database:'db',readOnly:true},
    {id:'other',name:'兼容协议',engine:'doris',database:'db'}]
  const client=mountClient(t,()=>shown.value?h(component,{profiles,initialProfile:'prod',agents:new Map(),onBusy:v=>locks.push(v)}):null)
  t.after(()=>{delete globalThis.__fileScript})
  const content=el=>(el.text||'')+el.childNodes.map(content).join('')
  const text=()=>content(client.find('script-file'))
  const input=(node,value)=>{node.value=value;node.props['onUpdate:modelValue'](value)}
  const approve=async()=>{
    input(client.all().find(n=>n.props.type==='checkbox'),true)
    input(client.all().find(n=>n.props['aria-label']==='执行确认文字'),review.confirmation)
    await nextTick()
  }
  return {...client,calls,api,text,locks,shown,approve,input}
}

test('picker and preflight are inert, preview is escaped, confirmation runs once and preserves first failure details', async t => {
  const {all,find,text,approve,locks,shown,calls,api,input}=await setup(t)
  assert.deepEqual(all().filter(n=>n.type==='option').map(n=>n.props.value),['','prod'])
  await find('choose').props.onClick()
  await nextTick()
  assert.deepEqual(calls,[['page','picker',1]])
  assert.equal(all().find(n=>n.type==='pre').text,'<sql>1')
  input(all().find(n=>n.props['aria-label']==='预览页码'),2)
  await find('check').props.onClick()
  await nextTick()
  assert.match(text(),/生产执行 demo/)
  assert.ok(find('run').props.disabled)
  assert.deepEqual(calls.slice(1),[['check','picker',options],['page','picker',2]])
  await approve()
  assert.equal(find('run').props.disabled,false)
  const click=find('run').props.onClick
  await Promise.all([click(),click()])
  await settle()
  assert.deepEqual(calls.filter(([kind])=>kind==='run'),[
    ['run','picker',{grant:'grant',reviewed:true,confirmation:review.confirmation}]])
  assert.equal(find('run'),undefined)
  assert.match(text(),/已回滚当前批次/)
  assert.match(text(),/第 3 条/)
  assert.match(text(),/已提交 1 \/ 3/)
  await find('locate').props.onClick()
  shown.value=false
  await settle()
  assert.deepEqual(calls.at(-1),['forget','picker'])
  assert.equal(locks.at(-1),false)
  assert.equal(api.event,undefined)
})

test('a delayed token cancellation cannot stop the next check or overwrite a terminal outcome', async t => {
  const {all,find,text,approve,locks,api,input}=await setup(t)
  await find('choose').props.onClick()
  input(all().find(n=>n.props['aria-label']==='预览页码'),2)
  const check = find('check').props.onClick
  await check()
  await approve()
  const run = Promise.withResolvers(), cancel = Promise.withResolvers()
  api.run = () => run.promise
  api.cancel = () => cancel.promise
  const running = find('run').props.onClick()
  await settle()
  const stopping = find('stop').props.onClick()
  run.resolve({token:'picker',status:'cancelled',stage:'已停止',committed:1,completed:1,batches:1,total:3,message:'有部分写入',elapsedMs:10})
  await settle()
  assert.equal(locks.at(-1), true)
  assert.equal(find('check'), undefined)
  await check()
  assert.equal(find('run'), undefined)
  api.event({data:{token:'picker',status:'running',stage:'late'}})
  cancel.resolve()
  await Promise.all([running, stopping])
  await settle()
  assert.match(text(), /有部分写入/)
  assert.equal(locks.at(-1), false)
  await check()
  assert.ok(find('run'))
})

test('changing options invalidates approval, stop uses the selected token and stale events cannot replace the outcome', async t => {
  const {all,find,text,approve,calls,api,input}=await setup(t)
  await find('choose').props.onClick()
  input(all().find(n=>n.props['aria-label']==='预览页码'),2)
  await find('check').props.onClick()
  await approve()
  const batch=all().find(n=>n.props.type==='number'&&+n.props.max===500)
  input(batch,42)
  await nextTick()
  assert.equal(find('run'),undefined)
  input(batch,100)
  await nextTick()
  assert.equal(find('run'),undefined)
  await find('check').props.onClick()
  await approve()
  api.run=async()=>new Promise(resolve=>{api.finish=()=>resolve({
    token:'picker',status:'cancelled',stage:'已停止',committed:0,completed:0,batches:0,total:3,message:'执行已停止',elapsedMs:10,
  })})
  const running=find('run').props.onClick()
  await settle()
  api.event({data:{token:'other',status:'running',stage:'foreign'}})
  await nextTick()
  assert.doesNotMatch(text(),/foreign/)
  assert.ok(find('choose').props.disabled)
  await find('stop').props.onClick()
  await running
  api.event({data:{token:'picker',status:'running',stage:'stale'}})
  await settle()
  assert.deepEqual(calls.at(-1),['cancel','picker'])
  assert.match(text(),/执行已停止/)
  assert.doesNotMatch(text(),/stale/)
  assert.equal(find('run'),undefined)
})
