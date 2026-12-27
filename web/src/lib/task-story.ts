// Read-only presentation projection for the current-work rows and single-task Story sections.
// Task category, phase and next-action ownership stay with the server and taskGlance. This module
// only selects existing claims and their evidence; it has no lifecycle, scheduler or write path.
import { t } from "../i18n";
import { briefCriteria, resultOf } from "./brief";
import type { TodoJourney, TodoJourneyEvent, TodoServedStory, TodoStoryBlocker, TodoStoryChange, TodoStoryCriterion, TodoStoryEvidence, TodoStoryVerification } from "./task-story-journey";
import type { TaskGlance } from "./task-glance";
import { waitSummary } from "./state-label-more";
import { checklist } from "./supervision-more";
import { reviewState, type ChecklistEntry, type CheckMark } from "./supervision";
import { taskWait } from "./task-wait-info";
import { safeWebURL } from "./format";
import { openAsk, PR_STATUS_FRESH_MS, type PRFacts, type Todo, type TodoAsk } from "./todos";

export type StoryConfidence = "verified" | "reported" | "unknown";

export interface StoryClaim {
  id: string;
  text: string;
  confidence: StoryConfidence;
  verification?: TodoStoryVerification;
  at?: string;
  url?: string;
  /** Recorded prose evidence when there is no URL. */
  evidence?: string;
}

export type StoryCriterionEntry = Omit<ChecklistEntry, "mark"> & { mark: CheckMark | "dropped" };

export interface StoryCriterion {
  entry: StoryCriterionEntry;
  confidence: StoryConfidence;
}

export interface StoryDecision {
  ask: TodoAsk;
  text: string;
  impact?: string;
  recommendation?: string;
}

export interface TaskStory {
  asOf?: string;
  sourceRevision?: string;
  criteriaKnown?: boolean;
  decisionKnown?: boolean;
  priorDecisionsKnown?: boolean;
  blockersKnown?: boolean;
  blockers?: TodoStoryBlocker[];
  current?: { text: string; detail?: string; confidence: StoryConfidence; evidenceRef?: string };
  decision?: StoryDecision;
  claimedResult?: StoryClaim;
  whatToCheck?: string;
  latestChange?: StoryClaim;
  latestRecorded?: StoryClaim;
  latestReported?: StoryClaim;
  resume?: { text: string; reason?: string; url?: string };
  criteria: StoryCriterion[];
  workers: number;
  origin?: TodoJourneyEvent;
  priorDecisions: TodoJourneyEvent[];
  history: TodoJourneyEvent[];
  historyLimits: string[];
  nextAction?: TodoJourney["next_action"];
}

export interface TaskStoryInput {
  todo: Todo;
  glance?: TaskGlance;
  journey?: TodoJourney | null;
  now: number;
  /** Explicit enclosing-projection override. A served Journey Story's as_of takes precedence. */
  asOf?: string;
  merges?: readonly PRFacts[];
}

function instant(value: string | null | undefined): number {
  const parsed = Date.parse(value ?? "");
  return Number.isFinite(parsed) ? parsed : Number.NEGATIVE_INFINITY;
}

export function storyEvidenceURL(value: string | undefined): string | undefined {
  return safeWebURL(value);
}

