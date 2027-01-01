<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { Archive, CalendarClock, History, RefreshCw, ShieldCheck } from 'lucide-vue-next'
import { api, errorText } from '../studio'
import type { DatabaseBackupDefinition, DatabaseBackupRecord, DatabaseBackupRequest, DatabaseBackupState } from '../../bindings/work-studio/internal/studio/models'
import { localDatabaseID, type Profile } from './api'
import { engineNames, profileEngine } from './engineTemplate'

const props = defineProps<{ profiles: Profile[]; agents: Map<string, string>; initialProfile?: string }>()
const emit = defineEmits<{ busy: [active: boolean] }>()
const modes = [
  { key: 'backup', title: '立即备份', icon: Archive },
  { key: 'schedule', title: '每日计划', icon: CalendarClock },
  { key: 'history', title: '记录与恢复', icon: History },
] as const
type Mode = typeof modes[number]['key']
const mode = ref<Mode>('backup')
const state = shallowRef<DatabaseBackupState>()
const records = computed(() => state.value?.records || [])
const schedules = computed(() => state.value?.schedules || [])
const active = computed(() => records.value.find(r => r.status === 'running'))
const pending = ref(false)
const cancelling = ref('')
const readError = ref('')
const error = ref('')
const blocked = computed(() => !state.value || !!state.value.problem || !!readError.value || pending.value || !!active.value)
const supported = computed(() => props.profiles.filter(p => ['mysql', 'postgresql'].includes(profileEngine(p))))
const sourceId = ref(''), scope = ref(''), names = ref('')
const source = computed(() => supported.value.find(p => p.id === sourceId.value))
const tables = computed(() => names.value.split(/\r?\n/).map(name => name.trim()).filter(Boolean))
const valid = computed(() => !!source.value && !!scope.value.trim() && tables.value.length <= 500 &&
  new Set(tables.value).size === tables.value.length)
const at = ref('02:00'), keep = ref(7), removing = ref('')
const onlyArchives = ref(false), page = ref(0)
const history = computed(() => onlyArchives.value ? records.value.filter(r => r.available) : records.value)
const lastPage = computed(() => Math.max(0, Math.ceil(history.value.length / 10) - 1))
const visible = computed(() => history.value.slice(page.value * 10, page.value * 10 + 10))
const archiveId = ref('')
const archive = computed(() => records.value.find(r => r.id === archiveId.value && r.available))
const detail = ref<'restore' | 'definition' | 'delete' | 'import' | 'export'>()
const password = ref(''), repeat = ref('')
const strongPassword = computed(() => {
  const text = password.value, runes = Array.from(text)
  if (text.trim() !== text || runes.length < 16 || runes.length > 256 || new Set(runes).size < 8 ||
    !/^[\p{L}\p{M}\p{N}\p{P}\p{S} ]+$/u.test(text)) return false
  const groups = [/\p{Ll}/u, /\p{Lu}/u, /\p{N}/u, /[\p{Lo}\p{Lt}\p{Lm}]/u, /[\p{P}\p{S}\p{M}]/u]
  return groups.filter(rule => rule.test(text)).length >= 3
})
const portableReady = computed(() => !blocked.value && strongPassword.value && (detail.value === 'import' ||
  detail.value === 'export' && !!archive.value && password.value === repeat.value))
