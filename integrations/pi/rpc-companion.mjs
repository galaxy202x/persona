#!/usr/bin/env node
// Headless Persona RPC companion for the Pi coding agent.
//
//   node integrations/pi/rpc-companion.mjs [options]
//
// The companion keeps a pool of independent `pi --mode rpc` worker processes,
// speaks the Persona runtime protocol over the hub socket, and exposes the
// same session API as the built-in Agent runtimes. With the LLM proxy enabled
// (the default), model credentials stay in this parent process: child Pi
// processes receive only per-epoch loopback proxy keys and a one-shot bootstrap
// file. In direct mode (useLlmProxy:false), each worker receives only the
// environment variable references and provider headers of its selected
// provider, and switching providers retires and rebuilds the worker.

import { existsSync, readFileSync, realpathSync } from 'node:fs'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { createPiRpcCompanion, defaultDataDir } from './lib/rpc/index.js'
import {
  loadProviderConfig,
  normalizeProviderConfig,
  buildLauncherModels,
} from './lib/rpc/models.js'
import { defaultSocketPath } from '../runtime-sdk/index.js'

const KEEP_ALIVE_INTERVAL_MS = 60_000

const HELP_TEXT = `Usage: rpc-companion.mjs [options]

Options:
  --socket <path>          Persona runtime socket (default: ${defaultSocketPath()})
  --data-dir <path>        Companion state directory (default: ~/.persona/pi-companion)
  --config <path>          Required JSON config file
  --config-optional <path> JSON config file that may be absent
  --models-file <path>     Standard models.json provider catalog
                           (default: ~/.pi/agent/models.json; absence is allowed)
  --default-model <id>     Default provider/model id (e.g. alpha-provider/alpha-model)
  --runtime <id>           Runtime identity reported to the hub (advanced override)
  --launcher <name>        Launcher name reported to the hub (advanced override)
  --pi-cli <path>          Path to the Pi CLI entry (dist/bundle/cli.js)
  --bwrap-bin <path>       Path to the bubblewrap binary for OS read-only sandboxing
  -h, --help               Show this help and exit
`

function parseArgs(argv) {
  const args = {
    socket: process.env.PI_COMPANION_SOCKET || '',
    dataDir: process.env.PI_COMPANION_DATA_DIR || '',
    config: process.env.PI_COMPANION_CONFIG || '',
    configOptional: process.env.PI_COMPANION_CONFIG_OPTIONAL || '',
    modelsFile: process.env.PI_COMPANION_MODELS_FILE || '',
    defaultModel: process.env.PI_COMPANION_DEFAULT_MODEL || '',
    runtime: '',
    launcher: '',
    piCli: process.env.PERSONA_PI_CLI || '',
    bwrapBin: process.env.PERSONA_PI_BWRAP_BIN || '',
  }

  for (let i = 2; i < argv.length; i += 1) {
    const arg = argv[i]
    const takeValue = (flag) => {
      const inline = arg.startsWith(`${flag}=`) ? arg.slice(flag.length + 1) : null
      if (inline !== null) return inline
      const next = argv[i + 1]
      if (next === undefined || next.startsWith('--')) {
        throw new Error(`${flag} requires a value`)
      }
      i += 1
      return next
    }
    if (arg === '--help' || arg === '-h') {
      args.help = true
    } else if (arg === '--socket' || arg.startsWith('--socket=')) {
      args.socket = takeValue('--socket')
    } else if (arg === '--data-dir' || arg.startsWith('--data-dir=')) {
      args.dataDir = takeValue('--data-dir')
    } else if (arg === '--config' || arg.startsWith('--config=')) {
      args.config = takeValue('--config')
    } else if (arg === '--config-optional' || arg.startsWith('--config-optional=')) {
      args.configOptional = takeValue('--config-optional')
    } else if (arg === '--models-file' || arg.startsWith('--models-file=')) {
      args.modelsFile = takeValue('--models-file')
    } else if (arg === '--default-model' || arg.startsWith('--default-model=')) {
      args.defaultModel = takeValue('--default-model')
    } else if (arg === '--runtime' || arg.startsWith('--runtime=')) {
      args.runtime = takeValue('--runtime')
    } else if (arg === '--launcher' || arg.startsWith('--launcher=')) {
      args.launcher = takeValue('--launcher')
    } else if (arg === '--pi-cli' || arg.startsWith('--pi-cli=')) {
      args.piCli = takeValue('--pi-cli')
    } else if (arg === '--bwrap-bin' || arg.startsWith('--bwrap-bin=')) {
      args.bwrapBin = takeValue('--bwrap-bin')
    } else {
      throw new Error(`unknown argument: ${arg}`)
    }
  }
  return args
}

