import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { i18n } from '@kit.LocalizationKit';
import {
  buildUrgentCallFeedbackBody,
  buildUrgentCallStateBody,
  DEFAULT_REALTIME_FALLBACK_MS,
  isReviewUrgentCall,
  launchOutboundCall,
  OutboundCallAbortHandle,
  parseLiveCallsList,
  parseLiveCallsWsEvent,
  parseUrgentCallFeedbackResponse,
  parseUrgentCallInfo,
  parseUrgentCallWsEvent,
  shouldEndLocalVoiceCall,
  URGENT_CALL_RING_TIMEOUT_MS,
  urgentCallFeedbackPath,
  UrgentCallStateMachine
} from '../core/UrgentCallSession';
import type {
  CallFeedbackVerdict,
  LiveCallRecord,
  OutboundCallMode,
  OutboundVoiceStartRequest,
  UrgentCallCardInput,
  UrgentCallFeedbackResponse,
  UrgentCallInfo,
  UrgentCallPendingDecision,
  UrgentCallPhase,
  UrgentCallReportState,
  UrgentCallTranscriptLine,
  UrgentCallTurnOutcome,
  UrgentTurnReceipt,
  UrgentTurnState
} from '../core/UrgentCallSession';
import { buildUndoTightenBody, parseUrgentCallSettingsAnswer, URGENT_CALL_UNDO_TIGHTEN_PATH } from '../core/UrgentCallSettings';
import type { UrgentCallSettingsAnswer } from '../core/UrgentCallSettings';
import { tr } from '../design/Strings';
import { HttpFailure } from '../platform/HubTransport';
import { NativeDictation } from '../platform/NativeDictation';
import type { DictationListener } from '../platform/NativeDictation';
import { nativeReadAloud } from '../platform/NativeReadAloud';
import { nativeVoipCall } from '../platform/NativeVoipCall';
import { ClientModel } from './ClientModel';
import { Decision, Wire } from './Wire';

function extractCardInput(decision: Decision | undefined): UrgentCallCardInput | undefined {
  if (!decision || (decision.status && decision.status !== 'open')) return undefined;
  let data: Record<string, Object> = {};
  try { data = Wire.parse(decision.raw || '{}'); } catch (_) { data = {}; }
  const held = Wire.bool(data, 'supervisor_held');
  if (held) return undefined;
  const kind = decision.kind || Wire.text(data, 'kind');
  let question = '';
  const options: string[] = [];
  const rawQuestions = data['questions'];
  if (Array.isArray(rawQuestions) && (rawQuestions as Object[]).length > 0) {
    const first = (rawQuestions as Object[])[0];
    if (first && typeof first === 'object' && !Array.isArray(first)) {
      const qRec = first as Record<string, Object>;
      question = Wire.text(qRec, 'question');
      const rawOpts = qRec['options'];
      if (Array.isArray(rawOpts)) {
        for (const item of rawOpts as Object[]) {
          if (typeof item === 'string' && (item as string).trim()) {
            options.push((item as string).trim());
          } else if (item && typeof item === 'object' && !Array.isArray(item)) {
            const label = Wire.text(item as Record<string, Object>, 'label').trim();
            if (label) options.push(label);
          }
        }
      }
    }
  }
  if (options.length === 0 && decision.options.length > 0) {
    for (const opt of decision.options) {
      if (opt.trim()) options.push(opt.trim());
    }
  }
  const summary = decision.prompt || Wire.text(data, 'summary') || Wire.text(data, 'tool_name');
  return {
    id: decision.id,
    kind: kind,
    answerableHere: !held,
    question: question || decision.prompt,
    options: options,
    summary: summary,
    createdAt: Wire.text(data, 'created_at') || Wire.text(Wire.object(data, 'interaction'), 'created_at')
  };
}

interface CallOwner {
  readonly model: ClientModel;
  readonly generation: number;
  readonly scope: string;
  readonly id: string;
  readonly epoch: number;
}

function turnFailure(error: Error): UrgentTurnReceipt {
  if (!(error instanceof HttpFailure)) return 'unknown';
  if (error.resultUnknown || error.resultPending || error.status === 202 ||
    ['answer_queued', 'unconfirmed', 'answer_unconfirmed', 'command_input_unconfirmed', 'pending_action'].includes(error.code)) return 'unknown';
  if (error.status === 410 || error.code === 'not_pending') return 'settled';
  return 'failed';
}

function turnReceipt(result: Record<string, Object>, isDecision: boolean): UrgentTurnReceipt {
  if (isDecision && Wire.bool(result, 'already')) return 'settled';
  const state = Wire.text(result, 'state'), delivered = Wire.text(result, 'delivered');
  if (state === 'pending' || state === 'unknown' || delivered === 'unknown' ||
    Wire.text(result, 'status') === 'unconfirmed') return 'unknown';
  if (result['ok'] === false || state === 'failed' || delivered === 'none') return 'failed';
  if (delivered === 'later' || Wire.bool(result, 'queued') || Wire.text(result, 'status') === 'queued') {
    return isDecision ? 'unknown' : 'held';
  }
  // The message endpoint permits an empty 200. Decisions require an affirmative receipt.
  if (isDecision && !Wire.bool(result, 'ok')) return 'unknown';
  return 'delivered';
}

@ObservedV2
export class UrgentCallCenter {
  static onUrgentCallLifecycle: ((active: boolean, title?: string) => void) | undefined = undefined;
  @Trace activeCall: UrgentCallInfo | undefined = undefined;
  @Trace phase: UrgentCallPhase = 'idle';
  @Trace overlayVisible: boolean = false;
  @Trace minimized: boolean = false;
  @Trace lines: UrgentCallTranscriptLine[] = [];
  @Trace pendingDecision: UrgentCallPendingDecision | undefined = undefined;
  @Trace activeCard: UrgentCallCardInput | undefined = undefined;
  @Trace muted: boolean = false;
  @Trace held: boolean = false;
  @Trace speakerOn: boolean = true;
  @Trace tapOnly: boolean = false;
  @Trace listeningSpeech: boolean = false;
  @Trace speechPreview: string = '';
  @Trace elapsedSeconds: number = 0;
  @Trace systemCallUiActive: boolean = false;
  @Trace error: string = '';
  @Trace turnState: UrgentTurnState = 'ready';
  @Trace typedInput: string = '';
  private draftRevision: number = 0;
  private activeOwner: CallOwner | undefined = undefined;
  @Trace liveCalls: LiveCallRecord[] = [];
  @Trace activeReviewId: string = '';
  @Trace activeReviewCallId: string = '';
  @Trace callMode: OutboundCallMode = 'walkie_talkie';
  @Trace feedbackSubmitted: string = '';
  @Trace feedbackAutoTightened: boolean = false;

