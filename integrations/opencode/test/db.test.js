import assert from 'node:assert/strict'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'

let caseId = 0

async function loadDbWithHooks(t, { bunSource, nodeSource }) {
  const id = ++caseId
  const bunUrl = `virtual:bun-sqlite-db-test?case=${id}`
  const nodeUrl = `virtual:node-sqlite-db-test?case=${id}`
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === 'bun:sqlite' && bunSource !== undefined) return { url: bunUrl, shortCircuit: true }
      if (specifier === 'node:sqlite' && nodeSource !== undefined) return { url: nodeUrl, shortCircuit: true }
      return nextResolve(specifier, context)
    },
    load(url, context, nextLoad) {
      if (url === bunUrl) return { format: 'module', shortCircuit: true, source: bunSource }
      if (url === nodeUrl) return { format: 'module', shortCircuit: true, source: nodeSource }
      return nextLoad(url, context)
    },
  })
  t.after(() => hooks.deregister())
  return await import(`../lib/db.js?case=${id}`)
}

test('openReadOnly closes the database handle if PRAGMA setup throws', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'opencode-db-pragma-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'opencode.db')
  writeFileSync(file, 'placeholder')

  const stateKey = `__opencodeDbState_${++caseId}`
  globalThis[stateKey] = { closed: 0, execs: [] }
  t.after(() => { delete globalThis[stateKey] })

  const { openReadOnly } = await loadDbWithHooks(t, {
    nodeSource: `
      export class DatabaseSync {
        constructor() {}
        exec(sql) {
          globalThis[${JSON.stringify(stateKey)}].execs.push(sql);
          if (sql.includes('query_only')) throw new Error('SQLITE_CORRUPT: malformed');
        }
        prepare() { return { all: () => [] }; }
        close() { globalThis[${JSON.stringify(stateKey)}].closed++; }
      }
    `,
  })

  await assert.rejects(() => openReadOnly(file), /SQLITE_CORRUPT/)
  assert.equal(globalThis[stateKey].closed, 1, 'db.close() must run when PRAGMA setup fails')
})

test('openReadOnly rethrows bun:sqlite open errors instead of falling back to node:sqlite', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'opencode-db-bun-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'opencode.db')
  writeFileSync(file, 'placeholder')

  const stateKey = `__opencodeDbBunState_${++caseId}`
  globalThis[stateKey] = { nodeFallbackCalled: false }
  t.after(() => { delete globalThis[stateKey] })

  const { openReadOnly } = await loadDbWithHooks(t, {
    bunSource: `
      export class Database {
        constructor() { throw new Error('bun-open-eacces'); }
      }
    `,
    nodeSource: `
      export class DatabaseSync {
        constructor() {
          globalThis[${JSON.stringify(stateKey)}].nodeFallbackCalled = true;
          throw new Error('node-fallback-masked-error');
        }
      }
    `,
  })

  await assert.rejects(() => openReadOnly(file), /bun-open-eacces/)
  assert.equal(globalThis[stateKey].nodeFallbackCalled, false, 'must not fall back to node:sqlite when bun:sqlite loaded')
})

test('openReadOnly opens a real SQLite database read-only and queries rows', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'opencode-db-real-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'opencode.db')
  const { DatabaseSync } = await import('node:sqlite')
  const seed = new DatabaseSync(file)
  seed.exec("CREATE TABLE t (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO t VALUES (1, 'ok');")
  seed.close()

  const { openReadOnly } = await import('../lib/db.js')
  const reader = await openReadOnly(file)
  t.after(() => reader.close())
  const rows = reader.all('SELECT id, name FROM t')
  assert.equal(rows.length, 1)
  assert.equal(rows[0].id, 1)
  assert.equal(rows[0].name, 'ok')
})
