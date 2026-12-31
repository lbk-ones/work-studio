<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Events } from '@wailsio/runtime'
import { Copy, Download, Filter, KeyRound, LoaderCircle, Play, Square, X } from 'lucide-vue-next'
import { api, copyText, errorText, useStudio, type DatabaseRowComparisonResult, type DatabaseRowFilter, type DatabaseRowTable } from '../studio'
import { db, type Column, type Response } from './api'
import type { CompareTarget } from './compareTarget'
import { isProduction } from './production'

const props = defineProps<{ source: CompareTarget; target: CompareTarget }>()
const emit = defineEmits<{ busy: [active: boolean] }>()
const store = useStudio()
const operators = ['=', '<>', '>=', '>', '<=', '<']
const counts = [10000, 50000, 100000, 500000, 1000000]
const format = (n: number) => n.toLocaleString()
const targetName = computed(() => [props.target.profile.name, props.target.catalog, props.target.schema, props.target.table].filter(Boolean).join(' / '))
const production = computed(() => isProduction(props.target.profile))
const invalid = computed(() => {
  const { source, target } = props
  if (!source.table || !target.table || !source.connection.sessionId || !target.connection.sessionId) return '请选择源表和目标表'
  if (source.profile.engine !== target.profile.engine || !['mysql', 'postgresql', 'h2'].includes(source.profile.engine))
    return '数据对比仅支持同一引擎的 MySQL、PostgreSQL 或 H2 数据表'
  if (source.connection.sessionId === target.connection.sessionId || [source, target].some(s => !s.connection.readOnly || s.connection.inTransaction))
    return '需要两个独立且没有活动事务的只读检查连接'
  return ''
})

type Job = {
  mode: 'metadata' | 'compare'; version: number; source: DatabaseRowTable; target: DatabaseRowTable
  stop?: Promise<unknown>
}
type Progress = Pick<DatabaseRowComparisonResult, 'sourceRows' | 'targetRows' | 'elapsedMs'> &
  { sessionId: string; stage: string; differences: number }

let version = 0
let job: Job | undefined
let disposed = false
const mode = ref<Job['mode']>()
const stopping = ref(false)
const progress = shallowRef<Progress>()
const result = shallowRef<DatabaseRowComparisonResult>()
const columns = shallowRef<Column[]>([])
const presets = shallowRef<{ label: string; names: string[] }[]>([])
const keys = ref<string[]>([])
const filters = ref<DatabaseRowFilter[]>([])
const limit = ref(100000)
const issue = ref(''), status = ref('')
const view = ref<'rows' | 'writes' | 'deletes'>('rows')
const kind = ref('')
const selected = ref(0)
const kinds: Record<string, string> = { source: '仅源表', different: '值不同', target: '仅目标表' }
const preset = computed(() => presets.value.findIndex(p => p.names.length === keys.value.length && p.names.every((name, i) => keys.value[i] === name)))
const samples = computed(() => (result.value?.preview ?? []).filter(r => !kind.value || r.kind === kind.value))
const current = computed(() => samples.value[selected.value])
const sql = computed(() => view.value === 'writes' ? result.value?.sql : view.value === 'deletes' ? result.value?.deletes : '')
const ready = computed(() => !invalid.value && !mode.value && keys.value.length > 0 && filters.value.every(f => f.value.length > 0))
watch(kind, () => { selected.value = 0 })
watch(keys, names => { filters.value = filters.value.filter(f => names.includes(f.column)) })
watch([keys, filters, limit], clearResult, { deep: true, flush: 'sync' })

