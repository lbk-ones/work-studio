<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import type { DatabaseEnvironment } from '../../bindings/work-studio/internal/studio/models'
import { Cable, LoaderCircle, LockKeyhole, Unplug } from 'lucide-vue-next'
import { errorText } from '../studio'
import { db, localDatabaseID, type Profile, type Request } from './api'
import type { CompareTarget } from './compareTarget'
import { engineNames, profileEngine } from './engineTemplate'
import { capabilities } from './metadata'
import ScopePicker from './ScopePicker.vue'

const props = defineProps<{
  label: string; profiles: Profile[]; agents: Map<string, string>; disabled: boolean
  initialProfile?: string; allTables?: boolean; environment?: DatabaseEnvironment
}>()
const selected = defineModel<CompareTarget>()
const emit = defineEmits<{ reading: [active: boolean] }>()
const profileId = ref('')
const problem = ref('')
const opening = ref(false)
const lease = shallowRef<CompareTarget>()
const pending = ref(0)
const profile = computed(() => props.profiles.find(p => p.id === profileId.value))
const levels = computed(() => {
  if (!lease.value || props.environment) return []
  const { profile, connection } = lease.value
  return capabilities(profileEngine(profile), connection.metadata, profile.database).namespaces
    .filter(n => n.selectable && n.field)
})
const address = (p: Profile) => p.agentId === localDatabaseID ? '本机' : props.agents.get(p.agentId) || p.agentId
const caption = (p: Profile) => [p.production ? '生产' : '', p.name, engineNames[profileEngine(p)], address(p)].filter(Boolean).join(' · ')
const scopeLabel = (kind: string) => kind === 'DATABASE' ? '数据库' : kind === 'SCHEMA' ? '模式' : 'Catalog'
let revision = 0
let queue: Promise<void> | undefined
const latest = new Map<string, Request>()
const expiredDuringOpen = new Set<string>()
watch(() => props.profiles, items => {
  if (!items.some(p => p.id === profileId.value)) {
    if (lease.value) disconnect()
    profileId.value = items.find(p => p.id === (props.environment?.profileId ?? props.initialProfile))?.id || ''
  }
}, { immediate: true })
watch(() => pending.value > 0, reading => emit('reading', reading), { flush: 'sync' })

function disconnect(expired = false) {
  const owned = lease.value
  revision++
  pending.value = 0
  queue = undefined
  latest.clear()
  lease.value = selected.value = undefined
  problem.value = expired ? '连接已过期，请重新连接。' : ''
  if (owned && !expired) {
    const id = owned.connection.sessionId
    void db.cancel(id).catch(() => {}).then(() => db.close(id)).catch(() => {})
  }
}
async function connect() {
  const p = profile.value
  if (!p || opening.value || props.disabled || lease.value) return
  const token = ++revision
  problem.value = ''
  expiredDuringOpen.clear()
  opening.value = true
  try {
    const env = props.environment
    if (env && (env.profileId !== p.id || env.engine !== profileEngine(p) || env.problem)) throw new Error('环境已变更，请重新选择。')
    const connection = env ? await db.inspectEnvironment(env.projectId, env.id, env.revision) : await db.inspect(p.id)
    const expired = expiredDuringOpen.has(connection.sessionId)
    const invalid = !connection.sessionId || !connection.readOnly || connection.inTransaction || connection.lost
    if (token !== revision || profile.value?.id !== p.id || expired || invalid) {
      if (connection.sessionId && !expired) await db.close(connection.sessionId)
      if (expired) throw new Error('连接已过期，请重新连接。')
      if (invalid) throw new Error('无法确认独立只读连接，请重新连接。')
      return
    }
    const bound = env ? { ...p, engine: env.engine, production: env.production || p.production } : p
    lease.value = selected.value = { profile: bound, connection,
      catalog: env?.engine === 'mysql' ? env.scope : connection.catalog || '',
      schema: env?.engine === 'postgresql' ? env.scope : connection.schema || '', table: '' }
  } catch (reason) {
    if (token === revision) problem.value = errorText(reason)
  } finally { opening.value = false; expiredDuringOpen.clear() }
}
function choose(field: 'catalog' | 'schema' | 'table', name?: string) {
  const v = lease.value
  if (!v || props.disabled || props.environment && field !== 'table') return
  const value = name ?? (field === 'table' ? '' : v.connection[field] || '')
  if (v[field] === value) return
  const next = { ...v, table: '', [field]: value }
  const child = levels.value[0]?.field === field && levels.value[1]?.field
  if (child) next[child] = ''
  lease.value = selected.value = next
}
async function list(req: Request) {
  const v = lease.value
  if (!v || props.disabled) throw new Error('连接不可用')
  const token = revision
  const sessionId = v.connection.sessionId
  latest.set(req.action,req)
  // A dedicated inspection session has one physical connection. Searches
  // and a second picker can overlap even if the first popover just closed.
  const send = async () => {
    if (v !== lease.value || props.disabled || latest.get(req.action) !== req) throw new Error('范围已变化，请重新选择')
    latest.delete(req.action)
    // A legacy Agent has only the dedicated read-only connection and
    // rejects every named lane. Keep the same serial queue for both.
    const request = { ...req, timeout: 15 }
    if (v.connection.pooled) request.lane = 'meta'
    else delete request.lane
    const result = await db.run(sessionId, request)
    if (v !== lease.value) throw new Error('范围已变化，请重新选择')
    if (result.sessionId !== sessionId || !result.readOnly || result.inTransaction || result.lost) {
      disconnect()
      problem.value = '只读检查连接已失效，请重新连接。'
      throw new Error(problem.value)
    }
    return result
  }
  pending.value++
  const work = queue ? queue.then(send) : send()
  const clear = () => { if (queue === tail) queue = undefined }
  const tail = work.then(clear,clear)
  queue = tail
  try {
    return await work
  } finally { if (token === revision) pending.value-- }
}
const off = db.onExpired(id => {
  if (id === lease.value?.connection.sessionId) disconnect(true)
  else if (opening.value) expiredDuringOpen.add(id)
})
onMounted(() => { if (props.environment) void connect() })
onBeforeUnmount(() => { off(); disconnect() })
</script>

