import { test } from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, shallowRef } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import {
  agentIssue, middlewareDefaults, middlewareSettings, middlewareTargetChanged, middlewareTypes,
} from '../src/middleware/middlewareConnection.ts'

const model = engine => ({
  ...middlewareDefaults(engine), id:'', agentId:'local', name:'', host:'127.0.0.1', group:'', color:'', hasPassword:false,
})
const saved = { ...model('rabbitmq'), id:'profile', name:'Jobs', hasPassword:true, user:'operator', ssl:true, production:true }
const node = (id='one',connection='ONLINE') => ({
  id,name:id,connection,management:'MANAGED',address:'https://'+id,capabilities:{database:{enabled:true,nativeEngines:middlewareTypes.join(',')}},
})

test('middleware clients require protocol-specific credentials, scope and default ports', () => {
  assert.deepEqual(middlewareTypes.map(id=>middlewareDefaults(id).port),[9092,8848,15672,9876])
  const kafka=model('kafka')
  const build=(input,password='')=>middlewareSettings(input,undefined,password,false,true)
  assert.equal(build(kafka).profile.driverId,'kafka@builtin')
  assert.throws(()=>build({...kafka,user:'dev'},'pass'),/TLS/)
  assert.throws(()=>build({...kafka,ssl:true,user:'dev'}),/同时/)
  const tls=build({...kafka,ssl:true,user:'dev',readOnly:false,options:{foo:'bar'},jdkVersion:'v'},'pass')
  assert.equal(tls.profile.readOnly,true)
  assert.equal(tls.profile.options,undefined)
  assert.equal(tls.profile.jdkVersion,undefined)
  assert.equal(tls.password,'pass')
  assert.equal(build({...model('nacos'),database:''}).profile.database,'public')
  assert.throws(()=>build({...model('nacos'),user:'dev'}),/同时/)
  assert.throws(()=>build(model('rabbitmq')),/管理账号/)
  assert.equal(build({...model('rabbitmq'),database:'',user:'ops'},'p').profile.database,'/')
  assert.throws(()=>build({...model('rabbitmq'),user:'ops',database:'../vhost'},'p'),/虚拟主机/)
  assert.throws(()=>build(model('rocketmq'),'x'),/匿名/)
  assert.throws(()=>build({...kafka,engine:'mysql'}),/中间件/)
  for (const host of ['https://broker','a,b','broker:9092','user@host','bad\nhost','bad/path','[::1',':::1','abc:def:123'])
    assert.throws(()=>build({...kafka,host}),/主机名/)
  for (const port of [0,1.2,65536]) assert.throws(()=>build({...kafka,port}),/端口/)
  assert.equal(build({...kafka,host:'::1'}).profile.host,'::1')
  assert.equal(build({...kafka,host:'[2001:db8::1]'}).profile.host,'2001:db8::1')
  assert.throws(()=>build({...kafka,ssl:true,trustedCertificate:'-----BEGIN PRIVATE KEY-----'}),/公开证书/)
  const pem='-----BEGIN CERTIFICATE-----\r\nYWFh\r\n-----END CERTIFICATE-----'
  assert.equal(build({...kafka,ssl:true,trustedCertificate:pem}).profile.trustedCertificate,pem.replaceAll('\r','')+'\n')
  assert.equal(build({...kafka,trustedCertificate:pem}).profile.trustedCertificate,'')
})

test('saved credentials never follow a different identity and can still be deleted offline', () => {
  const settings=(patch,password='',clear=false,connecting=true)=>middlewareSettings({...saved,...patch},saved,password,clear,connecting)
  assert.equal(middlewareTargetChanged({...saved,name:'new',group:'group',production:false},saved),false)
  assert.equal(settings({name:'new'}).password,'')
  for(const patch of [{agentId:'elsewhere'},{host:'remote'},{port:1234},{database:'app'},{user:'other'},{ssl:false},
    {trustedCertificate:'-----BEGIN CERTIFICATE-----\nYWFh\n-----END CERTIFICATE-----\n'}]){
    assert.ok(middlewareTargetChanged({...saved,...patch},saved))
    assert.throws(()=>settings(patch),/目标已变更/)
    assert.equal(settings(patch,'replaced').password,'replaced')
  }
  const cleared=settings({host:'other'},'discarded',true,false)
  assert.equal(cleared.clearPassword,true)
  assert.equal(cleared.password,'')
  assert.throws(()=>settings({},'',true,true),/管理账号/)
  assert.match(agentIssue(node('a','OFFLINE')),/离线/)
  assert.match(agentIssue({...node(),address:'http://insecure'}),/HTTPS/)
  assert.match(agentIssue({...node(),capabilities:{}}),/中转/)
  assert.match(agentIssue({...node(),management:'REVOKED'}),/失效/)
})

