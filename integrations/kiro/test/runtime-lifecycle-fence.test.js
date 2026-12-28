import assert from 'node:assert/strict'
import { access, chmod, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { KiroAcp } from '../lib/acp.js'
import { createKiroRuntime } from '../lib/runtime.js'

const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

async function createMockKiroBin(t, stateDir) {
  const scriptDir = await mkdtemp(join(tmpdir(), 'kiro-lifecycle-mock-'))
  t.after(() => removeRoot(scriptDir))
  const mockBin = join(scriptDir, 'mock-kiro.mjs')
  await writeFile(mockBin, `#!/usr/bin/env node
import { randomUUID } from 'node:crypto'
import { appendFileSync, existsSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

const state = ${JSON.stringify(stateDir)}
const sessionsFile = join(state, 'sessions.json')
const readJSON = (file, fallback) => {
  try { return JSON.parse(readFileSync(file, 'utf8')) } catch { return fallback }
}
const waitGate = async (startedFile, holdFile) => {
  if (!existsSync(holdFile)) return
  writeFileSync(startedFile, '')
  while (existsSync(holdFile)) {
    await new Promise((resolve) => setTimeout(resolve, 15))
  }
}

if (process.argv.includes('--list-models')) {
  appendFileSync(join(state, 'list-models.log'), 'call\\n')
  await waitGate(join(state, 'list-models-started'), join(state, 'list-models-hold'))
  if (existsSync(join(state, 'list-models-fail'))) process.exit(1)
  process.stdout.write(JSON.stringify({
    models: [
      { model_id: 'auto', model_name: 'auto', context_window_tokens: 1000000 },
      { model_id: 'claude-sonnet-4.6', model_name: 'Claude Sonnet 4.6', context_window_tokens: 1000000 },
    ],
    default_model: 'auto',
  }), () => process.exit(0))
} else if (process.argv.includes('--list-sessions')) {
  appendFileSync(join(state, 'list-sessions.log'), 'call\\n')
  await waitGate(join(state, 'list-sessions-started'), join(state, 'list-sessions-hold'))
  const list = readJSON(sessionsFile, [])
  const byCwd = new Map()
  for (const s of list) {
    if (!byCwd.has(s.cwd)) byCwd.set(s.cwd, [])
    byCwd.get(s.cwd).push({ sessionId: s.sessionId, title: s.title || 'Test', updatedAt: s.updatedAt, source: 'v2' })
  }
  const groups = [...byCwd.entries()].map(([cwd, sessions]) => ({ cwd, complete: true, sessions }))
  process.stdout.write(JSON.stringify(groups), () => process.exit(0))
} else if (process.argv.includes('acp')) {
  appendFileSync(join(state, 'acp-spawns.log'), process.pid + '\\n')
  const write = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
  const modelsInfo = () => ({
    currentModelId: 'auto',
    availableModels: [{ modelId: 'auto', name: 'auto' }],
  })
  const lines = createInterface({ input: process.stdin, crlfDelay: Infinity })
  for await (const line of lines) {
    const { id, method, params } = JSON.parse(line)
    if (method === 'initialize') {
      write({ id, result: { protocolVersion: 1, agentInfo: { name: 'Mock Kiro' }, agentCapabilities: { loadSession: true, sessionCapabilities: {} } } })
    } else if (method === 'session/new') {
      const sid = randomUUID()
      write({ id, result: { sessionId: sid, models: modelsInfo() } })
    } else if (method === 'session/load') {
      await waitGate(join(state, 'load-started'), join(state, 'load-hold'))
      write({ method: 'session/update', params: { sessionId: params.sessionId, update: { sessionUpdate: 'user_message_chunk', content: { type: 'text', text: 'turn 1' } } } })
      write({ method: 'session/update', params: { sessionId: params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'reply 1' } } } })
      write({ id, result: { models: modelsInfo() } })
    } else if (method === 'session/prompt') {
      write({ method: 'session/update', params: { sessionId: params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'ok' } } } })
      write({ id, result: { stopReason: 'end_turn' } })
    }
  }
}
`)
  await chmod(mockBin, 0o755)
  return mockBin
}

test('stop() during start() listModels() does not resurrect rt.start() or leak scan timer', { timeout: 10_000 }, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-stop-listmodels-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const stateDir = join(root, 'mock-state')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(stateDir)])
  const mockBin = await createMockKiroBin(t, stateDir)
  const node = await startFakeNode(t, { strict: true })

  const hold = join(stateDir, 'list-models-hold')
  const started = join(stateDir, 'list-models-started')
  await writeFile(hold, '')

  const runtime = createKiroRuntime({
    bin: mockBin,
    socketPath: node.path,
    env: { ...process.env, HOME: home, USERPROFILE: home, KIRO_PERSONA_STATE: storage },
    retryMs: 20,
    scanMs: 40,
    idleMs: 5_000,
    sessionsDir: storage,
    log: () => {},
  })
  t.after(async () => {
    await rm(hold, { force: true })
    await runtime.stop()
    await removeRoot(root)
  })

  const starting = runtime.start()
  await until('listModels started', () => access(started).then(() => true, () => false))

  await runtime.stop()
  await rm(hold, { force: true })
  await starting

  const scansBefore = (await readFile(join(stateDir, 'list-sessions.log'), 'utf8')).trim().split('\n').filter(Boolean).length
  await new Promise((resolve) => setTimeout(resolve, 180))
  const scansAfter = (await readFile(join(stateDir, 'list-sessions.log'), 'utf8')).trim().split('\n').filter(Boolean).length

  assert.equal(node.hellos, 0, 'stopped runtime must not connect to the node after listModels finishes')
  assert.equal(scansAfter, scansBefore, 'stopped runtime must not start scanTimer after listModels finishes')
})

