import { randomUUID } from 'node:crypto'
import { readFile, rename as move, rm, stat, writeFile } from 'node:fs/promises'
import { homedir } from 'node:os'
import { basename, isAbsolute, join, resolve } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { createRuntime, interactionId, light, page, RpcError } from '../../runtime-sdk/index.js'
import { extractShellGates, matchShellGate } from '../../runtime-sdk/lib/shell-gates.js'
import { acpArgs, KiroAcp } from './acp.js'
import { assistantMcpServers, hasCommandField, isAssistantCwd, isFileWriteCommand, isMemoryWrite, isReadOnlyKind, isShellKind, isWriteKind, objectInput, personadBinary, shellCommand } from './assistant.js'
import { effortsFor, listModels, listNativeSessions } from './catalog.js'
import { identities, modeStore, nativeID, personaID, stateHome } from './identity.js'
import { addItem, applyUpdate, creditNotice, flush, insertCreditNotices, isUserText, reconcileReplay, restoreFailures, toolInput, toolName, transcript, withFilePath } from './items.js'
import { ASSISTANT_AGENT, failClosed, POLICY_AGENT_PREFIX, policyAgentCurrent, policyAgentExists, policyDigest, readDefaultAgent, removePolicyAgent, sweepPolicyAgents, touchPolicyAgent, writeAssistantAgent, writePolicyAgent } from './policy.js'
import { ensureReadonlyAgent, READONLY_AGENT_PREFIX, readonlyAgentName, readonlyUnsupported, removeReadonlyAgent, sweepReadonlyAgents } from './readonly.js'
import { usageReport } from './usage.js'
import { assistantEnv, mergeEnv } from './env.js'

const RUNTIME = 'kiro'
const LABEL = 'Kiro CLI'
const CANCEL_TIMEOUT = 15_000
const USAGE_COMMAND = '_kiro.dev/commands/execute'
const USAGE_INTERVAL = 60_000
const USAGE_FRESH = 5 * 60_000
const ASSISTANT_IDLE_MS = 5 * 60_000
const READ_WORKERS = 3
const POLICY_SWEEP_MS = 60 * 60_000
const now = () => new Date().toISOString()
const cancelled = { outcome: 'cancelled' }
const SESSION_VARS = [
  'KIRO_SESSION_ID', 'KIRO_CLI_IS_CHILD_PROCESS', 'KIRO_CLI_ACP_CLIENT_NAME',
  'KIRO_FEED_FILE', 'KIRO_TURN_MARKER_DIR',
]

// A worker must not inherit the session that launched the ACP client: Kiro reads
// these variables to adopt an existing TUI session or feed file. Everything else,
// proxies included, is passed through.
export function childEnv(env) {
  const next = { ...env }
  for (const key of SESSION_VARS) delete next[key]
  for (const key of Object.keys(next)) {
    if (key.startsWith('KIRO_TUI_')) delete next[key]
  }
  return next
}

function timestamp(value) {
  let ms
  if (typeof value === 'number') {
    ms = Math.abs(value) < 1e11 ? value * 1000 : value
  } else if (typeof value === 'string' && /^\d+(\.\d+)?$/.test(value)) {
    const num = Number(value)
    ms = Math.abs(num) < 1e11 ? num * 1000 : num
  } else {
    ms = Date.parse(value)
  }
  return Number.isFinite(ms) && Math.abs(ms) <= 8.64e15 ? new Date(ms).toISOString() : undefined
}

function promptText(value, optional = false) {
  const text = typeof value === 'string' ? value.trim() : ''
  if (!text && !optional) throw new RpcError('A message is required', 'invalid_params')
  return text
}

// Kiro's ACP initialize declares promptCapabilities.image, so prompt images travel
// as image blocks next to the text. Entries without data carry nothing to send.
function imageBlocks(images) {
  return (Array.isArray(images) ? images : [])
    .filter((image) => image?.data)
    .map((image) => ({
      type: 'image', data: image.data,
      mimeType: image.media_type || image.mime || image.mimeType || 'image/png',
    }))
}

// Kiro asks for every tool approval itself, so the launcher offers its own
// default and a bypass that answers each request with Allow once. Models come
// from `kiro-cli chat --list-models`. Assistant conversations additionally take
// Persona's full permission-mode set.
const PERMISSION_MODES = ['default', 'bypassPermissions']
const ASSISTANT_MODES = ['default', 'acceptEdits', 'auto', 'plan', 'bypassPermissions']
const READ_ONLY_REASON = 'This assistant conversation is read-only.'

function launcherList(models) {
  return [{
    name: RUNTIME, agent: RUNTIME, display_name: LABEL, prompt_optional: true, assistant: true,
    permission_modes: PERMISSION_MODES, models,
  }]
}

