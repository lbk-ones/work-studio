import assert from 'node:assert/strict'
import test from 'node:test'
import { h, nextTick, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const file = { token:'t1', name:'客户.csv', kind:'csv', size:6000 }
const response = (more, offset=0) => ({
  columns:Array.from({length:29},(_,i)=>({name:'c'+i,type:'VARCHAR'})),
  rows:Array.from({length:more?3:1},(_,i)=>Array.from({length:29},(_,j)=>j===1?null:String(offset+i)+'.'+j)),
  elapsedMs:10,more,
})
async function until(predicate) {
  for(let i=0;!predicate() && i<200;i++) await new Promise(resolve=>setTimeout(resolve,6))
  assert.ok(predicate())
}
const text = n => [n.text,...n.childNodes.map(text)].filter(Boolean).join('').trim()
async function fixture(t,extra={}) {
  const calls=[],visible=ref(true),busy=[]
  globalThis.fileQueryAPI={
    async drivers(id){return {drivers:[{engine:'duckdb',id:'db1',kind:'native',installed:id==='local'}]}},
    async DatabasePickQueryFile(driver){calls.push(['file',driver]);return file},
    async DatabaseReleaseQueryFile(token){calls.push(['close',token])},
    async DatabaseCancelFileQuery(token){calls.push(['stop',token])},
    async DatabaseQueryFilePage(token,q){calls.push(['get',token,q]);return response(!q.offset,q.offset)},
    ...extra,
  }
  const Component=await databaseComponent(t,'DatabaseFileQuery',{
    '../studio':'export const api=globalThis.fileQueryAPI, errorText=e=>e.message',
    './api':'export const db=globalThis.fileQueryAPI, localDatabaseID="local"',
  })
  const ui=mountClient(t,()=>visible.value?h(Component,{onBusy:v=>busy.push(v)}):null)
  t.after(()=>{delete globalThis.fileQueryAPI})
  const byType=type=>ui.all().filter(n=>n.type===type)
  const btn=name=>byType('button').find(el=>text(el)===name || el.props['aria-label']===name)
  const click=async name=>{btn(name).props.onClick();await nextTick()}
  const submit=async()=>{byType('form')[0].props.onSubmit({preventDefault(){}});await nextTick()}
  const hide=async()=>{visible.value=false;await nextTick()}
  await until(()=>btn('选择本机文件'))
  return {...ui,btn,click,byType,calls,busy,submit,hide}
}

test('quick file runs only on demand, limits mounted cells and uses actual page lengths in both directions',async t=>{
  const ui=await fixture(t)
  await ui.click('选择本机文件')
  await until(()=>ui.btn('读取文件'))
  assert.deepEqual(ui.calls,[['file','db1']])
  await ui.submit()
  await until(()=>ui.btn('下一页'))
  assert.equal(ui.byType('td').length,3*24)
  assert.equal(text(ui.byType('td')[1]),'NULL')
  await ui.click('后 24 列')
  assert.equal(ui.byType('td').length,3*5)
  ui.byType('td')[0].props.onClick()
  await nextTick()
  assert.equal(text(ui.byType('pre')[0]),'0.24')
  await ui.click('下一页')
  await until(()=>ui.btn('下一页').props.disabled)
  assert.equal(ui.calls.at(-1)[2].offset,3)
  assert.equal(ui.byType('pre').length,0)
  await ui.click('上一页')
  await until(()=>!ui.btn('下一页').props.disabled)
  assert.equal(ui.calls.at(-1)[2].offset,0)
  const group=ui.byType('select').find(el=>el.props['aria-label']==='分组统计')
  group.props['onUpdate:modelValue']('c2')
  await nextTick()
  assert.equal(ui.btn('下一页').props.disabled,true)
  assert.equal(ui.calls.length,4)
  await ui.submit()
  await until(()=>ui.busy.at(-1)===false)
  assert.equal(ui.calls.at(-1)[2].group,'c2')
  await ui.hide()
  assert.deepEqual(ui.calls.at(-1),['close','t1'])
})

test('wide files keep the last field selectable and grouping clears the previous sort without running a query', async t => {
  const columns = Array.from({length: 1000}, (_, i) => ({ name: 'field_' + i, type: 'VARCHAR' }))
  const requests = []
  const ui = await fixture(t, { async DatabaseQueryFilePage(_, filter) {
    requests.push(filter)
    return { columns, rows: [], elapsedMs: 1, more: false }
  } })
  await ui.click('选择本机文件')
  await until(() => ui.btn('读取文件'))
  assert.equal(ui.btn('读取文件').props.type, 'submit')
  await ui.submit()
  await until(() => ui.busy.at(-1) === false)
  const picker = label => ui.byType('select').find(v => v.props['aria-label'] === label).props
  const group = picker('分组统计')
  assert.deepEqual(group.options[0], { label: '不分组', value: '' })
  assert.equal(group.options.at(-1).value, 'field_999')
  picker('排序字段')['onUpdate:modelValue']('field_1')
  group['onUpdate:modelValue']('field_999')
  group.onChange('field_999')
  await nextTick()
  assert.equal(requests.length, 1)
  await ui.submit()
  assert.equal(requests[1].group, 'field_999')
  assert.equal(requests[1].order, '')
  group['onUpdate:modelValue']('')
  await nextTick()
  assert.equal(picker('排序字段').modelValue, '')
})

test('file query stop waits for active backend cleanup and never submits another page automatically',async t=>{
  const work=Promise.withResolvers(),ui=await fixture(t,{DatabaseQueryFilePage:()=>work.promise})
  await ui.click('选择本机文件')
  await until(()=>ui.btn('读取文件'))
  await ui.submit()
  await ui.click('停止')
  assert.equal(ui.busy.at(-1),true)
  assert.deepEqual(ui.calls.at(-1),['stop','t1'])
  work.reject(new Error('cancelled'))
  await until(()=>ui.role('alert').length)
  assert.equal(ui.busy.at(-1),false)
  assert.match(text(ui.role('alert')[0]),/停止/)
  assert.equal(ui.byType('table').length,0)
  await ui.hide()
  assert.deepEqual(ui.calls.at(-1),['close','t1'])
})

test('a delayed file cancel retains the previous page and cannot interrupt the next explicit read',async t=>{
  const work=Promise.withResolvers(),stop=Promise.withResolvers()
  let reads=0
  const ui=await fixture(t,{
    DatabaseQueryFilePage:async()=>++reads===2?work.promise:response(true),
    DatabaseCancelFileQuery:()=>stop.promise,
  })
  await ui.click('选择本机文件')
  await until(()=>ui.btn('读取文件'))
  await ui.submit()
  await until(()=>ui.btn('下一页'))
  await ui.click('下一页')
  await ui.click('停止')
  work.resolve(response(false,3))
  await new Promise(resolve=>setImmediate(resolve))
  assert.equal(ui.busy.at(-1),true)
  await ui.submit()
  assert.equal(reads,2)
  assert.equal(text(ui.byType('td')[0]),'0.0')
  stop.resolve()
  await until(()=>ui.busy.at(-1)===false)
  assert.match(text(ui.role('alert')[0]),/停止/)
  await ui.submit()
  assert.equal(reads,3)
})

test('unmount revokes late or in-flight file capabilities, including during native file selection',async t=>{
  const late=Promise.withResolvers()
  const a=await fixture(t,{DatabasePickQueryFile:()=>late.promise})
  await a.click('选择本机文件')
  await a.hide()
  late.resolve(file)
  await until(()=>a.calls.length)
  assert.deepEqual(a.calls,[['close','t1']])
  const slow=Promise.withResolvers()
  const b=await fixture(t,{DatabaseQueryFilePage:()=>slow.promise})
  await b.click('选择本机文件')
  await until(()=>b.btn('读取文件'))
  await b.submit()
  await b.hide()
  slow.resolve(response(false))
  await nextTick()
  assert.deepEqual(b.calls.slice(1),[['stop','t1'],['close','t1']])
})
