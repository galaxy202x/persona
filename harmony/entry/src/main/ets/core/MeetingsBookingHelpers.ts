/**
 * Pure domain helpers extracted from `models/MeetingsBookingModel.ets`:
 * - Occurrence key normalization, indexing, display metadata, and bounded LRU/refuted-ID helpers
 * - Affirmative booking/occurrence join lookup
 * - Immutable booking and occurrence collection update helpers (field-by-field copy for ArkTS)
 * - Provider status lookup, grant-link sanitization, provider diffing, cursor pagination, and window coverage
 * - Join update merging, recovery target resolution, pending join/booking reconciliation, and skip ACK checks
 *
 * Zero ArkUI or `@kit.*` imports so Node host tests can import this module directly.
 */
import {
  isCompatibleOccurrenceBooking,
  isStrictRfc3339Timestamp,
  meetingOccurrenceKey,
  parseStrictRfc3339Ms,
  safeMeetingJoinDisplayLabel,
  type MeetingBookingOccurrenceView,
  type MeetingBookingRepeatValue,
  type MeetingBookingSourceValue,
  type MeetingBookingView,
  type MeetingJoinStateValue,
  type MeetingJoinView,
  type MeetingOccurrenceView,
  type MeetingProviderView,
  type MeetingsUpcomingView
} from './MeetingsBooking.ts';

export const MEETINGS_MAX_UPCOMING_PAGES: number = 8;
export const MEETINGS_MAX_UPCOMING_EVENTS_PER_PAGE: number = 300;
export const MEETINGS_MAX_TRACKED_OCCURRENCES: number = 500;
export const MEETINGS_MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE: number = 16;
export const MEETINGS_RETAINED_GRANT_LINK_TTL_MS: number = 15 * 60 * 1000;

export interface LastJoinTarget {
  readonly provider: string;
  readonly eventId: string;
  readonly input: string;
  readonly start?: string;
  readonly end?: string;
  readonly pageFrom?: string;
  readonly displayLabel?: string;
  readonly isPrivate?: boolean;
}

export interface JoinDisplayMeta {
  readonly label: string;
  readonly isPrivate: boolean;
}

export interface PendingUncertainJoin {
  readonly provider: string;
  readonly eventId: string;
  readonly start: string;
  readonly end: string;
  readonly pageFrom: string;
}

export interface ConfirmedJoinMatch {
  readonly state: 'requested' | 'waiting' | 'joined';
  readonly provider: string;
  readonly eventId: string;
  readonly joinId: string;
  readonly joinIdMatchesState: boolean;
}

export type PendingBookingReconcileOp = 'create' | 'repair' | 'cancel' | 'skip_rule' | 'skip_series';

export type ObservedAffirmativeSource = 'confirmed' | 'requested' | 'event';

export interface ObservedAffirmativeEntry {
  readonly joinId: string;
  readonly obsSeq: number;
  readonly source: ObservedAffirmativeSource;
}

export interface AffirmativeBookingMatch {
  readonly joinId: string;
  readonly confirmed: boolean;
}

export interface UpcomingCursorDecision {
  readonly nextUntil: string;
  readonly truncated: boolean;
}

export interface RetainedGrantLinkEntry {
  readonly link: string;
  readonly obtainedAtMs: number;
  readonly postRefreshValidated: boolean;
  readonly postVersion: number;
}

export interface PendingBookingReconcile {
  readonly op: PendingBookingReconcileOp;
  readonly provider: string;
  readonly bookingId: string;
  readonly eventId: string;
  readonly repeat: MeetingBookingRepeatValue;
  readonly source: MeetingBookingSourceValue | '';
  readonly hadLoadedSnapshot: boolean;
  readonly priorBookingSources: Map<string, MeetingBookingSourceValue>;
  readonly start: string;
  readonly end: string;
  readonly pageFrom: string;
}

export interface ProviderDiffResult {
  readonly becameReady: boolean;
  readonly providersChanged: boolean;
}

export interface RefutedJoinRemovalResult {
  readonly changed: boolean;
  readonly next: Set<string> | null;
}

export function normalizedOccurrenceKey(provider: string, eventId: string): string {
  const cleanProvider = (provider || '').trim();
  const cleanEventId = (eventId || '').trim();
  if (!cleanProvider || !cleanEventId) return '';
  return meetingOccurrenceKey(cleanProvider, cleanEventId);
}

export function buildEventsByOccurrenceIndex(
  events: readonly MeetingOccurrenceView[]
): Map<string, MeetingOccurrenceView> {
  const index: Map<string, MeetingOccurrenceView> = new Map<string, MeetingOccurrenceView>();
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    index.set(meetingOccurrenceKey(ev.provider, ev.eventId), ev);
  }
  return index;
}

export function resolveOccurrenceDisplayMetaFromMaps(
  provider: string,
  eventId: string,
  eventsByOcc: ReadonlyMap<string, MeetingOccurrenceView>,
  bookingsByOcc: ReadonlyMap<string, readonly MeetingBookingView[]>
): JoinDisplayMeta {
  const cleanProvider = (provider || '').trim();
  const cleanEventId = (eventId || '').trim();
  if (!cleanProvider || !cleanEventId) {
    return { label: '', isPrivate: false };
  }
  const key = meetingOccurrenceKey(cleanProvider, cleanEventId);
  const ev = eventsByOcc.get(key);
  if (ev) {
    return { label: safeMeetingJoinDisplayLabel(ev.title, ev.meetingDisplay, ev.isPrivate), isPrivate: ev.isPrivate };
  }
  const bks = bookingsByOcc.get(key);
  if (bks && bks.length > 0) {
    const b = bks[0];
    return { label: safeMeetingJoinDisplayLabel(b.title, b.meetingDisplay, b.isPrivate), isPrivate: b.isPrivate };
  }
  return { label: '', isPrivate: false };
}

