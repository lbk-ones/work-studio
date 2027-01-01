<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import { ArrowLeft, ArrowRight, ArrowUpRight, Crosshair, FileSearch, GitFork, RefreshCw, Square } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import type { DBObject, Request, Response } from './api'
import type { Tab } from './workspace'
import { qualified, quote } from './dialect'
import { relationId, type RelationRead } from './relations'
import { traceColumn, type LineageEdge, type LineageReport } from './columnLineage'
import { lineageLimits } from './lineageRequest'

const props = defineProps<{
  engine: string
  root: DBObject
  column?: string
  description?: Response
  reverse: boolean
  viewSources?: boolean
  load: (table: DBObject, incoming: boolean, signal: AbortSignal) => Promise<RelationRead>
  read: (request: Request, signal: AbortSignal) => Promise<Response>
  scripts: readonly Tab[]
  activeScriptId?: number
  contextFor?: (tab: Tab) => { catalog: string, schema: string }
  localOnly?: boolean
}>()
const emit = defineEmits<{ close: [], visit: [table: DBObject, locate: boolean, column?: string] }>()
const labels = { foreignKey: '外键 · 已声明', definition: '视图 · 已解析', script: '脚本 · 推断' }
const directions = { upstream: '上游', downstream: '下游' }
const modes = { all: '全部证据', ...directions, issues: '未解析' }
type Focus = { table: DBObject, column: string }
const focus = shallowRef<Focus>({ table: props.root, column: props.column || '' })
const history = shallowRef<Focus[]>([])
const columns = shallowRef<string[]>(props.description?.columns.map(c => c.name) ?? [])
const columnOptions = computed(() => {
  const current = focus.value.column
  const names = current && !columns.value.includes(current) ? [current, ...columns.value] : columns.value
  return names.map(name => ({ label: name, value: name }))
})
const report = shallowRef<LineageReport>()
const step = ref('')
const message = ref('')
const reading = ref(false)
const includeKeys = ref(true)
const includeScripts = ref(true)
const includeViews = ref(true)
const mode = ref<keyof typeof modes>('all')
const rows = computed(() => report.value?.edges.filter(edge => mode.value === 'all' || edge.direction === mode.value) ?? [])
const counts = computed(() => {
  const { edges = [], issues = [] } = report.value || {}
  const upstream = edges.filter(item => item.direction === 'upstream').length
  return { all: edges.length, upstream, downstream: edges.length - upstream, issues: issues.length }
})
const current = computed(() => qualified(props.engine, focus.value.table))
function display(edge: LineageEdge) {
  return (edge.table ? qualified(props.engine, edge.table) : '查询结果') + '.' + quote(props.engine, edge.column)
}
let pending: AbortController | undefined
let disposed = false
let refreshedRoot = false
async function inspect(target: Focus = focus.value, refresh = false) {
  if (reading.value || disposed) return
  const controller = new AbortController()
  let timedOut = false
  const timeout = setTimeout(() => { timedOut = true; controller.abort() }, 30000)
  pending = controller
  if (relationId(focus.value.table) !== relationId(target.table)) columns.value = []
  focus.value = target
  step.value = '准备字段信息'
  reading.value = true
  message.value = ''
  report.value = undefined
  mode.value = 'all'
  try {
    const isRoot = relationId(target.table) === relationId(props.root)
    if (isRoot && refresh && !props.localOnly) refreshedRoot = true
    const useDescription = isRoot && (!refreshedRoot || props.localOnly)
    const next = await traceColumn({
      engine: props.engine, root: target.table, column: target.column, description: useDescription ? props.description : undefined,
      reverse: props.reverse, viewSources: props.viewSources, load: props.load, read: props.read, localOnly: props.localOnly,
      scripts: props.scripts, activeScriptId: props.activeScriptId, contextFor: props.contextFor,
      includeKeys: includeKeys.value, includeViews: includeViews.value, includeScripts: includeScripts.value,
    }, controller.signal, value => { step.value = value })
    if (disposed || controller.signal.aborted) return
    report.value = next
    if (next.columns.length) columns.value = next.columns
    focus.value = { table: target.table, column: next.column }
    if (!next.edges.length && next.issues.length) mode.value = 'issues'
  } catch {
    if (!disposed) message.value = '读取已停止或不可用，请核对连接后重试'
  } finally {
    clearTimeout(timeout)
    pending = undefined
    reading.value = false
    if (!disposed && controller.signal.aborted) message.value = timedOut ? '读取超时，已停止本次分析' : '已停止本次分析'
  }
}
function follow(edge: LineageEdge) {
  if (!edge.table || reading.value || props.localOnly) return
  history.value = [...history.value.slice(-15), focus.value]
  void inspect({ table: edge.table, column: edge.column })
}
function back() {
  const target = history.value.at(-1)
  if (!target || reading.value) return
  history.value = history.value.slice(0, -1)
  void inspect(target)
}
function select(column: string) {
  void inspect({ table: focus.value.table, column })
}
function stop() { pending?.abort() }
function close() { stop(); emit('close') }
onMounted(() => { void inspect() })
onBeforeUnmount(() => { disposed = true; stop() })
</script>

