import { spawn } from 'node:child_process'
import { StringDecoder } from 'node:string_decoder'
import { EventEmitter } from 'node:events'
import { randomUUID } from 'node:crypto'

const DEFAULT_REQUEST_TIMEOUT_MS = 30_000
const STDERR_RING_MAX_BYTES = 64 * 1024

export class PiRpcError extends Error {
  constructor(message, code, data) {
    super(message)
    this.name = 'PiRpcError'
    if (code !== undefined) this.code = code
    if (data !== undefined) this.data = data
  }
}

// LF-only JSONL framing. Deliberately does NOT use readline: Node's readline
// splits on U+2028/U+2029 as well, which are legal inside JSON strings.
export class JsonlDecoder {
  constructor(encoding = 'utf8') {
    this.decoder = new StringDecoder(encoding)
    this.buffer = ''
  }

  push(chunk) {
    if (chunk === null || chunk === undefined) return []
    const bytes = Buffer.isBuffer(chunk)
      ? chunk
      : typeof chunk === 'string'
        ? Buffer.from(chunk, 'utf8')
        : Buffer.from(chunk)
    this.buffer += this.decoder.write(bytes)
    return this._extractLines()
  }

  end() {
    let tail = ''
    try {
      tail = this.decoder.end()
    } catch {
      tail = ''
    }
    if (tail) this.buffer += tail
    const lines = this._extractLines()
    if (this.buffer.length > 0) {
      const line = this.buffer.endsWith('\r') ? this.buffer.slice(0, -1) : this.buffer
      this.buffer = ''
      if (line.length > 0) lines.push(line)
    }
    return lines
  }

  _extractLines() {
    const lines = []
    let index
    while ((index = this.buffer.indexOf('\n')) >= 0) {
      let line = this.buffer.slice(0, index)
      this.buffer = this.buffer.slice(index + 1)
      if (line.endsWith('\r')) line = line.slice(0, -1)
      lines.push(line)
    }
    return lines
  }
}

export function createPiRpcClient(options = {}) {
  return new PiRpcClient(options)
}

class PiRpcClient extends EventEmitter {
  constructor({
    spawnSpec,
    spawnFn,
    onEvent,
    onUiRequest,
    onExit,
    requestTimeoutMs = DEFAULT_REQUEST_TIMEOUT_MS,
    log,
  } = {}) {
    super()
    this.spawnSpec = spawnSpec ?? null
    this.spawnFn = typeof spawnFn === 'function' ? spawnFn : null
    this.onEvent = typeof onEvent === 'function' ? onEvent : null
    this.onUiRequest = typeof onUiRequest === 'function' ? onUiRequest : null
    this.onExit = typeof onExit === 'function' ? onExit : null
    this.requestTimeoutMs = requestTimeoutMs
    this.log = normalizeLogger(log)

    this.child = null
    this.decoder = new JsonlDecoder('utf8')
    this.pending = new Map()
    this.seq = 0

    this.alive = false
    this.running = false
    this.compacting = false
    this.sessionFile = null
    this.state = null
    this.exitCode = null
    this.exitSignal = null

    this.exitHandled = false
    this.stopRequested = false
    this.started = false
    this.detached = false

    this._startPromise = null
    this._spawning = null
    this._stopPromise = null
    this._exitResolve = null
    this._exitPromise = new Promise((resolve) => {
      this._exitResolve = resolve
    })

    this._settle = null
    this._writeChain = Promise.resolve()

    this._stderrChunks = []
    this._stderrBytes = 0
  }

  get pid() {
    return this.child?.pid ?? null
  }

  get stderrTail() {
    return Buffer.concat(this._stderrChunks).toString('utf8')
  }

  async start() {
    if (this._startPromise) return this._startPromise
    this._startPromise = this._start()
    return this._startPromise
  }

