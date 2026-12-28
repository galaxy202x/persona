import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import fs, { appendFile, mkdir, mkdtemp, realpath, rm, stat, utimes, writeFile } from 'node:fs/promises'
import { syncBuiltinESMExports } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { cursorPrompt, cursorStore } from '../store.mjs'

const cli = '11111111-1111-4111-8111-111111111111'
const editor = '22222222-2222-4222-8222-222222222222'
const line = (role, text) => JSON.stringify({ role, message: { content: [{ type: 'text', text }] } })

test('discovers only CLI sessions and reads new records without moving old IDs', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-test-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)
  await store.refresh()
  assert.deepEqual(store.rows(), [])

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true, createdAtMs: 1000 }))

  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(join(transcripts, cli), { recursive: true })
  await writeFile(join(transcripts, editor + '.jsonl'), line('user', 'editor only') + '\n')
  const file = join(transcripts, cli, cli + '.jsonl')
  const wrapped = '<timestamp>Wednesday, Dec 2, 2026, 5:47 PM (UTC+8)</timestamp>\n<user_query>\nCLI prompt\n</user_query>'
  await writeFile(file, line('user', wrapped) + '\n')
  assert.equal(await store.refresh(), true)
  const [row] = store.rows()
  assert.equal(store.rows().length, 1)
  assert.equal(row.title, 'CLI prompt')
  assert.equal(row.cwd, root)
  assert.equal(row.status, 'unknown')
  assert.ok(Number.isSafeInteger(row.rev))
  const params = { session_id: row.session_id, limit: 10 }
  const initial = await store.items(params)
  assert.equal(initial.to_seq, 1)
  assert.deepEqual(initial.items.map(item => item.text), ['CLI prompt'])
  assert.equal(initial.items[0].ts, '2026-12-02T09:47:00.000Z')

  await appendFile(file, line('assistant', 'completed answer'))
  assert.equal(await store.refresh(), true)
  assert.equal((await store.items(params)).to_seq, 1)
  await appendFile(file, '\n')
  await store.refresh()
  const delta = await store.items({ ...params, after_seq: 1 })
  assert.equal(delta.history, initial.history)
  assert.equal(delta.from_seq, 1)
  assert.equal(delta.to_seq, 2)
  assert.deepEqual(delta.items.map(item => item.text), ['completed answer'])
  // A record without any timestamp field now keeps the transcript file's stable mtime instead of omitting ts.
  assert.ok(Number.isFinite(Date.parse(delta.items[0].ts)), 'appended record carries a valid fallback ts')

  await writeFile(file, line('user', 'replacement') + '\n')
  await store.refresh()
  const replaced = await store.items(params)
  assert.notEqual(replaced.history, initial.history)
  assert.equal(replaced.to_seq, 1)
  assert.deepEqual(replaced.items.map(item => item.text), ['replacement'])

  await rm(file)
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows().length, 0)
  await assert.rejects(store.items(params), { code: 'not_found' })
})

test('read reflects appended and deleted transcripts between inventory refreshes', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-live-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true, createdAtMs: 1000 }))

  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(join(transcripts, cli), { recursive: true })
  const file = join(transcripts, cli, cli + '.jsonl')
  await writeFile(file, line('user', 'first prompt') + '\n')
  assert.equal(await store.refresh(), true)

  const [row] = store.rows()
  const params = { session_id: row.session_id, limit: 10 }
  const first = await store.items(params)
  assert.equal(first.to_seq, 1)
  assert.deepEqual(first.items.map(item => item.text), ['first prompt'])

  // Append a committed record without running store.refresh().
  await appendFile(file, line('assistant', 'live reply') + '\n')
  const second = await store.items(params)
  assert.equal(second.history, first.history)
  assert.equal(second.to_seq, 2)
  assert.deepEqual(second.items.map(item => item.text), ['first prompt', 'live reply'])
  // Subsequent read at the same live revision reuses the cached snapshot object.
  assert.equal(await store.read(row.session_id), await store.read(row.session_id))
  // Background refresh still observes the catalog fileRev change for row metadata.
  assert.equal(await store.refresh(), true)

  // Deleting the transcript before the next refresh immediately rejects with not_found.
  await rm(file)
  await assert.rejects(store.items(params), { code: 'not_found' })
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows().length, 0)
})

