<script setup lang="ts">
import { defineAsyncComponent } from 'vue'
import { Activity, ListTree, PanelLeftClose, PanelLeftOpen, Terminal } from 'lucide-vue-next'
import { db, type Request, type Response } from './api'
import type { RedisTarget, RedisView, RedisWrite } from './redisKey'
import type { Session } from './workspace'

const RedisMonitor = defineAsyncComponent(() => import('./RedisMonitor.vue'))
const RedisKeyDetail = defineAsyncComponent(() => import('./RedisKeyDetail.vue'))
const view = defineModel<RedisView>({ required: true })
const browser = defineModel<boolean>('browser', { required: true })
defineProps<{
  redis: boolean
  session: Session
  target?: RedisTarget
  active: boolean
  busy: boolean
  request: (request: Request) => Promise<Response>
  write: RedisWrite
}>()
const emit = defineEmits<{ changed: [catalog: string, key?: string]; restore: [target?: RedisTarget] }>()
</script>

<template>
  <slot v-if="!redis" />
  <div v-else class="redis-workspace">
    <el-button text class="browser-toggle" aria-label="切换对象浏览器" :aria-expanded="browser"
      :title="browser ? '收起对象浏览器' : '展开对象浏览器'" @click="browser = !browser">
      <PanelLeftClose v-if="browser" :size="16" /><PanelLeftOpen v-else :size="16" />
    </el-button>
    <el-tabs v-model="view" class="redis-tabs">
      <el-tab-pane name="status" lazy>
        <template #label><Activity :size="15" />状态</template>
        <RedisMonitor :key="session.connection.sessionId" :active="active && view === 'status'"
          :name="session.profile.name" :mode="session.profile.options?.redisMode"
          :read-history="(minutes, since, refresh) => db.redisMonitor(session.profile.id, minutes, since, refresh)" />
      </el-tab-pane>
      <el-tab-pane name="key" lazy>
        <template #label><ListTree :size="15" />键详情</template>
        <RedisKeyDetail :key="session.connection.sessionId" :active="active && view === 'key'"
          :catalog="session.connection.catalog || '0'" :target="target" :request="request" :write="write"
          :busy="busy" :read-only="!!(session.profile.readOnly || session.connection.readOnly)"
          @changed="(catalog, key) => emit('changed', catalog, key)" @restore="emit('restore', $event)" />
      </el-tab-pane>
      <el-tab-pane name="command" class="command-pane">
        <template #label><Terminal :size="15" />命令行</template>
        <slot />
      </el-tab-pane>
    </el-tabs>
  </div>
</template>

<style scoped>
.redis-workspace { position: relative; min-height: 0; flex: 1; }
.redis-workspace .browser-toggle { position: absolute; z-index: 2; top: 6px; left: 7px; height: 28px; width: 28px; padding: 0; color: var(--muted); }
.redis-tabs { display: flex; flex-direction: column; height: 100%; }
.redis-tabs > :deep(.ep-tabs__header) { margin: 0; padding: 0 12px 0 46px; border-bottom: 1px solid var(--line); }
.redis-tabs > :deep(.ep-tabs__header .ep-tabs__nav-wrap::after) { display: none; }
.redis-tabs > :deep(.ep-tabs__header .ep-tabs__item) { gap: 6px; font-size: 13px; }
.redis-tabs > :deep(.ep-tabs__content) { flex: 1; min-height: 0; }
.redis-tabs > :deep(.ep-tabs__content > .ep-tab-pane) { height: 100%; min-height: 0; }
.command-pane { display: flex; flex-direction: column; }
</style>
