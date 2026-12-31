import type { EditorState } from '@codemirror/state'

// Keep the eager editor dependency tiny. No selected text means no SQL, and
// ambiguous ranges or huge selections must not fall back to the document.
export function assistantSelection(state?: EditorState): string | null {
  if (!state) return ''
  const { from, to } = state.selection.main
  if (state.selection.ranges.length !== 1 || to - from > 24 * 1024) return null
  return from === to ? '' : state.sliceDoc(from, to)
}
