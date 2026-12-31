import type { Column } from './api'

// A YashanDB DATE retains the clock through whole seconds. JDBC may expose
// that same column as Types.DATE or Types.TIMESTAMP. Avoid implicit parsing
// through NLS_DATE_FORMAT in filters, copied INSERTs and column defaults.
function timestampText(value: string, date: boolean, scale?: number | null) {
  const match = /^(\d{4}-\d\d-\d\d)(?:[ T]((?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d)(?:\.(\d{1,9}))?)?$/.exec(value)
  if (!match || match[1].startsWith('0000') || !Number.isFinite(Date.parse(match[1])) ||
      new Date(match[1]).toISOString().slice(0, 10) !== match[1])
    throw new Error('请填写有效日期 YYYY-MM-DD 或日期时间 YYYY-MM-DD HH:mm:ss')
  const fraction = (match[3] ?? '').replace(/0+$/, '')
  if (date && fraction) throw new Error('崖山 DATE 只保留到秒，请移除小数秒')
  if (scale != null && scale >= 0 && fraction.length > scale)
    throw new Error('小数秒精度不能超过 ' + scale + ' 位')
  if (date && !match[2]) return match[1]
  return match[1] + ' ' + (match[2] ?? '00:00:00') + (fraction ? '.' + fraction : '')
}

export function yashanDateSQL(value: string, date: boolean, scale?: number | null) {
  const text = timestampText(value, date, scale)
  return (text.length === 10 ? "DATE '" : "TIMESTAMP '") + text + "'"
}

// YashanDB rejects a zone suffix in a TIMESTAMP literal. Use an explicit
// format model so NLS settings cannot change the instant being compared.
export function yashanZonedSQL(value: string, scale?: number | null) {
  const match = /^(.{19,29}?) ?(Z|[+-](?:0\d|1[0-5])(?::?[0-5]\d)?)$/.exec(value)
  if (!match) throw new Error('请填写带时区的时间戳，例如 2025-03-21 14:15:16.123 +05:45')
  const text = timestampText(match[1], false, scale)
  const zone = match[2] === 'Z' ? '+00:00' : match[2]
  const offset = zone.slice(0, 3) + ':' + (zone.length > 3 ? zone.slice(-2) : '00')
  const format = text.includes('.') ? 'YYYY-MM-DD HH24:MI:SS.FF' : 'YYYY-MM-DD HH24:MI:SS'
  return "TO_TIMESTAMP_TZ('" + text + ' ' + offset + "', '" + format + " TZH:TZM')"
}

export function yashanLob(column: Column) {
  return [2004, 2005, 2011].includes(column.jdbcType) || /^(?:BLOB|N?CLOB)\b/i.test(column.type)
}

export function yashanTypedLiteral(column: Column, value: string) {
  const type = (column.type || '').toUpperCase()
  // Empty character literals become NULL. Do not silently turn an empty
  // LOB into a database NULL in an exported INSERT or a WHERE condition.
  if (!value) throw new Error('崖山默认模式下无法用空字符串字面量保留空值，请核对 NULL 与空对象')
  if (/^TIMESTAMP(?:\(\d+\))? WITH TIME ZONE$/.test(type) || column.jdbcType === 2014)
    return yashanZonedSQL(value, column.scale)
  if (type === 'DATE' || /^TIMESTAMP(?:\(\d+\))?(?: WITH LOCAL TIME ZONE)?$/.test(type) || column.jdbcType === 91)
    return yashanDateSQL(value, type === 'DATE' || column.jdbcType === 91, column.scale)
  if ([-2, -3, -4, 2004].includes(column.jdbcType) || /^(?:RAW|BLOB|BINARY|VARBINARY)\b/.test(type)) {
    if (!/^0x(?:[\da-f]{2})*$/i.test(value)) throw new Error('二进制字段不是完整的十六进制数据')
    if (value.length === 2) throw new Error('空二进制值无法用 HEXTORAW 无损表示，请核对 NULL 与空对象')
    return "HEXTORAW('" + value.slice(2) + "')"
  }
}
