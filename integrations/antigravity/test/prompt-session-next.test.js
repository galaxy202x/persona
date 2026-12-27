import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createPromptRetries, PromptSession } from '../lib/prompt-session.js'

async function openPromptSession() {
  let release
  const acp = {
    proc: {},
    prompt(_sessionId, _blocks, options) {
      options.onSent?.()
      return new Promise((resolve) => { release = resolve })
    },
  }
  const session = new PromptSession(acp, 's1')
  const run = session.run([{ type: 'text', text: 'hold' }], {
    cancelled: () => false,
    continuing: false,
    stopSteering: () => {},
    drain: () => false,
  })
  session.settle()
  assert.deepEqual(await run, { semantic: true })
  assert.equal(session.open, true)
  return { session, close: () => release({ stopReason: 'end_turn' }) }
}

test('next immediately returns a compatible queued entry after expiring and shifting an incompatible head', { timeout: 1_500 }, async () => {
  const { session, close } = await openPromptSession()
  try {
    const first = { id: 'incompatible', compatible: false }
    const second = { id: 'compatible', compatible: true }
    const queue = [first, second]
    const expired = []
    const next = await session.next(() => queue[0], {
      abandoned: () => false,
      ready: () => true,
      compatible: (entry) => entry.compatible,
      timeoutMs: 15,
      expired: (entry) => {
        expired.push(entry.id)
        if (queue[0] === entry) queue.shift()
      },
    })
    assert.deepEqual(expired, ['incompatible'])
    assert.equal(next, second)
  } finally {
    close()
  }
})

test('next arms a fresh deadline for a newly promoted incompatible head after expiring the previous head', { timeout: 1_500 }, async () => {
  const { session, close } = await openPromptSession()
  try {
    const first = { id: 'incompat-1', compatible: false }
    const second = { id: 'incompat-2', compatible: false }
    const third = { id: 'compat-3', compatible: true }
    const queue = [first, second, third]
    const expired = []
    const next = await session.next(() => queue[0], {
      abandoned: () => false,
      ready: () => true,
      compatible: (entry) => entry.compatible,
      timeoutMs: 15,
      expired: (entry) => {
        expired.push(entry.id)
        if (queue[0] === entry) queue.shift()
      },
    })
    assert.deepEqual(expired, ['incompat-1', 'incompat-2'])
    assert.equal(next, third)
  } finally {
    close()
  }
})

test('next exits immediately when expiring the head marks the queue abandoned', { timeout: 1_500 }, async () => {
  const { session, close } = await openPromptSession()
  try {
    const first = { id: 'incompatible', compatible: false }
    let abandoned = false
    const expired = []
    const next = await session.next(() => first, {
      abandoned: () => abandoned,
      ready: () => true,
      compatible: (entry) => entry.compatible,
      timeoutMs: 15,
      expired: (entry) => {
        expired.push(entry.id)
        abandoned = true
      },
    })
    assert.deepEqual(expired, ['incompatible'])
    assert.equal(next, undefined)
  } finally {
    close()
  }
})

test('next expires an unshifted incompatible head once and parks until the prompt closes', { timeout: 1_500 }, async () => {
  const { session, close } = await openPromptSession()
  const first = { id: 'retained', compatible: false }
  const expired = []
  let resolveExpired
  const expiredOnce = new Promise((resolve) => { resolveExpired = resolve })
  const waiting = session.next(() => first, {
    abandoned: () => false,
    ready: () => true,
    compatible: (entry) => entry.compatible,
    timeoutMs: 15,
    expired: (entry) => {
      expired.push(entry.id)
      resolveExpired()
    },
  })
  await expiredOnce
  await new Promise((resolve) => setTimeout(resolve, 40))
  assert.deepEqual(expired, ['retained'], 'retained head must expire once without spinning')
  close()
  const next = await waiting
  assert.equal(next, first)
})

