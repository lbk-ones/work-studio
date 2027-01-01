<script setup lang="ts">
import { computed, ref } from 'vue'
import { Check, Copy, FilePlus2, RotateCcw, Sparkles } from 'lucide-vue-next'
import { copyText } from '../studio'
import type { DatabaseAssistantTurn } from '../../bindings/work-studio/internal/studio/models'
import { assistantReply, assistantTokens } from './assistantReply'
import AssistantText from './AssistantText.vue'
import { sceneLabel, type AssistantAction } from './assistantScenes'

const props = defineProps<{ turn: DatabaseAssistantTurn; engine: string; blocked: boolean; busy: boolean; unsaved?: boolean }>()
const emit = defineEmits<{ review: [sql: string, title: string]; reuse: [] }>()
const copied = ref(''), failed = ref(false)
const response = computed(() => assistantReply(props.turn.answer, props.turn.action as AssistantAction, props.engine))
const parts = computed(() => response.value.parts.map(part => ({ ...part, tokens: assistantTokens(part, props.engine) })))
const summary = computed(() => [
  props.turn.dialect,
  props.turn.tableNames?.length ? props.turn.tableNames.join('、') + ' · ' + props.turn.fields + ' 个字段' : '',
  props.turn.contextTurns ? '参考 ' + props.turn.contextTurns + ' 轮' : '',
].filter(Boolean).join(' · '))
const title = computed(() => props.turn.action === 'explain' ? 'SQL 解释 · 注释' :
  /^CREATE\s+TABLE\b/i.test(response.value.draft) ? '建表语句 · 待审查' : 'SQL 建议 · 待审查')
async function copy(text: string, key: string) {
  copied.value = ''
  failed.value = false
  try { await copyText(text); copied.value = key } catch { failed.value = true }
}
function review() {
  if (!props.blocked && !props.busy && response.value.draft) emit('review', response.value.draft, title.value)
}
</script>

<template>
  <article class="turn">
    <div class="question">
      <div v-if="turn.action !== 'chat' || !turn.question" class="scene">{{ sceneLabel(turn.action) }}</div>
      <p v-if="turn.question">{{ turn.question }}</p>
      <details v-if="turn.sql"><summary class="truncate">{{ turn.sql.split('\n', 1)[0] || '引用 SQL' }}</summary><pre>{{ turn.sql }}</pre></details>
      <small v-if="summary" class="truncate" :title="summary">{{ summary }}</small>
    </div>
    <div class="source"><Sparkles :size="14" />SQLAI助手
      <small v-if="unsaved" class="danger">本轮未保存，追问时无法引用</small>
    </div>
    <template v-for="(part, index) of parts" :key="index">
      <div v-if="part.code" class="code">
        <div class="buttons">
          <strong class="truncate">{{ part.language?.toUpperCase() || '代码' }}</strong>
          <span class="space" />
          <el-button text @click="copy(part.text, 'block-' + index)">
            <Check v-if="copied === 'block-' + index" :size="13" /><Copy v-else :size="13" />
            {{ copied === 'block-' + index ? '已复制' : '复制代码' }}
          </el-button>
        </div>
        <pre v-if="part.tokens.length"><code><span v-for="(token, i) in part.tokens" :key="i" :class="token.style">{{ token.text }}</span></code></pre>
        <pre v-else><code>{{ part.text }}</code></pre>
      </div>
      <AssistantText v-else :text="part.text" />
    </template>
    <div class="buttons actions">
      <el-button v-if="response.draft" type="primary" plain :disabled="blocked || busy"
        title="在新 SQL 页中审核，不执行" @click="review">
        <FilePlus2 :size="14" />{{ turn.action === 'explain' ? '转为注释' : '新 SQL 页' }}
      </el-button>
      <el-button v-if="response.parts.length !== 1 || !response.parts[0]?.code" text @click="copy(turn.answer, 'all')">
        <Check v-if="copied === 'all'" :size="13" /><Copy v-else :size="13" />{{ copied === 'all' ? '已复制' : '复制回复' }}
      </el-button>
      <el-button text :disabled="busy" title="将问题和引用的 SQL 填回输入框" @click="emit('reuse')"><RotateCcw :size="13" />复用</el-button>
    </div>
    <small v-if="failed" role="alert" class="danger">复制失败，请手动选中内容复制。</small>
  </article>
</template>

<style scoped>
.turn { display: grid; gap: 8px; grid-template-columns: minmax(0,1fr); user-select: text; line-height: 1.65; }
.question { max-width: 94%; justify-self: end; border-radius: 12px 12px 3px 12px; padding: 8px 12px; background: #efedff; color: #343154; }
.scene, .source { font-size: 12px; font-weight: 600; color: var(--accent-dark); }
.source { display: flex; align-items: center; gap: 6px; margin-top: 3px; }
p, pre { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; }
details, .question small { display: block; margin-top: 3px; }
summary { cursor: pointer; list-style: none; font: 12px/1.65 Consolas,monospace; }
summary::before { content: '▸ '; }
details[open] summary::before { content: '▾ '; }
.code { background: #f6f7fb; border: 1px solid var(--line); border-radius: 8px; overflow: hidden; }
.code .buttons { background: #edf0f7; padding: 0 6px 0 11px; color: var(--muted); font-size: 11px; }
.code strong { max-width: 60%; }
pre { padding: 9px 10px; font: 12px/1.65 Consolas, monospace; tab-size: 2; max-height: min(320px, 38vh); overflow: auto; }
.actions { gap: 4px; }
.actions .ep-button, .code .ep-button { font-size: 12px; padding-inline: 7px; height: 27px; }
</style>
