import { createHash, randomBytes } from 'node:crypto'
import {
  accessSync,
  closeSync,
  constants,
  existsSync,
  fstatSync,
  lstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs'
import { delimiter, dirname, join, resolve } from 'node:path'

const GUARD_PLUGIN = 'persona-media-guard'
const PASS = { decision: 'ask' }
const PNG = '\x89PNG\r\n\x1a\n'
const MAX_READ_BYTES = 64 << 20
const MEDIA_BUDGET_DEFAULTS = { maxImages: 8, maxBytes: 6 << 20 }
const CONV_ID_RE = /^[a-z0-9_-]{8,80}$/i
const BRAIN_UUID_RE = /[/\\]brain[/\\]([\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12})[/\\]/i
const LOCK_STALE_MS = 5_000
const LOCK_WAIT_MS = 150
const SLEEP_BUF = new Int32Array(new SharedArrayBuffer(4))

export function stableNodePath(node, path = process.env.PATH || '', executable = (candidate) => {
  try { accessSync(candidate, constants.X_OK); return statSync(candidate).isFile() } catch { return false }
}) {
  if (!node.includes('/Cellar/')) return node
  // Keep the symlink path: resolving it would pin the hook to a Homebrew version again.
  const candidates = ['/opt/homebrew/bin/node', '/usr/local/bin/node',
    ...path.split(delimiter).filter(Boolean).map((dir) => resolve(dir, 'node'))]
  const stable = candidates.find((candidate) => !candidate.includes('/Cellar/') && executable(candidate))
  if (!stable) throw new Error('no stable Node.js binary found outside Homebrew Cellar')
  return stable
}

const bad = (mime, scan) => ({ ok: false, mime, reason: 'truncated', ...(scan ? { scan } : {}) })
const hasCopy = (p, n) => { try { const s = lstatSync(p); return s.isFile() && s.size === n } catch { return false } }
const at = (b, i, s) => b.subarray(i, i + s.length).toString('latin1') === s
const isImage = (b) => (b[0] === 255 && b[1] === 216 && b[2] === 255) || at(b, 0, PNG) || at(b, 0, 'GIF87a') || at(b, 0, 'GIF89a') || (at(b, 0, 'RIFF') && at(b, 8, 'WEBP'))

function readRange(fd, buf, off, end, read) {
  while (off < end) {
    const n = read(fd, buf, off, end - off, off)
    if (n <= 0) break
    off += n
  }
  return off
}

function inspectImage(buf) {
  if (buf[0] === 255 && buf[1] === 216 && buf[2] === 255) {
    for (let i = 2; i + 4 <= buf.length;) {
      const m = buf[i + 1]
      if (buf[i] !== 255) return { ok: false, mime: 'image/jpeg', reason: 'corrupt' }
      if (m === 255 || m === 1 || (m >= 208 && m <= 215)) { i += m === 255 ? 1 : 2; continue }
      if (m === 217) break
      const end = i + 2 + buf.readUInt16BE(i + 2)
      if (end > buf.length) return bad('image/jpeg')
      if (m === 218) return buf.indexOf(Buffer.from([255, 217]), end) < 0 ? bad('image/jpeg', end < buf.length) : { ok: true, mime: 'image/jpeg' }
      i = end
    }
    return buf.length >= 4 && buf.readUInt16BE(buf.length - 2) === 65497 ? { ok: true, mime: 'image/jpeg' } : bad('image/jpeg')
  }
  if (at(buf, 0, PNG)) {
    for (let i = 8; i + 12 <= buf.length;) {
      const type = buf.subarray(i + 4, i + 8).toString('latin1')
      i += 12 + buf.readUInt32BE(i)
      if (i <= buf.length && type === 'IEND') return { ok: true, mime: 'image/png' }
    }
    return bad('image/png')
  }
  if (at(buf, 0, 'GIF87a') || at(buf, 0, 'GIF89a')) {
    let end = buf.length
    while (end > 0 && buf[end - 1] === 0) end--
    return buf[end - 1] === 59 ? { ok: true, mime: 'image/gif' } : bad('image/gif')
  }
  return at(buf, 0, 'RIFF') && at(buf, 8, 'WEBP')
    ? (8 + buf.readUInt32LE(4) <= buf.length ? { ok: true, mime: 'image/webp' } : bad('image/webp'))
    : { ok: true }
}

function readImageFile(path, read = readSync) {
  const fd = openSync(path, 'r')
  try {
    const st = fstatSync(fd)
    if (!st.isFile() || !st.size) return
    const headLen = Math.min(st.size, 12)
    const head = Buffer.alloc(headLen)
    const headOff = readRange(fd, head, 0, headLen, read)
    if (!isImage(head.subarray(0, headOff))) return
    if (st.size > MAX_READ_BYTES) return { size: st.size, oversized: true }
    if (headOff < headLen || st.size === headLen) return { buf: head.subarray(0, headOff), size: st.size }
    const buf = Buffer.alloc(st.size)
    head.copy(buf, 0, 0, headOff)
    return { buf: buf.subarray(0, readRange(fd, buf, headOff, st.size, read)), size: st.size }
  } finally {
    closeSync(fd)
  }
}

function posInt(value, fallback) {
  const n = Number(value)
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : fallback
}

function fmtBytes(n) {
  return n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MiB` : `${Math.max(1, Math.round(n / 1024))} KiB`
}

function conversationKey(payload, env = process.env) {
  const direct = [payload?.conversationId, payload?.conversation_id, payload?.cascadeId, payload?.sessionId, payload?.session_id]
    .find((v) => typeof v === 'string' && CONV_ID_RE.test(v.trim()))
  if (direct) return direct.trim().toLowerCase()
  const transcript = payload?.transcriptPath || payload?.transcript_path
  const fromPath = typeof transcript === 'string' && BRAIN_UUID_RE.exec(transcript)?.[1]
  if (fromPath) return fromPath.toLowerCase()
  const envId = typeof env?.ANTIGRAVITY_CONVERSATION_ID === 'string' ? env.ANTIGRAVITY_CONVERSATION_ID.trim() : ''
  return CONV_ID_RE.test(envId) ? envId.toLowerCase() : ''
}

function budgetFile(state, convKey) {
  return join(state, `${convKey}.budget`)
}

function withBudgetLock(lockPath, fn) {
  const deadline = Date.now() + LOCK_WAIT_MS
  let fd = -1
  while (fd < 0) {
    try {
      fd = openSync(lockPath, 'wx', 0o600)
    } catch (err) {
      if (err?.code !== 'EEXIST') return fn()
      try {
        if (Date.now() - statSync(lockPath).mtimeMs > LOCK_STALE_MS) { rmSync(lockPath, { force: true }); continue }
      } catch { continue }
      if (Date.now() >= deadline) return fn()
      Atomics.wait(SLEEP_BUF, 0, 0, 5)
    }
  }
  try {
    closeSync(fd)
    return fn()
  } finally {
    rmSync(lockPath, { force: true })
  }
}

function readBudget(file) {
  try {
    const [c, b] = readFileSync(file, 'utf8').trim().split(' ').map(Number)
    if (Number.isFinite(c) && c >= 0 && Number.isFinite(b) && b >= 0) return { count: c, bytes: b }
  } catch {}
  return { count: 0, bytes: 0 }
}

function writeBudget(file, count, bytes) {
  const tmp = `${file}.${process.pid}.${randomBytes(4).toString('hex')}.tmp`
  try {
    writeFileSync(tmp, `${count} ${bytes}\n`, { mode: 0o600 })
    renameSync(tmp, file)
  } finally {
    rmSync(tmp, { force: true })
  }
}

function checkImageBudget(path, size, state, convKey, limits) {
  if (!convKey || typeof state !== 'string' || !state) return PASS
  const { maxImages, maxBytes } = limits
  try {
    mkdirSync(state, { recursive: true, mode: 0o700 })
    const file = budgetFile(state, convKey)
    return withBudgetLock(`${file}.lock`, () => {
      const { count, bytes } = readBudget(file)
      if (count + 1 > maxImages || bytes + size > maxBytes) {
        return {
          decision: 'deny',
          reason: `${path} (${fmtBytes(size)}) would exceed this conversation's image payload budget (${count}/${maxImages} images, ${fmtBytes(bytes)}/${fmtBytes(maxBytes)}). Loading too many large images into one Antigravity conversation causes 10-minute model stream idle timeouts. Do not read more full-resolution images here: inspect them in a short-lived subagent, downscale or combine them into a smaller contact sheet, or start a fresh context.`,
        }
      }
      writeBudget(file, count + 1, bytes + size)
      return PASS
    })
  } catch {
    return PASS
  }
}

