<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { ArrowRight, ShieldCheck } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { api } from '../studio'
import type { DatabaseAssistantConfig, DatabaseAssistantInput, DatabaseAssistantPreview } from '../../bindings/work-studio/internal/studio/models'
import type { DBObject, Response } from './api'
import { engineNames } from './engineTemplate'
import AssistantSettings from './AssistantSettings.vue'
import AssistantSchema from './AssistantSchema.vue'
import {
  assistantDraft, assistantInput, assistantProblem, encodedSize, scrubAssistantSQL,
  type AssistantAction, type AssistantPick,
} from './assistant'

const props = defineProps<{
  engine: string; selection: string | null; production: boolean; tables: DBObject[]; blocked: boolean
  loadDescription: (table: DBObject) => Promise<Response>
}>()
const emit = defineEmits<{ close: []; review: [sql: string, title: string] }>()
type Mode = 'config' | 'compose' | 'confirm' | 'answer'
const mode = ref<Mode>('compose')
const config = shallowRef<DatabaseAssistantConfig>()
const selected = scrubAssistantSQL(props.selection)
const choices = [
  { id: 'generate', label: '生成查询' }, { id: 'explain', label: '解释选区' }, { id: 'optimize', label: '优化选区' },
] as const
const action = ref<AssistantAction>('generate')
const question = ref(''), sql = ref(selected.text)
const useDialect = ref(false), picks = ref<AssistantPick[]>([])
const loading = ref(false), saving = ref(false), reading = ref(false)
const sending = ref(false), approved = ref(false), reviewed = ref(false)
const current = shallowRef<{ input: DatabaseAssistantInput; preview: DatabaseAssistantPreview }>()
const answer = ref(''), problem = ref(''), note = ref('')
const preview = computed(() => current.value?.preview)
const generating = computed(() => action.value === 'generate')
const text = computed(() => generating.value ? question.value : sql.value)
const maxBytes = computed(() => generating.value ? 4096 : 24576)
const bytes = computed(() => encodedSize(text.value))
const draft = computed(() => assistantDraft(answer.value, action.value, props.engine))
const ready = computed(() => mode.value === 'compose' && !!config.value?.revision && !loading.value && !reading.value &&
  (generating.value || !selected.problem) && !!text.value.trim() && bytes.value <= maxBytes.value)
const canSend = computed(() => mode.value === 'confirm' && !!current.value && !sending.value && approved.value)
const canReview = computed(() => mode.value === 'answer' && reviewed.value && !props.blocked && !!draft.value)
let expires: ReturnType<typeof setTimeout> | undefined
let revision = 0, disposed = false

function cancelRemote(id: string) { void api.DatabaseAssistantCancel(id).catch(() => {}) }
function forgetTicket(cancel = true) {
  clearTimeout(expires)
  const pending = current.value
  current.value = undefined
  approved.value = false
  if (pending && cancel) cancelRemote(pending.preview.id)
}
function clear() {
  revision++
  forgetTicket()
  question.value = answer.value = sql.value = problem.value = note.value = ''
  picks.value = []
  useDialect.value = reviewed.value = false
}
function close() {
  if (disposed || saving.value) return
  disposed = true
  clear()
  emit('close')
}
onBeforeUnmount(() => { disposed = true; clear() })
watch(() => [props.engine, props.selection, props.production], close)

function configured(value: DatabaseAssistantConfig) {
  clear()
  config.value = value
  sql.value = selected.text
  action.value = 'generate'
  mode.value = value.revision && !value.unavailable ? 'compose' : 'config'
}
async function reload() {
  if (loading.value || saving.value || sending.value || reading.value) return
  const token = ++revision
  loading.value = true
  problem.value = ''
  try {
    const saved = await api.DatabaseAssistantConfig()
    if (!disposed && token === revision) configured(saved)
  } catch (reason) {
    if (!disposed && token === revision) problem.value = assistantProblem(reason)
  } finally { loading.value = false }
}
onMounted(reload)

function edit() {
  if (loading.value || sending.value) return
  forgetTicket()
  answer.value = problem.value = note.value = ''
  reviewed.value = false
  mode.value = 'compose'
}
function choose(next: AssistantAction) {
  if (loading.value || mode.value !== 'compose' || next !== 'generate' && !!selected.problem) return
  action.value = next
  problem.value = note.value = ''
}

