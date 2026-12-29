<script setup lang="ts">
import { computed, onMounted, ref, shallowRef, watch } from 'vue'
import { ElInputTag } from 'element-plus'
import { CheckCircle2, Database, FolderKey, Plus, RefreshCw, RotateCw, Save, Settings2, Terminal, Trash2 } from 'lucide-vue-next'
import { agentPort } from '../agentSetup'
import { agentSettings, changedSettings, settingsContent, settingsIssue, type AgentSettings } from '../remoteAgentConfig'
import { api, errorText, type AgentNode, type AgentUpdateRequest, type Credential } from '../studio'
import Modal from './Modal.vue'

const props = defineProps<{ node: AgentNode }>()
const emit = defineEmits<{ close: []; saved: [] }>()
const node = props.node
const port = agentPort(node.address) || (node.address.startsWith('http:') ? '80' : '443')
const credentials = shallowRef<Credential[]>([])
const selected = ref('')
const credential = computed(() => credentials.value.find(item => item.id === selected.value))
const fingerprint = ref('')
const source = shallowRef<{ revision: string; settings: AgentSettings }>()
const draft = ref<AgentSettings>()
const groups = [
  { label: '运行设置', icon: Settings2 }, { label: '授权目录', icon: FolderKey },
  { label: 'Agent Shell', icon: Terminal }, { label: '数据库中转', icon: Database },
]
const tab = ref(0)
const delimiter = /[,，\s]+/
const error = ref('')
const warning = ref('')
const notice = ref('')
type Action = 'read' | 'save' | 'restart'
const running = ref<Action | 'credentials' | ''>('')
const prompt = shallowRef<{ message: string; button: string; run: () => void; pin?: string }>()
const locked = computed(() => !!running.value || !!prompt.value)
const changes = computed(() => source.value && draft.value ? changedSettings(source.value.settings, draft.value) : [])
const issue = computed(() => draft.value ? settingsIssue(draft.value) : '')
const dirty = computed(() => changes.value.length > 0)
const canSave = computed(() => !locked.value && !!credential.value && dirty.value && !issue.value)
watch(draft, () => { notice.value = error.value = '' }, { deep: true, flush: 'sync' })

async function loadCredentials() {
  running.value = 'credentials'
  error.value = ''
  try {
    const items = await api.AgentUpdateCredentials(node.id) ?? []
    credentials.value = items
    const saved = items.find(item => item.id === node.sshCredentialId)
    selected.value = saved?.id || (!node.sshCredentialId && items.length === 1 ? items[0].id : '')
    if (!items.length) error.value = '缺少同一主机的 SSH 凭证，请在「凭证管理」添加原部署账户。'
  } catch (reason) { error.value = errorText(reason) }
  finally { running.value = '' }
}
onMounted(loadCredentials)

function discardOr(button: string, run: () => void) {
  if (locked.value) return
  if (dirty.value) prompt.value = { message: '当前修改尚未保存，继续将丢弃修改。', button, run }
  else run()
}
function close() {
  discardOr('放弃修改并关闭', () => emit('close'))
}
function choose(id: string) {
  if (id === selected.value) return
  discardOr('切换凭证', () => {
    selected.value = id
    source.value = undefined
    draft.value = undefined
    tab.value = 0
    fingerprint.value = error.value = warning.value = notice.value = ''
  })
}
function confirmPrompt() {
  const action = prompt.value
  prompt.value = undefined
  action?.run()
}
function restart() {
  if (!canSave.value) return
  prompt.value = {
    message: '保存后将重启「' + node.name + '」，节点会短暂离线。请确认其他控制端也已空闲。连接测试失败时会尝试回退配置。',
    button: '确认保存并重启', run: () => transfer('restart'),
  }
}

