import type { SchemaCheck, SchemaColumn, SchemaForeignKey, SchemaIndex, SchemaSnapshot, SchemaTable } from './schemaSnapshot'
import { commentSQL, manual, remapReference, schemaDDL, type Proposal } from './schemaDDL.ts'

export const diffLabels = {
  table: '表', column: '字段', primary: '主键', index: '索引', foreignKey: '外键', check: '检查约束',
}
export const changeLabels = { add: '源端独有', extra: '目标端独有', change: '定义不同' }
export const reviewLabels = { add: '新增草案', review: '已注释', manual: '需手工核对' }
export type SchemaDifference = {
  table: string; sourceTable: string; name: string; kind: keyof typeof diffLabels; change: keyof typeof changeLabels
  source: string; target: string; proposal: Proposal
}
export type SchemaComparison = {
  sourceCount: number; targetCount: number; skipped: number; changedTables: number; differences: SchemaDifference[]
}

function lines(...items: (string | undefined)[]) { return items.filter(Boolean).join('\n') }
function overview(table: SchemaTable) {
  return lines(table.engine,table.collation && '排序规则 '+table.collation,table.options,table.comment && '注释 '+table.comment,
    table.columns.size+' 个字段 · '+table.indexes.size+' 个索引 · '+table.foreignKeys.size+' 个外键 · '+table.checks.size+' 个检查约束')
}
function tableDetail(table: SchemaTable) {
  return lines(overview(table),
    ...Array.from(table.columns.values(), c => c.name+' · '+columnDetail(c).replaceAll('\n',' · ')),
    ...Array.from(table.indexes.values(),indexDetail),
    ...Array.from(table.foreignKeys.values(), key => '外键 '+key.name+' · '+referenceDetail(key)),
    ...Array.from(table.checks.values(), c => '检查约束 '+c.name+' · '+checkDetail(c)))
}
function columnDetail(c: SchemaColumn) {
  return lines('第 '+c.position+' 列 · '+c.type+(c.nullable ? ' NULL' : ' NOT NULL'),
    c.default === null ? '未报告默认值或默认 NULL' : '默认值 '+JSON.stringify(c.default),c.extra,
    c.generation && '生成表达式 '+c.generation,c.charset && '字符集 '+c.charset,c.collation && '排序规则 '+c.collation,
    c.typeOwner && '类型归属 '+c.typeOwner,c.comment && '注释 '+c.comment)
}
const indexKind = { primary: '主键', unique: '唯一约束', uniqueIndex: '唯一索引', index: '索引', exclude: '排斥约束' }
function indexDetail(index: SchemaIndex) {
  return lines(indexKind[index.kind]+' '+index.name+' · '+index.method,
    ...index.parts.map(p => p.position+'. '+(p.expression || p.column)+(p.prefix?'('+p.prefix+')':'')+
      (p.order?' '+p.order:'')+(p.options?' · '+p.options:'')),
    index.predicate && '过滤条件 '+index.predicate,index.comment && '注释 '+index.comment)
}
function referenceDetail(key: SchemaForeignKey) {
  return lines('引用 '+key.scope+'.'+key.table,...key.parts.map(p => p.position+'. '+p.column+' → '+p.referenced),
    'ON UPDATE '+key.update+' · ON DELETE '+key.delete,'MATCH '+key.match,key.options)
}
function checkDetail(c: SchemaCheck) { return lines(c.expression,c.enforced ? '已验证或启用' : '未验证或未启用') }
function union<T>(left: Map<string,T>, right: Map<string,T>) { return new Set([...left.keys(),...right.keys()]) }
function equal(a: unknown,b: unknown) { return JSON.stringify(a) === JSON.stringify(b) }
// Names are already matched and relative order is compared once per table.
// Avoid allocating two serialized copies of every unchanged field.
function sameColumn(a: SchemaColumn,b: SchemaColumn) {
  return a.type === b.type && a.nullable === b.nullable && a.default === b.default && a.extra === b.extra &&
    a.generation === b.generation && a.collation === b.collation && a.charset === b.charset &&
    a.comment === b.comment && a.typeOwner === b.typeOwner
}
function primary(table?: SchemaTable) {
  return table && Array.from(table.indexes.values()).find(index => index.kind === 'primary')
}
function identifierCounts(snapshot: SchemaSnapshot) {
  const map = new Map<string,number>()
  for (const name of [...snapshot.tables.keys(),...snapshot.reserved.keys()]) {
    const id = name.toLowerCase()
    map.set(id,(map.get(id) ?? 0)+1)
  }
  return map
}

