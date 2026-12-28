import { expect, it } from "vitest";
import { taskID, taskManagerID, type TaskDetailRow } from "../../features/tasks/types";
import { assistantEntries } from "../../lib/assistant-entries";
import { normalizeTree, type Direction, type DirectionAgent } from "../../lib/direction-tree";
import { createDirectionAgentWaitObserver, suppressedStepRollups } from "../../lib/conversation-subtask-status";
import { directUserWaiting, directWaitingCount } from "../../lib/direct-waiting";
import { conversationID } from "../../lib/ids-wire";
import { taskSessionLookup, type AnsweredCard } from "../../lib/store";
import { taskDetailToTodoRow, taskSummaryToTodo } from "../../lib/todo-domain-wire";
import { withInteractionLookup, type Todo } from "../../lib/todos";
import type { Interaction, Session } from "../../lib/types";
import { answeredLookup, answeredSessions } from "./answered-lookup";
import { mainDirectionCounts, mainScopeCounts } from "./use-main-waiting";

const approval: Interaction = { id: "one-question", machine_id: "studio", session_id: "garden-worker", kind: "question" };
const secretary: Direction = {
  id: "main", name: "", secretary: true, running: true,
  counts: { working: 0, needs_you: 2, stuck: 0, review: 1, user_check: 1 },
  tasks: [
    { id: "garden", title: "Choose the planters", state: "needs_you", agents: [{ ...approval, title: "Compare planters", state: "needs_you" }] },
    { id: "seeds", title: "Pick seeds", state: "needs_you" },
  ],
};

it("excludes only a known recheck from the main badge, keeping unlisted and live requests", () => {
  const rows: Todo[] = ["garden", "seeds"].map((id) => ({
    id, title: id, created_at: "", updated_at: "", phase: "needs_you", needs: { kind: "decision" }, freshness: "recheck",
  }));
  const node = { ...secretary, counts: { ...secretary.counts, needs_you: 3 } };
  const counts = mainDirectionCounts(node, {
    waiting: [], ownAsks: [approval], count: 1, requestTodos: new Map(rows.map((todo) => [todo.id, todo])),
  });
  expect(counts.needs_you).toBe(2);
});

it("counts a shared task and its mirrored approval once alongside separate direct requests", () => {
  const garden = { id: "garden", title: "Choose the planters", created_at: "2026-12-09T10:00:00Z", updated_at: "2026-12-09T10:00:00Z" };
  const ownAsks: Interaction[] = [
    { ...approval, machine_id: "hub", session_id: "main", id: "main-copy", mirror_of: approval.id },
    { ...approval, machine_id: "hub", session_id: "main", id: "more-water" },
    { ...approval, machine_id: "hub", session_id: "main", id: "more-water-copy", mirror_of: "more-water" },
  ];
  const counts = mainDirectionCounts(secretary, {
    waiting: [{ kind: "task", key: "task:garden", todo: garden, status: "needs_you", asks: [approval], countsOpen: true }],
    ownAsks,
    count: 4,
  });
  expect(counts).toEqual({ needs_you: 3, running: true, user_check: 1 });
});

it("counts a child request and its main chat mirror once, including in a visible direction", () => {
  const todo = { id: "parent", title: "Garden", created_at: "", updated_at: "" };
  const parent = { kind: "task" as const, key: "task:parent", todo, status: "needs_you" as const, asks: [], countsOpen: true };
  const waiting = [{ ...parent, steps: [{ ...parent, key: "task:garden", todo: { ...todo, id: "garden" }, asks: [approval] }] }];
  const ownAsks = [{ ...approval, id: "copy", session_id: "main", mirror_of: approval.id }];
  expect(mainDirectionCounts(undefined, { waiting, ownAsks, count: 1 }).needs_you).toBe(1);
  expect(mainDirectionCounts(secretary, { waiting, ownAsks, count: 1 }).needs_you).toBe(2);
});

it("uses the older main session's scalar when individual waiting cards are unavailable", () => {
  const waiting = { waiting: [], ownAsks: [], count: 3 };
  expect(mainDirectionCounts(undefined, waiting)).toEqual({ needs_you: 3, running: false });
  expect(mainDirectionCounts(secretary, waiting)).toEqual({ needs_you: 3, running: true, user_check: 1 });
});

it("keeps ordinary chat tasks and plans in their sidebar homes while the main tray still gathers them", () => {
  const garden = { id: "garden", title: "Choose the planters", created_at: "2026-12-09T10:00:00Z", updated_at: "2026-12-09T10:00:00Z" };
  const own = { ...secretary, counts: { ...secretary.counts, needs_you: 0 }, tasks: [] };
  const conversation = { ...secretary, id: "garden-chat", secretary: undefined, tasks: [secretary.tasks![0]] };
  const counts = mainDirectionCounts(own, {
    waiting: [
      { kind: "task", key: "task:garden", todo: garden, status: "needs_you", asks: [approval], countsOpen: true },
      { kind: "plan", key: "plan:seeds", plan: { id: "seeds", conversation: "garden-chat", state: "open", tasks: [] } },
      { kind: "plan", key: "plan:pond", plan: { id: "pond", conversation: "main", state: "open", tasks: [] } },
    ],
    ownAsks: [{ ...approval, machine_id: "hub", session_id: "main", id: "main-copy", mirror_of: approval.id }],
    count: 4,
  }, [conversation]);
  expect(counts.needs_you).toBe(1);
});

