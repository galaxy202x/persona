// Wire types for the external source bindings and policies endpoints.
import { api, ApiError, credentialOwner, enc, onCredentialChange } from "../../lib/api";
import type { LeaderInfo } from "../../lib/direction-names";
import type {
  Direction,
  DirectionAgent,
  DirectionCounts,
  DirectionFiledSession,
  DirectionTask,
  DirectionTaskState,
  DirectionTree,
} from "../../lib/direction-tree";
import { defaultManager, onDefaultManager, sameManager } from "../../lib/manager-choice";
import { currentRoster } from "../../lib/managers";
import { bindScopedAssistant, currentAssistant, ownedAssistant } from "../../lib/scoped-assistant-api";
import { ScopedTreeFence, type ScopedTreeEnv } from "./direction-fence";
import { onHubEvent } from "../../lib/store";
import { taskDetailToTodoRow } from "../../lib/todo-domain-wire";
import type { TodoWaitKind } from "../../lib/todo-wait-wire";
import type { Todo } from "../../lib/todos";
import type { TaskDetailRow } from "../tasks/types";

export interface ExternalNode {
  kind: string;
  id: string;
}

export interface ExternalRef {
  provider: string;
  channel?: string;
  container?: ExternalNode;
  item?: ExternalNode;
}

export type TargetKind = "direction" | "todo";
export type ExternalTargetStatus = "open" | "completed" | "cancelled";
export type ForwardMode = "off" | "realtime" | "digest" | "on_demand";
export type ActionRole = "owner" | "fyi";
export type NewItemPolicy = "ask_owner" | "auto_todo";
export type PreFilterField = "kinds" | "keywords" | "mentions" | "senders";
export type PreFilter = Partial<Record<PreFilterField, string[]>>;

export interface ExternalPolicy {
  mode?: ForwardMode;
  digest_interval_minutes?: number;
  delivery_route?: "auto" | "agent_if_live" | "supervisor_first";
  action_role?: ActionRole;
  new_item_policy?: NewItemPolicy;
  pre_filter?: PreFilter;
}

export interface ExternalTarget {
  target_kind: TargetKind;
  target_id: string;
}

export interface BindingInput extends ExternalTarget {
  external_ref: ExternalRef;
  policy: ExternalPolicy;
}

export interface ExternalBinding extends BindingInput {
  id: string;
}

export type BindingMatch = ExternalTarget & {
  external_ref: ExternalRef;
  target_title?: string;
  target_done?: boolean;
  target_status?: ExternalTargetStatus;
} & (
  | { source: "explicit"; binding_id: string }
  | { source: "repository_link"; repository_role: "delivery" | "reference" }
);

export interface ExternalSummaryPage {
  limit: number;
  offset: number;
  total: number;
  has_more: boolean;
}

export interface ExternalSummaryWindow {
  limit: number;
  offset?: number;
}

export interface ExternalBindingSummary {
  bindings: BindingMatch[];
  omitted_done_count?: number;
  total_count?: number;
  done_only_supported?: boolean;
  page?: ExternalSummaryPage;
}

export interface NormalizedBindingSummary {
  bindings: BindingMatch[];
  omittedDoneCount: number;
  totalCount: number;
  hasServerCounts: boolean;
  doneOnlySupported: boolean;
  page?: ExternalSummaryPage;
  rawCount: number;
  nextOffset: number;
}

type LookupMatch = BindingMatch | (ExternalTarget & { external_ref: ExternalRef; source: "lark_topic" });

export type PolicySource = "default" | "channel" | "container" | "item" | "binding";
export interface PolicyOrigin {
  source: PolicySource;
  external_ref?: ExternalRef;
  binding_id?: string;
}

export interface PolicyBaseline {
  policy: ExternalPolicy;
  provenance: Partial<Record<keyof ExternalPolicy, PolicyOrigin>>;
}

export interface EffectivePolicy extends PolicyBaseline {
  external_ref: ExternalRef;
}

