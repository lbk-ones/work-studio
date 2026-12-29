<script setup lang="ts">
import { computed, inject, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Events } from '@wailsio/runtime'
import { Download, LoaderCircle, Square, Table2 } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { api, errorText, useStudio, type DatabaseFileProgress } from '../studio'
import { localDatabaseID, type DBObject } from './api'
import { qualified, quote, scopeNames } from './dialect'
import { insertBatches } from './gridSql'
import type { Scope } from './metadata'
import type { Session } from './workspace'

const props = defineProps<{ target: DBObject | Scope, session: Session, engine: string, busy: boolean }>()
const emit = defineEmits<{ running: [busy: boolean], close: [] }>()
const active = inject('databaseActive', ref(true))
const store = useStudio()
const id = props.session.connection.sessionId
const { profile } = props.session
const { target, engine } = props
const table = 'name' in target ? target : undefined
const scope = scopeNames(engine, target).map(part => quote(engine, part)).join(' / ') || profile.database || '默认命名空间'
const tools: Record<string, string> = { mysql: 'mysqldump', mariadb: 'mariadb-dump', postgresql: 'pg_dump 16+', sqlite: 'sqlite3' }
const tool = tools[engine]
const sqliteFile = profile.database !== ':memory:' && !profile.hasPassword && (!target.catalog || target.catalog === 'main') && !target.schema
const unavailable = profile.agentId !== localDatabaseID ? 'Agent 连接请通过当前会话生成 INSERT 语句。'
  : !tool ? '当前数据库暂未接入官方导出工具。'
  : engine === 'sqlite' && !sqliteFile ? 'sqlite3 仅支持本机未加密文件的 main 库。'
  : ''
const method = ref<'insert' | 'tool'>('insert')
const running = ref(false)
const stopping = ref(false)
const progress = shallowRef<DatabaseFileProgress>()
const status = computed(() => {
  if (stopping.value) return '正在停止…'
  const data = progress.value
  const parts = [data?.table ? '正在导出 ' + data.table : '正在导出…']
  if (!table && data?.totalTables) parts.push(`已完成 ${data.tables ?? 0} / ${data.totalTables} 张表`)
  if (data?.rows) parts.push(data.rows.toLocaleString() + ' 行')
  return parts.join(' · ')
})
const issue = ref('')
const disabled = computed(() => props.busy || running.value)
watch(method, () => { issue.value = '' })
watch(active, visible => { if (!visible && !running.value) emit('close') })
watch(() => props.session.connection.sessionId, () => {
  if (running.value) void stop()
  else emit('close')
})

async function stop() {
  if (!running.value || stopping.value) return
  stopping.value = true
  try { await api.DatabaseStopTransfer(id) }
  catch (error) { stopping.value = false; issue.value = errorText(error) }
}
onBeforeUnmount(() => { void stop() })

async function start() {
  if (disabled.value || !active.value || (method.value === 'tool' && unavailable)) return
  issue.value = ''
  progress.value = undefined
  running.value = true
  emit('running', true)
  let omitted = 0
  const offProgress = Events.On('database:file', event => {
    const data = event.data as DatabaseFileProgress
    if (data?.sessionId === id) progress.value = data
  })
  const offPage = Events.On('database:insert:' + id, async event => {
    const token = String(event.data)
    try {
      const page = await api.DatabaseReadInsertPage(token)
      const rows = page.rows?.map(row => row ?? []) ?? []
      for (const part of insertBatches(engine, page.table, page.columns ?? [], rows)) {
        // The count is per table, repeated on each page. Across tables just remember whether any were skipped.
        omitted ||= part.omitted
        await api.DatabaseWriteInsertPage(token, part.sql + '\n', part.more, '')
      }
    } catch (error) {
      // Cancellation also revokes the page token.
      await api.DatabaseWriteInsertPage(token, '', false, errorText(error)).catch(() => {})
    }
  })
  try {
    const result = table ? await api.DatabaseExportTable(id, table, method.value)
      : await api.DatabaseExportTables(id, target.catalog, target.schema, method.value)
    if (!result) return
    const count = result.tables === undefined ? '所有表' : result.tables.toLocaleString() + ' 张表'
    const skipped = omitted ? '，已跳过' + (table ? ' ' + omitted + ' 个' : '') + '自动生成列' : ''
    if (method.value === 'tool') store.tell(tool + ' 已导出' + (table ? '整表数据' : ` ${count}的数据`))
    else store.tell('已导出 ' + (table ? '' : count + '，') + result.rows.toLocaleString() + ' 行 INSERT 语句' + skipped)
    emit('close')
  } catch (error) {
    issue.value = stopping.value ? '已停止导出，原文件未变更。' : errorText(error)
    if (!active.value && !stopping.value) store.tell('导出失败 · ' + issue.value)
  } finally {
    offProgress()
    offPage()
    running.value = stopping.value = false
    emit('running', false)
    if (!active.value || props.session.connection.sessionId !== id) emit('close')
  }
}
</script>

<template>
  <Modal v-if="active" :title="table ? '导出整表数据' : '导出所有表数据'" :busy="running" @close="emit('close')">
    <div class="export-panel">
      <strong><Table2 :size="16" />{{ table ? qualified(engine, table) : scope }}</strong>
      <p v-if="table">导出全部行到本机 SQL 文件，忽略当前分页、筛选和排序。</p>
      <p v-else>将此目录下所有表的全部数据保存到本机的一个 SQL 文件，不含视图。忽略当前搜索、筛选和分页。</p>
      <label :class="{ selected: method === 'tool' }">
        <input v-model="method" type="radio" value="tool" :disabled="disabled || !!unavailable" />
        <span>官方导出工具<small>{{ unavailable || '使用本机 PATH 中的 ' + tool + ' 独立连接，仅读取已提交的数据。' }}</small></span>
      </label>
      <label :class="{ selected: method === 'insert' }">
        <input v-model="method" type="radio" value="insert" :disabled="disabled" />
        <span>生成 INSERT 语句<small>通过当前共享连接逐页读取。每行生成一条语句，跳过生成列和 SQL Server 自增列。</small></span>
      </label>
      <p v-if="method === 'insert' && session.transaction" class="db-warning">共享连接正在事务中，导出内容可能包含未提交的修改。</p>
      <p v-if="running" role="status"><LoaderCircle class="db-spin" :size="14" />{{ status }}</p>
      <p v-if="issue" role="alert" class="db-warning">{{ issue }}</p>
    </div>
    <template #footer>
      <el-button v-if="running" type="danger" plain :disabled="stopping" @click="stop"><Square :size="13" />停止</el-button>
      <el-button v-else @click="emit('close')">取消</el-button>
      <el-button type="primary" :loading="running" :disabled="disabled" @click="start"><Download :size="14" />选择保存位置</el-button>
    </template>
  </Modal>
</template>

<style scoped>
.export-panel { display: grid; gap: 10px; font-size: 13px; color: var(--text); overflow-wrap: anywhere; }
strong, label, [role=status] { display: flex; gap: 8px; align-items: center; }
strong svg { flex: none; color: var(--accent); }
p { margin: 0; }
label { border: 1px solid var(--line); border-radius: 7px; padding: 12px; cursor: pointer; }
label.selected { background: var(--canvas); border-color: var(--accent); }
label:has(input:disabled) { cursor: default; }
label:has(input:disabled):not(.selected) { opacity: .65; }
input { margin: 0 3px 0 0; accent-color: var(--accent); }
small { display: block; margin-top: 4px; font-size: 12px; color: var(--muted); line-height: 1.6; }
</style>
