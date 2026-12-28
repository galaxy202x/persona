import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createBackgroundWork } from '../lib/background-work.js'
import { agentRow, nativeBackgroundOf } from '../lib/map.js'
import { agentSnapshot } from './fake-paseo.js'

const tick = () => new Promise((resolve) => setImmediate(resolve))
const job = (id) => ({ id, kind: 'shell', description: null, startedAt: '2026-11-16T00:00:00Z' })
function setup(request) {
  return createBackgroundWork({ request, changed() {}, log() {} })
}

test('native background events replace a pending older inventory reply, including completion', async () => {
  let resolve
  const inventory = setup(() => new Promise((done) => { resolve = done }))
  inventory.connect(true)
  inventory.observe({ id: 'a', status: 'idle', backgroundWork: { count: 1 } })
  await tick()
  assert.equal(inventory.pending('a'), true)
  inventory.update({ agentId: 'a', items: [] })
  resolve({ agentId: 'a', items: [job('old')], error: null })
  await tick()
  assert.deepEqual(inventory.items('a'), [])
  assert.equal(inventory.busy('a'), false)
})

test('disconnected replies cannot overwrite the inventory of a new connection', async () => {
  const answers = []
  const inventory = setup(() => new Promise((resolve) => answers.push(resolve)))
  const agent = { id: 'a', status: 'idle', backgroundWork: { count: 1 } }
  inventory.connect(true)
  inventory.observe(agent)
  await tick()
  inventory.disconnect()
  inventory.connect(true)
  inventory.observe(agent)
  await tick()
  answers[1]({ agentId: 'a', items: [job('new')], error: null })
  await tick()
  answers[0]({ agentId: 'a', items: [job('old')], error: null })
  await tick()
  assert.equal(inventory.items('a')[0].id, 'new')
})

test('legacy daemons and unloaded agents are never queried for native work', async () => {
  let reads = 0
  const inventory = setup(async (agentId) => { reads++; return { agentId, items: [], error: null } })
  inventory.connect(false)
  inventory.observe({ id: 'a', status: 'idle', backgroundWork: { count: 1 } })
  inventory.refresh()
  await tick()
  inventory.connect(true)
  inventory.observe({ id: 'a', status: 'closed', backgroundWork: { count: 1 } })
  inventory.observe({ id: 'b', status: 'idle', archivedAt: '2026-11-16T00:00:00Z', backgroundWork: { count: 1 } })
  await tick()
  assert.equal(reads, 0)
})

test('removal and an authoritative zero summary invalidate pending background replies', async () => {
  for (const remove of [true, false]) {
    let resolve
    const inventory = setup(() => new Promise((done) => { resolve = done }))
    inventory.connect(true)
    inventory.observe({ id: 'a', status: 'idle', backgroundWork: { count: 1 } })
    await tick()
    if (remove) inventory.forget('a')
    else inventory.observe({ id: 'a', status: 'idle', backgroundWork: { count: 0 } })
    resolve({ agentId: 'a', items: [job('old')], error: null })
    await tick()
    assert.equal(inventory.busy('a'), false)
    assert.deepEqual(inventory.items('a'), [])
  }
})

test('native jobs coexist with delegated tasks and never appear on an archived row', () => {
  const agent = agentSnapshot({ provider: 'codex', status: 'idle' })
  const child = agentSnapshot({ provider: 'codex', status: 'running' })
  const options = { roots: { codex: 'codex' }, nativeBackground: [job('native')], fleet: [child] }
  assert.deepEqual(agentRow(agent, options).background.map((t) => t.id), ['native', `paseo-${child.id}`])
  assert.equal(agentRow(agent, { ...options, archived: true }).background, undefined)
  assert.equal(nativeBackgroundOf({ id: '', startedAt: job('x').startedAt }), undefined)
  assert.equal(nativeBackgroundOf({ id: 'bad-time', startedAt: 'invalid' }), undefined)
})

test('native detail reads are bounded and failures retry only on the next refresh', async () => {
  const pending = []
  let reads = 0
  const inventory = setup((agentId) => { reads++; return new Promise((resolve) => pending.push(() => resolve({ agentId, items: [], error: 'Temporarily unavailable' }))) })
  inventory.connect(true)
  for (let n = 0; n < 8; n++) inventory.observe({ id: `a${n}`, status: 'idle', backgroundWork: { count: 1 } })
  await tick()
  assert.equal(reads, 4)
  pending.splice(0).forEach((done) => done())
  await tick()
  assert.equal(reads, 8)
  pending.splice(0).forEach((done) => done())
  await tick()
  assert.equal(reads, 8, 'failed reads do not busy-loop')
  assert.equal(inventory.pending('a0'), true, 'a failed read preserves known work')
  inventory.refresh()
  await tick()
  assert.equal(reads, 12)
  inventory.disconnect()
  pending.splice(0).forEach((done) => done())
  await tick()
})

