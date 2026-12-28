import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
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

test('dsh companion CLI handles SIGTERM cleanly during sessionPersistence startup wait', async (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'persona-dsh-cli-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))

  const dshDir = join(dir, 'fake-dsh')
  const cordisDir = join(dshDir, 'node_modules', '@deepseek-ai', 'cordis')
  const persistDir = join(dshDir, 'node_modules', '@deepseek-ai', 'dsh-session-persistence-jsonl')
  mkdirSync(cordisDir, { recursive: true })
  mkdirSync(persistDir, { recursive: true })
  writeFileSync(join(dshDir, 'package.json'), JSON.stringify({ name: 'fake-dsh', type: 'module' }))
  writeFileSync(join(cordisDir, 'package.json'), JSON.stringify({ name: '@deepseek-ai/cordis', type: 'module', main: 'index.js' }))
  writeFileSync(join(cordisDir, 'index.js'), 'export class Context { plugin() {} get() { return null } stop() {} }\n')
  writeFileSync(join(persistDir, 'package.json'), JSON.stringify({ name: '@deepseek-ai/dsh-session-persistence-jsonl', type: 'module', main: 'index.js' }))
  writeFileSync(join(persistDir, 'index.js'), 'export default {}\n')

  const child = spawn(process.execPath, [
    ENTRY,
    '--dsh', dshDir,
    '--home', join(dir, 'dsh-home'),
    '--socket', join(dir, 'runtime.sock'),
  ], { stdio: ['ignore', 'ignore', 'pipe'] })
  let stderr = ''
  child.stderr.on('data', (chunk) => { stderr += String(chunk) })
  const exited = new Promise((resolve) => child.once('exit', (code, signal) => resolve({ code, signal })))

  await new Promise((r) => setTimeout(r, 150))
  child.kill('SIGTERM')

  const killTimer = setTimeout(() => child.kill('SIGKILL'), 2_000)
  const { code, signal } = await exited
  clearTimeout(killTimer)

  assert.equal(signal, null, `expected clean SIGTERM exit during startup wait, stderr=${stderr}`)
  assert.equal(code, 0, `expected exit 0, got ${code}, stderr=${stderr}`)
})

test('runDshCompanion aborts persistence wait on SIGTERM and stops Cordis context without starting files', async () => {
  const { runDshCompanion } = await import('../companion.mjs')
  const handlers = new Map()
  const exits = []
  let ctxStopped = 0
  let filesCreated = false

  class FakeContext {
    plugin() {}
    get() { return null }
    async stop() { ctxStopped++ }
  }

  const runPromise = runDshCompanion({
    argv: ['node', 'companion.mjs', '--dsh', '/fake-dsh', '--home', '/fake-home'],
    importerFn: () => async (spec) => (spec === '@deepseek-ai/cordis' ? { Context: FakeContext } : {}),
    createFilesFn: () => {
      filesCreated = true
      return { start: async () => {}, stop: async () => {} }
    },
    log: () => {},
    exit: (code) => exits.push(code),
    onSignal: (sig, fn) => handlers.set(sig, fn),
    offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
    setKeepAlive: () => Symbol('alive'),
    clearKeepAlive: () => {},
    pollMs: 5,
    persistenceTimeoutMs: 5_000,
  })

  await new Promise((r) => setTimeout(r, 20))
  handlers.get('SIGTERM')()
  await runPromise
  await new Promise((r) => setImmediate(r))

  assert.equal(filesCreated, false)
  assert.equal(ctxStopped, 1)
  assert.equal(handlers.size, 0)
  assert.deepEqual(exits, [0])
})

