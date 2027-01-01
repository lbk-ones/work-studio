<script setup lang="ts">
import { computed, ref } from 'vue'
import { assistantExamples, assistantScenes, sceneGroups, sceneLabel, type AssistantAction } from './assistantScenes'
import { matchesExample, matchesScene } from './assistantCommands'

defineProps<{ active: AssistantAction; hasQuestion: boolean }>()
const emit = defineEmits<{ select: [id: AssistantAction, example?: string] }>()
const filter = ref('')
const groups = computed(() => sceneGroups.map(group => ({
  ...group, actions: group.actions.filter(id => matchesScene(id, filter.value)),
})).filter(group => group.actions.length))
const examples = computed(() => assistantExamples.filter(item => matchesExample(item, filter.value)))
</script>

<template>
  <section class="gallery">
    <el-input v-model="filter" clearable aria-label="搜索场景" placeholder="搜索场景或示例，例如对账、留存、索引" maxlength="80" />
    <template v-for="group in groups" :key="group.name">
      <strong>{{ group.name }}</strong>
      <div class="cards">
        <el-button v-for="id in group.actions" :key="id" :title="assistantScenes[id].hint"
          :aria-pressed="active === id" @click="emit('select', id)">{{ sceneLabel(id) }}</el-button>
      </div>
    </template>
    <template v-if="examples.length">
      <strong>常用示例</strong>
      <small>{{ hasQuestion ? '点击示例会替换输入框中的问题，发送前可以继续编辑。' : '点击示例填入问题，改好后按 Enter 发送。' }}</small>
      <el-button v-for="example in examples" :key="example.label" class="example" text @click="emit('select', example.action, example.text)">
        <strong>{{ example.label }}</strong><span>{{ example.text }}</span>
      </el-button>
    </template>
    <small v-else-if="!groups.length">没有匹配的场景，可直接使用自由问答。</small>
  </section>
</template>

<style scoped>
.gallery { display: grid; grid-template-columns: minmax(0,1fr); align-content: start; gap: 9px; }
.example.ep-button { height: auto; white-space: normal; text-align: left; padding: 8px; }
.example.ep-button :deep(> span) { display: grid; justify-items: start; grid-template-columns: minmax(0,1fr); width: 100%; line-height: 1.6; font-size: 13px; }
.example span { font-size: 12px; color: var(--muted); }
@container (min-width: 405px) { .cards { grid-template-columns: repeat(3, minmax(0,1fr)); } }
</style>
