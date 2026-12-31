<script setup lang="ts">
import { computed, inject, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Events } from '@wailsio/runtime'
import { AlertTriangle, Check, Download, FileSpreadsheet, FolderOpen, LoaderCircle, Square, Upload } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { api, errorText, formatBytes, useStudio, type DatabaseFileProgress, type DatabasePreview } from '../studio'
import { db, type Column, type DBObject, type Profile, type Response } from './api'
import { baseTable, qualified, sqlEngine, tableSQL } from './dialect'
import { importMapping } from './grid'
import { generated } from './gridEdit'
import { isProduction } from './production'
import { exportRequest, importPolicy, inspectMapping, replaySQL, type DataSlice, type ExportRange, type FileOptions } from './transfer'
import ImportPreview from './ImportPreview.vue'

const props = defineProps<{
  mode: 'import' | 'export'
  sessionId: string
  profile: Profile
  result: Response
  sourceSql: string
  replayBlocked?: boolean
  selection: DataSlice
  columns: Column[]
  table?: DBObject
  inTransaction: boolean
}>()
const emit = defineEmits<{ running: [active: boolean], transaction: [active: boolean], saved: [], close: [] }>()
const databaseActive = inject('databaseActive', ref(true))
const store = useStudio()
const importing = props.mode === 'import'
const engine = sqlEngine(props.profile, props.result.compatibility)
const target = props.table ? qualified(engine, props.table) : '查询结果'
const title = (importing ? '导入数据 · ' : '导出数据 · ') + target
const options = ref<FileOptions>({ format: 'csv', delimiter: ',', header: true, protect: true })
const batchSize = ref(200)
const range = ref<ExportRange>('page')
const preview = shallowRef<DatabasePreview>()
const mapping = ref<string[]>([])
const confirmed = ref(false)
const production = computed(() => importing && isProduction(props.profile))
const targetCheck = ref('')
const checkRetry = ref(false)
const issue = ref('')
const running = ref(false)
const choosing = ref(false)
const stopping = ref(false)
const busy = computed(() => running.value || choosing.value)
const progress = shallowRef<DatabaseFileProgress>()
const policy = computed(() => importPolicy(engine, props.inTransaction))
const modeText = {
  direct: '分批直接写入，失败或停止时已写入的数据可能保留。',
  current: '加入当前事务，导入完成后请自行核对并提交或回滚。',
  atomic: '使用独立事务，全部成功后提交，失败或停止时尝试回滚。',
}
const source = computed<DataSlice>(() => ({
  columns: preview.value?.columns ?? [], rows: preview.value?.rows?.map(row => row ?? []) ?? [],
}))
const writable = computed(() => props.columns.filter(column => !generated(engine, column)))
const report = computed(() => inspectMapping(engine, writable.value, mapping.value, source.value.rows))
const stale = computed(() => props.replayBlocked || (!!props.result.sessionId && props.result.sessionId !== props.sessionId))
const query = computed(() => stale.value ? '' : replaySQL(engine, props.sourceSql || ''))
const whole = computed(() => !stale.value && props.table ? tableSQL(engine, props.table) : '')
const ranges = computed(() => {
  const items: { id: ExportRange, name: string, info: string, disabled?: boolean }[] = [
    { id: 'page', name: '当前页', info: `${props.result.rows.length} 行 · ${props.result.columns.length} 列` },
    { id: 'selection', name: '选中区域', info: `${props.selection.rows.length} 行 · ${props.selection.columns.length} 列`,
      disabled: !props.selection.rows.length || !props.selection.columns.length },
  ]
  if (query.value && query.value !== whole.value)
    items.push({ id: 'query', name: '全部查询结果', info: '保留查询条件和行数限制' })
  if (whole.value) items.push({ id: 'table', name: '整张表', info: '忽略筛选条件和排序' })
  return items
})
const retrySQL = computed(() => range.value === 'query' ? query.value : range.value === 'table' ? whole.value : '')
const needsConfirmation = computed(() => importing ? checkRetry.value || policy.value === 'direct' || !!report.value.missing.length : !!retrySQL.value)
const reason = computed(() => {
  if (importing) {
    if (props.result.readOnly || props.profile.readOnly || !baseTable(props.table)) return '请在可写表中导入数据'
    if (!preview.value) return ''
    if (preview.value.sheetError) return preview.value.sheetError
    if (!report.value.mapped) return '请选择至少一个目标列'
    if (report.value.errors.size) return '请先修正异常映射或跳过对应列'
  } else if (!retrySQL.value) {
    if (range.value === 'query' || range.value === 'table') return '无法重新执行原查询，请重新选择导出范围。'
    if (props.result.truncated) return '当前页含截断值，不能完整导出。请缩小字段范围后再试。'
    const names = range.value === 'selection' ? props.selection.columns : props.result.columns.map(c => c.name)
    if (options.value.format === 'json' && new Set(names).size !== names.length) return 'JSON 不支持重名列，请在 SQL 中设置别名或导出 CSV'
  }
  return ''
})
const ready = computed(() => !busy.value && (!importing || !!preview.value) && !reason.value &&
  (!needsConfirmation.value || confirmed.value) && (!production.value || targetCheck.value === props.table?.name))
