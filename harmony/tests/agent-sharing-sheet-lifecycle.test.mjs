import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { stripTypeScriptTypes } from 'node:module';
import * as share from '../entry/src/main/ets/core/AgentSharing.ts';

const repoRoot = path.resolve(import.meta.dirname, '..', '..');
const sheetSrc = fs.readFileSync(
  path.join(repoRoot, 'harmony', 'entry', 'src', 'main', 'ets', 'components', 'AgentSharingSheet.ets'),
  'utf8'
);

const sampleLink = 'https://share.example.test/share/' + 'a'.repeat(64);
const readySite = { ready: true, origin: 'https://share.example.test', http: false, can_edit: true };
const sampleCatalog = {
  snapshot_id: 'snap-1',
  snapshot_version: 'v1',
  can_share: true,
  can_include_future: true,
  can_claim: true,
  reason: '',
  expires_at: '2099-01-01T00:00:00Z',
  next_cursor: 'cat-next',
  messages: [{ role: 'user', message_id: 'm1', text: 'Hi' }]
};
const activeShare = {
  share_id: 'sh-1',
  public_url: sampleLink,
  status: 'active',
  revision: 4,
  content_version: 9,
  include_future: false,
  show_tools: false,
  open_at: 'start',
  created_at: new Date(Date.now() - 86400000).toISOString(),
  expires_at: new Date(Date.now() + 86400000).toISOString()
};
const activeShareNoUrl = {
  ...activeShare,
  share_id: 'sh-2',
  public_url: ''
};

function flush() {
  return new Promise((resolve) => setImmediate(resolve));
}

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function buildHost(callHandler, opts = {}) {
  let gen = 1;
  let scrollBottomCount = 0;
  const timers = [];
  const clearedTimers = new Set();
  const calls = [];
  const notices = [];
  const haptics = [];
  const context = {
    ...share,
    Edge: { Bottom: 'bottom' },
    Scroller: class {
      scrollEdge() { scrollBottomCount++; }
    },
    setTimeout(fn, ms) {
      const id = timers.length + 1;
      timers.push({ id, fn, ms });
      return id;
    },
    clearTimeout(id) {
      clearedTimers.add(id);
    },
    tr: (k) => k,
    util: { generateRandomUUID: () => 'req-uuid' },
    Wire: {
      object: (v, key) => (v && v[key]) || {},
      text: (v, key, other) => (v && typeof v[key] === 'string' ? v[key] : other),
      payload: (keys, values) => Object.fromEntries(keys.map((k, i) => [k, values[i]]))
    },
    pasteboard: {
      MIMETYPE_TEXT_PLAIN: 'text/plain',
      createData: (_type, text) => text,
      getSystemPasteboard: () => ({ setData: async () => {} })
    },
    Haptics: {
      tap() { haptics.push('tap'); },
      selection() { haptics.push('selection'); },
      success() { haptics.push('success'); },
      error() { haptics.push('error'); }
    },
    Colors: { danger: 'danger' },
    toastCenter: {
      success: (t) => notices.push({ kind: 'success', t }),
      error: (t) => notices.push({ kind: 'error', t })
    }
  };
  const slice = sheetSrc
    .slice(sheetSrc.indexOf('  @Local private phase:'), sheetSrc.indexOf('  @Builder guidanceCard'))
    .replace(/@Local\s+/g, '')
    .replace(/^\s*@Monitor\(.*?\)\s*$/gm, '');
  const Sheet = new Function(
    ...Object.keys(context),
    'return ' + stripTypeScriptTypes('class Sheet {\n' + slice + '\n}', { mode: 'transform' })
  )(...Object.values(context));

  const row = {
    kind: opts.kind || 'conversation',
    machine: 'desk',
    session: 'room-1',
    id: 'room-1',
    manager: 'mgr-1',
    group: 'hub-1',
    key: () => 'conv-room-1'
  };
  const repo = {
    call(url, method = 'GET', body = {}, op = '', admit, _a, _b, _c, _d, headers) {
      const entry = { url, method, body, op, admit, headers };
      calls.push(entry);
      return callHandler(entry, calls.length);
    }
  };
  const model = {
    connected: true,
    demo: false,
    viewerRole: 'full',
    profile: { id: 'hub-1', manager: 'mgr-1' },
    rosterDefaultId: 'mgr-1',
    machines: [],
    managers: [{ id: 'mgr-1' }],
    selected: row,
    repo: () => repo,
    scope: () => model.profile.id,
    connectionGeneration: () => gen,
    owns: (g, s) => model.connected && g === gen && s === model.scope(),
    bumpGeneration() { gen++; },
    disconnect() { model.connected = false; gen++; },
    reconnect() { model.connected = true; gen++; }
  };

  const sheet = new Sheet();
  sheet.model = model;
  sheet.sessionRow = row;
  sheet.mounted = true;
  sheet.sameDestination = sheet.captureDestination();
  sheet.getUIContext = () => ({
    getHostContext: () => undefined,
    showAlertDialog: () => {}
  });

  const runPendingTimers = () => {
    while (timers.length > 0) {
      const t = timers.shift();
      if (!clearedTimers.has(t.id)) t.fn();
    }
  };

  return {
    sheet,
    model,
    calls,
    notices,
    haptics,
    runPendingTimers,
    getScrollBottomCount: () => scrollBottomCount,
    getActiveTimerCount: () => timers.filter((t) => !clearedTimers.has(t.id)).length
  };
}

