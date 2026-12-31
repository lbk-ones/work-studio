// Run standalone with --expose-gc. V8 heap deltas are noisy, so only guard
// the large retention regression. Timings are for local comparison.
import assert from 'node:assert/strict'
import { GridDraft } from '../src/database/gridDraft.ts'

assert.ok(globalThis.gc, 'Run node --expose-gc --experimental-strip-types frontend/test-support/database-grid-bench.mjs')
function sample(width, height, cell = 'x') {
  const table = { catalog: 'test', schema: '', name: 'demo', type: 'TABLE' }
  const columns = Array.from({ length: width+1 }, (_, i) =>
    ({ name: 'f'+i, type: i ? 'VARCHAR' : 'INTEGER', primaryKey: i === 0 }))
  const rows = Array.from({ length: height }, (_, i) => [String(i),...Array(width).fill(cell)])
  const draft = new GridDraft({ engine: 'mysql', table, columns, result: { columns, rows } })
  return { draft, rows, visible: columns.map((_, i) => i).slice(1) }
}

function sparse() {
  const { draft, rows, visible } = sample(16, 100, 'x'.repeat(1024))
  const suffix = rows.map(row => row.slice(1).join('\t')).join('\n').slice(1024)
  const changed = i => 'different-value-at-row-0001-'+i
  // Return from the paste call before sampling the heap, so the current
  // stack frame does not keep a temporary clipboard string alive.
  const replace = i => draft.paste(0, visible, changed(i)+suffix)
  globalThis.gc()
  const initial = process.memoryUsage().heapUsed
  const start = performance.now()
  for (let i = 1; i <= 16; i++) replace(i)
  const average = (performance.now()-start)/16
  globalThis.gc()
  const held = (process.memoryUsage().heapUsed-initial)/(1<<20)
  console.log('16 sparse pastes, mean ms', average.toFixed(3), 'retained heap MiB', held.toFixed(3))
  assert.ok(held < 8, 'Short values are pinning whole clipboard strings')
  for (let i = 16; i > 0; i--) {
    assert.equal(draft.current.changes.size, 1)
    assert.equal(draft.current.rows[0][1], changed(i))
    draft.undo()
  }
  assert.equal(draft.current.rows, rows)
}

function dense(width, height, runs) {
  const { draft, visible } = sample(width, height)
  const clips = ['a','b'].map(letter =>
    Array(height).fill(Array(width).fill('1234567890abcde'+letter).join('\t')).join('\n'))
  for (let i = 0; i < 3; i++) draft.paste(0, visible, clips[i%2])
  globalThis.gc()
  const times = []
  for (let i = 1; i <= runs; i++) {
    const start = performance.now()
    draft.paste(0, visible, clips[i%2])
    times.push(performance.now()-start)
  }
  times.sort((a,b) => a-b)
  assert.equal(draft.current.changes.size, height)
  console.log(height, 'rows ×', width, 'columns,', runs, 'runs, median ms', times[runs>>1].toFixed(4))
}

sparse()
dense(2, 1, 1001)
dense(16, 100, 101)
dense(99, 1000, 11)
