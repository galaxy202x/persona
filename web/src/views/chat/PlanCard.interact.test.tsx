// @vitest-environment jsdom
// The plan in the chat: a chip in its exchange's work summary header (the step it is on of how many and that step, a
// click opens the whole list), every plan update a row among the steps; the pill above the composer says which step of
// how many (#5156), its flyout opens on hover and stays on a click (a second click, a press outside or Esc closes it),
// and Close Plan hides the pill until the plan changes.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { PlanSnapshot } from "../../lib/plan-snapshot-wire";
import type { Item, PlanInfo } from "../../lib/types";
import { segments, type Segment, type UserMessage } from "../../lib/turns";
import type { Todo } from "../../lib/work-groups";
import { emptyTaskIndex } from "../../lib/tasks";
import { ChatContext, type ChatContextValue } from "./chat-context";
import { forgetExpanded } from "./expanded";
import { useEscapeClose } from "../../ui/overlay";
import { hasPlanCallInSegments, latestPlan, usePlanClosed, withSessionPlan } from "./latest-plan";
import { PlanChip, PlanPill } from "./PlanCard";
import { planStepAnchors } from "./plan-step-anchors";

const anchorResolveCalls = vi.hoisted(() => ({ count: 0 }));
const placementState = vi.hoisted(() => ({ value: undefined as unknown }));

vi.mock("./plan-step-anchors", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./plan-step-anchors")>();
  return {
    ...actual,
    planStepAnchors: (...args: Parameters<typeof actual.planStepAnchors>) => {
      anchorResolveCalls.count += 1;
      return actual.planStepAnchors(...args);
    },
  };
});

vi.mock("../../lib/ui-placements-client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/ui-placements-client")>();
  return {
    ...actual,
    usePublicUIPlacements: () => placementState.value,
  };
});
import { SegmentView } from "./SegmentView";
import { preloadWorkDetails } from "./WorkGroup";
import { initI18n, t } from "../../i18n";
import startupNamespaces from "../../i18n/startup-namespaces.json";

beforeAll(() => preloadWorkDetails());

/** The plans the hub sends with Claude Code's task calls (spec/fixtures/plan-snapshot, #29553), by case and call. */
const fixture = JSON.parse(readFileSync(resolve(import.meta.dirname, "../../../../spec/fixtures/plan-snapshot/cases.json"), "utf8")) as {
  cases: { name: string; input: { calls: { tool_use_id: string; tool: string; input: Record<string, unknown>; result: string | null; is_error?: boolean }[] }; expected: { plan_snapshots: (PlanSnapshot | null)[] } }[];
};
const fixtureCase = (name: string) => fixture.cases.find((c) => c.name === name)!;

const todos: Todo[] = [
  { content: "读代码", status: "completed" },
  { content: "改实现", status: "completed" },
  { content: "补测试", status: "in_progress" },
  { content: "跑一遍集成测试", status: "pending" },
  { content: "更新文档", status: "pending" },
];
const allDone = todos.map((todo) => ({ ...todo, status: "completed" as const }));

let host: HTMLDivElement;
let root: Root;
const render = (ui: React.ReactNode) => act(() => root.render(ui));

beforeEach(() => {
  placementState.value = undefined;
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

const chip = () => host.querySelector<HTMLButtonElement>("[data-plan-chip]");
const pill = () => host.querySelector<HTMLButtonElement>("[data-plan-pill]");
const flyout = () => document.querySelector<HTMLElement>("[data-plan-flyout]");
const closeButton = () => document.querySelector<HTMLButtonElement>("[data-plan-close]");
const click = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("click", { bubbles: true })));
// React's onMouseEnter / onMouseLeave come from mouseover / mouseout
const enter = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("mouseover", { bubbles: true, relatedTarget: document.body })));
const leave = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("mouseout", { bubbles: true, relatedTarget: document.body })));
const press = (el: Element) => act(() => el.dispatchEvent(new Event("pointerdown", { bubbles: true })));
const key = (k: string, at: Element = document.body) => act(() => at.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })));

const PROCESS_BLOCKS_REGION = "core/message.process-blocks";
const THINKING_BLOCK = "core/message.thinking-block";
const WORK_STEPS_BLOCK = "core/message.work-steps";
const TURN_SOURCES_BLOCK = "core/message.turn-sources";
const PROCESS_BLOCK_IDS = [
  THINKING_BLOCK,
  WORK_STEPS_BLOCK,
  "core/message.answer-body",
  TURN_SOURCES_BLOCK,
  "core/message.turn-changes",
];
/** Governs `core/message.process-blocks` with optional baseline entries, web:regular overrides, and server resolved entries. */
const setProcessBlocksPlacements = (opts: {
  baselineEntries?: Array<{ id: string; visibility: "pinned" | "hidden" }>;
  overrideEntries?: Array<{ id: string; visibility: "pinned" | "hidden" }>;
  resolvedEntries?: Array<{ id: string; visibility: "pinned" | "hidden"; source: "released" | "adopted" | "override" }>;
} = {}) => {
  const toWire = (list: Array<{ id: string; visibility: "pinned" | "hidden" }>) =>
    list.map((entry) => ({ ...entry, binding: { hosts: ["web"] } }));
  const baseline = opts.baselineEntries
    ? [{ scope: "global", region_id: PROCESS_BLOCKS_REGION, entries: toWire(opts.baselineEntries) }]
    : [];
  const overrides = opts.overrideEntries?.length
    ? [{
        scope: "web:regular",
        region_id: PROCESS_BLOCKS_REGION,
        entries: toWire(opts.overrideEntries),
        order: PROCESS_BLOCK_IDS,
      }]
    : [];
  placementState.value = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: "assistant" },
      revision: "rev-test",
      baseline,
      overrides,
    },
    recommendation: { digest: "digest-test", baseline },
    ...(opts.resolvedEntries
      ? {
          resolved: [{
            scope: "web:regular",
            region_id: PROCESS_BLOCKS_REGION,
            count_rule: "none",
            entries: opts.resolvedEntries,
          }],
        }
      : {}),
  };
};
/** Governs `core/message.work-steps` hidden while the other blocks keep their default pinned visibility. */
const setWorkStepsHiddenPlacements = () => {
  setProcessBlocksPlacements({
    baselineEntries: PROCESS_BLOCK_IDS.map((id) => ({ id, visibility: "pinned" })),
    overrideEntries: [{ id: WORK_STEPS_BLOCK, visibility: "hidden" }],
  });
};

describe("the plan chip", () => {
  const plan = { todos, done: 2, total: 5 };

  it("says the step it is on of how many, as the pill counts, with a ring and that step", async () => {
    await render(<PlanChip id="p" plan={plan} live />);
    expect(chip()!.dataset.planId).toBe("p");
    expect(chip()!.textContent).toBe("3/5补测试");
    expect(host.querySelector("[data-plan-chip-step]")!.textContent).toBe("补测试");
    expect(chip()!.getAttribute("aria-label")).toBe("计划：第 3 / 5 步，补测试");
    const ring = chip()!.querySelectorAll("[data-plan-ring] circle")[1];
    const c = 2 * Math.PI * 6;
    // step 3 of 5, not 2 done of 5
    expect(Number(ring.getAttribute("stroke-dashoffset"))).toBeCloseTo(c * (1 - 3 / 5));
  });

  it("counts what the hub counted, also a plan whose items are not all sent", async () => {
    await render(<PlanChip id="p" plan={{ todos, done: 3, total: 120 }} live />);
    expect(chip()!.textContent).toContain("3/120");
  });

  it("names the last step once all are done", async () => {
    await render(<PlanChip id="p" plan={{ todos: allDone, done: 5, total: 5 }} live />);
    expect(chip()!.textContent).toBe("5/5更新文档");
  });

  it("a click opens the whole list under it, a second click closes it; hovering opens nothing", async () => {
    await render(<PlanChip id="p" plan={plan} live />);
    await enter(chip()!);
    expect(flyout()).toBeNull();
    await click(chip()!);
    expect(flyout()!.dataset.planFlyout).toBe("pinned");
    expect(chip()!.getAttribute("aria-expanded")).toBe("true");
    expect(chip()!.getAttribute("aria-controls")).toBe(flyout()!.id);
    // drawn on the body: the chat scrolls and would clip it
    expect(host.contains(flyout())).toBe(false);
    expect([...flyout()!.querySelectorAll("[data-todo]")].map((r) => r.textContent)).toEqual(todos.map((todo) => todo.content));
    // no Close Plan here: that is the pill's
    expect(closeButton()).toBeNull();
    await click(chip()!);
    expect(flyout()).toBeNull();
  });

  it("pinned, it is a dialog that Esc and a press outside close", async () => {
    await render(<PlanChip id="p" plan={plan} live />);
    await click(chip()!);
    expect(document.querySelector("[role=dialog]")).toBe(flyout());
    expect(flyout()!.getAttribute("aria-labelledby")).toBe(chip()!.id);
    await key("Escape");
    expect(flyout()).toBeNull();
    await click(chip()!);
    await press(document.body);
    expect(flyout()).toBeNull();
  });

  it("turns the step in progress only while the turn runs, and once it ended is in secondary ink", async () => {
    await render(<PlanChip id="p" plan={plan} live />);
    expect(chip()!.dataset.planChip).toBe("live");
    expect(chip()!.className).toContain("text-ink");
    await click(chip()!);
    const arc = document.querySelector<HTMLElement>("[data-plan-arc]")!;
    expect(arc.dataset.planArc).toBe("turning");
    expect(arc.style.animation).toContain("spin-long");
    // it is not a busy indicator: reduced motion stops it (no busy-motion class)
    expect(arc.className).not.toContain("busy-motion");
    await click(chip()!);
    await render(<PlanChip id="p" plan={plan} live={false} />);
    expect(chip()!.dataset.planChip).toBe("stopped");
    expect(chip()!.className).toContain("text-ink-2");
    await click(chip()!);
    expect(document.querySelector<HTMLElement>("[data-plan-arc]")!.dataset.planArc).toBe("still");
  });

  it("is a finger tall on a touch screen", () => {
    expect(renderToStaticMarkup(<PlanChip id="p" plan={plan} live />)).toContain("touch-hit");
  });
});

