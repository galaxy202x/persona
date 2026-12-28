import assert from 'node:assert/strict'
import { existsSync, lstatSync, readdirSync, readFileSync, symlinkSync, utimesSync } from 'node:fs'
import { mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { acpArgs } from '../lib/acp.js'
import {
  POLICY_HEADING, policyAgentCurrent, policyAgentName, readDefaultAgent, removePolicyAgent, sweepPolicyAgents,
  touchPolicyAgent, writePolicyAgent,
} from '../lib/policy.js'
import { createKiroRuntime } from '../lib/runtime.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const personadName = process.platform === 'win32' ? 'personad.exe' : 'personad'
const removeRoot = (root) => rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

// The user's default agent restricts the shell; every policy copy must keep that.
const GUARDED = {
  name: 'guarded', description: 'guarded shell', prompt: null, tools: ['*'], includeMcpJson: true,
  toolsSettings: { shell: { allowedCommands: ['^guard\\.ps1 \\d+ .*$'], denyByDefault: true, autoAllowReadonly: false } },
}

async function kiroHome(home, { defaultAgent = 'guarded', agents = { guarded: GUARDED } } = {}) {
  await mkdir(join(home, '.kiro', 'agents'), { recursive: true })
  await mkdir(join(home, '.kiro', 'settings'), { recursive: true })
  if (defaultAgent !== undefined) {
    await writeFile(join(home, '.kiro', 'settings', 'cli.json'), JSON.stringify({ 'chat.defaultAgent': defaultAgent }))
  }
  for (const [name, config] of Object.entries(agents)) {
    await writeFile(join(home, '.kiro', 'agents', name + '.json'), JSON.stringify(config))
  }
}

async function setup(t, options = {}) {
  const root = await mkdtemp(join(tmpdir(), 'kiro-policy-'))
  const storage = join(root, 'state')
  const home = join(root, 'home')
  const personaHome = join(root, 'persona')
  const assistantCwd = join(personaHome, 'assistant')
  await Promise.all([mkdir(storage), mkdir(home), mkdir(assistantCwd, { recursive: true }), mkdir(join(personaHome, 'bin'), { recursive: true })])
  await writeFile(join(personaHome, 'bin', personadName), '')
  await kiroHome(home, options.kiro)
  const node = await startFakeNode(t, { strict: true, features: ['prefer_running', 'resume_argv', 'handover', 'input', 'session_live', 'keep_sessions'] })
  const env = {
    ...process.env, HOME: home, USERPROFILE: home, PERSONA_HOME: personaHome,
    KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, KIRO_TEST_SAVE_ON_NEW: '1', ...options.env,
  }
  const logs = []
  let runtime
  t.after(async () => {
    await runtime?.stop()
    await removeRoot(root)
  })
  const restart = async () => {
    await runtime?.stop()
    const previous = node.hellos
    runtime = createKiroRuntime({
      bin: fixture, socketPath: node.path, env, retryMs: 20, scanMs: 25, idleMs: 140,
      assistantIdleMs: options.assistantIdleMs ?? 60_000, sessionsDir: storage, log: (message) => logs.push(message),
    })
    await runtime.start()
    await until('runtime hello', () => node.hellos > previous && node.peer)
  }
  await restart()
  const agentsDir = join(home, '.kiro', 'agents')
  const calls = async () => {
    try {
      return (await readFile(join(storage, 'acp-calls.jsonl'), 'utf8')).trim().split('\n').filter(Boolean).map((l) => JSON.parse(l))
    } catch (error) {
      if (error.code === 'ENOENT') return []
      throw error
    }
  }
  const call = (method, params) => node.peer.call(method, params)
  const items = async (session_id) => (await call('session.items', { session_id })).items
  // The native ID behind a Persona ID, from the companion's identity records.
  const rawOf = async (sessionId) => {
    for (const file of await readdir(join(storage, 'identities'))) {
      const value = JSON.parse(await readFile(join(storage, 'identities', file), 'utf8'))
      if (value.id === sessionId) return file.slice(0, -5)
    }
    throw new Error('no identity for ' + sessionId)
  }
  const agentPath = (raw) => join(agentsDir, policyAgentName(raw) + '.json')
  return { root, home, storage, assistantCwd, agentsDir, node, env, logs, restart, calls, call, items, rawOf, agentPath }
}

async function startSupervised(f, policy) {
  const { session } = await f.call('session.start', {
    cwd: f.assistantCwd, assistant: true, ...(policy === undefined ? {} : { supervision_instructions: policy }),
  })
  return session.session_id
}

async function lastReply(f, session_id) {
  const items = await f.items(session_id)
  return items.filter((item) => item.role === 'assistant' && item.kind === 'text').at(-1)?.text
}

async function settled(f, session_id) {
  await until('turn settled', async () => {
    const { rows } = await f.call('sessions.history', { since: new Date(0).toISOString() })
    return rows.find((row) => row.session_id === session_id)?.status !== 'working'
  })
}

async function ask(f, session_id, text, policy, expected) {
  await f.call('session.send', { session_id, text, assistant: true, ...(policy === undefined ? {} : { supervision_instructions: policy }) })
  await until(`reply ${expected}`, async () => (await lastReply(f, session_id)) === expected)
  await settled(f, session_id)
}

const agentArg = (entry) => {
  const at = entry.args.indexOf('--agent')
  return at >= 0 ? entry.args[at + 1] : ''
}

test('hello declares the supervision policy capability', async (t) => {
  const f = await setup(t)
  assert.equal(f.node.hello.caps.supervision_policy, true)
  assert.equal(f.node.hello.caps.assistant, true)
})

test('acpArgs passes --agent next to --effort', () => {
  assert.deepEqual(acpArgs('', ''), ['acp', '--agent-engine', 'v2'])
  assert.deepEqual(acpArgs('high', ''), ['acp', '--agent-engine', 'v2', '--effort', 'high'])
  assert.deepEqual(acpArgs('high', 'persona-sup-x'), ['acp', '--agent-engine', 'v2', '--agent', 'persona-sup-x', '--effort', 'high'])
  assert.deepEqual(acpArgs(undefined, 'persona-sup-x'), ['acp', '--agent-engine', 'v2', '--agent', 'persona-sup-x'])
})

test('a supervised start runs on a copy of the default agent that asks before every command, and never puts the policy in the message', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  const name = policyAgentName(raw)
  const config = JSON.parse(readFileSync(f.agentPath(raw), 'utf8'))
  assert.equal(config.name, name)
  // The allow list became a deny rule for every other command form; nothing is auto-approved.
  assert.equal(config.toolsSettings.shell.allowedCommands, undefined)
  assert.equal(config.toolsSettings.shell.denyByDefault, false)
  assert.equal(config.toolsSettings.shell.autoAllowReadonly, undefined)
  assert.equal(config.toolsSettings.shell.deniedCommands.length, 1)
  assert.deepEqual(config.allowedTools, [])
  // `*` is spelled out without `subagent` (subagent.test.js).
  assert.ok(!config.tools.includes('*') && !config.tools.includes('subagent') && config.tools.includes('shell'))
  assert.equal(config.includeMcpJson, true)
  assert.equal(config.prompt, `${POLICY_HEADING}\n\nRULE-ALPHA`)
  const meta = JSON.parse(readFileSync(join(f.agentsDir, name + '.meta'), 'utf8'))
  assert.equal(meta.session_id, raw)
  assert.equal(meta.base, 'guarded')
  assert.match(meta.hash, /^[0-9a-f]{64}$/)
  // session/new ran on the assistant agent; the session was then loaded on its policy agent.
  const started = await f.calls()
  assert.equal(agentArg(started.find((c) => c.type === 'new')), 'persona-assistant')
  assert.equal(agentArg(started.find((c) => c.type === 'load')), name)

  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  const prompts = (await f.calls()).filter((c) => c.type === 'prompt')
  assert.equal(prompts.length, 1)
  assert.ok(!JSON.stringify(prompts[0].prompt).includes('RULE-ALPHA'), 'policy is not part of the prompt')
  // The shared assistant entry file is never written.
  assert.equal(existsSync(join(f.assistantCwd, 'AGENTS.md')), false)
})

