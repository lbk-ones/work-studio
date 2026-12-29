import { RangeSet, StateEffect, StateField, type Range } from '@codemirror/state'
import { GutterMarker, lineNumberMarkers } from '@codemirror/view'

// A class-only marker keeps CodeMirror's real line number and active-line style.
const success = new class extends GutterMarker {
  elementClass = 'cm-sql-success'
}()
const failure = new class extends GutterMarker {
  elementClass = 'cm-sql-failure'
}()

type Execution = { successOffsets?: readonly number[], failureOffset?: number }
type Marks = {
  offsets?: readonly number[]
  processed: number
  lastLine: number
  markers: RangeSet<GutterMarker>
}
const empty: Marks = { processed: 0, lastLine: -1, markers: RangeSet.empty }
export const showSQLExecution = StateEffect.define<Execution>()
export const sqlExecutionMarks = StateField.define<Marks>({
  create: () => empty,
  update(value, tr) {
    if (tr.docChanged) return empty
    for (const effect of tr.effects) {
      if (!effect.is(showSQLExecution)) continue
      const { successOffsets: offsets = [], failureOffset } = effect.value
      if (!offsets.length && failureOffset === undefined) return empty
      // Each run appends offsets in script order. Only visit new statements,
      // including when a background tab finishes while its view is detached.
      const previous = offsets === value.offsets && offsets.length >= value.processed ? value : empty
      let lastLine = previous.lastLine
      const add: Range<GutterMarker>[] = []
      for (let i = previous.processed; i < offsets.length; i++) {
        const pos = offsets[i]
        if (!Number.isInteger(pos) || pos < 0 || pos >= tr.newDoc.length) continue
        const line = tr.newDoc.lineAt(pos).from
        if (line <= lastLine) continue
        lastLine = line
        add.push(success.range(line))
      }
      const markers = previous.markers.update({ add })
      if (failureOffset !== undefined && Number.isInteger(failureOffset) && failureOffset >= 0 && failureOffset < tr.newDoc.length) {
        // A failure ends the run and takes precedence over a success on the same line.
        const line = tr.newDoc.lineAt(failureOffset).from
        return { ...empty, markers: markers.update({
          filterFrom: line, filterTo: line, filter: () => false, add: [failure.range(line)],
        }) }
      }
      return { offsets, processed: offsets.length, lastLine, markers }
    }
    return value
  },
  provide: field => lineNumberMarkers.from(field, value => value.markers),
})
