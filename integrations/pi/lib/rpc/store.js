// Default import rather than named bindings: the header reader must go through
// the mutable fs exports object so tests can prove no whole-file read happens.
import fs from 'node:fs'
import { randomUUID } from 'node:crypto'
import { join, isAbsolute, relative, resolve, dirname, basename, sep, parse } from 'node:path'
import { RpcError } from '../../../runtime-sdk/index.js'

export const SESSION_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/

export function isValidSessionId(id) {
  return typeof id === 'string' && SESSION_ID_RE.test(id)
}

export function assertValidSessionId(id) {
  if (!isValidSessionId(id)) {
    throw new RpcError('invalid session_id', 'bad_request')
  }
  return id
}

function withinRealDir(dir, target) {
  const rel = relative(dir, target)
  if (rel === '') return true
  return rel !== '..' && !rel.startsWith(`..${sep}`) && !isAbsolute(rel)
}

// Pi computes the native JSONL path during RPC handshake but only creates the
// file on the first append. Accept that prospective path only when its parent
// is a plain directory inside sessions/<id>/ (or, when the parent does not
// exist yet, the canonicalized existing ancestor plus missing suffix stays
// inside that id directory without crossing any symlink inside sessionsRoot);
// once the file exists the full lstat/header validation applies on later
// resolves. Returns the canonical prospective path, or '' for a non-absolute
// value that can never be a managed session file. Throws RpcError bad_request
// on any symlink, traversal, or stat failure other than ENOENT.
function resolvePendingSessionFile(id, file, sessionsRoot) {
  if (!isAbsolute(file)) return ''
  const resolved = resolve(file)
  const base = basename(resolved)
  if (!base || base === '.' || base === '..') {
    throw new RpcError('invalid session file path', 'bad_request')
  }
  let realSessionsRoot
  try {
    realSessionsRoot = fs.realpathSync(sessionsRoot)
  } catch (err) {
    throw new RpcError(`invalid session file path: ${err?.message || err}`, 'bad_request')
  }
  const idDir = join(realSessionsRoot, id)

  let cursor = dirname(resolved)
  const missingSegments = []
  let cursorLst
  while (true) {
    try {
      cursorLst = fs.lstatSync(cursor)
      break
    } catch (err) {
      if (err?.code === 'ENOENT') {
        const up = dirname(cursor)
        if (up === cursor) {
          throw new RpcError('session file escapes the session directory', 'bad_request')
        }
        missingSegments.unshift(basename(cursor))
        cursor = up
        continue
      }
      throw new RpcError(`invalid session file: ${err?.message || err}`, 'bad_request')
    }
  }

  let realCursor
  try {
    realCursor = fs.realpathSync(cursor)
  } catch (err) {
    throw new RpcError(`invalid session file path: ${err?.message || err}`, 'bad_request')
  }

  if (cursorLst.isSymbolicLink()) {
    let realCursorParent = ''
    try {
      realCursorParent = fs.realpathSync(dirname(cursor))
    } catch {
      realCursorParent = ''
    }
    if (realCursorParent && withinRealDir(realSessionsRoot, realCursorParent)) {
      throw new RpcError('invalid session file: session directory is not a real directory', 'bad_request')
    }
    let targetStat
    try {
      targetStat = fs.statSync(cursor)
    } catch (err) {
      throw new RpcError(`invalid session file: ${err?.message || err}`, 'bad_request')
    }
    if (!targetStat.isDirectory()) {
      throw new RpcError('invalid session file: session directory is not a real directory', 'bad_request')
    }
  } else if (!cursorLst.isDirectory()) {
    throw new RpcError('invalid session file: session directory is not a real directory', 'bad_request')
  }

  if (withinRealDir(realSessionsRoot, realCursor) && realCursor !== realSessionsRoot) {
    let walk = cursor
    while (true) {
      let walkLst
      try {
        walkLst = fs.lstatSync(walk)
      } catch (err) {
        throw new RpcError(`invalid session file: ${err?.message || err}`, 'bad_request')
      }
      let walkReal
      try {
        walkReal = fs.realpathSync(walk)
      } catch (err) {
        throw new RpcError(`invalid session file path: ${err?.message || err}`, 'bad_request')
      }
      if (walkReal === realSessionsRoot) break
      if (walkLst.isSymbolicLink() || !walkLst.isDirectory()) {
        throw new RpcError('invalid session file: session directory is not a real directory', 'bad_request')
      }
      const up = dirname(walk)
      if (up === walk) break
      walk = up
    }
  }

  const canonicalParent = join(realCursor, ...missingSegments)
  const canonicalFile = join(canonicalParent, base)
  if (!withinRealDir(idDir, canonicalParent) || !withinRealDir(idDir, canonicalFile)) {
    throw new RpcError('session file escapes the session directory', 'bad_request')
  }
  return canonicalFile
}

