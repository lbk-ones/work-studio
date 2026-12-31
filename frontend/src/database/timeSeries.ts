import type { Cell, Column, DBObject } from './api'
import { forceQuote, qualified } from './dialect.ts'

export const sampleLimit = 600
export const lineLimit = 8
export const seriesColors = ['#6156dc', '#0a877e', '#de6b2c', '#2867c5', '#ae487f', '#578c20', '#926a33', '#524163']
export type MetricShape = { timestamp: string; metrics: string[]; tags: string[]; childTable: boolean }
export type SeriesRequest = { engine: string; table: DBObject; shape: MetricShape; value: string; start: number; end: number }
export type PlotPoint = { time: number; value: number; raw: string }

export function metricShape(engine: string, table: DBObject, columns: Column[]): MetricShape {
  const ts = columns.find(c => c.comment === 'TIME') || columns.find(c => c.jdbcType === 93)
  if (!ts) throw new Error('未识别时间列，请查看建表语句。')
  const metrics = columns.filter(c => c.comment !== 'TAG' && [4, 5, 6, 7, 8, 2, 3, -5, -6].includes(c.jdbcType)).map(c => c.name)
  const tags = columns.filter(c => c.comment === 'TAG').map(c => c.name)
  if (!metrics.length) throw new Error('未找到数值字段。')
  if (engine === 'iotdb' && tags.length > 16) throw new Error('标签列超过 16 项，请使用自定义查询限定设备。')
  return { timestamp: ts.name, metrics, tags, childTable: engine === 'tdengine' && table.type === 'SUPER TABLE' }
}

export function rangeSQL({ engine, table, shape, value, start, end }: SeriesRequest) {
  const td = engine === 'tdengine'
  if (!td && engine !== 'iotdb') throw new Error('该连接不支持时序查询。')
  if (!shape.metrics.includes(value) || !table.catalog) throw new Error('请选择具体数据库和数值列。')
  if (![start, end].every(Number.isSafeInteger) || end <= start || start < 0 || end >= 253402300800000)
    throw new Error('请输入有效的起止时间，结束时间需晚于开始。')
  if ([table.catalog, table.name, shape.timestamp, value, ...shape.tags].some(s => !s || /[\\\x00-\x1f]/u.test(s)))
    throw new Error('当前标识符需在 SQL 编辑器中手动处理。')
  const name = (s: string) => forceQuote(engine, s)
  const boundary = (n: number) => {
    const utc = new Date(n).toISOString()
    return td ? "'" + utc + "'" : utc.replace(/Z$/, '+00:00')
  }
  const ts = name(shape.timestamp)
  const groups = td ? (shape.childTable ? ['tbname'] : []) : shape.tags.map(name)
  const fields = ['CAST(' + ts + ' AS ' + (td ? 'BIGINT' : 'INT64') + ')', name(value), ...groups]
  return 'SELECT ' + fields.join(', ') + ' FROM ' + qualified(engine, table, true)
    + ' WHERE ' + ts + ' >= ' + boundary(start) + ' AND ' + ts + ' < ' + boundary(end)
    + ' ORDER BY ' + ts + ' DESC LIMIT ' + (sampleLimit + 1)
}

// The protocol keeps time as an integer string. Resolve precision from the
// actual selected interval. Never plot a guessed timestamp outside it.
export function seriesTime(value: Cell, start: number, end: number): number {
  if (!value || !/^\d{1,22}$/.test(value)) throw new Error('无法解析时间戳。')
  const raw = BigInt(value)
  const candidates = [1n, 1000n, 1000000n].map(factor => Number(raw / factor))
    .filter(n => n >= start && n < end)
  if (candidates.length !== 1) throw new Error('无法唯一确定数据库时间精度，请缩小查询范围。')
  return candidates[0]
}

export function seriesData(rows: Cell[][], start: number, end: number) {
  const groups = new Map<string, { name: string; color: string; points: PlotPoint[] }>()
  let omitted = 0, missing = 0
  let min = Infinity, max = -Infinity
  for (const row of rows.slice(0, sampleLimit)) {
    const raw = row[1]
    if (raw == null || raw.trim() === '' || !Number.isFinite(Number(raw))) { missing++; continue }
    const key = JSON.stringify(row.slice(2))
    if (!groups.has(key)) {
      if (groups.size >= lineLimit) { omitted++; continue }
      const name = row.slice(2).map(v => v == null ? 'NULL' : v).join(' / ').slice(0, 200)
      groups.set(key, { name: name || '当前表', color: seriesColors[groups.size], points: [] })
    }
    const value = Number(raw)
    min = Math.min(min, value)
    max = Math.max(max, value)
    groups.get(key)!.points.push({ time: seriesTime(row[0], start, end), value, raw })
  }
  for (const g of groups.values()) g.points.reverse()
  return { lines: [...groups.values()], min, max, omitted, missing, more: rows.length > sampleLimit }
}