  private readonly machine: UrgentCallStateMachine = new UrgentCallStateMachine();
  private ownerModel: ClientModel | undefined = undefined;
  private ownerScope: string = '';
  private ownerGeneration: number = -1;
  private abilityContext: common.UIAbilityContext | undefined = undefined;
  private ringTimer: number = -1;
  private elapsedTimer: number = -1;
  private maxDurationTimer: number = -1;
  private dictation: NativeDictation | undefined = undefined;
  private speechSequence: number = 0;
  private realtimeVoiceSeq: number = 0;
  private activeRealtimeAbort: OutboundCallAbortHandle | undefined = undefined;
  private activeRealtimeCallId: string = '';
  private activeRealtimeEnd: ((callIds: string[]) => void) | undefined = undefined;
  private callEpoch: number = 0;
  private ringRequestSeq: number = 0;
  private pendingRingCallId: string = '';
  private pendingRingModel: ClientModel | undefined = undefined;
  private answeringEpoch: number = -1;
  private endingEpoch: number = -1;
  private liveCallsSeq: number = 0;
  private feedbackSeq: number = 0;
  private onOpenReviewCall: ((reviewId: string, callId: string) => void) | undefined = undefined;
  private onRemoteEndVoiceCall: ((callIds: string[]) => void) | undefined = undefined;
  private onStartOutboundRealtime: ((mid: string, sid: string, outbound: OutboundVoiceStartRequest, onEnded: (sec: number, transcript: string) => void) => void) | undefined = undefined;
  private callbackOwnerModel: ClientModel | undefined = undefined;
  private callbackOwnerScope: string = '';

  constructor() {
    nativeVoipCall.setCallbacks({
      onAnswer: (callId: string): void => {
        if (this.activeCall && this.activeCall.id === callId && this.phase === 'ringing') {
          void this.answerCall();
        }
      },
      onReject: (callId: string): void => {
        if (this.activeCall && this.activeCall.id === callId && this.phase === 'ringing') {
          void this.declineCall();
        }
      },
      onHangUp: (callId: string): void => {
        if (this.activeCall && this.activeCall.id === callId && this.phase !== 'idle' && this.phase !== 'ended') {
          void this.hangUp();
        }
      },
      onMuteChanged: (callId: string, muted: boolean): void => {
        if (this.activeCall && this.activeCall.id === callId) {
          this.setMuted(muted);
        }
      },
      onSpeakerChanged: (callId: string, speakerOn: boolean): void => {
        if (this.activeCall && this.activeCall.id === callId) {
          this.setSpeaker(speakerOn);
        }
      }
    });
  }

  bind(
    model: ClientModel,
    context: common.UIAbilityContext | undefined,
    onOpenReviewCall?: (reviewId: string, callId: string) => void,
    onRemoteEndVoiceCall?: (callIds: string[]) => void,
    onStartOutboundRealtime?: (mid: string, sid: string, outbound: OutboundVoiceStartRequest, onEnded: (sec: number, transcript: string) => void) => void
  ): void {
    const nextScope = typeof model.scope === 'function' ? model.scope() : '';
    const nextGeneration = typeof model.connectionGeneration === 'function' ? model.connectionGeneration() : -1;
    const callbackOwnerChanged = (this.callbackOwnerModel !== undefined && this.callbackOwnerModel !== model) ||
      (this.callbackOwnerScope !== '' && nextScope !== '' && this.callbackOwnerScope !== nextScope);
    const modelOrScopeChanged = (this.ownerModel !== undefined && this.ownerModel !== model) ||
      (this.ownerScope !== '' && nextScope !== '' && this.ownerScope !== nextScope) ||
      callbackOwnerChanged ||
      (this.activeOwner !== undefined && (this.activeOwner.model !== model ||
        (nextScope !== '' && this.activeOwner.scope !== nextScope)));
    const generationChanged = (this.ownerModel === model && this.ownerGeneration !== -1 &&
      nextGeneration !== -1 && this.ownerGeneration !== nextGeneration) ||
      (this.activeOwner !== undefined && typeof this.activeOwner.model.owns === 'function' &&
        !this.activeOwner.model.owns(this.activeOwner.generation, this.activeOwner.scope));
    const switchedOwner = modelOrScopeChanged || generationChanged;
    this.ownerModel = model;
    if (nextScope || modelOrScopeChanged) this.ownerScope = nextScope;
    if (nextGeneration !== -1 || modelOrScopeChanged) this.ownerGeneration = nextGeneration;
    if (switchedOwner) {
      this.liveCallsSeq++;
      this.ringRequestSeq++;
      this.feedbackSeq++;
      this.pendingRingCallId = '';
      this.pendingRingModel = undefined;
      this.liveCalls = [];
      this.feedbackSubmitted = '';
      this.feedbackAutoTightened = false;
      this.error = '';
      this.tapOnly = false;
      const priorCallId = this.activeCall?.id || this.activeRealtimeCallId;
      const priorActive = this.hasActiveCall();
      if (this.activeCall || this.activeOwner || this.dictation || this.typedInput ||
        this.activeRealtimeAbort || this.activeRealtimeCallId ||
        this.ringTimer !== -1 || this.elapsedTimer !== -1 || this.maxDurationTimer !== -1) {
        const priorEpoch = this.callEpoch;
        this.speechSequence++;
        nativeReadAloud.stop().catch(() => {});
        if (priorActive) {
          this.machine.end(Date.now(), tr('voice_you'));
          this.endingEpoch = priorEpoch;
        }
        this.resetCallState();
        if (priorActive && priorCallId) {
          nativeVoipCall.reportCallStateChange(priorCallId, 'disconnected').catch(() => {});
        }
      }
      if (modelOrScopeChanged) {
        this.clearOwnerCallbacks();
      }
    } else if (this.pendingRingModel && this.pendingRingModel !== model) {
      this.ringRequestSeq++;
      this.pendingRingCallId = '';
      this.pendingRingModel = undefined;
    }
    if (context) this.abilityContext = context;
    if (onOpenReviewCall) this.onOpenReviewCall = onOpenReviewCall;
    if (onRemoteEndVoiceCall) this.onRemoteEndVoiceCall = onRemoteEndVoiceCall;
    if (onStartOutboundRealtime) this.onStartOutboundRealtime = onStartOutboundRealtime;
    if (onOpenReviewCall || onRemoteEndVoiceCall || onStartOutboundRealtime) {
      this.callbackOwnerModel = model;
      this.callbackOwnerScope = nextScope;
    }
  }

