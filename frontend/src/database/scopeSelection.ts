import type { Profile } from './api'
import type { Namespace, Scope } from './metadata'

const key = (id: string) => 'work-studio.sql.scopes.' + id
const editorKey = (id: string) => 'work-studio.sql.editorScope.' + id

export function clearScopeSelection(id: string) {
  if (!id) return
  try {
    localStorage.removeItem(key(id))
    localStorage.removeItem(editorKey(id))
  } catch { /* Storage is optional. */ }
}

// Only a catalog above a database gets a picker per catalog. A fixed JDBC
// catalog above schemas (H2, generic JDBC) still uses the connection picker.
export function browserLevels(levels: Namespace[]) {
  const database = levels.findIndex(level => level.kind === 'DATABASE' && level.field && level.selectable)
  const parent = levels.find((level, index) => level.kind === 'CATALOG' && index < database)
  const primaryIndex = parent ? database : levels.findIndex(level => level.selectable && level.field)
  return { parent, primaryIndex, catalogField: parent?.selectable ? parent.field : undefined }
}

export function scopeSelection(profile: Pick<Profile, 'id' | 'agentId'>, engine: string, levels: Namespace[], base: Scope) {
  const fields = levels.flatMap(level => level.selectable && level.field ? [level.field] : [])
  const { catalogField } = browserLevels(levels)
  const context = [profile.agentId, engine, ...levels.map(({ kind, field, name, selectable }) =>
    [kind, field, selectable ? true : (field ? base[field] : name)])]

  // A browsing filter and an execution default have different lifetimes.
  // Never restore a path on another server, database or driver.
  function editorDefault(): Scope | undefined {
    if (!profile.id) return
    try {
      const value = JSON.parse(localStorage.getItem(editorKey(profile.id)) || 'null')
      if (JSON.stringify(value?.context) === JSON.stringify(context) &&
        typeof value.catalog === 'string' && typeof value.schema === 'string')
        return { catalog: value.catalog, schema: value.schema }
    } catch { /* Storage is optional. */ }
  }

  function rememberEditor({ catalog, schema }: Scope) {
    if (!profile.id) return
    try { localStorage.setItem(editorKey(profile.id), JSON.stringify({ context, catalog, schema })) }
    catch { /* Storage is optional. */ }
  }

  function read(): Scope[] {
    if (!profile.id || !fields.length) return []
    try {
      const saved = JSON.parse(localStorage.getItem(key(profile.id)) || 'null')
      if (!Array.isArray(saved?.paths) || JSON.stringify(saved.context) !== JSON.stringify(context)) return []
      const seen = new Set<string>()
      const result: Scope[] = []
      for (const path of saved.paths) {
        if (!Array.isArray(path) || path.length !== fields.length || !path[0] ||
          !path.every(name => typeof name === 'string') || (catalogField && !path[1])) continue
        // A catalog owns multiple databases. SQL Server instead has one
        // selected schema per database.
        const id = catalogField ? JSON.stringify(path) : path[0]
        if (seen.has(id)) continue
        const scope = { ...base }
        fields.forEach((field, i) => { scope[field] = path[i] })
        seen.add(id)
        result.push(scope)
      }
      return result
    } catch { return [] }
  }

  function restore() {
    const saved = read()
    if (!saved.length) return [base]
    if (catalogField && !saved.some(item => item[catalogField] === base[catalogField])) saved.unshift(base)
    return saved
  }

  function save(scopes: Scope[], parent?: Scope) {
    if (!profile.id || !fields.length) return
    // Neither automatic defaults nor temporary result-location branches in
    // another catalog should turn into saved choices.
    if (catalogField && parent) {
      const other = read().filter(item => item[catalogField] !== parent[catalogField])
      scopes = [...other, ...scopes]
    }
    if (!scopes.length) {
      try { localStorage.removeItem(key(profile.id)) } catch { /* Storage is optional. */ }
      return
    }
    const paths = scopes.map(scope => fields.map(field => scope[field]))
    try { localStorage.setItem(key(profile.id), JSON.stringify({ context, paths })) }
    catch { /* The current tree remains usable when storage is unavailable. */ }
  }

  return { restore, save, editorDefault, rememberEditor }
}
