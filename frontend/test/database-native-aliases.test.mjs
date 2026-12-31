import test from 'node:test'
import assert from 'node:assert/strict'
import { connectionTemplate, nativeEngine, profileEngine, sqlEngine } from '../src/database/engineTemplate.ts'
import { connectionDefaults, connectionEngineName } from '../src/database/connection.ts'
import { templatesFor } from '../src/database/sqlTemplates.ts'
import { nativeStatement } from '../src/database/nativeCommands.ts'

for (const [id, name, client, port, read, write] of [
  ['valkey', 'Valkey', 'redis', 6379, 'GET foo', 'DEL foo'],
  ['opensearch', 'OpenSearch', 'elasticsearch', 9200, 'GET /_cluster/health', 'DELETE /index']
]) test(name + ' retains profile identity while sharing native syntax and safety', () => {
  const p = { engine: id, driverId: id + '@builtin' }
  assert.equal(profileEngine(p), id)
  assert.equal(connectionEngineName(p), name)
  assert.equal(nativeEngine(id), true)
  assert.equal(connectionTemplate(id).tls, true)
  assert.equal(connectionDefaults(id).port, port)
  assert.equal(sqlEngine(p), client)
  assert.deepEqual(templatesFor(id), templatesFor(client))
  assert.equal(nativeStatement(sqlEngine(p), read).write, false)
  assert.equal(nativeStatement(sqlEngine(p), write).write, true)
})
