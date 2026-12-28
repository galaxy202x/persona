// Assistant execution belongs to one process tree. Ordinary Agents never enter
// this pool. Admission is serialized, including stop, so a pending start or a
// retiring child cannot transiently exceed the configured process limit.
import { RpcError } from '../../runtime-sdk/index.js'

const ATTRIBUTION_EVENTS_MAX = 100

export function createAssistantWorkers({
  create,
  busy,
  retiring,
  limit = 8,
  idleMs = 300_000,
  now = Date.now,
  onAttribution,
}) {
  if (!Number.isInteger(limit) || limit < 1 || limit > 64) throw new Error('assistant worker limit must be an integer between 1 and 64')
  if (!Number.isFinite(idleMs) || idleMs < 1) throw new Error('assistant worker idle timeout must be positive')
  const workers = new Set()
  const sessions = new Map()
  // Bounded attribution ring: the last worker lifecycle events for tests and
  // optional observers. It is not a log system or a durable store.
  const attributionEvents = []
  let workerSeq = 0
  let tail = Promise.resolve()
  let stopped = false
  const serial = (fn) => {
    const next = tail.catch(() => {}).then(fn)
    tail = next.catch(() => {})
    return next
  }
  const available = (worker) => !worker.retiring && worker.leases === 0 && worker.session && !busy(worker.session)
  function attribute(event, worker, extra = {}) {
    const record = {
      event,
      generation: worker.generation,
      session: worker.session?.id ?? null,
      at: now(),
      ...extra,
    }
    attributionEvents.push(record)
    if (attributionEvents.length > ATTRIBUTION_EVENTS_MAX) attributionEvents.shift()
    if (typeof onAttribution === 'function') {
      try {
        onAttribution(record)
      } catch {
        // Attribution must never change admission or retirement behavior.
      }
    }
  }
  async function retire(worker, reason = 'retired') {
    if (worker.retiring) return
    worker.retiring = true
    const idleFor = now() - worker.usedAt
    attribute('worker_exit', worker, { reason, idle_ms: Math.max(0, idleFor) })
    if (worker.session && sessions.get(worker.session.id) === worker) sessions.delete(worker.session.id)
    try {
      await retiring(worker)
    } finally {
      try { await worker.acp?.stop() } finally { workers.delete(worker) }
    }
  }
  async function reserve(seed) {
    if (stopped) throw new RpcError('OpenCode companion is stopping', 'runtime_away')
    if (workers.size >= limit) {
      const oldest = [...workers].filter(available).sort((a, b) => a.usedAt - b.usedAt)[0]
      if (!oldest) throw new RpcError('All assistant execution processes are busy; try again shortly', 'busy')
      await retire(oldest, 'capacity')
      if (stopped) throw new RpcError('OpenCode companion is stopping', 'runtime_away')
    }
    const worker = {
      acp: null,
      session: null,
      leases: 1,
      retiring: false,
      usedAt: now(),
      generation: ++workerSeq,
      startedAt: now(),
    }
    workers.add(worker)
    try { worker.acp = await create(worker, seed) } catch (err) { workers.delete(worker); throw err }
    if (stopped) {
      await retire(worker, 'stopping').catch(() => {})
      throw new RpcError('OpenCode companion is stopping', 'runtime_away')
    }
    return worker
  }
  function bind(worker, session) {
    if (!workers.has(worker) || worker.retiring || worker.session || sessions.has(session.id)) {
      throw new RpcError('Assistant execution already has an owner', 'busy')
    }
    worker.session = session
    sessions.set(session.id, worker)
    session.worker = worker
    attribute('worker_start', worker, { start_type: 'cold_start' })
  }
  return {
    workers,
    sessions,
    attributionEvents,
    reserve: (seed) => serial(() => reserve(seed)),
    bind,
    acquire: (session) => serial(async () => {
      if (stopped) throw new RpcError('OpenCode companion is stopping', 'runtime_away')
      const existing = sessions.get(session.id)
      if (existing && !existing.retiring) {
        existing.leases++
        attribute('worker_reuse', existing, { start_type: 'reuse', leases: existing.leases })
        return existing
      }
      const worker = await reserve(session)
      try { bind(worker, session); return worker } catch (err) { await retire(worker, 'bind_failed'); throw err }
    }),
    release(worker) { worker.leases = Math.max(0, worker.leases - 1); worker.usedAt = now() },
    discard: (worker) => serial(() => retire(worker, 'discard')),
    reap: () => serial(async () => {
      if (stopped) return
      for (const worker of [...workers]) {
        if (stopped) return
        if (available(worker) && now() - worker.usedAt >= idleMs) await retire(worker, 'idle')
      }
    }),
    stop() {
      stopped = true
      return serial(async () => {
        const outcomes = await Promise.allSettled([...workers].map((worker) => retire(worker, 'stopping')))
        const failed = outcomes.find((outcome) => outcome.status === 'rejected')
        if (failed) throw failed.reason
      })
    },
  }
}
