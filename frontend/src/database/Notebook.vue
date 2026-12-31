<script setup lang="ts">
import { computed, onMounted, ref, shallowRef, watch } from 'vue'
import { ChevronRight, Copy, History, Pencil, Search, Settings2, Star, Trash2 } from 'lucide-vue-next'
import { copyText, errorText, useStudio } from '../studio'
import Modal from '../components/Modal.vue'
import { db, type Profile } from './api'
import type { QueryLog } from './workspace'
import type { Recovery } from './recovery'

type Page = 'history' | 'favorites' | 'new' | 'settings'
type Favorite = { name: string, sql: string, time: number, scope?: string }
const props = defineProps<{ profile: Profile, initial: Page, sql: string, history: QueryLog[], scope: string, origin: string, recovery: Recovery }>()
const emit = defineEmits<{ close: [], query: [sql: string, title?: string, origin?: string], clear: [] }>()
const store = useStudio()
const page = ref(props.initial)
const input = ref('')
const name = ref('')
const saving = ref(false)
const loading = ref(false)
const problem = ref('')
const loadError = ref('')
const favorites = ref<Favorite[]>([])
const candidate = ref(props.sql)
const source = ref(props.origin || props.scope)
const editing = ref<Favorite>()
const search = ref<HTMLInputElement>()
const clearPending = ref(false)
const deleting = ref<Favorite>()
const active = shallowRef<Favorite | QueryLog>()
const savedHistory = shallowRef<QueryLog[]>([])
const loadingHistory = ref(false)
const historyProblem = ref('')
let historyRequest = 0
const filters = ref({ status: '', date: '' })
const options = ref({ ...props.recovery.state.options })
const saved = computed(() => props.recovery.state.options)
const reduceRetention = computed(() => options.value.historyDays < saved.value.historyDays ||
  options.value.draftDays < saved.value.draftDays || (!!saved.value.historyDays && options.value.historyLimit < saved.value.historyLimit))
