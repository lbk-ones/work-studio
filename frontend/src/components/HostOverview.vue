<script setup lang="ts">
import { computed, ref } from 'vue'
import { ArrowDown, ArrowUp, ArrowUpDown, ChevronRight, CircleAlert, CircleCheck, Search, Server, ServerOff } from 'lucide-vue-next'
import { hostState, matchesHost, percent, sampleTime, utilization, highUsage } from '../agentMonitor'
import { diagnoseHost } from '../hostDiagnostics'
import type { AgentNode } from '../studio'

const props = defineProps<{ nodes: AgentNode[], now: number }>()
const emit = defineEmits<{ select: [id: string, diagnostics: boolean] }>()
const query = ref('')
const filter = ref('all')
const columns = [
  { key: 'name', title: '主机名称' }, { key: 'cpu', title: 'CPU' },
  { key: 'ram', title: '内存' }, { key: 'disk', title: '工作区' }, { key: 'at', title: '最近采样' },
] as const
type Sort = typeof columns[number]['key']
const sort = ref<Sort>('name')
const descending = ref(false)

const hosts = computed(() => props.nodes.map(node => {
  const state = hostState(node)
  const issues = diagnoseHost(node, [], props.now).filter(item => item.severity !== 'info')
  const r = node.health.resources
  const current = state === '在线' && node.metricAt && props.now - node.metricAt < 45_000 && node.metricAt - props.now <= 5000
  return {
    node, state, issues, name: node.name, at: node.metricAt,
    cpu: current && r.cpuCount ? r.cpuUsage : undefined,
    ram: current ? utilization(r.memoryTotal, r.memoryAvailable) : undefined,
    disk: current ? utilization(r.diskTotal, r.diskAvailable) : undefined,
  }
}))
const filters = computed(() => [
  { key: 'all', label: '全部主机', icon: Server, color: 'purple', rows: hosts.value },
  { key: 'online', label: '在线', icon: CircleCheck, color: 'green', rows: hosts.value.filter(h => h.state === '在线') },
  { key: 'offline', label: '离线', icon: ServerOff, color: 'gray', rows: hosts.value.filter(h => h.state === '离线') },
  { key: 'issue', label: '需排查', icon: CircleAlert, color: 'amber', rows: hosts.value.filter(h => h.issues.length) },
])
const visible = computed(() => {
  const rows = filters.value.find(f => f.key === filter.value)!.rows
  return rows.filter(h => matchesHost(h.node, query.value)).sort((a, b) => {
    const x = a[sort.value], y = b[sort.value]
    if (x == null || y == null) return Number(x == null) - Number(y == null)
    const cmp = typeof x === 'number' ? x - Number(y) : x.localeCompare(String(y), 'zh-CN', { numeric: true })
    return (descending.value ? -cmp : cmp) || a.name.localeCompare(b.name)
  })
})
function toggle(key: Sort) {
  descending.value = sort.value === key ? !descending.value : key !== 'name'
  sort.value = key
}
</script>

