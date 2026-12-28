// Bounded seeded model-based verification for the direction summary fencing state machine
// (REVIEW.md:56-61, docs/operations/dual-track-verification.md:122-128, web/REVIEW.md:66-91).
import { describe, expect, it } from "vitest";
import { isOneMinimalCounterexample, minimizeCounterexample, runMbt, runSequence, type MbtModel, type Prng } from "../../test/mbt-engine";
import type { Todo } from "../../lib/todos";
import {
  CandidateFence,
  ScopedTreeFence,
  type CandidateFenceState,
  type CandidateFetchRequest,
  type DirectionReadsChange,
  type FetchedAskStatus,
  type ScopedTreeEnv,
  type ScopedTreeHandle,
  type TaskFetchResolution,
} from "./direction-fence";

type Owner = "owner_a" | "owner_b";
type ManagerId = "assistant" | "mgr_a" | "mgr_b";
type DirectionId = "dir_a" | "dir_b";
type TaskOutcome = "ask" | "no_ask" | "excluded" | "not_found" | "empty" | "error";

const OWNERS: readonly Owner[] = ["owner_a", "owner_b"];
const MANAGERS: readonly ManagerId[] = ["assistant", "mgr_a", "mgr_b"];
const DIRECTIONS: readonly DirectionId[] = ["dir_a", "dir_b"];
const TASK_OUTCOMES: readonly TaskOutcome[] = ["ask", "ask", "ask", "ask", "no_ask", "excluded", "not_found", "empty", "error", "error"];

interface RouteState {
  owner: Owner;
  defaultManager: ManagerId;
  explicitManager: ManagerId | null;
  chosenManager: ManagerId | null;
  directionId: DirectionId;
}

function effectiveManager(route: RouteState): ManagerId {
  return route.explicitManager ?? route.chosenManager ?? route.defaultManager;
}

function scopeKeyFor(route: RouteState): string {
  return JSON.stringify([route.owner, effectiveManager(route), route.defaultManager, route.chosenManager ?? "", route.directionId]);
}

function sameRoute(a: RouteState, b: RouteState): boolean {
  return a.owner === b.owner
    && a.defaultManager === b.defaultManager
    && a.explicitManager === b.explicitManager
    && a.chosenManager === b.chosenManager
    && a.directionId === b.directionId;
}

interface TreeTask {
  id: string;
  title: string;
  state: "needs_you" | "working";
}

interface TreeDirectionData {
  id: DirectionId;
  name: string;
  running: boolean;
  counts: { working: number; needs_you: number; stuck: number; review: number };
  tasks: TreeTask[];
}

interface TreeData {
  directions: TreeDirectionData[];
}

interface StoreTodo {
  id: string;
  manager: ManagerId;
  directionId: DirectionId;
  phase: "needs_you" | "working";
  hasAsk: boolean;
  suppressed: boolean;
  sigVersion: number;
}

function storeKey(manager: ManagerId, id: string): string {
  return `${manager}:${id}`;
}

function todoSig(todo: StoreTodo | undefined): string {
  if (!todo) return "";
  return JSON.stringify([todo.sigVersion, todo.phase, todo.hasAsk ? "1" : "0", todo.suppressed ? "1" : "0"]);
}

function taskIdFor(directionId: DirectionId): string {
  return directionId === "dir_a" ? "task_a" : "task_b";
}

function defaultServerTasks(directionId: DirectionId): TreeTask[] {
  const id = taskIdFor(directionId);
  return [{ id, title: `Ask ${id}`, state: "needs_you" }];
}

function serverKey(manager: ManagerId, directionId: DirectionId): string {
  return `${manager}:${directionId}`;
}

function syntheticTodo(id: string, manager: ManagerId, directionId: DirectionId, hasAsk: boolean): Todo {
  return {
    id,
    title: id,
    manager,
    effective_direction_id: directionId,
    phase: hasAsk ? "needs_you" : "working",
    notes: "",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    done_at: null,
    quiet: false,
    agents: [],
    ask: hasAsk ? { outcome: "decide", verdict: "v", headline: "q", asked_at: "2026-01-01T00:00:00Z" } : null,
  } as unknown as Todo;
}

interface TreeRequestRecord {
  id: number;
  handle: ScopedTreeHandle;
  componentId: number | null;
  ownerAtStart: Owner;
  managerAtStart: ManagerId;
  scopeKeyAtStart: string;
  directionIdAtStart: DirectionId;
  aborted: boolean;
  active: boolean;
}

interface TaskRequestRecord {
  id: number;
  request: CandidateFetchRequest;
  fence: CandidateFence;
  componentId: number;
  ownerAtStart: Owner;
  managerAtStart: ManagerId;
  directionIdAtStart: DirectionId;
  aborted: boolean;
  active: boolean;
}

interface TreeState {
  scopeKey: string;
  status: "loading" | "ready" | "unavailable";
  tree: TreeData | null;
  manager: ManagerId;
}

interface ComponentInstance {
  id: number;
  fence: CandidateFence;
  spec: SpecLog;
  mounted: boolean;
  treeState: TreeState | null;
  pendingTreeReqId: number | null;
  pendingTaskReqId: number | null;
  lastTreeEffectKey: string | null;
  lastFetchEffectKey: string | null;
  candidateId: string | undefined;
  candidateScopeKey: string;
  fetchKey: string;
  visitId: number;
  revalidateCount: number;
  budgetTasks: Map<string, Set<string>>;
}

interface Coverage {
  steps: number;
  treeStaleDiscarded: number;
  treeReady: number;
  treeUnavailable: number;
  taskStaleIgnored: number;
  taskAsk: number;
  taskNoAsk: number;
  taskExcluded: number;
  taskNotFound: number;
  taskEmpty: number;
  taskError: number;
  taskTerminal: number;
  budgetDenied: number;
  revalidateFromReads: number;
  revalidateFromDirections: number;
  revalidateFromHello: number;
  revalidateFromStore: number;
  pendingRevalidateTriggered: number;
  terminalBlockedEvent: number;
  scopeSwitches: number;
  remounts: number;
  invalidations: number;
  managerSwitches: number;
  directionsFramesMatched: number;
  directionsFramesIgnored: number;
  helloEvents: number;
  readsEvents: number;
  detachedTreeReads: number;
  crossManagerSameId: number;
  newCandidateInserted: number;
  newCandidateBudgetDenied: number;
}

function emptyCoverage(): Coverage {
  return {
    steps: 0,
    treeStaleDiscarded: 0,
    treeReady: 0,
    treeUnavailable: 0,
    taskStaleIgnored: 0,
    taskAsk: 0,
    taskNoAsk: 0,
    taskExcluded: 0,
    taskNotFound: 0,
    taskEmpty: 0,
    taskError: 0,
    taskTerminal: 0,
    budgetDenied: 0,
    revalidateFromReads: 0,
    revalidateFromDirections: 0,
    revalidateFromHello: 0,
    revalidateFromStore: 0,
    pendingRevalidateTriggered: 0,
    terminalBlockedEvent: 0,
    scopeSwitches: 0,
    remounts: 0,
    invalidations: 0,
    managerSwitches: 0,
    directionsFramesMatched: 0,
    directionsFramesIgnored: 0,
    helloEvents: 0,
    readsEvents: 0,
    detachedTreeReads: 0,
    crossManagerSameId: 0,
    newCandidateInserted: 0,
    newCandidateBudgetDenied: 0,
  };
}

type Action =
  | { kind: "resolve_tree"; requestId: number; outcome: "ready" | "unavailable" }
  | { kind: "resolve_task"; requestId: number; outcome: TaskOutcome }
  | { kind: "start_detached_tree_read" }
  | { kind: "set_route"; route: RouteState }
  | { kind: "remount" }
  | { kind: "hub_directions"; manager?: ManagerId }
  | { kind: "hub_hello" }
  | { kind: "reads_changed"; change: DirectionReadsChange }
  | { kind: "store_change"; manager: ManagerId; directionId: DirectionId; taskId: string; variant: "add_ask" | "clear_ask" | "mark_working" | "mark_suppressed" | "restore" | "touch" }
  | { kind: "mutate_server_tree"; manager: ManagerId; directionId: DirectionId; variant: "insert_front" | "clear" | "restore" }
  | { kind: "refresh_tree" };

