import { computed, getCurrentInstance, provide, reactive, ref, watch, watchEffect, type ComputedRef } from 'vue'
import { errorText } from '../studio'
import { db, type Request } from './api'
import type { Session, Tab } from './workspace'

// A job spans an entire script, including intermediate metadata, cursor reads
// and cancellation acknowledgements. Only the current JDBC call gets an ID.
export type Job = {
  item?: Tab
  label: string
  lane: string
  cancelled: boolean
  operationId?: string
  cancelling?: Promise<void>
  refreshing?: boolean
  write?: boolean
}

export function operationID() {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  return Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
}

export function useDatabaseJobs(session: Session, tab: ComputedRef<Tab | undefined>) {
  const jobs = reactive(new Map<number, Job>())
  const gridRunning = ref(false)
  const gridDraft = ref(false)
  // One provider per workspace. A local unsaved draft pauses destructive
  // navigation, but never marks a lost connection as an uncertain write.
  const gridBusy = computed(() => gridRunning.value || gridDraft.value)
  if (getCurrentInstance()) provide('databaseGridDraft', {
    editing: gridDraft,
    running: gridRunning,
    disabled: computed(() => session.expired || session.closing || gridRunning.value),
  })
  const pooled = computed(() => !!session.connection.pooled)
  const parallel = computed(() => pooled.value && session.connection.maxConnections !== 1)
  const currentJob = computed(() => jobs.get(tab.value?.id ?? 0))
  const refreshing = computed(() => !!currentJob.value?.refreshing)
  const cancelled = computed(() => !!currentJob.value?.cancelled)
  const mainBusy = computed(() => [...jobs.values()].some(job => !job.lane))
  const navigationBlocked = computed(() => gridBusy.value || session.closing || session.expired)
  const busy = computed(() => navigationBlocked.value || !!currentJob.value || (!parallel.value && !!jobs.size))
  const metadataBlocked = computed(() => parallel.value ? navigationBlocked.value : busy.value)
  const notice = ref('')
  const issue = computed({
    get: () => tab.value ? tab.value.notice ?? '' : notice.value,
    set: value => { if (tab.value) tab.value.notice = value; else notice.value = value },
  })
  watchEffect(() => {
    const first = jobs.values().next().value
    session.busy = gridRunning.value ? '数据处理' : gridDraft.value ? '正在编辑网格' :
      jobs.size > 1 ? jobs.size + ' 个操作执行中' : first?.label ?? ''
  }, { flush: 'sync' })
  watch(() => session.expired, expired => {
    if (!expired) return
    for (const job of jobs.values()) {
      job.cancelled = true
      if (job.write) session.unconfirmed = true
    }
    if (gridRunning.value) session.unconfirmed = true
  }, { flush: 'sync' })

  async function task(label: string, fn: (job: Job) => Promise<void>, propagate = false, lane = '', item = tab.value) {
    const id = item?.id ?? 0
    if (navigationBlocked.value || jobs.has(id) || (!parallel.value && jobs.size)) return
    if (!lane && mainBusy.value) {
      const message = '共享连接正在执行其他操作。请稍后重试，或切换到独立连接。'
      if (propagate) throw new Error(message)
      issue.value = message
      return
    }
    const job = reactive<Job>({ item, label, lane, cancelled: false })
    jobs.set(id, job)
    if (item) item.notice = ''
    else notice.value = ''
    try { await fn(job) }
    catch (error) {
      if (propagate) throw error
      if (item) item.notice = errorText(error)
      else notice.value = errorText(error)
    } finally {
      if (job.cancelling) await job.cancelling
      jobs.delete(id)
    }
  }

  async function cancelJob(job: Job, force = false) {
    if (job.cancelled && !force) return
    job.cancelled = true
    const sessionId = session.connection.sessionId
    const operationId = job.operationId
    if (pooled.value && !operationId) return
    const command: Request = { action: force ? 'forceOperation' : 'cancelOperation', operationId }
    job.cancelling = Promise.resolve().then(async () => {
      if (operationId) await db.run(sessionId, command)
      else await db.cancel(sessionId)
    }).catch(error => {
      if (job.item) job.item.notice = errorText(error)
      else notice.value = errorText(error)
    })
    await job.cancelling
  }
  async function stop() {
    if (currentJob.value && !gridBusy.value) await cancelJob(currentJob.value)
  }
  function setGridBusy(running: boolean) { gridRunning.value = running }
  return { jobs, busy, mainBusy, currentJob, gridBusy, pooled, parallel, navigationBlocked, metadataBlocked,
    cancelled, refreshing, issue, task, cancelJob, stop, setGridBusy }
}