async function prepare() {
  if (!ready.value || !config.value || disposed) return
  const token = ++revision
  const input = assistantInput(config.value.revision, action.value, question.value, sql.value, useDialect.value ? props.engine : '', picks.value)
  loading.value = true
  problem.value = note.value = ''
  try {
    const check = await api.DatabaseAssistantPreview(input)
    if (disposed || revision !== token) { cancelRemote(check.id); return }
    if (check.endpoint !== config.value.endpoint || check.model !== config.value.model || check.hasKey !== config.value.hasKey ||
      check.timeout !== config.value.timeout || check.expires <= Date.now() || !check.id || !check.payload) {
      cancelRemote(check.id)
      problem.value = '设置或预览已失效，请刷新模型设置并重新预览。'
      return
    }
    current.value = { input, preview: check }
    approved.value = false
    mode.value = 'confirm'
    expires = setTimeout(() => {
      if (disposed || sending.value || current.value?.preview.id !== check.id) return
      edit()
      problem.value = '预览已过期，请重新预览。'
    }, Math.max(0, check.expires - Date.now()))
  } catch (reason) {
    if (revision === token) problem.value = assistantProblem(reason)
  } finally { if (revision === token) loading.value = false }
}

async function send() {
  if (!canSend.value || !current.value || disposed) return
  const { preview: check, input } = current.value
  if (check.expires <= Date.now()) { edit(); problem.value = '预览已过期，请重新预览。'; return }
  const token = ++revision
  clearTimeout(expires)
  sending.value = true
  approved.value = false
  try {
    const output = await api.DatabaseAssistantSend(input, check.id, true)
    if (revision !== token || disposed) return
    answer.value = output
    reviewed.value = false
    mode.value = 'answer'
  } catch (reason) {
    if (revision !== token || disposed) return
    mode.value = 'compose'
    problem.value = assistantProblem(reason)
  } finally {
    if (revision === token) { sending.value = false; forgetTicket(false) }
  }
}
function stop() {
  if (!sending.value) return
  revision++
  sending.value = false
  edit()
  note.value = '已请求停止。已发送的内容无法撤回。'
}
function review() {
  if (!canReview.value || disposed) return
  const query = draft.value, title = action.value === 'explain' ? 'SQL 解释 · 注释' : 'SQL 建议 · 待审查'
  disposed = true
  clear()
  emit('review', query, title)
}
</script>

<template>
  <Modal title="SQL 智能辅助" width="min(810px, calc(100vw - 36px))" :busy="saving" @close="close">
    <div class="assistant" @keydown.ctrl.stop @keydown.meta.stop>
      <header>
        <ShieldCheck :size="16" />
        <strong v-if="production" class="danger">生产环境</strong>
        <span>仅本次内容 · 发送前预览 · 不执行 SQL</span>
        <span class="space" />
        <button v-if="config && mode === 'compose'" type="button" :disabled="loading || reading"
          @click="problem = note = ''; mode = 'config'">模型设置</button>
      </header>
      <p v-if="!config && loading" role="status">正在读取本机设置…</p>
      <template v-if="config">
        <AssistantSettings v-if="mode === 'config'" :key="config.revision" :config="config"
          @busy="saving = $event" @updated="configured" @back="edit" @reload="reload" />
        <template v-else>
          <div class="destination">
            <div><b>{{ config.model }}</b> · {{ config.timeout }} 秒 · {{ config.hasKey ? '使用保存的 Bearer 密钥' : '无需密钥' }}</div>
            <code aria-label="请求目标">POST {{ config.endpoint }}</code>
            <small v-if="config.endpoint.startsWith('http://')" class="danger">本机 HTTP 使用明文传输，请确认该端口由受信任的服务监听。</small>
          </div>
          <template v-if="mode === 'compose'">
            <div class="buttons tasks" role="group" aria-label="辅助任务">
              <button v-for="item in choices" :key="item.id" type="button" :aria-pressed="action === item.id"
                :disabled="loading || item.id !== 'generate' && !!selected.problem" @click="choose(item.id)">{{ item.label }}</button>
            </div>
            <small v-if="selected.problem">{{ selected.problem }}</small>
            <label v-if="generating">查询需求
              <textarea v-model="question" aria-label="查询需求" rows="4" spellcheck="false" autocomplete="off" maxlength="4096"
                placeholder="例如，统计每个地区近七天的订单数，按数量降序排列" :disabled="loading" />
            </label>
            <label v-else>待发送的 SQL 选区
              <textarea v-model="sql" aria-label="待发送的 SQL 选区" rows="6" spellcheck="false" autocomplete="off" maxlength="24576" :disabled="loading" />
            </label>
            <small v-if="!generating && selected.masked">选区副本已移除注释或用 ? 替换部分字面量。请检查列名和语义，原脚本不变。</small>
            <small :class="{ danger: bytes > maxBytes }">{{ bytes }} / {{ maxBytes }} 字节 · 请自行移除凭据、业务值和隐私信息。选区或需求中写出的对象名也会发送。</small>
            <fieldset :disabled="loading">
              <label class="check">
                <input v-model="useDialect" type="checkbox" aria-label="附加 SQL 方言" />附加 SQL 方言 · {{ engineNames[engine] || engine }}
              </label>
              <AssistantSchema v-model="picks" :tables="tables" :blocked="blocked || loading" :load-description="loadDescription" @reading="reading = $event" />
            </fieldset>
            <div class="buttons">
              <small>不会自动附加脚本、结果、历史或数据库连接信息。</small>
              <span class="space" />
              <button type="button" class="primary" :disabled="!ready" @click="prepare">{{ loading ? '正在预览' : '预览发送内容' }}</button>
            </div>
          </template>
          <template v-else-if="mode === 'confirm' && preview">
            <strong>最终请求正文 · JSON · {{ encodedSize(preview.payload) }} 字节</strong>
            <pre aria-label="最终请求正文">{{ preview.payload }}</pre>
            <small>密钥仅用于此接口的认证头。模型服务可能保留请求或产生费用。请核对上方服务地址、模型和全部内容，确认仅本次有效。</small>
            <label v-if="!sending" class="check">
              <input v-model="approved" type="checkbox" aria-label="同意本次发送" />
              我已核对目标及内容，同意将本次请求发送给上述服务
            </label>
            <div class="buttons">
              <template v-if="sending">
                <span role="status">正在等待模型回复…</span>
                <span class="space" />
                <button type="button" @click="stop">停止请求</button>
              </template>
              <template v-else>
                <button type="button" @click="edit">返回编辑</button>
                <span class="space" />
                <button type="button" class="primary" :disabled="!canSend" @click="send">确认发送</button>
              </template>
            </div>
          </template>
          <template v-else-if="mode === 'answer'">
            <strong>模型回复 · 纯文本预览</strong>
            <pre aria-label="模型回复">{{ answer }}</pre>
            <small class="danger">模型可能给出错误或不安全的建议。请核对语义、权限、占位符和执行成本。新页使用正常的本地草稿设置。</small>
            <small v-if="!draft">未识别为单条可审查的只读查询，仅供预览。</small>
            <small v-else-if="blocked">会话正在使用或处于事务中，暂不新建 SQL 页。</small>
            <label v-if="draft" class="check">
              <input v-model="reviewed" type="checkbox" aria-label="确认人工审查" />
              {{ action === 'explain' ? '将解释逐行添加为注释' : '我会在新 SQL 页中人工审查查询' }}
            </label>
            <div class="buttons">
              <button type="button" @click="edit">返回编辑</button>
              <span class="space" />
              <button type="button" class="primary" :disabled="!canReview" @click="review">送到新 SQL 页审查 <ArrowRight :size="14" /></button>
            </div>
          </template>
        </template>
      </template>
      <p v-if="note" role="status">{{ note }}</p>
      <div v-if="problem" class="buttons">
        <p class="danger" role="alert">{{ problem }}</p>
        <button type="button" :disabled="loading || reading" @click="reload">重新加载设置</button>
      </div>
    </div>
  </Modal>
