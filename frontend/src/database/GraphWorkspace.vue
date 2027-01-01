<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { ArrowLeft, Cable, ChevronLeft, ChevronRight, CircleAlert, Database, GitFork, Grid2X2, KeyRound, LoaderCircle, LockKeyhole, Network, Play, RefreshCw, Search, Square, Tags, Unplug, Waypoints } from 'lucide-vue-next'
import { errorText } from '../studio'
import { db, type Cell, type Profile, type Request, type Response } from './api'
import { graphData, graphName, type GraphData, type GraphItem } from './graph'
import GraphCanvas from './GraphCanvas.vue'

const props = defineProps<{ active: boolean; profile: Profile; connection: Response; expired?: boolean; reconnecting?: boolean }>()
const emit = defineEmits<{ busy: [value: boolean]; disconnect: []; reconnect: [] }>()
type CatalogKind = 'labels' | 'relationships'
type Action = 'nodes' | 'edges' | 'neighbors' | 'indexes' | 'constraints' | 'cypher'
type Query = { action: Action; title: string; table?: string; cypher?: string; offset: number; limit: number }
type Snapshot = GraphData & { query: Query; columns: string[]; source: Cell[][]; more: boolean; elapsed: number }
type Job = { id: string; cancel?: Promise<unknown> }
const usable = computed(() => props.active && !props.expired && !props.reconnecting && props.connection.sessionId && props.connection.readOnly && !props.connection.inTransaction)
const kinds = [{value:'labels',label:'节点标签',icon:Tags},{value:'relationships',label:'关系类型',icon:Cable}] as const
const initial = 'MATCH p = (a)-[r]->(b)\nRETURN p LIMIT 50'
const kind = ref<CatalogKind>('labels'), filter = ref(''), offset = ref(0)
const list = shallowRef<string[]>([]), more = ref(false), attempted = ref(false)
const text = ref(initial)
const snapshot = shallowRef<Snapshot>(), previous = shallowRef<Snapshot>()
const mode = ref<'graph' | 'rows'>('graph')
const pending = shallowRef<Job>(), stopping = ref(false)
const problem = ref('')
const pageSize = ref(25)
const selected = ref(0)
const limit = 50
let disposed = false
let search = ''
const catalogPage = computed(() => Math.floor(offset.value/limit)+1)
const stale = computed(() => snapshot.value?.query.action === 'cypher' && snapshot.value.query.cypher !== text.value)
const currentRow = computed(() => snapshot.value?.source[selected.value])
const disabled = computed(() => !usable.value || !!pending.value)
const shortCell = (s: string) => s.length <= 180 ? s : s.slice(0,179) + '…'
const canRun = computed(() => !!usable.value && !pending.value && !!text.value.trim() && text.value.length<=24576)
const columnNames: Record<string,string> = { name: '名称', state: '状态', type: '类型', labelsOrTypes: '标签或关系', properties: '属性', entityType: '实体' }
const resultColumns = computed(() => {
  const current = snapshot.value
  if (!current) return []
  return ['indexes','constraints'].includes(current.query.action) ? current.columns.map(n => columnNames[n] ?? n) : current.columns
})

