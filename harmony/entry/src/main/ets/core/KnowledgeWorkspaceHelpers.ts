/**
 * Pure domain helpers extracted from `components/KnowledgeWorkspacePage.ets`:
 * - Knowledge kind metadata, symbol metrics, layout mode, tag fitting, and list filtering
 * - Clocks, dates, safe URLs, edit/facts keys, scope keys, and selection toggles
 * - Meeting booking/auto-join rule pure key, state, mutation-guard, and validation helpers
 * - KB detail review-share markdown/draft builders and chat-inbox tier/label helpers
 * - Recording minutes status, citation badge resolution, artifact row/topic/cache keys,
 *   LRU byte/thumb eviction planners, decode sizing, and jump-scroll offset math
 *
 * Zero `@kit.*`, `@ohos.*`, ArkUI, or runtime imports so Node host tests can import directly.
 */

import type { MeetingRuleSetView } from './MeetingsAutoJoinRules.ts';
import type { MeetingBookingView, MeetingBookingRepeatValue } from './MeetingsBooking.ts';
import type {
  KBRecordingMeta,
  MinutesCitationLine,
  MinutesReference,
  MinutesTopic,
  ParsedMinutesCitations,
  RecordingArtifact
} from './RecordingArtifacts.ts';

export const KB_KINDS: readonly string[] = ['projects', 'topics', 'chats', 'people', 'docs', 'meetings', 'events'];
export const KB_PROJECT_SECTIONS: readonly string[] = ['focus', 'active', 'done', 'ignored'];
export const ARTIFACT_BYTES_MAX_ITEMS: number = 24;
export const ARTIFACT_BYTES_MAX_TOTAL: number = 24 * 1024 * 1024;
export const ARTIFACT_THUMBS_MAX_ITEMS: number = 24;
export const ARTIFACT_MAX_IMAGE_PIXELS: number = 40000000;
export const ARTIFACT_JUMP_TOP_OFFSET_VP: number = 80;

// The iPhone's caption symbols have different advances and optical bounds; ArkUI's glyphs use a square em.
// Express their native measurements in em, so the same proportions apply to every width and font setting.
export class KindSymbolMetrics {
  advance: number;
  size: number;
  horizontalScale: number;

  constructor(advance: number, size: number, horizontalScale: number) {
    this.advance = advance;
    this.size = size;
    this.horizontalScale = horizontalScale;
  }
}

export const KIND_SYMBOLS: ReadonlyMap<string, KindSymbolMetrics> = new Map<string, KindSymbolMetrics>([
  ['projects', new KindSymbolMetrics(1.28, 1.20, 1.00)],
  ['topics', new KindSymbolMetrics(1.30, 1.15, 1.22)],
  ['chats', new KindSymbolMetrics(1.70, 1.32, 1.23)],
  ['people', new KindSymbolMetrics(2.14, 1.18, 1.55)],
  ['docs', new KindSymbolMetrics(1.11, 1.15, 0.95)],
  ['meetings', new KindSymbolMetrics(1.46, 1.34, 0.96)],
  ['events', new KindSymbolMetrics(1.26, 1.04, 1.11)],
  ['recordings', new KindSymbolMetrics(1.26, 1.15, 1.00)]
]);

export type KbIconToken = 'projects' | 'chats' | 'people' | 'meetings' | 'events' | 'recordings' | 'topics' | 'doc';
export type KbInboxTierTone = 'needs' | 'working' | 'neutral';
export type RuleFieldName = 'title' | 'exclude';

export interface RuleFieldRevisionBump {
  readonly next: Record<string, number>;
  readonly value: number;
}

export interface BookingActionGuardInput {
  readonly canMutateBookings: boolean;
  readonly bookingsSnapshotCurrent: boolean;
  readonly upcomingSnapshotCurrent: boolean;
  readonly loading: boolean;
  readonly isRuleBooking: boolean;
  readonly requireUpcoming: boolean;
  readonly ruleBookingsCurrent: boolean;
  readonly rulesHiddenByError: boolean;
  readonly rulesSupported: boolean;
  readonly rulesBaselineCurrent: boolean;
  readonly rulesReconcileRequired: boolean;
  readonly rulesSavingProvider: string;
}

export interface QuickMeetingValidationResult {
  readonly errorKey: string;
  readonly link: string;
  readonly normalizedStart: string;
}

