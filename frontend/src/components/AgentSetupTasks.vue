<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { CheckCircle2, ChevronRight, CircleAlert, Clock, LoaderCircle, RefreshCw, ShieldCheck, X } from 'lucide-vue-next'
import { api, errorText, type AgentSetupTask } from '../studio'

const props = defineProps<{ tasks: AgentSetupTask[], loadError: string }>()
const emit = defineEmits<{ reload: [], refresh: [], open: [id: string], retry: [tasks: AgentSetupTask[]] }>()
const expanded = ref('')
const now = ref(Date.now())
const busy = reactive(new Set<string>())
const errors = reactive(new Map<string, string>())
const retested = reactive(new Set<string>())
const labels: Record<string, string> = {
  QUEUED: '排队中', RUNNING: '中', WAITING: '待确认', SUCCEEDED: '成功', FAILED: '失败',
  CANCELLED: '已取消',
}
const isUpdate = (task: AgentSetupTask) => task.kind === 'update' || task.kind === 'enroll'
const operation = (task: AgentSetupTask) => task.kind === 'update' ? '更新' : task.kind === 'enroll' ? '登记证书' : '接入'
const action = (task: AgentSetupTask) => isUpdate(task) ? operation(task) : '部署'
const statusText = (task: AgentSetupTask) => task.status === 'UNREACHABLE' ? '已登记，首次连接失败'
  : operation(task) + (labels[task.status] || task.status)
const pending = (task: AgentSetupTask) => task.status === 'QUEUED' || task.status === 'WAITING'
const active = (task: AgentSetupTask) => task.status === 'RUNNING' || pending(task)
const running = computed(() => props.tasks.some(active))
const groups = computed(() => {
  const rows = new Map<string, AgentSetupTask[]>()
  for (const task of props.tasks) {
    const id = task.batchId || task.id
    const group = rows.get(id)
    if (group) group.push(task)
    else rows.set(id, [task])
  }
  return Array.from(rows, ([id, tasks]) => ({
    id, tasks, batch: !!tasks[0].batchId, failed: tasks.filter(task => task.status === 'FAILED'),
    done: tasks.filter(task => !active(task)).length, waiting: tasks.filter(task => task.status === 'WAITING').length,
    canStop: tasks.some(pending),
  }))
})
watch(running, (running, _, cleanup) => {
  if (!running) return
  now.value = Date.now()
  const timer = setInterval(() => { now.value = Date.now() }, 1000)
  cleanup(() => clearInterval(timer))
}, { immediate: true })

function elapsed(start: number, end: number) {
  const seconds = Math.max(0, Math.floor(((end || now.value) - start) / 1000))
  return seconds < 60 ? seconds + ' 秒' : Math.floor(seconds / 60) + ' 分 ' + seconds % 60 + ' 秒'
}

