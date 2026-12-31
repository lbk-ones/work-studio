<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { baseTable, objectKey } from './dialect'
import type { DBObject, Response } from './api'
import { assistantFields, assistantName, type AssistantPick } from './assistant'

const props = defineProps<{
  tables: DBObject[]; blocked: boolean
  loadDescription: (table: DBObject) => Promise<Response>
}>()
const picks = defineModel<AssistantPick[]>({ required: true })
const emit = defineEmits<{ reading: [value: boolean] }>()
const filter = ref(''), reading = ref(''), open = ref(picks.value.length > 0)
const caption = (table: DBObject) => [table.catalog, table.schema, table.name].filter(Boolean).join(' / ')
const selected = computed(() => new Set(picks.value.map(v => objectKey(v.table))))
const repeated = (name: string) => picks.value.some(v => v.table.name === name)
const count = computed(() => picks.value.reduce((n, item) => n + (item.fields || []).filter(c => c.include).length, 0))
const candidates = computed(() => {
  const query = filter.value.toLowerCase().trim()
  return props.tables.filter(v => baseTable(v) && assistantName(v.name) &&
    !selected.value.has(objectKey(v)) && (!query || caption(v).toLowerCase().includes(query))).slice(0, 40)
})
function visible(item: AssistantPick) {
  const term = item.filter.trim().toLowerCase()
  return (item.fields || []).filter(col => !term || col.name.toLowerCase().includes(term)).slice(0, 48)
}
function choose(table: DBObject) {
  if (picks.value.length >= 8 || reading.value || repeated(table.name) || !candidates.value.includes(table)) return
  picks.value = [...picks.value, { table, filter: '' }]
}
function remove(item: AssistantPick) {
  if (!reading.value) picks.value = picks.value.filter(t => t !== item)
}
let alive = true
onBeforeUnmount(() => { alive = false })
async function fields(item: AssistantPick) {
  if (props.blocked || reading.value || !picks.value.includes(item)) return
  reading.value = objectKey(item.table)
  emit('reading', true)
  item.error = ''
  try {
    const reply = await props.loadDescription(item.table)
    if (!alive || !picks.value.includes(item)) return
    if (reply.error || reply.lost || reply.resetRequired || reply.truncated || reply.more || reply.cursor)
      throw new Error()
    item.fields = assistantFields(reply.columns || [])
  } catch {
    if (alive) item.error = '读取字段失败，仍可只发送表名。'
  } finally {
    reading.value = ''
    if (alive) emit('reading', false)
  }
}
</script>

<template>
  <section class="picker">
    <button type="button" class="toggle" :aria-expanded="open" aria-label="选择表和字段" @click="open = !open">
      {{ open ? '收起' : '选择' }}表和字段
      <span>已选 {{ picks.length }} / 8 张表 · {{ count }} / 64 个字段</span>
    </button>
    <template v-if="open">
      <small>仅列出对象树已加载的基础表。勾选后仅添加表名。要添加字段，请主动读取并逐项勾选名称、类型。库名、模式、注释、默认值和表中数据均不随结构发送。</small>
      <input v-model="filter" aria-label="筛选已加载的表" placeholder="筛选已加载的表，最多显示 40 项" maxlength="128" />
      <div v-if="candidates.length" class="choices">
        <label v-for="table in candidates" :key="objectKey(table)" class="check">
          <input type="checkbox" :aria-label="'添加表 ' + caption(table)" :checked="false"
            :disabled="!!reading || picks.length >= 8 || repeated(table.name)" @change="choose(table)" />
          {{ caption(table) }}
        </label>
      </div>
      <small v-else>没有其他可选的简单表名。可先在对象树中展开所需的表。</small>
      <small v-if="blocked">会话正在使用或处于事务中，暂不读取字段。</small>
      <article v-for="item in picks" :key="objectKey(item.table)">
        <div class="buttons">
          <strong>{{ item.table.name }}</strong>
          <small>{{ caption(item.table) }}</small>
          <span class="space" />
          <button v-if="!item.fields" type="button" :disabled="blocked || !!reading" @click="fields(item)">
            {{ reading === objectKey(item.table) ? '读取中' : '读取可选字段' }}
          </button>
          <button type="button" :disabled="!!reading" @click="remove(item)">移除表</button>
        </div>
        <small v-if="item.error" class="danger" role="alert">{{ item.error }}</small>
        <template v-if="item.fields?.length">
          <input v-if="item.fields.length > 48" v-model="item.filter" aria-label="筛选可选字段" placeholder="按名称筛选，最多显示 48 项" maxlength="128" />
          <div class="fields">
            <div v-for="col in visible(item)" :key="col.name" class="field">
              <label class="check">
                <input v-model="col.include" type="checkbox" :aria-label="'字段 ' + item.table.name + '.' + col.name"
                  :disabled="!col.include && count >= 64" @change="!col.include && (col.includeType = false)" />{{ col.name }}
              </label>
              <label v-if="col.type" class="check">
                <input v-model="col.includeType" type="checkbox" :disabled="!col.include" :aria-label="'类型 ' + item.table.name + '.' + col.name" />
                {{ col.type }}
              </label>
              <small v-else>仅名称</small>
            </div>
          </div>
        </template>
        <small v-else-if="item.fields">没有可添加的简单字段名。</small>
      </article>
    </template>
  </section>
</template>

<style scoped>
.picker { display: grid; gap: 9px; min-width: 0; }
.toggle { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 6px; }
.toggle span { font-size: 12px; color: var(--muted); }
.choices, .fields { display: grid; gap: 6px; max-height: 160px; overflow: auto; padding: 3px 0; }
.choices { grid-template-columns: repeat(auto-fit,minmax(min(255px, 100%), 1fr)); }
article { padding: 10px; border: 1px solid var(--line); border-radius: 7px; display: grid; gap: 7px; }
.field { display: grid; grid-template-columns: repeat(2,minmax(0, 1fr)); align-items: center; gap: 8px; }
</style>
