<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Events } from '@wailsio/runtime'
import { ChevronLeft, ChevronRight, FileTerminal, FolderOpen, Play, ScanText, ShieldCheck, Square, X } from 'lucide-vue-next'
import * as service from '../../bindings/work-studio/internal/desktop/service'
import type { LargeScriptFile, LargeScriptPage, LargeScriptProgress, LargeScriptReview } from '../../bindings/work-studio/internal/studio/models'
import { errorText } from '../studio'
import type { Profile } from './api'
import { profileEngine } from './engineTemplate'
import { canRunScript, scriptPercent, validScriptOptions } from './largeScript'

const props = defineProps<{ profiles: Profile[]; agents: Map<string, string>; initialProfile?: string }>()
const emit = defineEmits<{ busy: [active: boolean] }>()
const targets = computed(() => props.profiles.filter(p =>
  !p.readOnly && !!p.database && ['mysql', 'postgresql'].includes(profileEngine(p))))
const profileId = ref(targets.value.find(p => p.id === props.initialProfile)?.id ?? '')
const batchSize = ref(100), timeout = ref(60)
const options = computed(() => ({ profileId: profileId.value, batchSize: batchSize.value, timeout: timeout.value }))
const target = computed(() => targets.value.find(p => p.id === profileId.value))
const file = shallowRef<LargeScriptFile>()
const page = shallowRef<LargeScriptPage>(), jump = ref(1)
const review = shallowRef<LargeScriptReview>(), progress = shallowRef<LargeScriptProgress>()
const reviewed = ref(false), confirmation = ref(''), issue = ref('')
const expired = ref(false), stopping = ref(false)
const busy = ref<'' | 'select' | 'page' | 'checking' | 'running'>('')
const active = computed(() => busy.value === 'checking' || busy.value === 'running')
const runnable = computed(() => !busy.value && !!file.value && !!page.value && !!target.value && !expired.value &&
  canRunScript(options.value, review.value, reviewed.value, confirmation.value))
const number = (value: number) => value.toLocaleString()
const size = (bytes: number) => bytes < 1024 ? bytes + ' B' :
  bytes < 1048576 ? (bytes / 1024).toFixed(1) + ' KiB' : (bytes / 1048576).toFixed(2) + ' MiB'
const agent = (id: string) => id === 'local' ? '本机' : props.agents.get(id) ?? id
let disposed = false
let cancelRequest: Promise<void> | undefined
let finishing = false
let expiry: ReturnType<typeof setTimeout> | undefined
const off = Events.On('database:large-script', event => {
  const data = event.data as LargeScriptProgress
  if (data?.token === file.value?.token && active.value && !finishing && data.status === busy.value) progress.value = data
})

function invalidate() {
  clearTimeout(expiry)
  review.value = undefined
  expired.value = reviewed.value = false
  confirmation.value = ''
}
watch([options, target], () => {
  invalidate()
  progress.value = undefined
  issue.value = ''
})
async function task(mode: Exclude<typeof busy.value, ''>, work: () => Promise<void>) {
  if (busy.value || disposed) return
  finishing = false
  busy.value = mode
  stopping.value = false
  issue.value = ''
  emit('busy', true)
  try {
    await work()
  } catch (reason) {
    if (mode === 'running') {
      progress.value = undefined
      issue.value = '未收到执行结果。可能已有批次提交，请核对数据库后再决定是否重新预检。'
    } else {
      issue.value = errorText(reason)
      if (mode === 'checking') progress.value = undefined
    }
    invalidate()
  } finally {
    // Cancellation addresses the file token, which is reused by the next
    // preflight. Do not let a late IPC call invalidate its new approval.
    finishing = true
    if (cancelRequest) await cancelRequest
    cancelRequest = undefined
    if (mode === 'checking' && stopping.value) {
      progress.value = undefined
      issue.value = '已停止预检'
    }
    busy.value = ''
    stopping.value = false
    if (!disposed) emit('busy', false)
  }
}
function release() {
  const previous = file.value
  file.value = page.value = undefined
  progress.value = undefined
  issue.value = ''
  invalidate()
  if (previous) void service.DatabaseLargeScriptForget(previous.token).catch(() => {})
}
async function readPage(index: number) {
  const source = file.value
  if (!source || !Number.isInteger(index) || index < 1 || index > source.pages) return
  const answer = await service.DatabaseLargeScriptPage(source.token, index)
  if (disposed || source !== file.value) return
  page.value = answer
  jump.value = answer.page
}
function view(index: number) {
  return task('page', () => readPage(index))
}
function select() {
  return task('select', async () => {
    const selected = await service.DatabaseLargeScriptSelect()
    if (!selected) return
    if (disposed) return void service.DatabaseLargeScriptForget(selected.token).catch(() => {})
    release()
    file.value = selected
    await readPage(1)
  })
}
function check() {
  const source = file.value
  if (!source || !target.value || !validScriptOptions(options.value)) return
  return task('checking', async () => {
    invalidate()
    progress.value = undefined
    const checked = await service.DatabaseLargeScriptCheck(source.token, options.value)
    if (disposed || stopping.value) return
    await readPage(checked.markers?.[0]?.page ?? 1)
    if (disposed || stopping.value) return
    review.value = checked
    expiry = setTimeout(() => { expired.value = true }, Math.max(0, checked.expiry - Date.now()))
    progress.value = undefined
  })
}
function execute() {
  const source = file.value, checked = review.value
  if (!source || !checked || !runnable.value || !canRunScript(options.value, checked, reviewed.value, confirmation.value)) return
  return task('running', async () => {
    const approval = { grant: checked.grant, reviewed: reviewed.value, confirmation: confirmation.value }
    invalidate()
    progress.value = undefined
    progress.value = await service.DatabaseLargeScriptRun(source.token, approval)
  })
}
function stop() {
  if (!active.value || !file.value || stopping.value || finishing) return
  stopping.value = true
  cancelRequest = service.DatabaseLargeScriptCancel(file.value.token).catch(() => {
    stopping.value = false
    issue.value = '未能发送停止请求，请再次尝试。'
  })
  return cancelRequest
}
onBeforeUnmount(() => {
  disposed = true
  off()
  release()
})
</script>

