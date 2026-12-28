import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  ARTIFACT_BYTES_MAX_ITEMS,
  ARTIFACT_BYTES_MAX_TOTAL,
  ARTIFACT_JUMP_TOP_OFFSET_VP,
  ARTIFACT_MAX_IMAGE_PIXELS,
  ARTIFACT_THUMBS_MAX_ITEMS,
  buildArtifactCacheKey,
  buildArtifactRowKey,
  buildFactsOwnerKey,
  buildKbDetailShareMarkdown,
  buildKbShareReviewDraft,
  buildMeetingStateScopeKey,
  buildRecordingScopeKey,
  buildRowBindingScope,
  buildRuleFieldKey,
  buildTagOptionLabels,
  buildTopicRowKey,
  bumpRuleFieldRevisionMap,
  canMutateBookingActionFlag,
  canMutateProviderRulesFlag,
  computeArtifactDecodeTargetSize,
  computeArtifactJumpTargetY,
  computeFittedTags,
  computeKindsLayoutMode,
  computeKindSymbolPointSize,
  computeNextArtifactsRev,
  computeUpcomingReconcilePlan,
  computeVisibleKnowledgeKinds,
  computeVisibleProjectSections,
  filterDemoRecordingEntries,
  filterVisibleLocalRecordings,
  findMeetingRuleKeywords,
  findMeetingRuleOn,
  findMinutesRefByNumber,
  findRecordingArtifactByNumber,
  formatClockTimeHHMM,
  formatLocalDateTime,
  formatMeetingDisplayTitle,
  formatMinutesFactsLine,
  formatProjectBadgeSummary,
  formatRecordingClock,
  getRuleFieldRevision,
  hasAnyMinutesContentFlag,
  hasStructuredMinutesCards,
  hasVisibleKBRecordingMeta,
  isFactsTextChanged,
  isProjectListMode,
  isRecordingTrimmedMeta,
  isRepairPasscodeEditorBound,
  isRuleTitleEditorOpenInMap,
  KB_KINDS,
  KB_PROJECT_SECTIONS,
  kbInboxTierLabelKey,
  kbInboxTierTone,
  KIND_SYMBOLS,
  KindSymbolMetrics,
  knowledgeKindIconToken,
  knowledgeKindLabelKey,
  knowledgeSectionLabelKey,
  localizedRuleKindKey,
  meetingSourceBadgeKey,
  planArtifactBytesInsert,
  planArtifactThumbInsert,
  removeCacheOrderKey,
  resolveActiveRecordingId,
  resolveBookingNextEventId,
  resolveCitationBadgeKind,
  resolveCitationBadgeRawUrl,
  resolveCitationBadgeTitleSource,
  resolveEditSaveKey,
  resolveKbSourceItemId,
  resolveRoomRole,
  resolveSelectedTagByIndex,
  sanitizeSafeHttpUrl,
  shouldClearRepairPasscodeTarget,
  shouldSeparateTagLine,
  toggleExpandedArtifactExcerptList,
  toggleStringSelection,
  upcomingActionNeedsBookingsReconcile,
  upcomingActionNeedsRulesReconcile,
  validateQuickMeetingSubmit,
  withRuleTitleEditorOpen
} from '../entry/src/main/ets/core/KnowledgeWorkspaceHelpers.ts';

function stripComments(src) {
  return src
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
}

function findUnusedNamedImports(src) {
  let bodyStart = 0;
  const imports = [];
  const re = /^import\s+(?:type\s+)?\{([^}]+)\}\s+from\s+['"][^'"]+['"];/gm;
  let match;
  while ((match = re.exec(src)) !== null) {
    if (match.index + match[0].length > bodyStart) {
      bodyStart = match.index + match[0].length;
    }
    for (const raw of match[1].split(',')) {
      const cleaned = raw.trim().replace(/^type\s+/, '');
      if (!cleaned) continue;
      const parts = cleaned.split(/\s+as\s+/);
      imports.push((parts[1] || parts[0]).trim());
    }
  }
  const body = src.slice(bodyStart);
  return imports.filter((name) => !new RegExp(`\\b${name}\\b`).test(body));
}

