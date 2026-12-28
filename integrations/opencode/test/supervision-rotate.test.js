// OpenCode 2.x keeps the instructions a native session was created with in its system prompt; a later change reaches
// the model only as a user-role notice. On the rotate channel a changed policy moves the conversation to a new native
// session instead, under the same Persona id. These tests use the fake ACP worker and a synthetic opencode.db.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync, existsSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createHash } from 'node:crypto'
import { DatabaseSync } from 'node:sqlite'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createOpencodeCompanion } from '../lib/companion.js'
import { createSupervisionStore } from '../lib/supervision.js'

const cases = JSON.parse(readFileSync(fileURLToPath(new URL('../../../spec/fixtures/runtime-policy-rotation/cases.json', import.meta.url)), 'utf8')).cases
// Windows keeps a worker's cwd locked for a moment after the process exits.
const removeHome = (home) => rmSync(home, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })

function catalog() {
  const db = new DatabaseSync(':memory:')
  db.exec(`
    create table session_v2 (id text primary key, parent_id text, directory text not null, title text, model text, revert text,
      time_created integer not null, time_updated integer not null, time_archived integer);
    create table session_message (id text primary key, session_id text not null, seq integer not null, type text not null,
      data text not null, time_updated integer not null);
  `)
  return {
    db,
    session(id, directory, title) {
      db.prepare('insert or ignore into session_v2 (id, parent_id, directory, title, model, revert, time_created, time_updated, time_archived) values (?,?,?,?,?,?,?,?,?)')
        .run(id, null, directory, title, null, null, Date.now(), Date.now(), null)
    },
    message(session, seq, type, text) {
      const data = type === 'user' ? { text } : { content: [{ type: 'text', text }] }
      db.prepare('insert into session_message (id, session_id, seq, type, data, time_updated) values (?,?,?,?,?,?)')
        .run(`${session}-${seq}`, session, seq, type, JSON.stringify(data), Date.now())
    },
    openDb: async () => ({ all: (sql, ...p) => db.prepare(sql).all(...p), close() {} }),
  }
}

async function fixture(t, { home = mkdtempSync(join(tmpdir(), 'opencode-rotate-')), db = catalog(), keep = false, tools = false } = {}) {
  const cwd = join(home, '.persona', 'assistant')
  mkdirSync(cwd, { recursive: true })
  const record = join(home, 'record.jsonl')
  if (!existsSync(record)) writeFileSync(record, '')
  const failNew = join(home, 'fail-new')
  const failConfig = join(home, 'fail-config')
  const env = { ...process.env, OPENCODE_CONFIG_CONTENT: '{}', FAKE_OPENCODE_RECORD: record, FAKE_OPENCODE_VERSION: '2.5.1', FAKE_OPENCODE_FAIL_NEW: failNew, FAKE_OPENCODE_FAIL_CONFIG: failConfig }
  const node = await startFakeNode(t, { features: ['assistant_pids', 'prefer_running', ...(tools ? ['visitor_run'] : [])] })
  node.visitorRun = () => ['/usr/bin/env']
  const personadBin = tools ? fileURLToPath(new URL('./fake-persona.mjs', import.meta.url)) : undefined
  const policyDir = join(home, 'policies')
  const store = createSupervisionStore({ home, env, bin: 'fake-probe', directory: policyDir,
    run: async (_, args, { env }) => {
      if (args[0] === '--version') return { stdout: 'opencode v2.5.1\n' }
      assert.deepEqual(args, ['debug', 'config', '--standalone'])
      const { mcp, ...config } = JSON.parse(env.OPENCODE_CONFIG_CONTENT)
      return { stdout: JSON.stringify([{ type: 'directory', path: join(home, 'config') }, { type: 'document', info: { ...config, ...(mcp ? { mcp: { servers: mcp } } : {}) } }]) }
    },
    acpFactory: () => ({ ensureStarted: async () => ({ capabilities: { sessionCapabilities: {} }, agentInfo: { version: '2.5.1' } }), stop: async () => {} }),
  })
  const companion = createOpencodeCompanion({ home, env, bin: process.execPath, args: [fileURLToPath(new URL('./fake-acp-worker.mjs', import.meta.url))],
    socketPath: node.path, retryMs: 20, pushDelayMs: 5, policyStore: store, openDb: db.openDb, personadBin,
    discoverModels: async () => [{ providerID: 'mock', id: 'one', name: 'One' }],
  })
  let stopped = false
  const stop = async () => { if (!stopped) { stopped = true; await companion.stop() } }
  t.after(async () => { await stop(); if (!keep) removeHome(home) })
  await companion.start(); await node.ready
  const calls = () => readFileSync(record, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse)
  const start = async (policy) => (await node.peer.call('session.start', { cwd, assistant: true, ...(policy ? { supervision_instructions: policy } : {}) })).session.session_id
  const send = (id, text, policy) => node.peer.call('session.send', { session_id: id, text, supervision_instructions: policy })
  const settled = (id) => until('turn settled', () => !companion.live.get(id).running && !companion.live.get(id).queued)
  const natives = () => existsSync(join(policyDir, 'natives.json')) ? JSON.parse(readFileSync(join(policyDir, 'natives.json'), 'utf8')).sessions : {}
  const news = () => calls().filter((call) => call.method === 'session/new')
  const prompts = () => calls().filter((call) => call.method === 'session/prompt')
  return { home, cwd, db, node, companion, store, policyDir, failNew, failConfig, calls, start, send, settled, natives, news, prompts, stop }
}

