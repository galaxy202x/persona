import { test } from 'node:test'
import assert from 'node:assert/strict'
import { DatabaseSync } from 'node:sqlite'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createOpencodeHost } from '../lib/opencode.js'

const T0 = Date.now() - 60_000

function fakeDb() {
  const db = new DatabaseSync(':memory:')
  db.exec(`create table session_v2 (id text primary key, parent_id text, directory text not null, title text, model text,
    revert text, time_created integer not null, time_updated integer not null, time_idle integer, time_busy integer, time_archived integer);
    create table session_message (id text primary key, session_id text not null, type text not null, seq integer not null,
    time_created integer not null, time_updated integer not null, data text not null);`)
  return {
    session(id, o = {}) {
      db.prepare('insert or replace into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
        .run(id, o.parent ?? null, o.directory ?? '/home/u/.persona/assistant', o.title ?? null, o.model ?? null, o.revert ?? null, o.created ?? T0, o.updated ?? Date.now(), o.archived ?? null)
    },
    openDb: async () => ({ all: (sql, ...p) => db.prepare(sql).all(...p), close() {} }),
  }
}

function fakeCtx(directory, { nextIds, failSwitchModelOn = new Set(), failPromptOn = new Set(), onCreate } = {}) {
  const queue = []
  let wake
  const mcpRegistrations = []
  let seq = 0
  const ctx = {
    location: { directory },
    calls: [],
    mcpRegistrations,
    session: {
      create: async (args) => {
        ctx.calls.push(['session.create', args])
        const id = nextIds?.length ? nextIds.shift() : `ses_${++seq}`
        onCreate?.(id, args)
        return { data: { id, title: id } }
      },
      switchModel: async (args) => {
        ctx.calls.push(['session.switchModel', args])
        if (failSwitchModelOn.has(args.sessionID)) throw new Error('model switch rejected')
        return {}
      },
      prompt: async (args) => {
        ctx.calls.push(['session.prompt', args])
        if (failPromptOn.has(args.sessionID)) throw new Error('prompt rejected')
        return {}
      },
      interrupt: async (args) => { ctx.calls.push(['session.interrupt', args]); return {} },
      update: async (args) => { ctx.calls.push(['session.update', args]); return {} },
      switchAgent: async (args) => { ctx.calls.push(['session.switchAgent', args]); return {} },
    },
    permission: {
      reply: async (args) => { ctx.calls.push(['permission.reply', args]); return {} },
    },
    mcp: {
      add: async (entry) => {
        mcpRegistrations.push(entry)
        return {}
      },
    },
    model: {
      list: async () => [{ id: 'model-x', providerID: 'prov', limit: { context: 200000 } }],
    },
    event: {
      async *subscribe({ signal }) {
        while (!signal?.aborted) {
          if (queue.length) { yield queue.shift(); continue }
          await new Promise((r) => { wake = r; signal?.addEventListener('abort', r, { once: true }) })
        }
      },
    },
    emit(type, data, id = `evt_${Math.random()}`) { queue.push({ id, type, data }); wake?.() },
  }
  return ctx
}

async function mcpCallTool(remoteConfig, name, args = {}) {
  const res = await fetch(remoteConfig.url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...remoteConfig.headers },
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name, arguments: args } }),
  })
  assert.equal(res.status, 200, `unexpected HTTP status ${res.status}`)
  return res.json()
}

test('failed assistant session.start rolls back maps and MCP binding so subsequent start in same directory stays unambiguous', async (t) => {
  const n = await startFakeNode(t, {
    tools: [{ name: 'persona_ping', description: 'ping', input_schema: { type: 'object' } }],
  })
  const d = fakeDb()
  const cwd = '/home/u/.persona/assistant'
  const host = createOpencodeHost(
    { openDb: d.openDb, pid: 4401 },
    { socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'local' },
  )
  t.after(() => host.stop())

  const ctx = fakeCtx(cwd, {
    nextIds: ['ses_fail_switch', 'ses_fail_send', 'ses_healthy'],
    failSwitchModelOn: new Set(['ses_fail_switch']),
    failPromptOn: new Set(['ses_fail_send']),
    onCreate: (id) => d.session(id, { directory: cwd }),
  })
  host.register(ctx)
  await n.ready

  // 1. Fail during switchModel after create() and ensureAssistantMcp().
  await assert.rejects(
    n.peer.call('session.start', { cwd, assistant: true, model: 'prov/model-x' }),
    /model switch rejected/,
  )
  assert.equal(host.assistants.has('ses_fail_switch'), false, 'failed start must roll back assistants entry')
  assert.equal(host.sessions.has('ses_fail_switch'), false, 'failed start must roll back sessions entry')

  // 2. Fail during initial prompt send().
  await assert.rejects(
    n.peer.call('session.start', { cwd, assistant: true, prompt: 'hello' }),
    /prompt rejected/,
  )
  assert.equal(host.assistants.has('ses_fail_send'), false, 'failed initial prompt must roll back assistants entry')
  assert.equal(host.sessions.has('ses_fail_send'), false, 'failed initial prompt must roll back sessions entry')

  // 3. Subsequent healthy assistant start in the same directory must get a fresh MCP route and execute tools unambiguously.
  const started = await n.peer.call('session.start', { cwd, assistant: true, prompt: 'ok now' })
  assert.equal(started.session.session_id, 'ses_healthy')
  const latestReg = ctx.mcpRegistrations.at(-1)
  assert.ok(latestReg, 'healthy assistant start must register a live MCP endpoint')
  const rpc = await mcpCallTool(latestReg.config, 'persona_ping')
  assert.equal(rpc.result?.isError, false, `expected unambiguous tool execution, got: ${JSON.stringify(rpc)}`)
  assert.equal(rpc.result?.content?.[0]?.text, 'persona_ping ran')
})

