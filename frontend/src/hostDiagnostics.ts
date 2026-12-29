import type { AgentNode, AgentSample } from './studio'
import { percent, utilization, warnings } from './agentMonitor.ts'

export type Finding = {
  id: string
  severity: 'critical' | 'warning' | 'info'
  title: string
  evidence: string
  advice: string
}

type Report = (id: string, severity: Finding['severity'], title: string, evidence: string, advice: string) => void
const priority = { critical: 0, warning: 1, info: 2 }
const MiB = 1024 ** 2
function size(n: number) {
  if (n < 1024) return n.toFixed(0) + ' B'
  if (n < MiB) return (n / 1024).toFixed(1) + ' KiB'
  return n >= 1024 * MiB ? (n / MiB / 1024).toFixed(1) + ' GiB' : (n / MiB).toFixed(1) + ' MiB'
}
const seconds = (ms: number) => Math.round(ms / 1000) + ' 秒'
const timestamp = (at: number) => new Date(at).toLocaleString('zh-CN', { hour12: false })
const used = (total?: number | null, free?: number | null) =>
  total != null && free != null ? utilization(total, free) ?? NaN : NaN

function offlineReason(error: string) {
  if (/拒绝认证|口令|unauthorized/i.test(error))
    return ['Agent 认证失败', '核对节点 ID、控制端证书登记和连接口令，再从节点详情测试连接。']
  if (/协议版本|节点 ID/.test(error))
    return ['Agent 身份或版本不匹配', '核对连接地址和节点 ID，确认两端协议版本兼容。']
  if (/证书|x509|tls/i.test(error))
    return ['TLS 连接失败', '核对两端时钟、证书有效期、证书绑定地址及控制端证书登记。']
  if (/no such host|lookup |getaddrinfo|解析失败/i.test(error))
    return ['主机名解析失败', '核对节点域名，在控制端检查 DNS 解析结果和内网接入状态。']
  if (/refused|拒绝连接|积极拒绝/i.test(error))
    return ['节点拒绝连接', '确认 Agent 服务正在运行，监听的地址和端口与节点配置一致。']
  if (/timeout|deadline exceeded|超时/i.test(error))
    return ['连接超时', '检查两端网络、代理和防火墙策略，核对 Agent 日志中是否有超时或资源耗尽记录。']
  return ['节点离线', '检查 Agent 服务状态、地址和网络连通性，在节点详情测试连接并核对错误信息。']
}

// 只比较当前心跳之前、同一次开机且连续的样本。手动刷新可能产生间距很短的点，
// 所以持续性按经过的时间判定，不能用样本数代替。
function recentSamples(samples: AgentSample[], at: number, report: Report, historical: boolean) {
  let end = samples.length
  while (end && samples[end - 1].at > at) end--
  if (!end || samples[end - 1].at !== at) return []
  let start = end - 1
  while (start > 0) {
    const a = samples[start - 1], b = samples[start]
    // 在中断后的第一个快照上允许核对断点本身，仍不跨越断点计算速率。
    if (a.at < at - 300_000 && !(historical && b.at === at && b.at - a.at > 32_000)) break
    const previous = a.host?.uptimeSeconds, current = b.host?.uptimeSeconds
    if (previous != null && current != null && current < previous) {
      report('reboot', 'warning', '主机运行时长回退', timestamp(b.at) + '，运行时长从 ' + previous + ' 秒降至 ' + current + ' 秒',
        '核对计划重启、系统关机事件及内核日志，确认服务和未完成任务是否恢复。')
      break
    }
    if (b.at - a.at > 32_000) {
      report('gap', 'info', '近期采样有间断', timestamp(b.at) + ' 恢复采样，两次心跳间隔 ' + seconds(b.at - a.at),
        '核对桌面端运行时间、系统休眠和 Agent 重连记录。增量仅使用恢复后的连续数据。')
      break
    }
    start--
  }
  return samples.slice(start, end)
}

function collectNetworkChanges(a: AgentSample['host'], b: AgentSample['host'],
  changes: Map<string, { errors: number, drops: number }>) {
  if (!a?.interfaces?.length || !b?.interfaces?.length) return
  const old = new Map(a.interfaces.map(n => [n.name, n]))
  for (const nic of b.interfaces) {
    const prev = old.get(nic.name)
    if (!prev || nic.received < prev.received || nic.sent < prev.sent ||
        nic.errors < prev.errors || nic.drops < prev.drops) continue
    if (nic.errors === prev.errors && nic.drops === prev.drops) continue
    const delta = changes.get(nic.name) ?? { errors: 0, drops: 0 }
    delta.errors += nic.errors - prev.errors
    delta.drops += nic.drops - prev.drops
    changes.set(nic.name, delta)
  }
}