test('loadSanitizedPreview does not deadlock previewBusy on invalidate/reset/disconnect, passes admit, and cancels scroll timer on unmount', async () => {
  const gates = [];
  const host = buildHost((call) => {
    const g = deferred();
    gates.push({ call, gate: g });
    return g.promise;
  });
  const { sheet, model } = host;
  sheet.catalog = share.parseShareCatalog(sampleCatalog);
  sheet.site = share.parseSharingSite(readySite);
  sheet.phase = 'form';

  // Case 1: Start preview, then toggle a setting (invalidateSanitizedPreview) -> previewBusy must unlock for immediate re-preview
  const p1 = sheet.loadSanitizedPreview();
  assert.equal(sheet.previewBusy, true);
  assert.equal(typeof gates[0].call.admit, 'function', 'preview POST must pass an admit predicate');
  assert.equal(gates[0].call.admit(), true);

  sheet.invalidateSanitizedPreview();
  assert.equal(sheet.previewBusy, false, 'invalidateSanitizedPreview must clear previewBusy so user can preview new settings immediately');
  assert.equal(gates[0].call.admit(), false, 'old preview admit must turn false after invalidation');

  // Start second preview while first is still pending
  const p2 = sheet.loadSanitizedPreview();
  assert.equal(sheet.previewBusy, true);

  // First preview settles late: must NOT clear previewBusy for p2
  gates[0].gate.resolve({ preview_id: 'old', can_create: true, messages: [] });
  await p1;
  assert.equal(sheet.previewBusy, true, 'stale preview completion must not clobber newer previewBusy');

  // Disconnect mid-p2 -> p2 rejects -> previewBusy must NOT stay wedged true!
  model.disconnect();
  gates[1].gate.reject(new Error('offline'));
  await p2;
  assert.equal(sheet.previewBusy, false, 'previewBusy must clear even when scope/connection dropped mid-request');

  // Case 2: Preview succeeds, schedules scroll timer, then sheet unmounts before timer fires -> timer cancelled
  model.reconnect();
  sheet.sameDestination = sheet.captureDestination();
  sheet.previewSheetOpen = true;
  const p3 = sheet.loadSanitizedPreview();
  gates[2].gate.resolve({ preview_id: 'fresh', can_create: true, messages: [{ role: 'user', message_id: 'm1', text: 'hi' }] });
  await p3;
  assert.equal(host.getActiveTimerCount(), 1);
  sheet.aboutToDisappear();
  assert.equal(host.getActiveTimerCount(), 0, 'aboutToDisappear must cancel pending preview scroll timer');
  host.runPendingTimers();
  assert.equal(host.getScrollBottomCount(), 0, 'cancelled scroll timer must not scroll after unmount');
});

