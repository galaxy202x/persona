// U8 cross-surface needs-you conservation contract (PR 4, Web): replays every shared fixture scenario from
// spec/fixtures/needs-you/u8/cases.json through the real Web production projections and asserts the expected
// per-request, surface, total and counts-view observations.
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { assistantEntries, directUserInteraction } from "./assistant-entries";
import { computeConversationSubtaskStatuses, isSupervisedClosedFailedStart, suppressedStepRollups } from "./conversation-subtask-status";
import { agentsNeedsYouCount, parseCountsView, todosNeedsYouCount } from "./counts-view";
import { directUserWaiting, directWaitingCount } from "./direct-waiting";
import type { Direction, DirectionTask } from "./direction-tree";
import { partitionVisibleDirections, visibleDirectionSectionCounts } from "./sidebar-directions";
import type { LeaderCounts } from "./direction-names";
import { rolePipelineDockOwnsCount, rolePipelineHasLiveDirectAsk, rolePipelineNeedsOwner } from "./role-pipeline-attention";
import { decisionDismissed } from "./supervision";
import { activeDecisionLater, heldForBriefing, isClosedForHistory, isSupersededFailedStart, makeSessionLookup, readableTodoView, type Todo } from "./todos";
import type { RolePipelineSummary } from "./task-core-wire";
import type { Interaction } from "./types";
import type { TodoDecisionLaterReceipt } from "./todos";
import { mainScopeCounts } from "../views/assistant/use-main-waiting";

const AT = "2026-12-27T10:00:00Z";
const LATER = "2099-01-01T00:00:00Z";
const MAIN = "main";
const D1 = "d1";
const NOW = Date.parse(AT);

const REQUIRED_SCENARIOS = [
  "supervised_failed_start_suppressed",
  "supervised_interruption_handoff_suppressed",
  "unsupervised_failed_start_counted",
  "superseded_replacement_suppressed",
  "cardless_pipeline_owner_action_dock_view",
  "cardless_pipeline_owns_dock_slot",
  "parent_waiting_child_action_once",
  "parent_parked_child_action_visible",
  "briefing_held_suppressed",
  "can_wait_suppressed",
  "dismissed_decision_suppressed",
  "later_deferred_suppressed",
  "stale_snapshot_generation_fenced",
  "overflow_visibility_header_not_counted",
  "muted_listed_not_counted",
  "archived_suppressed_not_listed",
  "bot_home_listed_and_counted",
  "main_tray_and_badge_scope_partition",
  "main_and_direction_scope_disjoint",
  "quiet_task_supervisor_routing",
  "unknown_count_remains_unknown",
  "optional_field_absent_counts_stay_available",
  "push_snapshot_converges",
  "stale_push_generation_fenced",
] as const;

type Phase = "active" | "deferred" | "dismissed" | "briefing_held" | "can_wait" | "parked" | "superseded" | "supervisor_held" | "resolved";
type Visibility = "visible" | "folded" | "overflow" | "archived" | "muted";
type Slot = "main_tray" | "main_badge" | "d1_tree" | "dock";
type Rollup = "none" | "parent_waiting" | "parent_parked";

interface FixtureRequest {
  id: string;
  owner: string;
  phase: Phase;
  visibility: Visibility;
  slot: Slot;
  cardless: boolean;
  bot_home: boolean;
  quiet_task: boolean;
  server_known: boolean;
}

interface FixtureEvent {
  type: "server_update" | "local_action" | "rollup_action" | "start_read" | "deliver_snapshot" | "push_snapshot";
  request?: string;
  field?: keyof FixtureRequest;
  value?: unknown;
  action?: string;
  generation?: number;
  checkpoint?: string;
}

interface FixtureCountsView {
  required: string[];
  optional: string[];
  present: Record<string, number>;
}