  async _start() {
    if (this.stopRequested || this.exitHandled) {
      throw new PiRpcError('Pi RPC client is closed', 'closed')
    }
    let child
    let useProcessGroup = false
    const spawnPhase = (async () => {
      if (this.spawnFn) {
        child = await this.spawnFn(this.spawnSpec ?? {})
      } else {
        const spec = this.spawnSpec ?? {}
        const command = spec.command
        if (!command) throw new PiRpcError('spawnSpec.command is required', 'invalid_spawn_spec')
        const args = Array.isArray(spec.args) ? spec.args : []
        const { command: _c, args: _a, cwd, env, detached, stdio, ...rest } = spec
        useProcessGroup = process.platform !== 'win32' && detached !== false
        child = spawn(command, args, {
          cwd,
          // An explicit spec.env is authoritative (the sandbox builder supplies
          // a cleaned allowlist); merging process.env would leak secrets back in.
          // Only fall back to the parent environment when none was provided.
          env: env !== undefined ? env : process.env,
          stdio: stdio ?? ['pipe', 'pipe', 'pipe'],
          detached: useProcessGroup,
          ...rest,
        })
      }
      if (!child || typeof child !== 'object') {
        throw new PiRpcError('spawnFn did not return a child process', 'invalid_spawn')
      }
      this.child = child
      this.detached = child.detached === true || useProcessGroup
      this._attachChild(child)
    })()
    this._spawning = spawnPhase
    try {
      await spawnPhase
    } finally {
      if (this._spawning === spawnPhase) this._spawning = null
    }

    const cleanupGraceMs =
      typeof this.requestTimeoutMs === 'number' && Number.isFinite(this.requestTimeoutMs) && this.requestTimeoutMs > 0
        ? Math.min(3000, this.requestTimeoutMs)
        : 3000

    if (this.stopRequested || this.exitHandled) {
      await this.stop(cleanupGraceMs).catch(() => {})
      throw new PiRpcError('Pi RPC client is closed', 'closed')
    }

    this.alive = true

    try {
      const state = await this.command('get_state', {}, { timeoutMs: this.requestTimeoutMs })
      if (this.stopRequested || this.exitHandled) {
        await this.stop(cleanupGraceMs).catch(() => {})
        throw new PiRpcError('Pi RPC client is closed', 'closed')
      }
      this.state = state ?? null
      if (state && typeof state === 'object' && state.sessionFile) {
        this.sessionFile = state.sessionFile
      }
      return state
    } catch (err) {
      if (!this.exitHandled) {
        await this.stop(cleanupGraceMs).catch(() => {})
      }
      throw err
    }
  }

  _attachChild(child) {
    if (child.stdout && typeof child.stdout.on === 'function') {
      child.stdout.on('data', (chunk) => this._onStdoutChunk(chunk))
      child.stdout.on('error', (err) => this.log.warn?.('pi rpc stdout error', err))
    }
    if (child.stderr && typeof child.stderr.on === 'function') {
      child.stderr.on('data', (chunk) => this._onStderrChunk(chunk))
      child.stderr.on('error', (err) => this.log.warn?.('pi rpc stderr error', err))
    }
    // A persistent error listener on stdin is required: an EPIPE emitted
    // outside an active write (e.g. after the worker dies) would otherwise be
    // an uncaught EventEmitter 'error' event and crash the service.
    if (child.stdin && typeof child.stdin.on === 'function') {
      child.stdin.on('error', (err) => this.log.warn?.('pi rpc stdin error', err))
    }
    if (typeof child.on === 'function') {
      child.on('exit', (code, signal) => this._handleExit(code, signal))
      child.on('error', (err) => this._handleSpawnError(err))
    }
  }

  _onStdoutChunk(chunk) {
    let lines
    try {
      lines = this.decoder.push(chunk)
    } catch (err) {
      this.log.error?.('pi rpc decoder failure', err)
      return
    }
    for (const line of lines) this._dispatchLine(line)
  }

  _onStderrChunk(chunk) {
    const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(String(chunk))
    this._stderrChunks.push(buf)
    this._stderrBytes += buf.length
    while (this._stderrBytes > STDERR_RING_MAX_BYTES && this._stderrChunks.length > 1) {
      const removed = this._stderrChunks.shift()
      this._stderrBytes -= removed.length
    }
  }

