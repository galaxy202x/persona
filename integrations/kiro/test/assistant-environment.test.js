import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { askingCopy, literalPrefix, notPrefixPattern } from '../lib/agentcopy.js'
import { assistantEnv, mergeEnv } from '../lib/env.js'
import { createKiroRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const personadName = process.platform === 'win32' ? 'personad.exe' : 'personad'
// The local guard wrapper's allow rule, as in ~/.kiro/agents/guarded.json.
const WRAPPER_RE = "\\s*(&\\s*)?(['\"]?)D:\\\\Antigravity\\\\Tools\\\\guard\\\\run\\.ps1(['\"]?)\\s+\\d{1,4}\\s+'([^'\\u2018\\u2019\\u201A\\u201B]|'')*'(\\s+-AllowFetch)?\\s*"
const GUARDED = {
  name: 'guarded', description: 'guarded shell', prompt: null, tools: ['*'], includeMcpJson: true,
  allowedTools: ['read'],
  toolsSettings: {
    shell: { allowedCommands: [WRAPPER_RE], deniedCommands: ['rm .*'], denyByDefault: true, autoAllowReadonly: false },
    write: { allowedPaths: ['D:/x/**'], deniedPaths: ['D:/secret/**'] },
  },
}

async function setup(t, options = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-env-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const assistantCwd = join(personaHome, 'assistant')
  const cwd = join(root, 'workspace')
  await Promise.all([mkdir(storage), mkdir(cwd), mkdir(assistantCwd, { recursive: true }), mkdir(join(personaHome, 'bin'), { recursive: true }),
    mkdir(join(home, '.kiro', 'agents'), { recursive: true }), mkdir(join(home, '.kiro', 'settings'), { recursive: true })])
  await writeFile(join(personaHome, 'bin', personadName), '')
  await writeFile(join(home, '.kiro', 'settings', 'cli.json'), JSON.stringify({ 'chat.defaultAgent': 'guarded' }))
  await writeFile(join(home, '.kiro', 'agents', 'guarded.json'), JSON.stringify(GUARDED))
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions', ...(options.features ?? [])] })
  const env = { ...process.env, HOME: home, USERPROFILE: home, PERSONA_HOME: personaHome, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, ...options.env }
  const runtime = createKiroRuntime({ bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 25, idleMs: 140, assistantIdleMs: options.assistantIdleMs ?? 60_000, sessionsDir: storage, log: () => {} })
  t.after(async () => {
    await runtime.stop()
    await rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
  })
  await runtime.start()
  await until('hello', () => node.peer)
  const call = (method, params) => node.peer.call(method, params)
  const calls = async () => (await readFile(join(storage, 'acp-calls.jsonl'), 'utf8').catch(() => '')).trim().split('\n').filter(Boolean).map((l) => JSON.parse(l))
  const ask = async (session_id, params, expected) => {
    const before = (await call('session.items', { session_id })).items.length
    await call('session.send', { session_id, assistant: true, ...params })
    await until(`reply ${expected}`, async () => {
      const items = (await call('session.items', { session_id })).items
      return items.length > before && items.filter((i) => i.role === 'assistant' && i.kind === 'text').at(-1)?.text === expected
    })
    await until('settled', async () => (await call('sessions.history', { since: new Date(0).toISOString() })).rows.find((r) => r.session_id === session_id)?.status !== 'working')
  }
  return { node, cwd, assistantCwd, home, call, calls, ask, agentsDir: join(home, '.kiro', 'agents') }
}

const agentArg = (entry) => {
  const at = entry.args.indexOf('--agent')
  return at >= 0 ? entry.args[at + 1] : ''
}

test('hello declares caps.assistant_environment', async (t) => {
  const f = await setup(t)
  assert.equal(f.node.hello.caps.assistant_environment, true)
})

test('the node env reaches only the conversation\'s dedicated worker, and the newest one the next worker', async (t) => {
  const f = await setup(t, { assistantIdleMs: 120 })
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true, env: { PERSONA_PROBE: 'one' } })
  const id = session.session_id
  await f.ask(id, { text: 'which env PERSONA_PROBE' }, 'env: one')
  // A send's snapshot is kept for the next worker; the running one keeps its environment.
  await f.ask(id, { text: 'which env PERSONA_PROBE', env: { PERSONA_PROBE: 'two' } }, 'env: one')
  await new Promise((r) => setTimeout(r, 400))
  await f.ask(id, { text: 'which env PERSONA_PROBE' }, 'env: two')
  await f.call('session.modes', { session_id: id, permission_mode: 'default', env: { PERSONA_PROBE: 'three' } })
  await new Promise((r) => setTimeout(r, 400))
  await f.ask(id, { text: 'which env PERSONA_PROBE' }, 'env: three')

  // An ordinary Agent session never gets it.
  const { session: plain } = await f.call('session.start', { cwd: f.cwd, env: { PERSONA_PROBE: 'leak' } })
  const before = (await f.call('session.items', { session_id: plain.session_id })).items.length
  await f.call('session.send', { session_id: plain.session_id, text: 'which env PERSONA_PROBE', env: { PERSONA_PROBE: 'leak' } })
  await until('plain reply', async () => (await f.call('session.items', { session_id: plain.session_id })).items.length > before + 1)
  const reply = (await f.call('session.items', { session_id: plain.session_id })).items.at(-1)
  assert.ok((await f.call('session.items', { session_id: plain.session_id })).items.some((i) => i.text === 'env: unset'), JSON.stringify(reply))
})