export function computeEvictionKeysForMapLimit(
  keys: readonly string[],
  maxSize: number,
  protectedKeys: ReadonlySet<string>
): string[] {
  if (keys.length <= maxSize) return [];
  const overflow = keys.length - maxSize;
  const toDelete: string[] = [];
  for (let i = 0; i < keys.length && toDelete.length < overflow; i += 1) {
    const key = keys[i];
    if (!protectedKeys.has(key)) {
      toDelete.push(key);
    }
  }
  return toDelete;
}

export function addBoundedRefutedJoinId(
  existing: ReadonlySet<string> | undefined,
  joinId: string,
  maxPerOccurrence: number = MEETINGS_MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE
): Set<string> | null {
  const cleanJoinId = joinId.trim();
  if (cleanJoinId === '') return null;
  const refutedList: string[] = [];
  if (existing !== undefined) {
    existing.forEach((id: string) => {
      if (id !== cleanJoinId) {
        refutedList.push(id);
      }
    });
  }
  refutedList.push(cleanJoinId);
  // Bounded to the 16 most recent IDs per occurrence; oldest-entry eviction is accepted to bound memory.
  const boundedList = refutedList.length > maxPerOccurrence
    ? refutedList.slice(refutedList.length - maxPerOccurrence)
    : refutedList;
  return new Set<string>(boundedList);
}

export function removeRefutedJoinId(
  existing: ReadonlySet<string> | undefined,
  joinId: string
): RefutedJoinRemovalResult {
  const cleanJoinId = joinId.trim();
  if (cleanJoinId === '' || existing === undefined || !existing.has(cleanJoinId)) {
    return { changed: false, next: null };
  }
  const kept: string[] = [];
  existing.forEach((id: string) => {
    if (id !== cleanJoinId) {
      kept.push(id);
    }
  });
  return {
    changed: true,
    next: kept.length === 0 ? null : new Set<string>(kept)
  };
}

export function isRefutedJoinIdInMap(
  refutedJoinIds: ReadonlyMap<string, ReadonlySet<string>>,
  provider: string,
  eventId: string,
  joinId: string
): boolean {
  const key = normalizedOccurrenceKey(provider, eventId);
  const cleanJoinId = joinId.trim();
  if (key === '' || cleanJoinId === '') return false;
  const existing = refutedJoinIds.get(key);
  return existing !== undefined && existing.has(cleanJoinId);
}

export function isLiveRequestedBookingJoinInMap(
  refutedJoinIds: ReadonlyMap<string, ReadonlySet<string>>,
  provider: string,
  eventId: string,
  next: MeetingBookingOccurrenceView
): boolean {
  return next.joinState === '' &&
    next.joinId !== '' &&
    !isRefutedJoinIdInMap(refutedJoinIds, provider, eventId, next.joinId);
}

export function findAffirmativeBookingMatchInMap(
  provider: string,
  eventId: string,
  bookingsByOcc: ReadonlyMap<string, readonly MeetingBookingView[]>,
  refutedJoinIds: ReadonlyMap<string, ReadonlySet<string>>,
  activeJoinId: string,
  confirmedOnly: boolean
): AffirmativeBookingMatch | null {
  const key = normalizedOccurrenceKey(provider, eventId);
  if (key === '') return null;
  const bks = bookingsByOcc.get(key);
  if (!bks) return null;
  let sawConfirmed = false;
  let confirmedJoinId = '';
  let sawRequested = false;
  let requestedJoinId = '';
  for (let i = 0; i < bks.length; i += 1) {
    const next = bks[i].next;
    if (next === null) continue;
    if (next.joinState === 'waiting' || next.joinState === 'joined') {
      sawConfirmed = true;
      if (next.joinId !== '') {
        if (activeJoinId !== '' && next.joinId !== activeJoinId) {
          return { joinId: next.joinId, confirmed: true };
        }
        // Confirmed keeps the first matching ID (stable primary match); requested below keeps the last non-active ID.
        if (confirmedJoinId === '') {
          confirmedJoinId = next.joinId;
        }
      }
    } else if (!confirmedOnly && isLiveRequestedBookingJoinInMap(refutedJoinIds, provider, eventId, next)) {
      sawRequested = true;
      if (activeJoinId !== '' && next.joinId !== activeJoinId) {
        requestedJoinId = next.joinId;
      } else if (requestedJoinId === '') {
        requestedJoinId = next.joinId;
      }
    }
  }
  if (sawConfirmed) {
    return { joinId: confirmedJoinId, confirmed: true };
  }
  if (!confirmedOnly && sawRequested) {
    return { joinId: requestedJoinId, confirmed: false };
  }
  return null;
}

