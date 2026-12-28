import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'scm-fence:arkts', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'scm-fence:arkts') {
      return { format: 'module', shortCircuit: true, source: 'export const util = { generateRandomUUID: () => crypto.randomUUID() };' };
    }
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { ResourceRow, SessionLauncher } = await import('../entry/src/main/ets/models/Wire.ets');
const { SessionComposerModes } = await import('../entry/src/main/ets/models/SessionComposerModes.ets');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function flushMicrotasks() {
  return new Promise((resolve) => setImmediate(resolve));
}

function makeRow(id, extra = {}) {
  const payload = {
    id,
    session_id: id,
    machine_id: 'mac-1',
    launcher: 'claude',
    agent: 'claude',
    status: 'idle',
    pane_id: 'pane-1',
    effort: 'medium',
    permission_mode: 'default',
    capabilities: { modes: true, terminal: true, models: true },
    ...extra
  };
  const row = ResourceRow.from(payload, 'session');
  row.group = 'hub-1';
  row.manager = 'work';
  row.machine = 'mac-1';
  row.session = id;
  row.state = 'idle';
  return row;
}

function makeClient(row, call, opts = {}) {
  let gen = opts.gen ?? 1;
  let scope = opts.scope ?? 'hub-1/work';
  let compose = opts.canCompose ?? true;
  const repo = {
    call,
    mutations: { blocked: () => [] }
  };
  const client = {
    connected: opts.connected ?? true,
    decision: undefined,
    profile: { id: 'hub-1', manager: 'work' },
    mainId: 'main',
    mainMachineId: 'mac-1',
    features: opts.features ? opts.features.slice() : ['launcher_switch', 'engine_switch', 'ultracode'],
    selected: row,
    sessions: [row],
    conversations: [],
    scope: () => scope,
    connectionGeneration: () => gen,
    target: () => `${client.selected.machine}:${client.selected.session || client.selected.id}`,
    canCompose: () => compose,
    operationBlocked: () => false,
    repo: () => repo,
    refresh: opts.refresh ?? (async () => {}),
    _setCompose(v) { compose = v; },
    _bumpGen() { gen++; },
    _setScope(s) { scope = s; gen++; }
  };
  return client;
}

