<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { ChartLine, LoaderCircle, Square } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { errorText } from '../studio'
import { db, type DBObject, type Profile } from './api'
import { profileEngine } from './engineTemplate'
import { metricShape, rangeSQL, seriesData, type MetricShape } from './timeSeries'

const props = defineProps<{ profile: Profile; table: DBObject }>()
const emit = defineEmits<{ close: [] }>()
const engine = profileEngine(props.profile)
const layout = shallowRef<MetricShape>()
const metric = ref('')
const begin = ref(''), finish = ref('')
const plot = shallowRef<ReturnType<typeof seriesData>>()
const issue = ref('')
const query = ref('')
const loading = ref(false)
const session = ref('')
let disposed = false, counter = 0
const openingExpired = new Set<string>()
const stamp = new Intl.DateTimeFormat(undefined, { year: 'numeric', month: '2-digit', day: '2-digit',
  hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3 })
function local(n: number) { return new Date(n - new Date(n).getTimezoneOffset() * 60000).toISOString().slice(0, 19) }
function recent(hours: number) {
  const end = Date.now() + 1000
  finish.value = local(end)
  begin.value = local(end - hours * 3600000)
}
recent(1)
const start = computed(() => new Date(begin.value).getTime())
const end = computed(() => new Date(finish.value).getTime())
watch([metric, begin, finish], () => { plot.value = undefined; query.value = '' })

async function open() {
  const token = ++counter
  loading.value = true
  issue.value = ''
  try {
    const connection = await db.inspect(props.profile.id)
    const expired = openingExpired.has(connection.sessionId)
    const invalid = !connection.sessionId || !connection.readOnly || connection.inTransaction || connection.lost
    if (token !== counter || disposed || expired || invalid) {
      if (connection.sessionId && !expired) await db.close(connection.sessionId)
      if (expired || invalid) throw new Error('需要有效的独立只读会话，请重新打开。')
      return
    }
    session.value = connection.sessionId
    const { catalog, schema, name, type } = props.table
    const meta = await db.run(session.value, { action: 'describe', table: name, catalog, schema, objectType: type, timeout: 10 })
    if (token !== counter) return
    if (meta.sessionId !== session.value || !meta.readOnly || meta.inTransaction || meta.lost) throw new Error('无法确认趋势会话的只读状态。')
    layout.value = metricShape(engine, props.table, meta.columns)
    metric.value = layout.value.metrics[0]
  } catch (e) {
    if (token === counter) {
      issue.value = errorText(e)
      const id = session.value
      session.value = ''
      if (id) await db.close(id).catch(() => {})
    }
  } finally {
    openingExpired.clear()
    if (token === counter) loading.value = false
  }
}
async function fetchRange() {
  if (loading.value || !layout.value || !session.value) return
  const token = ++counter
  const id = session.value
  issue.value = ''
  loading.value = true
  plot.value = undefined
  try {
    const sql = rangeSQL({ engine, table: props.table, shape: layout.value, value: metric.value, start: start.value, end: end.value })
    query.value = sql
    const result = await db.run(id, { action: 'query', sql, limit: 601, timeout: 15 })
    if (result.cursor) await db.run(id, { action: 'release', cursor: result.cursor }).catch(() => {})
    if (token !== counter) return
    if (result.sessionId !== id || !result.readOnly || result.inTransaction || result.lost) throw new Error('趋势会话状态已变化，请重新打开。')
    if (result.truncated || result.more || result.cursor) throw new Error('结果包含过大的标签或已截断，请使用更短的时间范围。')
    plot.value = seriesData(result.rows, start.value, end.value)
  } catch (e) { if (token === counter) issue.value = errorText(e) }
  finally { if (token === counter) loading.value = false }
}
function cancel() {
  if (session.value) void db.cancel(session.value).catch(e => { issue.value = errorText(e) })
}
const off = db.onExpired(id => {
  if (!session.value && loading.value) openingExpired.add(id)
  if (session.value === id) {
    counter++
    issue.value = '趋势查询连接已过期，请关闭后重新打开。'
    session.value = ''
    loading.value = false
  }
})
onMounted(open)
onBeforeUnmount(() => {
  off()
  disposed = true
  counter++
  const id = session.value
  if (id) void db.cancel(id).catch(() => {}).then(() => db.close(id)).catch(() => {})
})
const marks = computed(() => {
  const p = plot.value
  if (!p?.lines.length) return []
  const scale = Math.max(Math.abs(p.min), Math.abs(p.max), 1)
  const lo = p.min / scale, hi = p.max / scale
  return p.lines.map(line => {
    const dots = line.points.map(point => ({
      x: 6 + (point.time - start.value) * 788 / (end.value - start.value),
      y: hi === lo ? 100 : 188 - (point.value / scale - lo) * 176 / (hi - lo),
      title: stamp.format(point.time) + ' · ' + point.raw,
    }))
    return { ...line, dots, path: dots.map(d => d.x.toFixed(1) + ',' + d.y.toFixed(1)).join(' ') }
  })
})
</script>