export function hasAffirmativeOccurrenceJoinInMaps(
  provider: string,
  eventId: string,
  checkEvents: boolean,
  checkBookings: boolean,
  eventsByOcc: ReadonlyMap<string, MeetingOccurrenceView>,
  bookingsByOcc: ReadonlyMap<string, readonly MeetingBookingView[]>,
  refutedJoinIds: ReadonlyMap<string, ReadonlySet<string>>
): boolean {
  const cleanProvider = (provider || '').trim();
  const cleanEventId = (eventId || '').trim();
  if (!cleanProvider || !cleanEventId) return false;
  const key = meetingOccurrenceKey(cleanProvider, cleanEventId);
  if (checkEvents) {
    const ev = eventsByOcc.get(key);
    if (ev && (ev.joinState === 'waiting' || ev.joinState === 'joined')) {
      return true;
    }
  }
  if (checkBookings) {
    const bks = bookingsByOcc.get(key);
    if (bks) {
      for (let i = 0; i < bks.length; i += 1) {
        const next = bks[i].next;
        if (next !== null &&
          (next.joinState === 'waiting' || next.joinState === 'joined' ||
            isLiveRequestedBookingJoinInMap(refutedJoinIds, cleanProvider, cleanEventId, next))) {
          return true;
        }
      }
    }
  }
  return false;
}

function cloneBookingWithNextJoin(
  b: MeetingBookingView,
  next: MeetingBookingOccurrenceView,
  nextJoinId: string,
  nextJoinState: MeetingJoinStateValue | ''
): MeetingBookingView {
  return {
    id: b.id,
    provider: b.provider,
    repeat: b.repeat,
    source: b.source,
    rule: b.rule,
    title: b.title,
    isPrivate: b.isPrivate,
    meetingDisplay: b.meetingDisplay,
    createdAt: b.createdAt,
    next: {
      eventId: next.eventId,
      start: next.start,
      end: next.end,
      joinId: nextJoinId,
      joinState: nextJoinState
    },
    overlaps: b.overlaps,
    overlapFirst: b.overlapFirst,
    passcodeUnreadable: b.passcodeUnreadable
  };
}

function cloneOccurrenceWithJoinState(
  ev: MeetingOccurrenceView,
  nextState: MeetingJoinStateValue | ''
): MeetingOccurrenceView {
  return {
    provider: ev.provider,
    eventId: ev.eventId,
    title: ev.title,
    start: ev.start,
    end: ev.end,
    meetingDisplay: ev.meetingDisplay,
    isOrganizer: ev.isOrganizer,
    organizerName: ev.organizerName,
    inProgress: ev.inProgress,
    isPrivate: ev.isPrivate,
    repeating: ev.repeating,
    bookingId: ev.bookingId,
    bookingRepeat: ev.bookingRepeat,
    overlaps: ev.overlaps,
    overlapFirst: ev.overlapFirst,
    joinState: nextState
  };
}

function cloneOccurrenceWithBooking(
  ev: MeetingOccurrenceView,
  bookingId: string,
  repeat: MeetingBookingRepeatValue
): MeetingOccurrenceView {
  return {
    provider: ev.provider,
    eventId: ev.eventId,
    title: ev.title,
    start: ev.start,
    end: ev.end,
    meetingDisplay: ev.meetingDisplay,
    isOrganizer: ev.isOrganizer,
    organizerName: ev.organizerName,
    inProgress: ev.inProgress,
    isPrivate: ev.isPrivate,
    repeating: ev.repeating,
    bookingId: bookingId,
    bookingRepeat: repeat,
    overlaps: ev.overlaps,
    overlapFirst: ev.overlapFirst,
    joinState: ev.joinState
  };
}

export function applyJoinStateToBookingsList(
  bookings: readonly MeetingBookingView[],
  target: LastJoinTarget | null,
  joinId: string,
  nextState: MeetingJoinStateValue | ''
): MeetingBookingView[] | null {
  const cleanJoinId = joinId.trim();
  if ((!cleanJoinId && (!target || !target.eventId)) || bookings.length === 0) {
    return null;
  }
  let changed = false;
  const updated: MeetingBookingView[] = [];
  for (let i = 0; i < bookings.length; i += 1) {
    const b = bookings[i];
    const next = b.next;
    const matchesJoinId = cleanJoinId !== '' && next !== null && next.joinId === cleanJoinId;
    const matchesTarget = target !== null && target.eventId !== '' && next !== null &&
      b.provider === target.provider && next.eventId === target.eventId &&
      (next.joinId === '' || (cleanJoinId !== '' && next.joinId === cleanJoinId));
    if (next !== null && (matchesJoinId || matchesTarget)) {
      // Never regress an authoritative joined booking row back to waiting.
      if (nextState === 'waiting' && next.joinState === 'joined') {
        updated.push(b);
        continue;
      }
      const nextJoinId = nextState === '' ? '' : (cleanJoinId || next.joinId);
      if (next.joinState !== nextState || next.joinId !== nextJoinId) {
        changed = true;
        updated.push(cloneBookingWithNextJoin(b, next, nextJoinId, nextState));
        continue;
      }
    }
    updated.push(b);
  }
  return changed ? updated : null;
}

export function applyJoinStateToEventsList(
  events: readonly MeetingOccurrenceView[],
  target: LastJoinTarget | null,
  nextState: MeetingJoinStateValue | ''
): MeetingOccurrenceView[] | null {
  if (!target || !target.eventId || events.length === 0) {
    return null;
  }
  let changed = false;
  const updated: MeetingOccurrenceView[] = [];
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    if (ev.provider === target.provider && ev.eventId === target.eventId && ev.joinState !== nextState) {
      changed = true;
      updated.push(cloneOccurrenceWithJoinState(ev, nextState));
    } else {
      updated.push(ev);
    }
  }
  return changed ? updated : null;
}