function clearResult() {
  result.value = undefined
  progress.value = undefined
  kind.value = status.value = issue.value = ''
  selected.value = 0
  view.value = 'rows'
}
function table(side: CompareTarget): DatabaseRowTable {
  return { sessionId: side.connection.sessionId, catalog: side.catalog, schema: side.schema, table: side.table }
}
function identity(side: CompareTarget) {
  return [side.profile.id, side.profile.engine, side.profile.driverId, side.connection.sessionId,
    side.connection.readOnly, side.connection.inTransaction, side.catalog, side.schema, side.table]
}
function reset() {
  const expected = ++version
  if (job) stop()
  columns.value = []
  presets.value = []
  keys.value = []
  filters.value = []
  clearResult()
  // Parent selectors may replace both tables in a single Vue update.
  queueMicrotask(() => {
    if (!disposed && expected === version && !invalid.value && !job) void run('metadata')
  })
}
const off = Events.On('database:compare-rows', event => {
  const data = event.data as Progress
  if (job?.mode !== 'compare' || data?.sessionId !== job.source.sessionId) return
  if (job.stop) {
    // A very early Stop may have reached the service before it reserved the
    // sessions. Repeat when the backend acknowledges the first stage.
    if (!progress.value) job.stop = Promise.allSettled([job.stop, api.DatabaseStopTransfer(job.source.sessionId)])
  }
  progress.value = data
})
watch(() => [...identity(props.source), ...identity(props.target)], reset, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => {
  disposed = true
  off()
  if (job) { stop(); emit('busy', false) }
})
function stop() {
  if (!job || job.stop) return
  stopping.value = true
  job.stop = job.mode === 'compare'
    ? Promise.allSettled([api.DatabaseStopTransfer(job.source.sessionId)])
    : Promise.allSettled([db.cancel(job.source.sessionId), db.cancel(job.target.sessionId)])
}
async function describe(side: DatabaseRowTable) {
  const data = await db.run(side.sessionId, { action: 'describe', table: side.table, schema: side.schema, catalog: side.catalog, objectType: 'TABLE' })
  if (!data.readOnly || data.inTransaction || data.truncated || data.more || !data.columns.length || data.sessionId !== side.sessionId)
    throw new Error('检查连接或表结构已失效，请重新选择表')
  return data
}
function setColumns(source: Response, target: Response) {
  const names = new Set(target.columns.map(field => field.name))
  if (source.columns.length !== names.size || source.columns.some(field => !names.has(field.name)))
    throw new Error('两张表的字段不一致，请先对比表结构')
  columns.value = source.columns
  const options: typeof presets.value = []
  const primary = source.columns.filter(field => field.primaryKey).map(field => field.name)
  if (primary.length && primary.length <= 32) options.push({ label: '源表主键', names: primary })
  for (const index of source.indexes) {
    if (!index.unique || !index.columns.length || index.columns.length > 32 || !index.columns.every(name => names.has(name))) continue
    if (!options.some(o => o.names.length === index.columns.length && o.names.every(name => index.columns.includes(name))))
      options.push({ label: '唯一索引 · ' + index.name, names: index.columns })
  }
  presets.value = options
  keys.value = options[0]?.names.slice() ?? []
}
async function run(type: Job['mode']) {
  if (disposed || job || invalid.value || (type === 'compare' && !ready.value)) return
  clearResult()
  const work: Job = { mode: type, version, source: table(props.source), target: table(props.target) }
  job = work
  mode.value = type
  emit('busy', true)
  try {
    if (type === 'metadata') {
      const [left, right] = await Promise.allSettled([describe(work.source), describe(work.target)])
      if (left.status === 'rejected') throw left.reason
      if (right.status === 'rejected') throw right.reason
      if (!disposed && work.version === version && !work.stop) setColumns(left.value, right.value)
    } else {
      const data = await api.DatabaseCompareRows({
        source: work.source, target: work.target, keys: keys.value.slice(),
        filters: filters.value.map(f => ({ ...f })), limit: limit.value,
      })
      if (!disposed && work.version === version && !work.stop) result.value = data
    }
  } catch (error) {
    if (!disposed && work.version === version && !work.stop) issue.value = errorText(error)
  } finally {
    if (work.stop) await work.stop
    job = undefined
    if (!disposed) {
      mode.value = undefined
      stopping.value = false
      if (work.version !== version && !invalid.value) void run('metadata')
      else {
        if (work.stop && work.version === version) status.value = '已停止，未保留部分结果'
        emit('busy', false)
      }
    }
  }
}
function pickPreset(event: Event) {
  const choice = presets.value[Number((event.target as HTMLSelectElement).value)]
  if (choice) keys.value = choice.names.slice()
}
function addKey(event: Event) {
  const select = event.target as HTMLSelectElement
  if (select.value && !keys.value.includes(select.value)) keys.value = [...keys.value, select.value]
  select.value = ''
}
function addFilter() {
  if (keys.value.length && filters.value.length < 12) filters.value.push({ column: keys.value[0], operator: '=', value: '' })
}
async function exportSQL(save: boolean) {
  if (!sql.value) return
  const script = sql.value
  try {
    if (save) {
      const suffix = view.value === 'deletes' ? '-delete-review.sql' : '-sync-review.sql'
      const name = await api.DatabaseSaveScript({ name: props.target.table + suffix, sql: script })
      if (name) store.tell('已保存 ' + name)
    } else { await copyText(script); store.tell('已复制审核脚本') }
  } catch (error) { store.tell(errorText(error)) }
}
</script>

