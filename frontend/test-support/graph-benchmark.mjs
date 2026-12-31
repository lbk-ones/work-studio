// From frontend: node --experimental-strip-types test-support/graph-benchmark.mjs
// Report CPU time for typed query results only, with no browser or server.
import assert from 'node:assert/strict'
import { graphData, graphLimit } from '../src/database/graph.ts'

const typed = ($type, _value) => ({ $type, _value })
const id = i => '4:949ab815-a868-4c11-bebe-52a42dc82b94:' + i
const node = i => typed('Node', {
  _element_id: id(i), _labels: ['Team', 'User'],
  _properties: { name: typed('String','示例节点' + i), value: typed('Integer','9223372036854775807') },
})
const edge = (i, j, k) => typed('Relationship', {
  _element_id: '5:949ab815-a868-4c11-bebe-52a42dc82b94:' + i,
  _start_node_element_id: id(j), _end_node_element_id: id(k), _type: 'FOLLOWS',
  _properties: { weight: typed('Float','0.865') },
})

function measure(n) {
  const table = {
    columns: [{name: 'p'}],
    rows: Array.from({length: n}, (_, i) => {
      const j = (i + 1) % n, k = (i + 4) % n
      return [JSON.stringify(typed('Path',[node(i),edge(i,i,j),node(j),edge(i+n,j,k),node(k)]))]
    }),
  }
  const elapsed = []
  for (let i = 0; i < 130; i++) {
    const start = performance.now()
    const res = graphData(table)
    const ms = performance.now() - start
    assert.equal(res.scene.nodes.length, n)
    assert.equal(res.scene.edges.length, Math.min(graphLimit.edges, n*2))
    assert.equal(res.scene.clipped, n*2 > graphLimit.edges)
    if (i >= 30) elapsed.push(ms)
  }
  elapsed.sort((a,b) => a-b)
  return {
    nodes: n, edges: n*2, bytes: Buffer.byteLength(JSON.stringify(table)),
    p50ms: elapsed[49].toFixed(3), p95ms: elapsed[94].toFixed(3),
  }
}

console.log(process.version,process.platform,process.arch)
console.table([25,50,100].map(measure))