  hasActiveCall(): boolean {
    return !!this.activeCall && this.phase !== 'idle' && this.phase !== 'ended';
  }

  hasMinimizedCall(): boolean {
    return this.hasActiveCall() && this.minimized;
  }

  remoteLiveCalls(): LiveCallRecord[] {
    return this.liveCalls.filter((c: LiveCallRecord) => !c.here && !c.ending);
  }

  minimize(): void {
    if (!this.hasActiveCall()) return;
    this.minimized = true;
    this.overlayVisible = false;
  }

  restore(): void {
    if (!this.hasActiveCall()) return;
    this.minimized = false;
    this.overlayVisible = true;
  }

  private syncFromMachine(): void {
    this.phase = this.machine.phase;
    this.turnState = this.machine.turnState;
    this.lines = this.machine.lines.slice();
    this.pendingDecision = this.machine.pending;
    this.activeCard = this.machine.card;
    this.muted = this.machine.muted;
    this.held = this.machine.held;
  }

  private clearTimers(): void {
    if (this.ringTimer !== -1) { clearTimeout(this.ringTimer); this.ringTimer = -1; }
    if (this.elapsedTimer !== -1) { clearInterval(this.elapsedTimer); this.elapsedTimer = -1; }
    if (this.maxDurationTimer !== -1) { clearTimeout(this.maxDurationTimer); this.maxDurationTimer = -1; }
  }

  private stopDictation(): void {
    const run = this.dictation;
    this.dictation = undefined;
    this.listeningSpeech = false;
    this.speechPreview = '';
    run?.cancel();
  }

  private clearOwnerCallbacks(): void {
    this.onOpenReviewCall = undefined;
    this.onRemoteEndVoiceCall = undefined;
    this.onStartOutboundRealtime = undefined;
    this.callbackOwnerModel = undefined;
    this.callbackOwnerScope = '';
  }

  private cancelRealtimeVoice(callId: string = ''): void {
    this.realtimeVoiceSeq++;
    const abort = this.activeRealtimeAbort;
    this.activeRealtimeAbort = undefined;
    const liveCallId = this.activeRealtimeCallId || callId;
    this.activeRealtimeCallId = '';
    const endVoice = this.activeRealtimeEnd ||
      (liveCallId && this.callMode === 'realtime' ? this.onRemoteEndVoiceCall : undefined);
    this.activeRealtimeEnd = undefined;
    if (abort) {
      try { abort.abort(); }
      catch (err) { console.warn('urgent_call:realtime_abort_failed', err instanceof Error ? err.message : 'error'); }
    }
    if (liveCallId && endVoice) {
      try { endVoice([liveCallId]); }
      catch (err) { console.warn('urgent_call:realtime_end_failed', err instanceof Error ? err.message : 'error'); }
    }
  }

  async receiveUrgentCallEvent(model: ClientModel, data: Record<string, Object>): Promise<void> {
    const ev = parseUrgentCallWsEvent(data);
    if (!ev) return;
    if (ev.state === 'ringing') {
      if ((this.activeCall && this.activeCall.id === ev.id && this.activeOwner &&
          this.activeOwner.model === model && this.ownsCall(this.activeOwner) &&
          this.phase !== 'idle' && this.phase !== 'ended') ||
        (this.pendingRingCallId === ev.id && (!this.pendingRingModel || this.pendingRingModel === model))) {
        return;
      }
      await this.ringIncoming(model, ev.id);
      return;
    }
    if (this.pendingRingCallId === ev.id && (!this.pendingRingModel || this.pendingRingModel === model)) {
      this.ringRequestSeq++;
      this.pendingRingCallId = '';
      this.pendingRingModel = undefined;
    }
    const active = this.activeOwner;
    if (active && active.model !== model) return;
    const terminal = ['ended', 'declined', 'cancelled', 'failed', 'missed'].includes(ev.state);
    const sameOwnerScope = !!active && active.model === model &&
      (typeof model.scope !== 'function' || !active.scope || model.scope() === active.scope);
    const activeMatches = !!active && active.id === ev.id && active.epoch === this.callEpoch &&
      this.endingEpoch !== active.epoch && this.activeCall?.id === ev.id &&
      (this.ownsCall(active) || (sameOwnerScope && (terminal || this.phase === 'ringing')));
    if (activeMatches && (this.phase === 'ringing' || terminal)) {
      this.endingEpoch = active.epoch;
      this.speechSequence++;
      if (this.hasActiveCall()) this.machine.end(Date.now(), tr('voice_you'));
      this.cancelRealtimeVoice(ev.id);
      this.clearTimers();
      this.stopDictation();
      nativeReadAloud.stop().catch(() => {});
      try {
        await nativeVoipCall.reportCallStateChange(ev.id, 'disconnected');
      } finally {
        if (active === this.activeOwner) this.resetCallState();
      }
    }
  }