<template>
  <Modal title="字段血缘" width="min(990px, calc(100vw - 40px))" @close="close">
    <section class="lineage">
      <div class="tools">
        <el-button v-if="history.length" class="back" :disabled="reading" @click="back"><ArrowLeft :size="14" />上一步</el-button>
        <b class="name" :title="current">{{ current }}</b>
        <el-select-v2 filterable :options="columnOptions" aria-label="选择血缘字段" :model-value="focus.column"
          :disabled="reading || !columns.length" @change="select" />
        <el-button :disabled="reading" @click="emit('visit', focus.table, false, focus.column)"><ArrowUpRight :size="14" />表结构</el-button>
        <el-button v-if="reading" class="cancel" @click="stop"><Square :size="12" />停止</el-button>
        <el-button v-else class="refresh" @click="inspect(focus, true)"><RefreshCw :size="14" />刷新</el-button>
      </div>
      <div class="tools scope">
        <el-checkbox v-if="!focus.table.type.toUpperCase().endsWith('VIEW')" v-model="includeKeys" :disabled="reading" @change="inspect()">外键</el-checkbox>
        <el-checkbox v-if="!localOnly" v-model="includeViews" :disabled="reading" @change="inspect()">视图定义</el-checkbox>
        <el-checkbox v-model="includeScripts" :disabled="reading" @change="inspect()">已打开的脚本</el-checkbox>
        <span v-if="report">{{ report.requests }} 次读取 · {{ report.viewsRead }} 个视图 · {{ report.scriptsRead }} 个脚本</span>
      </div>
      <div v-if="reading || message" class="blank" role="status">{{ reading ? step + '…' : message }}</div>
      <template v-if="report">
        <div class="tools filters">
          <el-button v-for="(label, key) in modes" :key="key" :class="key" :aria-pressed="key === mode" @click="mode = key">
            {{ label }} {{ counts[key] }}
          </el-button>
        </div>
        <div class="results" :key="mode">
          <template v-if="mode === 'issues'">
            <article v-for="(item, index) in report.issues" :key="index" class="issue">
              <span class="kind">{{ item.direction ? directions[item.direction] : '范围' }} · 未解析</span>
              <div><b>{{ item.problem }}</b>
                <small>{{ item.label }}<span v-if="item.at"> · 第 {{ item.at.line }} 行，第 {{ item.at.column }} 列</span></small>
              </div>
            </article>
          </template>
          <template v-else>
            <article v-for="(edge, index) in rows" :key="index" :class="edge.kind">
              <span class="kind">
                <ArrowLeft v-if="edge.direction === 'upstream'" :size="14" /><ArrowRight v-else :size="14" />
                {{ directions[edge.direction] }}
              </span>
              <div class="detail">
                <div class="identity"><b>{{ display(edge) }}</b><span>{{ labels[edge.kind] }}</span></div>
                <small>{{ edge.label }}<span v-if="edge.at"> · 第 {{ edge.at.line }} 行，第 {{ edge.at.column }} 列</span> · {{ edge.proof }}</small>
              </div>
              <div v-if="edge.table" class="tools links">
                <button class="follow" :disabled="localOnly" :title="localOnly ? '单连接事务期间仅分析已有字段' : '以 ' + display(edge) + ' 为中心查看一跳'" @click="follow(edge)">
                  <GitFork :size="14" />继续追踪
                </button>
                <button class="open" :aria-label="'打开字段 ' + display(edge)" title="打开字段结构"
                  @click="emit('visit', edge.table, false, edge.column)"><ArrowUpRight :size="15" /></button>
                <button class="locate" :aria-label="'定位对象 ' + display(edge)" title="在对象树中定位"
                  @click="emit('visit', edge.table, true, edge.column)"><Crosshair :size="14" /></button>
              </div>
            </article>
          </template>
          <div v-if="!counts[mode]" class="blank"><FileSearch :size="22" />
            {{ mode === 'issues' ? '本次没有未解析记录' : '本次范围内没有匹配的字段证据' }}
          </div>
        </div>
        <div v-if="report.notes.length" class="notes" role="status">{{ report.notes.join('。') }}</div>
      </template>
      <footer>
        <p>上游提供字段或被外键引用，下游使用字段或引用当前列。外键只证明约束关系，脚本只做静态分析，不执行 SQL。</p>
        <p>仅检查一跳，含同目录前 {{ lineageLimits.views }} 个普通视图和最多 {{ lineageLimits.scripts }} 个打开的脚本。未遍历其他目录、动态 SQL、存储过程或磁盘脚本。</p>
      </footer>
    </section>
  </Modal>
