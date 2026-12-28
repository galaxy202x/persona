import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { EventEmitter } from 'node:events'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { PACKAGES, packageHash, readShipped, storeVersion } from '../../runtime-sdk/lib/package.js'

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

function fakeStdin({ readableEnded = false, destroyed = false } = {}) {
  const ee = new EventEmitter()
  ee.isTTY = false
  ee.readableEnded = readableEnded
  ee.destroyed = destroyed
  ee.resumed = false
  ee.resume = () => { ee.resumed = true }
  return ee
}

test('desktop.mjs --parent-stdin exits immediately when parent closes stdin during busy store lease retry', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'persona-agy-desktop-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const integrationsRoot = fileURLToPath(new URL('../..', import.meta.url))
  const files = readShipped(integrationsRoot, PACKAGES['persona-antigravity-runtime'])
  const hash = packageHash(files)
  const store = join(dir, 'runtime-packages', 'persona-antigravity-runtime-builtin')
  const unpacked = storeVersion(store, hash, files)

  // Hold the store lock under our own live PID so registerStore() hits ERR_RUNTIME_STORE_BUSY.
  const lockDir = join(store, '.install.lock')
  mkdirSync(lockDir, { recursive: true, mode: 0o700 })
  writeFileSync(join(lockDir, `${process.pid}-0000000000000001`), '', { mode: 0o600 })

  const child = spawn(process.execPath, [
    join(unpacked, 'antigravity', 'desktop.mjs'),
    '--socket', join(dir, 'runtime.sock'),
    '--desktop-dir', join(dir, 'desktop-data'),
    '--parent-stdin',
  ], {
    stdio: ['pipe', 'ignore', 'pipe'],
  })
  let stderr = ''
  child.stderr.on('data', (chunk) => { stderr += String(chunk) })
  const exited = new Promise((resolve) => child.once('exit', (code, signal) => resolve({ code, signal })))

  await new Promise((r) => setTimeout(r, 120))
  child.stdin.end()

  const killTimer = setTimeout(() => child.kill('SIGKILL'), 1_200)
  const { code, signal } = await exited
  clearTimeout(killTimer)

  assert.equal(signal, null, `desktop.mjs should exit cleanly on parent stdin EOF during busy store retry, stderr=${stderr}`)
  assert.equal(code, 0, `expected exit 0, got ${code}, stderr=${stderr}`)
})

test('runDesktopCompanion awaits async runtime.stop() before exiting and releases active lease', async () => {
  const { runDesktopCompanion } = await import('../desktop.mjs')
  const stdin = fakeStdin()
  const handlers = new Map()
  const stopGate = deferred()
  const events = []

  await runDesktopCompanion({
    argv: ['node', 'desktop.mjs', '--parent-stdin'],
    stdin,
    self: { name: 'persona-antigravity-runtime', hash: 'b'.repeat(64), store: '/fake-store' },
    registerActiveVersionFn: () => () => { events.push('lease-released') },
    log: () => {},
    exit: (code) => { events.push(`exit:${code}`) },
    onSignal: (sig, fn) => handlers.set(sig, fn),
    offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
    setKeepAlive: () => Symbol('alive'),
    clearKeepAlive: () => { events.push('keepalive-cleared') },
    createRuntimeFn: () => ({
      start: async () => {},
      stop: async () => {
        events.push('stop-begin')
        await stopGate.promise
        events.push('stop-end')
      },
    }),
  })

  handlers.get('SIGTERM')()
  await Promise.resolve()
  assert.deepEqual(events, ['keepalive-cleared', 'stop-begin'], 'must not exit before async runtime.stop() completes')

  stopGate.resolve()
  await new Promise((r) => setImmediate(r))
  assert.deepEqual(events, ['keepalive-cleared', 'stop-begin', 'stop-end', 'lease-released', 'exit:0'])
  assert.equal(handlers.size, 0)
})

