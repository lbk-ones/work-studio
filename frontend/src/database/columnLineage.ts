import type { DBObject, Request, Response } from './api'
import { dialect, hasCatalogParent, qualified } from './dialect.ts'
import { lineageLimits as limits, lineageType } from './lineageRequest.ts'
import { parseLineageSQL, type LineagePosition, type LineageStatement } from './lineageSQL.ts'
import { relationId, type RelationRead } from './relations.ts'
import type { Tab } from './workspace'

type Scope = Pick<DBObject, 'catalog' | 'schema'>
type Direction = 'upstream' | 'downstream'
type Evidence = { label: string, at?: LineagePosition }
export interface LineageEdge extends Evidence {
  kind: 'foreignKey' | 'definition' | 'script'
  direction: Direction
  table?: DBObject
  column: string
  proof: string
}
export interface LineageIssue extends Evidence {
  problem: string
  direction?: Direction
}
export interface LineageOptions {
  engine: string
  root: DBObject
  column?: string
  description?: Response
  reverse: boolean
  viewSources?: boolean
  load: (table: DBObject, incoming: boolean, signal: AbortSignal) => Promise<RelationRead>
  read: (request: Request, signal: AbortSignal) => Promise<Response>
  scripts: readonly Tab[]
  activeScriptId?: number
  contextFor?: (tab: Tab) => Scope
  localOnly?: boolean
  includeKeys?: boolean
  includeViews?: boolean
  includeScripts?: boolean
}
export interface LineageReport {
  columns: string[]
  column: string
  edges: LineageEdge[]
  issues: LineageIssue[]
  notes: string[]
  requests: number
  viewsRead: number
  scriptsRead: number
}

function scopeMatches(a: Scope, b: Scope) {
  return (a.catalog || '') === (b.catalog || '') && (a.schema || '') === (b.schema || '')
}

function fields(object: DBObject) {
  return { catalog: object.catalog, schema: object.schema, table: object.name, objectType: lineageType(object.type) }
}

// Unqualified names in a native definition depend on the server search path.
// A unique object-level dependency can supply the scope. Never search for the
// first namesake in the current schema and treat it as a verified dependency.
export function lineageScope(engine: string, owners: Scope | undefined, path: string[]): Scope | undefined {
  if (!path.length || !owners) return
  const { catalog = '', schema = '' } = owners
  const parent = hasCatalogParent(engine)
  const { namespace } = dialect(engine)
  if (path.length === 1) {
    if (parent || namespace === 'both') return catalog && schema ? { catalog, schema } : undefined
    if (namespace === 'catalog' ? catalog : schema) return { catalog, schema }
  }
  if (path.length === 2) {
    if (parent && !schema || namespace === 'both' && !catalog) return
    return namespace === 'catalog' ? { catalog: path[0], schema } : { catalog, schema: path[0] }
  }
  if (path.length === 3) {
    if (parent) return { schema: path[0], catalog: path[1] }
    if (namespace === 'both') return { catalog: path[0], schema: path[1] }
  }
}

function matches(engine: string, scope: Scope | undefined, path: string[], object: DBObject) {
  const expected = lineageScope(engine, scope, path)
  return !!expected && scopeMatches(expected, object) && path.at(-1) === object.name
}

export function viewSource(engine: string, view: DBObject, path: string[], dependencies: readonly DBObject[]) {
  const eligible = dependencies.filter(other => lineageType(other.type) && other.name === path.at(-1) &&
    (path.length === 1 || matches(engine, view, path, other)))
  if (eligible.length === 1 && lineageScope(engine, eligible[0], [eligible[0].name])) return eligible[0]
}

function shape(description: Response) {
  const columns = description.columns.map(c => c.name)
  return {
    columns, names: new Set(columns),
    dependencies: description.dependencies?.slice(0, 256) || [],
    incomplete: !!(description.truncated || description.message || (description.dependencies?.length ?? 0) > 256),
  }
}