export function promoteJoinedBookingsForActiveJoin(
  bookings: readonly MeetingBookingView[],
  activeProvider: string,
  activeJoinId: string
): MeetingBookingView[] | null {
  if (activeJoinId === '' || bookings.length === 0) {
    return null;
  }
  let changed = false;
  const nextBookings: MeetingBookingView[] = [];
  for (let i = 0; i < bookings.length; i += 1) {
    const b = bookings[i];
    const next = b.next;
    if (next !== null &&
      b.provider === activeProvider &&
      next.joinId === activeJoinId &&
      (next.joinState === 'waiting' || next.joinState === '')) {
      changed = true;
      nextBookings.push(cloneBookingWithNextJoin(b, next, next.joinId, 'joined'));
    } else {
      nextBookings.push(b);
    }
  }
  return changed ? nextBookings : null;
}

export function hasCompetingBookingForActiveJoin(
  bookings: readonly MeetingBookingView[],
  targetKey: string,
  activeJoinId: string,
  refutedJoinIds: ReadonlyMap<string, ReadonlySet<string>>
): boolean {
  for (let i = 0; i < bookings.length; i += 1) {
    const b = bookings[i];
    const next = b.next;
    if (next !== null &&
      next.eventId !== '' &&
      normalizedOccurrenceKey(b.provider, next.eventId) === targetKey &&
      next.joinId !== '' &&
      next.joinId !== activeJoinId &&
      !isRefutedJoinIdInMap(refutedJoinIds, b.provider, next.eventId, next.joinId) &&
      (activeJoinId === ''
        ? (next.joinState === 'waiting' || next.joinState === 'failed' || next.joinState === 'cancelled')
        : (next.joinState === 'waiting' || next.joinState === 'joined' || next.joinState === ''))) {
      return true;
    }
  }
  return false;
}

export function hasTerminalEventForTargetKey(
  events: readonly MeetingOccurrenceView[],
  targetKey: string
): boolean {
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    if (normalizedOccurrenceKey(ev.provider, ev.eventId) === targetKey &&
      (ev.joinState === 'failed' || ev.joinState === 'cancelled')) {
      return true;
    }
  }
  return false;
}

export function promoteJoinedEventsForTargetKey(
  events: readonly MeetingOccurrenceView[],
  targetKey: string
): MeetingOccurrenceView[] | null {
  let changed = false;
  const nextEvents: MeetingOccurrenceView[] = [];
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    if (normalizedOccurrenceKey(ev.provider, ev.eventId) === targetKey &&
      (ev.joinState === 'waiting' || ev.joinState === '')) {
      changed = true;
      nextEvents.push(cloneOccurrenceWithJoinState(ev, 'joined'));
    } else {
      nextEvents.push(ev);
    }
  }
  return changed ? nextEvents : null;
}

export function upsertBookingInList(
  bookings: readonly MeetingBookingView[],
  booking: MeetingBookingView
): MeetingBookingView[] {
  const updated: MeetingBookingView[] = [];
  let replaced = false;
  for (let i = 0; i < bookings.length; i += 1) {
    if (bookings[i].id === booking.id) {
      updated.push(booking);
      replaced = true;
    } else {
      updated.push(bookings[i]);
    }
  }
  if (!replaced) {
    updated.push(booking);
  }
  return updated;
}

export function applyBookingToEventsList(
  events: readonly MeetingOccurrenceView[],
  provider: string,
  eventId: string,
  bookingId: string,
  repeat: MeetingBookingRepeatValue
): MeetingOccurrenceView[] | null {
  if (!provider || !eventId || events.length === 0) {
    return null;
  }
  let changed = false;
  const updated: MeetingOccurrenceView[] = [];
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    if (ev.provider === provider && ev.eventId === eventId) {
      changed = true;
      updated.push(cloneOccurrenceWithBooking(ev, bookingId, repeat));
    } else {
      updated.push(ev);
    }
  }
  return changed ? updated : null;
}

export function applySkipResultToBookingsList(
  bookings: readonly MeetingBookingView[],
  bookingId: string,
  updatedBooking: MeetingBookingView
): MeetingBookingView[] | null {
  // Only a one-off rule booking terminates on skip (`source === 'rule' && repeat === 'once' && next === null`).
  const remove = updatedBooking.source === 'rule' && updatedBooking.repeat === 'once' && updatedBooking.next === null;
  const nextList: MeetingBookingView[] = [];
  let changed = false;
  for (let i = 0; i < bookings.length; i += 1) {
    const b = bookings[i];
    if (b.id === bookingId) {
      changed = true;
      if (!remove) {
        nextList.push(updatedBooking);
      }
    } else {
      nextList.push(b);
    }
  }
  if (!changed && !remove) {
    nextList.push(updatedBooking);
    changed = true;
  }
  return changed ? nextList : null;
}

export function findProviderStatusInList(
  providers: readonly MeetingProviderView[],
  provider: string
): MeetingProviderView | null {
  const clean = (provider || '').trim();
  if (!clean) return null;
  for (let i = 0; i < providers.length; i += 1) {
    if (providers[i].provider === clean) {
      return providers[i];
    }
  }
  return null;
}

