<script setup lang="ts">
import { ref } from 'vue'
import { ElPopover } from 'element-plus'
import { ALargeSmall, RotateCcw } from 'lucide-vue-next'
import { databaseFonts } from './sqlFont'
import { mod } from './sqlShortcuts'

const open = ref(false)
function resetAll() {
  for (const font of databaseFonts) font.size.value = font.defaultSize
}
</script>

<template>
  <ElPopover trigger="click" placement="bottom-end" :show-arrow="false" :offset="6" :persistent="false"
    width="min(340px, calc(100vw - 20px))" @before-enter="open = true" @before-leave="open = false">
    <template #reference>
      <el-button class="db-btn db-tools-trigger" :class="{ picked: open }" :aria-expanded="open"
        title="数据库字号设置" aria-label="数据库字号设置">
        <ALargeSmall :size="16" /><span>字号</span>
      </el-button>
    </template>
    <section class="font-settings" aria-label="数据库字号">
      <header>
        <b>数据库字号</b>
        <el-button link type="primary" aria-label="全部恢复默认字号" :disabled="databaseFonts.every(font => font.size.value === font.defaultSize)"
          @click="resetAll">全部恢复默认</el-button>
      </header>
      <div v-for="font in databaseFonts" :key="font.label" class="font-row">
        <span>{{ font.label }}</span>
        <el-input-number v-model="font.size.value" :min="font.min" :max="font.max" :precision="0"
          :value-on-clear="font.defaultSize" :aria-label="font.label + '字号'">
          <template #suffix>px</template>
        </el-input-number>
        <el-button text :disabled="font.size.value === font.defaultSize"
          :title="'恢复默认字号 ' + font.defaultSize + ' px'" :aria-label="'恢复' + font.label + '默认字号'"
          @click="font.size.value = font.defaultSize"><RotateCcw :size="15" /></el-button>
      </div>
      <p>所有连接共用。编辑器内可用 {{ mod }} + 滚轮缩放。</p>
    </section>
  </ElPopover>
</template>

<style scoped>
.font-settings { display: grid; gap: 12px; padding: 3px; color: var(--text); }
.font-settings header { display: flex; align-items: center; justify-content: space-between; }
.font-row { display: grid; grid-template-columns: 1fr minmax(125px, 154px) 32px; align-items: center; gap: 6px; }
.font-row .ep-input-number { width: 100%; }
.font-row .ep-button { padding: 0; }
.font-settings p { margin: 0; padding-top: 10px; border-top: 1px solid var(--line); font-size: 12px; color: var(--muted); }
</style>
