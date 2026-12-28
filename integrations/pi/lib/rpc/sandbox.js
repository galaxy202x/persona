import { accessSync, constants, existsSync, realpathSync } from 'node:fs'
import { spawnSync, execFileSync } from 'node:child_process'
import { resolve, relative, isAbsolute, dirname, join } from 'node:path'

export const READONLY_TOOLS = ['read', 'grep', 'find', 'ls', 'persona_rt__*']

export const READONLY_PROFILE = 'bwrap-readonly'

export const REDACTED_VALUE = '[REDACTED]'

const RUNTIME_ENV_NAMES = [
  'PATH',
  'HOME',
  'USER',
  'LOGNAME',
  'LANG',
  'LANGUAGE',
  'LC_ALL',
  'LC_CTYPE',
  'LC_MESSAGES',
  'TMPDIR',
  'TZ',
  'NODE_EXTRA_CA_CERTS',
  'SSL_CERT_FILE',
  'SSL_CERT_DIR',
]

const SENSITIVE_NAME_PATTERN = /(KEY|TOKEN|SECRET|PASSWORD|CREDENTIAL)/i

export function isSensitiveEnvName(name) {
  if (typeof name !== 'string') return false
  // *_FILE variables carry a credential *path*, not the secret itself.
  if (/_FILE$/i.test(name)) return false
  return SENSITIVE_NAME_PATTERN.test(name)
}

function isExecutableFile(path) {
  if (typeof path !== 'string' || path.length === 0) return false
  try {
    accessSync(path, constants.X_OK)
    return true
  } catch {
    return false
  }
}

function findOnPath(name, env = process.env) {
  const pathVar = typeof env.PATH === 'string' ? env.PATH : ''
  for (const dir of pathVar.split(delimiter()).filter(Boolean)) {
    const candidate = join(dir, name)
    if (isExecutableFile(candidate)) return candidate
  }
  return null
}

function delimiter() {
  return process.platform === 'win32' ? ';' : ':'
}

export function resolveDefaultNodeBin() {
  return process.execPath
}

export function resolveDefaultBwrapBin(env = process.env) {
  const configured = typeof env.PERSONA_PI_BWRAP_BIN === 'string' ? env.PERSONA_PI_BWRAP_BIN.trim() : ''
  if (configured) return configured
  return findOnPath('bwrap', env) ?? 'bwrap'
}

function piPackageFromDir(packageDir) {
  if (!packageDir) return ''
  for (const relativeCli of ['dist/bundle/cli.js', 'dist/cli.js']) {
    const candidate = join(packageDir, relativeCli)
    if (existsSync(candidate)) return candidate
  }
  return ''
}

function piPackageDirFromBin(binPath) {
  let current = dirname(binPath)
  while (true) {
    const packageJson = join(current, 'package.json')
    if (existsSync(packageJson) && current.endsWith(join('@earendil-works', 'pi-coding-agent'))) {
      return current
    }
    const parent = dirname(current)
    if (parent === current) break
    current = parent
  }
  return ''
}

function npmGlobalPiCli(env, options = {}) {
  if (typeof options.npmGlobalRoot === 'string' && options.npmGlobalRoot.trim()) {
    return piPackageFromDir(join(options.npmGlobalRoot.trim(), '@earendil-works', 'pi-coding-agent'))
  }
  if (options.skipNpmGlobal === true || options.disableNpmGlobal === true
    || options.includeNpmGlobal === false) {
    return ''
  }
  let root
  try {
    root = execFileSync('npm', ['root', '-g'], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
      timeout: 5000,
      env,
    }).trim()
  } catch {
    return ''
  }
  return piPackageFromDir(join(root, '@earendil-works', 'pi-coding-agent'))
}

export function resolveDefaultPiCli(env = process.env, options = {}) {
  const configuredCli = typeof env.PERSONA_PI_CLI === 'string' ? env.PERSONA_PI_CLI.trim() : ''
  if (configuredCli) return configuredCli

  if (typeof env.PI_PACKAGE_DIR === 'string' && env.PI_PACKAGE_DIR.trim()) {
    const fromPackageDir = piPackageFromDir(env.PI_PACKAGE_DIR.trim())
    if (fromPackageDir) return fromPackageDir
  }

  const onPath = findOnPath('pi', env)
  if (onPath) {
    let realBin = onPath
    try {
      realBin = realpathSync(onPath)
    } catch {
      // keep the PATH-resolved path
    }
    if (realBin.endsWith('cli.js') && existsSync(realBin)) return realBin
    const packageDir = piPackageDirFromBin(realBin)
    const fromPackage = piPackageFromDir(packageDir)
    if (fromPackage) return fromPackage
  }

  return npmGlobalPiCli(env, options)
}

