import http from 'node:http'
import { randomBytes, timingSafeEqual } from 'node:crypto'
import { Readable } from 'node:stream'

const ROUTE_RE = /^\/p\/([^/]+)\/v1\/responses$/

const HOP_BY_HOP = new Set([
  'connection',
  'keep-alive',
  'proxy-connection',
  'transfer-encoding',
  'te',
  'trailer',
  'upgrade',
])

function connectionTokens(headerValue) {
  const tokens = new Set()
  const values = Array.isArray(headerValue) ? headerValue : [headerValue]
  for (const value of values) {
    if (typeof value !== 'string') continue
    for (const token of value.split(',')) {
      const name = token.trim().toLowerCase()
      if (name) tokens.add(name)
    }
  }
  return tokens
}

function jsonError(res, status, message) {
  if (res.headersSent) {
    try { res.destroy() } catch {}
    return
  }
  res.writeHead(status, { 'content-type': 'application/json; charset=utf-8' })
  res.end(JSON.stringify({ error: { message } }))
}

const DEFAULT_MAX_BODY_BYTES = 32 * 1024 * 1024

function normalizeMaxBodyBytes(value) {
  return Number.isInteger(value) && value > 0 ? value : DEFAULT_MAX_BODY_BYTES
}

// Buffer the request body so the upstream fetch can set an exact
// Content-Length. Strict HTTP/1.1 servers reject Transfer-Encoding: chunked
// request bodies for POST endpoints.
function readRequestBody(req, limit) {
  const declared = req.headers?.['content-length']
  if (declared !== undefined) {
    const declaredLength = Number(declared)
    if (Number.isFinite(declaredLength) && declaredLength > limit) {
      // Reject before buffering anything. Drain the remainder (without an
      // error listener-less stream) so the 413 response can be delivered.
      req.on('error', () => {})
      try { req.resume() } catch {}
      return Promise.resolve({ status: 'too_large' })
    }
  }

  return new Promise((resolve) => {
    const chunks = []
    let total = 0
    let settled = false
    let overflow = false

    const cleanup = () => {
      req.removeListener('data', onData)
      req.removeListener('end', onEnd)
      req.removeListener('error', onError)
      req.removeListener('aborted', onAborted)
      req.removeListener('close', onClose)
    }
    const settle = (result) => {
      if (settled) return
      settled = true
      resolve(result)
    }
    const onData = (chunk) => {
      if (overflow) return // keep draining the remainder without buffering it
      total += chunk.length
      if (total > limit) {
        overflow = true
        settle({ status: 'too_large' })
        return
      }
      chunks.push(chunk)
    }
    const onEnd = () => {
      if (!settled) settle({ status: 'ok', body: Buffer.concat(chunks, total) })
      cleanup()
    }
    const onError = () => {
      settle({ status: 'aborted' })
      cleanup()
    }
    const onAborted = () => {
      settle({ status: 'aborted' })
      cleanup()
    }
    const onClose = () => {
      if (!req.complete) settle({ status: 'aborted' })
      cleanup()
    }

    req.on('data', onData)
    req.on('end', onEnd)
    req.on('error', onError)
    req.on('aborted', onAborted)
    req.on('close', onClose)
  })
}