test('item timestamps follow the real-record chain and fall back to the file mtime', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-ts-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))

  const dir = join(root, 'projects', 'project', 'agent-transcripts', cli)
  await mkdir(dir, { recursive: true })
  const file = join(dir, cli + '.jsonl')
  const fixedMtime = new Date('2026-03-04T05:06:07.000Z')
  const records = [
    { role: 'user', timestamp: '2026-01-02T03:04:05.000Z', message: { content: [{ type: 'text', text: 'iso timestamp wins' }] } },
    { role: 'assistant', ts: 1704164645, message: { content: [{ type: 'text', text: 'seconds timestamp' }] } },
    { role: 'user', created_at: '2026-05-06T07:08:09.000Z', message: { content: [{ type: 'text', text: 'created at fallback' }] } },
    { role: 'assistant', message: { content: [{ type: 'text', text: 'no timestamp fields' }] } },
  ]
  await writeFile(file, records.map(record => JSON.stringify(record)).join('\n') + '\n')
  await utimes(file, fixedMtime, fixedMtime)
  assert.equal(await store.refresh(), true)

  const [row] = store.rows()
  const page = await store.items({ session_id: row.session_id, limit: 50 })
  assert.equal(page.items.length, 4)
  assert.equal(page.items[0].ts, '2026-01-02T03:04:05.000Z')
  assert.equal(page.items[1].ts, new Date(1704164645 * 1000).toISOString())
  assert.equal(page.items[2].ts, '2026-05-06T07:08:09.000Z')
  // The record with no persisted time uses the transcript file's stable mtime, never the read clock.
  assert.equal(page.items[3].ts, fixedMtime.toISOString())
  for (const item of page.items) assert.ok(Number.isFinite(Date.parse(item.ts)), `item ${item.id} has a valid ts`)
})

test('the <timestamp> prompt envelope supplies ts when the record has none', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-envelope-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)

  const chat = join(root, 'chats', 'workspace', editor)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))

  const dir = join(root, 'projects', 'project', 'agent-transcripts', editor)
  await mkdir(dir, { recursive: true })
  const file = join(dir, editor + '.jsonl')
  const wrapped = '<timestamp>Thursday, Jan 15, 2026, 10:30 AM (UTC+0)</timestamp>\n<user_query>\nenvelope time\n</user_query>'
  await writeFile(file, JSON.stringify({ role: 'user', message: { content: [{ type: 'text', text: wrapped }] } }) + '\n')
  await store.refresh()

  const [row] = store.rows()
  const page = await store.items({ session_id: row.session_id, limit: 10 })
  assert.deepEqual(page.items.map(item => item.text), ['envelope time'])
  assert.equal(page.items[0].ts, '2026-01-15T10:30:00.000Z')
})

test('opt-in includeIde lists editor transcripts read-only without changing default behavior', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-ide-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(transcripts, editor + '.jsonl'), line('user', 'IDE chat') + '\n')

  const defaultStore = cursorStore(root)
  await defaultStore.refresh()
  assert.deepEqual(defaultStore.rows(), [])

  const ideStore = cursorStore(root, { includeIde: true })
  await ideStore.refresh()
  const rows = ideStore.rows()
  assert.equal(rows.length, 1)
  assert.equal(rows[0].title, 'IDE chat')
  assert.deepEqual(rows[0].capabilities, { read: true, send: false })
  assert.equal(rows[0].read_only_reason, 'cursor_ide_read_only')
})