export function isProviderCalendarReadyInList(
  providers: readonly MeetingProviderView[],
  provider: string
): boolean {
  for (let i = 0; i < providers.length; i += 1) {
    if (providers[i].provider === provider) {
      return providers[i].calendar === 'ready';
    }
  }
  return false;
}

export function sanitizeProvidersForNewerGrants(
  providers: readonly MeetingProviderView[],
  retainedLinks: ReadonlyMap<string, RetainedGrantLinkEntry>,
  dispatchGrantVer: number
): MeetingProviderView[] {
  const out: MeetingProviderView[] = [];
  for (let i = 0; i < providers.length; i += 1) {
    const p = providers[i];
    if (p.calendar === 'needs_grant' && p.grantLink !== '') {
      const existing = retainedLinks.get(p.provider);
      if (existing !== undefined && existing.postVersion > dispatchGrantVer) {
        out.push({
          provider: p.provider,
          calendar: p.calendar,
          grantPending: p.grantPending,
          grantLink: ''
        });
        continue;
      }
    }
    out.push(p);
  }
  return out;
}

export function computeProviderDiff(
  prevProviders: readonly MeetingProviderView[],
  nextProviders: readonly MeetingProviderView[],
  snapshotCurrent: boolean
): ProviderDiffResult {
  const prevReady: Set<string> = new Set<string>();
  for (let i = 0; i < prevProviders.length; i += 1) {
    if (prevProviders[i].calendar === 'ready') {
      prevReady.add(prevProviders[i].provider);
    }
  }
  let becameReady = false;
  for (let i = 0; i < nextProviders.length; i += 1) {
    if (nextProviders[i].calendar === 'ready' && !prevReady.has(nextProviders[i].provider)) {
      becameReady = true;
      break;
    }
  }
  let providersChanged = prevProviders.length !== nextProviders.length || !snapshotCurrent;
  if (!providersChanged) {
    for (let i = 0; i < nextProviders.length; i += 1) {
      const prev = prevProviders[i];
      const next = nextProviders[i];
      if (prev.provider !== next.provider ||
        prev.calendar !== next.calendar ||
        prev.grantPending !== next.grantPending ||
        prev.grantLink !== next.grantLink) {
        providersChanged = true;
        break;
      }
    }
  }
  return { becameReady: becameReady, providersChanged: providersChanged };
}

export function computeNextUpcomingCursorDecision(
  upcoming: MeetingsUpcomingView,
  prevCursor: string,
  isFirstPage: boolean,
  upcomingPages: number,
  maxPages: number = MEETINGS_MAX_UPCOMING_PAGES,
  maxEventsPerPage: number = MEETINGS_MAX_UPCOMING_EVENTS_PER_PAGE
): UpcomingCursorDecision {
  const horizonIso = upcoming.until.trim();
  const horizonMs = parseStrictRfc3339Ms(horizonIso);
  const prevMs = parseStrictRfc3339Ms(prevCursor);
  if (upcoming.events.length < maxEventsPerPage) {
    if (isFirstPage) {
      return { nextUntil: isStrictRfc3339Timestamp(horizonIso) ? horizonIso : '', truncated: false };
    }
    const advanced = Number.isFinite(prevMs) && Number.isFinite(horizonMs) && horizonMs > prevMs;
    return {
      nextUntil: (advanced && upcomingPages < maxPages) ? horizonIso : '',
      truncated: false
    };
  }
  // Saturated page (`>= 300`): upstream sets `until` to the pre-truncation horizon, so paginate
  // from the last returned occurrence start (relying on inclusive-`from` deduplication at `maxStart`)
  // instead of skipping the rest of the window.
  let minStartMs = Number.POSITIVE_INFINITY;
  let maxStartMs = Number.NEGATIVE_INFINITY;
  let maxStartIso = '';
  for (let i = 0; i < upcoming.events.length; i += 1) {
    const startIso = upcoming.events[i].start.trim();
    const startMs = parseStrictRfc3339Ms(startIso);
    if (!Number.isFinite(startMs)) continue;
    if (startMs < minStartMs) {
      minStartMs = startMs;
    }
    if (startMs >= maxStartMs) {
      maxStartMs = startMs;
      maxStartIso = startIso;
    }
  }
  const hasSpan = Number.isFinite(minStartMs) && Number.isFinite(maxStartMs) && maxStartIso !== '' && minStartMs < maxStartMs;
  const beforeHorizon = !Number.isFinite(horizonMs) || maxStartMs < horizonMs;
  if (isFirstPage) {
    return (hasSpan && beforeHorizon)
      ? { nextUntil: maxStartIso, truncated: false }
      : { nextUntil: '', truncated: true };
  }
  const advancedPastPrev = Number.isFinite(prevMs) && Number.isFinite(maxStartMs) && maxStartMs > prevMs;
  return (hasSpan && beforeHorizon && advancedPastPrev && upcomingPages < maxPages)
    ? { nextUntil: maxStartIso, truncated: false }
    : { nextUntil: '', truncated: true };
}