// Local loopback-only reverse proxy for the Pi Responses API. Child Pi
// processes never see the real upstream credential: they hold a per-session
// random bearer key, and this proxy injects the upstream key in the parent
// process. Keys are scoped to a worker epoch and revoked on teardown.
export function createLlmProxy({
  resolveUpstream,
  log = () => {},
  maxBodyBytes = DEFAULT_MAX_BODY_BYTES,
} = {}) {
  const bodyLimit = normalizeMaxBodyBytes(maxBodyBytes)
  const keyByValue = new Map() // bearer key -> { sessionId, epoch }
  const sessionKeys = new Map() // sessionId -> Set<key>
  let server = null
  let port = 0
  let started = false
  let startPromise = null
  let closePromise = null
  let lifecycleGen = 0
  let cancelPendingStart = null

  function issueKey(sessionId, { epoch = null } = {}) {
    const key = randomBytes(32).toString('hex')
    const sid = String(sessionId)
    keyByValue.set(key, { sessionId: sid, epoch: epoch ?? null })
    if (!sessionKeys.has(sid)) sessionKeys.set(sid, new Set())
    sessionKeys.get(sid).add(key)
    return key
  }

  function revokeKey(sessionId, { epoch } = {}) {
    const sid = String(sessionId)
    const set = sessionKeys.get(sid)
    if (!set) return 0
    let removed = 0
    for (const key of [...set]) {
      const rec = keyByValue.get(key)
      if (epoch === undefined || epoch === null || !rec || rec.epoch === epoch) {
        keyByValue.delete(key)
        set.delete(key)
        removed += 1
      }
    }
    if (set.size === 0) sessionKeys.delete(sid)
    return removed
  }

  function authenticate(req) {
    const header = req.headers.authorization || ''
    const match = /^Bearer[ \t]+([A-Za-z0-9._-]+)[ \t]*$/i.exec(header)
    if (!match) return null
    const presented = match[1]
    if (!/^[0-9a-f]{64}$/.test(presented)) return null
    const presentedBuf = Buffer.from(presented, 'hex')
    for (const [key, record] of keyByValue) {
      const keyBuf = Buffer.from(key, 'hex')
      if (keyBuf.length === presentedBuf.length && timingSafeEqual(keyBuf, presentedBuf)) {
        return record
      }
    }
    return null
  }

  function buildUpstreamUrl(baseUrl, search) {
    let target
    try {
      target = new URL(baseUrl)
    } catch {
      return null
    }
    if (target.protocol !== 'http:' && target.protocol !== 'https:') return null
    const trimmedPath = target.pathname.replace(/\/+$/, '')
    target.pathname = trimmedPath.endsWith('/responses') ? trimmedPath : `${trimmedPath}/responses`
    if (search) {
      const extra = new URLSearchParams(search)
      for (const [key, value] of extra) {
        target.searchParams.append(key, value)
      }
    }
    target.hash = ''
    return target.toString()
  }

  async function handle(req, res) {
    let url
    try {
      url = new URL(req.url || '/', 'http://127.0.0.1')
    } catch {
      jsonError(res, 400, 'invalid request url')
      return
    }
    const route = ROUTE_RE.exec(url.pathname)
    if (!route) {
      jsonError(res, 404, 'not found')
      return
    }
    if (req.method !== 'POST') {
      res.writeHead(405, { allow: 'POST', 'content-type': 'application/json; charset=utf-8' })
      res.end(JSON.stringify({ error: { message: 'method not allowed' } }))
      return
    }

    const record = authenticate(req)
    if (!record) {
      jsonError(res, 401, 'invalid or expired proxy key')
      return
    }

    let providerId
    try {
      providerId = decodeURIComponent(route[1])
    } catch {
      jsonError(res, 400, 'invalid provider id')
      return
    }
    let upstream
    try {
      upstream = typeof resolveUpstream === 'function'
        ? await resolveUpstream(providerId, { sessionId: record.sessionId, epoch: record.epoch })
        : null
    } catch (err) {
      log(`pi-companion proxy: upstream resolution failed for ${providerId}: ${err?.message || err}`)
      jsonError(res, 502, 'upstream provider unavailable')
      return
    }
    const baseUrl = upstream?.baseUrl
    const apiKey = upstream?.apiKey
    const upstreamHeaders = upstream?.headers
      && typeof upstream.headers === 'object'
      && !Array.isArray(upstream.headers)
      ? upstream.headers
      : {}
    if (typeof baseUrl !== 'string' || !baseUrl) {
      jsonError(res, 502, 'upstream provider has no base url')
      return
    }
    const upstreamUrl = buildUpstreamUrl(baseUrl, url.search)
    if (!upstreamUrl) {
      jsonError(res, 502, 'upstream provider has invalid base url')
      return
    }

    const bodyRes = await readRequestBody(req, bodyLimit)
    if (bodyRes.status === 'too_large') {
      jsonError(res, 413, 'request body too large')
      return
    }
    if (bodyRes.status === 'aborted') {
      if (!res.writableEnded && !res.destroyed) jsonError(res, 499, 'client closed request')
      return
    }
    const requestBody = bodyRes.body
    if (!requestBody || requestBody.byteLength === 0) {
      jsonError(res, 400, 'empty request body')
      return
    }

    const controller = new AbortController()
    let settled = false
    const abortUpstream = () => {
      if (settled) return
      try { controller.abort() } catch {}
    }
    // The request body is already fully buffered, so req 'close' here only
    // fires after consumption and must not abort the upstream. A client
    // disconnect during the SSE response is caught by the res 'close' below.
    req.on('error', abortUpstream)
    req.on('close', () => {
      if (!res.writableFinished && req.complete === false) abortUpstream()
    })
    res.on('close', () => {
      if (!res.writableFinished) abortUpstream()
    })

    const reqHopByHop = connectionTokens(req.headers.connection)
    // Use a single case-insensitive Headers map so a child header (e.g.
    // "x-auth") and a provider header ("X-Auth") collapse to one value instead
    // of being concatenated by fetch into "child, parent".
    const forwardHeaders = new Headers()
    for (const [name, value] of Object.entries(req.headers)) {
      const lower = name.toLowerCase()
      if (lower === 'host' || lower === 'authorization' || lower === 'content-length'
        || lower === 'accept-encoding' || HOP_BY_HOP.has(lower) || reqHopByHop.has(lower)) {
        continue
      }
      if (value === undefined) continue
      if (Array.isArray(value)) forwardHeaders.set(lower, value.join(', '))
      else forwardHeaders.set(lower, value)
    }
    // Provider-defined headers never reach the child process; they are
    // resolved from the parent-held config and injected here at forward time.
    // They overwrite any same-name child header.
    for (const [name, value] of Object.entries(upstreamHeaders)) {
      const lower = name.toLowerCase()
      if (lower === 'host' || lower === 'content-length' || HOP_BY_HOP.has(lower)) continue
      if (value === undefined || value === null) continue
      if (Array.isArray(value)) forwardHeaders.set(lower, value.map(String).join(', '))
      else forwardHeaders.set(lower, String(value))
    }
    forwardHeaders.set('content-length', String(requestBody.byteLength))
    if (upstream.authHeader === true && apiKey) {
      // Pi's authHeader mode builds "Authorization: Bearer <apiKey>"; the
      // parent key always wins as the single authorization value.
      forwardHeaders.set('authorization', `Bearer ${apiKey}`)
    } else if (apiKey && !forwardHeaders.has('authorization')) {
      // A provider-supplied custom Authorization header is forwarded as the
      // sole value; never concatenate it with the Bearer reference.
      forwardHeaders.set('authorization', `Bearer ${apiKey}`)
    }

    let upstreamRes
    try {
      upstreamRes = await fetch(upstreamUrl, {
        method: 'POST',
        headers: forwardHeaders,
        body: requestBody,
        signal: controller.signal,
      })
    } catch (err) {
      if (controller.signal.aborted) {
        jsonError(res, 499, 'client closed request')
      } else {
        log(`pi-companion proxy: upstream request failed: ${err?.message || err}`)
        jsonError(res, 502, 'upstream request failed')
      }
      return
    }

    if (res.destroyed || res.writableEnded) {
      settled = true
      try { await upstreamRes.body?.cancel?.() } catch {}
      return
    }

    const resHopByHop = connectionTokens(upstreamRes.headers.get('connection'))
    const responseHeaders = {}
    upstreamRes.headers.forEach((value, name) => {
      const lower = name.toLowerCase()
      if (HOP_BY_HOP.has(lower) || resHopByHop.has(lower)
        || lower === 'content-encoding' || lower === 'content-length') {
        return
      }
      responseHeaders[name] = value
    })
    res.writeHead(upstreamRes.status, responseHeaders)

    if (!upstreamRes.body) {
      res.end()
      settled = true
      return
    }

    const nodeStream = Readable.fromWeb(upstreamRes.body)
    nodeStream.on('error', (err) => {
      log(`pi-companion proxy: upstream stream error: ${err?.message || err}`)
      abortUpstream()
      try { res.destroy() } catch {}
    })
    res.on('close', () => {
      if (!res.writableFinished) {
        abortUpstream()
        try { nodeStream.destroy() } catch {}
      }
    })
    nodeStream.pipe(res)
    nodeStream.on('end', () => { settled = true })
    nodeStream.on('close', () => { settled = true })
  }

  function start() {
    if (startPromise) return startPromise
    if (started && server && !closePromise) return Promise.resolve({ port, address: `127.0.0.1:${port}` })
    const myGen = ++lifecycleGen
    const waitClose = closePromise
    let pending = null
    pending = (async () => {
      if (waitClose) await waitClose
      if (myGen !== lifecycleGen) throw new Error('llm_proxy_closed')
      return await new Promise((resolveStart, rejectStart) => {
        const srv = http.createServer((req, res) => {
          handle(req, res).catch((err) => {
            log(`pi-companion proxy: handler error: ${err?.stack || err}`)
            jsonError(res, 500, 'proxy internal error')
          })
        })
        server = srv
        let settled = false
        const fail = (err) => {
          if (settled) return
          settled = true
          if (cancelPendingStart === cancel) cancelPendingStart = null
          if (startPromise === pending) startPromise = null
          const ownsServer = server === srv
          if (ownsServer) {
            server = null
            started = false
            port = 0
            try { srv.close() } catch {}
            try { srv.closeAllConnections?.() } catch {}
          }
          rejectStart(err)
        }
        const cancel = (err) => fail(err)
        cancelPendingStart = cancel
        srv.on('error', (err) => {
          log(`pi-companion proxy: server error: ${err?.message || err}`)
          if (!settled) fail(err)
        })
        srv.listen(0, '127.0.0.1', () => {
          if (settled || myGen !== lifecycleGen) {
            if (server === srv) {
              server = null
              started = false
              port = 0
            }
            try { srv.close() } catch {}
            try { srv.closeAllConnections?.() } catch {}
            if (!settled) fail(new Error('llm_proxy_closed'))
            return
          }
          settled = true
          started = true
          port = srv.address()?.port || 0
          if (cancelPendingStart === cancel) cancelPendingStart = null
          if (startPromise === pending) startPromise = null
          resolveStart({ port, address: `127.0.0.1:${port}` })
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
    started = false
    port = 0
    keyByValue.clear()
    sessionKeys.clear()
    if (abortStart) abortStart(new Error('llm_proxy_closed'))
    if (closePromise) return closePromise
    if (!active) return Promise.resolve()
    const closing = new Promise((resolveClose) => {
      let finished = false
      const done = () => {
        if (finished) return
        finished = true
        if (closePromise === closing) closePromise = null
        resolveClose()
      }
      try {
        active.close(done)
      } catch {
        done()
      }
      // Keep-alive sockets can outlive server.close()'s callback; force them
      // shut so teardown never hangs on an idle connection.
      try { active.closeAllConnections?.() } catch {}
    })
    closePromise = closing
    return closing
  }

  function baseUrlFor(providerId) {
    if (!port) throw new Error('llm proxy is not started')
    return `http://127.0.0.1:${port}/p/${encodeURIComponent(providerId)}/v1`
  }

  return { start, close, issueKey, revokeKey, baseUrlFor, get port() { return port } }
}
