import test from 'node:test'
import assert from 'node:assert/strict'
import { formatJdbc, parseJdbc } from '../src/database/jdbc.ts'

function driver(engine, port, protocol = engine, optionNames = []) {
  const urlPrefix = ['h2', 'sqlite'].includes(engine) ? 'jdbc:' + protocol + ':' : 'jdbc:' + protocol + '://'
  return { engine, port, id: engine + '@' + protocol, urlPrefix, optionNames, kind: 'native' }
}
const mysql = driver('mysql', 3306, 'mysql', ['serverTimezone', 'useUnicode', 'characterEncoding'])
const pg = driver('postgresql', 5432, 'postgresql', ['ApplicationName', 'currentSchema'])
const mssql = driver('sqlserver', 1433, 'sqlserver', ['applicationName', 'loginTimeout'])
const maria = driver('mariadb', 3306, 'mariadb', ['connectTimeout'])
const doris = driver('doris', 9030, 'mysql', ['serverTimezone'])
const flight = driver('doris', 8070, 'arrow-flight-sql', ['threadPoolSize'])
const tidb = driver('tidb', 4000, 'mysql', ['serverTimezone'])
const hive = driver('hive', 10000, 'hive2', ['fetchSize'])
const gbase = driver('gbase', 9088, 'gbasedbt-sqli', ['CLIENT_LOCALE', 'DB_LOCALE'])
const iris = driver('iris', 1972, 'IRIS')
const h2 = driver('h2', 0, 'h2', ['MODE'])
const sqlite = driver('sqlite', 0, 'sqlite', ['foreign_keys'])
const drivers = [mysql, pg, mssql, maria, doris, flight, tidb, hive, iris, h2, sqlite, driver('db2', 50000), { ...driver('oracle', 1521), urlPrefix: 'jdbc:oracle:thin:@//' },
  driver('dm', 5236), gbase, driver('shenzhou', 2003, 'oscar'),
  driver('vastbase', 5432), driver('gaussdb', 5432), driver('kingbase', 54321, 'kingbase8'), driver('opengauss', 5432),
  driver('oceanbase', 2881), driver('starrocks', 9030), driver('clickhouse', 8123)]

test('a pinned generic driver survives the addition of a matching product prefix', () => {
  for (const [engine, protocol] of [['highgo', 'highgo'], ['yashandb', 'yasdb'], ['iotdb', 'iotdb'], ['tdengine', 'TAOS-WS']]) {
    const product = driver(engine, 8080, protocol)
    const local = { ...driver('generic', 5433, protocol), id: 'generic@vendor', kind: 'custom' }
    const url = local.urlPrefix + 'example.test:5433/books'
    const selected = parseJdbc(url, [product, local], local)
    assert.equal(selected.driver, local)
    assert.equal(formatJdbc(selected, selected.driver), url)
    assert.equal(parseJdbc(url, [product, local], product).driver, product)
  }
})

test('SQL Server JDBC address fills a complete endpoint and preserves the separate login', () => {
  const result = parseJdbc('jdbc:sqlserver://localhost:1433;database=demo_schema;encrypt=false', drivers, mysql)
  assert.deepEqual(result, { driver: mssql, host: 'localhost', port: 1433, database: 'demo_schema', ssl: false, options: undefined })
  const normalized = formatJdbc({ ...result, user: 'demo', password: 'must-not-appear' }, mssql)
  assert.equal(normalized, 'jdbc:sqlserver://localhost:1433;databaseName=demo_schema;encrypt=false')
  assert.deepEqual(parseJdbc(normalized, drivers), result)
  const extra = parseJdbc('jdbc:sqlserver://db1;DatabaseName=demo;encrypt=true;trustServerCertificate=false;ApplicationName=Work Studio;loginTimeout=8;', drivers)
  assert.deepEqual(extra.options, { applicationName: 'Work Studio', loginTimeout: '8' })
  assert.equal(extra.ssl, true)
  assert.equal(extra.port, 1433)
  assert.deepEqual(parseJdbc(formatJdbc(extra, mssql), drivers), extra)
})

test('prefix detection preserves compatible engines, alternate protocols and installed driver choices', () => {
  const custom = { ...pg, kind: 'custom', id: 'postgresql@custom', port: 5678 }
  const from = 'jdbc:mysql://demo/db?useSSL=false&serverTimezone=Asia%2FShanghai'
  for (const chosen of [mysql, tidb, doris]) {
    const endpoint = parseJdbc(from, drivers, chosen)
    assert.equal(endpoint.driver, chosen)
    assert.equal(endpoint.port, chosen.port)
    assert.equal(endpoint.options.serverTimezone, 'Asia/Shanghai')
  }
  assert.equal(parseJdbc('jdbc:arrow-flight-sql://demo?useEncryption=true', drivers, doris).driver, flight)
  const pgAddress = parseJdbc('jdbc:postgresql://[::1]/db?ApplicationName=Work+Studio&currentSchema=demo%2Cpublic&sslmode=verify-full', [...drivers, custom], custom)
  assert.equal(pgAddress.driver, custom)
  assert.equal(pgAddress.port, 5678)
  assert.equal(pgAddress.host, '::1')
  assert.equal(pgAddress.ssl, true)
  assert.deepEqual(pgAddress.options, { ApplicationName: 'Work Studio', currentSchema: 'demo,public' })
  const mariaAddress = parseJdbc('jdbc:mariadb://db:3307/app?connectTimeout=3000', drivers)
  assert.deepEqual(mariaAddress.options, { connectTimeout: '3000' })
  for (const [d, address, expected] of [
    [gbase, 'jdbc:gbasedbt-sqli://host:9088/mydb:CLIENT_LOCALE=zh_cn.utf8;DB_LOCALE=zh_cn.utf8', { CLIENT_LOCALE: 'zh_cn.utf8', DB_LOCALE: 'zh_cn.utf8' }],
    [flight, 'jdbc:arrow-flight-sql://fe:8070?useEncryption=true&threadPoolSize=3', { threadPoolSize: '3' }],
    [hive, 'jdbc:hive2://host:10000/default;fetchSize=50;ssl=true', { fetchSize: '50' }],
  ]) {
    const parsed = parseJdbc(address, drivers)
    assert.deepEqual(parsed.options, expected)
    assert.deepEqual(parseJdbc(formatJdbc(parsed, d), drivers, d), parsed)
  }
  assert.deepEqual(parseJdbc('jdbc:sqlserver://db;applicationName=Test', [{ ...mssql, optionNames: undefined }]).options, { applicationName: 'Test' })
})

