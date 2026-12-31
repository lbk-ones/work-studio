<script setup lang="ts">
import ProductionCheck from './ProductionCheck.vue'
import { useProductionCheck } from './useProductionCheck'
import { computed, ref, watch } from 'vue'
import { Check, X } from 'lucide-vue-next'
import { keyTypes, validateKeyChange, type RedisChange, type RedisRow, type RedisType } from './redisKey'

const props = defineProps<{
  op: RedisChange['op']
  name: string
  type?: RedisType
  ttl?: number
  row?: RedisRow
  busy: boolean
  saving: boolean
}>()
const emit = defineEmits<{ save: [change: RedisChange]; cancel: [] }>()
const labels = { create: '新建键', update: '修改值', add: '添加成员', remove: '移除成员', expire: '设置有效期', rename: '重命名键' }
const name = ref(props.name)
const type = ref<RedisType>(props.type ?? 'string')
const field = ref(props.row?.field ?? '')
const value = ref(props.row?.value ?? '')
const score = ref(props.row?.score ?? '0')
const seconds = ref(props.ttl && props.ttl > 0 ? props.ttl : 3600)
const unit = ref(props.op === 'expire' ? 1 : 0)
const hasValue = ['create', 'add', 'update'].includes(props.op)
const error = ref('')
watch(type, next => {
  if (next === 'stream' && !value.value) value.value = '{\n  "message": ""\n}'
})
const operation = computed<RedisChange>(() => {
  const op = props.op
  const change: RedisChange = { op, key: op === 'create' ? name.value : props.name, type: type.value }
  if (op === 'rename') change.newKey = name.value
  if (op === 'expire' || op === 'create') change.ttl = unit.value ? unit.value * seconds.value : -1
  if (hasValue) {
    change.value = value.value
    if (type.value === 'zset') change.score = score.value.trim()
    if (type.value === 'hash') change.field = field.value
  }
  if (props.row) {
    change.previous = props.row.value
    change.field = props.row.field
    if (type.value === 'zset') change.previousScore = props.row.score
  }
  return change
})
const { productionName, typedName, verified } = useProductionCheck(operation)
function save() {
  if (!verified.value || props.busy || props.saving) return
  error.value = validateKeyChange(operation.value)
  if (!error.value) emit('save', operation.value)
}
</script>

<template>
  <el-form class="redis-form" label-position="top" :disabled="saving" @submit.prevent="save">
    <header><b>{{ op === 'create' ? '键与初始值' : labels[op] }}</b>
      <el-button text aria-label="取消编辑" @click="emit('cancel')"><X :size="16" /></el-button>
    </header>
    <div class="fields">
      <div v-if="op === 'create' || op === 'rename'" class="key-field">
        <el-form-item :label="op === 'create' ? '键名' : '新键名'">
          <el-input v-model="name" :aria-label="op === 'create' ? '键名' : '新键名'" placeholder="例如 user:1001" clearable />
        </el-form-item>
        <el-form-item v-if="op === 'create'" label="数据类型">
          <el-select v-model="type" aria-label="数据类型">
            <el-option v-for="item in keyTypes" :key="item" :value="item" :label="item.toUpperCase()" />
          </el-select>
        </el-form-item>
      </div>
      <p v-if="op === 'rename'" class="hint">保留当前值与有效期。新键名已存在时会取消重命名。</p>
      <el-form-item v-if="op === 'expire' || op === 'create'" label="有效期">
        <div class="ttl-input">
          <el-input-number v-if="unit" v-model="seconds" aria-label="有效期时长" :min="1" :max="Math.floor(2147483647 / unit)" :precision="0" controls-position="right" />
          <el-select v-model="unit" aria-label="有效期单位">
            <el-option label="永久" :value="0" />
            <el-option label="秒" :value="1" /><el-option label="分钟" :value="60" />
            <el-option label="小时" :value="3600" /><el-option label="天" :value="86400" />
          </el-select>
          <small>{{ unit ? '从保存时开始计算' : '不自动过期' }}</small>
        </div>
      </el-form-item>
      <template v-if="hasValue">
        <el-form-item v-if="type === 'hash'" label="字段名">
          <el-input v-model="field" :disabled="op === 'update'" aria-label="字段名" placeholder="例如 name" />
        </el-form-item>
        <el-form-item v-if="type === 'zset'" label="分值">
          <el-input v-model="score" aria-label="分值" placeholder="例如 12.5" />
        </el-form-item>
        <el-form-item :label="type === 'stream' ? '消息字段（JSON）' : type === 'list' && row ? '值 · 下标 ' + row.field : '值'">
          <el-input v-model="value" type="textarea" aria-label="键值" spellcheck="false" :autosize="{ minRows: 6, maxRows: 20 }"
            :placeholder="type === 'stream' ? '请输入非空 JSON 对象' : '输入文本或 JSON，允许空字符串'" />
        </el-form-item>
        <p v-if="type === 'stream'" class="hint">消息 ID 由 Redis 生成。字段值按字符串保存。</p>
        <p v-else-if="op === 'add' && type === 'list'" class="hint">新元素将追加到列表末尾。</p>
        <p v-else-if="op === 'update'" class="hint">仅修改当前值，保留原有有效期。</p>
      </template>
      <template v-if="op === 'remove'">
        <p>确定移除该成员？移除最后一个成员时，Redis 可能同时删除此键。</p>
        <pre>{{ row?.field ? row.field + ' · ' : '' }}{{ row?.value }}</pre>
      </template>
      <ProductionCheck v-if="productionName" v-model="typedName" :name="productionName" :disabled="busy || saving" />
      <p v-if="error" role="alert">{{ error }}</p>
    </div>
    <footer>
      <el-button @click="emit('cancel')">取消</el-button>
      <el-button native-type="submit" :type="op === 'remove' ? 'danger' : 'primary'" :loading="saving" :disabled="busy || !verified">
        <Check :size="14" />{{ op === 'remove' ? '确认移除' : op === 'create' ? '创建键' : '保存' }}
      </el-button>
    </footer>
  </el-form>
</template>

<style scoped>
.redis-form { background: white; border: 1px solid var(--line); border-radius: 9px; overflow: auto; min-height: 0; }
.redis-form header, .redis-form footer { display: flex; align-items: center; padding: 10px 18px; gap: 8px; }
.redis-form header { justify-content: space-between; border-bottom: 1px solid var(--line); font-size: 14px; }
.redis-form footer { justify-content: flex-end; border-top: 1px solid var(--line); position: sticky; bottom: 0; background: white; z-index: 1; }
.redis-form footer :deep(.ep-button + .ep-button) { margin: 0; }
.fields { padding: 18px; display: grid; gap: 16px; grid-template-columns: minmax(0, 1fr); }
.key-field, .ttl-input { display: flex; gap: 10px; align-items: center; flex-wrap: wrap; }
.key-field > :first-child { flex: 1; min-width: 180px; }
.key-field .ep-select { width: 134px; }
.ttl-input .ep-select { width: 98px; }
.redis-form :deep(.ep-textarea__inner), pre { font: 13px/1.7 Consolas, monospace; }
.redis-form :deep(.ep-textarea__inner) { padding: 12px; }
.hint, small { color: var(--muted); font-size: 12px; margin: 0; }
pre { max-height: 230px; white-space: pre-wrap; overflow-wrap: anywhere; overflow: auto; }
[role=alert] { color: #ac2844; }
</style>
