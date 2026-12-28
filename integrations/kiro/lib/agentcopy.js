// Agents the companion generates for assistant conversations must let Persona decide every write. Kiro's
// v2 engine runs a shell command matching `toolsSettings.shell.allowedCommands` without asking, and the
// tools in `allowedTools` and paths in `allowedPaths` without asking too, so those auto-approvals are
// removed from the copy. v2 has no "ask" rule, and with `denyByDefault: true` an empty allow list refuses
// every command, so a user's single allowed command form is kept as a deny rule instead: every command
// that does not start with its fixed prefix is refused, and the ones that do are asked about (kiro-cli
// 3.14.0, verified with D:\Antigravity\Tools\guard\run.ps1). Kiro matches deny rules against the whole
// command and its regex engine has no lookahead, so the complement of the prefix is spelled out.

const META = new Set(['.', '^', '$', '|', '?', '*', '+', '(', ')', '[', ']', '{', '}', '\\'])
const LEADS = ['^', '\\s*', '(&\\s*)?', '(?:&\\s*)?', "(['\"]?)", "(?:['\"]?)", "['\"]?", "([\"']?)", "[\"']?"]
const MIN_PREFIX = 4

// Whether the pattern has a top-level alternation, which would let a command match without the prefix.
function topLevelAlternation(re) {
  let depth = 0
  let klass = false
  for (let i = 0; i < re.length; i++) {
    const c = re[i]
    if (c === '\\') { i++; continue }
    if (klass) { if (c === ']') klass = false; continue }
    if (c === '[') klass = true
    else if (c === '(') depth++
    else if (c === ')') depth--
    else if (c === '|' && depth === 0) return true
  }
  return false
}

// The literal text every match of `re` starts with (after optional leading whitespace, `&` and quote),
// or '' when it cannot be told.
export function literalPrefix(re) {
  if (typeof re !== 'string' || !re || topLevelAlternation(re)) return ''
  let i = 0
  for (let moved = true; moved;) {
    moved = false
    for (const lead of LEADS) {
      if (re.startsWith(lead, i)) { i += lead.length; moved = true }
    }
  }
  let out = ''
  for (; i < re.length; i++) {
    const c = re[i]
    if (c === '\\') {
      const next = re[i + 1]
      if (next !== undefined && META.has(next) || next === '/' || next === '-' || next === ':') { out += next; i++; continue }
      break
    }
    if (/[A-Za-z0-9_:\/\-~,=@]/.test(c)) { out += c; continue }
    // A quantifier makes the last character optional or repeatable from zero.
    if (c === '?' || c === '*' || c === '{') out = out.slice(0, -1)
    break
  }
  return out.length >= MIN_PREFIX ? out : ''
}

function escapeRe(c) {
  return META.has(c) || c === '/' || c === '-' ? '\\' + c : c
}

function notChar(c) {
  if (/[a-z]/i.test(c)) return `[^${c.toLowerCase()}${c.toUpperCase()}]`
  return `[^${c === '\\' || c === ']' || c === '^' || c === '-' ? '\\' + c : c}]`
}

// A deny pattern matching exactly the commands that do not start with `prefix` (letters case-insensitive).
// Use [\s\S] instead of . so multi-line commands still match without relying on engine dotAll flags.
export function notPrefixPattern(prefix) {
  const alts = []
  for (let i = 0; i < prefix.length; i++) {
    const head = [...prefix.slice(0, i)].map((c) => /[a-z]/i.test(c) ? `[${c.toLowerCase()}${c.toUpperCase()}]` : escapeRe(c)).join('')
    alts.push(`${head}${notChar(prefix[i])}[\\s\\S]*`)
  }
  alts.push(`[\\s\\S]{0,${prefix.length - 1}}`)
  return `(?:${alts.join('|')})`
}

function withoutAllowed(settings) {
  if (!settings || typeof settings !== 'object' || Array.isArray(settings)) return settings
  const out = {}
  for (const [key, value] of Object.entries(settings)) {
    if (/^allowed/i.test(key) || key === 'autoAllowReadonly') continue
    out[key] = value
  }
  return out
}

// Kiro's built-in tools without `subagent`: a sub-agent runs in its own session on any agent the model names, and
// on one with an allow list (guarded) its commands run without a permission request (kiro-cli 3.14.0). v2 ignores
// `excludedTools` and `@mcp`, so `*` and `@builtin` are spelled out, and an MCP server from mcp.json or the agent
// is kept as `@<name>`; servers passed on session/new (Persona's) are offered whatever `tools` says.
export const BUILTIN_TOOLS = ['code', 'glob', 'grep', 'introspect', 'knowledge', 'read', 'shell', 'todo_list', 'use_aws',
  'web_fetch', 'web_search', 'write', 'goal', 'thinking']

export function toolsWithoutSubagent(tools, servers = []) {
  const list = Array.isArray(tools) ? tools : ['*']
  const out = new Set()
  for (const tool of list) {
    if (tool === '*' || tool === '@builtin') for (const name of BUILTIN_TOOLS) out.add(name)
    if (tool === '*') for (const name of servers) out.add('@' + name)
    else if (tool !== '@builtin' && !/^subagent\b/.test(tool)) out.add(tool)
  }
  return [...out]
}

// Returns the copy and how its shell was handled: 'ask' (every command asked), 'prefix' (only the
// allowed form, each asked), 'denied' (no command can run: an allow list that could not be kept).
export function askingCopy(config, servers) {
  const copy = { ...config, allowedTools: [], tools: toolsWithoutSubagent(config.tools, servers) }
  const settings = config.toolsSettings && typeof config.toolsSettings === 'object' && !Array.isArray(config.toolsSettings)
    ? config.toolsSettings : {}
  const next = {}
  for (const [tool, value] of Object.entries(settings)) next[tool] = withoutAllowed(value)
  const shell = settings.shell && typeof settings.shell === 'object' ? settings.shell : undefined
  let mode = 'ask'
  if (shell) {
    const allowed = Array.isArray(shell.allowedCommands) ? shell.allowedCommands.filter((v) => typeof v === 'string' && v) : []
    const denied = Array.isArray(shell.deniedCommands) ? shell.deniedCommands.filter((v) => typeof v === 'string' && v) : []
    if (allowed.length > 0 && shell.denyByDefault === true) {
      const prefixes = [...new Set(allowed.map(literalPrefix))]
      if (prefixes.length === 1 && prefixes[0]) {
        next.shell = { ...next.shell, denyByDefault: false, deniedCommands: [...denied, notPrefixPattern(prefixes[0])] }
        mode = 'prefix'
      } else {
        next.shell = { ...next.shell, denyByDefault: true }
        mode = 'denied'
      }
    } else if (shell.denyByDefault === true) {
      mode = 'denied'
    }
  }
  copy.toolsSettings = next
  return { config: copy, shell: mode }
}
