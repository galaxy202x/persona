import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { AgyAcpClient } from '../lib/acp.js'
import { cancelledAfterToolsTurnError, stepsToItems } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { cancelledAfterToolsWithoutReply, turnCancelStats } from '../lib/turn-end.js'

const CANCELLED_AFTER_TOOLS_ERROR = cancelledAfterToolsTurnError().turn_error

const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`
const AT = '2026-12-27T08:00:00Z'
const FAKE_STREAM = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))

const userStep = (step_index, content, extra = {}) => ({
  step_index, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content, ...extra,
})
const toolCallStep = (step_index, name = 'run_command', args = {}, extra = {}) => ({
  step_index, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, tool_calls: [{ name, args }], ...extra,
})
const toolResultStep = (step_index, content = 'ok', status = 'DONE') => ({
  step_index, type: 'GENERIC', source: 'MODEL', status, created_at: AT, content,
})

test('acp.cancel logs backward-compatible path and structured source/reason/tools/reply_chars metadata', async () => {
  const logs = []
  const sent = []
  const acp = new AgyAcpClient({ log: (line) => logs.push(String(line)) })
  acp.proc = { stdin: { writable: true, write: (chunk) => sent.push(JSON.parse(chunk)) } }

  await acp.cancel(RAW, 'cancel_turn')
  assert.ok(logs.some((line) => line.includes(`session/cancel for ${RAW} (path=cancel_turn)`)), logs.join('\n'))

  await acp.cancel(RAW, 'user_interrupt', {
    source: 'user_interrupt',
    reason: 'interactive stop\ninjected',
    tools: 3,
    replyChars: 0,
  })
  const structured = logs.at(-1)
  assert.match(structured, /path=user_interrupt, source=user_interrupt, reason=interactive_stop_injected, tools=3, reply_chars=0/)
  assert.equal(structured.includes('\n'), false)
  assert.equal(sent.length, 2)
  assert.deepEqual(sent[1], { jsonrpc: '2.0', method: 'session/cancel', params: { sessionId: RAW } })
})

test('turnCancelStats and cancelledAfterToolsWithoutReply distinguish completed tool results from unfinished or replied turns', () => {
  const withToolResult = {
    liveSteps: [userStep(0, 'check status'), toolCallStep(1), toolResultStep(2, 'done')],
    streamingText: '',
  }
  assert.deepEqual(turnCancelStats(withToolResult), {
    tools: 1, toolResults: 1, replyChars: 0, quiet: false,
  })
  assert.ok(cancelledAfterToolsWithoutReply(withToolResult))

  // Tool called but no result returned yet -> not post-tool-result cancellation.
  assert.equal(cancelledAfterToolsWithoutReply({
    liveSteps: [userStep(0, 'check status'), toolCallStep(1)],
    streamingText: '',
  }), undefined)

  // Cancelled or still-running GENERIC step does not count as a completed tool result.
  for (const status of ['CANCELLED', 'CORTEX_STEP_STATUS_CANCELED', 'RUNNING', 'CORTEX_STEP_STATUS_RUNNING']) {
    assert.equal(cancelledAfterToolsWithoutReply({
      liveSteps: [userStep(0, 'check status'), toolCallStep(1), toolResultStep(2, '', status)],
      streamingText: '',
    }), undefined, status)
  }

  // Replied text, cutFor, yielded, compaction, silentFinishReady, or quiet scheduled run are excluded.
  for (const [name, override] of [
    ['streaming reply', { streamingText: 'Partial reply' }],
    ['step reply after tool', { liveSteps: [...withToolResult.liveSteps, { step_index: 3, type: 'PLANNER_RESPONSE', status: 'DONE', content: 'Done.' }] }],
    ['cutFor queued successor', { cutFor: { id: 'q1' } }],
    ['yielded', { yielded: true }],
    ['compaction', { compaction: { state: 'running' } }],
    ['silentFinishReady', { silentFinishReady: true }],
    ['gateStopped', { gateStopped: true }],
    ['quiet scheduled run', { liveSteps: [...withToolResult.liveSteps, toolCallStep(3, 'mcp_persona_schedule_run_quiet'), toolResultStep(4, '{}')] }],
  ]) {
    assert.equal(cancelledAfterToolsWithoutReply({ ...withToolResult, ...override }), undefined, name)
  }
})

test('map.js surfaces retryable no_output notice on restart for CANCELLED PLANNER_RESPONSE after tool results', () => {
  for (const status of ['CANCELLED', 'CANCELED', 'CORTEX_STEP_STATUS_CANCELLED', 'CORTEX_STEP_STATUS_CANCELED']) {
    const steps = [
      userStep(0, 'Inspect files'),
      toolCallStep(1, 'run_command', { CommandLine: 'ls' }, { content: 'Let me check.' }),
      toolResultStep(2, 'file-a.txt'),
      { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status, created_at: AT },
    ]
    for (const opts of [{}, { full: true }, { summaryOnly: true }, { turnEnded: true }, { cacheKey: `cancel-${status}`, immutablePrefix: steps.length }]) {
      const mapped = stepsToItems(steps, opts)
      assert.deepEqual(mapped.turnError, cancelledAfterToolsTurnError(), `${status} ${JSON.stringify(opts)}`)
      if (!opts.summaryOnly) {
        const notices = mapped.items.filter((it) => it.kind === 'notice')
        assert.equal(notices.length, 1, `${status} ${JSON.stringify(opts)}`)
        assert.equal(notices[0].text, `API Error: ${CANCELLED_AFTER_TOOLS_ERROR}`)
      }
    }
    const fullMapped = stepsToItems(steps)
    const noticeItem = fullMapped.items.find((it) => it.kind === 'notice')
    const targeted = stepsToItems(steps, { targetItemId: noticeItem.id })
    assert.deepEqual(targeted.items.map((it) => it.text), [`API Error: ${CANCELLED_AFTER_TOOLS_ERROR}`])

    const delta = stepsToItems(steps, { minSeq: 4 })
    assert.deepEqual(delta.turnError, cancelledAfterToolsTurnError())
    assert.deepEqual(delta.items.map((it) => it.text), [`API Error: ${CANCELLED_AFTER_TOOLS_ERROR}`])
  }

  // Persisted prompt_notice on USER_INPUT is preserved without duplicating the fallback notice.
  const persistedNotice = {
    text: `API Error: ${CANCELLED_AFTER_TOOLS_ERROR}`,
    ts: AT,
    error: cancelledAfterToolsTurnError(),
  }
  const withPromptNotice = stepsToItems([
    userStep(0, 'Inspect files', { prompt_notice: persistedNotice }),
    toolCallStep(1),
    toolResultStep(2, 'file-a.txt'),
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'CORTEX_STEP_STATUS_CANCELLED', created_at: AT },
  ], { turnEnded: true })
  assert.deepEqual(withPromptNotice.turnError, cancelledAfterToolsTurnError())
  assert.equal(withPromptNotice.items.filter((it) => it.kind === 'notice').length, 1)

  // Silent supervision_finish followed by CANCELLED stays quiet.
  const silentFinish = stepsToItems([
    userStep(0, 'supervision ping'),
    toolCallStep(1, 'mcp_persona_supervision_finish', { visibility: 'silent' }),
    toolResultStep(2, '{"visibility":"silent"}'),
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'CORTEX_STEP_STATUS_CANCELLED', created_at: AT },
  ])
  assert.equal(silentFinish.turnError, undefined)
  assert.equal(silentFinish.items.some((it) => it.text?.includes('Turn was cancelled')), false)

  // Final reply after tool results suppresses fallback notice on a trailing CANCELLED step.
  const repliedBeforeCancel = stepsToItems([
    userStep(0, 'Inspect files'),
    toolCallStep(1),
    toolResultStep(2, 'file-a.txt'),
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Found file-a.txt.' },
    { step_index: 4, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'CANCELLED', created_at: AT },
  ])
  assert.equal(repliedBeforeCancel.turnError, undefined)

  // A subsequent user turn clears turnError while keeping the historical notice on the cancelled turn.
  const nextTurn = stepsToItems([
    userStep(0, 'Inspect files'),
    toolCallStep(1),
    toolResultStep(2, 'file-a.txt'),
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'CANCELLED', created_at: AT },
    userStep(4, 'Continue'),
    { step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Resumed and done.' },
  ])
  assert.equal(nextTurn.turnError, undefined)
  assert.equal(nextTurn.items.filter((it) => it.kind === 'notice' && it.text === `API Error: ${CANCELLED_AFTER_TOOLS_ERROR}`).length, 1)
})

async function createStreamFixture(t) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-cancel-notice-'))
  const logs = []
  writeFileSync(join(dir, 'updates.jsonl'), '')
  writeFileSync(join(dir, 'calls.jsonl'), '')
  const win = process.platform === 'win32'
  const binary = join(dir, 'agy')
  const brain = join(dir, 'config/brain', RAW)
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE_STREAM}' '${dir}' "$@"\n`)
  chmodSync(binary, 0o700)
  mkdirSync(join(brain, '.system_generated/logs'), { recursive: true })
  const node = await startFakeNode(t)
  const runtimeOpts = {
    ...(win ? { agyBin: process.execPath, agyArgs: [FAKE_STREAM, dir, 'acp'] } : { agyBin: binary }),
    agyDir: join(dir, 'config'),
    home: dir,
    socketPath: node.path,
    log: (line) => logs.push(String(line)),
    transient401RetryDelayMs: 20,
    exportSettleTimeoutMs: 500,
    fetchImpl: async () => new Response(JSON.stringify({ models: [] })),
  }
  let runtime = createAgyRuntime(runtimeOpts)
  t.after(async () => { await runtime.stop(); rmSync(dir, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: dir })
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  const prompts = () => readFileSync(join(dir, 'calls.jsonl'), 'utf8').split('\n').filter((l) => l.includes('"session/prompt"')).length
  await until('session listed', row)
  const update = (...updates) => { for (const u of updates) writeFileSync(join(dir, 'updates.jsonl'), `${JSON.stringify(u)}\n`, { flag: 'a' }) }
  const writeTranscript = (steps) => writeFileSync(
    join(brain, '.system_generated/logs/transcript_full.jsonl'),
    steps.map((s) => JSON.stringify(s)).join('\n') + '\n',
  )
  return {
    node, logs, row, prompts, update, writeTranscript,
    async send(text, id) {
      const before = prompts()
      await node.peer.call('session.send', { session_id: SESSION, text, client_msg_id: id, model: 'test-model' })
      await until('prompt dispatched', () => prompts() > before)
    },
    async restart() {
      await runtime.stop()
      const before = node.all('runtime.sessions').length
      runtime = createAgyRuntime(runtimeOpts)
      runtime.start()
      await until('restarted inventory', () => node.all('runtime.sessions').length > before)
    },
    items: () => node.peer.call('session.items', { session_id: SESSION, limit: 50 }),
    ended: () => until('turn ended', () => row()?.status !== 'working'),
  }
}