const confirmOptions = ref(false)
const visibleLimit = ref(80)
watch(options, () => { confirmOptions.value = false }, { deep: true })
const historyRows = computed(() => {
  const ids = new Set(props.history.map(row => row.id))
  return [...props.history, ...savedHistory.value.filter(row => !ids.has(row.id))]
})
const records = computed(() => {
  const needle = input.value.trim().toLowerCase()
  const { status, date } = filters.value
  const start = date ? new Date(date + 'T00:00:00') : null
  const end = start ? new Date(start.getFullYear(), start.getMonth(), start.getDate() + 1).getTime() : 0
  const items: (Favorite | QueryLog)[] = page.value === 'history' ? historyRows.value.filter(row =>
    (!status || !!row.error === (status === 'failed')) && (!start || (row.time >= start.getTime() && row.time < end))) : favorites.value
  return items.filter(item => !needle || item.sql.toLowerCase().includes(needle) || item.scope?.toLowerCase().includes(needle) ||
    ('name' in item ? item.name : item.error).toLowerCase().includes(needle))
})
watch(records, items => {
  visibleLimit.value = 80
  if (!active.value || !items.includes(active.value)) active.value = items[0]
  deleting.value = undefined
}, { immediate: true })
watch(active, () => { deleting.value = undefined })
watch(page, () => { input.value = ''; problem.value = ''; clearPending.value = false; confirmOptions.value = false })
async function readHistory() {
  if (loadingHistory.value) return
  const request = ++historyRequest
  loadingHistory.value = true
  historyProblem.value = ''
  try {
    const rows = await props.recovery.load()
    if (request === historyRequest) savedHistory.value = rows
  } catch (error) {
    if (request === historyRequest) historyProblem.value = errorText(error)
  } finally {
    if (request === historyRequest) loadingHistory.value = false
  }
}
watch(page, value => {
  if (value === 'history') void readHistory()
  else {
    // A response begun before a retention change must not repopulate the
    // list after the underlying rows have been deleted.
    historyRequest++
    loadingHistory.value = false
  }
  if (value === 'settings') options.value = { ...saved.value }
}, { immediate: true })
async function applyOptions() {
  if (reduceRetention.value && !confirmOptions.value) { confirmOptions.value = true; return }
  saving.value = true
  problem.value = ''
  try {
    await props.recovery.flush({ ...options.value })
    savedHistory.value = []
    page.value = 'history'
  } catch (error) { problem.value = errorText(error) }
  finally { saving.value = false }
}
async function clearHistory() {
  if (!clearPending.value) { clearPending.value = true; return }
  saving.value = true
  problem.value = ''
  try {
    if (saved.value.historyDays) await props.recovery.flush(undefined, true)
    savedHistory.value = []
    emit('clear')
    clearPending.value = false
  } catch (error) { problem.value = errorText(error) }
  finally { saving.value = false }
}
function preview(sql: string) { return sql.slice(0, 160).replace(/\s+/g, ' ') }
function create(sql: string, favorite?: Favorite, origin?: string) {
  editing.value = favorite
  candidate.value = sql
  source.value = origin || favorite?.scope || props.origin || props.scope
  name.value = favorite?.name ?? ''
  page.value = 'new'
}
function open(item: Favorite | QueryLog) {
  if (saving.value) return
  emit('query', item.sql, 'name' in item ? item.name : undefined, item.scope)
}
async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const text = await db.notes(props.profile.id)
    if (!text) return
    const data = JSON.parse(text)
    if (data.version !== 1 || !Array.isArray(data.items) || !data.items.every((item: Favorite) =>
      typeof item?.name === 'string' && typeof item?.sql === 'string' && typeof item?.time === 'number' &&
      (item.scope === undefined || typeof item.scope === 'string'))) {
      throw new Error('收藏格式不兼容，已暂停写入')
    }
    favorites.value = data.items
  } catch (error) { loadError.value = errorText(error) }
  finally { loading.value = false }
}
async function persist(items: Favorite[]) {
  if (saving.value || loading.value || loadError.value) return
  const json = JSON.stringify({ version: 1, items })
  if (new TextEncoder().encode(json).length > 256 * 1024) {
    problem.value = '本连接收藏超过 256 KiB，请移除不再使用的收藏或精简 SQL'
    return
  }
  saving.value = true
  problem.value = ''
  try {
    await db.saveNotes(props.profile.id, json)
    favorites.value = items
    if (page.value === 'new') { store.tell('SQL 已保存到当前连接的收藏'); emit('close') }
    deleting.value = undefined
  } catch (error) { problem.value = errorText(error) }
  finally { saving.value = false }
}
function save() {
  if (!candidate.value.trim() || !name.value.trim()) return
  const item = { sql: candidate.value, name: name.value.trim(), time: Date.now(), scope: source.value }
  const others = favorites.value.filter(f => f !== editing.value)
  if (others.some(f => f.name === item.name)) {
    problem.value = '该名称已存在，请使用其他名称'
    return
  }
  void persist([item, ...others])
}
function remove(item: Favorite) {
  if (deleting.value !== item) { deleting.value = item; return }
  void persist(favorites.value.filter(f => f !== item))
}
async function copy(sql: string) {
  try { await copyText(sql); store.tell('已复制 SQL') }
  catch (error) { problem.value = errorText(error) }
}
onMounted(() => { void load(); search.value?.focus() })
</script>

