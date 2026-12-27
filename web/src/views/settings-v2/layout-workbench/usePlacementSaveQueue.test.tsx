// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacementPatchResult, PublicPlacements } from "../../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../../lib/ui-placements-edits";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../../lib/ui-placements-wire";
import { buildSingleEditUndo } from "../interface-layout-history";
import { applyOptimisticPlacementEdits } from "../interface-layout-model";
import { usePlacementSaveQueue } from "./usePlacementSaveQueue";
import { extractLeafChangesFromOps } from "./useWorkbenchPersistence";

const region = uIPlacementRegionID("core/conversation.header");
const scope = uIPlacementScope("web:regular");
const owner = { kind: "hub_public" as const, hub_scope: "test", manager_id: uIPlacementManagerID("owner") };
const layout = (revision: string): PublicPlacements => ({
  layout: { owner, revision: uIPlacementRevision(revision), baseline: [], overrides: [] },
  recommendation: { digest: "d", baseline: [] },
});
const adopt = (id: string, revision = "r1"): UIPlacementEdit => ({
  op: "adopt_recommendation", revision: uIPlacementRevision(revision), recommendation_digest: "d",
  confirmed: [{ target: { region_id: region, id: uIPlacementID(id) }, leaf: "binding" }],
});
const saved = (revision: string): PublicPlacementPatchResult => ({ status: "saved", revision: uIPlacementRevision(revision) });

let root: Root;
let queue: ReturnType<typeof usePlacementSaveQueue>;
const shown = layout("r1");
const canonical = () => shown;
function Harness() {
  queue = usePlacementSaveQueue(canonical);
  return null;
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  root = createRoot(document.createElement("div"));
  act(() => root.render(<Harness />));
});
afterEach(() => {
  act(() => root.unmount());
  vi.unstubAllGlobals();
});

describe("placement save queue", () => {
  it("builds on the last saved revision until the layout has been reread", async () => {
    const send = vi.fn().mockResolvedValueOnce(saved("r2")).mockResolvedValueOnce(saved("r3"));
    await act(async () => { await queue.enqueue(shown, scope, [adopt("a")], send); });
    await act(async () => { await queue.enqueue(shown, scope, [adopt("b")], send); });
    expect(send.mock.calls.map(([base]) => base.layout.revision)).toEqual(["r1", "r2"]);
    expect(send.mock.calls[1][1]).toMatchObject([{ op: "adopt_recommendation", revision: "r2" }]);
  });

  it("sends an adoption again when only the page's own copy was behind", async () => {
    const send = vi.fn()
      .mockResolvedValueOnce(saved("r2"))
      .mockResolvedValueOnce({ status: "conflict", reason: "revision_conflict", latest: layout("r2") })
      .mockResolvedValueOnce(saved("r3"));
    await act(async () => { await queue.enqueue(shown, scope, [adopt("a")], send); });
    let result: PublicPlacementPatchResult | null = null;
    await act(async () => { result = await queue.enqueue(shown, scope, [adopt("b")], send); });
    expect(result).toEqual(saved("r3"));
    expect(send).toHaveBeenCalledTimes(3);
  });

  it("reports a real conflict without sending again", async () => {
    const conflict = { status: "conflict", reason: "revision_conflict", latest: layout("r9") } as const;
    const send = vi.fn().mockResolvedValueOnce(saved("r2")).mockResolvedValueOnce(conflict);
    await act(async () => { await queue.enqueue(shown, scope, [adopt("a")], send); });
    let result: PublicPlacementPatchResult | null = null;
    await act(async () => { result = await queue.enqueue(shown, scope, [adopt("b")], send); });
    expect(result).toEqual(conflict);
    expect(send).toHaveBeenCalledTimes(2);
  });

  it("never moves an undo to a later revision", async () => {
    const send = vi.fn().mockResolvedValueOnce(saved("r2")).mockResolvedValueOnce(saved("r3"));
    await act(async () => { await queue.enqueue(shown, scope, [adopt("a")], send); });
    await act(async () => { await queue.enqueue(shown, scope, [{ op: "undo_grouped_adoption", revision: uIPlacementRevision("r1") }], send); });
    expect(send.mock.calls[1][1]).toEqual([{ op: "undo_grouped_adoption", revision: "r1" }]);
  });

  it("never rebases or auto-retries apply_plan or take_over_timeline onto a later queued revision", async () => {
    const applyPlanOp: UIPlacementEdit = {
      op: "apply_plan",
      revision: uIPlacementRevision("r1"),
      plan_digest: "digest-r1",
      scope,
      source: { kind: "recommendation" },
      selected: ["k1"],
    };
    const conflict = { status: "conflict", reason: "revision_conflict", latest: layout("r2") } as const;
    const send = vi.fn().mockResolvedValueOnce(saved("r2")).mockResolvedValueOnce(conflict);
    await act(async () => { await queue.enqueue(shown, scope, [adopt("a")], send); });
    let result: PublicPlacementPatchResult | null = null;
    await act(async () => { result = await queue.enqueue(shown, scope, [applyPlanOp], send); });
    expect(result).toEqual(conflict);
    expect(send).toHaveBeenCalledTimes(2);
    expect(send.mock.calls[1][1]).toEqual([applyPlanOp]);
  });

  it("advances queue revision after apply_plan succeeds so follow-up single edits build on it", async () => {
    const applyPlanOp: UIPlacementEdit = {
      op: "apply_plan",
      revision: uIPlacementRevision("r1"),
      plan_digest: "digest-r1",
      scope,
      source: { kind: "recommendation" },
      selected: ["k1"],
    };
    const send = vi.fn().mockResolvedValueOnce(saved("r2")).mockResolvedValueOnce(saved("r3"));
    await act(async () => { await queue.enqueue(shown, scope, [applyPlanOp], send); });
    await act(async () => { await queue.enqueue(shown, scope, [adopt("b")], send); });
    expect(send.mock.calls.map(([base]) => base.layout.revision)).toEqual(["r1", "r2"]);
    expect(send.mock.calls[1][1]).toMatchObject([{ op: "adopt_recommendation", revision: "r2" }]);
  });
});

describe("undo of an edit made on top of an unsaved one", () => {
  it("goes back to the order the first move left", () => {
    const entries = ["a", "b", "c"].map((id) => ({ id: uIPlacementID(id), visibility: "pinned" as const, binding: { hosts: ["web"] } }));
    const start = layout("r1");
    start.layout.baseline = [{ region_id: region, scope, entries }];
    start.effective = [{ region_id: region, scope, entries }];
    const move = (id: string, before: string): UIPlacementEdit => ({ op: "move_before", target: { region_id: region, id: uIPlacementID(id) }, before_id: uIPlacementID(before) });
    const order = (state: PublicPlacements) => state.effective![0].entries!.map((entry) => entry.id);
    const first = applyOptimisticPlacementEdits(start, scope, [move("c", "a")]);
    expect(order(first)).toEqual(["c", "a", "b"]);
    const second = [move("b", "a")];
    const undo = buildSingleEditUndo(scope, { kind: "hub_public", managerId: owner.manager_id }, extractLeafChangesFromOps(first, scope, second));
    expect(undo.operations.every((op) => op.op === "move_before")).toBe(true);
    expect(order(applyOptimisticPlacementEdits(applyOptimisticPlacementEdits(first, scope, second), scope, undo.operations))).toEqual(["c", "a", "b"]);
  });
});
