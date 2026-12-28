import assert from 'node:assert/strict'
import { mkdtempSync, readlinkSync, rmSync, symlinkSync } from 'node:fs'
import { tmpdir, uptime } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { setTimeout as sleep } from 'node:timers/promises'
import { agyProcesses, askSparingly, bootedAt, commandLeft, createDeadConversations, onOwnDisk } from '../lib/dead-conversations.js'

const ID = 'bbbbbbbb-1111-4222-8333-444444444444'
const QUIET = 40, BETWEEN = 25, TIMES = { quietMs: QUIET, betweenMs: BETWEEN, restMs: 40 }

// Conversations, by the time since their last write, looked at for a while. oldest: how long before now the agy started that
// runs longest, by how often it was asked (undefined: that cannot be told, null: none runs); lives: whether it still runs.
async function look({ wrote = { a: 60_000 }, oldest = () => 500, lives = () => true, meanwhile = () => {}, lasts = 12 * BETWEEN }) {
  const began = Date.now(), dead = [], said = []
  const all = new Map(Object.entries(wrote).map(([id, ago]) => [id, { id, waits: false, steps: 7, writtenAt: began - ago }]))
  let asked = 0
  const lookSoon = createDeadConversations({
    suspects: () => [...all.values()].map((s) => ({ ...s })),
    dead: (s) => { dead.push({ id: s.id, after: Date.now() - began }); all.delete(s.id) },
    processes: async () => {
      const ago = oldest(++asked, all)
      if (ago instanceof Error) throw ago
      return ago === undefined ? undefined : { oldest_agy: ago === null ? null : { pid: asked, at: began - ago }, commands: null }
    },
    lives, log: (line) => said.push(line),
  }, TIMES)
  lookSoon()
  setTimeout(meanwhile, 1.5 * BETWEEN, all) // after the first look, before the second
  await sleep(lasts)
  all.clear() // it ends
  return { dead: dead.map((d) => d.id).sort(), after: dead[0]?.after, asked, said }
}

test('a conversation whose writer is gone is dead at the second look, and what runs is asked once for it', async () => {
  const { dead, after, asked } = await look({})
  assert.deepEqual([dead, asked], [['a'], 1])
  assert.ok(after >= 2 * BETWEEN - 2, `after ${after} ms`)
})

for (const [name, conditions, times = 1] of [
  ['an agy from before its last write still runs, which is asked once', { oldest: () => 90_000 }],
  ['an agy started so soon after its last write that a clock may have been off', { oldest: () => 55_500 }],
  ['it cannot be told which agy runs, which is asked again', { oldest: () => undefined }, 2],
  ['it is written to between the looks', { meanwhile: (all) => Object.assign(all.get('a'), { steps: 8, writtenAt: Date.now() }), oldest: (n) => (n === 1 ? 500 : 90_000) }],
  ['it is taken up between the looks', { meanwhile: (all) => all.clear() }],
  ['it was only just written to', { wrote: { a: -60_000 } }, 0],
]) {
  test(`it stays at work when ${name}`, async () => {
    const { dead, asked } = await look(conditions)
    assert.deepEqual(dead, [])
    assert.ok(times === 2 ? asked >= 2 : asked === times, `asked ${asked} times`)
  })
}

// An agy left open in a terminal for days says which conversation it has, by the lock it holds.
for (const [name, terminal, unplaced, dead] of [
  ['one that no terminal ever had is dead beside it', false, null, ['a']],
  ['nor does it matter when an agy that says nothing started later', false, 500, ['a']],
  ['an older agy that says nothing still counts', false, 80_000, []],
  ['one that a terminal had stays at work', true, null, []],
  ['a node program that does not tell them apart leaves it at work', false, undefined, []],
]) {
  test(`an older agy that has another conversation open: ${name}`, async () => {
    const began = Date.now(), found = [], one = { id: 'a', waits: true, steps: 7, writtenAt: began - 60_000, terminal }
    createDeadConversations({
      suspects: () => found.length ? [] : [{ ...one }], dead: (s) => found.push(s.id), lives: () => true, log: assert.fail,
      processes: async () => ({ oldest_agy: { pid: 1, at: began - 90_000 }, commands: null,
        ...unplaced !== undefined && { oldest_unplaced: unplaced && { pid: 2, at: began - unplaced } } }),
    }, TIMES)()
    await sleep(8 * BETWEEN)
    assert.deepEqual(found, dead)
  })
}

test('once the agy that held a verdict up has ended, it is asked again', async () => {
  let runs = true
  const { dead, asked } = await look({ oldest: (n) => (n === 1 ? 90_000 : 500), lives: () => runs, meanwhile: () => { runs = false } })
  assert.deepEqual([dead, asked], [['a'], 2])
})

