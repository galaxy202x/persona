import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { isPidDead } from '../lib/acp.js'
import { POLICY_DIR_NAME, readPolicy, syncPolicy } from '../lib/policy.js'
import { createAgyRuntime } from './fast-timing.mjs'
import { cutCommandText } from '../lib/dead-conversations.js'
import { CUT_TURN, STALE_WORKING } from '../lib/work-progress.js'

const RAW = '11111111-2222-4333-8444-555555555555'
const FORK_ID = '22222222-3333-4444-8555-666666666666'
const SESSION = `agy-${RAW}`
const FAKE = fileURLToPath(new URL('./fake-acp-rewind.mjs', import.meta.url))
const SLOW = 15_000
const at = '2026-01-01T00:00:00Z'

const baseRecords = [
  { step_index: 0, type: 'USER_INPUT', content: 'First prompt' },
  { step_index: 1, type: 'PLANNER_RESPONSE', content: 'First answer' },
  { step_index: 2, type: 'USER_INPUT', content: 'Second prompt' },
  { step_index: 3, type: 'PLANNER_RESPONSE', content: 'Second answer' },
].map((step) => ({ ...step, status: 'DONE', created_at: at }))

const nativeRecord = (step) => ({
  type: `CORTEX_STEP_TYPE_${step.type}`,
  metadata: { source: step.type === 'USER_INPUT' ? 'CORTEX_STEP_SOURCE_USER_EXPLICIT' : 'MODEL', createdAt: step.created_at },
  ...(step.type === 'USER_INPUT' ? { userInput: { items: [{ text: step.content }] } } : {}),
  ...(step.type === 'PLANNER_RESPONSE' ? { plannerResponse: { response: step.content } } : {}),
})

const cancelledInputNative = nativeRecord({ step_index: 4, type: 'USER_INPUT', content: 'Interrupt me', status: 'DONE', created_at: at })

// A model change while Antigravity is busy waits for it to rest instead of being refused (#38181): the probe that a
// conversation still counts as busy. The probe's pick is dropped again so it never applies later.
async function assertModesHeld(node, calls, message = 'session.modes must wait while the conversation is busy') {
  const reply = await node.peer.call('session.modes', { session_id: SESSION, model: 'held-probe-model' })
  assert.equal(reply.queued, true, message)
  assert.ok(!calls().some((c) => c.method === 'session/set_model' && c.params?.modelId === 'held-probe-model'), message)
  assert.equal((await node.peer.call('session.modes', { session_id: SESSION, cancel_queued_model: true })).cancelled, true, message)
}

