import type { DBForeignKey, DBObject, Response } from './api'
import { referencedTable, scopeNames } from './dialect.ts'

export const relationLimits = { tables: 48, links: 120, pairs: 1536 }
export type RelationRead = Pick<Response, 'foreignKeys' | 'message' | 'truncated'>
export interface RelationNode {
  id: string
  table: DBObject
  outgoing: boolean
  incoming: boolean
  warning: string
}
export interface RelationLink {
  child: RelationNode
  parent: RelationNode
  key: DBForeignKey
}
export interface RelationGraph {
  root: RelationNode
  nodes: Map<string, RelationNode>
  links: RelationLink[]
  known: Set<string>
  pairs: number
  clipped: boolean
}

export function relationId(table: DBObject) {
  // TABLE and JDBC BASE TABLE refer to the same object. Never split an
  // identifier containing a dot or fold quoted names to a different case.
  return JSON.stringify([table.catalog || '', table.schema || '', table.name])
}

function node(table: DBObject): RelationNode {
  return { id: relationId(table), table, outgoing: false, incoming: false, warning: '' }
}

export function newGraph(table: DBObject): RelationGraph {
  const root = node(table)
  return { root, nodes: new Map([[root.id, root]]), links: [], known: new Set(), pairs: 0, clipped: false }
}

export function mergeRelations(graph: RelationGraph, origin: RelationNode, incoming: boolean, data: RelationRead) {
  if (origin[incoming ? 'incoming' : 'outgoing']) return
  const occurrences = new Map<string, number>()
  graph.clipped ||= data.truncated
  if (data.message) origin.warning = data.message
  for (const key of data.foreignKeys) {
    if (!key.table || !key.columns.length || key.columns.length !== key.referencedColumns.length) {
      origin.warning = '已跳过列对应关系不完整的外键'
      continue
    }
    const target = referencedTable(origin.table, key)
    const otherId = relationId(target)
    const existing = graph.nodes.get(otherId)
    if (!existing && graph.nodes.size >= relationLimits.tables) {
      graph.clipped = true
      continue
    }
    const other = existing ?? node(target)
    const [child, parent] = incoming ? [other, origin] : [origin, other]
    const signature = JSON.stringify([child.id, parent.id, key.name, key.columns, key.referencedColumns])
    // Two anonymous constraints can cover the same columns. Preserve their
    // multiplicity while de-duplicating a second lookup from the other end.
    const occurrence = (occurrences.get(signature) ?? 0) + 1
    occurrences.set(signature, occurrence)
    const id = occurrence + ':' + signature
    if (graph.known.has(id)) continue
    if (key.columns.length + graph.pairs > relationLimits.pairs) {
      graph.clipped = true
      continue
    }
    if (graph.links.length >= relationLimits.links) {
      graph.clipped = true
      break
    }
    graph.known.add(id)
    if (!existing) graph.nodes.set(otherId, other)
    graph.links.push({ child, parent, key })
    graph.pairs += key.columns.length
  }
  origin[incoming ? 'incoming' : 'outgoing'] = true
}

// Approximate width in Latin cells, retaining full Unicode identifiers in
// tooltips and in the sidebar. Bound titles even for unusual custom drivers.
function clip(text: string, cells: number) {
  let visible = ''
  for (const c of text) {
    cells -= c.codePointAt(0)! > 255 ? 2 : 1
    if (cells < 0) return visible + '…'
    visible += c
  }
  return visible
}

function caption(engine: string, table: DBObject) {
  return [...scopeNames(engine, table), table.name].join(' / ')
}

export function keyPairs(key: DBForeignKey) {
  return key.columns.map((name, i) => name + ' → ' + (key.referencedColumns[i] || '主键')).join('，')
}

export function otherEnd(link: RelationLink, selected: RelationNode) {
  return selected === link.parent ? link.child : link.parent
}

