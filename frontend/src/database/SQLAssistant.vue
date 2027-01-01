<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { InputInstance } from 'element-plus'
import {
  ArrowLeft, ArrowUp, ChevronDown, ChevronRight, Code2, History, Layers, LoaderCircle, Plus,
  Settings2, Sparkles, Square, SquarePen, Table2, X,
} from 'lucide-vue-next'
import type { DatabaseAssistantConfig, DatabaseAssistantThreadInfo, DatabaseAssistantTurn } from '../../bindings/work-studio/internal/studio/models'
import type { DBObject, Response } from './api'
import type { AssistantComposerState } from './assistant'
import { assistantCommands, commandToken } from './assistantCommands'
import { assistantScenes, availableFollowups, sceneLabel, type AssistantAction } from './assistantScenes'
import { engineNames } from './engineTemplate'
import { useAssistantChat } from './useAssistantChat'
import { useAssistantComposer } from './useAssistantComposer'
import { useAssistantTables, type AssistantTableSource } from './useAssistantTables'
import AssistantSettings from './AssistantSettings.vue'
import AssistantSchema from './AssistantSchema.vue'
import AssistantTurn from './AssistantTurn.vue'
import AssistantScenes from './AssistantScenes.vue'
import AssistantHistory from './AssistantHistory.vue'

const props = defineProps<{
  engine: string; profileId: string; catalog: string; schema: string; production: boolean; tables: DBObject[]; blocked: boolean
  lookup?: AssistantTableSource['lookup']; revision?: number
  selection: string | null; hasSelection?: boolean; editorId?: string | number; reference?: { table: DBObject }
  draft?: AssistantComposerState
  loadDescription: (table: DBObject) => Promise<Response>
  readSelection?: () => string | null; readStatement?: () => string | null
}>()
const emit = defineEmits<{ close: []; review: [sql: string, title: string]; remember: [draft?: AssistantComposerState] }>()
type Mode = 'chat' | 'config' | 'history' | 'schema' | 'scenes'
const mode = ref<Mode>('chat')
const adding = ref(false), saving = ref(false), initialized = ref(false)
const composer = ref<InputInstance>(), log = ref<HTMLElement>(), visible = ref(8)
const {
  config, configured, thread, threads, turns, unsaved, loading, pending, problem, busy,
  loadConfig, clearThread, openThread, listThreads, removeThread, send, stop, dispose,
} = useAssistantChat(props)
const {
  action, question, sql, masked, expanded, useDialect, picks, fields, tableNames, reading, note, limit, ready,
  input, attach, detach, resetDraft, restore, reuse, loadFields, chooseTable,
} = useAssistantComposer(props)
// Never queue network requests. During a call, edits belong to the next
// question, independent of the immutable request and its retryable draft.
const followup = ref('')
const writing = computed({
  get: () => pending.value ? followup.value : question.value,
  set: (value: string) => { if (pending.value) followup.value = value; else question.value = value },
})
const locked = computed(() => busy.value || !!reading.value || saving.value)
const canSend = computed(() => configured.value && !locked.value && ready.value && mode.value === 'chat' && !commands.value && mention.value === undefined)
const latest = computed(() => turns.value.at(-1))
const recent = computed(() => turns.value.slice(-visible.value))
const followups = computed(() => availableFollowups(latest.value?.action || 'chat', latest.value?.answer || ''))
const initialActions = computed<AssistantAction[]>(() => sql.value ? ['explain', 'optimize', 'debug', 'review'] :
  picks.value.length ? ['generate', 'dictionary', 'report', 'quality'] : ['generate', 'create_table', 'report', 'debug'])
const host = computed(() => {
  try { return new URL(config.value?.endpoint ?? '').host } catch { return '' }
})
const placeholder = computed(() => pending.value ? '可以先写下一条问题，不会自动发送…' :
  action.value !== 'chat' ? assistantScenes[action.value].hint :
  sql.value ? '想了解这段 SQL 的哪些细节？' : latest.value ? '继续追问，或提出新需求…' : assistantScenes.chat.hint)
