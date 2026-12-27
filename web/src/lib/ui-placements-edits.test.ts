import { describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "./ui-placements-client";
import { ApiError } from "./api";
import {
  buildApplyPlanEdit,
  buildTakeOverTimelineBatch,
  buildUndoGroupedAdoptionEdit,
  canReplayPlacementEdits,
  chunkPlacementOperations,
  copyUIPlacementRegion,
  defaultSelectedPlanKeys,
  filterPlanByRegion,
  isPlanChangeDefaultSelected,
  listInactiveTimelineChoices,
  MAX_UI_PLACEMENT_OPERATIONS,
  patchConflict,
  resolveConflict,
  scopePlacementEdit,
} from "./ui-placements-edits";
import { projectUIPlacements } from "./ui-placements-projection";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementEntry,
  type UIPlacementLayout,
  type UIPlacementPlan,
  type UIPlacementPlanChange,
} from "./ui-placements-wire";

const region_id = uIPlacementRegionID("core/composer.actions");
const meter = uIPlacementID("core/composer.context-meter");
const model = uIPlacementID("core/composer.model");
const attach = uIPlacementID("core/composer.open-attachments");
const from = uIPlacementScope("web:regular");
const ios = uIPlacementScope("ios:compact");
const entryIDs = [meter, model, attach];

function state() {
  const entries: UIPlacementEntry[] = entryIDs.map((id) => ({
    id,
    visibility: "pinned",
    binding: { hosts: id === meter ? ["web"] : ["web", "ios"] },
  }));
  const bucket: UIPlacementBucket = { region_id, scope: uIPlacementScope("global"), entries };
  const layout: UIPlacementLayout = {
    owner: { kind: "hub_public", hub_scope: "example-hub", manager_id: uIPlacementManagerID("shared-owner") },
    revision: uIPlacementRevision("first"),
    baseline: [bucket],
    overrides: [
      {
        region_id,
        scope: from,
        order: [attach, meter, model],
        entries: [
          { id: meter, visibility: "hidden" },
          { id: model, visibility: "more" },
        ],
      },
    ],
  };
  return { layout, recommendation: { digest: "current", baseline: [bucket] } };
}

describe("region indentation", () => {
  it("overlays each field independently and keeps explicit zeroes", () => {
    const { layout, recommendation } = state();
    layout.baseline[0].indent = { heading_units: 3, row_units: 6, anchor: "disclosure" };
    layout.overrides[0].indent = { row_units: 0 };
    layout.overrides.push({ scope: uIPlacementScope("regular"), region_id, indent: { anchor: "dot" } });
    expect(projectUIPlacements(layout, recommendation, from)[0].indent).toEqual({
      heading_units: 3,
      row_units: 0,
      anchor: "dot",
    });
    expect(projectUIPlacements(layout, recommendation, ios)[0].indent).toEqual(layout.baseline[0].indent);
  });

  it("scopes both edits and stops a replay when an inherited field changed", () => {
    const edits = [
      scopePlacementEdit({ op: "set_indent", target: { region_id }, indent: { heading_units: 0 } }, from),
      scopePlacementEdit({ op: "clear_override", target: { region_id }, leaf: "indent" }, from),
    ];
    const snapshot = state();
    const recommendation = {
      ...snapshot.recommendation,
      indent_choices: [
        {
          scope: from,
          region_id,
          min_heading_units: 0,
          max_heading_units: 4,
          default_heading_units: 3,
          min_row_units: 0,
          max_row_units: 8,
          default_row_units: 6,
          anchors: ["dot" as const],
          default_anchor: "dot" as const,
        },
      ],
    };
    const original = { ...snapshot, recommendation };
    const changed = { ...state(), recommendation };
    changed.layout.baseline[0].indent = { anchor: "dot" };
    for (const edit of edits) {
      expect(edit).toMatchObject({ target: { region_id, scope: from } });
      expect(canReplayPlacementEdits(original, original, [edit])).toBe(true);
      expect(canReplayPlacementEdits(original, changed, [edit])).toBe(false);
      expect(canReplayPlacementEdits(original, state(), [edit])).toBe(false);
    }
  });
});