// structured bounded header scan. Reads only the first
// non-empty line of a (possibly very large) Pi JSONL file: each syscall reads
// at most 64 KiB and total buffered bytes never exceed 256 KiB. The whole file
// is never read synchronously, so a 10k+ entry deep chain cannot stall startup.
//
// The result distinguishes real EOF from a budget stop. When the budget is
// exhausted without a complete non-empty first line, one extra byte is probed:
// any remaining byte means a header may hide just past the window (e.g. 260 KiB
// of blank padding followed by a forged header), so the scan fails closed with
// 'session file header scan exceeded budget'. A real EOF with no non-empty
// line is only legal for a zero-byte file; a non-empty whitespace-only file is
// an invalid session header.
export function scanFirstNonEmptyLineBounded(file, {
  chunkBytes = 64 * 1024,
  maxScanBytes = 256 * 1024,
} = {}) {
  let fd
  try {
    fd = fs.openSync(file, 'r')
  } catch (err) {
    if (err?.code === 'ENOENT') {
      return { exists: false, line: '', empty: false, truncated: false, eof: true, size: 0, scanned: 0 }
    }
    throw err
  }
  let scanned = 0
  let buffer = ''
  let cursor = 0
  let hitEof = false
  let line = ''
  const decoder = new TextDecoder('utf-8')
  try {
    const buf = Buffer.alloc(chunkBytes)
    while (scanned < maxScanBytes) {
      const wanted = Math.min(chunkBytes, maxScanBytes - scanned)
      const n = fs.readSync(fd, buf, 0, wanted, null)
      if (n === 0) {
        hitEof = true
        break
      }
      scanned += n
      buffer += decoder.decode(buf.subarray(0, n), { stream: true })
      let newlineAt = buffer.indexOf('\n', cursor)
      while (newlineAt >= 0) {
        const candidate = buffer.slice(cursor, newlineAt).trim()
        cursor = newlineAt + 1
        if (candidate) {
          line = candidate
          break
        }
        newlineAt = buffer.indexOf('\n', cursor)
      }
      if (line) break
    }

    if (line) {
      return { exists: true, line, empty: false, truncated: false, eof: false, scanned }
    }

    if (!hitEof && scanned >= maxScanBytes) {
      // Budget exhausted before a complete non-empty first line. Probe one
      // byte: more data means the header (or more blank padding) lies beyond
      // the scan window and the file must not be treated as empty.
      const probe = Buffer.alloc(1)
      const probeN = fs.readSync(fd, probe, 0, 1, null)
      if (probeN > 0) {
        throw new RpcError('session file header scan exceeded budget', 'bad_request')
      }
      hitEof = true
    }

    if (hitEof) {
      const tail = buffer.slice(cursor).trim()
      if (tail) {
        return { exists: true, line: tail, empty: false, truncated: false, eof: true, scanned }
      }
      let size = 0
      try {
        size = fs.fstatSync(fd).size
      } catch {
        size = 0
      }
      if (size === 0) {
        return { exists: true, line: '', empty: true, truncated: false, eof: true, size: 0, scanned }
      }
      throw new RpcError('invalid session jsonl header', 'bad_request')
    }

    throw new RpcError('session file header scan exceeded budget', 'bad_request')
  } finally {
    try { fs.closeSync(fd) } catch { /* already closed */ }
  }
}

