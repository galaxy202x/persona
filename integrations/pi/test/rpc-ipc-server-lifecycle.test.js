import { test } from 'node:test'
import assert from 'node:assert/strict'
import { existsSync, mkdtempSync, realpathSync, rmSync } from 'node:fs'
import { createConnection } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createBridgeIpcServer } from '../lib/rpc/ipc-server.js'

function freshDir(t, prefix = 'ipc-life-') {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), prefix)))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  return dir
}

function canConnect(socketPath) {
  return new Promise((resolve) => {
    const sock = createConnection(socketPath)
    const done = (ok) => {
      sock.destroy()
      resolve(ok)
    }
    sock.once('connect', () => done(true))
    sock.once('error', () => done(false))
  })
}

test('close() called while start() is binding settles start(), closes server, and removes socket', async (t) => {
  const socketDir = freshDir(t)
  const srv = createBridgeIpcServer({ socketDir, handlers: {} })
  t.after(async () => { await srv.close() })

  const starting = srv.start().then(
    (v) => ({ status: 'resolved', value: v }),
    (e) => ({ status: 'rejected', error: e }),
  )
  // Close synchronously while srv.listen() is still pending.
  await srv.close()

  const outcome = await Promise.race([
    starting,
    new Promise((resolve) => setTimeout(() => resolve({ status: 'hung' }), 1_000)),
  ])
  assert.notEqual(outcome.status, 'hung', 'start() must settle instead of hanging when interrupted by close()')
  assert.equal(outcome.status, 'rejected', 'start() interrupted by close() must reject rather than resolve a dead server')
  assert.equal(existsSync(srv.socketPath), false, 'socket file must not linger after close() during start()')
  assert.equal(await canConnect(srv.socketPath), false, 'no leaked server may still listen after close() during start()')
})

test('close() clears issued tokens and sessionTokens so pre-close tokens are rejected', async (t) => {
  const socketDir = freshDir(t)
  const srv = createBridgeIpcServer({ socketDir, handlers: {} })
  t.after(async () => { await srv.close() })

  await srv.start()
  const token = srv.issueToken('sess-1', { epoch: 1 })
  assert.equal(srv.tokenCount, 1)
  assert.equal(srv.authenticate({ token, session_id: 'sess-1' }).ok, true)

  await srv.close()
  assert.equal(srv.tokenCount, 0, 'close() must clear all issued tokens')
  assert.equal(srv.authenticate({ token, session_id: 'sess-1' }).ok, false, 'pre-close token must fail authentication')

  // Even after restarting the same instance, pre-close tokens must remain invalid.
  await srv.start()
  assert.equal(srv.authenticate({ token, session_id: 'sess-1' }).ok, false, 'pre-close token must not survive restart')
})

test('concurrent close() calls coalesce cleanly and allow clean restart', async (t) => {
  const socketDir = freshDir(t)
  const srv = createBridgeIpcServer({ socketDir, handlers: {} })
  t.after(async () => { await srv.close() })

  await srv.start()
  assert.equal(await canConnect(srv.socketPath), true)
  await Promise.all([srv.close(), srv.close(), srv.close()])
  assert.equal(existsSync(srv.socketPath), false)
  assert.equal(await canConnect(srv.socketPath), false)

  // Calling start() concurrently with close() must end cleanly listening.
  await srv.start()
  const closing = srv.close()
  const restarting = srv.start()
  await Promise.all([closing, restarting])
  assert.equal(existsSync(srv.socketPath), true)
  assert.equal(await canConnect(srv.socketPath), true)
})

test('seeded interleaving: arbitrary start()/close()/issueToken() sequences never hang, leak sockets, or retain pre-close tokens', async (t) => {
  const socketDir = freshDir(t)
  const srv = createBridgeIpcServer({ socketDir, handlers: {} })
  t.after(async () => { await srv.close() })

  // Deterministic PRNG (mulberry32).
  let seed = 0x7a5c3e19
  const nextRand = () => {
    seed = (seed + 0x6d2b79f5) | 0
    let z = Math.imul(seed ^ (seed >>> 15), 1 | seed)
    z ^= z + Math.imul(z ^ (z >>> 7), 61 | z)
    return ((z ^ (z >>> 14)) >>> 0) / 4294967296
  }

  const retiredTokens = []
  for (let round = 0; round < 20; round++) {
    const mode = Math.floor(nextRand() * 4)
    if (mode === 0) {
      // start() immediately interrupted by close()
      const tok = srv.issueToken(`s-${round}`, { epoch: round })
      retiredTokens.push({ token: tok, session_id: `s-${round}` })
      const pStart = srv.start().catch(() => 'rejected')
      const pClose = srv.close()
      const res = await Promise.race([
        Promise.all([pStart, pClose]),
        new Promise((_, reject) => setTimeout(() => reject(new Error(`round ${round} hung`)), 1_000)),
      ])
      assert.ok(res)
      assert.equal(srv.tokenCount, 0, `round ${round}: tokens leaked across close()`)
      assert.equal(await canConnect(srv.socketPath), false, `round ${round}: socket leaked after close()`)
    } else if (mode === 1) {
      // double start() + double close()
      const p1 = srv.start().catch(() => 'rejected')
      const p2 = srv.start().catch(() => 'rejected')
      const c1 = srv.close()
      const c2 = srv.close()
      await Promise.race([
        Promise.all([p1, p2, c1, c2]),
        new Promise((_, reject) => setTimeout(() => reject(new Error(`round ${round} hung`)), 1_000)),
      ])
      assert.equal(srv.tokenCount, 0)
      assert.equal(await canConnect(srv.socketPath), false)
    } else if (mode === 2) {
      // start(), issue token, close() + immediate restart
      await srv.start()
      const tok = srv.issueToken(`s-${round}`, { epoch: round })
      retiredTokens.push({ token: tok, session_id: `s-${round}` })
      const c = srv.close()
      const r = srv.start()
      await Promise.all([c, r])
      assert.equal(await canConnect(srv.socketPath), true, `round ${round}: restart failed to listen`)
      for (const old of retiredTokens) {
        assert.equal(srv.authenticate(old).ok, false, `round ${round}: pre-close token survived restart`)
      }
      await srv.close()
    } else {
      // start(), verify live, then concurrent close()
      await srv.start()
      const tok = srv.issueToken(`s-${round}`, { epoch: round })
      assert.equal(srv.authenticate({ token: tok, session_id: `s-${round}` }).ok, true)
      retiredTokens.push({ token: tok, session_id: `s-${round}` })
      await Promise.all([srv.close(), srv.close()])
      assert.equal(srv.tokenCount, 0)
      assert.equal(await canConnect(srv.socketPath), false)
    }
  }
})
