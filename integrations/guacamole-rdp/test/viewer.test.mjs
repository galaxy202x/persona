import assert from 'node:assert/strict'
import { test } from 'node:test'

let caseId = 0

function createElement(id = '') {
  const listeners = new Map()
  const attrs = new Map()
  const children = []
  return {
    id,
    textContent: '',
    href: '',
    title: '',
    hidden: false,
    tabIndex: 0,
    clientWidth: 1280,
    clientHeight: 720,
    parentNode: null,
    children,
    focused: false,
    removed: false,
    append(child) {
      child.parentNode = this
      children.push(child)
    },
    remove() {
      this.removed = true
      if (this.parentNode) {
        const i = this.parentNode.children.indexOf(this)
        if (i >= 0) this.parentNode.children.splice(i, 1)
        this.parentNode = null
      }
    },
    contains(node) {
      if (node === this) return true
      return children.some((c) => c === node || c.contains?.(node))
    },
    focus() {
      this.focused = true
    },
    setAttribute(k, v) { attrs.set(k, String(v)) },
    removeAttribute(k) { attrs.delete(k) },
    toggleAttribute(k, force) {
      if (force) attrs.set(k, '')
      else attrs.delete(k)
    },
    hasAttribute(k) { return attrs.has(k) },
    addEventListener(type, fn) {
      let list = listeners.get(type)
      if (!list) { list = []; listeners.set(type, list) }
      list.push(fn)
    },
    dispatch(type, event = {}) {
      for (const fn of [...(listeners.get(type) ?? [])]) fn(event)
    },
  }
}

async function mountViewer(t) {
  const keys = ['window', 'document', 'navigator', 'localStorage', 'fetch', 'ResizeObserver']
  const saved = Object.fromEntries(keys.map((k) => [k, Object.getOwnPropertyDescriptor(globalThis, k)]))
  t.after(() => {
    try { els.disconnect.dispatch('click') } catch {}
    for (const [k, desc] of Object.entries(saved)) {
      if (desc === undefined) delete globalThis[k]
      else Object.defineProperty(globalThis, k, desc)
    }
  })

  const els = {
    title: createElement('title'),
    back: createElement('back'),
    desktop: createElement('desktop'),
    status: createElement('status'),
    control: createElement('control'),
    disconnect: createElement('disconnect'),
    reconnect: createElement('reconnect'),
    'keyboard-help': createElement('keyboard-help'),
  }
  const winListeners = new Map()
  const clients = []
  const mice = []
  const keyboards = []

  class FakeState {
    constructor(pos) {
      this.x = pos?.x ?? 0
      this.y = pos?.y ?? 0
      this.left = false
      this.middle = false
      this.right = false
    }
  }
  class FakeMouse {
    constructor(el) {
      this.el = el
      this.handlers = new Map()
      mice.push(this)
    }
    on(type, fn) { this.handlers.set(type, fn) }
    onEach(types, fn) { for (const t of types) this.handlers.set(t, fn) }
    emit(type, event) { this.handlers.get(type)?.(event) }
  }
  FakeMouse.State = FakeState
  FakeMouse.Touchscreen = class FakeTouchscreen extends FakeMouse {}

  class FakeKeyboard {
    constructor() {
      this.pressed = [0xffe1, 0x0061] // Shift + 'a' held down
      this.onkeydown = null
      this.onkeyup = null
      keyboards.push(this)
    }
    reset() {
      for (const keysym of this.pressed) this.onkeyup?.(keysym)
      this.pressed = []
    }
  }

  class FakeTunnel {
    constructor(url) {
      this.url = url
      this.disconnected = false
      this.onerror = null
      this.onstatechange = null
    }
    disconnect() { this.disconnected = true }
  }
  FakeTunnel.State = { CLOSED: 2 }

  class FakeClient {
    constructor(tunnel) {
      this.tunnel = tunnel
      this.keyEvents = []
      this.mouseStates = []
      this.disconnected = false
      this.onerror = null
      this.onstatechange = null
      this.display = {
        view: createElement('guac-view'),
        width: 1280,
        height: 720,
        cursorShown: false,
        onresize: null,
        getElement() { return this.view },
        getWidth() { return this.width },
        getHeight() { return this.height },
        scale() {},
        showCursor(v) { this.cursorShown = v },
      }
      clients.push(this)
    }
    getDisplay() { return this.display }
    connect() {}
    sendSize() {}
    sendKeyEvent(pressed, keysym) {
      if (this.disconnected) throw new Error('sendKeyEvent after disconnect')
      this.keyEvents.push({ pressed, keysym })
    }
    sendMouseState(state) {
      if (this.disconnected) throw new Error('sendMouseState after disconnect')
      this.mouseStates.push(state)
    }
    disconnect() { this.disconnected = true }
  }
  FakeClient.State = { WAITING: 2, CONNECTED: 3, DISCONNECTED: 5 }

  let fetchCalls = 0
  globalThis.fetch = async () => {
    fetchCalls++
    return { ok: true, status: 200, json: async () => ({ grant: `grant-${fetchCalls}` }) }
  }
  globalThis.localStorage = { getItem: (k) => (k === 'persona.token' ? 'tok-123' : null) }
  Object.defineProperty(globalThis, 'navigator', { configurable: true, value: { language: 'en-US' } })
  globalThis.ResizeObserver = class { observe() {} }
  globalThis.document = {
    documentElement: { lang: '' },
    title: '',
    activeElement: null,
    getElementById: (id) => els[id],
  }
  globalThis.window = {
    location: { href: 'https://persona.example/api/rdp-viewer/?machine=box-1' },
    devicePixelRatio: 1,
    Guacamole: { WebSocketTunnel: FakeTunnel, Client: FakeClient, Mouse: FakeMouse, Keyboard: FakeKeyboard, Tunnel: FakeTunnel },
    addEventListener(type, fn) {
      let list = winListeners.get(type)
      if (!list) { list = []; winListeners.set(type, list) }
      list.push(fn)
    },
    dispatch(type, event = {}) {
      for (const fn of [...(winListeners.get(type) ?? [])]) fn(event)
    },
  }

  await import(`../viewer/viewer.js?case=${++caseId}`)
  await new Promise((r) => setTimeout(r, 0))
  return {
    els, clients, mice, keyboards,
    getFetchCalls: () => fetchCalls,
    window: globalThis.window,
  }
}

