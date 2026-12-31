<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { CircleAlert, CircleCheck, LockKeyhole, Network, Rabbit, Rocket, ShieldCheck, Workflow } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { errorText, type AgentNode } from '../studio'
import { db, localDatabaseID, type Profile } from '../database/api'
import { engineNames, middlewareEngine } from '../database/engineTemplate'
import {
  agentIssue, middlewareDefaults, middlewareName, middlewareSettings, middlewareTargetChanged,
  middlewareTypes, type MiddlewareType,
} from './middlewareConnection'

const props = defineProps<{ profile?: Profile; agents: AgentNode[] }>()
const emit = defineEmits<{ close: []; saved: [profile: Profile, connect: boolean] }>()
const icons = { kafka: Network, nacos: Workflow, rabbitmq: Rabbit, rocketmq: Rocket }
const descriptions: Record<MiddlewareType, string> = {
  kafka: '填写可访问的 Broker 地址。仅读取集群和主题元数据，SASL/PLAIN 认证需要 TLS。',
  nacos: '连接 Nacos 3.x 运维 API，默认 8848。仅查看配置列表、服务和实例，隐藏配置正文。',
  rabbitmq: '连接已启用的管理插件，默认 HTTP 端口 15672。需要管理读取权限，不消费消息。',
  rocketmq: '填写 NameServer 地址。仅读取主题路由和集群信息，当前仅支持匿名访问。',
}
const products = middlewareTypes.filter(middlewareEngine)
const model = reactive<Profile>(props.profile ? { ...props.profile, readOnly: true } : {
  ...middlewareDefaults('kafka'), id: '', agentId: localDatabaseID, name: '', group: '', color: '#6154d9',
  host: '127.0.0.1', hasPassword: false,
})
const engine = computed(() => model.engine as MiddlewareType)
const route = computed(() => model.agentId === localDatabaseID ? '本机' : 'Agent')
const agents = computed(() => props.agents.filter(a => a.management !== 'REVOKED'))
const selected = computed(() => agents.value.find(a => a.id === model.agentId))
const local = computed(() => model.agentId === localDatabaseID)
const unavailable = computed(() => local.value ? '' : agentIssue(selected.value))
const scoped = computed(() => model.engine === 'nacos' || model.engine === 'rabbitmq')
const targetChanged = computed(() => middlewareTargetChanged(model, props.profile))
const password = ref(''), clearPassword = ref(false)
const problem = ref(''), success = ref(''), removed = ref(false)
const busy = ref<'' | 'test' | 'save' | 'connect'>('')
const warning = computed(() => {
  if (local.value) return ''
  if (unavailable.value) return unavailable.value
  if (!selected.value?.capabilities.database?.nativeEngines?.split(',').includes(model.engine))
    return '当前 Agent 未声明支持此中间件，请升级 Agent'
  return ''
})
const canSave = computed(() => !busy.value && (local.value || !!selected.value))
const ready = computed(() => canSave.value && !warning.value)
const stored = computed(() => model.hasPassword && !targetChanged.value && !clearPassword.value)
const clearHint = computed(() => model.hasPassword && targetChanged.value && !clearPassword.value && !password.value)
const scopeLabel = computed(() => engine.value === 'nacos' ? '命名空间 ID' : '虚拟主机')
let disposed = false
let abort: (() => void) | undefined

function choose(product: MiddlewareType) {
  if (busy.value || model.engine === product) return
  Object.assign(model, middlewareDefaults(product))
  clearPassword.value = removed.value = false
  password.value = ''
}
function selectTLS(enabled: boolean) {
  model.ssl = enabled
  if (!enabled) model.trustedCertificate = ''
}
const routeIdentity = computed(() => [model.agentId, selected.value?.address, selected.value?.tlsCertificate?.pem].join('\0'))
watch([model, password, clearPassword], () => { problem.value = success.value = '' }, { deep: true, flush: 'sync' })
// An entered replacement is as sensitive as an already stored credential.
// Never forward it to a newly selected destination, even before saving.
watch(() => [routeIdentity.value, model.engine, model.host, model.port, model.database, model.user, model.ssl, model.trustedCertificate],
  () => {
    if (password.value) {
      password.value = ''
      removed.value = true
    }
  }, { flush: 'sync' })
watch(password, value => { if (value) removed.value = false })
watch(clearPassword, () => { password.value = ''; removed.value = false })