// The input is fully checked before comparing. Only retain differences, so
// large equal schemas become small read-only summaries after this completes.
export async function compareSchemas(left: SchemaSnapshot, right: SchemaSnapshot, signal?: AbortSignal): Promise<SchemaComparison> {
  const differences: SchemaDifference[] = []
  const { side: source } = left, { side: target } = right
  if (source.engine !== target.engine || !!source.table !== !!target.table) throw new Error('两端比较范围不匹配')
  const whole = !source.table
  const names = whole ? [...union(left.tables,right.tables)].sort() : [source.table]
  const foldedLeft = identifierCounts(left), foldedRight = identifierCounts(right)
  let changedTables = 0, cost = 0, tick = performance.now()
  for (const sourceTable of names) {
    signal?.throwIfAborted()
    if (performance.now()-tick > 16) {
      await new Promise<void>(resolve => setTimeout(resolve,0))
      signal?.throwIfAborted()
      tick = performance.now()
    }
    const table = target.table || sourceTable
    const a = left.tables.get(sourceTable), b = right.tables.get(table)
    if (!whole && (!a || !b)) throw new Error('指定的表不存在于本次目录结果中')
    const ddl = schemaDDL(source,target,table)
    let changed = false
    let createBlocked = false
    function record(kind: SchemaDifference['kind'], name: string, first: string | undefined, second: string | undefined, proposal: Proposal) {
      if (!changed) { changedTables++; changed = true }
      const change = first === undefined ? 'extra' : second === undefined ? 'add' : 'change'
      if (createBlocked && proposal.kind !== 'manual') proposal = manual('请先手动核对建表定义及依赖')
      cost += (first?.length ?? 0)+(second?.length ?? 0)+proposal.sql.length+name.length+200
      if (cost > 8*1024*1024 || differences.length >= 15000) throw new Error('差异超过展示上限，请指定单表比较')
      differences.push({ table, sourceTable, name, kind, change, source:first ?? '', target:second ?? '', proposal })
    }
    if (!a || !b) {
      const other = a ? right : left
      const folded = a ? foldedRight : foldedLeft
      const conflict = other.reserved.has(table) || source.engine === 'mysql' && folded.has(table.toLowerCase())
      const proposal = conflict ? manual('另一端存在同名非表对象或仅大小写不同的对象，请核对类型和命名。') :
        a ? ddl.create(a) : ddl.dropTable()
      record('table',table,a && tableDetail(a),b && tableDetail(b),proposal)
      if (!a) continue
      createBlocked = proposal.kind !== 'add'
    } else {
      const info = (t: SchemaTable) => [t.engine,t.collation,t.comment,t.options]
      if (!equal(info(a),info(b))) record('table',table,overview(a),overview(b),manual('表选项、注释或分区发生变化，请核对原生建表语句。'))
      const origin = [...a.columns.keys()].filter(k => b.columns.has(k))
      const current = [...b.columns.keys()].filter(k => a.columns.has(k))
      if (!equal(origin,current))
        record('column','字段顺序',origin.join(' → '),current.join(' → '),manual('调整字段顺序可能需要重建表。'))
      let previous = ''
      for (const name of union(a.columns,b.columns)) {
        const x = a.columns.get(name), y = b.columns.get(name)
        if (!x || !y || !sameColumn(x,y)) {
          record('column',name,x && columnDetail(x),y && columnDetail(y),ddl.column(x,y,previous))
        }
        if (x) previous = x.name
      }
      const pk = primary(a), existing = primary(b)
      function canonical(key: SchemaIndex | undefined, owner: string) {
        return key && key.name === owner+'_pkey' ? {...key,name:'<pkey>'} : key
      }
      if (!equal(canonical(pk,sourceTable),canonical(existing,table))) {
        record('primary',pk?.name || existing!.name,pk && indexDetail(pk),existing && indexDetail(existing),ddl.index(pk,existing))
      }
    }
    const otherIndexes = b?.indexes ?? new Map<string,SchemaIndex>()
    for (const name of union(a.indexes, otherIndexes)) {
      let x = a.indexes.get(name), y = otherIndexes.get(name)
      if (x?.kind === 'primary') x = undefined
      if (y?.kind === 'primary') y = undefined
      if (!equal(x,y)) record('index',name,x && indexDetail(x),y && indexDetail(y),ddl.index(x,y))
    }
    const otherKeys = b?.foreignKeys ?? new Map<string,SchemaForeignKey>()
    for (const name of union(a.foreignKeys,otherKeys)) {
      const x = a.foreignKeys.get(name), y = otherKeys.get(name)
      if (!equal(x && remapReference(x,source,target),y))
        record('foreignKey',name,x && referenceDetail(x),y && referenceDetail(y),ddl.foreignKey(x,y))
    }
    const otherChecks = b?.checks ?? new Map<string,SchemaCheck>()
    for (const name of union(a.checks,otherChecks)) {
      const x = a.checks.get(name), y = otherChecks.get(name)
      if (!equal(x,y)) record('check',name,x && checkDetail(x),y && checkDetail(y),manual('请核对检查表达式、函数依赖和现有数据。'))
    }
  }
  signal?.throwIfAborted()
  return { sourceCount:left.tables.size,targetCount:right.tables.size,
    skipped:left.reserved.size+right.reserved.size,changedTables,differences }
}

// Each destructive proposal is commented individually before it reaches
// this function. Also prefix every line of metadata-derived descriptions.
export function reviewScript(differences: SchemaDifference[]) {
  const lines = ['-- 结构对比草案。执行前请核对目标库、权限、依赖、锁和备份。', '-- 风险操作已注释。不会同步表数据。']
  let length = 0
  for (const entry of [...differences].sort((a,b) => a.proposal.stage-b.proposal.stage)) {
    const { table, kind, name, proposal } = entry
    const header = commentSQL(table+' · '+diffLabels[kind]+' · '+name+' · '+reviewLabels[proposal.kind])
    const text = [header,proposal.warning && commentSQL(proposal.warning),proposal.sql].filter(Boolean).join('\n')
    length += text.length
    if (length > 2*1024*1024) throw new Error('脚本过大，请分表或按差异项复制')
    lines.push(text)
  }
  return lines.join('\n\n')
}
