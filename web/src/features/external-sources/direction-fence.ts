// Pure fencing state for the direction detail summary: the scoped-tree (credential owner, manager, generation, seq)
// fence and the candidate visit / in-flight / terminal / revalidation state machine. Kept free of React and DOM so the
// bounded seeded model test can drive the exact transitions the detail view uses.
import type { Todo } from "../../lib/todos";

export interface ScopedTreeHandle {
  readonly owner: string;
  readonly manager: string;
  readonly explicit: boolean;
  readonly generation: number;
  readonly seq: number;
  readonly scopeKey: string;
}

export interface ScopedTreeEnv {
  readonly owner: string;
  readonly defaultManager: string;
  readonly aborted: boolean;
}

/**
 * Fences GET /api/v1/assistant/directions/tree responses by (credential owner, manager, generation, seq).
 * Any credential/default-manager invalidation bumps the generation and clears applied sequences; within one scope
 * only a response at least as new as the last applied sequence may settle.
 */
export class ScopedTreeFence {
  private generation = 0;
  private nextSeq = 0;
  private appliedSeq = new Map<string, number>();

  invalidate(): void {
    this.generation += 1;
    this.appliedSeq.clear();
  }

  begin(owner: string, manager: string, explicit: boolean): ScopedTreeHandle {
    const seq = ++this.nextSeq;
    const generation = this.generation;
    return {
      owner,
      manager,
      explicit,
      generation,
      seq,
      scopeKey: JSON.stringify([owner, manager, generation]),
    };
  }

  isCurrent(handle: ScopedTreeHandle, env: ScopedTreeEnv): boolean {
    if (env.aborted) return false;
    if (handle.owner !== env.owner) return false;
    if (handle.generation !== this.generation) return false;
    if (!handle.explicit && env.defaultManager !== handle.manager) return false;
    const applied = this.appliedSeq.get(handle.scopeKey) ?? 0;
    return handle.seq >= applied;
  }

  accept(handle: ScopedTreeHandle, env: ScopedTreeEnv): boolean {
    if (!this.isCurrent(handle, env)) return false;
    this.appliedSeq.set(handle.scopeKey, handle.seq);
    return true;
  }
}

export type FetchedAskStatus = "loading" | "resolved" | "excluded" | "failed";

export interface FetchedAskState {
  key: string;
  status: FetchedAskStatus;
  todo: Todo | null;
}

export interface CandidateFenceState {
  budgetScopeKey: string;
  budgetTaskId: string | null;
  visitScopeKey: string;
  visitId: number;
  seenScopeKey: string;
  seenSig: string;
  latestStoreSig: string;
  fetchGeneration: number;
  inFlight: boolean;
  pendingRevalidate: boolean;
  settledScope: string | null;
  terminalScope: string | null;
  failedScope: string | null;
  revalidationScope: string;
  revalidationCount: number;
  fetchedAsk: FetchedAskState | null;
}

export type DirectionReadsChange = { id: string; manager?: string } | "detail" | "reset" | undefined;

export interface CandidateFetchRequest {
  readonly generation: number;
  readonly active: boolean;
  readonly fetchKey: string;
  readonly candidateScopeKey: string;
  readonly candidateId: string;
}

export interface TaskFetchResolution {
  readonly notFound?: boolean;
  readonly todo: Todo | null;
  readonly excluded: boolean;
  readonly hasOpenAsk: boolean;
}

/**
 * State machine for the direction summary's single needs-you candidate. Mirrors the detail view's visit budget,
 * in-flight generation, terminal/failed scopes, and coalesced revalidation transitions.
 */
export class CandidateFence {
  readonly state: CandidateFenceState = {
    budgetScopeKey: "",
    budgetTaskId: null,
    visitScopeKey: "",
    visitId: 0,
    seenScopeKey: "",
    seenSig: "",
    latestStoreSig: "",
    fetchGeneration: 0,
    inFlight: false,
    pendingRevalidate: false,
    settledScope: null,
    terminalScope: null,
    failedScope: null,
    revalidationScope: "",
    revalidationCount: 0,
    fetchedAsk: null,
  };

