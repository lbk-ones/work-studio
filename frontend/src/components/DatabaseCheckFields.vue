<script lang="ts">
import { api, errorText, requiredField } from '../studio'
import type { DatabaseEnvironment } from '../../bindings/work-studio/internal/studio/models'

type ProjectChoice = { id: string; name: string }
let projectsPending: Promise<ProjectChoice[]> | undefined
const pending = new Map<string, Promise<DatabaseEnvironment[]>>()
// Share concurrent reads across steps in one editor. Never reuse completed
// results after a user has changed an authorization in the project view.
function projectOptions() {
  return projectsPending ??= api.Projects().then(items => (items || []).map(({id,name}) => ({id,name})))
    .finally(() => { projectsPending = undefined })
}
function environmentOptions(id: string) {
  const existing = pending.get(id)
  if (existing) return existing
  const work = api.DatabaseEnvironments(id).then(items => (items || []).filter(e => e.projectId === id))
    .finally(() => { pending.delete(id) })
  pending.set(id, work)
  return work
}
</script>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import type { StepDraft } from '../pipelineSteps'

const props = defineProps<{
  step: StepDraft; path: string; localBuild: boolean; projectId?: string; pipelineId?: string; pipelineVersion?: number
}>()
const projects = shallowRef<ProjectChoice[]>([])
const environments = shallowRef<DatabaseEnvironment[]>([])
const loading = ref(false), problem = ref('')
const project = computed(() => props.step.settings?.projectId || '')
const current = computed(() => environments.value.find(e => e.id === props.step.settings?.environmentId))
const settings = computed(() => props.step.settings || {})
const labels: Record<string,string> = { dev: '开发', test: '测试', staging: '预发布', production: '生产' }
const caption = (e: DatabaseEnvironment) => [e.name, e.production ? '生产' : labels[e.stage], e.engine, e.scope].join(' · ')
const notice = computed(() => {
  const e = current.value
  if (!props.localBuild || props.step.local) return '请将流水线执行节点切换为本机。数据库连接可使用 Agent。'
  if (loading.value || problem.value) return ''
  if (!projects.value.length) return '请先保存项目并配置数据库环境。'
  if (!project.value) return '选择校验项目。运行时必须使用此项目，不能独立执行。'
  if (!projects.value.some(p => p.id === project.value)) return '原项目已不可用，请重新选择。'
  if (!environments.value.length) return '请先在该项目中配置数据库环境，可暂不授权流水线。'
  if (!e) return settings.value.environmentId ? '原环境已不可用，请重新选择。' : '请选择环境。'
  if (e.problem) return e.problem
  if (!e.pipelineId) return '此环境暂未授权流水线。'
  if (e.pipelineId !== props.pipelineId) return '此环境目前授权给另一条流水线。'
  if (e.pipelineVersion !== props.pipelineVersion) return '授权版本不匹配。'
  return '当前已授权 v' + e.pipelineVersion + '。'
})
let revision = 0
function update(key: string, value: string) {
  props.step.settings = { ...props.step.settings, [key]: value }
}
function chooseProject(id: string) {
  if (id === project.value || props.projectId && id !== props.projectId) return
  props.step.settings = { ...props.step.settings, projectId: id, environmentId: '' }
}
function chooseEnvironment(id: string) {
  if (loading.value || !environments.value.some(e => e.projectId === project.value && e.id === id)) return
  update('environmentId', id)
}
async function load() {
  const token = ++revision, id = project.value
  environments.value = []
  problem.value = ''
  loading.value = true
  try {
    const [options, list] = await Promise.all([projectOptions(), id ? environmentOptions(id) : Promise.resolve([])])
    if (token !== revision) return
    projects.value = options
    environments.value = list
  } catch (reason) {
    if (token === revision) problem.value = errorText(reason)
  } finally { if (token === revision) loading.value = false }
}
watch(() => props.projectId, id => { if (id) chooseProject(id) }, { immediate: true })
watch(project, load, { immediate: true })
onBeforeUnmount(() => { revision++ })
</script>

<template>
  <div class="database-check-fields">
    <div class="form-grid">
      <el-form-item label="校验项目" :prop="path + '.settings.projectId'" :rules="requiredField('校验项目')">
        <el-select :model-value="project" :disabled="!!projectId" filterable aria-label="校验项目" placeholder="选择项目"
          @update:model-value="chooseProject">
          <el-option v-for="p in projects" :key="p.id" :label="p.name" :value="p.id" />
        </el-select>
      </el-form-item>
      <el-form-item label="数据库环境" :prop="path + '.settings.environmentId'" :rules="requiredField('数据库环境')">
        <el-select :model-value="settings.environmentId" filterable :loading="loading" :disabled="!project || loading"
          aria-label="数据库环境" placeholder="选择项目中的环境" @update:model-value="chooseEnvironment">
          <el-option v-for="e in environments" :key="e.id" :value="e.id" :label="caption(e)" />
        </el-select>
      </el-form-item>
    </div>
    <div class="check-note">
      <span v-if="problem" role="alert" class="inline-error">{{ problem }}</span>
      <span v-else :class="{ warning: current?.production || !localBuild }">{{ notice }}</span>
      <el-button text type="primary" size="small" :disabled="loading" @click="load">刷新环境</el-button>
      <small>保存版本后，请在项目的数据库环境中单独授权新版本。只读校验不会执行变更建议。</small>
    </div>
    <el-form-item label="基础表（可选）">
      <el-input :model-value="settings.table" aria-label="校验基础表" placeholder="只填表名，留空仅检查连接及范围可见性" :maxlength="64"
        @update:model-value="update('table', $event)" />
    </el-form-item>
    <el-form-item label="必需字段（可选）">
      <el-input :model-value="settings.columns" aria-label="必需字段" type="textarea" resize="none" :autosize="{ minRows: 3, maxRows: 7 }"
        :maxlength="8192" :placeholder="'id bigint\nname varchar(80)\ncreated_at'" @update:model-value="update('columns',$event)" />
      <small>每行一个字段名，可用空格追加类型，例如 id bigint、name varchar(80)、price decimal(12,2)。最多 32 个字段，保留实际大小写。请勿输入 SQL 或变量。</small>
    </el-form-item>
    <div class="form-grid">
      <el-form-item label="最少行数（可选）">
        <el-input type="number" :model-value="settings.minRows" :min="0" :max="10000" aria-label="最少行数" placeholder="不限制"
          @update:model-value="update('minRows',$event)" />
      </el-form-item>
      <el-form-item label="最多行数（可选）">
        <el-input type="number" :model-value="settings.maxRows" :min="0" :max="10000" aria-label="最多行数" placeholder="不限制"
          @update:model-value="update('maxRows',$event)" />
      </el-form-item>
    </div>
    <small>阈值为 0 到 10000。仅判断是否符合范围，不返回实际行数和数据。步骤默认 30 秒，最长 120 秒。</small>
  </div>
</template>

<style scoped>
.database-check-fields { display: grid; gap: 12px; min-width: 0; }
.check-note { padding: 8px 10px; line-height: 1.6; font-size: 12px; background: #f6f7fb; border-radius: 7px; overflow-wrap: anywhere; }
.check-note small, small { display: block; font-size: 12px; color: var(--muted); }
.warning { color: var(--danger, #b43825); font-weight: 600; }
</style>
