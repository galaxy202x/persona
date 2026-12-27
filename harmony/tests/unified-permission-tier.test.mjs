import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolve } from 'node:path';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8')
      .replace(/@ObservedV2\s*/g, '')
      .replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned), shortCircuit: true };
  }
});

const tierMod = await import('../entry/src/main/ets/core/UnifiedPermissionTier.ts');
const registry = await import('../entry/src/main/ets/core/SettingsV2Registry.ts');
const wizard = await import('../entry/src/main/ets/core/ProviderWizard.ts');
const { PhoneAgentSettings } = await import('../entry/src/main/ets/models/PhoneAgentSettings.ets');

const harmonyRoot = resolve(import.meta.dirname, '..');
const etsRoot = resolve(harmonyRoot, 'entry/src/main/ets');
const resRoot = resolve(harmonyRoot, 'entry/src/main/resources');

function makeHarness(callFn) {
  const state = { generation: 1, scope: 'hub-1/assistant', manager: 'assistant' };
  const accepted = [];
  let refreshed = 0;
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: state.manager },
    machines: [],
    scope: () => state.scope,
    connectionGeneration: () => state.generation,
    owns: (gen, scope) => gen === state.generation && scope === state.scope,
    acceptAssistantSettings: (row) => accepted.push(row),
    refreshAssistantSettings: async () => { refreshed += 1; },
    repo: () => ({ call: callFn })
  };
  return { model, state, accepted, getRefreshed: () => refreshed };
}

test('UnifiedPermissionTier normalizes canonical and legacy strings fail-closed', () => {
  assert.deepEqual(tierMod.UNIFIED_PERMISSION_TIERS, ['default', 'acceptEdits', 'auto', 'bypassPermissions']);
  assert.deepEqual(tierMod.LEGACY_THREE_PERMISSION_TIERS, ['default', 'auto', 'bypassPermissions']);

  assert.equal(tierMod.normalizePermissionTier('default'), 'default');
  assert.equal(tierMod.normalizePermissionTier('plan'), 'default');
  assert.equal(tierMod.normalizePermissionTier('guided'), 'default');
  assert.equal(tierMod.normalizePermissionTier('model_led'), 'default');
  assert.equal(tierMod.normalizePermissionTier('unknown-value'), 'default');
  assert.equal(tierMod.normalizePermissionTier(''), 'default');
  assert.equal(tierMod.normalizePermissionTier(undefined), 'default');

  assert.equal(tierMod.normalizePermissionTier('acceptEdits'), 'acceptEdits');
  assert.equal(tierMod.normalizePermissionTier(' ACCEPTEDITS '), 'acceptEdits');
  assert.equal(tierMod.normalizePermissionTier('auto'), 'auto');
  assert.equal(tierMod.normalizePermissionTier('bypassPermissions'), 'bypassPermissions');
  assert.equal(tierMod.normalizePermissionTier('bypass'), 'bypassPermissions');
  assert.equal(tierMod.normalizePermissionTier('danger'), 'bypassPermissions');
  assert.equal(tierMod.normalizePermissionTier('full'), 'bypassPermissions');
  assert.equal(tierMod.normalizePermissionTier('autonomous'), 'bypassPermissions');
});

test('selectablePermissionTiers matches Web filtering across 4-tier, intermediate, and legacy 3-tier managers', () => {
  // Explicit advertised permission_tiers wins and preserves canonical order.
  assert.deepEqual(
    tierMod.selectablePermissionTiers(['bypassPermissions', 'default', 'unknown', 'auto']),
    ['default', 'auto', 'bypassPermissions']
  );
  assert.deepEqual(
    tierMod.selectablePermissionTiers(['default', 'acceptEdits', 'auto', 'bypassPermissions']),
    ['default', 'acceptEdits', 'auto', 'bypassPermissions']
  );

  // Intermediate 4-tier manager omitting permission_tiers but emitting permission_tier_explicit.
  assert.deepEqual(
    tierMod.selectablePermissionTiers(undefined, { currentTier: 'default', hasExplicitField: true }),
    ['default', 'acceptEdits', 'auto', 'bypassPermissions']
  );

  // Older 3-tier manager omitting both shows 3 tiers, unless currentTier is already acceptEdits.
  assert.deepEqual(
    tierMod.selectablePermissionTiers(undefined, { currentTier: 'default', hasExplicitField: false }),
    ['default', 'auto', 'bypassPermissions']
  );
  assert.deepEqual(
    tierMod.selectablePermissionTiers(undefined, { currentTier: 'acceptEdits', hasExplicitField: false }),
    ['default', 'acceptEdits', 'auto', 'bypassPermissions']
  );

  // Unrecognized advertised list falls back using hasExplicitField/currentTier.
  assert.deepEqual(
    tierMod.selectablePermissionTiers(['legacy_only'], { currentTier: 'auto', hasExplicitField: false }),
    ['default', 'auto', 'bypassPermissions']
  );
});

