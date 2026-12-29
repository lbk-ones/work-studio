<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import { ArrowDown, ArrowDownWideNarrow, ArrowUp, Check, Filter, Plus, Trash2, X } from 'lucide-vue-next'
import type { Column } from './api'
import { filterOperators, filterValueCount, formatFilter, parseFilter, type FilterRule } from './filterRules'
import { formatOrder, parseOrder } from './gridSql'
import { numericColumn, type SortDirection } from './grid'

const props = defineProps<{ clause: string, order?: boolean, engine: string, columns: Column[], disabled?: boolean }>()
const emit = defineEmits<{ fill: [value: string, run: boolean], cancel: [] }>()
const name = props.order ? '排序' : '筛选'
const keyword = props.order ? 'ORDER BY' : 'WHERE'
const parsed = props.order ? undefined : parseFilter(props.engine, props.clause, props.columns)
const sorted = props.order ? parseOrder(props.engine, props.clause, props.columns) : undefined
// Never round-trip an arbitrary SQL fragment through the simple rule editor.
const prefix = ref(!parsed && !sorted ? props.clause.trim() : '')
const join = ref<'AND' | 'OR'>(parsed?.join ?? 'AND')
type Rule = FilterRule & { direction: SortDirection }
const blank = (): Rule => ({ field: '', op: '=', value: '', upper: '', direction: 'ASC' })
const rows = ref<Rule[]>(sorted?.map(t => ({ ...blank(), field: props.columns[t.index].name, direction: t.direction })) ??
  parsed?.rules.map(rule => ({ ...blank(), ...rule })) ?? [])
if (!rows.value.length && !prefix.value && props.columns.length) rows.value.push(blank())
const list = ref<HTMLDivElement>()
const attempted = ref(false)
const preview = computed(() => {
  const base = prefix.value
  try {
    if (!rows.value.length) return { sql: base }
    if (props.order) {
      const selected = new Set<string>()
      const terms = rows.value.map(({ field, direction }, i) => {
        const index = props.columns.findIndex(c => c.name === field)
        if (!field || index < 0) throw new Error('请为第 ' + (i + 1) + ' 项选择排序字段')
        if (selected.has(field)) throw new Error('请移除重复的排序字段')
        selected.add(field)
        return { index, direction }
      })
      return { sql: (base ? base + '\n, ' : '') + formatOrder(props.engine, terms, props.columns) }
    }
    const sql = formatFilter(props.engine, rows.value, join.value, props.columns)
    return { sql: base ? '(' + base + '\n) ' + join.value + ' (' + sql + ')' : sql }
  } catch (error) {
    return { error: error instanceof Error ? error.message : '请检查输入', sql: '' }
  }
})
const incomplete = computed(() => !attempted.value && rows.value.some(r => !r.field))
function add() {
  rows.value.push(blank())
  attempted.value = false
  void nextTick(() => list.value?.lastElementChild?.scrollIntoView({ block: 'nearest' }))
}
function move(index: number, delta: number) {
  const [row] = rows.value.splice(index, 1)
  rows.value.splice(index + delta, 0, row)
}
function hint(row: Rule) {
  if (row.op.endsWith('IN')) return '多个值用英文逗号分隔'
  if (row.op.endsWith('LIKE')) return '使用 % 或 _ 匹配'
  if (row.op === 'BETWEEN') return '起始值'
  const col = props.columns.find(c => c.name === row.field)
  if (col && numericColumn(col)) return '输入数值'
  if (col && /^(DATE|TIMESTAMP)/i.test(col.type)) return '年-月-日'
  return '输入值，无需引号'
}
function fill(run: boolean) {
  attempted.value = true
  if (!preview.value.error && !(run && props.disabled)) emit('fill', preview.value.sql, run)
}
function enter(e: KeyboardEvent) {
  if (e.isComposing || e.defaultPrevented || (e.target as HTMLElement).closest('button, select, .ep-select')) return
  e.preventDefault()
  fill(true)
}
</script>

