import type { BatchDeleteResult, TodoBatchTargetRef, TodoDetachedOwner } from './TodoWorkspace';

type DeleteDispatch = (owner: TodoDetachedOwner, refs: readonly TodoBatchTargetRef[],
  confirmed: Set<string>) => Promise<BatchDeleteResult>;
type DeleteRelease = (window: TodoDeleteWindow, confirmed: Set<string>) => void;

const DELETE_UNDO_WINDOW_MS: number = 5200;

/**
 * One deadline per confirmation. The toast offers Undo for 5 s. Leave 200 ms
 * for an already queued tap. Multiple mounted workspace views of the same owner
 * may observe the same live window across page teardown and reopen.
 */
export class TodoDeleteWindow {
  readonly count: number;
  readonly owner: TodoDetachedOwner;
  readonly heldKeys: readonly string[];
  private readonly deadlineMs: number;
  private timer: number = -1;
  private committing: boolean = false;
  private readonly refs: readonly TodoBatchTargetRef[];
  private readonly dispatch: DeleteDispatch;
  private readonly report: (result: BatchDeleteResult) => void;
  private readonly onSettle: (window: TodoDeleteWindow) => void;
  private readonly observers: Set<DeleteRelease> = new Set();
  private readonly expiryListeners: Set<() => void> = new Set();

  constructor(owner: TodoDetachedOwner, refs: readonly TodoBatchTargetRef[], heldKeys: readonly string[],
    dispatch: DeleteDispatch, report: (result: BatchDeleteResult) => void,
    onSettle: (window: TodoDeleteWindow) => void) {
    this.owner = owner;
    this.refs = refs;
    this.heldKeys = heldKeys;
    this.count = refs.length;
    this.dispatch = dispatch;
    this.report = report;
    this.onSettle = onSettle;
    this.deadlineMs = Date.now() + DELETE_UNDO_WINDOW_MS;
    this.timer = setTimeout(() => { void this.commit(); }, DELETE_UNDO_WINDOW_MS);
  }

  observe(listener: DeleteRelease): void {
    if (this.active()) this.observers.add(listener);
  }

  unobserve(listener: DeleteRelease): void {
    this.observers.delete(listener);
  }

  onExpire(listener: () => void): void {
    if (this.timer === -1) {
      listener();
      return;
    }
    this.expiryListeners.add(listener);
  }

  remainingMs(): number {
    return this.timer === -1 ? 0 : Math.max(0, this.deadlineMs - Date.now());
  }

  pending(): boolean { return this.timer !== -1; }

  active(): boolean { return this.timer !== -1 || this.committing; }

  undo(): boolean {
    if (this.timer === -1) return false;
    clearTimeout(this.timer);
    this.timer = -1;
    this.notifyExpired();
    this.settle(new Set<string>());
    return true;
  }

  private notifyExpired(): void {
    const listeners = Array.from(this.expiryListeners);
    this.expiryListeners.clear();
    for (const listener of listeners) listener();
  }

  private settle(confirmed: Set<string>): void {
    this.committing = false;
    this.onSettle(this);
    const listeners = Array.from(this.observers);
    this.observers.clear();
    for (const listener of listeners) listener(this, confirmed);
  }

  private async commit(): Promise<void> {
    if (this.timer === -1) return;
    this.timer = -1;
    this.committing = true;
    this.notifyExpired();
    const confirmed = new Set<string>();
    let result: BatchDeleteResult | undefined;
    try {
      result = await this.dispatch(this.owner, this.refs, confirmed);
    } finally {
      this.settle(confirmed);
    }
    if (result && !result.aborted && result.failed > 0) this.report(result);
  }
}
