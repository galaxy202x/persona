// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { DIRECTION_OUTLINE_LAB_KEY } from "../../lib/labs";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { resetRoster, setRoster } from "../../lib/managers";
import { parse } from "../../lib/router";
import { todoReadsChanged } from "../../lib/todo-read-changes";
import type { Todo } from "../../lib/todos";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

const apiMock = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
const hubListeners = vi.hoisted(() => new Map<string, Set<(msg: Record<string, unknown>) => void>>());
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: unknown) => apiMock(path, init),
}));
vi.mock("../../lib/store", async (orig) => {
  const actual = await orig<typeof import("../../lib/store")>();
  return {
    ...actual,
    onHubEvent: (type: string, listener: (msg: Record<string, unknown>) => void) => {
      if (!hubListeners.has(type)) hubListeners.set(type, new Set());
      hubListeners.get(type)!.add(listener);
      const off = actual.onHubEvent(type, listener);
      return () => {
        hubListeners.get(type)?.delete(listener);
        off();
      };
    },
  };
});

const { setToken } = await import("../../lib/api");
const { getState } = await import("../../lib/store");
const { DIRECTION_TREE_PATH, resetDirectionTree } = await import("../../lib/direction-tree");
const { resetScopedDirectionTrees } = await import("./api");
const { DirectionDetail } = await import("./DirectionDetail");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const HOUR = 3_600_000;
/** What the page reads with "Expand tasks & agents in sidebar" on, its default. */
const TREE_READ = `${DIRECTION_TREE_PATH}?conversation_homes=1`;
const iso = (agoMs: number) => new Date(Date.now() - agoMs).toISOString();

const makeTodo = (id: string, title: string, patch: Partial<Todo> = {}): Todo => ({
  id,
  title,
  created_at: iso(10 * HOUR),
  updated_at: iso(2 * HOUR),
  agents: [],
  ...patch,
});

const seed = (patch: Record<string, unknown>) =>
  Object.assign(getState() as unknown as Record<string, unknown>, patch);

const initialState = { ...getState() };

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function emitHub(type: string, fields: Record<string, unknown> = {}) {
  const msg = { type, ...fields };
  hubListeners.get(type)?.forEach((listener) => listener(msg));
}

const waitFor = async (check: () => boolean, timeoutMs = 2000) => {
  const started = Date.now();
  while (!check()) {
    if (Date.now() - started > timeoutMs) throw new Error("waitFor timed out");
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
  }
  await flush();
};

type Deferred<T = unknown> = { promise: Promise<T>; resolve: (value: T) => void; reject: (err: unknown) => void };
function deferred<T = unknown>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

beforeEach(async () => {
  await initI18n("en");
  apiMock.mockReset();
  apiMock.mockImplementation(async (path) => path === "/assistant/leaders"
    ? { leaders: [{ id: "dir_core", name: "Core Platform" }] }
    : {});
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  seed(initialState);
  hubListeners.clear();
  resetDirectionTree();
  resetScopedDirectionTrees();
  resetRoster();
  resetManagerChoice();
  setToken("");
  localStorage.removeItem(DIRECTION_OUTLINE_LAB_KEY);
  vi.restoreAllMocks();
  await initI18n("zh-Hans");
});