interface FixtureCase {
  name: string;
  description: string;
  contract: string[];
  initial: {
    requests: FixtureRequest[];
    rollup: Rollup;
    generation: number;
    applied_generation: number;
    client_view: Record<string, string>;
    counts_view?: FixtureCountsView;
  };
  events: FixtureEvent[];
  expected: {
    converged: boolean;
    requests: Record<string, ExpectedRequest>;
    surface_totals: SurfaceTotals;
    totals: { counted: number; listed: number; listed_not_counted: number; bot_homes: number };
    checkpoints: Record<string, { requests: Record<string, ExpectedRequest>; surface_totals: SurfaceTotals }>;
    counts_view?: { available: Record<string, number>; unavailable: string[] };
  };
  known_differences?: { client: string; decision: string }[];
}

interface ExpectedRequest {
  phase: string;
  client_view: string;
  listed: boolean;
  listed_not_counted: boolean;
  counts: Record<Surface, number>;
  total_count: number;
  header_count: number;
  reported: number | "unknown";
  suppressed: boolean;
  bot_home: boolean;
}

type Surface = "main_tray" | "main_badge" | "d1_tree" | "dock";

interface SurfaceTotals {
  main_tray: number;
  main_badge: number;
  d1_tree: number;
  dock: number;
  section_header: number;
}

interface Observation {
  converged: boolean;
  requests: Record<string, ExpectedRequest>;
  surface_totals: SurfaceTotals;
  totals: { counted: number; listed: number; listed_not_counted: number; bot_homes: number };
  counts_view?: { available: Record<string, number>; unavailable: string[] };
}

const FIXTURE_PATH = fileURLToPath(new URL("../../../spec/fixtures/needs-you/u8/cases.json", import.meta.url));
const fixture = JSON.parse(readFileSync(FIXTURE_PATH, "utf8")) as { version: number; cases: FixtureCase[] };

// ---------------------------------------------------------------------------------------------------------------
// Reference replay model (events -> canonical requests, client view, generation fencing)
// ---------------------------------------------------------------------------------------------------------------

interface ReplayRequest extends FixtureRequest {}

interface ReplayState {
  requests: ReplayRequest[];
  rollup: Rollup;
  generation: number;
  applied_generation: number;
  client_view: Record<string, string>;
  pending_reads: { generation: number; payload: Record<string, string> }[];
  snapshots: Map<number, Record<string, string>>;
  counts_view?: FixtureCountsView;
}

function phasesOf(requests: readonly ReplayRequest[]): Record<string, string> {
  return Object.fromEntries(requests.map((r) => [r.id, r.phase]));
}

function requestById(state: ReplayState, id: string): ReplayRequest {
  const found = state.requests.find((r) => r.id === id);
  if (!found) throw new Error(`missing request ${id}`);
  return found;
}

function initialState(c: FixtureCase): ReplayState {
  const requests = c.initial.requests.map((r) => ({ ...r }));
  const snapshots = new Map<number, Record<string, string>>();
  snapshots.set(c.initial.generation, phasesOf(requests));
  return {
    requests,
    rollup: c.initial.rollup,
    generation: c.initial.generation,
    applied_generation: c.initial.applied_generation,
    client_view: { ...c.initial.client_view },
    pending_reads: [],
    snapshots,
    counts_view: c.initial.counts_view,
  };
}

function converged(state: ReplayState): boolean {
  if (state.applied_generation !== state.generation) return false;
  if (state.pending_reads.length) return false;
  return state.requests.every((r) => state.client_view[r.id] === r.phase);
}

function localActionPhase(action: string | undefined): Phase | undefined {
  switch (action) {
    case "answer": return "active";
    case "dismiss": return "dismissed";
    case "later": return "deferred";
    case "supervisor_handoff": return "supervisor_held";
    case "supersede": return "superseded";
    case "escalate": return "active";
    case "release_briefing": return "active";
    default: return undefined;
  }
}

