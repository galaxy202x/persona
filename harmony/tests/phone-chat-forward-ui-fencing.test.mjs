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

const compPath = new URL('../entry/src/main/ets/components/PhoneChatForward.ets', import.meta.url);

function createHarnesses() {
  const source = readFileSync(compPath, 'utf8');

  const pickStart = source.indexOf('export struct PhoneChatPickBar');
  const pickEnd = source.indexOf('  @Builder action(', pickStart);
  assert.ok(pickStart >= 0 && pickEnd > pickStart, 'Failed to extract PhoneChatPickBar logic');
  const pickBody = source
    .slice(pickStart, pickEnd)
    .replace('export struct PhoneChatPickBar', 'class PickBar')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const pickerStart = source.indexOf('export struct PhoneChatForwardPicker');
  const pickerEnd = source.indexOf('  @Builder option(', pickerStart);
  assert.ok(pickerStart >= 0 && pickerEnd > pickerStart, 'Failed to extract PhoneChatForwardPicker logic');
  const pickerBody = source
    .slice(pickerStart, pickerEnd)
    .replace('export struct PhoneChatForwardPicker', 'class ForwardPicker')
    .replace(/@(?:Require|Param|Local|Event|Computed)\s+/g, '')
    .replace(/@Monitor\([^)]*\)\s*/g, '');

  const shareCalls = [];
  const clipboardWrites = [];
  let totalShareCalls = 0;
  let totalClipboardWrites = 0;
  const completeCalls = [];
  const chooseCalls = [];
  const newAgentCalls = [];
  const onTargets = [];
  const onNewAgents = [];

  const shareForwardImages = (_ctx, done, valid) => {
    const d = deferred();
    totalShareCalls++;
    shareCalls.push({ done, valid, deferred: d });
    return d.promise;
  };
  const pasteboard = {
    MIMETYPE_TEXT_PLAIN: 'text/plain',
    createData: (_mime, text) => text,
    getSystemPasteboard: () => ({
      setData(text) {
        const d = deferred();
        totalClipboardWrites++;
        clipboardWrites.push({ text, deferred: d });
        return d.promise;
      }
    })
  };
  const Wire = {
    text: (rec, key, fb = '') => (rec && typeof rec[key] === 'string' ? rec[key] : fb)
  };
  const tr = (k) => k;
  const nativeEnvironment = { dark: false, isCompactSlab: false, windowHeightPx: 1000, keyboardHeightPx: 0 };
  const i18n = { System: { getSystemLanguage: () => 'en-US' } };
  class SearchController { stopEditing() {} }

  const PickBar = new Function(
    'shareForwardImages',
    'pasteboard',
    'Wire',
    'tr',
    'nativeEnvironment',
    stripTypeScriptTypes(pickBody + '\n}', { mode: 'transform' }) + '\nreturn PickBar;'
  )(shareForwardImages, pasteboard, Wire, tr, nativeEnvironment);

  const ForwardPicker = new Function(
    'shareForwardImages',
    'Wire',
    'tr',
    'nativeEnvironment',
    'i18n',
    'SearchController',
    stripTypeScriptTypes(pickerBody + '\n}', { mode: 'transform' }) + '\nreturn ForwardPicker;'
  )(shareForwardImages, Wire, tr, nativeEnvironment, i18n, SearchController);

  let gen = 1;
  let scope = 'hubA:conv1';
  const makeModel = () => ({
    connected: true,
    language: 'en-US',
    scope() { return scope; },
    connectionGeneration() { return gen; },
    owns(g, s) { return this.connected && g === gen && s === scope; },
    switchScope(next) { scope = next; gen++; }
  });
  const model = makeModel();

  const state = {
    picked: ['m1'],
    include: true,
    choosing: false,
    picking: true,
    busy: false,
    error: '',
    query: '',
    ended: 0,
    isPicking(src) { return this.picking && src === model && src.connected; },
    isChoosing(src) { return this.choosing && src === model && src.connected; },
    selected() { return this.picked.map((id) => ({ itemId: id })); },
    previews() { return []; },
    sections() { return []; },
    end() { this.ended++; this.picking = false; this.choosing = false; this.busy = false; },
    complete(src, exportImage, valid) {
      const d = deferred();
      completeCalls.push({ src, exportImage, valid, deferred: d });
      return d.promise;
    },
    choose(src, row) {
      const d = deferred();
      chooseCalls.push({ src, row, deferred: d });
      return d.promise;
    },
    chooseNewAgent(src) {
      const d = deferred();
      newAgentCalls.push({ src, deferred: d });
      return d.promise;
    }
  };

  const pickBar = new PickBar();
  pickBar.source = model;
  pickBar.state = state;
  pickBar.getUIContext = () => ({ getHostContext: () => ({ tag: 'ability' }) });

  const picker = new ForwardPicker();
  picker.source = model;
  picker.state = state;
  picker.onTarget = (row) => onTargets.push(row.id);
  picker.onNewAgent = () => onNewAgents.push(1);
  picker.getUIContext = () => ({
    px2vp: (v) => v,
    getHostContext: () => ({ tag: 'ability' })
  });

  return {
    pickBar,
    picker,
    model,
    state,
    shareCalls,
    clipboardWrites,
    counts: () => ({ shares: totalShareCalls, clips: totalClipboardWrites }),
    completeCalls,
    chooseCalls,
    newAgentCalls,
    onTargets,
    onNewAgents
  };
}

