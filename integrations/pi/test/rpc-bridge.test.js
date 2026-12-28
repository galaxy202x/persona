import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EventEmitter, once } from 'node:events'
import { mkdtempSync, realpathSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createConnection, createServer } from 'node:net'
import {
  JsonlDecoder,
  PiRpcError,
  createPiRpcClient,
} from '../lib/rpc/client.js'
import { createWorkerPool } from '../lib/rpc/pool.js'
import {
  BRIDGE_SOCKET_NAME,
  createBridgeIpcServer,
} from '../lib/rpc/ipc-server.js'
import personaBridge, { blockedEnvNames, sanitizeJsonSchema } from '../lib/rpc/ext-bridge.js'

function tempDir(t, prefix = 'pp-rpc-bridge-') {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), prefix)))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  return dir
}

function waitFor(predicate, { timeout = 2000, interval = 10 } = {}) {
  const deadline = Date.now() + timeout
  return new Promise((resolve, reject) => {
    const tick = () => {
      let result
      try {
        result = predicate()
      } catch (err) {
        reject(err)
        return
      }
      if (result) resolve(result)
      else if (Date.now() >= deadline) reject(new Error('condition timed out'))
      else setTimeout(tick, interval)
    }
    tick()
  })
}

// ---------- JSONL framing ----------

test('JsonlDecoder splits LF and strips a trailing CR', () => {
  const decoder = new JsonlDecoder()
  assert.deepEqual(decoder.push('{"a":1}\r\n{"b":2}\n'), [{ a: 1 }, { b: 2 }].map((o) => JSON.stringify(o)))
  assert.deepEqual(decoder.push('tail'), [])
  assert.deepEqual(decoder.end(), ['tail'])
})

test('JsonlDecoder handles multibyte UTF-8 split across chunks', () => {
  const decoder = new JsonlDecoder()
  const bytes = Buffer.from(JSON.stringify({ text: 'café ☕' }) + '\n', 'utf8')
  const lines = []
  for (let i = 0; i < bytes.length; i += 3) lines.push(...decoder.push(bytes.subarray(i, i + 3)))
  assert.equal(lines.length, 1)
  assert.deepEqual(JSON.parse(lines[0]), { text: 'café ☕' })
})

test('JsonlDecoder keeps U+2028 and U+2029 inside JSON strings', () => {
  const decoder = new JsonlDecoder()
  const line = JSON.stringify({ text: 'a b c' })
  const lines = decoder.push(line + '\n')
  assert.equal(lines.length, 1)
  assert.deepEqual(JSON.parse(lines[0]), { text: 'a b c' })
})

test('JsonlDecoder end() flushes an unterminated tail', () => {
  const decoder = new JsonlDecoder()
  assert.deepEqual(decoder.push('{"x":1}'), [])
  assert.deepEqual(decoder.end(), ['{"x":1}'])
})

// ---------- fake child ----------

class FakeStdin extends EventEmitter {
  constructor() {
    super()
    this.chunks = []
    this.ended = false
  }

  write(chunk, callback) {
    this.chunks.push(String(chunk))
    if (typeof callback === 'function') process.nextTick(callback)
    return true
  }

  end() {
    this.ended = true
  }
}

class FakeChild extends EventEmitter {
  constructor({ pid = 424242, detached = false } = {}) {
    super()
    this.stdin = new FakeStdin()
    this.stdout = new EventEmitter()
    this.stderr = new EventEmitter()
    this.pid = pid
    this.detached = detached
    this.kills = []
  }

  kill(signal) {
    this.kills.push(signal)
  }

  respond(message) {
    this.stdout.emit('data', Buffer.from(`${JSON.stringify({ type: 'response', ...message })}\n`, 'utf8'))
  }

  emitExit(code = 0, signal = null) {
    this.emit('exit', code, signal)
  }

  lastRequest() {
    const raw = this.stdin.chunks.at(-1)
    return raw ? JSON.parse(raw.trim()) : null
  }
}

async function startClient(t, options = {}) {
  const child = new FakeChild(options.child || {})
  const client = createPiRpcClient({
    spawnFn: async () => child,
    requestTimeoutMs: 1000,
    ...options,
  })
  const state = { sessionFile: '/tmp/pp-session.json' }
  const startPromise = client.start()
  const req = await waitFor(() => child.lastRequest()?.type === 'get_state' ? child.lastRequest() : null)
  child.respond({ id: req.id, success: true, data: state })
  await startPromise
  t.after(() => client.stop(50).catch(() => {}))
  return { client, child, state }
}

// ---------- RPC client ----------

test('client start performs get_state and records sessionFile', async (t) => {
  const { client, state } = await startClient(t)
  assert.deepEqual(client.state, state)
  assert.equal(client.sessionFile, '/tmp/pp-session.json')
  assert.equal(client.child.lastRequest().type, 'get_state')
})

test('client command resolves success and rejects with PiRpcError on failure', async (t) => {
  const { client, child } = await startClient(t)
  const okPromise = client.command('ping', { value: 1 })
  const okReq = await waitFor(() => child.lastRequest()?.type === 'ping' ? child.lastRequest() : null)
  child.respond({ id: okReq.id, success: true, data: { pong: true } })
  assert.deepEqual(await okPromise, { pong: true })

  const badPromise = client.command('boom', {})
  const badReq = await waitFor(() => child.lastRequest()?.type === 'boom' ? child.lastRequest() : null)
  child.respond({ id: badReq.id, success: false, error: { message: 'nope', code: 'boom_code' } })
  await assert.rejects(badPromise, (err) => err instanceof PiRpcError && err.code === 'boom_code')
})

test('client command times out with code timeout', async (t) => {
  const { client } = await startClient(t, { requestTimeoutMs: 30 })
  await assert.rejects(client.command('slow', {}), (err) => err.code === 'timeout')
})

test('client command honors an aborted AbortSignal', async (t) => {
  const { client } = await startClient(t)
  const ac = new AbortController()
  const promise = client.command('wait', {}, { signal: ac.signal })
  ac.abort(new Error('canceled'))
  await assert.rejects(promise, /canceled/)
})

test('client serializes writes in call order', async (t) => {
  const { client, child } = await startClient(t)
  const first = client.command('one', {})
  const second = client.command('two', {})
  await waitFor(() => child.stdin.chunks.length >= 3)
  const requests = child.stdin.chunks.slice(1).map((line) => JSON.parse(line))
  assert.deepEqual(requests.map((req) => req.type), ['one', 'two'])
  child.respond({ id: requests[0].id, success: true, data: {} })
  child.respond({ id: requests[1].id, success: true, data: {} })
  await Promise.all([first, second])
})