describe("copying effective host bindings", () => {
  it("uses negotiated order for copy and refuses to replay across a changed interleaving", () => {
    const source = state();
    const to = uIPlacementScope("web:compact");
    const baseline = source.layout.baseline[0];
    const entries = baseline.entries!.toReversed();
    const original = { ...source, effective: [{ ...baseline, scope: from }, { ...baseline, scope: to }] };
    const reordered = { ...source, effective: [{ ...baseline, scope: from, entries }, { ...baseline, scope: to }] };
    expect(copyUIPlacementRegion(original, { region_id, from, to, entryIDs }).operations).toEqual([]);
    expect(copyUIPlacementRegion(reordered, { region_id, from, to, entryIDs }).operations).toContainEqual(
      expect.objectContaining({ op: "move_before" }),
    );
    expect(
      canReplayPlacementEdits(original, reordered, [
        { op: "move_before", target: { region_id, scope: from, id: model }, before_id: meter },
      ]),
    ).toBe(false);
  });

  it("excludes Web-only entries from visibility, moves and anchors on iOS", () => {
    expect(copyUIPlacementRegion(state(), { region_id, from, to: ios, entryIDs }).operations).toEqual([
      { op: "set_visibility", target: { region_id, id: model }, visibility: "more" },
      { op: "move_before", target: { region_id, id: attach }, before_id: model },
    ]);
  });

  it.each(["layout", "recommendation"] as const)("honors the exact %s binding for each size", (side) => {
    const snapshot = state();
    snapshot[side].baseline.push({ region_id, scope: ios, entries: [{ id: model, binding: { hosts: ["web"] } }] });
    expect(copyUIPlacementRegion(snapshot, { region_id, from, to: ios, entryIDs }).operations).toEqual([]);
    expect(
      copyUIPlacementRegion(snapshot, { region_id, from, to: uIPlacementScope("ios:regular"), entryIDs }).operations,
    ).toHaveLength(2);
  });

  it.each(["global", "regular", "compact"])("copies applicable entries into the shared %s layer", (scope) => {
    const snapshot = state();
    const to = uIPlacementScope(scope);
    const copy = () => copyUIPlacementRegion(snapshot, { region_id, from, to, entryIDs: [meter] }).operations;
    expect(copy()).toEqual([{ op: "set_visibility", target: { region_id, id: meter }, visibility: "hidden" }]);
    snapshot.recommendation.baseline = [
      {
        ...snapshot.recommendation.baseline[0],
        entries: [{ id: meter, binding: { hosts: ["ios"] } }],
      },
    ];
    expect(copy()).toEqual([]);
  });

  it("does not replay a move whose anchor exists but cannot run on the target host", () => {
    const snapshot = state();
    expect(
      canReplayPlacementEdits(snapshot, snapshot, [
        { op: "move_before", target: { region_id, scope: ios, id: model }, before_id: meter },
      ]),
    ).toBe(false);
  });

  it("never replays the protected undo of a grouped adoption, which is bound to the adoption's revision", () => {
    const snapshot = state();
    expect(
      canReplayPlacementEdits(snapshot, snapshot, [{ op: "undo_grouped_adoption", revision: snapshot.layout.revision }]),
    ).toBe(false);
    expect(scopePlacementEdit({ op: "undo_grouped_adoption", revision: snapshot.layout.revision }, from)).toEqual({
      op: "undo_grouped_adoption",
      revision: snapshot.layout.revision,
    });
    expect(
      buildUndoGroupedAdoptionEdit({
        ...snapshot,
        protected_undo: { revision: snapshot.layout.revision, scopes: [from] },
      }),
    ).toEqual({
      op: "undo_grouped_adoption",
      revision: snapshot.layout.revision,
    });
  });
});

