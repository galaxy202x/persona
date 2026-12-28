import { test } from 'node:test'
import assert from 'node:assert/strict'
import { request } from 'node:http'
import { createMcpProxy } from '../lib/mcp.js'

test('stop() during startup rejects pending forSession() instead of hanging or crashing', async (t) => {
  const proxy = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  t.after(() => proxy.stop())
  const pending = proxy.forSession({ id: 'grok-chat-race-1' })
  proxy.stop()

  let timer
  const outcome = await Promise.race([
    pending.then(
      (value) => ({ status: 'fulfilled', value }),
      (reason) => ({ status: 'rejected', reason }),
    ),
    new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error('forSession hung after stop()')), 1000)
      timer.unref?.()
    }),
  ]).finally(() => clearTimeout(timer))

  assert.equal(outcome.status, 'rejected')
  assert.match(outcome.reason?.message ?? '', /MCP proxy closed/)
})

test('forSession() after stop() rejects cleanly on both cold and previously started proxies', async (t) => {
  // Cold proxy: stop() before any forSession() must prevent binding a new listener.
  const cold = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  t.after(() => cold.stop())
  cold.stop()
  await assert.rejects(() => cold.forSession({ id: 'grok-chat-cold' }), /MCP proxy closed/)

  // Warm proxy: stop() racing the microtask after await starting must reject cleanly, not throw TypeError.
  const warm = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  t.after(() => warm.stop())
  await warm.forSession({ id: 'grok-chat-warm-1' })
  const racing = warm.forSession({ id: 'grok-chat-warm-2' })
  warm.stop()
  await assert.rejects(racing, /MCP proxy closed/)
  await assert.rejects(() => warm.forSession({ id: 'grok-chat-warm-3' }), /MCP proxy closed/)
})

test('releasing a session while its HTTP request body is pending prevents tool execution', async (t) => {
  let calls = 0
  const proxy = createMcpProxy({
    tools: () => [],
    call: () => {
      calls++
      return { content: [] }
    },
  })
  t.after(() => proxy.stop())

  const session = { id: 'grok-chat-revoked' }
  const [server] = await proxy.forSession(session)
  const auth = server.headers.find((h) => h.name === 'Authorization')?.value
  const body = JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'probe', arguments: {} } })

  const status = await new Promise((resolve, reject) => {
    const req = request(server.url, {
      method: 'POST',
      timeout: 2000,
      headers: {
        Authorization: auth,
        'Content-Type': 'application/json',
        'Content-Length': Buffer.byteLength(body),
        Expect: '100-continue',
      },
    })
    t.after(() => req.destroy())
    req.on('error', reject)
    req.on('timeout', () => req.destroy(new Error('pending request timed out')))
    req.on('continue', () => {
      proxy.release(session)
      req.end(body)
    })
    req.on('response', (res) => {
      res.resume()
      res.on('end', () => resolve(res.statusCode))
    })
    req.flushHeaders()
  })

  assert.equal(status, 404)
  assert.equal(calls, 0)
})

test('release() of a superseded session does not evict a newer session registered under the same id', async (t) => {
  const seen = []
  const proxy = createMcpProxy({
    tools: () => [],
    call: (session, name) => {
      seen.push({ session, name })
      return { content: [{ type: 'text', text: session.tag }] }
    },
  })
  t.after(() => proxy.stop())

  const s1 = { id: 'grok-reused-id', tag: 'gen1' }
  const s2 = { id: 'grok-reused-id', tag: 'gen2' }
  await proxy.forSession(s1)
  const [server2] = await proxy.forSession(s2)
  const auth = server2.headers.find((h) => h.name === 'Authorization')?.value

  // Releasing superseded s1 must NOT delete s2's active route.
  proxy.release(s1)

  const res = await fetch(server2.url, {
    method: 'POST',
    headers: { Authorization: auth, 'Content-Type': 'application/json' },
    body: JSON.stringify({ jsonrpc: '2.0', id: 7, method: 'tools/call', params: { name: 'ping', arguments: {} } }),
  })
  assert.equal(res.status, 200, 'superseded release(s1) must not evict live route for s2')
  const json = await res.json()
  assert.equal(json.result?.content?.[0]?.text, 'gen2')
  assert.equal(seen.at(-1)?.session, s2)
})