const definition = shallowRef<DatabaseBackupDefinition>(), index = ref(0)
const tableOptions = computed(() => definition.value?.tables?.map((label, value) => ({ label, value })) ?? [])
const targetId = ref(''), destination = ref(''), createMissing = ref(false)
const targets = computed(() => supported.value.filter(p => !p.readOnly && profileEngine(p) === archive.value?.engine))
const target = computed(() => targets.value.find(p => p.id === targetId.value))
const challenge = ref(''), previewId = ref(''), expired = ref(false), deleting = ref('')
const review = computed(() => {
  const preview = state.value?.review
  if (!preview?.id || !preview.confirmation || !previewId.value || preview.previewId !== previewId.value ||
    !target.value || preview.archiveId !== archive.value?.id ||
    preview.profileId !== target.value.id || preview.scope !== destination.value.trim()) return
  if (!records.value.some(r => r.id === previewId.value && r.action === 'preview' && r.status === 'success')) return
  return preview
})
const ready = computed(() => !blocked.value && !!review.value && !expired.value && challenge.value === review.value.confirmation)
const actions: Record<string,string> = { backup: '备份', verify: '校验', preview: '恢复预检', restore: '恢复', import: '导入便携备份', export: '导出便携备份' }
const statuses: Record<string,string> = { success: '完成', running: '进行中', failed: '失败', cancelled: '已取消',
  uncertain: '提交状态未知', interrupted: '异常中断', corrupt: '校验失败' }
const caption = (p: Profile) => [p.production ? '生产' : '', p.name, engineNames[profileEngine(p)],
  p.agentId === localDatabaseID ? '本机' : props.agents.get(p.agentId) || p.agentId, p.readOnly ? '只读' : ''].filter(Boolean).join(' · ')
const isPg = (p?: Profile) => !!p && profileEngine(p) === 'postgresql'
const defaultScope = (p?: Profile) => isPg(p) ? 'public' : p?.database || ''
const date = (n: number) => new Date(n).toLocaleString('zh-CN', { hour12: false })
const size = (n: number) => n >= 1048576 ? (n / 1048576).toFixed(1) + ' MiB' : Math.ceil(n / 1024) + ' KiB'
const summary = (r: DatabaseBackupRecord) => [r.name, r.scope, r.scheduleId ? '定时' : '', actions[r.action]].filter(Boolean).join(' · ')
let refreshTimer: ReturnType<typeof setTimeout>, expiryTimer: ReturnType<typeof setTimeout>
let reading: Promise<void> | undefined, disposed = false

watch(supported, list => {
  if (!list.some(p => p.id === sourceId.value)) sourceId.value = list.find(p => p.id === props.initialProfile)?.id || ''
  if (!list.length) mode.value = 'history'
}, { immediate: true })
watch(source, p => { scope.value = defaultScope(p); names.value = '' }, { immediate: true })
watch(target, p => { destination.value = defaultScope(p); createMissing.value = false })
watch([target, destination, createMissing, archiveId], () => { challenge.value = previewId.value = '' }, { flush: 'sync' })
watch(lastPage, last => { page.value = Math.min(page.value, last) })
watch(() => active.value?.id, () => { password.value = repeat.value = '' })
watch(() => review.value?.id, () => { challenge.value = '' }, { flush: 'sync' })
watch(review, item => {
  clearTimeout(expiryTimer)
  expired.value = !!item && item.expires <= Date.now()
  if (item && !expired.value) expiryTimer = setTimeout(() => { expired.value = true }, item.expires - Date.now())
})
watch(() => pending.value || active.value?.action === 'restore', busy => emit('busy', busy))

