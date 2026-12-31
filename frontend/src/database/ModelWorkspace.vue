<script setup lang="ts">
import { computed, defineAsyncComponent, onBeforeUnmount } from 'vue'
import { modelWorkspace } from './engineTemplate'
import type { Profile } from './api'
import type { Session } from './workspace'

const props = defineProps<{ session: Session; active: boolean; agent: string }>()
const emit = defineEmits<{ disconnect: []; reconnect: []; renamed: [profile: Profile] }>()
const VectorWorkspace = defineAsyncComponent(() => import('./VectorWorkspace.vue'))
const GraphWorkspace = defineAsyncComponent(() => import('./GraphWorkspace.vue'))
const view = computed(() => modelWorkspace(props.session.profile) === 'vector' ? VectorWorkspace : GraphWorkspace)

function busy(active: boolean) {
  props.session.busy = active ? '正在读取' : ''
}
onBeforeUnmount(() => busy(false))
</script>

<template>
  <section class="session-shell model-shell" :aria-label="agent + ' · ' + session.profile.name">
    <component :is="view" :profile="session.profile" :connection="session.connection" :active="active && !session.closing"
      :expired="session.expired" :reconnecting="session.reconnecting" @busy="busy" @disconnect="emit('disconnect')" @reconnect="emit('reconnect')" />
    <slot name="signature" />
  </section>
</template>

<style scoped>
.model-shell { display: flex; flex-direction: column; min-height: 0; min-width: 0; overflow: hidden; position: relative; }
</style>
