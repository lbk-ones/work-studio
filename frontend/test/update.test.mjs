import assert from 'node:assert/strict'
import test from 'node:test'
import { createPinia } from 'pinia'
import { h, nextTick } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

async function mountUpdates(t, api, storage = new Map()) {
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value),
  } })
  globalThis.updateMock = { api: { Agents: async () => [], ...api } }
  t.after(() => {
    if (previous) Object.defineProperty(globalThis, 'localStorage', previous)
    else delete globalThis.localStorage
    delete globalThis.updateMock
  })
  const studio = `export const { api } = globalThis.updateMock
    export const useStudio = () => ({ info: { updatesEnabled: true } }), errorText = e => e.message, copyText = () => {}`
  const mocks = {
    '../studio': studio, './studio': studio,
    '../update': `import { useUpdate } from '/src/update.ts'
      globalThis.updateMock.useUpdate = useUpdate
      export { useUpdate }`,
    '@wailsio/runtime': 'export const Browser = {}',
  }
  const Settings = await databaseComponent(t, '../views/Library', mocks)
  const Dialog = await databaseComponent(t, '../components/UpdateDialog', mocks)
  const pinia = createPinia()
  const client = mountClient(t, () => [h(Settings, { section: 'settings' }), h(Dialog)], app => {
    app.use(pinia)
    for (const name of ['Button', 'Checkbox', 'Dialog', 'Form', 'FormItem', 'Input', 'InputNumber', 'Switch', 'Tag']) {
      app.component('El' + name, (_, { attrs, slots }) => h(name, attrs, [slots.default?.(), slots.footer?.()]))
    }
  })
  const text = el => client.all(el).map(node => node.text).join('').trim()
  const find = (type, label) => client.all().find(el => el.type === type && (!label || text(el) === label))?.props
  const { useUpdate } = globalThis.updateMock
  return { update: useUpdate(pinia), reload: () => useUpdate(createPinia()), text, find }
}

test('检查更新默认只查正式版，手动和启动检查共享选择，切换后旧结果失效', async t => {
  const checks = [], downloads = []
  const { update, reload, find, text } = await mountUpdates(t, {
    CheckForUpdate: async include => {
      checks.push(include)
      return { version: include ? '1.1.0' : '1.0.1', prerelease: include, notes: '改进设置' }
    },
    DownloadUpdate: async () => downloads.push(true),
  })
  const checkbox = () => find('Checkbox', '包含预发布版')
  assert.equal(checkbox()['model-value'], false)
  await update.check(false)
  assert.equal(find('Dialog').title, '发现新版 v1.0.1')
  assert.doesNotMatch(text(), /预发布版可能不稳定/)
  await find('Button', '取消').onClick()
  checkbox()['onUpdate:modelValue'](true)
  await nextTick()
  assert.equal(find('Button', '查看更新'), undefined)
  assert.equal(update.status, '')
  await find('Button', '检查更新').onClick()
  assert.equal(find('Dialog').title, '发现新版 v1.1.0（预发布版）')
  assert.match(text(), /可用版本 v1\.1\.0（预发布版）.*预发布版可能不稳定/)
  await reload().check(false)
  assert.deepEqual(checks, [false, true, true])
  await find('Button', '取消').onClick()
  checkbox()['onUpdate:modelValue'](false)
  await update.install()
  assert.deepEqual(downloads, [])
  assert.equal(update.release, null)
  assert.equal(reload().includePrerelease, false)
})

test('无法持久化时保留本次选择，检查失败后修改选择会清除旧提示', async t => {
  const unavailable = () => { throw Error('storage disabled') }
  const checks = []
  const { update } = await mountUpdates(t, {
    CheckForUpdate: async include => { checks.push(include); throw Error('网络错误') },
  }, { get: unavailable, set: unavailable })
  await update.check(false)
  assert.equal(update.problem, '')
  update.setIncludePrerelease(true)
  await update.check()
  assert.deepEqual(checks, [false, true])
  assert.equal(update.problem, '网络错误')
  update.setIncludePrerelease(false)
  assert.equal(update.problem, '')
})

test('检查、下载、重启和待重试期间锁定选择，重试安装无需再次下载', async t => {
  const check = Promise.withResolvers(), download = Promise.withResolvers(), restart = Promise.withResolvers()
  let checks = 0, downloads = 0, restarts = 0
  const { update, find } = await mountUpdates(t, {
    CheckForUpdate() { checks++; return check.promise },
    DownloadUpdate() { downloads++; return download.promise },
    RestartForUpdate() { restarts++; return restart.promise },
  })
  const assertLocked = async stage => {
    await nextTick()
    assert.equal(update.stage, stage)
    assert.equal(find('Checkbox').disabled, true)
    assert.equal(find('Button', '检查更新').disabled, true)
    update.setIncludePrerelease(true)
    await update.check()
    assert.equal(update.includePrerelease, false)
    assert.equal(checks, 1)
  }
  const checking = update.check()
  await assertLocked('checking')
  check.resolve({ version: '1.1.0', prerelease: false })
  await checking
  const installing = find('Button', '下载并重启').onClick()
  await assertLocked('downloading')
  download.resolve()
  await assertLocked('restarting')
  restart.reject(Error('仍有构建在运行'))
  await installing
  await assertLocked('ready')
  await find('Button', '重试安装').onClick()
  assert.equal(downloads, 1)
  assert.equal(restarts, 2)
})
