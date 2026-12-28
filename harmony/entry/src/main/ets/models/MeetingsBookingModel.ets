/**
 * Hub state model for multi-provider meeting joining & ahead-of-time booking
 * (`#33039`, `#33134`, `schema/wire/meetings.schema.json`).
 */
import { HttpFailure } from '../platform/HubTransport';
import {
  buildMeetingBookingEventRequest,
  buildMeetingBookingSkipRequest,
  buildMeetingBookingTypedRequest,
  buildMeetingCalendarGrantRequest,
  buildMeetingJoinEventRequest,
  buildMeetingJoinInputRequest,
  canCancelMeetingBooking,
  canSkipMeetingBooking,
  compareMeetingOccurrences,
  decodeMeetingsErrorCode,
  filterEventsForReadyProviders,
  indexBookingsById,
  indexBookingsByOccurrence,
  isMeetingsJoinSupported,
  isStrictRfc3339Timestamp,
  MEETINGS_BOOKINGS_PATH,
  MEETINGS_CALENDAR_GRANT_PATH,
  MEETINGS_JOIN_PATH,
  MEETINGS_PASSCODE_MAX_LENGTH,
  meetingsBookingCancelPath,
  meetingsBookingSkipPath,
  meetingsJoinPollPath,
  meetingJoinStatusStringKey,
  meetingOccurrenceKey,
  meetingsUpcomingPath,
  normalizeSafeExternalGrantUrl,
  parseAuthoritativeMeetingBooking,
  parseAuthoritativeMeetingBookings,
  parseAuthoritativeMeetingJoin,
  parseAuthoritativeMeetingsUpcoming,
  parseMeetingCalendarGrantLink,
  parseStrictRfc3339Ms,
  resolveGrantResumeLink,
  rfc3339ExactInstantKey,
  safeMeetingJoinDisplayLabel,
  shouldHideMeetingsForError,
  shouldOfferCalendarGrant,
  type MeetingBookingOccurrenceView,
  type MeetingBookingRepeatValue,
  type MeetingBookingSourceValue,
  type MeetingBookingView,
  type MeetingCalendarAccessValue,
  type MeetingJoinStateValue,
  type MeetingJoinView,
  type MeetingOccurrenceView,
  type MeetingProviderView,
  type MeetingsErrorCodeValue,
  type MeetingSkipIntent,
  type MeetingsUpcomingView
} from '../core/MeetingsBooking';
import {
  addBoundedRefutedJoinId,
  applyBookingToEventsList,
  applyJoinStateToBookingsList,
  applyJoinStateToEventsList,
  applySkipResultToBookingsList,
  buildEventsByOccurrenceIndex,
  canReleaseUncertainJoinOnExplicitRefresh as canReleaseUncertainJoinHelper,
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
  isPendingBookingReconcileConfirmed as isPendingBookingReconcileConfirmedHelper,
  isProviderCalendarReadyInList,
  isRefutedJoinIdInMap,
  isUpcomingWindowCoveringOccurrence as isUpcomingWindowCoveringOccurrenceHelper,
  MEETINGS_MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE,
  MEETINGS_MAX_TRACKED_OCCURRENCES,
  MEETINGS_MAX_UPCOMING_EVENTS_PER_PAGE,
  MEETINGS_MAX_UPCOMING_PAGES,
  MEETINGS_RETAINED_GRANT_LINK_TTL_MS,
  needsSkipSeriesTargetedRevisit as needsSkipSeriesTargetedRevisitHelper,
  normalizedOccurrenceKey as normalizeOccurrenceKeyHelper,
  promoteJoinedBookingsForActiveJoin,
  promoteJoinedEventsForTargetKey,
  removeRefutedJoinId,
  resolveOccurrenceDisplayMetaFromMaps,
  resolveOriginTargetForRecoveredJoin as resolveOriginTargetForRecoveredJoinHelper,
  resolvePendingJoinReconcile as resolvePendingJoinReconcileHelper,
  resolveValidatedJoinUpdate as resolveValidatedJoinUpdateHelper,
  sanitizeProvidersForNewerGrants,
  upsertBookingInList,
  type AffirmativeBookingMatch,
  type ConfirmedJoinMatch,
  type JoinDisplayMeta,
  type LastJoinTarget,
  type ObservedAffirmativeEntry,
  type ObservedAffirmativeSource,
  type PendingBookingReconcile,
  type PendingUncertainJoin,
  type RetainedGrantLinkEntry,
  type UpcomingCursorDecision
} from '../core/MeetingsBookingHelpers';
import type { ClientModel } from './ClientModel';
import { MeetingWaitStore, type MeetingWaitHandle, type MeetingWaitSnapshot } from './MeetingWaitStore';

interface JoinCardIdentity {
  readonly ownerKey: string;
  readonly attemptId: number;
}

interface OccurrenceBookingTarget {
  readonly provider: string;
  readonly eventId: string;
}

interface PendingJoinedDetail {
  readonly provider: string;
  readonly eventId: string;
  readonly joinId: string;
  readonly joinIdMatchesState: boolean;
  readonly start?: string;
  readonly end?: string;
  readonly pageFrom?: string;
}

type MeetingsErrorLane = '' | 'refresh' | 'loadMore' | 'grant' | 'join' | 'poll' | 'booking';

interface RevisitProvidersApplyResult {
  readonly changed: boolean;
  readonly becameReady: boolean;
}

interface MeetingsRefreshOptions {
  readonly preserveError: boolean;
  readonly acknowledgeUnconfirmedNotice: boolean;
  readonly isReadyFollowUp: boolean;
  readonly forceHydratePendingDetail: boolean;
}

@ObservedV2
export class MeetingsBookingModel {
  static readonly MAX_UPCOMING_PAGES: number = MEETINGS_MAX_UPCOMING_PAGES;
  private static readonly MAX_UPCOMING_EVENTS_PER_PAGE: number = MEETINGS_MAX_UPCOMING_EVENTS_PER_PAGE;
  private static readonly MAX_TRACKED_OCCURRENCES: number = MEETINGS_MAX_TRACKED_OCCURRENCES;
  private static readonly MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE: number = MEETINGS_MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE;
  private static readonly RETAINED_GRANT_LINK_TTL_MS: number = MEETINGS_RETAINED_GRANT_LINK_TTL_MS;
  @Trace hiddenByError: boolean = false;
  @Trace providers: MeetingProviderView[] = [];
  @Trace events: MeetingOccurrenceView[] = [];
  @Trace bookings: MeetingBookingView[] = [];
  @Trace until: string = '';
  @Trace upcomingWindowTruncated: boolean = false;
  @Trace loading: boolean = false;
  @Trace loadingMore: boolean = false;
  @Trace submittingJoin: boolean = false;
  @Trace submittingBooking: boolean = false;
  @Trace mutatingBookingId: string = '';
  @Trace reconcileRequired: boolean = false;
  @Trace joinReconcileRequired: boolean = false;
  @Trace joinReconcileProviderUnavailable: boolean = false;
  @Trace joinReconcileCalendarSaturated: boolean = false;
  @Trace joinReconcileCalendarUnavailable: boolean = false;
  @Trace joinReconcileBookingsUnavailable: boolean = false;
  @Trace joinReconcileDetailUnavailable: boolean = false;
  // Set when an ambiguous/malformed join is retained or released without confirmation.
  // Cleared by dismissJoinUnconfirmedNotice(), a new submitJoin(), cancelActiveJoin(),
  // reset(), suspendForHide() when !keepJoin, auth-hide errors, confirmed join reconciliation,
  // or a current committed non-reconciling explicit refresh() with valid /upcoming and /bookings.
  @Trace joinUnconfirmedNotice: boolean = false;
  @Trace cancellingJoin: boolean = false;
  @Trace waitRecovery: 'idle' | 'checking' | 'unconfirmed' = 'idle';
  @Trace waitStorageFailed: boolean = false;
  private waitStore: MeetingWaitStore | undefined;
  private activeJoinWaitRev: number | undefined;
  @Trace activeJoin: MeetingJoinView | null = null;
  @Trace activeJoinLabel: string = '';
  @Trace activeJoinPrivate: boolean = false;
  @Trace activeJoinAttemptId: number = 0;
  @Trace activeJoinCancelLate: boolean = false;
  @Trace retryTargetRevision: number = 0;
  @Trace lastGrantLink: string = '';
  @Trace errorText: string = '';
  @Trace lastErrorCode: MeetingsErrorCodeValue | '' = '';
  @Trace bookingsLoaded: boolean = false;
  @Trace bookingsSnapshotCurrent: boolean = false;
  @Trace upcomingSnapshotCurrent: boolean = false;
  @Trace providersSnapshotCurrent: boolean = false;
  @Trace ruleBookingsCurrent: boolean = true;
  @Trace dataRevision: number = 0;
  @Trace collectionRevision: number = 0;
  private refreshSerial: number = 0;
  private loadMoreSerial: number = 0;
  private joinSerial: number = 0;
  private bookingSerial: number = 0;
  private grantSerial: number = 0;
  private pollSerial: number = 0;
  private activePollPromise: Promise<MeetingJoinView | null> | null = null;
  private activePollKey: string = '';
  private activePollSeq: number = 0;
  private activePollExplicitRepair: boolean = false;
  private readonly joinCardIdentities: WeakMap<MeetingJoinView, JoinCardIdentity> = new WeakMap();
  private joinDetailSerial: number = 0;
  private activeJoinConfirmedSeq: number = 0;
  private authEpoch: number = 0;
  private cachedBookingsRef: readonly MeetingBookingView[] = [];
  private cachedBookingsById: Map<string, MeetingBookingView> = new Map<string, MeetingBookingView>();
  private cachedBookingsByOccRef: readonly MeetingBookingView[] = [];
  private cachedBookingsByOcc: Map<string, MeetingBookingView[]> = new Map<string, MeetingBookingView[]>();
  private cachedEventsRef: readonly MeetingOccurrenceView[] = [];
  private cachedEventsByOcc: Map<string, MeetingOccurrenceView> = new Map<string, MeetingOccurrenceView>();
  private occurrencePageFrom: Map<string, string> = new Map<string, string>();
  private pendingJoinedDetail: PendingJoinedDetail | null = null;

  bookingsByIdMap(): Map<string, MeetingBookingView> {
    void this.collectionRevision;
    if (this.cachedBookingsRef !== this.bookings) {
      this.cachedBookingsRef = this.bookings;
      this.cachedBookingsById = indexBookingsById(this.bookings);
    }
    return this.cachedBookingsById;
  }

  bookingsByOccurrenceMap(): Map<string, MeetingBookingView[]> {
    void this.collectionRevision;
    if (this.cachedBookingsByOccRef !== this.bookings) {
      this.cachedBookingsByOccRef = this.bookings;
      this.cachedBookingsByOcc = indexBookingsByOccurrence(this.bookings);
    }
    return this.cachedBookingsByOcc;
  }

  eventsByOccurrenceMap(): Map<string, MeetingOccurrenceView> {
    void this.collectionRevision;
    if (this.cachedEventsRef !== this.events) {
      this.cachedEventsRef = this.events;
      this.cachedEventsByOcc = buildEventsByOccurrenceIndex(this.events);
    }
    return this.cachedEventsByOcc;
  }
  // Defensive commit-time fallback if a join transition resolves while an earlier refresh finishes without supersession.
  private joinTransitionRevision: number = 0;
  private bookingsStaleRevision: number = 0;
  private upcomingPages: number = 0;
  private lastJoinTarget: LastJoinTarget | null = null;
  private activeJoinEventTarget: LastJoinTarget | null = null;
  private activeJoinOriginTarget: LastJoinTarget | null = null;
  private observedAffirmativeOccurrences: Map<string, ObservedAffirmativeEntry> = new Map<string, ObservedAffirmativeEntry>();
  private occurrenceJoinRevision: Map<string, number> = new Map<string, number>();
  private unconfirmedBookingOccurrences: Set<string> = new Set<string>();
  private refutedJoinIds: Map<string, Set<string>> = new Map<string, Set<string>>();
  @Trace private refutedJoinRevision: number = 0;
  private retainedGrantLinksByProvider: Map<string, RetainedGrantLinkEntry> = new Map<string, RetainedGrantLinkEntry>();
  private grantLinkVersion: number = 0;
  private providerReadSeq: number = 0;
  private providerPublishedSeq: number = 0;
  private providersSnapshotObtainedAtMs: number = 0;
  private paginationProviderStatus: Map<string, MeetingCalendarAccessValue> = new Map<string, MeetingCalendarAccessValue>();
  private paginationOmittedReadyProviders: Set<string> = new Set<string>();
  private occurrenceRevSeq: number = 0;
  private affirmativeObsSeq: number = 0;
  private pendingUncertainJoin: PendingUncertainJoin | null = null;
  private pendingBookingReconcile: PendingBookingReconcile | null = null;
  private needsPostCancelReconcileRefresh: boolean = false;
  private suspended: boolean = false;
  private ownerKey: string = '';
  private errorOwnerLane: MeetingsErrorLane = '';
  private errorRevision: number = 0;

  isAvailable(model: ClientModel): boolean {
    return model.connected && !model.demo && isMeetingsJoinSupported(model.features) && !this.hiddenByError;
  }

  isBookingBusy(): boolean {
    return this.submittingBooking || this.mutatingBookingId !== '';
  }

  canMutateBookings(): boolean {
    return !this.isBookingBusy() && !this.reconcileRequired;
  }

  canLoadMoreUpcoming(): boolean {
    return this.upcomingSnapshotCurrent &&
      isStrictRfc3339Timestamp(this.until) &&
      !this.loading &&
      !this.loadingMore &&
      this.upcomingPages < MeetingsBookingModel.MAX_UPCOMING_PAGES;
  }

  isJoinBusy(): boolean {
    return this.submittingJoin || this.cancellingJoin;
  }

  hasPendingOrWaitingJoin(): boolean {
    return this.submittingJoin || this.cancellingJoin || this.activeJoin?.state === 'waiting' || this.joinReconcileRequired;
  }

  hasPendingOperation(): boolean {
    return this.hasPendingOrWaitingJoin() || this.isBookingBusy() || this.reconcileRequired;
  }

  resumeFromHide(): void {
    this.suspended = false;
  }

  currentErrorRevision(): number {
    return this.errorRevision;
  }

  private setLaneError(lane: MeetingsErrorLane, code: MeetingsErrorCodeValue | '', text: string = ''): void {
    this.errorOwnerLane = code === '' && text === '' ? '' : lane;
    this.lastErrorCode = code;
    this.errorText = text;
    this.errorRevision += 1;
  }

  private clearLaneError(lane: MeetingsErrorLane): void {
    if (this.errorOwnerLane === '' || this.errorOwnerLane === lane) {
      if (this.lastErrorCode !== '' || this.errorText !== '' || this.errorOwnerLane !== '') {
        this.errorOwnerLane = '';
        this.lastErrorCode = '';
        this.errorText = '';
        this.errorRevision += 1;
      }
    }
  }

  private clearAllErrors(): void {
    if (this.lastErrorCode !== '' || this.errorText !== '' || this.errorOwnerLane !== '') {
      this.errorOwnerLane = '';
      this.lastErrorCode = '';
      this.errorText = '';
      this.errorRevision += 1;
    }
  }

  reportGrantOpenFailed(expectedErrorRevision?: number): void {
    if (expectedErrorRevision !== undefined && this.errorRevision !== expectedErrorRevision && this.lastErrorCode !== '') {
      return;
    }
    this.setLaneError('grant', 'calendar_grant_unavailable', '');
    this.dataRevision += 1;
  }

  canStartJoin(): boolean {
    return this.waitRecovery === 'idle' && !this.isJoinBusy() && !this.joinReconcileRequired && this.activeJoin?.state !== 'waiting';
  }

  private hasAffirmativeOccurrenceJoin(
    provider: string,
    eventId: string,
    checkEvents: boolean,
    checkBookings: boolean
  ): boolean {
    return hasAffirmativeOccurrenceJoinInMaps(
      provider,
      eventId,
      checkEvents,
      checkBookings,
      this.eventsByOccurrenceMap(),
      this.bookingsByOccurrenceMap(),
      this.refutedJoinIds
    );
  }

  private normalizedOccurrenceKey(provider: string, eventId: string): string {
    return normalizeOccurrenceKeyHelper(provider, eventId);
  }

  private getOccurrenceJoinRevision(key: string): number {
    return this.occurrenceJoinRevision.get(key) || 0;
  }

  private protectedOccurrenceKeys(): Set<string> {
    const keys: Set<string> = new Set<string>();
    const targets: readonly (LastJoinTarget | null)[] = [
      this.activeJoinOriginTarget,
      this.lastJoinTarget,
      this.activeJoinEventTarget,
      this.currentJoinEventTarget()
    ];
    for (let i = 0; i < targets.length; i += 1) {
      const t = targets[i];
      if (t !== null && t.eventId !== '') {
        const key = this.normalizedOccurrenceKey(t.provider, t.eventId);
        if (key !== '') keys.add(key);
      }
    }
    if (this.pendingUncertainJoin !== null && this.pendingUncertainJoin.eventId !== '') {
      const key = this.normalizedOccurrenceKey(this.pendingUncertainJoin.provider, this.pendingUncertainJoin.eventId);
      if (key !== '') keys.add(key);
    }
    return keys;
  }

  private enforceMapLimit<V>(map: Map<string, V>, maxSize: number): void {
    if (map.size <= maxSize) return;
    // Only rebuilt on overflow (> maxSize); keeping up to 5 protected keys above maxSize is bounded and intentional.
    const toDelete = computeEvictionKeysForMapLimit(Array.from(map.keys()), maxSize, this.protectedOccurrenceKeys());
    for (let i = 0; i < toDelete.length; i += 1) {
      map.delete(toDelete[i]);
    }
  }

  private bumpOccurrenceJoinRevision(provider: string, eventId: string): void {
    const key = this.normalizedOccurrenceKey(provider, eventId);
    if (key === '') return;
    this.occurrenceRevSeq += 1;
    // Delete-then-set refreshes insertion order for true LRU eviction.
    this.occurrenceJoinRevision.delete(key);
    this.occurrenceJoinRevision.set(key, this.occurrenceRevSeq);
    this.enforceMapLimit(this.occurrenceJoinRevision, MeetingsBookingModel.MAX_TRACKED_OCCURRENCES);
  }

  private setObservedAffirmativeOccurrence(
    provider: string,
    eventId: string,
    joinId: string,
    source?: ObservedAffirmativeSource
  ): void {
    const key = this.normalizedOccurrenceKey(provider, eventId);
    if (key === '') return;
    const cleanJoinId = joinId.trim();
    const resolvedSource: ObservedAffirmativeSource = source !== undefined
      ? source
      : (cleanJoinId !== '' ? 'confirmed' : 'event');
    this.affirmativeObsSeq += 1;
    this.observedAffirmativeOccurrences.delete(key);
    this.observedAffirmativeOccurrences.set(key, {
      joinId: cleanJoinId,
      obsSeq: this.affirmativeObsSeq,
      source: resolvedSource
    });
    if (resolvedSource === 'confirmed' && cleanJoinId !== '') {
      this.clearRefutedJoinId(provider, eventId, cleanJoinId);
    }
    this.enforceMapLimit(this.observedAffirmativeOccurrences, MeetingsBookingModel.MAX_TRACKED_OCCURRENCES);
  }

  private recordRefutedJoinId(provider: string, eventId: string, joinId: string): void {
    const key = this.normalizedOccurrenceKey(provider, eventId);
    if (key === '') return;
    const refutedSet = addBoundedRefutedJoinId(
      this.refutedJoinIds.get(key),
      joinId,
      MeetingsBookingModel.MAX_REFUTED_JOIN_IDS_PER_OCCURRENCE
    );
    if (refutedSet === null) return;
    this.refutedJoinIds.delete(key);
    this.refutedJoinIds.set(key, refutedSet);
    this.enforceMapLimit(this.refutedJoinIds, MeetingsBookingModel.MAX_TRACKED_OCCURRENCES);
    this.refutedJoinRevision += 1;
  }

  private clearRefutedJoinId(provider: string, eventId: string, joinId: string): void {
    this.clearRefutedJoinIdByKey(this.normalizedOccurrenceKey(provider, eventId), joinId);
  }

  private clearRefutedJoinIdByKey(key: string, joinId: string): void {
    if (key === '') return;
    const result = removeRefutedJoinId(this.refutedJoinIds.get(key), joinId);
    if (!result.changed) return;
    if (result.next === null) {
      this.refutedJoinIds.delete(key);
    } else {
      this.refutedJoinIds.set(key, result.next);
    }
    this.refutedJoinRevision += 1;
  }

  private isLiveRequestedBookingJoin(
    provider: string,
    eventId: string,
    next: MeetingBookingOccurrenceView
  ): boolean {
    return isLiveRequestedBookingJoinInMap(this.refutedJoinIds, provider, eventId, next);
  }

  private isRefutedJoinId(provider: string, eventId: string, joinId: string): boolean {
    return isRefutedJoinIdInMap(this.refutedJoinIds, provider, eventId, joinId);
  }

  effectiveBookingJoinStatusKey(booking: MeetingBookingView): string {
    void this.refutedJoinRevision;
    void this.collectionRevision;
    if (!booking.next) return '';
    if (booking.next.joinState !== '') {
      return meetingJoinStatusStringKey(booking.next.joinState, booking.next.joinId);
    }
    if (booking.next.joinId !== '' &&
      booking.next.eventId !== '' &&
      this.isRefutedJoinId(booking.provider, booking.next.eventId, booking.next.joinId)) {
      return '';
    }
    return meetingJoinStatusStringKey('', booking.next.joinId);
  }

  private addUnconfirmedBookingOccurrence(provider: string, eventId: string): void {
    const key = this.normalizedOccurrenceKey(provider, eventId);
    if (key === '') return;
    this.unconfirmedBookingOccurrences.delete(key);
    this.unconfirmedBookingOccurrences.add(key);
    while (this.unconfirmedBookingOccurrences.size > MeetingsBookingModel.MAX_TRACKED_OCCURRENCES) {
      const oldest = this.unconfirmedBookingOccurrences.values().next();
      if (oldest.done) break;
      this.unconfirmedBookingOccurrences.delete(oldest.value);
    }
  }

  private hasCompetingObservedAffirmativeJoin(
    provider: string,
    eventId: string,
    joinId: string,
    submitStartObsSeq?: number
  ): boolean {
    const key = this.normalizedOccurrenceKey(provider, eventId);
    if (key === '') return false;
    const cleanJoinId = joinId.trim();
    const bMatch = this.findAffirmativeBookingMatch(provider, eventId, cleanJoinId, false);
    if (bMatch !== null && bMatch.joinId !== '' && bMatch.joinId !== cleanJoinId) {
      return true;
    }
    const stored = this.observedAffirmativeOccurrences.get(key);
    if (stored === undefined) return false;
    if (stored.joinId !== '') {
      return stored.joinId !== cleanJoinId;
    }
    // Unknown-ID affirmative evidence (`stored.joinId === ''`) competes with any empty-ID
    // terminal result or with a submission that started before this observation was recorded.
    return cleanJoinId === '' || (submitStartObsSeq !== undefined && stored.obsSeq > submitStartObsSeq);
  }

  private hasConfirmedCompetingJoinId(provider: string, eventId: string, joinId: string): boolean {
    const key = this.normalizedOccurrenceKey(provider, eventId);
    if (key === '') return false;
    const cleanJoinId = joinId.trim();
    const bMatch = this.findAffirmativeBookingMatch(provider, eventId, cleanJoinId, true);
    if (bMatch !== null && bMatch.joinId !== '' && bMatch.joinId !== cleanJoinId) {
      return true;
    }
    const stored = this.observedAffirmativeOccurrences.get(key);
    return stored !== undefined &&
      stored.source === 'confirmed' &&
      stored.joinId !== '' &&
      stored.joinId !== cleanJoinId;
  }

  private deleteObservedAffirmativeOccurrence(
    provider: string,
    eventId: string,
    expectedJoinId: string = '',
    submitStartObsSeq?: number
  ): void {
    const key = this.normalizedOccurrenceKey(provider, eventId);
    if (key === '') return;
    const cleanExpected = expectedJoinId.trim();
    const stored = this.observedAffirmativeOccurrences.get(key);
    const bMatch = this.findAffirmativeBookingMatch(provider, eventId, cleanExpected, false);
    if (bMatch !== null && bMatch.joinId !== '' && bMatch.joinId !== cleanExpected) {
      // Promote only when stored is missing or matches the terminating joinId; never overwrite a third joinId.
      if (stored === undefined || stored.joinId === cleanExpected) {
        this.setObservedAffirmativeOccurrence(
          provider,
          eventId,
          bMatch.joinId,
          bMatch.confirmed ? 'confirmed' : 'requested'
        );
      }
      return;
    }
    if (this.hasCompetingObservedAffirmativeJoin(provider, eventId, expectedJoinId, submitStartObsSeq)) {
      // Preserve affirmative evidence belonging to a different or uncorrelated live join.
      return;
    }
    this.observedAffirmativeOccurrences.delete(key);
  }

  private settleObservedAffirmativeForJoinTransition(
    provider: string,
    eventId: string,
    joinId: string,
    state: MeetingJoinStateValue | '',
    submitStartObsSeq?: number
  ): void {
    this.bumpOccurrenceJoinRevision(provider, eventId);
    if (state === 'waiting' || state === 'joined') {
      this.setObservedAffirmativeOccurrence(provider, eventId, joinId);
    } else {
      this.deleteObservedAffirmativeOccurrence(provider, eventId, joinId, submitStartObsSeq);
    }
  }

  private settleAndPropagateJoinTransition(
    target: LastJoinTarget | null,
    joinId: string,
    nextState: MeetingJoinStateValue | '',
    submitStartObsSeq?: number
  ): boolean {
    const isTerminal = nextState !== 'waiting' && nextState !== 'joined';
    const hasOcc = target !== null && target.eventId !== '';
    // Only `submitJoin()` passes `submitStartObsSeq`: once a join has a confirmed non-empty `joinId`,
    // `/upcoming`'s ID-less `waiting` reflects that join itself unless a distinct `joinId` is observed.
    const competing = isTerminal && hasOcc &&
      this.hasCompetingObservedAffirmativeJoin(target.provider, target.eventId, joinId, submitStartObsSeq);
    if (hasOcc) {
      if ((nextState === 'failed' || nextState === 'cancelled') && joinId.trim() !== '') {
        this.recordRefutedJoinId(target.provider, target.eventId, joinId);
      }
      this.settleObservedAffirmativeForJoinTransition(target.provider, target.eventId, joinId, nextState, submitStartObsSeq);
    }
    const eventsChanged = competing ? false : this.applyJoinStateToEvents(target, nextState);
    // When competing affirmative evidence exists, only update booking rows explicitly matching this joinId.
    const bookingTarget: LastJoinTarget | null = competing ? null : target;
    const bookingsChanged = (bookingTarget !== null || joinId.trim() !== '')
      ? this.applyJoinStateToBookings(bookingTarget, joinId, nextState)
      : false;
    if (eventsChanged || bookingsChanged) {
      this.collectionRevision += 1;
    }
    return competing;
  }

