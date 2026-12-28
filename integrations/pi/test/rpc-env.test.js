import { test } from 'node:test'
import assert from 'node:assert/strict'
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, realpathSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import {
  DEFAULT_MAX_TOKENS,
  DEFAULT_MODEL_COST,
  MODELS_SCHEMA_URL,
  assertSafeApiKey,
  buildLauncherModels,
  extractProviderEnvNames,
  effortsForModel,
  loadProviderConfig,
  normalizeModelCost,
  normalizeProviderConfig,
  projectProviderForChild,
  resolveModelSpec,
  validateEffort,
  writeRuntimeAgentDir,
} from '../lib/rpc/models.js'
import {
  READONLY_PROFILE,
  READONLY_TOOLS,
  REDACTED_VALUE,
  buildCleanEnv,
  buildPiSpawnSpec,
  isSensitiveEnvName,
  probeBwrap,
  redactSpawnSpec,
  resolveDefaultBwrapBin,
  resolveDefaultNodeBin,
  resolveDefaultPiCli,
  resolveTmpSubdirectoryBind,
} from '../lib/rpc/sandbox.js'

const ALPHA_CONFIG = {
  $schema: MODELS_SCHEMA_URL,
  providers: {
    'alpha-provider': {
      name: 'Alpha',
      baseUrl: 'http://127.0.0.1:18080/v1',
      api: 'openai-responses',
      apiKey: '$ALPHA_API_KEY',
      models: [
        {
          id: 'alpha-model',
          name: 'Alpha Model',
          reasoning: true,
          contextWindow: 128000,
          maxTokens: 100000,
          thinkingLevelMap: {
            off: null,
            minimal: null,
            low: 'low',
            medium: 'medium',
            high: 'high',
            xhigh: 'xhigh',
            max: null,
          },
          cost: { input: 1, output: 2, cacheRead: 0.1, cacheWrite: 0.2 },
        },
        { id: 'alpha-flash', name: 'Alpha Flash', reasoning: false },
      ],
    },
    'beta-provider': {
      name: 'Beta',
      baseUrl: 'http://127.0.0.1:18081/v1',
      api: 'openai-responses',
      apiKey: '${BETA_API_KEY}',
      models: [
        {
          id: 'beta-model',
          reasoning: true,
          thinkingLevelMap: {
            off: null,
            minimal: null,
            low: 'low',
            medium: 'medium',
            high: 'high',
            xhigh: null,
            max: null,
          },
        },
        { id: 'registry/beta-deep', name: 'Beta Deep' },
      ],
    },
  },
}

function withTempDir(t, prefix = 'pp-rpc-env-') {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), prefix)))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  return dir
}

function withEnv(t, overrides, fn) {
  const saved = {}
  for (const [key, value] of Object.entries(overrides)) {
    saved[key] = process.env[key]
    if (value === undefined) delete process.env[key]
    else process.env[key] = value
  }
  try {
    return fn()
  } finally {
    for (const [key, value] of Object.entries(saved)) {
      if (value === undefined) delete process.env[key]
      else process.env[key] = value
    }
  }
}

function fakeBwrapScript(t, dir, { fail = false, version = 'bwrap 0.10.0' } = {}) {
  const bin = join(dir, 'fake-bwrap')
  writeFileSync(
    bin,
    `#!/bin/sh\nif [ "$1" = "--version" ]; then echo "${version}"; exit 0; fi\n${fail ? 'echo sandbox failure >&2; exit 1' : 'exit 0'}\n`,
    { mode: 0o755 },
  )
  return bin
}

// ---------- models: cost normalization ----------

test('normalizeModelCost fills finite numeric rates and preserves tiers', () => {
  assert.deepEqual(normalizeModelCost(undefined), {
    input: 0,
    output: 0,
    cacheRead: 0,
    cacheWrite: 0,
  })
  assert.deepEqual(DEFAULT_MODEL_COST, {
    input: 0,
    output: 0,
    cacheRead: 0,
    cacheWrite: 0,
  })
  const normalized = normalizeModelCost({
    input: 'bad',
    output: 3,
    cacheRead: null,
    cacheWrite: 4,
    tiers: [{ input: 1 }],
    unknown: 'dropped',
  })
  assert.deepEqual(normalized, {
    input: 0,
    output: 3,
    cacheRead: 0,
    cacheWrite: 4,
    tiers: [{ input: 1 }],
  })
  assert.notEqual(normalized.tiers, undefined)
})

test('normalizeProviderConfig deep-copies and completes every model cost', () => {
  const input = JSON.parse(JSON.stringify(ALPHA_CONFIG))
  const out = normalizeProviderConfig(input)
  assert.equal(out.$schema, MODELS_SCHEMA_URL)
  assert.equal(out.providers['alpha-provider'].models[0].cost.input, 1)
  assert.deepEqual(out.providers['alpha-provider'].models[1].cost, {
    input: 0,
    output: 0,
    cacheRead: 0,
    cacheWrite: 0,
  })
  // Input must not be mutated.
  assert.equal(input.providers['alpha-provider'].models[1].cost, undefined)

  const withTokens = normalizeProviderConfig(input, { maxTokens: 4096 })
  assert.equal(withTokens.providers['alpha-provider'].models[0].maxTokens, 100000)
  assert.equal(withTokens.providers['alpha-provider'].models[1].maxTokens, 4096)
})