const completedToolUpdates = [
  { sessionUpdate: 'tool_call', toolCallId: 'c1', title: 'run_command', rawInput: { CommandLine: 'echo ok' } },
  { sessionUpdate: 'tool_call_update', toolCallId: 'c1', status: 'completed', rawOutput: 'ok' },
]

test('session.interrupt after completed tool result logs source/reason/tools/reply_chars, emits retryable turn_error, and survives restart', { timeout: 15_000 }, async (t) => {
  const fx = await createStreamFixture(t)
  const createdAt = new Date().toISOString()
  await fx.send('Run tool and summarize', 'm1')
  fx.update(...completedToolUpdates)
  await until('tool result observed', async () => (await fx.items()).items.some((it) => it.kind === 'tool_result'))

  const interrupting = fx.node.peer.call('session.interrupt', {
    session_id: SESSION,
    interactive: true,
    source: 'user_interrupt',
    reason: 'interactive_stop',
  })
  fx.update({ end: true, stopReason: 'cancelled' })
  await interrupting
  await fx.ended()

  const cancelLog = fx.logs.find((line) => line.includes('sending session/cancel'))
  assert.ok(cancelLog, fx.logs.join('\n'))
  assert.match(cancelLog, /path=user_interrupt, source=user_interrupt, reason=interactive_stop, tools=1, reply_chars=0/)

  await until('turn_error published', () => fx.row()?.turn_error === CANCELLED_AFTER_TOOLS_ERROR)
  assert.equal(fx.row()?.turn_error_kind, 'no_output')
  assert.equal(fx.row()?.turn_error_after_work, true)

  const livePage = await fx.items()
  assert.equal(livePage.items.filter((it) => it.kind === 'notice' && it.text === `API Error: ${CANCELLED_AFTER_TOOLS_ERROR}`).length, 1)

  // Persist the exported transcript including a CANCELLED PLANNER_RESPONSE and verify restart preserves one notice + turn_error.
  fx.writeTranscript([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: createdAt, content: 'Run tool and summarize' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: createdAt, tool_calls: [{ name: 'run_command', args: { CommandLine: 'echo ok' } }] },
    { step_index: 2, type: 'GENERIC', source: 'MODEL', status: 'DONE', created_at: createdAt, content: 'ok' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'CORTEX_STEP_STATUS_CANCELLED', created_at: createdAt },
  ])
  await fx.restart()
  assert.equal(fx.row()?.turn_error, CANCELLED_AFTER_TOOLS_ERROR)
  assert.equal(fx.row()?.turn_error_kind, 'no_output')
  assert.equal(fx.row()?.turn_error_after_work, true)
  const restartedPage = await fx.items()
  assert.equal(restartedPage.items.filter((it) => it.kind === 'notice' && it.text === `API Error: ${CANCELLED_AFTER_TOOLS_ERROR}`).length, 1)

  // Follow-up retry clears turn_error and completes cleanly.
  await fx.send('Continue', 'm2')
  fx.update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'All done.' } }, { end: true })
  await fx.ended()
  assert.equal(fx.row()?.turn_error, undefined)
  assert.equal(fx.row()?.last_text, 'All done.')
})

