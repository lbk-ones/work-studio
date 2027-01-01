<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { Boxes, ChevronLeft, ChevronRight, CircleAlert, Database, FileSearch, Info, LoaderCircle, LockKeyhole, Play, RefreshCw, Search, Square, Unplug } from 'lucide-vue-next'
import { db, type Profile, type Request, type Response } from './api'
import { profileEngine } from './engineTemplate'
import { errorText } from '../studio'
import Modal from '../components/Modal.vue'

const props = withDefaults(defineProps<{
  profile: Profile
  connection: Response
  active?: boolean
  expired?: boolean
  reconnecting?: boolean
}>(), { active: true })
const emit = defineEmits<{ busy: [value: boolean]; disconnect: []; reconnect: [] }>()
const milvus = computed(() => profileEngine(props.profile) === 'milvus')
const scope = computed(() => milvus.value ? props.profile.database || 'default' : '')
const disabled = computed(() => !props.active || props.expired || props.reconnecting || !props.connection?.sessionId || !props.connection.readOnly)
const entity = computed(() => milvus.value ? '实体' : '点')
const listSize = 50, pageSize = 25, milvusWindow = 16_383
const tabs = [
  { id: 'schema', title: '结构与索引' }, { id: 'browse', title: '浏览' }, { id: 'search', title: '相似检索' },
] as const
type Mode = typeof tabs[number]['id']
type Operation = 'collections' | 'describe' | 'browse' | 'detail' | 'search' | 'index'
type Task = { id: string; stop?: Promise<void> }
type Popup = { id: string; index: boolean; data: Response }
const kinds: Record<string, string> = { dense: '稠密向量', sparse: '稀疏向量', multi: '多向量', vector: '向量', scalar: '标量', primary: '主键', payload: '负载索引' }
const mode = ref<Mode>('schema')
const collections = shallowRef<Response>()
const listPage = ref(0)
const needle = ref(''), applied = ref('')
const selected = ref('')
const schema = shallowRef<Response>()
const records = shallowRef<Response>()
const detail = shallowRef<Popup>()
const page = ref(0)
const filter = ref('')
const input = ref('')
const top = ref(10)
const fieldIndex = ref(0)
const pending = ref<Operation>()
const stopping = ref(false)
const error = ref('')
let task: Task | undefined
let disposed = false
let cursors: string[] = ['']
const activeField = computed(() => vectors.value[fieldIndex.value])
const vectors = computed(() => (schema.value?.rows ?? []).filter(row => row[0] === 'dense').map(row => ({
  name: row[1] || '', dim: Number(row[3]), metric: row[4] || '',
})))
const hint = computed(() => {
  const metric = activeField.value?.metric.toUpperCase()
  if (metric === 'COSINE' || metric === 'DOT' || metric === 'IP') return '分数越高越相似'
  if (metric === 'EUCLID' || metric === 'L2' || metric === 'MANHATTAN') return '距离越小越相似'
  return '保留服务端返回的分数与排序'
})
const filterExample = computed(() => milvus.value ? 'tag == "alpha"' : '{"must":[{"key":"tag","match":{"value":"alpha"}}]}')
const visible = computed(() => {
  const rows = records.value?.rows ?? []
  return mode.value === 'search' ? rows.slice(page.value * pageSize, (page.value + 1) * pageSize) : rows
})
const more = computed(() => mode.value === 'search'
  ? (page.value + 1) * pageSize < (records.value?.rows.length ?? 0)
  : records.value?.more && (milvus.value ? (page.value + 1) * pageSize < milvusWindow : !!cursors[page.value + 1]))

function cancel() {
  const old = task
  if (!old || old.stop) return
  stopping.value = true
  old.stop = db.cancel(old.id).catch(reason => {
    if (task === old) error.value = '取消失败 · ' + errorText(reason)
  })
}
function retire() {
  if (!task) return
  cancel()
  task = undefined
  pending.value = undefined
  stopping.value = false
  emit('busy', false)
}

