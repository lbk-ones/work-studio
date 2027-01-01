import { computed, ref, shallowRef, watch } from 'vue'
import type { DBObject } from './api'
import { objectKey } from './dialect'
import type { Scope } from './metadata'

export type AssistantTableSource = Scope & {
  tables: DBObject[]; blocked: boolean; revision?: number
  lookup?: (path: string[], exact: boolean, scope: Scope) => Promise<DBObject[]>
}

// Reuse the object browser's bounded, cached table search only on an
// explicit @ reference or inside the table picker. Never describe matches.
export function useAssistantTables(source: AssistantTableSource, search: () => string | undefined) {
  const extra = shallowRef<DBObject[]>([])
  const searching = ref(false)
  const tables = computed(() => {
    if (!extra.value.length) return source.tables
    const seen = new Set(extra.value.map(objectKey))
    return [...extra.value, ...source.tables.filter(table => !seen.has(objectKey(table)))]
  })
  watch([search, () => source.lookup, () => source.revision], ([text, lookup], _, invalidate) => {
    extra.value = []
    searching.value = false
    if (text === undefined || !lookup || !/^[\p{L}\p{M}\p{N}_$]{0,128}$/u.test(text)) return
    let stale = false
    // Opening the chooser may coincide with another metadata read. Waiting
    // here avoids reissuing a search when our own read toggles 'blocked'.
    let timer: ReturnType<typeof setTimeout>
    const request = () => {
      timer = setTimeout(async () => {
        if (stale || source.blocked) return
        searching.value = true
        try {
          const result = await lookup([text], false, { catalog: source.catalog, schema: source.schema })
          if (!stale) extra.value = result.slice(0, 80)
        } catch { /* Previously loaded objects remain usable offline. */ }
        finally { if (!stale) searching.value = false }
      }, 220)
    }
    const wait = source.blocked ? watch(() => source.blocked, request, { once: true }) : undefined
    if (!wait) request()
    invalidate(() => { stale = true; clearTimeout(timer); wait?.() })
  })
  return { tables, searching }
}