interface WorldState {
  route: RouteState;
  treeFence: ScopedTreeFence;
  treeSpec: TreeSpec;
  component: ComponentInstance;
  instances: Map<number, ComponentInstance>;
  nextId: number;
  treeRefreshTick: number;
  treeRequests: TreeRequestRecord[];
  taskRequests: TaskRequestRecord[];
  storeTodos: Map<string, StoreTodo>;
  serverTree: Map<string, TreeTask[]>;
  coverage: Coverage;
  mutantFence?: boolean;
}

interface Observed {
  violations: string[];
}

// ---------------------------------------------------------------------------------------------------------------
// Independent event-sourced reference specification. Expected decisions are derived by querying the append-only
// event log (per-scope candidate history, visit sequence, terminal/failed/settled records, revalidation triggers)
// rather than by mirroring the production state machine's methods.
// ---------------------------------------------------------------------------------------------------------------

interface TreeSpec {
  invalidations: number;
  begins: number;
  resolutions: Array<{ scopeKey: string; seq: number; accepted: boolean }>;
}

function treeSpecInvalidate(spec: TreeSpec): void {
  spec.invalidations += 1;
}

function treeSpecBegin(spec: TreeSpec, owner: string, manager: string, explicit: boolean): ScopedTreeHandle {
  const seq = spec.begins + 1;
  spec.begins = seq;
  return {
    owner,
    manager,
    explicit,
    generation: spec.invalidations,
    seq,
    scopeKey: JSON.stringify([owner, manager, spec.invalidations]),
  };
}

function treeSpecAppliedMax(spec: TreeSpec, scopeKey: string): number {
  let max = 0;
  for (const resolution of spec.resolutions) {
    if (resolution.accepted && resolution.scopeKey === scopeKey && resolution.seq > max) max = resolution.seq;
  }
  return max;
}

function treeSpecIsCurrent(spec: TreeSpec, handle: ScopedTreeHandle, env: ScopedTreeEnv): boolean {
  if (env.aborted) return false;
  if (handle.owner !== env.owner) return false;
  if (handle.generation !== spec.invalidations) return false;
  if (!handle.explicit && env.defaultManager !== handle.manager) return false;
  return handle.seq >= treeSpecAppliedMax(spec, handle.scopeKey);
}

function treeSpecAccept(spec: TreeSpec, handle: ScopedTreeHandle, env: ScopedTreeEnv): boolean {
  const accepted = treeSpecIsCurrent(spec, handle, env);
  spec.resolutions.push({ scopeKey: handle.scopeKey, seq: handle.seq, accepted });
  return accepted;
}

type SpecEvent =
  | { kind: "render"; scopeKey: string; hasLoadedAsk: boolean; fallbackId?: string; candidateScopeKey: string; candidateId?: string; storeSig: string }
  | { kind: "sig_observed"; candidateScopeKey: string; sig: string }
  | { kind: "seen_set"; candidateScopeKey: string; sig: string }
  | { kind: "fetch_begin"; generation: number; fetchKey: string; candidateScopeKey: string; candidateId: string; active: boolean }
  | { kind: "fetch_cancel"; generation: number }
  | { kind: "fetch_complete"; fetchKey: string; candidateScopeKey: string; failed: boolean; terminal: boolean; status: FetchedAskStatus; todoId: string | null; todoManager?: string; todoDirection?: string }
  | { kind: "clear"; candidateScopeKey: string; terminal: boolean; failed: boolean }
  | { kind: "revalidate"; candidateScopeKey: string }
  | { kind: "pending"; candidateScopeKey: string }
  | { kind: "pending_consumed"; candidateScopeKey: string };

type SpecLog = SpecEvent[];

interface RenderEvent {
  kind: "render";
  scopeKey: string;
  hasLoadedAsk: boolean;
  fallbackId?: string;
  candidateScopeKey: string;
  candidateId?: string;
  storeSig: string;
}

function specLastRender(spec: SpecLog): RenderEvent | undefined {
  for (let index = spec.length - 1; index >= 0; index -= 1) {
    const event = spec[index]!;
    if (event.kind === "render") return event;
  }
  return undefined;
}

function specLatestStoreSig(spec: SpecLog): string {
  return specLastRender(spec)?.storeSig ?? "";
}

function specFirstCandidateInScope(spec: SpecLog, scopeKey: string): string | undefined {
  const renders: RenderEvent[] = [];
  for (const event of spec) if (event.kind === "render") renders.push(event);
  let runStart = renders.length;
  while (runStart > 0 && renders[runStart - 1]!.scopeKey === scopeKey) runStart -= 1;
  for (let index = runStart; index < renders.length; index += 1) {
    const event = renders[index]!;
    if (!event.hasLoadedAsk && event.fallbackId) return event.fallbackId;
  }
  return undefined;
}

function expectedBoundedDecision(spec: SpecLog, scopeKey: string, hasLoadedAsk: boolean, fallbackId: string | undefined): string | undefined {
  if (hasLoadedAsk || !fallbackId) return undefined;
  const first = specFirstCandidateInScope(spec, scopeKey) ?? fallbackId;
  return first === fallbackId ? fallbackId : undefined;
}

function expectedBudgetTaskId(spec: SpecLog): string | null {
  const lastRender = specLastRender(spec);
  if (!lastRender) return null;
  return specFirstCandidateInScope(spec, lastRender.scopeKey) ?? null;
}

function deriveVisit(spec: SpecLog): { scopeKey: string; visitId: number } {
  let visitId = 0;
  let previous = "";
  let scopeKey = "";
  for (const event of spec) {
    if (event.kind !== "render") continue;
    if (event.candidateScopeKey !== previous) {
      visitId += 1;
      previous = event.candidateScopeKey;
    }
    scopeKey = event.candidateScopeKey;
  }
  return { scopeKey, visitId };
}

function deriveSeen(spec: SpecLog): { scopeKey: string; sig: string } {
  let seen = { scopeKey: "", sig: "" };
  for (const event of spec) {
    if (event.kind === "seen_set") {
      seen = { scopeKey: event.candidateScopeKey, sig: event.sig };
    } else if (event.kind === "sig_observed") {
      const { candidateScopeKey, sig } = event;
      if (!candidateScopeKey) seen = { scopeKey: "", sig: "" };
      else if (seen.scopeKey !== candidateScopeKey) seen = { scopeKey: candidateScopeKey, sig };
      else if (sig && seen.sig && sig !== seen.sig) seen = { scopeKey: candidateScopeKey, sig };
      else if (sig && !seen.sig) seen = { scopeKey: candidateScopeKey, sig };
    }
  }
  return seen;
}

function expectedObserveStoreSig(spec: SpecLog, candidateScopeKey: string, sig: string): boolean {
  if (!candidateScopeKey) return false;
  const before = deriveSeen(spec);
  return Boolean(sig && before.scopeKey === candidateScopeKey && before.sig && sig !== before.sig);
}

function deriveRevalidation(spec: SpecLog): { scopeKey: string; count: number } {
  const events = spec.filter((event): event is Extract<SpecEvent, { kind: "revalidate" }> => event.kind === "revalidate");
  if (events.length === 0) return { scopeKey: "", count: 0 };
  const scopeKey = events[events.length - 1]!.candidateScopeKey;
  let count = 0;
  for (let index = events.length - 1; index >= 0 && events[index]!.candidateScopeKey === scopeKey; index -= 1) count += 1;
  return { scopeKey, count };
}

function expectedRevalidateCount(spec: SpecLog, candidateScopeKey: string): number {
  const derived = deriveRevalidation(spec);
  return derived.scopeKey === candidateScopeKey ? derived.count : 0;
}