  /** Grants at most one initial task-detail fetch per scopeKey and returns the bounded candidate id, if any. */
  syncBudget(scopeKey: string, hasLoadedAskDecision: boolean, fallbackCandidateId: string | undefined): string | undefined {
    if (this.state.budgetScopeKey !== scopeKey) {
      this.state.budgetScopeKey = scopeKey;
      this.state.budgetTaskId = null;
    }
    if (!hasLoadedAskDecision && fallbackCandidateId && this.state.budgetTaskId === null) {
      this.state.budgetTaskId = fallbackCandidateId;
    }
    return !hasLoadedAskDecision && fallbackCandidateId && this.state.budgetTaskId === fallbackCandidateId
      ? fallbackCandidateId
      : undefined;
  }

  enterCandidateScope(candidateScopeKey: string): number {
    if (this.state.visitScopeKey !== candidateScopeKey) {
      this.state.visitScopeKey = candidateScopeKey;
      this.state.visitId += 1;
    }
    return this.state.visitId;
  }

  setLatestStoreSig(sig: string): void {
    this.state.latestStoreSig = sig;
  }

  revalidateCountFor(candidateScopeKey: string): number {
    return this.state.revalidationScope === candidateScopeKey ? this.state.revalidationCount : 0;
  }

  triggerRevalidation(scope: string, syncSig?: string): void {
    if (syncSig !== undefined) {
      this.state.seenScopeKey = scope;
      this.state.seenSig = syncSig;
    }
    if (this.state.revalidationScope === scope) {
      this.state.revalidationCount += 1;
    } else {
      this.state.revalidationScope = scope;
      this.state.revalidationCount = 1;
    }
  }

  /** Returns true when a genuine store round change started a revalidation. */
  observeStoreSig(candidateScopeKey: string, candidateStoreSig: string): boolean {
    if (!candidateScopeKey) {
      this.state.seenScopeKey = "";
      this.state.seenSig = "";
      return false;
    }
    if (this.state.seenScopeKey !== candidateScopeKey) {
      this.state.seenScopeKey = candidateScopeKey;
      this.state.seenSig = candidateStoreSig;
      return false;
    }
    if (candidateStoreSig && this.state.seenSig && candidateStoreSig !== this.state.seenSig) {
      this.state.seenScopeKey = candidateScopeKey;
      this.state.seenSig = candidateStoreSig;
      this.state.terminalScope = null;
      this.state.failedScope = null;
      this.triggerRevalidation(candidateScopeKey);
      return true;
    }
    if (candidateStoreSig && !this.state.seenSig) {
      this.state.seenScopeKey = candidateScopeKey;
      this.state.seenSig = candidateStoreSig;
    }
    return false;
  }

  private scheduleCoalescedRevalidate(candidateScopeKey: string): boolean {
    if (this.state.terminalScope === candidateScopeKey) return false;
    if (this.state.inFlight) {
      this.state.pendingRevalidate = true;
      return false;
    }
    if (this.state.settledScope === candidateScopeKey) {
      this.triggerRevalidation(candidateScopeKey, this.state.latestStoreSig);
      return true;
    }
    return false;
  }

  /** Returns true when the event started a revalidation (and the view must re-render). */
  onReadsChanged(
    change: DirectionReadsChange,
    candidateScopeKey: string,
    candidateId: string,
    manager: string,
    isDefaultManager: boolean,
  ): boolean {
    if (change === "reset") {
      this.state.terminalScope = null;
      this.state.failedScope = null;
      this.triggerRevalidation(candidateScopeKey, this.state.latestStoreSig);
      return true;
    }
    if (typeof change === "object") {
      if (!change) return false;
      const managerMatches = change.manager ? change.manager === manager : isDefaultManager;
      if (change.id === candidateId && managerMatches) {
        this.state.terminalScope = null;
        this.state.failedScope = null;
        this.triggerRevalidation(candidateScopeKey, this.state.latestStoreSig);
        return true;
      }
      return false;
    }
    if (change === "detail") return this.scheduleCoalescedRevalidate(candidateScopeKey);
    return false;
  }