test('transient disconnect or !canCompose during load(), change(), or stageLauncherSwitch() does not permanently deadlock loading/saving', async () => {
  // 1. Transient !canCompose() during load() must not leave loading=true wedged when compose resumes.
  const modelsGate = deferred();
  const launchersGate = deferred();
  const admitChecks = [];
  const row1 = makeRow('sess-1');
  const c1 = makeClient(row1, (path, method, body, op, admit) => {
    admitChecks.push({ path, hasAdmit: typeof admit === 'function' });
    if (path.endsWith('/models')) return modelsGate.promise;
    if (path.endsWith('/launchers')) return launchersGate.promise;
    return Promise.resolve({});
  });
  const m1 = new SessionComposerModes();
  const loadingPromise = m1.load(c1);
  await flushMicrotasks();
  assert.equal(m1.loading, true);
  assert.ok(admitChecks.length >= 2);
  assert.ok(admitChecks.every((c) => c.hasAdmit), 'load() GETs must pass an admit predicate');

  // Decision card temporarily blocks composing while load() finishes.
  c1._setCompose(false);
  modelsGate.resolve({ models: [{ id: 'claude-opus-4-6', name: 'Opus' }] });
  launchersGate.resolve({ launchers: [{ name: 'claude', agent: 'claude' }] });
  await loadingPromise;
  c1._setCompose(true);
  assert.equal(m1.loading, false, 'loading must clear in finally even if canCompose was false when load settled');

  // 2. Transient disconnect during change() must not permanently wedge saving=true on reconnect.
  const modeGate = deferred();
  let modePosts = 0;
  const row2 = makeRow('sess-2');
  const c2 = makeClient(row2, (path, method) => {
    if (path.endsWith('/models')) return Promise.resolve({ models: [{ id: 'claude-opus-4-6', name: 'Opus' }] });
    if (path.endsWith('/launchers')) return Promise.resolve({ launchers: [{ name: 'claude', agent: 'claude' }] });
    if (method === 'POST' && path.endsWith('/modes')) {
      modePosts++;
      if (modePosts === 1) return modeGate.promise;
      return Promise.resolve({ pending_effort: 'high' });
    }
    return Promise.resolve({});
  });
  const m2 = new SessionComposerModes();
  await m2.load(c2);
  const firstChange = m2.change(c2, 'effort', 'high', () => true);
  await flushMicrotasks();
  assert.equal(m2.saving, true);

  // Brief disconnect while POST /modes is in flight.
  c2.connected = false;
  modeGate.reject(new Error('offline'));
  await firstChange;
  assert.equal(m2.saving, false, 'saving must clear even when disconnect happened mid-change');

  // Connection resumes on the same session: subsequent change must succeed instead of deadlocking.
  c2.connected = true;
  const secondOk = await m2.change(c2, 'effort', 'high', () => true);
  assert.equal(secondOk, true, 'subsequent mode change must not be blocked after reconnect');
  assert.equal(modePosts, 2);

  // 3. Transient disconnect during stageLauncherSwitch() must not wedge saving=true.
  const switchGate = deferred();
  let switchPosts = 0;
  const row3 = makeRow('sess-3');
  const c3 = makeClient(row3, (path, method) => {
    if (path.endsWith('/models')) return Promise.resolve({ models: [] });
    if (path.endsWith('/launchers')) return Promise.resolve({ launchers: [{ name: 'claude', agent: 'claude' }, { name: 'codex', agent: 'codex' }] });
    if (method === 'POST' && path.endsWith('/modes')) {
      switchPosts++;
      if (switchPosts === 1) return switchGate.promise;
      return Promise.resolve({ pending_switch: { launcher: 'codex' } });
    }
    return Promise.resolve({});
  });
  const m3 = new SessionComposerModes();
  await m3.load(c3);
  const target = new SessionLauncher('codex', 'codex', 'Codex', true);
  const firstSwitch = m3.stageLauncherSwitch(c3, target);
  await flushMicrotasks();
  assert.equal(m3.saving, true);

  c3.connected = false;
  switchGate.reject(new Error('offline'));
  await firstSwitch;
  assert.equal(m3.saving, false, 'saving must clear even when disconnect happened mid-launcher-switch');

  c3.connected = true;
  const retrySwitch = await m3.stageLauncherSwitch(c3, target);
  assert.equal(retrySwitch, true, 'subsequent launcher switch must succeed after reconnect');
  assert.equal(switchPosts, 2);
});

test('ultracodeAsk is cleared on clear(), never leaks into unrelated mode saves, and clears on interrupted ultracode write', async () => {
  const effortGate = deferred();
  const rowA = makeRow('sess-a', { ultracode: false, ultracode_pending: false });
  const rowB = makeRow('sess-b', { ultracode: false, ultracode_pending: true });
  const c = makeClient(rowA, (path, method, body) => {
    if (path.endsWith('/models')) return Promise.resolve({ models: [] });
    if (path.endsWith('/launchers')) return Promise.resolve({ launchers: [{ name: 'claude', agent: 'claude' }] });
    if (method === 'POST' && path.endsWith('/modes')) {
      if (body && 'effort' in body) return effortGate.promise;
      return Promise.resolve({});
    }
    return Promise.resolve({});
  });
  c.sessions = [rowA, rowB];
  const m = new SessionComposerModes();
  await m.load(c);

  // Turn ultracode ON in Session A (settled on server, not pending).
  const ok = await m.change(c, 'ultracode', 'on', () => true);
  assert.equal(ok, true);

  // Another device turned ultracode back OFF (rowA still has ultracode: false, ultracode_pending: false).
  // Starting an unrelated effort change must NOT flip ultracodeSwitch() back ON via stale ultracodeAsk!
  const effortSave = m.change(c, 'effort', 'high', () => true);
  await flushMicrotasks();
  assert.equal(m.saving, true);
  assert.equal(m.ultracodeSwitch(c).on, false, 'unrelated effort save must not display stale ultracodeAsk as active');
  effortGate.resolve({});
  await effortSave;

  // Switching to Session B (where ultracode_pending: true from another device) calls clear() inside load():
  // Session A's ultracodeAsk must NOT leak into Session B!
  const rowAPending = makeRow('sess-a', { ultracode: false, ultracode_pending: true });
  c.selected = rowAPending;
  c.sessions = [rowAPending, rowB];
  await m.load(c);
  await m.change(c, 'ultracode', 'on', () => true);
  assert.equal(m.ultracodeSwitch(c).lineKey, 'ultracode_pending');

  c.selected = rowB;
  await m.load(c);
  assert.equal(m.ultracodeAsk, undefined, 'clear() on session switch must reset ultracodeAsk');
  assert.equal(m.ultracodeSwitch(c).lineKey, 'ultracode_pending_other', 'Session B must not inherit Session A ultracodeAsk');
});