</template>

<style scoped>
.lineage { display: flex; flex-direction: column; gap: 10px; height: min(68vh, 660px); color: var(--text); font-size: 13px; }
.tools, .kind, .identity, button:not(.ep-button) { display: flex; align-items: center; gap: 6px; }
.tools, .identity { flex-wrap: wrap; }
button:not(.ep-button) { min-width: 0; border: 1px solid var(--line); border-radius: 6px; background: var(--surface); padding: 6px 9px; font-size: 12px; color: inherit; }
button:not(.ep-button):enabled:hover, button[aria-pressed=true] { border-color: var(--accent); color: var(--accent-dark); background: color-mix(in srgb, var(--accent) 8%, var(--surface)); }
button:not(.ep-button):disabled { opacity: .5; cursor: default; }
.ep-select { flex: 1; min-width: 140px; }
.name, .ep-select, .identity b { font-family: 'Cascadia Mono', Consolas, monospace; }
.name { max-width: 40%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.scope, small, footer, .blank { font-size: 12px; color: var(--muted); }
.scope { gap: 15px; }
.scope span { margin-left: auto; }
.scope .ep-checkbox { margin-right: 0; }
.results, .blank { flex: 1; min-height: 0; }
.results { border: 1px solid var(--line); border-radius: 9px; overflow: auto; overscroll-behavior: contain; }
.blank { display: flex; align-items: center; justify-content: center; gap: 8px; height: 100%; }
article { padding: 11px; display: grid; grid-template-columns: 56px 1fr auto; align-items: center; gap: 10px; overflow-wrap: anywhere; }
article + article { border-top: 1px solid var(--line); }
.issue { grid-template-columns: 100px 1fr; }
.kind, .identity span { color: var(--accent-dark); font-size: 12px; }
.identity span { border-radius: 4px; padding: 2px 6px; background: color-mix(in srgb, currentColor 8%, transparent); }
.script .identity span, .issue .kind { color: var(--el-color-warning-dark-2, #92601a); }
.foreignKey .identity span { color: var(--el-color-success-dark-2, #17815f); }
small { display: block; margin-top: 4px; }
.notes { max-height: 76px; overflow: auto; line-height: 1.6; padding: 5px 9px; border-left: 3px solid var(--el-color-warning); background: color-mix(in srgb, var(--el-color-warning) 9%, transparent); }
footer p { margin: 0; line-height: 1.6; }
@media (max-width: 720px) {
  article:not(.issue) { grid-template-columns: 52px minmax(0, 1fr); }
  .links { grid-column: 2; }
  .scope span { margin-left: 0; }
}
</style>
