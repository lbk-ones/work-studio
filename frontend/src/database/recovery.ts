import { computed, isReactive, nextTick, onScopeDispose, reactive, watch, type ComputedRef, type Ref } from 'vue'
import { api, errorText } from '../studio'
import type { SQLDraft, SQLHistoryEntry, SQLRecoveryChange, SQLRecoveryOptions } from '../../bindings/work-studio/internal/studio/models'
import { operationID } from './databaseJobs'
import { registerRecovery } from './recoveryLifecycle'
import type { QueryLog, Session, Tab } from './workspace'

export type DraftView = Pick<SQLDraft, 'ratio' | 'left' | 'right' | 'activeRight'>
export type Recovery = ReturnType<typeof useRecovery>
// Go's regexp folds long S and Kelvin signs into ASCII but still uses
// ASCII word boundaries. JS /iu would also change those boundaries.
const credentialWords = 'password|passwd|pwd|secret|token|authorization|access[_-]?key|api[_-]?key|auth|requirepass|masterauth|credentials?|private[_-]?key|bearer'
  .replaceAll('s', '[s\u017F]').replaceAll('k', '[k\u212A]')
// The first colon after a non-empty username can delimit the credentials.
// The password still permits colons. Avoid retrying every possible split
// when a long URL contains many colons but no @. Only Go's ASCII spaces
// end a URI here, otherwise a single secret can reject an entire save.
const sensitive = new RegExp(String.raw`\b(?:${credentialWords}|identified\s+by)\b|://[^ \t\n\f\r/@][^: \t\n\f\r/@]*:[^ \t\n\f\r/@]+@`, 'i')
const encoder = new TextEncoder()
const maxDraftBytes = 8 << 20
const maxHistoryBytes = 2 << 20
function fit(sql: string, limit: number) {
  if (sql.length > limit || sql.includes('\0') || sensitive.test(sql)) return -1
  const size = encoder.encode(sql).length
  return size > limit ? -1 : size
}
export function defaultView(): DraftView {
  return { ratio: 50, activeRight: false, left: { head: 0, anchor: 0, top: 0, left: 0 }, right: { head: 0, anchor: 0, top: 0, left: 0 } }
}

// The recovery input is deliberately projected, never a serialized Tab: one
// tab may also hold result data, connection info and execution details.
export function restoreDraft(item: Tab, draft: SQLDraft, profileId: string) {
  item.recoveryId = draft.id
  item.split = draft.split
  item.viewState = { ratio: draft.ratio, activeRight: draft.activeRight, left: draft.left, right: draft.right }
  // Only a clean saved revision retains its link. A modified copy restores as
  // a new draft, so saving it can never replace a newer library revision.
  if (draft.scriptId && draft.revision) {
    item.script = { id: draft.scriptId, profileId, revision: draft.revision, name: draft.title, sql: item.sql, scope: draft.scope, updatedAt: 0 }
  }
}

type Body = { sql: string, bytes: number }
// Do not put skipped SQL into the map of acknowledged bodies. Only memoize
// its numeric verdict, invalidated by Vue whenever that tab's SQL changes.
// This also avoids retaining an old sensitive string after a tab is edited.
const measurements = new WeakMap<Tab, ComputedRef<number>>()
function draftBytes(item: Tab) {
  if (!isReactive(item)) return fit(item.sql, maxDraftBytes)
  let bytes = measurements.get(item)
  if (!bytes) {
    bytes = computed(() => fit(item.sql, maxDraftBytes))
    measurements.set(item, bytes)
  }
  return bytes.value
}

export function draftDelta(open: Tab[], closed: Tab[], active: Tab | undefined, previous: Map<string, Body>) {
  const kept = new Map<string, Body>()
  const drafts: SQLDraft[] = []
  let skipped = 0, total = 0
  for (const list of [open, closed]) for (let i = 0; i < list.length; i++) {
    if (drafts.length >= 64) { skipped += list.length - i; break }
    const item = list[i]
    // UTF-8 is at least one byte per UTF-16 code unit. Don't encode any
    // body already known to exceed the remaining budget.
    if (item.sql.length > maxDraftBytes - total || fit(item.title, 4096) < 0 || fit(item.origin, 4096) < 0) {
      skipped++
      continue
    }
    const id = item.recoveryId ??= operationID()
    const old = previous.get(id)
    const body = old?.sql === item.sql ? old : { sql: item.sql, bytes: draftBytes(item) }
    if (body.bytes < 0 || total + body.bytes > maxDraftBytes) {
      skipped++
      continue
    }
    total += body.bytes
    kept.set(id, body)
    const saved = item.script && item.script.sql === item.sql ? item.script : undefined
    drafts.push({
      id, title: item.title, scope: item.origin, split: !!item.split, active: item === active, closed: list === closed,
      scriptId: saved?.id, revision: saved?.revision, ...(item.viewState ?? defaultView()),
      // Missing SQL means keep the existing ciphertext. An empty string is an actual edit.
      ...(body !== old && { sql: body.sql }),
    })
  }
  return { kept, drafts, skipped }
}