<template>
  <section class="data-compare" aria-label="数据对比">
    <p v-if="invalid" class="hint">{{ invalid }}</p>
    <template v-else>
      <div v-if="columns.length" class="bar">
        <KeyRound :size="14" /><b>比较键</b>
        <select class="preset" aria-label="选用主键或唯一索引" :value="preset" :disabled="!!mode" @change="pickPreset">
          <option :value="-1" disabled>自定义唯一键</option>
          <option v-for="(p, i) in presets" :key="i" :value="i">{{ p.label }}</option>
        </select>
        <select class="preset" aria-label="添加键字段" :disabled="!!mode || keys.length >= 32 || keys.length === columns.length" @change="addKey">
          <option value="">添加键字段…</option>
          <option v-for="f in columns" :key="f.name" :value="f.name" :disabled="keys.includes(f.name)">{{ f.name }} · {{ f.type }}</option>
        </select>
        <button :disabled="!!mode || !keys.length || filters.length >= 12" @click="addFilter"><Filter :size="13" />添加筛选</button>
        <label class="right">每表上限
          <select v-model="limit" aria-label="单表行数上限" :disabled="!!mode">
            <option v-for="n in counts" :key="n" :value="n">{{ format(n) }} 行</option>
          </select>
        </label>
        <button v-if="!mode" class="run" aria-label="开始数据对比" :disabled="!ready" @click="run('compare')">
          <Play :size="13" />{{ result ? '重新对比' : '开始对比' }}
        </button>
      </div>
      <div v-if="columns.length" class="bar keys">
        <button v-for="name in keys" :key="name" :disabled="!!mode" :aria-label="'移除键字段 ' + name" :title="name" @click="keys = keys.filter(k => k !== name)">
          <span>{{ name }}</span><X :size="12" />
        </button>
        <span v-if="!keys.length">请添加一个或多个字段组成唯一键</span>
        <span v-else>按所列顺序匹配。键不能为空或重复，文本区分大小写。</span>
      </div>
      <div v-if="filters.length" class="filters">
        <div v-for="(f, i) in filters" :key="i" class="bar">
          <span>{{ i === 0 ? '双方' : '并且' }}</span>
          <select v-model="f.column" :aria-label="'筛选字段 ' + (i + 1)" :disabled="!!mode">
            <option v-for="k in keys" :key="k" :value="k">{{ k }}</option>
          </select>
          <select v-model="f.operator" :aria-label="'筛选运算符 ' + (i + 1)" :disabled="!!mode">
            <option v-for="op in operators" :key="op" :value="op">{{ op }}</option>
          </select>
          <input v-model="f.value" :aria-label="'筛选值 ' + (i + 1)" placeholder="输入精确值" :disabled="!!mode" maxlength="4096" autocomplete="off" />
          <button :aria-label="'移除筛选 ' + (i + 1)" :disabled="!!mode" @click="filters.splice(i, 1)"><X :size="13" /></button>
        </div>
      </div>
      <div v-if="mode" class="bar progress" role="status">
        <LoaderCircle class="spin" :size="15" />
        <b>{{ mode === 'metadata' ? '读取表结构' : progress?.stage || '正在对比' }}</b>
        <span v-if="progress">源端 {{ format(progress.sourceRows) }} 行 · 目标端 {{ format(progress.targetRows) }} 行 · 差异 {{ format(progress.differences) }} 行 · {{ (progress.elapsedMs / 1000).toFixed(1) }} 秒</span>
        <button class="danger" aria-label="取消数据对比" :disabled="stopping" @click="stop"><Square :size="13" />{{ stopping ? '正在取消…' : '取消' }}</button>
      </div>
      <p v-if="issue" class="danger" role="alert">{{ issue }}</p>
      <p v-if="status" role="status">{{ status }}</p>
      <div v-if="!mode && !columns.length"><button @click="run('metadata')">重新读取字段</button></div>
      <div v-else-if="!mode && !result && !issue" class="hint">
        <b>只读核对两端可见数据</b>
        <p>同名字段逐项比较。大表建议按键筛选，任一端超出上限即停止。</p>
        <p>两端分别读取，期间发生的写入可能影响结果。同步 SQL 仅供审核。</p>
      </div>
      <template v-if="result">
        <div class="bar summary" role="status">
          <b>相同 {{ format(result.equal) }} 行</b>
          <span class="different">值不同 {{ format(result.different) }}</span>
          <span class="source">仅源表 {{ format(result.sourceOnly) }}</span>
          <span class="target">仅目标表 {{ format(result.targetOnly) }}</span>
          <span class="right">源端 {{ format(result.sourceRows) }} 行 · 目标端 {{ format(result.targetRows) }} 行 · {{ (result.elapsedMs / 1000).toFixed(2) }} 秒</span>
        </div>
        <template v-if="result.sourceOnly + result.different + result.targetOnly">
          <div class="bar">
            <button :aria-pressed="view === 'rows'" @click="view = 'rows'">差异样本</button>
            <button v-if="result.sql" :aria-pressed="view === 'writes'" @click="view = 'writes'">新增与更新 SQL</button>
            <button v-if="result.deletes" class="danger" :aria-pressed="view === 'deletes'" @click="view = 'deletes'">单独审核删除 SQL</button>
            <select v-if="view === 'rows'" class="right" v-model="kind" aria-label="样本类型">
              <option value="">全部样本</option>
              <option v-for="(label, key) in kinds" :key="key" :value="key">{{ label }}</option>
            </select>
            <template v-if="sql">
              <button class="right" @click="exportSQL(false)"><Copy :size="13" />复制 SQL</button>
              <button @click="exportSQL(true)"><Download :size="13" />另存 SQL</button>
            </template>
          </div>
          <p v-if="result.sqlDisabled" class="caution">{{ result.sqlDisabled }}</p>
          <template v-if="view === 'rows'">
            <div class="results" v-if="current">
              <div class="items">
                <button v-for="(item, i) in samples" :key="i" :aria-pressed="selected === i" :title="item.key" @click="selected = i">
                  <span>{{ item.key }}</span><small :class="item.kind">{{ kinds[item.kind] }}</small>
                </button>
              </div>
              <div class="detail">
                <b>{{ current.key }}</b>
                <table>
                  <thead><tr><th>字段</th><th>源表</th><th>目标表</th></tr></thead>
                  <tbody>
                    <tr v-for="f in current.fields" :key="f.column">
                      <td>{{ f.column }} <small v-if="f.clipped">节选</small></td>
                      <td><em v-if="current.kind === 'target'">—</em><em v-else-if="f.source === null">NULL</em><em v-else-if="f.source === ''">空字符串</em><template v-else>{{ f.source }}</template></td>
                      <td><em v-if="current.kind === 'source'">—</em><em v-else-if="f.target === null">NULL</em><em v-else-if="f.target === ''">空字符串</em><template v-else>{{ f.target }}</template></td>
                    </tr>
                  </tbody>
                </table>
                <p v-if="current.omitted">另有 {{ current.omitted }} 个字段未预览</p>
              </div>
            </div>
            <p v-else class="hint">此类型没有样本</p>
            <p>每类最多预览 40 行，每行最多 24 个字段，长值仅展示开头。统计覆盖本次筛选的全部可见行。</p>
          </template>
          <template v-else-if="sql">
            <p class="caution"><b v-if="production" class="danger">生产环境 · </b>目标 {{ targetName }}。只生成 SQL，请在事务中逐条审核，影响行数不为 1 时回滚并重新对比。</p>
            <p v-if="view === 'deletes'" class="danger">将删除仅在目标表范围内可见的 {{ format(result.targetOnly) }} 行。请先检查两端权限、并发写入和级联影响。</p>
            <textarea readonly wrap="off" spellcheck="false" :value="sql" aria-label="待审核 SQL" />
          </template>
        </template>
        <p v-else class="hint">所选范围内两端可见数据一致。</p>
      </template>
    </template>
  </section>