export interface UpcomingReconcilePlan {
  readonly refreshRules: boolean;
  readonly refreshBookings: boolean;
}

export interface LocalRecordingFilterEntry {
  readonly uploadState: string;
  readonly title: string;
  readonly startedAt: string;
  readonly transcript: string;
}

export interface DemoRecordingFilterEntry {
  readonly path: string;
  readonly title: string;
  readonly detail: string;
}

export interface KbDetailShareMarkdownInput {
  readonly selectedPath: string;
  readonly minutesMarkdown: string;
  readonly detailMarkdown: string;
  readonly summary: string;
  readonly selectedDetail: string;
  readonly pointTexts: readonly string[];
}

export interface KbShareReviewDraft {
  readonly title: string;
  readonly markdown: string;
  readonly source_item_id: string | undefined;
  readonly supersedes_snapshot_id: string | undefined;
}

export interface CitationBadgeTitleSource {
  readonly n: number;
  readonly title: string | undefined;
  readonly url: string | undefined;
  readonly found: boolean;
}

export interface ArtifactBytesEvictionPlan {
  readonly nextOrder: string[];
  readonly nextTotal: number;
  readonly evicted: string[];
}

export interface ArtifactThumbEvictionPlan {
  readonly nextOrder: string[];
  readonly evicted: string[];
}

export interface ArtifactDecodeSize {
  readonly width: number;
  readonly height: number;
}

export function computeVisibleKnowledgeKinds(canPreviewDemoRecordings: boolean): string[] {
  return canPreviewDemoRecordings ? KB_KINDS.concat(['recordings']) : KB_KINDS.slice();
}

export function knowledgeKindLabelKey(kind: string): string {
  if (kind === 'people') return 'kb_people';
  if (kind === 'events') return 'kb_events';
  return 'knowledge_kind_' + kind;
}

export function knowledgeKindIconToken(kind: string): KbIconToken {
  if (kind === 'projects') return 'projects';
  if (kind === 'chats') return 'chats';
  if (kind === 'people') return 'people';
  if (kind === 'meetings') return 'meetings';
  if (kind === 'events') return 'events';
  if (kind === 'recordings') return 'recordings';
  return kind === 'topics' ? 'topics' : 'doc';
}

export function computeKindSymbolPointSize(fontScale: number, interfaceScale: number): number {
  return 13 * Math.min(fontScale, interfaceScale);
}

export function computeKindsLayoutMode(
  width: number,
  kinds: readonly string[],
  labelWidths: ReadonlyMap<string, number>,
  symbolPointSize: number
): number {
  let labels = 0;
  let symbols = 0;
  for (let i = 0; i < kinds.length; i += 1) {
    const kind = kinds[i];
    labels += labelWidths.get(kind) || 0;
    const metrics = KIND_SYMBOLS.get(kind);
    symbols += symbolPointSize * (metrics ? metrics.advance : 0);
  }
  const count = kinds.length;
  if (labels + symbols + count * 28 + (count - 1) * 8 <= width) return 0;
  if (labels + count * 24 + (count - 1) * 6 <= width) return 1;
  if (labels + count * 16 + (count - 1) * 4 <= width) return 2;
  return 3;
}

export function computeFittedTags(
  badgesWidth: number,
  priority: string,
  durationLabel: string,
  relevanceLabel: string,
  tags: readonly string[],
  measureWidth: (label: string, points: number, bold: boolean) => number
): string[] {
  const pills: string[] = [];
  if (priority) pills.push(priority);
  if (durationLabel) pills.push(durationLabel);
  if (relevanceLabel) pills.push(relevanceLabel);
  let used = 0;
  for (let i = 0; i < pills.length; i += 1) {
    const label = pills[i];
    used += measureWidth(label, 12, label === priority) + 12 + (used ? 6 : 0);
  }
  const fitted: string[] = [];
  const limit = Math.min(2, tags.length);
  for (let i = 0; i < limit; i += 1) {
    const tag = tags[i];
    const width = measureWidth('#' + tag, 12, false) + (used ? 6 : 0);
    if (used + width > badgesWidth) break;
    used += width;
    fitted.push(tag);
  }
  return fitted;
}

export function formatProjectBadgeSummary(durationLabel: string, relevanceLabel: string): string {
  const parts: string[] = [];
  if (durationLabel) parts.push(durationLabel);
  if (relevanceLabel) parts.push(relevanceLabel);
  return parts.join(' · ');
}

