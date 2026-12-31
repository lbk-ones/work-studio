<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { ArrowDown, ArrowUp, RefreshCw, Square } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { formatBytes } from '../studio'
import { db, DatabaseError } from './api'
import { operationID } from './databaseJobs'
import { diagnoses, useInstanceMonitor, type MonitorPoint } from './instanceMonitor'
import { metric } from './redisMonitor'
import MetricTrend from './RedisTrend.vue'

const props = defineProps<{ sessionId: string, engine: string, name: string, open: boolean }>()
const emit = defineEmits<{ close: [], background: [enabled: boolean], lost: [] }>()
const hidden = ref(typeof document !== 'undefined' && document.hidden)
function syncVisibility() { hidden.value = document.hidden }
onMounted(() => { if (typeof document !== 'undefined') document.addEventListener('visibilitychange', syncVisibility) })
onBeforeUnmount(() => { if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', syncVisibility) })

const { page, seconds, background, running, summary, detail, detailAt, history, error, notice, cancel, refresh } =
  useInstanceMonitor(() => props.open && !hidden.value, async (kind, automatic, signal) => {
    const id = props.sessionId
    const operationId = operationID()
    let cancelling: Promise<unknown> | undefined
    function abort() {
      cancelling = db.run(id,{ action: 'cancelOperation', operationId }).catch(() => undefined)
    }
    signal.addEventListener('abort',abort,{ once: true })
    try {
      const { message, columns, rows, truncated, elapsedMs } = await db.run(id,{
        action: 'instanceMonitor', objectType: kind, lane: automatic ? 'read:sample' : 'read:monitor', operationId,
      })
      return { message, columns, rows, truncated, elapsedMs }
    } catch (error) {
      if (error instanceof DatabaseError && error.result.lost && id === props.sessionId) emit('lost')
      throw error
    } finally {
      signal.removeEventListener('abort',abort)
      if (cancelling) await cancelling
    }
  })
watch(background, enabled => emit('background',enabled))

const minutes = ref(15)
const search = ref('')
const sort = ref(-1)
const ascending = ref(true)
const natural = new Intl.Collator('zh-CN',{ numeric: true })
const rows = computed(() => {
  const keyword = search.value.trim().toLowerCase()
  const list = detail.value?.rows.filter(row => !keyword || row.some(cell => cell?.toLowerCase().includes(keyword))) ?? []
  if (sort.value >= 0) {
    const n = sort.value
    list.sort((a,b) => {
      const x = a[n] ?? '', y = b[n] ?? ''
      const diff = x && y && Number.isFinite(+x) && Number.isFinite(+y) ? +x - +y : natural.compare(x,y)
      return ascending.value ? diff : -diff
    })
  }
  return list
})
function order(index: number) {
  ascending.value = sort.value !== index || !ascending.value
  sort.value = index
}
watch([page,() => props.open], () => { search.value = ''; sort.value = -1 })
const series = computed(() => {
  const cutoff = (summary.value?.time ?? 0) - minutes.value*60_000
  return history.value.filter(point => point.time >= cutoff)
})
const latest = computed(() => series.value.at(-1))
const sessionLines = [
  { key: 'sessions', label: '连接', color: '#6c54cf' },
  { key: 'running', label: '运行中', color: '#10846c' },
] as const
const waitLines = [
  { key: 'waiting', label: '锁等待', color: '#be6037' },
  { key: 'pending', label: '队列等待', color: '#9c53c2' },
] as const
const present = (key: keyof MonitorPoint) => Number.isFinite(latest.value?.[key])
const activity = computed(() => {
  if (present('queries')) return { key: 'qps', title: '查询速率', unit: '查询 / 秒' } as const
  if (present('transactions')) return { key: 'tps', title: '事务速率', unit: '事务 / 秒' } as const
  if (present('memory')) return { key: 'memory', title: '跟踪内存', unit: '内存' } as const
})
function bytes(value: number) { return Number.isFinite(value) ? formatBytes(Math.round(value)) : '—' }
function clock(time: number) { return new Date(time).toLocaleTimeString('zh-CN', { hour12: false }) }
const labels = computed(() => {
  const last = latest.value
  if (!last) return []
  const cards = [
    { label: '连接数', value: metric(last.sessions) },
    { label: props.engine === 'clickhouse' ? '执行查询' : '运行中', value: metric(last.running) },
    { label: '锁等待', value: metric(last.waiting), warn: last.waiting > 0 },
  ]
  if (present('pending')) cards.push({ label: '排队', value: metric(last.pending) })
  if (present('slow')) cards.push({ label: '累计慢查询', value: metric(last.slow) })
  if (present('deadlocks')) cards.push({ label: '累计死锁', value: metric(last.deadlocks) })
  const rate = activity.value
  if (rate) cards.push({ label: rate.unit, value: rate.key === 'memory' ? bytes(last.memory) : metric(last[rate.key]) })
  return cards
})
</script>

<template>
  <Modal v-if="open" title="实例监控与诊断" width="min(1160px, calc(100vw - 40px))" @close="emit('close')">
    <section class="monitor">
      <div class="toolbar">
        <strong :title="name">{{ name }}</strong>
        <span class="space"></span>
        <label>概览采样
          <select v-model.number="seconds" aria-label="采样间隔">
            <option :value="0">仅手动</option>
            <option v-for="value in [5,15,30,60]" :key="value" :value="value">{{ value }} 秒</option>
          </select>
        </label>
        <label title="关闭面板后继续采集当前连接的数值概览，断开后自动停止">
          <input v-model="background" type="checkbox" :disabled="!seconds" />后台采样
        </label>
        <button v-if="running" class="cancel" @click="cancel"><Square :size="12" />取消</button>
        <button v-else class="refresh" @click="refresh"><RefreshCw :size="13" />刷新</button>
      </div>
      <nav aria-label="实例诊断类别">
        <button v-for="(title,key) in diagnoses" :key="key" :aria-pressed="page === key" @click="page = key">{{ title }}</button>
        <span class="space"></span>
        <select v-if="page === 'summary'" v-model.number="minutes" aria-label="趋势范围">
          <option v-for="value in [5,15,60]" :key="value" :value="value">最近 {{ value }} 分钟</option>
        </select>
        <input v-else v-model="search" type="search" aria-label="筛选诊断行" placeholder="筛选当前快照" />
      </nav>
      <p v-if="error" role="alert">{{ error }} · 请检查权限、引擎版本和连接池状态。{{ page === 'summary' && summary ? '保留上次成功采样。' : '' }}</p>
      <p v-if="notice" role="status">{{ notice }}</p>
      <template v-if="page === 'summary'">
        <template v-if="summary && latest">
          <div class="caption">
            <span>采集于 {{ clock(summary.time) }} · {{ series.length }} 个样本</span>
            <span>{{ summary.message }}</span>
          </div>
          <div class="cards">
            <div v-for="card in labels" :key="card.label" :class="{ warn: card.warn }">
              <span>{{ card.label }}</span><b>{{ card.value }}</b>
            </div>
          </div>
          <div class="trends">
            <MetricTrend title="连接与活动" :minutes="minutes" :interval="(seconds || 15)*1000" :samples="series"
              :lines="[...sessionLines]" :format="metric" />
            <MetricTrend v-if="present('waiting') || present('pending')" title="等待" :minutes="minutes" :interval="(seconds || 15)*1000"
              :samples="series" :lines="waitLines.filter(item => present(item.key))" :format="metric" />
            <MetricTrend v-if="activity" :title="activity.title" :minutes="minutes" :interval="(seconds || 15)*1000"
              :samples="series" :lines="[{ key: activity.key, label: activity.unit, color: '#337bb4' }]"
              :format="activity.key === 'memory' ? bytes : metric" />
          </div>
        </template>
        <div v-else class="empty">{{ running ? '读取实例概览…' : '暂无采样，请手动刷新。' }}</div>
      </template>
      <template v-else-if="detail">
        <div class="caption">
          <span>快照 {{ clock(detailAt) }} · {{ rows.length }} / {{ detail.rows.length }} 行</span>
          <span>{{ detail.message }}</span>
        </div>
        <div v-if="rows.length" class="data">
          <table>
            <thead><tr>
              <th v-for="(col,index) in detail.columns" :key="index"
                :aria-sort="sort !== index ? 'none' : ascending ? 'ascending' : 'descending'">
                <button @click="order(index)">{{ col.name }}
                  <ArrowDown v-if="index === sort && !ascending" :size="12" /><ArrowUp v-else-if="index === sort" :size="12" />
                </button>
              </th>
            </tr></thead>
            <tbody>
              <tr v-for="(row,i) in rows" :key="i">
                <td v-for="(text,j) in row" :key="j" :class="{ statement: detail.columns[j]?.name === '语句摘要' }">{{ text ?? '—' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
        <div v-else class="empty">{{ search.trim() ? '没有匹配的行' : '当前范围没有可见记录' }}</div>
      </template>
      <div v-else class="empty">{{ running ? '读取诊断快照…' : '可手动刷新重试' }}</div>
      <p v-if="page === 'summary' ? summary?.truncated : detail?.truncated" class="limit">已达到 100 行采集上限，当前结果仅覆盖部分可见记录。</p>
      <footer>
        <span v-if="running" role="status">正在读取{{ diagnoses[running] }}…</span>
        <span v-if="page !== 'summary'">明细按需读取，语句摘要已缩短并遮盖常见字面量。</span>
        <span>{{ !seconds ? '自动采样已暂停' : background ? '关闭面板后继续采集本连接的概览' : '仅概览可见时自动采样' }} · 趋势仅保留在当前会话</span>
      </footer>
    </section>
  </Modal>
</template>

<style scoped>
.monitor { display: flex; flex-direction: column; gap: 12px; height: min(74vh, 820px); min-height: 0; font-size: 12px; color: var(--text); }
.toolbar, nav, .caption, footer, label { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.toolbar strong { max-width: 40%; font-size: 14px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.space { flex: 1; }
button, select, input { min-width: 0; font: inherit; color: inherit; border: 1px solid var(--line); background: white; border-radius: 6px; padding: 5px 8px; }
input { accent-color: var(--accent); }
button { display: inline-flex; gap: 5px; align-items: center; min-height: 27px; justify-content: center; }
button:hover, button[aria-pressed=true] { background: #f0ecff; color: var(--accent-dark); }
.refresh { color: var(--accent-dark); }
nav { border-bottom: 1px solid var(--line); padding-bottom: 8px; }
nav button { padding-inline: 12px; border: 0; font-weight: 600; }
.caption, footer { color: var(--muted); justify-content: space-between; }
.cards { display: grid; grid-template-columns: repeat(auto-fit,minmax(126px,1fr)); gap: 10px; }
.cards div { border: 1px solid var(--line); padding: 11px 15px; border-radius: 9px; display: grid; gap: 5px; color: var(--muted); }
.cards b { font-size: 20px; color: var(--text); font-variant-numeric: tabular-nums; }
.cards .warn { border-color: #f0c891; }
.cards .warn b { color: #ab5915; }
.trends { container-type: inline-size; display: grid; grid-template-columns: repeat(auto-fit,minmax(min(390px,100%),1fr)); gap: 11px; align-content: start; }
.trends, .data, .empty { min-height: 0; flex: 1; overflow: auto; }
.trends :deep(.plot) { height: clamp(82px, 13vh, 150px); }
.empty { display: grid; place-items: center; color: var(--muted); background: #fafbfe; border-radius: 9px; }
.data { border: 1px solid var(--line); border-radius: 9px; }
table { border-spacing: 0; width: 100%; text-align: left; }
th { position: sticky; top: 0; background: #f6f7fc; }
th button { border: 0; background: transparent; font-weight: 600; white-space: nowrap; }
td, th { padding: 5px 6px; border-bottom: 1px solid var(--line); }
td { padding: 9px 14px; min-width: 52px; max-width: 280px; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
td.statement { min-width: 240px; font: 12px/1.5 "Cascadia Mono", Consolas, monospace; }
tr:hover td { background: #f7f6fe; }
p { margin: 0; border-radius: 6px; overflow: auto; overflow-wrap: anywhere; padding: 7px 10px; line-height: 1.6; max-height: 82px; }
p[role=alert] { color: #a12a40; background: #ffeef0; }
p.limit { color: #966014; background: #fff7e3; }
@media (max-height: 680px) {
  .monitor { gap: 7px; }
  .cards div { padding: 6px 10px; }
  .cards b { font-size: 16px; }
}
</style>