it("removes a filed Agent and its mirrored request before applying a scalar secretary count", () => {
  const session = { machine_id: approval.machine_id, session_id: approval.session_id, title: "Planters", status: "blocked", state: "needs_you" as const, cwd: "/" };
  const visible = { ...secretary, id: "garden-chat", secretary: undefined, tasks: [], sessions: [{ ...session, source: "leader" }] };
  const counts = mainDirectionCounts({ ...secretary, tasks: [], counts: { ...secretary.counts, needs_you: 1 } }, {
    waiting: [{ kind: "agent", key: "agent:garden", session, asks: [approval] }],
    ownAsks: [
      { ...approval, machine_id: "hub", session_id: "main", id: "copy", mirror_of: approval.id },
      { ...approval, machine_id: "hub", session_id: "main", id: "secretary" },
    ],
    count: 3,
  }, [visible]);
  expect(counts.needs_you).toBe(1);
});

it("keeps a handed-off quiet approval with its supervisor while the main tree still shows its work", () => {
  const todo: Todo = {
    id: "garden", title: "Choose the planters", created_at: "", updated_at: "", quiet: true,
    origin: "main", phase: "pending_review", supervision: { supervisor: "current", state: "user_check" },
    delivery: { state: "pr", unblock: "user" },
  };
  const prior = { ...secretary, counts: { ...secretary.counts, needs_you: 0 }, tasks: [{ ...secretary.tasks![0], state: "review" as const }] };
  expect(mainDirectionCounts(prior, {
    waiting: [], ownAsks: [], count: 0, requestTodos: new Map([[todo.id, todo]]),
  })).toEqual({ needs_you: 0, running: true });

  const returned = { ...todo, origin: "previous", supervision: { ...todo.supervision!, supervisor: "main" } };
  const origin = { ...prior, id: "previous" };
  expect(mainDirectionCounts(undefined, {
    waiting: [{ kind: "task", key: `task:${todo.id}`, todo: returned, status: "needs_you", asks: [], countsOpen: true }],
    ownAsks: [], count: 1, requestTodos: new Map([[todo.id, returned]]),
  }, [origin]).needs_you).toBe(1);
});

it("reconciles a stale main sidebar row with a transferred decision or an active briefing hold", () => {
  const todo: Todo = {
    id: "garden", title: "Choose the planters", created_at: "", updated_at: "", quiet: true,
    origin: "main", phase: "future_phase" as Todo["phase"],
    supervision: { supervisor: "current", state: "needs_user" },
    ask: { outcome: "decide", verdict: "Choose the planters", asked_at: "2026-12-09T10:00:00Z" },
  };
  const prior = { ...secretary, counts: { ...secretary.counts, needs_you: 1 }, tasks: [secretary.tasks![0]] };
  const briefing = { ...todo, supervision: { state: "needs_user" as const, supervisor: "main" }, ask: { ...todo.ask!, for_briefing: true } };
  for (const td of [todo, briefing]) {
    const counts = mainDirectionCounts(prior, { waiting: [], ownAsks: [], count: 0, requestTodos: new Map([[td.id, td]]) });
    expect(counts.needs_you).toBe(0);
    expect(counts.running).toBe(true);
  }
});