  private clearObservedAffirmativeState(): void {
    this.observedAffirmativeOccurrences.clear();
    this.occurrenceJoinRevision.clear();
    if (this.refutedJoinIds.size > 0) {
      this.refutedJoinIds.clear();
      this.refutedJoinRevision += 1;
    }
    // Do NOT reset occurrenceRevSeq or affirmativeObsSeq so retained ops across suspendForHide() cannot hit ABA.
  }

  private hasObservedAffirmativeOccurrence(provider: string, eventId: string): boolean {
    void this.collectionRevision;
    if (this.observedAffirmativeOccurrences.size === 0) return false;
    const key = this.normalizedOccurrenceKey(provider, eventId);
    return key !== '' && this.observedAffirmativeOccurrences.has(key);
  }

  private reconcileObservedAffirmativeFromEvents(
    readyEvents: readonly MeetingOccurrenceView[],
    startOccRevs: Map<string, number>,
    allowClearEventOnly: boolean
  ): boolean {
    const activeEventTarget = this.currentJoinEventTarget();
    const protectedJoinedKey =
      (this.activeJoin !== null && this.activeJoin.state === 'joined' &&
        activeEventTarget !== null && activeEventTarget.eventId !== '')
        ? this.normalizedOccurrenceKey(activeEventTarget.provider, activeEventTarget.eventId)
        : '';
    let changed = false;
    for (let i = 0; i < readyEvents.length; i += 1) {
      const ev = readyEvents[i];
      const key = this.normalizedOccurrenceKey(ev.provider, ev.eventId);
      if (key === '') continue;
      if ((startOccRevs.get(key) || 0) !== this.getOccurrenceJoinRevision(key)) continue;
      if (ev.joinState === 'waiting' || ev.joinState === 'joined') {
        if (!this.observedAffirmativeOccurrences.has(key)) {
          this.affirmativeObsSeq += 1;
          this.observedAffirmativeOccurrences.set(key, { joinId: '', obsSeq: this.affirmativeObsSeq, source: 'event' });
          this.enforceMapLimit(this.observedAffirmativeOccurrences, MeetingsBookingModel.MAX_TRACKED_OCCURRENCES);
          changed = true;
        }
      } else if (allowClearEventOnly) {
        // Keep confirmed active joined observations (including ID-less cards) across lagging '' snapshots;
        // explicit terminal states (`failed`/`cancelled`) still clear them.
        if (key === protectedJoinedKey && ev.joinState === '') {
          continue;
        }
        const stored = this.observedAffirmativeOccurrences.get(key);
        if (stored !== undefined && stored.joinId === '' &&
          !this.hasAffirmativeOccurrenceJoin(ev.provider, ev.eventId, false, true)) {
          this.observedAffirmativeOccurrences.delete(key);
          changed = true;
        }
      }
    }
    return changed;
  }

  private reconcileObservedAffirmativeOnRefresh(
    upcoming: MeetingsUpcomingView | null,
    readyUpcomingEvents: readonly MeetingOccurrenceView[],
    committedBookings: readonly MeetingBookingView[],
    bookingsFresh: boolean,
    startOccRevs: Map<string, number>
  ): void {
    const confirmedInBookings: Map<string, string> = new Map<string, string>();
    const requestedOnlyInBookings: Map<string, string> = new Map<string, string>();
    if (bookingsFresh) {
      for (let i = 0; i < committedBookings.length; i += 1) {
        const b = committedBookings[i];
        const next = b.next;
        if (next === null) continue;
        const key = this.normalizedOccurrenceKey(b.provider, next.eventId);
        if (key === '') continue;
        if ((startOccRevs.get(key) || 0) !== this.getOccurrenceJoinRevision(key)) continue;
        if (next.joinState === 'waiting' || next.joinState === 'joined') {
          const prevJoinId = confirmedInBookings.get(key);
          if (prevJoinId === undefined || (prevJoinId === '' && next.joinId !== '')) {
            confirmedInBookings.set(key, next.joinId);
          }
        } else if (this.isLiveRequestedBookingJoin(b.provider, next.eventId, next)) {
          if (!requestedOnlyInBookings.has(key)) {
            requestedOnlyInBookings.set(key, next.joinId);
          }
        }
      }
    }
    const affirmativeInEvents: Set<string> = new Set<string>();
    const nonAffirmativeInEvents: Set<string> = new Set<string>();
    if (upcoming !== null) {
      this.reconcileObservedAffirmativeFromEvents(readyUpcomingEvents, startOccRevs, false);
      for (let i = 0; i < readyUpcomingEvents.length; i += 1) {
        const ev = readyUpcomingEvents[i];
        const key = this.normalizedOccurrenceKey(ev.provider, ev.eventId);
        if (key === '') continue;
        if ((startOccRevs.get(key) || 0) !== this.getOccurrenceJoinRevision(key)) continue;
        if (ev.joinState === 'waiting' || ev.joinState === 'joined') {
          affirmativeInEvents.add(key);
        } else {
          nonAffirmativeInEvents.add(key);
        }
      }
    }
    confirmedInBookings.forEach((joinId: string, key: string) => {
      if (joinId !== '') {
        this.clearRefutedJoinIdByKey(key, joinId);
      }
      const prev = this.observedAffirmativeOccurrences.get(key);
      const nextSource: ObservedAffirmativeSource = joinId !== '' ? 'confirmed' : 'event';
      if (prev === undefined ||
        (joinId !== '' && (prev.joinId !== joinId || prev.source !== 'confirmed')) ||
        (joinId === '' && prev.source === 'requested')) {
        this.affirmativeObsSeq += 1;
        this.observedAffirmativeOccurrences.delete(key);
        this.observedAffirmativeOccurrences.set(key, {
          joinId: joinId,
          obsSeq: this.affirmativeObsSeq,
          source: nextSource
        });
        this.enforceMapLimit(this.observedAffirmativeOccurrences, MeetingsBookingModel.MAX_TRACKED_OCCURRENCES);
      }
    });
    // Requested-only booking join_ids must never overwrite an occurrence's affirmative waiting/joined state.
    requestedOnlyInBookings.forEach((joinId: string, key: string) => {
      if (affirmativeInEvents.has(key) || confirmedInBookings.has(key)) return;
      const prev = this.observedAffirmativeOccurrences.get(key);
      if (prev === undefined) {
        this.affirmativeObsSeq += 1;
        this.observedAffirmativeOccurrences.set(key, {
          joinId: joinId,
          obsSeq: this.affirmativeObsSeq,
          source: 'requested'
        });
        this.enforceMapLimit(this.observedAffirmativeOccurrences, MeetingsBookingModel.MAX_TRACKED_OCCURRENCES);
      }
    });
    const protectedKeys = this.protectedOccurrenceKeys();
    const activeEventTarget = this.currentJoinEventTarget();
    const protectedActiveKey =
      (this.activeJoin !== null && (this.activeJoin.state === 'waiting' || this.activeJoin.state === 'joined') &&
        activeEventTarget !== null && activeEventTarget.eventId !== '')
        ? this.normalizedOccurrenceKey(activeEventTarget.provider, activeEventTarget.eventId)
        : '';
    if (upcoming !== null) {
      const toDelete: string[] = [];
      this.observedAffirmativeOccurrences.forEach((stored: ObservedAffirmativeEntry, key: string) => {
        if ((startOccRevs.get(key) || 0) !== this.getOccurrenceJoinRevision(key)) return;
        if (confirmedInBookings.has(key) || requestedOnlyInBookings.has(key) || affirmativeInEvents.has(key)) return;
        // Preserve live activeJoin marks when absent from page-1 events; keep confirmed active `joined`
        // occurrences guarded against lagging non-affirmative snapshots until authoritative settlement.
        if (key === protectedActiveKey &&
          (this.activeJoin?.state === 'joined' || !nonAffirmativeInEvents.has(key))) {
          return;
        }
        if (stored.joinId === '') {
          if (nonAffirmativeInEvents.has(key)) {
            toDelete.push(key);
          }
        } else if (bookingsFresh) {
          toDelete.push(key);
        }
      });
      for (let i = 0; i < toDelete.length; i += 1) {
        this.observedAffirmativeOccurrences.delete(toDelete[i]);
      }
    }
    if (upcoming !== null && bookingsFresh) {
      const liveKeys: Set<string> = new Set<string>();
      for (let i = 0; i < readyUpcomingEvents.length; i += 1) {
        const key = this.normalizedOccurrenceKey(readyUpcomingEvents[i].provider, readyUpcomingEvents[i].eventId);
        if (key !== '') liveKeys.add(key);
      }
      for (let i = 0; i < committedBookings.length; i += 1) {
        const next = committedBookings[i].next;
        if (next !== null) {
          const key = this.normalizedOccurrenceKey(committedBookings[i].provider, next.eventId);
          if (key !== '') liveKeys.add(key);
        }
      }
      this.observedAffirmativeOccurrences.forEach((_v: ObservedAffirmativeEntry, key: string) => liveKeys.add(key));
      protectedKeys.forEach((key: string) => liveKeys.add(key));
      const staleRevs: string[] = [];
      this.occurrenceJoinRevision.forEach((rev: number, key: string) => {
        if (!liveKeys.has(key) && (startOccRevs.get(key) || 0) === rev) {
          staleRevs.push(key);
        }
      });
      for (let i = 0; i < staleRevs.length; i += 1) {
        this.occurrenceJoinRevision.delete(staleRevs[i]);
      }
    }
  }

  private findAffirmativeBookingMatch(
    provider: string,
    eventId: string,
    excludeJoinId: string = '',
    confirmedOnly: boolean = false
  ): AffirmativeBookingMatch | null {
    const activeJoinId = excludeJoinId !== '' ? excludeJoinId : (this.activeJoin?.joinId || '');
    return findAffirmativeBookingMatchInMap(
      provider,
      eventId,
      this.bookingsByOccurrenceMap(),
      this.refutedJoinIds,
      activeJoinId,
      confirmedOnly
    );
  }

  canStartOccurrenceJoin(provider: string, eventId: string): boolean {
    // Only full refresh() sets loading (15s pollActiveJoin does not), matching booking-action mutation gating.
    if (this.loading || !this.canStartJoin() || !this.upcomingSnapshotCurrent || !this.providersSnapshotCurrent) {
      return false;
    }
    const cleanProvider = (provider || '').trim();
    if (!this.isProviderCalendarReady(this.providers, cleanProvider)) {
      return false;
    }
    const key = this.normalizedOccurrenceKey(provider, eventId);
    if (key === '') return false;
    if (this.activeJoin !== null && this.activeJoin.state === 'joined') {
      const activeTarget = this.currentJoinEventTarget();
      if (activeTarget !== null && activeTarget.eventId !== '' &&
        this.normalizedOccurrenceKey(activeTarget.provider, activeTarget.eventId) === key) {
        return false;
      }
    }
    if (this.hasObservedAffirmativeOccurrence(provider, eventId)) return false;
    if (!this.eventsByOccurrenceMap().has(key)) return false;
    return !this.hasAffirmativeOccurrenceJoin(provider, eventId, true, true);
  }

  private clearJoinUnconfirmedState(): void {
    this.joinUnconfirmedNotice = false;
    if (this.errorOwnerLane === 'join' && this.lastErrorCode === 'join_unconfirmed') {
      this.clearLaneError('join');
    }
  }

  dismissJoinUnconfirmedNotice(): void {
    if (!this.joinUnconfirmedNotice) return;
    this.clearJoinUnconfirmedState();
    this.dataRevision += 1;
  }

  canReleaseUnavailableJoinReconcile(): boolean {
    if (!this.joinReconcileRequired || this.pendingUncertainJoin === null) {
      return false;
    }
    if (this.isJoinBusy() || this.activeJoin?.state === 'waiting') {
      return false;
    }
    if (this.pendingUncertainJoin.eventId === '') {
      return this.joinReconcileBookingsUnavailable;
    }
    return this.joinReconcileProviderUnavailable ||
      this.joinReconcileCalendarSaturated ||
      this.joinReconcileCalendarUnavailable ||
      this.joinReconcileBookingsUnavailable ||
      this.joinReconcileDetailUnavailable;
  }

  acknowledgeUnavailableJoinReconcile(): void {
    if (!this.canReleaseUnavailableJoinReconcile() || this.pendingUncertainJoin === null) return;
    const pending = this.pendingUncertainJoin;
    if (pending.eventId !== '') {
      this.bumpOccurrenceJoinRevision(pending.provider, pending.eventId);
      const key = this.normalizedOccurrenceKey(pending.provider, pending.eventId);
      if (key !== '' && !this.observedAffirmativeOccurrences.has(key)) {
        this.setObservedAffirmativeOccurrence(pending.provider, pending.eventId, '', 'event');
      }
    }
    this.joinTransitionRevision += 1;
    this.joinReconcileRequired = false;
    this.joinReconcileProviderUnavailable = false;
    this.joinReconcileCalendarSaturated = false;
    this.joinReconcileCalendarUnavailable = false;
    this.joinReconcileBookingsUnavailable = false;
    this.joinReconcileDetailUnavailable = false;
    this.pendingUncertainJoin = null;
    this.joinUnconfirmedNotice = true;
    this.collectionRevision += 1;
    this.dataRevision += 1;
  }

  private setLastJoinTarget(next: LastJoinTarget | null): void {
    const prev = this.lastJoinTarget;
    const identityChanged = (prev === null) !== (next === null) ||
      (prev !== null && next !== null &&
        (prev.provider !== next.provider || prev.eventId !== next.eventId || prev.input !== next.input));
    this.lastJoinTarget = next;
    if (identityChanged) {
      this.retryTargetRevision += 1;
    }
  }

  hasRetryTarget(): boolean {
    void this.retryTargetRevision;
    void this.collectionRevision;
    const target = this.lastJoinTarget;
    if (target === null) return false;
    if (target.eventId !== '') {
      if (this.activeJoin?.state !== 'waiting') {
        if (this.hasObservedAffirmativeOccurrence(target.provider, target.eventId)) {
          return false;
        }
        if (this.hasAffirmativeOccurrenceJoin(
          target.provider,
          target.eventId,
          this.upcomingSnapshotCurrent,
          this.bookingsSnapshotCurrent
        )) {
          return false;
        }
      }
      return true;
    }
    return target.input !== '';
  }

  canRetryLastJoin(): boolean {
    if (!this.canStartJoin()) return false;
    if (!this.hasRetryTarget()) return false;
    const target = this.lastJoinTarget;
    if (!target) return false;
    if (target.eventId) {
      if (this.hasObservedAffirmativeOccurrence(target.provider, target.eventId)) return false;
      // Tolerate unavailable calendars for intentional retries while blocking affirmative live/requested joins.
      return !this.hasAffirmativeOccurrenceJoin(
        target.provider,
        target.eventId,
        this.upcomingSnapshotCurrent,
        this.bookingsSnapshotCurrent
      );
    }
    return target.input !== '';
  }

  canBookOccurrence(provider: string, eventId: string, repeat: MeetingBookingRepeatValue): boolean {
    if (!this.canMutateBookings() || !this.bookingsSnapshotCurrent || !this.upcomingSnapshotCurrent ||
      !this.providersSnapshotCurrent || this.loading) {
      return false;
    }
    const cleanProvider = (provider || '').trim();
    const cleanEventId = (eventId || '').trim();
    if (!cleanProvider || !cleanEventId) return false;
    if (!this.isProviderCalendarReady(this.providers, cleanProvider)) return false;
    const key = meetingOccurrenceKey(cleanProvider, cleanEventId);
    const ev = this.eventsByOccurrenceMap().get(key);
    if (!ev || ev.bookingId !== '') return false;
    if (this.unconfirmedBookingOccurrences.has(key)) return false;
    if (repeat === 'series' && !ev.repeating) return false;
    const occBookings = this.bookingsByOccurrenceMap().get(key);
    if (occBookings && occBookings.length > 0) return false;
    return true;
  }

  private scopeOwnerKey(model: ClientModel): string {
    return JSON.stringify([model.connectionGeneration(), model.scope(), model.profile?.hubId || '',
      model.pairingRevision?.() || 0, model.pairingStorageGeneration?.()]);
  }

  private stampActiveJoinCard(join: MeetingJoinView | null): void {
    if (!join) return;
    this.joinCardIdentities.set(join, { ownerKey: this.ownerKey, attemptId: this.activeJoinAttemptId });
  }

  private setActiveJoin(join: MeetingJoinView | null, bumpAttempt: boolean = false): void {
    this.activeJoin = join;
    if (!join || join.state !== 'waiting') this.activeJoinWaitRev = undefined;
    if (bumpAttempt) this.activeJoinAttemptId += 1;
    this.stampActiveJoinCard(join);
  }

  private fillJoinedRecordingId(candidate: MeetingJoinView | null, joinId: string): void {
    if (candidate === null || candidate.state !== 'joined' || candidate.recordingId === '' ||
      this.activeJoin === null || this.activeJoin.joinId !== joinId ||
      this.activeJoin.state !== 'joined' || this.activeJoin.recordingId !== '') {
      return;
    }
    this.setActiveJoin({
      provider: this.activeJoin.provider || candidate.provider,
      joinId: this.activeJoin.joinId,
      state: 'joined',
      recordingId: candidate.recordingId,
      reason: this.activeJoin.reason,
      message: this.activeJoin.message,
      giveUpAt: this.activeJoin.giveUpAt,
      retryable: false,
      action: 'none'
    });
    if (this.pendingJoinedDetail !== null && this.pendingJoinedDetail.joinId === joinId) {
      this.pendingJoinedDetail = null;
    }
    this.dataRevision += 1;
  }

  private clearSupersededWaitingJoin(nextRecovery: 'idle' | 'unconfirmed' = 'unconfirmed'): void {
    // A peer settled this wait or a newer receipt now owns the slot. The
    // old GET cannot recreate its card, clear the new wait or enable POST.
    this.activeJoin = null; this.activeJoinWaitRev = undefined;
    this.activeJoinLabel = ''; this.activeJoinPrivate = false; this.activeJoinCancelLate = false;
    this.activeJoinConfirmedSeq = 0; this.activeJoinOriginTarget = null; this.activeJoinEventTarget = null;
    this.pendingJoinedDetail = null; this.setLastJoinTarget(null);
    this.activeJoinAttemptId += 1; this.waitStorageFailed = false;
    this.waitRecovery = nextRecovery; this.dataRevision += 1;
  }

  private isWaitRevisionStale(model: ClientModel, expectedWaitRev?: number): boolean {
    if (expectedWaitRev === undefined) return false;
    const liveRev = MeetingWaitStore.revisionFor(model, this.waitStore);
    return liveRev !== undefined && liveRev !== expectedWaitRev;
  }

  ownsJoinCard(model: ClientModel, rendered: MeetingJoinView): boolean {
    const live = this.activeJoin;
    const currentOwner = this.scopeOwnerKey(model);
    if (!this.isAvailable(model) || this.suspended || this.ownerKey !== currentOwner || live === null || live.joinId === '') {
      return false;
    }
    const card = this.joinCardIdentities.get(rendered);
    if (!card || card.ownerKey !== currentOwner || card.attemptId !== this.activeJoinAttemptId) {
      return false;
    }
    return live.joinId === rendered.joinId && live.provider === rendered.provider &&
      live.state === rendered.state && live.recordingId === rendered.recordingId;
  }

  private recordJoinState(
    provider: string,
    joinId: string,
    waiting: boolean,
    expectedWaitRev?: number,
    model?: ClientModel
  ): void {
    const store = this.waitStore || (model ? MeetingWaitStore.capture(model) : undefined);
    if (!store || !joinId) return;
    if (waiting && !this.waitStore) this.waitStore = store;
    this.waitStorageFailed = false;
    const update = waiting
      ? store.remember({ provider: provider, joinId: joinId }, expectedWaitRev)
      : store.settle({ provider: provider, joinId: joinId });
    void update.catch((error: Object): void => {
      if (this.waitStore !== store) return;
      const msg = error instanceof Error ? error.message : '';
      if (waiting && (msg === 'request_updated' || msg === 'scope_retired')) {
        if (this.activeJoin?.joinId === joinId && this.activeJoin.provider === provider && this.activeJoin.state === 'waiting') {
          this.clearSupersededWaitingJoin();
        }
        return;
      }
      this.waitStorageFailed = true;
    });
  }

  private async repairWaitingJoin(status: MeetingJoinView, explicit: boolean, current: () => boolean): Promise<boolean> {
    const store = this.waitStore;
    if (!store || status.state !== 'waiting') return true;
    const deadline = status.giveUpAt || this.activeJoin?.giveUpAt || '';
    const expires = deadline ? parseStrictRfc3339Ms(deadline) : Number.POSITIVE_INFINITY;
    const live = (): boolean => current() && this.waitStore === store && !this.suspended;
    if (!(expires > Date.now())) return live();
    try {
      const result = await store.repair({ provider: status.provider, joinId: status.joinId }, explicit,
        (): boolean => live() && expires > Date.now());
      if (!live()) return false;
      if (result === 'replaced' && !(expires > Date.now())) return true;
      this.waitStorageFailed = result === 'pending';
      if (result === 'replaced') {
        this.clearSupersededWaitingJoin();
        return false;
      }
    } catch (error) {
      if (!live()) return false;
      const msg = error instanceof Error ? error.message : '';
      if (msg === 'request_updated' || msg === 'scope_retired') {
        this.clearSupersededWaitingJoin();
        return false;
      }
      this.waitStorageFailed = true;
    }
    return live();
  }

  // Calendar and booking lists cannot establish the result of a manual join. A failed
  // lookup keeps submission blocked and the existing Refresh action retries only the GET.
  private async restoreWaitingJoin(model: ClientModel, explicit: boolean): Promise<void> {
    if (explicit && !this.suspended && this.waitStorageFailed && this.activeJoin?.state === 'waiting') {
      await this.pollActiveJoin(model, true);
      return;
    }
    if (this.suspended || !this.isAvailable(model) || this.activeJoin || this.hasPendingOrWaitingJoin() ||
      this.waitRecovery === 'checking' || (this.waitStore && (this.waitRecovery !== 'unconfirmed' || !explicit))) return;
    const store = MeetingWaitStore.capture(model);
    if (!store) return;
    this.waitStore = store;
    this.waitRecovery = 'checking';
    this.waitStorageFailed = false;
    const owner = this.ownerKey, auth = this.authEpoch, serial = this.joinSerial;
    const gen = model.connectionGeneration(), scope = model.scope();
    const current = (): boolean => this.waitStore === store && this.authEpoch === auth && this.joinSerial === serial &&
      model.owns(gen, scope) && this.isAvailable(model) && !this.suspended &&
      owner === this.scopeOwnerKey(model) && this.ownerKey === owner;
    const settleAfterRevisionDrift = async (): Promise<void> => {
      let after: MeetingWaitHandle | null = null;
      try {
        after = await store.read();
      } catch (_) {
        if (current()) {
          this.waitStorageFailed = true;
          this.waitRecovery = 'unconfirmed';
        }
        return;
      }
      if (!current() || this.activeJoin !== null) return;
      this.waitStorageFailed = after ? store.needsRepair(after) : false;
      this.waitRecovery = after ? 'unconfirmed' : 'idle';
    };
    try {
      const initial = await store.readSnapshot();
      if (!current() || this.activeJoin !== null) return;
      const saved = initial.handle;
      const revBefore = initial.revision;
      if (!saved) {
        this.waitRecovery = 'idle';
        return;
      }
      if (store.receiptRevision() !== revBefore) {
        await settleAfterRevisionDrift();
        return;
      }
      this.waitStorageFailed = store.needsRepair(saved);
      try {
        const response = await model.repo().call(meetingsJoinPollPath(saved.joinId), 'GET', undefined, '', current);
        if (!current() || this.activeJoin !== null) return;
        const status = parseAuthoritativeMeetingJoin(response, saved.joinId, saved.provider);
        if (!status) {
          this.waitRecovery = 'unconfirmed';
          return;
        }
        // A second window may have stopped this wait or started another one
        // while the status read was in flight. Do not revive the old card.
        let latestSnapshot: MeetingWaitSnapshot;
        try {
          latestSnapshot = await store.readSnapshot();
        } catch (_) {
          if (current()) {
            this.waitStorageFailed = true;
            this.waitRecovery = 'unconfirmed';
          }
          return;
        }
        if (!current() || this.activeJoin !== null) return;
        const latest = latestSnapshot.handle;
        if (!latest || latest.joinId !== saved.joinId || latest.provider !== saved.provider) {
          this.waitRecovery = latest ? 'unconfirmed' : 'idle';
          return;
        }
        if (latestSnapshot.revision !== revBefore || store.receiptRevision() !== revBefore) {
          await settleAfterRevisionDrift();
          return;
        }
        if (this.waitStorageFailed && status.state === 'waiting') {
          const canRestore = (): boolean => current() && this.activeJoin === null && store.receiptRevision() === revBefore;
          const repaired = await this.repairWaitingJoin(status, explicit, canRestore);
          if (!repaired || !canRestore()) {
            if (current() && this.activeJoin === null && store.receiptRevision() !== revBefore) {
              await settleAfterRevisionDrift();
            } else if (current() && this.activeJoin === null && this.waitRecovery === 'checking') {
              this.waitRecovery = 'unconfirmed';
            }
            return;
          }
        }
        if (!current() || this.activeJoin !== null) return;
        if (store.receiptRevision() !== revBefore) {
          await settleAfterRevisionDrift();
          return;
        }
        this.activeJoinLabel = '';
        this.activeJoinPrivate = false;
        this.activeJoinCancelLate = false;
        this.activeJoinOriginTarget = null;
        this.activeJoinEventTarget = null;
        this.setLastJoinTarget(null);
        this.activeJoinWaitRev = status.state === 'waiting' ? revBefore : undefined;
        this.setActiveJoin(status, true);
        this.activeJoinConfirmedSeq = status.state === 'joined' ? ++this.joinDetailSerial : 0;
        if (status.state !== 'waiting') this.recordJoinState(saved.provider, saved.joinId, false, undefined, model);
        this.waitRecovery = 'idle';
        this.dataRevision += 1;
      } catch (error) {
        if (!current()) return;
        if (error instanceof HttpFailure && error.status === 404 &&
          decodeMeetingsErrorCode(error.code || '') === 'not_found') {
          this.recordJoinState(saved.provider, saved.joinId, false, undefined, model);
          this.waitRecovery = 'idle';
          return;
        }
        this.waitRecovery = 'unconfirmed';
        this.handleHttpError(error as Object, 'poll');
      }
    } catch (_) {
      if (current()) {
        this.waitStorageFailed = true;
        this.waitRecovery = 'unconfirmed';
      }
    }
  }