test('a malformed env is refused before anything starts or is sent', async (t) => {
  const f = await setup(t)
  await assert.rejects(f.call('session.start', { cwd: f.assistantCwd, assistant: true, env: { 'BAD-NAME': 'x' } }), { code: 'invalid_params' })
  await assert.rejects(f.call('session.start', { cwd: f.assistantCwd, assistant: true, env: ['A=1'] }), { code: 'invalid_params' })
  assert.equal((await f.calls()).filter((c) => c.type === 'new').length, 0)
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true })
  await assert.rejects(f.call('session.send', { session_id: session.session_id, text: 'hi', assistant: true, env: { A: 1 } }), { code: 'invalid_params' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, 0)
})

test('an assistant conversation runs on a copy of the default agent that asks before every command', async (t) => {
  const f = await setup(t)
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true })
  assert.equal(agentArg((await f.calls()).find((c) => c.type === 'new')), 'persona-assistant')
  const config = JSON.parse(readFileSync(join(f.agentsDir, 'persona-assistant.json'), 'utf8'))
  assert.deepEqual(config.allowedTools, [])
  assert.equal(config.toolsSettings.shell.allowedCommands, undefined)
  assert.equal(config.toolsSettings.shell.denyByDefault, false)
  assert.equal(config.toolsSettings.shell.deniedCommands[0], 'rm .*', 'the user\'s own deny rules stay')
  assert.equal(config.toolsSettings.shell.deniedCommands.length, 2)
  assert.deepEqual(config.toolsSettings.write, { deniedPaths: ['D:/secret/**'] })
  await f.ask(session.session_id, { text: 'which agent' }, 'agent: persona-assistant')
  // The user's own agent file is never touched.
  assert.deepEqual(JSON.parse(readFileSync(join(f.agentsDir, 'guarded.json'), 'utf8')), GUARDED)
})

test('an assistant start whose asking agent Kiro does not load is refused before any prompt', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_IGNORE_AGENT: 'persona-assistant' } })
  await assert.rejects(f.call('session.start', { cwd: f.assistantCwd, assistant: true, prompt: 'hi' }), { code: 'unsupported' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, 0)
})

test('with the node\'s command gate, an assistant shell command goes to the node even in bypassPermissions', async (t) => {
  const f = await setup(t, { features: ['assistant_command_gate'] })
  f.node.resolve = () => ({ allow: true })
  const { session } = await f.call('session.start', { cwd: f.assistantCwd, assistant: true })
  await f.ask(session.session_id, { text: 'permission execute echo hi', mode: 'bypassPermissions' }, 'once')
  assert.equal(f.node.asked.length, 1)
  assert.equal(f.node.asked[0].tool_name, 'Bash')
  // A non-command tool still follows the mode locally.
  await f.ask(session.session_id, { text: 'permission edit ' + join(f.cwd, 'a.txt'), mode: 'bypassPermissions' }, 'once')
  assert.equal(f.node.asked.length, 1)
})