<template>
  <Modal :title="'SQL 记录 · ' + profile.name" width="min(830px, calc(100vw - 48px))" :busy="saving" @close="emit('close')">
    <div class="notebook">
      <div class="notebook-tools">
        <el-button size="small" :type="page === 'history' ? 'primary' : 'default'" :disabled="saving" @click="page = 'history'"><History :size="13" />执行历史</el-button>
        <el-button size="small" :type="page === 'favorites' ? 'primary' : 'default'" :disabled="saving" @click="page = 'favorites'"><Star :size="13" />收藏</el-button>
        <label v-if="page === 'history' || page === 'favorites'"><Search :size="13" /><input ref="search" v-model="input" placeholder="搜索名称、库或 SQL" aria-label="搜索名称、库或 SQL" /></label>
        <el-button v-if="page === 'history' || page === 'favorites'" :disabled="!sql.trim()" size="small" @click="create(sql)"><Star :size="13" />收藏当前 SQL</el-button>
        <el-button size="small" :disabled="saving" :type="page === 'settings' ? 'primary' : 'default'" @click="page = 'settings'"><Settings2 :size="13" />本地记录设置</el-button>
      </div>
      <div v-if="page === 'history'" class="history-filters">
        <select v-model="filters.status" aria-label="执行状态"><option value="">全部状态</option><option value="ok">成功</option><option value="failed">失败</option></select>
        <input v-model="filters.date" type="date" aria-label="执行日期" />
        <button v-if="filters.status || filters.date" class="db-btn" @click="filters = { status: '', date: '' }">重置</button>
        <small>{{ loadingHistory ? '正在读取历史…' : records.length + ' 条' }}</small>
      </div>
      <p v-if="loadError && (page === 'favorites' || page === 'new')" role="alert">{{ loadError }} <el-button text size="small" @click="load">重试</el-button></p>
      <p v-if="historyProblem && page === 'history'" role="alert">{{ historyProblem }} <el-button text size="small" @click="readHistory">重试</el-button></p>
      <p v-else-if="recovery.state.error && page === 'history'" role="alert">{{ recovery.state.error }}</p>
      <p v-if="problem" role="alert">{{ problem }}</p>
      <p v-if="(page === 'settings' || page === 'history') && (recovery.state.skipped || recovery.state.skippedLogs)" role="alert">
        有 {{ recovery.state.skipped }} 个标签、{{ recovery.state.skippedLogs }} 条历史含疑似凭据或超限，未自动保存。
      </p>
      <div v-if="page === 'settings'" class="recovery-options">
        <strong>仅用于当前连接 · {{ profile.name }}</strong>
        <label>查询草稿和标签
          <select v-model.number="options.draftDays" :disabled="saving" aria-label="恢复查询草稿">
            <option :value="0">关闭</option><option v-for="n in [1,7,30,90]" :key="n" :value="n">保留 {{ n }} 天</option>
          </select>
        </label>
        <small>包括已打开和已关闭的查询、光标和分屏位置。最多 64 个标签、合计 8 MiB。下次连接不会自动运行。</small>
        <label>新执行的 SQL 历史
          <select v-model.number="options.historyDays" :disabled="saving" aria-label="历史保留时间">
            <option :value="0">关闭</option><option v-for="n in [1,7,30,90]" :key="n" :value="n">保留 {{ n }} 天</option>
          </select>
          <select v-model.number="options.historyLimit" :disabled="saving || !options.historyDays" aria-label="历史条数上限">
            <option v-for="n in [100,500,1000]" :key="n" :value="n">最近 {{ n }} 条</option>
          </select>
        </label>
        <small>单条最多 256 KiB，合计最多 2 MiB。仅记录开启后的查询，清空历史不会影响草稿或收藏。</small>
        <p>内容在本机加密保存，不保存查询结果、事务和错误详情。SQL 可能包含敏感数据，疑似凭据过滤无法识别所有内容，请按需开启。</p>
        <p v-if="reduceRetention" role="alert">关闭会删除该类加密副本，缩短保留范围可能删除较早记录。内存中的当前编辑不受影响。</p>
        <p v-if="recovery.state.error && !problem" role="alert">{{ recovery.state.error }}</p>
      </div>
      <div v-else-if="page === 'new'" class="note-form">
        <small v-if="source" class="truncate">来源　{{ source }}</small>
        <el-input v-model="name" :disabled="saving" autofocus maxlength="80" placeholder="收藏名称" aria-label="收藏名称" @keyup.enter="save" />
        <el-input v-model="candidate" type="textarea" :disabled="saving" :rows="11" aria-label="收藏 SQL" />
        <small>收藏会在本地加密保存。请先移除不需要保留的密码或其他敏感信息。</small>
      </div>
      <div v-else class="note-columns">
        <div class="record-list">
          <button v-for="(item, i) in records.slice(0,visibleLimit)" :key="i" :class="{ selected: item === active }" @click="active = item"
            @dblclick="open(item)">
            <b class="truncate">{{ 'name' in item ? item.name : preview(item.sql) }}</b>
            <small>{{ new Date(item.time).toLocaleString() }} <span v-if="'duration' in item" :class="{ failed: item.error }">{{ item.error ? '失败' : item.duration + ' ms' }}</span></small>
          </button>
          <button v-if="records.length > visibleLimit" @click="visibleLimit += 80">继续加载</button>
          <p v-if="!records.length">{{ page === 'favorites' && loading ? '加载中…' : '暂无匹配记录' }}</p>
        </div>
        <section v-if="active" class="note-detail">
          <div>
            <el-button size="small" text @click="copy(active.sql)"><Copy :size="13" />复制</el-button>
            <template v-if="'name' in active">
              <el-button size="small" text :disabled="saving" @click="create(active.sql, active)"><Pencil :size="13" />编辑</el-button>
              <el-button size="small" text type="danger" :disabled="saving" @click="remove(active)"><Trash2 :size="13" />{{ deleting === active ? '确认删除' : '删除' }}</el-button>
            </template>
            <el-button v-else size="small" text @click="create(active.sql, undefined, active.scope)"><Star :size="13" />收藏</el-button>
          </div>
          <small v-if="active.scope" class="record-context" :class="{ mismatch: active.scope !== scope }">
            {{ active.scope }}{{ 'inTransaction' in active && active.inTransaction ? ' · 事务内执行' : '' }}
            <template v-if="active.scope !== scope">　当前为 {{ scope || '默认范围' }}，打开记录不会切换数据库。</template>
          </small>
          <pre>{{ active.sql }}</pre>
          <p v-if="'error' in active && active.error" class="failed">{{ active.error }}</p>
        </section>
      </div>
    </div>
    <template #footer>
      <div class="notebook-tools">
        <template v-if="page === 'history'">
          <small>{{ saved.historyDays ? '本机加密 · ' + saved.historyDays + ' 天内最近 ' + saved.historyLimit + ' 条' : '仅保留当前连接最近 100 条，断开后清空' }}</small>
          <el-button text type="danger" size="small" :disabled="saving || loadingHistory || (!historyRows.length && !historyProblem)" @click="clearHistory">
            {{ clearPending ? '确认清空' : '清空历史' }}
          </el-button>
        </template>
        <span class="spacer" />
        <el-button :disabled="saving" @click="emit('close')">关闭</el-button>
        <el-button v-if="page === 'settings'" type="primary" :loading="saving" @click="applyOptions">{{ confirmOptions ? '确认更改并删除旧副本' : '保存设置' }}</el-button>
        <el-button v-else-if="page === 'new'" type="primary" :loading="saving" :disabled="loading || !!loadError || !name.trim() || !candidate.trim()" @click="save">保存收藏</el-button>
        <el-button v-else-if="active" type="primary" :disabled="saving" @click="open(active)">在新查询打开<ChevronRight :size="14" /></el-button>
      </div>
    </template>
  </Modal>