</template>

<style scoped>
.data-compare { display: flex; flex-direction: column; gap: 10px; font-size: 12px; color: var(--muted); min-width: 0; }
.data-compare > * { flex: none; }
.bar, button, label { display: flex; align-items: center; gap: 7px; }
.bar { flex-wrap: wrap; }
.bar > b, .detail > b { color: var(--text); }
button, input, select, textarea { color: var(--text); background: var(--surface); font: inherit; border: 1px solid var(--line); border-radius: 6px; padding: 6px 9px; min-width: 0; }
button, select { cursor: pointer; }
button:disabled, select:disabled, input:disabled { cursor: default; opacity: .55; }
button:hover:not(:disabled), button[aria-pressed=true] { background: #f1efff; border-color: #cdc6f8; color: var(--accent-dark); }
.run { background: var(--accent); border-color: var(--accent); color: white; }
.run:hover:not(:disabled) { background: var(--accent-dark); color: white; }
.preset { max-width: 180px; }
.keys button { background: #f3f2ff; color: var(--accent-dark); padding: 4px 7px; max-width: 200px; }
.keys button span, .items button span { text-overflow: ellipsis; white-space: nowrap; overflow: hidden; }
.keys button svg { flex-shrink: 0; }
.right { margin-left: auto; }
.filters { display: grid; gap: 7px; border-radius: 7px; padding: 9px; background: var(--canvas); max-height: 150px; overflow: auto; }
.filters select { max-width: 190px; }
.filters input { flex: 1; }
p { margin: 0; overflow-wrap: anywhere; line-height: 1.6; }
.hint, .progress { text-align: center; padding: 22px 10px; line-height: 1.65; }
.progress { justify-content: center; }
.spin { animation: rotate 1s linear infinite; }
@keyframes rotate { to { transform: rotate(360deg); } }
.summary { background: var(--canvas); border-radius: 7px; padding: 10px; gap: 7px 14px; font-variant-numeric: tabular-nums; }
.different, .caution { color: #83571e; }
.source { color: #167052; }
.danger, .target, .danger[aria-pressed=true] { color: #ad2c45; }
.danger[aria-pressed=true] { background: #fff0f2; border-color: #f5ced8; }
.results { display: grid; grid-template-columns: minmax(230px, 30%) minmax(0, 1fr); gap: 10px; height: clamp(220px, 32dvh, 410px); }
.items, .detail { min-width: 0; overflow: auto; border: 1px solid var(--line); border-radius: 7px; }
.items button { text-align: left; width: 100%; border: 0; border-bottom: 1px solid var(--line); border-radius: 0; padding: 10px; }
.items button[aria-pressed=true] { box-shadow: inset 3px 0 var(--accent); }
.items small { flex-shrink: 0; margin-left: auto; font-size: 11px; }
.detail { padding: 12px; overflow-wrap: anywhere; user-select: text; }
table { border-collapse: collapse; table-layout: fixed; width: 100%; margin-top: 12px; }
th, td { text-align: left; vertical-align: top; padding: 8px; border-bottom: 1px solid var(--line); }
th { position: sticky; top: -12px; background: var(--canvas); }
th:first-child { width: 23%; }
td { font: 12px/1.5 Consolas, monospace; color: var(--text); white-space: pre-wrap; }
td em, td small { color: var(--muted); }
textarea { resize: vertical; font: 12px/1.6 Consolas, monospace; width: 100%; box-sizing: border-box; min-height: 130px; height: clamp(220px, 32dvh, 410px); background: var(--canvas); }
@media (max-width: 760px) {
  .results { grid-template-columns: minmax(0, 1fr); height: auto; }
  .items { max-height: 140px; }
  .detail { max-height: 260px; }
}
</style>
