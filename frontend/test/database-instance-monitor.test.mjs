import { test } from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { effectScope, h, nextTick, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { appendMonitorPoint, useInstanceMonitor } from '../src/database/instanceMonitor.ts'
import { trend } from '../src/database/redisMonitor.ts'

const result = (names, rows) => ({ columns:names.map(name=>({name})), rows, message:'metadata', truncated:false, elapsedMs:3 })
const sample = (queries=1200) => result(['sessions','running','waiting','queries','not_a_gauge'],
  [['5','3',null,String(queries),'sensitive SQL']])

test('series contain only bounded numeric gauges and never bridge resets or intervals with a negative rate', () => {
  let points = appendMonitorPoint([],sample(),5,10000)
  assert.equal(points[0].sessions,5)
  assert.ok(Number.isNaN(points[0].waiting))
  assert.ok(Number.isNaN(points[0].qps))
  points = appendMonitorPoint(points,sample(1235),5,15000)
  assert.equal(points.at(-1).qps,7)
  points = appendMonitorPoint(points,sample(10),5,20000)
  assert.ok(Number.isNaN(points.at(-1).qps))
  points = appendMonitorPoint(points,sample(110),5,50000)
  assert.ok(Number.isNaN(points.at(-1).qps))
  assert.equal(trend(points,['sessions'],5,5000).lines[0].length,2)
  assert.equal(trend(points,['sessions'],5,30000).lines[0].length,1)
  for(let i=0;i<800;i++) points=appendMonitorPoint(points,sample(i),5,60000+i*5000)
  assert.equal(points.length,720)
  assert.doesNotMatch(JSON.stringify(points),/sensitive|not_a_gauge/)
  assert.throws(()=>appendMonitorPoint(points,result(['unknown'],[['1']]),5),/没有/)
})

function setup(t, read) {
  t.mock.timers.enable({ apis:['setTimeout','Date'], now:100000 })
  const visible = ref(false)
  const scope = effectScope()
  const model = scope.run(()=>useInstanceMonitor(()=>visible.value,read))
  t.after(()=>scope.stop())
  return { visible, scope, ...model }
}

test('only visible overview polls by default, background is explicit, manual mode and disposal stop polling', async t => {
  const calls=[]
  const m=setup(t,async (kind,auto)=>{
    calls.push([kind,auto])
    return kind==='summary' ? sample() : result(['process'],[['client']])
  })
  const tick=async ms=>{t.mock.timers.tick(ms);await settle()}
  await tick(60000)
  assert.equal(calls.length,0)
  m.visible.value=true
  await settle()
  assert.deepEqual(calls,[['summary',false]])
  await tick(15000)
  assert.deepEqual(calls.at(-1),['summary',true])
  m.page.value='sessions'
  await settle()
  assert.equal(m.detail.value.rows[0][0],'client')
  await tick(30000)
  assert.equal(calls.length,3)
  m.visible.value=false
  await settle()
  assert.equal(m.detail.value,undefined)
  assert.equal(m.page.value,'summary')
  await tick(60000)
  assert.equal(calls.length,3)
  m.visible.value=true
  await settle()
  m.seconds.value=5
  m.background.value=true
  await nextTick()
  m.visible.value=false
  await nextTick()
  await tick(4999)
  assert.equal(calls.length,4)
  await tick(1)
  assert.equal(calls.length,5)
  assert.deepEqual(calls.at(-1),['summary',true])
  m.seconds.value=0
  await settle()
  assert.equal(m.background.value,false)
  await tick(120000)
  assert.equal(calls.length,5)
  m.visible.value=true
  await settle()
  await m.refresh()
  assert.deepEqual(calls.at(-1),['summary',false])
  const before=calls.length
  m.scope.stop()
  await tick(60000)
  assert.equal(calls.length,before)
  assert.equal(m.history.value.length,0)
})

test('superseded reads wait for cancellation, discard stale rows and back off after failure', async t => {
  const pending=[]
  const m=setup(t,(kind,auto,signal)=>new Promise((resolve,reject)=>pending.push({kind,auto,signal,resolve,reject})))
  m.visible.value=true
  await nextTick()
  const initial=pending[0]
  m.page.value='sessions'
  await nextTick()
  m.page.value='locks'
  await nextTick()
  assert.equal(initial.signal.aborted,true)
  assert.equal(pending.length,1)
  initial.resolve(sample())
  await settle()
  assert.equal(m.history.value.length,0)
  assert.equal(pending[1].kind,'locks')
  m.cancel()
  pending[1].resolve(result(['state'],[['stale']]))
  await settle()
  assert.equal(m.detail.value,undefined)
  m.page.value='summary'
  await nextTick()
  pending[2].reject(new Error('denied'))
  await settle()
  assert.equal(m.error.value,'denied')
  t.mock.timers.tick(29999)
  assert.equal(pending.length,3)
  t.mock.timers.tick(1)
  assert.equal(pending.length,4)
  assert.equal(pending[3].auto,true)
  t.mock.timers.tick(120000)
  assert.equal(pending.length,4,'no polling overlap')
  m.visible.value=false
  await settle()
  assert.equal(pending[3].signal.aborted,true)
  pending[3].resolve(sample())
  await settle()
  assert.equal(m.history.value.length,0)
})

test('monitor renders charts, fetches only fixed requests, searches and sorts a volatile snapshot', async t => {
  const Component = await databaseComponent(t,'InstanceMonitor',{
    '../components/Modal.vue': 'import {h} from "vue"; export default (_, {slots})=>h("modal",slots.default())',
    '../studio':'export const formatBytes=String,errorText=String',
    './api':`export class DatabaseError extends Error {}; export const db={run:async(id,q)=>{
      if(id!=="current" || q.action!=="instanceMonitor" || q.lane!=="read:monitor" || q.sql || !q.operationId)
        throw new Error("unexpected monitor request")
      if(q.objectType==="summary") return ${JSON.stringify(sample())}
      return ${JSON.stringify(result(['进程','用户'],[['23','bob'],['5','alice']]))}
    }}`,
  })
  const open=ref(true)
  const {find,all}=mountClient(t,()=>h(Component,{sessionId:'current',open:open.value,engine:'mysql',name:'demo'}))
  const content=el=>(el.text||'')+el.childNodes.map(content).join('')
  const button=text=>all().find(el=>el.type==='button'&&content(el).trim()===text)
  await settle()
  assert.ok(find('cards'))
  assert.ok(find('trends'))
  assert.doesNotMatch(content(find('monitor')),/sensitive SQL/)
  button('会话').props.onClick()
  await settle()
  const rows=()=>all().find(el=>el.type==='tbody').children
  assert.equal(rows().length,2)
  button('进程').props.onClick()
  await nextTick()
  assert.match(content(rows()[0]),/alice/)
  const input=all().find(el=>el.props['aria-label']==='筛选诊断行')
  input.value='bob'
  input.props['onUpdate:modelValue']('bob')
  await nextTick()
  assert.equal(rows().length,1)
  assert.match(content(rows()[0]),/bob/)
  open.value=false
  await settle()
  assert.equal(find('monitor'),undefined)
})

test('diagnostics notify the workspace only on physical connection loss', async t => {
  const Component = await databaseComponent(t,'InstanceMonitor',{
    '../components/Modal.vue': 'import {h} from "vue"; export default (_, {slots})=>h("modal",slots.default())',
    '../studio':'export const formatBytes=String,errorText=String',
    './api':`export class DatabaseError extends Error {}
      export const db = {run: async (_, q) => {
        throw Object.assign(new DatabaseError('lost'), { result: { lost: q.objectType !== 'summary' } })
      }}`,
  })
  let lost = 0
  const {all} = mountClient(t,()=>h(Component,{sessionId:'current',open:true,engine:'mysql',name:'demo',onLost:()=>lost++}))
  await settle()
  assert.equal(lost,0)
  const content = el => (el.text||'') + el.childNodes.map(content).join('')
  all().find(el=>el.type==='button'&&content(el).trim()==='会话').props.onClick()
  await settle()
  assert.equal(lost,1)
})
