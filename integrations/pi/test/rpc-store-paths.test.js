import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { inspectSessionFile } from '../lib/rpc/store.js'

test('inspectSessionFile accepts valid pending session files under symlinked roots and ..-prefixed basenames', (t) => {
  const base = mkdtempSync(join(tmpdir(), 'persona-pi-store-paths-'))
  t.after(() => rmSync(base, { recursive: true, force: true }))

  // Create a symlinked parent pointing to a real directory (mirrors macOS /var -> /private/var
  // or a symlinked home/data directory).
  const realRoot = join(base, 'real-home')
  const linkRoot = join(base, 'link-home')
  mkdirSync(join(realRoot, 'sessions'), { recursive: true })
  symlinkSync(realRoot, linkRoot)

  const sessionsRootViaLink = join(linkRoot, 'sessions')
  const realSessionsRoot = realpathSync(sessionsRootViaLink)

  // 1) Pending file whose session directory does not exist yet, accessed through the symlinked root.
  const pendingUncreated = join(sessionsRootViaLink, 'sess-pending-1', 'chat.jsonl')
  const res1 = inspectSessionFile('sess-pending-1', pendingUncreated, sessionsRootViaLink)
  assert.equal(res1.kind, 'pending')
  assert.equal(res1.persisted, false)
  assert.equal(res1.path, join(realSessionsRoot, 'sess-pending-1', 'chat.jsonl'))

  // 2) Pending file in a nested not-yet-created subdirectory under the symlinked root.
  mkdirSync(join(realRoot, 'sessions', 'sess-pending-2'), { recursive: true })
  const pendingNested = join(sessionsRootViaLink, 'sess-pending-2', 'sub', 'chat.jsonl')
  const res2 = inspectSessionFile('sess-pending-2', pendingNested, sessionsRootViaLink)
  assert.equal(res2.kind, 'pending')
  assert.equal(res2.persisted, false)
  assert.equal(res2.path, join(realSessionsRoot, 'sess-pending-2', 'sub', 'chat.jsonl'))

  // 3) Valid file inside the session directory whose basename starts with "..".
  const dotDotId = 'sess-dotdot'
  const dotDotDir = join(realRoot, 'sessions', dotDotId)
  mkdirSync(dotDotDir, { recursive: true })
  const dotDotFile = join(dotDotDir, '..session.jsonl')
  writeFileSync(dotDotFile, `${JSON.stringify({ type: 'session', version: 3, id: dotDotId })}\n`)
  const res3 = inspectSessionFile(dotDotId, dotDotFile, sessionsRootViaLink)
  assert.equal(res3.kind, 'persisted')
  assert.equal(res3.persisted, true)
  assert.equal(res3.path, realpathSync(dotDotFile))

  // 4) Symlinked intermediate session directory escaping outside sessionsRoot is still rejected
  // even when the child subdirectory does not exist yet.
  const outside = join(base, 'outside')
  mkdirSync(outside, { recursive: true })
  symlinkSync(outside, join(realRoot, 'sessions', 'sess-escaped'))
  assert.throws(
    () => inspectSessionFile('sess-escaped', join(sessionsRootViaLink, 'sess-escaped', 'missing-sub', 'chat.jsonl'), sessionsRootViaLink),
    (err) => err.code === 'bad_request',
  )
})