async function setupSession(t, {
  extraNativeSteps = [],
  promptPlan = [{ holdForCancel: true, export: true, stopReason: 'cancelled' }],
  summaryStatus = 'CASCADE_RUN_STATUS_RUNNING',
  summarySteps,
  snapshotExtra = {},
  runtimeOpts = {},
  triggerStale = 'cancel', // 'cancel' | 'released' | 'none'
  features,
} = {}) {
  const home = mkdtempSync(join(tmpdir(), 'agy-stale-working-'))
  const config = join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), baseRecords.map((r) => JSON.stringify(r)).join('\n') + '\n')
  writeFileSync(join(home, 'calls.jsonl'), '')

  const nativeSteps = triggerStale === 'none'
    ? [...baseRecords.map(nativeRecord), ...extraNativeSteps]
    : [...baseRecords.map(nativeRecord), cancelledInputNative, ...extraNativeSteps]
  const stepCount = summarySteps ?? nativeSteps.length
  const snapshot = {
    status: 'CASCADE_RUN_STATUS_IDLE',
    forkId: FORK_ID,
    promptPlan,
    trajectory: { cascadeId: RAW, steps: nativeSteps },
    ...snapshotExtra,
  }
  writeFileSync(join(home, 'trajectory.json'), JSON.stringify(snapshot))

  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const setSummary = (status, count, modifiedAt = new Date().toISOString()) => {
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
      .run(RAW, status, count, 'Stale working example', JSON.stringify([`file://${home}`]), modifiedAt)
  }
  setSummary(summaryStatus, stepCount)

  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${home}' "$@"\n`)
  chmodSync(binary, 0o700)

  const node = await startFakeNode(t, features && { features })
  const policyRoot = join(config, POLICY_DIR_NAME)
  const logsOut = []
  let runtime
  const startRuntime = (extraOpts = {}) => {
    runtime = createAgyRuntime({
      home, agyDir: config, agyBin: binary, policyRoot, socketPath: node.path,
      log: (line) => logsOut.push(line),
      ownDisk: () => true, // wherever the tests run
      ...runtimeOpts,
      ...extraOpts,
    })
    runtime.start()
    return runtime
  }
  startRuntime()
  t.after(async () => { await runtime?.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  await node.ready
  const session = `${runtimeOpts.prefix ?? 'agy-'}${RAW}`
  await until('initial inventory', () => node.last('runtime.sessions')?.sessions.some((s) => s.session_id === session), SLOW)

  const restart = async (extraOpts = {}) => {
    await runtime.stop()
    const before = node.all('runtime.sessions').length
    startRuntime(extraOpts)
    await until('restarted inventory', () => node.all('runtime.sessions').length > before && node.last('runtime.sessions')?.sessions.some((s) => s.session_id === session), SLOW)
    return runtime
  }

  const calls = () => readFileSync(join(home, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === session)

  if (triggerStale === 'cancel') {
    await node.peer.call('session.send', { session_id: SESSION, text: 'Interrupt me' })
    await until('held prompt reached fake agy', () => calls().some((c) => c.method === 'session/prompt'), SLOW)
    assert.equal((await node.peer.call('session.interrupt', { session_id: SESSION }))?.settled, true)
    await until('row settles out of working via withoutStaleWorking', () => runtime.idle() && row() && row().status !== 'working', SLOW)
  } else if (triggerStale === 'released') {
    await node.peer.call('session.send', { session_id: SESSION, text: 'Interrupt me' })
    await until('the foreground releases without a result', () => row()?.status === 'idle' && row().turn_error, SLOW)
  }

  return {
    node, get runtime() { return runtime }, restart, home, config, policyRoot, db,
    setSummary, calls, row, stepCount, logs: logsOut,
    brainDir: join(config, 'brain', RAW),
  }
}

test('prepareTranscript and readNativeError backfill unexported native errors under stale CASCADE_RUN_STATUS_RUNNING', async (t) => {
  const errorStep = {
    type: 'CORTEX_STEP_TYPE_ERROR_MESSAGE',
    metadata: { createdAt: '2026-01-01T00:00:05Z' },
    errorMessage: { error: { userErrorMessage: 'Native provider error 503', errorCode: 503 } },
  }
  // Keep the native prompt open after the foreground release so only the requested transcript reads the error.
  const { node, calls } = await setupSession(t, {
    extraNativeSteps: [errorStep],
    summarySteps: 6,
    triggerStale: 'released',
    runtimeOpts: { foregroundLimitMs: 250 },
  })

  assert.equal(
    calls().filter((c) => c.method === 'GetCascadeTrajectorySteps').length,
    0,
    'precondition: foreground release must not have pre-fetched native errors',
  )
  const page = await node.peer.call('session.items', { session_id: SESSION })
  assert.ok(
    calls().some((c) => c.method === 'GetCascadeTrajectorySteps'),
    'prepareTranscript/readNativeError should query GetCascadeTrajectorySteps when running status is stale',
  )
  assert.equal(page.items.at(-1)?.text, 'API Error: Native provider error 503')
})

test('session.modes respects withoutStaleWorking and still blocks on genuine new native steps', async (t) => {
  const { node, calls, setSummary, stepCount } = await setupSession(t)

  await node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  assert.ok(calls().some((c) => c.method === 'session/set_model' && c.params?.modelId === 'test-model'))

  setSummary('CASCADE_RUN_STATUS_RUNNING', stepCount + 1)
  // A reasoning-effort change is a model change on Antigravity (each effort is a variant). During a reply it waits for
  // the reply to end instead of being refused (#38181, pending-model.test.js); picking the running model changes nothing.
  assert.deepEqual(await node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' }), { ok: true })
  assert.deepEqual(await node.peer.call('session.modes', { session_id: SESSION, model: 'other-model' }), { ok: true, queued: true })
  assert.equal(calls().filter((c) => c.method === 'session/set_model').length, 1)
})

test('session.fork respects withoutStaleWorking and still blocks on genuine new native steps', async (t) => {
  const { node, setSummary, stepCount } = await setupSession(t)

  const forked = await node.peer.call('session.fork', { session_id: SESSION })
  assert.equal(forked.session_id, `agy-${FORK_ID}`)

  setSummary('CASCADE_RUN_STATUS_RUNNING', stepCount + 1)
  await assert.rejects(
    node.peer.call('session.fork', { session_id: SESSION }),
    /Wait for the current turn to finish before branching/,
  )
})

test('session.send supervision policy changes respect withoutStaleWorking and still block on genuine new native steps', async (t) => {
  // 1. Stale CASCADE_RUN_STATUS_RUNNING at the recorded mark allows a supervision policy change.
  const accepted = await setupSession(t, {
    promptPlan: [
      { holdForCancel: true, export: true, stopReason: 'cancelled' },
      { reply: 'Policy cleared.', stopReason: 'end_turn' },
    ],
  })
  syncPolicy(accepted.policyRoot, RAW, 'Keep replies brief.')
  assert.equal(readPolicy(accepted.policyRoot, RAW), 'Keep replies brief.')
  await accepted.node.peer.call('session.send', { session_id: SESSION, text: 'Continue', supervision_instructions: '' })
  await until('accepted policy-change turn finishes cleanly', () => accepted.runtime.idle() && readPolicy(accepted.policyRoot, RAW) === '', SLOW)

  // 2. Against a fresh stale-working session (staleWorkingAt populated, runtime idle), advancing step_count
  // past staleWorkingAt represents genuine running native work and must reject policy changes as busy.
  const blocked = await setupSession(t)
  syncPolicy(blocked.policyRoot, RAW, 'Restored policy.')
  assert.equal(blocked.runtime.idle(), true)
  blocked.setSummary('CASCADE_RUN_STATUS_RUNNING', blocked.stepCount + 1)
  await assert.rejects(
    blocked.node.peer.call('session.send', { session_id: SESSION, text: 'Blocked', supervision_instructions: '' }),
    /Wait for the current turn to finish before changing supervision policy/,
  )
})

test('session.rewind succeeds under stale CASCADE_RUN_STATUS_RUNNING, survives async SQLite lag, and re-anchors staleWorkingAt to target.index', async (t) => {
  const { node, calls, home, setSummary, row, stepCount } = await setupSession(t, {
    snapshotExtra: { holdAfterRevertOnce: true },
  })

  const rewinding = node.peer.call('session.rewind', {
    session_id: SESSION,
    prompt: 'Second prompt',
    occurrence: 1,
    prompts_after: 1,
    restore: 'conversation',
  })
  try {
    // Simulate real-world async SQLite lag: RevertToCascadeStep returned, GetCascadeTrajectory is paused, and
    // conversation_summaries.db still holds the pre-rewind step_count (5) while a concurrent reader runs.
    await until('after-revert trajectory held', () => existsSync(join(home, 'after-trajectory-held')), SLOW)
    setSummary('CASCADE_RUN_STATUS_RUNNING', stepCount)
    await node.peer.call('session.items', { session_id: SESSION })
    // Now let SQLite finish syncing step_count down to target.index (2), still with stale RUNNING status.
    setSummary('CASCADE_RUN_STATUS_RUNNING', 2)
  } finally {
    writeFileSync(join(home, 'release-after-trajectory'), '')
  }

  const res = await rewinding
  assert.equal(res.prompt, 'Second prompt')

  // Because staleWorkingAt was re-anchored AFTER SQLite synced to target.index (2), the concurrent reader during
  // async SQLite lag could not delete staleWorkingAt, and the rewound row stays non-working at step_count=2.
  await node.peer.call('session.rename', { session_id: SESSION, title: 'Settled after rewind' })
  await until('rewound row stays non-working at target.index', () => row()?.title === 'Settled after rewind' && row()?.status !== 'working', SLOW)

  // Once new native work advances step_count to 3 (> target.index 2, even though <= pre-rewind mark 5),
  // it must be detected as working and guard modes and rewind again.
  setSummary('CASCADE_RUN_STATUS_RUNNING', 3)
  await node.peer.call('session.rename', { session_id: SESSION, title: 'Refresh after rewind' })
  await until('new native turn at lower step_count is reported working', () => row()?.title === 'Refresh after rewind' && row()?.status === 'working', SLOW)
  await assertModesHeld(node, calls)
  await assert.rejects(
    node.peer.call('session.rewind', {
      session_id: SESSION,
      prompt: 'First prompt',
      occurrence: 1,
      prompts_after: 0,
      restore: 'conversation',
    }),
    /Wait for the current turn to finish before rewinding/,
  )
})

test('session.rewind on a non-stale idle session does not inject staleWorkingAt', async (t) => {
  const { node, setSummary, row } = await setupSession(t, {
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    triggerStale: 'none',
  })

  const res = await node.peer.call('session.rewind', {
    session_id: SESSION,
    prompt: 'Second prompt',
    occurrence: 1,
    prompts_after: 0,
    restore: 'conversation',
  })
  assert.equal(res.prompt, 'Second prompt')

  // Even at step_count === target.index (2), a real RUNNING summary must show working because the session was
  // never stale-working prior to the rewind.
  setSummary('CASCADE_RUN_STATUS_RUNNING', 2)
  await node.peer.call('session.rename', { session_id: SESSION, title: 'Running after clean rewind' })
  await until('non-stale rewind does not mask RUNNING at target.index', () => row()?.title === 'Running after clean rewind' && row()?.status === 'working', SLOW)
})

test('withoutStaleWorking masks stale CANCELING and BUSY summaries after cancel and unmasks when step_count advances', async (t) => {
  for (const staleStatus of ['CASCADE_RUN_STATUS_CANCELING', 'CASCADE_RUN_STATUS_BUSY']) {
    const { node, setSummary, row, stepCount } = await setupSession(t, { summaryStatus: staleStatus })
    assert.notEqual(row().status, 'working', `stale ${staleStatus} must not stay working after cancel`)

    setSummary(staleStatus, stepCount + 1)
    await node.peer.call('session.rename', { session_id: SESSION, title: `Active ${staleStatus}` })
    await until(
      `new native step unmasks ${staleStatus}`,
      () => row()?.title === `Active ${staleStatus}` && row()?.status === 'working',
      SLOW,
    )
  }
})

test('session.interrupt settles stale native-working summaries when no active turn exists and unmasks on newer steps', async (t) => {
  for (const staleStatus of ['CASCADE_RUN_STATUS_RUNNING', 'CASCADE_RUN_STATUS_CANCELING', 'CASCADE_RUN_STATUS_BUSY']) {
    const { node, calls, setSummary, row, stepCount } = await setupSession(t, {
      summaryStatus: staleStatus,
      triggerStale: 'none',
    })

    await until(
      `initial ${staleStatus} row reports working`,
      () => row()?.status === 'working',
      SLOW,
    )

    const res = await node.peer.call('session.interrupt', { session_id: SESSION })
    assert.equal(res?.settled, true)
    assert.equal(calls().some((c) => c.method === 'session/prompt'), false, 'must not spawn a prompt just to interrupt stale state')

    await until(
      `interrupt clears stale ${staleStatus} out of working`,
      () => row() && row().status !== 'working',
      SLOW,
    )

    setSummary(staleStatus, stepCount + 1)
    await node.peer.call('session.rename', { session_id: SESSION, title: `Resumed ${staleStatus}` })
    await until(
      `new native step unmasks ${staleStatus} after idle interrupt`,
      () => row()?.title === `Resumed ${staleStatus}` && row()?.status === 'working',
      SLOW,
    )
  }
})

test('persisted stale-working mark survives companion restart, unlocks modes and send, and unmasks on newer external steps', async (t) => {
  const fx = await setupSession(t, {
    snapshotExtra: {
      promptQueue: [
        { holdForCancel: true, export: true, stopReason: 'cancelled' },
        { export: true, reply: 'Recovered after restart.', stopReason: 'end_turn' },
      ],
    },
    runtimeOpts: { coldStartGateMs: 500 },
  })
  assert.equal(readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(), String(fx.stepCount))

  // Restart with fresh empty in-memory staleWorkingAt while conversation_summaries.db still holds RUNNING.
  fx.logs.length = 0
  await fx.restart()
  assert.notEqual(fx.row()?.status, 'working', 'restarted companion keeps stale RUNNING masked')

  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  assert.ok(fx.calls().some((c) => c.method === 'session/set_model' && c.params?.modelId === 'test-model'))
  assert.equal(
    fx.logs.some((line) => line.includes('external_native_working')),
    false,
    'cold-start gate must not treat persisted stale RUNNING as external_native_working',
  )

  // Genuine external progress (step_count advancing past the persisted mark) unmasks and blocks again.
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', fx.stepCount + 1)
  await assertModesHeld(fx.node, fx.calls)
  assert.equal(readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(), '', 'unmask clears persisted stale mark')

  // Re-mark via idle interrupt, restart again, and verify send with restart_worker recovers cleanly.
  assert.equal((await fx.node.peer.call('session.interrupt', { session_id: SESSION }))?.settled, true)
  await fx.restart()
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Resume after restart', restart_worker: true })
  await until('recovered turn completes cleanly', () => fx.runtime.idle() && fx.row()?.last_text === 'Recovered after restart.', SLOW)
})

test('normal turn completion while DB stays RUNNING persists stale mark across restart while genuine new external steps still block', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
    summarySteps: 6,
    snapshotExtra: {
      promptQueue: [
        { export: true, reply: 'Settled turn one.', stopReason: 'end_turn' },
        { export: true, reply: 'Follow-up delivered.', stopReason: 'end_turn' },
      ],
    },
  })

  // Complete a real turn while conversation_summaries.db remains stuck at RUNNING (step_count=6).
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Finish cleanly' })
  await until('first turn settled with completion receipt and stale mark', () =>
    fx.runtime.idle() &&
    existsSync(join(fx.brainDir, '.persona-turn-completion')) &&
    readFileSync(join(fx.brainDir, '.persona-turn-completion'), 'utf8').trim() !== '' &&
    existsSync(join(fx.brainDir, STALE_WORKING)) &&
    readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim() === '6', SLOW)

  // Companion restarts with empty in-memory staleWorkingAt while DB still holds RUNNING at step_count=6.
  await fx.restart()
  assert.equal(fx.row()?.status, 'done', 'persisted stale mark keeps completed turn done across restart')
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })

  // If external work advances step_count past the persisted mark, modes must reject as busy.
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 7)
  await assertModesHeld(fx.node, fx.calls)

  // Re-mark via idle interrupt, restart again, and verify follow-up send succeeds.
  assert.equal((await fx.node.peer.call('session.interrupt', { session_id: SESSION }))?.settled, true)
  await fx.restart()
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Follow-up after restart', restart_worker: true })
  await until('follow-up completed after stale RUNNING', () => fx.runtime.idle() && fx.row()?.last_text === 'Follow-up delivered.', SLOW)
})

// A turn that settled goes on, and its request ends without another reply in the record: nothing else comes that could
// settle it. With the short waits of these tests, the record of the reply settles it before the stream has brought the words,
// and those are what goes on. shipped: with the waits that a real companion has before it settles a turn (seconds after the
// reply was streamed, ten minutes without it), it settles behind the command, and a tool call goes on.
async function answeredTurn(t, { late = true, background = false, shipped = false, end = {}, resolve } = {}) {
  const fx = await setupSession(t, {
    ...shipped && { runtimeOpts: { quietSettleMs: undefined, bgWaitGraceMs: undefined } },
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [
      { exportOnly: true, reply: 'Read it.', lateReplyOn: 'late', moreOn: 'more', holdUntil: 'release', stopReason: 'end_turn', ...end },
      { export: true, reply: 'And the next.', stopReason: 'end_turn' },
    ],
  })
  const prompts = () => fx.calls().filter((c) => c.method === 'session/prompt')
  if (resolve) fx.node.resolve = resolve
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Read the file' })
  await until('the message is with agy', () => prompts().length === 1, SLOW)
  const at = new Date().toISOString(), step = (type, fields) => ({ type, status: 'DONE', created_at: at, ...fields })
  appendFileSync(join(fx.brainDir, '.system_generated/logs/transcript_full.jsonl'), [
    step('USER_INPUT', { content: 'Read the file' }),
    ...background ? [
      step('PLANNER_RESPONSE', { content: 'It runs in the background.', tool_calls: [{ name: 'run_command', args: { CommandLine: 'make check' } }] }),
      step('GENERIC', { status: 'RUNNING', content: `Created At: ${at}\nTool is running as a background task with task id: ${RAW}/task-6\nTask Description: make check` }),
    ] : [],
    step('PLANNER_RESPONSE', { content: 'Read it.' }),
  ].map((s, n) => JSON.stringify({ ...s, step_index: baseRecords.length + n })).join('\n') + '\n')
  if (shipped) writeFileSync(join(fx.home, 'late'), '')
  await until('the turn settles', () => fx.row()?.last_text === 'Read it.' && fx.row()?.status !== 'working', SLOW)
  assert.equal(fx.runtime.idle(), false, 'the request is still open')
  if (late) {
    writeFileSync(join(fx.home, shipped ? 'more' : 'late'), '')
    await until('it looks at work again', () => fx.row()?.status === 'working', SLOW)
  }
  return { fx, prompts, release: () => writeFileSync(join(fx.home, 'release'), '') }
}
const shown = ({ status, last_text, turn_error, turn_error_kind, turn_error_code, background }) =>
  ({ status, last_text, turn_error, turn_error_kind, turn_error_code, background: background?.map((task) => task.id) })

