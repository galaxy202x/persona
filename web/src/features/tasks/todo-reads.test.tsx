// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Todo, TodoDecisionLaterReceipt } from "../../lib/todos";

vi.hoisted(() => {
  window.matchMedia = ((media: string) => ({
    matches: false, media, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});
const launch = vi.hoisted(() => vi.fn());
vi.mock("../../lib/new-agent", async (original) => ({
  // a new agent for a to-do starts in New Agent itself (#26246): what it was asked to open with
  ...(await original<typeof import("../../lib/new-agent")>()), openNewAgent: launch,
}));

import { t } from "../../i18n";
import { getToken, setToken } from "../../lib/api";
import { resetManagerChoice } from "../../lib/manager-choice";
import { getState, putTodo, refreshTodos, reset, todosPushed } from "../../lib/store";
import { taskSummaryToTodo } from "../../lib/todo-domain-wire";
import type { TaskSummary } from "./types";
import { HandoverDialog } from "./HandoverDialog";
import { todoWithDetail, useTodoDetail, useTodoSearchNotes } from "./todo-reads";
import { checklist, reportText } from "../../lib/supervision-more";
import { todoReadsChanged } from "../../lib/todo-read-changes";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-12-01T08:00:00Z";
const projected: Todo = {
  id: "task-1", manager: "release-manager", title: "Check the release",
  created_at: at, updated_at: at, notes_preview: "Review the build output",
  brief: { request: { at, text: "Check the release" } },
  supervision: { supervisor: "main", state: "pending_review", reviews: [] },
};
const fullNotes = "Review the build output\n\nInclude the packaging regression.";
const detailURL = "/api/v1/todos/task-1";
const listURL = "/api/v1/todos?closed_limit=20&fields=list";
const legacySearchURL = "/api/v1/todos?closed_limit=50";
const searchURL = `${legacySearchURL}&fields=notes`;
const machine = { id: "release-computer", name: "Release computer", online: true };
let row: Todo;
let full: Todo;
let host: HTMLDivElement;
let root: Root;
let holdDetail: Promise<Response> | undefined;
let holdSearch: Promise<Response> | undefined;
let detailStatus = 200;
const listRevision = "r1";
const etag = 'W/"same-projection"';
const getCalls = (url: string) => vi.mocked(fetch).mock.calls.filter(([path, init]) =>
  path === url && (!init?.method || init.method === "GET"));
const detail = () => host.querySelector<HTMLElement>("[aria-busy]")!;

function DetailProbe({ manager }: { manager?: string }) {
  const read = useTodoDetail(projected.id, manager);
  return (
    <div aria-busy={read.loading}>
      {read.data?.notes}
      {read.error != null && <button type="button" onClick={read.retry}>{t("todos.retry")}</button>}
    </div>
  );
}
const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent?.trim() === label)!;

function deferred() {
  let resolve!: (value: Response) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<Response>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

const show = (content: ReactNode) => act(async () => root.render(content));
beforeEach(() => {
  reset();
  resetManagerChoice();
  launch.mockClear();
  row = projected;
  full = {
    ...projected, notes: fullNotes,
    brief: { ...projected.brief, id: "brief-1", goal: "Inspect all release checks", started_by: "owner", created_at: at },
    supervision: { ...projected.supervision!, done_when: ["Installer opens"], reviews: [
      { at, verdict: "rework", checks: [{ criterion: "Installer opens", met: true, evidence: "Opened on a clean system" }] },
    ] },
  };
  holdDetail = holdSearch = undefined;
  detailStatus = 200;
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const headers = new Headers(init?.headers);
    if (url === "/api/v1/todos/revision") {
      return headers.get("If-None-Match") === listRevision ? new Response(null, { status: 304 }) : Response.json({ revision: listRevision });
    }
    if (url === listURL) {
      const tag = headers.get("If-None-Match");
      const validators = { ETag: etag, "X-Persona-Todos-Revision": listRevision };
      return tag === etag ? new Response(null, { status: 304, headers: validators }) : Response.json({ todos: [row] }, { headers: validators });
    }
    if (url === searchURL) {
      const { id, manager, notes } = full;
      return holdSearch ?? Response.json({ todos: [{ id, manager, notes }] });
    }
    if (url === legacySearchURL) return Response.json({ todos: [full] });
    if (url === detailURL) {
      return holdDetail ?? (detailStatus === 200 ? Response.json({ todo: full }) : Response.json({ error: "Detail unavailable" }, { status: detailStatus }));
    }
    return Response.json(url.endsWith("/launchers") ? { launchers: [] } : {});
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

it.each([
  { loading: true },
  { loading: false, error: new Error("Detail unavailable") },
])("uses newer supervision during an unsettled detail read ($loading)", (snapshot) => {
  const reviewedAt = "2026-12-01T08:01:00Z";
  const reportedAt = "2026-12-01T08:02:00Z";
  const previous = {
    at: reviewedAt, verdict: "needs_user" as const, reason: "Previous summary",
    options: [{ label: "Use the signed installer" }],
    checks: [{ criterion: "Installer opens", met: false, evidence: "Tested the unsigned installer" }],
  };
  const artifact = { kind: "url" as const, url: "https://example.com/installer", stale: true };
  const detailTodo: Todo = {
    ...full, updated_at: reviewedAt,
    supervision: {
      ...full.supervision!, expect_minutes: 20,
      progress: { kind: "progress", at: reviewedAt, text: "Previous report", detail: "Previous full report" },
      criteria: [{ criterion: "Installer opens", state: "pending", evidence: "Opened on a clean system", artifacts: [artifact] }],
      reviews: [...full.supervision!.reviews!, previous],
    },
  };
  const projectedReview = {
    at: reviewedAt, verdict: "needs_user" as const, reason: "Updated summary",
    checks: [{ criterion: "Installer opens", met: true }],
  };
  const finalReview = { at: reportedAt, verdict: "rework" as const };
  const newerRow: Todo = {
    ...row, updated_at: reportedAt,
    supervision: {
      ...row.supervision!, round: 2, done_when: ["Installer opens", "Signature is valid"],
      criteria: [{ criterion: "Installer opens", state: "met" }, { criterion: "Signature is valid", state: "pending" }],
      progress: { kind: "progress", at: reportedAt, text: "Signed build is ready", step: 2, steps: 3 },
      reviews: [projectedReview, finalReview],
    },
  };

  const merged = todoWithDetail(newerRow, { ...snapshot, data: detailTodo });
  expect(merged.supervision?.progress).toEqual(newerRow.supervision!.progress);
  expect(merged.supervision).toMatchObject({
    expect_minutes: 20,
    round: 2,
    done_when: newerRow.supervision!.done_when,
    criteria: [
      { criterion: "Installer opens", state: "met", evidence: "Opened on a clean system", artifacts: [{ ...artifact, stale: false }] },
      { criterion: "Signature is valid", state: "pending" },
    ],
    reviews: [
      full.supervision!.reviews![0],
      {
        ...previous, ...projectedReview,
        checks: [{ ...previous.checks[0], ...projectedReview.checks[0] }],
      },
      finalReview,
    ],
  });
  expect(reportText(merged.supervision)).toBe("Signed build is ready");
  expect(merged.notes).toBe(fullNotes);
});

it("keeps the full text when a newer list row carries the same progress report", () => {
  const text = "The signed installer opens on a clean system and verifies its signature before it starts. "
    + "The installation completes without prompting for another download, and the installed app opens with the expected version.";
  const progress = { kind: "progress" as const, at, text };
  const detailTodo: Todo = {
    ...full, supervision: { ...full.supervision!, progress },
  };
  const newerRow: Todo = {
    ...row, updated_at: "2026-12-01T08:01:00Z",
    supervision: { ...row.supervision!, progress: { ...progress, text: text.slice(0, 160), step: 2 } },
  };

  const merged = todoWithDetail(newerRow, { loading: true, data: detailTodo });
  expect(merged.supervision?.progress).toEqual({ ...progress, step: 2 });
});

it("keeps a criterion's artifact when the projected checklist marks it stale", () => {
  const criterion = { criterion: "Installer opens", state: "met" as const };
  const artifact = { kind: "url" as const, url: "https://example.com/installer" };
  const projectedRow = {
    ...row, updated_at: "2026-12-01T08:01:00Z",
    supervision: {
      ...row.supervision!, done_when: [criterion.criterion],
      criteria: [{ ...criterion, artifacts: [{ stale: true }] }],
    },
  } as Todo;
  const detailTodo: Todo = {
    ...full, supervision: { ...full.supervision!, criteria: [{ ...criterion, artifacts: [artifact] }] },
  };

  const merged = todoWithDetail(projectedRow, { loading: true, data: detailTodo });
  expect(checklist(merged.supervision)[0]).toMatchObject({ mark: "stale", artifacts: [artifact, { stale: true }] });
});

it.each([
  { updated_at: at, loading: true },
  { updated_at: "2026-12-01T07:59:00Z", loading: false, error: new Error("Detail unavailable") },
])("keeps detail supervision when the list is no newer ($updated_at)", ({ updated_at, ...snapshot }) => {
  const olderRow: Todo = {
    ...row, updated_at,
    supervision: {
      ...row.supervision!, state: "rework",
      progress: { kind: "progress", at: updated_at, text: "Older report" },
    },
  };
  expect(todoWithDetail(olderRow, { ...snapshot, data: full }).supervision).toBe(full.supervision);
});

const coreSummary = (extra: Partial<TaskSummary> = {}): Todo => taskSummaryToTodo({
  id: row.id, manager: row.manager, title: row.title, updated_at: at, ...extra,
} as TaskSummary);

it("keeps the detail's ask and decision review while a background refresh is in flight (Core task summary)", () => {
  const ask = { outcome: "accept", verdict: "needs_user", asked_at: at, summary: "Check the result" };
  const detailTodo: Todo = {
    ...full,
    ask,
    decision_review: { review_at: at, dismissal_id: "dismiss-1" },
    decision_later: { round_at: at, later_until: "2026-12-02T08:00:00Z", receipt: "later-1" as TodoDecisionLaterReceipt },
  };
  const summaryRow = coreSummary({ phase: "pending_review", ask_pending: true });
  const merged = todoWithDetail(summaryRow, { loading: true, data: detailTodo });
  expect(merged.ask).toEqual(ask);
  expect(merged.decision_review).toEqual({ review_at: at, dismissal_id: "dismiss-1" });
  expect(merged.decision_later).toEqual(detailTodo.decision_later);
});

it("drops the detail's ask when a Core task summary has no open ask pending", () => {
  const detailTodo: Todo = { ...full, ask: { outcome: "accept", verdict: "needs_user", asked_at: at, summary: "Check the result" } };
  const summaryRow = coreSummary({ phase: "working" });
  expect(todoWithDetail(summaryRow, { loading: true, data: detailTodo }).ask).toBeUndefined();
});

it("honors a row that carries the decision fields and omits them", () => {
  const detailTodo: Todo = {
    ...full,
    ask: { outcome: "accept", verdict: "needs_user", asked_at: at, summary: "Check the result" },
    decision_review: { review_at: at, dismissal_id: "dismiss-1" },
    decision_later: { round_at: at, later_until: "2026-12-02T08:00:00Z", receipt: "later-1" as TodoDecisionLaterReceipt },
  };
  const merged = todoWithDetail({ ...row, notes: "Review the build output" }, { loading: true, data: detailTodo });
  expect(merged.ask).toBeUndefined();
  expect(merged.decision_review).toBeUndefined();
  expect(merged.decision_later).toBeUndefined();
});

it("honors omitted decision fields on a legacy list row that carries a phase and empty notes", () => {
  const detailTodo: Todo = {
    ...full,
    ask: { outcome: "accept", verdict: "needs_user", asked_at: at, summary: "Check the result" },
    decision_review: { review_at: at, dismissal_id: "dismiss-1" },
    decision_later: { round_at: at, later_until: "2026-12-02T08:00:00Z", receipt: "later-1" as TodoDecisionLaterReceipt },
  };
  // A `/todos?fields=list` row: notes are shadowed away, an empty notes preview is omitted, and a structured runtime
  // report still gives it a phase, so its wire shape alone does not tell it apart from a Core task summary.
  const legacyRow: Todo = {
    id: row.id, manager: row.manager, title: row.title, created_at: at, updated_at: at, phase: "working",
    done_at: null, goal_review: null, spaces: [], agents: [], quiet: false,
  };
  const merged = todoWithDetail(legacyRow, { loading: true, data: detailTodo });
  expect(merged.ask).toBeUndefined();
  expect(merged.decision_review).toBeUndefined();
  expect(merged.decision_later).toBeUndefined();
});

it.each([
  ["a row carrying the fields", false],
  ["a Core summary row", true],
])("honors an explicit clear of the decision fields (%s)", (_name, summaryOnly) => {
  const detailTodo: Todo = {
    ...full,
    ask: { outcome: "accept", verdict: "needs_user", asked_at: at, summary: "Check the result" },
    decision_review: { review_at: at, dismissal_id: "dismiss-1" },
    decision_later: { round_at: at, later_until: "2026-12-02T08:00:00Z", receipt: "later-1" as TodoDecisionLaterReceipt },
  };
  const base: Todo = summaryOnly ? coreSummary({ phase: "needs_you", ask_pending: true }) : { ...row, notes: "Review the build output" };
  const cleared: Todo = { ...base, ask: undefined, decision_review: undefined, decision_later: undefined };
  const merged = todoWithDetail(cleared, { loading: true, data: detailTodo });
  expect(merged.ask).toBeUndefined();
  expect(merged.decision_review).toBeUndefined();
  expect(merged.decision_later).toBeUndefined();
});

it("keeps a confirmed decision clear across the list refresh that replaces its Core summary row", async () => {
  const original = vi.mocked(fetch).getMockImplementation()!;
  let reads = 0;
  vi.mocked(fetch).mockImplementation((url, init) => url === listURL
    ? Promise.resolve(Response.json({ todos: [row] }, { headers: { ETag: `W/"list-${++reads}"`, "X-Persona-Todos-Revision": listRevision } }))
    : original(url, init));
  row = coreSummary({ phase: "needs_you", ask_pending: true });
  await act(refreshTodos);
  putTodo({ ...getState().todos[0], decision_review: undefined, decision_later: undefined, ask: undefined });
  // The next successful list read replaces the row with the bare summary, which has none of the decision keys.
  row = coreSummary({ phase: "working" });
  await act(refreshTodos);
  expect(reads).toBe(2);
  const detailTodo: Todo = {
    ...full,
    ask: { outcome: "accept", verdict: "needs_user", asked_at: at, summary: "Check the result" },
    decision_review: { review_at: at, dismissal_id: "dismiss-1" },
    decision_later: { round_at: at, later_until: "2026-12-02T08:00:00Z", receipt: "later-1" as TodoDecisionLaterReceipt },
  };
  const stale = { loading: false, error: new Error("Detail unavailable"), data: detailTodo };
  expect(todoWithDetail(getState().todos[0], stale).ask).toBeUndefined();
  expect(todoWithDetail(getState().todos[0], stale).decision_review).toBeUndefined();
  expect(todoWithDetail(getState().todos[0], stale).decision_later).toBeUndefined();
  // A summary that says an ask is open again disproves the ask clear, so the detail's ask shows.
  row = coreSummary({ phase: "needs_you", ask_pending: true });
  await act(refreshTodos);
  expect(todoWithDetail(getState().todos[0], { loading: true, data: detailTodo }).ask).toEqual(detailTodo.ask);
});

it("keeps the list's ask when it carries one during a background refresh", () => {
  const listAsk = { outcome: "decide", verdict: "Pick one", asked_at: at, summary: "From the list" };
  const detailTodo: Todo = { ...full, ask: { outcome: "decide", verdict: "Pick one", asked_at: at, summary: "From the detail" } };
  const merged = todoWithDetail({ ...row, ask: listAsk }, { loading: true, data: detailTodo });
  expect(merged.ask).toEqual(listAsk);
});

it("distinguishes authoritative cleared list from older hub list lacking close_guard on detail refresh failure", () => {
  const staleDetail: Todo = {
    ...full,
    updated_at: at,
    close_guard: { code: "investigation_handoff_open" },
    view: { phase: "todo", section: "todo", reason: "rest", rank: 0, close_guard: { code: "investigation_handoff_open" } },
  };
  const clearedCoreRow: Todo = {
    ...row,
    notes: undefined,
    updated_at: at,
    close_guard: undefined,
    close_guard_known: true,
    view: undefined,
  };
  const oldHubCoreRow: Todo = {
    ...row,
    notes: undefined,
    updated_at: at,
    close_guard: undefined,
    close_guard_known: undefined,
    view: undefined,
  };
  const clearedLegacyRow: Todo = {
    ...row,
    updated_at: at,
    close_guard: undefined,
    view: { phase: "todo", section: "todo", reason: "rest", rank: 0 },
  };
  const failed = { data: staleDetail, loading: false, error: new Error("Detail unavailable") };
  expect(todoWithDetail(clearedCoreRow, failed).close_guard).toBeUndefined();
  expect(todoWithDetail(oldHubCoreRow, failed).close_guard).toEqual({ code: "investigation_handoff_open" });
  expect(todoWithDetail(clearedLegacyRow, failed).close_guard).toBeUndefined();
  expect(todoWithDetail(clearedLegacyRow, failed).view?.close_guard).toBeUndefined();
});

it.each([undefined, projected.manager])("reads full details for Manager %s separately from the list", async (manager) => {
  row = { ...row, manager };
  full = { ...full, manager };
  const pending = deferred();
  holdDetail = pending.promise;
  await act(refreshTodos);
  await show(<DetailProbe manager={manager} />);
  expect(detail().getAttribute("aria-busy")).toBe("true");
  expect(getCalls(detailURL)).toHaveLength(1);
  expect(new Headers(getCalls(detailURL)[0][1]?.headers).get("X-Persona-Manager")).toBe(manager ?? null);

  await act(async () => pending.resolve(Response.json({ todo: full })));
  expect(detail().textContent).toBe(fullNotes);
  expect(detail().getAttribute("aria-busy")).toBe("false");
  expect(getState().todos).toEqual([row]);
});

it("cancels a detail on close and retries its failure on demand", async () => {
  holdDetail = deferred().promise;
  await act(refreshTodos);
  await show(<DetailProbe manager={row.manager} />);
  const signal = getCalls(detailURL)[0][1]?.signal;
  expect(signal?.aborted).toBe(false);
  await show(null);
  expect(signal?.aborted).toBe(true);
  holdDetail = undefined;
  detailStatus = 503;
  await show(<DetailProbe manager={row.manager} />);
  expect(detail().textContent).toBe(t("todos.retry"));
  detailStatus = 200;
  await act(async () => button(t("todos.retry")).click());
  expect(detail().textContent).toBe(fullNotes);
});

it("reads the same manager and id again after the credentials change", async () => {
  const token = getToken();
  try {
    await act(refreshTodos);
    await show(<DetailProbe manager={row.manager} />);
    expect(detail().textContent).toBe(fullNotes);
    const pending = deferred();
    holdDetail = pending.promise;
    await act(async () => setToken("another-synthetic-owner"));
    expect(detail().getAttribute("aria-busy")).toBe("true");
    expect(detail().textContent).toBe("");
    expect(getCalls(detailURL)).toHaveLength(2);
    await act(async () => pending.resolve(Response.json({ todo: { ...full, notes: "Another identity's notes" } })));
    expect(detail().textContent).toBe("Another identity's notes");
  } finally {
    await show(null);
    setToken(token);
  }
});

it("refreshes the open detail if the revision probe skips the list read", async () => {
  getState().features = ["todo_revision", "todo_list_notes"];
  await act(refreshTodos);
  const scope = [row];
  function ActiveSearch() {
    useTodoSearchNotes(scope, true);
    return null;
  }
  await show(<><DetailProbe manager={row.manager} /><ActiveSearch /></>);
  expect(getCalls(searchURL)).toHaveLength(1);
  full = { ...full, notes: "Review the build output\n\nHidden change in the complete notes." };
  await act(async () => {
    todosPushed();
    await vi.dynamicImportSettled();
    await new Promise((resolve) => setTimeout(resolve, 230));
  });
  expect(getCalls("/api/v1/todos/revision")).toHaveLength(1);
  expect(getCalls(listURL)).toHaveLength(1);
  expect(getCalls(searchURL)).toHaveLength(1);
  expect(getCalls(detailURL)).toHaveLength(2);
  expect(detail().textContent).toBe(full.notes);
});

it("waits for the full row before handing over and sends notes beyond the preview", async () => {
  const pending = deferred();
  holdDetail = pending.promise;
  await show(<HandoverDialog open todo={row} machines={[machine]} onClose={() => {}} />);
  const send = button(t("todos.choose_computer"));
  expect(send.disabled).toBe(true);
  expect(getCalls(detailURL)).toHaveLength(1);
  const prompt = document.querySelector<HTMLTextAreaElement>("textarea")!;
  await act(async () => prompt.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true })));
  expect(launch).not.toHaveBeenCalled();
  await act(async () => pending.resolve(Response.json({ todo: full })));
  expect(send.disabled).toBe(false);
  await act(async () => send.click());
  expect(launch).toHaveBeenCalledOnce();
  expect(launch.mock.calls[0][0].forwards[0].text).toContain(fullNotes);
});

it("hands a full list row with empty notes to an agent while the detail refresh is pending", async () => {
  holdDetail = deferred().promise;
  await show(<HandoverDialog open todo={{ ...full, notes: "", notes_preview: undefined }} machines={[machine]} onClose={() => {}} />);
  const send = button(t("todos.choose_computer"));
  expect(getCalls(detailURL)).toHaveLength(1);
  expect(send.disabled).toBe(false);
  await act(async () => send.click());
  expect(launch).toHaveBeenCalledOnce();
  expect(launch.mock.calls[0][0].forwards[0]).toMatchObject({ kind: "context", url: "", text: "" });
});

it("requests the bounded notes projection only on demand and shares it across keystrokes", async () => {
  getState().features = ["todo_list_notes"];
  row = { ...row, manager: undefined };
  full = { ...full, manager: undefined };
  const pending = deferred();
  holdSearch = pending.promise;
  await act(refreshTodos);
  const rows = [row];
  function Results({ query }: { query: string }) {
    const searchNotes = useTodoSearchNotes(rows, query.length > 0);
    return <div>{rows.filter((item) => searchNotes(item).includes(query)).map(({ id }) => id)}</div>;
  }
  await show(<Results query="" />);
  expect(getCalls(searchURL)).toHaveLength(0);
  await show(<Results query="packaging" />);
  await show(<Results query="packaging regression" />);
  expect(getCalls(searchURL)).toHaveLength(1);
  expect(getCalls(legacySearchURL)).toHaveLength(0);
  expect(host.textContent).toBe("");
  await act(async () => pending.resolve(Response.json({ todos: [{ id: row.id, notes: fullNotes }] })));
  expect(host.textContent).toBe(row.id);
  expect(getState().todos[0].notes).toBeUndefined();
});

it.each([
  { scenario: "the hub does not advertise support", features: [], requests: [legacySearchURL] },
  { scenario: "a manager rejects the projection", features: ["todo_list_notes"], requests: [searchURL, legacySearchURL] },
])("reads full notes through the legacy window when $scenario", async ({ features, requests }) => {
  getState().features = features;
  holdSearch = Promise.resolve(Response.json({ code: "invalid_todo_fields", error: "fields must be list" }, { status: 400 }));
  const rows = [row];
  function Results() {
    const searchNotes = useTodoSearchNotes(rows, true);
    return <div>{searchNotes(row)}</div>;
  }
  await show(<Results />);
  expect(vi.mocked(fetch).mock.calls.map(([url]) => url)).toEqual(requests);
  expect(host.textContent).toBe(fullNotes);
});

it("searches individual notes after the bounded read fails and prefers the recovered window", async () => {
  getState().features = ["todo_list_notes"];
  const older = { ...row, id: "older", done_at: at };
  const olderFull = { ...older, notes: "Review the build output\n\nCheck the earlier build." };
  const olderURL = "/api/v1/todos/older";
  const rows = [row, older];
  const pending = deferred();
  holdSearch = pending.promise;
  const response = vi.mocked(fetch).getMockImplementation()!;
  vi.mocked(fetch).mockImplementation((url, init) => url === olderURL
    ? Promise.resolve(Response.json({ todo: olderFull }))
    : response(url, init));
  function Results() {
    const searchNotes = useTodoSearchNotes(rows, true);
    return <div>{rows.filter((todo) => searchNotes(todo).includes("packaging regression")).map(({ id }) => id)}</div>;
  }
  await show(<Results />);
  expect(getCalls(searchURL)).toHaveLength(1);
  expect(getCalls(detailURL)).toHaveLength(0);
  expect(getCalls(olderURL)).toHaveLength(0);

  await act(async () => pending.reject(new TypeError("Failed to fetch")));
  expect(getCalls(legacySearchURL)).toHaveLength(0);
  expect(host.textContent).toBe(row.id);
  expect(getCalls(detailURL)).toHaveLength(1);
  expect(getCalls(olderURL)).toHaveLength(1);

  holdSearch = Promise.resolve(Response.json({ todos: [
    { ...full, notes: "Review the new build output" },
    { ...olderFull, notes: "Review the earlier build output\n\nFound a packaging regression." },
  ] }));
  await act(refreshTodos);
  expect(getCalls(searchURL)).toHaveLength(2);
  expect(host.textContent).toBe(older.id);
});

it("fetches already loaded older rows outside the bounded search window from their manager", async () => {
  getState().features = ["todo_list_notes"];
  const old = { ...row, id: "older", done_at: at };
  const rows = [row, old];
  const response = vi.mocked(fetch).getMockImplementation()!;
  vi.mocked(fetch).mockImplementation((url, init) => url === "/api/v1/todos/older"
    ? Promise.resolve(Response.json({ todo: { ...old, notes: "Review the build output\n\nOld installer regression." } }))
    : response(url, init));
  function Results() {
    const searchNotes = useTodoSearchNotes(rows, true);
    return <div>{rows.filter((todo) => searchNotes(todo).includes("Old installer regression")).map(({ id }) => id)}</div>;
  }
  await show(<Results />);
  expect(host.textContent).toBe("older");
  expect(getCalls(searchURL)).toHaveLength(1);
  const [request] = getCalls("/api/v1/todos/older");
  expect(new Headers(request[1]?.headers).get("X-Persona-Manager")).toBe(old.manager);
});

describe("a card's detail (#39368)", () => {
  const reads = () => vi.mocked(fetch).mock.calls.filter(([url]) => url === detailURL).length;
  function Card({ todo }: { todo: Todo }) {
    const detail = useTodoDetail(todo.id, todo.manager, todo.card_version);
    return <p data-card>{todoWithDetail(todo, detail).supervision?.reviews?.at(-1)?.checks?.[0]?.evidence ?? "cut"}</p>;
  }
  function Page() {
    useTodoDetail(projected.id, projected.manager);
    return null;
  }
  const pushed = (change?: "detail") => act(async () => { todoReadsChanged(change); });
  const text = () => host.querySelector("[data-card]")?.textContent;

  it("is read once, and again only when the card's version moves", async () => {
    await show(<Card todo={{ ...row, card_version: "v1" }} />);
    expect(reads()).toBe(1);
    expect(text()).toBe("Opened on a clean system");
    await pushed();
    await pushed("detail");
    await show(<Card todo={{ ...row, card_version: "v1" }} />);
    expect(reads()).toBe(1);

    full = { ...full, supervision: { ...full.supervision!, reviews: [{ at, verdict: "rework", checks: [{ criterion: "Installer opens", met: true, evidence: "Opened again" }] }] } };
    await show(<Card todo={{ ...row, card_version: "v2" }} />);
    expect(reads()).toBe(2);
    expect(text()).toBe("Opened again");
    await pushed();
    expect(reads()).toBe(2);
  });

  it("is read on the owner's own write, and on every push while a page of the task is open beside it", async () => {
    const card = <Card todo={{ ...row, card_version: "v1" }} />;
    await show(card);
    await act(async () => { todoReadsChanged({ id: projected.id, manager: projected.manager }); });
    expect(reads()).toBe(2);
    await show(<>{card}<Page /></>);
    await pushed();
    expect(reads()).toBe(3);
    await show(card);
    await pushed();
    expect(reads()).toBe(3);
  });

  it("from an older hub names no version and is read on every push", async () => {
    await show(<Card todo={row} />);
    await pushed();
    expect(reads()).toBe(2);
  });

  it("shows the list's newer row until the moved version is read", async () => {
    await show(<Card todo={{ ...row, card_version: "v1" }} />);
    const settled = { data: { ...full, card_version: "v1" }, loading: false };
    const listed = { ...row, card_version: "v2", decision_later: { round_at: at, later_until: at, receipt: "later_1" } } as Todo;
    expect(todoWithDetail(listed, settled).decision_later?.receipt).toBe("later_1");
    expect(todoWithDetail({ ...listed, card_version: "v1" }, settled)).toBe(settled.data);
  });
});

