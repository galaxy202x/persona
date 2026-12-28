import { createHash } from 'node:crypto'
import { constants } from 'node:fs'
import { lstat, open, readdir } from 'node:fs/promises'
import { homedir } from 'node:os'
import { dirname, isAbsolute, join } from 'node:path'
import { isDeepStrictEqual } from 'node:util'
import { RpcError, appToolName, clipInput, page, snippet } from '../runtime-sdk/index.js'

const uuid = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/i
const idPrefix = 'cursor-cli-'

export function cursorSessionId(nativeId) {
  return typeof nativeId === 'string' && uuid.test(nativeId) ? idPrefix + nativeId : undefined
}

export function nativeCursorSessionId(sessionId) {
  if (typeof sessionId !== 'string' || !sessionId.startsWith(idPrefix)) return undefined
  const nativeId = sessionId.slice(idPrefix.length)
  return uuid.test(nativeId) ? nativeId : undefined
}
const maxTranscriptBytes = 16 * 1024 * 1024
const titleBytes = 32 * 1024

async function entries(path) {
  try {
    if (!(await lstat(path)).isDirectory()) return []
    return await readdir(path, { withFileTypes: true })
  } catch (err) {
    if (err.code === 'ENOENT' || err.code === 'ENOTDIR') return []
    throw err
  }
}

async function directories(path) {
  return (await entries(path)).filter(entry => entry.isDirectory()).map(entry => entry.name)
}

async function regularFile(path) {
  try {
    const stats = await lstat(path)
    return stats.isFile() ? stats : null
  } catch (err) {
    if (err.code === 'ENOENT' || err.code === 'ENOTDIR') return null
    throw err
  }
}

async function openFile(path) {
  try {
    return await open(path, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0) | (constants.O_NONBLOCK ?? 0))
  } catch (err) {
    if (['ENOENT', 'ENOTDIR', 'ELOOP'].includes(err.code)) return null
    throw err
  }
}

async function metadata(path) {
  const size = (await regularFile(path))?.size
  if (!size || size > 8192) return null
  const file = await openFile(path)
  if (!file) return null
  try {
    const buffer = Buffer.alloc(size)
    const { bytesRead } = await file.read(buffer, 0, size, 0)
    return JSON.parse(buffer.subarray(0, bytesRead).toString('utf8'))
  } catch (error) {
    if (error instanceof SyntaxError) return null // Cursor may be replacing this file.
    throw error
  } finally {
    await file.close()
  }
}

// Invalid or incomplete records can occur while Cursor is writing.
function parseLine(line) {
  try {
    return JSON.parse(line)
  } catch (error) {
    if (error instanceof SyntaxError) return null
    throw error
  }
}

function textParts(record) {
  const content = record?.message?.content
  if (!Array.isArray(content)) return []
  return content.filter(part => part?.type === 'text' && typeof part.text === 'string' && part.text.trim())
}

function isoTime(value) {
  const ms = typeof value === 'string' ? Date.parse(value)
    : typeof value === 'number' ? (value < 1e11 ? value * 1000 : value) : NaN
  return ms > 0 ? validIsoMs(ms) : undefined
}

function validIsoMs(ms) {
  if (!Number.isFinite(ms)) return
  const time = new Date(ms)
  if (Number.isFinite(time.getTime())) return time.toISOString()
}

// Fall back to the persisted mtime, never the read clock.
function stableIso(candidates, fallbackMs) {
  for (const value of candidates) {
    const iso = isoTime(value)
    if (iso) return iso
  }
  return isoTime(fallbackMs) ?? validIsoMs(fallbackMs)
}

// Cursor adds a timestamp and a user_query envelope to interactive prompts.
// Keep those transport details out of the visible message and its title.
export function cursorPrompt(text) {
  const wrapped = /^\s*(?:<timestamp>([^<\r\n]+)<\/timestamp>\s*)?<user_query>(?:\r?\n)?([\s\S]*?)(?:\r?\n)?<\/user_query>\s*$/u.exec(text)
  if (!wrapped) return { text }
  const [, stamp, body] = wrapped
  const zone = stamp && /^(.*?) \(UTC(?:([+-])(\d{1,2})(?::(\d{2}))?)?\)$/u.exec(stamp)
  if (!zone) return { text: body, ts: isoTime(stamp) }
  const [, date, sign = '+', hours = '0', minutes = '00'] = zone
  const ts = Number(hours) < 24 && Number(minutes) < 60
    ? isoTime(`${date} GMT${sign}${hours.padStart(2, '0')}${minutes}`) : undefined
  return { text: body, ts }
}