test('native ACP stopReason=cancelled after completed tool result logs native_cancelled and emits retryable turn_error', { timeout: 15_000 }, async (t) => {
  const fx = await createStreamFixture(t)
  await fx.send('Run tool', 'm1')
  fx.update(...completedToolUpdates)
  await until('tool result observed', async () => (await fx.items()).items.some((it) => it.kind === 'tool_result'))
  fx.update({ end: true, stopReason: 'cancelled' })
  await until('native_cancelled logged', () => fx.logs.some((line) => /agy turn cancelled .*source=native_cancelled, reason=stop_reason_cancelled, tools=1, reply_chars=0/.test(line)))
  await fx.ended()

  await until('native cancelled turn_error published', () => fx.row()?.turn_error === CANCELLED_AFTER_TOOLS_ERROR)
  assert.equal(fx.row()?.turn_error_kind, 'no_output')
  assert.equal(fx.row()?.turn_error_after_work, true)
})

test('session.close logs session_close source/reason without leaving a retryable turn_error', { timeout: 15_000 }, async (t) => {
  const fx = await createStreamFixture(t)
  await fx.send('Run tool then close', 'm1')
  fx.update(...completedToolUpdates)
  await until('tool result observed', async () => (await fx.items()).items.some((it) => it.kind === 'tool_result'))

  const closing = fx.node.peer.call('session.close', { session_id: SESSION, source: 'session_close', reason: 'close' })
  fx.update({ end: true, stopReason: 'cancelled' })
  await closing

  const cancelLog = fx.logs.find((line) => line.includes('sending session/cancel'))
  assert.ok(cancelLog, fx.logs.join('\n'))
  assert.match(cancelLog, /path=session_close, source=session_close, reason=close, tools=1, reply_chars=0/)
})

