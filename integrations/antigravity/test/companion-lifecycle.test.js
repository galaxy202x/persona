import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { EventEmitter } from 'node:events'
import { existsSync } from 'node:fs'
import { chmod, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { runCompanion } from '../companion.mjs'

const companion = fileURLToPath(new URL('../companion.mjs', import.meta.url))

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

test('companion.mjs --parent-stdin exits immediately when parent closes stdin during startup probe', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'persona-agy-companion-'))
  t.after(() => rm(dir, { recursive: true, force: true }))

  const marker = join(dir, 'probe-started')
  const fakeAgy = join(dir, 'fake-agy')
  await writeFile(fakeAgy, [
    '#!/usr/bin/env node',
    'import { writeFileSync } from "node:fs"',
    `writeFileSync(${JSON.stringify(marker)}, "started")`,
    'setTimeout(() => { process.stdout.write("--remote-agent\\n"); process.exit(0) }, 5_000)',
  ].join('\n') + '\n')
  await chmod(fakeAgy, 0o755)

  const child = spawn(process.execPath, [
    companion,
    '--remote-agent',
    '--agy-bin', fakeAgy,
    '--socket', join(dir, 'runtime.sock'),
    '--parent-stdin',
    '--no-update',
    '--no-media-guard',
  ], {
    stdio: ['pipe', 'ignore', 'pipe'],
  })
  let stderr = ''
  child.stderr.on('data', (chunk) => { stderr += String(chunk) })
  const exited = new Promise((resolve) => child.once('exit', (code, signal) => resolve({ code, signal })))

  const deadline = Date.now() + 5_000
  while (!existsSync(marker)) {
    if (Date.now() > deadline) throw new Error(`fake-agy probe did not start; stderr=${stderr}`)
    await new Promise((r) => setTimeout(r, 20))
  }

  child.stdin.end()
  const killTimer = setTimeout(() => child.kill('SIGKILL'), 1_200)
  const { code, signal } = await exited
  clearTimeout(killTimer)

  assert.equal(signal, null, `companion should exit cleanly on parent stdin EOF during startup, stderr=${stderr}`)
  assert.equal(code, 0, `expected exit 0, got ${code}, stderr=${stderr}`)
})

test('runCompanion exits immediately on already-ended parent stdin and aborts busy store lease retries', async () => {
  // Already-ended stdin never invokes runtime creation.
  {
    const stdin = fakeStdin({ readableEnded: true })
    const exits = []
    let runtimeCreated = 0
    await runCompanion({
      argv: ['node', 'companion.mjs', '--parent-stdin', '--no-media-guard', '--no-update'],
      stdin,
      self: { name: 'persona-antigravity-runtime', hash: 'a'.repeat(64), store: '' },
      log: () => {},
      exit: (code) => exits.push(code),
      onSignal: () => {},
      offSignal: () => {},
      createRuntimeFn: () => { runtimeCreated++; return { start() {}, stop: async () => {} } },
    })
    assert.equal(stdin.resumed, true)
    assert.equal(runtimeCreated, 0)
    assert.deepEqual(exits, [0])
  }

  // Parent stdin close during registerStore busy-retry loop aborts immediately instead of waiting 30s.
  {
    const stdin = fakeStdin()
    const exits = []
    let attempts = 0
    let runtimeCreated = 0
    const busy = Object.assign(new Error('busy'), { code: 'ERR_RUNTIME_STORE_BUSY' })
    const run = runCompanion({
      argv: ['node', 'companion.mjs', '--parent-stdin', '--no-media-guard'],
      stdin,
      self: { name: 'persona-antigravity-runtime', hash: 'a'.repeat(64), store: '/fake-store' },
      registerActiveVersionFn: () => {
        attempts++
        if (attempts === 1) queueMicrotask(() => stdin.emit('close'))
        throw busy
      },
      delayMs: 5_000,
      log: () => {},
      exit: (code) => exits.push(code),
      onSignal: () => {},
      offSignal: () => {},
      createRuntimeFn: () => { runtimeCreated++; return { start() {}, stop: async () => {} } },
    })
    await run
    assert.equal(attempts, 1)
    assert.equal(runtimeCreated, 0)
    assert.deepEqual(exits, [0])
  }
})

test('bounded seeded interleavings of update.exit, SIGTERM, SIGINT, and parent-stdin close invoke runtime.stop() once', async () => {
  for (let seed = 1; seed <= 64; seed++) {
    const rng = mulberry32(seed)
    const stdin = fakeStdin()
    const handlers = new Map()
    const stopGate = deferred()
    const exits = []
    let stops = 0
    let leaseReleased = 0
    let liveHandle = null
    let updateExit = null

    await runCompanion({
      argv: ['node', 'companion.mjs', '--parent-stdin', '--no-media-guard'],
      stdin,
      self: { name: 'persona-antigravity-runtime', hash: 'a'.repeat(64), store: '/fake-store' },
      registerActiveVersionFn: () => () => { leaseReleased++ },
      log: () => {},
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
      setKeepAlive: () => { liveHandle = Symbol('alive'); return liveHandle },
      clearKeepAlive: (id) => { if (liveHandle === id) liveHandle = null },
      createRuntimeFn: (opts) => {
        updateExit = opts.update?.exit
        return {
          start() {},
          async stop() { stops++; await stopGate.promise },
        }
      },
    })

    assert.equal(typeof updateExit, 'function')
    const triggers = [
      () => updateExit('b'.repeat(64)),
      () => handlers.get('SIGTERM')?.(),
      () => handlers.get('SIGINT')?.(),
      () => stdin.emit(rng() < 0.5 ? 'end' : 'close'),
    ]
    for (let i = triggers.length - 1; i > 0; i--) {
      const j = Math.floor(rng() * (i + 1))
      ;[triggers[i], triggers[j]] = [triggers[j], triggers[i]]
    }

    const releaseAt = Math.floor(rng() * (triggers.length + 1))
    let released = false
    for (let i = 0; i < triggers.length; i++) {
      if (i === releaseAt && !released) {
        released = true
        stopGate.resolve()
      }
      triggers[i]()
      await Promise.resolve()
    }
    if (!released) stopGate.resolve()
    await new Promise((r) => setImmediate(r))

    assert.equal(stops, 1, `seed ${seed}: runtime.stop() must run once`)
    assert.equal(liveHandle, null, `seed ${seed}: keep-alive timer must be cleared`)
    assert.equal(handlers.size, 0, `seed ${seed}: signals must be detached`)
    assert.equal(leaseReleased, 1, `seed ${seed}: store lease must be released once`)
    assert.deepEqual(exits, [0], `seed ${seed}: exit(0) must run once`)
  }
})
