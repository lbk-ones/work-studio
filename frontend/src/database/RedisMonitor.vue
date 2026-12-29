<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Clock3, HardDrive, KeyRound, Pause, Play, RefreshCw, Users } from 'lucide-vue-next'
import { errorText, formatBytes } from '../studio'
import DbEngineIcon from './DbEngineIcon.vue'
import RedisTrend from './RedisTrend.vue'
import { mergeHistory, metric, sampleInterval, summary, uptime, type Snapshot } from './redisMonitor'

const props = defineProps<{
  name: string
  mode?: string
  readHistory: (minutes: number, since: number, refresh: boolean) => Promise<{ samples: Snapshot[], problem: string }>
  active: boolean
}>()
const cluster = computed(() => props.mode === 'cluster')
const loading = ref(false)
const paused = ref(false)
const minutes = ref(5)
const error = ref('')
const address = ref('')
const tab = ref('activity')
const history = shallowRef<Snapshot[]>([])
const latest = computed(() => history.value.at(-1))
const nodes = computed(() => latest.value?.nodes.filter(node => !address.value || node.node === address.value) ?? [])
const version = computed(() => [...new Set(nodes.value.map(node => node.redis_version).filter(Boolean))].join(' / '))
const role = computed(() => nodes.value[0]?.role)
const series = computed(() => history.value.map(frame => summary(frame, address.value)))
const stats = computed(() => series.value.at(-1))
const bytes = (n: number) => Number.isFinite(n) ? formatBytes(Math.round(n)) : '—'
const limit = (n: number) => n === 0 ? '无限制' : bytes(n)
const rate = (n: number) => metric(n, ' /s')
const bandwidth = (n: number) => metric(n, ' KB/s')
const status = computed(() => paused.value ? '已暂停展示' :
  loading.value ? '正在刷新' : error.value ? '刷新失败' : '后台每 5 秒采集')
const details = computed(() => {
  const s = stats.value!
  return [
    ['累计命中率', metric(s.hitRate, '%')], ['命中次数', metric(s.hits)], ['未命中次数', metric(s.misses)],
    ['阻塞客户端', metric(s.blocked)], ['带过期时间的键', metric(s.expires)], ['累计淘汰', metric(s.evicted)],
    ['每秒命令数', rate(s.ops)], ['网络输入', bandwidth(s.input)], ['网络输出', bandwidth(s.output)],
  ]
})

let disposed = false
let timer: ReturnType<typeof setTimeout>
const polling = computed(() => props.active && !paused.value)
async function refresh(force = false) {
  if (disposed || !props.active || loading.value) return
  clearTimeout(timer)
  loading.value = true
  try {
    const { samples, problem } = await props.readHistory(minutes.value, latest.value ? latest.value.time + 1 : 0, force)
    if (disposed || !props.active || paused.value && !force) return
    history.value = mergeHistory(history.value, samples, minutes.value)
    if (!latest.value?.nodes.some(node => node.node === address.value)) address.value = ''
    error.value = problem
  } catch (reason) {
    if (!disposed && props.active) error.value = errorText(reason)
  } finally {
    loading.value = false
    if (!disposed && polling.value) timer = setTimeout(refresh, sampleInterval)
  }
}
watch(polling, value => { clearTimeout(timer); if (value) void refresh() }, { immediate: true })
watch(minutes, () => {
  history.value = []
  void refresh()
})
onBeforeUnmount(() => { disposed = true; clearTimeout(timer) })
</script>

