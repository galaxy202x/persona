import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const AgentCardPayload = await import('../entry/src/main/ets/core/AgentCardPayload.ts');

const pagePath = new URL('../entry/src/main/ets/pages/AgentCardPage.ets', import.meta.url);

function createDeferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function loadAgentCardHarnesses(opts = {}) {
  const {
    throwUIContext = false,
    storage = null,
    onResolveDecision = () => Promise.resolve(),
    onToggleWatch = () => Promise.resolve({ status: 'paused', title: 'Watch A' })
  } = opts;
  const hostContext = 'hostContext' in opts
    ? opts.hostContext
    : { applicationInfo: { name: 'com.example.persona' }, startAbility: () => Promise.resolve() };
  const source = readFileSync(pagePath, 'utf8');
  const viewStart = source.indexOf('@ComponentV2\nexport struct AgentCardView {');
  const firstHelper = source.indexOf('  private riskBadgeText():', viewStart);
  assert.ok(viewStart > 0 && firstHelper > viewStart, 'AgentCardView lifecycle section must exist');

  const viewBody = source
    .slice(source.indexOf('{', viewStart) + 1, firstHelper)
    .replace(/@Require\s+@Param\s+/g, '')
    .replace(/@Param\s+/g, '')
    .replace(/@Local\s+/g, '')
    .replace(/@Monitor\([^\n]*\)\s*/g, '');

  const pageStart = source.indexOf('struct AgentCardPage {');
  const pageBuild = source.indexOf('  build() {', pageStart);
  assert.ok(pageStart > 0 && pageBuild > pageStart, 'AgentCardPage lifecycle section must exist');
  const pageBody = source
    .slice(source.indexOf('{', pageStart) + 1, pageBuild)
    .replace(/@Local\s+/g, '');

  const hubCloses = [];
  const stringsBound = [];
  let currentHost = hostContext;
  let shouldThrowUIContext = throwUIContext;

  class MockHeadlessHubService {
    constructor(host) {
      this.host = host;
    }
    resolveDecision(...args) {
      return onResolveDecision(...args);
    }
    toggleWatch(...args) {
      return onToggleWatch(...args);
    }
    async close() {
      hubCloses.push(this.host);
    }
  }

  const XiaoYiRuntimeContext = {
    formatError(err) {
      return err && err.message ? err.message : 'failed';
    }
  };
  const Strings = {
    bind(rm) {
      stringsBound.push(rm);
    }
  };
  const Wire = {
    parse(raw) {
      return JSON.parse(raw);
    }
  };
  const tr = (k) => k;
  const nativeEnvironment = { isCompactSlab: false, fontScale: 1 };

  const wrappedView = `class AgentCardViewHarness {
  ${viewBody}
  constructor(card) {
    this.card = card;
  }
  getUIContext() {
    if (getThrowUIContext()) throw new Error('ui_context_detached');
    return {
      getHostContext() {
        return getHost();
      }
    };
  }
}`;

  const wrappedPage = `class AgentCardPageHarness {
  ${pageBody}
  getUIContext() {
    if (getThrowUIContext()) throw new Error('ui_context_detached');
    return {
      getHostContext() {
        return getHost();
      },
      getSharedLocalStorage() {
        return storage;
      }
    };
  }
}`;

  const payloadKeys = Object.keys(AgentCardPayload);
  const payloadVals = payloadKeys.map((k) => AgentCardPayload[k]);

  const [AgentCardViewHarness, AgentCardPageHarness] = new Function(
    'HeadlessHubService',
    'XiaoYiRuntimeContext',
    'Strings',
    'Wire',
    'tr',
    'nativeEnvironment',
    'storage',
    'getHost',
    'getThrowUIContext',
    ...payloadKeys,
    stripTypeScriptTypes(wrappedView + '\n' + wrappedPage, { mode: 'transform' }) +
      '\nreturn [AgentCardViewHarness, AgentCardPageHarness];'
  )(
    MockHeadlessHubService,
    XiaoYiRuntimeContext,
    Strings,
    Wire,
    tr,
    nativeEnvironment,
    storage,
    () => currentHost,
    () => shouldThrowUIContext,
    ...payloadVals
  );

  return {
    AgentCardViewHarness,
    AgentCardPageHarness,
    hubCloses,
    stringsBound,
    setHost(next) {
      currentHost = next;
    },
    setThrowUIContext(val) {
      shouldThrowUIContext = val;
    }
  };
}

function makeApprovalCard(id) {
  return AgentCardPayload.parseAgentCardPayload({
    variant: 'approval',
    title: `Approval ${id}`,
    body: `Approve ${id}`,
    decisionId: id,
    decisionKind: 'permission',
    canApproveInline: true,
    profileId: 'hub-1',
    managerId: 'mgr-1'
  });
}