// Only the operation name is sent in SQL. A vector and its filter remain
// transient request parameters, never query history or recovery drafts.
async function call(op: Operation, options: Omit<Request, 'action' | 'sql' | 'params'>, args?: object | string) {
  if (task || disabled.value || disposed) return
  const current: Task = { id: props.connection.sessionId }
  task = current
  pending.value = op
  error.value = ''
  emit('busy', true)
  try {
    const data = await db.run(current.id, {
      action: 'nativeRead', sql: op, ...options,
      ...(args ? { params: [typeof args === 'string' ? args : JSON.stringify(args)] } : {}),
    })
    if (task === current && !current.stop && !disabled.value) return data
  } catch (reason) {
    if (task === current && !current.stop) error.value = errorText(reason)
  } finally {
    if (current.stop) await current.stop
    if (task === current) {
      if (current.stop && !error.value) error.value = '读取已取消'
      pending.value = undefined
      stopping.value = false
      task = undefined
      emit('busy', false)
    }
  }
}

async function list(index = 0) {
  if (index < 0 || task) return
  const search = needle.value.trim()
  const data = await call('collections', { limit: listSize, offset: listSize * index, search })
  if (!data) return
  applied.value = search
  listPage.value = index
  collections.value = data
}

function clearRecords() {
  records.value = detail.value = undefined
  page.value = 0
  cursors = ['']
}

async function choose(name: string) {
  if (!name || task || disabled.value) return
  selected.value = name
  mode.value = 'schema'
  schema.value = undefined
  filter.value = input.value = ''
  fieldIndex.value = 0
  clearRecords()
  const data = await call('describe', { table: name, limit: 512 })
  if (data) schema.value = data
}

function tab(next: Mode) {
  if (pending.value || next === mode.value || !schema.value) return
  mode.value = next
  error.value = ''
  clearRecords()
  if (next === 'browse') void run()
}
function criteriaChanged() {
  if (pending.value) return
  clearRecords()
  error.value = ''
}
watch(fieldIndex, () => { input.value = ''; criteriaChanged() })
watch([input, filter, top], criteriaChanged)

function queryVector(where: string) {
  const field = activeField.value
  if (!field || field.dim < 1 || field.dim > 32768) throw new Error('请选择 1 至 32768 维的稠密向量字段')
  if (!Number.isInteger(top.value) || top.value < 1 || top.value > 100) throw new Error('Top K 应为 1 到 100 的整数')
  const raw = input.value.trim()
  let vector: unknown
  try { vector = JSON.parse(raw) } catch { throw new Error('请输入 JSON 数字数组') }
  if (!Array.isArray(vector) || vector.length !== field.dim) throw new Error('向量维数不匹配，需要 ' + field.dim + ' 维')
  if (!vector.every(x => typeof x === 'number' && Number.isFinite(Math.fround(x))))
    throw new Error('每一维都需要有效的单精度数值')
  // Only a verified, flat numeric array reaches this point. JSON.parse
  // can turn nonzero coefficients into zero before Math.fround runs.
  const tokens = raw.slice(1, -1).split(',')
  if (vector.some((x, i) => Math.fround(x) === 0 && !/^\s*-?0(?:\.0+)?(?:[eE][+-]?\d+)?\s*$/.test(tokens[i])))
    throw new Error('每一维都需要有效的单精度数值，非零值不能舍入为 0')
  if (field.metric.toUpperCase() === 'COSINE' && vector.every(x => x === 0)) throw new Error('余弦相似度需要非零向量')
  // Re-serializing the numbers would change -0 to 0. Escape all other
  // arguments normally, retaining just the validated numeric array.
  const args = JSON.stringify({ field: field.name, metric: field.metric, filter: where || undefined })
  return args.slice(0, -1) + ',"vector":' + raw + '}'
}