test('50-seed deterministic interleaving: loading/saving flags converge cleanly and ultracodeAsk never leaks across sessions', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const rows = [
      makeRow('sess-a', { ultracode: false, ultracode_pending: false }),
      makeRow('sess-b', { ultracode: false, ultracode_pending: true })
    ];
    const pending = [];
    let currentRowIdx = 0;
    let activePostsInSeq = 0;
    let maxPostsInSeq = 0;
    let postSeq = 0;

    const c = makeClient(rows[0], async (path, method, body, op, admit) => {
      const mySeq = postSeq;
      const g = deferred();
      const isPost = method === 'POST';
      if (isPost) {
        activePostsInSeq++;
        if (activePostsInSeq > maxPostsInSeq) maxPostsInSeq = activePostsInSeq;
      }
      pending.push({ path, method, body, admit, g, isPost, mySeq });
      try {
        return await g.promise;
      } finally {
        if (isPost) activePostsInSeq--;
      }
    });
    c.sessions = rows;
    const m = new SessionComposerModes();
    const targetLauncher = new SessionLauncher('codex', 'codex', 'Codex', true);

    for (let step = 0; step < 24; step++) {
      const op = nextInt(9);
      if (op === 0) {
        void m.load(c, nextInt(2) === 0);
      } else if (op === 1) {
        void m.change(c, 'effort', nextInt(2) === 0 ? 'high' : 'low', () => true);
      } else if (op === 2) {
        void m.change(c, 'ultracode', 'on', () => true);
      } else if (op === 3) {
        void m.stageLauncherSwitch(c, targetLauncher);
      } else if (op === 4) {
        c.connected = !c.connected;
      } else if (op === 5) {
        c._setCompose(!c.canCompose());
      } else if (op === 6) {
        currentRowIdx = 1 - currentRowIdx;
        c.selected = rows[currentRowIdx];
        postSeq++;
        void m.load(c);
      } else if (op === 7) {
        c._bumpGen();
        postSeq++;
      } else if (op === 8 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(3) === 0) {
          item.g.reject(new Error('net_err'));
        } else if (item.path.endsWith('/models')) {
          item.g.resolve({ models: [{ id: 'claude-opus-4-6', name: 'Opus' }] });
        } else if (item.path.endsWith('/launchers')) {
          item.g.resolve({ launchers: [{ name: 'claude', agent: 'claude' }, { name: 'codex', agent: 'codex' }] });
        } else {
          item.g.resolve({});
        }
        await flushMicrotasks();
      }
    }

    while (pending.length > 0) {
      const item = pending.shift();
      item.g.reject(new Error('drain'));
      await flushMicrotasks();
    }
    await flushMicrotasks();

    assert.equal(m.loading, false, `seed ${seed}: loading must converge to false after drain`);
    assert.equal(m.saving, false, `seed ${seed}: saving must converge to false after drain`);

    // Switching cleanly to Session B after drain must never inherit Session A's ultracodeAsk.
    c.connected = true;
    c._setCompose(true);
    c.selected = rows[1];
    m.clear();
    assert.equal(m.ultracodeAsk, undefined, `seed ${seed}: clear() must wipe ultracodeAsk`);
  }
});