test('resolveProjectCwd backtracks past greedy sibling prefixes and falls back to transcriptCwd on unresolved slugs', {
  skip: process.platform === 'win32',
}, async t => {
  const root = await realpath(await mkdtemp(join(tmpdir(), 'persona-cursor-cwd-')))
  t.after(() => rm(root, { recursive: true, force: true }))

  // Case 1: both <root>/foo-bar and <root>/foo/bar-baz exist.
  const wrongSibling = join(root, 'foo-bar')
  const nestedTarget = join(root, 'foo', 'bar-baz')
  const actualWorkspace = join(root, 'actual-workspace')
  await Promise.all([
    mkdir(wrongSibling, { recursive: true }),
    mkdir(nestedTarget, { recursive: true }),
    mkdir(actualWorkspace, { recursive: true }),
  ])

  const nestedSlug = nestedTarget.slice(1).replace(/[/. _]/g, '-')
  const staleSlug = join(root, 'deleted-repo').slice(1).replace(/[/. _]/g, '-')
  const nestedDir = join(root, 'projects', nestedSlug, 'agent-transcripts')
  const staleDir = join(root, 'projects', staleSlug, 'agent-transcripts')
  await Promise.all([mkdir(nestedDir, { recursive: true }), mkdir(staleDir, { recursive: true })])

  await writeFile(join(nestedDir, cli + '.jsonl'), line('user', 'nested project chat') + '\n')
  await writeFile(
    join(staleDir, editor + '.jsonl'),
    line('user', `Workspace Path: ${actualWorkspace}\nhello from moved repo`) + '\n',
  )

  const store = cursorStore(root, { includeIde: true })
  await store.refresh()
  const byId = Object.fromEntries(store.rows().map(row => [row.session_id, row]))

  assert.equal(
    byId['cursor-cli-' + cli]?.cwd,
    nestedTarget,
    'must backtrack past foo-bar sibling to resolve foo/bar-baz',
  )
  assert.equal(
    byId['cursor-cli-' + editor]?.cwd,
    actualWorkspace,
    'must not return partial ancestor directory when suffix is missing, allowing transcriptCwd fallback',
  )
})

test('refresh reports changed when meta.json finishes writing or updates without modifying the transcript', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-meta-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const workA = join(root, 'work-a')
  const workB = join(root, 'work-b')
  const chat = join(root, 'chats', 'workspace', cli)
  const transcriptDir = join(root, 'projects', 'project', 'agent-transcripts', cli)
  await Promise.all([
    mkdir(workA, { recursive: true }),
    mkdir(workB, { recursive: true }),
    mkdir(chat, { recursive: true }),
    mkdir(transcriptDir, { recursive: true }),
  ])
  await writeFile(join(chat, 'store.db'), '')
  // Simulate Cursor replacing meta.json mid-write while the transcript already exists.
  await writeFile(join(chat, 'meta.json'), '{"cwd":')
  await writeFile(join(transcriptDir, cli + '.jsonl'), line('user', 'cli session') + '\n')

  const store = cursorStore(root, { includeIde: true })
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows()[0]?.read_only_reason, 'cursor_ide_read_only')

  // Once meta.json finishes writing, refresh() must report changed even though the transcript fileRev did not change.
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: workA, hasConversation: true, createdAtMs: 1_700_000_000_000 }))
  assert.equal(await store.refresh(), true, 'transition from cursor_ide_read_only to writable CLI session must mark catalog changed')
  assert.equal(store.rows()[0]?.read_only_reason, undefined)
  assert.equal(store.rows()[0]?.cwd, workA)
  assert.equal(store.rows()[0]?.started_at, new Date(1_700_000_000_000).toISOString())

  // An unchanged rescan must still report false.
  assert.equal(await store.refresh(), false)

  // Updating meta.json metadata (cwd) without touching the transcript must also report changed.
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: workB, hasConversation: true, createdAtMs: 1_700_000_000_000 }))
  assert.equal(await store.refresh(), true, 'updated meta.json cwd must mark catalog changed')
  assert.equal(store.rows()[0]?.cwd, workB)
})

