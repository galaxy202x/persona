import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (
      context.parentURL &&
      !context.parentURL.startsWith('data:') &&
      specifier.startsWith('.') &&
      !/\.(ets|ts|js|mjs)$/.test(specifier)
    ) {
      const candidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(candidate)) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return nextResolve(specifier, context);
  }
});

const continuation = await import('../entry/src/main/ets/core/ContinuationState.ts');
const foldPosture = await import('../entry/src/main/ets/core/FoldPosture.ts');
const hoverFlex = await import('../entry/src/main/ets/core/HoverFlexContinuity.ts');
const keyboardShortcuts = await import('../entry/src/main/ets/core/KeyboardShortcuts.ts');
const routeState = await import('../entry/src/main/ets/core/ShellRouteState.ts');
const triFold = await import('../entry/src/main/ets/core/TriFoldCockpit.ts');
const workstationLayout = await import('../entry/src/main/ets/core/WorkstationLayout.ts');

const readEts = (rel) => readFileSync(new URL(`../entry/src/main/ets/${rel}`, import.meta.url), 'utf8');

function extractClass(source, name, deps = {}) {
  const match = source.match(new RegExp(`export class ${name} \\{[^]*?^}`, 'm'));
  assert.ok(match, `missing class ${name}`);
  const code = stripTypeScriptTypes(
    match[0].replace('export ', '').replace(/@(Trace|Computed) /g, '')
  );
  return new Function(...Object.keys(deps), `${code}\nreturn ${name};`)(...Object.values(deps));
}

function extractMethods(source, names, deps = {}) {
  const bodies = names.map((name) => {
    const match = source.match(new RegExp(`^  (?:private |async )?${name}\\([^]*?^  }`, 'm'));
    assert.ok(match, `missing method ${name}`);
    return match[0];
  });
  const code = stripTypeScriptTypes(`class Subject {\n${bodies.join('\n')}\n}`);
  return new Function(...Object.keys(deps), `${code}\nreturn Subject;`)(...Object.values(deps));
}

