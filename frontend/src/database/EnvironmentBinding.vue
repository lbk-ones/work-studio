<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ShieldCheck } from 'lucide-vue-next'
import type { Pipeline } from '../../bindings/work-studio/internal/studio/models'
import type { Profile } from './api'
import { profileEngine } from './engineTemplate'
import { type Environment, environmentDraft, profileLabel, selectablePipelines, stages } from './environment'

const props = defineProps<{
  draft: Environment; profiles: Profile[]; agents: Map<string,string>; pipelines: Pipeline[]; disabled: boolean
}>()
const emit = defineEmits<{ save: [value: Environment]; cancel: [] }>()
const data = ref({ ...props.draft, approval: '' })
const confirmed = ref(false)
const profile = computed(() => props.profiles.find(p => p.id === data.value.profileId))
const mysql = computed(() => !!profile.value && profileEngine(profile.value) === 'mysql')
const production = computed(() => !!profile.value?.production || data.value.stage === 'production')
const available = computed(() => selectablePipelines(props.pipelines, data.value.projectId))
const grant = computed(() => available.value.find(p => p.id === data.value.pipelineId))
const valid = computed(() => profile.value && data.value.name.trim() && data.value.scope.trim() &&
  (!data.value.pipelineId || grant.value && confirmed.value && (!production.value || data.value.approval === data.value.name.trim())))

watch(() => data.value.profileId, (id, old) => {
  if (id && (old !== undefined || mysql.value)) data.value.scope = environmentDraft(data.value.projectId, profile.value).scope
}, { immediate: true })
// Never inherit a previous confirmation after changing the scope, the
// production marker, the credentials selected, or the pipeline revision.
watch(() => [data.value.name, data.value.stage, data.value.profileId, data.value.scope, data.value.pipelineId,
  grant.value?.version, profile.value], () => {
  confirmed.value = false
  data.value.approval = ''
}, { deep: true, flush: 'sync' })

function save() {
  if (props.disabled || !valid.value || !profile.value) return
  const value = { ...data.value, pipelineVersion: grant.value?.version ?? 0, production: production.value,
    engine: profileEngine(profile.value), name: data.value.name.trim(), scope: mysql.value ? profile.value.database : data.value.scope.trim() }
  delete value.problem
  emit('save', value)
}
</script>

<template>
  <form @submit.prevent="save">
    <h3>{{ data.id ? '编辑数据库环境' : '新建数据库环境' }}</h3>
    <p v-if="data.problem" role="alert">{{ data.problem }}</p>
    <div class="fields">
      <label>环境名称<input v-model="data.name" :disabled="disabled" required maxlength="96" placeholder="例如 支付服务联调" /></label>
      <label>环境类型<select v-model="data.stage" :disabled="disabled">
        <option v-for="(name, id) in stages" :key="id" :value="id">{{ name }}</option>
      </select></label>
      <label class="full">连接<select v-model="data.profileId" required :disabled="disabled">
        <option value="" disabled>选择已指定库名的连接</option>
        <option v-for="p in profiles" :key="p.id" :value="p.id">{{ profileLabel(p, agents) }}</option>
      </select></label>
      <label v-if="profile">{{ mysql ? '数据库' : '模式' }}
        <input v-model="data.scope" :disabled="disabled || mysql" required maxlength="256" />
      </label>
      <label :class="{ full: !profile }">允许只读校验的流水线<select v-model="data.pipelineId" :disabled="disabled">
        <option value="">不授权</option>
        <option v-for="p in available" :key="p.id" :value="p.id">{{ p.name }} · v{{ p.version }}</option>
      </select></label>
    </div>
    <p v-if="!profiles.length" role="alert">请在本地或 Agent 数据库面板保存指定了数据库名的 MySQL 或 PostgreSQL 连接。</p>
    <p v-if="production" class="danger">此环境受生产保护。生产连接会自动启用保护。</p>
    <p v-if="data.pipelineId && !grant" role="alert">原流水线不可用，请重新选择或撤销授权。</p>
    <template v-if="grant">
      <label class="grant"><input v-model="confirmed" type="checkbox" :disabled="disabled" />
        允许 {{ grant.name }} v{{ grant.version }} 使用此连接的凭据，独立只读检查上述范围
      </label>
      <label v-if="production">输入完整环境名“{{ data.name.trim() }}”以确认生产授权
        <input v-model="data.approval" :disabled="disabled" autocomplete="off" />
      </label>
    </template>
    <p v-else-if="draft.pipelineId && !data.pipelineId">保存后将撤销已有的流水线授权。</p>
    <p><ShieldCheck :size="14" /> 流水线仅引用环境。连接、凭据或流水线版本变化后需要重新核对并授权。</p>
    <div class="actions">
      <button type="button" :disabled="disabled" @click="emit('cancel')">取消</button>
      <button type="submit" class="primary" :disabled="disabled || !valid">保存环境</button>
    </div>
  </form>
</template>

<style scoped>
form { max-width: 730px; margin: 0 auto; display: grid; gap: 12px; color: var(--text); font-size: 13px; }
.fields { display: grid; grid-template-columns: minmax(0,1fr) minmax(0,1fr); gap: 12px; }
.full { grid-column: 1/-1; }
label:not(.grant) { min-width: 0; display: grid; grid-template-columns: minmax(0,1fr); gap: 6px; }
.grant, .actions { display: flex; gap: 8px; align-items: center; }
.actions { justify-content: end; }
input:not([type=checkbox]),select,button { padding: 7px 10px; min-width: 0; font: inherit; border: 1px solid var(--line); color: inherit; background: white; border-radius: 6px; }
h3,p { margin: 0; }
p { color: var(--muted); line-height: 1.6; font-size: 12px; }
:disabled { opacity: .6; cursor: default; }
.danger,[role=alert] { color: var(--danger); }
.primary { color: white; border-color: transparent; background: var(--accent-dark); }
@media (max-width: 650px) { .fields { grid-template-columns: 100%; } }
</style>
