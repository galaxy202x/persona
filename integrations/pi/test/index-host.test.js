import assert from 'node:assert/strict'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'

const typeboxStubUrl = new URL('./typebox-stub.js', import.meta.url).href
const indexUrl = new URL('../index.js', import.meta.url).href

let createPiHostImpl = () => {
  throw new Error('createPiHostImpl not configured')
}
let createCalls = 0

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === '@earendil-works/pi-coding-agent') {
      return { shortCircuit: true, url: 'data:text/javascript,export const SessionManager = {};' }
    }
    if (specifier === 'typebox') {
      return { shortCircuit: true, url: typeboxStubUrl }
    }
    if (specifier === './lib/pi.js' && context.parentURL?.startsWith(indexUrl)) {
      return {
        shortCircuit: true,
        url: `data:text/javascript,export function createPiHost(...args) { return globalThis.__testCreatePiHost(...args); } export const herdrPaneOf = () => undefined; export const piWebOf = () => undefined;`,
      }
    }
    return nextResolve(specifier, context)
  },
})

globalThis.__testCreatePiHost = (...args) => {
  createCalls++
  return createPiHostImpl(...args)
}

function clearPiGlobals() {
  for (const key of ['__personaPi', '__personaPiHost', '__personaPiAskUser', '__jarvisPi', '__jarvisPiHost', '__jarvisPiAskUser']) {
    delete globalThis[key]
  }
}

function setupConfig(t, cfg) {
  const dir = mkdtempSync(join(tmpdir(), 'persona-pi-index-'))
  writeFileSync(join(dir, 'persona.json'), JSON.stringify({ providers: false, ...cfg }))
  const prev = process.env.PI_CODING_AGENT_DIR
  process.env.PI_CODING_AGENT_DIR = dir
  t.after(() => {
    if (prev === undefined) delete process.env.PI_CODING_AGENT_DIR
    else process.env.PI_CODING_AGENT_DIR = prev
    clearPiGlobals()
    rmSync(dir, { recursive: true, force: true })
  })
}

test('failed createPiHost during version reload does not leave old stopped host bound to new hash', async (t) => {
  clearPiGlobals()
  setupConfig(t, { askUser: true })
  createCalls = 0

  let oldStopped = 0
  let oldRegistered = 0
  const oldHost = {
    stop() { oldStopped++ },
    register() { oldRegistered++ },
  }
  globalThis.__personaPi = { hash: 'old-version-hash', host: oldHost }

  let newRegistered = 0
  const newHost = {
    stop() {},
    register() { newRegistered++ },
  }
  let attempt = 0
  createPiHostImpl = () => {
    if (++attempt === 1) throw new Error('transient createPiHost failure')
    return newHost
  }

  const { default: persona } = await import(`${indexUrl}?case=create-throw`)
  const fakePi = {}

  await assert.rejects(() => persona(fakePi), /transient createPiHost failure/)
  assert.equal(oldStopped, 1)
  assert.equal(oldRegistered, 0)

  // Next registration must NOT treat the old stopped host as the current version's host.
  await persona(fakePi)
  assert.equal(oldRegistered, 0, 'old stopped host must not be resurrected after failed reload')
  assert.equal(newRegistered, 1, 'fresh host must be constructed and registered on retry')
  assert.equal(createCalls, 2)
})

test('throwing stop() on superseded host does not abort replacement host creation', async (t) => {
  clearPiGlobals()
  setupConfig(t, { askUser: false })
  createCalls = 0

  let oldStopped = 0
  const oldHost = {
    stop() { oldStopped++; throw new Error('legacy host stop threw') },
    register() { throw new Error('legacy host must not be reused') },
  }
  globalThis.__personaPi = { hash: 'old-version-hash', host: oldHost }

  let registeredOpts = null
  const newHost = {
    stop() {},
    register(_pi, opts) { registeredOpts = opts },
  }
  createPiHostImpl = () => newHost

  const { default: persona } = await import(`${indexUrl}?case=stop-throw`)
  await persona({})
  assert.equal(oldStopped, 1)
  assert.equal(createCalls, 1)
  assert.equal(registeredOpts?.Type, undefined, 'askUser: false must disable ask_user Type')

  // Simulate another module clobbering globalThis.__personaPiAskUser before same-version reuse.
  globalThis.__personaPiAskUser = true
  registeredOpts = null
  await persona({})
  assert.equal(createCalls, 1, 'same-version host should be reused')
  assert.equal(registeredOpts?.Type, undefined, 'same-version reuse must restore slot.askUser')
})
