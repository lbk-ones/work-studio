<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch, watchEffect } from 'vue'
import { ArrowDownWideNarrow, ChevronDown, Filter, X } from 'lucide-vue-next'
import { acceptCompletion, autocompletion, closeBrackets, closeBracketsKeymap, closeCompletion, completionKeymap, completionStatus, startCompletion } from '@codemirror/autocomplete'
import { defaultKeymap, history, historyKeymap } from '@codemirror/commands'
import { bracketMatching } from '@codemirror/language'
import { EditorView, keymap, placeholder } from '@codemirror/view'
import type { Column } from './api'
import { parserFor } from './sqlCompletion'
import { sqlHighlight } from './sqlHighlight'
import { clauseCompletion } from './clauseCompletion'
import ClauseBuilder from './ClauseBuilder.vue'

const text = defineModel<string>({ required: true })
const props = defineProps<{ columns: Column[], engine: string, applied?: string, order?: boolean, disabled?: boolean, active: boolean }>()
const emit = defineEmits<{ apply: [] }>()
const host = ref<HTMLElement>()
const trigger = ref<HTMLButtonElement>()
const popup = ref<InstanceType<typeof ClauseBuilder>>()
const open = ref(false)
const id = useId()
const label = props.order ? '排序' : '筛选'
const changed = computed(() => text.value.trim() !== (props.applied ?? '').trim())
let view: EditorView | undefined

function apply() {
  if (view) closeCompletion(view)
  if (!props.disabled) emit('apply')
  return true
}
function toggle() {
  open.value = !open.value
  if (open.value) {
    if (view) closeCompletion(view)
    void nextTick(() => popup.value?.$el.focus({ preventScroll: true }))
  }
}
function dismiss() {
  open.value = false
  trigger.value?.focus({ preventScroll: true })
}
function fill(value: string, run = false) {
  text.value = value
  open.value = false
  if (run) apply()
  else void nextTick(focusEnd)
}
function focusEnd() {
  if (!view) return
  view.focus()
  view.dispatch({ selection: { anchor: view.state.doc.length }, scrollIntoView: true })
}
defineExpose({ focusEnd })
watchEffect(cleanup => {
  if (!open.value) return
  const outside = (event: Event) => {
    const node = event.target as HTMLElement
    if (trigger.value?.contains(node) || popup.value?.$el.contains(node) || node.closest?.('.clause-picker')) return
    open.value = false
  }
  document.addEventListener('pointerdown', outside, true)
  document.addEventListener('focusin', outside, true)
  cleanup(() => {
    document.removeEventListener('pointerdown', outside, true)
    document.removeEventListener('focusin', outside, true)
  })
})
watch(() => props.active, active => {
  if (!active) {
    open.value = false
    if (view) closeCompletion(view)
  }
})
onMounted(() => {
  view = new EditorView({
    parent: host.value, doc: text.value,
    extensions: [
      parserFor(props.engine).extension, sqlHighlight, bracketMatching(), closeBrackets(), history(), EditorView.lineWrapping,
      placeholder(props.order ? '字段名 DESC' : '输入条件，或点击筛选'),
      EditorView.contentAttributes.of({ spellcheck: 'false', 'aria-label': props.order ? '排序字段' : 'WHERE 条件' }),
      EditorView.updateListener.of(update => {
        if (update.docChanged) text.value = update.state.doc.toString()
      }),
      autocompletion({
        override: [clauseCompletion(props.engine, !!props.order, () => props.columns)],
        defaultKeymap: false, activateOnTypingDelay: 100, maxRenderedOptions: 40, interactionDelay: 0,
      }),
      keymap.of([
        { key: 'Mod-Enter', run: apply },
        { key: 'Alt-ArrowDown', run: () => { toggle(); return true } },
        { key: 'Tab', run: acceptCompletion },
        ...completionKeymap,
        { key: 'Enter', run: apply },
        { key: 'ArrowDown', run: v => v.state.doc.lines === 1 && !completionStatus(v.state) && startCompletion(v) },
        ...closeBracketsKeymap, ...historyKeymap, ...defaultKeymap,
      ]),
    ],
  })
})
watch(text, value => {
  if (!view || value === view.state.doc.toString()) return
  closeCompletion(view)
  const insert = view.state.toText(value)
  view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert }, selection: { anchor: insert.length } })
})
onBeforeUnmount(() => view?.destroy())
</script>