export interface ExternalScopedPolicy {
  external_ref: ExternalRef;
  policy: ExternalPolicy;
}

export interface ExternalPolicyBatchReadResponse {
  policies: ExternalScopedPolicy[];
}

export const EXTERNAL_POLICY_BATCH_MAX = 100;

const BINDINGS = "/assistant/external-source-bindings";
const POLICIES = "/assistant/external-source-policies";

const batchPolicyUnsupportedSessions = new Set<string>();
onCredentialChange(() => batchPolicyUnsupportedSessions.clear());
onHubEvent("hello", () => batchPolicyUnsupportedSessions.clear());

/** Resets remembered batch-policy fallback state (primarily for tests). */
export function resetExternalPolicyBatchSupport() {
  batchPolicyUnsupportedSessions.clear();
}

function batchPolicySessionKey(manager: string): string {
  return `${globalThis.location?.origin ?? ""}|${credentialOwner()}|${manager}`;
}

function externalRefCanonicalKey(ref: ExternalRef): string {
  return JSON.stringify([
    ref.provider,
    ref.channel ?? "",
    ref.container?.kind ?? "",
    ref.container?.id ?? "",
    ref.item?.kind ?? "",
    ref.item?.id ?? "",
  ]);
}

function externalClient(
  manager: string | undefined,
  family: "bindings" | "policies" | "policies-batch" | "directions" | "direction-task" | "direction-tree",
) {
  return bindScopedAssistant(manager ? ownedAssistant(manager) : currentAssistant, { kind: "external-sources", id: family });
}

function withQuery(path: string, params: Record<string, string | undefined>) {
  const query = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined) query.set(key, value);
  }
  return query.size ? `${path}?${query}` : path;
}

export function isExternalSourcesUnsupported(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 &&
    (!error.isJson || !error.code || error.code === "not_found");
}

/** Whether a hub does not implement POST /assistant/external-source-policies/batch yet. */
export function isBatchPolicyUnsupported(error: unknown): boolean {
  return error instanceof ApiError && (
    error.status === 405 ||
    error.status === 501 ||
    (error.status === 404 && (!error.isJson || !error.code || error.code === "not_found"))
  );
}

export function listExternalBindings(
  manager: string,
  filter: Partial<ExternalTarget & { provider: string; external_ref: ExternalRef }>,
  signal?: AbortSignal,
) {
  const client = externalClient(manager, "bindings");
  return client.read<{ bindings: ExternalBinding[] }>(withQuery(BINDINGS, {
    ...filter, external_ref: filter.external_ref ? JSON.stringify(filter.external_ref) : undefined,
  }), { signal });
}

export function saveExternalBinding(manager: string, input: BindingInput, id?: string) {
  const client = externalClient(manager, "bindings");
  return client.request<ExternalBinding>(id ? `${BINDINGS}/${enc(id)}` : BINDINGS, {
    method: id ? "PUT" : "POST", json: input,
  });
}

export function deleteExternalBinding(manager: string, id: string) {
  const client = externalClient(manager, "bindings");
  return client.request<void>(`${BINDINGS}/${enc(id)}`, { method: "DELETE" });
}

export function lookupExternalBindings(manager: string, ref: ExternalRef, signal?: AbortSignal) {
  const client = externalClient(manager, "bindings");
  return client.read<{ path: ExternalRef[]; matches: LookupMatch[] }>(
    withQuery(`${BINDINGS}/lookup`, { external_ref: JSON.stringify(ref) }),
    { signal },
  );
}

function summaryRepoKey(binding: BindingMatch): string {
  const { external_ref: ref, target_kind: kind, target_id: id } = binding;
  return JSON.stringify([
    ref.provider,
    ref.channel ?? "",
    ref.container?.kind ?? "",
    ref.container?.id ?? "",
    ref.item?.kind ?? "",
    ref.item?.id ?? "",
    kind,
    id,
  ]);
}

