import { test } from 'node:test'
import assert from 'node:assert/strict'
import { setImmediate as settle } from 'node:timers/promises'
import { h, nextTick } from 'vue'
import { databaseComponent, mountClient } from '../test-support/database-client.mjs'
import { newGraph, mergeRelations, relationId, relationLayout, relationDrawing, relationLimits, keyPairs } from '../src/database/relations.ts'

const table = (name, schema='a.b') => ({ catalog:'db', schema, name, type:'BASE TABLE', comment:'internal comment' })
const key = (target, name='fk', columns=['tenant_id','customer_id']) => ({
  name, catalog:target.catalog, schema:target.schema, table:target.name, columns,
  referencedColumns:['tenant','id'], onUpdate:'RESTRICT', onDelete:'CASCADE',
})
const data = (...foreignKeys) => ({ foreignKeys, message:'', truncated:false })
const orders = table('orders')
const customer = table('customer','sales')
const items = table('items')

test('compound, anonymous and cyclic relations keep child-to-parent direction and independent namespaces', () => {
  const graph = newGraph(orders)
  const copy = table('orders','a')
  const self = key(orders,'parent')
  mergeRelations(graph, graph.root, false, data(key(customer,''),key(customer,''),self,key(copy,'other')))
  mergeRelations(graph, graph.root, true, data(key(items),self))
  assert.equal(graph.nodes.size,4)
  assert.equal(graph.links.length,5)
  const next = graph.nodes.get(relationId(customer))
  mergeRelations(graph, next, true, data(key(orders,''),key(orders,'')))
  assert.equal(graph.links.length,5, 'same edge read from the other end')
  mergeRelations(graph, next, false, data(key(orders,'cycle')))
  assert.equal(graph.links.length,6)
  assert.equal(graph.links.at(-1).child,next)
  assert.equal(graph.links.at(-1).parent,graph.root)
  assert.equal(keyPairs(graph.links[0].key),'tenant_id → tenant，customer_id → id')
  assert.notEqual(relationId(table('c','a.b')),relationId(table('b.c','a')))
  for (const vertical of [false,true]) {
    const scene = relationLayout(graph,'postgresql',next,vertical)
    assert.equal(scene.nodes.length,4)
    assert.equal(scene.links.length,6)
    const drawing = relationDrawing(scene)
    const json = JSON.stringify(drawing)
    assert.doesNotMatch(json,/internal comment|BASE TABLE|referencedColumns/)
    assert.match(json,/ON DELETE CASCADE/)
    assert.equal(drawing.nodes.filter(n => n.root).length,1)
    assert.equal(new Set(drawing.nodes.map(n => n.x+','+n.y)).size,4)
    for (const line of drawing.links) {
      assert.equal(line.points.length%2,0)
      assert.ok(line.points.every((p,i) => Number.isInteger(p) && p>=0 && p<=(i%2?drawing.height:drawing.width)))
    }
    assert.notDeepEqual(drawing.links[0].points,drawing.links[1].points)
  }
})

test('large and malformed lookups cannot produce unbounded nodes, links, labels or half a composite key', () => {
  const graph = newGraph(orders)
  const many = Array.from({length:500},(_,i)=>key(table('名称'.repeat(100)+i), 'constraint '+i))
  mergeRelations(graph,graph.root,true,data(...many))
  assert.equal(graph.nodes.size,relationLimits.tables)
  assert.equal(graph.links.length,relationLimits.tables-1)
  assert.equal(graph.clipped,true)
  const scene = relationLayout(graph,'postgresql')
  assert.ok(scene.nodes.every(card => card.name.length<30))
  assert.ok(scene.width<=20000 && scene.height<=20000)
  const parallel = newGraph(customer)
  mergeRelations(parallel,parallel.root,false,data(...many.map(k => ({...k,table:'target'}))))
  assert.equal(parallel.links.length,relationLimits.links)
  const huge = newGraph(orders)
  const columns = Array.from({length:relationLimits.pairs+1},(_,i)=>'c'+i)
  mergeRelations(huge,huge.root,true,data({...key(items),columns,referencedColumns:columns},key(customer,'broken',['bad'])))
  assert.equal(huge.nodes.size,1)
  assert.equal(huge.links.length,0)
  assert.equal(huge.clipped,true)
  assert.match(huge.root.warning,/不完整/)
})

