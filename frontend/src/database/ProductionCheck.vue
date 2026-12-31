<script setup lang="ts">
defineProps<{ name: string; disabled?: boolean }>()
const value = defineModel<string>({ required: true })
</script>
<template>
  <label class="target-check">
    <span>生产环境，请输入连接名 <b>{{ name }}</b> 确认写入</span>
    <el-input v-model="value" autocomplete="off" :disabled="disabled" aria-label="确认生产连接名" @keydown.enter.prevent.stop />
  </label>
</template>
<style scoped>
.target-check { display: grid; gap: 6px; color: #af3619; margin: 6px 0; font-size: 13px; overflow-wrap: anywhere; }
.target-check b { white-space: pre-wrap; user-select: text; }
</style>