test('ContinuationState readContinuationScroll & stageContinuationScroll preserve scroll anchor with strict scope fencing', () => {
  continuation.resetContinuationReader();
  const targetA = {
    profileScope: 'hub-a',
    managerId: 'mgr-1',
    demoMode: false,
    routeKind: 'conversation',
    machineId: 'm-1',
    sessionId: 'conv-main'
  };
  const targetWrongMgr = { ...targetA, managerId: 'mgr-2' };
  const targetWrongDemo = { ...targetA, demoMode: true };
  const restoredCalls = [];
  let liveAnchor = { id: 'msg-42', offset: -28.5, atEnd: false, clearFloorSeq: 3 };

  const releaseA = continuation.bindContinuationReader({
    target: targetA,
    read: () => liveAnchor,
    restore: (scroll) => {
      restoredCalls.push(scroll);
      return true;
    }
  });

  // Scope-matched read returns exact live scroll anchor; mismatched scopes return undefined.
  assert.deepEqual(continuation.readContinuationScroll(targetA), liveAnchor);
  assert.equal(continuation.readContinuationScroll(targetWrongMgr), undefined);
  assert.equal(continuation.readContinuationScroll(targetWrongDemo), undefined);

  // Immediate restore when target reader is currently mounted.
  assert.equal(continuation.stageContinuationScroll(targetA, liveAnchor), true);
  assert.deepEqual(restoredCalls, [liveAnchor]);

  // Staging while unmounted restores automatically once the matching reader binds again.
  releaseA();
  assert.equal(continuation.readContinuationScroll(targetA), undefined);
  assert.equal(continuation.stageContinuationScroll(targetA, { id: 'msg-99', offset: -14, atEnd: false }), false);

  // Wrong-scope reader must NOT consume the staged scroll.
  const wrongRestores = [];
  const releaseWrong = continuation.bindContinuationReader({
    target: targetWrongMgr,
    read: () => undefined,
    restore: (scroll) => {
      wrongRestores.push(scroll);
      return true;
    }
  });
  assert.deepEqual(wrongRestores, []);
  releaseWrong();

  // Matching reader consumes the staged scroll on bind.
  const remountRestores = [];
  const releaseRemount = continuation.bindContinuationReader({
    target: targetA,
    read: () => undefined,
    restore: (scroll) => {
      remountRestores.push(scroll);
      return true;
    }
  });
  assert.deepEqual(remountRestores, [{ id: 'msg-99', offset: -14, atEnd: false }]);
  releaseRemount();

  // P1 #4: Posture scroll restore/staging MUST NOT overwrite or clear an unrelated cross-device continuation scroll.
  const targetB = {
    profileScope: 'hub-a',
    managerId: 'mgr-1',
    demoMode: false,
    routeKind: 'session',
    machineId: 'm-2',
    sessionId: 'sess-remote'
  };
  const crossDeviceStateB = continuation.buildContinuationState({
    ...targetB,
    section: 1,
    scroll: { id: 'msg-remote-7', offset: -50, atEnd: false }
  });
  assert.ok(crossDeviceStateB);
  continuation.restoreContinuationScroll(crossDeviceStateB);

  // Immediate posture restore on mounted Chat A must leave Chat B's cross-device scroll intact.
  const restoresA = [];
  const releaseA2 = continuation.bindContinuationReader({
    target: targetA,
    read: () => undefined,
    restore: (scroll) => { restoresA.push(scroll); return true; }
  });
  assert.equal(continuation.stageContinuationScroll(targetA, { id: 'msg-local-5', offset: -12, atEnd: false }), true);
  assert.deepEqual(restoresA, [{ id: 'msg-local-5', offset: -12, atEnd: false }]);
  releaseA2();

  // Staging an unmounted posture scroll for Chat A also preserves Chat B's cross-device scroll.
  assert.equal(continuation.stageContinuationScroll(targetA, { id: 'msg-local-6', offset: -22, atEnd: false }), false);

  const restoresB = [];
  const releaseB = continuation.bindContinuationReader({
    target: targetB,
    read: () => undefined,
    restore: (scroll) => { restoresB.push(scroll); return true; }
  });
  assert.deepEqual(restoresB, [{ id: 'msg-remote-7', offset: -50, atEnd: false }]);
  releaseB();

  // Chat A's staged posture scroll is still available when Chat A remounts afterwards.
  const restoresAAfter = [];
  const releaseA3 = continuation.bindContinuationReader({
    target: targetA,
    read: () => undefined,
    restore: (scroll) => { restoresAAfter.push(scroll); return true; }
  });
  assert.deepEqual(restoresAAfter, [{ id: 'msg-local-6', offset: -22, atEnd: false }]);
  releaseA3();

  // P1 #4 (same-target ordering): An older staged posture scroll MUST NOT restore after a newer
  // cross-device restoreContinuationScroll() for the same target.
  const stagedOlder = continuation.stageContinuationScroll(targetA, { id: 'posture', offset: -18, atEnd: false });
  assert.equal(stagedOlder, false);
  const remoteForSameTarget = continuation.buildContinuationState({
    ...targetA,
    section: 0,
    scroll: { id: 'remote', offset: -90, atEnd: false }
  });
  assert.ok(remoteForSameTarget);
  continuation.restoreContinuationScroll(remoteForSameTarget);
  const sequence = [];
  const releaseSameTarget = continuation.bindContinuationReader({
    target: targetA,
    read: () => undefined,
    restore: (scroll) => { sequence.push(scroll.id); return true; }
  });
  assert.deepEqual(sequence, ['remote']);
  releaseSameTarget();
  continuation.resetContinuationReader();
});

