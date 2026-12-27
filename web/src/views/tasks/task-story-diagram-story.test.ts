import { describe, expect, it } from "vitest";
import type { TodoJourney } from "../../lib/task-story-journey";
import type { Todo } from "../../lib/todos";
import { deriveTaskStoryDiagram } from "./task-story-diagram";
import { taskStoryDiagramStory } from "./task-story-diagram-story";

const AT = "2026-12-24T10:00:00Z";
const URL = "https://example.com/pull/42";

describe("Task Story diagram server adapter", () => {
  it("uses only server-shaped record relations, including direct non-adjacent evidence", () => {
    const todo: Todo = {
      id: "task-1", title: "Verify the release", created_at: AT, updated_at: AT, done_at: null,
      agents: [{ machine_id: "box", session_id: "worker", linked_at: AT, title: "Release worker" }],
    };
    const journey: TodoJourney = {
      todo_id: todo.id, title: todo.title, count: 3, history_limits: [],
      next_action: { action: "verify_work", reason: "accepted_user_check", age_seconds: 0 },
      events: [
        { id: "created", at: AT, category: "lifecycle", code: "created", params: {} },
        { id: "decision-event", at: AT, category: "supervision", code: "decision_recorded", params: { question: "Use the checked candidate?", choice: "Yes" } },
        { id: "merged-event", at: AT, category: "pr", code: "pr_merged", params: { pr_title: "Release #42" }, url: URL },
      ],
      story: {
        task: { id: todo.id, title: todo.title, title_known: true, evidence: [{ kind: "task_record", ref: `todo:${todo.id}` }] },
        goal: { known: true, text: "Verify before publishing", evidence: [{ kind: "brief_record", ref: "brief:1" }] },
        origin: { known: true, request: { text: "Check the candidate" }, evidence: [] },
        current: { status: "working", delivery_state: "merged", evidence: [{ kind: "task_record", ref: `todo:${todo.id}` }] },
        next_action: { action: "verify_work", reason: "accepted_user_check", age_seconds: 0, evidence: [] },
        criteria_known: true,
        criteria: [{ criterion: "Publish the verified release", state: "pending", verification: "unknown", evidence: [{ kind: "criterion_record", ref: "criterion:publish" }] }],
        blockers_known: true, blockers: [], pending_decision_known: true, pending_decision: null,
        prior_decisions_known: true,
        prior_decisions: [{ id: "decision-1", question: "Use the checked candidate?", choice: "Yes", source: "manual", in_effect: true, verification: "recorded", evidence: [{ kind: "decision_record", ref: "decision:decision-1" }] }],
        relations: [
          { from: `todo:${todo.id}`, to: "decision:decision-1", relation: "decision", evidence: [] },
          { from: `todo:${todo.id}`, to: `pr:${URL}`, relation: "pr", evidence: [] },
          { from: `todo:${todo.id}`, to: "session:box/worker", relation: "run", evidence: [] },
          { from: `todo:${todo.id}`, to: "criterion:publish", relation: "criterion", evidence: [] },
        ],
        as_of: AT, source_revision: "server-revision", history_limits: [],
      },
    };
    const adapted = taskStoryDiagramStory(todo, journey);
    expect(adapted.key_decision?.id).toBe("decision:decision-1");
    expect(adapted.completed_work?.[0].id).toBe(`pr:${URL}`);
    const model = deriveTaskStoryDiagram(adapted);
    if (model.kind !== "diagram") throw new Error(`expected diagram, got ${model.kind}`);
    expect(model.nodes).toHaveLength(5);
    expect(model.edges).toContainEqual({ from: "request", to: "current", kind: "recorded" });
    expect(model.edges).toContainEqual({ from: "request", to: "outcome", kind: "recorded" });
    const direct = model.layout.edges.find((edge) => edge.from === "request" && edge.to === "outcome");
    const adjacent = model.layout.edges.find((edge) => edge.from === "key-decision" && edge.to === "completed-work");
    expect(direct?.path).toContain(" C ");
    expect(direct?.path).not.toBe(adjacent?.path);
    expect(model.layout.height).toBeGreaterThan(200);
  });

  it("does not turn a dismissed round into active work or hide a newer decision", () => {
    const ask = { outcome: "decide" as const, verdict: "Publish?", asked_at: AT };
    const todo: Todo = {
      id: "task", title: "Publish", created_at: AT, updated_at: AT, done_at: null, ask,
      decision_review: { review_at: AT, dismissal_id: "receipt" },
      agents: [{ machine_id: "box", session_id: "worker", linked_at: AT }],
    };
    const next_action = { action: "answer_decision", reason: "owner_decision_pending", age_seconds: 0 };
    const read = (asked_at: string) => taskStoryDiagramStory(todo, {
      todo_id: todo.id, title: todo.title, count: 0, history_limits: [], next_action, events: [],
      story: {
        task: { id: todo.id, title_known: true, evidence: [] }, next_action,
        current: { status: "open", delivery_state: "unknown", evidence: [] },
        criteria_known: true, criteria: [], blockers_known: true, blockers: [],
        pending_decision_known: true, pending_decision: { ask_id: "ask", asked_at, ask: { ...ask, asked_at }, evidence: [] },
        prior_decisions_known: true, prior_decisions: [], as_of: AT, source_revision: "version", history_limits: [],
      },
    });
    const dismissed = read(AT);
    expect(dismissed.pending_decision).toBeUndefined();
    expect(dismissed.current).toBeUndefined();
    expect(read("2026-12-24T11:00:00Z").pending_decision?.label).toBe("Publish?");
  });
});