interface DerivedFetch {
  generation: number;
  inFlight: boolean;
  pendingRevalidate: boolean;
  settledScope: string | null;
  terminalScope: string | null;
  failedScope: string | null;
  fetchedAsk: { key: string; status: FetchedAskStatus; todoId: string | null; todoManager?: string; todoDirection?: string } | null;
}

function deriveFetch(spec: SpecLog): DerivedFetch {
  let generation = 0;
  let inFlight = false;
  let pending = false;
  let settledScope: string | null = null;
  let terminalScope: string | null = null;
  let failedScope: string | null = null;
  let fetchedAsk: DerivedFetch["fetchedAsk"] = null;
  for (const event of spec) {
    if (event.kind === "fetch_begin") {
      generation += 1;
      inFlight = event.active;
      pending = false;
      if (!event.active) {
        settledScope = null;
        terminalScope = null;
        failedScope = null;
        fetchedAsk = null;
      } else {
        fetchedAsk = { key: event.fetchKey, status: "loading", todoId: null };
      }
    } else if (event.kind === "fetch_cancel") {
      generation += 1;
      inFlight = false;
      pending = false;
    } else if (event.kind === "fetch_complete") {
      inFlight = false;
      settledScope = event.candidateScopeKey;
      if (event.failed) {
        failedScope = event.candidateScopeKey;
        fetchedAsk = { key: event.fetchKey, status: "failed", todoId: null };
      } else {
        failedScope = null;
        if (event.terminal) terminalScope = event.candidateScopeKey;
        fetchedAsk = {
          key: event.fetchKey,
          status: event.status,
          todoId: event.todoId,
          ...(event.todoManager ? { todoManager: event.todoManager } : {}),
          ...(event.todoDirection ? { todoDirection: event.todoDirection } : {}),
        };
      }
    } else if (event.kind === "clear") {
      if (event.terminal) terminalScope = null;
      if (event.failed) failedScope = null;
    } else if (event.kind === "pending") {
      pending = true;
    } else if (event.kind === "pending_consumed") {
      pending = false;
    }
  }
  return { generation, inFlight, pendingRevalidate: pending, settledScope, terminalScope, failedScope, fetchedAsk };
}

interface ExpectedAction {
  result: boolean;
  events: SpecEvent[];
}

function seenSetLatest(spec: SpecLog, candidateScopeKey: string): SpecEvent {
  return { kind: "seen_set", candidateScopeKey, sig: specLatestStoreSig(spec) };
}

function expectedScheduleCoalesced(spec: SpecLog, candidateScopeKey: string): ExpectedAction {
  const fetch = deriveFetch(spec);
  if (fetch.terminalScope === candidateScopeKey) return { result: false, events: [] };
  if (fetch.inFlight) return { result: false, events: [{ kind: "pending", candidateScopeKey }] };
  if (fetch.settledScope === candidateScopeKey) {
    return {
      result: true,
      events: [seenSetLatest(spec, candidateScopeKey), { kind: "revalidate", candidateScopeKey }],
    };
  }
  return { result: false, events: [] };
}

function expectedDirectionsFrame(spec: SpecLog, matches: boolean, candidateScopeKey: string): ExpectedAction {
  if (!matches) return { result: false, events: [] };
  const fetch = deriveFetch(spec);
  if (fetch.failedScope !== candidateScopeKey && fetch.settledScope !== candidateScopeKey) return { result: false, events: [] };
  return expectedScheduleCoalesced(spec, candidateScopeKey);
}

function expectedHello(spec: SpecLog, candidateScopeKey: string): ExpectedAction {
  const fetch = deriveFetch(spec);
  if (fetch.failedScope !== candidateScopeKey) return { result: false, events: [] };
  const clearEvent: SpecEvent = { kind: "clear", candidateScopeKey, terminal: false, failed: true };
  const nextSpec = [...spec, clearEvent];
  const coalesced = expectedScheduleCoalesced(nextSpec, candidateScopeKey);
  return { result: coalesced.result, events: [clearEvent, ...coalesced.events] };
}

function expectedReadsChanged(
  spec: SpecLog,
  change: DirectionReadsChange,
  candidateScopeKey: string,
  candidateId: string,
  manager: string,
  isDefaultManager: boolean,
): ExpectedAction {
  if (change === "reset") {
    return {
      result: true,
      events: [
        { kind: "clear", candidateScopeKey, terminal: true, failed: true },
        seenSetLatest(spec, candidateScopeKey),
        { kind: "revalidate", candidateScopeKey },
      ],
    };
  }
  if (typeof change === "object") {
    if (!change) return { result: false, events: [] };
    const managerMatches = change.manager ? change.manager === manager : isDefaultManager;
    if (change.id === candidateId && managerMatches) {
      return {
        result: true,
        events: [
          { kind: "clear", candidateScopeKey, terminal: true, failed: true },
          seenSetLatest(spec, candidateScopeKey),
          { kind: "revalidate", candidateScopeKey },
        ],
      };
    }
    return { result: false, events: [] };
  }
  if (change === "detail") return expectedScheduleCoalesced(spec, candidateScopeKey);
  return { result: false, events: [] };
}

function expectedBeginFetch(spec: SpecLog, fetchKey: string, candidateScopeKey: string, candidateId: string): { generation: number; active: boolean; events: SpecEvent[] } {
  const generation = deriveFetch(spec).generation + 1;
  const active = Boolean(fetchKey && candidateId);
  return {
    generation,
    active,
    events: [{ kind: "fetch_begin", generation, fetchKey, candidateScopeKey, candidateId, active }],
  };
}

function expectedCancelFetch(spec: SpecLog): { generation: number; events: SpecEvent[] } {
  const generation = deriveFetch(spec).generation + 1;
  return { generation, events: [{ kind: "fetch_cancel", generation }] };
}

function expectedSuccessCompletion(spec: SpecLog, request: CandidateFetchRequest, resolution: TaskFetchResolution): { result: boolean; events: SpecEvent[]; terminal: boolean } {
  const fetch = deriveFetch(spec);
  let terminal: boolean;
  let status: FetchedAskStatus;
  let todoId: string | null = null;
  let todoManager: string | undefined;
  let todoDirection: string | undefined;
  if (resolution.notFound) {
    terminal = true;
    status = "excluded";
  } else if (resolution.todo) {
    if (resolution.excluded) {
      terminal = true;
      status = "excluded";
    } else {
      terminal = !resolution.hasOpenAsk;
      status = "resolved";
      todoId = resolution.todo.id;
      todoManager = resolution.todo.manager;
      todoDirection = resolution.todo.effective_direction_id;
    }
  } else {
    terminal = true;
    status = "resolved";
  }
  const events: SpecEvent[] = [{
    kind: "fetch_complete",
    fetchKey: request.fetchKey,
    candidateScopeKey: request.candidateScopeKey,
    failed: false,
    terminal,
    status,
    todoId,
    ...(todoManager ? { todoManager } : {}),
    ...(todoDirection ? { todoDirection } : {}),
  }];
  const afterComplete = deriveFetch([...spec, ...events]);
  const pendingTriggered = fetch.pendingRevalidate && afterComplete.terminalScope !== request.candidateScopeKey;
  if (pendingTriggered) {
    events.push({ kind: "pending_consumed", candidateScopeKey: request.candidateScopeKey });
    events.push(seenSetLatest(spec, request.candidateScopeKey));
    events.push({ kind: "revalidate", candidateScopeKey: request.candidateScopeKey });
  }
  return { result: pendingTriggered, events, terminal };
}

function expectedFailureCompletion(spec: SpecLog, request: CandidateFetchRequest): { result: boolean; events: SpecEvent[] } {
  const fetch = deriveFetch(spec);
  const events: SpecEvent[] = [{
    kind: "fetch_complete",
    fetchKey: request.fetchKey,
    candidateScopeKey: request.candidateScopeKey,
    failed: true,
    terminal: false,
    status: "failed",
    todoId: null,
  }];
  const pendingTriggered = fetch.pendingRevalidate;
  if (pendingTriggered) {
    events.push({ kind: "pending_consumed", candidateScopeKey: request.candidateScopeKey });
    events.push(seenSetLatest(spec, request.candidateScopeKey));
    events.push({ kind: "revalidate", candidateScopeKey: request.candidateScopeKey });
  }
  return { result: pendingTriggered, events };
}