  private ownsCachedState(model: ClientModel): boolean {
    const nextOwner = this.scopeOwnerKey(model);
    if (this.ownerKey !== '' && this.ownerKey !== nextOwner) {
      this.reset();
      return false;
    }
    return this.ownerKey === nextOwner;
  }

  private ensureActionOwner(model: ClientModel): boolean {
    const nextOwner = this.scopeOwnerKey(model);
    if (this.ownerKey !== '' && this.ownerKey !== nextOwner) {
      this.reset();
      return false;
    }
    this.ownerKey = nextOwner;
    return true;
  }

  reset(): void {
    this.waitStore = undefined;
    this.waitStorageFailed = false;
    this.waitRecovery = 'idle';
    this.activeJoinWaitRev = undefined;
    this.refreshSerial += 1;
    this.loadMoreSerial += 1;
    this.joinSerial += 1;
    this.bookingSerial += 1;
    this.grantSerial += 1;
    this.pollSerial += 1;
    this.joinDetailSerial += 1;
    this.activePollPromise = null;
    this.activePollKey = '';
    this.activePollExplicitRepair = false;
    this.authEpoch += 1;
    this.joinTransitionRevision += 1;
    this.bookingsStaleRevision += 1;
    this.ownerKey = '';
    this.hiddenByError = false;
    this.providers = [];
    this.events = [];
    this.bookings = [];
    this.clearCollectionIndexes();
    this.clearObservedAffirmativeState();
    this.unconfirmedBookingOccurrences.clear();
    this.retainedGrantLinksByProvider.clear();
    this.providersSnapshotObtainedAtMs = 0;
    this.paginationProviderStatus.clear();
    this.paginationOmittedReadyProviders.clear();
    this.until = '';
    this.upcomingWindowTruncated = false;
    this.loading = false;
    this.loadingMore = false;
    this.submittingJoin = false;
    this.submittingBooking = false;
    this.mutatingBookingId = '';
    this.reconcileRequired = false;
    this.joinReconcileRequired = false;
    this.joinReconcileProviderUnavailable = false;
    this.joinReconcileCalendarSaturated = false;
    this.joinReconcileCalendarUnavailable = false;
    this.joinReconcileBookingsUnavailable = false;
    this.joinReconcileDetailUnavailable = false;
    this.joinUnconfirmedNotice = false;
    this.cancellingJoin = false;
    this.activeJoin = null;
    this.activeJoinLabel = '';
    this.activeJoinPrivate = false;
    this.activeJoinConfirmedSeq = 0;
    this.activeJoinAttemptId += 1;
    this.activeJoinCancelLate = false;
    this.lastGrantLink = '';
    this.clearAllErrors();
    this.bookingsLoaded = false;
    this.bookingsSnapshotCurrent = false;
    this.upcomingSnapshotCurrent = false;
    this.providersSnapshotCurrent = false;
    this.ruleBookingsCurrent = true;
    this.upcomingPages = 0;
    this.setLastJoinTarget(null);
    this.activeJoinEventTarget = null;
    this.activeJoinOriginTarget = null;
    this.pendingUncertainJoin = null;
    this.pendingJoinedDetail = null;
    this.pendingBookingReconcile = null;
    this.needsPostCancelReconcileRefresh = false;
    this.occurrencePageFrom.clear();
    this.suspended = false;
    this.collectionRevision += 1;
    this.dataRevision += 1;
  }

  private clearCollectionIndexes(): void {
    this.cachedBookingsRef = [];
    this.cachedBookingsById = new Map<string, MeetingBookingView>();
    this.cachedBookingsByOccRef = [];
    this.cachedBookingsByOcc = new Map<string, MeetingBookingView[]>();
    this.cachedEventsRef = [];
    this.cachedEventsByOcc = new Map<string, MeetingOccurrenceView>();
  }

  markBookingsStale(): void {
    this.bookingsStaleRevision += 1;
    this.ruleBookingsCurrent = false;
    this.collectionRevision += 1;
    this.dataRevision += 1;
  }

  private applyJoinStateToBookings(
    target: LastJoinTarget | null,
    joinId: string,
    nextState: MeetingJoinStateValue | ''
  ): boolean {
    const updated = applyJoinStateToBookingsList(this.bookings, target, joinId, nextState);
    if (updated !== null) {
      this.bookings = updated;
      return true;
    }
    return false;
  }

  private applyJoinStateToEvents(target: LastJoinTarget | null, nextState: MeetingJoinStateValue | ''): boolean {
    const updated = applyJoinStateToEventsList(this.events, target, nextState);
    if (updated !== null) {
      this.events = updated;
      return true;
    }
    return false;
  }

  /**
   * Suspends presentation refreshes and clears cached grant/calendar snapshots on
   * temporary page hide while keeping an active `waiting` join, in-flight join,
   * or in-flight booking mutation lock intact until settled.
   */
  suspendForHide(): boolean {
    // A concurrent booking write can keep this model alive on hide. Retire a
    // half-read lookup so the next visible lifecycle can resolve it afresh.
    if (this.waitRecovery === 'checking') {
      this.waitStore = undefined;
      this.waitRecovery = 'idle';
    }
    this.refreshSerial += 1;
    this.loadMoreSerial += 1;
    this.grantSerial += 1;
    this.pollSerial += 1;
    this.joinDetailSerial += 1;
    this.activePollPromise = null;
    this.activePollKey = '';
    this.activePollExplicitRepair = false;
    this.loading = false;
    this.loadingMore = false;
    this.lastGrantLink = '';
    this.providers = [];
    this.events = [];
    this.bookings = [];
    this.clearCollectionIndexes();
    this.clearObservedAffirmativeState();
    this.unconfirmedBookingOccurrences.clear();
    this.retainedGrantLinksByProvider.clear();
    this.providersSnapshotObtainedAtMs = 0;
    this.paginationProviderStatus.clear();
    this.paginationOmittedReadyProviders.clear();
    this.occurrencePageFrom.clear();
    this.pendingJoinedDetail = null;
    this.until = '';
    this.upcomingWindowTruncated = false;
    this.bookingsLoaded = false;
    this.bookingsSnapshotCurrent = false;
    this.upcomingSnapshotCurrent = false;
    this.providersSnapshotCurrent = false;
    this.ruleBookingsCurrent = false;
    this.upcomingPages = 0;
    const keepJoin = this.hasPendingOrWaitingJoin();
    const keepBookingBusy = this.isBookingBusy();
    const keepBookingState = keepBookingBusy || this.reconcileRequired;
    if (!keepJoin) {
      this.joinSerial += 1;
      this.submittingJoin = false;
      this.cancellingJoin = false;
      this.activeJoin = null;
      this.activeJoinWaitRev = undefined;
      this.activeJoinLabel = '';
      this.activeJoinPrivate = false;
      this.activeJoinConfirmedSeq = 0;
      this.activeJoinCancelLate = false;
      this.joinReconcileCalendarUnavailable = false;
      this.joinReconcileBookingsUnavailable = false;
      this.joinReconcileDetailUnavailable = false;
      this.joinUnconfirmedNotice = false;
      this.setLastJoinTarget(null);
      this.activeJoinEventTarget = null;
      this.activeJoinOriginTarget = null;
      this.activeJoinAttemptId += 1;
    }
    if (!keepBookingBusy) {
      this.bookingSerial += 1;
      this.submittingBooking = false;
      this.mutatingBookingId = '';
    }
    if (keepJoin || keepBookingState) {
      this.suspended = true;
      this.clearAllErrors();
      this.collectionRevision += 1;
      this.dataRevision += 1;
      return true;
    }
    this.reset();
    return false;
  }

  private captureRefreshGuard(model: ClientModel): () => boolean {
    const seq = ++this.refreshSerial;
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    return (): boolean => this.refreshSerial === seq && this.authEpoch === auth && model.owns(gen, scope);
  }

  private captureGrantGuard(model: ClientModel): () => boolean {
    const seq = ++this.grantSerial;
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    return (): boolean => this.grantSerial === seq && this.authEpoch === auth && model.owns(gen, scope);
  }

  private handleHttpError(error: Object, lane: MeetingsErrorLane): MeetingsErrorCodeValue | '' {
    if (error instanceof HttpFailure) {
      const code = decodeMeetingsErrorCode(error.code || '');
      if (error.status === 403 || shouldHideMeetingsForError(code)) {
        const effectiveCode: MeetingsErrorCodeValue = shouldHideMeetingsForError(code) ? code : 'forbidden';
        this.hiddenByError = true;
        this.waitStore = undefined;
        this.waitStorageFailed = false;
        this.waitRecovery = 'idle';
        this.activeJoinWaitRev = undefined;
        this.authEpoch += 1;
        this.refreshSerial += 1;
        this.loadMoreSerial += 1;
        this.grantSerial += 1;
        this.joinSerial += 1;
        this.pollSerial += 1;
        this.activePollPromise = null;
        this.activePollKey = '';
        this.activePollExplicitRepair = false;
        this.bookingSerial += 1;
        this.loading = false;
        this.loadingMore = false;
        this.submittingJoin = false;
        this.cancellingJoin = false;
        this.submittingBooking = false;
        this.mutatingBookingId = '';
        this.reconcileRequired = false;
        this.joinReconcileRequired = false;
        this.joinReconcileProviderUnavailable = false;
        this.joinReconcileCalendarSaturated = false;
        this.joinReconcileCalendarUnavailable = false;
        this.joinReconcileBookingsUnavailable = false;
        this.joinReconcileDetailUnavailable = false;
        this.joinUnconfirmedNotice = false;
        this.joinDetailSerial += 1;
        this.bookingsLoaded = false;
        this.bookingsSnapshotCurrent = false;
        this.upcomingSnapshotCurrent = false;
        this.providersSnapshotCurrent = false;
        this.ruleBookingsCurrent = true;
        this.upcomingPages = 0;
        this.lastGrantLink = '';
        this.providers = [];
        this.events = [];
        this.bookings = [];
        this.clearCollectionIndexes();
        this.clearObservedAffirmativeState();
        this.unconfirmedBookingOccurrences.clear();
        this.retainedGrantLinksByProvider.clear();
        this.providersSnapshotObtainedAtMs = 0;
        this.paginationProviderStatus.clear();
        this.paginationOmittedReadyProviders.clear();
        this.until = '';
        this.upcomingWindowTruncated = false;
        this.activeJoin = null;
        this.activeJoinLabel = '';
        this.activeJoinPrivate = false;
        this.activeJoinConfirmedSeq = 0;
        this.activeJoinCancelLate = false;
        this.setLastJoinTarget(null);
        this.activeJoinEventTarget = null;
        this.activeJoinOriginTarget = null;
        this.pendingUncertainJoin = null;
        this.pendingJoinedDetail = null;
        this.pendingBookingReconcile = null;
        this.occurrencePageFrom.clear();
        this.suspended = false;
        this.activeJoinAttemptId += 1;
        this.setLaneError(lane, effectiveCode, '');
        this.collectionRevision += 1;
        this.dataRevision += 1;
        return effectiveCode;
      }
      if (lane === 'poll' && this.errorOwnerLane !== '' && this.errorOwnerLane !== 'poll' && this.lastErrorCode !== '') {
        return code;
      }
      this.setLaneError(lane, code, error.userMessage || '');
      return code;
    }
    if (lane === 'poll' && this.errorOwnerLane !== '' && this.errorOwnerLane !== 'poll' && this.lastErrorCode !== '') {
      return 'unknown';
    }
    this.setLaneError(lane, 'unknown', '');
    return 'unknown';
  }

  private findProviderStatus(provider: string): MeetingProviderView | null {
    return findProviderStatusInList(this.providers, provider);
  }

  isProviderNeedsGrant(provider: string): boolean {
    if (!this.providersSnapshotCurrent) return false;
    const live = this.findProviderStatus(provider);
    return live !== null && live.calendar === 'needs_grant';
  }

  isProviderGrantRefuted(provider: string): boolean {
    if (!this.providersSnapshotCurrent) return false;
    const live = this.findProviderStatus(provider);
    // Upstream `meetings/service.go:486-507` omits providers on transient per-provider errors;
    // only an explicit non-`needs_grant` status positively refutes an in-flight grant.
    return live !== null && live.calendar !== 'needs_grant';
  }

  private isProvidersSnapshotFresh(): boolean {
    if (!this.providersSnapshotCurrent || this.providersSnapshotObtainedAtMs <= 0) return false;
    const ageMs = Date.now() - this.providersSnapshotObtainedAtMs;
    // Wall-clock rollback (`ageMs < 0`) fails safe by requiring provider revalidation.
    return ageMs >= 0 && ageMs < MeetingsBookingModel.RETAINED_GRANT_LINK_TTL_MS;
  }

  private pruneRefutedRetainedGrantLinks(providers: readonly MeetingProviderView[], dispatchGrantVer: number): void {
    // Only remove explicitly non-`needs_grant` or non-pending providers; transient omission (`service.go:486-507`) is inconclusive.
    // Skip entries acquired after `dispatchGrantVer` so a pre-POST refresh cannot prune or overwrite a newer grant link.
    for (let i = 0; i < providers.length; i += 1) {
      const p = providers[i];
      const existing = this.retainedGrantLinksByProvider.get(p.provider);
      if (existing !== undefined && existing.postVersion > dispatchGrantVer) {
        continue;
      }
      if (p.calendar !== 'needs_grant' || !p.grantPending) {
        this.retainedGrantLinksByProvider.delete(p.provider);
        continue;
      }
      const serverResume = normalizeSafeExternalGrantUrl(resolveGrantResumeLink(p));
      if (serverResume !== '') {
        this.retainedGrantLinksByProvider.set(p.provider, {
          link: serverResume,
          obtainedAtMs: Date.now(),
          postRefreshValidated: true,
          postVersion: 0
        });
      } else if (existing !== undefined) {
        this.retainedGrantLinksByProvider.set(p.provider, {
          link: existing.link,
          obtainedAtMs: existing.obtainedAtMs,
          postRefreshValidated: true,
          postVersion: existing.postVersion
        });
      }
    }
  }

  retainedGrantLinkForProvider(provider: string): string {
    void this.dataRevision;
    if (!this.providersSnapshotCurrent) return '';
    const clean = (provider || '').trim();
    if (!clean) return '';
    const live = this.findProviderStatus(clean);
    if (!live || live.calendar !== 'needs_grant') return '';
    const entry = this.retainedGrantLinksByProvider.get(clean);
    if (entry === undefined) return '';
    if (entry.postRefreshValidated && !live.grantPending) return '';
    const ageMs = Date.now() - entry.obtainedAtMs;
    // Wall-clock rollback (`ageMs < 0`) fails safe by dropping the cached link and allowing a fresh grant POST.
    if (ageMs < 0 || ageMs >= MeetingsBookingModel.RETAINED_GRANT_LINK_TTL_MS) return '';
    return entry.link;
  }

  canActionCalendarGrant(model: ClientModel, provider: string): boolean {
    if (!this.ownsCachedState(model) || !this.isAvailable(model) || !this.providersSnapshotCurrent) {
      return false;
    }
    const liveStatus = this.findProviderStatus(provider);
    if (!liveStatus) return false;
    if (resolveGrantResumeLink(liveStatus) !== '' || this.retainedGrantLinkForProvider(liveStatus.provider) !== '') {
      return true;
    }
    return shouldOfferCalendarGrant(liveStatus) && buildMeetingCalendarGrantRequest(liveStatus.provider) !== null;
  }

  private sanitizeProvidersAgainstNewerGrants(
    providers: readonly MeetingProviderView[],
    dispatchGrantVer: number
  ): MeetingProviderView[] {
    return sanitizeProvidersForNewerGrants(providers, this.retainedGrantLinksByProvider, dispatchGrantVer);
  }

  private applyValidatedRevisitProviders(
    providers: readonly MeetingProviderView[],
    startOccRevs: Map<string, number>,
    markIncompleteOnNewlyReady: boolean,
    dispatchGrantVer: number,
    readSeq: number
  ): RevisitProvidersApplyResult {
    // Reject stale provider snapshots that started before a newer published snapshot.
    if (readSeq < this.providerPublishedSeq) {
      return { changed: false, becameReady: false };
    }
    this.providerPublishedSeq = readSeq;
    const sanitized = this.sanitizeProvidersAgainstNewerGrants(providers, dispatchGrantVer);
    const diff = computeProviderDiff(this.providers, sanitized, this.providersSnapshotCurrent);
    const becameReady = diff.becameReady;
    const providersChanged = diff.providersChanged;
    this.providers = sanitized;
    this.providersSnapshotCurrent = true;
    this.providersSnapshotObtainedAtMs = Date.now();
    this.pruneRefutedRetainedGrantLinks(sanitized, dispatchGrantVer);
    if (becameReady && markIncompleteOnNewlyReady) {
      this.upcomingSnapshotCurrent = false;
    }
    const filteredEvents = filterEventsForReadyProviders(this.events, sanitized);
    const eventsChanged = filteredEvents.length !== this.events.length;
    if (eventsChanged) {
      const retainedKeys: Set<string> = new Set<string>();
      for (let i = 0; i < filteredEvents.length; i += 1) {
        const key = this.normalizedOccurrenceKey(filteredEvents[i].provider, filteredEvents[i].eventId);
        if (key !== '') retainedKeys.add(key);
      }
      const protectedKeys = this.protectedOccurrenceKeys();
      const staleMarks: string[] = [];
      for (let i = 0; i < this.events.length; i += 1) {
        const ev = this.events[i];
        const key = this.normalizedOccurrenceKey(ev.provider, ev.eventId);
        if (key === '' || retainedKeys.has(key) || protectedKeys.has(key)) continue;
        if ((startOccRevs.get(key) || 0) !== this.getOccurrenceJoinRevision(key)) continue;
        const stored = this.observedAffirmativeOccurrences.get(key);
        if (stored !== undefined && stored.joinId === '') {
          staleMarks.push(key);
        }
      }
      for (let i = 0; i < staleMarks.length; i += 1) {
        this.observedAffirmativeOccurrences.delete(staleMarks[i]);
      }
      this.events = filteredEvents;
    }
    if (providersChanged || eventsChanged || (becameReady && markIncompleteOnNewlyReady)) {
      this.collectionRevision += 1;
      this.dataRevision += 1;
      return { changed: true, becameReady: becameReady };
    }
    return { changed: false, becameReady: becameReady };
  }

  private computeNextUpcomingCursor(
    upcoming: MeetingsUpcomingView,
    prevCursor: string,
    isFirstPage: boolean
  ): UpcomingCursorDecision {
    return computeNextUpcomingCursorDecision(
      upcoming,
      prevCursor,
      isFirstPage,
      this.upcomingPages,
      MeetingsBookingModel.MAX_UPCOMING_PAGES,
      MeetingsBookingModel.MAX_UPCOMING_EVENTS_PER_PAGE
    );
  }

  private isProviderCalendarReady(providers: readonly MeetingProviderView[], provider: string): boolean {
    return isProviderCalendarReadyInList(providers, provider);
  }

  private isUpcomingWindowCoveringOccurrence(
    upcoming: MeetingsUpcomingView | null,
    provider: string,
    eventId: string,
    start: string,
    end: string,
    pageFrom: string,
    windowFromMs: number | null
  ): boolean {
    return isUpcomingWindowCoveringOccurrenceHelper(
      upcoming,
      provider,
      eventId,
      start,
      end,
      pageFrom,
      windowFromMs,
      MeetingsBookingModel.MAX_UPCOMING_EVENTS_PER_PAGE
    );
  }

  private isUpcomingWindowCoveringPending(
    upcoming: MeetingsUpcomingView | null,
    pending: PendingUncertainJoin,
    windowFromMs: number | null
  ): boolean {
    return this.isUpcomingWindowCoveringOccurrence(
      upcoming,
      pending.provider,
      pending.eventId,
      pending.start,
      pending.end,
      pending.pageFrom,
      windowFromMs
    );
  }

  private resolveOccurrenceDisplayMeta(provider: string, eventId: string): JoinDisplayMeta {
    return resolveOccurrenceDisplayMetaFromMaps(
      provider,
      eventId,
      this.eventsByOccurrenceMap(),
      this.bookingsByOccurrenceMap()
    );
  }

  private invalidateRetryTargetFromEvents(
    readyEvents: readonly MeetingOccurrenceView[],
    startOccRevs: Map<string, number>
  ): void {
    // Keep the retry target while waiting (subsequent waiting->failed stays retryable)
    // and while failed (with or without joinId: upcoming events lack join_id, so lagging
    // or ID-less same-join state must not permanently erase passcode retry origin).
    if (this.activeJoin?.state === 'waiting' || this.activeJoin?.state === 'failed') {
      return;
    }
    const target = this.lastJoinTarget;
    if (target === null || target.eventId === '') {
      return;
    }
    const targetKey = this.normalizedOccurrenceKey(target.provider, target.eventId);
    if (targetKey === '' || (startOccRevs.get(targetKey) || 0) !== this.getOccurrenceJoinRevision(targetKey)) {
      return;
    }
    for (let i = 0; i < readyEvents.length; i += 1) {
      const ev = readyEvents[i];
      if (this.normalizedOccurrenceKey(ev.provider, ev.eventId) === targetKey &&
        (ev.joinState === 'waiting' || ev.joinState === 'joined')) {
        this.setLastJoinTarget(null);
        this.dataRevision += 1;
        return;
      }
    }
  }

  private invalidateRetryTargetIfAffirmativelyJoined(
    checkEvents: boolean,
    checkBookings: boolean,
    startOccRevs: Map<string, number>
  ): void {
    // Keep the retry target while the active join is waiting so a subsequent waiting->failed (passcode) transition remains retryable.
    if (this.activeJoin?.state === 'waiting') {
      return;
    }
    const target = this.lastJoinTarget;
    if (target === null || target.eventId === '') {
      return;
    }
    const targetKey = this.normalizedOccurrenceKey(target.provider, target.eventId);
    if (targetKey === '' || (startOccRevs.get(targetKey) || 0) !== this.getOccurrenceJoinRevision(targetKey)) {
      return;
    }
    if (this.activeJoin?.state === 'failed') {
      // Only permanently drop a failed join's retry target (with or without joinId) when bookings
      // confirm (waiting/joined) a genuinely different non-empty active joinId.
      if (checkBookings) {
        const activeJoinId = this.activeJoin.joinId.trim();
        const confirmed = this.findAffirmativeBookingMatch(target.provider, target.eventId, activeJoinId, true);
        if (confirmed !== null && confirmed.joinId !== '' && confirmed.joinId !== activeJoinId) {
          this.setLastJoinTarget(null);
        }
      }
      return;
    }
    if (this.hasAffirmativeOccurrenceJoin(target.provider, target.eventId, checkEvents, checkBookings)) {
      this.setLastJoinTarget(null);
    }
  }

  private resolveValidatedJoinUpdate(
    updated: MeetingJoinView,
    prevJoin: MeetingJoinView | null
  ): MeetingJoinView {
    return resolveValidatedJoinUpdateHelper(updated, prevJoin);
  }

  private retainJoinReconcile(
    pending: PendingUncertainJoin,
    providerUnavailable: boolean,
    calendarSaturated: boolean = false,
    calendarUnavailable: boolean = false,
    detailUnavailable: boolean = false
  ): void {
    this.joinReconcileRequired = true;
    this.joinReconcileProviderUnavailable = providerUnavailable && pending.eventId !== '';
    this.joinReconcileCalendarSaturated = !providerUnavailable && calendarSaturated && pending.eventId !== '';
    this.joinReconcileCalendarUnavailable = !providerUnavailable && !calendarSaturated && calendarUnavailable && pending.eventId !== '';
    this.joinReconcileBookingsUnavailable = false;
    this.joinReconcileDetailUnavailable = !providerUnavailable && !calendarSaturated && !calendarUnavailable &&
      detailUnavailable && pending.eventId !== '';
    this.joinUnconfirmedNotice = true;
    this.pendingUncertainJoin = pending;
    if (this.errorOwnerLane === 'join' || this.lastErrorCode === '') {
      this.setLaneError('join', 'join_unconfirmed', '');
    }
  }

  private canReleaseUncertainJoinOnExplicitRefresh(
    pending: PendingUncertainJoin,
    preserveError: boolean,
    covered: boolean
  ): boolean {
    return canReleaseUncertainJoinHelper(pending, preserveError, covered);
  }

  private releaseOrRetainJoinReconcile(
    pending: PendingUncertainJoin,
    preserveError: boolean,
    covered: boolean,
    providerUnavailable: boolean,
    calendarSaturated: boolean = false,
    calendarUnavailable: boolean = false
  ): void {
    if (this.canReleaseUncertainJoinOnExplicitRefresh(pending, preserveError, covered)) {
      this.joinReconcileRequired = false;
      this.joinReconcileProviderUnavailable = false;
      this.joinReconcileCalendarSaturated = false;
      this.joinReconcileCalendarUnavailable = false;
      this.joinReconcileBookingsUnavailable = false;
      this.joinReconcileDetailUnavailable = false;
      this.pendingUncertainJoin = null;
      // Independent unresolved-join guidance remains visible even if another lane (e.g. refresh calendar_failed) owns lastErrorCode.
      this.joinUnconfirmedNotice = true;
      if (this.errorOwnerLane === 'join' || this.lastErrorCode === '') {
        this.setLaneError('join', 'join_unconfirmed', '');
      }
    } else {
      this.retainJoinReconcile(pending, providerUnavailable, calendarSaturated, calendarUnavailable);
    }
  }