test('a supervised conversation resumes on its policy agent after the worker retires and after a companion restart', async (t) => {
  const f = await setup(t, { assistantIdleMs: 120 })
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  // Longer than assistantIdleMs: the dedicated worker retires in between.
  await new Promise((r) => setTimeout(r, 400))
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  const loads = (await f.calls()).filter((c) => c.type === 'load')
  assert.ok(loads.length >= 2, 'resumed in a new worker')
  assert.ok(loads.every((c) => agentArg(c) === policyAgentName(raw)))

  await f.restart()
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  assert.ok(existsSync(f.agentPath(raw)))
})

test('a changed policy restarts the idle worker on the new rules and keeps the history; "" returns to the default agent', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  await ask(f, id, 'remember banana', 'RULE-ALPHA', 'echo: remember banana')
  await ask(f, id, 'which policy', 'RULE-BRAVO', 'policy: RULE-BRAVO')
  assert.equal(JSON.parse(readFileSync(f.agentPath(raw), 'utf8')).prompt, `${POLICY_HEADING}\n\nRULE-BRAVO`)
  const texts = (await f.items(id)).filter((i) => i.kind === 'text').map((i) => i.text)
  assert.ok(texts.includes('remember banana'), 'earlier history is still there')

  await ask(f, id, 'which policy', '', 'policy: none')
  assert.equal(existsSync(f.agentPath(raw)), false)
  assert.equal(existsSync(join(f.agentsDir, policyAgentName(raw) + '.meta')), false)
  const last = (await f.calls()).filter((c) => c.type === 'load').at(-1)
  assert.equal(agentArg(last), 'persona-assistant', 'cleared conversation loads on the assistant agent')
  // An input without the field keeps the current (cleared) policy.
  await ask(f, id, 'which policy', undefined, 'policy: none')
})

