<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { Activity, Boxes, CircleAlert, Clock3, Cpu, EthernetPort, Gauge, HardDrive, HardDriveDownload,
  Layers, MemoryStick, Network, Timer, Waypoints } from 'lucide-vue-next'
import HostTrend from './HostTrend.vue'
import HostDiagnostics from './HostDiagnostics.vue'
import { api, errorText, formatBytes, type AgentNode, type AgentSample } from '../studio'
import { highUsage, percent, sampleTime, uptime, utilization } from '../agentMonitor'
import { hostReport } from '../hostDiagnostics'

const props = defineProps<{ node: AgentNode; now: number; diagnostics: boolean }>()
const tab = ref(props.diagnostics ? 'diagnostics' : 'trends')
const minutes = ref(30)
const history = shallowRef<AgentSample[]>([])
const pinned = shallowRef<AgentSample>()
const health = computed(() => pinned.value ?? props.node.health)
const host = computed(() => health.value.host)
const chartError = ref('')
const loading = ref(false)
const retry = ref(0)
const count = computed(() => hostReport(props.node, history.value, props.now, pinned.value)
  .findings.filter(f => f.severity !== 'info').length)
const tabs = [
  { key: 'trends', title: '指标趋势' },
  { key: 'diagnostics', title: '故障排查' },
  { key: 'devices', title: '磁盘与网卡' },
]

function latest() { pinned.value = undefined }
defineExpose({ latest })

// 详情按主机 ID 独立挂载。首次和扩大范围时读全窗口，新心跳只补齐增量。
let loadedRange = 0
watch(() => props.now, now => {
  // 没有新心跳时，离线主机的历史窗口也要继续滚动。
  const from = now - minutes.value * 60_000
  if (history.value.length && history.value[0].at < from)
    history.value = history.value.filter(point => point.at >= from)
  if (pinned.value && pinned.value.at < from) latest()
  if (chartError.value) retry.value++
})
watch([minutes, () => props.node.metricAt, retry], async ([range], previous, onCleanup) => {
  let cancelled = false
  onCleanup(() => { cancelled = true })
  if (previous[0] !== range) latest()
  const from = Date.now() - range * 60_000
  const retained = loadedRange >= range ? history.value.filter(point => point.at >= from) : []
  if (range !== previous[0]) history.value = retained
  loading.value = true
  chartError.value = ''
  try {
    const since = retained.length ? retained[retained.length - 1].at + 1 : from
    const points = await api.AgentMonitorHistory(props.node.id, since)
    if (cancelled) return
    history.value = retained.concat(points ?? [])
    if (pinned.value && pinned.value.at < from) latest()
    loadedRange = range
  } catch (e) {
    if (!cancelled) chartError.value = errorText(e)
  } finally {
    if (!cancelled) loading.value = false
  }
}, { immediate: true })

const charts = computed(() => {
  const hasLoad = history.value.some(s => s.host?.loadAverage?.length)
  const hasPressure = history.value.some(s => s.host?.pressure)
  return [
    { kind: 'usage', title: 'CPU 与内存', icon: Activity },
    { kind: 'network', title: '网络吞吐', icon: Waypoints },
    { kind: 'disk', title: '磁盘 I/O', icon: HardDriveDownload },
    { kind: 'capacity', title: '空间使用率', icon: HardDrive },
    { kind: 'tasks', title: '本端任务', icon: Layers },
    { kind: 'processes', title: '系统进程', icon: Boxes },
    { kind: 'load', title: '平均负载', icon: Gauge, hidden: !hasLoad },
    { kind: 'pressure', title: '资源等待 (PSI)', icon: Timer, hidden: !hasPressure },
  ] as const
})

