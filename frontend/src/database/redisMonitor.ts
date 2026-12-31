export type RedisStats = Partial<Record<string, string>>
export type Snapshot = { time: number, nodes: RedisStats[] }

export const sampleInterval = 5000
export const bucketSize = (minutes: number) => minutes > 60 ? minutes * 60_000 / 720 : 0

// Long-range reads return the last point per time bucket. Incremental
// updates replace that bucket's point rather than accumulating raw samples.
export function mergeHistory(history: Snapshot[], samples: Snapshot[], minutes: number, now = Date.now()) {
  const since = now - minutes * 60_000
  const merged = history.filter(point => point.time >= since)
  const bucket = bucketSize(minutes)
  for (const sample of samples) {
    if (sample.time < since) continue
    const last = merged.at(-1)
    if (last && (sample.time === last.time || (bucket && Math.floor(last.time / bucket) === Math.floor(sample.time / bucket)))) merged.pop()
    merged.push(sample)
  }
  return merged
}

export function summary(frame: Snapshot, address: string) {
  const nodes = frame.nodes.filter(node => !address || node.node === address)
  const sum = (field: string) => nodes.length ? nodes.reduce((total, row) => total + Number(row[field] || NaN), 0) : NaN
  const hits = sum('keyspace_hits'), misses = sum('keyspace_misses')
  const uptime = nodes.length ? Math.min(...nodes.map(row => Number(row.uptime_in_seconds || NaN))) : NaN
  return {
    time: frame.time, uptime,
    ops: sum('instantaneous_ops_per_sec'), memory: sum('used_memory'), clients: sum('connected_clients'),
    blocked: sum('blocked_clients'), hits, misses, hitRate: hits / (hits + misses) * 100,
    input: sum('instantaneous_input_kbps'), output: sum('instantaneous_output_kbps'),
    keys: sum('keys'), expires: sum('expires'), evicted: sum('evicted_keys'),
  }
}

export function metric(n: number, unit = '') {
  return Number.isFinite(n) ? n.toLocaleString('zh-CN', { maximumFractionDigits: 2 }) + unit : '—'
}

export function uptime(seconds: number) {
  if (!Number.isFinite(seconds) || seconds < 0) return '—'
  if (seconds >= 86400) return metric(Math.floor(seconds / 86400), ' 天')
  if (seconds >= 3600) return metric(Math.floor(seconds / 3600), ' 小时')
  if (seconds >= 60) return metric(Math.floor(seconds / 60), ' 分钟')
  return metric(Math.floor(seconds), ' 秒')
}

export type Reading = ReturnType<typeof summary>
export type TrendKey = 'ops' | 'clients' | 'memory' | 'input' | 'output'

// Preserve gaps in time and missing node readings instead of drawing a line
// across a pause or interpreting a missing value as zero.
export function trend<Key extends string>(samples: (Record<Key, number> & { time: number })[], keys: Key[],
  minutes = 5, interval = sampleInterval) {
  const end = samples.at(-1)?.time ?? 0
  const start = Math.min(samples[0]?.time ?? end, end - 6 * interval)
  const peak = Math.max(0, ...samples.flatMap(sample => keys.map(key => sample[key]).filter(Number.isFinite)))
  const scale = 10 ** Math.floor(Math.log10(peak || 1))
  const ceiling = Math.ceil((peak || 1) / scale * 1.1) * scale
  const x = (time: number) => 100 * (time - start) / (end - start)
  const y = (value: number) => 100 - 100 * value / ceiling
  const lines = keys.map(key => {
    const segments: { x: number, y: number }[][] = []
    let last = -Infinity
    for (const sample of samples) {
      const value = sample[key]
      if (!Number.isFinite(value)) { last = -Infinity; continue }
      if (sample.time - last > Math.max(3 * interval, bucketSize(minutes) + 2 * interval)) segments.push([])
      segments.at(-1)!.push({ x: x(sample.time), y: y(value) })
      last = sample.time
    }
    return segments.map(points => ({
      first: points[0],
      path: 'M' + points.map(p => p.x + ',' + p.y).join(' L'),
    }))
  })
  return { start, end, ceiling, x, y, lines }
}
