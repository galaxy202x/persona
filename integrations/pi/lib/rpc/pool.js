// Worker admission pool. Admission is serialized through a single Promise
// tail so a pending start or a retiring child can never transiently exceed
// the configured process limit.

const MIN_REAP_INTERVAL_MS = 10
const MAX_REAP_INTERVAL_MS = 30_000
const DEFAULT_REAP_INTERVAL_MS = 30_000

function busyError(message) {
  const error = new Error(message)
  error.code = 'busy'
  return error
}

function stoppingError() {
  const error = new Error('worker pool is stopping')
  error.code = 'runtime_away'
  return error
}

export function createWorkerPool({
  create,
  busy,
  retiring,
  limit = 8,
  idleMs = 300_000,
  now = Date.now,
  reapIntervalMs,
} = {}) {
  if (!Number.isInteger(limit) || limit < 1 || limit > 64) {
    throw new Error('worker limit must be an integer between 1 and 64')
  }
  if (!Number.isFinite(idleMs) || idleMs < 1) {
    throw new Error('worker idle timeout must be a positive number')
  }
  if (typeof create !== 'function') {
    throw new Error('create worker factory is required')
  }
  if (typeof busy !== 'function') {
    throw new Error('busy predicate is required')
  }

  const retireHook = typeof retiring === 'function' ? retiring : async () => {}

  const workers = new Set()
  const sessions = new Map()
  let tail = Promise.resolve()
  let stopped = false

  const serial = (fn) => {
    const next = tail.catch(() => {}).then(fn)
    tail = next.catch(() => {})
    return next
  }

  const available = (worker) =>
    !worker.retiring && worker.leases === 0 && worker.session && !busy(worker.session)

  async function retire(worker) {
    if (worker.retiring) return
    worker.retiring = true
    if (worker.session && sessions.get(worker.session.id) === worker) {
      sessions.delete(worker.session.id)
    }
    try {
      await retireHook(worker)
    } finally {
      try {
        await worker.acp?.stop?.()
      } finally {
        workers.delete(worker)
      }
    }
  }

  async function reserve(seed) {
    if (stopped) throw stoppingError()
    if (workers.size >= limit) {
      const oldest = [...workers].filter(available).sort((a, b) => a.usedAt - b.usedAt)[0]
      if (!oldest) {
        throw busyError('All assistant execution processes are busy; try again shortly')
      }
      await retire(oldest)
      if (stopped) throw stoppingError()
    }
    const worker = { acp: null, session: null, leases: 1, retiring: false, usedAt: now() }
    workers.add(worker)
    try {
      worker.acp = await create(worker, seed)
    } catch (err) {
      workers.delete(worker)
      throw err
    }
    if (stopped) {
      await retire(worker).catch(() => {})
      throw stoppingError()
    }
    return worker
  }

  function bind(worker, session) {
    if (!workers.has(worker) || worker.retiring || worker.session || sessions.has(session.id)) {
      throw busyError('Assistant execution already has an owner')
    }
    worker.session = session
    sessions.set(session.id, worker)
    session.worker = worker
  }

  async function acquire(session) {
    if (stopped) throw stoppingError()
    const existing = sessions.get(session.id)
    if (existing && !existing.retiring) {
      existing.leases += 1
      existing.usedAt = now()
      return existing
    }
    const worker = await reserve(session)
    try {
      bind(worker, session)
      return worker
    } catch (err) {
      await retire(worker)
      throw err
    }
  }

  function release(worker) {
    // Synchronous accounting so callers can observe the new lease count
    // immediately; the returned thenable also participates in the tail.
    if (!worker) return serial(() => {})
    worker.leases = Math.max(0, worker.leases - 1)
    worker.usedAt = now()
    return serial(() => {})
  }

  async function reap() {
    if (stopped) return
    for (const worker of [...workers]) {
      if (stopped) return
      if (available(worker) && now() - worker.usedAt >= idleMs) {
        await retire(worker)
      }
    }
  }

  async function stop() {
    stopped = true
    clearReaper()
    const outcomes = await Promise.allSettled([...workers].map((worker) => retire(worker)))
    const failed = outcomes.find((outcome) => outcome.status === 'rejected')
    if (failed) throw failed.reason
  }

  let reaperTimer = null
  let resolvedReapInterval = null
  if (reapIntervalMs !== false && reapIntervalMs !== 0) {
    const configured = Number.isFinite(reapIntervalMs) ? reapIntervalMs : DEFAULT_REAP_INTERVAL_MS
    resolvedReapInterval = Math.min(MAX_REAP_INTERVAL_MS, Math.max(MIN_REAP_INTERVAL_MS, Math.floor(configured)))
    reaperTimer = setInterval(() => {
      // Route reaping through the same serial tail as acquire/discard so a
      // retiring worker is fully removed before a limit=1 re-acquire runs;
      // otherwise reserve() can see the retiring slot and spuriously report busy.
      serial(() => reap()).catch(() => {})
    }, resolvedReapInterval)
    if (typeof reaperTimer.unref === 'function') reaperTimer.unref()
  }

  function clearReaper() {
    if (reaperTimer) {
      clearInterval(reaperTimer)
      reaperTimer = null
    }
  }

  return {
    workers,
    sessions,
    get size() {
      return workers.size
    },
    get reapIntervalMs() {
      return resolvedReapInterval
    },
    reserve: (seed) => serial(() => reserve(seed)),
    bind,
    acquire: (session) => serial(() => acquire(session)),
    release,
    discard: (worker) => serial(() => retire(worker)),
    reap: () => serial(() => reap()),
    stop: () => {
      stopped = true
      clearReaper()
      return serial(() => stop())
    },
  }
}

export default createWorkerPool
