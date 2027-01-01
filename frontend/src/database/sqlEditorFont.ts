import { Compartment, type Extension } from '@codemirror/state'
import { EditorView } from '@codemirror/view'

// CSS-only zoom leaves the content box at min-height: 100% in short scripts.
// CodeMirror then skips line measurements even after requestMeasure(). A theme
// change invalidates the line metrics without replacing the document or view.
const font = new Compartment()
const themes = new Map<number, Extension>()

function theme(size: number) {
  let value = themes.get(size)
  if (!value) {
    // Reuse one generated style per supported size across panes and sessions.
    value = EditorView.theme({ '.cm-scroller': { fontSize: size + 'px' } })
    themes.set(size, value)
  }
  return value
}

export function editorFont(size: number) {
  return font.of(theme(size))
}

export function syncEditorFont(view: EditorView, size: number) {
  const value = theme(size)
  if (font.get(view.state) !== value) view.dispatch({ effects: font.reconfigure(value) })
}