test('superseded update() unblocks subsequent observe() fetches instead of stalling behind a dead RPC', async () => {
  const answers = []
  let reads = 0
  const inventory = setup((agentId) => {
    reads++
    return new Promise((resolve) => answers.push({ agentId, resolve }))
  })
  inventory.connect(true)

  // 1. Empty completion update() evicts the record so new work fetches immediately while the old RPC is still hanging.
  inventory.observe({ id: 'a', status: 'idle', backgroundWork: { count: 1 } })
  await tick()
  assert.equal(reads, 1)

  inventory.update({ agentId: 'a', items: [] })
  inventory.observe({ id: 'a', status: 'idle', backgroundWork: { count: 1 } })
  await tick()
  assert.equal(reads, 2, 'new work after empty update() must not stall behind the superseded RPC')

  answers[1].resolve({ agentId: 'a', items: [job('job-2')], error: null })
  await tick()
  assert.deepEqual(inventory.items('a').map((j) => j.id), ['job-2'])

  // Late settlement of the superseded first RPC must not clobber job-2.
  answers[0].resolve({ agentId: 'a', items: [job('stale-1')], error: null })
  await tick()
  assert.deepEqual(inventory.items('a').map((j) => j.id), ['job-2'])

  // 2. Non-empty update() superseding an in-flight RPC also unblocks a subsequent count increase.
  inventory.observe({ id: 'b', status: 'idle', backgroundWork: { count: 1 } })
  await tick()
  assert.equal(reads, 3)

  inventory.update({ agentId: 'b', items: [job('b-1')] })
  inventory.observe({ id: 'b', status: 'idle', backgroundWork: { count: 2 } })
  await tick()
  assert.equal(reads, 4, 'count change after superseding update() must fetch immediately')
  answers[3].resolve({ agentId: 'b', items: [job('b-1'), job('b-2')], error: null })
  await tick()
  assert.deepEqual(inventory.items('b').map((j) => j.id), ['b-1', 'b-2'])
  answers[2].resolve({ agentId: 'b', items: [job('b-stale')], error: null })
  await tick()
  assert.deepEqual(inventory.items('b').map((j) => j.id), ['b-1', 'b-2'])
})

test('seeded interleaving: observe/update/connect/disconnect/in-flight replies preserve concurrency and convergence invariants', async () => {
  function seeded(seed) {
    let state = seed | 0
    return (bound) => {
      state ^= state << 13
      state ^= state >>> 17
      state ^= state << 5
      return (state >>> 0) % bound
    }
  }

  const ids = ['a0', 'a1', 'a2', 'a3', 'a4', 'a5']
  for (let seed = 1; seed <= 40; seed++) {
    const nextInt = seeded(seed * 7331 + 19)
    let epochId = 0
    const activeByEpoch = new Map()
    const inFlight = []
    const inventory = createBackgroundWork({
      request(agentId) {
        const myEpoch = epochId
        const nextActive = (activeByEpoch.get(myEpoch) ?? 0) + 1
        activeByEpoch.set(myEpoch, nextActive)
        assert.ok(nextActive <= 4, `seed=${seed}: exceeded concurrency limit (${nextActive} > 4) in epoch ${myEpoch}`)
        return new Promise((resolve, reject) => {
          inFlight.push({ agentId, epoch: myEpoch, resolve, reject })
        }).finally(() => {
          activeByEpoch.set(myEpoch, (activeByEpoch.get(myEpoch) ?? 1) - 1)
        })
      },
      changed() {},
      log() {},
    })

    let connected = false
    let enabled = false
    for (let step = 0; step < 30; step++) {
      const op = nextInt(7)
      const id = ids[nextInt(ids.length)]
      if (op === 0) {
        epochId++
        enabled = nextInt(4) !== 0
        connected = true
        inventory.connect(enabled)
      } else if (op === 1) {
        epochId++
        connected = false
        inventory.disconnect()
      } else if (op === 2) {
        const count = nextInt(3)
        inventory.observe({ id, status: 'idle', backgroundWork: { count } })
      } else if (op === 3) {
        const n = nextInt(3)
        const items = Array.from({ length: n }, (_, i) => job(`${id}-u${step}-${i}`))
        inventory.update({ agentId: id, items })
      } else if (op === 4) {
        inventory.refresh()
      } else if (op === 5) {
        inventory.forget(id)
      } else if (inFlight.length > 0) {
        const idx = nextInt(inFlight.length)
        const [req] = inFlight.splice(idx, 1)
        const mode = nextInt(4)
        if (mode === 0) req.reject(new Error('network glitch'))
        else if (mode === 1) req.resolve({ agentId: req.agentId, items: [], error: null })
        else req.resolve({ agentId: req.agentId, items: [job(`${req.agentId}-r${step}`)], error: null })
      }
      await tick()
    }

    // Reconnect fresh, observe one live agent and one empty agent, and verify convergence even if older requests linger.
    epochId++
    inventory.connect(true)
    inventory.observe({ id: 'a0', status: 'idle', backgroundWork: { count: 1 } })
    inventory.update({ agentId: 'a1', items: [] })
    await tick()

    // Settle all in-flight requests from newest to oldest.
    while (inFlight.length > 0) {
      const req = inFlight.pop()
      req.resolve({ agentId: req.agentId, items: req.agentId === 'a0' ? [job('final-a0')] : [], error: null })
      await tick()
    }

    assert.deepEqual(inventory.items('a0').map((j) => j.id), ['final-a0'], `seed=${seed}: live agent must converge`)
    assert.equal(inventory.pending('a0'), false, `seed=${seed}: live agent must not stay pending`)
    assert.equal(inventory.busy('a1'), false, `seed=${seed}: emptied agent must not stay busy`)
    assert.deepEqual(inventory.items('a1'), [])
  }
})