for (const background of [false, true]) {
  test(`the end of the request ends a turn that late words made look at work again${background ? ', and a command goes on in the background' : ''}`, async (t) => {
    const rows = []
    for (const late of [false, true]) {
      await t.test(late ? 'late words' : 'none', async (t) => {
        const { fx, release } = await answeredTurn(t, { late, background })
        release()
        await until('the turn ends with its request', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
        rows.push(shown(fx.row()))
      })
    }
    const row = { status: 'done', last_text: 'Read it.', turn_error: undefined, turn_error_kind: undefined, turn_error_code: undefined,
      background: background ? [`${RAW}/task-6`] : undefined }
    assert.deepEqual(rows, [row, row])
  })
}

test('with the settle waits of a real companion, a turn that settled behind a command and then used a tool ends with its request', async (t) => {
  const { fx, prompts, release } = await answeredTurn(t, { shipped: true, background: true })
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION, text: 'And the next one' }))?.queued, true)
  release()
  await until('the message goes out', () => prompts().length === 2, SLOW)
  await until('it is answered, and the command goes on', () => fx.row()?.last_text === 'And the next.' && fx.row().background?.length === 1, SLOW)
})

test('a message that waits for such a turn goes out when the request ends', async (t) => {
  const { fx, prompts, release } = await answeredTurn(t)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION, text: 'And the next one' }))?.queued, true)
  release()
  await until('it is sent then', () => prompts().length === 2, SLOW)
  await until('it is answered', () => fx.runtime.idle() && fx.row()?.last_text === 'And the next.', SLOW)
})

test('a message for another model does not cut off such a turn', async (t) => {
  const { fx, prompts, release } = await answeredTurn(t)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION, text: 'And the next one', model: 'test-model' }))?.queued, true)
  await new Promise((ok) => setTimeout(ok, 400)) // longer than an idle request is left open for it
  assert.deepEqual([fx.calls().filter((c) => c.method === 'session/cancel').length, prompts().length, fx.row()?.status], [0, 1, 'working'])
  release()
  await until('it is answered', () => fx.runtime.idle() && fx.row()?.last_text === 'And the next.', SLOW)
})

test('what such a turn was refused meanwhile is said to agy when its request ends', async (t) => {
  const { fx, prompts, release } = await answeredTurn(t, { end: { lateAsk: true },
    resolve: () => ({ allow: false, message: 'Use the saved report instead.', reason: 'readonly_write', answered_by: 'assistant' }) })
  await until('the refusal is given', () => fx.calls().some((c) => c.id === 'late-perm'), SLOW)
  release()
  await until('it is said', () => prompts().length === 2, SLOW)
  assert.match(prompts()[1].params.prompt[0].text, /Use the saved report instead\./)
})

for (const [name, [end, row]] of Object.entries({
  'fails': [{ endError: 'The model stopped.' }, { status: 'idle', turn_error: 'The model stopped.' }],
  'is lost with its process': [{ endExit: true }, { status: 'idle', turn_error: 'agy acp exited (1)', turn_error_kind: 'transient' }],
  'streams an error as its last words': [{ lateText: '⚠ Agent execution terminated due to error.' },
    { status: 'idle', turn_error: 'Agent execution terminated due to error.', turn_error_kind: 'user' }],
  'is stopped by agy': [{ stopReason: 'cancelled' }, { status: 'idle' }],
  'is stopped by the user': [{ stopReason: 'cancelled' }, { status: 'idle' }],
})) {
  test(`such a turn is not done when its request ${name}`, async (t) => {
    const { fx, release } = await answeredTurn(t, { end })
    if (name.endsWith('user')) await fx.node.peer.call('session.interrupt', { session_id: SESSION })
    else release()
    await until('the turn ends', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
    const { last_text: words, background, ...rest } = shown(fx.row())
    assert.deepEqual([words, rest], ['Read it.', { status: undefined, turn_error: undefined, turn_error_kind: undefined, turn_error_code: undefined, ...row }])
  })
}

test('dead crashed turn owner immediately unlocks stuck RUNNING on restart while a live child worker stays protected', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
    snapshotExtra: {
      promptQueue: [{ export: true, reply: 'Recovered from crash.', stopReason: 'end_turn' }],
    },
  })
  // Simulate a previous companion (999991) and its agy child (999992) killed mid-turn with fresh RUNNING in DB.
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')

  // While child agy (999992) is still alive, the runtime must keep protecting the active external turn.
  await fx.restart({ isPidDead: (pid) => pid === 999991 })
  assert.equal(fx.row()?.status, 'working', 'live child agy process must stay working')
  await assertModesHeld(fx.node, fx.calls)
  await assert.rejects(
    fx.node.peer.call('session.send', { session_id: SESSION, text: 'Blocked', restart_worker: true }),
    { code: 'busy', message: 'Antigravity session is busy', data: { delivered: 'none', retryable: true } },
  )

  // Once both old companion and child agy are dead, restart immediately promotes the owner record to a step mark.
  await fx.restart({ isPidDead: (pid) => pid === 999991 || pid === 999992 })
  assert.notEqual(fx.row()?.status, 'working', 'dead crashed owner immediately clears working without quiet wait')
  assert.equal(readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(), String(fx.stepCount))
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Recover now', restart_worker: true })
  await until('crashed session recovers and finishes new turn', () => fx.runtime.idle() && fx.row()?.last_text === 'Recovered from crash.', SLOW)
})

test('abandoned quiet RUNNING without markers unlocks modes, send_now, and cold-start gate while fresh activity or task logs stay protected', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    snapshotExtra: {
      promptQueue: [
        { holdForCancel: true, export: true, stopReason: 'cancelled' },
        { export: true, reply: 'Sent from recovered queue.', stopReason: 'end_turn' },
      ],
    },
    runtimeOpts: { coldStartGateMs: 500 },
  })

  // Queue a follow-up during an active turn with test-model already active so modes warm-loads ACP without invalidating resumeKey.
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Opening turn', model: 'test-model' })
  await until('opening prompt active', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Queued after crash', client_msg_id: 'q-after-crash' }))?.queued, true)
  await until('queued message visible on row', () => fx.row()?.queued?.[0] === 'Queued after crash', SLOW)

  // Simulate companion restart onto a pre-existing stuck DB with NO stale marker and NO completion receipt.
  await fx.runtime.stop()
  rmSync(join(fx.brainDir, STALE_WORKING), { force: true })
  rmSync(join(fx.brainDir, '.persona-turn-completion'), { force: true })
  const transcriptPath = join(fx.brainDir, '.system_generated', 'logs', 'transcript_full.jsonl')
  const staleAt = new Date(Date.now() - 25 * 60_000)
  utimesSync(transcriptPath, staleAt, staleAt)
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 5, staleAt.toISOString())

  // Restart with a fresh active task log first: must stay protected as busy.
  const tasksDir = join(fx.brainDir, '.system_generated', 'tasks')
  mkdirSync(tasksDir, { recursive: true })
  const taskLog = join(tasksDir, 'task-active.log')
  writeFileSync(taskLog, 'still running\n')
  await fx.restart()
  assert.equal(fx.row()?.status, 'working', 'fresh task log keeps quiet RUNNING protected')
  await assertModesHeld(fx.node, fx.calls)
  await assert.rejects(
    fx.node.peer.call('session.queue.send_now', { session_id: SESSION }),
    /Antigravity session is busy/,
  )

  // Age the task log past the quiet window: abandoned RUNNING self-heals across list, cold-start gate, modes, and send_now.
  utimesSync(taskLog, staleAt, staleAt)
  fx.logs.length = 0
  await fx.restart()
  assert.notEqual(fx.row()?.status, 'working', 'abandoned Persona-managed RUNNING self-heals out of working')
  assert.deepEqual(fx.row()?.queued, ['Queued after crash'])

  // Calling modes warm-loads the session into ACP; send_now immediately afterwards must still succeed.
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  assert.equal(
    fx.logs.some((line) => line.includes('external_native_working')),
    false,
    'abandoned RUNNING must not block cold-start gate with external_native_working',
  )
  await fx.node.peer.call('session.queue.send_now', { session_id: SESSION })
  await until('recovered queued message delivered after abandoned RUNNING', () =>
    fx.runtime.idle() && fx.row()?.last_text === 'Sent from recovered queue.', SLOW)
})

// SQLite makes an empty -wal beside a database that is only read, and Persona reads all the time (a page, a checkpoint).
for (const [name, text, status] of [['an empty one, which a reader leaves', '', false], ['one with a write in it', 'frames', true]]) {
  test(`an abandoned conversation that waits for a timer ${status ? 'stays at work' : 'stops working'} beside a fresh -wal: ${name}`, async (t) => {
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Wake me in 14 minutes' })
    await until('the prompt reached agy', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
    await fx.runtime.stop()
    writeFileSync(join(fx.brainDir, STALE_WORKING), '\n') // its turn had ended, so no owner is on record
    const conversations = join(fx.config, 'conversations'), before = new Date(Date.now() - 25 * 60_000)
    mkdirSync(conversations, { recursive: true })
    writeFileSync(join(conversations, `${RAW}.db`), 'data')
    utimesSync(join(conversations, `${RAW}.db`), before, before)
    writeFileSync(join(conversations, `${RAW}.db-wal`), text)
    nativeState(fx, 'IDLE', 6, { ago: 25 * 60_000 })
    await fx.restart()
    assert.equal(fx.row()?.status === 'working', status)
  })
}

test('mid-turn prompt failure persists stale-working mark so restart does not deadlock on stuck RUNNING', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
    snapshotExtra: {
      promptQueue: [
        { error: 'upstream failure' },
        { export: true, reply: 'Recovered after failed turn.', stopReason: 'end_turn' },
      ],
    },
  })

  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Trigger failure' })
  await until('failed turn settled with persisted stale mark', () =>
    fx.runtime.idle() && fx.row()?.turn_error?.includes('upstream failure') &&
    existsSync(join(fx.brainDir, STALE_WORKING)) &&
    readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim() === String(fx.stepCount), SLOW)

  await fx.restart()
  assert.notEqual(fx.row()?.status, 'working')
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Retry after restart', restart_worker: true })
  await until('retry succeeds after restart', () => fx.runtime.idle() && fx.row()?.last_text === 'Recovered after failed turn.', SLOW)
})