function checkHistory(points: AgentSample[], report: Report) {
  if (points.length < 2) return
  const first = points[0], latest = points[points.length - 1]
  const duration = latest.at - first.at
  const span = seconds(duration) + '内'
  const previous = first.resources, current = latest.resources
  const before = first.host?.processes, after = latest.host?.processes
  if (duration >= 60_000) {
    if (before && after && after >= before * 1.5 && after - before >= 50)
      report('processes', 'warning', '进程数量快速增长', span + '从 ' + before + ' 增至 ' + after,
        '按父进程分组查看新增进程，核对批处理并发、子进程回收和服务反复拉起记录。')
    const growth = previous.memoryAvailable - current.memoryAvailable
    if (current.memoryTotal > 0 && current.memoryTotal === previous.memoryTotal &&
        growth >= Math.max(256 * MiB, current.memoryTotal * 0.2) && current.memoryAvailable < current.memoryTotal * 0.3)
      report('memory-growth', 'warning', '可用内存快速减少', span + '减少 ' + size(growth) + '，剩余 ' + size(current.memoryAvailable),
        '按进程比较常驻内存增量，检查新任务、缓存增长与容器限额，持续观察任务结束后内存是否释放。')
    const consumed = previous.diskAvailable - current.diskAvailable
    if (current.diskTotal && current.diskTotal === previous.diskTotal &&
        consumed >= Math.max(512 * MiB, current.diskTotal * 0.05))
      report('disk-growth', 'warning', '工作区磁盘可用空间骤减', span + '减少 ' + size(consumed) + '，剩余 ' + size(current.diskAvailable),
        '按大小和修改时间核对构建产物、日志、缓存和临时目录，检查日志轮转与保留策略。')
  }

  let kills = 0
  const changes = new Map<string, { errors: number, drops: number }>()
  for (let i = 1; i < points.length; i++) {
    const a = points[i - 1].host, b = points[i].host
    if (a?.oomKills != null && b?.oomKills != null && b.oomKills >= a.oomKills)
      kills += b.oomKills - a.oomKills
    collectNetworkChanges(a, b, changes)
  }
  if (kills > 0)
    report('oom', 'critical', '内核因内存不足终止进程', span + '新增 ' + kills + ' 次 OOM Kill',
      '从内核日志核对被终止的进程和时间，区分容器限额与主机内存耗尽，检查服务恢复情况。')
  for (const [name, change] of changes)
    report('nic-' + name, 'warning', name + ' 新增网络错误或丢包',
      span + '错误增加 ' + change.errors + '，丢包增加 ' + change.drops,
      '检查该网卡及对端端口的错误计数、链路状态和队列溢出，结合吞吐峰值排查拥塞。')

  for (const kind of ['network', 'diskIO'] as const) {
    const speeds = points.map(p => p.host?.[kind]).map(v => v ? v.in + v.out : NaN)
    const rate = speeds.pop()!
    const base = speeds.filter(Number.isFinite).sort((a, b) => a - b)
    if (duration < 60_000 || base.length < 4) continue
    const median = (base[Math.floor((base.length - 1) / 2)] + base[Math.floor(base.length / 2)]) / 2
    const network = kind === 'network'
    if (rate >= Math.max(median * 5, (network ? 10 : 50) * MiB))
      report(kind + '-spike', 'info', network ? '网络收发量突增' : '磁盘读写量突增',
        '当前合计 ' + size(rate) + '/s，之前 ' + seconds(duration) + '的中位数为 ' + size(median) + '/s',
        network ? '对照制品传输和备份时间，查看占用带宽的进程及丢包增量。'
          : '对照构建、日志及备份时间，结合磁盘延迟和队列长度判断是否存在 I/O 瓶颈。')
  }
}

