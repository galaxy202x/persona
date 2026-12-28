import type { ActiveHubRecording } from '../core/SupervisionFleet';
import {
  extractRecordingIdFromRelatedKey,
  isRecordingStopUnsupported,
  parseActiveRecordingsNow,
  parseRecordingStopState
} from '../core/SupervisionFleet';
import { HttpFailure } from '../platform/HubTransport';
import type { ClientModel } from './ClientModel';
import { Wire } from './Wire';

const ACTIVE_RECORDINGS_POLL_MS = 30000;
const STOPPING_RECHECK_MS = 3000;

@ObservedV2
export class ActiveRecordingsStore {
  @Trace recordings: ActiveHubRecording[] = [];
  @Trace stoppingIds: string[] = [];
  @Trace lastError: string = '';
  @Trace lastFailureStatus: number = 0;
  @Trace lastFailureCode: string = '';

  private boundModel: ClientModel | undefined = undefined;
  private boundScope: string = '';
  private boundHub: string = '';
  private boundGeneration: number = -1;
  private boundDemo: boolean = false;
  private boundConnected: boolean = false;
  private scopeEpoch: number = 0;
  private stopEpoch: number = 0;
  private readSeq: number = 0;
  private inFlight: boolean = false;
  private inFlightTask: Promise<void> | undefined = undefined;
  private pendingReload: boolean = false;
  private pollTimer: number = -1;
  private recheckTimer: number = -1;
  private foreground: boolean = true;
  private activeViewCount: number = 0;
  private recordingsUnsupported: boolean = false;
  private recoveryEpoch: number = 0;
  private lastLiveProbeById: Map<string, number> = new Map<string, number>();
  private stopObservingEvents: (() => void) | undefined = undefined;

  configure(model: ClientModel): void {
    const scope = model.scope();
    const hub = model.profile.id;
    const generation = model.connectionGeneration();
    const demo = model.demo;
    const connected = model.connected;

    if (!hub) {
      this.reset(model);
      return;
    }

    const identityChanged =
      model !== this.boundModel ||
      scope !== this.boundScope ||
      hub !== this.boundHub ||
      generation !== this.boundGeneration ||
      demo !== this.boundDemo;

    if (identityChanged) {
      this.detachObserver();
      this.clearTimers();
      this.scopeEpoch++;
      this.stopEpoch++;
      this.readSeq++;
      this.boundModel = model;
      this.boundScope = scope;
      this.boundHub = hub;
      this.boundGeneration = generation;
      this.boundDemo = demo;
      this.boundConnected = connected;
      this.inFlight = false;
      this.inFlightTask = undefined;
      this.pendingReload = false;
      this.recordingsUnsupported = false;
      this.recoveryEpoch = 0;
      this.lastLiveProbeById.clear();
      this.recordings = [];
      this.stoppingIds = [];
      this.lastError = '';
      this.lastFailureStatus = 0;
      this.lastFailureCode = '';
      this.stopObservingEvents = model.observeEvents((payload: string, type: string) => {
        this.handleEvent(model, payload, type);
      });
      if (connected || demo) {
        void this.refresh(model);
      }
      this.syncPollTimer();
      return;
    }

    if (connected !== this.boundConnected) {
      this.boundConnected = connected;
      if (connected || demo) {
        this.recordingsUnsupported = false;
        this.recoveryEpoch++;
        void this.refresh(model);
      } else {
        this.stopEpoch++;
        this.stoppingIds = [];
        if (this.recheckTimer !== -1) {
          clearTimeout(this.recheckTimer);
          this.recheckTimer = -1;
        }
      }
      this.syncPollTimer();
    }
  }

  dispose(): void {
    this.activeViewCount = 0;
    this.reset(undefined);
  }

  setForeground(foreground: boolean): void {
    if (this.foreground === foreground) return;
    this.foreground = foreground;
    const model = this.boundModel;
    if (foreground && model && model.profile.id && (model.connected || model.demo) && !this.recordingsUnsupported) {
      void this.refresh(model);
    }
    this.syncPollTimer();
  }

