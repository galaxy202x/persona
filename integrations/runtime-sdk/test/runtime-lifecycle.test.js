import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EventEmitter, getEventListeners } from 'node:events'
import { Duplex } from 'node:stream'
import { createRuntime } from '../index.js'
import { startFakeNode, until } from '../testing/fake-node.js'

const minimal = (extra = {}) => ({
  listSessions: async () => [{ session_id: 's1', status: 'idle' }],
  items: async () => ({ items: [], to_seq: 0 }),
  ...extra,
})

function seeded(seed) {
  let state = seed | 0
  return (bound) => {
    state ^= state << 13
    state ^= state >>> 17
    state ^= state << 5
    return (state >>> 0) % bound
  }
}

function makeFakeSocket() {
  let destroyed = false
  const written = []
  const socket = new Duplex({
    read() {},
    write(chunk, _enc, cb) {
      written.push(chunk.toString('utf8'))
      cb()
    },
    destroy(err, cb) {
      destroyed = true
      cb(err)
    },
  })
  return {
    socket,
    written,
    isDestroyed: () => destroyed || socket.destroyed,
    emitConnect() {
      if (!destroyed && !socket.destroyed) socket.emit('connect')
    },
    pushJson(obj) {
      if (!destroyed && !socket.destroyed) socket.push(JSON.stringify(obj) + '\n')
    },
    remoteClose() {
      if (!destroyed && !socket.destroyed) {
        socket.push(null)
        socket.destroy()
      }
    },
  }
}

test('disconnect during beforeHello clears connected state and reconnects instead of wedging', { timeout: 5000 }, async (t) => {
  const n = await startFakeNode(t)
  let calls = 0
  const firstBeforeHello = Promise.withResolvers()
  const firstEntered = Promise.withResolvers()
  const secondHello = Promise.withResolvers()

  const rt = createRuntime(minimal(), {
    runtime: 'toy',
    socketPath: n.path,
    retryMs: 20,
    refreshMs: 0,
    async beforeHello() {
      calls++
      if (calls === 1) {
        firstEntered.resolve()
        await firstBeforeHello.promise
      }
    },
    onHello() {
      secondHello.resolve()
    },
  })
  t.after(() => rt.stop())

  rt.start()
  await firstEntered.promise
  assert.equal(rt.connected, true)
  assert.equal(rt.ready, false)

  // Drop the socket from the node side while beforeHello is still awaiting.
  await until('fake node accepts socket', () => n.peers.size > 0, 2000)
  const firstPeer = [...n.peers][0]
  firstPeer.close(new Error('node restarted'))
  // Give the client socket a moment to observe EOF/close before beforeHello resolves.
  await new Promise((r) => setTimeout(r, 40))

  firstBeforeHello.resolve()

  // Without the fix, adopt() returns early leaving rt.connected=true, rt.ready=false forever and never reconnecting.
  await until('runtime reconnects and finishes hello', () => rt.ready === true && calls >= 2, 1500)
  await secondHello.promise
  assert.equal(rt.connected, true)
  assert.equal(rt.ready, true)
})

test('stop() destroys an in-flight dialing socket and duplicate start() does not open a second dial', async (t) => {
  const dials = []
  const rt = createRuntime(minimal(), {
    runtime: 'toy',
    socketPath: '/tmp/unused-dial.sock',
    retryMs: 50,
    refreshMs: 0,
    connect() {
      const s = makeFakeSocket()
      dials.push(s)
      return s.socket
    },
  })
  t.after(() => rt.stop())

  await rt.start()
  assert.equal(dials.length, 1)
  assert.equal(dials[0].isDestroyed(), false)

  // Calling start() again while already running must not leak a second socket or interval.
  await rt.start()
  assert.equal(dials.length, 1, 'duplicate start() must not dial a second concurrent socket')

  // Stopping while the dial has never connected must destroy the in-flight socket immediately.
  rt.stop()
  assert.equal(dials[0].isDestroyed(), true, 'stop() must destroy an un-connected dialing socket')
})

test('ask() retry loop removes abort listeners from AbortSignal after each sleep tick', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const ac = new AbortController()

  const rt = createRuntime(minimal(), {
    runtime: 'toy',
    socketPath: '/tmp/never-connect.sock',
    retryMs: 60_000,
    refreshMs: 0,
    resumeWaitMs: 60_000,
    connect() {
      return new EventEmitter()
    },
  })
  t.after(() => rt.stop())

  const askPromise = rt.ask({ id: 'i1', session_id: 's1', kind: 'confirm', title: 'ok?' }, { signal: ac.signal })
  for (let i = 0; i < 6; i++) {
    await Promise.resolve()
    t.mock.timers.tick(1000)
    await Promise.resolve()
  }

  const live = getEventListeners(ac.signal, 'abort').length
  assert.ok(live <= 1, `expected at most 1 live abort listener, got ${live}`)
  ac.abort(new Error('turn cancelled'))
  await assert.rejects(askPromise, /turn cancelled/)
  assert.equal(getEventListeners(ac.signal, 'abort').length, 0, 'all abort listeners must be cleaned up after abort')
})