<template>
  <Modal title="时序趋势" width="min(940px, calc(100vw - 40px))" @close="emit('close')">
    <section class="series-panel">
      <header><ChartLine :size="17" />{{ profile.name }} · {{ table.catalog }}.{{ table.name }} <small>独立只读连接</small></header>
      <div class="row">
        <label>数值列<select v-model="metric" :disabled="loading"><option v-for="f in layout?.metrics" :key="f">{{ f }}</option></select></label>
        <label>开始时间<input v-model="begin" type="datetime-local" step="1" :disabled="loading" /></label>
        <label>结束时间<input v-model="finish" type="datetime-local" step="1" :disabled="loading" /></label>
        <el-button v-if="loading" :disabled="!session" @click="cancel"><Square :size="12" />取消</el-button>
        <el-button v-else type="primary" :disabled="!session || !layout" @click="fetchRange">查询趋势</el-button>
      </div>
      <div class="row quick">
        <button v-for="hours in [1,6,24,168]" :key="hours" :disabled="loading" @click="recent(hours)">近 {{ hours < 24 ? hours + ' 小时' : hours / 24 + ' 天' }}</button>
        <span>按本机时区选择，包含开始，不含结束。最多 600 个点、8 组。</span>
      </div>
      <p v-if="issue" role="alert">{{ issue }}</p>
      <template v-if="plot && marks.length">
        <div class="legend"><span v-for="line in marks" :key="line.color" :style="{ color: line.color }">{{ line.name }} · {{ line.dots.length }}</span></div>
        <div class="chart">
          <div><span>{{ plot.max }}</span><span>{{ plot.min }}</span></div>
          <svg viewBox="0 0 800 200" preserveAspectRatio="none" role="img" :aria-label="metric + ' 按时间变化'">
            <path v-for="y in [12,56,100,144,188]" :key="y" :d="'M6 ' + y + 'H794'" stroke="#e2e6f1" fill="none" />
            <g v-for="line in marks" :key="line.color">
              <polyline :points="line.path" fill="none" :stroke="line.color" stroke-width="1.8" stroke-linejoin="round" vector-effect="non-scaling-stroke" />
              <circle v-for="(dot,i) in line.dots" :key="i" :cx="dot.x" :cy="dot.y" :r="line.dots.length > 120 ? 1.5 : 3" :fill="line.color"><title>{{ line.name + ' · ' + dot.title }}</title></circle>
            </g>
          </svg>
        </div>
        <div class="axis"><span>{{ begin.replace('T', ' ') }}</span><span>{{ finish.replace('T', ' ') }}</span></div>
        <p v-if="plot.more || plot.omitted || plot.missing" class="caution">
          {{ plot.more ? '仅显示最新 600 行。' : '' }} 超出分组上限 {{ plot.omitted }} 行，空值或非数值 {{ plot.missing }} 行。
        </p>
        <small>纵轴为近似值，悬停查看返回数值。时间显示到毫秒，同毫秒内的点可能重叠。</small>
      </template>
      <div v-else-if="!issue" class="empty"><LoaderCircle v-if="loading" class="spin" :size="18" />
        {{ loading ? '正在读取…' : plot ? '所选范围没有有效数据点' : '选择数值字段与时间范围后查询' }}
      </div>
      <details v-if="query"><summary>查看查询语句</summary><pre>{{ query }}</pre></details>
    </section>
  </Modal>
</template>

<style scoped>
.series-panel { color: var(--text); max-height: calc(100vh - 165px); overflow: auto; font-size: 13px; }
header,.row,.legend,.axis,.empty { display: flex; align-items: center; flex-wrap: wrap; gap: 9px; }
header { font-weight: 600; margin-bottom: 16px; }
small,.quick,.axis,.empty { font-weight: 400; color: var(--muted); font-size: 12px; }
.row { align-items: flex-end; }
label { display: grid; gap: 5px; font-size: 12px; flex: 1; min-width: 190px; }
input,select { border: 1px solid var(--line); border-radius: 6px; height: 32px; padding-inline: 6px; max-width: 100%; color: var(--text); }
.quick,.legend,.axis { align-items: center; margin: 10px 0; }
.quick button { border: 0; background: #f1f0fe; color: var(--accent-dark); padding: 5px 8px; font-size: 12px; border-radius: 5px; }
.chart { display: grid; grid-template-columns: auto 1fr; min-height: 200px; margin-top: 12px; }
.chart div { display: flex; flex-direction: column; justify-content: space-between; max-width: 12ch; overflow: hidden; padding: 6px 2px; font-size: 11px; }
.chart svg { width: 100%; height: 220px; }
.axis { justify-content: space-between; }
.legend span { overflow-wrap: anywhere; }
.empty { justify-content: center; min-height: 144px; }
[role=alert] { color: #b43342; }
.caution { color: #a0631e; }
details { margin-top: 10px; }
summary { cursor: pointer; }
pre { font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; }
</style>