export function shouldSeparateTagLine(filterWidth: number, fontScale: number, interfaceScale: number): boolean {
  return filterWidth > 0 && filterWidth < 215 * Math.min(fontScale, interfaceScale);
}

export function knowledgeSectionLabelKey(section: string, hasFocus: boolean): string {
  if (section === 'focus') return 'knowledge_focus';
  if (section === 'active') return hasFocus ? 'knowledge_other_active' : 'knowledge_status_active';
  if (section === 'ignored') return 'knowledge_not_project';
  return 'knowledge_status_done';
}

export function computeVisibleProjectSections(countForSection: (section: string) => number): string[] {
  const visible: string[] = [];
  for (let i = 0; i < KB_PROJECT_SECTIONS.length; i += 1) {
    const section = KB_PROJECT_SECTIONS[i];
    if (countForSection(section) > 0) visible.push(section);
  }
  return visible;
}

export function isProjectListMode(kind: string, query: string): boolean {
  return kind === 'projects' && !query.trim();
}

export function filterVisibleLocalRecordings<T extends LocalRecordingFilterEntry>(
  entries: readonly T[],
  query: string
): T[] {
  const q = query.trim().toLowerCase();
  const out: T[] = [];
  for (let i = 0; i < entries.length; i += 1) {
    const v = entries[i];
    if (v.uploadState === 'stored') continue;
    if (!q || [v.title, v.startedAt, v.transcript].join(' ').toLowerCase().includes(q)) {
      out.push(v);
    }
  }
  return out;
}

export function filterDemoRecordingEntries<T extends DemoRecordingFilterEntry>(
  entries: readonly T[],
  query: string
): T[] {
  const q = query.trim().toLowerCase();
  const out: T[] = [];
  for (let i = 0; i < entries.length; i += 1) {
    const row = entries[i];
    if (row.path !== 'recordings') continue;
    if (!q || [row.title, row.detail].join(' ').toLowerCase().includes(q)) {
      out.push(row);
    }
  }
  return out;
}

export function buildTagOptionLabels(tags: readonly string[], allTagsLabel: string): string[] {
  const options: string[] = [allTagsLabel];
  for (let i = 0; i < tags.length; i += 1) {
    options.push('#' + tags[i]);
  }
  return options;
}

export function resolveSelectedTagByIndex(tags: readonly string[], index: number): string {
  return index === 0 ? '' : (tags[index - 1] || '');
}

export function formatRecordingClock(seconds: number): string {
  const whole = Number.isFinite(seconds) ? Math.max(0, Math.floor(seconds)) : 0;
  return String(Math.floor(whole / 60)) + ':' + String(whole % 60).padStart(2, '0');
}

export function formatClockTimeHHMM(ms: number): string {
  const date = new Date(ms);
  return String(date.getHours()).padStart(2, '0') + ':' + String(date.getMinutes()).padStart(2, '0');
}

export function formatLocalDateTime(raw: string): string {
  const date = new Date(raw);
  return Number.isFinite(date.getTime())
    ? date.toLocaleDateString() + ' ' + String(date.getHours()).padStart(2, '0') + ':' + String(date.getMinutes()).padStart(2, '0')
    : '';
}

export function sanitizeSafeHttpUrl(url: string): string {
  const trimmed = url.trim();
  return /^https?:\/\//i.test(trimmed) ? trimmed : '';
}

export function resolveEditSaveKey(writeState: string): string {
  if (writeState === 'unknown') return 'result_unknown';
  return (writeState === 'sending' || writeState === 'pending') ? writeState : 'save';
}

export function isFactsTextChanged(text: string, baseline: string): boolean {
  return text.trim() !== baseline.trim();
}

export function buildFactsOwnerKey(scope: string, generation: number, selectedKey: string): string {
  return JSON.stringify([scope, generation, selectedKey]);
}

export function buildRowBindingScope(scope: string, profileId: string, manager: string, rowKey: string): string {
  return JSON.stringify([scope, profileId, manager, rowKey || 'list']);
}

export function buildRecordingScopeKey(scope: string, pairingRevision: number, manager: string): string {
  return JSON.stringify([scope, pairingRevision, manager]);
}

export function toggleStringSelection(selected: readonly string[], id: string): string[] {
  if (selected.includes(id)) {
    return selected.filter((value: string) => value !== id);
  }
  return selected.concat([id]);
}

