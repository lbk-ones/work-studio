<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Events } from '@wailsio/runtime'
import { ArrowRight, ChevronLeft, ChevronRight, LoaderCircle, Play, Search, Square, TableProperties } from 'lucide-vue-next'
import { api, errorText, type DatabaseMigrationPreview, type DatabaseMigrationProgress, type DatabaseMigrationRequest, type DatabaseRowTable } from '../studio'
import { db, type Column, type Profile } from './api'
import type { CompareTarget } from './compareTarget'
import DatabaseTarget from './DatabaseTarget.vue'
import { profileEngine } from './engineTemplate'
import { importMapping } from './grid'
import { inspectMapping } from './transfer'
import { isProduction } from './production'

const props = defineProps<{ profiles: Profile[]; agents: Map<string, string>; initialProfile?: string }>()
const emit = defineEmits<{ busy: [active: boolean] }>()
const embedded = (v: Profile) => ['sqlite', 'h2'].includes(profileEngine(v))
const sources = computed(() => props.profiles.filter(p => ['mysql', 'postgresql', 'h2', 'sqlite'].includes(profileEngine(p)) &&
  !(embedded(p) && p.database?.toLowerCase() === ':memory:')))
const destinations = computed(() => sources.value.filter(p => !p.readOnly))
const source = shallowRef<CompareTarget>(), target = shallowRef<CompareTarget>()
const targetKey = ref(0), reopened = ref('')
const readingSource = ref(false), readingTarget = ref(false)
const reading = computed(() => readingSource.value || readingTarget.value)
const scopeIssue = computed(() => {
  const a = source.value, b = target.value
  if (!sources.value.length) return '请先保存 MySQL、PostgreSQL、H2 或 SQLite 连接。内存库不支持独立会话。'
  if (!destinations.value.length) return '没有可写的目标连接，请检查只读选项。'
  if (!a?.table || !b?.table) return '请选择源表和已存在的目标表。传输全部可见行，仅追加，不创建表或覆盖已有数据。'
  if (b.profile.readOnly || !destinations.value.some(p => p.id === b.profile.id)) return '目标连接只读或已变化'
  if (a.connection.sessionId === b.connection.sessionId ||
    [a,b].some(v => !v.connection.sessionId || !v.connection.readOnly || v.connection.inTransaction))
    return '请使用两条独立的只读检查连接'
  if (a.profile.id === b.profile.id && (embedded(a.profile) || a.catalog === b.catalog && a.schema === b.schema && a.table === b.table))
    return '不能在同一张表或同一个嵌入式数据库文件之间传输'
  return ''
})