test('PostureScrollContinuity & Index restorePostureContinuity preserve scroll, draft, and scope isolation', () => {
  continuation.resetContinuationReader();
  const indexSrc = readEts('pages/Index.ets');
  const Subject = extractMethods(
    indexSrc,
    ['activePostureScrollTarget', 'restorePostureContinuity'],
    {}
  );
  const target = {
    profileScope: 'hub-live',
    managerId: 'assistant',
    demoMode: false,
    routeKind: 'conversation',
    machineId: 'studio',
    sessionId: 'main-chat'
  };
  const restoredScrolls = [];
  const release = continuation.bindContinuationReader({
    target,
    read: () => ({ id: 'msg-77', offset: -36, atEnd: false }),
    restore: (scroll) => {
      restoredScrolls.push(scroll);
      return true;
    }
  });

  const updates = [];
  const pendingDrafts = [];
  const detailModel = {
    demo: false,
    profile: { id: 'hub-live', manager: 'assistant' },
    scope: () => 'hub-live:assistant',
    selected: { kind: 'conversation', machine: 'studio', id: 'main-chat', session: '', key: () => 'conv:main-chat' },
    draft: '',
    draftLoading: false,
    isChat: () => true,
    updateDraft: (text) => { updates.push(text); detailModel.draft = text; },
    setPendingContinuationDraft: (...args) => pendingDrafts.push(args)
  };
  const page = Object.assign(new Subject(), {
    postureScroll: new continuation.PostureScrollContinuity(),
    model: { demo: false, profile: { id: 'hub-live', manager: 'assistant' }, scope: () => page.model.profile.id + ':' + page.model.profile.manager },
    detailModel
  });

  const [anchorId, offsetVp] = page.postureScroll.capture(page.activePostureScrollTarget());
  assert.equal(anchorId, 'msg-77');
  assert.equal(offsetVp, 36);

  // Same scope restores both draft (inline when empty) and live scroll anchor.
  page.restorePostureContinuity('conv:main-chat', 'Unsent unfold note');
  assert.deepEqual(updates, ['Unsent unfold note']);
  assert.deepEqual(restoredScrolls, [{ id: 'msg-77', offset: -36, atEnd: false }]);
  assert.deepEqual(pendingDrafts, []);

  // P1 #2: Same mounted chat with a non-empty live draft MUST NOT queue setPendingContinuationDraft
  // (which would otherwise resurrect a later sent/deleted draft on chat switch), even if draftLoading is true.
  page.postureScroll.capture(page.activePostureScrollTarget());
  detailModel.draft = 'Already present live draft';
  detailModel.draftLoading = false;
  detailModel.isChat = () => true;
  page.restorePostureContinuity('conv:main-chat', 'Already present live draft');
  assert.equal(updates.length, 1);
  assert.deepEqual(pendingDrafts, []);

  page.postureScroll.capture(page.activePostureScrollTarget());
  detailModel.draft = 'existing';
  detailModel.draftLoading = true;
  detailModel.isChat = () => true;
  page.restorePostureContinuity('conv:main-chat', 'existing');
  assert.equal(updates.length, 1);
  assert.deepEqual(pendingDrafts, []);

  // When same mounted chat has an empty draft and is currently loading (draftLoading === true), pending draft IS queued.
  page.postureScroll.capture(page.activePostureScrollTarget());
  detailModel.draft = '';
  detailModel.draftLoading = true;
  page.restorePostureContinuity('conv:main-chat', 'Draft while loading');
  assert.deepEqual(pendingDrafts, [['hub-live', 'studio', 'main-chat', 'Draft while loading', 'assistant']]);
  detailModel.draftLoading = false;

  // When unmounted on unfold (!sameChat), draft falls back to pending continuation draft and scroll stages cleanly.
  const [anchor2, offset2] = page.postureScroll.capture(page.activePostureScrollTarget());
  assert.deepEqual([anchor2, offset2], ['msg-77', 36]);
  detailModel.draft = '';
  detailModel.isChat = () => false;
  page.restorePostureContinuity('conv:main-chat', 'Pending draft');
  assert.deepEqual(pendingDrafts, [
    ['hub-live', 'studio', 'main-chat', 'Draft while loading', 'assistant'],
    ['hub-live', 'studio', 'main-chat', 'Pending draft', 'assistant']
  ]);

  // P1 #3: Secondary-Hub / secondary-manager detailModel validates against detailModel's own scope,
  // NOT primary this.model.scope(), so secondary conversations preserve scroll and draft across posture transitions.
  const secondaryTarget = {
    profileScope: 'hub-secondary',
    managerId: 'mgr-2',
    demoMode: false,
    routeKind: 'session',
    machineId: 'node-2',
    sessionId: 'sess-sec'
  };
  const secondaryRestores = [];
  const releaseSecondary = continuation.bindContinuationReader({
    target: secondaryTarget,
    read: () => ({ id: 'msg-sec-9', offset: -64, atEnd: false }),
    restore: (scroll) => { secondaryRestores.push(scroll); return true; }
  });
  const secUpdates = [];
  const secDetail = {
    demo: false,
    profile: { id: 'hub-secondary', manager: 'mgr-2' },
    scope: () => 'hub-secondary:mgr-2',
    selected: { kind: 'session', machine: 'node-2', id: 'sess-sec', session: 'sess-sec', key: () => 'sess:sec' },
    draft: '',
    draftLoading: false,
    isChat: () => true,
    updateDraft: (text) => { secUpdates.push(text); secDetail.draft = text; },
    setPendingContinuationDraft: () => assert.fail('mounted secondary chat with empty draft should update inline')
  };
  page.model.profile = { id: 'hub-primary', manager: 'assistant' };
  page.detailModel = secDetail;
  assert.deepEqual(page.postureScroll.capture(page.activePostureScrollTarget()), ['msg-sec-9', 64]);
  page.restorePostureContinuity('sess:sec', 'Secondary hub draft');
  assert.deepEqual(secUpdates, ['Secondary hub draft']);
  assert.deepEqual(secondaryRestores, [{ id: 'msg-sec-9', offset: -64, atEnd: false }]);
  releaseSecondary();

  // Cross-scope restore MUST NOT leak scroll, inline draft, or pending draft after detailModel switches Hub profile.
  page.detailModel = detailModel;
  detailModel.isChat = () => true;
  detailModel.draft = '';
  page.postureScroll.capture(page.activePostureScrollTarget());
  detailModel.profile = { id: 'other-hub', manager: 'assistant' };
  const beforeScrolls = restoredScrolls.length;
  const beforeUpdates = updates.length;
  const beforePending = pendingDrafts.length;
  page.restorePostureContinuity('conv:main-chat', 'Cross-hub draft');
  assert.equal(restoredScrolls.length, beforeScrolls);
  assert.equal(updates.length, beforeUpdates);
  assert.equal(pendingDrafts.length, beforePending);

  release();
  continuation.resetContinuationReader();
});

