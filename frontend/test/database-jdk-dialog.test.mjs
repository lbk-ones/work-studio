import test from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, shallowRef } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

const driver = (engine, version, port, requiredJava = 17) => ({
  engine, name: engine, id: engine + '@' + version, version, kind: version === 'builtin' ? 'builtin' : 'native',
  urlPrefix: 'jdbc:' + (engine === 'hive' ? 'hive2' : engine) + '://', port, requiredJava, agentJava: 17, installed: true,
})
const drivers = [driver('redis', 'builtin', 6379), driver('mysql', '8', 3306),
  driver('valkey', 'builtin', 6379), driver('opensearch', 'builtin', 9200),
  driver('hive', '4.2.1', 10000, 21), driver('hive', '4.1.0', 10000)]
const node = (id, managedJdk = true) => ({
  id, name: id, address: 'https://host', connection: 'ONLINE',
  capabilities: { database: { enabled: true, pooled: true, managedJdk, jdbcOptions: id !== 'legacy' } },
})
const profile = { id: 'p', name: 'private', host: 'db', port: 3306, database: 'test', user: 'user',
  agentId: 'a', engine: 'mysql', driverId: 'mysql@8', hasPassword: true }

async function form(t) {
  const settings = [], storage = new Map()
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: k => storage.get(k), setItem: (k, v) => storage.set(k, v), removeItem: k => storage.delete(k),
  } })
  const nodes = [node('a'), node('b'), node('legacy', false)]
  nodes[1].capabilities.database.nativeEngines = 'redis,valkey,opensearch'
  const jdks = {
    a: [{ version: 'jdk-21+1', major: 21 }, { version: 'other', major: 0 },
      { version: 'old', major: 11 }, { version: '/usr/bin/java', major: 21 }],
    b: [{ version: '17.0.5', major: 17 }],
  }
  const requests = []
  globalThis.jdkForm = {
    api: { Agents: async () => structuredClone(nodes) },
    db: {
      onProgress: () => () => {},
      drivers: async id => { requests.push(id); return { drivers, jdks: jdks[id] ?? [] } },
      save: async s => { settings.push(s); return s.profile },
      test: async s => { settings.push(s); return {} },
    },
  }
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, 'localStorage', previous)
    else delete globalThis.localStorage
    delete globalThis.jdkForm
  })
  const Dialog = await databaseComponent(t, 'ConnectionDialog', {
    '../components/Modal.vue': 'export default (_, { slots }) => [slots.default(), slots.footer()]',
    '../studio': 'export const { api } = globalThis.jdkForm, errorText = e => e.message, formatBytes = String',
    '@wailsio/runtime': 'export const Browser = {}',
    './api': "export const localDatabaseID = 'local', { db } = globalThis.jdkForm",
  })
  const props = shallowRef({ key: 0 })
  const { all } = mountClient(t, () => h(Dialog, props.value), app => {
    for (const name of ['button', 'checkbox', 'form', 'form-item', 'input', 'input-number', 'option', 'progress', 'radio', 'radio-group', 'select'])
      app.component('el-' + name, (props, { slots }) => h('mock-' + name, props, slots.default?.()))
  })
  await settle()
  const text = el => all(el).map(node => node.text).join('')
  const button = label => all().find(el => el.type.endsWith('button') && text(el) === label)
  const field = label => all().find(el => el.props['aria-label'] === label)
  const set = async (el, value) => { el.props['onUpdate:modelValue'](value); el.props.onChange?.(value); await settle() }
  const jdk = () => field('Agent 运行 JDK')
  const click = async el => { await el.props.onClick(); await settle() }
  return {
    settings, storage, jdks, requests, text, button, jdk, click, field,
    use: version => set(jdk(), version),
    to: id => set(all().find(el => el.props.placeholder === '选择节点'), id),
    reopen: async (profile, agentId) => { props.value = { profile, agentId, key: props.value.key + 1 }; await settle() },
  }
}

test('old Agents retain Redis but require explicit support for new native aliases', async t => {
  const { reopen, button, text } = await form(t)
  for (const engine of ['redis', 'valkey', 'opensearch']) {
    const saved = { ...profile, engine, driverId: engine + '@builtin', database: '', readOnly: false }
    await reopen(saved)
    assert.equal(button('测试连接').props.disabled, engine !== 'redis')
    if (engine !== 'redis') assert.match(text(), /尚未声明支持/)
    await reopen({ ...saved, agentId: 'b' })
    assert.equal(button('测试连接').props.disabled, false)
    await reopen({ ...saved, agentId: 'local' })
    assert.equal(button('测试连接').props.disabled, false)
  }
})

test('JDBC dialog adds custom names, preserves pasted options and rejects duplicate keys without erasing values', async t => {
  const { button, click, field, settings, text, reopen } = await form(t)
  field('JDBC 地址').props['onUpdate:modelValue']('jdbc:mysql://db/devdb?allowpublickeyretrieval=true')
  await settle()
  assert.equal(field('allowPublicKeyRetrieval').props['model-value'], 'true')
  const add = () => field('添加 JDBC 参数')
  assert.ok('allow-create' in add().props)
  add().props.onChange('cachePrepStmts')
  await settle()
  field('cachePrepStmts').props['onUpdate:modelValue']('true')
  await settle()
  add().props.onChange('CachePrepStmts')
  await settle()
  assert.match(text(), /重复的 JDBC 参数/)
  assert.equal(field('cachePrepStmts').props['model-value'], 'true')
  await click(button('测试连接'))
  await click(button('保存并连接'))
  assert.equal(settings.length, 2)
  for (const s of settings) assert.deepEqual(s.profile.options, { allowPublicKeyRetrieval: 'true', cachePrepStmts: 'true' })
  await reopen({ ...profile, agentId: 'local', options: { 'vendor.My-Option': 'test' } })
  assert.equal(field('vendor.My-Option').props['model-value'], 'test')
  assert.ok(add())
  await reopen({ ...profile, agentId: 'legacy' })
  assert.equal(add(), undefined)
  assert.match(text(), /额外 JDBC 参数需要升级/)
})

