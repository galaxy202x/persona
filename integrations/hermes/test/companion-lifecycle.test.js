import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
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

test('SIGTERM during Hermes companion startup exits 0 without spurious startup errors', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'persona-hermes-companion-'))
  t.after(() => rm(dir, { recursive: true, force: true }))

  const marker = join(dir, 'started')
  const fakeHermes = join(dir, 'fake-hermes.mjs')
  await writeFile(fakeHermes, [
    '#!/usr/bin/env node',
    'import { writeFileSync } from "node:fs"',
    'import { createInterface } from "node:readline"',
    'let listId = null',
    'const rl = createInterface({ input: process.stdin })',
    'rl.on("line", (line) => {',
    '  const msg = JSON.parse(line)',
    '  if (msg.method === "initialize") {',
    '    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { protocolVersion: 1, agentInfo: { name: "hermes-agent" }, agentCapabilities: { loadSession: true, sessionCapabilities: { list: {} } } } }) + "\\n")',
    '  } else if (msg.method === "session/list") {',
    '    listId = msg.id',
    `    writeFileSync(${JSON.stringify(marker)}, "ready")`,
    '  }',
    '})',
    'rl.on("close", () => {',
    '  if (listId != null) process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: listId, error: { code: -32000, message: "shutting down" } }) + "\\n")',
    '  setTimeout(() => process.exit(0), 150)',
    '})',
  ].join('\n') + '\n')
  await chmod(fakeHermes, 0o755)

  const child = spawn(process.execPath, [companion, '--hermes-bin', fakeHermes, '--socket', join(dir, 'runtime.sock')], {
    env: { ...process.env, HERMES_HOME: join(dir, 'hermes-home') },
    stdio: ['ignore', 'pipe', 'pipe'],
  })
  let stderr = ''
  child.stderr.on('data', (chunk) => { stderr += String(chunk) })
  const exited = new Promise((resolve) => child.once('exit', (code, signal) => resolve({ code, signal })))

  const deadline = Date.now() + 5_000
  while (!existsSync(marker)) {
    if (Date.now() > deadline) throw new Error(`fake-hermes did not start; stderr=${stderr}`)
    await new Promise((r) => setTimeout(r, 20))
  }

  child.kill('SIGTERM')
  const killTimer = setTimeout(() => child.kill('SIGKILL'), 3_000)
  const { code, signal } = await exited
  clearTimeout(killTimer)

  assert.equal(signal, null, `expected clean exit, got signal=${signal}, stderr=${stderr}`)
  assert.equal(code, 0, `expected exit 0 on SIGTERM during startup, got ${code}, stderr=${stderr}`)
  assert.equal(stderr.trim(), '', `SIGTERM during startup must not log spurious fatal errors, got: ${stderr}`)
})

test('runCompanion fences repeated signals and handles stop rejections without unhandled errors', async () => {
  const handlers = new Map()
  const logs = []
  const exits = []
  const stopGate = deferred()
  let stops = 0
  let cleared = 0

  await runCompanion({
    values: {},
    log: (m) => logs.push(m),
    exit: (code) => exits.push(code),
    onSignal: (sig, fn) => handlers.set(sig, fn),
    offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
    setKeepAlive: () => Symbol('alive'),
    clearKeepAlive: () => { cleared++ },
    createRuntimeFn: () => ({
      async start() {},
      async stop() { stops++; await stopGate.promise; throw new Error('stop boom') },
    }),
  })

  handlers.get('SIGTERM')()
  handlers.get('SIGINT')()
  stopGate.resolve()
  await new Promise((r) => setImmediate(r))

  assert.equal(stops, 1)
  assert.equal(cleared, 1)
  assert.deepEqual(exits, [0])
  assert.equal(handlers.size, 0)
  assert.ok(logs.some((m) => m.includes('stop boom')))
})

test('bounded seeded interleavings of start resolve/reject and SIGTERM/SIGINT preserve single-stop and exit invariants', async () => {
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
      values: {},
      log: (m) => logs.push(m),
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
      setKeepAlive: () => { liveHandle = Symbol('alive'); return liveHandle },
      clearKeepAlive: (id) => { if (liveHandle === id) liveHandle = null },
      createRuntimeFn: () => ({
        start: () => startGate.promise,
        stop: async () => { stops++; await stopGate.promise },
      }),
    })

    const startFails = rng() < 0.45
    const ops = [
      () => {
        if (startFails) {
          if (!signaled) startFailedBeforeSignal = true
          startGate.reject(new Error(`hermes-start-fail-${seed}`))
        } else {
          startGate.resolve()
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
    await new Promise((r) => setImmediate(r))

    assert.equal(stops, 1, `seed ${seed}: stop() must run exactly once`)
    assert.equal(liveHandle, null, `seed ${seed}: keep-alive timer must be cleared`)
    assert.equal(handlers.size, 0, `seed ${seed}: signal handlers must be detached`)
    assert.equal(exits.length, 1, `seed ${seed}: exit must be invoked once`)
    if (startFailedBeforeSignal) {
      assert.equal(exits[0], 1, `seed ${seed}: startup failure must exit 1`)
      assert.ok(logs.some((m) => m.includes(`hermes-start-fail-${seed}`)), `seed ${seed}: startup failure must log`)
    } else {
      assert.equal(exits[0], 0, `seed ${seed}: signal shutdown must exit 0`)
      assert.deepEqual(logs, [], `seed ${seed}: signal shutdown must not log spurious startup errors`)
    }
  }
})