  async receiveLiveCallsEvent(model: ClientModel, data: Record<string, Object>): Promise<void> {
    const ev = parseLiveCallsWsEvent(data);
    if (!ev || (this.activeOwner && this.activeOwner.model !== model)) return;
    if (this.ownerModel !== undefined && this.ownerModel !== model) return;
    const scope = typeof model.scope === 'function' ? model.scope() : '';
    const scopeChanged = (this.ownerScope !== '' && scope !== '' && this.ownerScope !== scope) ||
      (this.callbackOwnerModel !== undefined && this.callbackOwnerModel !== model) ||
      (this.callbackOwnerScope !== '' && scope !== '' && this.callbackOwnerScope !== scope);
    if (scopeChanged) {
      this.clearOwnerCallbacks();
      this.liveCalls = [];
    }
    this.ownerModel = model;
    if (scope || scopeChanged) this.ownerScope = scope;
    if (ev.end.length > 0) {
      if (this.activeCall && ev.end.includes(this.activeCall.id) && this.hasActiveCall()) {
        await this.hangUp();
      }
      if (shouldEndLocalVoiceCall(ev.end, this.liveCalls)) {
        this.onRemoteEndVoiceCall?.(ev.end);
      }
    }
    await this.refreshLiveCalls(model);
  }

  async refreshLiveCalls(model?: ClientModel): Promise<void> {
    const owner = model || this.ownerModel;
    if (!owner || (!owner.connected && !owner.demo)) return;
    const seq = ++this.liveCallsSeq;
    const generation = owner.connectionGeneration();
    const scope = owner.scope();
    try {
      const raw = await owner.repo().call('/api/v1/assistant/live-calls', 'GET');
      if (seq !== this.liveCallsSeq || (this.ownerModel && owner !== this.ownerModel) || !owner.owns(generation, scope)) return;
      this.liveCalls = parseLiveCallsList(raw);
    } catch (_) {}
  }

  async endLiveCall(model: ClientModel, callId: string): Promise<boolean> {
    const cleanId = (callId || '').trim();
    if (!cleanId) return false;
    try {
      await model.repo().call('/api/v1/assistant/live-calls/' + encodeURIComponent(cleanId) + '/end', 'POST', {});
      await this.refreshLiveCalls(model);
      return true;
    } catch (_) {
      return false;
    }
  }

  async fetchUrgentCall(model: ClientModel, callId: string): Promise<UrgentCallInfo | undefined> {
    const raw = await model.repo().call('/api/v1/assistant/calls/' + encodeURIComponent(callId), 'GET');
    return parseUrgentCallInfo(raw);
  }

  async reportCallState(
    model: ClientModel,
    callId: string,
    state: UrgentCallReportState,
    seconds?: number,
    outcome?: string,
    transcript?: string,
    owner?: CallOwner
  ): Promise<UrgentCallInfo | undefined> {
    const body = buildUrgentCallStateBody(state, seconds, outcome, transcript);
    const path = '/api/v1/assistant/calls/' + encodeURIComponent(callId) + '/state';
    // The call may have been replaced while a native state change was pending. The
    // original owner can still receive its own report, but no newer UI may inherit it.
    const generation = owner ? owner.generation : model.connectionGeneration();
    const scope = owner ? owner.scope : model.scope();
    const admitted = (): boolean => model.owns(generation, scope) &&
      (!owner || owner.model === model && owner.id === callId);
    if (!admitted()) return undefined;
    try {
      const raw = await model.repo().call(path, 'POST', body, '', admitted);
      if (!admitted()) return undefined;
      const reported = parseUrgentCallInfo(raw);
      return reported?.id === callId ? reported : undefined;
    } catch (err) {
      if (admitted() && (!owner || owner === this.activeOwner)) this.error = (err as Error).message || 'failed';
      return undefined;
    }
  }

  async markSeen(model: ClientModel, callId: string): Promise<void> {
    if (!callId) return;
    await this.reportCallState(model, callId, 'seen');
  }

  async ringIncoming(model: ClientModel, callId: string, prefetched?: UrgentCallInfo): Promise<boolean> {
    const scope = typeof model.scope === 'function' ? model.scope() : '';
    const generation = typeof model.connectionGeneration === 'function' ? model.connectionGeneration() : 0;
    const ringSeq = ++this.ringRequestSeq;
    this.pendingRingCallId = callId;
    this.pendingRingModel = model;
    let info = prefetched;
    if (!info) {
      try {
        info = await this.fetchUrgentCall(model, callId);
      } catch (_) {
        if (this.pendingRingCallId === callId && ringSeq === this.ringRequestSeq) {
          this.pendingRingCallId = '';
          this.pendingRingModel = undefined;
        }
        return false;
      }
    }
    const owns = typeof model.owns === 'function' ? model.owns(generation, scope) : true;
    if (ringSeq !== this.ringRequestSeq) return false;
    this.pendingRingCallId = '';
    this.pendingRingModel = undefined;
    if (!info || info.id !== callId || info.state !== 'ringing' || !owns) return false;

    const priorCallId = this.activeCall?.id || '';
    const priorActive = this.hasActiveCall();
    const priorNotEnding = this.endingEpoch !== this.callEpoch;
    const priorStaleOwner = this.activeOwner !== undefined &&
      typeof this.activeOwner.model.owns === 'function' &&
      !this.activeOwner.model.owns(this.activeOwner.generation, this.activeOwner.scope);
    const priorOwnerSwitched = (this.ownerModel !== undefined && this.ownerModel !== model) ||
      (this.ownerScope !== '' && scope !== '' && this.ownerScope !== scope) ||
      (this.callbackOwnerModel !== undefined && this.callbackOwnerModel !== model) ||
      (this.callbackOwnerScope !== '' && scope !== '' && this.callbackOwnerScope !== scope);
    this.ownerModel = model;
    if (scope || priorOwnerSwitched) this.ownerScope = scope;
    this.ownerGeneration = generation;
    this.error = '';
    const epoch = ++this.callEpoch;
    this.activeOwner = { model, generation, scope, id: info.id, epoch };
    this.speechSequence++;
    this.updateTypedInput('');
    this.answeringEpoch = -1;
    this.endingEpoch = -1;
    this.cancelRealtimeVoice(priorCallId);
    if (priorOwnerSwitched) {
      this.clearOwnerCallbacks();
    }
    this.clearTimers();
    this.stopDictation();
    nativeReadAloud.stop().catch(() => {});
    if (priorActive && priorNotEnding && priorCallId &&
      (priorCallId !== info.id || priorOwnerSwitched || priorStaleOwner)) {
      nativeVoipCall.reportCallStateChange(priorCallId, 'disconnected').catch(() => {});
    }
    this.activeCall = info;
    this.callMode = 'walkie_talkie';
    this.elapsedSeconds = 0;
    this.minimized = false;
    this.activeReviewId = isReviewUrgentCall(info) ? info.review : '';
    this.activeReviewCallId = isReviewUrgentCall(info) ? info.id : '';

    this.machine.startRinging(info);
    this.attachMatchingDecision(model, info.interaction_id);
    this.syncFromMachine();

    const callerTitle = isReviewUrgentCall(info)
      ? (info.title || tr('weekly_review_call_title'))
      : (info.title ? tr('urgent_call_ring_prefix').replace('{title}', info.title) : tr('urgent_call_default_caller'));
    const nativeResult = await nativeVoipCall.reportIncomingCall(this.abilityContext, info.id, callerTitle);
    if (epoch !== this.callEpoch || this.endingEpoch === epoch || !this.activeCall || this.activeCall.id !== info.id || this.phase !== 'ringing') {
      if (!this.activeCall || this.activeCall.id !== info.id) {
        nativeVoipCall.reportCallStateChange(info.id, 'disconnected').catch(() => {});
      }
      return false;
    }
    this.systemCallUiActive = nativeResult.systemCallUiShown;
    try { UrgentCallCenter.onUrgentCallLifecycle?.(true, callerTitle); } catch (_) {}
    // Always show the in-app overlay so emulator / non-CallUI devices and active app sessions can answer immediately.
    this.overlayVisible = true;

    const ringingId = info.id;
    this.ringTimer = setTimeout(() => {
      if (epoch === this.callEpoch && this.activeCall && this.activeCall.id === ringingId && this.phase === 'ringing') {
        void this.handleMissedTimeout(ringingId, epoch);
      }
    }, URGENT_CALL_RING_TIMEOUT_MS);
    return true;
  }