<template>
  <section class="redis-monitor" aria-label="Redis 状态" :aria-busy="loading">
    <div class="overview">
      <header>
        <div class="identity">
          <DbEngineIcon engine="redis" :size="22" />
          <h2 class="truncate" :title="name">{{ name }}</h2>
          <span v-if="version" class="truncate" :title="version">v{{ version }}</span>
          <el-tag size="small" type="info" effect="plain">{{ cluster ? 'cluster' : mode === 'sentinel' ? 'sentinel' : 'standalone' }}</el-tag>
          <el-tag v-if="role" size="small" type="success" effect="light">{{ role }}</el-tag>
        </div>
        <div class="controls">
          <el-select v-if="cluster && latest" v-model="address" size="small" aria-label="监控节点">
            <el-option value="" :label="'全部主节点（' + latest.nodes.length + '）'" />
            <el-option v-for="node in latest.nodes" :key="node.node!" :value="node.node!" :label="node.node!" />
          </el-select>
          <el-select v-model="minutes" size="small" class="range" :disabled="loading || paused" aria-label="历史范围">
            <el-option v-for="n in [5, 60, 360, 1440, 2880]" :key="n" :value="n" :label="n < 60 ? n + ' 分钟' : n / 60 + ' 小时'" />
          </el-select>
          <span class="status" :class="{ idle: paused, failed: error }">{{ status }}</span>
          <el-button size="small" title="仅暂停页面更新，后台继续采集" @click="paused = !paused">
            <Play v-if="paused" :size="13" /><Pause v-else :size="13" />{{ paused ? '继续' : '暂停' }}
          </el-button>
          <el-button size="small" :disabled="loading || !active" @click="refresh(true)">
            <RefreshCw :size="13" :class="{ 'db-spin': loading }" />刷新
          </el-button>
        </div>
      </header>
      <p v-if="error" role="alert">{{ error }}{{ latest ? ' · 保留上次数据' : '' }}</p>
      <dl v-if="stats" class="metrics">
        <div>
          <dt><Clock3 :size="15" />{{ nodes.length > 1 ? '最短运行时长' : '运行时长' }}</dt>
          <dd :title="metric(stats.uptime, ' 秒')">{{ uptime(stats.uptime) }}</dd>
        </div>
        <div><dt><Users :size="15" />已连接客户端</dt><dd>{{ metric(stats.clients) }}</dd></div>
        <div><dt><KeyRound :size="15" />键总数</dt><dd>{{ metric(stats.keys) }}</dd></div>
        <div><dt><HardDrive :size="15" />内存使用</dt><dd>{{ bytes(stats.memory) }}</dd></div>
      </dl>
      <p v-else-if="!error" class="pending" role="status">{{ loading ? '正在读取 Redis 状态…' : '当前时间范围暂无采样，可点击刷新立即采集' }}</p>
    </div>

    <el-tabs v-if="stats && latest" v-model="tab" class="views">
      <el-tab-pane label="活动状态" name="activity">
        <div class="trends">
          <RedisTrend title="命令执行数 / 秒" :samples="series" :minutes="minutes" :format="rate"
            :lines="[{ key: 'ops', label: '命令', color: '#d95380' }]" />
          <RedisTrend title="已连接客户端" :samples="series" :minutes="minutes" :format="metric"
            :lines="[{ key: 'clients', label: '客户端', color: '#df8b2b' }]" />
          <RedisTrend title="内存使用" :samples="series" :minutes="minutes" :format="bytes"
            :lines="[{ key: 'memory', label: '已使用', color: '#8260d7' }]" />
          <RedisTrend title="网络输入输出" :samples="series" :minutes="minutes" :format="bandwidth"
            :lines="[{ key: 'input', label: '输入', color: '#0ba9a1' }, { key: 'output', label: '输出', color: '#4283d5' }]" />
        </div>
      </el-tab-pane>
      <el-tab-pane label="状态信息" name="info">
        <dl class="details">
          <div v-for="[label, value] in details" :key="label"><dt>{{ label }}</dt><dd>{{ value }}</dd></div>
        </dl>
        <div class="nodes">
          <table aria-label="Redis 节点状态">
            <thead><tr><th>节点</th><th>版本</th><th>运行时长</th><th>副本</th><th>连接</th><th>键</th><th>内存 / 上限</th><th>OPS</th></tr></thead>
            <tbody><tr v-for="node in latest.nodes" :key="node.node!" :class="{ selected: address === node.node }">
              <td>{{ mode === 'sentinel' ? '当前主节点' : node.node }} {{ node.role }}</td>
              <td>{{ node.redis_version || '—' }}</td>
              <td :title="metric(Number(node.uptime_in_seconds ?? NaN), ' 秒')">{{ uptime(Number(node.uptime_in_seconds ?? NaN)) }}</td>
              <td>{{ node.connected_slaves ?? '—' }}</td><td>{{ node.connected_clients ?? '—' }}</td><td>{{ node.keys ?? '—' }}</td>
              <td>{{ bytes(Number(node.used_memory ?? NaN)) }} / {{ limit(Number(node.maxmemory ?? NaN)) }}</td>
              <td>{{ node.instantaneous_ops_per_sec ?? '—' }}</td>
            </tr></tbody>
          </table>
        </div>
      </el-tab-pane>
    </el-tabs>
    <footer v-if="latest">
      <span>{{ cluster ? address || '全部主节点' : '实例所有逻辑库' }} · {{ history.length }} 个数据点{{ minutes > 60 ? '（分段取末次采样）' : '' }}</span>
      <span>更新于 {{ new Date(latest.time).toLocaleString() }}</span>
    </footer>
  </section>
