<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, triggerRef, useId } from 'vue'
import { ArrowDownUp, ArrowLeftRight, Crosshair, Download, Expand, Focus, Home, LocateFixed, Minus, Network, Plus, Table2 } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { api, errorText } from '../studio'
import type { DBObject } from './api'
import { qualified } from './dialect'
import { keyPairs, mergeRelations, newGraph, otherEnd, relationDrawing, relationLayout, relationLimits,
  type RelationLink, type RelationNode, type RelationRead } from './relations'

const props = defineProps<{
  engine: string
  root: DBObject
  reverse: boolean
  load: (table: DBObject, incoming: boolean, signal: AbortSignal) => Promise<RelationRead>
}>()
const emit = defineEmits<{ close: [], visit: [table: DBObject, locate: boolean, column?: string] }>()
const arrow = 'relation-arrow-' + useId()
const graph = shallowRef(newGraph(props.root))
const selected = shallowRef(graph.value.root)
const center = shallowRef(selected.value)
const vertical = ref(false)
const scene = computed(() => relationLayout(graph.value, props.engine, center.value, vertical.value))
const viewport = ref<HTMLElement>()
const zoom = ref(1)
const reading = shallowRef<RelationNode>()
const saving = ref(false)
const error = ref('')
const exportError = ref('')
const message = ref('')
const direction = ref<'all'|'incoming'|'outgoing'>('all')
const search = ref('')
const busy = computed(() => !!reading.value || saving.value)
const expanded = computed(() => {
  const node = graph.value.nodes.get(selected.value.id)!
  return node.outgoing && (!props.reverse || node.incoming)
})
const full = computed(() => graph.value.links.length >= relationLimits.links || graph.value.pairs >= relationLimits.pairs)
const relationRows = computed(() => graph.value.links.filter(edge => edge.child === selected.value || edge.parent === selected.value))
const visible = computed(() => {
  const query = search.value.trim().toLowerCase()
  return relationRows.value.filter(edge => {
    if (direction.value === 'incoming' && edge.parent !== selected.value) return false
    if (direction.value === 'outgoing' && edge.child !== selected.value) return false
    if (!query) return true
    const other = otherEnd(edge, selected.value).table
    return [other.name, other.schema, other.catalog, edge.key.name, ...edge.key.columns, ...edge.key.referencedColumns]
      .some(text => text.toLowerCase().includes(query))
  })
})
function label(node: RelationNode) { return qualified(props.engine, node.table) }
function role(edge: RelationLink) {
  if (edge.parent === edge.child) return '自引用'
  return edge.child === selected.value ? '引用' : '被引用'
}
function visitEdge(edge: RelationLink) {
  const column = (edge.child === selected.value ? edge.key.referencedColumns : edge.key.columns)[0]
  emit('visit', otherEnd(edge, selected.value).table, false, column || undefined)
}

function place(node = selected.value) {
  const area = viewport.value
  const card = scene.value.nodes.find(item => item.entry === node)
  if (!area || !card) return
  area.scrollLeft = Math.max(0, Math.round((card.x + 112)*zoom.value - area.clientWidth/2))
  area.scrollTop = Math.max(0, Math.round((card.y + 48)*zoom.value - area.clientHeight/2))
}
function scale(factor: number) {
  zoom.value = Math.max(.025, Math.min(2.5, factor))
  void nextTick(() => place())
}
function fit(minimum = .025) {
  const area = viewport.value
  if (!area?.clientHeight || !area.clientWidth) return
  scale(Math.max(minimum, Math.min(1, (area.clientWidth-4)/scene.value.width, (area.clientHeight-4)/scene.value.height)))
}
function select(node: RelationNode, move = true) {
  selected.value = node
  search.value = ''
  direction.value = 'all'
  if (move) {
    zoom.value = Math.max(.72, zoom.value)
    void nextTick(() => place())
  }
}
function pick(id: string) {
  const next = graph.value.nodes.get(id)
  if (next) select(next)
}
function recenter(node: RelationNode) {
  center.value = node
  select(node)
}
function rotate() {
  vertical.value = !vertical.value
  void nextTick(() => fit(.6))
}
let drag: { x: number, y: number, left: number, top: number, id: number } | undefined
function startPan(event: PointerEvent) {
  const area = viewport.value
  if (!area || event.button !== 0 || event.pointerType === 'touch') return
  drag = { x: event.clientX, y: event.clientY, left: area.scrollLeft, top: area.scrollTop, id: event.pointerId }
  area.setPointerCapture(event.pointerId)
}
function pan(event: PointerEvent) {
  if (!drag || !viewport.value || drag.id !== event.pointerId) return
  viewport.value.scrollLeft = drag.left - event.clientX + drag.x
  viewport.value.scrollTop = drag.top - event.clientY + drag.y
}
function endPan() { drag = undefined }