test('a policy change during a running turn is refused with busy and changes nothing', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  await f.call('session.send', { session_id: id, text: 'hold', assistant: true, supervision_instructions: 'RULE-ALPHA' })
  await until('working', async () => {
    const { rows } = await f.call('sessions.history', { since: new Date(0).toISOString() })
    return rows.find((row) => row.session_id === id)?.status === 'working' &&
      (await f.calls()).some((c) => c.type === 'prompt')
  })
  await assert.rejects(f.call('session.send', { session_id: id, text: 'next', assistant: true, supervision_instructions: 'RULE-BRAVO' }), { code: 'busy' })
  await assert.rejects(f.call('session.send', { session_id: id, text: 'next', assistant: true, supervision_instructions: '' }), { code: 'busy' })
  assert.equal(JSON.parse(readFileSync(f.agentPath(raw), 'utf8')).prompt, `${POLICY_HEADING}\n\nRULE-ALPHA`)
  await f.call('session.interrupt', { session_id: id })
  await settled(f, id)
  await ask(f, id, 'which policy', 'RULE-BRAVO', 'policy: RULE-BRAVO')
})

test('a start whose policy agent Kiro does not load is refused before any prompt', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_IGNORE_AGENT: 'persona-sup-' } })
  await assert.rejects(startSupervised(f, 'RULE-ALPHA'), { code: 'assistant_supervision_runtime' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, 0)
  assert.deepEqual(readdirSync(f.agentsDir).filter((n) => n.startsWith('persona-sup-')), [], 'no policy agent left behind')
  const { rows } = await f.call('sessions.history', { since: new Date(0).toISOString() })
  assert.equal(rows.length, 0)
})

