import type { Cell, Response } from './api'
import type { CompareTarget } from './compareTarget'
import { profileEngine } from './engineTemplate.ts'

export type SchemaEngine = 'mysql' | 'postgresql'
export type SchemaSide = {
  sessionId: string; engine: SchemaEngine; catalog: string; schema: string; scope: string; table: string
}
export type SchemaColumn = {
  name: string; position: number; type: string; nullable: boolean; default: Cell; extra: string
  generation: string; collation: string; comment: string; charset: string; typeOwner: string
}
export type SchemaIndex = {
  name: string; kind: 'primary' | 'unique' | 'uniqueIndex' | 'index' | 'exclude'
  method: string; predicate: string; comment: string
  parts: {
    position: number; column: string; expression: string; order: string; prefix: string; options: string
  }[]
}
export type SchemaForeignKey = {
  name: string; scope: string; table: string; update: string; delete: string; match: string; options: string
  parts: { position: number; column: string; referenced: string }[]
}
export type SchemaCheck = { name: string; expression: string; enforced: boolean }
export type SchemaTable = {
  name: string; engine: string; collation: string; comment: string; options: string
  columns: Map<string, SchemaColumn>; indexes: Map<string, SchemaIndex>
  foreignKeys: Map<string, SchemaForeignKey>; checks: Map<string, SchemaCheck>
}
export type SchemaSnapshot = {
  side: SchemaSide; tables: Map<string, SchemaTable>; reserved: Map<string, string>
}
export const sectionNames = {
  tables: '表清单', columns: '字段', indexes: '索引和主键', foreignKeys: '外键', checks: '检查约束',
}
export type SchemaSection = keyof typeof sectionNames
export type SchemaProgress = { section: SchemaSection; finished: number; total: number; count: number }
type CatalogPage = Pick<Response,'rows'|'truncated'|'cursor'|'more'|'error'>
export type CatalogReader = {
  first: (side: SchemaSide, section: SchemaSection, tables: string[]) => Promise<CatalogPage>
  fetch: (side: SchemaSide, cursor: string) => Promise<CatalogPage>
  release: (side: SchemaSide, cursor: string) => Promise<unknown>
}
const detailSections = ['columns','indexes','foreignKeys','checks'] as const
const rowWidth = { tables: 6, columns: 12, indexes: 12, foreignKeys: 11, checks: 4 }
const batchSize = 64
const tooLarge = '元数据超过比较上限，请缩小范围或指定单表'
const incomplete = '元数据不完整或在读取时发生变化，请检查权限并重新比较'

export function comparisonSides(source: CompareTarget, target: CompareTarget) {
  function side({ profile, connection, catalog, schema, table }: CompareTarget): SchemaSide {
    const engine = profileEngine(profile)
    if (engine !== 'mysql' && engine !== 'postgresql') throw new Error('结构比较支持 MySQL 和 PostgreSQL')
    if (!connection.sessionId || !connection.readOnly || connection.inTransaction)
      throw new Error('需要独立只读检查连接')
    catalog ||= connection.catalog
    schema ||= connection.schema
    if (engine === 'postgresql' && catalog && connection.catalog && catalog !== connection.catalog)
      throw new Error('PostgreSQL 需要连接到选中的数据库')
    const scope = engine === 'mysql' ? catalog : schema
    if (!scope) throw new Error(engine === 'mysql' ? '请选择数据库' : '请选择模式')
    return { sessionId: connection.sessionId, engine, catalog, schema, scope, table }
  }
  const left = side(source), right = side(target)
  if (left.engine !== right.engine) throw new Error('两端必须为相同的数据库引擎')
  if (!!left.table !== !!right.table) throw new Error('请在两端都选表，或同时留空比较整个数据库或模式')
  if (left.sessionId === right.sessionId) throw new Error('两端必须使用独立的只读检查连接')
  return [left, right] as const
}

