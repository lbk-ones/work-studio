<script lang="ts">
// Keep only a concise baseline for this query tab. Neither plans nor SQL
// are persisted; a closed tab can be collected immediately.
const pins = new WeakMap<object, {
  session: string; engine: string; scope: string; time: string; format: string; nodes: PlanSummary[]
}>()
</script>

<script setup lang="ts">
import { computed, ref, shallowRef } from 'vue'
import { Diff, ListTree, Pin, X } from 'lucide-vue-next'
import type { Tab } from './workspace'
import type { Result } from './paging'
import { compareNodes, parsePlan, type PlanSummary } from './queryPlan'

const props = defineProps<{ tab: Tab; result: Result; engine: string; sessionId: string }>()
const emit = defineEmits<{ raw: [] }>()
const current = ref(0)
const deltaOnly = ref(false)
const scope = JSON.stringify(props.result.scope)
const plan = computed(() => {
  const { pages, cursor, warning } = props.result
  const first = pages[0]?.response
  return parsePlan({
    columns: first?.columns || [], rows: pages.slice(0, 301).flatMap(p => p.response.rows).slice(0, 301),
    truncated: pages.some(p => p.response.truncated),
  }, !!(cursor || warning || pages[0]?.number !== 1))
})
const pinned = shallowRef(pins.get(props.tab))
const base = computed(() => {
  const pin = pinned.value
  return pin?.engine === props.engine && pin.session === props.sessionId && pin.scope === scope && pin.format === plan.value.format ? pin : undefined
})
const compared = computed(() => base.value && !plan.value.notice ? compareNodes(plan.value.nodes, base.value.nodes) : undefined)
const active = computed(() => plan.value.nodes[current.value])
const maximum = computed(() => Math.max(1, ...plan.value.nodes.map(n => n.cost || 0)))
const format = new Intl.NumberFormat('zh-CN', { maximumFractionDigits: 4 })
function numeric(n?: number) { return n == null ? '—' : format.format(n) }
function delta(next?: number, before?: number) {
  if (next == null || before == null || next === before) return ''
  return (next > before ? '+' : '') + numeric(next - before)
}
const nodes = computed(() => plan.value.nodes.map((item, i) => {
  const old = compared.value?.aligned[i]
  const changed = !old || item.access !== old.access || item.depth !== old.depth || item.rows !== old.rows || item.cost !== old.cost
  return { item, i, old, changed }
}))
const visible = computed(() => compared.value && deltaOnly.value ? nodes.value.filter(n => n.changed) : nodes.value)
function pin() {
  if (plan.value.notice || !plan.value.nodes.length) return
  const snapshot = { session: props.sessionId, engine: props.engine, scope, time: new Date().toLocaleTimeString(),
    format: plan.value.format, nodes: plan.value.nodes.map(({ details, ...summary }) => summary) }
  pins.set(props.tab, snapshot)
  pinned.value = snapshot
  deltaOnly.value = false
}
function unpin() {
  pins.delete(props.tab)
  pinned.value = undefined
  deltaOnly.value = false
}
</script>

