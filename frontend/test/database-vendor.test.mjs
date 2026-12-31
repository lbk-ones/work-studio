import test from 'node:test'
import assert from 'node:assert/strict'
import { dialect, qualified, quote, sqlEngine } from '../src/database/dialect.ts'
import { connectionTemplate, profileEngine } from '../src/database/engineTemplate.ts'
import { formatJdbc, parseJdbc } from '../src/database/jdbc.ts'
import { templatesFor } from '../src/database/sqlTemplates.ts'
import { formatFilter, parseFilter } from '../src/database/filterRules.ts'
import { filterDraft } from '../src/database/grid.ts'
import { copyInClause, copyInserts, literal } from '../src/database/gridSql.ts'
import { deleteRowsPlan, editRequest, fieldHint, fieldsFor, paramType, validateField } from '../src/database/gridEdit.ts'
import { buildChangeDDL, buildTableDDL, defaultModes, fieldTypes, needsStandardTemplate, newChange,
  newDesign, newField, setFieldType } from '../src/database/tableDesigner.ts'
import { tableCommand } from '../src/database/tableActions.ts'
import { buildViewDDL } from '../src/database/viewDDL.ts'
import { splitSQL } from '../src/database/sqlScript.ts'
import { reviewWrites } from '../src/database/writeReview.ts'

const ids = { quote, qualified }
const table = { catalog: '', schema: 'APP', name: 'EVENTS', type: 'TABLE', comment: 'events' }
const created = { name: 'CREATED_AT', type: 'DATE', jdbcType: 93, nullable: true }
const text = { name: 'NOTE', type: 'VARCHAR', jdbcType: 12, nullable: true, size: 32 }
const raw = { name: 'RAW_DATA', type: 'RAW', jdbcType: -2 }
const id = { name: 'ID', type: 'NUMBER', jdbcType: 2, primaryKey: true, size: 19, scale: 0 }
const time = '2025-03-21 14:15:16'
const field = (column, text) => ({ column, kind: 'value', text })
const rule = (field, op, value = '', upper = '') => ({ field, op, value, upper })

test('vendor JDBC URL round trips preserve driver identity independently of SQL dialects', () => {
  for (const [engine, prefix, port, language, snippets] of [
    ['highgo', 'jdbc:highgo://', 5866, 'postgresql', ['pgcolumns', 'pgplan']],
    ['yashandb', 'jdbc:yasdb://', 1688, 'plsql', ['yascols', 'yasrows', 'yasplan', 'yasid']],
  ]) {
    const preset = connectionTemplate(engine)
    const driver = { id: engine + '@native', engine, port, urlPrefix: preset.drivers[0].prefix, kind: 'native' }
    const profile = { engine: 'generic', driverId: driver.id }
    assert.equal(profileEngine(profile), engine)
    assert.equal(sqlEngine(profile), engine)
    assert.equal(dialect(engine).language, language)
    assert.equal(driver.urlPrefix, prefix)
    assert.equal(preset.port, port)
    for (const label of snippets) assert.ok(templatesFor(engine).some(item => item.label === label))
    for (const host of ['127.0.0.1', '::1']) {
      const input = { host, port, database: preset.database || '', ssl: !!preset.tls }
      const url = formatJdbc(input, driver)
      const suffix = engine === 'highgo' ? '/highgo?sslmode=verify-full' : '/'
      assert.equal(url, prefix + (host === '::1' ? '[::1]' : host) + ':' + port + suffix)
      assert.deepEqual(parseJdbc(url, [driver]), { ...input, options: undefined, driver })
    }
  }
})