it("reconciles a main sidebar parent that only summarizes a hidden child request", () => {
  const parent: Todo = {
    id: "garden", title: "Prepare the garden", origin: "main", created_at: "", updated_at: "",
    view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0, steps: { total: 1, done: 0 } },
  };
  const child: Todo = {
    id: "child", title: "Choose the planters", origin: "main", part_of: parent.id, created_at: "", updated_at: "", quiet: true,
    phase: "needs_you", supervision: { supervisor: "current", state: "needs_user" },
    ask: { outcome: "decide", verdict: "Choose the planters", asked_at: "2026-12-09T10:00:00Z" },
  };
  const held = { ...child, supervision: { supervisor: "main", state: "needs_user" as const }, ask: { ...child.ask!, for_briefing: true } };
  const prior = { ...secretary, counts: { ...secretary.counts, needs_you: 1 }, tasks: [{ ...secretary.tasks![0], agents: [] }] };
  const projection = (...todos: Todo[]) => {
    const requestTodos = new Map(todos.map((todo) => [todo.id, todo]));
    return { waiting: [], ownAsks: [], count: 0, requestTodos, stepRollupSuppressed: suppressedStepRollups(requestTodos.values()) };
  };
  const core = { ...parent, view: undefined, phase: "needs_you" as const };
  for (const input of [projection(parent, child), projection(parent, held), projection(core, child), projection(core, held)]) {
    expect(mainDirectionCounts(prior, input)).toMatchObject({ needs_you: 0, running: true });
    expect(mainDirectionCounts(prior, { ...input, ownAsks: [approval], count: 1 }).needs_you).toBe(1);
    expect(mainDirectionCounts({ ...prior, counts: secretary.counts }, input).needs_you).toBe(1);
    expect(mainDirectionCounts(withAgent(agent), input).needs_you).toBe(1);
    expect(mainDirectionCounts(withAgent(agent, 2), input).needs_you).toBe(2);
  }
  const other = { ...child, id: "other", supervision: undefined, ask: undefined, phase: "future" as Todo["phase"] };
  const mixed = { ...parent, view: { ...parent.view!, steps: { total: 2, done: 0 },
    asks: [{ id: "step:other/ask", kind: "decision", home: "todo" }] } };
  expect(mainDirectionCounts(prior, projection(mixed, held, other)).needs_you).toBe(1);
  expect(mainDirectionCounts(prior, projection(core, held, other)).needs_you).toBe(1);
  const home = { ...prior, id: "current", secretary: undefined, tasks: [] };
  const moved = { ...child, origin: "earlier" };
  const row = { kind: "task" as const, key: "task:garden", todo: core, status: "not_started" as const, asks: [], countsOpen: true };
  const gathered = { ...projection(core, moved), waiting: [{ ...row, steps: [{ ...row, key: "task:child", todo: moved }] }], count: 1 };
  expect(mainDirectionCounts(prior, gathered, [home]).needs_you).toBe(0);
  expect(mainDirectionCounts(prior, gathered).needs_you).toBe(1);
  expect(mainDirectionCounts(prior, { ...gathered, waiting: [{ ...row, asks: [approval] }] }, [home]).needs_you).toBe(1);
});

const at = "2026-12-09T10:00:00Z";
const garden = { id: taskID("garden"), manager: taskManagerID("assistant"), title: "Garden",
  created_at: at, updated_at: at, effective_direction_id: conversationID("main") };
const parent = taskSummaryToTodo({ ...garden, phase: "idle", idle: { reason: "not_started" } });
const detail = (fields: Partial<TaskDetailRow>) => taskDetailToTodoRow({
  ...garden, phase: "needs_you", origin: "main", notes: "", agents: [], quiet: true, done_at: null, ...fields,
})!;
const delivery = (supervisor: string, id = "delivery-" + supervisor, parentId = garden.id) => detail({
  id: taskID(id), part_of: parentId, phase: "pending_review",
  supervision: { supervisor, state: "user_check" }, delivery: { state: "pr", unblock: "user" },
});
const briefing = detail({ id: taskID("briefing"), part_of: garden.id, supervision: { supervisor: "main", state: "needs_user" },
  ask: { outcome: "decide", verdict: "Choose the planters", asked_at: at, for_briefing: true } });
const namedParent = (count: number): Direction => ({ ...secretary,
  counts: { working: 0, needs_you: count, review: 0, stuck: 0 }, tasks: [{ id: parent.id, title: parent.title, state: "needs_you" }],
});
function mainProjection(...todos: Todo[]) {
  return mainWithAsks(todos, []);
}
function mainWithAsks(todos: Todo[], ownAsks: Interaction[], supervisor?: Session, answered: Record<string, AnsweredCard> = {}) {
  const requestTodos = new Map(todos.map((todo) => [todo.id, todo]));
  const sessionSummaries = supervisor ? [supervisor] : [];
  const raw = withInteractionLookup(taskSessionLookup({ sessions: {}, sessionSummaries, taskRows: {} }), ownAsks);
  const lookup = answeredLookup(raw, ownAsks, answered);
  const entries = assistantEntries({ conversation: "main", conversationMachine: "hub", main: "main", interactions: ownAsks, todos,
    sessions: answeredSessions(sessionSummaries, ownAsks, answered), backgroundSupervisor: supervisor?.session_id, manager: supervisor?.manager, lookup,
    feed: [], plans: {}, now: Date.parse(at) });
  const waiting = directUserWaiting(entries.needsYou);
  return { waiting, ownAsks, count: directWaitingCount(waiting, ownAsks), requestTodos, raw, lookup, answered, stepRollupSuppressed: suppressedStepRollups(todos, lookup) };
}