  _dispatchLine(line) {
    if (line === undefined || line === null || line.length === 0) return
    let message
    try {
      message = JSON.parse(line)
    } catch {
      this.log.warn?.('pi rpc non-JSON stdout line ignored')
      return
    }
    if (!message || typeof message !== 'object') return
    this._handleMessage(message)
  }

  _handleMessage(message) {
    if (message.type === 'response') {
      this._handleResponse(message)
      return
    }
    if (message.type === 'extension_ui_request') {
      this.emit('ui_request', message)
      this.onUiRequest?.(message)
      return
    }

    switch (message.type) {
      case 'agent_start':
        this.running = true
        this._armSettle()
        break
      case 'agent_end':
        // Intentionally does NOT clear running: retries/compaction/follow-ups
        // can still follow. Only agent_settled ends the busy episode.
        break
      case 'agent_settled':
        this.running = false
        this.compacting = false
        this._resolveSettle()
        break
      case 'compaction_start':
        this.compacting = true
        break
      case 'compaction_end':
        this.compacting = false
        break
      default:
        break
    }

    if (message.type === 'get_state' && message.data) {
      this.state = message.data
      if (message.data.sessionFile) this.sessionFile = message.data.sessionFile
    }

    this.emit(message.type, message)
    this.emit('event', message.type, message)
    this.onEvent?.(message.type, message)
  }

  _handleResponse(message) {
    const id = message.id !== undefined && message.id !== null ? String(message.id) : null
    const pending = id !== null ? this.pending.get(id) : undefined
    if (!pending) {
      this.emit('response', message)
      return
    }
    this.pending.delete(id)
    clearTimeout(pending.timer)
    if (pending.signal && pending.onAbort) {
      pending.signal.removeEventListener('abort', pending.onAbort)
    }
    if (message.success) {
      if (message.data && typeof message.data === 'object' && message.data.sessionFile) {
        this.sessionFile = message.data.sessionFile
      }
      // Pi emits the prompt response at preflight, which can precede agent_start.
      // Arm the settle barrier now so waitSettled() called right after prompt()
      // cannot observe the idle window and resolve early.
      this._armForRunCommand(pending.type, message.data)
      pending.resolve(message.data)
    } else {
      const errorMessage =
        (message.error && (message.error.message || message.error)) ||
        `Pi command ${message.command ?? ''} failed`
      const error = new PiRpcError(
        String(errorMessage),
        message.error && typeof message.error === 'object' ? message.error.code : 'command_failed',
        message.error && typeof message.error === 'object' ? message.error.data : undefined,
      )
      pending.reject(error)
    }
  }

  command(type, payload = {}, opts = {}) {
    if (this.exitHandled) {
      return Promise.reject(new PiRpcError('Pi RPC client is closed', 'closed'))
    }
    const id = opts.id ?? `rpc-${this.seq + 1}-${randomUUID()}`
    this.seq += 1
    const record = { id, type, ...(payload ?? {}) }

    const timeoutMs = opts.timeoutMs === undefined ? this.requestTimeoutMs : opts.timeoutMs
    const signal = opts.signal
    if (signal && signal.aborted) {
      return Promise.reject(signal.reason instanceof Error ? signal.reason : new PiRpcError('aborted', 'aborted'))
    }

    return new Promise((resolve, reject) => {
      let timer = null
      const onAbort = () => {
        if (timer) clearTimeout(timer)
        this.pending.delete(id)
        reject(signal?.reason instanceof Error ? signal.reason : new PiRpcError('request aborted', 'aborted'))
      }
      if (typeof timeoutMs === 'number' && Number.isFinite(timeoutMs) && timeoutMs > 0) {
        timer = setTimeout(() => {
          this.pending.delete(id)
          if (signal && onAbort) signal.removeEventListener('abort', onAbort)
          reject(new PiRpcError(`Pi command ${type} timed out after ${timeoutMs}ms`, 'timeout'))
        }, Math.min(2_147_483_647, Math.max(1, Math.floor(timeoutMs))))
      }
      if (signal) signal.addEventListener('abort', onAbort, { once: true })

      this.pending.set(id, { type, resolve, reject, timer, signal, onAbort })

      this.writeLine(record).then((written) => {
        if (!written) {
          if (timer) clearTimeout(timer)
          if (signal) signal.removeEventListener('abort', onAbort)
          this.pending.delete(id)
          reject(new PiRpcError('Pi stdin is not writable', 'write_failed'))
        }
      })
    })
  }