<template>
  <div class="query-plan">
    <header>
      <strong><ListTree :size="14" />{{ plan.format || '执行计划' }} · {{ plan.nodes.length }} 个节点</strong>
      <label v-if="['mysql', 'postgresql', 'highgo'].includes(engine)" title="再次点击编辑器的计划按钮后生效，不执行 ANALYZE。旧版 Agent 可能仍返回普通计划。">
        <input v-model="tab.explainJSON" type="checkbox" />下次获取 JSON 计划
      </label>
      <span class="push" />
      <template v-if="compared && base">
        <span>基准 {{ base.time }}</span>
        <button :aria-pressed="deltaOnly" @click="deltaOnly = !deltaOnly"><Diff :size="13" />仅变化</button>
      </template>
      <button v-if="plan.nodes.length && !plan.notice" @click="pin"><Pin :size="13" />{{ base ? '更新基准' : '设为基准' }}</button>
      <button v-if="pinned" title="清除本标签基准" aria-label="清除本标签基准" @click="unpin"><X :size="13" /></button>
    </header>
    <div v-if="result.requestedJSONPlan && (plan.format === '文本 EXPLAIN' || plan.format === 'MySQL 表格')" class="note" role="status">
      本次请求了 JSON 计划，实际返回普通计划。旧版 Agent 可能不支持此选项。
    </div>
    <div v-if="plan.notice" class="note warning" role="status">{{ plan.notice }} <button @click="emit('raw')">原始结果</button></div>
    <div v-if="plan.nodes.length" class="plan-body">
      <div class="tree">
        <div class="row labels"><span>操作 / 对象</span><span>访问方式或索引</span><span>估算行</span><span>估算成本</span></div>
        <button v-for="{ item, old, changed, i } in visible" :key="i" type="button" class="row"
          :aria-pressed="i === current" @click="current = i">
          <span :style="{ paddingLeft: Math.min(14, item.depth) * 13 + 'px' }" :title="[item.title, item.target].join(' ')">
            <i v-if="item.depth">└ </i><em v-if="compared && changed">{{ old ? '变' : '新' }}</em>{{ item.title }} <b>{{ item.target }}</b>
          </span>
          <span :title="item.access || '未提供'">{{ item.access || '—' }}</span>
          <span>{{ numeric(item.rows) }} <small v-if="old">{{ delta(item.rows, old.rows) }}</small></span>
          <span class="cost" :style="{ '--share': (item.cost || 0) / maximum * 100 + '%' }">
            {{ numeric(item.cost) }} <small v-if="old">{{ delta(item.cost, old.cost) }}</small>
          </span>
        </button>
        <p v-if="compared && !visible.length" class="note">当前节点与基准相同</p>
        <details v-if="compared?.removed.length" class="note">
          <summary>基准中另有 {{ compared.removed.length }} 个未匹配节点</summary>
          <p v-for="(old, i) in compared.removed" :key="i">{{ old.title }} · {{ old.target }} · {{ old.access }}</p>
        </details>
      </div>
      <div v-if="active" class="info">
        <strong>{{ active.title }} {{ active.target }}</strong>
        <p v-if="compared?.aligned[current]">基准 {{ compared.aligned[current]?.access }} · 行 {{ numeric(compared.aligned[current]?.rows) }} · 成本 {{ numeric(compared.aligned[current]?.cost) }}</p>
        <dl><template v-for="([key, value], i) in active.details" :key="i"><dt>{{ key }}</dt><dd>{{ value }}</dd></template></dl>
      </div>
    </div>
    <div v-if="plan.nodes.length" class="note">
      {{ compared ? '按操作和对象匹配，重复节点仅供参考。' : '设为基准后，在当前标签、连接和库中再次获取同格式计划即可比较。' }}
      估算成本取自数据库，不能相加或视作实际耗时。
    </div>
  </div>
</template>

<style scoped>
.query-plan { flex: 1; min-width: 0; min-height: 0; overflow: auto; display: flex; flex-direction: column; background: white; color: var(--text); font-size: 12px; container-type: inline-size; }
header, header strong, label, button { display: flex; align-items: center; gap: 5px; }
header { padding: 5px 10px; flex: none; gap: 9px; flex-wrap: wrap; border-bottom: 1px solid var(--line); }
header strong { color: var(--accent-dark); }
header label, .note, dt { color: var(--muted); }
input { accent-color: var(--accent); margin: 0; }
button { background: none; border: 0; color: inherit; font: inherit; padding: 4px 6px; border-radius: 5px; }
button:hover { background: #f3f4f9; }
button[aria-pressed=true] { background: #eeeefc; color: var(--accent-dark); }
.push { flex: 1; }
.plan-body { flex: 1; min-height: 90px; display: grid; grid-template-columns: minmax(0, 1fr) minmax(200px, 26%); }
.tree, .info { overflow: auto; min-height: 0; }
.row { display: grid; width: 100%; min-width: 545px; gap: 8px; border-bottom: 1px solid #edf0f6; border-radius: 0; text-align: left; padding: 7px 10px;
  grid-template-columns: minmax(175px, 2.2fr) minmax(95px, 1fr) minmax(85px, 1fr) minmax(95px, 1fr); font-variant-numeric: tabular-nums; }
.row > span { white-space: nowrap; text-overflow: ellipsis; overflow: hidden; }
.row > span:nth-child(n+3) { text-align: right; }
.labels { background: #f7f8fc; color: var(--muted); position: sticky; top: 0; z-index: 1; }
.row em { background: #ffe8ce; color: #9c5311; border-radius: 3px; padding: 1px 3px; margin-right: 5px; font-style: normal; }
.row i { color: var(--muted); font-style: normal; }
.cost { background: linear-gradient(90deg, #8673f52a var(--share), transparent var(--share)); }
small { color: #9f591e; }
.info { border-left: 1px solid var(--line); padding: 10px 12px; overflow-wrap: anywhere; }
dt { font-size: 11px; }
dd { margin: 2px 0 8px; white-space: pre-wrap; }
.note { padding: 6px 10px; line-height: 1.45; flex: none; font-size: 11px; }
.warning { background: #fff6e8; color: #92551c; display: flex; align-items: center; }
.warning button { color: var(--accent-dark); }
@container (max-width: 760px) { .plan-body { grid-template-columns: minmax(0,1fr); grid-template-rows: minmax(90px, 1fr) minmax(60px, .5fr); min-height: 165px; } .info { border-top: 1px solid var(--line); } }
</style>
