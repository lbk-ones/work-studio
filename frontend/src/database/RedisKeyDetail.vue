<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, toRaw, watch, watchEffect } from 'vue'
import { ChevronLeft, ChevronRight, Clock3, Copy, KeyRound, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-vue-next'
import { copyText, errorText, formatBytes, useStudio } from '../studio'
import type { Request, Response } from './api'
import { prettyJSON } from './grid'
import RedisKeyForm from './RedisKeyForm.vue'
import {
  keyPage, keyRequest, redisTTL, type RedisChange, type RedisPage, type RedisRow, type RedisTarget, type RedisWrite,
} from './redisKey'

const props = defineProps<{
  catalog: string
  target?: RedisTarget
  request: (request: Request) => Promise<Response>
  write: RedisWrite
  busy: boolean
  active: boolean
  readOnly: boolean
}>()
const emit = defineEmits<{ changed: [catalog: string, key?: string]; restore: [target?: RedisTarget] }>()
const studio = useStudio()
const current = shallowRef<RedisTarget>()
const pending = shallowRef<RedisTarget>()
const page = shallowRef<RedisPage>()
const selected = shallowRef<RedisRow>()
const editing = shallowRef<{ op: RedisChange['op']; catalog: string; row?: RedisRow }>()
const catalog = computed(() => editing.value?.catalog ?? current.value?.catalog ?? props.catalog)
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const search = ref('')
const json = ref(false)
const cursors = ref([''])
const ttl = ref(-1)
let expiresAt = 0
let serial = 0
let disposed = false
const creating = computed(() => editing.value?.op === 'create')
const locked = computed(() => props.busy || loading.value || saving.value)
const members = computed(() => {
  const needle = search.value.toLowerCase()
  return (page.value?.rows ?? []).filter(r => !needle || [r.field, r.value, r.score].some(s => s.toLowerCase().includes(needle)))
})
watch(members, rows => {
  if (!selected.value || !rows.includes(selected.value)) selected.value = rows[0]
})
const pretty = computed(() => prettyJSON(selected.value?.value ?? ''))
watchEffect(cleanup => {
  if (!props.active || !page.value || page.value.ttl < 0) return
  const tick = () => { ttl.value = Math.max(0, Math.ceil((expiresAt - Date.now()) / 1000)) }
  tick()
  const timer = setInterval(tick, 1000)
  cleanup(() => clearInterval(timer))
})

async function load(path = [''], keep?: RedisRow) {
  const target = current.value
  if (target?.key === undefined || !props.active || disposed) return
  const token = ++serial
  loading.value = true
  error.value = ''
  try {
    const request = keyRequest(target.catalog, { op: 'read', key: target.key, cursor: path.at(-1)! })
    const data = keyPage(await props.request(request))
    if (token !== serial) return
    expiresAt = Date.now() + data.ttl * 1000
    ttl.value = data.ttl
    page.value = data
    selected.value = keep && data.rows.find(row => data.type === 'set' || data.type === 'zset'
      ? row.value === keep.value : row.field === keep.field) || data.rows[0]
    cursors.value = path
    json.value = false
    search.value = ''
  } catch (reason) {
    if (token === serial) error.value = errorText(reason)
  } finally {
    if (token === serial) loading.value = false
  }
}
function open(target: RedisTarget) {
  if (saving.value) { emit('restore', current.value); return }
  if (editing.value) {
    const same = target.catalog === catalog.value && target.key === (creating.value ? undefined : current.value?.key)
    pending.value = same ? undefined : target
    return
  }
  if (target.key === undefined) {
    if (!props.readOnly) editing.value = { op: 'create', catalog: target.catalog }
    error.value = ''
    return
  }
  if (current.value?.catalog === target.catalog && current.value.key === target.key && (loading.value || (page.value && !error.value))) return
  current.value = target
  cursors.value = ['']
  page.value = undefined
  selected.value = undefined
  void load()
}
function edit(op: RedisChange['op'], row?: RedisRow) {
  if (props.readOnly || locked.value) return
  error.value = ''
  editing.value = { op, catalog: catalog.value, row }
}
function resume() {
  if (pending.value) emit('restore', current.value)
  pending.value = undefined
}
function cancel(discard = false) {
  const target = pending.value
  if (!discard) resume()
  else pending.value = undefined
  editing.value = undefined
  error.value = ''
  if (discard && target) open(target)
}
async function save(change: RedisChange) {
  if (locked.value || props.readOnly || !props.active || !editing.value) return
  const db = catalog.value
  const row = editing.value.row ?? selected.value
  saving.value = true
  error.value = ''
  try {
    const removed = await props.write(db, change)
    if (disposed) return
    cancel()
    studio.tell(change.op === 'create' ? '键已创建' : change.op === 'remove' ? '成员已移除' : '键已更新')
    const key = change.newKey ?? change.key
    if (removed) {
      current.value = undefined
      page.value = undefined
      selected.value = undefined
      emit('changed', db)
      return
    }
    current.value = { catalog: db, key }
    page.value = undefined
    selected.value = undefined
    if (change.op === 'create' || change.op === 'rename') emit('changed', db, key)
    const keep = change.op === 'expire' || change.op === 'rename' || change.op === 'update'
    if (!keep) cursors.value = ['']
    await load(cursors.value, keep && row ? { ...row, value: change.value ?? row.value } : undefined)
  } catch (reason) {
    if (!disposed) error.value = errorText(reason)
  } finally { saving.value = false }
}
async function copy(text: string) {
  try { await copyText(text); studio.tell('已复制') }
  catch (reason) { error.value = errorText(reason) }
}
watch(() => props.target, target => { if (target) open(target) }, { immediate: true })
watch(() => props.active, active => {
  if (active && current.value && !loading.value && !editing.value) void load(cursors.value, selected.value)
})
watch(() => props.readOnly, value => { if (value) cancel() })
onBeforeUnmount(() => { disposed = true; serial++ })
</script>

<template>
  <div class="key-detail" :aria-busy="loading || saving">
    <header class="key-heading">
      <el-tag effect="plain" type="info">DB {{ catalog }}</el-tag>
      <el-tag v-if="page && !creating" effect="light">{{ page.type.toUpperCase() }}</el-tag>
      <h3 class="truncate" :title="creating ? '新建键' : current?.key">{{ creating ? '新建键' : current ? current.key || '（空键名）' : '键详情' }}</h3>
      <template v-if="current && !creating">
        <el-button text title="复制键名" aria-label="复制键名" @click="copy(current.key!)"><Copy :size="15" /></el-button>
        <el-button v-if="!readOnly && page && !editing" text :disabled="locked" @click="edit('rename')"><Pencil :size="14" />重命名</el-button>
      </template>
      <span class="grow" />
      <el-tag v-if="readOnly" type="info">只读</el-tag>
      <template v-if="!editing">
        <el-button v-if="current" text :loading="loading" :disabled="locked" @click="load()">
          <RefreshCw v-if="!loading" :size="14" />刷新
        </el-button>
        <el-button v-if="!readOnly" type="primary" :disabled="locked" @click="edit('create')"><Plus :size="15" />新建键</el-button>
      </template>
    </header>
    <div v-if="page && !creating" class="key-meta">
      <Clock3 :size="14" /><span>TTL</span><b :title="ttl >= 0 ? ttl + ' 秒' : '无过期时间'">{{ redisTTL(ttl) }}</b>
      <el-button v-if="!readOnly && !editing" link type="primary" :disabled="locked" @click="edit('expire')">修改有效期</el-button>
      <span class="divider" />{{ page.type === 'string' ? '长度' : '成员数' }}
      <b>{{ page.type === 'string' ? formatBytes(page.total) : page.total.toLocaleString() }}</b>
    </div>
    <div v-if="error" class="warning" role="alert">{{ error }}</div>
    <div v-if="pending" class="warning" role="alert">
      <span class="grow">修改尚未保存，是否切换到 DB {{ pending.catalog }} 的{{ pending.key === undefined ? '新建键表单' : '「' + pending.key + '」' }}？</span>
      <el-button size="small" @click="resume">继续编辑</el-button>
      <el-button size="small" type="danger" plain @click="cancel(true)">放弃并切换</el-button>
    </div>
    <RedisKeyForm v-if="editing" :key="editing.op + ':' + editing.catalog" :op="editing.op" :name="creating ? '' : current?.key ?? ''"
      :type="creating ? undefined : page?.type" :ttl="creating ? undefined : ttl" :row="editing.row"
      :saving="saving" :busy="busy || loading" @cancel="cancel()" @save="save" />
    <div v-else-if="page" class="values" :class="{ collection: page.type !== 'string' }">
      <section v-if="page.type !== 'string'" class="panel">
        <div class="bar">
          <el-input v-model="search" size="small" placeholder="筛选本页成员" aria-label="筛选本页成员" clearable />
          <el-button v-if="!readOnly" size="small" :disabled="locked" @click="edit('add')">
            <Plus :size="14" />{{ page.type === 'stream' ? '追加消息' : '添加成员' }}
          </el-button>
        </div>
        <el-table :data="members" size="small" height="100%"
          :row-class-name="({ row }: { row: RedisRow }) => toRaw(row) === selected ? 'selected-value' : ''"
          empty-text="暂无匹配成员" @row-click="(row: RedisRow) => selected = toRaw(row)">
          <el-table-column v-if="page.type === 'hash'" prop="field" label="字段" min-width="90" show-overflow-tooltip />
          <el-table-column v-if="page.type === 'list'" prop="field" label="下标" width="68" />
          <el-table-column v-if="page.type === 'stream'" prop="field" label="消息 ID" min-width="138" show-overflow-tooltip />
          <el-table-column v-if="page.type === 'zset'" prop="score" label="分值" min-width="76" show-overflow-tooltip />
          <el-table-column :label="['set','zset'].includes(page.type) ? '成员' : '值'" min-width="120">
            <template #default="{ row }">
              <el-button text class="row-value" :title="row.value.slice(0, 300)">
                <span class="truncate">{{ row.value.slice(0, 256) || '（空字符串）' }}</span>
              </el-button>
            </template>
          </el-table-column>
        </el-table>
        <footer class="bar paging">
          <span>第 {{ cursors.length }} 页 · {{ members.length }} 项</span>
          <span class="grow" />
          <el-button text size="small" :disabled="locked || cursors.length === 1" aria-label="上一页" @click="load(cursors.slice(0, -1))"><ChevronLeft :size="15" /></el-button>
          <el-button text size="small" :disabled="locked || !page.next" aria-label="下一页" @click="load([...cursors, page.next])"><ChevronRight :size="15" /></el-button>
        </footer>
      </section>
      <section class="panel preview">
        <template v-if="selected">
          <div class="bar">
            <b class="truncate" :title="selected.field">{{ selected.field || (page.type === 'string' ? '键值' : '成员值') }}</b>
            <span class="grow" />
            <el-button v-if="pretty" text :type="json ? 'primary' : 'default'" size="small" @click="json = !json">{{ json ? '原文' : 'JSON' }}</el-button>
            <el-button text size="small" title="复制原始值" aria-label="复制原始值" @click="copy(selected.value)"><Copy :size="14" /></el-button>
            <el-button v-if="!readOnly && page.type !== 'stream'" type="primary" plain size="small" :disabled="locked" @click="edit('update', selected)">
              <Pencil :size="13" />修改值
            </el-button>
            <el-button v-if="!readOnly && page.type !== 'string'" text type="danger" size="small" :disabled="locked" title="移除成员" aria-label="移除成员" @click="edit('remove', selected)"><Trash2 :size="14" /></el-button>
          </div>
          <pre tabindex="0" aria-label="当前值">{{ (json && pretty) || selected.value || '（空字符串）' }}</pre>
          <footer v-if="page.type === 'stream'" class="bar paging">Stream 消息只支持追加和移除。</footer>
        </template>
        <p v-else class="empty">选择成员查看完整内容</p>
      </section>
    </div>
    <div v-else class="empty">
      <KeyRound :size="30" :stroke-width="1.5" />
      <b>{{ loading ? '正在读取键详情…' : current ? '未能读取键详情' : '在左侧选择一个键' }}</b>
      <span v-if="!current && !readOnly">也可以点击「新建键」添加数据</span>
    </div>
  </div>
</template>

<style scoped>
.key-detail { height: 100%; padding: 14px; overflow: auto; display: flex; flex-direction: column; gap: 12px; background: var(--canvas); container-type: inline-size; }
.key-heading, .key-meta, .bar, .warning { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.grow { flex: 1; }
.key-heading h3 { margin: 0; font: 600 15px/1.6 Consolas, "Microsoft YaHei", monospace; max-width: min(54cqw, 920px); white-space: pre; }
.key-heading :deep(.ep-button), .bar :deep(.ep-button) { margin: 0; }
.key-detail :deep(.ep-button > span) { gap: 5px; }
.key-heading .is-text { padding: 5px 7px; }
.key-meta { color: var(--muted); min-height: 24px; }
.key-meta b { color: var(--text); font-weight: 600; font-variant-numeric: tabular-nums; }
.divider { width: 1px; height: 12px; background: var(--line); margin-inline: 5px; }
.warning { color: #98432a; background: #fff4e9; border: 1px solid #f3dfc4; border-radius: 7px; padding: 9px 12px; overflow-wrap: anywhere; max-height: 120px; overflow: auto; flex-shrink: 0; }
.values { display: grid; gap: 12px; flex: 1; min-height: 214px; grid-template-columns: minmax(0, 1fr); grid-template-rows: minmax(0, 1fr); }
.collection { grid-template-columns: minmax(338px, 42%) minmax(0, 1fr); }
.panel { display: flex; flex-direction: column; min-height: 0; min-width: 0; background: white; border-radius: 9px; border: 1px solid var(--line); overflow: hidden; }
.bar { padding: 9px 12px; min-height: 43px; border-bottom: 1px solid var(--line); }
.bar .ep-input { flex: 1; min-width: 100px; }
.bar b { max-width: 52%; font-size: 13px; }
.bar .is-text { padding-inline: 6px; }
.paging { border-bottom: 0; border-top: 1px solid var(--line); font-size: 12px; color: var(--muted); }
.panel :deep(.ep-table) { flex: 1; min-height: 0; font-size: 12px; }
.panel :deep(.ep-table__row) { cursor: pointer; }
.panel :deep(.ep-table .selected-value > td) { background: #f0efff; color: var(--accent-dark); }
.row-value { width: 100%; justify-content: flex-start; padding: 0; color: inherit; font-weight: 400; }
.row-value :deep(span) { min-width: 0; overflow: hidden; white-space: pre; }
pre { margin: 0; padding: 14px 16px; white-space: pre-wrap; overflow: auto; overflow-wrap: anywhere; font: 13px/1.7 Consolas, "Microsoft YaHei", monospace; flex: 1; }
.empty { flex: 1; color: var(--muted); display: grid; place-items: center; align-content: center; gap: 9px; }
.empty b { color: var(--text); font-size: 14px; }
@container (max-width: 730px) {
  .collection { grid-template-columns: minmax(0, 1fr); grid-template-rows: minmax(220px, 1fr) minmax(170px, .85fr); min-height: 404px; }
}
</style>
