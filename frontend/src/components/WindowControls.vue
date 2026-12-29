<script setup lang="ts">
import { computed } from 'vue'
import { Window } from '@wailsio/runtime'
import { Copy, Maximize2, Minimize2, Minus, Square, X } from 'lucide-vue-next'
import { api, errorText, useStudio } from '../studio'
import { refreshTasks } from '../database/refreshTasks'
import { maximised, toggleMaximise, workspaceExpanded as expanded } from '../windowControls'
import WindowPin from './WindowPin.vue'

// The database header owns the expand button and takes over the window
// controls when it replaces the application title bar.
defineProps<{ embedded?: boolean; hideExpand?: boolean; mac?: boolean }>()
const store = useStudio()
const closeToTray = computed(() => store.info?.tray && !store.info.quitOnClose)
const closeLabel = computed(() => closeToTray.value ? '隐藏到托盘' : expanded.value ? '退出程序' : '关闭窗口')

async function closeWindow() {
  if (!expanded.value) return Window.Close()
  if (!closeToTray.value) {
    store.closeRequest = 'quit'
    return
  }
  refreshTasks.stopAll('窗口已隐藏')
  try { await api.Quit('tray') }
  catch (reason) { store.tell(errorText(reason)) }
}
</script>

<template>
  <el-button v-if="!hideExpand" text class="workspace-toggle" :title="expanded ? '退出全屏 (F11 / Esc)' : '全屏 (F11)'"
    :aria-label="expanded ? '退出全屏' : '全屏'" aria-keyshortcuts="F11" @click="expanded = !expanded">
    <Minimize2 v-if="expanded" :size="16" /><Maximize2 v-else :size="16" />
  </el-button>
  <div v-if="!embedded || expanded" class="window-controls" :class="{ compact: expanded }">
    <WindowPin />
    <template v-if="!mac || expanded">
      <el-button text title="最小化" aria-label="最小化" @click="Window.Minimise()"><Minus :size="16" /></el-button>
      <el-button text :title="maximised ? '还原' : '最大化'" :aria-label="maximised ? '还原' : '最大化'" @click="toggleMaximise">
        <Copy v-if="maximised" :size="14" /><Square v-else :size="13" />
      </el-button>
      <el-button text class="window-close" :title="closeLabel" :aria-label="closeLabel" @click="closeWindow"><X :size="16" /></el-button>
    </template>
  </div>
</template>

<style scoped lang="scss">
.workspace-toggle.ep-button, .window-controls {
  --wails-draggable: no-drag;
  flex: none;
}
.window-controls { display: flex; }
.workspace-toggle.ep-button, .window-controls .ep-button {
  width: 46px; height: 100%; margin: 0; padding: 0; border: 0; border-radius: 0; color: #4c5267;
  &:hover { background: #edf0f7; }
  &.window-close:hover { color: white; background: #d03047; }
}
.db-header .workspace-toggle, .workspace-expanded .workspace-toggle,
.window-controls.compact :is(.ep-button, .window-pin) {
  width: 34px; height: 28px; border-radius: 5px; align-self: center;
  &:hover:not(.window-close) { background: #ebe9fb; color: var(--accent-dark); }
}
.window-controls.compact {
  align-self: center; gap: 2px; padding-left: 7px; border-left: 1px solid var(--line);
}
</style>