// Backward-compatible string return of the structured scanner. Success yields
// the first non-empty line ('' for a zero-byte file); budget exhaustion and
// non-empty whitespace-only files still throw RpcError bad_request.
export function readFirstNonEmptyLineBounded(file, options = {}) {
  return scanFirstNonEmptyLineBounded(file, options).line
}

function validateSessionHeaderLine(id, firstLine) {
  if (!firstLine) return
  let header
  try {
    header = JSON.parse(firstLine)
  } catch {
    throw new RpcError('invalid session jsonl header', 'bad_request')
  }
  if (!header || typeof header !== 'object' || Array.isArray(header)) {
    throw new RpcError('invalid session jsonl header', 'bad_request')
  }
  // Strict Pi session header (mirrors pi session-manager.js): the first record
  // must be type 'session' bound to exactly this session id.
  if (header.type !== 'session' || typeof header.id !== 'string' || header.id === '') {
    throw new RpcError('invalid session jsonl header', 'bad_request')
  }
  if (header.id !== id) {
    throw new RpcError('session file header id mismatch', 'bad_request')
  }
}

// Classify a native session file into the states:
//   none      — no path supplied;
//   pending   — path is a prospective, not-yet-created file inside sessions/<id>/
//               (persisted:false; Pi must be launched with --session-id <id>);
//   empty     — an existing ZERO-byte regular file (persisted:false). Real Pi
//               1.6.0 would call parameterless newSession() and mint a random
//               UUID while rewriting the empty --session file, so the caller must
//               use --session-id <id> instead of --session <this path>;
//   persisted — existing regular file with a valid bound header
//               (persisted:true; launch with the validated realpath via --session);
//   error     — every other lstat/stat/header failure throws RpcError bad_request.
// The returned path is the validated canonical realpath for existing files and
// the normalized prospective path for pending files.
export function inspectSessionFile(id, file, sessionsRoot) {
  assertValidSessionId(id)
  if (typeof file !== 'string' || !file) {
    return { kind: 'none', path: '', persisted: false }
  }
  let lst
  try {
    lst = fs.lstatSync(file)
  } catch (err) {
    if (err?.code === 'ENOENT') {
      const resolved = resolvePendingSessionFile(id, file, sessionsRoot)
      if (!resolved) {
        return { kind: 'none', path: '', persisted: false }
      }
      return { kind: 'pending', path: resolved, persisted: false }
    }
    // EACCES/ELOOP/ENOTDIR/... must never degrade to an empty path: that would
    // let the caller spawn Pi against an unvalidated location.
    throw new RpcError(`invalid session file: ${err?.message || err}`, 'bad_request')
  }
  if (lst.isSymbolicLink() || !lst.isFile()) {
    throw new RpcError('invalid session file: symlinks are not allowed', 'bad_request')
  }
  let realFile
  let realSessionsRoot
  try {
    realFile = fs.realpathSync(file)
    realSessionsRoot = fs.realpathSync(sessionsRoot)
  } catch (err) {
    throw new RpcError(`invalid session file path: ${err?.message || err}`, 'bad_request')
  }
  const idDir = join(realSessionsRoot, id)
  if (!withinRealDir(idDir, realFile)) {
    throw new RpcError('session file escapes the session directory', 'bad_request')
  }
  let scan
  try {
    // Scan the canonical realpath (not the raw input) so a replaced/aliased
    // path cannot be scanned through a different inode than the one validated.
    scan = scanFirstNonEmptyLineBounded(realFile)
  } catch (err) {
    if (err instanceof RpcError) throw err
    throw new RpcError('invalid session jsonl header', 'bad_request')
  }
  // A zero-byte file has no header yet but is NOT safe to pass via --session:
  // Pi 1.6.0 treats an empty existing --session file as unusable and mints a
  // random UUID while overwriting it. Classify it as non-persisted so the
  // driver launches with --session-id <id> (and projection stays empty).
  if (!scan.line && scan.empty === true) {
    return { kind: 'empty', path: realFile, persisted: false }
  }
  validateSessionHeaderLine(id, scan.line)
  if (!scan.line && !scan.empty) {
    throw new RpcError('invalid session jsonl header', 'bad_request')
  }
  return { kind: 'persisted', path: realFile, persisted: true }
}