export function resolveRoomRole(
  meetingKind: string,
  canInvite: boolean,
  invitationOverride: string,
  preferredRole: string
): string {
  if (meetingKind !== 'meeting' || !canInvite || invitationOverride === 'off') return 'off';
  if (!invitationOverride) return preferredRole;
  return preferredRole === 'participant' ? 'participant' : 'listener';
}

export function buildMeetingStateScopeKey(
  connected: boolean,
  demo: boolean,
  generation: number,
  scope: string
): string {
  if (!connected || demo) return '';
  return String(generation) + '|' + scope;
}

export function meetingSourceBadgeKey(source: string): string {
  if (source === 'chat') return 'meetings_source_chat';
  if (source === 'rule') return 'meetings_source_rule';
  return 'meetings_source_owner';
}

export function localizedRuleKindKey(kind: string): string {
  if (kind === 'organizer') return 'meetings_rule_organizer';
  if (kind === 'title') return 'meetings_rule_title';
  if (kind === 'accepted') return 'meetings_rule_accepted';
  return 'meetings_source_rule';
}

export function formatMeetingDisplayTitle(title: string, display: string, providerLabel: string): string {
  return title || display || providerLabel;
}

export function buildRuleFieldKey(provider: string, field: RuleFieldName): string {
  return provider + ':' + field;
}

export function getRuleFieldRevision(
  revisions: Record<string, number>,
  provider: string,
  field: RuleFieldName
): number {
  const val = revisions[buildRuleFieldKey(provider, field)];
  return typeof val === 'number' ? val : 0;
}

export function bumpRuleFieldRevisionMap(
  revisions: Record<string, number>,
  provider: string,
  field: RuleFieldName
): RuleFieldRevisionBump {
  const next: Record<string, number> = {};
  const keys = Object.keys(revisions);
  for (let i = 0; i < keys.length; i += 1) {
    next[keys[i]] = revisions[keys[i]];
  }
  const key = buildRuleFieldKey(provider, field);
  const value = (typeof next[key] === 'number' ? next[key] : 0) + 1;
  next[key] = value;
  return { next: next, value: value };
}

export function isRuleTitleEditorOpenInMap(editors: Record<string, boolean>, provider: string): boolean {
  return Object.keys(editors).includes(provider) && editors[provider] === true;
}

export function withRuleTitleEditorOpen(
  editors: Record<string, boolean>,
  provider: string,
  open: boolean
): Record<string, boolean> {
  const next: Record<string, boolean> = {};
  const keys = Object.keys(editors);
  for (let i = 0; i < keys.length; i += 1) {
    const k = keys[i];
    if (k !== provider) next[k] = editors[k];
  }
  if (open) next[provider] = true;
  return next;
}

export function findMeetingRuleOn(set: MeetingRuleSetView, kind: string): boolean {
  for (let i = 0; i < set.rules.length; i += 1) {
    if (set.rules[i].kind === kind) return set.rules[i].on;
  }
  return false;
}

export function findMeetingRuleKeywords(set: MeetingRuleSetView, kind: string): readonly string[] {
  for (let i = 0; i < set.rules.length; i += 1) {
    if (set.rules[i].kind === kind) return set.rules[i].keywords;
  }
  return [];
}

export function resolveBookingNextEventId(booking: MeetingBookingView): string {
  return booking.next ? booking.next.eventId : '';
}

export function isRepairPasscodeEditorBound(
  boundBookingId: string,
  boundProvider: string,
  boundRepeat: MeetingBookingRepeatValue,
  boundEventId: string,
  booking: MeetingBookingView
): boolean {
  return boundBookingId !== '' &&
    boundBookingId === booking.id &&
    boundProvider === booking.provider &&
    boundRepeat === booking.repeat &&
    boundEventId === resolveBookingNextEventId(booking);
}

export function shouldClearRepairPasscodeTarget(
  bookings: readonly MeetingBookingView[],
  boundBookingId: string,
  boundProvider: string,
  boundRepeat: MeetingBookingRepeatValue,
  boundEventId: string
): boolean {
  for (let i = 0; i < bookings.length; i += 1) {
    const b = bookings[i];
    if (b.id === boundBookingId) {
      return !b.passcodeUnreadable ||
        b.source === 'rule' ||
        !isRepairPasscodeEditorBound(boundBookingId, boundProvider, boundRepeat, boundEventId, b);
    }
  }
  return true;
}

