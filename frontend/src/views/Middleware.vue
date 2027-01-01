<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from 'vue'
import {
  ArrowLeft, ChevronLeft, ChevronRight, CircleAlert, Info, Laptop, LoaderCircle, LockKeyhole, Network,
  Pencil, Plus, Rabbit, RefreshCw, Rocket, Search, Server, ShieldCheck, Square, Trash2, Unplug, Workflow, X,
} from 'lucide-vue-next'
import { api, errorText, type AgentNode } from '../studio'
import Modal from '../components/Modal.vue'
import { db, localDatabaseID, type Cell, type Profile, type Response } from '../database/api'
import { engineNames, middlewareEngine, profileEngine } from '../database/engineTemplate'
import MiddlewareConnection from '../middleware/MiddlewareConnection.vue'
import {
  browserTabs, columnTitle, detailPage, displayCell, listPage, middlewareRequest, pageSize, warningCell,
  type Listing, type Page, type Product,
} from '../middleware/browser'

type Session = { profile: Profile; connection: Response }
type Snapshot = { page: Page; data?: Response; time: string; scroll?: number }
type Pending = { id: string; stop?: Promise<void> }
const icons = { kafka: Network, nacos: Workflow, rabbitmq: Rabbit, rocketmq: Rocket }
const products = Object.keys(icons) as Product[]
const productOf = (p: Profile) => profileEngine(p) as Product
const address = (p: Profile) => (p.host.includes(':') && !p.host.startsWith('[') ? '[' + p.host + ']' : p.host) + ':' + p.port
const profiles = shallowRef<Profile[]>([])
const agents = shallowRef<AgentNode[]>([])
const agentNames = computed(() => new Map(agents.value.map(node => [node.id, node.name])))
const agentLabel = (p: Profile) => p.agentId === localDatabaseID ? '本机直连' : 'Agent · ' + (agentNames.value.get(p.agentId) || p.agentId)
const filter = ref('')
const matches = computed(() => {
  const s = filter.value.trim().toLowerCase()
  if (!s) return profiles.value
  return profiles.value.filter(p => [p.name, p.group, p.database, agentLabel(p), address(p), engineNames[productOf(p)]]
    .some(v => v?.toLowerCase().includes(s)))
})
const loading = ref(false)
const editing = shallowRef<Profile>()
const dialog = ref(false)
const confirm = shallowRef<Profile>()
const removing = ref(false)
const notice = ref('')
const session = shallowRef<Session>()
// A dropped open result still owns a real session until close succeeds.
const unreleased = shallowRef<Session>()
const opening = shallowRef<Profile>()
const closing = ref(false)
const abandon = ref(false)
const transitioning = computed(() => !!opening.value || closing.value)
const retry = shallowRef<Profile>()
const product = computed(() => session.value && productOf(session.value.profile))
const tabs = computed(() => product.value ? browserTabs[product.value] : [])
const snapshot = shallowRef<Snapshot>({ page: listPage(), time: '' })
const previous = shallowRef<Snapshot>()
const page = computed(() => snapshot.value.page)
const result = computed(() => snapshot.value.data)
const tab = computed(() => tabs.value.find(t => t.id === page.value.tab))
const view = computed(() => page.value.selected ? tab.value?.detail : tab.value)
const keyword = ref('')
const group = ref('')
const problem = ref('')
const reading = ref(false)
const stopping = ref(false)
const grid = ref<HTMLElement>()
const detailLink = computed(() => !page.value.selected && tab.value?.detail)
const cards = computed(() => view.value?.id === 'summary' || view.value?.id === 'queue')
const filtersChanged = computed(() => keyword.value.trim() !== page.value.search || group.value.trim() !== page.value.group)
let generation = 0
let disposed = false
let pending: Pending | undefined
let unsubscribe: (() => void) | undefined
const expiredDuringOpen = new Set<string>()