test('register() after last location unregisters (stopHost) restores MCP proxy and assistant tool execution', async (t) => {
  const n = await startFakeNode(t, {
    tools: [{ name: 'persona_ping', description: 'ping', input_schema: { type: 'object' } }],
  })
  const d = fakeDb()
  const dirA = '/home/u/.persona/assistant-a'
  const dirB = '/home/u/.persona/assistant-b'
  const host = createOpencodeHost(
    { openDb: d.openDb, pid: 4402 },
    { socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'local' },
  )
  t.after(() => host.stop())

  const ctxA = fakeCtx(dirA, {
    nextIds: ['ses_dir_a'],
    onCreate: (id) => d.session(id, { directory: dirA }),
  })
  const offA = host.register(ctxA)
  await n.ready

  await n.peer.call('session.start', { cwd: dirA, assistant: true })
  assert.equal(ctxA.mcpRegistrations.length, 1)
  const firstCall = await mcpCallTool(ctxA.mcpRegistrations[0].config, 'persona_ping')
  assert.equal(firstCall.result?.isError, false)

  // Unregister last location -> triggers stopHost().
  const hellosBefore = n.hellos
  offA()

  // Register a new location -> restarts host; MCP proxy must be freshly active.
  const ctxB = fakeCtx(dirB, {
    nextIds: ['ses_dir_b'],
    onCreate: (id) => d.session(id, { directory: dirB }),
  })
  host.register(ctxB)
  await until('host reconnected after restart', () => n.hellos > hellosBefore && n.peer && !n.peer.closed)

  await n.peer.call('session.start', { cwd: dirB, assistant: true })
  assert.equal(ctxB.mcpRegistrations.length, 1, 'restarted host must wire MCP proxy for new assistant session')
  const secondCall = await mcpCallTool(ctxB.mcpRegistrations[0].config, 'persona_ping')
  assert.equal(secondCall.result?.isError, false, `expected live MCP tool call after re-register, got: ${JSON.stringify(secondCall)}`)
  assert.equal(secondCall.result?.content?.[0]?.text, 'persona_ping ran')
})

test('seeded interleaving: start rollbacks and unregister/re-register cycles preserve clean ownership and live MCP', async (t) => {
  const n = await startFakeNode(t, {
    tools: [{ name: 'persona_ping', description: 'ping', input_schema: { type: 'object' } }],
  })
  const d = fakeDb()
  const host = createOpencodeHost(
    { openDb: d.openDb, pid: 4403 },
    { socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: 'local' },
  )
  t.after(() => host.stop())

  // Deterministic PRNG (mulberry32).
  let seed = 0x9e3779b9
  const nextRand = () => {
    seed = (seed + 0x6d2b79f5) | 0
    let z = Math.imul(seed ^ (seed >>> 15), 1 | seed)
    z ^= z + Math.imul(z ^ (z >>> 7), 61 | z)
    return ((z ^ (z >>> 14)) >>> 0) / 4294967296
  }

  for (let round = 0; round < 10; round++) {
    const dir = `/home/u/.persona/assistant-seed-${round}`
    const failId = `ses_fail_${round}`
    const okId = `ses_ok_${round}`
    const failViaSwitch = nextRand() < 0.5
    const ctx = fakeCtx(dir, {
      nextIds: [failId, okId],
      failSwitchModelOn: failViaSwitch ? new Set([failId]) : new Set(),
      failPromptOn: failViaSwitch ? new Set() : new Set([failId]),
      onCreate: (id) => d.session(id, { directory: dir }),
    })
    const hellosBefore = n.hellos
    const off = host.register(ctx)
    await until(`round ${round} hello`, () => n.hellos > hellosBefore && n.peer && !n.peer.closed)

    if (failViaSwitch) {
      await assert.rejects(n.peer.call('session.start', { cwd: dir, assistant: true, model: 'prov/model-x' }))
    } else {
      await assert.rejects(n.peer.call('session.start', { cwd: dir, assistant: true, prompt: 'fail' }))
    }
    assert.equal(host.assistants.has(failId), false, `round ${round}: failed session leaked in assistants`)
    assert.equal(host.sessions.has(failId), false, `round ${round}: failed session leaked in sessions`)

    const res = await n.peer.call('session.start', { cwd: dir, assistant: true, prompt: 'ok' })
    assert.equal(res.session.session_id, okId)
    const reg = ctx.mcpRegistrations.at(-1)
    assert.ok(reg, `round ${round}: missing MCP registration`)
    const rpc = await mcpCallTool(reg.config, 'persona_ping')
    assert.equal(rpc.result?.isError, false, `round ${round}: MCP tool call failed: ${JSON.stringify(rpc)}`)

    // Unregister last location -> triggers stopHost() before next round re-registers.
    off()
  }
})