test('what runs is asked again when the answer is older than the quiet time, whatever waits for its second look', async () => {
  // Others that died become quiet one after the other, so there is always one to be looked at again. h is written to just
  // when the first answer is given, however late that is: by the time it is quiet, that answer says nothing about it.
  const wrote = Object.fromEntries([...'abcdefgh'].map((id, n) => [id, QUIET - n * BETWEEN]))
  const oldest = (n, all) => {
    if (n > 1) return 90_000
    all.get('h').writtenAt = Date.now()
    return null
  }
  const { dead, asked } = await look({ wrote, oldest, lasts: 30 * BETWEEN })
  assert.ok(asked >= 2, `asked ${asked} times`)
  assert.ok(!dead.includes('h'), `${dead}`)
})

test('where it can never be told, it is asked less and less', async () => {
  const answers = [undefined, undefined, { oldest_agy: null, commands: null }], asked = []
  const began = Date.now()
  const processes = askSparingly(async () => { asked.push(Date.now() - began); return answers[asked.length - 1] }, 50)
  assert.deepEqual(await Promise.all([processes(), processes()]), [undefined, undefined])
  assert.equal(asked.length, 1, 'one answer is for all that wait for it')
  while (asked.length < 3 && Date.now() - began < 5000) { await processes(); await sleep(5) }
  assert.ok(asked[1] >= 24 && asked[2] - asked[1] >= 74, `asked after ${asked} ms`)
  await processes()
  assert.equal(asked.length, 4, 'an answer ends the pause')
})

test('it is dead when no agy runs at all', async () => {
  assert.deepEqual((await look({ oldest: () => null })).dead, ['a'])
})

test('a fresh write is waited out first', async () => {
  const { dead, after } = await look({ wrote: { a: 0 }, oldest: () => -9000 })
  assert.deepEqual(dead, ['a'])
  assert.ok(after >= QUIET + BETWEEN - 2, `after ${after} ms`)
})

test('two that died together are both found, and one at work beside them is left alone', async () => {
  assert.deepEqual((await look({ wrote: { a: 60_000, b: 70_000, c: 1000 }, oldest: () => 50_000 })).dead, ['a', 'b'])
})

test('a look that fails is said, and the next one goes on', async () => {
  const { dead, said } = await look({ oldest: (n) => (n === 1 ? new Error('no table') : null) })
  assert.deepEqual([said.length, dead], [1, ['a']])
})

test('a command runs when something runs that started with it, and what else runs leaves it open', () => {
  const at = Date.parse('2026-12-26T10:00:00Z'), hour = 3600_000
  assert.equal(commandLeft([at], [], undefined), 'unknown')
  assert.equal(commandLeft([at], [], []), 'ended')
  assert.equal(commandLeft([at], [], [at + 900]), 'running')
  assert.equal(commandLeft([at - hour, at], [], [at - hour, at + hour]), 'running')
  assert.equal(commandLeft([at], [], [at - hour]), 'unknown', 'something that an earlier turn left running is not this command')
  assert.equal(commandLeft([at], [at - hour], [at - hour]), 'ended', 'nor is a service')
  assert.equal(commandLeft([at], [at - 3000], [at - 2900]), 'ended', 'nor one that started just before it')
  assert.equal(commandLeft([at], [at - 3000], [at - 2900, at + 100]), 'running')
  assert.equal(commandLeft([at], [at - 3000], [at - 2900, at - 2000]), 'running', 'a service is one process')
  assert.equal(commandLeft([at], [at + 100], [at + 150]), 'unknown', 'a service that ended at once must not hide the command that started with it')
  assert.equal(commandLeft([at + 500], [at], [at - 150]), 'unknown', 'nor when the clock of its start counts whole seconds')
  assert.equal(commandLeft([at], [at + 8000], [at + 8050]), 'ended', 'a service that started later says nothing of the command')
  assert.equal(commandLeft([Number.NaN], [], [at]), 'unknown')
  assert.equal(commandLeft([Number.NaN], [at + 3600_000], [at]), 'unknown', 'no service takes what it cannot be told from')
  assert.equal(commandLeft([at], [], [], [at + 900]), 'unknown', 'what started with it may be it, and does not say so')
  assert.equal(commandLeft([Number.NaN, at], [], [], [at + 900]), 'unknown', 'also beside one without a time')
  assert.equal(commandLeft([at], [], [], [at - hour]), 'ended')
})

// The scan itself is Persona's node program (server/internal/node/agentexec/agy/agyprocs).
test('the node program is asked what runs, and nothing is claimed when it does not say', async () => {
  const asked = []
  const answer = (err, text) => (...call) => { asked.push(call.slice(0, 2)); call.at(-1)(err, text) }
  const said = { oldest_agy: { pid: 7, at: 1000 }, oldest_unplaced: { pid: 8, at: 1500 }, commands: { [ID]: [2000, 3000], '': [] } }
  const found = await agyProcesses('/bin/persona-node', '/opt/agy', answer(null, JSON.stringify(said)))
  assert.deepEqual(asked, [['/bin/persona-node', ['node', 'agy-processes', '/opt/agy']]])
  const host = found.oldest_agy.at - 1000 // Linux counts from the host's start
  assert.ok(process.platform === 'linux' ? host > 0 && host < Date.now() - uptime() * 1000 + 2000 : host === 0, `host started at ${host}`)
  assert.deepEqual(found, { oldest_agy: { pid: 7, at: host + 1000 }, oldest_unplaced: { pid: 8, at: host + 1500 }, commands: { [ID]: [host + 2000, host + 3000], '': [] } })
  assert.deepEqual(await agyProcesses('n', 'agy', answer(null, '{"oldest_agy":null,"commands":null}')), { oldest_agy: null, commands: null })
  for (const [err, text] of [[new Error('no such command'), ''], [null, ''], [null, 'usage: …']]) {
    assert.equal(await agyProcesses('n', 'agy', answer(err, text)), undefined, `${err} ${text}`)
  }
})