test('includeIde projects assistant tool_use blocks with proto.Item tool_name, tool_input, and tool_use_id', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-tools-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(transcripts, { recursive: true })
  const records = [
    { role: 'user', message: { content: [{ type: 'text', text: 'check app.ts' }] } },
    {
      role: 'assistant',
      timestamp: '2026-04-01T12:00:00.000Z',
      message: {
        content: [
          { type: 'tool_use', id: 'toolu_read_1', name: 'read', input: { file_path: '/work/app.ts' } },
          { type: 'tool_use', name: 'bash', input: ['not-a-plain-object'] },
          { type: 'text', text: 'looks good' },
        ],
      },
    },
  ]
  await writeFile(join(transcripts, editor + '.jsonl'), records.map(r => JSON.stringify(r)).join('\n') + '\n')

  const store = cursorStore(root, { includeIde: true })
  await store.refresh()
  const [row] = store.rows()
  const page = await store.items({ session_id: row.session_id, limit: 20 })
  const toolItems = page.items.filter(item => item.kind === 'tool_use')

  assert.equal(toolItems.length, 2)
  assert.equal(toolItems[0].tool_name, 'Read')
  assert.deepEqual(toolItems[0].tool_input, { file_path: '/work/app.ts' })
  assert.equal(toolItems[0].tool_use_id, 'toolu_read_1')
  assert.equal('name' in toolItems[0], false)
  assert.equal('input' in toolItems[0], false)

  assert.equal(toolItems[1].tool_name, 'Bash')
  assert.equal(toolItems[1].tool_input, undefined)
  assert.equal(toolItems[1].tool_use_id, undefined)
  assert.equal('name' in toolItems[1], false)
  assert.equal('input' in toolItems[1], false)
})

test('transcriptTitle and snapshot skip empty user_query wrappers and fall back cleanly', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-empty-wrap-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(transcripts, { recursive: true })

  // Case 1: first user message has only an empty <user_query> wrapper, second user message has the real prompt.
  const withLater = join(transcripts, cli + '.jsonl')
  await writeFile(withLater, [
    JSON.stringify({
      role: 'user',
      message: { content: [{ type: 'text', text: '<timestamp>2026-01-01T00:00:00Z</timestamp>\n<user_query>\n   \n</user_query>' }] },
    }),
    JSON.stringify({
      role: 'user',
      message: { content: [{ type: 'text', text: '<user_query>\nReal second prompt\n</user_query>' }] },
    }),
    line('assistant', 'Answer'),
  ].join('\n') + '\n')

  // Case 2: only empty <user_query> wrapper in the transcript -> must fall back to "Cursor CLI".
  const onlyEmpty = join(transcripts, editor + '.jsonl')
  await writeFile(onlyEmpty, [
    JSON.stringify({
      role: 'user',
      message: { content: [{ type: 'text', text: '<user_query></user_query>' }] },
    }),
    line('assistant', 'Silent'),
  ].join('\n') + '\n')

  const store = cursorStore(root, { includeIde: true })
  await store.refresh()
  const byId = Object.fromEntries(store.rows().map(r => [r.session_id, r]))

  assert.equal(byId['cursor-cli-' + cli]?.title, 'Real second prompt', 'empty <user_query> wrapper must be skipped for title')
  assert.equal(byId['cursor-cli-' + editor]?.title, 'Cursor CLI', 'transcript with only empty <user_query> must fall back to Cursor CLI')

  const items1 = (await store.items({ session_id: 'cursor-cli-' + cli, limit: 20 })).items
  assert.deepEqual(items1.map(i => [i.role, i.text]), [['user', 'Real second prompt'], ['assistant', 'Answer']])

  const items2 = (await store.items({ session_id: 'cursor-cli-' + editor, limit: 20 })).items
  assert.deepEqual(items2.map(i => [i.role, i.text]), [['assistant', 'Silent']])
})

