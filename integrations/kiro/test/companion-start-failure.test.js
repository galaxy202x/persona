import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { test } from 'node:test'
import { startFakeNode } from '../../runtime-sdk/testing/fake-node.js'

const fixture = fileURLToPath(new URL('./acp-fixture.mjs', import.meta.url))
const companion = fileURLToPath(new URL('../companion.mjs', import.meta.url))

// The node starts the companion with --parent-stdin and keeps stdin open until the process exits, then starts it
// again. A failed startup (here the first session scan) must therefore exit with 1 instead of waiting on stdin.
test('a companion whose startup fails exits with 1 while the node still holds stdin open', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'kiro-companion-fail-'))
  const storage = join(root, 'state')
  await mkdir(storage)
  const node = await startFakeNode(t, { strict: true })
  const child = spawn(process.execPath, [companion, '--socket', node.path, '--kiro-bin', fixture, '--parent-stdin'], {
    env: { ...process.env, KIRO_PERSONA_STATE: storage, KIRO_TEST_STATE: storage, KIRO_TEST_LIST_FAIL: '1' },
    stdio: ['pipe', 'ignore', 'pipe'],
  })
  let stderr = ''
  child.stderr.on('data', (chunk) => { stderr += chunk })
  // `close` fires once the process has exited and its stderr has been read to the end.
  const closed = new Promise((resolve) => child.once('close', (code) => resolve(code)))
  let watchdog
  t.after(async () => {
    clearTimeout(watchdog)
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL')
    await Promise.race([closed, new Promise((resolve) => setTimeout(resolve, 5_000).unref())])
    await rm(root, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 })
  })
  const code = await Promise.race([closed, new Promise((resolve) => { watchdog = setTimeout(resolve, 10_000, 'still running') })])
  clearTimeout(watchdog)
  assert.equal(code, 1, stderr)
  assert.match(stderr, /persona-kiro: Kiro CLI could not list sessions/)
  assert.equal(node.hellos, 0)
})

const runtimeLibUrl = pathToFileURL(fileURLToPath(new URL('../lib/runtime.js', import.meta.url))).href

async function runMockedKiroCompanion(t, { mode, args = ['--parent-stdin'], preCloseStdin = false }) {
  const dir = await mkdtemp(join(tmpdir(), 'kiro-comp-mock-'))
  t.after(() => rm(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 }))
  const eventsFile = join(dir, 'events.log')
  const hookFile = join(dir, 'hook.mjs')
  await writeFile(hookFile, `
import { appendFileSync } from 'node:fs'
import { registerHooks } from 'node:module'

const eventsFile = ${JSON.stringify(eventsFile)}
const targetUrl = ${JSON.stringify(runtimeLibUrl)}
const mode = ${JSON.stringify(mode)}
const record = (ev) => appendFileSync(eventsFile, ev + '\\n')

process.on('unhandledRejection', (err) => {
  record('unhandledRejection:' + (err?.message || err))
  process.exit(99)
})
if (${JSON.stringify(preCloseStdin)}) {
  process.stdin.destroy()
}

const virtualUrl = 'virtual:mock-kiro-runtime'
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
        export function createKiroRuntime() {
          let rejectStart
          return {
            async start() {
              record('start')
              if (${JSON.stringify(mode)} === 'stop-during-start') {
                await new Promise((_, reject) => { rejectStart = reject })
              } else if (${JSON.stringify(mode)} === 'start-and-stop-fail') {
                throw new Error('startup failed')
              }
            },
            async stop() {
              record('stop')
              if (${JSON.stringify(mode)} === 'stop-during-start') {
                rejectStart?.(new Error('aborted by stop'))
                await new Promise((r) => setTimeout(r, 40))
              } else if (${JSON.stringify(mode)} === 'stop-reject' || ${JSON.stringify(mode)} === 'start-and-stop-fail') {
                throw new Error('stop failed')
              }
            },
          }
        }
      \`,
    }
  },
})
`)
  const child = spawn(process.execPath, ['--import', hookFile, companion, ...args], {
    stdio: ['pipe', 'ignore', 'pipe'],
  })
  let stderr = ''
  child.stderr.setEncoding('utf8')
  child.stderr.on('data', (chunk) => { stderr += chunk })

  const done = new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      try { child.kill('SIGKILL') } catch {}
      reject(new Error(`kiro companion timed out; stderr=${stderr}`))
    }, 5_000)
    child.once('close', (code, signal) => {
      clearTimeout(timer)
      readFile(eventsFile, 'utf8')
        .then((raw) => raw.trim().split('\n').filter(Boolean), () => [])
        .then((events) => resolve({ code, signal, stderr, events }))
    })
  })
  return { child, done }
}

test('shutdown during in-flight start() does not double-stop or log a fake startup failure', async (t) => {
  const { child, done } = await runMockedKiroCompanion(t, { mode: 'stop-during-start' })
  setTimeout(() => child.stdin.end(), 25).unref()
  const res = await done
  assert.equal(res.code, 0, `expected exit 0 on normal shutdown during start; stderr=${res.stderr}`)
  assert.equal(res.events.filter((e) => e === 'stop').length, 1, `stop() must run once; events=${res.events}`)
  assert.equal(res.stderr.includes('aborted by stop'), false, `must not log fake startup failure: ${res.stderr}`)
})

test('stop() rejection on shutdown or startup failure exits 1 without unhandledRejection or hanging stdin', async (t) => {
  const { child: c1, done: d1 } = await runMockedKiroCompanion(t, { mode: 'stop-reject' })
  setTimeout(() => c1.stdin.end(), 20).unref()
  const r1 = await d1
  assert.equal(r1.code, 1, `expected exit 1 when shutdown stop() rejects; got ${r1.code}`)
  assert.equal(r1.events.some((e) => e.startsWith('unhandledRejection:')), false, `events=${r1.events}`)

  const { done: d2 } = await runMockedKiroCompanion(t, { mode: 'start-and-stop-fail' })
  const r2 = await d2
  assert.equal(r2.code, 1, `expected exit 1 when start() and stop() both reject; got ${r2.code}; events=${r2.events}`)
  assert.equal(r2.events.some((e) => e.startsWith('unhandledRejection:')), false, `events=${r2.events}`)
})

test('--parent-stdin exits immediately when stdin is already destroyed before listeners attach', async (t) => {
  const { done } = await runMockedKiroCompanion(t, { mode: 'ok', preCloseStdin: true })
  const res = await done
  assert.equal(res.code, 0, `expected exit 0 when stdin already destroyed; stderr=${res.stderr}`)
  assert.equal(res.events.includes('start'), false, `must not start runtime after parent stdin already closed; events=${res.events}`)
})