test('malformed JSON returns JSON-RPC -32700 and handler exceptions return JSON-RPC -32603 with request id', async (t) => {
  const proxy = createMcpProxy({
    tools: () => { throw new Error('tools exploded') },
    call: () => { throw new Error('tool exploded') },
  })
  t.after(() => proxy.stop())

  const [server] = await proxy.forSession({ id: 'grok-jsonrpc-err' })
  const auth = server.headers.find((h) => h.name === 'Authorization')?.value

  const badJsonRes = await fetch(server.url, {
    method: 'POST',
    headers: { Authorization: auth, 'Content-Type': 'application/json' },
    body: '{broken',
  })
  assert.equal(badJsonRes.status, 200)
  const badJson = await badJsonRes.json()
  assert.deepEqual(badJson, { jsonrpc: '2.0', id: null, error: { code: -32700, message: 'Parse error' } })

  const toolErrRes = await fetch(server.url, {
    method: 'POST',
    headers: { Authorization: auth, 'Content-Type': 'application/json' },
    body: JSON.stringify({ jsonrpc: '2.0', id: 42, method: 'tools/call', params: { name: 'boom', arguments: {} } }),
  })
  assert.equal(toolErrRes.status, 200)
  const toolErr = await toolErrRes.json()
  assert.deepEqual(toolErr, { jsonrpc: '2.0', id: 42, error: { code: -32603, message: 'Persona tool request failed' } })
})

test('seeded interleaving: interleaved forSession() replacements and stale release() calls preserve current session route', async (t) => {
  const proxy = createMcpProxy({
    tools: () => [],
    call: (session) => ({ content: [{ type: 'text', text: session.tag }] }),
  })
  t.after(() => proxy.stop())

  // Deterministic PRNG (mulberry32).
  let seed = 0x85ebca6b
  const nextRand = () => {
    seed = (seed + 0x6d2b79f5) | 0
    let z = Math.imul(seed ^ (seed >>> 15), 1 | seed)
    z ^= z + Math.imul(z ^ (z >>> 7), 61 | z)
    return ((z ^ (z >>> 14)) >>> 0) / 4294967296
  }

  const stale = []
  let active = { id: 'shared-chat', tag: 'gen-0' }
  let [endpoint] = await proxy.forSession(active)
  const auth = endpoint.headers.find((h) => h.name === 'Authorization')?.value

  for (let round = 1; round <= 12; round++) {
    stale.push(active)
    active = { id: 'shared-chat', tag: `gen-${round}` }
    ;[endpoint] = await proxy.forSession(active)
    // Release random stale generations and verify the current route stays bound to active.
    for (let k = 0; k < 3; k++) {
      const old = stale[Math.floor(nextRand() * stale.length)]
      proxy.release(old)
    }
    const res = await fetch(endpoint.url, {
      method: 'POST',
      headers: { Authorization: auth, 'Content-Type': 'application/json' },
      body: JSON.stringify({ jsonrpc: '2.0', id: round, method: 'tools/call', params: { name: 't' } }),
    })
    assert.equal(res.status, 200, `round ${round}: stale release evicted active route`)
    const json = await res.json()
    assert.equal(json.result?.content?.[0]?.text, `gen-${round}`)
  }

  // Releasing the active session itself must revoke the route (404).
  proxy.release(active)
  const afterRes = await fetch(endpoint.url, {
    method: 'POST',
    headers: { Authorization: auth, 'Content-Type': 'application/json' },
    body: JSON.stringify({ jsonrpc: '2.0', id: 99, method: 'ping' }),
  })
  assert.equal(afterRes.status, 404)
})