  private attachMatchingDecision(model: ClientModel, interactionId: string): void {
    if (!interactionId) {
      this.machine.attachCard(undefined);
      return;
    }
    let found: Decision | undefined = model.pendingDecisions.find((d: Decision) => d.id === interactionId);
    if (!found && model.decision && model.decision.id === interactionId) {
      found = model.decision;
    }
    this.machine.attachCard(extractCardInput(found));
  }

  private async handleMissedTimeout(callId: string, expectedEpoch: number): Promise<void> {
    if (expectedEpoch !== this.callEpoch || this.endingEpoch === expectedEpoch) return;
    this.endingEpoch = expectedEpoch;
    const owner = this.activeOwner;
    this.clearTimers();
    await nativeVoipCall.reportCallStateChange(callId, 'disconnected');
    if (owner) {
      await this.reportCallState(owner.model, callId, 'missed', undefined, undefined, undefined, owner);
    }
    if (expectedEpoch === this.callEpoch) {
      this.resetCallState();
    }
  }

  async answerCall(): Promise<void> {
    const info = this.activeCall;
    const owner = this.activeOwner;
    const epoch = this.callEpoch;
    if (!info || !owner || this.phase !== 'ringing' || this.answeringEpoch === epoch || !this.ownsCall(owner)) return;
    const model = owner.model;
    this.answeringEpoch = epoch;
    if (this.ringTimer !== -1) { clearTimeout(this.ringTimer); this.ringTimer = -1; }

    this.machine.answer(Date.now());
    this.syncFromMachine();
    this.overlayVisible = true;
    this.minimized = false;

    await nativeVoipCall.reportCallStateChange(info.id, 'active');
    if (epoch !== this.callEpoch || this.endingEpoch === epoch || !this.activeCall || this.activeCall.id !== info.id || !this.hasActiveCall()) {
      return;
    }
    const reported = await this.reportCallState(model, info.id, 'answered', undefined, undefined, undefined, owner);
    if (epoch !== this.callEpoch || this.endingEpoch === epoch || !this.activeCall || this.activeCall.id !== info.id || !this.hasActiveCall()) {
      return;
    }
    if (!this.ownsCall(owner) || reported?.state !== 'answered') {
      await nativeVoipCall.reportCallStateChange(info.id, 'disconnected');
      if (epoch === this.callEpoch) {
        this.resetCallState();
      }
      return;
    }

    this.elapsedSeconds = 0;
    this.elapsedTimer = setInterval(() => {
      if (epoch === this.callEpoch && this.machine.answeredAtMs > 0 && this.phase !== 'ended') {
        this.elapsedSeconds = Math.max(0, Math.floor((Date.now() - this.machine.answeredAtMs) / 1000));
      }
    }, 1000);

    if (info.max_seconds > 0) {
      this.maxDurationTimer = setTimeout(() => {
        if (epoch === this.callEpoch && this.activeCall && this.activeCall.id === info.id && this.hasActiveCall()) {
          this.speakPersonaLine(tr('urgent_call_time_up'));
          void this.hangUp();
        }
      }, info.max_seconds * 1000);
    }

    const ownsCallbacks = (this.callbackOwnerModel === undefined || this.callbackOwnerModel === model) &&
      (!this.callbackOwnerScope || !owner.scope || this.callbackOwnerScope === owner.scope);
    if (isReviewUrgentCall(info) && info.review) {
      this.activeReviewId = info.review;
      this.activeReviewCallId = info.id;
      this.overlayVisible = false;
      this.minimized = true;
      if (ownsCallbacks) this.onOpenReviewCall?.(info.review, info.id);
      return;
    }

    const startRealtime = ownsCallbacks ? this.onStartOutboundRealtime : undefined;
    if (info.machine_id && info.conversation_id && startRealtime) {
      this.machine.setThreeTierPolicy(!!info.context_packet);
      const callId = info.id;
      const rtSeq = ++this.realtimeVoiceSeq;
      const remoteEnd = ownsCallbacks ? this.onRemoteEndVoiceCall : undefined;
      const mode = await launchOutboundCall({
        callId: callId,
        machineId: info.machine_id,
        conversationId: info.conversation_id,
        contextPacket: info.context_packet,
        timeoutMs: info.context_packet?.fallback_after_ms ?? DEFAULT_REALTIME_FALLBACK_MS,
        requestRealtime: (mid: string, sid: string, outbound: OutboundVoiceStartRequest): void => {
          if (rtSeq !== this.realtimeVoiceSeq || !this.ownsCall(owner)) {
            outbound.abortHandle.abort();
            outbound.onOutcome('fallback');
            return;
          }
          this.activeRealtimeAbort = outbound.abortHandle;
          this.activeRealtimeCallId = callId;
          this.activeRealtimeEnd = remoteEnd;
          startRealtime(mid, sid, outbound, (seconds: number, transcript: string): void => {
            if (rtSeq === this.realtimeVoiceSeq && this.ownsCall(owner)) {
              this.activeRealtimeAbort = undefined;
              this.activeRealtimeCallId = '';
              this.activeRealtimeEnd = undefined;
              this.endingEpoch = owner.epoch;
              nativeVoipCall.reportCallStateChange(callId, 'disconnected').catch(() => {});
              void this.reportCallState(model, callId, 'ended', seconds, '', transcript, owner);
              this.resetCallState();
            }
          });
        }
      });
      if (rtSeq !== this.realtimeVoiceSeq || epoch !== this.callEpoch || this.endingEpoch === epoch ||
        !this.activeCall || this.activeCall.id !== callId || !this.hasActiveCall()) {
        return;
      }
      this.callMode = mode;
      if (mode === 'realtime') {
        this.overlayVisible = false;
        this.minimized = true;
        return;
      }
      this.activeRealtimeAbort = undefined;
      this.activeRealtimeCallId = '';
      this.activeRealtimeEnd = undefined;
    }

    const intro = info.context_packet?.opening_line || this.buildIntroduction(info, this.machine.card);
    this.speakPersonaLine(intro);
  }