function clearMediaBudget(state, conversationId) {
  try {
    if (typeof state !== 'string' || !state || typeof conversationId !== 'string') return
    const key = conversationId.trim().toLowerCase()
    if (!CONV_ID_RE.test(key)) return
    const file = budgetFile(state, key)
    rmSync(file, { force: true })
    rmSync(`${file}.lock`, { force: true })
  } catch {}
}

function decide(payload, state, read = readSync, opts) {
  try {
    const args = payload?.toolCall?.args || {}
    const path = ['Path', 'AbsolutePath', 'path', 'file_path'].map((k) => args[k]).find((v) => typeof v === 'string' && v)
    const img = path && readImageFile(path, read)
    if (!img) return PASS
    const env = opts?.env ?? process.env
    const limits = {
      maxImages: posInt(opts?.maxImages ?? env?.PERSONA_AGY_MEDIA_MAX_IMAGES, MEDIA_BUDGET_DEFAULTS.maxImages),
      maxBytes: posInt(opts?.maxBytes ?? env?.PERSONA_AGY_MEDIA_MAX_BYTES, MEDIA_BUDGET_DEFAULTS.maxBytes),
    }
    const convKey = conversationKey(payload, env)
    if (img.oversized) return checkImageBudget(path, img.size, state, convKey, limits)
    const buf = img.buf
    const found = inspectImage(buf)
    if (found.ok) return found.mime ? checkImageBudget(path, buf.length, state, convKey, limits) : PASS
    let reason = `${path} is a ${found.mime} picture that is ${found.reason === 'truncated' ? 'cut short (truncated)' : 'damaged'}. The model service rejects it, and in this conversation it would fail every later request, so it was not opened. The file is kept unchanged. Tell the user the picture is incomplete and go on without it.`
    if (found.scan && typeof state === 'string' && state) {
      try {
        const copy = join(state, `${createHash('sha256').update(buf).digest('hex').slice(0, 32)}.partial.jpg`)
        const want = buf.length + 2
        if (!hasCopy(copy, want)) {
          try {
            mkdirSync(state, { recursive: true, mode: 0o700 })
            const tmp = `${copy}.${process.pid}.${randomBytes(4).toString('hex')}.tmp`
            try {
              writeFileSync(tmp, Buffer.concat([buf, Buffer.from([255, 217])]), { mode: 0o600 })
              renameSync(tmp, copy)
            } finally {
              rmSync(tmp, { force: true })
            }
          } catch {}
        }
        if (hasCopy(copy, want)) reason += ` The part that arrived is readable as a separate copy: ${copy}`
      } catch {}
    }
    return { decision: 'deny', reason }
  } catch {
    return PASS
  }
}