test('ShellRoutes ensureMainDestination(true) bypasses consumed defaultMainAttempt on unfold', () => {
  const routesSrc = readEts('models/ShellRoutes.ets');
  const Subject = extractMethods(routesSrc, ['ensureMainDestination'], {});
  let resolveCalls = 0;
  const routes = Object.assign(new Subject(), {
    model: {
      ready: true,
      connected: true,
      section: 0,
      mainId: 'main-1',
      mainMachineId: 'studio',
      scope: () => 'hub-live:assistant',
      connectionGeneration: () => 2
    },
    navigationRestoredScope: 'hub-live:assistant',
    showSheet: false,
    spacesShown: false,
    stack: { size: () => 0 },
    defaultMainPending: false,
    creatingConversations: new Set(),
    defaultMainAttempt: '',
    resolveMainDestination: () => { resolveCalls++; }
  });

  // Initial cover attempt consumes defaultMainAttempt.
  routes.ensureMainDestination();
  assert.equal(resolveCalls, 1);

  // Repeat non-forced call is deduplicated.
  routes.ensureMainDestination();
  assert.equal(resolveCalls, 1);

  // Forced call on cover -> unfolded transition re-opens Main conversation cleanly.
  routes.ensureMainDestination(true);
  assert.equal(resolveCalls, 2);

  // Forced call still respects non-empty stack and disconnected guards.
  routes.stack = { size: () => 1 };
  routes.ensureMainDestination(true);
  assert.equal(resolveCalls, 2);
  routes.stack = { size: () => 0 };
  routes.model.connected = false;
  routes.ensureMainDestination(true);
  assert.equal(resolveCalls, 2);
});

