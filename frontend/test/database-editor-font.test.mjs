import assert from 'node:assert/strict'
import test from 'node:test'
import { EditorState } from '@codemirror/state'
import { EditorView } from '@codemirror/view'
import { history, undo, undoDepth } from '@codemirror/commands'
import { editorFont, syncEditorFont } from '../src/database/sqlEditorFont.ts'
import { showSQLExecution, sqlExecutionMarks } from '../src/database/sqlExecutionMarks.ts'

test('font sizes persist separately, ignore corrupt values and still work without storage', async t => {
  const old = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  const storage = new Map([['work-studio.sql.font-size', '35'], ['work-studio.database.browser.font-size', '12.5']])
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value),
  } })
  t.after(() => { if (old) Object.defineProperty(globalThis, 'localStorage', old); else delete globalThis.localStorage })
  const first = await import('../src/database/sqlFont.ts?initial')
  assert.deepEqual([first.browserFontSize.value, first.sqlFontSize.value], [12, 13])
  first.browserFontSize.value = 26
  first.zoomSqlFont({ ctrlKey: true, deltaY: -1, preventDefault() {}, stopPropagation() {} })
  const next = await import('../src/database/sqlFont.ts?reopen')
  assert.deepEqual([next.browserFontSize.value, next.sqlFontSize.value], [24, 14])
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, get() { throw Error('storage disabled') } })
  const session = await import('../src/database/sqlFont.ts?temporary')
  session.browserFontSize.value = 8
  session.sqlFontSize.value = 19
  assert.deepEqual([session.browserFontSize.value, session.sqlFontSize.value], [10, 19])
})

// Use CodeMirror's actual theme and transaction handling without a browser.
// A CSS-only change or requestMeasure() alone won't invalidate line metrics
// on short documents that always fill the pane.
function pane(readOnly = false) {
  const view = {
    state: EditorState.create({
      doc: 'SELECT 1;\nSELECT 2;', selection: { anchor: 3, head: 5 },
      extensions: [editorFont(13), history(), sqlExecutionMarks, EditorState.readOnly.of(readOnly)],
    }),
    get theme() { return Reflect.get(EditorView.prototype, 'themeClasses', this) },
    dispatch(change) { view.state = change.state ?? view.state.update(change).state },
  }
  return view
}

test('zoom invalidates CodeMirror line metrics without changing SQL, selection, undo or execution marks', () => {
  const view = pane()
  const initial = view.theme
  view.dispatch({ changes: { from: view.state.doc.length, insert: '\nSELECT 3;' } })
  view.dispatch({ effects: showSQLExecution.of({ successOffsets: [0], failureOffset: 10 }) })
  const before = view.state
  syncEditorFont(view, 14)
  assert.notEqual(view.theme, initial)
  assert.equal(view.state.doc, before.doc)
  assert.equal(view.state.selection, before.selection)
  assert.equal(view.state.field(sqlExecutionMarks), before.field(sqlExecutionMarks))
  assert.equal(undoDepth(view.state), 1)
  syncEditorFont(view, 13)
  assert.equal(view.theme, initial)
  assert.ok(undo(view))
  assert.equal(view.state.doc.toString(), 'SELECT 1;\nSELECT 2;')
})

test('split, restored and read-only views reuse the theme and skip unchanged sizes', () => {
  const primary = pane(), secondary = pane(), ddl = pane(true)
  const snapshot = primary.state
  for (const view of [primary, secondary, ddl]) {
    syncEditorFont(view, 23)
    const state = view.state
    syncEditorFont(view, 23)
    assert.equal(view.state, state)
    assert.equal(view.theme, primary.theme)
  }
  assert.ok(ddl.state.readOnly)
  primary.state = snapshot
  assert.notEqual(primary.theme, secondary.theme)
  syncEditorFont(primary, 23)
  assert.equal(primary.theme, secondary.theme)
})