let pending: AbortController | undefined
let disposed = false
let first = true
async function expand(node = selected.value) {
  if (busy.value || full.value || disposed) return
  const controller = pending = new AbortController()
  reading.value = node
  error.value = exportError.value = message.value = ''
  const failures: string[] = []
  try {
    for (const incoming of props.reverse ? [false,true] : [false]) {
      if (controller.signal.aborted || full.value) break
      if (incoming ? node.incoming : node.outgoing) continue
      try {
        const response = await props.load(node.table, incoming, controller.signal)
        if (controller.signal.aborted || disposed) break
        mergeRelations(graph.value, node, incoming, response)
        triggerRef(graph)
      } catch (reason) {
        if (!controller.signal.aborted) failures.push((incoming ? '反向引用' : '外键') + '读取失败，' + errorText(reason))
      }
    }
  } finally {
    pending = undefined
    reading.value = undefined
    if (!disposed) {
      if (controller.signal.aborted) message.value = '已停止读取，保留已获取的关系'
      else if (failures.length) error.value = label(node) + ' · ' + failures.join('。')
      await nextTick()
      if (first) fit(.62)
      else place()
      first = false
    }
  }
}
function stop() { pending?.abort() }
function close() {
  if (saving.value) return
  stop()
  emit('close')
}
async function save() {
  if (busy.value) return
  saving.value = true
  message.value = exportError.value = ''
  try {
    const file = await api.DatabaseSaveRelationSVG(relationDrawing(scene.value))
    if (file) message.value = '已保存 ' + file
  } catch (reason) { exportError.value = errorText(reason) }
  finally { saving.value = false }
}
onMounted(() => { void expand() })
onBeforeUnmount(() => { disposed = true; stop() })
</script>

