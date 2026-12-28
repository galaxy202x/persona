import assert from 'node:assert/strict'
import { existsSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { policyAgentName } from '../lib/policy.js'
import { readonlyAgentName } from '../lib/readonly.js'
import { createKiroRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const personadName = process.platform === 'win32' ? 'personad.exe' : 'personad'
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
const GUARDED = {
  name: 'guarded', description: 'guarded shell', prompt: null, tools: ['*'], includeMcpJson: true,
  toolsSettings: { shell: { allowedCommands: ['^guard\\.ps1 \\d+ .*$'], denyByDefault: true } },
}

async function setup(t, options = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-controls-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const assistantCwd = join(personaHome, 'assistant')
  const cwd = join(root, 'workspace')
  const agentsDir = join(home, '.kiro', 'agents')
  await Promise.all([mkdir(storage), mkdir(cwd), mkdir(assistantCwd, { recursive: true }), mkdir(join(personaHome, 'bin'), { recursive: true }),
    mkdir(agentsDir, { recursive: true }), mkdir(join(home, '.kiro', 'settings'), { recursive: true })])
  await writeFile(join(personaHome, 'bin', personadName), '')
  await writeFile(join(home, '.kiro', 'settings', 'cli.json'), JSON.stringify({ 'chat.defaultAgent': 'guarded' }))
  await writeFile(join(agentsDir, 'guarded.json'), JSON.stringify(GUARDED))
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'] })
  const env = {
    ...process.env, HOME: home, USERPROFILE: home, PERSONA_HOME: personaHome,
    KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, KIRO_TEST_SAVE_ON_NEW: '1', ...options.env,
  }
  let runtime
  t.after(async () => {
    await runtime?.stop()
    await removeRoot(root)
  })
  const restart = async () => {
    await runtime?.stop()
    const previous = node.hellos
    runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 25, idleMs: 140, sessionsDir: storage, log: () => {} })
    await runtime.start()
    await until('runtime hello', () => node.hellos > previous && node.peer)
  }
  await restart()
  const call = (method, params) => node.peer.call(method, params)
  const calls = async () => {
    try {
      return (await readFile(join(storage, 'acp-calls.jsonl'), 'utf8')).trim().split('\n').filter(Boolean).map((l) => JSON.parse(l))
    } catch (error) {
      if (error.code === 'ENOENT') return []
      throw error
    }
  }
  const rows = async () => (await call('sessions.history', { since: new Date(0).toISOString() })).rows
  const rowOf = async (id) => (await rows()).find((r) => r.session_id === id)
  const lastReply = async (session_id) => (await call('session.items', { session_id })).items
    .filter((i) => i.role === 'assistant' && i.kind === 'text').at(-1)?.text
  const send = (session_id, text, extra = {}) => call('session.send', { session_id, text, ...extra })
  const ask = async (session_id, text, expected, extra) => {
    await send(session_id, text, extra)
    await until(`reply ${expected}`, async () => (await lastReply(session_id)) === expected)
    await until('settled', async () => (await rowOf(session_id))?.status !== 'working')
  }
  const rawOf = async (id) => {
    for (const file of await readdir(join(storage, 'identities'))) {
      if (JSON.parse(await readFile(join(storage, 'identities', file), 'utf8')).id === id) return file.slice(0, -5)
    }
    throw new Error('no identity for ' + id)
  }
  const savedTitle = async (raw) => JSON.parse(await readFile(join(storage, raw + '.json'), 'utf8')).title
  return { storage, cwd, assistantCwd, agentsDir, node, restart, call, calls, rowOf, ask, send, rawOf, savedTitle }
}

test('hello declares rename and close but no queue, fork, rewind or reversible close', async (t) => {
  const { node } = await setup(t)
  const caps = node.hello.caps
  assert.equal(caps.rename, true)
  assert.equal(caps.close, true)
  for (const name of ['reversible_close', 'queue_edit', 'queue_send_now', 'fork', 'rewind']) assert.ok(!caps[name], name)
})

