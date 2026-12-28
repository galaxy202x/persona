import { test } from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createPiRpcCompanion } from '../lib/rpc/index.js'

const MODELS = [
  { id: 'acme/alpha', name: 'Alpha', default: true, efforts: ['low', 'medium', 'high'], default_effort: 'medium' },
  { id: 'acme/beta', name: 'Beta', efforts: ['low', 'medium'] },
]

function freshDir(t, prefix = 'pi-gen-fence-') {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), prefix)))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  return dir
}

function makeHarness(t) {
  const dataDir = freshDir(t, 'pi-gen-data-')
  const workDir = freshDir(t, 'pi-gen-work-')
  const createdClients = []
  const assistantPids = new Map()
  const compactionSettledCalls = []
  const askCalls = []
  const revokedBridge = []
  const revokedProxy = []

  let nextPid = 5000
  const fakeRt = {
    start() {},
    stop() {},
    sessionsChanged() {},
    append() {},
    stream() {},
    streamEnd() {},
    live() {},
    compactionCheckpoint() {},
    compactionSettled(id, err) { compactionSettledCalls.push({ id, err }) },
    modeSet() {},
    assistantPid(id, pid) {
      if (pid === 0) assistantPids.delete(id)
      else assistantPids.set(id, pid)
    },
    ask: async (ix) => {
      askCalls.push(ix)
      return { allow: true }
    },
  }

  const companion = createPiRpcCompanion({
    dataDir,
    models: MODELS,
    proxyEnabled: false,
    verifyBootstrapBurned: false,
    log: () => {},
  }, {
    createRuntime: () => fakeRt,
    ask: async (ix) => {
      askCalls.push(ix)
      return { allow: true }
    },
    async createPiRpcClient(opts) {
      const idx = createdClients.length
      const pid = ++nextPid
      const respondUiCalls = []
      const client = {
        index: idx,
        pid,
        alive: true,
        running: false,
        stopped: false,
        aborted: false,
        sessionFile: '',
        state: { sessionId: '' },
        respondUiCalls,
        emitEvent(ev) { opts.onEvent?.(ev) },
        emitUiRequest(req) { return opts.onUiRequest?.(req) },
        emitExit(info) { opts.onExit?.(info) },
        async start() {},
        async stop() {
          client.stopped = true
          client.alive = false
        },
        async abort() { client.aborted = true },
        async prompt() { return {} },
        async setModel() { return {} },
        async setThinkingLevel() { return {} },
        async respondUi(reqId, payload) { respondUiCalls.push({ reqId, payload }) },
      }
      createdClients.push(client)
      return client
    },
  })

  t.after(async () => { await companion.stop() })
  return {
    companion,
    workDir,
    createdClients,
    assistantPids,
    compactionSettledCalls,
    askCalls,
  }
}

test('stale worker onExit after replacement generation takes over does not kill or corrupt the live worker', async (t) => {
  const {
    companion, workDir, createdClients, assistantPids, compactionSettledCalls,
  } = makeHarness(t)

  const started = await companion.driver.start({ cwd: workDir, session_id: 'sess-stale-exit' })
  const id = started.session.session_id
  const state1 = companion.getLive(id)
  const client1 = createdClients[0]
  assert.ok(state1 && client1)
  const epoch1 = state1.epoch

  // Simulate worker 1 going unhealthy (e.g. crashed/EOF before exit event fires)
  // so ensureLive via send() spawns replacement generation 2.
  client1.alive = false
  await companion.driver.send({ session_id: id, text: 'hello gen2' })

  const state2 = companion.getLive(id)
  const client2 = createdClients[1]
  assert.ok(state2 && state2 !== state1, 'expected replacement live state')
  assert.ok(client2 && client2 !== client1)
  assert.notEqual(state2.epoch, epoch1)

  // Generation 2 starts a turn and compaction.
  client2.emitEvent({ type: 'agent_start' })
  client2.emitEvent({ type: 'compaction_start' })
  assert.equal(state2.running, true)
  assert.equal(state2.compactionState, 'running')
  assert.equal(assistantPids.get(id), client2.pid)
  const settledBefore = compactionSettledCalls.length

  // Late onExit fires from generation 1 after generation 2 is live!
  client1.emitExit({ code: 1, crashed: true })
  // Allow any pool.discard microtasks to run.
  await new Promise((resolve) => setTimeout(resolve, 25))

  // Generation 2 MUST remain completely intact.
  assert.equal(companion.getLive(id), state2, 'stale onExit must not evict replacement live state')
  assert.equal(client2.stopped, false, 'stale onExit must not stop replacement worker')
  assert.equal(client2.alive, true, 'stale onExit must not kill replacement worker')
  assert.equal(state2.running, true, 'stale onExit must not clear replacement running state')
  assert.equal(companion.store.get(id).busy, true, 'stale onExit must not clear replacement busy flag')
  assert.equal(state2.compactionState, 'running', 'stale onExit must not fail replacement compaction')
  assert.equal(compactionSettledCalls.length, settledBefore, 'stale onExit must not settle replacement compaction')
  assert.equal(assistantPids.get(id), client2.pid, 'stale onExit must not zero replacement assistantPid')
  // Generation 2's IPC token must still be valid on the bridge server.
  const bridge = await companion.startBridge()
  assert.equal(bridge.authenticate({ token: state2.bridgeToken, session_id: id }).ok, true, 'stale onExit must not revoke replacement epoch bridge token')
})

