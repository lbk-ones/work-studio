import { isolateHistory } from '@codemirror/commands'
import type { EditorState } from '@codemirror/state'
import { ref } from 'vue'
import { dialect, forceQuote } from './dialect.ts'
import { sqlReservedWords } from './sqlCompletion.ts'
import { sqlEscapeEdits, sqlIdentifierQuoteEdits, sqlLineCommentEdits } from './sqlScript.ts'

export type SQLCleanup = 'escape' | 'identifiers' | 'comments'

// A split editor shares one document. Copies and other tabs have their own
// confirmation choice, even if they display exactly the same saved script.
export function useEditorClear<T extends { sql: string }>(current: () => T | undefined, clear: () => void) {
  const skipped = new WeakSet<T>()
  function request() {
    const target = current()
    if (!target?.sql) return
    if (skipped.has(target)) return clear()
    const before = target.sql
    const skipClear = ref(false)
    return {
      action: '清空', skipClear,
      run() {
        if (current() !== target || target.sql !== before) return
        if (skipClear.value) skipped.add(target)
        clear()
      },
    }
  }
  return { request, reset: (target: T) => skipped.delete(target) }
}

export function cleanupSQL(state: EditorState, engine: string, action: SQLCleanup) {
  if (state.readOnly || !state.doc.length) return
  const { language } = dialect(engine)
  const selections = state.selection.ranges.filter(range => !range.empty)
  const ranges = selections.length ? selections : undefined
  const text = state.doc.toString()
  let changes
  if (action === 'escape') {
    changes = sqlEscapeEdits(text, language, ranges, (name, manual) => {
      // Preserve the meaning of bare identifiers in case-folding databases.
      // A single explicitly selected word requests its exact spelling.
      if (!manual) {
        if (language === 'postgresql' || language.startsWith('opengauss')) name = name.toLowerCase()
        if (language === 'plsql' || language === 'dm' || language === 'db2' || engine === 'h2') name = name.toUpperCase()
      }
      return forceQuote(engine, name)
    }, sqlReservedWords(engine))
  } else {
    const edits = action === 'identifiers' ? sqlIdentifierQuoteEdits : sqlLineCommentEdits
    changes = edits(text, language, ranges)
  }
  if (changes.length) return state.update({
    changes, annotations: isolateHistory.of('full'), userEvent: 'input.sqlCleanup', scrollIntoView: true,
  })
}