test('abandoned unowned native RUNNING skips cold-start gate and allows modes while fresh external RUNNING blocks', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
    runtimeOpts: { coldStartGateMs: 500 },
  })
  // Fresh external RUNNING must block session.modes.
  await assertModesHeld(fx.node, fx.calls)

  // Age both the transcript and summary past the quiet threshold without any Persona ownership markers.
  const staleAt = new Date(Date.now() - 25 * 60_000)
  const transcriptPath = join(fx.brainDir, '.system_generated', 'logs', 'transcript_full.jsonl')
  utimesSync(transcriptPath, staleAt, staleAt)
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', fx.stepCount, staleAt.toISOString())
  fx.logs.length = 0
  await fx.restart()

  // Passive inventory preserves unowned native working status, while cold-start gate and explicit modes recover cleanly.
  assert.equal(fx.row()?.status, 'working')
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  assert.equal(
    fx.logs.some((line) => line.includes('external_native_working')),
    false,
    'abandoned unowned native RUNNING must not emit external_native_working in cold-start gate',
  )
})

test('live crashed turn owner stays busy across quiet files past staleNativeWorkingMs, including EPERM fail-closed, until both pids exit', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    snapshotExtra: {
      promptQueue: [
        { holdForCancel: true, export: true, stopReason: 'cancelled' },
        { export: true, reply: 'Recovered after both pids died.', stopReason: 'end_turn' },
      ],
    },
    runtimeOpts: { coldStartGateMs: 30 },
  })

  // Queue a follow-up before restart so session.queue.send_now exercises the busy gate.
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Opening turn', model: 'test-model' })
  await until('opening prompt active', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  assert.equal((await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Queued during live owner', client_msg_id: 'q-live-owner' }))?.queued, true)
  await until('queued message visible on row', () => fx.row()?.queued?.[0] === 'Queued during live owner', SLOW)

  // Stop runtime, backdate DB, transcript, summary, and task log past staleNativeWorkingMs (default 16 min),
  // and persist an owner record (p:<ownerPid>:<childPid>).
  await fx.runtime.stop()
  rmSync(join(fx.brainDir, '.persona-turn-completion'), { force: true })
  const staleAt = new Date(Date.now() - 25 * 60_000)
  const convDir = join(fx.config, 'conversations')
  mkdirSync(convDir, { recursive: true })
  const convDb = join(convDir, `${RAW}.db`)
  writeFileSync(convDb, 'stub')
  utimesSync(convDb, staleAt, staleAt)
  const transcriptPath = join(fx.brainDir, '.system_generated', 'logs', 'transcript_full.jsonl')
  utimesSync(transcriptPath, staleAt, staleAt)
  const tasksDir = join(fx.brainDir, '.system_generated', 'tasks')
  mkdirSync(tasksDir, { recursive: true })
  const taskLog = join(tasksDir, 'task-quiet.log')
  writeFileSync(taskLog, 'long running step\n')
  utimesSync(taskLog, staleAt, staleAt)
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 5, staleAt.toISOString())
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')

  const errCode = (code) => Object.assign(new Error(code), { code })
  const killByState = (states) => (pid) => {
    const state = states[pid]
    if (state === 'alive') return true
    throw errCode(state || 'ESRCH')
  }

  const protectedCases = [
    ['dead companion with live child worker', { 999991: 'ESRCH', 999992: 'alive' }],
    ['live companion with dead child worker', { 999991: 'alive', 999992: 'ESRCH' }],
    ['EPERM fail-closed on companion with dead child', { 999991: 'EPERM', 999992: 'ESRCH' }],
    ['dead companion with EPERM fail-closed on child', { 999991: 'ESRCH', 999992: 'EPERM' }],
  ]

  for (const [label, states] of protectedCases) {
    fx.logs.length = 0
    const killFn = killByState(states)
    await fx.restart({ coldStartGateMs: 30, isPidDead: (pid) => isPidDead(pid, killFn) })
    assert.equal(fx.row()?.status, 'working', `${label}: listSessions must keep working`)
    await fx.node.peer.call('launchers.models', { refresh: true })
    assert.ok(
      fx.logs.some((line) => line.includes('"source":"external_native_working"')),
      `${label}: coldStartBusy must report external_native_working`,
    )
    await assertModesHeld(fx.node, fx.calls, `${label}: session.modes must stay blocked`)
    await assert.rejects(
      fx.node.peer.call('session.queue.send_now', { session_id: SESSION }),
      /Antigravity session is busy/,
      `${label}: session.queue.send_now must stay blocked`,
    )
    await assert.rejects(
      fx.node.peer.call('session.fork', { session_id: SESSION }),
      /Wait for the current turn to finish before branching/,
      `${label}: session.fork must stay blocked`,
    )
    await assert.rejects(
      fx.node.peer.call('session.rewind', {
        session_id: SESSION,
        prompt: 'Second prompt',
        occurrence: 1,
        prompts_after: 0,
        restore: 'conversation',
      }),
      /Wait for the current turn to finish before rewinding/,
      `${label}: session.rewind must stay blocked`,
    )
    await assert.rejects(
      fx.node.peer.call('session.send', { session_id: SESSION, text: 'Blocked restart', restart_worker: true }),
      /Antigravity session is busy/,
      `${label}: session.send restart_worker must stay blocked`,
    )
    await assert.rejects(
      fx.node.peer.call('session.send', { session_id: SESSION, text: 'Blocked policy', supervision_instructions: 'New policy.' }),
      /Wait for the current turn to finish before changing supervision policy/,
      `${label}: session.send policy change must stay blocked`,
    )
    assert.equal(
      readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(),
      'p:999991:999992',
      `${label}: owner marker must remain intact`,
    )
  }

  // Once both owner and child exit (ESRCH), restart upgrades the owner marker to a step mark and unlocks recovery.
  fx.logs.length = 0
  const bothDead = killByState({ 999991: 'ESRCH', 999992: 'ESRCH' })
  await fx.restart({ coldStartGateMs: 30, isPidDead: (pid) => isPidDead(pid, bothDead) })
  assert.notEqual(fx.row()?.status, 'working', 'dead owner and child must clear working')
  assert.equal(readFileSync(join(fx.brainDir, STALE_WORKING), 'utf8').trim(), '5', 'dead owner upgrades to step mark')
  await fx.node.peer.call('launchers.models', { refresh: true })
  assert.equal(
    fx.logs.some((line) => line.includes('external_native_working')),
    false,
    'dead owner must not trigger external_native_working in coldStartBusy',
  )
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
  const forked = await fx.node.peer.call('session.fork', { session_id: SESSION })
  assert.equal(forked.session_id, `agy-${FORK_ID}`)
  await fx.node.peer.call('session.queue.send_now', { session_id: SESSION })
  await until('queued message delivers after dead owner recovery', () =>
    fx.runtime.idle() && fx.row()?.last_text === 'Recovered after both pids died.', SLOW)
})

test('unexpected agy acp exit (code=2) guards against late SQLite RUNNING flush while genuine new external steps still unmask', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'agy-crash-stale-'))
  const config = join(home, 'config')
  const logs = join(config, 'brain', RAW, '.system_generated/logs')
  mkdirSync(logs, { recursive: true })
  writeFileSync(join(logs, 'transcript_full.jsonl'), baseRecords.map((r) => JSON.stringify(r)).join('\n') + '\n')
  const db = new DatabaseSync(join(config, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  const setSummary = (status, count, modifiedAt = new Date().toISOString()) => {
    db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)')
      .run(RAW, status, count, 'Crash stale example', JSON.stringify([`file://${home}`]), modifiedAt)
  }
  // Start IDLE at step_count=4 so finishNative is NOT nativeWorking when agy acp crashes.
  setSummary('CASCADE_RUN_STATUS_IDLE', 4)

  const crashFake = join(home, 'fake-crash-acp.mjs')
  writeFileSync(crashFake, `
import { createInterface } from 'node:readline'
if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...v }) + '\\n')
createInterface({ input: process.stdin }).on('line', (line) => {
  const req = JSON.parse(line)
  if (req.method === 'initialize') return send({ id: req.id, result: { agentInfo: { version: '1.6.0' }, agentCapabilities: { sessionCapabilities: {} } } })
  if (req.method === 'session/resume' || req.method === 'session/new') {
    return send({ id: req.id, result: { sessionId: req.params?.sessionId || '${RAW}', modes: { currentModeId: 'default', availableModes: [{ id: 'default', name: 'Default' }] }, models: { currentModelId: 'test-model', availableModels: [{ modelId: 'test-model', name: 'Test Model' }] } } })
  }
  if (req.method === 'session/prompt') process.exit(2)
  if (req.id !== undefined) send({ id: req.id, result: {} })
})
`)
  const binary = join(home, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${crashFake}' "$@"\n`)
  chmodSync(binary, 0o700)

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir: config, agyBin: binary, socketPath: node.path, log: () => {} })
  runtime.start()
  t.after(async () => { await runtime.stop(); db.close(); rmSync(home, { recursive: true, force: true }) })
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  await until('initial inventory', () => row()?.status === 'done', SLOW)

  await node.peer.call('session.send', { session_id: SESSION, text: 'Trigger crash' })
  await until('crash settled with turn_error', () => runtime.idle() && row()?.turn_error === 'agy acp exited (2)', SLOW)
  assert.notEqual(row()?.status, 'working')
  assert.equal(row()?.turn_error_kind, 'transient')
  assert.equal(readFileSync(join(config, 'brain', RAW, STALE_WORKING), 'utf8').trim(), '4')

  // Simulate a post-crash SQLite WAL flush bumping step_count (4 -> 5) with RUNNING status.
  setSummary('CASCADE_RUN_STATUS_RUNNING', 5)
  await node.peer.call('session.rename', { session_id: SESSION, title: 'After post-crash flush' })
  await until('post-crash flush stays non-working', () => row()?.title === 'After post-crash flush' && row()?.status !== 'working', SLOW)
  assert.equal(readFileSync(join(config, 'brain', RAW, STALE_WORKING), 'utf8').trim(), '5')

  // A subsequent genuinely new external process writing further steps (5 -> 6) still unmasks working.
  setSummary('CASCADE_RUN_STATUS_RUNNING', 6)
  await node.peer.call('session.rename', { session_id: SESSION, title: 'Desktop took over' })
  await until('genuine new external steps unmask working', () => row()?.title === 'Desktop took over' && row()?.status === 'working', SLOW)
})

