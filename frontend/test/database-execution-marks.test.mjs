import test from 'node:test'
import assert from 'node:assert/strict'
import { EditorState } from '@codemirror/state'
import { lineNumberMarkers } from '@codemirror/view'
import { showSQLSuccess, sqlExecutionMarks } from '../src/database/sqlExecutionMarks.ts'
import { selectSQL, splitSQL } from '../src/database/sqlScript.ts'

function markedLines(state) {
  const result = []
  const [markers] = state.facet(lineNumberMarkers)
  markers.between(0, state.doc.length, (from, to, marker) => {
    assert.equal(marker.elementClass, 'cm-sql-success')
    assert.equal(marker.toDOM, undefined, 'retain the line number')
    assert.equal(from, state.doc.lineAt(from).from)
    result.push(state.doc.lineAt(from).number)
  })
  return result
}

test('success uses the first SQL token after comments, respecting selected UTF-16 offsets and dialects', () => {
  const doc = "SELECT '🪶'; -- trailing\n/* header /* nested */ */\n SELECT\n   2;\n-- next\n  SELECT 3;"
  const statements = selectSQL(doc, 'postgresql', doc.indexOf('--'), doc.length, 'statement')
  assert.equal(statements.length, 2)
  assert.match(statements[0].sql, /^-- trailing/)
  for (const stmt of statements) assert.equal(doc.slice(stmt.from, stmt.to), stmt.sql)
  const state = EditorState.create({ doc, extensions: [sqlExecutionMarks] })
  const effects = showSQLSuccess.of(statements.map(s => s.codeFrom))
  assert.deepEqual(markedLines(state.update({ effects }).state), [3, 6])
  for (const [engine, text, start] of [
    ['mysql', '# skip\n/*! SET @test = 1 */;', '/*!'],
    ['mysql', 'DELIMITER //\n/* hint */\nSELECT 3//', 'SELECT'],
    ['plsql', '-- header\n   SET SERVEROUTPUT ON\n', 'SET'],
    ['doris', '--header\n SELECT 1;', 'SELECT'],
  ]) assert.equal(splitSQL(text, engine)[0].codeFrom, text.indexOf(start))
})

test('success marks follow append-only runs, single-line batches, restored editor states and edits', () => {
  const doc = 'SELECT 1; SELECT 2;\nSELECT 3;\nSELECT 4;'
  const offsets = [0]
  let state = EditorState.create({ doc, extensions: [sqlExecutionMarks] })
  const update = values => { state = state.update({ effects: showSQLSuccess.of(values) }).state }
  update(offsets)
  assert.deepEqual(markedLines(state), [1])
  const snapshot = state
  offsets.push(doc.indexOf('SELECT 2'), doc.indexOf('SELECT 3'))
  update(offsets)
  assert.deepEqual(markedLines(state), [1, 2])
  assert.deepEqual(markedLines(snapshot), [1])
  update([doc.indexOf('SELECT 4')])
  assert.deepEqual(markedLines(state), [3])
  update(undefined)
  assert.deepEqual(markedLines(state), [])
  state = snapshot
  update(offsets)
  assert.deepEqual(markedLines(state), [1, 2])
  state = state.update({ changes: { from: 0, insert: '-- edited\n' } }).state
  assert.deepEqual(markedLines(state), [])
})
