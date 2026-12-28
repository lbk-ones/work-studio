<script setup lang="ts">
import { ElDropdown, ElDropdownItem, ElDropdownMenu } from 'element-plus'
import { PanelsTopLeft } from 'lucide-vue-next'
import type { SQLTemplate } from './sqlTemplates'

defineProps<{ items: SQLTemplate[], native: boolean, disabled: boolean }>()
const emit = defineEmits<{ choose: [item: SQLTemplate] }>()
</script>

<template>
  <ElDropdown v-if="items.length" trigger="click" placement="bottom-start" :max-height="336" :disabled="disabled">
    <button type="button" class="db-btn" :disabled="disabled" :title="(native ? '命令' : 'SQL ') + '模板，插入后用 Tab 依次填写'"
      :aria-label="native ? '命令模板' : 'SQL 模板'">
      <PanelsTopLeft :size="14" /><span class="label">模板</span>
    </button>
    <template #dropdown>
      <ElDropdownMenu>
        <ElDropdownItem v-for="(item, index) in items" :key="item.label" :divided="index > 0 && item.label === 'sel'"
          @click="emit('choose', item)">
          <span class="template-label">{{ item.detail }}</span><code class="template-key">{{ item.label }}</code>
        </ElDropdownItem>
      </ElDropdownMenu>
    </template>
  </ElDropdown>
</template>

<style scoped>
.template-label { min-width: 154px; font-size: 12px; }
.template-key { margin-left: auto; padding-left: 16px; color: var(--muted); font-size: 11px; }
@container (max-width: 1040px) {
  .label { display: none; }
}
</style>