test('normalizeProviderConfig rejects malformed provider shapes', () => {
  assert.throws(() => normalizeProviderConfig({}), /providers object/, (e) => e.code === 'invalid_provider_config')
  assert.throws(
    () => normalizeProviderConfig({ providers: { alpha: [] } }),
    /must be an object/,
    (e) => e.code === 'invalid_provider_config',
  )
  assert.throws(
    () => normalizeProviderConfig({ providers: { alpha: { models: 'nope' } } }),
    /must contain a models array/,
    (e) => e.code === 'invalid_provider_config',
  )
  assert.throws(
    () => normalizeProviderConfig({ providers: { alpha: { models: [{ id: '' }] } } }),
    /non-empty string id/,
    (e) => e.code === 'invalid_provider_config',
  )
  assert.throws(
    () => normalizeProviderConfig({ providers: { alpha: { models: [['not-an-object']] } } }),
    /model 0 must be an object/,
    (e) => e.code === 'invalid_provider_config',
  )
  assert.throws(
    () => normalizeProviderConfig({
      providers: { alpha: { models: [{ id: 'm', headers: { 'X-Auth': '$TOKEN' } }] } },
    }),
    /model "m" custom headers are not supported; configure headers at the provider level/,
    (e) => e.code === 'invalid_provider_config',
  )
  // An explicit undefined headers field is treated as absent.
  assert.doesNotThrow(() => normalizeProviderConfig({
    providers: { alpha: { models: [{ id: 'm', headers: undefined }] } },
  }))
})

test('normalizeProviderConfig rejects prototype-polluting provider keys', () => {
  for (const key of ['__proto__', 'constructor', 'prototype']) {
    const raw = JSON.parse(`{"providers":{"${key}":{"models":[{"id":"m"}]}}}`)
    assert.throws(
      () => normalizeProviderConfig(raw),
      /reserved provider key/,
      (e) => e.code === 'invalid_provider_config',
    )
  }
})

test('normalized provider map has no prototype chain and is queried by own key', () => {
  const config = normalizeProviderConfig(JSON.parse(JSON.stringify(ALPHA_CONFIG)))
  assert.equal(Object.getPrototypeOf(config.providers), null)
  assert.equal(Object.hasOwn(config.providers, 'alpha-provider'), true)
  assert.equal(Object.hasOwn(config.providers, 'constructor'), false)
  assert.equal(config.providers.constructor, undefined)
  assert.equal(resolveModelSpec(config, 'alpha-provider/alpha-model')?.provider, 'alpha-provider')
  assert.equal(resolveModelSpec(config, 'constructor/x'), null)
})

// ---------- models: loading ----------

test('loadProviderConfig prefers an explicit providerConfig', () => {
  const loaded = loadProviderConfig({ providerConfig: ALPHA_CONFIG })
  assert.equal(loaded.providers['alpha-provider'].models[0].cost.output, 2)
})

test('loadProviderConfig reads an explicit models file', (t) => {
  const dir = withTempDir(t)
  const file = join(dir, 'models.json')
  writeFileSync(file, JSON.stringify(ALPHA_CONFIG))
  const loaded = loadProviderConfig({ modelsFile: file })
  assert.ok(loaded.providers['beta-provider'])
})

test('loadProviderConfig fails on missing explicit models file', () => {
  assert.throws(
    () => loadProviderConfig({ modelsFile: '/nonexistent/persona-models.json' }),
    (e) => e.code === 'models_file_unreadable',
  )
})

test('loadProviderConfig fails on invalid JSON models file without echoing contents', (t) => {
  const dir = withTempDir(t)
  const file = join(dir, 'models.json')
  const secretLine = '{"providers":{"alpha":{"apiKey":"sk-secret-fragment-12345"}},'
  writeFileSync(file, `${secretLine}\n{broken`)
  assert.throws(
    () => loadProviderConfig({ modelsFile: file }),
    (error) => {
      assert.equal(error.code, 'invalid_models_file')
      assert.match(error.message, /SyntaxError/)
      assert.ok(!error.message.includes('sk-secret-fragment-12345'))
      assert.ok(!error.message.includes(secretLine))
      return true
    },
  )
})

test('loadProviderConfig returns an empty config when the default file is absent', (t) => {
  const dir = withTempDir(t)
  const loaded = loadProviderConfig({ agentDir: dir })
  assert.deepEqual(loaded, { $schema: MODELS_SCHEMA_URL, providers: Object.create(null) })
  assert.equal(Object.getPrototypeOf(loaded.providers), null)
  assert.equal(Object.keys(loaded.providers).length, 0)
})

test('loadProviderConfig reads models.json from PI_CODING_AGENT_DIR', (t) => {
  const dir = withTempDir(t)
  writeFileSync(join(dir, 'models.json'), JSON.stringify(ALPHA_CONFIG))
  const loaded = withEnv(t, { PI_CODING_AGENT_DIR: dir }, () => loadProviderConfig({ env: process.env }))
  assert.ok(loaded.providers['alpha-provider'])
})

// ---------- models: env names and resolution ----------

test('extractProviderEnvNames finds $VAR and ${VAR} references, deduplicated', () => {
  assert.deepEqual(extractProviderEnvNames(ALPHA_CONFIG), ['ALPHA_API_KEY', 'BETA_API_KEY'])
  const onlyAlpha = extractProviderEnvNames(ALPHA_CONFIG, 'alpha-provider')
  assert.deepEqual(onlyAlpha, ['ALPHA_API_KEY'])
  assert.deepEqual(extractProviderEnvNames(ALPHA_CONFIG, 'missing'), [])
})