const hint = computed(() => {
  if (reading.value) return '正在读取所选表的字段…'
  if (limit.value) return limit.value
  if (mention.value !== undefined && !commands.value) return picks.value.length >= 8 ? '最多选择 8 张表。' :
    searching.value ? '正在搜索表名…' : '输入表名搜索，Esc 退出选表。'
  if (note.value) return note.value
  if ((action.value === 'explain' || action.value === 'optimize') && !sql.value) return '请先引用选区或当前语句。'
  return ''
})
let disposed = false
function focus() { void nextTick(() => { if (!disposed && mode.value === 'chat') composer.value?.focus?.() }) }
function scrollLatest(answer = false) {
  void nextTick(() => {
    const el = log.value
    if (!el) return
    const start = answer && el.querySelector<HTMLElement>('.turn:last-of-type .source')
    if (start) {
      // Show the start of a long answer, or the whole turn if it fits.
      el.scrollTop += start.getBoundingClientRect().top - el.getBoundingClientRect().top - 10
    } else el.scrollTop = el.scrollHeight
  })
}
function earlier() {
  const el = log.value
  if (!el) return
  const top = el.scrollTop, height = el.scrollHeight
  visible.value += 8
  void nextTick(() => { el.scrollTop = top + el.scrollHeight - height })
}
function remember() {
  if (!initialized.value || !config.value || !configured.value) return
  // Keep drafts only in the currently mounted database session. The model
  // configuration and the thread version must still match when reopening.
  emit('remember', {
    revision: config.value.revision, threadId: thread.value.id, version: thread.value.version,
    action: action.value, question: question.value, followup: followup.value, sql: sql.value, masked: masked.value, useDialect: useDialect.value,
    tables: input(config.value.revision).tables,
  })
}
function close() {
  if (disposed || saving.value) return
  remember()
  disposed = true
  dispose()
  emit('close')
}
onBeforeUnmount(() => { if (!disposed) remember(); disposed = true })

function back() {
  mode.value = 'chat'
  if (!reading.value) focus()
}
function escape(event: KeyboardEvent) {
  if (event.isComposing || event.defaultPrevented || saving.value) return
  if (mode.value === 'chat' || !configured.value) close()
  else back()
}
function shortcutKey(event: KeyboardEvent) {
  if (event.isComposing || event.defaultPrevented || event.shiftKey || event.altKey || event.key.toLowerCase() !== 'j') return
  event.preventDefault()
  if (!event.repeat) close()
}
function settings(create: boolean) {
  if (locked.value) return
  problem.value = note.value = ''
  adding.value = create
  mode.value = 'config'
}
async function configure(model?: string, saved?: DatabaseAssistantConfig) {
  if (busy.value || reading.value) return
  const first = !initialized.value
  const previous = config.value
  const text = question.value, task = action.value, attachment = sql.value, wasMasked = masked.value
  const next = await loadConfig(model, saved)
  if (!next || disposed) return
  adding.value = false
  if (!configured.value) {
    clearThread()
    mode.value = 'config'
    return
  }
  mode.value = 'chat'
  if (!first && previous?.id === next.id && previous.endpoint === next.endpoint && previous.model === next.model) {
    // A name, timeout or credential edit keeps the active conversation and
    // the current field checkboxes, including fields the user disabled.
    problem.value = ''
    focus()
    scrollLatest()
    return
  }
  clearThread()
  const draft = first && props.draft?.revision === next.revision ? props.draft : undefined
  const result = draft && !draft.threadId ? undefined : await openThread(draft?.threadId)
  if (disposed) return
  const same = draft && draft.version === (result?.version || '') && draft.threadId === (result?.id || '')
  restore(result, same ? draft : undefined)
  if (first) followup.value = draft?.followup || ''
  if (draft && !same) {
    question.value = draft.question
    action.value = draft.action
    sql.value = draft.sql
    masked.value = draft.masked
    note.value = '对话已变化，保留了未发送的问题和 SQL。'
  } else if (!first) {
    // Only the visible, unsent question follows a model switch. Saved
    // conversation and schema context always come from the new target.
    question.value = text
    action.value = task
    sql.value = attachment
    masked.value = wasMasked
  } else if (!props.reference && (props.selection === null || props.selection.trim())) attach(props.selection)
  if (first && props.reference) chooseTable(props.reference.table)
  initialized.value = true
  visible.value = 8
  scrollLatest()
  focus()
}
onMounted(() => configure())
watch(() => props.reference, value => {
  if (!value || !initialized.value || !configured.value) return
  if (locked.value || mode.value === 'config') { note.value = '请在当前操作完成后再引用表。'; return }
  back()
  chooseTable(value.table)
})
watch(() => props.editorId, () => { if (!pending.value && sql.value) detach() })

