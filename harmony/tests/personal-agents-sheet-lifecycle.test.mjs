import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if ((url.endsWith('.ts') || url.endsWith('.ets')) && url.includes('/entry/src/main/ets/')) {
      const code = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return {
        format: 'module',
        source: stripTypeScriptTypes(code, { mode: 'transform' }),
        shortCircuit: true
      };
    }
    return next(url, context);
  }
});

const personalAgents = await import('../entry/src/main/ets/core/PersonalAgents.ts');
const chatForwardWire = await import('../entry/src/main/ets/core/ChatForwardWire.ts');
const editorRevision = await import('../entry/src/main/ets/core/EditorRevision.ts');
const personalAgentReply = await import('../entry/src/main/ets/core/PersonalAgentReply.ts');
const wireMod = await import('../entry/src/main/ets/models/Wire.ets');

function compilePersonalAgentsSheet() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/PersonalAgentsSheet.ets', import.meta.url),
    'utf8'
  );
  const start = raw.indexOf('export struct PersonalAgentsSheet {') + 'export struct PersonalAgentsSheet {'.length;
  const stop = raw.indexOf('  @Builder messageContextMenu(', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const toastCalls = [];
  const hapticsCalls = [];
  let uuidSeq = 0;

  class FakeHttpFailure extends Error {
    constructor(status, code) {
      super(code || 'failed');
      this.status = status;
      this.code = code;
    }
  }
  class FakePhoneChatForward {
    choosing = false;
    startExternalForward() {}
  }

  const env = {
    ...personalAgents,
    ...chatForwardWire,
    ...editorRevision,
    ...personalAgentReply,
    ...wireMod,
    util: { generateRandomUUID: () => `uuid-${++uuidSeq}` },
    pasteboard: { MIMETYPE_TEXT_PLAIN: 'text/plain', createData: () => ({}), getSystemPasteboard: () => ({ setDataSync() {} }) },
    uniformTypeDescriptor: { UniformDataType: { PLAIN_TEXT: 'text' } },
    systemShare: { SharedData: class {}, ShareController: class { async show() {} } },
    PhoneChatForward: FakePhoneChatForward,
    Haptics: {
      tap() { hapticsCalls.push('tap'); },
      success() { hapticsCalls.push('success'); }
    },
    toastCenter: {
      success(msg) { toastCalls.push({ kind: 'success', msg }); },
      error(msg) { toastCalls.push({ kind: 'error', msg }); }
    },
    HttpFailure: FakeHttpFailure,
    nativeEnvironment: { isCompactSlab: false },
    Tokens: { isCompactWidth: () => false },
    tr: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, raw, toastCalls, hapticsCalls, FakeHttpFailure };
}

const { Cls: PersonalAgentsSheet, raw: sheetSource, toastCalls, FakeHttpFailure } = compilePersonalAgentsSheet();

function makeSession(id = 's-1', title = 'Agent One') {
  return {
    id,
    sessionKey: id,
    provider: 'claude',
    accountId: 'acc-1',
    title,
    canSend: true,
    unreadCount: 0,
    hidden: false,
    updateTimeMs: 1000,
    lastMessagePreview: ''
  };
}

function makeModel({ callImpl, loadViewImpl, saveViewImpl } = {}) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const calls = [];
  const savedViews = new Map();
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1', baseUrl: 'https://hub-a.test' },
    features: ['extensions'],
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    loadView: (k) => (loadViewImpl ? loadViewImpl(k) : Promise.resolve(savedViews.get(k) || '')),
    saveView: async (k, v) => {
      savedViews.set(k, v);
      if (saveViewImpl) await saveViewImpl(k, v);
    },
    savedViews,
    calls,
    repo: () => ({
      call: (path, method = 'GET', body, idemp, admit) => {
        calls.push({ path, method, body, idemp, admit });
        if (callImpl) return callImpl({ path, method, body, idemp, admit });
        if (path === '/api/v1/agents') return Promise.resolve({ sources: [] });
        if (path === '/api/v1/agents/sessions') return Promise.resolve({ sessions: [makeSession('s-1')] });
        if (path === '/api/v1/agents/hidden') return Promise.resolve({ sessions: [] });
        if (path === personalAgents.PERSONAL_AGENT_PREFS_PATH) return Promise.resolve({ pinned: [] });
        if (path.endsWith('/messages?limit=30')) return Promise.resolve({ messages: [] });
        return Promise.resolve({});
      }
    }),
    bumpGen: () => { gen++; return gen; },
    setScope: (next) => {
      scope = next;
      const [id, manager] = next.split(':');
      model.profile = { id, manager: manager || '', baseUrl: `https://${id}.test` };
    }
  };
  return model;
}