function evidenceTextURL(value: string | undefined): string | undefined {
  for (const match of value?.match(/https?:\/\/[^\s<>"')]+/g) ?? []) {
    // Sentence punctuation is prose, not part of the evidence target. Re-test the trimmed candidate.
    const safe = storyEvidenceURL(match.replace(/[.,;:!；：》」』。，！？]+$/g, ""));
    if (safe) return safe;
  }
  return undefined;
}

function confidenceOf(by: string | undefined): StoryConfidence {
  const source = by?.trim() ?? "";
  if (source === "judge" || source === "owner" || source === "user" || source.startsWith("supervisor:")) return "verified";
  return source ? "reported" : "unknown";
}

type StoryArtifact = NonNullable<ChecklistEntry["artifacts"]>[number];

function freshObservation(at: string | undefined, now: number): boolean {
  const observed = Date.parse(at ?? "");
  const age = now - observed;
  return Number.isFinite(observed) && age >= 0 && age <= PR_STATUS_FRESH_MS;
}

function contradictoryArtifacts(entry: StoryCriterionEntry): boolean {
  return entry.mark === "stale" || (entry.artifacts ?? []).some((artifact) =>
    artifact.stale === true || artifact.observed_state === "not_in");
}

/** Only a complete set of pinned, fresh, included deployment observations supports artifact-based promotion.
 *  A merged PR is evidence of a merge, never proof that an arbitrary agent claim or deployment is verified. */
function supportingDeployArtifacts(entry: StoryCriterionEntry, now: number): StoryArtifact[] {
  const artifacts = entry.artifacts ?? [];
  const deploys = artifacts.filter((artifact) => artifact.kind === "deploy");
  if (deploys.length === 0 || contradictoryArtifacts(entry)) return [];
  if (deploys.some((artifact) =>
    artifact.observed_state !== "included" || !artifact.head_oid?.trim() || !freshObservation(artifact.observed_at, now))) return [];
  return deploys;
}

export function taskStoryCriterionConfidence(entry: ChecklistEntry): StoryConfidence {
  if (entry.verification) return servedConfidence(entry.verification);
  if (entry.mark === "open" || entry.mark === "unchecked") return "unknown";
  const confidence = confidenceOf(entry.by);
  return confidence === "verified" && contradictoryArtifacts(entry) ? "unknown" : confidence;
}

function storyCriteria(todo: Todo): StoryCriterion[] {
  const ledger = checklist(todo.supervision);
  if (ledger.length > 0) {
    return ledger.map((entry) => ({
      entry,
      confidence: taskStoryCriterionConfidence(entry),
    }));
  }
  const result = resultOf(todo);
  if (result) {
    return result.criteria.map((criterion) => ({
      entry: {
        criterion: criterion.criterion,
        mark: criterion.state === "met" ? "met" : criterion.state === "not_met" ? "missing" : criterion.state === "dropped" ? "dropped" : "unchecked",
        evidence: criterion.evidence,
        at: criterion.changed_at,
        by: result.by,
      },
      confidence: confidenceOf(result.by),
    }));
  }
  return briefCriteria(todo.brief ?? {}).filter((criterion) => criterion.trim()).map((criterion) => ({
    entry: { criterion, mark: "open" },
    confidence: "unknown" as const,
  }));
}

function mergedChange(id: string, title: string | undefined, at: string | undefined, url: string | undefined, todo: Todo): StoryClaim {
  const suffix = todo.delivery?.state === "merged"
    ? t("task-story.merged_not_deployed")
    : todo.delivery?.state === "live"
      ? ""
      : t("task-story.merged_deployment_unknown");
  return {
    id,
    text: [t("task-story.pr_merged", { title: title?.trim() || t("task-story.pr_fallback") }), suffix].filter(Boolean).join(" · "),
    confidence: "verified",
    at,
    url: storyEvidenceURL(url),
  };
}

function summaryClaim(todo: Todo): StoryClaim | undefined {
  const progress = todo.story_progress;
  if (!progress || !progress.criterion.trim() || instant(progress.at) <= instant(todo.reopened_at)) return;
  const { criterion, verification, at } = progress;
  if (verification !== "verified" && verification !== "reported") return;
  return {
    id: `criterion:${at}:${criterion}`,
    text: verification === "verified" ? t("task-story.criterion_verified", { criterion }) : criterion,
    confidence: verification, verification, at,
  };
}

function criterionChanges(criteria: StoryCriterion[], now: number, reopenedAt?: string | null): StoryClaim[] {
  const candidates: StoryClaim[] = [];
  for (const [index, criterion] of criteria.entries()) {
    const { entry } = criterion;
    if (entry.mark !== "met") continue;
    if (reopenedAt && instant(entry.at) <= instant(reopenedAt)) continue;
    const deployArtifacts = supportingDeployArtifacts(entry, now);
    const artifact = deployArtifacts.find((item) => storyEvidenceURL(item.url)) ?? entry.artifacts?.find((item) => storyEvidenceURL(item.url));
    if (criterion.confidence === "verified") candidates.push({
      id: `criterion:${index}:${entry.criterion}`,
      text: t("task-story.criterion_verified", { criterion: entry.criterion }),
      confidence: "verified",
      at: entry.at ?? artifact?.observed_at,
      url: storyEvidenceURL(artifact?.url) ?? evidenceTextURL(entry.evidence),
      evidence: entry.evidence,
    });
    for (const artifact of deployArtifacts) {
      candidates.push({
        id: `deploy:${index}:${artifact.url ?? artifact.build ?? entry.criterion}`,
        text: artifact.label?.trim() ? t("task-story.deploy_verified", { label: artifact.label.trim() }) : t("task-story.deploy_verified_short"),
        confidence: "verified",
        at: artifact.observed_at,
        url: storyEvidenceURL(artifact.url),
      });
    }
  }
  return candidates;
}

function newestVerified(candidates: StoryClaim[]): StoryClaim | undefined {
  return candidates.sort((a, b) => instant(b.at) - instant(a.at) || Number(b.id.startsWith("deploy:")) - Number(a.id.startsWith("deploy:")))[0];
}

function latestChange(todo: Todo, criteria: StoryCriterion[], journey: TodoJourney | null | undefined, now: number): StoryClaim | undefined {
  const candidates: StoryClaim[] = [];
  const progress = summaryClaim(todo);
  if (progress?.confidence === "verified") candidates.push(progress);
  const prs = [todo.pr_status, ...(todo.other_prs ?? [])].filter((pr): pr is PRFacts => pr !== undefined);
  for (const pr of prs) {
    if (pr.state === "merged") candidates.push(mergedChange(`pr:${pr.url}`, pr.title, pr.checked_at, pr.url, todo));
  }
  candidates.push(...criterionChanges(criteria, now, todo.reopened_at));
  for (const [index, review] of (todo.supervision?.reviews ?? []).entries()) {
    if (review.verdict !== "accepted") continue;
    candidates.push({
      id: `review:${index}:${review.at}`,
      text: t("task-story.work_accepted"),
      confidence: "verified",
      at: review.at,
      url: storyEvidenceURL(review.link) ?? storyEvidenceURL(review.links?.[0]?.url),
      evidence: review.note,
    });
  }
  for (const event of journey?.events ?? []) {
    if (event.code === "pr_merged") {
      candidates.push(mergedChange(`journey:${event.id}`, event.params.pr_title, event.at, storyEvidenceURL(event.url) ?? storyEvidenceURL(event.deep_link), todo));
    } else if (event.code === "review_accepted") {
      candidates.push({
        id: `journey:${event.id}`,
        text: t("task-story.work_accepted"),
        confidence: "verified",
        at: event.at,
        url: storyEvidenceURL(event.url) ?? storyEvidenceURL(event.deep_link),
        evidence: event.params.note,
      });
    } else if (event.code === "blocker_resolved") {
      candidates.push({
        id: `journey:${event.id}`,
        text: t("task-story.blocker_resolved", { target: event.params.target_ref || event.params.waiting_on || t("task-story.blocker_fallback") }),
        confidence: "verified",
        at: event.at,
        url: storyEvidenceURL(event.url) ?? storyEvidenceURL(event.deep_link),
        evidence: event.params.reason,
      });
    }
  }
  return newestVerified(candidates);
}

function progressEvidence(detail: string | undefined, displayed: string): string | undefined {
  return detail?.trim() && detail.trim() !== displayed ? detail : undefined;
}

function claimedResult(todo: Todo): StoryClaim | undefined {
  const progress = todo.supervision?.progress;
  if (progress?.kind === "done" && (progress.line?.trim() || progress.text.trim())) {
    const text = progress.line?.trim() || progress.text.trim();
    return {
      id: `progress:${progress.at ?? todo.updated_at}`,
      text,
      confidence: "reported",
      at: progress.at,
      evidence: progressEvidence(progress.detail, text),
    };
  }
  const result = resultOf(todo);
  if (result) {
    const text = result.verdict?.trim() || result.also_done?.find((item) => item.trim())?.trim() ||
      (result.criteria.length > 0 ? t("task-story.claimed_criteria", { count: result.criteria.length }) : "");
    if (text) return {
      id: `brief-result:${result.at}`,
      text,
      confidence: confidenceOf(result.by),
      at: result.at,
      evidence: result.criteria.map((criterion) => criterion.evidence).find((item) => item?.trim()),
    };
  }
  const note = todo.supervision?.reviews?.at(-1)?.note?.trim();
  if (reviewState(todo) === "user_check" && note) return {
    id: `review-claim:${todo.supervision?.reviews?.at(-1)?.at ?? todo.updated_at}`,
    text: note,
    confidence: "unknown",
    at: todo.supervision?.reviews?.at(-1)?.at,
    evidence: note,
  };
  return undefined;
}

function latestReported(todo: Todo, claimed: StoryClaim | undefined, journey: TodoJourney | null | undefined): StoryClaim | undefined {
  const summary = summaryClaim(todo);
  if (summary?.confidence === "reported" && instant(summary.at) >= Math.max(instant(claimed?.at), instant(todo.supervision?.progress?.at))) return summary;
  if (claimed?.confidence === "reported") return claimed;
  const progress = todo.supervision?.progress;
  if (progress && (progress.line?.trim() || progress.text.trim())) {
    const text = progress.line?.trim() || progress.text.trim();
    return {
      id: `progress:${progress.at ?? todo.updated_at}`,
      text,
      confidence: "reported",
      at: progress.at,
      evidence: progressEvidence(progress.detail, text),
    };
  }
  const event = [...(journey?.events ?? [])].reverse().find((item) => item.code === "run_finished");
  return event ? {
    id: `journey:${event.id}`,
    text: t("task-story.run_finished_reported"),
    confidence: "reported",
    at: event.at,
    url: storyEvidenceURL(event.url) ?? storyEvidenceURL(event.deep_link),
    evidence: event.params.note,
  } : undefined;
}

/** The exact folded wait wording already used by TaskWaitInfo, selected through the Story projection. */
export function taskStoryResume(todo: Todo, now: number, merges: readonly PRFacts[] = []): TaskStory["resume"] {
  const info = taskWait(todo, now, merges);
  if (!info) return undefined;
  const text = todo.wait != null
    ? waitSummary(todo.wait, now)
    : info.kind === "legacy"
      ? (info.target ? waitSummary({ kind: "parked", waiting_on: info.target }, now) : info.reason?.trim() || t("task-wait.kind_legacy"))
      : waitSummary({
        kind: info.kind,
        waiting_on: info.target,
        reason: info.reason,
        wake_at: info.wakeAt !== undefined ? new Date(info.wakeAt).toISOString() : undefined,
        until: info.until !== undefined ? new Date(info.until).toISOString() : undefined,
      }, now);
  return {
    text,
    reason: info.reason,
    url: storyEvidenceURL(info.sources[0]),
  };
}

function servedConfidence(verification: TodoStoryVerification): StoryConfidence {
  if (verification === "reported") return "reported";
  if (verification === "verified" || verification === "observed") return "verified";
  return "unknown";
}

function servedEvidenceURL(evidence: readonly TodoStoryEvidence[] | undefined): string | undefined {
  for (const item of evidence ?? []) {
    const url = storyEvidenceURL(item.url) ?? storyEvidenceURL(item.deep_link);
    if (url) return url;
  }
  return undefined;
}

function servedCriterionMark(state: TodoStoryCriterion["state"]): StoryCriterionEntry["mark"] {
  return state === "met" ? "met" : state === "not_met" ? "missing" : state === "dropped" ? "dropped" : state === "unchecked" ? "unchecked" : "open";
}

function servedCriteria(story: TodoServedStory): StoryCriterion[] {
  return (Array.isArray(story.criteria) ? story.criteria : []).map((criterion) => ({
    entry: {
      criterion: criterion.criterion,
      mark: servedCriterionMark(criterion.state),
      evidence: criterion.evidence_text,
      by: criterion.by,
      at: criterion.at || criterion.changed_at || undefined,
      artifacts: criterion.artifacts,
    },
    confidence: servedConfidence(criterion.verification),
  }));
}

function servedChangeClaim(change: TodoStoryChange, deliveryState: string): StoryClaim {
  const event: TodoJourneyEvent = {
    id: change.event_id || `story:${change.code}:${change.at}`,
    at: change.at,
    category: "story",
    code: change.code,
    params: change.params ?? {},
  };
  let text = change.text?.trim() || taskStoryEventText(event);
  if (change.code === "pr_merged") {
    const delivery = deliveryState === "merged" ? t("task-story.merged_not_deployed") : deliveryState === "live" ? "" : t("task-story.merged_deployment_unknown");
    text = [text, delivery].filter(Boolean).join(" · ");
  }
  const detail = change.params?.note?.trim() || change.params?.reason?.trim() || undefined;
  const reported = change.code === "run_finished" || change.verification === "reported";
  return {
    id: event.id,
    text,
    confidence: reported ? "reported" : servedConfidence(change.verification),
    verification: change.verification,
    at: change.at,
    url: servedEvidenceURL(change.evidence),
    // taskStoryEventText already includes note/reason. Do not print the same wording again as evidence.
    evidence: change.text?.trim() && detail && detail !== text ? detail : undefined,
  };
}

function latestVerifiedJourneyChange(events: readonly TodoJourneyEvent[], deliveryState: string): StoryClaim | undefined {
  let selected: StoryClaim | undefined;
  for (const event of events) {
    const verification = event.code === "review_accepted" ? "verified" as const
      : event.code === "pr_observed" || event.code === "pr_merged" || event.code === "pr_conflict" ? "observed" as const
        : undefined;
    if (!verification) continue;
    const candidate = servedChangeClaim({
      event_id: event.id,
      code: event.code,
      at: event.at,
      params: event.params,
      verification,
      evidence: [{ kind: "journey_event", ref: event.id, url: event.url, deep_link: event.deep_link }],
    }, deliveryState);
    if (!selected || instant(candidate.at) > instant(selected.at) || instant(candidate.at) === instant(selected.at) && candidate.id >= selected.id) selected = candidate;
  }
  return selected;
}

function servedPriorDecisions(story: TodoServedStory): TodoJourneyEvent[] {
  return (Array.isArray(story.prior_decisions) ? story.prior_decisions : []).map((decision) => ({
    id: decision.id,
    at: decision.created_at ?? "",
    category: "supervision",
    code: "decision_recorded",
    params: { question: decision.question, choice: decision.choice, reason: decision.reason },
    ref: decision.id,
    url: servedEvidenceURL(decision.evidence),
  }));
}

function servedTaskStory(todo: Todo, glance: TaskGlance | undefined, journey: TodoJourney, story: TodoServedStory, now: number, asOf?: string, merges?: readonly PRFacts[]): TaskStory {
  const change = story.latest_change ? servedChangeClaim(story.latest_change, story.current.delivery_state) : undefined;
  const criteria = servedCriteria(story);
  const verified = change?.confidence === "verified" ? change : latestVerifiedJourneyChange(journey.events, story.current.delivery_state);
  const latestChange = verified ?? newestVerified(criterionChanges(criteria, now));
  const latestReported = change?.confidence === "reported" ? change : undefined;
  const latestRecorded = change?.verification === "recorded" && change.confidence !== "reported" ? change : undefined;
  const pending = story.pending_decision ?? undefined;
  const ask = pending ? {
    ...pending.ask,
    asked_at: pending.asked_at || pending.ask.asked_at,
    questions: pending.questions,
    visual_evidence: pending.visual_evidence,
  } as TodoAsk : undefined;
  const events = journey.events;
  return {
    asOf: story.as_of || asOf,
    sourceRevision: story.source_revision || undefined,
    current: glance ? {
      text: glance.status.text,
      detail: glance.status.detail,
      confidence: "verified",
      evidenceRef: story.current.evidence?.[0]?.ref || "story.current",
    } : undefined,
    decision: ask ? {
      ask,
      text: ask.headline?.trim() || ask.question?.trim() || ask.verdict.trim(),
      impact: ask.cost_of_waiting?.trim() || undefined,
      recommendation: ask.recommend?.trim() || undefined,
    } : undefined,
    decisionKnown: story.pending_decision_known,
    claimedResult: latestReported,
    whatToCheck: criteria.find((criterion) => criterion.entry.mark !== "met" && criterion.entry.mark !== "dropped")?.entry.criterion ??
      (criteria.length > 0 ? t("task-story.check_all", { count: criteria.filter((criterion) => criterion.entry.mark !== "dropped").length }) : undefined),
    latestChange,
    latestRecorded,
    latestReported,
    resume: taskStoryResume(todo, now, merges),
    criteria,
    criteriaKnown: story.criteria_known,
    workers: (todo.agents ?? []).filter((agent) => !agent.released_at && !agent.dismissed_at && !agent.start_error).length,
    origin: events.find((event) => event.code === "created"),
    priorDecisions: servedPriorDecisions(story),
    priorDecisionsKnown: story.prior_decisions_known,
    history: events.filter((event) => MATERIAL.has(event.code)),
    historyLimits: Array.isArray(story.history_limits) ? story.history_limits : journey.history_limits,
    nextAction: story.next_action,
    blockers: Array.isArray(story.blockers) ? story.blockers : [],
    blockersKnown: story.blockers_known,
  };
}

const MATERIAL = new Set([
  "reopened", "start_error", "cancelled", "completed", "blocker_added", "blocker_resolved", "blocker_cancelled",
  "recovery_checkpoint", "recovery_attempted", "review", "review_accepted", "review_rework", "parked", "needs_user",
  "pr_merged", "pr_conflict", "lifecycle_observed", "run_failed", "run_finished",
]);

export function taskStory({ todo, glance, journey, now, asOf, merges }: TaskStoryInput): TaskStory {
  if (journey?.story) return servedTaskStory(todo, glance, journey, journey.story, now, asOf, merges);
  const ask = openAsk(todo);
  const decision = ask?.outcome === "decide" || reviewState(todo) === "needs_user" ? ask : undefined;
  const criteria = storyCriteria(todo);
  const claimed = claimedResult(todo);
  const events = journey?.events ?? [];
  return {
    asOf,
    current: glance ? {
      text: glance.status.text,
      detail: glance.status.detail,
      confidence: todo.view || todo.phase ? "verified" : "unknown",
      evidenceRef: todo.view ? "todo.view" : todo.phase ? "task.phase" : undefined,
    } : undefined,
    decision: decision ? {
      ask: decision,
      text: decision.headline?.trim() || decision.question?.trim() || decision.verdict.trim(),
      impact: decision.cost_of_waiting?.trim() || undefined,
      recommendation: decision.recommend?.trim() || undefined,
    } : undefined,
    claimedResult: claimed,
    whatToCheck: criteria.find((criterion) => criterion.entry.mark !== "met" && criterion.entry.mark !== "dropped")?.entry.criterion ??
      (criteria.length > 0 ? t("task-story.check_all", { count: criteria.filter((criterion) => criterion.entry.mark !== "dropped").length }) : undefined),
    latestChange: latestChange(todo, criteria, journey, now),
    latestReported: latestReported(todo, claimed, journey),
    resume: taskStoryResume(todo, now, merges),
    criteria,
    workers: (todo.agents ?? []).filter((agent) => !agent.released_at && !agent.dismissed_at && !agent.start_error).length,
    origin: events.find((event) => event.code === "created"),
    priorDecisions: events.filter((event) => event.code === "decision_recorded"),
    history: events.filter((event) => MATERIAL.has(event.code)),
    historyLimits: journey?.history_limits ?? [],
    nextAction: journey?.next_action,
  };
}

export function taskStoryDecisionLine(todo: Todo, now: number): string | undefined {
  const decision = taskStory({ todo, now }).decision;
  if (!decision) return undefined;
  return [
    decision.text,
    decision.recommendation ? t("task-story.recommendation", { recommendation: decision.recommendation }) : undefined,
    decision.impact ? t("task-story.impact", { impact: decision.impact }) : undefined,
  ].filter(Boolean).join(" · ");
}

export function taskStoryVerificationLine(todo: Todo, now: number): string | undefined {
  const story = taskStory({ todo, now });
  return [
    story.claimedResult ? t("task-story.claimed", { result: story.claimedResult.text }) : undefined,
    story.whatToCheck ? t("task-story.check", { criterion: story.whatToCheck }) : undefined,
  ].filter(Boolean).join(" · ") || undefined;
}

export function taskStoryEventText(event: TodoJourneyEvent): string {
  const p = event.params;
  const reason = p.reason?.trim() || p.note?.trim() || p.done_reason?.trim();
  const text = (() => {
    switch (event.code) {
      case "created": return t("task-story.event_created");
      case "seen": return t("task-story.event_seen");
      case "reopened": return t("task-story.event_reopened");
      case "queued": return t("task-story.event_queued");
      case "queued_blocker": return t("task-story.event_queued_blocker");
      case "queued_placement": return t("task-story.event_queued_placement");
      case "queued_workspace": return t("task-story.event_queued_workspace");
      case "queued_request_gate": return t("task-story.event_queued_request_gate");
      case "start_error": return t("task-story.event_start_error", { error: p.error || t("task-story.unknown") });
      case "cancelled": return t("task-story.event_cancelled");
      case "completed": return t("task-story.event_completed");
      case "blocker_added": return t("task-story.event_blocker_added", { target: p.target_ref || p.waiting_on || t("task-story.blocker_fallback") });
      case "blocker_resolved": return t("task-story.event_blocker_resolved", { target: p.target_ref || p.waiting_on || t("task-story.blocker_fallback") });
      case "blocker_cancelled": return t("task-story.event_blocker_cancelled");
      case "recovery_checkpoint": return t("task-story.event_recovery_checkpoint");
      case "recovery_attempted": return t("task-story.event_recovery_attempted", { count: p.attempts ?? 0 });
      case "review": return t("task-story.event_review", { verdict: p.verdict || t("task-story.unknown") });
      case "review_accepted": return t("task-story.work_accepted");
      case "review_rework": return t("task-story.event_review_rework");
      case "parked": return t("task-story.event_parked", { target: p.waiting_on || t("task-story.unknown") });
      case "needs_user": return t("task-story.event_needs_user", { question: p.question || t("task-story.unknown") });
      case "decision_recorded": return t("task-story.event_decision", { choice: p.choice || t("task-story.unknown"), question: p.question || t("task-story.unknown") });
      case "pr_merged": return t("task-story.pr_merged", { title: p.pr_title || t("task-story.pr_fallback") });
      case "pr_observed": return t("task-story.event_pr_observed", { title: p.pr_title || t("task-story.pr_fallback") });
      case "pr_conflict": return t("task-story.event_pr_conflict", { title: p.pr_title || t("task-story.pr_fallback") });
      case "lifecycle_observed": return t("task-story.event_lifecycle", { state: p.lifecycle_state || t("task-story.unknown") });
      case "run_started": return t("task-story.event_run_started");
      case "run_failed": return t("task-story.event_run_failed", { error: p.error || t("task-story.unknown") });
      case "run_finished": return t("task-story.run_finished_reported");
      case "agent_progress": return p.note || t("task-story.event_agent_progress");
      case "decision_asked": return t("task-story.event_needs_user", { question: p.question || t("task-story.unknown") });
      case "brief_scope_changed": return p.note || t("task-story.event_brief_scope_changed");
      case "brief_result_recorded": return p.verdict || t("task-story.event_brief_result_recorded");
      default: return t("task-story.event_unknown");
    }
  })();
  const suffix = reason && !text.includes(reason) ? t("task-story.event_reason", { reason }) : "";
  return text + suffix;
}