test('extractProviderEnvNames scans provider and model headers for env references', () => {
  const config = {
    providers: {
      alpha: {
        apiKey: '$ALPHA_API_KEY',
        headers: { 'X-Auth': '${ALPHA_HEADER_TOKEN}' },
        models: [{
          id: 'alpha-model',
          headers: { 'X-Model': '$MODEL_HEADER_TOKEN' },
        }],
      },
    },
  }
  assert.deepEqual(
    extractProviderEnvNames(config, 'alpha'),
    ['ALPHA_API_KEY', 'ALPHA_HEADER_TOKEN', 'MODEL_HEADER_TOKEN'],
  )
  assert.deepEqual(extractProviderEnvNames(config), ['ALPHA_API_KEY', 'ALPHA_HEADER_TOKEN', 'MODEL_HEADER_TOKEN'])
})

test('resolveModelSpec handles provider/model, bare ids and slashes', () => {
  const qualified = resolveModelSpec(ALPHA_CONFIG, 'alpha-provider/alpha-model')
  assert.equal(qualified.provider, 'alpha-provider')
  assert.equal(qualified.fullId, 'alpha-provider/alpha-model')

  const bare = resolveModelSpec(ALPHA_CONFIG, 'beta-model')
  assert.equal(bare.provider, 'beta-provider')

  const slashId = resolveModelSpec(ALPHA_CONFIG, 'registry/beta-deep')
  assert.equal(slashId.provider, 'beta-provider')
  assert.equal(slashId.modelId, 'registry/beta-deep')

  assert.equal(resolveModelSpec(ALPHA_CONFIG, 'alpha-provider/missing'), null)
  assert.equal(resolveModelSpec(ALPHA_CONFIG, 'does-not-exist'), null)
})

test('resolveModelSpec prefers preferredProvider when a bare id matches several providers', () => {
  const config = {
    providers: {
      'alpha-provider': { models: [{ id: 'shared-model' }] },
      'beta-provider': { models: [{ id: 'shared-model' }] },
    },
  }
  assert.equal(resolveModelSpec(config, 'shared-model').provider, 'alpha-provider')
  assert.equal(
    resolveModelSpec(config, 'shared-model', { preferredProvider: 'beta-provider' }).provider,
    'beta-provider',
  )
})

test('effortsForModel and validateEffort follow reasoning and thinking maps', () => {
  const alpha = ALPHA_CONFIG.providers['alpha-provider'].models[0]
  assert.deepEqual(effortsForModel(alpha), ['low', 'medium', 'high', 'xhigh'])
  assert.equal(validateEffort(alpha, 'high'), true)
  assert.equal(validateEffort(alpha, 'max'), false)
  assert.deepEqual(effortsForModel(ALPHA_CONFIG.providers['alpha-provider'].models[1]), [])
})

test('buildLauncherModels emits full ids, default marker and valid efforts', () => {
  const models = buildLauncherModels(ALPHA_CONFIG, {
    defaultModel: 'beta-provider/beta-model',
    preferredProvider: 'beta-provider',
  })
  const beta = models.find((m) => m.id === 'beta-provider/beta-model')
  assert.equal(beta.default, true)
  assert.deepEqual(beta.efforts, ['low', 'medium', 'high'])
  assert.equal(beta.default_effort, undefined)
  const alpha = models.find((m) => m.id === 'alpha-provider/alpha-model')
  assert.equal(alpha.default, false)
  assert.equal(alpha.name, 'Alpha Model')
})

// ---------- models: api key safety and agent dir writes ----------

test('buildLauncherModels selects the explicit model, then default flag, then first model', () => {
  const flagged = {
    providers: {
      alpha: { models: [{ id: 'a1' }, { id: 'a2', default: true }] },
      beta: { models: [{ id: 'b1' }] },
    },
  }
  assert.equal(buildLauncherModels(flagged)[0].id, 'alpha/a1')
  assert.equal(buildLauncherModels(flagged).find((m) => m.default).id, 'alpha/a2')

  const noFlag = {
    providers: { beta: { models: [{ id: 'b1' }] }, alpha: { models: [{ id: 'a1' }] } },
  }
  assert.equal(buildLauncherModels(noFlag).find((m) => m.default).id, 'beta/b1')

  const explicit = buildLauncherModels(flagged, { defaultModel: 'alpha/a1' })
  assert.equal(explicit.find((m) => m.default).id, 'alpha/a1')

  const empty = buildLauncherModels({ providers: {} })
  assert.deepEqual(empty, [])
})

test('assertSafeApiKey accepts only env references and rejects command substitution', () => {
  assert.equal(assertSafeApiKey('$ALPHA_API_KEY'), true)
  assert.equal(assertSafeApiKey('${ALPHA_API_KEY}'), true)
  // Variable names that merely look like secrets are still references.
  assert.equal(assertSafeApiKey('$BEARER_TOKEN'), true)
  assert.equal(assertSafeApiKey('${BEARER_TOKEN}'), true)
  assert.throws(
    () => assertSafeApiKey('!printenv ALPHA_API_KEY'),
    /\$ENV_VAR reference/,
    (e) => e.code === 'unsafe_api_key',
  )
  assert.throws(() => assertSafeApiKey(''), /non-empty/, (e) => e.code === 'unsafe_api_key')
  assert.throws(() => assertSafeApiKey('plaintext-secret-value'), /literal apiKey/, (e) => e.code === 'unsafe_api_key')
  assert.throws(() => assertSafeApiKey('sk-abcdefghijklmnop'), (e) => e.code === 'unsafe_api_key')
  assert.throws(() => assertSafeApiKey('Bearer abc123'), (e) => e.code === 'unsafe_api_key')
})