export function externalBindingSummaryKey(binding: BindingMatch): string {
  return binding.source === "explicit" ? `explicit:${binding.binding_id}` : `repo:${summaryRepoKey(binding)}`;
}

export function externalTargetStatus(binding: BindingMatch): ExternalTargetStatus | "unknown" | undefined {
  switch (binding.target_status) {
    case "open":
    case "completed":
    case "cancelled": return binding.target_status;
    case undefined: return binding.target_done ? "completed" : undefined;
    default: return "unknown";
  }
}

function normalizeSummaryPage(raw?: ExternalSummaryPage): ExternalSummaryPage | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const { limit, offset, total, has_more: hasMore } = raw;
  if (
    typeof limit !== "number" || !Number.isFinite(limit) || limit <= 0 ||
    typeof offset !== "number" || !Number.isFinite(offset) || offset < 0 ||
    typeof total !== "number" || !Number.isFinite(total) || total < 0 ||
    typeof hasMore !== "boolean"
  ) {
    return undefined;
  }
  return {
    limit: Math.floor(limit),
    offset: Math.floor(offset),
    total: Math.floor(total),
    has_more: hasMore,
  };
}

/**
 * Deduplicates binding matches across pages or snapshots, keeping explicit bindings distinct by `binding_id`
 * and preferring `delivery` over `reference` for identical `(external_ref, target_kind, target_id)` repository links.
 */
export function dedupeExternalBindings(rawBindings: readonly BindingMatch[]): BindingMatch[] {
  const bindings: BindingMatch[] = [];
  const seenExplicit = new Set<string>();
  const repoIndex = new Map<string, number>();

  for (const binding of rawBindings) {
    if (binding.source === "explicit") {
      if (seenExplicit.has(binding.binding_id)) continue;
      seenExplicit.add(binding.binding_id);
      bindings.push(binding);
      continue;
    }
    const key = summaryRepoKey(binding);
    const existingIndex = repoIndex.get(key);
    if (existingIndex === undefined) {
      repoIndex.set(key, bindings.length);
      bindings.push(binding);
      continue;
    }
    const existing = bindings[existingIndex];
    if (existing.source === "repository_link" && existing.repository_role !== "delivery" && binding.repository_role === "delivery") {
      bindings[existingIndex] = {
        ...binding,
        target_title: binding.target_title?.trim() ? binding.target_title : existing.target_title,
        target_done: binding.target_done ?? existing.target_done,
        target_status: binding.target_status ?? existing.target_status,
      };
    }
  }
  return bindings;
}

/**
 * Deduplicates repository-link projections for the same `(external_ref, target_kind, target_id)` (preferring
 * `delivery` over `reference`, keeping distinct targets and explicit bindings separate) and normalizes optional
 * summary counters and pagination metadata so older hubs without the new fields degrade cleanly.
 */
export function normalizeExternalBindingSummary(raw?: ExternalBindingSummary): NormalizedBindingSummary {
  const rawBindings = Array.isArray(raw?.bindings) ? raw.bindings : [];
  const bindings = dedupeExternalBindings(rawBindings);
  const page = normalizeSummaryPage(raw?.page);

  const omittedDoneCount = typeof raw?.omitted_done_count === "number" && Number.isFinite(raw.omitted_done_count) && raw.omitted_done_count > 0
    ? Math.floor(raw.omitted_done_count)
    : 0;
  const serverTotal = typeof raw?.total_count === "number" && Number.isFinite(raw.total_count) && raw.total_count >= 0
    ? Math.floor(raw.total_count)
    : undefined;
  const hasServerCounts = page !== undefined || serverTotal !== undefined || raw?.omitted_done_count !== undefined;
  const totalCount = page
    ? page.total
    : serverTotal !== undefined && bindings.length === rawBindings.length
      ? serverTotal
      : bindings.length;

  return {
    bindings,
    omittedDoneCount,
    totalCount,
    hasServerCounts,
    doneOnlySupported: raw?.done_only_supported === true,
    page,
    rawCount: rawBindings.length,
    nextOffset: page ? page.offset + rawBindings.length : bindings.length,
  };
}

