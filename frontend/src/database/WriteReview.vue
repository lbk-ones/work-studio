<script setup lang="ts">
import { computed, ref, shallowRef } from 'vue'
import { ShieldAlert, ScanEye } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { errorText } from '../studio'
import type { Response } from './api'
import type { Statement } from './sqlScript'
import { reviewWrites } from './writeReview'

const props = defineProps<{
  engine: string; name: string; destination: string; production: boolean; native: boolean
  writes: Statement[]; total: number; transaction: boolean; origin?: string
  valid: () => boolean; run: () => void; read: (sql: string) => Promise<Response>
}>()
const emit = defineEmits<{ close: [], stop: [] }>()
const review = reviewWrites(props.engine, props.writes, props.total === 1, props.production, props.name)
// Typing the target or inspecting a sample must not rebuild a large script.
const script = computed(() => props.writes.map(s => s.sql).join(';\n\n'))
const noPreview = computed(() => !props.native && props.writes.some(s => ['UPDATE','DELETE','WITH'].includes(s.verb)))
const confirmation = ref('')
const loading = ref(false)
const match = ref('')
const sample = shallowRef<Response>()
const problem = ref('')
const ready = computed(() => !loading.value && (!review.confirmation || confirmation.value === review.confirmation))
const visibleColumns = computed(() => sample.value?.columns.slice(0, 40) ?? [])
async function preview(count: boolean) {
  if (loading.value || !review.preview) return
  loading.value = true
  problem.value = ''
  try {
    if (!props.valid()) throw new Error('目标或 SQL 已变化，请重新发起执行。')
    const page = await props.read(count ? review.preview.count : review.preview.sample)
    if (count) {
      const value = page.rows[0]?.[0]
      if (value == null || page.truncated || !/^\d+$/.test(value)) throw new Error('不能确认命中数量。')
      match.value = Number(value) > 10000 ? '超过 10,000 行' : value + ' 行'
    } else sample.value = page
  } catch (error) { problem.value = errorText(error) }
  finally { loading.value = false }
}
function submit() {
  if (!ready.value) return
  emit('close')
  props.run()
}
</script>

<template>
  <Modal :title="production ? '生产环境 · 确认写入' : native ? '确认执行命令' : '确认执行 SQL'" :busy="loading" wide @close="emit('close')">
    <div class="review">
      <strong :class="{ prod: production }"><ShieldAlert :size="15" />{{ destination }}</strong>
      <p v-if="origin" class="risk">脚本来自 {{ origin }}。请核对当前执行范围。</p>
      <p>共 {{ total }} 条语句，有 {{ writes.length }} 条可能修改数据或结构。{{ transaction ? '已开启事务，部分 DDL 会隐式提交。' : '当前为自动提交模式，已执行的修改可能无法撤销。' }}</p>
      <p v-for="risk in review.warnings" :key="risk" class="risk">{{ risk }}</p>
      <pre aria-label="即将执行的写入">{{ script }}</pre>
      <template v-if="review.preview">
        <div class="tools">
          <el-button size="small" :disabled="loading" @click="preview(false)"><ScanEye :size="14" />查看命中样例</el-button>
          <el-button size="small" :disabled="loading" @click="preview(true)">统计命中行</el-button>
          <b v-if="match">当前条件命中 {{ match }}</b>
        </div>
        <small>只读查询可能扫描大表，最多统计 10,001 行。预览与实际写入间数据可能变化，未计触发器和级联影响。</small>
        <template v-if="sample">
          <small v-if="review.preview.changes.length">计划赋值　{{ review.preview.changes.map(c => c.column + ' → ' + c.after).join('，') }}</small>
          <div v-if="sample.rows.length" class="sample">
            <table>
              <thead><tr><th v-for="(c, i) in visibleColumns" :key="i">{{ c.name }}</th></tr></thead>
              <tbody><tr v-for="(row, i) in sample.rows.slice(0, 10)" :key="i">
                <td v-for="(cell, j) in row.slice(0, 40)" :key="j">{{ cell == null ? 'NULL' : cell.length > 100 ? cell.slice(0, 100) + '…' : cell }}</td>
              </tr></tbody>
            </table>
          </div>
          <small>{{ sample.rows.length ? '仅展示修改前样例，最多 10 行、40 列，每格 100 字符。' : '当前没有命中记录。' }}{{ sample.truncated ? '部分值已截断。' : '' }}</small>
        </template>
      </template>
      <small v-else-if="noPreview">此语句或方言不适用自动预览，请先手动核对条件。</small>
      <p v-if="problem" class="risk" role="alert">{{ problem }}</p>
      <label v-if="review.confirmation" class="risk">
        生产环境，请输入 <b>{{ review.confirmation }}</b> 确认目标
        <el-input v-model="confirmation" autocomplete="off" spellcheck="false" aria-label="确认生产写入目标" @keydown.enter.stop />
      </label>
    </div>
    <template #footer>
      <el-button v-if="loading" @click="emit('stop')">停止预览</el-button>
      <el-button v-else @click="emit('close')">取消</el-button>
      <el-button :type="production || review.warnings.length ? 'danger' : 'primary'" :disabled="!ready" @click="submit">执行</el-button>
    </template>
  </Modal>
</template>

<style scoped>
.review { display: grid; gap: 10px; grid-template-columns: minmax(0, 1fr); color: #454b68; font-size: 13px; overflow-wrap: anywhere; max-height: 62vh; overflow: auto; padding-right: 4px; }
.review p, pre { margin: 0; }
strong, .tools { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
.prod, .risk { color: #ae361a; }
.risk b { user-select: text; white-space: pre-wrap; }
.risk :deep(.ep-input) { margin-top: 7px; }
pre, .sample { border-radius: 6px; max-height: 23vh; overflow: auto; background: #f5f6fa; font-size: 12px; }
pre { white-space: pre-wrap; padding: 10px; user-select: text; }
table { border-spacing: 0; }
td, th { padding: 5px 8px; border-bottom: 1px solid #e2e5ef; text-align: left; white-space: pre; user-select: text; }
th { position: sticky; top: 0; background: #ebedf7; }
small { line-height: 1.55; color: #626a85; font-size: 12px; }
</style>
