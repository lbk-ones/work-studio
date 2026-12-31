<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { ChevronLeft, ChevronRight, Columns3, Copy, LoaderCircle, Search, Square } from 'lucide-vue-next'
import { api, copyText, errorText, useStudio } from '../studio'
import { db } from './api'
import type { CompareTarget } from './compareTarget'
import { comparisonSides, readSchema, sectionNames, type CatalogReader, type SchemaProgress, type SchemaSide } from './schemaSnapshot'
import { changeLabels, compareSchemas, diffLabels, reviewLabels, reviewScript, type SchemaComparison, type SchemaDifference } from './schemaDiff'

const props = defineProps<{ source: CompareTarget; target: CompareTarget }>()
const emit = defineEmits<{ busy: [active: boolean] }>()
const store = useStudio()
const reader: CatalogReader = {
  async first(side, section, tables) {
    const response = await api.DatabaseSchemaPage(side.sessionId,side.catalog,side.schema,section,tables)
    return { ...response, rows: response.rows?.map(row => row ?? []) ?? [] }
  },
  fetch: (side,cursor) => db.run(side.sessionId,{ action:'fetch',cursor,limit:500,timeout:30 }),
  release: (side,cursor) => db.run(side.sessionId,{ action:'release',cursor,timeout:10 }),
}

const result = shallowRef<SchemaComparison>()
const progress = ref<(SchemaProgress | undefined)[]>([])
const problem = ref('')
const status = ref('')
const active = ref(false)
const stopping = ref(false)
const query = ref(''), needle = ref('')
const category = ref<SchemaDifference['kind'] | ''>('')
const change = ref<SchemaDifference['change'] | ''>('')
const page = ref(0), selected = ref(0)
const pageSize = 40
const filtered = computed(() => {
  const all = result.value?.differences ?? []
  if (!needle.value && !category.value && !change.value) return all
  return all.filter(row => (!category.value || row.kind === category.value) && (!change.value || row.change === change.value) &&
    (!needle.value || row.table.toLowerCase().includes(needle.value) || row.name.toLowerCase().includes(needle.value) ||
      row.sourceTable.toLowerCase().includes(needle.value)))
})
const pages = computed(() => Math.max(1,Math.ceil(filtered.value.length/pageSize)))
const visible = computed(() => filtered.value.slice(page.value*pageSize,(page.value+1)*pageSize))
const detail = computed(() => visible.value[selected.value])
const stats = computed(() => {
  const count = { add: 0, change: 0, extra: 0 }
  for (const row of result.value?.differences ?? []) count[row.change]++
  return count
})
watch(query,(value,_,onCleanup) => {
  const timer = setTimeout(() => { needle.value = value.trim().toLowerCase() },140)
  onCleanup(() => clearTimeout(timer))
})
watch([needle,category,change], () => { page.value = selected.value = 0 })
watch(page,() => { selected.value = 0 })

type Job = {
  controller: AbortController; sides: readonly SchemaSide[]
  stopping?: Promise<unknown>; invalidated?: boolean; failure?: string
}
let running: Job | undefined
function stop(job: Job) {
  if (job.controller.signal.aborted) return
  stopping.value = true
  job.controller.abort()
  job.stopping = Promise.allSettled(job.sides.map(s => db.cancel(s.sessionId)))
}
function clear() {
  problem.value = status.value = ''
  result.value = undefined
  progress.value = []
  query.value = needle.value = category.value = change.value = ''
  page.value = selected.value = 0
}
function invalidate() {
  if (running) {
    running.invalidated = true
    stop(running)
  }
  clear()
}
function identity(side: CompareTarget) {
  return [side.profile.id,side.profile.engine,side.profile.driverId,side.connection.sessionId,
    side.connection.readOnly,side.connection.inTransaction,side.catalog,side.schema,side.table]
}
watch(() => [...identity(props.source),...identity(props.target)],invalidate,{ flush:'sync' })
onBeforeUnmount(() => {
  invalidate()
  if (running) { running = undefined; emit('busy',false) }
})
async function start() {
  if (running) return
  clear()
  let sides: ReturnType<typeof comparisonSides>
  try { sides = comparisonSides(props.source,props.target) }
  catch (error) { problem.value = errorText(error); return }
  const job: Job = { controller:new AbortController(),sides }
  running = job
  const signal = job.controller.signal
  active.value = true
  emit('busy',true)
  try {
    const both = await Promise.allSettled(sides.map(async (side,i) => {
      try {
        return await readSchema(side,reader,signal,info => {
          if (running === job && !signal.aborted) progress.value[i] = info
        })
      } catch (error) {
        if (!signal.aborted) {
          job.failure = (i ? '目标端' : '源端')+' · '+errorText(error)
          stop(job)
        }
        throw error
      }
    }))
    if (signal.aborted) return
    const [a,b] = both
    if (a.status !== 'fulfilled' || b.status !== 'fulfilled') throw new Error('未能读取完整的两端结构')
    status.value = '正在整理结构差异…'
    const compared = await compareSchemas(a.value,b.value,signal)
    if (running === job && !signal.aborted) result.value = compared
  } catch (error) {
    if (!signal.aborted) job.failure = errorText(error)
  } finally {
    await job.stopping
    if (running === job) {
      if (!job.invalidated) {
        problem.value = job.failure ? job.failure+'。未生成部分对比结果。' : ''
        status.value = signal.aborted && !job.failure ? '已取消本次对比' : ''
      }
      running = undefined
      active.value = stopping.value = false
      emit('busy',false)
    }
  }
}
async function copy(items: SchemaDifference[]) {
  if (!result.value || !items.length || active.value) return
  try {
    await copyText(reviewScript(items))
    store.tell('已复制 '+items.length+' 项结构草案，执行前请核对目标与依赖')
  } catch (error) { store.tell(errorText(error)) }
}
</script>