async function run(index = 0) {
  if (task || disabled.value || !selected.value || !schema.value || mode.value === 'schema' || index < 0) return
  const search = mode.value === 'search'
  let args: Record<string, unknown> | string = {}
  const where = filter.value.trim()
  if (where) {
    if (!milvus.value) {
      try {
        const value = JSON.parse(where)
        if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error()
      } catch { error.value = 'Qdrant 过滤条件需要 JSON 对象'; return }
    }
    // Keep the original text to preserve numeric metadata and point IDs.
    args.filter = where
  }
  if (search) {
    try { args = queryVector(where) }
    catch (reason) { error.value = errorText(reason); return }
  } else if (!milvus.value && index) {
    if (!cursors[index]) return
    args.after = cursors[index]
  }
  const offset = !search && milvus.value ? index * pageSize : 0
  const data = await call(search ? 'search' : 'browse', {
    table: selected.value, limit: search ? top.value : Math.min(pageSize, milvusWindow - offset), offset,
  }, args)
  if (!data) return
  records.value = data
  page.value = index
  cursors.length = index + 1
  if (!search && !milvus.value && data.more) {
    const next = data.objects?.find(o => o.type === 'NEXT_POINT')?.name
    if (!next || cursors[index] === next) error.value = '未收到有效的下一页标识，请刷新'
    else cursors.push(next)
  }
}

function step(delta: number) {
  if (pending.value || delta > 0 && !more.value || page.value + delta < 0) return
  if (mode.value === 'search') page.value += delta
  else void run(page.value + delta)
}
async function show(id: string, index = false) {
  if (!id || task || disabled.value) return
  const data = await call(index ? 'index' : 'detail', { table: selected.value, limit: 1 }, { id })
  if (data) detail.value = { id, index, data }
}

watch(() => [props.connection?.sessionId, props.profile.id, !!props.expired, props.connection?.readOnly] as const, () => {
  retire()
  mode.value = 'schema'
  schema.value = collections.value = undefined
  needle.value = applied.value = selected.value = input.value = filter.value = error.value = ''
  listPage.value = fieldIndex.value = 0
  clearRecords()
  if (!disabled.value) void list()
}, { immediate: true })
watch(disabled, value => {
  if (value) { detail.value = undefined; cancel() }
  else if (!collections.value && !task) void list()
})
onBeforeUnmount(() => { disposed = true; retire() })
</script>