<template>
  <div class="check-side" role="group" :aria-label="label + '连接及范围'">
    <div class="side-row">
      <strong>{{ label }}</strong>
      <span v-if="environment" class="fixed">
        <b v-if="environment.production">生产 · </b>{{ environment.name }} · {{ profile?.name }} / {{ environment.scope }}
      </span>
      <el-select v-else v-model="profileId" :aria-label="label + '连接'" filterable placeholder="选择连接"
        :disabled="disabled || opening || !!lease" size="small" @change="problem = ''">
        <el-option v-for="p in profiles" :key="p.id" :value="p.id" :label="caption(p)" />
      </el-select>
      <button v-if="lease" type="button" :disabled="disabled" :aria-label="'断开' + label" @click="!disabled && disconnect()">
        <Unplug :size="13" />断开
      </button>
      <button v-else type="button" :disabled="disabled || opening || !profile" :aria-label="'连接' + label" @click="connect">
        <LoaderCircle v-if="opening" class="spin" :size="13" /><Cable v-else :size="13" />{{ opening ? '连接中' : '连接' }}
      </button>
    </div>
    <div v-if="lease" class="side-row scope">
      <small><LockKeyhole :size="12" />只读</small>
      <span v-if="lease.catalog && !levels.some(n => n.field === 'catalog')" class="truncate" :title="lease.catalog">{{ lease.catalog }}</span>
      <ScopePicker v-for="n in levels" :key="n.field" listed-only :action="n.field === 'catalog' ? 'catalogs' : 'schemas'"
        :label="scopeLabel(n.kind)" :selection-label="'选择' + scopeLabel(n.kind)"
        :catalog="lease.catalog" :schema="lease.schema" :disabled="disabled" :revision="revision" :request="list"
        :model-value="lease[n.field!] ? [lease[n.field!]] : []" @update:model-value="v => choose(n.field!, v[0])" />
      <ScopePicker action="tables" listed-only label="表" :selection-label="allTables ? '全部表' : '选择表'" :disabled="disabled"
        :catalog="lease.catalog" :schema="lease.schema" :revision="revision" :request="list"
        :model-value="lease.table ? [lease.table] : []" @update:model-value="v => choose('table', v[0])" />
    </div>
    <p v-if="problem" role="alert">{{ problem }}</p>
  </div>
</template>

<style scoped>
.check-side { flex: 1 1 340px; min-width: 0; padding: 12px; border: 1px solid var(--line); border-radius: 9px; }
.side-row, .side-row button, small { display: flex; align-items: center; gap: 7px; }
.side-row :deep(.ep-select) { min-width: 0; flex: 1; }
.fixed { flex: 1; font-size: 12px; overflow-wrap: anywhere; }
.fixed b { color: var(--danger); }
.side-row > button { flex: none; background: var(--bg, #f4f5fb); color: var(--accent-dark); border: 0; border-radius: 5px; font-size: 12px; padding: 5px 8px; gap: 5px; }
.side-row > button:disabled { opacity: .5; cursor: default; }
.side-row > button:hover:not(:disabled) { background: #edebfc; }
.scope { flex-wrap: wrap; margin-top: 9px; font-size: 12px; }
.scope :deep(.scope-trigger) { max-width: 100%; }
.scope :deep(.scope-trigger b) { font-weight: 500; }
.scope :deep(.scope-trigger svg) { flex: none; }
small { color: #338068; gap: 4px; font-size: 11px; }
p { margin: 6px 0 0; color: var(--danger, #b53640); overflow-wrap: anywhere; font-size: 12px; }
</style>