test('the rotate channel is advertised for a 2.x engine without an ACP systemPrompt', async (t) => {
  const f = await fixture(t)
  assert.equal(f.node.hello.caps.supervision_policy, true)
  assert.equal(f.node.hello.caps.supervision_policy_rotates, true)
})

test('the companion rotates exactly when the shared cases say the node resets the context', async (t) => {
  const f = await fixture(t)
  for (const c of cases) {
    const id = await f.start(c.running_text)
    const before = f.news().length
    const reply = await f.send(id, `turn for ${c.name}`, c.sending_text)
    await f.settled(id)
    assert.equal(Boolean(reply?.context_reset), c.rotates, `${c.name}: context_reset`)
    assert.equal(f.news().length - before, c.rotates ? 1 : 0, `${c.name}: new native sessions`)
    const state = f.companion.live.get(id)
    assert.equal(state.native !== id, c.rotates, `${c.name}: native session`)
    assert.equal(f.prompts().at(-1).params.sessionId, state.native, `${c.name}: the prompt goes to the current native session`)
    await f.node.peer.call('session.close', { session_id: id })
  }
})

test('a changed policy and a demotion each start a new native session carrying only their own policy', async (t) => {
  const f = await fixture(t)
  const id = await f.start('POLICY_A')
  await f.send(id, 'first', 'POLICY_A'); await f.settled(id)
  const firstFile = f.companion.live.get(id).policyRecord.file

  const changed = await f.send(id, 'second', 'POLICY_B')
  await f.settled(id)
  assert.equal(changed.context_reset, true)
  const second = f.companion.live.get(id).native
  assert.notEqual(second, id)
  assert.equal(existsSync(firstFile), false, 'the old policy file is removed')
  const worker = f.calls().findLast((call) => call.started)
  assert.deepEqual(worker.instructions.map((i) => i.text), ['POLICY_B'], 'the new process carries only the new policy')
  assert.equal(f.calls().some((call) => call.method === 'session/resume' && call.params.sessionId === id && call.worker === worker.worker), false,
    'the new process never resumes the session that holds the old policy')
  assert.deepEqual(f.natives()[id], { chain: [id, second], current: second, policy: f.natives()[id].policy })

  const demoted = await f.send(id, 'third', '')
  await f.settled(id)
  assert.equal(demoted.context_reset, true)
  const third = f.companion.live.get(id).native
  assert.notEqual(third, second)
  assert.deepEqual(f.calls().findLast((call) => call.started).instructions, [], 'a demoted conversation runs on no policy')
  assert.equal(f.companion.live.get(id).policyRecord, null)
  assert.deepEqual(f.natives()[id].chain, [id, second, third])
  for (const [text, native] of [['first', id], ['second', second], ['third', third]]) {
    assert.equal(f.prompts().find((call) => JSON.stringify(call.params.prompt).includes(text)).params.sessionId, native)
  }
})

