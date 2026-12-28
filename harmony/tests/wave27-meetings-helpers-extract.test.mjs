import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import {
  addBoundedRefutedJoinId,
  applyBookingToEventsList,
  applyJoinStateToBookingsList,
  applyJoinStateToEventsList,
  applySkipResultToBookingsList,
  buildEventsByOccurrenceIndex,
  canReleaseUncertainJoinOnExplicitRefresh,
  canRepairBookingPasscodeInMap,
  computeEvictionKeysForMapLimit,
  computeNextUpcomingCursorDecision,
  computeProviderDiff,
  findAffirmativeBookingMatchInMap,
  findProviderStatusInList,
  hasAffirmativeOccurrenceJoinInMaps,
  hasCompetingBookingForActiveJoin,
  hasTerminalEventForTargetKey,
  isInvalidSkipBookingAck,
  isLiveRequestedBookingJoinInMap,
  isPendingBookingReconcileConfirmed,
  isProviderCalendarReadyInList,
  isRefutedJoinIdInMap,
  isUpcomingWindowCoveringOccurrence,
  MEETINGS_MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE,
  MEETINGS_MAX_TRACKED_OCCURRENCES,
  MEETINGS_MAX_UPCOMING_EVENTS_PER_PAGE,
  MEETINGS_MAX_UPCOMING_PAGES,
  MEETINGS_RETAINED_GRANT_LINK_TTL_MS,
  needsSkipSeriesTargetedRevisit,
  normalizedOccurrenceKey,
  promoteJoinedBookingsForActiveJoin,
  promoteJoinedEventsForTargetKey,
  removeRefutedJoinId,
  resolveOccurrenceDisplayMetaFromMaps,
  resolveOriginTargetForRecoveredJoin,
  resolvePendingJoinReconcile,
  resolveValidatedJoinUpdate,
  sanitizeProvidersForNewerGrants,
  upsertBookingInList
} from '../entry/src/main/ets/core/MeetingsBookingHelpers.ts';

const harmonyRoot = resolve(import.meta.dirname, '..');
const helpersPath = resolve(harmonyRoot, 'entry/src/main/ets/core/MeetingsBookingHelpers.ts');
const modelPath = resolve(harmonyRoot, 'entry/src/main/ets/models/MeetingsBookingModel.ets');

function makeEvent(overrides = {}) {
  return {
    provider: 'feishu',
    eventId: 'ev-1',
    title: 'Weekly sync',
    start: '2026-12-20T09:00:00Z',
    end: '2026-12-20T10:00:00Z',
    meetingDisplay: '123 456 789',
    isOrganizer: false,
    organizerName: 'Alice',
    inProgress: false,
    isPrivate: false,
    repeating: true,
    bookingId: '',
    bookingRepeat: '',
    overlaps: [],
    overlapFirst: false,
    joinState: '',
    ...overrides
  };
}

function makeBooking(overrides = {}) {
  return {
    id: 'bk-1',
    provider: 'feishu',
    repeat: 'series',
    source: 'owner',
    rule: '',
    title: 'Weekly sync',
    isPrivate: false,
    meetingDisplay: '123 456 789',
    createdAt: '2026-12-18T00:00:00Z',
    next: {
      eventId: 'ev-1',
      start: '2026-12-20T09:00:00Z',
      end: '2026-12-20T10:00:00Z',
      joinId: '',
      joinState: ''
    },
    overlaps: [],
    overlapFirst: false,
    passcodeUnreadable: false,
    ...overrides
  };
}

function makeJoin(overrides = {}) {
  return {
    provider: 'feishu',
    joinId: 'j-1',
    state: 'waiting',
    recordingId: '',
    reason: '',
    message: '',
    giveUpAt: '2026-12-20T09:30:00Z',
    retryable: false,
    action: 'none',
    ...overrides
  };
}

function extractImportedBindings(src) {
  const bindings = [];
  const importRegex = /import\s+(type\s+)?\{([^}]+)\}\s+from\s+'[^']+'/g;
  let match;
  while ((match = importRegex.exec(src)) !== null) {
    const rawList = match[2].split(',');
    for (const entry of rawList) {
      const cleaned = entry.replace(/\btype\s+/, '').trim();
      if (!cleaned) continue;
      const parts = cleaned.split(/\s+as\s+/);
      bindings.push((parts[1] || parts[0]).trim());
    }
  }
  return bindings;
}