async function transcriptTitle(path) {
  const file = await openFile(path)
  if (!file) return null
  try {
    const buffer = Buffer.alloc(titleBytes)
    const { bytesRead } = await file.read(buffer, 0, buffer.length, 0)
    let text = buffer.subarray(0, bytesRead).toString('utf8')
    text = text.slice(0, text.lastIndexOf('\n') + 1)
    for (const line of text.split('\n')) {
      const record = parseLine(line)
      if (record?.role !== 'user') continue
      for (const part of textParts(record)) {
        const title = snippet(cursorPrompt(part.text).text)
        if (title) return title
      }
    }
  } finally {
    await file.close()
  }
  return 'Cursor CLI'
}

function revision(stat) {
  return [stat.dev, stat.ino, stat.size, stat.mtimeMs, stat.ctimeMs].join(':')
}

function hash(bytes) {
  return createHash('sha256').update(bytes).digest('hex')
}

async function snapshot(entry, previous, { includeTools = false } = {}) {
  const file = await openFile(entry.path)
  if (!file) throw new RpcError('Cursor CLI transcript not found', 'not_found')
  try {
    const stat = await file.stat()
    if (!stat.isFile() || stat.size > maxTranscriptBytes) {
      throw new RpcError('Cursor CLI transcript exceeds the supported read size', 'transcript_too_large')
    }
    const buffer = Buffer.alloc(stat.size)
    let n = 0
    while (n < buffer.length) {
      const { bytesRead } = await file.read(buffer, n, buffer.length - n, n)
      if (bytesRead === 0) break
      n += bytesRead
    }
    const bytes = buffer.subarray(0, buffer.subarray(0, n).lastIndexOf(10) + 1)
    const samePrefix = previous && bytes.length >= previous.length &&
      hash(bytes.subarray(0, previous.length)) === previous.digest
    const content = samePrefix ? bytes.subarray(previous.length) : bytes
    const items = samePrefix ? [...previous.items] : []
    let toSeq = samePrefix ? previous.toSeq : 0
    const lines = content.toString('utf8').split('\n')
    lines.pop() // A newline commits a record. Do not show a partial write.
    const fileMs = stat.mtimeMs
    for (const line of lines) {
      const record = parseLine(line)
      toSeq++
      if (record?.role !== 'user' && record?.role !== 'assistant') continue
      const contentParts = Array.isArray(record?.message?.content) ? record.message.content : []
      let partIndex = 0
      function item(envelope) {
        const ts = stableIso(
          [record.timestamp, record.ts, envelope, record.created_at, record.createdAt, record.createdAtMs],
          fileMs,
        )
        return { id: `${toSeq}#${partIndex++}`, seq: toSeq, role: record.role, ...(ts ? { ts } : {}) }
      }
      for (const part of contentParts) {
        if (part?.type === 'text' && typeof part.text === 'string' && part.text.trim()) {
          const prompt = record.role === 'user' ? cursorPrompt(part.text) : { text: part.text }
          if (record.role === 'user' && !prompt.text.trim()) continue
          items.push({ ...item(prompt.ts), kind: 'text', text: prompt.text })
        } else if (includeTools && record.role === 'assistant' && part?.type === 'tool_use' && typeof part.name === 'string') {
          const input = part.input && typeof part.input === 'object' && !Array.isArray(part.input)
            ? clipInput(part.input) : undefined
          items.push({
            ...item(),
            kind: 'tool_use',
            ...(typeof part.id === 'string' && part.id ? { tool_use_id: part.id } : {}),
            tool_name: appToolName(part.name),
            ...(input && { tool_input: input }),
          })
        }
      }
    }
    const digest = hash(bytes)
    const first = bytes.subarray(0, bytes.indexOf(10) + 1)
    // Inode plus the first record identifies a generation after a restart.
    // Within this process the prefix comparison also catches in-place rewrites.
    // A new projection generation makes cached pages reload the normalized prompts and timestamps
    // (v3: every item now keeps a stable fallback ts instead of omitting it; v4: empty <user_query> wrappers omitted;
    // v5: tool_use uses proto.Item wire fields; v6: includeIde with empty <user_query> wrappers omitted).
    const gen = includeTools ? 'prompt-v6' : 'prompt-v4'
    const identity = hash(Buffer.from(`${gen}:${entry.id}:${stat.dev}:${stat.ino}:${hash(first)}`))
    const history = samePrefix ? previous.history
      : `cursor-${identity.slice(0, 24)}${previous ? `-${digest.slice(0, 12)}` : ''}`
    return { rev: revision(stat), history, toSeq, items, length: bytes.length, digest }
  } finally {
    await file.close()
  }
}

