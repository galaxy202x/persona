#!/usr/bin/env node
import { powerShell, powerShellEnvironment } from '../runtime-sdk/lib/powershell.js'
// The DSH companion (docs/integrations/dsh.md "When DSH is not running"): the Persona plugin lives in `dsh web`, so while DSH is not running
// Persona would see none of its sessions. This small resident process lists the recent sessions in DSH's store as
// offline and pages them, read-only. Sending to one runs the wake command (how this machine starts DSH: a launchd or
// systemd service, say) and hands the message over to the plugin once DSH runs; while it runs, the plugin's rows win.
//
//   node integrations/dsh/companion.mjs --dsh <DSH install or checkout> [--home <DSH_HOME>] [--wake '<command>']
//     [--runtime dsh-files] [--name DSH] [--socket <runtime.sock>]
//
// It reads with DSH's own session store (@deepseek-ai/dsh-session-persistence-jsonl) from that DSH. --wake has no
// default: without it a send is still handed over, and reaches DSH only if DSH is running.

import { spawn } from 'node:child_process'
import { existsSync, readFileSync, realpathSync, statSync } from 'node:fs'
import { createRequire } from 'node:module'
import { homedir } from 'node:os'
import { join, resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import { createDshFiles } from './lib/files.js'

const WAKE_TIMEOUT_MS = 30_000
const WAKE_KILL_GRACE_MS = 2_000
const SIGNALS = ['SIGTERM', 'SIGINT']

function arg(argv, name) {
  const i = argv.indexOf(`--${name}`)
  return i > 0 ? argv[i + 1] : undefined
}

/** An import from the DSH install: resolved from its CLI package (an npm install) or its checkout's base bundle. */
function dshImporter(dir) {
  const bases = [join(dir, 'package.json'), join(dir, 'apps', 'cli', 'package.json'), join(dir, 'packages', 'bundle', 'base', 'package.json')]
  return async (specifier) => {
    for (const base of bases.filter((b) => existsSync(b))) {
      try {
        return await import(pathToFileURL(createRequire(base).resolve(specifier)).href)
      } catch {
        // not resolvable from this base: the next one
      }
    }
    throw new Error(`${specifier} is not found under ${dir}: pass --dsh <the DSH install or a built checkout>`)
  }
}

export function createWakeCommand(wakeCommand, {
  timeoutMs = WAKE_TIMEOUT_MS,
  killGraceMs = WAKE_KILL_GRACE_MS,
  log = () => {},
} = {}) {
  if (!wakeCommand) return undefined
  return () => new Promise((done, fail) => {
    log('persona DSH companion: waking DSH')
    const windows = process.platform === 'win32'
    const shell = windows ? powerShell() : '/bin/sh'
    // Windows --wake is PowerShell source; Unix keeps its existing shell language.
    const args = windows ? ['-NoLogo', '-NoProfile', '-NonInteractive', '-Command', wakeCommand] : ['-c', wakeCommand]
    const child = spawn(shell, args, {
      stdio: 'ignore',
      detached: !windows,
      ...(windows ? { env: powerShellEnvironment(shell) } : {}),
    })
    let settled = false
    let timedOut = false
    let killTimer
    const signalWake = (signal) => {
      if (!windows && child.pid) {
        try {
          process.kill(-child.pid, signal)
          return
        } catch (err) {
          if (err?.code === 'ESRCH') return
        }
      }
      try {
        child.kill(signal)
      } catch {}
    }
    const finish = (err) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      clearTimeout(killTimer)
      err ? fail(err) : done()
    }
    const timer = setTimeout(() => {
      timedOut = true
      signalWake('SIGTERM')
      killTimer = setTimeout(() => {
        signalWake('SIGKILL')
        finish(new Error('the wake command timed out'))
      }, killGraceMs)
      killTimer.unref?.()
    }, timeoutMs)
    timer.unref?.()
    child.once('error', (err) => finish(err))
    child.once('exit', (code, signal) => {
      if (code === 0 && !timedOut) return finish()
      if (timedOut) return finish(new Error('the wake command timed out'))
      finish(new Error(`the wake command exited ${code ?? signal}`))
    })
  })
}