async function refresh() {
  const token = ++generation
  loading.value = true
  notice.value = ''
  try {
    const [items, nodes] = await Promise.all([db.profiles(), api.Agents().catch(() => null)])
    if (token !== generation) return
    profiles.value = items.filter(p => middlewareEngine(profileEngine(p)) && products.includes(productOf(p)))
    if (nodes) agents.value = nodes
    else notice.value = '未能更新 Agent 列表，本机连接仍可使用'
    if (retry.value) retry.value = profiles.value.find(p => p.id === retry.value?.id)
  } catch (reason) {
    if (token === generation) notice.value = errorText(reason)
  } finally {
    if (token === generation) loading.value = false
  }
}
const locked = (p: Profile) => transitioning.value || removing.value || !!unreleased.value || p.id === session.value?.profile.id
function edit(p?: Profile) {
  if (p ? locked(p) : transitioning.value || removing.value || unreleased.value) return
  editing.value = p
  dialog.value = true
}
function saved(profile: Profile, connect: boolean) {
  if (disposed) return
  dialog.value = false
  filter.value = ''
  profiles.value = [profile, ...profiles.value.filter(p => p.id !== profile.id)]
  void refresh()
  if (connect) void switchTo(profile)
}
async function remove() {
  const target = confirm.value
  if (!target || locked(target)) return
  removing.value = true
  notice.value = ''
  try {
    await db.remove(target.id)
    if (disposed) return
    if (retry.value?.id === target.id) retry.value = undefined
    profiles.value = profiles.value.filter(item => item.id !== target.id)
    void refresh()
  } catch (reason) {
    notice.value = errorText(reason)
  } finally { removing.value = false; confirm.value = undefined }
}

function restore(state: Snapshot) {
  snapshot.value = state
  keyword.value = state.page.search
  group.value = state.page.group
  problem.value = ''
}
function cancel() {
  const task = pending
  if (!task || task.stop) return
  stopping.value = true
  task.stop = db.cancel(task.id).catch(reason => {
    if (pending === task) problem.value = '取消请求失败 · ' + errorText(reason)
  })
}
function discard() {
  pending = undefined
  reading.value = stopping.value = false
  previous.value = undefined
  restore({ page: listPage(), time: '' })
}
async function read(next: Page) {
  const id = session.value?.connection.sessionId
  if (!id || !product.value || pending || transitioning.value || disposed) return
  const task: Pending = { id }
  pending = task
  reading.value = true
  restore({ page: next, time: '' })
  try {
    const data = await db.run(id, middlewareRequest(product.value, next))
    if (task !== pending || task.stop) return
    if (data.sessionId !== id || !data.readOnly || data.inTransaction || data.lost || data.resetRequired ||
        data.cursor || data.rows.length > pageSize || data.columns.length > 128 ||
        data.rows.some(row => row.length !== data.columns.length))
      throw new Error('只读会话或返回数据无效，请重新连接')
    snapshot.value = { page: next, data, time: new Date().toLocaleTimeString('zh-CN', { hour12: false }) }
  } catch (reason) {
    if (pending === task && !task.stop) problem.value = errorText(reason)
  } finally {
    // A delayed cancel must finish before another request may use this session.
    if (task.stop) await task.stop
    if (pending === task) {
      if (task.stop && !problem.value) problem.value = '已取消读取，可手动刷新'
      reading.value = stopping.value = false
      pending = undefined
    }
  }
}
function chooseTab(id: Listing) {
  if (reading.value || transitioning.value || page.value.tab === id && !page.value.selected) return
  previous.value = undefined
  void read(listPage(id))
}
function applyFilters(reset = false) {
  if (reading.value || transitioning.value) return
  void read({ ...page.value, search: reset ? '' : keyword.value.trim(), group: reset ? '' : group.value.trim(), offset: 0 })
}
function inspect(row: Cell[]) {
  if (!detailLink.value || reading.value || transitioning.value) return
  const target = detailPage(page.value, row)
  if (!target) return
  previous.value = { ...snapshot.value, scroll: grid.value?.scrollTop }
  void read(target)
}
function back() {
  if (!previous.value || reading.value || transitioning.value) return
  restore(previous.value)
  previous.value = undefined
}
function gridMounted(element: unknown) {
  if (grid.value === element) return
  grid.value = element as HTMLElement | undefined
  if (grid.value && snapshot.value.scroll) grid.value.scrollTop = snapshot.value.scroll
}
function step(delta: number) {
  if (filtersChanged.value || delta > 0 && !result.value?.more) return
  const offset = page.value.offset + delta * pageSize
  if (offset >= 0 && offset <= 1_000_000) void read({ ...page.value, offset })
}