</template>

<style scoped>
.redis-monitor { height: 100%; min-height: 0; min-width: 0; overflow: auto; container-type: size; background: var(--canvas); font-size: 12px; font-variant-numeric: tabular-nums; }
.overview { padding: 13px 18px 15px; background: var(--surface); border-bottom: 1px solid var(--line); }
header, .identity, .controls, footer, dt, .status { display: flex; align-items: center; gap: 7px; }
header, footer, .controls { flex-wrap: wrap; }
header, footer { justify-content: space-between; }
.identity { min-width: 0; max-width: 100%; color: var(--muted); }
h2 { font-size: 15px; font-weight: 630; color: var(--text); }
.controls :deep(.ep-button) { margin: 0; }
.controls :deep(.ep-select) { width: 166px; }
.controls :deep(.ep-select.range) { width: 100px; }
.status, footer, .pending, dt { color: var(--muted); }
.status { margin-inline: 4px; }
.status::before { content: ''; width: 6px; height: 6px; background: #1ba37c; border-radius: 50%; }
.idle::before { background: #aab1c1; }
.failed::before { background: #cc475c; }
.pending { text-align: center; padding-block: 36px; }
[role=alert] { color: #a12e42; background: #fff0f3; padding: 8px 10px; margin-top: 12px; border-radius: 5px; overflow-wrap: anywhere; }
dl, dd { margin: 0; }
.metrics { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); margin-top: 18px; row-gap: 14px; }
.metrics > div { padding-inline: clamp(10px, 2.6cqw, 45px) 8px; border-left: 1px solid var(--line); }
.metrics > div:first-child { padding-left: 2px; border: none; }
.metrics dd { margin-top: 6px; font-size: clamp(18px, 2.35cqw, 25px); font-weight: 620; line-height: 1.25; overflow-wrap: anywhere; }
.views { margin: 0 14px; }
.views :deep(.ep-tabs__header) { margin-bottom: 12px; }
.views :deep(.ep-tabs__nav-wrap::after) { height: 1px; background: var(--line); }
.views :deep(.ep-tabs__item) { font-size: 13px; height: 39px; padding-inline: 14px; }
.trends, .details { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.details, .nodes { background: var(--surface); border: 1px solid var(--line); border-radius: 9px; }
.details { grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 14px 22px; padding: 16px; margin: 0 0 12px; }
.details > div { display: flex; justify-content: space-between; flex-wrap: wrap; gap: 5px; }
.details dd { font-weight: 600; }
.nodes { overflow: auto; }
table { width: 100%; border-collapse: collapse; white-space: nowrap; text-align: right; }
th, td { padding: 10px; border-bottom: 1px solid var(--line); }
th { color: var(--muted); background: #fbfcfe; font-weight: 560; }
th:first-child, td:first-child { text-align: left; }
tr:last-child td { border-bottom: 0; }
.selected { background: #f1f0ff; }
footer { margin: 10px 15px 12px; font-size: 11px; overflow-wrap: anywhere; }
@container (min-width: 661px) and (max-height: 610px) {
  .overview { padding-block: 10px; }
  .metrics { margin-top: 12px; }
  .views :deep(.ep-tabs__header) { margin-bottom: 8px; }
  footer { margin-block: 6px; }
}
@container (max-width: 660px) {
  .overview { padding: 12px; }
  .metrics, .details { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .metrics > div:nth-child(3) { border: none; padding-left: 2px; }
  .trends { grid-template-columns: 1fr; }
}
@container (max-width: 420px) {
  .views { margin: 0 8px; }
  .details { grid-template-columns: 1fr; }
}
</style>