test('an stdin error outside writes is handled without crashing', async (t) => {
  const { client, child } = await startClient(t)
  assert.doesNotThrow(() => child.stdin.emit('error', new Error('EPIPE')))
  assert.equal(client.alive, true)
})

test('prompt pre-arms the settle barrier and agent_settled resolves it', async (t) => {
  const { client, child } = await startClient(t)
  const promptPromise = client.prompt('hello')
  const req = await waitFor(() => child.lastRequest()?.type === 'prompt' ? child.lastRequest() : null)
  child.respond({ id: req.id, success: true, data: { disposition: 'started' } })
  await promptPromise
  const settled = client.waitSettled(500)
  child.stdout.emit('data', Buffer.from(`${JSON.stringify({ type: 'agent_start' })}\n`))
  child.stdout.emit('data', Buffer.from(`${JSON.stringify({ type: 'agent_end' })}\n`))
  child.stdout.emit('data', Buffer.from(`${JSON.stringify({ type: 'agent_settled' })}\n`))
  await assert.doesNotReject(settled)
  assert.equal(client.running, false)
})

test('a handled prompt response does not arm a settle barrier', async (t) => {
  const { client, child } = await startClient(t)
  const promptPromise = client.prompt('handled')
  const req = await waitFor(() => child.lastRequest()?.type === 'prompt' ? child.lastRequest() : null)
  child.respond({ id: req.id, success: true, data: { disposition: 'handled' } })
  await promptPromise
  await client.waitSettled(50)
})

test('unexpected exit rejects pending work and the settle barrier', async (t) => {
  const { client, child } = await startClient(t)
  const promptPromise = client.prompt('hello')
  const req = await waitFor(() => child.lastRequest()?.type === 'prompt' ? child.lastRequest() : null)
  child.respond({ id: req.id, success: true, data: {} })
  await promptPromise
  const settle = client.waitSettled(500)
  const exitInfoPromise = once(client, 'exit')
  child.emitExit(1, null)
  const [info] = await exitInfoPromise
  assert.equal(info.failure, true)
  await assert.rejects(settle, /exited/)
  assert.equal(client.exitHandled, true)
})

test('stop() ends stdin and escalates TERM then KILL when the child lingers', async (t) => {
  const { child, client } = await startClient(t)
  const stopPromise = client.stop(15)
  await stopPromise
  assert.equal(child.stdin.ended, true)
  assert.ok(child.kills.includes('SIGTERM'))
  assert.ok(child.kills.includes('SIGKILL'))
})

test('stop() returns once the leader exits after EOF', async (t) => {
  const { child, client } = await startClient(t)
  const stopPromise = client.stop(200)
  setTimeout(() => child.emitExit(0, null), 10)
  await stopPromise
  assert.deepEqual(child.kills, [])
})

test('crashed detached group kill path is tolerated for a vanished group', async (t) => {
  const { client, child } = await startClient(t, { child: { pid: 999999, detached: true } })
  child.emitExit(1, null)
  assert.equal(client.exitHandled, true)
})

test('backpressured stdin writes settle promptly on close or exit without deadlocking writeChain', async (t) => {
  // Case 1: stdin closes while backpressured without emitting drain or error.
  {
    const { client, child } = await startClient(t, { requestTimeoutMs: 2000 })
    child.stdin.write = (chunk) => {
      child.stdin.chunks.push(String(chunk))
      return false
    }
    const cmd = client.command('backpressured', {}, { timeoutMs: 2000 })
    const queuedWrite = client.writeLine({ type: 'follow_up_write' })
    await waitFor(() => child.stdin.chunks.length >= 2)
    child.stdin.destroyed = true
    child.stdin.emit('close')

    const outcome = await Promise.race([
      Promise.all([
        cmd.then(() => 'resolved', (err) => err.code),
        queuedWrite,
      ]),
      new Promise((resolve) => setTimeout(() => resolve('hung'), 250)),
    ])
    assert.deepEqual(outcome, ['write_failed', false])
  }

  // Case 2: child exits while stdin is backpressured and never emits close/drain.
  {
    const { client, child } = await startClient(t, { requestTimeoutMs: 2000 })
    child.stdin.write = (chunk) => {
      child.stdin.chunks.push(String(chunk))
      return false
    }
    const writePromise = client.writeLine({ type: 'backpressured_exit' })
    await waitFor(() => child.stdin.chunks.length >= 2)
    child.emitExit(1, null)

    const outcome = await Promise.race([
      writePromise,
      new Promise((resolve) => setTimeout(() => resolve('hung'), 250)),
    ])
    assert.equal(outcome, false)
  }
})

test('exit flushes and dispatches an unterminated final stdout JSONL response before rejecting remaining pending commands', async (t) => {
  const { client, child } = await startClient(t)
  const answered = client.command('final_op', {})
  const unanswered = client.command('still_waiting', {})
  await waitFor(() => child.stdin.chunks.length >= 3)
  const answeredReq = JSON.parse(child.stdin.chunks[1])

  const unansweredCheck = assert.rejects(unanswered, (err) => err instanceof PiRpcError && err.code === 'process_exited')

  // Final response written without trailing newline immediately before exit.
  child.stdout.emit(
    'data',
    Buffer.from(JSON.stringify({ type: 'response', id: answeredReq.id, success: true, data: { ok: 42 } }), 'utf8'),
  )
  child.emitExit(0, null)

  assert.deepEqual(await answered, { ok: 42 })
  await unansweredCheck
})

test('a real crashed worker reaps descendants in its detached group', { skip: process.platform === 'win32' }, async (t) => {
  const script = `
    import { spawn } from 'node:child_process'
    let buffer = ''
    process.stdin.on('data', (chunk) => {
      buffer += chunk
      let idx
      while ((idx = buffer.indexOf('\\n')) >= 0) {
        const line = buffer.slice(0, idx)
        buffer = buffer.slice(idx + 1)
        const msg = JSON.parse(line)
        if (msg.type === 'get_state') {
          const grandchild = spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)'], { stdio: 'ignore' })
          process.stdout.write(JSON.stringify({ type: 'response', id: msg.id, success: true, data: { grandchildPid: grandchild.pid } }) + '\\n')
        }
      }
    })
  `
  let grandchildPid = 0
  let client = null
  // Registered before start() so a failure after spawn still reaps both the
  // group and the recorded grandchild PID.
  t.after(() => {
    try { if (grandchildPid > 0) process.kill(grandchildPid, 'SIGKILL') } catch {}
    try { if (client?.pid) process.kill(-client.pid, 'SIGKILL') } catch {}
  })
  client = createPiRpcClient({
    spawnSpec: {
      command: process.execPath,
      args: ['--input-type=module', '-e', script],
      stdio: ['pipe', 'pipe', 'pipe'],
    },
    requestTimeoutMs: 5000,
  })
  await client.start()
  grandchildPid = client.state?.grandchildPid || 0
  assert.ok(grandchildPid > 0)
  const exited = once(client, 'exit')
  client.child.kill('SIGKILL')
  await exited
  await waitFor(() => {
    try {
      process.kill(grandchildPid, 0)
      return false
    } catch (err) {
      if (err.code === 'ESRCH') return true
      throw err
    }
  })
})