export async function traceColumn(options: LineageOptions, signal: AbortSignal, progress?: (label: string) => void): Promise<LineageReport> {
  const { engine, root, localOnly } = options
  const id = relationId(root), isView = root.type.toUpperCase().endsWith('VIEW')
  const report: LineageReport = { column: options.column || '', columns: [], edges: [], issues: [],
    notes: [], requests: 0, viewsRead: 0, scriptsRead: 0 }
  let requestLimit = Number(limits.requests)
  const name = (table: DBObject) => qualified(engine, table)
  function note(message: string) {
    if (!report.notes.includes(message)) report.notes.push(message)
  }
  function issue(label: string, problem: string, at?: LineagePosition, direction?: Direction) {
    if (report.issues.length < limits.issues) report.issues.push({ label, problem, at, direction })
    else note('未解析记录已达显示上限')
  }
  function edge(item: LineageEdge) {
    if (report.edges.length < limits.edges) report.edges.push(item)
    else note('血缘证据已达显示上限')
  }
  function active() {
    if (signal.aborted) throw new Error('已停止读取')
  }
  function canRead() {
    if (localOnly) return false
    if (report.requests < requestLimit) return true
    note(requestLimit < limits.requests ? '脚本对象核对已达 ' + limits.scriptRequests + ' 次上限' :
      '元数据读取已达 ' + limits.requests + ' 次上限，可关闭部分来源后重试')
    return false
  }
  async function fetch<T>(label: string, send: () => Promise<T>) {
    active()
    if (!canRead()) return
    report.requests++
    progress?.(label)
    try {
      const result = await send()
      active()
      return result
    } catch (error) {
      active()
      if (error instanceof Error && /已停止|已失效|已变更|已关闭|已取消/.test(error.message)) throw new Error('读取已停止或会话状态已变化')
      issue(label, '元数据读取失败，请检查权限、连接或驱动支持')
    }
  }
  const read = (label: string, request: Request) => fetch(label, () => options.read(request, signal))
  const descriptions = new Map<string, ReturnType<typeof shape> | undefined>()
  const lookups = new Map<string, DBObject | undefined>([[id, root]])
  async function describe(object: DBObject) {
    const key = relationId(object)
    if (!descriptions.has(key)) {
      if (!canRead()) return
      const result = await read('字段 · ' + name(object), { action: 'describe', ...fields(object) })
      descriptions.set(key, result ? shape(result) : undefined)
    }
    return descriptions.get(key)
  }
  async function lookup(scope: Scope | undefined, path: string[]) {
    const targetScope = lineageScope(engine, scope, path)
    const table = path.at(-1)
    if (!targetScope || !table) return
    const key = relationId({ ...targetScope, name: table, type: 'TABLE', comment: '' })
    if (lookups.has(key)) return lookups.get(key)
    if (!canRead()) return
    const result = await read('核对对象路径', { action: 'tables', ...targetScope, table })
    const found = result?.objects.filter(t => t.name === table && scopeMatches(t, targetScope) && lineageType(t.type))
    const confirmed = !result?.more && !result?.truncated && found?.length === 1 ? found[0] : undefined
    lookups.set(key, confirmed)
    return confirmed
  }

  active()
  if (localOnly) note('当前事务共用连接，只分析已有字段、外键和脚本文本')
  const source = options.description ?? await read('字段 · ' + name(root), { action: 'describe', ...fields(root) })
  if (!source?.columns.length) {
    note('尚未取得字段列表，请检查权限或待事务结束后重试')
    return report
  }
  const origin = shape(source)
  descriptions.set(id, origin)
  report.columns = origin.columns
  const selected = report.column ||= origin.columns[0]
  if (!origin.names.has(selected) || origin.names.size !== origin.columns.length) {
    note('字段不存在或名称重复，请刷新对象结构后重新选择')
    return report
  }

  function foreignKeys(data: RelationRead, incoming: boolean) {
    const direction = incoming ? 'downstream' : 'upstream'
    if (data.truncated || data.message) note('外键信息可能不完整，请核对原生 DDL')
    let pairs = 0
    for (const key of data.foreignKeys) {
      pairs += Math.max(1, key.columns.length, key.referencedColumns.length)
      if (pairs > limits.keyPairs) { note('外键列数已达检查上限'); break }
      const local = incoming ? key.referencedColumns : key.columns
      const other = incoming ? key.columns : key.referencedColumns
      const label = key.name || '未命名外键'
      if (!local.length || local.length !== other.length) {
        issue(label, '复合外键的列对应关系不完整', undefined, direction)
        continue
      }
      for (let i = 0; i < local.length; i++) {
        if (local[i] !== selected) continue
        const target = { catalog: key.catalog || '', schema: key.schema || '', name: key.table, type: 'TABLE', comment: '' }
        if (!target.name || !other[i] || !lineageScope(engine, target, [target.name])) {
          issue(label, '引用对象的命名空间或字段缺失', undefined, direction)
          continue
        }
        edge({ direction, kind: 'foreignKey', label, column: other[i], table: target,
          proof: (incoming ? '子表引用当前列' : '当前列引用父表') + ' · 第 ' + (i + 1) + '/' + local.length + ' 对' })
        lookups.set(relationId(target), target)
      }
    }
  }
  if (!isView && options.includeKeys !== false) {
    foreignKeys(source, false)
    if (options.reverse && !localOnly) {
      const reverse = await fetch('读取反向引用', () => options.load(root, true, signal))
      if (reverse) foreignKeys(reverse, true)
    } else note('未读取反向外键，无法据此排除下游引用')
  } else if (!isView) note('未检查外键')

  let remaining = Number(limits.totalCharacters), projections = 0
  async function parse(text: string, label: string) {
    if (text.length > remaining || text.length > limits.characters) {
      issue(label, '超过文本分析上限，已整份跳过')
      return
    }
    remaining -= text.length
    // Give the WebView an opportunity to paint and to cancel between files.
    await new Promise<void>(resolve => setTimeout(resolve, 0))
    active()
    const parsed = parseLineageSQL(engine, text)
    if (parsed.problem) { issue(label, parsed.problem); return }
    return parsed.statements
  }
  function available() {
    if (projections < limits.projections && report.edges.length < limits.edges) return true
    note('已达到字段分析上限，可关闭部分来源后重试')
    return false
  }
  async function definition(view: DBObject) {
    const upstream = relationId(view) === id
    const direction = upstream ? 'upstream' : 'downstream'
    const label = '视图 · ' + name(view)
    const target = await describe(view)
    if (!target) return
    if (target.incomplete) note('视图元数据可能不完整，未绑定省略路径的来源')
    let dependencies = target.dependencies
    const mentionsRoot = dependencies.some(t => relationId(t) === id)
    if (!upstream && dependencies.length && !mentionsRoot && !target.incomplete) return
    const ddl = await read(label, { action: 'ddl', ...fields(view) })
    if (!ddl) return
    if (!ddl.nativeDdl || ddl.truncated || !ddl.ddl) {
      issue(label, '没有完整的原生视图定义', undefined, direction)
      return
    }
    const statements = await parse(ddl.ddl, label)
    if (!statements) return
    report.viewsRead++
    const statement = statements[0]
    if (!statement || (statement.kind !== 'view' && statement.kind !== 'select') ||
        statements.slice(1).some(t => t.kind === 'view' || !t.problem)) {
      issue(label, '无法唯一定位视图查询体', statement?.at, direction)
      return
    }
    if (statement.target && (statement.target.at(-1) !== view.name ||
        (statement.target.length > 1 && !matches(engine, view, statement.target, view)))) {
      issue(label, '定义中的目标对象与所选视图不匹配', statement.at, direction)
      return
    }
    if (statement.problem) {
      issue(label, statement.problem, statement.at, direction)
      return
    }
    if (statement.projections.length !== target.columns.length || target.names.size !== target.columns.length) {
      issue(label, '定义的输出列和元数据数量不符，或存在重名列', statement.at, direction)
      return
    }
    if (!upstream && !statement.tables.some(path => path.at(-1) === root.name) && !mentionsRoot) return
    if (options.viewSources && engine === 'mysql' && !target.incomplete && !dependencies.length &&
        view.type.toUpperCase() === 'VIEW' && statement.projections.some((p,i) => p.source?.length === 1 &&
          (upstream ? target.columns[i] === selected : p.source[0] === root.name && p.column === selected))) {
      const usage = await read('视图依赖 · ' + name(view), { action: 'viewSources', ...fields(view) })
      if (usage && !usage.truncated && !usage.more && !usage.message && (usage.dependencies?.length || 0) <= 256)
        dependencies = usage.dependencies ?? []
      else note('未能完整读取视图依赖，省略路径的字段未绑定')
    }
    for (const [index, item] of statement.projections.entries()) {
      if (upstream && target.columns[index] !== selected) continue
      if (!upstream && item.source && (item.source.at(-1) !== root.name || item.column !== selected)) continue
      if (!available()) break
      projections++
      if (item.problem || !item.source || !item.column || item.output !== target.columns[index]) {
        issue(label, item.problem || '定义的输出字段与元数据不匹配', item.at, upstream || item.source ? direction : undefined)
        continue
      }
      const path = item.source
      let source: DBObject | undefined
      // A permissions-filtered catalog can omit one of two namesakes. Never
      // use the remaining explicitly qualified reference for a bare path.
      const namesake = path.length === 1 && statement.tables.some(t => t.length > 1 && t.at(-1) === path[0])
      if (dependencies.length && !target.incomplete && !namesake) source = viewSource(engine, view, path, dependencies)
      else if (path.length > 1) source = await lookup(view, path)
      if (!source) {
        issue(label, '无法按命名空间唯一确认视图来源', item.at, direction)
        continue
      }
      if (!upstream && relationId(source) !== id) continue
      const fields = await describe(source)
      if (!fields?.names.has(item.column) || fields.columns.length !== fields.names.size) {
        issue(label, '无法通过元数据核实来源字段', item.at, direction)
        continue
      }
      edge({ kind: 'definition', direction, label, at: item.at,
        table: upstream ? source : view, column: upstream ? item.column : item.output,
        proof: dependencies.length && !target.incomplete ? '直接选列，已核对目录依赖和字段' : '直接选列，已核对限定路径和字段' })
    }
  }

  async function script(statement: LineageStatement, label: string, scope?: Scope) {
    const { target, tables, at, contextChanged } = statement
    const possibleTarget = target?.at(-1) === root.name
    if (!possibleTarget && !tables.some(path => path.at(-1) === root.name)) return
    if (statement.problem) { issue(label, statement.problem, at); return }
    const unknown = (path: string[]) => !lineageScope(engine, scope, path) || (contextChanged && path.length === 1)
    const confirm = async (path: string[], field: string) => {
      if (unknown(path)) return
      const table = await lookup(scope, path)
      const found = table && await describe(table)
      if (found?.names.has(field) && found.columns.length === found.names.size) return table
    }
    const upstream = target && possibleTarget && !unknown(target) && matches(engine, scope, target, root)
    const unresolvedTarget = target && possibleTarget && unknown(target)
    for (const item of statement.projections) {
      if (!available()) break
      projections++
      const { source, column, output, at } = item
      if (item.problem || !source || !column || !output) {
        if (!upstream || !output || output === selected) issue(label, item.problem || '输出字段不明确', at)
        continue
      }
      if (output === selected && unresolvedTarget) issue(label, '无法确认脚本中的目标命名空间', at, 'upstream')
      const unresolvedSource = unknown(source)
      if (column === selected && source.at(-1) === root.name && unresolvedSource)
        issue(label, '无法确认脚本中的来源命名空间', at, 'downstream')
      const downstream = column === selected && !unresolvedSource && matches(engine, scope, source, root)
      const proof = source.length === 1 || target?.length === 1 ? '按编辑器上下文推断，未验证搜索路径' : '按显式路径推断'
      if (upstream && output === selected) {
        const other = await confirm(source, column)
        if (other)
          edge({ kind: 'script', direction: 'upstream', table: other, column, at, label, proof })
        else issue(label, '脚本来源对象或字段未获元数据确认', at, 'upstream')
      }
      if (!downstream) continue
      if (!target) {
        edge({ kind: 'script', direction: 'downstream', column: output, at, label, proof: '仅查询结果 · ' + proof })
        continue
      }
      const other = await confirm(target, output)
      if (other)
        edge({ kind: 'script', direction: 'downstream', table: other, column: output, at, label, proof })
      else issue(label, '脚本目标对象或字段未获元数据确认', at, 'downstream')
    }
  }

  if (!localOnly && options.includeViews !== false && isView) await definition(root)
  if (options.includeScripts !== false) {
    const tabs = options.scripts
    const activeTab = tabs.find(tab => tab.id === options.activeScriptId)
    const priority = activeTab ? [activeTab, ...tabs.slice(0, limits.scripts).filter(tab => tab !== activeTab)] : tabs
    if (tabs.length > limits.scripts) note('打开的脚本过多，优先分析当前脚本')
    progress?.('分析已打开的脚本')
    requestLimit = Math.min(report.requests + limits.scriptRequests, limits.requests)
    for (const tab of priority.slice(0, limits.scripts)) {
      active()
      if (!tab.sql || tab.kind !== 'query') continue
      const label = '脚本 · ' + tab.title.slice(0, 120) + (tab.id === options.activeScriptId ? '（当前）' : '')
      const parsed = await parse(tab.sql, label)
      if (!parsed) continue
      report.scriptsRead++
      for (const statement of parsed) {
        if (!available()) break
        await script(statement, label, options.contextFor?.(tab) ?? tab.context)
      }
    }
    requestLimit = limits.requests
  } else note('未分析已打开的脚本')
  if (!localOnly && options.includeViews !== false && available()) {
    const directory = lineageScope(engine, root, [root.name])
    if (directory) {
      const views = await read('读取同目录视图', { action: 'tables', objectType: 'VIEW', ...directory })
      if (views?.more || views?.truncated || (views?.objects.length || 0) > limits.views)
        note('同目录普通视图仅检查前 ' + limits.views + ' 项，可从其他视图查看上游')
      const visited = new Set([id])
      for (const view of views?.objects.slice(0, limits.views) ?? []) {
        if (visited.has(relationId(view))) continue
        if (lineageType(view.type) !== 'VIEW' || !scopeMatches(root, view)) {
          note('跳过目录返回的其他命名空间或非视图对象')
          continue
        }
        if (!available()) break
        visited.add(relationId(view))
        await definition(view)
      }
    } else note('对象目录不明确，未检查下游视图')
  } else if (localOnly || options.includeViews === false) note('未检查视图定义')
  active()
  return report
}