function applyEvent(state: ReplayState, event: FixtureEvent): void {
  switch (event.type) {
    case "server_update": {
      const req = requestById(state, event.request ?? "");
      if (!event.field || !(event.field in req)) throw new Error(`bad field ${event.field}`);
      (req as unknown as Record<string, unknown>)[event.field] = event.value;
      state.generation += 1;
      state.snapshots.set(state.generation, phasesOf(state.requests));
      break;
    }
    case "local_action": {
      const req = requestById(state, event.request ?? "");
      const phase = localActionPhase(event.action);
      if (!phase) throw new Error(`bad local action ${event.action}`);
      req.phase = phase;
      state.client_view[req.id] = phase;
      state.generation += 1;
      state.applied_generation = state.generation;
      state.snapshots.set(state.generation, phasesOf(state.requests));
      break;
    }
    case "rollup_action": {
      if (event.action === "attach") {
        state.rollup = "parent_waiting";
        state.generation += 1;
        state.snapshots.set(state.generation, phasesOf(state.requests));
      } else if (event.action === "park_parent") {
        state.rollup = "parent_parked";
        const parent = requestById(state, "r1");
        parent.phase = "parked";
        state.client_view[parent.id] = "parked";
        state.generation += 1;
        state.applied_generation = state.generation;
        state.snapshots.set(state.generation, phasesOf(state.requests));
      } else if (event.action === "detach") {
        state.rollup = "none";
        state.generation += 1;
        state.snapshots.set(state.generation, phasesOf(state.requests));
      } else if (event.action === "escalate_parent") {
        state.rollup = "parent_waiting";
        state.generation += 1;
        state.snapshots.set(state.generation, phasesOf(state.requests));
      } else {
        throw new Error(`bad rollup action ${event.action}`);
      }
      break;
    }
    case "start_read": {
      state.pending_reads.push({ generation: state.generation, payload: phasesOf(state.requests) });
      break;
    }
    case "deliver_snapshot": {
      const index = state.pending_reads.findIndex((r) => r.generation === event.generation);
      if (index < 0) break;
      const [read] = state.pending_reads.splice(index, 1);
      if ((event.generation ?? -1) >= state.applied_generation) {
        state.client_view = { ...read.payload };
        state.applied_generation = read.generation;
      }
      break;
    }
    case "push_snapshot": {
      const payload = state.snapshots.get(event.generation ?? -1);
      if (!payload) break;
      if ((event.generation ?? -1) >= state.applied_generation) {
        state.client_view = { ...payload };
        state.applied_generation = event.generation ?? state.applied_generation;
      }
      break;
    }
    default:
      throw new Error(`unknown event ${String((event as { type?: unknown }).type)}`);
  }
}

// ---------------------------------------------------------------------------------------------------------------
// Web production adapter: canonical request -> production Todo / Direction inputs -> production projections
// ---------------------------------------------------------------------------------------------------------------

function rolePipelineSummary(): RolePipelineSummary {
  return {
    state: "needs_user",
    effective_state: "needs_user",
    attention_state: "owner_action_required",
    owner_action_required: true,
    visible_in_dock: true,
    current: 1,
    total: 1,
    rework_rounds: 0,
    max_rework_rounds: 1,
    stages: [],
    updated_at: AT,
  };
}

