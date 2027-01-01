import { test } from 'node:test'
import assert from 'node:assert/strict'
import { setTimeout as pause } from 'node:timers/promises'
import { h, nextTick } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { lineageLimits, lineageRequest } from '../src/database/lineageRequest.ts'
import { parseLineageSQL } from '../src/database/lineageSQL.ts'
import { lineageScope, traceColumn, viewSource } from '../src/database/columnLineage.ts'

const table = (name, schema = 'sales', type = 'TABLE') => ({ name, schema, catalog:'shop', type, comment:'' })
const child = table('child')
const other = table('child', 'archive')
const parent = table('parent', 'actors')
const item = table('item')
const view = table('v_child', 'sales', 'VIEW')
const reply = (columns = [], extra = {}) => ({
  columns: columns.map(name => ({ name })), dependencies: [], message:'', foreignKeys: [], objects: [], ddl:'',
  nativeDdl: false, more:false, truncated:false, ...extra,
})
const key = (target, columns = ['tenant','parent_id'], referencedColumns = ['partition','id']) => ({
  name:'fk_' + target.name, table: target.name, schema:target.schema, catalog:target.catalog, columns, referencedColumns,
})
const descriptions = new Map([
  [child,reply(['id','tenant','parent_id'], {foreignKeys:[key(parent)]})],
  [other,reply(['id','tenant','parent_id'])],
  [parent,reply(['partition','id'])],
  [item,reply(['ref', 'owner'])],
  [view,reply(['owner','tenant'],{dependencies:[child]})],
])
const body = 'CREATE VIEW sales.v_child AS\n SELECT c.parent_id AS owner,\n c.tenant\n FROM child c;\nCOMMENT ON VIEW sales.v_child IS \'private\';'
const script = (sql, id = 1, context = child) => ({ id, title:'query ' + id, kind:'query', sql, context })
function fixture(extra = {}) {
  const sent = []
  const opts = {
    engine:'postgresql', root:child, column:'parent_id', description:descriptions.get(child),
    scripts:[], reverse:true,
    async load(root,incoming) {
      assert.equal(root,child)
      assert.equal(incoming,true)
      sent.push({ action:'exportedKeys' })
      return reply([],{foreignKeys:[key(item,['ref','owner'],['id','parent_id'])]})
    },
    async read(input) {
      const request = lineageRequest(input)
      sent.push(request)
      const target = [...descriptions.keys()].find(obj => obj.name === request.table &&
        obj.schema === request.schema && obj.catalog === request.catalog)
      if (request.action === 'tables') return reply([],{ objects: request.table ? (target ? [target] : []) : [view] })
      if (request.action === 'describe') return descriptions.get(target) ?? reply()
      if (request.action === 'ddl' && target === view) return reply([],{ nativeDdl:true, ddl:body })
      throw new Error('unexpected metadata call')
    }, ...extra,
  }
  return { opts, sent, run: (signal = new AbortController().signal) => traceColumn(opts,signal) }
}

test('workspace reconstructs bounded metadata only and rejects every executable or unrelated field', () => {
  const base = { action:'describe', table:'x', schema:'a', objectType:'TABLE' }
  assert.deepEqual(lineageRequest(base), { ...base, catalog:'', timeout:5 })
  assert.equal(lineageRequest({ action:'tables', catalog:'db', table:'name' }).limit,2)
  assert.equal(lineageRequest({ action:'tables', schema:'s', objectType:'VIEW' }).limit,lineageLimits.views)
  assert.equal(lineageRequest({ ...base, action:'ddl', objectType:'MATERIALIZED VIEW' }).action,'ddl')
  for (const forbidden of [
    {action:'query'}, {action:'ddl'}, {action:'tables', objectType:'VIEW'}, {action:'objects'},
    {objectType:'FUNCTION'}, {objectType:'table'}, {sql:''}, {sql:'DELETE FROM x'}, {params:[]},
    {edits:[]}, {lane:'meta'}, {search:'x'}, {limit:1}, {offset:0}, {cursor:'secret'}, {workerId:'secret'},
    {table:''}, {table:'x\0y'}, {table:'x'.repeat(513)}, {catalog:[]}, {schema:1},
  ]) assert.throws(() => lineageRequest({ ...base, ...forbidden }), /仅允许/)
  assert.throws(() => lineageRequest({ action:'tables', objectType:'VIEW' }), /仅允许/)
})