test('a busy conversation refuses a policy change without starting a session', async (t) => {
  const f = await fixture(t)
  const id = await f.start('POLICY_A')
  await f.send(id, 'hold', 'POLICY_A')
  await until('held turn', () => f.prompts().some((call) => JSON.stringify(call.params.prompt).includes('hold')))
  const before = f.news().length
  await assert.rejects(f.send(id, 'must not run', 'POLICY_B'), (error) => error.code === 'busy')
  assert.equal(f.news().length, before)
  assert.equal(f.companion.live.get(id).native, id)
  await f.node.peer.call('session.interrupt', { session_id: id })
  assert.equal(f.prompts().some((call) => JSON.stringify(call.params.prompt).includes('must not run')), false)
})

test('a rotation that cannot start a session fails closed, sends nothing and keeps the conversation where it was', async (t) => {
  const f = await fixture(t)
  const id = await f.start('POLICY_A')
  await f.send(id, 'first', 'POLICY_A'); await f.settled(id)
  const record = f.companion.live.get(id).policyRecord
  writeFileSync(f.failNew, '')
  await assert.rejects(f.send(id, 'refused input', 'POLICY_B'), (error) => error.code === 'assistant_supervision_runtime')
  rmSync(f.failNew)
  const state = f.companion.live.get(id)
  assert.equal(state.native, id)
  assert.equal(state.policy, 'POLICY_A')
  assert.equal(readFileSync(state.policyRecord.file, 'utf8'), 'POLICY_A')
  assert.notEqual(state.policyRecord.file, undefined)
  assert.equal(f.natives()[id]?.current ?? id, id)
  assert.equal(f.prompts().some((call) => JSON.stringify(call.params.prompt).includes('refused input')), false)
  await f.send(id, 'retry', 'POLICY_A'); await f.settled(id)
  assert.equal(f.prompts().at(-1).params.sessionId, id)
  assert.ok(record)
})

test('a restarted companion keeps the native session and its policy, and reads the chain as one conversation', async (t) => {
  const db = catalog()
  const home = mkdtempSync(join(tmpdir(), 'opencode-rotate-restart-'))
  let first
  let second
  t.after(async () => {
    await second?.stop()
    await first?.stop()
    removeHome(home)
  })
  first = await fixture(t, { home, db, keep: true })
  const id = await first.start('POLICY_A')
  await first.send(id, 'before', 'POLICY_A'); await first.settled(id)
  await first.send(id, 'after', 'POLICY_B'); await first.settled(id)
  const native = first.companion.live.get(id).native
  await first.stop()

  db.session(id, first.cwd, 'Rotated conversation'); db.message(id, 1, 'user', 'before'); db.message(id, 2, 'assistant', 'reply one')
  db.session(native, first.cwd, 'Hidden native session'); db.message(native, 1, 'user', 'after'); db.message(native, 2, 'assistant', 'reply two')

  second = await fixture(t, { home, db, keep: true })
  await until('listed', () => second.node.last('runtime.sessions')?.sessions?.length > 0)
  const listed = second.node.last('runtime.sessions').sessions.map((row) => row.session_id)
  assert.ok(listed.includes(id))
  assert.equal(listed.includes(native), false, 'a rotated-away native session is not a conversation of its own')
  const page = await second.node.peer.call('session.items', { session_id: id, limit: 20 })
  assert.deepEqual(page.items.map((item) => item.text), ['before', 'reply one', 'after', 'reply two'])
  assert.deepEqual(page.items.map((item) => item.seq), [1, 2, 3, 4])
  await assert.rejects(second.node.peer.call('session.send', { session_id: native, text: 'x' }), (error) => error.code === 'not_found')

  const before = second.news().length
  const same = await second.send(id, 'same policy after restart', 'POLICY_B')
  await second.settled(id)
  assert.equal(Boolean(same?.context_reset), false, 'the policy the session was created with needs no rotation')
  assert.equal(second.news().length, before)
  assert.equal(second.prompts().at(-1).params.sessionId, native)
  assert.ok(second.calls().some((call) => call.method === 'session/resume' && call.params.sessionId === native))
})