test('static hygiene: KnowledgeWorkspaceHelpers.ts is 100% pure TS with zero unused imports', () => {
  const helperSrc = readFileSync(new URL('../entry/src/main/ets/core/KnowledgeWorkspaceHelpers.ts', import.meta.url), 'utf8');
  const code = stripComments(helperSrc);
  assert.doesNotMatch(code, /@kit\./);
  assert.doesNotMatch(code, /@ohos\./);
  assert.doesNotMatch(code, /\bArkUI\b/);
  assert.doesNotMatch(code, /:\s*(any|unknown)\b/);
  assert.doesNotMatch(code, /\bas\s+(any|unknown)\b/);
  assert.deepEqual(findUnusedNamedImports(helperSrc), []);

  // No runtime imports in KnowledgeWorkspaceHelpers.ts (type-only imports keep direct Node testing hook-free).
  const runtimeImports = [...code.matchAll(/^import\s+(?!type\b)/gm)];
  assert.equal(runtimeImports.length, 0);

  const pageSrc = readFileSync(new URL('../entry/src/main/ets/components/KnowledgeWorkspacePage.ets', import.meta.url), 'utf8');
  assert.deepEqual(findUnusedNamedImports(pageSrc), []);
  assert.match(pageSrc, /from '\.\.\/core\/KnowledgeWorkspaceHelpers'/);
});

test('knowledge kinds, symbol metrics, layout mode, and fitted tags', () => {
  assert.deepEqual(KB_KINDS, ['projects', 'topics', 'chats', 'people', 'docs', 'meetings', 'events']);
  assert.deepEqual(KB_PROJECT_SECTIONS, ['focus', 'active', 'done', 'ignored']);
  assert.equal(KIND_SYMBOLS.get('people') instanceof KindSymbolMetrics, true);
  assert.deepEqual(computeVisibleKnowledgeKinds(false), KB_KINDS);
  assert.deepEqual(computeVisibleKnowledgeKinds(true), [...KB_KINDS, 'recordings']);
  assert.equal(knowledgeKindLabelKey('people'), 'kb_people');
  assert.equal(knowledgeKindLabelKey('events'), 'kb_events');
  assert.equal(knowledgeKindLabelKey('projects'), 'knowledge_kind_projects');
  assert.equal(knowledgeKindIconToken('projects'), 'projects');
  assert.equal(knowledgeKindIconToken('chats'), 'chats');
  assert.equal(knowledgeKindIconToken('people'), 'people');
  assert.equal(knowledgeKindIconToken('meetings'), 'meetings');
  assert.equal(knowledgeKindIconToken('events'), 'events');
  assert.equal(knowledgeKindIconToken('recordings'), 'recordings');
  assert.equal(knowledgeKindIconToken('topics'), 'topics');
  assert.equal(knowledgeKindIconToken('docs'), 'doc');

  assert.equal(computeKindSymbolPointSize(1.5, 1.2), 13 * 1.2);
  const widths = new Map([['projects', 30], ['topics', 30]]);
  assert.equal(computeKindsLayoutMode(400, ['projects', 'topics'], widths, 13), 0);
  assert.equal(computeKindsLayoutMode(120, ['projects', 'topics'], widths, 13), 1);
  assert.equal(computeKindsLayoutMode(100, ['projects', 'topics'], widths, 13), 2);
  assert.equal(computeKindsLayoutMode(50, ['projects', 'topics'], widths, 13), 3);

  const measure = (label, _pts, bold) => label.length * 10 + (bold ? 2 : 0);
  assert.deepEqual(computeFittedTags(220, 'P1', 'Long', '90%', ['alpha', 'beta', 'gamma'], measure), ['alpha']);
  assert.deepEqual(computeFittedTags(400, 'P0', '', '', ['a', 'b', 'c'], measure), ['a', 'b']);
  assert.deepEqual(computeFittedTags(10, 'P0', 'Long', '', ['a'], measure), []);
  assert.equal(formatProjectBadgeSummary('Long', '90%'), 'Long · 90%');
  assert.equal(formatProjectBadgeSummary('', '90%'), '90%');
  assert.equal(formatProjectBadgeSummary('Long', ''), 'Long');
  assert.equal(shouldSeparateTagLine(200, 1.0, 1.4), true);
  assert.equal(shouldSeparateTagLine(0, 1.0, 1.4), false);
  assert.equal(shouldSeparateTagLine(300, 1.0, 1.4), false);
});

