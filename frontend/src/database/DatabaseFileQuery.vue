<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import { ChevronLeft, ChevronRight, Download, FileSearch, FolderOpen, LoaderCircle, Search, ShieldCheck, Square, X } from 'lucide-vue-next'
import { api, errorText } from '../studio'
import { db, localDatabaseID, type Driver } from './api'
import type { DatabaseFileFilter, DatabaseQueryFile, DatabaseQueryPage } from '../../bindings/work-studio/internal/studio/models'

const emit = defineEmits<{ busy: [active: boolean] }>()
const blank = (): DatabaseFileFilter => ({
  header: true, text: false, field: '', operator: 'contains', value: '', order: '', descending: false, group: '', offset: 0,
})
const driver = shallowRef<Driver>()
const file = shallowRef<DatabaseQueryFile>()
const result = shallowRef<DatabaseQueryPage>()
const fields = shallowRef<string[]>([])
const draft = ref(blank())
const applied = shallowRef<DatabaseFileFilter>()
const previous = ref<number[]>([])
const selected = shallowRef<{ value: string | null; title: string }>()
const issue = ref(''), busy = ref(''), transfer = ref(''), stopping = ref(false)
const columnOffset = ref(0), grid = ref<HTMLElement>()
const delimited = computed(() => file.value && ['csv','tsv'].includes(file.value.kind))
const pending = computed(() => !!applied.value && Object.entries(applied.value).some(([key, value]) =>
  key !== 'offset' && draft.value[key as keyof DatabaseFileFilter] !== value))
const offset = computed(() => applied.value?.offset || 0)
const count = computed(() => result.value?.rows?.length || 0)
const width = computed(() => result.value?.columns?.length || 0)
const columns = computed(() => result.value?.columns?.slice(columnOffset.value, columnOffset.value + 24) || [])
const formatSize = (bytes: number) => bytes < 1024 ? bytes + ' B' :
  bytes < 1048576 ? (bytes / 1024).toFixed(1) + ' KiB' : (bytes / 1048576).toFixed(1) + ' MiB'
const show = (value: string | null | undefined) => value == null ? 'NULL' : value.length > 180 ? value.slice(0, 180) + '…' : value
let disposed = false, abort: (() => void | Promise<void>) | undefined
let cancelling: Promise<void> | undefined

async function task(label: string, run: () => Promise<void>) {
  if (busy.value || disposed) return
  issue.value = transfer.value = ''
  busy.value = label
  emit('busy', true)
  try { await run() }
  catch (e) {
    if (!disposed) issue.value = stopping.value ? '已停止查询或下载。' : errorText(e)
  } finally {
    // Cancellation uses the same file token as a later page request.
    // Keep the controls locked until both IPC calls have finished.
    if (cancelling) await cancelling
    cancelling = undefined
    if (!disposed && stopping.value && !issue.value && label === '查询中') issue.value = '已停止查询。'
    stopping.value = false
    abort = undefined
    busy.value = ''
    if (!disposed) emit('busy', false)
  }
}
async function drivers() {
  const { drivers: available } = await db.drivers(localDatabaseID)
  const installed = available.filter(d => d.engine === 'duckdb' && d.kind === 'native')
  driver.value = installed.find(d => d.installed) || installed[0]
  if (!driver.value) throw new Error('未找到内置 DuckDB JDBC 驱动。')
}
function install() {
  const d = driver.value
  if (!d || d.installed) return
  void task('下载并校验驱动', async () => {
    const off = db.onProgress(p => {
      if (p.agentId === localDatabaseID && p.driverId === d.id) transfer.value = formatSize(p.done) + ' / ' + formatSize(p.total)
    })
    try {
      const operation = db.install(localDatabaseID, d.id)
      abort = () => operation.cancel()
      await operation
      if (!disposed) await drivers()
    } finally { off() }
  })
}
function clearResult() {
  result.value = selected.value = applied.value = undefined
  fields.value = []
  previous.value = []
  columnOffset.value = 0
  draft.value = blank()
}
function reset() {
  const { text, header } = draft.value
  draft.value = { ...blank(), text, header }
}
async function release() {
  const prior = file.value
  file.value = undefined
  clearResult()
  if (prior) await api.DatabaseReleaseQueryFile(prior.token)
}
function choose() {
  const d = driver.value
  if (!d?.installed) return
  void task('选择本机文件', async () => {
    const picked = await api.DatabasePickQueryFile(d.id)
    if (!picked) return
    try { await release() }
    finally {
      if (disposed) await api.DatabaseReleaseQueryFile(picked.token)
      else file.value = picked
    }
  })
}
function page(direction: -1 | 0 | 1) {
  const target = file.value
  if (!target || (direction && pending.value)) return
  const start = direction > 0 ? offset.value + count.value : direction < 0 ? previous.value.at(-1) : 0
  if (start == null || start >= 100000) return
  const filter = { ...draft.value, offset: start }
  void task('查询中', async () => {
    abort = () => api.DatabaseCancelFileQuery(target.token)
    const response = await api.DatabaseQueryFilePage(target.token, filter)
    if (disposed || stopping.value || file.value?.token !== target.token) return
    if (direction > 0) previous.value.push(offset.value)
    else if (direction < 0) previous.value.pop()
    else previous.value = []
    result.value = response
    applied.value = filter
    selected.value = undefined
    columnOffset.value = 0
    if (!filter.group) fields.value = (response.columns || []).map(col => col.name)
    if (grid.value) grid.value.scrollTop = grid.value.scrollLeft = 0
  })
}
function cancel() {
  if (!abort || stopping.value) return
  stopping.value = true
  cancelling = Promise.resolve(abort()).catch(e => { if (!disposed) issue.value = errorText(e) })
}
function moveColumns(delta: number) {
  columnOffset.value = Math.max(0, columnOffset.value + delta)
  if (grid.value) grid.value.scrollLeft = 0
}
onMounted(() => { void task('检查本机驱动', drivers) })
onBeforeUnmount(() => {
  disposed = true
  cancel()
  void release().catch(() => {})
})
</script>

