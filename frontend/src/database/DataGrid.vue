<script lang="ts">
// A structure tab unmounts the grid. Associate its view only with the live
// page, so evicting or rerunning a result also releases the saved position.
const gridViews = new WeakMap<Response, {
  top: number; left: number; anchor: Point; focus: Point; widths: number[]; hidden: Set<number>; pin: number
  sort: GridSort[]; draft: GridSort[]; wholeRows?: Set<number>; wholeColumn: boolean
}>()
// Survive paging and table re-queries without retaining closed result tabs.
const transposedViews = new WeakSet<object>()
</script>

<script setup lang="ts">
import type { InputInstance } from 'element-plus'
import { computed, defineAsyncComponent, inject, nextTick, onBeforeUnmount, onMounted, reactive, ref, shallowReactive, shallowRef, watch, type Ref } from 'vue'
import { ArrowDown, ArrowLeftRight, ArrowUp, ArrowUpDown, Braces, Check, ChevronDown, ChevronLeft, ChevronRight, ChevronUp, Columns3, Copy, CopyPlus,
  Download, Eye, EyeOff, FileText, KeyRound, Maximize2, Pencil, Pin, PinOff, Plus, RefreshCw, Search,
  ClipboardPlus, Redo2, Sigma, SquarePen, Table2, Trash2, Undo2, Upload, X } from 'lucide-vue-next'
import Modal from '../components/Modal.vue'
import { copyText, errorText, useStudio } from '../studio'
import type { Column, DBObject, Profile, Response } from './api'
import { completeColumns } from './workspace'
import { analytical, baseTable, quote, sqlEngine, tableSQL, viewKind } from './dialect'
import { columnWindow, copyRange, filterDraft, gridLayout, gutter, headerHeight, inside, measuredWidth, rectangle,
  prettyJSON, revealOffset, rowHeight, rowWindow, searchIndex, selectionStats, sortedPage, transposedLayout,
  type CopyFormat, type GridSort, type LayoutColumn, type Point } from './grid'
import { copyInClause, copyInserts, formatOrder, parseOrder, updateOrder } from './gridSql'
import PageSizeSelect from './PageSizeSelect.vue'
import SortChoice from './SortChoice.vue'
import { isView } from './tableActions'
import { editBlock, fieldChanged, locked, type EditMode } from './gridEdit'
import { GridDraft, gridDraftBlock, type DraftSource, type DraftValue } from './gridDraft'
const GridChangePreview = defineAsyncComponent(() => import('./GridChangePreview.vue'))
const GridRowEditor = defineAsyncComponent(() => import('./GridRowEditor.vue'))
const TransferDialog = defineAsyncComponent(() => import('./TransferDialog.vue'))

const props = defineProps<{
  result: Response; profile: Profile; sessionId: string; table?: DBObject; description?: Response
  viewOwner?: object
  mainBusy?: boolean; transferBusy?: boolean; gridEdits?: boolean
  loadingColumns?: boolean; columnsError?: string; previousSession?: boolean; replayBlocked?: boolean
  order?: string; appliedOrder?: string; projected?: boolean; pageSize?: number; cachedOnly?: boolean
  sourceSql?: string; references?: string[][]; busy: boolean; page: number; canPrevious: boolean; inTransaction: boolean
}>()
const emit = defineEmits<{
  next: []; previous: []; refresh: [source?: 'toolbar']; sql: [text: string]; running: [active: boolean]; transaction: [active: boolean]
  reloadColumns: []
  sort: [clause: string]; filter: [clause: string]; pageSize: [size: number]; allFields: []; dropView: []
}>()
const store = useStudio()
const databaseActive = inject('databaseActive', computed(() => true))
const databaseVisible = inject('databaseVisible', databaseActive)
const viewport = ref<HTMLElement>()
const columnBox = ref<InputInstance>()
const searchBox = ref<InputInstance>()
const surface = ref<HTMLElement>()
const pos = reactive({ left: 0, top: 0, width: 780, height: 250 })
const transposed = ref(transposedViews.has(props.viewOwner ?? props.result))
const widths = ref<number[]>([])
const hidden = ref(new Set<number>())
const pin = ref(-1)
const columnsOpen = ref(false)
const columnQuery = ref('')
const columnTop = ref(0)
const columnList = ref<HTMLElement>()
const showSearch = ref(false)
const keyword = ref('')
const filter = ref('')
const match = ref(0)
const inspecting = ref(false)
const statsOpen = ref(false)
const pretty = ref(true)
const transfer = ref<'import' | 'export'>()
const editing = shallowRef<{ mode: EditMode; row: number; source: DraftSource; selected?: number[] }>()
const draft = shallowRef<GridDraft>()
const draftGuard = inject<{ editing: Ref<boolean>; running: Readonly<Ref<boolean>>; disabled: Readonly<Ref<boolean>> } | undefined>('databaseGridDraft', undefined)
const preview = shallowRef<ReturnType<GridDraft['plan']>>()
const editCell = ref<{ row: number; index: number; value: DraftValue }>()
const input = ref<HTMLTextAreaElement>()
const draftProblem = ref('')
const draftFailure = ref('')
const draftDialog = ref<'fill' | 'append' | 'discard'>()
const draftColumn = ref(0)
const draftValue = ref<DraftValue>({ kind: 'value', text: '' })
const insertTarget = ref<string>()
const targetPath = computed(() => insertTarget.value?.split('.').map(part => part.trim()))
const pageSort = ref<GridSort[]>([])
const draftSort = ref<GridSort[]>([])
const chooseFields = ref(false)
const engine = computed(() => sqlEngine(props.profile, props.result.compatibility))
const sortColumns = computed(() => props.description?.columns.length ? props.description.columns : props.result.columns)
const tableDraft = computed(() => parseOrder(engine.value, props.order ?? '', sortColumns.value))
const pending = computed(() => props.table ? props.order !== props.appliedOrder : !sameOrder(draftSort.value, pageSort.value))
const activeSort = computed(() => props.table ? parseOrder(engine.value, props.appliedOrder ?? '', sortColumns.value) ?? [] : pageSort.value)
function sameOrder(a: GridSort[], b: GridSort[]) {
  return a.length === b.length && a.every((t, i) => t.index === b[i].index && t.direction === b[i].direction)
}
function sortIndex(field: LayoutColumn) {
  return props.table ? sortColumns.value.findIndex(c => c.name === field.column.name) : field.index
}
function directionOf(field: LayoutColumn, applied = false) {
  const terms = applied ? activeSort.value : props.table ? tableDraft.value : draftSort.value
  const index = sortIndex(field)
  return terms?.find(term => term.index === index)?.direction
}
const pageDraft = computed(() => draft.value?.source.result === props.result ? draft.value : undefined)
const rows = computed(() => pageDraft.value?.current.rows ?? (props.table ? props.result.rows : sortedPage(props.result.rows, props.result.columns, pageSort.value)))
const displayed = computed(() => rows.value === props.result.rows ? props.result : { ...props.result, rows: rows.value })
const menu = ref<{ x: number; y: number }>()
const menuPanel = ref<HTMLElement>()
const anchor = ref<Point>({ row: 0, col: 0 })
const focus = ref<Point>({ row: 0, col: 0 })
const focused = computed(() => layout.value.fields[focus.value.col])
const cell = computed(() => rows.value[focus.value.row]?.[focused.value?.index])
const range = computed(() => rectangle(anchor.value, focus.value))
// Whole rows can be disjoint. Keep the normal cell rectangle for dragging,
// column selection and the keyboard, with the same row order for every action.
const wholeRows = ref<Set<number>>()
const wholeColumn = ref(false)
// Keep the initial keyboard focus out of a first Ctrl-click.
let explicitCells = false
const selectedIndexes = computed(() => {
  if (wholeRows.value) return [...wholeRows.value].sort((a, b) => a - b)
  const { top, bottom } = range.value
  return rows.value.length ? Array.from({ length: bottom - top + 1 }, (_, i) => top + i) : []
})
const selectedRows = computed(() => selectedIndexes.value.map(index => rows.value[index]))
const selectedCount = computed(() => selectedIndexes.value.length)
const rowMarked = (row: number) => wholeRows.value?.has(row) ?? (row >= range.value.top && row <= range.value.bottom)
const cellMarked = (row: number, col: number) => wholeRows.value?.has(row) ?? inside(range.value, row, col)
const selectedFields = computed(() => layout.value.fields.slice(range.value.left, range.value.right + 1))
const selection = computed(() => {
  const fields = selectedFields.value
  return { columns: fields.map(field => field.column.name),
    rows: selectedRows.value.map(row => fields.map(field => row[field.index])) }
})
const layout = computed(() => gridLayout(props.result.columns, widths.value, hidden.value, pin.value, pos.width))
const draftColumns = computed(() => {
  const changes = draft.value
  if (!changes) return []
  return layout.value.fields.map(f => ({
    value: f.order, label: f.column.name + ' · ' + f.column.type,
    disabled: draftDialog.value === 'append' ? locked(engine.value, 'insert', changes.columns[f.index]) : !changes.editable(focus.value.row, f.index),
  }))
})
const stats = computed(() => selectionStats(selection.value.rows))
const vertical = computed(() => transposedLayout(layout.value.fields, rows.value.length, pin.value, pos))
const sheet = computed(() => transposed.value ? {
  width: vertical.value.label + rows.value.length * vertical.value.width + 'px',
  height: headerHeight + layout.value.fields.length * headerHeight + 'px',
} : { width: layout.value.width + 'px', height: headerHeight + rows.value.length * rowHeight + 'px' })