<template>
  <Modal title="外键关系图" width="min(1240px, calc(100vw - 40px))" :busy="saving" @close="close">
    <section class="relations">
      <div class="tools">
        <el-select aria-label="选择图中的表" :model-value="selected.id" @change="pick">
          <el-option v-for="card in scene.nodes" :key="card.entry.id" :value="card.entry.id" :label="label(card.entry)" />
        </el-select>
        <el-button title="回到原表" @click="recenter(graph.root)"><Home :size="14" />起点</el-button>
        <el-button title="将选中表作为布局中心" @click="recenter(selected)"><Focus :size="14" />居中</el-button>
        <el-button title="切换横向或纵向布局" @click="rotate"><ArrowLeftRight v-if="vertical" :size="14" /><ArrowDownUp v-else :size="14" />{{ vertical ? '横向' : '纵向' }}</el-button>
        <span class="gap"></span>
        <el-button aria-label="缩小" :disabled="zoom <= .025" @click="scale(zoom / 1.25)"><Minus :size="14" /></el-button>
        <el-button title="实际大小" @click="scale(1)">{{ Math.round(zoom * 100) }}%</el-button>
        <el-button aria-label="放大" :disabled="zoom >= 2.5" @click="scale(zoom * 1.25)"><Plus :size="14" /></el-button>
        <el-button title="完整显示关系图" @click="fit()"><Expand :size="14" />适应</el-button>
        <el-button class="save" :disabled="busy" @click="save"><Download :size="14" />导出 SVG</el-button>
      </div>
      <div class="workarea">
        <div ref="viewport" class="viewport" tabindex="0" aria-label="关系图，拖动空白处平移，双击表展开一跳"
          @pointerdown="startPan" @pointermove="pan" @lostpointercapture="endPan" @pointerup="endPan" @pointercancel="endPan">
          <div class="stage">
            <svg :width="scene.width*zoom" :height="scene.height*zoom" :viewBox="'0 0 ' + scene.width + ' ' + scene.height">
              <defs>
                <clipPath :id="arrow + '-label'"><rect x="10" y="6" width="204" height="84" /></clipPath>
                <marker :id="arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto">
                  <path d="M0 0L10 5L0 10Z" fill="#52748e" />
                </marker>
              </defs>
              <polyline v-for="(line, i) in scene.links" :key="i" :points="line.points.join(' ')" fill="none"
                :marker-end="'url(#' + arrow + ')'" :class="{ linked: line.link.child === selected || line.link.parent === selected }">
                <title>{{ line.title }}</title>
              </polyline>
              <g v-for="card in scene.nodes" :key="card.entry.id" :transform="'translate(' + card.x + ' ' + card.y + ')'"
                class="card" :class="{ origin: card.root }" role="button" :aria-label="label(card.entry)" :aria-pressed="selected === card.entry"
                tabindex="0" @pointerdown.stop @click="select(card.entry, false)" @dblclick="expand(card.entry)"
                @keydown.enter.prevent="select(card.entry)" @keydown.space.prevent="select(card.entry)">
                <title>{{ card.title }}</title>
                <rect width="224" height="96" rx="10" />
                <g :clip-path="'url(#' + arrow + '-label)'">
                  <text x="14" y="24">{{ card.scope }}</text>
                  <text x="14" y="50" class="name">{{ card.name }}</text>
                  <text x="14" y="76">{{ card.summary }}</text>
                </g>
              </g>
            </svg>
          </div>
        </div>
        <aside>
          <header>
            <strong>{{ label(selected) }}</strong>
            <div class="tools">
              <el-button class="expand" :disabled="busy || expanded || full"
                @click="expand()"><Network :size="14" />{{ expanded ? '已展开' : '展开一跳' }}</el-button>
              <el-button :disabled="busy" @click="emit('visit', selected.table, true)"><LocateFixed :size="14" />定位</el-button>
              <el-button :disabled="busy" @click="emit('visit', selected.table, false)"><Table2 :size="14" />表结构</el-button>
            </div>
            <div class="tools">
              <el-select v-model="direction" aria-label="关系方向">
                <el-option value="all" :label="`全部 (${relationRows.length})`" />
                <el-option value="outgoing" label="引用其他表" />
                <el-option value="incoming" label="被其他表引用" />
              </el-select>
              <el-input v-model="search" type="search" aria-label="筛选关系" placeholder="表、列或约束名" />
            </div>
          </header>
          <div class="inspector">
            <p v-if="selected.warning" class="warning">{{ selected.warning }}</p>
            <p v-if="!expanded && !busy" class="note">仅显示已知关系，展开一跳可读取这张表的更多外键。</p>
            <p v-if="!visible.length && !busy" class="note">{{ relationRows.length ? '没有匹配的关系' : '暂无已知外键关系' }}</p>
            <article v-for="(edge,i) in visible" :key="i">
              <div class="other">
                <span>{{ role(edge) }}</span>
                <button class="peer" @click="select(otherEnd(edge, selected))">{{ label(otherEnd(edge, selected)) }}</button>
                <el-button :disabled="busy" title="打开关联表并定位首个关联列" @click="visitEdge(edge)"><Crosshair :size="14" /></el-button>
              </div>
              <div>{{ edge.key.name || '未命名外键' }}</div>
              <code>{{ keyPairs(edge.key) }}</code>
              <small>更新 {{ edge.key.onUpdate || '—' }} · 删除 {{ edge.key.onDelete || '—' }}</small>
            </article>
          </div>
        </aside>
      </div>
      <div class="status">
        <span>{{ scene.nodes.length }} 张表 · {{ scene.links.length }} 条外键</span>
        <span>引用表 → 被引用表 · 双击展开，拖动空白处平移</span>
        <span v-if="reading" role="status">读取 {{ reading.table.name }}… <el-button class="cancel" @click="stop">取消</el-button></span>
        <span v-else-if="message" role="status">{{ message }}</span>
      </div>
      <p v-if="!reverse" class="warning">当前驱动或 Agent 未提供反向查询，仅显示出向外键和图中已知引用。</p>
      <p v-if="graph.clipped || full" class="warning">仅展示已读取的部分关系，每张图最多 {{ relationLimits.tables }} 张表、{{ relationLimits.links }} 条外键、{{ relationLimits.pairs }} 对列。可从其他表重新打开。</p>
      <p v-if="error" role="alert">{{ error }} · 可选择对应表再次展开。</p>
      <p v-if="exportError" role="alert">{{ exportError }}</p>
    </section>
  </Modal>