  enterRecordingView(): () => void {
    this.activeViewCount++;
    const model = this.boundModel;
    if (this.foreground && model && model.profile.id && (model.connected || model.demo) && !this.recordingsUnsupported) {
      void this.refresh(model);
    }
    this.syncPollTimer();
    let released = false;
    return (): void => {
      if (released) return;
      released = true;
      if (this.activeViewCount > 0) this.activeViewCount--;
      this.syncPollTimer();
    };
  }

  isPollingActive(): boolean {
    return this.pollTimer !== -1;
  }

  otherThan(localRecordingId: string): ActiveHubRecording[] {
    const clean = localRecordingId.trim().toLowerCase();
    if (!clean) return this.recordings;
    return this.recordings.filter((item: ActiveHubRecording) => item.id !== clean);
  }

  isStopping(id: string): boolean {
    return this.stoppingIds.includes(id.trim().toLowerCase());
  }

  private identityChanged(model: ClientModel): boolean {
    return (
      model !== this.boundModel ||
      model.scope() !== this.boundScope ||
      model.profile.id !== this.boundHub ||
      model.connectionGeneration() !== this.boundGeneration ||
      model.demo !== this.boundDemo
    );
  }

  private configureIfNeeded(model: ClientModel): void {
    if (this.identityChanged(model)) {
      this.configure(model);
    }
  }

  async refresh(model: ClientModel = this.boundModel!): Promise<void> {
    if (!model || !model.profile.id || (!model.connected && !model.demo)) return;
    if (this.identityChanged(model)) {
      this.configure(model);
      if (this.inFlightTask) {
        await this.inFlightTask;
      }
      return;
    }
    if (this.recordingsUnsupported) {
      return;
    }
    if (this.inFlightTask) {
      this.pendingReload = true;
      await this.inFlightTask;
      return;
    }
    const epoch = this.scopeEpoch;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    this.inFlight = true;
    const task = (async (): Promise<void> => {
      try {
        while (epoch === this.scopeEpoch && model.owns(generation, scope)) {
          this.pendingReload = false;
          const seq = ++this.readSeq;
          const attemptRecoveryEpoch = this.recoveryEpoch;
          try {
            const res = await model.repo().call(
              '/api/v1/recordings?now=1',
              'GET',
              {},
              '',
              () => model.owns(generation, scope) && epoch === this.scopeEpoch
            );
            if (epoch === this.scopeEpoch && seq === this.readSeq && model.owns(generation, scope)) {
              const next = parseActiveRecordingsNow(res);
              this.recordings = next;
              const activeSet = new Set<string>(next.map((item: ActiveHubRecording) => item.id));
              for (const id of activeSet) {
                this.lastLiveProbeById.delete(id);
              }
              this.lastLiveProbeById.delete('__live__');
              this.stoppingIds = this.stoppingIds.filter((id: string) => activeSet.has(id));
              this.syncPollTimer();
            }
          } catch (err) {
            // Hubs with the recording module disabled or older hubs without /api/v1/recordings return 404/405;
            // stop the 30s background polling storm on this connection unless a newer recovery event arrived while
            // this GET was in flight.
            if (
              epoch === this.scopeEpoch &&
              model.owns(generation, scope) &&
              attemptRecoveryEpoch === this.recoveryEpoch &&
              err instanceof HttpFailure &&
              (err.status === 404 || err.status === 405)
            ) {
              this.recordingsUnsupported = true;
              this.recordings = [];
              this.stoppingIds = [];
              if (this.pollTimer !== -1) {
                clearInterval(this.pollTimer);
                this.pollTimer = -1;
              }
              break;
            }
          }
          if (!this.pendingReload || epoch !== this.scopeEpoch) break;
        }
      } finally {
        if (epoch === this.scopeEpoch) {
          this.inFlight = false;
          this.inFlightTask = undefined;
          this.pendingReload = false;
        }
      }
    })();
    this.inFlightTask = task;
    await task;
  }