test('stop() settles cleanly without error when no child was spawned and blocks subsequent start()', async () => {
  const failedErrors = []
  const failedClient = createPiRpcClient({
    spawnFn: async () => {
      throw new Error('spawn failed')
    },
    log: { error: (...args) => failedErrors.push(args) },
  })
  await assert.rejects(failedClient.start(), /spawn failed/)
  await failedClient.stop(25)
  assert.equal(failedClient.exitHandled, true)
  assert.deepEqual(failedErrors, [])

  let spawnCalls = 0
  const preStoppedErrors = []
  const preStopped = createPiRpcClient({
    spawnFn: async () => {
      spawnCalls += 1
      return new FakeChild()
    },
    log: { error: (...args) => preStoppedErrors.push(args) },
  })
  await preStopped.stop(25)
  assert.equal(preStopped.exitHandled, true)
  assert.deepEqual(preStoppedErrors, [])
  await assert.rejects(preStopped.start(), (err) => err instanceof PiRpcError && err.code === 'closed')
  assert.equal(spawnCalls, 0)
})

test('stop() racing with an in-flight async spawnFn waits for and stops the child without running get_state', async () => {
  let resolveSpawn
  const spawnReady = new Promise((resolve) => {
    resolveSpawn = resolve
  })
  const errors = []
  const client = createPiRpcClient({
    spawnFn: () => spawnReady,
    requestTimeoutMs: 1000,
    log: { error: (...args) => errors.push(args) },
  })

  const startPromise = client.start()
  let stopSettled = false
  const stopPromise = client.stop(50).then(() => {
    stopSettled = true
  })

  await Promise.resolve()
  assert.equal(stopSettled, false)

  const child = new FakeChild()
  child.stdin.end = () => {
    child.stdin.ended = true
    queueMicrotask(() => child.emitExit(0, null))
  }
  resolveSpawn(child)

  await stopPromise
  await assert.rejects(startPromise, (err) => err instanceof PiRpcError && err.code === 'closed')
  assert.equal(child.stdin.ended, true)
  assert.deepEqual(child.stdin.chunks, [])
  assert.equal(client.exitHandled, true)
  assert.equal(client.alive, false)
  assert.deepEqual(errors, [])
})

test('start() stops the spawned child when the initial get_state handshake fails', async () => {
  const child = new FakeChild()
  child.stdin.end = () => {
    child.stdin.ended = true
    queueMicrotask(() => child.emitExit(0, null))
  }
  const client = createPiRpcClient({
    spawnFn: async () => child,
    requestTimeoutMs: 1000,
  })

  const startPromise = client.start()
  const req = await waitFor(() => (child.lastRequest()?.type === 'get_state' ? child.lastRequest() : null))
  child.respond({
    id: req.id,
    success: false,
    error: { message: 'init boom', code: 'init_failed' },
  })

  await assert.rejects(startPromise, (err) => err instanceof PiRpcError && err.code === 'init_failed')
  assert.equal(child.stdin.ended, true)
  assert.equal(client.exitHandled, true)
  assert.equal(client.alive, false)
})

// ---------- worker pool ----------

function makePool(t, { limit = 8, idleMs = 10_000, now = Date.now, busy = () => false } = {}) {
  let created = 0
  const stopped = []
  const pool = createWorkerPool({
    limit,
    idleMs,
    now,
    busy,
    create: async (worker) => {
      created += 1
      return { id: created, stop: async () => stopped.push(worker) }
    },
    reapIntervalMs: false,
  })
  t.after(() => pool.stop().catch(() => {}))
  return { pool, stopped, get created() { return created } }
}

test('pool reuses one worker for the same session with lease accounting', async (t) => {
  const { pool } = makePool(t)
  const session = { id: 's1' }
  const w1 = await pool.acquire(session)
  const w2 = await pool.acquire(session)
  assert.equal(w1, w2)
  assert.equal(w1.leases, 2)
  await pool.release(w1)
  assert.equal(w1.leases, 1)
  assert.equal(pool.size, 1)
})

test('pool retires the idle oldest worker when the limit is reached', async (t) => {
  const { pool, stopped } = makePool(t, { limit: 1 })
  const a = await pool.acquire({ id: 'a' })
  await pool.release(a)
  const b = await pool.acquire({ id: 'b' })
  assert.equal(pool.size, 1)
  assert.equal(stopped.length, 1)
  assert.equal(b.session.id, 'b')
})

test('pool reports busy when every worker is busy', async (t) => {
  const { pool } = makePool(t, { limit: 1, busy: (session) => session.id === 'a' })
  const a = await pool.acquire({ id: 'a' })
  await pool.release(a)
  await assert.rejects(pool.acquire({ id: 'b' }), (err) => err.code === 'busy')
})

test('pool rejects binding a second owner to a bound worker', async (t) => {
  const { pool } = makePool(t)
  const worker = await pool.reserve()
  pool.bind(worker, { id: 'a' })
  assert.throws(() => pool.bind(worker, { id: 'b' }), /already has an owner/)
})

test('pool reaps idle workers past idleMs using the injected clock', async (t) => {
  let now = 1000
  const { pool } = makePool(t, { idleMs: 100, now: () => now })
  const worker = await pool.acquire({ id: 'a' })
  await pool.release(worker)
  now += 99
  await pool.reap()
  assert.equal(pool.size, 1)
  now += 2
  await pool.reap()
  assert.equal(pool.size, 0)
})