let disposed = false
let pending: ReturnType<typeof api.DatabasePreview> | undefined

const off = Events.On('database:file', event => {
  const data = event.data as DatabaseFileProgress
  if (running.value && data?.sessionId === props.sessionId) progress.value = data
})
async function forget(token?: string) {
  if (token) await api.DatabaseForgetFile(token).catch(() => {})
}
function clearPreview() {
  void forget(preview.value?.token)
  preview.value = undefined
  mapping.value = []
}
function resetApproval() {
  confirmed.value = false
  targetCheck.value = ''
}
watch([() => options.value.format, () => options.value.delimiter], () => {
  clearPreview()
  issue.value = ''
  resetApproval()
})
watch([range, mapping, retrySQL], () => { resetApproval(); issue.value = '' })
watch([policy, batchSize, production], resetApproval)
watch(databaseActive, active => {
  // Keep the controller alive until a running transfer unlocks the session.
  if (!active && !running.value) emit('close')
})
watch([() => props.sessionId, () => props.table?.name, () => props.table?.schema, () => props.table?.catalog], () => emit('close'))
onBeforeUnmount(() => { disposed = true; off(); stopPreview(); clearPreview() })

function stopPreview() {
  void pending?.cancel()
  pending = undefined
}
function changeHeader(value: boolean) {
  const sheet = preview.value?.options.sheet
  if (sheet) void choose(sheet, value)
  else {
    options.value.header = value
    clearPreview()
    resetApproval()
  }
}
async function choose(sheet?: string, header = options.value.header) {
  if (busy.value) return
  issue.value = ''
  choosing.value = true
  resetApproval()
  try {
    const req = pending = sheet && preview.value
      ? api.DatabasePreviewSheet(preview.value.token, sheet, header)
      : api.DatabasePreview({ ...options.value })
    const file = await req
    if (!file) return
    if (disposed || pending !== req) { await forget(file.token); return }
    clearPreview()
    options.value.header = file.options.header
    preview.value = file
    const byPosition = file.options.format !== 'json' && !file.options.header
    mapping.value = importMapping(source.value.columns, writable.value, byPosition)
    progress.value = undefined
  } catch (error) { if (pending) issue.value = errorText(error) }
  finally { pending = undefined; choosing.value = false }
}
async function cancel() {
  if (!running.value || stopping.value) return
  stopping.value = true
  try { await api.DatabaseStopTransfer(props.sessionId) }
  catch (error) { stopping.value = false; issue.value = errorText(error) }
}

async function start() {
  if (!ready.value) return
  running.value = true
  stopping.value = false
  progress.value = undefined
  issue.value = ''
  emit('running', true)
  let done = false
  try {
    if (importing && props.table && preview.value) {
      const status = await api.DatabaseImport({
        sessionId: props.sessionId, table: props.table, token: preview.value.token,
        mode: policy.value, mapping: [...mapping.value], batchSize: batchSize.value,
      })
      // An independent import crosses transaction boundaries and closes
      // existing JDBC cursors. Reusing a live transaction must not evict them.
      if (policy.value === 'atomic' || status.inTransaction !== props.inTransaction)
        emit('transaction', status.inTransaction)
      store.tell(`已导入 ${status.rows.toLocaleString()} 行` + (status.inTransaction ? '，当前事务尚未提交' : ''))
      clearPreview()
      done = true
    } else if (!importing) {
      const req = exportRequest(props.sessionId, engine, props.table, props.sourceSql,
        props.result, props.selection, options.value, range.value, confirmed.value)
      const status = await api.DatabaseExport(req)
      if (!status) return
      const protection = status.protected ? `，已为 ${status.protected.toLocaleString()} 个单元格添加公式保护` : ''
      store.tell(`已导出 ${status.rows.toLocaleString()} 行` + protection)
      done = true
    }
  } catch (error) {
    issue.value = errorText(error)
    resetApproval()
    if (importing && props.table) {
      checkRetry.value = true
      // A transfer may have opened and rolled back a transaction before
      // failing. Reconcile the state without ever committing it here.
      if (policy.value === 'atomic' && databaseActive.value) {
        const { catalog, schema, name, type } = props.table
        try {
          const info = await db.run(props.sessionId, { action: 'describe', catalog, schema, table: name, objectType: type })
          emit('transaction', info.inTransaction)
        } catch {
          issue.value += ' 无法确认事务状态，请先核对数据库。'
        }
      }
    }
  } finally {
    running.value = false
    stopping.value = false
    emit('running', false)
    if (done) {
      if (importing) emit('saved')
      else emit('close')
    }
  }
}
</script>