  writeLine(record) {
    const text = `${JSON.stringify(record)}\n`
    const write = this._writeChain.then(() => this._writeText(text))
    this._writeChain = write.catch(() => {})
    return write
  }

  _writeText(text) {
    const stdin = this.child?.stdin
    if (!stdin || typeof stdin.write !== 'function' || stdin.destroyed || stdin.writableEnded || this.exitHandled) {
      return Promise.resolve(false)
    }
    return new Promise((resolve) => {
      let settled = false
      const finish = (ok) => {
        if (settled) return
        settled = true
        stdin.removeListener?.('drain', onDrain)
        stdin.removeListener?.('error', onError)
        stdin.removeListener?.('close', onClose)
        this.removeListener('exit', onClose)
        resolve(ok)
      }
      const onDrain = () => finish(true)
      const onError = () => finish(false)
      const onClose = () => finish(false)
      try {
        const needsDrain = stdin.write(text, (err) => {
          if (err) {
            this.log.warn?.('pi rpc stdin write error', err)
            finish(false)
          }
        })
        if (needsDrain === false) {
          if (stdin.destroyed || stdin.writableEnded || this.exitHandled) {
            finish(false)
          } else {
            stdin.once('drain', onDrain)
            stdin.once('error', onError)
            stdin.once('close', onClose)
            this.once('exit', onClose)
          }
        } else {
          finish(true)
        }
      } catch (err) {
        this.log.warn?.('pi rpc stdin write threw', err)
        finish(false)
      }
    })
  }

  prompt(message, options = {}) {
    const { images, streamingBehavior, ...rest } = options ?? {}
    const payload = { message }
    if (images !== undefined) payload.images = images
    if (streamingBehavior !== undefined) payload.streamingBehavior = streamingBehavior
    return this.command('prompt', payload, rest)
  }

  steer(message, images) {
    const payload = { message }
    if (images !== undefined) payload.images = images
    return this.command('steer', payload)
  }

  followUp(message, images) {
    const payload = { message }
    if (images !== undefined) payload.images = images
    return this.command('follow_up', payload)
  }

  abort() {
    return this.command('abort', {})
  }

  setModel(provider, modelId) {
    return this.command('set_model', { provider, modelId })
  }

  setThinkingLevel(level) {
    return this.command('set_thinking_level', { level })
  }

  compact(customInstructions) {
    return this.command('compact', customInstructions ? { customInstructions } : {})
  }

  getState(opts) {
    return this.command('get_state', {}, opts)
  }

  setSessionName(name) {
    return this.command('set_session_name', { name })
  }

  respondUi(id, payload = {}) {
    const record = { type: 'extension_ui_response', id, ...payload }
    return this.writeLine(record)
  }

