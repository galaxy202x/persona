import assert from 'node:assert/strict'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { HermesAcp } from '../lib/acp.js'

const ACP_SCRIPT = `
const { createInterface } = require('node:readline');
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...v }) + '\\n');
createInterface({ input: process.stdin }).on('line', (line) => {
  const v = JSON.parse(line);
  if (v.method === 'initialize') {
    send({
      id: v.id,
      result: {
        protocolVersion: 1,
        agentInfo: { name: 'hermes-agent' },
        agentCapabilities: { loadSession: true, sessionCapabilities: { list: {} } },
      },
    });
  } else if (v.method === 'hang') {
    // Intentionally hold open to verify fail-fast teardown.
  } else if (v.id !== undefined) {
    send({ id: v.id, result: {} });
  }
});
`

async function startWorker(t, onExit) {
  const dir = await mkdtemp(join(tmpdir(), 'hermes-acp-write-'))
  await writeFile(join(dir, 'acp'), ACP_SCRIPT)
  const worker = new HermesAcp({ bin: process.execPath, cwd: dir, env: process.env, onExit })
  t.after(async () => {
    try { await worker.stop() } catch {}
    await rm(dir, { recursive: true, force: true })
  })
  await worker.initialize()
  return worker
}

test('HermesAcp tears down worker and fails in-flight calls fast on synchronous stdin.write throw', async (t) => {
  let exited = 0
  const exitedDone = Promise.withResolvers()
  const worker = await startWorker(t, () => {
    exited++
    exitedDone.resolve()
  })
  const inFlight = worker.call('hang', {}, 5_000)

  worker.child.stdin.write = () => { throw new Error('broken pipe sync') }
  await assert.rejects(worker.call('ping', {}, 5_000), /Hermes ACP disconnected/)
  await assert.rejects(inFlight, /Hermes ACP disconnected/)
  await exitedDone.promise
  assert.equal(exited, 1)
  assert.equal(worker.closed, true)
  assert.equal(worker.writable, false)
  await worker.stop()
  assert.ok(worker.child.exitCode !== null || worker.child.signalCode !== null)
})

test('HermesAcp tears down worker and fails in-flight calls fast on async stdin.write callback error', async (t) => {
  let exited = 0
  const exitedDone = Promise.withResolvers()
  const worker = await startWorker(t, () => {
    exited++
    exitedDone.resolve()
  })
  const inFlight = worker.call('hang', {}, 5_000)

  worker.child.stdin.write = (_line, cb) => {
    queueMicrotask(() => cb?.(new Error('broken pipe async')))
    return false
  }
  await assert.rejects(worker.call('ping', {}, 5_000), /Hermes ACP disconnected/)
  await assert.rejects(inFlight, /Hermes ACP disconnected/)
  await exitedDone.promise
  assert.equal(exited, 1)
  assert.equal(worker.closed, true)
  assert.equal(worker.writable, false)
  await worker.stop()
  assert.ok(worker.child.exitCode !== null || worker.child.signalCode !== null)
})

test('HermesAcp tears down worker and fails in-flight calls fast on stdout stream error', async (t) => {
  let exited = 0
  const exitedDone = Promise.withResolvers()
  const worker = await startWorker(t, () => {
    exited++
    exitedDone.resolve()
  })
  const inFlight = worker.call('hang', {}, 5_000)

  worker.child.stdout.emit('error', new Error('stdout read broken'))
  await assert.rejects(inFlight, /Hermes ACP disconnected/)
  await exitedDone.promise
  assert.equal(exited, 1)
  assert.equal(worker.closed, true)
  assert.equal(worker.writable, false)
  await worker.stop()
  assert.ok(worker.child.exitCode !== null || worker.child.signalCode !== null)
})

test('HermesAcp.stop falls back to child.kill when process-group signaling fails with EPERM', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'hermes-acp-eperm-'))
  await writeFile(join(dir, 'acp'), `
const { createInterface } = require('node:readline');
const send = (v) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...v }) + '\\n');
const keepAlive = setInterval(() => {}, 60_000);
createInterface({ input: process.stdin }).on('line', (line) => {
  const v = JSON.parse(line);
  if (v.method === 'initialize') {
    send({
      id: v.id,
      result: {
        protocolVersion: 1,
        agentInfo: { name: 'hermes-agent' },
        agentCapabilities: { loadSession: true, sessionCapabilities: { list: true } },
      },
    });
  }
});
process.on('SIGTERM', () => { clearInterval(keepAlive); process.exit(0); });
`)
  const worker = new HermesAcp({ bin: process.execPath, cwd: dir, env: process.env })
  t.after(async () => {
    try { worker.child.kill('SIGKILL') } catch {}
    worker.child.stdin?.destroy()
    worker.child.stdout?.destroy()
    worker.child.stderr?.destroy()
    await rm(dir, { recursive: true, force: true })
  })
  await worker.initialize()
  worker.processGroup = true
  worker.child.stdin.end = () => { throw new Error('stdin closed') }

  const origKill = process.kill.bind(process)
  let groupAttempts = 0
  t.mock.method(process, 'kill', (pid, sig) => {
    if (typeof pid === 'number' && pid < 0) {
      groupAttempts++
      throw Object.assign(new Error('operation not permitted'), { code: 'EPERM' })
    }
    return origKill(pid, sig)
  })

  const pending = worker.call('hang', {}, 5_000)
  await worker.stop()
  await assert.rejects(pending, /Hermes ACP disconnected/)
  assert.ok(groupAttempts >= 1, 'expected process-group signal attempt')
  assert.equal(worker.closed, true)
  assert.ok(worker.child.exitCode !== null || worker.child.signalCode !== null)
})