test('transcriptCwd scans past stale/non-existent path matches to find a later existing directory', {
  skip: process.platform === 'win32',
}, async t => {
  const root = await realpath(await mkdtemp(join(tmpdir(), 'persona-cursor-cwd-scan-')))
  t.after(() => rm(root, { recursive: true, force: true }))
  const realDir = join(root, 'existing-repo')
  await mkdir(realDir, { recursive: true })
  const missingDir = join(root, 'deleted-dir')
  const transcripts = join(root, 'projects', 'unresolved-slug', 'agent-transcripts')
  await mkdir(transcripts, { recursive: true })

  await writeFile(join(transcripts, cli + '.jsonl'), [
    line('user', `Workspace Path: ${missingDir}\nfirst line`),
    JSON.stringify({
      role: 'assistant',
      message: {
        content: [
          { type: 'tool_use', id: 'c1', name: 'Read', input: { file_path: join(missingDir, 'gone.txt') } },
          { type: 'tool_use', id: 'c2', name: 'Bash', input: { working_directory: realDir } },
        ],
      },
    }),
  ].join('\n') + '\n')

  const store = cursorStore(root, { includeIde: true })
  await store.refresh()
  assert.equal(store.rows()[0]?.cwd, realDir, 'transcriptCwd must continue scanning after non-existent path matches')
})

test('snapshot rotates history generation beyond prompt-v3/prompt-v5 and cursorPrompt strips leading whitespace', async t => {
  assert.deepEqual(
    cursorPrompt('  \n<timestamp>Thursday, Jan 15, 2026, 10:30 AM (UTC+0)</timestamp>\n<user_query>\nLeading space\n</user_query>  '),
    { text: 'Leading space', ts: '2026-01-15T10:30:00.000Z' },
  )
  assert.deepEqual(cursorPrompt('\t<user_query>Trimmed</user_query>'), { text: 'Trimmed', ts: undefined })

  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-gen-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const chat = join(root, 'chats', 'workspace', cli)
  const transcripts = join(root, 'projects', 'project', 'agent-transcripts', cli)
  await Promise.all([mkdir(chat, { recursive: true }), mkdir(transcripts, { recursive: true })])
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))
  const file = join(transcripts, cli + '.jsonl')
  const firstLine = line('user', '<user_query></user_query>') + '\n'
  await writeFile(file, firstLine + line('assistant', 'Reply') + '\n')
  const st = await stat(file)
  const sha = (buf) => createHash('sha256').update(buf).digest('hex')
  const firstHash = sha(Buffer.from(firstLine))
  const legacyV3 = `cursor-${sha(Buffer.from(`prompt-v3:${cli}:${st.dev}:${st.ino}:${firstHash}`)).slice(0, 24)}`
  const legacyV5 = `cursor-${sha(Buffer.from(`prompt-v5:${cli}:${st.dev}:${st.ino}:${firstHash}`)).slice(0, 24)}`

  const cliStore = cursorStore(root, { includeIde: false })
  await cliStore.refresh()
  const cliPage = await cliStore.items({ session_id: 'cursor-cli-' + cli, limit: 10 })
  assert.notEqual(cliPage.history, legacyV3, 'CLI history token must rotate past prompt-v3 after omitting blank wrapper items')

  const ideStore = cursorStore(root, { includeIde: true })
  await ideStore.refresh()
  const idePage = await ideStore.items({ session_id: 'cursor-cli-' + cli, limit: 10 })
  assert.notEqual(idePage.history, legacyV5, 'IDE history token must rotate past prompt-v5 after omitting blank wrapper items')
  assert.notEqual(idePage.history, cliPage.history, 'CLI and IDE projection generations must remain distinct')
})

test('workspace hints prefer full paths, tolerate trailing prose and skip missing directories', {
  skip: process.platform === 'win32',
}, async t => {
  const root = await realpath(await mkdtemp(join(tmpdir(), 'persona-cursor-path-')))
  t.after(() => rm(root, { recursive: true, force: true }))
  const folder = join(root, 'projects', '123', 'agent-transcripts')
  const spaced = join(root, 'My Projects', 'cursor app')
  const short = join(root, 'My')
  const docs = join(root, 'docs')
  for (const path of [folder, spaced, short, docs]) await mkdir(path, { recursive: true })
  const noteFile = join(docs, 'README.md')
  await writeFile(noteFile, 'hi')
  for (const [hint, expected] of [
    [short + ' (branch)', short],
    [spaced + '   ', spaced],
    [join(root, 'deleted project') + '\nWorkspace Path: ' + spaced, spaced],
  ]) {
    await writeFile(join(folder, editor + '.jsonl'), line('user', 'Workspace Path: ' + hint) + '\n')
    const store = cursorStore(root, { includeIde: true })
    await store.refresh()
    assert.equal(store.rows()[0]?.cwd, expected, hint)
  }
  // A Workspace Path pointing at a file must not block the later tool file_path pass from resolving its dirname.
  await writeFile(join(folder, editor + '.jsonl'), [
    line('user', 'Workspace Path: ' + noteFile),
    JSON.stringify({ role: 'assistant', message: { content: [{ type: 'tool_use', id: 'c1', name: 'Read', input: { file_path: noteFile } }] } }),
  ].join('\n') + '\n')
  const fileFallbackStore = cursorStore(root, { includeIde: true })
  await fileFallbackStore.refresh()
  assert.equal(fileFallbackStore.rows()[0]?.cwd, docs)
})