</template>

<style scoped>
.assistant { display: grid; grid-template-columns: minmax(0,1fr); gap: 12px; max-height: min(705px, calc(100dvh - 150px)); padding: 2px 5px 2px 2px; color: var(--text); font-size: 13px; line-height: 1.6; overflow: auto; overflow-wrap: anywhere; }
header, .assistant :deep(.buttons), .assistant :deep(.check) { display: flex; align-items: center; gap: 8px; }
header, .assistant :deep(.buttons) { flex-wrap: wrap; }
header { color: var(--accent-dark); }
.assistant :deep(.space) { flex: 1; }
.assistant :deep(p), pre, fieldset { margin: 0; }
.assistant :deep(small) { color: var(--muted); font-size: 12px; }
.assistant :deep(.danger) { color: var(--danger, #b43825); }
.assistant :deep(button), .assistant :deep(input:not([type=checkbox])), .assistant :deep(select), textarea { padding: 7px 10px; border: 1px solid var(--line); border-radius: 6px; background: var(--surface); color: inherit; font: inherit; }
.assistant :deep(input:not([type=checkbox])), .assistant :deep(select), textarea { display: block; width: 100%; min-width: 0; box-sizing: border-box; }
.assistant :deep(button) { cursor: pointer; display: inline-flex; gap: 6px; align-items: center; padding: 5px 10px; }
.assistant :deep(button:hover:not(:disabled)), .tasks button[aria-pressed=true] { color: var(--accent-dark); background: #f2efff; border-color: #c7c1f7; }
.assistant :deep(button.primary) { color: white; background: var(--accent); border-color: transparent; }
.assistant :deep(button:disabled), .assistant :deep(input:disabled) { opacity: .53; cursor: default; }
.assistant :deep(input[type=checkbox]) { margin: 0; accent-color: var(--accent); flex: none; }
.destination, pre { padding: 10px 12px; border-radius: 7px; background: #f5f6fb; }
.destination code { display: block; user-select: text; }
pre { user-select: text; font-size: 12px; white-space: pre-wrap; max-height: 35vh; overflow: auto; tab-size: 2; }
fieldset { border: 0; padding: 0; display: grid; gap: 9px; min-width: 0; }
textarea { resize: vertical; min-height: 90px; max-height: 30vh; margin-top: 4px; }
</style>