test('the computer was started before this process', () => {
  const booted = bootedAt()
  assert.ok(booted > 0 && booted < Date.now() - process.uptime() * 1000, `started at ${booted}`)
})

const HOST = 'pid:[4026531836]', CONTAINER = 'pid:[4026549966]'
// Lines of /proc/self/mountinfo, by number: where, what kind, and how many optional fields.
const MOUNTS = ['21 1 252:0 / / rw,relatime - ext4 /dev/vda1 rw', '22 21 0:794 / / rw shared:1 - overlay overlay rw', '23 21 8:17 / /home rw shared:7 master:2 - xfs /dev/sdb1 rw',
  '24 21 0:42 /home /home rw - btrfs /dev/sdc rw', '25 21 0:51 / /home rw shared:9 - zfs tank/home rw', '26 21 0:360 / /home rw shared:3 - nfs4 server:/home rw', '27 21 3151:72 / /home rw - lustre server:/home rw',
  '28 21 252:0 /home/me/agy /home/me/agy rw - ext4 /dev/vda1 rw', '29 21 0:33 / /home rw - fuse.sshfs me@example.com: rw', '30 21 0:9 / / rw - nfs server:/root rw'].join('\n') + '\n'
const DATA = ['/agy', '/agy/brain', '/agy/conversations']
for (const [name, own, on, pids = HOST] of [
  ['a host, on the disk of the system', true, 21],
  ['a host, on another disk', true, 23],
  ['a host, on a volume of btrfs', true, 24],
  ['a host, on a volume of ZFS', true, 25],
  ['a host, on a network disk', false, 26],
  ['a host, on a network disk that has a number like a disk of its own', false, 27],
  ['a host, on another computer through FUSE', false, 29],
  ['a host that started from the network', false, 30],
  ['a host, with only the records on a network disk', false, [21, 26, 21]],
  ['a host, with only the conversations on a network disk', false, [21, 21, 26]],
  ['a container, on its own file system', true, 22, CONTAINER],
  ['a container on a disk, on its own file system', true, 21, CONTAINER],
  ['a container, on a volume, though that is a disk', false, 23, CONTAINER],
  ['a container, on a folder of the disk that it is on itself', false, 28, CONTAINER],
  ['a container, with only the data directory on a volume', false, [26, 22, 22], CONTAINER],
  ['a Linux that does not say whose processes it shows', false, 21, null],
  ['a mount that came after the list was read', false, 99],
  ['a directory that cannot be read', false, [21, 21, null]],
]) {
  test(`whose data it is: ${name}`, () => {
    const known = (value) => { if (value == null) throw new Error('unreadable'); return `${value}` }
    assert.equal(onOwnDisk(DATA, { platform: 'linux', mounts: () => MOUNTS, mount: (path) => known([on].flat().at([on].flat().length > 1 ? DATA.indexOf(path) : 0)), pids: () => known(pids) }), own)
  })
}

test('whose data it is on a Mac, and on a system that is not known', () => {
  const at = { '/': 1, '/private/var': 2, '/Users/me/agy': 2, '/Volumes/other/agy': 3 }
  const system = (platform) => ({ platform, disk: (path) => at[path], pids: () => HOST, mounts: () => MOUNTS, mount: () => '21' })
  assert.equal(onOwnDisk(['/Users/me/agy'], system('darwin')), true, 'the disk with the homes is not the one of "/"')
  assert.equal(onOwnDisk(['/Users/me/agy', '/Volumes/other/agy'], system('darwin')), false)
  assert.equal(onOwnDisk(['/Users/me/agy'], system('win32')), false)
})

test('whose data it is, as this system says: a link is followed', { skip: process.platform === 'win32' }, (t) => {
  const dir = mkdtempSync(join(tmpdir(), 'agy-disk-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  for (const [link, to] of [['here', dir], ['there', '/dev'], ['lost', '/nowhere']]) symlinkSync(to, join(dir, link))
  if (process.platform === 'darwin') assert.equal(onOwnDisk([dir, join(dir, 'here')]), true)
  else if (readlinkSync('/proc/self/ns/pid') !== HOST) assert.equal(onOwnDisk(['/']), true, "a container's own file system")
  assert.equal(onOwnDisk([join(dir, 'here')]), onOwnDisk([dir]))
  assert.equal(onOwnDisk([join(dir, 'there')]), false)
  assert.equal(onOwnDisk([join(dir, 'lost')]), false)
})