  waitSettled(timeoutMs) {
    // _settle exists from agent_start (or is pre-armed by an accepted
    // prompt/steer/follow_up response) until agent_settled resolves it.
    // When there is no barrier at all the client is genuinely idle.
    const deferred = this._settle
    if (!deferred) return Promise.resolve(this.state)
    if (timeoutMs === undefined || timeoutMs === null || timeoutMs <= 0) {
      return deferred.promise
    }
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        reject(new PiRpcError(`waitSettled timed out after ${timeoutMs}ms`, 'timeout'))
      }, timeoutMs)
      deferred.promise.then(
        (value) => {
          clearTimeout(timer)
          resolve(value)
        },
        (err) => {
          clearTimeout(timer)
          reject(err)
        },
      )
    })
  }

  _armForRunCommand(type, data) {
    if (type !== 'prompt' && type !== 'steer' && type !== 'follow_up') return
    // "handled" means an extension/input handler consumed the message and no
    // agent run is started. started/queued both lead to a later agent_settled.
    if (data && typeof data === 'object' && data.disposition === 'handled') return
    this._armSettle()
  }

  _armSettle() {
    if (!this._settle) {
      this._settle = createDeferred()
      // Attach a rejection handler immediately. A crashed worker rejects the
      // barrier even when no caller ever invoked waitSettled(); without this
      // handler Node reports an unhandled rejection and terminates the whole
      // service process. waitSettled() still observes the same rejection.
      this._settle.promise.catch(() => {})
    }
  }

  _resolveSettle() {
    const deferred = this._settle
    this._settle = null
    if (deferred) deferred.resolve(this.state)
  }

  _rejectSettle(error) {
    const deferred = this._settle
    this._settle = null
    if (deferred) deferred.reject(error)
  }

  _handleSpawnError(err) {
    this.log.error?.('pi rpc spawn error', err)
    if (!this.exitHandled) this._handleExit(null, null, err)
  }

  _handleExit(code, signal, spawnError) {
    if (this.exitHandled) return
    this.exitHandled = true

    // Flush any unterminated trailing JSONL line emitted right before exit so
    // final responses and events are delivered before teardown rejects pending
    // requests. exitHandled is already true so re-entrant listeners cannot
    // enqueue new commands on the exiting process.
    let trailing = []
    try {
      trailing = this.decoder.end()
    } catch {
      // ignore flush errors during teardown
    }
    for (const line of trailing) {
      try {
        this._dispatchLine(line)
      } catch (err) {
        this.log.warn?.('pi rpc trailing stdout dispatch failed', err)
      }
    }

    this.alive = false
    this.running = false
    this.compacting = false
    this.exitCode = code ?? null
    this.exitSignal = signal ?? null

    const failure = !this.stopRequested
    const error =
      spawnError instanceof Error
        ? spawnError
        : new PiRpcError(`Pi RPC process exited (code=${code}, signal=${signal})`, 'process_exited')

    // On an unexpected exit the direct worker is already dead, but descendants
    // it spawned remain in its detached process group. Reap the whole group so
    // a crash cannot orphan long-lived shell/tool processes. Graceful
    // stop() owns its own TERM->KILL escalation and must not be preempted.
    if (failure) this._reapCrashedGroup()

    for (const [id, pending] of this.pending) {
      clearTimeout(pending.timer)
      if (pending.signal && pending.onAbort) {
        pending.signal.removeEventListener('abort', pending.onAbort)
      }
      pending.reject(error)
      this.pending.delete(id)
    }
    this.pending.clear()
    if (failure) this._rejectSettle(error)
    else this._resolveSettle()

    this._exitResolve?.({ code, signal })
    const info = { code: code ?? null, signal: signal ?? null, failure, error: failure ? error : null }
    this.emit('exit', info)
    this.onExit?.(info)
  }

  async stop(graceMs = 3000) {
    if (this._stopPromise) return this._stopPromise
    this.stopRequested = true
    this._stopPromise = this._stopSequence(graceMs)
    return this._stopPromise
  }

  async _stopSequence(graceMs) {
    if (this._spawning) {
      await this._spawning.catch(() => {})
    }
    if (!this.child) {
      this.alive = false
      this.running = false
      this.compacting = false
      if (!this.exitHandled) {
        this.exitHandled = true
        this._resolveSettle()
        this._exitResolve?.({ code: null, signal: null })
      }
      return
    }

    try {
      this.child?.stdin?.end?.()
    } catch (err) {
      this.log.warn?.('pi rpc stdin end failed', err)
    }

    // Phase 1: give the worker a graceful window to drain and exit on EOF.
    if (await this._waitForExit(graceMs)) {
      // The leader may exit immediately on EOF while descendants it spawned
      // keep living in the detached process group (-pid). Reap that residue.
      await this._reapResidualGroup(graceMs)
      return
    }

    // Phase 2: terminate the whole process group (worker + descendants) and
    // confirm the exit event before escalating.
    this._signalGroup('SIGTERM')
    if (await this._waitForExit(graceMs)) {
      // Same rationale as Phase 1: leader gone does not imply the group is.
      await this._reapResidualGroup(graceMs)
      return
    }

    // Phase 3: force-kill the group and wait once more for reaping.
    this._signalGroup('SIGKILL')
    await this._waitForExit(graceMs)
    await this._reapResidualGroup(graceMs, { killOnly: true })

    if (!this.exitHandled) {
      // Best effort: the group signal was delivered but no exit was observed
      // (e.g. the process is uninterruptible or the pid namespace vanished).
      // Record it so operators can investigate instead of assuming cleanup.
      this.log.error?.('pi rpc worker still tracked after SIGKILL grace period', {
        pid: this.child?.pid ?? null,
        exitCode: this.exitCode,
        exitSignal: this.exitSignal,
      })
    }
  }

  _waitForExit(timeoutMs) {
    if (this.exitHandled) return Promise.resolve(true)
    let timer
    const timeout = new Promise((resolve) => {
      timer = setTimeout(() => resolve(false), Math.max(1, timeoutMs))
    })
    return Promise.race([this._exitPromise.then(() => true), timeout]).finally(() => clearTimeout(timer))
  }

  _signalGroup(signal) {
    const pid = this.child?.pid
    if (this.detached && typeof pid === 'number' && pid > 0) {
      try {
        process.kill(-pid, signal)
        return
      } catch (err) {
        if (err && err.code !== 'ESRCH') this.log.warn?.(`process group ${signal} failed`, err)
      }
    }
    try {
      this.child?.kill?.(signal)
    } catch (err) {
      this.log.warn?.(`child ${signal} failed`, err)
    }
  }

  // True when the detached process group -pid still contains any process.
  // signal 0 performs existence checks without delivering a signal.
  _groupExists(pid) {
    try {
      process.kill(-pid, 0)
      return true
    } catch (err) {
      if (err && err.code === 'ESRCH') return false
      // EPERM or an unknown error: assume the group may still be alive so the
      // escalation path still attempts delivery.
      return true
    }
  }

  _waitForGroupGone(pid, timeoutMs) {
    const deadline = Date.now() + Math.max(1, timeoutMs)
    return new Promise((resolve) => {
      const check = () => {
        if (!this._groupExists(pid)) {
          resolve(true)
          return
        }
        if (Date.now() >= deadline) {
          resolve(false)
          return
        }
        setTimeout(check, 20)
      }
      check()
    })
  }

  // Clean up descendants left in the leader's detached group after the leader
  // itself has already exited. Mock/non-detached children have no real group
  // and are left untouched (their own kill() path is handled elsewhere).
  async _reapResidualGroup(graceMs, { killOnly = false } = {}) {
    const pid = this.child?.pid
    if (!this.detached || typeof pid !== 'number' || pid <= 0) return
    if (!this._groupExists(pid)) return

    if (!killOnly) {
      this._signalGroup('SIGTERM')
      // Descendants that die promptly on TERM are reaped within a short window;
      // cap the wait so a graceful stop cannot stall on a stubborn group.
      const termWindow = Math.max(50, Math.min(Number.isFinite(graceMs) ? graceMs : 3000, 500))
      if (await this._waitForGroupGone(pid, termWindow)) return
    }

    this._signalGroup('SIGKILL')
    await this._waitForGroupGone(pid, Math.max(50, Number.isFinite(graceMs) ? graceMs : 3000))
  }

  _reapCrashedGroup() {
    // Immediate hard reaping for a worker that died on its own. The group kill
    // reaches every descendant still sharing the worker's session/group; a
    // descendant that called setsid() into its own group is outside this reach
    // and must be tracked by the runtime that spawned it.
    const pid = this.child?.pid
    if (this.detached && typeof pid === 'number' && pid > 0) {
      try {
        process.kill(-pid, 'SIGKILL')
      } catch (err) {
        if (err && err.code !== 'ESRCH') {
          this.log.warn?.('crashed worker process group SIGKILL failed', err)
        }
      }
      return
    }
    try {
      this.child?.kill?.('SIGKILL')
    } catch {
      // child already gone
    }
  }
}

function createDeferred() {
  let resolve
  let reject
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function normalizeLogger(log) {
  if (!log) return {}
  if (typeof log === 'function') return { debug: log, info: log, warn: log, error: log }
  return log
}

export default createPiRpcClient