<template>
  <section role="dialog" tabindex="-1" :aria-label="name + '规则'" class="clause-panel" :class="{ sorting: order }"
    @keydown.enter.stop="enter" @keydown.esc.stop.prevent="emit('cancel')">
    <header>
      <ArrowDownWideNarrow v-if="order" :size="16" /><Filter v-else :size="15" />
      <strong>{{ name }}规则</strong>
      <div v-if="!order" class="segmented" aria-label="条件关系">
        <button type="button" :aria-pressed="join === 'AND'" @click="join = 'AND'">全部满足 · AND</button>
        <button type="button" :aria-pressed="join === 'OR'" @click="join = 'OR'">任一满足 · OR</button>
      </div>
      <small v-else>按从上到下的顺序排序</small>
      <button class="db-btn close" type="button" aria-label="关闭规则面板" @click="emit('cancel')"><X :size="15" /></button>
    </header>
    <div class="rule-list" ref="list">
      <div v-if="prefix" class="raw">
        <span>保留原表达式</span><code class="truncate" :title="prefix">{{ prefix }}</code>
        <button type="button" class="db-btn" title="从本次编辑中移除原表达式" aria-label="移除原表达式" @click="prefix = ''"><X :size="14" /></button>
      </div>
      <div v-for="(row, i) in rows" :key="i" class="rule" :class="{ sort: order }">
        <span class="position">{{ order ? i + (prefix ? 2 : 1) : i || prefix ? join : '当' }}</span>
        <el-select v-model="row.field" size="small" filterable placeholder="选择字段" no-match-text="没有匹配的字段"
          :aria-label="'第 ' + (i+1) + ' 项字段'" popper-class="clause-picker" :fit-input-width="false">
          <el-option v-for="col in columns" :key="col.name" :label="col.name" :value="col.name"
            :disabled="!!order && rows.some(r => r !== row && r.field === col.name)">
            <span :title="col.comment || col.name">{{ col.name }}</span><small class="column-type">{{ col.type }}</small>
          </el-option>
        </el-select>
        <template v-if="order">
          <div class="segmented">
            <button type="button" :aria-pressed="row.direction === 'ASC'" @click="row.direction = 'ASC'"><ArrowUp :size="12" />升序</button>
            <button type="button" :aria-pressed="row.direction === 'DESC'" @click="row.direction = 'DESC'"><ArrowDown :size="12" />降序</button>
          </div>
          <div class="move">
            <button type="button" class="db-btn" title="提高优先级" :aria-label="'上移第 ' + (i+1) + ' 项'" :disabled="i === 0" @click="move(i, -1)"><ArrowUp :size="13" /></button>
            <button type="button" class="db-btn" title="降低优先级" :aria-label="'下移第 ' + (i+1) + ' 项'" :disabled="i === rows.length-1" @click="move(i, 1)"><ArrowDown :size="13" /></button>
          </div>
        </template>
        <template v-else>
          <select v-model="row.op" :aria-label="'第 ' + (i+1) + ' 项运算符'">
            <option v-for="o in filterOperators" :key="o.op" :value="o.op">{{ o.label }}{{ o.op.length <= 2 ? ' ' + o.op : '' }}</option>
          </select>
          <div class="operands">
            <small v-if="!filterValueCount(row.op)">无需输入值</small>
            <input v-else v-model="row.value" :placeholder="hint(row)" :aria-label="'第 ' + (i+1) + ' 项条件值'" />
            <template v-if="filterValueCount(row.op) === 2">
              <small>至</small><input v-model="row.upper" placeholder="结束值" :aria-label="'第 ' + (i+1) + ' 项结束值'" />
            </template>
          </div>
        </template>
        <button class="db-btn remove" type="button" :aria-label="'删除第 ' + (i+1) + ' 项'" title="移除" @click="rows.splice(i, 1)"><Trash2 :size="13" /></button>
      </div>
    </div>
    <div class="add-row">
      <button type="button" class="db-btn add" :disabled="!columns.length || (order && rows.length >= columns.length)" @click="add">
        <Plus :size="14" />{{ order ? '添加排序字段' : '添加条件' }}
      </button>
      <small v-if="!columns.length">尚无字段信息，可直接输入 SQL</small>
    </div>
    <div class="preview" aria-live="polite">
      <b>{{ keyword }}</b>
      <span v-if="preview.error" :class="{ invalid: !incomplete }">{{ incomplete ? '选择字段后预览 SQL' : preview.error }}</span>
      <code v-else-if="preview.sql">{{ preview.sql }}</code>
      <span v-else>不设置{{ name }}条件</span>
    </div>
    <footer>
      <button type="button" class="db-btn" @click="rows = []; prefix = ''">清空</button>
      <button type="button" class="db-btn cancel" @click="emit('cancel')">取消</button>
      <button type="button" class="db-btn draft" @click="fill(false)">填入编辑器</button>
      <button type="button" class="db-btn apply" :disabled="disabled" @click="fill(true)"><Check :size="14" />应用</button>
    </footer>
  </section>
