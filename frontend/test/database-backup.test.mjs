import assert from 'node:assert/strict'
import test from 'node:test'
import { h, nextTick, shallowRef } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const profile = (id, engine='mysql', extra={}) => ({id, engine, name: id+' name', database:'shop', agentId:'local', ...extra})
const archive = {
  id:'a91ab312a1111111', profileId:'old', engine:'mysql', name:'old', action:'backup', available:true, scope:'shop',
  started:1, finished:2, rows:5, bytes:1000, tables:2, total:2, status:'success', sha256:'012345',
}
const running = action => ({...archive, id:'new', action, available:false, status:'running'})
const flush = async () => { await new Promise(resolve => setImmediate(resolve)); await nextTick() }

async function panel(t, opts={}) {
  const state = {directory:'record-store', records:opts.archives || [archive], schedules:null, review:null, problem:''}
  const calls=[], busy=[], profiles=shallowRef(opts.profiles ?? [
    profile('dev'), profile('ro','mysql',{readOnly:true}), profile('prod','mysql',{production:true,agentId:'node'}),
    profile('pg','postgresql'), profile('other','h2'),
  ])
  let reads=0
  globalThis.backupTest = {
    async DatabaseBackups(){ reads++; return structuredClone(state) },
    async DatabaseBackupStart(req) {
      calls.push(req)
      state.records.unshift({...running(req.action), status:req.action==='preview'?'success':'running'})
      if(req.action==='preview') state.review={
        id:'once',previewId:'new',archiveId:archive.id,profileId:req.profileId,scope:req.scope,database:req.scope,production:true,
        confirmation:'生产恢复 prod name / db2', rows:5, tables:['p','c'], ddl:['CREATE TABLE p (i int)'],
        warning:'MySQL 建表单独提交',expires:Date.now()+100000,
      }
      else state.review=null
      return 'new'
    },
    async DatabaseBackupDefinition(id,i) { calls.push(['read',id,i]); return {tables:['p','c'],ddl:'<script>definition '+i+'</script>'} },
    async DatabaseBackupCancel(id){calls.push(['cancel',id]);state.records[0].status='cancelled'},
    async DatabaseBackupDelete(id){calls.push(['delete',id]);state.records[0].available=false},
    async DatabaseBackupScheduleAdd(plan){calls.push(plan);state.schedules=[{...plan,id:'plan',next:Date.now()+123456}]},
    async DatabaseBackupScheduleRemove(id){calls.push(['remove',id]);state.schedules=null},
    ...opts.api,
  }
  const Backup=await databaseComponent(t,'DatabaseBackup',{
    '../studio':'export const errorText=e=>e.message, api=globalThis.backupTest',
    './api':'export const localDatabaseID="local"',
  })
  const ui=mountClient(t,()=>h(Backup,{profiles:profiles.value,agents:new Map([['node','Agent']]),initialProfile:'ro',onBusy:b=>busy.push(b)}))
  t.after(()=>{delete globalThis.backupTest})
  await flush()
  const label=name=>ui.all().find(el=>el.props['aria-label']===name)
  const button=name=>ui.all().find(n=>n.type==='button' && (n.text===name || n.childNodes.some(el=>el.text?.trim()===name)))
  const click=async name=>{
    const el=button(name)
    assert.ok(el,'No button '+name)
    assert.ok(!el.props.disabled,'Disabled '+name)
    await el.props.onClick()
    await flush()
  }
  const change=async(name,value)=>{
    const el=label(name)
    assert.ok(el,'No control '+name)
    assert.ok(!el.props.disabled,'Disabled '+name)
    el.props['onUpdate:modelValue']?.(value)
    await el.props.onChange?.(value)
    await nextTick()
  }
  const content=()=>ui.all().map(el=>el.text).join('')
  return {...ui,click,button,change,label,content,state,calls,busy,profiles,reads:()=>reads}
}
test('a read-only profile can start an explicit backup, progress can be cancelled, no extra idle reads', async t=>{
  const ui=await panel(t)
  assert.equal(ui.label('源连接').props.modelValue,'ro')
  assert.equal(ui.label('源范围').props.modelValue,'shop')
  assert.deepEqual(ui.label('源连接').options.map(o=>o.props.value),['','dev','ro','prod','pg'])
  await ui.change('指定表','p\np')
  assert.equal(ui.button('开始备份').props.disabled,true)
  await ui.change('指定表',' p \r\nc\n\n')
  assert.equal(ui.reads(),1)
  await ui.click('开始备份')
  assert.equal(ui.calls[0].profileId,'ro')
  assert.deepEqual(ui.calls[0].tables,['p','c'])
  assert.equal(ui.calls[0].scope,'shop')
  assert.equal(ui.calls[0].action,'backup')
  assert.equal(ui.busy.at(-1),false)
  assert.equal(ui.button('校验').props.disabled,true)
  await ui.click('取消任务')
  assert.deepEqual(ui.calls.at(-1),['cancel','new'])
  assert.match(ui.content(),/已取消/)
  await ui.click('立即备份')
  await ui.change('源连接','pg')
  assert.equal(ui.label('源范围').props.modelValue,'public')
  assert.equal(ui.label('指定表').props.modelValue,'')
})
test('offline verification and authenticated DDL work without any saved connection, deletion requires precise id',async t=>{
  const ui=await panel(t,{profiles:[]})
  await ui.click('查看定义')
  assert.match(ui.content(),/<script>definition 0<\/script>/)
  assert.equal(ui.all().some(n=>n.type==='script'),false)
  await ui.change('查看备份表',1)
  assert.deepEqual(ui.calls.at(-1),['read',archive.id,1])
  await ui.click('恢复')
  assert.match(ui.content(),/只读连接不能恢复/)
  assert.equal(ui.button('只读预检').props.disabled,true)
  await ui.click('校验')
  assert.equal(ui.calls.at(-1).action,'verify')
  assert.equal(ui.calls.at(-1).archiveId,archive.id)
  await ui.click('取消任务')
  await ui.click('删除')
  await ui.change('删除确认','bad')
  assert.equal(ui.button('永久删除').props.disabled,true)
  await ui.change('删除确认',archive.id.slice(0,8))
  await ui.click('永久删除')
  assert.deepEqual(ui.calls.at(-1),['delete',archive.id])
})
test('scheduling requires explicit creation, a valid retention count and confirmed removal',async t=>{
  const ui=await panel(t)
  await ui.click('每日计划')
  await ui.change('保留份数',31)
  assert.equal(ui.button('创建每日计划').props.disabled,true)
  await ui.change('保留份数',2)
  await ui.change('本机每日时间','01:24')
  assert.deepEqual(ui.calls,[])
  await ui.click('创建每日计划')
  assert.deepEqual(ui.calls[0],{id:'',name:'',profileId:'ro',scope:'shop',tables:[],at:'01:24',keep:2,next:0})
  await ui.click('移除计划')
  assert.equal(ui.calls.length,1)
  await ui.click('确认移除计划')
  assert.deepEqual(ui.calls.at(-1),['remove','plan'])
  assert.equal(ui.button('移除计划'),undefined)
})
async function preview(ui) {
  await ui.click('记录与恢复')
  await ui.click('恢复')
  assert.deepEqual(ui.label('目标连接').options.map(el=>el.props.value),['','dev','prod'])
  assert.equal(ui.button('只读预检').props.disabled,true)
  await ui.change('目标连接','prod')
  await ui.change('目标范围','db2')
  await ui.change('创建缺失表',true)
  await ui.click('只读预检')
}
test('production restore shows DDL, requires exact challenge, runs once and locks navigation until completion',async t=>{
  const ui=await panel(t)
  await preview(ui)
  assert.equal(ui.calls[0].action,'preview')
  assert.equal(ui.calls[0].createMissing,true)
  assert.equal(ui.label('待执行建表语句').text,'CREATE TABLE p (i int)')
  assert.match(ui.content(),/生产环境/)
  assert.match(ui.content(),/MySQL 建表单独提交/)
  await ui.change('恢复确认','生产恢复 prod name / db2 ')
  assert.equal(ui.button('确认恢复').props.disabled,true)
  await ui.button('确认恢复').props.onClick()
  assert.equal(ui.calls.length,1)
  await ui.change('恢复确认','生产恢复 prod name / db2')
  await ui.click('确认恢复')
  assert.deepEqual(ui.calls[1],{action:'restore',profileId:'prod',archiveId:archive.id,scope:'db2',createMissing:true,
    reviewId:'once',confirmation:'生产恢复 prod name / db2',tables:[]})
  assert.equal(ui.busy.at(-1),true)
  assert.equal(ui.button('确认恢复'),undefined)
  await ui.click('取消任务')
  assert.equal(ui.busy.at(-1),false)
})
test('a replacement approval clears typed text and a different preview of the same target cannot be used',async t=>{
  const ui=await panel(t)
  await preview(ui)
  const confirm = '生产恢复 prod name / db2'
  await ui.change('恢复确认',confirm)
  ui.state.review.id='replacement'
  await ui.click('刷新')
  assert.equal(ui.label('恢复确认').props.modelValue,'')
  assert.equal(ui.button('确认恢复').props.disabled,true)
  await ui.change('恢复确认',confirm)
  const submit=ui.button('确认恢复').props.onClick
  ui.state.review={...ui.state.review,id:'other-approval',previewId:'other-job'}
  ui.state.records.unshift({...running('preview'),id:'other-job',status:'success'})
  await ui.click('刷新')
  assert.equal(ui.button('确认恢复'),undefined)
  await submit()
  assert.ok(ui.calls.every(c=>c.action==='preview'))
})