function cancel() {
  const job = pending.value
  if (job && !job.cancel) {
    stopping.value=true
    job.cancel=db.cancel(job.id).catch(()=>{})
  }
}
async function request(req: Request, apply: (res: Response) => void) {
  if (!usable.value || pending.value || disposed) return
  const job: Job={id:props.connection.sessionId}
  problem.value=''
  pending.value=job
  emit('busy',true)
  try {
    const res=await db.run(job.id,req)
    if (disposed || job.cancel || !usable.value || props.connection.sessionId!==job.id) return
    if (res.sessionId!==job.id || !res.readOnly || res.inTransaction || res.lost || res.cursor || res.truncated ||
        res.rows.length > (req.limit ?? 100) || !res.columns.length || res.columns.length > 128)
      throw new Error('只读会话或结果不完整，请缩小查询范围或重新连接。')
    apply(res)
  } catch (error) {
    if (!disposed && !job.cancel && props.connection.sessionId===job.id) problem.value=errorText(error)
  } finally {
    if (job.cancel) await job.cancel
    if (pending.value===job) {
      pending.value=undefined
      stopping.value=false
      emit('busy',false)
    }
  }
}
function catalog(next: CatalogKind=kind.value, skip=0, keyword=filter.value.trim()) {
  if (!usable.value || pending.value) return
  attempted.value=true
  void request({action:'nativeRead',sql:next,search:keyword,limit,offset:skip,timeout:12},res=>{
    if (res.columns.length!==1 || res.rows.some(row=>row.length!==1)) throw new Error('图对象目录格式无效')
    const names=res.rows.map(row=>graphName(row[0]))
    list.value=names
    more.value=res.more
    kind.value=next
    offset.value=skip
    filter.value=search=keyword
  })
}
function show(next: Snapshot) {
  snapshot.value=next
  mode.value=next.scene.nodes.length?'graph':'rows'
  selected.value=0
}
function execute(query: Query) {
  if (!usable.value || pending.value) return
  const req: Request={action:'nativeRead',sql:query.action,limit:query.limit,offset:query.offset,timeout:12}
  if (query.table) req.table=query.table
  if (query.cypher) req.params=[query.cypher]
  void request(req,res=>{
    const data=graphData(res)
    if (query.action==='neighbors') {
      if (snapshot.value?.query.action!=='neighbors') previous.value=snapshot.value
    } else previous.value=undefined
    show({...data,query,source:res.rows,columns:res.columns.map(c=>c.name),more:res.more,elapsed:res.elapsedMs})
  })
}
function browse(action: Action,title: string,table?: string) {
  execute({action,title,table,offset:0,limit:pageSize.value})
}
function neighbors(item: GraphItem) {
  browse('neighbors',item.caption+' 的相邻节点',item.id)
}
function back() {
  if (previous.value && !pending.value) {
    problem.value=''
    show(previous.value)
    previous.value=undefined
  }
}
function run() {
  if (canRun.value) execute({action:'cypher',title:'Cypher 结果',cypher:text.value,offset:0,limit:pageSize.value})
}
function step(delta: number) {
  const s=snapshot.value
  if (!s || stale.value || (delta>0 && !s.more)) return
  const skip=s.query.offset + delta*s.query.limit
  if (skip>=0 && skip<=10000) execute({...s.query,offset:skip})
}

watch([()=>props.connection.sessionId,()=>props.expired,()=>props.connection.readOnly,()=>props.profile.id],()=>{
  cancel()
  attempted.value=false
  search=filter.value=''
  kind.value='labels'
  snapshot.value=previous.value=undefined
  list.value=[]
  problem.value=''
  offset.value=0
  more.value=false
},{flush:'sync'})
watch([usable,pending],([ready,task])=>{
  if (!ready) {
    if (!list.value.length && pending.value) attempted.value=false
    cancel()
  }
  else if (!task && !attempted.value && !problem.value && !disposed) catalog()
},{immediate:true})
onBeforeUnmount(()=>{disposed=true;cancel()})
</script>