async function transfer(action: Action, pin = fingerprint.value) {
  const item = credential.value
  const current = source.value
  if (locked.value || !item || action !== 'read' && (!canSave.value || !current || !draft.value)) return
  const request: AgentUpdateRequest = {
    nodeId: node.id, address: node.address, credentialId: item.id, revision: item.revision,
    confirmedFingerprint: pin, expectedVersion: '', enrollOnly: false,
  }
  running.value = action
  error.value = notice.value = ''
  try {
    const result = action === 'read'
      ? await api.ReadRemoteAgentConfig(request)
      : await api.SaveRemoteAgentConfig(request, current!.revision, settingsContent(draft.value!), action === 'restart')
    if (result.fingerprint) {
      prompt.value = {
        message: '请通过服务器控制台或管理员核对 ' + item.host + ' 的 SSH 主机指纹。仅在本次编辑中有效。',
        pin: result.fingerprint, button: action === 'read' ? '指纹一致，继续读取' : '指纹一致，继续保存',
        run: () => transfer(action, result.fingerprint),
      }
      return
    }
    const settings = agentSettings(result.content)
    if (!result.revision) throw new Error('读取的配置缺少版本，请重新读取 agent.json')
    fingerprint.value = pin
    source.value = { revision: result.revision, settings }
    draft.value = structuredClone(settings)
    warning.value = result.warning
    if (action !== 'read') {
      notice.value = action === 'restart' ? '配置已保存，Agent 已重启并通过连接测试。' : '配置已保存。请在节点空闲时点击「重启 Agent」使修改生效。'
      emit('saved')
    }
  } catch (reason) { error.value = errorText(reason) }
  finally { running.value = '' }
}
</script>