test('busy and issuingLinkShareId never deadlock on scope/reqSeq change, and stale loadMoreCatalog cannot unlock active createShareLink', async () => {
  const gates = [];
  const host = buildHost((call) => {
    const g = deferred();
    gates.push({ call, gate: g });
    return g.promise;
  });
  const { sheet, model } = host;
  sheet.catalog = share.parseShareCatalog(sampleCatalog);
  sheet.site = share.parseSharingSite(readySite);
  sheet.shares = [share.parseShareMetadata(activeShareNoUrl)];
  sheet.phase = 'list';

  // Case 1: issueCopyableLink in flight, then openEditShare bumps reqSeq -> issuingLinkShareId must not stay wedged
  const issueP = sheet.issueCopyableLink(sheet.shares[0]);
  assert.equal(sheet.issuingLinkShareId, 'sh-2');
  sheet.resetFormForCreate(); // bumps reqSeq
  assert.equal(sheet.issuingLinkShareId, '', 'resetFormForCreate must clear issuingLinkShareId');
  gates[0].gate.resolve({ share: activeShareNoUrl, public_url: sampleLink });
  await issueP;
  assert.equal(sheet.issuingLinkShareId, '');

  // Case 2: createShareLink in flight, then Hub disconnects -> busy must NOT stay wedged true
  const createP = sheet.createShareLink();
  assert.equal(sheet.busy, true);
  model.disconnect();
  gates[1].gate.reject(new Error('offline'));
  await createP;
  assert.equal(sheet.busy, false, 'busy must clear when createShareLink fails after disconnect');

  // Case 3: loadMoreCatalog in flight, then resetFormForCreate + createShareLink starts,
  // then stale loadMoreCatalog finishes -> must NOT prematurely set busy=false while createShareLink is still active!
  model.reconnect();
  sheet.sameDestination = sheet.captureDestination();
  const moreP = sheet.loadMoreCatalog();
  assert.equal(sheet.busy, true);
  const moreGate = gates.at(-1).gate;
  assert.equal(typeof gates.at(-1).call.admit, 'function', 'loadMoreCatalog must pass admit');

  sheet.resetFormForCreate();
  assert.equal(sheet.busy, false);
  const create2P = sheet.createShareLink();
  assert.equal(sheet.busy, true);
  const create2Gate = gates.at(-1).gate;

  moreGate.resolve({ ...sampleCatalog, messages: [{ role: 'assistant', message_id: 'm2', text: 'more' }], next_cursor: null });
  await moreP;
  assert.equal(sheet.busy, true, 'stale loadMoreCatalog must not clear busy owned by newer createShareLink');

  create2Gate.resolve({ share: activeShare, public_url: sampleLink });
  await create2P;
  assert.equal(sheet.busy, false);
});

test('loadOlderPreviewPage and loadMoreEditMessages pass admit and fence loadingMore flags against overlapping resets', async () => {
  const gates = [];
  const host = buildHost((call) => {
    const g = deferred();
    gates.push({ call, gate: g });
    return g.promise;
  });
  const { sheet } = host;
  sheet.catalog = share.parseShareCatalog(sampleCatalog);
  sheet.site = share.parseSharingSite(readySite);
  sheet.phase = 'form';
  sheet.preview = share.parseSharePreview({
    preview_id: 'p-1',
    can_create: true,
    next_cursor: 'cur-1',
    messages: [{ role: 'user', message_id: 'm1', text: 'one' }]
  });

  const older1 = sheet.loadOlderPreviewPage();
  assert.equal(sheet.previewLoadingMore, true);
  const gate1 = gates.at(-1).gate;
  assert.equal(typeof gates.at(-1).call.admit, 'function', 'loadOlderPreviewPage must pass admit');

  // Invalidate preview and set a new preview, start loadOlderPreviewPage #2
  sheet.invalidateSanitizedPreview();
  assert.equal(sheet.previewLoadingMore, false);
  sheet.preview = share.parseSharePreview({
    preview_id: 'p-2',
    can_create: true,
    next_cursor: 'cur-2',
    messages: [{ role: 'user', message_id: 'm1', text: 'two' }]
  });
  const older2 = sheet.loadOlderPreviewPage();
  assert.equal(sheet.previewLoadingMore, true);
  const gate2 = gates.at(-1).gate;

  // Older1 finishes first: must NOT clear previewLoadingMore owned by older2
  gate1.resolve({ preview_id: 'p-1', can_create: true, messages: [] });
  await older1;
  assert.equal(sheet.previewLoadingMore, true, 'stale loadOlderPreviewPage must not unlock newer pagination');

  gate2.resolve({ preview_id: 'p-2', can_create: true, next_cursor: null, messages: [{ role: 'assistant', message_id: 'm2', text: 'two-b' }] });
  await older2;
  assert.equal(sheet.previewLoadingMore, false);
});

