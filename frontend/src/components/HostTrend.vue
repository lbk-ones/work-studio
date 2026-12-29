<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { compactLine, percent, sampleTime, segments, trends, type TrendKind } from '../agentMonitor'
import { formatBytes, type AgentSample } from '../studio'

const props = defineProps<{ title: string; kind: TrendKind; samples: AgentSample[]; pinned?: AgentSample }>()
const emit = defineEmits<{ pin: [sample: AgentSample] }>()
const series = computed(() => trends[props.kind])
const lines = computed(() => series.value.map(s => ({
  ...s, groups: segments(props.samples, s).map(line => compactLine(line, 420)),
})))
const peak = computed(() => Math.max(-1, ...lines.value.flatMap(s => s.groups.flat().map(p => p.value))))
const percentage = computed(() => ['usage', 'capacity', 'pressure'].includes(props.kind))
const ceiling = computed(() => percentage.value ? 100 : Math.max(1, Math.ceil(peak.value)))
const end = computed(() => props.samples.at(-1)?.at ?? 0)
const start = computed(() => Math.min(props.samples[0]?.at ?? 0, end.value - 15000))
const marker = ref<number>()
const shown = computed(() => marker.value != null ? props.samples[marker.value] : props.pinned ?? props.samples.at(-1))
watch(() => props.samples, () => { marker.value = undefined })

const clock = (ms: number) => end.value - start.value >= 3600000 ? sampleTime(ms) : new Date(ms).toTimeString().slice(0, 8)
function label(value?: number) {
  if (value == null) return '—'
  if (percentage.value) return percent(value)
  if (props.kind === 'network' || props.kind === 'disk') return formatBytes(Math.round(value)) + '/s'
  return value.toLocaleString('zh-CN', { maximumFractionDigits: 2 })
}
const x = (at: number) => 100 * (at - start.value) / (end.value - start.value)
const y = (value: number) => 100 - 100 * value / ceiling.value
const point = (p: { at: number; value: number }) => x(p.at).toFixed(3) + ',' + y(p.value).toFixed(3)

function inspect(event: MouseEvent) {
  if (!props.samples.length) return
  const rect = (event.currentTarget as HTMLElement).getBoundingClientRect()
  const at = start.value + (event.clientX - rect.left) / rect.width * (end.value - start.value)
  let lo = 0, hi = props.samples.length - 1
  while (lo < hi) {
    const mid = Math.floor((lo + hi) / 2)
    if (props.samples[mid].at < at) lo = mid + 1
    else hi = mid
  }
  marker.value = lo > 0 && at - props.samples[lo - 1].at < props.samples[lo].at - at ? lo - 1 : lo
}
function move(step: number) {
  const last = props.samples.length - 1
  marker.value = Math.min(last, Math.max(0, (marker.value ?? (props.pinned ? props.samples.indexOf(props.pinned) : last)) + step))
}
</script>

<template>
  <section class="card host-trend">
    <header><h3><slot />{{ title }}</h3><time v-if="shown && (marker != null || pinned)">{{ clock(shown.at) }}</time></header>
    <div class="readings">
      <div v-for="s in series" :key="s.label">
        <span><i :style="{ background: s.color }"></i>{{ s.label }}</span>
        <strong>{{ label(shown && s.read(shown)) }}</strong>
      </div>
    </div>
    <div v-if="peak >= 0" class="plot" tabindex="0" role="group" :aria-label="title + '，按左右方向键查看各次采样，按回车回看快照'"
      @click="inspect($event); shown && emit('pin', shown)" @keydown.enter.prevent="shown && emit('pin', shown)"
      @pointermove="inspect" @pointerleave="marker = undefined" @blur="marker = undefined"
      @keydown.left.prevent="move(-1)" @keydown.right.prevent="move(1)">
      <span class="top">{{ label(ceiling) }}</span>
      <svg viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
        <path v-for="n in [0, 25, 50, 75, 100]" :key="n" :d="'M0 ' + n + 'H100'" stroke="#e7e9f2" stroke-dasharray="3,3" />
        <template v-for="s in lines" :key="s.label">
          <polyline v-for="(group, i) in s.groups" :key="i" :points="(group.length === 1 ? [group[0], group[0]] : group).map(point).join(' ')"
            :stroke="s.color" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" fill="none" />
        </template>
      </svg>
      <div v-if="shown" class="locator" :class="{ inspecting: marker != null || !!pinned }" :style="{ left: x(shown.at) + '%' }">
        <template v-for="s in series" :key="s.label">
          <i v-if="s.read(shown) != null" :style="{ top: y(s.read(shown)!) + '%', background: s.color }"></i>
        </template>
      </div>
      <div class="labels"><span>{{ clock(start) }}</span><span>{{ clock(end) }}</span></div>
    </div>
    <p v-else class="waiting">{{ samples.length ? '暂无此项数据' : '等待心跳采样' }}</p>
  </section>
</template>

<style scoped lang="scss">
.host-trend { padding: 15px 17px; font-variant-numeric: tabular-nums; }
header, .readings, .labels { display: flex; justify-content: space-between; align-items: center; }
h3, .readings span { display: flex; align-items: center; gap: 6px; }
h3 { font-size: 14px; }
header { flex-wrap: wrap; gap: 3px; }
h3 :deep(svg) { color: var(--muted); }
time, .labels, .top, .readings span, .waiting { color: var(--muted); font-size: 11px; }
.readings { margin: 14px 0 0; }
.readings > div { flex: 1; }
.readings strong { display: block; margin-top: 3px; font-size: 14px; white-space: nowrap; }
i { width: 7px; height: 7px; border-radius: 50%; }
.plot { position: relative; margin: 30px 3px 21px; height: 105px; cursor: crosshair; }
.plot svg { display: block; width: 100%; height: 100%; overflow: visible; }
.plot svg * { vector-effect: non-scaling-stroke; }
.top { position: absolute; top: -18px; }
.locator { position: absolute; pointer-events: none; top: 0; height: 100%; }
.inspecting { border-left: 1px dashed #949cb7; }
.locator i { position: absolute; translate: -50% -50%; border: 1px solid white; width: 8px; height: 8px; }
.labels { margin-top: 8px; }
.waiting { display: grid; place-content: center; height: 141px; font-size: 12px; }
</style>
