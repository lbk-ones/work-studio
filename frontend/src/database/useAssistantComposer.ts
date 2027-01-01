import { computed, onBeforeUnmount, reactive, ref } from 'vue'
import type { DatabaseAssistantThread, DatabaseAssistantTurn } from '../../bindings/work-studio/internal/studio/models'
import type { DBObject, Response } from './api'
import { baseTable, objectKey } from './dialect'
import {
  assistantFieldLimit, assistantFields, assistantInput, assistantName, encodedSize, restoredPicks, scrubAssistantSQL,
  type AssistantComposerState, type AssistantPick,
} from './assistant'
import { assistantScenes, canAsk, type AssistantAction } from './assistantScenes'

interface EditorSource {
  engine: string; blocked: boolean
  loadDescription: (table: DBObject) => Promise<Response>
  readSelection?: () => string | null
  readStatement?: () => string | null
}

export function useAssistantComposer(source: EditorSource) {
  const action = ref<AssistantAction>('chat')
  const question = ref(''), sql = ref(''), masked = ref(false), expanded = ref(false)
  const useDialect = ref(true), picks = ref<AssistantPick[]>([]), reading = ref('')
  const note = ref('')
  const fields = computed(() => picks.value.reduce((n, item) => n + (item.fields?.filter(col => col.include).length ?? 0), 0))
  const tableNames = computed(() => picks.value.map(p => p.table.name).join('、'))
  const maxQuestion = computed(() => ['plan', 'debug', 'review'].includes(action.value) ? 16384 : 4096)
  const limit = computed(() => {
    if (encodedSize(question.value) > maxQuestion.value) return '问题超过 ' + maxQuestion.value / 1024 + ' KiB，请缩短后发送。'
    if (encodedSize(sql.value) > 24576) return '引用的 SQL 超过 24 KiB，请缩小范围。'
    if (fields.value > assistantFieldLimit) return '字段超过 ' + assistantFieldLimit + ' 个，请减少所选字段。'
    return ''
  })
  const ready = computed(() => !limit.value && !reading.value && canAsk(action.value, question.value, sql.value, picks.value.length))
  function input(revision: string) {
    return assistantInput(revision, action.value, question.value.trim(), sql.value.trim(), useDialect.value ? source.engine : '', picks.value)
  }
  function detach() {
    sql.value = ''
    masked.value = expanded.value = false
    if (action.value === 'explain' || action.value === 'optimize') action.value = 'chat'
    note.value = ''
  }
  function attach(selection?: string | null) {
    const raw = selection === undefined ? source.readSelection?.() : selection
    // Only an explicit click on the editor reference control can read a
    // statement. Opening the panel never falls back to the whole document.
    const value = raw === '' && selection === undefined ? source.readStatement?.() : raw
    const result = scrubAssistantSQL(value ?? null)
    if (result.problem) {
      // A failed refresh must not leave a previous selection attached.
      detach()
      note.value = value === '' ? '请先选中 SQL 或将光标移到一条语句内。' : result.problem
      return false
    }
    note.value = ''
    sql.value = result.text
    masked.value = result.masked
    expanded.value = false
    return true
  }
  function resetDraft() {
    detach()
    question.value = ''
    action.value = 'chat'
  }
  function restore(thread?: DatabaseAssistantThread, draft?: AssistantComposerState) {
    resetDraft()
    useDialect.value = draft ? draft.useDialect : thread?.turns?.length ? !!thread.turns.at(-1)?.dialect : true
    picks.value = restoredPicks(draft ? draft.tables : thread?.tables ?? null)
    if (draft) {
      action.value = draft.action
      question.value = draft.question
      sql.value = draft.sql
      masked.value = draft.masked
    }
  }
  function reuse(turn: DatabaseAssistantTurn) {
    action.value = Object.hasOwn(assistantScenes, turn.action) ? turn.action as AssistantAction : 'chat'
    question.value = turn.question
    sql.value = turn.sql
    masked.value = expanded.value = false
    note.value = '已填回问题，沿用当前方言和所选表。'
  }

  let alive = true
  onBeforeUnmount(() => { alive = false })
  async function loadFields(item: AssistantPick) {
    if (source.blocked || reading.value || item.fields) return
    reading.value = objectKey(item.table)
    item.error = ''
    try {
      const reply = await source.loadDescription(item.table)
      if (!alive || !picks.value.includes(item)) return
      if (reply.error || reply.lost || reply.resetRequired || reply.truncated || reply.more || reply.cursor) throw new Error()
      const columns = reply.columns || []
      item.fields = assistantFields(columns)
      item.skipped = columns.length - item.fields.length
      if (item.skipped) note.value = '已略过 ' + item.skipped + ' 个名称复杂或重复的字段。'
    } catch {
      if (alive) note.value = item.error = '读取字段失败，仍可只发送表名。'
    } finally { reading.value = '' }
  }
  function chooseTable(table: DBObject) {
    if (reading.value) return
    if (!baseTable(table) || !assistantName(table.name)) { note.value = '仅支持名称简单的表。'; return }
    if (picks.value.some(v => v.table.name === table.name)) { note.value = '已选同名表，请在表和字段中核对。'; return }
    if (picks.value.length >= 8) { note.value = '最多引用 8 张表。'; return }
    const item = reactive<AssistantPick>({ table, filter: '', page: 1 })
    picks.value = [...picks.value, item]
    note.value = ''
    if (source.blocked) note.value = '会话忙或处于事务中，仅引用表名。'
    else void loadFields(item)
  }
  return { action, question, sql, masked, expanded, useDialect, picks, fields, tableNames, reading, note, limit, ready,
    input, attach, detach, resetDraft, restore, reuse, loadFields, chooseTable }
}
