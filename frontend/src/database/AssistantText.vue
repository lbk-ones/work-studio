<script setup lang="ts">
import { computed } from 'vue'
import { assistantText } from './assistantText'
const props = defineProps<{ text: string }>()
const blocks = computed(() => assistantText(props.text))
</script>

<template>
  <template v-for="(block, index) in blocks" :key="index">
    <div v-if="block.kind === 'table'" class="data">
      <table>
        <thead><tr><th v-for="(label, i) in block.headers" :key="i">{{ label }}</th></tr></thead>
        <tbody><tr v-for="(row, i) in block.rows" :key="i"><td v-for="(value, j) in row" :key="j">{{ value }}</td></tr></tbody>
      </table>
    </div>
    <p v-else :class="{ heading: block.kind === 'heading' }"><template v-for="(item, i) in block.fragments" :key="i"><strong v-if="item.kind === 'strong'">{{ item.text }}</strong><code v-else-if="item.kind === 'code'">{{ item.text }}</code><template v-else>{{ item.text }}</template></template></p>
  </template>
</template>

<style scoped>
p { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; }
.heading { font-size: 14px; font-weight: 650; }
code { padding: 1px 4px; border-radius: 4px; background: #f1f2f8; color: var(--accent-dark); font-size: 12px; }
.data { overflow: auto; max-height: min(340px, 38vh); border: 1px solid var(--line); border-radius: 7px; }
table { border-collapse: separate; border-spacing: 0; width: 100%; text-align: left; font-size: 12px; }
th { position: sticky; top: 0; background: #f1f3fa; font-weight: 600; }
th, td { padding: 5px 9px; vertical-align: top; min-width: 66px; max-width: 260px; overflow-wrap: anywhere; }
td { border-top: 1px solid var(--line); }
tbody tr:nth-child(even) { background: #fafbfe; }
</style>