test('pool validates limits and clamps the reaper interval', () => {
  assert.throws(() => createWorkerPool({ limit: 0, create: async () => ({}), busy: () => false }), /1 and 64/)
  assert.throws(() => createWorkerPool({ limit: 65, create: async () => ({}), busy: () => false }), /1 and 64/)
  assert.throws(() => createWorkerPool({ create: async () => ({}) }), /busy predicate/)
  const pool = createWorkerPool({ create: async () => ({}), busy: () => false, reapIntervalMs: 1 })
  assert.equal(pool.reapIntervalMs, 10)
  const pool2 = createWorkerPool({ create: async () => ({}), busy: () => false, reapIntervalMs: 999_999 })
  assert.equal(pool2.reapIntervalMs, 30_000)
  const pool3 = createWorkerPool({ create: async () => ({}), busy: () => false, reapIntervalMs: false })
  assert.equal(pool3.reapIntervalMs, null)
  pool.stop()
  pool2.stop()
  pool3.stop()
})

test('pool removes a worker when creation fails', async (t) => {
  const pool = createWorkerPool({
    limit: 2,
    busy: () => false,
    reapIntervalMs: false,
    create: async () => { throw new Error('boom') },
  })
  t.after(() => pool.stop().catch(() => {}))
  await assert.rejects(pool.reserve(), /boom/)
  assert.equal(pool.size, 0)
})

// ---------- IPC server ----------

function ipcCall(socketPath, payload, { raw } = {}) {
  return new Promise((resolve, reject) => {
    const socket = createConnection(socketPath)
    let buffer = ''
    let settled = false
    const done = (value) => {
      if (settled) return
      settled = true
      socket.destroy()
      resolve(value)
    }
    socket.on('connect', () => {
      socket.write(raw ?? `${JSON.stringify(payload)}\n`)
    })
    socket.on('data', (chunk) => {
      buffer += chunk.toString('utf8')
      const idx = buffer.indexOf('\n')
      if (idx >= 0) {
        try {
          done(JSON.parse(buffer.slice(0, idx)))
        } catch (err) {
          reject(err)
        }
      }
    })
    socket.on('close', () => done({ closed: true }))
    socket.on('error', reject)
  })
}

async function startIpc(t, handlers = {}, options = {}) {
  const dir = tempDir(t)
  const server = createBridgeIpcServer({ socketDir: dir, handlers, ...options })
  await server.start()
  t.after(() => server.close().catch(() => {}))
  return { server, dir, socketPath: join(dir, BRIDGE_SOCKET_NAME) }
}

test('IPC server creates a private 0700 directory and 0600 socket', async (t) => {
  const { dir, socketPath } = await startIpc(t)
  assert.equal(statSync(dir).mode & 0o777, 0o700)
  assert.equal(statSync(socketPath).mode & 0o777, 0o600)
})

test('IPC server authenticates tokens and dispatches handlers', async (t) => {
  const calls = []
  const { server, socketPath } = await startIpc(t, {
    echo: async (params, ctx) => {
      calls.push({ params, sessionId: ctx.sessionId, epoch: ctx.epoch, signal: ctx.signal })
      return { echoed: params.value }
    },
  })
  const token = server.issueToken('sess-1', { epoch: 3 })
  const ok = await ipcCall(socketPath, {
    id: 'r1', token, session_id: 'sess-1', method: 'echo', params: { value: 42 },
  })
  assert.equal(ok.ok, true)
  assert.deepEqual(ok.result, { echoed: 42 })
  assert.equal(calls[0].sessionId, 'sess-1')
  assert.equal(calls[0].epoch, 3)
  assert.equal(server.stats.methodCalls.echo, 1)

  const badToken = await ipcCall(socketPath, {
    id: 'r2', token: 'a'.repeat(64), session_id: 'sess-1', method: 'echo', params: {},
  })
  assert.equal(badToken.ok, false)
  assert.equal(badToken.error.code, 'unauthorized')

  const wrongSession = await ipcCall(socketPath, {
    id: 'r3', token, session_id: 'other', method: 'echo', params: {},
  })
  assert.equal(wrongSession.error.code, 'unauthorized')

  const missingToken = await ipcCall(socketPath, { id: 'r4', session_id: 'sess-1', method: 'echo' })
  assert.equal(missingToken.error.code, 'unauthorized')

  const unknown = await ipcCall(socketPath, {
    id: 'r5', token, session_id: 'sess-1', method: 'nope', params: {},
  })
  assert.equal(unknown.error.code, 'unknown_method')
})

test('IPC server revokes one token without affecting other tokens', async (t) => {
  const { server, socketPath } = await startIpc(t, { ping: async () => 'pong' })
  const a = server.issueToken('sess', { epoch: 1 })
  const b = server.issueToken('sess', { epoch: 1 })
  server.revokeToken('sess', a)
  const revoked = await ipcCall(socketPath, { id: 1, token: a, session_id: 'sess', method: 'ping' })
  assert.equal(revoked.error.code, 'unauthorized')
  const alive = await ipcCall(socketPath, { id: 2, token: b, session_id: 'sess', method: 'ping' })
  assert.equal(alive.ok, true)
})

test('IPC epoch revocation aborts in-flight handlers and keeps other epochs valid', async (t) => {
  let entered = null
  const gate = Promise.withResolvers()
  const { server, socketPath } = await startIpc(t, {
    wait: async (_params, ctx) => {
      entered = ctx
      gate.resolve()
      await new Promise((resolve, reject) => {
        ctx.signal.addEventListener('abort', () => reject(ctx.signal.reason), { once: true })
      })
    },
    ping: async () => 'pong',
  })
  const oldToken = server.issueToken('sess', { epoch: 1 })
  const newToken = server.issueToken('sess', { epoch: 2 })
  const pending = ipcCall(socketPath, { id: 1, token: oldToken, session_id: 'sess', method: 'wait' })
  await gate.promise
  assert.equal(entered.signal.aborted, false)
  server.revokeToken('sess', { epoch: 1 })
  const response = await pending
  assert.equal(response.ok, false)
  assert.equal(response.error.code, 'handler_error')
  assert.equal(entered.signal.aborted, true)

  const alive = await ipcCall(socketPath, { id: 2, token: newToken, session_id: 'sess', method: 'ping' })
  assert.equal(alive.ok, true)
})

test('IPC session revocation aborts every in-flight request', async (t) => {
  const gate = Promise.withResolvers()
  const { server, socketPath } = await startIpc(t, {
    wait: async (_params, ctx) => {
      gate.resolve()
      await new Promise((_resolve, reject) => {
        ctx.signal.addEventListener('abort', () => reject(ctx.signal.reason), { once: true })
      })
    },
  })
  const token = server.issueToken('sess')
  const pending = ipcCall(socketPath, { id: 1, token, session_id: 'sess', method: 'wait' })
  await gate.promise
  server.revokeToken('sess')
  const response = await pending
  assert.equal(response.ok, false)
})