test('project sections, local/demo recording filters, and tag helpers', () => {
  assert.equal(knowledgeSectionLabelKey('focus', true), 'knowledge_focus');
  assert.equal(knowledgeSectionLabelKey('active', true), 'knowledge_other_active');
  assert.equal(knowledgeSectionLabelKey('active', false), 'knowledge_status_active');
  assert.equal(knowledgeSectionLabelKey('ignored', false), 'knowledge_not_project');
  assert.equal(knowledgeSectionLabelKey('done', false), 'knowledge_status_done');
  assert.deepEqual(computeVisibleProjectSections((s) => (s === 'focus' || s === 'done' ? 2 : 0)), ['focus', 'done']);
  assert.equal(isProjectListMode('projects', '  '), true);
  assert.equal(isProjectListMode('projects', 'abc'), false);
  assert.equal(isProjectListMode('docs', ''), false);

  const localEntries = [
    { uploadState: 'stored', title: 'Stored', startedAt: '2026-01-01', transcript: 'a' },
    { uploadState: 'pending', title: 'Weekly Sync', startedAt: '2026-01-02', transcript: 'roadmaps' },
    { uploadState: 'failed', title: 'Design Review', startedAt: '2026-01-03', transcript: 'icons' }
  ];
  assert.equal(filterVisibleLocalRecordings(localEntries, '').length, 2);
  assert.deepEqual(filterVisibleLocalRecordings(localEntries, 'ROAD').map((e) => e.title), ['Weekly Sync']);

  const demoEntries = [
    { path: 'recordings', title: 'Demo Call', detail: 'Budget discussion' },
    { path: 'docs', title: 'Demo Doc', detail: 'Budget' },
    { path: 'recordings', title: 'Standup', detail: 'Daily check-in' }
  ];
  assert.deepEqual(filterDemoRecordingEntries(demoEntries, 'budget').map((e) => e.title), ['Demo Call']);
  assert.equal(filterDemoRecordingEntries(demoEntries, '').length, 2);

  assert.deepEqual(buildTagOptionLabels(['ops', 'ai'], 'All'), ['All', '#ops', '#ai']);
  assert.equal(resolveSelectedTagByIndex(['ops', 'ai'], 0), '');
  assert.equal(resolveSelectedTagByIndex(['ops', 'ai'], 2), 'ai');
  assert.equal(resolveSelectedTagByIndex(['ops', 'ai'], 9), '');
});

