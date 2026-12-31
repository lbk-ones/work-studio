import type { Cell, Column, DBObject, GridEdit, Request, Response } from './api'
import { analytical, baseTable } from './dialect.ts'
import { editBlock, editRequest, fieldChanged, fieldsFor, locked, validateField, type GridField } from './gridEdit.ts'

const maxRows = 1000
const maxCells = 100000
const maxBytes = 2800 * 1024
const historyBudget = 16 * 1024 * 1024
const tooLarge = '本次变更过大，请减少行数或分批提交'

// A final line break terminates a row, while blank fields and interior blank
// rows are real values. Accept Excel quoting and Work Studio's \N convention.
export function gridClipboard(text: string): Cell[][] {
  if (text.length > maxBytes) throw new Error(tooLarge)
  const rows: Cell[][] = []
  let row: Cell[] = [], next = 0, cells = 0
  while (true) {
    let value: Cell
    if (text[next] === '"') {
      const start = ++next
      for (;;) {
        const quote = text.indexOf('"', next)
        if (quote === -1) throw new Error('粘贴内容中有未闭合的引号')
        next = quote + 1
        if (text[next] !== '"') break
        next++
      }
      value = text.slice(start, next - 1).replaceAll('""', '"')
      if (next < text.length && !'\t\r\n'.includes(text[next])) throw new Error('引号后的内容无效，请使用制表符分列')
    } else {
      const start = next
      while (next < text.length) {
        const c = text.charCodeAt(next)
        if (c === 9 || c === 13 || c === 10) break // tab, CR or LF
        next++
      }
      value = text.slice(start, next)
      if (value === '\\N') value = null
    }
    if (value?.startsWith('\\\\')) value = value.slice(1)
    if (++cells > maxCells || row.length >= 4096) throw new Error(tooLarge)
    row.push(value)
    if (text[next] === '\t') { next++; continue }
    if (rows.length >= maxRows) throw new Error('单次粘贴最多 1000 行')
    if (rows.length && row.length !== rows[0].length) throw new Error('第 ' + (rows.length + 1) + ' 行的粘贴列数不一致')
    rows.push(row)
    if (text[next] === '\r' && text[next+1] === '\n') next++
    if (++next >= text.length) break
    row = []
  }
  return rows
}

export type DraftSource = {
  table: DBObject; columns: Column[]; result: Response; engine: string; sessionId: string; profileId: string; inTransaction: boolean
}
export type DraftValue = Pick<GridField, 'kind' | 'text'>
export type DraftRow = {
  mode: 'update' | 'insert' | 'delete'
  fields: GridField[]
  cells: Cell[]
  cost: number
}
type Snapshot = {
  changes: Map<number, DraftRow>
  rows: Cell[][]
  cost: number
}

export function gridDraftBlock(engine: string, columns: Column[], result: Response) {
  if (result.readOnly) return '当前连接只读'
  if (result.truncated) return '当前页含截断值，请缩小查询范围后重试'
  if (analytical.has(engine) || engine === 'hive' || engine === 'trino') return '该连接不保证事务回滚，无法批量编辑'
  if (!columns.some(c => c.primaryKey)) return '批量编辑需要数据库主键'
  if (columns.length !== result.columns.length) return '当前页与表结构不一致，请刷新'
  return ''
}

function inResultOrder({ columns, result }: DraftSource) {
  const exact = new Map(columns.map(c => [c.name, c]))
  const folded = new Map(columns.map(c => [c.name.toLowerCase(), c]))
  const ordered = result.columns.map(({ name }) => exact.get(name) ?? (folded.size === columns.length && folded.get(name.toLowerCase())))
  const list = ordered.filter(Boolean) as Column[]
  if (list.length !== columns.length || new Set(list).size !== columns.length)
    throw new Error('无法按列名匹配表结构，请刷新表数据')
  return list
}

function asValue(cell: Cell): DraftValue {
  return cell === null ? { kind: 'null', text: '' } : { kind: 'value', text: cell }
}

function draftRow(mode: DraftRow['mode'], fields: GridField[]): DraftRow {
  let cost = fields.length * 96
  const cells = fields.map(f => {
    if (f.kind !== 'value') return null
    if (f.text !== f.original) cost += f.text.length * 2
    return f.text
  })
  return { mode, fields, cells, cost }
}

