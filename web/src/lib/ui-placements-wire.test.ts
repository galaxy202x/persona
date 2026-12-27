import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { canReplayPlacementEdits } from "./ui-placements-edits";
import { projectUIPlacements } from "./ui-placements-projection";
import {
  parseUIPlacementCountRule,
  parseUIPlacementHost,
  parseUIPlacementLeaf,
  parseUIPlacementPlanChangeState,
  parseUIPlacementPlanSourceKind,
  parseUIPlacementRejectCode,
  parseUIPlacementResolvedSource,
  parseUIPlacementTimelineClassID,
  parseUIPlacementTimelinePosition,
  parseUIPlacementVisibility,
  uIPlacementID,
  uIPlacementScope,
  UIPLACEMENT_OP_OPS,
  type UIPlacementBucket,
  type UIPlacementHost,
  type UIPlacementInvalidation,
  type UIPlacementLayout,
  type UIPlacementPatch,
  type UIPlacementPlan,
  type UIPlacementRecommendation,
  type UIPlacementReceipt,
  type UIPlacementRejection,
  type UIPlacementResolvedBucket,
  type UIPlacementScope,
  type UIPlacementVisibility,
} from "./ui-placements-wire";

function fixture<T>(file: string): T[] {
  return JSON.parse(readFileSync(new URL(`../../../spec/fixtures/ui-placements/${file}.json`, import.meta.url), "utf8")).cases;
}

type WireCase = {
  name: string;
  input: { layout: UIPlacementLayout; recommendation: UIPlacementRecommendation; patch: UIPlacementPatch };
  expected: {
    receipt: UIPlacementReceipt;
    invalidation: UIPlacementInvalidation;
    rejection: UIPlacementRejection;
  };
};

type View = { host?: string; scope: UIPlacementScope; projection: UIPlacementBucket[]; visible?: unknown[] };
type UpgradeCase = {
  name: string;
  input: { layout: UIPlacementLayout; before: UIPlacementRecommendation; after: UIPlacementRecommendation };
  expected: { views: View[] };
};

function expectProjection(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation, view: View) {
  const projection = projectUIPlacements(layout, recommendation, view.scope);
  expect(projection).toEqual(view.projection);
  if (!view.host) return;
  const visible = projection.flatMap((bucket) =>
    (bucket.entries ?? []).filter((entry) => entry.binding?.hosts.includes(view.host!) && entry.visibility !== "hidden")
      .map((entry) => ({
        region_id: bucket.region_id, id: entry.id, visibility: entry.visibility,
        group: entry.binding?.group, variant: bucket.variant,
      })),
  );
  expect(visible).toEqual(view.visible);
}

const legacy = fixture<WireCase>("wire");
const presentation = fixture<{ input: { recommendation: UIPlacementRecommendation; patch: UIPlacementPatch } }>("entry-presentation");
const timeline = fixture<{ input: { patch: UIPlacementPatch } }>("timeline");
const resolvedFixture = fixture<{ name: string; input: { host: UIPlacementHost }; expected: { resolved: UIPlacementResolvedBucket[] } }>("resolve");
const planFixture = fixture<{ name: string; input: { patch: UIPlacementPatch }; expected: { plan: UIPlacementPlan; rejection: UIPlacementRejection } }>("plan");
const timelineCompat = fixture<{ name: string; input: { layout: UIPlacementLayout; patch: UIPlacementPatch }; expected: { already_adopted_rejection: UIPlacementRejection } }>("timeline-compat");
const templates = fixture<{ name: string; input: { patch: UIPlacementPatch } }>("templates");
const upgrades = fixture<UpgradeCase>("upgrades");