test('IPC rejects malformed JSON and keeps the connection usable', async (t) => {
  const { server, socketPath } = await startIpc(t, { ping: async () => 'pong' })
  const token = server.issueToken('sess')
  const socket = createConnection(socketPath)
  let buffer = ''
  const responses = []
  socket.on('data', (chunk) => {
    buffer += chunk.toString('utf8')
    let idx
    while ((idx = buffer.indexOf('\n')) >= 0) {
      responses.push(buffer.slice(0, idx))
      buffer = buffer.slice(idx + 1)
    }
  })
  await new Promise((r) => socket.once('connect', r))
  socket.write('{broken json\n')
  await waitFor(() => responses.length === 1)
  assert.equal(JSON.parse(responses[0]).error.code, 'parse_error')
  socket.write(`${JSON.stringify({ id: 9, token, session_id: 'sess', method: 'ping' })}\n`)
  await waitFor(() => responses.length === 2)
  assert.equal(JSON.parse(responses[1]).result, 'pong')
  socket.destroy()
})

test('IPC enforces the per-line byte cap', async (t) => {
  const dir = tempDir(t)
  const server = createBridgeIpcServer({ socketDir: dir, handlers: {}, maxLineBytes: 64 })
  await server.start()
  t.after(() => server.close().catch(() => {}))
  const socketPath = join(dir, BRIDGE_SOCKET_NAME)
  const payload = `${JSON.stringify({ id: 1, token: 'x'.repeat(64), session_id: 'sess', method: 'ping', pad: 'y'.repeat(300) })}\n`
  const response = await ipcCall(socketPath, null, { raw: payload })
  assert.ok(response.error?.code === 'line_too_large' || response.closed === true)
})

test('IPC close removes the socket file and aborts handlers', async (t) => {
  const gate = Promise.withResolvers()
  const dir = tempDir(t)
  const server = createBridgeIpcServer({
    socketDir: dir,
    handlers: {
      wait: async (_p, ctx) => {
        gate.resolve()
        await new Promise((_r, reject) => {
          ctx.signal.addEventListener('abort', () => reject(ctx.signal.reason), { once: true })
        })
      },
    },
  })
  const socketPath = join(dir, BRIDGE_SOCKET_NAME)
  await server.start()
  const token = server.issueToken('sess')
  const pending = ipcCall(socketPath, { id: 1, token, session_id: 'sess', method: 'wait' })
  await gate.promise
  await server.close()
  const response = await pending
  assert.ok(response.ok === false || response.closed === true)
  assert.equal(statSync(socketPath, { throwIfNoEntry: false }), undefined)
})

test('IPC refuses to start when the socket directory is not usable', async () => {
  const file = join(tmpdir(), `pp-not-a-dir-${process.pid}-${Date.now()}`)
  writeFileSync(file, 'x')
  try {
    const server = createBridgeIpcServer({ socketDir: file, handlers: {} })
    await assert.rejects(server.start(), (err) => err.code === 'insecure_socket_dir')
  } finally {
    rmSync(file, { force: true })
  }
})

// ---------- extension bridge ----------

function makeMockPi() {
  const handlers = new Map()
  const tools = new Map()
  const providers = new Map()
  const activeTools = []
  const logs = []
  const pi = {
    providers,
    registerProvider(id, config) {
      providers.set(id, config)
    },
    registerTool(definition) {
      tools.set(definition.name, definition)
    },
    on(name, fn) {
      handlers.set(name, fn)
    },
    setActiveTools(names) {
      activeTools.length = 0
      activeTools.push(...names)
    },
    getActiveTools() {
      return activeTools.slice()
    },
    getAllTools() {
      return [...tools.values()]
    },
    log: {
      error: (...args) => logs.push(['error', ...args]),
      warn: (...args) => logs.push(['warn', ...args]),
      info: (...args) => logs.push(['info', ...args]),
    },
  }
  return { pi, handlers, tools, providers, activeTools, logs }
}

function requestRecorder(responses = {}) {
  const calls = []
  const request = async (method, params, options = {}) => {
    calls.push({ method, params, options })
    if (responses[method] instanceof Error) throw responses[method]
    if (typeof responses[method] === 'function') return responses[method](params, options)
    return responses[method] ?? null
  }
  return { request, calls, responses }
}

function createBridge(t, { request, env = {}, options = {}, pi = makeMockPi() } = {}) {
  const bridgeApi = personaBridge(pi.pi, {
    env,
    token: '',
    tokenFile: '',
    sockPath: '',
    request,
    ...options,
  })
  return { ...pi, ...bridgeApi, bridge: bridgeApi }
}

test('bridge requires the Pi extension API', () => {
  assert.throws(() => personaBridge({}), /requires the Pi extension API/)
})

test('bootstrap envelope is burned once and providers register in memory with cost defaults', (t) => {
  const dir = tempDir(t)
  const tokenFile = join(dir, 'bootstrap.json')
  writeFileSync(tokenFile, JSON.stringify({
    token: 'boot-secret',
    providers: {
      'alpha-provider': {
        baseUrl: 'http://127.0.0.1:18080/v1',
        apiKey: '$ALPHA_API_KEY',
        models: [{ id: 'alpha-model' }],
      },
    },
  }))
  const mock = makeMockPi()
  const bridge = personaBridge(mock.pi, { env: {}, tokenFile, token: 'inline', sockPath: '' })
  assert.equal(bridge.config.token, 'boot-secret')
  assert.equal(bridge.config.sockPath, '')
  assert.equal(statSync(tokenFile, { throwIfNoEntry: false }), undefined)
  const registered = mock.providers.get('alpha-provider')
  assert.equal(registered.models[0].cost.input, 0)
  assert.equal(registered.models[0].cost.output, 0)
})

test('bootstrap unlink failure fails closed and ignores inline tokens', (t) => {
  const dir = tempDir(t)
  const tokenFile = join(dir, 'bootstrap.json')
  writeFileSync(tokenFile, JSON.stringify({ token: 'file-token' }))
  const mock = makeMockPi()
  const unlinkFile = () => {
    const error = new Error('permission denied')
    error.code = 'EACCES'
    throw error
  }
  const bridge = personaBridge(mock.pi, {
    env: {},
    tokenFile,
    token: 'inline-token',
    sockPath: '',
    unlinkFile,
  })
  assert.equal(bridge.config.token, '')
  assert.equal(mock.providers.size, 0)
})