export function externalBindingSummary(
  manager: string,
  provider?: string,
  channel?: string,
  signal?: AbortSignal,
  range: "active" | "all" | "finished" = "active",
  window?: ExternalSummaryWindow,
) {
  const client = externalClient(manager, "bindings");
  return client.read<ExternalBindingSummary>(withQuery(`${BINDINGS}/summary`, {
    provider,
    channel,
    include_done: range === "all" ? "true" : undefined,
    done_only: range === "finished" ? "true" : undefined,
    limit: window ? String(window.limit) : undefined,
    offset: window ? String(window.offset ?? 0) : undefined,
  }), { signal });
}

/** Fetch finished work on demand. Older summary routes only offer their combined list. */
export async function externalFinishedBindingSummary(
  manager: string,
  provider?: string,
  channel?: string,
  signal?: AbortSignal,
  doneOnlySupported = true,
  window?: ExternalSummaryWindow,
) {
  if (doneOnlySupported) {
    const finished = await externalBindingSummary(manager, provider, channel, signal, "finished", window);
    if (finished.done_only_supported === true) return normalizeExternalBindingSummary(finished);
  }
  const summary = normalizeExternalBindingSummary(await externalBindingSummary(manager, provider, channel, signal, "all"));
  const bindings = summary.bindings.filter((binding) => {
    const status = externalTargetStatus(binding);
    return status === "completed" || status === "cancelled";
  });
  return { ...summary, bindings, totalCount: bindings.length, page: undefined, rawCount: bindings.length, nextOffset: bindings.length };
}

export function readExternalPolicy(manager: string, ref: ExternalRef, signal?: AbortSignal) {
  const client = externalClient(manager, "policies");
  return client.read<ExternalScopedPolicy>(withQuery(POLICIES, { external_ref: JSON.stringify(ref) }), { signal });
}

async function readExternalPoliciesFallback(
  manager: string,
  refs: readonly ExternalRef[],
  signal?: AbortSignal,
): Promise<ExternalPolicyBatchReadResponse> {
  const settled = await Promise.allSettled(refs.map((ref) => readExternalPolicy(manager, ref, signal)));
  signal?.throwIfAborted();
  const policies: ExternalScopedPolicy[] = [];
  let firstError: unknown;
  for (let i = 0; i < settled.length; i += 1) {
    const result = settled[i]!;
    if (result.status === "fulfilled") {
      policies.push({
        external_ref: result.value?.external_ref ?? refs[i]!,
        policy: result.value?.policy ?? {},
      });
    } else if (firstError === undefined) {
      firstError = result.reason;
    }
  }
  if (policies.length === 0 && firstError !== undefined) throw firstError;
  return { policies };
}

/**
 * Reads sparse external-source policies for multiple refs using POST /assistant/external-source-policies/batch
 * (chunked to 100 refs per request). Silently falls back to per-ref GET requests when talking to an older hub
 * (HTTP 404/405/501) and remembers the fallback for the current hub session.
 */