const meters = computed(() => {
  const r = health.value.resources
  const h = health.value
  const max = h.maxConcurrency || props.node.maxConcurrency
  const cpu = r.cpuCount && (pinned.value || props.node.metricAt) ? r.cpuUsage : undefined
  const ram = utilization(r.memoryTotal, r.memoryAvailable)
  const disk = utilization(r.diskTotal, r.diskAvailable)
  const tasks = h.maxConcurrency ? h.runningTasks : undefined
  return [
    { title: 'CPU 使用率', icon: Cpu, color: '#6656db', usage: cpu, value: percent(cpu),
      detail: r.cpuCount ? r.cpuCount + ' 个逻辑核' : '等待上报' },
    { title: '物理内存', icon: MemoryStick, color: '#1386a1', usage: ram, value: percent(ram),
      detail: ram != null ? formatBytes(r.memoryAvailable) + ' 可用 / ' + formatBytes(r.memoryTotal) : '暂无容量数据' },
    { title: '工作区磁盘', icon: HardDrive, color: '#3575c8', usage: disk, value: percent(disk),
      detail: r.diskTotal || r.diskAvailable ? formatBytes(r.diskAvailable) + ' 可用' + (r.diskTotal ? ' / ' + formatBytes(r.diskTotal) : '') : '暂无容量数据' },
    { title: '本端并发任务', icon: Layers, color: '#168360', usage: tasks != null && max > 0 ? tasks / max * 100 : undefined,
      value: tasks != null ? tasks + ' / ' + max : '—', detail: tasks != null ? '剩余 ' + Math.max(0, max - tasks) + ' 个槽位' : '等待心跳' },
  ]
})
</script>