test('a rename is listed at once, saved in Kiro\'s session file and kept after a restart', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  const raw = await f.rawOf(id)
  await f.ask(id, 'hello', 'echo: hello')
  await f.call('session.rename', { session_id: id, title: '  Fix   the build ' })
  assert.equal((await f.rowOf(id)).title, 'Fix the build')
  assert.equal(await f.savedTitle(raw), 'Fix the build')
  await f.ask(id, 'again', 'echo: again')
  assert.equal(await f.savedTitle(raw), 'Fix the build', 'the next worker loaded and kept the new title')
  await f.restart()
  assert.equal((await f.rowOf(id)).title, 'Fix the build')
})

test('a rename during a turn is saved once the worker that holds the session has exited', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  const raw = await f.rawOf(id)
  await f.send(id, 'hold')
  await until('working', async () => (await f.rowOf(id))?.status === 'working')
  await f.call('session.rename', { session_id: id, title: 'Renamed mid-turn' })
  assert.equal((await f.rowOf(id)).title, 'Renamed mid-turn')
  await f.call('session.interrupt', { session_id: id })
  // The worker saved its own copy at the end of the turn; the title is written after it idles out.
  await until('title saved', async () => (await f.savedTitle(raw)) === 'Renamed mid-turn')
  await f.restart()
  assert.equal((await f.rowOf(id)).title, 'Renamed mid-turn')
})

test('close ends a running turn and stops the worker; the next message continues the conversation', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  await f.ask(id, 'remember banana', 'echo: remember banana')
  await f.send(id, 'hold')
  await until('working', async () => (await f.rowOf(id))?.status === 'working')
  const loads = (await f.calls()).filter((c) => c.type === 'load').length
  await f.call('session.close', { session_id: id })
  assert.notEqual((await f.rowOf(id))?.status, 'working')
  await f.ask(id, 'hello', 'echo: hello')
  assert.equal((await f.calls()).filter((c) => c.type === 'load').length, loads + 1, 'a new worker loaded the session')
  const texts = (await f.call('session.items', { session_id: id })).items.map((i) => i.text)
  assert.ok(texts.includes('remember banana'), 'history kept')
})

test('close clears a conversation\'s supervision policy and removes its policy agent', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true, supervision_instructions: 'RULE-ALPHA' })
  const id = session.session_id
  const raw = await f.rawOf(id)
  await f.ask(id, 'which policy', 'policy: RULE-ALPHA', { assistant: true })
  assert.ok(existsSync(join(f.agentsDir, policyAgentName(raw) + '.json')))
  await f.call('session.close', { session_id: id })
  assert.equal(existsSync(join(f.agentsDir, policyAgentName(raw) + '.json')), false)
  assert.equal(existsSync(join(f.agentsDir, policyAgentName(raw) + '.meta')), false)
  await f.ask(id, 'which policy', 'policy: none', { assistant: true })
  await f.ask(id, 'which agent', 'agent: persona-assistant', { assistant: true })
})

test('close removes a read-only session\'s agent file; the next worker writes it again and stays read-only', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd, permission_mode: 'plan' })
  const id = session.session_id
  const name = readonlyAgentName(id)
  await f.ask(id, 'hello', 'echo: hello')
  await f.call('session.close', { session_id: id })
  assert.equal(existsSync(join(f.agentsDir, name + '.json')), false)
  await f.ask(id, 'which agent', 'agent: ' + name)
  assert.ok(existsSync(join(f.agentsDir, name + '.json')))
  assert.equal((await f.rowOf(id)).permission_mode, 'plan')
})

test('check_idle is false while a start is still in flight', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_HOLD_NEW: '1' } })
  await writeFile(join(f.storage, 'new-hold'), '')
  const starting = f.call('session.start', { cwd: f.cwd })
  await until('session/new reached', () => existsSync(join(f.storage, 'new-started')))
  assert.deepEqual(await f.call('runtime.check_idle', {}), { idle: false })
  await rm(join(f.storage, 'new-hold'))
  await starting
  await until('idle again', async () => (await f.call('runtime.check_idle', {})).idle === true)
})