test('projectProviderForChild keeps only whitelisted fields and drops custom headers', () => {
  const provider = {
    name: 'Alpha',
    baseUrl: 'https://upstream.example/v1',
    api: 'openai-responses',
    apiKey: '$ALPHA_API_KEY',
    authHeader: true,
    compat: { supportsStore: false },
    models: [{ id: 'm1' }],
    headers: { 'X-Custom-Auth': '$ALPHA_API_KEY', 'X-Secret': 'literal' },
    extra: 'not allowed',
  }
  const projected = projectProviderForChild(provider, {
    baseUrl: 'http://127.0.0.1:9/p/alpha/v1',
    apiKey: 'proxy-key',
  })
  assert.deepEqual(Object.keys(projected).sort(), [
    'api', 'apiKey', 'authHeader', 'baseUrl', 'compat', 'models', 'name',
  ])
  assert.equal(projected.baseUrl, 'http://127.0.0.1:9/p/alpha/v1')
  assert.equal(projected.apiKey, 'proxy-key')
  assert.equal(projected.headers, undefined)
  assert.equal(projected.extra, undefined)
  // Source object is not mutated.
  assert.equal(provider.headers['X-Secret'], 'literal')
})

test('projectProviderForChild strips per-model headers without mutating the source', () => {
  const provider = {
    name: 'Alpha',
    apiKey: '$ALPHA_API_KEY',
    headers: { 'X-Provider': '$PROVIDER_TOKEN' },
    models: [
      { id: 'm1', headers: { 'X-Model': '$MODEL_TOKEN' } },
      { id: 'm2' },
    ],
  }

  const projected = projectProviderForChild(provider, { includeHeaders: false })
  assert.equal(projected.headers, undefined)
  assert.deepEqual(projected.models[0], { id: 'm1' })
  assert.equal(projected.models[1], provider.models[1])
  // The input model objects and their header fields stay intact.
  assert.equal(provider.models[0].headers['X-Model'], '$MODEL_TOKEN')
  assert.equal(Object.hasOwn(projected.models[0], 'headers'), false)

  // Header-inclusive projection is used only for the directly selected provider
  // in direct mode; the normalizer is the primary rejection gate there.
  const full = projectProviderForChild(provider, { includeHeaders: true })
  assert.equal(full.headers['X-Provider'], '$PROVIDER_TOKEN')
  assert.equal(full.models[0].headers['X-Model'], '$MODEL_TOKEN')
})

test('writeRuntimeAgentDir creates 0700 dir and 0600 models.json atomically', (t) => {
  const dir = join(withTempDir(t), 'agent')
  const target = writeRuntimeAgentDir({ agentDir: dir, providerConfig: ALPHA_CONFIG })
  assert.equal(target, join(dir, 'models.json'))

  const dirMode = statSync(dir).mode & 0o777
  const fileMode = statSync(target).mode & 0o777
  assert.equal(dirMode, 0o700)
  assert.equal(fileMode, 0o600)

  const parsed = JSON.parse(readFileSync(target, 'utf8'))
  assert.equal(parsed.providers['alpha-provider'].models[1].cost.input, 0)
  const leftovers = readdirSync(dir).filter((name) => name.endsWith('.tmp'))
  assert.deepEqual(leftovers, [])

  // Overwrite is atomic and still tight.
  writeRuntimeAgentDir({ agentDir: dir, providerConfig: ALPHA_CONFIG })
  assert.equal(statSync(target).mode & 0o777, 0o600)
})

test('writeRuntimeAgentDir rejects literal keys before creating the directory', (t) => {
  const base = withTempDir(t)
  const dir = join(base, 'should-not-exist')
  const unsafe = {
    providers: {
      'alpha-provider': { apiKey: 'sk-literal-secret', models: [] },
    },
  }
  assert.throws(() => writeRuntimeAgentDir({ agentDir: dir, providerConfig: unsafe }), (e) => e.code === 'unsafe_api_key')
  assert.equal(existsSync(dir), false)
})

// ---------- sandbox: default resolvers ----------

test('resolveDefaultNodeBin returns the current interpreter', () => {
  assert.equal(resolveDefaultNodeBin(), process.execPath)
})

test('resolveDefaultBwrapBin honors PERSONA_PI_BWRAP_BIN and PATH lookup', (t) => {
  const dir = withTempDir(t)
  const custom = join(dir, 'custom-bwrap')
  writeFileSync(custom, '#!/bin/sh\nexit 0\n', { mode: 0o755 })
  assert.equal(resolveDefaultBwrapBin({ PERSONA_PI_BWRAP_BIN: custom }), custom)

  const binDir = join(dir, 'bin')
  mkdirSync(binDir, { recursive: true })
  const onPath = join(binDir, 'bwrap')
  writeFileSync(onPath, '#!/bin/sh\nexit 0\n', { mode: 0o755 })
  assert.equal(resolveDefaultBwrapBin({ PATH: binDir }), onPath)
  assert.equal(resolveDefaultBwrapBin({ PATH: '' }), 'bwrap')
})