<template>
  <Modal title="远程配置 · agent.json" :busy="locked || dirty" :width="source ? 'min(790px, calc(100vw - 40px))' : 'min(600px, calc(100vw - 40px))'" @close="close">
    <div class="remote-config">
      <div class="node">
        <strong>{{ node.name }}</strong><span>{{ node.address }}</span>
        <code>~/workstudio-agent-{{ port }}/agent.json</code>
      </div>
      <p v-if="!source">适用于通过 SSH 一键部署的 Linux 节点。请选择原部署账户，读取服务器上的运行配置。无需开启 Agent Shell。</p>
      <div class="connection">
        <span>SSH 凭证</span>
        <el-select :model-value="selected" aria-label="SSH 凭证" filterable placeholder="选择原部署账户的 SSH 凭证"
          :loading="running === 'credentials'" :disabled="locked || !credentials.length" @update:model-value="choose">
          <el-option v-for="item in credentials" :key="item.id" :label="item.name + ' · ' + item.username + '@' + item.host" :value="item.id" />
        </el-select>
        <el-button v-if="!credentials.length && !running" @click="loadCredentials">重试</el-button>
        <el-button v-else :type="source ? 'default' : 'primary'" :loading="running === 'read'" :disabled="locked || !credential"
          @click="discardOr('放弃修改并重新读取', () => transfer('read'))">
          <RefreshCw v-if="running !== 'read'" :size="15" />{{ source ? '重新读取' : '读取配置' }}
        </el-button>
      </div>
      <template v-if="source && draft">
        <nav class="groups" aria-label="配置分组">
          <button v-for="(group, index) in groups" :key="group.label" type="button" :aria-pressed="tab === index" @click="tab = index">
            <component :is="group.icon" :size="15" />{{ group.label }}
          </button>
        </nav>
        <el-form class="fields" label-position="top" :disabled="locked" @submit.prevent>
          <template v-if="tab === 0">
            <div class="build-options">
              <el-form-item label="工作目录">
                <el-input v-model="draft.workDir" aria-label="工作目录" placeholder="留空使用安装目录下的 workspaces" clearable />
                <small>填写 Agent 所在机器上的绝对路径，例如 /srv/builds。</small>
              </el-form-item>
              <el-form-item label="并发上限">
                <el-input-number v-model="draft.maxConcurrency" aria-label="并发上限" :min="1" :max="64" :precision="0" />
                <small>所有控制端共享，最多 64 个任务。</small>
              </el-form-item>
            </div>
            <el-form-item label="日志脱敏变量">
              <ElInputTag v-model="draft.redactEnv" aria-label="日志脱敏变量" save-on-blur :delimiter="delimiter" placeholder="例如 API_TOKEN，回车添加" />
              <small>填写环境变量名，Agent 会在日志中隐藏对应的值。多个名称可用逗号分隔。</small>
            </el-form-item>
            <el-form-item label="额外检测的系统工具">
              <ElInputTag v-model="draft.systemTools" aria-label="额外检测的系统工具" save-on-blur :delimiter="delimiter" placeholder="例如 go, mvn, git" />
              <small>从 Agent 的 PATH 中检测这些命令。输入后按回车添加。</small>
            </el-form-item>
          </template>
          <template v-else-if="tab === 1">
            <div class="row-actions">
              <strong>授权目录 · {{ draft.authorizedDirectories.length }}</strong>
              <el-button size="small" :disabled="locked" @click="draft.authorizedDirectories.push({ alias: '', path: '' })">
                <Plus :size="14" />添加目录
              </el-button>
            </div>
            <p>允许任务按别名复制文件。目录使用 Linux 绝对路径，不能与 Agent 安装目录或工作目录重叠。</p>
            <div v-if="!draft.authorizedDirectories.length" class="empty">尚未授权任何目录</div>
            <div v-for="(row, index) in draft.authorizedDirectories" :key="index" class="directory">
              <el-input v-model="row.alias" :aria-label="'目录别名 ' + (index + 1)" placeholder="别名，例如 logs" />
              <el-input v-model="row.path" :aria-label="'授权路径 ' + (index + 1)" placeholder="绝对路径，例如 /srv/logs" />
              <el-button text type="danger" :disabled="locked" :aria-label="'移除目录 ' + (index + 1)" title="移除目录" @click="draft.authorizedDirectories.splice(index, 1)">
                <Trash2 :size="15" />
              </el-button>
            </div>
          </template>
          <template v-else-if="tab === 2">
            <label class="policy"><span>开启 Agent Shell</span><el-switch v-model="draft.shell.enabled" aria-label="开启 Agent Shell" /></label>
            <label class="policy"><span>仅允许白名单命令</span><el-switch v-model="draft.shell.allowlistEnabled" aria-label="仅允许白名单命令" /></label>
            <p v-if="draft.shell.allowlistEnabled">沿用服务器上的命令白名单。空名单禁止所有命令。白名单模式下无法打开交互终端和文件管理。</p>
            <p v-else-if="draft.shell.enabled" class="warning">已授权的控制端将可使用 Agent 运行账户的权限打开交互终端和文件管理。</p>
            <p v-else>关闭 Agent Shell 后仍可执行远程构建。</p>
            <el-form-item label="终端和文件管理初始目录">
              <el-input v-model="draft.shell.directory" aria-label="终端和文件管理初始目录" placeholder="留空使用各控制端的独立目录" clearable />
              <small>填写 Linux 绝对路径。初始目录不会限制账户对其他目录的访问。</small>
            </el-form-item>
          </template>
          <template v-else>
            <label class="policy"><span>开启数据库中转</span><el-switch v-model="draft.database.enabled" aria-label="开启数据库中转" /></label>
            <div class="row-actions">
              <el-checkbox v-model="draft.database.readOnly">强制只读</el-checkbox>
              <el-checkbox v-model="draft.database.fileAccess">允许文件数据库（H2、SQLite、DuckDB）</el-checkbox>
            </div>
            <p v-if="draft.database.fileAccess" class="warning">文件库 SQL 可能访问 Agent 本地文件，仅向可信控制端开放。</p>
            <el-form-item label="允许的数据库目标">
              <ElInputTag v-model="draft.database.allowedHosts" aria-label="允许的数据库目标" save-on-blur :delimiter="delimiter" placeholder="例如 db.lan:3306, [::1]:5432" />
              <small :class="{ warning: !draft.database.allowedHosts.length }">留空允许所有可达目标。输入主机和端口后按回车添加，不支持通配符。</small>
            </el-form-item>
            <div class="limits">
              <el-form-item label="物理连接上限">
                <el-input-number v-model="draft.database.maxSessions" aria-label="物理连接上限" :min="1" :max="32" :precision="0" />
              </el-form-item>
              <el-form-item label="空闲断开时间（分钟）">
                <el-input-number v-model="draft.database.idleMinutes" aria-label="空闲断开时间" :min="1" :max="1440" :precision="0" />
              </el-form-item>
            </div>
          </template>
        </el-form>
        <p v-if="issue" class="inline-error" role="alert">{{ issue }}</p>
        <p v-else-if="notice" class="success" role="status"><CheckCircle2 :size="15" />{{ notice }}</p>
        <p v-else-if="dirty" class="warning" role="status">尚未保存 · {{ changes.join('、') }}</p>
        <p v-else>节点身份、监听地址、证书、口令、白名单命令和 Java 路径均沿用服务器配置。</p>
      </template>
      <div v-if="warning" class="warning" role="alert">{{ warning }}</div>
      <div v-if="error" class="inline-error" role="alert">{{ error }}</div>
    </div>
    <template #footer>
      <div v-if="prompt" class="confirm" role="alert">
        {{ prompt.message }}<code v-if="prompt.pin">{{ prompt.pin }}</code>
      </div>
      <div class="row-actions dialog-footer-actions">
        <template v-if="prompt">
          <el-button @click="prompt = undefined">取消</el-button>
          <el-button type="primary" @click="confirmPrompt">{{ prompt.button }}</el-button>
        </template>
        <template v-else>
          <small v-if="source">{{ running === 'restart' ? '正在保存、重启并验证连接…' : '请在节点空闲时保存，重启后生效。' }}</small>
          <el-button :disabled="!!running" @click="close">关闭</el-button>
          <template v-if="source">
            <el-button :disabled="!canSave" :loading="running === 'save'" @click="transfer('save')">
              <Save v-if="running !== 'save'" :size="15" />仅保存
            </el-button>
            <el-button type="primary" :disabled="!canSave" :loading="running === 'restart'" @click="restart">
              <RotateCw v-if="running !== 'restart'" :size="15" />保存并重启
            </el-button>
          </template>
        </template>
      </div>
    </template>
  </Modal>