// Validate a persisted native JSONL path and its session header binding.
// Compatibility wrapper: persisted/empty return the canonical realpath and
// pending the normalized prospective path; no path ('') only when none was
// supplied / the value was a non-absolute managed path. Every illegal state
// throws RpcError bad_request.
export function resolveSafeSessionFileInternal(id, file, sessionsRoot) {
  const inspected = inspectSessionFile(id, file, sessionsRoot)
  if (
    inspected.kind === 'persisted'
    || inspected.kind === 'pending'
    || inspected.kind === 'empty'
  ) {
    return inspected.path
  }
  return ''
}

// fail-closed pre-spawn scan of sessions/<id>/ for a fresh
// --session-id launch. Pi's SessionManager.findById() rediscovers every
// *.jsonl under the session directory, so a rejected/oversized/unreadable/
// symlinked file left there would be adopted even when the durable binding
// was cleared. ENOENT of the directory means there is nothing to discover.
// Returns true when the directory is absent or contains only zero-byte files
// (which Pi skips). Throws RpcError bad_request on any illegal entry or on a
// valid persisted history that contradicts an empty-session creation.
export function assertSessionDirCleanForCreate(id, sessionsRoot) {
  assertValidSessionId(id)
  const dir = join(sessionsRoot, id)
  let lst
  try {
    lst = fs.lstatSync(dir)
  } catch (err) {
    if (err?.code === 'ENOENT') return true
    throw new RpcError(`invalid session directory: ${err?.message || err}`, 'bad_request')
  }
  if (lst.isSymbolicLink() || !lst.isDirectory()) {
    throw new RpcError('invalid session directory: not a real directory', 'bad_request')
  }
  let names = []
  try {
    names = fs.readdirSync(dir)
  } catch (err) {
    throw new RpcError(`invalid session directory: ${err?.message || err}`, 'bad_request')
  }
  for (const name of names) {
    if (!name.endsWith('.jsonl')) continue
    const inspected = inspectSessionFile(id, join(dir, name), sessionsRoot)
    if (inspected.kind === 'persisted') {
      throw new RpcError('unexpected persisted session file in session directory', 'bad_request')
    }
    if (inspected.kind !== 'empty') {
      // 'pending'/'none' cannot occur for an existing directory entry; fail
      // closed rather than let Pi rediscover an unclassified file.
      throw new RpcError('invalid session file in session directory', 'bad_request')
    }
  }
  return true
}

export const SESSION_FIELDS = [
  'id',
  'cwd',
  'title',
  'model',
  'effort',
  'permissionMode',
  'assistant',
  'isolated',
  'readonly',
  'enforceReadonly',
  'policy',
  'context',
  'memoryDir',
  'memoryInstructions',
  'closed',
  'nativeSessionDir',
  'nativeSessionFile',
  'createdAt',
  'updatedAt',
  'compactionState',
]

const COMPACTION_STATES = new Set(['idle', 'running', 'done', 'failed'])

function nowIso() {
  return new Date().toISOString()
}

function defaultRecord(id) {
  const ts = nowIso()
  return {
    id,
    cwd: '',
    title: '',
    model: '',
    effort: '',
    permissionMode: 'default',
    assistant: false,
    isolated: false,
    readonly: false,
    enforceReadonly: false,
    policy: '',
    context: null,
    memoryDir: '',
    memoryInstructions: '',
    closed: false,
    busy: false,
    nativeSessionDir: '',
    nativeSessionFile: '',
    createdAt: ts,
    updatedAt: ts,
    compactionState: 'idle',
  }
}

// Create a private directory only after lstat-checking every existing path
// component. A symlink anywhere on the target path is rejected rather than
// followed, so an attacker who can pre-create a link cannot redirect the store
// or agent directory writes outside dataDir.
export function ensureSafeDir(dir) {
  const target = resolve(dir)
  const root = parse(target).root
  const parts = target.slice(root.length).split(sep).filter(Boolean)
  let current = root
  for (const part of parts) {
    current = join(current, part)
    let st
    try {
      st = fs.lstatSync(current)
    } catch (err) {
      if (err?.code !== 'ENOENT') throw err
      continue
    }
    if (st.isSymbolicLink()) {
      throw new RpcError('symlink path rejected', 'bad_request')
    }
  }
  fs.mkdirSync(target, { recursive: true, mode: 0o700 })
  let created
  try {
    created = fs.lstatSync(target)
  } catch {
    return
  }
  if (created.isSymbolicLink()) {
    throw new RpcError('symlink path rejected', 'bad_request')
  }
  try {
    fs.chmodSync(target, 0o700)
  } catch {
    // best effort on filesystems that ignore chmod
  }
}