test('unlisted JDBC properties keep their spelling through paste, edit and round trip', () => {
  for (const spelling of ['allowPublicKeyRetrieval', 'allowpublickeyretrieval']) {
    const parsed = parseJdbc('jdbc:mysql://127.0.0.1:3306/devdb?sslMode=DISABLED&' + spelling + '=true&vendor.My-Flag=a%26b%3D2&cachePrepStmts=true', drivers)
    assert.deepEqual(parsed.options, { allowPublicKeyRetrieval: 'true', 'vendor.My-Flag': 'a&b=2', cachePrepStmts: 'true' })
    assert.deepEqual(parseJdbc(formatJdbc(parsed, mysql), drivers), parsed)
  }
  const local = { ...driver('generic', 4321, 'vendor'), optionNames: undefined }
  const address = parseJdbc('jdbc:vendor://db/test?serverMode=Mixed+case', [local])
  assert.deepEqual(address.options, { serverMode: 'Mixed case' })
  assert.deepEqual(parseJdbc(formatJdbc(address, local), [local]), address)
})

test('JDBC limits use the worker property count and UTF-8 byte length, independent of suggestions', () => {
  const url = 'jdbc:mysql://host/db?' + Array.from({ length: 128 }, (_, i) => 'custom' + i + '=on').join('&')
  assert.equal(Object.keys(parseJdbc(url, drivers).options).length, 128)
  assert.throws(() => parseJdbc(url + '&extra=on', drivers), /128/)
  assert.throws(() => parseJdbc('jdbc:mysql://host/db?myFlag=' + '中'.repeat(171), drivers), /myFlag/)
})

test('all built-in single-host protocols round trip the database, TLS, port and extra options', () => {
  for (const d of drivers) {
    if (!d.port) continue
    const fields = { host: '::1', database: d === iris ? '%SYS' : '测试库', port: d.port }
    const modes = ['dm', 'gbase', 'shenzhou'].includes(d.engine) ? [false] : [false, true]
    for (const ssl of modes) {
      const expected = { driver: d, ...fields, ssl, options: undefined }
      const url = formatJdbc(expected, d)
      assert.deepEqual(parseJdbc(url, drivers, d), expected, url)
    }
  }
  for (const [d, database, options] of [[sqlite, ':memory:', { foreign_keys: 'true' }], [h2, ':memory:', { MODE: 'MySQL' }],
    [sqlite, 'db.db'], [h2, 'C:\\path with spaces\\demo']]) {
    const expected = { driver: d, host: '', port: 0, ssl: false, database, options }
    assert.deepEqual(parseJdbc(formatJdbc(expected, d), drivers, d), expected)
  }
})

test('ambiguous endpoints, credentials, injected options and TLS downgrades are rejected', () => {
  for (const value of [
    'jdbc:other://host:42/db', 'jdbc:sqlserver://db;database=ab;databaseName=cd',
    'jdbc:mysql://username:password@db/db', 'jdbc:mysql://db:0/db', 'jdbc:mysql://db:65536/db',
    'jdbc:mysql://host/db?allowLoadLocalInfile=true', 'jdbc:sqlserver://db;TrustServerCertificate=true',
    'jdbc:sqlserver://db;password=123', 'jdbc:sqlserver://db;encrypt=false;encrypt=true',
    'jdbc:postgresql://db/db?sslmode=disable&ssl=true', 'jdbc:postgresql://db,db2/db',
    'jdbc:postgresql://db/db?ApplicationName=hi&applicationname=demo', 'jdbc:postgresql://db/db?badencoding=%f8',
    'jdbc:postgresql://db/db?sslrootcert=abc', 'jdbc:mysql://db/db?__proto__=test',
    'jdbc:mysql://db/db?extra=one&EXTRA=two', 'jdbc:mysql://db/db?extra=%0Atwo',
    'jdbc:mysql://db/db?vendor.apiKey=abc', 'jdbc:mysql://db/db?socketFactory=abc',
    'jdbc:mysql://db/db?autoDeserialize=true', 'jdbc:mysql://db/db?host=remote',
    'jdbc:h2:mem:demo;INIT=bad', 'jdbc:h2:tcp://remote/test', 'jdbc:sqlite:file:test.db?mode=rw',
  ]) assert.throws(() => parseJdbc(value, drivers), value)
})