async function create(t,profile){
  const requests=[],tests=[],saves=[],events=[]
  const db=globalThis.middlewareTestDb={
    drivers:async id=>{requests.push(id);throw new Error('unnecessary driver lookup')},
    save:async settings=>{saves.push(settings);return {...settings.profile,id:'profile'}},
    test:settings=>{tests.push(settings);return Object.assign(Promise.resolve({product:'Test',version:'1'}),{cancel(){}})},
  }
  t.after(()=>{delete globalThis.middlewareTestDb})
  const dialog=await databaseComponent(t,'../middleware/MiddlewareConnection',{
    '../components/Modal.vue':'export default (_, {slots}) => [slots.default(),slots.footer()]',
    '../studio':'export const errorText=e=>e.message',
    '../database/api':'export const localDatabaseID="local",db=globalThis.middlewareTestDb',
  })
  const agents=shallowRef([node(),node('two'),node('offline','OFFLINE'),{...node('gone'),management:'REVOKED'}])
  const {all}=mountClient(t,()=>h(dialog,{profile,agents:agents.value,onClose:()=>events.push('close'),onSaved:(p,connect)=>events.push([p,connect])}),app=>{
    for (const name of ['button','checkbox','form','form-item','input','input-number','option','select']) {
      app.component('el-'+name,(props,{slots})=>h('mock-'+name,props,slots.default?.()))
    }
  })
  await settle()
  const text=el=>all(el).map(n=>n.text).join('')
  const target=(kind,label)=>all().find(n=>n.type==='mock-'+kind&&text(n)===label)
  const button=label=>target('button',label)
  const field=name=>all().find(n=>n.props['aria-label']===name)
  const click=async el=>{await el.props.onClick();await settle()}
  const set=async(el,value)=>{el.props['onUpdate:modelValue'](value);await settle()}
  return {all,db,requests,saves,tests,events,agents,text,button,field,click,set,
    check:label=>target('checkbox',label),select:id=>click(all().find(n=>n.props['data-engine']===id))}
}

test('editor preserves saved labels, never populates password, and saves only after a replacement or explicit deletion',async t=>{
  const {field,click,set,events,saves,tests,button,text,check,agents}=await create(t,saved)
  assert.equal(field('密码').props.modelValue,'')
  assert.match(field('密码').props.placeholder,/留空保留/)
  assert.equal(field('虚拟主机').props.modelValue,'/')
  await click(button('测试连接'))
  assert.match(text(),/连接成功/)
  assert.equal(tests.length,1)
  assert.equal(saves.length,0)
  await set(field('主机'),'elsewhere')
  await click(button('保存并连接'))
  assert.match(text(),/目标已变更/)
  assert.equal(saves.length,0)
  await set(field('密码'),'new-secret')
  await set(field('连接方式'),'one')
  assert.equal(field('密码').props.modelValue,'')
  assert.match(text(),/移除刚输入/)
  await set(field('密码'),'other-secret')
  agents.value=[{...node(),address:'https://new-address'}]
  await settle()
  assert.equal(field('密码').props.modelValue,'')
  await set(check('清除原密码'),true)
  await click(button('保存'))
  assert.equal(saves[0].clearPassword,true)
  assert.equal(saves[0].profile.agentId,'one')
  assert.equal(events[0][1],false)
  assert.equal(saved.host,'127.0.0.1')
})

test('switching products resets defaults, requires RabbitMQ auth, and allows saving a read-only connection for immediate use',async t=>{
  const {field,click,set,events,saves,button,text,select,check}=await create(t)
  assert.equal(field('端口').props.modelValue,9092)
  assert.match(text(),/明文/)
  await select('nacos')
  assert.equal(field('端口').props.modelValue,8848)
  assert.equal(field('命名空间 ID').props.modelValue,'public')
  await select('rocketmq')
  assert.equal(field('用户名'),undefined)
  assert.equal(field('密码'),undefined)
  assert.equal(field('端口').props.modelValue,9876)
  await select('rabbitmq')
  assert.equal(field('端口').props.modelValue,15672)
  await click(button('保存并连接'))
  assert.match(text(),/管理账号/)
  assert.equal(events.length,0)
  await set(check('启用 TLS'),true)
  await set(field('信任证书'),'-----BEGIN CERTIFICATE-----\nYWJj\n-----END CERTIFICATE-----')
  await set(field('用户名'),'admin')
  await set(field('密码'),'secret')
  await click(button('保存并连接'))
  assert.equal(saves.length,1)
  assert.equal(saves[0].profile.ssl,true)
  assert.equal(saves[0].profile.readOnly,true)
  assert.equal(saves[0].profile.driverId,'rabbitmq@builtin')
  assert.equal(saves[0].password,'secret')
  assert.ok(events[0][1])
})

test('offline editing, exact Agent capabilities and cancellation never trigger an unintended connection',async t=>{
  const {field,click,set,events,saves,button,text,db,agents,requests}=await create(t)
  await set(field('连接方式'),'offline')
  assert.ok(button('测试连接').props.disabled)
  assert.equal(button('保存').props.disabled,false)
  assert.match(text(),/离线/)
  agents.value=[
    {...node(),capabilities:{database:{enabled:true}}},
    {...node('two'),capabilities:{database:{enabled:true,nativeEngines:'redis,kafka-legacy,nacos'}}},
  ]
  await set(field('连接方式'),'one')
  assert.ok(button('保存并连接').props.disabled)
  await set(field('连接方式'),'two')
  assert.match(text(),/升级 Agent/)
  assert.ok(button('保存并连接').props.disabled)
  agents.value=[node('two')]
  await settle()
  assert.equal(button('测试连接').props.disabled,false)
  assert.deepEqual(requests,[])
  await set(field('连接方式'),'local')
  let canceled=false
  db.test=()=>{
    let reject
    const delayed=new Promise((_,r)=>{reject=r})
    delayed.cancel=()=>{canceled=true;reject(new Error('cancelled'))}
    return delayed
  }
  const pending=button('测试连接').props.onClick()
  await settle()
  assert.ok(button('保存').props.disabled)
  await click(button('停止'))
  await pending
  assert.ok(canceled)
  assert.doesNotMatch(text(),/连接成功|cancelled/)
  assert.equal(events.length+saves.length,0)
})