function ensureDir(path) {
  return ensureSafeDir(path)
}

function readJsonArray(file) {
  if (!fs.existsSync(file)) return []
  const raw = fs.readFileSync(file, 'utf8')
  if (!raw.trim()) return []
  const parsed = JSON.parse(raw)
  if (Array.isArray(parsed)) return parsed
  if (parsed && Array.isArray(parsed.sessions)) return parsed.sessions
  throw new Error(`invalid session store: ${file}`)
}

function backfillNativeFile(row, sessionsRoot) {
  if (typeof row.nativeSessionFile === 'string' && row.nativeSessionFile) {
    return
  }
  const dir = join(sessionsRoot, row.id)
  if (!fs.existsSync(dir)) return
  let names = []
  try {
    names = fs.readdirSync(dir)
  } catch {
    return
  }
  const jsonl = names.filter((name) => {
    if (!name.endsWith('.jsonl')) return false
    try {
      // lstat (not stat): a symlink must never be adopted as a native session file.
      const st = fs.lstatSync(join(dir, name))
      return st.isFile()
    } catch {
      return false
    }
  })
  if (jsonl.length === 1) {
    row.nativeSessionFile = join(dir, jsonl[0])
    if (!row.nativeSessionDir) row.nativeSessionDir = dir
  }
}

