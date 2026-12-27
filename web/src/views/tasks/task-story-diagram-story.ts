// Read-only adapter from the shared Journey/Story records to the diagram's fixed semantic slots.
// It adds no lifecycle or verification inference; missing records simply omit a slot or select text mode.
import { taskStoryEventText } from "../../lib/task-story";
import type { TodoJourney, TodoJourneyEvent, TodoStoryEvidence } from "../../lib/task-story-journey";
import { decisionDismissed } from "../../lib/supervision";
import { activeDecisionLater, type Todo } from "../../lib/todos";
import type { TaskStoryDiagramState, TaskStoryDiagramStep, TaskStoryDiagramStory } from "./task-story-diagram";

const COMPLETED = new Set(["pr_merged", "review_accepted", "blocker_resolved", "completed"]);
const ids = (...groups: (readonly string[] | undefined)[]): string[] => [...new Set(groups.flatMap((group) => group ?? []).filter(Boolean))];
const evidenceIds = (evidence: readonly TodoStoryEvidence[] | undefined): string[] => evidence?.map((item) => item.ref).filter(Boolean) ?? [];
const eventIds = (events: readonly TodoJourneyEvent[]): string[] => events.map((event) => event.id);

function eventStep(event: TodoJourneyEvent, state: TaskStoryDiagramState = "done"): TaskStoryDiagramStep {
  const record = event.code === "pr_merged" && event.url ? `pr:${event.url}` : event.id;
  return { id: record, label: taskStoryEventText(event), state, evidence_ids: ids([record, event.id]) };
}

/** One immutable snapshot; the served Story owns canonical revision/as-of and all known/unknown semantics. */
export function taskStoryDiagramStory(todo: Todo, journey?: TodoJourney | null): TaskStoryDiagramStory {
  const served = journey?.story;
  const events = journey?.events ?? [];
  const taskId = served?.task.id || todo.id;
  const requestRecord = served?.task.evidence.find((item) => item.kind === "task_record")?.ref || `todo:${taskId}`;
  const created = events.filter((event) => event.code === "created");
  const requestText = served?.origin?.request?.text?.trim() || served?.goal?.text?.trim() ||
    (served?.task.title_known === false ? "" : served?.task.title?.trim() || todo.title.trim());
  const request = requestText ? {
    id: requestRecord, label: requestText, state: "done" as const,
    evidence_ids: ids(evidenceIds(served?.task.evidence), evidenceIds(served?.goal?.evidence), eventIds(created)),
  } : undefined;

  const prior = served?.prior_decisions ?? [];
  const decision = [...prior].reverse().find((item) => item.in_effect) ?? prior[prior.length - 1];
  const decisionEvent = decision && events.filter((event) => event.code === "decision_recorded" &&
    (!decision.question || event.params.question === decision.question));
  const keyDecision = decision ? {
    id: evidenceIds(decision.evidence)[0] || decision.id, label: [decision.question, decision.choice].filter(Boolean).join(" → "), state: "done" as const,
    evidence_ids: ids(evidenceIds(decision.evidence), eventIds(decisionEvent ?? [])),
    reported: decision.verification === "reported",
  } : undefined;

  const completedWork = events.filter((event) => COMPLETED.has(event.code)).map((event) => eventStep(event));
  // The ledger may retain an unanswered ask after the owner dismissed or deferred
  // that round. Match the visible card's receipt without hiding a newer question.
  const round = served?.pending_decision;
  const hidden = round && round.asked_at === todo.ask?.asked_at &&
    ((round.ask.outcome === "decide" && decisionDismissed(todo)) || activeDecisionLater(todo));
  const pending = hidden ? undefined : round;
  const pendingEvent = pending && events.filter((event) => event.code === "needs_user" && event.at === pending.asked_at);
  const pendingDecision = pending ? {
    id: pending.ask_id, label: pending.ask.headline || pending.ask.question || pending.ask.verdict,
    state: "needs_you" as const,
    evidence_ids: ids(evidenceIds(pending.evidence), eventIds(pendingEvent ?? [])),
  } : undefined;

  const blockers = (served?.blockers ?? []).filter((item) => !["resolved", "cancelled", "done"].includes(item.state)).map((blocker) => {
    const related = events.filter((event) => event.code === "blocker_added" &&
      (event.params.target_ref === blocker.target_ref || event.ref === blocker.id));
    return {
      id: blocker.id, label: blocker.target_ref || blocker.kind, state: "current" as const,
      evidence_ids: ids(evidenceIds(blocker.evidence), eventIds(related)),
    };
  });

  const activeAgents = (todo.agents ?? []).filter((agent) => !agent.released_at && !agent.dismissed_at);
  const current = !todo.done_at && !round ? activeAgents.map((agent) => {
    const ref = `session:${agent.machine_id}/${agent.session_id}`;
    const related = events.filter((event) => event.code === "run_started" &&
      event.params.machine_id === agent.machine_id && event.params.session_id === agent.session_id);
    return {
      id: ref, label: agent.title?.trim() || agent.agent?.trim() || ref, state: "current" as const,
      evidence_ids: ids([ref], eventIds(related)),
    };
  }) : undefined;

  const criteria = served?.criteria ?? [];
  const outcomeCriterion = todo.done_at
    ? [...criteria].reverse().find((criterion) => criterion.state === "met")
    : criteria.find((criterion) => !["met", "dropped"].includes(criterion.state));
  const completed = events.filter((event) => event.code === "completed");
  const outcomeEvent = todo.done_at ? completed[completed.length - 1] : undefined;
  const outcome = outcomeCriterion ? {
    id: evidenceIds(outcomeCriterion.evidence)[0] || `criterion:${outcomeCriterion.criterion}`,
    label: outcomeCriterion.criterion,
    state: outcomeCriterion.state === "met" ? "done" as const : "not_started" as const,
    evidence_ids: evidenceIds(outcomeCriterion.evidence),
    reported: outcomeCriterion.verification === "reported",
  } : outcomeEvent ? eventStep(outcomeEvent) : undefined;

  return {
    task_id: taskId,
    as_of: served?.as_of || todo.updated_at,
    source_revision: served?.source_revision || "",
    request,
    key_decision: keyDecision,
    completed_work: completedWork,
    current,
    blockers,
    pending_decision: pendingDecision,
    outcome,
    relations: (served?.relations ?? []).map((relation) => ({ from: relation.from, to: relation.to, kind: "recorded" })),
  };
}
