<script setup lang="ts">
import { computed, ref, shallowRef, useId, watch } from 'vue'
import { Crosshair, Minus, Plus, Share2 } from 'lucide-vue-next'
import type { GraphItem, GraphScene } from './graph'

const props = defineProps<{ scene: GraphScene; busy: boolean }>()
const emit = defineEmits<{ neighbors: [node: GraphItem] }>()
const chosen = shallowRef<GraphItem>()
const marker = 'graph-end-' + useId()
const palette = ['#296dc4','#147d76','#8463c1','#a25533','#4b7937','#b4466b']
const scale = ref(1), x = ref(0), y = ref(0)
const short = (s: string, len: number) => s.length > len ? s.slice(0,len-1)+'…' : s
const connected = computed(() => {
  const id = chosen.value?.id
  if (!id) return undefined
  const set = new Set([id])
  for (const edge of props.scene.edges) if (edge.source === id || edge.target === id || edge.id === id) {
    set.add(edge.id); set.add(edge.source!); set.add(edge.target!)
  }
  return set
})
const transform = computed(() => 'translate('+(x.value+450)+' '+(y.value+250)+') scale('+scale.value+') translate(-450 -250)')
function reset() { scale.value=1; x.value=0; y.value=0 }
function zoom(sign: number) { scale.value = Math.max(.5,Math.min(5,scale.value * (sign>0 ? 1.25 : .8))) }
watch(()=>props.scene, scene => { reset(); chosen.value=scene.nodes[0] },{immediate:true})
let start: { x: number; y: number; left: number; top: number; id: number; scale: number } | undefined
function pan(event: PointerEvent) {
  if (event.button || (event.target as Element).closest('[role=button]')) return
  const el = event.currentTarget as SVGSVGElement
  el.setPointerCapture(event.pointerId)
  const rect=el.getBoundingClientRect()
  start={ x:event.clientX, y:event.clientY, left:x.value, top:y.value, id:event.pointerId, scale:Math.min(rect.width/900,rect.height/500) }
}
function drag(event: PointerEvent) {
  if (event.pointerId!==start?.id || !start?.scale) return
  x.value=start.left+(event.clientX-start.x)/start.scale
  y.value=start.top+(event.clientY-start.y)/start.scale
}
function inspect(node: GraphItem) {
  if (node.kind==='node' && !props.busy) emit('neighbors',node)
}
</script>