export function createSessionStore({ dataDir } = {}) {
  if (typeof dataDir !== 'string' || !dataDir) {
    throw new Error('createSessionStore: dataDir is required')
  }
  ensureDir(dataDir)
  const sessionsDir = join(dataDir, 'sessions')
  ensureDir(sessionsDir)
  const file = join(dataDir, 'sessions.json')

  let rows = []
  try {
    rows = readJsonArray(file)
  } catch (err) {
    if (err?.code === 'ENOENT') rows = []
    else throw err
  }
  if (!Array.isArray(rows)) rows = []

  const byId = new Map()
  for (const raw of rows) {
    // Discard malformed/forged index entries instead of letting them poison
    // recovery or directory lookups.
    if (!raw || !isValidSessionId(raw.id)) continue
    const row = { ...defaultRecord(raw.id), ...raw }
    row.busy = false
    // A restart means no compaction is in flight; stale running state is recovered to idle.
    if (row.compactionState === 'running' || !COMPACTION_STATES.has(row.compactionState)) {
      row.compactionState = 'idle'
    }
    backfillNativeFile(row, sessionsDir)
    // a persisted path that is now a symlink, escapes the id
    // directory, is unreadable (EACCES/ELOOP), exceeds the bounded scan budget,
    // or carries a mismatched/bad header must be quarantined — NEVER silently
    // cleared. The original binding stays on the row and in sessions.json plus
    // a nativeSessionFileError marker; every later spawn re-inspects and can
    // recover the real history once the file is repaired.
    if (typeof row.nativeSessionFile === 'string' && row.nativeSessionFile) {
      try {
        const inspected = inspectSessionFile(row.id, row.nativeSessionFile, sessionsDir)
        row.nativeSessionFile = inspected.path
        delete row.nativeSessionFileError
      } catch (err) {
        row.nativeSessionFileError = err?.message || 'invalid session file'
      }
    } else {
      delete row.nativeSessionFileError
    }
    byId.set(row.id, row)
  }

  // publish through a temp file + atomic rename. The caller supplies
  // the exact snapshot to serialize (candidate rows included) so the in-memory
  // index is never mutated before the durable commit succeeds. Any write or
  // rename failure removes the half-written temp file and propagates; the
  // previous sessions.json stays intact.
  function persist(snapshotRows = [...byId.values()]) {
    const tmp = join(dataDir, `.sessions.json.tmp-${process.pid}-${randomUUID()}`)
    const payload = JSON.stringify(snapshotRows, null, 2) + '\n'
    try {
      fs.writeFileSync(tmp, payload, { mode: 0o600, flag: 'wx' })
      try {
        fs.chmodSync(tmp, 0o600)
      } catch {}
      fs.renameSync(tmp, file)
    } catch (err) {
      try {
        fs.unlinkSync(tmp)
      } catch {
        // The temp file may not exist (write failed before creation); the
        // original error is what callers must observe.
      }
      throw err
    }
    try {
      fs.chmodSync(file, 0o600)
    } catch {}
  }

  // Recovery may have backfilled paths; persist once so a restart is clean.
  persist()

  return {
    dataDir,
    file,
    sessionsDir,

    sessionDir(id) {
      assertValidSessionId(id)
      const dir = join(sessionsDir, id)
      ensureDir(dir)
      return dir
    },

    // Validate a persisted native JSONL path before Pi is launched with it.
    // Returns the realpath of the file; throws RpcError bad_request on any
    // symlink, traversal outside sessions/<id>/, malformed header, or header
    // id mismatch.
    resolveSafeSessionFile(id, file) {
      return resolveSafeSessionFileInternal(id, file, sessionsDir)
    },

    // classify the native file into none/pending/persisted and
    // return the validated canonical path. Throws RpcError bad_request for
    // EACCES/ELOOP/ENOTDIR, symlinks, escapes, budget overflow, or a bad
    // header — callers must fail the request before spawning Pi.
    inspectSessionFile(id, file) {
      return inspectSessionFile(id, file, sessionsDir)
    },

    // fail closed before a --session-id empty launch when the
    // id directory already contains an illegal or persisted *.jsonl that Pi's
    // findById could rediscover.
    assertSessionDirCleanForCreate(id) {
      return assertSessionDirCleanForCreate(id, sessionsDir)
    },

    list() {
      return [...byId.values()]
    },

    get(id) {
      return byId.get(id) ?? null
    },

    has(id) {
      return byId.has(id)
    },

    create(fields = {}) {
      const id = typeof fields.id === 'string' && fields.id ? fields.id : randomUUID()
      assertValidSessionId(id)
      if (byId.has(id)) return this.update(id, fields)
      // build the candidate and durably commit it FIRST. Only after the
      // temp write + rename succeed does the id enter the in-memory index, so a
      // failed commit leaves byId without the id.
      const candidate = { ...defaultRecord(id), ...fields, id }
      candidate.createdAt = candidate.createdAt || nowIso()
      candidate.updatedAt = nowIso()
      persist([...byId.values(), candidate])
      byId.set(id, candidate)
      return candidate
    },

    update(id, patch = {}) {
      const row = byId.get(id)
      if (!row) throw new Error(`session not found: ${id}`)
      // apply the patch to a shallow copy and commit that snapshot
      // before touching the live row reference. A failed persist leaves the
      // original row (and every reference handed out via get/list) untouched.
      const candidate = { ...row }
      for (const key of Object.keys(patch)) {
        if (key === 'id' || key === 'createdAt') continue
        if (patch[key] === undefined) delete candidate[key]
        else candidate[key] = patch[key]
      }
      candidate.updatedAt = nowIso()
      const snapshot = [...byId.values()].map((r) => (r === row ? candidate : r))
      persist(snapshot)
      // Commit succeeded: write the same changes back onto the original object
      // so existing row references retain their identity semantics.
      for (const key of Object.keys(patch)) {
        if (key === 'id' || key === 'createdAt') continue
        if (patch[key] === undefined) delete row[key]
        else row[key] = patch[key]
      }
      row.updatedAt = candidate.updatedAt
      return row
    },

    setBusy(id, busy) {
      const row = byId.get(id)
      if (!row) return null
      // copy-on-write like update(); the live row flips only after the
      // durable commit succeeds.
      const candidate = { ...row, busy: Boolean(busy), updatedAt: nowIso() }
      const snapshot = [...byId.values()].map((r) => (r === row ? candidate : r))
      persist(snapshot)
      row.busy = candidate.busy
      row.updatedAt = candidate.updatedAt
      return row
    },

    persist,
  }
}
