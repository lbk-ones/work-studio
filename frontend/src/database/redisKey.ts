import type { Request, Response } from './api'

export type RedisView = 'status' | 'key' | 'command'
export type RedisTarget = { catalog: string; key?: string }
export const keyTypes = ['string', 'hash', 'list', 'set', 'zset', 'stream'] as const
export type RedisType = typeof keyTypes[number]
export type RedisRow = { field: string; value: string; score: string }
export type RedisPage = { type: RedisType; ttl: number; total: number; next: string; rows: RedisRow[] }
export type RedisChange = {
  op: 'create' | 'rename' | 'expire' | 'add' | 'update' | 'remove'
  key: string
  type: RedisType
  ttl?: number
  newKey?: string
  field?: string
  value?: string
  score?: string
  previous?: string
  previousScore?: string
}
export type RedisOperation = RedisChange | { op: 'read'; key: string; cursor: string }
// True when removing the last member also removed the key.
export type RedisWrite = (catalog: string, change: RedisChange) => Promise<boolean>

export function keyRequest(catalog: string, operation: RedisOperation): Request {
  if (!/^\d+$/.test(catalog)) throw new Error('请选择 Redis 数据库')
  return {
    action: operation.op === 'read' ? 'nativeRead' : 'query', objectType: 'REDIS KEY',
    catalog, sql: JSON.stringify(operation), limit: 100, timeout: 15,
  }
}

export function keyPage(response: Response): RedisPage {
  if (response.truncated || response.more) throw new Error('键数据不完整，请重新加载')
  if (!response.rows.length || response.columns.map(c => c.name).join(',') !== 'type,ttl,total,next,field,value,score')
    throw new Error('未获取到键详情，请检查 Redis 权限和 Agent 版本')
  const [type, ttl, total, next] = response.rows[0]
  if (!keyTypes.includes(type as RedisType) || ttl == null || !Number.isFinite(+ttl) || total == null || !Number.isFinite(+total))
    throw new Error('Redis 返回了无效的键详情')
  const rows = response.rows.flatMap(([, , , , field, value, score]) =>
    value == null ? [] : [{ field: field ?? '', value, score: score ?? '' }])
  return { type: type as RedisType, ttl: +ttl, total: +total, next: next ?? '', rows }
}

export function redisTTL(seconds: number) {
  if (seconds === -1) return '永久'
  if (seconds < 1) return '即将过期'
  const units: [number, string][] = [[86400, '天'], [3600, '小时'], [60, '分'], [1, '秒']]
  const parts: string[] = []
  for (const [size, unit] of units) {
    const n = Math.floor(seconds / size)
    if (n) parts.push(n + ' ' + unit)
    seconds %= size
  }
  return parts.join(' ')
}

export function redisTypeIcon(type: string) {
  const labels: Record<string, string> = { string: 'S', hash: 'H', list: 'L', set: 'S', zset: 'Z', stream: 'X' }
  return labels[type] || '?'
}

export function validateKeyChange(change: RedisChange) {
  if (change.op === 'create' && !change.key.length) return '请输入键名'
  if (change.op === 'rename') {
    if (!change.newKey?.length) return '请输入新键名'
    if (change.newKey === change.key) return '新键名和原键名相同'
  }
  if (change.op === 'expire' || change.op === 'create') {
    const n = change.ttl
    if (n !== -1 && (!n || !Number.isInteger(n) || n < 1 || n > 2147483647)) return '有效期须为 1 至 2147483647 秒，或选择永久'
  }
  if (change.value !== undefined) {
    if (change.type === 'zset' && (!change.score?.trim() || !Number.isFinite(Number(change.score)))) return '请输入有效的分值'
    if (change.type === 'stream') {
      try {
        const fields = JSON.parse(change.value)
        if (fields && typeof fields === 'object' && !Array.isArray(fields) && Object.keys(fields).length &&
            Object.values(fields).every(v => ['number', 'string', 'boolean'].includes(typeof v))) return ''
      } catch { /* Show the same field requirements for invalid JSON. */ }
      return '消息须为非空 JSON 对象，字段值可用字符串、数字或布尔值'
    }
  }
  return ''
}