test('ShellWorkstation unfold handles section 0 & section 1 multi-pane destinations, real continuity, and Mate X7 dual_unfolded autoShowInspector=false', () => {
  // Confirm Mate X7 dual_unfolded (707vp) keeps autoShowInspector=false per design.
  const mateX7Layout = foldPosture.resolveFoldLayout({
    widthClass: 'md',
    windowWidthVp: 707.2,
    windowHeightVp: 773.1,
    isFoldable: true,
    foldStatus: 1,
    foldDisplayMode: 1,
    nativeHoverAvailable: false
  });
  assert.equal(mateX7Layout.posture, 'dual_unfolded');
  assert.equal(mateX7Layout.navigationMode, 'split');
  assert.equal(mateX7Layout.autoShowInspector, false);
  assert.equal(mateX7Layout.supportsInspector, true);

  const wsSrc = readEts('models/ShellWorkstation.ets');
  const WidthBreakpoint = { WIDTH_SM: 1, WIDTH_MD: 2, WIDTH_LG: 3, WIDTH_XL: 4 };
  const ShellWorkstation = extractClass(wsSrc, 'ShellWorkstation', {
    WidthBreakpoint,
    hilog: { info() {}, warn() {}, error() {} },
    isTriFoldPostureKind: routeState.isTriFoldPostureKind,
    isWideShell: routeState.isWideShell,
    shouldShowFoldInspector: routeState.shouldShowFoldInspector,
    resolveFoldLayout: foldPosture.resolveFoldLayout,
    widthClassFromBreakpoint: foldPosture.widthClassFromBreakpoint,
    CoverContinuityLedger: hoverFlex.CoverContinuityLedger,
    resolveFoldTargetKey: hoverFlex.resolveFoldTargetKey,
    resolveHoverFlexLayout: hoverFlex.resolveHoverFlexLayout,
    createDefaultWorkstationLayout: workstationLayout.createDefaultWorkstationLayout,
    createWorkstationHydrationDirty: workstationLayout.createWorkstationHydrationDirty,
    resolvePreferredInspectorWidth: workstationLayout.resolvePreferredInspectorWidth,
    resolvePreferredMasterWidth: workstationLayout.resolvePreferredMasterWidth,
    solveThreePaneBudget: workstationLayout.solveThreePaneBudget,
    planPostureTransition: triFold.planPostureTransition,
    reconcileHydrationPlan: triFold.reconcileHydrationPlan,
    TriFoldPostureStabilizer: class {
      submit(layout, _w, cb) { cb(layout); return true; }
      dispose() {}
    },
    availableWorkstationPanes: keyboardShortcuts.availableWorkstationPanes,
    cycleWorkstationPane: keyboardShortcuts.cycleWorkstationPane,
    Tokens: { collapsed: 64 }
  });

  const makeHarness = (section) => {
    const events = [];
    let currentBp = WidthBreakpoint.WIDTH_SM;
    let widthVp = 345;
    let heightVp = 780;
    let foldStatus = 2;
    let foldDisplayMode = 2;
    let stackEmpty = true;
    const sessions = [
      { key: () => 'sess:alpha', id: 'alpha', kind: 'session' },
      { key: () => 'sess:beta', id: 'beta', kind: 'session' }
    ];
    const model = {
      section,
      profile: { id: 'hub-1', manager: 'assistant' },
      demo: false,
      connected: true,
      selected: sessions[1],
      sessions,
      continuationWorkbenchTab: 0,
      continuationInspectorOpen: false,
      scope: () => 'hub-1:assistant'
    };
    const detailModel = {
      selected: section === 0
        ? { key: () => 'conv:main', id: 'main', kind: 'conversation' }
        : sessions[1],
      draft: 'Unsent posture draft'
    };
    const environment = {
      windowWidthPx: 0,
      windowHeightPx: 0,
      creaseTopPx: 0,
      creaseHeightPx: 0,
      keyboardHeightPx: 0,
      safeTopPx: 0,
      fontScale: 1,
      isFoldable: true,
      get foldStatus() { return foldStatus; },
      get foldDisplayMode() { return foldDisplayMode; },
      nativeHoverAvailable: false,
      syncPosture() {}
    };
    const ws = new ShellWorkstation({
      model: () => model,
      detailModel: () => detailModel,
      ui: () => ({ getWindowWidthBreakpoint: () => currentBp, px2vp: (v) => v }),
      environment,
      floatWindow: { reconcilePrimaryOwner() {} },
      desktopStatusBar: {},
      phoneWidth: () => widthVp,
      phoneHeight: () => heightVp,
      narrowFullscreen: () => false,
      clearPhoneHeaderHeight: () => events.push('clearPhoneHeader'),
      clearNarrowFullscreen: () => events.push('clearNarrowFullscreen'),
      sidebarMounted: () => true,
      shownName: () => '',
      openPersona: () => events.push('openPersona'),
      ensureMainDestination: (force) => events.push(['ensureMain', force]),
      capturePostureScroll: () => {
        events.push('captureScroll');
        return ['msg-18', 42];
      },
      restorePostureContinuity: (selectedKey, draftText) => {
        events.push(['restoreContinuity', selectedKey, draftText]);
      },
      clearPostureScroll: () => events.push('clearScroll'),
      stackEmpty: () => stackEmpty,
      screenRow: () => undefined,
      relayRows: () => [],
      openPickedChat: (row) => events.push(['openPicked', row.key()]),
      openRow: (row) => events.push(['openRow', row.key()]),
      keyName: () => '',
      textInputFocused: () => false,
      listActive: () => false,
      paletteOpen: () => false,
      toggleShortcutHud() {},
      openQuickPalette() {},
      search() {},
      startFromPlace() {},
      openXiaoYiQuick() {},
      dismissTopOverlay: () => false
    });
    return {
      ws,
      events,
      setCover() {
        currentBp = WidthBreakpoint.WIDTH_SM;
        widthVp = 345;
        heightVp = 780;
        foldStatus = 2;
        foldDisplayMode = 2;
      },
      setUnfolded() {
        currentBp = WidthBreakpoint.WIDTH_MD;
        widthVp = 707.2;
        heightVp = 773.1;
        foldStatus = 1;
        foldDisplayMode = 1;
      },
      setStackEmpty(v) { stackEmpty = v; }
    };
  };

  // 1. Section 0 (Assistant): cover -> dual_unfolded captures scroll, restores continuity, and opens main destination.
  const h0 = makeHarness(0);
  h0.setCover();
  h0.ws.updateBreakpoint();
  assert.equal(h0.ws.wide(), false);
  h0.setUnfolded();
  h0.ws.updateBreakpoint();
  assert.equal(h0.ws.wide(), true);
  assert.equal(h0.ws.showFoldInspector(), false);
  assert.deepEqual(h0.events, [
    'captureScroll',
    ['restoreContinuity', 'conv:main', 'Unsent posture draft'],
    ['ensureMain', true]
  ]);

  // 2. Section 1 (Agents): cover -> dual_unfolded captures scroll, restores continuity, and opens preserved session row.
  const h1 = makeHarness(1);
  h1.setCover();
  h1.ws.updateBreakpoint();
  h1.setUnfolded();
  h1.ws.updateBreakpoint();
  assert.equal(h1.ws.wide(), true);
  assert.deepEqual(h1.events, [
    'captureScroll',
    ['restoreContinuity', 'sess:beta', 'Unsent posture draft'],
    ['openRow', 'sess:beta']
  ]);

  // 3. When a route is already mounted (!stackEmpty), unfold restores continuity without pushing a duplicate route.
  const hMounted = makeHarness(0);
  hMounted.setStackEmpty(false);
  hMounted.setCover();
  hMounted.ws.updateBreakpoint();
  hMounted.setUnfolded();
  hMounted.ws.updateBreakpoint();
  assert.deepEqual(hMounted.events, [
    'captureScroll',
    ['restoreContinuity', 'conv:main', 'Unsent posture draft']
  ]);

  // 4. P0 #1: Optional host hooks (as in wave114 mocks omitting posture callbacks) never throw on clearContinuity or unfold.
  const minimalWs = new ShellWorkstation({
    model: () => ({ section: 0, profile: { id: 'hub-1', manager: 'assistant' }, demo: false, connected: true, selected: { key: () => 'k' }, sessions: [], continuationWorkbenchTab: 0, continuationInspectorOpen: false, scope: () => 'hub-1:assistant' }),
    detailModel: () => ({ selected: { key: () => 'k' }, draft: 'hi' }),
    ui: () => ({ getWindowWidthBreakpoint: () => WidthBreakpoint.WIDTH_MD, px2vp: (v) => v }),
    environment: { windowWidthPx: 0, windowHeightPx: 0, creaseTopPx: 0, creaseHeightPx: 0, keyboardHeightPx: 0, safeTopPx: 0, fontScale: 1, isFoldable: true, foldStatus: 1, foldDisplayMode: 1, nativeHoverAvailable: false, syncPosture() {} },
    floatWindow: { reconcilePrimaryOwner() {} },
    desktopStatusBar: {},
    phoneWidth: () => 707.2,
    phoneHeight: () => 773.1,
    narrowFullscreen: () => false,
    clearPhoneHeaderHeight() {},
    clearNarrowFullscreen() {},
    sidebarMounted: () => true,
    shownName: () => '',
    openPersona() {},
    stackEmpty: () => true,
    screenRow: () => undefined,
    relayRows: () => [],
    openPickedChat() {},
    openRow() {},
    keyName: () => '',
    textInputFocused: () => false,
    listActive: () => false,
    paletteOpen: () => false,
    toggleShortcutHud() {},
    openQuickPalette() {},
    search() {},
    startFromPlace() {},
    openXiaoYiQuick() {},
    dismissTopOverlay: () => false
  });
  minimalWs.clearContinuity();
  minimalWs.updateBreakpoint();
});

