// To-do write helpers and merge-train fetch kept out of lib/todos.ts so lib/task-write-ack.ts and the
// mutation paths stay off the cold first screen (FIRST_SCREEN_BUDGET).
import { t } from "../i18n";
import { api, credentialOwner, enc } from "./api";
import { invalidateDomainDetailCache } from "./domain-detail-cache";
import { currentHeaders, MANAGER_HEADER, noteItemManager, sameManager } from "./manager-choice";
import { acceptTodoWrite, getState } from "./store";
import { forgetScopedTaskMembership } from "./task-conversation-memberships";
import { invalidateScopedTaskMembership } from "./conversation-task-scope";
import { apiTaskTwin, taskOwnerHeaders } from "./task-twin";
import { normalizeTaskWriteReply } from "./task-write-ack";
import type { TodoWriteDelta } from "./todo-board-wire";
import {
  isPersonalDomainRow,
  personalItemToTodo,
  splitTodoPatchByDomain,
  taskDomainBackboneEnabled,
  type PersonalItemLike,
} from "./todo-domain-wire";
import type { TodoStillRunning } from "./todo-view-wire";
import type { Todo, TodoCreateOptions, TodoImage, TodoMergeTrainResponse, TodoPatch } from "./todos";

/** Fetch read-only same-repo merge-train queue positions; only call when todos_v2 === true (#16433). */
export async function fetchTodoMergeTrain(signal?: AbortSignal): Promise<TodoMergeTrainResponse> {
  // W2-S5c: the task-workspace module twin is byte-equal to the legacy projection (locked by
  // modules_task_workspace_orchestration_test.go); strict pre-handler-only fallback for N-1 hubs.
  const res = await apiTaskTwin<TodoMergeTrainResponse>("/modules/task-workspace/mergetrain", "/todos/mergetrain", {
    headers: currentHeaders(),
    signal,
  });
  return {
    repos: Array.isArray(res?.repos) ? res.repos : [],
    by_todo: res?.by_todo && typeof res.by_todo === "object" ? res.by_todo : {},
  };
}

/** A new to-do; `due` makes it due at a moment or on a day (one made on the calendar, #2029). */
type TodoCreateResponse = { todo?: Todo; state?: string };

/** A 202 receipt is not a created to-do. An older manager may also accept the request while ignoring its new image
 * field; never call that a success or leave its image-less to-do behind (#11084). `domain` names the route the create
 * actually used, so the image-mismatch compensation DELETE goes to the same domain (Core `/tasks` twin or the
 * Personal module item), reusing the same manager/auth request options. */
export async function confirmTodoCreate(
  result: TodoCreateResponse,
  images: TodoCreateOptions["images"],
  request: Parameters<typeof api>[1],
  domain: "task" | "personal" = "task",
): Promise<Todo> {
  if (request?.isAuthContextCurrent && !request.isAuthContextCurrent()) throw new Error("The editor connection changed");
  if (result.state === "pending" || result.state === "unknown") throw new Error(t("lib-todos.create_unconfirmed"));
  const todo = result.todo;
  if (!todo || typeof todo.id !== "string" || !todo.id) throw new Error(t("lib-todos.create_unconfirmed"));
  if (images?.length) {
    const stored = todo.images ?? [];
    const matches = stored.length === images.length && images.every((wanted) => stored.some((image) => image.id === wanted.id && image.mime === wanted.mime));
    if (!matches) {
      try {
        // W2-S5c / PR-W1: the image-less row is rolled back through the created domain. Core uses the canonical
        // /tasks delete twin first with the strict pre-handler /todos fallback; the Personal module deletes its item
        // route directly. The request's manager/auth-context options are reused unchanged.
        const encoded = enc(todo.id);
        if (domain === "personal") {
          await api(`/modules/personal-todos/items/${encoded}`, { ...request, method: "DELETE" });
        } else {
          await apiTaskTwin(`/tasks/${encoded}`, `/todos/${encoded}`, { ...request, method: "DELETE" });
        }
      } catch {
        throw new Error(t("lib-todos.images_cleanup_failed"));
      }
      throw new Error(t("lib-todos.images_not_saved"));
    }
  }
  return todo;
}

/**
 * Confirm a Core `POST /tasks` create whose receipt is the narrow scalar `{ task: TaskWritten }`. The receipt carries
 * no `images` field even when the server persisted them, so before the image-match rollback check the authoritative
 * detail row is read once through the same `/tasks` → `/todos` twin negotiation (same manager/auth scope) and its
 * image metadata merged onto the receipt. A task whose detail genuinely carries none still fails the match and runs
 * the domain compensation DELETE; a detail read that rejects propagates without deleting the task. A rich legacy
 * `{ todo }` reply that already carries images skips the extra read.
 */
export async function confirmCoreTaskCreate(
  result: TodoCreateResponse,
  images: TodoCreateOptions["images"],
  request: Parameters<typeof api>[1],
): Promise<Todo> {
  let todo = result.todo;
  if (images?.length && todo?.id && !todo.images?.length) {
    const encoded = enc(todo.id);
    const detail = await apiTaskTwin<{ task?: { images?: TodoImage[] }; todo?: { images?: TodoImage[] } }>(
      `/tasks/${encoded}`,
      `/todos/${encoded}`,
      { ...request },
    );
    const detailImages = detail.task?.images ?? detail.todo?.images;
    if (Array.isArray(detailImages)) todo = { ...todo, images: detailImages };
  }
  return confirmTodoCreate({ todo }, images, request, "task");
}