async function switchTo(target?: Profile) {
  if (transitioning.value || removing.value || disposed || target && (unreleased.value || session.value?.profile.id === target.id)) return
  const current = session.value || unreleased.value
  notice.value = ''
  retry.value = undefined
  abandon.value = false
  opening.value = target
  closing.value = !!current
  let releasing: Session | undefined
  try {
    if (current) {
      cancel()
      // Closing can fail while cancellation is still in flight. Keep this
      // session busy until the old request and its cancel have both settled.
      await db.close(current.connection.sessionId)
      discard()
      session.value = unreleased.value = undefined
      closing.value = false
    }
    if (!target || disposed || abandon.value) return
    expiredDuringOpen.clear()
    const connection = await db.open(target.id)
    if (!connection.sessionId) throw new Error('无效的连接，请重新连接')
    if (disposed || abandon.value || !connection.readOnly || connection.inTransaction || connection.lost ||
        connection.resetRequired || expiredDuringOpen.has(connection.sessionId)) {
      releasing = { profile: target, connection }
      await db.close(connection.sessionId)
      releasing = undefined
      if (!disposed && !abandon.value) throw new Error(connection.readOnly ? '连接已经失效，请重新连接' : '中间件仅允许只读连接')
      return
    }
    session.value = { profile: target, connection }
  } catch (reason) {
    if (!disposed && (!abandon.value || closing.value || releasing)) {
      if (releasing) unreleased.value = releasing
      notice.value = (closing.value || releasing ? '断开失败' : target?.name || '连接失败') + ' · ' + errorText(reason)
      if (!session.value && !unreleased.value) retry.value = target
    }
    return
  } finally {
    opening.value = undefined
    closing.value = abandon.value = false
    expiredDuringOpen.clear()
  }
  void read(listPage())
}
onMounted(() => {
  unsubscribe = db.onExpired(id => {
    if (opening.value) expiredDuringOpen.add(id)
    if (unreleased.value?.connection.sessionId === id) unreleased.value = undefined
    if (session.value?.connection.sessionId !== id) return
    if (!closing.value) {
      retry.value = session.value.profile
      notice.value = '连接已过期，请重新连接'
    }
    session.value = undefined
    discard()
  })
  void refresh()
})
onBeforeUnmount(() => {
  disposed = true
  generation++
  unsubscribe?.()
  cancel()
  discard()
  const current = session.value || unreleased.value
  if (current && !closing.value) void db.close(current.connection.sessionId).catch(() => {})
})
</script>

