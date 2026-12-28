import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { PaseoClient } from '../lib/paseo.js'

function fakeWs() {
  const ws = new EventEmitter()
  ws.sent = []
  ws.closedWith = []
  ws.local = false
  ws.sendResult = true
  ws.send = (text) => {
    ws.sent.push(text)
    return ws.sendResult
  }
  ws.close = (code, reason) => {
    ws.local = true
    ws.closedWith.push({ code, reason })
    ws.emit('close', code, reason)
  }
  return ws
}

function fakeHome(t) {
  const home = mkdtempSync(join(tmpdir(), 'ppaseo-client-'))
  t.after(() => rmSync(home, { recursive: true, force: true }))
  writeFileSync(join(home, 'paseo.pid'), JSON.stringify({ pid: process.pid, listen: '127.0.0.1:7001' }))
  return home
}

test('a stale dial settling after stop and restart is closed without disrupting the active connection', async (t) => {
  const home = fakeHome(t)
  const dials = []
  const client = new PaseoClient({
    home,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: () => new Promise((resolve) => dials.push(resolve)),
  })
  t.after(() => client.stop())

  let disconnects = 0
  client.on('disconnected', () => { disconnects++ })

  client.start()
  assert.equal(dials.length, 1)
  client.stop()
  client.start()
  assert.equal(dials.length, 2)

  const fresh = fakeWs()
  const stale = fakeWs()
  dials[1](fresh)
  await new Promise((r) => setImmediate(r))
  fresh.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'status', payload: { status: 'server_info', serverId: 's2' } },
  }))
  assert.equal(client.connected, true)

  const pending = client.request('ping_request', {}, { timeoutMs: 5000 })
  const reqId = JSON.parse(fresh.sent.at(-1)).message.requestId

  // Late dial from before stop/start settles now; it must be closed and ignored.
  dials[0](stale)
  await new Promise((r) => setImmediate(r))
  assert.equal(stale.closedWith.length, 1)
  assert.equal(client.connected, true)
  assert.equal(disconnects, 0)

  // The active connection's pending request still resolves normally.
  fresh.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'ping_response', payload: { requestId: reqId, ok: true } },
  }))
  assert.deepEqual(await pending, { requestId: reqId, ok: true })
})

test('request rejects immediately when ws.send returns false and guards duplicate requestIds', async (t) => {
  const home = fakeHome(t)
  const ws = fakeWs()
  const client = new PaseoClient({
    home,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: async () => ws,
  })
  t.after(() => client.stop())

  const ready = new Promise((resolve) => client.once('connected', resolve))
  client.start()
  await new Promise((r) => setImmediate(r))
  ws.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'status', payload: { status: 'server_info', serverId: 's1' } },
  }))
  await ready

  // Duplicate in-flight requestId must reject without stranding the original request.
  const first = client.request('perm_request', {}, { requestId: 'dup-1', timeoutMs: 5000 })
  await assert.rejects(
    client.request('perm_request', {}, { requestId: 'dup-1', timeoutMs: 5000 }),
    (err) => err.code === 'duplicate_request_id',
  )
  ws.emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'perm_response', payload: { requestId: 'dup-1', ok: true } },
  }))
  assert.deepEqual(await first, { requestId: 'dup-1', ok: true })

  // Failed ws.send() must reject immediately instead of waiting for timeoutMs.
  ws.sendResult = false
  await assert.rejects(
    client.request('fail_send_request', {}, { timeoutMs: 50 }),
    (err) => err.code === 'disconnected',
  )
  assert.equal(client.pending.size, 0)
})

test('connect recovers and reconnects when dialed websocket is already closed before listeners attach', async (t) => {
  const home = fakeHome(t)
  const dead = fakeWs()
  dead.closed = true
  dead.code = 1006
  dead.reason = ''
  dead.sendResult = false
  dead.close = () => {} // mirrors WsClient.close() no-op once closed

  const fresh = fakeWs()
  let attempt = 0
  const client = new PaseoClient({
    home,
    retryMin: 15,
    retryMax: 30,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: async () => {
      attempt++
      if (attempt === 1) return dead
      setImmediate(() => {
        fresh.emit('message', JSON.stringify({
          type: 'session',
          message: { type: 'status', payload: { status: 'server_info', serverId: 's-recovered' } },
        }))
      })
      return fresh
    },
  })
  t.after(() => client.stop())

  const connected = new Promise((resolve) => client.once('connected', resolve))
  client.start()

  let timer
  const outcome = await Promise.race([
    connected.then((info) => ({ ok: true, info })),
    new Promise((resolve) => {
      timer = setTimeout(() => resolve({ ok: false }), 250)
      timer.unref?.()
    }),
  ])
  clearTimeout(timer)

  assert.equal(outcome.ok, true, 'PaseoClient should reconnect after dialing an already-closed WebSocket')
  assert.equal(attempt, 2)
  assert.equal(outcome.info.serverId, 's-recovered')
})

