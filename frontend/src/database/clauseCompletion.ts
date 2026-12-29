import type { Completion, CompletionContext } from '@codemirror/autocomplete'
import type { Column } from './api'
import { quote } from './dialect.ts'
import { codeOnly } from './sqlCompletion.ts'

export function clauseCompletion(engine: string, order: boolean, columns: () => Column[]) {
  return codeOnly((ctx: CompletionContext) => {
    const word = ctx.matchBefore(/[\p{L}\p{N}_$]+/u)
    if (!ctx.explicit && !word) return null
    const from = word?.from ?? ctx.pos
    const before = ctx.state.sliceDoc(Math.max(0, from - 128), from).trimEnd()
    if (/["'\x60\[]/.test(ctx.state.sliceDoc(Math.max(0, from - 1), from))) return null
    const tail = /^[\p{L}\p{N}_$]*/u.exec(ctx.state.sliceDoc(ctx.pos, ctx.pos + 512))![0]
    const field = !before || (order ? /,$/ : /(?:[(,]|\b(?:AND|OR))$/i).test(before)
    const keywords = order ? ['ASC', 'DESC'] : /\bIS$/i.test(before) ? ['NULL', 'NOT NULL']
      : /\bIS\s+NOT$/i.test(before) ? ['NULL'] : /\bNOT$/i.test(before) ? ['LIKE', 'IN', 'BETWEEN']
      : ['AND', 'OR', 'IS NULL', 'IS NOT NULL', 'BETWEEN', 'LIKE', 'NOT LIKE', 'IN', 'NOT IN']
    if (!ctx.explicit && !tail && !field && /^(?:NULL|TRUE|FALSE|ASC|DESC|AND|OR|BETWEEN|IN|LIKE)$/i.test(word!.text)) return null
    const options: Completion[] = []
    if (field || ctx.explicit) {
      for (const col of columns()) {
        const name = quote(engine, col.name)
        if (name === word?.text && !ctx.explicit && !tail) return null
        options.push({ label: col.name, type: 'property', apply: name, detail: [col.type, col.comment?.slice(0, 36)].filter(Boolean).join(' · ') })
      }
    }
    if (!field) for (const label of keywords) {
      if (label !== word?.text?.toUpperCase() || ctx.explicit || tail) options.push({ label, type: 'keyword' })
    }
    return { from, to: ctx.pos + tail.length, options }
  })
}