test('resolveUnifiedPermissionTierState, Cursor authority probe, and payload/echo helpers align with Web', () => {
  // Legacy manager without permission_tier falls back cleanly.
  const legacy = tierMod.resolveUnifiedPermissionTierState({ manager: 'assistant', default_permission_mode: 'auto' });
  assert.equal(legacy.supported, false);

  // Unpersisted 4-tier manager allows explicitly saving the pre-highlighted default tier.
  const unpersisted = tierMod.resolveUnifiedPermissionTierState({
    manager: 'assistant',
    permission_tier: 'default',
    permission_tier_explicit: false,
    permission_tiers: ['default', 'acceptEdits', 'auto', 'bypassPermissions']
  });
  assert.equal(unpersisted.supported, true);
  assert.equal(unpersisted.explicit, false);
  assert.equal(unpersisted.tier, 'default');
  assert.deepEqual(unpersisted.tiers, ['default', 'acceptEdits', 'auto', 'bypassPermissions']);
  assert.equal(tierMod.shouldWritePermissionTier('default', false, 'default'), true);
  assert.equal(tierMod.shouldWritePermissionTier('default', true, 'default'), false);

  // Model-config permission_tier marks explicit true even on older 3-tier managers omitting permission_tier_explicit.
  const older3Tier = tierMod.resolveUnifiedPermissionTierState({ manager: 'assistant', permission_tier: 'auto' }, 'auto');
  assert.equal(older3Tier.supported, true);
  assert.equal(older3Tier.explicit, true);
  assert.deepEqual(older3Tier.tiers, ['default', 'auto', 'bypassPermissions']);

  // Cursor launcher authority resolution (Web ModelProviders.tsx parity).
  assert.equal(tierMod.resolveAuthoritativeCursorPermissionTier('auto', true, undefined), 'auto');
  assert.equal(tierMod.resolveAuthoritativeCursorPermissionTier('default', false, undefined), '');
  assert.equal(tierMod.resolveAuthoritativeCursorPermissionTier('auto', undefined, 'auto'), 'auto');
  assert.equal(tierMod.needsCursorModelConfigTierProbe('auto', undefined), true);
  assert.equal(tierMod.needsCursorModelConfigTierProbe('auto', true), false);
  assert.equal(tierMod.needsCursorModelConfigTierProbe('', false), false);

  // Payloads & echo verification.
  assert.deepEqual(tierMod.buildUnifiedPermissionTierPayload('acceptEdits', false), { permission_tier: 'acceptEdits' });
  assert.deepEqual(
    tierMod.buildUnifiedPermissionTierPayload('bypassPermissions', true),
    { permission_tier: 'bypassPermissions', confirm_autonomous: true }
  );
  assert.equal(tierMod.verifyUnifiedPermissionTierEcho({ manager: 'assistant', permission_tier: 'auto' }, 'assistant', 'auto'), true);
  assert.equal(tierMod.verifyUnifiedPermissionTierEcho({ manager: 'other', permission_tier: 'auto' }, 'assistant', 'auto'), false);
  assert.equal(tierMod.verifyUnifiedPermissionTierEcho({ manager: 'assistant', permission_tier: 'default' }, 'assistant', 'auto'), false);
  assert.equal(tierMod.verifyUnifiedPermissionTierEcho({ permission_tier: 'auto' }, 'assistant', 'auto'), false);
  assert.equal(tierMod.isFullAccessConfirmationRequiredError(400, 'full_access_confirmation_required'), true);
  assert.equal(tierMod.isFullAccessConfirmationRequiredError(400, 'other'), false);
});

