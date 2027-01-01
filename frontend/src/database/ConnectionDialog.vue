<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { Browser } from '@wailsio/runtime'
import { Check, CircleAlert, CircleCheck, Coffee, Download, FileKey2, LockKeyhole, RefreshCw, Search, Server, ShieldCheck, X } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { api, errorText, formatBytes, type AgentNode } from '../studio'
import { db, localDatabaseID, type Driver, type DriverProgress, type Profile, type Settings } from './api'
import {
  catalogJava, certificatePem, connectionDefaults, defaultAgentJdk, driverOptions, engineMatches, engineNames as names,
  jdkCatalog, rememberAgentJdk, requiredJava, validJdkVersion,
} from './connection'
import { defaultDatabaseConnections, poolFields, poolOverrides, poolValues } from './connectionPool'
import { formatJdbc, jdbcOptionName, parseJdbc, validJdbcValue } from './jdbc'
import { connectionTemplate, jdbcOptionNames, middlewareEngine, profileEngine } from './engineTemplate'
import DbEngineIcon from './DbEngineIcon.vue'

const props = defineProps<{ profile?: Profile; agentId?: string }>()
const emit = defineEmits<{ close: []; saved: [profile: Profile, connect: boolean] }>()
const colors = ['#6154d9', '#087bb8', '#138675', '#c07614', '#cb4562', '#6a7489']
const model = reactive<Profile>(props.profile ? { ...props.profile } : {
  id: '', agentId: props.agentId || '', name: '', engine: 'mysql', driverId: '', host: '127.0.0.1',
  database: '', user: '', group: '', port: 3306, ssl: false, readOnly: false, hasPassword: false, color: colors[0],
})
const password = ref('')
const sentinelPassword = ref('')
const clearPassword = ref(false)
const search = ref('')
const agents = shallowRef<AgentNode[]>([])
type Catalog = Awaited<ReturnType<typeof db.drivers>>
const inventory = shallowRef<Catalog>()
const catalog = computed<Driver[]>(() => inventory.value?.drivers.filter(d => !middlewareEngine(d.engine)) ?? [])
const loading = ref(false)
const busy = ref<'install' | 'save' | 'test' | 'connect' | ''>('')
const problem = ref('')
const catalogWarning = ref('')
const success = ref('')
const certificateName = ref(model.trustedCertificate ? '已绑定证书' : '')
const certPicker = ref<HTMLInputElement>()
const progress = shallowRef<DriverProgress>()
const selected = computed(() => agents.value.find(a => a.id === model.agentId))
const local = computed(() => model.agentId === localDatabaseID)
const location = computed(() => local.value ? '本机' : 'Agent')
const policy = computed(() => selected.value?.capabilities.database)
const generic = computed(() => model.engine === 'generic')
const template = computed(() => connectionTemplate(driver.value?.engine ?? profileEngine(model), driver.value))
const native = computed(() => template.value.protocol === 'builtin')
const modelClient = computed(() => template.value.workspace === 'graph' || template.value.workspace === 'vector')
// Keep the pre-negotiation client set in sync with DatabasePolicy.SupportsNative.
const missingClient = computed(() => native.value && !local.value && online.value &&
  !(policy.value?.nativeEngines || 'mongodb,redis,influxdb,elasticsearch').split(',').includes(template.value.id))
const client = computed(() => template.value.client || template.value.id)
const redisMode = computed(() => client.value === 'redis' ? model.options?.redisMode || 'standalone' : '')
const sentinelAuth = computed(() => redisMode.value === 'sentinel' && model.options?.sentinelAuth === 'true')
function setRedisMode(mode: string) {
  if (mode === redisMode.value) return
  if (model.port === (redisMode.value === 'sentinel' ? 26379 : 6379)) model.port = mode === 'sentinel' ? 26379 : 6379
  model.options = mode === 'standalone' ? undefined : { redisMode: mode }
  if (mode === 'cluster') model.database = '0'
}
function setSentinelAuth(enabled: boolean) {
  changeOption('sentinelAuth', enabled ? 'true' : undefined)
  if (!enabled) changeOption('sentinelUser')
}
const isFile = computed(() => !!template.value.file)
const pool = reactive(poolValues(model.pool))
const optionsPool = computed(() => poolOverrides(pool, isFile.value || native.value))
const sharedLimit = computed(() => local.value ? defaultDatabaseConnections : policy.value?.maxSessions)
const connectionLimit = computed(() => Math.min(pool.maxConnections || 5, sharedLimit.value || 12))
const databasePlaceholder = computed(() => isFile.value ? (local.value ? '绝对路径、文件名或 :memory:' : '文件名或 :memory:')
  : template.value.placeholder ?? '默认连接的数据库名')
const canUseTLS = computed(() => !!template.value.tls)
const online = computed(() => local.value || selected.value?.connection === 'ONLINE' && !!policy.value?.enabled && selected.value.address.startsWith('https://'))
const legacyAgent = computed(() => !local.value && online.value && !loading.value && !policy.value?.pooled)
const products = computed(() => {
  const q = search.value.trim().toLowerCase()
  return [...new Set(['generic', ...catalog.value.map(d => d.engine), ...Object.keys(names)])]
    .filter(id => !middlewareEngine(id) && (!q || engineMatches(id, q)))
})
const choices = new Map<string, string>()
if (model.driverId) choices.set(model.engine, model.driverId)
// Keep drafts per node. Existing profiles, including those saved before the
// selector was added, must never inherit a later default for new connections.
const jdkChoices = reactive(new Map<string, string>())
const jdkVersion = computed({
  get() {
    if (local.value || !model.agentId) return ''
    const draft = jdkChoices.get(model.agentId)
    if (draft !== undefined) return draft
    if (props.profile) return props.profile.agentId === model.agentId ? props.profile.jdkVersion || '' : ''
    return defaultAgentJdk(model.agentId)
  },
  set(version: string) { jdkChoices.set(model.agentId, version) },
})
const jdks = computed(() => policy.value?.managedJdk ? (inventory.value?.jdks ?? []).filter(item =>
  validJdkVersion(item.version) && Number.isSafeInteger(item.major) && (item.major === 0 || item.major >= 17)) : [])