function refresh() {
  if (disposed || reading) return reading
  clearTimeout(refreshTimer)
  reading = api.DatabaseBackups().then(result => {
    state.value = result
    readError.value = ''
  }).catch(reason => { readError.value = errorText(reason) }).finally(() => {
    reading = undefined
    if (disposed || state.value?.problem) return
    const next = Math.min(...schedules.value.map(s => s.next))
    if (active.value || Number.isFinite(next)) {
      const delay = active.value ? 800 : Math.max(1200, next - Date.now() + 500)
      refreshTimer = setTimeout(refresh, readError.value ? 5000 : delay)
    }
  })
  return reading
}
onMounted(refresh)
onBeforeUnmount(() => { disposed = true; password.value = repeat.value = ''; clearTimeout(refreshTimer); clearTimeout(expiryTimer) })
function clearDetail() {
  password.value = repeat.value = ''
  archiveId.value = targetId.value = destination.value = deleting.value = previewId.value = challenge.value = ''
  createMissing.value = false
  definition.value = detail.value = undefined
}
function switchMode(next: Mode) {
  if (pending.value || mode.value === next) return
  clearDetail()
  mode.value = next
  error.value = removing.value = ''
}
async function dispatch(work: () => Promise<unknown>) {
  if (pending.value) return
  pending.value = true
  error.value = ''
  try {
    await reading
    if (disposed) return
    await work()
  } catch (reason) { error.value = errorText(reason) }
  finally { await refresh(); pending.value = false }
}
function start(action: 'backup' | 'verify' | 'preview' | 'restore', item?: DatabaseBackupRecord) {
  if (blocked.value || (action === 'backup' && !valid.value) || (action === 'verify' && !item?.available)) return
  const writing = action === 'preview' || action === 'restore'
  if (writing && (!archive.value || !target.value || !destination.value.trim())) return
  if (writing && archive.value?.action === 'import' && createMissing.value) return
  if (action === 'restore' && (!ready.value || !review.value || review.value.expires <= Date.now())) return
  const req: DatabaseBackupRequest = {
    action, archiveId: writing ? archiveId.value : item?.id || '',
    profileId: writing ? targetId.value : action === 'backup' ? sourceId.value : '',
    scope: writing ? destination.value.trim() : action === 'backup' ? scope.value.trim() : '',
    tables: action === 'backup' ? tables.value : [], createMissing: writing && createMissing.value,
    reviewId: action === 'restore' ? review.value!.id : '', confirmation: action === 'restore' ? challenge.value : '',
  }
  return dispatch(async () => {
    // A refresh already in flight can replace or revoke this approval.
    if (action === 'restore' && (!review.value || review.value.id !== req.reviewId ||
      review.value.expires <= Date.now() || challenge.value !== req.confirmation || readError.value || state.value?.problem)) {
      challenge.value = ''
      throw new Error('恢复预检已变化，请重新核对目标。')
    }
    previewId.value = challenge.value = ''
    const id = await api.DatabaseBackupStart(req)
    mode.value = 'history'
    page.value = 0
    onlyArchives.value = false
    if (action === 'preview') previewId.value = id
    else clearDetail()
  })
}
function addSchedule() {
  if (!valid.value || blocked.value || !at.value || !Number.isInteger(keep.value) || keep.value < 1 || keep.value > 30) return
  return dispatch(() => api.DatabaseBackupScheduleAdd({
    id: '', name: '', profileId: sourceId.value, scope: scope.value.trim(), tables: tables.value, at: at.value, keep: keep.value, next: 0,
  }))
}
function cancel(id: string) {
  if (pending.value || cancelling.value === id) return
  return dispatch(async () => {
    await api.DatabaseBackupCancel(id)
    cancelling.value = id
  })
}
function show(item: DatabaseBackupRecord, view: typeof detail.value) {
  if (blocked.value || !item.available) return
  clearDetail()
  error.value = ''
  archiveId.value = item.id
  detail.value = view
  if (view === 'definition') return loadDefinition(0)
}
function openImport() {
  if (blocked.value) return
  clearDetail()
  error.value = ''
  detail.value = 'import'
}
function transfer() {
  if (!portableReady.value) return
  return dispatch(async () => {
    try {
      if (active.value || !strongPassword.value) return
      const result = detail.value === 'import' ? api.DatabaseBackupImport(password.value)
        : api.DatabaseBackupExport(archiveId.value, password.value)
      password.value = repeat.value = ''
      const id = await result
      if (!id) return
      page.value = 0
      onlyArchives.value = false
      clearDetail()
    } catch {
      // Never echo native dialog details or RPC arguments into the panel.
      throw new Error('无法启动便携备份任务，请检查文件选择、口令要求和当前任务状态。')
    } finally { password.value = repeat.value = '' }
  })
}
async function loadDefinition(i: number) {
  if (pending.value || !archive.value) return
  index.value = i
  error.value = ''
  pending.value = true
  try { definition.value = await api.DatabaseBackupDefinition(archive.value.id, i) }
  catch (reason) { definition.value = undefined; error.value = errorText(reason) }
  finally { pending.value = false }
}
function removeArchive() {
  if (blocked.value || !archive.value || deleting.value !== archive.value.id.slice(0, 8)) return
  return dispatch(async () => { await api.DatabaseBackupDelete(archiveId.value); clearDetail() })
}
</script>

