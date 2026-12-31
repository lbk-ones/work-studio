import type { Request } from './api'

export const lineageLimits = {
  views: 6, requests: 18, scripts: 12, scriptRequests: 6, characters: 64 * 1024, totalCharacters: 256 * 1024,
  statements: 96, tokens: 8192, projections: 512, edges: 120, issues: 40, keyPairs: 2048,
} as const

export function lineageType(value: string) {
  const type = value.toUpperCase()
  return /^(TABLE|BASE TABLE|FOREIGN TABLE|VIEW|MATERIALIZED VIEW)$/.test(type) ? type : undefined
}

const identifier = (value: string) => typeof value === 'string' && value.length <= 512 && !value.includes('\0')

// Reconstruct the transport request at the workspace boundary. Do not forward
// SQL, filters, editor state, job identifiers or any extra fields from callers.
export function lineageRequest(input: Request): Request {
  const { action, catalog = '', schema = '', objectType = '', table = '' } = input
  const allowed = ['action', 'catalog', 'schema', 'objectType', 'table']
  const valid = Object.keys(input).every(key => allowed.includes(key)) &&
    [catalog, schema, table, objectType].every(identifier)
  if (valid && action === 'tables' && (schema || catalog)) {
    if (objectType === 'VIEW' && !table)
      return { action, catalog, schema, objectType, limit: lineageLimits.views, timeout: 5 }
    if (table && !objectType)
      return { action, catalog, schema, table, limit: 2, timeout: 5 }
  }
  if (valid && action === 'viewSources' && catalog && !schema && objectType === 'VIEW' && table)
    return { action, catalog, table, objectType, timeout: 5 }
  if (valid && table && objectType && lineageType(objectType) === objectType &&
      (action === 'describe' || (action === 'ddl' && objectType.endsWith('VIEW'))))
    return { action, catalog, schema, table, objectType, timeout: 5 }
  throw new Error('字段血缘仅允许读取表和视图的元数据')
}