function resolveExecutable(command, env = process.env) {
  if (!command) return null
  if (isAbsolute(command) || command.includes('/') || command.includes('\\')) {
    return isExecutableFile(command) ? command : null
  }
  return findOnPath(command, env)
}

export function probeBwrap(bwrapBin = resolveDefaultBwrapBin(), options = {}) {
  const bin = resolveExecutable(bwrapBin)
  if (!bin) {
    return { ok: false, error: `bwrap binary is missing or not executable: ${bwrapBin}` }
  }

  // Probe children never inherit provider keys or other non-allowlisted vars.
  const probeEnv = buildCleanEnv({}, { stripGatewayKeys: true })

  let versionResult
  try {
    versionResult = spawnSync(bin, ['--version'], {
      encoding: 'utf8',
      timeout: 5000,
      env: probeEnv,
    })
  } catch (error) {
    return { ok: false, error: String(error?.message || error) }
  }
  if (versionResult.error) {
    return { ok: false, error: versionResult.error.message }
  }
  if (versionResult.status !== 0) {
    return { ok: false, error: (versionResult.stderr || versionResult.stdout || 'bwrap --version failed').trim() }
  }
  const output = `${versionResult.stdout || ''}${versionResult.stderr || ''}`
  const match = output.match(/(\d+\.\d+\.\d+)/)
  const version = match ? match[1] : undefined

  // A passing --version only proves the binary runs. Actually enter a minimal
  // sandbox (namespaces + read-only root + fresh /tmp + proc/dev) and execute a
  // no-side-effect probe so a broken userns/mount setup is detected.
  const probeBin = options.probeBin ?? (isExecutableFile('/bin/true') ? '/bin/true' : null)
  const probeArgs = [
    '--ro-bind', '/', '/',
    '--tmpfs', '/tmp',
    '--proc', '/proc',
    '--dev', '/dev',
    '--unshare-all',
    '--share-net',
    '--',
  ]
  if (probeBin) {
    probeArgs.push(probeBin)
  } else {
    probeArgs.push(options.nodeBin ?? resolveDefaultNodeBin(), '-e', '')
  }

  let sandboxResult
  try {
    sandboxResult = spawnSync(bin, probeArgs, {
      encoding: 'utf8',
      timeout: 10000,
      env: probeEnv,
    })
  } catch (error) {
    return { ok: false, version, error: `bwrap sandbox probe failed: ${String(error?.message || error)}` }
  }
  if (sandboxResult.error) {
    return { ok: false, version, error: `bwrap sandbox probe failed: ${sandboxResult.error.message}` }
  }
  if (sandboxResult.status !== 0) {
    const detail = (sandboxResult.stderr || sandboxResult.stdout || 'sandbox probe exited non-zero').trim()
    return {
      ok: false,
      version,
      error: `bwrap sandbox probe failed (exit ${sandboxResult.status}): ${detail.slice(0, 500)}`,
    }
  }

  return { ok: true, version }
}

export function buildCleanEnv(extraEnv = {}, options = {}) {
  const {
    allowedProviderEnvNames = [],
    allProviderEnvNames = [],
    stripGatewayKeys = false,
  } = options ?? {}

  // Pi must never phone home for telemetry/version checks inside the companion.
  // Defaults first; the allowlisted parent environment may fill its own keys;
  // explicit extraEnv (highest priority) always wins for non-credential keys.
  const env = {
    PI_OFFLINE: '1',
    PI_TELEMETRY: '0',
    PI_SKIP_VERSION_CHECK: '1',
  }
  for (const name of RUNTIME_ENV_NAMES) {
    if (process.env[name] !== undefined) env[name] = process.env[name]
  }

  const allowed = new Set(allowedProviderEnvNames)
  const providerNames = new Set(allProviderEnvNames)

  // Minimize provider credentials to the names this provider references. When
  // the parent runs a local gateway proxy that injects the real keys itself,
  // strip every declared provider name wholesale so none can reach Pi or its
  // shell environment.
  if (!stripGatewayKeys) {
    for (const name of providerNames) {
      if (allowed.has(name) && process.env[name] !== undefined) {
        env[name] = process.env[name]
      }
    }
  }

  for (const [key, value] of Object.entries(extraEnv ?? {})) {
    if (value === undefined || value === null) continue
    if (providerNames.has(key)) {
      if (stripGatewayKeys || !allowed.has(key)) continue
    } else if (stripGatewayKeys && isSensitiveEnvName(key)) {
      continue
    }
    env[key] = String(value)
  }
  return env
}