function normalizeActualState(state: CandidateFenceState) {
  return {
    budgetScopeKey: state.budgetScopeKey,
    budgetTaskId: state.budgetTaskId,
    visitScopeKey: state.visitScopeKey,
    visitId: state.visitId,
    seenScopeKey: state.seenScopeKey,
    seenSig: state.seenSig,
    latestStoreSig: state.latestStoreSig,
    fetchGeneration: state.fetchGeneration,
    inFlight: state.inFlight,
    pendingRevalidate: state.pendingRevalidate,
    settledScope: state.settledScope,
    terminalScope: state.terminalScope,
    failedScope: state.failedScope,
    revalidationScope: state.revalidationScope,
    revalidationCount: state.revalidationCount,
    fetchedAsk: state.fetchedAsk
      ? {
          key: state.fetchedAsk.key,
          status: state.fetchedAsk.status,
          todoId: state.fetchedAsk.todo?.id ?? null,
          ...(state.fetchedAsk.todo?.manager ? { todoManager: state.fetchedAsk.todo.manager } : {}),
          ...(state.fetchedAsk.todo?.effective_direction_id ? { todoDirection: state.fetchedAsk.todo.effective_direction_id } : {}),
        }
      : null,
  };
}

function deriveExpectedState(spec: SpecLog) {
  const lastRender = specLastRender(spec);
  const visit = deriveVisit(spec);
  const seen = deriveSeen(spec);
  const revalidation = deriveRevalidation(spec);
  const fetch = deriveFetch(spec);
  return {
    budgetScopeKey: lastRender?.scopeKey ?? "",
    budgetTaskId: expectedBudgetTaskId(spec),
    visitScopeKey: visit.scopeKey,
    visitId: visit.visitId,
    seenScopeKey: seen.scopeKey,
    seenSig: seen.sig,
    latestStoreSig: lastRender?.storeSig ?? "",
    fetchGeneration: fetch.generation,
    inFlight: fetch.inFlight,
    pendingRevalidate: fetch.pendingRevalidate,
    settledScope: fetch.settledScope,
    terminalScope: fetch.terminalScope,
    failedScope: fetch.failedScope,
    revalidationScope: revalidation.scopeKey,
    revalidationCount: revalidation.count,
    fetchedAsk: fetch.fetchedAsk,
  };
}

function checkSpecState(spec: SpecLog, sut: CandidateFenceState, label: string, violations: string[]): void {
  const expected = JSON.stringify(deriveExpectedState(spec));
  const actual = JSON.stringify(normalizeActualState(sut));
  if (expected !== actual) violations.push(`${label}: state mismatch\nsut=${actual}\nspec=${expected}`);
}

// A real subclass that injects a budget defect into the production state machine: after the first candidate is
// granted for a scope, it returns a different fallback candidate as if the per-scope budget did not exist.
class OverBudgetCandidateFence extends CandidateFence {
  override syncBudget(scopeKey: string, hasLoadedAskDecision: boolean, fallbackCandidateId: string | undefined): string | undefined {
    const granted = super.syncBudget(scopeKey, hasLoadedAskDecision, fallbackCandidateId);
    if (!granted && !hasLoadedAskDecision && fallbackCandidateId) return fallbackCandidateId;
    return granted;
  }
}

// ---------------------------------------------------------------------------------------------------------------
// Harness: mirrors DirectionDetail's render/effect wiring around the production fences.
// ---------------------------------------------------------------------------------------------------------------

function check(condition: boolean, message: string, violations: string[]): void {
  if (!condition) violations.push(message);
}

function activeTreeOf(c: ComponentInstance, route: RouteState): TreeState {
  const scopeKey = scopeKeyFor(route);
  if (c.treeState && c.treeState.scopeKey === scopeKey) return c.treeState;
  return { scopeKey, status: "loading", tree: null, manager: effectiveManager(route) };
}

function deriveCandidates(
  world: WorldState,
  activeTree: TreeState,
  manager: ManagerId,
  directionId: DirectionId,
): { hasLoadedAskDecision: boolean; fallbackCandidateId?: string } {
  if (activeTree.status === "loading") return { hasLoadedAskDecision: false };
  if (activeTree.status === "ready" && activeTree.tree) {
    const node = activeTree.tree.directions.find((direction) => direction.id === directionId);
    if (node) {
      const tasks = node.tasks.filter((task) => task.state === "needs_you");
      const eligible = tasks.filter((task) => {
        const loaded = world.storeTodos.get(storeKey(manager, task.id));
        return !(loaded && (loaded.suppressed || (loaded.phase !== "needs_you" && !loaded.hasAsk)));
      });
      for (const task of eligible) {
        const loaded = world.storeTodos.get(storeKey(manager, task.id));
        if (loaded && loaded.hasAsk && !loaded.suppressed) return { hasLoadedAskDecision: true };
      }
      const first = eligible[0];
      return { hasLoadedAskDecision: false, fallbackCandidateId: first?.id };
    }
  }
  const legacy = [...world.storeTodos.values()].filter(
    (todo) => todo.manager === manager && todo.directionId === directionId && !todo.suppressed && (todo.phase === "needs_you" || todo.hasAsk),
  );
  for (const todo of legacy) {
    if (todo.hasAsk) return { hasLoadedAskDecision: true };
  }
  const first = legacy[0];
  return { hasLoadedAskDecision: false, fallbackCandidateId: first?.id };
}

function treePayload(world: WorldState, manager: ManagerId, directionId: DirectionId): TreeData {
  const tasks = (world.serverTree.get(serverKey(manager, directionId)) ?? []).map((task) => ({ ...task }));
  return {
    directions: [{
      id: directionId,
      name: `${manager}:${directionId}`,
      running: false,
      counts: {
        working: tasks.filter((task) => task.state === "working").length,
        needs_you: tasks.filter((task) => task.state === "needs_you").length,
        stuck: 0,
        review: 0,
      },
      tasks,
    }],
  };
}

function resolutionFor(outcome: Exclude<TaskOutcome, "error">, req: TaskRequestRecord): TaskFetchResolution {
  if (outcome === "not_found") return { notFound: true, todo: null, excluded: true, hasOpenAsk: false };
  if (outcome === "empty") return { todo: null, excluded: false, hasOpenAsk: false };
  if (outcome === "excluded") {
    return { todo: syntheticTodo(req.request.candidateId, req.managerAtStart, req.directionIdAtStart, false), excluded: true, hasOpenAsk: false };
  }
  if (outcome === "no_ask") {
    return { todo: syntheticTodo(req.request.candidateId, req.managerAtStart, req.directionIdAtStart, false), excluded: false, hasOpenAsk: false };
  }
  return { todo: syntheticTodo(req.request.candidateId, req.managerAtStart, req.directionIdAtStart, true), excluded: false, hasOpenAsk: true };
}

function startTreeRead(world: WorldState, component: ComponentInstance | null, violations: string[]): void {
  const route = world.route;
  const manager = effectiveManager(route);
  const explicit = route.explicitManager !== null;
  const handle = world.treeFence.begin(route.owner, manager, explicit);
  const expected = treeSpecBegin(world.treeSpec, route.owner, manager, explicit);
  check(
    handle.owner === expected.owner
      && handle.manager === expected.manager
      && handle.explicit === expected.explicit
      && handle.generation === expected.generation
      && handle.seq === expected.seq
      && handle.scopeKey === expected.scopeKey,
    `tree handle mismatch: sut=${JSON.stringify(handle)} spec=${JSON.stringify(expected)}`,
    violations,
  );
  const id = world.nextId++;
  world.treeRequests.push({
    id,
    handle,
    componentId: component ? component.id : null,
    ownerAtStart: route.owner,
    managerAtStart: manager,
    scopeKeyAtStart: scopeKeyFor(route),
    directionIdAtStart: route.directionId,
    aborted: false,
    active: true,
  });
  if (component) {
    if (component.pendingTreeReqId !== null) {
      const old = world.treeRequests.find((request) => request.id === component.pendingTreeReqId);
      if (old && old.active) old.aborted = true;
    }
    component.pendingTreeReqId = id;
  }
}