function stripComments(src) {
  return src.replace(/\/\*[\s\S]*?\*\//g, '').replace(/\/\/[^\n]*/g, '');
}

test('static cleanliness: MeetingsBookingHelpers has zero @kit/ArkUI/any/unknown/spread/unused imports', () => {
  const helpersSrc = readFileSync(helpersPath, 'utf8');
  const helpersCode = stripComments(helpersSrc);
  assert.doesNotMatch(helpersCode, /@kit\./);
  assert.doesNotMatch(helpersCode, /@ohos\./);
  assert.doesNotMatch(helpersCode, /\b(?:ArkUI|ObservedV2|Trace|ComponentV2|Local|Param)\b/);
  assert.doesNotMatch(helpersCode, /:\s*(?:any|unknown)\b/);
  assert.doesNotMatch(helpersCode, /\bas\s+(?:any|unknown)\b/);
  assert.doesNotMatch(helpersCode, /\{\s*\.\.\./);

  const helpersWithoutImports = helpersCode.replace(/import\s+(?:type\s+)?\{[^}]+\}\s+from\s+'[^']+';/g, '');
  for (const name of extractImportedBindings(helpersCode)) {
    const re = new RegExp(`\\b${name}\\b`);
    assert.match(helpersWithoutImports, re, `unused import in MeetingsBookingHelpers.ts: ${name}`);
  }

  const modelSrc = readFileSync(modelPath, 'utf8');
  const modelCode = stripComments(modelSrc);
  const modelWithoutImports = modelCode.replace(/import\s+(?:type\s+)?\{[^}]+\}\s+from\s+'[^']+';/g, '');
  for (const name of extractImportedBindings(modelCode)) {
    const re = new RegExp(`\\b${name}\\b`);
    assert.match(modelWithoutImports, re, `unused import in MeetingsBookingModel.ets: ${name}`);
  }

  // Exact single-setter ratchet and reduced monolith budget (5473 -> 4755 lines)
  assert.equal((modelSrc.match(/this\.lastJoinTarget\s*=/g) || []).length, 1);
  const modelLines = modelSrc.split('\n').length;
  assert.ok(modelLines < 4900, `expected MeetingsBookingModel.ets < 4900 lines, got ${modelLines}`);
  assert.equal(MEETINGS_MAX_UPCOMING_PAGES, 8);
  assert.equal(MEETINGS_MAX_UPCOMING_EVENTS_PER_PAGE, 300);
  assert.equal(MEETINGS_MAX_TRACKED_OCCURRENCES, 500);
  assert.equal(MEETINGS_MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE, 16);
  assert.equal(MEETINGS_RETAINED_GRANT_LINK_TTL_MS, 15 * 60 * 1000);
});