async function act(task: AgentSetupTask, action: 'confirm' | 'cancel' | 'test' | 'dismiss' | 'stop') {
  const id = action === 'stop' ? task.batchId : task.id
  if (!id || busy.has(id)) return
  busy.add(id)
  errors.delete(id)
  try {
    if (action === 'stop') {
      await api.StopAgentUpdates(id)
    } else if (action === 'test') {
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
  <section v-if="tasks.length || loadError" class="card setup-tasks" aria-label="后台任务">
    <header>
      <h2>后台任务</h2>
      <small>{{ running ? '切换页面后任务仍会继续' : '本次会话最近 10 次提交' }}，点击任务查看步骤</small>
      <el-button text size="small" aria-label="刷新后台任务" @click="emit('reload')"><RefreshCw :size="14" /></el-button>
    </header>
    <div v-if="loadError" role="alert" class="inline-error">读取后台任务失败 · {{ loadError }}</div>
    <div class="tasks">
      <template v-for="group in groups" :key="group.id">
        <div v-if="group.batch" class="batch">
          <strong>批量更新</strong>
          <small>已结束 {{ group.done }} / {{ group.tasks.length }} · 失败 {{ group.failed.length }}
            <template v-if="group.waiting"> · 待确认 {{ group.waiting }}</template>
          </small>
          <el-button v-if="group.canStop" size="small" :loading="busy.has(group.id)"
            title="取消排队和等待核对指纹的任务，正在执行的节点会继续" @click="act(group.tasks[0], 'stop')">停止后续更新</el-button>
          <el-button v-else-if="group.failed.length && !running" size="small" @click="emit('retry', group.failed)">重试失败节点</el-button>
        </div>
        <div v-if="group.batch && errors.has(group.id)" class="issue" role="alert">{{ errors.get(group.id) }}</div>
        <article v-for="task in group.tasks" :key="task.id">
          <div class="row">
            <button class="summary" type="button" :aria-expanded="expanded === task.id" @click="expanded = expanded === task.id ? '' : task.id">
              <ChevronRight class="caret" :size="15" />
              <span class="identity">
                <strong class="truncate" :title="task.name">{{ task.name }}</strong>
                <small class="truncate" :title="task.address">{{ task.address }}</small>
              </span>
              <span class="state" :class="task.status" role="status">
                <LoaderCircle v-if="task.status === 'RUNNING'" class="spin" :size="14" />
                <Clock v-else-if="task.status === 'QUEUED'" :size="14" />
                <ShieldCheck v-else-if="task.status === 'WAITING'" :size="14" />
                <CheckCircle2 v-else-if="task.status === 'SUCCEEDED'" :size="14" />
                <CircleAlert v-else-if="task.status !== 'CANCELLED'" :size="14" />
                {{ statusText(task) }}
              </span>
              <span class="step">{{ task.status === 'SUCCEEDED' ? task.version : task.status === 'CANCELLED' ? '' : task.stage }}</span>
              <small class="time" :title="new Date(task.startedAt).toLocaleString('zh-CN')">{{ elapsed(task.startedAt, task.finishedAt) }}</small>
            </button>
            <div v-if="!active(task)" class="actions">
              <el-button v-if="task.result.nodeId" link type="primary" @click="emit('open', task.result.nodeId)">查看节点</el-button>
              <el-button v-if="isUpdate(task) && task.status === 'FAILED' && !running" size="small" @click="emit('retry', [task])">重试</el-button>
              <el-button v-if="task.status === 'UNREACHABLE' && task.result.nodeId" size="small"
                :loading="busy.has(task.id)" @click="act(task, 'test')">重新测试</el-button>
              <el-button text size="small" :disabled="busy.has(task.id)" :aria-label="'关闭' + operation(task) + '任务 ' + task.name"
                title="关闭此任务记录" @click="act(task, 'dismiss')"><X :size="14" /></el-button>
            </div>
          </div>
          <div v-if="task.status === 'WAITING'" class="challenge" role="alert">
            <p>请通过服务器控制台或管理员核对 <strong>{{ task.sshHost }}</strong> 的 SSH 主机指纹。
              {{ isUpdate(task) ? '请在 3 分钟内确认，本次核对仅对该节点的当前任务有效。' : '任务总时限为 3 分钟，含等待确认的时间。' }}</p>
            <code>{{ task.fingerprint }}</code>
            <div class="actions">
              <el-button size="small" :disabled="busy.has(task.id)" @click="act(task, 'cancel')">取消{{ action(task) }}</el-button>
              <el-button size="small" :type="task.overwrite ? 'danger' : 'primary'" :disabled="busy.has(task.id) || !task.sshHost || !task.fingerprint"
                @click="act(task, 'confirm')">指纹一致，继续{{ task.overwrite ? '覆盖部署' : action(task) }}</el-button>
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
            <div v-if="task.status === 'SUCCEEDED'">{{ task.stage }}</div>
            <ol :aria-label="operation(task) + '步骤'">
              <li v-for="(step, i) in task.steps" :key="i">
                <time>{{ new Date(step.startedAt).toLocaleTimeString('zh-CN', { hour12: false }) }}</time>
                <span>{{ step.stage }}</span>
                <span>{{ elapsed(step.startedAt, task.steps?.[i + 1]?.startedAt || task.finishedAt) }}</span>
              </li>
            </ol>
          </div>
        </article>
      </template>
    </div>
  </section>
</template>

<style scoped>
.setup-tasks { padding: 7px 14px; font-size: 13px; }
header, .batch, .row, .summary, .actions, .state { display: flex; gap: 10px; align-items: center; }
header { padding-block: 2px 6px; }
header h2 { font-size: 14px; }
header small, .batch small { flex: 1; }
.batch { background: var(--canvas); padding: 6px 10px; border-radius: 6px; }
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