  async declineCall(): Promise<void> {
    const info = this.activeCall;
    const owner = this.activeOwner;
    const epoch = this.callEpoch;
    if (!info || this.endingEpoch === epoch) return;
    this.endingEpoch = epoch;
    this.cancelRealtimeVoice(info.id);
    this.clearTimers();
    this.stopDictation();
    await nativeVoipCall.reportCallStateChange(info.id, 'disconnected');
    if (owner) {
      await this.reportCallState(owner.model, info.id, 'declined', undefined, undefined, undefined, owner);
    }
    if (epoch === this.callEpoch) {
      this.resetCallState();
    }
  }

  setMuted(muted: boolean): void {
    this.machine.setMuted(muted);
    if (muted) this.stopDictation();
    this.syncFromMachine();
    if (this.activeCall) {
      nativeVoipCall.reportAudioEvent(this.activeCall.id, muted, this.speakerOn).catch(() => {});
    }
  }

  setHeld(held: boolean): void {
    this.machine.setHeld(held);
    if (held) {
      this.stopDictation();
      nativeReadAloud.stop().catch(() => {});
    }
    this.syncFromMachine();
    if (this.activeCall) {
      nativeVoipCall.reportCallStateChange(this.activeCall.id, held ? 'holding' : 'active').catch(() => {});
    }
  }

  setSpeaker(speakerOn: boolean): void {
    this.speakerOn = speakerOn;
    if (this.activeCall) {
      nativeVoipCall.reportAudioEvent(this.activeCall.id, this.muted, speakerOn).catch(() => {});
    }
  }

  private ownsCall(owner: CallOwner): boolean {
    return this.activeOwner === owner && this.ownerModel === owner.model && this.callEpoch === owner.epoch &&
      this.endingEpoch !== owner.epoch && this.activeCall?.id === owner.id &&
      owner.model.owns(owner.generation, owner.scope);
  }

  canSubmitTurn(): boolean {
    return this.phase !== 'connecting' && this.turnState !== 'submitting' && this.turnState !== 'unknown' && !!this.activeOwner &&
      this.ownsCall(this.activeOwner) && this.machine.canSubmitTurn();
  }

  turnNotice(): string {
    if (this.turnState === 'submitting') return tr('urgent_call_turn_sending');
    if (this.turnState === 'held') return tr('urgent_call_turn_held');
    if (this.turnState === 'failed') return tr('urgent_call_turn_failed');
    if (this.turnState === 'settled') return tr('urgent_call_turn_settled');
    if (this.turnState === 'unknown') return tr('urgent_call_turn_unknown');
    return '';
  }

  updateTypedInput(text: string): void {
    this.typedInput = text;
    this.draftRevision++;
  }

  chooseOption(label: string): void {
    if (!this.canSubmitTurn()) return;
    this.stopDictation();
    const outcome = this.machine.offerDecision({ kind: 'option', value: label }, true);
    this.syncFromMachine();
    if (outcome.kind === 'confirm_needed') {
      this.speakPersonaLine(tr('urgent_call_confirm_prompt').replace('{choice}', outcome.prompt));
    }
  }

  decideApproval(allow: boolean): void {
    if (!this.canSubmitTurn()) return;
    this.stopDictation();
    const outcome = this.machine.offerDecision({ kind: allow ? 'allow' : 'deny', value: '' }, true);
    this.syncFromMachine();
    if (outcome.kind === 'confirm_needed') {
      this.speakPersonaLine(tr('urgent_call_confirm_prompt').replace('{choice}', outcome.prompt));
    }
  }

  async confirmPending(): Promise<void> {
    if (!this.canSubmitTurn()) return;
    this.stopDictation();
    const outcome = this.machine.handleReadBack('', true);
    this.syncFromMachine();
    await this.applyTurnOutcome(outcome);
  }

  cancelPending(): void {
    if (!this.canSubmitTurn()) return;
    this.stopDictation();
    const outcome = this.machine.handleReadBack('', false);
    this.syncFromMachine();
    if (outcome.kind === 'cancelled') {
      this.speakPersonaLine(tr('urgent_call_cancelled_prompt'));
    }
  }

