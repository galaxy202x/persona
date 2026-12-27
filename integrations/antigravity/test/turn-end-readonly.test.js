import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, cpSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { basename, join } from 'node:path'
import { after, test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'

// Logging a turn that ended without a reply only watches (#41315). Two things hold that up. The runtime hands the code that
// does it text and numbers, and no way to the conversation. And a conversation is the same to the byte whether that code
// ran or not. Two whole runs cannot show it (their ids are made of the time), so this holds one still, takes down what it
// has, lets the code look, and takes it down again: once with every file under the companion's folder, before anyone has
// asked for the messages, and once with the messages, their ids, the title, the model and the queue. Then the conversation
// goes on.

const PACKAGE = fileURLToPath(new URL('..', import.meta.url))
const FAKE = join(PACKAGE, 'test/fake-acp-stream.mjs')
const RAW = '11111111-2222-4333-8444-555555555555', SESSION = `agy-${RAW}`
const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

// In a copy of the companion the look waits for the test instead of for its timer. held is each folder's look.
const held = globalThis.heldLooks = new Map()
const copies = mkdtempSync(join(tmpdir(), 'agy-held-'))
after(() => rmSync(copies, { recursive: true, force: true }))
function heldCopy() {
  const copy = join(copies, 'antigravity')
  cpSync(PACKAGE, copy, { recursive: true, filter: (path) => !['node_modules', 'test', 'src'].includes(basename(path)) })
  symlinkSync(join(PACKAGE, '../runtime-sdk'), join(copies, 'runtime-sdk'), process.platform === 'win32' ? 'junction' : 'dir')
  renameSync(join(copy, 'lib/turn-end.js'), join(copy, 'lib/turn-end-itself.js'))
  writeFileSync(join(copy, 'lib/turn-end.js'), `export * from './turn-end-itself.js'
    import { lookAtTurnEnd, workWithoutReply } from './turn-end-itself.js'
    export function noteTurnEnd(turn, end, waitMs, log) {
      const work = workWithoutReply(turn, end.stop)
      if (work) globalThis.heldLooks.set(end.brainDir, { end, look: async () => log(await lookAtTurnEnd(work, end)) })
    }`)
  return pathToFileURL(join(copy, 'lib/runtime.js')).href
}
const HELD = heldCopy()

const text = (words) => ({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: words } })
const tool = [
  { sessionUpdate: 'tool_call', toolCallId: 'c1', title: 'run_command', rawInput: { CommandLine: 'ls' } },
  { sessionUpdate: 'tool_call_update', toolCallId: 'c1', status: 'completed', rawOutput: 'out' },
]
const input = (content, created_at) => ({ type: 'USER_INPUT', content, created_at })
const worked = [{ type: 'PLANNER_RESPONSE', tool_calls: [{ name: 'run_command', args: { CommandLine: 'ls' } }] }, { type: 'GENERIC', content: 'out' }]
const said = (content) => ({ type: 'PLANNER_RESPONSE', content })