test('HighGo grid, filters and SQL copy share PostgreSQL bit strings and offsets', () => {
  const bits = { name: 'flags', type: 'BIT', jdbcType: -7, size: 3 }
  const zoned = { name: 'created', type: 'TIMESTAMPTZ', jdbcType: 2014 }
  assert.equal(validateField('highgo', field(bits, '011')), '')
  assert.match(validateField('highgo', field(bits, '11')), /3 位/)
  assert.match(validateField('highgo', field(bits, 'yes')), /位串/)
  assert.match(fieldHint('BIT', 'highgo'), /位串/)
  assert.equal(validateField('highgo', field(zoned, time + '+08:00')), '')
  assert.match(validateField('highgo', field(zoned, time)), /时区/)
  const rules = [rule('flags', '=', '011')]
  const where = formatFilter('highgo', rules, 'AND', [bits])
  assert.equal(where, "flags = B'011'")
  assert.equal(filterDraft('highgo', 'flags', bits, ['011']), where)
  assert.deepEqual(parseFilter('highgo', where, [bits]), { join: 'AND', rules })
  assert.equal(literal('highgo', { type: 'BYTEA', jdbcType: -2 }, '0x01FF', false), "decode('01FF', 'hex')")
  assert.match(copyInserts('highgo', table, [bits], [['011']]).sql, /VALUES \(B'011'\)/)
  assert.throws(() => tableCommand({ engine: 'highgo', kind: 'copy', table: { ...table, name: '甲'.repeat(20) } }), /63/)
})

test('YashanDB DATE and RAW filters round trip without relying on the session date format', () => {
  const rules = [rule('CREATED_AT', 'BETWEEN', '2025-03-21', time), rule('RAW_DATA', '=', '0x1A32')]
  const columns = [created, raw, text]
  const sql = formatFilter('yashandb', rules, 'AND', columns)
  assert.equal(sql, "CREATED_AT BETWEEN DATE '2025-03-21' AND TIMESTAMP '2025-03-21 14:15:16' AND RAW_DATA = HEXTORAW('1A32')")
  assert.deepEqual(parseFilter('yashandb', sql, columns), { join: 'AND', rules })
  assert.equal(filterDraft('yashandb', created.name, created, [time]), "CREATED_AT = TIMESTAMP '2025-03-21 14:15:16'")
  assert.equal(filterDraft('yashandb', raw.name, raw, ['0x1A32']), "RAW_DATA = HEXTORAW('1A32')")
  assert.throws(() => formatFilter('yashandb', [rule('NOTE', '=')], 'AND', columns), /IS NULL/)
  assert.equal(formatFilter('yashandb', [rule('NOTE', 'IS NULL')], 'AND', columns), 'NOTE IS NULL')
  assert.equal(formatFilter('postgresql', [rule('NOTE', '=')], 'AND', columns), '"NOTE" = \'\'')
  assert.throws(() => literal('yashandb', created, '2025-02-29', false), /有效日期/)
  assert.throws(() => literal('yashandb', created, time + "' OR 1=1 --", false), /有效日期/)
  assert.equal(copyInserts('yashandb', table, [created, raw], [[time, '0x1A32']]).sql,
    "INSERT INTO APP.EVENTS (CREATED_AT, RAW_DATA) VALUES (TIMESTAMP '2025-03-21 14:15:16', HEXTORAW('1A32'));")
})

test('YashanDB CLOB and BLOB comparisons keep every original and reject free-form functions', () => {
  const engine = 'yashandb'
  const body = { name: 'CONTENT', type: 'CLOB', jdbcType: 2005 }
  const file = { name: 'BIN', type: 'BLOB', jdbcType: 2004 }
  const columns = [id, body, file]
  const rules = [rule(body.name, '=', "a'b"), rule(file.name, '<>', '0x1A32')]
  const sql = formatFilter(engine, rules, 'AND', columns)
  assert.equal(sql, "DBMS_LOB.COMPARE(CONTENT, 'a''b') = 0 AND DBMS_LOB.COMPARE(BIN, HEXTORAW('1A32')) <> 0")
  assert.deepEqual(parseFilter(engine, sql, columns), { join: 'AND', rules })
  assert.equal(parseFilter('oracle', sql, columns), undefined)
  for (const invalid of ["DBMS_LOB.COMPARE(CONTENT, f()) = 0", "DBMS_LOB.COMPARE(CONTENT, 'x', 3) = 0",
    "DBMS_LOB.COMPARE(CONTENT, 'x') = 1", "DBMS_LOB.COMPARE(ID, 'x') = 0", "CONTENT = 'x'"])
    assert.equal(parseFilter(engine, invalid, columns), undefined)
  assert.throws(() => formatFilter(engine, [rule(body.name, 'IN', 'one,two')], 'AND', columns), /大对象/)
  assert.throws(() => copyInClause(engine, [body], [['a']]), /大对象/)
  assert.throws(() => copyInserts(engine, table, [body], [['']]), /NULL/)
  assert.throws(() => copyInserts(engine, table, [file], [['0x']]), /空二进制/)
  assert.equal(filterDraft(engine, body.name, body, ["a'b", 'c', null]),
    "(DBMS_LOB.COMPARE(CONTENT, 'a''b') = 0 OR DBMS_LOB.COMPARE(CONTENT, 'c') = 0 OR CONTENT IS NULL)")
  const edit = { engine, mode: 'update', table, columns, row: 0,
    result: { columns, rows: [['1', 'abc', '0x1A32'], ['2', null, '0x1234']] } }
  const fields = fieldsFor(edit)
  fields[1].text = 'changed'
  const update = editRequest(edit, fields)
  assert.equal(update.sql, 'UPDATE APP.EVENTS SET CONTENT = ? WHERE ID = ? AND DBMS_LOB.COMPARE(CONTENT, ?) = 0 AND DBMS_LOB.COMPARE(BIN, ?) = 0')
  assert.deepEqual(update.params, ['changed', '1', 'abc', '0x1A32'])
  assert.deepEqual(update.paramTypes, ['CLOB', 'NUMBER', 'CLOB', 'BINARY'])
  const deletion = deleteRowsPlan({ ...edit, mode: 'delete' }, [0, 1]).request
  assert.ok(deletion.sql.includes('(DBMS_LOB.COMPARE(CONTENT, ?) = 0 OR (CONTENT IS NULL AND ? = 1))'))
  assert.deepEqual(deletion.batch, [['1', 'abc', '0', '0x1A32'], ['2', null, '1', '0x1234']])
})