<template>
  <section class="vector-workspace">
    <header class="bar">
      <Database :size="15" />
      <strong class="truncate">{{ connection.product }}{{ scope ? ' · ' + scope : '' }}</strong>
      <small v-if="profile.production" class="prod">生产</small>
      <small class="readonly"><LockKeyhole :size="11" />只读</small>
      <span class="spacer"></span>
      <el-button v-if="pending" text class="db-btn" :disabled="stopping" @click="cancel">
        <LoaderCircle class="db-spin" :size="13" />{{ stopping ? '取消中' : '取消读取' }}<Square :size="10" />
      </el-button>
      <el-button v-if="expired" text class="db-btn" :disabled="reconnecting" @click="emit('reconnect')">重新连接</el-button>
      <el-button text class="db-btn" :disabled="!!pending || reconnecting" @click="emit('disconnect')"><Unplug :size="13" />断开</el-button>
    </header>
    <div v-if="disabled" class="empty" role="status">
      {{ expired ? '连接已失效，请重新连接' : reconnecting ? '正在重新连接…' : !connection.readOnly ? '向量工作区仅接受只读连接' : '会话已暂停' }}
    </div>
    <div v-else class="split">
      <aside>
        <div class="bar">
          <strong>集合</strong>
          <span class="spacer"></span>
          <el-button text class="db-btn" aria-label="刷新集合列表" title="刷新集合列表" :disabled="!!pending" @click="list()"><RefreshCw :size="13" /></el-button>
        </div>
        <div class="collection-search">
          <el-input :prefix-icon="Search" v-model="needle" :disabled="!!pending" maxlength="255"
            aria-label="按名称筛选集合" placeholder="搜索集合" @keydown.enter="list()" />
          <el-button text class="db-btn" :disabled="!!pending" @click="list()">查询</el-button>
        </div>
        <div class="collection-list">
          <button v-for="row in collections?.rows" :key="row[0] || ''" class="db-btn collection" :title="row[0] || ''"
            :aria-pressed="row[0] === selected" :aria-label="'选择集合 ' + row[0]" :disabled="!!pending" @click="choose(row[0] || '')">
            <Boxes :size="14" /><span class="truncate">{{ row[0] }}</span>
          </button>
          <p v-if="!collections?.rows.length" class="tip">{{ pending === 'collections' ? '读取集合中…' : collections ? '没有匹配的集合' : '请刷新集合列表' }}</p>
        </div>
        <footer v-if="collections && (listPage || collections.more)">
          <el-button text class="db-btn" aria-label="上一页集合"
            :disabled="!!pending || listPage === 0 || needle.trim() !== applied" @click="list(listPage - 1)"><ChevronLeft :size="14" /></el-button>
          <small>第 {{ listPage + 1 }} 页</small>
          <el-button text class="db-btn" aria-label="下一页集合"
            :disabled="!!pending || !collections.more || needle.trim() !== applied" @click="list(listPage + 1)"><ChevronRight :size="14" /></el-button>
        </footer>
      </aside>

      <div class="main" :aria-busy="!!pending">
        <div v-if="error" class="inline-error" role="alert"><CircleAlert :size="14" />{{ error }}</div>
        <div v-if="!selected" class="empty">
          <FileSearch :size="28" />
          <b>选择一个集合</b>
          <p>查看字段和索引，浏览{{ entity }}或输入稠密向量查找相似记录。</p>
        </div>
        <template v-else>
          <header class="bar">
            <strong class="truncate" :title="selected">{{ selected }}</strong>
            <span class="spacer"></span>
            <el-button text class="db-btn" :disabled="!!pending" title="重新读取集合结构并清空查询输入" @click="choose(selected)">
              <RefreshCw :size="13" />刷新结构
            </el-button>
          </header>
          <nav class="bar" aria-label="集合视图">
            <el-button v-for="item in tabs" :key="item.id" text class="db-btn"
              :disabled="!!pending || !schema" :aria-pressed="mode === item.id" @click="tab(item.id)">{{ item.title }}</el-button>
          </nav>
          <p v-if="pending === 'describe'" class="tip">正在读取集合结构…</p>
          <template v-if="schema && mode === 'schema'">
            <div v-if="schema.message" class="hint"><Info :size="14" />{{ schema.message }}</div>
            <div v-if="schema.rows.length" class="grid" tabindex="0" aria-label="字段和索引">
              <table>
                <thead><tr><th v-for="col in schema.columns" :key="col.name">{{ col.name }}</th></tr></thead>
                <tbody>
                  <tr v-for="(row, i) in schema.rows" :key="i">
                    <td v-for="(cell,j) in row" :key="j" :title="cell || ''">
                      <template v-if="j === 0">{{ kinds[cell || ''] || cell }}</template>
                      <template v-else-if="j === 1 && !cell">默认向量</template>
                      <button v-else-if="j === 5 && milvus && cell" class="link" :disabled="!!pending" :aria-label="'查看索引 ' + cell" @click="show(cell, true)">{{ cell }}</button>
                      <template v-else>{{ cell || '—' }}</template>
                    </td>
                  </tr>
                </tbody>
              </table>
            </div>
            <div v-else class="empty">没有可显示的字段或索引</div>
          </template>

          <template v-if="schema && mode !== 'schema'">
            <div v-if="mode === 'search' && !vectors.length" class="empty">此集合没有可检索的稠密向量字段</div>
            <template v-else>
              <div class="criteria">
                <template v-if="mode === 'search'">
                  <div class="inputs">
                    <label>向量字段
                      <el-select v-model="fieldIndex" aria-label="向量字段" :disabled="!!pending">
                        <el-option v-for="(field, i) in vectors" :key="i" :value="i" :label="`${field.name || '默认向量'} · ${field.dim} 维 · ${field.metric || '未声明度量'}`" />
                      </el-select>
                    </label>
                    <label>Top K<el-input type="number" class="number-field" v-model.number="top" :min="1" :max="100"
                      aria-label="Top K" :disabled="!!pending" /></label>
                    <small>{{ hint }}</small>
                  </div>
                  <label class="area">查询向量
                    <el-input type="textarea" v-model="input" aria-label="查询向量" :disabled="!!pending" :rows="2" maxlength="1048576"
                      autocomplete="off" spellcheck="false" :placeholder="'输入 ' + activeField?.dim + ' 维 JSON 数字数组'" />
                  </label>
                </template>
                <label class="area">过滤条件
                  <el-input type="textarea" v-model="filter" aria-label="过滤条件" :disabled="!!pending" :placeholder="'可选，例如 ' + filterExample"
                    autocomplete="off" spellcheck="false" maxlength="8192" :rows="2" />
                </label>
                <div class="inputs">
                  <small>{{ milvus ? 'Milvus 布尔表达式' : 'Qdrant Filter JSON' }}</small>
                  <span class="spacer"></span>
                  <el-button v-if="filter || input" text class="db-btn" :disabled="!!pending" @click="filter = input = ''">清空输入</el-button>
                  <el-button type="primary" :disabled="!!pending" @click="run()">
                    <Play :size="13" />{{ mode === 'search' ? '执行检索' : '查询' + entity }}
                  </el-button>
                </div>
              </div>
              <div v-if="records && (records.message || records.truncated)" class="hint">
                <Info :size="14" />{{ records.message }}{{ records.truncated ? ' · 结果已截断' : '' }}
              </div>
              <div v-if="!visible.length" class="empty">
                <template v-if="pending">正在读取…</template>
                <template v-else-if="records">没有匹配的记录</template>
                <template v-else>{{ mode === 'search' ? '输入查询向量后执行检索' : '执行查询以查看记录' }}</template>
              </div>
              <div v-else class="grid" tabindex="0" aria-label="向量结果">
                <table>
                  <thead><tr><th>{{ entity }} ID</th><th v-if="mode === 'search'">分数{{ activeField?.metric ? ' · ' + activeField.metric : '' }}</th><th>元数据</th></tr></thead>
                  <tbody>
                    <tr v-for="(row, i) in visible" :key="i">
                      <td><button class="link" :aria-label="'查看详情 ' + row[0]" :disabled="!!pending" :title="row[0] || ''" @click="show(row[0] || '')">{{ row[0] }}</button></td>
                      <td v-if="mode === 'search'">{{ row[1] ?? '—' }}</td>
                      <td><code>{{ row[2] }}</code></td>
                    </tr>
                  </tbody>
                </table>
              </div>
              <footer v-if="records">
                <small>{{ visible.length }} 条 · {{ records.elapsedMs }} ms</small><span class="spacer"></span>
                <el-button text class="db-btn" aria-label="上一页记录" :disabled="!!pending || !page" @click="step(-1)"><ChevronLeft :size="14" /></el-button>
                <small>第 {{ page + 1 }} 页</small>
                <el-button text class="db-btn" aria-label="下一页记录" :disabled="!!pending || !more" @click="step(1)"><ChevronRight :size="14" /></el-button>
              </footer>
            </template>
          </template>
        </template>
      </div>
    </div>
    <Modal v-if="detail && active && !expired" wide :title="detail.index ? '索引详情' : entity + '详情'" @close="detail = undefined">
      <p class="detail-name">{{ selected }} · {{ detail.id }}</p>
      <p v-if="!detail.data.rows.length" class="tip">记录不存在或不可见</p>
      <dl v-else-if="detail.index" class="index-info">
        <template v-for="(col, i) in detail.data.columns" :key="col.name">
          <dt>{{ col.name }}</dt><dd>{{ detail.data.rows[0][i] || '—' }}</dd>
        </template>
      </dl>
      <pre v-else class="metadata">{{ detail.data.rows[0][2] }}</pre>
    </Modal>
  </section>
