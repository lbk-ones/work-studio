<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { CheckCircle2, ChevronRight, CircleAlert, Clock3 } from 'lucide-vue-next'
import type { BatchMessages } from './paging'

const props = defineProps<{ messages: BatchMessages; duration: number; inTransaction: boolean }>()
// Execution stops at the first error, so only the last entry can have failed.
const failed = computed(() => !!props.messages.entries.at(-1)?.error)
const list = ref<HTMLElement>()
let follow = true
let lastTop = 0
let frame = 0
function trackScroll(event: Event) {
  const el = event.currentTarget as HTMLElement
  // More rows may have arrived before our own scroll event is delivered.
  if (el.scrollTop < lastTop) follow = false
  if (el.scrollHeight - el.scrollTop - el.clientHeight < 8) follow = true
  lastTop = el.scrollTop
}
function showLatest() {
  // Fast batches can append many messages between paints. Read the layout
  // once per frame, and leave the viewport alone while the user scrolls up.
  if (!follow || frame) return
  frame = requestAnimationFrame(() => {
    frame = 0
    const el = list.value
    if (!follow || !el) return
    el.scrollTop = el.scrollHeight
    lastTop = el.scrollTop
  })
}
let observer: ResizeObserver | undefined
onMounted(() => {
  showLatest()
  if (list.value && typeof ResizeObserver !== 'undefined') {
    observer = new ResizeObserver(showLatest)
    observer.observe(list.value)
  }
})
onBeforeUnmount(() => {
  observer?.disconnect()
  cancelAnimationFrame(frame)
})
watch(() => props.messages.entries.length, showLatest, { flush: 'post' })
</script>

<template>
  <section class="execution-log" aria-label="语句执行记录">
    <div class="summary">
      <span class="success">成功 {{ messages.entries.length - Number(failed) }} 条</span>
      <span v-if="failed" class="failed">失败 1 条</span>
      <span v-if="messages.affected != null">共影响 {{ messages.affected.toLocaleString() }} 行</span>
      <span><Clock3 :size="12" />累计 {{ duration.toLocaleString() }} ms</span>
      <span v-if="inTransaction" class="pending">当前事务尚未提交</span>
    </div>
    <div ref="list" class="entries" role="log" tabindex="0" aria-label="按执行顺序排列的语句" @scroll="trackScroll">
      <div v-for="row in messages.entries" :key="row.number" v-memo="[row]" class="entry">
        <details>
          <summary title="展开或收起完整 SQL">
            <span class="number">{{ row.number }}</span>
            <CircleAlert v-if="row.error" class="failed" :size="14" />
            <CheckCircle2 v-else class="success" :size="14" />
            <code>{{ row.sql }}</code>
            <span v-if="row.error" class="failed">执行失败</span>
            <span v-else>{{ row.affected == null ? '执行成功' : '影响 ' + row.affected.toLocaleString() + ' 行' }}</span>
            <span class="duration">{{ row.duration.toLocaleString() }} ms</span>
            <ChevronRight class="caret" :size="13" />
          </summary>
          <small v-if="row.scope">执行范围　{{ row.scope }}</small>
        </details>
        <pre v-if="row.message">{{ row.message }}</pre>
        <pre v-if="row.error" class="failed" role="alert">{{ row.error }}</pre>
      </div>
    </div>
  </section>
</template>

<style scoped>
.execution-log { flex: 1; min-height: 0; display: flex; flex-direction: column; font-variant-numeric: tabular-nums; }
.summary, .summary span, summary { display: flex; align-items: center; white-space: nowrap; }
.summary { flex: none; flex-wrap: wrap; gap: 4px 16px; padding: 7px 14px; max-height: 50%; overflow: auto;
  border-bottom: 1px solid var(--line); color: var(--muted); }
.summary span { gap: 5px; }
.entries { flex: 1; overflow: auto; }
.entry { border-bottom: 1px solid #eef0f7; }
.entry:hover, .entry:has(details[open]) { background: #f9fafe; }
summary { gap: 9px; padding: 8px 12px; cursor: pointer; list-style: none; }
summary::-webkit-details-marker { display: none; }
summary > :not(code) { flex: none; }
.number, .duration { color: var(--muted); min-width: 3ch; text-align: right; }
.duration { min-width: 8ch; }
code { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; font-size: inherit; }
.caret { color: var(--muted); }
details[open] .caret { transform: rotate(90deg); }
details[open] code, pre, small { white-space: pre-wrap; overflow-wrap: anywhere; line-height: 1.55; user-select: text; }
pre, small { display: block; margin: 0; padding: 0 12px 8px calc(44px + 3ch); color: var(--muted); font-size: 11px; }
.success { color: var(--ep-color-success); }
.failed { color: var(--ep-color-danger); }
.pending { color: var(--ep-color-warning); }
@container (max-width: 440px) {
  .summary { gap: 4px 10px; padding-inline: 8px; }
  summary { gap: 5px; padding-inline: 6px; }
  pre, small { padding-left: calc(30px + 3ch); }
  details[open] summary { flex-wrap: wrap; }
  details[open] code { order: 1; flex-basis: 100%; }
}
</style>