<template>
  <section class="graph-workspace">
    <header class="bar">
      <Network :size="15" />
      <strong class="truncate">{{ connection.product || 'Neo4j' }} · {{ profile.database || 'neo4j' }}</strong>
      <span class="version truncate">{{ connection.version }}</span>
      <small v-if="profile.production" class="prod">生产</small>
      <span class="spacer"></span>
      <span class="readonly"><LockKeyhole :size="12" /> 只读</span>
      <el-button v-if="pending" text class="db-btn" :disabled="stopping" @click="cancel"><Square :size="12" />{{ stopping ? '正在停止…' : '停止' }}</el-button>
      <el-button v-if="expired" text class="db-btn" :disabled="reconnecting || !!pending" @click="emit('reconnect')"><RefreshCw :size="13" />重新连接</el-button>
      <el-button text class="db-btn" :disabled="!!pending || reconnecting" @click="emit('disconnect')"><Unplug :size="13" />断开</el-button>
    </header>
    <div v-if="!usable" class="note">
      {{ expired ? '连接已失效，请重新连接' : reconnecting ? '正在重新连接…' : active ? '图工作区需要独立的只读连接' : '会话已暂停' }}
    </div>
    <div v-else class="body">
      <aside>
        <nav class="bar">
          <el-button v-for="k of kinds" :key="k.value" text class="db-btn" :class="{on:kind===k.value}" :aria-pressed="kind===k.value"
            :disabled="disabled" @click="catalog(k.value,0,'')"><component :is="k.icon" :size="13" />{{ k.label }}</el-button>
        </nav>
        <form class="filter" @submit.prevent="catalog()">
          <el-input v-model="filter" maxlength="256" type="search" :disabled="disabled" placeholder="筛选名称" aria-label="图对象名称" />
          <el-button text native-type="submit" aria-label="查找图对象" class="db-btn" :disabled="disabled"><Search :size="14" /></el-button>
          <el-button text aria-label="刷新图对象" class="db-btn" :disabled="disabled" @click="catalog(kind,offset,search)"><RefreshCw :size="13" /></el-button>
        </form>
        <div class="list">
          <button v-for="name of list" :key="name" class="db-btn entry" :title="name" :disabled="disabled"
            :class="{on:snapshot?.query.table===name && snapshot?.query.action===(kind==='labels'?'nodes':'edges')}"
            @click="browse(kind==='labels'?'nodes':'edges',name,name)">
            <Tags v-if="kind==='labels'" :size="14" /><GitFork v-else :size="14" /><span class="truncate">{{ name }}</span>
          </button>
          <div v-if="!list.length && !pending" class="note">暂无对象，可刷新或更改条件</div>
        </div>
        <footer class="bar">
          <el-button text class="db-btn" :disabled="disabled || !offset" aria-label="图对象上一页"
            @click="catalog(kind,offset-limit,search)"><ChevronLeft :size="15" /></el-button>
          第 {{ catalogPage }} 页
          <el-button text class="db-btn" :disabled="disabled || !more || offset>=10000"
            aria-label="图对象下一页" @click="catalog(kind,offset+limit,search)"><ChevronRight :size="15" /></el-button>
        </footer>
      </aside>
      <main>
        <div class="bar toolbar">
          <el-button text class="db-btn" :disabled="disabled" @click="browse('nodes','节点样本')"><Waypoints :size="14" />节点样本</el-button>
          <el-button text class="db-btn" :disabled="disabled" @click="browse('edges','关系样本')"><GitFork :size="14" />关系样本</el-button>
          <el-button text class="db-btn" :disabled="disabled" @click="browse('indexes','索引')"><Database :size="14" />索引</el-button>
          <el-button text class="db-btn" :disabled="disabled" @click="browse('constraints','约束')"><KeyRound :size="14" />约束</el-button>
          <span class="spacer"></span>
          <label>每页 <el-select v-model="pageSize" :disabled="disabled" aria-label="下一次查询每页条数">
            <el-option v-for="n in [10,25,50,100]" :key="n" :value="n" :label="n" />
          </el-select></label>
        </div>
        <div class="query">
          <el-input type="textarea" v-model="text" aria-label="Cypher 只读查询" placeholder="MATCH (n) RETURN n LIMIT 25"
            :spellcheck="false" maxlength="24576" @keydown.ctrl.enter.prevent="run" @keydown.meta.enter.prevent="run" />
          <div class="bar">
            <span class="truncate" title="仅支持单条只读查询，自动分页。跨页时建议指定稳定排序。">Cypher · 单条只读查询，翻页建议使用 ORDER BY</span>
            <span class="spacer"></span>
            <el-button text class="db-btn primary" :disabled="!canRun" title="Ctrl / ⌘ + Enter" @click="run"><Play :size="13" />运行查询</el-button>
          </div>
        </div>
        <div v-if="pending" role="status" class="bar status"><LoaderCircle :size="14" class="spinner" />{{ stopping ? '正在停止' : '读取中…' }}</div>
        <div v-else-if="problem" role="alert" class="alert"><CircleAlert :size="14" />{{ problem }}{{ snapshot ? ' 下方仍是上次成功的结果。' : '' }}</div>
        <template v-if="snapshot">
          <div class="bar result">
            <el-button v-if="previous" text class="db-btn" :disabled="disabled" @click="back"><ArrowLeft :size="13" />原结果</el-button>
            <strong class="truncate" :title="snapshot.query.title">{{ snapshot.query.title }}</strong>
            <span class="truncate">{{ snapshot.rows.length }} 行 · {{ snapshot.elapsed }} ms</span>
            <span class="spacer"></span>
            <el-button text class="db-btn" :class="{on:mode==='graph'}" :disabled="!snapshot.scene.nodes.length"
              @click="mode='graph'"><Network :size="13" />图</el-button>
            <el-button text class="db-btn" :class="{on:mode==='rows'}" @click="mode='rows'"><Grid2X2 :size="13" />表格</el-button>
          </div>
          <div v-if="stale" class="warn">查询已修改，重新运行后才能翻页。</div>
          <div v-if="snapshot.scene.clipped" class="warn">部分图对象或属性超出显示限制。可切换至表格查看原始字段，或减少每页条数。</div>
          <div v-if="!snapshot.rows.length" class="note">本页没有记录</div>
          <div v-else-if="mode==='graph'" class="view">
            <GraphCanvas :scene="snapshot.scene" :busy="disabled" @neighbors="neighbors" />
          </div>
          <div v-else class="table-view">
            <div class="sheet">
              <table>
                <thead><tr><th>#</th><th v-for="(column,c) in resultColumns" :key="c">{{ column }}</th></tr></thead>
                <tbody>
                  <tr v-for="(row,r) of snapshot.rows" :key="r" :class="{on:r===selected}" @click="selected=r">
                    <th><button class="db-btn" :aria-label="'查看原始行 '+(r+1)" @click="selected=r">{{ snapshot.query.offset+r+1 }}</button></th>
                    <td v-for="(cell,c) of row" :key="c">{{ shortCell(cell) }}</td>
                  </tr>
                </tbody>
              </table>
            </div>
            <details :key="snapshot.query.title" class="raw">
              <summary>第 {{ selected + 1 + snapshot.query.offset }} 行 · 原始类型和值</summary>
              <dl>
                <template v-for="(cell,c) of currentRow" :key="c">
                  <dt>{{ snapshot.columns[c] }}</dt><dd>{{ cell ?? 'NULL' }}</dd>
                </template>
              </dl>
            </details>
          </div>
          <footer class="bar">
            <span v-if="snapshot.scene.nodes.length" class="truncate">{{ snapshot.scene.nodes.length }} 个节点 · {{ snapshot.scene.edges.length }} 条关系</span>
            <span class="spacer"></span>
            <el-button text class="db-btn" :disabled="disabled || !snapshot.query.offset || stale"
              aria-label="图结果上一页" @click="step(-1)"><ChevronLeft :size="15" /></el-button>
            第 {{ Math.floor(snapshot.query.offset/snapshot.query.limit)+1 }} 页
            <el-button text class="db-btn" :disabled="disabled || !snapshot.more || snapshot.query.offset>=10000 || stale"
              aria-label="图结果下一页" @click="step(1)"><ChevronRight :size="15" /></el-button>
            <span v-if="snapshot.more && snapshot.query.offset>=10000">已到翻页上限，请缩小范围</span>
          </footer>
        </template>
        <div v-else class="note empty">
          <Network :size="33" /><strong>选择标签、关系类型，或运行 Cypher 查询</strong>
          <span>单击节点和边查看属性，双击节点探索相邻关系。</span>
        </div>
      </main>
    </div>
  </section>