const jdk = computed(() => jdks.value.find(item => item.version === jdkVersion.value))
const automaticJava = computed(() => catalogJava(catalog.value))
const activeCatalog = computed(() => jdkCatalog(catalog.value, jdkVersion.value ? jdk.value?.major ?? 0 : undefined))
const versions = computed(() => driverOptions(activeCatalog.value, model.engine, model.driverId))
const driver = computed(() => versions.value.driver)
const jdkIssue = computed(() => {
  if (local.value || native.value || !jdkVersion.value || loading.value || !online.value) return ''
  if (!policy.value?.managedJdk) return '当前 Agent 不支持指定 JDK，请升级 Agent 或切换为自动。'
  if (!jdk.value) return '此节点已找不到所选的 JDK，请重新选择，或安装后刷新。'
  return ''
})
const warning = computed(() => {
  if (catalogWarning.value || loading.value) return catalogWarning.value
  if (!local.value) {
    if (!selected.value) return '请先在远程 Agent 页面添加或选择一个节点'
    if (selected.value.connection !== 'ONLINE') return 'Agent 当前离线。可先保存配置，上线后再连接。'
    if (!selected.value.address.startsWith('https://')) return '数据库中转要求 Agent 使用 HTTPS'
    if (!policy.value) return '请先升级 Agent 至具备数据库中转能力的版本'
    if (!policy.value.enabled) return '请在 Agent 的 agent.json 中开启 database.enabled 并重启节点'
  }
  if (native.value || jdkVersion.value || versions.value.java) return ''
  if (local.value) return '未检测到可用的 JDK。请在本机「工具链」配置 JDK 17 或更高版本后刷新。'
  return selected.value?.capabilities.toolchains?.some(tool => tool.name === 'java')
    ? '' : '尚未确认 Agent 的 JDBC 运行环境。请检查 JDK 或 database.java 配置。'
})
const addressDraft = ref<string>()
const invalidAddress = ref('')
const address = computed(() => formatJdbc(model, driver.value))
const optionNames = computed(() => driver.value ? jdbcOptionNames(driver.value) : [])
const selectedOptions = computed(() => Object.keys(model.options ?? {}))
const selectedKeys = computed(() => new Set(selectedOptions.value.map(name => name.toLowerCase())))
const unusedOptions = computed(() => optionNames.value.filter(name => !selectedKeys.value.has(name.toLowerCase())))
const legacyOptions = computed(() => !local.value && online.value && !loading.value && !policy.value?.jdbcOptions)
const optionIssue = computed(() => {
  if (redisMode.value) {
    if (redisMode.value === 'sentinel' && !model.options?.redisMaster?.trim()) return '请填写 Sentinel 监控的主节点名称'
    if (sentinelAuth.value && !sentinelPassword.value && (!model.hasPassword || changed.value || password.value || clearPassword.value))
      return '请填写 Sentinel 密码，或关闭 Sentinel 认证'
    return ''
  }
  if (!selectedOptions.value.length || !driver.value || loading.value) return ''
  if (legacyOptions.value) return '使用额外 JDBC 参数需要升级 Agent。'
  for (const name of selectedOptions.value) {
    const value = model.options?.[name]
    if (!value) return '请填写参数值或移除空参数'
    if (!validJdbcValue(value)) return name + ' 的值不能含分号、控制字符或首尾空白，最长 512 字节'
  }
  return ''
})
const isReady = computed(() => online.value && !missingClient.value && driver.value?.installed && !versions.value.incompatible && !jdkIssue.value &&
  (local.value || !isFile.value || policy.value?.fileAccess))
const fallbackName = computed(() => (generic.value && driver.value
  ? driver.value.engine === 'generic' ? driver.value.name : title(driver.value.engine)
  : title(model.engine)) + ' · ' + (model.database.trim() || model.host.trim() || selected.value?.name || '连接'))
