import { existsSync, readFileSync, statSync } from 'node:fs'
import {
  branchItems,
  branchKey,
  entryItems,
  imageOf,
  lastText,
  firstText,
  partialText,
} from '../map.js'
import { light, page, RpcError } from '../../../runtime-sdk/index.js'

export { branchItems, branchKey, entryItems, imageOf, lastText, firstText, partialText }

const RESYNC_DELAY_MS = 40
const VIEW_CACHE_MAX = 256
// path -> { mtimeMs, ctimeMs, ino, size, view }
const viewCache = new Map()

function emptyView() {
  return {
    entries: [],
    branch: [],
    byId: new Map(),
    key: '',
    toSeq: 0,
    items: [],
  }
}

function parseJsonl(text) {
  const entries = []
  for (const line of text.split('\n')) {
    const trimmed = line.trim()
    if (!trimmed) continue
    try {
      const value = JSON.parse(trimmed)
      if (value && typeof value === 'object' && !Array.isArray(value)) entries.push(value)
    } catch {
      // A torn final line or foreign record must not break the view.
    }
  }
  return entries
}

function buildView(raw) {
  const all = parseJsonl(raw)
  // Pi's session header (type: 'session') is not a conversation entry.
  const entries = all.filter((e) => e.type !== 'session' && typeof e.id === 'string')
  const byId = new Map(entries.map((e) => [e.id, e]))

  // On disk reload Pi's _buildIndex lands on the last appended entry. The
  // seen set is the only cycle guard; a legitimate deep chain is not capped.
  let leaf = entries[entries.length - 1]
  const branch = []
  const seen = new Set()
  let current = leaf
  while (current) {
    if (seen.has(current.id)) break
    seen.add(current.id)
    branch.push(current)
    current = current.parentId ? byId.get(current.parentId) : undefined
  }
  branch.reverse()

  const key = branchKey(entries, branch)
  return {
    entries,
    branch,
    byId,
    key,
    toSeq: entries.length,
    items: branchItems(entries, branch),
  }
}

export function readSessionView(nativeSessionFile) {
  if (typeof nativeSessionFile !== 'string' || !nativeSessionFile) return emptyView()
  const cacheKey = nativeSessionFile
  let st
  try {
    st = statSync(nativeSessionFile)
  } catch {
    viewCache.delete(cacheKey)
    return emptyView()
  }
  if (!st.isFile()) {
    viewCache.delete(cacheKey)
    return emptyView()
  }
  const cached = viewCache.get(cacheKey)
  if (
    cached &&
    cached.mtimeMs === st.mtimeMs &&
    cached.ctimeMs === st.ctimeMs &&
    cached.ino === st.ino &&
    cached.size === st.size
  ) {
    // Refresh LRU position.
    viewCache.delete(cacheKey)
    viewCache.set(cacheKey, cached)
    return cached.view
  }
  let raw
  try {
    raw = readFileSync(nativeSessionFile, 'utf8')
  } catch {
    viewCache.delete(cacheKey)
    return emptyView()
  }
  if (!raw.trim()) {
    viewCache.delete(cacheKey)
    return emptyView()
  }

  const view = buildView(raw)
  viewCache.set(cacheKey, {
    mtimeMs: st.mtimeMs,
    ctimeMs: st.ctimeMs,
    ino: st.ino,
    size: st.size,
    view,
  })
  if (viewCache.size > VIEW_CACHE_MAX) {
    const oldest = viewCache.keys().next().value
    viewCache.delete(oldest)
  }
  return view
}

// Test/maintenance seam: drop the on-disk view cache.
export function clearViewCache() {
  viewCache.clear()
}

function historyTag(id, view) {
  return `pi-companion:${id}:${view.key || 'root'}`
}

function splitItemId(itemId) {
  const m = /^([1-9]\d*)#(0|[1-9]\d*)$/.exec(String(itemId ?? ''))
  if (!m) return null
  const seq = Number(m[1])
  const index = Number(m[2])
  if (!Number.isSafeInteger(seq) || !Number.isSafeInteger(index)) return null
  return { seq, index }
}

export function partialFromEvent(event) {
  if (!event || typeof event !== 'object') return ''
  if (typeof event.partial === 'string' && event.partial) return event.partial
  if (event.message) {
    const text = partialText(event.message)
    if (text) return text
  }
  const ame = event.assistantMessageEvent
  if (ame && typeof ame === 'object') {
    if (typeof ame.delta === 'string') return ame.delta
    if (typeof ame.text === 'string') return ame.text
    if (typeof ame.partial === 'string') return ame.partial
  }
  if (typeof event.delta === 'string') return event.delta
  if (typeof event.text === 'string') return event.text
  return ''
}

