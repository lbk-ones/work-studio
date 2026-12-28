import { RangeSet, StateEffect, StateField, type Range } from '@codemirror/state'
import { GutterMarker, lineNumberMarkers } from '@codemirror/view'

// A class-only marker keeps CodeMirror's real line number and active-line style.
const success = new class extends GutterMarker {
  elementClass = 'cm-sql-success'
}()

type Marks = {
  offsets?: readonly number[]
  processed: number
  lastLine: number
  markers: RangeSet<GutterMarker>
}
const empty: Marks = { processed: 0, lastLine: -1, markers: RangeSet.empty }
export const showSQLSuccess = StateEffect.define<readonly number[] | undefined>()
export const sqlExecutionMarks = StateField.define<Marks>({
  create: () => empty,
  update(value, tr) {
    if (tr.docChanged) return empty
    for (const effect of tr.effects) {
      if (!effect.is(showSQLSuccess)) continue
      const offsets = effect.value
      if (!offsets?.length) return empty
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
      return { offsets, processed: offsets.length, lastLine, markers: previous.markers.update({ add }) }
    }
    return value
  },
  provide: field => lineNumberMarkers.from(field, value => value.markers),
})