test('a restore waiting for a refresh checks the authorization again before dispatch',async t=>{
  const ui=await panel(t)
  await preview(ui)
  await ui.change('恢复确认','生产恢复 prod name / db2')
  const read=Promise.withResolvers()
  const api=globalThis.backupTest, original=api.DatabaseBackups
  api.DatabaseBackups=()=>read.promise
  const refresh=ui.button('刷新').props.onClick()
  const submit=ui.button('确认恢复').props.onClick()
  api.DatabaseBackups=original
  ui.state.review.id='different'
  read.resolve(structuredClone(ui.state))
  await Promise.all([refresh,submit])
  assert.match(ui.content(),/恢复预检已变化/)
  assert.ok(ui.calls.every(c=>c.action==='preview'))
})

test('editing a reviewed target or losing its write permission invalidates confirmation',async t=>{
  const ui=await panel(t)
  await preview(ui)
  await ui.change('恢复确认','生产恢复 prod name / db2')
  await ui.change('创建缺失表',false)
  await ui.change('创建缺失表',true)
  assert.equal(ui.button('确认恢复'),undefined)
  await ui.click('只读预检')
  assert.equal(ui.label('恢复确认').props.modelValue,'')
  await ui.change('目标范围','other')
  assert.equal(ui.button('确认恢复'),undefined)
  await ui.change('目标范围','db2')
  await ui.click('只读预检')
  ui.profiles.value=ui.profiles.value.map(p=>({...p,readOnly:true}))
  await nextTick()
  assert.equal(ui.button('确认恢复'),undefined)
  assert.equal(ui.button('只读预检').props.disabled,true)
  assert.ok(ui.calls.every(c=>c.action==='preview'))
})
test('a stale preview from another panel, a failed request and missing state cannot authorize restore',async t=>{
  const ui=await panel(t,{api:{async DatabaseBackupStart(){throw new Error('只读检查失败')}}})
  ui.state.review={id:'not-mine',archiveId:archive.id,profileId:'prod',scope:'db2',expires:Date.now()+5000}
  await preview(ui)
  assert.match(ui.content(),/只读检查失败/)
  assert.equal(ui.button('确认恢复'),undefined)
  assert.equal(ui.busy.at(-1),false)
  ui.state.records=null
  ui.state.schedules=null
  await ui.click('刷新')
  assert.match(ui.content(),/暂无记录/)
})

