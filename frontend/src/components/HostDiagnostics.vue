<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ChevronDown, CircleCheck, Copy, History, ListChecks, Stethoscope } from 'lucide-vue-next'
import { copyText, errorText, useStudio, type AgentNode, type AgentSample } from '../studio'
import { hostIncidents, hostReport, type Finding } from '../hostDiagnostics'
import { highUsage, sampleTime } from '../agentMonitor'

const props = defineProps<{ node: AgentNode, samples: AgentSample[], now: number, historical?: AgentSample }>()
const emit = defineEmits<{ inspect: [sample?: AgentSample] }>()
const panel = ref<HTMLElement>()
const incidents = computed(() => hostIncidents(props.samples))
const page = ref(1)
const size = 8
const pageItems = computed(() => incidents.value.slice((page.value - 1) * size, page.value * size))
watch(incidents, items => { page.value = Math.min(page.value, Math.max(1, Math.ceil(items.length / size))) })
function inspect(sample: AgentSample) {
  emit('inspect', sample)
  level.value = ''
  panel.value?.scrollIntoView({ block: 'start' })
}
const store = useStudio()
const labels = { critical: '严重', warning: '警告', info: '提示' }
const report = computed(() => hostReport(props.node, props.samples, props.now, props.historical))
const findings = computed(() => report.value.findings)
const level = ref<Finding['severity'] | ''>('')
const groups = computed(() => {
  const levels = Object.keys(labels) as Finding['severity'][]
  return levels.map(key => ({ key, count: findings.value.filter(f => f.severity === key).length })).filter(g => g.count)
})
const visible = computed(() => level.value ? findings.value.filter(f => f.severity === level.value) : findings.value)
watch(() => props.node.id, () => { level.value = '' })
watch(groups, values => {
  if (values.length < 2 || !values.some(g => g.key === level.value)) level.value = ''
})
const clear = '已上报的指标未触发告警'
async function copyReport() {
  const lines = [
    props.node.name + ' · 主机故障排查',
    (props.historical ? '历史快照 · ' : '') + new Date(props.historical?.at ?? props.now).toLocaleString('zh-CN', { hour12: false }) + ' · ' + report.value.scope,
    ...findings.value.map(f => '【' + labels[f.severity] + '】' + f.title + '\n' + f.evidence + '\n' + f.advice),
  ]
  if (!findings.value.length) lines.push(clear)
  try {
    await copyText(lines.join('\n\n'))
    store.tell('已复制完整排查报告')
  } catch (reason) {
    store.tell('复制失败，' + errorText(reason))
  }
}

const checks = [
  ['任务变慢', '对照慢任务的起止时间，检查并发槽位和高占用进程。', '用 top 查看 CPU 排名与等待时间。', '在任务管理器中按 CPU 排序。'],
  ['内存不足', '检查可用内存和换页活动，核对进程退出记录。', '用 vmstat 1 5 观察 si、so，查看内核 OOM 日志。', '在资源监视器中检查提交量和每秒硬错误。'],
  ['写入失败', '核对工作区所在卷的空间、配额和运行账户权限。', '用 df -h 和 df -i 检查容量和 inode 余量。', '用 Get-Volume 检查目标盘符和可用空间。'],
  ['读写缓慢', '核对磁盘响应时间与备份、编译时间是否重叠。', '用 iostat -xz 1 3 检查各盘 await 和队列。', '在资源监视器的磁盘页按响应时间排序。'],
  ['网络不稳定', '对比两次网卡统计，确认错误或丢包是否持续增长。', '用 ip -s link 核对各网卡的错误与丢包。', '用 Get-NetAdapterStatistics 核对错误与丢包。'],
  ['主机中断', '先在节点详情测试连接，再核对系统重启和 Agent 服务日志。', '用 uptime 核对开机时间，检查系统日志。', '在事件查看器中核对系统关机及服务退出事件。'],
]
const os = computed(() => props.node.capabilities.platform.os)
</script>

