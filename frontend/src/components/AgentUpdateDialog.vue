<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { Events } from '@wailsio/runtime'
import { CheckCircle2, RefreshCw } from 'lucide-vue-next'
import { api, errorText, type AgentNode, type AgentUpdateRequest, type AgentUpdateResult, type Credential } from '../studio'
import Modal from './Modal.vue'

const props = defineProps<{ nodes: AgentNode[]; mode: 'update' | 'batch' | 'restart'; enrollOnly?: boolean }>()
const emit = defineEmits<{ close: [submitted: string[]] }>()
const batch = props.mode === 'batch'
const restart = props.mode === 'restart'
const enrollOnly = ref(!!props.enrollOnly)
const action = computed(() => restart ? '重启' : enrollOnly.value ? '登记证书' : '更新')

interface UpdateRow {
  node: AgentNode
  items: Credential[]
  credentialID: string
  problem: string
}

const rows = ref<UpdateRow[]>(props.nodes.map(node => ({
  node, items: [], credentialID: '', problem: '',
})))
const loading = ref(true)
const busy = ref(false)
const problem = ref('')
const restartStage = ref('')
const restartResult = ref<AgentUpdateResult>()
const finished = computed(() => !!restartResult.value && !restartResult.value.fingerprint)
const credential = (row: UpdateRow) => row.items.find(item => item.id === row.credentialID)
const pending = computed(() => rows.value.flatMap(row => {
  const item = credential(row)
  return item ? [{ node: row.node, item }] : []
}))
const skipped = computed(() => rows.value.length - pending.value.length)
const reinstall = computed(() => pending.value.filter(row => row.node.versionStatus === 'current').length)
const shellChanges = computed(() => props.nodes.filter(node => {
  const shell = node.capabilities.shell
  return shell?.enabled && !shell.allowlistEnabled && !shell.native
}).map(node => node.name))
const submitLabel = computed(() => {
  if (restart) return busy.value ? '正在重启' : '确认重启'
  if (busy.value) return '正在提交'
  return (enrollOnly.value ? '仅登记证书' : '一键更新') + (batch ? '（' + pending.value.length + '）' : '')
})

function directory(node: AgentNode) {
  const port = node.address.match(/:(\d+)$/)?.[1] || (node.address.startsWith('http:') ? '80' : '443')
  return '~/workstudio-agent-' + port
}

if (restart) {
  const unsubscribe = Events.On('agent:restart', ({ data }) => {
    if (busy.value && props.nodes[0].id === data?.id) restartStage.value = data.stage
  })
  onUnmounted(unsubscribe)
}

onMounted(async () => {
  for (const row of rows.value) {
    try {
      const choices = await api.AgentUpdateCredentials(row.node.id) ?? []
      row.items = choices
      const previous = choices.find(item => item.id === row.node.sshCredentialId)
      if (previous) row.credentialID = previous.id
      else if (!row.node.sshCredentialId && choices.length === 1) row.credentialID = choices[0].id
      if (!choices.length) row.problem = '缺少同一主机的 SSH 凭证，请在「凭证管理」中添加。'
    } catch (error) { row.problem = errorText(error) }
  }
  loading.value = false
})

function choose(row: UpdateRow, id: string) {
  row.credentialID = id
  restartResult.value = undefined
  problem.value = ''
}

async function submit(confirmedFingerprint = '') {
  if (busy.value || loading.value || finished.value || !pending.value.length) return
  const requests = pending.value.map(({ node, item }): AgentUpdateRequest => ({
    nodeId: node.id, address: node.address, credentialId: item.id, revision: item.revision,
    confirmedFingerprint, expectedVersion: batch ? node.version : '', enrollOnly: !restart && enrollOnly.value,
  }))
  busy.value = true
  problem.value = ''
  try {
    if (restart) {
      restartStage.value = '检查节点状态'
      restartResult.value = undefined
      restartResult.value = await api.RestartAgent(requests[0])
    } else {
      await api.StartAgentUpdates(requests)
      emit('close', requests.map(request => request.nodeId))
    }
  } catch (error) {
    problem.value = errorText(error)
  } finally { busy.value = false }
}

function close() {
  if (!busy.value) emit('close', finished.value ? [props.nodes[0].id] : [])
}
</script>

