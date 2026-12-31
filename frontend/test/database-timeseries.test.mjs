import assert from 'node:assert/strict'
import test from 'node:test'
import { lineLimit, metricShape, rangeSQL, sampleLimit, seriesData, seriesTime } from '../src/database/timeSeries.ts'
import { formatJdbc, parseJdbc } from '../src/database/jdbc.ts'
import { splitSQL } from '../src/database/sqlScript.ts'

const table = { catalog: 'ws_dev', name:'turbines', type:'SUPER TABLE', schema:'' }
const cols = [
  {name:'ts', jdbcType:93, comment:'TIME'}, {name:'pressure', jdbcType:8},
  {name:'location', jdbcType:4, comment:'TAG'}, {name:'device', jdbcType:12, comment:'TAG'},
]
const start = Date.UTC(2026,11,31,8), end = start + 2000
const source = { table, value:'pressure', start, end }

test('time series JDBC presets use real WebSocket and table model protocols, never accept tree mode', () => {
  const td = { urlPrefix:'jdbc:TAOS-WS://',engine:'tdengine',id:'tdengine@3.10.1',port:6041, kind:'native' }
  const io = { urlPrefix:'jdbc:iotdb://',engine:'iotdb',id:'iotdb@2.0.12',port:6667, kind:'native' }
  const drivers = [td,io]
  for (const d of drivers) {
    const address = {driver:d, database:'ws_dev', host:'localhost', port:d.port, ssl:false, options:undefined}
    const url = formatJdbc(address,d)
    assert.equal(url,d.urlPrefix + 'localhost:' + d.port + '/ws_dev' + (d===io?'?sql_dialect=table':''))
    assert.deepEqual(parseJdbc(url,drivers),address)
  }
  assert.throws(()=>parseJdbc('jdbc:iotdb://localhost/ws_dev?sql_dialect=tree',drivers),/表模型/)
  assert.throws(()=>parseJdbc('jdbc:TAOS-WS://localhost/ws_dev?password=secret',drivers))
  assert.equal(splitSQL('SHOW CREATE TABLE turbines;', 'iotdb')[0].write,false)
  assert.equal(splitSQL('SHOW CREATE TABLE turbines; DELETE FROM t', 'iotdb')[1].write,true)
})

test('time ranges are half-open, grouped by physical TDengine child or all IoTDB tags', () => {
  const shape = metricShape('tdengine', table, cols)
  assert.deepEqual(shape.metrics,['pressure'])
  assert.equal(rangeSQL({...source,engine:'tdengine',shape}),
    "SELECT CAST(`ts` AS BIGINT), `pressure`, tbname FROM `ws_dev`.`turbines` WHERE `ts` >= '2026-12-31T08:00:00.000Z' AND `ts` < '2026-12-31T08:00:02.000Z' ORDER BY `ts` DESC LIMIT 601")
  assert.doesNotMatch(rangeSQL({...source,engine:'tdengine',shape:{...shape,childTable:false}}), /tbname/)
  const io = metricShape('iotdb',table,[{name:'time',jdbcType:93,comment:'TIME'},...cols.slice(1)])
  assert.equal(rangeSQL({...source,engine:'iotdb',shape:io}),
    'SELECT CAST("time" AS INT64), "pressure", "location", "device" FROM "ws_dev"."turbines" WHERE "time" >= 2026-12-31T08:00:00.000+00:00 AND "time" < 2026-12-31T08:00:02.000+00:00 ORDER BY "time" DESC LIMIT 601')
  assert.match(rangeSQL({...source,engine:'iotdb',table:{...table,name:'q".x'},shape:io}), /"q""\.x"/)
  for (const patch of [{start:end},{end:NaN},{value:'other'}, {engine:'mysql'}, {table:{...table,name:'bad\\'}}])
    assert.throws(()=>rangeSQL({...source,engine:'iotdb',shape:io,...patch}))
  assert.throws(()=>metricShape('iotdb',table,[]),/时间列/)
  assert.throws(()=>metricShape('iotdb',table,cols.slice(0,1)),/数值字段/)
})

test('epoch resolution preserves the selected millisecond for ms, us and ns and rejects ambiguous ranges', () => {
  for(const suffix of ['','456','999999']) assert.equal(seriesTime(String(start)+suffix,start,end),start)
  for(const value of [null, '2026-12-31', String(end), String(start-1)]) assert.throws(()=>seriesTime(value,start,end))
  assert.throws(()=>seriesTime('1000',0,2000),/精度/)
})

test('bounded series retain raw numbers and distinguish null and composite tags without joining separate devices',()=>{
  const row = (t,v,...tags) => [String(start+t),v,...tags]
  const r = seriesData([row(3,'9','a','b'),row(2,'8','a / b'),row(1,'1.250','a','b'),
    row(1,'3',null),row(1,'4','NULL'),row(1,null),row(1,'NaN')],start,end)
  assert.equal(r.lines.length,4)
  assert.equal(r.lines[0].points[0].raw,'1.250')
  assert.deepEqual([r.min,r.max,r.missing],[1.25,9,2])
  const points=Array.from({length:sampleLimit+1},(_,i)=>row(1,'8',String(i)))
  const full=seriesData(points,start,end)
  assert.equal(full.lines.length,lineLimit)
  assert.equal(full.omitted,sampleLimit-lineLimit)
  assert.ok(full.more)
})