test('PhoneChatPickBar fences copy/export across cancel+re-pick, include toggle, Hub switch, and unmount', async () => {
  const h = createHarnesses();
  if (typeof h.pickBar.aboutToAppear === 'function') h.pickBar.aboutToAppear();

  // Start copy #1
  const p1 = h.pickBar.copy(false);
  await tick();
  assert.equal(h.completeCalls.length, 1);
  assert.equal(h.pickBar.working, true);

  // User cancels picking, then re-enters picking on the SAME message id while p1 is still in flight
  h.state.end();
  if (typeof h.pickBar.pickContextChanged === 'function') h.pickBar.pickContextChanged();
  assert.equal(h.pickBar.working, false, 'ending pick mode must clear working lock');
  h.state.picking = true;
  h.state.picked = ['m1'];
  if (typeof h.pickBar.pickContextChanged === 'function') h.pickBar.pickContextChanged();

  // Stale p1 resolves now -> MUST NOT write clipboard or call state.end() on the new picking session!
  h.completeCalls[0].deferred.resolve({ refs: [{ author: 'A', text: 'stale' }], images: [] });
  await p1;
  await tick();
  assert.equal(h.clipboardWrites.length, 0, 'stale copy from previous picking session must not overwrite clipboard');
  assert.equal(h.state.picking, true, 'stale copy must not end the new picking session');

  // Toggle include during in-flight copy -> must invalidate valid()
  const p2 = h.pickBar.copy(false);
  await tick();
  assert.equal(h.completeCalls.length, 2);
  h.state.include = false;
  if (typeof h.pickBar.pickContextChanged === 'function') h.pickBar.pickContextChanged();
  assert.equal(h.completeCalls[1].valid(), false, 'toggling include must invalidate in-flight copy valid()');
  h.completeCalls[1].deferred.resolve({ refs: [{ author: 'A', text: 'old-include' }], images: [] });
  await p2;
  await tick();
  assert.equal(h.clipboardWrites.length, 0);

  // Unmount during in-flight export -> must NOT invoke shareForwardImages
  const p3 = h.pickBar.copy(true);
  await tick();
  assert.equal(h.completeCalls.length, 3);
  if (typeof h.pickBar.aboutToDisappear === 'function') h.pickBar.aboutToDisappear();
  h.completeCalls[2].deferred.resolve({ refs: [{ author: 'A', text: 'unmounted' }], images: [] });
  await p3;
  await tick();
  assert.equal(h.shareCalls.length, 0, 'unmounted PickBar must not invoke shareForwardImages');
});

test('PhoneChatForwardPicker prevents state.busy deadlock on Hub switch, blocks stale reopen hijack, and fences pick/newAgent on unmount', async () => {
  const h = createHarnesses();
  h.state.picking = false;
  h.state.choosing = true;
  if (typeof h.picker.aboutToAppear === 'function') h.picker.aboutToAppear();

  // Start share() -> state.busy = true
  const s1 = h.picker.share();
  await tick();
  assert.equal(h.completeCalls.length, 1);
  assert.equal(h.state.busy, true);

  // Switch Hub mid-share (isChoosing becomes false via disconnect/scope switch without cancelPicker) -> state.busy MUST NOT stay deadlocked true!
  h.model.switchScope('hubB:conv2');
  h.state.choosing = false;
  if (typeof h.picker.pickerContextChanged === 'function') h.picker.pickerContextChanged();
  h.completeCalls[0].deferred.resolve({ refs: [{ author: 'A', text: 'stale' }], images: [] });
  await s1;
  await tick();
  assert.equal(h.state.busy, false, 'state.busy must not remain deadlocked true when share() exits after Hub/scope switch');
  assert.equal(h.shareCalls.length, 0, 'stale share must not launch system share sheet');

  // Reopen picker, tap a row twice rapidly -> must invoke choose() only ONCE
  h.state.choosing = true;
  if (typeof h.picker.pickerContextChanged === 'function') h.picker.pickerContextChanged();
  const rowA = { id: 'target-A' };
  const c1 = h.picker.pick(rowA);
  const c2 = h.picker.pick(rowA);
  await tick();
  assert.equal(h.chooseCalls.length, 1, 'rapid double-tap pick() must not fire duplicate choose()');

  // Unmount picker before choose() resolves -> must NOT invoke onTarget(rowA)
  if (typeof h.picker.aboutToDisappear === 'function') h.picker.aboutToDisappear();
  h.chooseCalls[0].deferred.resolve(true);
  await Promise.all([c1, c2]);
  await tick();
  assert.deepEqual(h.onTargets, [], 'unmounted picker must not fire onTarget callback');
});