it("discounts only a named tree request for an idle Core parent whose step moved out of Main", () => {
  const moved = delivery("current");
  const input = mainProjection(parent, moved);
  for (const count of [1, 2]) {
    const node = namedParent(count);
    expect(mainDirectionCounts(node, input)).toMatchObject({ needs_you: count - 1, running: true });
    expect(mainDirectionCounts({ ...node, tasks: [] }, input).needs_you).toBe(count);
    const unknown = taskSummaryToTodo({ ...garden, phase: "idle" });
    expect(mainDirectionCounts(node, mainProjection(unknown, moved)).needs_you).toBe(count);
  }
});

it("counts a current quiet approval once with its named Core parent, hidden steps and anonymous requests", () => {
  const current = delivery("main");
  for (const siblings of [[], [briefing], [delivery("other")], [briefing, delivery("other")]]) {
    const input = mainProjection(parent, current, ...siblings);
    expect(input.waiting.map((item) => item.key)).toEqual(["task:delivery-main"]);
    expect(mainDirectionCounts(namedParent(0), input).needs_you).toBe(1);
    expect(mainDirectionCounts(namedParent(1), input).needs_you).toBe(1);
    expect(mainDirectionCounts(namedParent(2), input).needs_you).toBe(2);
  }
  const unknown = taskSummaryToTodo({ ...garden, id: taskID("other"), part_of: garden.id, phase: "future" as TaskDetailRow["phase"] });
  const uncertain = mainProjection(parent, current, unknown);
  expect(uncertain.waiting.map((item) => item.key)).toEqual(["task:delivery-main"]);
  expect(mainDirectionCounts(namedParent(1), uncertain).needs_you).toBe(2);
});

it.each([0, 1])("counts two sibling approvals without counting their parent again (%i anonymous)", (anonymous) => {
  const input = mainProjection(parent, delivery("main", "first"), delivery("main", "second"));
  expect(input.waiting.map((row) => row.key).sort()).toEqual(["task:first", "task:second"]);
  expect(input.count).toBe(2);
  expect(mainDirectionCounts(namedParent(1 + anonymous), input).needs_you).toBe(2 + anonymous);
});

const agent = { machine_id: "studio", session_id: "garden-worker", title: "Choose a planter", agent: "codex", state: "needs_you" };
const question: Interaction = { ...approval, folded_under: "main", folded_under_machine_id: "hub" };
const withAgent = (run: DirectionAgent, count = 1) => normalizeTree({ directions: [{ ...namedParent(count),
  tasks: [{ id: parent.id, title: parent.title, state: "needs_you", agents: [run] }],
}] }).directions[0];

it.each([0, 1])("keeps a named parent request before and after its card arrives with only hidden steps (%i anonymous)", (anonymous) => {
  const count = 1 + anonymous;
  for (const child of [briefing, delivery("other")]) {
    const cards = [mainProjection(parent, child), mainWithAsks([parent, child], [question])];
    expect(cards.map((input) => input.count)).toEqual([0, 1]);
    expect(cards.map((input) => mainDirectionCounts(withAgent(agent, count), input).needs_you)).toEqual([count, count]);
    expect(mainDirectionCounts(withAgent({ ...agent, state: "working" }, count), cards[1]).needs_you).toBe(count);
  }
});

function agentLifecycle(todos: Todo[]) {
  const session: Session = { ...agent, manager: "assistant", assistant: true, state: "needs_you", status: "blocked", cwd: "/work",
    todo: { id: parent.id, title: parent.title } };
  const direct = { ...approval, manager: session.manager };
  const answered = { [direct.id]: { ix: direct, resolution: { answers: { "Which planter?": "Ceramic" } }, at: Date.parse(at) } };
  const working: Session = { ...session, state: "working", status: "active" };
  const inputs = [
    mainProjection(...todos),
    mainWithAsks(todos, [direct], session),
    mainWithAsks(todos, [], session, answered),
    mainWithAsks(todos, [], working),
    mainWithAsks(todos, [], { ...session, state: "idle", status: "idle" }),
    mainWithAsks(todos, [{ ...direct, id: "second-question" }], working, answered),
  ];
  return { inputs, working };
}

function mainAgentBadge() {
  const observe = createDirectionAgentWaitObserver();
  return (node: Direction, input: ReturnType<typeof mainWithAsks>) => {
    const settledTreeAgents = observe({ directions: [node] }, input.raw, input.answered);
    return mainDirectionCounts(node, { ...input, settledTreeAgents }).needs_you;
  };
}

it.each([0, 1])("retires only the answered Agent's stale tree count until its next question (%i anonymous)", (anonymous) => {
  const count = 1 + anonymous;
  const tree = withAgent(agent, count);
  for (const todos of [[parent], [parent, briefing], [parent, delivery("other")]]) {
    const { inputs, working } = agentLifecycle(todos);
    expect(inputs[2].lookup(agent.machine_id, agent.session_id)?.state).toBe("working");
    expect(inputs.map((input) => input.count)).toEqual([0, 1, 0, 0, 0, 1]);
    const badge = mainAgentBadge();
    expect(inputs.map((input) => badge(tree, input))).toEqual([count, count, anonymous, anonymous, anonymous, count]);
    const other = mainWithAsks(todos, [], { ...working, machine_id: "other" });
    expect(mainAgentBadge()(tree, other)).toBe(count);
    const nested = withAgent({ ...agent, children: [{ ...agent, session_id: "unloaded" }] }, count);
    const nestedBadge = mainAgentBadge();
    expect([nestedBadge(nested, inputs[1]), nestedBadge(nested, inputs[2])]).toEqual([count, count]);
  }
});

