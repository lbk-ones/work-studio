<script setup lang="ts">
import { computed, inject, ref, watch } from 'vue'
import { AlertTriangle, ChevronLeft, ChevronRight, KeyRound } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { errorText, useStudio } from '../studio'
import { db, DatabaseError, type Profile } from './api'
import { qualified } from './dialect'
import { fieldChanged, type GridField } from './gridEdit'
import type { DraftSource, GridDraft } from './gridDraft'
import { isProduction } from './production'

const props = defineProps<{
  profile: Profile
  source: DraftSource
  plan: ReturnType<GridDraft['plan']>
  disabled: boolean
}>()
const emit = defineEmits<{
  running: [active: boolean]
  transaction: [active: boolean]
  close: []
  saved: []
  blocked: [reason: string]
}>()
const active = inject('databaseActive', ref(true))
const store = useStudio()
const { plan, source } = props
const { table, inTransaction } = source
const target = qualified(source.engine, table, true)
const production = computed(() => isProduction(props.profile))
const typed = ref('')
watch([active, production], () => { typed.value = '' })
const saving = ref(false)
const problem = ref('')
const blocked = ref(false)
const enabled = computed(() => active.value && !props.disabled && !saving.value && !blocked.value &&
  !props.profile.readOnly && (!production.value || typed.value === table.name))
const labels = { insert: '新增', update: '修改', delete: '删除' }
const index = ref(0)
const selected = computed(() => plan.entries[index.value])
const fields = computed(() => selected.value.item.fields.filter(f =>
  selected.value.item.mode !== 'update' || f.column.primaryKey || fieldChanged(f)))
const page = ref(0)
const pageSize = 40
const visible = computed(() => fields.value.slice(page.value * pageSize, (page.value+1)*pageSize))
function choose(at: number) {
  index.value = at
  page.value = 0
}
function display(value?: string | null) {
  return value === undefined ? '—' : value === null ? 'NULL' : value === '' ? "''" : value
}
function next(field: GridField) {
  if (selected.value.item.mode === 'delete') return '—'
  return field.kind === 'value' ? display(field.text) : field.kind === 'default' ? 'DEFAULT' : 'NULL'
}
function preventRetry(message: string) {
  blocked.value = true
  problem.value = message
  emit('blocked', message)
}
async function save() {
  if (!enabled.value || props.plan !== plan || props.source !== source) return
  typed.value = ''
  saving.value = true
  emit('running', true)
  problem.value = ''
  try {
    const response = await db.run(source.sessionId, plan.request)
    if (response.inTransaction !== inTransaction) emit('transaction', response.inTransaction)
    if (response.affected !== plan.entries.length || response.inTransaction !== inTransaction) {
      preventRetry('驱动报告的影响行数或事务状态与预期不符。请核对事务和表数据，避免重复提交。')
      return
    }
    store.tell('已写入 ' + response.affected + ' 条变更' + (inTransaction ? '，当前事务尚未提交' : ''))
    saving.value = false
    emit('running', false)
    emit('saved')
  } catch (err) {
    const message = errorText(err)
    const failure = Number(message.match(/第 (\d+) 条变更失败/)?.[1])
    if (failure && failure <= plan.entries.length) choose(failure-1)
    if (message.includes('不支持的数据库操作')) {
      preventRetry('该 Agent 尚不支持网格变更，请升级后重新编辑。')
    } else if (err instanceof DatabaseError && !err.result.lost) {
      if (err.result.inTransaction !== inTransaction) emit('transaction', err.result.inTransaction)
      // Only a definite rollback permits correcting a value and resubmitting.
      if (message.includes('已回滚本次变更') && err.result.inTransaction === inTransaction && err.result.sqlState !== '40001')
        problem.value = message
      else preventRetry(message)
    } else preventRetry('提交结果未知，请核对表数据和事务状态，避免重复提交。' + message)
  } finally {
    if (saving.value) { saving.value = false; emit('running', false) }
  }
}
</script>