function required(value: Cell) {
  if (!value) throw new Error(incomplete)
  return value
}
function positive(value: Cell) {
  const n = Number(value)
  if (!Number.isSafeInteger(n) || n < 1) throw new Error(incomplete)
  return n
}
function yes(value: Cell) {
  if (value !== 'YES' && value !== 'NO') throw new Error(incomplete)
  return value === 'YES'
}
function addDetail(table: SchemaTable, section: Exclude<SchemaSection, 'tables'>, row: Cell[]) {
  const name = required(row[1])
  if (section === 'checks') {
    if (table.checks.has(name)) throw new Error(incomplete)
    table.checks.set(name, { name, expression: required(row[2]), enforced: yes(row[3]) })
    return
  }
  const position = positive(row[2])
  if (section === 'columns') {
    if (table.columns.has(name)) throw new Error(incomplete)
    table.columns.set(name, {
      name, position, type: required(row[3]), nullable: yes(row[4]), default: row[5], extra: row[6] ?? '',
      generation: row[7] ?? '', collation: row[8] ?? '', comment: row[9] ?? '', charset: row[10] ?? '', typeOwner: row[11] ?? '',
    })
  } else if (section === 'indexes') {
    const kind = required(row[3]) as SchemaIndex['kind']
    if (!['primary','unique','uniqueIndex','index','exclude'].includes(kind) || (!row[4] && !row[5])) throw new Error(incomplete)
    const method = required(row[8]).toUpperCase(), predicate = row[9] ?? '', comment = row[11] ?? ''
    let index = table.indexes.get(name)
    if (!index) {
      index = { name, kind, method, predicate, comment, parts: [] }
      table.indexes.set(name,index)
    }
    if (kind !== index.kind || method !== index.method || predicate !== index.predicate || comment !== index.comment)
      throw new Error(incomplete)
    index.parts.push({ position, column: row[4] ?? '', expression: row[5] ?? '', order: row[6] ?? '',
      prefix: row[7] ?? '', options: row[10] ?? '' })
  } else {
    const scope = required(row[4]), refTable = required(row[5])
    const update = required(row[7]), onDelete = required(row[8]), match = required(row[9]), options = row[10] ?? ''
    let fk = table.foreignKeys.get(name)
    if (!fk) {
      fk = { name, scope, table: refTable, update, delete: onDelete, match, options, parts: [] }
      table.foreignKeys.set(name,fk)
    }
    if (scope !== fk.scope || refTable !== fk.table || update !== fk.update || onDelete !== fk.delete ||
      match !== fk.match || options !== fk.options) throw new Error(incomplete)
    fk.parts.push({ position, column: required(row[3]), referenced: required(row[6]) })
  }
}
function ordered<T extends { position: number }>(items: T[]) {
  items.sort((a,b) => a.position-b.position)
  if (!items.length || items.some(({position},i) => position !== i+1)) throw new Error(incomplete)
  return items
}
function finish(table: SchemaTable) {
  table.columns = new Map(ordered(Array.from(table.columns.values())).map(c => [c.name,c]))
  let primary = 0
  for (const index of table.indexes.values()) {
    if (index.kind === 'primary' && ++primary > 1) throw new Error(incomplete)
    for (const part of ordered(index.parts)) if (part.column && !table.columns.has(part.column)) throw new Error(incomplete)
  }
  for (const fk of table.foreignKeys.values()) {
    for (const part of ordered(fk.parts)) if (!table.columns.has(part.column)) throw new Error(incomplete)
  }
}

// At most one cursor is open per dedicated read-only connection. Reject
// missing pages, limits and malformed groups before any diff or DDL exists.
export async function readSchema(side: SchemaSide, reader: CatalogReader, signal: AbortSignal,
  progress: (p: SchemaProgress) => void = () => {}): Promise<SchemaSnapshot> {
  const tables = new Map<string, SchemaTable>(), reserved = new Map<string,string>()
  let count = 0, finished = 0, cost = 0
  async function scan(section: SchemaSection, names: string[], consume: (row: Cell[]) => void) {
    let cursor = '', records = 0
    try {
      for (;;) {
        signal.throwIfAborted()
        const page = cursor ? await reader.fetch(side,cursor) : await reader.first(side,section,names)
        cursor = page.cursor || (page.more ? cursor : '')
        signal.throwIfAborted()
        if (page.error) throw new Error(page.error)
        if (page.truncated) throw new Error('目录值被截断，已停止比较。请缩小范围后重试')
        if (page.more && (!cursor || !page.rows.length)) throw new Error(incomplete)
        count += page.rows.length
        records += page.rows.length
        if (count > 100000 || records > (section === 'tables' ? 4000 : 20000)) throw new Error(tooLarge)
        for (const row of page.rows) {
          if (row.length !== rowWidth[section] || row.some(v => v !== null && typeof v !== 'string')) throw new Error(incomplete)
          // Include per-cell object overhead as well as string storage.
          cost += row.reduce((n, v) => n + 24 + 2*(v?.length ?? 0), 0)
          if (cost > 32*1024*1024) throw new Error(tooLarge)
          consume(row)
        }
        progress({ section, count, finished, total: tables.size })
        if (!page.more) { cursor = ''; break }
      }
    } finally {
      if (cursor) await reader.release(side,cursor).catch(() => {})
    }
  }
  const selection = side.table ? [side.table] : []
  await scan('tables',selection,row => {
    const name = required(row[0]), type = required(row[1])
    if ((side.table && name !== side.table) || tables.has(name) || reserved.has(name)) throw new Error(incomplete)
    if (type !== 'table') { reserved.set(name,type); return }
    tables.set(name, { name, engine: row[2] ?? '', collation: row[3] ?? '', comment: row[4] ?? '', options: row[5] ?? '',
      columns: new Map(), indexes: new Map(), foreignKeys: new Map(), checks: new Map() })
  })
  if (side.table && !tables.has(side.table)) throw new Error('所选表不可见、已删除或不是基础表，请重新选择')
  const allNames = [...tables.keys()]
  for (let i=0; i<allNames.length; i+=batchSize) {
    const names = allNames.slice(i,i+batchSize)
    const batch = new Set(names)
    for (const section of detailSections) {
      await scan(section,names,row => {
        const name = required(row[0])
        if (!batch.has(name)) throw new Error(incomplete)
        addDetail(tables.get(name)!,section,row)
      })
    }
    for (const name of names) finish(tables.get(name)!)
    finished += names.length
    progress({ section: 'checks', count, total: allNames.length, finished })
  }
  // The two server connections are not a distributed snapshot. Catch tables
  // that appeared, disappeared or changed kind while their details loaded.
  const seen = new Set<string>()
  await scan('tables',selection,row => {
    const name = required(row[0]), table = tables.get(name)
    if (seen.has(name) || (table ? row[1] !== 'table' || table.engine !== (row[2] ?? '') ||
      table.collation !== (row[3] ?? '') || table.comment !== (row[4] ?? '') || table.options !== (row[5] ?? '')
      : reserved.get(name) !== row[1])) throw new Error(incomplete)
    seen.add(name)
  })
  signal.throwIfAborted()
  if (seen.size !== tables.size+reserved.size) throw new Error(incomplete)
  return { side, tables, reserved }
}
