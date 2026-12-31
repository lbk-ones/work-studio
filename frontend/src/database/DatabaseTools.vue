<script setup lang="ts">
import { computed, defineAsyncComponent, onMounted, ref, shallowRef, watch } from 'vue'
import { Archive, ArrowRight, Columns3, Database, FileSearch, FileTerminal, Layers, MoveRight, ShieldCheck, Table2 } from 'lucide-vue-next'
import { api, errorText } from '../studio'
import Modal from '../components/Modal.vue'
import { db, type Profile } from './api'
import DatabaseTarget from './DatabaseTarget.vue'
import type { CompareTarget } from './compareTarget'
import type { DatabaseEnvironment } from '../../bindings/work-studio/internal/studio/models'
import { middlewareEngine, profileEngine } from './engineTemplate'

const SchemaCompare = defineAsyncComponent(() => import('./SchemaCompare.vue'))
const DataCompare = defineAsyncComponent(() => import('./DataCompare.vue'))
const DatabaseEnvironments = defineAsyncComponent(() => import('./DatabaseEnvironments.vue'))
const props = defineProps<{ initialProfile?: string; initialProject?: string }>()
const emit = defineEmits<{ close: [] }>()
const utilities = [
  { key: 'backup', label: '备份恢复', icon: Archive, tool: defineAsyncComponent(() => import('./DatabaseBackup.vue')) },
  { key: 'migration', label: '数据传输', icon: MoveRight, tool: defineAsyncComponent(() => import('./DatabaseMigration.vue')) },
  { key: 'script', label: '执行 SQL 文件', icon: FileTerminal, tool: defineAsyncComponent(() => import('./DatabaseLargeScript.vue')) },
] as const
const DatabaseFileQuery = defineAsyncComponent(() => import('./DatabaseFileQuery.vue'))
type Mode = 'schema' | 'rows' | 'file' | 'environment' | typeof utilities[number]['key']
const mode = ref<Mode>(props.initialProject ? 'environment' : 'schema')
const pair = shallowRef<[DatabaseEnvironment,DatabaseEnvironment]>()
const lastProject = ref(props.initialProject)
const utility = computed(() => utilities.find(u => u.key === mode.value))
const comparing = computed(() => mode.value === 'schema' || mode.value === 'rows')
const busy = ref(false)
const loading = ref(false)
const error = ref('')
const profiles = shallowRef<Profile[]>([])
const agents = shallowRef(new Map<string, string>())
const source = shallowRef<CompareTarget>()
const target = shallowRef<CompareTarget>()
const readingSource = ref(false)
const readingTarget = ref(false)
const reading = computed(() => readingSource.value || readingTarget.value)
const deferred = ref(false)
const supported = computed(() => profiles.value.filter(p => ['mysql', 'postgresql', 'h2'].includes(profileEngine(p))))
const hint = computed(() => {
  const a = source.value, b = target.value
  if (loading.value) return '正在读取已保存的连接…'
  if (!supported.value.length) return '请先保存 MySQL、PostgreSQL 或 H2 连接。'
  if (!a || !b) return mode.value === 'schema' ? '选择两端 MySQL 或 PostgreSQL 连接，可对比整个库或模式，也可以指定两张表。'
    : '选择两张同引擎的表，支持 MySQL、PostgreSQL 和 H2。'
  if ([a,b].some(v => !v.connection.sessionId || !v.connection.readOnly || v.connection.inTransaction) ||
    a.connection.sessionId === b.connection.sessionId) return '请分别打开两条独立的只读检查连接。'
  const engine = profileEngine(a.profile)
  if (engine !== profileEngine(b.profile)) return '请使用相同类型的数据库进行对比。'
  if (engine === 'mysql' ? !a.catalog || !b.catalog : !a.schema || !b.schema) return '请分别选择源端和目标端的数据库或模式。'
  if (mode.value === 'schema' && engine === 'h2') return 'H2 支持数据对比，请切换工具或选择 MySQL、PostgreSQL。'
  if (mode.value === 'rows' && (!a.table || !b.table)) return '请分别选择源表和目标表。'
  if (!!a.table !== !!b.table) return '请同时指定两张表，或将两端表选择都恢复为默认。'
  if (a.profile.id === b.profile.id && a.catalog === b.catalog && (engine === 'mysql' || a.schema === b.schema) && a.table === b.table)
    return '两端指向同一连接中的相同对象，请更换连接、库、模式或表。'
  if (deferred.value) return '正在等候对象列表读取完成…'
  return ''
})
async function load() {
  loading.value = true
  error.value = ''
  try {
    const [items, nodes] = await Promise.all([db.profiles(), api.Agents().catch(() => null)])
    profiles.value = items.filter(item => !middlewareEngine(profileEngine(item)))
    agents.value = new Map((nodes || []).map(n => [n.id, n.name]))
  } catch (reason) { error.value = errorText(reason) }
  finally { loading.value = false }
}
// A new data comparison reads column definitions on mount. Keep an existing
// result while browsing but never start that read behind another picker.
watch([source, target], ([a,b]) => {
  if (!a || !b) busy.value = false
  deferred.value = reading.value
})
watch(reading, isReading => { if (!isReading) deferred.value = false })
function select(next: Mode) {
  if (busy.value || reading.value || mode.value === next) return
  mode.value = next
  if (!comparing.value) {
    source.value = target.value = undefined
    pair.value = undefined
  }
}
function compareEnvironments(a: DatabaseEnvironment, b: DatabaseEnvironment, next: 'schema' | 'rows') {
  if (busy.value || reading.value || mode.value !== 'environment') return
  pair.value = [a,b]
  lastProject.value = a.projectId
  select(next)
}
onMounted(load)
</script>