test('literalPrefix and notPrefixPattern keep exactly the allowed command form', () => {
  const prefix = literalPrefix(WRAPPER_RE)
  assert.equal(prefix, 'D:\\Antigravity\\Tools\\guard\\run.ps1')
  const deny = new RegExp(`^(?:${notPrefixPattern(prefix)})$`, 's')
  for (const cmd of ["D:\\Antigravity\\Tools\\guard\\run.ps1 20 'x'", "d:\\ANTIGRAVITY\\tools\\guard\\run.ps1 1 'y'"]) assert.equal(deny.test(cmd), false, cmd)
  for (const cmd of ['Write-Output hi', 'Write-Output D:\\Antigravity\\Tools\\guard\\run.ps1', 'D:\\Antigravity\\Tools\\guard\\run.ps', '', ' D:\\Antigravity\\Tools\\guard\\run.ps1 1 x', 'D:\\Antigravity\\Tools\\guard\\runXps1 1 x']) {
    assert.equal(deny.test(cmd), true, cmd)
  }
  for (const re of ['(a|b).*', 'git .*|rm .*', '.*', '\\d+ x', 'ab?c']) assert.equal(literalPrefix(re), '', re)
  assert.equal(literalPrefix('^git status$'), '', 'shorter than four characters')
  assert.equal(literalPrefix('^npm-run build'), 'npm-run')

  // Without dotAll (/s), multi-line disallowed commands must still match the deny regex.
  const denyDefaultFlags = new RegExp(`^(?:${notPrefixPattern(prefix)})$`)
  for (const cmd of [
    'rm -rf /\necho ok',
    'Write-Output hi\nWrite-Output bye',
    '\nrm -rf /\necho ok',
    'a\nb',
    'D:\\Antigravity\\Tools\\guard\\runXps1\necho ok',
    'D:\\Antigravity\\Tools\\guard\\run.ps\n',
  ]) {
    assert.equal(denyDefaultFlags.test(cmd), true, `multiline disallowed command bypassed deny regex: ${JSON.stringify(cmd)}`)
  }
  for (const cmd of [
    "D:\\Antigravity\\Tools\\guard\\run.ps1 20 'x'",
    "d:\\ANTIGRAVITY\\tools\\guard\\run.ps1 1 'y'\n# trailing line",
  ]) {
    assert.equal(denyDefaultFlags.test(cmd), false, `allowed prefix command must not be denied: ${JSON.stringify(cmd)}`)
  }
})

test('askingCopy removes every auto-approval and refuses shell when the allow list cannot be kept', () => {
  const kept = askingCopy(GUARDED)
  assert.equal(kept.shell, 'prefix')
  assert.deepEqual(kept.config.allowedTools, [])
  assert.equal(kept.config.toolsSettings.shell.autoAllowReadonly, undefined)
  const two = askingCopy({ toolsSettings: { shell: { allowedCommands: ['git .*', 'npm .*'], denyByDefault: true } } })
  assert.equal(two.shell, 'denied')
  assert.deepEqual(two.config.toolsSettings.shell, { denyByDefault: true })
  const open = askingCopy({ tools: ['*'] })
  assert.equal(open.shell, 'ask')
  const lax = askingCopy({ toolsSettings: { shell: { allowedCommands: ['git .*'], denyByDefault: false } } })
  assert.equal(lax.shell, 'ask')
  assert.deepEqual(lax.config.toolsSettings.shell, { denyByDefault: false })
})

test('assistantEnv validates and mergeEnv replaces a variable whatever its case on Windows', () => {
  assert.equal(assistantEnv(undefined), undefined)
  assert.deepEqual(assistantEnv({ PATH: 'a', PERSONA_X: '' }), { PATH: 'a', PERSONA_X: '' })
  for (const bad of [[], 'x', { 'A=B': 'x' }, { A: 1 }, { A: 'x\0' }]) assert.throws(() => assistantEnv(bad), { code: 'invalid_params' })
  const merged = mergeEnv({ Path: 'old', OTHER: '1' }, { PATH: 'new' })
  if (process.platform === 'win32') assert.deepEqual(merged, { OTHER: '1', PATH: 'new' })
  else assert.deepEqual(merged, { Path: 'old', OTHER: '1', PATH: 'new' })
})
