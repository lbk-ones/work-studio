import assert from 'node:assert/strict'
import test from 'node:test'
import { setImmediate as settle } from 'node:timers/promises'
import { h, nextTick, reactive, ref } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'

async function shell(t) {
  const events = new Map(), calls = []
  const store = reactive({ info: { platform: 'windows', tray: true, quitOnClose: false }, refresh() {}, tell: assert.fail })
  const fixture = globalThis.shellMock = {
    store, minimised: true,
    api: { Info: async () => store.info, Quit: async action => calls.push(action) },
    Events: {
      On(name, callback) { events.set(name, callback); return () => events.delete(name) },
      Emit: async (name, active) => calls.push([name, active]),
    },
    Window: {
      IsMaximised: async () => false,
      Show: async () => calls.push('show'),
      IsMinimised: async () => fixture.minimised,
      UnMinimise: async () => { fixture.minimised = false; calls.push('restore') },
      Focus: async () => calls.push('focus'),
    },
  }
  const children = ['AppSidebar', 'WindowControls', 'ImportDialog', 'RunDialog', 'UpdateDialog', 'TerminalSessionBar', 'ClientSignature']
  const App = await databaseComponent(t, '../App', {
    ...Object.fromEntries(children.map(name => ['./components/' + name + '.vue', 'export default () => null'])),
    './components/Modal.vue': 'export default (_, {slots}) => slots.default()',
    './studio': 'export const { api } = globalThis.shellMock, useStudio = () => globalThis.shellMock.store, errorText = e => e.message',
    './database/recoveryLifecycle': `import * as recovery from '/src/database/recoveryLifecycle.ts'
      globalThis.shellMock.register = recovery.registerRecovery
      export const {flushRecoveries, onRecoveryActive} = recovery`,
    './update': 'export const useUpdate = () => ({})',
    './terminalWorkspace': 'export const useTerminalNavigation = () => ({}), useTerminalWorkspace = () => ({})',
    'vue-router': 'export const useRoute = () => ({path:"/", meta:{}}), useRouter = () => ({})',
    '@wailsio/runtime': 'export const { Events, Window } = globalThis.shellMock',
  })
  const previous = globalThis.window
  globalThis.window = new EventTarget()
  const visible = ref(true)
  const view = mountClient(t, () => visible.value ? h(App) : null, app => {
    app.component('ElConfigProvider', (_, { slots }) => slots.default())
    app.component('ElButton', (_, { attrs, slots }) => h('button', attrs, slots.default()))
    app.component('RouterView', () => null)
  })
  t.after(() => {
    if (previous === undefined) delete globalThis.window
    else globalThis.window = previous
    delete globalThis.shellMock
  })
  await settle()
  const text = el => view.all(el).map(node => node.text).join('').trim()
  const button = label => view.all().find(el => el.type === 'button' && text(el) === label).props
  assert.deepEqual(calls.splice(0), [['studio:recovery-active', false]])
  return { ...fixture, calls, events, button, text, visible }
}

test('托盘退出遇到草稿保存失败时还原最小化窗口，重试成功才退出', async t => {
  const { events, calls, store, register, text, button } = await shell(t)
  let fail = true
  const remove = register(async () => {
    calls.push('save')
    if (fail) throw new Error('写入失败')
  })
  assert.deepEqual(calls.splice(0), [['studio:recovery-active', true]])
  events.get('studio:flush-quit')()
  events.get('studio:flush-quit')()
  await settle()
  assert.deepEqual(calls.splice(0), ['save', 'show', 'restore', 'focus'])
  assert.equal(store.closeRequest, 'quit')
  assert.match(text(), /写入失败/)
  await button('退出程序').onClick()
  assert.deepEqual(calls.splice(0), ['save', 'show', 'focus'])
  fail = false
  await button('退出程序').onClick()
  assert.deepEqual(calls.splice(0), ['save', 'quit'])
  assert.equal(store.closeRequest, undefined)
  remove()
  assert.deepEqual(calls, [['studio:recovery-active', false]])
})

test('失败后选择返回保留工作区，只有显式放弃才跳过再次保存', async t => {
  const { events, calls, register, button, store, text } = await shell(t)
  const remove = register(async () => { calls.push('save'); throw new Error('写入失败') })
  events.get('studio:flush-quit')()
  await settle()
  await button('返回').onClick()
  await nextTick()
  assert.equal(store.closeRequest, undefined)
  assert.doesNotMatch(text(), /写入失败/)
  assert.equal(calls.includes('quit'), false)
  events.get('studio:flush-quit')()
  await settle()
  assert.equal(calls.filter(c => c === 'save').length, 2)
  calls.length = 0
  await button('放弃本次保存并退出').onClick()
  assert.deepEqual(calls, ['quit'])
  remove()
})

test('按设置隐藏到托盘时继续运行，卸载外壳后移除退出监听', async t => {
  const { events, calls, register, visible, button } = await shell(t)
  const remove = register(async () => calls.push('save'))
  events.get('studio:close-request')()
  await nextTick()
  await button('隐藏到托盘').onClick()
  assert.deepEqual(calls.splice(0), [['studio:recovery-active', true], 'tray'])
  visible.value = false
  await nextTick()
  remove()
  assert.equal(events.size, 0)
  assert.deepEqual(calls, [])
})
