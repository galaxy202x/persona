import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { lookAtTurnEnd, noteTurnEnd, recordIn, recordOf, workOf, workWithoutReply } from '../lib/turn-end.js'

// Every word a fixture gives the turn has this in it, so that a line that carried any of them would show it.
const WORDS = 'synthetic'
const RAW = '11111111-2222-4333-8444-555555555555'
const input = { type: 'USER_INPUT', content: `${WORDS} request` }
const says = (content) => ({ type: 'PLANNER_RESPONSE', content })
const calls = (name, content) => ({ type: 'PLANNER_RESPONSE', content, tool_calls: [{ name, args: { CommandLine: WORDS } }] })
const result = { type: 'GENERIC', content: `${WORDS} output` }

test('a turn has a reply when words stand after its last tool call', () => {
  const cases = [
    ['worked, then nothing', [input, says(WORDS), calls('run_command', WORDS), result], { reply: 0, tools: 1, quiet: false, last: 'tool_use' }],
    ['worked, then only thought', [input, calls('run_command'), result, { type: 'PLANNER_RESPONSE', thinking: WORDS }], { reply: 0, tools: 1, quiet: false, last: 'thinking' }],
    ['worked, then replied', [input, calls('run_command'), result, says('好的。')], { reply: 3, tools: 1, quiet: false, last: 'thinking' }],
    ['replied, then closed the round', [input, calls('run_command'), result, says('Done.'), calls('mcp_persona_supervision_finish'), result], { reply: 5, tools: 2, quiet: false, last: 'tool_use' }],
    ['only the latest input is owed a reply', [input, says('Done.'), input, calls('run_command'), result], { reply: 0, tools: 1, quiet: false, last: 'tool_use' }],
    ['worked, then took a message in and said nothing', [input, calls('run_command'), result, says('Done.'), input], { reply: 0, tools: 1, quiet: false, last: 'none' }],
    ['a quiet scheduled run', [input, calls('run_command'), result, calls('mcp_persona_schedule_run_quiet'), result], { reply: 0, tools: 2, quiet: true, last: 'tool_use' }],
    ['a call that is not a list', [input, calls('run_command'), { type: 'PLANNER_RESPONSE', tool_calls: 'x' }], { reply: 0, tools: 1, quiet: false, last: 'thinking' }],
    ['nothing at all', [input], { reply: 0, tools: 0, quiet: false, last: 'none' }],
  ]
  for (const [name, steps, want] of cases) assert.deepEqual(workOf(steps), want, name)
})

test('only a turn that worked, was not stopped and owes a reply counts', () => {
  const turn = { liveSteps: [input, calls('run_command'), result], streamingText: ' ' }
  assert.deepEqual(workWithoutReply(turn, 'end_turn'), { reply: 0, tools: 1, quiet: false, last: 'tool_use' })
  for (const [name, change, stop] of [
    ['stopped', {}, 'cancelled'],
    ['its reply was handed over', { yielded: true }],
    ['a compaction', { compaction: true }],
    ['a silent finish', { silentFinishReady: true }],
    ['a reply still streaming', { streamingText: 'Done.' }],
    ['a reply before the call that closes the round', { liveSteps: [...turn.liveSteps, says('Done.'), calls('mcp_persona_supervision_finish'), result] }],
    ['a scheduled run with no news', { liveSteps: [...turn.liveSteps, calls('mcp_persona_schedule_run_quiet'), result] }],
    ['nothing done', { liveSteps: [input] }],
  ]) assert.equal(workWithoutReply({ ...turn, ...change }, stop), undefined, name)
})

