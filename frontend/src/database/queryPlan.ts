import type { Cell, Response } from './api'

export type PlanNode = {
  title: string; target: string; access: string; depth: number
  rows?: number; cost?: number; details: [string, string][]
}
export type Plan = { format: string; nodes: PlanNode[]; notice: string }
type Source = Pick<Response, 'columns' | 'rows' | 'truncated'>
type RecordValue = Record<string, unknown>
const maxNodes = 300, maxDepth = 64, maxChars = 512 * 1024
const record = (v: unknown): v is RecordValue => !!v && typeof v === 'object' && !Array.isArray(v)
const label = (v: unknown, size = 200) => {
  const s = v == null || typeof v === 'object' ? '' : String(v)
  return s.length > size ? s.slice(0, size) + '…' : s
}
function number(v: unknown) {
  if (typeof v !== 'number' && (typeof v !== 'string' || !v.trim())) return
  const n = Number(v)
  return Number.isFinite(n) && n >= 0 ? n : undefined
}
function props(v: RecordValue): [string, string][] {
  const items: [string, string][] = []
  for (const [key, value] of Object.entries(v)) {
    if (items.length >= 20) break
    const text = Array.isArray(value) ? value.slice(0, 15).map(item => label(item, 80)).filter(Boolean).join(', ') : label(value, 400)
    if (text) items.push([key.slice(0, 80), text])
  }
  return items
}
function node(title: string, depth: number, data: Partial<PlanNode> = {}): PlanNode {
  return { title: label(title), depth, target: '', access: '', details: [], ...data }
}

// Only walk known operator containers. Long plans and untrusted JSON from a
// server must not turn into an unbounded tree or a stack overflow in Vue.
function fromJSON(value: unknown, plan: Plan) {
  const pg = Array.isArray(value) ? value[0]?.Plan : record(value) ? value.Plan : undefined
  const mysql = record(value) ? value.query_block : undefined
  if (!record(pg) && !record(mysql)) return
  const append = (obj: unknown, depth: number, kind = '') => {
    if (!record(obj) || plan.notice) return
    if (depth >= maxDepth || plan.nodes.length >= maxNodes) {
      plan.notice = '已达节点或深度上限，剩余内容请查看原始结果。'
      return
    }
    if (pg) {
      const title = label(obj['Node Type'])
      if (!title) return
      plan.nodes.push(node(title, depth, {
        target: label(obj['Relation Name'] ?? obj['CTE Name'] ?? obj.Alias),
        access: label(obj['Index Name'] ?? obj['Join Type'] ?? obj.Strategy),
        rows: number(obj['Plan Rows']), cost: number(obj['Total Cost']), details: props(obj),
      }))
      if (Array.isArray(obj.Plans)) for (const child of obj.Plans) {
        append(child, depth + 1)
        if (plan.notice) break
      }
      return
    }
    const info = record(obj.cost_info) ? obj.cost_info : {}
    plan.nodes.push(node(kind.replaceAll('_', ' '), depth, {
      target: label(obj.table_name), access: [label(obj.access_type), label(obj.key)].filter(Boolean).join(' · '),
      rows: number(obj.rows_examined_per_scan ?? obj.rows_produced_per_join ?? obj.rows),
      cost: number(info.query_cost ?? info.prefix_cost ?? info.sort_cost),
      details: [...props(obj), ...props(info)],
    }))
    for (const key of ['nested_loop', 'table', 'ordering_operation', 'grouping_operation',
      'duplicates_removal', 'windowing', 'buffer_result', 'union_result', 'query_specifications',
      'attached_subqueries', 'select_list_subqueries', 'materialized_from_subquery', 'query_block']) {
      const child = obj[key]
      if (Array.isArray(child)) {
        for (const entry of child) {
          if (plan.notice) break
          if (!record(entry)) continue
          const type = Object.keys(entry).find(k => record(entry[k]))
          if (type) append(entry[type], depth + 1, type)
          else append(entry, depth + 1, key)
        }
      } else if (record(child)) append(child, depth + 1, key)
    }
  }
  plan.format = pg ? 'PostgreSQL JSON' : 'MySQL JSON'
  append(pg || mysql, 0, 'query_block')
}

