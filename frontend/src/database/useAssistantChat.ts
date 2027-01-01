import { computed, onBeforeUnmount, ref, shallowRef } from 'vue'
import type {
  DatabaseAssistantConfig, DatabaseAssistantInput, DatabaseAssistantScope, DatabaseAssistantThread,
  DatabaseAssistantThreadInfo, DatabaseAssistantTurn,
} from '../../bindings/work-studio/internal/studio/models'
import { api } from '../studio'
import { assistantProblem } from './assistant'
import { operationID } from './databaseJobs'

type Scope = Omit<DatabaseAssistantScope, 'revision'>
type Thread = Pick<DatabaseAssistantThread, 'id' | 'title' | 'version'>
const empty = (): Thread => ({ id: '', title: '', version: '' })

// One panel owns one database scope. Its parent keys the component by that
// scope. Ignore all late responses after a close, scope change or cancellation.
export function useAssistantChat(scope: Scope) {
  const config = shallowRef<DatabaseAssistantConfig>()
  const thread = shallowRef<Thread>(empty())
  const saved = shallowRef<DatabaseAssistantTurn[]>([])
  const unsaved = shallowRef<DatabaseAssistantTurn[]>([])
  const turns = computed(() => unsaved.value.length
    ? [...saved.value, ...unsaved.value].sort((a, b) => a.at - b.at) : saved.value)
  const threads = shallowRef<DatabaseAssistantThreadInfo[]>([])
  const loading = ref(false), pending = shallowRef<DatabaseAssistantInput>()
  const problem = ref('')
  const busy = computed(() => loading.value || !!pending.value)
  const configured = computed(() => !!config.value?.revision && !config.value.unavailable)
  const target = (): DatabaseAssistantScope => ({
    profileId: scope.profileId, engine: scope.engine, catalog: scope.catalog, schema: scope.schema,
    revision: config.value?.revision ?? '',
  })
  let disposed = false, requestId = ''
  let operation: ReturnType<typeof api.DatabaseAssistantChat> | undefined

  function stop() {
    if (!requestId) return
    const id = requestId
    requestId = ''
    pending.value = undefined
    // Also cancel the Wails invocation if it has not reached the Go request
    // registry yet. Neither cancellation path touches database jobs.
    void operation?.cancel?.()
    operation = undefined
    void api.DatabaseAssistantCancel(id).catch(() => {})
  }
  function dispose() { disposed = true; stop() }
  onBeforeUnmount(dispose)

  function clearThread() {
    thread.value = empty()
    saved.value = []
    unsaved.value = []
    problem.value = ''
  }
  async function local<T>(task: () => Promise<T>) {
    if (disposed || busy.value) return
    loading.value = true
    problem.value = ''
    try {
      const result = await task()
      if (!disposed) return result
    } catch (err) {
      if (!disposed) problem.value = assistantProblem(err)
    } finally { loading.value = false }
  }
  async function loadConfig(model?: string, settings?: DatabaseAssistantConfig) {
    const prev = config.value
    if (model && (!prev || prev.id === model || !prev.profiles?.some(p => p.id === model))) return
    const next = settings || await local(() => model && prev ?
      api.DatabaseAssistantSwitch(prev.revision, model) : api.DatabaseAssistantConfig())
    if (!next || disposed) return
    config.value = next
    threads.value = []
    return next
  }
  async function openThread(id = '') {
    if (!configured.value) return
    const result = await local(() => api.DatabaseAssistantOpenThread(target(), id))
    if (result) {
      thread.value = { id: result.id, version: result.version, title: result.title }
      saved.value = result.turns ?? []
      unsaved.value = []
    }
    return result
  }
  async function listThreads() {
    const list = await local(() => api.DatabaseAssistantThreads(target()))
    threads.value = list ?? []
    return list !== undefined
  }
  async function removeThread(item: DatabaseAssistantThreadInfo) {
    const removed = await local(async () => {
      await api.DatabaseAssistantDeleteThread(target(), item.id, item.version)
      return true
    })
    if (removed) threads.value = threads.value.filter(t => t.id !== item.id)
    return removed
  }
  async function send(input: DatabaseAssistantInput) {
    if (disposed || busy.value || !configured.value) return
    const id = operationID()
    requestId = id
    pending.value = input
    problem.value = ''
    try {
      operation = api.DatabaseAssistantChat({
        requestId: id, scope: target(), threadId: thread.value.id, version: thread.value.version, input,
      })
      const result = await operation
      if (disposed || id !== requestId) return
      if (result.saved) {
        thread.value = { id: result.threadId, version: result.version, title: result.title }
        saved.value = [...saved.value, result.turn].slice(-result.retained)
      } else {
        // Display the reply even if saving to local storage failed. A failed
        // write must not advance the server-side version or trigger a retry.
        unsaved.value = [...unsaved.value, result.turn].slice(-3)
      }
      return result
    } catch (err) {
      if (!disposed && id === requestId) problem.value = assistantProblem(err)
    } finally {
      if (id === requestId) {
        requestId = ''
        operation = undefined
        pending.value = undefined
      }
    }
  }
  return {
    config, configured, thread, threads, turns, unsaved, loading, pending, problem, busy,
    loadConfig, clearThread, openThread, listThreads, removeThread, send, stop, dispose,
  }
}
