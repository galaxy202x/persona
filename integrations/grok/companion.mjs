#!/usr/bin/env node
import { realpathSync } from 'node:fs'
import { pathToFileURL } from 'node:url'
import { parseArgs } from 'node:util'
import { createGrokRuntime } from './lib/runtime.js'

const SIGNALS = ['SIGTERM', 'SIGINT']

export async function runGrokCompanion({
  argv = process.argv,
  createRuntimeFn = createGrokRuntime,
  log = (message) => process.stderr.write(`persona-grok: ${message}\n`),
  exit = (code) => process.exit(code),
  onSignal = (sig, fn) => process.on(sig, fn),
  offSignal = (sig, fn) => process.off(sig, fn),
  setKeepAlive = () => setInterval(() => {}, 1 << 30),
  clearKeepAlive = (id) => clearInterval(id),
} = {}) {
  const { values } = parseArgs({
    args: argv.slice(2),
    options: {
      socket: { type: 'string' },
      'grok-bin': { type: 'string' },
      'grok-home': { type: 'string' },
      model: { type: 'string' },
      effort: { type: 'string' },
      launcher: { type: 'string' },
      'permission-mode': { type: 'string' },
      'display-name': { type: 'string' },
      'assistant-for': { type: 'string' },
    },
  })

  let alive
  let runtime
  let stopping = false
  let stopPromise
  let exited = false

  const detachSignals = () => {
    for (const sig of SIGNALS) offSignal(sig, onShutdown)
  }
  const clearAlive = () => {
    if (alive !== undefined) {
      clearKeepAlive(alive)
      alive = undefined
    }
  }
  const finishExit = (code) => {
    if (exited) return
    exited = true
    clearAlive()
    detachSignals()
    exit(code)
  }
  const stopOnce = () => {
    clearAlive()
    stopPromise ??= Promise.resolve()
      .then(() => runtime?.stop())
      .catch((err) => log(`stop error: ${err?.message ?? err}`))
    return stopPromise
  }
  function onShutdown() {
    if (stopping) return
    stopping = true
    clearAlive()
    detachSignals()
    if (!runtime) {
      finishExit(0)
      return
    }
    void stopOnce().finally(() => finishExit(0))
  }

  for (const sig of SIGNALS) onSignal(sig, onShutdown)

  try {
    runtime = createRuntimeFn({
      socketPath: values.socket,
      bin: values['grok-bin'],
      grokHome: values['grok-home'],
      model: values.model,
      effort: values.effort,
      mode: values['permission-mode'],
      launcher: values.launcher,
      displayName: values['display-name'],
      assistantFor: values['assistant-for'],
      log,
    })
    await runtime.start()
    if (stopping) {
      await stopOnce()
      return
    }
    alive = setKeepAlive()
  } catch (err) {
    if (stopping) {
      if (runtime) await stopOnce()
      return
    }
    stopping = true
    log(`failed to start: ${err?.message ?? err}`)
    if (runtime) await stopOnce()
    finishExit(1)
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  await runGrokCompanion()
}