<template>
  <section ref="panel" :key="node.id" class="card diagnostics" aria-label="故障排查">
    <header>
      <h2><Stethoscope :size="17" />故障排查</h2>
      <button v-if="historical" class="return" @click="emit('inspect')">回看 {{ sampleTime(historical.at) }} · 返回最新</button>
      <small>{{ report.scope }}</small>
      <el-button size="small" title="复制所有级别的排查结果" @click="copyReport"><Copy :size="13" />复制报告</el-button>
    </header>
    <div v-if="groups.length > 1" class="filters" role="group" aria-label="按严重程度筛选">
      <button type="button" :aria-pressed="!level" @click="level = ''">全部 {{ findings.length }}</button>
      <button v-for="g in groups" :key="g.key" type="button" :aria-pressed="level === g.key"
        :class="g.key" @click="level = g.key">{{ labels[g.key] }} {{ g.count }}</button>
    </div>
    <div v-if="visible.length" class="findings">
      <details v-for="(item, index) in visible" :key="item.id" :open="index === 0 && item.severity !== 'info'">
        <summary>
          <span class="badge" :class="item.severity">{{ labels[item.severity] }}</span>
          <strong>{{ item.title }}</strong>
          <span class="evidence">{{ item.evidence }}</span>
          <ChevronDown :size="15" />
        </summary>
        <p class="advice">{{ item.advice }}</p>
      </details>
    </div>
    <p v-else class="clear"><CircleCheck :size="16" />{{ clear }}</p>
    <details class="checks">
      <summary><ListChecks :size="15" />按故障现象排查 <ChevronDown :size="15" /></summary>
      <dl>
        <template v-for="[name, general, linux, windows] in checks" :key="name">
          <dt>{{ name }}</dt>
          <dd>{{ general }}{{ os === 'linux' ? linux : os === 'windows' ? windows : '' }}</dd>
        </template>
      </dl>
    </details>
  </section>
  <section v-if="samples.length" class="card diagnostics" aria-label="历史异常">
    <header>
      <h2><History :size="17" />历史异常 · {{ incidents.length }}</h2>
      <small>高占用阈值 {{ highUsage }}%，连续超限合并显示</small>
    </header>
    <p v-if="!incidents.length" class="clear">所选范围内未发现高占用、采样间断、运行时长回退、新增 OOM 或网卡错误与丢包。</p>
    <button v-for="(item, i) in pageItems" :key="i" class="event" :aria-pressed="historical === item.sample"
      @click="inspect(item.sample)">
      <time>{{ sampleTime(item.start) }}<template v-if="item.start !== item.sample.at"> 至 {{ sampleTime(item.sample.at) }}</template></time>
      <strong>{{ item.title }}</strong><span>{{ item.detail }}</span><b>回看快照</b>
    </button>
    <el-pagination v-if="incidents.length > size" v-model:current-page="page" size="small" :total="incidents.length"
      :page-size="size" layout="prev, pager, next" />
  </section>
</template>

<style scoped lang="scss">
.diagnostics { padding: 0 18px; font-size: 13px; container-type: inline-size; }
.event { display: grid; grid-template-columns: minmax(160px, 280px) 80px 1fr auto; gap: 14px; align-items: center;
  width: 100%; background: transparent; border: 0; border-top: 1px solid var(--line); text-align: left; padding: 12px 4px;
  font-size: 12px; color: var(--muted); overflow-wrap: anywhere; }
.event:hover, .event[aria-pressed=true] { background: #f6f5ff; }
.event strong { color: var(--text); }
.event b { color: var(--accent-dark); }
.return { font-size: 12px; border: none; background: #f0efff; border-radius: 5px; padding: 4px 8px; color: var(--accent-dark); }
.ep-pagination { justify-content: flex-end; padding: 10px 0; }
header, h2, summary, .clear, .filters { display: flex; align-items: center; gap: 8px; }
header { flex-wrap: wrap; padding: 14px 0; gap: 8px 14px; }
header .ep-button { margin-left: auto; }
h2 { font-size: 15px; }
small, .evidence { color: var(--muted); font-size: 12px; }
.critical { --ink: #b12b3c; --bg: #fff0f0; }
.warning { --ink: #a74d13; --bg: #fff4e7; }
.info { --ink: #3460a3; --bg: #eef4ff; }
.filters { flex-wrap: wrap; padding-bottom: 12px; }
.filters button, .badge { font-size: 12px; padding: 3px 8px; border-radius: 5px; white-space: nowrap; }
.filters button { border: 1px solid var(--line); background: var(--surface); color: var(--muted); }
.filters button:hover { background: var(--canvas); }
.filters button[aria-pressed="true"], .badge { color: var(--ink, var(--accent-dark)); background: var(--bg, #f0efff); }
.filters button[aria-pressed="true"] { border-color: currentColor; }
.findings { max-height: 340px; overflow: auto; }
details { border-top: 1px solid var(--line); overflow-wrap: anywhere; }
summary { list-style: none; padding: 11px 0; cursor: pointer; }
summary::-webkit-details-marker { display: none; }
summary:hover, .checks summary { color: var(--accent-dark); }
summary svg:last-child { margin-left: auto; color: var(--muted); flex-shrink: 0; }
details[open] summary svg:last-child { rotate: 180deg; }
.findings summary { display: grid; grid-template-columns: auto fit-content(38%) 1fr auto; gap: 12px; }
.advice, .clear, dl { line-height: 1.65; font-size: 12px; }
.advice { padding: 0 20px 13px 52px; }
.clear { padding-bottom: 13px; color: #167454; }
.checks summary { font-size: 12px; font-weight: 600; }
dl { margin: 0 0 14px; padding: 12px 14px; background: var(--canvas); border-radius: 7px; display: grid; grid-template-columns: auto 1fr; gap: 7px 16px; }
dt { font-weight: 600; }
dd { margin: 0; color: var(--muted); }
@container (max-width: 640px) {
  .event { grid-template-columns: 1fr auto; gap: 6px; }
  header small { order: 1; flex-basis: 100%; }
  .findings summary { grid-template-columns: auto 1fr auto; row-gap: 4px; }
  .evidence { grid-area: 2 / 2; }
}
</style>