  private resolveRetryTargetForJoin(join: MeetingJoinView): LastJoinTarget | null {
    if (join.state !== 'waiting' && join.state !== 'failed') {
      return null;
    }
    const base = this.lastJoinTarget || this.activeJoinOriginTarget;
    if (base === null) {
      return null;
    }
    const resolvedProvider = join.provider || base.provider;
    if (base.eventId !== '') {
      const key = meetingOccurrenceKey(resolvedProvider, base.eventId);
      const ev = this.eventsByOccurrenceMap().get(key);
      const meta = this.resolveOccurrenceDisplayMeta(resolvedProvider, base.eventId);
      return {
        provider: resolvedProvider,
        eventId: base.eventId,
        input: '',
        start: ev ? ev.start : (base.start || ''),
        end: ev ? ev.end : (base.end || ''),
        pageFrom: this.occurrencePageFrom.get(key) || (base.pageFrom || ''),
        displayLabel: meta.label || (meta.isPrivate ? '' : (base.displayLabel || '')),
        isPrivate: meta.isPrivate || (meta.label === '' && base.isPrivate === true)
      };
    }
    if (base.input !== '') {
      return {
        provider: resolvedProvider,
        eventId: '',
        input: base.input,
        displayLabel: base.displayLabel || '',
        isPrivate: base.isPrivate === true
      };
    }
    return null;
  }

  private currentJoinEventTarget(fallbackProvider: string = '', fallbackEventId: string = ''): LastJoinTarget | null {
    if (this.activeJoinEventTarget !== null) {
      return this.activeJoinEventTarget;
    }
    if (this.activeJoinOriginTarget !== null && this.activeJoinOriginTarget.eventId !== '') {
      return this.activeJoinOriginTarget;
    }
    return fallbackEventId !== ''
      ? { provider: fallbackProvider, eventId: fallbackEventId, input: '' }
      : null;
  }

  private resolveOriginTargetForRecoveredJoin(
    sameJoin: boolean,
    resolvedProvider: string,
    eventId: string,
    start: string,
    end: string,
    pageFrom: string,
    nextLabel: string,
    nextPrivate: boolean
  ): LastJoinTarget | null {
    return resolveOriginTargetForRecoveredJoinHelper(
      sameJoin,
      resolvedProvider,
      eventId,
      start,
      end,
      pageFrom,
      nextLabel,
      nextPrivate,
      this.activeJoinOriginTarget,
      this.lastJoinTarget,
      this.eventsByOccurrenceMap(),
      this.occurrencePageFrom
    );
  }

  private settleCurrentJoinNotFound(
    model: ClientModel,
    joinId: string,
    provider: string,
    eventId: string,
    source: 'poll' | 'cancel' | 'hydrate'
  ): void {
    this.recordJoinState(provider, joinId, false, undefined, model);
    const clearJoinLane = source === 'cancel';
    const clearNotice = source === 'cancel';
    const triggerRefresh = source !== 'hydrate';
    const eventTarget = this.currentJoinEventTarget(provider, eventId);
    if (eventTarget !== null && eventTarget.eventId !== '' && joinId.trim() !== '') {
      this.recordRefutedJoinId(eventTarget.provider, eventTarget.eventId, joinId);
    }
    if (eventTarget !== null && eventTarget.eventId !== '') {
      this.clearJoinReconcileIfMatchesTarget(eventTarget.provider, eventTarget.eventId);
    }
    if (clearJoinLane) this.clearLaneError('join');
    this.clearLaneError('poll');
    if (clearNotice) this.joinUnconfirmedNotice = false;
    this.activeJoin = null;
    this.activeJoinLabel = '';
    this.activeJoinPrivate = false;
    this.activeJoinConfirmedSeq = 0;
    this.activeJoinCancelLate = false;
    this.setLastJoinTarget(null);
    this.activeJoinEventTarget = null;
    this.activeJoinOriginTarget = null;
    this.pendingJoinedDetail = null;
    const competing = this.settleAndPropagateJoinTransition(eventTarget, joinId, '');
    this.joinTransitionRevision += 1;
    this.activeJoinAttemptId += 1;
    this.dataRevision += 1;
    if (triggerRefresh && !this.suspended && (this.events.length > 0 || this.loading || competing)) {
      void this.refresh(model, 14, true);
    }
  }

  private beginUncertainJoinReconciliation(model: ClientModel, target: LastJoinTarget): void {
    this.activeJoin = null;
    this.activeJoinLabel = '';
    this.activeJoinPrivate = false;
    this.activeJoinConfirmedSeq = 0;
    this.activeJoinCancelLate = false;
    this.setLastJoinTarget(null);
    this.activeJoinEventTarget = null;
    this.activeJoinOriginTarget = null;
    if (target.eventId !== '') {
      this.bumpOccurrenceJoinRevision(target.provider, target.eventId);
    }
    this.joinReconcileRequired = true;
    this.joinReconcileProviderUnavailable = false;
    this.joinReconcileCalendarSaturated = false;
    this.joinReconcileCalendarUnavailable = false;
    this.joinReconcileBookingsUnavailable = false;
    this.joinReconcileDetailUnavailable = false;
    this.joinUnconfirmedNotice = true;
    this.pendingUncertainJoin = {
      provider: target.provider,
      eventId: target.eventId,
      start: target.start || '',
      end: target.end || '',
      pageFrom: target.pageFrom || ''
    };
    this.setLaneError('join', 'join_unconfirmed', '');
    this.joinTransitionRevision += 1;
    this.activeJoinAttemptId += 1;
    this.dataRevision += 1;
    if (target.eventId !== '' && !this.suspended) {
      void this.refresh(model, 14, true);
    }
  }

  private applyRecoveredOccurrenceJoin(
    recovered: MeetingJoinView,
    provider: string,
    eventId: string,
    start: string = '',
    end: string = '',
    pageFrom: string = '',
    model?: ClientModel,
    expectedWaitRev?: number
  ): void {
    const resolvedProvider = recovered.provider || provider;
    const meta = this.resolveOccurrenceDisplayMeta(resolvedProvider, eventId);
    const sameJoin = this.activeJoin !== null && this.activeJoin.joinId !== '' && this.activeJoin.joinId === recovered.joinId;
    const nextLabel = meta.label || (meta.isPrivate ? '' : (sameJoin ? this.activeJoinLabel : ''));
    const nextPrivate = meta.isPrivate || (meta.label === '' && sameJoin && this.activeJoinPrivate);
    const originTarget = this.resolveOriginTargetForRecoveredJoin(
      sameJoin,
      resolvedProvider,
      eventId,
      start,
      end,
      pageFrom,
      nextLabel,
      nextPrivate
    );
    if (!sameJoin || recovered.state !== 'joined') {
      this.activeJoinCancelLate = false;
    }
    this.activeJoin = recovered;
    this.activeJoinLabel = nextLabel;
    this.activeJoinPrivate = nextPrivate;
    this.activeJoinOriginTarget = recovered.state !== 'cancelled' ? originTarget : null;
    const competingLiveJoin = recovered.state === 'failed' && eventId !== '' &&
      this.hasConfirmedCompetingJoinId(resolvedProvider, eventId, recovered.joinId);
    this.setLastJoinTarget(
      ((recovered.state === 'waiting' || recovered.state === 'failed') && !competingLiveJoin)
        ? originTarget
        : null
    );
    this.activeJoinEventTarget = (recovered.state === 'waiting' && eventId !== '') ? originTarget : null;
    const occTarget: LastJoinTarget | null = eventId !== '' ? originTarget : null;
    this.settleAndPropagateJoinTransition(occTarget, recovered.joinId, recovered.state);
    this.activeJoinAttemptId += 1;
    this.stampActiveJoinCard(recovered);
    this.recordJoinState(resolvedProvider, recovered.joinId, recovered.state === 'waiting', expectedWaitRev, model);
    this.activeJoinWaitRev = recovered.state === 'waiting'
      ? (expectedWaitRev !== undefined ? expectedWaitRev : this.waitStore?.receiptRevision())
      : undefined;
    this.dataRevision += 1;
  }

  private preserveConfirmedActiveJoinedOnCollections(updateBookings: boolean, updateEvents: boolean): void {
    if (this.activeJoin === null || this.activeJoin.state !== 'joined') {
      return;
    }
    const activeJoinId = this.activeJoin.joinId;
    const activeProvider = this.activeJoin.provider;
    if (updateBookings) {
      const nextBookings = promoteJoinedBookingsForActiveJoin(this.bookings, activeProvider, activeJoinId);
      if (nextBookings !== null) {
        this.bookings = nextBookings;
      }
    }
    if (updateEvents && this.events.length > 0) {
      const activeTarget = this.currentJoinEventTarget();
      if (activeTarget === null || activeTarget.eventId === '' || activeTarget.provider !== activeProvider) {
        return;
      }
      const targetKey = this.normalizedOccurrenceKey(activeTarget.provider, activeTarget.eventId);
      if (targetKey === '') {
        return;
      }
      if (activeJoinId !== '' && this.hasConfirmedCompetingJoinId(activeTarget.provider, activeTarget.eventId, activeJoinId)) {
        return;
      }
      // Competing-booking early-return guard (read-only scan; does NOT mutate this.events):
      // skip updating this.events or clearing an ID-less card if any booking row has a distinct unrefuted join for targetKey.
      if (hasCompetingBookingForActiveJoin(this.bookings, targetKey, activeJoinId, this.refutedJoinIds)) {
        return;
      }
      if (activeJoinId === '' && !this.cancellingJoin && hasTerminalEventForTargetKey(this.events, targetKey)) {
        // Explicit terminal occurrence evidence clears a read-only ID-less joined card.
        this.activeJoin = null;
        this.activeJoinLabel = '';
        this.activeJoinPrivate = false;
        this.activeJoinCancelLate = false;
        this.activeJoinOriginTarget = null;
        this.activeJoinEventTarget = null;
        this.activeJoinConfirmedSeq = 0;
        if (this.pendingJoinedDetail !== null &&
          this.normalizedOccurrenceKey(this.pendingJoinedDetail.provider, this.pendingJoinedDetail.eventId) === targetKey) {
          this.pendingJoinedDetail = null;
        }
        this.activeJoinAttemptId += 1;
        return;
      }
      const nextEvents = promoteJoinedEventsForTargetKey(this.events, targetKey);
      if (nextEvents !== null) {
        this.events = nextEvents;
      }
    }
  }

  private clearMatchingActiveJoinOnNotFound(joinId: string, occKey: string, provider: string = '', model?: ClientModel): void {
    const settledProvider = provider || (this.activeJoin?.joinId === joinId ? this.activeJoin.provider : '');
    if (settledProvider !== '' && joinId !== '') {
      this.recordJoinState(settledProvider, joinId, false, undefined, model);
    }
    if (this.activeJoin !== null && this.activeJoin.joinId === joinId) {
      this.activeJoin = null;
      this.activeJoinWaitRev = undefined;
      this.activeJoinLabel = '';
      this.activeJoinPrivate = false;
      this.activeJoinConfirmedSeq = 0;
      this.activeJoinCancelLate = false;
      this.activeJoinOriginTarget = null;
      this.activeJoinEventTarget = null;
      this.setLastJoinTarget(null);
      this.activeJoinAttemptId += 1;
      this.joinTransitionRevision += 1;
    } else if (this.activeJoin === null && this.lastJoinTarget !== null && this.lastJoinTarget.eventId !== '' &&
      occKey !== '' &&
      this.normalizedOccurrenceKey(this.lastJoinTarget.provider, this.lastJoinTarget.eventId) === occKey) {
      this.setLastJoinTarget(null);
    }
  }

  private clearJoinReconcileIfMatchesTarget(provider: string, eventId: string): void {
    if (!this.joinReconcileRequired || this.pendingUncertainJoin === null) return;
    if (this.pendingUncertainJoin.eventId === '') return;
    if (this.normalizedOccurrenceKey(this.pendingUncertainJoin.provider, this.pendingUncertainJoin.eventId) !==
      this.normalizedOccurrenceKey(provider, eventId)) {
      return;
    }
    this.joinReconcileRequired = false;
    this.joinReconcileProviderUnavailable = false;
    this.joinReconcileCalendarSaturated = false;
    this.joinReconcileCalendarUnavailable = false;
    this.joinReconcileBookingsUnavailable = false;
    this.joinReconcileDetailUnavailable = false;
    this.joinUnconfirmedNotice = false;
    this.pendingUncertainJoin = null;
    if (this.errorOwnerLane === 'join' && this.lastErrorCode === 'join_unconfirmed') {
      this.clearLaneError('join');
    }
  }

  private installMinimalWaitingView(
    provider: string,
    eventId: string,
    joinId: string,
    start: string,
    end: string,
    pageFrom: string,
    model?: ClientModel,
    expectedWaitRev?: number
  ): void {
    if (joinId === '' ||
      (this.activeJoin !== null && (this.activeJoin.state === 'waiting' || this.activeJoin.state === 'joined'))) {
      return;
    }
    if (model && this.isWaitRevisionStale(model, expectedWaitRev)) return;
    const meta = this.resolveOccurrenceDisplayMeta(provider, eventId);
    const originTarget = this.resolveOriginTargetForRecoveredJoin(
      true,
      provider,
      eventId,
      start,
      end,
      pageFrom,
      meta.label,
      meta.isPrivate
    );
    this.activeJoinLabel = meta.label;
    this.activeJoinPrivate = meta.isPrivate;
    this.activeJoinCancelLate = false;
    this.activeJoinOriginTarget = originTarget;
    this.activeJoinEventTarget = eventId !== '' ? originTarget : null;
    this.setLastJoinTarget(originTarget);
    this.setActiveJoin({
      provider: provider, joinId: joinId, state: 'waiting', recordingId: '',
      reason: '', message: '', giveUpAt: '', retryable: false, action: 'none'
    }, true);
    this.recordJoinState(provider, joinId, true, expectedWaitRev, model);
    this.activeJoinWaitRev = expectedWaitRev !== undefined ? expectedWaitRev : this.waitStore?.receiptRevision();
    this.dataRevision += 1;
  }

  private installMinimalJoinedView(detail: PendingJoinedDetail, model?: ClientModel): void {
    if (!detail.joinIdMatchesState || detail.joinId === '' || this.activeJoin !== null) return;
    this.recordJoinState(detail.provider, detail.joinId, false, undefined, model);
    const meta = this.resolveOccurrenceDisplayMeta(detail.provider, detail.eventId);
    this.activeJoinLabel = meta.label;
    this.activeJoinPrivate = meta.isPrivate;
    this.activeJoinOriginTarget = detail.eventId !== ''
      ? this.resolveOriginTargetForRecoveredJoin(
        true,
        detail.provider,
        detail.eventId,
        detail.start || '',
        detail.end || '',
        detail.pageFrom || '',
        meta.label,
        meta.isPrivate
      )
      : null;
    this.activeJoinConfirmedSeq = Math.max(this.activeJoinConfirmedSeq, this.joinDetailSerial);
    this.setActiveJoin({
      provider: detail.provider, joinId: detail.joinId, state: 'joined', recordingId: '',
      reason: '', message: '', giveUpAt: '', retryable: false, action: 'none'
    }, true);
    this.dataRevision += 1;
  }

  private promoteActiveJoinFromBookings(): PendingJoinedDetail | null {
    if (this.activeJoin === null || this.activeJoin.joinId === '' ||
      this.activeJoin.state !== 'waiting' || this.isJoinBusy()) {
      return null;
    }
    const activeJoinId = this.activeJoin.joinId;
    const activeProvider = this.activeJoin.provider;
    let matchedBooking: MeetingBookingView | null = null;
    for (let i = 0; i < this.bookings.length; i += 1) {
      const b = this.bookings[i];
      if (b.provider === activeProvider && b.next !== null &&
        b.next.joinId === activeJoinId && b.next.joinState === 'joined') {
        matchedBooking = b;
        break;
      }
    }
    if (matchedBooking === null || matchedBooking.next === null) {
      return null;
    }
    const eventId = matchedBooking.next.eventId ||
      (this.activeJoinOriginTarget !== null &&
        this.activeJoinOriginTarget.provider === activeProvider &&
        this.activeJoinOriginTarget.eventId !== ''
        ? this.activeJoinOriginTarget.eventId
        : '');
    const meta = this.resolveOccurrenceDisplayMeta(activeProvider, eventId);
    const nextLabel = meta.label || (meta.isPrivate ? '' : this.activeJoinLabel);
    const nextPrivate = meta.isPrivate || (meta.label === '' && this.activeJoinPrivate);
    const recordingId = this.activeJoin.recordingId;
    this.recordJoinState(activeProvider, activeJoinId, false);
    this.setActiveJoin({
      provider: activeProvider, joinId: activeJoinId, state: 'joined', recordingId: recordingId,
      reason: '', message: '', giveUpAt: '', retryable: false, action: 'none'
    });
    this.activeJoinLabel = nextLabel;
    this.activeJoinPrivate = nextPrivate;
    const nextMatchesEvent = eventId !== '' &&
      this.normalizedOccurrenceKey(activeProvider, matchedBooking.next.eventId) ===
        this.normalizedOccurrenceKey(activeProvider, eventId);
    if (eventId !== '') {
      this.activeJoinOriginTarget = this.resolveOriginTargetForRecoveredJoin(
        true,
        activeProvider,
        eventId,
        nextMatchesEvent ? matchedBooking.next.start : '',
        nextMatchesEvent ? matchedBooking.next.end : '',
        '',
        nextLabel,
        nextPrivate
      );
    }
    this.setLastJoinTarget(null);
    this.activeJoinEventTarget = null;
    // Fence any already-running waiting polls so delayed responses cannot regress this confirmed join.
    this.activeJoinConfirmedSeq = ++this.joinDetailSerial;
    this.activePollPromise = null;
    this.activePollKey = '';
    this.activePollExplicitRepair = false;
    if (eventId !== '') {
      this.bumpOccurrenceJoinRevision(activeProvider, eventId);
      this.setObservedAffirmativeOccurrence(activeProvider, eventId, activeJoinId);
      const evChanged = this.applyJoinStateToEvents({ provider: activeProvider, eventId: eventId, input: '' }, 'joined');
      if (evChanged) {
        this.collectionRevision += 1;
      }
    }
    this.joinTransitionRevision += 1;
    this.activeJoinAttemptId += 1;
    this.dataRevision += 1;
    if (recordingId === '') {
      const resolvedOrigin = this.activeJoinOriginTarget;
      const matchesOrigin = resolvedOrigin !== null && resolvedOrigin.provider === activeProvider && resolvedOrigin.eventId === eventId;
      const detail: PendingJoinedDetail = {
        provider: activeProvider,
        eventId: eventId,
        joinId: activeJoinId,
        joinIdMatchesState: true,
        start: matchesOrigin ? (resolvedOrigin.start || '') : (nextMatchesEvent ? (matchedBooking.next.start || '') : ''),
        end: matchesOrigin ? (resolvedOrigin.end || '') : (nextMatchesEvent ? (matchedBooking.next.end || '') : ''),
        pageFrom: matchesOrigin ? (resolvedOrigin.pageFrom || '') : ''
      };
      this.pendingJoinedDetail = detail;
      return detail;
    }
    this.pendingJoinedDetail = null;
    return null;
  }

