import test from 'node:test'
import assert from 'node:assert/strict'
import { parsePlan, compareNodes } from '../src/database/queryPlan.ts'

const data = (columns, rows) => ({ columns: columns.map(name => ({ name })), rows })
const one = text => data(['QUERY PLAN'], [[text]])

test('plain PostgreSQL plan preserves join nesting, cost and filters', () => {
  const plan = parsePlan(data(['QUERY PLAN'], [
    ['Hash Join  (cost=24.02..71.20 rows=31 width=26)'],
    ['  Hash Cond: (p.id = j.id)'],
    ['  ->  Seq Scan on users p  (cost=0.00..23.00 rows=537 width=8)'],
    ['  ->  Hash  (cost=12.05..12.05 rows=11 width=4)'],
    ['        ->  Index Scan using jobs_pkey on jobs j  (cost=0.10..12.05 rows=11 width=4)'],
  ]))
  assert.deepEqual(plan.nodes.map(n => n.depth), [0, 1, 1, 2])
  assert.equal(plan.nodes[0].cost, 71.2)
  assert.equal(plan.nodes[0].details[1][0], 'Hash Cond')
  assert.equal(plan.nodes[1].rows, 537)
  assert.equal(plan.nodes[3].access, 'jobs_pkey')
  assert.equal(plan.nodes[3].target, 'jobs j')
  assert.equal(plan.notice, '')
})

test('structured estimates distinguish MySQL cost_info and PostgreSQL costs', () => {
  const pg = parsePlan(one(JSON.stringify([{ Plan: { 'Node Type': 'Limit', 'Plan Rows': 8, 'Total Cost': 1.27,
    Plans: [{ 'Node Type': 'Index Scan', 'Relation Name': 't', 'Index Name': 'idx', 'Plan Rows': 12, Filter: 'a > 2' }] } }])))
  assert.equal(pg.format, 'PostgreSQL JSON')
  assert.equal(pg.nodes[1].target, 't')
  assert.equal(pg.nodes[1].rows, 12)
  assert.equal(pg.nodes[1].cost, undefined)
  const mysql = parsePlan(one(JSON.stringify({ query_block: {
    cost_info: { query_cost: '5.27' }, nested_loop: [
      { table: { table_name: 't1', access_type: 'ALL', rows_examined_per_scan: 12 } },
      { table: { table_name: 't2', key: 'idx', access_type: 'ref', cost_info: { prefix_cost: '4.24' } } },
    ],
  } })))
  assert.equal(mysql.nodes[0].cost, 5.27)
  assert.equal(mysql.nodes[1].rows, 12)
  assert.equal(mysql.nodes[2].access, 'ref · idx')
  assert.equal(mysql.nodes[2].cost, 4.24)
})

test('table plans support MySQL nulls, SQLite ids and Cockroach scan descriptions', () => {
  const plan = parsePlan(data(['select_type', 'TABLE', 'type', 'key', 'rows'], [['SIMPLE', 't', 'ALL', null, '0']]))
  assert.equal(plan.nodes[0].rows, 0)
  assert.equal(plan.nodes[0].access, 'ALL')
  assert.equal(plan.nodes[0].cost, undefined)
  const sqlite = parsePlan(data(['id', 'parent', 'notused', 'detail'], [
    ['12', '0', '0', 'MULTI-INDEX OR'], ['15', '12', '0', 'SEARCH x USING COVERING INDEX x1 (a=?)'],
  ]))
  assert.equal(sqlite.nodes[1].depth, 1)
  assert.equal(sqlite.nodes[1].target, 'x')
  const cr = parsePlan(one('distribution: local\n• sort\n  └── • scan\n        estimated row count: 20 (100%)\n        table: t@primary'))
  assert.equal(cr.nodes[1].rows, 20)
  assert.equal(cr.nodes[1].target, 't@primary')
})

test('unknown, partial, deep or oversized plans retain original-result path', () => {
  assert.match(parsePlan(one('plan too complex')).notice, /原始/)
  assert.match(parsePlan(one('{"query_block"')).notice, /JSON/)
  assert.match(parsePlan(one('x'.repeat(530000))).notice, /较大/)
  assert.match(parsePlan(one('node (cost=1..2 rows=2 width=2)'), true).notice, /翻页/)
  let Plan = { 'Node Type': 'X' }
  for (let i = 0; i < 90; i++) Plan = { 'Node Type': 'Y', Plans: [Plan] }
  const plan = parsePlan(one(JSON.stringify([{ Plan }])))
  assert.equal(plan.nodes.length, 64)
  assert.ok(plan.notice)
  assert.equal(parsePlan(data(['select_type', 'table'], Array.from({ length: 999 }, () => ['JOIN', 'x']))).nodes.length, 300)
})

test('comparison consumes each identical scan once and reports missing operators', () => {
  const before = [{ title: 'Scan', target: 't', access: 'a' }, { title: 'Scan', target: 't', access: 'b' }, { title: 'Join' }]
  const result = compareNodes([before[1], before[0], before[1]], before)
  assert.equal(result.aligned[0], before[1])
  assert.equal(result.aligned[1], before[0])
  assert.equal(result.aligned[2], undefined)
  assert.deepEqual(result.removed, [before[2]])
})