const changed = computed(() => {
  const old = props.profile
  if (!old?.hasPassword) return false
  return (['agentId', 'engine', 'driverId', 'host', 'port', 'database', 'user', 'ssl', 'trustedCertificate'] as const)
    .some(key => (old[key] ?? '') !== (model[key] ?? '')) ||
    [...Object.keys(old.options ?? {}), ...selectedOptions.value].some(key => old.options?.[key] !== model.options?.[key])
})
function title(id: string) { return names[id] || id }
function label(d: Driver) {
  const kind = d.kind === 'compatible' ? '兼容' : d.kind === 'custom' ? '本地' : '原生'
  const prefix = generic.value && d.engine !== 'generic' && !d.name.startsWith(title(d.engine)) ? title(d.engine) + ' · ' : ''
  return prefix + d.name + '  ' + d.version + ' · ' + kind + ' · JDK ' + requiredJava(d) + '+'
}
function selectProduct(engine: string) {
  if (model.engine === engine) return
  resetAddress()
  model.options = undefined
  model.engine = engine
  model.driverId = choices.get(engine) || ''
  const first = loading.value ? undefined : driver.value
  if (first) model.driverId = first.id
  Object.assign(model, connectionDefaults(first?.engine ?? engine, first?.port))
  model.ssl = false
  if (!isFile.value && !model.host) model.host = '127.0.0.1'
  password.value = ''
  clearPassword.value = false
}
function selectDriver(id: string) {
  const old = driver.value
  resetAddress()
  choices.set(model.engine, id)
  model.driverId = id
  const next = driver.value
  if (!next) return
  if (old?.engine !== next.engine || old?.urlPrefix !== next.urlPrefix) {
    model.options = undefined
    model.ssl = false
    password.value = ''
    clearPassword.value = false
    if (old?.engine !== next.engine || next.engine === 'generic') {
      Object.assign(model, connectionDefaults(next.engine, next.port))
      if (!isFile.value && !model.host) model.host = '127.0.0.1'
      return
    }
  }
  if (!model.port || model.port === old?.port) model.port = next.port
}
function resetAddress() {
  addressDraft.value = undefined
  invalidAddress.value = ''
}
function typeAddress(input: string) {
  addressDraft.value = input
  invalidAddress.value = ''
  if (!input.trim()) return
  try {
    const { driver: next, ...fields } = parseJdbc(input, activeCatalog.value, driver.value)
    if (next.id !== model.driverId) {
      const username = isFile.value ? '' : model.user
      if (!generic.value && next.engine !== model.engine) selectProduct(next.engine)
      selectDriver(next.id)
      if (username && !isFile.value) model.user = username
    }
    Object.assign(model, fields)
    addressDraft.value = input
  } catch (e) {
    invalidAddress.value = errorText(e)
  }
}
function addOption(input: string) {
  try {
    const key = jdbcOptionName(input, optionNames.value)
    if (selectedKeys.value.has(key.toLowerCase())) throw new Error('请移除重复的 JDBC 参数 ' + key)
    if (selectedKeys.value.size >= 128) throw new Error('JDBC 参数不能超过 128 个')
    changeOption(key, '')
  } catch (e) { problem.value = errorText(e) }
}
function changeOption(key: string, value?: string) {
  const options = { ...model.options }
  if (value === undefined) delete options[key]
  else options[key] = value
  model.options = Object.keys(options).length ? options : undefined
}
function optionHint(name: string) {
  if (name === 'allowPublicKeyRetrieval' || /^(use|send|tcp|tiny|rewrite|compress|foreign_keys)/i.test(name)) return 'true 或 false'
  if (/timeout/i.test(name)) return '非负整数，单位由驱动决定'
  if (/timezone/i.test(name)) return '例如 Asia/Shanghai'
  if (name === 'characterEncoding') return '例如 UTF-8'
  if (name.endsWith('_LOCALE')) return '例如 zh_cn.utf8'
  if (name === 'threadPoolSize') return '1 至 16'
  if (name === 'fetchSize' || name === 'defaultRowPrefetch') return '1 至 1000'
  if (name === 'currentSchema') return '例如 public'
  if (name === 'stringtype') return 'varchar 或 unspecified'
  if (name === 'selectMethod') return 'direct 或 cursor'
  if (name === 'MODE') return '例如 MySQL 或 PostgreSQL'
  return '填写参数值'
}
let revision = 0
async function refresh() {
  const rev = ++revision
  loading.value = true
  inventory.value = undefined
  catalogWarning.value = ''
  try {
    const items = local.value ? [] : (await api.Agents()) ?? []
    if (rev !== revision) return
    agents.value = items
    if (!model.agentId) model.agentId = (items.find(a => a.connection === 'ONLINE' && a.capabilities.database?.enabled) ?? items[0])?.id || ''
    const id = model.agentId
    const source = online.value ? id : ''
    let list: Catalog
    try { list = await db.drivers(source) }
    catch (error) {
      if (rev !== revision) return
      if (!source) throw error
      catalogWarning.value = errorText(error)
      list = await db.drivers('')
    }
    if (rev !== revision || id !== model.agentId) return
    inventory.value = list
    if (!model.driverId && driver.value) {
      model.driverId = driver.value.id
      if (generic.value) Object.assign(model, connectionDefaults(driver.value.engine, driver.value.port))
      else if (!model.port) model.port = driver.value.port
    }
  } catch (e) { if (rev === revision) catalogWarning.value = errorText(e) }
  finally { if (rev === revision) loading.value = false }
}
let abort: (() => void) | undefined
let off: (() => void) | undefined
onMounted(() => {
  off = db.onProgress(p => {
    if (p.agentId === model.agentId && p.driverId === model.driverId) progress.value = p
  })
  void refresh()
})
onBeforeUnmount(() => {
  revision++
  off?.()
  abort?.()
  password.value = ''
})
watch([model, pool, password, sentinelPassword, clearPassword, jdkVersion], () => { problem.value = ''; success.value = '' }, { deep: true })
watch(sentinelAuth, enabled => { if (!enabled) sentinelPassword.value = '' })
watch([() => model.agentId, () => model.host, () => model.port, redisMode, () => model.options?.redisNodes,
  () => model.options?.redisMaster], () => { password.value = ''; sentinelPassword.value = '' })
