import { test } from 'node:test'
import assert from 'node:assert/strict'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { recordAssistant } from '../lib/assistant.js'
import { createPiHost } from '../lib/pi.js'

function sessionManager(id, cwd = '/w/app') {
  const sm = {
    entries: [],
    leaf: null,
    getSessionId: () => id,
    getSessionFile: () => `/pi/sessions/${id}.jsonl`,
    getCwd: () => cwd,
    getSessionName: () => '',
    getEntries: () => sm.entries,
    getBranch: () => sm.entries,
    appendCustomEntry(customType, data) {
      sm.append({ type: 'custom', id: `c${sm.entries.length}`, parentId: sm.leaf, customType, data })
    },
    append(e) {
      sm.entries = [...sm.entries, e]
      sm.leaf = e.id
    },
  }
  return sm
}

function piSession(id, { hasUI = true } = {}) {
  const handlers = new Map()
  const sm = sessionManager(id)
  let confirmGate = null
  const ui = {
    confirms: 0,
    confirmAnswer: true,
    setGate(promise) { confirmGate = promise },
  }
  const ac = new AbortController()
  const ctx = {
    sessionManager: sm,
    mode: 'tui',
    hasUI,
    model: { provider: 'test', id: 'model-x', name: 'Model X' },
    scopedModels: [],
    thinkingLevel: '',
    modelRegistry: { find: () => ctx.model, getAvailable: () => [ctx.model], hasConfiguredAuth: () => true },
    get signal() { return ac.signal },
    abort() { ac.abort() },
    ui: {
      confirm: async () => {
        ui.confirms++
        if (confirmGate) {
          const g = confirmGate
          confirmGate = null
          return await g
        }
        return ui.confirmAnswer
      },
    },
  }
  const pi = {
    on(event, fn) { (handlers.get(event) ?? handlers.set(event, []).get(event)).push(fn) },
    registerTool() {},
    async sendUserMessage() {},
    setSessionName() {},
    async setModel() { return true },
    getThinkingLevel() { return '' },
    setThinkingLevel() {},
    appendEntry(customType, data) { sm.appendCustomEntry(customType, data) },
  }
  const fire = async (event, e = {}) => {
    let out
    for (const fn of handlers.get(event) ?? []) out = await fn(e, ctx)
    return out
  }
  return { sm, ctx, pi, ui, fire }
}

async function setup(t, opts = {}) {
  const n = await startFakeNode(t, { strict: false })
  const host = createPiHost(
    { pid: 7701, web: false },
    { socketPath: n.path, retryMs: 20, pushDelayMs: 5, answerFirst: opts.answerFirst ?? 'phone', approve: ['bash'], ...opts },
  )
  t.after(() => host.stop())
  return { n, host }
}

test('approval() re-checks assistant retirement and bypassPermissions->default downgrade after rt.tools()', async (t) => {
  const { n, host } = await setup(t, { answerFirst: 'phone' })

  // Case A: session retired while rt.tools() is in flight in bypassPermissions mode.
  const sRetired = piSession('asst-retire-mid-tools')
  host.register(sRetired.pi)
  await sRetired.fire('session_start')
  await n.ready
  await until('hub connected', () => host.runtime.hubConnected)

  recordAssistant(sRetired.sm, { assistant: true, permission_mode: 'bypassPermissions' })
  let retiredOnTools = false
  Object.defineProperty(n, 'tools', {
    get() {
      if (!retiredOnTools) {
        retiredOnTools = true
        recordAssistant(sRetired.sm, { assistant: true, closed: true })
      }
      return []
    },
    configurable: true,
  })

  const retiredResult = await sRetired.fire('tool_call', { toolName: 'bash', toolCallId: 'tc-1', input: { command: 'pwd' } })
  assert.equal(retiredResult?.block, true, 'tool call must block when session is retired during rt.tools()')
  assert.match(retiredResult?.reason ?? '', /retired/i)

  // Case B: session downgraded bypassPermissions -> default while rt.tools() is in flight.
  const sDowngrade = piSession('asst-downgrade-mid-tools')
  host.register(sDowngrade.pi)
  await sDowngrade.fire('session_start')
  recordAssistant(sDowngrade.sm, { assistant: true, permission_mode: 'bypassPermissions' })

  let downgradedOnTools = false
  Object.defineProperty(n, 'tools', {
    get() {
      if (!downgradedOnTools) {
        downgradedOnTools = true
        recordAssistant(sDowngrade.sm, { assistant: true, permission_mode: 'default' })
      }
      return []
    },
    configurable: true,
  })
  n.resolve = () => ({ allow: false, message: 'denied after downgrade' })

  const downgradeResult = await sDowngrade.fire('tool_call', { toolName: 'bash', toolCallId: 'tc-2', input: { command: 'pwd' } })
  assert.equal(downgradeResult?.block, true, 'downgrade during rt.tools() must force approval instead of bypassing')
  assert.equal(n.asked.length, 1, 'phone confirmation must be requested after downgrade to default')
})

