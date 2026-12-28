import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'

const ENTRY = fileURLToPath(new URL('../companion.mjs', import.meta.url))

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

test('grok companion CLI exits cleanly with code 0 on rapid SIGTERM', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'persona-grok-cli-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const child = spawn(process.execPath, [
    ENTRY,
    '--socket', join(dir, 'runtime.sock'),
    '--grok-home', join(dir, 'grok-home'),
  ], {
    stdio: ['ignore', 'ignore', 'pipe'],
  })
  let stderr = ''
  child.stderr.on('data', (chunk) => { stderr += String(chunk) })
  const exited = new Promise((resolve) => child.once('exit', (code, signal) => resolve({ code, signal })))

  await new Promise((r) => setTimeout(r, 120))
  child.kill('SIGTERM')
  const killTimer = setTimeout(() => child.kill('SIGKILL'), 2_000)
  const { code, signal } = await exited
  clearTimeout(killTimer)

  assert.equal(signal, null, `expected clean exit, stderr=${stderr}`)
  assert.equal(code, 0, `expected exit code 0, got ${code}, stderr=${stderr}`)
})

test('runGrokCompanion fences duplicate signals, catches stop rejections, and awaits stop once', async () => {
  const { runGrokCompanion } = await import('../companion.mjs')
  const handlers = new Map()
  const stopGate = deferred()
  const exits = []
  const logs = []
  let stops = 0
  let liveHandle = null

  let unhandled = null
  const onUnhandled = (err) => { unhandled = err }
  process.on('unhandledRejection', onUnhandled)
  try {
    await runGrokCompanion({
      argv: ['node', 'companion.mjs'],
      log: (m) => logs.push(String(m)),
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
      setKeepAlive: () => { liveHandle = Symbol('alive'); return liveHandle },
      clearKeepAlive: (id) => { if (liveHandle === id) liveHandle = null },
      createRuntimeFn: () => ({
        start: async () => {},
        stop: async () => {
          stops++
          await stopGate.promise
          throw new Error('acp stop exploded')
        },
      }),
    })

    const onTerm = handlers.get('SIGTERM')
    const onInt = handlers.get('SIGINT')
    assert.equal(typeof onTerm, 'function')
    assert.equal(typeof onInt, 'function')

    onTerm()
    onTerm()
    onInt()
    await Promise.resolve()

    assert.equal(stops, 1, 'duplicate signals must invoke runtime.stop() once')
    assert.equal(liveHandle, null, 'keep-alive interval must be cleared immediately')
    assert.equal(handlers.size, 0, 'signal handlers must be detached on shutdown')
    assert.deepEqual(exits, [], 'must not exit before async runtime.stop() settles')

    stopGate.resolve()
    await new Promise((r) => setImmediate(r))
    await new Promise((r) => setImmediate(r))

    assert.equal(unhandled, null, 'runtime.stop() rejection must not become unhandledRejection')
    assert.deepEqual(exits, [0])
    assert.ok(logs.some((m) => m.includes('acp stop exploded')))
  } finally {
    process.off('unhandledRejection', onUnhandled)
  }
})

test('runGrokCompanion stops runtime, clears listeners, and exits 1 when start rejects', async () => {
  const { runGrokCompanion } = await import('../companion.mjs')
  const handlers = new Map()
  const exits = []
  const logs = []
  let stops = 0
  let liveHandle = null

  await runGrokCompanion({
    argv: ['node', 'companion.mjs'],
    log: (m) => logs.push(String(m)),
    exit: (code) => exits.push(code),
    onSignal: (sig, fn) => handlers.set(sig, fn),
    offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
    setKeepAlive: () => { liveHandle = Symbol('alive'); return liveHandle },
    clearKeepAlive: (id) => { if (liveHandle === id) liveHandle = null },
    createRuntimeFn: () => ({
      start: async () => { throw new Error('start socket bind failed') },
      stop: async () => { stops++ },
    }),
  })

  assert.equal(stops, 1)
  assert.equal(liveHandle, null)
  assert.equal(handlers.size, 0)
  assert.deepEqual(exits, [1])
  assert.ok(logs.some((m) => m.includes('start socket bind failed')))
})

test('bounded seeded interleavings of grok companion start/stop and signals preserve single-stop and exit invariants', async () => {
  const { runGrokCompanion } = await import('../companion.mjs')
  for (let seed = 1; seed <= 64; seed++) {
    const rng = mulberry32(seed)
    const handlers = new Map()
    const startGate = deferred()
    const stopGate = deferred()
    const exits = []
    const logs = []
    let stops = 0
    let liveHandle = null
    let signaled = false
    let startFailedBeforeSignal = false
    let startSettled = false
    const startFails = rng() < 0.45
    const stopFails = rng() < 0.3

    const settleStart = () => {
      if (startSettled) return
      startSettled = true
      if (startFails) {
        if (!signaled) startFailedBeforeSignal = true
        startGate.reject(new Error(`grok-start-fail-${seed}`))
      } else {
        startGate.resolve()
      }
    }

    const runPromise = runGrokCompanion({
      argv: ['node', 'companion.mjs'],
      log: (m) => logs.push(String(m)),
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
      setKeepAlive: () => { liveHandle = Symbol('alive'); return liveHandle },
      clearKeepAlive: (id) => { if (liveHandle === id) liveHandle = null },
      createRuntimeFn: () => ({
        start: () => startGate.promise,
        stop: async () => {
          stops++
          await stopGate.promise
          if (stopFails) throw new Error(`grok-stop-fail-${seed}`)
        },
      }),
    })

    const ops = [
      () => settleStart(),
      () => {
        const fn = handlers.get('SIGTERM')
        if (fn) { signaled = true; fn() }
      },
      () => {
        const fn = handlers.get('SIGINT')
        if (fn) { signaled = true; fn() }
      },
    ]
    for (let i = ops.length - 1; i > 0; i--) {
      const j = Math.floor(rng() * (i + 1))
      ;[ops[i], ops[j]] = [ops[j], ops[i]]
    }

    const releaseAt = Math.floor(rng() * (ops.length + 1))
    let released = false
    for (let i = 0; i < ops.length; i++) {
      if (i === releaseAt && !released) {
        released = true
        stopGate.resolve()
      }
      ops[i]()
      await Promise.resolve()
    }
    if (!released) stopGate.resolve()
    if (!startSettled) settleStart()

    await runPromise
    await new Promise((r) => setImmediate(r))
    await new Promise((r) => setImmediate(r))

    assert.equal(stops, 1, `seed ${seed}: runtime.stop() must run exactly once`)
    assert.equal(liveHandle, null, `seed ${seed}: keep-alive timer must never leak`)
    assert.equal(handlers.size, 0, `seed ${seed}: signal handlers must be detached`)
    assert.equal(exits.length, 1, `seed ${seed}: exit must be invoked once`)
    if (startFailedBeforeSignal) {
      assert.equal(exits[0], 1, `seed ${seed}: startup failure before signal must exit 1`)
      assert.ok(logs.some((m) => m.includes(`grok-start-fail-${seed}`)))
    } else {
      assert.equal(exits[0], 0, `seed ${seed}: signal shutdown must exit 0`)
    }
  }
})