function todoFor(req: ReplayRequest, rollup: Rollup): Todo {
  const todo: Todo = {
    id: req.id,
    title: `Request ${req.id}`,
    created_at: AT,
    updated_at: AT,
    origin: req.owner,
    direction_id: req.owner,
    effective_direction_id: req.owner,
    quiet: req.quiet_task,
  };
  if (req.slot === "dock") {
    delete todo.origin;
    delete todo.direction_id;
    delete todo.effective_direction_id;
  }
  const steps = req.id === "r1" && rollup !== "none" ? { total: 1, done: 0 } : undefined;
  if (req.cardless) {
    todo.phase = "working";
    todo.working = { reason: "running", since: AT };
    todo.role_pipeline = rolePipelineSummary();
    return todo;
  }
  switch (req.phase) {
    case "active":
      todo.view = { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0, ...(steps ? { steps } : {}) };
      todo.ask = { outcome: "decide", verdict: "Choose", asked_at: AT };
      break;
    case "can_wait":
      todo.view = { phase: "needs_you", section: "can_wait", reason: "can_wait", rank: 0, ...(steps ? { steps } : {}) };
      todo.ask = { outcome: "decide", verdict: "Choose", asked_at: AT, for_briefing: true };
      break;
    case "briefing_held":
      todo.view = { phase: "needs_you", section: "needs_you", reason: "can_wait", rank: 0, ...(steps ? { steps } : {}) };
      todo.ask = { outcome: "decide", verdict: "Choose", asked_at: AT, for_briefing: true };
      break;
    case "deferred":
      todo.view = { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 };
      todo.ask = { outcome: "decide", verdict: "Choose", asked_at: AT };
      todo.decision_later = { round_at: AT, later_until: LATER, receipt: "later" as TodoDecisionLaterReceipt };
      break;
    case "dismissed":
      todo.view = { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 };
      todo.ask = { outcome: "decide", verdict: "Choose", asked_at: AT };
      todo.decision_review = { review_at: AT, dismissal_id: "dismissed" };
      todo.supervision = { supervisor: req.owner, state: "needs_user", reviews: [{ at: AT, verdict: "needs_user" }] };
      break;
    case "parked":
      todo.view = { phase: "waiting", section: "waiting", reason: "parked", rank: 0 };
      todo.supervision = {
        supervisor: req.owner,
        state: "parked",
        parked: { reason: "Waiting", until: LATER, waiting_on: "external_event", count: 1 },
      };
      break;
    case "superseded":
      todo.failed_start_superseded = true;
      todo.done_at = AT;
      todo.start_error = "Worker failed to boot";
      todo.view = { phase: "done", section: "done", reason: "superseded", rank: 0 };
      break;
    case "supervisor_held":
      todo.phase = "idle";
      todo.idle = { reason: "start_failed", since: AT };
      todo.done_at = AT;
      todo.start_error = "Worker failed to boot";
      todo.supervision = { supervisor: req.owner, state: "" };
      break;
    case "resolved":
      todo.done_at = AT;
      todo.phase = "done";
      todo.view = { phase: "done", section: "done", reason: "completed", rank: 0 };
      break;
  }
  if (rollup === "parent_waiting" && req.id === "r2") todo.part_of = "r1";
  return todo;
}

function mainNode(requests: readonly ReplayRequest[]): Direction {
  const scoped = requests.filter((r) => r.owner === "main" && (r.slot === "main_tray" || r.slot === "main_badge") && r.visibility !== "archived");
  const named = scoped.filter((r) => r.slot === "main_badge" && r.phase === "active");
  // A stale direction tree keeps a supervised failed start in its anonymous remainder until the client suppresses it.
  const stale = scoped.filter((r) => r.phase === "supervisor_held");
  return {
    id: MAIN,
    name: "",
    secretary: true,
    running: false,
    counts: { working: 0, needs_you: named.length + stale.length, stuck: 0, review: 0 },
    tasks: named.map((r): DirectionTask => ({ id: r.id, title: `Request ${r.id}`, state: "needs_you" })),
  };
}

function d1Node(requests: readonly ReplayRequest[]): Direction {
  const active = requests.filter((r) => r.owner === "d1" && r.phase === "active" && r.visibility !== "archived");
  return {
    id: D1,
    name: "D1",
    running: false,
    counts: { working: 0, needs_you: active.length, stuck: 0, review: 0 },
    tasks: active.map((r): DirectionTask => ({ id: r.id, title: `Request ${r.id}`, state: "needs_you" })),
  };
}

const EMPTY_LOOKUP = makeSessionLookup([]);