test('seeded interleaving: start/stop/beforeHello/disconnect never wedges or leaks sockets', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })

  for (let seed = 1; seed <= 40; seed++) {
    const nextInt = seeded(seed * 7919 + 17)
    const sockets = []
    const pendingBeforeHello = []
    let autoAccept = false
    let running = false

    const rt = createRuntime(minimal(), {
      runtime: 'toy',
      socketPath: `/tmp/seeded-${seed}.sock`,
      retryMs: 25,
      refreshMs: 0,
      beforeHello() {
        if (autoAccept) return Promise.resolve()
        const d = Promise.withResolvers()
        pendingBeforeHello.push(d)
        return d.promise
      },
      connect() {
        const fake = makeFakeSocket()
        fake.connected = false
        fake.repliedHello = false
        sockets.push(fake)
        return fake.socket
      },
    })

    const flush = async (ticks = 2) => {
      for (let i = 0; i < ticks; i++) {
        await new Promise((r) => setImmediate(r))
      }
    }

    const answerAnyHello = () => {
      for (const s of sockets) {
        if (s.isDestroyed() || s.repliedHello) continue
        const joined = s.written.join('')
        for (const line of joined.split('\n')) {
          if (!line.trim()) continue
          let msg
          try { msg = JSON.parse(line) } catch { continue }
          if (msg.method === 'runtime.hello' && msg.id != null) {
            s.repliedHello = true
            s.pushJson({ id: msg.id, result: { hub: true, features: [] } })
            break
          }
        }
      }
    }

    for (let step = 0; step < 30; step++) {
      const op = nextInt(7)
      if (op === 0) {
        running = true
        await rt.start()
      } else if (op === 1) {
        running = false
        rt.stop()
      } else if (op === 2) {
        // Connect the latest un-connected live socket.
        const s = sockets.findLast((x) => !x.isDestroyed() && !x.connected)
        if (s) {
          s.connected = true
          s.emitConnect()
        }
      } else if (op === 3) {
        // Drop a live socket (either pre-connect, mid-beforeHello, mid-hello, or after ready).
        const live = sockets.filter((x) => !x.isDestroyed())
        if (live.length > 0) {
          const victim = live[nextInt(live.length)]
          victim.remoteClose()
        }
      } else if (op === 4) {
        // Resolve a pending beforeHello promise.
        if (pendingBeforeHello.length > 0) {
          const idx = nextInt(pendingBeforeHello.length)
          const [d] = pendingBeforeHello.splice(idx, 1)
          d.resolve()
        }
      } else if (op === 5) {
        answerAnyHello()
      } else {
        t.mock.timers.tick(50)
      }
      await flush(6)

      // Invariant: at most one live socket at any moment (either dialing or adopted).
      const liveNow = sockets.filter((x) => !x.isDestroyed())
      assert.ok(liveNow.length <= 1, `seed=${seed} step=${step}: leaked live sockets (${liveNow.length})`)
      if (!running) {
        assert.equal(rt.connected, false, `seed=${seed} step=${step}: stopped runtime must not report connected`)
        assert.equal(rt.ready, false, `seed=${seed} step=${step}: stopped runtime must not report ready`)
        assert.equal(liveNow.length, 0, `seed=${seed} step=${step}: stopped runtime must leave 0 live sockets`)
      }
    }

    // Recovery phase: start the runtime and let any new connection complete cleanly.
    autoAccept = true
    while (pendingBeforeHello.length > 0) pendingBeforeHello.shift().resolve()
    await flush(6)
    running = true
    await rt.start()
    for (let round = 0; round < 12 && !rt.ready; round++) {
      t.mock.timers.tick(30_000)
      await flush(3)
      for (const s of sockets) {
        if (!s.isDestroyed() && !s.connected) {
          s.connected = true
          s.emitConnect()
        }
      }
      await flush(3)
      answerAnyHello()
      await flush(3)
    }
    assert.equal(rt.connected, true, `seed=${seed}: runtime failed to recover connected state`)
    assert.equal(rt.ready, true, `seed=${seed}: runtime wedged and failed to become ready`)

    // Final teardown must leave zero live sockets and no post-stop dials.
    const countBeforeStop = sockets.length
    rt.stop()
    t.mock.timers.tick(500)
    await flush(6)
    assert.equal(sockets.length, countBeforeStop, `seed=${seed}: stopped runtime dialed again`)
    assert.equal(sockets.filter((x) => !x.isDestroyed()).length, 0, `seed=${seed}: socket leaked after final stop`)
  }
})

test('listening runtime: duplicate start() returns same endpoint and stop() mid-bind resolves cleanly', async (t) => {
  const rt1 = createRuntime(minimal(), { runtime: 'toy', listen: { port: 0, token: 'tok' }, refreshMs: 0 })
  t.after(() => rt1.stop())
  const [a1, a2] = await Promise.all([rt1.start(), rt1.start()])
  assert.ok(a1 && typeof a1.port === 'number')
  assert.deepEqual(a2, a1, 'duplicate start() must reuse the active server')
  rt1.stop()

  const rt2 = createRuntime(minimal(), { runtime: 'toy', listen: { port: 0, token: 'tok' }, refreshMs: 0 })
  t.after(() => rt2.stop())
  const binding = rt2.start()
  rt2.stop()
  const addr = await binding
  assert.equal(addr, undefined, 'stop() while server.listen is in flight must not throw or leave server bound')
  assert.equal(rt2.address(), undefined)
})