export function isUpcomingWindowCoveringOccurrence(
  upcoming: MeetingsUpcomingView | null,
  provider: string,
  eventId: string,
  start: string,
  end: string,
  pageFrom: string,
  windowFromMs: number | null,
  maxEventsPerPage: number = MEETINGS_MAX_UPCOMING_EVENTS_PER_PAGE
): boolean {
  if (!upcoming || !isProviderCalendarReadyInList(upcoming.providers, provider)) {
    return false;
  }
  for (let i = 0; i < upcoming.events.length; i += 1) {
    const ev = upcoming.events[i];
    if (ev.provider === provider && ev.eventId === eventId) {
      return true;
    }
  }
  if (upcoming.events.length >= maxEventsPerPage) {
    return false;
  }
  const untilMs = parseStrictRfc3339Ms(upcoming.until);
  const startMs = parseStrictRfc3339Ms(start);
  const endMs = parseStrictRfc3339Ms(end);
  if (Number.isFinite(startMs) && Number.isFinite(untilMs)) {
    if (startMs >= untilMs) {
      return false;
    }
    if (windowFromMs !== null && Number.isFinite(endMs) && endMs <= windowFromMs) {
      return false;
    }
    return true;
  }
  if (pageFrom !== '' && windowFromMs === null) {
    return false;
  }
  // Unknown occurrence timestamp is only covered when explicitly revisiting the occurrence's exact page.
  const pf = (pageFrom || '').trim();
  if (pf === '' || windowFromMs === null) {
    return false;
  }
  const pfMs = parseStrictRfc3339Ms(pf);
  return Number.isFinite(pfMs) && pfMs === windowFromMs;
}

export function resolveValidatedJoinUpdate(
  updated: MeetingJoinView,
  prevJoin: MeetingJoinView | null
): MeetingJoinView {
  if (prevJoin !== null && prevJoin.joinId === updated.joinId && prevJoin.state === 'joined' && updated.state === 'joined') {
    // Only recordingId is monotonic across joined detail responses; take reason/message/giveUpAt directly from the latest server payload.
    return {
      provider: updated.provider || prevJoin.provider,
      joinId: updated.joinId,
      state: 'joined',
      recordingId: updated.recordingId || prevJoin.recordingId,
      reason: updated.reason,
      message: updated.message,
      giveUpAt: updated.giveUpAt,
      retryable: false,
      action: 'none'
    };
  }
  return updated;
}

export function canReleaseUncertainJoinOnExplicitRefresh(
  pending: PendingUncertainJoin,
  preserveError: boolean,
  covered: boolean
): boolean {
  return !preserveError && (pending.eventId === '' || covered);
}

export function resolveOriginTargetForRecoveredJoin(
  sameJoin: boolean,
  resolvedProvider: string,
  eventId: string,
  start: string,
  end: string,
  pageFrom: string,
  nextLabel: string,
  nextPrivate: boolean,
  activeJoinOriginTarget: LastJoinTarget | null,
  lastJoinTarget: LastJoinTarget | null,
  eventsByOcc: ReadonlyMap<string, MeetingOccurrenceView>,
  occurrencePageFrom: ReadonlyMap<string, string>
): LastJoinTarget | null {
  const candidates: readonly (LastJoinTarget | null)[] = [activeJoinOriginTarget, lastJoinTarget];
  if (eventId !== '') {
    let matchedOrigin: LastJoinTarget | null = null;
    for (let i = 0; i < candidates.length; i += 1) {
      const c = candidates[i];
      if (c !== null && c.provider === resolvedProvider && c.eventId === eventId) {
        matchedOrigin = c;
        break;
      }
    }
    const key = normalizedOccurrenceKey(resolvedProvider, eventId);
    const ev = key !== '' ? eventsByOcc.get(key) : undefined;
    // Pick one consistent (start, end) tuple source rather than mixing fields across rescheduled snapshots.
    let tupleStart = '';
    let tupleEnd = '';
    if (start !== '' && end !== '') {
      tupleStart = start;
      tupleEnd = end;
    } else if (matchedOrigin !== null && (matchedOrigin.start || '') !== '' && (matchedOrigin.end || '') !== '') {
      tupleStart = matchedOrigin.start || '';
      tupleEnd = matchedOrigin.end || '';
    } else if (ev && ev.start !== '' && ev.end !== '') {
      tupleStart = ev.start;
      tupleEnd = ev.end;
    } else if (start !== '') {
      tupleStart = start;
      tupleEnd = end;
    } else if (matchedOrigin !== null && (matchedOrigin.start || '') !== '') {
      tupleStart = matchedOrigin.start || '';
      tupleEnd = matchedOrigin.end || '';
    } else if (ev && ev.start !== '') {
      tupleStart = ev.start;
      tupleEnd = ev.end;
    }
    return {
      provider: resolvedProvider,
      eventId: eventId,
      input: '',
      start: tupleStart,
      end: tupleEnd,
      pageFrom: pageFrom || (matchedOrigin ? (matchedOrigin.pageFrom || '') : '') || (key !== '' ? (occurrencePageFrom.get(key) || '') : ''),
      displayLabel: nextLabel,
      isPrivate: nextPrivate
    };
  }
  if (sameJoin) {
    for (let i = 0; i < candidates.length; i += 1) {
      const c = candidates[i];
      if (c !== null && c.provider === resolvedProvider && c.eventId === '' && c.input !== '') {
        const mergedPrivate = c.isPrivate === true || nextPrivate;
        return {
          provider: resolvedProvider,
          eventId: '',
          input: c.input,
          displayLabel: mergedPrivate ? '' : (c.displayLabel || nextLabel),
          isPrivate: mergedPrivate
        };
      }
    }
  }
  return null;
}

