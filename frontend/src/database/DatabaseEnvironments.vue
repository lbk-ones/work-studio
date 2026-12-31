<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import { Activity, ArrowRight, CheckCheck, Clock3, Layers, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-vue-next'
import type { DatabaseReleaseEvent, Pipeline, Project } from '../../bindings/work-studio/internal/studio/models'
import { api, errorText, statuses } from '../studio'
import type { Profile } from './api'
import { type Environment, environmentDraft, labels, metrics, peers, profileLabel, stages, supportedProfile } from './environment'
import EnvironmentBinding from './EnvironmentBinding.vue'

const props = defineProps<{
  initialProfile?: string; initialProject?: string; profiles: Profile[]; agents: Map<string,string>
}>()
const emit = defineEmits<{ busy: [active: boolean]; compare: [a: Environment, b: Environment, mode: 'schema' | 'rows']; navigate: [] }>()
const projects = shallowRef<Project[]>([]), pipelines = shallowRef<Pipeline[]>([])
const project = ref(props.initialProject ?? '')
const environments = shallowRef<Environment[]>([])
const events = shallowRef<DatabaseReleaseEvent[]>([])
const selected = ref(''), other = ref('')
const editing = shallowRef<Environment>()
const confirming = ref(false)
const running = ref(''), problem = ref(''), notice = ref('')
const checking = ref(false), stopping = ref(false)
const current = computed(() => environments.value.find(e => e.id === selected.value))
const profiles = computed(() => props.profiles.filter(supportedProfile))
const connection = computed(() => profiles.value.find(p => p.id === current.value?.profileId))
const pipeline = computed(() => pipelines.value.find(p => p.id === current.value?.pipelineId))
const candidates = computed(() => current.value ? peers(current.value, environments.value) : [])
const target = computed(() => candidates.value.find(e => e.id === other.value))
const visible = ref(20)
const date = new Intl.DateTimeFormat('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })
let cancel: (() => void) | undefined
let disposed = false

async function work(name: string, action: () => Promise<void>) {
  if (running.value || disposed) return
  running.value = name
  emit('busy', true)
  problem.value = notice.value = ''
  try { await action() }
  catch (reason) {
    if (stopping.value) notice.value = '已请求取消，稍后可刷新时间线确认结果。'
    else problem.value = errorText(reason)
  } finally {
    cancel = undefined
    checking.value = stopping.value = false
    running.value = ''
    if (!disposed) emit('busy', false)
  }
}
async function history() {
  const e = current.value
  visible.value = 20
  events.value = []
  if (e) events.value = await api.DatabaseReleaseHistory(e.projectId, e.id) ?? []
}
async function choose(id: string) {
  confirming.value = false
  other.value = ''
  selected.value = id
  await history()
}
async function reload(selectedId = selected.value) {
  environments.value = []
  events.value = []
  const result = project.value ? await api.DatabaseEnvironments(project.value) ?? [] : []
  environments.value = result
  await choose(result.find(e => e.id === selectedId)?.id ?? result[0]?.id ?? '')
}
function refresh() {
  return work('读取项目', async () => {
    const [items, flows] = await Promise.all([api.Projects(), api.Pipelines()])
    projects.value = items ?? []
    pipelines.value = flows ?? []
    if (!project.value) project.value = projects.value[0]?.id ?? ''
    else if (!projects.value.some(p => p.id === project.value)) project.value = ''
    await reload()
  })
}
function edit(item?: Environment) {
  confirming.value = false
  problem.value = notice.value = ''
  editing.value = item ?? environmentDraft(project.value, profiles.value.find(p => p.id === props.initialProfile))
}
function save(value: Environment) {
  return work('保存环境', async () => {
    const saved = await api.DatabaseSaveEnvironment(value)
    editing.value = undefined
    await reload(saved.id)
    notice.value = '已保存环境，尚未连接。'
  })
}
function remove(e: Environment) {
  if (!confirming.value) return
  return work('移除环境', async () => {
    await api.DatabaseDeleteEnvironment(e.projectId, e.id, e.revision)
    await reload()
    notice.value = '已移除环境，保留原连接。'
  })
}
function check(e: Environment, monitor: boolean) {
  if (e.problem || e.id !== selected.value) return
  return work(monitor ? '采集监控快照' : '发布前校验', async () => {
    const operation = api.DatabaseCheckEnvironment(e.projectId, e.id, e.revision, monitor)
    checking.value = true
    cancel = () => { stopping.value = true; operation.cancel() }
    try {
      const event = await operation
      notice.value = event.summary + ' · ' + event.elapsedMs + ' ms'
    } finally {
      cancel = undefined
      checking.value = false
      if (!disposed) await history()
    }
  })
}
function stop() { if (!stopping.value) cancel?.() }
function compare(mode: 'schema' | 'rows') {
  const a = current.value, b = target.value
  if (a && b && !running.value) emit('compare',a,b,mode)
}
onMounted(refresh)
onBeforeUnmount(() => { disposed = true; stop() })
</script>

<template>
  <div class="environment">
    <div class="bar header">
      <label>项目
        <select v-model="project" :disabled="!!running || !!editing" @change="work('读取环境', () => reload(''))">
          <option value="" disabled>选择项目</option>
          <option v-for="p in projects" :key="p.id" :value="p.id">{{ p.name }}</option>
        </select>
      </label>
      <button type="button" aria-label="刷新环境和时间线" :disabled="!!running || !!editing" @click="refresh"><RefreshCw :size="13" />刷新</button>
      <button type="button" class="primary" :disabled="!project || !!running || !!editing" @click="edit()"><Plus :size="14" />新建环境</button>
      <span class="grow"></span>
      <small v-if="running" role="status">{{ running }}…</small>
      <button v-if="checking" type="button" :disabled="stopping" @click="stop">{{ stopping ? '正在取消' : '取消检查' }}</button>
      <small v-else-if="notice" role="status">{{ notice }}</small>
    </div>
    <p v-if="problem" role="alert">{{ problem }}</p>
    <EnvironmentBinding v-if="editing" :draft="editing" :disabled="!!running" :profiles="profiles" :agents="agents" :pipelines="pipelines"
      @save="save" @cancel="editing = undefined; problem = ''" />
    <section v-else-if="current" class="layout">
      <aside aria-label="项目数据库环境">
        <button v-for="item in environments" :key="item.id" type="button" :disabled="!!running" :aria-pressed="selected === item.id"
          @click="work('读取时间线', () => choose(item.id))">
          <strong>{{ item.name }}</strong>
          <small :class="{ danger: item.production || item.problem }">{{ stages[item.stage] }} · {{ item.engine }}{{ item.problem ? ' · 需核对' : item.production ? ' · 生产保护' : '' }}</small>
        </button>
      </aside>
      <div class="detail">
        <div class="bar">
          <h3>{{ current.name }}</h3>
          <b v-if="current.production" class="danger">生产保护</b>
          <span class="grow"></span>
          <button type="button" :disabled="!!running" @click="edit(current)"><Pencil :size="13" />编辑授权</button>
          <button type="button" :disabled="!!running" @click="confirming = true"><Trash2 :size="13" />移除</button>
        </div>
        <div v-if="confirming" class="bar">
          <span class="danger">确认移除“{{ current.name }}”及其校验记录？引用它的流水线将无法通过校验。</span>
          <button type="button" :disabled="!!running" @click="confirming = false">取消</button>
          <button type="button" :disabled="!!running" class="danger" @click="remove(current)">确认移除</button>
        </div>
        <div class="facts">
          <span>连接</span><strong>{{ connection ? profileLabel(connection, agents) : '已失效' }}</strong>
          <span>目标范围</span><strong>{{ current.scope }}</strong>
          <span>只读授权</span><strong>{{ current.pipelineId ? (pipeline?.name ?? '不可用') + ' · v' + current.pipelineVersion : '未授权流水线' }}</strong>
        </div>
        <p v-if="current.problem" role="alert">{{ current.problem }}</p>
        <div v-else class="bar tools">
          <button type="button" :disabled="!!running" class="primary" @click="check(current, false)"><CheckCheck :size="14" />发布前校验</button>
          <button type="button" :disabled="!!running" @click="check(current, true)"><Activity :size="14" />监控快照</button>
          <small>独立只读会话 · 验证连接和范围可见性</small>
        </div>
        <div v-if="candidates.length" class="bar peers">
          <span>{{ current.name }}</span><ArrowRight :size="14" />
          <select v-model="other" :disabled="!!running" aria-label="对比目标环境">
            <option value="" disabled>选择目标环境</option>
            <option v-for="item in candidates" :key="item.id" :value="item.id">{{ item.production ? '生产 · ' : '' }}{{ item.name }} / {{ item.scope }}</option>
          </select>
          <button type="button" :disabled="!target || !!running" @click="compare('schema')">连接并对比结构</button>
          <button type="button" :disabled="!target || !!running" @click="compare('rows')">连接并对比数据</button>
        </div>
        <small v-else-if="!current.problem">同一项目配置两个不同范围的同引擎环境后，可在此对比结构和数据。</small>
        <div class="bar history"><Clock3 :size="15" /><strong>发布与监控时间线</strong><small>最近 200 条 · 手动刷新</small></div>
        <small v-if="!events.length">还没有记录。可运行发布前校验、采集监控快照或执行已授权流水线。</small>
        <ol v-else>
          <li v-for="(item, i) in events.slice(0,visible)" :key="i">
            <div class="bar">
              <time>{{ date.format(item.at) }}</time>
              <strong>{{ labels[item.kind] ?? item.kind }}</strong>
              <span :class="item.status === 'SUCCEEDED' ? 'ok' : 'danger'">{{ statuses[item.status] || item.status }}</span>
              <small>{{ item.elapsedMs }} ms</small>
              <small v-if="item.revision !== current.revision">历史绑定</small>
              <RouterLink v-if="item.executionId && !running" class="text-link" :to="'/executions/' + item.executionId" @click="emit('navigate')">查看执行</RouterLink>
            </div>
            <p>{{ item.summary }}</p>
            <div v-if="item.metrics" class="bar counts">
              <span v-for="(value, key) in item.metrics" :key="key">{{ metrics[key] ?? key }} <strong>{{ value?.toLocaleString() }}</strong></span>
            </div>
          </li>
        </ol>
        <button v-if="events.length > visible" type="button" @click="visible += 20">显示更早的 20 条</button>
      </div>
    </section>
    <div v-else-if="!running" class="empty">
      <Layers :size="25" />
      <p>{{ project ? '新建环境，把开发、测试、预发布或生产范围关联到已保存的数据库连接。' : projects.length ? '请选择项目。' : '先在项目管理中添加项目，再配置数据库环境。' }}</p>
    </div>
  </div>
</template>

<style scoped>
.environment { display: grid; grid-template-columns: minmax(0, 1fr); gap: 15px; font-size: 13px; }
.bar,label,button,.empty { display: flex; align-items: center; gap: 8px; }
.bar { flex-wrap: wrap; }
.bar > *,label { min-width: 0; max-width: 100%; }
.grow { flex: 1; }
h3,p,ol { margin: 0; overflow-wrap: anywhere; }
button,select { font: inherit; font-size: 12px; background: white; color: var(--text); border-radius: 6px; padding: 7px 10px; border: 1px solid var(--line); }
select { width: min(245px, 42vw); }
button:hover:not(:disabled),button[aria-pressed=true] { color: var(--accent-dark); background: #f0effd; border-color: #d9d5f7; }
.primary,.primary:hover:not(:disabled) { color: white; border-color: transparent; background: var(--accent-dark); }
:disabled { opacity: .6; cursor: default; }
.layout { display: grid; grid-template-columns: minmax(160px, 21%) minmax(0, 1fr); gap: 18px; }
aside { display: flex; flex-direction: column; gap: 6px; max-height: 52vh; overflow: auto; }
aside button { flex: none; flex-direction: column; align-items: start; text-align: left; padding: 12px; gap: 5px; overflow-wrap: anywhere; }
.detail { display: grid; grid-template-columns: minmax(0,1fr); align-content: start; gap: 12px; overflow-wrap: anywhere; }
.facts { display: grid; grid-template-columns: auto 1fr; gap: 7px 14px; padding: 12px 15px; border-radius: 8px; background: #f6f7fb; }
small,.empty,.facts span,time { color: var(--muted); font-size: 12px; }
.empty { padding: 56px 8px; flex-direction: column; }
.ok { color: #287b66; }
.danger,[role=alert] { color: var(--danger); }
.history { border-top: 1px solid var(--line); padding-top: 14px; }
ol { list-style: none; padding: 0; overflow: auto; max-height: 32vh; }
li { border-left: 2px solid var(--line); padding: 4px 12px 12px; font-size: 12px; }
li p { margin-top: 5px; color: var(--muted); white-space: pre-wrap; }
.counts { margin-top: 8px; }
.counts span { background: #f4f5fa; color: var(--muted); border-radius: 5px; padding: 5px 8px; }
.counts strong { color: var(--text); }
@media (max-width: 740px) { .layout { grid-template-columns: minmax(0,1fr); } aside { flex-direction: row; } aside button { max-width: 215px; } }
</style>
