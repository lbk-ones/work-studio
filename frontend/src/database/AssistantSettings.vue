<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { DatabaseAssistantConfig } from '../../bindings/work-studio/internal/studio/models'
import { api } from '../studio'
import { assistantProblem } from './assistant'

const props = defineProps<{ config: DatabaseAssistantConfig; create: boolean }>()
const emit = defineEmits<{ updated: [settings: DatabaseAssistantConfig]; back: []; busy: [value: boolean]; reload: [] }>()
const editing = !props.create && !!props.config.revision && !props.config.unavailable
const hasKey = editing && props.config.hasKey
const name = ref(editing ? props.config.name : '')
const endpoint = ref(editing ? props.config.endpoint : ''), model = ref(editing ? props.config.model : '')
const timeout = ref(editing ? props.config.timeout : 45)
const choice = ref<'keep' | 'none' | 'new'>(hasKey ? 'keep' : 'none')
const credential = ref<HTMLInputElement>()
const entered = ref(false), error = ref(''), deleting = ref(false), saving = ref(false)
const same = computed(() => endpoint.value.trim() === props.config.endpoint)
const ready = computed(() => endpoint.value.trim() && model.value.trim() && Number.isInteger(timeout.value) &&
  timeout.value >= 5 && timeout.value <= 180 && (choice.value === 'none' || (choice.value === 'new' ? entered.value : hasKey && same.value)))
// Leave the credential out of Vue's reactive state, including its devtools.
function forgetKey() {
  if (credential.value) credential.value.value = ''
  entered.value = false
}
watch(endpoint, () => {
  forgetKey()
  if (!same.value && choice.value === 'keep') choice.value = 'new'
}, { flush: 'sync' })
watch(choice, forgetKey, { flush: 'sync' })
onBeforeUnmount(forgetKey)

async function persist() {
  if (saving.value || (deleting.value ? !props.config.revision : !ready.value)) return
  error.value = ''
  saving.value = true
  emit('busy', true)
  try {
    let next: DatabaseAssistantConfig
    if (deleting.value) {
      forgetKey()
      if (props.config.unavailable) {
        await api.DatabaseAssistantClear(props.config.revision)
        next = await api.DatabaseAssistantConfig()
      } else {
        next = await api.DatabaseAssistantDelete(props.config.revision)
      }
    } else {
      const settings = { revision: props.config.revision, create: props.create, name: name.value.trim(),
        endpoint: endpoint.value.trim(), model: model.value.trim(), timeout: timeout.value,
        keepKey: choice.value === 'keep', apiKey: choice.value === 'new' ? credential.value?.value || '' : '' }
      forgetKey()
      const request = api.DatabaseAssistantSave(settings)
      next = await request
    }
    emit('updated', next)
  } catch (reason) { error.value = assistantProblem(reason) }
  finally { saving.value = false; emit('busy', false) }
}
</script>

<template>
  <section class="config" aria-label="模型设置">
    <p v-if="config.unavailable" class="danger" role="alert">无法解密旧设置。保存新配置或清除设置会移除全部旧模型及其对话。</p>
    <template v-if="deleting">
      <strong v-if="config.unavailable">清除本机的所有模型设置和密钥？</strong>
      <strong v-else>删除「{{ config.name || config.model }}」的配置和密钥？</strong>
      <small>同时永久删除{{ config.unavailable ? '所有模型' : '该模型' }}在当前工作区的对话。</small>
      <div class="buttons">
        <el-button :disabled="saving" @click="deleting = false">返回</el-button>
        <el-button type="danger" plain :disabled="saving" @click="persist">{{ config.unavailable ? '确认清除' : '确认删除' }}</el-button>
      </div>
    </template>
    <template v-else>
      <strong>{{ editing ? '编辑模型' : '新增模型' }}</strong>
      <small>使用兼容 OpenAI Chat Completions 的服务。配置加密保存在当前工作区，保存后选用此模型，不会发起请求。</small>
      <label>配置名称
        <el-input v-model="name" aria-label="配置名称" autocomplete="off" maxlength="64" :disabled="saving" placeholder="选填，默认显示模型标识" />
      </label>
      <label>完整接口地址
        <el-input v-model="endpoint" aria-label="模型服务地址" autocomplete="off" spellcheck="false" maxlength="1024" :disabled="saving"
          placeholder="http://127.0.0.1:11434/v1/chat/completions" />
      </label>
      <small>远程服务需使用 HTTPS。本机仅允许回环地址使用 HTTP。请直接填写最终地址，不带账号、密钥、参数或片段。不会跟随重定向或使用系统代理。</small>
      <div class="columns">
        <label>模型标识<el-input v-model="model" aria-label="模型标识"
          autocomplete="off" spellcheck="false" maxlength="128" placeholder="填写服务中的模型名" :disabled="saving" /></label>
        <label>超时秒数<el-input type="number" v-model.number="timeout" aria-label="模型超时" :min="5" :max="180" :disabled="saving" /></label>
      </div>
      <label>认证方式
        <el-select v-model="choice" aria-label="认证方式" :disabled="saving">
          <el-option v-if="hasKey && same" value="keep" label="沿用此地址的密钥" />
          <el-option value="new" label="输入新的 Bearer 密钥" />
          <el-option value="none" :label="hasKey ? '不使用密钥，移除已保存的密钥' : '无需密钥'" />
        </el-select>
      </label>
      <small v-if="!same && hasKey">服务地址已变化，请重新输入密钥或选择无需认证。</small>
      <label v-if="choice === 'new'">API 密钥
        <input ref="credential" aria-label="API 密钥" type="password" autocomplete="new-password" maxlength="4096"
          placeholder="只填密钥，不带 Bearer 前缀" :disabled="saving" @input="entered = !!credential?.value" />
      </label>
      <div class="buttons">
        <el-button v-if="editing || config.unavailable" :disabled="saving" type="danger" text @click="forgetKey(); deleting = true">
          {{ config.unavailable ? '清除设置' : '删除模型' }}
        </el-button>
        <span class="space" />
        <el-button v-if="config.revision && !config.unavailable" :disabled="saving" @click="emit('back')">返回</el-button>
        <el-button type="primary" :disabled="!ready || saving" @click="persist">{{ saving ? '保存中' : '保存到本机' }}</el-button>
      </div>
    </template>
    <div v-if="error" class="buttons">
      <p role="alert" class="danger">{{ error }}</p>
      <el-button :disabled="saving" @click="emit('reload')">重新加载设置</el-button>
    </div>
  </section>
</template>

<style scoped>
.config { display: grid; grid-template-columns: minmax(0, 1fr); gap: 10px; }
.columns { display: grid; gap: 10px; grid-template-columns: minmax(0, 1fr) 94px; }
label { display: grid; gap: 5px; min-width: 0; font-weight: 550; }
input[type=password] { padding: 6px 10px; border: 1px solid var(--line); border-radius: 6px; color: inherit; min-width: 0; }
</style>
