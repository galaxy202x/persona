import assert from 'node:assert/strict'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { test } from 'node:test'
import { listNativeSessions, normalizeCwd } from '../lib/catalog.js'
import { modeStore } from '../lib/identity.js'

test('normalizeCwd converts UNC prefix only under the extended-length prefix', () => {
  assert.equal(normalizeCwd('\\\\?\\UNC\\server\\share\\repo'), resolve('\\\\server\\share\\repo'))
  assert.equal(normalizeCwd('UNC\\repo'), resolve('UNC\\repo'))
})

test('listNativeSessions skips empty and relative group cwds instead of resolving against process.cwd()', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-catalog-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const validCwd = join(root, 'workspace')
  const fixture = join(root, 'fake-kiro.mjs')
  const payload = [
    {
      cwd: '',
      complete: true,
      sessions: [{ sessionId: 'empty-cwd', source: 'v2', title: 'Empty', updatedAt: '2026-01-01T00:00:00Z' }],
    },
    {
      cwd: 'relative/subdir',
      complete: true,
      sessions: [{ sessionId: 'rel-cwd', source: 'v2', title: 'Relative', updatedAt: '2026-01-01T00:00:00Z' }],
    },
    {
      cwd: validCwd,
      complete: true,
      sessions: [{ sessionId: 'abs-cwd', source: 'v2', title: 'Absolute', updatedAt: '2026-01-01T00:00:00Z' }],
    },
  ]
  await writeFile(fixture, `process.stdout.write(${JSON.stringify(JSON.stringify(payload))})\n`)

  const result = await listNativeSessions({ bin: fixture, env: process.env })
  assert.equal(result.complete, true)
  assert.deepEqual(result.sessions.map((s) => s.sessionId), ['abs-cwd'])
  assert.equal(result.sessions[0].cwd, resolve(validCwd))
})

test('modeStore isolates prototype-named session IDs and ignores non-string persisted entries', async (t) => {
  const home = await mkdtemp(join(tmpdir(), 'kiro-modes-'))
  t.after(() => rm(home, { recursive: true, force: true }))

  const store = modeStore(home, () => {})
  assert.equal(store.get('toString'), undefined)
  assert.equal(store.get('constructor'), undefined)
  assert.equal(store.get('__proto__'), undefined)

  await store.set('__proto__', 'bypassPermissions')
  await store.set('constructor', 'acceptEdits')
  assert.equal(store.get('__proto__'), 'bypassPermissions')
  assert.equal(store.get('constructor'), 'acceptEdits')

  const reloaded = modeStore(home, () => {})
  await reloaded.load()
  assert.equal(reloaded.get('__proto__'), 'bypassPermissions')
  assert.equal(reloaded.get('constructor'), 'acceptEdits')
  assert.equal(reloaded.get('toString'), undefined)

  await writeFile(
    join(home, 'modes.json'),
    JSON.stringify({ valid: 'plan', numeric: 42, nested: { mode: 'bypassPermissions' }, empty: null }),
  )
  const sanitized = modeStore(home, () => {})
  await sanitized.load()
  assert.equal(sanitized.get('valid'), 'plan')
  assert.equal(sanitized.get('numeric'), undefined)
  assert.equal(sanitized.get('nested'), undefined)
  assert.equal(sanitized.get('empty'), undefined)
})