test('scanner preserves UTF-16 positions, comments, aliases, quoted dots, explicit targets and join scopes', () => {
  const sql = '/* FROM wrong */\nSELECT a."P.id" AS k, b.ref cnt,\n CASE WHEN true THEN a.id END AS calc, id, a.id::text AS text_id \n' +
    ' FROM ("sales.1"."A.B" a JOIN sales.item b ON ((a.id = b.ref))); ' +
    'INSERT INTO sales.child (id, tenant) SELECT s.id, s.tenant FROM sales.parent AS s;'
  const { statements: [select, insert] } = parseLineageSQL('postgresql', sql)
  assert.equal(select.problem,undefined)
  assert.deepEqual(select.projections[0], { source:['sales.1','A.B'], column:'P.id', output:'k', at:{line:2,column:8} })
  assert.deepEqual(select.projections[1].source,['sales','item'])
  assert.equal(select.projections[1].output,'cnt')
  assert.match(select.projections[2].problem,/表达式/)
  assert.match(select.projections[3].problem,/多表/)
  assert.match(select.projections[4].problem,/表达式/)
  assert.equal(insert.kind,'insert')
  assert.deepEqual(insert.target,['sales','child'])
  assert.deepEqual(insert.projections.map(item => item.output),['id','tenant'])
  assert.equal(parseLineageSQL('h2','select user_id from public.users').statements[0].projections[0].column,'USER_ID')
  const mysql = parseLineageSQL('mysql','SELECT `a`.`b.c` FROM `shop`.`our.tbl` `a`').statements[0]
  assert.deepEqual(mysql.projections[0].source,['shop','our.tbl'])
  assert.equal(mysql.projections[0].column,'b.c')
})

test('expressions, ambiguities and unsupported scopes never become direct field projections', () => {
  for (const sql of [
    'WITH child AS (SELECT id FROM sales.x) SELECT id FROM child',
    'SELECT * FROM sales.child', 'SELECT child.* FROM sales.child',
    'SELECT c.id FROM child c JOIN item c ON true', 'SELECT p.id FROM child c JOIN item b ON true',
    'SELECT child.id FROM child c', 'SELECT x.id FROM (SELECT id FROM child) x',
    'SELECT id + 1 AS id FROM child', 'SELECT salary * factor gross FROM child',
    'SELECT id ISNULL FROM child', 'SELECT id NOTNULL FROM child',
    'SELECT ARRAY[x, id, y] AS values FROM child',
    'CREATE VIEW v AS SELECT id AS x, id AS x FROM child',
    'SELECT c.id AS x FROM child c UNION SELECT id FROM parent',
    'SELECT coalesce(id, 0) AS id FROM child', 'SELECT NULL AS id FROM child',
    'SELECT id[1] AS id FROM child', 'SELECT DISTINCT ON (id) id FROM child',
    'SELECT CURRENT_DATE FROM child', 'SELECT "x" FROM "broken',
    'INSERT INTO sales.child SELECT id FROM sales.parent', 'INSERT INTO sales.child(id,k) SELECT id FROM sales.parent',
    'SELECT id INTO archive.child FROM sales.child', 'DELETE FROM child WHERE id=1', 'SELECT id FROM child()',
  ]) {
    const statement = parseLineageSQL('postgresql',sql).statements[0]
    assert.ok(statement.problem || statement.projections.every(p => p.problem && !p.source),sql)
  }
  assert.match(parseLineageSQL('mysql','SELECT "secret" FROM child').statements[0].problem,/引号/)
  assert.match(parseLineageSQL('mysql','SELECT id /*! AS tenant_id */ FROM child').problem,/可执行/)
})

