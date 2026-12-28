import { test } from 'node:test'
import assert from 'node:assert/strict'
import { createWorkerPool } from '../lib/rpc/pool.js'

test('pool.stop() immediately fences queued acquires and retires an in-flight create() instead of returning a live worker', async () => {
  let resolveFirst
  let markEntered
  const firstEntered = new Promise((resolve) => {
    markEntered = resolve
  })
  const firstCreate = new Promise((resolve) => {
    resolveFirst = resolve
  })
  const createdSessions = []
  const stoppedWorkers = []
  const retiredWorkers = []

  const pool = createWorkerPool({
    limit: 4,
    idleMs: 10_000,
    busy: () => false,
    reapIntervalMs: false,
    retiring: async (worker) => {
      retiredWorkers.push(worker)
    },
    create: async (_worker, seed) => {
      createdSessions.push(seed.id)
      if (seed.id === 's1') {
        markEntered()
        return firstCreate
      }
      return { id: seed.id, stop: async () => stoppedWorkers.push(seed.id) }
    },
  })

  const firstAcquire = pool.acquire({ id: 's1' })
  const queuedAcquire = pool.acquire({ id: 's2' })

  await firstEntered
  assert.deepEqual(createdSessions, ['s1'])

  const stopPromise = pool.stop()
  const postStopAcquire = pool.acquire({ id: 's3' })

  resolveFirst({
    id: 's1',
    stop: async () => stoppedWorkers.push('s1'),
  })

  await assert.rejects(firstAcquire, (err) => err?.code === 'runtime_away')
  await assert.rejects(queuedAcquire, (err) => err?.code === 'runtime_away')
  await assert.rejects(postStopAcquire, (err) => err?.code === 'runtime_away')
  await stopPromise

  assert.deepEqual(createdSessions, ['s1'], 'queued and post-stop acquires must never spawn new workers after stop()')
  assert.deepEqual(stoppedWorkers, ['s1'], 'the worker created mid-stop must be stopped and retired')
  assert.equal(retiredWorkers.length, 1)
  assert.equal(pool.size, 0)
  assert.equal(pool.sessions.size, 0)
})

test('pool.reserve() racing with pool.stop() stops the newly created worker and rejects with runtime_away', async () => {
  let resolveCreate
  let markEntered
  const entered = new Promise((resolve) => {
    markEntered = resolve
  })
  const created = new Promise((resolve) => {
    resolveCreate = resolve
  })
  const stopped = []

  const pool = createWorkerPool({
    limit: 2,
    idleMs: 10_000,
    busy: () => false,
    reapIntervalMs: false,
    create: async () => {
      markEntered()
      return created
    },
  })

  const reserved = pool.reserve({ id: 'seed-1' })
  await entered
  const stopPromise = pool.stop()
  resolveCreate({ id: 'seed-1', stop: async () => stopped.push('seed-1') })

  await assert.rejects(reserved, (err) => err?.code === 'runtime_away')
  await stopPromise
  assert.deepEqual(stopped, ['seed-1'])
  assert.equal(pool.size, 0)
})