export async function readExternalPoliciesBatch(
  manager: string,
  refs: readonly ExternalRef[],
  signal?: AbortSignal,
): Promise<ExternalPolicyBatchReadResponse> {
  const uniqueRefs: ExternalRef[] = [];
  const seen = new Set<string>();
  for (const ref of refs) {
    const key = externalRefCanonicalKey(ref);
    if (!seen.has(key)) {
      seen.add(key);
      uniqueRefs.push(ref);
    }
  }
  if (uniqueRefs.length === 0) return { policies: [] };
  signal?.throwIfAborted();

  const sessionKey = batchPolicySessionKey(manager);
  if (batchPolicyUnsupportedSessions.has(sessionKey)) {
    return readExternalPoliciesFallback(manager, uniqueRefs, signal);
  }

  const client = externalClient(manager, "policies-batch");
  const policies: ExternalScopedPolicy[] = [];
  for (let offset = 0; offset < uniqueRefs.length; offset += EXTERNAL_POLICY_BATCH_MAX) {
    signal?.throwIfAborted();
    const chunk = uniqueRefs.slice(offset, offset + EXTERNAL_POLICY_BATCH_MAX);
    try {
      const response = await client.request<ExternalPolicyBatchReadResponse>(`${POLICIES}/batch`, {
        method: "POST",
        json: { external_refs: chunk },
        signal,
      });
      if (!response || !Array.isArray(response.policies)) {
        return readExternalPoliciesFallback(manager, uniqueRefs, signal);
      }
      policies.push(...response.policies);
    } catch (error) {
      if (isBatchPolicyUnsupported(error)) {
        batchPolicyUnsupportedSessions.add(sessionKey);
        return readExternalPoliciesFallback(manager, uniqueRefs, signal);
      }
      throw error;
    }
  }
  return { policies };
}

export function saveExternalPolicy(manager: string, ref: ExternalRef, policy: ExternalPolicy) {
  const client = externalClient(manager, "policies");
  return client.request<ExternalScopedPolicy>(withQuery(POLICIES, { external_ref: JSON.stringify(ref) }), {
    method: "PUT", json: policy,
  });
}

export function effectiveExternalPolicy(manager: string, ref: ExternalRef, signal?: AbortSignal, bindingId?: string) {
  const client = externalClient(manager, "policies");
  return client.read<EffectivePolicy>(withQuery(`${POLICIES}/effective`, {
    external_ref: JSON.stringify(ref), binding_id: bindingId,
  }), { signal });
}

export interface DirectionProgressSnapshot {
  reached?: string;
  doing?: string;
  needs_you?: string;
  links?: string[];
  at?: string;
}

/** Wire fields returned by GET /api/v1/assistant/leaders (server/internal/assistant/directions.go leaderView). */
export interface ExternalDirectionInfo extends LeaderInfo {
  notes?: string;
  notes_at?: string | null;
  progress?: DirectionProgressSnapshot | null;
}

export async function readExternalDirections(
  manager: string | undefined,
  signal?: AbortSignal,
  fresh = true,
): Promise<ExternalDirectionInfo[]> {
  const owner = credentialOwner();
  const client = externalClient(manager, "directions");
  const result = await client.read<{ leaders: ExternalDirectionInfo[] }>("/assistant/leaders", { signal, fresh });
  if (signal?.aborted || owner !== credentialOwner()) {
    throw new DOMException("aborted", "AbortError");
  }
  return result.leaders ?? [];
}

/**
 * Reads at most one task detail for the direction summary's primary needs-you candidate.
 * Always passes `fresh: true` so a new visit never reuses an in-flight read left behind by an earlier visit.
 */
export async function readDirectionTaskDetail(
  manager: string | undefined,
  taskId: string,
  signal?: AbortSignal,
): Promise<{ todo: Todo | null; notFound?: boolean }> {
  const owner = credentialOwner();
  const client = externalClient(manager, "direction-task");
  try {
    const result = await client.read<{ task?: TaskDetailRow | null }>(`/tasks/${enc(taskId)}`, { signal, fresh: true });
    if (signal?.aborted || owner !== credentialOwner()) {
      throw new DOMException("aborted", "AbortError");
    }
    if (!result?.task) return { todo: null };
    const row = taskDetailToTodoRow(result.task);
    if (!row || row.id !== taskId) return { todo: null };
    if (manager && row.manager && !sameManager(row.manager, manager)) return { todo: null };
    return { todo: row.manager || !manager ? row : { ...row, manager } };
  } catch (error) {
    if (error instanceof ApiError && error.status === 404 && error.code === "task_not_found") {
      return { todo: null, notFound: true };
    }
    throw error;
  }
}

// -- Scoped direction tree reads bound to (credentialOwner, manager, generation, seq) --