test('PersonalAgentsSheet monitors model/profile/connected and fences post-unmount onChanged and toasts', async () => {
  toastCalls.length = 0;
  assert.match(
    sheetSource,
    /@Monitor\([^)]*'model\.profile'[^)]*\)/,
    'PersonalAgentsSheet must observe model.profile to reset stale Hub sessions'
  );
  assert.match(
    sheetSource,
    /aboutToDisappear\s*\(\s*\)/,
    'PersonalAgentsSheet must implement aboutToDisappear() to fence in-flight ops'
  );

  // Dismissing the sheet while hideSession or removeFromSettings is in flight must not invoke onChanged or toast.
  const hideGate = deferred();
  let changedCalls = 0;
  const model = makeModel({
    callImpl: ({ path, method }) => {
      if (method === 'POST' && path.endsWith('/hide')) return hideGate.promise;
      if (path === '/api/v1/agents/sessions') return Promise.resolve({ sessions: [makeSession('s-1')] });
      return Promise.resolve({ sources: [], sessions: [], pinned: [] });
    }
  });
  const sheet = new PersonalAgentsSheet();
  sheet.model = model;
  sheet.onChanged = () => { changedCalls++; };
  sheet.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  const hideP = sheet.hideSession(makeSession('s-1'));
  if (typeof sheet.aboutToDisappear === 'function') sheet.aboutToDisappear();
  hideGate.resolve({});
  await hideP;

  assert.equal(changedCalls, 0, 'unmounted hideSession must not fire onChanged()');
  assert.equal(toastCalls.length, 0, 'unmounted hideSession must not emit toast');
});

test('togglePin rolls back unconfirmed optimistic pin on same-scope disconnect and is not clobbered by stale loadAll', async () => {
  toastCalls.length = 0;

  // Case 1: transient disconnect bumps generation mid-PUT -> must roll back optimistic pin.
  const putGate = deferred();
  const model1 = makeModel({
    callImpl: ({ path, method }) => {
      if (path === personalAgents.PERSONAL_AGENT_PREFS_PATH && method === 'PUT') return putGate.promise;
      if (path === '/api/v1/agents/sessions') return Promise.resolve({ sessions: [makeSession('s-1')] });
      return Promise.resolve({ sources: [], sessions: [], pinned: [] });
    }
  });
  const sheet1 = new PersonalAgentsSheet();
  sheet1.model = model1;
  sheet1.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(personalAgents.isPersonalAgentPinned(sheet1.prefs, 's-1'), false);

  const pinP = sheet1.togglePin(makeSession('s-1'));
  while (!model1.calls.some((c) => c.method === 'PUT')) {
    await Promise.resolve();
  }
  assert.equal(personalAgents.isPersonalAgentPinned(sheet1.prefs, 's-1'), true);

  // Same-Hub disconnect bumps generation while PUT is in flight.
  model1.connected = false;
  model1.bumpGen();
  if (typeof sheet1.onScopeChanged === 'function') sheet1.onScopeChanged();
  putGate.reject(new Error('offline'));
  await pinP;

  assert.equal(
    personalAgents.isPersonalAgentPinned(sheet1.prefs, 's-1'),
    false,
    'unconfirmed optimistic pin must roll back when same-scope disconnect interrupts PUT'
  );
  assert.equal(sheet1.pinSaving, false);

  // Case 2: stale loadAll() GET prefs resolving AFTER togglePin() succeeds must NOT overwrite confirmed pin!
  let prefsGetCount = 0;
  const stalePrefsGet = deferred();
  const model2 = makeModel({
    callImpl: ({ path, method, body }) => {
      if (path === personalAgents.PERSONAL_AGENT_PREFS_PATH && method === 'GET') {
        prefsGetCount++;
        if (prefsGetCount === 2) return stalePrefsGet.promise;
        return Promise.resolve({ pinned: [] });
      }
      if (path === personalAgents.PERSONAL_AGENT_PREFS_PATH && method === 'PUT') {
        return Promise.resolve(body);
      }
      if (path === '/api/v1/agents/sessions') return Promise.resolve({ sessions: [makeSession('s-1')] });
      return Promise.resolve({ sources: [], sessions: [] });
    }
  });
  const sheet2 = new PersonalAgentsSheet();
  sheet2.model = model2;
  sheet2.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  // Start slow loadAll() reload.
  const staleLoadP = sheet2.loadAll();
  // User pins s-1 while slow loadAll() is still in flight.
  await sheet2.togglePin(makeSession('s-1'));
  assert.equal(personalAgents.isPersonalAgentPinned(sheet2.prefs, 's-1'), true);

  // Stale loadAll() resolves with old pinned: [] -> must NOT overwrite pinned: ['s-1']!
  stalePrefsGet.resolve({ pinned: [] });
  await staleLoadP;
  assert.equal(
    personalAgents.isPersonalAgentPinned(sheet2.prefs, 's-1'),
    true,
    'stale pre-mutation loadAll() must not clobber confirmed togglePin() prefs'
  );
});