<template>
  <section class="schema-compare">
    <div class="command">
      <button v-if="active" class="stop" :disabled="stopping" aria-label="取消结构对比" @click="running && stop(running)">
        <Square :size="13" />{{ stopping ? '正在取消…' : '取消' }}
      </button>
      <button v-else class="run" aria-label="开始结构对比" @click="start">
        <Columns3 :size="14" />{{ result ? '重新对比' : '开始对比' }}
      </button>
      <span v-if="!result">{{ source.table ? '表结构' : '全部可见基础表' }} · 源端 → 目标端</span>
      <template v-else>
        <strong>{{ result.changedTables }} 张表有差异 · {{ result.differences.length }} 项</strong>
        <span>源端 {{ result.sourceCount }} 张 · 目标端 {{ result.targetCount }} 张</span>
        <span v-if="result.skipped">已略过 {{ result.skipped }} 个非基础表对象</span>
        <button v-if="result.differences.length" class="copy-script" aria-label="复制全部审核草案" @click="copy(result.differences)">
          <Copy :size="13" />复制全部审核草案
        </button>
      </template>
    </div>
    <p v-if="problem" class="error" role="alert">{{ problem }}</p>
    <div v-if="active" class="progress" role="status" aria-live="polite">
      <LoaderCircle class="spin" :size="17" />
      <span v-for="(label,i) in ['源端','目标端']" :key="label">
        {{ label }} ·
        <template v-if="progress[i]">
          {{ sectionNames[progress[i]!.section] }} · {{ progress[i]!.finished }}/{{ progress[i]!.total }} 张表 · {{ progress[i]!.count }} 条目录记录
        </template>
        <template v-else>读取表清单…</template>
      </span>
      <span>{{ status }}</span>
    </div>
    <div v-else-if="!result" class="hint">
      <strong v-if="status" role="status">{{ status }}</strong>
      <span>对比字段、默认值、主键、索引、外键和检查约束。仅访问系统目录，不会读取表内业务数据。</span>
      <span>MySQL 8.0.16+ 或 PostgreSQL 11+。整库按同名基础表匹配，建议在结构稳定、两端权限完整时对比。</span>
    </div>
    <template v-else>
      <p class="caution">按当前权限可见范围对比。请核对权限、改名和并发结构变化。删除、修改及约束变更保留为注释或提示。</p>
      <div v-if="!result.differences.length" class="hint" role="status">
        {{ result.sourceCount || result.targetCount ? '已读取的结构项目未发现差异' : '两端都未读取到基础表，请检查范围和权限' }}
      </div>
      <template v-else>
        <div class="filters">
          <label class="search"><Search :size="13" /><input v-model="query" placeholder="搜索表或对象名" aria-label="搜索结构差异" /></label>
          <select v-model="category" aria-label="结构类型">
            <option value="">全部类型</option>
            <option v-for="(label,key) in diffLabels" :key="key" :value="key">{{ label }}</option>
          </select>
          <select v-model="change" aria-label="差异类型">
            <option value="">全部差异</option>
            <option v-for="(label,key) in changeLabels" :key="key" :value="key">{{ label }} · {{ stats[key] }}</option>
          </select>
          <span>{{ filtered.length }} 项</span>
          <div class="pagination">
            <button aria-label="上一页结构差异" :disabled="!page" @click="page--"><ChevronLeft :size="14" /></button>
            {{ page+1 }} / {{ pages }}
            <button aria-label="下一页结构差异" :disabled="page+1>=pages" @click="page++"><ChevronRight :size="14" /></button>
          </div>
        </div>
        <div v-if="detail" class="results">
          <div :key="page+'-'+category+'-'+change+'-'+needle" class="difference-list" aria-label="结构差异">
            <button v-for="(row,i) in visible" :key="i" class="difference" :aria-pressed="i===selected"
              :title="row.table+' · '+diffLabels[row.kind]+' · '+row.name" @click="selected = i">
              <span class="truncate"><b>{{ row.table }}</b> · {{ diffLabels[row.kind] }}</span>
              <span class="badge" :class="row.change">{{ changeLabels[row.change] }}</span>
              <span class="truncate">{{ row.name }}</span>
              <small>{{ reviewLabels[row.proposal.kind] }}</small>
            </button>
          </div>
          <div :key="selected+'-'+page+'-'+category+'-'+change+'-'+needle" class="detail">
            <strong>{{ diffLabels[detail.kind] }} · {{ detail.name }}</strong>
            <div class="pair">
              <div><b>源端 · {{ detail.sourceTable }}</b><pre>{{ detail.source || '未读取到该对象' }}</pre></div>
              <div><b>目标端 · {{ detail.table }}</b><pre>{{ detail.target || '未读取到该对象' }}</pre></div>
            </div>
            <div class="command">
              <strong>目标端 DDL · {{ reviewLabels[detail.proposal.kind] }}</strong>
              <button v-if="detail.proposal.sql" class="copy-script" aria-label="复制当前审核草案" @click="copy([detail])">
                <Copy :size="13" />复制本项
              </button>
            </div>
            <p v-if="detail.proposal.warning" class="caution">{{ detail.proposal.warning }}</p>
            <pre v-if="detail.proposal.sql" class="ddl">{{ detail.proposal.sql }}</pre>
          </div>
        </div>
        <p v-else class="hint">没有匹配的结构差异</p>
      </template>
    </template>
  </section>
