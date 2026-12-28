import { test } from 'node:test'
import assert from 'node:assert/strict'
import { request } from 'node:http'
import { createGateRules, createMcpProxy, extractShellGates, matchShellGate } from '../lib/mcp.js'

async function postJson(url, headers, body) {
  const res = await fetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...headers },
    body: JSON.stringify(body),
  })
  const text = await res.text()
  return { status: res.status, json: text ? JSON.parse(text) : null }
}

test('revoking a worker binding while its HTTP body is pending prevents later tool execution', async (t) => {
  let calls = 0
  const proxy = createMcpProxy({ tools: () => [], call: () => { calls++; return { content: [] } } })
  t.after(() => proxy.stop())
  const route = await proxy.allocate({ assistant: true, sessionId: 'retired' })
  const body = JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'probe', arguments: {} } })
  const status = await new Promise((resolve, reject) => {
    const req = request(route.url, { method: 'POST', timeout: 2000, headers: { ...route.headersObject, 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(body), Expect: '100-continue' } })
    t.after(() => req.destroy())
    req.on('error', reject)
    req.on('timeout', () => req.destroy(new Error('pending request timed out')))
    req.on('continue', () => { route.release(); req.end(body) })
    req.on('response', (res) => { res.resume(); res.on('end', () => resolve(res.statusCode)) })
    req.flushHeaders()
  })
  assert.equal(status, 404)
  assert.equal(calls, 0)
})