test('missing bootstrap file falls back to the inline token; plain text file is accepted', (t) => {
  const dir = tempDir(t)
  const missing = join(dir, 'missing.json')
  const mock1 = makeMockPi()
  const b1 = personaBridge(mock1.pi, { env: {}, tokenFile: missing, token: 'inline', sockPath: '' })
  assert.equal(b1.config.token, 'inline')

  const file = join(dir, 'token.txt')
  writeFileSync(file, 'plain-token\n')
  const mock2 = makeMockPi()
  const b2 = personaBridge(mock2.pi, { env: {}, tokenFile: file, sockPath: '' })
  assert.equal(b2.config.token, 'plain-token')
})

test('real process env scrub removes regex matches and PERSONA_PI_BLOCKED_ENV names', () => {
  const keys = [
    'PERSONA_PI_TEST_BRIDGE_TOKEN',
    'PERSONA_PI_TEST_DB_SECRET',
    'PERSONA_PI_BLOCKED_ENV',
    'PERSONA_PI_TEST_CUSTOM_KEY',
  ]
  const saved = {}
  for (const key of keys) saved[key] = process.env[key]
  process.env.PERSONA_PI_TEST_BRIDGE_TOKEN = 'a'
  process.env.PERSONA_PI_TEST_DB_SECRET = 'b'
  process.env.PERSONA_PI_BLOCKED_ENV = 'PERSONA_PI_TEST_CUSTOM_KEY'
  process.env.PERSONA_PI_TEST_CUSTOM_KEY = 'c'
  try {
    const mock = makeMockPi()
    personaBridge(mock.pi, { token: '', tokenFile: '', sockPath: '' })
    assert.equal(process.env.PERSONA_PI_TEST_BRIDGE_TOKEN, undefined)
    assert.equal(process.env.PERSONA_PI_TEST_DB_SECRET, undefined)
    assert.equal(process.env.PERSONA_PI_TEST_CUSTOM_KEY, undefined)
  } finally {
    for (const key of keys) {
      if (saved[key] === undefined) delete process.env[key]
      else process.env[key] = saved[key]
    }
  }
})

test('injected env is never mutated by the bridge', () => {
  const env = { A_TOKEN: 'x', PERSONA_PI_BLOCKED_ENV: 'CUSTOM_SECRET' }
  const mock = makeMockPi()
  personaBridge(mock.pi, { env, token: '', tokenFile: '', sockPath: '' })
  assert.equal(env.A_TOKEN, 'x')
  assert.equal(env.CUSTOM_SECRET, undefined)
  assert.equal(env.PERSONA_PI_BLOCKED_ENV, 'CUSTOM_SECRET')
})

test('blocked env list keeps the explicitly allowed provider credential readable', () => {
  const env = {
    ALPHA_API_KEY: 'alpha',
    BETA_API_KEY: 'beta',
    OTHER_SECRET: 's',
    PERSONA_PI_BLOCKED_ENV: 'BETA_API_KEY,OTHER_SECRET',
    PERSONA_PI_ALLOWED_ENV: 'ALPHA_API_KEY',
  }
  const names = blockedEnvNames(env)
  assert.ok(names.includes('BETA_API_KEY'))
  assert.ok(names.includes('OTHER_SECRET'))
  assert.ok(!names.includes('ALPHA_API_KEY'))
})

test('blocked env list blocks every credential name when nothing is allowed', () => {
  const names = blockedEnvNames({
    ALPHA_API_KEY: 'a',
    PERSONA_PI_BLOCKED_ENV: 'BETA_API_KEY',
  })
  assert.ok(names.includes('ALPHA_API_KEY'))
  assert.ok(names.includes('BETA_API_KEY'))
})

test('dynamic tools register active/hidden definitions and preserve non-bridge tools', async (t) => {
  const recorder = requestRecorder({
    'bridge.state': {},
    'bridge.tools': {
      tools: [
        {
          name: 'alpha_tool',
          description: 'Alpha',
          input_schema: {
            type: 'object',
            properties: { q: { $ref: '#/$defs/Q' } },
            $defs: { Q: { type: 'string' } },
          },
        },
        { name: 'beta_offline', offline: true },
      ],
    },
  })
  const mock = makeMockPi()
  mock.activeTools.push('pi_builtin_tool')
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  const result = bridge.reconcile(recorder.responses['bridge.tools'])
  assert.deepEqual(result.activeNames, ['alpha_tool'])
  assert.deepEqual(result.hiddenNames, ['beta_offline'])

  const alphaDef = mock.tools.get('alpha_tool')
  assert.equal(alphaDef.parameters.properties.q.type, 'string')
  assert.equal(alphaDef.parameters.$ref, undefined)
  assert.equal(alphaDef.parameters.$defs, undefined)
  assert.deepEqual(mock.activeTools, ['pi_builtin_tool', 'alpha_tool'])
  assert.equal(mock.tools.get('beta_offline').exposure, 'hidden')

  // A disappeared tool is hidden and removed from the active set.
  bridge.reconcile({ tools: [] })
  assert.deepEqual(mock.activeTools, ['pi_builtin_tool'])
  assert.equal(mock.tools.get('alpha_tool').exposure, 'hidden')
  const offlineResult = await mock.tools.get('alpha_tool').execute('id', {}, undefined)
  assert.equal(offlineResult.details.offline, true)
})

test('bridge tool execution forwards arguments and normalizes is_error', async (t) => {
  const recorder = requestRecorder({
    'bridge.call_tool': { content: [{ type: 'text', text: 'ok' }], is_error: true },
  })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  bridge.reconcile({ tools: [{ name: 'alpha_tool', input_schema: { type: 'object' } }] })
  const result = await mock.tools.get('alpha_tool').execute('call-1', { q: 'x' }, undefined)
  assert.equal(result.isError, true)
  assert.equal(recorder.calls[0].method, 'bridge.call_tool')
  assert.deepEqual(recorder.calls[0].params.arguments, { q: 'x' })
})

test('ask_user answers multiple questions by exact key without copying answers', async (t) => {
  const recorder = requestRecorder({
    'bridge.ask': { answers: { 'Question One?': 'first', 'Question Two?': 'second' } },
  })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  const result = await mock.tools.get('ask_user').execute('id', {
    questions: [{ question: 'Question One?' }, { question: 'Question Two?' }],
  })
  assert.match(result.content[0].text, /Question One\?\nfirst/)
  assert.match(result.content[0].text, /Question Two\?\nsecond/)
  assert.equal(recorder.calls[0].params.kind, 'question')
  assert.equal(recorder.calls[0].options.timeoutMs, 0)

  const missingKey = requestRecorder({ 'bridge.ask': { answers: { 'Question One?': 'only' } } })
  const mock2 = makeMockPi()
  const bridge2 = createBridge(t, { request: missingKey.request, pi: mock2 })
  const result2 = await mock2.tools.get('ask_user').execute('id', {
    questions: [{ question: 'Question One?' }, { question: 'Question Two?' }],
  })
  assert.match(result2.content[0].text, /Question Two\?\n$/)
})