function buildPiArgs(opts) {
  const {
    sessionDir,
    sessionId,
    sessionFile,
    bridgePath,
    provider,
    modelId,
    thinking,
    readonly = false,
    enforceReadonly = false,
  } = opts

  const args = [
    '--mode', 'rpc',
    '--session-dir', sessionDir,
    '--no-extensions',
    '--no-mcp',
    '-e', bridgePath,
    '--provider', provider,
    '--model', modelId,
  ]

  if (thinking) args.push('--thinking', thinking)
  if (sessionFile) {
    args.push('--session', sessionFile)
  } else if (sessionId) {
    args.push('--session-id', sessionId)
  }

  if (readonly === true || enforceReadonly === true) {
    args.push('--tools', READONLY_TOOLS.join(','))
  }

  return args
}

function canonicalPath(path) {
  try {
    return realpathSync(path)
  } catch {
    return resolve(path)
  }
}

function isPathWithin(childPath, parentPath) {
  const child = canonicalPath(childPath)
  const parent = canonicalPath(parentPath)
  if (child === parent) return true
  const rel = relative(parent, child)
  return rel !== '' && !rel.startsWith('..') && !isAbsolute(rel)
}

export function resolveTmpSubdirectoryBind(spawnCwd, tmpDir = '/tmp') {
  const realTmp = canonicalPath(tmpDir)
  const realCwd = canonicalPath(spawnCwd)
  if (realCwd === realTmp) return null
  const rel = relative(realTmp, realCwd)
  if (rel === '' || rel.startsWith('..') || isAbsolute(rel)) return null
  return realCwd
}

