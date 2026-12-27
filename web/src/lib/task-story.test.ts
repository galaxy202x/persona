import { beforeEach, describe, expect, it } from "vitest";
import { initI18n, t } from "../i18n";
import type { TaskGlance } from "./task-glance";
import type { CriterionArtifact } from "./criterion-evidence-wire";
import { storyEvidenceURL, taskStory, taskStoryDecisionLine, taskStoryEventText, taskStoryVerificationLine } from "./task-story";
import type { TodoJourney, TodoJourneyEvent, TodoServedStory } from "./task-story-journey";
import type { Todo } from "./todos";

const NOW = Date.parse("2026-12-24T12:00:00Z");
const at = (minutesAgo: number) => new Date(NOW - minutesAgo * 60_000).toISOString();

function todo(over: Partial<Todo> = {}): Todo {
  return {
    id: "story-task",
    title: "Release the checked change",
    created_at: at(180),
    updated_at: at(2),
    done_at: null,
    agents: [],
    ...over,
  };
}

function glance(text = "Working"): TaskGlance {
  return { state: "working", status: { tone: "working", icon: "play", text } };
}

function deploy(over: Partial<CriterionArtifact> = {}): CriterionArtifact {
  return { kind: "deploy", label: "Production", head_oid: "checked-head", observed_state: "included", observed_at: at(2), ...over };
}

function event(code: string, minutesAgo: number, over: Partial<TodoJourneyEvent> = {}): TodoJourneyEvent {
  return { id: `${code}-${minutesAgo}`, at: at(minutesAgo), category: "lifecycle", code, params: {}, ...over };
}

function journey(events: TodoJourneyEvent[], over: Partial<TodoJourney> = {}): TodoJourney {
  return {
    todo_id: "story-task",
    title: "Release the checked change",
    events,
    count: events.length,
    next_action: { action: "monitor_running", reason: "agent_running", age_seconds: 0 },
    history_limits: [],
    ...over,
  };
}

function servedStory(over: Partial<TodoServedStory> = {}): TodoServedStory {
  return {
    task: { id: "story-task", title: "Release the checked change", title_known: true, evidence: [{ kind: "task_record", ref: "todo:story-task" }] },
    current: { status: "working", delivery_state: "merged", evidence: [{ kind: "task_record", ref: "todo:story-task" }] },
    next_action: { action: "monitor_running", reason: "agent_running", age_seconds: 0, evidence: [] },
    criteria_known: true,
    criteria: [],
    latest_change: null,
    blockers_known: true,
    blockers: [],
    pending_decision_known: true,
    pending_decision: null,
    prior_decisions_known: true,
    prior_decisions: [],
    as_of: "2026-12-24T12:00:00Z",
    source_revision: "served-test-revision",
    history_limits: [],
    ...over,
  };
}

beforeEach(() => initI18n("en"));