function inspect(node: AgentNode, samples: AgentSample[], now: number, report: Report, historical?: AgentSample) {
  if (!historical && node.management !== 'ENABLED') {
    const disabled = node.management === 'DISABLED'
    report('inactive', 'info', disabled ? '节点已禁用' : '节点待配置', '当前未启用心跳采集',
      disabled ? '如需采集，在节点详情重新启用该节点。' : '补全节点连接配置并测试连接。')
    return '仅检查节点状态'
  }
  const expiry = Date.parse(node.tlsCertificate?.expiresAt ?? '')
  if (!historical && expiry - now < 14 * 86_400_000) {
    const expired = expiry <= now
    report('certificate', expired ? 'critical' : 'warning', expired ? '绑定证书已过期' : '绑定证书将在 14 天内到期',
      '有效期至 ' + timestamp(expiry), '核对服务器证书续期状态，确认证书更新后节点绑定和系统时间正确。')
  }
  if (!historical && node.connection !== 'ONLINE') {
    const [title, advice] = offlineReason(node.connectionError ?? '')
    report('offline', 'critical', title, node.connectionError || '尚未建立可用的 Agent 连接', advice)
    return '仅检查节点状态与连接配置'
  }
  const at = historical?.at ?? node.metricAt
  if (!at) {
    report('waiting', 'info', '等待首次心跳', '尚无本次采集的资源数据', '点击刷新获取新样本，或等待下一次心跳。')
    return '等待有效心跳'
  }
  if (!historical && (now - at >= 45_000 || at - now > 5_000)) {
    report('stale', 'warning', '心跳时间异常', '最近一次采样于 ' + timestamp(at),
      '确认控制端时钟和 Agent 连接状态后重新采集。暂不使用该快照判断当前资源占用。')
    return '等待有效心跳'
  }
  const { resources: r, host: h, runningTasks, maxConcurrency } = historical ?? node.health
  const points = recentSamples(samples, at, report, !!historical)
  checkHistory(points, report)
  const sustained = (match: (s: AgentSample) => boolean) => {
    for (let i = points.length - 1; i >= 0; i--) {
      if (!match(points[i])) break
      if (at - points[i].at >= 60_000) return true
    }
    return false
  }
  if (!h)
    report('missing-host', 'info', '缺少主机扩展指标', '本次心跳没有设备、进程和负载数据',
      '确认 Agent 已升级，检查系统计数器读取权限及磁盘采集是否超时。')
  if (!r.memoryTotal || !r.diskTotal || !r.cpuCount)
    report('partial', 'info', '基础指标不完整', 'CPU 核数、物理内存总量或工作区容量未完整上报',
      '检查 Agent 版本、系统采集权限和工作区所在文件系统状态。')
  if (r.cpuCount && r.cpuUsage >= 90) {
    const busy = sustained(s => s.resources.cpuCount > 0 && s.resources.cpuUsage >= 90)
    report('cpu', busy ? 'critical' : 'warning', busy ? 'CPU 持续高占用' : 'CPU 使用率偏高',
      '当前 ' + percent(r.cpuUsage) + (busy ? '，连续至少 1 分钟达到 90%' : '，告警阈值 90%'),
      '按 CPU 占用定位进程和线程，核对同时运行的构建、压缩及编译任务，检查并发配置。')
  }
  const load = h?.loadAverage?.[0]
  if (r.cpuCount > 0 && load != null && load >= 1.5 * r.cpuCount)
    report('load', 'warning', '平均负载达到核数的 1.5 倍或以上', '1 分钟负载 ' + load.toFixed(2) + '，共 ' + r.cpuCount + ' 个逻辑核',
      '对比 CPU 与 I/O 压力。CPU 空闲时，重点检查不可中断睡眠进程及存储响应时间。')
  if (maxConcurrency > 0 && runningTasks >= maxConcurrency) {
    const full = sustained(s => s.maxConcurrency > 0 && s.runningTasks >= s.maxConcurrency)
    report('tasks', full ? 'warning' : 'info', '本端任务槽位已满',
      '已占用 ' + runningTasks + ' / ' + maxConcurrency + (full ? '，持续至少 1 分钟' : ''),
      '查看排队任务和长时间运行的构建，结合 CPU、内存余量评估任务错峰与并发上限。')
  }
  const memory = used(r.memoryTotal, r.memoryAvailable)
  if (memory >= 90)
    report('memory', memory >= 97 ? 'critical' : 'warning', '物理内存紧张',
      '已用 ' + percent(memory) + '，可用 ' + size(r.memoryAvailable),
      '按常驻内存排序，核对应用堆、容器限额及换页活动，查看是否出现内存不足事件。')
  const swap = used(h?.swapTotal, h?.swapFree)
  if (swap >= 80)
    report('swap', memory >= 85 ? 'warning' : 'info', '交换空间使用率偏高', '交换空间已用 ' + percent(swap),
      '结合可用内存及持续换入换出速率判断实时压力，历史换出的冷页也会占用交换空间。')
  function checkDisk(id: string, label: string, total: number | undefined, available: number) {
    const usage = used(total, available)
    if (usage >= 90)
      report(id, usage >= 97 ? 'critical' : 'warning', label + ' 空间紧张',
        '已用 ' + percent(usage) + '，可用 ' + size(available),
        '检查日志、临时文件和制品占用，核对配额与保留策略，确认后再安排清理或扩容。')
  }
  checkDisk('workspace', '工作区磁盘', r.diskTotal, r.diskAvailable)
  for (const v of h?.volumes ?? []) {
    checkDisk('volume-' + v.mount, v.mount, v.total, v.available)
    const inodes = used(v.files, v.filesFree)
    if (inodes >= 90)
      report('inode-' + v.mount, inodes >= 97 ? 'critical' : 'warning', v.mount + ' 的 inode 余量不足',
        'inode 已用 ' + percent(inodes) + '，剩余 ' + v.filesFree + ' 个',
        '检查大量小文件所在的缓存、依赖和临时目录。即使还有可用字节，inode 用尽也会导致创建文件失败。')
  }
  if (h?.blockedProcesses && h.blockedProcesses > 0)
    report('blocked', sustained(s => (s.host?.blockedProcesses ?? 0) > 0) ? 'warning' : 'info',
      '存在 I/O 阻塞', '当前有 ' + h.blockedProcesses + ' 个进程等待 I/O',
      '查看进程等待点，核对块设备延迟、网络文件系统挂载和内核日志，观察阻塞是否持续。')
  const pressureChecks = [
    ['cpu', 'CPU', 25, '检查运行队列与容器 CPU 配额，核对高并发任务。'],
    ['memory', '内存', 10, '核对内存回收、换页速率和容器内存上限。'],
    ['io', 'I/O', 10, '按设备查看读写延迟和队列，定位密集读写进程。'],
  ] as const
  for (const [key, name, threshold, advice] of pressureChecks) {
    const value = h?.pressure?.[key]
    if (value != null && value >= threshold)
      report('pressure-' + key, 'warning', name + ' 等待压力偏高',
        'PSI some avg10 为 ' + percent(value) + '，阈值 ' + threshold + '%', advice)
  }
  if (points.length > 1) return '近 5 分钟内的 ' + points.length + ' 个连续样本'
  return historical ? '仅分析所选快照，此前缺少连续样本' : '仅分析当前快照，连续采样后可检查变化'
}

