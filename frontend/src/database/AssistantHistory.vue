<script setup lang="ts">
import { computed, ref } from 'vue'
import { Trash2 } from 'lucide-vue-next'
import type { DatabaseAssistantThreadInfo } from '../../bindings/work-studio/internal/studio/models'

const props = defineProps<{ threads: DatabaseAssistantThreadInfo[]; current: string; busy: boolean }>()
const emit = defineEmits<{ open: [id: string]; remove: [item: DatabaseAssistantThreadInfo] }>()
const filter = ref(''), removing = ref('')
const items = computed(() => {
  const query = filter.value.trim().toLowerCase()
  return query ? props.threads.filter(t => t.title.toLowerCase().includes(query)) : props.threads
})
const time = new Intl.DateTimeFormat('zh-CN', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
</script>

<template>
  <section aria-label="历史对话">
    <el-input v-if="threads.length" v-model="filter" clearable aria-label="搜索对话" placeholder="搜索对话标题" maxlength="80" />
    <small>仅显示当前连接、库、模式和模型的对话。每个连接在本机加密保留最近 24 个对话，30 天未更新自动过期。</small>
    <p v-if="!busy && !items.length">{{ filter ? '没有匹配的对话。' : '这里还没有保存的对话。' }}</p>
    <div v-for="item in items" :key="item.id" class="entry" :class="{ active: current === item.id }">
      <el-button text class="entry-title" :disabled="busy" :title="item.title" @click="emit('open', item.id)">
        <strong class="truncate">{{ item.title }}</strong>
        <small>{{ current === item.id ? '当前 · ' : '' }}{{ item.count }} 轮 · {{ time.format(item.updatedAt) }}</small>
      </el-button>
      <el-button text :disabled="busy" :aria-label="'删除对话 ' + item.title" title="删除对话" @click="removing = item.id">
        <Trash2 :size="14" />
      </el-button>
      <div v-if="removing === item.id" class="buttons">
        <small>删除后无法恢复</small><span class="space" />
        <el-button text :disabled="busy" @click="removing = ''">取消</el-button>
        <el-button type="danger" plain :disabled="busy" @click="emit('remove', item)">删除对话</el-button>
      </div>
    </div>
  </section>
</template>

<style scoped>
section { display: grid; grid-template-columns: minmax(0,1fr); gap: 8px; }
.entry { display: grid; grid-template-columns: minmax(0,1fr) auto; align-items: center; padding: 3px; border-radius: 8px; }
.active { background: #f2f1ff; color: var(--accent-dark); }
.entry-title { height: auto; padding: 7px 8px; color: inherit; }
.entry-title :deep(> span) { width: 100%; display: grid; grid-template-columns: minmax(0,1fr); gap: 5px; text-align: left; }
strong { font-weight: 550; }
.buttons { grid-column: 1 / -1; padding: 4px; }
</style>