test('namespace binding compares full catalog, schema and case, including ambiguous dependencies', () => {
  assert.deepEqual(lineageScope('postgresql',child,['x.y','child']),{catalog:'shop',schema:'x.y'})
  assert.equal(lineageScope('postgresql',child,['other','sales','child']),undefined)
  assert.deepEqual(lineageScope('mysql',{catalog:'db',schema:''},['other','x']),{catalog:'other',schema:''})
  assert.deepEqual(lineageScope('doris',child,['ext','archive','x']),{catalog:'archive',schema:'ext'})
  assert.deepEqual(lineageScope('sqlserver',child,['ext','archive','x']),{catalog:'ext',schema:'archive'})
  assert.equal(viewSource('postgresql',view,['child'],[child,other]),undefined)
  assert.equal(viewSource('postgresql',view,['Child'],[child]),undefined)
  assert.equal(viewSource('postgresql',view,['child'],[other]),other)
  assert.equal(viewSource('postgresql',view,['sales','child'],[child,other]),child)
  assert.equal(viewSource('postgresql',view,['sales','child'],[{...child,catalog:'archive'}]),undefined)
  assert.equal(viewSource('postgresql',view,['child'],[]),undefined)
})

test('one hop combines declared composite keys and a view, preserving query body line numbers and direction', async () => {
  const { run, sent } = fixture()
  const result = await run()
  assert.deepEqual(result.edges.map(item => [item.kind,item.direction,item.table.schema,item.table.name,item.column]),[
    ['foreignKey','upstream','actors','parent','id'],
    ['foreignKey','downstream','sales','item','owner'],
    ['definition','downstream','sales','v_child','owner'],
  ])
  assert.deepEqual(result.edges.at(-1).at,{line:2,column:9})
  assert.deepEqual(result.issues,[])
  assert.equal(result.viewsRead,1)
  assert.equal(result.requests,4)
  assert.deepEqual(sent.map(r=>r.action),['exportedKeys','tables','describe','ddl'])
  assert.doesNotMatch(JSON.stringify(result),/private|\bSELECT\b/)
  const {run:fromView} = fixture({ root:view,description:descriptions.get(view),column:'owner' })
  const upstream = await fromView()
  assert.deepEqual(upstream.edges.map(e => [e.kind,e.direction,e.table.name,e.column]),
    [['definition','upstream','child','parent_id']])
})

test('view evidence requires a real, matching SELECT definition, confirmed field and unique source', async () => {
  const known = fixture().opts
  const raw = (ddl, dependencies, details, extra) => fixture({
    root:view, column:'owner', description:reply(['owner'],{dependencies,...details}),
    async read(input,signal) {
      if (input.action === 'ddl') return reply([],{ddl,nativeDdl:true,...extra})
      return known.read(input,signal)
    },
  }).run()
  const unqualified = 'CREATE VIEW sales.v_child AS SELECT parent_id AS owner FROM child'
  for (const result of [
    await raw(unqualified,[]), await raw(unqualified,[child,other]), await raw(unqualified,[child],{truncated:true}),
    await raw(unqualified,[child],{},{nativeDdl:false}), await raw(unqualified,[child],{},{truncated:true}),
    await raw(unqualified.replace('sales.v_child','archive.v_child'),[child]),
    await raw(unqualified.replace('parent_id','missing_column'),[child]),
    await raw(unqualified.replace('parent_id','count(parent_id)'),[child]),
    await raw(unqualified.replace('AS owner','AS wrong_alias'),[child]),
    await raw(unqualified.replace('FROM child','FROM child UNION SELECT parent_id FROM item'),[child,item]),
    await raw('CREATE VIEW sales.v_child AS SELECT * FROM child',[child]),
    await raw('CREATE VIEW sales.v_child AS WITH child AS (SELECT owner FROM orders) SELECT owner FROM child',[child]),
    await raw('CREATE VIEW sales.v_child AS SELECT parent_id AS owner FROM archive.child',[child]),
  ]) {
    assert.deepEqual(result.edges,[])
    assert.ok(result.issues.length)
  }
  const native = await raw('CREATE VIEW sales.v_child(owner) AS SELECT parent_id FROM archive.child',[])
  assert.equal(native.edges[0].table,other)
  assert.equal(native.edges[0].column,'parent_id')
  assert.equal(native.edges[0].kind,'definition')
})