</template>

<style scoped>
.graph-workspace, main, aside, .table-view { display:flex; flex-direction:column; min-height:0; min-width:0; }
.graph-workspace { flex:1; height:100%; overflow:hidden; font-size:12px; background:var(--surface); }
.bar, .filter, .readonly { display:flex; align-items:center; gap:6px; min-width:0; }
.bar { flex:none; padding:5px 10px; }
header, nav, .toolbar, .result { border-bottom:1px solid var(--line); }
header, .result, thead th, .raw summary { background:var(--canvas); }
.version, .note, footer, .query .bar, .result span, dt, thead th { color:var(--muted); }
.spacer { flex:1; }
.readonly, .prod { flex:none; padding:3px 7px; font-size:11px; border-radius:5px; }
.readonly { background:#e7f6f2; color:#137463; }
.prod { background:#fce5e2; color:#ae392c; font-weight:650; }
.body { flex:1; display:grid; grid-template-columns:clamp(194px,19%,290px) minmax(0,1fr); min-height:0; }
aside { border-right:1px solid var(--line); }
main { overflow:auto; }
nav.bar, aside footer { justify-content:center; padding-inline:4px; }
.filter { padding:10px 7px; }
.ep-select { width: 75px; }
.ep-input { flex:1; }
.list, .sheet, .view, .table-view { flex:1; min-height:0; overflow:auto; }
.view, .table-view { min-height:220px; }
.list { padding:0 6px; }
.entry { width:100%; justify-content:flex-start; font-weight:500; min-height:29px; }
.db-btn.on, tr.on { background:#ebeaff; color:var(--accent-dark); }
.db-btn :deep(svg) { flex:none; }
.toolbar { flex-wrap:wrap; }
.query { flex:none; margin:8px 10px; border-radius:7px; border:1px solid var(--line); }
.query:focus-within { border-color:#9991da; }
:deep(.ep-textarea__inner) { display:block; width:100%; border:0; outline:0; font:13px/1.55 "Cascadia Mono",Consolas,monospace; padding:9px 12px; height:74px; min-height:44px; max-height:32vh; resize:vertical; }
.query .bar { padding:4px 9px; border-top:1px solid var(--line); }
.query .primary { background:var(--accent-dark); color:white; }
.note { padding:14px; text-align:center; }
.empty { flex:1; display:flex; flex-direction:column; align-items:center; gap:8px; justify-content:center; }
.empty strong { color:var(--text); font-size:13px; }
.result { border-top:1px solid var(--line); }
.warn, .status, .alert { flex:none; padding:6px 10px; }
.warn { color:#915b19; background:#fff6dd; }
.alert { color:#ab3932; background:#fff1f0; max-height:72px; overflow:auto; overflow-wrap:anywhere; user-select:text; }
.alert svg { vertical-align:middle; margin-right:6px; }
.status { color:var(--accent-dark); }
.spinner { animation: rotation 1s linear infinite; }
@keyframes rotation { to { transform:rotate(360deg); } }
table { border-spacing:0; text-align:left; white-space:nowrap; width:100%; user-select:text; }
thead th { position:sticky; top:0; }
tbody tr { cursor:pointer; }
tbody tr:not(.on):hover { background:var(--canvas); }
th,td { max-width:420px; overflow:hidden; text-overflow:ellipsis; padding:7px 10px; border-bottom:1px solid var(--line); }
tbody th { padding:1px 7px; width:1%; }
.raw { flex:none; overflow:auto; max-height:48%; }
.raw summary { padding:7px 10px; cursor:pointer; position:sticky; top:0; }
dl { padding:0 12px; user-select:text; overflow-wrap:anywhere; }
dd { margin:5px 0 10px; white-space:pre-wrap; font:12px/1.5 "Cascadia Mono",Consolas,monospace; }
footer { border-top:1px solid var(--line); font-variant-numeric:tabular-nums; }
@media (max-width:900px) {
  .body { grid-template-columns:172px minmax(0,1fr); }
  .bar { gap:3px; padding-inline:5px; }
  nav .db-btn { padding-inline:4px; }
  .version { display:none; }
}
</style>