<template>
  <section class="detail">
    <div class="card facts">
      <span v-if="pinned" class="review"><Clock3 />历史快照 {{ sampleTime(pinned.at) }}
        <el-button size="small" type="primary" link @click="latest">返回最新</el-button>
      </span>
      <span v-else><Clock3 />最近采样 {{ sampleTime(node.metricAt) }}</span>
      <span><Timer />已运行 {{ uptime(host?.uptimeSeconds) }}</span>
      <span><Boxes />进程 {{ host?.processes ?? '—' }}</span>
      <span v-if="host?.loadAverage?.length" title="最近 1、5、15 分钟平均负载"><Gauge />平均负载 {{ host.loadAverage.map(n => n.toFixed(2)).join(' / ') }}</span>
      <span v-if="host?.blockedProcesses != null">等待 I/O {{ host.blockedProcesses }}</span>
      <span v-if="host?.oomKills != null" title="内核累计因内存不足而终止进程的次数">OOM Kill {{ host.oomKills }}</span>
      <span v-if="host?.swapTotal">交换空间 {{ percent(utilization(host.swapTotal, host.swapFree)) }}</span>
      <div v-if="!pinned && node.connection !== 'ONLINE'" class="hint"><CircleAlert />{{ node.metricAt ? '主机未连接，当前显示最后一次上报的快照。' : '主机未连接，暂无心跳数据。' }}{{ node.connectionError }}</div>
      <div v-else-if="!pinned && !node.metricAt" class="hint">等待首次心跳，可点击刷新立即采样。</div>
      <div v-else-if="!pinned && now - node.metricAt! >= 45000" class="hint">最近一次采样已超过 45 秒，当前显示历史快照。</div>
    </div>
    <section class="meters" aria-label="资源占用">
      <div v-for="meter in meters" :key="meter.title" class="card meter"
        :style="{ '--color': (meter.usage ?? 0) >= highUsage && meter.icon !== Layers ? '#c05a23' : meter.color }">
        <span><component :is="meter.icon" :size="16" />{{ meter.title }}</span>
        <strong>{{ meter.value }}</strong>
        <svg viewBox="0 0 40 40" aria-hidden="true">
          <circle cx="20" cy="20" r="17" stroke="#eceef5" />
          <circle v-if="meter.usage != null" cx="20" cy="20" r="17" stroke="var(--color)" pathLength="100" :stroke-dasharray="Math.min(100, meter.usage) + ' 100'" />
        </svg>
        <small>{{ meter.detail }}</small>
      </div>
    </section>

    <nav aria-label="主机监控详情">
      <button v-for="item in tabs" :key="item.key" :aria-pressed="tab === item.key" @click="tab = item.key">
        {{ item.title }}<b v-if="item.key === 'diagnostics' && count">{{ count }}</b>
      </button>
      <small v-if="pinned">回看 {{ sampleTime(pinned.at) }}</small>
    </nav>
    <p v-if="chartError" class="inline-error" role="alert">读取历史指标失败。{{ chartError }}</p>
    <div v-if="tab !== 'devices'" class="list-toolbar">
      <small>{{ loading ? '正在读取…' : history.length + ' 个样本' }} · {{ tab === 'trends' ? '点击图表回看当时的快照和故障' : '选择时间范围查找历史异常' }}</small>
      <div class="ranges" role="group" aria-label="历史时间范围">
        <button v-for="m in [5, 15, 30, 60, 360, 1440, 2880]" :key="m" :aria-pressed="minutes === m"
          @click="minutes = m">{{ m < 60 ? m + ' 分钟' : m / 60 + ' 小时' }}</button>
      </div>
    </div>
    <template v-if="tab === 'trends'">
      <section v-if="history.length && !chartError" class="trends">
        <template v-for="chart in charts" :key="chart.kind">
          <HostTrend v-if="!('hidden' in chart && chart.hidden)" :samples="history" :kind="chart.kind"
            :title="chart.title" :pinned="pinned" @pin="pinned = $event"><component :is="chart.icon" :size="16" /></HostTrend>
        </template>
      </section>
      <div v-else-if="!chartError" class="card empty">{{ loading ? '正在读取历史指标…' : '所选时间范围暂无样本，可扩大时间范围或刷新主机。' }}</div>
    </template>
    <HostDiagnostics v-else-if="tab === 'diagnostics'" :node="node" :samples="history" :now="now" :historical="pinned"
      @inspect="pinned = $event" />
    <div v-else-if="host" class="devices">
      <section class="card">
        <h2><HardDrive :size="17" />磁盘空间</h2>
        <div class="rows">
          <div v-for="v in host.volumes" :key="v.mount" class="volume">
            <div><strong class="truncate" :title="v.mount">{{ v.mount }}</strong>
              <small>{{ formatBytes(v.available) }} 可用 / {{ formatBytes(v.total) }}</small>
            </div>
            <div :class="{ caution: (utilization(v.total, v.available) ?? 0) >= highUsage }">
              <progress :aria-label="v.mount + ' 占用'" :value="utilization(v.total, v.available)" max="100" />
              <b>{{ percent(utilization(v.total, v.available)) }}</b>
            </div>
            <small v-if="v.files && v.filesFree != null">inode 已用 {{ percent(utilization(v.files, v.filesFree)) }} · 剩余 {{ v.filesFree.toLocaleString() }} 个</small>
          </div>
          <p v-if="!host.volumes?.length" class="muted">暂无磁盘容量数据</p>
        </div>
      </section>
      <section class="card">
        <h2><Network :size="17" />网卡累计流量</h2>
        <div class="rows">
          <table v-if="host.interfaces?.length">
            <thead><tr><th>网卡</th><th>接收</th><th>发送</th><th>错误</th><th>丢包</th></tr></thead>
            <tbody><tr v-for="nic in host.interfaces" :key="nic.name">
              <td><span :title="nic.name"><EthernetPort :size="14" /><strong class="truncate">{{ nic.name }}</strong></span></td>
              <td>{{ formatBytes(nic.received) }}</td><td>{{ formatBytes(nic.sent) }}</td>
              <td>{{ nic.errors }}</td><td>{{ nic.drops }}</td>
            </tr></tbody>
          </table>
          <p v-else class="muted">暂无网卡数据</p>
        </div>
      </section>
    </div>
    <div v-else class="card empty">该快照没有设备数据，请检查 Agent 版本及采集权限。</div>
  </section>
</template>

