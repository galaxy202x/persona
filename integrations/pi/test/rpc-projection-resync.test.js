import { test } from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, renameSync, rmSync, unlinkSync, utimesSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { clearViewCache, createProjector, readSessionView } from '../lib/rpc/projection.js'

function seeded(seed) {
  let state = seed | 0
  return (bound) => {
    state ^= state << 13
    state ^= state >>> 17
    state ^= state << 5
    return (state >>> 0) % bound
  }
}

function makeEntry(id, parentId, text) {
  return JSON.stringify({
    type: 'message',
    id,
    parentId,
    timestamp: '2026-01-01T00:00:00.000Z',
    message: {
      role: 'assistant',
      content: [{ type: 'text', text }],
    },
  })
}

function makeStore(filesById) {
  return {
    get(id) {
      const file = filesById.get(id)
      return file ? { id, nativeSessionFile: file } : undefined
    },
    inspectSessionFile(_id, file) {
      return { persisted: true, path: file }
    },
  }
}

test('reset(id) immediately after scheduleResync(id) cancels the pending resync microtask and timer', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  clearViewCache()
  const dir = mkdtempSync('/tmp/pi-proj-resync-')
  t.after(() => {
    clearViewCache()
    rmSync(dir, { recursive: true, force: true })
  })

  const file = join(dir, 's1.jsonl')
  const line1 = makeEntry('m1', null, 'initial')
  writeFileSync(file, line1 + '\n', 'utf8')

  const appended = []
  const rt = {
    append(id, payload) {
      appended.push({ id, payload })
      return true
    },
    stream() {},
    streamEnd() {},
  }
  let readsAfterReset = 0
  let isReset = false
  const store = {
    get(id) {
      if (isReset) readsAfterReset++
      return id === 's1' ? { id, nativeSessionFile: file } : undefined
    },
    inspectSessionFile(_id, f) {
      return { persisted: true, path: f }
    },
  }
  const projector = createProjector({ rt, store })

  // Prime baseline at m1 so the first sync inside scheduleResync observes no new entries.
  projector.prime('s1')

  // Worker emits message_end right before close() calls projector.reset('s1').
  projector.handleEvent('s1', { type: 'message_end' })
  projector.reset('s1')
  isReset = true

  // Let the async sync() microtask resolve; without fencing, it still arms the 40ms resync timer.
  await Promise.resolve()
  await Promise.resolve()

  // Simulate late disk write before the 40ms timer window elapses.
  writeFileSync(file, line1 + '\n' + makeEntry('m2', 'm1', 'late-flush') + '\n', 'utf8')
  t.mock.timers.tick(100)
  await Promise.resolve()
  await Promise.resolve()

  assert.equal(readsAfterReset, 0, 'zombie resync timer must not read store or re-prime pushed after reset(id)')
  assert.equal(appended.length, 0, 'zombie resync timer must not append after reset(id)')

  // Confirm pushed was not poisoned by a zombie timer: a fresh prime() at m1 followed by m2 delivers m2,
  // whereas an earlier zombie prime at m2 would leave pushed at seq=2 and drop m2.
  isReset = false
  writeFileSync(file, line1 + '\n', 'utf8')
  projector.prime('s1')
  writeFileSync(file, line1 + '\n' + makeEntry('m2', 'm1', 'reopened-msg') + '\n', 'utf8')
  const synced = await projector.sync('s1')
  assert.equal(synced, true, 'fresh session after reset must sync new entries cleanly')
  assert.equal(appended.length, 1)
  assert.equal(appended[0].payload.items.at(-1)?.text, 'reopened-msg')
})

