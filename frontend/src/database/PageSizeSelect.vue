<script setup lang="ts">
import { computed, ref } from 'vue'
import { ElDropdown, ElDropdownItem, ElDropdownMenu, type InputInstance } from 'element-plus'
import { Check, ChevronDown } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'

const props = defineProps<{ size: number, disabled?: boolean, global?: boolean, cachedOnly?: boolean }>()
const emit = defineEmits<{ change: [size: number] }>()
const presets = [10, 25, 50, 100, 200, 500, 1000]
const help = computed(() => props.global ? '仅影响新打开的结果' : props.cachedOnly
  ? '仅对已读取的数据重新分页，不重复执行 SQL' : '仅刷新当前结果并返回第一页')
const custom = ref(false)
const value = ref('')
const input = ref<InputInstance>()
const valid = computed(() => /^\d+$/.test(value.value.trim()) && Number(value.value) >= 1 && Number(value.value) <= 1000)
function focus() {
  requestAnimationFrame(() => { input.value?.focus(); input.value?.select() })
}
function choose(size: number) {
  if (props.disabled) return
  if (!size) {
    value.value = String(props.size)
    custom.value = true
  } else {
    custom.value = false
    if (size !== props.size) emit('change', size)
  }
}
</script>

<template>
  <el-dropdown trigger="click" :disabled="disabled" placement="top-end" @command="choose">
    <button type="button" class="page-size" :disabled="disabled" :aria-label="global ? '默认每页行数' : '当前结果每页行数'"
      :title="help">
      {{ size }} 行 / 页 <ChevronDown :size="12" />
    </button>
    <template #dropdown>
      <el-dropdown-menu>
        <el-dropdown-item v-for="n in presets" :key="n" :command="n">
          <Check :size="13" :style="{ visibility: size === n ? 'visible' : 'hidden' }" />{{ n }} 行
        </el-dropdown-item>
        <el-dropdown-item divided :command="0">自定义…</el-dropdown-item>
      </el-dropdown-menu>
    </template>
  </el-dropdown>
  <Modal v-if="custom" title="自定义每页行数" @close="custom = false" @open-auto-focus="focus">
    <form @submit.prevent="valid && choose(Number(value))">
      <el-input ref="input" v-model="value" inputmode="numeric" aria-label="自定义行数" placeholder="1–1000" />
      <p role="status">{{ !valid ? '请输入 1 至 1000 的整数' : help }}</p>
    </form>
    <template #footer>
      <el-button @click="custom = false">取消</el-button>
      <el-button type="primary" :disabled="!valid || disabled" @click="choose(Number(value))">应用</el-button>
    </template>
  </Modal>
</template>

<style scoped>
.page-size { display: inline-flex; align-items: center; gap: 4px; white-space: nowrap; border: 1px solid var(--line); border-radius: 5px; padding: 4px 8px; font-size: 12px; background: white; color: #535d79; }
.page-size:hover { background: #f0edff; color: var(--accent-dark); }
p { color: #717994; font-size: 12px; }
</style>