<template>
  <section class="script-file">
    <div class="line">
      <button type="button" class="choose" :disabled="!!busy" @click="select"><FolderOpen :size="15"/>选择 SQL 文件</button>
      <template v-if="file">
        <b class="filename" :title="file.name">{{ file.name }}</b>
        <small>{{ size(file.bytes) }} · {{ number(file.pages) }} 页</small>
        <button type="button" :disabled="!!busy" aria-label="关闭文件" @click="release"><X :size="14"/></button>
      </template>
      <small v-else>UTF-8 编码的 .sql 或 .txt · 最大 8 GiB</small>
      <small class="guard"><ShieldCheck :size="14" />独立连接 · 首错即停 · 不自动重试</small>
    </div>
    <div class="line config">
      <label>目标连接
        <select v-model="profileId" :disabled="!!busy">
          <option value="">请选择可写连接</option>
          <option v-for="p in targets" :key="p.id" :value="p.id">
            {{ p.production ? '【生产】' : '' }}{{ p.name }} · {{ p.database }} · {{ agent(p.agentId) }}
          </option>
        </select>
      </label>
      <label>每批最多 <input v-model.number="batchSize" type="number" min="1" max="500" :disabled="!!busy" /> 条</label>
      <label>每批超时 <input v-model.number="timeout" type="number" min="1" max="600" :disabled="!!busy" /> 秒</label>
      <button v-if="active" type="button" class="end stop" :disabled="stopping" @click="stop">
        <Square :size="13"/>{{ stopping ? '正在停止…' : '停止' }}
      </button>
      <button v-else type="button" class="end check" :disabled="!!busy || !file || !target || !validScriptOptions(options)" @click="check">
        <ScanText :size="15"/>{{ review ? '重新预检' : '预检文件' }}
      </button>
    </div>
    <small v-if="!targets.length" class="warning">请先保存一个已指定数据库的 MySQL 或 PostgreSQL 可写连接。</small>
    <small v-else-if="target && !validScriptOptions(options)" class="warning">请输入整数，每批 1 至 500 条，超时 1 至 600 秒。</small>
    <p v-if="issue" role="alert">{{ issue }}</p>
    <div v-if="active || progress" class="report" role="status">
      <div class="line">
        <b>{{ progress?.stage ?? (busy === 'checking' ? '正在预检' : '准备执行') }}</b>
        <template v-if="progress">
          <span v-if="progress.status === 'checking'">{{ size(progress.readBytes) }} / {{ size(progress.bytes) }} · 已识别 {{ number(progress.total) }} 条</span>
          <span v-else>已执行 {{ number(progress.completed) }} 条 · 已提交 {{ number(progress.committed) }} / {{ number(progress.total) }} 条，共 {{ number(progress.batches) }} 批</span>
          <small>{{ (progress.elapsedMs / 1000).toFixed(1) }} 秒</small>
          <button v-if="progress.page && progress.status !== 'completed' && !active" type="button" class="end locate" :disabled="!!busy" @click="view(progress.page)">
            定位第 {{ progress.number }} 条 · 第 {{ progress.line }} 行
          </button>
        </template>
      </div>
      <progress v-if="active" :value="progress ? scriptPercent(progress) : undefined" max="100" aria-label="文件处理进度" />
      <div v-if="progress?.message" class="warning">{{ progress.message }}{{ progress.rolledBack ? '。已回滚当前批次。' : '' }}</div>
      <b v-if="progress?.uncertain" role="alert">提交或回滚状态未知，请先核对数据库，勿直接重跑。</b>
      <span v-else-if="progress?.partial" class="warning">可能已有部分变更生效，请先核对数据库。</span>
    </div>
    <div v-if="page && file" class="inspect">
      <div class="line">
        <b>文件预览</b>
        <small>每页约 32 KiB</small>
        <button type="button" class="end" aria-label="上一页" :disabled="!!busy || page.page <= 1" @click="view(page.page-1)"><ChevronLeft :size="14" /></button>
        <label>
          <input v-model.number="jump" type="number" aria-label="预览页码" min="1" :max="file.pages" :disabled="!!busy" @keydown.enter.prevent="view(jump)" /> / {{ file.pages }}
        </label>
        <button type="button" :disabled="!!busy || !Number.isInteger(jump) || jump < 1 || jump > file.pages" @click="view(jump)">跳转</button>
        <button type="button" aria-label="下一页" :disabled="!!busy || page.page >= file.pages" @click="view(page.page+1)"><ChevronRight :size="14" /></button>
      </div>
      <pre :key="page.page" tabindex="0">{{ page.text }}</pre>
    </div>
    <div v-else-if="!file" class="empty">
      <FileTerminal :size="32"/>
      <b>按批执行 MySQL 或 PostgreSQL 文件</b>
      <span>选择文件后可以分页审查。预检只读取本机文件，确认前不会连接数据库或执行 SQL。</span>
    </div>
    <div v-if="review" class="review">
      <div class="line">
        <b>{{ review.production ? '【生产】' : '' }}{{ review.profileName }} · {{ agent(review.agentId) }}</b>
        <span>{{ review.host }}:{{ review.port }} / {{ review.database }}</span>
        <small class="end" :title="review.digest">SHA-256 {{ review.digest.slice(0, 12) }}…</small>
      </div>
      <div class="line">
        <b>共 {{ number(review.total) }} 条</b>
        <span v-for="(value, verb) in review.counts" :key="verb">{{ verb }} {{ value }}</span>
        <b v-if="review.dangerous" class="warning">需复核 {{ number(review.dangerous) }} 条</b>
      </div>
      <div v-if="review.markers?.length" class="markers" aria-label="语句定位">
        <small>前 8 条和部分风险语句</small>
        <button v-for="item in review.markers" :key="item.number" type="button" :class="{ warning: item.danger }"
          :disabled="!!busy" @click="view(item.page)">#{{ item.number }} {{ item.verb }} · 行 {{ item.line }}</button>
      </div>
      <small v-if="review.engine === 'mysql'" class="warning">MySQL DDL 单独执行，可能隐式提交。非事务表的写入无法保证回滚。</small>
      <small v-if="expired" class="warning">预检已过期，请重新预检。</small>
      <div v-else class="line">
        <label><input v-model="reviewed" type="checkbox" :disabled="!!busy"/>已审查文件和目标，理解停止后已提交的批次仍然生效</label>
        <label v-if="review.confirmation" class="confirm">输入 <b>{{ review.confirmation }}</b>
          <input v-model="confirmation" autocomplete="off" spellcheck="false" :disabled="!!busy" aria-label="执行确认文字"/>
        </label>
        <button type="button" class="end run" :disabled="!runnable" @click="execute"><Play :size="14"/>确认执行</button>
      </div>
    </div>
    <small>仅支持普通增删改、SELECT、表和索引 DDL，单条最多 1 MiB。预检检查文件和语句边界，无法验证权限、语法或数据约束。SELECT 结果不展示。请只执行可信文件。</small>
  </section>