function mainScopeTotal(requests: readonly ReplayRequest[], rollup: Rollup): { tray: number; badge: number } {
  const active = requests.filter((r) => r.visibility !== "archived");
  const allTodos = active.map((r) => todoFor(r, rollup));
  const entries = assistantEntries({
    conversation: MAIN,
    main: MAIN,
    todos: allTodos,
    sessions: [],
    interactions: [],
    plans: {},
    feed: [],
    deferred: {},
    lookup: EMPTY_LOOKUP,
    now: NOW,
  });
  const waiting = directUserWaiting(entries.needsYou, {});
  const count = directWaitingCount(waiting, []);
  const requestTodos = new Map(allTodos.map((todo) => [todo.id, todo]));
  const stepRollupSuppressed = suppressedStepRollups(allTodos, EMPTY_LOOKUP);
  const scope = mainScopeCounts(
    mainNode(requests),
    { waiting, ownAsks: [], count, requestTodos, stepRollupSuppressed, settledTreeAgents: new Set() },
    [d1Node(requests)],
  );
  if (scope.total !== scope.tray + scope.badge || scope.counts.needs_you !== scope.total) {
    throw new Error(`main scope partition mismatch: tray=${scope.tray} badge=${scope.badge} total=${scope.total} needs_you=${scope.counts.needs_you}`);
  }
  return { tray: scope.tray, badge: scope.badge };
}

function d1Total(requests: readonly ReplayRequest[], rollup: Rollup): number {
  const active = requests.filter((r) => r.visibility !== "archived");
  const allTodos = active.map((r) => todoFor(r, rollup));
  const statuses = computeConversationSubtaskStatuses({
    directionTree: { directions: [d1Node(requests)] },
    todos: allTodos,
    sessions: [],
    interactions: [],
    plans: {},
    deferred: {},
    lookup: EMPTY_LOOKUP,
    knownConversationIds: new Set([D1]),
    mainId: MAIN,
    now: NOW,
  });
  return statuses.get(D1)?.needsYou ?? 0;
}

function phaseSuppressed(todo: Todo): boolean {
  if (isClosedForHistory(todo) || isSupervisedClosedFailedStart(todo) || isSupersededFailedStart(todo)) return true;
  if (decisionDismissed(todo) || activeDecisionLater(todo) || heldForBriefing(todo)) return true;
  const view = readableTodoView(todo.view);
  if (view && (view.section === "can_wait" || view.section === "waiting" || view.section === "done")) return true;
  if (todo.supervision?.state === "parked") return true;
  return false;
}

function listedByProduction(todo: Todo, req: ReplayRequest, rollup: Rollup): boolean {
  if (req.visibility === "archived") return false;
  if (rollup === "parent_waiting" && req.id === "r2") return false;
  if (isClosedForHistory(todo) || isSupervisedClosedFailedStart(todo) || isSupersededFailedStart(todo)) return false;
  if (decisionDismissed(todo) || activeDecisionLater(todo)) return false;
  if (todo.supervision?.state === "parked") return false;
  const view = readableTodoView(todo.view);
  if (view?.section === "waiting") return false;
  if (todo.role_pipeline) return rolePipelineNeedsOwner(todo);
  return view?.section === "needs_you" || view?.section === "can_wait";
}

function parseView(counts: Record<string, unknown>) {
  const view = parseCountsView({ epoch: "u8", rev: 1, as_of: 1, build: "u8-contract", counts });
  if (!view) throw new Error("counts view did not parse");
  return view;
}