function start() {
  if (locked.value || !configured.value) return
  clearThread()
  followup.value = ''
  restore()
  visible.value = 8
  back()
}
async function history() {
  if (locked.value) return
  if (mode.value === 'history') { back(); return }
  if (await listThreads()) mode.value = 'history'
}
async function open(id: string) {
  if (locked.value) return
  const result = await openThread(id)
  if (!result || disposed) return
  followup.value = ''
  restore(result)
  visible.value = 8
  back()
  scrollLatest()
}
async function reloadVersion() {
  if (locked.value) return
  const current = await openThread(thread.value.id)
  if (disposed) return
  if (current) note.value = '已加载最新对话，未发送的问题和引用仍保留。'
  else if (problem.value.includes('对话已更新')) {
    clearThread()
    note.value = '原对话已过期或被删除，下一次发送会新建对话。'
  } else return
  back()
  scrollLatest()
}
async function remove(item: DatabaseAssistantThreadInfo) {
  if (locked.value) return
  if (await removeThread(item) && item.id === thread.value.id) { clearThread(); followup.value = ''; restore() }
}

function takeFollowup(manual = false) {
  resetDraft()
  question.value = followup.value
  followup.value = ''
  problem.value = ''
  if (manual) focus()
}
async function submit() {
  if (disposed || !canSend.value || !config.value) return
  note.value = ''
  const request = send(input(config.value.revision))
  scrollLatest()
  focus()
  const result = await request
  if (disposed) return
  if (result) {
    takeFollowup()
    if (result.saved && !result.turn.contextTurns && result.retained > 1) note.value = '上轮内容过长，本次未附带历史。'
    scrollLatest(true)
  }
}
const commandIndex = ref(0), dismissed = ref(true), commandsNode = ref<HTMLElement>()
const tableFilter = ref('')
const mention = computed(() => {
  if (dismissed.value || locked.value || mode.value !== 'chat') return
  const token = commandToken(question.value)
  return token?.[1] === '@' ? token[2] : undefined
})
const { tables: candidates, searching } = useAssistantTables(props, () =>
  mode.value === 'schema' ? tableFilter.value.trim() : picks.value.length < 8 ? mention.value : undefined)
const commands = computed(() => !dismissed.value && !locked.value && mode.value === 'chat' ?
  assistantCommands(question.value, candidates.value, picks.value) : undefined)
watch(commands, () => { commandIndex.value = 0 })
watch(commandIndex, () => {
  commandsNode.value?.children[commandIndex.value]?.scrollIntoView?.({ block: 'nearest' })
}, { flush: 'post' })
function complete(index: number) {
  const list = commands.value, item = list?.choices[index]
  if (!list || !item) return
  const before = question.value.slice(0, -list.remove)
  dismissed.value = true
  question.value = before
  if ('table' in item) {
    chooseTable(item.table)
    focus()
  } else selectScene(item.action, item.example ? before + item.example : undefined)
}
function enter(event: Event | KeyboardEvent) {
  if (!('key' in event) || event.shiftKey || event.isComposing || event.keyCode === 229 || event.defaultPrevented) return
  if (event.key === 'Escape' && mention.value !== undefined) {
    event.preventDefault()
    event.stopPropagation()
    dismissed.value = true
    return
  }
  if (commands.value && ['Enter', 'Tab', 'ArrowDown', 'ArrowUp', 'Escape'].includes(event.key)) {
    event.preventDefault()
    event.stopPropagation()
    const n = commands.value.choices.length
    if (event.key === 'Escape') dismissed.value = true
    else if (event.key === 'ArrowDown') commandIndex.value = (commandIndex.value + 1) % n
    else if (event.key === 'ArrowUp') commandIndex.value = (commandIndex.value + n - 1) % n
    else if (!event.repeat) complete(commandIndex.value)
    return
  }
  if (event.key !== 'Enter') return
  event.preventDefault()
  if (!event.repeat) void submit()
}
function cancel() {
  stop()
  note.value = '已请求停止，已发送的内容无法撤回。'
  focus()
}
function selectScene(next: AssistantAction, example?: string) {
  if (locked.value) return
  problem.value = note.value = ''
  action.value = next
  if (example) question.value = example
  back()
}
function shortcut(next: AssistantAction) {
  if (locked.value) return
  const direct = !question.value.trim() && (!!sql.value && ['explain', 'optimize', 'debug', 'review'].includes(next) ||
    next === 'dictionary' && !!picks.value.length)
  selectScene(next)
  if (direct) void submit()
}
function follow(text: string) {
  if (locked.value || question.value || sql.value) return
  selectScene('chat', text)
  void submit()
}
function repeat(turn: DatabaseAssistantTurn) {
  if (locked.value) return
  reuse(turn)
  problem.value = ''
  back()
}
</script>