function runTreeEffect(world: WorldState, violations: string[]): void {
  const c = world.component;
  const route = world.route;
  const key = `${scopeKeyFor(route)}|${route.owner}|${world.treeRefreshTick}`;
  if (c.lastTreeEffectKey === key) return;
  c.lastTreeEffectKey = key;
  const scopeKey = scopeKeyFor(route);
  if (!(c.treeState && c.treeState.scopeKey === scopeKey && c.treeState.status === "ready")) {
    c.treeState = { scopeKey, status: "loading", tree: null, manager: effectiveManager(route) };
  }
  startTreeRead(world, c, violations);
}

function runFetchEffect(world: WorldState, violations: string[]): void {
  const c = world.component;
  const route = world.route;
  const key = c.fetchKey;
  if (c.lastFetchEffectKey === key) return;
  if (c.pendingTaskReqId !== null) {
    const old = world.taskRequests.find((request) => request.id === c.pendingTaskReqId);
    if (old && old.active) old.aborted = true;
    c.pendingTaskReqId = null;
  }
  c.fence.cancelFetch();
  const expectedCancel = expectedCancelFetch(c.spec);
  c.spec.push(...expectedCancel.events);
  check(c.fence.state.fetchGeneration === expectedCancel.generation, `cancel generation mismatch: sut=${c.fence.state.fetchGeneration} spec=${expectedCancel.generation}`, violations);
  checkSpecState(c.spec, c.fence.state, "fetch cleanup", violations);
  c.lastFetchEffectKey = key;
  const request = c.fence.beginFetch(key, c.candidateScopeKey, c.candidateId ?? "");
  const expectedBegin = expectedBeginFetch(c.spec, key, c.candidateScopeKey, c.candidateId ?? "");
  check(
    request.generation === expectedBegin.generation
      && request.active === expectedBegin.active
      && request.fetchKey === key
      && request.candidateScopeKey === c.candidateScopeKey
      && request.candidateId === (c.candidateId ?? ""),
    `fetch request mismatch: sut=${JSON.stringify(request)} spec=${JSON.stringify(expectedBegin)}`,
    violations,
  );
  c.spec.push(...expectedBegin.events);
  checkSpecState(c.spec, c.fence.state, "fetch begin", violations);
  if (request.active) {
    const id = world.nextId++;
    world.taskRequests.push({
      id,
      request,
      fence: c.fence,
      componentId: c.id,
      ownerAtStart: route.owner,
      managerAtStart: effectiveManager(route),
      directionIdAtStart: route.directionId,
      aborted: false,
      active: true,
    });
    c.pendingTaskReqId = id;
  }
}

function syncComponent(world: WorldState, violations: string[]): void {
  const c = world.component;
  const route = world.route;
  const manager = effectiveManager(route);
  const scopeKey = scopeKeyFor(route);
  let guard = 0;
  for (;;) {
    guard += 1;
    if (guard > 6) {
      violations.push("render/store-signature effect did not settle");
      break;
    }
    const activeTree = activeTreeOf(c, route);
    const derived = deriveCandidates(world, activeTree, manager, route.directionId);
    const expectedBoundedId = expectedBoundedDecision(c.spec, scopeKey, derived.hasLoadedAskDecision, derived.fallbackCandidateId);
    const expectedCandidateScopeKey = expectedBoundedId ? JSON.stringify([scopeKey, expectedBoundedId]) : "";
    const expectedStoreSig = expectedBoundedId ? todoSig(world.storeTodos.get(storeKey(manager, expectedBoundedId))) : "";
    c.spec.push({
      kind: "render",
      scopeKey,
      hasLoadedAsk: derived.hasLoadedAskDecision,
      ...(derived.fallbackCandidateId ? { fallbackId: derived.fallbackCandidateId } : {}),
      candidateScopeKey: expectedCandidateScopeKey,
      ...(expectedBoundedId ? { candidateId: expectedBoundedId } : {}),
      storeSig: expectedStoreSig,
    });
    const boundedId = c.fence.syncBudget(scopeKey, derived.hasLoadedAskDecision, derived.fallbackCandidateId);
    check(boundedId === expectedBoundedId, `budget decision mismatch: sut=${boundedId} spec=${expectedBoundedId}`, violations);
    if (!derived.hasLoadedAskDecision && derived.fallbackCandidateId && expectedBoundedId === undefined) {
      world.coverage.budgetDenied += 1;
      if (derived.fallbackCandidateId === "task_new") world.coverage.newCandidateBudgetDenied += 1;
    }
    if (boundedId) {
      let tasks = c.budgetTasks.get(scopeKey);
      if (!tasks) {
        tasks = new Set();
        c.budgetTasks.set(scopeKey, tasks);
      }
      tasks.add(boundedId);
      if (tasks.size > 1) violations.push(`initial budget exceeded: scope ${scopeKey} fetched ${[...tasks].join(",")}`);
    }
    const candidateId = boundedId;
    const candidateScopeKey = candidateId ? JSON.stringify([scopeKey, candidateId]) : "";
    const candidateStoreSig = candidateId ? todoSig(world.storeTodos.get(storeKey(manager, candidateId))) : "";
    c.fence.setLatestStoreSig(candidateStoreSig);
    const visitId = c.fence.enterCandidateScope(candidateScopeKey);
    const expectedVisit = deriveVisit(c.spec);
    check(visitId === expectedVisit.visitId, `visit id mismatch: sut=${visitId} spec=${expectedVisit.visitId}`, violations);
    const revalidateCount = c.fence.revalidateCountFor(candidateScopeKey);
    const expectedRevalidateCountValue = expectedRevalidateCount(c.spec, candidateScopeKey);
    check(revalidateCount === expectedRevalidateCountValue, `revalidate count mismatch: sut=${revalidateCount} spec=${expectedRevalidateCountValue}`, violations);
    c.candidateId = candidateId;
    c.candidateScopeKey = candidateScopeKey;
    c.visitId = visitId;
    c.revalidateCount = revalidateCount;
    c.fetchKey = candidateScopeKey ? `${visitId}\u0000${candidateScopeKey}\u0000${revalidateCount}` : "";
    const expectedStoreRevalidated = expectedObserveStoreSig(c.spec, candidateScopeKey, candidateStoreSig);
    const storeRevalidated = c.fence.observeStoreSig(candidateScopeKey, candidateStoreSig);
    check(storeRevalidated === expectedStoreRevalidated, `store signature decision mismatch: sut=${storeRevalidated} spec=${expectedStoreRevalidated}`, violations);
    c.spec.push({ kind: "sig_observed", candidateScopeKey, sig: candidateStoreSig });
    if (expectedStoreRevalidated) {
      c.spec.push({ kind: "clear", candidateScopeKey, terminal: true, failed: true });
      c.spec.push({ kind: "revalidate", candidateScopeKey });
      world.coverage.revalidateFromStore += 1;
    }
    checkSpecState(c.spec, c.fence.state, "render/store", violations);
    if (!storeRevalidated && !expectedStoreRevalidated) break;
  }
  runTreeEffect(world, violations);
  runFetchEffect(world, violations);
}

function createComponent(world: WorldState): ComponentInstance {
  const id = world.nextId++;
  const component: ComponentInstance = {
    id,
    fence: world.mutantFence ? new OverBudgetCandidateFence() : new CandidateFence(),
    spec: [],
    mounted: true,
    treeState: null,
    pendingTreeReqId: null,
    pendingTaskReqId: null,
    lastTreeEffectKey: null,
    lastFetchEffectKey: null,
    candidateId: undefined,
    candidateScopeKey: "",
    fetchKey: "",
    visitId: 0,
    revalidateCount: 0,
    budgetTasks: new Map(),
  };
  world.instances.set(id, component);
  return component;
}