// Render the same headers, cells and handlers in either orientation. Keep the
// original record/field coordinates for selection, edits, copy and export.
const lines = computed(() => {
  if (transposed.value) {
    const { fields, records } = vertical.value
    return [
      { index: -1, fields: [], records, cells: [] },
      ...fields.map(f => ({ index: f.order, fields: [f], records: [], cells: records.map(row => ({ row, f })) })),
    ]
  }
  const fields = columnWindow(layout.value.fields, pos.left, pos.width, pin.value)
  return [
    { index: -1, fields, records: [], cells: [] },
    ...rowWindow(rows.value.length, pos.top, pos.height).map(row =>
      ({ index: row, fields: [], records: [row], cells: fields.map(f => ({ row, f })) })),
  ]
})
const pinWidth = computed(() => layout.value.fields[0]?.index === pin.value ? layout.value.fields[0].width : 0)
const hasRows = computed(() => !!rows.value.length)
const writable = computed(() => !props.projected && baseTable(props.table)
  && !props.profile.readOnly && !props.result.readOnly && !props.description?.readOnly)
const metadata = computed(() => props.description?.columns ?? [])
const ready = computed(() => writable.value && !props.previousSession && !props.loadingColumns &&
  completeColumns(props.description, props.result))
const upgradeGrid = '当前 Agent 不支持批量编辑，请先升级 Agent'
// Analytical drivers never advertise editRows, even on a current Agent.
const draftBlock = computed(() => !props.gridEdits && !analytical.has(engine.value) ? upgradeGrid :
  !ready.value ? '请先读取完整表结构' : gridDraftBlock(engine.value, metadata.value, props.result))
function captureSource(table: DBObject): DraftSource {
  return { engine: engine.value, table, columns: metadata.value, result: props.result, profileId: props.profile.id,
    sessionId: props.sessionId, inTransaction: props.inTransaction }
}
function sourceChanged(source: DraftSource) {
  return !ready.value || source.result !== props.result || source.sessionId !== props.sessionId || source.table !== props.table ||
    source.profileId !== props.profile.id || source.columns !== metadata.value || source.engine !== engine.value ||
    source.inTransaction !== props.inTransaction
}
// The dialog may still be loading when the next auto-refresh or click arrives.
// Hold the exact rows chosen at the time of the action throughout that delay.
function openEditor(mode: EditMode) {
  if (!props.table || !ready.value || editing.value || draft.value || props.busy || props.mainBusy) return
  editing.value = { mode, row: focus.value.row, source: captureSource(props.table),
    selected: mode === 'delete' ? selectedIndexes.value : undefined }
}
const editorStale = computed(() => {
  const initial = editing.value
  if (!initial) return false
  const selected = initial.selected
  return sourceChanged(initial.source) || initial.row !== focus.value.row ||
    !!selected && (selected.length !== selectedIndexes.value.length || selected.some((r,i) => selectedIndexes.value[i] !== r))
})
const draftStale = computed(() => {
  const source = draft.value?.source
  if (!source) return ''
  if (!props.gridEdits) return upgradeGrid
  if (sourceChanged(source))
    return '连接、事务或表结构已改变，请放弃变更后刷新'
  if (draftGuard?.disabled.value || props.mainBusy || (props.busy && !draftGuard?.editing.value)) return '当前连接不可用或正在写入'
  return ''
})
const draftDisabled = computed(() => !!(draftFailure.value || draftStale.value))
const amounts = computed(() => {
  const total = { insert: 0, update: 0, delete: 0 }
  draft.value?.current.changes.forEach(item => total[item.mode]++)
  return total
})
const stalePage = computed(() => props.previousSession || completeColumns(props.description) && !completeColumns(props.description, props.result))
const columnsNotice = computed(() => props.previousSession ? '当前页来自上次连接' : props.loadingColumns ? '正在读取列定义…'
  : stalePage.value ? '当前页与表结构不一致' : props.columnsError || '列定义不完整，暂时只读')
const byName = computed(() => new Map(metadata.value.map(col => [col.name, col])))
const blocked = computed(() => !selectedCount.value ? '请先选择记录' :
  editBlock(engine.value, metadata.value, props.result, focus.value.row))
const deleteReason = computed(() => wholeColumn.value ? '请点击行号选择要删除的记录' : blocked.value)
const deleteLabel = computed(() => selectedCount.value > 1 ? `删除选中的 ${selectedCount.value} 行` : '删除行')
const canDelete = computed(() => draft.value ? !draftDisabled.value && !wholeColumn.value && !!selectedCount.value :
  ready.value && !props.busy && !props.mainBusy && !deleteReason.value)
const hitList = computed(() => searchIndex(rows.value, layout.value.fields, filter.value))
const namedColumns = computed(() => {
  const q = columnQuery.value.trim().toLowerCase()
  return props.result.columns.map((column, index) => ({ column, index }))
    .filter(({ column }) => !q || (column.name + ' ' + column.type + ' ' + (byName.value.get(column.name)?.comment || '')).toLowerCase().includes(q))
})
const listed = computed(() => {
  const start = Math.max(0, Math.floor(columnTop.value / 40) - 3)
  return namedColumns.value.slice(start, start + 40).map((field, i) => ({ ...field, top: (i + start) * 40 }))
})
const jsonText = computed(() => prettyJSON(cell.value ?? ''))

const dragging = ref(false)
defineExpose({ focusGrid: () => viewport.value?.focus({ preventScroll: true }),
  editing: computed(() => !!(draft.value || editing.value || transfer.value || inspecting.value || statsOpen.value ||
  menu.value || insertTarget.value !== undefined || dragging.value || (writable.value && selectedCount.value > 1 && !wholeColumn.value))) })