const src = shallowRef<Column[]>([]), dst = shallowRef<Column[]>([])
const writable = computed(() => dst.value.filter(c => !c.generated))
const lookup = computed(() => new Map(writable.value.map(c => [c.name, c])))
const mapping = ref<string[]>([])
const mode = ref<'atomic' | 'batch'>('atomic')
const batchSize = ref(200)
const report = computed(() => inspectMapping(target.value ? profileEngine(target.value.profile) : '', dst.value, mapping.value, []))
const issue = ref('')
const preview = shallowRef<DatabaseMigrationPreview>()
const progress = shallowRef<DatabaseMigrationProgress>(), result = shallowRef<DatabaseMigrationProgress>()
const confirmed = ref(false), confirmTable = ref(''), lastTarget = ref('')
const production = computed(() => !!preview.value?.production || !!target.value && isProduction(target.value.profile))
const mappingIssue = computed(() => {
  if (!src.value.length) return ''
  if (!report.value.mapped || report.value.mapped > 512) return '请映射 1 至 512 个字段'
  if (report.value.errors.size) return '目标列重复、缺失或不可写，请调整映射'
  if (report.value.missing.length) return '未映射的目标必填列　' + report.value.missing.slice(0, 8).join('、') + (report.value.missing.length > 8 ? ' 等' : '')
  return ''
})
const filter = ref(''), targetFilter = ref(''), showSkipped = ref(false), page = ref(0)
const perPage = 12
const fields = computed(() => {
  const needle = filter.value.trim().toLowerCase()
  return src.value.map((f, i) => ({ ...f, i, dest: mapping.value[i] }))
    .filter(f => (!showSkipped.value || !f.dest) && (!needle || f.name.toLowerCase().includes(needle) || f.dest?.toLowerCase().includes(needle)))
})
const choices = computed(() => {
  const needle = targetFilter.value.trim().toLowerCase()
  return (needle ? writable.value.filter(c => c.name.toLowerCase().includes(needle)) : writable.value).slice(0, 60)
})
const previewFields = computed(() => src.value.flatMap((f,i) => mapping.value[i] ? [{ ...f, i, dest: mapping.value[i] }] : []))
const entries = computed(() => preview.value ? previewFields.value : fields.value)
const visible = computed(() => entries.value.slice(page.value * perPage, (page.value + 1) * perPage))
const pages = computed(() => Math.max(1, Math.ceil(entries.value.length / perPage)))
const number = (value: number) => value.toLocaleString()
const label = (col?: Column) => col ? col.type + (col.autoIncrement ? ' · 自增' : '') : '跳过'
const display = (s: string | null | undefined) => s == null ? 'NULL' : s === '' ? '空字符串' : s
const latest = () => progress.value
const outcome = computed(() => {
  switch (result.value?.outcome) {
    case 'committed': return '传输完成'
    case 'partial': return '已提交的批次仍保留，请核对后再重试'
    case 'rolledBack': return '本次写入已回滚'
    case 'unknown': return '提交或回滚结果不确定，请先核对目标表'
    default: return result.value?.status === 'cancelled' ? '已取消，未提交数据' : '未提交数据'
  }
})
function options(name: string) {
  const current = lookup.value.get(name)
  return current && !choices.value.includes(current) ? [current, ...choices.value] : choices.value
}
function map(by: 'name' | 'position' | 'none') {
  if (busy.value) return
  mapping.value = by === 'none' ? src.value.map(() => '') : importMapping(src.value.map(c => c.name), writable.value, by === 'position')
  showSkipped.value = false
  filter.value = targetFilter.value = ''
  page.value = 0
}
function adjust() {
  if (preview.value) page.value = 0
  preview.value = undefined
  confirmed.value = false
  confirmTable.value = ''
  issue.value = ''
}
watch([filter, showSkipped], () => { page.value = 0 })
watch(pages, n => { page.value = Math.min(page.value, n - 1) })
watch([mapping, mode, batchSize], () => { adjust(); result.value = undefined }, { deep: true, flush: 'sync' })

type Stage = 'metadata' | 'preview' | 'write'
type Job = {
  stage: Stage; version: number; left: DatabaseRowTable; right: DatabaseRowTable; stop?: Promise<unknown>
  repeat?: ReturnType<typeof setTimeout>
}
const stage = ref<Stage>(), stopping = ref(false)
const busy = computed(() => !!stage.value)
const ready = computed(() => !busy.value && !reading.value && !scopeIssue.value && !mappingIssue.value && src.value.length > 0)
const approved = computed(() => ready.value && !!preview.value?.token && confirmed.value &&
  (!production.value || confirmTable.value === target.value?.table))