  private async hydrateJoinedDetail(
    model: ClientModel,
    detail: PendingJoinedDetail,
    current: () => boolean,
    detailCurrent: () => boolean
  ): Promise<void> {
    if (detail.joinId === '') {
      this.pendingJoinedDetail = detail;
      return;
    }
    if (this.cancellingJoin && this.activeJoin !== null && this.activeJoin.joinId === detail.joinId) {
      this.pendingJoinedDetail = detail;
      this.needsPostCancelReconcileRefresh = true;
      return;
    }
    const joinPath = meetingsJoinPollPath(detail.joinId);
    if (!joinPath) {
      this.pendingJoinedDetail = detail;
      return;
    }
    const detailSeq = ++this.joinDetailSerial;
    try {
      const joinRes = await model.repo().call(joinPath, 'GET', undefined, '', detailCurrent);
      if (!current() || !detailCurrent()) return;
      const superseded = this.joinDetailSerial !== detailSeq;
      const cancellingSame = this.cancellingJoin && this.activeJoin !== null && this.activeJoin.joinId === detail.joinId;
      const recovered = parseAuthoritativeMeetingJoin(joinRes, detail.joinId, detail.provider);
      if (cancellingSame) {
        this.pendingJoinedDetail = detail;
        this.needsPostCancelReconcileRefresh = true;
        return;
      }
      if (superseded || this.submittingJoin) {
        if (!this.submittingJoin && !this.cancellingJoin) {
          this.fillJoinedRecordingId(recovered, detail.joinId);
        }
        return;
      }
      if (this.activeJoin !== null && this.activeJoin.joinId !== '' && this.activeJoin.joinId !== detail.joinId) {
        if (this.pendingJoinedDetail !== null && this.pendingJoinedDetail.joinId === detail.joinId) {
          this.pendingJoinedDetail = null;
        }
        return;
      }
      if (!recovered) {
        this.pendingJoinedDetail = detail;
        this.installMinimalJoinedView(detail, model);
        return;
      }
      if (recovered.state === 'joined') {
        const validated = this.resolveValidatedJoinUpdate(recovered, this.activeJoin);
        this.applyRecoveredOccurrenceJoin(
          validated, detail.provider, detail.eventId,
          detail.start || '', detail.end || '', detail.pageFrom || '', model
        );
        this.activeJoinConfirmedSeq = Math.max(this.activeJoinConfirmedSeq, detailSeq);
        this.pendingJoinedDetail = null;
      } else if ((recovered.state === 'cancelled' || recovered.state === 'failed') && detail.joinIdMatchesState) {
        // Newer authoritative per-join GET says this confirmed joinId is now cancelled/failed; treat as final.
        this.pendingJoinedDetail = null;
        this.activeJoinConfirmedSeq = 0;
        this.applyRecoveredOccurrenceJoin(
          recovered, detail.provider, detail.eventId,
          detail.start || '', detail.end || '', detail.pageFrom || '', model
        );
      } else if (recovered.state === 'waiting' && detail.joinIdMatchesState) {
        // Impossible backward lag (joined -> waiting): retain minimal joined view and pending detail for retry.
        this.pendingJoinedDetail = detail;
        this.installMinimalJoinedView(detail, model);
      } else if ((recovered.state === 'cancelled' || recovered.state === 'failed') && !detail.joinIdMatchesState) {
        // Uncorrelated candidate join ID is definitively terminal: refute it and clean matching requested-only
        // evidence without clearing independent event-level or confirmed joined observations.
        const occKey = detail.eventId !== '' ? this.normalizedOccurrenceKey(detail.provider, detail.eventId) : '';
        if (detail.eventId !== '' && detail.joinId.trim() !== '') {
          this.recordRefutedJoinId(detail.provider, detail.eventId, detail.joinId);
          if (this.applyJoinStateToBookings(null, detail.joinId, recovered.state)) {
            this.collectionRevision += 1;
          }
          const stored = occKey !== '' ? this.observedAffirmativeOccurrences.get(occKey) : undefined;
          if (stored !== undefined && stored.joinId === detail.joinId && stored.source === 'requested') {
            this.observedAffirmativeOccurrences.delete(occKey);
          }
          this.bookingsSnapshotCurrent = false;
          this.dataRevision += 1;
        }
        if (detail.joinId.trim() !== '') {
          this.clearMatchingActiveJoinOnNotFound(detail.joinId, occKey, detail.provider, model);
        }
        this.pendingJoinedDetail = detail.eventId !== ''
          ? {
            provider: detail.provider,
            eventId: detail.eventId,
            joinId: '',
            joinIdMatchesState: false,
            start: detail.start || '',
            end: detail.end || '',
            pageFrom: detail.pageFrom || ''
          }
          : null;
      } else {
        // Non-terminal uncorrelated waiting response without authoritative terminal/404 refutation:
        // drop the uncorrelated joinId while keeping the occurrence target for later hydration.
        this.pendingJoinedDetail = detail.eventId !== ''
          ? {
            provider: detail.provider,
            eventId: detail.eventId,
            joinId: '',
            joinIdMatchesState: false,
            start: detail.start || '',
            end: detail.end || '',
            pageFrom: detail.pageFrom || ''
          }
          : null;
      }
    } catch (joinErr) {
      if (!current() || !detailCurrent()) return;
      if (joinErr instanceof HttpFailure &&
        (joinErr.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(joinErr.code || '')))) {
        this.handleHttpError(joinErr as Object, 'join');
        return;
      }
      // Superseded detail failures/404s or in-flight submits/cancellations must not erase newer enrichment or rewrite pendingJoinedDetail.
      const cancellingSameErr = this.cancellingJoin && this.activeJoin !== null && this.activeJoin.joinId === detail.joinId;
      if (cancellingSameErr) {
        this.pendingJoinedDetail = detail;
        this.needsPostCancelReconcileRefresh = true;
        return;
      }
      if (this.joinDetailSerial !== detailSeq || this.submittingJoin) return;
      if (this.activeJoin !== null && this.activeJoin.joinId !== '' && this.activeJoin.joinId !== detail.joinId) {
        if (this.pendingJoinedDetail !== null && this.pendingJoinedDetail.joinId === detail.joinId) {
          this.pendingJoinedDetail = null;
        }
        return;
      }
      if (joinErr instanceof HttpFailure && joinErr.status === 404 &&
        decodeMeetingsErrorCode(joinErr.code || '') === 'not_found') {
        if (detail.joinIdMatchesState) {
          if (this.activeJoin !== null && this.activeJoin.joinId === detail.joinId &&
            this.activeJoin.provider === detail.provider) {
            this.settleCurrentJoinNotFound(model, detail.joinId, detail.provider, detail.eventId, 'hydrate');
          } else if (this.activeJoin === null) {
            // Intentionally skip joinTransitionRevision bump: no active join is displayed while settling an orphaned detail GET.
            if (detail.joinId.trim() !== '') {
              this.recordJoinState(detail.provider, detail.joinId, false, undefined, model);
            }
            this.pendingJoinedDetail = null;
            this.activeJoinConfirmedSeq = 0;
            const fallbackTarget: LastJoinTarget | null = detail.eventId !== ''
              ? { provider: detail.provider, eventId: detail.eventId, input: '' }
              : null;
            if (detail.eventId !== '' && detail.joinId.trim() !== '') {
              this.recordRefutedJoinId(detail.provider, detail.eventId, detail.joinId);
            }
            this.settleAndPropagateJoinTransition(fallbackTarget, detail.joinId, '');
            this.dataRevision += 1;
          } else {
            this.pendingJoinedDetail = null;
          }
        } else {
          const occKey = detail.eventId !== '' ? this.normalizedOccurrenceKey(detail.provider, detail.eventId) : '';
          if (detail.eventId !== '' && detail.joinId.trim() !== '') {
            this.recordRefutedJoinId(detail.provider, detail.eventId, detail.joinId);
            if (this.applyJoinStateToBookings(null, detail.joinId, '')) {
              this.collectionRevision += 1;
            }
            const stored = occKey !== '' ? this.observedAffirmativeOccurrences.get(occKey) : undefined;
            if (stored !== undefined && stored.joinId === detail.joinId && stored.source === 'requested') {
              this.observedAffirmativeOccurrences.delete(occKey);
            }
            this.bookingsSnapshotCurrent = false;
          }
          if (detail.joinId.trim() !== '') {
            this.clearMatchingActiveJoinOnNotFound(detail.joinId, occKey, detail.provider, model);
          }
          this.pendingJoinedDetail = detail.eventId !== ''
            ? {
              provider: detail.provider,
              eventId: detail.eventId,
              joinId: '',
              joinIdMatchesState: false,
              start: detail.start || '',
              end: detail.end || '',
              pageFrom: detail.pageFrom || ''
            }
            : null;
        }
      } else {
        // Transient join-detail failure does not re-latch the mutation barrier; keep target for retry.
        this.pendingJoinedDetail = detail;
        this.installMinimalJoinedView(detail, model);
      }
    }
  }

  private resolvePendingJoinReconcile(
    pendingJoin: PendingUncertainJoin,
    upcomingEvents: readonly MeetingOccurrenceView[],
    committedBookings: readonly MeetingBookingView[]
  ): ConfirmedJoinMatch | null {
    return resolvePendingJoinReconcileHelper(pendingJoin, upcomingEvents, committedBookings, this.refutedJoinIds);
  }

  private isPendingBookingReconcileConfirmed(
    pending: PendingBookingReconcile,
    upcomingEvents: readonly MeetingOccurrenceView[],
    committedBookings: readonly MeetingBookingView[]
  ): boolean {
    return isPendingBookingReconcileConfirmedHelper(pending, upcomingEvents, committedBookings);
  }

  private needsSkipSeriesTargetedRevisit(
    pending: PendingBookingReconcile,
    upcoming: MeetingsUpcomingView | null,
    committedBookings: readonly MeetingBookingView[]
  ): string {
    return needsSkipSeriesTargetedRevisitHelper(
      pending,
      upcoming,
      committedBookings,
      MeetingsBookingModel.MAX_UPCOMING_EVENTS_PER_PAGE
    );
  }

  async refresh(
    model: ClientModel,
    days: number = 14,
    preserveError: boolean = false,
    acknowledgeUnconfirmedNotice: boolean = !preserveError
  ): Promise<void> {
    const collections = this.refreshInternal(model, days, {
      preserveError: preserveError,
      acknowledgeUnconfirmedNotice: acknowledgeUnconfirmedNotice,
      isReadyFollowUp: false,
      forceHydratePendingDetail: false
    });
    const recovery = this.restoreWaitingJoin(model, acknowledgeUnconfirmedNotice);
    await collections;
    await recovery;
  }

  private async refreshInternal(
    model: ClientModel,
    days: number,
    opts: MeetingsRefreshOptions
  ): Promise<void> {
    const preserveError = opts.preserveError;
    const acknowledgeUnconfirmedNotice = opts.acknowledgeUnconfirmedNotice;
    const isReadyFollowUp = opts.isReadyFollowUp;
    const forceHydratePendingDetail = opts.forceHydratePendingDetail;
    if (!model.connected || model.demo || !isMeetingsJoinSupported(model.features)) {
      this.reset();
      return;
    }
    const nextOwner = this.scopeOwnerKey(model);
    if (this.ownerKey && this.ownerKey !== nextOwner) {
      this.reset();
    }
    this.ownerKey = nextOwner;
    const startWaitRev = MeetingWaitStore.revisionFor(model, this.waitStore);

    this.loadMoreSerial += 1;
    this.loadingMore = false;
    const current = this.captureRefreshGuard(model);
    const seq = this.refreshSerial;
    const startJoinRev = this.joinTransitionRevision;
    const startJoinSerial = this.joinSerial;
    const startBookingSerial = this.bookingSerial;
    const startOccRevs: Map<string, number> = new Map<string, number>(this.occurrenceJoinRevision);
    const startStaleRev = this.bookingsStaleRevision;
    this.loading = true;
    if (!preserveError) {
      this.clearAllErrors();
    }
    try {
      let upcoming: MeetingsUpcomingView | null = null;
      let upcomingErr: Object | null = null;
      let primaryReadSeq = 0;
      try {
        const upcomingDispatchGrantVer = this.grantLinkVersion;
        primaryReadSeq = ++this.providerReadSeq;
        const upcomingRes = await model.repo().call(meetingsUpcomingPath(days), 'GET', undefined, '', current);
        if (!current()) return;
        upcoming = parseAuthoritativeMeetingsUpcoming(upcomingRes);
        if (!upcoming) {
          this.providersSnapshotCurrent = false;
          upcomingErr = new Error('malformed_upcoming');
        } else {
          // Commit validated provider/grant state immediately and evict non-ready providers' cached events
          // so obsolete cards/grant links cannot remain visible on /bookings failures.
          this.applyValidatedRevisitProviders(upcoming.providers, startOccRevs, false, upcomingDispatchGrantVer, primaryReadSeq);
          // Early publication of per-occurrence affirmative evidence before awaiting /bookings.
          const readyUpcomingEvents = filterEventsForReadyProviders(upcoming.events, upcoming.providers);
          if (this.reconcileObservedAffirmativeFromEvents(readyUpcomingEvents, startOccRevs, false)) {
            this.collectionRevision += 1;
          }
          this.dataRevision += 1;
          if (this.joinTransitionRevision === startJoinRev && this.joinSerial === startJoinSerial) {
            this.invalidateRetryTargetFromEvents(readyUpcomingEvents, startOccRevs);
          }
        }
      } catch (upError) {
        if (!current()) return;
        this.providersSnapshotCurrent = false;
        if (upError instanceof HttpFailure &&
          (upError.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(upError.code || '')))) {
          this.bookingsSnapshotCurrent = false;
          this.upcomingSnapshotCurrent = false;
          this.collectionRevision += 1;
          this.handleHttpError(upError as Object, 'refresh');
          this.dataRevision += 1;
          return;
        }
        upcomingErr = upError as Object;
      }
      const bookingsRes = await model.repo().call(MEETINGS_BOOKINGS_PATH, 'GET', undefined, '', current);
      if (!current()) return;
      const parsedBookings = parseAuthoritativeMeetingBookings(bookingsRes);
      if (!parsedBookings) {
        this.bookingsSnapshotCurrent = false;
        this.upcomingSnapshotCurrent = false;
        this.setLaneError('refresh', 'unknown', '');
        if (!preserveError && this.joinReconcileRequired && this.pendingUncertainJoin !== null) {
          this.joinReconcileBookingsUnavailable = true;
        }
        this.collectionRevision += 1;
        this.dataRevision += 1;
        return;
      }
      if (this.joinTransitionRevision !== startJoinRev) {
        this.bookingsSnapshotCurrent = false;
        this.upcomingSnapshotCurrent = false;
        this.collectionRevision += 1;
        if (!this.suspended) {
          void this.refresh(model, days, true);
        }
        return;
      }
      // Commit validated /bookings independently so calendar outages do not block standalone typed booking management.
      const wasReconciling = this.reconcileRequired;
      const pendingReconcile = this.pendingBookingReconcile;
      const wasJoinReconciling = this.joinReconcileRequired;
      const pendingJoin = this.pendingUncertainJoin;
      let skipRevisitFrom = '';
      this.bookings = parsedBookings.bookings.slice();
      this.bookingsLoaded = true;
      this.bookingsSnapshotCurrent = true;
      this.ruleBookingsCurrent = (this.bookingsStaleRevision === startStaleRev);
      this.hiddenByError = false;
      if (upcoming !== null) {
        // Primary /upcoming already published and fenced providers via applyValidatedRevisitProviders().
        const effectiveProviders = this.providerPublishedSeq > primaryReadSeq ? this.providers : upcoming.providers;
        let newerProviderBecameReady = false;
        if (this.providerPublishedSeq > primaryReadSeq) {
          const upcomingReady: Set<string> = new Set<string>();
          for (let i = 0; i < upcoming.providers.length; i += 1) {
            if (upcoming.providers[i].calendar === 'ready') {
              upcomingReady.add(upcoming.providers[i].provider);
            }
          }
          for (let i = 0; i < this.providers.length; i += 1) {
            if (this.providers[i].calendar === 'ready' && !upcomingReady.has(this.providers[i].provider)) {
              newerProviderBecameReady = true;
              break;
            }
          }
        }
        this.paginationProviderStatus.clear();
        this.paginationOmittedReadyProviders.clear();
        for (let i = 0; i < effectiveProviders.length; i += 1) {
          this.paginationProviderStatus.set(effectiveProviders[i].provider, effectiveProviders[i].calendar);
        }
        this.events = filterEventsForReadyProviders(upcoming.events, effectiveProviders);
        // Runs strictly AFTER replacing `this.events` so only newly visible occurrences clear stale guards.
        for (let i = 0; i < this.events.length; i += 1) {
          const evKey = this.normalizedOccurrenceKey(this.events[i].provider, this.events[i].eventId);
          if (evKey !== '') {
            this.unconfirmedBookingOccurrences.delete(evKey);
          }
        }
        this.occurrencePageFrom.clear();
        this.upcomingPages = 1;
        const firstCursor = this.computeNextUpcomingCursor(upcoming, '', true);
        this.until = firstCursor.nextUntil;
        this.upcomingWindowTruncated = firstCursor.truncated;
        this.upcomingSnapshotCurrent = !newerProviderBecameReady;
        this.clearLaneError('refresh');
        if (acknowledgeUnconfirmedNotice && !wasJoinReconciling && !this.joinReconcileRequired) {
          this.clearJoinUnconfirmedState();
        }
        if (wasReconciling) {
          if (pendingReconcile !== null &&
            this.isPendingBookingReconcileConfirmed(pendingReconcile, this.events, this.bookings)) {
            this.reconcileRequired = false;
            this.pendingBookingReconcile = null;
            if (this.errorOwnerLane === 'booking' &&
              (this.lastErrorCode === 'unknown' || this.lastErrorCode === 'booking_unconfirmed')) {
              this.clearLaneError('booking');
            }
          } else if (pendingReconcile !== null) {
            skipRevisitFrom = this.needsSkipSeriesTargetedRevisit(pendingReconcile, upcoming, this.bookings);
            if (skipRevisitFrom !== '') {
              this.reconcileRequired = true;
              this.pendingBookingReconcile = pendingReconcile;
            } else {
              this.reconcileRequired = false;
              this.pendingBookingReconcile = null;
              this.setLaneError('booking', 'booking_unconfirmed', '');
            }
          } else {
            this.reconcileRequired = false;
            this.pendingBookingReconcile = null;
          }
        } else {
          this.reconcileRequired = false;
          this.pendingBookingReconcile = null;
        }
      } else {
        this.upcomingSnapshotCurrent = false;
        if (upcomingErr instanceof HttpFailure) {
          this.handleHttpError(upcomingErr as Object, 'refresh');
        } else {
          this.setLaneError('refresh', 'unknown', '');
        }
        if (wasReconciling) {
          if (pendingReconcile === null) {
            this.reconcileRequired = false;
          } else if (this.isPendingBookingReconcileConfirmed(pendingReconcile, [], this.bookings)) {
            this.reconcileRequired = false;
            this.pendingBookingReconcile = null;
            if (this.errorOwnerLane === 'booking' &&
              (this.lastErrorCode === 'unknown' || this.lastErrorCode === 'booking_unconfirmed')) {
              this.clearLaneError('booking');
            }
          } else if (pendingReconcile.op === 'cancel' || pendingReconcile.op === 'repair' ||
            pendingReconcile.op === 'skip_rule' ||
            pendingReconcile.op === 'skip_series' ||
            (pendingReconcile.op === 'create' && pendingReconcile.eventId === '')) {
            this.reconcileRequired = false;
            this.pendingBookingReconcile = null;
            this.setLaneError('booking', 'booking_unconfirmed', '');
          } else {
            // Release the global barrier once authoritative /bookings commits so calendar outages
            // cannot indefinitely block unrelated typed bookings or cancellations.
            if (pendingReconcile.op === 'create' && pendingReconcile.eventId !== '') {
              this.addUnconfirmedBookingOccurrence(pendingReconcile.provider, pendingReconcile.eventId);
            }
            this.reconcileRequired = false;
            this.pendingBookingReconcile = null;
            this.setLaneError('booking', 'booking_unconfirmed', '');
          }
        }
      }
      // Complete synchronous snapshot publication: malformed/failed /bookings exited above so bookings are fresh.
      this.preserveConfirmedActiveJoinedOnCollections(true, upcoming !== null);
      this.reconcileObservedAffirmativeOnRefresh(
        upcoming,
        upcoming !== null ? this.events : [],
        this.bookings,
        /* bookingsFresh= */ true,
        startOccRevs
      );
      if (this.joinTransitionRevision === startJoinRev && this.joinSerial === startJoinSerial) {
        this.invalidateRetryTargetIfAffirmativelyJoined(upcoming !== null, true, startOccRevs);
      }
      const promotedDetail = (this.joinTransitionRevision === startJoinRev && this.joinSerial === startJoinSerial)
        ? this.promoteActiveJoinFromBookings()
        : null;
      this.collectionRevision += 1;
      this.dataRevision += 1;
      let effectiveProviders: readonly MeetingProviderView[] | null = upcoming !== null ? upcoming.providers : null;
      let needsReadyProviderRefresh = false;
      if (skipRevisitFrom !== '' && pendingReconcile !== null) {
        const bookingReconcileCurrent = (): boolean =>
          current() &&
          this.bookingSerial === startBookingSerial &&
          this.reconcileRequired &&
          this.pendingBookingReconcile === pendingReconcile;
        try {
          const skipDispatchGrantVer = this.grantLinkVersion;
          const skipReadSeq = ++this.providerReadSeq;
          const skipRes = await model.repo().call(meetingsUpcomingPath(days, skipRevisitFrom), 'GET', undefined, '', bookingReconcileCurrent);
          if (!current()) return;
          if (bookingReconcileCurrent()) {
            const skipRevisit = parseAuthoritativeMeetingsUpcoming(skipRes);
            if (skipRevisit !== null) {
              const skipProv = this.applyValidatedRevisitProviders(skipRevisit.providers, startOccRevs, true, skipDispatchGrantVer, skipReadSeq);
              if (skipProv.becameReady) {
                needsReadyProviderRefresh = true;
              }
              effectiveProviders = skipRevisit.providers;
            }
            const skipConfirmed = skipRevisit !== null &&
              this.isPendingBookingReconcileConfirmed(
                pendingReconcile,
                filterEventsForReadyProviders(skipRevisit.events, skipRevisit.providers),
                this.bookings
              );
            this.reconcileRequired = false;
            this.pendingBookingReconcile = null;
            if (skipConfirmed) {
              if (this.errorOwnerLane === 'booking' &&
                (this.lastErrorCode === 'unknown' || this.lastErrorCode === 'booking_unconfirmed')) {
                this.clearLaneError('booking');
              }
            } else {
              this.setLaneError('booking', 'booking_unconfirmed', '');
            }
            this.collectionRevision += 1;
            this.dataRevision += 1;
          }
        } catch (skipErr) {
          if (!current()) return;
          if (bookingReconcileCurrent()) {
            if (skipErr instanceof HttpFailure &&
              (skipErr.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(skipErr.code || '')))) {
              this.handleHttpError(skipErr as Object, 'refresh');
              return;
            }
            this.reconcileRequired = false;
            this.pendingBookingReconcile = null;
            this.setLaneError('booking', 'booking_unconfirmed', '');
            this.collectionRevision += 1;
            this.dataRevision += 1;
          }
        }
      }
      if (wasJoinReconciling && pendingJoin !== null) {
        const recoveryCurrent = (): boolean =>
          current() && this.joinSerial === startJoinSerial && this.joinReconcileRequired;
        const detailCurrent = (): boolean => current() && this.joinSerial === startJoinSerial;
        let lastJoinCheckedUpcoming: MeetingsUpcomingView | null = upcoming;
        let match = this.resolvePendingJoinReconcile(
          pendingJoin,
          upcoming !== null ? this.events : [],
          this.bookings
        );
        let coveredForRelease = pendingJoin.eventId === '' ||
          this.isUpcomingWindowCoveringPending(upcoming, pendingJoin, null);
        let queriedRevisitFrom = '';
        let matchedRevisitEvent: MeetingOccurrenceView | null = null;
        if ((match === null || match.state !== 'joined') && pendingJoin.eventId !== '' && !coveredForRelease &&
          effectiveProviders !== null && this.isProviderCalendarReady(effectiveProviders, pendingJoin.provider)) {
          const revisitFrom = isStrictRfc3339Timestamp(pendingJoin.pageFrom)
            ? pendingJoin.pageFrom
            : (isStrictRfc3339Timestamp(pendingJoin.start) ? pendingJoin.start : '');
          if (revisitFrom !== '') {
            queriedRevisitFrom = revisitFrom;
            try {
              const revisitDispatchGrantVer = this.grantLinkVersion;
              const revisitReadSeq = ++this.providerReadSeq;
              const revisitRes = await model.repo().call(meetingsUpcomingPath(days, revisitFrom), 'GET', undefined, '', recoveryCurrent);
              if (!current()) return;
              if (recoveryCurrent()) {
                const revisit = parseAuthoritativeMeetingsUpcoming(revisitRes);
                if (revisit) {
                  const revProv = this.applyValidatedRevisitProviders(revisit.providers, startOccRevs, true, revisitDispatchGrantVer, revisitReadSeq);
                  if (revProv.becameReady) {
                    needsReadyProviderRefresh = true;
                  }
                  effectiveProviders = revisit.providers;
                  lastJoinCheckedUpcoming = revisit;
                  const revisitEvents = filterEventsForReadyProviders(revisit.events, revisit.providers);
                  const pendingKey = this.normalizedOccurrenceKey(pendingJoin.provider, pendingJoin.eventId);
                  for (let ri = 0; ri < revisitEvents.length; ri += 1) {
                    if (this.normalizedOccurrenceKey(revisitEvents[ri].provider, revisitEvents[ri].eventId) === pendingKey) {
                      matchedRevisitEvent = revisitEvents[ri];
                      break;
                    }
                  }
                  match = this.resolvePendingJoinReconcile(pendingJoin, revisitEvents, this.bookings);
                  coveredForRelease = this.isUpcomingWindowCoveringPending(revisit, pendingJoin, parseStrictRfc3339Ms(revisitFrom));
                } else {
                  coveredForRelease = false;
                }
              }
            } catch (revisitErr) {
              if (!current()) return;
              if (recoveryCurrent() && revisitErr instanceof HttpFailure &&
                (revisitErr.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(revisitErr.code || '')))) {
                this.handleHttpError(revisitErr as Object, 'refresh');
                return;
              }
              coveredForRelease = false;
            }
          }
        }
        // Make one bounded 1-day revisit from target start when the prior window did not cover the occurrence
        // (either because it was saturated OR because a rescheduled occurrence moved past the old cursor).
        const isPriorJoinWindowSaturated = lastJoinCheckedUpcoming !== null &&
          lastJoinCheckedUpcoming.events.length >= MeetingsBookingModel.MAX_UPCOMING_EVENTS_PER_PAGE;
        const canTryStartRevisit = lastJoinCheckedUpcoming !== null &&
          isStrictRfc3339Timestamp(pendingJoin.start) &&
          ((isPriorJoinWindowSaturated && !(days === 1 && queriedRevisitFrom === pendingJoin.start)) ||
            (!isPriorJoinWindowSaturated && queriedRevisitFrom !== pendingJoin.start));
        if (recoveryCurrent() &&
          (match === null || match.state === 'requested') &&
          !coveredForRelease &&
          pendingJoin.eventId !== '' &&
          effectiveProviders !== null &&
          this.isProviderCalendarReady(effectiveProviders, pendingJoin.provider) &&
          canTryStartRevisit) {
          try {
            const narrowDispatchGrantVer = this.grantLinkVersion;
            const narrowReadSeq = ++this.providerReadSeq;
            const narrowRes = await model.repo().call(meetingsUpcomingPath(1, pendingJoin.start), 'GET', undefined, '', recoveryCurrent);
            if (!current()) return;
            if (recoveryCurrent()) {
              const narrowRevisit = parseAuthoritativeMeetingsUpcoming(narrowRes);
              if (narrowRevisit) {
                const narProv = this.applyValidatedRevisitProviders(narrowRevisit.providers, startOccRevs, true, narrowDispatchGrantVer, narrowReadSeq);
                if (narProv.becameReady) {
                  needsReadyProviderRefresh = true;
                }
                effectiveProviders = narrowRevisit.providers;
                lastJoinCheckedUpcoming = narrowRevisit;
                const narrowEvents = filterEventsForReadyProviders(narrowRevisit.events, narrowRevisit.providers);
                const pendingKey = this.normalizedOccurrenceKey(pendingJoin.provider, pendingJoin.eventId);
                for (let ni = 0; ni < narrowEvents.length; ni += 1) {
                  if (this.normalizedOccurrenceKey(narrowEvents[ni].provider, narrowEvents[ni].eventId) === pendingKey) {
                    matchedRevisitEvent = narrowEvents[ni];
                    break;
                  }
                }
                match = this.resolvePendingJoinReconcile(pendingJoin, narrowEvents, this.bookings);
                coveredForRelease = this.isUpcomingWindowCoveringPending(narrowRevisit, pendingJoin, parseStrictRfc3339Ms(pendingJoin.start));
              } else {
                coveredForRelease = false;
              }
            }
          } catch (narrowErr) {
            if (!current()) return;
            if (recoveryCurrent() && narrowErr instanceof HttpFailure &&
              (narrowErr.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(narrowErr.code || '')))) {
              this.handleHttpError(narrowErr as Object, 'refresh');
              return;
            }
            coveredForRelease = false;
          }
        }
        if (!recoveryCurrent()) return;
        const pendingProviderUnavailable = pendingJoin.eventId !== '' &&
          effectiveProviders !== null &&
          !this.isProviderCalendarReady(effectiveProviders, pendingJoin.provider);
        const pendingCalendarSaturated = pendingJoin.eventId !== '' &&
          !coveredForRelease &&
          !pendingProviderUnavailable &&
          lastJoinCheckedUpcoming !== null &&
          lastJoinCheckedUpcoming.events.length >= MeetingsBookingModel.MAX_UPCOMING_EVENTS_PER_PAGE;
        const pendingCalendarUnavailable = pendingJoin.eventId !== '' &&
          !coveredForRelease &&
          !pendingProviderUnavailable &&
          !pendingCalendarSaturated &&
          (!preserveError || this.joinReconcileCalendarUnavailable);
        if (this.cancellingJoin) {
          // Cancellation owns the active join attempt; defer joined/waiting/requested and non-join reconciliation
          // (no-match clear, stale-clear, and label updates) until DELETE settles so hydration cannot bump
          // activeJoinAttemptId or discard the DELETE ACK.
          this.needsPostCancelReconcileRefresh = true;
          this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, false);
          this.dataRevision += 1;
        } else if (match !== null && match.state === 'joined') {
          const joinedTarget: LastJoinTarget = {
            provider: match.provider,
            eventId: match.eventId,
            input: ''
          };
          this.joinReconcileRequired = false;
          this.joinReconcileProviderUnavailable = false;
          this.joinReconcileCalendarSaturated = false;
          this.joinReconcileCalendarUnavailable = false;
          this.joinReconcileBookingsUnavailable = false;
          this.joinReconcileDetailUnavailable = false;
          this.joinUnconfirmedNotice = false;
          this.pendingUncertainJoin = null;
          if (this.lastJoinTarget !== null &&
            this.lastJoinTarget.provider === match.provider &&
            this.lastJoinTarget.eventId === match.eventId) {
            this.setLastJoinTarget(null);
          }
          if (this.activeJoinEventTarget !== null &&
            this.activeJoinEventTarget.provider === match.provider &&
            this.activeJoinEventTarget.eventId === match.eventId) {
            this.activeJoinEventTarget = null;
          }
          const evJoinedChanged = this.applyJoinStateToEvents(joinedTarget, 'joined');
          const bkJoinedChanged = this.applyJoinStateToBookings(joinedTarget, match.joinIdMatchesState ? match.joinId : '', 'joined');
          if (evJoinedChanged || bkJoinedChanged) {
            this.collectionRevision += 1;
          }
          if (match.eventId !== '') {
            const resolvedJoinId = match.joinIdMatchesState ? match.joinId : '';
            const resolvedSource: ObservedAffirmativeSource = resolvedJoinId !== '' ? 'confirmed' : 'event';
            this.setObservedAffirmativeOccurrence(match.provider, match.eventId, resolvedJoinId, resolvedSource);
          }
          const matchOccKey = match.eventId !== '' ? this.normalizedOccurrenceKey(match.provider, match.eventId) : '';
          const visibleInEvents = matchOccKey !== '' && this.eventsByOccurrenceMap().has(matchOccKey);
          if (match.joinId === '' && !visibleInEvents && !bkJoinedChanged && this.activeJoin === null) {
            // Later-page ID-less joined confirmation: show read-only joined status without fabricating a joinId.
            const fallbackMeta = this.resolveOccurrenceDisplayMeta(match.provider, match.eventId);
            const nextPrivate = (matchedRevisitEvent !== null && matchedRevisitEvent.isPrivate) || fallbackMeta.isPrivate;
            const revisitLabel = (!nextPrivate && matchedRevisitEvent !== null)
              ? safeMeetingJoinDisplayLabel(
                  matchedRevisitEvent.title,
                  matchedRevisitEvent.meetingDisplay,
                  false
                )
              : '';
            const nextLabel = nextPrivate ? '' : (revisitLabel || fallbackMeta.label);
            this.activeJoinLabel = nextLabel;
            this.activeJoinPrivate = nextPrivate;
            this.activeJoinCancelLate = false;
            this.activeJoinOriginTarget = this.resolveOriginTargetForRecoveredJoin(
              false, match.provider, match.eventId, pendingJoin.start, pendingJoin.end, pendingJoin.pageFrom, nextLabel, nextPrivate
            );
            this.activeJoinEventTarget = null;
            this.setActiveJoin({
              provider: match.provider, joinId: '', state: 'joined', recordingId: '',
              reason: '', message: '', giveUpAt: '', retryable: false, action: 'none'
            }, true);
          }
          if (this.errorOwnerLane === 'join' && this.lastErrorCode === 'join_unconfirmed') {
            this.clearLaneError('join');
          }
          // Fence any older in-flight poll/hydration while allowing the upcoming hydration GET to run post-confirmation.
          this.activeJoinConfirmedSeq = ++this.joinDetailSerial;
          this.dataRevision += 1;
          const detailTarget: PendingJoinedDetail = {
            provider: match.provider,
            eventId: match.eventId,
            joinId: match.joinId,
            joinIdMatchesState: match.joinIdMatchesState,
            start: pendingJoin.start,
            end: pendingJoin.end,
            pageFrom: pendingJoin.pageFrom
          };
          this.pendingJoinedDetail = detailTarget;
          await this.hydrateJoinedDetail(model, detailTarget, current, detailCurrent);
        } else if (match !== null && (match.state === 'waiting' || match.state === 'requested') && match.joinId !== '') {
          const isConfirmedWaitingMatch = match.state === 'waiting' && match.joinIdMatchesState;
          const joinPath = meetingsJoinPollPath(match.joinId);
          if (joinPath) {
            const detailSeq = ++this.joinDetailSerial;
            try {
              const joinRes = await model.repo().call(joinPath, 'GET', undefined, '', recoveryCurrent);
              if (!current()) return;
              if (recoveryCurrent()) {
                const recovered = parseAuthoritativeMeetingJoin(joinRes, match.joinId, match.provider);
                const isSuperseded = this.joinDetailSerial !== detailSeq;
                const predatesConfirmedJoined = this.activeJoin !== null &&
                  this.activeJoin.joinId === match.joinId &&
                  this.activeJoin.state === 'joined' &&
                  detailSeq < this.activeJoinConfirmedSeq;
                // `match.state === 'joined'` is handled by the preceding branch (`hydrateJoinedDetail` covers `joined -> terminal`).
                const conclusiveTerminalMatch =
                  isConfirmedWaitingMatch ||
                  (match.state === 'requested' && coveredForRelease);
                if (isSuperseded || predatesConfirmedJoined || this.submittingJoin || this.cancellingJoin) {
                  // Superseded or pre-confirmation detail reads may only fill an empty recordingId on the same confirmed joined ID.
                  if (!this.submittingJoin && !this.cancellingJoin) {
                    this.fillJoinedRecordingId(recovered, match.joinId);
                  }
                  if (this.joinReconcileRequired && this.pendingUncertainJoin === pendingJoin) {
                    this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, false);
                    if (this.cancellingJoin) {
                      this.needsPostCancelReconcileRefresh = true;
                    }
                  }
                } else if (recovered && (recovered.state === 'waiting' || recovered.state === 'joined' || conclusiveTerminalMatch)) {
                  if (recovered.state === 'waiting' && this.isWaitRevisionStale(model, startWaitRev)) {
                    this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, false);
                    this.dataRevision += 1;
                  } else {
                    this.joinReconcileRequired = false;
                    this.joinReconcileProviderUnavailable = false;
                    this.joinReconcileCalendarSaturated = false;
                    this.joinReconcileCalendarUnavailable = false;
                    this.joinReconcileBookingsUnavailable = false;
                    this.joinReconcileDetailUnavailable = false;
                    this.joinUnconfirmedNotice = false;
                    this.pendingUncertainJoin = null;
                    if (this.errorOwnerLane === 'join' && this.lastErrorCode === 'join_unconfirmed') {
                      this.clearLaneError('join');
                    }
                    this.applyRecoveredOccurrenceJoin(recovered, match.provider, match.eventId, pendingJoin.start, pendingJoin.end, pendingJoin.pageFrom, model, startWaitRev);
                    if (recovered.state === 'joined') {
                      this.activeJoinConfirmedSeq = Math.max(this.activeJoinConfirmedSeq, detailSeq);
                      if (recovered.recordingId !== '' && this.pendingJoinedDetail !== null && this.pendingJoinedDetail.joinId === match.joinId) {
                        this.pendingJoinedDetail = null;
                      }
                    } else if (recovered.state === 'failed' || recovered.state === 'cancelled') {
                      this.activeJoinConfirmedSeq = 0;
                    }
                  }
                } else if (recovered) {
                  // Uncorrelated requested-only candidate ID returned failed/cancelled while occurrence is waiting
                  // or calendar coverage is missing: update only matching booking row(s), remember dead ID, and retain barrier.
                  if (this.applyJoinStateToBookings(null, match.joinId, recovered.state)) {
                    this.collectionRevision += 1;
                  }
                  this.recordRefutedJoinId(match.provider, match.eventId, match.joinId);
                  const occKey = this.normalizedOccurrenceKey(match.provider, match.eventId);
                  const stored = occKey !== '' ? this.observedAffirmativeOccurrences.get(occKey) : undefined;
                  if (match.state === 'waiting') {
                    if (stored === undefined || stored.joinId === match.joinId) {
                      this.setObservedAffirmativeOccurrence(match.provider, match.eventId, '', 'event');
                    }
                  } else if (stored !== undefined && stored.joinId === match.joinId && stored.source === 'requested') {
                    this.observedAffirmativeOccurrences.delete(occKey);
                  }
                  this.bookingsSnapshotCurrent = false;
                  this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, false);
                  this.dataRevision += 1;
                } else {
                  // Malformed detail response: restore minimal waiting controls when confirmed, or unlock requested-only on deliberate refresh.
                  if (isConfirmedWaitingMatch) {
                    this.installMinimalWaitingView(match.provider, match.eventId, match.joinId, pendingJoin.start, pendingJoin.end, pendingJoin.pageFrom, model, startWaitRev);
                  }
                  const detailOutageUnlock = match.state === 'requested' && (!preserveError || this.joinReconcileDetailUnavailable);
                  this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, detailOutageUnlock);
                  this.dataRevision += 1;
                }
              }
            } catch (joinErr) {
              if (!current()) return;
              if (recoveryCurrent()) {
                if (joinErr instanceof HttpFailure &&
                  (joinErr.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(joinErr.code || '')))) {
                  this.handleHttpError(joinErr as Object, 'join');
                  return;
                }
                const detailStillCurrent = this.joinDetailSerial === detailSeq &&
                  !this.submittingJoin &&
                  !this.cancellingJoin &&
                  !(this.activeJoin !== null &&
                    this.activeJoin.joinId === match.joinId &&
                    this.activeJoin.state === 'joined' &&
                    detailSeq < this.activeJoinConfirmedSeq);
                if (detailStillCurrent) {
                  if (joinErr instanceof HttpFailure && joinErr.status === 404 &&
                    decodeMeetingsErrorCode(joinErr.code || '') === 'not_found') {
                    if (match.state === 'requested') {
                      // Clean up refuted requested-only row & observation on both covered and uncovered 404s.
                      if (this.applyJoinStateToBookings(null, match.joinId, '')) {
                        this.collectionRevision += 1;
                      }
                      this.recordRefutedJoinId(match.provider, match.eventId, match.joinId);
                      const occKey = this.normalizedOccurrenceKey(match.provider, match.eventId);
                      const stored = occKey !== '' ? this.observedAffirmativeOccurrences.get(occKey) : undefined;
                      if (stored !== undefined && stored.joinId === match.joinId && stored.source === 'requested') {
                        this.observedAffirmativeOccurrences.delete(occKey);
                      }
                      this.bookingsSnapshotCurrent = false;
                      this.releaseOrRetainJoinReconcile(pendingJoin, preserveError, coveredForRelease, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable);
                    } else if (!match.joinIdMatchesState && match.state === 'waiting') {
                      if (this.applyJoinStateToBookings(null, match.joinId, '')) {
                        this.collectionRevision += 1;
                      }
                      this.recordRefutedJoinId(match.provider, match.eventId, match.joinId);
                      const occKey = this.normalizedOccurrenceKey(match.provider, match.eventId);
                      const stored = occKey !== '' ? this.observedAffirmativeOccurrences.get(occKey) : undefined;
                      if (stored === undefined || stored.joinId === match.joinId) {
                        this.setObservedAffirmativeOccurrence(match.provider, match.eventId, '', 'event');
                      }
                      this.bookingsSnapshotCurrent = false;
                      this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, false);
                    } else {
                      // Definitive 404 on confirmed waiting join ID: refute that exact ID while preserving unrelated observations.
                      this.recordRefutedJoinId(match.provider, match.eventId, match.joinId);
                      if (this.applyJoinStateToBookings(null, match.joinId, '')) {
                        this.collectionRevision += 1;
                      }
                      const occKey = this.normalizedOccurrenceKey(match.provider, match.eventId);
                      const stored = occKey !== '' ? this.observedAffirmativeOccurrences.get(occKey) : undefined;
                      if (stored !== undefined && stored.joinId === match.joinId) {
                        this.observedAffirmativeOccurrences.delete(occKey);
                      }
                      this.clearMatchingActiveJoinOnNotFound(match.joinId, occKey, match.provider, model);
                      this.bookingsSnapshotCurrent = false;
                      this.releaseOrRetainJoinReconcile(pendingJoin, preserveError, coveredForRelease, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable);
                    }
                  } else {
                    if (isConfirmedWaitingMatch) {
                      this.installMinimalWaitingView(match.provider, match.eventId, match.joinId, pendingJoin.start, pendingJoin.end, pendingJoin.pageFrom, model, startWaitRev);
                    }
                    const detailOutageUnlock = match.state === 'requested' && (!preserveError || this.joinReconcileDetailUnavailable);
                    this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, detailOutageUnlock);
                  }
                  this.dataRevision += 1;
                } else if (this.joinReconcileRequired && this.pendingUncertainJoin === pendingJoin) {
                  this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, false);
                  if (this.cancellingJoin) {
                    this.needsPostCancelReconcileRefresh = true;
                  }
                }
              }
            }
          } else {
            if (isConfirmedWaitingMatch) {
              this.installMinimalWaitingView(match.provider, match.eventId, match.joinId, pendingJoin.start, pendingJoin.end, pendingJoin.pageFrom, model, startWaitRev);
            }
            const detailOutageUnlock = match.state === 'requested' && (!preserveError || this.joinReconcileDetailUnavailable);
            this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable, detailOutageUnlock);
            this.dataRevision += 1;
          }
        } else if (match !== null && match.state === 'waiting') {
          // Occurrence is confirmed waiting without a join_id; do not fabricate an ID or allow duplicate submissions.
          const waitingTarget: LastJoinTarget = {
            provider: match.provider,
            eventId: match.eventId,
            input: ''
          };
          const evWaitingChanged = this.applyJoinStateToEvents(waitingTarget, 'waiting');
          const bkWaitingChanged = this.applyJoinStateToBookings(waitingTarget, '', 'waiting');
          if (evWaitingChanged || bkWaitingChanged) {
            this.collectionRevision += 1;
          }
          this.retainJoinReconcile(pendingJoin, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable);
          this.dataRevision += 1;
        } else {
          this.releaseOrRetainJoinReconcile(pendingJoin, preserveError, coveredForRelease, pendingProviderUnavailable, pendingCalendarSaturated, pendingCalendarUnavailable);
          this.dataRevision += 1;
        }
      } else if (promotedDetail !== null) {
        await this.hydrateJoinedDetail(model, promotedDetail, current, () => current() && this.joinSerial === startJoinSerial);
      } else if ((!preserveError || forceHydratePendingDetail) && this.pendingJoinedDetail !== null) {
        let detail = this.pendingJoinedDetail;
        const refreshedMatch = this.resolvePendingJoinReconcile(
          { provider: detail.provider, eventId: detail.eventId, start: '', end: '', pageFrom: '' },
          upcoming !== null ? this.events : [],
          this.bookings
        );
        if (refreshedMatch !== null && refreshedMatch.state === 'joined' && refreshedMatch.joinId !== '' &&
          (refreshedMatch.joinIdMatchesState || detail.joinId === '')) {
          detail = {
            provider: detail.provider,
            eventId: detail.eventId,
            joinId: refreshedMatch.joinId,
            joinIdMatchesState: refreshedMatch.joinIdMatchesState,
            start: detail.start || '',
            end: detail.end || '',
            pageFrom: detail.pageFrom || ''
          };
          this.pendingJoinedDetail = detail;
        }
        await this.hydrateJoinedDetail(model, detail, current, () => current() && this.joinSerial === startJoinSerial);
      }
      if (current() && needsReadyProviderRefresh && !isReadyFollowUp && !this.suspended) {
        // `preserveError: true` intentionally preserves existing errors and `joinReconcileCalendarUnavailable` without newly latching it.
        void this.refreshInternal(model, days, {
          preserveError: true,
          acknowledgeUnconfirmedNotice: false,
          isReadyFollowUp: true,
          forceHydratePendingDetail: false
        });
      }
    } catch (error) {
      if (!current()) return;
      this.bookingsSnapshotCurrent = false;
      this.upcomingSnapshotCurrent = false;
      this.collectionRevision += 1;
      this.handleHttpError(error as Object, 'refresh');
      if (!this.hiddenByError && !preserveError && this.joinReconcileRequired && this.pendingUncertainJoin !== null) {
        this.joinReconcileBookingsUnavailable = true;
      }
      this.dataRevision += 1;
    } finally {
      if (this.refreshSerial === seq) this.loading = false;
    }
  }

  async loadMoreUpcoming(model: ClientModel, days: number = 14): Promise<void> {
    if (!this.ownsCachedState(model)) return;
    const prevUntil = this.until.trim();
    if (!this.isAvailable(model) || !this.canLoadMoreUpcoming()) {
      return;
    }
    const refreshSeq = this.refreshSerial;
    const moreSeq = ++this.loadMoreSerial;
    const startJoinRev = this.joinTransitionRevision;
    const startJoinSerial = this.joinSerial;
    const startOccRevs: Map<string, number> = new Map<string, number>(this.occurrenceJoinRevision);
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    const current = (): boolean =>
      this.refreshSerial === refreshSeq && this.loadMoreSerial === moreSeq && this.authEpoch === auth && model.owns(gen, scope);
    this.loadingMore = true;
    this.clearLaneError('loadMore');
    try {
      const moreDispatchGrantVer = this.grantLinkVersion;
      const moreReadSeq = ++this.providerReadSeq;
      const res = await model.repo().call(meetingsUpcomingPath(days, prevUntil), 'GET', undefined, '', current);
      if (!current()) return;
      const upcoming = parseAuthoritativeMeetingsUpcoming(res);
      if (!upcoming) {
        this.setLaneError('loadMore', 'unknown', '');
        this.dataRevision += 1;
        return;
      }
      if (moreReadSeq < this.providerPublishedSeq) {
        // Newer provider snapshot published while pagination was in flight (e.g. calendar revoked via grant revalidation).
        // Discard superseded page without restoring revoked events, and refresh cleanly.
        this.upcomingSnapshotCurrent = false;
        this.collectionRevision += 1;
        this.dataRevision += 1;
        if (!this.suspended) {
          void this.refresh(model, days, true);
        }
        return;
      }
      if (this.paginationProviderStatus.size === 0) {
        for (let i = 0; i < this.providers.length; i += 1) {
          this.paginationProviderStatus.set(this.providers[i].provider, this.providers[i].calendar);
        }
      }
      const presentProviders: Set<string> = new Set<string>();
      const nextReadyProviders: Set<string> = new Set<string>();
      let newlyReady = false;
      // Track provider statuses across the pagination session so transient `ready -> omitted -> ready`
      // (`service.go:486-507`) does not falsely trigger a destructive first-window reset.
      let explicitlyLeftReady = false;
      for (let i = 0; i < upcoming.providers.length; i += 1) {
        const p = upcoming.providers[i];
        presentProviders.add(p.provider);
        const known = this.paginationProviderStatus.get(p.provider);
        if (p.calendar === 'ready') {
          nextReadyProviders.add(p.provider);
          if (known !== 'ready') {
            newlyReady = true;
          }
        } else if (known === 'ready') {
          explicitlyLeftReady = true;
        }
        this.paginationProviderStatus.set(p.provider, p.calendar);
      }
      this.paginationProviderStatus.forEach((status: MeetingCalendarAccessValue, provider: string) => {
        if (status === 'ready' && !presentProviders.has(provider)) {
          this.paginationOmittedReadyProviders.add(provider);
        }
      });
      let bookingAssociationChanged = false;
      const indexByKey: Map<string, number> = new Map<string, number>();
      const merged: MeetingOccurrenceView[] = [];
      const protectedKeys = this.protectedOccurrenceKeys();
      const evictedOmittedKeys: string[] = [];
      for (let i = 0; i < this.events.length; i += 1) {
        const ev = this.events[i];
        if (!nextReadyProviders.has(ev.provider)) {
          const evKey = this.normalizedOccurrenceKey(ev.provider, ev.eventId);
          if (evKey !== '' && !protectedKeys.has(evKey) &&
            (startOccRevs.get(evKey) || 0) === this.getOccurrenceJoinRevision(evKey)) {
            evictedOmittedKeys.push(evKey);
          }
          continue;
        }
        const key = meetingOccurrenceKey(ev.provider, ev.eventId);
        if (!indexByKey.has(key)) {
          indexByKey.set(key, merged.length);
          merged.push(ev);
        }
      }
      for (let i = 0; i < evictedOmittedKeys.length; i += 1) {
        const stored = this.observedAffirmativeOccurrences.get(evictedOmittedKeys[i]);
        if (stored !== undefined && stored.joinId === '') {
          this.observedAffirmativeOccurrences.delete(evictedOmittedKeys[i]);
        }
      }
      const incomingReadyEvents = filterEventsForReadyProviders(upcoming.events, upcoming.providers);
      const incomingKeyMap: Map<string, boolean> = new Map<string, boolean>();
      let needsChronologicalSort = false;
      for (let i = 0; i < incomingReadyEvents.length; i += 1) {
        const ev = incomingReadyEvents[i];
        const key = meetingOccurrenceKey(ev.provider, ev.eventId);
        incomingKeyMap.set(key, true);
        this.unconfirmedBookingOccurrences.delete(key);
        const existingIdx = indexByKey.get(key);
        if (existingIdx !== undefined) {
          const prevEv = merged[existingIdx];
          if (prevEv.bookingId !== ev.bookingId || prevEv.bookingRepeat !== ev.bookingRepeat) {
            bookingAssociationChanged = true;
          }
          // Update page provenance and re-sort when an overlapping occurrence was rescheduled.
          if (prevEv.start !== ev.start || prevEv.end !== ev.end) {
            this.occurrencePageFrom.set(key, prevUntil);
          }
          if (prevEv.start !== ev.start) {
            needsChronologicalSort = true;
          }
          // Replace overlapping boundary occurrence with newer authoritative data from the latest page.
          merged[existingIdx] = ev;
        } else {
          indexByKey.set(key, merged.length);
          this.occurrencePageFrom.set(key, prevUntil);
          merged.push(ev);
        }
      }
      if (!needsChronologicalSort && merged.length > 1) {
        for (let i = 1; i < merged.length; i += 1) {
          if (compareMeetingOccurrences(merged[i - 1], merged[i]) > 0) {
            needsChronologicalSort = true;
            break;
          }
        }
      }
      if (needsChronologicalSort) {
        merged.sort(compareMeetingOccurrences);
      }
      if (this.joinTransitionRevision !== startJoinRev || this.joinSerial !== startJoinSerial) {
        // Discard stale pagination join_state snapshots across join transitions so retry targets stay valid.
        this.upcomingSnapshotCurrent = false;
        this.collectionRevision += 1;
        this.dataRevision += 1;
        if (!this.suspended) {
          void this.refresh(model, days, true);
        }
        return;
      }
      this.events = merged;
      this.preserveConfirmedActiveJoinedOnCollections(false, true);
      // Early sequence fence above guarantees moreReadSeq >= this.providerPublishedSeq with no intervening await.
      this.providerPublishedSeq = moreReadSeq;
      const sanitizedMoreProviders = this.sanitizeProvidersAgainstNewerGrants(upcoming.providers, moreDispatchGrantVer);
      this.providers = sanitizedMoreProviders;
      this.providersSnapshotCurrent = true;
      this.providersSnapshotObtainedAtMs = Date.now();
      this.pruneRefutedRetainedGrantLinks(sanitizedMoreProviders, moreDispatchGrantVer);
      this.upcomingPages += 1;
      const reconciledIncoming: MeetingOccurrenceView[] = [];
      for (let i = 0; i < this.events.length; i += 1) {
        const ev = this.events[i];
        if (incomingKeyMap.has(meetingOccurrenceKey(ev.provider, ev.eventId))) {
          reconciledIncoming.push(ev);
        }
      }
      this.reconcileObservedAffirmativeFromEvents(reconciledIncoming, startOccRevs, true);
      this.invalidateRetryTargetIfAffirmativelyJoined(true, false, startOccRevs);
      const nextCursor = this.computeNextUpcomingCursor(upcoming, prevUntil, false);
      this.until = nextCursor.nextUntil;
      this.upcomingWindowTruncated = nextCursor.truncated || this.paginationOmittedReadyProviders.size > 0;
      const needsFirstWindowRefresh = newlyReady || explicitlyLeftReady || bookingAssociationChanged;
      if (needsFirstWindowRefresh) {
        this.bookingsSnapshotCurrent = false;
        this.upcomingSnapshotCurrent = false;
      }
      // Single collectionRevision bump for the complete paginated commit.
      this.collectionRevision += 1;
      this.dataRevision += 1;
      if (needsFirstWindowRefresh && !this.suspended) {
        void this.refresh(model, days, true);
      }
    } catch (error) {
      if (!current()) return;
      this.handleHttpError(error as Object, 'loadMore');
    } finally {
      if (this.loadMoreSerial === moreSeq) this.loadingMore = false;
    }
  }

  async requestCalendarGrant(model: ClientModel, status: MeetingProviderView): Promise<string> {
    if (!this.ownsCachedState(model) || !this.isAvailable(model)) return '';
    if (!this.providersSnapshotCurrent) return '';
    const liveStatus = this.findProviderStatus(status.provider);
    if (!liveStatus) return '';
    // Validate actionable grant state BEFORE advancing grantSerial so stale/non-actionable taps
    // cannot cancel an earlier valid in-flight grant POST.
    let effectiveStatus = liveStatus;
    // Give a fresh, unvalidated POST link precedence over an earlier GET resume link only while still needing grant.
    if (effectiveStatus.calendar === 'needs_grant') {
      const existingRetained = this.retainedGrantLinksByProvider.get(effectiveStatus.provider);
      if (existingRetained !== undefined && !existingRetained.postRefreshValidated) {
        const freshPostLink = this.retainedGrantLinkForProvider(effectiveStatus.provider);
        const safeFreshPost = normalizeSafeExternalGrantUrl(freshPostLink);
        if (safeFreshPost !== '') {
          this.captureGrantGuard(model);
          this.clearLaneError('grant');
          this.lastGrantLink = safeFreshPost;
          this.dataRevision += 1;
          return safeFreshPost;
        }
      }
    }
    const existing = resolveGrantResumeLink(effectiveStatus);
    if (existing) {
      // Resume-link path: `resolveGrantResumeLink()` already verified `calendar === 'needs_grant' && grantPending`.
      if (this.isProvidersSnapshotFresh()) {
        // Advance `grantSerial` to fence any earlier in-flight grant POST before launching the resume URL.
        this.captureGrantGuard(model);
        const safeExisting = normalizeSafeExternalGrantUrl(existing);
        if (safeExisting) {
          this.clearLaneError('grant');
          this.lastGrantLink = safeExisting;
          this.dataRevision += 1;
          return safeExisting;
        }
        this.lastGrantLink = '';
        this.setLaneError('grant', 'calendar_grant_unavailable', '');
        this.dataRevision += 1;
        return '';
      }
      // Cached server resume URL exceeded freshness TTL: revalidate once before reusing or re-POSTing.
      const revalGuard = this.captureGrantGuard(model);
      const revalDispatchVer = this.grantLinkVersion;
      const revalReadSeq = ++this.providerReadSeq;
      this.clearLaneError('grant');
      try {
        const upRes = await model.repo().call(meetingsUpcomingPath(14), 'GET', undefined, '', revalGuard);
        if (!revalGuard()) return '';
        const freshUpcoming = parseAuthoritativeMeetingsUpcoming(upRes);
        if (!freshUpcoming) {
          this.lastGrantLink = '';
          this.setLaneError('grant', 'calendar_grant_unavailable', '');
          this.dataRevision += 1;
          return '';
        }
        const revalResult = this.applyValidatedRevisitProviders(
          freshUpcoming.providers,
          new Map<string, number>(this.occurrenceJoinRevision),
          true,
          revalDispatchVer,
          revalReadSeq
        );
        if (revalResult.becameReady) {
          this.collectionRevision += 1;
          this.dataRevision += 1;
          if (!this.suspended) {
            void this.refreshInternal(model, 14, {
              preserveError: true,
              acknowledgeUnconfirmedNotice: false,
              isReadyFollowUp: true,
              forceHydratePendingDetail: false
            });
          }
        }
        const freshLive = this.findProviderStatus(liveStatus.provider);
        if (!freshLive) {
          this.lastGrantLink = '';
          this.setLaneError('grant', 'calendar_grant_unavailable', '');
          this.dataRevision += 1;
          return '';
        }
        if (freshLive.calendar !== 'needs_grant') {
          this.lastGrantLink = '';
          if (freshLive.calendar === 'ready') {
            this.clearLaneError('grant');
          } else {
            this.setLaneError('grant', 'calendar_grant_unavailable', '');
          }
          this.dataRevision += 1;
          return '';
        }
        const freshResume = normalizeSafeExternalGrantUrl(resolveGrantResumeLink(freshLive));
        if (freshResume) {
          this.clearLaneError('grant');
          this.lastGrantLink = freshResume;
          this.dataRevision += 1;
          return freshResume;
        }
        const newerRetained = this.retainedGrantLinkForProvider(freshLive.provider);
        if (newerRetained) {
          const safeNewer = normalizeSafeExternalGrantUrl(newerRetained);
          if (safeNewer) {
            this.clearLaneError('grant');
            this.lastGrantLink = safeNewer;
            this.dataRevision += 1;
            return safeNewer;
          }
        }
        if (!shouldOfferCalendarGrant(freshLive)) {
          this.dataRevision += 1;
          return '';
        }
        effectiveStatus = freshLive;
      } catch (error) {
        if (!revalGuard()) return '';
        if (error instanceof HttpFailure &&
          (error.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(error.code || '')))) {
          this.handleHttpError(error as Object, 'grant');
          return '';
        }
        this.lastGrantLink = '';
        this.setLaneError('grant', 'calendar_grant_unavailable', '');
        this.dataRevision += 1;
        return '';
      }
    }
    const retained = this.retainedGrantLinkForProvider(effectiveStatus.provider);
    if (retained) {
      this.captureGrantGuard(model);
      const safeRetained = normalizeSafeExternalGrantUrl(retained);
      if (safeRetained) {
        this.clearLaneError('grant');
        this.lastGrantLink = safeRetained;
        this.dataRevision += 1;
        return safeRetained;
      }
      this.retainedGrantLinksByProvider.delete(effectiveStatus.provider);
    } else if (this.retainedGrantLinksByProvider.has(effectiveStatus.provider)) {
      this.retainedGrantLinksByProvider.delete(effectiveStatus.provider);
    }
    if (!shouldOfferCalendarGrant(effectiveStatus)) return '';
    const body = buildMeetingCalendarGrantRequest(effectiveStatus.provider);
    if (!body) return '';
    const current = this.captureGrantGuard(model);
    this.clearLaneError('grant');
    try {
      const res = await model.repo().call(MEETINGS_CALENDAR_GRANT_PATH, 'POST', body, '', current);
      if (!current() || this.isProviderGrantRefuted(effectiveStatus.provider)) return '';
      const safeLink = normalizeSafeExternalGrantUrl(parseMeetingCalendarGrantLink(res));
      if (!safeLink) {
        this.lastGrantLink = '';
        this.setLaneError('grant', 'calendar_grant_unavailable', '');
        this.dataRevision += 1;
        return '';
      }
      this.retainedGrantLinksByProvider.set(effectiveStatus.provider, {
        link: safeLink,
        obtainedAtMs: Date.now(),
        postRefreshValidated: false,
        postVersion: ++this.grantLinkVersion
      });
      // Clear stale pre-POST server resume URL on the live provider snapshot so retries prefer the new POST link.
      let providersCleared = false;
      const updatedProviders: MeetingProviderView[] = [];
      for (let pi = 0; pi < this.providers.length; pi += 1) {
        const p = this.providers[pi];
        if (p.provider === effectiveStatus.provider && p.grantLink !== '') {
          providersCleared = true;
          updatedProviders.push({
            provider: p.provider,
            calendar: p.calendar,
            grantPending: p.grantPending,
            grantLink: ''
          });
        } else {
          updatedProviders.push(p);
        }
      }
      if (providersCleared) {
        this.providers = updatedProviders;
      }
      this.lastGrantLink = safeLink;
      this.dataRevision += 1;
      return safeLink;
    } catch (error) {
      if (!current()) return '';
      if (error instanceof HttpFailure &&
        (error.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(error.code || '')))) {
        this.handleHttpError(error as Object, 'grant');
        return '';
      }
      if (this.isProviderGrantRefuted(liveStatus.provider)) return '';
      this.handleHttpError(error as Object, 'grant');
      return '';
    }
  }

  private async submitOccurrenceJoin(
    model: ClientModel,
    provider: string,
    eventId: string,
    passcode: string = '',
    fallbackStart: string = '',
    fallbackEnd: string = '',
    fallbackPageFrom: string = '',
    fallbackLabel: string = '',
    fallbackPrivate: boolean = false
  ): Promise<MeetingJoinView | null> {
    if (!this.ownsCachedState(model) || !this.isAvailable(model) || !this.canStartJoin()) return null;
    const body = buildMeetingJoinEventRequest(provider, eventId, passcode);
    if (!body) {
      this.setLaneError('join', 'invalid_request', '');
      return null;
    }
    const cleanProvider = provider.trim();
    const cleanEventId = eventId.trim();
    const key = meetingOccurrenceKey(cleanProvider, cleanEventId);
    const ev = this.eventsByOccurrenceMap().get(key);
    const pageFrom = this.occurrencePageFrom.get(key) || fallbackPageFrom;
    const meta = this.resolveOccurrenceDisplayMeta(cleanProvider, cleanEventId);
    const displayLabel = meta.label || (meta.isPrivate ? '' : fallbackLabel);
    const isPrivate = meta.isPrivate || (meta.label === '' && fallbackPrivate);
    const target: LastJoinTarget = {
      provider: cleanProvider,
      eventId: cleanEventId,
      input: '',
      start: ev ? ev.start : fallbackStart,
      end: ev ? ev.end : fallbackEnd,
      pageFrom: pageFrom,
      displayLabel: displayLabel,
      isPrivate: isPrivate
    };
    return await this.submitJoin(model, body, target);
  }

  async joinOccurrence(
    model: ClientModel,
    provider: string,
    eventId: string,
    passcode: string = ''
  ): Promise<MeetingJoinView | null> {
    if (!this.ownsCachedState(model) || !this.isAvailable(model) || !this.canStartOccurrenceJoin(provider, eventId)) {
      return null;
    }
    return await this.submitOccurrenceJoin(model, provider, eventId, passcode);
  }

  async joinByInput(
    model: ClientModel,
    rawInput: string,
    passcode: string = '',
    provider: string = ''
  ): Promise<MeetingJoinView | null> {
    if (!this.ensureActionOwner(model) || !this.isAvailable(model) || !this.canStartJoin()) return null;
    const body = buildMeetingJoinInputRequest(rawInput, passcode, provider);
    if (!body) {
      this.setLaneError('join', 'invalid_request', '');
      return null;
    }
    const target: LastJoinTarget = { provider: provider.trim(), eventId: '', input: rawInput.trim(), displayLabel: '', isPrivate: false };
    return await this.submitJoin(model, body, target);
  }

  async retryLastJoin(model: ClientModel, passcode: string = ''): Promise<MeetingJoinView | null> {
    if (!this.ownsCachedState(model) || !this.isAvailable(model) || !this.canRetryLastJoin()) return null;
    const target = this.lastJoinTarget;
    if (!target) return null;
    if (target.eventId) {
      // Intentional retry tolerates unavailable calendars while canRetryLastJoin() blocks affirmative active/requested joins.
      return await this.submitOccurrenceJoin(
        model,
        target.provider,
        target.eventId,
        passcode,
        target.start || '',
        target.end || '',
        target.pageFrom || '',
        target.displayLabel || '',
        target.isPrivate === true
      );
    }
    if (target.input) {
      return await this.joinByInput(model, target.input, passcode, target.provider);
    }
    return null;
  }

  private async submitJoin(
    model: ClientModel,
    body: Record<string, Object>,
    target: LastJoinTarget
  ): Promise<MeetingJoinView | null> {
    if (!this.ensureActionOwner(model) || !this.isAvailable(model) || !this.canStartJoin()) return null;
    this.pollSerial += 1;
    const submitDetailSeq = ++this.joinDetailSerial;
    this.activePollPromise = null;
    this.activePollKey = '';
    this.activePollExplicitRepair = false;
    const joinSeq = ++this.joinSerial;
    const startObsSeq = this.affirmativeObsSeq;
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    const owner = this.ownerKey;
    const current = (): boolean => this.joinSerial === joinSeq && this.authEpoch === auth && model.owns(gen, scope) &&
      owner === this.scopeOwnerKey(model) && this.isAvailable(model);
    this.submittingJoin = true;
    // Clear both displayed join state and retry target atomically before launching a new join attempt.
    this.activeJoin = null;
    this.activeJoinLabel = '';
    this.activeJoinPrivate = false;
    this.activeJoinConfirmedSeq = 0;
    this.activeJoinCancelLate = false;
    this.setLastJoinTarget(null);
    this.activeJoinEventTarget = null;
    this.activeJoinOriginTarget = null;
    this.pendingJoinedDetail = null;
    this.joinUnconfirmedNotice = false;
    this.activeJoinAttemptId += 1;
    this.clearLaneError('join');
    this.clearLaneError('poll');
    try {
      const post = async (): Promise<MeetingJoinView | null> => {
        if (!current()) return null;
        const res = await model.repo().call(MEETINGS_JOIN_PATH, 'POST', body, '', current);
        return parseAuthoritativeMeetingJoin(res, '', target.provider);
      };
      const store = this.waitStore || MeetingWaitStore.capture(model);
      this.waitStore = store;
      let join: MeetingJoinView | null;
      if (store) {
        const result = await store.submit(post);
        if (!current()) return null;
        this.waitStorageFailed = result.storageFailed;
        if (result.blocked) {
          this.waitRecovery = 'unconfirmed';
          return null;
        }
        join = result.join;
      } else {
        join = await post();
      }
      if (!current()) return null;
      if (!join) {
        this.beginUncertainJoinReconciliation(model, target);
        return null;
      }
      this.activeJoin = join;
      this.activeJoinWaitRev = join.state === 'waiting' ? store?.receiptRevision() : undefined;
      this.activeJoinLabel = target.displayLabel || '';
      this.activeJoinPrivate = target.isPrivate === true;
      this.activeJoinConfirmedSeq = join.state === 'joined' ? submitDetailSeq : 0;
      const originTarget: LastJoinTarget = {
        provider: join.provider || target.provider,
        eventId: target.eventId,
        input: target.input,
        start: target.start || '',
        end: target.end || '',
        pageFrom: target.pageFrom || '',
        displayLabel: target.displayLabel || '',
        isPrivate: target.isPrivate === true
      };
      this.activeJoinOriginTarget = join.state !== 'cancelled' ? originTarget : null;
      this.joinReconcileRequired = false;
      this.joinReconcileProviderUnavailable = false;
      this.joinReconcileCalendarSaturated = false;
      this.joinReconcileCalendarUnavailable = false;
      this.joinReconcileBookingsUnavailable = false;
      this.joinReconcileDetailUnavailable = false;
      this.joinUnconfirmedNotice = false;
      this.pendingUncertainJoin = null;
      const confirmedCompetingId = join.state === 'failed' && target.eventId !== '' &&
        this.hasConfirmedCompetingJoinId(target.provider, target.eventId, join.joinId);
      // Keep origin target dormant on unknown-ID conflict so passcode retry restores if follow-up refresh clears it;
      // permanently clear only when a distinct confirmed joinId competes.
      this.setLastJoinTarget(
        ((join.state === 'waiting' || join.state === 'failed') && !confirmedCompetingId)
          ? originTarget
          : null
      );
      this.activeJoinEventTarget = join.state === 'waiting' && target.eventId ? target : null;
      const competingPropagated = this.settleAndPropagateJoinTransition(target, join.joinId, join.state, startObsSeq);
      this.joinTransitionRevision += 1;
      this.activeJoinAttemptId += 1;
      this.stampActiveJoinCard(join);
      this.dataRevision += 1;
      // `hasConfirmedCompetingJoinId` is a strict subset of `hasCompetingObservedAffirmativeJoin`,
      // so `confirmedCompetingId === true` always implies `competingPropagated === true`.
      if (!this.suspended && (this.events.length > 0 || this.loading || competingPropagated)) {
        void this.refresh(model, 14, true);
      }
      return join;
    } catch (error) {
      if (!current()) return null;
      const ambiguous = error instanceof HttpFailure && (error.resultUnknown || error.resultPending);
      if (ambiguous) {
        this.beginUncertainJoinReconciliation(model, target);
        return null;
      }
      const code = this.handleHttpError(error as Object, 'join');
      if (code === 'not_found') {
        this.joinTransitionRevision += 1;
        if (!this.suspended) {
          void this.refresh(model, 14, true);
        }
      }
      return null;
    } finally {
      if (this.joinSerial === joinSeq) this.submittingJoin = false;
    }
  }

  async pollActiveJoin(model: ClientModel, explicit: boolean = true): Promise<MeetingJoinView | null> {
    if (!this.ownsCachedState(model) || !this.isAvailable(model) || this.isJoinBusy()) return null;
    const joinId = this.activeJoin?.joinId || '';
    const path = meetingsJoinPollPath(joinId);
    if (!path) return null;
    const pollKey = this.ownerKey + '|' + String(this.activeJoinAttemptId) + '|' + joinId;
    if (this.activePollPromise !== null && this.activePollKey === pollKey) {
      if (explicit && this.waitStorageFailed) {
        this.activePollExplicitRepair = true;
      }
      const existingResult = await this.activePollPromise;
      if (explicit && this.waitStorageFailed && this.activeJoin?.state === 'waiting' &&
        this.activeJoin.joinId === joinId && this.ownsCachedState(model) && this.isAvailable(model) && !this.isJoinBusy()) {
        return await this.pollActiveJoin(model, true);
      }
      return existingResult;
    }
    this.activePollExplicitRepair = explicit;
    const joinSeq = this.joinSerial;
    const pollSeq = ++this.pollSerial;
    this.activePollSeq = pollSeq;
    const owner = this.ownerKey;
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    const current = (): boolean =>
      this.joinSerial === joinSeq &&
      this.pollSerial === pollSeq &&
      this.authEpoch === auth &&
      owner === this.scopeOwnerKey(model) && this.isAvailable(model) &&
      this.activeJoin?.joinId === joinId &&
      model.owns(gen, scope);
    const expectedProvider = this.activeJoin?.provider || '';
    const detailSeq = ++this.joinDetailSerial;
    const waitStore = this.waitStore || MeetingWaitStore.capture(model);
    const startWaitRev = waitStore ? waitStore.receiptRevision() : undefined;
    const expectedWaitRev = this.activeJoinWaitRev !== undefined ? this.activeJoinWaitRev : startWaitRev;
    const run = async (): Promise<MeetingJoinView | null> => {
      try {
        const res = await model.repo().call(path, 'GET', undefined, '', current);
        if (!current()) return null;
        const liveState = this.activeJoin?.state || '';
        const isSuperseded = this.joinDetailSerial !== detailSeq;
        const predatesConfirmedJoined = liveState === 'joined' && detailSeq < this.activeJoinConfirmedSeq;
        const updated = parseAuthoritativeMeetingJoin(res, joinId, expectedProvider);
        if (isSuperseded || predatesConfirmedJoined) {
          // Superseded or pre-confirmation polls may only fill an empty recordingId on the same confirmed joined ID.
          this.fillJoinedRecordingId(updated, joinId);
          return this.activeJoin;
        }
        if (!updated) {
          this.handleHttpError(new Error('malformed_join_poll'), 'poll');
          this.dataRevision += 1;
          return this.activeJoin;
        }
        if (liveState !== 'waiting' && updated.state === 'waiting') {
          // A stale waiting reply must not regress a terminal decision for this id.
          this.handleHttpError(new Error('contradictory_join_poll'), 'poll');
          this.dataRevision += 1;
          return this.activeJoin;
        }
        const validated = this.resolveValidatedJoinUpdate(updated, this.activeJoin);
        if (validated.state === 'waiting' && this.waitStorageFailed) {
          const stillWaiting = (): boolean => current() && this.joinDetailSerial === detailSeq &&
            this.activeJoin?.state === 'waiting' && this.activeJoin.provider === expectedProvider;
          const allowExplicitRepair = explicit || this.activePollExplicitRepair;
          if (!await this.repairWaitingJoin(validated, allowExplicitRepair, stillWaiting)) return null;
          if (!stillWaiting()) return null;
        } else if (validated.state === 'waiting' && waitStore && expectedWaitRev !== undefined &&
          waitStore.receiptRevision() !== expectedWaitRev) {
          // A peer cancelled or replaced this healthy wait while the GET was in flight; re-read the slot.
          let after: MeetingWaitSnapshot;
          try { after = await waitStore.readSnapshot(); } catch (_) {
            if (current() && this.joinDetailSerial === detailSeq) { this.clearSupersededWaitingJoin('unconfirmed'); this.waitStorageFailed = true; }
            return null;
          }
          if (!current() || this.joinDetailSerial !== detailSeq || this.activeJoin?.state !== 'waiting') return null;
          if (!after.handle && waitStore.receiptRevision() === after.revision) { this.clearSupersededWaitingJoin('idle'); return null; }
          this.clearSupersededWaitingJoin('unconfirmed');
          if (after.handle) {
            this.waitStorageFailed = waitStore.needsRepair(after.handle);
            if (!this.suspended && this.isAvailable(model) && owner === this.scopeOwnerKey(model) && model.owns(gen, scope)) {
              await this.restoreWaitingJoin(model, true);
            }
          }
          return this.activeJoin;
        }
        if (!current()) return null;
        const postLiveState = this.activeJoin?.state || '';
        if (this.joinDetailSerial !== detailSeq ||
          (postLiveState === 'joined' && detailSeq < this.activeJoinConfirmedSeq) ||
          (postLiveState !== 'waiting' && validated.state === 'waiting')) {
          return this.activeJoin;
        }
        this.clearLaneError('poll');
        this.activeJoin = validated;
        if (validated.state !== 'waiting') this.activeJoinWaitRev = undefined;
        this.stampActiveJoinCard(validated);
        if (validated.state !== 'waiting') this.recordJoinState(expectedProvider, joinId, false, undefined, model);
        if (validated.state !== 'joined') {
          this.activeJoinCancelLate = false;
        }
        const eventTarget = this.currentJoinEventTarget();
        if (eventTarget !== null && eventTarget.eventId !== '') {
          this.clearJoinReconcileIfMatchesTarget(eventTarget.provider, eventTarget.eventId);
        }
        if (validated.state === 'joined') {
          this.activeJoinConfirmedSeq = Math.max(this.activeJoinConfirmedSeq, detailSeq);
          if (validated.recordingId !== '') {
            this.pendingJoinedDetail = null;
          }
          this.setLastJoinTarget(null);
        } else if (validated.state === 'waiting' || validated.state === 'failed') {
          if (liveState === 'joined') {
            this.activeJoinConfirmedSeq = 0;
            this.pendingJoinedDetail = null;
          }
          const competingLivePoll = validated.state === 'failed' && eventTarget !== null && eventTarget.eventId !== '' &&
            this.hasConfirmedCompetingJoinId(eventTarget.provider, eventTarget.eventId, joinId);
          this.setLastJoinTarget(competingLivePoll ? null : this.resolveRetryTargetForJoin(validated));
        } else {
          this.activeJoinConfirmedSeq = 0;
          this.pendingJoinedDetail = null;
          this.setLastJoinTarget(null);
          this.activeJoinOriginTarget = null;
        }
        if (validated.state !== 'waiting') {
          this.activeJoinEventTarget = null;
        }
        const stateChanged = validated.state !== liveState;
        let competingPoll = false;
        if (stateChanged) {
          competingPoll = this.settleAndPropagateJoinTransition(eventTarget, joinId, validated.state);
          this.joinTransitionRevision += 1;
        }
        this.dataRevision += 1;
        if (stateChanged && !this.suspended && (this.events.length > 0 || this.loading || competingPoll)) {
          void this.refresh(model, 14, true);
        }
        return validated;
      } catch (error) {
        if (!current()) return null;
        if (error instanceof HttpFailure &&
          (error.status === 403 || shouldHideMeetingsForError(decodeMeetingsErrorCode(error.code || '')))) {
          this.handleHttpError(error as Object, 'poll');
          return null;
        }
        // Superseded or pre-confirmation poll failures/404s must not clear newer enrichment or overwrite errors.
        if (this.joinDetailSerial !== detailSeq ||
          (this.activeJoin?.state === 'joined' && detailSeq < this.activeJoinConfirmedSeq)) {
          return this.activeJoin;
        }
        if (error instanceof HttpFailure && error.status === 404 &&
          decodeMeetingsErrorCode(error.code || '') === 'not_found') {
          this.settleCurrentJoinNotFound(model, joinId, expectedProvider, '', 'poll');
          return null;
        }
        this.handleHttpError(error as Object, 'poll');
        this.dataRevision += 1;
        return this.activeJoin;
      } finally {
        if (this.activePollSeq === pollSeq) {
          this.activePollPromise = null;
          this.activePollKey = '';
          this.activePollExplicitRepair = false;
        }
      }
    };
    const p = run();
    this.activePollPromise = p;
    this.activePollKey = pollKey;
    return await p;
  }

  async cancelActiveJoin(model: ClientModel, rendered?: MeetingJoinView): Promise<boolean> {
    if (rendered && !this.ownsJoinCard(model, rendered)) return false;
    if (!this.ownsCachedState(model) || !this.isAvailable(model) || this.isJoinBusy()) return false;
    if (this.activeJoin?.state !== 'waiting') return false;
    const joinId = this.activeJoin?.joinId || '';
    const path = meetingsJoinPollPath(joinId);
    if (!path) return false;
    this.pollSerial += 1;
    const cancelSeq = ++this.joinDetailSerial;
    this.activePollPromise = null;
    this.activePollKey = '';
    this.activePollExplicitRepair = false;
    const joinSeq = ++this.joinSerial;
    const cancelAttemptId = this.activeJoinAttemptId;
    const owner = this.ownerKey;
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    const current = (): boolean =>
      this.joinSerial === joinSeq &&
      this.authEpoch === auth &&
      this.activeJoin?.joinId === joinId &&
      this.activeJoinAttemptId === cancelAttemptId &&
      owner === this.scopeOwnerKey(model) && this.isAvailable(model) &&
      model.owns(gen, scope);
    const expectedProvider = this.activeJoin?.provider || '';
    this.cancellingJoin = true;
    this.clearLaneError('join');
    this.clearLaneError('poll');
    try {
      const res = await model.repo().call(path, 'DELETE', undefined, '', current);
      if (!current()) return false;
      const updated = parseAuthoritativeMeetingJoin(res, joinId, expectedProvider);
      if (!updated) {
        this.setLaneError('join', 'unknown', '');
        this.dataRevision += 1;
        return false;
      }
      const validated = this.resolveValidatedJoinUpdate(updated, this.activeJoin);
      this.activeJoin = validated;
      if (validated.state !== 'waiting') {
        this.activeJoinWaitRev = undefined;
        this.recordJoinState(expectedProvider, joinId, false, undefined, model);
      }
      this.activeJoinCancelLate = validated.state === 'joined';
      this.activeJoinConfirmedSeq = validated.state === 'joined' ? Math.max(this.activeJoinConfirmedSeq, cancelSeq) : 0;
      this.pendingJoinedDetail = null;
      this.joinUnconfirmedNotice = false;
      const eventTarget = this.currentJoinEventTarget();
      const competingLiveCancel = validated.state === 'failed' && eventTarget !== null && eventTarget.eventId !== '' &&
        this.hasConfirmedCompetingJoinId(eventTarget.provider, eventTarget.eventId, joinId);
      if (competingLiveCancel || (validated.state !== 'waiting' && validated.state !== 'failed')) {
        this.setLastJoinTarget(null);
        if (validated.state === 'cancelled') {
          this.activeJoinOriginTarget = null;
        }
      }
      if (validated.state !== 'waiting') {
        this.activeJoinEventTarget = null;
      }
      if (validated.state === 'waiting') {
        this.stampActiveJoinCard(validated);
        this.setLaneError('join', 'unavailable', '');
        this.dataRevision += 1;
        return false;
      }
      if (eventTarget !== null && eventTarget.eventId !== '') {
        this.clearJoinReconcileIfMatchesTarget(eventTarget.provider, eventTarget.eventId);
      }
      const competingCancel = this.settleAndPropagateJoinTransition(eventTarget, joinId, validated.state);
      this.joinTransitionRevision += 1;
      this.activeJoinAttemptId += 1;
      this.stampActiveJoinCard(validated);
      this.dataRevision += 1;
      if (!this.suspended && (this.events.length > 0 || this.loading || competingCancel)) {
        void this.refresh(model, 14, true);
      }
      return validated.state === 'cancelled';
    } catch (error) {
      if (!current()) return false;
      if (error instanceof HttpFailure && error.status === 404 &&
        decodeMeetingsErrorCode(error.code || '') === 'not_found') {
        this.settleCurrentJoinNotFound(model, joinId, expectedProvider, '', 'cancel');
        return false;
      }
      this.handleHttpError(error as Object, 'join');
      return false;
    } finally {
      // Clear cancellingJoin BEFORE scheduling any deferred post-cancel reconciliation refresh,
      // and keep flag consumption inside the same joinSerial ownership fence.
      if (this.joinSerial === joinSeq) {
        this.cancellingJoin = false;
        if (this.needsPostCancelReconcileRefresh) {
          this.needsPostCancelReconcileRefresh = false;
          if (!this.suspended && (this.joinReconcileRequired || this.pendingJoinedDetail !== null) && model.owns(gen, scope)) {
            void this.refresh(model, 14, true);
          }
        }
      }
    }
  }

  private upsertBookingLocally(booking: MeetingBookingView): void {
    this.bookings = upsertBookingInList(this.bookings, booking);
  }

  private applyBookingToEvents(
    provider: string,
    eventId: string,
    bookingId: string,
    repeat: MeetingBookingRepeatValue
  ): void {
    const updated = applyBookingToEventsList(this.events, provider, eventId, bookingId, repeat);
    if (updated !== null) {
      this.events = updated;
    }
  }

  private applySkipResultLocally(bookingId: string, updatedBooking: MeetingBookingView): void {
    const nextList = applySkipResultToBookingsList(this.bookings, bookingId, updatedBooking);
    if (nextList !== null) {
      this.bookings = nextList;
    }
  }

  private handleMalformedBookingAck(model: ClientModel, pending: PendingBookingReconcile): void {
    this.reconcileRequired = true;
    this.pendingBookingReconcile = pending;
    this.bookingsSnapshotCurrent = false;
    this.setLaneError('booking', 'unknown', '');
    this.collectionRevision += 1;
    this.dataRevision += 1;
    if (!this.suspended) {
      void this.refresh(model, 14, true);
    }
  }

  async cancelRenderedBooking(
    model: ClientModel,
    bookingId: string,
    renderedRepeat: MeetingBookingRepeatValue,
    renderedProvider: string = '',
    renderedEventId: string = '',
    fromOccurrence: boolean = false
  ): Promise<boolean> {
    if (!this.ownsCachedState(model)) return false;
    const path = meetingsBookingCancelPath(bookingId, renderedRepeat);
    if (!path || !this.isAvailable(model) || !this.canMutateBookings()) return false;
    // Mirrors KnowledgeWorkspacePage.canMutateBookingAction(), which disables Cancel/Skip buttons while loading or stale.
    if (!this.bookingsSnapshotCurrent || this.loading) return false;
    const cleanId = bookingId.trim();
    const cleanProvider = renderedProvider.trim();
    const cleanRenderedEventId = renderedEventId.trim();
    const matched = this.bookingsByIdMap().get(cleanId) || null;
    if (matched !== null && matched.source === 'rule' && !this.ruleBookingsCurrent) {
      return false;
    }
    const oneOffEventMismatch = matched !== null &&
      cleanRenderedEventId !== '' &&
      matched.repeat === 'once' &&
      matched.next !== null &&
      matched.next.eventId !== '' &&
      matched.next.eventId !== cleanRenderedEventId;
    let occurrenceLiveAssocMissing = false;
    if (matched !== null && fromOccurrence) {
      let foundLiveEventAssoc = false;
      if (this.upcomingSnapshotCurrent && cleanRenderedEventId !== '') {
        for (let i = 0; i < this.events.length; i += 1) {
          const ev = this.events[i];
          if (ev.provider === matched.provider &&
            ev.eventId === cleanRenderedEventId &&
            ev.bookingId === cleanId &&
            (ev.bookingRepeat === '' || ev.bookingRepeat === matched.repeat)) {
            foundLiveEventAssoc = true;
            break;
          }
        }
      }
      if (!foundLiveEventAssoc) {
        occurrenceLiveAssocMissing = true;
      }
    }
    if (!matched || !canCancelMeetingBooking(matched) || matched.repeat !== renderedRepeat ||
      (cleanProvider !== '' && matched.provider !== cleanProvider) ||
      oneOffEventMismatch || occurrenceLiveAssocMissing) {
      this.bookingsSnapshotCurrent = false;
      this.setLaneError('booking', 'booking_changed', '');
      this.collectionRevision += 1;
      this.dataRevision += 1;
      if (!this.suspended) {
        void this.refresh(model, 14, true);
      }
      return false;
    }
    return await this.cancelBooking(model, bookingId, renderedRepeat);
  }

  async skipRenderedBooking(
    model: ClientModel,
    bookingId: string,
    renderedRepeat: MeetingBookingRepeatValue,
    renderedSource: MeetingBookingSourceValue,
    eventId: string = '',
    renderedProvider: string = '',
    renderedEventId: string = '',
    intent?: MeetingSkipIntent
  ): Promise<MeetingBookingView | null> {
    if (!this.ownsCachedState(model)) return null;
    const path = meetingsBookingSkipPath(bookingId);
    if (!path || !this.isAvailable(model) || !this.canMutateBookings()) return null;
    // Mirrors KnowledgeWorkspacePage.canMutateBookingAction(), which disables Cancel/Skip buttons while loading or stale.
    if (!this.bookingsSnapshotCurrent || this.loading) return null;
    const cleanId = bookingId.trim();
    const cleanProvider = renderedProvider.trim();
    const cleanEventId = eventId.trim();
    const cleanRenderedEventId = renderedEventId.trim();
    const effectiveIntent: MeetingSkipIntent = intent !== undefined
      ? intent
      : (renderedSource === 'rule' && renderedRepeat === 'once' ? 'rule' : 'occurrence');
    if ((renderedSource === 'rule' || effectiveIntent === 'rule' || effectiveIntent === 'rule_occurrence') &&
      !this.ruleBookingsCurrent) {
      return null;
    }
    const matched = this.bookingsByIdMap().get(cleanId) || null;
    if (matched !== null && matched.source === 'rule' && !this.ruleBookingsCurrent) {
      return null;
    }
    const expectedOccEventId = cleanRenderedEventId || (matched && matched.repeat === 'once' ? cleanEventId : '');
    let intentMismatch = false;
    if (matched) {
      if (effectiveIntent === 'rule') {
        intentMismatch = matched.source !== 'rule' || matched.repeat !== 'once';
      } else if (effectiveIntent === 'rule_occurrence') {
        intentMismatch = !this.upcomingSnapshotCurrent ||
          matched.source !== 'rule' ||
          matched.repeat !== 'once' ||
          cleanRenderedEventId === '';
        if (!intentMismatch) {
          let foundRuleEvent = false;
          for (let i = 0; i < this.events.length; i += 1) {
            const ev = this.events[i];
            if (ev.provider === matched.provider &&
              ev.eventId === cleanRenderedEventId &&
              ev.bookingId === cleanId &&
              (ev.bookingRepeat === '' || ev.bookingRepeat === matched.repeat)) {
              foundRuleEvent = true;
              break;
            }
          }
          if (!foundRuleEvent) {
            intentMismatch = true;
          }
        }
      } else if (effectiveIntent === 'next') {
        intentMismatch = matched.repeat !== 'series' ||
          cleanEventId === '' ||
          (cleanRenderedEventId !== '' && cleanRenderedEventId !== cleanEventId) ||
          matched.next === null ||
          matched.next.eventId === '' ||
          matched.next.eventId !== cleanEventId;
      } else {
        intentMismatch = !this.upcomingSnapshotCurrent ||
          matched.repeat !== 'series' ||
          cleanEventId === '' ||
          (cleanRenderedEventId !== '' && cleanRenderedEventId !== cleanEventId);
        if (!intentMismatch) {
          let foundMatchingEvent = false;
          for (let i = 0; i < this.events.length; i += 1) {
            const ev = this.events[i];
            if (ev.provider === matched.provider &&
              ev.eventId === cleanEventId &&
              ev.bookingId === cleanId &&
              (ev.bookingRepeat === '' || ev.bookingRepeat === matched.repeat)) {
              foundMatchingEvent = true;
              break;
            }
          }
          if (!foundMatchingEvent) {
            intentMismatch = true;
          }
        }
      }
    }
    const oneOffEventMismatch = matched !== null &&
      expectedOccEventId !== '' &&
      matched.repeat === 'once' &&
      matched.next !== null &&
      matched.next.eventId !== '' &&
      matched.next.eventId !== expectedOccEventId;
    if (!matched || !canSkipMeetingBooking(matched) || matched.repeat !== renderedRepeat ||
      matched.source !== renderedSource || (cleanProvider !== '' && matched.provider !== cleanProvider) ||
      intentMismatch || oneOffEventMismatch) {
      this.bookingsSnapshotCurrent = false;
      this.setLaneError('booking', 'booking_changed', '');
      this.collectionRevision += 1;
      this.dataRevision += 1;
      if (!this.suspended) {
        void this.refresh(model, 14, true);
      }
      return null;
    }
    return await this.skipBookingOccurrence(model, bookingId, eventId);
  }

  async bookOccurrence(
    model: ClientModel,
    provider: string,
    eventId: string,
    repeat: MeetingBookingRepeatValue,
    passcode: string = ''
  ): Promise<MeetingBookingView | null> {
    if (!this.ownsCachedState(model) || !this.isAvailable(model) || !this.canBookOccurrence(provider, eventId, repeat)) return null;
    const body = buildMeetingBookingEventRequest(provider, eventId, repeat, passcode);
    if (!body) {
      this.setLaneError('booking', 'invalid_request', '');
      return null;
    }
    const occTarget: OccurrenceBookingTarget = { provider: provider.trim(), eventId: eventId.trim() };
    return await this.submitBooking(model, body, occTarget);
  }

  async bookTyped(
    model: ClientModel,
    rawInput: string,
    startIso: string,
    passcode: string = '',
    provider: string = ''
  ): Promise<MeetingBookingView | null> {
    if (!this.ensureActionOwner(model) || !this.isAvailable(model) || !this.canMutateBookings()) return null;
    const body = buildMeetingBookingTypedRequest(rawInput, startIso, passcode, provider);
    if (!body) {
      this.setLaneError('booking', 'invalid_request', '');
      return null;
    }
    return await this.submitBooking(model, body);
  }

  private settleBookingAckJoinState(
    booking: MeetingBookingView,
    startOccRevs: Map<string, number>,
    startJoinRev: number,
    startJoinSerial: number
  ): PendingJoinedDetail | null {
    const next = booking.next;
    let ackOccFenceOk = true;
    if (next !== null) {
      const key = this.normalizedOccurrenceKey(booking.provider, next.eventId);
      if (key !== '') {
        ackOccFenceOk = (startOccRevs.get(key) || 0) === this.getOccurrenceJoinRevision(key);
        if (ackOccFenceOk) {
          const isConfirmed = next.joinState === 'waiting' || next.joinState === 'joined';
          const isRequestedOnly = !isConfirmed && this.isLiveRequestedBookingJoin(booking.provider, next.eventId, next);
          if (isConfirmed || isRequestedOnly) {
            const prev = this.observedAffirmativeOccurrences.get(key);
            if (isConfirmed) {
              const nextSource: ObservedAffirmativeSource = next.joinId !== '' ? 'confirmed' : 'event';
              if (prev === undefined ||
                (next.joinId !== '' && (prev.joinId !== next.joinId || prev.source !== 'confirmed')) ||
                (next.joinId === '' && prev.source === 'requested')) {
                this.setObservedAffirmativeOccurrence(booking.provider, next.eventId, next.joinId, nextSource);
              }
            } else if (prev === undefined) {
              this.setObservedAffirmativeOccurrence(booking.provider, next.eventId, next.joinId, 'requested');
            }
          }
        }
      } else if (this.activeJoinOriginTarget !== null && this.activeJoinOriginTarget.eventId !== '') {
        const originKey = this.normalizedOccurrenceKey(
          this.activeJoinOriginTarget.provider,
          this.activeJoinOriginTarget.eventId
        );
        if (originKey !== '') {
          ackOccFenceOk = (startOccRevs.get(originKey) || 0) === this.getOccurrenceJoinRevision(originKey);
        }
      }
    }
    if (this.joinTransitionRevision === startJoinRev && this.joinSerial === startJoinSerial) {
      this.invalidateRetryTargetIfAffirmativelyJoined(false, true, startOccRevs);
      const originMatchesAck = next === null ||
        next.eventId === '' ||
        this.activeJoinOriginTarget === null ||
        this.activeJoinOriginTarget.eventId === '' ||
        this.normalizedOccurrenceKey(booking.provider, next.eventId) ===
          this.normalizedOccurrenceKey(this.activeJoinOriginTarget.provider, this.activeJoinOriginTarget.eventId);
      if (next !== null &&
        next.joinState === 'joined' &&
        ackOccFenceOk &&
        originMatchesAck &&
        this.activeJoin !== null &&
        this.activeJoin.state === 'waiting') {
        return this.promoteActiveJoinFromBookings();
      }
    }
    return null;
  }

  canRepairBookingPasscode(
    bookingId: string,
    renderedProvider: string,
    renderedRepeat: MeetingBookingRepeatValue,
    renderedEventId: string
  ): boolean {
    if (!this.canMutateBookings() || !this.bookingsSnapshotCurrent || this.loading) return false;
    return canRepairBookingPasscodeInMap(
      bookingId,
      renderedProvider,
      renderedRepeat,
      renderedEventId,
      this.bookingsByIdMap()
    );
  }

  async repairCalendarBookingPasscode(
    model: ClientModel,
    bookingId: string,
    renderedProvider: string,
    renderedRepeat: MeetingBookingRepeatValue,
    renderedEventId: string,
    passcode: string
  ): Promise<MeetingBookingView | null> {
    if (!this.ownsCachedState(model) || !this.isAvailable(model)) return null;
    if (passcode.trim().length === 0 || passcode.length > MEETINGS_PASSCODE_MAX_LENGTH) {
      this.setLaneError('booking', 'invalid_request', '');
      this.dataRevision += 1;
      return null;
    }
    if (!this.canRepairBookingPasscode(bookingId, renderedProvider, renderedRepeat, renderedEventId)) {
      this.bookingsSnapshotCurrent = false;
      this.setLaneError('booking', 'booking_changed', '');
      this.collectionRevision += 1;
      this.dataRevision += 1;
      if (!this.suspended) {
        void this.refresh(model, 14, true);
      }
      return null;
    }
    const cleanProvider = renderedProvider.trim();
    const cleanEventId = renderedEventId.trim();
    // Preserve boundary whitespace in the submitted passcode (matching join/typed-booking builders).
    const body = buildMeetingBookingEventRequest(cleanProvider, cleanEventId, renderedRepeat, passcode);
    if (!body) {
      this.setLaneError('booking', 'invalid_request', '');
      this.dataRevision += 1;
      return null;
    }
    const occTarget: OccurrenceBookingTarget = { provider: cleanProvider, eventId: cleanEventId };
    return await this.submitBooking(model, body, occTarget, bookingId.trim());
  }

  private async submitBooking(
    model: ClientModel,
    body: Record<string, Object>,
    occTarget?: OccurrenceBookingTarget,
    repairBookingId: string = ''
  ): Promise<MeetingBookingView | null> {
    if (!this.ensureActionOwner(model) || !this.isAvailable(model) || !this.canMutateBookings()) return null;
    const expectedRepairId = repairBookingId.trim();
    const isRepair = expectedRepairId !== '';
    const bookingSeq = ++this.bookingSerial;
    const startJoinRev = this.joinTransitionRevision;
    const startJoinSerial = this.joinSerial;
    const startOccRevs: Map<string, number> = new Map<string, number>(this.occurrenceJoinRevision);
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    const current = (): boolean => this.bookingSerial === bookingSeq && this.authEpoch === auth && model.owns(gen, scope);
    this.submittingBooking = true;
    this.clearLaneError('booking');
    const expectedProvider = occTarget
      ? occTarget.provider
      : (typeof body['provider'] === 'string' ? (body['provider'] as string).trim() : '');
    const expectedRepeat: MeetingBookingRepeatValue = body['repeat'] === 'series' ? 'series' : 'once';
    const priorBookingSources: Map<string, MeetingBookingSourceValue> = new Map<string, MeetingBookingSourceValue>();
    for (let i = 0; i < this.bookings.length; i += 1) {
      priorBookingSources.set(this.bookings[i].id, this.bookings[i].source);
    }
    const typedStartIso = typeof body['start'] === 'string' ? (body['start'] as string).trim() : '';
    const pendingReconcile: PendingBookingReconcile = {
      op: isRepair ? 'repair' : 'create',
      provider: expectedProvider,
      bookingId: expectedRepairId,
      eventId: occTarget ? occTarget.eventId : '',
      repeat: expectedRepeat,
      source: '',
      hadLoadedSnapshot: this.bookingsLoaded,
      priorBookingSources: priorBookingSources,
      start: '',
      end: '',
      pageFrom: ''
    };
    try {
      const res = await model.repo().call(MEETINGS_BOOKINGS_PATH, 'POST', body, '', current);
      if (!current()) return null;
      const booking = parseAuthoritativeMeetingBooking(res, '', expectedProvider);
      const typedStartKey = rfc3339ExactInstantKey(typedStartIso);
      const ackStartKey = booking !== null && booking.next !== null ? rfc3339ExactInstantKey(booking.next.start) : '';
      const invalidCreateAck = !booking ||
        booking.repeat !== expectedRepeat ||
        booking.source === 'rule' ||
        (isRepair && booking.passcodeUnreadable) ||
        (occTarget === undefined &&
          (booking.next === null ||
            booking.next.eventId !== '' ||
            typedStartKey === '' ||
            ackStartKey === '' ||
            ackStartKey !== typedStartKey)) ||
        (occTarget !== undefined &&
          expectedRepeat === 'once' &&
          (booking.next === null || booking.next.eventId !== occTarget.eventId));
      if (invalidCreateAck || !booking) {
        this.handleMalformedBookingAck(model, pendingReconcile);
        return null;
      }
      if (isRepair && booking.id !== expectedRepairId) {
        // Concurrent delete/replace or series fold returned a semantically valid booking with a different ID;
        // do not accept as in-place repair.
        this.bookingsSnapshotCurrent = false;
        this.upcomingSnapshotCurrent = false;
        this.setLaneError('booking', 'booking_rebooked', '');
        this.collectionRevision += 1;
        this.dataRevision += 1;
        if (!this.suspended) {
          void this.refresh(model, 14, true);
        }
        return null;
      }
      if (!this.suspended) {
        this.upsertBookingLocally(booking);
        if (occTarget) {
          this.unconfirmedBookingOccurrences.delete(this.normalizedOccurrenceKey(occTarget.provider, occTarget.eventId));
          this.applyBookingToEvents(occTarget.provider, occTarget.eventId, booking.id, booking.repeat);
        }
        const promotedFromAck = this.settleBookingAckJoinState(booking, startOccRevs, startJoinRev, startJoinSerial);
        this.preserveConfirmedActiveJoinedOnCollections(true, false);
        this.bookingsSnapshotCurrent = false;
        this.upcomingSnapshotCurrent = false;
        this.collectionRevision += 1;
        this.dataRevision += 1;
        await this.refreshInternal(model, 14, {
          preserveError: true,
          acknowledgeUnconfirmedNotice: false,
          isReadyFollowUp: false,
          forceHydratePendingDetail: promotedFromAck !== null
        });
        if (!current()) return null;
      }
      return booking;
    } catch (error) {
      if (!current()) return null;
      const code = this.handleHttpError(error as Object, 'booking');
      const ambiguous = error instanceof HttpFailure && (error.resultUnknown || error.resultPending);
      if (ambiguous) {
        this.reconcileRequired = true;
        this.pendingBookingReconcile = pendingReconcile;
        this.bookingsSnapshotCurrent = false;
        this.collectionRevision += 1;
        this.dataRevision += 1;
      }
      if (code === 'not_found' && Object.keys(body).includes('event_id')) {
        this.setLaneError('booking', 'booking_changed', '');
      }
      if (!this.suspended && (code === 'booking_changed' || code === 'not_found' || ambiguous)) {
        void this.refresh(model, 14, true);
      }
      return null;
    } finally {
      if (this.bookingSerial === bookingSeq) this.submittingBooking = false;
    }
  }

  async cancelBooking(
    model: ClientModel,
    bookingId: string,
    repeat: MeetingBookingRepeatValue
  ): Promise<boolean> {
    if (!this.ownsCachedState(model)) return false;
    const path = meetingsBookingCancelPath(bookingId, repeat);
    if (!path || !this.isAvailable(model) || !this.canMutateBookings()) return false;
    const cleanId = bookingId.trim();
    let cachedProvider = '';
    for (let i = 0; i < this.bookings.length; i += 1) {
      if (this.bookings[i].id === cleanId) {
        cachedProvider = this.bookings[i].provider;
        if (!canCancelMeetingBooking(this.bookings[i])) {
          return false;
        }
        break;
      }
    }
    const pendingReconcile: PendingBookingReconcile = {
      op: 'cancel',
      provider: cachedProvider,
      bookingId: cleanId,
      eventId: '',
      repeat: repeat,
      source: '',
      hadLoadedSnapshot: true,
      priorBookingSources: new Map<string, MeetingBookingSourceValue>(),
      start: '',
      end: '',
      pageFrom: ''
    };
    const bookingSeq = ++this.bookingSerial;
    const startJoinRev = this.joinTransitionRevision;
    const startJoinSerial = this.joinSerial;
    const startOccRevs: Map<string, number> = new Map<string, number>(this.occurrenceJoinRevision);
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    const current = (): boolean => this.bookingSerial === bookingSeq && this.authEpoch === auth && model.owns(gen, scope);
    this.mutatingBookingId = cleanId;
    this.clearLaneError('booking');
    try {
      const res = await model.repo().call(path, 'DELETE', undefined, '', current);
      if (!current()) return false;
      const parsedBookings = parseAuthoritativeMeetingBookings(res);
      const stillPresent = parsedBookings
        ? parsedBookings.bookings.some((b: MeetingBookingView) => b.id === cleanId)
        : false;
      if (!parsedBookings || stillPresent) {
        this.handleMalformedBookingAck(model, pendingReconcile);
        return false;
      }
      if (!this.suspended) {
        // Apply the authoritative DELETE replacement collection directly so concurrent booking changes stay visible.
        this.bookings = parsedBookings.bookings.slice();
        this.preserveConfirmedActiveJoinedOnCollections(true, false);
        this.bookingsLoaded = true;
        this.reconcileObservedAffirmativeOnRefresh(null, [], this.bookings, /* bookingsFresh= */ true, startOccRevs);
        if (this.joinTransitionRevision === startJoinRev && this.joinSerial === startJoinSerial) {
          this.invalidateRetryTargetIfAffirmativelyJoined(false, true, startOccRevs);
        }
        let promotedFromDelete: PendingJoinedDetail | null = null;
        if (this.activeJoin !== null && this.activeJoin.state === 'waiting' &&
          this.joinTransitionRevision === startJoinRev && this.joinSerial === startJoinSerial) {
          // Promote before overlaying so a DELETE snapshot already reporting `joined` is never regressed.
          promotedFromDelete = this.promoteActiveJoinFromBookings();
        }
        if (this.activeJoin !== null) {
          const activeTarget = this.currentJoinEventTarget();
          const activeState = this.activeJoin.state;
          const activeJoinId = this.activeJoin.joinId;
          if (activeState === 'waiting' || activeState === 'joined') {
            if (activeTarget !== null || activeJoinId !== '') {
              this.applyJoinStateToBookings(activeTarget, activeJoinId, activeState);
            }
          } else if (this.joinTransitionRevision !== startJoinRev) {
            const competing = activeTarget !== null && activeTarget.eventId !== '' &&
              this.hasCompetingObservedAffirmativeJoin(activeTarget.provider, activeTarget.eventId, activeJoinId);
            const bookingTarget: LastJoinTarget | null = competing ? null : activeTarget;
            if (bookingTarget !== null || activeJoinId !== '') {
              this.applyJoinStateToBookings(bookingTarget, activeJoinId, activeState);
            }
          }
        }
        this.bookingsSnapshotCurrent = false;
        this.upcomingSnapshotCurrent = false;
        this.collectionRevision += 1;
        this.dataRevision += 1;
        await this.refreshInternal(model, 14, {
          preserveError: true,
          acknowledgeUnconfirmedNotice: false,
          isReadyFollowUp: false,
          forceHydratePendingDetail: promotedFromDelete !== null
        });
        if (!current()) return false;
      }
      return true;
    } catch (error) {
      if (!current()) return false;
      const code = this.handleHttpError(error as Object, 'booking');
      const ambiguous = error instanceof HttpFailure && (error.resultUnknown || error.resultPending);
      if (ambiguous) {
        this.reconcileRequired = true;
        this.pendingBookingReconcile = pendingReconcile;
        this.bookingsSnapshotCurrent = false;
        this.collectionRevision += 1;
        this.dataRevision += 1;
      }
      if (code === 'not_found') {
        this.setLaneError('booking', 'booking_changed', '');
      }
      if (!this.suspended && (code === 'booking_changed' || code === 'not_found' || ambiguous)) {
        void this.refresh(model, 14, true);
      }
      return false;
    } finally {
      if (this.bookingSerial === bookingSeq) this.mutatingBookingId = '';
    }
  }

  async skipBookingOccurrence(
    model: ClientModel,
    bookingId: string,
    eventId: string = ''
  ): Promise<MeetingBookingView | null> {
    if (!this.ownsCachedState(model)) return null;
    const path = meetingsBookingSkipPath(bookingId);
    if (!path || !this.isAvailable(model) || !this.canMutateBookings()) return null;
    const cleanId = bookingId.trim();
    const cleanEventId = eventId.trim();
    let expectedProvider = '';
    let cachedRepeat: MeetingBookingRepeatValue | '' = '';
    let cachedSource: MeetingBookingSourceValue | '' = '';
    let cachedNextEventId = '';
    let cachedNextStart = '';
    let cachedNextEnd = '';
    for (let i = 0; i < this.bookings.length; i += 1) {
      if (this.bookings[i].id === cleanId) {
        expectedProvider = this.bookings[i].provider;
        cachedRepeat = this.bookings[i].repeat;
        cachedSource = this.bookings[i].source;
        const nextOcc = this.bookings[i].next;
        cachedNextEventId = nextOcc ? nextOcc.eventId : '';
        cachedNextStart = nextOcc ? nextOcc.start : '';
        cachedNextEnd = nextOcc ? nextOcc.end : '';
        break;
      }
    }
    const effectiveEventId = cleanEventId || cachedNextEventId;
    const cachedWasNext = cachedNextEventId !== '' && effectiveEventId === cachedNextEventId;
    const occKey = this.normalizedOccurrenceKey(expectedProvider, effectiveEventId);
    const matchedEv = occKey !== '' ? this.eventsByOccurrenceMap().get(occKey) : undefined;
    const skipStart = matchedEv ? matchedEv.start : (cachedWasNext ? cachedNextStart : '');
    const skipEnd = matchedEv ? matchedEv.end : (cachedWasNext ? cachedNextEnd : '');
    const skipPageFrom = occKey !== '' ? (this.occurrencePageFrom.get(occKey) || '') : '';
    const pendingReconcile: PendingBookingReconcile = {
      op: (cachedSource === 'rule' && cachedRepeat === 'once') ? 'skip_rule' : 'skip_series',
      provider: expectedProvider,
      bookingId: cleanId,
      eventId: effectiveEventId,
      repeat: cachedRepeat === 'once' ? 'once' : 'series',
      source: cachedSource,
      hadLoadedSnapshot: true,
      priorBookingSources: new Map<string, MeetingBookingSourceValue>(),
      start: skipStart,
      end: skipEnd,
      pageFrom: skipPageFrom
    };
    const bookingSeq = ++this.bookingSerial;
    const startJoinRev = this.joinTransitionRevision;
    const startJoinSerial = this.joinSerial;
    const startOccRevs: Map<string, number> = new Map<string, number>(this.occurrenceJoinRevision);
    const gen = model.connectionGeneration();
    const scope = model.scope();
    const auth = this.authEpoch;
    const current = (): boolean => this.bookingSerial === bookingSeq && this.authEpoch === auth && model.owns(gen, scope);
    this.mutatingBookingId = cleanId;
    this.clearLaneError('booking');
    try {
      const body = buildMeetingBookingSkipRequest(eventId);
      const res = await model.repo().call(path, 'POST', body, '', current);
      if (!current()) return null;
      const updated = parseAuthoritativeMeetingBooking(res, cleanId, expectedProvider);
      if (updated === null || isInvalidSkipBookingAck(updated, effectiveEventId, cachedSource, cachedRepeat)) {
        this.handleMalformedBookingAck(model, pendingReconcile);
        return null;
      }
      if (!this.suspended) {
        this.applySkipResultLocally(cleanId, updated);
        const promotedFromAck = this.settleBookingAckJoinState(updated, startOccRevs, startJoinRev, startJoinSerial);
        this.preserveConfirmedActiveJoinedOnCollections(true, false);
        this.bookingsSnapshotCurrent = false;
        this.upcomingSnapshotCurrent = false;
        this.collectionRevision += 1;
        this.dataRevision += 1;
        await this.refreshInternal(model, 14, {
          preserveError: true,
          acknowledgeUnconfirmedNotice: false,
          isReadyFollowUp: false,
          forceHydratePendingDetail: promotedFromAck !== null
        });
        if (!current()) return null;
      }
      return updated;
    } catch (error) {
      if (!current()) return null;
      const code = this.handleHttpError(error as Object, 'booking');
      const ambiguous = error instanceof HttpFailure && (error.resultUnknown || error.resultPending);
      if (ambiguous) {
        this.reconcileRequired = true;
        this.pendingBookingReconcile = pendingReconcile;
        this.bookingsSnapshotCurrent = false;
        this.collectionRevision += 1;
        this.dataRevision += 1;
      }
      if (code === 'not_found') {
        this.setLaneError('booking', 'booking_changed', '');
      } else if (code === 'limit_reached') {
        this.setLaneError('booking', 'skip_limit_reached', '');
      }
      if (!this.suspended && (code === 'booking_changed' || code === 'not_found' || ambiguous)) {
        void this.refresh(model, 14, true);
      }
      return null;
    } finally {
      if (this.bookingSerial === bookingSeq) this.mutatingBookingId = '';
    }
  }
}