// Breadth-first ranks keep direct neighbors next to the selected center.
// Cycles and self references don't create duplicate nodes. Coordinates are
// integral so the desktop SVG renderer can accept geometry instead of markup.
export function relationLayout(graph: RelationGraph, engine: string, center = graph.root, vertical = false) {
  const ranks = new Map([[center, 0]])
  const columns = new Map<RelationNode, Set<string>>()
  for (const entry of graph.nodes.values()) columns.set(entry, new Set())
  const adj = new Map<RelationNode, RelationLink[]>()
  for (const entry of graph.nodes.values()) adj.set(entry, [])
  for (const link of graph.links) {
    adj.get(link.child)!.push(link)
    if (link.parent !== link.child) adj.get(link.parent)!.push(link)
    for (const name of link.key.columns) columns.get(link.child)!.add(name)
    for (const name of link.key.referencedColumns) if (name) columns.get(link.parent)!.add(name)
  }
  const groups = new Map<number, RelationNode[]>()
  for (const [current, rank] of ranks) {
    const group = groups.get(rank) ?? []
    group.push(current)
    groups.set(rank, group)
    for (const link of adj.get(current)!) {
      const other = otherEnd(link, current)
      if (!ranks.has(other)) ranks.set(other, rank + (current === link.child ? 1 : -1))
    }
  }
  const minRank = Math.min(...groups.keys())
  const breadth = Math.max(...Array.from(groups.values(), group => group.length))
  const [w,h] = vertical ? [96,224] : [224,96]
  const width = groups.size * (w+104) + 56
  const height = breadth * (h+48) + 112
  const coords = (x: number, y: number) => vertical ? [y,x] : [x,y]
  const positions = new Map<RelationNode, { x: number, y: number }>()
  const nodes = Array.from(graph.nodes.values(), entry => {
    const rank = ranks.get(entry)!
    const group = groups.get(rank)!
    const x = 80 + (rank-minRank)*(w+104)
    const y = 80 + (group.indexOf(entry) + (breadth-group.length)/2)*(h+48)
    positions.set(entry, { x, y })
    const [left, top] = coords(x,y)
    const root = graph.root === entry
    const scope = scopeNames(engine, entry.table).join(' / ')
    const fields = [...columns.get(entry)!].join(', ')
    return { entry, x: left, y: top, root, name: clip(entry.table.name, 20),
      scope: clip((root ? '起点 · ' : '') + (scope || '当前库'), 26),
      summary: clip(fields || '暂无关联列', 26), title: clip(caption(engine, entry.table), 1200) }
  })
  const port = (entry: RelationNode, link: RelationLink) => {
    const all = adj.get(entry)!
    return 16 + Math.round((h-32)*(all.indexOf(link)+1)/(all.length+1))
  }
  const links = graph.links.map((link, i) => {
    const start = positions.get(link.child)!
    const end = positions.get(link.parent)!
    const sign = end.x >= start.x ? 1 : -1
    const sx = start.x + (sign > 0 ? w : 0)
    const ex = end.x + (start.x === end.x || sign < 0 ? w : 0)
    const sy = start.y + port(link.child, link)
    const ey = end.y + port(link.parent, link)
    const shift = (i*17 % 55)-27
    const turn = sx + sign*(50+shift)
    const points: number[] = []
    const at = (x: number, y: number) => points.push(...coords(x,y))
    if (link.child === link.parent) {
      at(sx, sy-13); at(turn, sy-13); at(turn, sy+13); at(ex, sy+13)
    } else if (Math.abs(start.x-end.x) > w+104) {
      // Cross-rank shortcuts travel through the margin, never behind cards.
      const top = 38 + shift
      const finish = ex - sign*(50-shift)
      at(sx, sy); at(turn, sy); at(turn, top); at(finish, top); at(finish, ey); at(ex, ey)
    } else {
      at(sx, sy); at(turn, sy); at(turn, ey); at(ex, ey)
    }
    const title = clip([link.key.name, caption(engine, link.child.table) + ' → ' + caption(engine, link.parent.table),
      keyPairs(link.key), 'ON UPDATE ' + (link.key.onUpdate || '—'), 'ON DELETE ' + (link.key.onDelete || '—')].filter(Boolean).join('\n'), 1200)
    return { link, points, title }
  })
  const [totalWidth,totalHeight] = coords(width,height)
  return { width: totalWidth!, height: totalHeight!, nodes, links }
}

export function relationDrawing(layout: ReturnType<typeof relationLayout>) {
  // Explicitly strip DBObjects, comments and columns outside the diagram.
  return { width: layout.width, height: layout.height,
    nodes: layout.nodes.map(({ entry, ...card }) => card),
    links: layout.links.map(({ link, ...line }) => line) }
}