</template>

<style scoped>
.remote-config { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; font-size: 13px; line-height: 1.6; overflow-wrap: anywhere; }
.node, .success { display: flex; align-items: center; gap: 5px 10px; flex-wrap: wrap; }
.dialog-footer-actions small, .row-actions strong { margin-right: auto; }
.node code { margin-left: auto; }
.node span, p, small { margin-block: 0; color: var(--muted); }
.connection { display: grid; grid-template-columns: auto minmax(0, 1fr) auto; align-items: center; gap: 10px; }
.groups { display: flex; gap: 4px; padding: 4px; border-radius: 9px; background: var(--canvas); flex-wrap: wrap; }
.groups button { flex: 1 1 auto; border: 0; border-radius: 6px; background: transparent; display: flex; align-items: center; justify-content: center; gap: 6px; color: var(--muted); padding: 8px; cursor: pointer; }
.groups button:hover { color: var(--accent); }
.groups button[aria-pressed=true] { background: var(--surface); color: var(--accent-dark); font-weight: 600; box-shadow: 0 1px 4px rgb(20 17 47 / 10%); }
.fields { display: grid; gap: 14px; min-height: 285px; align-content: start; grid-template-columns: minmax(0, 1fr); }
.fields :deep(.ep-form-item) { margin: 0; }
.fields small { display: block; width: 100%; font-size: 12px; line-height: 1.5; margin-top: 6px; }
.build-options, .limits, .directory { display: grid; grid-template-columns: minmax(0, 1fr) 205px; gap: 14px; }
.limits { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.directory { grid-template-columns: minmax(0, 1fr) minmax(0, 2fr) auto; gap: 8px; }
.policy { display: flex; justify-content: space-between; align-items: center; font-weight: 600; border-bottom: 1px solid var(--line); padding-bottom: 7px; }
.empty { text-align: center; border: 1px dashed var(--line); color: var(--muted); border-radius: 7px; padding: 35px; }
.row-actions { flex-wrap: wrap; }
.warning { color: #975717; }
code { color: var(--text); font: 12px/1.6 'Cascadia Mono', Consolas, monospace; user-select: text; }
.success { color: #137453; }
.confirm { text-align: left; font-size: 13px; line-height: 1.6; padding: 10px 12px; border-radius: 8px; margin-bottom: 10px; color: #855010; background: #fff6e7; overflow-wrap: anywhere; }
.confirm code { display: block; }
@media (max-width: 630px) {
  .build-options, .limits { grid-template-columns: minmax(0, 1fr); }
  .node code { margin-left: 0; }
}
</style>