<template>
  <Modal v-if="databaseActive" :title="title" :busy="busy" :width="importing ? 'min(900px, calc(100vw - 40px))' : 'min(730px, calc(100vw - 40px))'" @close="emit('close')">
    <div class="file-panel">
      <div class="file-controls">
        <b>文件格式</b>
        <el-radio-group v-model="options.format" :disabled="busy" size="small" aria-label="文件格式">
          <el-radio-button value="csv">CSV</el-radio-button>
          <el-radio-button value="json">JSON</el-radio-button>
          <el-radio-button value="xlsx">Excel (.xlsx)</el-radio-button>
        </el-radio-group>
        <template v-if="options.format === 'csv'">
          <el-select v-model="options.delimiter" size="small" aria-label="CSV 分隔符" :disabled="busy" style="width: 116px">
            <el-option label="逗号 ," value="," /><el-option label="分号" value=";" /><el-option label="制表符 Tab" :value="'\t'" />
          </el-select>
        </template>
        <el-checkbox v-if="options.format !== 'json'" :model-value="options.header" :disabled="busy" size="small"
          @change="value => changeHeader(value === true)">{{ importing ? '首行为列名' : '包含列名' }}</el-checkbox>
        <el-checkbox v-if="!importing && options.format === 'csv'" v-model="options.protect" :disabled="busy" size="small">防止表格公式执行</el-checkbox>
        <span class="file-space" />
        <label v-if="importing" class="batch-count">每批行数
          <el-select v-model="batchSize" size="small" :disabled="busy" aria-label="每批导入行数">
            <el-option v-for="n in [1,50,100,200,500]" :key="n" :value="n" :label="String(n)" />
          </el-select>
        </label>
      </div>
      <div class="format-help">
        <template v-if="options.format === 'csv'">
          UTF-8 编码，<code>\N</code> 表示 NULL，<code>\\N</code> 表示文本 \N。
          <template v-if="!importing && options.protect">以 =、+、-、@ 开头的值会加单引号前缀，包括负数。</template>
        </template>
        <template v-else-if="options.format === 'xlsx'">{{ importing ?
          '仅导入选中的工作表。空白单元格按 NULL 处理。请先将公式粘贴为值，长编号建议在 Excel 中存为文本。' :
          '值按文本保存，保留长编号和小数，不执行公式。NULL 留空。单张工作表最多 1,048,576 行，超出行数或文件大小限制时自动分表。' }}</template>
        <template v-else>{{ importing ? 'UTF-8 对象数组，首行定义字段，单元格可为字符串、数值、布尔值或 null。' :
          'UTF-8 对象数组，保留 null，其余单元格输出为字符串以保留大整数与小数精度。' }}</template>
      </div>

      <template v-if="importing">
        <div class="file-source" :class="{ empty: !preview }">
          <FileSpreadsheet :size="preview ? 21 : 30" />
          <div v-if="preview">
            <b class="truncate" :title="preview.name">{{ preview.name }}</b>
            <small>{{ formatBytes(preview.size) }}　{{ source.columns.length }} 列</small>
          </div>
          <span v-else>选择本机文件，先预览内容并确认列映射</span>
          <label v-if="preview?.sheets?.length" class="batch-count">工作表
            <el-select :model-value="preview.options.sheet" :disabled="busy" filterable aria-label="导入工作表"
              size="small" style="width: 184px" @change="sheet => choose(sheet)">
              <el-option v-for="sheet in preview.sheets" :key="sheet" :value="sheet" :label="sheet" />
            </el-select>
          </label>
          <el-button :loading="choosing" :disabled="busy" @click="choose()"><FolderOpen :size="14" />{{ preview ? '更换文件' : '选择文件' }}</el-button>
        </div>
        <ImportPreview v-if="preview && !preview.sheetError" :key="preview.token" :source="source" :columns="writable" v-model:mapping="mapping"
          :report="report" :disabled="busy" />
        <p class="file-note" :class="{ caution: policy !== 'atomic' }">
          <AlertTriangle v-if="policy !== 'atomic'" :size="14" /><Check v-else :size="14" />{{ modeText[policy] }}
        </p>
        <el-checkbox v-if="preview && needsConfirmation" v-model="confirmed" size="small" :disabled="busy">
          {{ checkRetry ? '已核对上次导入结果，确认可重试' : '已核对将写入 ' + target + ' 的列映射与事务模式' }}
        </el-checkbox>
        <label v-if="production && preview && !preview.sheetError" class="file-note file-error production-confirm">
          <span><b>生产环境</b>　{{ profile.name }} · {{ target }}<br>请输入表名「{{ table?.name }}」确认导入</span>
          <el-input v-model="targetCheck" :disabled="busy" autocomplete="off" aria-label="生产环境导入确认表名" size="small" />
        </label>
      </template>

      <template v-else>
        <b>导出范围</b>
        <p v-if="stale" class="file-note caution">连接或查询范围已改变。仅可导出缓存数据，全量导出请重新查询。</p>
        <el-radio-group v-model="range" class="db-export-methods file-ranges" aria-label="导出范围" :disabled="busy">
          <el-radio v-for="opt in ranges" :key="opt.id" :value="opt.id" :disabled="opt.disabled" border>
            <b>{{ opt.name }}</b><small>{{ opt.info }}</small>
          </el-radio>
        </el-radio-group>
        <template v-if="retrySQL">
          <pre>{{ retrySQL }}</pre>
          <p class="file-note caution"><AlertTriangle :size="14" />将使用当前连接重新执行上方 SQL，按页导出全部返回行。数据变化可能导致结果与当前页不同。</p>
          <el-checkbox v-model="confirmed" :disabled="busy">确认重新执行上方 SELECT 并导出</el-checkbox>
        </template>
        <p v-else class="file-note"><Check :size="14" />使用当前已读取的数据，不会重新执行 SQL。</p>
      </template>
      <p v-if="issue || reason" class="file-note file-error" role="alert">{{ issue || reason }}</p>
      <div v-if="running" class="file-status" role="status">
        <LoaderCircle :size="15" />{{ stopping ? '正在停止…' : importing ? '正在导入…' : '正在导出…' }}
        <template v-if="progress">{{ progress.rows.toLocaleString() }} 行　{{ (progress.elapsedMs / 1000).toFixed(1) }} 秒</template>
      </div>
    </div>
    <template #footer>
      <div class="file-actions">
        <el-button v-if="running" :disabled="stopping" type="danger" plain @click="cancel"><Square :size="13" />停止</el-button>
        <el-button v-else-if="choosing" @click="stopPreview">停止预览</el-button>
        <el-button v-else @click="emit('close')">取消</el-button>
        <el-button type="primary" :loading="running" :disabled="!ready" @click="start">
          <Upload v-if="importing" :size="14" /><Download v-else :size="14" />{{ importing ? '开始导入' : '选择保存位置' }}
        </el-button>
      </div>
    </template>
  </Modal>