test('editor SQL is inference only, uses the per-tab scope and gives virtual results no object navigation', async () => {
  const { run, sent } = fixture({ reverse:false, includeViews:false, scripts:[
    script('SELECT c.parent_id AS owner FROM child c;\n INSERT INTO sales.item(owner) SELECT c.parent_id FROM sales.child c;'),
    script('INSERT INTO child(parent_id) SELECT p.id FROM actors.parent p;',2),
    script('SELECT parent_id AS excluded FROM child;',3,other),
    script('SELECT parent_id AS ignored FROM archive.child;',4),
    script('SET search_path TO archive; SELECT parent_id AS unsafe FROM child;',5),
    script('SELECT password || \'private\' AS label FROM child; DROP TABLE sales.child;',6),
    script('WITH child AS (SELECT * FROM archive.child) SELECT parent_id FROM child;',7),
    script('SELECT parent_id FROM child;',8),
    script('SELECT parent_id AS skip_me FROM child;',9),
  ], contextFor: tab => tab.id === 8 ? {catalog:'',schema:''} : tab.id === 9 ? other : tab.context })
  const result = await run()
  const scriptEdges = result.edges.filter(e => e.kind === 'script')
  assert.deepEqual(scriptEdges.map(e => [e.direction,e.table?.name,e.column]),[
    ['downstream',undefined,'owner'],['downstream','item','owner'],['upstream','parent','id'],
  ])
  assert.equal(scriptEdges[1].at.line,2)
  assert.match(scriptEdges[0].proof,/查询结果/)
  assert.match(scriptEdges[1].proof,/显式路径/)
  assert.ok(result.issues.some(i=>i.problem.includes('命名空间')))
  assert.ok(result.issues.some(i=>i.problem.includes('CTE')))
  assert.doesNotMatch(JSON.stringify([result,sent]),/private|DROP TABLE|ignored|skip_me|excluded|unsafe/)
  assert.ok(sent.every(q=>['tables','describe'].includes(q.action) && !('sql' in q)))
})

test('partial keys, denied metadata, unnegotiated reverse action and single-channel transactions degrade locally', async () => {
  const { run, sent } = fixture({ localOnly:true, scripts:[script('SELECT parent_id FROM sales.child')],
    description:reply(['parent_id'],{foreignKeys:[
      key(parent,['parent_id'],['id']),key(other,['parent_id'],[]),key({...parent,schema:''},['parent_id'],['id']),
    ]}),
  })
  const result = await run()
  assert.deepEqual(sent,[])
  assert.equal(result.requests,0)
  assert.deepEqual(result.edges.map(edge=>edge.kind),['foreignKey','script'])
  assert.match(result.notes.join(''),/事务/)
  assert.equal(result.issues.length,2)
  let reverseCalls=0
  const denied = await fixture({
    reverse:false,
    async load(){reverseCalls++;return reply()},
    async read(){throw new Error('password=canary')},
  }).run()
  assert.equal(reverseCalls,0)
  assert.match(denied.notes.join(''),/反向外键/)
  assert.match(denied.issues[0].problem,/权限/)
  assert.doesNotMatch(JSON.stringify(denied),/canary/)
  assert.equal(denied.edges[0].kind,'foreignKey')
})