<template>
  <section class="quick-file" aria-label="本机文件快查">
    <header class="line">
      <button v-if="driver?.installed" type="button" class="primary" :disabled="!!busy" @click="choose">
        <FolderOpen :size="15" />{{ file ? '更换文件' : '选择本机文件' }}
      </button>
      <button v-else-if="driver" type="button" :disabled="!!busy" @click="install">
        <Download :size="14" />安装本机 DuckDB {{ driver.version }} · {{ formatSize(driver.size) }}
      </button>
      <button v-else-if="!busy" type="button" @click="task('检查本机驱动', drivers)">重新检查驱动</button>
      <template v-if="file">
        <strong :title="file.name">{{ file.name }}</strong><small>{{ formatSize(file.size) }}</small>
        <button type="button" :disabled="!!busy" aria-label="关闭文件" @click="task('关闭文件', release)"><X :size="14" /></button>
      </template>
      <small class="guard"><ShieldCheck :size="14" />本机只读 · 文件不会发送到 Agent</small>
    </header>
    <form v-if="file" @submit.prevent="page(0)">
      <fieldset :disabled="!!busy">
        <div class="line">
          <template v-if="delimited">
            <label><input v-model="draft.header" type="checkbox" @change="reset" />首行是列名</label>
            <label title="保留长编号、前导零等原始格式"><input v-model="draft.text" type="checkbox" @change="reset" />全部按文本读取</label>
          </template>
          <template v-if="fields.length && applied?.header === draft.header && applied?.text === draft.text">
            <label>分组<select v-model="draft.group" aria-label="分组统计" @change="draft.order = ''">
              <option value="">不分组</option><option v-for="f in fields" :key="f" :value="f">{{ f }}</option>
            </select></label>
            <small v-if="draft.group">按行数降序</small>
            <template v-else>
              <label>排序<select v-model="draft.order" aria-label="排序字段">
                <option value="">文件顺序</option><option v-for="f in fields" :key="f" :value="f">{{ f }}</option>
              </select></label>
              <label v-if="draft.order"><input v-model="draft.descending" type="checkbox" />降序</label>
            </template>
          </template>
          <button type="submit" class="primary run"><Search :size="14" />{{ result ? '应用并查询' : '读取文件' }}</button>
        </div>
        <div v-if="fields.length && applied?.header === draft.header && applied?.text === draft.text" class="line">
          <label>筛选<select v-model="draft.field" aria-label="筛选字段">
            <option value="">全部行</option><option v-for="f in fields" :key="f" :value="f">{{ f }}</option>
          </select></label>
          <template v-if="draft.field">
            <select v-model="draft.operator" aria-label="比较方式">
              <option value="contains">包含</option><option v-for="op in ['=', '<>', '>', '>=', '<', '<=']" :key="op" :value="op">{{ op }}</option>
              <option value="null">为空值</option><option value="notnull">非空值</option>
            </select>
            <input v-if="!['null', 'notnull'].includes(draft.operator)" v-model="draft.value" class="filter"
              placeholder="筛选值，包含匹配区分大小写" maxlength="2048" aria-label="筛选值" />
          </template>
          <button type="button" @click="reset">重置条件</button>
          <small v-if="pending">条件已更改，下方仍是上次结果</small>
        </div>
      </fieldset>
    </form>
    <div v-if="busy" class="line" role="status">
      <LoaderCircle class="spin" :size="14" />{{ stopping ? '正在停止…' : busy }} {{ transfer }}
      <button v-if="busy === '查询中' || busy === '下载并校验驱动'" type="button" :disabled="stopping" @click="cancel"><Square :size="13" />停止</button>
    </div>
    <p v-if="issue" role="alert">{{ issue }}{{ result ? ' 下方仍是上次查询结果。' : '' }}</p>
    <template v-if="result">
      <div class="line stats">
        <small>{{ count ? (offset + 1) + ' – ' + (offset + count) + ' 行' : '没有匹配的行' }} · {{ width }} 列 · {{ result.elapsedMs }} ms</small>
        <small v-if="result.truncated" class="warn">部分内容已截断</small>
        <span v-if="width > 24" class="line">
          <button type="button" aria-label="前 24 列" :disabled="columnOffset === 0" @click="moveColumns(-24)"><ChevronLeft :size="13" /></button>
          第 {{ columnOffset + 1 }} – {{ columnOffset + columns.length }} 列
          <button type="button" aria-label="后 24 列" :disabled="columnOffset + 24 >= width" @click="moveColumns(24)"><ChevronRight :size="13" /></button>
        </span>
        <span class="line pages">
          <small v-if="result.more && offset + count >= 100000">已到浏览上限，请筛选</small>
          <button type="button" :disabled="!!busy || pending || !previous.length" @click="page(-1)"><ChevronLeft :size="13" />上一页</button>
          <button type="button" :disabled="!!busy || pending || !result.more || !count || offset + count >= 100000" @click="page(1)">下一页<ChevronRight :size="13" /></button>
        </span>
      </div>
      <div ref="grid" class="grid">
        <table aria-label="文件查询结果">
          <thead><tr><th>#</th><th v-for="(col,c) in columns" :key="c" :title="col.name">{{ show(col.name) }} <small>{{ col.type }}</small></th></tr></thead>
          <tbody><tr v-for="(row,i) in result.rows" :key="i"><th scope="row">{{ offset+i+1 }}</th>
            <td v-for="(col,c) in columns" :key="c" :class="{ nil: row?.[columnOffset+c] == null }"
              @click="selected = { title: (offset+i+1) + ' · ' + col.name, value: row?.[columnOffset+c] ?? null }">
              {{ show(row?.[columnOffset+c]) }}
            </td>
          </tr></tbody>
        </table>
      </div>
      <div v-if="selected" class="cell"><div class="line"><strong>{{ selected.title }}</strong>
        <button type="button" aria-label="收起单元格" @click="selected = undefined"><X :size="13" /></button></div>
        <pre>{{ selected.value ?? 'NULL' }}</pre>
      </div>
      <small>单击单元格查看返回值。每页最多 100 行，排序和分组可能扫描整个文件。同值排序翻页可能变化。</small>
    </template>
    <div v-else-if="!busy" class="empty">
      <FileSearch :size="32" />
      <b>{{ file ? '读取后可按列筛选、排序和统计' : 'CSV、TSV、JSON、JSONL、NDJSON 或 Parquet' }}</b>
      <small>使用本机 DuckDB 临时内存库，最多 2 个查询线程，缓冲区上限 256 MiB。文本文件使用 UTF-8。</small>
      <small>长编号和高精度小数建议在 CSV 或 TSV 中启用「全部按文本读取」。仅打开可信文件。</small>
    </div>
  </section>