</template>

<style scoped>
.script-file, .inspect, .review, .report, .empty { display: flex; flex-flow: column; gap: 10px; min-width: 0; }
.script-file { color: var(--text); font-size: 13px; overflow: auto; }
.script-file > * { flex-shrink: 0; }
.line, .markers, label, button, .guard { display: flex; align-items: center; gap: 7px; }
.line, .review label { flex-wrap: wrap; overflow-wrap: anywhere; }
.config, .report, .review { border: 1px solid var(--line); border-radius: 9px; padding: 10px; background: #f7f8fc; }
.end, .guard { margin-left: auto; }
small, .empty { font-size: 12px; color: var(--muted); }
.guard { color: #287b61; }
.empty { align-items: center; text-align: center; padding: 48px 8px; }
.empty b { font-size: 14px; color: var(--text); }
.filename { max-width: min(480px,52vw); text-overflow: ellipsis; white-space: nowrap; overflow: hidden; }
button, input, select { font: inherit; font-size: 12px; border-radius: 6px; border: 1px solid var(--line); background: #fff; color: var(--text); padding: 6px 9px; }
select { max-width: min(350px, 50vw); }
input[type=number] { width: 84px; }
input[type=checkbox] { margin: 0; accent-color: var(--accent); }
button:hover:not(:disabled) { border-color: var(--accent-dark); }
button:disabled { cursor: default; opacity: .5; }
.run { color: white; background: var(--accent, #6457d8); border-color: transparent; }
.stop, [role=alert] { color: var(--danger); }
.warning, .confirm { color: #93530e; }
pre, p { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; user-select: text; }
pre { font: 12px/1.55 ui-monospace, monospace; background: #f7f8fc; border: 1px solid var(--line); border-radius: 7px; padding: 9px; tab-size: 4; overflow: auto; min-height: 80px; max-height: min(23vh, 260px); }
.markers { overflow-x: auto; padding-bottom: 3px; white-space: nowrap; }
.confirm b, .review small { user-select: text; }
progress { width: 100%; height: 7px; accent-color: var(--accent); }
</style>