test('limits cap work before parsing large SQL, keep the active editor first and bound metadata requests', async () => {
  const skipped = parseLineageSQL('postgresql',' '.repeat(lineageLimits.characters + 1))
  assert.match(skipped.problem,/上限/)
  const long = parseLineageSQL('postgresql','SELECT ' + 'c,'.repeat(lineageLimits.tokens) + 'id FROM child')
  assert.match(long.problem,/词元/)
  const huge = script('SELECT id FROM child;' + ' '.repeat(8*1024*1024))
  const many = Array.from({ length:50 }, (_, i) => script('SELECT parent_id AS k' + i + ' FROM sales.child', i+10))
  const bulk = await fixture({ includeViews:false, reverse:false, scripts:[huge,...many], activeScriptId:59 }).run()
  assert.equal(bulk.edges.find(e=>e.kind==='script').column,'k49')
  assert.equal(bulk.scriptsRead,lineageLimits.scripts - 1)
  assert.ok(bulk.issues.some(i=>i.problem.includes('上限')))
  assert.ok(bulk.notes.some(note=>note.includes('当前脚本')))
  const scriptText = Array.from({length:70},(_,i)=>'INSERT INTO sales.target' + i + '(x) SELECT parent_id FROM sales.child;').join('\n')
  const manyViews = Array.from({length:200},(_,i)=>table('v'+i,'sales','VIEW'))
  const {run,sent} = fixture({ scripts:[script(scriptText)], async read(input) {
    const request = lineageRequest(input)
    sent.push(request)
    if (request.action==='tables') return reply([],{objects:request.table ? [] : manyViews,more:true})
    if (request.action==='describe') return reply(['owner'],{dependencies:[child]})
    return reply([],{nativeDdl:true,ddl:'CREATE VIEW sales.'+request.table+' AS SELECT parent_id AS owner FROM child'})
  } })
  const report=await run()
  assert.equal(report.requests,lineageLimits.requests)
  assert.equal(sent.filter(r=>r.action==='tables' && r.table).length,lineageLimits.scriptRequests)
  assert.equal(report.issues.length,lineageLimits.issues)
  assert.ok(report.viewsRead > 0 && report.viewsRead <= lineageLimits.views)
  assert.match(report.notes.join(''),/上限/)
  const capped = await fixture({includeViews:false, load:async()=>reply([],{
    foreignKeys:Array.from({length:5000},(_,i)=>key(table('t'+i),['child_id'],['parent_id'])),
  })}).run()
  assert.equal(capped.edges.length,lineageLimits.edges)
  assert.match(capped.notes.join(''),/外键列数/)
  const focused = fixture({includeKeys:false,scripts:[script('SELECT parent_id FROM sales.child')]})
  const narrowed = await focused.run()
  assert.deepEqual(narrowed.edges.map(e=>e.kind),['script','definition'])
  assert.ok(!focused.sent.some(r=>r.action==='exportedKeys'))
})

test('late metadata cannot publish after cancellation or trigger the next request', async () => {
  let release
  const controller = new AbortController()
  const {run,sent} = fixture({ load: async (_table, _direction, signal) => {
    assert.equal(signal,controller.signal)
    return new Promise(done=>{ release=()=>done(reply()) })
  } })
  const pending = run(controller.signal)
  controller.abort()
  release()
  await assert.rejects(pending,/已停止/)
  await assert.rejects(run(controller.signal),/已停止/)
  assert.deepEqual(sent,[])
})

async function lineageUI(t, opts) {
  const component = await databaseComponent(t,'ColumnLineage',{
    '../components/Modal.vue':'import { h } from "vue"; export default (_, {slots,attrs})=>h("modal",attrs,slots.default())',
  })
  const visits=[]
  const {all,find} = mountClient(t,()=>h(component,{...opts,onVisit:(...args)=>visits.push(args)}))
  const text = node => (node.text || '') + node.childNodes.map(text).join('')
  const click = async node => {
    assert.ok(node && !node.props.disabled)
    await node.props.onClick()
    await pause(1)
  }
  const ready = async () => {
    await nextTick()
    for(let i=0; i<80; i++){
      if(!find('cancel'))return
      await pause(5)
    }
    assert.fail('lineage scan did not settle')
  }
  return { visits,all,find,text,click,ready }
}