test('PhoneAgentSettings.setPermissionTier validates confirm_autonomous, echoes, and unpersisted default save', async () => {
  let currentTier = 'default';
  let explicit = false;
  let mode = 'ok';
  const writes = [];
  const { model, accepted, getRefreshed } = makeHarness(async (path, verb = 'GET', body = {}) => {
    if (path === '/api/v1/model-config') {
      return {
        permission_tier: explicit ? currentTier : undefined,
        purposes: [{ id: 'agent.new', revision: 1, effective: { permission_mode: currentTier } }]
      };
    }
    if (path === '/api/v1/model-roles') return { roles: {} };
    assert.equal(path, '/api/v1/assistant');
    if (verb === 'GET') {
      return {
        manager: 'assistant',
        permission_tier: currentTier,
        permission_tier_explicit: explicit,
        permission_tiers: ['default', 'acceptEdits', 'auto', 'bypassPermissions']
      };
    }
    writes.push(body);
    if (mode === 'wrong_manager') {
      return { manager: 'other', permission_tier: body.permission_tier };
    }
    if (mode === 'wrong_tier') {
      return { manager: 'assistant', permission_tier: currentTier };
    }
    if (mode === 'need_confirm') {
      throw Object.assign(new Error('full_access_confirmation_required'), { status: 400, code: 'full_access_confirmation_required' });
    }
    currentTier = body.permission_tier;
    explicit = true;
    return {
      manager: 'assistant',
      permission_tier: currentTier,
      permission_tier_explicit: true,
      permission_tiers: ['default', 'acceptEdits', 'auto', 'bypassPermissions'],
      default_permission_mode: currentTier
    };
  });

  const form = new PhoneAgentSettings();
  await form.open(model, 'phone_default_permissions');
  await form.loadAgentPermissions();
  assert.equal(form.unifiedPermissionTierState().supported, true);
  assert.equal(form.unifiedPermissionTierState().explicit, false);

  // Unpersisted default tier can be explicitly saved.
  assert.equal(await form.setPermissionTier('default', false), true);
  assert.deepEqual(writes.at(-1), { permission_tier: 'default' });
  assert.equal(form.unifiedPermissionTierState().explicit, true);
  assert.equal(accepted.length, 1);
  assert.equal(getRefreshed(), 1);

  // Repeating an already-persisted tier is a no-op.
  const countBeforeNoop = writes.length;
  assert.equal(await form.setPermissionTier('default', false), true);
  assert.equal(writes.length, countBeforeNoop);

  // Switching to acceptEdits writes without confirm_autonomous.
  assert.equal(await form.setPermissionTier('acceptEdits', false), true);
  assert.deepEqual(writes.at(-1), { permission_tier: 'acceptEdits' });
  assert.equal(form.data.permission_tier, 'acceptEdits');

  // Escalating to bypassPermissions without confirmFullAccess is refused client-side.
  const countBeforeBypassRefuse = writes.length;
  assert.equal(await form.setPermissionTier('bypassPermissions', false), false);
  assert.equal(writes.length, countBeforeBypassRefuse);

  // Escalating to bypassPermissions with confirmFullAccess sends confirm_autonomous: true.
  assert.equal(await form.setPermissionTier('bypassPermissions', true), true);
  assert.deepEqual(writes.at(-1), { permission_tier: 'bypassPermissions', confirm_autonomous: true });
  assert.equal(form.data.permission_tier, 'bypassPermissions');

  // Mismatched manager or mismatched tier echo rolls back and sets unified_permission_unconfirmed.
  for (const kind of ['wrong_manager', 'wrong_tier']) {
    mode = kind;
    assert.equal(await form.setPermissionTier('auto', false), false);
    assert.equal(form.data.permission_tier, 'bypassPermissions');
    assert.equal(form.notice, 'unified_permission_unconfirmed');
  }

  // Server 400 full_access_confirmation_required rolls back and raises fullAccessConfirmationRequired.
  mode = 'ok';
  assert.equal(await form.setPermissionTier('auto', false), true);
  mode = 'need_confirm';
  assert.equal(await form.setPermissionTier('bypassPermissions', true), false);
  assert.equal(form.data.permission_tier, 'auto');
  assert.equal(form.fullAccessConfirmationRequired, true);
});

test('PhoneAgentSettings.setPermissionTier preserves legacy 3-tier capability detection after save (#42760)', async () => {
  let currentTier = 'default';
  const { model } = makeHarness(async (path, verb = 'GET', body = {}) => {
    if (path === '/api/v1/model-config') return { purposes: [] };
    if (path === '/api/v1/model-roles') return { roles: {} };
    assert.equal(path, '/api/v1/assistant');
    if (verb === 'PUT') currentTier = body.permission_tier;
    // Legacy 3-tier manager omits permission_tier_explicit and permission_tiers.
    return { manager: 'assistant', permission_tier: currentTier };
  });

  const form = new PhoneAgentSettings();
  await form.open(model, 'phone_default_permissions');
  await form.loadAgentPermissions();
  assert.deepEqual(form.unifiedPermissionTierState().tiers, ['default', 'auto', 'bypassPermissions']);
  assert.equal(form.unifiedPermissionTierState().explicit, false);

  assert.equal(await form.setPermissionTier('auto', false), true);
  const afterSave = form.unifiedPermissionTierState();
  assert.equal(afterSave.tier, 'auto');
  assert.equal(afterSave.explicit, true);
  assert.equal(afterSave.hasExplicitField, false);
  assert.deepEqual(afterSave.tiers, ['default', 'auto', 'bypassPermissions']);
  assert.equal(await form.setPermissionTier('acceptEdits', false), false);
});

