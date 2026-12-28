import net from 'node:net'
import { readFileSync, unlinkSync } from 'node:fs'

const DEFAULT_TIMEOUT_MS = 5_000
const TOOLS_TIMEOUT_MS = 15_000

// Generic credential name fragments. Deployments can additionally list any
// variable names via PERSONA_PI_BLOCKED_ENV (comma separated); names there are
// removed even when they do not match the generic pattern.
const SENSITIVE_NAME_PATTERN = /(KEY|TOKEN|SECRET|PASSWORD|CREDENTIAL)/i
const BLOCKED_ENV_LIST_VAR = 'PERSONA_PI_BLOCKED_ENV'
const ALLOWED_ENV_LIST_VAR = 'PERSONA_PI_ALLOWED_ENV'

const READONLY_DENY = new Set(['bash', 'powershell', 'write', 'edit'])
const READONLY_ALLOW = new Set([
  'read',
  'grep',
  'find',
  'ls',
  'glob',
  'view',
  'cat',
  'head',
  'tail',
  'pwd',
  'rg',
  // Non-mutating interaction primitive; still subject to bridge.authorize.
  'ask_user',
])

class LfDecoder {
  constructor() {
    this.decoder = new TextDecoder('utf-8')
    this.buffer = ''
  }

  push(chunk) {
    this.buffer += this.decoder.decode(chunk, { stream: true })
    const lines = []
    let index
    while ((index = this.buffer.indexOf('\n')) >= 0) {
      let line = this.buffer.slice(0, index)
      this.buffer = this.buffer.slice(index + 1)
      if (line.endsWith('\r')) line = line.slice(0, -1)
      if (line.length > 0) lines.push(line)
    }
    return lines
  }

  end() {
    this.buffer += this.decoder.decode()
    const lines = []
    let index
    while ((index = this.buffer.indexOf('\n')) >= 0) {
      let line = this.buffer.slice(0, index)
      this.buffer = this.buffer.slice(index + 1)
      if (line.endsWith('\r')) line = line.slice(0, -1)
      if (line.length > 0) lines.push(line)
    }
    let tail = this.buffer
    this.buffer = ''
    if (tail.endsWith('\r')) tail = tail.slice(0, -1)
    if (tail.length > 0) lines.push(tail)
    return lines
  }
}