describe("server diff plan and timeline takeover helpers (#42204)", () => {
  const headerRegion = uIPlacementRegionID("core/conversation.header");
  const owner = {
    kind: "hub_public" as const,
    hub_scope: "example-hub",
    manager_id: uIPlacementManagerID("shared-owner"),
  };

  function makePlan(): UIPlacementPlan {
    const changes: UIPlacementPlanChange[] = [
      {
        key: "opaque-new",
        region_id: headerRegion,
        id: uIPlacementID("core/conversation.share"),
        leaf: "binding",
        write_scope: from,
        target: { visibility: "more" },
        state: "new",
      },
      {
        key: "opaque-order",
        region_id: headerRegion,
        leaf: "order",
        write_scope: from,
        current: { order: [model, attach] },
        target: { order: [attach, model] },
        state: "update",
      },
      {
        key: "opaque-override",
        region_id: headerRegion,
        leaf: "limit",
        write_scope: from,
        current: { limit: 6 },
        target: { limit: 4 },
        state: "overrides",
      },
      {
        key: "opaque-dormant",
        region_id,
        id: meter,
        leaf: "visibility",
        write_scope: from,
        current: { visibility: "hidden" },
        target: { visibility: "pinned" },
        state: "dormant",
      },
    ];
    return {
      owner,
      revision: uIPlacementRevision("r1"),
      scope: from,
      source: { kind: "recommendation" },
      plan_digest: "digest-1",
      changes,
    };
  }

  it("default-selects only new/update, filters by region, and emits opaque apply_plan keys", () => {
    const plan = makePlan();
    expect(plan.changes.map(isPlanChangeDefaultSelected)).toEqual([true, true, false, false]);
    expect([...defaultSelectedPlanKeys(plan)]).toEqual(["opaque-new", "opaque-order"]);

    const headerOnly = filterPlanByRegion(plan, headerRegion);
    expect(headerOnly.changes.map((c) => c.key)).toEqual(["opaque-new", "opaque-order", "opaque-override"]);

    const op = buildApplyPlanEdit(plan, new Set(["opaque-order", "opaque-override"]));
    expect(op).toEqual({
      op: "apply_plan",
      revision: "r1",
      plan_digest: "digest-1",
      scope: from,
      source: { kind: "recommendation" },
      selected: ["opaque-order", "opaque-override"],
    });
    expect(buildApplyPlanEdit(plan, new Set())).toBeUndefined();
    expect(canReplayPlacementEdits(state(), state(), [op!])).toBe(false);
  });

  it("recognizes plan_conflict and payload_too_large and never auto-replays them", async () => {
    const snap = state();
    const conflictErr = new ApiError(409, "stale plan", { code: "plan_conflict", reread: true });
    const tooLargeErr = new ApiError(413, "too large", { code: "payload_too_large" });

    expect(patchConflict(conflictErr)).toBe("plan_conflict");
    expect(patchConflict(tooLargeErr)).toBe("payload_too_large");

    const reread = vi.fn(async () => snap);
    const resend = vi.fn(async () => ({ status: "saved" as const, revision: uIPlacementRevision("r2") }));
    const planRes = await resolveConflict(
      { status: "conflict", reason: "plan_conflict" },
      snap,
      [],
      undefined,
      () => true,
      () => undefined,
      reread,
      () => undefined,
      resend,
    );
    expect(planRes).toEqual({ status: "conflict", reason: "plan_conflict", latest: snap });
    expect(reread).toHaveBeenCalledTimes(1);
    expect(resend).not.toHaveBeenCalled();

    const sizeRes = await resolveConflict(
      { status: "conflict", reason: "payload_too_large" },
      snap,
      [],
      undefined,
      () => true,
      () => undefined,
      reread,
      () => undefined,
      resend,
    );
    expect(sizeRes).toEqual({ status: "conflict", reason: "payload_too_large" });
    expect(resend).not.toHaveBeenCalled();
  });

  it("extracts inactive timeline choices and prepends take_over_timeline before follow-up edits", () => {
    const base = state();
    const snap: PublicPlacements = {
      ...base,
      layout: {
        ...base.layout,
        timeline: {
          adopted: false,
          baseline: [],
          overrides: [
            {
              scope: from,
              entries: [{ class_id: "mode_change", position: "inside" }],
              grouping: "adjacent",
            },
          ],
        },
      },
      recommendation: {
        ...base.recommendation,
        timeline: {
          catalog: [{ class_id: "mode_change", hosts: ["web"], default_position: "outside" }],
          baseline: [{ scope: uIPlacementScope("global"), entries: [{ class_id: "mode_change", position: "outside" }] }],
          disclosures: ["collapsed"],
          groupings: ["adjacent"],
          styles: ["compact"],
        },
      },
    };
    expect(listInactiveTimelineChoices(snap)).toEqual([
      {
        key: "web:regular:position:mode_change",
        scope: from,
        kind: "position",
        classId: "mode_change",
        position: "inside",
      },
      {
        key: "web:regular:grouping",
        scope: from,
        kind: "grouping",
        value: "adjacent",
      },
    ]);

    const batch = buildTakeOverTimelineBatch(snap, {
      keepInactiveChoices: false,
      followUpOps: [{ op: "set_timeline_position", scope: from, class_id: "mode_change", position: "inside" }],
    });
    expect(batch[0]).toEqual({
      op: "take_over_timeline",
      revision: "first",
      recommendation_digest: "current",
      keep_inactive_choices: false,
    });
    expect(batch).toHaveLength(2);
    expect(canReplayPlacementEdits(snap, snap, batch.map((op) => scopePlacementEdit(op, from)))).toBe(false);
  });

  it("chunks operation batches at MAX_UI_PLACEMENT_OPERATIONS", () => {
    const ops = Array.from({ length: MAX_UI_PLACEMENT_OPERATIONS + 2 }, (_, i) =>
      scopePlacementEdit(
        { op: "set_visibility", target: { region_id, id: uIPlacementID(`core/x.item-${i}`) }, visibility: "pinned" },
        from,
      ),
    );
    const chunks = chunkPlacementOperations(ops);
    expect(chunks.map((c) => c.length)).toEqual([MAX_UI_PLACEMENT_OPERATIONS, 2]);
  });
});