<template>
  <Modal v-if="active" title="核对网格变更" width="min(920px, calc(100vw - 44px))" :busy="saving" @close="emit('close')">
    <div class="grid-review">
      <div class="target" :class="{ production }">
        <b>{{ production ? '生产环境 · ' : '' }}{{ profile.name }}</b>
        <code>{{ target }}</code>
        <span>{{ inTransaction ? '写入当前事务，仍需手动提交' : '全部成功后一次提交' }}</span>
      </div>
      <p v-if="problem" role="alert"><AlertTriangle :size="15" />{{ problem }}</p>
      <div class="body">
        <label>变更记录（{{ plan.entries.length }}）
          <select :value="index" size="9" aria-label="待提交记录" @change="choose(Number(($event.target as HTMLSelectElement).value))">
            <option v-for="({ row, item }, i) in plan.entries" :key="row" :value="i">{{ i + 1 }} · {{ labels[item.mode] }} · 第 {{ row + 1 }} 行</option>
          </select>
        </label>
        <div class="columns">
          <div class="heading">
            <strong>{{ labels[selected.item.mode] }}第 {{ selected.row + 1 }} 行</strong>
            <template v-if="fields.length > pageSize">
              <button aria-label="上一页字段" :disabled="page === 0" @click="page--"><ChevronLeft :size="14" /></button>
              {{ page + 1 }} / {{ Math.ceil(fields.length / pageSize) }}
              <button aria-label="下一页字段" :disabled="(page+1) * pageSize >= fields.length" @click="page++"><ChevronRight :size="14" /></button>
            </template>
          </div>
          <div :key="index + '/' + page" class="records">
            <table>
              <thead><tr><th>字段</th><th>原值</th><th>新值</th></tr></thead>
              <tbody>
                <tr v-for="field in visible" :key="field.column.name">
                  <td><KeyRound v-if="field.column.primaryKey" :size="12" /> {{ field.column.name }}</td>
                  <td><div>{{ display(field.original) }}</div></td>
                  <td><div>{{ next(field) }}</div></td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>
      <b>参数化 SQL · 第 {{ index+1 }} 条</b>
      <pre>{{ selected.sql }}</pre>
      <label v-if="production" class="target production">
        生产环境 · 请输入表名 {{ table.name }} 确认
        <input v-model="typed" autocomplete="off" aria-label="输入生产表名确认" :disabled="saving || blocked" />
      </label>
    </div>
    <template #footer>
      <el-button :disabled="saving" @click="emit('close')">{{ blocked ? '关闭' : '返回编辑' }}</el-button>
      <el-button aria-label="确认网格变更" :type="production || plan.entries.some(e => e.item.mode === 'delete') ? 'danger' : 'primary'"
        :loading="saving" :disabled="!enabled" @click="save">
        确认{{ inTransaction ? '写入' : '提交' }} {{ plan.entries.length }} 条变更
      </el-button>
    </template>
  </Modal>
</template>

<style scoped>
.grid-review { font-size: 12px; display: flex; flex-direction: column; max-height: 67dvh; gap: 10px; overflow-y: auto; }
.target, .heading, p { display: flex; gap: 9px; align-items: center; flex-wrap: wrap; overflow-wrap: anywhere; }
.target, p { border-radius: 6px; padding: 9px 12px; background: #f3f1ff; color: #4c3fb0; }
.target span, .target input { margin-left: auto; }
.production, p { background: #fff0f2; color: #a8223b; }
.target input { border: 1px solid #ddacb5; border-radius: 5px; padding: 6px; color: inherit; }
.body { display: grid; grid-template-columns: minmax(142px,20%) 1fr; gap: 10px; min-height: 125px; }
.body label, .columns { display: flex; flex-direction: column; min-width: 0; gap: 6px; min-height: 0; }
.body label { font-weight: 600; }
select, .records { border-radius: 6px; border: 1px solid var(--line); flex: 1; min-height: 0; }
select { color: var(--text); font-size: 12px; }
option { padding: 7px 5px; }
option:checked { color: #4c3fb0; background: #edeaff; }
.heading strong { margin-right: auto; }
.heading button { display: grid; place-items: center; padding: 3px; border: 0; border-radius: 4px; color: #4c3fb0; }
.heading button:disabled { opacity: .45; }
.records { overflow: auto; max-height: 29dvh; }
table { width: 100%; table-layout: fixed; text-align: left; border-spacing: 0; }
th, td { border-bottom: 1px solid var(--line); padding: 7px; overflow-wrap: anywhere; vertical-align: top; }
th { position: sticky; top: 0; background: #f2f4fa; }
th:first-child { width: 27%; }
td:last-child { background: #f3fbf8; }
td div, pre { white-space: pre-wrap; font-family: Consolas, monospace; max-height: 110px; overflow: auto; }
pre { min-height: 46px; margin: 0; border-radius: 5px; padding: 9px; background: #f5f6fb; overflow-wrap: anywhere; }
</style>
