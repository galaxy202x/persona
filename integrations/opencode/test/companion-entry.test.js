import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { test } from 'node:test'

const companionScript = fileURLToPath(new URL('../companion.mjs', import.meta.url))
const companionLibUrl = pathToFileURL(fileURLToPath(new URL('../lib/companion.js', import.meta.url))).href

function runWithMockCompanion(t, { mode, args = [], closeStdinImmediately = false }) {
  const dir = mkdtempSync(join(tmpdir(), 'opencode-entry-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const eventsFile = join(dir, 'events.log')
  const hookFile = join(dir, 'hook.mjs')
  writeFileSync(hookFile, `
import { appendFileSync } from 'node:fs'
import { registerHooks } from 'node:module'

const eventsFile = ${JSON.stringify(eventsFile)}
const targetUrl = ${JSON.stringify(companionLibUrl)}
const mode = ${JSON.stringify(mode)}
const record = (ev) => appendFileSync(eventsFile, ev + '\\n')

process.on('unhandledRejection', (err) => {
  record('unhandledRejection:' + (err?.message || err))
  process.exit(99)
})

const virtualUrl = 'virtual:mock-opencode-companion'
registerHooks({
  resolve(specifier, context, nextResolve) {
    const resolved = nextResolve(specifier, context)
    if (resolved.url === targetUrl) return { url: virtualUrl, shortCircuit: true }
    return resolved
  },
  load(url, context, nextLoad) {
    if (url !== virtualUrl) return nextLoad(url, context)
    return {
      format: 'module',
      shortCircuit: true,
      source: \`
        import { appendFileSync } from 'node:fs'
        const record = (ev) => appendFileSync(${JSON.stringify(eventsFile)}, ev + '\\\\n')
        export function createOpencodeCompanion() {
          return {
            async start() {
              record('start')
              if (${JSON.stringify(mode)} === 'start-reject') {
                await new Promise((r) => setTimeout(r, 10))
                throw new Error('startup probe failed')
              }
            },
            async stop() {
              record('stop')
              if (${JSON.stringify(mode)} === 'stop-reject') {
                throw new Error('stop cleanup failed')
              }
            },
          }
        }
      \`,
    }
  },
})
`)
  const child = spawn(process.execPath, ['--import', hookFile, companionScript, ...args], {
    stdio: ['pipe', 'pipe', 'pipe'],
  })
  let stderr = ''
  child.stderr.setEncoding('utf8')
  child.stderr.on('data', (chunk) => { stderr += chunk })
  if (closeStdinImmediately) child.stdin.end()

  const done = new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      try { child.kill('SIGKILL') } catch {}
      reject(new Error(`companion process timed out; stderr=${stderr}`))
    }, 5_000)
    child.once('close', (code, signal) => {
      clearTimeout(timer)
      let events = []
      try { events = readFileSync(eventsFile, 'utf8').trim().split('\n').filter(Boolean) } catch {}
      resolve({ code, signal, stderr, events })
    })
  })
  return { child, done }
}

test('companion.mjs catches start() rejection, calls stop(), and exits 1 without unhandledRejection', async (t) => {
  const { done } = runWithMockCompanion(t, { mode: 'start-reject', args: ['--no-update', '--parent-stdin'] })
  const res = await done
  assert.equal(res.code, 1, `expected exit 1 on start() failure, got ${res.code}; events=${res.events}; stderr=${res.stderr}`)
  assert.equal(res.events.some((e) => e.startsWith('unhandledRejection:')), false, `must not trigger unhandledRejection: ${res.events}`)
  assert.deepEqual(res.events, ['start', 'stop'], 'must call companion.stop() before exiting on start failure')
  assert.match(res.stderr, /startup probe failed/)
})

test('companion.mjs catches stop() rejection on shutdown without unhandledRejection', async (t) => {
  const { done } = runWithMockCompanion(t, { mode: 'stop-reject', args: ['--no-update', '--parent-stdin'], closeStdinImmediately: true })
  const res = await done
  assert.equal(res.events.some((e) => e.startsWith('unhandledRejection:')), false, `must not trigger unhandledRejection: ${res.events}`)
  assert.equal(res.events.filter((e) => e === 'stop').length, 1, 'stop() must run once')
  assert.equal(res.code, 1, `expected exit 1 when stop() fails, got ${res.code}; stderr=${res.stderr}`)
  assert.match(res.stderr, /stop cleanup failed/)
})

test('companion.mjs calls stop() once and exits 0 when stdin closes immediately', async (t) => {
  const { done } = runWithMockCompanion(t, { mode: 'ok', args: ['--no-update', '--parent-stdin'], closeStdinImmediately: true })
  const res = await done
  assert.equal(res.code, 0, `expected exit 0, got ${res.code}; stderr=${res.stderr}`)
  assert.equal(res.events.filter((e) => e === 'stop').length, 1)
})