test('an unreadable native-session map refuses assistant conversations instead of resuming an old session', async (t) => {
  const home = mkdtempSync(join(tmpdir(), 'opencode-rotate-broken-'))
  let f
  t.after(async () => {
    await f?.stop()
    removeHome(home)
  })
  mkdirSync(join(home, 'policies'), { recursive: true, mode: 0o700 })
  writeFileSync(join(home, 'policies', 'natives.json'), '{"kind":"persona-opencode-natives","version":1,"sessions":{"a":{"chain":["b"],"current":"b"}}}')
  const db = catalog()
  f = await fixture(t, { home, db, keep: true })
  assert.equal(f.node.hello.caps.supervision_policy, undefined, 'the probe fails closed on a broken map')
  db.session('ses_disk', f.cwd, 'Disk conversation')
  await assert.rejects(f.send('ses_disk', 'hello', ''), (error) => error.code === 'assistant_supervision_runtime')
})

test('rotated native chains keep live seq monotonic past accumulated v2 DB offsets without history ping-pong', async (t) => {
  const db = catalog()
  const f = await fixture(t, { db })
  const id = await f.start('POLICY_A')
  await f.send(id, 'turn one', 'POLICY_A')
  await f.settled(id)

  // First native segment persisted with sparse v2 SQLite seq far ahead of liveSeq.
  db.session(id, f.cwd, 'Rotated sparse')
  db.message(id, 10, 'user', 'turn one')
  db.message(id, 50, 'assistant', 'reply one')

  // Rotate to second native segment under POLICY_B: live seq must advance past segment 1's DB toSeq (50).
  const rotated = await f.send(id, 'turn two', 'POLICY_B')
  await f.settled(id)
  assert.equal(rotated.context_reset, true)
  const native2 = f.companion.live.get(id).native
  assert.notEqual(native2, id)

  const afterTurn2 = await f.node.peer.call('session.items', { session_id: id, limit: 50 })
  const turn2History = afterTurn2.history
  assert.match(turn2History, new RegExp(`^opencode:${id}:${native2}:live:[0-9a-f]{8}$`))
  const turn2User = afterTurn2.items.find((it) => it.role === 'user' && it.text === 'turn two')
  assert.ok(turn2User && turn2User.seq > 50, `rotated turn 2 user seq ${turn2User?.seq} must exceed segment 1 DB toSeq 50`)

  // Persist segment 2 in DB with sparse seq 40 (accumulated chain toSeq = 50 + 40 = 90) and send Turn 3.
  db.session(native2, f.cwd, 'Rotated seg 2')
  db.message(native2, 15, 'user', 'turn two')
  db.message(native2, 40, 'assistant', 'reply two')

  await f.send(id, 'turn three', 'POLICY_B')
  await f.settled(id)

  const afterTurn3 = await f.node.peer.call('session.items', { session_id: id, limit: 50 })
  assert.equal(afterTurn3.history, turn2History, 'follow-up turn on rotated segment must keep history stable')
  const turn3User = afterTurn3.items.find((it) => it.role === 'user' && it.text === 'turn three')
  assert.ok(turn3User && turn3User.seq > 90, `turn 3 user seq ${turn3User?.seq} must exceed accumulated chain DB toSeq 90`)
  assert.ok(afterTurn3.to_seq > afterTurn2.to_seq)
})

