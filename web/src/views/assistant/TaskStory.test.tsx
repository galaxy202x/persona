// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { evidenceAuthorLabel } from "../../lib/evidence-author";
import { CriterionLine } from "./CriterionLine";
import { reset } from "../../lib/store";
import { todoReadsChanged } from "../../lib/todo-read-changes";
import { invalidateDomainDetailCache } from "../../lib/domain-detail-cache";
import type { TaskGlance } from "../../lib/task-glance";
import { taskStory, type TaskStory as TaskStoryData } from "../../lib/task-story";
import type { TodoJourney } from "../../lib/task-story-journey";
import { fetchTodoJourney } from "../../lib/task-story-journey";
import type { Todo } from "../../lib/todos";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { visibleTaskStoryPlacements } from "./task-story-placements.test-fixture";
import {
  TaskStoryDiagramScene,
  TaskStoryJourney,
  TaskStoryJourneyProvider,
  TaskStoryLatestChange,
  TaskStoryScene,
  TaskStoryServedCriteria,
  TaskStorySummary,
} from "./TaskStory";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const NOW = Date.parse("2026-12-24T12:00:00Z");
const at = (minutesAgo: number) => new Date(NOW - minutesAgo * 60_000).toISOString();
const glance: TaskGlance = { state: "working", status: { tone: "working", icon: "play", text: "Working" } };

function todo(over: Partial<Todo> = {}): Todo {
  return { id: "story-task", title: "Story fixture", created_at: at(100), updated_at: at(1), done_at: null, agents: [], ...over };
}

const journey: TodoJourney = {
  todo_id: "story-task",
  title: "Story fixture",
  events: [
    { id: "created", at: at(100), category: "lifecycle", code: "created", params: {} },
    { id: "decision", at: at(50), category: "supervision", code: "decision_recorded", params: { question: "Proceed?", choice: "Yes" } },
    { id: "merged", at: at(5), category: "pr", code: "pr_merged", params: { pr_title: "PR #17" }, url: "https://example.com/pull/17" },
  ],
  count: 3,
  next_action: { action: "verify_work", reason: "accepted_user_check", age_seconds: 0 },
  history_limits: ["reviews_bounded"],
};

vi.mock("../../lib/task-story-journey", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/task-story-journey")>();
  return { ...actual, fetchTodoJourney: vi.fn() };
});

vi.mock("../../lib/link-more", async (original) => {
  const actual = await original<typeof import("../../lib/link-more")>();
  return { ...actual, hubLinkTarget: (url: string) => {
    const parsed = new URL(url);
    if (parsed.hostname !== "hub.example.com" || !parsed.pathname.startsWith("/persona/")) return actual.hubLinkTarget(url);
    return { pathname: parsed.pathname.slice("/persona".length), search: parsed.search, hash: parsed.hash,
      path: parsed.pathname.slice("/persona".length) + parsed.search + parsed.hash };
  } };
});

const diagramHost = vi.hoisted(() => ({ visible: false }));
vi.mock("../tasks/tasks-detail-toolbar-placements", async (original) => {
  const actual = await original<typeof import("../tasks/tasks-detail-toolbar-placements")>();
  const visible = { effective: ["web:regular", "web:compact"].map((scope) => ({
    scope, region_id: actual.TASKS_DETAIL_TOOLBAR_REGION,
    entries: [{ id: actual.TASKS_STORY_DIAGRAM, visibility: "pinned", binding: { hosts: ["web"] } }],
  })) } as unknown as PublicPlacements;
  return { ...actual, projectTasksDetailToolbar: (_: PublicPlacements | undefined, form: "regular" | "compact") =>
    actual.projectTasksDetailToolbar(diagramHost.visible ? visible : undefined, form) };
});

const storyHost = vi.hoisted(() => ({ visible: true }));
vi.mock("./task-story-placements", async (original) => {
  const actual = await original<typeof import("./task-story-placements")>();
  return { ...actual, projectTaskStory: () => actual.projectTaskStory(storyHost.visible ? visibleTaskStoryPlacements : undefined, "regular") };
});

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  reset();
  setToken("tok-test");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.mocked(fetchTodoJourney).mockReset().mockResolvedValue(journey);
  diagramHost.visible = false;
  storyHost.visible = true;
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