test('createMcpProxy enforces Bearer auth, method checks, route isolation, allocate+bind, and tool forwarding', async (t) => {
  const seenTools = []
  const seenCalls = []
  const proxy = createMcpProxy({
    tools: async (binding) => {
      seenTools.push({ assistant: binding.assistant, sessionId: binding.sessionId })
      return binding.assistant
        ? [{ name: 'todo_list', description: 'List todos', input_schema: { type: 'object', properties: {} }, shell: ['persona-todo'] }]
        : [{ name: 'report_to_supervisor', description: 'Report', input_schema: { type: 'object', properties: {} } }]
    },
    call: async (binding, name, args) => {
      seenCalls.push({ assistant: binding.assistant, sessionId: binding.sessionId, name, args })
      return {
        content: [
          { type: 'text', text: `ran ${name}` },
          { type: 'image', data: 'AAAA', mime_type: 'image/png' },
        ],
        is_error: false,
      }
    },
  })
  t.after(() => proxy.stop())

  const route = await proxy.allocate({ assistant: true })
  assert.match(route.url, /^http:\/\/127\.0\.0\.1:\d+\/mcp\//)
  assert.equal(route.acpServer.type, 'http')
  assert.equal(route.acpServer.name, 'persona')
  assert.equal(route.remoteConfig.type, 'remote')

  // Unauthorized requests are rejected with 401.
  const noAuth = await fetch(route.url, { method: 'POST', body: '{}' })
  assert.equal(noAuth.status, 401)
  const badAuth = await fetch(route.url, { method: 'POST', headers: { Authorization: 'Bearer wrong' }, body: '{}' })
  assert.equal(badAuth.status, 401)

  // Unknown route returns 401; GET returns 405; DELETE returns 204.
  const unknown = await fetch(route.url.replace(/\/mcp\/.*$/, '/mcp/nope'), { method: 'POST', headers: route.headersObject, body: '{}' })
  assert.equal(unknown.status, 401)
  const getRes = await fetch(route.url, { method: 'GET', headers: route.headersObject })
  assert.equal(getRes.status, 405)
  const delRes = await fetch(route.url, { method: 'DELETE', headers: route.headersObject })
  assert.equal(delRes.status, 204)

  // initialize, ping, notification (202), tools/list before bind.
  const init = await postJson(route.url, route.headersObject, { jsonrpc: '2.0', id: 1, method: 'initialize', params: {} })
  assert.equal(init.status, 200)
  assert.equal(init.json.result.serverInfo.name, 'persona')

  const notif = await postJson(route.url, route.headersObject, { jsonrpc: '2.0', method: 'notifications/initialized' })
  assert.equal(notif.status, 202)

  const list = await postJson(route.url, route.headersObject, { jsonrpc: '2.0', id: 2, method: 'tools/list', params: {} })
  assert.equal(list.status, 200)
  assert.deepEqual(list.json.result.tools.map((x) => x.name), ['todo_list'])
  assert.equal(seenTools[0].assistant, true)

  // Bind session and call tool.
  route.bind({ id: 'ses_asst_1', assistant: true })
  const callRes = await postJson(route.url, route.headersObject, {
    jsonrpc: '2.0',
    id: 3,
    method: 'tools/call',
    params: { name: 'todo_list', arguments: { status: 'open' } },
  })
  assert.equal(callRes.status, 200)
  assert.deepEqual(callRes.json.result, {
    content: [
      { type: 'text', text: 'ran todo_list' },
      { type: 'image', data: 'AAAA', mimeType: 'image/png' },
    ],
    isError: false,
  })
  assert.deepEqual(seenCalls[0], { assistant: true, sessionId: 'ses_asst_1', name: 'todo_list', args: { status: 'open' } })

  // Non-assistant session route gets only ordinary agent tools.
  const agentRoute = await proxy.forSession({ id: 'ses_agent_1', assistant: false })
  const agentList = await postJson(agentRoute.url, agentRoute.headersObject, { jsonrpc: '2.0', id: 4, method: 'tools/list', params: {} })
  assert.deepEqual(agentList.json.result.tools.map((x) => x.name), ['report_to_supervisor'])

  for (const [to, by] of [[route, agentRoute], [agentRoute, route]]) {
    assert.equal((await postJson(to.url, by.headersObject, { jsonrpc: '2.0', id: 6, method: 'tools/list' })).status, 401)
  }

  // Releasing a route removes it.
  route.release()
  const gone = await postJson(route.url, route.headersObject, { jsonrpc: '2.0', id: 5, method: 'ping' })
  assert.equal(gone.status, 404)
})

test('extractShellGates and matchShellGate detect gated commands, shell syntax, quoting, paths, and long prefixes', () => {
  const gates = extractShellGates([
    { name: 'mail_send', shell: ['send-mail', 'scripts/mail.py'] },
    { name: 'plain_tool' },
  ])
  assert.equal(gates.length, 1)
  assert.equal(matchShellGate('send-mail --to alice', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('send-mail; echo ok', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('send-mail&&id', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('send-mail||true', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('send-mail|cat', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('(send-mail)', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('"send-mail" --to alice', gates)?.name, 'mail_send')
  assert.equal(matchShellGate("'send-mail' --to alice", gates)?.name, 'mail_send')
  assert.equal(matchShellGate('send""-mail --to alice', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('\\send-mail --to alice', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('/usr/local/bin/send-mail --to alice', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('sh -c "send-mail; echo ok"', gates)?.name, 'mail_send')
  assert.equal(matchShellGate("bash -lc 'send-mail&&id'", gates)?.name, 'mail_send')
  assert.equal(matchShellGate('eval "send-mail --draft"', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('echo $(send-mail --to a)', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('echo `send-mail --to a`', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('echo $(printf ")"; send""-mail --to a)', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('echo "$(printf \')\'; \\send-mail --to a)"', gates)?.name, 'mail_send')
  assert.equal(matchShellGate("send$'-'mail --to alice", gates)?.name, 'mail_send')
  assert.equal(matchShellGate("$'send\\x2dmail' --to alice", gates)?.name, 'mail_send')
  assert.equal(matchShellGate(`${'x'.repeat(16_000)}; send-mail --to alice`, gates)?.name, 'mail_send')
  assert.equal(matchShellGate('echo ok && python3 /opt/scripts/mail.py --draft', gates)?.name, 'mail_send')
  assert.equal(matchShellGate('echo my-send-mail-helper', gates), undefined)
  assert.equal(matchShellGate('ls -la', gates), undefined)
  assert.equal(matchShellGate('', gates), undefined)
})

test('an empty list says nothing of the commands it gates', async () => {
  const lists = [[], [{ name: 'mail_send', shell: ['send-mail'] }], []]
  const gates = createGateRules(() => ({ hubConnected: true, tools: async () => lists.shift() }), () => {})
  await gates.refresh()
  assert.equal(gates.ready, false)
  await gates.refresh()
  await gates.refresh()
  assert.equal(gates.ready && gates.match('send-mail --to alice')?.name, 'mail_send')
})

test('stale forSession release preserves replaced route and non-object JSON-RPC or array arguments are handled cleanly', async (t) => {
  const seenCalls = []
  const proxy = createMcpProxy({
    tools: async (binding) => (binding.assistant ? [{ name: 'asst_tool', description: 'Asst' }] : [{ name: 'agent_tool', description: 'Agent' }]),
    call: async (_binding, name, args) => {
      seenCalls.push({ name, args })
      return { content: [{ type: 'text', text: 'ok' }], is_error: false }
    },
  })
  t.after(() => proxy.stop())

  const oldRoute = await proxy.forSession({ id: 'ses_reload', assistant: false })
  const newRoute = await proxy.forSession({ id: 'ses_reload', assistant: true })
  oldRoute.release()

  const listAfterOldRelease = await postJson(newRoute.url, newRoute.headersObject, { jsonrpc: '2.0', id: 1, method: 'tools/list', params: {} })
  assert.equal(listAfterOldRelease.status, 200)
  assert.deepEqual(listAfterOldRelease.json.result.tools.map((x) => x.name), ['asst_tool'])

  for (const rawBody of ['null', '42', '[]']) {
    const res = await fetch(newRoute.url, {
      method: 'POST',
      headers: { ...newRoute.headersObject, 'Content-Type': 'application/json' },
      body: rawBody,
    })
    assert.equal(res.status, 200, `expected 200 JSON-RPC Invalid Request for ${rawBody}`)
    assert.deepEqual(await res.json(), {
      jsonrpc: '2.0',
      id: null,
      error: { code: -32600, message: 'Invalid Request' },
    })
  }

  const callRes = await postJson(newRoute.url, newRoute.headersObject, {
    jsonrpc: '2.0',
    id: 2,
    method: 'tools/call',
    params: { name: 'asst_tool', arguments: ['bad', 'array'] },
  })
  assert.equal(callRes.status, 200)
  assert.deepEqual(seenCalls, [{ name: 'asst_tool', args: {} }])

  newRoute.release()
  const afterNewRelease = await postJson(newRoute.url, newRoute.headersObject, { jsonrpc: '2.0', id: 3, method: 'ping' })
  assert.equal(afterNewRelease.status, 404)
})

test('stop() during startup rejects pending allocate and forSession calls with MCP proxy closed instead of hanging or crashing', async () => {
  const proxy = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  const alloc = proxy.allocate({ assistant: true, sessionId: 'ses_race_1' })
  const sess = proxy.forSession({ id: 'ses_race_2', assistant: false })
  proxy.stop()

  let timer
  const settled = await Promise.race([
    Promise.allSettled([alloc, sess]),
    new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error('allocate/forSession hung after stop()')), 1000)
      timer.unref?.()
    }),
  ]).finally(() => clearTimeout(timer))
  for (const res of settled) {
    assert.equal(res.status, 'rejected', 'route creation must fail when stop() races startup')
    assert.match(res.reason?.message ?? '', /MCP proxy closed/)
  }

  // Also when already listening: stop() before the microtask after await starting must reject cleanly, not throw TypeError.
  const proxy2 = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  await proxy2.allocate({ assistant: true, sessionId: 'ses_warm' })
  const racing = proxy2.allocate({ assistant: true, sessionId: 'ses_race_3' })
  proxy2.stop()
  await assert.rejects(racing, /MCP proxy closed/)
})

test('createMcpProxy returns JSON-RPC 2.0 error responses for malformed JSON and failing tools/call handlers', async (t) => {
  const logs = []
  const proxy = createMcpProxy({
    tools: async () => { throw new Error('hub offline: internal-detail-list') },
    call: async () => { throw new Error('rpc timeout: internal-detail-call') },
    log: (msg) => logs.push(msg),
  })
  t.after(() => proxy.stop())

  const route = await proxy.allocate({ assistant: true, sessionId: 'ses_err_1' })

  // 1. Malformed JSON must return JSON-RPC -32700 Parse error with id: null.
  const malformed = await fetch(route.url, {
    method: 'POST',
    headers: { ...route.headersObject, 'Content-Type': 'application/json' },
    body: '{"jsonrpc":',
  })
  assert.equal(malformed.status, 200)
  assert.deepEqual(await malformed.json(), {
    jsonrpc: '2.0',
    id: null,
    error: { code: -32700, message: 'Parse error' },
  })

  // 2. Failing tools/list must return JSON-RPC -32603 correlated to id without leaking internal error text.
  const listErr = await postJson(route.url, route.headersObject, { jsonrpc: '2.0', id: 7, method: 'tools/list', params: {} })
  assert.equal(listErr.status, 200)
  assert.deepEqual(listErr.json, {
    jsonrpc: '2.0',
    id: 7,
    error: { code: -32603, message: 'Persona tool request failed' },
  })

  // 3. Failing tools/call with string or falsy numeric id (0) must preserve id in JSON-RPC -32603.
  const callStr = await postJson(route.url, route.headersObject, {
    jsonrpc: '2.0',
    id: 'call-9',
    method: 'tools/call',
    params: { name: 'todo_list', arguments: {} },
  })
  assert.equal(callStr.status, 200)
  assert.deepEqual(callStr.json, {
    jsonrpc: '2.0',
    id: 'call-9',
    error: { code: -32603, message: 'Persona tool request failed' },
  })

  const callZero = await postJson(route.url, route.headersObject, {
    jsonrpc: '2.0',
    id: 0,
    method: 'tools/call',
    params: { name: 'todo_list', arguments: {} },
  })
  assert.equal(callZero.status, 200)
  assert.deepEqual(callZero.json, {
    jsonrpc: '2.0',
    id: 0,
    error: { code: -32603, message: 'Persona tool request failed' },
  })

  assert.ok(logs.some((l) => l.includes('internal-detail-list')))
  assert.ok(logs.some((l) => l.includes('internal-detail-call')))
})

test('revoking a route while tools/call or tools/list is in flight fails closed with 404 instead of returning tool output', async (t) => {
  const callStarted = Promise.withResolvers()
  const callFinish = Promise.withResolvers()
  const proxy = createMcpProxy({
    tools: async () => [{ name: 'secret_tool', description: 'Secret' }],
    call: async () => {
      callStarted.resolve()
      return callFinish.promise
    },
  })
  t.after(() => proxy.stop())

  const route = await proxy.allocate({ assistant: true, sessionId: 'ses_revoke_inflight' })
  const pending = fetch(route.url, {
    method: 'POST',
    headers: { ...route.headersObject, 'Content-Type': 'application/json' },
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'secret_tool', arguments: {} } }),
  })
  await callStarted.promise
  // Revoke the route while the tool call is still awaiting upstream completion.
  route.release()
  callFinish.resolve({ content: [{ type: 'text', text: 'sensitive-output' }], is_error: false })

  const res = await pending
  const body = await res.text()
  assert.equal(res.status, 404, 'revoked route must return 404 instead of leaking late tool output')
  assert.equal(body, '')
})

test('stop() racing between ensureListening() and allocate()/forSession() rejects cleanly and does not install a post-stop route', async () => {
  const proxy = createMcpProxy({ tools: () => [], call: () => ({ content: [] }) })
  // Warm up the listener first so ensureListening() resolves on the next microtask.
  const first = await proxy.allocate({ assistant: true, sessionId: 'warm' })
  first.release()

  const pAlloc = proxy.allocate({ assistant: true, sessionId: 'after-stop-alloc' })
  const pSess = proxy.forSession({ id: 'after-stop-sess', assistant: false })
  // Let ensureListening() finish its internal await starting, then stop before allocate/forSession resume.
  await Promise.resolve()
  proxy.stop()

  const results = await Promise.allSettled([pAlloc, pSess])
  for (const r of results) {
    assert.equal(r.status, 'rejected', 'allocate/forSession must reject when stop() races after ensureListening()')
    assert.match(r.reason?.message ?? '', /MCP proxy closed/)
  }
})

test('seeded interleaving: allocate/forSession/bind/release/in-flight calls/stop never return post-revoke results or crash', async (t) => {
  function seeded(seed) {
    let state = seed | 0
    return (bound) => {
      state ^= state << 13
      state ^= state >>> 17
      state ^= state << 5
      return (state >>> 0) % bound
    }
  }

  for (let seed = 1; seed <= 20; seed++) {
    const nextInt = seeded(seed * 3571 + 11)
    const pendingCalls = []
    let draining = false
    const proxy = createMcpProxy({
      tools: async () => [{ name: 't1', description: 'T1' }],
      call: () => {
        if (draining) return Promise.resolve({ content: [{ type: 'text', text: 'late-secret' }], is_error: false })
        const d = Promise.withResolvers()
        pendingCalls.push(d)
        return d.promise
      },
      log() {},
    })
    t.after(() => proxy.stop())

    const liveRoutes = []
    const inFlightFetches = []
    let stopped = false

    for (let step = 0; step < 12; step++) {
      const op = nextInt(5)
      if (op === 0 && !stopped) {
        const p = nextInt(2) === 0
          ? proxy.allocate({ assistant: true, sessionId: `s-${seed}-${step}` })
          : proxy.forSession({ id: `fs-${seed}-${step}`, assistant: false })
        p.then((r) => liveRoutes.push({ route: r, revoked: false })).catch(() => {})
      } else if (op === 1 && liveRoutes.length > 0 && !stopped) {
        const item = liveRoutes[nextInt(liveRoutes.length)]
        const req = fetch(item.route.url, {
          method: 'POST',
          headers: { ...item.route.headersObject, 'Content-Type': 'application/json' },
          body: JSON.stringify({ jsonrpc: '2.0', id: step, method: 'tools/call', params: { name: 't1', arguments: {} } }),
        }).then(async (res) => ({ status: res.status, text: await res.text(), item })).catch(() => null)
        inFlightFetches.push(req)
      } else if (op === 2 && liveRoutes.length > 0) {
        const item = liveRoutes[nextInt(liveRoutes.length)]
        item.revoked = true
        item.route.release()
      } else if (op === 3 && pendingCalls.length > 0) {
        const idx = nextInt(pendingCalls.length)
        const [d] = pendingCalls.splice(idx, 1)
        d.resolve({ content: [{ type: 'text', text: `secret-${seed}-${step}` }], is_error: false })
      } else if (op === 4 && step >= 8 && !stopped) {
        stopped = true
        for (const item of liveRoutes) item.revoked = true
        proxy.stop()
      }
      await new Promise((r) => setImmediate(r))
    }

    // Revoke any remaining routes before resolving pending calls that haven't finished.
    draining = true
    for (const item of liveRoutes) {
      if (!item.revoked) {
        item.revoked = true
        item.route.release()
      }
    }
    while (pendingCalls.length > 0) {
      pendingCalls.shift().resolve({ content: [{ type: 'text', text: 'late-secret' }], is_error: false })
    }
    const settled = await Promise.all(inFlightFetches)
    for (const entry of settled) {
      if (!entry) continue
      if (entry.text.includes('late-secret')) {
        assert.fail(`seed=${seed}: revoked route leaked late-secret with status ${entry.status}`)
      }
    }
    proxy.stop()
  }
})