it.each([0, 1])("preserves anonymous requests and the approval after filtering the last named wait (%i anonymous)", (anonymous) => {
  const tree = withAgent(agent, 1 + anonymous);
  const { inputs } = agentLifecycle([parent, delivery("main")]);
  const rows = [inputs[1], inputs[2], inputs[3], inputs[5]];
  const badge = mainAgentBadge();
  expect(rows.map((input) => input.count)).toEqual([2, 1, 1, 2]);
  expect(rows.map((input) => badge(tree, input))).toEqual([2, 1, 1, 2].map((n) => n + anonymous));
  const scalar = { ...tree, tasks: [] };
  expect(rows.map((input) => mainDirectionCounts(scalar, input).needs_you)).toEqual([2, 1 + anonymous, 1 + anonymous, 2]);
});

it.each(["working", "removed"])("restores the next named Agent wait before the live card after a %s tree row", (clear) => {
  const { inputs } = agentLifecycle([parent]);
  const cleared = withAgent({ ...agent, state: "working" }, 0);
  if (clear === "removed") cleared.tasks = [];
  else cleared.tasks![0].state = "working";
  const badge = mainAgentBadge();
  const nodes = [withAgent(agent), withAgent(agent), withAgent(agent), cleared, withAgent(agent), withAgent(agent)];
  const counts = nodes.map((node, index) => badge(node, index ? inputs[3] : inputs[1]));
  expect(counts).toEqual([1, 0, 0, 0, 1, 1]);
  expect(mainAgentBadge()(withAgent(agent), inputs[3])).toBe(1);
  expect(mainAgentBadge()(withAgent(agent), inputs[2])).toBe(1);
});

const recommendation = detail({ id: taskID("recommend"), part_of: garden.id, ask_pending: true, needs: { kind: "decision" },
  supervision: { supervisor: "main", state: "needs_user" },
  ask: { outcome: "decide", verdict: "Choose the planters", recommend: "Ceramic", asked_at: at } });
it.each([0, 1])("counts a visible recommendation and any sibling approval once each (%i anonymous)", (anonymous) => {
  const node = namedParent(1 + anonymous);
  const only = mainProjection(parent, recommendation);
  const mixed = mainProjection(parent, recommendation, delivery("main"));
  expect(only.waiting.map((row) => row.key)).toEqual(["task:recommend"]);
  expect(mixed.waiting.map((row) => row.key).sort()).toEqual(["task:delivery-main", "task:recommend"]);
  expect([only, mixed].map((input) => mainDirectionCounts(node, input).needs_you)).toEqual([1 + anonymous, 2 + anonymous]);
});

it.each([0, 1])("recognizes a grandchild through an idle Core step and keeps an unresolved sibling (%i anonymous)", (anonymous) => {
  const middle = taskSummaryToTodo({ ...garden, id: taskID("middle"), part_of: garden.id, phase: "idle", idle: { reason: "not_started" } });
  const gate = delivery("main", "grandchild", taskID("middle"));
  const node = namedParent(1 + anonymous);
  const input = mainProjection(parent, middle, gate);
  expect(input.waiting.map((row) => row.key)).toEqual(["task:grandchild"]);
  expect(mainDirectionCounts(node, input).needs_you).toBe(1 + anonymous);
  for (const [partOf, phase] of [[garden.id, "needs_you"], [taskID("middle"), "future"]] as const) {
    const sibling = taskSummaryToTodo({ ...garden, id: taskID("unresolved"), part_of: partOf,
      phase: phase as TaskDetailRow["phase"], quiet: true, ask_pending: true });
    const uncertain = mainProjection(parent, middle, gate, sibling);
    expect(uncertain.waiting.map((row) => row.key)).toEqual(["task:grandchild"]);
    expect(mainDirectionCounts(node, uncertain).needs_you).toBe(2 + anonymous);
  }
});