// inFolder is a conversation's folder with a record in it.
function inFolder(t, files) {
  const brainDir = mkdtempSync(join(tmpdir(), 'agy-record-')), logs = join(brainDir, '.system_generated/logs')
  t.after(() => rmSync(brainDir, { recursive: true, force: true }))
  mkdirSync(logs, { recursive: true })
  for (const [name, steps] of Object.entries(files)) writeFileSync(join(logs, name), typeof steps === 'string' ? steps : steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
  return brainDir
}

test('the line is one line of bare words, whatever the names are', async (t) => {
  const end = { id: RAW, brainDir: inFolder(t, {}), launcher: 'my "own"\nlauncher', asked: 'claude-sonnet-5-6', stop: 'a reason of a gateway', startedAt: 1000, endedAt: 65000.4 }
  assert.equal(await lookAtTurnEnd({ tools: 2, last: 'tool_use' }, end), 'conversation 11111111: turn_end_without_text runtime=agy launcher=my__own__launcher ' +
    'asked_model=claude-sonnet-5-6 reported_model=- stop=other tools=2 last_step=tool_use runtime_text_chars=0 background=false elapsed_ms=64000')
  for (const [name, want] of [
    ['/Users/someone/q.gguf', 'q.gguf'], ['C:/Users/someone/q.gguf', 'q.gguf'], ['C:\\Users\\someone\\q.gguf', 'q.gguf'], ['~/models/q', 'q'],
    ['file:///Users/someone/q.gguf', 'url'], ['https://user:secret@example.com', 'url'], ['https://host/v1?token=correcthorse', 'url'],
    ['host/v1?token=correcthorse', 'host/v1'], ['q#correcthorse', 'q'], ['?correcthorse', '-'],
    ['anthropic/claude-opus-5-6', 'anthropic/claude-opus-5-6'],
  ]) {
    assert.match(await lookAtTurnEnd({ tools: 1, last: 'tool_use' }, { ...end, asked: name }), new RegExp(` asked_model=${want} `))
  }
})

test('the record is read as the page reads it: the longer file, its end when it is huge, and without what a rewind took back', async (t) => {
  const step = (step_index, type, content) => ({ step_index, type, status: 'DONE', source: type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL', created_at: `2026-12-01T08:00:${String(step_index).padStart(2, '0')}Z`, content })
  const words = async (files) => (await recordIn(inFolder(t, files))).steps.map((s) => s.content)
  assert.deepEqual(await words({ 'transcript.jsonl': [step(0, 'USER_INPUT', 'a'), step(1, 'PLANNER_RESPONSE', 'b')], 'transcript_full.jsonl': [step(0, 'USER_INPUT', 'a')] }), ['a', 'b'])
  const again = { ...step(1, 'USER_INPUT', 'again'), created_at: '2026-12-01T08:00:30Z' }
  assert.deepEqual(await words({ 'transcript_full.jsonl': [step(0, 'PLANNER_RESPONSE', 'x'), step(1, 'USER_INPUT', 'old'), step(2, 'PLANNER_RESPONSE', 'old reply'), again] }), ['x', 'again'])
  const huge = await recordIn(inFolder(t, { 'transcript_full.jsonl': [step(0, 'USER_INPUT', 'z'.repeat(5 * 1024 * 1024)), step(1, 'PLANNER_RESPONSE', 'end')] }))
  assert.deepEqual([huge.whole, huge.steps.map((s) => s.content)], [false, ['end']])
  assert.deepEqual(await words({ 'transcript_full.jsonl': 'not a record\n' }), [])
})

test('it is given a turn it cannot change, and nothing it meets does harm', async (t) => {
  const frozen = (value) => { if (value && typeof value === 'object') { Object.values(value).forEach(frozen); Object.freeze(value) } return value }
  const lines = [], turn = frozen({ liveSteps: [input, calls('run_command'), result], streamingText: '' })
  const brainDir = inFolder(t, { 'transcript_full.jsonl': [{ step_index: 0, type: 'USER_INPUT', created_at: 7, tool_calls: { a: 1 } }, { step_index: 1, type: 'GENERIC', content: { b: 2 }, tool_calls: 'x' }] })
  noteTurnEnd(turn, frozen({ id: RAW, brainDir, launcher: 'agy', stop: 'end_turn', startedAt: 0, endedAt: 1 }), 5, (line) => lines.push(line), () => false)
  noteTurnEnd(turn, frozen({ id: RAW, brainDir, launcher: 'stopped', stop: 'end_turn', startedAt: 0, endedAt: 1 }), 5, (line) => lines.push(line), () => true)
  noteTurnEnd(turn, frozen({ id: RAW, brainDir, launcher: 'agy', stop: 'end_turn', startedAt: 0, endedAt: 1 }), 5, () => { throw new Error('the log is full') }, () => false)
  const circle = {}; circle.self = circle
  noteTurnEnd({ streamingText: '', get liveSteps() { throw new Error('no steps') } }, { id: RAW, brainDir }, 5, () => {}, () => false)
  noteTurnEnd({ streamingText: '', liveSteps: [input, { type: 'PLANNER_RESPONSE', tool_calls: [{ name: 'call_mcp_tool', args: circle }, null, 'x'] }] }, { id: RAW, brainDir }, 5, () => {}, () => false)
  await new Promise((resolve) => setTimeout(resolve, 200))
  assert.ok(lines.length <= 1 && !lines.some((line) => line.includes('stopped')), lines.join('\n'))
})

test('the reply is looked for in the record between this turn\'s message and the next one', () => {
  const at = (second, step) => ({ ...step, created_at: `2026-12-01T08:00:${String(second).padStart(2, '0')}Z` })
  const ms = (second) => Date.parse(at(second, {}).created_at)
  const before = [at(1, input), at(2, says('Before.'))], own = [at(10, input), at(12, calls('run_command')), at(13, result)]
  const started = ms(10) + 400, ended = ms(14) + 300
  for (const [name, steps, shown, known] of [
    ['it came', [...before, ...own, at(14, says('Done.'))], true, 6],
    ['it came late', [...before, ...own, at(15, says('Done.'))], true, 5],
    ['only the next turn has one', [...before, ...own, at(16, input), at(17, says('Next.'))], false, 5],
    ['the record never got this message', before, false, 2],
    ['no record', [], false, 0],
    ['the page shows its error', [...before, ...own, at(14, { type: 'ERROR_MESSAGE', error: WORDS })], true, 6],
    ['the page shows its error, with a note after it', [...before, ...own, at(14, { type: 'ERROR_MESSAGE', error: WORDS }), at(14, { type: 'CHECKPOINT' })], true, 7],
    ['the page shows the error of a reply marked done', [...before, ...own, at(14, { type: 'PLANNER_RESPONSE', status: 'DONE', content: '', error: WORDS })], true, 6],
    ['the page shows its failed reply', [...before, ...own, at(14, { type: 'PLANNER_RESPONSE', status: 'ERROR', error: WORDS })], true, 6],
  ]) {
    const got = recordOf(steps, started, ended)
    assert.deepEqual([got.shown, got.before.length], [shown, known], name)
  }
  const models = [...before, at(10, input), at(11, { ...calls('run_command'), model: 'gemini-4-neon' }), at(13, result), at(16, input), at(17, { ...says('Next.'), model: 'another' })]
  assert.equal(recordOf(models, started, ended).model, 'gemini-4-neon', 'the model is the one of this turn')
})

test('recordIn skips newline-less cut tails and falls back to compact without step_index', async (t) => {
  const step = (step_index, type, content) => ({ step_index, type, status: 'DONE', source: type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL', created_at: `2026-12-01T08:00:${String(step_index).padStart(2, '0')}Z`, content })

  // A >4 MiB file whose trailing 4 MiB contains no newline: tailOf must discard the cut fragment
  // instead of wrapping text.indexOf(10) + 1 to 0 and parsing it.
  const base = JSON.stringify({ step_index: 1, type: 'PLANNER_RESPONSE', content: '' })
  const tailPayload = JSON.stringify({ step_index: 1, type: 'PLANNER_RESPONSE', content: 'z'.repeat(4 * 1024 * 1024 - base.length) })
  assert.equal(Buffer.byteLength(tailPayload, 'utf8'), 4 * 1024 * 1024)
  const noNewline = await recordIn(inFolder(t, { 'transcript_full.jsonl': 'cut-prefix-without-newline' + tailPayload }))
  assert.deepEqual([noNewline.whole, noNewline.steps], [false, []])

  // Compact-only record whose steps omit step_index must still be returned when full is absent.
  const compactOnly = await recordIn(inFolder(t, { 'transcript.jsonl': [input, says('Done.')] }))
  assert.deepEqual(compactOnly.steps.map((s) => s.content), [input.content, 'Done.'])

  // A trailing step omitting step_index must not hide earlier step_index values and cause fallback to an older file.
  const trailingUnindexed = await recordIn(inFolder(t, {
    'transcript_full.jsonl': [step(0, 'USER_INPUT', 'a'), step(2, 'PLANNER_RESPONSE', 'newer'), { type: 'CHECKPOINT', content: 'cp' }],
    'transcript.jsonl': [step(0, 'USER_INPUT', 'a'), step(1, 'PLANNER_RESPONSE', 'older')],
  }))
  assert.deepEqual(trailingUnindexed.steps.map((s) => s.content), ['a', 'newer', 'cp'])
})

test('recordOf ignores stale truncated tails and recognizes CORTEX_STEP_TYPE_PLANNER_RESPONSE errors', () => {
  const at = (second, step) => ({ ...step, created_at: `2026-12-01T08:00:${String(second).padStart(2, '0')}Z` })
  const ms = (second) => Date.parse(at(second, {}).created_at)
  const before = [at(1, input), at(2, says('Before.'))]
  const own = [at(10, input), at(12, calls('run_command')), at(13, result)]
  const started = ms(10) + 400, ended = ms(14) + 300

  // Truncated tail (whole=false) with no USER_INPUT whose steps all predate startedAt must not count as this turn.
  const staleReply = recordOf([at(2, { ...says('Before.'), model: 'old-model' })], started, ended, false)
  assert.deepEqual([staleReply.shown, staleReply.model], [false, ''], 'stale truncated tail reply')
  const staleReplyWithNote = recordOf([at(2, { ...says('Before.'), model: 'old-model' }), at(12, { type: 'CHECKPOINT' })], started, ended, false)
  assert.deepEqual([staleReplyWithNote.shown, staleReplyWithNote.model], [false, ''], 'stale truncated tail reply followed by note')
  const staleTool = recordOf([at(2, { ...calls('run_command'), model: 'old-model' })], started, ended, false)
  assert.deepEqual([staleTool.shown, staleTool.model], [false, ''], 'stale truncated tail model')
  const emptyTail = recordOf([], started, ended, false)
  assert.deepEqual([emptyTail.shown, emptyTail.model], [false, ''], 'empty truncated tail')

  // A truncated tail whose steps are from the current turn (including a late reply after endedAt) still counts.
  const currentTail = recordOf([at(12, { ...calls('run_command'), model: 'new-model' }), at(14, says('Done.'))], started, ended, false)
  assert.deepEqual([currentTail.shown, currentTail.model], [true, 'new-model'], 'current truncated tail')
  const lateTail = recordOf([at(15, says('Late done.'))], started, ended, false)
  assert.equal(lateTail.shown, true, 'late reply in truncated tail')

  // Raw CORTEX_STEP_TYPE_PLANNER_RESPONSE error steps must be recognized as failed turns.
  const cortexErr = recordOf([...before, ...own, at(14, { type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_ERROR', error: WORDS })], started, ended)
  assert.equal(cortexErr.shown, true, 'CORTEX_STEP_TYPE_PLANNER_RESPONSE error status')
  const cortexDoneErr = recordOf([...before, ...own, at(14, { type: 'CORTEX_STEP_TYPE_PLANNER_RESPONSE', status: 'CORTEX_STEP_STATUS_DONE', content: '', error: WORDS })], started, ended)
  assert.equal(cortexDoneErr.shown, true, 'CORTEX_STEP_TYPE_PLANNER_RESPONSE done with error')
})

test('recordOf rejects untimestamped stale tails/turns and ignores non-string created_at', () => {
  const at = (second, step) => ({ ...step, created_at: `2026-12-01T08:00:${String(second).padStart(2, '0')}Z` })
  const ms = (second) => Date.parse(at(second, {}).created_at)
  const started = ms(10) + 400, ended = ms(14) + 300

  // Truncated tail with no valid created_at on real steps must not pass staleness via NaN < startFloor === false.
  const untimestampedTail = recordOf([{ ...says('Old.'), model: 'old-model' }], started, ended, false)
  assert.deepEqual([untimestampedTail.shown, untimestampedTail.model], [false, ''], 'untimestamped truncated tail')
  const untimestampedTailWithNote = recordOf([{ ...says('Old.'), model: 'old-model' }, at(12, { type: 'CHECKPOINT' })], started, ended, false)
  assert.deepEqual([untimestampedTailWithNote.shown, untimestampedTailWithNote.model], [false, ''], 'untimestamped tail + current note')
  const nonStringTail = recordOf([{ ...says('Old.'), created_at: 2099, model: 'old-model' }], started, ended, false)
  assert.deepEqual([nonStringTail.shown, nonStringTail.model], [false, ''], 'non-string numeric created_at in tail')

  // Untimestamped USER_INPUT followed by stale or untimestamped steps must be rejected,
  // while one followed by current-turn timestamped steps still counts.
  const untimestampedStaleTurn = recordOf([input, at(2, { ...says('Old.'), model: 'old-model' })], started, ended)
  assert.deepEqual([untimestampedStaleTurn.shown, untimestampedStaleTurn.model], [false, ''], 'untimestamped input with stale reply')
  const untimestampedNoTsTurn = recordOf([input, { ...says('Old.'), model: 'old-model' }], started, ended)
  assert.deepEqual([untimestampedNoTsTurn.shown, untimestampedNoTsTurn.model], [false, ''], 'untimestamped input and reply')
  const untimestampedCurrentTurn = recordOf([input, at(14, { ...says('Done.'), model: 'new-model' })], started, ended)
  assert.deepEqual([untimestampedCurrentTurn.shown, untimestampedCurrentTurn.model], [true, 'new-model'], 'untimestamped input with current reply')

  // Non-string created_at on an earlier step must not coerce to a future date and truncate before.
  const numericTsStep = recordOf([at(10, input), { ...calls('run_command'), created_at: 2099 }, at(13, result), at(14, { ...says('Done.'), model: 'new-model' })], started, ended)
  assert.deepEqual([numericTsStep.shown, numericTsStep.model, numericTsStep.before.length], [true, 'new-model', 4], 'non-string created_at does not truncate before')
})

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const SESSION = `agy-${RAW}`

// companion runs the companion on a fake Antigravity. Its record is given half a second to come instead of 15.
async function companion(t, channel) {
  const directory = mkdtempSync(join(tmpdir(), 'agy-end-')), logs = [], steps = []
  writeFileSync(join(directory, 'updates.jsonl'), '')
  writeFileSync(join(directory, 'calls.jsonl'), '')
  const win = process.platform === 'win32', binary = join(directory, 'agy'), brain = join(directory, 'config/brain', RAW)
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${directory}' "$@"\n`)
  chmodSync(binary, 0o700)
  mkdirSync(join(brain, '.system_generated/logs'), { recursive: true })
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ ...(win ? { agyBin: process.execPath, agyArgs: [FAKE, directory, 'acp'] } : { agyBin: binary }),
    agyDir: join(directory, 'config'), home: directory, socketPath: node.path, log: (line) => logs.push(String(line)),
    transient401RetryDelayMs: 20, exportSettleTimeoutMs: 500, fetchImpl: async () => new Response(JSON.stringify({ models: [] })) })
  t.after(async () => { await runtime.stop(); rmSync(directory, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: directory, ...channel && { channel } })
  const status = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)?.status
  const prompts = () => readFileSync(join(directory, 'calls.jsonl'), 'utf8').split('\n').filter((l) => l.includes('"session/prompt"')).length
  await until('the session is listed', status)
  const update = (...updates) => { for (const u of updates) appendFileSync(join(directory, 'updates.jsonl'), `${JSON.stringify(u)}\n`) }
  return {
    node, update,
    // send is the time it was sent, as Antigravity's record has it.
    async send(words, id) {
      const sent = prompts(), at = new Date().toISOString()
      await node.peer.call('session.send', { session_id: SESSION, text: words, client_msg_id: id, model: 'test-model', ...channel && { channel } })
      await until('the prompt is sent', () => prompts() > sent)
      return at
    },
    record(...more) {
      for (const step of more) steps.push({ step_index: steps.length, source: step.type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL', status: 'DONE', created_at: new Date().toISOString(), ...step })
      writeFileSync(join(brain, '.system_generated/logs/transcript.jsonl'), steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
    },
    ended: () => until('the turn ends', () => status() !== 'working'),
    // lines is what it logged about turns with no reply, once the record had its time.
    async lines() {
      await new Promise((resolve) => setTimeout(resolve, 700))
      const lines = logs.filter((line) => line.includes('turn_end_without_text'))
      assert.ok(!lines.some((line) => line.includes(WORDS)), 'the line has words of the turn')
      return lines
    },
  }
}

const tool = [
  { sessionUpdate: 'tool_call', toolCallId: 'c1', title: 'run_command', rawInput: { CommandLine: WORDS } },
  { sessionUpdate: 'tool_call_update', toolCallId: 'c1', status: 'completed', rawOutput: `${WORDS} output` },
]
const text = (words) => ({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: words } })
const silent = [
  { sessionUpdate: 'tool_call', toolCallId: 'c2', title: 'mcp_persona_supervision_finish', rawInput: { visibility: 'silent' } },
  { sessionUpdate: 'tool_call_update', toolCallId: 'c2', status: 'completed', rawOutput: '{"visibility":"silent"}' },
]
const line = (stop, launcher = 'agy') => new RegExp(`^conversation 11111111: turn_end_without_text runtime=agy launcher=${launcher} asked_model=test-model reported_model=- stop=${stop} tools=1 last_step=tool_use runtime_text_chars=0 background=false elapsed_ms=\\d+$`)

for (const [name, updates, want, { stop, channel } = {}] of [
  ['worked and ended with nothing', [...tool, { end: true }], line('end_turn')],
  ['reached a limit', [...tool, { end: true, stopReason: 'max_tokens' }], line('max_tokens')],
  ['ran on a channel of its own', [...tool, { end: true }], line('end_turn', 'gw-work'), { channel: { id: 'gw-work', auth_mode: 'gemini-api-key', rev: 'r1',
    env: { GOOGLE_GEMINI_BASE_URL: 'http://127.0.0.1:9', GEMINI_API_KEY: 'test-key' } } }],
  ['was stopped by the user', tool, undefined, { stop: true }],
  ['Antigravity cancelled itself', [...tool, { end: true, stopReason: 'cancelled' }]],
  ['replied', [...tool, text(`${WORDS} reply`), { end: true }]],
  ['finished silently', [...tool, ...silent, { end: true }]],
]) {
  test(`a turn that ${name} ${want ? 'is logged with why' : 'leaves no line'}`, { timeout: 15_000 }, async (t) => {
    const agy = await companion(t, channel)
    await agy.send(`${WORDS} request`, 'm1')
    agy.update(...updates)
    if (stop) {
      await new Promise((resolve) => setTimeout(resolve, 100))
      const stopped = agy.node.peer.call('session.interrupt', { session_id: SESSION })
      agy.update({ end: true, stopReason: 'cancelled' })
      await stopped
    }
    await agy.ended()
    const lines = await agy.lines()
    assert.equal(lines.length, want ? 1 : 0, lines.join('\n'))
    if (want) assert.match(lines[0], want)
  })
}

test('a reply that comes only with the record leaves no line: the page has it from there', { timeout: 15_000 }, async (t) => {
  const agy = await companion(t)
  const created_at = await agy.send(`${WORDS} request`, 'm1')
  agy.update(...tool, { end: true })
  await agy.ended()
  agy.record(...[input, calls('run_command'), result, says('Done.')].map((step) => ({ ...step, created_at })))
  assert.deepEqual(await agy.lines(), [])
})

test('looking into the record moves nothing: a message keeps its id when the one before it was never recorded', { timeout: 15_000 }, async (t) => {
  const agy = await companion(t)
  await agy.send('first', 'm1')
  agy.update(text('First reply.'), { end: true })
  await agy.ended()
  await agy.send('second', 'm2')
  agy.update(...tool, { end: true })
  await agy.ended()
  await new Promise((resolve) => setTimeout(resolve, 200))
  agy.record({ type: 'USER_INPUT', content: 'second' }, calls('run_command'), result)
  assert.equal((await agy.lines()).length, 1)
  const { items } = await agy.node.peer.call('session.items', { session_id: SESSION, limit: 50 })
  assert.deepEqual(items.filter((item) => item.role === 'user' && item.kind === 'text').map((item) => [item.text, item.client_msg_id]), [['second', 'm2']])
})

test('background work counts as it stood when the turn ended', { timeout: 15_000 }, async (t) => {
  const agy = await companion(t), task = `${RAW}/task-1`
  const first = await agy.send('first', 'm1')
  agy.update(...tool, { end: true })
  await agy.ended()
  agy.record({ type: 'USER_INPUT', content: 'first', created_at: first }, { ...calls('run_command'), created_at: first }, { type: 'GENERIC', status: 'RUNNING', created_at: first,
    content: `Created At: ${first}\nTool is running as a background task with task id: ${task}\nTask Description: wait` })
  assert.match((await agy.lines()).at(-1), / background=true /)
  const second = await agy.send('second', 'm2')
  agy.record({ type: 'SYSTEM_MESSAGE', content: `Task id "${task}" finished with result: ok`, created_at: second }, { type: 'USER_INPUT', content: 'second', created_at: second })
  agy.update({ ...tool[0], toolCallId: 'c9' }, { ...tool[1], toolCallId: 'c9' }, { end: true })
  await agy.ended()
  assert.match((await agy.lines()).at(-1), / background=false /)
})
