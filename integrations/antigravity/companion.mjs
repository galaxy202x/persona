#!/usr/bin/env node
import './lib/prompt-order.js'
import { supervisedNativeProxy } from './lib/required-proxy.js'
import { readFileSync, realpathSync, rmSync } from 'node:fs'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { parseArgs } from 'node:util'
import { setTimeout as delay } from 'node:timers/promises'
import { registerActiveVersion, selfPackage } from '../runtime-sdk/index.js'
import { mediaGuardPath, nodeProgram } from './lib/compat.js'
import { installMediaGuard } from './lib/media-guard.js'
import { createAgyRuntime } from './lib/runtime.js'
import { defaultAgyBin, probeRemoteAgent, remoteAcpArgs, remoteInstanceOptions, remoteProject } from './lib/remote-agent.js'

const SIGNALS = ['SIGTERM', 'SIGINT']
const STDIN_EVENTS = ['end', 'close', 'error']

export async function runCompanion({
  argv = process.argv,
  env = process.env,
  stdin = process.stdin,
  ppid = process.ppid,
  self = selfPackage(import.meta.url, 'persona-antigravity-runtime'),
  probeRemoteAgentFn = probeRemoteAgent,
  registerActiveVersionFn = registerActiveVersion,
  installMediaGuardFn = installMediaGuard,
  createRuntimeFn,
  log: logOverride,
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
      'agy-dir': { type: 'string' },
      'agy-bin': { type: 'string' },
      'native-proxy-file': { type: 'string' },
      'personad-bin': { type: 'string' },
      instance: { type: 'string' },
      runtime: { type: 'string' },
      launcher: { type: 'string' },
      'display-name': { type: 'string' },
      prefix: { type: 'string' },
      'assistant-for': { type: 'string' },
      'remote-agent': { type: 'boolean' },
      'remote-project': { type: 'string' },
      'parent-stdin': { type: 'boolean' },
      'companion-source': { type: 'string' },
      source: { type: 'string' },
    },
    strict: false,
  })

  const remoteAgent = values['remote-agent'] === true
  const rtId = (values.runtime || '').trim() || (remoteAgent ? 'agy-remote' : 'agy')
  const label = (values['display-name'] || '').trim() || (remoteAgent ? 'Antigravity Remote' : 'Antigravity')
  const log = logOverride ?? ((msg) => process.stderr.write(`${new Date().toISOString()} persona-${rtId}: ${msg}\n`))

  let alive
  let runtime
  let releaseLease
  let stopping = false
  let exited = false
  const stopAbort = new AbortController()
  const watchParentStdin = Boolean(values['parent-stdin'] && stdin && !stdin.isTTY)

  const detachListeners = () => {
    for (const sig of SIGNALS) offSignal(sig, stopCompanion)
    if (watchParentStdin) {
      for (const ev of STDIN_EVENTS) stdin.off?.(ev, stopCompanion)
    }
  }
  const finishExit = (code) => {
    if (exited) return
    exited = true
    detachListeners()
    try { releaseLease?.() } catch {}
    releaseLease = undefined
    exit(code)
  }
  function stopCompanion() {
    if (stopping) return
    stopping = true
    stopAbort.abort()
    if (alive !== undefined) {
      clearKeepAlive(alive)
      alive = undefined
    }
    detachListeners()
    if (!runtime) {
      finishExit(0)
      return
    }
    Promise.resolve()
      .then(() => runtime.stop())
      .catch((err) => log(`stop error: ${err?.message ?? err}`))
      .finally(() => finishExit(0))
  }

  for (const sig of SIGNALS) onSignal(sig, stopCompanion)
  if (watchParentStdin) {
    for (const ev of STDIN_EVENTS) stdin.on(ev, stopCompanion)
    stdin.resume?.()
    if (stdin.readableEnded || stdin.destroyed) {
      stopCompanion()
      return
    }
  }

  let remote
  if (remoteAgent) {
    try {
      remoteProject(values['remote-project'])
      remote = remoteInstanceOptions({
        runtime: values.runtime,
        launcher: values.launcher,
        displayName: values['display-name'],
        prefix: values.prefix,
        agyDir: values['agy-dir'],
      })
    } catch (err) {
      log(err.message)
      finishExit(2)
      return
    }
    const probe = await probeRemoteAgentFn({ agyBin: values['agy-bin'] || defaultAgyBin(), signal: stopAbort.signal })
    if (stopping) return
    if (probe.state !== 'supported') {
      log(`remote agent ${probe.state}: ${probe.detail}`)
      finishExit(2)
      return
    }
    try {
      remote.agyArgs = remoteAcpArgs({ project: values['remote-project'], projectFlag: probe.project })
    } catch (err) {
      log(err.message)
      finishExit(2)
      return
    }
    log(`remote agent: ${probe.detail}`)
  } else if (values['remote-project'] !== undefined) {
    log('--remote-project needs --remote-agent')
    finishExit(2)
    return
  }

  async function registerStore() {
    for (let attempt = 0; self.store && !stopping; attempt++) {
      try {
        const release = registerActiveVersionFn(self.store, self.hash)
        if (argv.includes('--parent-stdin')) {
          rmSync(join(self.store, '.active', self.hash, `${ppid}-0000000000000000`), { force: true })
        }
        return release
      } catch (err) {
        if (err.code !== 'ERR_RUNTIME_STORE_BUSY' || attempt >= 600) throw err
        try {
          await delay(delayMs, undefined, { signal: stopAbort.signal })
        } catch (delayErr) {
          if (stopping || delayErr?.name === 'AbortError') return undefined
          throw delayErr
        }
      }
    }
    return undefined
  }

  try {
    releaseLease = await registerStore()
  } catch (err) {
    if (!['EACCES', 'EROFS', 'EPERM'].includes(err.code)) throw err
    log(`active version lease: ${err.message}`)
  }
  if (stopping) {
    try { releaseLease?.() } catch {}
    releaseLease = undefined
    return
  }

  const personadBin = nodeProgram(homedir(), { personadBin: values['personad-bin'] })
  if (!personadBin) {
    log('no Persona node program (personad, persona-node or --personad-bin): chats require the node program to use Persona tools')
  }

  const runtimeFactory = createRuntimeFn ?? ((opts) => createAgyRuntime({
    ...opts,
  }))
  runtime = runtimeFactory({
    verifyPersonaMcp: !remoteAgent,
    nativeProxy: supervisedNativeProxy(values['native-proxy-file']),
    credentialKeychain: true,
    companionSource: values['companion-source'] ?? values.source ?? (values['parent-stdin'] ? 'builtin' : 'external'),
    companionHash: self.hash,
    companionVersion: JSON.parse(readFileSync(new URL('./package.json', import.meta.url), 'utf8')).version,
    socketPath: values.socket || undefined,
    agyDir: values['agy-dir'] || undefined,
    agyBin: values['agy-bin'] || undefined,
    personadBin: personadBin || undefined,
    instance: values.instance || undefined,
    runtime: values.runtime || undefined,
    launcher: values.launcher || undefined,
    displayName: values['display-name'] || undefined,
    prefix: values.prefix || undefined,
    assistantFor: values['assistant-for'] || undefined,
    ...remote,
    compatProbe: true,
    log,
    update: self.store && !argv.includes('--no-update') ? {
      name: self.name,
      hash: self.hash,
      store: self.store,
      exit: (hash) => {
        log(`${hash.slice(0, 12)} installed; exiting for the supervisor to start it`)
        stopCompanion()
      },
    } : undefined,
  })
  if (stopping) {
    stopCompanion()
    return
  }

  runtime.start()
  if (!remoteAgent && !argv.includes('--no-media-guard')) {
    const agyDir = values['agy-dir'] || env.ANTIGRAVITY_CLI_CONFIG_DIR || join(homedir(), '.gemini', 'antigravity-cli')
    const dir = installMediaGuardFn({ agyDir, script: mediaGuardPath(), log })
    if (dir) log(`media guard: ${dir}`)
  }
  if (!stopping) {
    alive = setKeepAlive()
    log(`started ${label} (${rtId}) runtime for Persona`)
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  await runCompanion()
}
