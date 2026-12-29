<script setup lang="ts">
import { RefreshCw, Search } from 'lucide-vue-next'

const query = defineModel<string>('query', { required: true })
const filtered = defineModel<boolean>('filtered', { required: true })
defineProps<{
  label: string
  filterLabel: string
  count: number
  filterCount: number
  placeholder: string
  loading?: boolean
  disabled?: boolean
}>()
defineEmits<{ refresh: [] }>()
</script>

<template>
  <div class="remote-toolbar">
    <el-radio-group v-model="filtered" class="filters" :disabled="disabled" :aria-label="label + '筛选'">
      <el-radio-button :value="false">{{ label }}<span>{{ count }}</span></el-radio-button>
      <el-radio-button :value="true">{{ filterLabel }}<span>{{ filterCount }}</span></el-radio-button>
    </el-radio-group>
    <div class="search">
      <el-input v-model="query" clearable :prefix-icon="Search" :placeholder="placeholder" :aria-label="placeholder" :disabled="disabled" />
      <el-button class="icon-button" title="刷新" aria-label="刷新" :disabled="disabled" :loading="loading" @click="$emit('refresh')">
        <RefreshCw v-if="!loading" :size="15" />
      </el-button>
    </div>
  </div>
</template>

<style scoped lang="scss">
.remote-toolbar, .search { display: flex; align-items: center; }
.remote-toolbar { gap: 12px; justify-content: space-between; flex-wrap: wrap; }
.filters span { margin-left: 8px; font-size: 11px; font-variant-numeric: tabular-nums; }
.search { gap: 8px; }
.search .ep-input { width: 245px; }
</style>