</template>

<style scoped>
.clause-panel { position: absolute; top: calc(100% - 2px); left: 8px; z-index: 22; background: white; border: 1px solid #d9dcec; border-radius: 9px; outline: none;
  width: min(630px, 100% - 16px); display: flex; flex-direction: column; max-height: min(430px, 60vh); overflow: auto;
  color: var(--text); box-shadow: 0 6px 24px #20233a24; container-type: inline-size; }
.clause-panel.sorting { left: auto; right: clamp(8px, 100% - 516px, 173px); width: min(500px, 100% - 16px); }
header, footer, .add-row, .raw, .operands, .move, .segmented, .segmented button, .preview { display: flex; align-items: center; gap: 6px; }
header { padding: 9px 12px; border-bottom: 1px solid var(--line); color: var(--accent-dark); }
strong { color: var(--text); font-size: 13px; margin-right: 6px; }
small { font-size: 11px; color: var(--muted); }
.column-type { padding-left: 16px; float: right; }
.close, .cancel { margin-left: auto; }
.segmented { gap: 2px; padding: 2px; background: #f1f3fa; border-radius: 6px; }
.segmented button { flex: 1; gap: 2px; justify-content: center; height: 22px; background: transparent; white-space: nowrap; border: 0; font-size: 11px; border-radius: 4px; color: #555f78; }
.segmented button[aria-pressed=true] { color: var(--accent-dark); font-weight: 600; background: white; box-shadow: 0 1px 3px #17337922; }
.rule-list { overflow-y: auto; flex: 0 1 auto; min-height: 46px; padding: 11px 12px 1px; }
.rule-list:empty { display: none; }
.rule { display: grid; align-items: center; gap: 7px; grid-template-columns: 28px minmax(0, 4fr) 104px minmax(0, 5fr) 26px; margin-bottom: 7px; }
.rule.sort { grid-template-columns: 20px minmax(0, 1fr) 116px auto 26px; }
.raw { padding: 3px 7px; margin-bottom: 8px; color: #586282; background: #f6f7fc; border-radius: 5px; white-space: nowrap; }
.raw code { flex: 1; }
.position { color: var(--muted); font-size: 11px; text-align: center; }
.rule :deep(.ep-select__wrapper) { min-height: 28px; }
.rule :deep(.ep-select) { min-width: 0; }
.rule input, .rule select { min-width: 0; flex: 1; width: 100%; font-size: 12px; color: var(--text); background: white; height: 28px; padding: 0 7px; border: 1px solid var(--ep-border-color); border-radius: 4px; }
.rule input:focus, .rule select:focus { outline: none; border-color: var(--accent); }
.rule input::placeholder { color: #8d95ad; }
.move { gap: 0; }
.clause-panel .remove:hover { color: #bb324e; background: #fdf1f3; }
.add-row { padding: 2px 12px 9px; }
.clause-panel .add { color: var(--accent-dark); }
.preview { margin: 0 12px; padding: 8px 10px; align-items: baseline; border-radius: 5px; color: var(--muted); background: #f5f6fb; font-size: 12px; line-height: 18px; }
.preview b { font: bold 12px Consolas, monospace; white-space: nowrap; color: var(--accent-dark); }
.preview code { white-space: pre-wrap; overflow-wrap: anywhere; color: #304061; max-height: 70px; overflow-y: auto; }
.invalid { color: #ad4421; }
footer { padding: 10px 12px; }
.clause-panel .draft { border-color: #d9dcec; padding-inline: 10px; }
.clause-panel .apply { padding-inline: 12px; color: white; background: #147c5a; }
.clause-panel .apply:enabled:hover { background: #086b48; color: white; }
@container (max-width: 455px) {
  .rule { grid-template-columns: 26px minmax(0, 1fr) 99px 25px; }
  .operands { grid-row: 2; grid-column: 2/4; }
  .rule.sort { grid-template-columns: 18px minmax(0, 1fr) auto 25px; }
  .sort .segmented { grid-row: 2; grid-column: 2; }
  header { flex-wrap: wrap; }
}
</style>
