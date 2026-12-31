import { forceQuote } from './dialect.ts'
import type { SchemaColumn, SchemaForeignKey, SchemaIndex, SchemaSide, SchemaTable } from './schemaSnapshot'

export type Proposal = { kind: 'add' | 'review' | 'manual'; sql: string; warning: string; stage: number }

const mysqlType = /^(?:(?:(?:tiny|small|medium|big)?int(?:eger)?|year|bit)(?:\(\d+\))?|(?:decimal|numeric|float|double|real)(?:\(\d+(?:,\d+)?\))?|(?:var)?(?:char|binary)\(\d+\)|(?:tiny|medium|long)?(?:text|blob)|timestamp(?:\(\d+\))?|date|(?:datetime|time)(?:\(\d+\))?|json|boolean|bool)(?: unsigned)?(?: zerofill)?$/i
const pgType = /^(?:smallint|integer|bigint|numeric(?:\(\d+(?:,-?\d+)?\))?|real|double precision|money|boolean|(?:character(?: varying)?|varchar|char|bit(?: varying)?)(?:\(\d+\))?|text|bytea|date|time(?:stamp)?(?:\(\d+\))?(?: with(?:out)? time zone)?|interval|uuid|jsonb?|xml|inet|cidr|macaddr|oid)(?:\[\])*$/i
const clock = /^(?:current_timestamp(?:\(\d?\))?|current_date|current_time|now\(\))$/i
const numeric = /^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/
const controls = /[\u0000-\u001f\u007f\u2028\u2029]/
const actions = new Set(['NO ACTION','RESTRICT','CASCADE','SET NULL','SET DEFAULT'])

export function manual(warning: string): Proposal {
  return { kind: 'manual', sql: '', stage: 9, warning }
}
export function commentSQL(text: string) {
  return text.split(/\r\n?|\n|\u2028|\u2029/).map(line => '-- ' + line).join('\n')
}
function review(sql: string, warning: string): Proposal {
  return { kind: 'review', sql: commentSQL(sql), stage: 8, warning }
}
function add(sql: string, stage: number, warning = ''): Proposal {
  return { kind: 'add', sql, stage, warning }
}
function ensure(ok: unknown, reason: string): asserts ok {
  if (!ok) throw new Error(reason)
}
function propose(build: () => Proposal) {
  try { return build() }
  catch (error) { return manual(error instanceof Error ? error.message : '需要手动核对原生 DDL') }
}
function literal(value: string) {
  // Work with either MySQL backslash mode and with PostgreSQL clients that
  // do not enable standard_conforming_strings. Do not emit ambiguous escapes.
  ensure(!controls.test(value) && !value.includes('\\'), '值包含控制符或反斜杠，请手动核对转义方式')
  return "'" + value.replaceAll("'", "''") + "'"
}

export function remapReference(fk: SchemaForeignKey, source: SchemaSide, target: SchemaSide): SchemaForeignKey {
  if (fk.scope !== source.scope) return fk
  return { ...fk, scope: target.scope, table: source.table && fk.table === source.table ? target.table : fk.table }
}