function loadJsonConfig(path, { optional = false } = {}) {
  if (!path) return {}
  if (optional && !existsSync(path)) return {}
  let raw
  try {
    raw = readFileSync(path, 'utf8')
  } catch (err) {
    const wrapped = new Error(`cannot read config file ${path}: ${err?.message || err}`)
    wrapped.code = 'config_unreadable'
    throw wrapped
  }
  let parsed
  try {
    parsed = JSON.parse(raw)
  } catch (error) {
    const errorType = error?.name === 'SyntaxError' ? 'SyntaxError' : 'JSON parse error'
    throw new Error(`invalid JSON in config file ${path}: ${errorType}`)
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error(`invalid config file: ${path} must contain a JSON object`)
  }
  return parsed
}

// Build the runtime configuration from file config, CLI flags and the standard
// models.json catalog. A missing default models.json starts with an empty
// catalog, while a missing explicit --models-file path is an error. A session
// that explicitly names a model absent from the catalog is rejected with
// bad_request; the resolved default model id is used only when no model is named.
export async function buildCliConfig(args, fileConfig = {}) {
  const dataDir = args.dataDir || fileConfig.dataDir || defaultDataDir()
  const socketPath = args.socket || fileConfig.socketPath || defaultSocketPath()
  const modelsFile = args.modelsFile || fileConfig.modelsFile || ''

  const providerConfig = fileConfig.providerConfig
    ? normalizeProviderConfig(fileConfig.providerConfig)
    : loadProviderConfig(modelsFile ? { modelsFile } : {})

  const cliDefaultModel = args.defaultModel || fileConfig.defaultModel || ''
  const launcherModels = buildLauncherModels(providerConfig, {
    defaultModel: cliDefaultModel || undefined,
  })
  const defaultModel = cliDefaultModel
    || (launcherModels.find((model) => model.default)?.id)
    || launcherModels[0]?.id
    || ''

  const log = fileConfig.log || ((...parts) => console.error('[pi-rpc-companion]', ...parts))

  return {
    ...fileConfig,
    dataDir,
    socketPath,
    bridgeSocketPath: fileConfig.bridgeSocketPath || join(dataDir, 'bridge', 'bridge.sock'),
    modelsFile: modelsFile || undefined,
    providerConfig,
    defaultModel,
    launcherModels,
    runtime: args.runtime || fileConfig.runtime || undefined,
    launcher: args.launcher || fileConfig.launcher || undefined,
    piCli: args.piCli || fileConfig.piCli || undefined,
    bwrapBin: args.bwrapBin || fileConfig.bwrapBin || undefined,
    log,
  }
}

function isDirectEntry(argv1, moduleUrl) {
  if (!argv1) return false
  if (pathToFileURL(argv1).href === moduleUrl) return true
  try {
    return pathToFileURL(realpathSync(argv1)).href === moduleUrl
  } catch {
    return false
  }
}

export async function main(argv = process.argv, options = {}) {
  const invokedDirectly = isDirectEntry(process.argv[1], import.meta.url)
  // A real CLI daemon must stay alive even while the runtime socket is absent
  // and the SDK's reconnect timers are unref'd. Programmatic callers (tests)
  // default to a detached timer so importing/calling main() never pins the loop.
  const keepAlive = options.keepAlive ?? invokedDirectly

  const args = parseArgs(argv)
  if (args.help) {
    process.stdout.write(`${HELP_TEXT}\n`)
    return 0
  }

  const optionalConfig = loadJsonConfig(args.configOptional, { optional: true })
  const requiredConfig = loadJsonConfig(args.config)
  const fileConfig = { ...optionalConfig, ...requiredConfig }
  const config = await buildCliConfig(args, fileConfig)

  const companion = createPiRpcCompanion(config)

  const keepAliveTimer = setInterval(() => {}, KEEP_ALIVE_INTERVAL_MS)
  if (keepAlive !== true && typeof keepAliveTimer.unref === 'function') {
    keepAliveTimer.unref()
  }

  let shuttingDown = false
  const onSigint = () => void shutdown('SIGINT')
  const onSigterm = () => void shutdown('SIGTERM')

  const cleanupProcessHooks = () => {
    clearInterval(keepAliveTimer)
    process.off('SIGINT', onSigint)
    process.off('SIGTERM', onSigterm)
  }

  const originalStop = companion.stop.bind(companion)
  companion.stop = async (...stopArgs) => {
    cleanupProcessHooks()
    return await originalStop(...stopArgs)
  }

  const shutdown = async (signal) => {
    if (shuttingDown) return
    shuttingDown = true
    cleanupProcessHooks()
    config.log?.(`received ${signal}, shutting down`)
    try {
      await companion.stop()
    } finally {
      process.exit(0)
    }
  }
  process.on('SIGINT', onSigint)
  process.on('SIGTERM', onSigterm)

  return companion
}

if (isDirectEntry(process.argv[1], import.meta.url)) {
  main().catch((err) => {
    console.error('[pi-rpc-companion] fatal:', err?.stack || err)
    process.exit(1)
  })
}