// Snapshots share all unchanged rows, including the original cursor page.
// The grid wraps this object with shallowReactive so ordinary page reads
// never proxy the staged cells or clone the original result.
export class GridDraft {
  readonly source: DraftSource
  readonly columns: Column[]
  current: Snapshot
  private past: Snapshot[] = []
  private future: Snapshot[] = []
  constructor(source: DraftSource) {
    if (!baseTable(source.table)) throw new Error('只能编辑基础表')
    const reason = gridDraftBlock(source.engine, source.columns, source.result)
    if (reason) throw new Error(reason)
    this.source = source
    this.columns = inResultOrder(source)
    this.current = { changes: new Map(), rows: source.result.rows, cost: 0 }
  }

  get canUndo() { return !!this.past.length }
  get canRedo() { return !!this.future.length }
  undo() {
    if (!this.past.length) return
    this.future = [this.current, ...this.future]
    this.current = this.past[0]
    this.past = this.past.slice(1)
  }
  redo() {
    if (!this.future.length) return
    this.past = [this.current, ...this.past]
    this.current = this.future[0]
    this.future = this.future.slice(1)
  }

  private checkSize(count: number) {
    if (count > maxRows || count * this.columns.length > maxCells) throw new Error(tooLarge)
  }
  private record(changes: Map<number, DraftRow>) {
    this.checkSize(changes.size)
    if (changes.size === this.current.changes.size && [...changes].every(([row,item]) => this.current.changes.get(row) === item)) return
    const rows = this.source.result.rows.slice()
    let cost = rows.length * 8
    for (const [row, item] of changes) {
      cost += item.cost
      rows[row] = item.cells
    }
    if (cost > historyBudget) throw new Error(tooLarge)
    const history = [this.current, ...this.past].slice(0, 40)
    // Keep at least the most recent undo step, even for a single large edit.
    let n = 1, held = cost + history[0].cost
    while (n < history.length && (held += history[n].cost) <= historyBudget) n++
    this.past = history.slice(0, n)
    this.future = []
    this.current = { rows, changes, cost }
  }

  editable(row: number, index: number) {
    const mode = this.current.changes.get(row)?.mode ?? 'update'
    return !!this.columns[index] && !!this.current.rows[row] && !locked(this.source.engine, mode, this.columns[index])
  }

  private initial(row: number, mode: DraftRow['mode']) {
    if (mode !== 'insert') {
      const reason = editBlock(this.source.engine, this.columns, this.source.result, row)
      if (reason) throw new Error('第 ' + (row + 1) + ' 行 · ' + reason)
    }
    return fieldsFor({ ...this.source, mode, columns: this.columns, row })
  }
  private stage(row: number, indexes: number[], edits: DraftValue[], adding = false, pasteLength = 0) {
    const previous = this.current.changes.get(row)
    const mode = adding ? 'insert' : previous?.mode ?? 'update'
    if (mode === 'delete') throw new Error('第 ' + (row+1) + ' 行已标记删除，请先撤销')
    const fields = previous?.fields.slice() ?? this.initial(row, mode)
    let changed = false
    let detach: GridField[] | undefined
    for (const [i, index] of indexes.entries()) {
      const field = fields[index]
      if (!field) throw new Error('内容超出可见列范围')
      const next = { ...field, ...edits[i] }
      if (field.kind === next.kind && (field.kind !== 'value' || field.text === next.text)) continue
      if (locked(this.source.engine, mode, field.column))
        throw new Error('第 ' + (row + 1) + ' 行 · ' + field.column.name + ' 为主键、自增列或生成列，不能修改')
      if (next.kind === 'default' && mode === 'update' && this.source.engine === 'sqlite')
        throw new Error('SQLite 不支持 UPDATE SET DEFAULT')
      const error = validateField(this.source.engine, next)
      if (error) throw new Error('第 ' + (row+1) + ' 行 · ' + field.column.name + ' · ' + error)
      if (next.kind !== 'value') next.text = ''
      else if (next.text === next.original) next.text = next.original
      else if (next.text && pasteLength - next.text.length > 48) (detach ??= []).push(next)
      fields[index] = next
      changed = true
    }
    if (!adding && !changed) return previous
    if (mode === 'update' && !fields.some(fieldChanged)) return
    // A short slice can pin the entire TSV in each undo snapshot. Detach
    // only changed strings, in one call per row, preserving UTF-16 verbatim.
    // Skip small slices whose excess fits the 96-byte field allowance.
    if (detach) {
      const values = structuredClone(detach.map(f => f.text))
      for (let i = 0; i < detach.length; i++) detach[i].text = values[i]
    }
    return draftRow(mode, fields)
  }

