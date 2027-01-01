<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { DatabaseAssistantConfig } from '../../bindings/work-studio/internal/studio/models'
import { api } from '../studio'
import { assistantProblem } from './assistant'

const props = defineProps<{ config: DatabaseAssistantConfig }>()
const emit = defineEmits<{ updated: [settings: DatabaseAssistantConfig]; back: []; busy: [value: boolean]; reload: [] }>()
const endpoint = ref(props.config.endpoint), model = ref(props.config.model), timeout = ref(props.config.timeout || 45)
const choice = ref<'keep' | 'none' | 'new'>(props.config.hasKey ? 'keep' : 'none')
const credential = ref<HTMLInputElement>()
const entered = ref(false), error = ref(''), deleting = ref(false), saving = ref(false)
const same = computed(() => endpoint.value.trim() === props.config.endpoint)
const ready = computed(() => endpoint.value.trim() && model.value.trim() && Number.isInteger(timeout.value) &&
  timeout.value >= 5 && timeout.value <= 180 && (choice.value === 'none' || (choice.value === 'new' ? entered.value : props.config.hasKey && same.value)))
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
      await api.DatabaseAssistantClear(props.config.revision)
      next = { revision: '', model: '', endpoint: '', hasKey: false, unavailable: false, timeout: 45 }
    } else {
      const settings = { revision: props.config.revision, endpoint: endpoint.value.trim(), model: model.value.trim(), timeout: timeout.value,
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
    <p v-if="config.unavailable" class="danger" role="alert">本机无法解密旧设置。请重新配置或清除，原密钥不可复用。</p>
    <template v-if="deleting">
      <strong>清除本机的服务地址、模型和密钥？</strong>
      <small>此操作也会使所有未发送的预览失效。</small>
      <div class="buttons">
        <el-button :disabled="saving" @click="deleting = false">返回</el-button>
        <el-button type="danger" plain :disabled="saving" @click="persist">确认清除</el-button>
      </div>
    </template>
    <template v-else>
      <p>使用兼容 OpenAI Chat Completions 的服务或本机模型。地址和凭据加密保存在当前工作区，保存时不访问服务。</p>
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
          <el-option v-if="config.hasKey && same" value="keep" label="沿用此地址的密钥" />
          <el-option value="new" label="输入新的 Bearer 密钥" />
          <el-option value="none" :label="config.hasKey ? '不使用密钥，移除已保存的密钥' : '无需密钥'" />
        </el-select>
      </label>
      <small v-if="!same && config.hasKey">服务地址已变化，请重新输入密钥或选择无需认证。</small>
      <label v-if="choice === 'new'">API 密钥
        <input ref="credential" aria-label="API 密钥" type="password" autocomplete="new-password" maxlength="4096"
          placeholder="只填密钥，不带 Bearer 前缀" :disabled="saving" @input="entered = !!credential?.value" />
      </label>
      <div class="buttons">
        <el-button v-if="config.revision" :disabled="saving" type="danger" plain @click="forgetKey(); deleting = true">清除设置</el-button>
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
.config { display: grid; gap: 12px; }
.columns { display: grid; gap: 12px; grid-template-columns: minmax(0, 1fr) 130px; }
label { display: grid; gap: 5px; font-weight: 550; }
input[type=password] { padding: 6px 10px; border: 1px solid var(--line); border-radius: 6px; color: inherit; min-width: 0; }
</style>