test('a supervised start that fails closed rolls back its persisted identity so retry applies policy and delivers the prompt', async (t) => {
  const f = await setup(t, { env: { KIRO_TEST_IGNORE_AGENT: 'persona-sup-' } })
  const requestedId = 'asst-supervised-retry'
  await assert.rejects(
    f.call('session.start', {
      cwd: f.assistantCwd,
      session_id: requestedId,
      assistant: true,
      supervision_instructions: 'RULE-ALPHA',
      prompt: 'which policy',
    }),
    { code: 'assistant_supervision_runtime' },
  )

  const identityFiles = await readdir(join(f.storage, 'identities')).catch(() => [])
  assert.deepEqual(identityFiles, [], 'rolled-back supervised start must remove its persisted identity record')

  // Even after a restart + scan, retrying session.start with the same session_id must start fresh on RULE-ALPHA
  // and deliver the initial prompt instead of returning a resurrected unprompted session.
  delete f.env.KIRO_TEST_IGNORE_AGENT
  await f.restart()
  const { session } = await f.call('session.start', {
    cwd: f.assistantCwd,
    session_id: requestedId,
    assistant: true,
    supervision_instructions: 'RULE-ALPHA',
    prompt: 'which policy',
  })
  assert.equal(session.session_id, requestedId)
  await until('retried supervised prompt replied with policy', async () => (await lastReply(f, requestedId)) === 'policy: RULE-ALPHA')
  await settled(f, requestedId)
})

test('a policy that cannot be written fails closed without sending the message', async (t) => {
  const f = await setup(t, { kiro: { defaultAgent: 'missing', agents: {} } })
  await assert.rejects(startSupervised(f, 'RULE-ALPHA'), { code: 'assistant_supervision_runtime' })
  // Without a readable default agent no assistant conversation starts: its agent is a copy of it.
  await assert.rejects(startSupervised(f), { code: 'assistant_supervision_runtime' })
  // A conversation that started without a policy refuses an input whose policy cannot be applied,
  // and keeps refusing inputs until one is.
  const settings = join(f.home, '.kiro', 'settings', 'cli.json')
  await writeFile(settings, JSON.stringify({ 'chat.defaultAgent': 'kiro_default' }))
  const id = await startSupervised(f)
  await writeFile(settings, JSON.stringify({ 'chat.defaultAgent': 'missing' }))
  await assert.rejects(f.call('session.send', { session_id: id, text: 'hello', assistant: true, supervision_instructions: 'RULE-ALPHA' }), { code: 'assistant_supervision_runtime' })
  await assert.rejects(f.call('session.send', { session_id: id, text: 'hello', assistant: true }), { code: 'assistant_supervision_runtime' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, 0)
  await writeFile(settings, JSON.stringify({ 'chat.defaultAgent': 'kiro_default' }))
  await ask(f, id, 'hello', '', 'echo: hello')
})


// Kiro restores a session's saved agent on session/load whatever --agent says; a conversation saved on
// the user's own agent (one an older companion started) is moved with session/set_mode.
test('an existing conversation saved on the default agent gets, changes and clears a policy', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f)
  const raw = await f.rawOf(id)
  await ask(f, id, 'remember banana', '', 'echo: remember banana')
  await ask(f, id, 'which policy', undefined, 'policy: none')
  await f.restart()
  // As if an older companion had run it: Kiro has the session saved on guarded.
  const file = join(f.storage, raw + '.json')
  const native = JSON.parse(readFileSync(file, 'utf8'))
  native.session_state.agent_name = 'guarded'
  await writeFile(file, JSON.stringify(native))
  // Make sure the next load comes from a fresh process that restores the saved agent.
  await f.restart()

  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  let all = await f.calls()
  let load = all.filter((c) => c.type === 'load').at(-1)
  assert.equal(agentArg(load), policyAgentName(raw))
  assert.equal(load.mode, 'guarded', 'Kiro restored the saved agent on load')
  assert.equal(all.filter((c) => c.type === 'set_mode').at(-1)?.modeId, policyAgentName(raw))

  await ask(f, id, 'which policy', 'RULE-BRAVO', 'policy: RULE-BRAVO')
  load = (await f.calls()).filter((c) => c.type === 'load').at(-1)
  assert.equal(load.mode, policyAgentName(raw), 'the moved agent is remembered by later loads')

  await ask(f, id, 'which policy', '', 'policy: none')
  all = await f.calls()
  load = all.filter((c) => c.type === 'load').at(-1)
  assert.equal(agentArg(load), 'persona-assistant')
  assert.equal(load.mode, 'kiro_default', 'the deleted policy agent falls back to the built-in default')
  assert.equal(all.filter((c) => c.type === 'set_mode').at(-1)?.modeId, 'persona-assistant', 'moved to the assistant agent')
  assert.equal(existsSync(f.agentPath(raw)), false)
  const texts = (await f.items(id)).filter((i) => i.kind === 'text').map((i) => i.text)
  assert.ok(texts.includes('remember banana'), 'history kept throughout')
})