test('field inspector filters evidence, follows a neighbour, goes back, visits structure and locates the field', async t => {
  const {opts} = fixture({ scripts:[script('SELECT count(*) FROM sales.child')] })
  const ui = await lineageUI(t,opts)
  await ui.ready()
  assert.ok(ui.find('definition'))
  assert.match(ui.text(ui.find('results')),/外键 · 已声明/)
  assert.match(ui.text(ui.find('results')),/视图 · 已解析/)
  await ui.click(ui.find('issues'))
  assert.match(ui.text(ui.find('results')),/表达式/)
  await ui.click(ui.find('downstream'))
  assert.ok(!ui.text(ui.find('results')).includes('actors.parent'))
  const viewRow = ui.find('definition')
  const action = cls => ui.all().find(n=>n.props.class===cls && viewRow.contains(n))
  await ui.click(action('open'))
  await ui.click(action('locate'))
  assert.deepEqual(ui.visits,[[view,false,'owner'],[view,true,'owner']])
  await ui.click(action('follow'))
  await ui.ready()
  assert.match(ui.text(ui.find('name')),/v_child/)
  assert.equal(ui.all().find(n=>n.type==='select').props.modelValue,'owner')
  assert.match(ui.text(ui.find('results')),/child\.parent_id/)
  await ui.click(ui.find('back'))
  await ui.ready()
  const select = ui.all().find(n=>n.type==='select')
  assert.equal(select.props.modelValue,'parent_id')
  select.props.onChange('tenant')
  await ui.ready()
  assert.equal(select.props.modelValue,'tenant')
  assert.match(ui.text(ui.find('results')),/partition/)
})

test('stop in the inspector aborts the current read, accepts no late result, and keeps retry available', async t => {
  let signal
  const {opts,sent} = fixture({ load:(_table,_incoming,s) => {
    signal = s
    return new Promise(resolve => s.addEventListener('abort',()=>resolve(reply())))
  } })
  const ui = await lineageUI(t,opts)
  assert.equal(signal.aborted,false)
  await ui.click(ui.find('cancel'))
  await ui.ready()
  assert.equal(signal.aborted,true)
  assert.match(ui.text(ui.find('blank')),/已停止/)
  assert.ok(ui.find('refresh'))
  assert.equal(ui.find('results'),undefined)
  assert.deepEqual(sent,[])
})

test('a refreshed field list cannot revert to a stale object tab after selecting a new column', async t => {
  const { opts, sent } = fixture({
    includeViews:false, reverse:false,
    async read(req) {
      sent.push(req)
      if (req.action === 'describe') return reply(['id','tenant','parent_id','shipping'])
      return reply()
    },
  })
  const ui = await lineageUI(t,opts)
  await ui.ready()
  await ui.click(ui.find('refresh'))
  await ui.ready()
  const select = ui.all().find(n=>n.type==='select')
  assert.ok(select.props.options.some(o=>o.value==='shipping'))
  select.props.onChange('shipping')
  await ui.ready()
  assert.equal(select.props.modelValue,'shipping')
  assert.ok(select.props.options.some(o=>o.value==='shipping'))
  assert.doesNotMatch(ui.text(ui.find('lineage')),/字段不存在/)
  assert.equal(sent.filter(r=>r.action==='describe').length,2)
})