<template>
  <section class="backup">
    <header class="row">
      <el-button v-for="m in modes" :key="m.key" :disabled="pending" :aria-pressed="mode === m.key"
        @click="switchMode(m.key)"><component :is="m.icon" :size="14" />{{ m.title }}</el-button>
      <el-button class="end" :disabled="pending" aria-label="刷新任务" @click="refresh"><RefreshCw :size="13" />刷新</el-button>
    </header>
    <p v-if="error || readError || state?.problem" role="alert">{{ error || readError || state?.problem }}</p>
    <p v-if="!state && !readError" role="status">读取本机记录…</p>
    <section v-if="active" class="box current" role="status">
      <div class="row">
        <strong>{{ summary(active) }}</strong>
        <span>{{ active.phase }} {{ active.table }}</span>
        <el-button class="end" type="danger" plain :disabled="pending || cancelling === active.id" @click="cancel(active.id)">
          {{ cancelling === active.id ? '取消中…' : '取消任务' }}
        </el-button>
      </div>
      <el-progress :percentage="active.total ? Math.min(100, 100 * active.tables / active.total) : 50"
        :aria-valuetext="active.total ? undefined : '处理中'" :indeterminate="!active.total" :show-text="false" aria-label="备份任务进度" />
      <small>{{ active.tables }} / {{ active.total || '…' }} 表 · {{ active.rows.toLocaleString() }} 行 · {{ size(active.bytes) }} ·
        {{ active.action === 'restore' ? '取消后请核对提交状态，MySQL 已创建的表可能保留。' : '关闭面板后任务仍在本机运行。' }}</small>
    </section>

    <template v-if="mode !== 'history'">
      <div class="setup">
        <section class="box form">
          <div class="row">
            <label class="grow">源连接
              <el-select aria-label="源连接" v-model="sourceId" :disabled="pending">
                <el-option value="" label="选择 MySQL 或 PostgreSQL" />
                <el-option v-for="p in supported" :key="p.id" :value="p.id" :label="caption(p)" />
              </el-select>
            </label>
            <label>{{ isPg(source) ? '模式' : '数据库' }}
              <el-input aria-label="源范围" v-model="scope" :disabled="pending || !source" />
            </label>
          </div>
          <label>指定表（可选）
            <el-input type="textarea" aria-label="指定表" :rows="4" :disabled="pending || !source" v-model="names"
              placeholder="每行一个原始表名，不含库名或引号。留空备份范围内全部可见的普通表。" />
          </label>
          <p v-if="source && scope.trim() && !valid" role="alert">请移除重复表名，最多 500 张表。</p>
          <div v-if="mode === 'schedule'" class="row">
            <label>本机每日时间<el-input type="time" aria-label="本机每日时间" v-model="at" :disabled="pending" /></label>
            <label>保留份数<el-input type="number" class="number-field" aria-label="保留份数" :min="1" :max="30" v-model.number="keep" :disabled="pending" /></label>
          </div>
          <div class="row">
            <small>{{ tables.length ? '指定 ' + tables.length + ' 张表' : '全部可见普通表' }}</small>
            <el-button v-if="mode === 'backup'" type="primary" class="end" :disabled="blocked || !valid" @click="start('backup')">开始备份</el-button>
            <el-button v-else type="primary" class="end"
              :disabled="blocked || !valid || !at || !Number.isInteger(keep) || keep < 1 || keep > 30" @click="addSchedule">创建每日计划</el-button>
          </div>
        </section>
        <aside class="box form">
          <strong class="row"><ShieldCheck :size="16" />独立只读快照</strong>
          <p v-if="!supported.length">请先保存 MySQL 或 PostgreSQL 连接。已有备份可在记录中离线校验。</p>
          <p>仅包含表结构和数据。MySQL 限 InnoDB。请选齐外键父表，避开结构变更。分区、循环外键或字段截断会终止任务。</p>
          <p>不含视图、触发器、例程、权限及独立序列。恢复要求同引擎、同构空表，可在预检时申请创建支持的缺失表。</p>
          <p v-if="mode === 'schedule'">应用运行期间按本机时间执行，关闭后不补跑。每次成功后仅清理本计划的超额备份。移除计划保留已有文件。</p>
          <p v-else>本机或 Agent 均需支持快照的新版数据库服务。一次只运行一个任务，最长 6 小时。</p>
        </aside>
      </div>
      <template v-if="mode === 'schedule'">
        <div v-for="plan in schedules" :key="plan.id" class="row box">
          <div class="grow"><strong>{{ plan.name }} / {{ plan.scope }}</strong>
            <p>{{ plan.tables?.join('、') || '全部可见普通表' }}</p>
          </div>
          <span>每日 {{ plan.at }} · 保留 {{ plan.keep }} 份<br /><small>下次 {{ date(plan.next) }}</small></span>
          <template v-if="removing === plan.id">
            <el-button type="danger" plain :disabled="pending" @click="dispatch(() => api.DatabaseBackupScheduleRemove(plan.id))">确认移除计划</el-button>
            <el-button @click="removing = ''">返回</el-button>
          </template>
          <el-button v-else :disabled="pending" @click="removing = plan.id">移除计划</el-button>
        </div>
        <p v-if="!schedules.length">尚无每日计划。</p>
      </template>
    </template>

    <template v-else>
      <section v-if="detail === 'import' || detail === 'export' && archive" class="box form">
        <div class="row">
          <strong>{{ actions[detail] }}</strong>
          <span v-if="archive">{{ summary(archive) }} · {{ date(archive.started) }} · {{ archive.rows.toLocaleString() }} 行</span>
          <el-button class="end" :disabled="pending" @click="clearDetail">收起</el-button>
        </div>
        <p v-if="detail === 'export'">另存为加密的 .wsbp 文件（最多 16 GiB），包含支持的表结构和数据，不含连接配置、工作区密钥或原始 DDL。不会覆盖已有文件。</p>
        <p v-else>只选择可信的 .wsbp 文件。导入将离线校验并加密保存为本机新备份，不连接数据库，不修改现有备份和计划。</p>
        <p class="warning">便携备份只支持已建好的同引擎同构空表。序列和自增值按目标状态与实际数据处理，不保留源端计数器。</p>
        <div class="row">
          <label class="grow">独立口令
            <el-input type="password" aria-label="便携备份口令" autocomplete="new-password" spellcheck="false" v-model="password"
              :disabled="blocked" />
          </label>
          <label v-if="detail === 'export'" class="grow">再次输入
            <el-input type="password" aria-label="再次输入口令" autocomplete="new-password" spellcheck="false" v-model="repeat"
              :disabled="blocked" />
          </label>
          <el-button type="primary" :disabled="!portableReady" @click="transfer">
            {{ detail === 'export' ? '选择位置并导出' : '选择文件并导入' }}
          </el-button>
        </div>
        <small>使用 16 至 256 个可见字符，包含大写、小写、数字、其他文字和符号中的至少三类，且至少有 8 个不同字符。请勿复用数据库密码。口令无法找回，务必另行保管。</small>
        <p v-if="detail === 'export' && repeat && repeat !== password" role="alert">两次输入的口令不一致。</p>
      </section>
      <section v-else-if="archive && detail" class="box form">
        <div class="row">
          <strong>{{ detail === 'delete' ? '删除本机备份' : detail === 'restore' ? '恢复到空表' : '源表定义' }}</strong>
          <span>{{ summary(archive) }} · {{ date(archive.started) }} · {{ archive.rows.toLocaleString() }} 行</span>
          <el-button class="end" :disabled="pending" @click="clearDetail">收起</el-button>
        </div>
        <small>{{ archive.id }}.wsbak · SHA-256 {{ archive.sha256 }}</small>
        <template v-if="detail === 'definition'">
          <div v-if="definition" class="row">
            <el-select-v2 filterable :options="tableOptions" aria-label="查看备份表" :disabled="pending" :model-value="index" @change="loadDefinition" />
            <small>{{ archive.action === 'import' ? '由结构信息重建的定义' : '原始定义' }}仅供参考，系统不会执行。此处只验证结构块。</small>
          </div>
          <pre v-if="definition">{{ definition.ddl || '没有可显示的定义' }}</pre>
        </template>
        <div v-else-if="detail === 'delete'" class="row">
          <label class="danger">永久删除此文件，输入 {{ archive.id.slice(0, 8) }} 确认
            <el-input aria-label="删除确认" autocomplete="off" v-model="deleting" :disabled="pending" />
          </label>
          <el-button type="danger" plain :disabled="blocked || deleting !== archive.id.slice(0,8)" @click="removeArchive">永久删除</el-button>
        </div>
        <template v-else>
          <div class="row">
            <label class="grow">目标连接
              <el-select aria-label="目标连接" :disabled="blocked" v-model="targetId">
                <el-option value="" label="选择同引擎可写连接" />
                <el-option v-for="p in targets" :key="p.id" :value="p.id" :label="caption(p)" />
              </el-select>
            </label>
            <label>{{ archive.engine === 'postgresql' ? '目标模式' : '目标数据库' }}
              <el-input aria-label="目标范围" :disabled="blocked || !target" v-model="destination" />
            </label>
            <el-checkbox aria-label="创建缺失表" :disabled="blocked || !target || archive.action === 'import'" v-model="createMissing">允许创建缺失表</el-checkbox>
            <el-button :disabled="blocked || !target || !destination.trim()" @click="start('preview')">只读预检</el-button>
          </div>
          <p v-if="archive.action === 'import'" class="warning">便携备份只允许恢复到已有的同构空表，请先核对来源及目标表定义。</p>
          <p v-if="!targets.length">没有可用的同引擎可写连接。只读连接不能恢复。</p>
          <p v-else-if="!review">预检会完整校验文件和目标结构。已有数据的表禁止覆盖或追加。</p>
          <template v-if="review && target">
            <strong :class="{ danger: review.production || target.production }">
              {{ review.production || target.production ? '生产环境 · ' : '' }}{{ caption(target) }} · {{ target.host }}:{{ target.port }} / {{ review.database }}
              {{ isPg(target) ? '/ ' + review.scope : '' }} · {{ review.rows.toLocaleString() }} 行 · {{ review.tables?.length || 0 }} 张表
            </strong>
            <p>{{ review.tables?.join('、') }}</p>
            <p class="warning">{{ review.warning }}</p>
            <pre v-if="review.ddl?.length" aria-label="待执行建表语句">{{ review.ddl.join(';\n\n') }}</pre>
            <p v-if="expired" role="alert">预检已过期，请重新预检。</p>
            <div v-else class="row">
              <label class="grow">请输入「{{ review.confirmation }}」确认，预检有效至 {{ date(review.expires) }}
                <el-input aria-label="恢复确认" autocomplete="off" :disabled="blocked" v-model="challenge" />
              </label>
              <el-button type="danger" :disabled="!ready" @click="start('restore')">确认恢复</el-button>
            </div>
          </template>
        </template>
      </section>
      <div class="row">
        <el-button :disabled="blocked" @click="openImport">导入便携备份</el-button>
        <el-checkbox aria-label="仅显示保留的备份" v-model="onlyArchives" @change="page = 0">仅显示保留的备份</el-checkbox>
        <small class="end">{{ history.length }} 条 · {{ page+1 }} / {{ lastPage+1 }}</small>
        <el-button :disabled="!page" @click="page--">上一页</el-button>
        <el-button :disabled="page >= lastPage" @click="page++">下一页</el-button>
      </div>
      <p v-if="!history.length" class="empty">暂无记录。完成备份后，可以在这里查看结构、校验文件或预检恢复。</p>
      <article v-for="item in visible" :key="item.id" class="row record">
        <div class="grow">
          <div class="row">
            <strong>{{ summary(item) }}</strong>
            <span :class="item.status === 'success' ? 'ok' : item.status === 'running' ? '' : 'danger'">{{ statuses[item.status] || item.status }}</span>
            <small>{{ date(item.started) }} · {{ item.total }} 表 · {{ item.rows.toLocaleString() }} 行 · {{ size(item.bytes) }}
              <template v-if="item.finished"> · {{ ((item.finished - item.started) / 1000).toFixed(1) }} 秒</template>
            </small>
          </div>
          <p>{{ item.message || item.phase }}<small v-if="['backup','import'].includes(item.action) && item.status === 'success' && !item.available"> · 文件已移除</small></p>
        </div>
        <template v-if="item.available">
          <el-button :disabled="blocked || item.status !== 'success'" @click="show(item, 'definition')">查看定义</el-button>
          <el-button :disabled="blocked" @click="start('verify',item)">校验</el-button>
          <el-button :disabled="blocked || item.status !== 'success'" @click="show(item, 'export')">导出便携备份</el-button>
          <el-button :disabled="blocked || item.status !== 'success'" @click="show(item, 'restore')">恢复</el-button>
          <el-button type="danger" plain :disabled="blocked" @click="show(item, 'delete')">删除</el-button>
        </template>
      </article>
    </template>
    <small v-if="state" class="path">本机备份保存在 {{ state.directory }}，依赖原工作区记录及金库。跨机恢复请提前在「记录与恢复」导出独立口令加密的便携备份。</small>
  </section>
