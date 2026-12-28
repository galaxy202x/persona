import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier === '../platform/HubTransport') {
      return { url: 'lmj-locks:transport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'lmj-locks:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export class HttpFailure extends Error {
          constructor(status = 0, code = 'failed', resultUnknown = false, resultPending = false, userMessage = '') {
            super(code);
            this.status = status; this.code = code; this.userMessage = userMessage;
          }
        }`
      };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
  }
});

const { LarkMeetingJoinModel } = await import('../entry/src/main/ets/models/LarkMeetingJoinModel.ets');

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

function makeClient(scope, call, opts = {}) {
  let gen = opts.gen ?? 1;
  const client = {
    connected: opts.connected ?? true,
    demo: opts.demo ?? false,
    features: opts.features ? opts.features.slice() : ['lark_meeting_join'],
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    repo: () => ({ call }),
    _bumpGen() { gen++; }
  };
  return client;
}

test('in-flight locks block duplicate concurrent join, calendar-grant, cancelWait, and enableMeetingPermissions POSTs', async () => {
  const jm = new LarkMeetingJoinModel();
  const gates = {
    grant: deferred(),
    join: deferred(),
    stop: deferred(),
    perms: deferred()
  };
  const counts = { grant: 0, join: 0, stop: 0, perms: 0 };

  const client = makeClient('hub-1:default', async (path, method) => {
    if (method === 'POST' && path.endsWith('/calendar-grant')) {
      counts.grant++;
      return gates.grant.promise;
    }
    if (method === 'POST' && path.endsWith('/join')) {
      counts.join++;
      return gates.join.promise;
    }
    if (method === 'POST' && path.endsWith('/stop')) {
      counts.stop++;
      return gates.stop.promise;
    }
    if (method === 'POST' && path.endsWith('/configure')) {
      counts.perms++;
      return gates.perms.promise;
    }
    return {};
  });

  // 1. Rapid double-tap on requestCalendarGrant -> must send only 1 POST.
  const g1 = jm.requestCalendarGrant(client);
  const g2 = jm.requestCalendarGrant(client);
  await flushMicrotasks();
  assert.equal(counts.grant, 1, 'concurrent requestCalendarGrant must not fire duplicate POST calendar-grant');
  gates.grant.resolve({ link: 'https://open.feishu.cn/grant/1' });
  await Promise.all([g1, g2]);
  assert.equal(jm.grantPending, true);

  // 2. Rapid double-tap on join -> must send only 1 POST.
  const j1 = jm.join(client, '123456789');
  const j2 = jm.join(client, '123456789');
  await flushMicrotasks();
  assert.equal(counts.join, 1, 'concurrent join() must not send two bots into the meeting');
  gates.join.resolve({ recording_id: 'rec-1', state: 'waiting', reason: '', message: '', retryable: false, action: 'none' });
  await Promise.all([j1, j2]);
  assert.equal(jm.activeJoin?.recordingId, 'rec-1');

  // 3. Rapid double-tap on cancelWait (and join while cancelling) -> must send only 1 POST /stop and 0 joins.
  const c1 = jm.cancelWait(client);
  const c2 = jm.cancelWait(client);
  const jDuringCancel = jm.join(client, '987654321');
  await flushMicrotasks();
  assert.equal(counts.stop, 1, 'concurrent cancelWait() must not fire duplicate POST /stop');
  assert.equal(counts.join, 1, 'join() must be blocked while cancelWait() is in flight');
  gates.stop.resolve({ ok: true });
  await Promise.all([c1, c2, jDuringCancel]);
  assert.equal(jm.activeJoin?.state, 'cancelled');

  // 4. Rapid double-tap on enableMeetingPermissions -> must send only 1 POST.
  const p1 = jm.enableMeetingPermissions(client);
  const p2 = jm.enableMeetingPermissions(client);
  await flushMicrotasks();
  assert.equal(counts.perms, 1, 'concurrent enableMeetingPermissions() must not fire duplicate POST');
  gates.perms.resolve({ ok: true, reason: '', apply_url: '' });
  await Promise.all([p1, p2]);
  assert.equal(jm.enablingPermissions, false);
});

test('pollOnce skips while join() or cancelWait() is in flight and cannot clobber activeJoin or errorText', async () => {
  const jm = new LarkMeetingJoinModel();
  const join2Gate = deferred();
  let pollCalls = 0;
  let joinNum = 0;

  const client = makeClient('hub-1:default', async (path, method) => {
    if (method === 'POST' && path.endsWith('/join')) {
      joinNum++;
      if (joinNum === 1) {
        return { recording_id: 'rec-1', state: 'waiting', reason: '', message: '', retryable: false, action: 'none' };
      }
      return join2Gate.promise;
    }
    if (method === 'GET' && path.includes('/rec-1')) {
      pollCalls++;
      return { recording_id: 'rec-1', state: 'failed', reason: 'stale_poll', message: 'old', retryable: false, action: 'none' };
    }
    return {};
  });

  await jm.join(client, '111222333');
  assert.equal(jm.activeJoin?.recordingId, 'rec-1');

  // Start joining rec-2 while rec-1 is still activeJoin; a periodic timer fires pollOnce().
  const joining2 = jm.join(client, '444555666');
  await flushMicrotasks();
  assert.equal(jm.joining, true);

  const pollRes = await jm.pollOnce(client);
  assert.equal(pollCalls, 0, 'pollOnce must not query old recording while join() is in flight');
  assert.equal(pollRes, null);
  assert.equal(jm.activeJoin?.state, 'waiting', 'old activeJoin state must not be clobbered during join()');

  join2Gate.resolve({ recording_id: 'rec-2', state: 'waiting', reason: '', message: '', retryable: false, action: 'none' });
  await joining2;
  assert.equal(jm.activeJoin?.recordingId, 'rec-2');
});

test('offline refreshUpcoming clears loadingUpcoming and fences late response; model instance replacement resets state', async () => {
  const jm = new LarkMeetingJoinModel();
  const upGate = deferred();

  const client1 = makeClient('hub-1:default', async (path, method) => {
    if (method === 'GET' && path.includes('/upcoming')) return upGate.promise;
    if (method === 'POST' && path.endsWith('/join')) {
      return { recording_id: 'rec-1', state: 'waiting', reason: '', message: '', retryable: false, action: 'none' };
    }
    return {};
  });

  const pendingRefresh = jm.refreshUpcoming(client1);
  await flushMicrotasks();
  assert.equal(jm.loadingUpcoming, true);

  // Connection drops on the SAME generation -> offline refreshUpcoming must clear loadingUpcoming & invalidate pendingRefresh.
  client1.connected = false;
  await jm.refreshUpcoming(client1);
  assert.equal(jm.visible, false);
  assert.equal(jm.loadingUpcoming, false, 'offline refreshUpcoming must clear loadingUpcoming');

  upGate.resolve({
    calendar: 'ready',
    events: [{ event_id: 'ev-stale', title: 'Stale', meeting_no: '123456789', in_progress: false, is_organizer: true, private: false }]
  });
  await pendingRefresh;
  assert.deepEqual(jm.upcoming, [], 'late pre-disconnect refreshUpcoming response must not populate upcoming while offline');

  // Reconnect on client1 and join rec-1, then replace with a DIFFERENT ClientModel instance sharing same gen|scope.
  client1.connected = true;
  await jm.join(client1, '123456789');
  assert.equal(jm.activeJoin?.recordingId, 'rec-1');

  const client2 = makeClient('hub-1:default', async () => ({ calendar: 'ready', events: [] }));
  await jm.refreshUpcoming(client2);
  assert.equal(jm.activeJoin, null, 'switching to a different ClientModel instance must reset activeJoin even if gen|scope matches');
});

test('50-seed deterministic interleaving: zero duplicate in-flight mutations and clean busy flag convergence', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    let rng = (seed * 2654435761) >>> 0;
    const nextInt = (max) => {
      rng = (Math.imul(rng, 1664525) + 1013904223) >>> 0;
      return rng % max;
    };

    const jm = new LarkMeetingJoinModel();
    const pending = [];
    const activeByGen = new Map();
    const maxByKind = { grant: 0, join: 0, stop: 0, perms: 0 };

    const client = makeClient('hub-1:default', async (path, method) => {
      let kind = 'other';
      if (method === 'POST' && path.endsWith('/calendar-grant')) kind = 'grant';
      else if (method === 'POST' && path.endsWith('/join')) kind = 'join';
      else if (method === 'POST' && path.endsWith('/stop')) kind = 'stop';
      else if (method === 'POST' && path.endsWith('/configure')) kind = 'perms';
      else if (method === 'GET' && path.includes('/upcoming')) kind = 'upcoming';
      else if (method === 'GET') kind = 'poll';

      const genKey = `${client.connectionGeneration()}:${kind}`;
      const g = deferred();
      if (kind in maxByKind) {
        const next = (activeByGen.get(genKey) || 0) + 1;
        activeByGen.set(genKey, next);
        if (next > maxByKind[kind]) maxByKind[kind] = next;
      }
      pending.push({ kind, g });
      try {
        return await g.promise;
      } finally {
        if (kind in maxByKind) activeByGen.set(genKey, (activeByGen.get(genKey) || 1) - 1);
      }
    });

    for (let step = 0; step < 22; step++) {
      const op = nextInt(9);
      if (op === 0) void jm.refreshUpcoming(client);
      else if (op === 1) void jm.requestCalendarGrant(client);
      else if (op === 2) void jm.join(client, '123456789');
      else if (op === 3) void jm.pollOnce(client);
      else if (op === 4) void jm.cancelWait(client);
      else if (op === 5) void jm.enableMeetingPermissions(client);
      else if (op === 6) {
        client.connected = !client.connected;
        if (!client.connected) void jm.refreshUpcoming(client);
      } else if (op === 7) {
        client._bumpGen();
      } else if (op === 8 && pending.length > 0) {
        const idx = nextInt(pending.length);
        const item = pending.splice(idx, 1)[0];
        if (nextInt(4) === 0) item.g.reject(new Error('net_err'));
        else if (item.kind === 'upcoming') item.g.resolve({ calendar: 'ready', events: [] });
        else if (item.kind === 'grant') item.g.resolve({ link: 'https://open.feishu.cn/g' });
        else if (item.kind === 'join' || item.kind === 'poll') {
          item.g.resolve({ recording_id: `rec-${step}`, state: 'waiting', reason: '', message: '', retryable: false, action: 'none' });
        } else {
          item.g.resolve({ ok: true, reason: '', apply_url: '' });
        }
        await flushMicrotasks();
      }
    }

    // Drain everything -> all busy flags must settle cleanly to false.
    while (pending.length > 0) {
      const item = pending.shift();
      item.g.reject(new Error('drain'));
      await flushMicrotasks();
    }
    await flushMicrotasks();

    assert.equal(jm.loadingUpcoming, false, `seed ${seed}: loadingUpcoming must clear after drain`);
    assert.equal(jm.joining, false, `seed ${seed}: joining must clear after drain`);
    assert.equal(jm.cancelling, false, `seed ${seed}: cancelling must clear after drain`);
    assert.equal(jm.enablingPermissions, false, `seed ${seed}: enablingPermissions must clear after drain`);
    assert.equal(jm.granting, false, `seed ${seed}: granting must clear after drain`);
    assert.ok(maxByKind.grant <= 1, `seed ${seed}: duplicate concurrent calendar-grant in same generation`);
    assert.ok(maxByKind.join <= 1, `seed ${seed}: duplicate concurrent join in same generation`);
    assert.ok(maxByKind.stop <= 1, `seed ${seed}: duplicate concurrent stop in same generation`);
    assert.ok(maxByKind.perms <= 1, `seed ${seed}: duplicate concurrent configure-permissions in same generation`);
  }
});