export function canMutateBookingActionFlag(input: BookingActionGuardInput): boolean {
  if (!input.canMutateBookings ||
    !input.bookingsSnapshotCurrent ||
    (input.requireUpcoming && !input.upcomingSnapshotCurrent) ||
    input.loading) {
    return false;
  }
  if (input.isRuleBooking && (!input.ruleBookingsCurrent ||
    input.rulesHiddenByError ||
    (input.rulesSupported && !input.rulesBaselineCurrent) ||
    input.rulesReconcileRequired ||
    input.rulesSavingProvider !== '')) {
    return false;
  }
  return true;
}

export function canMutateProviderRulesFlag(
  canMutateRules: boolean,
  canMutateProvider: boolean,
  hasUnknownRuleKind: boolean
): boolean {
  return canMutateRules && canMutateProvider && !hasUnknownRuleKind;
}

export function validateQuickMeetingSubmit(
  mode: 'join' | 'book',
  rawLinkInput: string,
  rawStartIsoInput: string,
  normalizedStart: string,
  startValid: boolean
): QuickMeetingValidationResult {
  const link = rawLinkInput.trim();
  if (!link) {
    return { errorKey: 'meetings_validation_link_required', link: '', normalizedStart: '' };
  }
  const startIso = rawStartIsoInput.trim();
  if (mode === 'book' && !startIso) {
    return { errorKey: 'meetings_validation_start_required', link: link, normalizedStart: '' };
  }
  const resolvedStart = mode === 'book' ? normalizedStart : '';
  if (mode === 'book' && (!resolvedStart || !startValid)) {
    return { errorKey: 'meetings_err_invalid_request', link: link, normalizedStart: '' };
  }
  return { errorKey: '', link: link, normalizedStart: resolvedStart };
}

export function upcomingActionNeedsRulesReconcile(
  matchedSource: string | undefined,
  rulesReconcileRequired: boolean
): boolean {
  return matchedSource === 'rule' && rulesReconcileRequired;
}

export function upcomingActionNeedsBookingsReconcile(
  bookingsSnapshotCurrent: boolean,
  bookingsReconcileRequired: boolean,
  hasMatched: boolean,
  matchedSource: string | undefined,
  ruleBookingsCurrent: boolean
): boolean {
  return !bookingsSnapshotCurrent ||
    bookingsReconcileRequired ||
    !hasMatched ||
    (matchedSource === 'rule' && !ruleBookingsCurrent);
}

export function computeUpcomingReconcilePlan(
  needRules: boolean,
  needBookingsRaw: boolean,
  rulesLoading: boolean,
  rulesSavingProvider: string,
  bookingsLoading: boolean,
  bookingBusy: boolean
): UpcomingReconcilePlan {
  const needBookings = needBookingsRaw || !needRules;
  return {
    refreshRules: needRules && !rulesLoading && rulesSavingProvider === '',
    refreshBookings: needBookings && !bookingsLoading && !bookingBusy
  };
}

export function resolveKbSourceItemId(filePath: string, selectedKind: string, selectedId: string): string {
  const trimmedPath = filePath.trim();
  if (trimmedPath) return trimmedPath;
  return selectedId ? selectedKind + ':' + selectedId : '';
}

export function buildKbDetailShareMarkdown(input: KbDetailShareMarkdownInput): string {
  if (input.selectedPath === 'recordings') {
    const minutesMd = input.minutesMarkdown.trim();
    if (minutesMd) return minutesMd;
    const summary = input.summary.trim();
    if (summary) return summary;
    return input.selectedDetail.trim();
  }
  const md = input.detailMarkdown.trim();
  if (md) return md;
  const summary = input.summary.trim();
  if (summary) return summary;
  const detailText = input.selectedDetail.trim();
  if (detailText) return detailText;
  if (input.pointTexts.length > 0) {
    const lines: string[] = [];
    for (let i = 0; i < input.pointTexts.length; i += 1) {
      const line = '- ' + input.pointTexts[i];
      if (line.length > 2) lines.push(line);
    }
    return lines.join('\n');
  }
  return '';
}