it("keeps the named parent's own Agent question separate from its child's delivery", () => {
  const working = { ...agent, session_id: "lead", state: "working" };
  const input = mainWithAsks([parent, delivery("main")], [question]);
  expect(input.waiting.map((row) => row.key)).toEqual(["task:delivery-main"]);
  expect(input.count).toBe(2);
  expect(mainDirectionCounts(withAgent(agent), input).needs_you).toBe(2);
  expect(mainDirectionCounts(withAgent({ ...working, children: [agent] }), input).needs_you).toBe(2);
  expect(mainDirectionCounts(withAgent({ ...agent, state: "working" }), input).needs_you).toBe(2);
  const beforeCards = mainProjection(parent, delivery("main"));
  expect(mainDirectionCounts(withAgent(agent), beforeCards).needs_you).toBe(2);
  expect(mainDirectionCounts(withAgent(working), beforeCards).needs_you).toBe(1);
  const linked = mainWithAsks([parent, delivery("main")], [approval], {
    ...agent, assistant: true, state: "needs_you", status: "blocked", cwd: "/work", todo: { id: parent.id, title: parent.title },
  });
  expect(linked.waiting.map((row) => row.key)).toEqual(["agent:studio/garden-worker", "task:delivery-main"]);
  expect(mainDirectionCounts(namedParent(1), linked).needs_you).toBe(2);
});

it("keeps an independent owner decision separate from an approval already named by its parent", () => {
  const independent = detail({ id: taskID("todo_od_choice"), part_of: garden.id, quiet: false,
    supervision: { supervisor: "main", state: "needs_user" }, ask: { outcome: "decide", verdict: "Choose a date", asked_at: at } });
  const input = mainProjection(parent, delivery("main"), independent);
  expect(input.waiting.map((item) => item.key).sort()).toEqual(["task:delivery-main", "task:todo_od_choice"]);
  expect(mainDirectionCounts(namedParent(1), input).needs_you).toBe(2);
});

const ownKinds = ["question", "tool", "decision", "future" as NonNullable<Todo["needs"]>["kind"]] as const;
it.each(ownKinds)("keeps Main's Core %s with an active binding but no loaded session or card", (kind) => {
  const own = detail({ quiet: false, needs: { kind },
    agents: [{ machine_id: "studio", session_id: "garden-worker", linked_at: at }] });
  expect(mainDirectionCounts(namedParent(1), mainProjection(own, briefing)).needs_you).toBe(1);
});

it("partitions main tray and badge disjointly and returns their total", () => {
  const node = { ...secretary, counts: { ...secretary.counts, needs_you: 0 }, tasks: [] };
  const input = {
    waiting: [{ kind: "plan" as const, key: "plan:seeds", plan: { id: "seeds", conversation: "main", state: "open" as const, tasks: [] } }],
    ownAsks: [],
    count: 1,
  };
  const scope = mainScopeCounts(node, input);
  expect(scope).toMatchObject({ tray: 1, badge: 0, total: 1 });
  expect(scope.counts.needs_you).toBe(1);
  expect(scope.total).toBe(scope.tray + scope.badge);
  expect(mainDirectionCounts(node, input).needs_you).toBe(1);
});

it("partitions the legacy scalar-only main counts without double counting", () => {
  const input = { waiting: [], ownAsks: [], count: 3 };
  const scope = mainScopeCounts(secretary, input);
  expect(scope).toMatchObject({ tray: 1, badge: 2, total: 3 });
  expect(scope.counts.needs_you).toBe(3);
  expect(scope.total).toBe(scope.tray + scope.badge);
  expect(mainDirectionCounts(secretary, input).needs_you).toBe(3);
});

it("keeps requests whose home has no sidebar row in Main and excludes visible other-scope homes", () => {
  const todo: Todo = {
    id: "hidden-task", title: "Hidden", origin: "background", created_at: "", updated_at: "",
    ask: { outcome: "decide", verdict: "Choose", asked_at: "" },
    view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
  };
  const input = {
    waiting: [{ kind: "task" as const, key: "task:hidden-task", todo, status: "needs_you" as const, asks: [], countsOpen: true }],
    ownAsks: [],
    count: 1,
    requestTodos: new Map([[todo.id, todo]]),
  };
  const node = { ...secretary, counts: { ...secretary.counts, needs_you: 0 }, tasks: [] };
  const hidden = mainScopeCounts(node, input, []);
  expect(hidden).toMatchObject({ tray: 1, badge: 0, total: 1 });
  expect(hidden.counts.needs_you).toBe(1);
  const home = { ...secretary, id: "background", secretary: undefined, tasks: [] };
  const visible = mainScopeCounts(node, input, [home]);
  expect(visible).toMatchObject({ tray: 0, badge: 0, total: 0 });
  expect(visible.counts.needs_you).toBe(0);
});