</template>

<style scoped>
.backup, .form { display: flex; flex-direction: column; gap: 12px; min-width: 0; }
.backup { font-size: 13px; line-height: 1.55; overflow-wrap: anywhere; }
.setup { display: grid; grid-template-columns: minmax(0, 1.4fr) minmax(0, 1fr); gap: 12px; }
.box { border: 1px solid var(--line); border-radius: 9px; padding: 14px; }
.row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.grow { flex: 1 1 215px; min-width: 0; }
.end { margin-left: auto; }
p { margin: 0; }
aside, .current { background: #f8f9fc; }
aside p, article p, small, .empty { color: var(--muted); }
small { font-size: 12px; }
.path { padding-top: 6px; }
.empty { text-align: center; padding: 30px 8px; }
.record { border-top: 1px solid var(--line); padding-top: 10px; }
label:not(.ep-checkbox) { display: flex; flex-direction: column; gap: 5px; }
.row > .ep-select { width: min(260px, 100%); }
.row > .ep-input { flex: 1 1 160px; }
.number-field { width: 92px; }
button[aria-pressed=true] { color: var(--accent-dark); background: #f0effd; border-color: #d9d5f7; }
.ok { color: #2e7865; }
.warning { color: #995613; }
[role=alert], .danger { color: var(--danger, #b53640); }
.ep-progress { margin-top: 8px; }
pre { overflow: auto; max-height: 220px; padding: 10px; margin: 0; border-radius: 6px; background: #f5f6fa; font-size: 12px; white-space: pre-wrap; }
@media (max-width: 780px) { .setup { grid-template-columns: 100%; } }
</style>