export function buildKbShareReviewDraft(
  selectedTitle: string,
  metaName: string,
  fallbackTitle: string,
  markdown: string,
  sourceItemId: string,
  matchedSnapshotId: string | undefined
): KbShareReviewDraft {
  return {
    title: (selectedTitle || metaName.trim() || fallbackTitle).trim(),
    markdown: markdown,
    source_item_id: sourceItemId || undefined,
    supersedes_snapshot_id: matchedSnapshotId || undefined
  };
}

export function kbInboxTierTone(tier: string, done: boolean): KbInboxTierTone {
  if (tier === 'action' && !done) return 'needs';
  if (tier === 'working' && !done) return 'working';
  return 'neutral';
}

export function kbInboxTierLabelKey(tier: string): string {
  if (tier === 'action') return 'needs_you';
  if (tier === 'working') return 'flow_inbox_progress';
  if (tier === 'fyi') return 'flow_inbox_fyi';
  return 'flow_inbox_collapsed';
}

export function hasAnyMinutesContentFlag(
  minutesMarkdown: string,
  hasStructuredCards: boolean,
  debateCount: number,
  actionCount: number
): boolean {
  return !!(minutesMarkdown || hasStructuredCards || debateCount > 0 || actionCount > 0);
}

export function isRecordingTrimmedMeta(
  trimmedAt: string,
  trimmedAtCamel: string,
  detailTrimmedAt: string
): boolean {
  return !!(trimmedAt || trimmedAtCamel || detailTrimmedAt);
}

export function resolveActiveRecordingId(
  selectedPath: string,
  selectedId: string,
  rowPath: string,
  rowId: string
): string {
  if (selectedPath === 'recordings' && selectedId) return selectedId;
  if (rowPath === 'recordings' && rowId) return rowId;
  return '';
}

export function computeNextArtifactsRev(currentRev: number | undefined, nextRev: number | undefined): number | undefined {
  if (typeof nextRev !== 'number' || !Number.isFinite(nextRev) || nextRev < 0) {
    return currentRev;
  }
  return currentRev === undefined ? nextRev : Math.max(currentRev, nextRev);
}

export function hasVisibleKBRecordingMeta(meta: KBRecordingMeta | undefined): boolean {
  if (!meta) return false;
  return !!(meta.deviceLabelKey || meta.startedAt || (meta.duration !== undefined && meta.duration > 0));
}

export function hasStructuredMinutesCards(parsed: ParsedMinutesCitations): boolean {
  return !!parsed.overview || parsed.points.length > 0 || parsed.decisions.length > 0 || parsed.open.length > 0;
}

export function formatMinutesFactsLine(parsed: ParsedMinutesCitations): string {
  const parts: string[] = [];
  if (parsed.when) parts.push(parsed.when);
  if (parsed.where) parts.push(parsed.where);
  if (parsed.attendees.length > 0) parts.push(parsed.attendees.join(' · '));
  return parts.join(' · ');
}

export function findMinutesRefByNumber(
  parsed: ParsedMinutesCitations,
  n: number
): MinutesReference | undefined {
  return parsed.references.find((ref: MinutesReference) => ref.n === n);
}

export function findRecordingArtifactByNumber(
  artifacts: readonly RecordingArtifact[],
  n: number
): RecordingArtifact | undefined {
  return artifacts.find((a: RecordingArtifact) => a.n === n);
}

export function resolveCitationBadgeTitleSource(
  n: number,
  listed: RecordingArtifact | undefined,
  ref: MinutesReference | undefined
): CitationBadgeTitleSource {
  if (listed) {
    return { n: listed.n, title: listed.title, url: listed.url, found: true };
  }
  if (ref) {
    return { n: ref.n, title: ref.title, url: ref.url, found: true };
  }
  return { n: n, title: undefined, url: undefined, found: false };
}

export function resolveCitationBadgeKind(
  listed: RecordingArtifact | undefined,
  ref: MinutesReference | undefined
): string {
  if (listed) return listed.kind;
  return ref ? ref.kind : 'doc';
}

export function resolveCitationBadgeRawUrl(
  listed: RecordingArtifact | undefined,
  ref: MinutesReference | undefined
): string | undefined {
  if (listed) return listed.url;
  return ref ? ref.url : undefined;
}