// Metadata strings come from another server. Generate from a narrow typed
// vocabulary and never paste arbitrary server-side expressions into SQL.
export function schemaDDL(source: SchemaSide, target: SchemaSide, tableName: string) {
  const engine = target.engine
  const mysql = engine === 'mysql'
  function quote(value: string) {
    ensure(value && !controls.test(value), '标识符含控制字符或为空，请手动核对')
    return forceQuote(engine,value)
  }
  const qualified = (name: string) => quote(target.scope)+'.'+quote(name)
  const table = () => qualified(tableName)
  function typeOf(column: SchemaColumn) {
    ensure((mysql || column.typeOwner === 'pg_catalog') && (mysql ? mysqlType : pgType).test(column.type) &&
      !controls.test(column.type), '自定义类型或特殊类型请核对原生定义')
    return column.type
  }
  function defaultOf(column: SchemaColumn) {
    const value = column.default
    if (value === null) return ''
    if (mysql) {
      if (/DEFAULT_GENERATED/i.test(column.extra)) {
        ensure(clock.test(value), '默认值为表达式，请检查源端函数及版本')
        return value
      }
      return numeric.test(value) && /^(?:tinyint|smallint|mediumint|int|bigint|double|float|decimal|numeric|real)/i.test(column.type)
        ? value : literal(value)
    }
    if (numeric.test(value) || clock.test(value) || /^(?:true|false)$/i.test(value)) return value
    const match = /^'((?:[^']|'')*)'(?:::(.+))?$/.exec(value)
    ensure(match && (!match[2] || pgType.test(match[2])), '序列、函数或特殊默认值需要手动核对')
    return literal(match[1].replaceAll("''","'")) + (match[2] ? '::' + match[2] : '')
  }
  function declaration(column: SchemaColumn, creating: boolean) {
    ensure(!column.generation, '生成列需要手动核对表达式')
    let text = quote(column.name) + ' ' + typeOf(column)
    let extra = column.extra
    if (mysql) {
      if (column.charset) {
        ensure(/^[a-z0-9_]+$/i.test(column.charset), '需要核对字符集')
        text += ' CHARACTER SET ' + quote(column.charset)
      }
      if (column.collation) {
        ensure(/^[a-z0-9_]+$/i.test(column.collation), '需要核对排序规则')
        text += ' COLLATE ' + quote(column.collation)
      }
      extra = extra.replace(/^DEFAULT_GENERATED\b/i,'').trim()
      ensure(!extra || /^on update current_timestamp(?:\(\d?\))?$/i.test(extra) ||
        (creating && /^auto_increment$/i.test(extra)), '自增、隐藏或特殊列属性需要手动核对')
    } else {
      ensure(!column.collation, '非默认排序规则需要核对目标端对象')
      ensure(!extra || creating && /^GENERATED (?:ALWAYS|BY DEFAULT) AS IDENTITY$/.test(extra),
        '标识列或生成列需要手动核对')
    }
    const value = defaultOf(column)
    if (!column.nullable) text += ' NOT NULL'
    if (value) text += ' DEFAULT ' + value
    if (extra) text += ' ' + extra
    if (mysql && column.comment) text += ' COMMENT ' + literal(column.comment)
    return text
  }
  function columnComment(column: SchemaColumn) {
    return 'COMMENT ON COLUMN ' + table() + '.' + quote(column.name) + ' IS ' +
      (column.comment ? literal(column.comment) : 'NULL') + ';'
  }
  function keyColumns(index: SchemaIndex) {
    ensure(index.method === 'BTREE' && !index.predicate && !index.comment && index.kind !== 'exclude',
      '核对特殊索引、过滤条件、注释及操作符类')
    return '(' + index.parts.map(part => {
      ensure(part.column && !part.options && !part.expression && ['','ASC','DESC','ASC NULLS FIRST','DESC NULLS LAST'].includes(part.order),
        '表达式、包含列或特殊索引选项需要手动核对')
      if (part.prefix) ensure(mysql && /^[1-9]\d*$/.test(part.prefix), '索引前缀长度无效')
      return quote(part.column)+(part.prefix ? '('+part.prefix+')' : '')+
        (part.order && part.order !== 'ASC' ? ' '+part.order : '')
    }).join(', ')+')'
  }
  function keyClause(index: SchemaIndex) {
    return (mysql && index.kind === 'primary' ? '' : 'CONSTRAINT '+quote(index.name)+' ')+
      (index.kind === 'primary' ? 'PRIMARY KEY ' : 'UNIQUE ')+keyColumns(index)
  }
  function create(def: SchemaTable) {
    return propose(() => {
      ensure(!def.options && (mysql ? /^innodb$/i.test(def.engine) : !def.engine || def.engine === 'heap'),
        '表分区、存储选项、安全策略或继承关系需要手动核对')
      const primary = Array.from(def.indexes.values()).find(i => i.kind === 'primary')
      const lines = Array.from(def.columns.values(), c => declaration(c,true))
      ensure(lines.length, '缺少完整字段')
      if (primary) lines.push(keyClause(primary))
      for (const c of def.columns.values()) {
        if (mysql && /auto_increment/i.test(c.extra))
          ensure(primary?.parts[0].column === c.name,'需要核对自增列的索引')
      }
      let text = 'CREATE TABLE ' + table() + ' (\n  ' + lines.join(',\n  ') + '\n)'
      if (mysql) {
        text += ' ENGINE=InnoDB'
        if (def.collation) text += ' COLLATE=' + quote(def.collation)
        if (def.comment) text += ' COMMENT=' + literal(def.comment)
      }
      text += ';'
      if (!mysql) {
        if (def.comment) text += '\nCOMMENT ON TABLE ' + table() + ' IS ' + literal(def.comment) + ';'
        for (const c of def.columns.values()) if (c.comment) text += '\n' + columnComment(c)
      }
      return add(text,1,'仅含字段和主键。请另行审核其他约束、索引、序列与依赖。')
    })
  }
  const dropTable = () => propose(() =>
    review('DROP TABLE ' + table() + ';','可能永久丢失目标表数据。先复核可见权限、依赖及备份。'))
  function column(next?: SchemaColumn, old?: SchemaColumn, previous?: string) {
    return propose(() => {
      const prefix = 'ALTER TABLE '+table()+' '
      if (!next) return review(prefix+'DROP COLUMN '+quote(old!.name)+';','会删除字段及其数据。先核对是否改名。')
      if (!old) {
        let sql = prefix+'ADD COLUMN '+declaration(next,false)
        if (mysql) sql += previous ? ' AFTER '+quote(previous) : ' FIRST'
        sql += ';'
        if (!mysql && next.comment) sql += '\n'+columnComment(next)
        if (!next.nullable && next.default === null) return review(sql,'必填列未设置默认值。请先为已有记录准备回填。')
        return add(sql,2,mysql ? '确认列顺序和锁表影响。' : '新字段追加至末尾，需核对列顺序。')
      }
      const caution = '修改列可能导致截断、转换失败或锁表。请先核对存量数据。'
      if (mysql) {
        ensure(!old.generation && !old.extra.replace(/^DEFAULT_GENERATED\b/i,'').trim().replace(/^on update current_timestamp(?:\(\d?\))?$/i,''),
          '目标列包含特殊属性，请核对是否需要保留')
        return review(prefix+'MODIFY COLUMN '+declaration(next,false)+';',caution)
      }
      ensure(!next.extra && !old.extra && !next.generation && !old.generation && !next.collation && !old.collation &&
        next.typeOwner === old.typeOwner,'生成方式、类型归属或排序规则需要手动核对')
      const statements: string[] = []
      const alter = prefix+'ALTER COLUMN '+quote(next.name)+' '
      if (next.type !== old.type) statements.push(alter+'TYPE '+typeOf(next)+';')
      if (next.default !== old.default) {
        const value = defaultOf(next)
        statements.push(alter+(value ? 'SET DEFAULT '+value : 'DROP DEFAULT')+';')
      }
      if (next.nullable !== old.nullable) statements.push(alter+(next.nullable ? 'DROP' : 'SET')+' NOT NULL;')
      if (next.comment !== old.comment) statements.push(columnComment(next))
      ensure(statements.length,'请核对原生字段定义')
      return review(statements.join('\n'),caution)
    })
  }
  function index(next?: SchemaIndex, old?: SchemaIndex) {
    return propose(() => {
      const lines: string[] = []
      const prefix = 'ALTER TABLE '+table()+' '
      if (old) {
        if (mysql) lines.push(prefix+(old.kind === 'primary' ? 'DROP PRIMARY KEY' : 'DROP INDEX '+quote(old.name))+';')
        else if (old.kind === 'index' || old.kind === 'uniqueIndex') lines.push('DROP INDEX '+qualified(old.name)+';')
        else lines.push(prefix+'DROP CONSTRAINT '+quote(old.name)+';')
      }
      if (next) {
        if (next.kind === 'primary' || next.kind === 'unique') lines.push(prefix+'ADD '+keyClause(next)+';')
        else lines.push('CREATE '+(next.kind === 'uniqueIndex' ? 'UNIQUE ' : '')+'INDEX '+quote(next.name)+' ON '+table()+' '+keyColumns(next)+';')
      }
      if (old || next?.kind !== 'index') return review(lines.join('\n'),'先核对唯一性、依赖及关联的外键。')
      return add(lines.join('\n'),3,'先确认索引命名冲突和创建期间的锁。')
    })
  }
  function foreignKey(next?: SchemaForeignKey, old?: SchemaForeignKey) {
    return propose(() => {
      const lines: string[] = []
      const prefix = 'ALTER TABLE '+table()+' '
      if (old) lines.push(prefix+(mysql ? 'DROP FOREIGN KEY ' : 'DROP CONSTRAINT ')+quote(old.name)+';')
      if (next) {
        ensure(next.scope === source.scope,'跨库或跨模式引用需要手动核对目标')
        const fk = remapReference(next,source,target)
        ensure(actions.has(fk.update) && actions.has(fk.delete) && !fk.options && ['NONE','SIMPLE','FULL'].includes(fk.match),
          '特殊外键选项需要手动核对')
        const columns = fk.parts.map(p => quote(p.column)).join(', ')
        const referenced = fk.parts.map(p => quote(p.referenced)).join(', ')
        lines.push(prefix+'ADD CONSTRAINT '+quote(fk.name)+' FOREIGN KEY ('+columns+') REFERENCES '+
          qualified(fk.table)+' ('+referenced+')'+(fk.match === 'FULL' ? ' MATCH FULL' : '')+
          ' ON UPDATE '+fk.update+' ON DELETE '+fk.delete+';')
      }
      return review(lines.join('\n'),'请核对引用目标、现有记录、级联行为和执行顺序。')
    })
  }
  return { create, dropTable, column, index, foreignKey }
}