const SCOPED_TREE_PATH = "/assistant/directions/tree";
const VALID_TREE_STATES = new Set<DirectionTaskState>([
  "needs_you",
  "review",
  "stuck",
  "working",
  "waiting",
  "planned",
  "queued",
]);

function scopedDirectionTreePath(): string {
  try {
    return localStorage.getItem("persona.sidebar-conversation-tree") === "0"
      ? SCOPED_TREE_PATH
      : `${SCOPED_TREE_PATH}?conversation_homes=1`;
  } catch {
    return `${SCOPED_TREE_PATH}?conversation_homes=1`;
  }
}

const scopedTreeFence = new ScopedTreeFence();

function invalidateScopedDirectionTrees() {
  scopedTreeFence.invalidate();
}

onCredentialChange(invalidateScopedDirectionTrees);
onDefaultManager(invalidateScopedDirectionTrees);

/** Resets scoped direction tree generation and sequence tracking (primarily for tests). */
export function resetScopedDirectionTrees() {
  invalidateScopedDirectionTrees();
}

export function hasActiveTreeAgent(agents: readonly DirectionAgent[] | undefined): boolean {
  if (!agents?.length) return false;
  return agents.some((agent) => agent.state === "working" || hasActiveTreeAgent(agent.children));
}

function validScopedAgent(raw: unknown): raw is DirectionAgent {
  return Boolean(raw) && typeof (raw as DirectionAgent).machine_id === "string" && typeof (raw as DirectionAgent).session_id === "string";
}

function normalizeScopedAgent(raw: DirectionAgent): DirectionAgent {
  return {
    ...raw,
    title: raw.title ?? "",
    state: raw.state ?? "",
    children: Array.isArray(raw.children) ? raw.children.filter(validScopedAgent).map(normalizeScopedAgent) : [],
  };
}

function normalizeScopedSession(raw: unknown): DirectionFiledSession | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const r = raw as Partial<Record<keyof DirectionFiledSession, unknown>>;
  if (typeof r.machine_id !== "string" || !r.machine_id || typeof r.session_id !== "string" || !r.session_id) return undefined;
  const at = typeof r.at === "string" && r.at ? r.at : undefined;
  const agent = typeof r.agent === "string" && r.agent ? r.agent : undefined;
  return {
    machine_id: r.machine_id,
    session_id: r.session_id,
    title: typeof r.title === "string" ? r.title : "",
    ...(agent ? { agent } : {}),
    ...(r.assistant === true ? { assistant: true } : {}),
    source: typeof r.source === "string" ? r.source : "",
    ...(at ? { at } : {}),
    state: typeof r.state === "string" ? r.state : "",
  };
}

function normalizeScopedCounts(raw: unknown): DirectionCounts {
  const c = (raw ?? {}) as Partial<Record<keyof DirectionCounts, unknown>>;
  const n = (v: unknown) => (typeof v === "number" && Number.isFinite(v) ? v : 0);
  const user_check = n(c.user_check);
  const waiting = n(c.waiting);
  return {
    working: n(c.working),
    needs_you: n(c.needs_you),
    stuck: n(c.stuck),
    review: n(c.review),
    ...(user_check > 0 ? { user_check } : {}),
    ...(waiting > 0 ? { waiting } : {}),
    planned: n(c.planned),
  };
}