function abortComponentRequests(world: WorldState, component: ComponentInstance, violations: string[]): void {
  if (component.pendingTreeReqId !== null) {
    const req = world.treeRequests.find((request) => request.id === component.pendingTreeReqId);
    if (req && req.active) req.aborted = true;
    component.pendingTreeReqId = null;
  }
  if (component.pendingTaskReqId !== null) {
    const req = world.taskRequests.find((request) => request.id === component.pendingTaskReqId);
    if (req && req.active) req.aborted = true;
    component.pendingTaskReqId = null;
  }
  component.fence.cancelFetch();
  const expectedCancel = expectedCancelFetch(component.spec);
  component.spec.push(...expectedCancel.events);
  check(component.fence.state.fetchGeneration === expectedCancel.generation, `abort generation mismatch: sut=${component.fence.state.fetchGeneration} spec=${expectedCancel.generation}`, violations);
  checkSpecState(component.spec, component.fence.state, "component abort", violations);
}

function initialWorld(mutant?: "budget"): WorldState {
  const route: RouteState = {
    owner: "owner_a",
    defaultManager: "assistant",
    explicitManager: null,
    chosenManager: null,
    directionId: "dir_a",
  };
  const serverTree = new Map<string, TreeTask[]>();
  for (const manager of MANAGERS) {
    for (const directionId of DIRECTIONS) {
      serverTree.set(serverKey(manager, directionId), defaultServerTasks(directionId));
    }
  }
  const base: WorldState = {
    route,
    treeFence: new ScopedTreeFence(),
    treeSpec: { invalidations: 0, begins: 0, resolutions: [] },
    component: null as unknown as ComponentInstance,
    instances: new Map(),
    nextId: 1,
    treeRefreshTick: 0,
    treeRequests: [],
    taskRequests: [],
    storeTodos: new Map(),
    serverTree,
    coverage: emptyCoverage(),
    ...(mutant ? { mutantFence: true } : {}),
  };
  const component = createComponent(base);
  base.component = component;
  return base;
}

function resolveTree(world: WorldState, action: Extract<Action, { kind: "resolve_tree" }>, violations: string[]): void {
  const req = world.treeRequests.find((request) => request.id === action.requestId && request.active);
  if (!req) return;
  req.active = false;
  const comp = req.componentId !== null ? world.instances.get(req.componentId) : undefined;
  const beforeTreeState = comp?.treeState ? JSON.stringify(comp.treeState) : null;
  const env: ScopedTreeEnv = {
    owner: world.route.owner,
    defaultManager: world.route.defaultManager,
    aborted: req.aborted,
  };
  const current = world.treeFence.isCurrent(req.handle, env);
  const expectedCurrent = treeSpecIsCurrent(world.treeSpec, req.handle, env);
  check(current === expectedCurrent, `tree current mismatch: sut=${current} spec=${expectedCurrent}`, violations);
  if (!current) {
    world.coverage.treeStaleDiscarded += 1;
    if (comp && comp.id === world.component.id && comp.pendingTreeReqId === req.id) {
      check(JSON.stringify(comp.treeState) === beforeTreeState, "stale tree response wrote back to component", violations);
    }
    return;
  }
  const accepted = world.treeFence.accept(req.handle, env);
  const expectedAccepted = treeSpecAccept(world.treeSpec, req.handle, env);
  check(accepted === expectedAccepted, `tree accept mismatch: sut=${accepted} spec=${expectedAccepted}`, violations);
  if (!accepted) return;
  if (action.outcome === "unavailable") {
    world.coverage.treeUnavailable += 1;
    if (comp && comp.id === world.component.id && comp.pendingTreeReqId === req.id) {
      comp.pendingTreeReqId = null;
      if (comp.treeState && comp.treeState.scopeKey === req.scopeKeyAtStart && comp.treeState.status === "ready") {
        // keep prior ready tree for the same scope
      } else {
        comp.treeState = { scopeKey: req.scopeKeyAtStart, status: "unavailable", tree: null, manager: req.managerAtStart };
      }
      syncComponent(world, violations);
    }
    return;
  }
  world.coverage.treeReady += 1;
  if (comp && comp.id === world.component.id && comp.pendingTreeReqId === req.id) {
    comp.pendingTreeReqId = null;
    const manager = req.handle.manager as ManagerId;
    const managerMatches = manager === effectiveManager(world.route);
    if (req.handle.owner === world.route.owner && managerMatches) {
      const tree = treePayload(world, manager, req.directionIdAtStart);
      comp.treeState = { scopeKey: req.scopeKeyAtStart, status: "ready", tree, manager };
      syncComponent(world, violations);
    } else {
      check(JSON.stringify(comp.treeState) === beforeTreeState, "manager-mismatched tree response wrote back", violations);
    }
  }
}

function resolveTask(world: WorldState, action: Extract<Action, { kind: "resolve_task" }>, violations: string[]): void {
  const req = world.taskRequests.find((request) => request.id === action.requestId && request.active);
  if (!req) return;
  req.active = false;
  const comp = world.instances.get(req.componentId);
  if (!comp) return;
  const beforeState = JSON.stringify(normalizeActualState(req.fence.state));
  const beforeSpec = JSON.stringify(deriveExpectedState(comp.spec));
  const derivedBefore = deriveFetch(comp.spec);
  const current = req.fence.isFetchResponseCurrent(req.request, req.aborted, req.ownerAtStart, world.route.owner);
  const expectedCurrent = !req.aborted && req.request.generation === derivedBefore.generation && req.ownerAtStart === world.route.owner;
  check(current === expectedCurrent, `task current mismatch: sut=${current} spec=${expectedCurrent}`, violations);
  if (!current) {
    world.coverage.taskStaleIgnored += 1;
    check(JSON.stringify(normalizeActualState(req.fence.state)) === beforeState, "stale task response changed fence state", violations);
    check(JSON.stringify(deriveExpectedState(comp.spec)) === beforeSpec, "stale task response changed spec state", violations);
    return;
  }
  const terminalBefore = derivedBefore.terminalScope === req.request.candidateScopeKey;
  if (action.outcome === "error") {
    world.coverage.taskError += 1;
    const expected = expectedFailureCompletion(comp.spec, req.request);
    const sutRevalidated = req.fence.completeFetchFailure(req.request);
    check(sutRevalidated === expected.result, `failure revalidate mismatch: sut=${sutRevalidated} spec=${expected.result}`, violations);
    comp.spec.push(...expected.events);
    if (sutRevalidated) world.coverage.pendingRevalidateTriggered += 1;
  } else {
    if (action.outcome === "ask") world.coverage.taskAsk += 1;
    else if (action.outcome === "no_ask") world.coverage.taskNoAsk += 1;
    else if (action.outcome === "excluded") world.coverage.taskExcluded += 1;
    else if (action.outcome === "not_found") world.coverage.taskNotFound += 1;
    else if (action.outcome === "empty") world.coverage.taskEmpty += 1;
    const resolution = resolutionFor(action.outcome, req);
    const expected = expectedSuccessCompletion(comp.spec, req.request, resolution);
    const sutRevalidated = req.fence.completeFetchSuccess(req.request, resolution);
    check(sutRevalidated === expected.result, `success revalidate mismatch: sut=${sutRevalidated} spec=${expected.result}`, violations);
    comp.spec.push(...expected.events);
    if (sutRevalidated) world.coverage.pendingRevalidateTriggered += 1;
  }
  const terminalAfter = deriveFetch(comp.spec).terminalScope === req.request.candidateScopeKey;
  if (!terminalBefore && terminalAfter) world.coverage.taskTerminal += 1;
  checkSpecState(comp.spec, req.fence.state, "task completion", violations);
  check(req.fence.state.terminalScope !== req.fence.state.failedScope || req.fence.state.terminalScope === null, "terminal and failed scopes both set", violations);
  if (comp.id === world.component.id) syncComponent(world, violations);
}