<template>
  <aside class="sql-assistant" aria-label="SQLAI助手" @keydown.ctrl.stop="shortcutKey" @keydown.meta.stop="shortcutKey" @keydown.esc.stop="escape">
    <header>
      <Sparkles :size="16" /><strong>SQLAI助手</strong><small v-if="production" class="danger">生产</small>
      <span class="space" />
      <template v-if="configured && mode !== 'config'">
        <el-button class="db-btn" title="新对话" aria-label="新对话" :disabled="locked" @click="start"><SquarePen :size="15" /></el-button>
        <el-button class="db-btn" title="历史对话" aria-label="历史对话" :class="{ picked: mode === 'history' }"
          :disabled="locked" @click="history"><History :size="16" /></el-button>
        <el-button class="db-btn" title="模型设置" aria-label="模型设置" :disabled="locked" @click="settings(false)"><Settings2 :size="15" /></el-button>
      </template>
      <el-button class="db-btn" title="关闭 SQLAI助手 (Esc)" aria-label="关闭 SQLAI助手" :disabled="saving" @click="close"><X :size="16" /></el-button>
    </header>
    <div v-if="mode === 'config' && config" class="pane">
      <AssistantSettings :key="config.revision" :config="config" :create="adding"
        @busy="saving = $event" @updated="configure(undefined, $event)" @back="back" @reload="configure()" />
    </div>
    <template v-else-if="config && configured">
      <div class="models">
        <el-select :model-value="config.id" aria-label="切换模型" :disabled="locked" @update:model-value="configure">
          <el-option v-for="p in config.profiles" :key="p.id" :value="p.id" :label="p.name || p.model">
            <div class="model-option" :title="p.endpoint"><b class="truncate">{{ p.name || p.model }}</b>
              <span class="truncate">{{ p.name ? p.model + ' · ' : '' }}{{ p.endpoint }}</span>
            </div>
          </el-option>
        </el-select>
        <small class="truncate" aria-label="请求目标" :title="config.model + ' · ' + config.endpoint + ' · 超时 ' + config.timeout + ' 秒'">{{ host }}</small>
        <el-button class="db-btn" :disabled="locked || (config.profiles?.length || 0) >= 32" @click="settings(true)"
          aria-label="新增模型" title="新增模型"><Plus :size="15" /></el-button>
      </div>
      <div v-if="mode !== 'chat'" class="back">
        <el-button text @click="back"><ArrowLeft :size="14" />返回对话</el-button>
        <strong>{{ mode === 'schema' ? '选择表和字段' : mode === 'history' ? '历史对话' : '全部场景' }}</strong>
      </div>
      <div v-if="mode === 'history'" class="pane">
        <AssistantHistory :threads="threads" :current="thread.id" :busy="locked" @remove="remove" @open="open" />
      </div>
      <div v-else-if="mode === 'schema'" class="pane">
        <AssistantSchema v-model="picks" v-model:filter="tableFilter" :tables="candidates" :searching="searching" :count="fields" :blocked="blocked" :reading="reading"
          @choose="chooseTable" @fields="loadFields" />
      </div>
      <AssistantScenes v-else-if="mode === 'scenes'" class="pane" :active="action" :has-question="!!question" @select="selectScene" />
      <div v-show="mode === 'chat'" ref="log" class="pane transcript" role="log" aria-label="SQL 对话" aria-live="polite">
        <template v-if="!turns.length && !pending && !loading">
          <section class="welcome">
            <strong>{{ sql ? '这段 SQL 需要什么帮助？' : picks.length ? '想用这些表做什么？' : '今天想查什么？' }}</strong>
            <small>{{ sql && !question.trim() ? '点击下方任务直接发送已引用的 SQL。' : '直接描述需求，也可以先选一个场景。' }}</small>
            <div class="cards">
              <el-button v-for="id in initialActions" :key="id" :disabled="locked" :aria-pressed="action === id"
                :title="assistantScenes[id].hint" @click="shortcut(id)">{{ sceneLabel(id) }}</el-button>
            </div>
            <el-button link type="primary" :disabled="locked" @click="mode = 'scenes'">全部场景和示例<ChevronRight :size="14" /></el-button>
          </section>
        </template>
        <el-button v-if="visible < turns.length" text @click="earlier">查看更早的对话（{{ turns.length - visible }} 轮）</el-button>
        <AssistantTurn v-for="(turn, i) in recent" :key="thread.id + '-' + (turns.length - recent.length + i) + '-' + turn.at"
          :turn="turn" :engine="engine" :blocked="blocked" :busy="locked" :unsaved="unsaved.includes(turn)" @reuse="repeat(turn)"
          @review="(sql, title) => emit('review', sql, title)" />
        <div v-if="pending" class="awaiting">
          <p>{{ pending.question || sceneLabel(pending.action) }}</p>
          <small role="status"><LoaderCircle class="spinning" :size="14" />正在生成回复…</small>
        </div>
        <div v-else-if="latest && !question && action === 'chat' && sql" class="buttons follow">
          <el-button v-for="id in initialActions" :key="id" :disabled="locked" :title="'发送并' + sceneLabel(id)" @click="shortcut(id)">{{ sceneLabel(id) }}</el-button>
        </div>
        <div v-else-if="latest && !unsaved.includes(latest) && !question && action === 'chat' && !sql" class="buttons follow">
          <el-button v-for="text in followups" :key="text" :disabled="locked" :title="'发送追问 · ' + text" @click="follow(text)">{{ text }}</el-button>
        </div>
      </div>
    </template>
    <div v-if="loading" class="notice" role="status">正在加载本机设置和对话…</div>
    <div v-if="problem" class="notice danger" role="alert">
      <span>{{ problem }}</span>
      <el-button v-if="problem.includes('对话已更新')" link :disabled="locked" @click="reloadVersion">重新加载对话</el-button>
      <el-button v-else-if="canSend && !problem.includes('模型设置')" link @click="submit">重新发送</el-button>
      <el-button v-else link :disabled="locked" @click="configure()">重新加载设置</el-button>
      <el-button class="db-btn" aria-label="关闭错误提示" @click="problem = ''"><X :size="13" /></el-button>
    </div>
    <div v-if="commands" ref="commandsNode" class="choices" role="listbox" aria-label="快捷输入">
      <el-button v-for="(item, index) in commands.choices" :key="index" text role="option" :aria-selected="index === commandIndex"
        :aria-label="'选择 ' + item.label" :title="item.detail" :tabindex="-1" @mousedown.prevent @click="complete(index)">
        <Table2 v-if="'table' in item" :size="14" /><Layers v-else :size="14" />
        <b class="truncate">{{ item.label }}</b><small class="truncate">{{ item.detail }}</small>
      </el-button>
    </div>
    <footer v-if="configured && mode === 'chat'" class="composer">
      <div v-if="hint" class="notice" :class="{ danger: limit }" role="status">
        <span>{{ hint }}</span>
        <el-button v-if="note" class="db-btn" aria-label="关闭提示" @click="note = ''"><X :size="13" /></el-button>
      </div>
      <div class="buttons context">
        <el-checkbox v-model="useDialect" :disabled="busy" aria-label="附带方言" title="附带当前数据库方言">
          {{ engineNames[engine] || engine }}
        </el-checkbox>
        <el-button text :class="{ selected: !!picks.length }" :disabled="busy" aria-label="选择表和字段"
          :title="tableNames || '引用表名、字段和类型'" @click="mode = 'schema'">
          <Table2 :size="13" />{{ picks.length ? picks.length + ' 表 · ' + fields + ' 字段' : '表和字段' }}
        </el-button>
        <el-button v-if="readSelection || readStatement" text :disabled="busy" aria-label="引用 SQL"
          title="只引用选区或光标所在的一条语句，打开后可修改" @click="attach(); focus()">
          <Code2 :size="14" />{{ sql ? '更新引用' : hasSelection ? '引用选区' : '当前语句' }}
        </el-button>
      </div>
      <div v-if="picks.length" class="buttons picked-tables">
        <el-button v-for="item in picks" :key="item.table.name" text :disabled="locked" :title="'移除 ' + item.table.name"
          :aria-label="'移除表 ' + item.table.name" @click="picks = picks.filter(p => p !== item)">
          <span class="truncate">{{ item.table.name }}</span><X :size="12" />
        </el-button>
      </div>
      <div class="compose-box">
        <div v-if="!pending && followup" class="attachment">
          <el-button text class="show-sql" title="用已写好的下一条问题替换当前草稿" aria-label="使用下一条草稿" @click="takeFollowup(true)">
            <ChevronRight :size="13" /><span>下一条草稿</span><span class="truncate">{{ followup }}</span>
          </el-button>
          <el-button class="db-btn" aria-label="清除下一条草稿" @click="followup = ''"><X :size="13" /></el-button>
        </div>
        <div v-if="sql && !pending" class="attachment">
          <el-button text class="show-sql" :aria-expanded="expanded" aria-label="查看引用 SQL" @click="expanded = !expanded">
            <ChevronDown v-if="expanded" :size="13" /><ChevronRight v-else :size="13" />
            <span>{{ masked ? '已部分脱敏' : 'SQL' }}</span><code class="truncate">{{ sql }}</code>
          </el-button>
          <el-button class="db-btn" :disabled="busy" aria-label="移除引用" title="移除引用" @click="detach"><X :size="13" /></el-button>
        </div>
        <el-input v-if="expanded && !pending" v-model="sql" type="textarea" aria-label="引用 SQL 副本" maxlength="24576" :disabled="busy"
          :rows="3" spellcheck="false" resize="none" @input="masked = false" />
        <el-input ref="composer" v-model="writing" type="textarea" aria-label="输入问题" :placeholder="placeholder"
          :autosize="{ minRows: 2, maxRows: 6 }" maxlength="16385" resize="none" autocomplete="off" spellcheck="false" :disabled="loading"
          @keydown="enter" @input="note = ''; problem = ''; dismissed = false" />
        <div class="tools">
          <el-button v-if="!pending" text :disabled="locked" :class="{ selected: action !== 'chat' }" aria-label="选择场景" @click="mode = 'scenes'">
            <Layers :size="14" />{{ action === 'chat' ? '场景' : sceneLabel(action) }}<ChevronDown :size="12" />
          </el-button>
          <el-button v-if="!pending && action !== 'chat'" class="db-btn" :disabled="busy" aria-label="切回自由问答" title="切回自由问答" @click="selectScene('chat')"><X :size="13" /></el-button>
          <small v-if="pending">正在生成，可提前写下追问</small>
          <span class="space" />
          <small v-if="!pending" class="keys">Shift + Enter 换行</small>
          <el-button v-if="pending" class="submit" type="primary" aria-label="停止生成" title="停止生成" @click="cancel"><Square :size="14" fill="currentColor" /></el-button>
          <el-button v-else class="submit" type="primary" :disabled="!canSend" aria-label="发送" title="发送 (Enter)" @click="submit"><ArrowUp :size="17" /></el-button>
        </div>
      </div>
      <small class="privacy" title="发送问题、引用的 SQL、所选方言和结构，以及最近最多 8 轮问答。请移除隐私数据。回复不会自动执行。">
        {{ turns.length ? '追问最多参考 8 轮' : '请先移除敏感信息' }} · 本机加密保存 · 不自动执行
      </small>
    </footer>
  </aside>