function slugVariants(name) {
  const base = name.replace(/[/. _]/g, '-')
  return name.startsWith('.') ? [base, name.slice(1).replace(/[/. _]/g, '-')] : [base]
}

async function resolveProjectCwd(slug) {
  if (!slug || /^\d+$/.test(slug)) return ''
  let budget = 256
  async function walk(cur, rest) {
    if (!rest) return cur === '/' ? '' : cur
    if (--budget < 0) return ''
    let list
    try {
      list = await entries(cur)
    } catch (err) {
      if (err.code === 'EACCES' || err.code === 'EPERM') return ''
      throw err
    }
    const candidates = []
    for (const entry of list) {
      if (!entry.isDirectory()) continue
      let bestLen = 0
      for (const encoded of slugVariants(entry.name)) {
        if ((rest === encoded || rest.startsWith(encoded + '-')) && encoded.length > bestLen) {
          bestLen = encoded.length
        }
      }
      if (bestLen > 0) candidates.push({ name: entry.name, len: bestLen })
    }
    candidates.sort((a, b) => b.len - a.len)
    for (const { name, len } of candidates) {
      const nextRest = rest.length === len ? '' : rest.slice(len + 1)
      const found = await walk(join(cur, name), nextRest)
      if (found) return found
    }
    return ''
  }
  return walk('/', slug)
}