// what: whether the look is watched from the files or from the messages.
async function companion(t, what, pollMs = 60_000) {
  const logs = [], steps = []
  const directory = mkdtempSync(join(tmpdir(), 'agy-readonly-'))
  const updates = join(directory, 'updates.jsonl'), calls = join(directory, 'calls.jsonl'), brain = join(directory, 'config/brain', RAW)
  writeFileSync(updates, ''); writeFileSync(calls, '')
  const win = process.platform === 'win32', binary = join(directory, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${directory}' "$@"\n`)
  chmodSync(binary, 0o700)
  mkdirSync(join(brain, '.system_generated/logs'), { recursive: true })
  const { createAgyRuntime } = await import(HELD)
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ ...(win ? { agyBin: process.execPath, agyArgs: [FAKE, directory, 'acp'] } : { agyBin: binary }),
    agyDir: join(directory, 'config'), home: directory, socketPath: node.path, log: (line) => logs.push(String(line)), transient401RetryDelayMs: 20,
    exportPollMs: pollMs, watchPollMs: pollMs }) // slow: it does not read the record by itself meanwhile, so what changes, the look changed
  t.after(async () => { await runtime.stop(); rmSync(directory, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: directory })
  const row = () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION)
  const prompts = () => readFileSync(calls, 'utf8').split('\n').filter((line) => line.includes('"session/prompt"')).length
  await until('the session is listed', row)

  // The fake Antigravity's own two files are not the companion's.
  const files = async () => JSON.stringify(readdirSync(directory, { recursive: true }).map(String).sort()
    .filter((name) => !/^(?:calls|updates)\.jsonl$/.test(name) && statSync(join(directory, name)).isFile())
    .map((name) => [name, statSync(join(directory, name)).mtimeMs, readFileSync(join(directory, name), 'base64')]))
  // Of the row, what is the conversation's own. The rest comes and goes by itself: its time, its state, what it can do.
  const own = () => { const { title, model, effort, queued } = row(); return { title, model, effort, queued } }
  const messages = async () => JSON.stringify([await node.peer.call('session.items', { session_id: SESSION, limit: 100 }), own()])
  const take = { files, messages }[what]
  const still = async () => { // until two takes in a row are the same
    for (let last = await take(), i = 0; i < 40; i++) {
      await pause(150)
      const now = await take()
      if (now === last) return now
      last = now
    }
    throw new Error('the conversation does not hold still')
  }
  return {
    // send is the time it was sent, as Antigravity's record has it.
    async send(words, id, more) {
      const before = prompts(), at = new Date().toISOString()
      await node.peer.call('session.send', { session_id: SESSION, text: words, client_msg_id: id, model: 'test-model', ...more })
      await until('the prompt is sent', () => prompts() > before)
      return at
    },
    // queue is a message that waits for the running turn; go, once it was sent.
    async queue(words, id) {
      const before = prompts()
      await node.peer.call('session.send', { session_id: SESSION, text: words, client_msg_id: id, model: 'test-model' })
      return { go: async () => { await until('the queued prompt is sent', () => prompts() > before); return new Date().toISOString() } }
    },
    say: (...all) => { for (const update of all) appendFileSync(updates, `${JSON.stringify(update)}\n`) },
    // record writes steps into Antigravity's own record. A step without a time has the time of the one before it.
    record(...more) {
      for (const step of more) steps.push({ step_index: steps.length, source: step.type === 'USER_INPUT' ? 'USER_EXPLICIT' : 'MODEL', status: 'DONE', ...step, created_at: step.created_at ?? steps.at(-1).created_at })
      writeFileSync(join(brain, '.system_generated/logs/transcript.jsonl'), steps.map((step) => JSON.stringify(step)).join('\n') + '\n')
    },
    ended: () => until('the turn ends', () => row().status !== 'working'),
    async lookChangesNothing() {
      const before = await still(), logged = logs.length, { end, look } = held.get(brain)
      for (const [name, value] of Object.entries(end)) assert.match(typeof value, /^(?:string|number|undefined)$/, `${name} is a way to the conversation`)
      await look()
      assert.match(logs.slice(logged).join('\n'), /turn_end_without_text/)
      await pause(300) // what it set off, a file being written say, is done
      const now = await take(), at = [...now].findIndex((c, i) => c !== before[i])
      assert.ok(now === before, `it changed the ${what}: ${before.slice(Math.max(0, at - 120), at + 60)} => ${now.slice(Math.max(0, at - 120), at + 60)}`)
    },
    /** A message sent now runs and keeps its id: the conversation still works. */
    async goesOn() {
      await this.send('and now', 'm9'); this.say(text('Here.'), { end: true }); await this.ended()
      const { items } = await node.peer.call('session.items', { session_id: SESSION, limit: 100 })
      assert.equal(items.find((item) => item.text === 'and now')?.client_msg_id, 'm9')
    },
    async ids() {
      const { items } = await node.peer.call('session.items', { session_id: SESSION, limit: 100 })
      return items.filter((item) => item.role === 'user' && item.kind === 'text').map((item) => [item.text, item.client_msg_id])
    },
  }
}

