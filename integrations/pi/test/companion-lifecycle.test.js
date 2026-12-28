import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { chmod, mkdir, mkdtemp, rm, symlink, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { test } from 'node:test'
import { parsePort, resolvePiPackage, runCompanion } from '../companion.mjs'

const companion = fileURLToPath(new URL('../companion.mjs', import.meta.url))

function mulberry32(seed) {
  let a = seed >>> 0
  return () => {
    a = (a + 0x6d2b79f5) >>> 0
    let t = Math.imul(a ^ (a >>> 15), 1 | a)
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}

test('parsePort enforces strict integer 1..65535 TCP port range', () => {
  assert.equal(parsePort('1'), 1)
  assert.equal(parsePort(' 30141 '), 30141)
  assert.equal(parsePort('65535'), 65535)
  for (const bad of ['', '  ', '0', '-1', '65536', '1.5', 'abc', '80px', null, undefined]) {
    assert.equal(parsePort(bad), null, `expected null for ${JSON.stringify(bad)}`)
  }
})

test('resolvePiPackage finds pi via PATH without spawning /usr/bin/which', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'persona-pi-path-'))
  t.after(() => rm(dir, { recursive: true, force: true }))

  const pkgDir = join(dir, 'lib', 'node_modules', '@earendil-works', 'pi-coding-agent')
  const binDir = join(dir, 'bin')
  await Promise.all([
    mkdir(join(pkgDir, 'dist'), { recursive: true }),
    mkdir(binDir, { recursive: true }),
  ])
  await writeFile(join(pkgDir, 'package.json'), JSON.stringify({ name: '@earendil-works/pi-coding-agent' }))
  await writeFile(join(pkgDir, 'dist', 'index.js'), 'export const SessionManager = {}\n')
  const cli = join(pkgDir, 'dist', 'cli.js')
  await writeFile(cli, '#!/usr/bin/env node\n')
  await chmod(cli, 0o755)
  await symlink(cli, join(binDir, 'pi'))

  const found = resolvePiPackage({
    env: { PATH: binDir },
    platform: 'linux',
    npmRoot: () => { throw new Error('should not fall back to npm root when PATH resolves pi') },
  })
  assert.ok(found.endsWith(join('@earendil-works', 'pi-coding-agent')))
})

test('pi companion rejects invalid --port values with exit code 2 instead of starting with a broken port', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'persona-pi-companion-'))
  t.after(() => rm(dir, { recursive: true, force: true }))

  const fakePkg = join(dir, 'pi-pkg')
  await mkdir(join(fakePkg, 'dist'), { recursive: true })
  await writeFile(join(fakePkg, 'dist', 'index.js'), 'export const SessionManager = { listAll: async () => [] }\n')

  for (const badPort of ['abc', '0', '-1', '70000', '1.5', '']) {
    const child = spawn(process.execPath, [companion, `--port=${badPort}`, '--socket', join(dir, 'runtime.sock'), '--no-update'], {
      env: { ...process.env, PI_PACKAGE_DIR: fakePkg },
      stdio: ['ignore', 'pipe', 'pipe'],
    })
    let stderr = ''
    child.stderr.on('data', (chunk) => { stderr += String(chunk) })
    const exited = new Promise((resolve) => child.once('exit', (code, signal) => resolve({ code, signal })))
    const killTimer = setTimeout(() => child.kill('SIGKILL'), 1_500)
    const { code, signal } = await exited
    clearTimeout(killTimer)
    assert.equal(signal, null, `bad --port ${JSON.stringify(badPort)} should exit cleanly, stderr=${stderr}`)
    assert.equal(code, 2, `bad --port ${JSON.stringify(badPort)} must exit 2, stderr=${stderr}`)
  }
})

test('update.exit stops piHost cleanly and shares shutdown fencing with SIGTERM/SIGINT across seeded interleavings', async () => {
  for (let seed = 1; seed <= 64; seed++) {
    const rng = mulberry32(seed)
    const handlers = new Map()
    const exits = []
    let stops = 0
    let liveHandle = null
    let updateExit = null

    await runCompanion({
      argv: ['node', 'companion.mjs', '--port', '30142'],
      env: {},
      self: { name: 'persona-pi-runtime', hash: 'a'.repeat(64), store: '/fake-store' },
      loadSessionManager: async () => ({}),
      log: () => {},
      exit: (code) => exits.push(code),
      onSignal: (sig, fn) => handlers.set(sig, fn),
      offSignal: (sig, fn) => { if (handlers.get(sig) === fn) handlers.delete(sig) },
      setKeepAlive: () => { liveHandle = Symbol('alive'); return liveHandle },
      clearKeepAlive: (id) => { if (liveHandle === id) liveHandle = null },
      createHostFn: (_deps, opts) => {
        updateExit = opts.update?.exit
        return {
          start() {},
          stop() { stops++ },
        }
      },
    })

    assert.equal(typeof updateExit, 'function')
    const triggers = [
      () => updateExit('b'.repeat(64)),
      () => handlers.get('SIGTERM')?.(),
      () => handlers.get('SIGINT')?.(),
    ]
    for (let i = triggers.length - 1; i > 0; i--) {
      const j = Math.floor(rng() * (i + 1))
      ;[triggers[i], triggers[j]] = [triggers[j], triggers[i]]
    }
    for (const trigger of triggers) trigger()

    assert.equal(stops, 1, `seed ${seed}: piHost.stop() must run exactly once across update.exit and signals`)
    assert.equal(liveHandle, null, `seed ${seed}: keep-alive timer must be cleared`)
    assert.equal(handlers.size, 0, `seed ${seed}: signal handlers must be detached`)
    assert.deepEqual(exits, [0], `seed ${seed}: exit(0) must run exactly once`)
  }
})