// #40119 review: a session file without a top-level title takes the fallback insert, whose replacement must not
// expand `$&`, `` $` ``, `$'` or `$1`.
test('a rename into a session file without a title keeps $ patterns literally', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  const raw = await f.rawOf(id)
  await f.ask(id, 'hello', 'echo: hello')
  const file = JSON.parse(await readFile(join(f.storage, raw + '.json'), 'utf8'))
  assert.equal(file.title, undefined, 'the fake session file has no top-level title')
  const title = "Cost $& and $` and $' and $1 $$"
  await f.call('session.rename', { session_id: id, title })
  assert.equal(await f.savedTitle(raw), title)
  assert.equal((await f.rowOf(id)).title, title)
})

test('a rename replaces a null top-level title instead of prepending a shadowed duplicate key', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  const raw = await f.rawOf(id)
  await f.call('session.close', { session_id: id })
  const filePath = join(f.storage, raw + '.json')
  await writeFile(filePath, JSON.stringify({ id: raw, history: [{ role: 'user' }], title: null }))
  await f.call('session.rename', { session_id: id, title: 'Renamed from null' })
  const saved = JSON.parse(await readFile(filePath, 'utf8'))
  assert.equal(saved.title, 'Renamed from null')
  assert.deepEqual(saved.history, [{ role: 'user' }])
  assert.equal((await f.rowOf(id)).title, 'Renamed from null')
})

test('a rename updates only the top-level title when nested titles match or escapes are non-canonical', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  const raw = await f.rawOf(id)
  await f.call('session.close', { session_id: id })
  const filePath = join(f.storage, raw + '.json')
  await writeFile(filePath, '{"nested":{"title":"Old/Title"},"title":"Old\\/Title"}')
  await f.call('session.rename', { session_id: id, title: 'Fresh Title' })
  const saved = JSON.parse(await readFile(filePath, 'utf8'))
  assert.equal(saved.title, 'Fresh Title')
  assert.equal(saved.nested.title, 'Old/Title')
})

test('a rename inserts a valid title into an empty session JSON object', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  const raw = await f.rawOf(id)
  await f.call('session.close', { session_id: id })
  const filePath = join(f.storage, raw + '.json')
  await writeFile(filePath, ' { } ')
  await f.call('session.rename', { session_id: id, title: 'From Empty' })
  const saved = JSON.parse(await readFile(filePath, 'utf8'))
  assert.deepEqual(saved, { title: 'From Empty' })
})

test('concurrent session.rename calls serialize saveTitle without spurious failure or stale disk overwrite', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd })
  const id = session.session_id
  const raw = await f.rawOf(id)
  await f.ask(id, 'hello', 'echo: hello')
  await f.call('session.close', { session_id: id })
  const filePath = join(f.storage, raw + '.json')
  // Preserve real Kiro turn schema while padding history so readFile yields across concurrent renames.
  const existing = JSON.parse(await readFile(filePath, 'utf8'))
  existing.title = 'Initial'
  if (Array.isArray(existing.history) && existing.history.length > 0) {
    const turn = existing.history[0]
    existing.history = Array.from({ length: 200 }, () => turn)
  }
  await writeFile(filePath, JSON.stringify(existing))

  await Promise.all([
    f.call('session.rename', { session_id: id, title: 'First Rename' }),
    f.call('session.rename', { session_id: id, title: 'Second Rename' }),
    f.call('session.rename', { session_id: id, title: 'Final Rename' }),
  ])

  assert.equal((await f.rowOf(id)).title, 'Final Rename')
  assert.equal(await f.savedTitle(raw), 'Final Rename')
  await f.restart()
  assert.equal((await f.rowOf(id)).title, 'Final Rename')
})
