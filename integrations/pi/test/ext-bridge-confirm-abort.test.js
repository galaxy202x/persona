import { test } from 'node:test'
import assert from 'node:assert/strict'
import { getEventListeners } from 'node:events'
import { mkdtempSync, rmSync } from 'node:fs'
import net from 'node:net'
import { join } from 'node:path'
import personaBridge from '../lib/rpc/ext-bridge.js'

function createFakePi() {
  const handlers = new Map()
  const tools = new Map()
  return {
    handlers,
    tools,
    on(event, fn) {
      handlers.set(event, fn)
    },
    registerTool(def) {
      tools.set(def.name, def)
    },
    getActiveTools() {
      return [...tools.keys()]
    },
    setActiveTools() {},
  }
}

function seeded(seed) {
  let state = seed | 0
  return (bound) => {
    state ^= state << 13
    state ^= state >>> 17
    state ^= state << 5
    return (state >>> 0) % bound
  }
}

test('handleToolCall aborts in-flight bridge.ask confirmation over IPC and disconnects the server socket', { timeout: 5000 }, async (t) => {
  const dir = mkdtempSync('/tmp/pi-ext-confirm-')
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const sockPath = join(dir, 'bridge.sock')

  const askReceived = Promise.withResolvers()
  const askClosed = Promise.withResolvers()
  const openSockets = new Set()
  const server = net.createServer((socket) => {
    openSockets.add(socket)
    socket.once('close', () => openSockets.delete(socket))
    let buf = ''
    socket.setEncoding('utf8')
    socket.on('data', (chunk) => {
      buf += chunk
      let idx
      while ((idx = buf.indexOf('\n')) >= 0) {
        const line = buf.slice(0, idx)
        buf = buf.slice(idx + 1)
        if (!line.trim()) continue
        const req = JSON.parse(line)
        if (req.method === 'bridge.authorize') {
          socket.write(JSON.stringify({
            id: req.id,
            ok: true,
            result: { needConfirm: true, reason: 'Needs user approval' },
          }) + '\n')
        } else if (req.method === 'bridge.ask') {
          askReceived.resolve(req)
          // Intentionally never answer: simulate a user who has not tapped the card yet.
          socket.once('close', () => askClosed.resolve())
        }
      }
    })
  })
  await new Promise((resolve) => server.listen(sockPath, resolve))
  t.after(() => {
    for (const s of openSockets) s.destroy()
    server.close()
  })

  const bridge = personaBridge(createFakePi(), {
    sockPath,
    token: 'tok-test',
    sessionId: 'sess-1',
    env: {},
  })

  const ac = new AbortController()
  const callPromise = bridge.handleToolCall(
    { toolName: 'bash', toolCallId: 'call-1', input: { cmd: 'echo hi' } },
    { signal: ac.signal },
  )

  const askReq = await askReceived.promise
  assert.equal(askReq.params.tool_name, 'bash')

  // Interrupt the turn while the approval card is pending.
  ac.abort(new Error('turn interrupted'))

  const outcome = await Promise.race([
    callPromise,
    new Promise((_, reject) => setTimeout(() => reject(new Error('handleToolCall hung after abort')), 1000)),
  ])
  assert.equal(outcome?.block, true, 'aborted confirmation must fail closed and block tool call')
  await Promise.race([
    askClosed.promise,
    new Promise((_, reject) => setTimeout(() => reject(new Error('IPC socket was not destroyed on abort')), 1000)),
  ])
  assert.equal(getEventListeners(ac.signal, 'abort').length, 0)
})

test('confirmWithUser passes ctx.signal to bridge.ask and fails closed if aborted before or during confirmation', async () => {
  const seenSignals = []
  const lateApprove = Promise.withResolvers()
  const bridge = personaBridge(createFakePi(), {
    env: {},
    request(method, _params, opts) {
      seenSignals.push({ method, signal: opts?.signal })
      if (method === 'bridge.authorize') return Promise.resolve({ needConfirm: true, reason: 'Confirm' })
      if (method === 'bridge.ask') return lateApprove.promise
      return Promise.resolve({})
    },
  })

  const ac = new AbortController()
  const pending = bridge.handleToolCall({ toolName: 'write', toolCallId: 'c2', input: {} }, { signal: ac.signal })
  await Promise.resolve()
  await Promise.resolve()

  const askCall = seenSignals.find((entry) => entry.method === 'bridge.ask')
  assert.ok(askCall, 'expected bridge.ask call')
  assert.equal(askCall.signal, ac.signal, 'bridge.ask must receive ctx.signal')

  // Even if a custom/injected request resolves with allow after abort, fail closed.
  ac.abort(new Error('cancelled'))
  lateApprove.resolve({ allow: true })
  const outcome = await pending
  assert.equal(outcome?.block, true, 'late approval after abort must still block')

  // Fallback ctx.ui.confirm without a bridge channel must also check signal and pass it through.
  const noBridge = personaBridge(createFakePi(), { env: {} })
  const uiCalls = []
  const preAborted = new AbortController()
  preAborted.abort(new Error('already cancelled'))
  const preResult = await noBridge.confirmWithUser('bash', { reason: 'confirm' }, {
    signal: preAborted.signal,
    ui: {
      async confirm(title, message, opts) {
        uiCalls.push({ title, message, opts })
        return true
      },
    },
  })
  assert.equal(preResult, false, 'pre-aborted signal must not invoke ui.confirm')
  assert.equal(uiCalls.length, 0)
})

