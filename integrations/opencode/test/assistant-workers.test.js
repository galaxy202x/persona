import assert from 'node:assert/strict'
import { test } from 'node:test'
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createOpencodeCompanion } from '../lib/companion.js'
import { createAssistantWorkers } from '../lib/assistant-workers.js'

async function fixture(t, options = {}) {
  const home = mkdtempSync(join(tmpdir(), 'opencode-workers-'))
  const cwd = join(home, 'shared-project')
  mkdirSync(cwd)
  const record = join(home, 'requests.jsonl')
  writeFileSync(record, '')
  const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running'], tools: [{ name: 'probe', description: 'Fake probe', input_schema: { type: 'object', properties: {} } }] })
  const companion = createOpencodeCompanion({
    home, socketPath: node.path, bin: process.execPath, personadBin: fileURLToPath(new URL('./fake-persona.mjs', import.meta.url)),
    args: [fileURLToPath(new URL('./fake-acp-worker.mjs', import.meta.url))],
    env: { ...process.env, FAKE_OPENCODE_RECORD: record, ...(options.workerEnv ?? {}) },
    retryMs: 20, pushDelayMs: 5, assistantReapMs: 10,
    openDb: async () => ({ all: () => [], close() {} }),
    discoverModels: async () => [{ providerID: 'mock', id: 'one', name: 'One', variants: { low: {}, high: {} } }, { providerID: 'mock', id: 'two', name: 'Two', variants: { low: {}, high: {} } }],
    ...options,
  })
  t.after(async () => { await companion.stop(); rmSync(home, { recursive: true, force: true }) })
  await companion.start()
  await node.ready
  const calls = () => readFileSync(record, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const pids = () => node.last('runtime.assistant_pids')?.pids ?? {}
  const start = async (params = {}) => (await node.peer.call('session.start', { cwd, ...params })).session.session_id
  const call = (method, id, params = {}) => node.peer.call('session.' + method, { session_id: id, ...params })
  const row = (id) => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === id)
  return { node, companion, calls, pids, start, call, row }
}

test('same-directory assistants run their tools in their own processes, as themselves; ordinary Agents retain the shared process', async (t) => {
  const f = await fixture(t)
  const a = await f.start({ assistant: true })
  const b = await f.start({ assistant: true })
  const ordinary = await f.start()
  const sibling = await f.start()
  await until('dedicated worker PIDs', () => f.pids()[a] && f.pids()[b])
  assert.notEqual(f.pids()[a], f.pids()[b])
  const created = f.calls().filter((r) => r.method === 'session/new')
  assert.equal(created.length, 4)
  assert.equal(created[2].worker, created[3].worker)
  assert.ok(!Object.values(f.pids()).includes(created[2].worker))
  const spawned = f.calls().filter((r) => r.started)
  for (const worker of spawned.slice(0, 2)) {
    assert.equal(worker.args[worker.args.indexOf('--port') + 1], '0')
    assert.equal(worker.args[worker.args.indexOf('--hostname') + 1], '127.0.0.1')
    assert.ok(worker.args.includes('--no-mdns'))
  }
  assert.equal(spawned[2].args.includes('--port'), false, 'ordinary shared-process arguments retain their prior behavior')
  assert.equal(f.node.hello.caps.supervision_policy, undefined)
  await Promise.all([f.call('send', a, { text: 'probe' }), f.call('send', b, { text: 'probe' })])
  const used = () => f.calls().filter((r) => r.tool)
  await until('both tool calls', () => used().length === 2)
  for (const id of [a, b]) {
    const { above, pid, ...told } = used().find((r) => r.session === id)
    assert.deepEqual(told, { tool: 'probe', session: id, assistant: '1', args: ['mcp'] })
    assert.ok(above.includes(f.pids()[id]), 'the tools run below the conversation they act as')
  }
  await f.call('send', sibling, { text: 'probe' })
  await until('the ordinary Agent call', () => f.node.toolCalls.length === 1)
  assert.deepEqual([f.node.toolCalls[0].session_id, Boolean(f.node.toolCalls[0].assistant), used().length], [sibling, false, 2])
  const before = f.calls().filter((r) => r.ended === b).length
  await f.call('send', ordinary, { text: 'foreign:' + a })
  await f.call('send', b, { text: 'foreign:' + a })
  await until('ordinary and sibling turns settled', () => f.calls().some((r) => r.ended === ordinary) && f.calls().filter((r) => r.ended === b).length > before)
  const items = await f.node.peer.call('session.items', { session_id: a })
  assert.equal(items.items.some((r) => r.text === 'must not cross sessions'), false)
  assert.equal(f.companion.live.get(sibling).assistant, false)
})

