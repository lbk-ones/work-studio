<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { CheckCircle2, ChevronRight, CircleAlert, LoaderCircle, RefreshCw, ShieldCheck, X } from 'lucide-vue-next'
import { api, errorText, type AgentSetupTask } from '../studio'

const props = defineProps<{ tasks: AgentSetupTask[], loadError: string }>()
const emit = defineEmits<{ reload: [], refresh: [], open: [id: string] }>()
const expanded = ref('')
const now = ref(Date.now())
const busy = reactive(new Set<string>())
const errors = reactive(new Map<string, string>())
const retested = reactive(new Set<string>())
const labels: Record<string, string> = {
  RUNNING: '接入中', WAITING: '待确认', SUCCEEDED: '接入成功', FAILED: '接入失败',
  CANCELLED: '已取消', UNREACHABLE: '已登记，首次连接失败',
}
const active = (task: AgentSetupTask) => task.status === 'RUNNING' || task.status === 'WAITING'
watch(() => props.tasks.some(active), (running, _, cleanup) => {
  if (!running) return
  now.value = Date.now()
  const timer = setInterval(() => { now.value = Date.now() }, 1000)
  cleanup(() => clearInterval(timer))
}, { immediate: true })

function elapsed(start: number, end: number) {
  const seconds = Math.max(0, Math.floor(((end || now.value) - start) / 1000))
  return seconds < 60 ? seconds + ' 秒' : Math.floor(seconds / 60) + ' 分 ' + seconds % 60 + ' 秒'
}

async function act(task: AgentSetupTask, action: 'confirm' | 'cancel' | 'test' | 'dismiss') {
  const { id } = task
  if (busy.has(id)) return
  busy.add(id)
  errors.delete(id)
  try {
    if (action === 'test') {
      retested.delete(id)
      await api.TestAgent(task.result.nodeId)
      retested.add(id)
    } else if (action === 'dismiss') {
      await api.DismissAgentSetup(id)
      retested.delete(id)
      if (expanded.value === id) expanded.value = ''
    } else {
      // Only the exact challenge shown in this row may resume this job.
      if (action === 'confirm' && (!task.sshHost || !task.fingerprint)) return
      await api.AnswerAgentSetup(id, action === 'confirm' ? task.fingerprint : '')
    }
  } catch (error) {
    errors.set(id, (action === 'test' ? '重新测试失败 · ' : '') + errorText(error))
  } finally {
    busy.delete(id)
    if (action === 'test') emit('refresh')
    else emit('reload')
  }
}
</script>