function parseText(text: string, plan: Plan) {
  const indents: number[] = []
  for (const line of text.split(/\r?\n/, maxNodes * 10)) {
    const trimmed = line.trim()
    if (!trimmed) continue
    const marker = trimmed.indexOf('(cost=')
    const pg = marker > 0 && trimmed.slice(marker, marker + 180).match(/^\(cost=[\d.]+\.\.([\d.]+)\s+rows=(\d+)/)
    const cr = line.indexOf('• ')
    if (pg || cr >= 0 && (!plan.format || plan.format === 'CockroachDB')) {
      if (plan.nodes.length >= maxNodes) { plan.notice = '仅展示前 300 个节点。'; return }
      const indent = pg ? line.length - line.trimStart().length : cr
      while (indents.length && indents.at(-1)! >= indent) indents.pop()
      const depth = indents.length
      if (depth >= maxDepth) { plan.notice = '已达计划深度上限。'; return }
      indents.push(indent)
      const head = pg ? trimmed.slice(0, marker).replace(/^->\s*/, '').trim() : line.slice(cr + 2).trim()
      const [name, relation] = head.split(' on ', 2)
      const [kind, index] = name.split(' using ', 2)
      plan.format = pg ? '文本 EXPLAIN' : 'CockroachDB'
      plan.nodes.push(node(kind, depth, {
        target: label(relation), access: label(index), rows: pg ? number(pg[2]) : undefined,
        cost: pg ? number(pg[1]) : undefined, details: [['原文', label(trimmed, 450)]],
      }))
    } else {
      const current = plan.nodes.at(-1)
      if (!current || current.details.length >= 20) continue
      const extra = trimmed.replace(/^[│├└─\s]+/, '')
      if (!extra) continue
      const pos = extra.indexOf(':')
      const key = pos > 0 ? extra.slice(0, pos) : '说明'
      const detail = pos > 0 ? extra.slice(pos + 1).trim() : extra
      if (key === 'table') current.target = label(detail)
      if (key === 'estimated row count') current.rows = number(detail.split(' ')[0])
      current.details.push([label(key, 80), label(detail, 400)])
    }
  }
}

export function parsePlan(data: Source, partial = false): Plan {
  const result: Plan = { format: '', nodes: [], notice: '' }
  const names = data.columns.map(c => c.name.toLowerCase())
  const rows: Cell[][] = []
  let remaining = maxChars
  for (const row of data.rows) {
    if (rows.length >= maxNodes || (remaining -= row.reduce((n, cell) => n + (cell?.length || 0), 0)) < 0) {
      result.notice = '计划较大，仅解析前 300 行且不超过 512 Ki 字符。'
      break
    }
    rows.push(row)
  }
  if (names.includes('select_type') && names.includes('table')) {
    result.format = 'MySQL 表格'
    for (const row of rows) {
      const get = (key: string) => row[names.indexOf(key)]
      const access = [get('type'), get('key')].filter(Boolean).join(' · ')
      result.nodes.push(node(label(get('select_type') || 'SELECT'), 0, {
        target: label(get('table')), rows: number(get('rows')), access: label(access),
        details: props(Object.fromEntries(names.map((name, i) => [name, row[i]]))),
      }))
    }
  } else if (names.includes('detail') && names.includes('parent') && names.includes('id')) {
    result.format = 'SQLite'
    const depths = new Map<string, number>()
    for (const row of rows) {
      const get = (name: string) => label(row[names.indexOf(name)])
      const depth = Math.min(maxDepth, (depths.get(get('parent')) ?? -1) + 1)
      depths.set(get('id'), depth)
      const detail = get('detail')
      const scan = detail.match(/^(SCAN|SEARCH)\s+(?:TABLE )?(\S+)(?: USING (.*))?/)
      result.nodes.push(node(scan?.[1] || detail, depth, {
        target: scan?.[2] || '', access: scan?.[3] || '', details: [['原文', detail]],
      }))
    }
  } else if (names.length === 1) {
    const text = rows.map(row => row[0] || '').join('\n')
    if (/^\s*[\[{]/.test(text)) {
      try { fromJSON(JSON.parse(text), result) }
      catch { result.notice = 'JSON 计划不完整或无法解析，请查看原始结果。' }
    } else parseText(text, result)
  }
  if (!result.notice && (data.truncated || partial)) result.notice = '计划未完整加载，请到原始结果翻页。'
  if (!result.nodes.length && !result.notice) result.notice = '当前格式未识别，可查看数据库返回的原始结果。'
  return result
}

export type PlanSummary = Omit<PlanNode, 'details'>
export function compareNodes(current: PlanSummary[], previous: PlanSummary[]) {
  const unused = new Set(previous)
  const aligned = current.map(item => {
    const same = [...unused].filter(n => n.target === item.target && n.title === item.title)
    const match = same.find(n => n.access === item.access) || same[0]
    if (match) unused.delete(match)
    return match
  })
  return { aligned, removed: [...unused] }
}