test('connect tears down and reconnects immediately when sending hello returns false', async (t) => {
  const home = fakeHome(t)
  const broken = fakeWs()
  broken.closed = false
  broken.sendResult = false
  let closeCalls = 0
  broken.close = () => { closeCalls++ } // simulate half-closed socket where close() does not emit synchronously

  const fresh = fakeWs()
  let attempt = 0
  const client = new PaseoClient({
    home,
    retryMin: 15,
    retryMax: 30,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: async () => {
      attempt++
      if (attempt === 1) return broken
      setImmediate(() => {
        fresh.emit('message', JSON.stringify({
          type: 'session',
          message: { type: 'status', payload: { status: 'server_info', serverId: 's-after-hello-fail' } },
        }))
      })
      return fresh
    },
  })
  t.after(() => client.stop())

  const connected = new Promise((resolve) => client.once('connected', resolve))
  client.start()

  let timer
  const outcome = await Promise.race([
    connected.then((info) => ({ ok: true, info })),
    new Promise((resolve) => {
      timer = setTimeout(() => resolve({ ok: false }), 250)
      timer.unref?.()
    }),
  ])
  clearTimeout(timer)

  assert.equal(outcome.ok, true, 'PaseoClient should reconnect immediately when ws.send(hello) returns false')
  assert.equal(attempt, 2)
  assert.equal(closeCalls, 1)
  assert.equal(outcome.info.serverId, 's-after-hello-fail')
})

test('connect and stop clear stale lastError so subsequent reconnect failures are reported and logged', async (t) => {
  const home = fakeHome(t)
  const logs = []
  let attempt = 0
  let resolveDone
  const done = new Promise((resolve) => { resolveDone = resolve })
  const client = new PaseoClient({
    home,
    retryMin: 10,
    retryMax: 20,
    pingEvery: 60_000,
    silentFor: 120_000,
    log: (msg) => { logs.push(msg) },
    dial: async () => {
      attempt++
      const ws = fakeWs()
      if (attempt === 1) {
        setImmediate(() => {
          ws.emit('message', JSON.stringify({ type: 'hello.rejected', reason: 'invalid_token' }))
          ws.emit('close', 4401, 'invalid_token')
        })
      } else if (attempt === 2) {
        setImmediate(() => {
          ws.emit('close', 1006, '')
        })
      } else if (attempt === 3) {
        setImmediate(() => {
          ws.emit('close', 4003, 'password_changed')
          resolveDone()
        })
      }
      return ws
    },
  })
  t.after(() => client.stop())

  client.start()
  let timer
  await Promise.race([
    done,
    new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error('timed out waiting for reconnect attempts')), 500)
      timer.unref?.()
    }),
  ]).finally(() => clearTimeout(timer))

  assert.equal(attempt, 3)
  assert.equal(client.lastError, 'Paseo refused the connection (4003 password_changed)')
  assert.deepEqual(logs, [
    'paseo: Paseo refused the connection (invalid_token); trying again',
    'paseo: the connection to Paseo dropped (1006); trying again',
    'paseo: Paseo refused the connection (4003 password_changed); trying again',
  ])

  client.stop()
  assert.equal(client.lastError, '')
})

