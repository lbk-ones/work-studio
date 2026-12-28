import type { Request, Response } from './api'
import { nativeEngine } from './engineTemplate.ts'
import type { Namespace, Scope } from './metadata'

export type EditorScope = {
  field: keyof Scope
  label: '数据库' | 'Schema'
  parent?: keyof Scope
}

// Browsable levels do not always support switching on a live SQL connection.
// SQL Server's default schema belongs to a principal. SQLite's main is fixed.
export function editorScope(engine: string, levels: Namespace[]): EditorScope | undefined {
  if (nativeEngine(engine) || engine === 'sqlite') return
  const selectable = levels.filter(level => level.selectable && level.field)
  const child = engine === 'sqlserver' ? selectable.find(level => level.kind === 'DATABASE') : selectable.at(-1)
  if (!child?.field || (child.kind !== 'DATABASE' && child.kind !== 'SCHEMA')) return
  const parent = selectable.find(level => level.kind === 'CATALOG')?.field
  return { field: child.field, label: child.kind === 'DATABASE' ? '数据库' : 'Schema', parent }
}

export function scopeRequest(spec: EditorScope, target: Scope): Request {
  const { field, parent } = spec
  return { action: 'setScope', [field]: target[field], ...(parent && { [parent]: target[parent] }) }
}

const systemName = /^(?:mysql|sys|performance_schema|information_schema|__internal_schema|pg_.*|system|msdb|master|tempdb|model)$/i

// Only fill a missing default. Prefer a previous explicit choice to a database
// inferred from the browser. Never guess a different parent catalog.
export async function defaultEditorScope(spec: EditorScope, current: Scope, database: string,
  saved: Scope | undefined, browsed: Scope[], request: (req: Request) => Promise<Response>) {
  const { field, parent } = spec
  if (current[field]) return
  if (field === 'catalog' && database) return { ...current, catalog: database }
  if (saved?.[field] && (!parent || saved[parent])) return saved
  const branch = browsed.find(item => item[field] && (!parent || !current[parent] || current[parent] === item[parent]))
  if (branch) return branch
  // A Doris server may expose databases without reporting CURRENT_CATALOG().
  // For a Trino schema the parent, in contrast, must be specified explicitly.
  if (parent === 'catalog' && !current.catalog) return
  const { objects } = await request({ action: field === 'catalog' ? 'catalogs' : 'schemas',
    ...(field === 'schema' ? { catalog: current.catalog } : parent ? { schema: current.schema } : {}), limit: 150 })
  const names = objects.map(item => item.name).filter(name => name && !systemName.test(name))
  const name = names.find(value => /^(?:public|default|main)$/i.test(value)) ?? names[0]
  if (name) return { ...current, [field]: name }
}
