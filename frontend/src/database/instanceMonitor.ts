import { computed, onScopeDispose, ref, shallowRef, watch } from 'vue'
import type { Response } from './api'

export const diagnoses = {
  summary: '实例概览', sessions: '会话', slow: '慢查询', locks: '锁等待',
}
export type Diagnosis = keyof typeof diagnoses
export type Diagnostic = Pick<Response, 'message' | 'columns' | 'rows' | 'truncated' | 'elapsedMs'>
export type ReadDiagnostic = (kind: Diagnosis, automatic: boolean, signal: AbortSignal) => Promise<Diagnostic>

const gauges = ['sessions','running','waiting','pending','memory','queries','transactions','slow','deadlocks'] as const
type Gauge = typeof gauges[number]
export type MonitorPoint = Record<Gauge, number> & { time: number, qps: number, tps: number }

// Whitelist numeric gauges, even if an older/custom driver returns extra
// columns. Never retain a session list, raw text or request in chart history.
export function appendMonitorPoint(points: MonitorPoint[], result: Diagnostic, interval: number, now = Date.now()) {
  if (result.rows.length !== 1) throw new Error('未返回实例概览')
  const point = { time: now } as MonitorPoint
  for (const name of gauges) {
    const index = result.columns.findIndex(column => column.name === name)
    const text = result.rows[0][index]?.trim()
    const value = text ? Number(text) : NaN
    point[name] = Number.isFinite(value) && value >= 0 ? value : NaN
  }
  if (!Number.isFinite(point.sessions) && !Number.isFinite(point.running)) throw new Error('没有可读取的会话指标')
  const previous = points.at(-1)
  const delta = previous ? now-previous.time : 0
  const rate = (key: 'queries' | 'transactions') => {
    if (!previous || delta < 1000 || delta > Math.max(15000, interval*3000) || point[key] < previous[key]) return NaN
    return (point[key]-previous[key])*1000/delta
  }
  point.qps = rate('queries')
  point.tps = rate('transactions')
  return [...points.filter(item => item.time < now && now-item.time <= 3_600_000).slice(-719),point]
}

function failure(reason: unknown) {
  return reason instanceof Error ? reason.message : String(reason)
}

// One pending request per live connection. Automatic ticks never queue.
// Explicit navigation supersedes an old request and waits for its cancellation.
export function useInstanceMonitor(visible: () => boolean, read: ReadDiagnostic) {
  const page = ref<Diagnosis>('summary')
  const seconds = ref(15)
  const background = ref(false)
  const running = ref<Diagnosis>()
  const summary = shallowRef<{ message: string, time: number, truncated: boolean }>()
  const detail = shallowRef<Diagnostic>()
  const history = shallowRef<MonitorPoint[]>([])
  const error = ref('')
  const notice = ref('')
  const detailAt = ref(0)
  const enabled = computed(() => seconds.value > 0 && (background.value || visible() && page.value === 'summary'))
  let handle: ReturnType<typeof setTimeout> | undefined
  let current: AbortController | undefined
  let queued: Diagnosis | undefined
  let polling = false
  let failures = 0
  let disposed = false

  function unschedule() {
    if (handle != null) clearTimeout(handle)
    handle = undefined
  }
  function schedule() {
    unschedule()
    if (!enabled.value || current || disposed) return
    const delay = Math.min(60, seconds.value * 2 ** Math.min(3,failures))
    handle = setTimeout(() => { void load('summary',true) }, delay*1000)
  }
  function stop() {
    queued = undefined
    current?.abort()
  }
  function cancel() {
    stop()
    notice.value = '已取消本次读取'
  }
  async function load(kind: Diagnosis, automatic = false) {
    if (disposed || !(automatic ? enabled.value : visible())) return
    if (current) {
      if (!automatic) {
        queued = kind
        current.abort()
      }
      return
    }
    unschedule()
    const controller = current = new AbortController()
    polling = automatic
    running.value = kind
    if (!automatic || page.value === 'summary') error.value = notice.value = ''
    if (kind !== 'summary') detail.value = undefined
    try {
      const response = await read(kind,automatic,controller.signal)
      if (disposed || controller.signal.aborted) return
      if (kind === 'summary') {
        history.value = appendMonitorPoint(history.value,response,seconds.value)
        summary.value = { time: history.value.at(-1)!.time, message: response.message, truncated: response.truncated }
        failures = 0
      } else if (visible() && page.value === kind) {
        detail.value = response
        detailAt.value = Date.now()
      }
    } catch (reason) {
      if (controller.signal.aborted || disposed) return
      if (kind === 'summary') failures++
      if (kind === page.value) error.value = failure(reason)
    } finally {
      current = undefined
      polling = false
      running.value = undefined
      const next = queued
      queued = undefined
      if (next && visible() && !disposed) void load(next)
      else schedule()
    }
  }

  watch([visible,page], ([shown,kind]) => {
    detail.value = undefined
    error.value = notice.value = ''
    if (shown) void load(kind)
    else {
      if (!background.value || !polling) stop()
      page.value = 'summary'
      schedule()
    }
  }, { immediate: true })
  watch([seconds,background], () => {
    if (!seconds.value) background.value = false
    if (!enabled.value && polling) stop()
    failures = 0
    schedule()
  })
  onScopeDispose(() => {
    disposed = true
    unschedule()
    stop()
    detail.value = undefined
    history.value = []
  })
  return { page, seconds, background, running, summary, detail, detailAt, history, error, notice, cancel,
    refresh: () => load(page.value) }
}