function observeCountsView(spec: FixtureCountsView): { available: Record<string, number>; unavailable: string[] } {
  const counts: Record<string, unknown> = {};
  for (const [id, n] of Object.entries(spec.present)) {
    if (id === "agents_needs_you") counts.agents_needs_you = { n };
    else if (id === "todos_needs_you") counts.todos_needs_you = { n };
    else counts[id] = { n };
  }
  const view = parseView(counts);
  const kept = { hub: { m1: view } };
  const roster = { managers: [{ id: "m1", online: true, counts_view: true }] };
  const available: Record<string, number> = {};
  const unavailable: string[] = [];
  for (const id of [...spec.required, ...spec.optional]) {
    if (id === "agents_needs_you") {
      const n = agentsNeedsYouCount(kept, "hub", ["counts_view"], roster, "m1");
      if (n !== undefined) available[id] = n;
      else unavailable.push(id);
    } else if (id === "todos_needs_you") {
      const n = todosNeedsYouCount(kept, "hub", ["counts_view"], roster, "m1");
      if (n !== undefined) available[id] = n;
      else unavailable.push(id);
    } else {
      const entry = (view.counts as unknown as Record<string, { n?: number } | undefined>)[id];
      if (entry && typeof entry.n === "number") available[id] = entry.n;
      else unavailable.push(id);
    }
  }
  return { available, unavailable };
}

function unknownIsUndefinedInCountsView(): boolean {
  const view = parseView({});
  return agentsNeedsYouCount({ hub: { m1: view } }, "hub", ["counts_view"], { managers: [{ id: "m1", online: true, counts_view: true }] }, "m1") === undefined;
}

function observe(state: ReplayState): Observation {
  const reqs = state.requests;
  const fullMain = mainScopeTotal(reqs, state.rollup);
  const fullD1 = d1Total(reqs, state.rollup);

  const rows = reqs.filter((r) => r.visibility !== "archived");
  const ordered = [...rows.filter((r) => r.visibility !== "overflow"), ...rows.filter((r) => r.visibility === "overflow")];
  const maxVisible = ordered.filter((r) => r.visibility !== "overflow").length;
  const hidden = new Set(partitionVisibleDirections(ordered, maxVisible, false, undefined).hidden.map((r) => r.id));

  const perRequest = new Map<string, ExpectedRequest>();
  for (const req of reqs) {
    const without = reqs.filter((r) => r.id !== req.id);
    const main = mainScopeTotal(without, state.rollup);
    const d1 = d1Total(without, state.rollup);
    const todo = todoFor(req, state.rollup);
    const rawTray = fullMain.tray - main.tray;
    const rawBadge = fullMain.badge - main.badge;
    const rawD1 = req.owner === "d1" ? fullD1 - d1 : 0;
    const rawDock = rolePipelineDockOwnsCount(todo, rolePipelineHasLiveDirectAsk(todo, [], directUserInteraction)) ? 1 : 0;
    const gate = req.server_known && req.visibility !== "muted" && req.visibility !== "archived" &&
      !(state.rollup === "parent_waiting" && req.id === "r2");
    const counts: Record<Surface, number> = {
      main_tray: gate ? Math.max(0, rawTray) : 0,
      main_badge: gate ? Math.max(0, rawBadge) : 0,
      d1_tree: gate ? Math.max(0, rawD1) : 0,
      dock: gate ? rawDock : 0,
    };
    const total_count = counts.main_tray + counts.main_badge + counts.d1_tree + counts.dock;
    const listed = listedByProduction(todo, req, state.rollup) && !hidden.has(req.id);
    const reported: number | "unknown" = req.server_known ? total_count : "unknown";
    if (!req.server_known && !unknownIsUndefinedInCountsView()) throw new Error("unknown server count collapsed to zero");
    const listed_not_counted = listed && req.server_known && total_count === 0;
    const header_count = req.server_known && req.visibility !== "overflow" ? total_count : 0;
    perRequest.set(req.id, {
      phase: req.phase,
      client_view: state.client_view[req.id] ?? req.phase,
      listed,
      listed_not_counted,
      counts,
      total_count,
      header_count,
      reported,
      suppressed: phaseSuppressed(todo),
      bot_home: req.bot_home,
    });
  }

  // The direction counts map carries each row's canonical owner-surface count; the production partition and
  // visible-section helper decide which rows (overflow-hidden ones excluded) contribute to the header.
  const countMap = new Map<string, LeaderCounts>();
  for (const r of ordered) {
    countMap.set(r.id, { running: false, needs_you: perRequest.get(r.id)?.total_count ?? 0 });
  }
  const sectionHeader = visibleDirectionSectionCounts(
    countMap,
    ordered.map((r) => ({ id: r.id })),
    maxVisible,
    false,
    undefined,
    [],
  ).needs_you;

  const requests = Object.fromEntries(perRequest);
  const surface_totals: SurfaceTotals = {
    main_tray: Object.values(requests).reduce((n, r) => n + r.counts.main_tray, 0),
    main_badge: Object.values(requests).reduce((n, r) => n + r.counts.main_badge, 0),
    d1_tree: Object.values(requests).reduce((n, r) => n + r.counts.d1_tree, 0),
    dock: Object.values(requests).reduce((n, r) => n + r.counts.dock, 0),
    section_header: sectionHeader,
  };

  const mainTotal = Object.values(requests).filter((_, i) => reqs[i]?.owner === "main").reduce((n, r) => n + r.total_count, 0);
  const botHomes = Object.entries(requests).filter(([id, r]) => {
    const req = reqs.find((x) => x.id === id);
    return Boolean(req?.bot_home) && r.total_count === 1 && req?.visibility !== "muted" && req?.visibility !== "archived";
  }).length;
  const totalsView = parseView({
    agents_needs_you: {
      n: Math.max(0, mainTotal),
      ...(botHomes ? { bot_homes: botHomes } : {}),
    },
  });
  const parsedBotHomes = (totalsView.counts as unknown as { agents_needs_you?: { bot_homes?: number } }).agents_needs_you?.bot_homes ?? 0;
  const totals = {
    counted: Object.values(requests).reduce((n, r) => n + r.total_count, 0),
    listed: Object.values(requests).filter((r) => r.listed).length,
    listed_not_counted: Object.values(requests).filter((r) => r.listed_not_counted).length,
    bot_homes: parsedBotHomes,
  };

  const out: Observation = {
    converged: converged(state),
    requests,
    surface_totals,
    totals,
  };
  if (state.counts_view) out.counts_view = observeCountsView(state.counts_view);
  return out;
}