test('netRequest fails closed without uncaught exception when tool params cannot be JSON-serialized', { timeout: 5000 }, async (t) => {
  const dir = mkdtempSync('/tmp/pi-ext-json-')
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const sockPath = join(dir, 'bridge.sock')

  const server = net.createServer((socket) => {
    socket.resume()
  })
  await new Promise((resolve) => server.listen(sockPath, resolve))
  t.after(() => server.close())

  const bridge = personaBridge(createFakePi(), {
    sockPath,
    token: 'tok-test',
    sessionId: 'sess-2',
    timeoutMs: 500,
    env: {},
  })

  const circular = {}
  circular.self = circular

  const outcome = await bridge.handleToolCall(
    { toolName: 'custom', toolCallId: 'c3', input: circular },
    {},
  )
  assert.equal(outcome?.block, true, 'unserializable params must fail closed instead of throwing uncaught')
})

test('seeded interleaving: authorize/confirm/abort always settles fail-closed on abort with zero listener leaks', async () => {
  for (let seed = 1; seed <= 32; seed++) {
    const nextInt = seeded(seed * 4099 + 13)
    const ac = new AbortController()
    const authDeferred = Promise.withResolvers()
    const askDeferred = Promise.withResolvers()
    authDeferred.promise.catch(() => {})
    askDeferred.promise.catch(() => {})
    let askStarted = false
    let askAbortedViaSignal = false

    const bridge = personaBridge(createFakePi(), {
      env: {},
      request(method, _params, opts) {
        if (opts?.signal?.aborted) {
          return Promise.reject(opts.signal.reason ?? new Error('aborted'))
        }
        const deferred = method === 'bridge.authorize' ? authDeferred : askDeferred
        if (method === 'bridge.ask') askStarted = true
        return new Promise((resolve, reject) => {
          const onAbort = () => {
            if (method === 'bridge.ask') askAbortedViaSignal = true
            reject(opts.signal.reason ?? new Error('aborted'))
          }
          opts?.signal?.addEventListener('abort', onAbort, { once: true })
          deferred.promise.then(
            (val) => {
              opts?.signal?.removeEventListener('abort', onAbort)
              resolve(val)
            },
            (err) => {
              opts?.signal?.removeEventListener('abort', onAbort)
              reject(err)
            },
          )
        })
      },
    })

    const willAbort = nextInt(2) === 1
    const abortPhase = nextInt(4) // 0=before call, 1=during authorize, 2=during ask, 3=after ask resolves
    const authMode = nextInt(3) // 0=needConfirm, 1=allow, 2=deny
    const askMode = nextInt(3) // 0=allow, 1=deny, 2=error

    if (willAbort && abortPhase === 0) ac.abort(new Error('abort-0'))

    const resultPromise = bridge.handleToolCall(
      { toolName: 'bash', toolCallId: `seed-${seed}`, input: { seed } },
      { signal: ac.signal },
    )

    if (willAbort && abortPhase === 1) ac.abort(new Error('abort-1'))

    if (authMode === 0) authDeferred.resolve({ needConfirm: true, reason: 'confirm' })
    else if (authMode === 1) authDeferred.resolve({ allow: true })
    else authDeferred.resolve({ block: true, reason: 'denied' })

    await Promise.resolve()
    await Promise.resolve()

    if (willAbort && abortPhase === 2) ac.abort(new Error('abort-2'))

    if (askMode === 0) askDeferred.resolve({ allow: true })
    else if (askMode === 1) askDeferred.resolve({ allow: false })
    else askDeferred.reject(new Error('ask transport error'))

    if (willAbort && abortPhase === 3) ac.abort(new Error('abort-3'))

    const outcome = await resultPromise
    if (willAbort && (abortPhase <= 1 || (abortPhase === 2 && authMode === 0))) {
      assert.equal(outcome?.block, true, `seed=${seed} phase=${abortPhase}: aborted call must block`)
      if (askStarted && abortPhase === 2) {
        assert.equal(askAbortedViaSignal, true, `seed=${seed}: active bridge.ask must receive abort via signal`)
      }
    } else if (!willAbort) {
      const shouldAllow = authMode === 1 || (authMode === 0 && askMode === 0)
      if (shouldAllow) assert.equal(outcome, undefined, `seed=${seed}: approved call should pass`)
      else assert.equal(outcome?.block, true, `seed=${seed}: unapproved call should block`)
    }
    assert.equal(getEventListeners(ac.signal, 'abort').length, 0, `seed=${seed}: abort listeners leaked`)
  }
})