async function transcriptCwd(path) {
  const file = await openFile(path)
  if (!file) return ''
  try {
    const buffer = Buffer.alloc(64 * 1024)
    const { bytesRead } = await file.read(buffer, 0, buffer.length, 0)
    const text = buffer.subarray(0, bytesRead).toString('utf8')
    const seen = new Set()
    async function resolve(cand, allowFile = false) {
      const k = allowFile + cand
      if (seen.has(k)) return
      seen.add(k)
      try {
        if ((await lstat(cand)).isDirectory()) return cand
        if (allowFile) return dirname(cand)
      } catch {}
    }
    for (const [, hint] of text.matchAll(/Workspace Path:\s*(\/[^\r\n"'<>\\]+)/g)) {
      const full = hint.trimEnd()
      const cwd = await resolve(full) || await resolve(full.split(/\s/, 1)[0])
      if (cwd) return cwd
    }
    for (const [, path] of text.matchAll(/"(?:working_directory|path|file_path|target_file|target_directory)"\s*:\s*"(\/[^"]+)"/g)) {
      const cwd = await resolve(path, true)
      if (cwd) return cwd
    }
  } finally {
    await file.close()
  }
  return ''
}

export function cursorStore(root, { includeIde = false } = {}) {
  let catalog = new Map()
  let pending
  let scanSeq = 0
  let pendingSeq = 0
  const cache = new Map()
  const projectCwdCache = new Map()

  async function projectCwd(project) {
    if (!projectCwdCache.has(project)) {
      projectCwdCache.set(project, await resolveProjectCwd(project))
    }
    return projectCwdCache.get(project)
  }

  async function scan() {
    const cli = new Map()
    const chats = join(root, 'chats')
    for (const workspace of await directories(chats)) {
      const folder = join(chats, workspace)
      for (const id of await directories(folder)) {
        if (!uuid.test(id)) continue
        const dir = join(folder, id)
        if (!await regularFile(join(dir, 'store.db'))) continue
        const meta = await metadata(join(dir, 'meta.json'))
        if (meta?.hasConversation !== true || typeof meta.cwd !== 'string' || !isAbsolute(meta.cwd)) continue
        cli.set(id, meta)
      }
    }

    const next = new Map()
    const projects = join(root, 'projects')
    const consider = async (id, path, project) => {
      if (!uuid.test(id)) return
      const meta = cli.get(id)
      if (!meta && !includeIde) return
      const stats = await regularFile(path)
      if (!stats || stats.size > maxTranscriptBytes) return
      const key = idPrefix + id
      const { mtimeMs, ctimeMs } = stats
      const updated_at = validIsoMs(mtimeMs)
      const modified = updated_at ? mtimeMs : -Infinity
      if (next.get(key)?.modified >= modified) return
      const cwd = meta ? meta.cwd : (await projectCwd(project) || await transcriptCwd(path) || homedir())
      const previous = catalog.get(key)
      const title = previous?.path === path && previous.fileRev === revision(stats)
        ? previous.title : await transcriptTitle(path)
      if (title === null) return
      const started_at = validIsoMs(meta?.createdAtMs)
      const revs = [mtimeMs, ctimeMs].map(ms => validIsoMs(ms) ? Math.round(ms * 1000) : NaN).filter(Number.isSafeInteger)
      const row = {
        session_id: key, agent: 'cursor', cwd, title, status: meta ? 'unknown' : 'idle',
        ...(updated_at && { updated_at }),
        ...(started_at && { started_at }),
        rev: revs.length ? Math.max(...revs) : 0,
      }
      if (!meta) {
        row.capabilities = { read: true, send: false }
        row.read_only_reason = 'cursor_ide_read_only'
      }
      next.set(key, { id, path, title, modified, fileRev: revision(stats), row })
    }
    for (const project of await directories(projects)) {
      const folder = join(projects, project, 'agent-transcripts')
      for (const entry of await entries(folder)) {
        if (entry.isDirectory() && (includeIde || cli.has(entry.name))) {
          await consider(entry.name, join(folder, entry.name, entry.name + '.jsonl'), project)
        } else if (entry.isFile() && entry.name.endsWith('.jsonl')) {
          await consider(entry.name.slice(0, -6), join(folder, entry.name), project)
        }
      }
    }
    const changed = next.size !== catalog.size ||
      [...next].some(([key, v]) => {
        const prev = catalog.get(key)
        return v.path !== prev?.path || v.fileRev !== prev?.fileRev || !isDeepStrictEqual(v.row, prev?.row)
      })
    catalog = next
    return changed
  }

  function refresh() {
    if (!pending) {
      const seq = ++scanSeq
      pendingSeq = seq
      pending = scan().finally(() => {
        if (pendingSeq === seq) pending = undefined
      })
    }
    return pending
  }

  async function read(id) {
    let entry = catalog.get(id)
    if (!entry) {
      // A scan that was already running when read() began may have traversed the
      // directory before this session appeared on disk. Wait for it, and if the
      // session is still missing, wait for one fresh scan started after read().
      const targetSeq = scanSeq + 1
      while (!entry) {
        if (pending && pendingSeq < targetSeq) {
          await pending
          entry = catalog.get(id)
          continue
        }
        await refresh()
        entry = catalog.get(id)
        break
      }
    }
    if (!entry) throw new RpcError('Cursor CLI session not found', 'not_found')
    const stats = await regularFile(entry.path)
    if (!stats) {
      cache.delete(id)
      throw new RpcError('Cursor CLI transcript not found', 'not_found')
    }
    if (stats.size > maxTranscriptBytes) {
      throw new RpcError('Cursor CLI transcript exceeds the supported read size', 'transcript_too_large')
    }
    const last = cache.get(id)
    if (last?.rev === revision(stats)) return last
    const value = await snapshot(entry, last, { includeTools: includeIde })
    cache.delete(id)
    cache.set(id, value)
    while (cache.size > 12) cache.delete(cache.keys().next().value)
    return value
  }

  return {
    refresh,
    rows: () => [...catalog.values()].map(entry => entry.row),
    read,
    async items(params) {
      const result = await read(params.session_id)
      return page(result.items, params, result)
    },
  }
}