it("subtracts a top-level unlisted tray request from the named tree's anonymous remainder", () => {
  const node: Direction = {
    id: "main", name: "", secretary: true, running: false,
    counts: { working: 0, needs_you: 2, stuck: 0, review: 0 },
    tasks: [{ id: "named", title: "Named task", state: "needs_you" }],
  };
  const anon: Todo = {
    id: "anon", title: "Anonymous request", origin: "main", created_at: "", updated_at: "",
    ask: { outcome: "decide", verdict: "Choose", asked_at: "" },
    view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
  };
  const input = {
    waiting: [{ kind: "task" as const, key: "task:anon", todo: anon, status: "needs_you" as const, asks: [], countsOpen: true }],
    ownAsks: [], count: 1, requestTodos: new Map([[anon.id, anon]]),
  };
  const scope = mainScopeCounts(node, input);
  expect(scope).toMatchObject({ tray: 1, badge: 1, total: 2 });
  expect(scope.counts.needs_you).toBe(2);
  expect(scope.total).toBe(scope.tray + scope.badge);
  expect(mainDirectionCounts(node, input).needs_you).toBe(2);
});

it("keeps a carried child approval separate from an anonymous tree slot", () => {
  const input = mainProjection(parent, delivery("main"));
  expect(input.waiting.map((item) => item.key)).toEqual(["task:delivery-main"]);
  const node = namedParent(2);
  const scope = mainScopeCounts(node, input);
  expect(scope).toMatchObject({ tray: 1, badge: 1, total: 2 });
  expect(scope.counts.needs_you).toBe(2);
  expect(mainDirectionCounts(node, input).needs_you).toBe(2);
});

it("does not subtract an open plan from the named tree's anonymous task slot", () => {
  const node: Direction = {
    id: "main", name: "", secretary: true, running: false,
    counts: { working: 0, needs_you: 2, stuck: 0, review: 0 },
    tasks: [{ id: "named", title: "Named task", state: "needs_you" }],
  };
  const input = {
    waiting: [{ kind: "plan" as const, key: "plan:seeds", plan: { id: "seeds", conversation: "main", state: "open" as const, tasks: [] } }],
    ownAsks: [], count: 1,
  };
  const scope = mainScopeCounts(node, input);
  expect(scope).toMatchObject({ tray: 1, badge: 2, total: 3 });
  expect(scope.counts.needs_you).toBe(3);
  expect(scope.total).toBe(scope.tray + scope.badge);
  expect(mainDirectionCounts(node, input).needs_you).toBe(3);
});

it("keeps an open main plan out of the anonymous tree subtraction without named tasks", () => {
  const node: Direction = {
    id: "main", name: "", secretary: true, running: false,
    counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
    tasks: [],
  };
  const input = {
    waiting: [{ kind: "plan" as const, key: "plan:seeds", plan: { id: "seeds", conversation: "main", state: "open" as const, tasks: [] } }],
    ownAsks: [], count: 1, requestTodos: new Map<string, Todo>(),
  };
  const scope = mainScopeCounts(node, input);
  expect(scope).toMatchObject({ tray: 1, badge: 1, total: 2 });
  expect(scope.counts.needs_you).toBe(2);
  expect(scope.total).toBe(scope.tray + scope.badge);
  expect(mainDirectionCounts(node, input).needs_you).toBe(2);
});

it("keeps a main plan and message draft out of the anonymous tree subtraction", () => {
  const node: Direction = {
    id: "main", name: "", secretary: true, running: false,
    counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
    tasks: [],
  };
  const input = {
    waiting: [
      { kind: "plan" as const, key: "plan:seeds", plan: { id: "seeds", conversation: "main", state: "open" as const, tasks: [] } },
      { kind: "message" as const, key: "message:m1", item: { id: "m1", conversation: "main", at: "2026-12-09T10:00:00Z", kind: "message" as const } },
    ],
    ownAsks: [], count: 2, requestTodos: new Map<string, Todo>(),
  };
  const scope = mainScopeCounts(node, input);
  expect(scope).toMatchObject({ tray: 2, badge: 1, total: 3 });
  expect(scope.counts.needs_you).toBe(3);
  expect(scope.total).toBe(scope.tray + scope.badge);
});

it("does not subtract a listed non-needs-you row from the anonymous tree remainder", () => {
  const reviewing: Todo = {
    id: "reviewing", title: "Reviewing", origin: "main", created_at: "", updated_at: "",
    done_at: "2026-12-09T10:00:00Z", view: { phase: "done", section: "done", reason: "completed", rank: 0 },
  };
  const node: Direction = {
    id: "main", name: "", secretary: true, running: false,
    counts: { working: 0, needs_you: 2, stuck: 0, review: 1 },
    tasks: [{ id: reviewing.id, title: reviewing.title, state: "review" }],
  };
  const scope = mainScopeCounts(node, { waiting: [], ownAsks: [], count: 0, requestTodos: new Map([[reviewing.id, reviewing]]) });
  expect(scope).toMatchObject({ tray: 0, badge: 2, total: 2 });
  expect(scope.counts.needs_you).toBe(2);
});