</template>

<style scoped>
.file-panel { font-size: 12px; display: flex; flex-direction: column; gap: 12px; max-height: 68dvh; overflow: auto; padding: 2px; }
.file-controls, .file-source, .file-note, .file-status, .batch-count, .file-actions { display: flex; align-items: center; gap: 10px; }
.file-controls { flex-wrap: wrap; }
.file-space { flex: 1; }
.file-actions { justify-content: flex-end; }
.batch-count .ep-select { width: 80px; }
.format-help { color: var(--muted); line-height: 1.6; }
.file-source { flex-wrap: wrap; padding: 9px 13px; border: 1px dashed #c7cbe0; background: #fafbff; border-radius: 8px; }
.production-confirm { display: grid; grid-template-columns: minmax(0, 1fr) minmax(115px, 35%); }
.file-source.empty { flex-direction: column; text-align: center; padding: 30px; }
.file-source > svg { color: var(--accent); }
.file-source > div { flex: 1; display: grid; gap: 4px; min-width: 0; }
.file-note { line-height: 1.6; color: #16724f; border-radius: 7px; background: #eefaf4; padding: 8px 11px; overflow-wrap: anywhere; }
.file-note svg { flex-shrink: 0; }
.file-note.caution { background: #fff7e8; color: #966016; }
.file-error { background: #fff0f2; color: #a2223e; }
.file-ranges { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.file-ranges small { display: block; margin-top: 4px; font-size: 11px; }
.file-panel pre { overflow: auto; background: #f6f7fc; padding: 10px; border-radius: 6px; font-size: 12px; max-height: 120px; white-space: pre-wrap; overflow-wrap: anywhere; margin: 0; }
.file-status { color: var(--accent-dark); }
.file-status svg { animation: spin .95s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
</style>