test('Agent JDK selection controls pasted URLs, driver compatibility, tests and saved profiles', async t => {
  const { button, jdk, click, use, field, storage, settings, text } = await form(t)
  assert.equal(jdk().props.modelValue, '')
  assert.deepEqual(jdk().children.map(el => el.props.value), ['', 'jdk-21+1', 'other'])
  await use('jdk-21+1')
  field('JDBC 地址').props['onUpdate:modelValue']('jdbc:hive2://host:10000/default')
  await settle()
  assert.equal(field('JDBC 驱动版本').props['model-value'], 'hive@4.2.1')
  assert.equal(button('测试连接').props.disabled, false)
  await click(button('测试连接'))
  assert.equal(settings[0].profile.jdkVersion, 'jdk-21+1')
  assert.equal(storage.size, 0)
  await use('')
  assert.match(text(), /当前驱动需要 JDK 21/)
  assert.equal(button('保存并连接').props.disabled, true)
  await use('other')
  assert.equal(button('测试连接').props.disabled, false)
  assert.match(text(), /连接时验证兼容性/)
  await use('jdk-21+1')
  await click(button('保存并连接'))
  assert.equal(settings[1].profile.jdkVersion, 'jdk-21+1')
  assert.deepEqual([...storage.values()], ['jdk-21+1'])
})

test('per-node defaults and drafts do not affect preexisting profiles, native clients or local JDBC', async t => {
  const { use, to, click, button, jdk, reopen, settings, storage } = await form(t)
  await use('jdk-21+1')
  await to('b')
  assert.equal(jdk().props.modelValue, '')
  await use('17.0.5')
  await to('a')
  assert.equal(jdk().props.modelValue, 'jdk-21+1')
  await click(button('保存'))
  await reopen(undefined, 'a')
  assert.equal(jdk().props.modelValue, 'jdk-21+1')
  await click(button('Redis'))
  assert.equal(jdk(), undefined)
  await click(button('保存'))
  assert.equal(settings.at(-1).profile.jdkVersion, undefined)
  await reopen(profile)
  assert.equal(jdk().props.modelValue, '')
  await click(button('保存'))
  assert.deepEqual([...storage.values()], ['jdk-21+1'])
  await reopen({ ...profile, agentId: 'local' })
  assert.equal(jdk(), undefined)
  await reopen(undefined, 'b')
  assert.equal(jdk().props.modelValue, '')
  await to('a')
  await use('')
  await click(button('保存'))
  assert.equal(storage.size, 0)
})

test('refresh and legacy Agents keep missing JDK choices visible and require an explicit fallback', async t => {
  const { jdks, requests, button, click, text, reopen, jdk, settings, field } = await form(t)
  await reopen({ ...profile, jdkVersion: 'jdk-21+1' })
  assert.equal(jdk().props.modelValue, 'jdk-21+1')
  jdks.a = null
  await click(field('刷新节点和驱动'))
  assert.deepEqual(requests, ['a', 'a', 'a'])
  assert.match(text(), /找不到所选的 JDK/)
  assert.equal(button('测试连接').props.disabled, true)
  assert.equal(button('保存并连接').props.disabled, true)
  await click(button('测试连接'))
  assert.equal(settings.length, 0)
  await click(button('改用自动'))
  await click(button('测试连接'))
  assert.equal(settings.at(-1).profile.jdkVersion, undefined)
  assert.equal(settings.at(-1).password, '')
  await reopen({ ...profile, agentId: 'legacy', jdkVersion: 'other' })
  assert.match(text(), /不支持指定 JDK/)
  assert.equal(button('测试连接').props.disabled, true)
  await click(button('改用自动'))
  assert.equal(button('测试连接').props.disabled, false)
})

test('a failed save leaves the previous JDK default intact and invalid saved defaults are ignored', async t => {
  const { storage, jdk, reopen, use, click, button, text } = await form(t)
  await use('jdk-21+1')
  await click(button('保存'))
  const [key] = storage.keys()
  assert.ok(key.endsWith('.a'))
  globalThis.jdkForm.db.save = async () => { throw new Error('保存失败') }
  await use('')
  await click(button('保存'))
  assert.match(text(), /保存失败/)
  assert.equal(storage.get(key), 'jdk-21+1')
  storage.set(key, '/path/to/java')
  await reopen(undefined, 'a')
  assert.equal(jdk().props.modelValue, '')
})

test('refresh reads an updated catalog once and ignores late replies from another Agent', async t => {
  const { jdks, requests, jdk, to, click, field } = await form(t)
  const options = () => jdk().children.map(el => el.props.value)
  const late = Promise.withResolvers()
  const read = globalThis.jdkForm.db.drivers
  globalThis.jdkForm.db.drivers = id => id === 'b' ? late.promise : read(id)
  await to('b')
  assert.deepEqual(options(), [''])
  await to('a')
  jdks.a = [{ version: 'new', major: 25 }]
  await click(field('刷新节点和驱动'))
  assert.deepEqual(requests, ['a', 'a', 'a'])
  assert.deepEqual(options(), ['', 'new'])
  late.resolve({ drivers: [], jdks: jdks.b })
  await settle()
  assert.deepEqual(options(), ['', 'new'])
  assert.equal(field('JDBC 驱动版本').props['model-value'], 'mysql@8')
})
