#!/usr/bin/env node
// Managed Agents sessions in Persona's Agents (docs/integrations/managed-agents.md). Runs next to the node, as the same
// user, and connects to its runtime.sock; with --listen it runs as a daemon the node dials (daemons.json).
//
//   node integrations/managed-agents/companion.mjs [--config <file>] [--socket <path>]
//   PERSONA_DAEMON_TOKEN=<token> node integrations/managed-agents/companion.mjs --listen <port> [--host <addr>]
//   node integrations/managed-agents/companion.mjs --check      (reads the config, lists each profile's sessions once)

import { realpathSync } from 'node:fs'
import { pathToFileURL } from 'node:url'
import { parseArgs } from 'node:util'
import { defaultConfigPath, loadConfig } from './lib/config.js'
import { createClient } from './lib/client.js'
import { createSecrets } from './lib/secrets.js'
import { createManagedAgentsRuntime } from './lib/runtime.js'

const SIGNALS = ['SIGTERM', 'SIGINT']

/** Parses a daemon TCP port from `--listen` (1..65535); returns null when malformed or out of range. */
export function parseListenPort(raw) {
  if (typeof raw !== 'string') return null
  const trimmed = raw.trim()
  if (!/^\d+$/.test(trimmed)) return null
  const port = Number(trimmed)
  return Number.isSafeInteger(port) && port >= 1 && port <= 65535 ? port : null
}

/**
 * Runs the Managed Agents companion lifecycle: validates CLI options up front, attaches signal
 * handlers before `start()` begins, fences shutdown so repeated signals or a failed startup call
 * `stop()` at most once, and prevents keeping the event loop alive after a shutdown during startup.
 */
export async function runCompanion({
  values = {},
  env = process.env,
  log = (m) => process.stderr.write(`persona-managed-agents: ${m}\n`),
  exit = (code) => process.exit(code),
  onSignal = (signal, fn) => process.on(signal, fn),
  offSignal = (signal, fn) => process.off(signal, fn),
  setKeepAlive = () => setInterval(() => {}, 1 << 30),
  clearKeepAlive = (id) => clearInterval(id),
  createRuntimeFn = createManagedAgentsRuntime,
  createClientFn = createClient,
  createSecretsFn = createSecrets,
  loadConfigFn = loadConfig,
} = {}) {
  const configPath = values.config ?? defaultConfigPath(undefined, env)

  if (values.check) {
    // A read-only check of each profile: the key resolves and the server answers. Prints counts, never keys or content.
    const secrets = createSecretsFn({ env, log })
    const config = await loadConfigFn(configPath, { log })
    for (const p of config.problems) log(`config: ${p}`)
    let failed = config.problems.length > 0
    for (const p of config.profiles) {
      const client = createClientFn(p, secrets)
      try {
        const list = await client.listSessions({ limit: 5 })
        log(`${p.id} (${p.mode}, ${p.base}${p.prefix}): ok, ${list.length} recent session(s)`)
      } catch (err) {
        failed = true
        log(`${p.id} (${p.mode}, ${p.base}${p.prefix}): ${err.message}`)
      }
    }
    exit(failed ? 1 : 0)
    return
  }

  const runtimeOptions = { log, answerFirst: 'phone' }
  if (values.socket) runtimeOptions.socketPath = values.socket
  if (values.listen !== undefined) {
    const port = parseListenPort(values.listen)
    if (port === null) {
      log(`invalid --listen port ${JSON.stringify(values.listen)} (expected integer 1-65535)`)
      exit(2)
      return
    }
    const token = env.PERSONA_DAEMON_TOKEN
    if (!token) {
      log('set PERSONA_DAEMON_TOKEN (the token daemons.json gives for this daemon)')
      exit(2)
      return
    }
    runtimeOptions.listen = { port, host: values.host ?? '127.0.0.1', token }
  }

  const ma = createRuntimeFn({ configPath, env, log, runtimeOptions })
  let alive
  let stopping = false
  let stopPromise
  let exited = false

  const detachSignals = () => {
    for (const signal of SIGNALS) offSignal(signal, onShutdownSignal)
  }
  const finishExit = (code) => {
    if (exited) return
    exited = true
    detachSignals()
    exit(code)
  }
  const stopOnce = () => {
    if (alive !== undefined) {
      clearKeepAlive(alive)
      alive = undefined
    }
    stopPromise ??= Promise.resolve().then(() => ma.stop()).catch((err) => {
      log(`stop error: ${err?.message ?? err}`)
    })
    return stopPromise
  }
  const onShutdownSignal = () => {
    if (stopping) return
    stopping = true
    void stopOnce().finally(() => finishExit(0))
  }

  for (const signal of SIGNALS) onSignal(signal, onShutdownSignal)

  try {
    const addr = await ma.start()
    if (stopping) {
      await stopOnce()
      return
    }
    log(addr ? `daemon on ws://${addr.address}:${addr.port}/persona/runtime` : 'waiting for the personad node')
    alive = setKeepAlive()
  } catch (err) {
    if (stopping) {
      await stopOnce()
      return
    }
    log(`failed to start: ${err?.message ?? err}`)
    stopping = true
    await stopOnce()
    finishExit(1)
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  const { values } = parseArgs({ options: {
    config: { type: 'string' }, socket: { type: 'string' }, listen: { type: 'string' }, host: { type: 'string' }, check: { type: 'boolean' },
  } })
  await runCompanion({ values })
}