test('SettingsV2Registry snapshot & modified categories and ProviderWizard default_permission_mode parsing', () => {
  const snap = registry.assistantSnapshotFromRecord({
    permission_tier: 'acceptEdits',
    permission_tier_explicit: true,
    permission_tiers: ['default', 'acceptEdits', 'auto', 'bypassPermissions']
  });
  assert.equal(snap.permission_tier, 'acceptEdits');
  assert.equal(snap.permission_tier_explicit, true);
  assert.deepEqual(snap.permission_tiers, ['default', 'acceptEdits', 'auto', 'bypassPermissions']);
  assert.equal(registry.modifiedSettingsV2Categories(snap, {}).has('safety'), true);

  const defaultSnap = registry.assistantSnapshotFromRecord({
    permission_tier: 'default',
    permission_tier_explicit: true
  });
  assert.equal(registry.modifiedSettingsV2Categories(defaultSnap, {}).has('safety'), false);

  const parsedLauncher = wizard.parseLauncherView({
    name: 'cursor',
    source: 'path',
    agent: 'cursor',
    default_permission_mode: 'acceptEdits'
  });
  assert.equal(parsedLauncher?.default_permission_mode, 'acceptEdits');
});

test('HarmonyOS native UI pages wire unified permission selector, managed Automation rows, and Cursor launcher detail', () => {
  const permSrc = readFileSync(resolve(etsRoot, 'components/PhoneDefaultPermissionSection.ets'), 'utf8');
  assert.match(permSrc, /if \(this\.unifiedTierSupported\)/);
  assert.match(permSrc, /settings\.unified_permission_tier/);
  assert.match(permSrc, /settings\.unified_permission\.unpersisted/);
  assert.match(permSrc, /settings\.unified_permission\.full_confirm\.submit/);
  assert.match(permSrc, /onDisappear:\s*\(\)\s*=>\s*\{[\s\S]*this\.radioEpoch\+\+;/);
  assert.match(permSrc, /settings\.supervision_scope/);

  const agentPageSrc = readFileSync(resolve(etsRoot, 'components/PhoneAgentSettingsPage.ets'), 'utf8');
  assert.match(agentPageSrc, /settings\.agent\.park_watch_managed/);
  assert.match(agentPageSrc, /settings\.agent\.orchestration\.managed/);
  assert.match(agentPageSrc, /key === 'park_watch_auto_approve' && this\.hasUnifiedPermissionTier\(\)/);

  const launcherSrc = readFileSync(resolve(etsRoot, 'components/ModelLaunchersDirectory.ets'), 'utf8');
  assert.match(launcherSrc, /launcher\.detail\.cursor_permissions/);
  assert.match(launcherSrc, /launcher\.detail\.cursor_permissions\.open/);
  assert.match(launcherSrc, /launcher\.detail\.cursor_permissions\.select/);
  assert.match(launcherSrc, /resolveAuthoritativeCursorPermissionTier/);
});

test('Unified permission tier localization files cover all 4 HarmonyOS locales with no key collisions', () => {
  const expectedKeys = [
    'unified_permission_title',
    'unified_permission_scope',
    'unified_permission_ask_detail',
    'unified_permission_accept_edits_detail',
    'unified_permission_auto_detail',
    'unified_permission_full_detail',
    'unified_permission_unpersisted_hint',
    'unified_permission_unpersisted_action',
    'unified_permission_saved',
    'unified_permission_unconfirmed',
    'unified_permission_full_confirm_title',
    'unified_permission_full_confirm_intro',
    'unified_permission_full_confirm_boundary_secrets',
    'unified_permission_full_confirm_boundary_readonly',
    'unified_permission_full_confirm_boundary_downgrade',
    'unified_permission_full_confirm_action',
    'unified_permission_managed_hint',
    'unified_permission_cursor_hint',
    'unified_permission_open_settings'
  ];

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const filePath = resolve(resRoot, `${locale}/element/unified_permission_tier.json`);
    assert.equal(existsSync(filePath), true, `Missing locale file: ${filePath}`);
    const parsed = JSON.parse(readFileSync(filePath, 'utf8'));
    const keys = new Map();
    for (const entry of parsed.string || []) {
      assert.equal(typeof entry.value, 'string');
      assert.notEqual(entry.value.trim(), '', `Empty translation for ${locale}:${entry.name}`);
      keys.set(entry.name, entry.value);
    }
    for (const key of expectedKeys) {
      assert.equal(keys.has(key), true, `Missing key ${key} in ${locale}`);
    }
    assert.match(keys.get('unified_permission_unpersisted_action'), /\{mode\}/);

    const elemDir = resolve(resRoot, `${locale}/element`);
    for (const fileName of readdirSync(elemDir)) {
      if (fileName === 'unified_permission_tier.json' || !fileName.endsWith('.json')) continue;
      const other = JSON.parse(readFileSync(resolve(elemDir, fileName), 'utf8'));
      for (const entry of other.string || []) {
        assert.equal(keys.has(entry.name), false, `Duplicate key ${entry.name} in ${locale}/element/${fileName}`);
      }
    }
  }
});