export function createProjector({ rt, getRt, store, log = () => {} } = {}) {
  const pushed = new Map() // id -> { seq, key }
  const streamBlocks = new Map() // id -> Map<contentIndex, full text>
  const revs = new Map() // id -> monotonic revision
  const activeResyncs = new Map() // id -> { timer: Timeout | null }
  const api = () => (typeof getRt === 'function' ? getRt() : rt)

  function viewOf(id) {
    const row = store?.get?.(id)
    const file = row?.nativeSessionFile || ''
    if (!file) return emptyView()
    // Never project an untrusted/mismatched session file: inspectSessionFile
    // rejects symlinks, escapes, budget overflow and header-id spoofing
    //. A pending (not yet created) file must project as empty
    // even though its prospective path validates: there is nothing on disk to
    // read. Any failure yields an empty view — no raw-file fallback.
    if (typeof store.inspectSessionFile === 'function') {
      let inspected
      try {
        inspected = store.inspectSessionFile(id, file)
      } catch {
        return emptyView()
      }
      if (!inspected || inspected.persisted !== true || !inspected.path) {
        return emptyView()
      }
      return readSessionView(inspected.path)
    }
    // Compatibility for stub stores that only implement resolveSafeSessionFile.
    let safeFile = ''
    try {
      safeFile = store.resolveSafeSessionFile(id, file)
    } catch {
      return emptyView()
    }
    if (!safeFile) return emptyView()
    return readSessionView(safeFile)
  }

  function historyFor(id, view) {
    return historyTag(id, view)
  }

  function bumpRev(id) {
    const next = (revs.get(id) ?? 0) + 1
    revs.set(id, next)
    return next
  }

  function revOf(id) {
    return revs.get(id) ?? 0
  }

  // Anchor the sync baseline at the currently committed on-disk history so
  // startup / watch never re-pushes entries the client already has.
  function prime(id) {
    const view = viewOf(id)
    const prev = pushed.get(id)
    if (!prev) pushed.set(id, { seq: view.toSeq, key: view.key })
    return pushed.get(id)
  }

  async function items(params = {}) {
    const id = params.session_id
    // The node treats even an empty page as a claim on this session. Only a
    // recorded Pi session may answer while its first history file is pending.
    if (!store?.get?.(id)) throw new RpcError('session not found', 'not_found')
    const view = viewOf(id)
    return page(view.items, params, {
      history: historyFor(id, view),
      toSeq: view.toSeq,
    })
  }

  async function item(params = {}) {
    const id = params.session_id
    const split = splitItemId(params.item_id)
    if (!split) throw new RpcError(`invalid item id: ${params.item_id}`, 'bad_request')
    const view = viewOf(id)
    const entry = view.entries[split.seq - 1]
    if (!entry) throw new RpcError(`no item ${params.item_id}`, 'not_found')
    const found = entryItems(entry, split.seq).find((x) => x.id === params.item_id)
    if (!found) throw new RpcError(`no item ${params.item_id}`, 'not_found')
    return found
  }

  async function image(params = {}) {
    const split = splitItemId(params.item_id)
    if (!split) throw new RpcError(`invalid item id: ${params.item_id}`, 'bad_request')
    const view = viewOf(params.session_id)
    const entry = view.entries[split.seq - 1]
    const block = entry ? imageOf(entry, split.index) : undefined
    if (!block) throw new RpcError(`no image ${params.item_id}`, 'not_found')
    return {
      mime: block.mimeType ?? block.mime ?? 'image/png',
      data: block.data ?? '',
    }
  }

  function cursor(id) {
    const view = viewOf(id)
    // A since_seq=0 watch anchors to the cursor returned by runtime.js
    // cursorOf ({to_seq, history}); recording the same baseline here keeps the
    // first post-watch sync incremental instead of re-pushing old history.
    pushed.set(id, { seq: view.toSeq, key: view.key })
    return { to_seq: view.toSeq, history: historyFor(id, view) }
  }

  function clearStreamBlocks(id) {
    streamBlocks.delete(id)
  }

  function clearResyncTimer(id) {
    const entry = activeResyncs.get(id)
    if (entry) {
      if (entry.timer) clearTimeout(entry.timer)
      activeResyncs.delete(id)
    }
  }

  function reset(id) {
    pushed.delete(id)
    streamBlocks.delete(id)
    clearResyncTimer(id)
  }

  function fullTextFromBlocks(id) {
    const blocks = streamBlocks.get(id)
    if (!blocks || blocks.size === 0) return ''
    return [...blocks.keys()]
      .sort((a, b) => a - b)
      .map((index) => blocks.get(index) ?? '')
      .join('')
  }

  async function sync(id, { force = false } = {}) {
    const rtApi = api()
    if (!rtApi?.append) return false
    const view = viewOf(id)
    let prev = pushed.get(id)
    if (!prev) prev = prime(id)
    const sameKey = prev.key === view.key

    let fresh
    let fromSeq
    let resetBranch = false
    if (force || !sameKey) {
      // Branch rewrite (or forced full sync): push the whole current branch and
      // tell the runtime to reset its batch window.
      fresh = view.items
      fromSeq = 0
      resetBranch = true
    } else {
      fresh = view.items.filter((it) => it.seq > prev.seq)
      fromSeq = prev.seq
    }

    if (fresh.length === 0 && sameKey && !force) return false

    try {
      rtApi.append(id, {
        items: fresh.map((it) => light(it)),
        fromSeq,
        toSeq: view.toSeq,
        history: historyFor(id, view),
        reset: resetBranch,
      })
      pushed.set(id, { seq: view.toSeq, key: view.key })
      bumpRev(id)
      return true
    } catch (err) {
      log?.(`projection sync ${id} failed: ${err?.message || err}`)
      return false
    }
  }

  // Pi can emit message_end before its JSONL append hits disk; retry once
  // shortly after when the first sync observed no new entries.
  function scheduleResync(id) {
    const token = { timer: null }
    clearResyncTimer(id)
    activeResyncs.set(id, token)
    void sync(id).then(
      (appended) => {
        if (activeResyncs.get(id) !== token) return
        if (appended) {
          activeResyncs.delete(id)
          return
        }
        const timer = setTimeout(() => {
          if (activeResyncs.get(id) !== token) return
          activeResyncs.delete(id)
          void sync(id)
        }, RESYNC_DELAY_MS)
        if (typeof timer.unref === 'function') timer.unref()
        token.timer = timer
      },
      () => {
        if (activeResyncs.get(id) === token) activeResyncs.delete(id)
      },
    )
  }

  function handleMessageUpdate(id, event) {
    const rtApi = api()
    if (!rtApi?.stream) return
    const ame = event.assistantMessageEvent
    if (ame && typeof ame === 'object' && typeof ame.type === 'string') {
      const rawIndex = Number(ame.contentIndex)
      const index = Number.isSafeInteger(rawIndex) && rawIndex >= 0 ? rawIndex : 0
      let blocks = streamBlocks.get(id)
      if (!blocks) {
        blocks = new Map()
        streamBlocks.set(id, blocks)
      }
      switch (ame.type) {
        case 'text_start':
          blocks.set(index, '')
          return
        case 'text_delta': {
          const delta = typeof ame.delta === 'string' ? ame.delta : ''
          blocks.set(index, (blocks.get(index) ?? '') + delta)
          rtApi.stream(id, fullTextFromBlocks(id))
          return
        }
        case 'text_end': {
          if (typeof ame.content === 'string') blocks.set(index, ame.content)
          rtApi.stream(id, fullTextFromBlocks(id))
          return
        }
        default:
          // thinking_*, toolcall_*, and any other non-body event never streams.
          return
      }
    }
    // Legacy / custom snapshot events carry a complete partial or message.
    const text = partialFromEvent(event)
    if (text) rtApi.stream(id, text)
  }

  function handleEvent(id, event) {
    const rtApi = api()
    if (!event || typeof event.type !== 'string') return
    switch (event.type) {
      case 'message_update': {
        handleMessageUpdate(id, event)
        break
      }
      case 'message_end':
        clearStreamBlocks(id)
        rtApi?.streamEnd?.(id)
        scheduleResync(id)
        break
      case 'tool_execution_end':
        scheduleResync(id)
        break
      case 'agent_settled':
        clearStreamBlocks(id)
        rtApi?.streamEnd?.(id)
        scheduleResync(id)
        break
      case 'compaction_end':
        clearStreamBlocks(id)
        rtApi?.streamEnd?.(id)
        scheduleResync(id)
        break
      default:
        break
    }
  }

  return {
    readSessionView,
    viewOf,
    items,
    item,
    image,
    cursor,
    prime,
    reset,
    clearStreams: clearStreamBlocks,
    sync,
    scheduleResync,
    handleEvent,
    bumpRev,
    revOf,
    lastText: (id) => lastText(viewOf(id).branch),
    firstText: (id) => firstText(viewOf(id).branch),
  }
}