test('session.queue.send_now cut logs send_now source/reason and runs queued successor without stale turn_error', { timeout: 15_000 }, async (t) => {
  const fx = await createStreamFixture(t)
  await fx.send('First request', 'm1')
  fx.update(...completedToolUpdates)
  await until('tool result observed', async () => (await fx.items()).items.some((it) => it.kind === 'tool_result'))

  const queued = await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Second request', client_msg_id: 'm2', mode: 'plan' })
  assert.equal(queued.queued, true)
  const sendingNow = fx.node.peer.call('session.queue.send_now', {
    session_id: SESSION,
    source: 'send_now',
    reason: 'promote_queued',
  })
  await until('cancel logged for send_now', () => fx.logs.some((line) => line.includes('sending session/cancel')))
  fx.update({ end: true, stopReason: 'cancelled' })
  await sendingNow
  await until('second prompt dispatched', () => fx.prompts() === 2)
  fx.update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Second answer.' } }, { end: true })
  await until('second answer published', () => fx.row()?.status !== 'working' && fx.row()?.last_text === 'Second answer.')

  const cancelLog = fx.logs.find((line) => line.includes('sending session/cancel'))
  assert.match(cancelLog, /path=send_now, source=send_now, reason=promote_queued, tools=1, reply_chars=0/)
  assert.equal(fx.row()?.turn_error, undefined)
  assert.equal(fx.row()?.last_text, 'Second answer.')
})