</template>

<style scoped>
.quick-file, fieldset, .empty { display: flex; flex-direction: column; gap: 11px; }
.quick-file { min-width: 0; color: var(--text); font-size: 13px; overflow: auto; }
.line, button, label, .guard { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
.line { gap: 8px; }
.guard, .run, .pages { margin-left: auto; }
.guard { color: #268060; }
strong { overflow: hidden; max-width: min(540px,55vw); text-overflow: ellipsis; white-space: nowrap; }
fieldset { margin: 0; padding: 11px; background: #f7f8fc; border: 1px solid var(--line); border-radius: 9px; min-width: 0; }
button, .filter, select { padding: 6px 9px; background: #fff; border: 1px solid var(--line); border-radius: 6px; color: var(--text); font-size: 12px; }
button { gap: 5px; }
button:disabled { cursor: default; opacity: .5; }
button:hover:not(:disabled) { border-color: var(--accent-dark); }
.primary { color: white; background: var(--accent, #6457d8); border-color: transparent; }
select { max-width: min(270px, 38vw); }
.filter { flex: 1; min-width: 130px; }
.stats, small, .nil, .empty { color: var(--muted); font-size: 12px; }
.warn { color: #985c11; }
.empty { text-align: center; align-items: center; padding: 50px 8px; }
.empty b { font-size: 14px; color: var(--text); }
.grid { border: 1px solid var(--line); border-radius: 8px; overflow: auto; max-height: min(48vh, 560px); min-height: 50px; }
table { border-spacing: 0; min-width: 100%; font-size: 12px; user-select: text; }
td, th { text-align: left; max-width: 330px; padding: 6px 10px; white-space: pre; overflow: hidden; text-overflow: ellipsis; border-bottom: 1px solid var(--line); }
th { position: sticky; top: 0; background: #f5f6fb; font-weight: 550; }
th small { font-weight: 400; margin-left: 6px; }
tbody th { left: 0; top: auto; color: var(--muted); width: 42px; text-align: right; }
thead th { z-index: 1; }
td { cursor: pointer; white-space: nowrap; }
tr:hover td { background: #f5f5fe; }
.cell pre, [role=alert] { margin: 4px 0; white-space: pre-wrap; overflow-wrap: anywhere; user-select: text; max-height: 110px; overflow: auto; }
[role=alert] { color: var(--danger); }
</style>