test('rotated chain tracks current-segment revert consistently without falsely resetting liveMode after follow-up sends', async (t) => {
  const db = catalog()
  const f = await fixture(t, { db })
  const id = await f.start('POLICY_A')
  await f.send(id, 'segment one input', 'POLICY_A')
  await f.settled(id)

  // Segment 1 has no revert.
  db.session(id, f.cwd, 'Rotated revert chain')
  db.message(id, 10, 'user', 'segment one input')
  db.message(id, 20, 'assistant', 'segment one reply')

  // Rotate to segment 2 under POLICY_B and persist segment 2.
  const rotated = await f.send(id, 'segment two input', 'POLICY_B')
  await f.settled(id)
  assert.equal(rotated.context_reset, true)
  const native2 = f.companion.live.get(id).native
  assert.notEqual(native2, id)
  db.session(native2, f.cwd, 'Segment two')
  db.message(native2, 10, 'user', 'segment two input')
  db.message(native2, 20, 'assistant', 'segment two reply')

  // External revert happens on the current (second) segment while segment 1 stays un-reverted.
  db.db.prepare('update session_v2 set revert = ? where id = ?').run('{"messageID":"seg2-rev1"}', native2)
  const reverted = await f.node.peer.call('session.items', { session_id: id, limit: 50 })
  assert.match(reverted.history, new RegExp(`^opencode:${id}:${native2}:r[0-9a-f]{8}$`))
  assert.equal(reverted.to_seq, 40)
  assert.equal(f.companion.live.get(id).liveMode, false)

  // Send a follow-up turn without yet flushing it to SQLite (delayed flush window).
  // Idle reads must NOT mistake the unchanged segment-2 revert for a new external revert.
  await f.send(id, 'after revert live turn', 'POLICY_B')
  await f.settled(id)
  assert.equal(f.companion.live.get(id).liveMode, true)

  const liveAfterSend = await f.node.peer.call('session.items', { session_id: id, limit: 50 })
  assert.match(liveAfterSend.history, new RegExp(`^opencode:${id}:${native2}:r[0-9a-f]{8}:live:[0-9a-f]{8}$`))
  assert.ok(
    liveAfterSend.items.some((it) => it.role === 'user' && it.text === 'after revert live turn'),
    'delayed-flush live turn must not be dropped by a false revert mismatch on a rotated chain',
  )
  assert.ok(liveAfterSend.to_seq > 40)

  // Repeat idle read: still stays on the exact same live history without resetting liveMode.
  const secondIdleRead = await f.node.peer.call('session.items', { session_id: id, limit: 50 })
  assert.equal(secondIdleRead.history, liveAfterSend.history)
  assert.equal(secondIdleRead.to_seq, liveAfterSend.to_seq)
  assert.equal(f.companion.live.get(id).liveMode, true)

  // Rotating again to segment 3 (not yet flushed, then flushed without revert) keeps the chain revert key stable.
  const rotated3 = await f.send(id, 'segment three input', '')
  await f.settled(id)
  assert.equal(rotated3.context_reset, true)
  const native3 = f.companion.live.get(id).native
  assert.notEqual(native3, native2)
  const seg3PreFlush = await f.node.peer.call('session.items', { session_id: id, limit: 50 })
  assert.equal(f.companion.live.get(id).liveMode, true)
  assert.ok(seg3PreFlush.items.some((it) => it.role === 'user' && it.text === 'segment three input'))

  db.session(native3, f.cwd, 'Segment three')
  const seg3PostRow = await f.node.peer.call('session.items', { session_id: id, limit: 50 })
  assert.equal(seg3PostRow.history, seg3PreFlush.history)
  assert.equal(f.companion.live.get(id).liveMode, true)
})

