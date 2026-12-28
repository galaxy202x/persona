#!/usr/bin/env node
// The pi-web companion (docs/integrations/pi.md "pi-web"): pi-web loads extensions only when a session opens, so after it starts
// Persona would see none of its sessions until one is opened in a browser. This small resident process lists the recent
// pi sessions on disk, pages them, and starts or wakes them through pi-web's HTTP API; the extension inside pi-web takes
// over a session while it runs there (the node prefers the runtime running a session).
//
//   node integrations/pi/companion.mjs [--port 30141] [--host 127.0.0.1] [--socket <runtime.sock>]
//
// It reads pi's sessions with pi's own SessionManager, from the pi install on PATH (or PI_PACKAGE_DIR).
//
// Updates (docs/integrations/pi.md "Automatic updates"): run from a store (<store>/current/pi/companion.mjs, as launchd / systemd keep it),
// it installs the version the node carries as current and exits; its supervisor starts it again on the new code
// (KeepAlive / Restart=always). --no-update: never.

import { execFileSync } from 'node:child_process'
import { existsSync, realpathSync } from 'node:fs'
import { delimiter, dirname, join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { selfPackage } from '../runtime-sdk/index.js'
import { createPiHost } from './lib/pi.js'

const SIGNALS = ['SIGTERM', 'SIGINT']
const DEFAULT_PORT = 30141

function readArg(argv, name) {
  const flag = `--${name}`
  const eq = `${flag}=`
  for (let i = 2; i < argv.length; i++) {
    const token = argv[i]
    if (token === flag) return { present: true, value: argv[i + 1] }
    if (token.startsWith(eq)) return { present: true, value: token.slice(eq.length) }
  }
  return { present: false, value: undefined }
}

/** Parses an integer TCP port in 1..65535; returns null when malformed or out of range. */
export function parsePort(raw) {
  if (typeof raw !== 'string') return null
  const trimmed = raw.trim()
  if (!/^\d+$/.test(trimmed)) return null
  const port = Number(trimmed)
  return Number.isSafeInteger(port) && port >= 1 && port <= 65535 ? port : null
}

function findPiOnPath(env, platform, exists, realpath) {
  const rawPath = typeof env.PATH === 'string' ? env.PATH : (typeof env.Path === 'string' ? env.Path : '')
  if (!rawPath) return undefined
  const sep = platform === 'win32' ? ';' : delimiter
  const names = platform === 'win32' ? ['pi.cmd', 'pi.exe', 'pi'] : ['pi']
  for (const entry of rawPath.split(sep)) {
    const dir = entry.trim().replace(/^"|"$/g, '')
    if (!dir) continue
    for (const name of names) {
      const candidate = join(dir, name)
      if (!exists(candidate)) continue
      try {
        return realpath(candidate)
      } catch {
        return candidate
      }
    }
  }
  return undefined
}

/** The @earendil-works/pi-coding-agent package directory: PI_PACKAGE_DIR, beside the pi on PATH, or npm's global root. */
export function resolvePiPackage({
  env = process.env,
  platform = process.platform,
  exists = existsSync,
  realpath = realpathSync,
  npmRoot = () => execFileSync('npm', ['root', '-g'], { encoding: 'utf8' }).trim(),
} = {}) {
  const candidates = []
  if (env.PI_PACKAGE_DIR) candidates.push(env.PI_PACKAGE_DIR)
  try {
    const bin = findPiOnPath(env, platform, exists, realpath)
    if (bin) {
      for (let d = dirname(bin); d !== dirname(d); d = dirname(d)) {
        if (exists(join(d, 'package.json')) && d.endsWith(join('@earendil-works', 'pi-coding-agent'))) {
          candidates.push(d)
          break
        }
      }
    }
  } catch {}
  try {
    const root = npmRoot()
    if (root) candidates.push(join(root, '@earendil-works', 'pi-coding-agent'))
  } catch {}
  const found = candidates.find((d) => exists(join(d, 'dist', 'index.js')))
  if (!found) throw new Error('pi is not installed (npm i -g @earendil-works/pi-coding-agent), or set PI_PACKAGE_DIR')
  return found
}

export async function runCompanion({
  argv = process.argv,
  env = process.env,
  self = selfPackage(import.meta.url, 'persona-pi-runtime'),
  loadSessionManager = async () => (await import(pathToFileURL(join(resolvePiPackage({ env }), 'dist', 'index.js')).href)).SessionManager,
  createHostFn = createPiHost,
  log = (m) => console.error(m),
  exit = (code) => process.exit(code),
  onSignal = (sig, fn) => process.on(sig, fn),
  offSignal = (sig, fn) => process.off(sig, fn),
  setKeepAlive = () => setInterval(() => {}, 1 << 30),
  clearKeepAlive = (id) => clearInterval(id),
} = {}) {
  const portArg = readArg(argv, 'port')
  let port = DEFAULT_PORT
  if (portArg.present) {
    const parsed = parsePort(portArg.value)
    if (parsed === null) {
      log(`persona pi-web companion: invalid --port ${JSON.stringify(portArg.value)} (expected integer 1-65535)`)
      exit(2)
      return
    }
    port = parsed
  } else if (env.PORT) {
    const parsed = parsePort(env.PORT)
    if (parsed !== null) port = parsed
  }

  let host = readArg(argv, 'host').value || env.PI_WEB_HOSTNAME || '127.0.0.1'
  if (host === '0.0.0.0' || host === '::') host = '127.0.0.1'
  const socketPath = readArg(argv, 'socket').value || undefined

  const SessionManager = await loadSessionManager()
  let alive
  let stopping = false
  let piHost

  const detachSignals = () => {
    for (const sig of SIGNALS) offSignal(sig, shutdown)
  }
  const shutdown = () => {
    if (stopping) return
    stopping = true
    if (alive !== undefined) {
      clearKeepAlive(alive)
      alive = undefined
    }
    detachSignals()
    try {
      piHost?.stop()
    } catch (err) {
      log(`persona pi-web companion: stop error: ${err?.message ?? err}`)
    }
    exit(0)
  }

  for (const sig of SIGNALS) onSignal(sig, shutdown)

  piHost = createHostFn({
    SessionManager,
    web: { port, host, password: env.PI_WEB_PASSWORD || undefined },
    log,
  }, {
    listDisk: true,
    socketPath,
    update: self.store && !argv.includes('--no-update') ? {
      name: self.name, hash: self.hash, store: self.store,
      exit: (hash) => {
        log(`persona pi-web companion: ${hash.slice(0, 12)} installed; exiting for the supervisor to start it`)
        shutdown()
      },
    } : undefined,
  })
  if (stopping) {
    shutdown()
    return
  }
  piHost.start()
  // The SDK's timers do not hold a process (it usually lives in someone else's: DSH's, pi's). This process is only the
  // runtime: without this it would exit whenever it is not connected (no node yet, a node restarting, an older node).
  if (!stopping) {
    alive = setKeepAlive()
    log('persona pi-web companion: listing pi sessions for the node')
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  await runCompanion()
}