test('a conversation an older companion left on the default agent moves to the asking agent without a policy', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f)
  const raw = await f.rawOf(id)
  await ask(f, id, 'hello', undefined, 'echo: hello')
  await f.restart()
  const file = join(f.storage, raw + '.json')
  const native = JSON.parse(readFileSync(file, 'utf8'))
  native.session_state.agent_name = 'guarded'
  await writeFile(file, JSON.stringify(native))
  await ask(f, id, 'which agent', undefined, 'agent: persona-assistant')
  const all = await f.calls()
  assert.equal(all.filter((c) => c.type === 'load').at(-1).mode, 'guarded')
  assert.equal(all.filter((c) => c.type === 'set_mode').at(-1)?.modeId, 'persona-assistant')
  assert.equal(JSON.parse(readFileSync(file, 'utf8')).session_state.agent_name, 'persona-assistant')
})

test('an existing conversation whose agent cannot be switched refuses the prompt', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f)
  await ask(f, id, 'hello', '', 'echo: hello')
  await f.restart()
  f.env.KIRO_TEST_SET_MODE_FAIL = '1'
  await assert.rejects(f.call('session.send', { session_id: id, text: 'which policy', assistant: true, supervision_instructions: 'RULE-ALPHA' }), { code: 'assistant_supervision_runtime' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, 1)
  delete f.env.KIRO_TEST_SET_MODE_FAIL
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
})

test('a mismatched agent on resume refuses the prompt', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f)
  await ask(f, id, 'hello', '', 'echo: hello')
  f.env.KIRO_TEST_IGNORE_AGENT = '1'
  await assert.rejects(f.call('session.send', { session_id: id, text: 'which policy', assistant: true, supervision_instructions: 'RULE-ALPHA' }), { code: 'assistant_supervision_runtime' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, 1)
  delete f.env.KIRO_TEST_IGNORE_AGENT
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
})

// After a restart the companion has no policy in memory while the policy agent, and the agent Kiro
// saved for the session, are still on disk: a clear must still remove them (#39724 review).
test('a clear that is the first input after a companion restart removes the policy agent', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  await f.restart()
  assert.ok(existsSync(f.agentPath(raw)), 'the policy agent survives the restart')

  await ask(f, id, 'which policy', '', 'policy: none')
  assert.equal(existsSync(f.agentPath(raw)), false)
  assert.equal(existsSync(join(f.agentsDir, policyAgentName(raw) + '.meta')), false)
  const all = await f.calls()
  const load = all.filter((c) => c.type === 'load').at(-1)
  assert.equal(agentArg(load), 'persona-assistant')
  assert.equal(all.filter((c) => c.type === 'set_mode').at(-1)?.modeId, 'persona-assistant', 'moved to the assistant agent')
  // Once cleared, later clears and inputs without the field stay on the assistant agent.
  await ask(f, id, 'which policy', '', 'policy: none')
  await ask(f, id, 'which policy', undefined, 'policy: none')
})