export function hostReport(node: AgentNode, samples: AgentSample[], now: number, historical?: AgentSample) {
  const findings: Finding[] = []
  const scope = inspect(node, samples, now, (id, severity, title, evidence, advice) => {
    findings.push({ id, severity, title, evidence, advice })
  }, historical)
  findings.sort((a, b) => priority[a.severity] - priority[b.severity])
  return { findings, scope }
}

export function diagnoseHost(node: AgentNode, samples: AgentSample[], now: number): Finding[] {
  return hostReport(node, samples, now).findings
}

type Incident = { title: string, start: number, sample: AgentSample, detail: string }

// 扫描一次原始样本，合并连续的容量告警。断点或重启后重新建立计数基准。
export function hostIncidents(samples: AgentSample[]) {
  const events: Incident[] = []
  let ongoing = new Map<string, Incident>()
  for (let i = 0; i < samples.length; i++) {
    const sample = samples[i], previous = samples[i - 1]
    const add = (title: string, detail: string) => {
      const item = { title, detail, start: sample.at, sample }
      events.push(item)
      return item
    }
    if (previous) {
      const a = previous.host, b = sample.host
      const gap = sample.at - previous.at
      const reboot = a?.uptimeSeconds != null && b?.uptimeSeconds != null && b.uptimeSeconds < a.uptimeSeconds
      if (gap > 32_000 || reboot) {
        ongoing.clear()
        if (gap > 32_000) add('采样间断', '两次心跳间隔 ' + seconds(gap))
        if (reboot) add('疑似重启', '系统运行时长回退')
      } else {
        if (a?.oomKills != null && b?.oomKills != null && b.oomKills > a.oomKills)
          add('内存不足', '新增 ' + (b.oomKills - a.oomKills) + ' 次 OOM Kill')
        const changes = new Map<string, { errors: number, drops: number }>()
        collectNetworkChanges(a, b, changes)
        for (const [name, delta] of changes)
          add('网卡异常', name + ' 错误 +' + delta.errors + '，丢包 +' + delta.drops)
      }
    }
    const next = new Map<string, Incident>()
    for (const name of warnings({ connection: 'ONLINE', health: sample })) {
      const item = ongoing.get(name) ?? add('高占用', name)
      item.sample = sample
      next.set(name, item)
    }
    ongoing = next
  }
  return events.sort((a, b) => b.sample.at - a.sample.at)
}