export function buildArtifactRowKey(artifact: RecordingArtifact): string {
  const body = artifact.content || '';
  const head = body.slice(0, 24);
  const tail = body.length > 24 ? body.slice(-24) : '';
  return [
    String(artifact.n),
    artifact.id,
    artifact.kind,
    artifact.source,
    String(Math.round(artifact.at * 10)),
    artifact.sharer || '',
    artifact.title || '',
    artifact.url || '',
    artifact.caption || '',
    artifact.note || '',
    artifact.unreadableReason || '',
    artifact.cited ? '1' : '0',
    artifact.hasImage ? '1' : '0',
    String(body.length) + ':' + head + ':' + tail
  ].join('|');
}

export function buildTopicRowKey(gIdx: number, tIdx: number, topic: MinutesTopic): string {
  const bulletSig = topic.bullets
    .map((b: MinutesCitationLine) => String(b.artifact || 0) + ':' + String(b.strong.length) + ':' + b.text.slice(0, 24))
    .join('|');
  return 't:' + String(gIdx) + ':' + String(tIdx) + ':' + topic.title + ':' + String(topic.bullets.length) + ':' + bulletSig;
}

export function buildArtifactCacheKey(recordingId: string, n: number): string {
  return recordingId.trim().toLowerCase() + ':' + String(n);
}

export function removeCacheOrderKey(order: readonly string[], key: string): string[] {
  return order.filter((k: string) => k !== key);
}

export function planArtifactBytesInsert(
  order: readonly string[],
  existingSizes: ReadonlyMap<string, number>,
  currentTotal: number,
  key: string,
  incomingBytes: number,
  maxItems: number = ARTIFACT_BYTES_MAX_ITEMS,
  maxTotal: number = ARTIFACT_BYTES_MAX_TOTAL
): ArtifactBytesEvictionPlan {
  let nextTotal = currentTotal;
  const evicted: string[] = [];
  const nextOrder = existingSizes.has(key) ? removeCacheOrderKey(order, key) : order.slice();
  const prevSize = existingSizes.get(key);
  if (prevSize !== undefined) {
    nextTotal = Math.max(0, nextTotal - prevSize);
  }
  while (nextOrder.length >= maxItems || (nextOrder.length > 0 && nextTotal + incomingBytes > maxTotal)) {
    const oldest = nextOrder.shift();
    if (oldest) {
      const oldSize = existingSizes.get(oldest);
      if (oldSize !== undefined) {
        nextTotal = Math.max(0, nextTotal - oldSize);
      }
      evicted.push(oldest);
    }
  }
  nextOrder.push(key);
  nextTotal += incomingBytes;
  return { nextOrder: nextOrder, nextTotal: nextTotal, evicted: evicted };
}

export function planArtifactThumbInsert(
  order: readonly string[],
  key: string,
  hasExisting: boolean,
  maxThumbs: number = ARTIFACT_THUMBS_MAX_ITEMS
): ArtifactThumbEvictionPlan {
  const evicted: string[] = [];
  const nextOrder = hasExisting ? removeCacheOrderKey(order, key) : order.slice();
  while (nextOrder.length >= maxThumbs) {
    const oldest = nextOrder.shift();
    if (oldest) evicted.push(oldest);
  }
  nextOrder.push(key);
  return { nextOrder: nextOrder, evicted: evicted };
}

export function computeArtifactDecodeTargetSize(
  width: number,
  height: number,
  maxSide: number
): ArtifactDecodeSize | undefined {
  if (width <= 0 || height <= 0 || width * height > ARTIFACT_MAX_IMAGE_PIXELS) {
    return undefined;
  }
  const scale = Math.min(1, maxSide / Math.max(width, height));
  return {
    width: Math.max(1, Math.round(width * scale)),
    height: Math.max(1, Math.round(height * scale))
  };
}

export function toggleExpandedArtifactExcerptList(current: readonly number[], n: number): number[] {
  if (current.includes(n)) {
    return current.filter((x: number) => x !== n);
  }
  return current.concat([n]);
}

export function computeArtifactJumpTargetY(
  currentOffset: number,
  rowWindowY: number,
  scrollWindowY: number,
  rowHeight: number,
  scrollHeight: number,
  pxToVp: (px: number) => number,
  topOffsetVp: number = ARTIFACT_JUMP_TOP_OFFSET_VP
): number | undefined {
  if (!(rowHeight > 0 && scrollHeight > 0)) {
    return undefined;
  }
  const deltaVp = pxToVp(rowWindowY - scrollWindowY);
  return Math.max(0, currentOffset + deltaVp - topOffsetVp);
}