test('occurrence keys, display meta, LRU eviction, and bounded refuted join IDs', () => {
  assert.equal(normalizedOccurrenceKey(' feishu ', ' ev:1 '), 'feishu:ev%3A1');
  assert.equal(normalizedOccurrenceKey('', 'ev-1'), '');
  assert.equal(normalizedOccurrenceKey('feishu', '  '), '');

  const ev = makeEvent({ title: 'Design Review', isPrivate: false });
  const privEv = makeEvent({ eventId: 'ev-priv', title: 'Secret', isPrivate: true });
  const bk = makeBooking({ next: { eventId: 'ev-bk', start: '', end: '', joinId: '', joinState: '' }, title: 'Booked Title' });
  const evMap = buildEventsByOccurrenceIndex([ev, privEv]);
  const bkMap = new Map([[normalizedOccurrenceKey('feishu', 'ev-bk'), [bk]]]);

  assert.deepEqual(resolveOccurrenceDisplayMetaFromMaps('feishu', 'ev-1', evMap, bkMap), {
    label: 'Design Review',
    isPrivate: false
  });
  assert.deepEqual(resolveOccurrenceDisplayMetaFromMaps('feishu', 'ev-priv', evMap, bkMap), {
    label: '',
    isPrivate: true
  });
  assert.deepEqual(resolveOccurrenceDisplayMetaFromMaps('feishu', 'ev-bk', evMap, bkMap), {
    label: 'Booked Title',
    isPrivate: false
  });
  assert.deepEqual(resolveOccurrenceDisplayMetaFromMaps('', 'ev-1', evMap, bkMap), {
    label: '',
    isPrivate: false
  });

  // Protected keys survive map-limit eviction in insertion order
  assert.deepEqual(computeEvictionKeysForMapLimit(['a', 'b', 'c'], 3, new Set(['a'])), []);
  assert.deepEqual(computeEvictionKeysForMapLimit(['a', 'b', 'c', 'd', 'e'], 3, new Set(['a', 'c'])), ['b', 'd']);

  // Bounded refuted ID set evicts oldest beyond maxPerOccurrence and deduplicates on re-add
  assert.equal(addBoundedRefutedJoinId(undefined, '   '), null);
  let set = new Set();
  for (let i = 1; i <= 18; i += 1) {
    set = addBoundedRefutedJoinId(set, `j-${i}`);
  }
  assert.equal(set.size, MEETINGS_MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE);
  assert.equal(set.has('j-1'), false);
  assert.equal(set.has('j-2'), false);
  assert.equal(set.has('j-18'), true);
  set = addBoundedRefutedJoinId(set, 'j-3');
  assert.equal([...set][set.size - 1], 'j-3');

  assert.deepEqual(removeRefutedJoinId(undefined, 'j-3'), { changed: false, next: null });
  assert.deepEqual(removeRefutedJoinId(new Set(['j-3']), 'j-missing'), { changed: false, next: null });
  assert.deepEqual(removeRefutedJoinId(new Set(['j-3']), 'j-3'), { changed: true, next: null });
  const removed = removeRefutedJoinId(new Set(['j-3', 'j-4']), 'j-3');
  assert.equal(removed.changed, true);
  assert.deepEqual([...removed.next], ['j-4']);

  const refutedMap = new Map([[normalizedOccurrenceKey('feishu', 'ev-1'), new Set(['j-refuted'])]]);
  assert.equal(isRefutedJoinIdInMap(refutedMap, 'feishu', 'ev-1', ' j-refuted '), true);
  assert.equal(isRefutedJoinIdInMap(refutedMap, 'feishu', 'ev-1', 'j-live'), false);
  assert.equal(
    isLiveRequestedBookingJoinInMap(refutedMap, 'feishu', 'ev-1', { eventId: 'ev-1', start: '', end: '', joinId: 'j-refuted', joinState: '' }),
    false
  );
  assert.equal(
    isLiveRequestedBookingJoinInMap(refutedMap, 'feishu', 'ev-1', { eventId: 'ev-1', start: '', end: '', joinId: 'j-live', joinState: '' }),
    true
  );
});

test('affirmative booking/occurrence join lookup', () => {
  const key = normalizedOccurrenceKey('feishu', 'ev-1');
  const bkRequested = makeBooking({
    id: 'bk-req',
    next: { eventId: 'ev-1', start: '', end: '', joinId: 'j-req', joinState: '' }
  });
  const bkWaiting = makeBooking({
    id: 'bk-wait',
    next: { eventId: 'ev-1', start: '', end: '', joinId: 'j-wait', joinState: 'waiting' }
  });
  const bkOther = makeBooking({
    id: 'bk-other',
    next: { eventId: 'ev-1', start: '', end: '', joinId: 'j-other', joinState: 'joined' }
  });
  const refuted = new Map([[key, new Set(['j-req'])]]);
  const bkMapReqOnly = new Map([[key, [bkRequested]]]);

  assert.equal(findAffirmativeBookingMatchInMap('feishu', 'ev-1', bkMapReqOnly, refuted, '', false), null);
  assert.deepEqual(
    findAffirmativeBookingMatchInMap('feishu', 'ev-1', bkMapReqOnly, new Map(), '', false),
    { joinId: 'j-req', confirmed: false }
  );
  assert.equal(findAffirmativeBookingMatchInMap('feishu', 'ev-1', bkMapReqOnly, new Map(), '', true), null);

  const bkMapMixed = new Map([[key, [bkWaiting, bkOther]]]);
  assert.deepEqual(
    findAffirmativeBookingMatchInMap('feishu', 'ev-1', bkMapMixed, new Map(), 'j-wait', true),
    { joinId: 'j-other', confirmed: true }
  );

  const evMap = new Map([[key, makeEvent({ joinState: 'waiting' })]]);
  assert.equal(hasAffirmativeOccurrenceJoinInMaps('feishu', 'ev-1', true, false, evMap, new Map(), new Map()), true);
  assert.equal(hasAffirmativeOccurrenceJoinInMaps('feishu', 'ev-1', false, true, new Map(), bkMapReqOnly, refuted), false);
  assert.equal(hasAffirmativeOccurrenceJoinInMaps('feishu', 'ev-1', false, true, new Map(), bkMapReqOnly, new Map()), true);
});

