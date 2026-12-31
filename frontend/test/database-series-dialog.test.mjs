import { h, nextTick, ref } from 'vue'
import assert from 'node:assert/strict'
import test from 'node:test'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

async function until(predicate) {
  for(let i=0; !predicate() && i<240; i++) await new Promise(resolve=>setTimeout(resolve,6))
  assert.ok(predicate())
}
const session={readOnly:true,sessionId:'own',inTransaction:false}
const desc={...session,columns:[{name:'ts',jdbcType:93,comment:'TIME'},{name:'rpm',jdbcType:8,comment:''}]}
async function load(t,extra={}) {
  const calls=[],visible=ref(true),expiry=new Set()
  globalThis.seriesTest={
    onExpired:listener=>{expiry.add(listener);return ()=>expiry.delete(listener)},
    inspect:async id=>{calls.push(['open',id]);return session},
    run:async(id,req)=>{
      calls.push([id,req])
      if(req.action==='describe') return desc
      const now=Date.now()-3000
      return {...session,rows:[[String(now),'1.2500','a'],[String(now-800),'2','b']]}
    },
    cancel:async id=>{calls.push(['cancel',id])},
    close:async id=>{calls.push(['close',id])},
    ...extra,
  }
  const Component=await databaseComponent(t,'TimeSeriesDialog',{
    './api':'export const db=globalThis.seriesTest',
    '../studio':'export const errorText=e=>e.message',
    '../components/Modal.vue':'import {h} from "vue";export default (_, {attrs,slots})=>h("modal",attrs,slots.default?.())',
  })
  const profile={id:'td',engine:'tdengine',name:'demo'}
  const table={type:'SUPER TABLE',catalog:'db',name:'s'}
  const ui=mountClient(t,()=>visible.value?h(Component,{profile,table}):null,app=>{
    app.component('el-button',(_, {attrs,slots})=>h('btn',attrs,slots.default?.()))
  })
  t.after(()=>{delete globalThis.seriesTest})
  return {...ui,calls,expiry,hide:async()=>{visible.value=false;await nextTick()},button:()=>ui.all().find(n=>n.type==='btn')}
}

test('trend uses an independent read-only session, fetches only after click and plots per device',async t=>{
  const ui=await load(t)
  await until(()=>ui.calls.length===2 && !ui.button().props.disabled)
  assert.equal(ui.calls[1][1].action,'describe')
  await ui.button().props.onClick()
  await until(()=>ui.all().some(n=>n.type==='circle'))
  assert.equal(ui.all().filter(n=>n.type==='circle').length,2)
  assert.equal(ui.all().filter(n=>n.type==='polyline').length,2)
  assert.equal(ui.calls[2][0],'own')
  assert.match(ui.calls[2][1].sql,/tbname.*DESC LIMIT 601/)
  assert.ok(ui.all().filter(n=>n.type==='title').some(n=>n.text?.endsWith('1.2500')))
  await ui.hide()
  await until(()=>ui.calls.at(-1)[0]==='close')
  assert.equal(ui.expiry.size,0)
  assert.deepEqual(ui.calls.slice(-2),[['cancel','own'],['close','own']])
})

test('trend drops stale results, rejects transaction state and releases a truncated cursor',async t=>{
  const rejected=await load(t,{inspect:async()=>({...session,inTransaction:true})})
  await until(()=>rejected.role('alert').length)
  assert.deepEqual(rejected.calls,[['close','own']])
  await rejected.hide()
  const reads=[]
  const ui=await load(t,{run:async(id,r)=>{
    reads.push([id,r.action,r.cursor])
    return r.action==='describe'?desc:{...session,more:true,cursor:'c',rows:[]}
  }})
  await until(()=>reads.length===1 && !ui.button().props.disabled)
  await ui.button().props.onClick()
  await until(()=>ui.role('alert').length)
  assert.deepEqual(reads.at(-1),['own','release','c'])
  assert.equal(ui.role('img').length,0)
  ui.expiry.forEach(f=>f('own'))
  await nextTick()
  assert.equal(ui.button().props.disabled,true)
  await ui.hide()
})

test('a handle that expires before the opening response cannot start metadata reads',async t=>{
  const pending=Promise.withResolvers()
  const ui=await load(t,{inspect:()=>pending.promise})
  ui.expiry.forEach(f=>f('own'))
  pending.resolve(session)
  await until(()=>ui.role('alert').length)
  assert.equal(ui.calls.length,0)
  await ui.hide()
})