// Real filesystems cannot reliably produce invalid stat times.
async function timedTranscript(t, times) {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-times-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const { open, lstat } = fs
  t.mock.method(fs, 'lstat', async path => {
    const stats = await lstat(path)
    return path.endsWith('.jsonl') ? Object.assign(stats, times()) : stats
  })
  t.mock.method(fs, 'open', async (...args) => {
    const file = await open(...args)
    const stat = file.stat.bind(file)
    file.stat = async () => Object.assign(await stat(), times())
    return file
  })
  syncBuiltinESMExports()
  t.after(() => {
    t.mock.restoreAll()
    syncBuiltinESMExports()
  })
  const folder = join(root, 'projects', '123', 'agent-transcripts')
  await mkdir(folder, { recursive: true })
  const file = join(folder, editor + '.jsonl')
  await writeFile(file, [
    line('user', 'prompt'),
    JSON.stringify({ role: 'assistant', message: { content: [{ type: 'tool_use', name: 'Read' }] } }),
    JSON.stringify({ role: 'assistant', timestamp: 1700000000, message: { content: [{ type: 'text', text: 'answer' }] } }),
  ].join('\n') + '\n')
  return { root, store: cursorStore(root, { includeIde: true }) }
}

const invalidTimes = [NaN, Infinity, -Infinity, 9e15, -9e15]

test('stableIso preserves epoch and negative mtimes and omits invalid fallbacks on both item kinds', async t => {
  const times = {}
  const { root } = await timedTranscript(t, () => times)
  for (const mtimeMs of [0, -1, ...invalidTimes]) {
    times.mtimeMs = mtimeMs
    const store = cursorStore(root, { includeIde: true })
    await store.refresh()
    const { items } = await store.read(store.rows()[0].session_id)
    assert.deepEqual(items.map(item => item.kind), ['text', 'tool_use', 'text'])
    for (const item of items.slice(0, 2)) {
      if (invalidTimes.includes(mtimeMs)) assert.equal('ts' in item, false)
      else assert.equal(item.ts, new Date(mtimeMs).toISOString())
    }
    assert.equal(items[2].ts, '2023-11-14T22:13:20.000Z')
  }
})

test('scan omits invalid mtimes and keeps revisions safe for invalid clocks', async t => {
  const times = {}
  const { store } = await timedTranscript(t, () => times)
  for (const bad of [...invalidTimes, 1e13]) {
    for (const [mtimeMs, ctimeMs, wantRev] of [[bad, 1, 1000], [1, bad, 1000], [bad, bad, 0]]) {
      Object.assign(times, { mtimeMs, ctimeMs })
      await store.refresh()
      const [row] = store.rows()
      assert.equal(row.rev, wantRev)
      if (invalidTimes.includes(mtimeMs)) assert.equal('updated_at' in row, false)
      else assert.equal(row.updated_at, new Date(mtimeMs).toISOString())
    }
  }
})

test('scan prefers the valid duplicate in either traversal order', async t => {
  const mtimes = []
  const { root, store } = await timedTranscript(t, () => ({ mtimeMs: mtimes.shift() }))
  const other = join(root, 'projects', '456', 'agent-transcripts')
  await mkdir(other, { recursive: true })
  await writeFile(join(other, editor + '.jsonl'), line('user', 'other') + '\n')
  for (const pair of [[1, NaN], [NaN, 1]]) {
    mtimes.push(...pair)
    await store.refresh()
    assert.equal(store.rows()[0].updated_at, '1970-01-01T00:00:00.001Z')
  }
})