<template>
  <Modal :title="batch ? '批量更新 Agent' : restart ? '重启 Agent' : '更新 Agent'" :busy="busy"
    :width="batch ? 'min(730px, calc(100vw - 40px))' : 'min(540px, calc(100vw - 40px))'" @close="close">
    <div class="agent-update">
      <div v-if="!finished && restart" class="notice">
        <strong>通过 SSH 重启一键部署的 Linux Agent</strong>
        <p>按原启动方式重新加载 <code>agent.json</code>，保留当前程序、证书和配置。服务器和桌面应用会继续运行。</p>
        <p class="warning">节点会短暂离线。若有其他控制端共用此节点，请先确认它们的任务也已结束。</p>
      </div>
      <div v-else-if="!finished" class="notice">
        <strong v-if="!enrollOnly">桌面端内置 Agent {{ nodes[0]?.bundledVersion || '未打包' }} · Linux x64 / ARM64</strong>
        <p v-if="!enrollOnly">本机 ID 待登记或本机客户端证书已过期时，自动只登记证书。其他情况将更新程序并重启 Agent，请先确认所有控制端的任务已结束。</p>
        <el-checkbox v-model="enrollOnly" :disabled="busy">仅登记本机证书，不更新程序或重启 Agent</el-checkbox>
        <p v-if="enrollOnly">通过 SSH 将本机公钥证书合并到 <code>agent.json</code>。已过期时使用原私钥续期，已登记且有效时只验证连接。若服务器不支持在线登记，将停止操作。</p>
        <p>提交后任务将在后台运行，请在「远程 Agent」主页查看进度和核对 SSH 主机指纹。</p>
        <p v-if="batch">依次处理已选凭证的节点，单台失败或需要核对指纹时继续处理其他节点。</p>
        <p v-if="!enrollOnly && shellChanges.length" class="warning">「{{ shellChanges.join('、') }}」升级后将默认开放原生终端和文件管理，命令使用 Agent 账户权限。若只允许预设命令，请先将 <code>shell.allowlistEnabled</code> 设为 <code>true</code>。</p>
        <p v-if="!enrollOnly && reinstall" class="warning">{{ batch ? reinstall + ' 个节点' : '当前节点' }}与内置版本相同，更新程序时会重新安装并重启。</p>
        <p v-if="!enrollOnly && !batch && nodes[0]?.versionStatus === 'ahead'" class="warning">当前节点版本更高，更新程序时会降级到内置版本。</p>
      </div>
      <div v-for="row in rows" :key="row.node.id" class="entry" :class="{ batch }">
        <div class="node">
          <strong>{{ row.node.name }}</strong>
          <span>{{ row.node.address }} · {{ row.node.version || '未知版本' }}</span>
          <small v-if="!finished"><code>{{ directory(row.node) }}/{{ restart || enrollOnly ? 'agent.json' : 'workstudio-agent' }}</code></small>
        </div>
        <div v-if="finished" role="status" class="success">
          <CheckCircle2 :size="16" />已重启并通过连接测试{{ restartResult?.version ? ' · ' + restartResult.version : '' }}
        </div>
        <div v-else class="account">
          <el-select :model-value="row.credentialID" :aria-label="row.node.name + ' 的 SSH 凭证'" filterable
            :loading="loading" :disabled="busy || loading || !row.items.length" placeholder="选择原部署账户的 SSH 凭证"
            @update:model-value="id => choose(row, id)">
            <el-option v-for="item in row.items" :key="item.id" :value="item.id"
              :label="item.name + ' · ' + item.username + '@' + item.host" />
          </el-select>
          <small v-if="restart && busy" class="progress" role="status">{{ restartStage }}…</small>
          <small v-else-if="restartResult?.fingerprint" class="warning">等待核对指纹</small>
          <small v-else-if="!loading && !row.credentialID" class="warning">未选凭证{{ batch ? '，本次跳过' : '' }}</small>
          <small v-else-if="!loading">{{ row.credentialID === row.node.sshCredentialId ? '沿用上次凭证' : action + '成功后记住此凭证' }}</small>
        </div>
        <div v-if="restartResult?.fingerprint" class="notice full" role="alert">
          请通过服务器控制台或管理员核对 {{ credential(row)?.host }} 的 SSH 主机指纹。仅对本次重启有效。
          <div><code>{{ restartResult.fingerprint }}</code></div>
          <el-button type="primary" size="small" :disabled="busy" @click="submit(restartResult.fingerprint)">指纹一致，继续重启</el-button>
        </div>
        <div v-if="row.problem" class="inline-error full" role="alert">{{ row.problem }}</div>
      </div>
      <div v-if="problem" class="inline-error" role="alert">{{ problem }}</div>
      <div v-if="restartResult?.warning" class="warning" role="alert">{{ restartResult.warning }}</div>
    </div>
    <template #footer>
      <div class="row-actions dialog-footer-actions">
        <span v-if="batch && !loading" class="summary" role="status">共 {{ rows.length }} 台 · 待提交 {{ pending.length }}
          <template v-if="skipped"> · 跳过 {{ skipped }}</template>
        </span>
        <el-button :type="finished ? 'primary' : 'default'" :disabled="busy" @click="close">{{ finished ? '完成' : '取消' }}</el-button>
        <el-button v-if="!finished && !restartResult?.fingerprint" type="primary" :loading="busy"
          :disabled="loading || busy || !pending.length" @click="submit()">
          <RefreshCw v-if="!busy" :size="15" />{{ submitLabel }}
        </el-button>
      </div>
    </template>
  </Modal>
</template>

<style scoped lang="scss">
.agent-update { display: grid; gap: 12px; line-height: 1.65; font-size: 13px; overflow-wrap: anywhere; }
.entry, .node, .account { display: grid; gap: 6px; min-width: 0; }
.entry.batch { grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); align-items: center; gap: 8px 16px; }
.entry + .entry { border-top: 1px solid var(--line); padding-top: 12px; }
.node { gap: 2px; }
.node span, small, .summary { color: var(--muted); font-size: 12px; }
.notice { padding: 10px 12px; background: var(--canvas); border: 1px solid var(--line); border-radius: 9px; }
.notice p { margin: 5px 0 0; color: var(--muted); }
.full { grid-column: 1 / -1; }
.full .ep-button { margin-top: 6px; }
code { font-size: 12px; user-select: text; }
.progress { color: var(--accent-dark); }
.warning, .notice .warning { color: #965712; }
.success { display: flex; align-items: center; gap: 8px; color: #137453; }
.summary { margin-right: auto; }
</style>