test('clocks, dates, safe URLs, scope/facts keys, and selection toggles', () => {
  assert.equal(formatRecordingClock(0), '0:00');
  assert.equal(formatRecordingClock(125.9), '2:05');
  assert.equal(formatRecordingClock(-5), '0:00');
  assert.equal(formatRecordingClock(Number.NaN), '0:00');

  const sample = new Date(2026, 4, 10, 9, 5, 0).getTime();
  assert.equal(formatClockTimeHHMM(sample), '09:05');
  assert.match(formatLocalDateTime('2026-05-10T09:05:00Z'), /\d{2}:\d{2}$/);
  assert.equal(formatLocalDateTime('not-a-date'), '');

  assert.equal(sanitizeSafeHttpUrl('  https://example.com/a '), 'https://example.com/a');
  assert.equal(sanitizeSafeHttpUrl('http://example.com'), 'http://example.com');
  assert.equal(sanitizeSafeHttpUrl('javascript:alert(1)'), '');
  assert.equal(sanitizeSafeHttpUrl('ftp://example.com'), '');

  assert.equal(resolveEditSaveKey('unknown'), 'result_unknown');
  assert.equal(resolveEditSaveKey('sending'), 'sending');
  assert.equal(resolveEditSaveKey('pending'), 'pending');
  assert.equal(resolveEditSaveKey('idle'), 'save');

  assert.equal(isFactsTextChanged(' a ', 'a'), false);
  assert.equal(isFactsTextChanged('a', 'b'), true);
  assert.equal(buildFactsOwnerKey('hub', 2, 'k1'), '["hub",2,"k1"]');
  assert.equal(buildRowBindingScope('s', 'p', 'm', ''), '["s","p","m","list"]');
  assert.equal(buildRowBindingScope('s', 'p', 'm', 'r1'), '["s","p","m","r1"]');
  assert.equal(buildRecordingScopeKey('s', 3, 'm'), '["s",3,"m"]');
  assert.deepEqual(toggleStringSelection(['a', 'b'], 'c'), ['a', 'b', 'c']);
  assert.deepEqual(toggleStringSelection(['a', 'b'], 'a'), ['b']);
});

