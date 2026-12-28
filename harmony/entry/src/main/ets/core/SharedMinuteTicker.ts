/**
 * Ref-counted shared 60-second clock ticker for relative-time UI cards
 * (AssistantCards, AssistantBriefCard, etc.).
 *
 * Replaces N independent per-card `setInterval(..., 60000)` timers with a
 * single shared interval that starts on the first subscriber and stops
 * immediately when the last subscriber unsubscribes.
 */

export type MinuteTickListener = (nowMs: number) => void;

export interface MinuteTickerTimerApi {
  setInterval: (callback: () => void, ms: number) => number;
  clearInterval: (id: number) => void;
  now: () => number;
}

const defaultTimerApi: MinuteTickerTimerApi = {
  setInterval: (callback: () => void, ms: number): number => setInterval(callback, ms) as number,
  clearInterval: (id: number): void => { clearInterval(id); },
  now: (): number => Date.now()
};

export const DEFAULT_MINUTE_TICK_MS: number = 60000;

export class SharedMinuteTicker {
  private readonly intervalMs: number;
  private readonly api: MinuteTickerTimerApi;
  private readonly listeners: Set<MinuteTickListener> = new Set();
  private timer: number = -1;

  constructor(intervalMs: number = DEFAULT_MINUTE_TICK_MS, api: MinuteTickerTimerApi = defaultTimerApi) {
    this.intervalMs = intervalMs > 0 ? intervalMs : DEFAULT_MINUTE_TICK_MS;
    this.api = api;
  }

  get listenerCount(): number {
    return this.listeners.size;
  }

  get isRunning(): boolean {
    return this.timer !== -1;
  }

  subscribe(listener: MinuteTickListener): () => void {
    this.listeners.add(listener);
    if (this.timer === -1) {
      this.timer = this.api.setInterval((): void => {
        this.emitTick();
      }, this.intervalMs);
    }
    let active = true;
    return (): void => {
      if (!active) return;
      active = false;
      this.listeners.delete(listener);
      if (this.listeners.size === 0 && this.timer !== -1) {
        const id = this.timer;
        this.timer = -1;
        this.api.clearInterval(id);
      }
    };
  }

  private emitTick(): void {
    const nowMs = this.api.now();
    const snapshot = Array.from(this.listeners.values());
    for (let i = 0; i < snapshot.length; i++) {
      try {
        snapshot[i](nowMs);
      } catch (err) {
        console.warn('shared_minute_ticker:listener_failed', err instanceof Error ? err.name : 'error');
      }
    }
  }

  dispose(): void {
    this.listeners.clear();
    if (this.timer !== -1) {
      const id = this.timer;
      this.timer = -1;
      this.api.clearInterval(id);
    }
  }
}

export const sharedMinuteTicker: SharedMinuteTicker = new SharedMinuteTicker();