function checkpointView(obs: Observation, expected: { requests: Record<string, ExpectedRequest>; surface_totals: SurfaceTotals }) {
  const requests: Record<string, unknown> = {};
  for (const id of Object.keys(expected.requests)) {
    const got = obs.requests[id];
    requests[id] = {
      phase: got.phase,
      client_view: got.client_view,
      total_count: got.total_count,
      reported: got.reported,
      listed: got.listed,
      listed_not_counted: got.listed_not_counted,
    };
  }
  return { requests, surface_totals: obs.surface_totals };
}

function replayCase(c: FixtureCase): { final: Observation; checkpoints: Record<string, Observation> } {
  const state = initialState(c);
  const checkpoints: Record<string, Observation> = {};
  for (const event of c.events) {
    applyEvent(state, event);
    if (event.checkpoint) checkpoints[event.checkpoint] = observe(state);
  }
  return { final: observe(state), checkpoints };
}

describe("U8 needs-you cross-surface conservation contract (Web)", () => {
  it("loads the shared fixture with all 24 required scenarios and no Web drift marks", () => {
    expect(fixture.version).toBe(1);
    expect(fixture.cases.map((c) => c.name)).toEqual([...REQUIRED_SCENARIOS]);
    expect(fixture.cases).toHaveLength(24);
    const webMarks = fixture.cases.flatMap((c) => (c.known_differences ?? []).filter((d) => d.client === "web").map((d) => `${c.name}:${d.decision}`));
    expect(webMarks).toEqual([]);
  });

  it("runs every scenario without skips", () => {
    expect(fixture.cases).toHaveLength(REQUIRED_SCENARIOS.length);
    for (const c of fixture.cases) {
      expect(c.events.length).toBeGreaterThan(0);
      expect(Object.keys(c.expected.checkpoints).length).toBeGreaterThan(0);
    }
  });

  for (const c of fixture.cases) {
    it(`replays ${c.name}`, () => {
      const { final, checkpoints } = replayCase(c);
      for (const [name, expected] of Object.entries(c.expected.checkpoints)) {
        const got = checkpoints[name];
        expect(got, `checkpoint ${name} was recorded`).toBeDefined();
        expect(Object.keys(got.requests).sort()).toEqual(Object.keys(expected.requests).sort());
        expect(checkpointView(got, expected)).toEqual(expected);
      }
      expect(final.converged).toBe(c.expected.converged);
      expect(final.requests).toEqual(c.expected.requests);
      expect(final.surface_totals).toEqual(c.expected.surface_totals);
      expect(final.totals).toEqual(c.expected.totals);
      expect(final.counts_view).toEqual(c.expected.counts_view);
    });
  }

  it("keeps a dock-owned pipeline with a live direct ask on the tray only", () => {
    const todo: Todo = {
      id: "dock-live", title: "Dock pipeline", created_at: AT, updated_at: AT,
      phase: "working", working: { reason: "running", since: AT },
      role_pipeline: rolePipelineSummary(),
      agents: [{ machine_id: "m1", session_id: "s1", linked_at: AT }],
    };
    const ask: Interaction = { id: "ask-1", machine_id: "m1", session_id: "s1", kind: "question", created_at: AT };
    const project = (interactions: Interaction[]) => {
      const entries = assistantEntries({
        conversation: MAIN, main: MAIN, todos: [todo], sessions: [], interactions,
        plans: {}, feed: [], deferred: {}, lookup: makeSessionLookup([]), now: NOW,
      });
      const waiting = directUserWaiting(entries.needsYou, {});
      const tray = directWaitingCount(waiting, []);
      const dock = rolePipelineDockOwnsCount(todo, rolePipelineHasLiveDirectAsk(todo, interactions, directUserInteraction)) ? 1 : 0;
      return { tray, dock, total: tray + dock };
    };
    expect(project([ask])).toEqual({ tray: 1, dock: 0, total: 1 });
    expect(project([])).toEqual({ tray: 0, dock: 1, total: 1 });
  });

  it("keeps a task-projected no-home pipeline on the tray only and a plain cardless pipeline on the dock", () => {
    const base = {
      id: "dock-projected", title: "Projected pipeline", created_at: AT, updated_at: AT,
      role_pipeline: rolePipelineSummary(),
    };
    const cases: { name: string; todo: Todo }[] = [
      { name: "core decision", todo: { ...base, phase: "needs_you", needs: { kind: "decision" } } },
      { name: "core retry", todo: { ...base, phase: "needs_you", needs: { kind: "retry" } } },
      { name: "needs-you view", todo: { ...base, view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 } } },
      { name: "decision ask", todo: { ...base, ask: { outcome: "decide", verdict: "Choose", asked_at: AT } } },
      { name: "owner delivery", todo: { ...base, phase: "pending_review", supervision: { supervisor: "", state: "user_check" }, delivery: { state: "pr", unblock: "user", gate: "Merge" } } },
    ];
    const project = (todo: Todo, interactions: Interaction[] = []) => {
      const entries = assistantEntries({
        conversation: MAIN, main: MAIN, todos: [todo], sessions: [], interactions,
        plans: {}, feed: [], deferred: {}, lookup: makeSessionLookup([]), now: NOW,
      });
      const waiting = directUserWaiting(entries.needsYou, {});
      const tray = directWaitingCount(waiting, []);
      const dock = rolePipelineDockOwnsCount(todo, rolePipelineHasLiveDirectAsk(todo, interactions, directUserInteraction)) ? 1 : 0;
      return { tray, dock, total: tray + dock };
    };
    for (const { name, todo } of cases) expect(project(todo), name).toEqual({ tray: 1, dock: 0, total: 1 });
    const plain: Todo = { ...base, id: "dock-plain", phase: "working", working: { reason: "running", since: AT } };
    expect(project(plain)).toEqual({ tray: 0, dock: 1, total: 1 });
  });
});
