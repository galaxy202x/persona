import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createDeadConversations, cutTurnLeft } from '../lib/dead-conversations.js'

// Seeded, so that a failure names the run that shows it: SEED=<n> runs that one alone.
const seeds = process.env.SEED ? [Number(process.env.SEED)] : Array.from({ length: 150 }, (_, i) => i + 1)
function random(seed) { // mulberry32
  let a = seed * 0x9e3779b1 >>> 0
  return () => {
    a = a + 0x6d2b79f5 >>> 0
    let t = Math.imul(a ^ a >>> 15, a | 1)
    t ^= t + Math.imul(t ^ t >>> 7, t | 61)
    return ((t ^ t >>> 14) >>> 0) / 4294967296
  }
}
const settle = async () => { for (let i = 0; i < 8; i++) await Promise.resolve() }

// A computer on which agy processes start, write to conversations and end in any order, while conversations are taken up and
// let go of and the question what runs fails now and then. What the detector cannot see is known here: who wrote last.
test('a conversation is never called dead while whoever wrote to it last lives, and in the end every dead one is', async (t) => {
  let died = 0, spared = 0
  for (const seed of seeds) {
    const r = random(seed), pick = (list) => list[Math.floor(r() * list.length)]
    t.mock.timers.reset()
    t.mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1_800_000_000_000 })
    let pids = 0, broken = false
    const wrong = []
    const agys = new Map(), all = new Map(), trace = []
    // One in a terminal locks what it opens, and leaves the lock's file there.
    const start = () => { agys.set(++pids, { pid: pids, at: Date.now(), terminal: r() < 0.5 }); return pids }
    const write = (c, by) => Object.assign(c, { terminal: c.terminal || agys.get(by).terminal, steps: c.steps + 1, writtenAt: Date.now(), by })
    start()
    for (const id of ['a', 'b', 'c']) all.set(id, write({ id, waits: r() < 0.5, steps: 0, known: false }, 1))
    const lookSoon = createDeadConversations({
      suspects: () => [...all.values()].filter((c) => !c.known).map(({ id, waits, steps, writtenAt, terminal }) => ({ id, waits, steps, writtenAt, terminal })),
      dead: (s) => {
        if (agys.has(all.get(s.id)?.by)) wrong.push(`${s.id} was called dead at work`)
        all.delete(s.id)
        died++
      },
      processes: async () => {
        if (broken) return undefined
        const byAge = [...agys.values()].sort((x, y) => x.at - y.at), oldest = byAge[0], unplaced = byAge.find((agy) => !agy.terminal)
        await new Promise((ok) => setTimeout(ok, r() * 10_000)) // meanwhile things happen
        return { oldest_agy: oldest ?? null, oldest_unplaced: unplaced ?? null, commands: null }
      },
      lives: (pid) => agys.has(pid) || pid % 7 === 0, // a number may have been given to something else
      log: (line) => wrong.push(line),
    })
    lookSoon()
    for (let step = 0; step < 60; step++) {
      const c = pick([...all.values()]), by = pick([...agys.keys()]), what = r()
      if (what < 0.3 && c && by) trace.push(`${Date.now()} ${by} writes ${write(c, by).id}`)
      else if (what < 0.45) trace.push(`${Date.now()} starts ${start()}`)
      else if (what < 0.65 && by) { agys.delete(by); trace.push(`${Date.now()} ends ${by}`) }
      else if (what < 0.72 && c) c.known = !c.known
      else if (what < 0.78) broken = !broken
      if (r() < 0.3) lookSoon()
      for (let left = pick([1, 2, 5, 16, 36]); left > 0; left--) { t.mock.timers.tick(2500); await settle() }
    }
    // Nothing more happens. What is dead by its times is found soon; what is not stays.
    broken = false
    for (const c of all.values()) c.known = false
    lookSoon()
    for (let i = 0; i < 300; i++) { t.mock.timers.tick(2500); await settle() }
    assert.deepEqual(wrong, [], `seed ${seed}\n${trace.join('\n')}`)
    for (const c of all.values()) {
      const older = [...agys.values()].some((agy) => (c.terminal || !agy.terminal) && agy.at <= c.writtenAt + 5000)
      assert.ok(older, `seed ${seed}: ${c.id} is dead and nobody says so\n${trace.join('\n')}`)
      spared++
    }
  }
  if (seeds.length > 1) assert.ok(died > 50 && spared > 50, `died ${died}, spared ${spared}: the runs show nothing`)
})

test('what a cut turn left is never called gone while it runs, and nobody is warned of what is gone', () => {
  const said = {}
  for (const seed of seeds.flatMap((s) => [s, s + 1000, s + 2000, s + 3000])) {
    const r = random(seed), waited = [], unsure = [], services = [], running = []
    let at = 1_800_000_000_000, runs = false, unsureRuns = false
    for (let i = Math.floor(r() * 6); i >= 0; i--) {
      at += 1000 + r() * 60_000
      const kind = r(), alive = r() < 0.5
      if (kind < 0.35) { services.push(at); if (alive) running.push(at + r() * 100) } // a service has one process
      else if (kind < 0.7) { waited.push(at); if (alive) { running.push(at + r() * 900); runs = true } }
      else { unsure.push(at); if (alive) { running.push(at + r() * 900); unsureRuns = true } }
    }
    running.sort(() => r() - 0.5)
    const left = cutTurnLeft(waited, unsure, services, running), told = cutTurnLeft(waited, unsure, services, undefined)
    const world = JSON.stringify({ seed, waited, unsure, services, running })
    const early = r() * 1000, seen = running.map((start) => start - early) // Linux counts from a boot time in whole seconds
    for (const says of [left, cutTurnLeft(waited, unsure, services, seen)]) {
      if (runs) assert.ok(says === 'running' || says === 'unknown', `${says}: ${early} ${world}`)
      if (unsureRuns) assert.ok(says === 'running' && waited.length || says === 'unknown', `${says}: ${early} ${world}`)
    }
    if (!running.length) assert.equal(left, waited.length ? 'ended' : undefined, world)
    if (!runs && !unsureRuns) assert.notEqual(left, 'running', `a service is not a command: ${world}`)
    assert.equal(told, waited.length || unsure.length ? 'unknown' : undefined, world)
    said[left] = (said[left] ?? 0) + 1
  }
  if (seeds.length > 1) for (const left of ['running', 'unknown', 'ended', 'undefined']) assert.ok(said[left] > 20, `${left}: ${JSON.stringify(said)}`)
})