test('crashing a worker fails its active turn, withdraws its card and PID, and spares another assistant', async (t) => {
  const f = await fixture(t)
  const a = await f.start({ assistant: true })
  const b = await f.start({ assistant: true })
  await until('PIDs', () => f.pids()[a] && f.pids()[b])
  const pid = f.pids()[a], stable = f.pids()[b]
  const answer = Promise.withResolvers()
  f.node.resolve = () => answer.promise
  await f.call('send', a, { text: 'ask' })
  await until('permission card', () => f.node.asked.some((r) => r.session_id === a))
  process.kill(pid, 'SIGKILL')
  await until('failed turn and cleared PID', () => f.row(a)?.turn_error && !f.pids()[a] && f.row(a)?.status !== 'working')
  assert.equal(f.pids()[b], stable)
  await until('permission withdrawn', () => f.node.all('interaction.cancel').some((r) => r.id === f.node.asked[0].id))
  await f.call('send', a, { text: 'resume' })
  await until('replacement resumed', () => f.pids()[a] && f.pids()[a] !== pid && f.calls().some((r) => r.method === 'session/resume' && r.params.sessionId === a && r.worker === f.pids()[a]))
  const resumed = f.calls().findLast((r) => r.method === 'session/resume' && r.params.sessionId === a)
  assert.equal(resumed.worker, f.pids()[a])
  assert.equal(f.calls().some((r) => r.method === 'session/load' && r.params.sessionId === a), false)
  answer.resolve({ allow: true })
})

test('idle reaping preserves active, queued and permission-held workers; resume replays acknowledged execution options', async (t) => {
  const f = await fixture(t, { assistantIdleMs: 250 })
  const busy = await f.start({ assistant: true, prompt: 'hold' })
  await f.call('send', busy, { text: 'queued' })
  const pending = Promise.withResolvers()
  f.node.resolve = () => pending.promise
  const asking = await f.start({ assistant: true, prompt: 'ask' })
  await until('permission', () => f.node.asked.some((r) => r.session_id === asking))
  const idle = await f.start({ assistant: true, model: 'mock/two', effort: 'high', mode: 'plan' })
  await until('idle PID', () => f.pids()[idle])
  const first = f.pids()[idle]
  await until('only idle reaped', () => !f.pids()[idle] && f.pids()[busy] && f.pids()[asking])
  await until('idle process exited', () => { try { process.kill(first, 0); return false } catch (err) { assert.equal(err.code, 'ESRCH'); return true } })
  await f.call('send', idle, { text: 'probe' })
  await until('replayed options and prompt', () => f.calls().some((r) => r.ended === idle))
  const sequence = f.calls().filter((r) => r.params?.sessionId === idle && r.worker !== first)
  assert.equal(sequence[0].method, 'session/resume')
  const prompt = sequence.findIndex((r) => r.method === 'session/prompt')
  assert.deepEqual(f.calls().filter((r) => r.tool).map((r) => [r.session, r.above.includes(f.pids()[idle])]), [[idle, true]], 'its tools resume with it')
  assert.ok(sequence.slice(0, prompt).some((r) => r.method === 'session/set_config_option' && r.params.configId === 'model' && r.params.value === 'mock/two'))
  assert.ok(sequence.slice(0, prompt).some((r) => r.params.configId === 'variant' && r.params.value === 'high'))
  assert.ok(sequence.slice(0, prompt).some((r) => r.params.configId === 'mode' && r.params.value === 'plan'))
  await f.call('interrupt', busy)
  pending.resolve({ allow: true })
})

test('worker capacity returns busy when all are in use and otherwise retires only an idle worker', async (t) => {
  const f = await fixture(t, { maxAssistantWorkers: 2 })
  const a = await f.start({ assistant: true, prompt: 'hold' })
  const b = await f.start({ assistant: true, prompt: 'hold' })
  await until('both prompts active', () => f.calls().filter((r) => r.method === 'session/prompt').length === 2)
  await assert.rejects(f.start({ assistant: true }), (r) => r.code === 'busy')
  assert.equal(f.calls().filter((r) => r.started).length, 2)
  await f.call('interrupt', a)
  const old = f.pids()[a], other = f.pids()[b]
  const c = await f.start({ assistant: true })
  await until('replacement admitted', () => f.pids()[c])
  assert.equal(f.pids()[a], undefined)
  assert.equal(f.pids()[b], other)
  assert.throws(() => process.kill(old, 0), { code: 'ESRCH' })
  assert.notEqual(f.pids()[c], other)
})