<template>
  <div class="clause" :class="{ sorting: order, changed, populated: text.trim(), expanded: open }">
    <button ref="trigger" type="button" class="builder-trigger" :aria-label="'编辑' + label + '规则'"
      :title="label + '规则 (Alt + ↓)'" :aria-expanded="open" :aria-controls="open ? id : undefined"
      @click="toggle" @keydown.esc="dismiss">
      <ArrowDownWideNarrow v-if="order" :size="14" /><Filter v-else :size="14" />
      <span>{{ label }}</span><ChevronDown :size="12" />
    </button>
    <span class="keyword" :title="changed ? '尚未应用' : undefined">{{ order ? 'ORDER BY' : 'WHERE' }}</span>
    <div ref="host" class="clause-text" />
    <button v-if="text" type="button" class="clear-clause" :title="'清空' + label + '草稿'" :aria-label="'清空' + label + '草稿'" @click="fill('')"><X :size="13" /></button>
    <span v-if="changed" class="pending-dot" title="尚未应用" aria-label="尚未应用" />
    <ClauseBuilder v-if="open" :id="id" ref="popup" :columns="columns" :engine="engine" :order="order"
      :clause="text" :disabled="disabled" @fill="fill" @cancel="dismiss" />
  </div>
</template>

<style scoped>
.clause { display: flex; align-items: center; flex: 5 1 0; min-width: 172px; padding-right: 6px; gap: 6px; border: 1px solid #d7ddea; border-radius: 6px; background: white; }
.clause.sorting { flex-grow: 3; }
.clause:focus-within, .clause.expanded { border-color: #8576df; box-shadow: 0 0 0 2px #7765e314; }
.builder-trigger, .clear-clause { display: inline-flex; align-items: center; justify-content: center; padding: 0; border: none; }
.builder-trigger { gap: 4px; padding: 0 6px 0 8px; border-right: 1px solid var(--line); flex: none; align-self: stretch; min-height: 28px;
  background: #f7f8fc; color: #475273; border-radius: 5px 0 0 5px; font-size: 12px; font-weight: 600; }
.populated .builder-trigger, .builder-trigger:hover, .builder-trigger[aria-expanded=true] { background: #efeefe; color: var(--accent-dark); }
.builder-trigger[aria-expanded=true] svg:last-child { transform: rotate(180deg); }
.keyword { color: #7b849f; font-size: 11px; font-weight: 650; white-space: nowrap; line-height: 20px; user-select: none; }
.populated .keyword { color: var(--accent-dark); }
.clear-clause { background: transparent; color: var(--muted); border-radius: 4px; height: 18px; width: 18px; flex: none; }
.clear-clause:hover { color: var(--accent-dark); background: #ebe9ff; }
.pending-dot { width: 6px; height: 6px; background: #d68710; border-radius: 50%; flex: none; }
.clause-text { min-width: 0; flex: 1; color: var(--text); }
.clause-text :deep(.cm-editor) { outline: none; }
.clause-text :deep(.cm-scroller) { font: 13px/20px "Cascadia Mono", Consolas, monospace; max-height: 92px; }
.clause-text :deep(.cm-content) { padding: 3px 0; position: relative; }
.clause-text :deep(.cm-line) { padding: 0; min-height: 20px; }
.clause-text :deep(.cm-placeholder) { position: absolute; inset: 3px 0 auto; overflow: hidden; white-space: nowrap; text-overflow: ellipsis; color: #8a93aa; font: 12px/20px "Segoe UI", sans-serif; pointer-events: none; }
.clause-text :deep(.cm-tooltip-autocomplete) { padding: 4px; background: white; border: 1px solid #d9dcec; border-radius: 7px; box-shadow: 0 5px 18px #20233a18; }
.clause-text :deep(.cm-tooltip-autocomplete ul) { max-height: 13rem; font: 13px/1.9 Consolas, monospace; }
.clause-text :deep(.cm-tooltip-autocomplete li) { border-radius: 4px; }
.clause-text :deep(.cm-tooltip-autocomplete li[aria-selected]) { background: #ece9ff; color: #4434bf; }
.clause-text :deep(.cm-completionDetail) { font: 11px Inter, sans-serif; color: #68718c; margin-left: 12px; }
@container (max-width: 1020px) {
  .keyword { display: none; }
  .clause { min-width: 130px; }
}
@container (max-width: 540px) {
  .clause .builder-trigger span { display: none; }
}
</style>