export function resolvePendingJoinReconcile(
  pendingJoin: PendingUncertainJoin,
  upcomingEvents: readonly MeetingOccurrenceView[],
  committedBookings: readonly MeetingBookingView[],
  refutedJoinIds: ReadonlyMap<string, ReadonlySet<string>>
): ConfirmedJoinMatch | null {
  if (!pendingJoin.eventId) {
    // Typed joins carry no occurrence identity on the wire; never infer confirmation from unrelated state.
    return null;
  }
  let hasJoinedBooking = false;
  let joinedJoinId = '';
  let hasWaitingBooking = false;
  let waitingJoinId = '';
  let requestedJoinId = '';
  for (let i = 0; i < committedBookings.length; i += 1) {
    const b = committedBookings[i];
    if (b.provider === pendingJoin.provider && b.next !== null && b.next.eventId === pendingJoin.eventId) {
      if (requestedJoinId === '' &&
        isLiveRequestedBookingJoinInMap(refutedJoinIds, pendingJoin.provider, pendingJoin.eventId, b.next)) {
        requestedJoinId = b.next.joinId;
      }
      if (b.next.joinState === 'joined') {
        hasJoinedBooking = true;
        if (b.next.joinId !== '' && joinedJoinId === '') {
          joinedJoinId = b.next.joinId;
        }
        if (joinedJoinId !== '') {
          break;
        }
      } else if (b.next.joinState === 'waiting') {
        hasWaitingBooking = true;
        if (b.next.joinId !== '' && waitingJoinId === '') {
          waitingJoinId = b.next.joinId;
        }
      }
    }
  }
  let eventState: 'waiting' | 'joined' | '' = '';
  let eventTerminal = false;
  for (let i = 0; i < upcomingEvents.length; i += 1) {
    const ev = upcomingEvents[i];
    if (ev.provider === pendingJoin.provider && ev.eventId === pendingJoin.eventId) {
      if (ev.joinState === 'joined') {
        eventState = 'joined';
        break;
      }
      if (ev.joinState === 'waiting') {
        eventState = 'waiting';
      } else if (ev.joinState === 'failed' || ev.joinState === 'cancelled') {
        eventTerminal = true;
      }
    }
  }
  if (hasJoinedBooking || eventState === 'joined') {
    return {
      state: 'joined',
      provider: pendingJoin.provider,
      eventId: pendingJoin.eventId,
      joinId: joinedJoinId || waitingJoinId || requestedJoinId,
      joinIdMatchesState: joinedJoinId !== ''
    };
  }
  if (hasWaitingBooking || eventState === 'waiting') {
    return {
      state: 'waiting',
      provider: pendingJoin.provider,
      eventId: pendingJoin.eventId,
      joinId: waitingJoinId || requestedJoinId,
      joinIdMatchesState: waitingJoinId !== ''
    };
  }
  if (requestedJoinId !== '' && !eventTerminal) {
    return {
      state: 'requested',
      provider: pendingJoin.provider,
      eventId: pendingJoin.eventId,
      joinId: requestedJoinId,
      joinIdMatchesState: true
    };
  }
  return null;
}

export function isPendingBookingReconcileConfirmed(
  pending: PendingBookingReconcile,
  upcomingEvents: readonly MeetingOccurrenceView[],
  committedBookings: readonly MeetingBookingView[]
): boolean {
  if (pending.op === 'cancel' || pending.op === 'skip_rule') {
    for (let i = 0; i < committedBookings.length; i += 1) {
      if (committedBookings[i].id === pending.bookingId) {
        return false;
      }
    }
    return true;
  }
  if (pending.op === 'repair') {
    if (!pending.bookingId) {
      return false;
    }
    for (let i = 0; i < committedBookings.length; i += 1) {
      const b = committedBookings[i];
      if (b.id === pending.bookingId) {
        return b.provider === pending.provider &&
          b.repeat === pending.repeat &&
          b.source !== 'rule' &&
          !b.passcodeUnreadable &&
          (b.repeat !== 'once' || (b.next !== null && b.next.eventId === pending.eventId));
      }
    }
    return false;
  }
  if (pending.op === 'skip_series') {
    let currentBooking: MeetingBookingView | null = null;
    for (let i = 0; i < committedBookings.length; i += 1) {
      if (committedBookings[i].id === pending.bookingId) {
        currentBooking = committedBookings[i];
        break;
      }
    }
    if (!currentBooking) {
      return true;
    }
    if (currentBooking.repeat !== 'series' ||
      (pending.provider !== '' && currentBooking.provider !== pending.provider) ||
      (pending.source !== '' && currentBooking.source !== pending.source)) {
      return false;
    }
    if (!pending.eventId) {
      return false;
    }
    if (currentBooking.next !== null && currentBooking.next.eventId === pending.eventId) {
      return false;
    }
    const targetProvider = pending.provider || currentBooking.provider;
    for (let i = 0; i < upcomingEvents.length; i += 1) {
      const ev = upcomingEvents[i];
      if (ev.provider === targetProvider && ev.eventId === pending.eventId) {
        // Go `/upcoming` keeps skipped occurrences with `booking_id: ""` (`service.go:497-521`, `bookings.go:626-666`);
        // another booking's ID (including a separate one-off covering this occurrence) does not prove this series
        // recorded the skip, so recovery conservatively surfaces `booking_unconfirmed`.
        return ev.bookingId === '';
      }
    }
    // Without affirmative occurrence evidence, neither a changed next.eventId nor a temporarily null next proves the skip.
    return false;
  }
  if (pending.eventId !== '') {
    if (!pending.hadLoadedSnapshot) {
      return false;
    }
    let matchedEvent: MeetingOccurrenceView | null = null;
    for (let i = 0; i < upcomingEvents.length; i += 1) {
      const ev = upcomingEvents[i];
      if (ev.provider === pending.provider && ev.eventId === pending.eventId) {
        if (ev.bookingId !== '' && (ev.bookingRepeat === '' || ev.bookingRepeat === pending.repeat)) {
          matchedEvent = ev;
        }
        break;
      }
    }
    for (let i = 0; i < committedBookings.length; i += 1) {
      const b = committedBookings[i];
      if (b.provider !== pending.provider || b.repeat !== pending.repeat || b.source !== 'owner') continue;
      if (b.repeat === 'once' && b.next !== null && b.next.eventId !== '' && b.next.eventId !== pending.eventId) {
        continue;
      }
      const priorSource = pending.priorBookingSources.get(b.id);
      if (priorSource !== undefined && priorSource !== 'rule') {
        continue;
      }
      if (matchedEvent !== null && matchedEvent.bookingId === b.id && isCompatibleOccurrenceBooking(matchedEvent, b)) {
        return true;
      }
      if (b.next !== null && b.next.eventId === pending.eventId) return true;
    }
    return false;
  }
  // Typed bookings carry no client correlation ID or comparable server-parsed meeting key on the wire,
  // so recovery releases `reconcileRequired` cleanly while surfacing `'booking_unconfirmed'` instead
  // of risking false confirmation from an unrelated same-start booking or pre-load submission.
  return false;
}

