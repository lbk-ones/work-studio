import { test } from 'node:test'
import assert from 'node:assert/strict'
import { compactLine, hostState, matchesHost, percent, segments, trends, uptime, utilization, warnings } from '../src/agentMonitor.ts'

test('区分采集缺失、空闲和使用率，容量未知时仍显示旧节点的基础信息', () => {
  assert.equal(utilization(undefined, 20), undefined)
  assert.equal(utilization(10, 15), undefined)
  assert.equal(utilization(0, 0), undefined)
  assert.equal(percent(utilization(120, 120)), '0.0%')
  assert.equal(percent(utilization(400, 0)), '100.0%')
  assert.equal(percent(undefined), '—')
  assert.equal(uptime(93000), '1 天 1 小时 50 分')
  assert.equal(uptime(undefined), '—')
})

test('按主机报告 CPU、内存、工作区及其他卷的高占用，离线不告警', () => {
  const health = { resources: { cpuUsage: 90, memoryTotal: 100, memoryAvailable: 4, diskTotal: 200, diskAvailable: 18 },
    host: { volumes: [{ mount: '/build', total: 500, available: 49 }, { mount: '/', total: 100, available: 11 }] } }
  assert.deepEqual(warnings({ health, connection: 'ONLINE' }), ['CPU', '内存', '工作区磁盘', '/build'])
  assert.deepEqual(warnings({ health, connection: 'OFFLINE' }), [])
  assert.deepEqual(warnings({ health: { resources: { cpuUsage: 4 } }, connection: 'ONLINE' }), [])
})

test('趋势不补零或跨越缺失心跳连线，真实的 0 速率保留', () => {
  const samples = [
    { at: 1000, host: { network: { in: 0 } } }, { at: 16000, host: { network: { in: 200 } } }, { at: 31000 },
    { at: 46000, host: { network: { in: 330 } } }, { at: 96000, host: { network: { in: 70 } } },
  ]
  assert.deepEqual(segments(samples, trends.network[0]).map(line => line.map(p => p.value)), [[0, 200], [330], [70]])
  assert.deepEqual(segments(samples, trends.disk[0]), [])
})

test('概览按多词组合匹配名称、系统、地址和标签，区分禁用与离线', () => {
  const node = { name: 'Build A', management: 'DISABLED', connection: 'OFFLINE', address: 'https://host-23:18765',
    tags: ['生产'], capabilities: { platform: { os: 'linux', arch: 'amd64' } } }
  assert.ok(matchesHost(node, '  build  生产 Host-23 LINUX  '))
  assert.ok(!matchesHost(node, 'build windows'))
  assert.equal(hostState(node), '已禁用')
  assert.equal(hostState({ ...node, management: 'ENABLED' }), '离线')
})

test('长时段图表保留峰谷、原始顺序及首尾快照', () => {
  const values = Array.from({ length: 11520 }, (_, at) => ({ at, value: at === 7 ? 0 : at === 8 ? 100 : 50 }))
  const result = compactLine(values, 400)
  assert.ok(result.length <= 802)
  assert.deepEqual([result[0], result.at(-1)], [values[0], values.at(-1)])
  assert.ok(result.includes(values[7]) && result.includes(values[8]))
  assert.ok(result.every((p, i) => !i || p.at > result[i - 1].at))
  assert.equal(utilization(123, null), undefined)
  assert.equal(utilization(123, undefined), undefined)
})