test('YashanDB zoned timestamps use an explicit, reversible format and respect the declared precision', () => {
  const engine = 'yashandb'
  const tz = { name: 'TZ', type: 'TIMESTAMP(3) WITH TIME ZONE', jdbcType: 2014, scale: 3 }
  const local = { name: 'LT', type: 'TIMESTAMP(3) WITH LOCAL TIME ZONE', jdbcType: 93, scale: 3 }
  const value = time + '.123 +05:45'
  const sql = "TO_TIMESTAMP_TZ('2025-03-21 14:15:16.123 +05:45', 'YYYY-MM-DD HH24:MI:SS.FF TZH:TZM')"
  const rules = [rule('TZ', '=', value), rule('LT', '=', time)]
  assert.equal(literal(engine, tz, value, false), sql)
  assert.equal(literal(engine, tz, time + 'Z', false), "TO_TIMESTAMP_TZ('2025-03-21 14:15:16 +00:00', 'YYYY-MM-DD HH24:MI:SS TZH:TZM')")
  assert.equal(literal(engine, tz, time + '.12300+0545', false), sql)
  assert.equal(literal(engine, local, time, false), "TIMESTAMP '" + time + "'")
  const where = formatFilter(engine, rules, 'AND', [tz, local])
  assert.deepEqual(parseFilter(engine, where, [tz, local]), { join: 'AND', rules })
  assert.equal(parseFilter(engine, where.replace('TZH:TZM', 'DD'), [tz, local]), undefined)
  assert.equal(validateField(engine, field(tz, value)), '')
  assert.match(validateField(engine, field(tz, time)), /时区/)
  assert.match(validateField(engine, field(tz, time + '.12301+00')), /3 位/)
  assert.match(validateField(engine, field(local, time + '.12301')), /3 位/)
  assert.throws(() => literal(engine, tz, time + "' OR 1=1 +08", false))
  assert.throws(() => literal(engine, tz, '2025-02-29 12:00:00 +08', false))
  assert.throws(() => literal(engine, tz, time + '+01:70', false))
})