</template>

<style scoped>
.vector-workspace, .split, .main, aside { min-width: 0; min-height: 0; }
.vector-workspace, .main, aside { display: flex; flex-direction: column; background: var(--surface); }
.vector-workspace { flex: 1; height: 100%; overflow: hidden; font-size: 12px; }
.split { display: grid; grid-template-columns: clamp(170px, 19%, 255px) minmax(0, 1fr); flex: 1; }
aside { border-right: 1px solid var(--line); }
.bar, footer, .inputs, .hint, .readonly, label, .link { display: flex; align-items: center; gap: 8px; min-width: 0; }
.bar, footer, .hint, .inline-error { flex: none; padding: 7px 12px; }
.vector-workspace > .bar, nav.bar { border-bottom: 1px solid var(--line); }
.vector-workspace > .bar { background: var(--canvas); padding-block: 4px; }
.main > header { padding-bottom: 0; }
.bar strong { font-size: 13px; }
small { font-size: 12px; }
.spacer { flex: 1; }
.prod { color: var(--ep-color-danger-dark-2, #a23636); }
.readonly { gap: 3px; color: var(--accent-dark); white-space: nowrap; }
.collection-search { display: flex; align-items: center; margin: 0 10px 8px; flex: none; gap: 4px; }
.collection-list, .grid { min-height: 0; overflow: auto; }
.collection-list { flex: 1; padding: 2px 6px 10px; }
.collection-list .collection { justify-content: flex-start; width: 100%; gap: 8px; height: 29px; }
.collection-list svg, .hint svg { flex: none; }
.db-btn[aria-pressed=true] { background: color-mix(in srgb, var(--accent) 10%, var(--surface)); color: var(--accent-dark); font-weight: 650; }
.main { overflow: auto; }
.main > .inline-error { margin: 9px 12px; max-height: 90px; overflow: auto; }
.empty { flex: 1; display: grid; align-content: center; justify-items: center; gap: 10px; min-height: 68px; color: var(--muted); text-align: center; padding: 15px; }
.empty b { color: var(--text); font-size: 15px; }
.empty svg { color: var(--accent); }
.tip, .hint { color: var(--muted); line-height: 1.6; overflow-wrap: anywhere; }
.tip { padding: 8px 12px; }
.hint { margin: 8px 12px; padding: 7px 9px; background: var(--canvas); border-radius: 6px; }
.criteria { display: grid; gap: 9px; flex: none; padding: 12px; }
.inputs { flex-wrap: wrap; gap: 8px 14px; }
label { font-weight: 550; }
.ep-select { width: min(320px, 45vw); }
.number-field { width: 67px; }
.ep-textarea { flex: 1; }
:deep(.ep-textarea__inner) { resize: vertical; font-family: "Cascadia Mono", Consolas, monospace; max-height: 25vh; min-height: 44px; line-height: 1.4; }
.area { align-items: baseline; }
.grid { flex: 1; min-height: 80px; outline-offset: -2px; }
table { width: 100%; text-align: left; border-spacing: 0; white-space: nowrap; font-variant-numeric: tabular-nums; user-select: text; }
th, td { padding: 9px 12px; border-bottom: 1px solid var(--line); max-width: 330px; overflow: hidden; text-overflow: ellipsis; }
td:last-child { max-width: min(50vw, 740px); }
th { position: sticky; top: 0; z-index: 1; background: var(--canvas); color: var(--muted); }
tbody tr:hover { background: var(--canvas); }
.link { display: block; max-width: 300px; border: 0; color: var(--accent-dark); background: none; padding: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: inherit; }
.link:hover { text-decoration: underline; }
footer { justify-content: space-between; padding-block: 5px; border-top: 1px solid var(--line); }
.detail-name { overflow-wrap: anywhere; font-weight: 650; }
.metadata, .index-info { margin: 12px 0 0; padding: 14px; border: 1px solid var(--line); background: var(--canvas); border-radius: 6px; max-height: 56vh; overflow: auto; font-size: 13px; line-height: 1.6; white-space: pre-wrap; overflow-wrap: anywhere; user-select: text; }
.index-info { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 8px 20px; }
dt { color: var(--muted); }
dd { margin: 0; }
@media (max-width: 800px) {
  .split { grid-template-columns: 155px minmax(0, 1fr); }
  .bar, .inputs { gap: 5px; }
  .bar, .criteria { padding-inline: 7px; }
}
</style>