test('same-process dead childPid owner record immediately unlocks stuck RUNNING without quiet wait', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_RUNNING',
  })
  writeFileSync(join(fx.brainDir, STALE_WORKING), `p:${process.pid}:999992\n`)
  await fx.restart({ isPidDead: (pid) => pid === 999992 })
  assert.notEqual(fx.row()?.status, 'working', 'same-process dead childPid must immediately clear working')
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })
})

const wakePromptPlan = [
  { toolStart: true, export: true, reply: 'Answer.', stopReason: 'end_turn', wakeOnFile: 'trigger-wake' },
]

async function startAutonomousWake(fx) {
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Go' })
  await until('foreground finished before wake', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
  writeFileSync(join(fx.home, 'trigger-wake'), '')
  await until('autonomous wake working', () => !fx.runtime.idle() && fx.row()?.status === 'working', SLOW)
  return fx.calls().filter((c) => c.worker).at(-1).worker
}

const ownerMark = (fx) => {
  const path = join(fx.brainDir, STALE_WORKING)
  return existsSync(path) ? readFileSync(path, 'utf8').trim() : ''
}

test('autonomous wake records a live owner and restart recovers immediately after the child exits', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: wakePromptPlan,
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  const childPid = await startAutonomousWake(fx)
  assert.equal(ownerMark(fx), `p:${process.pid}:${childPid}`, 'wake turn must persist its acp owner')

  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 20)
  await fx.restart()
  assert.notEqual(fx.row()?.status, 'working', 'dead wake owner must clear working without the quiet wait')
  assert.equal(ownerMark(fx), '20', 'dead owner upgrades to the native step mark')
})

test('autonomous wake owner stays protected while its agy child is still alive after restart', async (t) => {
  let childPid
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: wakePromptPlan,
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000, isPidDead: (pid) => (pid === childPid ? false : isPidDead(pid)) },
  })
  childPid = await startAutonomousWake(fx) // it outlives the companion that stops, too
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 20)

  await fx.restart()
  assert.equal(fx.row()?.status, 'working', 'live wake child must keep the conversation working')
  assert.equal(ownerMark(fx), `p:${process.pid}:${childPid}`, 'live owner marker must remain intact')
})

test('retiring an idle autonomous wake clears the owner marker without leaving residue', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: wakePromptPlan,
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 100 },
  })
  await startAutonomousWake(fx)
  assert.match(ownerMark(fx), /^p:\d+:\d+$/, 'wake turn owns the marker while active')

  await until('autonomous wake retired on inactivity', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
  assert.equal(ownerMark(fx), '', 'retired idle wake must not leave an owner marker')
})

test('a user message taking over an autonomous wake replaces the owner marker instead of clearing it', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [
      ...wakePromptPlan,
      { holdForCancel: true, export: true, stopReason: 'cancelled' },
    ],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  const wakeChildPid = await startAutonomousWake(fx)
  assert.equal(ownerMark(fx), `p:${process.pid}:${wakeChildPid}`)

  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Take over' })
  await until('user prompt active after wake', () => fx.calls().filter((c) => c.method === 'session/prompt').length === 2, SLOW)
  const userChildPid = fx.calls().filter((c) => c.worker).at(-1).worker
  assert.equal(userChildPid, wakeChildPid, 'the same acp worker serves the takeover turn')
  assert.equal(ownerMark(fx), `p:${process.pid}:${userChildPid}`, 'takeover must keep a live owner marker')

  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 20)
  await fx.restart()
  assert.notEqual(fx.row()?.status, 'working', 'takeover owner must recover immediately after the child exits')
  assert.equal(ownerMark(fx), '20')
})


test('autonomous wake clears its owner after the complete export, before the idle window', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [{ ...wakePromptPlan[0], wakeReply: 'Answer.', wakeExport: true }],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  await startAutonomousWake(fx)
  assert.match(ownerMark(fx), /^p:\d+:\d+$/, 'owner exists while the wake is active')
  // The native summary advances past the exported reply while staying IDLE.
  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 9)

  // The fake exports the complete reply immediately; retirement must not wait for the idle window.
  await until('wake export retired without waiting for the idle window', () =>
    fx.runtime.idle() && fx.row()?.status !== 'working' && ownerMark(fx) === '', SLOW)
})

// What Antigravity can already have written when the runtime receives the first update about a wake.
const FINISHED_NOTICE = 'Background command finished.'
const WAKE_REPLY = 'The build passed.'
const wakeItemPage = async (fx) =>
  (await fx.node.peer.call('session.items', { session_id: SESSION, limit: 50 })).items

for (const [label, early, extra] of [
  ['its command was written', 1, {}],
  ['its command and output were written', 2, {}],
  ['all its steps were written', 3, {}],
  ['only the finish notice was written', 1, { wakeNotice: FINISHED_NOTICE }],
  ['the finish notice and command were written', 2, { wakeNotice: FINISHED_NOTICE }],
  ['the finish notice and all answer steps were written', 4, { wakeNotice: FINISHED_NOTICE }],
]) {
  test(`a wake ends with its reply when ${label} before the runtime notices it`, async (t) => {
    const fx = await setupSession(t, {
      triggerStale: 'none',
      summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
      promptPlan: [{
        ...wakePromptPlan[0], wakeReply: WAKE_REPLY, wakeExport: true,
        wakeStepsFirst: early, ...extra,
      }],
      runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
    })
    await startAutonomousWake(fx)
    fx.setSummary('CASCADE_RUN_STATUS_IDLE', extra.wakeNotice ? 10 : 9)

    await until('the wake ended with its reply before the idle window', () =>
      fx.runtime.idle() && fx.row()?.status !== 'working' && ownerMark(fx) === '', 5_000)

    const items = await wakeItemPage(fx)
    assert.equal(items.filter((item) => item.text === WAKE_REPLY).length, 1, 'the reply is shown once')
    assert.equal(
      items.filter((item) => item.kind === 'tool_use' && item.tool_input?.command === 'echo wake').length,
      1,
      'the wake command is shown once',
    )
  })
}

test('a second consecutive wake ends with its reply when its steps were written early too', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [{
      ...wakePromptPlan[0], wakeReply: WAKE_REPLY, wakeExport: true,
      wakeStepsFirst: 4, wakeNotice: FINISHED_NOTICE, wakes: [{}, {}],
    }],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  await startAutonomousWake(fx)
  for (const stepCount of [10, 14]) {
    if (stepCount > 10) {
      writeFileSync(join(fx.home, 'trigger-wake'), '')
      await until('the second wake is working', () => !fx.runtime.idle() && fx.row()?.status === 'working', SLOW)
    }
    fx.setSummary('CASCADE_RUN_STATUS_IDLE', stepCount)
    await until(`the wake ended at native step count ${stepCount}`, () =>
      fx.runtime.idle() && fx.row()?.status !== 'working' && ownerMark(fx) === '', 5_000)
  }

  const items = await wakeItemPage(fx)
  assert.equal(items.filter((item) => item.text === WAKE_REPLY).length, 2, 'each wake reply is shown once')
  assert.equal(
    items.filter((item) => item.kind === 'tool_use' && item.tool_input?.command === 'echo wake').length,
    2,
    'each wake command is shown once',
  )
})

test('a wake after one that never replied keeps the steps of that one and goes on working', async (t) => {
  const idle = 700
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [{ ...wakePromptPlan[0], wakeNotice: FINISHED_NOTICE, wakes: [
      { wakeReply: WAKE_REPLY, wakeExport: true, wakeStepsFirst: 4 },
      { wakeStepsFirst: 3 }, // the notice, a command and its output, and then nothing: the idle limit ends it
      { wakeStepsFirst: 0 },
    ] }],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: idle },
  })
  const commands = async () =>
    (await wakeItemPage(fx)).filter((item) => item.kind === 'tool_use' && item.tool_input?.command === 'echo wake').length
  const wake = async () => {
    writeFileSync(join(fx.home, 'trigger-wake'), '')
    await until('the next wake works', () => !fx.runtime.idle() && fx.row()?.status === 'working', SLOW)
  }
  const ended = (what) => until(what, () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
  await startAutonomousWake(fx)
  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 10)
  await ended('the first wake ended')
  await wake()
  await ended('the second wake ran into its idle limit')
  assert.equal(await commands(), 2, 'one command from each wake')
  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 14)
  await wake()
  assert.ok(await commands() >= 2, 'the second wake is still there')
  await new Promise((done) => setTimeout(done, idle / 2))
  assert.equal(fx.row()?.status, 'working', 'and its steps do not end the third')
  assert.ok(await commands() >= 2)
})

test('the finish notice and a compaction checkpoint written before a wake stay in history while it runs', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [{
      ...wakePromptPlan[0], wakeReply: WAKE_REPLY, wakeExport: true,
      wakeStepsFirst: 2, wakeCheckpoint: true, wakeNotice: FINISHED_NOTICE,
    }],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  await startAutonomousWake(fx)
  const checkpointNotices = async () =>
    (await wakeItemPage(fx)).filter((item) => item.kind === 'notice' && item.text === '上下文已压缩').length
  assert.equal(await checkpointNotices(), 1, 'the checkpoint stays visible while the wake runs')

  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 11)
  await until('the wake ended with its reply', () =>
    fx.runtime.idle() && fx.row()?.status !== 'working', 5_000)

  assert.equal(await checkpointNotices(), 1, 'the checkpoint remains in history after the wake ends')
  const items = await wakeItemPage(fx)
  assert.equal(items.filter((item) => item.text === WAKE_REPLY).length, 1)
})

