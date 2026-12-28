import test from 'node:test'
import assert from 'node:assert/strict'
import { h, nextTick } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { editorScope, defaultEditorScope, scopeRequest } from '../src/database/editorScope.ts'
import { metadataTemplate } from '../src/database/engineTemplate.ts'
import { clearScopeSelection, scopeSelection } from '../src/database/scopeSelection.ts'

const levels = engine => metadataTemplate(engine).namespaces
const spec = engine => editorScope(engine, levels(engine))

test('editor switches only levels supported by a live SQL session', () => {
  const target = { catalog: 'a.b', schema: 'c"d' }
  for (const engine of ['doris', 'starrocks', 'duckdb', 'trino']) {
    assert.deepEqual(scopeRequest(spec(engine), target), { action: 'setScope', ...target })
  }
  for (const engine of ['sqlserver', 'mysql', 'hive', 'clickhouse']) {
    assert.deepEqual(scopeRequest(spec(engine), target), { action: 'setScope', catalog: target.catalog })
  }
  for (const engine of ['postgresql', 'oracle', 'db2', 'h2']) {
    assert.deepEqual(scopeRequest(spec(engine), target), { action: 'setScope', schema: target.schema })
  }
  for (const engine of ['sqlite', 'redis', 'mongodb']) assert.equal(spec(engine), undefined)
  assert.equal(editorScope('generic', [{ kind: 'CATALOG', field: 'catalog' }]), undefined)
})

test('defaults respect server context, explicit choices, and browser selections before discovering databases', async () => {
  const doris = spec('doris')
  const empty = { schema: 'internal', catalog: '' }
  const saved = { schema: 'lake', catalog: 'daily' }
  const branch = { schema: 'internal', catalog: 'sales' }
  const unexpected = () => assert.fail('a known default must not require listing catalogs')
  assert.equal(await defaultEditorScope(doris, branch, '', saved, [], unexpected), undefined)
  assert.deepEqual(await defaultEditorScope(doris, empty, 'configured', saved, [branch], unexpected),
    { schema: 'internal', catalog: 'configured' })
  assert.equal(await defaultEditorScope(doris, empty, '', saved, [branch], unexpected), saved)
  assert.equal(await defaultEditorScope(doris, empty, '', undefined, [saved, branch], unexpected), branch)
  const discovered = await defaultEditorScope(doris, empty, '', undefined, [], async req => {
    assert.equal(req.action, 'catalogs')
    assert.equal(req.schema, 'internal')
    return { objects: [{ name: 'information_schema' }, { name: 'report' }] }
  })
  assert.deepEqual(discovered, { schema: 'internal', catalog: 'report' })
  const schema = await defaultEditorScope(spec('postgresql'), { catalog: 'shop', schema: '' }, 'shop', undefined, [], async req => {
    assert.equal(req.action, 'schemas')
    assert.equal(req.catalog, 'shop')
    return { objects: [{ name: 'pg_catalog' }, { name: 'audit' }, { name: 'public' }] }
  })
  assert.deepEqual(schema, { catalog: 'shop', schema: 'public' })
})

test('remembered SQL choice is independent of browsing filters and isolated by connection identity', t => {
  const storage = new Map()
  const old = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value), removeItem: key => storage.delete(key),
  } })
  t.after(() => { if (old) Object.defineProperty(globalThis, 'localStorage', old); else delete globalThis.localStorage })
  const options = (agentId, catalog) => scopeSelection({ id: 'id', agentId }, 'postgresql', levels('postgresql'), { catalog, schema: '' })
  const saved = options('local', 'shop')
  saved.rememberEditor({ catalog: 'shop', schema: 'sales' })
  saved.save([{ catalog: 'shop', schema: 'ops' }])
  assert.equal(saved.restore()[0].schema, 'ops')
  saved.save([])
  assert.equal(options('local', 'shop').editorDefault().schema, 'sales')
  assert.equal(options('remote', 'shop').editorDefault(), undefined)
  assert.equal(options('local', 'archive').editorDefault(), undefined)
  clearScopeSelection('id')
  assert.equal(saved.editorDefault(), undefined)
})

test('the editor picker commits the catalog and its database together, even for duplicate names', async t => {
  const Picker = await databaseComponent(t, 'ScopePicker', {
    '../studio': 'export const errorText = e => e.message',
    'element-plus': `export const ElPopover = {
      inheritAttrs: false, emits: ['before-enter', 'before-leave'],
      mounted() { this.$emit('before-enter') }, methods: { hide() { this.$emit('before-leave') } },
      render() { return [this.$slots.reference(), this.$slots.default()] }
    }`,
  })
  const paths = [], calls = []
  const { all, find } = mountClient(t, () => h(Picker, {
    modelValue: ['db'], action: 'catalogs', label: '数据库', disabled: false, revision: 0,
    schema: 'internal', catalog: 'db', execution: { parent: 'schema', independent: false, loading: false },
    request: async req => {
      calls.push([req.action, req.schema])
      return { objects: (req.action === 'schemas' ? ['internal', 'lake'] : ['db']).map(name => ({ name })) }
    },
    onSwitch: path => paths.push(path),
  }))
  const settle = async () => { await Promise.resolve(); await nextTick() }
  const item = name => all().find(el => el.props.title === name)
  await settle()
  assert.equal(item('db').props['aria-pressed'], true)
  find('scope-parent').props.onClick()
  await settle()
  item('lake').props.onClick()
  await settle()
  assert.equal(item('db').props['aria-pressed'], false)
  assert.deepEqual(paths, [])
  item('db').props.onClick()
  assert.deepEqual(calls, [['catalogs', 'internal'], ['schemas', undefined], ['catalogs', 'lake']])
  assert.deepEqual(paths, [{ schema: 'lake', catalog: 'db' }])
})
