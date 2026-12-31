import assert from 'node:assert/strict'
import test from 'node:test'
import { GridDraft } from '../src/database/gridDraft.ts'
import { validateField } from '../src/database/gridEdit.ts'

function issue(engine, column, text) {
  return validateField(engine, { column, text, kind: 'value' })
}

test('fixed-point columns preserve the decimal coefficient, sign and scientific notation', () => {
  for (const [engine, type, jdbcType] of [
    ['h2', 'DECIMAL', 3], ['h2', 'NUMERIC', 2], ['postgresql', 'numeric', 2], ['highgo', 'numeric', 2],
    ['mysql', 'DECIMAL', 3], ['mysql', 'DECIMAL UNSIGNED', 3], ['yashandb', 'NUMBER', 2],
  ]) {
    const column = { name: 'amount', type, jdbcType, size: 5, scale: 2, nullable: true }
    const check = text => issue(engine, column, text)
    for (const v of ['0', '-0', '-0.000e-2', '+1.2300', '0001.23000e+000', '.00123e+3',
      '1e-2', '99999e-2', '999.', '100e-4', '999.9900', '1.23e2', '1e-' + '0'.repeat(1000) + '2']) {
      assert.equal(check(v), '', engine + '/' + type + ' ' + v)
    }
    for (const v of ['1.235', '1e-3', '1.001', '1.01e3', '1000', '.000001', '1e' + '9'.repeat(1000),
      '1e-' + '9'.repeat(1000)]) assert.match(check(v), /精度/, engine + '/' + type + ' ' + v)
    for (const v of ['1.2e', '.', '1.1x']) assert.match(check(v), /有效数值/)
    assert.equal(check('-1.20e+2') === '', type !== 'DECIMAL UNSIGNED')
    assert.equal(validateField(engine, { column, kind: 'null', text: '' }), '')
    assert.equal(validateField(engine, { column, kind: 'default', text: '' }), '')
  }
  for (const [size, scale, good, bad] of [
    [25, 6, '9007199254740993123.4567890', '9007199254740993123.4567891'],
    [2, 2, '.12', '1'], [8, 0, '123.000', '1.1'], [8, 0, '123e2', '100000000'],
  ]) {
    const column = { type: 'NUMERIC', jdbcType: 2, size, scale }
    assert.equal(issue('postgresql', column, good), '')
    assert.match(issue('postgresql', column, bad), /精度/)
  }
})

test('missing, mismatched or sentinel numeric metadata never implies scale 0', () => {
  for (const [engine, type, jdbcType, size, scale] of [
    ['postgresql', 'numeric', 2, 0, 0], ['highgo', 'numeric', 2, 131089, 0], ['postgresql', 'numeric', 2, 5, null],
    ['postgresql', 'numeric', 2, 5, -1], ['postgresql', 'numeric', 2, 5, 6], ['postgresql', 'numeric', 2, 5],
    ['yashandb', 'NUMBER', 2, 0, -127], ['mysql', 'DOUBLE', 8, 10, 2], ['mysql', 'DECIMAL', 8, 10, 2],
    ['h2', 'DECFLOAT', 2, 10, 0], ['h2', 'NUMERIC', 2, 100001, 0], ['h2', 'DECIMAL', 3, 5, 0.5],
    ['sqlite', 'DECIMAL', 3, 5, 2], ['sqlserver', 'DECIMAL', 3, 5, 2],
  ]) assert.equal(issue(engine, { type, jdbcType, size, scale }, '123456789.123456789'), '', engine + '/' + type)
  const unsigned = { type: 'DECIMAL UNSIGNED', jdbcType: 3, size: 10 }
  for (const v of ['-0.00', '1.123456789', '1e-20']) assert.equal(issue('mysql', unsigned, v), '')
  assert.match(issue('mysql', unsigned, '-1e-20'), /负数/)
})

test('declared time precision rejects nonzero fractional loss including offset times', () => {
  for (const [engine, type, jdbcType] of [
    ['h2', 'TIME', 92], ['h2', 'TIMESTAMP', 93], ['h2', 'TIME WITH TIME ZONE', 2013], ['h2', 'TIMESTAMP WITH TIME ZONE', 2014],
    ['postgresql', 'timetz', 92], ['postgresql', 'timestamptz', 93], ['highgo', 'time', 92], ['highgo', 'timestamp', 93],
    ['mysql', 'TIME', 92], ['mysql', 'DATETIME', 93], ['mysql', 'TIMESTAMP', 93],
  ]) {
    for (const scale of [0, 3, 6]) {
      const column = { type, jdbcType, scale }
      const prefix = [93, 2014].includes(jdbcType) ? '2025-03-21 ' : ''
      const stamp = prefix + '12:34:56.' + '1'.repeat(scale)
      const zone = jdbcType >= 2013 || type.endsWith('tz') ? '+08:00' : ''
      assert.equal(issue(engine, column, stamp + '00' + zone), '', engine + '/' + type)
      assert.match(issue(engine, column, stamp + '01' + zone), /秒/, engine + '/' + type)
    }
  }
  for (const [engine, type, jdbcType, scale] of [
    ['mysql', 'DATETIME', 93, null], ['mysql', 'TIMESTAMP', 93], ['postgresql', 'timestamp', 93, 7],
    ['h2', 'TIMESTAMP', 93, 10], ['h2', 'TIMESTAMP', 92, 0], ['mysql', 'DATETIME', 93, -1],
    ['sqlite', 'TIMESTAMP', 93, 0], ['sqlserver', 'DATETIME', 93, 0],
  ]) assert.equal(issue(engine, { type, jdbcType, scale }, '2025-03-21 14:15:16.123456789'), '', engine + '/' + type)
})

test('a lossy cell leaves batch paste, fill and undo state untouched', () => {
  const columns = [
    { name: 'id', type: 'INTEGER', jdbcType: 4, primaryKey: true },
    { name: 'amount', type: 'DECIMAL', jdbcType: 3, size: 5, scale: 2 },
    { name: 'stamp', type: 'TIMESTAMP', jdbcType: 93, scale: 0 },
  ]
  const stamp = '2025-03-21 14:15:16'
  const rows = [['1', '1.20', stamp], ['2', '2.30', stamp]]
  const draft = new GridDraft({ engine: 'h2', table: { type: 'TABLE', name: 'EXACT_DATA', schema: 'PUBLIC' },
    columns, result: { columns, rows }, sessionId: 's', inTransaction: false })
  const initial = draft.current
  assert.throws(() => draft.paste(0, [1, 2], '1.23\t' + stamp + '\n1.234\t' + stamp), /第 2 行.*amount.*精度/)
  assert.throws(() => draft.fill([0, 1], 2, { kind: 'value', text: stamp + '.5' }), /stamp.*秒/)
  assert.equal(draft.current, initial)
  assert.equal(draft.canUndo, false)
  draft.paste(0, [1, 2], '12300e-4\t' + stamp + '.000')
  assert.deepEqual(draft.plan().request.edits[0].rows[0].slice(0, 2), ['12300e-4', stamp + '.000'])
  draft.undo()
  assert.equal(draft.current, initial)
})