  async submitSpokenOrTyped(text: string, typed: boolean = false): Promise<void> {
    const clean = (text || '').trim();
    if (!clean || !this.canSubmitTurn()) return;
    if (typed) this.stopDictation();
    const draft = typed ? this.draftRevision : -1;
    const outcome = this.machine.handleOwnerTurn(clean);
    this.syncFromMachine();
    if (draft === this.draftRevision && (outcome.kind === 'confirm_needed' || outcome.kind === 'cancelled')) {
      this.updateTypedInput('');
    }
    await this.applyTurnOutcome(outcome, draft);
  }

  private async applyTurnOutcome(outcome: UrgentCallTurnOutcome, draft: number = -1): Promise<void> {
    if (outcome.kind === 'confirm_needed') {
      this.speakPersonaLine(tr('urgent_call_confirm_prompt').replace('{choice}', outcome.prompt));
      return;
    }
    if (outcome.kind === 'cancelled') {
      this.speakPersonaLine(tr('urgent_call_cancelled_prompt'));
      return;
    }
    if (outcome.kind === 'resolved' || outcome.kind === 'forward_text') {
      await this.dispatchTurn(outcome, draft);
      return;
    }
    if (outcome.kind === 'screen_only') {
      this.speakPersonaLine(tr('urgent_call_screen_only_approval'));
      return;
    }
    if (outcome.kind === 'hang_up') {
      this.speakPersonaLine(tr('urgent_call_goodbye_prompt'));
      await this.hangUp();
    }
  }

  async submitCallFeedback(
    model: ClientModel,
    callId: string,
    verdict: CallFeedbackVerdict
  ): Promise<UrgentCallFeedbackResponse | undefined> {
    const cleanId = (callId || '').trim();
    if (!cleanId) return undefined;
    const seq = ++this.feedbackSeq;
    const generation = typeof model.connectionGeneration === 'function' ? model.connectionGeneration() : 0;
    const scope = typeof model.scope === 'function' ? model.scope() : '';
    try {
      const raw = await model.repo().call(
        urgentCallFeedbackPath(cleanId),
        'POST',
        buildUrgentCallFeedbackBody(verdict)
      );
      const owns = typeof model.owns === 'function' ? model.owns(generation, scope) : true;
      if (seq !== this.feedbackSeq || (this.ownerModel && this.ownerModel !== model) || !owns) return undefined;
      const parsed = parseUrgentCallFeedbackResponse(raw);
      if (parsed) {
        this.feedbackSubmitted = parsed.feedback;
        this.feedbackAutoTightened = !!parsed.auto_tightened;
      }
      return parsed;
    } catch (_) {
      return undefined;
    }
  }

  async undoAutoTighten(
    model: ClientModel,
    entryId: string = '',
    ruleId: string = ''
  ): Promise<UrgentCallSettingsAnswer | undefined> {
    try {
      const raw = await model.repo().call(
        URGENT_CALL_UNDO_TIGHTEN_PATH,
        'POST',
        buildUndoTightenBody(entryId, ruleId)
      );
      return parseUrgentCallSettingsAnswer(raw);
    } catch (_) {
      return undefined;
    }
  }

  private async dispatchTurn(turn: UrgentCallTurnOutcome, typedRevision: number): Promise<void> {
    const owner = this.activeOwner, info = this.activeCall;
    if (!owner || !info || !this.machine.awaitingTurn(turn)) return;
    const current = (): boolean => this.ownsCall(owner) && this.machine.awaitingTurn(turn);
    const decision = turn.kind === 'resolved';
    const before = this.draftRevision;
    let receipt: UrgentTurnReceipt = 'failed';
    try {
      const model = owner.model;
      if (current() && (model.connected || model.demo)) {
        const op = util.generateRandomUUID();
        if (decision && turn.resolution && turn.resolvedCardId === info.interaction_id &&
          this.activeCard?.id === turn.resolvedCardId) {
          const createdAt = this.activeCard?.createdAt;
          const headers: Record<string, string> | undefined = createdAt ? { 'X-Persona-Interaction-Created-At': createdAt } : undefined;
          const path = '/api/v1/interactions/' + encodeURIComponent(turn.resolvedCardId) + '/resolve';
          receipt = turnReceipt(await model.repo().call(path, 'POST', turn.resolution, op, current,
            false, undefined, false, undefined, headers), true);
        } else if (!decision && info.machine_id && info.conversation_id) {
          const path = '/api/v1/sessions/' + encodeURIComponent(info.machine_id) + '/' + encodeURIComponent(info.conversation_id) + '/messages';
          const body = Wire.payload(['text', 'client_msg_id'], [turn.forwardedText, op]);
          receipt = turnReceipt(await model.repo().call(path, 'POST', body, op, current), false);
        }
      }
    } catch (error) {
      receipt = turnFailure(error as Error);
    }
    // Only the same live call may publish a result or speak. A disconnected owner
    // cannot implicitly resubmit an operation whose receipt was lost.
    if (this.activeOwner !== owner || this.endingEpoch === owner.epoch) return;
    const publish = current();
    if (!this.machine.settleTurn(turn, publish ? receipt : 'unknown')) return;
    this.syncFromMachine();
    if (!publish) return;
    const accepted = receipt === 'delivered' || receipt === 'held';
    if (typedRevision === this.draftRevision && accepted) {
      this.updateTypedInput('');
    } else if (!accepted && before === this.draftRevision) {
      const recover = turn.replyText || turn.forwardedText;
      if (recover && (!this.typedInput || typedRevision === this.draftRevision && decision)) this.updateTypedInput(recover);
    }
    if (decision && receipt !== 'failed') {
      owner.model.refreshDecisions().catch(() => {
        if (this.ownsCall(owner)) this.error = 'failed';
      });
    }
    if (receipt === 'delivered') {
      this.speakPersonaLine(tr(decision ? 'urgent_call_done_prompt' : 'urgent_call_forwarded_prompt'));
    } else {
      this.speakPersonaLine(this.turnNotice());
    }
  }