function isPlainObject(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function envList(env, name) {
  const values = []
  const configured = env?.[name]
  if (typeof configured === 'string') {
    for (const entry of configured.split(',')) {
      const value = entry.trim()
      if (value) values.push(value)
    }
  }
  return values
}

export function blockedEnvNames(env) {
  const names = new Set()
  const allowed = new Set(envList(env, ALLOWED_ENV_LIST_VAR))
  for (const name of envList(env, BLOCKED_ENV_LIST_VAR)) {
    if (!allowed.has(name)) names.add(name)
  }
  // Generic sweep: any inherited variable whose name looks like a credential
  // is scrubbed before Pi spawns shell tool subprocesses. Provider variables
  // explicitly allowlisted for direct (non-proxy) mode remain readable by Pi.
  if (env && typeof env === 'object') {
    for (const key of Object.keys(env)) {
      if (SENSITIVE_NAME_PATTERN.test(key) && !allowed.has(key)) names.add(key)
    }
  }
  return [...names]
}

// Pi 1.6.0 calculateCost dereferences model.cost.tiers; custom providers that
// omit cost must be normalized before registerProvider stores them in memory.
function withNormalizedModelCosts(providerConfig) {
  if (!Array.isArray(providerConfig.models)) return providerConfig
  return {
    ...providerConfig,
    models: providerConfig.models.map((model) => {
      if (!isPlainObject(model)) return model
      return {
        ...model,
        cost: {
          input: 0,
          output: 0,
          cacheRead: 0,
          cacheWrite: 0,
          ...(isPlainObject(model.cost) ? model.cost : {}),
        },
      }
    }),
  }
}

function lookupRef(root, ref, definitions) {
  if (ref.startsWith('#/')) {
    const path = ref.slice(2).split('/').map((part) => part.replace(/~1/g, '/').replace(/~0/g, '~'))
    let current = root
    for (const part of path) {
      if (current === undefined || current === null) return undefined
      current = current[part]
    }
    return current
  }
  return definitions[ref]
}

// Produce a provider/TypeBox-safe plain JSON schema: top-level object, no
// $schema, and every local #/$defs or #/definitions $ref inlined.
export function sanitizeJsonSchema(schema) {
  const root = isPlainObject(schema) ? schema : {}
  const definitions = {
    ...(isPlainObject(root.$defs) ? root.$defs : {}),
    ...(isPlainObject(root.definitions) ? root.definitions : {}),
  }

  const resolve = (node, stack) => {
    if (Array.isArray(node)) return node.map((item) => resolve(item, stack))
    if (!isPlainObject(node)) return node

    if (typeof node.$ref === 'string' && node.$ref.startsWith('#')) {
      const ref = node.$ref
      if (stack.has(ref)) return {}
      const target = lookupRef(root, ref, definitions)
      const nextStack = new Set(stack)
      nextStack.add(ref)
      const resolved = resolve(target, nextStack)
      const siblings = { ...node }
      delete siblings.$ref
      return resolve({ ...(isPlainObject(resolved) ? resolved : {}), ...siblings }, stack)
    }

    const out = {}
    for (const [key, value] of Object.entries(node)) {
      if (key === '$schema') continue
      if (key === '$defs' || key === 'definitions') continue
      out[key] = resolve(value, stack)
    }
    return out
  }

  const result = resolve(root, new Set())
  if (!isPlainObject(result)) return { type: 'object', properties: {} }
  result.type = 'object'
  return result
}

function answerText(answer) {
  if (typeof answer === 'string') return answer
  if (isPlainObject(answer)) return answer.answer ?? answer.value ?? ''
  return answer === undefined || answer === null ? '' : String(answer)
}

function confirmAnswer(answer) {
  if (answer === true) return true
  if (answer === false) return false
  if (isPlainObject(answer)) {
    // Any explicit false verdict wins over every truthy marker, including
    // { allow: false, ok: true } or { allow: true, confirmed: false }.
    if (
      answer.allow === false ||
      answer.confirmed === false ||
      answer.approved === false ||
      answer.allowed === false
    ) {
      return false
    }
    // Official Pi permission verdict is { allow: true | false }; check it first.
    if (typeof answer.allow === 'boolean') return answer.allow
    if (typeof answer.confirmed === 'boolean') return answer.confirmed
    if (typeof answer.approved === 'boolean') return answer.approved
    if (typeof answer.allowed === 'boolean') return answer.allowed
    if (typeof answer.value === 'boolean') return answer.value
    if (typeof answer.value === 'string') return /^(y|yes|true|allow|approve|ok)\b/i.test(answer.value.trim())
    if (typeof answer.answer === 'string') return /^(y|yes|true|allow|approve|ok)\b/i.test(answer.answer.trim())
  }
  if (typeof answer === 'string') return /^(y|yes|true|allow|approve|ok)\b/i.test(answer.trim())
  return false
}

// Official ask options are { label, description } objects. Accept bare strings
// (and legacy { value } entries) and normalize everything to that shape before
// sending to the bridge so the phone/upstream renderer gets a stable contract.
function normalizeOptions(options) {
  if (!Array.isArray(options)) return undefined
  return options.map((opt) => {
    if (typeof opt === 'string') return { label: opt, description: '' }
    if (isPlainObject(opt)) {
      return {
        label: opt.label ?? opt.value ?? String(opt),
        description: typeof opt.description === 'string' ? opt.description : '',
      }
    }
    return { label: String(opt), description: '' }
  })
}

// Official mcp.tools ask payload uses questions: [{ question, header?, options?, multi_select? }].
// Accept both that array and the legacy single `question` string.
function normalizeQuestions(params) {
  const raw = Array.isArray(params?.questions) ? params.questions : null
  if (raw && raw.length > 0) {
    return raw
      .map((entry) => {
        if (typeof entry === 'string') return { question: entry }
        if (!isPlainObject(entry)) return entry
        const normalized = { ...entry }
        const options = normalizeOptions(normalized.options)
        if (options !== undefined) normalized.options = options
        return normalized
      })
      .filter((entry) => isPlainObject(entry) && typeof entry.question === 'string' && entry.question.length > 0)
  }
  if (typeof params?.question === 'string' && params.question.length > 0) {
    const single = { question: params.question }
    const options = normalizeOptions(params.options)
    if (options !== undefined) single.options = options
    return [single]
  }
  return []
}

function answerForQuestion(answer, question, totalQuestions = 1) {
  if (answer === null || answer === undefined) return ''

  // Multi-question asks accept ONLY a plain-object answers map with an exact
  // own-property key for this question. Array answers, scalars and missing
  // keys are unanswered: the first answer must never be copied onto later
  // questions.
  if (totalQuestions > 1) {
    if (
      isPlainObject(answer) &&
      isPlainObject(answer.answers) &&
      Object.prototype.hasOwnProperty.call(answer.answers, question)
    ) {
      return answerText(answer.answers[question])
    }
    return ''
  }

  if (typeof answer === 'string') return answer
  if (isPlainObject(answer)) {
    if (isPlainObject(answer.answers)) {
      if (Object.prototype.hasOwnProperty.call(answer.answers, question)) {
        return answerText(answer.answers[question])
      }
      // Strict per-question matching: a missing key must never inherit another
      // question's answer. The only legacy tolerance is a single-question ask
      // whose answers map contains exactly one key.
      if (totalQuestions === 1 && Object.keys(answer.answers).length === 1) {
        return answerText(Object.values(answer.answers)[0])
      }
      return ''
    }
    if (Array.isArray(answer.answers) && answer.answers.length > 0) {
      return answerText(answer.answers[0])
    }
    if (answer.answer !== undefined) return answerText(answer.answer)
    if (answer.value !== undefined) return answerText(answer.value)
    return answerText(answer)
  }
  return String(answer)
}

function formatAskAnswer(answer, questions) {
  const totalQuestions = questions.length
  if (totalQuestions <= 1) {
    return answerForQuestion(answer, questions[0]?.question ?? '', totalQuestions)
  }
  return questions
    .map((q) => `${q.question}\n${answerForQuestion(answer, q.question, totalQuestions)}`)
    .join('\n\n')
}

export default function personaBridge(pi, options = {}) {
  if (!pi || typeof pi.on !== 'function' || typeof pi.registerTool !== 'function') {
    throw new Error('personaBridge requires the Pi extension API')
  }

  // Tests inject options.env; production uses the real process environment.
  const usingRealEnv = options.env === undefined
  const env = options.env ?? (typeof process !== 'undefined' ? process.env : {})

  function registerBootstrapProviders(providers) {
    if (!isPlainObject(providers) || typeof pi.registerProvider !== 'function') return
    for (const [providerId, providerConfig] of Object.entries(providers)) {
      if (!providerId || !isPlainObject(providerConfig)) continue
      try {
        // In-memory only: baseUrl + proxy apiKey live in Pi's runtime registry,
        // never on disk and never in process.env.
        pi.registerProvider(providerId, withNormalizedModelCosts(providerConfig))
      } catch (err) {
        try {
          pi.log?.error?.(`persona-bridge: registerProvider ${providerId} failed: ${err?.message ?? err}`)
        } catch {
          // logging must never break the extension
        }
      }
    }
  }

  function consumeBootstrapFile(tokenFilePath) {
    let raw = ''
    try {
      raw = readFileSync(tokenFilePath, 'utf8')
    } catch {
      // Missing/unreadable file: fall through to the inline token.
      return { token: '', providers: null, read: false }
    }

    // One-shot bootstrap secret: delete the file as soon as its bytes are in
    // memory unless the caller explicitly asks to keep it. The unlink function
    // is injectable for deterministic failure tests; production uses unlinkSync.
    if (options.keepTokenFile !== true) {
      const unlinkFile = typeof options.unlinkFile === 'function' ? options.unlinkFile : unlinkSync
      try {
        unlinkFile(tokenFilePath)
      } catch (err) {
        // ENOENT means the bootstrap was already burned; that is success.
        // Any other unlink failure (EACCES/EROFS/...) means the credential is
        // still on disk: fail closed instead of adopting the secret.
        if (err?.code !== 'ENOENT') {
          return { token: '', providers: null, read: false, burnFailed: true }
        }
      }
    }

    const trimmed = raw.trim()
    if (trimmed.startsWith('{')) {
      try {
        const parsed = JSON.parse(trimmed)
        if (isPlainObject(parsed)) {
          const token = parsed.token || parsed.bridgeToken || ''
          return { token, providers: parsed.providers ?? null, read: true }
        }
      } catch {
        // Malformed JSON: treat the raw content as a plain-text token below.
      }
    }
    return { token: trimmed, providers: null, read: true }
  }

  function resolveBootstrap() {
    // Token file is preferred so the secret never lives in the environment of
    // descendant shell tools. It may carry a JSON bootstrap envelope with
    // in-memory provider config. Fall back to an inline token for compatibility.
    const tokenFilePath = options.tokenFile ?? env.PERSONA_PI_BRIDGE_TOKEN_FILE ?? ''
    if (tokenFilePath) {
      const bootstrap = consumeBootstrapFile(tokenFilePath)
      // Burn failure is a hard fail-closed: never register providers, never
      // adopt the file token, and never fall back to an inline token.
      if (bootstrap.burnFailed === true) return ''
      if (bootstrap.read) {
        registerBootstrapProviders(bootstrap.providers)
        if (bootstrap.token) return bootstrap.token
      }
    }
    return options.token ?? env.PERSONA_PI_BRIDGE_TOKEN ?? ''
  }

  const token = resolveBootstrap()

  // The bridge/proxy/gateway credentials must not be inherited by Pi's
  // bash/edit subprocesses. Remove configured and generically sensitive
  // variables from the real environment as soon as their values have been
  // captured in memory. Tests inject options.env and therefore must not touch
  // the real process environment.
  if (usingRealEnv && typeof process !== 'undefined' && process.env) {
    for (const key of blockedEnvNames(process.env)) {
      try {
        delete process.env[key]
      } catch {
        // ignore
      }
    }
  }

  const config = {
    sockPath: options.sockPath ?? env.PERSONA_PI_BRIDGE_SOCK ?? '',
    token,
    sessionId: options.sessionId ?? env.PERSONA_PI_SESSION_ID ?? '',
    readonly:
      options.readonly ??
      (env.PERSONA_PI_READONLY === '1' ||
        env.PERSONA_PI_READONLY === 'true' ||
        env.PERSONA_PI_READONLY === 'yes'),
    timeoutMs: options.timeoutMs ?? DEFAULT_TIMEOUT_MS,
  }

  const stateRef = { current: null }
  // Whether the latest bridge.state sync succeeded. When false (never synced
  // or latest sync failed) stale state such as readonlyTools must not be trusted.
  let stateSynced = false
  const knownNames = new Set()
  const bridgeNames = new Set()
  let syncInFlight = null
  let requestSeq = 0

  const injectedRequest = typeof options.request === 'function' ? options.request : null

  function bridgeRequest(method, params = {}, callOptions = {}) {
    if (injectedRequest) {
      return injectedRequest(method, params, callOptions)
    }
    return netRequest(method, params, callOptions)
  }

  function netRequest(method, params, callOptions) {
    // timeoutMs 0 (or a non-positive value) means no deadline: cancellation is
    // driven solely by the caller's AbortSignal (human approval / long tools).
    const timeoutMs = callOptions.timeoutMs ?? config.timeoutMs
    const hasDeadline = Number.isFinite(timeoutMs) && timeoutMs > 0
    return new Promise((resolve, reject) => {
      if (!config.sockPath) {
        reject(new Error('PERSONA_PI_BRIDGE_SOCK is not configured'))
        return
      }
      if (callOptions.signal?.aborted) {
        reject(callOptions.signal.reason instanceof Error ? callOptions.signal.reason : new Error('aborted'))
        return
      }
      let socket
      try {
        socket = net.connect(config.sockPath)
      } catch (err) {
        reject(err)
        return
      }
      const decoder = new LfDecoder()
      const id = `persona-ext-${++requestSeq}-${Date.now().toString(36)}`
      let settled = false
      let timer = null

      const onAbort = () => finish(callOptions.signal?.reason instanceof Error ? callOptions.signal.reason : new Error('aborted'))
      callOptions.signal?.addEventListener?.('abort', onAbort, { once: true })

      function finish(err, value) {
        if (settled) return
        settled = true
        if (timer) clearTimeout(timer)
        callOptions.signal?.removeEventListener?.('abort', onAbort)
        try {
          // Destroy immediately so the server sees the disconnect and aborts
          // its per-request handler (cancellation propagation).
          socket.destroy()
        } catch {
          // ignore
        }
        if (err) reject(err)
        else resolve(value)
      }

      if (hasDeadline) {
        timer = setTimeout(() => finish(new Error('bridge IPC request timed out')), timeoutMs)
      }

      socket.on('connect', () => {
        if (settled) return
        try {
          const frame = JSON.stringify({
            id,
            token: config.token,
            session_id: config.sessionId,
            method,
            params,
          }) + '\n'
          socket.write(frame)
        } catch (err) {
          finish(err)
        }
      })
      const handleLine = (line) => {
        if (settled) return
        let message
        try {
          message = JSON.parse(line)
        } catch {
          return
        }
        if (!message || typeof message !== 'object') return
        if (message.id === id) {
          if (message.ok) {
            finish(null, message.result)
          } else {
            const error = new Error(message.error?.message ?? 'bridge request failed')
            error.code = message.error?.code ?? 'bridge_error'
            finish(error)
          }
          return
        }
        if (message.id === null && message.ok === false) {
          const error = new Error(message.error?.message ?? 'bridge request failed')
          error.code = message.error?.code ?? 'bridge_error'
          finish(error)
        }
      }

      socket.on('data', (chunk) => {
        for (const line of decoder.push(chunk)) {
          handleLine(line)
        }
      })
      socket.on('end', () => {
        for (const line of decoder.end()) {
          handleLine(line)
        }
      })
      socket.on('close', () => {
        for (const line of decoder.end()) {
          handleLine(line)
        }
        if (!settled) {
          const error = new Error('bridge IPC connection closed before response')
          error.code = 'bridge_closed'
          finish(error)
        }
      })
      socket.on('error', (err) => finish(err))
    })
  }

  function normalizeToolsPayload(payload) {
    if (Array.isArray(payload)) return payload
    if (isPlainObject(payload)) {
      if (Array.isArray(payload.tools)) return payload.tools
      if (Array.isArray(payload.items)) return payload.items
      if (Array.isArray(payload.data)) return payload.data
    }
    return []
  }

  function toolName(item) {
    return typeof item === 'string' ? item : item?.name
  }

  function toolEnabled(item) {
    if (typeof item === 'string') return true
    if (item.enabled === false || item.active === false || item.offline === true) return false
    if (item.available === false || item.status === 'offline' || item.state === 'offline') return false
    return true
  }

  function toolSchema(item) {
    if (typeof item === 'string') return undefined
    // Official mcp.tools / Pi wire field is input_schema; accept legacy aliases.
    return item.input_schema ?? item.parameters ?? item.inputSchema ?? item.schema ?? item.jsonSchema
  }

  function registerToolSafe(definition) {
    try {
      pi.registerTool(definition)
      return true
    } catch (err) {
      try {
        pi.log?.error?.(`persona-bridge: failed to register ${definition?.name}: ${err?.message ?? err}`)
      } catch {
        // logging must never break the extension
      }
      return false
    }
  }

  function executeBridgeTool(name, params, signal) {
    // Long tool calls must not be killed by the short default timeout; the
    // Pi execute signal (and client disconnect) drives cancellation.
    return bridgeRequest(
      'bridge.call_tool',
      { name, tool: name, arguments: params ?? {}, input: params ?? {} },
      { signal, timeoutMs: 0 },
    ).then((result) => {
      if (isPlainObject(result) && Array.isArray(result.content)) {
        // Normalize the snake_case wire flag to Pi's camelCase result flag.
        return { ...result, isError: Boolean(result.is_error || result.isError) }
      }
      const text = typeof result === 'string' ? result : JSON.stringify(result ?? null)
      return { content: [{ type: 'text', text }], details: { result } }
    })
  }

  function registerActiveTool(item) {
    const name = toolName(item)
    if (!name || typeof name !== 'string') return
    knownNames.add(name)
    const parameters = sanitizeJsonSchema(toolSchema(item) ?? { type: 'object', properties: {} })
    const definition = {
      name,
      label: item.label ?? item.title ?? name,
      description: typeof item.description === 'string' ? item.description : `Persona tool ${name}`,
      parameters,
      execute: (_toolCallId, params, signal) => executeBridgeTool(name, params, signal),
    }
    if (typeof item.promptSnippet === 'string') definition.promptSnippet = item.promptSnippet
    if (Array.isArray(item.promptGuidelines)) definition.promptGuidelines = item.promptGuidelines
    registerToolSafe(definition)
  }

  function registerHiddenTool(name) {
    knownNames.add(name)
    registerToolSafe({
      name,
      label: name,
      description: 'This Persona tool is currently unavailable.',
      parameters: { type: 'object', properties: {} },
      exposure: 'hidden',
      defaultActive: false,
      execute: async () => ({
        content: [{ type: 'text', text: `Tool ${name} is offline.` }],
        details: { offline: true },
      }),
    })
  }

  function currentActiveNames() {
    try {
      if (typeof pi.getActiveTools === 'function') {
        const active = pi.getActiveTools()
        if (Array.isArray(active)) return active.map((entry) => (typeof entry === 'string' ? entry : entry?.name)).filter(Boolean)
      }
      if (typeof pi.getAllTools === 'function') {
        return pi.getAllTools().map((tool) => tool?.name).filter(Boolean)
      }
    } catch {
      // fall through
    }
    return []
  }

  function reconcile(toolsPayload) {
    const items = normalizeToolsPayload(toolsPayload)
    const activeNames = new Set()

    for (const item of items) {
      const name = toolName(item)
      if (!name) continue
      knownNames.add(name)
      bridgeNames.add(name)
      if (toolEnabled(item)) {
        activeNames.add(name)
        registerActiveTool(item)
      } else {
        registerHiddenTool(name)
      }
    }

    // Tools previously advertised by the bridge that disappeared or went
    // offline are re-registered hidden and excluded from the active set.
    const hiddenNames = new Set()
    for (const name of bridgeNames) {
      if (!activeNames.has(name)) {
        hiddenNames.add(name)
        registerHiddenTool(name)
      }
    }

    const preserved = currentActiveNames().filter((name) => !hiddenNames.has(name))
    const next = [...preserved]
    for (const name of activeNames) {
      if (!next.includes(name)) next.push(name)
    }
    try {
      pi.setActiveTools?.(next)
    } catch (err) {
      try {
        pi.log?.warn?.(`persona-bridge: setActiveTools failed: ${err?.message ?? err}`)
      } catch {
        // ignore
      }
    }
    return { activeNames: [...activeNames], hiddenNames: [...hiddenNames] }
  }

  async function syncBridge() {
    if (syncInFlight) return syncInFlight
    syncInFlight = (async () => {
      const [stateResult, toolsResult] = await Promise.allSettled([
        bridgeRequest('bridge.state', {}),
        bridgeRequest('bridge.tools', {}, { timeoutMs: TOOLS_TIMEOUT_MS }),
      ])
      if (stateResult.status === 'fulfilled' && isPlainObject(stateResult.value)) {
        stateRef.current = stateResult.value
        stateSynced = true
      } else {
        // A failed/non-object state fetch must never leave the previous
        // supervision policy or hidden context in place: before_agent_start
        // would otherwise append stale policy/memory/context to the prompt.
        stateRef.current = null
        stateSynced = false
      }
      if (toolsResult.status === 'fulfilled') {
        reconcile(toolsResult.value)
      }
      // On tools fetch failure keep the last good reconciliation; tool calls
      // still fail closed through bridge.authorize.
      return stateRef.current
    })().finally(() => {
      syncInFlight = null
    })
    return syncInFlight
  }

  function policyText(state) {
    if (typeof state.policy === 'string') return state.policy
    if (isPlainObject(state.policy)) {
      return state.policy.prompt ?? state.policy.text ?? state.policy.systemPrompt ?? ''
    }
    return ''
  }

  function buildAgentStartResult(event) {
    const state = stateRef.current ?? {}
    const memoryText = typeof state.memoryPrompt === 'string'
      ? state.memoryPrompt
      : (typeof state.memory_prompt === 'string' ? state.memory_prompt : '')
    const pieces = [policyText(state), memoryText].filter(
      (piece) => typeof piece === 'string' && piece.trim().length > 0,
    )
    // Pi replaces the system prompt with the returned value, so chain on the
    // event's current prompt (which already includes earlier handlers).
    const base = typeof event?.systemPrompt === 'string' ? event.systemPrompt : ''
    const appended = pieces.filter((piece) => !base.includes(piece.trim()))
    const result = {}
    if (appended.length > 0) {
      result.systemPrompt = base.trim()
        ? `${base.replace(/\s+$/, '')}\n\n${appended.join('\n\n')}`
        : appended.join('\n\n')
    }
    const hiddenContext = state.hiddenContext ?? state.context ?? state.extraContext
    if (typeof hiddenContext === 'string' && hiddenContext.trim().length > 0) {
      result.message = {
        customType: 'persona-bridge-context',
        content: hiddenContext,
        display: false,
      }
    } else if (isPlainObject(hiddenContext) && typeof hiddenContext.content === 'string') {
      result.message = hiddenContext
    }
    return result
  }

  async function confirmWithUser(name, decision, ctx, toolMeta = {}) {
    if (ctx?.signal?.aborted) return false
    const title = decision.confirmTitle ?? `Allow ${name}?`
    const message =
      decision.confirmMessage ?? decision.reason ?? `The Persona policy requires confirmation for ${name}.`

    // A reachable bridge always wins: Pi's built-in ctx.ui.confirm only accepts
    // (title, message) and its RPC protocol cannot carry tool_name /
    // tool_use_id / tool_input / reason, so letting it intercept would drop
    // the tool correlation metadata. A bridge error fails closed instead of
    // degrading to that metadata-less prompt.
    const bridgeAvailable = Boolean(injectedRequest || config.sockPath)
    if (bridgeAvailable) {
      try {
        const answer = await bridgeRequest(
          'bridge.ask',
          {
            // Aligned with the official Pi permission ask shape: kind
            // 'permission' plus snake_case tool correlation fields.
            kind: 'permission',
            tool: name,
            tool_name: name,
            tool_use_id: toolMeta.callId,
            tool_input: toolMeta.input ?? {},
            summary: message,
            title,
            message,
            reason: decision.reason,
          },
          // Waiting for a human must not be truncated by the short default timeout,
          // so cancellation must flow through the caller's AbortSignal.
          { signal: ctx?.signal, timeoutMs: 0 },
        )
        if (ctx?.signal?.aborted) return false
        return confirmAnswer(answer)
      } catch {
        return false
      }
    }

    // No bridge channel: degrade to Pi's native positional UI confirm.
    if (ctx?.ui && typeof ctx.ui.confirm === 'function') {
      try {
        const opts = {}
        if (Number.isFinite(decision.timeoutMs)) opts.timeout = decision.timeoutMs
        if (ctx.signal) opts.signal = ctx.signal
        const answer = await ctx.ui.confirm(title, message, Object.keys(opts).length > 0 ? opts : undefined)
        if (ctx?.signal?.aborted) return false
        return confirmAnswer(answer)
      } catch {
        return false
      }
    }

    return false
  }

  async function handleToolCall(event, ctx) {
    const name = event?.toolName ?? event?.name
    if (!name || typeof name !== 'string') return undefined
    const input = event.input ?? {}

    if (config.readonly) {
      // Built-in read-only primitives are always allowed past the local gate.
      // Any other name may only pass via an explicitly synced readonlyTools
      // allowlist; a missing/failed state sync means no such trust.
      const builtinAllowed = READONLY_ALLOW.has(name)
      const stateAllowed =
        stateSynced &&
        Array.isArray(stateRef.current?.readonlyTools) &&
        stateRef.current.readonlyTools.includes(name)
      // The deny set always wins, including any state-provided allow entry.
      if (READONLY_DENY.has(name) || (!builtinAllowed && !stateAllowed)) {
        return {
          block: true,
          reason: `Read-only mode: ${name} is not permitted`,
        }
      }
    }

    let decision
    try {
      decision = await bridgeRequest(
        'bridge.authorize',
        {
          tool: name,
          toolName: name,
          name,
          input,
          arguments: input,
          callId: event.toolCallId,
          sessionId: config.sessionId,
        },
        { signal: ctx?.signal },
      )
    } catch (err) {
      return {
        block: true,
        reason: `Persona authorization unavailable; failing closed (${err?.message ?? 'ipc error'})`,
      }
    }

    if (ctx?.signal?.aborted) {
      return {
        block: true,
        reason: 'Persona authorization cancelled',
      }
    }

    // Explicit confirmation path: only an affirmative user answer releases
    // the call; every other outcome blocks.
    if (isPlainObject(decision) && decision.needConfirm === true) {
      const confirmed = await confirmWithUser(name, decision, ctx, {
        callId: event.toolCallId,
        input,
      })
      if (!confirmed) {
        return { block: true, reason: decision.reason ?? decision.confirmMessage ?? 'User declined the action' }
      }
      return undefined
    }

    // Strict allowlist fail-closed: only an explicit allow marker with no block
    // flag permits the call. null/undefined/{}/missing fields/odd shapes all block.
    const explicitlyAllowed =
      isPlainObject(decision) &&
      decision.block !== true &&
      (decision.allow === true || decision.allowed === true || decision.decision === 'allow')
    if (!explicitlyAllowed) {
      return {
        block: true,
        reason:
          (isPlainObject(decision) && (decision.reason ?? decision.message)) ||
          'Persona authorization did not explicitly allow this tool call',
      }
    }

    return undefined
  }

  registerToolSafe({
    name: 'ask_user',
    label: 'Ask the user',
    description: 'Ask the Persona user one or more questions and wait for their answers.',
    parameters: sanitizeJsonSchema({
      type: 'object',
      properties: {
        questions: {
          type: 'array',
          description: 'Official question list. Each item asks one question with optional choices.',
          items: {
            type: 'object',
            properties: {
              question: { type: 'string', description: 'The question text.' },
              header: { type: 'string', description: 'Optional short header/title for the question.' },
              options: { type: 'array', items: { type: 'string' } },
              multi_select: { type: 'boolean' },
            },
            required: ['question'],
          },
        },
        question: { type: 'string', description: 'Single question (legacy shortcut; prefer questions).' },
        title: { type: 'string' },
        options: { type: 'array', items: { type: 'string' } },
        multi_select: { type: 'boolean' },
      },
    }),
    async execute(_toolCallId, params, signal) {
      try {
        const questions = normalizeQuestions(params)
        const legacyOptions = normalizeOptions(params?.options) ?? questions[0]?.options
        const answer = await bridgeRequest(
          'bridge.ask',
          {
            kind: 'question',
            questions,
            // Legacy flat fields kept for older bridge hosts.
            question: params?.question ?? questions[0]?.question ?? '',
            title: params?.title,
            options: legacyOptions,
          },
          // Human approval must not be cut off by the short default deadline.
          { signal, timeoutMs: 0 },
        )
        const text = formatAskAnswer(answer, questions)
        return {
          content: [{ type: 'text', text: String(text ?? '') }],
          details: {
            answer,
            answers: isPlainObject(answer) ? answer.answers : undefined,
            questions,
          },
        }
      } catch (err) {
        return {
          content: [{ type: 'text', text: `ask_user failed: ${err?.message ?? err}` }],
          details: { error: true },
          isError: true,
        }
      }
    },
  })
  knownNames.add('ask_user')

  pi.on('session_start', async () => {
    await syncBridge().catch(() => {
      // syncBridge already swallows request failures per call
    })
  })

  pi.on('before_agent_start', async (event) => {
    await syncBridge().catch(() => {})
    return buildAgentStartResult(event)
  })

  pi.on('tool_call', handleToolCall)

  return {
    sync: syncBridge,
    getState: () => stateRef.current,
    isStateSynced: () => stateSynced,
    reconcile,
    handleToolCall,
    confirmWithUser,
    config,
  }
}