  async stopRecording(
    model: ClientModel,
    recordingId: string,
    managerOverride: string = ''
  ): Promise<'stopping' | 'ended' | ''> {
    const id = recordingId.trim().toLowerCase();
    if (!id || !model || !model.profile.id || (!model.connected && !model.demo)) return '';
    this.configureIfNeeded(model);
    if (this.isStopping(id)) return 'stopping';

    const epoch = this.scopeEpoch;
    const stopEpoch = this.stopEpoch;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const cleanManager = (managerOverride || '').trim();
    const extraHeaders: Record<string, string> | undefined = cleanManager
      ? { 'X-Persona-Manager': cleanManager }
      : undefined;
    this.lastError = '';
    this.lastFailureStatus = 0;
    this.lastFailureCode = '';
    this.stoppingIds = this.stoppingIds.concat([id]);

    try {
      const path = '/api/v1/recordings/' + encodeURIComponent(id) + '/stop';
      const res = await model.repo().call(
        path,
        'POST',
        {},
        '',
        () => model.owns(generation, scope) && epoch === this.scopeEpoch && stopEpoch === this.stopEpoch,
        false,
        undefined,
        false,
        undefined,
        extraHeaders
      );
      if (epoch !== this.scopeEpoch || stopEpoch !== this.stopEpoch) return '';
      if (!model.owns(generation, scope) || (!model.connected && !model.demo)) {
        this.stoppingIds = this.stoppingIds.filter((item: string) => item !== id);
        return '';
      }
      const state = parseRecordingStopState(res);
      if (state === 'ended') {
        this.readSeq++;
        this.recordings = this.recordings.filter((item: ActiveHubRecording) => item.id !== id);
        this.stoppingIds = this.stoppingIds.filter((item: string) => item !== id);
        this.syncPollTimer();
        void this.refresh(model);
      } else {
        this.syncPollTimer();
        this.scheduleRecheck(model, STOPPING_RECHECK_MS);
      }
      return state;
    } catch (err) {
      if (epoch === this.scopeEpoch && stopEpoch === this.stopEpoch) {
        this.stoppingIds = this.stoppingIds.filter((item: string) => item !== id);
        if (model.owns(generation, scope) && (model.connected || model.demo)) {
          if (err instanceof HttpFailure) {
            this.lastFailureStatus = err.status;
            this.lastFailureCode = err.code;
            this.lastError = isRecordingStopUnsupported(err.status, err.code)
              ? 'supervision_meeting_stop_old_hub'
              : 'supervision_meeting_stop_failed';
          } else {
            this.lastFailureStatus = 0;
            this.lastFailureCode = '';
            this.lastError = 'supervision_meeting_stop_failed';
          }
          void this.refresh(model);
        }
      }
      return '';
    }
  }

  private resumeRecordingsSupport(model: ClientModel, clearThrottle: boolean = true): void {
    this.recordingsUnsupported = false;
    this.recoveryEpoch++;
    if (clearThrottle) {
      this.lastLiveProbeById.clear();
    }
    this.syncPollTimer();
    void this.refresh(model);
  }

  private allowLiveProbe(key: string): boolean {
    const now = Date.now();
    const prev = this.lastLiveProbeById.get(key);
    if (prev !== undefined && now - prev < ACTIVE_RECORDINGS_POLL_MS) {
      return false;
    }
    if (this.lastLiveProbeById.size >= 64) {
      this.lastLiveProbeById.clear();
    }
    this.lastLiveProbeById.set(key, now);
    return true;
  }