function makeQuestionCard(id) {
  return AgentCardPayload.parseAgentCardPayload({
    variant: 'question',
    title: `Question ${id}`,
    body: `Pick ${id}`,
    decisionId: id,
    questionKey: `q_${id}`,
    options: [
      { id: 'opt_a', label: 'Yes' },
      { id: 'opt_b', label: 'No' }
    ],
    profileId: 'hub-1',
    managerId: 'mgr-1'
  });
}

function makeWatchCard(id, status = 'watching') {
  return AgentCardPayload.parseAgentCardPayload({
    variant: 'watch',
    title: `Watch ${id}`,
    watchId: id,
    watchName: `Watch ${id}`,
    watchStatus: status,
    profileId: 'hub-1',
    managerId: 'mgr-1'
  });
}

test('AgentCardView fences async resolveDecision, toggleWatch, and openInPersona completions after unmount', async () => {
  const approvalGate = createDeferred();
  const questionGate = createDeferred();
  const watchGate = createDeferred();
  const openGate = createDeferred();

  const { AgentCardViewHarness, hubCloses } = loadAgentCardHarnesses({
    hostContext: {
      applicationInfo: { name: 'com.example.persona' },
      startAbility: () => openGate.promise
    },
    onResolveDecision: (decisionId) => (decisionId === 'dec-a' ? approvalGate.promise : questionGate.promise),
    onToggleWatch: () => watchGate.promise
  });

  // 1. Approval unmounts mid-flight
  const approvalView = new AgentCardViewHarness(makeApprovalCard('dec-a'));
  assert.equal(typeof approvalView.aboutToDisappear, 'function', 'AgentCardView must implement aboutToDisappear()');
  approvalView.aboutToAppear();
  approvalView.confirmStep = 'confirming';
  const approving = approvalView.submitInlineApproval();
  assert.equal(approvalView.confirmStep, 'submitting');
  approvalView.aboutToDisappear();
  approvalGate.resolve();
  await approving;
  assert.equal(approvalView.confirmStep, 'submitting', 'post-unmount resolveDecision must not mutate confirmStep');
  assert.equal(approvalView.feedbackMessage, '', 'post-unmount resolveDecision must not set feedbackMessage');

  // 2. Question unmounts mid-flight
  const questionView = new AgentCardViewHarness(makeQuestionCard('q-a'));
  questionView.aboutToAppear();
  questionView.selectedOption = questionView.card.questionOptions[0];
  questionView.questionStep = 'confirming';
  const answering = questionView.submitQuestionChoice();
  questionView.aboutToDisappear();
  questionGate.reject(new Error('late_network_error'));
  await answering;
  assert.equal(questionView.questionStep, 'submitting', 'post-unmount question rejection must not mutate questionStep');
  assert.equal(questionView.feedbackMessage, '', 'post-unmount question rejection must not set feedbackMessage');

  // 3. Watch toggle unmounts mid-flight
  const watchView = new AgentCardViewHarness(makeWatchCard('w-a', 'watching'));
  watchView.aboutToAppear();
  watchView.watchState = { step: 'confirming', status: 'watching', pendingAction: 'pause' };
  const toggling = watchView.submitWatchToggle();
  watchView.aboutToDisappear();
  watchGate.resolve({ status: 'paused', title: 'Watch w-a' });
  await toggling;
  assert.equal(watchView.watchState.step, 'submitting', 'post-unmount toggleWatch must not mutate watchState');
  assert.equal(watchView.feedbackMessage, '', 'post-unmount toggleWatch must not set feedbackMessage');

  // 4. openInPersona rejection after unmount
  const openView = new AgentCardViewHarness(makeApprovalCard('dec-open'));
  openView.aboutToAppear();
  openView.openInPersona();
  openView.aboutToDisappear();
  openGate.reject(new Error('start_failed'));
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(openView.feedbackMessage, '', 'post-unmount openInPersona rejection must not set feedbackMessage');

  assert.equal(hubCloses.length, 3, 'all three HeadlessHubService instances must still close on unmount');
});

