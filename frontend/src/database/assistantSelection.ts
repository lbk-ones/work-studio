import type { EditorState } from '@codemirror/state'
import type { EditorLanguage } from './dialect'
import { selectSQL } from './sqlScript.ts'

// Keep the eager editor dependency tiny. No selected text means no SQL, and
// ambiguous ranges or huge selections must not fall back to the document.
export function assistantSelection(state?: EditorState): string | null {
  if (!state) return ''
  const { from, to } = state.selection.main
  if (state.selection.ranges.length !== 1 || to - from > 24 * 1024) return null
  return from === to ? '' : state.sliceDoc(from, to)
}

// Invoked only by the explicit reference button. Avoid scanning an entire
// multi-megabyte script on the UI thread. A range can still be selected there.
export function assistantStatement(state: EditorState | undefined, language: EditorLanguage) {
  if (!state) return ''
  const selection = assistantSelection(state)
  if (selection !== '') return selection
  if (state.doc.length > 512 * 1024) return null
  const pos = state.selection.main.head
  const statement = selectSQL(state.doc.toString(), language, pos, pos, 'statement')[0]
  if (!statement) return ''
  return statement.sql.length > 24 * 1024 ? null : statement.sql
}