function normalizeScopedDirectionTree(raw: unknown): DirectionTree | null {
  const wire = raw as { directions?: unknown } | null;
  if (!Array.isArray(wire?.directions)) return null;
  const directions: Direction[] = wire.directions
    .filter((d): d is Direction => Boolean(d) && typeof (d as Direction).id === "string" && Boolean((d as Direction).id))
    .map((d) => {
      const counts = normalizeScopedCounts(d.counts);
      const sessions = Array.isArray(d.sessions)
        ? d.sessions.map(normalizeScopedSession).filter((s): s is DirectionFiledSession => s !== undefined)
        : [];
      const tasks: DirectionTask[] = (Array.isArray(d.tasks) ? d.tasks : [])
        .filter((td): td is DirectionTask => Boolean(td) && typeof (td as DirectionTask).id === "string")
        .map((td) => {
          const state: DirectionTaskState =
            td.state === "planned" && (td as { reason?: unknown }).reason === "queued"
              ? "queued"
              : VALID_TREE_STATES.has(td.state)
                ? td.state
                : "working";
          const wait_kind =
            state === "waiting" && typeof td.wait_kind === "string" && td.wait_kind
              ? (td.wait_kind as TodoWaitKind)
              : undefined;
          return {
            id: td.id,
            title: td.title ?? "",
            state,
            ...(wait_kind ? { wait_kind } : {}),
            agents: (Array.isArray(td.agents) ? td.agents : []).filter(validScopedAgent).map(normalizeScopedAgent),
          };
        });
      // Strictly preserve the hub's live `running` flag; never treat task state `working` as active execution.
      const running =
        typeof d.running === "boolean"
          ? d.running
          : tasks.some((td) => hasActiveTreeAgent(td.agents)) || sessions.some((s) => s.state === "working");
      return {
        id: d.id,
        name: typeof d.name === "string" ? d.name : "",
        ...(d.secretary ? { secretary: true } : {}),
        counts,
        running,
        tasks,
        ...(sessions.length > 0 ? { sessions } : {}),
      };
    });
  return { directions };
}

export interface ScopedDirectionTreeSnapshot {
  readonly owner: string;
  readonly manager: string;
  readonly generation: number;
  readonly seq: number;
  readonly tree: DirectionTree | null;
}

export type ScopedDirectionTreeRead =
  | { status: "stale" }
  | { status: "ready"; snapshot: ScopedDirectionTreeSnapshot; tree: DirectionTree }
  | { status: "unavailable"; snapshot: ScopedDirectionTreeSnapshot };

/**
 * Reads GET /api/v1/assistant/directions/tree bound to `(credentialOwner, manager, generation, seq)`.
 * Any scope switch (identity, default manager, explicit manager) or newer sequence discards late responses
 * even across route remounts.
 */
export async function readScopedDirectionTree(
  manager: string | undefined,
  signal?: AbortSignal,
): Promise<ScopedDirectionTreeRead> {
  const owner = credentialOwner();
  const path = scopedDirectionTreePath();
  const initialRoster = currentRoster();
  const explicit = Boolean(manager);
  const targetManager = manager ?? initialRoster?.default ?? defaultManager();
  const handle = scopedTreeFence.begin(owner, targetManager, explicit);
  const env = (): ScopedTreeEnv => ({
    owner: credentialOwner(),
    defaultManager: currentRoster()?.default ?? defaultManager(),
    aborted: Boolean(signal?.aborted),
  });

  try {
    const useScopedClient = initialRoster !== null || explicit;
    const raw = useScopedClient
      ? await externalClient(manager, "direction-tree").read<unknown>(path, { signal, fresh: true })
      : await api<unknown>(path, { signal, dedupe: false });
    if (!scopedTreeFence.isCurrent(handle, env())) return { status: "stale" };
    if (!useScopedClient) {
      const settledRoster = currentRoster();
      if (settledRoster && settledRoster.default !== targetManager) return { status: "stale" };
    }
    if (!scopedTreeFence.accept(handle, env())) return { status: "stale" };
    const tree = normalizeScopedDirectionTree(raw);
    const snapshot: ScopedDirectionTreeSnapshot = {
      owner: handle.owner,
      manager: targetManager,
      generation: handle.generation,
      seq: handle.seq,
      tree,
    };
    return tree ? { status: "ready", snapshot, tree } : { status: "unavailable", snapshot };
  } catch {
    if (!scopedTreeFence.isCurrent(handle, env())) return { status: "stale" };
    return {
      status: "unavailable",
      snapshot: { owner: handle.owner, manager: targetManager, generation: handle.generation, seq: handle.seq, tree: null },
    };
  }
}