function installMediaGuard({ agyDir, script, node = process.execPath, platform = process.platform, log = () => {} }) {
  try {
    node = stableNodePath(node)
    const dir = join(dirname(agyDir), 'config', 'plugins', GUARD_PLUGIN)
    const state = join(agyDir, GUARD_PLUGIN)
    const installed = join(dir, 'media-guard.mjs')
    const dependency = join(dir, 'lib', 'media-guard.js')
    const q = (s) => `'${String(s).replace(/'/g, "'\\''")}'`
    const w = (s) => `"${s}"`
    const run = `if [ -r ${q(installed)} ] && [ -r ${q(dependency)} ] && [ -x ${q(node)} ]; then exec ${q(node)} ${q(installed)} --state ${q(state)}; else cat >/dev/null 2>&1; printf '%s\\n' '{"decision":"ask"}'; fi`
    const ask = 'echo {"decision":"ask"}'
    const command = platform === 'win32'
      ? `if exist ${w(node)} (if exist ${w(installed)} (if exist ${w(dependency)} (${w(node)} ${w(installed)} --state ${w(state)}) else (${ask})) else (${ask})) else (${ask})`
      : `/bin/sh -c ${q(run)}`
    const hooks = { PreToolUse: [{ matcher: 'read_file|view_file', hooks: [{ type: 'command', command, timeout: 10 }] }] }
    mkdirSync(dir, { recursive: true, mode: 0o700 })
    mkdirSync(join(dir, 'lib'), { recursive: true, mode: 0o700 })
    const atomic = (file, data) => {
      const tmp = `${file}.${process.pid}.tmp`
      try { writeFileSync(tmp, data, { mode: 0o600 }); renameSync(tmp, file) } finally { rmSync(tmp, { force: true }) }
    }
    const source = readFileSync(script)
    const library = readFileSync(join(dirname(script), 'lib', 'media-guard.js'))
    if (!existsSync(installed) || !readFileSync(installed).equals(source)) atomic(installed, source)
    if (!existsSync(dependency) || !readFileSync(dependency).equals(library)) atomic(dependency, library)
    for (const [name, value] of [['package.json', { type: 'module' }], ['plugin.json', { name: GUARD_PLUGIN }], ['hooks.json', { [GUARD_PLUGIN]: hooks }]]) {
      const file = join(dir, name)
      const text = JSON.stringify(value, null, 2) + '\n'
      if (!existsSync(file) || readFileSync(file, 'utf8') !== text) atomic(file, text)
    }
    return dir
  } catch (err) {
    log(`media guard: ${err.message}`)
    return ''
  }
}

export { clearMediaBudget, decide, GUARD_PLUGIN, inspectImage, installMediaGuard, MEDIA_BUDGET_DEFAULTS }