test('readSessionView detects same-mtime same-size inode replacement and evicts deleted/empty files', (t) => {
  clearViewCache()
  const dir = mkdtempSync('/tmp/pi-proj-cache-')
  t.after(() => {
    clearViewCache()
    rmSync(dir, { recursive: true, force: true })
  })

  const file = join(dir, 'session.jsonl')
  const tmpFile = join(dir, 'session.jsonl.tmp')
  const fixedTime = new Date('2026-01-01T12:00:00.000Z')

  const contentA = makeEntry('e1', null, 'AAAA-1111') + '\n'
  const contentB = makeEntry('e1', null, 'BBBB-2222') + '\n'
  assert.equal(Buffer.byteLength(contentA), Buffer.byteLength(contentB))

  writeFileSync(file, contentA, 'utf8')
  utimesSync(file, fixedTime, fixedTime)
  const viewA = readSessionView(file)
  assert.equal(viewA.items[0]?.text, 'AAAA-1111')

  // Atomically replace with a different inode having the exact same size and mtimeMs.
  writeFileSync(tmpFile, contentB, 'utf8')
  utimesSync(tmpFile, fixedTime, fixedTime)
  renameSync(tmpFile, file)
  utimesSync(file, fixedTime, fixedTime)

  const viewB = readSessionView(file)
  assert.equal(viewB.items[0]?.text, 'BBBB-2222', 'readSessionView must not return stale view after inode swap')

  // Delete and recreate with different same-size content and identical mtimeMs.
  unlinkSync(file)
  const viewGone = readSessionView(file)
  assert.equal(viewGone.toSeq, 0)

  const contentC = makeEntry('e1', null, 'CCCC-3333') + '\n'
  assert.equal(Buffer.byteLength(contentC), Buffer.byteLength(contentB))
  writeFileSync(file, contentC, 'utf8')
  utimesSync(file, fixedTime, fixedTime)
  const viewC = readSessionView(file)
  assert.equal(viewC.items[0]?.text, 'CCCC-3333')
})

test('seeded interleaving: scheduleResync/reset/disk-append never fires post-reset appends and delivers active delayed flushes', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  clearViewCache()
  const dir = mkdtempSync('/tmp/pi-proj-seeded-')
  t.after(() => {
    clearViewCache()
    rmSync(dir, { recursive: true, force: true })
  })

  for (let seed = 1; seed <= 40; seed++) {
    clearViewCache()
    const nextInt = seeded(seed * 6151 + 29)
    const file = join(dir, `seed-${seed}.jsonl`)
    let seq = 1
    let lines = [makeEntry('e1', null, 'turn-1')]
    writeFileSync(file, lines.join('\n') + '\n', 'utf8')

    let appendedAfterReset = 0
    let readsAfterReset = 0
    let resetActive = false
    const appended = []
    const rt = {
      append(id, payload) {
        if (resetActive) appendedAfterReset++
        appended.push({ id, toSeq: payload.toSeq })
        return true
      },
      stream() {},
      streamEnd() {},
    }
    const store = {
      get(id) {
        if (resetActive) readsAfterReset++
        return id === 's' ? { id, nativeSessionFile: file } : undefined
      },
      inspectSessionFile(_id, f) {
        return { persisted: true, path: f }
      },
    }
    const projector = createProjector({ rt, store })
    projector.prime('s')

    for (let step = 0; step < 25; step++) {
      const op = nextInt(6)
      if (op === 0) {
        // Trigger resync via lifecycle event.
        resetActive = false
        projector.handleEvent('s', { type: nextInt(2) === 0 ? 'message_end' : 'agent_settled' })
      } else if (op === 1) {
        // Reset session (close/shutdown).
        projector.reset('s')
        resetActive = true
      } else if (op === 2) {
        // Delayed disk write arrives.
        const prev = `e${seq}`
        seq++
        lines.push(makeEntry(`e${seq}`, prev, `turn-${seq}-seed-${seed}`))
        writeFileSync(file, lines.join('\n') + '\n', 'utf8')
      } else if (op === 3) {
        await Promise.resolve()
        await Promise.resolve()
      } else if (op === 4) {
        t.mock.timers.tick(50)
      } else {
        // Re-prime after reset if active again.
        if (resetActive) {
          resetActive = false
          projector.prime('s')
        }
      }
    }

    // Drain any remaining timers under current resetActive state.
    await Promise.resolve()
    await Promise.resolve()
    t.mock.timers.tick(200)
    await Promise.resolve()
    await Promise.resolve()

    assert.equal(
      readsAfterReset,
      0,
      `seed=${seed}: zombie resync timer accessed store ${readsAfterReset} time(s) while session was reset`,
    )
    assert.equal(
      appendedAfterReset,
      0,
      `seed=${seed}: projector appended ${appendedAfterReset} time(s) while session was reset`,
    )

    // Verify a live session still catches delayed disk flushes via scheduleResync.
    projector.reset('s')
    projector.prime('s')
    resetActive = false
    const countBefore = appended.length
    projector.handleEvent('s', { type: 'message_end' })
    await Promise.resolve()
    await Promise.resolve()
    const prev = `e${seq}`
    seq++
    lines.push(makeEntry(`e${seq}`, prev, `delayed-final-${seed}`))
    writeFileSync(file, lines.join('\n') + '\n', 'utf8')
    t.mock.timers.tick(50)
    await Promise.resolve()
    await Promise.resolve()
    assert.equal(appended.length, countBefore + 1, `seed=${seed}: live delayed flush should still append once`)
  }
})