export function createKiroRuntime({
  bin = 'kiro-cli', env = process.env, socketPath, instance, log = () => {},
  scanMs = 10_000, idleMs = 60_000, assistantIdleMs = ASSISTANT_IDLE_MS, retryMs, sessionsDir, personadBin,
} = {}) {
  const executable = bin.includes('/') || bin.includes('\\') ? resolve(bin) : bin
  const home = stateHome(env)
  // Kiro owns its transcripts under ~/.kiro; the fixture uses the same layout through sessionsDir.
  const nativeSessionsDir = sessionsDir ??
    join(env.USERPROFILE || env.HOME || homedir(), '.kiro', 'sessions', 'cli')
  const saved = identities(home, log)
  const savedModes = modeStore(home, log)
  const sessions = new Map()
  const nativeSessions = new Map()
  const starts = new Map()
  const startClients = new Map()
  const workers = new Set()
  let scanning
  let rescanning
  let scanTimer
  let policyTimer
  let scanComplete = false
  let stopping
  let stopped = false
  let catalog = [{ id: 'auto', name: 'auto', default: true }]
  let usageSample
  let usageFlight
  let usageAt = 0
  let warnedPersonad = false
  let warnedShell = false
  // Assistant shell gates: the hub's tools with a `shell` declaration. The list is
  // cached, dropped when the hub reconnects, and fetched again after a failure.
  const gates = { shell: [], ready: false, epoch: 0, promise: undefined }

  function resetShellGates() {
    gates.epoch++
    gates.shell = []
    gates.ready = false
    gates.promise = undefined
  }

  function refreshShellGates() {
    if (!rt.connected || !rt.hubConnected) {
      resetShellGates()
      return Promise.resolve(null)
    }
    if (gates.promise) return gates.promise
    const epoch = gates.epoch
    const done = rt.tools({ assistant: true }).then((tools) => {
      if (!rt.hubConnected || gates.epoch !== epoch) return null
      gates.shell = extractShellGates(tools)
      gates.ready = tools.length > 0 // none while the node does not tell this runtime: asked again
      return gates.shell
    }, (error) => {
      if (gates.epoch === epoch) {
        gates.shell = []
        gates.ready = false
      }
      log(`Kiro could not load the hub's assistant tools: ${error?.message || String(error)}`)
      return null
    })
    const tracked = done.finally(() => {
      if (gates.promise === tracked) gates.promise = undefined
    })
    gates.promise = tracked
    return tracked
  }

  async function shellGatesReady() {
    if (gates.ready) return true
    await refreshShellGates()
    return gates.ready
  }

  function requirePersonad() {
    const binary = personadBinary(env, { personadBin })
    if (binary) return binary
    if (!warnedPersonad) {
      warnedPersonad = true
      log('Kiro cannot run the Persona assistant: the personad binary was not found')
    }
    throw new RpcError('Persona\'s personad binary was not found, so the assistant cannot use Persona tools', 'unsupported')
  }

  function mcpServersFor(s) {
    return s.assistant ? assistantMcpServers(s.id, requirePersonad()) : []
  }

  const rt = createRuntime({ listSessions, listHistory, items, item, image, cursor, start, send, interrupt, modes, models, rename, close, checkIdle }, {
    runtime: RUNTIME, name: LABEL, launcher: RUNTIME,
    launchers: launcherList(catalog),
    modelSwitch: true, assistant: true, supervisionPolicy: true, readonly: true, keepAlways: true, assistantEnvironment: true, socketPath, retryMs, log, instance,
    onHub: (connected) => {
      resetShellGates()
      if (!connected || stopped) return
      void refreshShellGates()
      if (usageSample && Date.now() - Date.parse(usageSample.sampled_at) < USAGE_FRESH) {
        sendUsage(usageSample)
        return
      }
      const live = [...sessions.values()].find((s) => s.acp?.writable)
      if (live) void refreshUsage(live, live.acp)
    },
  })

  // Kiro reports a turn's credit in `_kiro.dev/metadata` before `session/prompt` resolves.
  function meteredCredits(metering) {
    if (!Array.isArray(metering)) return undefined
    let total = 0
    let found = false
    for (const entry of metering) {
      if (entry?.unit !== 'credit' || typeof entry.value !== 'number' || !Number.isFinite(entry.value)) continue
      total += entry.value
      found = true
    }
    return found ? total : undefined
  }

  // The session file keeps one user_turn_metadatas entry per saved turn. A session that was
  // never written (a fresh one, or one the companion just started) has no earlier credits.
  async function turnCredits(raw) {
    let text
    try {
      text = await readFile(join(nativeSessionsDir, raw + '.json'), 'utf8')
    } catch (error) {
      return error?.code === 'ENOENT' ? [] : undefined
    }
    try {
      const turns = JSON.parse(text)?.session_state?.conversation_metadata?.user_turn_metadatas
      return Array.isArray(turns) ? turns.map((turn) => meteredCredits(turn?.metering_usage)) : undefined
    } catch {
      return undefined
    }
  }

  async function previousCredits(raw) {
    const turns = await turnCredits(raw)
    if (!turns) return undefined
    return turns.reduce((sum, credit) => sum + (credit ?? 0), 0)
  }

  // The agent Kiro saved for a session (`session_state.agent_name`, kiro-cli 3.14.0). Kiro keeps it when
  // it loads a session whose saved agent is gone and runs it on kiro_default instead. undefined when the
  // file cannot be read, '' when it names none.
  async function savedAgentName(raw) {
    let text
    try {
      text = await readFile(join(nativeSessionsDir, raw + '.json'), 'utf8')
    } catch {
      return undefined
    }
    try {
      const name = JSON.parse(text)?.session_state?.agent_name
      return typeof name === 'string' ? name : ''
    } catch {
      return undefined
    }
  }

  // Kiro saves the last turn's context usage in the session file; old sessions may have none.
  async function savedContextUsage(raw) {
    let text
    try {
      text = await readFile(join(nativeSessionsDir, raw + '.json'), 'utf8')
    } catch {
      return undefined
    }
    try {
      const usage = JSON.parse(text)?.session_state?.conversation_metadata?.last_context_usage
      const percentage = usage?.percentage
      if (typeof percentage !== 'number' || !Number.isFinite(percentage) || percentage < 0) return undefined
      return {
        percentage,
        model: typeof usage?.model_id === 'string' && usage.model_id ? usage.model_id : undefined,
      }
    } catch {
      return undefined
    }
  }

  function restoreContextUsage(s, usage) {
    if (!usage) return
    s.contextPercent = usage.percentage
    s.contextModel = usage.model
  }

  function onNotify(s, method, params) {
    if (method !== '_kiro.dev/metadata' || params?.sessionId !== s.raw) return
    const turn = s.turn
    if (!turn?.dispatched) return
    const credit = meteredCredits(params.meteringUsage)
    if (credit !== undefined) turn.credit = credit
    const percentage = params.contextUsagePercentage
    if (typeof percentage === 'number' && Number.isFinite(percentage) && percentage >= 0) {
      turn.contextPercent = percentage
    }
  }

  function usageCode(error) {
    return String(error?.rpc?.code ?? error?.code ?? error?.name ?? 'unknown')
  }

  function sendUsage(report) {
    try {
      rt.usageWindows(report)
      usageSample = report
    } catch (error) {
      log(`Kiro usage report failed (usage.windows): ${usageCode(error)}`)
    }
  }

  async function queryUsage(s, acp) {
    if (stopped || !acp?.writable || s.acp !== acp) return
    const at = Date.now()
    if (at - usageAt < USAGE_INTERVAL) return
    usageAt = at
    let result
    try {
      result = await acp.call(USAGE_COMMAND, { sessionId: s.raw, command: { command: 'usage', args: {} } })
    } catch (error) {
      log(`Kiro usage query failed (${USAGE_COMMAND}): ${usageCode(error)}`)
      return
    }
    if (stopped) return
    const report = usageReport(result?.data, new Date())
    if (report) sendUsage(report)
  }

  // Usage never starts a worker, never overlaps another read, and never affects the chat.
  function refreshUsage(s, acp) {
    if (usageFlight) return usageFlight
    const flight = queryUsage(s, acp).catch(() => {}).finally(() => {
      if (usageFlight === flight) usageFlight = undefined
    })
    usageFlight = flight
    return flight
  }

  // Kiro's `--effort` is fixed for the life of the ACP process, so a worker
  // only gets it when the session's model accepts the recorded level.
  function effectiveEffort(model, effort) {
    return typeof effort === 'string' && effort && effortsFor(model)?.includes(effort) ? effort : ''
  }

  function sessionEffort(s) {
    return effectiveEffort(s.wantedModel || s.model, s.effort)
  }

  function worker(cwd, s, before, effort = sessionEffort(s)) {
    // A supervised conversation's worker starts on its own policy agent. The file is rewritten
    // first if it went missing (an expiry sweep) or no longer carries this policy; failing to
    // write it fails the start closed.
    // A read-only session always starts on its read-only agent. The file is written again if it went
    // missing: without it Kiro would load the session on its built-in default, which can write.
    // An assistant conversation runs on a generated copy of the default agent that auto-approves
    // nothing (its policy agent when it has one), so every write and command reaches Persona.
    const agent = s.readonlyAgent || (s.policyHash ? s.policyName : s.assistant ? ASSISTANT_AGENT : '')
    if (s.readonlyAgent) {
      ensureReadonlyAgent({ env, name: s.readonlyAgent })
    } else if (s.policyHash) {
      if (!policyAgentCurrent({ env, rawId: s.raw, hash: s.policyHash })) {
        writePolicyAgent({ env, cwd: s.cwd, rawId: s.raw, policy: s.policyText })
      }
    } else if (s.assistant) {
      const { shell } = writeAssistantAgent({ env, cwd: s.cwd })
      if (shell === 'denied' && !warnedShell) {
        warnedShell = true
        log('Kiro assistant conversations cannot run shell commands: the default agent allows commands Persona cannot turn into questions')
      }
    }
    const acp = new KiroAcp({
      bin: executable, args: acpArgs(effort, agent), before, cwd, env: childEnv(s.assistant ? mergeEnv(env, s.env) : env),
      onUpdate: (params) => {
        if (s.acp === acp && params?.sessionId === s.raw && params.update) onUpdate(s, params.update, params)
      },
      onNotify: (method, params) => {
        if (s.acp === acp) onNotify(s, method, params)
      },
      onPermission: (params) => s.acp === acp ? permission(s, params) : cancelled,
      onExit: () => {
        if (s.acp === acp) {
          keepWorker(s)
          s.acp = undefined
          tellWorker(s, 0)
          s.turn?.abort.abort()
          if (!s.turn && !s.persisted && sessions.has(s.id)) {
            s.status = 'offline'
            rt.sessionsChanged()
          }
        }
        workers.delete(acp)
        promote(acp)
        // A process that held the session wrote its own title back; a rename goes in after it.
        if (s.titleUnsaved && !s.acp && !s.loading) saveTitle(s).catch(() => {})
      },
    })
    workers.add(acp)
    // Which policy this process runs on, and whether Kiro confirmed it (session/load's currentModeId).
    acp.policyHash = s.readonlyAgent ? '' : agent ? s.policyHash : ''
    acp.agent = agent
    acp.modeVerified = !agent
    tellWorker(s, acp.child?.pid)
    return acp
  }

  // Each session has a worker of its own, which the node tells its commands by (0: none any more). An assistant
  // conversation's is reported as such too; the node verifies it is a descendant of this runtime process.
  function tellWorker(s, pid) {
    if (!s.id || !(pid >= 0)) return
    rt.sessionPid(s.id, pid)
    if (s.assistant) rt.assistantPid(s.id, pid)
  }

  // A read-only session keeps its agent and plan mode for its whole life. The name is checked when a
  // worker starts, so an unusable one fails that start rather than running the session writable.
  function readonlyNameOf(id) {
    return READONLY_AGENT_PREFIX + String(id ?? '')
  }

  // The mode is saved per native session, so a companion restart keeps it (modes.json).
  function setMode(s, mode) {
    s.mode = mode
    if (s.raw) void savedModes.set(s.raw, mode)
  }

  function markReadonly(s, name) {
    s.readonlyAgent = name
    s.mode = 'plan'
  }

  function state(raw, cwd, info = {}) {
    return {
      raw, cwd, title: info.title || basename(cwd) || LABEL,
      updated: timestamp(info.updatedAt), status: 'idle', history: randomUUID(), rev: 0,
      seen: new Set(), failures: [], startedHere: false, persisted: false, stale: false, model: '',
      mode: 'default', effort: '', available: new Set(), wantedModel: '',
      assistant: false, memoryDir: '', pendingPermissions: 0,
      policyText: '', policyHash: '', policyName: '', policyFailed: false, policyCleared: false,
      // Whether policyHash is known to describe the session. A session rediscovered by scan() after a
      // restart starts unknown: its policy agent and saved agent may still be on disk.
      policyKnown: false,
      // A read-only session (caps.readonly): the agent it runs on; '' for every other session.
      readonlyAgent: '',
      // The assistant environment for this conversation's next dedicated worker (caps.assistant_environment).
      env: undefined,
      // A title set from Persona (session.rename), and whether Kiro's session file still lacks it.
      manualTitle: '', titleUnsaved: false,
    }
  }

  function contextFields(s) {
    const percent = s.contextPercent
    if (typeof percent !== 'number' || !Number.isFinite(percent) || percent < 0) return {}
    const model = s.contextModel || s.model
    const entry = catalog.find((item) => item.id === model)
    const window = entry?.context_window
    if (typeof window !== 'number' || !Number.isFinite(window) || window <= 0) return {}
    const tokens = Math.round((percent / 100) * window)
    if (!Number.isFinite(tokens) || tokens <= 0) return {}
    return { context_tokens: tokens, context_window: window }
  }

  function row(s) {
    const effort = sessionEffort(s)
    return {
      session_id: s.id, cwd: s.cwd, title: s.title, status: s.turn ? 'working' : s.status,
      ...(s.updated ? { updated_at: s.updated } : {}), history: s.history, rev: s.rev, last_text: s.content?.lastText,
      model: s.model, ...(effort ? { effort } : {}), started_by_persona: s.startedHere, turn_error: s.turnError,
      permission_mode: s.mode, launcher: RUNTIME,
      capabilities: { permission_modes: s.readonlyAgent ? ['plan'] : s.assistant ? ASSISTANT_MODES : PERMISSION_MODES },
      ...contextFields(s),
    }
  }

  function listSessions() {
    const all = [...sessions.values()].filter((s) => !s.starting)
    return rt.recent(all.map(row), { pinned: ({ session_id }) => {
      const s = sessions.get(session_id)
      return Boolean(s.turn || !s.persisted)
    } })
  }

  async function listHistory(params) {
    await scan()
    return rt.history([...sessions.values()].filter((s) => !s.starting).map(row), params, { complete: scanComplete })
  }

  async function scan() {
    if (scanning) {
      const rerun = () => { rescanning = undefined; return scan() }
      return (rescanning ||= scanning.then(rerun, rerun))
    }
    scanning = (async () => {
      if (stopped) return
      const result = await listNativeSessions({ bin: executable, env: childEnv(env) })
      if (stopped) return
      for (const info of result.sessions) {
        if (typeof info.sessionId !== 'string' || !nativeID.test(info.sessionId) ||
            typeof info.cwd !== 'string' || !isAbsolute(info.cwd)) continue
        const cwd = resolve(info.cwd)
        let s = nativeSessions.get(info.sessionId)
        if (!s) {
          s = state(info.sessionId, cwd, info)
          // The transcript's directory and the persisted identity both say whether this is
          // an assistant conversation, so a companion restart keeps passing Persona's MCP.
          s.assistant = isAssistantCwd(cwd, env)
          const savedRecord = saved.get(s.raw)
          if (savedRecord) {
            s.assistant ||= savedRecord.assistant === true
            s.startedHere = !sessions.has(savedRecord.id)
          }
          s.id = s.startedHere ? savedRecord.id : `${RUNTIME}-${s.raw}`
          if (sessions.has(s.id)) continue
          // The mode set before a companion restart; a read-only session stays on plan.
          const kept = savedModes.get(s.raw)
          if ((s.assistant ? ASSISTANT_MODES : PERMISSION_MODES).includes(kept)) s.mode = kept
          if (savedRecord?.readonly && s.startedHere) markReadonly(s, readonlyNameOf(s.id))
          nativeSessions.set(s.raw, s)
          sessions.set(s.id, s)
          restoreContextUsage(s, await savedContextUsage(s.raw))
        }
        s.persisted = true
        if (!s.turn) {
          s.title = s.manualTitle || info.title || s.title
          const updated = timestamp(info.updatedAt)
          if (updated && (!s.updated || updated > s.updated)) {
            s.updated = updated
            if (s.loading || (s.content && !s.acp?.writable)) s.stale = true
            if (!s.acp?.writable) restoreContextUsage(s, await savedContextUsage(s.raw))
          }
          scheduleIdle(s)
        }
      }
      scanComplete = result.complete
      rt.sessionsChanged()
    })().finally(() => { scanning = undefined })
    return scanning
  }

  async function requireSession(id) {
    let s = sessions.get(id)
    if (!s && typeof id === 'string' && id.startsWith(`${RUNTIME}-`)) {
      await scan()
      s = sessions.get(id)
    }
    if (!s || s.starting) throw new RpcError('Kiro session not found', 'not_found')
    return s
  }

  function scheduleIdle(s) {
    // A worker that just settled may be the reading worker a waiting read can retire.
    if (readQueue.length) pumpReads()
    if (!s.acp || !s.persisted || s.turn || s.pendingPermissions || s.loading || s.starting || s.modeChange || s.idleTimer || stopped) return
    const target = s.acp
    // An assistant conversation keeps its dedicated worker warm for five minutes once it ran a turn; a
    // worker started only to read the history retires like an ordinary Agent's. An active turn or an
    // unanswered permission keeps it alive regardless.
    const wait = s.assistant && !target.readToken ? assistantIdleMs : idleMs
    s.idleTimer = setTimeout(() => {
      s.idleTimer = undefined
      if (s.acp === target && !s.turn && !s.pendingPermissions && !s.loading && !s.starting && !s.modeChange && !stopped) discardWorker(s, target)
    }, wait)
    s.idleTimer.unref()
  }

  function keepWorker(s) {
    clearTimeout(s.idleTimer)
    s.idleTimer = undefined
  }

  function workerIdle(s) {
    return !s.turn && !s.loading && !s.pendingPermissions && !s.modeChange && !s.policyChange
  }

  function detachWorker(s, acp) {
    if (s.acp === acp) {
      keepWorker(s)
      s.acp = undefined
      tellWorker(s, 0)
    }
    return acp.stop().catch(() => log('Could not stop a retired Kiro worker'))
  }

  function discardWorker(s, acp) {
    promote(acp)
    void detachWorker(s, acp)
  }

  // Like discardWorker, but waits: Kiro refuses to load a session another process still holds.
  function retireWorker(s, acp) {
    promote(acp)
    return detachWorker(s, acp)
  }

  // The worker may run a prompt only on the policy the conversation currently has, and only once
  // Kiro reported that it loaded the session on that policy's agent.
  function policyReady(s, acp) {
    return !s.policyFailed && acp?.policyHash === s.policyHash && acp.modeVerified === true
  }

  // `--agent` only picks the agent of a session that has none saved yet: Kiro restores a session's
  // saved agent on session/load (kiro-cli 3.14.0). A worker started with `--agent` lists the policy
  // agent among its modes, so a session saved on another agent is moved with session/set_mode, which
  // Kiro remembers for later loads. set_mode fails for a mode the process does not know, so its
  // success is the confirmation; Kiro has no call that reads the current agent back.
  // A session whose policy was cleared would otherwise fall back to Kiro's built-in default when its
  // saved policy agent is gone, losing the user's agent (and its shell allow list), so it is moved
  // back to the configured default agent.
  async function settleAgent(s, acp, modes) {
    const current = typeof modes?.currentModeId === 'string' ? modes.currentModeId : ''
    const available = new Set((Array.isArray(modes?.availableModes) ? modes.availableModes : [])
      .map((mode) => mode?.id).filter((id) => typeof id === 'string'))
    let target = acp.agent
    if (!target) {
      // A session saved on a policy agent that no longer exists (a clear interrupted before set_mode,
      // the expiry sweep, a rollback) is loaded by Kiro on kiro_default. Its saved agent name still
      // says so, which makes it a clear to finish whatever the companion remembers.
      if (!s.policyCleared) {
        const saved = await savedAgentName(s.raw)
        if (saved === undefined) log(`Kiro could not read the saved agent of session ${s.raw}`)
        else if (saved.startsWith(POLICY_AGENT_PREFIX) && saved !== current) s.policyCleared = true
      }
      if (!s.policyCleared) return
      // Without the user's default agent the session would stay on Kiro's built-in one and lose its
      // tool restrictions, so an unreadable default fails the load (and the prompt) closed.
      try {
        target = readDefaultAgent({ env, cwd: s.cwd }).source
      } catch (error) {
        log(`Kiro could not read the default agent to clear a supervision policy: ${error?.message || String(error)}`)
        throw error instanceof RpcError ? error : failClosed('Kiro could not read the default agent to clear the supervision policy')
      }
      if (target === current) {
        s.policyCleared = false
        return
      }
    }
    if (current === target) {
      acp.modeVerified = true
      if (!acp.agent || !s.policyHash) s.policyCleared = false
      return
    }
    let moved = false
    if (available.has(target)) {
      try {
        await acp.call('session/set_mode', { sessionId: s.raw, modeId: target })
        moved = true
      } catch (error) {
        log(`Kiro could not move session ${s.raw} to agent ${target}: ${errorDetail(error) || 'unknown error'}`)
      }
    } else {
      log(`Kiro does not offer agent ${target} for session ${s.raw}`)
    }
    if (acp.agent) {
      acp.modeVerified = moved
      if (moved && !s.policyHash) s.policyCleared = false
      if (!moved) log(`Kiro loaded a session on agent ${current.slice(0, 80) || 'unknown'} instead of ${acp.agent.slice(0, 80)}`)
      return
    }
    if (moved) s.policyCleared = false
    else if (s.policyCleared) throw failClosed('Kiro could not return this conversation to its default agent after its supervision policy was cleared')
  }

  // Applies `supervision_instructions` from session.start / session.send (docs/integrations/runtimes.md,
  // "Optional supervision policy channel"). Absent keeps the current policy; "" clears it. A change
  // rewrites the session's agent and retires an idle worker so the next one starts on it; while a
  // turn runs the change is refused with `busy`. Changes for one conversation run one at a time.
  function applyPolicy(s, params) {
    if (params?.supervision_instructions === undefined) return Promise.resolve()
    const policy = params.supervision_instructions
    if (typeof policy !== 'string') return Promise.reject(failClosed('The supervision policy must be a string'))
    const run = async () => {
      const hash = policyDigest(policy)
      // A clear is a no-op only when the conversation is known to have no policy. After a companion
      // restart the in-memory state is empty while the session's policy agent (and the agent Kiro
      // saved for the session) may still be there, so a clear then removes it whatever memory says.
      const stale = !policy && !s.policyKnown && Boolean(s.raw) && policyAgentExists({ env, rawId: s.raw })
      if (hash === s.policyHash && !s.policyFailed && !stale) {
        if (hash) touchPolicyAgent({ env, rawId: s.raw })
        s.policyKnown = true
        return
      }
      // A policy change goes ahead of the read cap like any other non-read (loaded).
      while (s.loading || s.modeChange) {
        jumpRead(s)
        await (s.loading || s.modeChange).catch(() => {})
      }
      if (stopped) throw new Error('Kiro runtime has stopped')
      if (s.turn || s.pendingPermissions) {
        throw new RpcError('Kiro is processing a message; the supervision policy can change once it ends', 'busy', { delivered: 'none' })
      }
      if (!s.raw) throw failClosed('Kiro has no native session for this supervision policy')
      try {
        if (policy) {
          const { name } = writePolicyAgent({ env, cwd: s.cwd, rawId: s.raw, policy })
          s.policyText = policy
          s.policyHash = hash
          s.policyName = name
        } else {
          if (!removePolicyAgent({ env, rawId: s.raw })) throw failClosed('Kiro could not remove the supervision policy agent')
          // Kiro may still have the session saved on the removed agent; move it back on the next load.
          if (s.policyHash || stale) s.policyCleared = true
          s.policyText = ''
          s.policyHash = ''
          s.policyName = ''
        }
        s.policyFailed = false
        s.policyKnown = true
      } catch (error) {
        // Nothing runs on a policy that may be half applied until one is applied in full.
        s.policyFailed = true
        log(`Kiro could not apply a supervision policy: ${error?.message || String(error)}`)
        throw error
      }
      const acp = s.acp
      // A worker that may have loaded the session on a cleared policy agent is replaced as well.
      if (acp && (acp.policyHash !== s.policyHash || s.policyCleared)) await retireWorker(s, acp)
    }
    const next = (s.policyChange ?? Promise.resolve()).catch(() => {}).then(run)
    s.policyChange = next
    return next.finally(() => {
      if (s.policyChange === next) s.policyChange = undefined
    })
  }

  function policyIds() {
    const ids = new Set()
    for (const s of sessions.values()) if (s.raw && (s.policyHash || s.policyFailed)) ids.add(s.raw)
    return ids
  }

  function sweepPolicies() {
    try {
      sweepPolicyAgents({ env, activeIds: policyIds(), log })
      const removed = sweepReadonlyAgents({
        env, activeNames: new Set([...sessions.values()].map((s) => s.readonlyAgent).filter(Boolean)),
      })
      if (removed.length) log(`Kiro removed ${removed.length} unused read-only agent(s)`)
    } catch (error) {
      log(`Kiro could not sweep supervision policy agents: ${error?.message || String(error)}`)
    }
  }

  // session/set_model accepts any model ID, including one Kiro does not offer,
  // and only fails later when the next prompt runs. Check the session's own list
  // first so a bad model can never poison it.
  function adoptModels(s, value) {
    const listed = Array.isArray(value?.availableModels) ? value.availableModels : []
    const ids = listed.map((model) => model?.modelId).filter((id) => typeof id === 'string' && id)
    s.available = new Set(ids.length > 0 ? ids : catalog.map((model) => model.id))
    if (typeof value?.currentModelId === 'string' && value.currentModelId) s.model = value.currentModelId
  }

  function errorDetail(error) {
    return [error?.message, error?.rpc?.message, typeof error?.rpc?.data === 'string' ? error.rpc.data : JSON.stringify(error?.rpc?.data ?? '')]
      .filter(Boolean).join(' | ').slice(0, 300)
  }

  async function applyModel(s, acp, model) {
    if (typeof model !== 'string' || !model) return false
    if (model === s.model) return true
    if (!s.available.has(model)) return false
    try {
      await acp.call('session/set_model', { sessionId: s.raw, modelId: model })
      s.model = model
      return true
    } catch (error) {
      log(`Kiro could not switch to ${model}; using its default (${errorDetail(error) || 'unknown error'})`)
      return false
    }
  }

  function loaded(s, read = false) {
    if (s.loading) {
      // Anything but a read (a send, a start, a policy or model change) goes ahead of the read cap, and the worker
      // that load starts is kept for it rather than counted as a reading worker another read may retire.
      if (!read) {
        jumpRead(s)
        s.claimed = true
      }
      return s.loading
    }
    if (s.acp?.writable && !s.stale) {
      if (!read) promote(s.acp)
      return Promise.resolve(s.acp)
    }
    keepWorker(s)
    if (s.acp) discardWorker(s, s.acp)
    const wasStale = s.stale
    const loadUpdated = s.updated
    s.stale = false
    let token
    const restoreStale = () => {
      if (wasStale || (s.updated && (!loadUpdated || s.updated > loadUpdated))) s.stale = true
    }
    const assertOpen = () => {
      if (stopped || s.closing) {
        restoreStale()
        throw new Error(stopped ? 'Kiro runtime has stopped' : 'Kiro session is closing')
      }
    }
    s.loading = (async () => {
      if (read) token = await readSlot(s)
      // A reading worker retired to make room may still hold the session; Kiro refuses a second process.
      if (s.evicting) await s.evicting
      assertOpen()
      // A supervised conversation started here moves to its policy agent before its first
      // prompt, when Kiro has its session but may not list it yet.
      const unsaved = !s.persisted && Boolean(s.raw && s.policyHash && nativeSessions.get(s.raw) === s)
      const before = await rt.visitorRun(s.id)
      if (!s.persisted && !unsaved) await scan()
      assertOpen()
      if (!s.persisted && !unsaved) throw new RpcError('Kiro has no saved transcript for this session', 'not_found')
      // Resolve Persona's MCP before spawning: a missing server must fail the assistant
      // conversation rather than silently run it without tools.
      const mcpServers = mcpServersFor(s)
      // Kiro saved a read-only session on its read-only agent; that name wins over a missing record, so
      // the worker starts on it (and rewrites the file if it was swept) instead of a writable default.
      if (!s.readonlyAgent) {
        const saved = await savedAgentName(s.raw)
        if (saved?.startsWith(READONLY_AGENT_PREFIX)) markReadonly(s, saved)
        assertOpen()
      }
      const acp = worker(s.cwd, s, before)
      // A worker started for a read holds one of the read slots until it runs a turn or exits.
      if (token) {
        acp.readToken = token
        acp.readAt = Date.now()
      }
      s.acp = acp
      s.replay = transcript()
      // An assistant prompt carries the node's private context block; replay must hide it.
      s.replay.stripContext = s.assistant === true
      // The catalog's persisted updatedAt is the stable fallback stamp for replayed items whose
      // ACP events carry no timestamp; replay must never stamp items with the load moment.
      const fallbackMs = Date.parse(s.updated)
      if (Number.isFinite(fallbackMs)) s.replay.fallbackTs = fallbackMs
      try {
        await acp.initialize()
        let result
        try {
          result = await acp.call('session/load', { sessionId: s.raw, cwd: s.cwd, mcpServers })
          if (!result) throw new RpcError('Kiro could not load this session', 'not_found')
        } catch (error) {
          // Kiro refuses a session another kiro-cli process still holds; the raw
          // RPC error is the only place that reason appears.
          log(`Kiro could not load ${s.raw}: ${errorDetail(error) || 'unknown error'}`)
          throw error
        }
        adoptModels(s, result.models)
        await settleAgent(s, acp, result.modes)
        assertOpen()
        if (!acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected')
        restoreContextUsage(s, await savedContextUsage(s.raw))
        flush(s.replay)
        const credits = await turnCredits(s.raw)
        assertOpen()
        if (!acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected')
        if (insertCreditNotices(s.replay, credits) === false) {
          log('Kiro skipped credit notices: the saved turn count does not match the native transcript')
        }
        const previous = s.content
        const next = reconcileReplay(previous, restoreFailures(s.replay, s.failures))
        if (next !== previous) {
          if (previous) s.history = randomUUID()
          s.content = next
          publish(s, 0)
        }
        // A new worker starts on Kiro's own default; restore the model the user
        // chose on the previous one. A failure leaves the default in place.
        if (s.wantedModel && s.wantedModel !== s.model &&
            !(await applyModel(s, acp, s.wantedModel))) {
          log('Kiro could not restore the selected model')
        }
        assertOpen()
        if (!acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected')
        s.effort = effectiveEffort(s.model, s.effort)
        return acp
      } catch (error) {
        restoreStale()
        discardWorker(s, acp)
        throw error
      } finally {
        s.replay = undefined
      }
    })().finally(() => {
      s.loading = undefined
      // A send, start or model change waited on this load: the worker is theirs before a queued read can take it.
      if (s.claimed) {
        s.claimed = false
        if (s.acp) promote(s.acp)
      }
      if (token && s.acp?.readToken !== token) releaseRead(token)
      scheduleIdle(s)
    })
    return s.loading
  }

  // Reading a conversation's history starts a worker just to replay it (session/load). After a companion restart
  // the hub reads every conversation again, so at most READ_WORKERS such workers run at once: a read beyond that
  // retires the longest-idle reading worker (its content is already kept) or waits for one to finish loading.
  // A non-read on a session whose read waits jumps the queue (jumpRead) and keeps the worker its load starts.
  const readTokens = new Set()
  const readQueue = []
  // Reading workers being stopped to make room; each keeps its slot until its process is gone.
  let evicting = 0

  function evictRead() {
    let oldest
    for (const s of sessions.values()) {
      const acp = s.acp
      if (acp?.readToken && workerIdle(s) && (!oldest || acp.readAt < oldest.acp.readAt)) oldest = { s, acp }
    }
    if (!oldest) return false
    const { s, acp } = oldest
    const token = acp.readToken
    acp.readToken = undefined
    evicting++
    // The session waits for this process before another one loads it or its title is written (loaded, rename).
    const stopping = detachWorker(s, acp).finally(() => {
      evicting--
      if (s.evicting === stopping) s.evicting = undefined
      releaseRead(token)
    })
    s.evicting = stopping
    return true
  }

  function grantRead(entry) {
    const token = {}
    readTokens.add(token)
    entry.resolve(token)
  }

  function readSlot(s) {
    return new Promise((resolve) => {
      const entry = { s, resolve }
      if (stopped || readTokens.size < READ_WORKERS) return grantRead(entry)
      s.readWaiter = entry
      readQueue.push(entry)
      pumpReads()
    })
  }

  function pumpReads() {
    while (readQueue.length) {
      if (stopped || readTokens.size < READ_WORKERS) {
        const entry = readQueue.shift()
        entry.s.readWaiter = undefined
        grantRead(entry)
      } else if (readQueue.length <= evicting || !evictRead()) {
        return
      }
    }
  }

  function releaseRead(token) {
    if (token && readTokens.delete(token)) pumpReads()
  }

  // The worker is kept for a turn: it no longer counts as a reading worker.
  function promote(acp) {
    const token = acp.readToken
    acp.readToken = undefined
    releaseRead(token)
  }

  function jumpRead(s) {
    const entry = s.readWaiter
    if (!entry) return
    s.readWaiter = undefined
    readQueue.splice(readQueue.indexOf(entry), 1)
    entry.resolve(undefined)
  }

  async function content(s) {
    while (s.loading || !s.content || (s.stale && !s.turn && !s.modeChange)) {
      if (s.loading) await s.loading
      else await loaded(s, true)
    }
    return s.content.items
  }

  // Pages and pushes carry image placeholders; the original bytes come from
  // session.item or session.image on demand.
  const placeholder = (i) => i.image
    ? { ...i, image: { mime: i.image.mime, data: '', lazy: true, size: Buffer.from(i.image.data, 'base64').length } }
    : i

  async function items(params) {
    const s = await requireSession(params.session_id)
    const all = await content(s)
    return page(all.map(placeholder), params, { history: s.history, toSeq: all.length })
  }

  async function item(params) {
    const s = await requireSession(params.session_id)
    const value = (await content(s)).find((i) => i.id === params.item_id)
    if (!value) throw new RpcError('Kiro item not found', 'not_found')
    return value
  }

  async function image(params) {
    const value = await item(params)
    if (!value.image) throw new RpcError('Kiro image not found', 'not_found')
    return value.image
  }

  async function cursor(id) {
    const s = await requireSession(id)
    return { to_seq: (await content(s)).length, history: s.history }
  }

  function publish(s, fromSeq) {
    const toSeq = s.content.items.length
    s.rev++
    rt.append(s.id, {
      items: s.content.items.slice(fromSeq).map((i) => light(placeholder(i))), fromSeq, toSeq, history: s.history,
    })
    rt.sessionsChanged()
  }

  function onUpdate(s, update, envelope) {
    if (update.sessionUpdate === 'session_info_update' && update.title && !s.manualTitle) {
      s.title = update.title
      rt.sessionsChanged()
    }
    if (s.replay) {
      applyUpdate(s.replay, update, true, envelope)
      return
    }
    // Live content belongs to a prompt sent by this companion. Another attached
    // ACP viewer can receive other clients' chunks without their prompt outcome.
    const turn = s.turn
    if (!turn?.dispatched || !s.content) return
    const before = s.content.items.length
    const previous = s.content.segment
    applyUpdate(s.content, update, false, envelope)
    const segment = s.content.segment
    if (previous?.kind === 'text' && segment?.kind !== 'text') {
      turn.livePrefix = ''
      rt.streamEnd(s.id)
    }
    if (segment?.kind === 'text' && update.sessionUpdate === 'agent_message_chunk') {
      if (previous?.kind === 'text' && previous !== segment) turn.livePrefix += previous.text
      rt.stream(s.id, turn.livePrefix + segment.text)
    }
    if (s.content.items.length !== before) publish(s, before)
  }

  function allowOnce(options) {
    const allowed = options.find((option) => option.kind === 'allow_once')
    return allowed ? { outcome: 'selected', optionId: allowed.optionId } : cancelled
  }

  function denyOnce(options, reason) {
    const denied = options.find((option) => option.kind === 'reject_once') ??
      options.find((option) => option.kind === 'reject_always')
    if (!denied) return cancelled
    // ACP carries no model-visible denial text; the reason travels in the protocol's
    // extension field and in the companion log, while the reject option is the signal.
    return {
      outcome: 'selected', optionId: denied.optionId,
      ...(reason ? { _meta: { 'persona/reason': reason } } : {}),
    }
  }

  // A card's tool input: the merged request input (or Kiro's own), with a single absolute write path
  // also given as `file_path` so the hub can scope an "Always allow" to its directory (caps.keep_always).
  function cardInput(named, call, input) {
    const raw = Object.keys(input).length ? input : call.rawInput
    const scoped = withFilePath(raw, named.kind)
    return scoped !== raw ? toolInput({ ...call, rawInput: scoped })
      : Object.keys(input).length ? toolInput({ ...call, rawInput: input }) : toolInput(call)
  }

  async function askPermission(s, turn, named, call, input, options) {
    s.pendingPermissions++
    keepWorker(s)
    try {
      const response = await rt.ask({
        id: interactionId(RUNTIME, s.id, 'permission', `${turn.key}:${call.toolCallId}`), kind: 'permission', session_id: s.id,
        tool_name: toolName(named),
        tool_input: cardInput(named, call, input),
        summary: call.title,
      }, { signal: turn.abort.signal })
      if (turn.abort.signal.aborted || response?.dismiss) return cancelled
      return response?.allow ? allowOnce(options) : denyOnce(options)
    } finally {
      s.pendingPermissions = Math.max(0, s.pendingPermissions - 1)
      if (!s.turn) scheduleIdle(s)
    }
  }

  async function permission(s, params) {
    const turn = s.turn
    const call = params?.toolCall
    const options = params?.options
    if (params?.sessionId !== s.raw || !turn || turn.abort.signal.aborted || stopped || !call?.toolCallId || !Array.isArray(options)) return cancelled
    // Allow all never grants Kiro's Always: each request is answered once.
    // A read-only session's agent has no writing tool; should Kiro still ask for one, only reads pass.
    // An MCP call carries no kind (its title reads `Running: @server/tool`), so it is refused as a write.
    if (s.readonlyAgent) {
      const kind = call.kind || s.content?.activeTools.get(call.toolCallId)?.kind
      const mcp = typeof call.title === 'string' && call.title.startsWith('Running: @')
      if (isReadOnlyKind(kind) && !mcp) return allowOnce(options)
      const reason = `This session is read-only. ${toolName(kind ? { ...call, kind } : call)} may not run.`
      log(`Kiro read-only session denied a tool: ${reason}`)
      return denyOnce(options, reason)
    }
    if (!s.assistant) {
      if (s.mode === 'bypassPermissions') return allowOnce(options)
      // Kiro's permission toolCall omits `kind`; the preceding tool_call update carries it.
      const named = call.kind ? call : { ...call, kind: s.content?.activeTools.get(call.toolCallId)?.kind }
      return askPermission(s, turn, named, call, {}, options)
    }
    const tracked = s.content?.activeTools.get(call.toolCallId)
    // A sub-agent runs in a session of its own, whose requests never reach this conversation, on an agent the
    // model picks; on one with an allow list its commands run unasked. Its agent has no subagent tool; should
    // Kiro still ask (title `Spawning agent crew`, kiro-cli 3.14.0), it is refused in every mode.
    if (/^Spawning agent/i.test(call.title ?? tracked?.title ?? '')) {
      log('Kiro assistant denied a sub-agent')
      return denyOnce(options, 'Sub-agents are not available in this conversation.')
    }
    const kind = typeof call.kind === 'string' && call.kind ? call.kind : tracked?.kind
    const named = kind ? { ...call, kind } : call
    const input = Object.assign({}, objectInput(tracked?.item?.tool_input), objectInput(call.rawInput))
    const writeOp = isFileWriteCommand(kind, input)
    const command = writeOp ? undefined : shellCommand(input)
    // Persona command gates deny first, in every mode, so a gated Lark command can never
    // be run through the shell. If the tool list is unavailable the command is not
    // auto-approved; it falls through to the phone.
    if (command) {
      const ready = await shellGatesReady()
      if (turn.abort.signal.aborted || stopped || s.turn !== turn) return cancelled
      if (ready) {
        const gate = matchShellGate(command, gates.shell)
        if (gate) {
          const reason = `Use the Persona tool ${gate.name} for this command instead of the shell.`
          log(`Kiro assistant denied a gated shell command: ${reason}`)
          return denyOnce(options, reason)
        }
      }
    }
    if (s.mode === 'plan') {
      // Kinds mapped read-only here: read, search, web_extract, fetch, think.
      if (isReadOnlyKind(kind)) return allowOnce(options)
      const reason = `${READ_ONLY_REASON} ${toolName(named)} may not run.`
      log(`Kiro assistant denied a non-read-only tool: ${reason}`)
      return denyOnce(options, reason)
    }
    // Writes inside the memory directory are the assistant's own notes: never asked
    // about outside plan mode.
    if (isMemoryWrite(kind, input, s.memoryDir, s.cwd)) return allowOnce(options)
    if (s.mode === 'acceptEdits' && isWriteKind(kind)) return allowOnce(options)
    if (s.mode === 'auto' || s.mode === 'bypassPermissions') {
      // A node offering its command gate (assistant_command_gate) decides every shell command itself,
      // allowing an ungated one in bypassPermissions, as for Antigravity; the card goes to it.
      if (!isShellKind(kind) && (writeOp || !hasCommandField(input))) return allowOnce(options)
      if (!rt.nodeHas('assistant_command_gate') && command && gates.ready) return allowOnce(options)
    }
    return askPermission(s, turn, named, call, input, options)
  }

  function newPersonaID() {
    let id
    do { id = `${RUNTIME}-${randomUUID()}` } while (sessions.has(id))
    return id
  }

  // Starts still running, keyed or not (checkIdle).
  let creating = 0
  function createSession(...args) {
    creating++
    return createNative(...args).finally(() => { creating-- })
  }

  async function createNative(params, text, markDriven) {
    if (stopped) throw new Error('Kiro runtime has stopped')
    if (typeof params.cwd !== 'string' || !isAbsolute(params.cwd) ||
        !(await stat(params.cwd).catch(() => null))?.isDirectory()) {
      throw new RpcError('An existing workspace directory is required', 'invalid_params')
    }
    const cwd = resolve(params.cwd)
    const before = await rt.visitorRun(params.session_id)
    if (stopped) throw new Error('Kiro runtime has stopped')
    const startPolicy = params.supervision_instructions
    if (startPolicy !== undefined && typeof startPolicy !== 'string') throw failClosed('The supervision policy must be a string')
    const assistant = params.assistant === true || isAssistantCwd(cwd, env)
    const proposed = params.session_id
    if (proposed !== undefined && (typeof proposed !== 'string' || !personaID.test(proposed))) {
      throw new RpcError('Invalid Kiro session ID', 'invalid_params')
    }
    if (proposed !== undefined && sessions.has(proposed)) {
      throw new RpcError('The requested session ID is already in use', 'invalid_params')
    }
    // A plan start of an ordinary Agent (a read-only task, caps.readonly) runs on a read-only agent from
    // its first worker on. An assistant conversation keeps its switchable plan mode instead.
    const requestedMode = typeof params.mode === 'string' ? params.mode : params.permission_mode
    const readonly = !assistant && (requestedMode === 'plan' || params.enforce_readonly === true)
    // An assistant conversation's Persona ID must exist before session/new so Persona's
    // MCP server can be told which conversation it serves; a read-only agent is named after it.
    const personaId = proposed ?? (assistant || readonly ? newPersonaID() : undefined)
    // Bind handlers when session/new gives us the worker's native session ID.
    const s = state('', cwd, { updatedAt: now() })
    s.assistant = assistant
    // A conversation created here has no policy until one is applied.
    s.policyKnown = true
    s.id = personaId
    if (readonly) markReadonly(s, readonlyNameOf(personaId))
    const requestedModel = typeof params.model === 'string' && params.model ? params.model : ''
    // Without a requested model Kiro starts on its own default, which the launcher
    // catalog names; `--effort` has to be decided before the worker exists.
    const startModel = requestedModel || catalog.find((model) => model.default)?.id || ''
    s.effort = effectiveEffort(startModel, params.effort)
    if (assistant && ASSISTANT_MODES.includes(requestedMode)) s.mode = requestedMode
    else if (!assistant && !readonly && requestedMode === 'bypassPermissions') s.mode = 'bypassPermissions'
    if (assistant && typeof params.memory_dir === 'string' && params.memory_dir) s.memoryDir = params.memory_dir
    // Applied to this conversation's dedicated workers only; validated before anything starts.
    if (assistant) s.env = assistantEnv(params.env)
    // Resolved before the worker exists: a missing personad fails the start clearly.
    const mcpServers = mcpServersFor(s)
    const acp = worker(cwd, s, before, s.effort)
    s.acp = acp
    let identitySaved = false
    let modeSaved = false
    try {
      await acp.initialize()
      const result = await acp.call('session/new', { cwd, mcpServers })
      if (typeof result?.sessionId !== 'string' || !nativeID.test(result.sessionId) || nativeSessions.has(result.sessionId)) {
        throw new Error('Kiro ACP returned an invalid or duplicate session ID')
      }
      // The session must be on the read-only agent before anything is sent to it.
      if (readonly) {
        if (result.modes?.currentModeId !== s.readonlyAgent) {
          throw readonlyUnsupported('Kiro did not start this session on its read-only agent')
        }
        acp.modeVerified = true
      }
      if (assistant) {
        if (result.modes?.currentModeId !== ASSISTANT_AGENT) {
          throw new RpcError('Kiro did not start this conversation on the agent that asks Persona before writes', 'unsupported', { delivered: 'none' })
        }
        acp.modeVerified = true
      }
      s.raw = result.sessionId
      s.id = personaId ?? `${RUNTIME}-${s.raw}`
      if (sessions.has(s.id)) throw new Error('Kiro ACP returned a conflicting session ID')
      if (!personaId) tellWorker(s, acp.child?.pid)
      // Reserve the binding before the async write, but publish the row only after it is durable.
      s.starting = true
      nativeSessions.set(s.raw, s)
      sessions.set(s.id, s)
      await saved.save(s.raw, s.id, { assistant: s.assistant, readonly: Boolean(s.readonlyAgent) })
      identitySaved = true
      void savedModes.set(s.raw, s.mode)
      modeSaved = true
      if (stopped || acp.closed) throw new Error('Kiro ACP disconnected during startup')
      s.content = transcript()
      adoptModels(s, result.models)
      const wanted = typeof params.model === 'string' ? params.model : ''
      if (wanted) {
        if (await applyModel(s, acp, wanted)) s.wantedModel = wanted
        else log('Kiro does not offer the requested model; using its default')
      }
      if (stopped || !acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected during startup')
      // A model that cannot switch leaves the session on Kiro's default, whose
      // efforts may differ from the requested model's.
      if (s.effort && !effortsFor(s.wantedModel || s.model)?.includes(s.effort)) s.effort = ''
      s.startedHere = true
      // The native ID exists only after session/new, so a supervised start writes its policy
      // agent now and reloads the session on it in a fresh worker before the row is published.
      if (startPolicy) {
        await applyPolicy(s, { supervision_instructions: startPolicy })
        const next = await loaded(s)
        if (stopped) throw new Error('Kiro runtime has stopped')
        if (!policyReady(s, next)) {
          discardWorker(s, next)
          throw failClosed('Kiro did not start this conversation on its supervision policy agent')
        }
      }
      s.starting = false
      markDriven?.(s.id)
      if (text || imageBlocks(params.images).length) {
        await begin(s, text, params.client_msg_id, params.images, {
          context: s.assistant ? params.context : undefined,
        })
      }
      if (params.client_msg_id) {
        startClients.set(params.client_msg_id, s.id)
        if (startClients.size > 500) startClients.delete(startClients.keys().next().value)
      }
      rt.sessionsChanged()
      return { session: row(s) }
    } catch (error) {
      keepWorker(s)
      const hadSession = sessions.get(s.id) === s
      const wasPublished = hadSession && !s.starting
      if (hadSession) sessions.delete(s.id)
      if (nativeSessions.get(s.raw) === s) nativeSessions.delete(s.raw)
      const rollback = []
      if (identitySaved) rollback.push(saved.remove(s.raw).catch(() => log('Could not remove a rolled-back Kiro session identity')))
      if (modeSaved) rollback.push(savedModes.remove(s.raw))
      tellWorker(s, 0)
      if (wasPublished && !stopped) rt.sessionsChanged()
      if (s.raw && (s.policyHash || s.policyFailed)) removePolicyAgent({ env, rawId: s.raw })
      if (s.readonlyAgent) removeReadonlyAgent({ env, name: s.readonlyAgent })
      if (rollback.length) await Promise.all(rollback)
      await acp.stop()
      if (s.acp && s.acp !== acp) await s.acp.stop()
      throw error
    }
  }

  async function start(params, markDriven) {
    if (params.resume || (params.launcher && params.launcher !== RUNTIME)) {
      throw new RpcError('Select a Kiro session or the Kiro launcher', 'unsupported')
    }
    const text = promptText(params.prompt, true)
    if (params.session_id !== undefined && (typeof params.session_id !== 'string' || !personaID.test(params.session_id))) {
      throw new RpcError('Invalid Kiro session ID', 'invalid_params')
    }
    const normalizedCwd = typeof params.cwd === 'string' && isAbsolute(params.cwd) ? resolve(params.cwd) : params.cwd
    const existingId = params.session_id || (params.client_msg_id ? startClients.get(params.client_msg_id) : undefined)
    const previous = existingId ? sessions.get(existingId) : undefined
    if (previous && !previous.starting) {
      if (!previous.startedHere || previous.cwd !== normalizedCwd) {
        throw new RpcError('The requested session ID is already in use', 'invalid_params')
      }
      return { session: row(previous) }
    }
    const key = params.session_id || params.client_msg_id
    if (!key) return createSession(params, text, markDriven)
    const active = starts.get(key)
    if (active) {
      if (active.cwd !== normalizedCwd) throw new RpcError('The requested session ID is already in use', 'invalid_params')
      return active.promise
    }
    const promise = createSession(params, text, markDriven).finally(() => {
      if (starts.get(key)?.promise === promise) starts.delete(key)
    })
    starts.set(key, { cwd: normalizedCwd, promise })
    return promise
  }

  // The chat switches permission mode and model on a session that already
  // exists. Reasoning effort is chosen when the session starts, so a request to
  // change it in a running chat is refused rather than silently ignored.
  async function modes({ session_id, permission_mode, model, effort, env: snapshot }) {
    const s = await requireSession(session_id)
    if (stopped) throw new Error('Kiro runtime has stopped')
    if (s.assistant) {
      const next = assistantEnv(snapshot)
      if (next) s.env = next
    }
    if (s.turn) throw new RpcError('Kiro is processing a message', 'turn_running')
    // Validate everything before changing anything, so a refused request leaves the session as it was.
    if (effort && effort !== sessionEffort(s)) {
      throw new RpcError('Kiro reasoning effort can only be chosen when starting a session', 'unsupported')
    }
    if (permission_mode) {
      // A read-only task stays read-only for its whole life, as Claude's read-only dispatches do.
      if (s.readonlyAgent && permission_mode !== 'plan') {
        throw new RpcError('This Kiro session is read-only; its permission mode cannot change', 'unsupported')
      }
      const allowed = s.readonlyAgent ? ['plan'] : s.assistant ? ASSISTANT_MODES : PERMISSION_MODES
      if (!allowed.includes(permission_mode)) {
        throw new RpcError(s.assistant
          ? 'Kiro assistant supports default, acceptEdits, auto, plan and bypassPermissions only'
          : 'Kiro supports Launcher default and Allow all only', 'unsupported')
      }
    }
    if (typeof model === 'string' && model) {
      const acp = await loaded(s)
      while (s.modeChange) await s.modeChange
      if (stopped) throw new Error('Kiro runtime has stopped')
      if (s.turn) throw new RpcError('Kiro is processing a message', 'turn_running')
      if (!acp.writable || s.acp !== acp) throw new Error('Kiro ACP disconnected')
      keepWorker(s)
      let finishMode
      const switching = new Promise((resolve) => { finishMode = resolve })
      s.modeChange = switching
      try {
        if (!(await applyModel(s, acp, model))) {
          throw new RpcError('Kiro does not offer this model', 'invalid_params')
        }
        if (stopped) throw new Error('Kiro runtime has stopped')
        s.wantedModel = model
        s.effort = effectiveEffort(s.model, s.effort)
        if (permission_mode) setMode(s, permission_mode)
      } finally {
        if (s.modeChange === switching) s.modeChange = undefined
        finishMode()
        scheduleIdle(s)
      }
    } else if (permission_mode) {
      while (s.modeChange) await s.modeChange
      if (stopped) throw new Error('Kiro runtime has stopped')
      if (s.turn) throw new RpcError('Kiro is processing a message', 'turn_running')
      setMode(s, permission_mode)
    }
    rt.sessionsChanged()
    scheduleIdle(s)
  }

  async function models({ refresh } = {}) {
    if (refresh) {
      try {
        const listed = await listModels({ bin: executable, env: childEnv(env) })
        if (listed.length > 0) {
          catalog = listed
          rt.launchersChanged(launcherList(catalog))
        }
      } catch {
        log('Could not list Kiro models')
      }
    }
    return { models: catalog }
  }

  async function send(params) {
    const images = imageBlocks(params.images)
    const text = promptText(params.text, images.length > 0)
    const s = await requireSession(params.session_id)
    let mode
    let memoryDir
    if (s.assistant) {
      const requested = typeof params.mode === 'string' ? params.mode : params.permission_mode
      if (typeof requested === 'string' && requested) {
        if (!ASSISTANT_MODES.includes(requested)) {
          throw new RpcError('Kiro assistant does not support this permission mode', 'invalid_params')
        }
        mode = requested
      }
      if (typeof params.memory_dir === 'string' && params.memory_dir) memoryDir = params.memory_dir
      // The newest snapshot is used by the next worker; a running one keeps its environment.
      const next = assistantEnv(params.env)
      if (next) s.env = next
    }
    // The policy goes on the session's own agent, never into the message.
    await applyPolicy(s, params)
    await begin(s, text, params.client_msg_id, params.images, {
      context: s.assistant ? params.context : undefined, mode, memoryDir,
    })
  }

  function seen(s, key) {
    return key && (s.seen.has(key) || s.content?.items.some((item) => item.client_msg_id === key))
  }

  async function begin(s, text, key, images, options = {}) {
    if (seen(s, key)) return
    const blocks = imageBlocks(images)
    const context = typeof options.context === 'string' && options.context.trim() ? options.context : ''
    // The model reads the context before the user's text (docs/integrations/runtimes.md), then the images.
    const prompt = [...(context ? [{ type: 'text', text: context }] : []), ...(text ? [{ type: 'text', text }] : []), ...blocks]
    if (prompt.length === 0) throw new RpcError('A message is required', 'invalid_params')
    if (s.turn) throw new RpcError('Kiro is already processing a message', 'turn_running', { delivered: 'none' })
    if (options.mode && !(s.assistant ? ASSISTANT_MODES : PERMISSION_MODES).includes(options.mode)) {
      throw new RpcError('Kiro does not support this permission mode', 'invalid_params')
    }
    keepWorker(s)
    let settle
    const turn = { key: key || randomUUID(), abort: new AbortController(), livePrefix: '',
      done: new Promise((resolve) => { settle = resolve }) }
    s.turn = turn
    s.turnError = undefined
    rt.sessionsChanged()
    const signal = turn.abort.signal
    const notDelivered = () => new RpcError('Kiro did not receive the message', 'not_delivered', { delivered: 'none' })
    let cancelWait
    const interrupted = new Promise((_, reject) => {
      cancelWait = () => reject(notDelivered())
      signal.addEventListener('abort', cancelWait, { once: true })
    })
    const release = () => {
      s.turn = undefined
      scheduleIdle(s)
      rt.sessionsChanged()
      settle()
    }
    try {
      while (s.modeChange) {
        await Promise.race([s.modeChange, interrupted])
        if (signal.aborted || stopped) throw notDelivered()
      }
      do {
        turn.acp = await Promise.race([loaded(s), interrupted])
        if (signal.aborted || !turn.acp.writable || stopped) throw notDelivered()
      } while (s.stale)
      if (!policyReady(s, turn.acp)) {
        // Retire the worker so the next input starts over on the current policy.
        discardWorker(s, turn.acp)
        if (s.readonlyAgent) throw readonlyUnsupported('Kiro could not run this session on its read-only agent')
        if (!s.policyHash && !s.policyFailed && turn.acp.agent === ASSISTANT_AGENT) {
          throw new RpcError('Kiro could not run this conversation on the agent that asks Persona before writes', 'unsupported', { delivered: 'none' })
        }
        throw failClosed('Kiro could not run this conversation on its supervision policy')
      }
      // Loading may have restored the ID from a previously failed turn.
      if (seen(s, key)) return release()
      // Read the session's earlier credits before this turn lands in the file, so the
      // notice can show the session total without double counting the current turn.
      turn.creditBefore = await previousCredits(s.raw)
      if (signal.aborted || !turn.acp.writable || stopped) throw notDelivered()
      if (options.mode) setMode(s, options.mode)
      if (options.memoryDir) s.memoryDir = options.memoryDir
      if (key) s.seen.add(key)
      if (s.seen.size > 500) s.seen.delete(s.seen.values().next().value)
      const from = s.content.items.length
      turn.from = from
      // Images render before the text they arrived with; the message's client ID sits on
      // its leading item (the first image, else the text), so a replay can restore it.
      const entries = [
        ...blocks.map((block) => ({ role: 'user', kind: 'image', image: { mime: block.mimeType, data: block.data } })),
        ...(text ? [{ role: 'user', kind: 'text', text }] : []),
      ]
      entries.forEach((entry, index) => {
        addItem(s.content, index === 0 && key ? { ...entry, client_msg_id: key } : entry)
      })
      s.updated = now()
      publish(s, from)
      promote(turn.acp)
      const answer = turn.acp.call('session/prompt', { sessionId: s.raw, prompt }, 0)
      turn.dispatched = true
      void finish(s, turn, answer).then(settle, () => {
        log('Could not publish the final Kiro turn state')
        settle()
      })
    } catch (error) {
      release()
      throw error
    } finally {
      signal.removeEventListener('abort', cancelWait)
    }
  }

  async function finish(s, turn, prompt) {
    let stopReason
    try { stopReason = (await prompt)?.stopReason } catch {}
    turn.abort.abort()
    const from = s.content.items.length
    flush(s.content)
    s.content.activeTools.clear()
    // These transcript markers are localized by the hub.
    if (stopReason === 'cancelled') {
      addItem(s.content, { role: 'system', kind: 'notice', text: '已中断' })
    } else if (stopReason !== 'end_turn') {
      s.turnError = '出错了'
      addItem(s.content, { role: 'system', kind: 'notice', text: s.turnError })
      if (!turn.acp.writable) {
        // Retain the dispatched turn locally until a fresh native replay can tell
        // whether Kiro had saved its input before the disconnect.
        // Only unsaved user text occupies no native position; an image-only failure
        // adds items to the transcript but never a native user-text turn.
        const localOnly = s.failures
          .filter((failure) => !failure.persisted)
          .reduce((n, failure) => n + failure.items.filter(isUserText).length, 0)
        const userIndex = s.content.items.slice(0, turn.from).filter(isUserText).length - localOnly
        s.failures.push({ userIndex, items: s.content.items.slice(turn.from) })
      }
    }
    const credit = turn.credit
    if (stopReason === 'end_turn' && credit > 0) {
      const total = Number.isFinite(turn.creditBefore) ? turn.creditBefore + credit : undefined
      addItem(s.content, { role: 'system', kind: 'notice', text: creditNotice(credit, total) })
    }
    if (stopReason === 'end_turn' && Number.isFinite(turn.contextPercent)) {
      s.contextPercent = turn.contextPercent
      s.contextModel = s.model
    }
    s.turn = undefined
    s.status = stopReason ? 'done' : 'offline'
    s.updated = now()
    rt.streamEnd(s.id)
    publish(s, from)
    scheduleIdle(s)
    if (turn.acp) void refreshUsage(s, turn.acp)
  }

  async function interrupt({ session_id }) {
    const s = await requireSession(session_id)
    const turn = s.turn
    if (!turn) return { settled: true }
    turn.abort.abort()
    if (!turn.dispatched) {
      await turn.done
      return
    }
    turn.acp.notify('session/cancel', { sessionId: s.raw })
    const timeout = new AbortController()
    try {
      await Promise.race([
        turn.done,
        delay(CANCEL_TIMEOUT, undefined, { signal: timeout.signal, ref: false }).then(() => {
          throw new RpcError('Kiro has not confirmed that the turn ended', 'timeout')
        }),
      ])
      return { settled: true }
    } finally {
      timeout.abort()
    }
  }

  // Kiro lists a session under the `title` at the top of its session file, and a process holding the session writes
  // its own copy back with each save (kiro-cli 3.14.0), so a rename is written only while no worker holds it. Only that
  // top-level value is replaced: the rest of the file stays exactly as Kiro wrote it.
  function replaceTopLevelTitle(text, encodedTitle) {
    const parsed = JSON.parse(text)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error('unexpected session file layout')
    const ws = (i) => {
      while (i < text.length && ' \t\r\n'.includes(text[i])) i++
      return i
    }
    const strEnd = (i) => {
      for (i++; i < text.length; i++) {
        if (text[i] === '\\') i++
        else if (text[i] === '"') return i + 1
      }
      throw new Error('unexpected session file layout')
    }
    const valEnd = (i) => {
      if (text[i] === '"') return strEnd(i)
      if (text[i] === '{' || text[i] === '[') {
        let depth = 0
        for (; i < text.length; i++) {
          if (text[i] === '"') i = strEnd(i) - 1
          else if (text[i] === '{' || text[i] === '[') depth++
          else if ((text[i] === '}' || text[i] === ']') && --depth === 0) return i + 1
        }
        throw new Error('unexpected session file layout')
      }
      while (i < text.length && !' \t\r\n,}]'.includes(text[i])) i++
      return i
    }
    let i = ws(0)
    if (text[i] !== '{') throw new Error('unexpected session file layout')
    const open = i + 1
    i = ws(open)
    if (text[i] === '}') return `${text.slice(0, open)}"title":${encodedTitle}${text.slice(open)}`
    let span
    while (i < text.length && text[i] !== '}') {
      const keyEnd = strEnd(i)
      const key = JSON.parse(text.slice(i, keyEnd))
      i = ws(keyEnd)
      if (text[i] !== ':') throw new Error('unexpected session file layout')
      const start = ws(i + 1)
      const end = valEnd(start)
      if (key === 'title') span = [start, end]
      i = ws(end)
      if (text[i] === ',') i = ws(i + 1)
    }
    return span
      ? `${text.slice(0, span[0])}${encodedTitle}${text.slice(span[1])}`
      : `${text.slice(0, open)}"title":${encodedTitle},${text.slice(open)}`
  }

  function saveTitle(s) {
    if (!s.titleUnsaved || s.acp || s.loading) return s.titleSaving ?? Promise.resolve()
    if (s.titleSaving) {
      return s.titleSaving.catch(() => {}).then(() => saveTitle(s))
    }
    s.titleUnsaved = false
    const saving = (async () => {
      const file = join(nativeSessionsDir, s.raw + '.json')
      const expected = s.manualTitle
      const title = JSON.stringify(expected)
      try {
        const text = await readFile(file, 'utf8')
        const next = replaceTopLevelTitle(text, title)
        if (JSON.parse(next).title !== expected) throw new Error('unexpected session file layout')
        const temporary = file + '.' + randomUUID() + '.tmp'
        try {
          await writeFile(temporary, next)
          await move(temporary, file)
        } finally {
          await rm(temporary, { force: true })
        }
      } catch (error) {
        s.titleUnsaved = true
        if (error?.code === 'ENOENT') return
        log(`Kiro could not save the title of session ${s.raw}: ${error?.message || String(error)}`)
        throw new RpcError('Kiro could not save the new title', 'internal')
      }
      // A worker that started meanwhile loaded the old title and will write it back.
      if (s.acp || s.loading) s.titleUnsaved = true
    })().finally(() => {
      if (s.titleSaving === saving) s.titleSaving = undefined
    })
    s.titleSaving = saving
    return saving
  }

  async function rename({ session_id, title }) {
    const s = await requireSession(session_id)
    const name = [...String(title ?? '').replace(/\s+/g, ' ').trim()].slice(0, 1000).join('').trim()
    if (!name) return
    s.title = s.manualTitle = name
    s.titleUnsaved = true
    rt.sessionsChanged()
    if (s.acp && workerIdle(s)) await retireWorker(s, s.acp)
    if (s.evicting) await s.evicting
    await saveTitle(s)
  }

  // Closing ends a running turn (not a refusal) and the worker, and clears the supervision policy (runtimes.md,
  // "Optional supervision policy channel") and the read-only agent file. Kiro keeps the transcript: the row stays,
  // and the next message continues the conversation, rewriting the read-only agent first.
  async function close({ session_id }) {
    const s = await requireSession(session_id)
    s.closing = (s.closing ?? 0) + 1
    try {
      const turn = s.turn
      turn?.abort.abort()
      if (s.acp) await retireWorker(s, s.acp)
      while (s.loading) {
        jumpRead(s)
        await s.loading.catch(() => {})
      }
      await turn?.done
      if (s.acp) await retireWorker(s, s.acp)
      if (s.evicting) await s.evicting
      await applyPolicy(s, { supervision_instructions: '' })
      if (s.acp) await retireWorker(s, s.acp)
      if (s.readonlyAgent) removeReadonlyAgent({ env, name: s.readonlyAgent })
      s.status = 'idle'
      rt.sessionsChanged()
    } finally {
      s.closing = Math.max(0, (s.closing ?? 1) - 1)
    }
  }

  // runtime.check_idle (the node's planned switches): a start in flight is left out of the session list, and a policy
  // or model change shows on no row.
  function checkIdle() {
    return !creating && ![...sessions.values()].some((s) => s.starting || s.policyChange || s.modeChange || s.pendingPermissions)
  }

  return {
    async start() {
      await Promise.all([saved.load(), savedModes.load()])
      await scan()
      if (stopped) return
      try {
        const listed = await listModels({ bin: executable, env: childEnv(env) })
        if (stopped) return
        if (listed.length > 0) {
          catalog = listed
          rt.launchersChanged(launcherList(catalog))
        }
      } catch {
        log('Could not list Kiro models')
      }
      if (stopped) return
      rt.start()
      sweepPolicies()
      policyTimer = setInterval(sweepPolicies, POLICY_SWEEP_MS)
      policyTimer.unref()
      scanTimer = setInterval(() => {
        void scan().catch(() => log('Could not refresh Kiro sessions'))
      }, scanMs)
      scanTimer.unref()
    },
    stop() {
      return stopping ??= (async () => {
        stopped = true
        clearInterval(scanTimer)
        clearInterval(policyTimer)
        // Waiting reads go on and fail on the stopped runtime rather than hang.
        pumpReads()
        rt.stop()
        for (const s of sessions.values()) {
          keepWorker(s)
          s.turn?.abort.abort()
        }
        await Promise.all([...workers].map((acp) => acp.stop()))
        await savedModes.saved()
      })()
    },
  }
}