test('read rescans when joining an already-in-flight refresh that missed a newly created session', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-stale-scan-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const projects = join(root, 'projects', 'proj', 'agent-transcripts')
  await mkdir(projects, { recursive: true })

  const { readdir } = fs
  let pauseFirstScan
  const firstScanReadProjects = new Promise(resolve => {
    let paused = false
    t.mock.method(fs, 'readdir', async (p, ...args) => {
      const result = await readdir(p, ...args)
      if (!paused && String(p) === projects) {
        paused = true
        resolve()
        await new Promise(done => { pauseFirstScan = done })
      }
      return result
    })
    syncBuiltinESMExports()
  })
  t.after(() => {
    t.mock.restoreAll()
    syncBuiltinESMExports()
  })

  const store = cursorStore(root, { includeIde: true })
  const bgRefresh = store.refresh()
  await firstScanReadProjects

  // Session appears on disk after the in-flight scan already read the directory.
  await writeFile(join(projects, cli + '.jsonl'), line('user', 'just started') + '\n')
  const readPromise = store.read('cursor-cli-' + cli)
  pauseFirstScan()
  await bgRefresh

  const snap = await readPromise
  assert.deepEqual(snap.items.map(i => i.text), ['just started'])
})

test('seeded interleaving: concurrent refresh, session creation, and read never miss a pre-existing session', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-seeded-scan-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const projects = join(root, 'projects', 'proj', 'agent-transcripts')
  await mkdir(projects, { recursive: true })

  const nextRand = s => {
    s.v = (s.v * 1664525 + 1013904223) >>> 0
    return s.v / 0x100000000
  }
  const { readdir } = fs
  const pendingGates = []
  let gateActive = false
  t.mock.method(fs, 'readdir', async (p, ...args) => {
    const result = await readdir(p, ...args)
    if (gateActive && String(p) === projects) {
      await new Promise(resolve => { pendingGates.push(resolve) })
    }
    return result
  })
  syncBuiltinESMExports()
  t.after(() => {
    t.mock.restoreAll()
    syncBuiltinESMExports()
  })

  for (let seed = 0; seed < 12; seed++) {
    const rng = { v: seed + 17 }
    const store = cursorStore(root, { includeIde: true })
    const created = []
    gateActive = true
    const inflight = []
    for (let step = 0; step < 10; step++) {
      const r = nextRand(rng)
      if (r < 0.35) {
        inflight.push(store.refresh())
      } else if (r < 0.70) {
        const suffix = String(seed * 100 + step).padStart(12, '0')
        const id = `33333333-3333-4333-8333-${suffix}`
        await writeFile(join(projects, id + '.jsonl'), line('user', `msg-${seed}-${step}`) + '\n')
        created.push({ key: 'cursor-cli-' + id, text: `msg-${seed}-${step}` })
        // Immediately read the newly written session while scans may be paused mid-flight.
        const readP = store.read('cursor-cli-' + id).then(snap => ({ key: 'cursor-cli-' + id, snap }))
        inflight.push(readP)
      } else if (pendingGates.length > 0) {
        pendingGates.shift()()
      }
      await Promise.resolve()
    }
    // Release any paused scans as follow-up scans are triggered.
    gateActive = false
    while (pendingGates.length > 0) pendingGates.shift()()
    const results = await Promise.all(inflight)
    const snaps = new Map(results.filter(r => r && typeof r === 'object' && 'key' in r).map(r => [r.key, r.snap]))
    for (const item of created) {
      assert.deepEqual(snaps.get(item.key)?.items.map(i => i.text), [item.text], `seed=${seed}: missed ${item.key}`)
    }
    // Missing session still throws not_found without looping.
    await assert.rejects(store.read('cursor-cli-99999999-9999-4999-8999-999999999999'), { code: 'not_found' })
  }
})