test('YashanDB grid writes bind DATE with its clock in both values and optimistic predicates', () => {
  const engine = 'yashandb'
  assert.equal(paramType(created, engine), 'TIMESTAMP')
  assert.equal(paramType({ ...created, jdbcType: 91 }, engine), 'TIMESTAMP')
  assert.match(fieldHint('DATE', engine), /HH:mm:ss/)
  assert.match(validateField(engine, field(text, '')), /明确选择 NULL/)
  assert.equal(validateField(engine, { ...field(text, ''), kind: 'null' }), '')
  assert.match(validateField(engine, field({ ...text, nullable: false }, '')), /不可留空/)
  assert.equal(validateField(engine, field(created, time)), '')
  assert.equal(validateField(engine, field(created, '2024-02-29')), '')
  assert.match(validateField(engine, field(created, time + '.01')), /保留到秒/)
  assert.match(validateField(engine, field(created, '2025-02-29 12:00:00')), /有效日期/)
  const stamp = { ...created, type: 'TIMESTAMP', scale: 3 }
  assert.equal(validateField(engine, field(stamp, time + '.123')), '')
  assert.match(validateField(engine, field(stamp, time + '.1234')), /3 位/)
  const columns = [id, created, text]
  const edit = { engine, mode: 'update', table, columns, row: 0, result: { columns, rows: [['9007199254740993', time, null]] } }
  const fields = fieldsFor(edit)
  fields[1].text = '2025-03-21 17:00:00'
  const update = editRequest(edit, fields)
  assert.equal(update.sql, 'UPDATE APP.EVENTS SET CREATED_AT = ? WHERE ID = ? AND CREATED_AT = ? AND NOTE IS NULL')
  assert.deepEqual(update.params, [fields[1].text, '9007199254740993', time])
  assert.deepEqual(update.paramTypes, ['TIMESTAMP', 'NUMBER', 'TIMESTAMP'])
})

test('vendor designers use explicit types, identity, schema and engine-specific ALTER syntax', () => {
  for (const engine of ['highgo', 'yashandb']) {
    const yas = engine === 'yashandb'
    const available = fieldTypes(engine)
    assert.equal(needsStandardTemplate(engine), false)
    for (const type of yas ? ['NUMBER', 'VARCHAR2', 'NVARCHAR', 'RAW', 'CLOB', 'BLOB'] : ['UUID', 'JSONB', 'BYTEA', 'TIMESTAMPTZ'])
      assert.ok(available.includes(type), type)
    const design = newDesign(engine)
    design.name = table.name
    assert.ok(defaultModes(engine, design.fields[0]).includes('identity'))
    Object.assign(design.fields[0], { mode: 'identity', name: 'ID' })
    const col = newField(engine, 2)
    setFieldType(engine, col, 'DATE')
    Object.assign(col, { name: created.name, mode: 'literal', value: yas ? time : time.slice(0, 10) })
    design.fields.push(col)
    const target = { engine, schema: table.schema, catalog: '', table, description: { columns: [id, text], indexes: [] } }
    const ddl = buildTableDDL(target, design, ids)
    assert.equal(ddl.issue, '')
    assert.match(ddl.sql, yas ? /NUMBER\(19, 0\) GENERATED BY DEFAULT AS IDENTITY/ : /BIGINT GENERATED BY DEFAULT AS IDENTITY/)
    if (yas) assert.ok(ddl.sql.includes("DEFAULT TIMESTAMP '" + time + "'"))
    const change = newChange(engine, ['NOTE'])
    change.field = col
    const alter = () => buildChangeDDL(target, change, ids)
    assert.match(alter().sql, yas ? /ADD \(CREATED_AT DATE DEFAULT TIMESTAMP/ : /ADD COLUMN "CREATED_AT" DATE DEFAULT/)
    change.kind = 'nullable'
    change.modify.nullable = false
    assert.match(alter().sql, yas ? /MODIFY \(NOTE NOT NULL\)/ : /ALTER COLUMN "NOTE" SET NOT NULL/)
    change.kind = 'index'
    change.index.name = 'IX_EVENTS'
    assert.match(alter().sql, yas ? /INDEX APP.IX_EVENTS ON APP.EVENTS/ : /INDEX "IX_EVENTS" ON "APP"."EVENTS"/)
    const view = buildViewDDL(engine, table, [id], 'EVENT_VIEW')
    assert.match(view.sql, yas ? /FROM DUAL\nWHERE 1 = 0/ : /COMMENT ON VIEW/)
    assert.equal(view.comments, 1)
    const statements = splitSQL('DELETE FROM APP.EVENTS WHERE ID = 1', dialect(engine).language)
    const preview = reviewWrites(engine, statements, true, true, 'prod')
    assert.equal(preview.confirmation, 'APP.EVENTS')
    assert.equal(preview.preview.sample, 'SELECT * FROM APP.EVENTS WHERE ID = 1 LIMIT 11')
  }
})