describe("optional UI placements", () => {
  it("covers every named operation across V1, entry presentation, timeline and convergence contracts", () => {
    const tags = [...legacy, ...presentation, ...timeline, ...planFixture, ...timelineCompat, ...templates].flatMap(({ input }) =>
      input.patch.operations.map(({ op }) => op),
    );
    expect(new Set(tags)).toEqual(new Set(UIPLACEMENT_OP_OPS));
  });

  it("reads the shared resolve, plan and timeline-compat contract fixtures", () => {
    for (const sample of resolvedFixture) {
      expect(parseUIPlacementHost(sample.input.host)).toBe(sample.input.host);
      for (const bucket of sample.expected.resolved) {
        expect(parseUIPlacementCountRule(bucket.count_rule)).toBe(bucket.count_rule);
        for (const entry of bucket.entries) {
          expect(parseUIPlacementVisibility(entry.visibility)).toBe(entry.visibility);
          expect(parseUIPlacementResolvedSource(entry.source)).toBe(entry.source);
        }
      }
    }
    const snapshot = legacy[0].input;
    for (const sample of planFixture) {
      expect(parseUIPlacementPlanSourceKind(sample.expected.plan.source.kind)).toBe(sample.expected.plan.source.kind);
      const keys = new Set<string>();
      for (const change of sample.expected.plan.changes) {
        expect(parseUIPlacementLeaf(change.leaf)).toBe(change.leaf);
        expect(parseUIPlacementPlanChangeState(change.state)).toBe(change.state);
        expect(keys.has(change.key)).toBe(false);
        keys.add(change.key);
        if (change.leaf === "variant") {
          expect(change.target.variant).toBeDefined();
          expect(change.target.entry_variant).toBeUndefined();
        }
        if (change.leaf === "entry_variant") {
          expect(change.target.entry_variant).toBeDefined();
          expect(change.target.variant).toBeUndefined();
        }
      }
      for (const change of sample.expected.plan.timeline_changes ?? []) {
        expect(parseUIPlacementTimelineClassID(change.class_id)).toBe(change.class_id);
        if (change.current !== undefined) expect(parseUIPlacementTimelinePosition(change.current)).toBe(change.current);
        expect(parseUIPlacementTimelinePosition(change.target)).toBe(change.target);
        expect(parseUIPlacementPlanChangeState(change.state)).toBe(change.state);
        expect(keys.has(change.key)).toBe(false);
        keys.add(change.key);
      }
      expect(parseUIPlacementLeaf("timeline_position")).toEqual({ unknown: "timeline_position" });
      expect(parseUIPlacementRejectCode(sample.expected.rejection.code)).toBe("plan_conflict");
      expect(sample.expected.rejection.reread).toBe(true);
      expect(canReplayPlacementEdits(snapshot, snapshot, sample.input.patch.operations)).toBe(false);
    }
    for (const sample of timelineCompat) {
      expect(sample.input.patch.operations[0]?.op).toBe("take_over_timeline");
      expect(parseUIPlacementRejectCode(sample.expected.already_adopted_rejection.code)).toBe("revision_conflict");
      expect(canReplayPlacementEdits(snapshot, snapshot, sample.input.patch.operations)).toBe(false);
    }
  });

  it("keeps entry choices and resets distinct from the region variant", () => {
    const { recommendation, patch } = presentation[0].input;
    const [choice] = recommendation.entry_choices!;
    const [region] = recommendation.baseline;
    expect(region.variant).toBe("dense");
    expect(region.entries?.[0]).toMatchObject({ id: choice.id, slot: "bottom-bar", variant: "bar" });
    for (const edit of patch.operations) {
      if (edit.op === "set_slot") expect(choice.slots).toContain(edit.slot);
      if (edit.op === "set_entry_variant") expect(choice.variants).toContain(edit.variant);
      if (edit.op === "clear_override") expect(parseUIPlacementLeaf(edit.leaf)).toBe(edit.leaf);
    }
  });

  it("does not replay entry presentation or timeline writes against V1 state", () => {
    const snapshot = legacy[0].input;
    for (const edit of presentation[0].input.patch.operations) {
      expect(canReplayPlacementEdits(snapshot, snapshot, [edit])).toBe(false);
    }
    for (const edit of timeline[0].input.patch.operations) {
      expect(canReplayPlacementEdits(snapshot, snapshot, [edit])).toBe(false);
    }
  });

  it.each(legacy)("reads the V1 operations and the canonical outcome for $name", ({ input, expected }) => {
    const zero = input.patch.operations.find((op) => op.op === "set_limit");
    expect(zero?.limit).toBe(0);
    expect(expected.receipt.layout.revision).toBe(expected.invalidation.revision);
    expect(expected.receipt.layout.owner).toEqual(expected.invalidation.owner);
    const editedScopes = input.patch.operations.flatMap((operation) =>
      operation.op === "adopt_recommendation"
        ? operation.confirmed.map(({ target }) => target.scope)
        : operation.op === "undo_grouped_adoption"
          ? []
          : "target" in operation && operation.target
            ? [operation.target.scope]
            : "scope" in operation && operation.scope
              ? [operation.scope]
              : [],
    );
    expect(new Set(expected.invalidation.scopes)).toEqual(new Set(editedScopes));
    expect(expected.rejection).toEqual({ code: "revision_conflict", reread: true });
  });

  it.each(upgrades)("replays the frozen projections before and after $name", ({ input, expected }) => {
    for (const view of expected.views) {
      expectProjection(input.layout, input.before, view);
      expectProjection(input.layout, input.after, view);
    }
  });

  type SavedCase = {
    name: string;
    input: { recommendation: UIPlacementRecommendation };
    expected: { layout: UIPlacementLayout; views?: View[] };
  };

  it.each(fixture<SavedCase>("writes").filter(({ expected }) => expected.views))(
    "projects the committed snapshot for $name",
    ({ input, expected }) => {
      for (const view of expected.views!) expectProjection(expected.layout, input.recommendation, view);
    },
  );

  it("skips dormant IDs, a newer visibility value and unknown scopes", () => {
    const { input, expected } = upgrades[0];
    const [view] = expected.views;
    const [bucket] = input.layout.baseline;
    const [tasks, find] = bucket.entries!;
    const futureID = uIPlacementID("core/conversation.unavailable");
    const unknownScope = uIPlacementScope("future:wide");
    const layout: UIPlacementLayout = {
      ...input.layout,
      overrides: [...input.layout.overrides,
        {
          scope: view.scope, region_id: bucket.region_id,
          entries: [{ ...tasks, visibility: "glance" as UIPlacementVisibility }, { ...tasks, id: futureID }],
          order: [futureID, find.id],
        },
        { ...bucket, scope: unknownScope, limit: 0 },
      ],
    };
    const [projection] = projectUIPlacements(layout, input.after, view.scope);
    expect(projection.entries?.map(({ id }) => id)).toEqual([find.id]);
    expect(projection.limit).toBe(view.projection[0].limit);
    expect(projectUIPlacements(layout, input.after, unknownScope)).toEqual([]);
  });

  it("a writer with the original fields sends only the selected leaves of a newer layout", () => {
    type OriginalWriterCase = {
      name: string;
      input: { layout: UIPlacementLayout; steps: { request: UIPlacementPatch }[] };
    };
    const selected = fixture<OriginalWriterCase>("writes").find(({ name }) => name === "original_writer_keeps_newer_unknown_leaves");
    expect(selected).toBeDefined();
    const { layout, steps } = selected!.input;
    const region = layout.overrides[0];
    const [known, future] = region.entries!;
    const [set, move] = steps[0].request.operations;
    expect(parseUIPlacementVisibility(future.visibility!)).toEqual({ unknown: "glance" });
    if (set.op !== "set_visibility" || move.op !== "move_before") throw new Error("expected two original leaf operations");
    const { kind, hub_scope, manager_id } = layout.owner;
    const target = { id: known.id, scope: region.scope, region_id: region.region_id };
    const request: UIPlacementPatch = {
      owner: { kind, hub_scope, manager_id },
      revision: layout.revision,
      operations: [
        { op: "set_visibility", target, visibility: set.visibility },
        { op: "move_before", target, before_id: move.before_id },
      ],
    };
    expect(JSON.parse(JSON.stringify(request))).toEqual(steps[0].request);
  });
});
