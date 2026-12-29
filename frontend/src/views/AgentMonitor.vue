<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, shallowRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ArrowLeft, ArrowUpRight, ChevronLeft, ChevronRight, RefreshCw, Server } from 'lucide-vue-next'
import HostOverview from '../components/HostOverview.vue'
import HostDetail from '../components/HostDetail.vue'
import { api, errorText, useStudio, type AgentNode } from '../studio'
import { hostState } from '../agentMonitor'

const router = useRouter()
const route = useRoute()
const store = useStudio()
const page = ref<HTMLElement>()
const detail = ref<InstanceType<typeof HostDetail>>()
const nodes = shallowRef<AgentNode[]>([])
const selectedID = computed(() => typeof route.query.agent === 'string' ? route.query.agent : '')
const index = computed(() => nodes.value.findIndex(n => n.id === selectedID.value))
const selected = computed(() => nodes.value[index.value])
const now = ref(Date.now())
const ready = ref(false)
const error = ref('')
const failures = ref<string[]>([])
const refreshing = ref(false)
let request = 0
let timer: ReturnType<typeof setTimeout>
let update: ReturnType<typeof setTimeout>
let disposed = false

function select(id: string, diagnostics = false) {
  const location = { path: '/agent-monitor', query: { agent: id, tab: diagnostics ? 'diagnostics' : undefined } }
  if (selected.value) void router.replace(location)
  else void router.push(location)
}

watch(selectedID, async () => {
  failures.value = []
  await nextTick()
  page.value?.scrollIntoView({ block: 'start' })
})

// 页面只同步本地状态。只有点击刷新才对远端发起一次新的采样。
async function sync() {
  clearTimeout(timer)
  const id = ++request
  try {
    const result = await api.Agents()
    if (id !== request) return
    nodes.value = result ?? []
    ready.value = true
    error.value = ''
  } catch (e) {
    if (id === request) error.value = errorText(e)
  } finally {
    if (id === request) {
      now.value = Date.now()
      timer = setTimeout(sync, 15000)
    }
  }
}

async function refresh() {
  if (refreshing.value) return
  refreshing.value = true
  failures.value = []
  const target = selectedID.value
  const online = nodes.value.some(n => hostState(n) === '在线')
  try {
    const result = await api.RefreshAgentMetrics(target)
    if (disposed || target !== selectedID.value) return
    failures.value = Object.entries(result ?? {}).map(([id, problem]) =>
      (nodes.value.find(n => n.id === id)?.name ?? id) + ' · ' + problem)
    if (!failures.value.length && (target || online)) {
      detail.value?.latest()
      store.tell(target ? '已获取最新主机指标' : '已刷新在线主机指标')
    }
  } catch (e) {
    if (target === selectedID.value) failures.value = [errorText(e)]
  } finally {
    if (!disposed) await sync()
    refreshing.value = false
  }
}

onMounted(sync)
watch(() => store.revision, () => {
  clearTimeout(update)
  update = setTimeout(sync, 300)
})
onUnmounted(() => {
  disposed = true
  ++request
  clearTimeout(timer)
  clearTimeout(update)
})
</script>

<template>
  <div ref="page" class="page monitor">
    <div v-if="selectedID" class="list-toolbar">
      <RouterLink class="text-link" to="/agent-monitor" replace><ArrowLeft :size="15" />全部主机</RouterLink>
      <div v-if="selected && nodes.length > 1" class="row-actions">
        <el-button size="small" :disabled="!index" :title="nodes[index - 1]?.name" @click="select(nodes[index - 1].id)"><ChevronLeft :size="14" />上一台</el-button>
        <small>{{ index + 1 }} / {{ nodes.length }}</small>
        <el-button size="small" :disabled="index === nodes.length - 1" :title="nodes[index + 1]?.name" @click="select(nodes[index + 1].id)">下一台<ChevronRight :size="14" /></el-button>
      </div>
    </div>
    <header class="page-heading">
      <div v-if="selected" class="identity">
        <h1><span class="truncate" :title="selected.name">{{ selected.name }}</span>
          <el-tag size="small" :type="error || selected.connection !== 'ONLINE' ? 'info' : 'success'">
            {{ error ? '状态未更新' : hostState(selected) }}
          </el-tag>
        </h1>
        <p class="truncate" :title="selected.address">{{ [selected.capabilities.platform.hostname, selected.address,
          selected.capabilities.platform.os, selected.capabilities.platform.arch, selected.version && 'Agent ' + selected.version].filter(Boolean).join(' · ') }}</p>
      </div>
      <div v-else>
        <h1>主机监控</h1>
        <p>已启用的节点每 15 秒上报一次，历史指标在本地保留 48 小时</p>
      </div>
      <div class="row-actions">
        <RouterLink class="button" :to="{ path: '/agents', query: { agent: selected?.id } }">
          {{ selected ? '节点详情' : '节点管理' }}<ArrowUpRight :size="14" />
        </RouterLink>
        <el-button type="primary" :loading="refreshing" :disabled="!!selectedID && !selected" @click="refresh"
          :title="selected ? '立即请求该主机采样' : '立即请求所有在线主机采样'">
          <RefreshCw v-if="!refreshing" :size="15" />{{ selected ? '刷新' : '刷新全部' }}
        </el-button>
      </div>
    </header>
    <div v-if="error" class="inline-error" role="alert">读取监控数据失败，已显示的数据可能过期。{{ error }}</div>
    <div v-if="failures.length" class="inline-error failures" role="alert">
      <strong>未能获取新样本</strong>
      <div v-for="msg in failures" :key="msg">{{ msg }}</div>
    </div>
    <section v-if="!error && (!ready || !nodes.length || (selectedID && !selected))" class="card empty">
      <Server :size="34" />
      <h2>{{ !ready ? '正在读取主机列表' : selectedID ? '该主机已移除或不存在' : '尚未添加 Agent 主机' }}</h2>
      <RouterLink v-if="ready" to="/agents" class="text-link">前往远程 Agent 管理节点 <ArrowUpRight :size="15" /></RouterLink>
    </section>
    <HostOverview v-if="nodes.length" v-show="!selectedID" :nodes="nodes" :now="now" @select="select" />
    <HostDetail v-if="selected" ref="detail" :key="selected.id" :node="selected" :now="now" :diagnostics="route.query.tab === 'diagnostics'" />
  </div>
</template>

<style scoped lang="scss">
.monitor { gap: 16px; font-variant-numeric: tabular-nums; grid-template-columns: minmax(0, 1fr); container-type: inline-size; }
.identity { min-width: 0; }
.identity h1 { display: flex; align-items: center; gap: 12px; }
.row-actions, .ep-tag { flex-shrink: 0; }
.empty { padding: 80px 20px; display: grid; justify-items: center; gap: 16px; color: var(--muted); }
.empty h2 { font-size: 16px; }
.failures { display: grid; max-height: 150px; overflow-y: auto; overflow-wrap: anywhere; }
</style>