let version = 0
let active: Job | undefined
let unmounted = false
const off = Events.On('database:migration', event => {
  const data = event.data as DatabaseMigrationProgress
  if (active?.stage === 'write' && data?.sessionId === active.left.sessionId) progress.value = data
})
function stop() {
  const job = active
  if (!job || job.stop) return
  stopping.value = true
  if (job.stage === 'metadata') {
    job.stop = Promise.allSettled([db.cancel(job.left.sessionId), db.cancel(job.right.sessionId)])
  } else {
    job.stop = Promise.allSettled([api.DatabaseStopTransfer(job.left.sessionId)])
    // The very first stop can arrive before reservation in the service.
    job.repeat = setTimeout(() => {
      if (active === job) job.stop = Promise.allSettled([job.stop, api.DatabaseStopTransfer(job.left.sessionId)])
    }, 200)
  }
}
function invalidate() {
  version++
  stop()
  src.value = dst.value = []
  mapping.value = []
  showSkipped.value = false
  filter.value = targetFilter.value = ''
  result.value = undefined
  adjust()
}
watch([source, target], invalidate, { flush: 'sync' })
watch([source, target, reading, scopeIssue], () => {
  if (!reading.value && !scopeIssue.value && !active && !src.value.length && !issue.value) void run('metadata')
}, { flush: 'post' })
onBeforeUnmount(() => {
  unmounted = true
  off()
  if (active) { stop(); emit('busy', false) }
})
function side(v: CompareTarget): DatabaseRowTable {
  return { sessionId: v.connection.sessionId, catalog: v.catalog, schema: v.schema, table: v.table }
}
async function describe(t: DatabaseRowTable) {
  const data = await db.run(t.sessionId, { action: 'describe', catalog: t.catalog, schema: t.schema, table: t.table, objectType: 'TABLE' })
  if (data.sessionId !== t.sessionId || !data.readOnly || data.inTransaction || data.more || data.truncated || !data.columns.length)
    throw new Error('表结构或检查会话已失效，请重新连接')
  return data.columns
}
async function run(action: Stage) {
  const a = source.value, b = target.value
  if (unmounted || active || reading.value || !a || !b || scopeIssue.value || (action === 'preview' && !ready.value) || (action === 'write' && !approved.value)) return
  const job: Job = { version, stage: action, left: side(a), right: side(b) }
  const request: DatabaseMigrationRequest = {
    source: job.left, target: job.right, sourceProfileId: a.profile.id, targetProfileId: b.profile.id,
    mapping: previewFields.value.map(f => ({ source: f.name, target: f.dest })), mode: mode.value,
    batchSize: batchSize.value, token: preview.value?.token || '', confirmed: confirmed.value, confirmTable: confirmTable.value,
  }
  active = job
  stage.value = action
  issue.value = ''
  result.value = progress.value = undefined
  emit('busy', true)
  let finished: DatabaseMigrationProgress | undefined
  try {
    if (action === 'metadata') {
      const [left, right] = await Promise.allSettled([describe(job.left), describe(job.right)])
      if (left.status === 'rejected') throw left.reason
      if (right.status === 'rejected') throw right.reason
      if (job.version !== version || job.stop || unmounted) return
      src.value = left.value
      dst.value = right.value
      mapping.value = importMapping(src.value.map(c => c.name), writable.value, false)
    } else if (action === 'preview') {
      const data = await api.DatabaseMigrationPreview(request)
      if (job.version !== version || job.stop || unmounted) return
      if (!data.token || !data.rows?.length || !data.columns?.length || data.columns.length !== previewFields.value.length ||
        data.columns.some((name, i) => name !== previewFields.value[i].dest) ||
        data.rows.some(row => !row || row.length !== data.columns!.length)) throw new Error('预览内容或字段与映射不一致，请重新读取')
      preview.value = data
      page.value = 0
    } else {
      lastTarget.value = preview.value!.targetName
      finished = await api.DatabaseMigrate(request)
      if (finished?.sessionId !== job.left.sessionId) throw new Error('未收到匹配的传输结果')
    }
  } catch (error) {
    if (action === 'write') {
      finished = { sessionId: job.left.sessionId, rows: latest()?.rows ?? 0, committed: latest()?.committed ?? 0,
        targetClosed: embedded(b.profile), status: 'failed', outcome: 'unknown', message: errorText(error), stage: '', elapsedMs: 0 }
    } else if (!unmounted && job.version === version && !job.stop) issue.value = errorText(error)
  } finally {
    clearTimeout(job.repeat)
    if (job.stop) await job.stop
    active = undefined
    if (unmounted) {
      // Child pickers may have tried to close while the Go transfer still
      // owned their sessions. Retry only our own retired inspection IDs.
      await Promise.allSettled([db.close(job.left.sessionId), db.close(job.right.sessionId)])
      return
    }
    stage.value = undefined
    stopping.value = false
    if (finished) {
      adjust()
      if (finished.targetClosed && target.value?.connection.sessionId === job.right.sessionId) {
        reopened.value = b.profile.id
        target.value = undefined
        targetKey.value++
      }
      // A stop during the final commit can still produce a committed result.
      result.value = finished
    } else if (job.stop && job.version === version) issue.value = '已取消读取，未写入数据'
    if (job.version !== version && !scopeIssue.value && !reading.value && !finished) void run('metadata')
    else emit('busy', false)
  }
}
</script>