export async function runDshCompanion({
  argv = process.argv,
  env = process.env,
  importerFn = dshImporter,
  createFilesFn = createDshFiles,
  createWakeFn = createWakeCommand,
  log = (m) => console.error(m),
  exit = (code) => process.exit(code),
  onSignal = (sig, fn) => process.on(sig, fn),
  offSignal = (sig, fn) => process.off(sig, fn),
  setKeepAlive = () => setInterval(() => {}, 1 << 30),
  clearKeepAlive = (id) => clearInterval(id),
  pollMs = 50,
  persistenceTimeoutMs = 10_000,
} = {}) {
  const dshDir = arg(argv, 'dsh') || env.DSH_DIR
  if (!dshDir) {
    log('persona DSH companion: --dsh <DSH install or checkout> is required')
    exit(2)
    return
  }

  let alive
  let ctx
  let files
  let stopping = false
  let stopPromise
  let exited = false
  const stopAbort = new AbortController()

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
      .then(async () => {
        if (files) {
          try { await files.stop() } catch (err) { log(`persona DSH companion: stop error: ${err?.message ?? err}`) }
        }
        if (ctx) {
          try { await ctx.stop?.() } catch (err) { log(`persona DSH companion: context stop error: ${err?.message ?? err}`) }
        }
      })
    return stopPromise
  }
  function onShutdown() {
    if (stopping) return
    stopping = true
    stopAbort.abort()
    clearAlive()
    detachSignals()
    if (!files && !ctx) {
      finishExit(0)
      return
    }
    void stopOnce().finally(() => finishExit(0))
  }

  for (const sig of SIGNALS) onSignal(sig, onShutdown)

  const home = resolve(arg(argv, 'home') || env.DSH_HOME || join(homedir(), '.dsh'))
  const wakeCommand = arg(argv, 'wake')
  try {
    const imp = importerFn(resolve(dshDir))
    const { Context } = await imp('@deepseek-ai/cordis')
    if (stopping) return
    const Persistence = await imp('@deepseek-ai/dsh-session-persistence-jsonl')
    if (stopping) return
    ctx = new Context()
    ctx.plugin(Persistence, { root: join(home, 'sessions') })
    const persistence = await new Promise((done, fail) => {
      const start = Date.now()
      let timer
      const onAbort = () => {
        clearTimeout(timer)
        done(undefined)
      }
      if (stopAbort.signal.aborted) {
        done(undefined)
        return
      }
      stopAbort.signal.addEventListener('abort', onAbort, { once: true })
      const cleanup = () => {
        clearTimeout(timer)
        stopAbort.signal.removeEventListener('abort', onAbort)
      }
      const look = () => {
        if (stopping || stopAbort.signal.aborted) {
          cleanup()
          done(undefined)
          return
        }
        const p = ctx.get('sessionPersistence')
        if (p) {
          cleanup()
          done(p)
          return
        }
        if (Date.now() - start > persistenceTimeoutMs) {
          cleanup()
          fail(new Error('DSH\'s session store did not load'))
          return
        }
        timer = setTimeout(look, pollMs)
      }
      look()
    })
    if (stopping || !persistence) {
      if (stopping) await stopOnce()
      return
    }

    files = createFilesFn({
      persistence,
      readJson: (path) => {
        try {
          return JSON.parse(readFileSync(path, 'utf8'))
        } catch {
          return undefined // missing, or being rewritten by DSH: read again next time
        }
      },
      mtime: (path) => {
        try {
          return statSync(path).mtimeMs
        } catch {
          return undefined // gone since it was listed
        }
      },
      wake: createWakeFn(wakeCommand, { log }),
      log,
    }, { home, runtime: arg(argv, 'runtime') || undefined, name: arg(argv, 'name') || undefined, socketPath: arg(argv, 'socket') || undefined })
    await files.start()
    if (stopping) {
      await stopOnce()
      return
    }
    // The SDK's timers do not hold a process; this one is only the runtime.
    alive = setKeepAlive()
    log(`persona DSH companion: listing the sessions in ${join(home, 'sessions')}`)
  } catch (err) {
    if (stopping) {
      if (files || ctx) await stopOnce()
      return
    }
    stopping = true
    log(`persona DSH companion: failed to start: ${err?.message ?? err}`)
    if (files || ctx) await stopOnce()
    finishExit(1)
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  await runDshCompanion()
}