watch(() => model.ssl, enabled => {
  if (!enabled) { model.trustedCertificate = ''; certificateName.value = '' }
})
async function certificate(event: Event) {
  const el = event.target as HTMLInputElement
  const file = el.files?.[0]
  if (!file) return
  el.value = ''
  try {
    if (file.size > 65536) throw new Error('证书不能超过 64 KiB')
    model.trustedCertificate = certificatePem(await file.text())
    certificateName.value = file.name
  } catch (e) { problem.value = errorText(e) }
}
async function install() {
  if (!driver.value || busy.value) return
  busy.value = 'install'
  progress.value = undefined
  problem.value = success.value = ''
  try {
    const operation = db.install(model.agentId, model.driverId)
    abort = () => operation.cancel()
    await operation
    await refresh()
    if (driver.value?.installed) success.value = '驱动已下载到' + location.value + '并通过校验'
  } catch (e) { if (!(e instanceof Error && e.name === 'CancelError')) problem.value = errorText(e) }
  finally { busy.value = ''; abort = undefined }
}
async function irisTerms() {
  try { await Browser.OpenURL('https://www.intersystems.com/IERTU/') }
  catch (error) { problem.value = errorText(error) }
}
async function act(action: 'save' | 'test' | 'connect') {
  if (busy.value || loading.value || (action !== 'save' && !isReady.value)) return
  problem.value = success.value = ''
  if (invalidAddress.value || optionIssue.value) { problem.value = invalidAddress.value || optionIssue.value; return }
  if ((!local.value && !selected.value) || !driver.value) { problem.value = local.value ? '请选择驱动版本' : '请选择 Agent 和驱动版本'; return }
  if (changed.value && !password.value && !sentinelPassword.value && !clearPassword.value) { problem.value = '连接目标发生变化，请重新输入密码或选择清除原密码'; return }
  const settings: Settings = { profile: { ...model, readOnly: modelClient.value || model.readOnly,
    pool: optionsPool.value, name: model.name.trim() || fallbackName.value },
    password: password.value, sentinelPassword: sentinelAuth.value ? sentinelPassword.value : undefined, clearPassword: clearPassword.value }
  if (!local.value && !native.value && jdkVersion.value) settings.profile.jdkVersion = jdkVersion.value
  else delete settings.profile.jdkVersion
  busy.value = action
  try {
    if (action === 'test') {
      const op = db.test(settings)
      abort = () => op.cancel()
      const value = await op
      success.value = ['连接成功', value.product, value.version, value.readOnly ? '只读' : ''].filter(Boolean).join(' · ')
    } else {
      const profile = await db.save(settings)
      const { agentId, jdkVersion: version } = settings.profile
      if (!local.value && !native.value && (!props.profile || jdkChoices.has(agentId)) && (!version || jdk.value))
        rememberAgentJdk(agentId, version || '')
      emit('saved', profile, action === 'connect')
    }
  } catch (e) { if (!(e instanceof Error && e.name === 'CancelError')) problem.value = errorText(e) }
  finally { busy.value = ''; abort = undefined }
}
async function pickFile() {
  try {
    const path = await api.DatabasePickFile()
    if (path) model.database = path
  } catch (error) { problem.value = errorText(error) }
}
</script>
<template>
  <Modal :title="(profile ? '编辑' : '新建') + (local ? '本地直连' : ' Agent 数据库连接')" width="min(850px, calc(100vw - 42px))" :busy="!!busy" @close="emit('close')">
    <div class="connection-body">
      <aside>
        <el-input v-model="search" placeholder="搜索数据库" :prefix-icon="Search" clearable aria-label="搜索数据库" />
        <div class="engines" aria-label="数据库类型">
          <button v-for="id in products" :key="id" :disabled="!!busy" :aria-pressed="id === model.engine" @click="selectProduct(id)">
            <DbEngineIcon :engine="id" /><span>{{ title(id) }}</span><Check v-if="id === model.engine" :size="14" />
          </button>
          <p v-if="!products.length">未找到对应数据库</p>
        </div>
      </aside>
      <el-form label-position="top" :disabled="!!busy" @submit.prevent>
        <div class="pair">
          <el-form-item label="连接名称">
            <el-input v-model="model.name" :placeholder="fallbackName" maxlength="64" />
          </el-form-item>
          <el-form-item label="分组">
            <el-input v-model="model.group" placeholder="例如 测试环境" maxlength="64" clearable />
          </el-form-item>
        </div>
        <div v-if="local" class="agent-line">
          <p class="plain"><Server :size="14" />本机直连 · 无需 Agent <template v-if="!native && !loading && versions.java"> · JDK {{ versions.java }}</template> · 会话空闲 30 分钟断开</p>
          <el-button :loading="loading && !busy" aria-label="刷新本机驱动" title="刷新本机驱动" @click="refresh"><RefreshCw :size="15" /></el-button>
        </div>
        <el-form-item v-else label="中转 Agent">
          <div class="agent-line">
            <el-select v-model="model.agentId" filterable placeholder="选择节点" :prefix-icon="Server" @change="refresh">
              <el-option v-for="a in agents" :key="a.id" :value="a.id"
                :label="a.name + ' · ' + (a.connection !== 'ONLINE' ? '离线' : a.capabilities.database?.enabled ? '在线' : '中转未启用')" />
            </el-select>
            <el-button :loading="loading && !busy" aria-label="刷新节点和驱动" title="刷新节点和驱动" @click="refresh"><RefreshCw :size="15" /></el-button>
          </div>
        </el-form-item>
        <p v-if="warning" class="warning"><CircleAlert :size="14" />{{ warning }}</p>
        <p v-else-if="online && !local" class="plain"><ShieldCheck :size="14" />通过加密连接访问 Agent · 最多 {{ policy?.maxSessions }} 个物理连接 · 会话空闲 {{ policy?.idleMinutes }} 分钟断开</p>
        <section v-if="native" class="driver">
          <strong class="installed"><CircleCheck :size="14" />{{ template.name }} · 内置客户端</strong>
          <p v-if="!driver && !loading && !warning && !local" class="warning">当前 Agent 尚不支持此数据库，请升级 Agent。</p>
          <p v-else-if="missingClient" class="warning">此 Agent 尚未声明支持该内置客户端，请同步升级。</p>
          <p v-else-if="modelClient">{{ driver?.detail }}。连接后打开专用只读工作区。</p>
          <p v-else-if="template.id === 'influxdb'">1.x 使用数据库名、用户名和密码。2.x 使用 Bucket、组织和 Token。</p>
          <p v-else-if="template.id === 'mongodb'">使用 MongoDB JSON 命令。默认通过 admin 认证，数据库名指定查询范围。</p>
          <p v-else-if="redisMode">{{ redisMode === 'cluster' ? 'Cluster 仅使用数据库 0。所有主节点公布的地址都应可达。' :
            redisMode === 'sentinel' ? '填写 Sentinel 地址及其监控的主节点名称。数据节点使用下方数据库账号。' :
            '数据库编号默认 0。支持带引号的命令和 JSON 字符串数组。' }}</p>
          <p v-else>使用 Elasticsearch REST API，在编辑器输入请求方法、路径和 JSON。</p>
        </section>
        <section v-else class="driver">
          <div v-if="generic" class="generic-info">
            <strong>标准通用 JDBC</strong>
            <span>SQL 方言 · {{ template.id === 'generic' ? '标准 SQL' : template.name }}</span>
          </div>
          <div class="agent-line">
            <el-select :model-value="model.driverId" :loading="loading" :filterable="generic" aria-label="JDBC 驱动版本" placeholder="请选择驱动" @change="selectDriver">
              <template #prefix><DbEngineIcon :engine="template.id" /></template>
              <el-option v-for="d in versions.drivers" :key="d.id" :label="label(d)" :value="d.id">
                <DbEngineIcon v-if="generic" :engine="d.engine" class="driver-icon" />
                {{ label(d) }} <span v-if="d.installed" class="installed">已安装</span>
              </el-option>
            </el-select>
            <div v-if="driver?.installed" class="installed"><CircleCheck :size="14" />已安装</div>
            <el-button v-else type="primary" plain :disabled="!driver || loading || !online" :loading="busy === 'install'" @click="install">
              <Download v-if="busy !== 'install'" :size="14" />{{ busy === 'install' ? '下载中' : '下载到' + location }}
            </el-button>
          </div>
          <div v-if="!local" class="jdk-line">
            <span><Coffee :size="14" />运行 JDK</span>
            <el-select v-model="jdkVersion" aria-label="Agent 运行 JDK" :loading="loading"
              :disabled="loading || (!jdks.length && !jdkVersion)" :filterable="jdks.length > 6">
              <el-option value="" :label="automaticJava ? '自动 · JDK ' + automaticJava : '自动 · 跟随 Agent'" />
              <el-option v-if="jdkVersion && !jdk" :value="jdkVersion" :label="jdkVersion + (online ? ' · 不可用' : ' · 待确认')" disabled />
              <el-option v-for="item in jdks" :key="item.version" :value="item.version"
                :label="item.version + (item.major ? ' · JDK ' + item.major : ' · 主版本未知')" />
            </el-select>
            <span v-if="loading">正在刷新</span>
            <span v-else-if="!online">上线后确认</span>
            <span v-else-if="!policy?.managedJdk">升级 Agent 后可指定版本</span>
            <span v-else-if="!jdks.length">未安装托管 JDK 17+</span>
            <span v-else-if="jdk && !jdk.major">连接时验证兼容性</span>
            <span v-else>按节点记忆选择</span>
          </div>
          <div v-if="jdkIssue" class="java-mismatch" role="alert">
            <CircleAlert :size="14" />
            <div>{{ jdkIssue }} <el-button type="primary" link :disabled="!!busy" @click="jdkVersion = ''">改用自动</el-button></div>
          </div>
          <template v-if="driver">
            <div v-if="!loading && versions.incompatible" class="java-mismatch" role="status">
              <CircleAlert :size="14" />
              <div>{{ location }}使用 JDK {{ versions.java }}，当前驱动需要 JDK {{ requiredJava(driver) }} 或更高版本。可先下载驱动并保存配置。
                <el-button v-if="versions.alternative" type="primary" link class="terms" :disabled="!!busy"
                  @click="selectDriver(versions.alternative.id)">改用 {{ versions.alternative.name }} {{ versions.alternative.version }}（JDK {{ requiredJava(versions.alternative) }}+）</el-button>
                <template v-else-if="!local && jdks.length">请选择更高版本的 JDK。</template>
                <template v-else>请升级{{ location }}使用的 JDK。</template>
              </div>
            </div>
            <p>{{ driver.detail }} · {{ formatBytes(driver.size) }}</p>
            <p v-if="template.id === 'iris'">下载或使用驱动即表示接受
              <el-button type="primary" link class="terms" @click="irisTerms">InterSystems 使用条款</el-button>。
            </p>
            <p v-if="template.id === 'hive'">通过 HiveServer2 二进制协议连接。暂不支持 HTTP、ZooKeeper 和 Kerberos。</p>
            <code :title="driver.class">{{ driver.class }}</code>
          </template>
          <p v-else-if="!loading">当前环境未提供该版本，请改选可用驱动。</p>
          <details v-if="generic" class="generic-help">
            <summary>如何接入其他 JDBC 驱动？</summary>
            <p>在{{ location }}数据目录的 <code>database/drivers</code> 放入驱动 JAR，在 <code>local.json</code> 配置驱动类、版本、端口、协议前缀和 JAR 校验值，重启{{ local ? '程序' : ' Agent' }}后选择该驱动。</p>
            <p>兼容已有数据库时可继承对应模板。其他网络驱动用 <code>extends: "generic"</code>，支持 <code>jdbc:协议://主机:端口/数据库</code> 和标准 SQL。</p>
          </details>
          <el-progress v-if="busy === 'install'" :percentage="progress?.total ? Math.min(100, Math.floor(progress.done * 100 / progress.total)) : 0" :stroke-width="5" />
        </section>
        <div v-if="!native" class="jdbc-field">
          <el-form-item label="JDBC 地址">
            <el-input :model-value="addressDraft ?? address" aria-label="JDBC 地址" class="jdbc-input"
              autocomplete="off" :spellcheck="false" :disabled="loading" maxlength="8192"
              placeholder="粘贴 JDBC 地址，自动识别驱动和连接信息" @update:model-value="typeAddress"
              @blur="!invalidAddress && resetAddress()" />
          </el-form-item>
          <p v-if="invalidAddress" class="jdbc-error" role="alert">{{ invalidAddress }}
            <el-button type="primary" link class="terms" :disabled="!!busy" @click="resetAddress">恢复表单地址</el-button>
          </p>
          <p v-else>粘贴地址可自动填写下方连接信息。账号和密码请单独填写。</p>
        </div>
        <el-form-item v-if="redisMode" label="连接模式">
          <el-radio-group :model-value="redisMode" @change="value => setRedisMode(String(value))">
            <el-radio value="standalone">单机</el-radio>
            <el-radio value="sentinel">Sentinel 哨兵</el-radio>
            <el-radio value="cluster">Cluster 集群</el-radio>
          </el-radio-group>
        </el-form-item>
        <div v-if="!isFile" class="pair port">
          <el-form-item :label="redisMode === 'sentinel' ? 'Sentinel 主机' : redisMode === 'cluster' ? '种子节点主机' : '数据库主机'">
            <el-input v-model="model.host" :placeholder="'从' + location + '访问的 IP 或域名'" autocomplete="off" />
          </el-form-item>
          <el-form-item label="端口">
            <el-input-number v-model="model.port" :min="1" :max="65535" :precision="0" :controls="false" />
          </el-form-item>
        </div>
        <template v-if="redisMode === 'sentinel' || redisMode === 'cluster'">
          <el-form-item :label="redisMode === 'sentinel' ? '其他 Sentinel 地址（可选）' : '其他种子节点（可选）'">
            <el-input :model-value="model.options?.redisNodes" :placeholder="redisMode === 'sentinel' ? 'host2:26379, host3:26379' : 'host2:6379, host3:6379'"
              @update:model-value="value => changeOption('redisNodes', value || undefined)" />
          </el-form-item>
          <p v-if="!local" class="plain">Agent 地址白名单需包含所有种子、哨兵和自动发现的数据节点。</p>
        </template>
        <template v-if="redisMode === 'sentinel'">
          <el-form-item label="主节点名称（Master Name）" required>
            <el-input :model-value="model.options?.redisMaster" placeholder="mymaster" @update:model-value="value => changeOption('redisMaster', value)" />
          </el-form-item>
          <el-checkbox :model-value="sentinelAuth" @change="value => setSentinelAuth(!!value)">Sentinel 需要认证</el-checkbox>
          <div v-if="sentinelAuth" class="pair">
            <el-form-item label="Sentinel 用户名">
              <el-input :model-value="model.options?.sentinelUser" placeholder="可选" @update:model-value="value => changeOption('sentinelUser', value || undefined)" />
            </el-form-item>
            <el-form-item label="Sentinel 密码">
              <el-input v-model="sentinelPassword" type="password" autocomplete="new-password" show-password :disabled="clearPassword"
                :placeholder="model.hasPassword && !changed ? '两处均留空保留原密码' : '哨兵认证密码'" />
            </el-form-item>
          </div>
          <p v-if="sentinelAuth && model.hasPassword" class="plain">两处密码一起保存。修改时请重新填写所需的两处密码。</p>
        </template>
        <el-form-item v-if="client !== 'elasticsearch' && client !== 'qdrant'" :label="isFile ? (local ? '本机数据库文件' : 'Agent 文件名') : client === 'influxdb' ? '数据库 / Bucket' : client === 'redis' ? '数据库编号' : template.label || '数据库'">
          <el-input v-model="model.database" :disabled="redisMode === 'cluster'" :placeholder="databasePlaceholder" clearable>
            <template v-if="local && isFile" #append><el-button @click="pickFile">选择文件</el-button></template>
          </el-input>
        </el-form-item>
        <p v-if="isFile && !local && !policy?.fileAccess" class="warning">需在 Agent 配置中开启 database.fileAccess，仅限可信环境。</p>
        <p v-else-if="isFile && model.database.trim() === ':memory:'" class="plain">每次连接使用独立的内存库，断开后自动清空。</p>
        <p v-else-if="isFile" class="plain">{{ local ? '只填文件名时，使用本机应用数据目录下的 database/files/local。' : '文件位于 Agent 的专属目录。' }}{{ model.readOnly || policy?.readOnly ? '只读模式仅能打开已有文件。' : '测试连接或打开连接时会自动创建缺失的文件。' }}</p>
        <div v-if="template.protocol !== 'sqlite' && template.protocol !== 'duckdb'" class="pair">
          <el-form-item v-if="client !== 'qdrant'" :label="template.id === 'influxdb' ? '用户名 / 组织' : '用户名'">
            <el-input v-model="model.user" autocomplete="off" placeholder="数据库账号" />
          </el-form-item>
          <el-form-item :label="client === 'qdrant' ? 'API Key' : template.id === 'influxdb' ? '密码 / Token' : '密码'">
            <el-input v-model="password" :disabled="clearPassword" :placeholder="model.hasPassword && !changed ? '已加密保存，留空保留' : '数据库密码'" type="password" autocomplete="new-password" show-password />
          </el-form-item>
        </div>
        <div class="options">
          <el-checkbox :disabled="modelClient || policy?.readOnly" :model-value="modelClient || model.readOnly || !!policy?.readOnly" @update:model-value="value => model.readOnly = !!value">{{ modelClient ? '专用只读模式' : policy?.readOnly ? 'Agent 强制只读' : '只读模式' }}</el-checkbox>
          <el-checkbox v-if="!isFile" v-model="model.ssl" :disabled="!canUseTLS">数据库 TLS</el-checkbox>
          <el-checkbox v-model="model.production" title="标记生产环境。执行写入前需要再次核对操作目标。">生产环境保护</el-checkbox>
          <el-checkbox v-if="model.hasPassword" v-model="clearPassword" @change="password = ''; sentinelPassword = ''">清除原密码</el-checkbox>
        </div>
        <p v-if="changed && !clearPassword && !password && !sentinelPassword" class="warning"><LockKeyhole :size="13" />目标已变更，请重新输入密码或清除原密码。</p>
        <p v-if="modelClient && !model.ssl && (password || model.hasPassword && !clearPassword)" class="warning">目标服务未启用 TLS，凭据会在数据库网络上传输。请只在可信网络内使用。</p>
        <p v-if="!isFile && !canUseTLS" class="plain">该驱动尚未配置可验证的数据库 TLS。<template v-if="!local">桌面与 Agent 始终使用 HTTPS。</template></p>
        <div v-if="model.ssl" class="cert-line">
          <input ref="certPicker" type="file" hidden accept=".pem,.cer,.crt" @change="certificate">
          <el-button @click="certPicker?.click()"><FileKey2 :size="14" />信任证书</el-button>
          <span>{{ certificateName || '默认使用' + location + (native ? '系统信任库' : ' JDK 信任库') + '，可选择一张 PEM 证书' }}</span>
          <el-button v-if="model.trustedCertificate" text type="danger" :disabled="!!busy"
            aria-label="移除证书" @click="model.trustedCertificate = ''; certificateName = ''"><X :size="14" /></el-button>
        </div>
        <section v-if="!native && (!legacyOptions || selectedOptions.length)" class="jdbc-options" aria-label="额外参数">
          <div class="jdbc-option-head">
            <strong>额外参数</strong>
            <el-select v-if="!legacyOptions" :model-value="''" filterable allow-create default-first-option
              :disabled="!!busy || !driver || loading" aria-label="添加 JDBC 参数"
              placeholder="选择或输入参数名，回车添加" @change="addOption">
              <el-option v-for="name in unusedOptions" :key="name" :value="name" :label="name" />
            </el-select>
          </div>
          <div v-for="key in selectedOptions" :key="key" class="jdbc-option">
            <code :title="key">{{ key }}</code>
            <el-input :model-value="model.options?.[key]" :aria-label="key" :placeholder="optionHint(key)"
              autocomplete="off" maxlength="512" @update:model-value="value => changeOption(key, value)" />
            <el-button text type="danger" :aria-label="'移除参数 ' + key" :disabled="!!busy" @click="changeOption(key)"><X :size="13" /></el-button>
          </div>
          <p v-if="optionIssue" class="jdbc-error">{{ optionIssue }}</p>
        </section>
        <p v-else-if="!native && legacyOptions" class="plain">使用额外 JDBC 参数需要升级 Agent。</p>
        <details class="pool-settings">
          <summary>
            连接池与恢复
            <span v-if="legacyAgent">升级 Agent 后生效</span>
            <span v-else>{{ native ? '单连接' : isFile ? '文件库单连接' : '最多 ' + connectionLimit + ' 个连接' }} · {{ pool.disableReconnect ? '手动重连' : '自动重连' }}</span>
          </summary>
          <p v-if="legacyAgent">当前 Agent 仅支持单连接，设置保存在本机，升级 Agent 后生效。</p>
          <p v-else-if="native">命令按顺序执行，按需获取对象和结果。</p>
          <p v-else-if="isFile">文件库仅使用一个连接。内存库断开后无法恢复原数据。</p>
          <p v-else>并行查询时按需增加连接。回收空闲连接时保留事务、独立连接和未读完的分页结果。</p>
          <p v-if="!legacyAgent && sharedLimit">{{ location }}所有工作区共用 {{ sharedLimit }} 个物理连接名额。<template v-if="!isFile && !pool.disableReconnect">名额不足时可释放无会话状态的空闲连接，下次使用时重新连接。</template></p>
          <div class="pool-grid">
            <template v-for="field in poolFields" :key="field.key">
              <label v-if="!(isFile || native) || (field.key !== 'maxConnections' && field.key !== 'idleMinutes')">
                {{ field.label }}
                <el-input-number v-model="pool[field.key]" :min="1" :max="field.max" :precision="0"
                  :value-on-clear="field.initial" :aria-label="field.label + '（' + field.unit + '）'" controls-position="right" />
                <span>{{ field.unit }}</span>
              </label>
            </template>
            <el-checkbox :model-value="!pool.disableReconnect" @update:model-value="value => pool.disableReconnect = !value">自动重连</el-checkbox>
          </div>
          <p>取消超时后会强制断开对应连接。重连不会重放 SQL，也无法恢复原事务或游标。</p>
          <el-button v-if="optionsPool" type="primary" link class="terms" :disabled="!!busy" @click="Object.assign(pool, poolValues())">恢复连接池默认值</el-button>
        </details>
        <div class="colors" aria-label="连接标记颜色">
          连接标记
          <button v-for="c in colors" :key="c" type="button" :style="{ background: c }" :disabled="!!busy" :aria-label="'标记为 ' + c"
            :aria-pressed="c === model.color" @click="model.color = c"><Check v-if="model.color === c" :size="13" /></button>
        </div>
      </el-form>
    </div>
    <template #footer>
      <p v-if="problem" class="inline-error feedback" role="alert">{{ problem }}</p>
      <p v-else-if="success" class="installed feedback" role="status"><CircleCheck :size="15" />{{ success }}</p>
      <div class="actions">
        <el-button :disabled="!isReady || loading || !!busy" :loading="busy === 'test'" @click="act('test')">测试连接</el-button>
        <span />
        <el-button v-if="busy === 'install' || busy === 'test'" @click="abort?.()">停止</el-button>
        <el-button v-else :disabled="!!busy" @click="emit('close')">取消</el-button>
        <el-button :disabled="!!busy || !driver || (!local && !selected) || loading" :loading="busy === 'save'" @click="act('save')">保存</el-button>
        <el-button type="primary" :disabled="!isReady || loading || !!busy" :loading="busy === 'connect'" @click="act('connect')">保存并连接</el-button>
      </div>
    </template>
  </Modal>