export function needsSkipSeriesTargetedRevisit(
  pending: PendingBookingReconcile,
  upcoming: MeetingsUpcomingView | null,
  committedBookings: readonly MeetingBookingView[],
  maxEventsPerPage: number = MEETINGS_MAX_UPCOMING_EVENTS_PER_PAGE
): string {
  if (pending.op !== 'skip_series' || pending.eventId === '' || upcoming === null) {
    return '';
  }
  let currentBooking: MeetingBookingView | null = null;
  for (let i = 0; i < committedBookings.length; i += 1) {
    if (committedBookings[i].id === pending.bookingId) {
      currentBooking = committedBookings[i];
      break;
    }
  }
  if (!currentBooking ||
    currentBooking.repeat !== 'series' ||
    (pending.provider !== '' && currentBooking.provider !== pending.provider) ||
    (pending.source !== '' && currentBooking.source !== pending.source) ||
    (currentBooking.next !== null && currentBooking.next.eventId === pending.eventId)) {
    return '';
  }
  const targetProvider = pending.provider || currentBooking.provider;
  if (!isProviderCalendarReadyInList(upcoming.providers, targetProvider)) {
    return '';
  }
  for (let i = 0; i < upcoming.events.length; i += 1) {
    if (upcoming.events[i].provider === targetProvider && upcoming.events[i].eventId === pending.eventId) {
      return '';
    }
  }
  if (isUpcomingWindowCoveringOccurrence(
    upcoming, targetProvider, pending.eventId, pending.start, pending.end, pending.pageFrom, null, maxEventsPerPage
  )) {
    return '';
  }
  if (isStrictRfc3339Timestamp(pending.pageFrom)) return pending.pageFrom;
  if (isStrictRfc3339Timestamp(pending.start)) return pending.start;
  return '';
}

export function canRepairBookingPasscodeInMap(
  bookingId: string,
  renderedProvider: string,
  renderedRepeat: MeetingBookingRepeatValue,
  renderedEventId: string,
  bookingsById: ReadonlyMap<string, MeetingBookingView>
): boolean {
  const cleanId = bookingId.trim();
  const cleanProvider = renderedProvider.trim();
  const cleanEventId = renderedEventId.trim();
  if (!cleanId || !cleanProvider || !cleanEventId) return false;
  const matched = bookingsById.get(cleanId) || null;
  return matched !== null &&
    matched.passcodeUnreadable &&
    matched.source !== 'rule' &&
    matched.provider === cleanProvider &&
    matched.repeat === renderedRepeat &&
    matched.next !== null &&
    matched.next.eventId !== '' &&
    matched.next.eventId === cleanEventId;
}

export function isInvalidSkipBookingAck(
  updated: MeetingBookingView | null,
  effectiveEventId: string,
  cachedSource: MeetingBookingSourceValue | '',
  cachedRepeat: MeetingBookingRepeatValue | ''
): boolean {
  const retainedSkippedOccurrence =
    updated !== null &&
    updated.repeat === 'series' &&
    effectiveEventId !== '' &&
    updated.next !== null &&
    updated.next.eventId === effectiveEventId;
  return !updated ||
    retainedSkippedOccurrence ||
    (updated.repeat !== 'series' && updated.source !== 'rule') ||
    (updated.source === 'rule' && updated.repeat === 'once' && updated.next !== null) ||
    (cachedSource !== '' && updated.source !== cachedSource) ||
    (cachedRepeat !== '' && updated.repeat !== cachedRepeat);
}