test('session.close() while loaded() is queued in readSlot aborts load instead of spawning a post-close worker', { timeout: 10_000 }, async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-close-loading-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const cwd = join(root, 'work')
  const stateDir = join(root, 'mock-state')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(cwd), mkdir(stateDir)])
  const mockBin = await createMockKiroBin(t, stateDir)

  const rawIds = [0, 1, 2, 3].map((i) => `11111111-1111-4111-8111-11111111110${i}`)
  await writeFile(join(stateDir, 'sessions.json'), JSON.stringify(
    rawIds.map((sessionId, i) => ({ sessionId, cwd, title: `Session ${i}`, updatedAt: new Date().toISOString() })),
  ))

  const node = await startFakeNode(t, { strict: true })
  const loadHold = Promise.withResolvers()
  const activeLoads = new Set()
  const targetLoaded = new Set()
  const origCall = KiroAcp.prototype.call
  t.mock.method(KiroAcp.prototype, 'call', async function (method, params, timeout) {
    if (method === 'session/load') {
      if (params?.sessionId === rawIds[3]) targetLoaded.add(this)
      else {
        activeLoads.add(params?.sessionId)
        await loadHold.promise
      }
    }
    return origCall.call(this, method, params, timeout)
  })

  const runtime = createKiroRuntime({
    bin: mockBin,
    socketPath: node.path,
    env: { ...process.env, HOME: home, USERPROFILE: home, KIRO_PERSONA_STATE: storage },
    retryMs: 20,
    scanMs: 60_000,
    idleMs: 60_000,
    sessionsDir: storage,
    log: () => {},
  })
  t.after(async () => {
    loadHold.resolve()
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await node.ready
  await until('sessions listed', () => (node.last('runtime.sessions')?.sessions?.length ?? 0) === 4)

  // Occupy all READ_WORKERS (3) slots so the 4th session queues in readSlot() before spawning a worker.
  const holders = rawIds.slice(0, 3).map((id) => node.peer.call('session.items', { session_id: `kiro-${id}` }))
  await until('3 read slots occupied', () => activeLoads.size === 3)

  const targetId = `kiro-${rawIds[3]}`
  const targetRead = node.peer.call('session.items', { session_id: targetId }).catch((err) => err)
  // Yield so targetRead enters readSlot() and queues behind the 3 active loads.
  await new Promise((resolve) => setTimeout(resolve, 40))

  // Close target session while its load is still waiting in readSlot().
  await node.peer.call('session.close', { session_id: targetId })

  // Release the 3 held loads; the already-closed 4th session must NOT spawn a worker or load.
  loadHold.resolve()
  await Promise.all(holders)
  await targetRead
  await new Promise((resolve) => setTimeout(resolve, 100))

  assert.equal(targetLoaded.size, 0, 'closed session must not spawn a worker after readSlot wakes')
  assert.ok(!node.last('runtime.session_pids')?.pids?.[targetId], 'closed session must not publish a worker PID')
})

