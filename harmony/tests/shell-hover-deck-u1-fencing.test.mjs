import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function tick() {
  return new Promise((resolve) => setTimeout(resolve, 0));
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

const deckPath = new URL('../entry/src/main/ets/components/ShellHoverDeck.ets', import.meta.url);

function makeWire() {
  const Wire = {
    parse(raw) {
      if (!raw || typeof raw !== 'string') return {};
      try {
        const v = JSON.parse(raw);
        return v && typeof v === 'object' && !Array.isArray(v) ? v : {};
      } catch {
        return {};
      }
    },
    object(rec, key) {
      const v = rec && typeof rec === 'object' ? rec[key] : undefined;
      return v && typeof v === 'object' && !Array.isArray(v) ? v : {};
    },
    text(rec, key, fallback = '') {
      const v = rec && typeof rec === 'object' ? rec[key] : undefined;
      return typeof v === 'string' ? v : fallback;
    },
    bool(rec, key, fallback = false) {
      const v = rec && typeof rec === 'object' ? rec[key] : undefined;
      return typeof v === 'boolean' ? v : fallback;
    }
  };
  return Wire;
}

function makeDecision(overrides = {}) {
  const rawObj = overrides.rawObj || {
    kind: overrides.kind || 'permission',
    tool_name: overrides.toolName || 'Bash',
    summary: overrides.summary || 'Run npm test',
    ...(overrides.extraRaw || {})
  };
  return {
    id: overrides.id || 'dec-1',
    kind: overrides.kind || 'permission',
    status: overrides.status || 'pending',
    prompt: overrides.prompt || 'Run npm test',
    fields: overrides.fields || [],
    options: overrides.options || ['allow', 'deny'],
    raw: overrides.raw !== undefined ? overrides.raw : JSON.stringify(rawObj)
  };
}

function makeRow(id = 's1', machine = 'm1', title = 'Session 1') {
  return {
    id,
    session: id,
    machine,
    manager: '',
    kind: 'session',
    title,
    state: 'needs_you',
    detail: '',
    key() { return `${this.machine}:${this.session}`; },
    data() { return { needs_you: true }; }
  };
}

function createHarness() {
  const source = readFileSync(deckPath, 'utf8');
  const start = source.indexOf('export struct ShellHoverDeck');
  const end = source.indexOf('  @Builder hoverDeckPill(');
  assert.ok(start >= 0 && end > start, 'Failed to extract ShellHoverDeck logic block');
  const body = source
    .slice(start, end)
    .replace('export struct ShellHoverDeck', 'class HoverDeck')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const Wire = makeWire();
  const rawInteraction = (dec) => {
    const root = Wire.parse(dec.raw);
    const nested = Wire.object(root, 'interaction');
    return Object.keys(nested).length > 0 ? nested : root;
  };
  const interactionRawData = (dec) => rawInteraction(dec);
  const interactionToolName = (dec) => Wire.text(rawInteraction(dec), 'tool_name');
  const interactionCanSubmit = (dec) => dec && dec.status === 'pending';
  const interactionIsSecretHandoff = (dec) => dec.kind === 'permission' && interactionToolName(dec) === 'secret_handoff';
  const interactionIsSecretRun = (dec) => dec.kind === 'permission' && interactionToolName(dec) === 'secret_run';
  const interactionOutwardWrite = (dec) => Wire.bool(rawInteraction(dec), 'outward_write');
  const interactionIsActionBatchProposal = (dec) => {
    const ix = rawInteraction(dec);
    return dec.kind === 'permission' && (!!Wire.text(ix, 'approval_batch_id').trim() || Wire.text(ix, 'tool_name').trim() === 'propose_external_actions');
  };
  const interactionOwnerApprovalPhrase = (dec) => {
    const ix = rawInteraction(dec);
    if (dec.kind !== 'permission' || !Wire.bool(ix, 'owner_proposal')) return '';
    if (Wire.text(ix, 'approval_batch_id').trim() || Wire.text(ix, 'tool_name').trim() === 'propose_external_actions') return '';
    const phrases = ix.owner_approval_phrases;
    return Array.isArray(phrases) && typeof phrases[0] === 'string' ? phrases[0] : '';
  };
  const interactionRequiresCardInput = (dec) => {
    const ix = rawInteraction(dec);
    const tool = Wire.text(ix, 'tool_name');
    if (tool === 'secret_handoff' || tool === 'secret_run' || Wire.bool(ix, 'requires_input')) return true;
    if (dec.kind === 'permission' && (Array.isArray(ix.sender_options) && ix.sender_options.length > 0 || typeof ix.editable_text === 'string')) return true;
    return dec.kind === 'permission' && (dec.fields || []).some((f) => f.required);
  };

  const toasts = [];
  const haptics = [];
  const dialogs = [];
  const answerCalls = [];
  const queueCalls = [];

  const toastCenter = {
    success(msg) { toasts.push({ kind: 'success', msg }); },
    error(msg) { toasts.push({ kind: 'error', msg }); }
  };
  const Haptics = {
    tap() { haptics.push('tap'); },
    success() { haptics.push('success'); },
    warning() { haptics.push('warning'); },
    error() { haptics.push('error'); }
  };
  const util = { generateRandomUUID: () => 'op-uuid-1' };
  const Colors = { link: '#007aff', danger: '#ff3b30' };
  const tr = (k) => k;
  const trError = (k) => k;
  const sessionDisplayTitle = (title) => title;
  const resolveHoverFlexContext = () => ({ mode: 'approval', queueOverflowCount: 0 });
  const collectAllFleetSwarmEntries = () => [];
  const summarizeActiveFleetSwarms = () => ({ activeCount: 0, workingCount: 0, workerCount: 0 });
  const activeRecordingsStore = { recordings: [] };
  const urgentCallCenter = { hasActiveCall: () => false, elapsedSeconds: 0, activeCall: undefined };

  const HoverDeck = new Function(
    'Wire',
    'util',
    'Colors',
    'tr',
    'trError',
    'Haptics',
    'toastCenter',
    'sessionDisplayTitle',
    'resolveHoverFlexContext',
    'collectAllFleetSwarmEntries',
    'summarizeActiveFleetSwarms',
    'activeRecordingsStore',
    'urgentCallCenter',
    'interactionCanSubmit',
    'interactionRequiresCardInput',
    'interactionOwnerApprovalPhrase',
    'interactionIsSecretHandoff',
    'interactionIsSecretRun',
    'interactionOutwardWrite',
    'interactionIsActionBatchProposal',
    'interactionRawData',
    'interactionToolName',
    stripTypeScriptTypes(body + '\n}', { mode: 'transform' }) + '\nreturn HoverDeck;'
  )(
    Wire,
    util,
    Colors,
    tr,
    trError,
    Haptics,
    toastCenter,
    sessionDisplayTitle,
    resolveHoverFlexContext,
    collectAllFleetSwarmEntries,
    summarizeActiveFleetSwarms,
    activeRecordingsStore,
    urgentCallCenter,
    interactionCanSubmit,
    interactionRequiresCardInput,
    interactionOwnerApprovalPhrase,
    interactionIsSecretHandoff,
    interactionIsSecretRun,
    interactionOutwardWrite,
    interactionIsActionBatchProposal,
    interactionRawData,
    interactionToolName
  );

  const makeModel = (scopeName = 'hubA:mgrA') => {
    const row = makeRow('s1', 'm1', 'Agent A');
    let gen = 1;
    let scope = scopeName;
    const m = {
      connected: true,
      useHerdrTabName: false,
      directoryReady: true,
      directorySessions: [row],
      sessions: [row],
      selected: row,
      decision: undefined,
      pendingDecisions: [],
      error: '',
      profile: { id: scopeName.split(':')[0], manager: scopeName.split(':')[1] || '' },
      canApprove() { return this.connected; },
      scope() { return scope; },
      connectionGeneration() { return gen; },
      owns(g, s) { return this.connected && g === gen && s === scope; },
      switchScope(nextScope) { scope = nextScope; gen++; this.profile = { id: nextScope.split(':')[0], manager: '' }; },
      reconnect() { gen++; },
      answer(choice, values, expected, admit) {
        const d = deferred();
        answerCalls.push({ model: m, choice, expected, admit, deferred: d });
        return d.promise;
      }
    };
    return m;
  };

  const model = makeModel('hubA:mgrA');
  const detailModel = makeModel('hubA:mgrA');
  const hoverDecisions = {
    cards: [],
    error: '',
    enabled(_root, _row, card) {
      return this.cards.some((c) => c.key === card.key && c.request.raw === card.request.raw);
    },
    answer(root, row, card, choice, op, visible) {
      const d = deferred();
      queueCalls.push({ root, row, card, choice, op, visible, deferred: d });
      return d.promise;
    }
  };

  const deck = new HoverDeck();
  deck.model = model;
  deck.detailModel = detailModel;
  deck.environment = { dark: false, isCompactSlab: false };
  deck.hoverDecisions = hoverDecisions;
  deck.hoverActive = true;
  deck.getUIContext = () => ({
    showAlertDialog(opts) {
      dialogs.push(opts);
    }
  });

  return {
    deck,
    model,
    detailModel,
    hoverDecisions,
    dialogs,
    toasts,
    haptics,
    answerCalls,
    queueCalls,
    makeModel
  };
}

test('U1-V1/V2/V5: ShellHoverDeck blocks quick-approve for outward writes, action batches, truncated/message_preview, and requires_review', () => {
  const { deck, detailModel } = createHarness();
  if (typeof deck.aboutToAppear === 'function') deck.aboutToAppear();

  const cases = [
    ['outward_write=true', makeDecision({ toolName: 'Bash', extraRaw: { outward_write: true } })],
    ['outward channel message_send', makeDecision({ toolName: 'message_send' })],
    ['outward channel larkx_send', makeDecision({ toolName: 'larkx_send' })],
    ['outward channel mail_send', makeDecision({ toolName: 'mail_send' })],
    ['propose_external_actions batch', makeDecision({ toolName: 'propose_external_actions', extraRaw: { owner_proposal: true, approval_batch_id: 'batch-1' } })],
    ['approval_batch_id present', makeDecision({ toolName: 'custom', extraRaw: { approval_batch_id: 'batch-2' } })],
    ['message_preview present', makeDecision({ toolName: 'custom_send', extraRaw: { message_preview: { body: 'Send email to client' } } })],
    ['truncated=true', makeDecision({ toolName: 'Bash', extraRaw: { truncated: true, truncation_reason: 'preview_cap' } })],
    ['requires_review=true', makeDecision({ toolName: 'Bash', extraRaw: { requires_review: true } })],
  ];

  for (const [label, dec] of cases) {
    detailModel.decision = dec;
    const target = deck.resolveHoverPendingTarget();
    assert.ok(target, `${label}: should still surface target for Jump`);
    assert.equal(target.canQuickDecide, false, `${label}: must NOT allow hover quick-approve`);
  }

  // Ordinary safe permission still allows quick decide
  detailModel.decision = makeDecision({ toolName: 'Bash', summary: 'Run unit tests' });
  assert.equal(deck.resolveHoverPendingTarget().canQuickDecide, true);
});

test('ShellHoverDeck fences stale confirm dialog across unfold, Hub switch, unmount, and prevents stacked dialogs or false success toasts', async () => {
  const { deck, detailModel, dialogs, toasts, answerCalls } = createHarness();
  if (typeof deck.aboutToAppear === 'function') deck.aboutToAppear();

  const decA = makeDecision({ id: 'dec-A', summary: 'Run tests A' });
  detailModel.decision = decA;
  const targetA = deck.resolveHoverPendingTarget();
  assert.equal(targetA.canQuickDecide, true);

  // Rapid double tap must not open two stacked confirmation dialogs
  deck.confirmHoverQuickApproval(true, targetA);
  deck.confirmHoverQuickApproval(true, targetA);
  assert.equal(dialogs.length, 1, 'rapid double tap must not stack AlertDialogs');

  // Unfold while dialog is open -> confirming stale dialog must NOT call detailModel.answer()
  deck.hoverActive = false;
  if (typeof deck.contextChanged === 'function') deck.contextChanged();
  dialogs[0].secondaryButton.action();
  await tick();
  assert.equal(answerCalls.length, 0, 'stale dialog after unfold must not submit approval');

  // Re-enter hover, open dialog, then unmount -> confirming stale dialog must NOT submit or toast
  deck.hoverActive = true;
  if (typeof deck.contextChanged === 'function') deck.contextChanged();
  deck.confirmHoverQuickApproval(true, targetA);
  assert.equal(dialogs.length, 2);
  if (typeof deck.aboutToDisappear === 'function') deck.aboutToDisappear();
  dialogs[1].secondaryButton.action();
  await tick();
  assert.equal(answerCalls.length, 0, 'stale dialog after unmount must not submit approval');
  assert.equal(toasts.length, 0, 'unmounted deck must not show toast');

  // Remount, start approval, then switch Hub mid-flight -> live admit() must turn false and no false success toast!
  const h2 = createHarness();
  if (typeof h2.deck.aboutToAppear === 'function') h2.deck.aboutToAppear();
  const dec1 = makeDecision({ id: 'dec-1', summary: 'Allow tool' });
  h2.detailModel.decision = dec1;
  const snap1 = h2.deck.resolveHoverPendingTarget();
  h2.deck.confirmHoverQuickApproval(true, snap1);
  h2.dialogs[0].secondaryButton.action();
  await tick();
  assert.equal(h2.answerCalls.length, 1);
  assert.equal(h2.answerCalls[0].admit(), true, 'admit should be true while decision and scope are live');

  // Live decision replaced with updated raw payload (same id!) -> live admit() must IMMEDIATELY turn false!
  h2.detailModel.decision = makeDecision({ id: 'dec-1', summary: 'MUTATED COMMAND rm -rf /' });
  assert.equal(h2.answerCalls[0].admit(), false, 'admit() must re-query live decision instead of comparing captured locals');

  // Even if answer() resolves without setting error (early return on admit false), must NOT toast success!
  h2.answerCalls[0].deferred.resolve();
  await tick();
  assert.equal(
    h2.toasts.filter((t) => t.kind === 'success').length,
    0,
    'must not show Approved success toast when decision changed or admit returned false'
  );
  assert.equal(h2.deck.hoverApprovalBusy, false);
});

test('ShellHoverDeck queue card admit() re-checks live queue card & Hub scope and never falsely toasts after Hub switch or card removal', async () => {
  const { deck, model, hoverDecisions, dialogs, toasts, queueCalls } = createHarness();
  if (typeof deck.aboutToAppear === 'function') deck.aboutToAppear();

  const row = model.directorySessions[0];
  const card = {
    key: 'k1',
    machine: row.machine,
    session: row.session,
    manager: '',
    supervisorHeld: false,
    preview: 'Run lint',
    request: makeDecision({ id: 'q-1', summary: 'Run lint' }),
    quickOptions: () => ['allow', 'deny']
  };
  hoverDecisions.cards = [card];

  const target = deck.resolveHoverPendingTarget();
  assert.equal(target.source, 'queue');
  assert.equal(target.canQuickDecide, true);

  deck.confirmHoverQuickApproval(true, target);
  assert.equal(dialogs.length, 1);
  dialogs[0].secondaryButton.action();
  await tick();
  assert.equal(queueCalls.length, 1);
  assert.equal(queueCalls[0].visible(), true);

  // Switch Hub mid-flight -> visible() must return false and resolving without error must NOT toast success
  model.switchScope('hubB:mgrB');
  if (typeof deck.contextChanged === 'function') deck.contextChanged();
  assert.equal(queueCalls[0].visible(), false, 'queue visible() must reject after Hub switch');
  queueCalls[0].deferred.resolve();
  await tick();
  assert.equal(toasts.filter((t) => t.kind === 'success').length, 0, 'must not toast success after Hub switch');
  assert.equal(deck.hoverApprovalBusy, false);
});

test('seeded interleaving: 50 seeds of hover quick-approval dialogs, Hub switches, decision mutations, unfolds, and unmounts maintain zero stale submits and zero busy deadlocks', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const { deck, model, detailModel, hoverDecisions, dialogs, toasts, answerCalls, queueCalls } = createHarness();
    if (typeof deck.aboutToAppear === 'function') deck.aboutToAppear();

    let mounted = true;
    let decCounter = 1;
    const row = model.directorySessions[0];

    const setFreshDecision = () => {
      decCounter++;
      const outward = rng() < 0.3;
      const dec = makeDecision({
        id: `d-${decCounter}`,
        toolName: outward ? 'message_send' : 'Bash',
        summary: `cmd-${decCounter}`,
        extraRaw: outward ? { outward_write: true } : {}
      });
      if (rng() < 0.5) {
        detailModel.decision = dec;
        hoverDecisions.cards = [];
      } else {
        detailModel.decision = undefined;
        hoverDecisions.cards = [{
          key: `ck-${decCounter}`,
          machine: row.machine,
          session: row.session,
          manager: '',
          supervisorHeld: false,
          preview: `cmd-${decCounter}`,
          request: dec,
          quickOptions: () => ['allow', 'deny']
        }];
      }
    };
    setFreshDecision();

    for (let step = 0; step < 30; step++) {
      const r = rng();
      if (r < 0.22 && mounted) {
        const t = deck.resolveHoverPendingTarget();
        if (t && t.canQuickDecide) {
          assert.equal(t.decision ? JSON.parse(t.decision.raw).outward_write : JSON.parse(t.card.request.raw).outward_write, undefined,
            `seed=${seed}: outward_write must never be quick-decidable`);
          deck.confirmHoverQuickApproval(rng() < 0.5, t);
        }
      } else if (r < 0.42 && dialogs.length > 0) {
        const dlg = dialogs.splice(Math.floor(rng() * dialogs.length), 1)[0];
        if (rng() < 0.7) dlg.secondaryButton.action();
        else if (dlg.primaryButton?.action) dlg.primaryButton.action();
      } else if (r < 0.54) {
        setFreshDecision();
      } else if (r < 0.64) {
        deck.hoverActive = !deck.hoverActive;
        if (typeof deck.contextChanged === 'function') deck.contextChanged();
      } else if (r < 0.74) {
        const nextScope = `hub-${Math.floor(rng() * 3)}:mgr`;
        model.switchScope(nextScope);
        detailModel.switchScope(nextScope);
        if (typeof deck.contextChanged === 'function') deck.contextChanged();
      } else if (r < 0.90 && (answerCalls.length > 0 || queueCalls.length > 0)) {
        if (answerCalls.length > 0 && (queueCalls.length === 0 || rng() < 0.5)) {
          const call = answerCalls.shift();
          const ok = call.admit();
          if (rng() < 0.8) {
            if (!ok) call.model.error = '';
            call.deferred.resolve();
          } else {
            call.deferred.reject(new Error('net'));
          }
        } else if (queueCalls.length > 0) {
          const call = queueCalls.shift();
          const ok = call.visible();
          if (rng() < 0.8) {
            if (!ok) hoverDecisions.error = '';
            call.deferred.resolve();
          } else {
            call.deferred.reject(new Error('net'));
          }
        }
      } else if (r >= 0.94) {
        mounted = false;
        if (typeof deck.aboutToDisappear === 'function') deck.aboutToDisappear();
      }
      await tick();
    }

    while (answerCalls.length > 0) answerCalls.shift().deferred.resolve();
    while (queueCalls.length > 0) queueCalls.shift().deferred.resolve();
    await tick();
    await tick();

    assert.equal(deck.hoverApprovalBusy, false, `seed=${seed}: hoverApprovalBusy deadlocked true`);

    // Unmount and confirm any remaining open dialogs cannot submit or toast
    const callsBefore = answerCalls.length + queueCalls.length;
    const toastsBefore = toasts.length;
    if (typeof deck.aboutToDisappear === 'function') deck.aboutToDisappear();
    for (const dlg of dialogs) dlg.secondaryButton.action();
    await tick();
    assert.equal(answerCalls.length + queueCalls.length, callsBefore, `seed=${seed}: post-unmount dialog submitted approval`);
    assert.equal(toasts.length, toastsBefore, `seed=${seed}: post-unmount dialog triggered toast`);
  }
});