// Scrub a spawn spec for logs/errors: secret env values and any legacy
// --setenv NAME VALUE pairs / literal secret tokens in argv are replaced.
// The returned object is a copy; the input spec is never mutated.
export function redactSpawnSpec(spec) {
  if (spec === null || typeof spec !== 'object') return spec

  const secretValues = []
  const envEntries = Object.entries(spec.env ?? {})
  for (const [key, value] of envEntries) {
    if (isSensitiveEnvName(key) && typeof value === 'string' && value.length > 0) {
      secretValues.push(value)
    }
  }

  const redactedArgIndices = new Set()
  if (Array.isArray(spec.args)) {
    for (let i = 0; i < spec.args.length; i += 1) {
      // Legacy form: --setenv SENSITIVE_NAME VALUE
      if (spec.args[i] === '--setenv' && i + 2 < spec.args.length) {
        const name = spec.args[i + 1]
        if (typeof name === 'string' && isSensitiveEnvName(name)) {
          const val = spec.args[i + 2]
          if (typeof val === 'string' && val.length > 0) secretValues.push(val)
          redactedArgIndices.add(i + 2)
        }
      }
    }
  }

  const uniqueSecrets = [...new Set(secretValues)].sort((a, b) => b.length - a.length)
  const secretRe = uniqueSecrets.length > 0
    ? new RegExp(uniqueSecrets.map((s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')).join('|'), 'g')
    : null
  const scrub = (text) => (secretRe ? text.replace(secretRe, () => REDACTED_VALUE) : text)

  const env = {}
  for (const [key, value] of envEntries) {
    if (isSensitiveEnvName(key) && typeof value === 'string' && value.length > 0) {
      env[key] = REDACTED_VALUE
    } else if (typeof value === 'string' && value.length > 0) {
      env[key] = scrub(value)
    } else {
      env[key] = value
    }
  }

  let args = spec.args
  if (Array.isArray(spec.args)) {
    args = spec.args.map((token, i) => {
      if (redactedArgIndices.has(i)) return REDACTED_VALUE
      return typeof token === 'string' ? scrub(token) : token
    })
  }

  return { ...spec, env, args }
}

export function buildPiSpawnSpec(opts = {}) {
  const {
    cwd,
    sessionDir,
    sessionId,
    sessionFile,
    agentDir,
    bridgePath,
    provider,
    modelId,
    thinking,
    readonly = false,
    enforceReadonly = false,
    bridgeSocketPath,
    bridgeToken,
    bridgeTokenFile,
    personaSessionId,
    nodeBin = resolveDefaultNodeBin(),
    piCli = resolveDefaultPiCli(),
    bwrapBin = resolveDefaultBwrapBin(),
    extraEnv = {},
    stripGatewayKeys = false,
    allowedProviderEnvNames = [],
    allProviderEnvNames = [],
  } = opts

  const readOnlyMode = readonly === true || enforceReadonly === true
  const piArgs = buildPiArgs(opts)

  const spawnCwd = cwd ?? process.cwd()

  // Credentials travel via the spawn env option only. They are NEVER placed
  // in bwrap argv (e.g. --setenv), which would expose them in /proc/<pid>/cmdline.
  const env = buildCleanEnv(extraEnv, {
    allowedProviderEnvNames,
    allProviderEnvNames,
    stripGatewayKeys,
  })
  if (agentDir) env.PI_CODING_AGENT_DIR = agentDir
  if (readOnlyMode) env.PERSONA_PI_READONLY = '1'
  if (bridgeSocketPath) env.PERSONA_PI_BRIDGE_SOCK = bridgeSocketPath
  if (bridgeTokenFile) {
    const resolvedTokenFile = resolve(spawnCwd, bridgeTokenFile)
    env.PERSONA_PI_BRIDGE_TOKEN_FILE = resolvedTokenFile
  } else if (bridgeToken) {
    env.PERSONA_PI_BRIDGE_TOKEN = bridgeToken
  }
  if (personaSessionId) env.PERSONA_PI_SESSION_ID = personaSessionId

  if (!readOnlyMode) {
    return {
      command: nodeBin,
      args: [piCli, ...piArgs],
      cwd: spawnCwd,
      env,
      sandboxed: false,
      writeProfile: null,
    }
  }

  const probe = probeBwrap(bwrapBin)
  if (!probe.ok) {
    if (enforceReadonly === true) {
      const error = new Error(
        `Enforced read-only requires a usable bwrap sandbox but it is unavailable: ${probe.error}`,
      )
      error.code = 'readonly_unsupported'
      throw error
    }
    return {
      command: nodeBin,
      args: [piCli, ...piArgs],
      cwd: spawnCwd,
      env,
      sandboxed: false,
      writeProfile: null,
    }
  }

  const bwrapArgs = [
    '--ro-bind', '/', '/',
    '--tmpfs', '/tmp',
    '--proc', '/proc',
    '--dev', '/dev',
    '--unshare-all',
    '--share-net',
    '--die-with-parent',
  ]

  // /tmp is a fresh empty tmpfs inside the sandbox. Never re-bind the host
  // /tmp onto it: that would expose the whole host /tmp. Only a concrete
  // /tmp/<workspace> subdirectory is bound, after path normalization so forms
  // like /tmp/.. or /tmp/foo/.. cannot smuggle the parent directory.
  const tmpBind = resolveTmpSubdirectoryBind(spawnCwd)
  if (tmpBind) {
    bwrapArgs.push('--ro-bind', tmpBind, tmpBind)
  }

  if (sessionDir) bwrapArgs.push('--bind', sessionDir, sessionDir)
  if (agentDir) bwrapArgs.push('--bind', agentDir, agentDir)
  if (bridgeSocketPath) {
    bwrapArgs.push('--ro-bind', bridgeSocketPath, bridgeSocketPath)
  }
  if (bridgeTokenFile) {
    const tokenFile = env.PERSONA_PI_BRIDGE_TOKEN_FILE
    const coveredByBind = [sessionDir, agentDir].some(
      (dir) => dir && isPathWithin(tokenFile, dir),
    )
    if (!coveredByBind) {
      bwrapArgs.push('--ro-bind', tokenFile, tokenFile)
    }
  }

  // No --setenv here: the cleaned env object is passed to spawn() and bwrap
  // inherits it (without --clearenv). Keeping secrets out of argv is what keeps
  // /proc/<bwrap-pid>/cmdline clean.
  bwrapArgs.push('--', nodeBin, piCli, ...piArgs)

  return {
    command: bwrapBin,
    args: bwrapArgs,
    cwd: spawnCwd,
    env,
    sandboxed: true,
    writeProfile: READONLY_PROFILE,
  }
}
