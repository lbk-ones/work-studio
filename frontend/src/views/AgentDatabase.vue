<script setup lang="ts">
import { computed, defineAsyncComponent, markRaw, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, shallowReactive, shallowRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import {
  ArrowRight, Cable, ChevronRight, CircleAlert, Database, FileCode2, FolderOpen, Laptop, LoaderCircle,
  LockKeyhole, Pencil, Plus, PlugZap, RefreshCw, Search, Server, ShieldCheck, Trash2, Wrench, X,
} from 'lucide-vue-next'
import { api, errorText, useStudio, type AgentNode } from '../studio'
import { titleDoubleClick, workspaceExpanded } from '../windowControls'
import WindowControls from '../components/WindowControls.vue'
import { db, localDatabaseID, type Profile } from '../database/api'
import { connectionMatches, connectionEngineName } from '../database/connection'
import DbEngineIcon from '../database/DbEngineIcon.vue'
import { middlewareEngine, modelWorkspace, profileEngine } from '../database/engineTemplate'
import { clearScopeSelection } from '../database/scopeSelection'
import { canAutoReconnect, type Session } from '../database/workspace'
import Modal from '../components/Modal.vue'
import ClientSignature from '../components/ClientSignature.vue'
import SessionTabs from '../database/SessionTabs.vue'
import RefreshTasks from '../database/RefreshTasks.vue'
import DatabaseFontSettings from '../database/DatabaseFontSettings.vue'
import { browserFontSize } from '../database/sqlFont'
import '../database/workbench.css'

const ScriptLibrary = defineAsyncComponent(() => import('../database/ScriptLibrary.vue'))
const ConnectionDialog = defineAsyncComponent(() => import('../database/ConnectionDialog.vue'))
const SessionPanel = defineAsyncComponent(() => import('../database/SessionPanel.vue'))
const ModelWorkspace = defineAsyncComponent(() => import('../database/ModelWorkspace.vue'))
const DatabaseTools = defineAsyncComponent(() => import('../database/DatabaseTools.vue'))
const showTools = ref(false)
const props = defineProps<{ local?: boolean }>()
const library = shallowRef<Profile>()
const store = useStudio()
const route = useRoute()
const active = ref(true)
const expanded = computed(() => active.value && workspaceExpanded.value)
const profiles = shallowRef<Profile[]>([])
const agents = shallowRef<AgentNode[]>([])
const sessions = ref<Session[]>([])
const current = ref('')
// Expiry notifications can arrive before the open reply or while local
// drafts load. Keep each attempt independent, including parallel opens.
type Opening = { id?: string, expired: Set<string> }
const opening = shallowReactive(new Map<string, Opening>())
const error = ref('')
const search = ref('')
const selectedAgent = ref('')
const editing = shallowRef<Profile>()
const dialog = ref(false)
const loading = ref(false)
const removing = ref(false)
const confirm = shallowRef<{ profile: Profile, session?: Session, saveFailed?: boolean }>()
const getSession = (profile: Profile) => sessions.value.find(s => s.profile.id === profile.id)
const agentName = (id: string) => id === localDatabaseID ? '本机直连' : agents.value.find(node => node.id === id)?.name || id
const requested = computed(() => !props.local && route.path === '/agent-database' && typeof route.query.agentId === 'string' && route.query.agentId !== localDatabaseID ? route.query.agentId : '')
const groups = computed(() => {
  const values = new Map<string, Profile[]>()
  const needle = search.value.toLowerCase().trim()
  for (const item of profiles.value) {
    if (selectedAgent.value && item.agentId !== selectedAgent.value) continue
    if (needle && !connectionMatches(item, needle) && ![item.name, item.database, item.user, item.group, item.host, item.agentId, agentName(item.agentId)]
      .some(value => value?.toLowerCase().includes(needle))) continue
    const name = item.group || '未分组'
    if (!values.has(name)) values.set(name, [])
    values.get(name)!.push(item)
  }
  return [...values.entries()].sort(([a], [b]) => a.localeCompare(b, 'zh-CN'))
})
let serial = 0
let disposed = false
let unsubscribe: (() => void) | undefined

async function refresh() {
  const token = ++serial
  loading.value = true
  try {
    const [items, nodes] = await Promise.all([db.profiles(), props.local ? null : api.Agents().catch(() => null)])
    if (token !== serial) return
    profiles.value = items.filter(item => (item.agentId === localDatabaseID) === !!props.local && !middlewareEngine(profileEngine(item)))
    if (nodes) agents.value = nodes
  } catch (reason) { if (token === serial) error.value = errorText(reason) }
  finally { if (token === serial) loading.value = false }
}
function edit(profile?: Profile) {
  if (profile && (getSession(profile) || opening.has(profile.id))) return
  editing.value = profile
  dialog.value = true
}
function renamed(profile: Profile) {
  const session = getSession(profile)
  if (session) Object.assign(session.profile, { name: profile.name, group: profile.group })
  profiles.value = profiles.value.map(item => item.id === profile.id ? profile : item)
  store.tell('连接名称和分组已保存')
  void refresh()
}
async function saved(profile: Profile, connect: boolean) {
  const previous = editing.value
  // A selectable catalog is not part of the driver's namespace shape.
  // In particular clearing the configured database must not reselect it.
  if (previous && (['agentId', 'host', 'port', 'engine', 'driverId', 'database', 'user'] as const).some(key => previous[key] !== profile[key])) {
    clearScopeSelection(previous.id)
  }
  dialog.value = false
  if (selectedAgent.value && profile.agentId !== selectedAgent.value) selectedAgent.value = ''
  search.value = ''
  await refresh()
  if (disposed || !active.value) return
  if (connect) await open(profile)
  else { current.value = ''; store.tell('数据库连接已保存') }
}

async function releaseOpening(attempt: Opening) {
  const id = attempt.id
  attempt.id = ''
  attempt.expired.clear()
  if (!id) return
  try { await db.close(id) }
  catch (reason) { if (!disposed) error.value = errorText(reason) }
}
async function open(profile: Profile, reconnect = false, background = false) {
  if (disposed || opening.has(profile.id)) return
  const existing = getSession(profile)
  if (existing && !reconnect) { current.value = profile.id; return }
  if (existing?.busy || existing?.closing) return
  if (!background) error.value = ''
  if (existing) existing.reconnecting = true
  const attempt: Opening = { expired: new Set() }
  opening.set(profile.id, attempt)
  try {
    const recovery = existing || modelWorkspace(profile) ? undefined : api.DatabaseRecovery(profile.id)
      .then(data => ({ recovery: data })).catch(reason => ({ recoveryError: errorText(reason) }))
    const connection = markRaw(await db.open(profile.id))
    if (!connection.sessionId || attempt.expired.has(connection.sessionId)) throw new Error('连接已断开，请重新连接。')
    attempt.id = connection.sessionId
    attempt.expired.clear()
    if (disposed) return
    if (modelWorkspace(profile) && (!connection.readOnly || connection.inTransaction || connection.lost)) {
      throw new Error('无法确认专用只读会话，请更新客户端与 Agent。')
    }
    const restored = await recovery
    if (disposed || (existing && !sessions.value.includes(existing))) return
    if (!attempt.id) throw new Error('连接已断开，请重新连接。')
    attempt.id = ''
    if (existing) {
      existing.connection = connection
      existing.expired = false
      existing.transaction = connection.inTransaction
      existing.unconfirmed = false
      if (background && current.value === profile.id) store.tell('连接已恢复，已保留编辑内容和缓存结果。旧游标无法继续使用。')
    } else {
      sessions.value.push({ profile, connection, transaction: connection.inTransaction, ...restored,
        busy: '', expired: false, drafts: false, closing: false })
      if (restored && 'recoveryError' in restored) error.value = '读取本地记录失败，原副本已保留 · ' + restored.recoveryError
      else if (restored?.recovery.drafts?.length) store.tell('已恢复上次的查询编辑记录。请核对当前库和模式，未执行任何脚本。')
    }
    if (!reconnect) current.value = profile.id
  } catch (reason) {
    if (!disposed && !background) error.value = profile.name + ' · ' + errorText(reason)
  } finally {
    if (attempt.id) await releaseOpening(attempt)
    attempt.expired.clear()
    if (existing) existing.reconnecting = false
    opening.delete(profile.id)
  }
}
// Recover only the visible workspace. Waiting for an offline Agent does not
// consume a database login attempt. Never resubmit SQL, even on recovery.
watch(() => {
  if (!active.value || !current.value) return
  const session = sessions.value.find(item => item.profile.id === current.value)
  return session && canAutoReconnect(session) ? session : undefined
}, (session, _, cleanup) => {
  if (!session) return
  let attempts = 0, stopped = false
  let timer: ReturnType<typeof setTimeout>
  const retry = async () => {
    if (stopped || disposed || !canAutoReconnect(session)) return
    if (!props.local) {
      const nodes = await api.Agents().catch(() => null)
      if (stopped || disposed || !canAutoReconnect(session)) return
      if (!nodes?.some(node => node.id === session.profile.agentId && node.connection === 'ONLINE')) {
        timer = setTimeout(retry, 5000)
        return
      }
    }
    await open(session.profile, true, true)
    if (stopped || disposed || !canAutoReconnect(session)) return
    if (++attempts < 3) timer = setTimeout(retry, attempts * 3000)
  }
  timer = setTimeout(retry, 1000)
  cleanup(() => { stopped = true; clearTimeout(timer) })
})

function disconnect(session: Session) {
  if (session.busy || session.closing || opening.has(session.profile.id)) return
  if (session.transaction || session.independentTransaction || session.drafts) confirm.value = { session, profile: session.profile }
  else void close(session)
}
async function close(session: Session, discardRecovery = false) {
  if (session.busy || session.closing) return
  session.closing = true
  try {
    if (!discardRecovery) {
      try { await session.saveRecovery?.() }
      catch (reason) {
        // Unmount leaves an in-progress disconnect responsible for cleanup.
        // Only an attached workspace can retry or ask to discard a draft.
        if (!disposed) {
          error.value = '加密保存失败 · ' + errorText(reason)
          confirm.value = { session, profile: session.profile, saveFailed: true }
          return
        }
      }
    }
    if (!session.expired) await db.close(session.connection.sessionId)
    const index = sessions.value.indexOf(session)
    if (index < 0) return
    sessions.value.splice(index, 1)
    if (current.value === session.profile.id) current.value = sessions.value[Math.max(0, index - 1)]?.profile.id || ''
    confirm.value = undefined
  } catch (reason) { confirm.value = undefined; error.value = errorText(reason) }
  finally { session.closing = false }
}
async function remove() {
  const item = confirm.value
  if (!item || removing.value) return
  if (item.session) return close(item.session)
  if (getSession(item.profile)) return
  removing.value = true
  try {
    await db.remove(item.profile.id)
    clearScopeSelection(item.profile.id)
    store.tell('已删除连接')
    await refresh()
  } catch (reason) { error.value = errorText(reason) }
  finally { removing.value = false; confirm.value = undefined }
}
watch(requested, id => {
  if (!id) return
  if (!sessions.value.some(item => item.profile.id === current.value && item.profile.agentId === id)) current.value = ''
  selectedAgent.value = id
  search.value = ''
}, { immediate: true })
onMounted(() => {
  unsubscribe = db.onExpired(id => {
    const item = sessions.value.find(s => s.connection.sessionId === id)
    if (item) item.expired = true
    else for (const attempt of opening.values()) {
      if (attempt.id === undefined) attempt.expired.add(id)
      else if (attempt.id === id) attempt.id = ''
    }
  })
  void refresh()
})
onActivated(() => { if (!active.value) void refresh(); active.value = true })
onDeactivated(() => { active.value = false; confirm.value = undefined; dialog.value = false; showTools.value = false })
onBeforeUnmount(() => {
  disposed = true
  serial++
  unsubscribe?.()
  for (const attempt of opening.values()) void releaseOpening(attempt)
  opening.clear()
  for (const item of sessions.value) {
    if (!item.closing) void item.saveRecovery?.().catch(() => {})
    if (!item.expired && !item.closing) void db.close(item.connection.sessionId).catch(() => {})
  }
})
</script>

<template>
  <div class="database-studio" :class="{ 'database-expanded': expanded }" :style="{ '--db-browser-font-size': browserFontSize + 'px' }">
    <header class="db-header" @dblclick="expanded && store.info?.platform !== 'darwin' && titleDoubleClick($event)">
      <button class="db-home" :class="{ selected: !current }" @click="current = ''" title="连接管理">
        <Database :size="17" />{{ local ? '本地数据库' : 'Agent 数据库' }}<span v-if="sessions.length">{{ sessions.length }}</span>
      </button>
      <SessionTabs v-model="current" :active="active" :sessions="sessions" :agent-name="agentName" @disconnect="disconnect" />
      <DatabaseFontSettings v-if="active" />
      <el-button class="db-btn db-tools-trigger" title="数据库工具" aria-label="数据库工具" @click="showTools = true">
        <Wrench :size="15" /><span>工具</span>
      </el-button>
      <RefreshTasks v-if="active" />
      <el-button type="primary" class="new-profile" @click="edit()"><Plus :size="15" />新建连接</el-button>
      <WindowControls embedded />
    </header>
    <div v-if="error" class="database-error" role="alert">
      <CircleAlert :size="16" /><span>{{ error }}</span><el-button class="db-btn" aria-label="关闭提示" @click="error = ''"><X :size="15" /></el-button>
    </div>
    <section v-show="!current" class="database-home">
      <div class="home-inner">
        <header class="home-title">
          <div><h1>{{ local ? '本地直连' : '数据库连接' }}</h1><p>{{ local ? '从这台电脑直接连接数据库服务器，或打开本机的 SQLite、H2 和 DuckDB 文件。' : '通过 Agent 访问远端数据库，支持同时打开多个独立会话。' }}</p></div>
          <el-button title="刷新连接列表" aria-label="刷新连接列表" :loading="loading" @click="refresh"><RefreshCw v-if="!loading" :size="15" />刷新</el-button>
        </header>

        <div v-if="profiles.length" class="profile-tools">
          <el-input v-model="search" :prefix-icon="Search" clearable aria-label="搜索数据库连接"
            :placeholder="local ? '搜索连接、数据库或主机' : '搜索连接、数据库、主机或 Agent'" />
          <el-select v-if="!local && active && !current" :model-value="selectedAgent || undefined" aria-label="筛选 Agent" filterable clearable placeholder="全部 Agent"
            @update:model-value="value => selectedAgent = value || ''">
            <el-option v-for="agent in agents" :key="agent.id" :label="agent.name || agent.id" :value="agent.id" />
          </el-select>
          <span>共 {{ profiles.length }} 个连接</span>
        </div>
        <template v-if="groups.length">
          <section v-for="[name, list] in groups" :key="name" class="profile-group">
            <h2><FolderOpen :size="15" />{{ name }}<small>{{ list.length }}</small></h2>
            <div class="profile-list">
              <article v-for="item in list" :key="item.id" class="profile" @dblclick="open(item)">
                <span class="profile-mark" :style="{ color: item.color || '#6959d0' }"><DbEngineIcon :engine="profileEngine(item)" :size="22" /></span>
                <button class="profile-name" :title="item.driverId" @click="open(item)">
                  <b class="truncate"><span v-if="item.production" style="color:#ad361e">生产 · </span>{{ item.name }} <LockKeyhole v-if="item.readOnly" :size="12" aria-label="只读" /></b>
                  <small class="truncate">{{ connectionEngineName(item) }} · {{ item.database || item.host || '默认数据库' }}</small>
                </button>
                <div class="profile-agent">
                  <span class="truncate"><Laptop v-if="local" :size="13" /><Server v-else :size="13" />{{ agentName(item.agentId) }}</span>
                  <small class="truncate">{{ item.host ? (item.user ? item.user + '@' : '') + item.host + (item.port ? ':' + item.port : '') : item.user || item.driverId }}</small>
                </div>
                <div class="profile-actions" @dblclick.stop>
                  <el-button v-if="!modelWorkspace(item)" text title="查看和编辑已保存的脚本，无需连接数据库" @click="library = item"><FileCode2 :size="14" />脚本库</el-button>
                  <el-button class="db-btn" :disabled="!!getSession(item) || opening.has(item.id)"
                    :title="getSession(item) ? '断开后可编辑' : '编辑连接'" :aria-label="'编辑 ' + item.name" @click="edit(item)"><Pencil :size="14" /></el-button>
                  <el-button class="db-btn" :disabled="!!getSession(item) || opening.has(item.id)"
                    :title="getSession(item) ? '断开后可删除' : '删除连接'" :aria-label="'删除 ' + item.name" @click="confirm = { profile: item }"><Trash2 :size="14" /></el-button>
                  <el-button class="enter-profile" type="primary" plain :loading="opening.has(item.id)" @click="open(item)">
                    <template v-if="!opening.has(item.id)">
                      <ChevronRight v-if="getSession(item)" :size="14" /><PlugZap v-else :size="14" />
                    </template>
                    {{ opening.has(item.id) ? '连接中' : getSession(item) ? '进入会话' : '连接' }}
                  </el-button>
                </div>
              </article>
            </div>
          </section>
        </template>
        <div v-else-if="loading" class="home-empty"><LoaderCircle class="db-spin" :size="24" />加载连接列表…</div>
        <div v-else-if="profiles.length" class="home-empty">
          <Search :size="24" /><h2>未找到匹配的连接</h2>
          <el-button @click="search = selectedAgent = ''">清除筛选</el-button>
        </div>
        <div v-else class="home-empty new">
          <div class="route-visual" aria-hidden="true">
            <span><Laptop :size="26" /><small>工作台</small></span><ArrowRight :size="17" />
            <template v-if="!local"><span><Server :size="26" /><small>Agent</small></span><ArrowRight :size="17" /></template>
            <span><Database :size="26" /><small>数据库</small></span>
          </div>
          <h2>从第一个数据库连接开始</h2>
          <p>{{ local ? '选择数据库类型，按需安装驱动并测试连接。' : '选定 Agent 和数据库类型，按需安装驱动并测试连接。' }}<br />连接成功后即可浏览对象、编辑命令、查看和导出数据。</p>
          <el-button class="create-first" type="primary" @click="edit()"><Plus :size="16" />新建数据库连接</el-button>
          <RouterLink v-if="!local" class="text-link" to="/agents"><Cable :size="14" />管理 Agent<ChevronRight :size="13" /></RouterLink>
        </div>
        <p class="home-note"><ShieldCheck :size="14" />{{ local ? 'JDBC 驱动需要 JDK 17 或更高版本。内置客户端无需 Java，脚本库离线可用。' : '由 Agent 发起连接。主机地址和文件路径以 Agent 所在环境为准。' }}</p>
      </div>
    </section>
    <component :is="modelWorkspace(item.profile) ? ModelWorkspace : SessionPanel"
      v-for="item in sessions" :key="item.profile.id" v-show="current === item.profile.id"
      :active="active && current === item.profile.id" :agent="agentName(item.profile.agentId)" :session="item"
      @disconnect="disconnect(item)" @reconnect="open(item.profile, true)" @renamed="renamed">
      <template #signature><ClientSignature v-if="expanded && current === item.profile.id" /></template>
    </component>
    <ClientSignature v-if="expanded && !current" class="db-home-signature" />

    <ConnectionDialog v-if="dialog && active" :profile="editing" :agent-id="local ? localDatabaseID : selectedAgent || requested" @close="dialog = false" @saved="saved" />
    <ScriptLibrary v-if="library && active" :profile="library" @close="library = undefined" />
    <DatabaseTools v-if="showTools && active" :initial-profile="current" @close="showTools = false" />
    <Modal v-if="confirm && active" :title="confirm.session ? '断开数据库连接' : '删除数据库连接'" :busy="removing || confirm.session?.closing" @close="confirm = undefined">
      <p class="db-warning" v-if="confirm.session">
        确定断开“{{ confirm.profile.name }}”？
        <template v-if="confirm.session.transaction || confirm.session.independentTransaction">尚未提交的事务可能回滚。</template>
        {{ confirm.session.recoveryStatus?.drafts ? '将加密保存可恢复的查询草稿和已关闭脚本。' : '草稿和已关闭脚本的临时编辑记录将被清除。' }}
        {{ confirm.session.recoveryStatus?.history ? '保留符合设置的加密执行历史。' : '执行历史将被清除。' }}脚本库中保存的内容会保留。
        <strong v-if="confirm.session.recoveryStatus?.warning">{{ confirm.session.recoveryStatus.warning }}</strong>
      </p>
      <p class="db-warning" v-else>确定删除“{{ confirm.profile.name }}”及本地保存的凭据、脚本、SQL 收藏、加密草稿和历史？数据库中的数据不受影响。</p>
      <template #footer>
        <div class="db-warning-actions">
          <el-button :disabled="removing || confirm.session?.closing" @click="confirm = undefined">取消</el-button>
          <el-button v-if="confirm.saveFailed && confirm.session" :disabled="confirm.session.closing" @click="close(confirm.session, true)">放弃本次保存并断开</el-button>
          <el-button type="danger" :loading="removing || confirm.session?.closing" @click="remove">{{ confirm.session ? '断开连接' : '删除连接' }}</el-button>
        </div>
      </template>
    </Modal>
  </div>
</template>