function setRoute(world: WorldState, route: RouteState, violations: string[]): void {
  const old = world.route;
  if (sameRoute(old, route)) return;
  const managerChanged = effectiveManager(old) !== effectiveManager(route);
  const ownerOrDefaultChanged = old.owner !== route.owner || old.defaultManager !== route.defaultManager;
  if (ownerOrDefaultChanged) {
    world.treeFence.invalidate();
    treeSpecInvalidate(world.treeSpec);
    world.coverage.invalidations += 1;
  }
  world.route = route;
  world.coverage.scopeSwitches += 1;
  if (managerChanged) world.coverage.managerSwitches += 1;
  if (managerChanged && old.directionId === route.directionId) world.coverage.crossManagerSameId += 1;
  const c = world.component;
  abortComponentRequests(world, c, violations);
  c.lastTreeEffectKey = null;
  c.lastFetchEffectKey = null;
  syncComponent(world, violations);
  const activeTree = activeTreeOf(c, world.route);
  check(activeTree.status === "loading", `scope switch kept stale tree visible (status ${activeTree.status})`, violations);
}

function remount(world: WorldState, violations: string[]): void {
  const old = world.component;
  abortComponentRequests(world, old, violations);
  old.mounted = false;
  world.component = createComponent(world);
  world.coverage.remounts += 1;
  syncComponent(world, violations);
}

function step(world: WorldState, action: Action): { state: WorldState; observed: Observed } {
  const violations: string[] = [];
  world.coverage.steps += 1;
  switch (action.kind) {
    case "resolve_tree":
      resolveTree(world, action, violations);
      break;
    case "resolve_task":
      resolveTask(world, action, violations);
      break;
    case "start_detached_tree_read":
      startTreeRead(world, null, violations);
      world.coverage.detachedTreeReads += 1;
      break;
    case "set_route":
      setRoute(world, action.route, violations);
      break;
    case "remount":
      remount(world, violations);
      break;
    case "hub_directions": {
      const frameManager: ManagerId = action.manager ?? "assistant";
      const matches = frameManager === effectiveManager(world.route);
      if (matches) {
        world.coverage.directionsFramesMatched += 1;
        world.treeRefreshTick += 1;
      } else {
        world.coverage.directionsFramesIgnored += 1;
      }
      const c = world.component;
      if (c.candidateScopeKey && c.candidateId) {
        const terminalBefore = deriveFetch(c.spec).terminalScope === c.candidateScopeKey;
        const expected = expectedDirectionsFrame(c.spec, matches, c.candidateScopeKey);
        const sut = c.fence.onDirectionsFrame(matches, c.candidateScopeKey);
        check(sut === expected.result, `directions frame decision mismatch: sut=${sut} spec=${expected.result}`, violations);
        c.spec.push(...expected.events);
        if (sut) world.coverage.revalidateFromDirections += 1;
        if (matches && terminalBefore && !sut) world.coverage.terminalBlockedEvent += 1;
      }
      if (matches) syncComponent(world, violations);
      break;
    }
    case "hub_hello": {
      world.coverage.helloEvents += 1;
      world.treeRefreshTick += 1;
      const c = world.component;
      if (c.candidateScopeKey && c.candidateId) {
        const expected = expectedHello(c.spec, c.candidateScopeKey);
        const sut = c.fence.onHello(c.candidateScopeKey);
        check(sut === expected.result, `hello decision mismatch: sut=${sut} spec=${expected.result}`, violations);
        c.spec.push(...expected.events);
        if (sut) world.coverage.revalidateFromHello += 1;
      }
      syncComponent(world, violations);
      break;
    }
    case "reads_changed": {
      world.coverage.readsEvents += 1;
      const c = world.component;
      if (c.candidateScopeKey && c.candidateId) {
        const manager = effectiveManager(world.route);
        const isDefaultManager = manager === world.route.defaultManager;
        const terminalBefore = deriveFetch(c.spec).terminalScope === c.candidateScopeKey;
        const expected = expectedReadsChanged(c.spec, action.change, c.candidateScopeKey, c.candidateId, manager, isDefaultManager);
        const sut = c.fence.onReadsChanged(action.change, c.candidateScopeKey, c.candidateId, manager, isDefaultManager);
        check(sut === expected.result, `reads change decision mismatch: sut=${sut} spec=${expected.result}`, violations);
        c.spec.push(...expected.events);
        if (sut) world.coverage.revalidateFromReads += 1;
        if (action.change === "detail" && terminalBefore && !sut) world.coverage.terminalBlockedEvent += 1;
        if (sut || expected.result) syncComponent(world, violations);
      }
      break;
    }
    case "store_change": {
      const key = storeKey(action.manager, action.taskId);
      const current = world.storeTodos.get(key) ?? {
        id: action.taskId,
        manager: action.manager,
        directionId: action.directionId,
        phase: "needs_you" as const,
        hasAsk: false,
        suppressed: false,
        sigVersion: 0,
      };
      const next: StoreTodo = { ...current, sigVersion: current.sigVersion + 1 };
      if (action.variant === "add_ask") {
        next.hasAsk = true;
        next.phase = "needs_you";
        next.suppressed = false;
      } else if (action.variant === "clear_ask") {
        next.hasAsk = false;
        next.phase = "needs_you";
      } else if (action.variant === "mark_working") {
        next.hasAsk = false;
        next.phase = "working";
        next.suppressed = false;
      } else if (action.variant === "mark_suppressed") {
        next.suppressed = true;
      } else if (action.variant === "restore") {
        next.hasAsk = false;
        next.phase = "needs_you";
        next.suppressed = false;
      }
      world.storeTodos.set(key, next);
      syncComponent(world, violations);
      break;
    }
    case "mutate_server_tree": {
      const key = serverKey(action.manager, action.directionId);
      if (action.variant === "insert_front") {
        const current = world.serverTree.get(key) ?? [];
        if (!current.some((task) => task.id === "task_new")) {
          world.serverTree.set(key, [{ id: "task_new", title: "New candidate", state: "needs_you" }, ...current]);
          world.coverage.newCandidateInserted += 1;
        }
      } else if (action.variant === "clear") {
        world.serverTree.set(key, []);
      } else {
        world.serverTree.set(key, defaultServerTasks(action.directionId));
      }
      break;
    }
    case "refresh_tree":
      world.treeRefreshTick += 1;
      syncComponent(world, violations);
      break;
  }
  const c = world.component;
  checkSpecState(c.spec, c.fence.state, `after ${action.kind}`, violations);
  const activeTree = activeTreeOf(c, world.route);
  if (activeTree.status === "ready" && activeTree.tree) {
    check(activeTree.manager === effectiveManager(world.route), `cross-manager tree contamination: ${activeTree.manager} != ${effectiveManager(world.route)}`, violations);
  }
  return { state: world, observed: { violations } };
}

function buildRoute(rng: Prng, current: RouteState): RouteState {
  const pick = <T,>(items: readonly T[]): T => items[rng.int(items.length)]!;
  for (let attempt = 0; attempt < 8; attempt += 1) {
    const candidate: RouteState = {
      owner: pick(OWNERS),
      defaultManager: pick(MANAGERS),
      explicitManager: rng.bool(0.5) ? null : pick(MANAGERS),
      chosenManager: rng.bool(0.5) ? null : pick(MANAGERS),
      directionId: pick(DIRECTIONS),
    };
    if (!sameRoute(candidate, current)) return candidate;
  }
  return { ...current, directionId: current.directionId === "dir_a" ? "dir_b" : "dir_a" };
}