  fill(rows: number[], index: number, value: DraftValue) {
    this.checkSize(rows.length)
    if (value.kind === 'value' && value.text.length * rows.length > maxBytes) throw new Error(tooLarge)
    const changes = new Map(this.current.changes)
    for (const row of rows) {
      const item = this.stage(row, [index], [value])
      if (item) changes.set(row, item)
      else changes.delete(row)
    }
    this.record(changes)
  }

  paste(start: number, visible: number[], text: string, append = false) {
    const cells = gridClipboard(text)
    this.checkSize(cells.length)
    if (append) start = this.current.rows.length
    else if (start < 0 || start + cells.length > this.current.rows.length)
      throw new Error('粘贴内容超出本页记录范围。新增记录请使用“粘贴新行”。')
    if (cells[0].length > visible.length) throw new Error('粘贴内容超出可见列范围')
    const indexes = visible.slice(0, cells[0].length)
    const changes = new Map(this.current.changes)
    for (const [offset, row] of cells.entries()) {
      const index = start + offset
      const item = this.stage(index, indexes, row.map(asValue), append, text.length)
      if (item) changes.set(index, item)
      else changes.delete(index)
    }
    this.record(changes)
  }

  add() {
    this.checkSize(this.current.changes.size+1)
    const row = this.current.rows.length
    this.record(new Map(this.current.changes).set(row, draftRow('insert', this.initial(row, 'insert'))))
  }

  remove(rows: number[]) {
    this.checkSize(rows.length)
    const changes = new Map(this.current.changes)
    const first = this.source.result.rows.length
    for (const row of rows) {
      if (row >= first) changes.delete(row)
      else changes.set(row, draftRow('delete', this.initial(row, 'delete')))
    }
    // Newly added rows have no persisted identity and can be dropped. Do not
    // move any existing record, even when multiple deletes are interleaved.
    let target = first
    for (let i = first; i < this.current.rows.length; i++) {
      const item = changes.get(i)
      if (!item) continue
      if (target !== i) { changes.delete(i); changes.set(target, item) }
      target++
    }
    this.record(changes)
  }

  plan() {
    const { table, inTransaction, engine, result } = this.source
    const blocked = gridDraftBlock(engine, this.columns, result)
    if (blocked) throw new Error(blocked)
    if (!this.current.changes.size) throw new Error('没有待提交的变更')
    const identities = new Set<string>()
    const edits: GridEdit[] = []
    const request: Request = {
      action: 'editRows', table: table.name, schema: table.schema, catalog: table.catalog, edits,
      expectTransaction: inTransaction,
    }
    let parameterCount = 0, size = 0
    const entries = [...this.current.changes.entries()].sort(([a],[b]) => a - b).map(([row, item]) => {
      const { fields, mode } = item
      if (mode !== 'insert') {
        const identity = JSON.stringify(fields.filter(f => f.column.primaryKey).map(f => f.original))
        if (identities.has(identity)) throw new Error('存在重复主键，请刷新表数据')
        identities.add(identity)
      }
      let command: Request
      try {
        command = editRequest({ engine, table, result, mode, row, columns: this.columns }, fields, true)
      } catch (error) {
        throw new Error('第 ' + (row + 1) + ' 行 · ' + (error instanceof Error ? error.message : String(error)))
      }
      const { sql, paramTypes, params } = command
      if (!sql || !params || !paramTypes || command.action !== 'query') throw new Error('当前引擎不支持事务网格变更')
      const prev = edits.at(-1)
      if (!prev || prev.sql !== sql || prev.paramTypes.length !== paramTypes.length ||
        prev.paramTypes.some((type, i) => type !== paramTypes[i])) {
        edits.push({ sql, paramTypes, rows: [params] })
        size += sql.length + paramTypes.reduce((n, t) => n + t.length, 0)
      } else prev.rows.push(params)
      size += params.reduce((n, v) => n + (v?.length ?? 4), 0)
      parameterCount += params.length
      if (parameterCount > maxCells || size > maxBytes) throw new Error(tooLarge)
      return { row, item, sql: edits.at(-1)!.sql }
    })
    // The desktop envelope and Go's HTML escapes consume part of the frame.
    const json = JSON.stringify(request)
    let bytes = new TextEncoder().encode(json).length
    if (/[<>&\u2028\u2029]/.test(json)) {
      // Avoid materializing millions of regex matches for repeated '<' etc.
      for (let i = 0; i < json.length && bytes <= maxBytes; i++) {
        const n = json.charCodeAt(i)
        if (n === 60 || n === 62 || n === 38) bytes += 5
        if (n === 0x2028 || n === 0x2029) bytes += 3
      }
    }
    if (bytes > maxBytes - 1024) throw new Error(tooLarge)
    return { entries, request, snapshot: this.current }
  }
}