it("drops a cancelled unsupervised failed start from named and anonymous stale tree counts", () => {
  const base: Todo = {
    id: "failed-cancelled", title: "Failed start", origin: "main", created_at: "", updated_at: "",
    done_at: "2026-12-09T10:00:00Z", cancelled_at: "2026-12-09T10:01:00Z", start_error: "The computer is offline",
    view: { phase: "needs_you", section: "needs_you", reason: "failed_start", rank: 0 },
  };
  const variants: Todo[] = [
    base,
    { ...base, cancelled_at: undefined, done_by: "cancelled" },
    { ...base, cancelled_at: undefined, view: { phase: "done", section: "done", reason: "canceled", rank: 0 } },
  ];
  for (const failed of variants) {
    const requestTodos = new Map([[failed.id, failed]]);
    const named: Direction = {
      id: "main", name: "", secretary: true, running: false,
      counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
      tasks: [{ id: failed.id, title: failed.title, state: "needs_you" }],
    };
    const anonymous: Direction = { ...named, tasks: [] };
    for (const node of [named, anonymous]) {
      const scope = mainScopeCounts(node, { waiting: [], ownAsks: [], count: 0, requestTodos });
      expect(scope).toMatchObject({ tray: 0, badge: 0, total: 0 });
      expect(scope.counts.needs_you).toBe(0);
    }
  }
  const open: Todo = { ...base, cancelled_at: undefined };
  const named: Direction = {
    id: "main", name: "", secretary: true, running: false,
    counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
    tasks: [{ id: open.id, title: open.title, state: "needs_you" }],
  };
  const live = mainScopeCounts(named, { waiting: [], ownAsks: [], count: 0, requestTodos: new Map([[open.id, open]]) });
  expect(live).toMatchObject({ tray: 0, badge: 1, total: 1 });
});

it("keeps a listed working row's task out of the anonymous tree subtraction", () => {
  const t1: Todo = { id: "t1", title: "Working task", origin: "main", created_at: "", updated_at: "" };
  const node: Direction = {
    id: "main", name: "", secretary: true, running: true,
    counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
    tasks: [{ id: t1.id, title: t1.title, state: "working" }],
  };
  const scope = mainScopeCounts(node, {
    waiting: [{ kind: "task", key: "task:t1", todo: t1, status: "working", asks: [], countsOpen: true }],
    ownAsks: [], count: 1, requestTodos: new Map([[t1.id, t1]]),
  });
  expect(scope).toMatchObject({ tray: 1, badge: 1, total: 2 });
  expect(scope.counts.needs_you).toBe(2);
  expect(scope.total).toBe(scope.tray + scope.badge);
});

it("keeps a listed working row's bound agent out of the anonymous tree subtraction", () => {
  const t1: Todo = { id: "t1", title: "Working task", origin: "main", created_at: "", updated_at: "" };
  const session: Session = {
    machine_id: "studio", session_id: "t1-worker", title: "Worker", status: "working", state: "working", cwd: "/",
    todo: { id: t1.id, title: t1.title },
  };
  const node: Direction = {
    id: "main", name: "", secretary: true, running: true,
    counts: { working: 1, needs_you: 1, stuck: 0, review: 0 },
    tasks: [{ id: t1.id, title: t1.title, state: "working" }],
  };
  const scope = mainScopeCounts(node, {
    waiting: [{ kind: "agent", key: "agent:studio/t1-worker", session, asks: [] }],
    ownAsks: [], count: 1, requestTodos: new Map([[t1.id, t1]]),
  });
  expect(scope).toMatchObject({ tray: 1, badge: 1, total: 2 });
  expect(scope.counts.needs_you).toBe(2);
  expect(scope.total).toBe(scope.tray + scope.badge);
});

it.each(["cancelled", "done"] as const)("drops a Core v2 %s unsupervised failed start from named and anonymous stale tree counts", (phase) => {
  const failed: Todo = {
    id: `failed-${phase}`, title: "Failed start", origin: "main", created_at: "", updated_at: "",
    phase, start_error: "The computer is offline", failed_start_superseded: false,
  };
  const requestTodos = new Map([[failed.id, failed]]);
  const named: Direction = {
    id: "main", name: "", secretary: true, running: false,
    counts: { working: 0, needs_you: 1, stuck: 0, review: 0 },
    tasks: [{ id: failed.id, title: failed.title, state: "needs_you" }],
  };
  const anonymous: Direction = { ...named, tasks: [] };
  for (const node of [named, anonymous]) {
    const scope = mainScopeCounts(node, { waiting: [], ownAsks: [], count: 0, requestTodos });
    expect(scope).toMatchObject({ tray: 0, badge: 0, total: 0 });
    expect(scope.counts.needs_you).toBe(0);
  }
  const open: Todo = { ...failed, phase: "needs_you" };
  const liveTodos = new Map([[open.id, open]]);
  for (const node of [named, anonymous]) {
    const live = mainScopeCounts(node, { waiting: [], ownAsks: [], count: 0, requestTodos: liveTodos });
    expect(live).toMatchObject({ tray: 0, badge: 1, total: 1 });
  }
});