test('admission reserves a slot before a native session id exists and an in-flight control/fork is never idle', async () => {
  let count = 0, timestamp = Date.now()
  const pool = createAssistantWorkers({ limit: 1, idleMs: 1, now: () => timestamp, create: () => ({ stop: async () => count-- }), busy: (s) => s.forking, retiring: () => {} })
  const first = await pool.reserve(); count++
  await assert.rejects(pool.reserve(), (r) => r.code === 'busy')
  pool.bind(first, { id: 'one', forking: true }); pool.release(first); timestamp += 100
  await pool.reap(); assert.equal(count, 1)
  await assert.rejects(pool.reserve(), (r) => r.code === 'busy')
  first.session.forking = false
  const leased = await pool.acquire(first.session)
  await pool.reap(); assert.equal(count, 1)
  pool.release(leased)
  timestamp += 2 // idle time starts when the final lease is released
  await pool.reap(); assert.equal(count, 0)
  await pool.stop()
})

test('policy rejection starts no worker and shutdown removes every owned execution process', async (t) => {
  const f = await fixture(t)
  await assert.rejects(f.start({ assistant: true, supervision_instructions: 'test policy' }), (err) => err.code === 'assistant_supervision_runtime')
  assert.equal(f.calls().length, 0)
  const a = await f.start({ assistant: true }), b = await f.start({ assistant: true })
  await until('worker PID publication', () => f.pids()[a] && f.pids()[b])
  const owned = [f.pids()[a], f.pids()[b]]
  await f.companion.stop()
  for (const pid of owned) assert.throws(() => process.kill(pid, 0), { code: 'ESRCH' })
  assert.equal(f.companion.assistantWorkers.workers.size, 0)
})

test('one retirement failure does not strand other workers during shutdown', async () => {
  const stopped = []
  const pool = createAssistantWorkers({ create: () => ({ stop: async () => stopped.push(true) }), busy: () => false, retiring: (worker) => {
    if (worker.session.id === 'one') throw new Error('cleanup failed')
  } })
  for (const id of ['one', 'two']) {
    const worker = await pool.reserve(); pool.bind(worker, { id }); pool.release(worker)
  }
  await assert.rejects(pool.stop(), /cleanup failed/)
  assert.equal(stopped.length, 2)
  assert.equal(pool.workers.size, 0)
})

test('a crashed assistant group leader cannot leave its native server descendant alive', { skip: process.platform !== 'linux' }, async (t) => {
  const f = await fixture(t, { workerEnv: { FAKE_OPENCODE_CHILD: '1' } })
  const id = await f.start({ assistant: true })
  await until('owned process tree', () => f.pids()[id] && f.calls().some((r) => r.descendant))
  const child = f.calls().find((r) => r.descendant).descendant
  t.after(() => { try { process.kill(child, 'SIGKILL') } catch {} })
  process.kill(f.pids()[id], 'SIGKILL')
  await until('native descendant terminated', () => {
    try { return /^State:\s+Z/m.test(readFileSync(`/proc/${child}/status`, 'utf8')) }
    catch (err) { if (err.code === 'ENOENT') return true; throw err }
  })
})

function attributionPool(options = {}) {
  let timestamp = 1_000
  const created = []
  const stopped = []
  const events = []
  const pool = createAssistantWorkers({
    limit: options.limit ?? 2,
    idleMs: options.idleMs ?? 100,
    now: () => timestamp,
    busy: () => false,
    retiring: () => {},
    onAttribution: (event) => events.push(event),
    create: async (worker) => {
      created.push(worker)
      return { stop: async () => stopped.push(worker.generation) }
    },
  })
  return {
    pool, events, stopped,
    advance(ms) { timestamp += ms },
  }
}

test('worker attribution distinguishes cold start, reuse and generation', async () => {
  const { pool, events } = attributionPool()
  const session = { id: 'sess-1', prompt: 'secret prompt text' }
  const first = await pool.acquire(session)
  const second = await pool.acquire(session)
  assert.equal(first, second)
  assert.equal(events.filter((e) => e.event === 'worker_start').length, 1)
  const started = events.find((e) => e.event === 'worker_start')
  assert.equal(started.start_type, 'cold_start')
  assert.equal(started.session, 'sess-1')
  assert.equal(started.generation, 1)
  const reused = events.filter((e) => e.event === 'worker_reuse')
  assert.equal(reused.length, 1)
  assert.equal(reused[0].start_type, 'reuse')
  assert.equal(reused[0].generation, 1)
  assert.ok(!JSON.stringify(events).includes('secret prompt text'), 'attribution must not carry prompt text')
  await pool.stop()
})