test('immutable booking and occurrence collection update helpers', () => {
  const joinedBk = makeBooking({
    id: 'bk-joined',
    next: { eventId: 'ev-1', start: 's', end: 'e', joinId: 'j-1', joinState: 'joined' }
  });
  const waitingBk = makeBooking({
    id: 'bk-wait',
    next: { eventId: 'ev-1', start: 's', end: 'e', joinId: 'j-2', joinState: 'waiting' }
  });
  // Never regress joined -> waiting
  const noRegress = applyJoinStateToBookingsList(
    [joinedBk],
    { provider: 'feishu', eventId: 'ev-1', input: '' },
    'j-1',
    'waiting'
  );
  assert.equal(noRegress, null);

  const cleared = applyJoinStateToBookingsList([waitingBk], null, 'j-2', '');
  assert.ok(cleared);
  assert.equal(cleared[0].next.joinId, '');
  assert.equal(cleared[0].next.joinState, '');

  const promotedBk = promoteJoinedBookingsForActiveJoin([waitingBk], 'feishu', 'j-2');
  assert.ok(promotedBk);
  assert.equal(promotedBk[0].next.joinState, 'joined');

  const key = normalizedOccurrenceKey('feishu', 'ev-1');
  const refuted = new Map([[key, new Set(['j-2'])]]);
  assert.equal(hasCompetingBookingForActiveJoin([waitingBk], key, 'j-1', new Map()), true);
  assert.equal(hasCompetingBookingForActiveJoin([waitingBk], key, 'j-1', refuted), false);

  const evWait = makeEvent({ joinState: 'waiting' });
  const evFailed = makeEvent({ eventId: 'ev-2', joinState: 'failed' });
  assert.equal(hasTerminalEventForTargetKey([evWait, evFailed], normalizedOccurrenceKey('feishu', 'ev-2')), true);
  assert.equal(hasTerminalEventForTargetKey([evWait], key), false);

  const evJoined = promoteJoinedEventsForTargetKey([evWait], key);
  assert.ok(evJoined);
  assert.equal(evJoined[0].joinState, 'joined');

  const evPatched = applyJoinStateToEventsList([evWait], { provider: 'feishu', eventId: 'ev-1', input: '' }, 'cancelled');
  assert.ok(evPatched);
  assert.equal(evPatched[0].joinState, 'cancelled');

  const evBooked = applyBookingToEventsList([evWait], 'feishu', 'ev-1', 'bk-9', 'series');
  assert.ok(evBooked);
  assert.equal(evBooked[0].bookingId, 'bk-9');
  assert.equal(evBooked[0].bookingRepeat, 'series');

  // Upsert replaces matching ID or appends new ID
  const replaced = upsertBookingInList([joinedBk], makeBooking({ id: 'bk-joined', title: 'Updated' }));
  assert.equal(replaced.length, 1);
  assert.equal(replaced[0].title, 'Updated');
  assert.equal(upsertBookingInList([joinedBk], waitingBk).length, 2);

  // One-off rule skip with null next removes booking; series skip updates in place
  const ruleDone = makeBooking({ id: 'bk-rule', source: 'rule', repeat: 'once', next: null });
  const skipRemoved = applySkipResultToBookingsList([ruleDone, joinedBk], 'bk-rule', ruleDone);
  assert.ok(skipRemoved);
  assert.deepEqual(skipRemoved.map((b) => b.id), ['bk-joined']);
  const seriesSkipped = makeBooking({ id: 'bk-joined', next: { eventId: 'ev-2', start: '', end: '', joinId: '', joinState: '' } });
  const skipUpdated = applySkipResultToBookingsList([joinedBk], 'bk-joined', seriesSkipped);
  assert.ok(skipUpdated);
  assert.equal(skipUpdated[0].next.eventId, 'ev-2');
});