test('disconnect releases held keyboard keys and mouse buttons before tearing down the client', async (t) => {
  const { els, clients, mice } = await mountViewer(t)
  assert.equal(clients.length, 1)
  const client = clients[0]
  client.onstatechange(3) // CONNECTED
  assert.equal(els.control.hidden, false)

  // Take control and press a mouse button down.
  els.control.dispatch('click')
  mice[0].emit('mousedown', { type: 'mousedown', state: { x: 120, y: 240, left: true } })
  assert.equal(client.mouseStates.length, 1)

  // Disconnect while keys (Shift + 'a') and mouse button are held down.
  els.disconnect.dispatch('click')
  assert.equal(client.disconnected, true)

  // Both held keys must have received key-up (pressed === 0) before disconnect!
  assert.deepEqual(
    client.keyEvents,
    [{ pressed: 0, keysym: 0xffe1 }, { pressed: 0, keysym: 0x0061 }],
    'end() must send key-up events for held keys before clearing session and disconnecting',
  )
  // Pointer must also have been released (all buttons false) before disconnect!
  assert.equal(client.mouseStates.length, 2, 'end() must release held pointer buttons before disconnecting')
  assert.equal(client.mouseStates[1].left, false)
  assert.equal(client.mouseStates[1].x, 120)
  assert.equal(client.mouseStates[1].y, 240)

  // A late mouseout on the old view must not touch the disconnected client.
  assert.doesNotThrow(() => mice[0].emit('mouseout'))
  assert.equal(client.mouseStates.length, 2)
})

test('pageshow resets resumeAfterHistory so subsequent persisted pageshow does not reconnect after explicit disconnect', async (t) => {
  const { els, clients, window: win, getFetchCalls } = await mountViewer(t)
  assert.equal(clients.length, 1)
  assert.equal(getFetchCalls(), 1)
  clients[0].onstatechange(3) // CONNECTED

  // Navigate away while connected -> pagehide ends session and marks resumeAfterHistory.
  win.dispatch('pagehide')
  assert.equal(clients[0].disconnected, true)

  // Return via bfcache -> pageshow reconnects once and resets resumeAfterHistory.
  win.dispatch('pageshow', { persisted: true })
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(getFetchCalls(), 2)
  assert.equal(clients.length, 2)
  clients[1].onstatechange(3)

  // User explicitly disconnects, then a persisted pageshow occurs without an active session.
  els.disconnect.dispatch('click')
  assert.equal(clients[1].disconnected, true)
  win.dispatch('pageshow', { persisted: true })
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(getFetchCalls(), 2, 'must not auto-reconnect after resumeAfterHistory was already consumed')
})
