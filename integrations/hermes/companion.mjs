#!/usr/bin/env node
import { realpathSync } from 'node:fs'
import { pathToFileURL } from 'node:url'
import { parseArgs } from 'node:util'
import { createHermesRuntime } from './lib/runtime.js'

const SIGNALS = ['SIGTERM', 'SIGINT']

/**
 * Runs the Hermes companion lifecycle: installs fenced SIGTERM/SIGINT handlers before `start()`,
 * guarantees `stop()` executes at most once across repeated signals or startup failures, and avoids
 * logging spurious fatal startup errors or exiting non-zero when a signal aborts startup.
 */
export async function runCompanion({
  values = {},
  log = (message) => process.stderr.write(`persona-hermes: ${message}\n`),
  exit = (code) => process.exit(code),
  onSignal = (signal, fn) => process.on(signal, fn),
  offSignal = (signal, fn) => process.off(signal, fn),
  setKeepAlive = () => setInterval(() => {}, 60_000),
  clearKeepAlive = (id) => clearInterval(id),
  createRuntimeFn = createHermesRuntime,
} = {}) {
  const runtime = createRuntimeFn({
    bin: values['hermes-bin'],
    socketPath: values.socket,
    log,
  })
  let alive = setKeepAlive()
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
    stopPromise ??= Promise.resolve().then(() => runtime.stop()).catch((error) => {
      log(`stop error: ${error?.message ?? error}`)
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
    await runtime.start()
    if (stopping) await stopOnce()
  } catch (error) {
    if (stopping) {
      await stopOnce()
      return
    }
    stopping = true
    log(error?.message ?? String(error))
    await stopOnce()
    finishExit(1)
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  const { values } = parseArgs({ options: {
    socket: { type: 'string' }, 'hermes-bin': { type: 'string' },
  } })
  await runCompanion({ values })
}