test('a clear whose default agent cannot be read fails closed without sending the message', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  const settings = join(f.home, '.kiro', 'settings', 'cli.json')
  const good = readFileSync(settings, 'utf8')
  await writeFile(settings, '{ broken')
  const prompts = (await f.calls()).filter((c) => c.type === 'prompt').length
  await assert.rejects(f.call('session.send', { session_id: id, text: 'which policy', assistant: true, supervision_instructions: '' }), { code: 'assistant_supervision_runtime' })
  await assert.rejects(f.call('session.send', { session_id: id, text: 'which policy', assistant: true }), { code: 'assistant_supervision_runtime' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, prompts, 'no prompt was sent')
  assert.equal(existsSync(f.agentPath(raw)), false)
  await writeFile(settings, good)
  await ask(f, id, 'which policy', '', 'policy: none')
  assert.equal((await f.calls()).filter((c) => c.type === 'set_mode').at(-1)?.modeId, 'persona-assistant')
})

// Kiro loads a session whose saved agent no longer exists on kiro_default but keeps the saved name
// (`session_state.agent_name`, kiro-cli 3.14.0). Whatever removed the policy agent, an assistant
// conversation goes to persona-assistant before the next prompt (#39783 review).
test('a clear interrupted after the policy files were removed is finished on the next ""', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  await f.restart()
  // The companion exited after removePolicyAgent and before session/set_mode.
  assert.ok(removePolicyAgent({ env: f.env, rawId: raw }))
  await ask(f, id, 'which agent', '', 'agent: persona-assistant')
  assert.equal(existsSync(f.agentPath(raw)), false)
  await ask(f, id, 'which agent', undefined, 'agent: persona-assistant')
})

test('a policy agent removed some other way does not leave the session on the built-in default', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  await f.restart()
  // The expiry sweep or a rollback script deleted the files; the next input carries no policy field.
  assert.ok(removePolicyAgent({ env: f.env, rawId: raw }))
  await ask(f, id, 'which agent', undefined, 'agent: persona-assistant')
  const saved = JSON.parse(readFileSync(join(f.storage, raw + '.json'), 'utf8')).session_state.agent_name
  assert.equal(saved, 'persona-assistant', 'Kiro now has the session saved on the assistant agent')
})

test('a session left on a removed policy agent refuses the prompt when it cannot be moved back', async (t) => {
  const f = await setup(t)
  const id = await startSupervised(f, 'RULE-ALPHA')
  const raw = await f.rawOf(id)
  await ask(f, id, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  await f.restart()
  assert.ok(removePolicyAgent({ env: f.env, rawId: raw }))
  f.env.KIRO_TEST_SET_MODE_FAIL = '1'
  const prompts = (await f.calls()).filter((c) => c.type === 'prompt').length
  await assert.rejects(f.call('session.send', { session_id: id, text: 'which agent', assistant: true }), { code: 'unsupported' })
  assert.equal((await f.calls()).filter((c) => c.type === 'prompt').length, prompts)
  delete f.env.KIRO_TEST_SET_MODE_FAIL
  await ask(f, id, 'which agent', undefined, 'agent: persona-assistant')
})

test('policies of concurrent conversations stay apart', async (t) => {
  const f = await setup(t)
  const a = await startSupervised(f, 'RULE-ALPHA')
  const b = await startSupervised(f, 'RULE-BRAVO')
  const plain = await startSupervised(f)
  await ask(f, a, 'which policy', 'RULE-ALPHA', 'policy: RULE-ALPHA')
  await ask(f, b, 'which policy', 'RULE-BRAVO', 'policy: RULE-BRAVO')
  await ask(f, plain, 'which policy', '', 'policy: none')
  await ask(f, a, 'which policy', '', 'policy: none')
  await ask(f, b, 'which policy', 'RULE-BRAVO', 'policy: RULE-BRAVO')
  assert.equal(existsSync(f.agentPath(await f.rawOf(a))), false)
  assert.equal(existsSync(f.agentPath(await f.rawOf(b))), true)
})

test('policy agent ids are checked against path traversal', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-policy-unit-'))
  t.after(() => removeRoot(root))
  const env = { HOME: root, USERPROFILE: root }
  await kiroHome(root)
  for (const bad of ['../x', '..', 'a/b', 'a\\b', '.hidden', '', 'x'.repeat(121), 'a.b', null]) {
    assert.throws(() => writePolicyAgent({ env, rawId: bad, policy: 'R' }), { code: 'assistant_supervision_runtime' }, String(bad))
  }
  assert.equal(removePolicyAgent({ env, rawId: '../guarded' }), true)
  assert.ok(existsSync(join(root, '.kiro', 'agents', 'guarded.json')), 'nothing outside the policy files is touched')
})