test('resolveDefaultPiCli honors PERSONA_PI_CLI and PI_PACKAGE_DIR', (t) => {
  const dir = withTempDir(t)
  const explicit = join(dir, 'custom-cli.js')
  writeFileSync(explicit, '')
  assert.equal(resolveDefaultPiCli({ PERSONA_PI_CLI: explicit }), explicit)

  const pkg = join(dir, 'pi-pkg')
  mkdirSync(join(pkg, 'dist', 'bundle'), { recursive: true })
  const bundled = join(pkg, 'dist', 'bundle', 'cli.js')
  writeFileSync(bundled, '')
  assert.equal(resolveDefaultPiCli({ PI_PACKAGE_DIR: pkg }), bundled)

  const pkg2 = join(dir, 'pi-pkg2')
  mkdirSync(join(pkg2, 'dist'), { recursive: true })
  const flat = join(pkg2, 'dist', 'cli.js')
  writeFileSync(flat, '')
  assert.equal(resolveDefaultPiCli({ PI_PACKAGE_DIR: pkg2 }), flat)
  assert.equal(resolveDefaultPiCli({ PI_PACKAGE_DIR: dir }), '')
})

test('resolveDefaultPiCli finds pi on PATH and resolves its real package', (t) => {
  const dir = withTempDir(t)
  const pkg = join(dir, 'node_modules', '@earendil-works', 'pi-coding-agent')
  mkdirSync(join(pkg, 'dist', 'bundle'), { recursive: true })
  const cli = join(pkg, 'dist', 'bundle', 'cli.js')
  writeFileSync(cli, '')
  chmodSync(cli, 0o755)
  writeFileSync(join(pkg, 'package.json'), JSON.stringify({ name: '@earendil-works/pi-coding-agent' }))

  const binDir = join(dir, 'bin')
  mkdirSync(binDir, { recursive: true })
  const link = join(binDir, 'pi')
  symlinkSync(cli, link)
  assert.equal(resolveDefaultPiCli({ PATH: binDir }), cli)
})

test('resolveDefaultPiCli walks up from nested bin paths inside @earendil-works/pi-coding-agent', (t) => {
  for (const nestedRel of [['bin', 'pi'], ['dist', 'bin', 'pi']]) {
    const dir = withTempDir(t)
    const pkg = join(dir, 'node_modules', '@earendil-works', 'pi-coding-agent')
    mkdirSync(join(pkg, 'dist', 'bundle'), { recursive: true })
    mkdirSync(join(pkg, ...nestedRel.slice(0, -1)), { recursive: true })
    const cli = join(pkg, 'dist', 'bundle', 'cli.js')
    writeFileSync(cli, '')
    writeFileSync(join(pkg, 'package.json'), JSON.stringify({ name: '@earendil-works/pi-coding-agent' }))
    const targetBin = join(pkg, ...nestedRel)
    writeFileSync(targetBin, '#!/bin/sh\nexit 0\n', { mode: 0o755 })

    const binDir = join(dir, 'path-bin')
    mkdirSync(binDir, { recursive: true })
    symlinkSync(targetBin, join(binDir, 'pi'))

    assert.equal(
      resolveDefaultPiCli({ PATH: binDir }, { skipNpmGlobal: true }),
      cli,
      `expected nested ${nestedRel.join('/')} to resolve package CLI`,
    )
  }
})

test('resolveDefaultPiCli falls back to npm global root', (t) => {
  const dir = withTempDir(t)
  const npmBin = join(dir, 'npm-bin')
  mkdirSync(npmBin, { recursive: true })
  const globalRoot = join(dir, 'global')
  const pkg = join(globalRoot, '@earendil-works', 'pi-coding-agent')
  mkdirSync(join(pkg, 'dist'), { recursive: true })
  const cli = join(pkg, 'dist', 'cli.js')
  writeFileSync(cli, '')
  writeFileSync(join(npmBin, 'npm'), `#!/bin/sh\necho "${globalRoot}"\n`, { mode: 0o755 })

  const oldPath = process.env.PATH
  process.env.PATH = `${npmBin}:${oldPath}`
  try {
    assert.equal(resolveDefaultPiCli({ PATH: npmBin }), cli)
  } finally {
    process.env.PATH = oldPath
  }
})

test('resolveDefaultPiCli returns empty string when nothing is installed', () => {
  assert.equal(resolveDefaultPiCli({ PATH: '' }), '')
  assert.equal(resolveDefaultPiCli({ PATH: '' }, { disableNpmGlobal: true }), '')
})

test('resolveDefaultPiCli honors injected npmGlobalRoot without spawning npm', (t) => {
  const dir = withTempDir(t)
  const globalRoot = join(dir, 'global')
  const pkg = join(globalRoot, '@earendil-works', 'pi-coding-agent')
  mkdirSync(join(pkg, 'dist', 'bundle'), { recursive: true })
  const cli = join(pkg, 'dist', 'bundle', 'cli.js')
  writeFileSync(cli, '')
  assert.equal(
    resolveDefaultPiCli({ PATH: '' }, { npmGlobalRoot: globalRoot }),
    cli,
  )
  // An explicit empty/invalid root falls back to a disabled probe, not a
  // spawn of a possibly attacker-controlled `npm` on PATH.
  assert.equal(resolveDefaultPiCli({ PATH: '' }, { npmGlobalRoot: join(dir, 'missing') }), '')
})

test('resolveDefaultPiCli disables global npm probing when requested', () => {
  assert.equal(resolveDefaultPiCli({ PATH: '' }, { skipNpmGlobal: true }), '')
  assert.equal(resolveDefaultPiCli({ PATH: '' }, { includeNpmGlobal: false }), '')
})

// ---------- sandbox: clean environment ----------

test('buildCleanEnv sets offline flags and copies runtime allowlist', (t) => {
  const env = withEnv(t, {}, () => {
    const out = buildCleanEnv({}, {})
    assert.equal(out.PI_OFFLINE, '1')
    assert.equal(out.PI_TELEMETRY, '0')
    assert.equal(out.PI_SKIP_VERSION_CHECK, '1')
    return out
  })
  assert.ok(env.HOME)
})