function actionsFor(world: WorldState, rng: Prng): readonly Action[] {
  const list: Action[] = [];
  for (const req of world.treeRequests) {
    if (!req.active) continue;
    const outcome = rng.bool(0.85) ? "ready" : "unavailable";
    for (let i = 0; i < 4; i += 1) list.push({ kind: "resolve_tree", requestId: req.id, outcome });
  }
  for (const req of world.taskRequests) {
    if (!req.active) continue;
    const outcome = rng.pick(TASK_OUTCOMES);
    for (let i = 0; i < 5; i += 1) list.push({ kind: "resolve_task", requestId: req.id, outcome });
  }
  const route = world.route;
  const manager = effectiveManager(route);
  const directionId = route.directionId;
  list.push({ kind: "start_detached_tree_read" });
  list.push({ kind: "refresh_tree" });
  list.push({ kind: "hub_directions", ...(rng.bool(0.5) ? { manager: rng.pick(MANAGERS) } : {}) });
  list.push({ kind: "hub_hello" });
  const changes: DirectionReadsChange[] = [
    "reset",
    "detail",
    "detail",
    { id: taskIdFor(directionId), manager: undefined },
    { id: taskIdFor(directionId), manager },
    { id: "task_new", manager },
  ];
  list.push({ kind: "reads_changed", change: rng.pick(changes) });
  const storeTask = rng.pick([taskIdFor(directionId), "task_new", "task_other", "task_other"]);
  const storeVariant = storeTask === "task_other"
    ? rng.pick(["add_ask", "mark_working", "mark_suppressed", "touch", "restore"] as const)
    : rng.pick(["touch", "touch", "clear_ask", "restore", "add_ask", "mark_working"] as const);
  list.push({
    kind: "store_change",
    manager,
    directionId,
    taskId: storeTask,
    variant: storeVariant,
  });
  list.push({
    kind: "mutate_server_tree",
    manager,
    directionId,
    variant: rng.pick(["insert_front", "insert_front", "clear", "restore"]),
  });
  list.push({ kind: "remount" });
  list.push({ kind: "set_route", route: buildRoute(rng, route) });
  return list;
}

function createModel(mutant?: "budget"): MbtModel<WorldState, Action, Observed> {
  return {
    name: mutant ? `direction-fence-${mutant}` : "direction-fence",
    initial: () => initialWorld(mutant),
    actions: (state, rng) => actionsFor(state, rng),
    step: (state, action) => step(state, action),
    invariants: ({ observed }) => observed.violations,
  };
}

function formatFailure(model: MbtModel<WorldState, Action, Observed>, seed: number, result: ReturnType<typeof runMbt<WorldState, Action, Observed>>): string {
  const actions = result.steps.map((trace) => trace.action);
  let minimized: Action[] = actions;
  if (!runSequence(model, actions).ok) {
    minimized = minimizeCounterexample(model, actions).minimized;
  }
  return `direction-fence MBT failed seed=${seed} invariant=${result.violation?.message ?? "unknown"}\nminimized=${JSON.stringify(minimized)}`;
}

describe("direction detail fencing state machine (bounded seeded model)", () => {
  const SEEDS = Array.from({ length: 32 }, (_, index) => 4200 + index);
  const STEPS = 60;

  it("holds scoped-tree and candidate fencing invariants over 32 seeds x 60 steps", () => {
    const model = createModel();
    const total = emptyCoverage();
    for (const seed of SEEDS) {
      const result = runMbt(model, seed, { steps: STEPS });
      if (!result.ok) throw new Error(formatFailure(model, seed, result));
      expect(result.steps).toHaveLength(STEPS);
      const finalWorld = result.steps[result.steps.length - 1]!.stateAfter;
      for (const key of Object.keys(total) as (keyof Coverage)[]) {
        total[key] += finalWorld.coverage[key];
      }
    }
    expect(total.steps).toBe(SEEDS.length * STEPS);
    expect(total.treeStaleDiscarded).toBeGreaterThan(0);
    expect(total.taskStaleIgnored).toBeGreaterThan(0);
    expect(total.treeReady).toBeGreaterThan(0);
    expect(total.treeUnavailable).toBeGreaterThan(0);
    expect(total.taskAsk).toBeGreaterThan(0);
    expect(total.taskNoAsk).toBeGreaterThan(0);
    expect(total.taskExcluded).toBeGreaterThan(0);
    expect(total.taskNotFound).toBeGreaterThan(0);
    expect(total.taskEmpty).toBeGreaterThan(0);
    expect(total.taskError).toBeGreaterThan(0);
    expect(total.taskTerminal).toBeGreaterThan(0);
    expect(total.budgetDenied).toBeGreaterThan(0);
    expect(total.revalidateFromReads).toBeGreaterThan(0);
    expect(total.revalidateFromDirections).toBeGreaterThan(0);
    expect(total.revalidateFromHello).toBeGreaterThan(0);
    expect(total.revalidateFromStore).toBeGreaterThan(0);
    expect(total.pendingRevalidateTriggered).toBeGreaterThan(0);
    expect(total.terminalBlockedEvent).toBeGreaterThan(0);
    expect(total.scopeSwitches).toBeGreaterThan(0);
    expect(total.remounts).toBeGreaterThan(0);
    expect(total.invalidations).toBeGreaterThan(0);
    expect(total.managerSwitches).toBeGreaterThan(0);
    expect(total.crossManagerSameId).toBeGreaterThan(0);
    expect(total.directionsFramesMatched).toBeGreaterThan(0);
    expect(total.directionsFramesIgnored).toBeGreaterThan(0);
    expect(total.helloEvents).toBeGreaterThan(0);
    expect(total.readsEvents).toBeGreaterThan(0);
    expect(total.detachedTreeReads).toBeGreaterThan(0);
    expect(total.newCandidateInserted).toBeGreaterThan(0);
    expect(total.newCandidateBudgetDenied).toBeGreaterThan(0);
  });

  it("prints the exact seed and a minimized reproduction sequence on failure", () => {
    const mutant = createModel("budget");
    let failure: { seed: number; result: ReturnType<typeof runMbt<WorldState, Action, Observed>> } | undefined;
    for (let seed = 9000; seed < 9100; seed += 1) {
      const result = runMbt(mutant, seed, { steps: STEPS });
      if (!result.ok) {
        failure = { seed, result };
        break;
      }
    }
    expect(failure).toBeDefined();
    const report = formatFailure(mutant, failure!.seed, failure!.result);
    expect(report).toContain(`seed=${failure!.seed}`);
    expect(report).toContain("minimized=");
    expect(report).toMatch(/budget decision mismatch|initial budget exceeded/);
    const minimizedText = report.slice(report.indexOf("minimized=") + "minimized=".length);
    const minimized = JSON.parse(minimizedText) as Action[];
    expect(minimized.length).toBeGreaterThan(0);
    expect(minimized.length).toBeLessThanOrEqual(failure!.result.steps.length);
    expect(runSequence(mutant, minimized).ok).toBe(false);
    expect(isOneMinimalCounterexample(mutant, minimized)).toBe(true);
  });

  it("blocks a matching detail event while the candidate is terminal without revalidating", () => {
    const fence = new CandidateFence();
    const scopeKey = JSON.stringify(["owner_a", "assistant", "assistant", "", "dir_a"]);
    const candidateId = "task_a";
    expect(fence.syncBudget(scopeKey, false, candidateId)).toBe(candidateId);
    fence.setLatestStoreSig("sig");
    const candidateScopeKey = JSON.stringify([scopeKey, candidateId]);
    const visitId = fence.enterCandidateScope(candidateScopeKey);
    const revalidateCount = fence.revalidateCountFor(candidateScopeKey);
    const request = fence.beginFetch(`${visitId}\u0000${candidateScopeKey}\u0000${revalidateCount}`, candidateScopeKey, candidateId);
    expect(fence.completeFetchSuccess(request, {
      todo: syntheticTodo(candidateId, "assistant", "dir_a", false),
      excluded: false,
      hasOpenAsk: false,
    })).toBe(false);
    expect(fence.state.terminalScope).toBe(candidateScopeKey);
    const before = fence.revalidateCountFor(candidateScopeKey);
    expect(fence.onReadsChanged("detail", candidateScopeKey, candidateId, "assistant", true)).toBe(false);
    expect(fence.revalidateCountFor(candidateScopeKey)).toBe(before);
    expect(fence.onDirectionsFrame(true, candidateScopeKey)).toBe(false);
    expect(fence.revalidateCountFor(candidateScopeKey)).toBe(before);
  });
});
