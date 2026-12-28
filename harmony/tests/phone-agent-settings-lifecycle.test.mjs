import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier.endsWith('/core/PhoneSettingsPermissions') ||
      specifier.endsWith('/core/IdleCloseSettings') ||
      specifier.endsWith('/core/AutomationGovernanceGuards') ||
      specifier.endsWith('/core/UnifiedPermissionTier')
    ) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/PhoneAgentSettings.ets') && specifier === './Wire') {
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
  }
});

const { PhoneAgentSettings } = await import('../entry/src/main/ets/models/PhoneAgentSettings.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

async function flushMicrotasks(rounds = 15) {
  for (let i = 0; i < rounds; i++) {
    await Promise.resolve();
  }
}

function makeHarness(request) {
  const calls = [];
  const state = { generation: 1, scope: 'work', connected: true };
  const machine = ResourceRow.from({ id: 'mac-1', machine_id: 'mac-1', manager: 'work', state: 'online' }, 'machine');
  const repository = {
    async call(path, verb = 'GET', body = {}, op = '', admit) {
      calls.push({ path, verb, body, op });
      return request(path, verb, body, admit);
    }
  };
  const model = {
    profile: { id: 'h-1', manager: 'work' },
    machines: [machine],
    get connected() { return state.connected; },
    demo: false,
    repo: () => repository,
    connectionGeneration: () => state.generation,
    scope: () => state.scope,
    owns: (gen, scope) => state.connected && gen === state.generation && scope === state.scope
  };
  return { model, state, calls };
}

function mulberry32(seed) {
  let a = seed >>> 0;
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

test('setAgentDefaultPermission releases savingAgentPermissions when concurrent serial-bumping write runs and does not clear a reopened save', async () => {
  const patchGates = [Promise.withResolvers(), Promise.withResolvers()];
  let patchIdx = 0;
  const env = makeHarness(async (path, verb, body) => {
    if (path === '/api/v1/assistant' && verb === 'GET') {
      return { manager: 'work', default_permission_mode: 'default' };
    }
    if (path === '/api/v1/model-config' && verb === 'GET') {
      return {
        permission_tier: 'default',
        purposes: [{ id: 'agent.new', revision: 1, permission_mode: 'default' }]
      };
    }
    if (path === '/api/v1/model-roles' && verb === 'GET') {
      return { revision: 1, roles: {} };
    }
    if (path === '/api/v1/model-config/purposes/agent.new' && verb === 'PATCH') {
      return patchGates[patchIdx++].promise;
    }
    if (path === '/api/v1/assistant' && verb === 'PUT') {
      return { manager: 'work', default_permission_mode: body.default_permission_mode };
    }
    return {};
  });

  const form = new PhoneAgentSettings();
  await form.open(env.model, 'phone_default_permissions');
  await form.loadAgentPermissions();

  // Start PATCH agent.new (uses current serial, sets savingAgentPermissions = true).
  const patchA = form.setAgentDefaultPermission('acceptEdits');
  await flushMicrotasks();
  assert.equal(form.savingAgentPermissions, true);

  // Concurrent conversation permission save increments this.serial while PATCH is in flight.
  assert.equal(await form.setConversationPermission('acceptEdits'), true);

  // Now PATCH completes; savingAgentPermissions must NOT stay permanently wedged true.
  patchGates[0].resolve({ purpose: { id: 'agent.new', revision: 2, permission_mode: 'acceptEdits' } });
  assert.equal(await patchA, false);
  assert.equal(form.savingAgentPermissions, false, 'savingAgentPermissions must not deadlock when serial increments mid-flight');

  // Now test close() -> reopen() -> new save: a late settling pre-close save must NOT clear the new save's flag.
  patchGates.push(Promise.withResolvers());
  const patchB = form.setAgentDefaultPermission('plan');
  await flushMicrotasks();
  assert.equal(form.savingAgentPermissions, true);

  await form.open(env.model, 'phone_default_permissions');
  await form.loadAgentPermissions();
  const patchC = form.setAgentDefaultPermission('auto');
  await flushMicrotasks();
  assert.equal(form.savingAgentPermissions, true);

  // Stale pre-close patchB settles while patchC is still in flight.
  patchGates[1].resolve({ purpose: { id: 'agent.new', revision: 3, permission_mode: 'plan' } });
  assert.equal(await patchB, false);
  assert.equal(form.savingAgentPermissions, true, 'pre-close save must not clear reopened session savingAgentPermissions');

  patchGates[2].resolve({ purpose: { id: 'agent.new', revision: 4, permission_mode: 'auto' } });
  assert.equal(await patchC, true);
  assert.equal(form.savingAgentPermissions, false);
});

test('setPermissionTier and setConversationPermission release saving and roll back optimistic writes when ownership drops mid-PUT', async () => {
  for (const outcome of ['reject', 'resolve']) {
    const putGate = Promise.withResolvers();
    const env = makeHarness(async (path, verb) => {
      if (path === '/api/v1/assistant' && verb === 'GET') {
        return {
          manager: 'work',
          permission_tier: 'default',
          permission_tier_explicit: true,
          permission_tiers: ['plan', 'default', 'acceptEdits', 'bypassPermissions'],
          default_permission_mode: 'default'
        };
      }
      if (path === '/api/v1/assistant' && verb === 'PUT') {
        return putGate.promise;
      }
      return {};
    });

    const form = new PhoneAgentSettings();
    await form.open(env.model, 'phone_default_permissions');
    form.modelConfigPermissionTier = 'default';

    const saving = form.setPermissionTier('acceptEdits');
    await flushMicrotasks();
    assert.equal(form.saving, true);
    assert.equal(form.data['permission_tier'], 'acceptEdits');
    assert.equal(form.modelConfigPermissionTier, 'acceptEdits');

    // Ownership generation bumps while PUT is in flight.
    env.state.generation++;
    if (outcome === 'reject') {
      putGate.reject(new Error('disconnected'));
    } else {
      putGate.resolve({
        manager: 'work',
        permission_tier: 'acceptEdits',
        permission_tier_explicit: true,
        default_permission_mode: 'acceptEdits'
      });
    }

    assert.equal(await saving, false);
    assert.equal(form.saving, false, `saving must not wedge true after ownership change (${outcome})`);
    assert.equal(form.data['permission_tier'], 'default', `optimistic permission_tier must roll back (${outcome})`);
    assert.equal(form.modelConfigPermissionTier, 'default', `optimistic modelConfigPermissionTier must roll back (${outcome})`);
  }

  // Also verify setConversationPermission rollback + saving release on ownership drop.
  const convGate = Promise.withResolvers();
  const env2 = makeHarness(async (path, verb) => {
    if (path === '/api/v1/assistant' && verb === 'GET') {
      return { manager: 'work', default_permission_mode: 'default' };
    }
    if (path === '/api/v1/assistant' && verb === 'PUT') {
      return convGate.promise;
    }
    return {};
  });
  const form2 = new PhoneAgentSettings();
  await form2.open(env2.model, 'phone_default_permissions');
  const convSaving = form2.setConversationPermission('plan');
  await flushMicrotasks();
  assert.equal(form2.saving, true);
  assert.equal(form2.data['default_permission_mode'], 'plan');
  env2.state.generation++;
  convGate.reject(new Error('disconnected'));
  assert.equal(await convSaving, false);
  assert.equal(form2.saving, false);
  assert.equal(form2.data['default_permission_mode'], 'default');
});

test('setGovernanceGuard releases saving and rolls back optimistic flag when ownership drops mid-PUT', async () => {
  for (const outcome of ['reject', 'resolve']) {
    const putGate = Promise.withResolvers();
    const env = makeHarness(async (path, verb) => {
      if (path === '/api/v1/assistant' && verb === 'GET') {
        return {
          manager: 'work',
          owner_editable: true,
          park_watch_auto_approve: false
        };
      }
      if (path === '/api/v1/assistant' && verb === 'PUT') {
        return putGate.promise;
      }
      return {};
    });

    const form = new PhoneAgentSettings();
    await form.open(env.model, 'phone_agent_followup');

    const saving = form.setOption('park_watch_auto_approve', true);
    await flushMicrotasks();
    assert.equal(form.saving, true);
    assert.equal(form.data['park_watch_auto_approve'], true);

    env.state.generation++;
    if (outcome === 'reject') {
      putGate.reject(new Error('disconnected'));
    } else {
      putGate.resolve({ manager: 'work', owner_editable: true, park_watch_auto_approve: true });
    }

    assert.equal(await saving, false);
    assert.equal(form.saving, false, `setGovernanceGuard must release saving (${outcome})`);
    assert.equal(form.data['park_watch_auto_approve'], false, `setGovernanceGuard must roll back optimistic value (${outcome})`);
  }
});

test('read and write release loading and saving flags when ownership drops mid-request', async () => {
  const readGate = Promise.withResolvers();
  const writeGate = Promise.withResolvers();
  let holdNextRead = false;
  const env = makeHarness(async (_path, verb) => {
    if (verb === 'GET') {
      if (holdNextRead) {
        holdNextRead = false;
        return readGate.promise;
      }
      return { agent_tasks: true };
    }
    if (verb === 'PUT') {
      return writeGate.promise;
    }
    return {};
  });

  const form = new PhoneAgentSettings();
  await form.open(env.model, 'phone_agent_followup');

  // Test write() ownership drop
  const writing = form.setOption('agent_tasks', false);
  await flushMicrotasks();
  assert.equal(form.saving, true);
  env.state.generation++;
  writeGate.reject(new Error('disconnected'));
  assert.equal(await writing, false);
  assert.equal(form.saving, false, 'write() must release saving when ownership drops');

  // Reopen at new generation and test read() ownership drop
  await form.open(env.model, 'phone_agent_followup');
  holdNextRead = true;
  const reading = form.read();
  await flushMicrotasks();
  assert.equal(form.loading, true);
  env.state.generation++;
  readGate.reject(new Error('disconnected'));
  await reading;
  assert.equal(form.loading, false, 'read() must release loading when ownership drops');
});

test('stale loadAgentPermissions cannot overwrite a fresher save or newer loadAgentPermissions', async () => {
  const catalogGate1 = Promise.withResolvers();
  const rolesGate1 = Promise.withResolvers();
  let catalogCalls = 0;
  let rolesCalls = 0;
  const env = makeHarness(async (path, verb) => {
    if (path === '/api/v1/assistant' && verb === 'GET') {
      return { manager: 'work', default_permission_mode: 'default' };
    }
    if (path === '/api/v1/model-config' && verb === 'GET') {
      catalogCalls++;
      if (catalogCalls === 1) {
        return {
          permission_tier: 'default',
          purposes: [{ id: 'agent.new', revision: 1, permission_mode: 'default' }]
        };
      }
      if (catalogCalls === 2) return catalogGate1.promise;
      return {
        permission_tier: 'acceptEdits',
        purposes: [{ id: 'agent.new', revision: 3, permission_mode: 'acceptEdits' }]
      };
    }
    if (path === '/api/v1/model-roles' && verb === 'GET') {
      rolesCalls++;
      if (rolesCalls === 1) return { revision: 1, roles: { worker: { permission_mode: 'default' } } };
      if (rolesCalls === 2) return rolesGate1.promise;
      return { revision: 3, roles: { worker: { permission_mode: 'acceptEdits' } } };
    }
    if (path === '/api/v1/model-config/purposes/agent.new' && verb === 'PATCH') {
      return { purpose: { id: 'agent.new', revision: 2, permission_mode: 'plan' } };
    }
    return {};
  });

  const form = new PhoneAgentSettings();
  await form.open(env.model, 'phone_default_permissions');
  await form.loadAgentPermissions();

  // Start a slow refresh, then commit a save while it is still in flight.
  const slowLoad = form.loadAgentPermissions();
  await flushMicrotasks();
  assert.equal(await form.setAgentDefaultPermission('plan'), true);
  assert.equal(form.agentDefaultPurpose['permission_mode'], 'plan');

  // Stale load resolves with old revision 1; it must NOT overwrite the rev 2 save.
  catalogGate1.resolve({
    permission_tier: 'default',
    purposes: [{ id: 'agent.new', revision: 1, permission_mode: 'default' }]
  });
  rolesGate1.resolve({ revision: 1, roles: { worker: { permission_mode: 'default' } } });
  await slowLoad;
  assert.equal(form.agentDefaultPurpose['permission_mode'], 'plan', 'stale loadAgentPermissions must not clobber saved purpose');
});

test('seeded interleaving property: concurrent reads, writes, ownership drops, and close/reopen never wedge flags or leak stale state', async () => {
  const SEEDS = 50;
  const STEPS_PER_SEED = 40;
  const TIERS = ['plan', 'default', 'acceptEdits'];
  const SCOPES = ['main_only', 'supervised', 'all', 'off'];

  for (let seed = 1; seed <= SEEDS; seed++) {
    const rand = mulberry32(seed * 2654435761);
    const pending = [];
    let rev = 1;
    let currentTier = 'default';
    let currentGuard = false;
    let currentTask = true;
    let currentPurposeMode = 'default';
    let currentSupervision = 'supervised';

    const env = makeHarness((path, verb, body) => {
      const gate = Promise.withResolvers();
      pending.push({ path, verb, body, gate });
      return gate.promise;
    });

    const form = new PhoneAgentSettings();
    const ops = [];
    let closed = true;
    let page = 'phone_default_permissions';

    const settleOne = async (idx) => {
      const [item] = pending.splice(idx, 1);
      const shouldFail = rand() < 0.35;
      if (shouldFail) {
        const status = rand() < 0.3 ? 409 : 500;
        item.gate.reject(Object.assign(new Error('network_error'), { status }));
      } else if (item.path === '/api/v1/assistant' && item.verb === 'GET') {
        item.gate.resolve({
          manager: 'work',
          owner_editable: true,
          park_watch_auto_approve: currentGuard,
          agent_tasks: currentTask,
          agent_card_supervision: currentSupervision,
          permission_tier: currentTier,
          permission_tier_explicit: true,
          permission_tiers: ['plan', 'default', 'acceptEdits', 'bypassPermissions'],
          default_permission_mode: currentTier
        });
      } else if (item.path === '/api/v1/assistant' && item.verb === 'PUT') {
        if (typeof item.body.permission_tier === 'string') currentTier = item.body.permission_tier;
        if (typeof item.body.default_permission_mode === 'string') currentTier = item.body.default_permission_mode;
        if (typeof item.body.park_watch_auto_approve === 'boolean') currentGuard = item.body.park_watch_auto_approve;
        if (typeof item.body.agent_tasks === 'boolean') currentTask = item.body.agent_tasks;
        if (typeof item.body.agent_card_supervision === 'string') currentSupervision = item.body.agent_card_supervision;
        item.gate.resolve({
          manager: 'work',
          owner_editable: true,
          park_watch_auto_approve: currentGuard,
          agent_tasks: currentTask,
          agent_card_supervision: currentSupervision,
          permission_tier: currentTier,
          permission_tier_explicit: true,
          permission_tiers: ['plan', 'default', 'acceptEdits', 'bypassPermissions'],
          default_permission_mode: currentTier
        });
      } else if (item.path === '/api/v1/model-config' && item.verb === 'GET') {
        item.gate.resolve({
          permission_tier: currentTier,
          purposes: [{ id: 'agent.new', revision: rev, permission_mode: currentPurposeMode }]
        });
      } else if (item.path === '/api/v1/model-roles' && item.verb === 'GET') {
        item.gate.resolve({
          revision: rev,
          roles: { worker: { permission_mode: currentPurposeMode } }
        });
      } else if (item.path.startsWith('/api/v1/model-config/purposes/')) {
        rev++;
        currentPurposeMode = item.body.permission_mode || currentPurposeMode;
        item.gate.resolve({ purpose: { id: 'agent.new', revision: rev, permission_mode: currentPurposeMode } });
      } else if (item.path.startsWith('/api/v1/model-roles/')) {
        rev++;
        currentPurposeMode = item.body.permission_mode || currentPurposeMode;
        item.gate.resolve({ revision: rev, roles: { worker: { permission_mode: currentPurposeMode } } });
      } else {
        item.gate.resolve({});
      }
      await flushMicrotasks(4);
    };

    for (let step = 0; step < STEPS_PER_SEED; step++) {
      const r = rand();
      if (r < 0.14) {
        page = rand() < 0.5 ? 'phone_default_permissions' : 'phone_agent_followup';
        env.state.connected = true;
        closed = false;
        ops.push(form.open(env.model, page));
      } else if (r < 0.22) {
        form.close();
        closed = true;
      } else if (r < 0.30) {
        env.state.generation++;
      } else if (r < 0.36) {
        ops.push(form.read());
      } else if (r < 0.44) {
        ops.push(form.loadAgentPermissions());
      } else if (r < 0.52) {
        ops.push(form.setAgentDefaultPermission(TIERS[Math.floor(rand() * TIERS.length)]));
      } else if (r < 0.58) {
        ops.push(form.setAgentCardSupervision(SCOPES[Math.floor(rand() * SCOPES.length)]));
      } else if (r < 0.64) {
        ops.push(form.setRolePermission('worker', TIERS[Math.floor(rand() * TIERS.length)]));
      } else if (r < 0.70) {
        ops.push(form.setPermissionTier(TIERS[Math.floor(rand() * TIERS.length)]));
      } else if (r < 0.76) {
        ops.push(form.setConversationPermission(TIERS[Math.floor(rand() * TIERS.length)]));
      } else if (r < 0.82) {
        ops.push(form.setOption('park_watch_auto_approve', rand() < 0.5));
      } else if (r < 0.88) {
        ops.push(form.setOption('agent_tasks', rand() < 0.5));
      } else if (pending.length > 0) {
        await settleOne(Math.floor(rand() * pending.length));
      }
      await flushMicrotasks(2);
    }

    // Drain all remaining in-flight requests in seeded random order.
    while (pending.length > 0) {
      await settleOne(Math.floor(rand() * pending.length));
    }
    await Promise.allSettled(ops);
    await flushMicrotasks(8);

    // Quiescence invariants: no permanently wedged flags!
    assert.equal(form.loading, false, `seed=${seed}: loading wedged true at quiescence`);
    assert.equal(form.saving, false, `seed=${seed}: saving wedged true at quiescence`);
    assert.equal(form.savingAgentPermissions, false, `seed=${seed}: savingAgentPermissions wedged true at quiescence`);

    if (closed) {
      assert.deepEqual(form.data, {}, `seed=${seed}: closed form leaked stale data`);
      assert.deepEqual(form.agentDefaultPurpose, {}, `seed=${seed}: closed form leaked stale agentDefaultPurpose`);
      assert.deepEqual(form.modelRolesView, {}, `seed=${seed}: closed form leaked stale modelRolesView`);
      assert.equal(form.modelConfigPermissionTier, '', `seed=${seed}: closed form leaked stale modelConfigPermissionTier`);
    }
  }
});