test('PR-K1 target literal component IDs have zero duplicates, wide pairing keeps pair.scan & PR-B hardening, and Health/SessionReview/Integrations invariants hold', () => {
  const indexSrc = readEts('pages/Index.ets');
  const pairFormSrc = readEts('components/PhonePairingForm.ets');
  const healthSrc = readEts('components/HealthWorkspacePage.ets');
  const reviewMenuSrc = readEts('components/SessionReviewMenu.ets');
  const integrationsSrc = readEts('components/IntegrationsV2Page.ets');

  assert.ok(indexSrc.trimEnd().split('\n').length < 4000, 'Index.ets must stay < 4,000 lines');
  assert.doesNotMatch(indexSrc, /@Builder pairingForm\(/, 'duplicate wide pairingForm builder must stay removed');
  assert.match(indexSrc, /PhonePairingForm\(\{\s*wide:\s*!this\.compactPairing\(\)/);
  assert.match(pairFormSrc, /@Param wide: boolean = false;/);
  assert.match(pairFormSrc, /this\.actionRow\(tr\('scan_qr'\), \$r\('sys\.symbol\.qrcode'\), 'pair\.scan', \(\) => this\.onSystemScan\(\)\)/);
  assert.match(pairFormSrc, /if \(!this\.wide\) \{\s*this\.method\(\)/);
  assert.match(pairFormSrc, /if \(!this\.wide && !this\.password\) \{ this\.accessSection\(\) \}/);
  assert.equal(routeState.isCompactPairingSheet('connect', false), true);
  assert.equal(routeState.isCompactPairingSheet('connect', true), false);
  assert.equal(routeState.usesCustomSheetHeader('connect', false), true);
  assert.equal(routeState.usesCustomSheetHeader('connect', true), true);

  // P1 #5: HealthWorkspacePage passes live Binding<HealthMemoryFile> to memoryDeleteButton (never pass-by-value).
  assert.match(healthSrc, /@Builder private memoryDeleteButton\(binding: Binding<HealthMemoryFile>\)/);
  assert.match(healthSrc, /this\.confirmDeleteMemory\(binding\.value\)/);
  assert.equal((healthSrc.match(/this\.memoryDeleteButton\(binding\)/g) || []).length, 2);
  assert.doesNotMatch(healthSrc, /this\.memoryDeleteButton\(binding\.value\)/);

  // P2 #7: SessionReviewMenu renders flat items and eligible review actions directly without MenuItemGroup when grouped === false.
  assert.match(reviewMenuSrc, /@BuilderParam flatItems: \(\) => void = this\.emptyFlatItems;/);
  assert.match(reviewMenuSrc, /\} else \{\s*this\.flatItems\(\)\s*\}/);
  assert.match(reviewMenuSrc, /flatItems: \(\): void => this\.renderFlatItems\(\)/);
  assert.doesNotMatch(reviewMenuSrc, /if \(this\.reviewMenu\.eligible\(this\.model\)\) \{\s*MenuItemGroup\(\)/);
  assert.equal((reviewMenuSrc.match(/MenuItemGroup\(/g) || []).length, 1, 'MenuItemGroup should only appear inside the grouped branch');

  // P2 #8: IntegrationsV2Page clears inactive catalog on mode switches and gates retry button on active mode.
  assert.match(integrationsSrc, /if \(useCaps\) \{\s*this\.catalog = undefined;\s*\} else \{\s*this\.capabilityCatalog = undefined;\s*\}/);
  assert.match(integrationsSrc, /\.enabled\(!\(this\.usingCapabilities \? this\.capabilityCatalog : this\.catalog\)\)/);

  const dupCounts = JSON.parse(execFileSync('python3', ['-IB', '-c', `
import json, sys
from pathlib import Path
sys.path.insert(0, '.')
from shell_boundaries import ROOT, ETS, native, runtime_inventory
root = ROOT / ETS
owners = {}
for path in sorted(root.rglob('*')):
    if path.suffix in ('.ets', '.ts'):
        rel = path.relative_to(root).as_posix()
        src = native.Source(path.read_text(encoding='utf-8'), path.suffix.lstrip('.'))
        ids, _ = runtime_inventory(src)
        for label in ids.elements():
            owners.setdefault(label, []).append(rel)
print(json.dumps({k: v for k, v in sorted(owners.items())}))
`], { cwd: new URL('../scripts/', import.meta.url), encoding: 'utf8' }));

  const mustBeUnique = [
    'shell.split.detail_empty',
    'agent.workspace',
    'agent.workspace.locked',
    'agent.worktree',
    'agent.worktree.locked',
    'pair.address',
    'pair.code',
    'pair.verify',
    'pair.command',
    'chat.actions.session_review',
    'chat.actions.session_review_with',
    'health.memory.delete',
    'chat.attach',
    'integrations.v2.detail.refresh',
    'integrations.v2.retry',
    'chat.edgeScrub.preview',
    'chat.edgeScrub.preview.compact',
    'meetings.booking.error',
    'meetings.booking.section',
    'meetings.join.active_card'
  ];
  for (const id of mustBeUnique) {
    assert.equal((dupCounts[id] || []).length, 1, `expected exactly 1 literal .id('${id}'), got ${JSON.stringify(dupCounts[id])}`);
  }
});