</template>

<style scoped>
.relations { display: flex; flex-direction: column; gap: 9px; min-height: 0; height: min(74vh, 790px); font-size: 12px; color: var(--text); }
.tools, .status, .other { display: flex; flex-wrap: wrap; align-items: center; gap: 5px; }
.gap { flex: 1; }
.peer { border: 1px solid var(--line); border-radius: 6px; padding: 5px 8px; background: white; color: inherit; min-width: 0; font-size: 12px; }
.peer { display: inline-flex; align-items: center; justify-content: center; gap: 4px; min-height: 27px; }
.peer:hover { color: var(--accent-dark); border-color: var(--accent); background: #f0ecff; }
.expand, .save { background: #f2f0ff; color: var(--accent-dark); }
.tools > .ep-select { width: min(240px, 25vw); }
.workarea { display: grid; grid-template-columns: minmax(0,1fr) clamp(280px,26%,350px); flex: 1; min-height: 0; overflow: hidden; border: 1px solid var(--line); border-radius: 10px; }
.viewport { overflow: auto; min-height: 0; overscroll-behavior: contain; background: radial-gradient(#d9dce8 1px, transparent 1.1px) 0 0 / 17px 17px, #f8f9fc; user-select: none; cursor: grab; }
.viewport:active { cursor: grabbing; }
.stage { display: grid; width: max-content; height: max-content; min-width: 100%; min-height: 100%; place-items: center; }
polyline { stroke: #8fa8b9; stroke-width: 1.6; stroke-linejoin: round; }
polyline.linked { stroke: #52748e; stroke-width: 2.2; }
.card { cursor: pointer; outline: none; }
.card rect { stroke: #aec6d1; fill: #fff; stroke-width: 1.5; }
.card.origin rect { fill: #e8f7f4; stroke: #147a71; }
.card[aria-pressed=true] rect, .card:hover rect, .card:focus-visible rect { stroke: var(--accent); stroke-width: 2.8; }
.card text { font-size: 12px; fill: #46687a; pointer-events: none; }
.card text.name { font-size: 15px; font-weight: 600; fill: #18354b; }
aside { display: flex; flex-direction: column; min-height: 0; overflow: hidden; border-left: 1px solid var(--line); }
header, article { display: grid; gap: 7px; border-bottom: 1px solid var(--line); overflow-wrap: anywhere; padding: 12px; }
header { background: #fafbfe; }
header strong { font-size: 14px; max-height: 44px; overflow: auto; }
header .ep-input { flex: 1; }
.inspector { min-height: 0; flex: 1; overflow: auto; }
.other { flex-wrap: nowrap; color: #147a71; }
.other > span { flex-shrink: 0; }
.other .peer { flex: 1; color: var(--accent-dark); justify-content: start; text-align: left; border: 0; overflow-wrap: anywhere; }
article code { font: 12px/1.7 "Cascadia Mono", Consolas, monospace; }
.status, article small, .note { color: var(--muted); font-size: 12px; }
.status { gap: 12px; }
.status span[role=status] { margin-left: auto; color: var(--accent-dark); }
p { margin: 0; padding: 6px 10px; border-radius: 6px; line-height: 1.6; max-height: 72px; overflow: auto; overflow-wrap: anywhere; }
.warning { background: #fff7e3; color: #966014; }
p[role=alert] { background: #ffeef0; color: #a12a40; }
@media (max-width: 770px) {
  .workarea { grid-template-columns: 1fr; grid-template-rows: minmax(0, 1fr) minmax(0, .9fr); }
  aside { border-left: 0; border-top: 1px solid var(--line); }
  header { display: flex; flex-wrap: wrap; align-items: center; padding: 7px; }
}
</style>