test('retryPrompt does not replay a turn whose exported step failed or cancelled with a CORTEX_STEP_STATUS_* enum', async () => {
  for (const status of ['CORTEX_STEP_STATUS_ERROR', 'CORTEX_STEP_STATUS_CANCELLED', 'CORTEX_STEP_STATUS_CANCELED']) {
    const exportedSteps = [
      { step_index: 1, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-16T00:00:00.000Z', content: 'Hello' },
      { step_index: 2, type: 'PLANNER_RESPONSE', status, content: '' },
    ]
    const retries = createPromptRetries({ exported: () => exportedSteps, signInRequired: /$^/, delayMs: 0 })
    let sent = 0
    const outcome = await retries.retryPrompt('s1', {
      userText: 'Hello',
      streamingText: '',
      pendingThought: '',
      activeThoughtStep: null,
      toolActivity: false,
      liveSteps: [{ type: 'USER_INPUT' }],
      exportedBaseMax: 0,
      priorPending: [],
      inputCount: 1,
      startedIso: '2026-12-16T00:00:00.000Z',
    }, {
      result: { stopReason: 'end_turn' },
      cancelled: () => false,
      closeError: () => undefined,
      send: async () => { sent++; return { result: { stopReason: 'end_turn' } } },
    })
    assert.equal(outcome, undefined, status)
    assert.equal(sent, 0, `${status} must not trigger empty-prompt replay`)
  }
})

test('finishing a turn also gives up the open request of the turn before it', async () => {
  const requests = []
  const acp = { proc: {}, prompt: (_id, _blocks, options) => new Promise(resolve => { requests.push({ ...options, resolve }); options.onSent?.() }) }
  const session = new PromptSession(acp, 's1')
  const options = { cancelled: () => false, continuing: false, stopSteering: () => {}, drain: () => false }
  const first = session.run([{ type: 'text', text: 'one' }], options)
  assert.equal(session.canFinish, true)
  session.settle() // its work goes on in the background
  assert.deepEqual(await first, { semantic: true })
  assert.deepEqual([session.open, session.canFinish], [true, false], 'nobody waits for an answer, though a request is open')
  const second = session.run([{ type: 'text', text: 'two' }], { ...options, continuing: true })
  session.finish()
  assert.deepEqual(await second, { result: { stopReason: 'end_turn' } })
  assert.equal(session.open, false)
  assert.deepEqual(requests.map(request => request.signal.aborted), [true, true])
})

test('a finished session counts its open requests as answered and cannot finish while a message is on its way', async () => {
  const requests = []
  const acp = { proc: {}, prompt: (_id, _blocks, options) => new Promise(resolve => requests.push({ ...options, resolve })) }
  const session = new PromptSession(acp, 's1')
  let steer
  const run = session.run([{ type: 'text', text: 'hold' }], {
    cancelled: () => false, continuing: false, stopSteering: () => {}, startSteering: send => { steer = send },
    drain: () => assert.fail('nothing is left to wait for'),
  })
  assert.equal(session.canFinish, false, 'agy has not got the first message yet')
  requests[0].onSent()
  assert.equal(session.canFinish, true)
  const sent = []
  steer([{ type: 'text', text: 'more' }], { onSent: () => sent.push('more') })
  assert.equal(session.canFinish, false, 'agy has not got the message yet')
  requests[1].onSent()
  assert.equal(session.canFinish, true)
  session.finish()
  assert.deepEqual(await run, { result: { stopReason: 'end_turn' } })
  assert.deepEqual(requests.map(request => [request.detached(), request.signal.aborted]), [[true, true], [true, true]])
  requests[1].resolve({ stopReason: 'cancelled' }) // too late to change anything
  assert.deepEqual([session.open, session.canFinish, sent], [false, false, ['more']])
  session.finish()
})

test('bare 404 rechecks late work and ownership after backoff', async () => {
  for (const change of ['queued', 'export', 'tool', 'sign-in', 'abort']) {
    const startedIso = new Date().toISOString()
    const steps = [{ type: 'USER_INPUT', step_index: 0, content: 'Run example.', created_at: startedIso }]
    const turn = {
      userText: 'Run example.', streamingText: '⚠ NOT_FOUND (code 404): Requested entity was not found.',
      liveSteps: [{ type: 'USER_INPUT' }], exportedBaseMax: -1, priorPending: [], inputCount: 1,
      startedIso,
    }
    const retries = createPromptRetries({ exported: () => steps, signInRequired: /$^/, delayMs: 5 })
    let sent = 0, blocked = false, closeError
    const result = retries.retryPrompt('s1', turn, {
      result: { stopReason: 'end_turn' }, cancelled: () => false, blocked: () => blocked,
      closeError: () => closeError,
      async send(_, prepare) {
        try { prepare?.() } catch (failure) { return { failure } }
        sent++
        return { result: { stopReason: 'end_turn' } }
      },
    })
    assert.ok(turn.retry)
    if (change === 'queued') blocked = true
    if (change === 'export') steps.push({ step_index: 1, type: 'PLANNER_RESPONSE', content: 'Already done.' })
    if (change === 'tool') turn.toolActivity = true
    if (change === 'sign-in') closeError = Object.assign(new Error('changed'), { signInReplaced: true })
    if (change === 'abort') turn.retry.abort()
    const outcome = await result
    assert.equal(sent, 0, change)
    assert.equal(outcome?.failure, closeError)
    assert.equal(turn.retry, undefined)
  }
})

test('bare 404 requires matching input and tool result indices at the end of backoff', async () => {
  for (const change of ['matched', 'gap', 'wrong owner', 'still missing']) {
    const startedIso = new Date().toISOString()
    const steps = []
    const step = { step_index: 1, type: 'PLANNER_RESPONSE', tool_calls: [{ name: 'view_file' }], status: 'DONE' }
    const resultStep = { step_index: 2, type: 'GENERIC', content: 'ok', status: 'DONE' }
    const turn = {
      userText: 'Read.', streamingText: '⚠ NOT_FOUND (code 404): Requested entity was not found.',
      liveSteps: [{ type: 'USER_INPUT' }, step, resultStep], exportedBaseMax: -1, priorPending: [], inputCount: 1,
      toolActivity: true, liveToolsById: new Map([['read', { step, idx: 0, resultStep }]]), startedIso,
    }
    const retries = createPromptRetries({ exported: () => steps, signInRequired: /$^/, delayMs: 5 })
    let sent = 0
    const done = retries.retryPrompt('s1', turn, {
      result: { stopReason: 'end_turn' }, cancelled: () => false, blocked: () => false, closeError: () => undefined,
      async send(text, prepare) {
        try { prepare?.() } catch (failure) { return { failure } }
        assert.match(text, /^<persona-context>Continue/)
        sent++
        turn.streamingText = 'Recovered.'
        return { result: { stopReason: 'end_turn' } }
      },
    })
    assert.ok(turn.retry)
    steps.push({ step_index: 0, type: 'USER_INPUT', content: change === 'wrong owner' ? 'Other.' : 'Read.', created_at: startedIso }, step)
    if (change !== 'still missing') steps.push({ ...resultStep, step_index: change === 'gap' ? 3 : 2 })
    await done
    assert.equal(sent, change === 'matched' ? 1 : 0, change)
  }
})

test('bare 404 checks ownership and tool evidence at the ACP write, after the proxy check', async () => {
  for (const change of ['queue', 'live write', 'exported action', 'truncated arguments']) {
    const startedIso = new Date().toISOString()
    const warning = '⚠ NOT_FOUND (code 404): Requested entity was not found.'
    const steps = [{ step_index: 0, type: 'USER_INPUT', content: 'Read.', created_at: startedIso }]
    const turn = {
      userText: 'Read.', streamingText: warning, liveSteps: [...steps], exportedBaseMax: -1,
      priorPending: [], inputCount: 1, startedIso,
    }
    let queued = false, writes = 0
    const acp = {
      proc: {},
      async prompt(id, blocks, options) {
        await Promise.resolve()
        if (change === 'queue') queued = true
        if (change === 'live write') turn.unverifiedTool = true
        if (change === 'exported action') steps.push({ step_index: 1, type: 'RUN_COMMAND', status: 'DONE' })
        if (change === 'truncated arguments') steps.push({
          step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', truncated_fields: ['tool_calls'],
        })
        options.prepareParams?.({ sessionId: id, prompt: blocks })
        writes++
        options.onSent?.()
        return { stopReason: 'end_turn' }
      },
    }
    const session = new PromptSession(acp, 's1')
    const retries = createPromptRetries({ exported: () => steps, signInRequired: /$^/, delayMs: 1 })
    const result = await retries.retryPrompt('s1', turn, {
      result: { stopReason: 'end_turn' }, cancelled: () => false, blocked: () => queued,
      closeError: () => undefined,
      send: (text, beforeSend) => session.run([{ type: 'text', text: text ?? turn.userText }], {
        beforeSend, onSent() {}, cancelled: () => false, continuing: true, stopSteering() {}, drain: () => false,
      }),
    })
    assert.equal(writes, 0, change)
    assert.equal(result, undefined)
    assert.equal(turn.streamingText, warning)
    assert.deepEqual(retries.promptRetries.get('s1').map(m => m.recovery), ['stop'])
  }
})

test('next returns once the request has ended, whatever the foreground says by then', { timeout: 1_500 }, async () => {
  for (const queued of [undefined, { id: 'waiting', compatible: true }]) {
    const { session, close } = await openPromptSession()
    let returned = false
    const next = session.next(() => queued, {
      abandoned: () => false,
      ready: () => false, // it looks at work again
      compatible: () => true,
      timeoutMs: 60_000,
      expired: () => assert.fail('nothing expired'),
    }).then((entry) => { returned = true; return entry })
    session.wake()
    await new Promise((ok) => setImmediate(ok))
    assert.equal(returned, false, 'the request is open')
    close()
    assert.equal(await next, queued)
  }
})

// The first message's request stays open, a second one joins that turn or the next, the record settles it and it goes on.
for (const [name, { join, answer, first, lost, returns, ended }] of Object.entries({
  'the second message is still open: agy may work on it': { join: true, first: { stopReason: 'end_turn' }, returns: false },
  'a second message of the same turn was answered before': { answer: true, first: { stopReason: 'end_turn' }, returns: true, ended: { result: { stopReason: 'end_turn' }, failure: undefined } },
  'a second message of the same turn is still open': { first: { stopReason: 'end_turn' }, returns: false },
  'agy stops the whole session': { join: true, first: { stopReason: 'cancelled' }, returns: true, ended: { result: { stopReason: 'cancelled' }, failure: undefined } },
  'its process is lost': { join: true, lost: true, returns: true, ended: { result: undefined, failure: 'gone' } },
})) {
  test(`the first request ends, ${name}`, { timeout: 1_500 }, async () => {
    const requests = []
    const acp = { proc: {}, prompt: (_id, _blocks, options) => { options.onSent?.(); return new Promise((resolve, reject) => { requests.push({ resolve, reject }) }) } }
    const session = new PromptSession(acp, 's1')
    let steer
    const run = (continuing) => session.run([{ type: 'text', text: 'hold' }], { cancelled: () => false, continuing, stopSteering: () => {}, drain: () => false,
      startSteering: (send) => { steer = send } })
    let running = run(false)
    if (join) {
      session.settle()
      assert.deepEqual(await running, { semantic: true })
      running = run(true)
    } else steer([{ type: 'text', text: 'one more' }], { onSent() {} })
    if (answer) {
      requests[1].resolve({ stopReason: 'end_turn' })
      await new Promise((ok) => setImmediate(ok))
    }
    session.settle()
    assert.deepEqual(await running, { semantic: true })
    let returned = false
    void session.next(() => undefined, { abandoned: () => false, ready: () => false, compatible: () => true, timeoutMs: 60_000, expired: () => {} })
      .then(() => { returned = true })
    if (lost) { acp.proc = undefined; requests[0].reject('gone') } else requests[0].resolve(first)
    await new Promise((ok) => setImmediate(ok))
    assert.deepEqual([returned, session.ended], [returns, ended])
  })
}

test('a message waits anew for an idle request once the foreground has settled', { timeout: 1_500 }, async () => {
  const { session, close } = await openPromptSession()
  let ready = false, abandoned = false
  const expired = [], first = { id: 'incompatible' }
  const next = session.next(() => first, {
    abandoned: () => abandoned, ready: () => ready, compatible: () => false, timeoutMs: 20,
    expired: () => { expired.push(ready); if (ready) abandoned = true; else setImmediate(() => { ready = true; session.wake() }) },
  })
  assert.equal(await next, undefined)
  assert.deepEqual(expired, [false, true])
  close()
})
