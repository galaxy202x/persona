import { liveViewManager } from '@kit.LiveViewKit';
import { Wire } from '../models/Wire';

export class PartialLiveViewFailure extends Error {
  constructor() { super('live_view_update_failed'); }
}

/** LiveViewKit can resolve an IPC even when one of the native surfaces rejected it. */
export function requireLiveViewSuccess(result: liveViewManager.LiveViewResult): void {
  if (!result || result.resultCode !== 0) throw new PartialLiveViewFailure();
}

function missing(code: number): boolean {
  return code === 1003500009 || code === 1003500010;
}

type SurfaceWork = (current: () => boolean) => Promise<boolean>;

/**
 * One queue per native ID. A start that has already crossed the IPC boundary cannot
 * be cancelled. Its successor must observe the actual result before starting or
 * stopping that ID. Only the last unpublished projection is retained between stops.
 */
export class LiveViewSurface {
  private tail: Promise<void> = Promise.resolve();
  private revision: number = 0;
  private pending: SurfaceWork | undefined;
  private operating: boolean = false;
  private cleanupNeeded: boolean = false;
  private retryTimer: number = -1;
  private retryAttempt: number = 0;

  get outstanding(): boolean {
    return this.operating || this.pending !== undefined || this.cleanupNeeded;
  }

  get mayExist(): boolean { return this.cleanupNeeded; }

  private resetRetry(): void {
    if (this.retryTimer !== -1) clearTimeout(this.retryTimer);
    this.retryTimer = -1;
    this.retryAttempt = 0;
  }

  run(work: SurfaceWork): Promise<boolean> {
    this.resetRetry();
    const ticket = ++this.revision;
    this.pending = work;
    const current = (): boolean => ticket === this.revision;
    const execute = async (): Promise<boolean> => {
      const next = this.pending;
      if (!current() || !next) return false;
      this.pending = undefined;
      this.operating = true;
      try {
        return await next(current);
      } finally {
        this.operating = false;
      }
    };
    const result = this.tail.then(execute, execute);
    this.tail = result.then((): void => {}, (): void => {});
    return result;
  }

  private scheduleStopRetry(ticket: number, work: () => Promise<boolean>): void {
    if (ticket !== this.revision || this.retryAttempt >= 4) return;
    if (this.retryTimer !== -1) clearTimeout(this.retryTimer);
    const delay = 5000 * Math.pow(2, this.retryAttempt++);
    this.retryTimer = setTimeout((): void => {
      this.retryTimer = -1;
      if (ticket === this.revision) void this.stop(work);
    }, delay);
  }

  /** A stop is a barrier. A replacement start must run after it, even on a retry. */
  stop(work: () => Promise<boolean>): Promise<void> {
    const ticket = ++this.revision;
    this.pending = undefined;
    if (this.retryTimer !== -1) clearTimeout(this.retryTimer);
    this.retryTimer = -1;
    const execute = async (): Promise<void> => {
      if (await work()) {
        this.resetRetry();
        return;
      }
      this.scheduleStopRetry(ticket, work);
    };
    const result = this.tail.then(execute, execute);
    this.tail = result.then((): void => {}, (): void => {});
    return result;
  }

  /** Native IDs can expire outside the process. Admit one correction to the
   * operation, and classify a partial result by the call we actually made. */
  async publish(payload: liveViewManager.LiveView, active: boolean, current: () => boolean,
    canStart: () => boolean, stopPayload: () => liveViewManager.LiveView, expired: () => void,
    failClosedOnFailure: boolean = false): Promise<boolean> {
    let update = active;
    for (let attempt = 0; attempt < 2; attempt++) {
      if (!current()) return false;
      this.cleanupNeeded = true;
      try {
        if (update) requireLiveViewSuccess(await liveViewManager.updateLiveView(payload));
        else requireLiveViewSuccess(await liveViewManager.startLiveView(payload));
        return true;
      } catch (err) {
        const code = Wire.number(Wire.record(err as Object), 'code', 0);
        if (update && missing(code)) {
          this.cleanupNeeded = false;
          expired();
          if (attempt === 0 && canStart()) { update = false; continue; }
        } else if (!update && code === 1003500006 && attempt === 0) {
          update = true;
          continue;
        } else if (failClosedOnFailure || ((!active || !update) && err instanceof PartialLiveViewFailure)) {
          await this.removePartial(stopPayload, current);
          if (!this.cleanupNeeded) expired();
        }
        throw err as Error;
      }
    }
    return false;
  }

  async removePartial(payload: () => liveViewManager.LiveView, current: () => boolean): Promise<void> {
    const remove = async (): Promise<boolean> => {
      try {
        await this.remove(payload());
        return true;
      } catch (_) {
        return false;
      }
    };
    if (!await remove() && current()) this.scheduleStopRetry(this.revision, remove);
  }

  async remove(payload: liveViewManager.LiveView): Promise<void> {
    try {
      requireLiveViewSuccess(await liveViewManager.stopLiveView(payload));
    } catch (err) {
      if (!missing(Wire.number(Wire.record(err as Object), 'code', 0))) throw err as Error;
    }
    this.cleanupNeeded = false;
  }
}