test('object details expose the entry and a specific column, with the old graph, DDL and alter actions intact', async t => {
  const details = await databaseComponent(t,'ObjectDetails',{
    '../studio':'export const useStudio=()=>({}), copyText=()=>{}, errorText=String',
    './SqlEditor.vue':'export default () => null',
  })
  const openings=[], graph=[], edits=[], inspected=[]
  const tab = { id:1, table:child, detail:'columns', description:descriptions.get(child), error:'' }
  const ui = mountClient(t,()=>h(details,{engine:'postgresql',tab,busy:false,readOnly:false,
    onLineage:(...args)=>openings.push(args),onRelations:t=>graph.push(t),onAlter:cols=>edits.push(cols),
    onInspect:mode=>inspected.push(mode),
  }),app=>app.component('el-input',()=>null))
  const button = title => ui.all().find(n=>n.type==='button' && n.props.title===title)
  button('按字段查看上游来源与下游引用').props.onClick()
  button('查看字段血缘 parent_id').props.onClick()
  button('查看外键和反向引用').props.onClick()
  ui.all().find(n=>n.type==='button' && n.props['aria-label']==='修改字段 parent_id').props.onClick()
  ui.all().find(n=>n.type==='button' && ui.all(n).some(el=>el.text==='DDL')).props.onClick()
  assert.deepEqual(openings,[[child,undefined],[child,'parent_id']])
  assert.deepEqual(graph,[child])
  assert.deepEqual(edits,[['parent_id']])
  assert.deepEqual(inspected,['ddl'])
})

test('MySQL view usage runs only for negotiated incomplete paths and never for an ordinary or fully qualified view', async () => {
  const src = { ...child, schema:'', type:'BASE TABLE' }
  const v = { ...view, schema:'' }
  const sql = 'CREATE ALGORITHM=UNDEFINED DEFINER=`admin`@`%` SQL SECURITY DEFINER VIEW `v_child` AS '+
    'select `child`.`parent_id` AS `owner` from `child`'
  const scenarios = [
    {viewSources:true, ddl:sql, expectedRequests:1, edges:1},
    {viewSources:false, ddl:sql, expectedRequests:0, edges:0},
    {viewSources:true, ddl:sql, expectedRequests:1, edges:0, truncated:true},
    {viewSources:true, ddl:sql.replace('from `child`','from `shop`.`child`'), expectedRequests:0, edges:1},
    {viewSources:true, ddl:sql.replace('from `child`','from `shop`.`child` JOIN item i ON i.id=1'), expectedRequests:0, edges:1},
    {viewSources:true, ddl:sql, expectedRequests:0, edges:0, includeViews:false},
    {viewSources:true, ddl:sql+' JOIN `shop`.`child` t ON t.id=1', expectedRequests:1, edges:0},
  ]
  for (const scenario of scenarios) {
    const calls = []
    const opts = {
      engine:'mysql', root:src, column:'parent_id', description:reply(['parent_id']),
      scripts:[], reverse:false, viewSources:scenario.viewSources, includeViews:scenario.includeViews,
      async read(input) {
        const req = lineageRequest(input)
        calls.push(req)
        if (req.action === 'tables') return reply([], {objects:[v]})
        if (req.action === 'describe') return reply(['owner'])
        if (req.action === 'ddl') return reply([], {nativeDdl:true,ddl:scenario.ddl})
        if (req.action === 'viewSources') return reply([],{ dependencies:[src],truncated:scenario.truncated })
        throw new Error('unexpected request')
      },
    }
    const result = await traceColumn(opts,new AbortController().signal)
    const usage = calls.filter(req=>req.action==='viewSources')
    assert.equal(usage.length,scenario.expectedRequests)
    assert.equal(result.edges.length,scenario.edges)
    if (usage.length) assert.deepEqual(usage[0],{action:'viewSources', catalog:'shop', table:'v_child', objectType:'VIEW', timeout:5})
    if (scenario.includeViews === false) assert.deepEqual(calls,[])
    if (scenario.edges) assert.equal(result.edges[0].column,'owner')
    assert.doesNotMatch(JSON.stringify([result,calls]),/admin|DEFINER/)
  }
})