test('seeded interleaving: 50 seeds of PickBar copy/export and ForwardPicker pick/newAgent/share across Hub switches and unmount leave zero busy deadlocks or post-unmount side effects', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const h = createHarnesses();
    if (typeof h.pickBar.aboutToAppear === 'function') h.pickBar.aboutToAppear();
    if (typeof h.picker.aboutToAppear === 'function') h.picker.aboutToAppear();
    let pickMounted = true;
    let pickerMounted = true;

    for (let step = 0; step < 34; step++) {
      const r = rng();
      if (r < 0.14 && pickMounted) {
        h.state.picking = true;
        h.state.choosing = false;
        void h.pickBar.copy(rng() < 0.5);
      } else if (r < 0.28 && pickerMounted) {
        h.state.choosing = true;
        const mode = rng();
        if (mode < 0.34) void h.picker.share();
        else if (mode < 0.67) void h.picker.pick({ id: `row-${step}` });
        else void h.picker.newAgent();
      } else if (r < 0.40) {
        h.state.include = !h.state.include;
        if (typeof h.pickBar.pickContextChanged === 'function') h.pickBar.pickContextChanged();
      } else if (r < 0.52) {
        h.state.choosing = !h.state.choosing;
        h.state.picking = !h.state.choosing;
        if (typeof h.pickBar.pickContextChanged === 'function') h.pickBar.pickContextChanged();
        if (typeof h.picker.pickerContextChanged === 'function') h.picker.pickerContextChanged();
      } else if (r < 0.62) {
        h.model.switchScope(`hub-${Math.floor(rng() * 3)}:c${step}`);
        if (typeof h.pickBar.pickContextChanged === 'function') h.pickBar.pickContextChanged();
        if (typeof h.picker.pickerContextChanged === 'function') h.picker.pickerContextChanged();
      } else if (r < 0.90) {
        const pools = [
          [h.completeCalls, (c) => c.deferred.resolve({ refs: [{ author: 'A', text: 'x' }], images: [] })],
          [h.shareCalls, (c) => c.deferred.resolve()],
          [h.clipboardWrites, (c) => c.deferred.resolve()],
          [h.chooseCalls, (c) => c.deferred.resolve(true)],
          [h.newAgentCalls, (c) => c.deferred.resolve(true)]
        ].filter(([a]) => a.length > 0);
        if (pools.length > 0) {
          const [arr, finish] = pools[Math.floor(rng() * pools.length)];
          const item = arr.splice(Math.floor(rng() * arr.length), 1)[0];
          if (rng() < 0.2) item.deferred.reject(new Error('err'));
          else finish(item);
        }
      } else if (r >= 0.94) {
        if (pickMounted) {
          pickMounted = false;
          if (typeof h.pickBar.aboutToDisappear === 'function') h.pickBar.aboutToDisappear();
        }
        if (pickerMounted) {
          pickerMounted = false;
          if (typeof h.picker.aboutToDisappear === 'function') h.picker.aboutToDisappear();
        }
      }
      await tick();
    }

    if (pickMounted && typeof h.pickBar.aboutToDisappear === 'function') h.pickBar.aboutToDisappear();
    if (pickerMounted && typeof h.picker.aboutToDisappear === 'function') h.picker.aboutToDisappear();
    const sharesAfter = h.counts().shares;
    const targetsAfter = h.onTargets.length + h.onNewAgents.length;
    const clipsAfter = h.counts().clips;

    for (const arr of [h.completeCalls, h.shareCalls, h.clipboardWrites, h.chooseCalls, h.newAgentCalls]) {
      while (arr.length > 0) arr.shift().deferred.resolve({ refs: [{ author: 'A', text: 'drain' }], images: [] });
    }
    await tick();
    await tick();

    assert.equal(h.pickBar.working, false, `seed=${seed}: pickBar.working deadlocked`);
    assert.equal(h.state.busy, false, `seed=${seed}: state.busy deadlocked`);
    assert.equal(h.counts().shares, sharesAfter, `seed=${seed}: post-unmount shareForwardImages fired`);
    assert.equal(h.counts().clips, clipsAfter, `seed=${seed}: post-unmount clipboard write fired`);
    assert.equal(h.onTargets.length + h.onNewAgents.length, targetsAfter, `seed=${seed}: post-unmount target callback fired`);
  }
});