test('seeded interleaving: stop() during startup gates and close() during in-flight loaded() never leak timers or workers', { timeout: 25_000 }, async (t) => {
  // Deterministic PRNG (mulberry32) selecting startup failure mode, gate, and release ordering.
  let seed = 0x2468ace1
  const nextRand = () => {
    seed = (seed + 0x6d2b79f5) | 0
    let z = Math.imul(seed ^ (seed >>> 15), 1 | seed)
    z ^= z + Math.imul(z ^ (z >>> 7), 61 | z)
    return ((z ^ (z >>> 14)) >>> 0) / 4294967296
  }

  // Part 1: 6 seeded stop() races during start() across list-sessions / list-models (success and error).
  for (let round = 0; round < 6; round++) {
    const root = await mkdtemp(join(tmpdir(), `kiro-seed-start-${round}-`))
    const storage = join(root, 'state')
    const home = join(root, 'home')
    const stateDir = join(root, 'mock-state')
    await Promise.all([mkdir(storage), mkdir(home), mkdir(stateDir)])
    const mockBin = await createMockKiroBin(t, stateDir)
    const node = await startFakeNode(t, { strict: true })

    const gate = round % 2 === 0 ? 'list-models' : 'list-sessions'
    const failModels = nextRand() < 0.5
    const hold = join(stateDir, `${gate}-hold`)
    const started = join(stateDir, `${gate}-started`)
    await writeFile(hold, '')
    if (failModels) await writeFile(join(stateDir, 'list-models-fail'), '')

    const runtime = createKiroRuntime({
      bin: mockBin,
      socketPath: node.path,
      env: { ...process.env, HOME: home, USERPROFILE: home, KIRO_PERSONA_STATE: storage },
      retryMs: 20,
      scanMs: 40,
      idleMs: 5_000,
      sessionsDir: storage,
      log: () => {},
    })
    try {
      const starting = runtime.start()
      await until(`round ${round} ${gate} started`, () => access(started).then(() => true, () => false))
      const stopping = runtime.stop()
      if (nextRand() < 0.5) {
        await stopping
        await rm(hold, { force: true })
      } else {
        await rm(hold, { force: true })
        await stopping
      }
      await starting
      const scansBefore = (await readFile(join(stateDir, 'list-sessions.log'), 'utf8')).trim().split('\n').filter(Boolean).length
      await new Promise((resolve) => setTimeout(resolve, 120))
      const scansAfter = (await readFile(join(stateDir, 'list-sessions.log'), 'utf8')).trim().split('\n').filter(Boolean).length
      assert.equal(node.hellos, 0, `round ${round}: stopped runtime connected to node`)
      assert.equal(scansAfter, scansBefore, `round ${round}: stopped runtime leaked scanTimer`)
    } finally {
      await rm(hold, { force: true })
      await runtime.stop()
      node.close()
      await removeRoot(root)
    }
  }

  // Part 2: 6 seeded close() vs loaded() interleavings at pre-spawn (scan) and post-spawn (initialize, session/load).
  const root = await mkdtemp(join(tmpdir(), 'kiro-seed-close-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const cwd = join(root, 'work')
  const stateDir = join(root, 'mock-state')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(cwd), mkdir(stateDir)])
  const mockBin = await createMockKiroBin(t, stateDir)
  const sessions = Array.from({ length: 6 }, (_, i) => ({
    sessionId: `22222222-2222-4222-8222-22222222220${i}`,
    cwd,
    title: `Seeded ${i}`,
    updatedAt: new Date().toISOString(),
  }))
  await writeFile(join(stateDir, 'sessions.json'), JSON.stringify(sessions))

  const node = await startFakeNode(t, { strict: true })
  const origCall = KiroAcp.prototype.call
  let active = null
  const spawned = new Set()
  t.mock.method(KiroAcp.prototype, 'call', async function (method, params, timeout) {
    spawned.add(this)
    if (active && !active.triggered && method === active.checkpoint) {
      active.triggered = true
      active.reached.resolve()
      await active.release.promise
    }
    return origCall.call(this, method, params, timeout)
  })

  const runtime = createKiroRuntime({
    bin: mockBin,
    socketPath: node.path,
    env: { ...process.env, HOME: home, USERPROFILE: home, KIRO_PERSONA_STATE: storage },
    retryMs: 20,
    scanMs: 60_000,
    idleMs: 60_000,
    sessionsDir: storage,
    log: () => {},
  })
  t.after(async () => {
    active?.release?.resolve()
    await runtime.stop()
    await removeRoot(root)
  })
  await runtime.start()
  await node.ready
  await until('seeded sessions listed', () => (node.last('runtime.sessions')?.sessions?.length ?? 0) === 6)

  const checkpoints = ['initialize', 'session/load']
  for (let round = 0; round < 6; round++) {
    const rawId = sessions[round].sessionId
    const sessionId = `kiro-${rawId}`
    spawned.clear()
    active = {
      checkpoint: checkpoints[round % checkpoints.length],
      triggered: false,
      reached: Promise.withResolvers(),
      release: Promise.withResolvers(),
    }
    const reading = node.peer.call('session.items', { session_id: sessionId }).catch((err) => err)
    await active.reached.promise
    const closing = node.peer.call('session.close', { session_id: sessionId })
    if (nextRand() < 0.5) active.release.resolve()
    else {
      await new Promise((resolve) => setTimeout(resolve, 30))
      active.release.resolve()
    }
    await closing
    await reading
    for (const w of spawned) {
      assert.equal(w.closed, true, `round ${round}: worker leaked after close() during ${active.checkpoint}`)
    }
    assert.ok(!node.last('runtime.session_pids')?.pids?.[sessionId], `round ${round}: PID leaked after close()`)
    active = null
  }
})