test('capacity eviction records the capacity reason and idle span without sleeping', async () => {
  const { pool, events, advance } = attributionPool({ limit: 1 })
  const session = { id: 'sess-cap' }
  const worker = await pool.acquire(session)
  pool.release(worker)
  advance(250)
  const replacement = await pool.reserve({})
  pool.bind(replacement, { id: 'sess-cap-2' })
  const exit = events.find((e) => e.event === 'worker_exit' && e.session === 'sess-cap')
  assert.ok(exit, 'expected an exit event for the evicted worker')
  assert.equal(exit.reason, 'capacity')
  assert.equal(exit.idle_ms, 250)
  assert.equal(exit.generation, 1)
  await pool.stop()
})

test('idle reap records the idle reason and idle span', async () => {
  const { pool, events, advance } = attributionPool({ idleMs: 100 })
  const worker = await pool.acquire({ id: 'sess-idle' })
  pool.release(worker)
  advance(101)
  await pool.reap()
  const exit = events.find((e) => e.event === 'worker_exit' && e.session === 'sess-idle')
  assert.equal(exit.reason, 'idle')
  assert.equal(exit.idle_ms, 101)
  await pool.stop()
})

test('shutdown attributes the stopping reason and keeps the bounded ring', async () => {
  const { pool, events } = attributionPool()
  await pool.acquire({ id: 'sess-stop' })
  await pool.stop()
  const exit = events.find((e) => e.event === 'worker_exit')
  assert.equal(exit.reason, 'stopping')
  assert.equal(pool.attributionEvents.length, events.length)
})

test('stop() during an in-flight create() retires the created worker and rejects acquire/reserve with runtime_away', async () => {
  let markEntered
  let resolveCreate
  const entered = new Promise((resolve) => { markEntered = resolve })
  const created = new Promise((resolve) => { resolveCreate = resolve })
  const stopped = []
  const retired = []
  const createdSeeds = []

  const pool = createAssistantWorkers({
    limit: 2,
    idleMs: 10_000,
    busy: () => false,
    retiring: async (worker) => { retired.push(worker.generation) },
    create: async (worker, seed) => {
      createdSeeds.push(seed.id)
      if (seed.id === 's1') {
        markEntered()
        return created
      }
      return { stop: async () => stopped.push(worker.generation) }
    },
  })

  const session = { id: 's1' }
  const firstAcquire = pool.acquire(session)
  const queuedAcquire = pool.acquire({ id: 's2' })
  await entered

  const stopPromise = pool.stop()
  resolveCreate({ stop: async () => stopped.push(1) })

  await assert.rejects(firstAcquire, (err) => err?.code === 'runtime_away')
  await assert.rejects(queuedAcquire, (err) => err?.code === 'runtime_away')
  await stopPromise

  assert.equal(session.worker, undefined, 'stopped acquire must not bind a worker to the session')
  assert.deepEqual(createdSeeds, ['s1'], 'queued acquire must not spawn after stop()')
  assert.deepEqual(stopped, [1], 'worker created mid-stop must be stopped')
  assert.deepEqual(retired, [1], 'worker created mid-stop must run retiring hook')
  assert.equal(pool.workers.size, 0)
  assert.equal(pool.sessions.size, 0)
})

test('stop() during capacity eviction inside reserve() aborts before spawning a replacement worker', async () => {
  let markEvicting
  let releaseEvict
  const evicting = new Promise((resolve) => { markEvicting = resolve })
  const allowEvict = new Promise((resolve) => { releaseEvict = resolve })
  let spawns = 0

  const pool = createAssistantWorkers({
    limit: 1,
    idleMs: 10_000,
    busy: () => false,
    retiring: async () => {
      markEvicting()
      await allowEvict
    },
    create: async () => {
      spawns++
      return { stop: async () => {} }
    },
  })

  const first = await pool.acquire({ id: 'old' })
  pool.release(first)
  const second = pool.reserve({ id: 'new' })
  await evicting

  const stopPromise = pool.stop()
  releaseEvict()

  await assert.rejects(second, (err) => err?.code === 'runtime_away')
  await stopPromise
  assert.equal(spawns, 1, 'stop() during capacity eviction must not spawn the replacement worker')
  assert.equal(pool.workers.size, 0)
})
