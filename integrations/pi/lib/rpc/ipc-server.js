import { createServer } from 'node:net'
import { mkdirSync, rmSync, chmodSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { randomBytes, timingSafeEqual } from 'node:crypto'
import { StringDecoder } from 'node:string_decoder'

export const BRIDGE_SOCKET_NAME = 'bridge.sock'
const TOKEN_BYTES = 32
const TOKEN_HEX_LENGTH = TOKEN_BYTES * 2
const MAX_LINE_BYTES = 64 * 1024 * 1024

export class IpcError extends Error {
  constructor(code, message) {
    super(message)
    this.name = 'IpcError'
    this.code = code
  }
}

function jsonError(id, code, message) {
  return { id: id ?? null, ok: false, error: { code, message: String(message ?? code) } }
}

// Constant-time token comparison. Tokens are 32 random bytes rendered as hex;
// iterate the issued tokens and compare byte-for-byte with timingSafeEqual.
function tokenMatches(providedHex, storedHex) {
  if (typeof providedHex !== 'string' || typeof storedHex !== 'string') return false
  if (providedHex.length !== TOKEN_HEX_LENGTH || storedHex.length !== TOKEN_HEX_LENGTH) return false
  let a
  let b
  try {
    a = Buffer.from(providedHex, 'hex')
    b = Buffer.from(storedHex, 'hex')
  } catch {
    return false
  }
  if (a.length !== TOKEN_BYTES || b.length !== TOKEN_BYTES) return false
  return timingSafeEqual(a, b)
}

export function createBridgeIpcServer({ socketDir, handlers = {}, log, maxLineBytes } = {}) {
  if (!socketDir || typeof socketDir !== 'string') {
    throw new Error('socketDir is required')
  }
  const logger = normalizeLogger(log)
  const socketPath = join(socketDir, BRIDGE_SOCKET_NAME)
  const lineLimit =
    Number.isInteger(maxLineBytes) && maxLineBytes > 0 ? maxLineBytes : MAX_LINE_BYTES

  // token -> { sessionId, issuedAt, epoch }
  const tokens = new Map()
  // sessionId -> Set<token>
  const sessionTokens = new Map()
  const sockets = new Set()
  // Authenticated in-flight requests: { ac, sessionId, epoch, token }.
  // Token/epoch/session revocation aborts the matching controllers immediately
  // instead of waiting for the handler to finish.
  const inflightAuth = new Set()
  // Minimal observability for integration verification: authenticated method counts.
  const stats = { methodCalls: {} }
  let server = null
  let startPromise = null
  let closePromise = null
  let lifecycleGen = 0
  let cancelPendingStart = null

  function ensurePrivateDir() {
    // Fail closed: a private directory is the boundary that keeps other local
    // users from reaching the socket. If it cannot be created or tightened to
    // 0700, starting the server must abort rather than run world-accessible.
    mkdirSync(socketDir, { recursive: true, mode: 0o700 })
    chmodSync(socketDir, 0o700)
  }

  function issueToken(sessionId, opts = {}) {
    if (typeof sessionId !== 'string' || sessionId.length === 0) {
      throw new IpcError('invalid_session', 'sessionId is required')
    }
    const epoch = opts && opts.epoch !== undefined ? opts.epoch : null
    const token = randomBytes(TOKEN_BYTES).toString('hex')
    tokens.set(token, { sessionId, issuedAt: Date.now(), epoch })
    if (!sessionTokens.has(sessionId)) sessionTokens.set(sessionId, new Set())
    sessionTokens.get(sessionId).add(token)
    return token
  }

  function abortInflightAuth(predicate, reason = new Error('token_revoked')) {
    for (const entry of [...inflightAuth]) {
      if (!predicate(entry)) continue
      if (entry.ac.signal.aborted) continue
      try {
        entry.ac.abort(reason)
      } catch {
        // abort never throws for a plain reason
      }
    }
  }

  function revokeToken(sessionId, tokenOrOpts) {
    // Backward compatible: revokeToken(sessionId, tokenString) revokes one token.
    if (typeof tokenOrOpts === 'string') {
      const token = tokenOrOpts
      const record = tokens.get(token)
      if (record && (!sessionId || record.sessionId === sessionId)) {
        tokens.delete(token)
        const set = sessionTokens.get(record.sessionId)
        set?.delete(token)
      }
      abortInflightAuth(
        (entry) => entry.token === token && (!sessionId || entry.sessionId === sessionId),
      )
      return
    }
    // Epoch-scoped revocation: revokeToken(sessionId, { epoch }) removes every
    // token of that generation for the session (e.g. worker restart).
    if (tokenOrOpts && typeof tokenOrOpts === 'object') {
      const epoch = tokenOrOpts.epoch
      const set = sessionTokens.get(sessionId)
      if (set) {
        for (const candidate of [...set]) {
          const record = tokens.get(candidate)
          if (record && record.epoch === epoch) {
            tokens.delete(candidate)
            set.delete(candidate)
          }
        }
        if (set.size === 0) sessionTokens.delete(sessionId)
      }
      abortInflightAuth((entry) => entry.sessionId === sessionId && entry.epoch === epoch)
      return
    }
    // No second argument: revoke every token for the session.
    if (sessionId !== undefined) {
      const set = sessionTokens.get(sessionId)
      if (set) {
        for (const candidate of set) tokens.delete(candidate)
        set.clear()
        sessionTokens.delete(sessionId)
      }
      abortInflightAuth((entry) => entry.sessionId === sessionId)
    }
  }

  function authenticate(request) {
    const token = request?.token
    const sessionId = request?.session_id
    if (typeof token !== 'string' || token.length !== TOKEN_HEX_LENGTH) {
      return { ok: false, code: 'unauthorized', message: 'missing or malformed token' }
    }
    if (typeof sessionId !== 'string' || sessionId.length === 0) {
      return { ok: false, code: 'unauthorized', message: 'missing session id' }
    }
    let matched = null
    for (const [storedToken, record] of tokens) {
      if (record.sessionId !== sessionId) continue
      if (tokenMatches(token, storedToken)) {
        matched = record
        break
      }
    }
    if (!matched) {
      return { ok: false, code: 'unauthorized', message: 'invalid token' }
    }
    return { ok: true, sessionId: matched.sessionId, epoch: matched.epoch ?? null }
  }

  async function dispatch(request, ac) {
    const id = request && (request.id ?? null)
    if (!request || typeof request !== 'object') {
      return jsonError(id, 'bad_request', 'request must be a JSON object')
    }
    const auth = authenticate(request)
    if (!auth.ok) return jsonError(id, auth.code, auth.message)

    const entry = { ac, sessionId: auth.sessionId, epoch: auth.epoch, token: request.token }
    inflightAuth.add(entry)
    try {
      const method = request.method
      if (typeof method !== 'string' || method.length === 0) {
        return jsonError(id, 'invalid_method', 'method is required')
      }
      stats.methodCalls[method] = (stats.methodCalls[method] || 0) + 1
      const handler = handlers[method]
      if (typeof handler !== 'function') {
        return jsonError(id, 'unknown_method', `no handler for ${method}`)
      }
      try {
        const params = request.params && typeof request.params === 'object' ? request.params : {}
        const result = await handler(params, {
          sessionId: auth.sessionId,
          epoch: auth.epoch,
          request,
          signal: ac.signal,
        })
        return { id, ok: true, result: result === undefined ? null : result }
      } catch (err) {
        const code = err && typeof err.code === 'string' ? err.code : 'handler_error'
        return jsonError(id, code, err instanceof Error ? err.message : String(err))
      }
    } finally {
      inflightAuth.delete(entry)
    }
  }

  function createConnection(socket) {
    sockets.add(socket)
    const decoder = new StringDecoder('utf8')
    let buffer = ''
    // Raw bytes accumulated for the line currently being framed (since the
    // previous LF). Counting on every chunk — before a newline arrives — is
    // what bounds memory for a client that streams an endless line.
    let pendingLineBytes = 0
    let connectionDone = false
    // One controller per in-flight request on this socket; aborted when the
    // transport goes away so long-running handlers can cancel.
    const inflight = new Set()

    const writeResponse = (response) => {
      if (socket.destroyed || socket.writableEnded) return
      try {
        socket.write(`${JSON.stringify(response)}\n`)
      } catch (err) {
        logger.warn?.('bridge ipc write failed', err)
      }
    }

    const rejectTooLarge = () => {
      if (connectionDone) return
      connectionDone = true
      writeResponse(jsonError(null, 'line_too_large', `request line exceeds ${lineLimit} bytes`))
      try {
        socket.destroy()
      } catch {
        // already gone
      }
    }

    // Account raw chunk bytes against per-line limits. LF (0x0a) can never be
    // a byte inside a multibyte UTF-8 sequence, so scanning raw bytes is exact
    // for framing. Returns true when the cap is exceeded.
    const accountChunk = (raw) => {
      let segmentStart = 0
      let lf = raw.indexOf(0x0a)
      while (lf !== -1) {
        pendingLineBytes += lf - segmentStart
        if (pendingLineBytes > lineLimit) return true
        pendingLineBytes = 0
        segmentStart = lf + 1
        lf = raw.indexOf(0x0a, segmentStart)
      }
      pendingLineBytes += raw.length - segmentStart
      return pendingLineBytes > lineLimit
    }

    const abortInflight = () => {
      for (const ac of inflight) {
        if (!ac.signal.aborted) {
          try {
            ac.abort(new Error('ipc_client_disconnected'))
          } catch {
            // abort never throws for a plain reason
          }
        }
      }
      inflight.clear()
    }

    socket.on('data', (chunk) => {
      if (connectionDone) return
      const raw = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk)
      // Check BEFORE appending to the decode buffer so an oversized line is
      // never cached in full.
      if (accountChunk(raw)) {
        rejectTooLarge()
        return
      }
      buffer += decoder.write(raw)
      let index
      while ((index = buffer.indexOf('\n')) >= 0) {
        let line = buffer.slice(0, index)
        buffer = buffer.slice(index + 1)
        if (line.endsWith('\r')) line = line.slice(0, -1)
        if (line.length === 0) continue
        let request
        try {
          request = JSON.parse(line)
        } catch {
          writeResponse(jsonError(null, 'parse_error', 'malformed JSON request'))
          continue
        }
        const ac = new AbortController()
        inflight.add(ac)
        Promise.resolve()
          .then(() => dispatch(request, ac))
          .then((response) => writeResponse(response))
          .catch((err) => writeResponse(jsonError(request?.id ?? null, 'internal', err?.message ?? 'internal error')))
          .finally(() => inflight.delete(ac))
      }
    })
    socket.on('error', (err) => {
      logger.warn?.('bridge ipc connection error', err)
      abortInflight()
    })
    socket.on('close', () => {
      sockets.delete(socket)
      abortInflight()
    })
  }

  function start() {
    if (startPromise) return startPromise
    if (server && !closePromise) return Promise.resolve(socketPath)
    const myGen = ++lifecycleGen
    const waitClose = closePromise
    let pending = null
    pending = (async () => {
      if (waitClose) await waitClose
      if (myGen !== lifecycleGen) throw new Error('bridge_server_closed')
      try {
        ensurePrivateDir()
      } catch (err) {
        const wrapped = new Error(`bridge ipc private directory is not usable: ${err?.message ?? err}`)
        wrapped.code = 'insecure_socket_dir'
        logger.error?.(wrapped.message, err)
        throw wrapped
      }
      try {
        statSync(socketPath)
        rmSync(socketPath, { force: true })
      } catch {
        // socket path does not exist yet
      }
      return await new Promise((resolve, reject) => {
        const srv = createServer(createConnection)
        server = srv
        let settled = false
        const fail = (err) => {
          if (settled) return
          settled = true
          if (cancelPendingStart === cancel) cancelPendingStart = null
          if (startPromise === pending) startPromise = null
          // Never leave a listening server, socket file, or issued tokens behind
          // when startup fails.
          const ownsServer = server === srv
          if (ownsServer) server = null
          if (myGen === lifecycleGen) {
            tokens.clear()
            sessionTokens.clear()
          }
          if (ownsServer) {
            try {
              srv.close()
            } catch {
              // ignore
            }
            try {
              rmSync(socketPath, { force: true })
            } catch {
              // ignore
            }
          }
          reject(err)
        }
        const cancel = (err) => fail(err)
        cancelPendingStart = cancel
        srv.on('error', (err) => {
          logger.error?.('bridge ipc server error', err)
          fail(err)
        })
        srv.listen(socketPath, () => {
          if (settled || myGen !== lifecycleGen) {
            if (server === srv) server = null
            try {
              srv.close()
            } catch {
              // ignore
            }
            if (myGen === lifecycleGen) {
              try {
                rmSync(socketPath, { force: true })
              } catch {
                // ignore
              }
            }
            if (!settled) fail(new Error('bridge_server_closed'))
            return
          }
          try {
            chmodSync(socketPath, 0o600)
          } catch (err) {
            logger.error?.('could not tighten socket permissions; refusing to start', err)
            fail(err instanceof Error ? err : new Error(String(err)))
            return
          }
          settled = true
          if (cancelPendingStart === cancel) cancelPendingStart = null
          if (startPromise === pending) startPromise = null
          resolve(socketPath)
        })
      })
    })().finally(() => {
      if (startPromise === pending) startPromise = null
    })
    startPromise = pending
    return pending
  }

  function close() {
    ++lifecycleGen
    const abortStart = cancelPendingStart
    cancelPendingStart = null
    startPromise = null
    const active = server
    server = null
    tokens.clear()
    sessionTokens.clear()
    abortInflightAuth(() => true, new Error('bridge_server_closed'))
    if (abortStart) abortStart(new Error('bridge_server_closed'))
    if (closePromise) return closePromise
    if (!active) {
      try {
        rmSync(socketPath, { force: true })
      } catch {
        // ignore
      }
      return Promise.resolve()
    }
    const closing = new Promise((resolve) => {
      for (const socket of sockets) {
        try {
          socket.destroy()
        } catch {
          // ignore
        }
      }
      let finished = false
      const done = () => {
        if (finished) return
        finished = true
        try {
          rmSync(socketPath, { force: true })
        } catch {
          // ignore
        }
        if (closePromise === closing) closePromise = null
        resolve()
      }
      try {
        active.close(done)
      } catch {
        done()
      }
    })
    closePromise = closing
    return closing
  }

  return {
    socketPath,
    start,
    close,
    issueToken,
    revokeToken,
    authenticate,
    stats,
    get tokenCount() {
      return tokens.size
    },
  }
}

function normalizeLogger(log) {
  if (!log) return {}
  if (typeof log === 'function') return { debug: log, info: log, warn: log, error: log }
  return log
}

export default createBridgeIpcServer