  /** Returns true when a matching directions frame started a revalidation. */
  onDirectionsFrame(matchesManager: boolean, candidateScopeKey: string): boolean {
    if (!matchesManager) return false;
    if (this.state.failedScope === candidateScopeKey || this.state.settledScope === candidateScopeKey) {
      return this.scheduleCoalescedRevalidate(candidateScopeKey);
    }
    return false;
  }

  /** Returns true when a hello after a transient failure started a recovery revalidation. */
  onHello(candidateScopeKey: string): boolean {
    if (this.state.failedScope !== candidateScopeKey) return false;
    this.state.failedScope = null;
    return this.scheduleCoalescedRevalidate(candidateScopeKey);
  }

  beginFetch(fetchKey: string, candidateScopeKey: string, candidateId: string): CandidateFetchRequest {
    this.state.fetchGeneration += 1;
    this.state.pendingRevalidate = false;
    if (!fetchKey || !candidateId) {
      this.state.inFlight = false;
      this.state.settledScope = null;
      this.state.terminalScope = null;
      this.state.failedScope = null;
      this.state.fetchedAsk = null;
      return { generation: this.state.fetchGeneration, active: false, fetchKey, candidateScopeKey, candidateId };
    }
    this.state.inFlight = true;
    this.state.fetchedAsk = { key: fetchKey, status: "loading", todo: null };
    return { generation: this.state.fetchGeneration, active: true, fetchKey, candidateScopeKey, candidateId };
  }

  cancelFetch(): void {
    this.state.fetchGeneration += 1;
    this.state.inFlight = false;
    this.state.pendingRevalidate = false;
  }

  isFetchResponseCurrent(request: CandidateFetchRequest, aborted: boolean, owner: string, currentOwner: string): boolean {
    return !aborted && request.generation === this.state.fetchGeneration && owner === currentOwner;
  }

  /** Returns true when a pending coalesced revalidation started after this non-terminal success. */
  completeFetchSuccess(request: CandidateFetchRequest, resolution: TaskFetchResolution): boolean {
    this.state.inFlight = false;
    this.state.settledScope = request.candidateScopeKey;
    this.state.failedScope = null;
    if (resolution.notFound) {
      this.state.terminalScope = request.candidateScopeKey;
      this.state.fetchedAsk = { key: request.fetchKey, status: "excluded", todo: null };
    } else if (resolution.todo) {
      if (resolution.excluded) {
        this.state.terminalScope = request.candidateScopeKey;
        this.state.fetchedAsk = { key: request.fetchKey, status: "excluded", todo: null };
      } else {
        if (!resolution.hasOpenAsk) this.state.terminalScope = request.candidateScopeKey;
        this.state.fetchedAsk = { key: request.fetchKey, status: "resolved", todo: resolution.todo };
      }
    } else {
      this.state.terminalScope = request.candidateScopeKey;
      this.state.fetchedAsk = { key: request.fetchKey, status: "resolved", todo: null };
    }
    if (this.state.pendingRevalidate && this.state.terminalScope !== request.candidateScopeKey) {
      this.state.pendingRevalidate = false;
      this.triggerRevalidation(request.candidateScopeKey, this.state.latestStoreSig);
      return true;
    }
    return false;
  }

  /** Returns true when a pending coalesced revalidation started after this transient failure. */
  completeFetchFailure(request: CandidateFetchRequest): boolean {
    this.state.inFlight = false;
    this.state.settledScope = request.candidateScopeKey;
    this.state.failedScope = request.candidateScopeKey;
    this.state.fetchedAsk = { key: request.fetchKey, status: "failed", todo: null };
    if (this.state.pendingRevalidate) {
      this.state.pendingRevalidate = false;
      this.triggerRevalidation(request.candidateScopeKey, this.state.latestStoreSig);
      return true;
    }
    return false;
  }

  currentFetchedAsk(fetchKey: string): FetchedAskState | null {
    return fetchKey && this.state.fetchedAsk?.key === fetchKey ? this.state.fetchedAsk : null;
  }
}