test('the default agent is copied from the workspace first, inlines a file:// prompt, and falls back to kiro_default', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-policy-unit-'))
  t.after(() => removeRoot(root))
  const env = { HOME: root, USERPROFILE: root }
  await mkdir(join(root, '.kiro', 'agents'), { recursive: true })
  assert.equal(readDefaultAgent({ env }).source, 'kiro_default', 'no settings file')
  await kiroHome(root, { defaultAgent: 'house', agents: { house: { name: 'house', prompt: 'file://./house.md', tools: ['read'] } } })
  await writeFile(join(root, '.kiro', 'agents', 'house.md'), 'House rules.\n')
  const { name } = writePolicyAgent({ env, rawId: 'abc-1', policy: 'RULE' })
  const config = JSON.parse(readFileSync(join(root, '.kiro', 'agents', name + '.json'), 'utf8'))
  assert.equal(config.prompt, `House rules.\n\n${POLICY_HEADING}\n\nRULE`)
  assert.deepEqual(config.tools, ['read'])

  const cwd = join(root, 'ws')
  await mkdir(join(cwd, '.kiro', 'agents'), { recursive: true })
  await writeFile(join(cwd, '.kiro', 'agents', 'house.json'), JSON.stringify({ name: 'house', prompt: 'local', tools: ['*'] }))
  assert.equal(readDefaultAgent({ env, cwd }).config.prompt, 'local')

  await writeFile(join(root, '.kiro', 'settings', 'cli.json'), '{ broken')
  assert.throws(() => readDefaultAgent({ env }), { code: 'assistant_supervision_runtime' }, 'unreadable settings are not replaced')
  await writeFile(join(root, '.kiro', 'settings', 'cli.json'), JSON.stringify({ 'chat.defaultAgent': 'kiro_default' }))
  assert.equal(readDefaultAgent({ env }).config.tools[0], '*')
})

test('expired policy agents nobody uses are swept; live and fresh ones and other agents stay', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-policy-unit-'))
  t.after(() => removeRoot(root))
  const env = { HOME: root, USERPROFILE: root }
  await kiroHome(root)
  const day = 24 * 60 * 60_000
  const now = Date.now()
  writePolicyAgent({ env, rawId: 'old', policy: 'R', now: now - 8 * day })
  writePolicyAgent({ env, rawId: 'live', policy: 'R', now: now - 8 * day })
  writePolicyAgent({ env, rawId: 'fresh', policy: 'R', now: now - day })
  const dir = join(root, '.kiro', 'agents')
  await writeFile(join(dir, 'persona-sup-nometa.json'), '{}')
  utimesSync(join(dir, 'persona-sup-nometa.json'), (now - 9 * day) / 1000, (now - 9 * day) / 1000)
  const removed = sweepPolicyAgents({ env, activeIds: new Set(['live']), now })
  assert.deepEqual(removed.sort(), ['nometa', 'old'])
  const left = readdirSync(dir).sort()
  assert.deepEqual(left, ['guarded.json', 'persona-sup-fresh.json', 'persona-sup-fresh.meta', 'persona-sup-live.json', 'persona-sup-live.meta'])
})

