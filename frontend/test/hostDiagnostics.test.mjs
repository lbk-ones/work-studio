import { test } from 'node:test'
import assert from 'node:assert/strict'
import { hostIncidents, diagnoseHost, hostReport } from '../src/hostDiagnostics.ts'

const now = Date.parse('2026-12-28T00:00:00Z')
const GiB = 1024 ** 3
function point(age = 0) {
  return {
    at: now - age * 1000, runningTasks: 1, maxConcurrency: 4,
    resources: {
      cpuCount: 4, cpuUsage: 30, memoryTotal: 16 * GiB, memoryAvailable: 9 * GiB,
      diskTotal: 200 * GiB, diskAvailable: 150 * GiB,
    },
    host: {
      uptimeSeconds: 3000 - age, processes: 140, loadAverage: [2, 1, 1], oomKills: 0,
      interfaces: [{ name: 'eth0', received: 4000, sent: 2000, errors: 40, drops: 20 }],
      network: { in: 1000, out: 0 }, diskIO: { in: 1200, out: 100 },
    },
  }
}
function inspect(samples = [], node = {}) {
  const health = samples.at(-1) ?? point()
  return diagnoseHost({ connection: 'ONLINE', management: 'ENABLED', metricAt: health.at, health, ...node }, samples, now)
}
const findings = (samples, node) => Object.fromEntries(inspect(samples, node).map(f => [f.id, f]))
const minute = () => [60, 45, 30, 15, 0].map(point)

test('禁用、等待、时钟异常和离线节点不对旧快照报资源告警，连接失败区分常见诱因', () => {
  const high = point()
  high.resources.cpuUsage = 100
  assert.deepEqual(Object.keys(findings([high], { management: 'DISABLED' })), ['inactive'])
  assert.deepEqual(Object.keys(findings([high], { metricAt: 0 })), ['waiting'])
  for (const metricAt of [now - 45_000, now + 6000])
    assert.deepEqual(Object.keys(findings([high], { metricAt })), ['stale'])
  for (const [connectionError, cause] of [
    ['Agent 拒绝认证，请检查客户端证书对应的节点 ID 和连接口令', '认证'],
    ['tls: failed to verify certificate', 'TLS'], ['no such host', '解析'],
    ['connection refused', '拒绝连接'], ['i/o timeout', '超时'],
  ]) {
    const list = inspect([high], { connection: 'OFFLINE', connectionError })
    assert.equal(list.length, 1)
    assert.ok(list[0].title.includes(cause))
    assert.equal(list[0].severity, 'critical')
  }
})

test('概览无需请求历史，支持证书有效期、资源、卷和 Linux 扩展指标，区分零值与缺失', () => {
  const health = point()
  Object.assign(health.resources, { cpuUsage: 90, memoryAvailable: 0, diskAvailable: 13 * GiB })
  Object.assign(health.host, {
    volumes: [
      { mount: '/build', total: 100, available: 10, files: 2000, filesFree: 0 },
      { mount: '/incomplete', total: 0, available: 0, files: 130, filesFree: null },
    ],
    loadAverage: [6, 5, 3], pressure: { cpu: 25, memory: 11, io: 15 }, swapTotal: GiB, swapFree: 0,
  })
  const tlsCertificate = { expiresAt: new Date(now + 3600_000).toISOString() }
  const issues = findings([], { health, tlsCertificate })
  assert.equal(issues.cpu.severity, 'warning')
  assert.equal(issues.memory.severity, 'critical')
  assert.equal(issues.certificate.severity, 'warning')
  assert.deepEqual(Object.keys(issues).sort(), ['certificate', 'cpu', 'memory', 'workspace', 'load', 'swap',
    'pressure-cpu', 'pressure-memory', 'pressure-io', 'volume-/build', 'inode-/build'].sort())
  assert.equal(inspect([], { health })[0].severity, 'critical')
  health.host = null
  assert.ok(findings([], { health })['missing-host'])
})

test('持续高占用按真实时长判断，频繁手动刷新、采样间断或重启均不能凑满一分钟', () => {
  const samples = minute()
  for (const s of samples) {
    s.resources.cpuUsage = 92
    s.runningTasks = 4
    s.host.blockedProcesses = 2
  }
  const full = findings(samples)
  assert.equal(full.cpu.severity, 'critical')
  assert.equal(full.tasks.severity, 'warning')
  assert.equal(full.blocked.severity, 'warning')
  const frequent = findings(samples.map((s, i) => ({ ...s, at: now - (4 - i) * 500 })))
  assert.equal(frequent.cpu.severity, 'warning')
  assert.equal(frequent.tasks.severity, 'info')
  assert.equal(frequent.blocked.severity, 'info')
  const interrupted = findings([samples[0], samples[3], samples[4]])
  assert.equal(interrupted.cpu.severity, 'warning')
  assert.ok(interrupted.gap)
  samples[3].host.uptimeSeconds = 10
  assert.ok(findings(samples).reboot)
  assert.equal(findings(samples).cpu.severity, 'warning')
})