test('buildCleanEnv passes only allowed provider names from ambient and extraEnv', (t) => {
  const out = withEnv(t,
    { ALPHA_API_KEY: 'alpha-secret', BETA_API_KEY: 'beta-secret' },
    () => buildCleanEnv(
      { BETA_API_KEY: 'beta-smuggled', PLAIN_SETTING: 'keep' },
      {
        allowedProviderEnvNames: ['ALPHA_API_KEY'],
        allProviderEnvNames: ['ALPHA_API_KEY', 'BETA_API_KEY'],
      },
    ),
  )
  assert.equal(out.ALPHA_API_KEY, 'alpha-secret')
  assert.equal(out.BETA_API_KEY, undefined)
  assert.equal(out.PLAIN_SETTING, 'keep')
})

test('buildCleanEnv strips every provider name when stripGatewayKeys is set', (t) => {
  const out = withEnv(t,
    { ALPHA_API_KEY: 'alpha-secret', BETA_API_KEY: 'beta-secret' },
    () => buildCleanEnv(
      { ALPHA_API_KEY: 'alpha-extra', BETA_API_KEY: 'beta-extra', PI_EXTRA: 'x' },
      {
        allowedProviderEnvNames: ['ALPHA_API_KEY'],
        allProviderEnvNames: ['ALPHA_API_KEY', 'BETA_API_KEY'],
        stripGatewayKeys: true,
      },
    ),
  )
  assert.equal(out.ALPHA_API_KEY, undefined)
  assert.equal(out.BETA_API_KEY, undefined)
  assert.equal(out.PI_EXTRA, 'x')
})

test('buildCleanEnv strips generic credential-like extraEnv values in proxy mode', () => {
  const out = buildCleanEnv(
    {
      ALPHA_API_KEY: 'alpha-extra',
      MY_UPSTREAM_SECRET: 'leak',
      CUSTOM_TOKEN: 'leak2',
      PLAIN_SETTING: 'keep',
    },
    {
      allProviderEnvNames: ['ALPHA_API_KEY'],
      stripGatewayKeys: true,
    },
  )
  assert.equal(out.ALPHA_API_KEY, undefined)
  assert.equal(out.MY_UPSTREAM_SECRET, undefined)
  assert.equal(out.CUSTOM_TOKEN, undefined)
  assert.equal(out.PLAIN_SETTING, 'keep')
})

test('buildCleanEnv ignores null and undefined extra values', () => {
  const out = buildCleanEnv({ A: undefined, B: null, C: 'yes' }, {})
  assert.equal('A' in out, false)
  assert.equal('B' in out, false)
  assert.equal(out.C, 'yes')
})

// ---------- sandbox: sensitivity and redaction ----------

test('isSensitiveEnvName recognizes credential fragments but exempts _FILE paths', () => {
  assert.equal(isSensitiveEnvName('ALPHA_API_KEY'), true)
  assert.equal(isSensitiveEnvName('BRIDGE_TOKEN'), true)
  assert.equal(isSensitiveEnvName('DB_SECRET'), true)
  assert.equal(isSensitiveEnvName('PASSWORD'), true)
  assert.equal(isSensitiveEnvName('CREDENTIAL'), true)
  assert.equal(isSensitiveEnvName('BRIDGE_TOKEN_FILE'), false)
  assert.equal(isSensitiveEnvName('HOME'), false)
  assert.equal(isSensitiveEnvName(undefined), false)
})

test('redactSpawnSpec replaces env values and argv secrets without mutating input', () => {
  const spec = {
    command: 'node',
    args: ['--token', 'supersecretvalue', '--setenv', 'ALPHA_API_KEY', 'key-value', '--normal', 'ok'],
    env: { ALPHA_API_KEY: 'key-value', BRIDGE_TOKEN: 'supersecretvalue', HOME: '/home/tester' },
  }
  const redacted = redactSpawnSpec(spec)
  assert.equal(redacted.env.ALPHA_API_KEY, REDACTED_VALUE)
  assert.equal(redacted.env.HOME, '/home/tester')
  assert.ok(redacted.args.includes(REDACTED_VALUE))
  assert.ok(!redacted.args.includes('supersecretvalue'))
  assert.ok(!redacted.args.includes('key-value'))
  assert.equal(spec.args.includes('supersecretvalue'), true)
  assert.equal(spec.env.ALPHA_API_KEY, 'key-value')
})

test('redactSpawnSpec scrubs earlier argv/env occurrences of --setenv secrets and overlapping substrings cleanly', () => {
  const spec = {
    command: 'bwrap',
    args: [
      '--header', 'Authorization: Bearer sk-live-999',
      '--label', 'prefix-my-secret-value-suffix',
      '--setenv', 'LATE_API_KEY', 'sk-live-999',
    ],
    env: {
      SHORT_TOKEN: 'secret',
      LONG_API_KEY: 'my-secret-value',
      SUB_SECRET: 'ACT',
      HTTP_PROXY: 'http://user:sk-live-999@proxy.local:8080',
      HOME: '/home/tester',
    },
  }
  const redacted = redactSpawnSpec(spec)
  assert.equal(redacted.args[1], `Authorization: Bearer ${REDACTED_VALUE}`,
    'earlier argv tokens carrying a later --setenv secret must be redacted')
  assert.equal(redacted.args[3], `prefix-${REDACTED_VALUE}-suffix`,
    'overlapping longer secret must be redacted completely without corrupting [REDACTED]')
  assert.equal(redacted.args[6], REDACTED_VALUE)
  assert.equal(redacted.env.HTTP_PROXY, `http://user:${REDACTED_VALUE}@proxy.local:8080`,
    'non-sensitive env values embedding a secret value must be redacted')
  assert.equal(redacted.env.HOME, '/home/tester')
  assert.equal(redacted.env.SHORT_TOKEN, REDACTED_VALUE)
  assert.equal(redacted.env.LONG_API_KEY, REDACTED_VALUE)
  assert.equal(redacted.env.SUB_SECRET, REDACTED_VALUE)
  // Original input must remain untouched.
  assert.equal(spec.args[1], 'Authorization: Bearer sk-live-999')
  assert.equal(spec.env.HTTP_PROXY, 'http://user:sk-live-999@proxy.local:8080')
})