test('a watched client shows early wake steps once when the wake is noticed late', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [{
      ...wakePromptPlan[0], wakeReply: WAKE_REPLY, wakeExport: true,
      wakeStepsFirst: 2, wakeNotice: FINISHED_NOTICE, wakeNoticedOnFile: 'noticed',
    }],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  await fx.node.peer.call('session.watch', { session_id: SESSION })
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Go' })
  await until('foreground finished before the wake', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)

  const toolUseIdsByHistory = () => {
    const byHistory = new Map()
    for (const batch of fx.node.all('session.items')) {
      for (const item of batch.items ?? []) {
        if (item.kind === 'tool_use') {
          if (!byHistory.has(batch.history)) byHistory.set(batch.history, new Set())
          byHistory.get(batch.history).add(item.id)
        }
      }
    }
    return [...byHistory.values()].map((ids) => [...ids])
  }

  writeFileSync(join(fx.home, 'trigger-wake'), '')
  await until('the command was pushed as history', () => toolUseIdsByHistory().length === 1, SLOW)
  writeFileSync(join(fx.home, 'noticed'), '')
  await until('the wake is working after the late notice', () =>
    !fx.runtime.idle() && fx.row()?.status === 'working', SLOW)
  await until('the command is pushed again as the wake own row', () =>
    toolUseIdsByHistory().reduce((total, ids) => total + ids.length, 0) > 1, SLOW)

  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 10)
  await until('the wake ended', () => fx.runtime.idle() && fx.row()?.status !== 'working', 5_000)

  for (const ids of toolUseIdsByHistory()) assert.equal(ids.length, 1, 'one tool row id per history')
  const items = await wakeItemPage(fx)
  assert.equal(
    items.filter((item) => item.kind === 'tool_use' && item.tool_input?.command === 'echo wake').length,
    1,
    'the current page shows the command once',
  )
})

test('a client that read early wake steps as history reads the replacement page, also after a restart', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [{
      ...wakePromptPlan[0], wakeReply: WAKE_REPLY, wakeExport: true,
      wakeStepsFirst: 2, wakeNotice: FINISHED_NOTICE, wakeNoticedOnFile: 'noticed',
    }],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Go' })
  await until('foreground finished before the wake', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)

  writeFileSync(join(fx.home, 'trigger-wake'), '')
  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 8)
  const commandIds = (page) => page.items
    .filter((item) => item.kind === 'tool_use' && item.tool_input?.command === 'echo wake')
    .map((item) => item.id)
  let readPage
  await until('the command is on the page as history', async () => {
    readPage = await fx.node.peer.call('session.items', { session_id: SESSION, limit: 50 })
    return commandIds(readPage).length === 1
  }, SLOW)

  writeFileSync(join(fx.home, 'noticed'), '')
  await until('the wake is working after the late notice', () =>
    !fx.runtime.idle() && fx.row()?.status === 'working', SLOW)
  const duringWake = await fx.node.peer.call('session.items', { session_id: SESSION, limit: 50 })
  assert.notEqual(duringWake.history, readPage.history, 'the wake rows use a replacement history')
  assert.equal(duringWake.items.filter((item) => item.kind === 'tool_use').length, 1, 'the command row is carried as the wake own row')
  const epochFile = join(fx.brainDir, '.persona-history-epoch')
  assert.notEqual(readFileSync(epochFile, 'utf8').trim(), readPage.history.split(':').at(-1),
    'the old history epoch is replaced on disk')

  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 10)
  await until('the wake ended', () => fx.runtime.idle() && fx.row()?.status !== 'working', 5_000)
  await fx.restart()
  const afterRestart = await fx.node.peer.call('session.items', { session_id: SESSION, limit: 50 })
  assert.notEqual(afterRestart.history, readPage.history, 'the replacement history survives the restart')
  assert.equal(
    afterRestart.items.filter((item) => item.kind === 'tool_use' && item.tool_input?.command === 'echo wake').length,
    1,
    'the command stays shown once after restart',
  )
})

test('stopping an autonomous wake clears the owner marker', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: wakePromptPlan,
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  await startAutonomousWake(fx)
  assert.match(ownerMark(fx), /^p:\d+:\d+$/)

  await fx.node.peer.call('session.interrupt', { session_id: SESSION })
  await until('stopped wake retired', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
  assert.equal(ownerMark(fx), '', 'Stop must not leave a live-owner marker behind')
})

// What Antigravity's database says of a conversation, with a last write that long ago.
function nativeState(fx, status, steps, { waits = true, ago = 0 } = {}) {
  const at = new Date(Date.now() - ago)
  fx.db.prepare('UPDATE conversation_summaries SET status = ?, step_count = ?, not_fully_idle = ?, last_modified_time = ? WHERE conversation_id = ?')
    .run(`CASCADE_RUN_STATUS_${status}`, steps, waits ? 1 : 0, at.toISOString(), RAW)
  utimesSync(join(fx.brainDir, '.system_generated/logs/transcript_full.jsonl'), at, at)
}