</template>

<style scoped>
.sql-assistant { display: flex; flex-direction: column; min-height: 0; min-width: 0; overflow: hidden; background: white;
  color: var(--text); font-size: 13px; line-height: 1.55; container-type: inline-size; }
.pane { flex: 1; min-height: 0; overflow: auto; overflow-wrap: anywhere; overscroll-behavior: contain; padding: 12px; }
header, .models, .back, .notice, .tools, .attachment, .sql-assistant :deep(.buttons) { display: flex; align-items: center; gap: 6px; }
.sql-assistant :deep(.buttons) { flex-wrap: wrap; }
header { gap: 4px; color: var(--accent-dark); padding: 4px 6px 4px 12px; border-bottom: 1px solid var(--line); background: #f8f9fd; }
header strong { white-space: nowrap; }
.sql-assistant .db-btn { flex: 0 0 auto; height: 26px; width: 26px; padding: 0; }
.sql-assistant :deep(.space) { flex: 1; }
.sql-assistant :deep(.ep-button + .ep-button) { margin-left: 0; }
.sql-assistant :deep(.ep-button > span) { gap: 4px; }
.sql-assistant :deep(small) { color: var(--muted); font-size: 12px; }
.sql-assistant :deep(.danger) { color: var(--danger, #b43825); }
.models { padding: 8px 10px; border-bottom: 1px solid var(--line); }
.models .ep-select { min-width: 0; flex: 1 1 52%; }
.models small { max-width: 40%; }
.model-option { display: flex; align-items: center; gap: 8px; max-width: min(540px, 68vw); }
.model-option b { max-width: 60%; font-weight: 550; }
.model-option span { flex: 1; font-size: 12px; color: var(--muted); }
.back { justify-content: space-between; padding: 5px 14px 0 3px; }
.back button { color: var(--accent-dark); font-size: 13px; }
.transcript { display: grid; grid-template-columns: minmax(0,1fr); align-content: start; gap: 18px; }
.welcome { display: grid; grid-template-columns: minmax(0,1fr); gap: 5px; margin: clamp(4px, 5vh, 42px) 4px 0; }
.welcome strong { font-size: 17px; font-weight: 600; }
.welcome .cards { margin-block: 9px; }
.welcome .ep-button.is-link { font-size: 13px; justify-self: start; }
.sql-assistant :deep(.cards) { display: grid; grid-template-columns: repeat(2,minmax(0,1fr)); gap: 7px; }
.sql-assistant :deep(.cards .ep-button) { padding-inline: 4px; font-size: 13px; }
.awaiting p { white-space: pre-wrap; background: #efedff; padding: 8px 12px; border-radius: 12px; width: fit-content; max-width: 94%; margin: 0 0 10px auto; }
.awaiting small { display: flex; gap: 6px; align-items: center; }
.spinning { animation: spin 1s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
@media (prefers-reduced-motion: reduce) { .spinning { animation: none; } }
.notice { padding: 5px 10px; background: #faf9ff; font-size: 12px; overflow-wrap: anywhere; }
.notice span { flex: 1; }
.choices { padding: 5px 8px; overflow: auto; max-height: 33%; border-block: 1px solid var(--line); background: #fafbff; }
.choices .ep-button { width: 100%; padding-inline: 8px; font-size: 13px; justify-content: start; display: flex; }
.choices :deep(.ep-button > span) { width: 100%; min-width: 0; }
.choices [aria-selected=true], .picked-tables .ep-button { background: #eeecff; color: var(--accent-dark); }
.choices b { font-weight: 550; max-width: 62%; }
.choices small { flex: 1; text-align: left; margin-left: 8px; }
.picked-tables { padding-bottom: 5px; max-height: 86px; overflow: auto; }
.picked-tables .ep-button { max-width: 100%; }
.picked-tables :deep(.ep-button > span) { min-width: 0; }
.composer { padding: 5px 10px 7px; max-height: 65%; overflow: auto; border-top: 1px solid var(--line); }
.context { padding: 0 1px 4px; }
.context .ep-checkbox { height: 27px; margin: 0 3px 0 0; }
.context :deep(.ep-checkbox__label) { padding-left: 5px; font-size: 12px; }
.composer .ep-button.is-text, .follow .ep-button { padding-inline: 6px; font-size: 12px; height: 27px; }
.follow .ep-button { border-radius: 13px; padding-inline: 9px; }
.composer .ep-button.selected, .sql-assistant :deep(.cards button[aria-pressed=true]) { color: var(--accent-dark); background: #f2efff; border-color: #c7c1f7; }
.compose-box { border: 1px solid #d5d5e1; border-radius: 10px; padding: 5px; }
.compose-box:focus-within { border-color: var(--accent); box-shadow: 0 0 0 2px #6c5ce710; }
.compose-box :deep(.ep-textarea__inner) { line-height: 1.55; padding: 5px; box-shadow: none; font-size: 13px; }
.attachment { background: #f3f5fc; border-radius: 6px; }
.show-sql { min-width: 0; flex: 1; }
.show-sql :deep(> span) { display: grid; grid-template-columns: auto auto minmax(0,1fr); width: 100%; text-align: left; color: var(--accent-dark); }
.show-sql code { line-height: 1.5; color: var(--muted); }
.tools { gap: 3px; }
.tools .submit { height: 29px; width: 29px; border-radius: 8px; padding: 0; }
.keys { padding-right: 6px; }
.privacy { display: block; text-align: center; padding-top: 5px; font-size: 11px; }
@container (max-width: 355px) {
  .keys { display: none; }
  .context { gap: 3px; }
  .composer { padding-inline: 7px; }
  .pane { padding-inline: 9px; }
  header { gap: 2px; padding-inline: 6px; }
}
</style>