export function useRecovery(session: Session, open: Readonly<Ref<Tab[]>>, closed: Ref<Tab[]>, editor: Ref<Tab | undefined>) {
  const profileId = session.profile.id
  const initial = session.recovery
  let revision = initial?.revision || ''
  let previous = new Map<string, Body>()
  for (const draft of initial?.drafts ?? []) {
    const sql = draft.sql ?? ''
    previous.set(draft.id, { sql, bytes: encoder.encode(sql).length })
  }
  // Keep a single reference to each saved body and no extra reactive copy of
  // a potentially large workspace.
  if (initial) initial.drafts = null
  const state = reactive({
    options: initial?.options ?? { draftDays: 0, historyDays: 0, historyLimit: 100 },
    error: session.recoveryError ?? '',
    skipped: 0, skippedLogs: 0, pending: false,
  })
  let queued: Promise<void> = Promise.resolve()
  let timer: ReturnType<typeof setTimeout> | undefined
  let changedAt = 0, generation = 0, saved = 0
  let pending: { entry: SQLHistoryEntry, bytes: number }[] = []
  let pendingBytes = 0
  function schedule() {
    state.pending = true
    clearTimeout(timer)
    changedAt ||= Date.now()
    // Trailing debounce with a maximum interval even during continuous typing.
    timer = setTimeout(() => { void flush().catch(() => {}) }, Math.max(0, Math.min(750, changedAt + 5000 - Date.now())))
  }
  function record(row: QueryLog) {
    if (!state.options.historyDays) return
    const bytes = fit(row.sql, 256 << 10)
    if (bytes < 0 || fit(row.scope, 4096) < 0) { state.skippedLogs++; return }
    row.id = operationID()
    pending.push({ bytes, entry: {
      id: row.id, sql: row.sql, time: row.time, scope: row.scope, mode: row.mode,
      failed: !!row.error, duration: Math.max(0, Math.round(row.duration)),
    } })
    pendingBytes += bytes
    while (pending.length > 100 || pendingBytes > maxHistoryBytes) pendingBytes -= pending.shift()!.bytes
    schedule()
  }
  async function save(options?: SQLRecoveryOptions, clearHistory = false) {
    clearTimeout(timer)
    changedAt = 0
    const target = options ?? state.options
    const snapshot = generation
    const replaceDrafts = !!target.draftDays && (snapshot !== saved || !!options)
    if (!options && !clearHistory && !replaceDrafts && !pending.length) return
    const delta = replaceDrafts ? draftDelta(open.value, closed.value, editor.value, previous) : undefined
    const logs = pending.slice()
    const cutoff = Date.now() - target.historyDays * 86_400_000
    const change: SQLRecoveryChange = {
      revision, options, replaceDrafts, drafts: delta?.drafts, clearHistory,
      history: clearHistory || !target.historyDays ? [] : logs.filter(row => row.entry.time > cutoff).map(row => row.entry),
    }
    try {
      revision = await api.DatabaseSaveRecovery(profileId, change)
      if (options) state.options = { ...options }
      if (delta) { previous = delta.kept; state.skipped = delta.skipped; saved = snapshot }
      if (!target.draftDays) { previous.clear(); state.skipped = 0; saved = generation }
      // Only retire what was acknowledged, never edits made during the IPC.
      if (logs.length) {
        const acknowledged = new Set(logs)
        pending = pending.filter(row => !acknowledged.has(row))
        pendingBytes = pending.reduce((sum, row) => sum + row.bytes, 0)
      }
      if (!target.historyDays || clearHistory) {
        state.skippedLogs = 0
        if (!target.historyDays) { pending = []; pendingBytes = 0 }
      }
      state.error = ''
      state.pending = !!pending.length || saved !== generation
    } catch (error) {
      state.error = errorText(error)
      throw error
    }
  }
  // Serialize settings, clear and autosave requests per workspace, without
  // delaying an unrelated connection or waiting on any database query.
  async function flush(options?: SQLRecoveryOptions, clearHistory = false) {
    await nextTick()
    const work = queued.then(() => save(options, clearHistory))
    queued = work.catch(() => {})
    return work
  }
  async function load(): Promise<QueryLog[]> {
    if (!state.options.historyDays) return []
    await flush()
    const rows = await api.DatabaseRecoveredHistory(profileId)
    return (rows ?? []).map(row => ({ ...row, inTransaction: false, error: row.failed ? '执行失败，未保存错误详情' : '' }))
  }
  watch(() => {
    if (!state.options.draftDays) return
    const track = (item: Tab) => [item.id, item.title, item.origin, item.sql, item.split, item.script, item.viewState]
    return [open.value.map(track), closed.value.map(track), editor.value?.id]
  }, (next, prior) => {
    if (next && prior) { generation++; schedule() }
  })
  const saveNow = async () => {
    // The final desktop write can overlap a delayed editor event or the
    // last completion of a query. Never report completion while only a
    // debounce timer holds those changes: unmount will cancel that timer.
    for (let pass = 0; pass < 3; pass++) {
      await flush()
      await nextTick()
      if (!state.pending) break
    }
    if (state.pending) throw new Error(session.profile.name + ' · 查询记录仍在变化，请稍后重试保存')
    if (state.options.draftDays && state.skipped)
      throw new Error(session.profile.name + ' · ' + state.skipped + ' 个查询标签含疑似凭据或超出限制，请单独保存')
  }
  session.saveRecovery = saveNow
  let remove: (() => void) | undefined
  watch(() => !!(state.options.historyDays || state.options.draftDays), enabled => {
    if (enabled) remove = registerRecovery(saveNow)
    else { remove?.(); remove = undefined }
  }, { immediate: true })
  watch(() => [state.options, state.error, state.skipped] as const, ([options, error, skipped]) => {
    session.recoveryStatus = {
      history: !!options.historyDays, drafts: !!options.draftDays,
      warning: error || (skipped ? skipped + ' 个标签含疑似凭据或超出大小限制，未自动保存' : ''),
    }
  }, { immediate: true })
  onScopeDispose(() => {
    clearTimeout(timer)
    remove?.()
    delete session.saveRecovery
  })
  return { state, record, flush, load }
}