<template>
  <div class="page middleware">
    <header class="page-heading">
      <div>
        <h1>中间件</h1>
        <p>按需查看消息队列、配置和服务状态</p>
      </div>
      <el-button type="primary" :disabled="transitioning || removing || !!unreleased" @click="edit()">
        <Plus :size="15" />新建连接
      </el-button>
    </header>

    <div v-if="notice" class="inline-error" role="alert">
      <CircleAlert :size="15" /><span>{{ notice }}</span>
      <el-button text class="icon" aria-label="关闭提示" @click="notice = ''"><X :size="15" /></el-button>
    </div>

    <div class="panes">
      <aside class="card inventory" aria-label="中间件连接列表">
        <header>
          <h2>已保存连接 <small>{{ profiles.length }}</small></h2>
          <el-button text class="icon" aria-label="刷新连接列表" title="刷新连接列表" :disabled="loading" @click="refresh">
            <RefreshCw :size="15" :class="{ spin: loading }" />
          </el-button>
        </header>
        <el-input v-model="filter" :prefix-icon="Search" clearable aria-label="搜索中间件连接" placeholder="搜索连接、主机或 Agent" />
        <div class="connections">
          <div v-for="p in matches" :key="p.id" class="profile" :class="{ active: p.id === session?.profile.id }">
            <button type="button" class="pick" :disabled="transitioning || removing || !!unreleased" :aria-label="'连接 ' + p.name"
              :aria-current="session?.profile.id === p.id" :title="[p.group, p.name, address(p), agentLabel(p)].filter(Boolean).join(' · ')" @click="switchTo(p)">
              <span class="mark" :class="productOf(p)">
                <LoaderCircle v-if="opening?.id === p.id" class="spin" :size="17" />
                <component v-else :is="icons[productOf(p)]" :size="17" />
              </span>
              <b class="truncate"><span v-if="p.production" class="production">生产 · </span>{{ p.name }}</b>
              <small class="truncate">{{ engineNames[productOf(p)] }} · {{ address(p) }}</small>
              <small class="route"><Laptop v-if="p.agentId === localDatabaseID" :size="12" /><Server v-else :size="12" />
                <span class="truncate">{{ agentLabel(p) }}{{ p.group ? ' · ' + p.group : '' }}</span>
              </small>
            </button>
            <div class="edit">
              <el-button text class="icon" :disabled="locked(p)" :aria-label="'编辑 ' + p.name"
                :title="locked(p) ? '断开后可编辑' : '编辑连接'" @click="edit(p)"><Pencil :size="13" /></el-button>
              <el-button text class="icon danger" :disabled="locked(p)" :aria-label="'删除 ' + p.name"
                :title="locked(p) ? '断开后可删除' : '删除连接'" @click="confirm = p"><Trash2 :size="13" /></el-button>
            </div>
          </div>
          <div v-if="!matches.length" class="no-match">
            <template v-if="loading">正在读取连接…</template>
            <template v-else-if="filter"><span>没有匹配的连接</span><el-button link type="primary" class="link" @click="filter = ''">清除筛选</el-button></template>
            <template v-else>还没有保存的连接</template>
          </div>
        </div>
      </aside>

      <section class="card detail" aria-label="中间件诊断">
        <div v-if="transitioning" class="blank" role="status">
          <LoaderCircle class="spin" :size="26" />
          <h2>{{ closing ? '正在断开连接' : abandon ? '已放弃连接' : '正在连接 ' + opening?.name }}</h2>
          <p v-if="abandon && !closing">正在等待连接完成，成功后会自动断开。</p>
          <el-button v-if="opening && !abandon" @click="abandon = true">放弃连接</el-button>
        </div>
        <div v-else-if="unreleased" class="blank">
          <h2>尚未断开 {{ unreleased.profile.name }}</h2>
          <p>请先断开上一次连接，再打开其他连接。</p>
          <el-button @click="switchTo()">重试断开</el-button>
        </div>
        <div v-else-if="!session || !product" class="blank">
          <div class="products">
            <div v-for="type in products" :key="type">
              <span class="mark" :class="type"><component :is="icons[type]" :size="22" /></span>
              <small>{{ engineNames[type].replace('Apache ', '') }}</small>
            </div>
          </div>
          <h2>{{ retry ? retry.name : profiles.length ? '选择左侧连接查看状态' : '添加第一个中间件连接' }}</h2>
          <p><ShieldCheck :size="15" />只读访问，不消费消息或展示配置正文</p>
          <el-button v-if="retry" type="primary" @click="switchTo(retry)">重新连接</el-button>
          <el-button v-else-if="!profiles.length && !loading" @click="edit()"><Plus :size="15" />添加连接</el-button>
        </div>
        <template v-else>
          <header class="identity">
            <div>
              <h2>
                <i aria-label="已连接"></i>
                <span class="truncate" :title="session.profile.name">{{ session.profile.name }}</span>
                <small v-if="session.profile.production" class="production">生产</small>
                <small class="readonly"><LockKeyhole :size="11" />只读</small>
              </h2>
              <p>{{ [engineNames[product], session.connection.version, agentLabel(session.profile), address(session.profile), session.profile.database].filter(Boolean).join(' · ') }}</p>
            </div>
            <el-button @click="switchTo()"><Unplug :size="14" />断开</el-button>
          </header>
          <nav class="tabs" aria-label="诊断视图">
            <button v-for="item in tabs" :key="item.id" :aria-pressed="page.tab === item.id" :disabled="reading" @click="chooseTab(item.id)">
              {{ item.title }}
            </button>
          </nav>

          <div v-if="page.selected" class="trail">
            <el-button link type="primary" class="link" :disabled="reading" @click="back"><ArrowLeft :size="14" />返回{{ tab?.title }}</el-button>
            <span>{{ view?.title }}</span>
            <strong class="truncate" :title="page.selected.name">{{ page.selected.name }}</strong>
            <small v-if="page.selected.group" class="truncate" :title="page.selected.group">{{ page.selected.group }}</small>
          </div>
          <div class="controls">
            <template v-if="view?.placeholder">
              <el-input v-model="keyword" class="search" :disabled="reading" :prefix-icon="Search" clearable :maxlength="255"
                aria-label="查询关键字" :placeholder="view.placeholder" @keyup.enter="applyFilters()" />
              <el-input v-if="tab?.group && !page.selected" v-model="group" class="group" :disabled="reading" clearable
                :maxlength="256" aria-label="Nacos 分组" placeholder="全部分组" @keyup.enter="applyFilters()" />
              <el-button :disabled="reading" type="primary" plain @click="applyFilters()">查询</el-button>
              <el-button link type="primary" v-if="keyword || group || page.search || page.group" class="link"
                :disabled="reading" @click="applyFilters(true)">重置</el-button>
              <el-button link type="primary" v-if="page.tab === 'topics' && !page.selected && keyword.trim()" class="link"
                :disabled="reading" @click="inspect([keyword.trim()])">按全名查看</el-button>
            </template>
            <span v-else class="caption">{{ page.selected ? '队列指标' : '服务概览' }}</span>
            <div class="push"></div>
            <el-button v-if="reading" :disabled="stopping" @click="cancel"><Square :size="12" />{{ stopping ? '取消中' : '取消读取' }}</el-button>
            <el-button v-else @click="filtersChanged ? applyFilters() : read(page)"><RefreshCw :size="13" />刷新</el-button>
          </div>

          <div v-if="problem" class="inline-error message" role="alert"><CircleAlert :size="15" />{{ problem }}</div>
          <div v-if="result && (result.message || result.truncated)" class="info-line message">
            <Info :size="15" /><span>{{ result.message }}{{ result.truncated ? ' 结果已截断，请缩小查询范围。' : '' }}</span>
          </div>
          <div v-if="reading" class="blank" role="status"><LoaderCircle class="spin" :size="22" />正在读取{{ view?.title }}…</div>
          <div v-else-if="!result || !result.rows.length" class="blank">
            <template v-if="result">
              <Search :size="23" />
              {{ page.offset ? '此页暂无记录，请返回上一页' : page.search || page.group ? '没有匹配的记录' : '当前范围暂无可见记录' }}
            </template>
            <template v-else-if="!problem">请点击刷新读取数据</template>
          </div>
          <dl v-else-if="cards" class="metrics">
            <div v-for="(col, index) in result.columns" :key="col.name">
              <dt>{{ columnTitle(col.name) }}</dt>
              <dd :class="{ warning: warningCell(col.name, result.rows[0][index]) }">{{ displayCell(col.name, result.rows[0][index]) }}</dd>
            </div>
          </dl>
          <div v-else :ref="gridMounted" class="scroll" tabindex="0" :aria-label="view?.title">
            <table>
              <thead>
                <tr><th v-for="c in result.columns" :key="c.name" scope="col">{{ columnTitle(c.name) }}</th></tr>
              </thead>
              <tbody>
                <tr v-for="(row, index) in result.rows" :key="index">
                  <td v-for="(col, pos) in result.columns" :key="col.name" :title="displayCell(col.name, row[pos])"
                    :class="{ warning: warningCell(col.name, row[pos]) }">
                    <button v-if="pos === 0 && detailLink && detailPage(page, row)" class="link" :aria-label="'查看' + detailLink.title + ' ' + row[0]" @click="inspect(row)">
                      <span class="truncate">{{ row[0] }}</span><ChevronRight :size="13" />
                    </button>
                    <template v-else>{{ displayCell(col.name, row[pos]) }}</template>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <footer v-if="result">
            <small>{{ snapshot.time }} · {{ result.elapsedMs }} ms</small>
            <template v-if="!cards">
              <span class="push"></span><small v-if="result.rows.length">{{ page.offset + 1 }} – {{ page.offset + result.rows.length }} 条</small>
              <el-button text class="icon" aria-label="上一页" title="上一页" :disabled="!page.offset || filtersChanged"
                @click="step(-1)"><ChevronLeft :size="15" /></el-button>
              <small>第 {{ page.offset / pageSize + 1 }} 页</small>
              <el-button text class="icon" aria-label="下一页" title="下一页"
                :disabled="!result.more || filtersChanged || page.offset >= 1000000" @click="step(1)"><ChevronRight :size="15" /></el-button>
            </template>
          </footer>
        </template>
      </section>
    </div>
    <MiddlewareConnection v-if="dialog" :profile="editing" :agents="agents" @close="dialog = false" @saved="saved" />
    <Modal v-if="confirm" title="删除中间件连接" :busy="removing" @close="confirm = undefined">
      <p class="confirm">确定删除“{{ confirm.name }}”及本地保存的凭据？远端服务和数据不受影响。</p>
      <template #footer>
        <el-button :disabled="removing" @click="confirm = undefined">取消</el-button>
        <el-button type="danger" :loading="removing" @click="remove">确认删除</el-button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.middleware {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 540px;
  gap: 16px;
  padding: 24px clamp(16px, 2.2vw, 34px);
}
.middleware > * { flex: none; }
.middleware .panes {
  flex: 1;
  display: grid;
  grid-template-columns: clamp(232px, 22vw, 304px) minmax(0, 1fr);
  gap: 16px;
  min-height: 0;
}
.inventory, .detail { display: flex; flex-direction: column; min-height: 0; overflow: hidden; }
.inventory { gap: 12px; padding: 14px 12px 8px; }
.inventory header, .identity, .tabs, .trail, .controls, footer, .route, .edit, .readonly, h2 {
  display: flex; align-items: center; min-width: 0; gap: 8px;
}
.inventory header, .identity { justify-content: space-between; }
.inventory header { padding-left: 4px; }
h2 { font-size: 16px; }
h2 small { font-size: 12px; font-weight: 500; }
.inventory h2 { font-size: 14px; }
.inventory > *:not(.connections), .detail > header, .controls, .trail, .tabs, footer { flex: none; }
.connections { overflow: auto; min-height: 0; scrollbar-width: thin; margin-inline: -4px; padding-inline: 4px; }
.profile { position: relative; border-radius: 9px; margin-bottom: 5px; }
.profile:hover, .icon:hover:not(:disabled) { background: var(--canvas); }
.profile.active { background: color-mix(in srgb, var(--accent) 8%, var(--surface)); color: var(--accent-dark); }
.pick, .icon, .tabs button, .link {
  border: 0; color: inherit; background: transparent; padding: 0;
}
button:disabled { cursor: default; opacity: .55; }
.pick { display: grid; width: 100%; grid-template-columns: 32px minmax(0, 1fr); align-items: center; text-align: left; gap: 4px 10px; padding: 11px 9px; border-radius: inherit; }
.pick b { font-size: 13px; padding-right: 52px; }
.pick small { font-size: 11px; line-height: 1.45; }
.route { gap: 5px; }
.mark, .icon, .link, .blank p { display: inline-flex; align-items: center; justify-content: center; gap: 5px; }
.mark { grid-row: span 3; width: 32px; height: 32px; border-radius: 9px; background: color-mix(in srgb, currentColor 9%, var(--surface)); }
.kafka { color: var(--accent); }
.nacos { color: #147367; }
.rabbitmq { color: #b05014; }
.rocketmq { color: #2868b2; }
.edit { position: absolute; top: 6px; right: 5px; gap: 0; }
.icon.ep-button { padding: 0; width: var(--ep-component-size); border-radius: 5px; flex: none; color: var(--muted); }
.icon:hover:not(:disabled), .link, .tabs button:hover:not(:disabled) { color: var(--accent-dark); }
.icon.danger:hover:not(:disabled), .production, .warning { color: var(--ep-color-danger-dark-2, #a32642); }
.link { font-weight: 600; font-size: 12px; white-space: nowrap; }
.link:hover:not(:disabled) { text-decoration: underline; }
.route svg, .link svg { flex: none; }
.no-match, .blank { display: flex; flex-direction: column; align-items: center; justify-content: center; padding: 22px 8px; gap: 12px; text-align: center; color: var(--muted); font-size: 13px; }
.blank { flex: 1; min-height: 100px; overflow: auto; }
.blank h2 { color: var(--text); overflow-wrap: anywhere; }
.blank p { line-height: 1.6; }
.products { display: flex; gap: clamp(8px, 2vw, 28px); margin-bottom: 14px; }
.products > div { display: grid; justify-items: center; gap: 8px; }
.products .mark { width: 44px; height: 44px; border-radius: 12px; }
.identity { padding: 19px 20px 10px; }
.identity > div { min-width: 0; }
.identity i { width: 8px; height: 8px; flex: none; border-radius: 50%; background: #1d9e71; }
.identity p { color: var(--muted); font-size: 12px; margin-top: 6px; overflow-wrap: anywhere; line-height: 1.55; }
.readonly { white-space: nowrap; gap: 4px; border-radius: 4px; color: var(--accent-dark); background: color-mix(in srgb, var(--accent) 8%, var(--surface)); font-size: 11px; padding: 3px 6px; }
.tabs { overflow: auto; gap: 20px; padding-inline: 20px; border-bottom: 1px solid var(--line); }
.tabs button { border-bottom: 2px solid transparent; color: var(--muted); font-size: 13px; padding: 10px 2px; white-space: nowrap; }
.tabs button[aria-pressed=true] { color: var(--accent-dark); border-bottom-color: var(--accent); font-weight: 650; }
.trail { padding: 14px 18px 0; font-size: 13px; }
.trail > span { padding-left: 10px; border-left: 1px solid var(--line); color: var(--muted); white-space: nowrap; }
.controls { padding: 14px 18px; flex-wrap: wrap; }
.search { flex: 1 1 160px; max-width: 300px; }
.group { flex: 1 1 112px; max-width: 150px; }
.caption { font-size: 13px; font-weight: 650; }
.push, .inline-error span { flex: 1; }
.message { flex: none; margin: 0 18px 12px; max-height: 100px; overflow: auto; }
.metrics { overflow: auto; padding: 0 18px 18px; display: grid; margin: 0; gap: 10px; grid-template-columns: repeat(auto-fit, minmax(min(180px, 100%), 1fr)); }
.metrics div { padding: 16px; background: var(--canvas); border-radius: 9px; display: grid; align-content: start; gap: 9px; }
dt, footer { color: var(--muted); font-size: 12px; }
dd { margin: 0; font-size: 17px; font-weight: 650; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; user-select: text; }
.scroll { min-height: 0; overflow: auto; outline-offset: -2px; scrollbar-width: thin; }
table { width: 100%; border-spacing: 0; text-align: left; font-size: 12px; white-space: nowrap; font-variant-numeric: tabular-nums; user-select: text; }
th, td { padding: 10px 14px; border-bottom: 1px solid var(--line); max-width: 360px; overflow: hidden; text-overflow: ellipsis; }
th { position: sticky; z-index: 1; top: 0; color: var(--muted); background: var(--canvas); }
td .link { max-width: 320px; }
tbody tr:hover { background: var(--canvas); }
footer { margin-top: auto; padding: 10px 18px; border-top: 1px solid var(--line); flex-wrap: wrap; gap: 8px; }
footer small { font-size: 12px; }
.confirm { line-height: 1.65; overflow-wrap: anywhere; }
.spin { animation: rotating .9s linear infinite; }
@keyframes rotating { to { transform: rotate(360deg); } }
@media (max-width: 1060px) {
  .middleware { padding: 16px; gap: 12px; }
  .middleware .panes { gap: 12px; }
  .inventory { padding-inline: 9px; }
  .identity, .controls, .tabs, .trail, footer { padding-inline: 12px; }
}
@media (max-width: 880px) {
  .middleware { height: auto; min-height: 100%; }
  .middleware .panes { grid-template-columns: minmax(0, 1fr); grid-template-rows: auto minmax(400px, 1fr); }
  .inventory { max-height: 250px; gap: 8px; }
  .connections { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(218px, 100%), 1fr)); }
  .detail { min-height: 420px; max-height: max(600px, 75vh); }
}
</style>