  startListeningTurn(): void {
    const owner = this.activeOwner;
    if (!owner || !this.canSubmitTurn() || this.muted || this.held || this.listeningSpeech) return;
    const context = this.abilityContext;
    if (!context) {
      this.tapOnly = true;
      return;
    }
    this.stopDictation();
    const callId = this.activeCall?.id || 'urgent';
    const locale = this.ownerModel?.language === 'default' || !this.ownerModel?.language
      ? i18n.getSystemLanguage()
      : this.ownerModel.language;
    let run: NativeDictation | undefined = undefined;
    const current = (): boolean => !!run && this.dictation === run && this.ownsCall(owner);
    const listener: DictationListener = {
      listening: (): void => {
        if (!current()) return;
        this.listeningSpeech = true;
        this.tapOnly = false;
      },
      preview: (text: string): void => {
        if (!current()) return;
        this.speechPreview = text;
      },
      completed: (text: string, reviewOnly?: boolean): void => {
        if (!current()) return;
        this.listeningSpeech = false;
        this.speechPreview = '';
        this.dictation = undefined;
        if (reviewOnly) {
          const clean = (text || '').trim();
          if (clean && !this.typedInput.trim()) this.updateTypedInput(clean);
          return;
        }
        void this.submitSpokenOrTyped(text);
      },
      failed: (_key: string): void => {
        if (!current()) return;
        this.listeningSpeech = false;
        this.speechPreview = '';
        this.dictation = undefined;
        this.tapOnly = true;
      },
      cancelled: (): void => {
        if (!current()) return;
        this.listeningSpeech = false;
        this.speechPreview = '';
        this.dictation = undefined;
      }
    };
    run = new NativeDictation(listener, 'urgent:' + callId);
    this.dictation = run;
    this.listeningSpeech = true;
    run.start(context, locale).catch(() => {
      if (!current()) return;
      this.listeningSpeech = false;
      this.speechPreview = '';
      this.dictation = undefined;
      this.tapOnly = true;
    });
  }

  stopListeningTurn(): void {
    if (!this.dictation) {
      this.listeningSpeech = false;
      return;
    }
    this.dictation.finish();
  }

  private speakPersonaLine(text: string): void {
    const clean = (text || '').trim();
    const owner = this.activeOwner;
    if (!clean || !owner || !this.ownsCall(owner) || this.phase === 'ringing') return;
    const seq = ++this.speechSequence;
    this.machine.beginSpeaking(clean);
    this.syncFromMachine();
    const finish = (): void => {
      if (seq === this.speechSequence && this.ownsCall(owner) && this.phase !== 'ended') {
        this.machine.finishSpeaking();
        this.syncFromMachine();
      }
    };
    if (this.held) {
      finish();
      return;
    }
    const context = this.abilityContext;
    const locale = this.ownerModel?.language === 'default' ? undefined : this.ownerModel?.language;
    nativeReadAloud.speak(context, clean, tr('urgent_call_badge'), 'urgent-call-' + String(this.lines.length), locale)
      .then(() => { finish(); })
      .catch(() => { finish(); });
  }

  private buildIntroduction(info: UrgentCallInfo, card: UrgentCallCardInput | undefined): string {
    const parts: string[] = [];
    parts.push(tr('urgent_call_intro_title').replace('{title}', info.title || tr('urgent_call_default_caller')));
    const detail = info.happening || info.body;
    if (detail) parts.push(detail);
    if (card) {
      if (card.kind === 'question' && card.question) {
        parts.push(card.question);
      } else if (card.kind === 'permission' || card.kind === 'plan') {
        if (card.summary) parts.push(card.summary);
        parts.push(tr('urgent_call_intro_approve_hint'));
      }
    } else {
      parts.push(tr('urgent_call_intro_open_prompt'));
    }
    return parts.join(' ');
  }

  async hangUp(): Promise<void> {
    const info = this.activeCall;
    const owner = this.activeOwner;
    const epoch = this.callEpoch;
    if (!info) {
      this.resetCallState();
      return;
    }
    if (this.endingEpoch === epoch) return;
    this.endingEpoch = epoch;
    // Freeze the old report before the first await: the shared machine may next own a different call.
    const report = this.phase === 'ringing' ? undefined : this.machine.end(Date.now(), tr('voice_you'));
    this.cancelRealtimeVoice(info.id);
    this.clearTimers();
    this.stopDictation();
    nativeReadAloud.stop().catch(() => {});
    await nativeVoipCall.reportCallStateChange(info.id, 'disconnected');

    if (owner) {
      if (report) {
        await this.reportCallState(owner.model, info.id, 'ended', Wire.number(report, 'seconds'),
          Wire.text(report, 'outcome'), Wire.text(report, 'transcript'), owner);
      } else {
        await this.reportCallState(owner.model, info.id, 'declined', undefined, undefined, undefined, owner);
      }
    }
    if (epoch === this.callEpoch) {
      this.resetCallState();
    }
  }

  private resetCallState(): void {
    const wasActive = !!this.activeCall;
    const priorCallId = this.activeCall?.id || '';
    this.callEpoch++;
    this.answeringEpoch = -1;
    this.endingEpoch = -1;
    this.cancelRealtimeVoice(priorCallId);
    this.clearTimers();
    this.stopDictation();
    this.activeCall = undefined;
    this.activeOwner = undefined;
    this.turnState = 'ready';
    this.updateTypedInput('');
    this.phase = 'idle';
    this.callMode = 'walkie_talkie';
    this.overlayVisible = false;
    this.minimized = false;
    this.lines = [];
    this.pendingDecision = undefined;
    this.activeCard = undefined;
    this.muted = false;
    this.held = false;
    this.elapsedSeconds = 0;
    this.systemCallUiActive = false;
    this.activeReviewId = '';
    this.activeReviewCallId = '';
    if (wasActive) {
      try { UrgentCallCenter.onUrgentCallLifecycle?.(false); } catch (_) {}
    }
  }
}

export const urgentCallCenter: UrgentCallCenter = new UrgentCallCenter();