// Two conversations that have moved on, the owner's and a visitor's, with the background commands OpenCode kept.
async function moved(t, ages, tools) {
  const { db, ...rest } = catalog(), home = mkdtempSync(join(tmpdir(), 'opencode-rotate-list-')), cwd = join(home, '.persona', 'assistant')
  db.exec(`create table job (notification_id text primary key, id text not null, session_id text not null, child_session_id text, kind text not null,
    title text, status text not null, output text, error text, recovery text not null, time_created integer not null, time_updated integer not null)`)
  // The owner's conversation has the id of its first native session; a visitor's has one that OpenCode never saw.
  const conversations = { ses_owner: ['ses_owner', 'ses_owner2', 'ses_owner3'], 'opencode-01a20000-0000-7000-8000-0000000000a3': ['ses_visitor', 'ses_visitor2', 'ses_visitor3'] }
  const job = (id, native, status, created, ended) => db.prepare('insert into job (notification_id, id, session_id, kind, status, recovery, time_created, time_updated) values (?,?,?,?,?,?,?,?)')
    .run(`n-${id}`, id, native, 'shell', status, '{}', Date.now() - created, Date.now() - ended)
  let f
  const restart = async () => { await f?.stop(); f = await fixture(t, { home, db: { db, ...rest }, keep: true, tools }); return f }
  await restart()
  t.after(async () => { await f.stop(); removeHome(home) })
  for (const [id, natives] of Object.entries(conversations)) {
    for (const [i, native] of natives.entries()) {
      db.prepare('insert into session_v2 (id, directory, title, time_created, time_updated) values (?,?,?,?,?)').run(native, cwd, `title of ${native}`, Date.now() - ages[0] + i * 60_000, Date.now() - ages[i])
      rest.message(native, 1, 'user', `in ${native}`)
      if (native !== id) await f.store.setNative(id, native, createHash('sha256').update('').digest('hex'))
    }
  }
  // How id is listed by now: twice, as the first list may have been under way.
  const row = async (id) => {
    for (let i = 0; i < 2; i++) {
      const before = f.node.all('runtime.sessions').length
      await f.companion.runtime.pushNow()
      await until('the list', () => f.node.all('runtime.sessions').length > before)
    }
    return f.node.last('runtime.sessions').sessions.find((r) => r.session_id === id)
  }
  return { db, conversations: Object.entries(conversations), job, restart, row }
}

test('a conversation is listed as its newest native session, with the commands of all of them', async (t) => {
  const minute = 60_000, day = 24 * 60 * minute, since = (ms) => new Date(Date.now() - ms).toISOString()
  const { db, conversations, job, restart } = await moved(t, [20 * day, 8 * day, 5 * minute])
  for (const [id, natives] of conversations) {
    job(`${id}-later`, natives[2], 'completed', 60 * minute, 5 * minute)
    job(`${id}-sooner`, natives[1], 'error', 60 * minute, 10 * minute)
    job(`${id}-stale`, natives[2], 'running', 60 * minute, minute)
  }
  for (const when of ['all kept', 'the first gone']) {
    const f = await restart()
    await until('the list', () => f.node.last('runtime.sessions')?.sessions.length)
    const { sessions: rows } = f.node.last('runtime.sessions'), history = (await f.node.peer.call('sessions.history', { since: since(60 * minute) })).rows
    for (const [id, natives] of conversations) {
      for (const [where, from] of [['list', rows], ['history', history]]) {
        const mine = from.filter((r) => r.session_id === id || natives.includes(r.session_id))
        assert.deepEqual(mine.map((r) => [r.session_id, r.title]), [[id, `title of ${natives[2]}`]], `${when}: ${where}`)
        assert.ok(mine[0].updated_at > since(6 * minute), `${when}: ${where}`)
      }
      if (when === 'all kept') assert.ok(history.find((r) => r.session_id === id).started_at < since(20 * day - minute / 2), 'it began with the first')
      const row = rows.find((r) => r.session_id === id)
      assert.deepEqual([row.status, row.background, row.background_ended.map((b) => b.id)], ['offline', undefined, [`${id}-sooner`, `${id}-later`]], when)
      const { items } = await f.node.peer.call('session.items', { session_id: id, limit: 20 })
      assert.deepEqual(items.map((i) => i.text), (when === 'all kept' ? natives : natives.slice(1)).map((native) => `in ${native}`))
      db.prepare('delete from session_v2 where id = ?').run(natives[0])
    }
  }
})