describe("the plan pill", () => {
  it("says which step of how many, with a ring of how far the current step is", async () => {
    await render(<PlanPill todos={todos} />);
    expect(pill()!.textContent).toBe("第 3 / 5 步");
    const ring = pill()!.querySelectorAll("[data-plan-ring] circle")[1];
    const c = 2 * Math.PI * 7;
    // step 3 of 5, not 2 done of 5
    expect(Number(ring.getAttribute("stroke-dashoffset"))).toBeCloseTo(c * (1 - 3 / 5));
  });

  it("opens its flyout on hover and closes it on leaving", async () => {
    await render(<PlanPill todos={todos} onClose={() => {}} />);
    expect(flyout()).toBeNull();
    expect(pill()!.getAttribute("aria-expanded")).toBe("false");
    await enter(pill()!);
    expect(flyout()!.dataset.planFlyout).toBe("hover");
    expect(pill()!.getAttribute("aria-expanded")).toBe("true");
    expect(pill()!.getAttribute("aria-controls")).toBe(flyout()!.id);
    // drawn on the body: what holds the pill scrolls and would clip it
    expect(host.contains(flyout())).toBe(false);
    const rows = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(rows.map((r) => r.textContent)).toEqual(todos.map((todo) => todo.content));
    expect(rows[2].lastElementChild!.className).toContain("font-semibold");
    await leave(pill()!);
    expect(flyout()).toBeNull();
  });

  it("stays open once clicked, until a second click", async () => {
    await render(<PlanPill todos={todos} />);
    await enter(pill()!);
    await click(pill()!);
    expect(flyout()!.dataset.planFlyout).toBe("pinned");
    await leave(pill()!);
    expect(flyout()!.dataset.planFlyout).toBe("pinned");
    await click(pill()!);
    expect(flyout()).toBeNull();
  });

  it("pinned, closes on a press outside but not on one inside the flyout", async () => {
    await render(<PlanPill todos={todos} />);
    await click(pill()!);
    await press(flyout()!.querySelector("[data-todo]")!);
    expect(flyout()).not.toBeNull();
    await press(document.body);
    expect(flyout()).toBeNull();
  });

  it("pinned, it is a dialog (so the chat's Esc does not stop the turn) that Esc closes", async () => {
    await render(<PlanPill todos={todos} />);
    await enter(pill()!);
    // hovering it is no dialog: Esc is the chat's
    expect(document.querySelector("[role=dialog]")).toBeNull();
    await click(pill()!);
    const dialog = document.querySelector("[role=dialog]");
    expect(dialog).toBe(flyout());
    expect(dialog!.getAttribute("aria-labelledby")).toBe(pill()!.id);
    await key("Escape");
    expect(flyout()).toBeNull();
    expect(document.querySelector("[role=dialog]")).toBeNull();
  });

  it("Esc closes an overlay opened over the pinned flyout first", async () => {
    function Over({ open, onClose }: { open: boolean; onClose: () => void }) {
      useEscapeClose(open, onClose);
      return open ? <div data-over /> : null;
    }
    const closeOver = vi.fn();
    await render(<PlanPill todos={todos} />);
    await click(pill()!);
    await render(<><PlanPill todos={todos} /><Over open onClose={closeOver} /></>);
    await key("Escape");
    expect(closeOver).toHaveBeenCalledTimes(1);
    expect(flyout()!.dataset.planFlyout).toBe("pinned");
    await render(<><PlanPill todos={todos} /><Over open={false} onClose={closeOver} /></>);
    await key("Escape");
    expect(flyout()).toBeNull();
  });

  it("Tab goes from the pill to Close Plan while the flyout shows", async () => {
    await render(<PlanPill todos={todos} onClose={() => {}} />);
    await click(pill()!);
    pill()!.focus();
    await key("Tab", pill()!);
    expect(document.activeElement).toBe(closeButton());
    await key("Tab", closeButton()!);
    expect(document.activeElement).toBe(pill());
  });

  it("Close Plan is the flyout's ✕, labelled", async () => {
    const onClose = vi.fn();
    await render(<PlanPill todos={todos} onClose={onClose} />);
    await enter(pill()!);
    expect(closeButton()!.getAttribute("aria-label")).toBe("关闭计划");
    expect(closeButton()!.title).toBe("关闭计划");
    await click(closeButton()!);
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("Close Plan", () => {
  /** What ChatView does with it: the pill shows unless this plan was closed. */
  function Dock({ chat, plan }: { chat: string; plan: { id: string; todos: Todo[] } }) {
    const [closed, close] = usePlanClosed(chat, plan);
    return closed ? null : <PlanPill key={plan.id} todos={plan.todos} onClose={close} />;
  }

  it("hides the pill for this plan; a change to it or a new plan brings it back", async () => {
    const plan = { id: "tw#0", todos };
    await render(<Dock chat="m/a" plan={plan} />);
    await enter(pill()!);
    await click(closeButton()!);
    expect(pill()).toBeNull();
    expect(flyout()).toBeNull();
    // the same plan drawn again (a push that changed something else) stays closed
    await render(<Dock chat="m/a" plan={{ id: "tw#0", todos: todos.map((todo) => ({ ...todo })) }} />);
    expect(pill()).toBeNull();
    // the agent moved on a step: back
    const next = todos.map((todo, i) => (i === 2 ? { ...todo, status: "completed" as const } : i === 3 ? { ...todo, status: "in_progress" as const } : todo));
    await render(<Dock chat="m/a" plan={{ id: "tw#0", todos: next }} />);
    expect(pill()!.textContent).toBe("第 4 / 5 步");
    // closed again, then a new plan: back
    await enter(pill()!);
    await click(closeButton()!);
    expect(pill()).toBeNull();
    await render(<Dock chat="m/a" plan={{ id: "tw2#0", todos: next }} />);
    expect(pill()).not.toBeNull();
  });

  it("is kept per chat", async () => {
    await render(<Dock chat="m/b" plan={{ id: "tw#0", todos }} />);
    await enter(pill()!);
    await click(closeButton()!);
    expect(pill()).toBeNull();
    await render(<Dock chat="m/c" plan={{ id: "tw#0", todos }} />);
    expect(pill()).not.toBeNull();
    await render(<Dock chat="m/b" plan={{ id: "tw#0", todos }} />);
    expect(pill()).toBeNull();
  });
});

describe("an exchange's plan in its summary", () => {
  // the plan is the chip in the header; every call that wrote it, the latest one too, is an ordinary row among the
  // steps (super rule 2 keeps every tool call inspectable)
  const call = (n: number, name: string, input: Record<string, unknown>): Segment["steps"][number] => ({
    kind: "tool", id: `t${n}#0`,
    use: { id: `t${n}#0`, seq: n, role: "assistant", kind: "tool_use", tool_name: name, tool_use_id: `c-${n}`, tool_input: input } as Item,
    result: { id: `t${n}-r#0`, seq: n, role: "user", kind: "tool_result", tool_use_id: `c-${n}`, text: "ok" } as Item,
    images: [],
  });
  const answer: Segment["steps"][number] = { kind: "text", id: "a9#0", item: { id: "a9#0", seq: 9, role: "assistant", kind: "text", text: "做完了。" } as Item };
  const header = () => host.querySelector<HTMLButtonElement>("[data-work-group] > button, [data-work-group] > [data-work-head] > button")!;
  /** The exchange as the chat's last one, with the chat's newest plan as ChatView passes it (latestPlan; `earlier`: the
   *  turn's exchanges before it, a turn with words between its runs). */
  const draw = async (steps: Segment["steps"], { live = false, cut = false, earlier = [] as Segment[] } = {}) => {
    forgetExpanded();
    const seg: Segment = { id: "seg", steps: live ? steps : [...steps, answer], tools: steps.length, thoughts: 0, replies: live ? 0 : 1, folds: [], ...(cut ? { cut } : {}) };
    const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: "plan:", lineStyle: "agents" };
    const plan = latestPlan([...earlier, seg]);
    await render(<ChatContext.Provider value={ctx}><SegmentView seg={seg} live={live} mid="m" sid="s" expandFold={async () => {}} plan={plan} /></ChatContext.Provider>);
    await act(async () => { await vi.dynamicImportSettled(); });
  };
  const open = async () => {
    await act(async () => {
      header().click();
      await vi.dynamicImportSettled();
    });
  };
  const steps = () => [
    call(1, "TodoWrite", { todos: todos.slice(0, 2) }),
    call(2, "Bash", { command: "echo 1" }),
    call(3, "TodoWrite", { todos }),
    call(4, "TodoWrite", { todos: todos.slice(0, 1) }),
  ];

  it("while the turn runs, the latest list of two or more items is the header's chip; every plan call is a row", async () => {
    await draw(steps(), { live: true });
    expect(chip()!.dataset.planId).toBe("t3#0");
    expect(chip()!.textContent).toBe("3/5补测试");
    // the chip sits next to the header, in the row that sticks while the summary is open
    expect(chip()!.closest("[data-work-head]")!.parentElement!.hasAttribute("data-work-group")).toBe(true);
    await open();
    expect(host.querySelector("[data-plan-card]")).toBeNull();
    const rows = [...host.querySelectorAll('[data-action-row="TodoWrite"]')];
    expect(rows.map((r) => r.getAttribute("data-tool-use"))).toEqual(["c-1", "c-3", "c-4"]);
  });

  it("while the turn runs, the plan written in an earlier exchange of the turn is the running header's chip", async () => {
    // a turn with words between its runs is several exchanges: the plan was written before them, the run going is after
    const before: Segment = { id: "seg0", steps: [...steps(), { kind: "text", id: "n5#0", item: { id: "n5#0", seq: 5, role: "assistant", kind: "text", text: "布局写好了，在跑测试。" } as Item }], tools: 4, thoughts: 0, replies: 0, folds: [], turnContinues: true };
    const running: Segment["steps"][number] = {
      kind: "tool", id: "t6#0", images: [],
      use: { id: "t6#0", seq: 6, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: "c-6", tool_input: { command: "go test ./..." } } as Item,
    };
    await draw([running], { live: true, earlier: [before] });
    expect(chip()!.dataset.planId).toBe("t3#0");
    expect(chip()!.dataset.planChip).toBe("live");
    expect(chip()!.textContent).toBe("3/5补测试");
  });

  it("a turn that ended draws its header alone; one cut short with steps left keeps the chip in secondary ink", async () => {
    await draw(steps());
    expect(chip()).toBeNull();
    expect(host.querySelector("[data-work-head]")).toBeNull();
    await draw(steps(), { cut: true });
    expect(chip()!.dataset.planChip).toBe("stopped");
    // the header gives the chip its place next to its words
    expect(header().style.width).toBe("auto");
    const done = [call(1, "TodoWrite", { todos: allDone }), call(2, "Bash", { command: "echo 1" })];
    await draw(done, { cut: true });
    expect(chip()).toBeNull();
  });

  // A fixture case's calls as an exchange's steps; `hub`: the hub sent the plan with each result (#29553), else it is an
  // older one, which sends none
  const fixtureSteps = (name: string, hub: boolean): Segment["steps"] => {
    const c = fixtureCase(name);
    return c.input.calls.map((call, i) => ({
      kind: "tool", id: `t${i}#0`,
      use: { id: `t${i}#0`, seq: i, role: "assistant", kind: "tool_use", tool_name: call.tool, tool_use_id: call.tool_use_id, tool_input: call.input } as Item,
      result: call.result === null ? undefined : ({ id: `t${i}-r#0`, seq: i, role: "user", kind: "tool_result", tool_use_id: call.tool_use_id, text: call.result, is_error: call.is_error,
        ...(hub && c.expected.plan_snapshots[i] ? { plan_snapshot: c.expected.plan_snapshots[i] } : {}) } as Item),
      images: [],
    }));
  };

  it("Claude Code's task calls draw one chip: the plan the hub sent with the exchange's latest one (#29276, #29553)", async () => {
    await draw(fixtureSteps("task_tools_create_update_complete", true), { live: true });
    expect(chip()!.dataset.planId).toBe("t5#0");
    expect(chip()!.textContent).toBe("2/3Fix the layout");
    await click(chip()!);
    expect([...flyout()!.querySelectorAll("[data-todo]")].map((r) => [r.getAttribute("data-todo"), r.textContent])).toEqual([
      ["completed", "Reproduce the crash"],
      ["in_progress", "Fix the layout"],
      ["pending", "Open a PR"],
    ]);
    await click(chip()!);
    // every call stays inspectable as a row
    await open();
    expect([...host.querySelectorAll("[data-action-row]")].map((r) => r.getAttribute("data-tool-use"))).toEqual(["toolu_1", "toolu_2", "toolu_3", "toolu_4", "toolu_5", "toolu_6"]);
  });

  it("an older hub sends no plan: the task calls stay rows and draw no chip, as the client folds nothing", async () => {
    await draw(fixtureSteps("task_tools_create_update_complete", false), { live: true });
    expect(chip()).toBeNull();
    await open();
    expect(host.querySelectorAll('[data-action-row="TaskCreate"], [data-action-row="TaskUpdate"]')).toHaveLength(6);
  });
});

describe("latestPlan", () => {
  const user = (id: string, extra: Partial<UserMessage> = {}): UserMessage => ({ id, text: "做", images: [], contexts: [], ...extra });
  const planSeg = (id: string, u?: UserMessage): Segment => ({
    id,
    user: u,
    steps: [{ kind: "tool", id: `${id}-tw#0`, use: { id: `${id}-tw#0`, seq: 1, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_input: { todos } } as Item, images: [] }],
    tools: 1,
    thoughts: 0,
    replies: 0,
    folds: [],
  });
  const plain = (id: string, u?: UserMessage, supervision?: boolean): Segment => ({ id, user: u, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [], supervision });

  it("is the newest list of two or more items; a list of one gives way to an earlier one, and none is no plan", () => {
    const tw = (id: string, list: Todo[], error = false): Segment["steps"][number] => ({
      kind: "tool", id, use: { id, seq: 1, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_input: { todos: list } } as Item,
      result: { id: `${id}-r`, seq: 2, role: "user", kind: "tool_result", is_error: error } as Item, images: [],
    });
    const seg = (steps: Segment["steps"]): Segment => ({ id: "s", steps, tools: steps.length, thoughts: 0, replies: 0, folds: [] });
    expect(latestPlan([seg([tw("a", todos), tw("b", todos), tw("c", todos.slice(0, 1))])])?.id).toBe("b");
    expect(latestPlan([seg([tw("a", todos), tw("b", todos, true)])])?.id).toBe("a"); // the tool refused it: the plan did not change
    expect(latestPlan([seg([tw("a", todos.slice(0, 1))])])).toBeUndefined();
  });

  it("finds the newest plan in a fold the hub made too (#5602)", () => {
    const fold: Item = { id: "f#0", seq: 5, role: "assistant", kind: "fold", fold: { items: 6, tools: 3, thoughts: 0, through_seq: 10,
      tasks: [{ replace: "todo", entries: [{ id: "todo:0", subject: "读代码", status: "completed" }, { id: "todo:1", subject: "改实现", status: "in_progress" }], source_item_id: "tw#0", source_tool_use_id: "tw", source_seq: 7 }] } };
    const seg = { id: "s", steps: [{ kind: "fold" as const, id: fold.id, item: fold }], tools: 3, thoughts: 0, replies: 0, folds: [fold] };
    expect(latestPlan([seg])).toEqual({ id: "tw#0", todos: [{ content: "读代码", status: "completed" }, { content: "改实现", status: "in_progress" }], done: 1, total: 2, superseded: false });
  });

  it("is an earlier turn's once a message of the user's came after it (cindy's ownership boundary)", () => {
    expect(latestPlan([planSeg("a", user("u1"))])?.superseded).toBe(false);
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2"))])).toMatchObject({ id: "a-tw#0", superseded: true });
    // what Persona typed in, another session's message, a supervision round or a queued message start no turn of the user's
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2", { injected: { kind: "task_notice", line: "任务完成" } }))])?.superseded).toBe(false);
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2", { from: "reviewer" }))])?.superseded).toBe(false);
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2"), true)])?.superseded).toBe(false);
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2", { queued: true }))])?.superseded).toBe(false);
    // a newer plan in the later turn is that turn's own
    expect(latestPlan([planSeg("a", user("u1")), planSeg("b", user("u2"))])).toMatchObject({ id: "b-tw#0", superseded: false });
  });

  describe("the hub's plans (#29276, #29553)", () => {
    const task = (id: string, name: string, plan?: PlanSnapshot, text = "ok"): Segment["steps"][number] => ({
      kind: "tool", id, use: { id, seq: 1, role: "assistant", kind: "tool_use", tool_name: name, tool_input: {} } as Item,
      result: { id: `${id}-r`, seq: 2, role: "user", kind: "tool_result", text, ...(plan ? { plan_snapshot: plan } : {}) } as Item, images: [],
    });
    const hubTask = (id: string, planSnapshot: PlanSnapshot, ts?: string): Segment["steps"][number] => {
      const step = task(id, "TaskUpdate", planSnapshot);
      if (step.kind !== "tool") throw new Error("expected a tool step");
      const result: Item = {
        id: `${id}-r`, seq: 2, role: "user", kind: "tool_result", tool_use_id: id,
        text: "ok", ...(ts ? { ts } : {}), plan_snapshot: planSnapshot,
      };
      return { ...step, result };
    };
    const item = (id: string, subject: string, status: PlanSnapshot["items"][number]["status"]) => ({ id: `task:${id}`, subject, status }) as PlanSnapshot["items"][number];
    const plan = (...items: PlanSnapshot["items"]): PlanSnapshot => ({ items, done: items.filter((it) => it.status === "completed").length, total: items.length });
    const stepsSeg = (id: string, steps: Segment["steps"], u?: UserMessage): Segment => ({ id, user: u, steps, tools: steps.length, thoughts: 0, replies: 0, folds: [] });
    const ab = plan(item("1", "A", "completed"), item("2", "B", "pending"));

    it("is the plan the newest call left, with the hub's counts, an earlier turn's once the user writes again", () => {
      const segs = [stepsSeg("a", [task("c1", "TaskCreate", plan(item("1", "A", "pending"))), task("c2", "TaskCreate", plan(item("1", "A", "pending"), item("2", "B", "pending"))), task("u1", "TaskUpdate", ab)], user("u1"))];
      expect(latestPlan(segs)).toEqual({ id: "u1", todos: [{ content: "A", status: "completed" }, { content: "B", status: "pending" }], done: 1, total: 2, superseded: false });
      expect(latestPlan([...segs, plain("b", user("u2"))])).toMatchObject({ id: "u1", superseded: true });
      expect(latestPlan([...segs, stepsSeg("b", [task("u2", "TaskUpdate", plan(item("1", "A", "completed"), item("2", "B", "in_progress")))], user("u2"))])).toMatchObject({ id: "u2", done: 1, total: 2, superseded: false });
    });

    it("is none once the newest plan has fewer than two items: an older list or an older TodoWrite does not come back", () => {
      expect(latestPlan([planSeg("p", user("u0")), stepsSeg("a", [task("c", "TaskUpdate", ab), task("d", "TaskUpdate", plan(item("1", "A", "completed")))], user("u1"))])).toBeUndefined();
      expect(latestPlan([stepsSeg("a", [task("c", "TaskUpdate", ab), task("d", "TaskList", plan())])])).toBeUndefined();
    });

    it("skips a call that changed nothing (it carries no plan): an older plan answers", () => {
      const segs = [stepsSeg("a", [task("c", "TaskUpdate", ab), task("x", "TaskUpdate", undefined, "Task #9 not found")])];
      expect(latestPlan(segs)).toMatchObject({ id: "c", total: 2 });
    });

    it("is one plan when a TodoWrite and the task tools share it", () => {
      const merged = plan({ id: "todo:0", subject: "Read", status: "completed" } as PlanSnapshot["items"][number], { id: "todo:1", subject: "Test", status: "in_progress" } as PlanSnapshot["items"][number], item("1", "Ship", "pending"));
      const tw = { ...task("tw", "TodoWrite", plan({ id: "todo:0", subject: "Read", status: "completed" } as PlanSnapshot["items"][number], { id: "todo:1", subject: "Test", status: "in_progress" } as PlanSnapshot["items"][number])), use: { id: "tw", seq: 1, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_input: { todos: todos.slice(0, 2) } } as Item };
      const steps = [tw, task("c1", "TaskCreate", merged)];
      expect(latestPlan([stepsSeg("a", steps)])).toMatchObject({ id: "c1", done: 1, total: 3 });
      // the newest plan has one item: neither a chip nor the pill, not the TodoWrite's list before it
      const one = [tw, task("c2", "TaskUpdate", plan(item("1", "Ship", "pending")))];
      expect(latestPlan([stepsSeg("a", one)])).toBeUndefined();
    });

    it("finds the plan in a fold the hub made", () => {
      const fold: Item = { id: "f#0", seq: 5, role: "assistant", kind: "fold", fold: { items: 6, tools: 3, thoughts: 0, through_seq: 10, plan_snapshot: ab,
        tasks: [{ entries: [{ id: "task:1", status: "completed" }], source_item_id: "u1", source_tool_use_id: "u1", source_seq: 8 }] } };
      const seg = { id: "s", steps: [{ kind: "fold" as const, id: fold.id, item: fold }], tools: 3, thoughts: 0, replies: 0, folds: [fold] };
      expect(latestPlan([seg])).toEqual({ id: "f#0", todos: [{ content: "A", status: "completed" }, { content: "B", status: "pending" }], done: 1, total: 2, superseded: false });
    });

    it("from an older node, which sends no plan, the pill shows the session's own plan (Session.plan)", () => {
      const segs = [stepsSeg("a", [task("c1", "TaskCreate"), task("u1", "TaskUpdate")], user("u1"))];
      const newest = latestPlan(segs);
      expect(newest).toMatchObject({ id: "u1", session: true, superseded: false });
      const info: PlanInfo = { done: 1, total: 3, current: "Fixing", items: [{ text: "A", status: "done" }, { text: "B", status: "in_progress" }, { text: "C", status: "pending" }] };
      expect(withSessionPlan(newest, info)).toEqual({ id: "u1", session: true, superseded: false, done: 1, total: 3, step: 2,
        todos: [{ content: "A", status: "completed" }, { content: "B", status: "in_progress" }, { content: "C", status: "pending" }] });
      expect(withSessionPlan(newest, undefined)).toBeUndefined();
      expect(withSessionPlan(newest, { done: 0, total: 1, items: [{ text: "A", status: "pending" }] })).toBeUndefined();
      // a plan the hub sent is used as it is
      const hub = latestPlan([stepsSeg("a", [task("c", "TaskUpdate", ab)])]);
      expect(withSessionPlan(hub, info)).toBe(hub);
    });

    it("falls back to Session.plan when the plan call scrolled off the loaded tail or arrived live, but respects explicit clears", () => {
      const info: PlanInfo = {
        done: 1, total: 3, current: "Fixing",
        items: [{ text: "A", status: "done" }, { text: "B", status: "in_progress" }, { text: "C", status: "pending" }],
      };
      // 1. Long single turn whose opening user prompt and update_steps scrolled off the tail window (hasMore=true, no user boundary).
      const tailNoUser = [stepsSeg("tail", [])];
      expect(hasPlanCallInSegments(tailNoUser)).toBe(false);
      const fromTail = withSessionPlan(latestPlan(tailNoUser), info, { segs: tailNoUser, hasMore: true, working: false });
      expect(fromTail).toEqual({
        id: "session-plan", session: true, superseded: false, done: 1, total: 3, step: 2,
        todos: [{ content: "A", status: "completed" }, { content: "B", status: "in_progress" }, { content: "C", status: "pending" }],
      });

      // 2. Earlier turn's plan scrolled off turns=2, followed by a user follow-up: un-superseded while working, superseded once idle.
      const tailWithUser = [plain("follow-up", user("u2"))];
      expect(withSessionPlan(latestPlan(tailWithUser), info, { segs: tailWithUser, hasMore: true, working: true }))
        .toMatchObject({ id: "session-plan", superseded: false, done: 1, total: 3 });
      expect(withSessionPlan(latestPlan(tailWithUser), info, { segs: tailWithUser, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true, done: 1, total: 3 });

      // 3. Brand-new live turn where Session.plan arrived before the TodoWrite item (hasMore=false, working=true).
      const liveFirstTurn = [plain("turn1", user("u1"))];
      const fromLive = withSessionPlan(latestPlan(liveFirstTurn), info, { segs: liveFirstTurn, hasMore: false, working: true });
      expect(fromLive).toMatchObject({ id: "session-plan", superseded: false, done: 1, total: 3 });

      // 4. Explicit clear to < 2 items in the loaded tail MUST NOT resurrect Session.plan.
      const cleared = [stepsSeg("a", [task("d", "TaskUpdate", plan(item("1", "A", "completed")))], user("u1"))];
      expect(hasPlanCallInSegments(cleared)).toBe(true);
      expect(withSessionPlan(latestPlan(cleared), info, { segs: cleared, hasMore: true, working: true })).toBeUndefined();

      // 5. Completed Session.plan never re-triggers the pill.
      const finished: PlanInfo = {
        done: 2, total: 2,
        items: [{ text: "A", status: "done" }, { text: "B", status: "done" }],
      };
      expect(withSessionPlan(undefined, finished, { segs: tailNoUser, hasMore: true, working: true })).toBeUndefined();

      // 6. Superseded transcript plan with in-progress step stays visible while working on a follow-up, then stays superseded at rest.
      const sup = latestPlan([planSeg("a", user("u1")), plain("b", user("u2"))]);
      expect(sup?.superseded).toBe(true);
      expect(withSessionPlan(sup, undefined, { working: true })?.superseded).toBe(false);
      expect(withSessionPlan(sup, undefined, { working: false })?.superseded).toBe(true);

      // 6a. A plan snapshot from a previous segment or before a compaction boundary must not be revived by the new
      // owner turn while the new segment is already working.
      const oldPlanStep = {
        ...task("old-plan", "TaskUpdate", plan(item("1", "A", "completed"), item("2", "B", "in_progress"))),
        result: {
          id: "old-plan-r#0", seq: 2, role: "user" as const, kind: "tool_result" as const,
          tool_use_id: "old-plan", text: "ok", ts: "2026-12-22T11:50:30Z",
        },
      };
      const oldPlanSeg = (extra: Partial<UserMessage> = {}) =>
        stepsSeg("old", [oldPlanStep], user("u1", { ts: "2026-12-22T11:50:00Z", ...extra }));
      const agedHubSegs = [
        oldPlanSeg(),
        plain("u2", user("u2", { ts: "2026-12-22T18:05:00Z" })),
      ];
      const agedHubInfo: PlanInfo = { ...info, at: "2026-12-22T11:50:00Z" };
      expect(withSessionPlan(latestPlan(agedHubSegs), agedHubInfo, { segs: agedHubSegs, working: true, pendingOwner: true })?.superseded).toBe(true);

      const twoLaterTurnsHubSegs = [
        oldPlanSeg(),
        plain("u2", user("u2", { ts: "2026-12-22T11:53:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T11:56:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(twoLaterTurnsHubSegs), agedHubInfo, { segs: twoLaterTurnsHubSegs, working: true, pendingOwner: true })?.superseded).toBe(true);

      const supervisionHubSegs = [
        oldPlanSeg(),
        plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-22T12:00:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(supervisionHubSegs), agedHubInfo, { segs: supervisionHubSegs, working: true, pendingOwner: true })?.superseded).toBe(true);

      const beforeCompactHubSegs = [
        oldPlanSeg({ beforeCompact: true }),
        plain("u2", user("u2", { ts: "2026-12-22T11:55:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(beforeCompactHubSegs), agedHubInfo, { segs: beforeCompactHubSegs, working: true, pendingOwner: true })?.superseded).toBe(true);

      const retiredHubSegs = [
        oldPlanSeg({ retiredSegment: true }),
        plain("u2", user("u2", { ts: "2026-12-22T11:55:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(retiredHubSegs), agedHubInfo, { segs: retiredHubSegs, working: true, pendingOwner: true })?.superseded).toBe(true);

      const oldRetiredInfo: PlanInfo = { ...info, at: "2026-12-22T12:00:00Z" };
      const oldRetiredTail = [
        stepsSeg("old-retired", [], user("u1", { ts: "2026-12-22T11:50:00Z", retiredSegment: true })),
        plain("u2", user("u2", { ts: "2026-12-22T12:00:00Z" })),
      ];
      expect(withSessionPlan(undefined, oldRetiredInfo, {
        segs: oldRetiredTail,
        hasMore: true,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "session-plan", superseded: false });
      const newRetiredTail = [
        stepsSeg("new-retired", [], user("u1", { ts: "2026-12-22T12:05:00Z", retiredSegment: true })),
      ];
      expect(withSessionPlan(undefined, oldRetiredInfo, {
        segs: newRetiredTail,
        hasMore: true,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "session-plan", superseded: true });

      const compactedHubSegs = [
        stepsSeg("old", [
          oldPlanStep,
          {
            kind: "notice" as const,
            id: "compact#0",
            item: { id: "compact#0", seq: 2, role: "system", kind: "notice", compact: { trigger: "auto" } } as Item,
          },
        ], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        plain("u2", user("u2", { ts: "2026-12-22T11:55:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(compactedHubSegs), agedHubInfo, { segs: compactedHubSegs, working: true, pendingOwner: true })?.superseded).toBe(true);

      const compactedInfo: PlanInfo = { ...info, at: "2026-12-22T11:55:00Z" };
      const compactedItems: Item[] = [
        { id: "u1#0", seq: 1, ts: "2026-12-22T11:50:00Z", role: "user", kind: "text", text: "旧任务", before_compact: true },
        { id: "pre-plan#0", seq: 2, ts: "2026-12-22T11:50:30Z", role: "assistant", kind: "tool_use", tool_use_id: "pre-plan", tool_name: "TaskUpdate", tool_input: {} },
        { id: "pre-plan-r#0", seq: 3, ts: "2026-12-22T11:50:31Z", role: "user", kind: "tool_result", tool_use_id: "pre-plan", text: "ok", plan_snapshot: plan(item("1", "A", "completed"), item("2", "B", "in_progress")) },
        { id: "compact#0", seq: 4, ts: "2026-12-22T11:52:00Z", role: "system", kind: "notice", text: "上下文已压缩", compact: { trigger: "auto" } },
        { id: "post-plan#0", seq: 5, ts: "2026-12-22T11:55:00Z", role: "assistant", kind: "tool_use", tool_use_id: "post-plan", tool_name: "TaskUpdate", tool_input: {} },
        { id: "post-plan-r#0", seq: 6, ts: "2026-12-22T11:55:01Z", role: "user", kind: "tool_result", tool_use_id: "post-plan", text: "ok", plan_snapshot: plan(item("1", "A", "completed"), item("2", "B", "in_progress")) },
      ];
      const compactedRealSegs = segments(compactedItems);
      expect(compactedRealSegs).toHaveLength(1);
      expect(compactedRealSegs[0]?.user?.beforeCompact).toBe(true);
      const compactedRealPlan = latestPlan(compactedRealSegs);
      expect(compactedRealPlan).toMatchObject({ id: "post-plan#0", superseded: false });
      expect(withSessionPlan(compactedRealPlan, compactedInfo, { segs: compactedRealSegs, working: true, pendingOwner: true })).toBe(compactedRealPlan);

      const preCompactItems: Item[] = [
        { id: "u1#0", seq: 1, ts: "2026-12-22T11:50:00Z", role: "user", kind: "text", text: "旧任务", before_compact: true },
        { id: "pre-plan#0", seq: 2, ts: "2026-12-22T11:50:30Z", role: "assistant", kind: "tool_use", tool_use_id: "pre-plan", tool_name: "TaskUpdate", tool_input: {} },
        { id: "pre-plan-r#0", seq: 3, ts: "2026-12-22T11:50:31Z", role: "user", kind: "tool_result", tool_use_id: "pre-plan", text: "ok", plan_snapshot: plan(item("1", "A", "completed"), item("2", "B", "in_progress")) },
        { id: "compact#0", seq: 4, ts: "2026-12-22T11:52:00Z", role: "system", kind: "notice", text: "上下文已压缩", compact: { trigger: "auto" } },
      ];
      const preCompactRealSegs = segments(preCompactItems);
      const preCompactRealPlan = latestPlan(preCompactRealSegs);
      expect(preCompactRealPlan).toMatchObject({ id: "pre-plan#0" });
      expect(withSessionPlan(preCompactRealPlan, agedHubInfo, { segs: preCompactRealSegs, working: true, pendingOwner: true })?.superseded).toBe(true);

      const doubleCompactionItems: Item[] = [
        { id: "u1#0", seq: 1, ts: "2026-12-22T11:49:00Z", role: "user", kind: "text", text: "旧任务", before_compact: true },
        { id: "old-compact#0", seq: 2, ts: "2026-12-22T11:50:30Z", role: "system", kind: "notice", text: "上下文已压缩", compact: { trigger: "auto" } },
        { id: "thinking#0", seq: 3, ts: "2026-12-22T12:01:00Z", role: "assistant", kind: "thinking", text: "继续", },
        { id: "new-compact#0", seq: 4, ts: "2026-12-22T12:05:00Z", role: "system", kind: "notice", text: "上下文已压缩", compact: { trigger: "auto" } },
      ];
      const doubleCompactionSegs = segments(doubleCompactionItems);
      expect(doubleCompactionSegs).toHaveLength(1);
      expect(doubleCompactionSegs[0]?.user?.beforeCompact).toBe(true);
      expect(withSessionPlan(undefined, { ...info, at: "2026-12-22T12:00:00Z" }, {
        segs: doubleCompactionSegs,
        hasMore: true,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "session-plan", superseded: true });

      // 6b. One short follow-up in the same segment keeps the floating plan during active work.
      const sameTurnSteps: Segment["steps"] = [
        hubTask("same-turn-plan", plan(item("1", "A", "completed"), item("2", "B", "in_progress")), "2026-12-22T11:50:30Z"),
      ];
      const sameTurnPlanSegs = [stepsSeg("same-turn", sameTurnSteps, user("u1", { ts: "2026-12-22T11:50:00Z" }))];
      const sameTurnPlan = latestPlan(sameTurnPlanSegs);
      expect(withSessionPlan(sameTurnPlan, undefined, {
        segs: sameTurnPlanSegs,
        working: true,
        pendingOwner: true,
      })).toBe(sameTurnPlan);
      const sameSegmentSteps: Segment["steps"] = [
        hubTask("same-plan", plan(item("1", "A", "completed"), item("2", "B", "in_progress")), "2026-12-22T11:50:30Z"),
        {
          kind: "thinking" as const,
          id: "same-thinking#0",
          item: { id: "same-thinking#0", seq: 3, role: "assistant" as const, kind: "thinking", text: "继续执行", ts: "2026-12-22T11:55:00Z" } as Item,
        }];
      const sameSegmentFollowUp = [
        stepsSeg("same", sameSegmentSteps, user("u1", { ts: "2026-12-22T11:50:00Z" })),
      ];
      const sameSegmentPlan = latestPlan(sameSegmentFollowUp);
      const sameSegmentResult = withSessionPlan(sameSegmentPlan, { ...info, at: "2026-12-22T11:50:00Z" }, {
        segs: sameSegmentFollowUp,
        working: true,
        pendingOwner: true,
      });
      expect(sameSegmentResult?.superseded).toBe(false);

      const foldedPlanSeg: Segment = {
        id: "folded",
        user: user("u1", { ts: "2026-12-22T11:50:00Z" }),
        steps: [{
          kind: "fold" as const,
          id: "fold#0",
          item: {
            id: "fold#0", seq: 2, role: "assistant" as const, kind: "fold" as const, ts: "2026-12-22T11:50:30Z",
            fold: {
              items: 1, tools: 1, thoughts: 0, through_seq: 3, until: "2026-12-22T11:50:31Z",
              tasks: [{
                replace: "todo" as const,
                entries: [
                  { id: "task:1", subject: "A", status: "completed" as const },
                  { id: "task:2", subject: "B", status: "in_progress" as const },
                ],
                source_item_id: "folded-plan#0", source_tool_use_id: "folded-plan", source_seq: 2,
              }],
            },
          } as Item,
        }],
        tools: 1, thoughts: 0, replies: 0, folds: [],
      };
      const foldedLater = [
        plain("u2", user("u2", { ts: "2026-12-22T11:50:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T11:50:00Z" })),
      ];
      const foldedPlan = latestPlan([foldedPlanSeg, ...foldedLater]);
      expect(foldedPlan).toMatchObject({ id: "folded-plan#0" });
      const foldedResult = withSessionPlan(foldedPlan, agedHubInfo, {
        segs: [foldedPlanSeg, ...foldedLater],
        working: true,
        pendingOwner: true,
      });
      expect(foldedResult?.superseded).toBe(true);
      expect(foldedResult?.id).toBe("folded-plan#0");

      const sameTimestampSteps: Segment["steps"] = [
        hubTask("same-time-plan", plan(item("1", "A", "completed"), item("2", "B", "in_progress"))),
      ];
      const sameTimestampHubSegs = [
        stepsSeg("same-time", sameTimestampSteps, user("u1", { ts: "2026-12-22T11:50:00Z" })),
        plain("u2", user("u2", { ts: "2026-12-22T11:50:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T11:50:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(sameTimestampHubSegs), agedHubInfo, {
        segs: sameTimestampHubSegs,
        working: true,
        pendingOwner: true,
      })?.superseded).toBe(true);

      // 7. Supervision rounds filling the loaded tail window must keep an old off-window Session.plan superseded both at rest,
      //    while waking, and when the owner sends a subsequent status question (`pendingOwner` or echoed follow-up turn).
      const supTail = [plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-21T05:53:00Z" }))];
      const timedInfo: PlanInfo = { ...info, at: "2026-12-18T20:51:49Z" };
      expect(withSessionPlan(latestPlan(supTail), timedInfo, { segs: supTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true });
      expect(withSessionPlan(latestPlan(supTail), timedInfo, { segs: supTail, hasMore: true, working: true }))
        .toMatchObject({ id: "session-plan", superseded: true });
      expect(withSessionPlan(latestPlan(supTail), timedInfo, { segs: supTail, hasMore: true, working: true, pendingOwner: true }))
        .toMatchObject({ id: "session-plan", superseded: true });
      const supThenOwnerFollowUp = [
        plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-22T08:23:00Z" })),
        plain("ask", user("u-status", { ts: "2026-12-22T08:25:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(supThenOwnerFollowUp), timedInfo, { segs: supThenOwnerFollowUp, hasMore: true, working: true }))
        .toMatchObject({ id: "session-plan", superseded: true });
      const staleTwoTurns = [
        plain("u2", user("u2", { ts: "2026-12-22T08:00:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T08:05:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(staleTwoTurns), timedInfo, { segs: staleTwoTurns, hasMore: true, working: true }))
        .toMatchObject({ id: "session-plan", superseded: true });

      const olderBoundaryInfo: PlanInfo = { ...info, at: "2026-12-22T12:00:00Z" };
      const olderBoundaryTail = [
        stepsSeg("old-boundary", [
          {
            kind: "notice" as const,
            id: "old-compact#0",
            item: { id: "old-compact#0", seq: 1, ts: "2026-12-22T11:50:00Z", role: "system", kind: "notice", compact: { trigger: "auto" } } as Item,
          },
        ], user("u1", { ts: "2026-12-22T11:50:00Z", beforeCompact: true })),
        plain("u2", user("u2", { ts: "2026-12-22T12:00:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(olderBoundaryTail), olderBoundaryInfo, {
        segs: olderBoundaryTail,
        hasMore: true,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "session-plan", superseded: false });

      // 8. Genuine wake/owner-answer and non-notice sourced rounds newer than info.at also supersede the scrolled-off Session.plan.
      const laterRelayTail = [plain("relay", user("r1", { source: { kind: "conversation" }, ts: "2026-12-21T04:20:25Z" }))];
      expect(withSessionPlan(latestPlan(laterRelayTail), timedInfo, { segs: laterRelayTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true });
      const lostTasksTail = [plain("lost", user("w1", { injected: { kind: "system", state: "lost_tasks", line: "Restarted" }, ts: "2026-12-21T04:20:25Z" }))];
      expect(withSessionPlan(latestPlan(lostTasksTail), timedInfo, { segs: lostTasksTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true });
      const ownerNoticeTail = [plain("ans", user("a1", { source: { kind: "notice", owner_subscribed: true }, ts: "2026-12-21T04:20:25Z" }))];
      expect(withSessionPlan(latestPlan(ownerNoticeTail), timedInfo, { segs: ownerNoticeTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true });

      // 9. Ordinary informational notices, other-session messages, and queued owner sends newer than info.at never supersede Session.plan at idle.
      const syntheticNonTurnTail = [
        plain("notice", user("n1", { injected: { kind: "task_notice", state: "done", line: "Task done" }, ts: "2026-12-21T04:20:25Z" })),
        plain("plain-notice", user("n2", { source: { kind: "notice" }, ts: "2026-12-21T04:20:25Z" })),
        plain("other", user("o1", { from: "other-session", ts: "2026-12-21T04:20:26Z" })),
        plain("queued", user("q1", { queued: true, ts: "2026-12-21T04:20:27Z" })),
      ];
      expect(withSessionPlan(latestPlan(syntheticNonTurnTail), timedInfo, { segs: syntheticNonTurnTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: false, done: 1, total: 3 });

      // 10. Two user turns strictly older than a live Session.plan (hasMore=true, working=true) never hide the live plan (#38618 review).
      const liveNewerInfo: PlanInfo = { ...info, at: "2026-12-22T09:00:00Z" };
      const prePlanTwoTurns = [
        plain("u1", user("u1", { ts: "2026-12-22T08:00:00Z" })),
        plain("u2", user("u2", { ts: "2026-12-22T08:30:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(prePlanTwoTurns), liveNewerInfo, { segs: prePlanTwoTurns, hasMore: true, working: true }))
        .toMatchObject({ id: "session-plan", superseded: false, done: 1, total: 3 });

      // 11. Older-node task placeholder plan (plan.session=true) also respects stale-tail blocking (supervision or 2 later turns).
      const placeholderSegs = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-18T20:50:00Z" })),
        plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-21T05:53:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(placeholderSegs), timedInfo, { segs: placeholderSegs, working: true }))
        .toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const placeholderTwoLaterTurns = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-18T20:50:00Z" })),
        plain("u2", user("u2", { ts: "2026-12-22T08:00:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T08:05:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(placeholderTwoLaterTurns), timedInfo, { segs: placeholderTwoLaterTurns, working: true }))
        .toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      // Single post-plan follow-up on an older-node placeholder keeps showing while actively working.
      const placeholderOneFollowUp = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1")),
        plain("u2", user("u2")),
      ];
      expect(withSessionPlan(latestPlan(placeholderOneFollowUp), info, { segs: placeholderOneFollowUp, working: true }))
        .toMatchObject({ id: "c1", session: true, superseded: false, done: 1, total: 3 });

      // 12. A session placeholder's old transcript boundaries must not override the newer live Session.plan time.
      const livePlaceholderInfo: PlanInfo = { ...info, at: "2026-12-22T12:00:00Z" };
      const oldPlaceholderCompact = {
        kind: "notice" as const,
        id: "old-placeholder-compact#0",
        item: {
          id: "old-placeholder-compact#0", seq: 2, role: "system" as const, kind: "notice" as const,
          ts: "2026-12-22T11:55:00Z", compact: { trigger: "auto" },
        } as Item,
      };
      const oldPlaceholderBoundaries = [
        stepsSeg("a", [task("c1", "TaskCreate"), oldPlaceholderCompact], user("u1", {
          ts: "2026-12-22T11:50:00Z", beforeCompact: true, retiredSegment: true,
        })),
        plain("u2", user("u2", { ts: "2026-12-22T11:51:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T11:52:00Z" })),
        plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-22T11:53:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(oldPlaceholderBoundaries), livePlaceholderInfo, {
        segs: oldPlaceholderBoundaries,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: false, done: 1, total: 3 });
      expect(withSessionPlan(latestPlan(oldPlaceholderBoundaries), livePlaceholderInfo, {
        segs: oldPlaceholderBoundaries,
        working: true,
        pendingOwner: false,
      })).toMatchObject({ id: "c1", session: true, superseded: false, done: 1, total: 3 });

      const missingTimestampSourced = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        plain("relay", user("r1", { source: { kind: "conversation" } })),
      ];
      expect(withSessionPlan(latestPlan(missingTimestampSourced), livePlaceholderInfo, {
        segs: missingTimestampSourced,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const sameTimestampTwoTurns = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        plain("u2", user("u2", { ts: "2026-12-22T12:00:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T12:00:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(sameTimestampTwoTurns), livePlaceholderInfo, {
        segs: sameTimestampTwoTurns,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const sameTimestampSupervision = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-22T12:00:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(sameTimestampSupervision), livePlaceholderInfo, {
        segs: sameTimestampSupervision,
        working: true,
        pendingOwner: false,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const sameTimestampSourced = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        plain("relay", user("r1", { source: { kind: "conversation" }, ts: "2026-12-22T12:00:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(sameTimestampSourced), livePlaceholderInfo, {
        segs: sameTimestampSourced,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const laterPlaceholderCompact = {
        ...oldPlaceholderCompact,
        id: "new-placeholder-compact#0",
        item: { ...oldPlaceholderCompact.item, id: "new-placeholder-compact#0", ts: "2026-12-22T12:05:00Z" },
      };
      const laterSameSegmentCompact = [
        stepsSeg("a", [task("c1", "TaskCreate"), laterPlaceholderCompact], user("u1", { ts: "2026-12-22T11:50:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(laterSameSegmentCompact), livePlaceholderInfo, {
        segs: laterSameSegmentCompact,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const laterPlaceholderTurns = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        plain("u2", user("u2", { ts: "2026-12-22T12:05:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T12:06:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(laterPlaceholderTurns), livePlaceholderInfo, {
        segs: laterPlaceholderTurns,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const laterPlaceholderSupervision = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-22T12:05:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(laterPlaceholderSupervision), livePlaceholderInfo, {
        segs: laterPlaceholderSupervision,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const laterPlaceholderCompactionTail = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        stepsSeg("compact", [laterPlaceholderCompact], user("u2", { ts: "2026-12-22T12:05:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(laterPlaceholderCompactionTail), livePlaceholderInfo, {
        segs: laterPlaceholderCompactionTail,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const laterPlaceholderRetired = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-22T11:50:00Z" })),
        stepsSeg("retired", [], user("u1", { ts: "2026-12-22T12:05:00Z", retiredSegment: true })),
      ];
      expect(withSessionPlan(latestPlan(laterPlaceholderRetired), livePlaceholderInfo, {
        segs: laterPlaceholderRetired,
        working: true,
        pendingOwner: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      // Without info.at, the placeholder path keeps the original order-based conservative boundary behavior.
      const missingAtPlaceholderCompact = [
        stepsSeg("a", [task("c1", "TaskCreate"), oldPlaceholderCompact], user("u1", { ts: "2026-12-22T11:50:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(missingAtPlaceholderCompact), info, {
        segs: missingAtPlaceholderCompact,
        working: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const missingAtPlaceholderTwoTurns = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-18T20:50:00Z" })),
        plain("u2", user("u2", { ts: "2026-12-22T08:00:00Z" })),
        plain("u3", user("u3", { ts: "2026-12-22T08:05:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(missingAtPlaceholderTwoTurns), info, {
        segs: missingAtPlaceholderTwoTurns,
        working: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });

      const missingAtPlaceholderSupervision = [
        stepsSeg("a", [task("c1", "TaskCreate")], user("u1", { ts: "2026-12-18T20:50:00Z" })),
        plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-21T05:53:00Z" })),
      ];
      expect(withSessionPlan(latestPlan(missingAtPlaceholderSupervision), info, {
        segs: missingAtPlaceholderSupervision,
        working: true,
      })).toMatchObject({ id: "c1", session: true, superseded: true, done: 1, total: 3 });
    });
  });
});

describe("planStepAnchors", () => {
  const user = (id: string): UserMessage => ({ id, text: "do it", images: [], contexts: [] });
  const tw = (id: string, callId: string, list: Todo[], error = false): Segment["steps"][number] => ({
    kind: "tool",
    id,
    use: { id, seq: 1, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_use_id: callId, tool_input: { todos: list } } as Item,
    result: { id: `${id}-r`, seq: 2, role: "user", kind: "tool_result", tool_use_id: callId, is_error: error } as Item,
    images: [],
  });
  const seg = (id: string, steps: Segment["steps"], u?: UserMessage): Segment => ({
    id, user: u, steps, tools: steps.length, thoughts: 0, replies: 0, folds: [],
  });

  it("tracks first in_progress call across TodoWrite updates and leaves unstarted pending steps unanchored", () => {
    const s1 = tw("t1#0", "c-1", [
      { content: "读代码", status: "in_progress" },
      { content: "改实现", status: "pending" },
      { content: "补测试", status: "pending" },
    ]);
    const s2 = tw("t2#0", "c-2", [
      { content: "读代码", status: "completed" },
      { content: "改实现", status: "in_progress" },
      { content: "补测试", status: "pending" },
    ]);
    const s3 = tw("t3#0", "c-3", [
      { content: "读代码", status: "completed" },
      { content: "改实现", status: "completed" },
      { content: "补测试", status: "pending" },
    ], true); // refused call must not pollute anchors
    const segs = [seg("a", [s1, s2, s3], user("u1"))];
    const plan = latestPlan(segs)!;
    expect(planStepAnchors(segs, plan)).toEqual([
      { call: "c-1" },
      { call: "c-2" },
      undefined,
    ]);
  });

  it("tracks Claude Code TaskCreate/TaskUpdate by stable task id and ignores unstarted pending tasks", () => {
    const c = fixtureCase("task_tools_create_update_complete");
    const steps: Segment["steps"] = c.input.calls.map((call, i) => ({
      kind: "tool",
      id: `t${i}#0`,
      use: { id: `t${i}#0`, seq: i, role: "assistant", kind: "tool_use", tool_name: call.tool, tool_use_id: call.tool_use_id, tool_input: call.input } as Item,
      result: call.result === null ? undefined : ({
        id: `t${i}-r#0`, seq: i, role: "user", kind: "tool_result", tool_use_id: call.tool_use_id, text: call.result, is_error: call.is_error,
        ...(c.expected.plan_snapshots[i] ? { plan_snapshot: c.expected.plan_snapshots[i] } : {}),
      } as Item),
      images: [],
    }));
    const segs = [seg("a", steps, user("u1"))];
    const plan = latestPlan(segs)!;
    expect(planStepAnchors(segs, plan)).toEqual([
      { call: "toolu_4" }, // task:1 first entered in_progress at toolu_4
      { call: "toolu_6" }, // task:2 entered in_progress at toolu_6
      undefined,           // task:3 still pending
    ]);
  });

  it("tracks anchors across multi-exchange turns and fold snapshots, and isolates earlier user turns", () => {
    const earlierTurn = seg("old", [
      tw("old#0", "c-old", [
        { content: "跑测试", status: "completed" },
        { content: "写文档", status: "completed" },
      ]),
    ], user("u1"));
    const turn2a = seg("t2a", [
      tw("t2a#0", "c-2a", [
        { content: "跑测试", status: "pending" },
        { content: "写文档", status: "in_progress" },
      ]),
      { kind: "text", id: "n1#0", item: { id: "n1#0", seq: 3, role: "assistant", kind: "text", text: "继续。" } as Item },
    ], user("u2"));
    const fold: Item = {
      id: "f#0", seq: 4, role: "assistant", kind: "fold",
      fold: {
        items: 4, tools: 2, thoughts: 0, through_seq: 8,
        plan_snapshot: {
          items: [
            { id: "todo:0" as PlanSnapshot["items"][number]["id"], subject: "跑测试", status: "pending" },
            { id: "todo:1" as PlanSnapshot["items"][number]["id"], subject: "写文档", status: "completed" },
            { id: "todo:2" as PlanSnapshot["items"][number]["id"], subject: "发 PR", status: "in_progress" },
          ],
          done: 1,
          total: 3,
        },
        tasks: [
          {
            replace: "todo",
            source_item_id: "t2b#0",
            source_tool_use_id: "c-2b",
            source_seq: 6,
            entries: [
              { id: "todo:0", subject: "跑测试", status: "pending" },
              { id: "todo:1", subject: "写文档", status: "completed" },
              { id: "todo:2", subject: "发 PR", status: "in_progress" },
            ],
          },
        ],
      },
    };
    const turn2b = { id: "t2b", steps: [{ kind: "fold" as const, id: fold.id, item: fold }], tools: 2, thoughts: 0, replies: 0, folds: [fold] };
    const segs = [earlierTurn, turn2a, turn2b];
    const plan = latestPlan(segs)!;
    expect(planStepAnchors(segs, plan)).toEqual([
      undefined,       // Turn 1's "跑测试" must NOT bleed into Turn 2's pending step
      { call: "c-2a" }, // Turn 2a started "写文档"
      { call: "c-2b" }, // Fold snapshot started "发 PR"
    ]);
  });

  it("does not leak an anchor between duplicate step titles when the second copy is still pending", () => {
    const segs = [seg("a", [
      tw("t1#0", "c-1", [{ content: "跑测试", status: "in_progress" }, { content: "跑测试", status: "pending" }]),
      tw("t2#0", "c-2", [{ content: "跑测试", status: "completed" }, { content: "跑测试", status: "pending" }]),
    ], user("u1"))];
    const plan = latestPlan(segs)!;
    expect(planStepAnchors(segs, plan)).toEqual([{ call: "c-1" }, undefined]);
  });

  it("falls back to planId for started steps when a fold snapshot has no task tool_use_ids, while keeping pending unanchored", () => {
    const fold: Item = {
      id: "f-only#0", seq: 5, role: "assistant", kind: "fold",
      fold: {
        items: 3, tools: 2, thoughts: 0, through_seq: 8,
        plan_snapshot: {
          items: [
            { id: "task:1" as PlanSnapshot["items"][number]["id"], subject: "A", status: "completed" },
            { id: "task:2" as PlanSnapshot["items"][number]["id"], subject: "B", status: "pending" },
          ],
          done: 1,
          total: 2,
        },
      },
    };
    const segs = [{ id: "s", steps: [{ kind: "fold" as const, id: fold.id, item: fold }], tools: 2, thoughts: 0, replies: 0, folds: [fold] }];
    const plan = latestPlan(segs)!;
    expect(planStepAnchors(segs, plan)).toEqual([{ planId: "f-only#0" }, undefined]);
  });

  it("does not scan loaded history for the synthetic session-plan fallback", () => {
    const base = Array.from({ length: 20 }, (_, i) => seg(`s${i}`, [
      tw(`t${i}#0`, `c-${i}`, [{ content: "别的计划", status: "completed" }]),
    ]));
    const accessed = new Set<PropertyKey>();
    const history = new Proxy(base, {
      get(target, property, receiver) {
        if (typeof property === "string" && /^\d+$/.test(property)) accessed.add(property);
        return Reflect.get(target, property, receiver);
      },
    });
    const sessionPlan = {
      id: "session-plan",
      done: 1,
      total: 3,
      todos: [
        { content: "已完成", status: "completed" as const },
        { content: "进行中", status: "in_progress" as const },
        { content: "未开始", status: "pending" as const },
      ],
    };

    expect(planStepAnchors(history, sessionPlan)).toEqual([
      { planId: "session-plan" },
      { planId: "session-plan" },
      undefined,
    ]);
    expect(accessed.size).toBe(0);
  });
});

describe("lazy plan anchor resolution", () => {
  const emptySeg: Segment = { id: "seg", steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] };
  const plan = { id: "p-lazy", todos, done: 2, total: todos.length };

  beforeEach(() => {
    anchorResolveCalls.count = 0;
  });

  it("resolves PlanChip anchors only after the flyout opens and does not rerun while closed", async () => {
    await render(<PlanChip id="p-lazy" plan={plan} live segs={[emptySeg]} />);
    expect(anchorResolveCalls.count).toBe(0);

    await click(chip()!);
    expect(anchorResolveCalls.count).toBe(1);

    await click(chip()!);
    expect(anchorResolveCalls.count).toBe(1);

    await render(<PlanChip id="p-lazy" plan={plan} live segs={[{ ...emptySeg, id: "seg-2" }]} />);
    expect(anchorResolveCalls.count).toBe(1);

    await click(chip()!);
    expect(anchorResolveCalls.count).toBe(2);
  });

  it("resolves PlanPill anchors only after the flyout opens and keeps the last open result on close", async () => {
    await render(<PlanPill planId="p-lazy" todos={todos} total={todos.length} segs={[emptySeg]} />);
    expect(anchorResolveCalls.count).toBe(0);

    await click(pill()!);
    expect(anchorResolveCalls.count).toBe(1);

    await click(pill()!);
    expect(anchorResolveCalls.count).toBe(1);
  });
});

describe("PlanReveal step jumping", () => {
  const anchoredTodos: Todo[] = [
    { content: "读代码", status: "completed", anchor: { call: "c-1" } },
    { content: "补测试", status: "in_progress", anchor: { call: "c-3" } },
    { content: "更新文档", status: "pending" },
  ];

  it("renders anchored steps as buttons with localized labels and keeps unanchored pending steps static", async () => {
    const onJumpCall = vi.fn();
    await render(<PlanPill todos={anchoredTodos} onJumpCall={onJumpCall} onClose={() => {}} />);
    await click(pill()!);
    const rows = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(rows).toHaveLength(3);
    expect(rows[0].tagName).toBe("BUTTON");
    expect(rows[0].getAttribute("type")).toBe("button");
    expect(rows[0].className).toContain("cursor-pointer");
    expect(rows[0].getAttribute("aria-label")).toBe("跳转到步骤：读代码");
    expect(rows[0].getAttribute("title")).toBe("跳转到步骤：读代码");
    expect(rows[1].tagName).toBe("BUTTON");
    expect(rows[2].tagName).toBe("DIV");
    expect(rows[2].getAttribute("aria-label")).toBeNull();

    // Clicking static pending step keeps flyout open and triggers no jump
    await click(rows[2]);
    expect(flyout()).not.toBeNull();
    expect(onJumpCall).not.toHaveBeenCalled();

    // Clicking anchored step closes flyout and jumps to its tool call
    await click(rows[1]);
    expect(flyout()).toBeNull();
    expect(onJumpCall).toHaveBeenCalledWith("c-3");
  });

  it("supports keyboard Tab, Enter, Space, and Escape across anchored step buttons in the portal", async () => {
    const onJumpCall = vi.fn();
    await render(<PlanPill todos={anchoredTodos} onJumpCall={onJumpCall} onClose={() => {}} />);
    await click(pill()!);
    pill()!.focus();
    await key("Tab", pill()!);
    expect(document.activeElement).toBe(closeButton());
    // Tab from close button advances into step buttons instead of bouncing straight back to pill
    const stepButtons = [...flyout()!.querySelectorAll<HTMLButtonElement>("button[data-todo]")];
    expect(stepButtons).toHaveLength(2);
    // Shift+Tab from close button returns to trigger
    await key("Tab", stepButtons[1]);
    expect(document.activeElement).toBe(pill());

    // Enter on an anchored step button triggers jump and closes flyout; focus returns to the still-mounted trigger.
    stepButtons[0].focus();
    await key("Enter", stepButtons[0]);
    expect(onJumpCall).toHaveBeenCalledTimes(1);
    expect(onJumpCall).toHaveBeenLastCalledWith("c-1");
    expect(flyout()).toBeNull();
    expect(document.activeElement).toBe(pill());

    // Space on an anchored step button also triggers jump and closes flyout without dropping focus to body.
    await click(pill()!);
    const afterEnter = [...flyout()!.querySelectorAll<HTMLButtonElement>("button[data-todo]")];
    afterEnter[1].focus();
    await key(" ", afterEnter[1]);
    expect(onJumpCall).toHaveBeenCalledTimes(2);
    expect(onJumpCall).toHaveBeenLastCalledWith("c-3");
    expect(flyout()).toBeNull();
    expect(document.activeElement).toBe(pill());

    // Reopen and verify Escape still closes cleanly even when focus is on a step button
    await click(pill()!);
    const reopened = [...flyout()!.querySelectorAll<HTMLButtonElement>("button[data-todo]")];
    reopened[0].focus();
    await key("Escape", reopened[0]);
    expect(flyout()).toBeNull();
  });

  it("moves focus to a focusable landed target after a keyboard jump", async () => {
    const onJumpCall = vi.fn(async () => {});
    await render(
      <div data-chat-scroll>
        <div data-tool-use="c-1" tabIndex={0} />
        <PlanPill todos={anchoredTodos} onJumpCall={onJumpCall} />
      </div>,
    );
    await click(pill()!);
    const firstStep = flyout()!.querySelector<HTMLButtonElement>("button[data-todo]")!;
    firstStep.focus();
    await key("Enter", firstStep);
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 100)); });
    expect(document.activeElement).toBe(host.querySelector('[data-tool-use="c-1"]'));
  });

  it("respects prefers-reduced-motion when scrolling inside [data-chat-scroll]", async () => {
    forgetExpanded();
    const call = (n: number, name: string, input: Record<string, unknown>): Segment["steps"][number] => ({
      kind: "tool",
      id: `rm${n}#0`,
      use: { id: `rm${n}#0`, seq: n, role: "assistant", kind: "tool_use", tool_name: name, tool_use_id: `rm-${n}`, tool_input: input } as Item,
      result: { id: `rm${n}-r#0`, seq: n, role: "user", kind: "tool_result", tool_use_id: `rm-${n}`, text: "ok" } as Item,
      images: [],
    });
    const steps: Segment["steps"] = [
      call(1, "TodoWrite", { todos: [{ content: "读代码", status: "in_progress" }, { content: "补测试", status: "pending" }] }),
    ];
    const seg: Segment = { id: "seg-rm", steps, tools: steps.length, thoughts: 0, replies: 0, folds: [] };
    const plan = latestPlan([seg])!;
    const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: "plan-rm:", lineStyle: "agents" };
    const scrollTo = vi.fn();
    const origScrollTo = HTMLElement.prototype.scrollTo;
    const origMatchMedia = window.matchMedia;
    HTMLElement.prototype.scrollTo = scrollTo;
    window.matchMedia = ((query: string) => ({
      matches: query.includes("prefers-reduced-motion"),
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    })) as typeof window.matchMedia;
    try {
      await render(
        <div data-chat-scroll style={{ height: 400, overflowY: "auto" }}>
          <ChatContext.Provider value={ctx}>
            <SegmentView seg={seg} live mid="m" sid="s" expandFold={async () => {}} plan={plan} />
          </ChatContext.Provider>
        </div>,
      );
      await act(async () => { await vi.dynamicImportSettled(); });
      await click(chip()!);
      await click(flyout()!.querySelector("button[data-todo]")!);
      await act(async () => { await new Promise((r) => setTimeout(r, 80)); });
      expect(scrollTo).toHaveBeenCalledWith(expect.objectContaining({ behavior: "auto" }));
    } finally {
      HTMLElement.prototype.scrollTo = origScrollTo;
      window.matchMedia = origMatchMedia;
    }
  });

  it("jumps via onJumpPlan when PlanPill has a reachable PlanChip fallback anchor", async () => {
    const onJumpPlan = vi.fn();
    const planOnlyTodos: Todo[] = [
      { content: "读代码", status: "completed", anchor: { planId: "p-chip" } },
      { content: "更新文档", status: "pending" },
    ];
    await render(<PlanPill planId="p-chip" todos={planOnlyTodos} hasPlanChip onJumpPlan={onJumpPlan} />);
    await click(pill()!);
    const rows = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(rows.map((r) => r.tagName)).toEqual(["BUTTON", "DIV"]);
    await click(rows[0]);
    expect(flyout()).toBeNull();
    expect(onJumpPlan).toHaveBeenCalledWith("p-chip");
  });

  it("resolves earlier-exchange anchors in PlanChip when planSegs spans multiple exchanges", async () => {
    forgetExpanded();
    const call = (n: number, name: string, input: Record<string, unknown>): Segment["steps"][number] => ({
      kind: "tool",
      id: `mx${n}#0`,
      use: { id: `mx${n}#0`, seq: n, role: "assistant", kind: "tool_use", tool_name: name, tool_use_id: `mx-${n}`, tool_input: input } as Item,
      result: { id: `mx${n}-r#0`, seq: n, role: "user", kind: "tool_result", tool_use_id: `mx-${n}`, text: "ok" } as Item,
      images: [],
    });
    const seg0: Segment = {
      id: "seg-earlier",
      steps: [
        call(1, "TodoWrite", { todos: [{ content: "读代码", status: "in_progress" }, { content: "跑测试", status: "pending" }] }),
        { kind: "text", id: "n2#0", item: { id: "n2#0", seq: 2, role: "assistant", kind: "text", text: "第一步完成。" } as Item },
      ],
      tools: 1, thoughts: 0, replies: 0, folds: [], turnContinues: true,
    };
    const seg1: Segment = {
      id: "seg-current",
      steps: [
        call(3, "TodoWrite", { todos: [{ content: "读代码", status: "completed" }, { content: "跑测试", status: "in_progress" }] }),
      ],
      tools: 1, thoughts: 0, replies: 0, folds: [],
    };
    const segs = [seg0, seg1];
    const plan = latestPlan(segs)!;
    const jumped: string[] = [];
    const ctx: ChatContextValue = {
      tasks: emptyTaskIndex(),
      subagents: [],
      scope: "plan-mx:",
      lineStyle: "agents",
      jumpToCall: (c) => jumped.push(c),
    };
    await render(
      <ChatContext.Provider value={ctx}>
        <SegmentView seg={seg1} live mid="m" sid="s" expandFold={async () => {}} plan={plan} planSegs={segs} />
      </ChatContext.Provider>,
    );
    await act(async () => { await vi.dynamicImportSettled(); });
    await click(chip()!);
    const buttons = [...flyout()!.querySelectorAll<HTMLButtonElement>("button[data-todo]")];
    expect(buttons).toHaveLength(2);
    await click(buttons[0]);
    expect(jumped).toEqual(["mx-1"]);
  });

  it("clicking a step in PlanChip expands its collapsed WorkGroup, scrolls inside [data-chat-scroll], and highlights gently", async () => {
    forgetExpanded();
    const call = (n: number, name: string, input: Record<string, unknown>): Segment["steps"][number] => ({
      kind: "tool",
      id: `t${n}#0`,
      use: { id: `t${n}#0`, seq: n, role: "assistant", kind: "tool_use", tool_name: name, tool_use_id: `c-${n}`, tool_input: input } as Item,
      result: { id: `t${n}-r#0`, seq: n, role: "user", kind: "tool_result", tool_use_id: `c-${n}`, text: "ok" } as Item,
      images: [],
    });
    const steps: Segment["steps"] = [
      call(1, "TodoWrite", { todos: [{ content: "读代码", status: "in_progress" }, { content: "改实现", status: "pending" }, { content: "更新文档", status: "pending" }] }),
      call(2, "Read", { file_path: "PlanCard.tsx" }),
      call(3, "TodoWrite", { todos: [{ content: "读代码", status: "completed" }, { content: "改实现", status: "in_progress" }, { content: "更新文档", status: "pending" }] }),
    ];
    const seg: Segment = { id: "seg-jump", steps, tools: steps.length, thoughts: 0, replies: 0, folds: [] };
    const plan = latestPlan([seg])!;
    const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: "plan-jump:", lineStyle: "agents" };
    const scrollTo = vi.fn();
    const animate = vi.fn(() => ({ cancel: vi.fn(), addEventListener: vi.fn() }));
    const origScrollTo = HTMLElement.prototype.scrollTo;
    const origAnimate = HTMLElement.prototype.animate;
    HTMLElement.prototype.scrollTo = scrollTo;
    HTMLElement.prototype.animate = animate as unknown as typeof HTMLElement.prototype.animate;
    try {
      await render(
        <div data-chat-scroll style={{ height: 400, overflowY: "auto" }}>
          <ChatContext.Provider value={ctx}>
            <SegmentView seg={seg} live mid="m" sid="s" expandFold={async () => {}} plan={plan} />
          </ChatContext.Provider>
        </div>,
      );
      await act(async () => { await vi.dynamicImportSettled(); });
      // WorkGroup starts collapsed by default (Super Rule 2)
      expect(host.querySelector('[data-tool-use="c-1"]')).toBeNull();
      await click(chip()!);
      const rows = [...flyout()!.querySelectorAll("[data-todo]")];
      expect(rows.map((r) => r.tagName)).toEqual(["BUTTON", "BUTTON", "DIV"]);
      await click(rows[0]);
      // Wait for rAF settle
      await act(async () => { await new Promise((r) => setTimeout(r, 80)); });
      expect(flyout()).toBeNull();
      const landed = host.querySelector<HTMLElement>('[data-tool-use="c-1"]');
      expect(landed).not.toBeNull();
      expect(scrollTo).toHaveBeenCalled();
      expect(animate).toHaveBeenCalled();
      expect(landed!.dataset.planJumpHighlight).toBe("true");
    } finally {
      HTMLElement.prototype.scrollTo = origScrollTo;
      HTMLElement.prototype.animate = origAnimate;
    }
  });

  it("degrades planId-only steps to non-interactive when no PlanChip target is reachable on the page", async () => {
    const planOnlyTodos: Todo[] = [
      { content: "读代码", status: "completed", anchor: { planId: "missing-plan" } },
      { content: "更新文档", status: "pending" },
    ];
    await render(<PlanPill todos={planOnlyTodos} hasPlanChip={false} />);
    await click(pill()!);
    const rows = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(rows.map((r) => r.tagName)).toEqual(["DIV", "DIV"]);
  });

  it("keeps call steps static on PlanPill when work steps are hidden but the plan chip is still present", async () => {
    setWorkStepsHiddenPlacements();
    const onJumpCall = vi.fn();
    const onJumpPlan = vi.fn();
    const hiddenTodos: Todo[] = [
      { content: "打开工具调用", status: "completed", anchor: { call: "c-hidden" } },
      { content: "回到计划", status: "in_progress", anchor: { planId: "p-hidden" } },
      { content: "还没开始", status: "pending" },
    ];
    await render(
      <PlanPill
        todos={hiddenTodos}
        planId="p-hidden"
        hasPlanChip
        onJumpCall={onJumpCall}
        onJumpPlan={onJumpPlan}
      />,
    );
    await click(pill()!);
    const rows = [...flyout()!.querySelectorAll("[data-todo]")];
    // The call target is not rendered when work steps are hidden, but the chip itself exists in the thinking block.
    expect(rows.map((r) => r.tagName)).toEqual(["DIV", "BUTTON", "DIV"]);
    expect(flyout()!.querySelectorAll("[data-plan-step-jump]")).toHaveLength(1);

    await click(rows[0]);
    expect(onJumpCall).not.toHaveBeenCalled();
    await click(rows[1]);
    expect(onJumpPlan).toHaveBeenCalledWith("p-hidden");
  });

  it("disables both PlanPill jumps when no plan chip surface exists under hidden work steps", async () => {
    setWorkStepsHiddenPlacements();
    const onJumpCall = vi.fn();
    const onJumpPlan = vi.fn();
    const hiddenTodos: Todo[] = [
      { content: "打开工具调用", status: "completed", anchor: { call: "c-hidden" } },
      { content: "回到计划", status: "in_progress", anchor: { planId: "p-hidden" } },
      { content: "还没开始", status: "pending" },
    ];
    await render(
      <PlanPill
        todos={hiddenTodos}
        planId="p-hidden"
        hasPlanChip={false}
        onJumpCall={onJumpCall}
        onJumpPlan={onJumpPlan}
      />,
    );
    await click(pill()!);
    const rows = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(rows.map((r) => r.tagName)).toEqual(["DIV", "DIV", "DIV"]);
    expect(flyout()!.querySelectorAll("[data-plan-step-jump]")).toHaveLength(0);

    await click(rows[0]);
    await click(rows[1]);
    expect(onJumpCall).not.toHaveBeenCalled();
    expect(onJumpPlan).not.toHaveBeenCalled();
  });

  it("gates call jumps on PlanChip but keeps planId jumps reachable when work steps hide under a thinking block", async () => {
    setWorkStepsHiddenPlacements();
    const items: Item[] = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "按计划改", ts: "2026-12-25T00:00:00Z" },
      { id: "th#0", seq: 2, role: "assistant", kind: "thinking", text: "先理清步骤", ts: "2026-12-25T00:00:01Z" },
      {
        id: "tw#0", seq: 3, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_use_id: "c-tw",
        tool_input: { todos }, ts: "2026-12-25T00:00:02Z",
      },
      { id: "tw-r#0", seq: 4, role: "user", kind: "tool_result", tool_use_id: "c-tw", text: "ok", ts: "2026-12-25T00:00:03Z" },
    ];
    const seg = segments(items)[0]!;
    const derived = latestPlan([seg])!;
    const plan = {
      ...derived,
      todos: derived.todos.map((todo, i) => {
        if (i === 0) return { ...todo, anchor: { call: "c-tw" } };
        if (i === 1) return { ...todo, anchor: { planId: derived.id } };
        return todo;
      }),
    };
    const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: "plan-think-gate:", lineStyle: "agents" };
    await render(
      <div data-chat-scroll>
        <ChatContext.Provider value={ctx}>
          <SegmentView seg={seg} live mid="m" sid="s" expandFold={async () => {}} plan={plan} />
        </ChatContext.Provider>
      </div>,
    );
    await act(async () => { await vi.dynamicImportSettled(); });

    // The chip is still rendered inside the visible thinking block (SegmentView thinkingProps).
    expect(chip()).not.toBeNull();
    await click(chip()!);
    const rows = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(rows).toHaveLength(derived.todos.length);
    // call target absent (work nodes hidden) → static; planId target is the chip itself → jumpable.
    expect(rows[0]!.tagName).toBe("DIV");
    expect(rows[1]!.tagName).toBe("BUTTON");
    expect(rows[2]!.tagName).toBe("DIV");
    const jumpButtons = [...flyout()!.querySelectorAll<HTMLElement>("[data-plan-step-jump]")];
    expect(jumpButtons).toHaveLength(1);
    expect(jumpButtons[0]!.dataset.planAnchor).toBe(derived.id);

    await click(rows[1]!);
    // The planId jump is accepted by the chip surface; focus stays on the trigger as the target is the chip itself.
    expect(flyout()).toBeNull();
  });

  it("keeps plan entry visibility and jump targets unchanged across missing, unadopted, partially adopted, and explicitly hidden process-block layouts", async () => {
    const buildTurn = (withThinking: boolean) => {
      const items: Item[] = [
        { id: "u1#0", seq: 1, role: "user", kind: "text", text: "按计划改", ts: "2026-12-26T00:00:00Z" },
        ...(withThinking ? [{ id: "th#0", seq: 2, role: "assistant" as const, kind: "thinking" as const, text: "先理清步骤", ts: "2026-12-26T00:00:01Z" }] : []),
        {
          id: "tw#0", seq: 3, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_use_id: "c-tw",
          tool_input: { todos }, ts: "2026-12-26T00:00:02Z",
        },
        { id: "tw-r#0", seq: 4, role: "user", kind: "tool_result", tool_use_id: "c-tw", text: "ok", ts: "2026-12-26T00:00:03Z" },
      ];
      const seg = segments(items)[0]!;
      const derived = latestPlan([seg])!;
      const pillTodos: Todo[] = [
        { content: "打开工具调用", status: "completed", anchor: { call: "c-tw" } },
        { content: "回到计划", status: "in_progress", anchor: { planId: derived.id } },
        { content: "还没开始", status: "pending" },
      ];
      return { seg, derived, pillTodos };
    };

    const verifyCase = async (opts: {
      scope: string;
      withThinking: boolean;
      expectWorkBlock: boolean;
      expectChip: boolean;
      expectCallJump: boolean;
      expectPlanJump: boolean;
    }) => {
      const { seg, derived, pillTodos } = buildTurn(opts.withThinking);
      const onJumpCall = vi.fn();
      const onJumpPlan = vi.fn();
      const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: opts.scope, lineStyle: "agents" };
      await render(
        <div data-chat-scroll>
          <ChatContext.Provider value={ctx}>
            <SegmentView seg={seg} live mid="m" sid="s" expandFold={async () => {}} plan={derived} />
            <PlanPill
              todos={pillTodos}
              planId={derived.id}
              segs={[seg]}
              hasPlanChip
              onJumpCall={onJumpCall}
              onJumpPlan={onJumpPlan}
            />
          </ChatContext.Provider>
        </div>,
      );
      await act(async () => { await vi.dynamicImportSettled(); });

      expect(Boolean(host.querySelector(`[data-ui-placement="${WORK_STEPS_BLOCK}"]`))).toBe(opts.expectWorkBlock);
      expect(Boolean(chip())).toBe(opts.expectChip);
      expect(pill()).not.toBeNull();

      await click(pill()!);
      const rows = [...flyout()!.querySelectorAll("[data-todo]")];
      expect(rows.map((r) => r.tagName)).toEqual([
        opts.expectCallJump ? "BUTTON" : "DIV",
        opts.expectPlanJump ? "BUTTON" : "DIV",
        "DIV",
      ]);

      await click(rows[0]!);
      if (opts.expectCallJump) {
        expect(onJumpCall).toHaveBeenCalledWith("c-tw");
        await click(pill()!);
      } else {
        expect(onJumpCall).not.toHaveBeenCalled();
      }

      const rowsAfterCall = [...flyout()!.querySelectorAll("[data-todo]")];
      await click(rowsAfterCall[1]!);
      if (opts.expectPlanJump) {
        expect(onJumpPlan).toHaveBeenCalledWith(derived.id);
      } else {
        expect(onJumpPlan).not.toHaveBeenCalled();
        await click(pill()!);
      }
    };

    // 1. No layout data
    placementState.value = undefined;
    await verifyCase({ scope: "plan-case-none:", withThinking: true, expectWorkBlock: true, expectChip: true, expectCallJump: true, expectPlanJump: true });

    // 2. Unadopted layout (empty baseline/overrides)
    setProcessBlocksPlacements({});
    await verifyCase({ scope: "plan-case-unadopted:", withThinking: true, expectWorkBlock: true, expectChip: true, expectCallJump: true, expectPlanJump: true });

    // 3. Partial adoption: only turn-sources adopted hidden; work-steps & thinking-block remain released pinned
    setProcessBlocksPlacements({ baselineEntries: [{ id: TURN_SOURCES_BLOCK, visibility: "hidden" }] });
    await verifyCase({ scope: "plan-case-partial-unrelated:", withThinking: true, expectWorkBlock: true, expectChip: true, expectCallJump: true, expectPlanJump: true });

    // 4. Partial adoption: only work-steps adopted hidden while thinking-block stays unadopted (with thinking)
    setProcessBlocksPlacements({ baselineEntries: [{ id: WORK_STEPS_BLOCK, visibility: "hidden" }] });
    await verifyCase({ scope: "plan-case-partial-work-hidden:", withThinking: true, expectWorkBlock: false, expectChip: true, expectCallJump: false, expectPlanJump: true });

    // 5. Partial adoption: only thinking-block adopted hidden while work-steps stays unadopted
    setProcessBlocksPlacements({ baselineEntries: [{ id: THINKING_BLOCK, visibility: "hidden" }] });
    await verifyCase({ scope: "plan-case-partial-thinking-hidden:", withThinking: true, expectWorkBlock: true, expectChip: true, expectCallJump: true, expectPlanJump: true });

    // 6. Explicit hide of work-steps on a turn without thinking: no chip surface, neither jump active
    setWorkStepsHiddenPlacements();
    await verifyCase({ scope: "plan-case-work-hidden-no-thinking:", withThinking: false, expectWorkBlock: false, expectChip: false, expectCallJump: false, expectPlanJump: false });

    // 7. Explicit hide of both work-steps and thinking-block even when turn has thinking: no chip surface, neither jump active
    setProcessBlocksPlacements({
      baselineEntries: PROCESS_BLOCK_IDS.map((id) => ({ id, visibility: "pinned" })),
      overrideEntries: [
        { id: WORK_STEPS_BLOCK, visibility: "hidden" },
        { id: THINKING_BLOCK, visibility: "hidden" },
      ],
    });
    await verifyCase({ scope: "plan-case-both-hidden:", withThinking: true, expectWorkBlock: false, expectChip: false, expectCallJump: false, expectPlanJump: false });
  });

  it("keeps PlanCard and SegmentView consistent when server resolved hides work-steps or thinking-block", async () => {
    const items: Item[] = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "按计划改", ts: "2026-12-26T00:00:00Z" },
      { id: "th#0", seq: 2, role: "assistant", kind: "thinking", text: "先理清步骤", ts: "2026-12-26T00:00:01Z" },
      {
        id: "tw#0", seq: 3, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_use_id: "c-tw",
        tool_input: { todos }, ts: "2026-12-26T00:00:02Z",
      },
      { id: "tw-r#0", seq: 4, role: "user", kind: "tool_result", tool_use_id: "c-tw", text: "ok", ts: "2026-12-26T00:00:03Z" },
    ];
    const seg = segments(items)[0]!;
    const derived = latestPlan([seg])!;
    const plan = {
      ...derived,
      todos: derived.todos.map((todo, i) => {
        if (i === 0) return { ...todo, anchor: { call: "c-tw" } };
        if (i === 1) return { ...todo, anchor: { planId: derived.id } };
        return todo;
      }),
    };
    const pillTodos: Todo[] = [
      { content: "打开工具调用", status: "completed", anchor: { call: "c-tw" } },
      { content: "回到计划", status: "in_progress", anchor: { planId: derived.id } },
      { content: "还没开始", status: "pending" },
    ];

    // Server `resolved` hides work-steps while raw layout has no overrides.
    setProcessBlocksPlacements({
      resolvedEntries: PROCESS_BLOCK_IDS.map((id) => ({
        id,
        visibility: id === WORK_STEPS_BLOCK ? "hidden" : "pinned",
        source: id === WORK_STEPS_BLOCK ? "override" : "released",
      })),
    });
    const onJumpCall1 = vi.fn();
    const onJumpPlan1 = vi.fn();
    await render(
      <div data-chat-scroll>
        <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope: "plan-resolved-work:", lineStyle: "agents" }}>
          <SegmentView seg={seg} live mid="m" sid="s" expandFold={async () => {}} plan={plan} />
          <PlanPill todos={pillTodos} planId={derived.id} segs={[seg]} hasPlanChip onJumpCall={onJumpCall1} onJumpPlan={onJumpPlan1} />
        </ChatContext.Provider>
      </div>,
    );
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(host.querySelector(`[data-ui-placement="${WORK_STEPS_BLOCK}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${THINKING_BLOCK}"]`)).not.toBeNull();
    expect(chip()).not.toBeNull();

    // PlanChip disables call jump and keeps planId jump.
    await click(chip()!);
    expect([...flyout()!.querySelectorAll("[data-todo]")].slice(0, 3).map((r) => r.tagName)).toEqual(["DIV", "BUTTON", "DIV"]);
    await click(chip()!);

    // PlanPill disables call jump and keeps planId jump.
    await click(pill()!);
    const pillRows1 = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(pillRows1.map((r) => r.tagName)).toEqual(["DIV", "BUTTON", "DIV"]);
    await click(pillRows1[0]!);
    expect(onJumpCall1).not.toHaveBeenCalled();
    await click(pillRows1[1]!);
    expect(onJumpPlan1).toHaveBeenCalledWith(derived.id);

    // Server `resolved` hides both work-steps and thinking-block while raw layout has no overrides.
    setProcessBlocksPlacements({
      resolvedEntries: PROCESS_BLOCK_IDS.map((id) => ({
        id,
        visibility: id === WORK_STEPS_BLOCK || id === THINKING_BLOCK ? "hidden" : "pinned",
        source: id === WORK_STEPS_BLOCK || id === THINKING_BLOCK ? "override" : "released",
      })),
    });
    const onJumpCall2 = vi.fn();
    const onJumpPlan2 = vi.fn();
    await render(
      <div data-chat-scroll>
        <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope: "plan-resolved-both:", lineStyle: "agents" }}>
          <SegmentView seg={seg} live mid="m" sid="s" expandFold={async () => {}} plan={plan} />
          <PlanPill todos={pillTodos} planId={derived.id} segs={[seg]} hasPlanChip onJumpCall={onJumpCall2} onJumpPlan={onJumpPlan2} />
        </ChatContext.Provider>
      </div>,
    );
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(host.querySelector(`[data-ui-placement="${WORK_STEPS_BLOCK}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${THINKING_BLOCK}"]`)).toBeNull();
    expect(chip()).toBeNull();

    await click(pill()!);
    const pillRows2 = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(pillRows2.map((r) => r.tagName)).toEqual(["DIV", "DIV", "DIV"]);
    await click(pillRows2[0]!);
    await click(pillRows2[1]!);
    expect(onJumpCall2).not.toHaveBeenCalled();
    expect(onJumpPlan2).not.toHaveBeenCalled();
    await click(pill()!);
    expect(flyout()).toBeNull();

    // Server `resolved` hides only thinking-block while work-steps stays pinned.
    setProcessBlocksPlacements({
      resolvedEntries: PROCESS_BLOCK_IDS.map((id) => ({
        id,
        visibility: id === THINKING_BLOCK ? "hidden" : "pinned",
        source: id === THINKING_BLOCK ? "override" : "released",
      })),
    });
    const onJumpCall3 = vi.fn();
    const onJumpPlan3 = vi.fn();
    await render(
      <div data-chat-scroll>
        <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope: "plan-resolved-thinking:", lineStyle: "agents" }}>
          <SegmentView seg={seg} live mid="m" sid="s" expandFold={async () => {}} plan={plan} />
          <PlanPill todos={pillTodos} planId={derived.id} segs={[seg]} hasPlanChip onJumpCall={onJumpCall3} onJumpPlan={onJumpPlan3} />
        </ChatContext.Provider>
      </div>,
    );
    await act(async () => { await vi.dynamicImportSettled(); });

    expect(host.querySelector(`[data-ui-placement="${WORK_STEPS_BLOCK}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${THINKING_BLOCK}"]`)).toBeNull();
    expect(chip()).not.toBeNull();

    await click(pill()!);
    const pillRows3 = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(pillRows3.map((r) => r.tagName)).toEqual(["BUTTON", "BUTTON", "DIV"]);
    await click(pillRows3[0]!);
    expect(onJumpCall3).toHaveBeenCalledWith("c-tw");
    await click(pill()!);
    await click(flyout()!.querySelectorAll("[data-todo]")[1]!);
    expect(onJumpPlan3).toHaveBeenCalledWith(derived.id);
  });

  it("provides concise jump_step copy in en, zh-Hans, and ja without touching startup-namespaces.json", async () => {
    expect(startupNamespaces.some((k) => k === "chat-plancard" || k.startsWith("chat-plancard."))).toBe(false);
    try {
      await initI18n("en");
      expect(t("chat-plancard.jump_step", { step: "Run tests" })).toBe("Jump to step: Run tests");
      await initI18n("zh-Hans");
      expect(t("chat-plancard.jump_step", { step: "跑测试" })).toBe("跳转到步骤：跑测试");
      await initI18n("ja");
      expect(t("chat-plancard.jump_step", { step: "テスト実行" })).toBe("ステップへ移動：テスト実行");
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("uses the control radius token instead of hardcoded 8px radii", () => {
    const cardSource = readFileSync(resolve(import.meta.dirname, "PlanCard.tsx"), "utf8");
    const anchorsSource = readFileSync(resolve(import.meta.dirname, "plan-step-anchors.ts"), "utf8");

    expect(cardSource).toContain("rounded-control");
    expect(cardSource).not.toContain("rounded-[8px]");
    expect(anchorsSource).toContain('"var(--radius-control)"');
    expect(anchorsSource).not.toContain('borderRadius: "8px"');
  });
});