// ---------- sandbox: probe ----------

test('probeBwrap reports missing binary', () => {
  const result = probeBwrap('/nonexistent/persona-bwrap')
  assert.equal(result.ok, false)
  assert.match(result.error, /missing or not executable/)
})

test('probeBwrap runs version and a minimal sandbox with a fake binary', (t) => {
  const dir = withTempDir(t)
  const bin = fakeBwrapScript(t, dir)
  const result = probeBwrap(bin)
  assert.equal(result.ok, true)
  assert.equal(result.version, '0.10.0')
})

test('probeBwrap reports sandbox failure', (t) => {
  const dir = withTempDir(t)
  const bin = fakeBwrapScript(t, dir, { fail: true })
  const result = probeBwrap(bin)
  assert.equal(result.ok, false)
  assert.match(result.error, /sandbox probe failed/)
})

// Real bwrap smoke only runs when the sandbox is actually usable.
const realProbe = probeBwrap()
test('real bwrap can enter a minimal sandbox', { skip: realProbe.ok ? false : realProbe.error }, () => {
  assert.equal(realProbe.ok, true)
})

// ---------- sandbox: spawn spec ----------

function baseSpec(t, overrides = {}) {
  const dir = withTempDir(t, 'pp-spec-')
  return {
    cwd: dir,
    sessionDir: join(dir, 'session'),
    agentDir: join(dir, 'agent'),
    bridgePath: join(dir, 'ext-bridge.js'),
    provider: 'alpha-provider',
    modelId: 'alpha-model',
    bridgeSocketPath: join(dir, 'bridge.sock'),
    bridgeTokenFile: join(dir, 'token.bootstrap'),
    personaSessionId: 'session-1',
    nodeBin: process.execPath,
    piCli: join(dir, 'pi-cli.js'),
    ...overrides,
  }
}

test('buildPiSpawnSpec produces a plain node spec outside read-only mode', (t) => {
  const opts = baseSpec(t)
  const spec = buildPiSpawnSpec(opts)
  assert.equal(spec.sandboxed, false)
  assert.equal(spec.command, process.execPath)
  assert.equal(spec.args[0], opts.piCli)
  assert.ok(spec.args.includes('--mode'))
  assert.ok(spec.args.includes('rpc'))
  assert.ok(spec.args.includes('alpha-provider'))
  assert.equal(spec.env.PI_OFFLINE, '1')
  assert.equal(spec.env.PERSONA_PI_SESSION_ID, 'session-1')
  assert.equal(
    spec.env.PERSONA_PI_BRIDGE_TOKEN_FILE,
    join(spec.cwd, 'token.bootstrap'),
  )
  const argv = JSON.stringify(spec.args)
  assert.ok(!argv.includes('token.bootstrap'))
  assert.ok(!spec.args.includes('--setenv'))
})

test('buildPiSpawnSpec accepts an inline bridge token via env only', (t) => {
  const spec = buildPiSpawnSpec(baseSpec(t, { bridgeTokenFile: undefined, bridgeToken: 'inline-token' }))
  assert.equal(spec.env.PERSONA_PI_BRIDGE_TOKEN, 'inline-token')
  assert.ok(!JSON.stringify(spec.args).includes('inline-token'))
})

test('buildPiSpawnSpec passes provider env names through the cleaned env', (t) => {
  const spec = withEnv(t,
    { ALPHA_API_KEY: 'alpha-secret', BETA_API_KEY: 'beta-secret' },
    () => buildPiSpawnSpec(baseSpec(t, {
      allowedProviderEnvNames: ['ALPHA_API_KEY'],
      allProviderEnvNames: ['ALPHA_API_KEY', 'BETA_API_KEY'],
    })),
  )
  assert.equal(spec.env.ALPHA_API_KEY, 'alpha-secret')
  assert.equal(spec.env.BETA_API_KEY, undefined)
})

test('read-only mode falls back to node when bwrap is unavailable unless enforced', (t) => {
  const opts = baseSpec(t, { readonly: true, bwrapBin: '/nonexistent/persona-bwrap' })
  const spec = buildPiSpawnSpec(opts)
  assert.equal(spec.sandboxed, false)
  assert.equal(spec.writeProfile, null)
  assert.ok(spec.args.includes('--tools'))
  assert.ok(spec.args.includes(READONLY_TOOLS.join(',')))

  assert.throws(
    () => buildPiSpawnSpec({ ...opts, enforceReadonly: true }),
    (e) => e.code === 'readonly_unsupported',
  )
})

