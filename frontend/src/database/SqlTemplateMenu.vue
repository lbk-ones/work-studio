<script setup lang="ts">
import { computed } from 'vue'
import { ElDropdown, ElDropdownItem, ElDropdownMenu } from 'element-plus'
import { PanelsTopLeft } from 'lucide-vue-next'
import type { SQLTemplate } from './sqlTemplates'

const props = defineProps<{ items: SQLTemplate[], native: boolean, disabled: boolean, target?: string }>()
const emit = defineEmits<{ choose: [item: SQLTemplate] }>()
const title = computed(() => {
  if (props.target === '') return '请先打开查询标签'
  if (props.target) return '插入模板到「' + props.target + '」'
  return (props.native ? '命令' : 'SQL ') + '模板，插入后用 Tab 依次填写'
})
</script>

<template>
  <ElDropdown v-if="items.length" trigger="click" placement="bottom-start" :max-height="336" :disabled="disabled">
    <button type="button" class="db-btn" :disabled="disabled" :title="title"
      :aria-label="native ? '命令模板' : 'SQL 模板'">
      <PanelsTopLeft :size="14" /><span class="label">模板</span>
    </button>
    <template #dropdown>
      <ElDropdownMenu>
        <ElDropdownItem v-if="target" disabled>
          <span class="template-target truncate" :title="target">插入到「{{ target }}」</span>
        </ElDropdownItem>
        <ElDropdownItem v-for="(item, index) in items" :key="item.label" :divided="index > 0 && item.label === 'sel'"
          @click="emit('choose', item)">
          <span class="template-label">{{ item.detail }}</span><code class="template-key">{{ item.label }}</code>
        </ElDropdownItem>
      </ElDropdownMenu>
    </template>
  </ElDropdown>
</template>

<style scoped>
.template-target { max-width: 280px; font-size: 12px; }
.template-label { min-width: 154px; font-size: 12px; }
.template-key { margin-left: auto; padding-left: 16px; color: var(--muted); font-size: 11px; }
@container (max-width: 1040px) {
  .label { display: none; }
}
</style>