test('AgentCardView resets state on @Param card change and fences stale in-flight completions from prior card', async () => {
  const source = readFileSync(pagePath, 'utf8');
  assert.match(source, /@Monitor\(\s*'card'\s*\)/, 'AgentCardView must monitor @Param card changes');

  const gateA = createDeferred();
  const { AgentCardViewHarness } = loadAgentCardHarnesses({
    onResolveDecision: () => gateA.promise
  });

  const view = new AgentCardViewHarness(makeApprovalCard('dec-1'));
  view.aboutToAppear();
  assert.equal(typeof view.onCardChanged, 'function', 'AgentCardView must define onCardChanged monitor method');

  // Start approval for dec-1, then switch @Param card to dec-2 before dec-1 finishes.
  view.confirmStep = 'confirming';
  const inflight = view.submitInlineApproval();
  assert.equal(view.confirmStep, 'submitting');

  view.card = makeApprovalCard('dec-2');
  view.onCardChanged();
  assert.equal(view.confirmStep, 'idle', 'switching card must reset confirmStep for the new decision');
  assert.equal(view.feedbackMessage, '', 'switching card must clear stale feedbackMessage');

  // Stale dec-1 resolution must NOT mark dec-2 approved or show dec-1 feedback.
  gateA.resolve();
  await inflight;
  assert.equal(view.confirmStep, 'idle', 'stale completion from dec-1 must not mark dec-2 approved');
  assert.equal(view.feedbackMessage, '', 'stale completion from dec-1 must not write feedback onto dec-2');

  // Switch from answered question card to a new question card.
  view.card = makeQuestionCard('q-1');
  view.onCardChanged();
  view.selectedOption = view.card.questionOptions[0];
  view.questionStep = 'answered';
  view.feedbackMessage = 'xy2_card_question_answered';

  view.card = makeQuestionCard('q-2');
  view.onCardChanged();
  assert.equal(view.questionStep, 'idle', 'switching question card must reset questionStep');
  assert.equal(view.selectedOption, undefined, 'switching question card must clear selectedOption');
  assert.equal(view.feedbackMessage, '', 'switching question card must clear feedbackMessage');

  // Switch watch card from watching to a paused watch.
  view.card = makeWatchCard('w-1', 'watching');
  view.onCardChanged();
  assert.equal(view.watchState.status, 'watching');

  view.card = makeWatchCard('w-2', 'paused');
  view.onCardChanged();
  assert.equal(view.watchState.status, 'paused', 'switching watch card must sync watchState immediately');
  assert.equal(view.watchState.step, 'idle');
});

test('AgentCardView transitions out of confirming to failed when host context is missing or getUIContext throws', async () => {
  const { AgentCardViewHarness, setHost, setThrowUIContext } = loadAgentCardHarnesses({
    hostContext: undefined
  });

  const approvalView = new AgentCardViewHarness(makeApprovalCard('dec-no-host'));
  approvalView.aboutToAppear();
  approvalView.confirmStep = 'confirming';
  await approvalView.submitInlineApproval();
  assert.equal(approvalView.confirmStep, 'failed', 'missing host context must transition confirmStep from confirming to failed');
  assert.equal(approvalView.feedbackMessage, 'xiaoyi_failed');

  const questionView = new AgentCardViewHarness(makeQuestionCard('q-no-host'));
  questionView.aboutToAppear();
  questionView.selectedOption = questionView.card.questionOptions[0];
  questionView.questionStep = 'confirming';
  await questionView.submitQuestionChoice();
  assert.equal(questionView.questionStep, 'failed', 'missing host context must transition questionStep from confirming to failed');
  assert.equal(questionView.feedbackMessage, 'xiaoyi_failed');

  const watchView = new AgentCardViewHarness(makeWatchCard('w-no-host', 'watching'));
  watchView.aboutToAppear();
  watchView.watchState = { step: 'confirming', status: 'watching', pendingAction: 'pause' };
  await watchView.submitWatchToggle();
  assert.equal(watchView.watchState.step, 'failed', 'missing host context must transition watchState from confirming to failed');
  assert.equal(watchView.feedbackMessage, 'xiaoyi_failed');

  // Detached getUIContext() throwing must not crash openInPersona or submission paths.
  setHost({ applicationInfo: { name: 'com.example.persona' } });
  setThrowUIContext(true);
  assert.doesNotThrow(() => approvalView.openInPersona());
  approvalView.confirmStep = 'confirming';
  await approvalView.submitInlineApproval();
  assert.equal(approvalView.confirmStep, 'failed');
});

test('AgentCardPage.aboutToAppear binds extension Strings and guards detached getUIContext()', () => {
  const mockRm = { id: 'card-rm' };
  const fakeStorage = new Map([
    ['agentCardParamsJson', JSON.stringify({ variant: 'approval', title: 'Stored Card', decisionId: 'd-9' })]
  ]);
  const { AgentCardPageHarness, stringsBound, setThrowUIContext } = loadAgentCardHarnesses({
    hostContext: { resourceManager: mockRm },
    storage: fakeStorage
  });

  const page = new AgentCardPageHarness();
  page.aboutToAppear();
  assert.deepEqual(stringsBound, [mockRm], 'AgentCardPage.aboutToAppear must bind Strings to host resourceManager');
  assert.equal(page.card.title, 'Stored Card');

  setThrowUIContext(true);
  const detachedPage = new AgentCardPageHarness();
  assert.doesNotThrow(() => detachedPage.aboutToAppear(), 'AgentCardPage.aboutToAppear must guard getUIContext() failures');
});