<template>
  <section aria-label="主机概览" class="overview">
    <div class="stats" role="group" aria-label="按主机状态筛选">
      <button v-for="item in filters" :key="item.key" class="card stat-card" :aria-pressed="filter === item.key"
        @click="filter = item.key">
        <span class="icon-tile" :class="item.color"><component :is="item.icon" :size="20" /></span>
        <span class="stat-label">{{ item.label }}</span>
        <strong class="stat-value">{{ item.rows.length }}</strong>
      </button>
    </div>
    <div class="card roster">
      <div class="card-heading">
        <div>
          <h2>主机列表 <small>{{ visible.length }} / {{ nodes.length }}</small></h2>
          <p>点击主机查看详情，点击异常项查看排查建议</p>
        </div>
        <el-input v-model="query" :prefix-icon="Search" placeholder="名称、地址、系统或标签" aria-label="搜索主机" clearable />
      </div>
      <div class="table-scroll">
        <div class="table">
          <div class="grid head">
            <template v-for="col in columns" :key="col.key">
              <button @click="toggle(col.key)" :title="'按' + col.title + '排序'" :class="{ sorted: sort === col.key }">
                {{ col.title }}<component :is="sort !== col.key ? ArrowUpDown : descending ? ArrowDown : ArrowUp" :size="12" />
              </button>
              <span v-if="col.key === 'name'">状态</span>
            </template>
            <span>快照异常</span>
          </div>
          <div v-for="row in visible" :key="row.node.id" class="grid host" @click="emit('select', row.node.id, false)">
            <button class="identity" :title="row.node.name + ' · ' + row.node.address">
              <strong class="truncate">{{ row.name }}</strong>
              <small class="truncate">{{ [row.node.capabilities.platform.os, row.node.capabilities.platform.hostname || row.node.address].filter(Boolean).join(' · ') || '待配置' }}</small>
            </button>
            <span class="state" :class="{ online: row.state === '在线', offline: row.state === '离线' }">{{ row.state }}</span>
            <div v-for="(value, i) in [row.cpu, row.ram, row.disk]" :key="i" class="reading" :class="{ hot: (value ?? 0) >= highUsage }">
              {{ percent(value) }}
              <div class="track"><i v-if="value != null" :style="{ width: Math.min(100, value) + '%' }" /></div>
            </div>
            <time>{{ sampleTime(row.at) }}</time>
            <button v-if="row.issues.length" class="issue" :class="row.issues[0].severity"
              :title="row.issues.map(item => item.title).join('、')" @click.stop="emit('select', row.node.id, true)">
              <CircleAlert :size="14" /><span class="truncate">{{ row.issues[0].title }}</span>
              <b v-if="row.issues.length > 1">+{{ row.issues.length - 1 }}</b>
            </button>
            <span v-else class="muted">{{ row.state === '在线' && !row.at ? '等待心跳' : '—' }}</span>
            <ChevronRight class="arrow" :size="16" />
          </div>
        </div>
      </div>
      <div v-if="!visible.length" class="no-result">没有匹配的主机
        <el-button text type="primary" @click="query = ''; filter = 'all'">清除筛选</el-button>
      </div>
    </div>
  </section>
</template>

<style scoped lang="scss">
.overview { display: grid; gap: 16px; min-width: 0; }
button { background: none; border: none; padding: 0; color: inherit; text-align: left; }
.stat-card { display: grid; align-items: center; grid-template-columns: auto 1fr auto; padding: 19px; gap: 13px;
  background: var(--surface); border: 1px solid var(--line); }
.stat-label { font-size: 14px; font-weight: 600; }
.stat-card[aria-pressed=true] { border-color: #8779e6; box-shadow: 0 0 0 1px #8779e6 inset; }
.gray { background: #eef1f7; color: #5e6981; }
.card-heading { align-items: center; padding-block: 18px; }
h2 small { font-weight: 500; margin-left: 5px; font-size: 12px; }
.ep-input { width: min(280px, 42%); }
.table-scroll { overflow-x: auto; border-radius: 0 0 12px 12px; }
.table { min-width: 715px; }
.grid { display: grid; grid-template-columns: minmax(130px, 2fr) 72px repeat(3, minmax(72px, 1fr)) 116px minmax(105px, 1.65fr) 16px;
  gap: 15px; align-items: center; padding: 14px 21px; font-size: 12px; border-top: 1px solid var(--line); }
.head { background: #fafbfe; color: var(--muted); padding-block: 11px; }
.head button, .issue, .state, .no-result { display: flex; align-items: center; gap: 5px; }
.head button:hover, .sorted, .host:hover strong, .host:hover .arrow { color: var(--accent-dark); }
.host { cursor: pointer; }
.host:hover, .host:focus-within { background: #f8f8ff; }
.identity { display: grid; gap: 5px; min-width: 0; }
.identity strong { font-size: 14px; }
.identity small { font-size: 11px; }
.state, .arrow { color: var(--muted); }
.state::before { content: ''; width: 6px; height: 6px; border-radius: 50%; background: currentColor; }
.online { color: #127451; }
.offline, .critical { color: #b32b43; }
.warning, .hot { color: #a84c10; }
.reading { font-weight: 600; }
.track { height: 4px; margin-top: 6px; width: min(85%, 95px); border-radius: 4px; background: #eceff5; }
.track i { display: block; height: 100%; border-radius: 4px; background: #8072dc; }
.reading.hot i { background: #d97a35; }
.issue svg { flex-shrink: 0; }
.issue:hover span { text-decoration: underline; }
.no-result { justify-content: center; padding: 52px; color: var(--muted); }
@container (max-width: 950px) {
  .grid { padding-inline: 14px; gap: 10px; grid-template-columns: minmax(120px, 1.7fr) 60px repeat(3, minmax(66px, 1fr)) 105px minmax(105px, 1.5fr) 16px; }
  .stats { gap: 9px; }
  .stat-card { padding: 15px 12px; gap: 8px; }
  .stat-label { font-size: 12px; }
  .stat-value { font-size: 23px; }
}
@container (max-width: 700px) {
  .stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
</style>