<template>
  <Modal title="数据库工具" width="min(1200px, calc(100vw - 36px))" :busy="busy" @close="!busy && emit('close')">
    <div class="tools">
      <div class="modes">
        <button type="button" :disabled="busy || reading" :aria-pressed="mode === 'schema'" @click="select('schema')">
          <Columns3 :size="15" />结构对比
        </button>
        <button type="button" :disabled="busy || reading" :aria-pressed="mode === 'rows'" @click="select('rows')">
          <Table2 :size="15" />数据对比
        </button>
        <button v-for="item in utilities" :key="item.key" type="button" :disabled="busy || reading"
          :aria-pressed="mode === item.key" @click="select(item.key)">
          <component :is="item.icon" :size="15" />{{ item.label }}
        </button>
        <button type="button" :disabled="busy || reading" :aria-pressed="mode === 'file'" @click="select('file')">
          <FileSearch :size="15" />文件快查
        </button>
        <button type="button" :disabled="busy || reading" :aria-pressed="mode === 'environment'" @click="select('environment')">
          <Layers :size="15" />项目环境
        </button>
        <small v-if="comparing"><ShieldCheck :size="14" />独立只读会话 · 不自动执行生成的 SQL</small>
      </div>
      <DatabaseFileQuery v-if="mode === 'file'" @busy="busy = $event" />
      <p v-else-if="error" role="alert">{{ error }} <button @click="load">重试</button></p>
      <p v-else-if="(utility || mode === 'environment') && loading" role="status">正在读取已保存的连接…</p>
      <DatabaseEnvironments v-else-if="mode === 'environment'" :profiles="profiles" :agents="agents" :initial-profile="initialProfile"
        :initial-project="lastProject" @busy="busy = $event" @compare="compareEnvironments" @navigate="emit('close')" />
      <component v-else-if="utility" :is="utility.tool" :profiles="profiles" :agents="agents"
        :initial-profile="initialProfile" @busy="busy = $event" />
      <template v-else>
        <div v-if="pair" class="modes">
          <button type="button" :disabled="busy || reading" @click="select('environment')">返回项目环境</button>
          <small>已锁定环境范围。更换连接需先退出环境对比。</small>
        </div>
        <div class="sides">
          <DatabaseTarget v-model="source" :environment="pair?.[0]" label="源端" :profiles="supported" :agents="agents" :disabled="busy"
            :initial-profile="initialProfile" :all-tables="mode === 'schema'" @reading="readingSource = $event" />
          <ArrowRight class="arrow" :size="18" aria-hidden="true" />
          <!-- The backend reserves a profile during its open handshake.
               Different schemas can share the profile, but never the session. -->
          <small v-if="pair && pair[0].profileId === pair[1].profileId && !source" class="queued">
            {{ pair[1].name }} · 等待同一连接的源端就绪
          </small>
          <DatabaseTarget v-else v-model="target" :environment="pair?.[1]" label="目标端" :profiles="supported" :agents="agents" :disabled="busy"
            :all-tables="mode === 'schema'" @reading="readingTarget = $event" />
        </div>
        <div v-if="hint || !source || !target" class="tools-hint" role="status">
          <Database :size="28" />{{ hint }}
        </div>
        <div v-else class="tool-content" :inert="reading">
          <component :is="mode === 'schema' ? SchemaCompare : DataCompare" :source="source" :target="target" @busy="busy = $event" />
        </div>
      </template>
    </div>
  </Modal>
</template>

<style scoped>
.tools { display: flex; flex-direction: column; gap: 14px; overflow: auto; max-height: calc(100dvh - 140px); color: var(--text); }
.modes, .modes button, .modes small, .sides, .tools-hint { display: flex; align-items: center; gap: 8px; }
.modes, .sides { flex-wrap: wrap; flex: none; }
.modes button { padding: 7px 12px; font-weight: 550; font-size: 13px; border: 0; border-radius: 7px; background: transparent; color: var(--muted); }
.modes button[aria-pressed=true] { color: var(--accent-dark); background: #f0effd; }
.modes button:hover:not(:disabled) { background: #f1f2f8; }
.modes button:disabled { cursor: default; }
.modes small { margin-left: auto; color: #37705f; font-size: 12px; gap: 5px; }
.sides { align-items: stretch; }
.arrow { align-self: center; color: var(--muted); }
.queued { flex: 1 1 340px; align-self: center; color: var(--muted); overflow-wrap: anywhere; }
.tools-hint { justify-content: center; flex-direction: column; gap: 12px; padding: 36px 12px; min-height: min(200px, 24vh); font-size: 13px; color: var(--muted); text-align: center; }
.tools-hint svg { opacity: .58; }
.tool-content { flex: auto; min-height: 140px; overflow: auto; }
p[role=alert] { color: var(--danger); }
@media(max-width: 830px) { .arrow { display: none; } }
</style>