let resizing: { index: number; origin: number; width: number } | undefined
let searchTimer: ReturnType<typeof setTimeout>
let observer: ResizeObserver | undefined
function measure() {
  const el = viewport.value
  if (el) Object.assign(pos, { top: el.scrollTop, left: el.scrollLeft, width: el.clientWidth, height: el.clientHeight })
}
function dragColumn(event: PointerEvent) {
  if (!resizing) return
  widths.value[resizing.index] = Math.min(1200, Math.max(74, resizing.width + event.clientX - resizing.origin))
}
function stopDrag() { dragging.value = false; resizing = undefined }
function onOutside(e: Event) {
  if (!(e.target as Element)?.closest?.('.grid-menu, .copy-trigger')) menu.value = undefined
}
onMounted(() => {
  if (savedView && viewport.value) {
    viewport.value.scrollTop = savedView.top
    viewport.value.scrollLeft = savedView.left
  }
  measure()
  observer = new ResizeObserver(measure)
  if (viewport.value) observer.observe(viewport.value)
  window.addEventListener('pointermove', dragColumn)
  window.addEventListener('pointerup', stopDrag)
  window.addEventListener('pointercancel', stopDrag)
  window.addEventListener('pointerdown', onOutside, true)
  window.addEventListener('blur', stopDrag)
})
onBeforeUnmount(() => {
  if (draft.value && draftGuard) draftGuard.editing.value = false
  gridViews.set(props.result, {
    top: pos.top, left: pos.left, anchor: anchor.value, focus: focus.value, widths: widths.value,
    hidden: hidden.value, pin: pin.value, sort: pageSort.value, draft: draftSort.value,
    wholeRows: wholeRows.value, wholeColumn: wholeColumn.value,
  })
  clearTimeout(searchTimer)
  observer?.disconnect()
  window.removeEventListener('pointermove', dragColumn)
  window.removeEventListener('pointerup', stopDrag)
  window.removeEventListener('pointercancel', stopDrag)
  window.removeEventListener('pointerdown', onOutside, true)
  window.removeEventListener('blur', stopDrag)
})
function place(point: Point, extend = false, reveal: boolean | 'row' = false) {
  wholeRows.value = undefined
  wholeColumn.value = false
  if (!extend) explicitCells = false
  const row = Math.max(0, Math.min(rows.value.length - 1, point.row))
  const col = Math.max(0, Math.min(layout.value.fields.length - 1, point.col))
  if (!extend) anchor.value = { row, col }
  focus.value = { row, col }
  if (reveal) revealFocus(reveal === 'row')
}
function revealFocus(rowOnly = false) {
  const el = viewport.value
  if (!el) return
  const { row, col } = focus.value
  const field = layout.value.fields[col]
  if (transposed.value) {
    const { label, width } = vertical.value
    el.scrollLeft = revealOffset(el.scrollLeft, el.clientWidth, label + row * width, width, label)
    if (!rowOnly && field && field.index !== pin.value)
      el.scrollTop = revealOffset(el.scrollTop, el.clientHeight, (col + 1) * headerHeight, headerHeight, pinWidth.value ? 2 * headerHeight : headerHeight)
  } else {
    if (!rowOnly && field && field.index !== pin.value)
      el.scrollLeft = revealOffset(el.scrollLeft, el.clientWidth, field.left, field.width, gutter + pinWidth.value)
    el.scrollTop = revealOffset(el.scrollTop, el.clientHeight, headerHeight + row * rowHeight, rowHeight, headerHeight)
  }
  measure()
}
async function toggleTranspose() {
  const owner = props.viewOwner ?? props.result
  transposed.value = !transposed.value
  if (transposed.value) transposedViews.add(owner)
  else transposedViews.delete(owner)
  menu.value = undefined
  await nextTick()
  if (!viewport.value) return
  viewport.value.scrollLeft = viewport.value.scrollTop = 0
  measure()
  revealFocus(!!wholeRows.value)
  viewport.value.focus({ preventScroll: true })
}
function select(row: number, col: number, event?: PointerEvent) {
  if (event && event.button !== 0) return
  if (event && (event.ctrlKey || event.metaKey || (event.shiftKey && wholeRows.value))) return selectRow(row, event)
  viewport.value?.focus({ preventScroll: true })
  place({ row, col }, event?.shiftKey)
  explicitCells = true
  dragging.value = !!event
}
function selectRow(row: number, event: MouseEvent | KeyboardEvent, reveal = false) {
  if (!hasRows.value) return
  viewport.value?.focus({ preventScroll: true })
  const end = Math.max(0, Math.min(rows.value.length - 1, row))
  const start = event.shiftKey ? anchor.value.row : end
  const additive = event.ctrlKey || event.metaKey
  const indexes = new Set(additive && (wholeRows.value || explicitCells) ? selectedIndexes.value : undefined)
  let active = end
  if (additive && !event.shiftKey && indexes.delete(end)) {
    active = indexes.size ? [...indexes].at(-1)! : end
  } else {
    for (let i = Math.min(start, end); i <= Math.max(start, end); i++) indexes.add(i)
  }
  anchor.value = { row: event.shiftKey ? start : active, col: 0 }
  place({ row: active, col: layout.value.fields.length - 1 }, true, reveal && 'row')
  wholeRows.value = indexes
}
function whole(col = -1) {
  viewport.value?.focus({ preventScroll: true })
  place({ row: 0, col: Math.max(col, 0) })
  place({ row: rows.value.length - 1, col: col < 0 ? layout.value.fields.length - 1 : col }, true)
  wholeColumn.value = col >= 0
  explicitCells = !wholeColumn.value
}
function lineStyle(index: number) {
  if (index < 0) return
  const offset = transposed.value && pinWidth.value && !index ? pos.top : index * (transposed.value ? headerHeight : rowHeight)
  return { top: headerHeight + offset + 'px' }
}
// Only compare visible values and their placement. A new response allocates
// fresh rows and columns even when only one cell has actually changed.
function rowMemo(index: number, cells: { f: LayoutColumn }[]) {
  // Headers (including transposed rows) have independent sort and edit controls.
  if (index < 0 || transposed.value) return [{}]
  const row = rows.value[index]
  const marked = rowMarked(index)
  const deps: unknown[] = [filter.value, pin.value, pin.value < 0 ? 0 : pos.left, layout.value.fields.length,
    focus.value.row === index ? focus.value.col : -1, marked ? range.value.left : -1, marked ? range.value.right : -1]
  deps.push(pageDraft.value?.current.changes.get(index))
  for (const { f } of cells) deps.push(f.index, f.order, f.left, f.width, row[f.index])
  return deps
}
function recordStyle(row: number) {
  const { label, width } = vertical.value
  return { left: label + row * width + 'px', width: width + 'px' }
}
function fieldStyle(field: LayoutColumn) {
  if (transposed.value) return { width: vertical.value.label + 'px' }
  return { left: (field.index === pin.value ? pos.left + gutter : field.left) + 'px', width: field.width + 'px' }
}
function toggleColumn(index: number) {
  if (hidden.value.has(index)) hidden.value.delete(index)
  else if (layout.value.fields.length > 1) {
    if (pin.value === index) pin.value = -1
    hidden.value.add(index)
  }
  place(focus.value)
}
function jump(index: number) {
  hidden.value.delete(index)
  const order = layout.value.fields.findIndex(f => f.index === index)
  place({ row: focus.value.row, col: order }, false, true)
  viewport.value?.focus({ preventScroll: true })
}
function togglePin(index: number) {
  pin.value = pin.value === index ? -1 : index
  jump(index)
  menu.value = undefined
}
function toggleColumns() {
  columnsOpen.value = !columnsOpen.value
  if (columnsOpen.value) {
    columnTop.value = 0
    columnQuery.value = ''
    void nextTick(() => columnBox.value?.focus())
  }
}
function toggleFind() {
  showSearch.value = !showSearch.value
  if (showSearch.value) void nextTick(() => searchBox.value?.focus())
  else { keyword.value = ''; viewport.value?.focus() }
}
function find(step: number) {
  const hits = hitList.value
  if (!hits.length) return
  match.value = (match.value + step + hits.length) % hits.length
  place(hits.at(match.value), false, true)
}
watch(keyword, text => {
  clearTimeout(searchTimer)
  searchTimer = setTimeout(() => { filter.value = text; match.value = 0; find(0) }, 140)
})
watch(columnQuery, () => { if (columnList.value) columnList.value.scrollTop = 0; columnTop.value = 0 })
watch(hitList, hits => { if (match.value >= hits.length) match.value = 0 })
watch([() => props.result, () => props.page], ([result, page], [previous, previousPage]) => {
  const sameColumns = previous && previous.columns.length === result.columns.length &&
    result.columns.every((c, i) => c.name === previous.columns[i].name)
  if (!sameColumns) {
    pageSort.value = []
    draftSort.value = []
    chooseFields.value = false
    const sample = result.rows.slice(0, 40)
    widths.value = result.columns.map((column, i) => measuredWidth(column, sample, i))
    hidden.value.clear()
    pin.value = -1
  }
  menu.value = undefined
  statsOpen.value = false
  inspecting.value = false
  if (sameColumns && page === previousPage) {
    // Periodic refresh replaces this page in place. Keep the viewport and
    // selection, clamping both ends when rows have disappeared.
    const end = focus.value
    // Never retarget a multi-row delete at the same positions in a new page.
    if (props.table && (wholeRows.value || range.value.top !== range.value.bottom)) {
      place(end)
      return
    }
    place(anchor.value)
    place(end, true)
    return
  }
  if (viewport.value) {
    if (transposed.value) viewport.value.scrollLeft = 0
    else viewport.value.scrollTop = 0
    measure()
  }
  place({ row: 0, col: focus.value.col })
  match.value = 0
  if (filter.value) void nextTick(() => find(0))
}, { immediate: true })
const savedView = gridViews.get(props.result)
if (savedView) {
  gridViews.delete(props.result)
  widths.value = savedView.widths
  hidden.value = savedView.hidden
  pin.value = savedView.pin
  pageSort.value = savedView.sort
  draftSort.value = savedView.draft
  place(savedView.anchor)
  place(savedView.focus, true)
  wholeRows.value = savedView.wholeRows
  wholeColumn.value = savedView.wholeColumn
}
async function copy(format: CopyFormat = 'value', data?: string) {
  menu.value = undefined
  try {
    if (!data && format !== 'header' && !selectedCount.value) return
    await copyText(data ?? copyRange(selectedRows.value, layout.value.fields,
      { ...range.value, top: 0, bottom: selectedCount.value - 1 }, format))
    store.tell('已复制到剪贴板')
  } catch (error) { store.tell(errorText(error)) }
}
async function copyIn() {
  menu.value = undefined
  try {
    const { rows } = selection.value
    const sql = copyInClause(engine.value, selectedFields.value.map(field => field.column), rows, props.result.truncated)
    await copyText(sql)
    store.tell(rows.some(row => row.includes(null)) ? '已复制 IN 子句，匹配空值请另加 IS NULL' : '已复制 IN 子句')
  } catch (error) { store.tell(errorText(error)) }
}
async function insert(path?: string[]) {
  menu.value = undefined
  const target = props.table ?? path ?? (props.references?.length === 1 ? props.references[0] : undefined)
  if (!target) { insertTarget.value = ''; return }
  try {
    const fields = selectedFields.value.map(({ column }) => {
      const field = (props.table && byName.value.get(column.name)) || column
      return { ...column, generated: field.generated, autoIncrement: field.autoIncrement }
    })
    const selected = selection.value.rows
    const { sql, omitted } = copyInserts(engine.value, target, fields, selected, props.result.truncated)
    await copyText(sql)
    insertTarget.value = undefined
    store.tell('已复制 ' + selected.length + ' 条 INSERT' + (omitted ? '，已跳过 ' + omitted + ' 个自动生成列' : ''))
  } catch (error) { store.tell(errorText(error)) }
}
function nextDirection(field: LayoutColumn): GridSort['direction'] | undefined {
  const direction = directionOf(field)
  return direction === 'ASC' ? 'DESC' : direction === 'DESC' ? undefined : 'ASC'
}
function sortLabel(field: LayoutColumn) {
  const next = nextDirection(field)
  return (props.table ? '全表' : '当前页') + (next === 'ASC' ? '升序' : next === 'DESC' ? '降序' : '取消排序') + ' · ' + field.column.name
}
function sortColumn(field: LayoutColumn, next = nextDirection(field)) {
  if (props.table) {
    if (props.busy) return
    if (!tableDraft.value || sortIndex(field) < 0) {
      store.tell('请先在 ORDER BY 框中修改或清空现有排序表达式')
      return
    }
    const terms = updateOrder(tableDraft.value, sortIndex(field), next)
    emit('sort', formatOrder(engine.value, terms, sortColumns.value))
    return
  }
  draftSort.value = updateOrder(draftSort.value, field.index, next)
}
function applyPageSort(only: boolean) {
  chooseFields.value = false
  pageSort.value = draftSort.value
  const show = new Set(pageSort.value.map(t => t.index))
  hidden.value = new Set(only ? props.result.columns.flatMap((_, i) => show.has(i) ? [] : [i]) : [])
  if (hidden.value.has(pin.value)) pin.value = -1
  place({ row: 0, col: 0 }, false, true)
  match.value = 0
  if (filter.value) find(0)
}
function openMenu(event: MouseEvent, row?: number, col?: number) {
  if (row !== undefined && col !== undefined && !cellMarked(row, col)) select(row, col)
  const rect = surface.value?.getBoundingClientRect()
  if (!rect) return
  menu.value = { x: event.clientX - rect.left, y: event.clientY - rect.top }
  // Table and query menus have different numbers of actions. Use the actual
  // size so scrolling is only needed when the whole grid is shorter.
  void nextTick(() => {
    const panel = menuPanel.value
    if (!panel?.offsetWidth || !menu.value) return
    menu.value.x = Math.max(0, Math.min(menu.value.x, rect.width - panel.offsetWidth))
    menu.value.y = Math.max(0, Math.min(menu.value.y, rect.height - panel.offsetHeight))
    panel.scrollTop = 0
  })
  viewport.value?.focus({ preventScroll: true })
}
// Stage edits against the exact original response. The per-session guard
// prevents a timer, filter or tab close from replacing that page mid-edit.
watch(draft, editing => {
  if (draftGuard) draftGuard.editing.value = !!editing
}, { flush: 'sync' })
// A dismissed dialog must not retain its entire TSV after undo or discard.
watch(draftDialog, () => { draftValue.value = { kind: 'value', text: '' } }, { flush: 'sync' })
function beginEditing() {
  menu.value = undefined
  if (draft.value) return draft.value
  if (draftBlock.value || !props.table || editing.value || props.busy || props.mainBusy || props.transferBusy || !databaseActive.value) return
  try {
    draft.value = shallowReactive(new GridDraft(captureSource(props.table)))
    viewport.value?.focus({ preventScroll: true })
    return draft.value
  } catch (error) { store.tell(errorText(error)) }
}
function endEditing() {
  draftDialog.value = undefined
  preview.value = undefined
  editCell.value = undefined
  draft.value = undefined
  draftFailure.value = draftProblem.value = ''
  place(focus.value)
  viewport.value?.focus({ preventScroll: true })
}
function askDiscard() {
  if (!databaseVisible.value || draftGuard?.running?.value) return
  if (draft.value?.current.changes.size || editCell.value) draftDialog.value = 'discard'
  else endEditing()
}
function change(action: (draft: GridDraft) => void) {
  if (!draft.value || draftDisabled.value || !databaseActive.value) return false
  draftProblem.value = ''
  try {
    action(draft.value)
    return true
  } catch (error) {
    draftProblem.value = errorText(error)
    return false
  }
}
function undo(redo = false) {
  if (change(d => redo ? d.redo() : d.undo())) place(focus.value)
}
function changedCell(row: number, index: number) {
  const item = pageDraft.value?.current.changes.get(row)
  return item?.mode === 'update' && !!item.fields[index] && fieldChanged(item.fields[index])
}
function beginCell(row: number, order: number) {
  const field = layout.value.fields[order]
  if (!field || !hasRows.value) return
  if (editCell.value && !acceptCell()) return
  place({ row, col: order }, false, true)
  const index = field.index
  if (!draft.value && (draftBlock.value || blocked.value ||
    locked(engine.value, 'update', metadata.value.find(c => c.name === field.column.name) ?? field.column))) {
    inspecting.value = true
    return
  }
  const d = beginEditing()
  if (!d || !d.editable(row, index) || draftDisabled.value) { inspecting.value = true; return }
  const staged = d.current.changes.get(row)?.fields[index]
  const original = d.current.rows[row][index]
  editCell.value = {
    row, index, value: staged ? { kind: staged.kind, text: staged.text } :
      { kind: original === null ? 'null' : 'value', text: original ?? '' },
  }
  draftProblem.value = ''
  void nextTick(() => {
    input.value?.focus({ preventScroll: true })
    input.value?.select?.()
  })
}
const editPosition = computed(() => {
  const target = editCell.value
  if (!target) return
  const f = layout.value.fields.find(f => f.index === target.index)
  if (!f) return
  if (transposed.value) return {
    ...recordStyle(target.row), top: (1 + f.order) * headerHeight + (f.index === pin.value ? pos.top : 0) + 'px',
    height: headerHeight + 'px',
  }
  return { ...fieldStyle(f), top: headerHeight + target.row * rowHeight + 'px', height: rowHeight + 'px' }
})
function acceptCell() {
  const target = editCell.value
  if (!target) return true
  if (!change(d => d.fill([target.row], target.index, target.value))) return false
  editCell.value = undefined
  return true
}
function cellKey(event: KeyboardEvent) {
  if (event.isComposing) return
  if (event.key === 'Escape') {
    editCell.value = undefined
    draftProblem.value = ''
  } else if ((event.key === 'Enter' && !event.shiftKey) || event.key === 'Tab') {
    event.preventDefault()
    if (!acceptCell()) return
    if (event.key === 'Tab') place({ ...focus.value, col: focus.value.col + (event.shiftKey ? -1 : 1) }, false, true)
  } else return
  event.preventDefault()
  viewport.value?.focus({ preventScroll: true })
}
function paste(event: ClipboardEvent) {
  if (editCell.value || !event.clipboardData || !props.table || !writable.value) return
  event.preventDefault()
  event.stopPropagation()
  if (!draft.value && draftBlock.value) { store.tell(draftBlock.value); return }
  if (!beginEditing()) return
  const text = event.clipboardData.getData('text/plain')
  if (!text) { draftProblem.value = '请复制要粘贴的表格文本'; return }
  if (wholeRows.value) { draftProblem.value = '请先选择粘贴起点单元格。按行填充请使用“批量填充”。'; return }
  const columns = layout.value.fields.slice(range.value.left).map(f => f.index)
  change(d => d.paste(range.value.top, columns, text))
}
function newDraftRow() {
  if (!acceptCell() || !change(d => d.add())) return
  const row = rows.value.length - 1
  const first = layout.value.fields.find(f => draft.value?.editable(row, f.index) && !draft.value.columns[f.index].autoIncrement)
  place({ row, col: first?.order ?? 0 }, false, true)
  if (first) beginCell(row, first.order)
}
function configureDraft(mode: 'append' | 'fill') {
  const d = acceptCell() && beginEditing()
  if (!d || draftDisabled.value) return
  const fields = layout.value.fields
  const col = fields.find(f => mode === 'append' ? !d.columns[f.index].autoIncrement &&
    !locked(engine.value, 'insert', d.columns[f.index]) : d.editable(focus.value.row, f.index))
  const target = mode === 'fill' && !wholeRows.value && focused.value && d.editable(focus.value.row, focused.value.index)
    ? focused.value : col
  if (!target) { draftProblem.value = '没有可编辑的可见字段'; return }
  draftColumn.value = target.order
  draftProblem.value = ''
  draftDialog.value = mode
}
function applyDraft() {
  const fields = layout.value.fields.slice(draftColumn.value).map(f => f.index)
  const first = rows.value.length
  const append = draftDialog.value === 'append'
  if (!change(d => append ? d.paste(0, fields, draftValue.value.text, true) :
    d.fill(selectedIndexes.value, fields[0], draftValue.value))) return
  draftDialog.value = undefined
  if (append) void nextTick(() => place({ row: first, col: draftColumn.value }, false, true))
}
function showDraft() {
  if (!acceptCell()) return
  change(d => { preview.value = d.plan() })
}