</template>

<style scoped>
.notebook, .note-form { display: grid; gap: 12px; }
.notebook { max-height: calc(100dvh - 190px); overflow-y: auto; }
.recovery-options { display: grid; gap: 10px; font-size: 13px; text-align: left; }
.recovery-options p { margin: 0; line-height: 1.6; }
.recovery-options label, .history-filters { display: flex; gap: 10px; align-items: center; }
.recovery-options small, .history-filters small { color: var(--muted); font-size: 12px; }
.history-filters small { margin-left: auto; }
.notebook select, .history-filters input { font-size: 12px; background: white; color: var(--text); padding: 4px 7px; border: 1px solid var(--line); border-radius: 5px; }
.notebook-tools { display: flex; align-items: center; gap: 8px; }
.notebook-tools label { flex: 1; display: flex; gap: 7px; padding: 5px 9px; align-items: center; border: 1px solid var(--line); border-radius: 6px; }
.notebook-tools input { flex: 1; min-width: 0; outline: none; border: none; font-size: 12px; }
.notebook-tools label:focus-within { border-color: var(--accent); }
.spacer { flex: 1; }
.note-columns { display: grid; grid-template-columns: minmax(0, 38%) minmax(0, 1fr); height: min(380px, 52dvh); border: 1px solid var(--line); border-radius: 8px; overflow: hidden; }
.record-list { overflow: auto; background: #fafbfe; border-right: 1px solid var(--line); }
.record-list button { display: grid; gap: 6px; width: 100%; text-align: left; padding: 11px 13px; border: 0; color: var(--text); border-bottom: 1px solid var(--line); background: transparent; font-size: 12px; }
.record-list button:hover, .record-list button.selected { background: #ece9fd; color: var(--accent-dark); }
.record-list small { display: flex; justify-content: space-between; font-size: 11px; }
.record-list p { text-align: center; margin: 20px 0; font-size: 12px; color: var(--muted); }
.note-detail { display: flex; flex-direction: column; overflow: hidden; padding: 10px; }
.record-context { padding: 4px 8px; overflow-wrap: anywhere; }
.record-context.mismatch { color: #975c11; background: #fff9ed; }
.note-detail pre { flex: 1; white-space: pre-wrap; overflow: auto; overflow-wrap: anywhere; padding-inline: 8px; font-size: 12px; line-height: 1.7; }
.failed, [role=alert] { color: var(--ep-color-danger); max-height: 90px; overflow: auto; font-size: 12px; }
.note-form :deep(textarea) { font: 13px/1.6 "Cascadia Mono", Consolas, monospace; }
</style>