test('provider status, grant sanitization, diffing, cursor pagination, and window coverage', () => {
  const providers = [
    { provider: 'feishu', calendar: 'ready', grantPending: false, grantLink: '' },
    { provider: 'zoom', calendar: 'needs_grant', grantPending: true, grantLink: 'https://old.example/grant' }
  ];
  assert.equal(findProviderStatusInList(providers, ' feishu ')?.calendar, 'ready');
  assert.equal(findProviderStatusInList(providers, 'missing'), null);
  assert.equal(isProviderCalendarReadyInList(providers, 'feishu'), true);
  assert.equal(isProviderCalendarReadyInList(providers, 'zoom'), false);

  const retained = new Map([
    ['zoom', { link: 'https://new.example/grant', obtainedAtMs: 10, postRefreshValidated: false, postVersion: 5 }]
  ]);
  assert.equal(sanitizeProvidersForNewerGrants(providers, retained, 4)[1].grantLink, '');
  assert.equal(sanitizeProvidersForNewerGrants(providers, retained, 5)[1].grantLink, 'https://old.example/grant');

  assert.deepEqual(computeProviderDiff(providers, providers, true), { becameReady: false, providersChanged: false });
  assert.deepEqual(computeProviderDiff(providers, providers, false), { becameReady: false, providersChanged: true });
  const zoomReady = [
    providers[0],
    { provider: 'zoom', calendar: 'ready', grantPending: false, grantLink: '' }
  ];
  assert.deepEqual(computeProviderDiff(providers, zoomReady, true), { becameReady: true, providersChanged: true });

  // Under-300 page cursor pagination
  const shortUp = { providers, events: [makeEvent()], until: '2026-12-31T00:00:00Z' };
  assert.deepEqual(computeNextUpcomingCursorDecision(shortUp, '', true, 1), {
    nextUntil: '2026-12-31T00:00:00Z',
    truncated: false
  });
  assert.deepEqual(computeNextUpcomingCursorDecision(shortUp, '2026-12-31T00:00:00Z', false, 2), {
    nextUntil: '',
    truncated: false
  });

  // Saturated page (>= 300) paginates from maxStart when there is a span before horizon
  const saturatedEvents = Array.from({ length: 300 }, (_, i) =>
    makeEvent({ eventId: `ev-${i}`, start: i === 299 ? '2026-12-25T09:00:00Z' : '2026-12-20T09:00:00Z' })
  );
  const satUp = { providers, events: saturatedEvents, until: '2026-12-31T00:00:00Z' };
  assert.deepEqual(computeNextUpcomingCursorDecision(satUp, '', true, 1), {
    nextUntil: '2026-12-25T09:00:00Z',
    truncated: false
  });
  const flatSatUp = {
    providers,
    events: Array.from({ length: 300 }, (_, i) => makeEvent({ eventId: `ev-${i}`, start: '2026-12-20T09:00:00Z' })),
    until: '2026-12-31T00:00:00Z'
  };
  assert.deepEqual(computeNextUpcomingCursorDecision(flatSatUp, '', true, 1), {
    nextUntil: '',
    truncated: true
  });

  // Window coverage checks
  assert.equal(isUpcomingWindowCoveringOccurrence(shortUp, 'feishu', 'ev-1', '', '', '', null), true);
  assert.equal(isUpcomingWindowCoveringOccurrence(shortUp, 'zoom', 'ev-x', '2026-12-21T09:00:00Z', '2026-12-21T10:00:00Z', '', null), false);
  assert.equal(
    isUpcomingWindowCoveringOccurrence(shortUp, 'feishu', 'ev-x', '2026-12-21T09:00:00Z', '2026-12-21T10:00:00Z', '', Date.parse('2026-12-21T11:00:00Z')),
    false
  );
  assert.equal(
    isUpcomingWindowCoveringOccurrence(shortUp, 'feishu', 'ev-x', '', '', '2026-12-21T09:00:00Z', Date.parse('2026-12-21T09:00:00Z')),
    true
  );
  assert.equal(isUpcomingWindowCoveringOccurrence(satUp, 'feishu', 'ev-missing', '2026-12-21T09:00:00Z', '2026-12-21T10:00:00Z', '', null), false);
});