/** Whether the strict domain backbone should create through Core `/tasks` (advertised contract or kernel). */
function taskCreateDomainEnabled(): boolean {
  return taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel);
}

/** Fold a Core `{task: TaskWritten}` create reply (or a legacy `{todo}` reply) into the wide Todo cache row. */
function createdTodoFromReply(raw: unknown): Todo | undefined {
  const normalized = normalizeTaskWriteReply(raw);
  if (normalized.todo) return normalized.todo as Todo;
  const legacy = raw as TodoCreateResponse | null;
  return legacy?.todo;
}

export async function createTodo(title: string, notes?: string, due?: { due_at?: string; due_date?: string }, options?: TodoCreateOptions): Promise<Todo> {
  const withImages = Boolean(options?.images?.length);
  const managerHeaders = options?.manager ? { [MANAGER_HEADER]: options.manager } : currentHeaders();
  const headers = withImages ? { ...managerHeaders, "X-Persona-Op-Id": options!.operationId! } : managerHeaders;
  const plan = options?.plan;
  // Domain dispatch (#34745): an explicit domain wins; otherwise a personal plan is personal, and the AI/Agent
  // association default is the Core task domain. Ungated/N-1 hubs use the legacy /todos transport below.
  const domain: "task" | "personal" = options?.domain ?? (plan?.item_type === "personal" ? "personal" : "task");
  const body = {
    title: title.trim(),
    notes: notes?.trim() || undefined,
    ...due,
    ...(plan?.item_type ? { item_type: plan.item_type } : {}),
    ...(plan?.direction_id ? { direction_id: plan.direction_id } : {}),
    ...(plan?.priority ? { priority: plan.priority } : {}),
    ...(withImages ? { images: options!.images } : {}),
  };

  if (domain === "personal") {
    const raw = await api<{ item?: unknown }>(`/modules/personal-todos/items`, { method: "POST", headers, json: body });
    const item = raw?.item as PersonalItemLike | undefined;
    const todo = item ? personalItemToTodo(item, options?.manager) : undefined;
    return confirmTodoCreate({ todo }, options?.images, { headers }, "personal");
  }

  // An explicit task domain (AI/Agent association creates such as LinkTodoDialog) always tries Core /tasks first;
  // the strict pre-handler twin falls back once to /todos on an N-1 hub. The ungated default keeps the legacy
  // transport until the hub advertises the contract.
  if (options?.domain === "task" || taskCreateDomainEnabled()) {
    // Canonical Core create first; a strict pre-handler absence replays the identical create once at /todos. A genuine
    // handler refusal is never replayed.
    const raw = await apiTaskTwin<unknown>("/tasks", "/todos", { method: "POST", headers, json: body });
    const todo = createdTodoFromReply(raw);
    // A narrow Core receipt lacks images; re-read the authoritative detail before the image rollback check.
    return confirmCoreTaskCreate({ todo }, options?.images, { headers });
  }

  // Legacy merged transport for pre-contract hubs.
  const r = await api<TodoCreateResponse>("/todos", { method: "POST", headers, json: body });
  return confirmTodoCreate(r, options?.images, { headers });
}

export function confirmedTodoWrite<T extends TodoWriteDelta & { todo?: Todo }>(reply: T, owner: string, manager?: string): T["todo"] {
  const applied = reply && owner === credentialOwner() && acceptTodoWrite(reply, manager);
  const summary = applied && reply.summary;
  return reply?.todo && summary
    ? { ...reply.todo, view: summary.view, primary_wait: summary.primary_wait, wait: summary.primary_wait }
    : reply?.todo;
}

export async function updateTodo(id: string, patch: TodoPatch, manager?: string): Promise<Todo> {
  return (await updateTodoReply(id, patch, manager)).todo;
}

/** The loaded row a scalar `/tasks` receipt is folded onto, so projection-only fields survive the optimistic update. */
function currentTodoForAck(id: string, manager?: string): Todo | undefined {
  return getState().todos.find((t) => t.id === id && (!manager || sameManager(t.manager, manager)));
}

/**
 * A Core `/tasks/{id}` write first with the strict pre-handler N-1 fallback to `/todos/{id}` (#34278, W2-S5a). `sub`
 * is the item sub-resource suffix (`""` for the item itself, `"/seen"` for the seen route). The task route relays by
 * the request manager selector only (unlike legacy `byTodo`), so the owner header is resolved explicitly from the
 * argument or the list-read stamp. The twin helper is a tiny module whose `api`/`manager-choice` dependencies are
 * already in this module's graph, so a static import keeps the write call synchronously dispatched (the double-click
 * guard asserts the single call within the same act tick).
 */