async function act(action: 'test' | 'save' | 'connect') {
  if (!canSave.value || (action !== 'save' && !ready.value)) return
  problem.value = success.value = ''
  busy.value = action
  let stopped = false
  try {
    const settings = middlewareSettings(model, props.profile, password.value, clearPassword.value, action !== 'save')
    if (action === 'test') {
      const request = db.test(settings)
      abort = () => { stopped = true; void request.cancel() }
      const result = await request
      if (!disposed && !stopped) success.value = ['连接成功', result.product, result.version, '只读'].filter(Boolean).join(' · ')
    } else {
      const profile = await db.save(settings)
      if (!disposed) emit('saved', profile, action === 'connect')
    }
  } catch (reason) {
    if (!disposed && !stopped) {
      const text = errorText(reason)
      problem.value = password.value && text.includes(password.value) ? '连接失败，请检查目标地址、认证信息和权限' : text
    }
  } finally {
    abort = undefined
    busy.value = ''
  }
}
onBeforeUnmount(() => {
  disposed = true
  abort?.()
  password.value = ''
})
</script>

<template>
  <Modal :title="profile ? '编辑中间件连接' : '新建中间件连接'" width="min(740px, calc(100vw - 40px))"
    :busy="!!busy" @close="!busy && emit('close')">
    <div class="middleware-connection">
      <div class="types" role="group" aria-label="中间件类型">
        <button v-for="type in products" :key="type" type="button" :disabled="!!busy"
          :aria-pressed="engine === type" :data-engine="type" @click="choose(type)">
          <component :is="icons[type]" :size="17" />{{ engineNames[type] }}
        </button>
      </div>
      <p class="summary"><ShieldCheck :size="15" /><b>只读</b>{{ descriptions[engine] }}</p>
      <el-form label-position="top" :disabled="!!busy" @submit.prevent>
        <div class="pair">
          <el-form-item label="连接名称">
            <el-input v-model="model.name" :placeholder="middlewareName(model)" maxlength="64" aria-label="连接名称"/>
          </el-form-item>
          <el-form-item label="分组">
            <el-input v-model="model.group" maxlength="64" clearable placeholder="例如 测试环境" aria-label="分组"/>
          </el-form-item>
        </div>
        <div class="pair">
          <el-form-item label="连接方式">
            <div class="line">
              <el-select v-model="model.agentId" filterable aria-label="连接方式">
                <el-option :value="localDatabaseID" label="本机直连"/>
                <el-option v-for="node in agents" :key="node.id" :value="node.id"
                  :label="node.name + ' · ' + (node.connection !== 'ONLINE' ? '离线' : node.capabilities.database?.enabled ? '在线' : '中转未启用')"/>
              </el-select>
            </div>
          </el-form-item>
          <el-form-item v-if="scoped" :label="scopeLabel">
            <el-input v-model="model.database" :aria-label="scopeLabel" :placeholder="middlewareDefaults(engine).database" clearable/>
          </el-form-item>
          <p v-else class="hint">{{ local ? '使用本机网络访问服务' : '通过选定 Agent 的网络访问服务' }}</p>
        </div>
        <p v-if="warning" class="warning" role="status"><CircleAlert :size="15"/>{{ warning }}</p>
        <p v-else-if="!local"><ShieldCheck :size="15"/>通过 WSS 转发，主机名和端口需要从该 Agent 访问。</p>
        <div class="address">
          <el-form-item :label="engine === 'kafka' ? 'Broker 主机' : engine === 'rocketmq' ? 'NameServer 主机' : '管理接口主机'">
            <el-input v-model="model.host" aria-label="主机" placeholder="主机名或 IP" maxlength="255"/>
          </el-form-item>
          <el-form-item label="端口">
            <el-input-number v-model="model.port" :min="1" :max="65535" controls-position="right" aria-label="端口"/>
          </el-form-item>
        </div>
        <div v-if="engine !== 'rocketmq'" class="pair">
          <el-form-item :label="engine === 'kafka' ? 'SASL/PLAIN 用户名' : '用户名'">
            <el-input v-model="model.user" autocomplete="off" aria-label="用户名"
              :placeholder="engine === 'rabbitmq' ? '管理账号' : '允许匿名时留空'"/>
          </el-form-item>
          <el-form-item label="密码">
            <el-input v-model="password" :disabled="clearPassword" type="password" show-password autocomplete="new-password"
              :placeholder="stored ? '已加密保存，留空保留' : '输入密码'" aria-label="密码"/>
          </el-form-item>
        </div>
        <div class="checks">
          <el-checkbox :model-value="model.ssl" @update:model-value="value => selectTLS(!!value)">启用 TLS</el-checkbox>
          <el-checkbox v-model="model.production">标记为生产环境</el-checkbox>
          <el-checkbox v-if="model.hasPassword" v-model="clearPassword">清除原密码</el-checkbox>
        </div>
        <p v-if="removed || clearHint" class="warning"><LockKeyhole :size="14"/>
          {{ removed ? '连接目标变更，已移除刚输入的密码。' : '目标已变更，请重新输入密码或清除原密码。' }}
        </p>
        <p v-if="!model.ssl" class="warning"><CircleAlert :size="14"/>
          {{ route }}到服务端使用明文传输。{{ scoped ? '账号和密码可能被读取，建议启用 TLS。' : '请仅在可信网络中使用。' }}
        </p>
        <el-form-item v-else label="信任证书（可选）">
          <el-input v-model="model.trustedCertificate" type="textarea" :rows="3" spellcheck="false"
            :placeholder="'粘贴单张 PEM 格式的公开 CA 或服务器证书，留空使用' + route + '系统信任库。请勿粘贴私钥。'"
            aria-label="信任证书"/>
        </el-form-item>
      </el-form>
      <p v-if="problem" role="alert" class="error"><CircleAlert :size="15"/>{{ problem }}</p>
      <p v-else-if="success" role="status" class="success"><CircleCheck :size="15"/>{{ success }}</p>
    </div>
    <template #footer>
      <div class="actions">
        <el-button :disabled="!ready" :loading="busy === 'test'" @click="act('test')">测试连接</el-button>
        <span/>
        <el-button v-if="busy === 'test'" @click="abort?.()">停止</el-button>
        <el-button v-else :disabled="!!busy" @click="emit('close')">取消</el-button>
        <el-button :disabled="!canSave" :loading="busy === 'save'" @click="act('save')">保存</el-button>
        <el-button type="primary" :disabled="!ready" :loading="busy === 'connect'" @click="act('connect')">保存并连接</el-button>
      </div>
    </template>
  </Modal>