test('a conversation that goes on keeps the title it is listed with, or the name it was given', async (t) => {
  const { conversations, restart, row } = await moved(t, [3000, 2000, 1000], true), f = await restart()
  for (const [id, natives] of conversations) {
    const call = (method, params) => f.node.peer.call(method, { session_id: id, ...params })
    const title = async () => (await row(id)).title
    const listed = `title of ${natives[2]}`
    assert.equal(await title(), listed)
    await call('session.modes', { permission_mode: 'acceptEdits' })
    assert.equal(await title(), listed, 'after a change of mode')
    await call('session.send', { text: 'title:its own title' }); await f.settled(id)
    assert.equal(await title(), 'its own title', 'OpenCode names it')
    await call('session.rename', { title: 'the owner\'s name' })
    await f.send(id, 'title:another title', 'POLICY_B'); await f.settled(id)
    assert.notEqual(f.companion.live.get(id).native, natives[2], 'it moved on')
    assert.equal(await title(), 'the owner\'s name')
  }
})

test('only a command of its present native session runs in a conversation', async (t) => {
  const { conversations, job, restart, row } = await moved(t, [3000, 2000, 1000], true), f = await restart()
  for (const [id, natives] of conversations) {
    for (const native of natives) job(`in ${native}`, native, 'running', 0, 0)
    await f.node.peer.call('session.modes', { session_id: id, permission_mode: 'acceptEdits' })
    assert.deepEqual((await row(id)).background?.map((b) => b.id), [`in ${natives[2]}`])
  }
})

test('failed session.start rolls back persisted native mapping and nativeOwner so retries stay clean', async (t) => {
  // Case 1: rotate-channel start fails during post-creation plan mode config (no explicit session_id).
  const f = await fixture(t, { tools: true })
  writeFileSync(f.failConfig, '1')
  await assert.rejects(
    f.node.peer.call('session.start', {
      cwd: f.cwd,
      assistant: true,
      supervision_instructions: 'POLICY_A',
      permission_mode: 'plan',
    }),
  )
  assert.deepEqual(f.natives(), {}, 'failed rotate start must not leave a ghost natives.json entry')
  assert.equal(f.store.absorbed().size, 0)
  assert.equal(f.companion.live.size, 0)

  // Case 2: named visitor session fails during start, then retries cleanly with the same session_id.
  const visitorId = 'opencode-visitor-rollback'
  await assert.rejects(
    f.node.peer.call('session.start', {
      cwd: f.cwd,
      assistant: true,
      session_id: visitorId,
      supervision_instructions: 'POLICY_A',
      permission_mode: 'plan',
    }),
  )
  assert.deepEqual(f.natives(), {}, 'failed named start must remove the persisted native mapping')
  assert.equal(f.store.nativeOf(visitorId), visitorId)
  assert.equal(f.store.absorbed().size, 0)

  rmSync(f.failConfig, { force: true })
  const retried = await f.node.peer.call('session.start', {
    cwd: f.cwd,
    assistant: true,
    session_id: visitorId,
    supervision_instructions: 'POLICY_A',
    permission_mode: 'plan',
  })
  assert.equal(retried.session.session_id, visitorId)
  const currentNative = f.companion.live.get(visitorId).native
  assert.deepEqual(
    f.natives()[visitorId].chain,
    [visitorId, currentNative],
    'retried named start must not inherit the rolled-back native session in its chain',
  )
})