function taskWriteTwin<T>(
  id: string,
  manager: string | undefined,
  sub: "" | "/seen",
  method: string,
  init: { json?: unknown; signal?: AbortSignal } = {},
): Promise<T> {
  const encoded = enc(id);
  const ownerHeaders = taskOwnerHeaders(encoded, manager);
  return apiTaskTwin<T>(`/tasks/${encoded}${sub}`, `/todos/${encoded}${sub}`, {
    method,
    ...(ownerHeaders ? { headers: ownerHeaders } : {}),
    ...init,
  });
}

/** updateTodo with what the task's Agent still runs when the owner's Done closed it (#25811, lib/still-running.ts). */
export async function updateTodoReply(id: string, patch: TodoPatch, manager?: string): Promise<{ todo: Todo; stillRunning?: TodoStillRunning | null }> {
  const owner = credentialOwner();
  const known = currentTodoForAck(id, manager);
  const domainSplit = splitTodoPatchByDomain(patch as unknown as Record<string, unknown>);

  // Personal-domain rows write through the Personal To-dos module item route. The module owns the day/reminder
  // schedule fields; its `{item}` reply is adapted back to the wide Todo cache shape.
  if (taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel) && isPersonalDomainRow(known)) {
    const headers = manager ? { [MANAGER_HEADER]: manager } : taskOwnerHeaders(enc(id), manager);
    const res = await api<{ item?: PersonalItemLike }>(`/modules/personal-todos/items/${enc(id)}`, {
      method: "PATCH",
      headers,
      json: patch,
    });
    const todo = res.item ? personalItemToTodo(res.item, manager ?? known?.manager) : known;
    // The module replies with the full item (no board count delta); callers fold the returned row and refresh.
    return { todo: todo as Todo };
  }

  // Core path: never forward personal-only schedule scalars (`due_date`, `remind_at`) into PATCH /tasks/{id}. Those
  // keys are split out; the legacy /todos twin below still accepts the full patch for N-1 hubs.
  const corePatch = taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel)
    ? domainSplit.core as TodoPatch
    : patch;
  const raw = await taskWriteTwin<unknown>(id, manager, "", "PATCH", { json: corePatch });
  // The requested done transition drives invalidation of done_by/done_reason/start_error/cancellation in the narrow
  // scalar receipt (W2-S5b review P2). Other patches carry no lifecycle transition.
  const r = normalizeTaskWriteReply(raw, known, corePatch.done === undefined ? undefined : { done: corePatch.done });
  // A successful PATCH always commits a row: the scalar receipt folds one and the legacy reply carries `todo`.
  const todo = confirmedTodoWrite(r, owner, manager);
  // The web patch type does not expose every tool-owned relation field, but a caller may relay an explicit
  // conversation_id move/clear. The scalar Core receipt cannot prove the cleared value, so invalidate now using the
  // relations still named by the known row and the requested target.
  if (owner === credentialOwner() && Object.prototype.hasOwnProperty.call(patch, "conversation_id")) {
    const requested = (patch as { conversation_id?: string | null }).conversation_id?.trim();
    const keep = [
      known?.origin,
      known?.supervision?.supervisor,
      known?.effective_direction_id,
      known?.direction_id,
      requested,
    ].filter((cid): cid is string => Boolean(cid));
    invalidateScopedTaskMembership(id, keep);
  }
  if (owner === credentialOwner() && Object.prototype.hasOwnProperty.call(patch, "direction_id")) {
    const requested = (patch as { direction_id?: string | null }).direction_id?.trim() || "";
    const retained = new Set(
      [known?.origin, known?.conversation_id, known?.supervision?.supervisor, requested]
        .map((cid) => cid?.trim())
        .filter((cid): cid is string => Boolean(cid)),
    );
    const removed = [known?.effective_direction_id, known?.direction_id]
      .map((cid) => cid?.trim())
      .filter((cid): cid is string => typeof cid === "string" && cid.length > 0 && !retained.has(cid));
    if (removed.length) forgetScopedTaskMembership(id, removed);
  }
  // The write may change projections that do not move `updated_at`; drop the enriched detail before the next read.
  invalidateDomainDetailCache(id);
  return { todo: todo as Todo, stillRunning: r?.still_running };
}

/** Clears `seen_at` and persists server-side `AutoSeenUndone` anti-rebound protection (#14658, #16100). */
export async function unseeTodo(id: string, manager?: string): Promise<Todo | undefined> {
  const owner = credentialOwner();
  const raw = await taskWriteTwin<unknown>(id, manager, "/seen", "DELETE");
  const r = normalizeTaskWriteReply(raw, currentTodoForAck(id, manager));
  const todo = confirmedTodoWrite(r, owner, manager);
  invalidateDomainDetailCache(id);
  return todo;
}

export async function deleteTodo(id: string, manager?: string): Promise<void> {
  const owner = credentialOwner();
  const reply = await taskWriteTwin<TodoWriteDelta & { ok: boolean }>(id, manager, "", "DELETE");
  if (owner !== credentialOwner()) return;
  forgetScopedTaskMembership(id);
  if (reply) acceptTodoWrite(reply, manager);
  invalidateDomainDetailCache(id);
  noteItemManager(`/todos/${encodeURIComponent(id)}`, undefined);
}
