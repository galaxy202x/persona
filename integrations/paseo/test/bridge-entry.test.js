import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { test } from 'node:test'

const bridgeScript = fileURLToPath(new URL('../bridge.mjs', import.meta.url))
const bridgeLibUrl = pathToFileURL(fileURLToPath(new URL('../lib/bridge.js', import.meta.url))).href

function runMockedBridge(t, { preCloseStdin = false, emitCloseOnly = false, stopThrows = false } = {}) {
  const dir = mkdtempSync(join(tmpdir(), 'paseo-bridge-entry-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const eventsFile = join(dir, 'events.log')
  const hookFile = join(dir, 'hook.mjs')
  writeFileSync(hookFile, `
import { appendFileSync } from 'node:fs'
import { registerHooks } from 'node:module'

const eventsFile = ${JSON.stringify(eventsFile)}
const targetUrl = ${JSON.stringify(bridgeLibUrl)}
const record = (ev) => appendFileSync(eventsFile, ev + '\\n')

if (${JSON.stringify(preCloseStdin)}) {
  process.stdin.destroy()
}
if (${JSON.stringify(emitCloseOnly)}) {
  setTimeout(() => process.stdin.emit('close'), 25).unref()
}

const virtualUrl = 'virtual:mock-paseo-bridge'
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
        export function createPaseoBridge() {
          let keepAlive
          return {
            start() {
              record('start')
              keepAlive = setInterval(() => {}, 60_000)
            },
            stop() {
              record('stop')
              clearInterval(keepAlive)
              if (${JSON.stringify(stopThrows)}) throw new Error('bridge stop boom')
            },
          }
        }
      \`,
    }
  },
})
`)
  const child = spawn(process.execPath, ['--import', hookFile, bridgeScript], {
    stdio: ['pipe', 'ignore', 'pipe'],
  })
  let stderr = ''
  child.stderr.setEncoding('utf8')
  child.stderr.on('data', (chunk) => { stderr += chunk })

  const done = new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      try { child.kill('SIGKILL') } catch {}
      reject(new Error(`paseo bridge timed out (orphaned); stderr=${stderr}`))
    }, 1500)
    child.once('close', (code, signal) => {
      clearTimeout(timer)
      let events = []
      try { events = readFileSync(eventsFile, 'utf8').trim().split('\n').filter(Boolean) } catch {}
      resolve({ code, signal, stderr, events })
    })
  })
  return { child, done }
}

test('bridge.mjs exits immediately without starting bridge when stdin is already destroyed', async (t) => {
  const { done } = runMockedBridge(t, { preCloseStdin: true })
  const res = await done
  assert.equal(res.code, 0, `expected exit 0; stderr=${res.stderr}`)
  assert.equal(res.events.includes('start'), false, `must not start bridge when stdin is already gone; events=${res.events}`)
})

test('bridge.mjs stops cleanly when stdin emits close without end', async (t) => {
  const { done } = runMockedBridge(t, { emitCloseOnly: true })
  const res = await done
  assert.equal(res.code, 0, `expected exit 0 on stdin close; stderr=${res.stderr}`)
  assert.deepEqual(res.events, ['start', 'stop'])
  assert.match(res.stderr, /stopping \(the node is gone\)/)
})

test('bridge.mjs catches bridge.stop() errors cleanly instead of hitting uncaughtException', async (t) => {
  const { child, done } = runMockedBridge(t, { stopThrows: true })
  setTimeout(() => child.stdin.end(), 20).unref()
  const res = await done
  assert.equal(res.code, 1, `expected exit 1 when stop throws; stderr=${res.stderr}`)
  assert.equal(res.stderr.includes('uncaught:'), false, `stop error must be handled cleanly without uncaughtException: ${res.stderr}`)
  assert.match(res.stderr, /bridge stop boom/)
})