test('read-only spec binds session/agent rw and socket/token read-only, never /tmp wholesale', (t) => {
  const dir = withTempDir(t)
  const bin = fakeBwrapScript(t, dir)
  const sessionDir = join(dir, 'session')
  const agentDir = join(dir, 'agent')
  const socket = join(dir, 'bridge.sock')
  const tokenFile = join(sessionDir, 'bootstrap.token')
  const spec = buildPiSpawnSpec({
    ...baseSpec(t, { cwd: dir, sessionDir, agentDir, bridgeSocketPath: socket, bridgeTokenFile: tokenFile }),
    readonly: true,
    bwrapBin: bin,
  })
  assert.equal(spec.sandboxed, true)
  assert.equal(spec.writeProfile, READONLY_PROFILE)
  const args = spec.args
  assert.equal(spec.command, bin)
  for (const flag of ['--ro-bind', '--tmpfs', '--proc', '--dev', '--unshare-all', '--share-net', '--die-with-parent']) {
    assert.ok(args.includes(flag), `missing ${flag}`)
  }
  assert.ok(!args.includes('--setenv'))
  const bindPairs = []
  for (let i = 0; i + 2 < args.length; i += 1) {
    if (args[i] === '--bind') bindPairs.push([args[i + 1], args[i + 2]])
  }
  assert.deepEqual(bindPairs, [[sessionDir, sessionDir], [agentDir, agentDir]])
  assert.ok(args.includes(socket))
  // Token lives inside the rw session bind, so it is not bound a second time.
  assert.ok(!args.includes(tokenFile))
  // The whole host /tmp must never be bound over the fresh tmpfs.
  assert.ok(!(args.includes('--ro-bind') && args.some((a, i) => args[i] === '--ro-bind' && args[i + 1] === '/tmp' && args[i + 2] === '/tmp')))
})

test('read-only spec ro-binds a token file outside session/agent dirs', (t) => {
  const dir = withTempDir(t)
  const bin = fakeBwrapScript(t, dir)
  const tokenFile = join(dir, 'outside', 'token.bootstrap')
  const spec = buildPiSpawnSpec({
    ...baseSpec(t, {
      cwd: dir,
      sessionDir: join(dir, 'session'),
      agentDir: join(dir, 'agent'),
      bridgeTokenFile: tokenFile,
    }),
    readonly: true,
    bwrapBin: bin,
  })
  const idx = spec.args.indexOf(tokenFile)
  assert.ok(idx > 0)
  assert.equal(spec.args[idx - 1], '--ro-bind')
  assert.equal(spec.args[idx + 1], tokenFile)
})

test('tmp subdirectory bind uses real paths and rejects traversal and symlink escapes', (t) => {
  const bin = fakeBwrapScript(t, withTempDir(t, 'pp-tmp-bin-'))
  const realTmp = realpathSync('/tmp')
  const sub = realpathSync(mkdtempSync(join(realTmp, 'pp-tmp-sub-')))
  t.after(() => rmSync(sub, { recursive: true, force: true }))

  // A concrete real subdirectory of the real /tmp is bound at its canonical path.
  assert.equal(resolveTmpSubdirectoryBind(sub, '/tmp'), sub)
  const spec = buildPiSpawnSpec({
    ...baseSpec(t, { cwd: sub }),
    readonly: true,
    bwrapBin: bin,
  })
  assert.ok(spec.args.includes('--ro-bind'))
  assert.ok(spec.args.includes(sub))

  // "/tmp/<dir>/.." resolves back to /tmp itself and must not be bound.
  const traversalCwd = join(sub, '..')
  assert.equal(resolveTmpSubdirectoryBind(traversalCwd, '/tmp'), null)
  const traversal = buildPiSpawnSpec({
    ...baseSpec(t, { cwd: traversalCwd }),
    readonly: true,
    bwrapBin: bin,
  })
  assert.ok(!traversal.args.some((a, i) => a === '--ro-bind' && traversal.args[i + 1] === realTmp))

  // Symlinks inside /tmp that point outside the real /tmp never mount.
  const escapeLink = join(realTmp, `pp-tmp-escape-${process.pid}-${Date.now()}`)
  symlinkSync('/etc', escapeLink)
  t.after(() => rmSync(escapeLink, { force: true }))
  assert.equal(resolveTmpSubdirectoryBind(escapeLink, '/tmp'), null)
  const escaped = buildPiSpawnSpec({
    ...baseSpec(t, { cwd: escapeLink }),
    readonly: true,
    bwrapBin: bin,
  })
  assert.ok(!escaped.args.includes('/etc'))

  // A symlink pointing at /tmp itself is the parent, not a subdirectory.
  const tmpSelfLink = join(realTmp, `pp-tmp-self-${process.pid}-${Date.now()}`)
  symlinkSync(realTmp, tmpSelfLink)
  t.after(() => rmSync(tmpSelfLink, { force: true }))
  assert.equal(resolveTmpSubdirectoryBind(tmpSelfLink, '/tmp'), null)
})

test('read-only spec strips declared provider keys from env', (t) => {
  const dir = withTempDir(t)
  const bin = fakeBwrapScript(t, dir)
  const spec = withEnv(t,
    { ALPHA_API_KEY: 'alpha-secret' },
    () => buildPiSpawnSpec({
      ...baseSpec(t, { bwrapBin: bin }),
      readonly: true,
      allowedProviderEnvNames: ['ALPHA_API_KEY'],
      allProviderEnvNames: ['ALPHA_API_KEY'],
      stripGatewayKeys: true,
    }),
  )
  assert.equal(spec.env.ALPHA_API_KEY, undefined)
})

test('unknown resolver defaults do not block importing the module', () => {
  assert.equal(typeof resolveDefaultPiCli, 'function')
  assert.equal(typeof resolveDefaultBwrapBin, 'function')
})