async function component(t, load, reverse = true) {
  const Graph = await databaseComponent(t,'RelationGraph',{
    '../studio':'export const errorText=e=>e.message,api={DatabaseSaveRelationSVG:async drawing=>drawing.nodes.length+" tables.svg"}',
    '../components/Modal.vue':'import { h } from "vue"; export default (_, {slots,attrs}) => h("modal",attrs,slots.default())',
  })
  const visits=[]
  const { all, find, role } = mountClient(t,()=>h(Graph,{load,reverse,engine:'postgresql',root:orders,onVisit:(...args)=>visits.push(args)}))
  const content = node => (node.text || '')+node.childNodes.map(content).join('')
  const click = async button => {
    assert.ok(button && !button.props.disabled, 'button is enabled')
    await button.props.onClick()
    await settle()
  }
  const action = text => all().find(e => e.type==='button' && content(e)===text)
  await settle()
  return { all, find, role, visits, click, content, action }
}

test('one-hop reads only, retry keeps completed directions, filters, layout, export and column navigation', async t => {
  const calls=[]
  let denied=true
  const ui=await component(t,async (source,incoming)=>{
    calls.push([source.name,incoming])
    if (source.name==='orders') {
      if (incoming && denied) throw new Error('no permission')
      return incoming ? data(key(items)) : data(key(customer))
    }
    return incoming ? data(key(orders)) : data()
  })
  assert.deepEqual(calls,[['orders',false],['orders',true]])
  assert.match(ui.content(ui.role('alert')[0]),/no permission/)
  assert.equal(ui.role('button').length,2)
  denied=false
  await ui.click(ui.find('expand'))
  assert.deepEqual(calls.at(-1),['orders',true])
  assert.equal(calls.length,3)
  assert.equal(ui.role('alert').length,0)
  assert.equal(ui.role('button').length,3)
  assert.ok(ui.find('expand').props.disabled)
  const field=ui.all().find(node=>node.props['aria-label']==='筛选关系')
  field.value='customer'
  field.props['onUpdate:modelValue'](field.value)
  await nextTick()
  const direction=ui.all().find(node=>node.props['aria-label']==='关系方向')
  direction.props['onUpdate:modelValue']('outgoing')
  await nextTick()
  assert.equal(ui.all().filter(n=>n.type==='article').length,1)
  await ui.click(ui.action('纵向'))
  assert.ok(ui.action('横向'))
  await ui.click(ui.find('save'))
  assert.match(ui.content(ui.role('status')[0]),/3 tables.svg/)
  field.value=''
  field.props['onUpdate:modelValue'](field.value)
  await ui.click(ui.find('peer'))
  assert.equal(calls.length,3,'selecting a neighbor must not issue requests')
  await ui.click(ui.find('expand'))
  assert.deepEqual(calls.slice(-2),[['customer',false],['customer',true]])
  const column=ui.all().find(node=>node.props.title==='打开关联表并定位首个关联列')
  await ui.click(column)
  assert.deepEqual(ui.visits[0].map((v,i)=>i===0?v.name:v),['orders',false,'tenant_id'])
  await ui.click(ui.action('起点'))
  await ui.click(ui.action('定位'))
  assert.deepEqual(ui.visits[1],[orders,true])
})

test('legacy driver avoids reverse requests and cancellation ignores a late response', async t => {
  let finish, signal
  const ui=await component(t,async (_,incoming,abort)=>{
    assert.equal(incoming,false)
    signal=abort
    return new Promise(done=>{ finish=done })
  },false)
  assert.match(ui.content(ui.find('warning')),/未提供反向/)
  await ui.click(ui.find('cancel'))
  assert.equal(signal.aborted,true)
  finish(data(key(items)))
  await settle()
  assert.equal(ui.role('button').length,1)
  assert.match(ui.content(ui.role('status')[0]),/停止/)
  assert.ok(!ui.find('expand').props.disabled)
})