for (const [name, story, ids, pollMs] of [
  ['the message before it was never recorded', async (agy) => {
    await agy.send('first', 'm1'); agy.say(text('First reply.'), { end: true }); await agy.ended()
    await agy.send('second', 'm2'); agy.say(...tool, { end: true }); await agy.ended()
    await pause(300); agy.record(input('second', new Date().toISOString()), ...worked); await pause(1000)
    await agy.lookChangesNothing()
  }, [['second', 'm2']], 400], // the companion reads the record first and puts the receipts where they belong: there they stay
  ['a queued message was just recorded', async (agy) => {
    const first = await agy.send('first', 'm1'), waiting = await agy.queue('second', 'm2')
    agy.say(text('First reply.'), { end: true })
    const second = await waiting.go(); agy.say(...tool, { end: true }); await agy.ended()
    agy.record(input('first', first), said('First reply.'), input('second', second), ...worked)
    await agy.lookChangesNothing()
  }, [['first', 'm1'], ['second', 'm2']]],
  ['its own end is not recorded yet', async (agy) => {
    const first = await agy.send('first', 'm1'); agy.say(...tool, { end: true }); await agy.ended()
    await agy.lookChangesNothing()
    agy.record(input('first', first), ...worked)
  }, [['first', 'm1']]],
  ['the next message is at work', async (agy) => {
    const first = await agy.send('first', 'm1'); agy.say(...tool, { end: true }); await agy.ended()
    const second = await agy.send('second', 'm2'); agy.record(input('first', first), ...worked, input('second', second))
    await agy.lookChangesNothing()
    agy.say(text('Second reply.'), { end: true }); await agy.ended(); agy.record(said('Second reply.'))
  }, [['first', 'm1'], ['second', 'm2']]],
  ['a message still waits for its turn', async (agy) => {
    const first = await agy.send('first', 'm1'); agy.say(...tool, { end: true }); await agy.ended()
    const second = await agy.send('second', 'm2'), waiting = await agy.queue('third', 'm3')
    agy.record(input('first', first), ...worked, input('second', second))
    await agy.lookChangesNothing()
    agy.say(text('Second reply.'), { end: true }); const third = await waiting.go(); agy.say(text('Third reply.'), { end: true }); await agy.ended()
    agy.record(said('Second reply.'), input('third', third), said('Third reply.'))
  }, [['first', 'm1'], ['second', 'm2'], ['third', 'm3']]],
  ['a message came in while it worked', async (agy) => {
    const first = await agy.send('first', 'm1'); agy.say(...tool); await pause(150)
    const second = await agy.send('second', 'm2', { steer: true }); agy.say({ end: true }); await agy.ended()
    agy.record(input('first', first), ...worked, input('second', second))
    await agy.lookChangesNothing()
  }, [['first', 'm1'], ['second', 'm2']]],
  ['the prompt before it failed and left its notice', async (agy) => {
    const first = await agy.send('first', 'm1'); agy.say({ error: { code: -32000, message: 'Provider error' } }); await agy.ended()
    const second = await agy.send('second', 'm2'); agy.say(...tool, { end: true }); await agy.ended()
    agy.record(input('first', first), input('second', second), ...worked)
    await agy.lookChangesNothing()
  }],
]) {
  test(`looking at a turn without a reply changes nothing, to the byte: ${name}`, { timeout: 60_000 }, async (t) => {
    await Promise.all(['files', 'messages'].map(async (what) => {
      const agy = await companion(t, what, pollMs)
      await story(agy)
      if (ids) assert.deepEqual(await agy.ids(), ids)
      await agy.goesOn()
    }))
  })
}