</template>

<style scoped>
.schema-compare { display: flex; flex-direction: column; gap: 10px; font-size: 12px; }
.command, .command button, .filters, .pagination, .search, .progress { display: flex; align-items: center; gap: 8px; }
.command, .filters, .progress { flex-wrap: wrap; color: var(--muted); }
.command strong, .detail strong { color: var(--text); }
button, select, .search { border: 1px solid var(--line); border-radius: 6px; color: var(--text); background: white; font: inherit; }
button, select { padding: 6px 9px; }
button:hover:not(:disabled) { background: #f1effc; }
button:disabled { cursor: default; opacity: .5; }
.run { background: var(--accent); border-color: var(--accent); color: white; }
.run:hover:not(:disabled) { background: var(--accent-dark); }
.stop, .error { color: var(--danger, #ac2e41); }
.copy-script, .pagination { margin-left: auto; }
.copy-script { color: var(--accent-dark); }
p { margin: 0; overflow-wrap: anywhere; }
.caution { color: #83571e; line-height: 1.5; }
.progress { justify-content: center; gap: 14px; min-height: 90px; }
.hint { color: var(--muted); text-align: center; padding: 22px 10px; display: flex; flex-direction: column; gap: 8px; line-height: 1.5; }
.search { padding: 7px; gap: 5px; }
.search input { color: inherit; font: inherit; border: 0; outline: none; width: 145px; padding: 0; }
.search:focus-within { border-color: var(--accent); }
.pagination button { display: grid; place-items: center; padding: 5px; }
.results { display: grid; grid-template-columns: minmax(235px,30%) minmax(0,1fr); gap: 10px; height: clamp(228px,35dvh,430px); }
.difference-list, .detail { min-width: 0; overflow: auto; border: 1px solid var(--line); border-radius: 7px; }
.difference { border: none; border-bottom: 1px solid var(--line); border-radius: 0; padding: 9px 10px; width: 100%; text-align: left; display: grid; grid-template-columns: minmax(0,1fr) auto; gap: 4px 8px; }
.difference[aria-pressed=true] { background: #f1efff; box-shadow: inset 3px 0 var(--accent); }
.difference small, .badge { text-align: right; font-size: 11px; color: var(--muted); }
.badge.add { color: #167052; }
.badge.extra { color: #b43349; }
.badge.change { color: #80521b; }
.detail { padding: 12px; overflow-wrap: anywhere; }
.pair { display: grid; grid-template-columns: minmax(0,1fr) minmax(0,1fr); gap: 10px; margin: 12px 0; }
.pair b { font-size: 11px; color: var(--muted); }
pre { background: #f5f6fa; padding: 9px; border-radius: 6px; margin: 5px 0 0; white-space: pre-wrap; font: 12px/1.55 Consolas, monospace; max-height: 135px; overflow: auto; }
pre.ddl { color: #314264; max-height: 235px; }
@media (max-width: 760px) {
  .results { grid-template-columns: minmax(0,1fr); height: auto; }
  .difference-list { max-height: 150px; }
  .detail { max-height: 320px; }
}
</style>