<template>
  <div class="graph-canvas">
    <div class="stage">
      <svg viewBox="0 0 900 500" role="group" aria-label="节点和关系图" @pointerdown="pan" @pointermove="drag"
        @lostpointercapture="start=undefined" @pointerup="start=undefined" @pointercancel="start=undefined">
        <defs>
          <marker :id="marker" viewBox="0 0 10 10" refX="8.5" refY="5" markerWidth="6" markerHeight="6" orient="auto">
            <path d="M0 0 10 5 0 10Z" fill="#8392ac" />
          </marker>
        </defs>
        <g :transform="transform">
          <g v-for="edge in scene.edges" :key="edge.id" tabindex="0" role="button" :aria-label="'关系 '+edge.caption"
            :class="{ faded: connected && !connected.has(edge.id), selected:chosen?.id===edge.id }"
            @click="chosen=edge" @keydown.enter="chosen=edge" @keydown.space.prevent="chosen=edge">
            <title>{{ edge.caption }}</title>
            <path :d="edge.path" stroke="transparent" stroke-width="15" fill="none" />
            <path class="line" :d="edge.path" :marker-end="'url(#'+marker+')'" />
            <text v-if="scene.edges.length < 33 || scale>=1.5 || chosen?.id===edge.id" :x="edge.x" :y="edge.y-4">{{ short(edge.caption,20) }}</text>
          </g>
          <g v-for="node in scene.nodes" :key="node.id" tabindex="0" role="button" :aria-label="'节点 '+node.caption"
            :transform="'translate('+node.x+' '+node.y+')'" :class="{faded: connected && !connected.has(node.id),selected:chosen?.id===node.id}"
            @click="chosen=node" @keydown.enter="chosen=node" @keydown.space.prevent="chosen=node" @dblclick="inspect(node)">
            <title>{{ node.caption }} · {{ node.labels.join(' / ') }}</title>
            <circle :r="node.r" :fill="node.placeholder ? '#f1f2f6' : palette[node.color]" :stroke-dasharray="node.placeholder?'4 3':''" />
            <text class="initial" :style="{fontSize: node.r+'px'}" :y="node.r*.3">{{ node.placeholder ? '·' : Array.from(node.labels[0] || node.caption)[0] }}</text>
            <text v-if="scene.nodes.length < 40 || scale>=1.45 || chosen?.id===node.id" class="name" :y="node.r+17">{{ short(node.caption,scene.nodes.length>20?10:18) }}</text>
          </g>
        </g>
      </svg>
      <div class="zoom">
        <button class="db-btn" type="button" aria-label="缩小关系图" @click="zoom(-1)"><Minus :size="14" /></button>
        <span>{{ Math.round(scale*100) }}%</span>
        <button class="db-btn" type="button" aria-label="放大关系图" @click="zoom(1)"><Plus :size="14" /></button>
        <button class="db-btn" type="button" aria-label="重置视图" @click="reset"><Crosshair :size="14" /></button>
      </div>
    </div>
    <aside v-if="chosen" aria-label="图对象属性">
      <strong>{{ chosen.caption }}</strong>
      <p>{{ chosen.kind==='node'?'节点':'关系' }} · {{ chosen.labels.join(' / ') || '无标签' }}</p>
      <button v-if="chosen.kind==='node'" type="button" class="db-btn nearby" :disabled="busy" @click="inspect(chosen)"><Share2 :size="13" />查看相邻节点</button>
      <dl>
        <dt>元素 ID</dt><dd>{{ chosen.id }}</dd>
        <template v-if="chosen.kind==='edge'">
          <dt>起点</dt><dd>{{ chosen.source }}</dd><dt>终点</dt><dd>{{ chosen.target }}</dd>
        </template>
        <template v-for="[key,value] in chosen.properties" :key="key"><dt>{{ key }}</dt><dd>{{ value }}</dd></template>
      </dl>
      <p v-if="chosen.placeholder">仅返回了关系端点标识，可查询相邻节点获取属性。</p>
    </aside>
  </div>
</template>

<style scoped>
.graph-canvas { display: grid; grid-template-columns: minmax(0,1fr) clamp(158px,19%,275px); width: 100%; height: 100%; min-height: 220px; }
.stage { position: relative; min-width: 0; overflow: hidden; background: radial-gradient(circle, #e2e7f0 1px, transparent 1px) 0 0 / 18px 18px; }
.stage > svg { display: block; width: 100%; height: 100%; position: absolute; inset: 0; touch-action: none; user-select: none; cursor: grab; }
.stage > svg:active { cursor: grabbing; }
[role=button] { cursor: pointer; outline: none; }
.faded:not(:hover,:focus) { opacity: .45; }
.line { stroke: #99a9bf; fill: none; stroke-width: 1.8; }
:is(.selected,:hover,:focus-visible) > .line { stroke: #5d4cbf; stroke-width: 2.8; }
circle { stroke: #f4f6fb; stroke-width: 3px; }
:is(.selected,:hover,:focus-visible) > circle { stroke: #2d3459; }
text { text-anchor: middle; font: 600 13px system-ui; fill: #5c677a; stroke: white; stroke-width: 5; paint-order: stroke; }
.initial { fill: #fff; stroke: none; font-weight: 650; }
.name { fill: #233052; font-size: 15px; }
.zoom { display:flex; align-items:center; position:absolute; bottom:8px; left:8px; padding:2px; background:white; border:1px solid var(--line); border-radius:8px; }
.zoom span { min-width:38px; text-align:center; color:var(--muted); }
aside { border-left: 1px solid var(--line); min-width: 0; min-height: 0; padding: 13px; overflow: auto; overflow-wrap: anywhere; user-select:text; }
strong { font-size: 14px; }
p,dt { color:var(--muted); }
.nearby { color:var(--accent-dark); background:#f0effd; }
dt { margin-top: 12px; }
dd { margin: 4px 0 0; white-space: pre-wrap; font-family: var(--font-mono,monospace); }
</style>
