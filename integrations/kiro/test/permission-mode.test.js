import assert from 'node:assert/strict'
import { join } from 'node:path'
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createKiroRuntime } from '../lib/runtime.js'

// A companion restart used to put every session back on Launcher default, so a later send that carries no mode
// (a forwarded or scheduled turn, an ordinary Agent's next message) asked about every write again.
const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const personadName = process.platform === 'win32' ? 'personad.exe' : 'personad'

async function setup(t) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-mode-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const assistantCwd = join(personaHome, 'assistant')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd), mkdir(assistantCwd, { recursive: true }), mkdir(join(personaHome, 'bin'), { recursive: true }),
    mkdir(join(home, '.kiro', 'agents'), { recursive: true }), mkdir(join(home, '.kiro', 'settings'), { recursive: true })])
  await writeFile(join(personaHome, 'bin', personadName), '')
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'] })
  node.resolve = () => ({ allow: true })
  const env = { ...process.env, HOME: home, USERPROFILE: home, PERSONA_HOME: personaHome, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, KIRO_TEST_SAVE_ON_NEW: '1' }
  let runtime
  t.after(async () => {
    await runtime?.stop()
    await rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
  })
  const restart = async () => {
    await runtime?.stop()
    const previous = node.hellos
    runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 60_000, idleMs: 140, assistantIdleMs: 140, sessionsDir: storage, log: () => {} })
    await runtime.start()
    await until('runtime hello', () => node.hellos > previous && node.peer)
  }
  await restart()
  const call = (method, params) => node.peer.call(method, params)
  const row = async (id) => (await call('sessions.history', { since: new Date(0).toISOString() })).rows.find((r) => r.session_id === id)
  const ask = async (session_id, params, expected) => {
    await call('session.send', { session_id, ...params })
    await until(`reply ${expected}`, async () => (await call('session.items', { session_id })).items
      .filter((i) => i.role === 'assistant' && i.kind === 'text').at(-1)?.text === expected)
    await until('settled', async () => (await row(session_id))?.status !== 'working')
  }
  return { node, cwd, assistantCwd, restart, call, row, ask }
}

test('an assistant conversation keeps Full access across a companion restart for a send without a mode', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true })
  const id = session.session_id
  await f.ask(id, { text: 'hello', assistant: true, mode: 'bypassPermissions' }, 'echo: hello')
  await f.restart()
  assert.equal((await f.row(id)).permission_mode, 'bypassPermissions')
  await f.ask(id, { text: 'permission kiro-write ' + join(f.assistantCwd, 'a.txt'), assistant: true }, 'once')
  assert.equal(f.node.asked.length, 0, 'the write was allowed without a card')
  // A mode chosen later is kept too.
  await f.call('session.modes', { session_id: id, permission_mode: 'acceptEdits' })
  await f.restart()
  assert.equal((await f.row(id)).permission_mode, 'acceptEdits')
})

test('an ordinary Agent keeps Allow all across a restart; a read-only one stays on plan', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.cwd, permission_mode: 'bypassPermissions' })
  const { session: ro } = await f.call('session.start', { cwd: f.cwd, permission_mode: 'plan' })
  await f.ask(session.session_id, { text: 'hello' }, 'echo: hello')
  await f.ask(ro.session_id, { text: 'hello' }, 'echo: hello')
  await f.restart()
  assert.equal((await f.row(session.session_id)).permission_mode, 'bypassPermissions')
  await f.ask(session.session_id, { text: 'permission edit ' + join(f.cwd, 'a.txt') }, 'once')
  assert.equal(f.node.asked.length, 0)
  assert.equal((await f.row(ro.session_id)).permission_mode, 'plan')
})