test('portable export requires a separate strong confirmed password, clears it before the native dialog resolves, and accepts no path',async t=>{
  const selection=Promise.withResolvers(),calls=[]
  const ui=await panel(t,{profiles:[],api:{DatabaseBackupExport(...args){calls.push(args);return selection.promise}}})
  await ui.click('导出便携备份')
  const chosen='Sample-Only-Backup-987!'
  assert.equal(ui.label('便携备份口令').props.type,'password')
  assert.equal(ui.label('再次输入口令').props.type,'password')
  await ui.change('便携备份口令','weak')
  await ui.change('再次输入口令','weak')
  assert.equal(ui.button('选择位置并导出').props.disabled,true)
  await ui.change('便携备份口令',chosen)
  assert.equal(ui.button('选择位置并导出').props.disabled,true)
  await ui.change('再次输入口令',chosen)
  const work=ui.click('选择位置并导出')
  await flush()
  assert.equal(ui.busy.at(-1),true)
  assert.deepEqual(calls,[[archive.id,chosen]])
  assert.equal(ui.label('便携备份口令').props.modelValue,'')
  assert.equal(ui.label('再次输入口令').props.modelValue,'')
  assert.equal(ui.content().includes(chosen),false)
  selection.resolve('')
  await work
  assert.equal(ui.busy.at(-1),false)
  assert.equal(ui.button('选择位置并导出').props.disabled,true)
  assert.deepEqual(ui.calls,[])
})

test('portable import can run entirely offline, does not echo RPC errors or trigger a database operation',async t=>{
  const secret='临时生成独立的测试口令不是凭据2026!',calls=[]
  const ui=await panel(t,{profiles:[],archives:[],api:{async DatabaseBackupImport(...args){
    calls.push(args)
    if(calls.length===1)throw new Error('Native error with '+args[0])
    return 'imported'
  }}})
  await ui.click('导入便携备份')
  assert.equal(ui.label('再次输入口令'),undefined)
  await ui.change('便携备份口令',secret)
  await ui.click('选择文件并导入')
  assert.match(ui.content(),/无法启动便携备份/)
  assert.equal(ui.content().includes(secret),false)
  assert.equal(ui.label('便携备份口令').props.modelValue,'')
  await ui.change('便携备份口令',secret)
  await ui.click('选择文件并导入')
  assert.equal(ui.label('便携备份口令'),undefined)
  assert.deepEqual(calls,[[secret],[secret]])
  assert.deepEqual(ui.calls,[])
})

test('a portable archive can only target pre-existing empty tables, including when an event is replayed',async t=>{
  const ui=await panel(t,{archives:[{...archive,action:'import',profileId:'',name:''}]})
  await ui.click('记录与恢复')
  await ui.click('恢复')
  await ui.change('目标连接','prod')
  assert.equal(ui.label('创建缺失表').props.disabled,true)
  assert.match(ui.content(),/便携备份只允许恢复到已有的同构空表/)
  ui.label('创建缺失表').props['onUpdate:modelValue'](true)
  await nextTick()
  await ui.click('只读预检')
  assert.deepEqual(ui.calls,[])
  ui.label('创建缺失表').props['onUpdate:modelValue'](false)
  await ui.click('只读预检')
  assert.equal(ui.calls[0].createMissing,false)
  assert.equal(ui.calls[0].action,'preview')
})