</template>
<style scoped>
.connection-body { height: min(570px, calc(100dvh - 224px)); display: grid; grid-template-columns: 190px minmax(0, 1fr); gap: 20px; }
aside { min-height: 0; display: flex; flex-direction: column; gap: 10px; border-right: 1px solid var(--line); padding-right: 10px; }
.engines, .ep-form { overflow: auto; scrollbar-width: thin; min-width: 0; }
.engines { display: flex; flex-direction: column; gap: 2px; padding-right: 5px; }
.engines button, .colors button { border: 0; display: flex; align-items: center; background: transparent; }
.engines button { color: #465069; gap: 8px; font-size: 13px; padding: 9px; border-radius: 6px; text-align: left; }
.engines button:hover { background: #f5f6fa; }
.engines button[aria-pressed=true] { background: #eeebff; color: var(--accent-dark); font-weight: 650; }
.engines span, .actions span { flex: 1; }
.ep-form { display: flex; flex-direction: column; padding: 0 8px 4px 1px; gap: 11px; }
.ep-form > * { flex: none; }
.ep-form :deep(.ep-form-item) { margin: 0; min-width: 0; }
.ep-form :deep(.ep-form-item__label) { margin-bottom: 6px; font-size: 12px; }
.pair, .agent-line { display: grid; min-width: 0; grid-template-columns: repeat(2,minmax(0,1fr)); gap: 12px; }
.port { grid-template-columns: minmax(0,1fr) 116px; }
.port .ep-input-number, .agent-line { width: 100%; }
.agent-line { grid-template-columns: minmax(0,1fr) auto; gap: 8px; align-items: center; }
.driver { display: grid; min-width: 0; background: #f7f8fc; border: 1px solid var(--line); border-radius: 8px; padding: 10px; gap: 6px; }
.jdk-line { display: grid; grid-template-columns: auto minmax(0,1fr) auto; align-items: center; gap: 10px; font-size: 12px; color: var(--muted); }
.jdk-line span:first-child { display: flex; align-items: center; gap: 5px; color: var(--text); }
.jdk-line .ep-select { min-width: 0; }
.driver-icon { margin-right: 6px; }
.generic-info { display: flex; align-items: center; justify-content: space-between; font-size: 12px; color: #49526b; }
.generic-info span { color: var(--accent-dark); }
.generic-help summary { color: var(--accent-dark); cursor: pointer; font-size: 12px; }
.generic-help p { margin-top: 5px; }
.driver code { font-size: 11px; color: #747b93; overflow-wrap: anywhere; }
.jdbc-field, .jdbc-options { display: grid; gap: 5px; min-width: 0; }
.jdbc-input :deep(input) { font: 12px/1.45 Consolas, monospace; }
.jdbc-error { color: #a53a46; overflow-wrap: anywhere; }
.jdbc-options { padding: 9px 0; border-block: 1px solid var(--line); gap: 8px; }
.jdbc-option-head { display: flex; justify-content: space-between; align-items: center; }
.jdbc-option-head strong { font-size: 12px; color: #465069; }
.jdbc-option-head .ep-select { width: min(260px, 75%); }
.jdbc-option { display: grid; align-items: center; gap: 8px; grid-template-columns: minmax(0, 2fr) minmax(0, 3fr) var(--ep-component-size); }
.jdbc-option code { font-size: 12px; overflow-wrap: anywhere; color: #54607d; }
.jdbc-option button { width: var(--ep-component-size); padding-inline: 0; color: var(--muted); }
.jdbc-option button:hover { color: #a53a46; background: #fff0f3; }
.pool-settings { font-size: 12px; color: var(--text); }
.pool-settings summary { padding: 8px 10px; background: var(--canvas); border-radius: 6px; cursor: pointer; font-weight: 600; }
.pool-settings summary span { margin-left: 10px; color: var(--muted); font-weight: 400; }
.pool-settings p, .pool-settings button { margin-top: 7px; }
.pool-grid { display: grid; grid-template-columns: repeat(auto-fit,minmax(210px,1fr)); margin-top: 8px; gap: 6px 18px; }
.pool-grid label:not(.ep-checkbox) { display: grid; align-items: center; grid-template-columns: 1fr 76px 26px; gap: 6px; color: var(--muted); }
.pool-grid .ep-input-number { width: 100%; }
.terms { white-space: normal; text-align: left; text-decoration: underline; font: inherit; }
p, .cert-line, .colors { font-size: 12px; line-height: 1.5; color: var(--muted); }
.installed, .warning, .plain, .cert-line, .options, .actions, .colors { display: flex; gap: 7px; align-items: center; }
svg { flex-shrink: 0; }
.warning, .plain { margin-top: -5px; }
.warning { color: #94630e; }
.java-mismatch { display: flex; gap: 6px; padding: 6px 8px; background: #fff6df; color: #805013; font-size: 12px; line-height: 1.6; border-radius: 5px; }
.java-mismatch svg { margin-top: 2px; }
.installed { font-size: 12px; color: #128263; white-space: nowrap; }
span.installed { display: inline-flex; margin-left: 12px; }
.cert-line span { overflow-wrap: anywhere; }
.options { flex-wrap: wrap; }
.actions { gap: 10px; }
.actions .ep-button { margin: 0; }
.feedback { margin-bottom: 9px; text-align: left; white-space: pre-wrap; overflow-wrap: anywhere; max-height: 64px; overflow: auto; }
.colors button { width: 19px; height: 19px; border-radius: 50%; color: white; padding: 3px; }
</style>