function key(e: KeyboardEvent) {
  if (e.isComposing || (e.altKey && e.key === 'ArrowLeft')) return
  const ctrl = e.ctrlKey || e.metaKey
  const key = e.key.toLowerCase()
  const target = { ...focus.value }
  const across = transposed.value ? 'row' : 'col'
  const down = transposed.value ? 'col' : 'row'
  const jumpRows = Math.max(1, Math.floor((pos.height - headerHeight) / (transposed.value ? headerHeight : rowHeight)))
  if (ctrl && key === 'c') void copy(e.shiftKey ? 'tsv' : 'value')
  else if (ctrl && draft.value && (key === 'z' || key === 'y')) undo(key === 'y' || e.shiftKey)
  else if (ctrl && draft.value && key === 's') showDraft()
  else if (ctrl && key === 'a') whole()
  else if (ctrl && key === 'f') toggleFind()
  else if (ctrl && key === 'g') toggleColumns()
  else if (key === 'delete' && !ctrl && !e.altKey && canDelete.value) confirmDelete()
  else if (key === 'escape') {
    if (!menu.value && !columnsOpen.value && !wholeRows.value && !wholeColumn.value &&
      anchor.value.row === target.row && anchor.value.col === target.col) return
    menu.value = undefined
    columnsOpen.value = false
    place(target)
  }
  else if (key === 'enter' && !ctrl && hasRows.value) inspecting.value = true
  else if (key === 'f2' && draft.value) beginCell(focus.value.row, focus.value.col)
  else if (key === 'f2' && ready.value && !blocked.value && !props.busy && !props.mainBusy) openEditor('update')
  else {
    if (key === 'arrowup') target[down]--
    else if (key === 'arrowdown') target[down]++
    else if (key === 'arrowleft') target[across]--
    else if (key === 'arrowright') target[across]++
    else if (key === 'pageup') target[down] -= jumpRows
    else if (key === 'pagedown') target[down] += jumpRows
    else if (key === 'home') { target[across] = 0; if (ctrl) target[down] = 0 }
    else if (key === 'end') {
      if (!transposed.value || ctrl) target.col = layout.value.fields.length - 1
      if (transposed.value || ctrl) target.row = rows.value.length - 1
    }
    else return
    if (wholeRows.value && e.shiftKey && target.row !== focus.value.row) selectRow(target.row, e, true)
    else place(target, e.shiftKey, true)
  }
  e.preventDefault()
  e.stopPropagation()
}
function confirmDelete() {
  if (!canDelete.value) return
  menu.value = undefined
  if (draft.value) {
    if (acceptCell() && change(d => d.remove(selectedIndexes.value))) place(focus.value)
    return
  }
  openEditor('delete')
}
function saved() {
  if (draft.value) endEditing()
  if (editing.value?.mode === 'delete') place(focus.value)
  editing.value = undefined
  transfer.value = undefined
  emit('refresh')
}
function sqlForColumns() {
  if (props.table) emit('sql', tableSQL(engine.value, props.table, layout.value.fields.slice(range.value.left, range.value.right + 1).map(f => f.column.name)))
  menu.value = undefined
}
function draftClause(direction?: 'ASC' | 'DESC') {
  menu.value = undefined
  if (!props.table || !focused.value) return
  const column = focused.value.column
  const name = quote(engine.value, column.name)
  if (direction) { sortColumn(focused.value, direction); return }
  const cells = selectedRows.value.map(row => row[focused.value!.index])
  try { emit('filter', filterDraft(engine.value, name, column, cells)) }
  catch (error) { store.tell(errorText(error)) }
}
</script>
<template>
  <section ref="surface" class="db-grid">
    <div class="tools">
      <el-button v-if="table && !draft" text title="刷新表数据" aria-label="刷新表数据" :disabled="busy"
        @click="emit('refresh', 'toolbar')"><RefreshCw :size="14" /></el-button>
      <el-button v-if="projected" text :disabled="busy" title="保留已应用的筛选和排序，重新查询全部字段" @click="emit('allFields')">恢复全部字段</el-button>
      <el-button v-if="!table && hidden.size && pageSort.length" text @click="hidden.clear()">显示全部字段</el-button>
      <template v-if="!table && pending">
        <el-button text class="active" @click="draftSort.length ? chooseFields = true : applyPageSort(false)"><Check :size="14" />应用排序</el-button>
        <el-button text @click="draftSort = pageSort">撤销排序更改</el-button>
      </template>
      <template v-if="draft">
        <el-button text title="在末尾插入记录" aria-label="暂存新行" :disabled="draftDisabled" @click="newDraftRow"><Plus :size="15" />新增行</el-button>
        <el-button text title="粘贴多条新记录" aria-label="粘贴新行" :disabled="draftDisabled"
          @click="configureDraft('append')"><ClipboardPlus :size="14" />粘贴新行</el-button>
        <el-button text title="为选中行的指定列设置同一个值" aria-label="批量填充" :disabled="draftDisabled || !selectedCount"
          @click="configureDraft('fill')"><SquarePen :size="14" />批量填充</el-button>
        <el-button text title="将选中的记录标记为待删除 · Delete" class="danger" aria-label="暂存删除" :disabled="!canDelete" @click="confirmDelete">
          <Trash2 :size="14" />删除</el-button>
        <i />
        <el-button text title="撤销变更 · Ctrl+Z" aria-label="撤销网格变更" :disabled="draftDisabled || !draft.canUndo"
          @click="undo()"><Undo2 :size="15" /></el-button>
        <el-button text title="重做变更 · Ctrl+Y" aria-label="重做网格变更" :disabled="draftDisabled || !draft.canRedo"
          @click="undo(true)"><Redo2 :size="15" /></el-button>
        <i />
      </template>
      <template v-else-if="writable">
        <el-button text title="新增行" aria-label="新增行" :disabled="!ready || busy || mainBusy" @click="openEditor('insert')"><Plus :size="15" /></el-button>
        <el-button text :title="blocked || '编辑行 · F2'" aria-label="编辑行"
          :disabled="!ready || busy || mainBusy || !!blocked" @click="openEditor('update')"><Pencil :size="14" /></el-button>
        <el-button text title="复制为新行" aria-label="复制为新行"
          :disabled="!ready || busy || mainBusy || !selectedCount || result.truncated" @click="openEditor('duplicate')"><CopyPlus :size="15" /></el-button>
        <el-button text :title="deleteReason || deleteLabel + ' · Delete'"
          :aria-label="deleteLabel" class="danger" :disabled="!canDelete" @click="confirmDelete">
          <Trash2 :size="14" /><span v-if="selectedCount > 1 && !wholeColumn">{{ selectedCount }} 行</span>
        </el-button>
        <el-button text :title="draftBlock || '双击修改单元格，或 Ctrl+V 粘贴 Excel 数据。确认前仅在本地暂存。'"
          aria-label="批量编辑" :disabled="!!draftBlock || busy || mainBusy || transferBusy" @click="beginEditing">
          <SquarePen :size="14" />批量编辑
        </el-button>
        <i />
      </template>
      <el-button text aria-label="转置结果" :aria-pressed="transposed" :class="{ active: transposed }"
        :title="transposed ? '恢复表格，每行显示一条记录' : '转置结果，左侧固定字段，每列显示一条记录'" @click="toggleTranspose">
        <ArrowLeftRight :size="14" />转置
      </el-button>
      <el-button text title="搜索列并定位 · Ctrl+G" :class="{ active: columnsOpen }" :aria-expanded="columnsOpen" @click="toggleColumns">
        <Columns3 :size="14" />列<span v-if="hidden.size"> {{ layout.fields.length }}/{{ result.columns.length }}</span>
      </el-button>
      <el-button text title="查找当前页 · Ctrl+F" aria-label="查找当前页" :class="{ active: showSearch }" @click="toggleFind"><Search :size="15" /></el-button>
      <el-button text class="copy-trigger" :title="transposed ? '复制与更多操作，复制时按原始行列排列' : '复制与更多操作'"
        @click="menu ? menu = undefined : openMenu($event)"><Copy :size="14" />复制<ChevronDown :size="11" /></el-button>
      <el-button text title="查看单元格 · Enter" aria-label="查看单元格" :disabled="!hasRows" @click="inspecting = true"><Maximize2 :size="14" /></el-button>
      <span class="spacer" />
      <el-button v-if="writable && !draft" text :disabled="!ready || busy || mainBusy || transferBusy" title="从 CSV、JSON 或 XLSX 导入"
        @click="transfer = 'import'"><Upload :size="14" />导入</el-button>
      <el-button v-if="!draft" text :disabled="busy || transferBusy" title="导出 CSV、JSON 或 XLSX"
        @click="transfer = 'export'"><Download :size="14" />导出</el-button>
    </div>
    <div v-if="showSearch" class="find">
      <Search :size="14" />
      <el-input ref="searchBox" v-model="keyword" aria-label="查找当前页" placeholder="查找当前页中的值，回车定位"
        @keydown.enter.prevent="find('shiftKey' in $event && $event.shiftKey ? -1 : 1)" @keydown.esc.stop="toggleFind" />
      <span v-if="filter">{{ hitList.length ? match + 1 : 0 }} / {{ hitList.length }}</span>
      <el-button text :disabled="!hitList.length" aria-label="上一处" @click="find(-1)"><ChevronUp :size="14" /></el-button>
      <el-button text :disabled="!hitList.length" aria-label="下一处" @click="find(1)"><ChevronDown :size="14" /></el-button>
      <el-button text aria-label="关闭查找" @click="toggleFind"><X :size="14" /></el-button>
    </div>
    <div class="grid-body">
      <div ref="viewport" tabindex="0" role="grid" :aria-rowcount="transposed ? layout.fields.length : rows.length"
        :aria-colcount="transposed ? rows.length : layout.fields.length" :aria-label="transposed ? '转置查询数据' : '查询数据'"
        aria-multiselectable="true" class="viewport" @scroll="measure(); menu = undefined" @keydown="key" @paste="paste">
        <div class="sheet" :class="{ transposed }" :style="sheet">
          <div v-for="line in lines" :key="line.index" v-memo="rowMemo(line.index, line.cells)"
            role="row" :aria-rowindex="line.index >= 0 ? line.index + 1 : undefined"
            :class="line.index < 0 ? 'heads' : ['data-row', { even: line.index % 2 === 1, frozen: transposed && !line.index && pinWidth }]"
            :style="lineStyle(line.index)">
            <button v-if="line.index < 0" class="gutter corner" title="选择全部 · Ctrl+A" :style="transposed ? { width: vertical.label + 'px' } : undefined"
              @click="whole()"><Table2 :size="14" /><span v-if="transposed">字段</span></button>
            <span v-if="line.index < 0 && transposed && !hasRows" class="empty">没有匹配的行</span>
            <div v-for="f in line.fields" :key="f.index" class="field head" :role="transposed ? 'rowheader' : 'columnheader'"
              :aria-colindex="transposed ? undefined : f.order+1"
              :aria-sort="!directionOf(f, true) ? 'none' : directionOf(f, true) === 'ASC' ? 'ascending' : 'descending'"
              :class="{ pinned: f.index === pin, marked: selectedCount && f.order >= range.left && f.order <= range.right }"
              :style="fieldStyle(f)" :title="[f.column.name, f.column.type, byName.get(f.column.name)?.comment].filter(Boolean).join(' · ')"
              @click="whole(f.order)" @contextmenu.prevent="whole(f.order); openMenu($event)">
              <b><Pin v-if="pin === f.index" :size="11" /><KeyRound v-if="byName.get(f.column.name)?.primaryKey" class="key" :size="12" />
                <span>{{ f.column.name }}</span>
              </b>
              <small>{{ f.column.type }}</small>
              <button :aria-label="'复制列名 ' + f.column.name" title="复制列名" class="copy-name" @click.stop="copy('header', f.column.name)"><Copy :size="12" /></button>
              <button :aria-label="sortLabel(f)" :title="sortLabel(f)" class="sort-column" :class="{ active: directionOf(f), pending: directionOf(f) !== directionOf(f, true) }"
                :disabled="!!table && busy" @click.stop="sortColumn(f)" @keydown.enter.stop>
                <ArrowUpDown v-if="!directionOf(f)" :size="13" />
                <ArrowUp v-else-if="directionOf(f) === 'ASC'" :size="14" />
                <ArrowDown v-else :size="14" />
              </button>
              <div v-if="!transposed" class="resize" title="拖动调整列宽，双击自适应" @click.stop
                @pointerdown.stop.prevent="resizing = { index: f.index, width: f.width, origin: $event.clientX }"
                @dblclick.stop="widths[f.index] = measuredWidth(f.column, result.rows, f.index, 780)" />
            </div>
            <button v-for="row in line.records" :key="row" class="gutter" :class="{ marked: rowMarked(row) }"
              :role="transposed ? 'columnheader' : undefined" :aria-colindex="transposed ? row+1 : undefined"
              :style="transposed ? recordStyle(row) : undefined" :aria-label="'选择第 ' + (row + 1) + ' 行'"
              :aria-pressed="rowMarked(row) && range.left === 0 && range.right === layout.fields.length - 1"
              title="选择整行 · Shift 连选 · Ctrl / ⌘ 加选或取消"
              @click="selectRow(row, $event)" @contextmenu.prevent="(wholeColumn || !rowMarked(row)) && selectRow(row, $event); openMenu($event)">{{ transposed ? '第 ' + (row + 1) + ' 行' : row + 1 }}</button>
            <div v-for="{ row, f } in line.cells" :key="transposed ? row : f.index" role="gridcell" :aria-colindex="transposed ? row+1 : f.order+1" class="field value"
              :aria-selected="cellMarked(row, f.order)" :style="transposed ? recordStyle(row) : fieldStyle(f)"
              :class="{ pinned: !transposed && f.index === pin, current: focus.row === row && focus.col === f.order, nil: rows[row][f.index] === null,
                inserted: pageDraft?.current.changes.get(row)?.mode === 'insert', removed: pageDraft?.current.changes.get(row)?.mode === 'delete',
                edited: draft && changedCell(row, f.index),
                found: filter && (rows[row][f.index] ?? 'NULL').toLowerCase().includes(filter.toLowerCase()) }"
              @pointerdown.prevent="select(row, f.order, $event)" @pointerenter="dragging && place({ row, col: f.order }, true)"
              @contextmenu.prevent="openMenu($event, row, f.order)" @dblclick="beginCell(row, f.order)">
              {{ pageDraft?.current.changes.get(row)?.fields[f.index]?.kind === 'default' ? 'DEFAULT' : rows[row][f.index] === null ? 'NULL' : rows[row][f.index]?.slice(0, 500) }}
            </div>
          </div>
          <textarea v-if="editCell && editPosition && pageDraft" ref="input" class="inline-cell" :style="editPosition" :value="editCell.value.text"
            :placeholder="editCell.value.kind === 'value' ? '' : editCell.value.kind.toUpperCase()" spellcheck="false" rows="1"
            aria-label="编辑单元格" :disabled="draftDisabled"
            @input="editCell.value = { kind: 'value', text: ($event.target as HTMLTextAreaElement).value }"
            @blur="acceptCell" @keydown.stop="cellKey" @paste.stop />
        </div>
        <div v-if="!hasRows && !transposed" class="empty">查询完成，没有匹配的行</div>
      </div>
      <aside v-if="columnsOpen" class="navigator">
        <div class="find">
          <Search :size="13" />
          <el-input ref="columnBox" v-model="columnQuery" placeholder="列名、类型或备注" aria-label="搜索列" @keydown.esc.stop="toggleColumns"
            @keydown.enter="namedColumns.length && jump(namedColumns[0].index)" />
          <el-button text title="关闭" aria-label="关闭列面板" @click="toggleColumns"><X :size="14" /></el-button>
        </div>
        <div class="nav-row"><span>{{ namedColumns.length }} 列</span><span class="spacer" />
          <el-button text :disabled="!hidden.size" @click="hidden.clear(); place(focus)">全部显示</el-button>
          <el-button text @click="copy('header', namedColumns.map(item => item.column.name).join(', '))">复制列名</el-button>
        </div>
        <div ref="columnList" class="column-list" @scroll="columnTop = columnList?.scrollTop || 0">
          <div :style="{ height: namedColumns.length * 40 + 'px', position: 'relative' }">
            <div v-for="item in listed" :key="item.index" :style="{ top: item.top + 'px' }" class="nav-entry" :class="{ active: focused?.index === item.index }">
              <button :title="hidden.has(item.index) ? '显示列' : '隐藏列'" :aria-label="'切换列 ' + item.column.name"
                :disabled="!hidden.has(item.index) && layout.fields.length === 1" @click="toggleColumn(item.index)">
                <EyeOff v-if="hidden.has(item.index)" :size="13" /><Eye v-else :size="13" />
              </button>
              <button class="jump" :title="'定位 ' + item.column.name" @click="jump(item.index)">
                <span>{{ item.index + 1 }} · {{ item.column.name }}</span>
                <small>{{ item.column.type }} {{ byName.get(item.column.name)?.comment }}</small>
              </button>
              <button title="复制列名" aria-label="复制列名" @click="copy('header', item.column.name)"><Copy :size="12" /></button>
              <button :title="pin === item.index ? '取消固定' : transposed ? '固定到顶部' : '固定到最左侧'"
                :aria-label="transposed ? '固定到顶部' : '固定到最左侧'" @click="togglePin(item.index)">
                <PinOff v-if="pin === item.index" :size="13" /><Pin v-else :size="13" />
              </button>
            </div>
          </div>
        </div>
      </aside>
    </div>
    <footer v-if="draft" class="grid-footer changes">
      <div class="grid-status">
        <b class="added">新增 {{ amounts.insert }}</b>
        <b class="modified">修改 {{ amounts.update }}</b>
        <b class="removed">删除 {{ amounts.delete }}</b>
        <span v-if="draftFailure || draftStale || draftProblem" role="alert" class="warn" :title="draftFailure || draftStale || draftProblem">{{ draftFailure || draftStale || draftProblem }}</span>
        <span v-else>本页暂存 · 双击编辑 · Ctrl+V 粘贴 · Enter 确认输入 · Esc 取消输入</span>
      </div>
      <el-button v-if="editCell && draftProblem" text @click="editCell = undefined; draftProblem = ''">取消输入</el-button>
      <el-button text aria-label="退出批量编辑" :disabled="draftGuard?.running?.value"
        @click="askDiscard"><X :size="14" />{{ draft.current.changes.size ? '放弃' : '退出' }}</el-button>
      <el-button type="primary" aria-label="核对网格变更" class="review" title="核对所有待提交变更与 SQL · Ctrl+S"
        :disabled="draftDisabled || (!draft.current.changes.size && !editCell)" @click="showDraft">
        <Check :size="14" />核对变更 {{ draft.current.changes.size || '' }}
      </el-button>
    </footer>
    <footer v-else class="grid-footer">
      <div class="grid-status">
        <span>本页 {{ result.rows.length.toLocaleString() }} 行 · {{ layout.fields.length }} 列</span>
        <span v-if="pending" class="light">排序待应用</span>
        <span v-else-if="activeSort.length" class="light" :title="table ? '按当前筛选范围在数据库中排序' : '每页单独排序，不改变查询和翻页顺序'">
          {{ table ? '全表' : '当前页' }}{{ activeSort.length > 1 ? activeSort.length + ' 列排序' : activeSort[0].direction === 'ASC' ? '升序' : '降序' }}
        </span>
        <el-button v-if="hasRows" text :disabled="!selectedCount" title="查看选区统计" aria-label="查看选区统计" @click="statsOpen = true">
          <Sigma :size="13" /><span class="selection-count">{{ selectedCount }} × {{ range.right - range.left + 1 }} 已选</span>
        </el-button>
        <span v-if="result.truncated" class="warn" title="部分长字段被截断，无法完整导出或编辑">数据已截断</span>
        <template v-if="writable && !ready">
          <span class="warn" role="status" :title="columnsNotice">{{ columnsNotice }}</span>
          <el-button v-if="!loadingColumns" text :disabled="busy" @click="stalePage ? emit('refresh') : emit('reloadColumns')">
            <RefreshCw :size="12" />{{ stalePage ? '刷新表数据' : '重读列定义' }}
          </el-button>
        </template>
        <span v-else-if="projected" class="light">部分字段 · 只读</span>
        <span v-else-if="table && viewKind(table)" class="light">{{ viewKind(table) }} · 只读</span>
        <span v-else-if="result.readOnly || profile.readOnly" class="light">只读</span>
      </div>
      <PageSizeSelect v-if="pageSize" :size="pageSize" :cached-only="cachedOnly" :disabled="busy || !!editing || !!transfer" @change="emit('pageSize', $event)" />
      <el-button text title="上一页" aria-label="上一页" :disabled="busy || !canPrevious || page <= 1"
        @click="emit('previous')"><ChevronLeft :size="15" /></el-button>
      <span>第 {{ page }} 页</span>
      <el-button text title="下一页" aria-label="下一页" :disabled="busy || !result.more" @click="emit('next')"><ChevronRight :size="15" /></el-button>
    </footer>
    <SortChoice v-if="chooseFields && databaseActive" local :names="draftSort.map(t => result.columns[t.index].name)"
      @cancel="chooseFields = false" @apply="applyPageSort" />
    <div v-if="menu" ref="menuPanel" class="grid-menu" :style="{ left: menu.x + 'px', top: menu.y + 'px' }">
      <button v-if="writable && !draftBlock" :disabled="draftDisabled || !selectedCount" @click="configureDraft('fill')">
        <SquarePen :size="13" />批量填充选中行
      </button>
      <template v-if="table && focused">
        <button :disabled="busy || !hasRows || result.truncated || range.left !== range.right" @click="draftClause()">用选中值填入筛选条件</button>
        <div class="sort-actions">
          <button :disabled="busy" @click="draftClause('ASC')"><ChevronUp :size="13" />填入升序</button>
          <button :disabled="busy" @click="draftClause('DESC')"><ChevronDown :size="13" />填入降序</button>
        </div>
      </template>
      <button :disabled="!selectedCount" @click="copy()"><Copy :size="13" />复制选区 <kbd>Ctrl+C</kbd></button>
      <button :disabled="!selectedCount" title="按当前页选区生成 IN (…) 并去重，多列按行组合" @click="copyIn">复制为 IN 子句</button>
      <button :disabled="!selectedCount" title="仅复制当前页选区，每行一条语句" @click="insert()">复制为 INSERT 语句</button>
      <button @click="copy('header')">复制所选列名</button>
      <button @click="copy('header', result.columns.map(c => c.name).join(', '))">复制所有列名</button>
      <button @click="copy('tsv')">含表头复制 <kbd>Ctrl+Shift+C</kbd></button>
      <button @click="copy('csv')">复制为 CSV</button>
      <button @click="copy('json')">复制为 JSON</button>
      <button :disabled="!selectedCount" @click="statsOpen = true; menu = undefined">查看选区统计</button>
      <button v-if="table" @click="sqlForColumns">生成所选列的 SELECT</button>
      <button v-if="focused" @click="togglePin(focused.index)">{{ pin === focused.index ? '取消固定' : '固定当前列' }}</button>
      <button v-if="focused && layout.fields.length > 1" @click="toggleColumn(focused.index); menu = undefined">隐藏当前列</button>
      <button v-if="writable" class="danger" :disabled="!canDelete" :title="deleteReason || deleteLabel" @click="confirmDelete">
        <Trash2 :size="13" />{{ deleteLabel }}<kbd>Delete</kbd>
      </button>
      <button v-if="table && isView(table)" class="danger" :disabled="busy || previousSession || result.readOnly || profile.readOnly"
        @click="menu = undefined; emit('dropView')"><Trash2 :size="13" />删除{{ viewKind(table) }}</button>
    </div>
    <Modal v-if="insertTarget !== undefined && databaseActive" title="复制为 INSERT 语句" @close="insertTarget = undefined">
      <p>选区共 {{ selection.rows.length }} 行、{{ selection.columns.length }} 列。请确认目标表，列名将使用结果集的列名。</p>
      <div v-if="references?.length" class="insert-choices">
        <el-button v-for="path in references" :key="JSON.stringify(path)" @click="insert(path)">{{ path.join('.') }}</el-button>
      </div>
      <el-input v-model="insertTarget" placeholder="输入目标表名，可用点分隔路径，无需引号" aria-label="目标表名"
        @keydown.enter.prevent="insertTarget?.trim() && insert(targetPath)" />
      <template #footer>
        <el-button @click="insertTarget = undefined">取消</el-button>
        <el-button type="primary" :disabled="!insertTarget.trim()" @click="insert(targetPath)">复制 INSERT</el-button>
      </template>
    </Modal>
    <Modal v-if="statsOpen && databaseActive" title="选区统计" @close="statsOpen = false">
      <dl class="grid-stats">
        <dt>单元格</dt><dd>{{ stats.total.toLocaleString() }}</dd>
        <dt>NULL</dt><dd>{{ stats.nulls.toLocaleString() }}</dd>
        <dt>空白</dt><dd>{{ stats.blanks.toLocaleString() }}</dd>
        <dt>数值</dt><dd>{{ stats.numeric.toLocaleString() }}</dd>
        <template v-if="stats.numeric">
          <dt>合计</dt><dd>{{ stats.sum }}</dd>
          <dt>最小值</dt><dd>{{ stats.min }}</dd>
          <dt>最大值</dt><dd>{{ stats.max }}</dd>
        </template>
      </dl>
      <small>仅统计本页选区。数值包含数字文本，最多 256 个字符，指数绝对值不超过 256。</small>
      <p v-if="result.truncated" class="stats-warning">本页含截断字段，统计仅使用已显示的内容。</p>
      <template #footer>
        <el-button @click="statsOpen = false">关闭</el-button>
        <el-button v-if="stats.numeric" type="primary" @click="copy('value', stats.sum)">复制合计</el-button>
      </template>
    </Modal>
    <Modal v-if="inspecting && focused && databaseActive" :title="focused.column.name + ' · 第 ' + (focus.row + 1) + ' 行'" wide @close="inspecting = false">
      <div class="viewer-meta">
        <span>{{ focused.column.type }}</span>
        <span>{{ cell === null ? 'NULL' : (cell?.length ?? 0).toLocaleString() + ' 字符' }}</span>
        <span class="spacer" />
        <el-button v-if="jsonText" text @click="pretty = !pretty">
          <FileText v-if="pretty" :size="14" /><Braces v-else :size="14" />{{ pretty ? '原始内容' : '格式化 JSON' }}
        </el-button>
      </div>
      <pre class="viewer">{{ pretty && jsonText ? jsonText : (cell ?? 'NULL') }}</pre>
      <template #footer>
        <el-button @click="inspecting = false">关闭</el-button>
        <el-button type="primary" @click="copy('value', cell ?? 'NULL')"><Copy :size="14" />复制原始值</el-button>
      </template>
    </Modal>
    <GridChangePreview v-if="draft && preview" :plan="preview" :source="draft.source" :profile="profile"
      :disabled="draftDisabled || preview.snapshot !== draft.current"
      @running="emit('running', $event)" @transaction="emit('transaction', $event)" @saved="saved" @close="preview = undefined"
      @blocked="draftFailure = $event" />
    <Modal v-if="draftDialog === 'discard' && databaseVisible" title="放弃本页网格变更" @close="draftDialog = undefined">
      <p>退出后将清除所有未提交的网格变更以及撤销记录。已写入的数据库事务不受影响。</p>
      <template #footer>
        <el-button @click="draftDialog = undefined">继续编辑</el-button>
        <el-button type="danger" aria-label="确认放弃网格变更" @click="endEditing">放弃变更</el-button>
      </template>
    </Modal>
    <Modal v-else-if="draft && pageDraft && draftDialog && databaseActive"
      :title="draftDialog === 'append' ? '粘贴新行' : '批量填充 · ' + selectedCount + ' 行'" @close="draftDialog = undefined">
      <div class="patch-fields">
        <label>{{ draftDialog === 'append' ? '起始列' : '要填充的列' }}
          <el-select-v2 filterable :options="draftColumns" v-model="draftColumn" aria-label="选择写入列" />
        </label>
        <label v-if="draftDialog === 'fill'">值类型
          <el-select v-model="draftValue.kind" aria-label="批量填充值类型">
            <el-option value="value" label="输入值" />
            <el-option v-if="draft.columns[layout.fields[draftColumn]?.index]?.nullable" value="null" label="NULL" />
            <el-option v-if="engine !== 'sqlite' || focus.row >= result.rows.length" value="default" label="默认值" />
          </el-select>
        </label>
        <el-input v-if="draftValue.kind === 'value'" type="textarea" v-model="draftValue.text" :rows="draftDialog === 'append' ? 8 : 3"
          aria-label="填写网格数据" :placeholder="draftDialog === 'append' ? '粘贴 Excel 数据，不含标题行'
            : engine === 'yashandb' ? '请输入值，空值请选择 NULL' : '留空按空字符串填充'" />
        <p v-if="draftDialog === 'append'">从起始列按当前可见字段顺序填写，制表符分列，换行分行。用 \N 表示 NULL，\\N 表示原文 \N。未填写的字段沿用新增行默认值。</p>
        <p v-else>选中记录会使用相同的值。暂存后可撤销，核对并确认提交后才会写入数据库。</p>
        <p v-if="draftProblem || draftStale" role="alert">{{ draftProblem || draftStale }}</p>
      </div>
      <template #footer>
        <el-button @click="draftDialog = undefined; draftProblem = ''">取消</el-button>
        <el-button type="primary" aria-label="暂存网格数据" :disabled="draftDisabled || (draftDialog === 'append' && !draftValue.text)" @click="applyDraft">暂存</el-button>
      </template>
    </Modal>
    <GridRowEditor v-if="editing" :mode="editing.mode" :result="editing.source.result" :row="editing.row" :table="editing.source.table"
      :delete-rows="editing.selected" :disabled="busy || mainBusy" :stale="editorStale"
      :columns="editing.source.columns" :session-id="sessionId" :profile="profile" :in-transaction="inTransaction"
      @running="emit('running', $event)" @transaction="emit('transaction', $event)" @saved="saved" @close="editing = undefined" />
    <TransferDialog v-if="transfer && (transfer === 'export' || ready)" :mode="transfer" :profile="profile" :session-id="sessionId" :result="displayed"
      :replay-blocked="previousSession || replayBlocked"
      :source-sql="sourceSql || ''" :selection="selection" :columns="metadata" :table="table" :in-transaction="inTransaction"
      @running="emit('running', $event)" @transaction="emit('transaction', $event)" @saved="saved" @close="transfer = undefined" />
  </section>