<template>
  <section class="migration" aria-label="跨连接传输">
    <div class="sides">
      <DatabaseTarget v-model="source" label="源端" :profiles="sources" :agents="agents" :initial-profile="initialProfile"
        :disabled="busy" @reading="readingSource = $event" />
      <ArrowRight :size="17" />
      <DatabaseTarget v-model="target" :key="targetKey" label="目标端" :profiles="destinations" :agents="agents" :initial-profile="reopened"
        :disabled="busy" @reading="readingTarget = $event" />
    </div>
    <div v-if="result" :class="['notice', result.status === 'completed' ? 'success' : 'warning']" role="status">
      <b>{{ outcome }}</b> · {{ lastTarget }} · 已处理 {{ number(result.rows) }} 行 · 已确认提交 {{ number(result.committed) }} 行 · {{ (result.elapsedMs / 1000).toFixed(1) }} 秒
      <p v-if="result.message">{{ result.message }}</p>
      <p v-if="result.targetClosed">目标文件的检查连接已释放。再次传输前请重新连接并选择目标表。</p>
    </div>
    <div v-if="scopeIssue && !result" class="hint">
      <TableProperties :size="22" />
      <b>{{ scopeIssue }}</b>
      <p>支持 MySQL、PostgreSQL、H2、SQLite，可以跨本机和 Agent。只读连接仅可用作源端，内存库不在列表内。</p>
    </div>
    <template v-else-if="!scopeIssue">
      <div v-if="!src.length && !busy && !reading">
        <button @click="run('metadata')">重新读取字段</button>
      </div>
      <template v-if="src.length">
        <div class="bar">
          <b>{{ preview ? '目标数据预览' : '列映射' }}</b>
          <span>已映射 {{ report.mapped }} / {{ src.length }}</span>
          <span v-if="!preview">跳过 {{ report.skipped }}</span>
          <label class="right">每批
            <select v-model="batchSize" aria-label="传输批次行数" :disabled="busy">
              <option v-for="n in [1, 10, 50, 100, 200, 500]" :value="n" :key="n">{{ n }} 行</option>
            </select>
          </label>
          <select v-model="mode" aria-label="传输事务模式" :disabled="busy">
            <option value="atomic">整次提交</option>
            <option value="batch">逐批提交</option>
          </select>
          <button v-if="!preview" :disabled="!ready" class="run" @click="run('preview')">校验并预览</button>
          <button v-else :disabled="busy" @click="adjust">调整映射</button>
        </div>
        <p :class="{ caution: mode === 'batch' }">
          {{ mode === 'batch' ? '逐批单独提交，失败或取消后之前的批次仍会保留。重试前请先核对目标数据。' :
            '使用独立事务，传输结束后统一提交。失败或取消时尝试回滚，原编辑器事务保持不变。' }}
          每批还受参数数量和数据大小限制。
        </p>
        <div class="bar">
          <template v-if="!preview">
            <el-input v-model="filter" :prefix-icon="Search" size="small" clearable placeholder="搜索源列或目标列" aria-label="搜索传输字段" />
            <button :aria-pressed="showSkipped" @click="showSkipped = !showSkipped">仅看跳过</button>
            <button :disabled="busy" @click="map('name')">按名称</button>
            <button :disabled="busy" @click="map('position')">按顺序</button>
            <button :disabled="busy" @click="map('none')">全部跳过</button>
          </template>
          <span v-else>已校验前 {{ preview.rows?.length }} 行{{ preview.more ? '，后续数据在传输中逐行校验' : '' }}{{ preview.clipped ? '。长字段仅显示开头' : '' }}。</span>
          <span class="bar right" v-if="pages > 1">
            <button aria-label="上一页传输字段" :disabled="!page" @click="page--"><ChevronLeft :size="13" /></button>
            {{ page + 1 }} / {{ pages }}
            <button aria-label="下一页传输字段" :disabled="page + 1 >= pages" @click="page++"><ChevronRight :size="13" /></button>
          </span>
        </div>
        <div class="scroll" :key="page + (preview ? 'sample' : 'map')">
          <table v-if="!preview">
            <thead><tr><th>源字段</th><th>源类型</th><th>目标字段</th><th>目标类型</th></tr></thead>
            <tbody>
              <tr v-for="f in visible" :key="f.name" :class="{ skipped: !f.dest }">
                <td :title="f.name">{{ f.name }}</td><td>{{ f.type }}</td>
                <td>
                  <el-select :model-value="f.dest || undefined" :aria-label="'传输映射 ' + f.name" :disabled="busy" size="small"
                    clearable filterable placeholder="跳过" :filter-method="s => targetFilter = s" @visible-change="v => { if (!v) targetFilter = '' }"
                    @update:model-value="v => { mapping[f.i] = v || ''; targetFilter = '' }">
                    <el-option v-for="item in options(f.dest)" :key="item.name" :label="item.name" :value="item.name"
                      :disabled="report.used.has(item.name) && report.used.get(item.name) !== f.i" />
                    <template v-if="writable.length > 60" #footer><small>每次最多显示 60 列，输入列名继续筛选</small></template>
                  </el-select>
                </td>
                <td :class="{ danger: report.errors.has(f.i) }">{{ report.errors.get(f.i) || label(lookup.get(f.dest)) }}</td>
              </tr>
              <tr v-if="!visible.length"><td colspan="4">没有匹配的字段</td></tr>
            </tbody>
          </table>
          <table v-else class="sample">
            <thead><tr><th>源字段 → 目标字段</th><th v-for="(_, i) in preview.rows" :key="i">第 {{ i + 1 }} 行</th></tr></thead>
            <tbody>
              <tr v-for="(f, index) in visible" :key="f.name">
                <td>{{ f.name }} → {{ f.dest }}</td>
                <td v-for="(row, i) in preview.rows" :key="i" :class="{ absent: !row?.[page * perPage + index] }">{{ display(row?.[page * perPage + index]) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
        <p v-if="mappingIssue" class="caution">{{ mappingIssue }}</p>
        <p v-if="!preview">只传输已映射的列，未映射的目标列由数据库填入默认值或 NULL。出现主键冲突时停止。</p>
        <template v-if="preview">
          <div :class="['notice', production ? 'warning' : 'confirm']">
            <p><b v-if="production" class="danger">生产环境 · </b>目标 {{ preview.targetName }} · {{ preview.columns?.length }} 列 · 每批最多 {{ preview.batchSize }} 行</p>
            <p v-for="note in preview.warnings" :key="note">{{ note }}</p>
            <p>只读预览不锁定整张表。执行时会重新读取全部可见数据，预览有效期 10 分钟。</p>
            <div class="bar controls">
              <el-checkbox v-model="confirmed" :disabled="busy">我已核对目标表和事务模式，确认追加全部可见行</el-checkbox>
              <el-input v-if="production" v-model="confirmTable" aria-label="生产传输确认表名" :placeholder="'输入 ' + target?.table + ' 确认'"
                :disabled="busy" size="small" autocomplete="off" />
              <button :disabled="!approved" class="run right" @click="run('write')"><Play :size="13" />开始传输</button>
            </div>
          </div>
        </template>
      </template>
    </template>
    <p v-if="issue" role="alert" class="danger">{{ issue }}</p>
    <div v-if="busy" class="bar progress" role="status">
      <LoaderCircle class="spin" :size="14" />
      <b>{{ stage === 'metadata' ? '读取字段' : stage === 'preview' ? '校验并读取样本' : progress?.stage || '准备传输' }}</b>
      <span v-if="progress">已处理 {{ number(progress.rows) }} 行 · 已确认提交 {{ number(progress.committed) }} 行 · {{ (progress.elapsedMs / 1000).toFixed(1) }} 秒</span>
      <button :disabled="stopping" class="danger right" aria-label="取消传输" @click="stop"><Square :size="12" />{{ stopping ? '等待确认结果…' : '取消' }}</button>
    </div>
  </section>
</template>

<style scoped>
.migration { display: flex; flex-direction: column; gap: 10px; overflow: auto; font-size: 12px; color: var(--muted); }
.migration > * { flex: none; }
.bar, .sides, button, label, .hint { display: flex; align-items: center; gap: 8px; }
.sides { flex-wrap: wrap; align-items: stretch; }
.sides > svg { align-self: center; }
.bar { flex-wrap: wrap; }
.bar b { color: var(--text); }
.bar .ep-input { width: min(225px, 100%); }
.right { margin-left: auto; }
p { margin: 0; overflow-wrap: anywhere; white-space: pre-wrap; line-height: 1.6; }
button, select { padding: 6px 9px; font: inherit; color: var(--text); border: 1px solid var(--line); border-radius: 6px; background: var(--surface); cursor: pointer; }
button:hover:not(:disabled), button[aria-pressed=true] { color: var(--accent-dark); background: #f1efff; }
button:disabled, select:disabled { cursor: default; opacity: .5; }
.run { color: white; border-color: var(--accent); background: var(--accent); }
.run:hover:not(:disabled) { color: white; background: var(--accent-dark); }
.hint { flex-direction: column; padding: 24px 12px; line-height: 1.6; text-align: center; }
.scroll { border: 1px solid var(--line); border-radius: 7px; max-height: clamp(160px, 29dvh, 330px); overflow: auto; }
table { table-layout: fixed; width: 100%; border-spacing: 0; min-width: 550px; }
td, th { text-align: left; border-bottom: 1px solid var(--line); padding: 6px 10px; overflow-wrap: anywhere; }
td { color: var(--text); user-select: text; }
th { position: sticky; top: 0; background: var(--canvas); z-index: 1; }
.sample { min-width: 810px; }
.sample td { font: 12px/1.6 Consolas, monospace; vertical-align: top; white-space: pre-wrap; }
.skipped td, .absent { color: var(--muted); }
.absent { font-style: italic; }
.notice, .progress { padding: 11px; border-radius: 8px; overflow-wrap: anywhere; line-height: 1.65; }
.success { background: #edf9f2; color: #13734c; }
.confirm { background: var(--canvas); }
.warning { background: #fff6e6; }
.warning, .caution { color: #88551c; }
.danger { color: #ab2340; }
.controls { margin-top: 7px; }
.controls :deep(.ep-checkbox) { max-width: 100%; white-space: normal; height: auto; }
.controls :deep(.ep-checkbox__label) { line-height: 1.5; font-size: 12px; }
.progress { position: sticky; bottom: 0; background: #f2f1ff; color: var(--accent-dark); z-index: 2; }
.spin { animation: rotate 1s linear infinite; }
@keyframes rotate { to { transform: rotate(360deg); } }
</style>
