import type { Cell, Response } from './api'

export type GraphItem = {
  kind: 'node' | 'edge'
  id: string
  caption: string
  labels: string[]
  properties: [string, string][]
  source?: string
  target?: string
  placeholder?: boolean
}
export type GraphNode = GraphItem & { x: number, y: number, r: number, color: number }
export type GraphEdge = GraphItem & { path: string, x: number, y: number }
export type GraphScene = { nodes: GraphNode[], edges: GraphEdge[], clipped: boolean }
export type GraphData = { rows: string[][], scene: GraphScene }
export const graphLimit = { nodes: 100, edges: 160, depth: 12, values: 15000, properties: 120 }

type Value = { $type: string; _value: unknown }
function object(v: unknown): v is Record<string,unknown> { return !!v && typeof v === 'object' && !Array.isArray(v) }
function typed(v: unknown): v is Value { return object(v) && typeof v.$type === 'string' && Object.hasOwn(v,'_value') }
function parse(cell: Cell) {
  if (cell === null) return { $type: 'Null', _value: null }
  const data: unknown = JSON.parse(cell)
  if (!typed(data)) throw new Error('图查询未返回带类型的字段')
  return data
}

export function graphName(cell: Cell) {
  const value = parse(cell)
  if (value.$type !== 'String' || typeof value._value !== 'string' || !value._value) throw new Error('图对象名称无效')
  return value._value
}

// Neo4j's typed JSON uses strings even for signed 64-bit integers. Never
// round-trip them through JS Number, including inside nested lists or maps.
export function graphData(result: Pick<Response,'rows' | 'columns'>): GraphData {
  const nodes = new Map<string,GraphItem>(), edges = new Map<string,GraphItem>()
  let clipped = false, budget = graphLimit.values
  const limit = () => { clipped = true; return '…' }
  const put = (node: GraphItem) => {
    if (nodes.has(node.id)) { if (!node.placeholder) nodes.set(node.id,node); return }
    if (nodes.size >= graphLimit.nodes) { clipped = true; return }
    nodes.set(node.id,node)
  }
  function display(value: unknown, depth = 0): string {
    if (!typed(value)) throw new Error('图查询字段类型无效')
    if (--budget < 0 || depth > graphLimit.depth) return limit()
    const type = value.$type, v = value._value
    const nested = (v: unknown) => display(v,depth+1)
    if (type === 'Null' && v === null) return 'NULL'
    if (typeof v === 'string' || typeof v === 'boolean' || typeof v === 'number') return String(v)
    if (Array.isArray(v)) {
      const entries: string[] = []
      for (const item of v) {
        if (budget < 1) { entries.push(limit()); break }
        entries.push(nested(item))
      }
      return type === 'Path' ? entries.join(' ') : '[' + entries.join(', ') + ']'
    }
    if (!object(v)) throw new Error('无法读取图查询字段')
    if (type === 'Map') {
      const entries: string[] = []
      for (const [name,child] of Object.entries(v)) {
        if (budget < 1) { entries.push(limit()); break }
        entries.push(name + ': ' + nested(child))
      }
      return '{' + entries.join(', ') + '}'
    }
    if (type !== 'Node' && type !== 'Relationship') return JSON.stringify(v)
    const id = v._element_id
    if (!id || typeof id !== 'string' || !object(v._properties)) throw new Error('缺少图对象标识或属性')
    const props = Object.entries(v._properties)
    const properties: [string,string][] = []
    for (const [name,child] of props) {
      if (properties.length >= graphLimit.properties || budget < 1) { clipped = true; break }
      properties.push([name,nested(child)])
    }
    if (type === 'Node') {
      const labels = Array.isArray(v._labels) ? v._labels.filter(label => typeof label === 'string') as string[] : []
      const caption = ['name','title','label','id'].map(k => properties.find(([key]) => key === k)?.[1]).find(Boolean)
        || labels[0] || id.split(':').at(-1) || id
      put({ id,kind:'node',caption,labels,properties })
      return '(' + caption + (labels.length ? ' :' + labels.join(':') : '') + ')'
    }
    const source = v._start_node_element_id, target = v._end_node_element_id, label = v._type
    if (typeof source !== 'string' || typeof target !== 'string' || typeof label !== 'string') throw new Error('缺少关系方向或类型')
    for (const endpoint of [source,target]) if (!nodes.has(endpoint))
      put({ id:endpoint,kind:'node',caption:endpoint.split(':').at(-1) || endpoint,labels:[],properties:[],placeholder:true })
    if (nodes.has(source) && nodes.has(target) && edges.size < graphLimit.edges)
      edges.set(id,{ id,kind:'edge',source,target,labels:[label],caption:label,properties })
    else if (!edges.has(id)) clipped = true
    return '[:' + label + ']'
  }
  const rows = result.rows.map(row => {
    if (row.length !== result.columns.length) throw new Error('图查询列数不一致')
    return row.map(value => display(parse(value)))
  })
  return { rows, scene: layout([...nodes.values()],[...edges.values()],clipped) }
}