test('approval() fails closed when session retires while waiting on phone card or local dialog', async (t) => {
  const { n, host } = await setup(t, { answerFirst: 'phone' })

  // Case A: retired while phone ask is pending, then phone replies allow + always.
  const sPhone = piSession('asst-retire-phone')
  host.register(sPhone.pi)
  await sPhone.fire('session_start')
  await n.ready
  await until('hub connected', () => host.runtime.hubConnected)

  n.tools = []
  recordAssistant(sPhone.sm, { assistant: true, permission_mode: 'default' })
  const phoneGate = Promise.withResolvers()
  n.resolve = async () => await phoneGate.promise

  const phoneCall = sPhone.fire('tool_call', { toolName: 'bash', toolCallId: 'tc-phone', input: { command: 'pwd' } })
  await until('phone asked', () => n.asked.length === 1)
  recordAssistant(sPhone.sm, { assistant: true, closed: true })
  phoneGate.resolve({ allow: true, always: true })

  const phoneResult = await phoneCall
  assert.equal(phoneResult?.block, true, 'approval must fail closed when session retires during phone card wait')
  assert.match(phoneResult?.reason ?? '', /retired/i)
  assert.equal(
    sPhone.sm.getEntries().some((e) => e.customType === 'persona-allow'),
    false,
    'retired session must not record an always-allow grant from a stale card',
  )

  // Case B: retired while local ui.confirm dialog is pending, then dialog clicks Allow.
  const { n: n2, host: host2 } = await setup(t, { answerFirst: 'local' })
  const sLocal = piSession('asst-retire-local', { hasUI: true })
  host2.register(sLocal.pi)
  await sLocal.fire('session_start')
  await n2.ready
  await until('hub2 connected', () => host2.runtime.hubConnected)

  n2.tools = []
  recordAssistant(sLocal.sm, { assistant: true, permission_mode: 'default' })
  const localGate = Promise.withResolvers()
  sLocal.ui.setGate(localGate.promise)

  const localCall = sLocal.fire('tool_call', { toolName: 'bash', toolCallId: 'tc-local', input: { command: 'pwd' } })
  await until('local confirm opened', () => sLocal.ui.confirms === 1)
  recordAssistant(sLocal.sm, { assistant: true, closed: true })
  localGate.resolve(true)

  const localResult = await localCall
  assert.equal(localResult?.block, true, 'approval must fail closed when session retires during local dialog wait')
  assert.match(localResult?.reason ?? '', /retired/i)
})

test('seeded interleaving: concurrent retirement and mode tightening across approval() async points always fail closed', async (t) => {
  // Deterministic PRNG (mulberry32).
  let seed = 0x6a09e667
  const nextRand = () => {
    seed = (seed + 0x6d2b79f5) | 0
    let z = Math.imul(seed ^ (seed >>> 15), 1 | seed)
    z ^= z + Math.imul(z ^ (z >>> 7), 61 | z)
    return ((z ^ (z >>> 14)) >>> 0) / 4294967296
  }

  for (let round = 0; round < 12; round++) {
    const mode = nextRand() < 0.5 ? 'bypassPermissions' : 'default'
    const answerFirst = nextRand() < 0.5 ? 'phone' : 'local'
    const mutation = Math.floor(nextRand() * 3) // 0=retire_tools, 1=downgrade_tools, 2=retire_prompt
    const { n, host } = await setup(t, { answerFirst })
    const s = piSession(`seeded-approval-${round}`, { hasUI: answerFirst === 'local' })
    host.register(s.pi)
    await s.fire('session_start')
    await n.ready
    await until(`round ${round} hub`, () => host.runtime.hubConnected)

    recordAssistant(s.sm, { assistant: true, permission_mode: mode })
    let toolsTriggered = false
    Object.defineProperty(n, 'tools', {
      get() {
        if (!toolsTriggered) {
          toolsTriggered = true
          if (mutation === 0) recordAssistant(s.sm, { assistant: true, closed: true })
          else if (mutation === 1 && mode === 'bypassPermissions') recordAssistant(s.sm, { assistant: true, permission_mode: 'default' })
        }
        return []
      },
      configurable: true,
    })

    if (mutation === 2 && mode === 'default') {
      if (answerFirst === 'phone') {
        n.resolve = async () => {
          recordAssistant(s.sm, { assistant: true, closed: true })
          return { allow: true }
        }
      } else {
        const g = Promise.withResolvers()
        s.ui.setGate(g.promise)
        const pending = s.fire('tool_call', { toolName: 'bash', toolCallId: `tc-s-${round}`, input: { command: 'pwd' } })
        await until(`round ${round} dialog`, () => s.ui.confirms === 1)
        recordAssistant(s.sm, { assistant: true, closed: true })
        g.resolve(true)
        const res = await pending
        assert.equal(res?.block, true, `round ${round}: retired during local dialog must block`)
        host.stop()
        continue
      }
    } else {
      n.resolve = () => ({ allow: false })
      s.ui.confirmAnswer = false
    }

    const res = await s.fire('tool_call', { toolName: 'bash', toolCallId: `tc-s-${round}`, input: { command: 'pwd' } })
    if (mutation === 0) {
      assert.equal(res?.block, true, `round ${round}: retired during rt.tools() must block`)
    } else if (mutation === 1 && mode === 'bypassPermissions') {
      assert.equal(res?.block, true, `round ${round}: downgraded bypass->default during rt.tools() must not bypass`)
    } else if (mutation === 2 && mode === 'default') {
      assert.equal(res?.block, true, `round ${round}: retired during phone prompt must block`)
    }
    host.stop()
  }
})