test("the daemon's private endpoint is dialed first, without a credential; a daemon without one gets the local credential", async (t) => {
  const home = fakeHome(t)
  const credential = 'abcdefghijklmnopqrstuvwxyz0123456789_-ABCDE'
  writeFileSync(join(home, 'local-credential'), credential) // an older Paseo's, left behind by an update
  const connect = async () => {
    const ws = fakeWs()
    const dials = []
    const client = new PaseoClient({ home, pingEvery: 60_000, silentFor: 120_000, dial: async (to) => { dials.push(to); return ws } })
    t.after(() => client.stop())
    client.start()
    await new Promise((r) => setImmediate(r))
    return { dial: dials[0], hello: JSON.parse(ws.sent[0]) }
  }

  const old = await connect()
  assert.deepEqual([old.dial.host, old.dial.port, old.dial.socketPath], ['127.0.0.1', 7001, undefined])
  assert.deepEqual(old.hello.auth, { kind: 'localCredential', token: credential })

  writeFileSync(join(home, 'paseo.pid'), JSON.stringify({ pid: process.pid, listen: '127.0.0.1:7001', ownerEndpoint: '/tmp/owner.sock' }))
  const now = await connect()
  assert.deepEqual([now.dial.host, now.dial.port, now.dial.socketPath], [undefined, undefined, '/tmp/owner.sock'])
  assert.equal(now.hello.auth, undefined)
})

test('a private endpoint that cannot be opened is named in the log, and paseo.pid is read again for the next try', async (t) => {
  const home = fakeHome(t)
  const pid = (ownerEndpoint) => writeFileSync(join(home, 'paseo.pid'), JSON.stringify({ pid: process.pid, listen: '127.0.0.1:7001', ownerEndpoint }))
  pid('/tmp/owner-old.sock')
  const logs = []
  const dials = []
  const client = new PaseoClient({
    home, retryMin: 10, retryMax: 20, pingEvery: 60_000, silentFor: 120_000, log: (line) => logs.push(line),
    dial: async (to) => {
      dials.push(to.socketPath)
      if (to.socketPath !== '/tmp/owner-old.sock') return fakeWs()
      pid('/tmp/owner-new.sock') // Paseo restarted
      throw new Error('connect ENOENT')
    },
  })
  t.after(() => client.stop())
  client.start()
  await new Promise((r) => setTimeout(r, 100))
  assert.deepEqual(dials, ['/tmp/owner-old.sock', '/tmp/owner-new.sock'])
  assert.deepEqual(logs, ['paseo: Paseo at /tmp/owner-old.sock: connect ENOENT; trying again'])
})

test('re-entrant stop/start inside disconnected listener does not schedule a duplicate reconnect or overwrite the new socket', async (t) => {
  const home = fakeHome(t)
  const sockets = []
  const client = new PaseoClient({
    home,
    retryMin: 15,
    retryMax: 30,
    pingEvery: 60_000,
    silentFor: 120_000,
    dial: async () => {
      const ws = fakeWs()
      sockets.push(ws)
      return ws
    },
  })
  t.after(() => client.stop())

  let restarted = false
  client.on('disconnected', () => {
    if (restarted) return
    restarted = true
    client.stop()
    client.start()
  })

  client.start()
  await new Promise((r) => setImmediate(r))
  assert.equal(sockets.length, 1)
  sockets[0].emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'status', payload: { status: 'server_info', serverId: 's1' } },
  }))
  assert.equal(client.connected, true)

  // Drop socket 0; the disconnected listener calls stop() + start(), dialing socket 1.
  sockets[0].emit('close', 1006, '')
  await new Promise((r) => setImmediate(r))
  assert.equal(sockets.length, 2)
  sockets[1].emit('message', JSON.stringify({
    type: 'session',
    message: { type: 'status', payload: { status: 'server_info', serverId: 's2' } },
  }))
  assert.equal(client.connected, true)

  // Wait past retryMin: the old onClose must NOT fire a duplicate retry that overwrites socket 1.
  await new Promise((r) => setTimeout(r, 60))
  assert.equal(sockets.length, 2, 'stale onClose after re-entrant stop/start must not schedule another dial')
  assert.equal(sockets[1].closedWith.length, 0, 'active restarted socket must stay open')
  assert.equal(client.ws, sockets[1])
})

