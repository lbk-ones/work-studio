<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ChevronRight, Settings } from 'lucide-vue-next'
import { activeNavigation, groups, loadNavigation, navKey } from '../navigation'

const props = defineProps<{ path: string; running?: number; concealed?: boolean }>()
const active = computed(() => activeNavigation(props.path))
const saved = loadNavigation()
const compact = ref(saved.compact)
const folded = ref(saved.folded)
const toggleLabel = computed(() => compact.value ? '展开侧栏' : '折叠侧栏')
const navigation = ref<HTMLElement>()

function revealMenuItem() {
  const nav = navigation.value
  if (nav && nav.scrollHeight > nav.clientHeight)
    nav.querySelector('.selected')?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
}
onMounted(revealMenuItem)
watch([active, compact, () => props.concealed], revealMenuItem, { flush: 'post' })

watch([compact, folded], ([compact, folded]) => {
  try {
    localStorage.setItem(navKey, JSON.stringify({ compact, folded }))
  } catch { /* The navigation remains usable without persistent storage. */ }
})

function toggleGroup(id: string) {
  folded.value = folded.value.includes(id) ? folded.value.filter(key => key !== id) : [...folded.value, id]
}

// 在短窗口底部展开分组时，让刚展开的入口也进入视口。
function revealGroup(event: TransitionEvent) {
  const panel = event.currentTarget as HTMLElement
  if (!panel.inert && event.propertyName === 'grid-template-rows')
    panel.parentElement?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
}
</script>

<template>
  <aside class="sidebar" :class="{ 'compact-nav': compact }">
    <div class="sidebar-brand">
      <img src="/mark.svg" :alt="compact ? 'Work Studio' : ''">
      <strong v-if="!compact">Work Studio</strong>
    </div>
    <button type="button" class="nav-toggle" :title="toggleLabel" :aria-label="toggleLabel"
            aria-controls="navigation" :aria-expanded="!compact" @click="compact = !compact">
      <ChevronRight :size="16" :stroke-width="2.25" aria-hidden="true" />
    </button>
    <nav id="navigation" ref="navigation" class="navigation" aria-label="主导航">
      <section v-for="group in groups" :key="group.id" class="nav-section" :class="{ standalone: !group.collapsible }" :aria-label="group.name">
        <button v-if="group.collapsible" type="button" class="nav-heading"
                :class="{ selected: folded.includes(group.id) && active?.section === group.name }"
                :aria-expanded="!folded.includes(group.id)" :aria-label="group.name" :aria-controls="'nav-' + group.id"
                :title="(folded.includes(group.id) ? '展开' : '收起') + group.name" @click="toggleGroup(group.id)">
          {{ compact ? group.short : group.name }}<ChevronRight :size="14" aria-hidden="true" />
        </button>
        <div :id="'nav-' + group.id" class="nav-fold" :inert="folded.includes(group.id)" :aria-hidden="folded.includes(group.id)"
             @transitionend.self="revealGroup">
          <div class="nav-links">
            <RouterLink v-for="item in group.items" :key="item.path" :to="item.path" class="nav-item"
                        :class="{ selected: item === active?.item }" :aria-label="item.name" :title="compact ? item.name : undefined">
              <component :is="item.icon" :size="16" :stroke-width="1.8" aria-hidden="true" />
              <span v-if="compact" class="nav-label"><span v-for="line in item.lines" :key="line">{{ line }}</span></span>
              <span v-else>{{ item.name }}</span>
              <span v-if="item.path === '/executions' && running" class="nav-count">{{ running }}</span>
            </RouterLink>
          </div>
        </div>
      </section>
    </nav>
    <div class="sidebar-bottom">
      <RouterLink to="/settings" class="nav-item" :class="{ selected: path === '/settings' }" aria-label="设置">
        <Settings :size="16" :stroke-width="1.8" aria-hidden="true" /><span>设置</span>
      </RouterLink>
    </div>
  </aside>
</template>
