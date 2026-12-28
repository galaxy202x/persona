import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { parseListenPort, runCompanion } from '../companion.mjs'

const companion = fileURLToPath(new URL('../companion.mjs', import.meta.url))

function spawnCompanion(args, env) {
  const child = spawn(process.execPath, [companion, ...args], {
    env: { ...process.env, ...env },
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  let stderr = ''
  child.stderr.on('data', (chunk) => { stderr += String(chunk) })
  const exited = new Promise((resolve) => {
    child.once('exit', (code, signal) => resolve({ code, signal, stderr }))
  })
  return { child, exited, stderr: () => stderr }
}

function deferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

function mulberry32(seed) {
  let a = seed >>> 0
  return () => {
    a = (a + 0x6d2b79f5) >>> 0
    let t = Math.imul(a ^ (a >>> 15), 1 | a)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

test('parseListenPort validates TCP port bounds strictly', () => {
  assert.equal(parseListenPort('1'), 1)
  assert.equal(parseListenPort(' 8443 '), 8443)
  assert.equal(parseListenPort('65535'), 65535)
  for (const bad of ['', '   ', '0', '-1', '65536', '70000', '1.5', 'abc', '80abc', '1e3', null, undefined]) {
    assert.equal(parseListenPort(bad), null, `expected null for ${JSON.stringify(bad)}`)
  }
})

test('companion rejects invalid --listen ports with exit code 2 instead of binding an ephemeral port', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'persona-ma-companion-'))
  const configPath = join(dir, 'managed-agents.json')
  await writeFile(configPath, JSON.stringify({ profiles: [] }))
  t.after(() => rm(dir, { recursive: true, force: true }))

  for (const badPort of ['abc', '0', '-1', '70000', '1.5', '']) {
    const proc = spawnCompanion(['--config', configPath, `--listen=${badPort}`], {
      PERSONA_DAEMON_TOKEN: 'test-token',
    })
    const timer = setTimeout(() => proc.child.kill('SIGKILL'), 2_000)
    const result = await proc.exited
    clearTimeout(timer)
    assert.equal(result.signal, null, `bad --listen ${JSON.stringify(badPort)} should exit cleanly, stderr=${result.stderr}`)
    assert.equal(result.code, 2, `bad --listen ${JSON.stringify(badPort)} must exit 2, stderr=${result.stderr}`)
    assert.doesNotMatch(result.stderr, /daemon on ws:\/\//, `bad --listen ${JSON.stringify(badPort)} must not start listening`)
  }
})

test('runCompanion registers signals before start, cleans up on failed start, and fences duplicate signals', async () => {
  // Failed start cleans up via stop() once and exits 1.
  {
    const handlers = new Map()
    const logs = []
    const exits = []
    let stops = 0
    let keepAlives = 0
    await runCompanion({
      values: { config: '/nonexistent/ma.json' },
      env: {},
      log: (m) => logs.push(m),
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => {
        assert.equal(stops, 0)
        handlers.set(sig, fn)
      },
      offSignal: (sig, fn) => {
        if (handlers.get(sig) === fn) handlers.delete(sig)
      },
      setKeepAlive: () => ++keepAlives,
      clearKeepAlive: () => {},
      createRuntimeFn: () => ({
        async start() { throw new Error('bind failed') },
        async stop() { stops++ },
      }),
    })
    assert.equal(stops, 1)
    assert.equal(keepAlives, 0)
    assert.deepEqual(exits, [1])
    assert.equal(handlers.size, 0)
    assert.ok(logs.some((m) => m.includes('bind failed')))
  }

  // Duplicate SIGTERM + SIGINT only calls stop() once and clears the keep-alive handle.
  {
    const handlers = new Map()
    const exits = []
    const stopGate = deferred()
    let stops = 0
    let aliveCount = 0
    let clearedCount = 0
    await runCompanion({
      values: { config: '/nonexistent/ma.json' },
      env: {},
      log: () => {},
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => {
        if (handlers.get(sig) === fn) handlers.delete(sig)
      },
      setKeepAlive: () => ++aliveCount,
      clearKeepAlive: () => { clearedCount++ },
      createRuntimeFn: () => ({
        async start() { return { address: '127.0.0.1', port: 4123 } },
        async stop() { stops++; await stopGate.promise },
      }),
    })
    assert.equal(aliveCount, 1)
    assert.equal(clearedCount, 0)
    handlers.get('SIGTERM')()
    handlers.get('SIGINT')()
    handlers.get('SIGTERM')()
    assert.equal(clearedCount, 1)
    stopGate.resolve()
    await new Promise((r) => setImmediate(r))
    assert.equal(stops, 1)
    assert.deepEqual(exits, [0])
    assert.equal(handlers.size, 0)
  }
})

test('bounded seeded interleavings of start resolve/reject and SIGTERM/SIGINT preserve single-stop and clean exit invariants', async () => {
  for (let seed = 1; seed <= 64; seed++) {
    const rng = mulberry32(seed)
    const startGate = deferred()
    const stopGate = deferred()
    const handlers = new Map()
    const exits = []
    const logs = []
    let stops = 0
    let liveHandle = null
    let signaled = false
    let startFailedBeforeSignal = false

    const runPromise = runCompanion({
      values: { config: '/nonexistent/ma.json' },
      env: {},
      log: (m) => logs.push(m),
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => {
        if (handlers.get(sig) === fn) handlers.delete(sig)
      },
      setKeepAlive: () => {
        liveHandle = Symbol('alive')
        return liveHandle
      },
      clearKeepAlive: (id) => {
        if (liveHandle === id) liveHandle = null
      },
      createRuntimeFn: () => ({
        start: () => startGate.promise,
        stop: async () => {
          stops++
          await stopGate.promise
        },
      }),
    })

    const startFails = rng() < 0.4
    const ops = [
      () => {
        if (startFails) {
          if (!signaled) startFailedBeforeSignal = true
          startGate.reject(new Error(`boom-${seed}`))
        } else {
          startGate.resolve({ address: '127.0.0.1', port: 4000 + seed })
        }
      },
      () => {
        const fn = handlers.get(rng() < 0.5 ? 'SIGTERM' : 'SIGINT')
        if (fn) { signaled = true; fn() }
      },
      () => {
        const fn = handlers.get(rng() < 0.5 ? 'SIGINT' : 'SIGTERM')
        if (fn) { signaled = true; fn() }
      },
    ]
    // Fisher-Yates shuffle for deterministic interleaving of start settlement and signals.
    for (let i = ops.length - 1; i > 0; i--) {
      const j = Math.floor(rng() * (i + 1))
      ;[ops[i], ops[j]] = [ops[j], ops[i]]
    }

    let stopReleased = false
    const releaseAt = Math.floor(rng() * (ops.length + 1))
    for (let i = 0; i < ops.length; i++) {
      if (i === releaseAt && !stopReleased) {
        stopReleased = true
        stopGate.resolve()
      }
      ops[i]()
      await Promise.resolve()
    }
    if (!stopReleased) stopGate.resolve()

    await runPromise
    // Allow any signal-triggered finally callback to settle.
    await new Promise((r) => setImmediate(r))

    assert.equal(stops, 1, `seed ${seed}: stop() must run exactly once`)
    assert.equal(liveHandle, null, `seed ${seed}: keep-alive timer must never leak`)
    assert.equal(handlers.size, 0, `seed ${seed}: signal handlers must be detached on exit`)
    assert.equal(exits.length, 1, `seed ${seed}: exit must be called once`)
    if (startFailedBeforeSignal) {
      assert.equal(exits[0], 1, `seed ${seed}: unrequested start failure must exit 1`)
      assert.ok(logs.some((m) => m.includes(`boom-${seed}`)), `seed ${seed}: startup error must be logged`)
    } else {
      assert.equal(exits[0], 0, `seed ${seed}: signal shutdown must exit 0`)
    }
  }
})