test('ask_user accepts the legacy single-question form and normalizes options', async (t) => {
  const recorder = requestRecorder({ 'bridge.ask': 'yes' })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  const result = await mock.tools.get('ask_user').execute('id', {
    question: 'Pick one?',
    options: ['a', { label: 'b', description: 'bee' }],
  })
  assert.equal(result.content[0].text, 'yes')
  assert.equal(recorder.calls[0].params.question, 'Pick one?')
  assert.deepEqual(recorder.calls[0].params.options, [
    { label: 'a', description: '' },
    { label: 'b', description: 'bee' },
  ])
})

test('ask_user reports bridge failures as isError content', async (t) => {
  const recorder = requestRecorder({ 'bridge.ask': new Error('socket gone') })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  const result = await mock.tools.get('ask_user').execute('id', { question: 'Q?' })
  assert.equal(result.isError, true)
  assert.match(result.content[0].text, /socket gone/)
})

test('read-only mode denies mutating tools even with an allow decision', async (t) => {
  const recorder = requestRecorder({ 'bridge.authorize': { allow: true } })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, env: { PERSONA_PI_READONLY: '1' }, pi: mock })
  const blocked = await bridge.handleToolCall({ toolName: 'bash', input: { command: 'rm -rf' } }, {})
  assert.equal(blocked.block, true)
  assert.equal(recorder.calls.length, 0)

  const allowed = await bridge.handleToolCall({ toolName: 'read', input: {} }, {})
  assert.equal(allowed, undefined)
  assert.equal(recorder.calls[0].method, 'bridge.authorize')

  const unknown = await bridge.handleToolCall({ toolName: 'write', input: {} }, {})
  assert.equal(unknown.block, true)
})

test('read-only state allowlist is trusted only after a successful state sync', async (t) => {
  const recorder = requestRecorder({
    'bridge.state': { readonlyTools: ['custom_reader'] },
    'bridge.tools': [],
    'bridge.authorize': { allow: true },
  })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, env: { PERSONA_PI_READONLY: 'true' }, pi: mock })
  const before = await bridge.handleToolCall({ toolName: 'custom_reader', input: {} }, {})
  assert.equal(before.block, true)

  await bridge.sync()
  assert.equal(bridge.isStateSynced(), true)
  const after = await bridge.handleToolCall({ toolName: 'custom_reader', input: {} }, {})
  assert.equal(after, undefined)

  // Deny set always wins over a state allow entry.
  const recorder2 = requestRecorder({
    'bridge.state': { readonlyTools: ['bash'] },
    'bridge.tools': [],
    'bridge.authorize': { allow: true },
  })
  const mock2 = makeMockPi()
  const bridge2 = createBridge(t, { request: recorder2.request, env: { PERSONA_PI_READONLY: '1' }, pi: mock2 })
  await bridge2.sync()
  const bash = await bridge2.handleToolCall({ toolName: 'bash', input: {} }, {})
  assert.equal(bash.block, true)
})

test('a failed state sync clears stale policy and allowlists', async (t) => {
  let failState = false
  const recorder = requestRecorder({
    'bridge.state': () => failState ? Promise.reject(new Error('down')) : { readonlyTools: ['custom_reader'] },
    'bridge.tools': [],
    'bridge.authorize': { allow: true },
  })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, env: { PERSONA_PI_READONLY: '1' }, pi: mock })
  await bridge.sync()
  assert.equal(bridge.getState().readonlyTools[0], 'custom_reader')
  failState = true
  await bridge.sync()
  assert.equal(bridge.getState(), null)
  assert.equal(bridge.isStateSynced(), false)
  const blocked = await bridge.handleToolCall({ toolName: 'custom_reader', input: {} }, {})
  assert.equal(blocked.block, true)
})

test('authorize failures fail closed', async (t) => {
  const recorder = requestRecorder({ 'bridge.authorize': new Error('ipc broken') })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  const result = await bridge.handleToolCall({ toolName: 'read', input: {} }, { signal: new AbortController().signal })
  assert.equal(result.block, true)
  assert.match(result.reason, /failing closed/)
})

test('needConfirm asks the bridge and only affirmative answers release the call', async (t) => {
  const recorder = requestRecorder({
    'bridge.authorize': { needConfirm: true, reason: 'review needed' },
    'bridge.ask': { allow: true },
  })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  const released = await bridge.handleToolCall(
    { toolName: 'write', toolCallId: 'call-9', input: { path: 'x' } },
    { signal: new AbortController().signal },
  )
  assert.equal(released, undefined)
  const askCall = recorder.calls.find((c) => c.method === 'bridge.ask')
  assert.equal(askCall.params.kind, 'permission')
  assert.equal(askCall.params.tool_use_id, 'call-9')
  assert.deepEqual(askCall.params.tool_input, { path: 'x' })

  recorder.responses['bridge.ask'] = { allow: false }
  const denied = await bridge.handleToolCall({ toolName: 'write', input: {} }, {})
  assert.equal(denied.block, true)
})

test('confirmWithUser falls back to Pi ui.confirm without a bridge channel', async (t) => {
  const mock = makeMockPi()
  const bridge = createBridge(t, { pi: mock })
  const ctx = { ui: { confirm: async (_title, _message, opts) => opts ? true : true } }
  assert.equal(await bridge.confirmWithUser('read', {}, ctx), true)
  assert.equal(await bridge.confirmWithUser('read', {}, { ui: { confirm: async () => false } }), false)
  assert.equal(await bridge.confirmWithUser('read', {}, {}), false)
})

test('before_agent_start appends policy and memory once, and adds hidden context', async (t) => {
  const recorder = requestRecorder({
    'bridge.state': { policy: 'POLICY-TEXT', memoryPrompt: 'MEMORY-TEXT', hiddenContext: 'HIDDEN' },
    'bridge.tools': [],
  })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  await bridge.sync()
  const handler = mock.handlers.get('before_agent_start')
  const result = await handler({ systemPrompt: 'BASE-PROMPT' })
  assert.match(result.systemPrompt, /BASE-PROMPT/)
  assert.match(result.systemPrompt, /POLICY-TEXT/)
  assert.match(result.systemPrompt, /MEMORY-TEXT/)
  assert.equal(result.message.display, false)
  assert.equal(result.message.content, 'HIDDEN')

  // Dedup: policy already present in the event prompt is not appended twice.
  const again = await handler({ systemPrompt: 'BASE\n\nPOLICY-TEXT' })
  assert.equal((again.systemPrompt.match(/POLICY-TEXT/g) || []).length, 1)
})

