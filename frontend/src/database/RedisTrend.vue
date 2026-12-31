<script setup lang="ts" generic="Key extends string">
import { computed, ref, useId, watch } from 'vue'
import { trend } from './redisMonitor'

const props = defineProps<{
  title: string
  minutes: number
  samples: (Record<Key, number> & { time: number })[]
  lines: { key: Key, label: string, color: string }[]
  interval?: number
  format: (value: number) => string
}>()
const id = useId()
const plot = computed(() => trend(props.samples, props.lines.map(line => line.key), props.minutes, props.interval))
const cursor = ref<number>()
const sample = computed(() => props.samples[cursor.value ?? props.samples.length - 1])
function clock(time: number) {
  const date = new Date(time)
  const { start, end } = plot.value
  const prefix = new Date(start).toDateString() === new Date(end).toDateString() ? '' : (date.getMonth() + 1) + '/' + date.getDate() + ' '
  return prefix + date.toTimeString().slice(0, 8)
}
watch(() => props.samples, () => { cursor.value = undefined })
function inspect(event: PointerEvent) {
  const rect = (event.currentTarget as HTMLElement).getBoundingClientRect()
  const { start, end } = plot.value
  const time = start + (event.clientX - rect.left) / rect.width * (end - start)
  let index = 0
  props.samples.forEach((s, i) => {
    if (Math.abs(s.time - time) < Math.abs(props.samples[index].time - time)) index = i
  })
  cursor.value = index
}
function move(delta: number) {
  const last = props.samples.length - 1
  cursor.value = Math.min(last, Math.max(0, (cursor.value ?? last) + delta))
}
</script>

<template>
  <section class="trend">
    <header><h3>{{ title }}</h3><time v-if="cursor != null">{{ clock(sample.time) }}</time></header>
    <div class="legend">
      <span v-for="line in lines" :key="line.key">
        <i :style="{ background: line.color }"></i>{{ line.label }} <b>{{ format(sample[line.key]) }}</b>
      </span>
    </div>
    <div class="plot" tabindex="0" role="group" :aria-label="title + '，按左右方向键查看各次采样'"
      @pointermove="inspect" @pointerleave="cursor = undefined" @blur="cursor = undefined"
      @keydown.left.prevent="move(-1)" @keydown.right.prevent="move(1)">
      <span v-for="n in [0, 50, 100]" :key="n" class="tick" :style="{ bottom: n + '%' }">
        {{ n ? format(plot.ceiling * n / 100) : '0' }}
      </span>
      <svg viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
        <path v-for="n in [0, 25, 50, 75, 100]" :key="n" :d="'M0 ' + n + 'H100'" stroke="#e4e7f0" stroke-dasharray="3 4" />
        <g v-for="(line, i) in lines" :key="line.key" :color="line.color">
          <defs>
            <linearGradient :id="id + line.key" x1="0" y1="0" x2="0" y2="100" gradientUnits="userSpaceOnUse">
              <stop stop-color="currentColor" stop-opacity=".28" />
              <stop offset="1" stop-color="currentColor" stop-opacity=".035" />
            </linearGradient>
          </defs>
          <template v-for="(group, j) in plot.lines[i]" :key="j">
            <path :d="group.path + ' V100 H' + group.first.x + ' Z'" :fill="'url(#' + id + line.key + ')'" />
            <path :d="group.path + ' l0,0'" fill="none" stroke="currentColor" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" />
          </template>
        </g>
      </svg>
      <div class="cursor" :class="{ inspecting: cursor != null }" :style="{ left: plot.x(sample.time) + '%' }">
        <template v-for="line in lines" :key="line.key">
          <i v-if="Number.isFinite(sample[line.key])" :style="{ top: plot.y(sample[line.key]) + '%', background: line.color }"></i>
        </template>
      </div>
      <div class="times">
        <time>{{ clock(plot.start) }}</time><time>{{ clock((plot.start + plot.end) / 2) }}</time><time>{{ clock(plot.end) }}</time>
      </div>
    </div>
  </section>
</template>

<style scoped>
.trend { min-width: 0; padding: 13px 16px; border: 1px solid var(--line); border-radius: 9px; background: var(--surface); }
header, .legend, .legend span, .times { display: flex; align-items: center; }
header, .times { justify-content: space-between; }
h3 { font-size: 13px; font-weight: 620; }
.legend { gap: 4px 16px; margin-top: 7px; flex-wrap: wrap; color: var(--muted); }
.legend span { white-space: nowrap; gap: 6px; }
.legend b { color: var(--text); font-weight: 600; }
i { width: 8px; height: 8px; border-radius: 50%; }
time, .tick { font-size: 11px; color: var(--muted); }
.plot { position: relative; margin: 17px 5px 24px 67px; height: clamp(72px, 50cqh - 228px, 270px); cursor: crosshair; }
svg { display: block; width: 100%; height: 100%; overflow: visible; }
path { vector-effect: non-scaling-stroke; }
.tick { position: absolute; right: calc(100% + 9px); translate: 0 50%; white-space: nowrap; }
.cursor { position: absolute; pointer-events: none; inset-block: 0; }
.inspecting { border-left: 1px dashed #aab0c3; }
.cursor i { position: absolute; border: 1.5px solid white; translate: -50% -50%; }
.times { margin-top: 9px; }
@container (min-width: 661px) and (max-height: 610px) {
  .trend { padding: 9px 12px; }
  .legend { margin-top: 4px; }
  .plot { margin-top: 12px; margin-bottom: 21px; height: clamp(66px, 50cqh - 201px, 102px); }
  .times { margin-top: 6px; }
}
@container (max-width: 660px) { .plot { height: 118px; } }
@container (max-width: 380px) { .times time:nth-child(2) { display: none; } }
</style>