</template>

<style scoped>
.middleware-connection, .ep-form { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.middleware-connection { color: var(--text); overflow: auto; max-height: calc(100dvh - 196px); padding: 1px 5px 2px 1px; }
.middleware-connection > * { flex: none; }
.types, .pair, .address { display: grid; gap: 12px; min-width: 0; }
.types { grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 6px; }
.types button, .line, .actions, .checks, p { display: flex; gap: 7px; align-items: center; }
.types button { justify-content: center; background: var(--surface); color: var(--text); font-size: 13px; padding: 10px 5px; border-radius: 7px; border: 1px solid var(--line); }
.types button[aria-pressed=true] { color: var(--accent); border-color: var(--accent); background: color-mix(in srgb, var(--accent) 8%, var(--surface)); font-weight: 650; }
.types button:hover:not(:disabled) { border-color: var(--accent); }
.types button:disabled { cursor: default; opacity: .6; }
.pair { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.address { grid-template-columns: minmax(0, 1fr) 150px; }
.line, .ep-input-number, .ep-select { width: 100%; }
.ep-form-item { margin: 0; min-width: 0; }
.ep-form-item :deep(.ep-form-item__label) { margin-bottom: 5px; font-size: 13px; color: var(--text); }
.checks, .actions { flex-wrap: wrap; }
.checks { gap: 2px 20px; }
.checks .ep-checkbox { margin: 0; }
.actions span { flex: 1; }
.actions .ep-button { margin: 0; }
p { color: var(--muted); font-size: 12px; line-height: 1.6; margin: 0; overflow-wrap: anywhere; user-select: text; }
p :deep(svg), b { flex: none; }
.hint { align-self: end; min-height: 35px; }
.summary b, .success { color: var(--ep-color-success-dark-2, #237455); }
.warning { color: var(--ep-color-warning-dark-2, #94621a); }
.error { color: var(--ep-color-danger-dark-2, #b12b3c); }
@media (max-width: 670px) {
  .types { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .pair { grid-template-columns: minmax(0, 1fr); }
  .address { grid-template-columns: minmax(0, 1fr) 125px; }
}
</style>
