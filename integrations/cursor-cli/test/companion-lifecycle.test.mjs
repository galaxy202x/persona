import assert from 'node:assert/strict'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createCursorRuntime } from '../companion.mjs'

function seeded(seed) {
  let state = seed | 0
  return (bound) => {
    state ^= state << 13
    state ^= state >>> 17
    state ^= state << 5
    return (state >>> 0) % bound
  }
}

test('stop() followed by start() restarts the runtime and resumes polling', { timeout: 5000 }, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-restart-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const node = await startFakeNode(t)
  let polls = 0
  const terminal = {
    async available() {
      polls++
      return new Map()
    },
  }
  const runtime = createCursorRuntime({ root, socketPath: node.path, pollMs: 20, terminal, log() {} })
  t.after(() => runtime.stop())

  await runtime.start()
  await node.ready
  assert.equal(node.hellos, 1)

  runtime.stop()
  const pollsAtStop = polls
  await new Promise((r) => setTimeout(r, 60))
  assert.equal(polls, pollsAtStop, 'stopped runtime must not keep polling')

  // Restart after stop(): must reconnect and resume polling.
  await runtime.start()
  await until('second hello after restart', () => node.hellos >= 2, 2000)
  await until('poll resumes after restart', () => polls > pollsAtStop + 1, 2000)
})

test('overlapping start() and stop()/start() during in-flight poll never spawn duplicate poll loops', { timeout: 5000 }, async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-duploop-'))
  t.after(() => rm(root, { recursive: true, force: true }))

  const pending = []
  let activeInFlight = 0
  let maxConcurrentPolls = 0
  const terminal = {
    available() {
      activeInFlight++
      if (activeInFlight > maxConcurrentPolls) maxConcurrentPolls = activeInFlight
      const d = Promise.withResolvers()
      pending.push(d)
      return d.promise.finally(() => {
        activeInFlight--
      })
    },
  }

  const runtime = createCursorRuntime({
    root,
    socketPath: join(root, 'unused.sock'),
    pollMs: 50,
    terminal,
    log() {},
  })
  t.after(() => runtime.stop())

  // Duplicate concurrent start() must share the single active lifecycle.
  const s1 = runtime.start()
  const s2 = runtime.start()
  await new Promise((r) => setImmediate(r))
  assert.equal(pending.length, 1, 'duplicate start() must not launch a second concurrent initial refresh')
  pending.shift().resolve(new Map())
  await Promise.all([s1, s2])

  // Trigger first poll, then stop() and restart while old poll is still awaiting terminal.available().
  t.mock.timers.tick(50)
  await new Promise((r) => setImmediate(r))
  assert.equal(pending.length, 1, 'expected one in-flight poll')
  const stalePoll = pending.shift()

  runtime.stop()
  const restart = runtime.start()
  await new Promise((r) => setImmediate(r))
  assert.equal(pending.length, 1, 'expected one initial refresh for restarted generation')
  pending.shift().resolve(new Map())
  await restart

  // Resolve the stale poll from the previous generation. It must NOT arm a second poll timer.
  stalePoll.resolve(new Map([['cursor-cli-stale', 'native']]))
  await new Promise((r) => setImmediate(r))

  // Advance one poll interval: exactly one poll (for the current generation) should run.
  t.mock.timers.tick(50)
  await new Promise((r) => setImmediate(r))
  assert.equal(pending.length, 1, 'stale poll completion must not spawn a duplicate poll loop')

  // Clean shutdown: resolve remaining work and confirm zero subsequent polls.
  runtime.stop()
  pending.shift().resolve(new Map())
  await new Promise((r) => setImmediate(r))
  t.mock.timers.tick(500)
  await new Promise((r) => setImmediate(r))
  assert.equal(pending.length, 0, 'stopped runtime must schedule no further polls')
})

test('seeded interleaving: start/stop/restart/in-flight poll maintains single-loop and post-stop quiescence', { timeout: 10000 }, async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-seeded-'))
  t.after(() => rm(root, { recursive: true, force: true }))

  for (let seed = 1; seed <= 32; seed++) {
    const nextInt = seeded(seed * 9973 + 41)
    const pending = []
    let totalCalls = 0
    const terminal = {
      available() {
        totalCalls++
        const d = Promise.withResolvers()
        pending.push(d)
        return d.promise
      },
    }

    const runtime = createCursorRuntime({
      root,
      socketPath: join(root, `unused-${seed}.sock`),
      pollMs: 40,
      terminal,
      log() {},
    })

    const flush = async () => {
      await new Promise((r) => setImmediate(r))
      await new Promise((r) => setImmediate(r))
    }

    let running = false
    let startPromises = []
    for (let step = 0; step < 24; step++) {
      const op = nextInt(5)
      if (op === 0) {
        running = true
        startPromises.push(runtime.start())
      } else if (op === 1) {
        running = false
        runtime.stop()
      } else if (op === 2 && pending.length > 0) {
        const idx = nextInt(pending.length)
        const [d] = pending.splice(idx, 1)
        d.resolve(new Map([[`s-${seed}-${step}`, 'native']]))
      } else if (op === 3) {
        t.mock.timers.tick(45)
      } else {
        await flush()
      }
      await flush()
    }

    // Stop and drain all in-flight promises.
    running = false
    runtime.stop()
    while (pending.length > 0) pending.shift().resolve(new Map())
    await Promise.allSettled(startPromises)
    await flush()

    const callsAtStop = totalCalls
    t.mock.timers.tick(400)
    await flush()
    assert.equal(totalCalls, callsAtStop, `seed=${seed}: stopped runtime fired ${totalCalls - callsAtStop} extra poll(s)`)

    // Restart cleanly and verify exactly one poll per interval.
    const restarted = runtime.start()
    await flush()
    assert.equal(pending.length, 1, `seed=${seed}: restart should perform one initial core refresh`)
    pending.shift().resolve(new Map())
    await restarted
    await flush()

    t.mock.timers.tick(40)
    await flush()
    assert.equal(pending.length, 1, `seed=${seed}: restarted runtime should have exactly one active poll loop`)
    runtime.stop()
    pending.shift().resolve(new Map())
    await flush()
  }
})