</template>
<style scoped>
.db-grid {
  min-width: 0; min-height: 0; position: relative; display: flex; flex-direction: column;
  color: var(--text); background: white; font-size: 12px; line-height: 1.35; container-type: inline-size;
}
.tools, .find, .grid-footer, .viewer-meta, .nav-row, .nav-entry {
  display: flex; align-items: center; gap: 3px; padding: 3px 7px;
}
.tools, .grid-footer, .find { flex-shrink: 0; border-bottom: 1px solid var(--line); }
.tools { min-height: 34px; overflow-x: auto; scrollbar-width: thin; }
.tools i { flex: none; width: 1px; height: 16px; background: var(--line); margin: 0 2px; }
.spacer { flex: 1; }
.db-grid :is(.tools, .find, .grid-footer, .nav-row) .ep-button.is-text { flex: none; padding: 0 6px; font-weight: 500; }
.db-grid button:not(.ep-button) {
  display: inline-flex; flex: none; justify-content: center; align-items: center; gap: 4px;
  min-width: 24px; height: 26px; padding: 0 6px; color: #505b74; background: transparent;
  border: 0; border-radius: 5px; white-space: nowrap; font-size: 12px;
}
.db-grid button:not(.ep-button):hover:enabled, .db-grid .tools button.active {
  color: var(--accent-dark); background: #eeebff;
}
.db-grid button.danger:hover:enabled { background: #fff0f2; color: #b02c46; }
.db-grid button:disabled { cursor: default; opacity: .42; }
.grid-body { flex: 1; min-height: 0; min-width: 0; display: flex; overflow: hidden; }
.viewport { position: relative; flex: 1; min-width: 0; overflow: auto; outline: 0; user-select: none; scrollbar-width: thin; }
.sheet { position: relative; min-width: 100%; }
.heads, .data-row { left: 0; width: 100%; }
.heads { position: sticky; top: 0; z-index: 4; height: 40px; background: #f4f6fa; box-shadow: 0 1px #dfe3ee; }
.data-row { position: absolute; height: 28px; background: white; }
.even { background: #fbfcff; }
.data-row:hover { background: #f4f7ff; }
.field { position: absolute; top: 0; height: 100%; padding: 0 9px; border-right: 1px solid #e5e8f2; overflow: hidden; }
.pinned { z-index: 2; border-right: 1px solid #c6ccdc; background: inherit; box-shadow: 3px 0 5px #20254809; }
.head { padding-top: 3px; padding-right: 28px; text-align: left; cursor: pointer; }
.head b { display: flex; align-items: center; gap: 5px; font-size: 12px; font-weight: 600; }
.head .key { color: #b87913; flex-shrink: 0; }
.head b span, .head small, .jump span, .jump small { display: block; white-space: nowrap; text-overflow: ellipsis; overflow: hidden; }
.head small, .jump small { color: var(--muted); font-size: 10px; margin-top: 1px; }
.db-grid .head button.copy-name, .db-grid .head button.sort-column {
  position: absolute; top: 8px; min-width: 21px; height: 24px; padding: 0 3px;
}
.db-grid .head button.sort-column { right: 5px; color: #828da4; }
.db-grid .head button.sort-column.active { color: var(--accent-dark); background: #e2dcff; }
.db-grid .head button.sort-column.pending { color: #935900; background: #ffedbd; }
.db-grid .head button.copy-name { display: none; right: 26px; background: inherit; }
.head:hover b, .head:hover small { padding-right: 20px; }
.db-grid .head:hover button.copy-name { display: flex; }
.resize { position: absolute; top: 0; right: 0; bottom: 0; width: 5px; cursor: col-resize; touch-action: none; }
.resize:hover { background: #b9b4f5; }
.db-grid button.gutter {
  position: sticky; z-index: 3; left: 0; width: 50px; height: 100%; padding: 0 9px; font: 11px Inter, sans-serif;
  justify-content: flex-end; border-right: 1px solid #dfe3ee; border-bottom: 1px solid #ebedf4;
  background: #f7f8fb; border-radius: 0; color: #768199;
}
.db-grid button.corner { justify-content: center; background: #f0f2f8; }
.transposed .data-row { height: 40px; }
.transposed .data-row.frozen { z-index: 3; box-shadow: 0 2px 4px #20254815; }
.transposed .field.head {
  position: sticky; left: 0; top: auto; z-index: 2; background: #f7f8fb;
  border-bottom: 1px solid #e3e7f0; border-right-color: #d4d9e8; box-shadow: 2px 0 4px #20254809;
}
.transposed .value { line-height: 39px; }
.db-grid .transposed button.gutter { font-size: 12px; font-weight: 600; justify-content: flex-start; color: #505b74; }
.db-grid .transposed button.gutter:not(.corner) { position: absolute; top: 0; z-index: 1; background: #f4f6fa; }
.db-grid .transposed button.gutter:not(.corner):hover { background: #eeebff; }
.db-grid .transposed button.gutter:not(.corner).marked, .transposed .head.marked { background: #ebe9ff; color: #5343be; }
.transposed .empty { padding: 0 9px; }
.db-grid button.gutter.marked, .head.marked { background: #ebe9ff; color: #5343be; }
.value {
  line-height: 27px; font-family: "Cascadia Mono", Consolas, "Microsoft YaHei", monospace;
  white-space: pre; text-overflow: ellipsis; border-bottom: 1px solid #ebedf4; cursor: cell;
}
.value.nil { color: #8a93a8; font-style: italic; font-size: 11px; }
.value[aria-selected=true] { background: #edeaff; }
.value.found { background: #fff0c2; }
.value.current { box-shadow: inset 0 0 0 1.5px #7162db; }
.value.inserted { background: #e7f9ef; border-bottom-color: #c0e4d3; }
.value.edited { background: #fff3cf; border-bottom-color: #edd79e; }
.value.removed { background: #ffebee; color: #a62842; text-decoration: line-through; }
.value:is(.inserted,.edited,.removed)[aria-selected=true] { outline: 1px solid #9286e7; outline-offset: -1px; }
.inline-cell { position: absolute; z-index: 3; box-sizing: border-box; padding: 4px 7px; font: 12px/16px Consolas, monospace;
  border: 2px solid var(--accent); resize: none; outline: 0; border-radius: 3px; color: var(--text); background: white; }
.grid-footer.changes { background: #f6f5ff; min-height: 36px; }
.changes .added { color: #1b7557; }
.changes .modified { color: #92510c; }
.changes .removed { color: #a62842; }
.changes [role=alert] { min-width: 85px; color: #a62842; }
.patch-fields { display: grid; gap: 12px; font-size: 12px; }
.patch-fields label { display: flex; align-items: center; gap: 10px; }
.patch-fields .ep-select { flex: 1; min-width: 0; }
.patch-fields :deep(.ep-textarea__inner) { font-family: Consolas, monospace; resize: vertical; max-height: 34vh; }
.patch-fields p { color: var(--muted); line-height: 1.6; }
.patch-fields [role=alert] { color: #a62842; }
.empty { position: sticky; left: 0; color: var(--muted); padding: 20px; text-align: center; }
.grid-footer { border-bottom: 0; border-top: 1px solid var(--line); min-width: 0; min-height: 30px; padding-block: 1px; font-size: 11px; color: #69738a; gap: 7px; white-space: nowrap; }
.grid-footer > :deep(.ep-dropdown), .grid-footer > span { flex: none; }
/* Only the status text scrolls. Keep the pager in view even with long warnings. */
.grid-status { display: flex; align-items: center; gap: inherit; flex: 1; min-width: 0; overflow-x: auto; scrollbar-width: thin; }
/* Reserve the footer before sizing the scrolling viewport in short query panes. */
.db-grid.compact {
  display: grid; grid-template-columns: minmax(0, 1fr) minmax(min(75%, 310px), 1fr);
  grid-template-rows: auto minmax(0, 1fr) auto;
  grid-template-areas: "find find" "body body" "tools pages";
}
.compact > .find { grid-area: find; }
.compact > .grid-body { grid-area: body; }
.compact > .tools { grid-area: tools; min-height: 30px; padding-block: 1px; border: 0; border-top: 1px solid var(--line); }
.compact > .grid-footer { grid-area: pages; border-left: 1px solid var(--line); gap: 3px; }
@container (max-width: 620px) {
  .grid-footer { gap: 2px; }
  .grid-footer .light, .grid-footer .selection-count { display: none; }
}
.grid-footer .warn { color: #a06b19; overflow: hidden; text-overflow: ellipsis; }
.grid-footer .light { color: #5343be; }
.grid-stats { display: grid; grid-template-columns: auto 1fr; gap: 10px 14px; margin: 0 0 14px; max-height: 49vh; overflow: auto; }
.grid-stats dt { color: var(--muted); }
.grid-stats dd { margin: 0; text-align: right; font-variant-numeric: tabular-nums; color: var(--text); overflow-wrap: anywhere; user-select: text; }
.stats-warning { color: #925711; }
.find { background: #f8f9fc; padding-inline: 9px; color: #606d87; }
.find .ep-input { flex: 1; min-width: 0; }
.navigator { flex: 0 0 min(265px,48%); min-width: 0; border-left: 1px solid #d9ddeb; display: flex; flex-direction: column; }
.nav-row { font-size: 11px; color: var(--muted); border-bottom: 1px solid var(--line); }
.column-list { flex: 1; min-height: 0; overflow: auto; scrollbar-width: thin; }
.nav-entry { position: absolute; left: 0; right: 0; height: 40px; padding: 0 4px; gap: 0; }
.nav-entry.active, .nav-entry:hover { background: #f1efff; }
.db-grid .nav-entry button.jump { display: block; text-align: left; flex: 1; min-width: 0; height: 40px; padding-inline: 4px; }
.grid-menu {
  position: absolute; z-index: 9; display: flex; flex-direction: column; width: min(212px,100%); max-height: 100%;
  overflow: auto; padding: 5px; border-radius: 8px; border: 1px solid var(--line); background: white; box-shadow: 0 7px 26px #181b3026;
}
.db-grid .grid-menu button { justify-content: flex-start; height: 29px; }
.sort-actions { display: flex; gap: 6px; border-bottom: 1px solid var(--line); }
.insert-choices { display: flex; gap: 6px; flex-wrap: wrap; margin-bottom: 12px; max-height: 28vh; overflow: auto; }
.insert-choices .ep-button { margin: 0; max-width: 100%; overflow: hidden; }
kbd { margin-left: auto; font: 10px Inter, sans-serif; color: var(--muted); }
.viewer-meta { gap: 12px; font-size: 12px; color: var(--muted); padding: 0; }
.viewer { margin: 10px 0 0; padding: 14px; border-radius: 6px; border: 1px solid var(--line); background: #f7f8fc; min-height: 160px; max-height: 53vh; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; font-size: 13px; line-height: 1.65; }
@container (width < 580px) {
  .tools { gap: 1px; padding-inline: 4px; }
  .db-grid .tools button { padding-inline: 4px; }
  .selection-count { display: none; }
  .grid-footer { gap: 4px; }
  .grid-footer .warn, .grid-footer .light { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
  .navigator { flex-basis: min(232px,65%); }
}
</style>