const colorIndex = (label: string) => {
  let hash = 11
  for (let i=0;i<label.length;i++) hash = (hash * 31 + label.charCodeAt(i)) | 0
  return Math.abs(hash) % 6
}

// A deterministic bounded layout. No animation loop or background solver
// survives the query. A disconnected sample uses a compact regular grid.
function layout(items: GraphItem[], links: GraphItem[], clipped: boolean): GraphScene {
  const n = items.length
  if (!n) return { nodes: [], edges: [], clipped }
  const cols = Math.ceil(Math.sqrt(n*1.55)), rows = Math.ceil(n/cols)
  const radius = n > 55 ? 11 : n > 22 ? 15 : 21
  const nodes: GraphNode[] = items.map((node,i) => ({
    ...node, x: 70 + ((i%cols)+.5)*760/cols, y: 43 + (Math.floor(i/cols)+.5)*405/rows, r: radius,
    color: colorIndex(node.labels[0] || ''),
  }))
  const byID = new Map(nodes.map(node => [node.id,node]))
  const bound = links.map(link => ({ link, a:byID.get(link.source!)!, b:byID.get(link.target!)! }))
  const loops = new Map<string,number>()
  const edgeGroup = (a: string,b: string) => a < b ? JSON.stringify([a,b]) : JSON.stringify([b,a])
  for (const {a,b} of bound) {
    const key = edgeGroup(a.id,b.id)
    loops.set(key,(loops.get(key) ?? 0)+1)
  }
  if (links.length && n>1) {
    const stride = Math.min(205,Math.sqrt(430000/n))
    const force = nodes.map(()=>({x:0,y:0}))
    const indices = new Map(nodes.map((node,i)=>[node.id,i]))
    for (let step=0;step<48;step++) {
      for (let i=0;i<n;i++) {
        const a=nodes[i]
        force[i].x=(450-a.x)*.044
        force[i].y=(242-a.y)*.065
        for (let j=0;j<i;j++) {
          const b=nodes[j], dx=a.x-b.x || .001, dy=a.y-b.y || .001
          const scale = stride*stride*.33 / (dx*dx+dy*dy+30)
          force[i].x+=dx*scale
          force[i].y+=dy*scale
          force[j].x-=dx*scale
          force[j].y-=dy*scale
        }
      }
      for (const {a,b} of bound) {
        if (a===b) continue
        const u=force[indices.get(a.id)!],v=force[indices.get(b.id)!],dx=a.x-b.x,dy=a.y-b.y
        const scale=(Math.hypot(dx,dy)-stride)*.28 / stride
        u.x-=dx*scale; u.y-=dy*scale; v.x+=dx*scale; v.y+=dy*scale
      }
      const max = .6+(48-step)*.32
      for (let i=0;i<n;i++) {
        const {x,y}=force[i]
        const scale=Math.min(.6,max/Math.max(.01,Math.hypot(x,y)))
        const a=nodes[i]
        a.x=Math.max(54,Math.min(846,a.x+x*scale))
        a.y=Math.max(62,Math.min(443,a.y+y*scale))
      }
    }
  }
  const occurrences = new Map<string,number>()
  const edges = bound.map(({link,a,b})=>{
    const key=edgeGroup(a.id,b.id)
    const i=occurrences.get(key) ?? 0
    occurrences.set(key,i+1)
    if (a===b) {
      const size=34+i*12
      return { ...link, path:'M'+(a.x-a.r*.7)+','+(a.y-a.r*.7)+' c-'+size+',-'+size+' '+(size+a.r*1.4)+',-'+size+' '+a.r*1.4+',0',
        x:a.x,y:a.y-a.r*.7-size*.8 }
    }
    const dx=b.x-a.x,dy=b.y-a.y,len=Math.max(.1,Math.hypot(dx,dy))
    const offset=(i-((loops.get(key)??1)-1)*.5)*45*(a.id<b.id ? 1:-1)
    const cx=(a.x+b.x)/2-dy*offset/len,cy=(a.y+b.y)/2+dx*offset/len
    const endDist=Math.max(.1,Math.hypot(b.x-cx,b.y-cy))
    const ex=b.x-(b.x-cx)*(b.r+4)/endDist,ey=b.y-(b.y-cy)*(b.r+4)/endDist
    return {...link,path:'M'+a.x+','+a.y+' Q'+cx+','+cy+' '+ex+','+ey,x:(a.x+b.x+2*cx)/4,y:(a.y+b.y+2*cy)/4}
  })
  return {nodes,edges,clipped}
}