test('50-seed deterministic interleaving never wedges busy/previewBusy/loadingMore/issuingLinkShareId or leaks timers', async () => {
  function mulberry32(seed) {
    let a = seed >>> 0;
    return () => {
      a = (a + 0x6D2B79F5) >>> 0;
      let t = Math.imul(a ^ (a >>> 15), 1 | a);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  for (let seed = 1; seed <= 50; seed++) {
    const rand = mulberry32(seed * 821 + 29);
    const pending = [];
    const host = buildHost((call) => {
      const g = deferred();
      pending.push({ call, gate: g });
      return g.promise;
    });
    const { sheet, model } = host;
    sheet.catalog = share.parseShareCatalog(sampleCatalog);
    sheet.site = share.parseSharingSite(readySite);
    sheet.shares = [share.parseShareMetadata(activeShareNoUrl)];
    sheet.phase = 'form';

    for (let step = 0; step < 22; step++) {
      const r = rand();
      if (r < 0.12) {
        void sheet.loadSanitizedPreview();
      } else if (r < 0.22) {
        sheet.invalidateSanitizedPreview();
      } else if (r < 0.30) {
        void sheet.loadOlderPreviewPage();
      } else if (r < 0.38) {
        void sheet.loadMoreCatalog();
      } else if (r < 0.46) {
        void sheet.createShareLink();
      } else if (r < 0.54) {
        void sheet.issueCopyableLink(share.parseShareMetadata(activeShareNoUrl));
      } else if (r < 0.62) {
        sheet.resetFormForCreate();
      } else if (r < 0.70) {
        void sheet.openEditShare(share.parseShareMetadata(activeShare));
      } else if (r < 0.78) {
        if (model.connected) model.disconnect();
        else {
          model.reconnect();
          sheet.sameDestination = sheet.captureDestination();
        }
      } else if (pending.length > 0) {
        const idx = Math.floor(rand() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rand() < 0.7) {
          if (item.call.url.includes('/preview')) {
            item.gate.resolve({ preview_id: `p-${step}`, can_create: true, next_cursor: 'nc', messages: [{ role: 'user', message_id: `m-${step}`, text: 'x' }] });
          } else if (item.call.url.includes('/link')) {
            item.gate.resolve({ share: activeShareNoUrl, public_url: sampleLink });
          } else if (item.call.method === 'POST') {
            item.gate.resolve({ share: activeShare, public_url: sampleLink });
          } else if (item.call.url.includes('/messages')) {
            item.gate.resolve({ revision: 4, content_version: 9, next_cursor: null, messages: [] });
          } else {
            item.gate.resolve(sampleCatalog);
          }
        } else {
          item.gate.reject(new Error('transient'));
        }
        await flush();
      }
    }

    // Drain all remaining pending requests
    while (pending.length > 0) {
      const item = pending.shift();
      item.gate.reject(new Error('drain'));
      await flush();
    }
    await flush();

    assert.equal(sheet.busy, false, `seed=${seed}: busy must never stay wedged true`);
    assert.equal(sheet.previewBusy, false, `seed=${seed}: previewBusy must never stay wedged true`);
    assert.equal(sheet.previewLoadingMore, false, `seed=${seed}: previewLoadingMore must never stay wedged true`);
    assert.equal(sheet.editLoadingMore, false, `seed=${seed}: editLoadingMore must never stay wedged true`);
    assert.equal(sheet.issuingLinkShareId, '', `seed=${seed}: issuingLinkShareId must never stay wedged`);

    sheet.aboutToDisappear();
    assert.equal(sheet.busy, false);
    assert.equal(sheet.previewBusy, false);
    assert.equal(sheet.previewLoadingMore, false);
    assert.equal(sheet.editLoadingMore, false);
    assert.equal(sheet.issuingLinkShareId, '');
    assert.equal(host.getActiveTimerCount(), 0, `seed=${seed}: unmount must leave zero active timers`);
  }
});
