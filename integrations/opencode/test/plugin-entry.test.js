import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'

const indexUrl = new URL('../index.js', import.meta.url).href

let capturedOpts = null
let createHostImpl = (_deps, opts) => {
  capturedOpts = opts
  return {
    runtime: {},
    register: () => () => {},
    stop() {},
  }
}

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === './lib/opencode.js' && context.parentURL?.startsWith(indexUrl)) {
      return {
        shortCircuit: true,
        url: 'data:text/javascript,export function createOpencodeHost(deps, opts) { return globalThis.__testCreateOpencodeHost(deps, opts); }',
      }
    }
    if (specifier === './lib/a2a.js' && context.parentURL?.startsWith(indexUrl)) {
      return {
        shortCircuit: true,
        url: 'data:text/javascript,export async function registerA2A() {}',
      }
    }
    return nextResolve(specifier, context)
  },
})

globalThis.__testCreateOpencodeHost = (deps, opts) => createHostImpl(deps, opts)

function withXdgConfig(t, rawJson) {
  const root = mkdtempSync(join(tmpdir(), 'persona-opencode-entry-'))
  const dir = join(root, 'opencode')
  mkdirSync(dir, { recursive: true })
  if (rawJson !== undefined) writeFileSync(join(dir, 'persona.json'), rawJson)
  const prevXdg = process.env.XDG_CONFIG_HOME
  process.env.XDG_CONFIG_HOME = root
  delete globalThis.__personaOpencode
  capturedOpts = null
  t.after(() => {
    if (prevXdg === undefined) delete process.env.XDG_CONFIG_HOME
    else process.env.XDG_CONFIG_HOME = prevXdg
    delete globalThis.__personaOpencode
    rmSync(root, { recursive: true, force: true })
  })
}

const fakeCtx = { session: {}, event: { subscribe() {} } }

test('opencode plugin tolerates non-object persona.json without crashing setup()', async (t) => {
  const { default: plugin } = await import(`${indexUrl}?case=non-object`)
  for (const raw of ['null', '[]', '42', '"str"', 'true']) {
    withXdgConfig(t, raw)
    const dispose = await plugin.setup(fakeCtx)
    assert.equal(typeof dispose, 'function', `setup() must succeed when persona.json is ${raw}`)
    assert.equal(capturedOpts?.answerFirst, 'auto')
    assert.equal(capturedOpts?.assistant, true)
  }
})

test('opencode plugin rejects non-positive listDays/maxSessions and trims whitespace config strings', async (t) => {
  const { default: plugin } = await import(`${indexUrl}?case=bounds`)

  withXdgConfig(t, JSON.stringify({
    socket: '   ',
    launcher: '  ',
    displayName: '   ',
    listDays: 0,
    maxSessions: -5,
    answerFirst: 'bogus',
  }))
  await plugin.setup(fakeCtx)
  assert.equal(capturedOpts.socketPath, undefined)
  assert.equal(capturedOpts.launcher, undefined)
  assert.equal(capturedOpts.displayName, undefined)
  assert.equal(capturedOpts.listDays, undefined)
  assert.equal(capturedOpts.maxSessions, undefined)
  assert.equal(capturedOpts.answerFirst, 'auto')

  withXdgConfig(t, JSON.stringify({
    socket: '  /tmp/custom.sock  ',
    launcher: '  custom-oc  ',
    displayName: '  OpenCode Custom  ',
    listDays: 14,
    maxSessions: 120,
    answerFirst: 'phone',
    assistant: false,
  }))
  await plugin.setup(fakeCtx)
  assert.equal(capturedOpts.socketPath, '/tmp/custom.sock')
  assert.equal(capturedOpts.launcher, 'custom-oc')
  assert.equal(capturedOpts.displayName, 'OpenCode Custom')
  assert.equal(capturedOpts.listDays, 14)
  assert.equal(capturedOpts.maxSessions, 120)
  assert.equal(capturedOpts.answerFirst, 'phone')
  assert.equal(capturedOpts.assistant, false)
})