test('join update merging, recovery target resolution, reconciliation, passcode repair, and skip ACK checks', () => {
  const prevJoined = makeJoin({ state: 'joined', recordingId: 'rec-1', reason: 'old', message: 'old-msg' });
  const nextJoined = makeJoin({ state: 'joined', recordingId: '', reason: 'new', message: 'new-msg', retryable: true, action: 'passcode' });
  assert.deepEqual(resolveValidatedJoinUpdate(nextJoined, prevJoined), {
    provider: 'feishu',
    joinId: 'j-1',
    state: 'joined',
    recordingId: 'rec-1',
    reason: 'new',
    message: 'new-msg',
    giveUpAt: '2026-12-20T09:30:00Z',
    retryable: false,
    action: 'none'
  });

  assert.equal(canReleaseUncertainJoinOnExplicitRefresh({ provider: 'feishu', eventId: '', start: '', end: '', pageFrom: '' }, false, false), true);
  assert.equal(canReleaseUncertainJoinOnExplicitRefresh({ provider: 'feishu', eventId: 'ev-1', start: '', end: '', pageFrom: '' }, false, false), false);
  assert.equal(canReleaseUncertainJoinOnExplicitRefresh({ provider: 'feishu', eventId: 'ev-1', start: '', end: '', pageFrom: '' }, true, true), false);

  // Tuple-consistent start/end selection & typed privacy merge
  const evMap = new Map([[normalizedOccurrenceKey('feishu', 'ev-1'), makeEvent({ start: '2026-12-20T11:00:00Z', end: '2026-12-20T12:00:00Z' })]]);
  const pageFromMap = new Map([[normalizedOccurrenceKey('feishu', 'ev-1'), '2026-12-20T00:00:00Z']]);
  assert.deepEqual(
    resolveOriginTargetForRecoveredJoin(
      true, 'feishu', 'ev-1', '2026-12-20T09:00:00Z', '', '', 'Sync', false,
      { provider: 'feishu', eventId: 'ev-1', input: '', start: '2026-12-20T10:00:00Z', end: '2026-12-20T10:30:00Z' },
      null, evMap, pageFromMap
    ),
    {
      provider: 'feishu',
      eventId: 'ev-1',
      input: '',
      start: '2026-12-20T10:00:00Z',
      end: '2026-12-20T10:30:00Z',
      pageFrom: '2026-12-20T00:00:00Z',
      displayLabel: 'Sync',
      isPrivate: false
    }
  );
  assert.deepEqual(
    resolveOriginTargetForRecoveredJoin(
      true, 'feishu', '', '', '', '', 'Visible', true,
      { provider: 'feishu', eventId: '', input: '999888777', displayLabel: 'Old', isPrivate: false },
      null, evMap, pageFromMap
    ),
    { provider: 'feishu', eventId: '', input: '999888777', displayLabel: '', isPrivate: true }
  );

  // resolvePendingJoinReconcile priority: joined > waiting > requested (unless terminal)
  const pendingJoin = { provider: 'feishu', eventId: 'ev-1', start: '', end: '', pageFrom: '' };
  assert.equal(resolvePendingJoinReconcile({ ...pendingJoin, eventId: '' }, [], [], new Map()), null);
  assert.deepEqual(
    resolvePendingJoinReconcile(
      pendingJoin,
      [makeEvent({ joinState: 'joined' })],
      [makeBooking({ next: { eventId: 'ev-1', start: '', end: '', joinId: 'j-req', joinState: '' } })],
      new Map()
    ),
    { state: 'joined', provider: 'feishu', eventId: 'ev-1', joinId: 'j-req', joinIdMatchesState: false }
  );
  assert.equal(
    resolvePendingJoinReconcile(
      pendingJoin,
      [makeEvent({ joinState: 'failed' })],
      [makeBooking({ next: { eventId: 'ev-1', start: '', end: '', joinId: 'j-req', joinState: '' } })],
      new Map()
    ),
    null
  );

  // isPendingBookingReconcileConfirmed across ops
  const basePending = {
    op: 'cancel',
    provider: 'feishu',
    bookingId: 'bk-1',
    eventId: 'ev-1',
    repeat: 'series',
    source: 'owner',
    hadLoadedSnapshot: true,
    priorBookingSources: new Map(),
    start: '2026-12-20T09:00:00Z',
    end: '2026-12-20T10:00:00Z',
    pageFrom: '2026-12-20T00:00:00Z'
  };
  assert.equal(isPendingBookingReconcileConfirmed(basePending, [], []), true);
  assert.equal(isPendingBookingReconcileConfirmed(basePending, [], [makeBooking()]), false);
  assert.equal(
    isPendingBookingReconcileConfirmed({ ...basePending, op: 'repair' }, [], [makeBooking({ passcodeUnreadable: false })]),
    true
  );
  assert.equal(
    isPendingBookingReconcileConfirmed(
      { ...basePending, op: 'skip_series' },
      [makeEvent({ bookingId: '' })],
      [makeBooking({ next: { eventId: 'ev-2', start: '', end: '', joinId: '', joinState: '' } })]
    ),
    true
  );
  assert.equal(
    isPendingBookingReconcileConfirmed(
      { ...basePending, op: 'skip_series' },
      [makeEvent({ bookingId: 'other-bk' })],
      [makeBooking({ next: { eventId: 'ev-2', start: '', end: '', joinId: '', joinState: '' } })]
    ),
    false
  );
  assert.equal(
    isPendingBookingReconcileConfirmed(
      { ...basePending, op: 'create' },
      [makeEvent({ bookingId: 'bk-1', bookingRepeat: 'series' })],
      [makeBooking()]
    ),
    true
  );

  // needsSkipSeriesTargetedRevisit returns pageFrom when occurrence is missing outside covered window
  assert.equal(
    needsSkipSeriesTargetedRevisit(
      { ...basePending, op: 'skip_series', start: '2027-01-10T09:00:00Z', end: '2027-01-10T10:00:00Z', pageFrom: '2027-01-10T00:00:00Z' },
      { providers: [{ provider: 'feishu', calendar: 'ready', grantPending: false, grantLink: '' }], events: [], until: '2026-12-31T00:00:00Z' },
      [makeBooking({ next: { eventId: 'ev-2', start: '', end: '', joinId: '', joinState: '' } })]
    ),
    '2027-01-10T00:00:00Z'
  );

  // canRepairBookingPasscodeInMap and isInvalidSkipBookingAck
  const bkRepairMap = new Map([['bk-1', makeBooking({ passcodeUnreadable: true })]]);
  assert.equal(canRepairBookingPasscodeInMap('bk-1', 'feishu', 'series', 'ev-1', bkRepairMap), true);
  assert.equal(canRepairBookingPasscodeInMap('bk-1', 'zoom', 'series', 'ev-1', bkRepairMap), false);
  assert.equal(isInvalidSkipBookingAck(null, 'ev-1', 'owner', 'series'), true);
  assert.equal(isInvalidSkipBookingAck(makeBooking({ next: { eventId: 'ev-1', start: '', end: '', joinId: '', joinState: '' } }), 'ev-1', 'owner', 'series'), true);
  assert.equal(isInvalidSkipBookingAck(makeBooking({ next: { eventId: 'ev-2', start: '', end: '', joinId: '', joinState: '' } }), 'ev-1', 'owner', 'series'), false);
});