test('meetings room role, rule maps, repair passcode targeting, mutation guards, and quick-submit validation', () => {
  assert.equal(resolveRoomRole('note', true, '', 'participant'), 'off');
  assert.equal(resolveRoomRole('meeting', false, '', 'participant'), 'off');
  assert.equal(resolveRoomRole('meeting', true, 'off', 'participant'), 'off');
  assert.equal(resolveRoomRole('meeting', true, '', 'participant'), 'participant');
  assert.equal(resolveRoomRole('meeting', true, 'on', 'observer'), 'listener');
  assert.equal(resolveRoomRole('meeting', true, 'on', 'participant'), 'participant');

  assert.equal(buildMeetingStateScopeKey(false, false, 1, 'hub'), '');
  assert.equal(buildMeetingStateScopeKey(true, true, 1, 'hub'), '');
  assert.equal(buildMeetingStateScopeKey(true, false, 4, 'hub'), '4|hub');

  assert.equal(meetingSourceBadgeKey('chat'), 'meetings_source_chat');
  assert.equal(meetingSourceBadgeKey('rule'), 'meetings_source_rule');
  assert.equal(meetingSourceBadgeKey('owner'), 'meetings_source_owner');
  assert.equal(localizedRuleKindKey('organizer'), 'meetings_rule_organizer');
  assert.equal(localizedRuleKindKey('title'), 'meetings_rule_title');
  assert.equal(localizedRuleKindKey('accepted'), 'meetings_rule_accepted');
  assert.equal(localizedRuleKindKey('other'), 'meetings_source_rule');
  assert.equal(formatMeetingDisplayTitle('Title', 'Disp', 'Zoom'), 'Title');
  assert.equal(formatMeetingDisplayTitle('', 'Disp', 'Zoom'), 'Disp');
  assert.equal(formatMeetingDisplayTitle('', '', 'Zoom'), 'Zoom');

  assert.equal(buildRuleFieldKey('zoom', 'title'), 'zoom:title');
  assert.equal(getRuleFieldRevision({}, 'zoom', 'title'), 0);
  const bump1 = bumpRuleFieldRevisionMap({ 'lark:exclude': 2 }, 'zoom', 'title');
  assert.equal(bump1.value, 1);
  assert.deepEqual(bump1.next, { 'lark:exclude': 2, 'zoom:title': 1 });
  const bump2 = bumpRuleFieldRevisionMap(bump1.next, 'zoom', 'title');
  assert.equal(bump2.value, 2);

  const editors0 = {};
  assert.equal(isRuleTitleEditorOpenInMap(editors0, 'zoom'), false);
  const editors1 = withRuleTitleEditorOpen(editors0, 'zoom', true);
  assert.equal(isRuleTitleEditorOpenInMap(editors1, 'zoom'), true);
  const editors2 = withRuleTitleEditorOpen(editors1, 'zoom', false);
  assert.equal(isRuleTitleEditorOpenInMap(editors2, 'zoom'), false);

  const ruleSet = {
    provider: 'zoom',
    rules: [
      { kind: 'organizer', on: true, keywords: [] },
      { kind: 'title', on: false, keywords: ['sync', 'standup'] }
    ],
    excludeKeywords: [],
    skipPrivate: false,
    skipUnanswered: false
  };
  assert.equal(findMeetingRuleOn(ruleSet, 'organizer'), true);
  assert.equal(findMeetingRuleOn(ruleSet, 'title'), false);
  assert.equal(findMeetingRuleOn(ruleSet, 'missing'), false);
  assert.deepEqual(findMeetingRuleKeywords(ruleSet, 'title'), ['sync', 'standup']);
  assert.deepEqual(findMeetingRuleKeywords(ruleSet, 'missing'), []);

  const booking = {
    id: 'b1',
    provider: 'zoom',
    repeat: 'series',
    source: 'owner',
    passcodeUnreadable: true,
    next: { eventId: 'ev1' }
  };
  assert.equal(resolveBookingNextEventId(booking), 'ev1');
  assert.equal(resolveBookingNextEventId({ ...booking, next: null }), '');
  assert.equal(isRepairPasscodeEditorBound('b1', 'zoom', 'series', 'ev1', booking), true);
  assert.equal(isRepairPasscodeEditorBound('b1', 'zoom', 'once', 'ev1', booking), false);
  assert.equal(shouldClearRepairPasscodeTarget([booking], 'b1', 'zoom', 'series', 'ev1'), false);
  assert.equal(shouldClearRepairPasscodeTarget([booking], 'b1', 'zoom', 'series', 'ev2'), true);
  assert.equal(shouldClearRepairPasscodeTarget([{ ...booking, source: 'rule' }], 'b1', 'zoom', 'series', 'ev1'), true);
  assert.equal(shouldClearRepairPasscodeTarget([{ ...booking, passcodeUnreadable: false }], 'b1', 'zoom', 'series', 'ev1'), true);
  assert.equal(shouldClearRepairPasscodeTarget([], 'b1', 'zoom', 'series', 'ev1'), true);

  const baseGuard = {
    canMutateBookings: true,
    bookingsSnapshotCurrent: true,
    upcomingSnapshotCurrent: true,
    loading: false,
    isRuleBooking: false,
    requireUpcoming: true,
    ruleBookingsCurrent: true,
    rulesHiddenByError: false,
    rulesSupported: true,
    rulesBaselineCurrent: true,
    rulesReconcileRequired: false,
    rulesSavingProvider: ''
  };
  assert.equal(canMutateBookingActionFlag(baseGuard), true);
  assert.equal(canMutateBookingActionFlag({ ...baseGuard, upcomingSnapshotCurrent: false }), false);
  assert.equal(canMutateBookingActionFlag({ ...baseGuard, isRuleBooking: true, rulesSavingProvider: 'zoom' }), false);
  assert.equal(canMutateBookingActionFlag({ ...baseGuard, isRuleBooking: true, rulesSupported: false, rulesBaselineCurrent: false }), true);
  assert.equal(canMutateProviderRulesFlag(true, true, false), true);
  assert.equal(canMutateProviderRulesFlag(true, true, true), false);

  assert.deepEqual(validateQuickMeetingSubmit('join', '  ', '', '', false), {
    errorKey: 'meetings_validation_link_required',
    link: '',
    normalizedStart: ''
  });
  assert.deepEqual(validateQuickMeetingSubmit('join', ' 12345 ', '', '', false), {
    errorKey: '',
    link: '12345',
    normalizedStart: ''
  });
  assert.deepEqual(validateQuickMeetingSubmit('book', '12345', '  ', '', false), {
    errorKey: 'meetings_validation_start_required',
    link: '12345',
    normalizedStart: ''
  });
  assert.deepEqual(validateQuickMeetingSubmit('book', '12345', 'bad', '', false), {
    errorKey: 'meetings_err_invalid_request',
    link: '12345',
    normalizedStart: ''
  });
  assert.deepEqual(validateQuickMeetingSubmit('book', '12345', '2026-12-28T10:00', '2026-12-28T10:00Z', true), {
    errorKey: '',
    link: '12345',
    normalizedStart: '2026-12-28T10:00Z'
  });

  assert.equal(upcomingActionNeedsRulesReconcile('rule', true), true);
  assert.equal(upcomingActionNeedsRulesReconcile('owner', true), false);
  assert.equal(upcomingActionNeedsBookingsReconcile(true, false, true, 'rule', false), true);
  assert.equal(upcomingActionNeedsBookingsReconcile(true, false, true, 'owner', false), false);
  assert.deepEqual(computeUpcomingReconcilePlan(true, false, false, '', false, false), {
    refreshRules: true,
    refreshBookings: false
  });
  assert.deepEqual(computeUpcomingReconcilePlan(false, false, false, '', false, false), {
    refreshRules: false,
    refreshBookings: true
  });
});