describe("read-only Task Story projection", () => {
  it("leads a needs-you story with the decision, impact and recommendation", () => {
    const row = todo({
      view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
      supervision: { supervisor: "main", state: "needs_user" },
      ask: {
        outcome: "decide",
        verdict: "Needs your decision: release now or hold",
        question: "Release now or hold?",
        recommend: "Hold",
        cost_of_waiting: "The fix ships one day later",
        asked_at: at(8),
        link: "https://example.com/evidence/release",
      },
    });
    const story = taskStory({ todo: row, glance: glance("Needs you"), now: NOW });
    expect(story.decision).toMatchObject({ text: "Release now or hold?", recommendation: "Hold", impact: "The fix ships one day later" });
    expect(taskStoryDecisionLine(row, NOW)).toBe("Release now or hold? · Recommended: Hold · Impact of waiting: The fix ships one day later");
    expect(story.decision?.ask.link).toBe("https://example.com/evidence/release");
  });

  it("keeps the latest verified change separate from newer agent progress and folds workers to a count", () => {
    const row = todo({
      view: { phase: "working", section: "working", reason: "persona_working", rank: 0 },
      agents: [
        { machine_id: "m1", session_id: "lead", linked_at: at(100) },
        { machine_id: "m1", session_id: "worker", linked_at: at(100) },
        { machine_id: "m1", session_id: "released", linked_at: at(100), released_at: at(20) },
      ],
      supervision: {
        supervisor: "main",
        done_when: ["Checks pass"],
        criteria: [{ criterion: "Checks pass", state: "met", by: "judge", at: at(15), evidence: "https://example.com/checks/42" }],
        progress: { kind: "progress", text: "I am looking at deployment now", at: at(1) },
      },
    });
    const story = taskStory({ todo: row, glance: glance(), now: NOW });
    expect(story.latestChange).toMatchObject({ confidence: "verified", at: at(15), url: "https://example.com/checks/42" });
    expect(story.latestReported).toMatchObject({ confidence: "reported", text: "I am looking at deployment now" });
    expect(story.latestReported?.at).not.toBe(story.latestChange?.at);
    expect(story.workers).toBe(2);
  });

  it("leaves stalled and old-task facts unknown", () => {
    const story = taskStory({ todo: todo(), glance: glance("Working · quiet"), now: NOW, journey: null });
    expect(story.current?.confidence).toBe("unknown");
    expect(story.asOf).toBeUndefined();
    expect(story.latestChange).toBeUndefined();
    expect(story.history).toEqual([]);
    expect(story.whatToCheck).toBeUndefined();
  });

  it("shows a reported verification claim and the exact criterion to check", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        state: "user_check",
        done_when: ["The preview opens", "The total is correct"],
        criteria: [
          { criterion: "The preview opens", state: "met", by: "agent:m1/worker", evidence: "https://example.com/preview" },
          { criterion: "The total is correct", state: "pending" },
        ],
        progress: { kind: "done", text: "The preview is ready", at: at(4) },
      },
    });
    const story = taskStory({ todo: row, glance: glance("Ready to check"), now: NOW });
    expect(story.claimedResult).toMatchObject({ text: "The preview is ready", confidence: "reported" });
    expect(story.whatToCheck).toBe("The total is correct");
    expect(story.criteria[0].confidence).toBe("reported");
    expect(taskStoryVerificationLine(row, NOW)).toContain("Claimed result: The preview is ready");
    expect(taskStoryVerificationLine(row, NOW)).toContain("Check: The total is correct");
  });

  it("uses the existing parked wait projection for its resume reason", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        state: "parked",
        parked: {
          reason: "Resume when the reviewer replies",
          until: at(-60),
          waiting_on: "someone_else",
          count: 1,
          evidence: { kind: "person_reply", target: "Reviewer", url: "https://example.com/review/1", wake: "Reply arrives" },
        },
      },
    });
    const story = taskStory({ todo: row, glance: glance("Parked"), now: NOW });
    expect(story.resume?.reason).toBe("Resume when the reviewer replies");
    expect(story.resume?.url).toBe("https://example.com/review/1");
    expect(story.resume?.text.length).toBeGreaterThan(0);
  });

  it("retains failed and reopened Journey events without inventing a new lifecycle", () => {
    const events = [
      event("start_error", 50, { params: { error: "launcher_unavailable", reason: "No runtime" } }),
      event("reopened", 45, { params: { reason: "Owner requested another attempt" } }),
      event("decision_recorded", 40, { params: { question: "Retry?", choice: "Yes" } }),
    ];
    const story = taskStory({ todo: todo({ reopened_at: at(45) }), glance: glance("It did not start"), now: NOW, journey: journey(events) });
    expect(story.history.map((item) => item.code)).toEqual(["start_error", "reopened"]);
    expect(story.priorDecisions).toHaveLength(1);
    expect(taskStoryEventText(story.history[0])).toContain("Start failed: launcher_unavailable");
    expect(taskStoryEventText(story.history[1])).toContain("Owner requested another attempt");
    expect(story.current?.text).toBe("It did not start");
  });

  it("never turns a merged PR or an agent deployment claim into verified deployment", () => {
    const row = todo({
      delivery: { state: "merged", at: at(5) },
      pr_status: {
        url: "https://example.com/pull/17",
        title: "PR #17",
        state: "merged",
        draft: false,
        review: "approved",
        checks: "success",
        conflicts: false,
        checked_at: at(5),
      },
      supervision: { supervisor: "main", progress: { kind: "done", text: "Deployed to production", at: at(1) } },
    });
    const story = taskStory({ todo: row, glance: glance(), now: NOW });
    expect(story.latestChange?.text).toContain("PR #17 merged");
    expect(story.latestChange?.text).toContain("not deployed");
    expect(story.latestChange?.text).not.toContain("Deployment verified");
    expect(story.latestReported).toMatchObject({ text: "Deployed to production", confidence: "reported" });
    expect(story.latestChange?.confidence).toBe("verified");
  });

  it("does not treat an agent-met criterion as verified", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        done_when: ["Deploy is live"],
        criteria: [{ criterion: "Deploy is live", state: "met", by: "agent:m1/worker", evidence: "I checked it", at: at(3) }],
      },
    });
    const story = taskStory({ todo: row, glance: glance(), now: NOW });
    expect(story.criteria[0]).toMatchObject({ confidence: "reported" });
    expect(story.latestChange).toBeUndefined();
  });

  it("keeps an agent claim reported when the deployment observation says its build is absent", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        done_when: ["Deploy is live"],
        criteria: [{
          criterion: "Deploy is live",
          state: "met",
          by: "agent:m1/worker",
          artifacts: [{ kind: "deploy", label: "Production", observed_state: "not_in", observed_at: at(2) }],
        }],
      },
    });
    const story = taskStory({ todo: row, glance: glance(), now: NOW });
    expect(story.criteria[0].confidence).toBe("reported");
    expect(story.latestChange).toBeUndefined();
  });

  it("verifies included deployment evidence when the hub runs a newer commit", () => {
    const row = todo({
      supervision: {
        supervisor: "main",
        done_when: ["Deploy is live"],
        criteria: [{
          criterion: "Deploy is live",
          state: "met",
          by: "agent:m1/worker",
          artifacts: [deploy({ url: "https://example.com/deploy/1", current_head_oid: "newer-hub-head" })],
        }],
      },
    });
    const story = taskStory({ todo: row, glance: glance(), now: NOW });
    expect(story.latestChange?.text).toBe("Deployment verified: Production");
    expect(story.latestChange?.confidence).toBe("verified");
    expect(story.criteria[0].confidence).toBe("reported");
  });

  it("keeps a compound claim reported across a narrow row and its served detail", () => {
    const criterion = "Production is live and no data was lost";
    const progress = { at: at(2), criterion, verification: "reported" as const };
    const row = todo({ story_progress: progress });
    const tray = taskStory({ todo: row, now: NOW });
    expect(tray.latestReported?.text).toContain(criterion);
    expect(tray.latestChange).toBeUndefined();
    const detail = servedStory({ criteria: [{ ...progress, state: "met", artifacts: [deploy({ label: "Production" })], evidence: [] }] });
    const scene = taskStory({ todo: row, journey: journey([], { story: detail }), now: NOW });
    expect(scene.latestChange?.text).toBe("Deployment verified: Production");
    expect(scene.criteria[0].confidence).toBe("reported");
    const checked = todo({ story_progress: { ...progress, verification: "verified" } });
    expect(taskStory({ todo: checked, now: NOW }).latestChange?.text).toContain(criterion);
    expect(taskStory({ todo: { ...checked, reopened_at: at(1) }, now: NOW }).latestChange).toBeUndefined();
  });

  it.each([
    ["a merged PR alone", [{ kind: "pr", url: "https://example.com/pull/17", observed_state: "merged", observed_at: at(2) }] as CriterionArtifact[]],
    ["a merged PR with a contradicting deployment", [
      { kind: "pr", url: "https://example.com/pull/17", observed_state: "merged", observed_at: at(2) },
      deploy({ observed_state: "not_in" }),
    ] as CriterionArtifact[]],
    ["stale deployment evidence", [deploy({ stale: true })]],
    ["unpinned deployment evidence", [deploy({ head_oid: undefined })]],
    ["an invalid observation time", [deploy({ observed_at: "" })]],
    ["an old observation", [deploy({ observed_at: at(100_000) })]],
  ])("does not promote an agent criterion with %s", (_name, artifacts) => {
    const row = todo({
      supervision: {
        supervisor: "main",
        done_when: ["Deployed to production"],
        criteria: [{ criterion: "Deployed to production", state: "met", by: "agent:m1/worker", artifacts }],
      },
    });
    const story = taskStory({ todo: row, glance: glance(), now: NOW });
    expect(story.criteria[0].confidence).toBe("reported");
    expect(story.latestChange).toBeUndefined();
  });

  it("lets unknown deployment observations block agent promotion without erasing owner or judge provenance", () => {
    const storyFor = (by: string) => taskStory({
      todo: todo({
        supervision: {
          supervisor: "main",
          done_when: ["Deploy is live"],
          criteria: [{ criterion: "Deploy is live", state: "met", by, at: at(3), artifacts: [deploy({ observed_state: "unknown" })] }],
        },
      }),
      glance: glance(),
      now: NOW,
    });
    expect(storyFor("agent:m1/worker").criteria[0].confidence).toBe("reported");
    expect(storyFor("agent:m1/worker").latestChange).toBeUndefined();
    for (const by of ["judge", "user"]) {
      const story = storyFor(by);
      expect(story.criteria[0].confidence).toBe("verified");
      expect(story.latestChange?.text).toBe("Criterion verified: Deploy is live");
      expect(story.latestChange?.text).not.toContain("Deployment verified");
    }
  });

  it("omits evidence identical to displayed progress while retaining distinct detail", () => {
    for (const kind of ["progress", "done"] as const) {
      const row = todo({ supervision: { supervisor: "main", progress: { kind, text: "Checking the build", at: at(1) } } });
      expect(taskStory({ todo: row, now: NOW }).latestReported).toMatchObject({ text: "Checking the build", evidence: undefined });
      const detailed = todo({ supervision: { supervisor: "main", progress: { kind, text: "Checking the build", detail: "Raw build transcript", at: at(1) } } });
      expect(taskStory({ todo: detailed, now: NOW }).latestReported?.evidence).toBe("Raw build transcript");
    }
  });

  it("uses canonical safeWebURL validation", () => {
    expect(storyEvidenceURL("https:/example.com")).toBeUndefined();
    expect(storyEvidenceURL("https://@example.com")).toBeUndefined();
    expect(storyEvidenceURL("https://example.com\\admin")).toBeUndefined();
    expect(storyEvidenceURL("https://exa\u0001mple.com")).toBeUndefined();
    expect(storyEvidenceURL("https://example.com/checks/42")).toBe("https://example.com/checks/42");
  });

  it("strips prose punctuation and falls back across rejected evidence URLs", () => {
    const criterionRow = todo({
      supervision: {
        supervisor: "main",
        done_when: ["Checks pass"],
        criteria: [{ criterion: "Checks pass", state: "met", by: "judge", at: at(3), evidence: "See https://example.com/checks/42." }],
      },
    });
    expect(taskStory({ todo: criterionRow, now: NOW }).latestChange?.url).toBe("https://example.com/checks/42");

    const reviewRow = todo({
      supervision: {
        supervisor: "main",
        reviews: [{ at: at(2), verdict: "accepted", link: "javascript:alert(1)", links: [{ label: "Review", url: "https://example.com/review/1" }] }],
      },
    });
    expect(taskStory({ todo: reviewRow, now: NOW }).latestChange?.url).toBe("https://example.com/review/1");

    const eventRow = taskStory({
      todo: todo(), now: NOW,
      journey: journey([event("review_accepted", 1, { url: "", deep_link: "https://example.com/review/2" })]),
    });
    expect(eventRow.latestChange?.url).toBe("https://example.com/review/2");
  });

  it.each([
    { code: "run_started", verification: "recorded", params: { note: "Worker booted" }, text: "Run started — Worker booted", reported: false },
    { code: "run_finished", verification: "recorded", params: {}, text: "Run finish reported", reported: true },
    { code: "decision_asked", verification: "recorded", params: { question: "Ship the candidate?" }, text: "Decision requested: Ship the candidate?", reported: false },
  ])("keeps $code honest when its served verification is $verification", ({ code, verification, params, text, reported }) => {
    const served = servedStory({
      latest_change: { event_id: code, code, at: at(1), params, verification, evidence: [{ kind: "journey_event", ref: code }] },
    });
    const story = taskStory({ todo: todo(), journey: { ...journey([]), story: served }, now: NOW });
    expect(story.latestChange).toBeUndefined();
    expect(story.latestRecorded?.text).toBe(reported ? undefined : text);
    expect(story.latestReported?.text).toBe(reported ? text : undefined);
    expect(story.latestReported?.confidence).toBe(reported ? "reported" : undefined);
    expect(story.latestRecorded?.evidence).toBeUndefined();
    if (code === "run_started") expect(story.latestRecorded?.text.split("Worker booted")).toHaveLength(2);
  });

  it("keeps an observed merge verified when newer served progress is reported", () => {
    const merged = event("pr_merged", 10, { params: { pr_title: "PR #42" }, url: "https://example.com/pull/42" });
    const served = servedStory({
      latest_change: { event_id: "progress", code: "agent_progress", at: at(1), params: {}, text: "Checking deployment now", verification: "reported", evidence: [{ kind: "agent_report", ref: "report:1" }] },
    });
    const story = taskStory({ todo: todo(), journey: { ...journey([merged]), story: served }, now: NOW });
    expect(story.latestChange).toMatchObject({ confidence: "verified", verification: "observed", url: "https://example.com/pull/42" });
    expect(story.latestChange?.text).toContain("PR #42 merged · not deployed");
    expect(story.latestReported).toMatchObject({ text: "Checking deployment now", confidence: "reported" });
  });

  it("has honest text for every event code the served projection can emit", () => {
    const codes = [
      "created", "seen", "reopened", "start_error", "cancelled", "completed", "queued", "queued_blocker", "queued_placement",
      "queued_workspace", "queued_request_gate", "blocker_added", "blocker_resolved", "blocker_cancelled", "recovery_checkpoint",
      "recovery_attempted", "review", "review_accepted", "review_rework", "parked", "needs_user", "decision_recorded", "pr_observed",
      "pr_merged", "pr_conflict", "lifecycle_observed", "run_started", "run_failed", "run_finished", "agent_progress", "decision_asked",
      "brief_scope_changed", "brief_result_recorded",
    ];
    for (const code of codes) expect(taskStoryEventText(event(code, 1)), code).not.toBe(t("task-story.event_unknown"));
    expect(taskStoryEventText(event("brief_scope_changed", 1, { params: { note: "Scope changed" } })).split("Scope changed")).toHaveLength(2);
  });

  it("prefers a served Story and its revision over every client-inferred fact", () => {
    const row = todo({
      pr_status: { url: "https://example.com/pull/inferred", title: "Client-inferred PR", state: "merged", draft: false, review: "approved", checks: "success", conflicts: false, checked_at: at(1) },
      supervision: {
        supervisor: "main",
        state: "needs_user",
        done_when: ["Client-inferred criterion"],
        criteria: [{ criterion: "Client-inferred criterion", state: "met", by: "judge", at: at(1) }],
        progress: { kind: "done", text: "Client-inferred report", at: at(0) },
      },
      ask: { outcome: "decide", verdict: "Client-inferred decision?", asked_at: at(1) },
    });
    const served: TodoServedStory = {
      task: { id: row.id, title: row.title, title_known: true, evidence: [{ kind: "task_record", ref: `todo:${row.id}` }] },
      current: { status: "working", delivery_state: "unknown", evidence: [{ kind: "task_record", ref: `todo:${row.id}` }] },
      next_action: { action: "monitor_running", reason: "agent_running", age_seconds: 0, evidence: [] },
      criteria_known: true,
      criteria: [{ criterion: "Canonical criterion", state: "met", verification: "verified", by: "judge", at: at(7), evidence: [{ kind: "criterion_record", ref: "criterion:canonical" }] }],
      latest_change: {
        event_id: "canonical-change",
        code: "blocker_resolved",
        at: at(6),
        params: { target_ref: "Canonical blocker", reason: "Served reason" },
        verification: "observed",
        evidence: [{ kind: "journey_event", ref: "canonical-change", url: "https://example.com/canonical-change" }],
      },
      blockers_known: true,
      blockers: [],
      pending_decision_known: true,
      pending_decision: null,
      prior_decisions_known: true,
      prior_decisions: [],
      as_of: "2026-12-24T12:00:01Z",
      source_revision: "served-revision-42",
      history_limits: ["blockers_unavailable"],
    };
    const story = taskStory({ todo: row, glance: glance(), journey: { ...journey([]), story: served }, now: NOW, asOf: "2000-01-01T00:00:00Z" });
    expect(story.asOf).toBe("2026-12-24T12:00:01Z");
    expect(story.sourceRevision).toBe("served-revision-42");
    expect(story.latestChange).toMatchObject({ id: "canonical-change", verification: "observed", url: "https://example.com/canonical-change" });
    expect(story.latestChange?.text).toContain("Canonical blocker");
    expect(story.latestChange?.text).not.toContain("Client-inferred PR");
    expect(story.latestReported).toBeUndefined();
    expect(story.criteria.map((criterion) => criterion.entry.criterion)).toEqual(["Canonical criterion"]);
    expect(story.decision).toBeUndefined();
    expect(story.nextAction?.action).toBe("monitor_running");
    expect(story.historyLimits).toEqual(["blockers_unavailable"]);

    const legacy = taskStory({ todo: row, glance: glance(), journey: journey([]), now: NOW });
    expect(legacy.latestChange?.text).toContain("Client-inferred PR");
    expect(legacy.latestReported?.text).toBe("Client-inferred report");
    expect(legacy.criteria.map((criterion) => criterion.entry.criterion)).toEqual(["Client-inferred criterion"]);
    expect(legacy.decision?.text).toBe("Client-inferred decision?");
  });

  it("keeps history limitations explicit and ignores queue churn", () => {
    const events = [event("created", 100), event("queued", 90), event("run_started", 80), event("pr_merged", 5, { url: "https://example.com/pull/17", params: { pr_title: "PR #17" } })];
    const story = taskStory({ todo: todo(), now: NOW, journey: journey(events, { history_limits: ["reviews_bounded"] }) });
    expect(story.history.map((item) => item.code)).toEqual(["pr_merged"]);
    expect(story.origin?.code).toBe("created");
    expect(story.historyLimits).toEqual(["reviews_bounded"]);
    expect(taskStoryEventText(story.history[0])).toBe("PR #17 merged");
    expect(t("task-story.history_limit_reviews_bounded")).toContain("bounded");
  });
});
