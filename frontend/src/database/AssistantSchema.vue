<script setup lang="ts">
import { computed } from 'vue'
import { baseTable, objectKey } from './dialect'
import type { DBObject } from './api'
import { assistantFieldLimit, assistantName, type AssistantPick } from './assistant'

const props = defineProps<{
  tables: DBObject[]; blocked: boolean; count: number
  reading: string; searching: boolean
}>()
const picks = defineModel<AssistantPick[]>({ required: true })
const emit = defineEmits<{ choose: [table: DBObject]; fields: [item: AssistantPick] }>()
const filter = defineModel<string>('filter', { required: true })
const caption = (table: DBObject) => [table.catalog, table.schema, table.name].filter(Boolean).join(' / ')
const selected = computed(() => new Set(picks.value.map(v => objectKey(v.table))))
const repeated = (name: string) => picks.value.some(v => v.table.name === name)
const candidates = computed(() => {
  const query = filter.value.toLowerCase().trim()
  const matches: DBObject[] = []
  for (const table of props.tables) {
    if (!baseTable(table) || !assistantName(table.name) || selected.value.has(objectKey(table))) continue
    if (query && !caption(table).toLowerCase().includes(query)) continue
    matches.push(table)
    if (matches.length === 40) break
  }
  return matches
})
const pageSize = 48
const groups = computed(() => picks.value.map(item => {
  const all = item.fields ?? []
  const term = item.filter.trim().toLowerCase()
  const matches = term ? all.filter(col => col.name.toLowerCase().includes(term)) : all
  const start = ((item.page || 1) - 1) * pageSize
  return { item, visible: matches.slice(start, start + pageSize), total: matches.length }
}))
function setAll(item: AssistantPick, include: boolean) {
  for (const col of item.fields || []) {
    col.include = include
    col.includeType = include && !!col.type
  }
}
function choose(table: DBObject) {
  if (picks.value.length >= 8 || props.reading || repeated(table.name) || !candidates.value.includes(table)) return
  emit('choose', table)
}
function remove(item: AssistantPick) {
  if (!props.reading) picks.value = picks.value.filter(t => t !== item)
}
</script>

<template>
  <section class="picker">
      <div class="buttons">
        <small>已选 {{ picks.length }} / 8 张表 · {{ count }} / {{ assistantFieldLimit }} 个字段</small>
        <el-button v-if="picks.length" link :disabled="!!reading" @click="picks = []">清空所选</el-button>
      </div>
      <small v-if="count > assistantFieldLimit" class="danger" role="alert">字段总数超过 {{ assistantFieldLimit }} 个，请取消部分字段后再发送。</small>
      <small>勾选表后自动读取并选中可用的字段名和类型，可逐项取消。库名、模式、注释、默认值和表中数据均不随结构发送。</small>
      <el-input v-model="filter" aria-label="搜索表" clearable placeholder="搜索当前库和已加载的表，最多显示 40 项" maxlength="128" />
      <small v-if="searching">正在搜索表名…</small>
      <div v-if="candidates.length" class="choices">
        <el-checkbox v-for="table in candidates" :key="objectKey(table)" class="wrap-check" :aria-label="'添加表 ' + caption(table)" :model-value="false"
          :disabled="!!reading || picks.length >= 8 || repeated(table.name)" @change="choose(table)">{{ caption(table) }}</el-checkbox>
      </div>
      <small v-else-if="!searching">{{ picks.length ? '没有其他匹配的表。' : '未找到可选的表。请修改搜索词或在对象树中展开所需的表。' }}</small>
      <small v-if="blocked">会话正在使用或处于事务中，暂不读取字段。</small>
      <article v-for="{ item, visible, total } in groups" :key="objectKey(item.table)">
        <div class="buttons">
          <strong>{{ item.table.name }}</strong>
          <small v-if="item.restored">上次选择 · 可移除后重新勾选以更新</small>
          <small v-else>{{ [item.table.catalog, item.table.schema].filter(Boolean).join(' / ') }}</small>
          <span class="space" />
          <el-button v-if="!item.fields" :disabled="blocked || !!reading" @click="emit('fields', item)">
            {{ reading === objectKey(item.table) ? '读取中' : '读取可选字段' }}
          </el-button>
          <el-button :disabled="!!reading" @click="remove(item)">移除表</el-button>
        </div>
        <small v-if="item.error" class="danger" role="alert">{{ item.error }}</small>
        <small v-if="item.skipped">已略过 {{ item.skipped }} 个名称复杂或重复的字段。</small>
        <template v-if="item.fields?.length">
          <div class="buttons">
            <el-button text @click="setAll(item, true)">全选字段</el-button>
            <el-button text @click="setAll(item, false)">清空字段</el-button>
          </div>
          <el-input v-if="item.fields.length > pageSize" v-model="item.filter" aria-label="筛选可选字段" placeholder="按字段名筛选" maxlength="128" @input="item.page = 1" />
          <div class="fields">
            <small v-if="!total">没有匹配的字段。</small>
            <div v-for="col in visible" :key="col.name" class="field">
              <el-checkbox class="wrap-check" v-model="col.include" :aria-label="'字段 ' + item.table.name + '.' + col.name"
                @change="col.includeType = col.include && !!col.type">{{ col.name }}</el-checkbox>
              <el-checkbox v-if="col.type" class="wrap-check" v-model="col.includeType" :disabled="!col.include"
                :aria-label="'类型 ' + item.table.name + '.' + col.name">{{ col.type }}</el-checkbox>
              <small v-else>仅名称</small>
            </div>
          </div>
          <div v-if="total > pageSize" class="buttons">
            <small>{{ item.page }} / {{ Math.ceil(total / pageSize) }} 页</small>
            <el-pagination v-model:current-page="item.page" :page-size="pageSize" :total="total" layout="prev, next"
              :aria-label="item.table.name + ' 字段分页'" />
          </div>
        </template>
        <small v-else-if="item.fields">{{ item.restored ? '上次只选了表名。' : '没有可添加的简单字段名。' }}</small>
      </article>
  </section>
</template>

<style scoped>
.picker { display: grid; grid-template-columns: minmax(0, 1fr); gap: 9px; min-width: 0; }
.choices, .fields { display: grid; gap: 6px; max-height: 160px; overflow: auto; padding: 3px 0; }
.choices { grid-template-columns: repeat(auto-fit,minmax(min(255px, 100%), 1fr)); }
article { padding: 10px; border: 1px solid var(--line); border-radius: 7px; display: grid; grid-template-columns: minmax(0, 1fr); gap: 7px; }
.field { display: grid; grid-template-columns: repeat(2,minmax(0, 1fr)); align-items: center; gap: 8px; }
</style>