test('KB review share draft and chat inbox tier helpers', () => {
  assert.equal(resolveKbSourceItemId(' /a/b.md ', 'docs', '1'), '/a/b.md');
  assert.equal(resolveKbSourceItemId('', 'docs', '1'), 'docs:1');
  assert.equal(resolveKbSourceItemId('', 'docs', ''), '');

  assert.equal(buildKbDetailShareMarkdown({
    selectedPath: 'recordings',
    minutesMarkdown: ' # Min ',
    detailMarkdown: 'doc',
    summary: 'sum',
    selectedDetail: 'sel',
    pointTexts: []
  }), '# Min');
  assert.equal(buildKbDetailShareMarkdown({
    selectedPath: 'recordings',
    minutesMarkdown: '',
    detailMarkdown: 'doc',
    summary: ' sum ',
    selectedDetail: 'sel',
    pointTexts: []
  }), 'sum');
  assert.equal(buildKbDetailShareMarkdown({
    selectedPath: 'topics',
    minutesMarkdown: '',
    detailMarkdown: '',
    summary: '',
    selectedDetail: '',
    pointTexts: ['First point', '', 'Second point']
  }), '- First point\n- Second point');

  assert.deepEqual(buildKbShareReviewDraft('', ' Meta ', 'Fallback', '# Body', 'docs:1', 'snap-2'), {
    title: 'Meta',
    markdown: '# Body',
    source_item_id: 'docs:1',
    supersedes_snapshot_id: 'snap-2'
  });
  assert.deepEqual(buildKbShareReviewDraft('', '', 'Fallback', '# Body', '', undefined), {
    title: 'Fallback',
    markdown: '# Body',
    source_item_id: undefined,
    supersedes_snapshot_id: undefined
  });

  assert.equal(kbInboxTierTone('action', false), 'needs');
  assert.equal(kbInboxTierTone('action', true), 'neutral');
  assert.equal(kbInboxTierTone('working', false), 'working');
  assert.equal(kbInboxTierTone('fyi', false), 'neutral');
  assert.equal(kbInboxTierLabelKey('action'), 'needs_you');
  assert.equal(kbInboxTierLabelKey('working'), 'flow_inbox_progress');
  assert.equal(kbInboxTierLabelKey('fyi'), 'flow_inbox_fyi');
  assert.equal(kbInboxTierLabelKey('other'), 'flow_inbox_collapsed');
});