describe("Direction detail", () => {
  it("shows the direction's projected tasks and linked sessions under todos_v2 and returns to the To-dos history entry", async () => {
    const tasks = Array.from({ length: 6 }, (_, index) => ({
      id: `projected-${index}`,
      title: `Projected task ${index + 1}`,
      state: index === 0 ? "needs_you" : "planned",
    }));
    const read = apiMock.getMockImplementation()!;
    apiMock.mockImplementation((path, init) => {
      if (path === TREE_READ) {
        return Promise.resolve({ directions: [{ id: "dir_core", name: "Core Platform", counts: { needs_you: 1 }, tasks }] });
      }
      if (path === "/assistant/directions/dir_core") {
        return Promise.resolve({ id: "dir_core", name: "Core Platform", sessions: [
          { machine_id: "m1", session_id: "linked-review", title: "Linked review", source: "owner", state: "idle" },
        ] });
      }
      return read(path, init);
    });
    seed({ features: ["direction_sessions"], todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });
    history.pushState({ fromTodos: true }, "", "/todos?direction=dir_core");
    const backSpy = vi.spyOn(history, "back").mockImplementation(() => {});

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    const summary = host.querySelector('[data-testid="direction-detail-todos-summary"]')!;
    expect([...summary.querySelectorAll("li > button > span:first-child")].map((row) => row.textContent)).toEqual(tasks.map((task) => task.title));
    expect(summary.querySelectorAll('[data-task-state="planned"]')).toHaveLength(5);
    expect(summary.textContent).toContain(t("todos.v2_header_needs_you", { count: 1 }));
    expect(host.querySelector("h1")?.textContent).toBe("Core Platform");
    expect(host.querySelector('[data-testid="direction-filed-session-row"]')?.textContent).toContain("Linked review");

    const backBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("todos.back_to_list")),
    )!;
    await act(async () => backBtn.click());
    expect(backSpy).toHaveBeenCalledTimes(1);
  });

  it.each([false, true])("shows the scoped active preview with no direction tree (todos_v2=%s)", async (todosV2) => {
    const active = makeTodo("t_dir_1", "Build sync engine", { effective_direction_id: "dir_core" });
    const completed = makeTodo("t_dir_2", "Completed task", { direction_id: "dir_core", done_at: iso(HOUR) });
    const other = makeTodo("t_dir_3", "Another direction", { direction_id: "dir_other" });
    seed({ todos: [active, completed, other], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: todosV2 } });
    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await flush();
    const summary = host.querySelector('[data-testid="direction-detail-todos-summary"]')!;
    expect([...summary.querySelectorAll("li")].map((row) => row.textContent)).toEqual([active.title]);
  });

  it("draws the direction's question outline only with its Labs switch on, and reads no outline while off", async () => {
    const read = apiMock.getMockImplementation()!;
    apiMock.mockImplementation((path, init) => path === TREE_READ
      ? Promise.resolve({ directions: [{ id: "dir_core", name: "Core Platform", counts: { needs_you: 0 }, tasks: [] }] })
      : read(path, init));
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [] } });
    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe("Core Platform");
    expect(host.querySelector("[data-direction-detail-outline]")).toBeNull();
    expect(apiMock.mock.calls.some(([path]) => path.includes("overview-outline"))).toBe(false);

    await act(async () => root.unmount());
    root = createRoot(host);
    localStorage.setItem(DIRECTION_OUTLINE_LAB_KEY, "1");
    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(host.querySelector("[data-direction-detail-outline]")).not.toBeNull();
    expect(apiMock.mock.calls.some(([path]) => path.includes("overview-outline"))).toBe(true);
  });

  it("renders all projected direction tasks when the assistant profile omits todos_v2", async () => {
    const tasks = Array.from({ length: 6 }, (_, index) => ({
      id: `projected-no-flag-${index}`,
      title: `Projected task ${index + 1}`,
      state: "planned",
    }));
    const read = apiMock.getMockImplementation()!;
    apiMock.mockImplementation((path, init) => {
      if (path === TREE_READ) {
        return Promise.resolve({ directions: [{ id: "dir_core", name: "Core Platform", counts: { needs_you: 0 }, tasks }] });
      }
      return read(path, init);
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [] } });

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await flush();

    const summary = host.querySelector('[data-testid="direction-detail-todos-summary"]')!;
    expect([...summary.querySelectorAll("li > button > span:first-child")].map((row) => row.textContent)).toEqual(
      tasks.map((task) => task.title),
    );
  });

  it("clears the previous direction's filed detail title when navigating to another direction", async () => {
    let resolveBeta!: (value: unknown) => void;
    apiMock.mockImplementation((path) => {
      if (path === "/assistant/leaders") return Promise.resolve({ leaders: [] });
      if (path === "/assistant/directions/dir_alpha") {
        return Promise.resolve({ id: "dir_alpha", name: "Alpha Initiative", sessions: [] });
      }
      if (path === "/assistant/directions/dir_beta") {
        return new Promise((resolve) => {
          resolveBeta = resolve;
        });
      }
      return Promise.resolve({});
    });
    seed({ features: ["direction_sessions"], todos: [], assistant: { machine_id: "m1", main: "main", conversations: [] } });

    await act(async () => root.render(<DirectionDetail id="dir_alpha" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe("Alpha Initiative");

    await act(async () => root.render(<DirectionDetail id="dir_beta" />));
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe(t("external-sources.direction_details"));

    resolveBeta({ id: "dir_beta", name: "Beta Launch", sessions: [] });
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe("Beta Launch");
  });

  it("renders the four-section bird's-eye overview in order using real leader fields, fetches at most one task detail, and preserves the full task list", async () => {
    setRoster({
      default: "assistant",
      managers: [{ id: "assistant", name: "Home", online: true }],
    });
    const reportedAt = iso(2 * HOUR);
    const treeTasks = [
      { id: "task_ask_1", title: "Choose rollout strategy", state: "needs_you" as const },
      { id: "task_ask_2", title: "Approve secondary budget", state: "needs_you" as const },
      { id: "task_run_1", title: "Rebuild index pipeline", state: "working" as const, agents: [{ machine_id: "m1", session_id: "s1", title: "Worker 1", state: "working" }] },
      { id: "task_run_2", title: "Verify cache eviction", state: "working" as const, agents: [{ machine_id: "m1", session_id: "s2", title: "Worker 2", state: "working" }] },
      { id: "task_run_3", title: "Measure cold start", state: "working" as const },
    ];
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return {
          leaders: [{
            id: "dir_core",
            name: "Core Platform",
            notes: "Keep latency predictable and changes reviewable.",
            notes_at: iso(4 * HOUR),
            progress: {
              reached: "Shipped read-path telemetry across staging nodes",
              doing: "Stale leader doing text that must not replace live tree state",
              needs_you: "Leader note about old decision",
              at: reportedAt,
            },
          }],
        };
      }
      if (path === TREE_READ) {
        return {
          directions: [{
            id: "dir_core",
            name: "Core Platform",
            running: true,
            counts: { working: 3, needs_you: 2, stuck: 0, review: 0 },
            tasks: treeTasks,
          }],
        };
      }
      if (path === "/tasks/task_ask_1") {
        return {
          task: {
            id: "task_ask_1",
            title: "Choose rollout strategy",
            manager: "assistant",
            effective_direction_id: "dir_core",
            phase: "needs_you",
            notes: "",
            created_at: iso(6 * HOUR),
            updated_at: iso(HOUR),
            done_at: null,
            quiet: false,
            agents: [],
            ask: {
              outcome: "decide",
              verdict: "Needs your call on rollout order",
              headline: "Roll out canary before full region cutover?",
              asked_at: iso(HOUR),
              cost_of_waiting: "Release train slips past Friday freeze",
              options: [
                { label: "Canary first", leads_to: "Safer staged rollout" },
                { label: "Full cutover", leads_to: "Faster rollout" },
              ],
            },
          },
          criteria: [],
          rounds: [],
          decisions: [],
        };
      }
      return {};
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    const overview = host.querySelector('[data-testid="direction-summary"]')!;
    expect(overview).not.toBeNull();

    const notesEl = overview.querySelector('[data-testid="direction-summary-notes"]')!;
    const reachedEl = overview.querySelector('[data-testid="direction-summary-reached"]')!;
    const runningEl = overview.querySelector('[data-testid="direction-summary-running"]')!;
    const decisionEl = overview.querySelector('[data-testid="direction-summary-decision"]')!;

    // Strict four-section DOM order: notes -> reached -> running -> decision.
    expect(notesEl.compareDocumentPosition(reachedEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(reachedEl.compareDocumentPosition(runningEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(runningEl.compareDocumentPosition(decisionEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    // Section 1: real /assistant/leaders `notes` field labeled honestly as Direction notes.
    expect(notesEl.textContent).toContain("Direction notes");
    expect(notesEl.textContent).not.toContain("Direction goal");
    expect(notesEl.textContent).toContain("Keep latency predictable and changes reviewable.");

    // Section 2: latest reported result with leader-report timestamp, never verified delivery.
    expect(reachedEl.textContent).toContain("Latest reported result");
    expect(reachedEl.textContent).toContain("Shipped read-path telemetry across staging nodes");
    expect(reachedEl.querySelector("time")?.getAttribute("dateTime")).toBe(reportedAt);
    expect(reachedEl.textContent?.toLowerCase()).not.toContain("verified delivery");

    // Section 3: live running indicator (`running: true`) + at most 2 previewed + non-overlapping row sizing.
    expect(runningEl.querySelector('[data-state="working"]')).not.toBeNull();
    expect(runningEl.textContent).toContain("Rebuild index pipeline");
    expect(runningEl.textContent).toContain("Verify cache eviction");
    expect(runningEl.textContent).not.toContain("Measure cold start");
    expect(runningEl.textContent).toContain("1 more in-progress item in this direction");
    expect(runningEl.textContent).not.toContain("Stale leader doing text");
    const runButtons = [...runningEl.querySelectorAll<HTMLButtonElement>("li button")];
    expect(runButtons).toHaveLength(2);
    for (const btn of runButtons) {
      expect(btn.className).not.toContain("touch-hit");
      expect(btn.className).toContain("max-sm:min-h-11");
    }

    // Section 4: single current pending ask + real cost_of_waiting, no duplicated approval buttons.
    expect(decisionEl.textContent).toContain("Roll out canary before full region cutover?");
    expect(decisionEl.querySelector('[data-testid="direction-summary-cost-of-waiting"]')?.textContent).toContain("Release train slips past Friday freeze");
    expect(decisionEl.textContent).not.toContain("Approve secondary budget");
    expect(decisionEl.textContent).toContain("1 more item waiting");
    expect(decisionEl.textContent).not.toContain("Canary first");
    expect(decisionEl.textContent).not.toContain("Full cutover");

    // Bounded fetch: at most 1 GET /tasks/{id}, strictly the first tree candidate, never the second.
    const taskDetailCalls = apiMock.mock.calls.filter(([path]) => path.startsWith("/tasks/"));
    expect(taskDetailCalls.map(([path]) => path)).toEqual(["/tasks/task_ask_1"]);

    // Original task list remains complete underneath.
    const todoList = host.querySelector('[data-testid="direction-detail-todos-summary"]')!;
    expect([...todoList.querySelectorAll("li > button > span:first-child")].map((row) => row.textContent)).toEqual(
      treeTasks.map((task) => task.title),
    );
  });

  it("reuses an already-loaded current ask from the same manager and direction without extra task detail requests", async () => {
    setRoster({
      default: "assistant",
      managers: [{ id: "assistant", name: "Home", online: true }],
    });
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return { leaders: [{ id: "dir_core", name: "Core Platform", notes: "Focus on reliability." }] };
      }
      if (path === TREE_READ) {
        return {
          directions: [{
            id: "dir_core",
            name: "Core Platform",
            running: false,
            counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
            tasks: [{ id: "task_loaded", title: "Pick default region", state: "needs_you" }],
          }],
        };
      }
      return {};
    });
    seed({
      todos: [
        makeTodo("task_loaded", "Pick default region", {
          manager: "assistant",
          effective_direction_id: "dir_core",
          ask: {
            outcome: "decide",
            verdict: "Choose primary region",
            headline: "Pin primary region to Tokyo?",
            asked_at: iso(HOUR),
            cost_of_waiting: "Staging cluster stays idle",
          },
        }),
      ],
      todosLoaded: true,
      todosSupported: true,
      assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    });

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    const decisionEl = host.querySelector('[data-testid="direction-summary-decision"]')!;
    expect(decisionEl.textContent).toContain("Pin primary region to Tokyo?");
    expect(decisionEl.querySelector('[data-testid="direction-summary-cost-of-waiting"]')?.textContent).toContain("Staging cluster stays idle");
    expect(apiMock.mock.calls.some(([path]) => path.startsWith("/tasks/"))).toBe(false);
  });

  it("distinguishes missing progress from doing-only progress, working tasks with running:false from active execution, and unavailable/loading states from confirmed empty", async () => {
    setRoster({
      default: "assistant",
      managers: [{ id: "assistant", name: "Home", online: true }],
    });
    const doingReportedAt = iso(3 * HOUR);

    // 1. Doing-only progress report must NOT falsely say "No results reported by the direction lead yet."
    //    Tree with `running: false` + `state: "working"` task must NOT spin or claim active execution.
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return {
          leaders: [{
            id: "dir_core",
            name: "Core Platform",
            notes: "   ",
            progress: {
              doing: "Old leader narrative that is NOT live execution",
              at: doingReportedAt,
            },
          }],
        };
      }
      if (path === TREE_READ) {
        return {
          directions: [{
            id: "dir_core",
            name: "Core Platform",
            running: false,
            counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
            tasks: [
              { id: "task_no_cost", title: "Confirm API name", state: "needs_you" },
              { id: "task_paused_work", title: "Queued index rebuild", state: "working", agents: [] },
            ],
          }],
        };
      }
      return {};
    });
    seed({
      todos: [
        makeTodo("task_no_cost", "Confirm API name", {
          manager: "assistant",
          effective_direction_id: "dir_core",
          ask: {
            outcome: "decide",
            verdict: "Pick endpoint name",
            headline: "Keep /summary or /overview?",
            asked_at: iso(HOUR),
          },
        }),
      ],
      todosLoaded: true,
      todosSupported: true,
      assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    });

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    const notesEl = host.querySelector('[data-testid="direction-summary-notes"]')!;
    const reachedEl = host.querySelector('[data-testid="direction-summary-reached"]')!;
    const runningEl = host.querySelector('[data-testid="direction-summary-running"]')!;
    const decisionEl = host.querySelector('[data-testid="direction-summary-decision"]')!;

    expect(notesEl.textContent).toContain("No direction notes or goal written yet.");
    expect(reachedEl.textContent).toContain("Latest report didn't include a new result.");
    expect(reachedEl.textContent).not.toContain("No results reported by the direction lead yet.");
    expect(reachedEl.querySelector("time")?.getAttribute("dateTime")).toBe(doingReportedAt);
    expect(runningEl.querySelector('[data-state="working"]')).toBeNull();
    expect(runningEl.textContent).toContain("In-progress tasks listed; no agent is actively running right now.");
    expect(runningEl.textContent).toContain("Queued index rebuild");
    expect(runningEl.textContent).not.toContain("Old leader narrative");
    expect(decisionEl.textContent).toContain("Keep /summary or /overview?");
    expect(decisionEl.querySelector('[data-testid="direction-summary-cost-of-waiting"]')).toBeNull();

    // 2. When no tree AND todos not yet loaded: Section 3 is unavailable (never legacy working), Section 4 is loading (never empty).
    await act(async () => root.unmount());
    resetScopedDirectionTrees();
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return { leaders: [{ id: "dir_unknown", name: "Unknown Dir" }] };
      }
      return {};
    });
    seed({
      todos: [makeTodo("legacy_work", "Legacy working item", { manager: "assistant", effective_direction_id: "dir_unknown", phase: "working" })],
      todosLoaded: false,
      todosSupported: true,
      todosError: null,
      assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    });
    root = createRoot(host);
    await act(async () => root.render(<DirectionDetail id="dir_unknown" />));
    await flush();

    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).toContain("No results reported by the direction lead yet.");
    expect(host.querySelector('[data-testid="direction-summary-running"]')?.textContent).toContain("Live status is unavailable right now.");
    expect(host.querySelector('[data-testid="direction-summary-running"]')?.textContent).not.toContain("Legacy working item");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Loading pending decisions");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).not.toContain("Nothing waiting for your decision right now.");

    // 3. When no tree AND todos failed/unsupported: Section 4 reports unavailable (never confirmed empty).
    await act(async () => root.unmount());
    resetScopedDirectionTrees();
    seed({
      todos: [],
      todosLoaded: true,
      todosSupported: false,
      todosError: null,
      assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    });
    root = createRoot(host);
    await act(async () => root.render(<DirectionDetail id="dir_unknown" />));
    await flush();
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Couldn't load pending decisions right now.");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).not.toContain("Nothing waiting for your decision right now.");
  });

  it("blocks late direction-tree responses across default-manager switches and route remounts (P1-1)", async () => {
    setRoster({
      default: "mgr_a",
      managers: [
        { id: "mgr_a", name: "Alpha", online: true },
        { id: "mgr_b", name: "Beta", online: true },
      ],
    });
    const treeA = deferred();
    const treeB = deferred();
    apiMock.mockImplementation((path, init) => {
      const headers = (init as { headers?: Record<string, string> } | undefined)?.headers;
      const mgr = headers?.["X-Persona-Manager"];
      if (path === "/assistant/leaders") {
        return Promise.resolve({
          leaders: [{
            id: "dir_shared",
            name: mgr === "mgr_b" ? "Beta Core" : "Alpha Core",
            notes: mgr === "mgr_b" ? "Beta scope notes" : "Alpha scope notes",
          }],
        });
      }
      if (path === TREE_READ) {
        return mgr === "mgr_b" ? treeB.promise : treeA.promise;
      }
      return Promise.resolve({});
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    // Mount on default manager A while treeA stays in flight.
    await act(async () => root.render(<DirectionDetail key='["mgr_a","dir_shared"]' id="dir_shared" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    // Switch hub default manager from A to B and remount DirectionDetail (matching TodosLinkPages key remount).
    await act(async () => {
      setRoster({
        default: "mgr_b",
        managers: [
          { id: "mgr_a", name: "Alpha", online: true },
          { id: "mgr_b", name: "Beta", online: true },
        ],
      });
    });
    await act(async () => root.render(<DirectionDetail key='["mgr_b","dir_shared"]' id="dir_shared" manager="mgr_b" />));
    await flush();

    // Resolve A's brand-new tree object while B is still loading: B must ignore A completely.
    treeA.resolve({
      directions: [{
        id: "dir_shared",
        name: "Alpha Core",
        running: true,
        counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
        tasks: [
          { id: "task_alpha_ask", title: "Alpha decision", state: "needs_you" },
          { id: "task_alpha_job", title: "Alpha live job", state: "working", agents: [{ machine_id: "m1", session_id: "s1", title: "A", state: "working" }] },
        ],
      }],
    });
    await flush();
    expect(host.textContent).not.toContain("Alpha live job");
    expect(host.textContent).not.toContain("Alpha decision");

    // Resolve B's tree and confirm B renders only B's own data.
    treeB.resolve({
      directions: [{
        id: "dir_shared",
        name: "Beta Core",
        running: true,
        counts: { working: 1, needs_you: 0, stuck: 0, review: 0 },
        tasks: [
          { id: "task_beta_job", title: "Beta live job", state: "working", agents: [{ machine_id: "m2", session_id: "s2", title: "B", state: "working" }] },
        ],
      }],
    });
    await flush();
    expect(host.querySelector("h1")?.textContent).toBe("Beta Core");
    expect(host.querySelector('[data-testid="direction-summary-running"]')?.textContent).toContain("Beta live job");
    expect(host.textContent).not.toContain("Alpha live job");
  });

  it("never reuses a prior visit's in-flight task detail request when re-entering after another window answers (P1-2)", async () => {
    setRoster({
      default: "assistant",
      managers: [{ id: "assistant", name: "Home", online: true }],
    });
    const taskRequests: Deferred[] = [];
    apiMock.mockImplementation((path) => {
      if (path === "/assistant/leaders") {
        return Promise.resolve({ leaders: [{ id: "dir_core", name: "Core Platform", notes: "Keep fresh." }] });
      }
      if (path === TREE_READ) {
        return Promise.resolve({
          directions: [{
            id: "dir_core",
            name: "Core Platform",
            running: false,
            counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
            tasks: [{ id: "task_ask_1", title: "Approve deploy", state: "needs_you" }],
          }],
        });
      }
      if (path === "/tasks/task_ask_1") {
        const req = deferred();
        taskRequests.push(req);
        return req.promise;
      }
      return Promise.resolve({});
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    // Visit 1 opens and starts GET /tasks/task_ask_1 (remains in flight).
    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(taskRequests).toHaveLength(1);
    const visit1Req = taskRequests[0]!;

    // User leaves direction; another window answers task_ask_1; user re-enters before tree refreshes or visit1Req lands.
    await act(async () => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await flush();
    expect(taskRequests).toHaveLength(2);
    const visit2Req = taskRequests[1]!;

    // Visit 2's fresh response reports task_ask_1 is already answered.
    visit2Req.resolve({
      task: {
        id: "task_ask_1", title: "Approve deploy", manager: "assistant", effective_direction_id: "dir_core",
        phase: "working", notes: "", created_at: iso(HOUR), updated_at: iso(5_000), done_at: null, quiet: false, agents: [],
        ask: null,
      },
      criteria: [], rounds: [], decisions: [],
    });
    await flush();
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Nothing waiting for your decision right now.");

    // Visit 1's stale response arrives LAST with the old ask & cost_of_waiting: it must NEVER resurrect.
    visit1Req.resolve({
      task: {
        id: "task_ask_1", title: "Approve deploy", manager: "assistant", effective_direction_id: "dir_core",
        phase: "needs_you", notes: "", created_at: iso(HOUR), updated_at: iso(HOUR), done_at: null, quiet: false, agents: [],
        ask: {
          outcome: "decide",
          verdict: "Old verdict",
          headline: "Stale question from Visit 1?",
          asked_at: iso(HOUR),
          cost_of_waiting: "Stale waiting cost from Visit 1",
        },
      },
      criteria: [], rounds: [], decisions: [],
    });
    await flush();
    expect(host.textContent).not.toContain("Stale question from Visit 1?");
    expect(host.textContent).not.toContain("Stale waiting cost from Visit 1");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Nothing waiting for your decision right now.");
  });

  it("waits for the same-assistant direction tree before fetching at most one initial task detail per visit (P1-3)", async () => {
    setRoster({
      default: "assistant",
      managers: [{ id: "assistant", name: "Home", online: true }],
    });
    const treeDeferred = deferred();
    apiMock.mockImplementation((path) => {
      if (path === "/assistant/leaders") {
        return Promise.resolve({ leaders: [{ id: "dir_core", name: "Core Platform", notes: "Order matters." }] });
      }
      if (path === TREE_READ) return treeDeferred.promise;
      if (path === "/tasks/task_tree_first") {
        return Promise.resolve({
          task: {
            id: "task_tree_first", title: "First tree ask", manager: "assistant", effective_direction_id: "dir_core",
            phase: "working", notes: "", created_at: iso(HOUR), updated_at: iso(5_000), done_at: null, quiet: false, agents: [],
            ask: null,
          },
          criteria: [], rounds: [], decisions: [],
        });
      }
      return Promise.resolve({});
    });
    // Legacy todo list already holds a different needs_you task while the tree is still in flight.
    seed({
      todos: [
        makeTodo("task_legacy_a", "Legacy ask A", {
          manager: "assistant",
          effective_direction_id: "dir_core",
          phase: "needs_you",
          core_summary: true,
          ask_pending: true,
        }),
      ],
      todosLoaded: true,
      todosSupported: true,
      assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    });

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    // Zero /tasks/* fetches while the tree is still loading.
    expect(apiMock.mock.calls.filter(([path]) => path.startsWith("/tasks/"))).toEqual([]);
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Loading pending decisions");

    // Tree resolves with [task_tree_first, task_tree_second]; only task_tree_first is fetched (strict budget of 1).
    treeDeferred.resolve({
      directions: [{
        id: "dir_core",
        name: "Core Platform",
        running: false,
        counts: { working: 0, needs_you: 2, stuck: 0, review: 0 },
        tasks: [
          { id: "task_tree_first", title: "First tree ask", state: "needs_you" },
          { id: "task_tree_second", title: "Second tree ask", state: "needs_you" },
        ],
      }],
    });
    await flush();

    const fetchedTaskPaths = apiMock.mock.calls.filter(([path]) => path.startsWith("/tasks/")).map(([path]) => path);
    expect(fetchedTaskPaths).toEqual(["/tasks/task_tree_first"]);
    // task_tree_first turned out settled; we do NOT chain-fetch task_tree_second, and honestly report 1 remaining item.
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("1 item waiting in the list below or Needs you.");
  });

  it("discards out-of-order responses across same-task rounds, directions, managers, and identities", async () => {
    setRoster({
      default: "mgr_a",
      managers: [
        { id: "mgr_a", name: "Alpha", online: true },
        { id: "mgr_b", name: "Beta", online: true },
      ],
    });
    const pendingByKey = new Map<string, Deferred[]>();
    const enqueue = (key: string) => {
      const d = deferred();
      const list = pendingByKey.get(key) ?? [];
      list.push(d);
      pendingByKey.set(key, list);
      return d.promise;
    };

    apiMock.mockImplementation((path, init) => {
      const headers = (init as { headers?: Record<string, string> } | undefined)?.headers;
      const mgr = headers?.["X-Persona-Manager"] ?? "mgr_a";
      if (path === "/managers") {
        return Promise.resolve({
          default: "mgr_a",
          managers: [
            { id: "mgr_a", name: "Alpha", online: true },
            { id: "mgr_b", name: "Beta", online: true },
          ],
        });
      }
      if (path === "/assistant/leaders") {
        return Promise.resolve({
          leaders: [
            { id: "dir_a", name: "Direction A" },
            { id: "dir_b", name: "Direction B" },
          ],
        });
      }
      if (path === TREE_READ) {
        return Promise.resolve({
          directions: [
            { id: "dir_a", name: "Direction A", running: false, counts: { working: 0, needs_you: 1, stuck: 0, review: 0 }, tasks: [{ id: "task_a", title: "Task A", state: "needs_you" }] },
            { id: "dir_b", name: "Direction B", running: false, counts: { working: 0, needs_you: 1, stuck: 0, review: 0 }, tasks: [{ id: "task_b", title: "Task B", state: "needs_you" }] },
          ],
        });
      }
      if (path.startsWith("/tasks/")) {
        return enqueue(`${mgr}:${path}`);
      }
      return Promise.resolve({});
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    // 1. Same-task round out-of-order: round 1 still in flight when round 2 starts; round 2 resolves first, then round 1 resolves late.
    await act(async () => root.render(<DirectionDetail id="dir_a" manager="mgr_a" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(pendingByKey.get("mgr_a:/tasks/task_a")?.length).toBe(1);
    const round1Req = pendingByKey.get("mgr_a:/tasks/task_a")!.shift()!;

    await act(async () => { todoReadsChanged({ id: "task_a", manager: "mgr_a" }); });
    await flush();
    expect(pendingByKey.get("mgr_a:/tasks/task_a")?.length).toBe(1);
    const round2Req = pendingByKey.get("mgr_a:/tasks/task_a")!.shift()!;

    round2Req.resolve({
      task: {
        id: "task_a", title: "Task A", manager: "mgr_a", effective_direction_id: "dir_a", phase: "needs_you",
        notes: "", created_at: iso(HOUR), updated_at: iso(10_000), done_at: null, quiet: false, agents: [],
        ask: { outcome: "decide", verdict: "R2", headline: "Round 2 question", asked_at: iso(10_000), cost_of_waiting: "Round 2 cost" },
      },
      criteria: [], rounds: [], decisions: [],
    });
    await flush();
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Round 2 cost");

    round1Req.resolve({
      task: {
        id: "task_a", title: "Task A", manager: "mgr_a", effective_direction_id: "dir_a", phase: "needs_you",
        notes: "", created_at: iso(HOUR), updated_at: iso(HOUR), done_at: null, quiet: false, agents: [],
        ask: { outcome: "decide", verdict: "R1", headline: "Stale Round 1 question", asked_at: iso(HOUR), cost_of_waiting: "Stale Round 1 cost" },
      },
      criteria: [], rounds: [], decisions: [],
    });
    await flush();
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Round 2 cost");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).not.toContain("Stale Round 1 cost");

    // 2. Direction switch: start dir_b, then switch token (identity change) and ensure stale response is dropped.
    await act(async () => root.render(<DirectionDetail id="dir_b" manager="mgr_a" />));
    await flush();
    const staleIdentityReq = pendingByKey.get("mgr_a:/tasks/task_b")!.shift()!;
    await act(async () => { setToken("identity-b-token"); });
    await flush();
    staleIdentityReq.resolve({
      task: {
        id: "task_b", title: "Task B", manager: "mgr_a", effective_direction_id: "dir_b", phase: "needs_you",
        notes: "", created_at: iso(HOUR), updated_at: iso(HOUR), done_at: null, quiet: false, agents: [],
        ask: { outcome: "decide", verdict: "Old identity", headline: "Old identity question", asked_at: iso(HOUR), cost_of_waiting: "Old identity cost" },
      },
      criteria: [], rounds: [], decisions: [],
    });
    await flush();
    expect(host.textContent).not.toContain("Old identity cost");

    // 3. Manager switch with identical direction ID and task ID: late mgr_a response never overwrites mgr_b.
    await act(async () => root.unmount());
    resetScopedDirectionTrees();
    pendingByKey.clear();
    root = createRoot(host);
    await act(async () => root.render(<DirectionDetail id="dir_a" manager="mgr_a" />));
    await flush();
    const staleMgrAReq = pendingByKey.get("mgr_a:/tasks/task_a")!.shift()!;
    await act(async () => root.render(<DirectionDetail id="dir_a" manager="mgr_b" />));
    await flush();
    const mgrBReq = pendingByKey.get("mgr_b:/tasks/task_a")!.shift()!;
    mgrBReq.resolve({
      task: {
        id: "task_a", title: "Task A", manager: "mgr_b", effective_direction_id: "dir_a", phase: "needs_you",
        notes: "", created_at: iso(HOUR), updated_at: iso(HOUR), done_at: null, quiet: false, agents: [],
        ask: { outcome: "decide", verdict: "V-Beta", headline: "Beta question", asked_at: iso(HOUR), cost_of_waiting: "Beta waits" },
      },
      criteria: [], rounds: [], decisions: [],
    });
    await flush();
    staleMgrAReq.resolve({
      task: {
        id: "task_a", title: "Task A", manager: "mgr_a", effective_direction_id: "dir_a", phase: "needs_you",
        notes: "", created_at: iso(HOUR), updated_at: iso(HOUR), done_at: null, quiet: false, agents: [],
        ask: { outcome: "decide", verdict: "V-Alpha", headline: "Alpha question", asked_at: iso(HOUR), cost_of_waiting: "Stale Alpha waits" },
      },
      criteria: [], rounds: [], decisions: [],
    });
    await flush();
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Beta waits");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).not.toContain("Stale Alpha waits");
  });

  it("refreshes leader progress live while open, recovers from transient task-detail errors, and collapses 4,000-char notes by default", async () => {
    setRoster({
      default: "assistant",
      managers: [{ id: "assistant", name: "Home", online: true }],
    });
    const longNotes = "Maintain predictable startup latency and clean scope boundaries. ".repeat(65).trim();
    expect(longNotes.length).toBeGreaterThan(3900);

    let reportVersion = 1;
    let taskAttempt = 0;
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return {
          leaders: [{
            id: "dir_core",
            name: "Core Platform",
            notes: longNotes,
            notes_at: iso(2 * HOUR),
            progress: {
              reached: reportVersion === 1 ? "Initial telemetry report v1" : "Updated milestone report v2",
              at: reportVersion === 1 ? iso(HOUR) : iso(60_000),
            },
          }],
        };
      }
      if (path === TREE_READ) {
        return {
          directions: [{
            id: "dir_core",
            name: "Core Platform",
            running: false,
            counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
            tasks: [{ id: "task_flaky", title: "Confirm migration window", state: "needs_you" }],
          }],
        };
      }
      if (path === "/tasks/task_flaky") {
        taskAttempt += 1;
        if (taskAttempt === 1) throw new Error("temporary network timeout");
        return {
          task: {
            id: "task_flaky", title: "Confirm migration window", manager: "assistant", effective_direction_id: "dir_core",
            phase: "needs_you", notes: "", created_at: iso(HOUR), updated_at: iso(10_000), done_at: null, quiet: false, agents: [],
            ask: {
              outcome: "decide",
              verdict: "Window ready",
              headline: "Run schema cutover tonight?",
              asked_at: iso(10_000),
              cost_of_waiting: "Holds back next sprint migration",
            },
          },
          criteria: [], rounds: [], decisions: [],
        };
      }
      return {};
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    // Long 4,000-char notes start clamped to 3 lines with an expand/collapse toggle.
    const notesBody = host.querySelector('[data-testid="direction-summary-notes-body"]')!;
    const toggleBtn = host.querySelector<HTMLButtonElement>('[data-testid="direction-summary-notes-toggle"]')!;
    expect(notesBody.className).toContain("line-clamp-3");
    expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");
    expect(toggleBtn.textContent).toBe("Show full notes");

    await act(async () => toggleBtn.click());
    expect(notesBody.className).not.toContain("line-clamp-3");
    expect(toggleBtn.getAttribute("aria-expanded")).toBe("true");
    expect(toggleBtn.textContent).toBe("Show less");

    await act(async () => toggleBtn.click());
    expect(notesBody.className).toContain("line-clamp-3");
    expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");

    // Transient task-detail error shows honest detail-unavailable notice without locking out future recovery.
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).toContain("Initial telemetry report v1");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Couldn't load question details right now.");

    // A real hub directions frame (unstamped: the built-in assistant) refreshes BOTH the leader progress report
    // AND recovers the failed task detail, without any manual todo reset.
    reportVersion = 2;
    await act(async () => { emitHub("directions"); });
    await waitFor(() => Boolean(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent?.includes("Updated milestone report v2")));
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).not.toContain("Initial telemetry report v1");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Run schema cutover tonight?");
    expect(host.querySelector('[data-testid="direction-summary-cost-of-waiting"]')?.textContent).toContain("Holds back next sprint migration");
  });

  it("matches unstamped hub directions frames to the built-in assistant when another manager is the roster default (P2 #2)", async () => {
    setRoster({
      default: "mgr_a",
      managers: [
        { id: "mgr_a", name: "Alpha", online: true },
        { id: "assistant", name: "Home", online: true, builtin: true },
      ],
    });
    let progressVersion = 1;
    let taskAttempt = 0;
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return {
          leaders: [{
            id: "dir_core",
            name: "Core Platform",
            progress: {
              reached: progressVersion === 1 ? "Old report" : "New report",
              at: iso(HOUR),
            },
          }],
        };
      }
      if (path === TREE_READ) {
        return {
          directions: [{
            id: "dir_core",
            name: "Core Platform",
            running: false,
            counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
            tasks: [{ id: "task_ask", title: "Approve rollout", state: "needs_you" }],
          }],
        };
      }
      if (path === "/tasks/task_ask") {
        taskAttempt += 1;
        if (taskAttempt === 1) throw new Error("temporary network timeout");
        return {
          task: {
            id: "task_ask", title: "Approve rollout", manager: "assistant", effective_direction_id: "dir_core",
            phase: "needs_you", notes: "", created_at: iso(HOUR), updated_at: iso(5_000), done_at: null, quiet: false, agents: [],
            ask: {
              outcome: "decide",
              verdict: "Ready",
              headline: "Run cutover tonight?",
              asked_at: iso(5_000),
              cost_of_waiting: "Slips release",
            },
          },
          criteria: [], rounds: [], decisions: [],
        };
      }
      return {};
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    await act(async () => root.render(<DirectionDetail id="dir_core" manager="assistant" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).toContain("Old report");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Couldn't load question details right now.");
    const leadersBefore = apiMock.mock.calls.filter(([path]) => path === "/assistant/leaders").length;
    const treesBefore = apiMock.mock.calls.filter(([path]) => path === TREE_READ).length;

    progressVersion = 2;
    await act(async () => { emitHub("directions"); });
    await waitFor(() => Boolean(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent?.includes("New report")));
    await waitFor(() => Boolean(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent?.includes("Run cutover tonight?")));
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).not.toContain("Old report");
    expect(host.querySelector('[data-testid="direction-summary-cost-of-waiting"]')?.textContent).toContain("Slips release");
    expect(apiMock.mock.calls.filter(([path]) => path === "/assistant/leaders").length).toBeGreaterThan(leadersBefore);
    expect(apiMock.mock.calls.filter(([path]) => path === TREE_READ).length).toBeGreaterThan(treesBefore);
  });

  it("keeps unstamped built-in assistant frames from polluting another manager's direction detail (P2 #2)", async () => {
    setRoster({
      default: "mgr_a",
      managers: [
        { id: "mgr_a", name: "Alpha", online: true },
        { id: "mgr_b", name: "Beta", online: true },
        { id: "assistant", name: "Home", online: true, builtin: true },
      ],
    });
    let leadersVersion = 1;
    let taskAttempt = 0;
    apiMock.mockImplementation(async (path, init) => {
      const headers = (init as { headers?: Record<string, string> } | undefined)?.headers;
      const mgr = headers?.["X-Persona-Manager"] ?? "mgr_a";
      if (path === "/assistant/leaders") {
        return {
          leaders: [{
            id: "dir_shared",
            name: mgr === "mgr_b" ? "Beta Direction" : "Other Direction",
            progress: {
              reached: leadersVersion === 1 ? "Beta report v1" : "Beta report v2",
              at: iso(HOUR),
            },
          }],
        };
      }
      if (path === TREE_READ) {
        return {
          directions: [{
            id: "dir_shared",
            name: mgr === "mgr_b" ? "Beta Direction" : "Other Direction",
            running: false,
            counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
            tasks: [{ id: "task_shared", title: "Beta ask", state: "needs_you" }],
          }],
        };
      }
      if (path === "/tasks/task_shared") {
        taskAttempt += 1;
        if (taskAttempt === 1) throw new Error("temporary network timeout");
        return {
          task: {
            id: "task_shared", title: "Beta ask", manager: mgr, effective_direction_id: "dir_shared",
            phase: "needs_you", notes: "", created_at: iso(HOUR), updated_at: iso(5_000), done_at: null, quiet: false, agents: [],
            ask: {
              outcome: "decide",
              verdict: "Ready",
              headline: "Beta question?",
              asked_at: iso(5_000),
              cost_of_waiting: "Beta cost",
            },
          },
          criteria: [], rounds: [], decisions: [],
        };
      }
      return {};
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    await act(async () => root.render(<DirectionDetail id="dir_shared" manager="mgr_b" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).toContain("Beta report v1");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Couldn't load question details right now.");
    const calls = () => ({
      leaders: apiMock.mock.calls.filter(([path]) => path === "/assistant/leaders").length,
      trees: apiMock.mock.calls.filter(([path]) => path === TREE_READ).length,
      tasks: apiMock.mock.calls.filter(([path]) => path === "/tasks/task_shared").length,
    });
    const before = calls();

    // Unstamped frames belong to the built-in assistant, never to mgr_b: ignored for refresh and revalidation.
    await act(async () => { emitHub("directions"); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 220)); });
    await flush();
    expect(calls()).toEqual(before);
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).toContain("Beta report v1");
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).not.toContain("Beta report v2");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Couldn't load question details right now.");

    // A frame stamped with the viewed manager does refresh and recover the failed detail.
    leadersVersion = 2;
    await act(async () => { emitHub("directions", { manager: "mgr_b" }); });
    await waitFor(() => Boolean(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent?.includes("Beta report v2")));
    await waitFor(() => Boolean(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent?.includes("Beta question?")));
    expect(calls().tasks).toBe(before.tasks + 1);
  });

  it.each([
    { label: "default assistant, route follows default", defaultManager: "assistant", named: undefined, effective: "assistant", refreshes: true },
    { label: "default assistant, route explicitly shows another manager", defaultManager: "assistant", named: "mgr_b", effective: "mgr_b", refreshes: false },
    { label: "default mgr_a, route explicitly shows assistant", defaultManager: "mgr_a", named: "assistant", effective: "assistant", refreshes: true },
    { label: "default mgr_a, route follows default", defaultManager: "mgr_a", named: undefined, effective: "mgr_a", refreshes: false },
  ])("routes unstamped hub directions frames by built-in manager semantics ($label)", async ({ defaultManager, named, effective, refreshes }) => {
    setRoster({
      default: defaultManager,
      managers: [
        { id: "assistant", name: "Home", online: true, builtin: true },
        { id: "mgr_a", name: "Alpha", online: true },
        { id: "mgr_b", name: "Beta", online: true },
      ],
    });
    let progressVersion = 1;
    let taskAttempt = 0;
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return {
          leaders: [{
            id: "dir_core",
            name: "Core Platform",
            progress: { reached: `Report v${progressVersion}`, at: iso(HOUR) },
          }],
        };
      }
      if (path === TREE_READ) {
        return {
          directions: [{
            id: "dir_core",
            name: "Core Platform",
            running: false,
            counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
            tasks: [{ id: "task_shared", title: "Approve rollout", state: "needs_you" }],
          }],
        };
      }
      if (path === "/tasks/task_shared") {
        taskAttempt += 1;
        if (taskAttempt === 1) throw new Error("temporary network timeout");
        return {
          task: {
            id: "task_shared", title: "Approve rollout", manager: effective, effective_direction_id: "dir_core",
            phase: "needs_you", notes: "", created_at: iso(HOUR), updated_at: iso(5_000), done_at: null, quiet: false, agents: [],
            ask: {
              outcome: "decide",
              verdict: "Ready",
              headline: "Run cutover tonight?",
              asked_at: iso(5_000),
              cost_of_waiting: "Slips release",
            },
          },
          criteria: [], rounds: [], decisions: [],
        };
      }
      return {};
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    await act(async () => root.render(<DirectionDetail id="dir_core" {...(named === undefined ? {} : { manager: named })} />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).toContain("Report v1");
    expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Couldn't load question details right now.");
    const counts = () => ({
      leaders: apiMock.mock.calls.filter(([path]) => path === "/assistant/leaders").length,
      trees: apiMock.mock.calls.filter(([path]) => path === TREE_READ).length,
      tasks: apiMock.mock.calls.filter(([path]) => path === "/tasks/task_shared").length,
    });
    const before = counts();

    progressVersion = 2;
    await act(async () => { emitHub("directions"); });
    if (refreshes) {
      await waitFor(() => Boolean(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent?.includes("Report v2")));
      await waitFor(() => Boolean(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent?.includes("Run cutover tonight?")));
      expect(counts().leaders).toBeGreaterThan(before.leaders);
      expect(counts().trees).toBeGreaterThan(before.trees);
      expect(counts().tasks).toBeGreaterThan(before.tasks);
    } else {
      await act(async () => { await new Promise((resolve) => setTimeout(resolve, 220)); });
      await flush();
      expect(counts()).toEqual(before);
      expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).toContain("Report v1");
      expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).not.toContain("Report v2");
      expect(host.querySelector('[data-testid="direction-summary-decision"]')?.textContent).toContain("Couldn't load question details right now.");
      expect(taskAttempt).toBe(1);
    }
  });

  it("coalesces bursts of matching directions frames into a single live refresh (P2 #1)", async () => {
    setRoster({
      default: "assistant",
      managers: [{ id: "assistant", name: "Home", online: true }],
    });
    let version = 1;
    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return {
          leaders: [{
            id: "dir_core",
            name: "Core Platform",
            progress: { reached: `Report v${version}`, at: iso(HOUR) },
          }],
        };
      }
      if (path === TREE_READ) {
        return {
          directions: [{
            id: "dir_core",
            name: "Core Platform",
            running: false,
            counts: { working: 0, needs_you: 0, stuck: 0, review: 0 },
            tasks: [],
          }],
        };
      }
      return {};
    });
    seed({ todos: [], todosLoaded: true, todosSupported: true, assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true } });

    await act(async () => root.render(<DirectionDetail id="dir_core" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    const leaders = () => apiMock.mock.calls.filter(([path]) => path === "/assistant/leaders").length;
    const trees = () => apiMock.mock.calls.filter(([path]) => path === TREE_READ).length;
    expect(leaders()).toBe(1);
    expect(trees()).toBe(1);

    version = 2;
    await act(async () => {
      for (let i = 0; i < 8; i += 1) emitHub("directions");
    });
    // The burst is coalesced, not a per-frame storm.
    expect(leaders()).toBe(1);
    await waitFor(() => leaders() === 2);
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 220)); });
    await flush();
    expect(leaders()).toBe(2);
    expect(trees()).toBe(2);
    expect(host.querySelector('[data-testid="direction-summary-reached"]')?.textContent).toContain("Report v2");
  });

  it("isolates DirectionSummary lazy load failure inside local ErrorBoundary while keeping task list, Back, and task links working (P1-5)", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    vi.resetModules();
    vi.doMock("../../pages/direction-summary/DirectionSummary", () => {
      throw new Error("ChunkLoadError: 404 DirectionSummary.js");
    });

    try {
      const { initI18n: initIsolatedI18n, t: tIsolated } = await import("../../i18n");
      await initIsolatedI18n("en");
      const { DirectionDetail: IsolatedDirectionDetail } = await import("./DirectionDetail");
      const { setRoster: setIsolatedRoster } = await import("../../lib/managers");
      const { getState: getIsolatedState } = await import("../../lib/store");
      setIsolatedRoster({
        default: "assistant",
        managers: [{ id: "assistant", name: "Home", online: true }],
      });
      Object.assign(getIsolatedState() as unknown as Record<string, unknown>, {
        todos: [],
        todosLoaded: true,
        todosSupported: true,
        assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
      });
      apiMock.mockImplementation(async (path) => {
        if (path === "/assistant/leaders") {
          return { leaders: [{ id: "dir_core", name: "Core Platform", notes: "Notes" }] };
        }
        if (path === TREE_READ) {
          return {
            directions: [{
              id: "dir_core",
              name: "Core Platform",
              running: false,
              counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
              tasks: [
                { id: "task_keep_1", title: "Primary task remains usable", state: "needs_you" },
                { id: "task_keep_2", title: "Secondary task remains usable", state: "planned" },
              ],
            }],
          };
        }
        return {};
      });

      history.pushState({ fromTodos: true }, "", "/tasks?direction=dir_core&manager=assistant");
      const backSpy = vi.spyOn(history, "back").mockImplementation(() => {});

      await act(async () => root.render(<IsolatedDirectionDetail id="dir_core" manager="assistant" />));
      await act(async () => { await vi.dynamicImportSettled(); });
      await flush();

      // Summary failure is strictly isolated inside the summary slot.
      expect(host.querySelector('[data-testid="direction-summary-error"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="direction-summary"]')).toBeNull();

      // Heading, original task list, task click navigation, and Back button all remain fully operational.
      expect(host.querySelector("h1")?.textContent).toBe("Core Platform");
      const list = host.querySelector('[data-testid="direction-detail-todos-summary"]')!;
      expect(list).not.toBeNull();
      expect([...list.querySelectorAll("li > button > span:first-child")].map((row) => row.textContent)).toEqual([
        "Primary task remains usable",
        "Secondary task remains usable",
      ]);

      const backBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
        b.textContent?.includes(tIsolated("todos.back_to_list")),
      )!;
      expect(backBtn).toBeDefined();
      await act(async () => backBtn.click());
      expect(backSpy).toHaveBeenCalledTimes(1);

      await act(async () => list.querySelector<HTMLButtonElement>("li button")!.click());
      expect(parse(location.pathname, location.search)).toEqual({ name: "todos", id: "task_keep_1", manager: "assistant" });
    } finally {
      vi.doUnmock("../../pages/direction-summary/DirectionSummary");
      vi.resetModules();
    }
  });

  it("keeps legacy /tasks?direction=...&manager=... deep links, back routing, and task navigation intact", async () => {
    setRoster({
      default: "mgr_a",
      managers: [
        { id: "mgr_a", name: "Alpha", online: true },
        { id: "mgr_b", name: "Beta", online: true },
      ],
    });
    expect(parse("/tasks", "?direction=dir_legacy&manager=mgr_b")).toEqual({
      name: "tasks",
      direction: "dir_legacy",
      manager: "mgr_b",
    });

    apiMock.mockImplementation(async (path) => {
      if (path === "/assistant/leaders") {
        return { leaders: [{ id: "dir_legacy", name: "Legacy Direction", notes: "Keep links working." }] };
      }
      return {};
    });
    seed({
      todos: [
        makeTodo("task_link_1", "Inspect migration", {
          manager: "mgr_b",
          effective_direction_id: "dir_legacy",
          ask: {
            outcome: "decide",
            verdict: "Ready to migrate?",
            headline: "Proceed with table swap?",
            asked_at: iso(HOUR),
            cost_of_waiting: "Backfill window closes tonight",
          },
        }),
      ],
      todosLoaded: true,
      todosSupported: true,
      assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    });

    history.replaceState(null, "", "/tasks?direction=dir_legacy&manager=mgr_b");
    await act(async () => root.render(<DirectionDetail id="dir_legacy" manager="mgr_b" backRoute={{ name: "tasks", manager: "mgr_b" }} />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    // Clicking the pending task in the summary navigates with manager=mgr_b preserved.
    const summaryTaskBtn = host.querySelector<HTMLButtonElement>('[data-testid="direction-summary-decision"] button')!;
    expect(summaryTaskBtn).not.toBeNull();
    await act(async () => summaryTaskBtn.click());
    expect(parse(location.pathname, location.search)).toEqual({ name: "todos", id: "task_link_1", manager: "mgr_b" });

    // Back button returns to backRoute ({ name: "tasks", manager: "mgr_b" }).
    const backBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.includes(t("todos.back_to_list")),
    )!;
    await act(async () => backBtn.click());
    expect(parse(location.pathname, location.search)).toEqual({ name: "tasks", manager: "mgr_b" });
  });

  it("isolates two managers sharing the same direction ID and task ID and ignores suppressed asks", async () => {
    setRoster({
      default: "mgr_a",
      managers: [
        { id: "mgr_a", name: "Alpha", online: true },
        { id: "mgr_b", name: "Beta", online: true },
      ],
    });
    chooseManager("mgr_a");
    apiMock.mockImplementation(async (path, init) => {
      const headers = (init as { headers?: Record<string, string> } | undefined)?.headers;
      const mgr = headers?.["X-Persona-Manager"];
      if (path === "/assistant/leaders") {
        if (mgr === "mgr_b") {
          return {
            leaders: [{
              id: "dir_shared",
              name: "Beta Core",
              notes: "Beta scope notes",
              progress: { reached: "Beta milestone 1", at: iso(HOUR) },
            }],
          };
        }
        return {
          leaders: [{
            id: "dir_shared",
            name: "Alpha Core",
            notes: "Alpha scope notes",
            progress: { reached: "Alpha milestone 1", at: iso(HOUR) },
          }],
        };
      }
      if (path === TREE_READ) {
        if (mgr === "mgr_b") {
          return {
            directions: [{
              id: "dir_shared",
              name: "Beta Core",
              running: false,
              counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
              tasks: [
                { id: "task_shared", title: "Beta decision", state: "needs_you" },
                { id: "task_deferred", title: "Deferred beta question", state: "needs_you" },
              ],
            }],
          };
        }
        return {
          directions: [{
            id: "dir_shared",
            name: "Alpha Core",
            running: true,
            counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
            tasks: [
              { id: "task_shared", title: "Alpha decision", state: "needs_you" },
              { id: "task_alpha_run", title: "Alpha live job", state: "working" },
            ],
          }],
        };
      }
      return {};
    });
    seed({
      todos: [
        // Unstamped default manager (mgr_a) row with same ID must never leak into mgr_b.
        makeTodo("task_shared", "Alpha decision", {
          effective_direction_id: "dir_shared",
          ask: {
            outcome: "decide",
            verdict: "Alpha verdict",
            headline: "Alpha question?",
            asked_at: iso(HOUR),
            cost_of_waiting: "Alpha cost must stay isolated",
          },
        }),
        makeTodo("task_shared", "Beta decision", {
          manager: "mgr_b",
          effective_direction_id: "dir_shared",
          ask: {
            outcome: "decide",
            verdict: "Beta verdict",
            headline: "Beta question?",
            asked_at: iso(HOUR),
            cost_of_waiting: "Beta rollout waits on your answer",
          },
        }),
        makeTodo("task_deferred", "Deferred beta question", {
          manager: "mgr_b",
          effective_direction_id: "dir_shared",
          ask: {
            outcome: "decide",
            verdict: "Deferred",
            headline: "Wait until tomorrow?",
            asked_at: "2026-12-28T05:00:00Z",
            cost_of_waiting: "Deferred cost must stay hidden",
          },
          decision_later: { round_at: "2026-12-28T05:00:00Z", later_until: "2026-12-29T05:00:00Z", receipt: "rcpt_1" as never },
        }),
      ],
      todosLoaded: true,
      todosSupported: true,
      assistant: { machine_id: "m1", main: "main", conversations: [], todos_v2: true },
    });

    await act(async () => root.render(<DirectionDetail id="dir_shared" manager="mgr_b" />));
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();

    expect(host.querySelector("h1")?.textContent).toBe("Beta Core");
    const overview = host.querySelector('[data-testid="direction-summary"]')!;
    expect(overview.textContent).toContain("Beta scope notes");
    expect(overview.textContent).toContain("Beta milestone 1");
    expect(overview.textContent).toContain("Beta question?");
    expect(overview.textContent).toContain("Beta rollout waits on your answer");
    expect(overview.textContent).not.toContain("Alpha scope notes");
    expect(overview.textContent).not.toContain("Alpha milestone 1");
    expect(overview.textContent).not.toContain("Alpha live job");
    expect(overview.textContent).not.toContain("Alpha question?");
    expect(overview.textContent).not.toContain("Alpha cost must stay isolated");
    expect(overview.textContent).not.toContain("Deferred cost must stay hidden");
  });
});
