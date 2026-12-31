<script setup lang="ts">
import type { DatabaseCheckResult } from '../../bindings/work-studio/internal/studio/models'

defineProps<{ name: string; check: DatabaseCheckResult }>()
const reviews: Record<string, string> = {
  passed: '校验通过', required: '待人工审核', blocked: '未能完成', cancelled: '已取消', timeout: '已超时',
}
</script>

<template>
  <article class="check-report" aria-label="数据库校验结果">
    <div class="check-head">
      <strong>{{ name }}</strong>
      <span v-if="check.production" class="danger">生产环境</span>
      <span class="muted">{{ [check.environment, check.engine, check.scope, check.table].filter(Boolean).join(' · ') }}</span>
      <strong :class="check.review === 'passed' ? 'passed' : 'danger'">{{ reviews[check.review] || '待复核' }}</strong>
    </div>
    <p>{{ check.summary }}</p>
    <template v-if="check.review === 'required'">
      <p v-if="check.missing?.length">缺少字段 · {{ check.missing.join('、') }}</p>
      <p v-if="check.mismatched?.length">要求的字段类型与目标不符 · {{ check.mismatched.join('、') }}</p>
      <details v-if="check.suggestions?.length">
        <summary>查看 {{ check.suggestions.length }} 条新增字段建议</summary>
        <p>以下草案仅供人工审核，未执行。请核对类型、空值、表锁及回退方案。类型变更和未声明类型的缺失字段需另行评估。</p>
        <pre>{{ check.suggestions.join('\n') }}</pre>
      </details>
    </template>
  </article>
</template>

<style scoped>
.check-report { display: grid; gap: 6px; padding-top: 12px; margin: 12px 21px 16px; border-top: 1px solid var(--line); font-size: 13px; line-height: 1.6; min-width: 0; overflow-wrap: anywhere; }
.check-head { display: flex; align-items: center; gap: 6px 12px; flex-wrap: wrap; }
.check-head strong:last-child { margin-left: auto; }
.passed { color: #25755e; }
.danger { color: var(--danger, #b43825); }
summary { color: var(--accent-dark); cursor: pointer; }
p { margin: 0; }
details { min-width: 0; }
details p { color: var(--muted); font-size: 12px; }
pre { margin: 6px 0 0; padding: 10px; max-height: 220px; overflow: auto; white-space: pre-wrap; border-radius: 6px; background: #f6f7fb; }
</style>