test('policyAgentCurrent and touchPolicyAgent refuse symlinks at the .meta path', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-policy-symlink-'))
  t.after(() => removeRoot(root))
  const env = { HOME: root, USERPROFILE: root }
  await kiroHome(root)
  const { name, hash } = writePolicyAgent({ env, rawId: 'sym-1', policy: 'RULE-SYM', now: 1_000 })
  const dir = join(root, '.kiro', 'agents')
  const metaPath = join(dir, name + '.meta')
  const externalMeta = join(root, 'external.meta')
  await writeFile(externalMeta, readFileSync(metaPath, 'utf8'))
  await rm(metaPath)
  symlinkSync(externalMeta, metaPath)

  assert.equal(policyAgentCurrent({ env, rawId: 'sym-1', hash }), false, 'symlinked .meta must be refused by policyAgentCurrent')
  touchPolicyAgent({ env, rawId: 'sym-1', now: 10_000_000, minAgeMs: 1_000 })
  assert.equal(lstatSync(metaPath).isSymbolicLink(), true, 'touchPolicyAgent must not replace a symlinked .meta')
  assert.equal(JSON.parse(readFileSync(externalMeta, 'utf8')).updated_at, 1_000, 'touchPolicyAgent must not overwrite symlink target')
})

test('basePrompt decodes percent-encoded absolute POSIX file:/// URIs', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-policy-uri-'))
  t.after(() => removeRoot(root))
  const env = { HOME: root, USERPROFILE: root }
  const promptDir = join(root, 'my prompts')
  await mkdir(promptDir, { recursive: true })
  const promptFile = join(promptDir, 'agent rules.md')
  await writeFile(promptFile, 'Encoded URI prompt.\n')
  const fileUri = pathToFileURL(promptFile).href
  assert.ok(fileUri.includes('%20'), 'expected percent-encoded space in file URI')
  await kiroHome(root, { defaultAgent: 'uriagent', agents: { uriagent: { name: 'uriagent', prompt: fileUri, tools: ['read'] } } })

  const { name } = writePolicyAgent({ env, rawId: 'uri-1', policy: 'RULE-URI' })
  const config = JSON.parse(readFileSync(join(root, '.kiro', 'agents', name + '.json'), 'utf8'))
  assert.equal(config.prompt, `Encoded URI prompt.\n\n${POLICY_HEADING}\n\nRULE-URI`)
})

test('sweepPolicyAgents sweeps expired assistant temp files and keeps sweeping when a temp removal fails', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-policy-sweep-'))
  t.after(() => removeRoot(root))
  const env = { HOME: root, USERPROFILE: root }
  await kiroHome(root)
  const day = 24 * 60 * 60_000
  const now = Date.now()
  writePolicyAgent({ env, rawId: 'expired-1', policy: 'R', now: now - 8 * day })
  const dir = join(root, '.kiro', 'agents')
  const assistantTmp = join(dir, '.persona-assistant.json.999.deadbeef.tmp')
  await writeFile(assistantTmp, 'stale')
  utimesSync(assistantTmp, (now - 2 * day) / 1000, (now - 2 * day) / 1000)

  const removed = sweepPolicyAgents({ env, activeIds: new Set(), now })
  assert.deepEqual(removed, ['expired-1'])
  assert.equal(existsSync(assistantTmp), false, 'stale .persona-assistant.json.*.tmp must be swept')
})