test('stale worker onEvent and onUiRequest are fenced and cannot mutate replacement generation', async (t) => {
  const { companion, workDir, createdClients, askCalls } = makeHarness(t)

  const started = await companion.driver.start({ cwd: workDir, session_id: 'sess-stale-events' })
  const id = started.session.session_id
  const client1 = createdClients[0]

  client1.alive = false
  await companion.driver.send({ session_id: id, text: 'trigger gen2' })
  const state2 = companion.getLive(id)
  const client2 = createdClients[1]

  client2.emitEvent({ type: 'agent_start' })
  client2.emitEvent({ type: 'compaction_start' })

  // Late buffered events and UI request from generation 1 must be ignored.
  client1.emitEvent({ type: 'agent_settled' })
  client1.emitEvent({ type: 'compaction_end', errorMessage: 'stale crash' })
  client1.emitEvent({ type: 'process_exit', code: 1, crashed: true })
  const uiRes = await client1.emitUiRequest({ id: 'stale-ui-1', method: 'confirm', title: 'Stale prompt' })
  client1.emitEvent({ type: 'extension_ui_request', id: 'stale-ui-2', method: 'confirm', title: 'Stale event UI' })

  assert.equal(uiRes, null, 'stale onUiRequest must return null without prompting')
  assert.equal(askCalls.length, 0, 'stale UI request must not reach ask/phone')
  assert.equal(client2.respondUiCalls.length, 0, 'stale UI request must not respond on replacement client')
  assert.equal(state2.running, true, 'stale agent_settled must not clear replacement running flag')
  assert.equal(state2.compactionState, 'running', 'stale compaction_end must not overwrite replacement compaction')
  assert.equal(client2.stopped, false, 'stale process_exit event must not stop replacement worker')
  assert.equal(companion.getLive(id), state2)
})

test('seeded interleaving: arbitrary stale callbacks across multi-generation replacements never corrupt current generation', async (t) => {
  const {
    companion, workDir, createdClients, assistantPids, compactionSettledCalls, askCalls,
  } = makeHarness(t)

  // Deterministic PRNG (mulberry32).
  let seed = 0x13579bdf
  const nextRand = () => {
    seed = (seed + 0x6d2b79f5) | 0
    let z = Math.imul(seed ^ (seed >>> 15), 1 | stateXor(seed))
    z ^= z + Math.imul(z ^ (z >>> 7), 61 | z)
    return ((z ^ (z >>> 14)) >>> 0) / 4294967296
  }
  function stateXor(x) { return x }

  const id = 'sess-seeded-gen'
  await companion.driver.start({ cwd: workDir, session_id: id })
  const bridge = await companion.startBridge()

  const staleClients = []
  let activeState = companion.getLive(id)
  let activeClient = createdClients.at(-1)

  // Cycle through 8 worker replacements while interleaving stale events/exits/UI requests from all prior generations.
  for (let gen = 1; gen <= 8; gen++) {
    staleClients.push(activeClient)
    activeClient.alive = false
    await companion.driver.send({ session_id: id, text: `gen-${gen}` })

    activeState = companion.getLive(id)
    activeClient = createdClients.at(-1)
    assert.ok(activeState && activeClient)
    activeClient.emitEvent({ type: 'agent_start' })
    activeClient.emitEvent({ type: 'compaction_start' })

    const settledBefore = compactionSettledCalls.length
    const askBefore = askCalls.length

    // Fire 6 seeded stale callbacks picked across all superseded generations.
    for (let step = 0; step < 6; step++) {
      const stale = staleClients[Math.floor(nextRand() * staleClients.length)]
      const action = Math.floor(nextRand() * 5)
      if (action === 0) stale.emitExit({ code: 1, crashed: true })
      else if (action === 1) stale.emitEvent({ type: 'agent_settled' })
      else if (action === 2) stale.emitEvent({ type: 'compaction_end', failed: true, errorMessage: 'old' })
      else if (action === 3) stale.emitEvent({ type: 'process_exit', code: 137 })
      else await stale.emitUiRequest({ id: `stale-${gen}-${step}`, method: 'confirm', title: 'Old' })

      assert.equal(companion.getLive(id), activeState, `gen ${gen} step ${step}: live slot corrupted`)
      assert.equal(activeClient.stopped, false, `gen ${gen} step ${step}: active worker stopped`)
      assert.equal(activeState.running, true, `gen ${gen} step ${step}: active running flag cleared`)
      assert.equal(activeState.compactionState, 'running', `gen ${gen} step ${step}: active compaction corrupted`)
      assert.equal(assistantPids.get(id), activeClient.pid, `gen ${gen} step ${step}: active PID cleared`)
      assert.equal(compactionSettledCalls.length, settledBefore, `gen ${gen} step ${step}: active compaction settled`)
      assert.equal(askCalls.length, askBefore, `gen ${gen} step ${step}: stale UI asked user`)
      assert.equal(bridge.authenticate({ token: activeState.bridgeToken, session_id: id }).ok, true, `gen ${gen} step ${step}: active bridge token revoked`)
    }
  }

  // Finally verify the CURRENT active worker's own exit STILL performs normal teardown.
  const finalSettledBefore = compactionSettledCalls.length
  activeClient.emitExit({ code: 1, crashed: true })
  assert.equal(activeState.running, false)
  assert.equal(assistantPids.has(id), false)
  assert.equal(compactionSettledCalls.length, finalSettledBefore + 1)
  assert.equal(bridge.authenticate({ token: activeState.bridgeToken, session_id: id }).ok, false)
})