// A switch of the companion ends its agy too. Whatever the turn was at then, and whatever its agy still wrote on the way
// down, the next companion does not show it at work, and one after that says the same.
for (const [name, status, late] of [
  ['at work', 'RUNNING', 0], ['at work, with a last step written late', 'RUNNING', 1],
  ['waiting for a background command', 'IDLE', 0], ['waiting for a background command, with two steps written late', 'IDLE', 2],
]) {
  test(`a turn cut by the switch of the companion stops working: ${name}`, async (t) => {
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Go on' })
    await until('the prompt reached agy', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
    nativeState(fx, status, 8)
    await until('working', () => fx.row()?.status === 'working', SLOW)
    const stopped = fx.runtime.stop()
    nativeState(fx, status, 8 + late) // agy writes on its way down
    await stopped
    assert.equal(ownerMark(fx), String(8 + late), 'the companion settles what it cut, once agy is gone')
    for (const again of [false, true]) {
      await fx.restart()
      assert.notEqual(fx.row()?.status, 'working', again ? 'after a second switch' : 'after the switch')
      assert.equal(ownerMark(fx), String(8 + late))
    }
    nativeState(fx, 'RUNNING', 9 + late) // somebody goes on with it
    await assertModesHeld(fx.node, fx.calls)
    await until('working again', () => fx.row()?.status === 'working', SLOW)
  })
}

// A subagent's conversation, or a terminal's, has no owner on record.
const deadLook = { quietMs: 60_000, betweenMs: 60, restMs: 60 }
for (const status of ['RUNNING', 'IDLE']) {
  for (const [name, oldest, dead] of [
    ['every agy started after its last write', 1800_000, true],
    ['an agy from before its last write still runs', 7200_000, false],
    ['nobody can tell which agy runs', undefined, false],
  ]) {
    test(`a conversation without an owner, ${status}, ${dead ? 'stops working' : 'stays at work'}: ${name}`, async (t) => {
      const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
      nativeState(fx, status, 6, { ago: 3600_000 })
      let looks = 0
      const opts = { deadLook, staleNativeWorkingMs: 24 * 3600_000, processes: async () => { looks++; return oldest && { oldest_agy: { pid: process.pid, at: Date.now() - oldest }, commands: {} } } }
      await fx.restart(opts)
      if (!dead) {
        await until('it was looked at', () => looks >= 1, SLOW)
        await new Promise((ok) => setTimeout(ok, 5 * deadLook.betweenMs))
        assert.equal(fx.row()?.status, 'working')
        return
      }
      await until('no longer at work', () => fx.row()?.status !== 'working', SLOW)
      assert.equal(ownerMark(fx), '6')
      await fx.restart({ ...opts, processes: async () => undefined })
      assert.notEqual(fx.row()?.status, 'working', 'the next companion knows')
      nativeState(fx, 'RUNNING', 7)
      await assertModesHeld(fx.node, fx.calls)
      await until('at work again once it writes', () => fx.row()?.status === 'working', SLOW)
    })
  }
}

// raw_summary with the parent (5) and the root (6) in its trajectory metadata (17).
const lineageBlob = (parentId, rootId) => {
  const field = (n, bytes) => [...(n < 16 ? [n * 8 + 2] : [(n * 8 + 2) % 128 | 128, n >> 4]), bytes.length, ...bytes]
  return Uint8Array.from(field(17, [...(parentId ? field(5, Buffer.from(parentId)) : []), ...(rootId ? field(6, Buffer.from(rootId)) : [])]))
}
// An agy left open in a terminal says which conversation it has by the lock it holds, and leaves the lock's file behind.
for (const [name, { column = '', raw = ['', RAW], opened = [], task }, dead] of [
  ['nobody is above it and no terminal had it', {}, true],
  ['a terminal had it', { opened: [RAW] }, false],
  ['no terminal had it or its parent', { column: FORK_ID, raw: [FORK_ID, FORK_ID] }, true],
  ['a terminal had the parent in its row', { column: FORK_ID, raw: ['', FORK_ID], opened: [FORK_ID] }, false],
  ['a terminal had the parent that only raw_summary names', { raw: [FORK_ID, FORK_ID], opened: [FORK_ID] }, false],
  ['a terminal had the parent, which only its own transcript tells', { opened: [FORK_ID], task: true }, false],
  ['only its root is known', { raw: ['', FORK_ID] }, false],
  ['its lineage is not known', { raw: ['', ''] }, false],
]) {
  test(`beside an older agy in a terminal, a conversation without an owner ${dead ? 'stops working' : 'stays at work'}: ${name}`, async (t) => {
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    fx.db.exec("ALTER TABLE conversation_summaries ADD COLUMN parent_conversation_id TEXT NOT NULL DEFAULT ''; ALTER TABLE conversation_summaries ADD COLUMN raw_summary BLOB")
    fx.db.prepare("INSERT INTO conversation_summaries (conversation_id, status, not_fully_idle, killed, step_count, title, workspace_uris, last_modified_time, raw_summary) VALUES (?, 'CASCADE_RUN_STATUS_IDLE', 0, 0, 1, '', '[]', ?, ?)").run(FORK_ID, at, lineageBlob('', FORK_ID))
    fx.db.prepare('UPDATE conversation_summaries SET parent_conversation_id = ?, raw_summary = ? WHERE conversation_id = ?').run(column, lineageBlob(...raw), RAW)
    mkdirSync(join(fx.config, 'presence'))
    for (const id of opened) writeFileSync(join(fx.config, 'presence', `${id}.lock`), '')
    if (task) {
      const logs = join(fx.config, 'brain', FORK_ID, '.system_generated/logs')
      mkdirSync(logs, { recursive: true })
      writeFileSync(join(logs, 'transcript_full.jsonl'), [
        { step_index: 0, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, tool_calls: [{ name: 'invoke_subagent' }] },
        { step_index: 1, type: 'GENERIC', status: 'DONE', created_at: at, content: `Created At: ${at}\nCompleted At: ${at}\nCreated the following subagent:\n${JSON.stringify({ conversationId: RAW })}` },
      ].map((step) => JSON.stringify(step)).join('\n') + '\n')
    }
    nativeState(fx, 'IDLE', 6, { ago: 3600_000 })
    let looks = 0
    await fx.restart({ deadLook, staleNativeWorkingMs: 24 * 3600_000,
      processes: async () => { looks++; return { oldest_agy: { pid: process.pid, at: Date.now() - 7200_000 }, oldest_unplaced: null, commands: {} } } })
    if (dead) return until('no longer at work', () => ownerMark(fx) === '6', SLOW)
    await until('it was looked at', () => looks >= 1, SLOW)
    await new Promise((ok) => setTimeout(ok, 5 * deadLook.betweenMs))
    assert.equal(ownerMark(fx), '')
  })
}

// Whoever works on it may be on another computer then. A turn of this companion's own is known all the same.
test('with its data on a shared disk, a conversation without an owner stays at work, and a cut turn does not', async (t) => {
  const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
  nativeState(fx, 'IDLE', 6, { ago: 3600_000 })
  let looks = 0, asked
  const opts = { ...deadOwner, deadLook, cutCommandMs: 40, staleNativeWorkingMs: 24 * 3600_000, ownDisk: (paths) => { asked = paths; return false },
    processes: async () => { looks++; return { oldest_agy: null, commands: {} } } }
  await fx.restart(opts)
  await until('it was asked where the data is', () => asked, SLOW)
  assert.deepEqual(asked, [fx.config, join(fx.config, 'brain'), join(fx.config, 'conversations')])
  await new Promise((ok) => setTimeout(ok, 5 * deadLook.betweenMs))
  assert.deepEqual([fx.row()?.status, looks], ['working', 0])
  startsBackgroundCommand(fx)
  nativeState(fx, 'IDLE', 7)
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
  await fx.restart(opts)
  await until('its turn was cut, and its command is gone', () => fx.row()?.turn_error === cutCommandText.ended, SLOW)
  assert.notEqual(fx.row().status, 'working')
})

// The transcript of a turn that started a command in the background and has not heard of its end.
// kept: which of its steps the record still has.
function startsBackgroundCommand(fx, args = {}, kept = (steps) => steps) {
  const at = new Date().toISOString()
  appendFileSync(join(fx.brainDir, '.system_generated/logs/transcript_full.jsonl'), kept([
    { step_index: 4, type: 'USER_INPUT', status: 'DONE', created_at: at, content: 'Run the long check' },
    { step_index: 5, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: at, content: 'It runs in the background.', tool_calls: [{ name: 'run_command', args: { CommandLine: 'make check', ...args } }] },
    { step_index: 6, type: 'GENERIC', status: 'RUNNING', created_at: at, content: `Created At: ${at}\nTool is running as a background task with task id: ${RAW}/task-6\nTask Description: make check` },
  ]).map((step) => JSON.stringify(step)).join('\n') + '\n')
}

const deadOwner = { isPidDead: (pid) => pid === 999991 || pid === 999992 }
// All that runs of Antigravity: an agy from before, and what the conversation's commands left.
const commandsOf = (...starts) => async () => ({ oldest_agy: { pid: process.pid, at: Date.now() - 7200_000 }, commands: { [RAW]: starts } })

test('a session cut while a background command runs says so, and says when the command is gone, after every switch the same', async (t) => {
  const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
  startsBackgroundCommand(fx)
  nativeState(fx, 'IDLE', 7)
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
  let running = commandsOf(Date.now())
  const opts = { ...deadOwner, processes: () => running(), cutCommandMs: 40 }
  const says = (left) => () => fx.row()?.turn_error === cutCommandText[left]
  await fx.restart(opts)
  await until('it says that the command still runs', says('running'), SLOW)
  assert.notEqual(fx.row().status, 'working')
  const turn = () => [fx.row().rev, fx.row().updated_at] // by which a manager knows that it was told of this turn already
  const told = turn()
  assert.deepEqual([fx.row().turn_error_kind, fx.row().turn_error_code], ['user', 'foreground_unconfirmed'])
  assert.equal(fx.row().agy_pane_background?.length, 1, 'the row still lists the command')

  await fx.restart(opts)
  await until('the next companion says the same', says('running'), SLOW)

  running = commandsOf(Date.now() - 3600_000) // a server from before is all that is left
  await until('it does not claim more than it knows', says('unknown'), SLOW)
  running = commandsOf()
  await until('it says that the command is gone', says('ended'), SLOW)
  assert.deepEqual(turn(), told)
  assert.equal(fx.row().agy_pane_background, undefined)

  await fx.restart(opts)
  await until('the next companion finds the same', says('ended'), SLOW)
  assert.deepEqual(turn(), told)

  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Interrupt me' })
  await until('the next message takes the words away', () => fx.row()?.turn_error === undefined, SLOW)
  assert.equal(readFileSync(join(fx.brainDir, CUT_TURN), 'utf8').trim(), '')
})

for (const [name, kept] of Object.entries({
  'lost the step that started it': (steps) => steps.filter((step) => step.type !== 'PLANNER_RESPONSE'),
  'cut its calls off': (steps) => steps.map((step) => step.type === 'PLANNER_RESPONSE' ? { ...step, tool_calls: [], truncated_fields: ['tool_calls'] } : step),
})) {
  test(`a cut turn may have waited for a command when its record ${name}: it is said while something runs, and not after`, async (t) => {
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    startsBackgroundCommand(fx, {}, kept)
    nativeState(fx, 'IDLE', 7)
    writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
    let running = commandsOf(Date.now())
    const opts = { ...deadOwner, processes: () => running(), cutCommandMs: 40 }
    await fx.restart(opts)
    await until('it says that a command may still run', () => fx.row()?.turn_error === cutCommandText.unknown, SLOW)
    assert.notEqual(fx.row().status, 'working')
    running = commandsOf()
    await until('the words go with the command', () => fx.row()?.turn_error === undefined, SLOW)
    await until('nothing is left to look after', () => readFileSync(join(fx.brainDir, CUT_TURN), 'utf8').trim() === '', SLOW)
    await fx.restart(opts)
    assert.equal(fx.row()?.turn_error, undefined)
  })
}

// The conversation and its commands run on another computer then. What runs here says nothing about them.
test('nothing is taken for dead or gone in a remote project', async (t) => {
  const remote = { remoteAgent: true, runtime: 'agy-remote', launcher: 'agy-remote', prefix: 'agyr-', ...deadOwner, deadLook, cutCommandMs: 40, staleNativeWorkingMs: 24 * 3600_000 }
  let looks = 0
  const processes = async () => { looks++; return { commands: {} } }
  const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE', features: ['remote_agent'], runtimeOpts: { ...remote, processes } })
  startsBackgroundCommand(fx)
  nativeState(fx, 'IDLE', 7, { ago: 3600_000 })
  await fx.restart()
  await new Promise((ok) => setTimeout(ok, 5 * deadLook.betweenMs))
  assert.equal(fx.row()?.status, 'working', 'nobody here can tell that it died')
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
  await fx.restart()
  await until('its turn was cut, and its command may still run', () => fx.row()?.turn_error === cutCommandText.unknown, SLOW)
  await new Promise((ok) => setTimeout(ok, 200))
  assert.equal(fx.row()?.turn_error, cutCommandText.unknown)
  assert.equal(fx.row().agy_pane_background?.length, 1, 'the row still lists the command')
  assert.equal(looks, 0)
})

test('a service that a cut turn left stays on the list when the command is gone', async (t) => {
  const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
  startsBackgroundCommand(fx, {}, ([input, calls, started]) => [
    input, { ...calls, tool_calls: [...calls.tool_calls, { name: 'run_command', args: { CommandLine: 'serve', IsDaemon: true } }] },
    started, { ...started, step_index: 7, content: started.content.replace('task-6', 'task-7').replace('make check', 'serve') },
  ])
  nativeState(fx, 'IDLE', 8)
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
  await fx.restart({ ...deadOwner, processes: commandsOf(), cutCommandMs: 40 })
  await until('it says that the command is gone', () => fx.row()?.turn_error === cutCommandText.ended, SLOW)
  assert.deepEqual(fx.row().agy_pane_background?.map((task) => task.id), [`${RAW}/task-7`])
})

for (const [name, setup] of Object.entries({
  'the user stopped it': async (t) => { const fx = await setupSession(t); startsBackgroundCommand(fx); return fx },
  'it waited for nothing': async (t) => {
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
    return fx
  },
  'what runs is a service': async (t) => {
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    startsBackgroundCommand(fx, { IsDaemon: true })
    writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
    return fx
  },
  'what runs is of another tool': async (t) => {
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    startsBackgroundCommand(fx, {}, ([input, calls, started]) => [input, { ...calls, tool_calls: [{ name: 'example_tool', args: {} }] }, started])
    writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
    return fx
  },
  'what the record does not place is of an earlier turn': async (t) => {
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    startsBackgroundCommand(fx, {}, (steps) => steps.filter((step) => step.type !== 'PLANNER_RESPONSE'))
    appendFileSync(join(fx.brainDir, '.system_generated/logs/transcript_full.jsonl'), JSON.stringify({ step_index: 7, type: 'USER_INPUT', status: 'DONE', created_at: new Date(Date.now() + 50).toISOString(), content: 'Something else' }) + '\n')
    writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
    return fx
  },
  'an older companion stopped it since': async (t) => { // it does not know the record of the cut
    const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
    startsBackgroundCommand(fx)
    writeFileSync(join(fx.brainDir, CUT_TURN), '3')
    writeFileSync(join(fx.brainDir, STALE_WORKING), '7\n')
    return fx
  },
})) {
  test(`a session that is not at work after a switch says nothing of a command when ${name}`, async (t) => {
    const fx = await setup(t)
    nativeState(fx, 'IDLE', name === 'the user stopped it' ? fx.stepCount : 7)
    await fx.restart({ ...deadOwner, processes: commandsOf(Date.now()) })
    await new Promise((ok) => setTimeout(ok, 300))
    assert.notEqual(fx.row()?.status, 'working')
    assert.equal(fx.row()?.turn_error, undefined)
  })
}

test('the subagents of a cut turn were cut with it, also while an older agy lives', async (t) => {
  const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
  const [child, grandchild, taken] = ['c', 'd', 'e'].map((c) => `${c.repeat(8)}-2222-4333-8444-555555555555`)
  const file = (id) => join(fx.config, 'brain', id, '.system_generated/logs/transcript_full.jsonl')
  const ago = (ms) => new Date(Date.now() - ms)
  const invokes = (from, ...ids) => ids.flatMap((id, n) => [
    { step_index: from + 2 * n, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: ago(9000).toISOString(), tool_calls: [{ name: 'invoke_subagent' }] },
    { step_index: from + 2 * n + 1, type: 'GENERIC', status: 'DONE', created_at: ago(9000).toISOString(),
      content: `Created At: ${ago(9000).toISOString()}\nCompleted At: ${ago(9000).toISOString()}\nCreated the following subagent:\n${JSON.stringify({ conversationId: id })}\nThe subagent will send you a message when done.` },
  ]).map((step) => JSON.stringify(step)).join('\n') + '\n'
  const conversation = (id, records, wroteAgo) => {
    mkdirSync(join(fx.config, 'brain', id, '.system_generated/logs'), { recursive: true })
    writeFileSync(file(id), records)
    utimesSync(file(id), ago(wroteAgo), ago(wroteAgo))
    fx.db.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 1, 0, ?, ?, ?, ?)')
      .run(id, 'CASCADE_RUN_STATUS_RUNNING', 2, 'Subagent', JSON.stringify([`file://${fx.home}`]), ago(wroteAgo).toISOString())
  }
  appendFileSync(join(fx.brainDir, '.system_generated/logs/transcript_full.jsonl'), invokes(4, child, taken))
  conversation(child, invokes(0, grandchild), 90_000)
  conversation(grandchild, invokes(0), 90_000)
  conversation(taken, invokes(0), 1000) // somebody went on with it, before anybody found the parent cut
  nativeState(fx, 'RUNNING', 8, { ago: 90_000 })
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
  await fx.restart({ ...deadOwner, processes: commandsOf() })
  const status = (id) => fx.node.last('runtime.sessions')?.sessions.find((s) => s.session_id === `agy-${id}`)?.status
  await until('all of them stop', () => [RAW, child, grandchild].every((id) => status(id) && status(id) !== 'working'), SLOW)
  assert.equal(status(taken), 'working')

  // Nobody goes on with it: what was written before the parent was found cut was cut with it, once it was quiet for long enough.
  conversation(taken, invokes(0), 0)
  writeFileSync(join(fx.brainDir, STALE_WORKING), 'p:999991:999992\n')
  await fx.restart({ ...deadOwner, processes: commandsOf(), deadLook: { quietMs: 8000 } })
  await until('the parent is found cut', () => ownerMark(fx) === '8', SLOW)
  assert.equal(status(taken), 'working')
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Go on' }) // the parent does not wait for that
  await until('the last one stops too', () => status(taken) !== 'working', SLOW)
})