test('runDshCompanion awaits async files.stop() and ctx.stop() once before exiting and catches stop rejections', async () => {
  const { runDshCompanion } = await import('../companion.mjs')
  const handlers = new Map()
  const stopGate = deferred()
  const events = []
  const logs = []
  let stops = 0

  class FakeContext {
    plugin() {}
    get() { return { list: async () => [], open: async () => {} } }
    async stop() { events.push('ctx-stop') }
  }

  let unhandled = null
  const onUnhandled = (err) => { unhandled = err }
  process.on('unhandledRejection', onUnhandled)
  try {
    await runDshCompanion({
      argv: ['node', 'companion.mjs', '--dsh', '/fake-dsh', '--home', '/fake-home'],
      importerFn: () => async (spec) => (spec === '@deepseek-ai/cordis' ? { Context: FakeContext } : {}),
      createFilesFn: () => ({
        start: async () => {},
        stop: async () => {
          stops++
          events.push('files-stop-begin')
          await stopGate.promise
          events.push('files-stop-end')
          throw new Error('socket stop error')
        },
      }),
      log: (m) => logs.push(String(m)),
      exit: (code) => events.push(`exit:${code}`),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
      setKeepAlive: () => Symbol('alive'),
      clearKeepAlive: () => events.push('keepalive-cleared'),
    })

    handlers.get('SIGTERM')()
    handlers.get('SIGINT')?.()
    await Promise.resolve()

    assert.equal(stops, 1)
    assert.deepEqual(events, ['keepalive-cleared', 'files-stop-begin'])

    stopGate.resolve()
    await new Promise((r) => setImmediate(r))
    await new Promise((r) => setImmediate(r))

    assert.equal(unhandled, null)
    assert.deepEqual(events, ['keepalive-cleared', 'files-stop-begin', 'files-stop-end', 'ctx-stop', 'exit:0'])
    assert.ok(logs.some((m) => m.includes('socket stop error')))
    assert.equal(handlers.size, 0)
  } finally {
    process.off('unhandledRejection', onUnhandled)
  }
})

test('bounded seeded interleavings of dsh companion startup, signals, and stop preserve single-stop invariants', async () => {
  const { runDshCompanion } = await import('../companion.mjs')
  for (let seed = 1; seed <= 64; seed++) {
    const rng = mulberry32(seed)
    const handlers = new Map()
    const importGate = deferred()
    const startGate = deferred()
    const stopGate = deferred()
    const exits = []
    const logs = []
    let filesCreated = false
    let filesStops = 0
    let ctxCreated = false
    let ctxStops = 0
    let liveHandle = null
    let signaled = false
    let startFailedBeforeSignal = false
    let importSettled = false
    let startSettled = false
    const startFails = rng() < 0.4

    class FakeContext {
      constructor() { ctxCreated = true }
      plugin() {}
      get() { return { list: async () => [], open: async () => {} } }
      async stop() { ctxStops++ }
    }

    const settleImport = () => {
      if (importSettled) return
      importSettled = true
      importGate.resolve()
    }
    const settleStart = () => {
      if (startSettled) return
      startSettled = true
      if (startFails) {
        if (!signaled) startFailedBeforeSignal = true
        startGate.reject(new Error(`dsh-start-fail-${seed}`))
      } else {
        startGate.resolve()
      }
    }

    const runPromise = runDshCompanion({
      argv: ['node', 'companion.mjs', '--dsh', '/fake-dsh', '--home', '/fake-home'],
      importerFn: () => async (spec) => {
        await importGate.promise
        return spec === '@deepseek-ai/cordis' ? { Context: FakeContext } : {}
      },
      createFilesFn: () => {
        filesCreated = true
        return {
          start: () => startGate.promise,
          stop: async () => { filesStops++; await stopGate.promise },
        }
      },
      log: (m) => logs.push(String(m)),
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
      setKeepAlive: () => { liveHandle = Symbol('alive'); return liveHandle },
      clearKeepAlive: (id) => { if (liveHandle === id) liveHandle = null },
    })

    const ops = [
      () => settleImport(),
      () => { if (filesCreated) settleStart() },
      () => {
        const fn = handlers.get(rng() < 0.5 ? 'SIGTERM' : 'SIGINT')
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
      await Promise.resolve()
    }
    if (!released) stopGate.resolve()
    if (!importSettled) settleImport()
    await Promise.resolve()
    await Promise.resolve()
    if (filesCreated && !startSettled) settleStart()

    await runPromise
    await new Promise((r) => setImmediate(r))
    await new Promise((r) => setImmediate(r))

    assert.equal(filesStops, filesCreated ? 1 : 0, `seed ${seed}: files.stop() must match creation`)
    assert.equal(ctxStops, ctxCreated ? 1 : 0, `seed ${seed}: ctx.stop() must match creation`)
    assert.equal(liveHandle, null, `seed ${seed}: keep-alive timer must never leak`)
    assert.equal(handlers.size, 0, `seed ${seed}: signal handlers must be detached`)
    assert.equal(exits.length, 1, `seed ${seed}: exit must be invoked once`)
    if (filesCreated && startFailedBeforeSignal) {
      assert.equal(exits[0], 1, `seed ${seed}: startup failure must exit 1`)
      assert.ok(logs.some((m) => m.includes(`dsh-start-fail-${seed}`)))
    } else {
      assert.equal(exits[0], 0, `seed ${seed}: signal shutdown must exit 0`)
    }
  }
})