test('runDesktopCompanion releases active lease and detaches listeners when createRuntimeFn throws', async () => {
  const { runDesktopCompanion } = await import('../desktop.mjs')
  const stdin = fakeStdin()
  const handlers = new Map()
  const exits = []
  const logs = []
  let leaseReleased = 0

  await runDesktopCompanion({
    argv: ['node', 'desktop.mjs', '--parent-stdin'],
    stdin,
    self: { name: 'persona-antigravity-runtime', hash: 'c'.repeat(64), store: '/fake-store' },
    registerActiveVersionFn: () => () => { leaseReleased++ },
    log: (m) => logs.push(String(m)),
    exit: (code) => exits.push(code),
    onSignal: (sig, fn) => handlers.set(sig, fn),
    offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
    setKeepAlive: () => Symbol('alive'),
    clearKeepAlive: () => {},
    createRuntimeFn: () => {
      throw new Error('invalid desktop runtime option')
    },
  })

  assert.equal(leaseReleased, 1)
  assert.equal(handlers.size, 0)
  assert.deepEqual(exits, [1])
  assert.ok(logs.some((m) => m.includes('invalid desktop runtime option')))
})

test('bounded seeded interleavings of desktop start/stop, signals, and parent-stdin preserve single-stop and clean exit invariants', async () => {
  const { runDesktopCompanion } = await import('../desktop.mjs')
  for (let seed = 1; seed <= 64; seed++) {
    const rng = mulberry32(seed)
    const stdin = fakeStdin()
    const handlers = new Map()
    const startGate = deferred()
    const stopGate = deferred()
    const exits = []
    const logs = []
    let stops = 0
    let runtimeCreated = false
    let leaseCreated = 0
    let leaseReleased = 0
    let liveHandle = null
    let signaled = false
    let startFailedBeforeSignal = false
    let startSettled = false
    const busyFirst = seed % 4 === 1
    let registerCalls = 0

    const settleStart = (startFails) => {
      if (startSettled) return
      startSettled = true
      if (startFails) {
        if (!signaled) startFailedBeforeSignal = true
        startGate.reject(new Error(`desktop-start-fail-${seed}`))
      } else {
        startGate.resolve()
      }
    }

    const runPromise = runDesktopCompanion({
      argv: ['node', 'desktop.mjs', '--parent-stdin'],
      stdin,
      delayMs: 5,
      self: { name: 'persona-antigravity-runtime', hash: 'a'.repeat(64), store: '/fake-store' },
      registerActiveVersionFn: () => {
        registerCalls++
        if (busyFirst && registerCalls === 1) {
          const err = new Error('store busy')
          err.code = 'ERR_RUNTIME_STORE_BUSY'
          throw err
        }
        leaseCreated++
        return () => { leaseReleased++ }
      },
      log: (m) => logs.push(String(m)),
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
      setKeepAlive: () => { liveHandle = Symbol('alive'); return liveHandle },
      clearKeepAlive: (id) => { if (liveHandle === id) liveHandle = null },
      createRuntimeFn: () => {
        runtimeCreated = true
        return {
          start: () => startGate.promise,
          stop: async () => { stops++; await stopGate.promise },
        }
      },
    })

    // On half the seeds, let registerStore() settle so runtime.start() is already in flight;
    // on the other half, race signals immediately while registerStore() is settling or retrying.
    if (seed % 2 === 0) await Promise.resolve()

    const startFails = rng() < 0.4
    const ops = [
      () => {
        if (!runtimeCreated) return
        settleStart(startFails)
      },
      () => {
        const fn = handlers.get(rng() < 0.5 ? 'SIGTERM' : 'SIGINT')
        if (fn) { signaled = true; fn() }
      },
      () => {
        signaled = true
        stdin.emit(rng() < 0.5 ? 'end' : 'close')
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
    if (runtimeCreated && !startSettled) settleStart(false)

    await runPromise
    await new Promise((r) => setImmediate(r))

    assert.equal(stops, runtimeCreated ? 1 : 0, `seed ${seed}: runtime.stop() must match runtime creation`)
    assert.equal(liveHandle, null, `seed ${seed}: keep-alive timer must never leak`)
    assert.equal(handlers.size, 0, `seed ${seed}: signal handlers must be detached`)
    assert.equal(leaseReleased, leaseCreated, `seed ${seed}: every acquired store lease must be released once`)
    assert.equal(exits.length, 1, `seed ${seed}: exit must be invoked once`)
    if (runtimeCreated && startFailedBeforeSignal) {
      assert.equal(exits[0], 1, `seed ${seed}: startup failure must exit 1`)
      assert.ok(logs.some((m) => m.includes(`desktop-start-fail-${seed}`)))
    } else {
      assert.equal(exits[0], 0, `seed ${seed}: signal/stdin shutdown must exit 0`)
    }
  }
})
