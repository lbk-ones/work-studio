import type { AgentNode, AgentSample } from './studio'

export function utilization(total: number | undefined, available?: number | null) {
  if (!total || total < 0 || available == null || !Number.isFinite(available) || available < 0 || available > total) return undefined
  return 100 * (total - available) / total
}

export function percent(value?: number) {
  return value == null ? '—' : value.toFixed(1) + '%'
}

export function uptime(seconds?: number) {
  if (seconds == null) return '—'
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor(seconds / 3600) % 24
  const minutes = Math.floor(seconds / 60) % 60
  return (days ? days + ' 天 ' : '') + (hours || days ? hours + ' 小时 ' : '') + minutes + ' 分'
}

export const highUsage = 90
export function warnings(node: Pick<AgentNode, 'connection' | 'health'>) {
  if (node.connection !== 'ONLINE') return []
  const { resources: r, host } = node.health
  const alarms: string[] = []
  if (r.cpuUsage >= highUsage) alarms.push('CPU')
  if ((utilization(r.memoryTotal, r.memoryAvailable) ?? 0) >= highUsage) alarms.push('内存')
  if ((utilization(r.diskTotal, r.diskAvailable) ?? 0) >= highUsage) alarms.push('工作区磁盘')
  for (const disk of host?.volumes ?? []) {
    if ((utilization(disk.total, disk.available) ?? 0) >= highUsage) alarms.push(disk.mount)
    if ((utilization(disk.files, disk.filesFree) ?? 0) >= highUsage) alarms.push(disk.mount + ' inode')
  }
  return alarms
}

export function hostState(node: AgentNode) {
  if (node.management === 'DISABLED') return '已禁用'
  if (node.management !== 'ENABLED') return '待配置'
  return node.connection === 'ONLINE' ? '在线' : '离线'
}

export function matchesHost(n: AgentNode, query: string) {
  const p = n.capabilities.platform
  const text = [n.name, n.id, n.address, p.hostname, p.os, p.arch, ...(n.tags ?? [])].join(' ').toLowerCase()
  return query.toLowerCase().trim().split(/\s+/).every(term => text.includes(term))
}

export function sampleTime(at?: number) {
  if (!at) return '—'
  const date = new Date(at)
  return (date.getMonth() + 1) + '/' + date.getDate() + ' ' + date.toTimeString().slice(0, 8)
}

export type Series = { label: string; color: string; read: (s: AgentSample) => number | undefined }
export type TrendKind = 'usage' | 'network' | 'disk' | 'capacity' | 'tasks' | 'pressure' | 'processes' | 'load'
export const trends: Record<TrendKind, Series[]> = {
  usage: [
    { label: 'CPU', color: '#6656db', read: s => s.resources.cpuCount ? s.resources.cpuUsage : undefined },
    { label: '内存', color: '#1189a6', read: s => utilization(s.resources.memoryTotal, s.resources.memoryAvailable) },
  ],
  capacity: [
    { label: '工作区', color: '#3575c8', read: s => utilization(s.resources.diskTotal, s.resources.diskAvailable) },
    { label: '交换空间', color: '#9062bf', read: s => utilization(s.host?.swapTotal, s.host?.swapFree) },
  ],
  tasks: [
    { label: '运行中', color: '#168360', read: s => s.maxConcurrency ? s.runningTasks : undefined },
    { label: '并发上限', color: '#8994ae', read: s => s.maxConcurrency || undefined },
  ],
  load: [
    { label: '1 分钟', color: '#6656db', read: s => s.host?.loadAverage?.[0] },
    { label: '5 分钟', color: '#1189a6', read: s => s.host?.loadAverage?.[1] },
    { label: '15 分钟', color: '#cc6b24', read: s => s.host?.loadAverage?.[2] },
  ],
  pressure: [
    { label: 'CPU', color: '#6656db', read: s => s.host?.pressure?.cpu ?? undefined },
    { label: '内存', color: '#1189a6', read: s => s.host?.pressure?.memory ?? undefined },
    { label: 'I/O', color: '#cc6b24', read: s => s.host?.pressure?.io ?? undefined },
  ],
  processes: [
    { label: '进程总数', color: '#3575c8', read: s => s.host?.processes },
    { label: '等待 I/O', color: '#cc6b24', read: s => s.host?.blockedProcesses ?? undefined },
  ],
  network: [
    { label: '接收', color: '#147c60', read: s => s.host?.network?.in },
    { label: '发送', color: '#3d75d8', read: s => s.host?.network?.out },
  ],
  disk: [
    { label: '读取', color: '#9662c9', read: s => s.host?.diskIO?.in },
    { label: '写入', color: '#cc6b24', read: s => s.host?.diskIO?.out },
  ],
}

// 采样间断时分段绘制，缺失值既不连线也不按 0 计算。
export function segments(samples: AgentSample[], series: Series) {
  const groups: { at: number; value: number }[][] = []
  let line: { at: number; value: number }[] | undefined
  for (const sample of samples) {
    const value = series.read(sample)
    if (value == null || !Number.isFinite(value) || value < 0) {
      line = undefined
      continue
    }
    if (!line || sample.at - line[line.length - 1].at > 32000) {
      line = []
      groups.push(line)
    }
    line.push({ at: sample.at, value })
  }
  return groups
}

// 保留每个像素区间的高低点。先按采样中断分段，缩放长时间序列时仍能看到尖峰和断点。
export function compactLine(line: { at: number; value: number }[], width: number) {
  if (line.length <= width * 2) return line
  const result = [line[0]]
  for (let i = 1; i < line.length - 1;) {
    let min = i, max = i
    const end = Math.min(line.length - 1, i + Math.ceil(line.length / width))
    for (; i < end; i++) {
      if (line[i].value < line[min].value) min = i
      if (line[i].value > line[max].value) max = i
    }
    result.push(line[Math.min(min, max)])
    if (max !== min) result.push(line[Math.max(min, max)])
  }
  result.push(line[line.length - 1])
  return result
}
