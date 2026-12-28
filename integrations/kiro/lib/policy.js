import { createHash, randomBytes } from 'node:crypto'
import { lstatSync, mkdirSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { basename, dirname, isAbsolute, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { askingCopy } from './agentcopy.js'
import { RpcError } from '../../runtime-sdk/index.js'

// Kiro has no system-prompt channel over ACP, but it reads agent configs (the ACP "modes") once
// when the process starts. A supervised conversation gets its own agent: a complete copy of the
// user's default agent whose prompt ends with the policy, started with `--agent <name>`.
// Agents can only be read from the global directory or the worker's cwd, and the cwd is the
// assistant directory every conversation shares, so the copies live in ~/.kiro/agents.
export const SUPERVISION_ERROR_CODE = 'assistant_supervision_runtime'
export const POLICY_AGENT_PREFIX = 'persona-sup-'
export const POLICY_HEADING = '# Persona supervision policy'
export const DEFAULT_POLICY_MAX_AGE_MS = 7 * 24 * 60 * 60_000
const TEMP_MAX_AGE_MS = 24 * 60 * 60_000
const META_SUFFIX = '.meta'
const SAFE_SESSION_ID = /^[A-Za-z0-9][A-Za-z0-9_-]{0,119}$/
const BUILT_IN_DEFAULT = 'kiro_default'
const SAFE_AGENT_NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/

export function failClosed(message) {
  return new RpcError(message, SUPERVISION_ERROR_CODE, { delivered: 'none' })
}

export function policyDigest(policy) {
  return typeof policy === 'string' && policy ? createHash('sha256').update(policy).digest('hex') : ''
}

export function kiroHome(env = process.env) {
  return join(env.USERPROFILE || env.HOME || homedir(), '.kiro')
}

export function agentsDirOf(env) {
  return join(kiroHome(env), 'agents')
}

export function policyAgentName(rawId) {
  if (typeof rawId !== 'string' || !SAFE_SESSION_ID.test(rawId)) {
    throw failClosed(`Invalid session id for a supervision policy: ${String(rawId).slice(0, 80)}`)
  }
  return POLICY_AGENT_PREFIX + rawId
}

// Every path is derived from a checked id and must stay directly inside the agents directory.
function policyPaths(agentsDir, rawId) {
  const name = policyAgentName(rawId)
  const root = resolve(agentsDir)
  const file = resolve(root, name + '.json')
  const meta = resolve(root, name + META_SUFFIX)
  if (dirname(file) !== root || dirname(meta) !== root) throw failClosed('Unsafe supervision policy path')
  return { name, root, file, meta }
}

function assertNotLink(path, label) {
  const st = lstatSync(path, { throwIfNoEntry: false })
  if (st && (st.isSymbolicLink() || (label === 'directory' ? !st.isDirectory() : !st.isFile()))) {
    throw failClosed(`Refusing a symlink or unexpected entry at the supervision policy ${label}`)
  }
  return st
}

function writeAtomic(path, content) {
  // The temporary name never ends in .json or .md, so a Kiro process starting meanwhile skips it.
  const tmp = join(dirname(path), `.${basename(path)}.${process.pid}.${randomBytes(4).toString('hex')}.tmp`)
  try {
    writeFileSync(tmp, content, { encoding: 'utf8', mode: 0o600, flag: 'wx' })
    renameSync(tmp, path)
  } catch (error) {
    try { rmSync(tmp, { force: true }) } catch {}
    throw error
  }
}

function readJson(path, label) {
  let text
  try {
    text = readFileSync(path, 'utf8')
  } catch (error) {
    throw failClosed(`Could not read ${label}: ${error.code || error.message}`)
  }
  try {
    const value = JSON.parse(text)
    if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error('not an object')
    return value
  } catch (error) {
    throw failClosed(`Could not parse ${label}: ${error.message}`)
  }
}

function findAgent(dir, name) {
  const direct = join(dir, name + '.json')
  if (lstatSync(direct, { throwIfNoEntry: false })?.isFile()) return direct
  let entries
  try { entries = readdirSync(dir, { withFileTypes: true }) } catch { return undefined }
  for (const entry of entries) {
    if (!entry.isFile() || !entry.name.endsWith('.json')) continue
    try {
      if (JSON.parse(readFileSync(join(dir, entry.name), 'utf8'))?.name === name) return join(dir, entry.name)
    } catch {}
  }
  if (lstatSync(join(dir, name + '.md'), { throwIfNoEntry: false })?.isFile()) {
    throw failClosed(`The default Kiro agent ${name} is a Markdown agent; only JSON agents can carry a supervision policy`)
  }
  return undefined
}

// The agent the worker would run without a policy: Kiro's `chat.defaultAgent`, looked up in the
// worker's workspace first and then globally, as Kiro does. Without a setting Kiro runs its
// built-in default, whose equivalent is the minimal config below. A configured agent that cannot
// be read is refused rather than replaced, since it may restrict tools (shell allow lists).
export function readDefaultAgent({ env, cwd } = {}) {
  const home = kiroHome(env)
  const settingsPath = join(home, 'settings', 'cli.json')
  let configured = ''
  if (lstatSync(settingsPath, { throwIfNoEntry: false })) {
    const value = readJson(settingsPath, 'the Kiro settings')['chat.defaultAgent']
    if (value !== undefined && value !== null && typeof value !== 'string') {
      throw failClosed('The Kiro setting chat.defaultAgent is not a string')
    }
    configured = typeof value === 'string' ? value.trim() : ''
  }
  if (!configured || configured === BUILT_IN_DEFAULT) {
    return { source: BUILT_IN_DEFAULT, dir: agentsDirOf(env), config: { name: BUILT_IN_DEFAULT, description: 'Default agent', prompt: null, tools: ['*'], includeMcpJson: true } }
  }
  if (!SAFE_AGENT_NAME.test(configured) || configured.startsWith(POLICY_AGENT_PREFIX)) {
    throw failClosed('The Kiro setting chat.defaultAgent names an agent that cannot be copied')
  }
  for (const dir of [...(cwd ? [join(cwd, '.kiro', 'agents')] : []), agentsDirOf(env)]) {
    const path = findAgent(dir, configured)
    if (path) return { source: configured, dir: dirname(path), config: readJson(path, `the Kiro agent ${configured}`) }
  }
  throw failClosed(`The default Kiro agent ${configured} was not found`)
}

// `prompt` may be inline text or a file:// URI relative to the agent file.
function basePrompt(config, dir) {
  const prompt = config.prompt
  if (prompt === undefined || prompt === null) return ''
  if (typeof prompt !== 'string') throw failClosed('The default Kiro agent has an unreadable prompt')
  if (!prompt.startsWith('file://')) return prompt
  let target = prompt.slice('file://'.length)
  try {
    if (target.startsWith('/')) target = fileURLToPath(prompt)
  } catch {}
  const path = isAbsolute(target) ? target : resolve(dir, target)
  try {
    return readFileSync(path, 'utf8')
  } catch (error) {
    throw failClosed(`Could not read the default Kiro agent's prompt file: ${error.code || error.message}`)
  }
}

// The copy never auto-approves anything (agentcopy.js): Persona decides each write and command.
export const COPY_VERSION = 'asking-2'

// The MCP servers a copy keeps by name once `*` is spelled out: the agent's own and, with includeMcpJson,
// those of the workspace's and the user's mcp.json. An unreadable mcp.json only drops its servers.
function serverNames(base, env, cwd) {
  const names = new Set(Object.keys(base.config.mcpServers ?? {}))
  if (base.config.includeMcpJson) {
    for (const file of [...(cwd ? [join(cwd, '.kiro', 'settings', 'mcp.json')] : []), join(kiroHome(env), 'settings', 'mcp.json')]) {
      try { for (const name of Object.keys(JSON.parse(readFileSync(file, 'utf8')).mcpServers ?? {})) names.add(name) } catch {}
    }
  }
  return [...names]
}

export function policyAgentConfig(base, name, policy, servers) {
  const prompt = basePrompt(base.config, base.dir)
  return {
    ...askingCopy(base.config, servers).config,
    name,
    description: `Persona supervised conversation (copy of ${base.source})`,
    prompt: `${prompt ? prompt.replace(/\s+$/, '') + '\n\n' : ''}${POLICY_HEADING}\n\n${policy}`,
  }
}

// The agent every assistant conversation without a policy runs on: the user's default agent with its
// auto-approvals turned into questions. One file is shared; it is rewritten when the default changes.
export const ASSISTANT_AGENT = 'persona-assistant'

export function writeAssistantAgent({ env, cwd }) {
  const root = resolve(agentsDirOf(env))
  const file = join(root, ASSISTANT_AGENT + '.json')
  try {
    mkdirSync(root, { recursive: true, mode: 0o700 })
    assertNotLink(root, 'directory')
    assertNotLink(file, 'file')
    const base = readDefaultAgent({ env, cwd })
    const { config, shell } = askingCopy(base.config, serverNames(base, env, cwd))
    const prompt = basePrompt(base.config, base.dir)
    const content = JSON.stringify({
      ...config, name: ASSISTANT_AGENT, description: `Persona assistant conversation (copy of ${base.source})`,
      prompt: prompt || null,
    }, null, 2) + '\n'
    let current
    try { current = readFileSync(file, 'utf8') } catch {}
    if (current !== content) writeAtomic(file, content)
    return { name: ASSISTANT_AGENT, shell }
  } catch (error) {
    throw error instanceof RpcError ? error : failClosed(`Could not write the assistant agent: ${error.code || error.message}`)
  }
}

function readMeta(path) {
  try {
    const value = JSON.parse(readFileSync(path, 'utf8'))
    return value && typeof value === 'object' && !Array.isArray(value) ? value : undefined
  } catch {
    return undefined
  }
}

// Writes (or refreshes) the session's agent. Returns the agent name and the policy digest.
// Any failure is an assistant_supervision_runtime error.
export function writePolicyAgent({ env, cwd, rawId, policy, now = Date.now() }) {
  if (typeof policy !== 'string' || !policy) throw failClosed('A supervision policy must be a nonempty string')
  const { name, root, file, meta } = policyPaths(agentsDirOf(env), rawId)
  const hash = policyDigest(policy)
  try {
    mkdirSync(root, { recursive: true, mode: 0o700 })
    assertNotLink(root, 'directory')
    assertNotLink(file, 'file')
    assertNotLink(meta, 'file')
    const base = readDefaultAgent({ env, cwd })
    const content = JSON.stringify(policyAgentConfig(base, name, policy, serverNames(base, env, cwd)), null, 2) + '\n'
    let current
    try { current = readFileSync(file, 'utf8') } catch {}
    if (current !== content) writeAtomic(file, content)
    writeAtomic(meta, JSON.stringify({
      version: 1, session_id: rawId, agent: name, base: base.source, copy: COPY_VERSION,
      hash, bytes: Buffer.byteLength(policy, 'utf8'), updated_at: now,
    }) + '\n')
  } catch (error) {
    throw error instanceof RpcError ? error : failClosed(`Could not write the supervision policy agent: ${error.code || error.message}`)
  }
  return { name, hash }
}

// The agent file must still be there, ours, and carry this exact policy before a worker uses it.
export function policyAgentCurrent({ env, rawId, hash }) {
  try {
    const { file, meta } = policyPaths(agentsDirOf(env), rawId)
    if (!assertNotLink(file, 'file') || !assertNotLink(meta, 'file')) return false
    const value = readMeta(meta)
    // A file written by an older companion copied the default agent's auto-approvals; it is rewritten.
    return value?.hash === hash && value?.copy === COPY_VERSION
  } catch {
    return false
  }
}

// Whether a policy agent (or its digest record) for this session is on disk. An unchecked id or an
// unreadable directory counts as present, so a clear is never skipped on a guess.
export function policyAgentExists({ env, rawId }) {
  try {
    const { file, meta } = policyPaths(agentsDirOf(env), rawId)
    return Boolean(lstatSync(file, { throwIfNoEntry: false }) || lstatSync(meta, { throwIfNoEntry: false }))
  } catch {
    return true
  }
}

export function touchPolicyAgent({ env, rawId, now = Date.now(), minAgeMs = 60 * 60_000 }) {
  try {
    const { meta } = policyPaths(agentsDirOf(env), rawId)
    if (!assertNotLink(meta, 'file')) return
    const value = readMeta(meta)
    if (!value || typeof value.updated_at !== 'number' || now - value.updated_at < minAgeMs) return
    writeAtomic(meta, JSON.stringify({ ...value, updated_at: now }) + '\n')
  } catch {}
}

export function removePolicyAgent({ env, rawId }) {
  let paths
  try {
    paths = policyPaths(agentsDirOf(env), rawId)
  } catch {
    return true
  }
  try {
    for (const path of [paths.file, paths.meta]) {
      const st = lstatSync(path, { throwIfNoEntry: false })
      if (st && !st.isDirectory()) rmSync(path, { force: true })
    }
    return !lstatSync(paths.file, { throwIfNoEntry: false })
  } catch {
    return false
  }
}

// Removes policy agents (and leftover temporary files) no live conversation of this companion
// uses and nobody refreshed for maxAgeMs. Only files with Persona's prefix are considered.
export function sweepPolicyAgents({ env, activeIds = new Set(), now = Date.now(), maxAgeMs = DEFAULT_POLICY_MAX_AGE_MS, log } = {}) {
  const root = agentsDirOf(env)
  const removed = []
  let entries
  try {
    const st = lstatSync(root, { throwIfNoEntry: false })
    if (!st || st.isSymbolicLink() || !st.isDirectory()) return removed
    entries = readdirSync(root, { withFileTypes: true })
  } catch {
    return removed
  }
  const age = (path, metaPath) => {
    const stamp = metaPath ? readMeta(metaPath)?.updated_at : undefined
    if (typeof stamp === 'number' && Number.isFinite(stamp)) return now - stamp
    try { return now - lstatSync(path).mtimeMs } catch { return 0 }
  }
  for (const entry of entries) {
    if (entry.isSymbolicLink() || !entry.isFile()) continue
    const temp = (entry.name.startsWith('.' + POLICY_AGENT_PREFIX) || entry.name.startsWith('.' + ASSISTANT_AGENT + '.json.')) && entry.name.endsWith('.tmp')
    if (temp) {
      if (age(join(root, entry.name)) >= TEMP_MAX_AGE_MS) {
        try { rmSync(join(root, entry.name), { force: true }) } catch {}
      }
      continue
    }
    const match = entry.name.match(/^persona-sup-([A-Za-z0-9][A-Za-z0-9_-]{0,119})\.(json|meta)$/)
    if (!match || activeIds.has(match[1])) continue
    const rawId = match[1]
    if (match[2] === 'meta' && entries.some((other) => other.name === POLICY_AGENT_PREFIX + rawId + '.json')) continue
    const file = join(root, POLICY_AGENT_PREFIX + rawId + '.json')
    const meta = join(root, POLICY_AGENT_PREFIX + rawId + META_SUFFIX)
    if (age(match[2] === 'json' ? file : meta, meta) < maxAgeMs) continue
    if (removePolicyAgent({ env, rawId })) removed.push(rawId)
  }
  if (removed.length) log?.(`Kiro removed ${removed.length} expired supervision policy agent(s)`)
  return removed
}