test('legacy memory_prompt and object policy shapes are supported', async (t) => {
  const recorder = requestRecorder({
    'bridge.state': { policy: { prompt: 'POLICY-OBJ' }, memory_prompt: 'MEM-LEGACY' },
    'bridge.tools': [],
  })
  const mock = makeMockPi()
  const bridge = createBridge(t, { request: recorder.request, pi: mock })
  await bridge.sync()
  const result = await mock.handlers.get('before_agent_start')({ systemPrompt: '' })
  assert.match(result.systemPrompt, /POLICY-OBJ/)
  assert.match(result.systemPrompt, /MEM-LEGACY/)
})

test('session_start triggers a bridge sync', async (t) => {
  let syncCount = 0
  const recorder = requestRecorder({
    'bridge.state': () => { syncCount += 1; return {} },
    'bridge.tools': [],
  })
  const mock = makeMockPi()
  createBridge(t, { request: recorder.request, pi: mock })
  await mock.handlers.get('session_start')()
  assert.ok(syncCount >= 1)
})

test('sanitizeJsonSchema inlines local refs and strips schema keywords', () => {
  const schema = {
    $schema: 'https://example.com/schema',
    type: 'object',
    properties: {
      a: { $ref: '#/$defs/A' },
      b: { $ref: '#/definitions/B' },
      nested: { $ref: '#/$defs/A' },
    },
    $defs: { A: { type: 'string' } },
    definitions: { B: { type: 'integer' } },
  }
  const out = sanitizeJsonSchema(schema)
  assert.equal(out.$schema, undefined)
  assert.equal(out.$defs, undefined)
  assert.deepEqual(out.properties.a, { type: 'string' })
  assert.deepEqual(out.properties.b, { type: 'integer' })
  assert.deepEqual(out.properties.nested, { type: 'string' })
  assert.equal(sanitizeJsonSchema(null).type, 'object')

  const circular = sanitizeJsonSchema({ $ref: '#/$defs/C', $defs: { C: { $ref: '#/$defs/C' } } })
  assert.equal(circular.type, 'object')
})

test('netRequest settles promptly when IPC server closes mid-request or returns a null-id protocol error', async (t) => {
  // Case 1: IPC server closes cleanly while a timeoutMs: 0 bridge.call_tool request is in-flight.
  {
    const dir = tempDir(t)
    const entered = Promise.withResolvers()
    const server = createBridgeIpcServer({
      socketDir: dir,
      handlers: {
        'bridge.call_tool': async (_params, ctx) => {
          entered.resolve()
          await new Promise((_r, reject) => {
            ctx.signal.addEventListener('abort', () => reject(ctx.signal.reason), { once: true })
          })
        },
      },
    })
    await server.start()
    t.after(() => server.close().catch(() => {}))
    const token = server.issueToken('sess-close')
    const socketPath = join(dir, BRIDGE_SOCKET_NAME)
    const mock = makeMockPi()
    const bridge = personaBridge(mock.pi, {
      env: {},
      token,
      tokenFile: '',
      sockPath: socketPath,
      sessionId: 'sess-close',
    })
    bridge.reconcile({ tools: [{ name: 'long_tool', input_schema: { type: 'object' } }] })

    const callPromise = mock.tools.get('long_tool').execute('call-close', { q: 'wait' }, undefined)
    await entered.promise
    await server.close()

    const outcome = await Promise.race([
      callPromise.then(() => ({ status: 'resolved' }), (err) => ({ status: 'rejected', err })),
      new Promise((resolve) => setTimeout(() => resolve({ status: 'hung' }), 500)),
    ])
    assert.equal(outcome.status, 'rejected', 'timeoutMs: 0 netRequest must reject when the IPC socket closes')
  }

  // Case 2: IPC server rejects an oversized request line (id: null line_too_large + destroy).
  {
    const dir = tempDir(t)
    const server = createBridgeIpcServer({
      socketDir: dir,
      handlers: { 'bridge.call_tool': async () => ({ content: [{ type: 'text', text: 'ok' }] }) },
      maxLineBytes: 64,
    })
    await server.start()
    t.after(() => server.close().catch(() => {}))
    const token = server.issueToken('sess-big')
    const socketPath = join(dir, BRIDGE_SOCKET_NAME)
    const mock = makeMockPi()
    const bridge = personaBridge(mock.pi, {
      env: {},
      token,
      tokenFile: '',
      sockPath: socketPath,
      sessionId: 'sess-big',
    })
    bridge.reconcile({ tools: [{ name: 'big_tool', input_schema: { type: 'object' } }] })

    const callPromise = mock.tools.get('big_tool').execute('call-big', { pad: 'x'.repeat(200) }, undefined)
    const outcome = await Promise.race([
      callPromise.then(() => ({ status: 'resolved' }), (err) => ({ status: 'rejected', err })),
      new Promise((resolve) => setTimeout(() => resolve({ status: 'hung' }), 500)),
    ])
    assert.equal(outcome.status, 'rejected', 'oversized request must reject instead of hanging')
  }

  // Case 3: Server sends a connection-level { id: null, ok: false } error frame and ends cleanly.
  {
    const dir = tempDir(t)
    const socketPath = join(dir, 'proto-err.sock')
    const server = createServer((socket) => {
      socket.once('data', () => {
        socket.end(`${JSON.stringify({ id: null, ok: false, error: { code: 'line_too_large', message: 'frame too large' } })}\n`)
      })
    })
    await new Promise((resolve, reject) => {
      server.once('error', reject)
      server.listen(socketPath, resolve)
    })
    t.after(() => new Promise((resolve) => server.close(() => resolve())))

    const mock = makeMockPi()
    const bridge = personaBridge(mock.pi, {
      env: {},
      token: 'tok',
      tokenFile: '',
      sockPath: socketPath,
      sessionId: 'sess-proto',
    })
    bridge.reconcile({ tools: [{ name: 'proto_tool', input_schema: { type: 'object' } }] })

    const callPromise = mock.tools.get('proto_tool').execute('call-proto', {}, undefined)
    const outcome = await Promise.race([
      callPromise.then(() => ({ status: 'resolved' }), (err) => ({ status: 'rejected', err })),
      new Promise((resolve) => setTimeout(() => resolve({ status: 'hung' }), 500)),
    ])
    assert.equal(outcome.status, 'rejected')
    assert.equal(outcome.err.code, 'line_too_large')
    assert.match(outcome.err.message, /frame too large/)
  }
})