test('minutes status, citations, artifact keys, LRU cache plans, decode sizing, and jump offset', () => {
  assert.equal(hasAnyMinutesContentFlag('', false, 0, 0), false);
  assert.equal(hasAnyMinutesContentFlag('', true, 0, 0), true);
  assert.equal(hasAnyMinutesContentFlag('', false, 1, 0), true);
  assert.equal(isRecordingTrimmedMeta('', '', '2026-01-01'), true);
  assert.equal(isRecordingTrimmedMeta('', '', ''), false);
  assert.equal(resolveActiveRecordingId('recordings', 'r1', 'docs', 'd1'), 'r1');
  assert.equal(resolveActiveRecordingId('docs', 'd1', 'recordings', 'r2'), 'r2');
  assert.equal(resolveActiveRecordingId('docs', 'd1', 'docs', 'd1'), '');
  assert.equal(computeNextArtifactsRev(undefined, 3), 3);
  assert.equal(computeNextArtifactsRev(5, 3), 5);
  assert.equal(computeNextArtifactsRev(5, 8), 8);
  assert.equal(computeNextArtifactsRev(5, -1), 5);
  assert.equal(computeNextArtifactsRev(5, Number.NaN), 5);

  assert.equal(hasVisibleKBRecordingMeta(undefined), false);
  assert.equal(hasVisibleKBRecordingMeta({ isMeeting: true, isTrimmed: false, duration: 0 }), false);
  assert.equal(hasVisibleKBRecordingMeta({ isMeeting: true, isTrimmed: false, duration: 12 }), true);

  const parsed = {
    overview: undefined,
    points: [],
    decisions: [],
    open: [],
    references: [{ n: 2, kind: 'image', title: 'Board', url: 'https://example.com/2', at: 1, cited: true, hasImage: true }],
    when: 'Today',
    where: 'Room A',
    attendees: ['Alice', 'Bob'],
    materialsTruncated: false
  };
  assert.equal(hasStructuredMinutesCards(parsed), false);
  assert.equal(hasStructuredMinutesCards({ ...parsed, points: [{}] }), true);
  assert.equal(formatMinutesFactsLine(parsed), 'Today · Room A · Alice · Bob');
  assert.equal(findMinutesRefByNumber(parsed, 2)?.title, 'Board');
  assert.equal(findMinutesRefByNumber(parsed, 9), undefined);

  const artifact = {
    n: 2,
    id: 'a2',
    kind: 'doc',
    source: 'magic_share',
    at: 12.34,
    sharer: 'Alice',
    title: 'Spec',
    url: 'https://example.com/doc',
    content: '012345678901234567890123_MIDDLE_abcdefghijklmnopqrstuvwx',
    caption: 'cap',
    note: 'note',
    unreadableReason: '',
    hasImage: false,
    cited: true
  };
  assert.equal(findRecordingArtifactByNumber([artifact], 2)?.id, 'a2');
  assert.deepEqual(resolveCitationBadgeTitleSource(2, artifact, parsed.references[0]), {
    n: 2,
    title: 'Spec',
    url: 'https://example.com/doc',
    found: true
  });
  assert.deepEqual(resolveCitationBadgeTitleSource(2, undefined, parsed.references[0]), {
    n: 2,
    title: 'Board',
    url: 'https://example.com/2',
    found: true
  });
  assert.deepEqual(resolveCitationBadgeTitleSource(7, undefined, undefined), {
    n: 7,
    title: undefined,
    url: undefined,
    found: false
  });
  assert.equal(resolveCitationBadgeKind(artifact, parsed.references[0]), 'doc');
  assert.equal(resolveCitationBadgeKind(undefined, parsed.references[0]), 'image');
  assert.equal(resolveCitationBadgeKind(undefined, undefined), 'doc');
  assert.equal(resolveCitationBadgeRawUrl(artifact, parsed.references[0]), 'https://example.com/doc');
  assert.equal(resolveCitationBadgeRawUrl(undefined, parsed.references[0]), 'https://example.com/2');

  const rowKey = buildArtifactRowKey(artifact);
  assert.equal(rowKey.startsWith('2|a2|doc|magic_share|123|Alice|Spec|https://example.com/doc|cap|note||1|0|56:'), true);
  assert.equal(buildTopicRowKey(1, 2, {
    title: 'Scope',
    icon: 'doc',
    bullets: [{ text: 'Line one', strong: ['Line'], artifact: 2, decision: false }]
  }), 't:1:2:Scope:1:2:1:Line one');

  assert.equal(buildArtifactCacheKey(' Rec-1 ', 3), 'rec-1:3');
  assert.deepEqual(removeCacheOrderKey(['a', 'b', 'c'], 'b'), ['a', 'c']);

  assert.equal(ARTIFACT_BYTES_MAX_ITEMS, 24);
  assert.equal(ARTIFACT_BYTES_MAX_TOTAL, 24 * 1024 * 1024);
  assert.equal(ARTIFACT_THUMBS_MAX_ITEMS, 24);
  assert.equal(ARTIFACT_MAX_IMAGE_PIXELS, 40000000);
  assert.equal(ARTIFACT_JUMP_TOP_OFFSET_VP, 80);

  const sizes = new Map([['k1', 60], ['k2', 60]]);
  const bytePlan = planArtifactBytesInsert(['k1', 'k2'], sizes, 120, 'k3', 50, 2, 200);
  assert.deepEqual(bytePlan, { nextOrder: ['k2', 'k3'], nextTotal: 110, evicted: ['k1'] });
  const byteReplaceKeep = planArtifactBytesInsert(['k1', 'k2'], sizes, 120, 'k1', 40, 2, 100);
  assert.deepEqual(byteReplaceKeep, { nextOrder: ['k2', 'k1'], nextTotal: 100, evicted: [] });
  const byteReplaceEvict = planArtifactBytesInsert(['k1', 'k2'], sizes, 120, 'k1', 40, 2, 99);
  assert.deepEqual(byteReplaceEvict, { nextOrder: ['k1'], nextTotal: 40, evicted: ['k2'] });

  const thumbPlan = planArtifactThumbInsert(['t1', 't2'], 't3', false, 2);
  assert.deepEqual(thumbPlan, { nextOrder: ['t2', 't3'], evicted: ['t1'] });
  const thumbRefresh = planArtifactThumbInsert(['t1', 't2'], 't1', true, 2);
  assert.deepEqual(thumbRefresh, { nextOrder: ['t2', 't1'], evicted: [] });

  assert.equal(computeArtifactDecodeTargetSize(0, 100, 256), undefined);
  assert.equal(computeArtifactDecodeTargetSize(10000, 5000, 256), undefined);
  assert.deepEqual(computeArtifactDecodeTargetSize(1024, 512, 256), { width: 256, height: 128 });
  assert.deepEqual(computeArtifactDecodeTargetSize(100, 50, 256), { width: 100, height: 50 });

  assert.deepEqual(toggleExpandedArtifactExcerptList([1, 2], 3), [1, 2, 3]);
  assert.deepEqual(toggleExpandedArtifactExcerptList([1, 2], 1), [2]);

  assert.equal(computeArtifactJumpTargetY(100, 500, 200, 0, 800, (px) => px / 2), undefined);
  assert.equal(computeArtifactJumpTargetY(100, 500, 200, 40, 800, (px) => px / 2), 170);
  assert.equal(computeArtifactJumpTargetY(10, 100, 200, 40, 800, (px) => px / 2), 0);
});