<style scoped lang="scss">
.detail { display: grid; gap: 14px; min-width: 0; grid-template-columns: minmax(0, 1fr); }
h2, .facts, .facts span, .meter span, .hint, td span, .volume > div, nav, .ranges, button { display: flex; align-items: center; gap: 8px; }
.volume > div { justify-content: space-between; }
small { font-size: 12px; font-weight: 400; }
.facts { flex-wrap: wrap; gap: 10px 24px; padding: 14px 17px; font-size: 12px; color: var(--muted); }
.facts svg { width: 15px; height: 15px; flex-shrink: 0; }
.facts .review { color: var(--accent-dark); font-weight: 600; }
.hint { flex-basis: 100%; overflow-wrap: anywhere; }
.caution, .hint { color: #ad4c19; }
.empty { color: var(--muted); padding: 60px 18px; text-align: center; }
nav { border-bottom: 1px solid #dbdfec; gap: 26px; }
nav small { margin-left: auto; color: var(--accent-dark); }
button { border: 0; padding: 9px 1px 12px; font-size: 14px; font-weight: 600; color: var(--muted); background: none; }
nav button { margin-bottom: -1px; border-bottom: 2px solid transparent; }
nav button[aria-pressed=true] { border-bottom-color: var(--accent); }
button:hover, button[aria-pressed=true] { color: var(--accent-dark); }
nav b { background: #ffebdb; color: #a04711; padding: 1px 6px; font-size: 11px; border-radius: 6px; }
.list-toolbar { flex-wrap: wrap; }
.ranges { border: 1px solid var(--line); background: var(--surface); border-radius: 8px; padding: 3px; gap: 2px; }
.ranges button { font-size: 12px; padding: 5px 9px; font-weight: 500; border-radius: 5px; }
.ranges button[aria-pressed=true] { background: #efedff; font-weight: 600; }
.meters, .trends, .devices { display: grid; gap: 13px; grid-template-columns: repeat(4, minmax(0, 1fr)); }
.meter { display: grid; gap: 6px; grid-template-columns: 1fr auto; align-items: center; padding: 15px 17px; }
.meter span { font-size: 13px; color: var(--muted); }
.meter span svg { color: var(--color); }
.meter strong { font-size: 25px; letter-spacing: -.03em; }
.meter > svg { grid-area: 1 / 2 / 3; width: 50px; height: 50px; fill: none; stroke-width: 4px; rotate: -90deg; }
.meter small { grid-column: 1 / -1; font-size: 11px; }
.trends { grid-template-columns: repeat(3, minmax(0, 1fr)); }
.devices { grid-template-columns: minmax(0, 2fr) minmax(0, 3fr); align-items: start; }
.devices section { padding: 16px 18px; }
.devices h2 { font-size: 14px; margin-bottom: 13px; }
.devices svg { color: var(--muted); flex-shrink: 0; }
.rows { max-height: 250px; overflow: auto; font-size: 12px; }
.volume small { white-space: nowrap; }
.volume + .volume { margin-top: 13px; }
.volume b { width: 52px; text-align: right; font-size: 11px; }
progress { height: 7px; min-width: 0; flex: 1; border: 0; appearance: none; }
progress::-webkit-progress-bar { border-radius: 4px; background-color: #eeeff6; }
progress::-webkit-progress-value { border-radius: 4px; background-color: #7667de; }
.caution progress::-webkit-progress-value { background-color: #d77431; }
table { border-spacing: 0; width: 100%; }
th, td { text-align: right; white-space: nowrap; padding: 8px 6px; border-bottom: 1px solid var(--line); }
th { position: sticky; top: 0; padding-top: 0; background: white; font-weight: 500; color: var(--muted); }
th:first-child, td:first-child { text-align: left; padding-left: 0; }
tr:last-child td { border-bottom: 0; }
td span { max-width: 16vw; }
@container (max-width: 880px) {
  .meter { padding: 13px 12px; }
  .meter > svg { width: 35px; height: 35px; }
  .meter span { font-size: 12px; gap: 5px; }
  .meter strong { font-size: 22px; }
  .meter small { line-height: 1.4; }
  .devices { grid-template-columns: minmax(0, 1fr); }
  .meters, .trends { gap: 9px; }
  .trends { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}

@container (max-width: 670px) {
  .meters { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .trends { grid-template-columns: minmax(0, 1fr); }
  .ranges { flex-wrap: wrap; }
}
</style>
