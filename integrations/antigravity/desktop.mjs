#!/usr/bin/env node
import { realpathSync, rmSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { setTimeout as delay } from 'node:timers/promises'
import { parseArgs } from 'node:util'
import { registerActiveVersion, selfPackage } from '../runtime-sdk/index.js'
import { createDesktopRuntime } from './lib/desktop.js'

const SIGNALS = ['SIGTERM', 'SIGINT']
const STDIN_EVENTS = ['end', 'close', 'error']

export async function runDesktopCompanion({
  argv = process.argv,
  env = process.env,
  stdin = process.stdin,
  ppid = process.ppid,
  self = selfPackage(import.meta.url, 'persona-antigravity-runtime'),
  registerActiveVersionFn = registerActiveVersion,
  createRuntimeFn = createDesktopRuntime,
  log = console.error,
  exit = (code) => process.exit(code),
  onSignal = (sig, fn) => process.on(sig, fn),
  offSignal = (sig, fn) => process.off(sig, fn),
  setKeepAlive = () => setInterval(() => {}, 1 << 30),
  clearKeepAlive = (id) => clearInterval(id),
  delayMs = 50,
} = {}) {
  const { values } = parseArgs({
    args: argv.slice(2),
    options: {
      socket: { type: 'string' },
      'desktop-dir': { type: 'string' },
      runtime: { type: 'string' },
      launcher: { type: 'string' },
      'display-name': { type: 'string' },
      model: { type: 'string' },
      instance: { type: 'string' },
      'parent-stdin': { type: 'boolean' },
    },
  })

  let keepAlive
  let runtime
  let releaseLease
  let stopping = false
  let stopPromise
  let exited = false
  const stopAbort = new AbortController()
  const watchParentStdin = Boolean(values['parent-stdin'] && stdin && !stdin.isTTY)

  const detachListeners = () => {
    for (const sig of SIGNALS) offSignal(sig, onShutdown)
    if (watchParentStdin) {
      for (const ev of STDIN_EVENTS) stdin.off?.(ev, onShutdown)
    }
  }
  const releaseLeaseOnce = () => {
    const release = releaseLease
    releaseLease = undefined
    if (release) {
      try { release() } catch {}
    }
  }
  const finishExit = (code) => {
    if (exited) return
    exited = true
    detachListeners()
    releaseLeaseOnce()
    exit(code)
  }
  const stopOnce = () => {
    if (keepAlive !== undefined) {
      clearKeepAlive(keepAlive)
      keepAlive = undefined
    }
    stopPromise ??= Promise.resolve()
      .then(() => runtime?.stop())
      .catch((err) => log(`stop error: ${err?.message ?? err}`))
    return stopPromise
  }
  function onShutdown() {
    if (stopping) return
    stopping = true
    stopAbort.abort()
    detachListeners()
    if (!runtime) {
      finishExit(0)
      return
    }
    void stopOnce().finally(() => finishExit(0))
  }

  for (const sig of SIGNALS) onSignal(sig, onShutdown)
  if (watchParentStdin) {
    for (const ev of STDIN_EVENTS) stdin.on(ev, onShutdown)
    stdin.resume?.()
    if (stdin.readableEnded || stdin.destroyed) {
      onShutdown()
      return
    }
  }

  async function registerStore() {
    for (let attempt = 0; self.store && !stopping; attempt++) {
      try {
        const release = registerActiveVersionFn(self.store, self.hash)
        releaseLease = release
        if (stopping) {
          releaseLeaseOnce()
          return
        }
        if (values['parent-stdin']) {
          rmSync(join(self.store, '.active', self.hash, `${ppid}-0000000000000000`), { force: true })
        }
        return
      } catch (err) {
        if (err?.code !== 'ERR_RUNTIME_STORE_BUSY' || attempt >= 600) throw err
        try {
          await delay(delayMs, undefined, { signal: stopAbort.signal })
        } catch (delayErr) {
          if (stopping || delayErr?.name === 'AbortError') return
          throw delayErr
        }
      }
    }
  }

  try {
    await registerStore()
  } catch (err) {
    if (!['EACCES', 'EROFS', 'EPERM'].includes(err?.code)) {
      if (stopping) {
        releaseLeaseOnce()
        return
      }
      stopping = true
      log(`active version lease: ${err?.message ?? err}`)
      finishExit(1)
      return
    }
    log(`active version lease: ${err?.message ?? err}`)
  }
  if (stopping) {
    releaseLeaseOnce()
    return
  }

  try {
    runtime = createRuntimeFn({
      dir: values['desktop-dir'] || env.ANTIGRAVITY_APP_DATA_DIR || undefined,
      socketPath: values.socket,
      instance: values.instance,
      runtime: values.runtime,
      launcher: values.launcher,
      name: values['display-name'],
      defaultModel: values.model,
      log,
    })
    await runtime.start()
    if (stopping) {
      await stopOnce()
      return
    }
    keepAlive = setKeepAlive()
  } catch (err) {
    if (stopping) {
      if (runtime) await stopOnce()
      else releaseLeaseOnce()
      return
    }
    stopping = true
    log(`failed to start: ${err?.message ?? err}`)
    if (runtime) await stopOnce()
    finishExit(1)
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  await runDesktopCompanion()
}