test('只累计连续样本中的新增 OOM 和各网卡错误，忽略开机累计、回绕、断点和设备更换', () => {
  const samples = minute()
  assert.deepEqual(inspect(samples), [])
  const last = samples.at(-1)
  last.host.oomKills = 2
  last.host.interfaces[0].drops += 7
  const report = findings(samples)
  assert.match(report.oom.evidence, /新增 2 次/)
  assert.match(report['nic-eth0'].evidence, /丢包增加 7/)
  assert.deepEqual(Object.keys(findings([samples[0], last])), ['gap'])
  last.host.uptimeSeconds = 4
  assert.deepEqual(Object.keys(findings(samples)), ['reboot'])
  last.host.uptimeSeconds = 3000
  samples[3].host.oomKills = null
  last.host.interfaces[0].received = 0
  assert.deepEqual(inspect(samples), [])
  last.host.interfaces[0].received = 4000
  last.host.interfaces[0].name = 'eth1'
  assert.deepEqual(inspect(samples), [])
})

test('识别集中增长和吞吐峰值，事件仅在时间窗口内、最新快照匹配时参与判断', () => {
  const samples = minute()
  const last = samples.at(-1)
  Object.assign(last.resources, { memoryAvailable: 4 * GiB, diskAvailable: 90 * GiB })
  Object.assign(last.host, { processes: 280, network: { in: GiB / 4, out: 0 }, diskIO: { in: 0, out: GiB } })
  assert.deepEqual(Object.keys(findings(samples)).sort(),
    ['disk-growth', 'diskIO-spike', 'memory-growth', 'network-spike', 'processes'])
  assert.deepEqual(inspect([point(301), last]), [])
  assert.deepEqual(inspect(samples, { metricAt: now + 500 }), [])
})

test('回看历史样本时仅使用当时及此前的指标，忽略当前离线、禁用、过期证书和后续故障', () => {
  const samples = [180, 165, 150, 135, 120, 105, 90].map(point)
  const pinned = samples[4]
  for (const s of samples.slice(0, 5)) s.resources.cpuUsage = 96
  pinned.host.oomKills = 2
  const latest = samples.at(-1)
  latest.host.oomKills = 12
  latest.host.interfaces[0].errors += 10
  latest.resources.memoryAvailable = 0
  const node = {
    management: 'ENABLED', connection: 'ONLINE', metricAt: latest.at, health: latest,
    tlsCertificate: { expiresAt: new Date(now - 60_000).toISOString() },
  }
  for (const state of [{}, { connection: 'OFFLINE' }, { management: 'DISABLED' }]) {
    const { findings } = hostReport({ ...node, ...state }, samples, now, pinned)
    assert.deepEqual(findings.map(f => f.id).sort(), ['cpu', 'oom'])
    assert.equal(findings.find(f => f.id === 'cpu').severity, 'critical')
    assert.match(findings.find(f => f.id === 'oom').evidence, /新增 2 次/)
  }
})

test('异常记录合并连续高占用，丢包、OOM 和重启不跨间断计算增量', () => {
  const samples = [180, 165, 150, 60, 45, 30, 15, 0].map(point)
  samples.forEach((s, i) => {
    s.resources.cpuUsage = 93
    s.host.oomKills = i === 0 ? 0 : i < 3 ? 1 : 17
    s.host.interfaces[0].drops = i < 2 ? 10 : i < 3 ? 12 : 30
    if (i > 4) s.host.uptimeSeconds -= 2000
  })
  const events = hostIncidents(samples)
  assert.equal(events.filter(e => e.title === '高占用').length, 3)
  assert.equal(events.filter(e => e.title === '采样间断').length, 1)
  assert.equal(events.filter(e => e.title === '疑似重启').length, 1)
  assert.deepEqual(events.filter(e => e.title === '内存不足').map(e => e.detail), ['新增 1 次 OOM Kill'])
  assert.equal(events.find(e => e.title === '网卡异常').sample, samples[2])
  assert.equal(events.length, 7)
  assert.equal(events[0].sample, samples.at(-1))
})