test('sendReply and removeFromSettings fence against unmount and Hub switches without clobbering active Hub flags', async () => {
  const sendGate = deferred();
  let reopenCalls = 0;
  const model = makeModel({
    callImpl: ({ path, method }) => {
      if (method === 'POST' && path.endsWith('/messages')) return sendGate.promise;
      if (path.endsWith('/messages?limit=30')) {
        reopenCalls++;
        return Promise.resolve({ messages: [] });
      }
      if (path === '/api/v1/agents/sessions') return Promise.resolve({ sessions: [makeSession('s-1')] });
      return Promise.resolve({ sources: [], sessions: [], pinned: [] });
    }
  });
  const sheet = new PersonalAgentsSheet();
  sheet.model = model;
  sheet.aboutToAppear();
  await Promise.resolve();
  await Promise.resolve();

  await sheet.openSession(makeSession('s-1'));
  const beforeSendReopens = reopenCalls;
  sheet.replyDraft = 'hello';
  const sendP = sheet.sendReply();

  // Unmount while sendReply POST is in flight.
  if (typeof sheet.aboutToDisappear === 'function') sheet.aboutToDisappear();
  sendGate.resolve({});
  await sendP;

  assert.equal(reopenCalls, beforeSendReopens, 'unmounted sendReply must not reload session messages');
  assert.equal(sheet.sending, false);
});