<template>
  <section v-if="tasks.length || loadError" class="card setup-tasks" aria-label="接入任务">
    <header>
      <h2>接入任务</h2>
      <small>{{ tasks.some(active) ? '切换页面后任务仍会继续' : '本次会话最近 10 条' }}，点击任务查看步骤</small>
      <el-button text size="small" aria-label="刷新接入任务" @click="emit('reload')"><RefreshCw :size="14" /></el-button>
    </header>
    <div v-if="loadError" role="alert" class="inline-error">读取接入任务失败 · {{ loadError }}</div>
    <div class="tasks">
      <article v-for="task in tasks" :key="task.id">
        <div class="row">
          <button class="summary" type="button" :aria-expanded="expanded === task.id" @click="expanded = expanded === task.id ? '' : task.id">
            <ChevronRight class="caret" :size="15" />
            <span class="identity">
              <strong class="truncate" :title="task.name">{{ task.name }}</strong>
              <small class="truncate" :title="task.address">{{ task.address }}</small>
            </span>
            <span class="state" :class="task.status" role="status">
              <LoaderCircle v-if="task.status === 'RUNNING'" class="spin" :size="14" />
              <ShieldCheck v-else-if="task.status === 'WAITING'" :size="14" />
              <CheckCircle2 v-else-if="task.status === 'SUCCEEDED'" :size="14" />
              <CircleAlert v-else-if="task.status !== 'CANCELLED'" :size="14" />
              {{ labels[task.status] || task.status }}
            </span>
            <span class="step">{{ active(task) || task.status === 'FAILED' ? task.stage : '' }}</span>
            <small class="time" :title="new Date(task.startedAt).toLocaleString('zh-CN')">{{ elapsed(task.startedAt, task.finishedAt) }}</small>
          </button>
          <div v-if="!active(task)" class="actions">
            <el-button v-if="task.result.nodeId" link type="primary" @click="emit('open', task.result.nodeId)">查看节点</el-button>
            <el-button v-if="task.status === 'UNREACHABLE' && task.result.nodeId" size="small"
              :loading="busy.has(task.id)" @click="act(task, 'test')">重新测试</el-button>
            <el-button text size="small" :disabled="busy.has(task.id)" :aria-label="'关闭接入任务 ' + task.name"
              title="关闭此任务记录" @click="act(task, 'dismiss')"><X :size="14" /></el-button>
          </div>
        </div>
        <div v-if="task.status === 'WAITING'" class="challenge" role="alert">
          <p>请通过服务器控制台或管理员核对 <strong>{{ task.sshHost }}</strong> 的 SSH 主机指纹。任务总时限为 3 分钟，含等待确认的时间。</p>
          <code>{{ task.fingerprint }}</code>
          <div class="actions">
            <el-button size="small" :disabled="busy.has(task.id)" @click="act(task, 'cancel')">取消部署</el-button>
            <el-button size="small" :type="task.overwrite ? 'danger' : 'primary'" :disabled="busy.has(task.id) || !task.sshHost || !task.fingerprint"
              @click="act(task, 'confirm')">{{ task.overwrite ? '指纹一致，继续覆盖部署' : '指纹一致，继续部署' }}</el-button>
          </div>
        </div>
        <div v-if="task.problem || task.result.testError" class="issue" role="alert">{{ task.problem || task.result.testError }}</div>
        <div v-if="task.result.warning" class="warning">{{ task.result.warning }}</div>
        <div v-if="errors.has(task.id)" class="issue" role="alert">{{ errors.get(task.id) }}</div>
        <div v-if="retested.has(task.id)" class="success" role="status">重新测试通过，节点连接正常</div>
        <div v-if="expanded === task.id" class="detail">
          <div v-if="task.sshHost">
            SSH · {{ task.sshHost }}
            <template v-if="task.result.arch"> · Linux {{ task.result.arch }}</template>
            <template v-if="task.result.directory"> · {{ task.result.directory }}</template>
            <template v-if="task.result.service"> · {{ task.result.userService ? '用户服务' : '系统服务' }} {{ task.result.service }}</template>
          </div>
          <ol aria-label="接入步骤">
            <li v-for="(step, i) in task.steps" :key="i">
              <time>{{ new Date(step.startedAt).toLocaleTimeString('zh-CN', { hour12: false }) }}</time>
              <span>{{ step.stage }}</span>
              <span>{{ elapsed(step.startedAt, task.steps?.[i + 1]?.startedAt || task.finishedAt) }}</span>
            </li>
          </ol>
        </div>
      </article>
    </div>
  </section>
</template>

<style scoped>
.setup-tasks { padding: 7px 14px; font-size: 13px; }
header, .row, .summary, .actions, .state { display: flex; gap: 10px; align-items: center; }
header { padding-block: 2px 6px; }
header h2 { font-size: 14px; }
header small { flex: 1; }
small, time, .state { color: var(--muted); font-size: 12px; }
.tasks { max-height: min(42vh, 380px); overflow-y: auto; }
article { border-top: 1px solid var(--line); overflow-wrap: anywhere; }
.summary { flex: 1; min-width: 0; text-align: left; padding: 8px 2px; background: none; color: inherit; border: 0; }
.summary:hover .identity, .RUNNING { color: var(--accent-dark); }
.caret, .time, .state { flex: none; }
.summary[aria-expanded=true] .caret { transform: rotate(90deg); }
.identity { display: grid; flex: 0 1 220px; min-width: 90px; gap: 2px; }
.step { flex: 1; }
.time, li { font-variant-numeric: tabular-nums; }
.actions, .state { gap: 5px; }
.actions .ep-button { margin: 0; }
.spin { animation: rotate 1s linear infinite; }
@keyframes rotate { to { transform: rotate(360deg); } }
.challenge, .detail, .issue, .warning, .success { padding: 8px 11px; margin: 0 0 8px 26px; border-radius: 6px; line-height: 1.6; user-select: text; }
.challenge, .warning { background: #fff8ea; }
.challenge code { display: block; margin-block: 4px 8px; font-size: 13px; }
.issue, .warning, .success { white-space: pre-wrap; }
.issue { background: #fff3f5; }
.issue, .FAILED, .UNREACHABLE { color: #a8223b; }
.warning, .WAITING { color: #955d14; }
.success { background: #eff9f5; }
.success, .SUCCEEDED { color: #137453; }
.detail { background: var(--canvas); font-size: 12px; }
ol { padding: 0; }
li { display: grid; grid-template-columns: 70px 1fr auto; padding-block: 2px; gap: 8px; }
@media (max-width: 980px) {
  .row, .summary { flex-wrap: wrap; }
  .step { order: 1; flex-basis: 100%; margin-left: 25px; }
  .identity { flex: 1; }
}
</style>
