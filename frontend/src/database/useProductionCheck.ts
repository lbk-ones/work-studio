import { computed, inject, ref, watch, type Ref, type WatchSource } from 'vue'

// A guard for form writes outside the editor. Never keep approval after an
// operation, target, mode or payload change.
export function useProductionCheck(change: WatchSource<unknown>) {
  const productionName = inject<Readonly<Ref<string>>>('productionProfile', ref(''))
  const typedName = ref('')
  const verified = computed(() => !productionName.value || typedName.value === productionName.value)
  watch([productionName, change], () => { typedName.value = '' }, { flush: 'sync' })
  return { productionName, typedName, verified }
}