  private handleEvent(model: ClientModel, payload: string, type: string): void {
    if (model !== this.boundModel) return;
    if (type === 'hello') {
      const epoch = this.scopeEpoch;
      Promise.resolve().then(() => {
        if (epoch === this.scopeEpoch && model === this.boundModel && (model.connected || model.demo)) {
          this.resumeRecordingsSupport(model);
        }
      });
      return;
    }
    if (['recording', 'recordings', 'recording_stopped', 'meeting_stop'].includes(type)) {
      this.resumeRecordingsSupport(model);
      return;
    }
    if (type === 'meeting_live') {
      const data = Wire.parse(payload);
      const recId = Wire.text(data, 'recording_id').trim().toLowerCase();
      if (this.recordingsUnsupported) {
        if (this.allowLiveProbe(recId || '__live__')) {
          this.resumeRecordingsSupport(model, false);
        }
        return;
      }
      if (recId && !this.recordings.some((item: ActiveHubRecording) => item.id === recId)) {
        if (this.allowLiveProbe(recId)) {
          this.recoveryEpoch++;
          void this.refresh(model);
        }
      }
      return;
    }
    if (type === 'kb') {
      if (!this.recordingsUnsupported) {
        void this.refresh(model);
      }
      return;
    }
    if (type === 'notify' || type === 'assistant_notifications') {
      const data = Wire.parse(payload);
      const recordingId = Wire.text(data, 'recording_id').trim().toLowerCase() ||
        extractRecordingIdFromRelatedKey(Wire.text(data, 'related_key'));
      if (recordingId) {
        this.resumeRecordingsSupport(model);
      } else if (type === 'assistant_notifications' && !this.recordingsUnsupported) {
        void this.refresh(model);
      }
    }
  }

  private scheduleRecheck(model: ClientModel, delayMs: number): void {
    if (this.recheckTimer !== -1) clearTimeout(this.recheckTimer);
    const epoch = this.scopeEpoch;
    this.recheckTimer = setTimeout(() => {
      this.recheckTimer = -1;
      if (epoch === this.scopeEpoch && model === this.boundModel && (model.connected || model.demo)) {
        void this.refresh(model);
      }
    }, delayMs);
  }

  private shouldPoll(): boolean {
    const model = this.boundModel;
    if (!model || !model.profile.id || (!model.connected && !model.demo) || this.recordingsUnsupported) return false;
    if (!this.foreground) return false;
    return this.recordings.length > 0 || this.stoppingIds.length > 0 || this.activeViewCount > 0;
  }

  private syncPollTimer(): void {
    const needed = this.shouldPoll();
    if (!needed) {
      if (this.pollTimer !== -1) {
        clearInterval(this.pollTimer);
        this.pollTimer = -1;
      }
      return;
    }
    if (this.pollTimer !== -1) return;
    const epoch = this.scopeEpoch;
    this.pollTimer = setInterval(() => {
      if (epoch === this.scopeEpoch && this.shouldPoll() && this.boundModel) {
        void this.refresh(this.boundModel);
      }
    }, ACTIVE_RECORDINGS_POLL_MS);
  }

  private clearTimers(): void {
    if (this.pollTimer !== -1) {
      clearInterval(this.pollTimer);
      this.pollTimer = -1;
    }
    if (this.recheckTimer !== -1) {
      clearTimeout(this.recheckTimer);
      this.recheckTimer = -1;
    }
  }

  private detachObserver(): void {
    if (this.stopObservingEvents) {
      this.stopObservingEvents();
      this.stopObservingEvents = undefined;
    }
  }

  private reset(model?: ClientModel): void {
    this.detachObserver();
    this.clearTimers();
    this.scopeEpoch++;
    this.stopEpoch++;
    this.readSeq++;
    this.boundModel = model;
    this.boundScope = model ? model.scope() : '';
    this.boundHub = '';
    this.boundGeneration = model ? model.connectionGeneration() : -1;
    this.boundDemo = model ? model.demo : false;
    this.boundConnected = model ? model.connected : false;
    this.inFlight = false;
    this.inFlightTask = undefined;
    this.pendingReload = false;
    this.recordingsUnsupported = false;
    this.recoveryEpoch = 0;
    this.lastLiveProbeById.clear();
    this.recordings = [];
    this.stoppingIds = [];
    this.lastError = '';
    this.lastFailureStatus = 0;
    this.lastFailureCode = '';
  }
}

export const activeRecordingsStore: ActiveRecordingsStore = new ActiveRecordingsStore();