function render(node: ReactNode) {
  act(() => root.render(node));
}

function journeyScene(row: Todo) {
  return <TaskStoryJourneyProvider todo={row}><TaskStoryJourney todo={row} /></TaskStoryJourneyProvider>;
}

function TaskStoryCriteria({ story }: { story: TaskStoryData; todo: Todo }) {
  return <section data-task-story-criteria><ul>{story.criteria.map((criterion, index) => {
    const { entry, confidence } = criterion;
    const state = entry.mark === "dropped" ? t("task-story.criterion_dropped")
      : entry.mark === "met" && confidence === "reported" ? t("task-story.criterion_reported_met")
        : entry.mark === "met" && confidence === "unknown" ? t("task-story.criterion_met_unknown")
          : entry.mark === "met" ? t("task-story.criterion_verified_short") : t(`criterion-review.acceptance_${entry.mark}`);
    return <CriterionLine key={index} text={entry.criterion} mark={entry.mark} state={state} evidence={entry.evidence}
      confidence={confidence} byline={evidenceAuthorLabel(entry.by)} bylineAt={entry.at} />;
  })}</ul></section>;
}

async function flush() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}

describe("Task Story evidence presentation", () => {
  it("draws an agent-met criterion as reported, never as verified", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        done_when: ["The result is live"],
        criteria: [{ criterion: "The result is live", state: "met", by: "agent:m1/worker", evidence: "The Agent said it checked", at: at(2) }],
      },
    });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryCriteria todo={row} story={story} />);
    const criterion = host.querySelector<HTMLElement>("[data-task-story-criterion]")!;
    expect(criterion.dataset.storyConfidence).toBe("reported");
    expect(criterion.textContent).toContain("Reported met");
    expect(criterion.textContent).not.toContain("Verified");
    expect(criterion.querySelector("button .text-green")).toBeNull();
    act(() => criterion.querySelector<HTMLButtonElement>("button")!.click());
    expect(criterion.textContent).toContain("The Agent said it checked");
    expect(criterion.querySelector("[data-task-story-criterion-source]")?.textContent).toMatch(/^Agent · /);
  });

  it("links a merged change while keeping deployment unknown or reported separate", () => {
    const row = todo({
      delivery: { state: "merged" },
      pr_status: { url: "https://example.com/pull/17", title: "PR #17", state: "merged", draft: false, review: "approved", checks: "success", conflicts: false, checked_at: at(5) },
      supervision: { supervisor: "main", progress: { kind: "done", text: "Deployed to production", at: at(1) } },
    });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    const latest = host.querySelector<HTMLElement>("[data-task-story-latest]")!;
    expect(latest.textContent).toContain("PR #17 merged · not deployed");
    expect(latest.querySelector("a[href='https://example.com/pull/17']")).not.toBeNull();
    expect(latest.querySelector("[data-task-story-reported]")?.textContent).toContain("Deployed to production");
    expect(latest.querySelector("[data-task-story-reported]")?.getAttribute("data-story-confidence")).toBe("reported");
    expect(latest.textContent).not.toContain("Deployment verified");
  });

  it("shows unknown as-of and unknown verified change instead of inferring them", () => {
    const row = todo();
    render(<TaskStorySummary todo={row} glance={glance} showStatus />);
    expect(host.querySelector("[data-task-story-as-of-unknown]")?.textContent).toBe("As of unknown");
    expect(host.querySelector("[data-task-story-latest]")?.textContent).toContain("Latest verified change: unknown");
    expect(host.querySelector("[data-task-story-as-of]")).toBeNull();
  });

  it("keeps the worker count separate from an unknown latest change in a full summary", () => {
    const row = todo({ agents: ["one", "two"].map((session_id) => ({ machine_id: "demo", session_id, linked_at: at(2) })) });
    render(<TaskStorySummary todo={row} glance={glance} />);
    expect(host.querySelector("[data-task-story-latest]")?.textContent).toContain("unknown 2 workers");
  });

  it("orders the scene, folds origin/prior decisions and keeps raw history out of material Journey", async () => {
    const row = todo();
    const action = vi.fn();
    render(<TaskStoryScene todo={row} glance={glance}
      current={<div data-testid="current-slot">Current</div>}
      decision={<button data-testid="decision-slot" onClick={action}>Existing decision action</button>}
      criteria={<div data-testid="criteria-slot">Criteria</div>}
      origin={<div data-testid="origin-slot">Original request</div>}>
      <div data-testid="actions-slot">Existing task actions</div>
    </TaskStoryScene>);
    const scene = host.querySelector<HTMLElement>("[data-task-story-scene]")!;
    expect(scene.children[0].querySelector("[data-testid=current-slot]")).not.toBeNull();
    expect(scene.children[1].getAttribute("data-testid")).toBe("decision-slot");
    expect(scene.children[2].getAttribute("data-testid")).toBe("criteria-slot");
    expect(scene.children[3].querySelector("[data-testid=origin-slot]")).toBeNull();
    expect(scene.children[4].getAttribute("data-task-story-history")).not.toBeNull();
    expect(scene.children[5].getAttribute("data-testid")).toBe("actions-slot");
    expect(scene.querySelectorAll("[data-testid=decision-slot]")).toHaveLength(1);
    act(() => scene.querySelector<HTMLButtonElement>("[data-testid=decision-slot]")!.click());
    expect(action).toHaveBeenCalledTimes(1);

    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(vi.mocked(fetchTodoJourney)).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-task-story-history] [data-task-story-event='pr_merged']")).not.toBeNull();
    expect(host.querySelectorAll("[data-task-story-history] [data-task-story-event]")).toHaveLength(1);
    const originToggle = scene.children[3].querySelector<HTMLButtonElement>("button")!;
    act(() => originToggle.click());
    expect(host.querySelector("[data-testid=origin-slot]")).not.toBeNull();
    expect(host.querySelector("[data-task-story-event='created']")).not.toBeNull();
    expect(host.querySelector("[data-task-story-event='decision_recorded']")).not.toBeNull();
    expect(host.querySelector("[data-task-story-history] [data-task-story-event='decision_recorded']")).toBeNull();
  });

  it("localizes dropped criteria and never paints non-met states green", () => {
    const row = todo();
    const story = {
      ...taskStory({ todo: row, now: NOW }),
      criteria: [
        { entry: { criterion: "Removed from scope", mark: "dropped" }, confidence: "unknown" },
        { entry: { criterion: "Checked missing", mark: "missing" }, confidence: "verified" },
        { entry: { criterion: "Reported missing", mark: "missing" }, confidence: "reported" },
        { entry: { criterion: "Checked stale", mark: "stale" }, confidence: "verified" },
        { entry: { criterion: "Checked open", mark: "open" }, confidence: "verified" },
      ],
    } satisfies TaskStoryData;
    render(<TaskStoryCriteria todo={row} story={story} />);
    expect(host.textContent).toContain("Dropped");
    expect(host.textContent).not.toContain("criterion-review.acceptance_dropped");
    const rows = [...host.querySelectorAll<HTMLElement>("[data-task-story-criterion]")];
    for (const criterion of rows) expect(criterion.querySelector(".text-green")).toBeNull();
    expect(rows[1].querySelector(".text-red")).not.toBeNull();
    expect(rows[2].querySelector(".text-red")).not.toBeNull();
    expect(rows[3].querySelector(".text-orange")).not.toBeNull();
    expect(rows[4].querySelector(".text-ink-3")).not.toBeNull();
  });

  it("preserves recorded evidence when a safe URL is a filtered self-link", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        reviews: [{ at: at(2), verdict: "accepted", link: "https://example.com/todos/story-task", note: "Recorded review evidence" }],
      },
    });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    expect(host.querySelector("[data-task-story-evidence-text]")?.textContent).toBe("Recorded review evidence");
    expect(host.querySelector("a[href*='todos/story-task']")).toBeNull();
  });

  it("preserves recorded evidence for a self-link through the hub's sub-path public URL", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        reviews: [{ at: at(2), verdict: "accepted", link: "https://hub.example.com/persona/todos/story-task", note: "Sub-path proof" }],
      },
    });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    expect(host.querySelector("[data-task-story-evidence-text]")?.textContent).toBe("Sub-path proof");
    expect(host.querySelector("a")).toBeNull();
  });

  it("uses a safe deep link when a Journey event's primary URL is rejected", async () => {
    vi.mocked(fetchTodoJourney).mockResolvedValue({
      ...journey,
      events: [{ id: "merged-safe", at: at(2), category: "pr", code: "pr_merged", params: { pr_title: "PR safe" }, url: "", deep_link: "https://example.com/pull/safe" }],
    });
    render(journeyScene(todo()));
    await flush();
    expect(host.querySelector("[data-task-story-event='pr_merged'] a[href='https://example.com/pull/safe']")).not.toBeNull();
  });

  it("does not expose task A's Journey or verified change during a synchronous switch to task B", async () => {
    const aJourney = { ...journey, todo_id: "a", events: [{ id: "a-merge", at: at(2), category: "pr", code: "pr_merged", params: { pr_title: "PR A" }, url: "https://example.com/pull/a" }] };
    const bJourney = { ...journey, todo_id: "b", events: [{ id: "b-merge", at: at(1), category: "pr", code: "pr_merged", params: { pr_title: "PR B" }, url: "https://example.com/pull/b" }] };
    const pendingB = deferred<TodoJourney>();
    vi.mocked(fetchTodoJourney).mockImplementation((id) => id === "a" ? Promise.resolve(aJourney) : pendingB.promise);
    render(<TaskStoryScene todo={todo({ id: "a", title: "A" })} glance={glance} />);
    await flush();
    expect(host.textContent).toContain("PR A");
    render(<TaskStoryScene todo={todo({ id: "b", title: "B" })} glance={glance} />);
    expect(host.textContent).not.toContain("PR A");
    expect(host.querySelector("[data-task-story-history]")?.textContent).toContain("Reading Journey history");
    await act(async () => {
      pendingB.resolve(bJourney);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(host.textContent).toContain("PR B");
  });

  it("keeps loaded Journey history in place during a same-task refresh", async () => {
    const before = { ...journey, events: [{ id: "before", at: at(2), category: "pr", code: "pr_merged", params: { pr_title: "PR before" } }] };
    const after = { ...journey, events: [{ id: "after", at: at(1), category: "pr", code: "pr_merged", params: { pr_title: "PR after" } }] };
    const pending = deferred<TodoJourney>();
    vi.mocked(fetchTodoJourney).mockResolvedValueOnce(before).mockImplementationOnce(() => pending.promise);
    const row = todo({ updated_at: at(10) });
    render(journeyScene(row));
    await flush();
    expect(host.textContent).toContain("PR before");
    render(journeyScene({ ...row, updated_at: at(0) }));
    expect(host.textContent).toContain("PR before");
    expect(host.textContent).not.toContain("Reading Journey history");
    await act(async () => {
      pending.resolve(after);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(host.textContent).toContain("PR after");
    expect(host.textContent).not.toContain("PR before");
  });

  it("does not repeat ordinary progress text as evidence in compact or full mode", () => {
    const row = todo({ supervision: { supervisor: "main", progress: { kind: "progress", text: "Checking the build", at: at(1) } } });
    const story = taskStory({ todo: row, glance, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    expect(host.querySelector("[data-task-story-reported]")?.textContent?.split("Checking the build")).toHaveLength(2);
    expect(host.querySelector("[data-task-story-evidence-text]")).toBeNull();
    expect(host.querySelector("[data-task-story-evidence-ref]")).toBeNull();
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact />);
    expect(host.querySelector("[data-task-story-reported]")?.textContent?.split("Checking the build")).toHaveLength(2);
    expect(host.querySelector("[data-task-story-evidence-text]")).toBeNull();
    expect(host.querySelector("[data-task-story-evidence-ref]")).toBeNull();
  });

  it("labels a served run start as recorded, not verified, and shows its reason once", () => {
    const row = todo();
    const served = {
      task: { id: row.id, title_known: true, evidence: [] },
      current: { status: "working", delivery_state: "unknown", evidence: [] },
      next_action: { action: "monitor_running", reason: "agent_running", age_seconds: 0, evidence: [] },
      criteria_known: true,
      criteria: [],
      latest_change: { event_id: "run-started", code: "run_started", at: at(1), params: { note: "Worker booted" }, verification: "recorded", evidence: [{ kind: "journey_event", ref: "run-started" }] },
      blockers_known: true,
      blockers: [],
      pending_decision_known: true,
      pending_decision: null,
      prior_decisions_known: true,
      prior_decisions: [],
      as_of: at(0),
      source_revision: "recorded-revision",
      history_limits: [],
    };
    const story = taskStory({ todo: row, glance, journey: { ...journey, events: [], story: served }, now: NOW });
    render(<TaskStoryLatestChange story={story} todo={row} now={NOW} compact={false} />);
    const latest = host.querySelector<HTMLElement>("[data-task-story-latest]")!;
    expect(latest.textContent).toContain("Latest recorded change: Run started — Worker booted");
    expect(latest.textContent).not.toContain("Latest verified change: Run started");
    expect(latest.textContent?.split("Worker booted")).toHaveLength(2);
    expect(latest.querySelector("[data-story-verification='recorded']")).not.toBeNull();
  });

  it("shares one Journey read between the Core summary and history", async () => {
    const row = todo();
    render(<TaskStoryJourneyProvider todo={row}>
      <TaskStorySummary todo={row} glance={glance} />
      <TaskStoryJourney todo={row} />
    </TaskStoryJourneyProvider>);
    await flush();
    expect(vi.mocked(fetchTodoJourney)).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-task-story-latest]")?.textContent).toContain("PR #17 merged");
    expect(host.querySelector("[data-task-story-history] [data-task-story-event='pr_merged']")?.textContent).toContain("PR #17 merged");
  });

  it("retains loaded history and offers Retry when a same-task refresh fails", async () => {
    const before = { ...journey, events: [{ id: "before-error", at: at(2), category: "pr", code: "pr_merged", params: { pr_title: "PR before error" } }] };
    const after = { ...journey, events: [{ id: "after-error", at: at(1), category: "pr", code: "pr_merged", params: { pr_title: "PR after retry" } }] };
    vi.mocked(fetchTodoJourney).mockResolvedValueOnce(before).mockRejectedValueOnce(new Error("offline")).mockResolvedValueOnce(after);
    const row = todo({ updated_at: at(10) });
    render(journeyScene(row));
    await flush();
    expect(host.textContent).toContain("PR before error");
    render(journeyScene({ ...row, updated_at: at(0) }));
    await flush();
    expect(host.textContent).toContain("PR before error");
    expect(host.querySelector("[role=alert]")?.textContent).toContain("offline");
    const retry = [...host.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "Retry")!;
    act(() => retry.click());
    await flush();
    expect(host.textContent).toContain("PR after retry");
    expect(host.textContent).not.toContain("PR before error");
    expect(host.querySelector("[role=alert]")).toBeNull();
  });

  it("rereads only matching detail updates and discards late evidence from a superseded read", async () => {
    const row = todo({ manager: "team", card_version: "one" });
    const late = deferred<TodoJourney>();
    const fresh = { ...journey, events: [{ ...journey.events[2], params: { pr_title: "PR #18" }, url: "https://example.com/pull/18" }] };
    vi.mocked(fetchTodoJourney).mockResolvedValueOnce(journey).mockImplementationOnce(() => late.promise).mockResolvedValue(fresh);
    render(journeyScene(row));
    await flush();
    act(() => {
      todoReadsChanged({ id: row.id, manager: "other" });
      todoReadsChanged({ id: "other", manager: row.manager });
    });
    expect(fetchTodoJourney).toHaveBeenCalledTimes(1);
    act(() => todoReadsChanged({ id: row.id, manager: row.manager }));
    expect(fetchTodoJourney).toHaveBeenCalledTimes(2);
    render(journeyScene({ ...row, card_version: "two" }));
    await flush();
    expect(host.textContent).toContain("PR #18 merged");
    late.resolve(journey);
    await flush();
    expect(host.textContent).not.toContain("PR #17");
    act(() => todoReadsChanged("detail"));
    await flush();
    expect(fetchTodoJourney).toHaveBeenCalledTimes(4);
    act(() => todoReadsChanged());
    expect(fetchTodoJourney).toHaveBeenCalledTimes(4);
    invalidateDomainDetailCache();
    act(() => todoReadsChanged({ id: "other", manager: row.manager }));
    expect(fetchTodoJourney).toHaveBeenCalledTimes(4);
    act(() => todoReadsChanged());
    await flush();
    expect(fetchTodoJourney).toHaveBeenCalledTimes(5);
  });

  it("keeps served criterion evidence visible with default settings", async () => {
    storyHost.visible = false;
    const row = todo();
    vi.mocked(fetchTodoJourney).mockResolvedValue({
      ...journey,
      story: {
        task: { id: row.id, title: row.title, title_known: true, evidence: [] },
        current: { status: "working", delivery_state: "unknown", evidence: [] },
        next_action: { action: "verify_work", reason: "accepted_user_check", age_seconds: 0 },
        criteria_known: true,
        criteria: [{ criterion: "Proof is visible", state: "met", verification: "verified", by: "judge", at: at(1), evidence_text: "Proof remains visible", evidence: [] }],
        blockers_known: true, blockers: [], pending_decision_known: true, pending_decision: null,
        prior_decisions_known: true, prior_decisions: [], as_of: at(0), source_revision: "default-evidence", history_limits: [],
      },
    });
    render(<TaskStoryJourneyProvider todo={row}><TaskStoryServedCriteria todo={row} glance={glance}>
      {(served) => <TaskStoryCriteria todo={row} story={served ?? taskStory({ todo: row, glance, now: NOW })} />}
    </TaskStoryServedCriteria></TaskStoryJourneyProvider>);
    await flush();
    act(() => host.querySelector<HTMLButtonElement>("[data-task-story-criterion] button")!.click());
    expect(host.textContent).toContain("Proof remains visible");
  });

  it("does not render empty origin or history sections with default settings", async () => {
    storyHost.visible = false;
    render(<TaskStoryScene todo={todo()} glance={glance} />);
    await flush();
    expect(host.querySelector("[data-testid='task-story-origin']")).toBeNull();
    expect(host.querySelector("[data-testid='task-story-history']")).toBeNull();
  });

  it("mounts the live diagram only when its placement is visible and clears hidden evidence filtering", async () => {
    const row = todo();
    const scene = () => <TaskStoryJourneyProvider todo={row}>
      <TaskStoryDiagramScene todo={row} />
      <TaskStoryJourney todo={row} />
    </TaskStoryJourneyProvider>;
    render(scene());
    await flush();
    expect(host.querySelector("[data-task-story-diagram]")).toBeNull();

    diagramHost.visible = true;
    render(scene());
    await flush();
    const request = host.querySelector<HTMLButtonElement>('[data-select-node="request"]')!;
    expect(request).not.toBeNull();
    act(() => request.click());
    expect(host.querySelector("[data-task-story-event='created']")).not.toBeNull();

    diagramHost.visible = false;
    render(scene());
    await flush();
    expect(host.querySelector("[data-task-story-diagram]")).toBeNull();
    expect(host.querySelector("[data-task-story-event='created']")).toBeNull();
    expect(host.querySelector("[data-task-story-filtered]")).toBeNull();

    diagramHost.visible = true;
    render(scene());
    await flush();
    expect(host.querySelector('[data-select-node="request"]')?.getAttribute("aria-pressed")).toBe("false");
  });

  it("renders unavailable history as unknown", async () => {
    vi.mocked(fetchTodoJourney).mockResolvedValue(null);
    render(journeyScene(todo()));
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(vi.mocked(fetchTodoJourney)).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-task-story-history-unknown]")).not.toBeNull();
    expect(host.querySelector("[data-task-story-history]")?.textContent).toContain("Journey history unknown");
    expect(host.querySelector("[data-task-story-event]")).toBeNull();
  });
});
