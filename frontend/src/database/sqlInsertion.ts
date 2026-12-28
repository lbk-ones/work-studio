import type { EditorState } from '@codemirror/state'
import type { EditorLanguage } from './dialect'
import { splitSQL } from './sqlScript.ts'

// Complete statements need separators at script boundaries. Inside a query
// (e.g. a subquery) and for an explicit selection, respect the exact range.
export function queryInsertion(state: EditorState, text: string, language?: EditorLanguage) {
  const { from, to, empty } = state.selection.main
  const edit = { from, to, insert: text }
  if (!empty || !state.doc.length || !language) return edit

  const doc = state.doc.toString()
  const previous = splitSQL(doc, language).findLast(stmt => stmt.from < from)
  if (previous && previous.to > from) return edit
  // A caret just before the previous semicolon belongs to that statement.
  if (previous && previous.end > from && doc[previous.end - 1] === ';')
    edit.from = edit.to = previous.end

  const before = doc.slice(0, edit.from)
  const after = doc.slice(edit.to)
  if (previous && !before.slice(previous.to).trim() && (previous.endsInLineComment || !previous.sql.endsWith(';'))) {
    if (!previous.endsInLineComment && previous.sql.endsWith('(')) return edit
    // Keep trailing blank lines after the terminator in the same undo step.
    edit.from = previous.to
    const gap = before.slice(previous.to)
    const separator = previous.endsInLineComment ? '\n;' : ';'
    edit.insert = separator + (gap.includes('\n') ? gap : gap + '\n') + text
  } else if (/\S/.test(before.slice(before.lastIndexOf('\n') + 1))) {
    edit.insert = '\n' + text
  }
  if (after.trim() && !after.trimStart().startsWith(';')) {
    if (!text.trimEnd().endsWith(';')) edit.insert += ';'
    if (!/^\s*\n/.test(after)) edit.insert += '\n'
  }
  return edit
}