test('keepalive ping immediately tears down and reconnects when ws.send returns false', async (t) => {
  const home = fakeHome(t)
  const sockets = []
  let attempt = 0
  const client = new PaseoClient({
    home,
    retryMin: 15,
    retryMax: 30,
    pingEvery: 20,
    silentFor: 60_000,
    dial: async () => {
      attempt++
      const ws = fakeWs()
      sockets.push(ws)
      if (attempt === 1) {
        ws.close = () => {} // simulate dead socket whose close() does not emit synchronously
      }
      setImmediate(() => {
        ws.emit('message', JSON.stringify({
          type: 'session',
          message: { type: 'status', payload: { status: 'server_info', serverId: `s${attempt}` } },
        }))
      })
      return ws
    },
  })
  t.after(() => client.stop())

  const firstReady = new Promise((r) => client.once('connected', r))
  client.start()
  await firstReady
  assert.equal(attempt, 1)

  // Make subsequent sends (the next keepalive ping) fail with false.
  const secondReady = new Promise((r) => client.once('connected', r))
  sockets[0].sendResult = false

  let timer
  const recovered = await Promise.race([
    secondReady.then(() => true),
    new Promise((r) => {
      timer = setTimeout(() => r(false), 250)
      timer.unref?.()
    }),
  ])
  clearTimeout(timer)
  assert.equal(recovered, true, 'failed keepalive ping send must trigger immediate reconnect instead of waiting for silentFor')
  assert.equal(attempt, 2)
})

test('seeded interleaving: start/stop/re-entrant disconnect/dial settlement maintains single active socket and post-stop quiescence', async (t) => {
  function seeded(seed) {
    let state = seed | 0
    return (bound) => {
      state ^= state << 13
      state ^= state >>> 17
      state ^= state << 5
      return (state >>> 0) % bound
    }
  }

  t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] })
  const home = fakeHome(t)

  for (let seed = 1; seed <= 40; seed++) {
    const nextInt = seeded(seed * 5381 + 31)
    const pendingDials = []
    const allSockets = []
    let dialCount = 0
    let reentrantRestart = false

    const client = new PaseoClient({
      home,
      retryMin: 20,
      retryMax: 80,
      pingEvery: 100,
      silentFor: 250,
      dial: () => {
        dialCount++
        const d = Promise.withResolvers()
        pendingDials.push(d)
        return d.promise
      },
    })

    client.on('disconnected', () => {
      if (reentrantRestart) {
        reentrantRestart = false
        client.stop()
        client.start()
      }
    })

    const flush = async () => {
      await new Promise((r) => setImmediate(r))
      await new Promise((r) => setImmediate(r))
    }

    let running = false
    for (let step = 0; step < 24; step++) {
      const op = nextInt(6)
      if (op === 0) {
        running = true
        client.start()
      } else if (op === 1) {
        running = false
        client.stop()
      } else if (op === 2 && pendingDials.length > 0) {
        const idx = nextInt(pendingDials.length)
        const [d] = pendingDials.splice(idx, 1)
        if (nextInt(4) === 0) {
          d.reject(new Error('dial refused'))
        } else {
          const ws = fakeWs()
          allSockets.push(ws)
          d.resolve(ws)
        }
      } else if (op === 3 && client.ws) {
        if (!client.connected) {
          client.ws.emit('message', JSON.stringify({
            type: 'session',
            message: { type: 'status', payload: { status: 'server_info', serverId: `s-${seed}-${step}` } },
          }))
        } else {
          reentrantRestart = nextInt(2) === 0
          client.ws.remoteClosed = true
          client.ws.emit('close', 1006, '')
        }
      } else if (op === 4) {
        t.mock.timers.tick(30)
      } else {
        await flush()
      }
      await flush()

      // Invariant: at most one unclosed socket is ever live on the client.
      const unclosed = allSockets.filter((s) => s.closedWith.length === 0 && !s.remoteClosed)
      assert.ok(unclosed.length <= 1, `seed=${seed} step=${step}: leaked ${unclosed.length} unclosed sockets`)
      if (unclosed.length === 1) {
        assert.equal(client.ws, unclosed[0], `seed=${seed} step=${step}: live unclosed socket must be client.ws`)
      }
      if (!running) {
        assert.equal(client.ws, undefined, `seed=${seed} step=${step}: stopped client must hold no ws`)
        assert.equal(client.connected, false, `seed=${seed} step=${step}: stopped client must not be connected`)
      }
    }

    // Stop, settle any remaining dials, and confirm zero further dials occur.
    reentrantRestart = false
    client.stop()
    while (pendingDials.length > 0) {
      const ws = fakeWs()
      allSockets.push(ws)
      pendingDials.shift().resolve(ws)
    }
    await flush()
    const dialsAtStop = dialCount
    t.mock.timers.tick(500)
    await flush()
    assert.equal(dialCount, dialsAtStop, `seed=${seed}: stopped client dialed again`)
    assert.equal(client.ws, undefined)
  }
})