test('an owner from before the computer started is dead, whoever has its process numbers now', async (t) => {
  const fx = await setupSession(t, { triggerStale: 'none', summaryStatus: 'CASCADE_RUN_STATUS_IDLE' })
  nativeState(fx, 'RUNNING', 6)
  const mark = join(fx.brainDir, STALE_WORKING), before = new Date(Date.now() - 3600_000)
  writeFileSync(mark, `p:${process.pid}:${process.pid}\n`)
  await fx.restart({ bootedAt: () => Date.now() - 7200_000 })
  assert.equal(fx.row()?.status, 'working', 'it is alive')
  writeFileSync(mark, `p:${process.pid}:${process.pid}\n`)
  utimesSync(mark, before, before)
  await fx.restart({ bootedAt: () => Date.now() - 60_000 })
  assert.notEqual(fx.row()?.status, 'working')
  assert.equal(ownerMark(fx), '6')
})

test('completed wake with a live child and a stale RUNNING summary still falls back to the quiet window', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [{ ...wakePromptPlan[0], wakeReply: 'Answer.', wakeExport: true }],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  const childPid = await startAutonomousWake(fx)
  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 9)
  // The wake exported and retired while its agy child stays alive; the native DB misreports RUNNING.
  await until('wake export retired', () => fx.runtime.idle() && ownerMark(fx) === '', SLOW)
  const transcriptPath = join(fx.brainDir, '.system_generated', 'logs', 'transcript_full.jsonl')
  const staleAt = new Date(Date.now() - 25 * 60_000)
  utimesSync(transcriptPath, staleAt, staleAt)
  fx.setSummary('CASCADE_RUN_STATUS_RUNNING', 20, staleAt.toISOString())

  // The old child is still alive after the companion restart, but without an owner record the quiet-window
  // fallback must still recover instead of being suppressed by the live-child owner branch.
  await fx.restart({ isPidDead: (pid) => (pid === childPid ? false : isPidDead(pid)) })
  assert.notEqual(fx.row()?.status, 'working', 'completed wake must not suppress the stale-window fallback')
})

test('an autonomous wake with a policy refusal follow-up keeps the owner until the follow-up turn owns it', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [
      { toolStart: true, export: true, reply: 'First answer.', stopReason: 'end_turn', wakeOnFile: 'trigger-wake', wakeAskPermission: true, wakeExport: true },
      { export: true, reply: 'Follow-up answer.', stopReason: 'end_turn' },
    ],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 300 },
  })
  fx.node.resolve = () => ({ allow: false, message: 'Use the saved report instead.', reason: 'readonly_write', answered_by: 'assistant' })
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Go', assistant: true })
  await until('foreground finished before wake', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
  writeFileSync(join(fx.home, 'trigger-wake'), '')
  await until('wake permission reached the hub', () => fx.node.asked.length > 0, SLOW)
  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 9)
  await until('wake turn retired into the follow-up', () =>
    fx.calls().filter((c) => c.method === 'session/prompt').length >= 2, SLOW)

  // The automatic follow-up is a new user-like turn; while it is in flight the marker must stay live-owned.
  await until('policy follow-up prompt dispatched', () =>
    fx.calls().filter((c) => c.method === 'session/prompt').length >= 2, SLOW)
  assert.match(ownerMark(fx), /^p:\d+:\d+$/, 'follow-up turn must not lose the live owner marker')
  // The follow-up prompt must select the second plan entry, not the empty slot the wake-permission
  // sequence used to consume via the shared prompt counter.
  const followUpPrompt = fx.calls().filter((c) => c.method === 'session/prompt').at(-1)
  assert.match(followUpPrompt.params.prompt[0].text, /没有执行|saved report|blocked|compliance|alternative/i)
  // The follow-up is a normal user turn: its own completion settles the marker (step mark if native stays RUNNING).
  await until('follow-up turn finished', () => fx.runtime.idle(), SLOW)
  assert.doesNotMatch(ownerMark(fx), /^p:\d+:\d+$/, 'finished follow-up leaves no owner residue')
})

test('a failed autonomous refusal follow-up clears the owner when no new turn starts', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [
      { toolStart: true, export: true, reply: 'First answer.', stopReason: 'end_turn', wakeOnFile: 'trigger-wake', wakeAskPermission: true, wakeExport: true },
    ],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  fx.node.resolve = () => ({ allow: false, message: 'Use the saved report instead.', reason: 'readonly_write', answered_by: 'assistant' })
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Go', assistant: true })
  await until('foreground finished before wake', () => fx.runtime.idle() && fx.row()?.status !== 'working', SLOW)
  writeFileSync(join(fx.home, 'trigger-wake'), '')
  await until('wake permission reached the hub', () => fx.node.asked.length > 0, SLOW)
  // The automatic follow-up is refused synchronously before any turn is created: the persisted supervision
  // policy hash no longer matches the file. The wake owner must be released rather than left to suppress
  // the quiet-window fallback after a restart.
  syncPolicy(fx.policyRoot, RAW, 'Changed after the wake turn.')
  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 9)
  await until('failed follow-up releases the owner marker', () => ownerMark(fx) === '', SLOW)
})

test('a refusal follow-up that only queues behind a recovered head releases the wake owner', async (t) => {
  const fx = await setupSession(t, {
    triggerStale: 'none',
    summaryStatus: 'CASCADE_RUN_STATUS_IDLE',
    promptPlan: [{ holdForCancel: true, export: true, stopReason: 'cancelled' }],
    runtimeOpts: { exportPollMs: 40, autonomousIdleMs: 60_000 },
  })
  fx.node.resolve = () => ({ allow: false, message: 'Use the saved report instead.', reason: 'readonly_write', answered_by: 'assistant' })

  // One held foreground prompt; queue a message behind it and restart so the head restores as a
  // recovered entry that the FIFO pump does not auto-drain.
  await fx.node.peer.call('session.send', { session_id: SESSION, text: 'Go', assistant: true })
  await until('foreground prompt held', () => fx.calls().some((c) => c.method === 'session/prompt'), SLOW)
  assert.equal((await fx.node.peer.call('session.send', {
    session_id: SESSION, text: 'Queued hold', client_msg_id: 'q1', assistant: true,
  }))?.queued, true)
  await until('queued message visible', () => fx.row()?.queued?.[0] === 'Queued hold', SLOW)

  // The restarted fake emits an autonomous wake on its first warm-load resume.
  const trajectoryPath = join(fx.home, 'trajectory.json')
  const trajectory = JSON.parse(readFileSync(trajectoryPath, 'utf8'))
  trajectory.wakeOnResume = true
  trajectory.wakeOnResumePlan = { wakeAskPermission: true, wakeExport: true, wakeReply: 'Wake answer.' }
  writeFileSync(trajectoryPath, JSON.stringify(trajectory))

  await fx.runtime.stop()
  await fx.restart()
  await until('recovered queue head visible', () => fx.row()?.queued?.[0] === 'Queued hold', SLOW)
  // Warm-load the session so the fake receives session/resume and emits the wake update.
  await fx.node.peer.call('session.modes', { session_id: SESSION, model: 'test-model' })

  // The resume wake is denied; its automatic refusal follow-up can only append behind the recovered
  // head, so sendTurn resolves with a queued receipt and no turn owns the marker.
  await until('resume wake permission reached the hub', () => fx.node.asked.length > 0, SLOW)
  fx.setSummary('CASCADE_RUN_STATUS_IDLE', 20)
  await until('queued-only follow-up releases the owner marker and row settles',
    () => ownerMark(fx) === '' && fx.row()?.status !== 'working', SLOW)
})
