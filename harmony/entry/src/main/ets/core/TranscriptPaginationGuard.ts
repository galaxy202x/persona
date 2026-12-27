import { AutoEarlierFillBudget, MAX_AUTO_EARLIER_FILLS } from './ConversationReading.ts';

export { MAX_AUTO_EARLIER_FILLS };
export const historyRetryMs: number = 3000;

// One dispatch can fetch items, the activity feed, or both. Only an item
// request can advance (or stall) the transcript cursor.
export interface EarlierPage {
  readonly before: number;
  readonly readItems: boolean;
}

export class TranscriptPaginationGuard {
  private readonly budget = new AutoEarlierFillBudget();
  private key: string = '';
  private pending?: EarlierPage;
  private stalledAt?: number;
  private stalledBefore?: number;
  private retryAfter: number = 0;

  reset(): void {
    this.pending = undefined;
    this.stalledAt = undefined;
    this.stalledBefore = undefined;
    this.retryAfter = 0;
    this.budget.reset();
  }

  // Viewport callbacks may check the cap repeatedly. Charge only on dispatch.
  allowAutoFill(): boolean { return this.budget.usedFills < MAX_AUTO_EARLIER_FILLS; }

  observeUserScroll(offset: number): void {
    if (Number.isFinite(offset) && offset < 0) this.budget.reset();
  }

  private isStalledCursor(before: number): boolean {
    if (Date.now() >= this.retryAfter) return false;
    return this.stalledAt === before || this.stalledBefore === before;
  }

  begin(key: string, before: number, manual: boolean = false, hasFeed: boolean = false): EarlierPage | undefined {
    if (key !== this.key) {
      this.reset();
      this.key = key;
    }
    if (this.pending) return undefined;
    if (manual) this.reset();
    const readItems = Number.isSafeInteger(before) && before > 0 && !this.isStalledCursor(before);
    if (!readItems && !hasFeed) return undefined;
    if (!manual && !this.budget.allowAutoFill()) return undefined;
    const page: EarlierPage = { before: before, readItems: readItems };
    this.pending = page;
    return page;
  }

  cancel(page: EarlierPage): void {
    if (this.pending === page) this.pending = undefined;
  }

  finish(page: EarlierPage, next: number, addedOlder: boolean, hasMore: boolean): boolean {
    if (this.pending !== page) return false;
    this.pending = undefined;
    if (!page.readItems) return true;
    const validNext = Number.isSafeInteger(next) && next > 0;
    const moved = validNext && next < page.before;
    const stalled = hasMore && (!moved || !addedOlder);
    if (stalled) {
      this.stalledBefore = page.before;
      this.stalledAt = validNext ? next : page.before;
      this.retryAfter = Date.now() + historyRetryMs;
    } else {
      this.stalledBefore = undefined;
      this.stalledAt = undefined;
      this.retryAfter = 0;
    }
    return !stalled;
  }
}