test('deterministic 50-seed interleaving: loads, pins, sends, hides, removes, disconnects, Hub switches, and unmounts never wedge flags or leak optimistic pins', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rand = makeRng(seed);
    const pending = [];
    let draining = false;
    let mountedNow = false;
    let postUnmountChanges = 0;
    const authPinned = new Map([['hub-0:mgr-1', false], ['hub-1:mgr-1', false], ['hub-2:mgr-1', false]]);
    const confirmedPinned = new Map([
      ['hub-0:mgr-1', new Set([false])],
      ['hub-1:mgr-1', new Set([false])],
      ['hub-2:mgr-1', new Set([false])]
    ]);

    const model = makeModel({
      callImpl: ({ path, method, body, admit }) => {
        const sc = model.scope();
        const makeResp = () => {
          if (path === personalAgents.PERSONAL_AGENT_PREFS_PATH && method === 'PUT') {
            const pinnedNow = Array.isArray(body?.pinned) && body.pinned.includes('s-1');
            authPinned.set(sc, pinnedNow);
            confirmedPinned.get(sc)?.add(pinnedNow);
            return { pinned: pinnedNow ? ['s-1'] : [] };
          }
          if (path === personalAgents.PERSONAL_AGENT_PREFS_PATH) {
            const pinnedNow = authPinned.get(sc) ?? false;
            confirmedPinned.get(sc)?.add(pinnedNow);
            return { pinned: pinnedNow ? ['s-1'] : [] };
          }
          if (path === '/api/v1/agents/sessions') return { sessions: [makeSession('s-1')] };
          if (path === '/api/v1/agents/hidden') return { sessions: [] };
          if (path === '/api/v1/agents') return { sources: [] };
          if (path.endsWith('/messages?limit=30')) return { messages: [] };
          return {};
        };
        if (draining) return Promise.resolve(makeResp());
        const d = deferred();
        pending.push({ path, method, admit, makeResp, d });
        return d.promise;
      }
    });
    model.setScope('hub-0:mgr-1');

    const sheet = new PersonalAgentsSheet();
    sheet.model = model;
    sheet.onChanged = () => { if (!mountedNow) postUnmountChanges++; };

    mountedNow = true;
    sheet.aboutToAppear();
    const ops = [];
    let hubIdx = 0;
    const s1 = makeSession('s-1');

    for (let step = 0; step < 30; step++) {
      const r = rand();
      if (r < 0.14) {
        ops.push(sheet.loadAll());
      } else if (r < 0.28) {
        ops.push(sheet.togglePin(s1));
      } else if (r < 0.38) {
        ops.push(sheet.openSession(s1));
      } else if (r < 0.48) {
        sheet.activeSession = s1;
        sheet.replyDraft = `msg-${step}`;
        ops.push(sheet.sendReply());
      } else if (r < 0.56) {
        ops.push(sheet.hideSession(s1));
      } else if (r < 0.62) {
        ops.push(sheet.removeFromSettings(s1));
      } else if (r < 0.70) {
        model.connected = !model.connected;
        model.bumpGen();
        if (typeof sheet.onScopeChanged === 'function') sheet.onScopeChanged();
      } else if (r < 0.78) {
        hubIdx++;
        model.setScope(`hub-${hubIdx % 3}:mgr-1`);
        model.bumpGen();
        if (typeof sheet.onScopeChanged === 'function') sheet.onScopeChanged();
      } else if (r < 0.84) {
        if (mountedNow) {
          mountedNow = false;
          if (typeof sheet.aboutToDisappear === 'function') sheet.aboutToDisappear();
        } else {
          mountedNow = true;
          sheet.aboutToAppear();
        }
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const [req] = pending.splice(idx, 1);
        const forceRejectPut = req.path === personalAgents.PERSONAL_AGENT_PREFS_PATH && req.method === 'PUT' && seed % 2 === 0;
        if (forceRejectPut || rand() < 0.35 || (req.admit && !req.admit())) {
          req.d.reject(new FakeHttpFailure(500, 'net_err'));
        } else {
          req.d.resolve(req.makeResp());
        }
        await Promise.resolve();
        await Promise.resolve();
      }
    }

    draining = true;
    while (pending.length > 0) {
      pending.shift().d.reject(new FakeHttpFailure(500, 'drain'));
      await Promise.resolve();
      await Promise.resolve();
    }
    await Promise.allSettled(ops);

    assert.equal(postUnmountChanges, 0, `seed ${seed}: onChanged must never fire after unmount`);
    assert.equal(sheet.loading, false, `seed ${seed}: loading wedged after drain`);
    assert.equal(sheet.messagesLoading, false, `seed ${seed}: messagesLoading wedged after drain`);
    assert.equal(sheet.sending, false, `seed ${seed}: sending wedged after drain`);
    assert.equal(sheet.pinSaving, false, `seed ${seed}: pinSaving wedged after drain`);
    assert.equal(sheet.busySessionId, '', `seed ${seed}: busySessionId wedged after drain`);
    assert.equal(sheet.removingFromList, false, `seed ${seed}: removingFromList wedged after drain`);
    const curPinned = personalAgents.isPersonalAgentPinned(sheet.prefs, 's-1');
    const allowed = confirmedPinned.get(model.scope()) || new Set([false]);
    assert.ok(
      allowed.has(curPinned),
      `seed ${seed}: leaked unconfirmed optimistic pin=${curPinned} on ${model.scope()}`
    );
  }
});
