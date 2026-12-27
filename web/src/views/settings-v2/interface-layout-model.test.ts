import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../lib/ui-placements-edits";
import { projectUIPlacements } from "../../lib/ui-placements-projection";
import { WEB_UI_PLACEMENTS_RELEASED } from "../../lib/ui-placements-released.gen";
import { releasedSpecFromDefaults, resolveRegionPlacements } from "../../lib/ui-placements-resolve";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket,
} from "../../lib/ui-placements-wire";
import {
  NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_PINNED_SECTION,
  NAV_CONVERSATION_RECENT_SECTION, NAV_CONVERSATION_WAITING_SECTION, NAV_FULLSCREEN, NAV_OPEN_SPLIT,
  sidebarAgentsPlacementBinding, NAV_SEARCH_CHATS, NAV_THEME, SIDEBAR_CONVERSATIONS_REGION, SIDEBAR_HEADER_REGION,
} from "../sidebar-placements";
import { messageMorePlacementBinding } from "../chat/message-footer-placements";
import { tasksDetailToolbarPlacementBinding } from "../tasks/tasks-detail-toolbar-placements";
import { tasksDirectionOkrPlacementBinding } from "../tasks/tasks-direction-okr-placements";
import { agentsLaunchBarPlacementBinding } from "../agents/agents-launch-bar-placements";
import { WORKBENCH_REGIONS } from "./interface-layout-catalog";
import {
  applyOptimisticPlacementEdits,
  buildAdoptAndReorderOps,
  buildLimitOps,
  resolveWorkbenchRegion,
} from "./interface-layout-model";
import { reorderableOrderOf } from "./layout-workbench/projection";

function resolve(regionId: string, live: string[]) {
  const region = WORKBENCH_REGIONS.find(({ id }) => id === regionId)!;
  const region_id = uIPlacementRegionID(regionId);
  const scope = uIPlacementScope("web:regular");
  const bucket = (ids: string[]): UIPlacementBucket => ({
    region_id, scope, entries: ids.map((id) => ({ id: uIPlacementID(id), visibility: "pinned", binding: { hosts: ["web"] } })),
  });
  const releasedVis = new Map(
    (WEB_UI_PLACEMENTS_RELEASED[regionId]?.["web:regular"]?.entries ?? []).map((entry) => [entry.id, entry.visibility]),
  );
  const recBucket: UIPlacementBucket = {
    region_id,
    scope,
    entries: region.items
      .filter((item) => !item.hostProtected)
      .map((item) => ({
        id: uIPlacementID(item.id),
        visibility: releasedVis.get(item.id) ?? "pinned",
        binding: { hosts: ["web"] },
      })),
  };
  const snapshot: PublicPlacements = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("first"), baseline: [bucket(live)], overrides: [],
    },
    recommendation: { digest: "catalog", baseline: [recBucket] },
    effective: [bucket(live)],
  };
  const resolved = resolveWorkbenchRegion(region, snapshot, scope, "regular");
  return { snapshot, resolved, ids: resolved.items.map(({ item }) => item.id) };
}

describe("limit writes", () => {
  it("always emits a single limit leaf write without pre-adopting untouched regions", () => {
    const regionId = "core/message.footer";
    const { snapshot, resolved } = resolve(regionId, []);
    const ops = buildLimitOps(resolved, 2);
    expect(ops).toEqual([
      { op: "set_limit", target: { region_id: uIPlacementRegionID(regionId) }, limit: 2 },
    ]);

    const live = resolveWorkbenchRegion(
      WORKBENCH_REGIONS.find(({ id }) => id === regionId)!,
      snapshot, uIPlacementScope("web:regular"), "regular",
    );
    const afterFirst = { ...live, limit: 2, items: live.items.map((row) => ({ ...row, source: "live" as const })) };
    expect(buildLimitOps(afterFirst, 3)).toEqual([
      { op: "set_limit", target: { region_id: uIPlacementRegionID(regionId) }, limit: 3 },
    ]);
    expect(buildLimitOps(afterFirst, "unlimited")).toEqual([
      { op: "clear_override", target: { region_id: uIPlacementRegionID(regionId) }, leaf: "limit" },
    ]);

    const existing = resolve(SIDEBAR_CONVERSATIONS_REGION, []);
    expect(buildLimitOps(existing.resolved, 3)).toEqual([
      { op: "set_limit", target: { region_id: uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION) }, limit: 3 },
    ]);
  });
});

describe("workbench catalog order", () => {
  it("anchors ordinary unadopted and protected entries through a local move", () => {
    for (const pair of [[NAV_THEME, NAV_FULLSCREEN], [NAV_FULLSCREEN, NAV_THEME]]) {
      const { ids, resolved } = resolve(SIDEBAR_HEADER_REGION, [NAV_SEARCH_CHATS, ...pair]);
      expect(ids).toEqual(["core/navigation.switch-assistant", NAV_SEARCH_CHATS, NAV_OPEN_SPLIT, ...pair, "protected/sidebar.collapse"]);
      expect(resolved.items[2].source).toBe("adoptable");
    }
  });

  it("keeps the actual hub anchors and adopts only Pinned when dragging Recent before it", () => {
    const live = [NAV_CONVERSATION_RECENT_SECTION, NAV_CONVERSATION_WAITING_SECTION, NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY];
    const { snapshot, resolved } = resolve(SIDEBAR_CONVERSATIONS_REGION, live);
    expect(resolved.liveEntryIds).toEqual(live);
    const { order, adoptable } = reorderableOrderOf(resolved);
    expect(order.filter((id) => !adoptable.includes(id))).toEqual([
      NAV_CONVERSATION_CREATE, NAV_CONVERSATION_DISPLAY, NAV_CONVERSATION_RECENT_SECTION, NAV_CONVERSATION_WAITING_SECTION,
    ]);
    const recent = uIPlacementID(NAV_CONVERSATION_RECENT_SECTION);
    const pinned = uIPlacementID(NAV_CONVERSATION_PINNED_SECTION);
    const edits = buildAdoptAndReorderOps(snapshot, uIPlacementRegionID(SIDEBAR_CONVERSATIONS_REGION), order, adoptable, recent, pinned);
    expect(edits).toMatchObject([
      { op: "adopt_recommendation", confirmed: [{ target: { id: pinned } }] },
      { op: "move_before", target: { id: pinned }, before_id: NAV_CONVERSATION_WAITING_SECTION },
    ]);
  });

  it.each([
    ["core/navigation.sidebar-hover-card", "core/navigation.hover-preview", "core/navigation.hover-activity", "core/navigation.hover-todo"],
    ["core/usage.popover", "core/usage.pinned-bar", "core/usage.refresh", "core/usage.scale-toggle"],
    ["core/conversation.task-tray", "core/conversation.task-tray-bar", "core/conversation.task-tray-needs", "core/conversation.task-tray-review"],
    ["core/message.process-blocks", "core/message.background-activity", "core/message.thinking-block", "core/message.turn-changes"],
  ])("only permutes the independently ordered controls of %s", (region, fixed, first, last) => {
    const { ids, resolved } = resolve(region, [last, fixed, first]);
    expect(ids).toEqual(resolved.region.items.map(({ id }) => id === first ? last : id === last ? first : id));
    if (region === "core/message.process-blocks") {
      expect(reorderableOrderOf(resolved).order).not.toContain(fixed);
    }
  });
});

describe("released action bindings in Interface layout", () => {
  it.each([messageMorePlacementBinding, sidebarAgentsPlacementBinding, tasksDetailToolbarPlacementBinding])(
    "covers every runtime binding and keeps its recommended default in $region",
    ({ region, entries }) => {
      const { resolved, snapshot } = resolve(region, []);
      const items = resolved.region.items.filter(item => !item.hostProtected);
      expect(Object.fromEntries(items.map(item => [item.id, item.defaultVisibility]))).toEqual(
        Object.fromEntries(Object.entries(entries).map(([id, binding]) => [
          id, typeof binding === "string" ? binding : binding.defaultVisibility,
        ])),
      );
      const scope = uIPlacementScope("web:regular");
      const releasedEntries = WEB_UI_PLACEMENTS_RELEASED[region]?.["web:regular"]?.entries ?? [];
      const releasedById = new Map(releasedEntries.map((entry) => [entry.id, entry]));
      const released = items.flatMap((item) => {
        const gen = releasedById.get(item.id);
        const expected = gen && !gen.mounts ? gen.visibility : item.releasedVisibility;
        return expected && expected !== item.defaultVisibility ? [{ item, expected }] : [];
      });
      expect(released.length).toBeGreaterThan(0);
      const bucket: UIPlacementBucket = {
        region_id: uIPlacementRegionID(region), scope,
        entries: released.map(({ item }) => ({ id: uIPlacementID(item.id), visibility: "hidden", binding: { hosts: ["web"] } })),
      };
      snapshot.recommendation.baseline = [bucket];
      for (const state of [undefined, snapshot]) {
        const rows = resolveWorkbenchRegion(resolved.region, state, scope, "regular").items;
        for (const { item, expected } of released) {
          expect(rows.find(row => row.item.id === item.id)).toMatchObject({
            source: state ? "adoptable" : "bundled", visibility: expected,
          });
        }
      }
      snapshot.effective = [bucket];
      const rows = resolveWorkbenchRegion(resolved.region, snapshot, scope, "regular").items;
      for (const { item } of released) {
        expect(rows.find(row => row.item.id === item.id)).toMatchObject({ source: "live", visibility: "hidden" });
      }
    },
  );

  it("keeps a released tool in More when its first edit is a reorder", () => {
    const scope = uIPlacementScope("web:regular");
    const region = uIPlacementRegionID("core/tasks.detail-toolbar");
    const tool = uIPlacementID("core/tasks.split");
    const refresh = uIPlacementID("core/tasks.refresh");
    const { snapshot } = resolve(region, [refresh]);
    // Server recommendation for core/tasks.split is hidden while web:regular ships it in More.
    snapshot.recommendation.baseline[0]!.entries = snapshot.recommendation.baseline[0]!.entries!.map((entry) =>
      entry.id === tool ? { ...entry, visibility: "hidden" } : entry,
    );
    const regionDef = WORKBENCH_REGIONS.find((r) => r.id === region)!;
    const resolved = resolveWorkbenchRegion(regionDef, snapshot, scope, "regular");
    const { visibilityById } = reorderableOrderOf(resolved);
    expect(visibilityById.get(tool)).toBe("more");

    const ops = buildAdoptAndReorderOps(snapshot, region, [tool, refresh], [tool], tool, refresh, "after", scope, visibilityById);
    expect(ops.slice(0, 2)).toMatchObject([
      { op: "adopt_recommendation", confirmed: [{ target: { id: tool } }] },
      { op: "set_visibility", target: { id: tool }, visibility: "more" },
    ]);
  });

  it("preserves web:compact shipped pinned visibility when reordering unadopted header controls whose recommendation is More", () => {
    const compactScope = uIPlacementScope("web:compact");
    const regionId = uIPlacementRegionID("core/conversation.header");
    const regionDef = WORKBENCH_REGIONS.find((r) => r.id === regionId)!;
    const tasksId = uIPlacementID("core/conversation.tasks");
    const shareId = uIPlacementID("core/conversation.share");
    const compactPinnedIds = [
      uIPlacementID("core/conversation.session-overview"),
      uIPlacementID("core/conversation.new-chat"),
      uIPlacementID("core/conversation.locate-in-sidebar"),
    ];

    const liveEntries = [{ id: tasksId, visibility: "pinned" as const, binding: { hosts: ["web"] } }];
    const recEntries = [
      ...liveEntries,
      ...compactPinnedIds.map((id) => ({ id, visibility: "more" as const, binding: { hosts: ["web"] } })),
      { id: shareId, visibility: "more" as const, binding: { hosts: ["web"] } },
    ];
    const snapshot: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"),
        baseline: [{ region_id: regionId, scope: compactScope, entries: liveEntries }],
        overrides: [],
      },
      recommendation: {
        digest: "compact-rec",
        baseline: [{ region_id: regionId, scope: compactScope, entries: recEntries }],
      },
      effective: [{ region_id: regionId, scope: compactScope, entries: liveEntries }],
    };

    const compactResolved = resolveWorkbenchRegion(regionDef, snapshot, compactScope, "compact");
    const compactOrder = reorderableOrderOf(compactResolved);
    // In compact viewport, session-overview and new-chat are shown; locate-in-sidebar is regular-form-factor only,
    // so it appears when editing web:compact with a regular preview viewport.
    const regularPreviewResolved = resolveWorkbenchRegion(regionDef, snapshot, compactScope, "regular");
    const regularPreviewOrder = reorderableOrderOf(regularPreviewResolved);

    const cases = [
      { id: compactPinnedIds[0]!, resolved: compactOrder, formFactor: "compact" as const },
      { id: compactPinnedIds[1]!, resolved: compactOrder, formFactor: "compact" as const },
      { id: compactPinnedIds[2]!, resolved: regularPreviewOrder, formFactor: "regular" as const },
    ];

    // Reordering each of the three shipped-pinned controls must preserve visibility="pinned" rather than dropping to "more".
    for (const { id, resolved: { order, adoptable, visibilityById }, formFactor } of cases) {
      expect(visibilityById.get(id)).toBe("pinned");
      const ops = buildAdoptAndReorderOps(snapshot, regionId, order, adoptable, id, tasksId, "before", compactScope, visibilityById);
      expect(ops).toEqual(
        expect.arrayContaining([
          expect.objectContaining({ op: "adopt_recommendation", confirmed: [{ target: { region_id: regionId, id }, leaf: "binding" }] }),
          { op: "set_visibility", target: { region_id: regionId, id }, visibility: "pinned" },
        ]),
      );
      const after = applyOptimisticPlacementEdits(snapshot, compactScope, ops);
      const afterResolved = resolveWorkbenchRegion(regionDef, after, compactScope, formFactor);
      expect(afterResolved.items.find((row) => row.item.id === id)?.visibility).toBe("pinned");
    }

    // When current displayed visibility already matches the recommendation (share: more -> more), omit redundant set_visibility.
    expect(compactOrder.visibilityById.get(shareId)).toBe("more");
    const shareOps = buildAdoptAndReorderOps(
      snapshot,
      regionId,
      compactOrder.order,
      compactOrder.adoptable,
      shareId,
      tasksId,
      "before",
      compactScope,
      compactOrder.visibilityById,
    );
    expect(shareOps.some((op) => op.op === "set_visibility")).toBe(false);
  });

  it("preserves displayed visibility when reordering controls with dormant stored visibility across baseline/overrides and current/ancestor scopes, while omitting set_visibility when none is stored", () => {
    const scope = uIPlacementScope("web:regular");
    const headerRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/conversation.header")!;
    const regionId = uIPlacementRegionID(headerRegion.id);
    const ids = headerRegion.items.filter((i) => !i.hostProtected).map((i) => uIPlacementID(i.id));
    const released = resolveWorkbenchRegion(headerRegion, undefined, scope, "regular");
    const recEntries = ids.map((id) => ({
      id,
      visibility: released.items.find((r) => r.item.id === id)?.visibility ?? ("pinned" as const),
      binding: { hosts: ["web"] },
    }));
    const recBucket: UIPlacementBucket = { region_id: regionId, scope, entries: recEntries };

    const makeSnapshot = (
      baseline: UIPlacementBucket[],
      overrides: UIPlacementBucket[],
    ): PublicPlacements => {
      const layout = {
        owner: { kind: "hub_public" as const, hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"),
        baseline,
        overrides,
      };
      const recommendation = { digest: "d-dormant", baseline: [recBucket] };
      return {
        layout,
        recommendation,
        effective: projectUIPlacements(layout, recommendation, scope),
      };
    };

    // Mirrors server `uiplacements/edit.go` binding adoption: preserves any already-stored baseline visibility
    // rather than overwriting it with recommendation visibility, then applies `set_visibility` to overrides at `scope`.
    const applyServerReorderBatch = (snap: PublicPlacements, ops: readonly UIPlacementEdit[]): PublicPlacements => {
      const nextLayout = structuredClone(snap.layout);
      const putEntry = (
        layer: "baseline" | "overrides",
        id: ReturnType<typeof uIPlacementID>,
        patch: { binding?: { hosts: string[] }; visibility?: "pinned" | "more" | "hidden" },
      ) => {
        let bucket = nextLayout[layer].find((b) => b.scope === scope && b.region_id === regionId);
        if (!bucket) {
          bucket = { region_id: regionId, scope, entries: [] };
          nextLayout[layer].push(bucket);
        }
        bucket.entries ??= [];
        let entry = bucket.entries.find((e) => e.id === id);
        if (!entry) {
          entry = { id };
          bucket.entries.push(entry);
        }
        Object.assign(entry, patch);
      };

      for (const op of ops) {
        if (op.op === "adopt_recommendation") {
          for (const confirmed of op.confirmed) {
            if (confirmed.leaf !== "binding" || !confirmed.target.id) continue;
            const rec = recEntries.find((e) => e.id === confirmed.target.id);
            const hasBaselineVis = nextLayout.baseline.some(
              (b) => b.region_id === regionId && b.entries?.some((e) => e.id === confirmed.target.id && e.visibility),
            );
            putEntry(
              "baseline",
              confirmed.target.id,
              hasBaselineVis ? { binding: rec?.binding } : { binding: rec?.binding, visibility: rec?.visibility },
            );
          }
        } else if (op.op === "set_visibility" && op.target.id) {
          putEntry("overrides", op.target.id, { visibility: op.visibility });
        }
      }
      return {
        ...snap,
        layout: nextLayout,
        effective: projectUIPlacements(nextLayout, snap.recommendation, scope),
      };
    };

    // 1. Dormant visibility stored in baseline or overrides at current scope (`web:regular`) or ancestor scopes
    // (`regular`, `global`) must NOT change what the user sees when reordering, even though recommendation === displayed.
    for (const layer of ["baseline", "overrides"] as const) {
      for (const storedScope of ["web:regular", "regular", "global"] as const) {
        for (const dormantVis of ["hidden", "more", "pinned"] as const) {
          const dormantBucket: UIPlacementBucket = {
            region_id: regionId,
            scope: uIPlacementScope(storedScope),
            entries: ids.map((id) => ({ id, visibility: dormantVis })),
          };
          const snap = makeSnapshot(
            layer === "baseline" ? [dormantBucket] : [],
            layer === "overrides" ? [dormantBucket] : [],
          );
          const before = resolveWorkbenchRegion(headerRegion, snap, scope, "regular");
          const { order, adoptable, visibilityById } = reorderableOrderOf(before);
          expect(order.length).toBeGreaterThanOrEqual(2);
          const ops = buildAdoptAndReorderOps(
            snap,
            regionId,
            order,
            adoptable,
            order[0]!,
            order[1]!,
            "after",
            scope,
            visibilityById,
          );
          const after = resolveWorkbenchRegion(headerRegion, applyServerReorderBatch(snap, ops), scope, "regular");
          for (const row of before.items) {
            const nextRow = after.items.find((r) => r.item.id === row.item.id);
            expect(
              nextRow?.visibility,
              `${layer}@${storedScope}=${dormantVis} changed ${row.item.id}: ${row.visibility} -> ${nextRow?.visibility}`,
            ).toBe(row.visibility);
          }
        }
      }
    }

    // 2. When NO applicable layer stores a visibility (including when only an unrelated sibling scope like `web:compact`
    // has a dormant visibility) and recommendation visibility matches displayed visibility, do NOT emit redundant set_visibility.
    const cleanSnap = makeSnapshot([], []);
    const cleanBefore = resolveWorkbenchRegion(headerRegion, cleanSnap, scope, "regular");
    const cleanOrder = reorderableOrderOf(cleanBefore);
    const cleanOps = buildAdoptAndReorderOps(
      cleanSnap,
      regionId,
      cleanOrder.order,
      cleanOrder.adoptable,
      cleanOrder.order[0]!,
      cleanOrder.order[1]!,
      "after",
      scope,
      cleanOrder.visibilityById,
    );
    expect(cleanOps.some((op) => op.op === "set_visibility")).toBe(false);

    const siblingSnap = makeSnapshot(
      [],
      [{ region_id: regionId, scope: uIPlacementScope("web:compact"), entries: ids.map((id) => ({ id, visibility: "hidden" })) }],
    );
    const siblingBefore = resolveWorkbenchRegion(headerRegion, siblingSnap, scope, "regular");
    const siblingOrder = reorderableOrderOf(siblingBefore);
    const siblingOps = buildAdoptAndReorderOps(
      siblingSnap,
      regionId,
      siblingOrder.order,
      siblingOrder.adoptable,
      siblingOrder.order[0]!,
      siblingOrder.order[1]!,
      "after",
      scope,
      siblingOrder.visibilityById,
    );
    expect(siblingOps.some((op) => op.op === "set_visibility")).toBe(false);
  });

  it("exposes core/agents.launch-bar in WORKBENCH_REGIONS aligned with agentsLaunchBarPlacementBinding", () => {
    const region = WORKBENCH_REGIONS.find((r) => r.id === agentsLaunchBarPlacementBinding.region);
    expect(region).toBeDefined();
    expect(region?.scene).toBe("new_agent");
    expect(region?.clients).toEqual(["web"]);
    const catalogDefaults = Object.fromEntries(region!.items.map((item) => [item.id, item.defaultVisibility]));
    expect(catalogDefaults).toEqual(agentsLaunchBarPlacementBinding.entries);
  });

  it("exposes core/tasks.direction-okr in WORKBENCH_REGIONS aligned with tasksDirectionOkrPlacementBinding", () => {
    const region = WORKBENCH_REGIONS.find((r) => r.id === tasksDirectionOkrPlacementBinding.region);
    expect(region).toBeDefined();
    expect(region?.scene).toBe("tasks");
    expect(region?.clients).toEqual(["web"]);
    const catalogDefaults = Object.fromEntries(region!.items.map((item) => [item.id, item.defaultVisibility]));
    expect(catalogDefaults).toEqual(
      Object.fromEntries(
        Object.entries(tasksDirectionOkrPlacementBinding.entries).map(([id, b]) => [id, b.defaultVisibility]),
      ),
    );
  });

  it("drops stale server resolved during optimistic preview so edits appear immediately, then switches back on reread", () => {
    const scope = uIPlacementScope("web:regular");
    const regionId = uIPlacementRegionID("core/conversation.header");
    const tasksId = uIPlacementID("core/conversation.tasks");
    const filesId = uIPlacementID("core/conversation.files");
    const baseEntries = [
      { id: tasksId, visibility: "pinned" as const, binding: { hosts: ["web"] } },
      { id: filesId, visibility: "more" as const, binding: { hosts: ["web"] } },
    ];
    const spec = releasedSpecFromDefaults(regionId, "overflow", [tasksId, filesId], {
      [tasksId]: "pinned",
      [filesId]: "more",
    });

    const beforeWrite: PublicPlacements = {
      layout: {
        owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
        revision: uIPlacementRevision("r1"),
        baseline: [{ scope: uIPlacementScope("global"), region_id: regionId, entries: baseEntries }],
        overrides: [],
      },
      recommendation: {
        digest: "d1",
        baseline: [{ scope: uIPlacementScope("global"), region_id: regionId, entries: baseEntries }],
      },
      effective: [{ scope, region_id: regionId, entries: baseEntries }],
      resolved: [
        {
          scope,
          region_id: regionId,
          count_rule: "overflow",
          entries: [
            { id: tasksId, visibility: "pinned", source: "adopted" },
            { id: filesId, visibility: "more", source: "adopted" },
          ],
        },
      ],
    };

    // Before write: resolveRegionPlacements consumes the authoritative server resolved bucket.
    expect(resolveRegionPlacements(beforeWrite, "regular", spec)).toMatchObject({
      fromServerResolved: true,
      visibility: { [tasksId]: "pinned", [filesId]: "more" },
    });

    // Optimistic preview strips stale `resolved` so the user's hide edit is visible immediately via local merge.
    const preview = applyOptimisticPlacementEdits(beforeWrite, scope, [
      { op: "set_visibility", target: { region_id: regionId, id: tasksId }, visibility: "hidden" },
    ]);
    expect(preview.resolved).toBeUndefined();
    expect(resolveRegionPlacements(preview, "regular", spec)).toMatchObject({
      fromServerResolved: false,
      visibility: { [tasksId]: "hidden", [filesId]: "more" },
    });

    // After canonical GET reread returns fresh server `resolved`, resolveRegionPlacements switches back to the server result.
    const afterReread: PublicPlacements = {
      ...preview,
      layout: { ...preview.layout, revision: uIPlacementRevision("r2") },
      resolved: [
        {
          scope,
          region_id: regionId,
          count_rule: "overflow",
          entries: [
            { id: tasksId, visibility: "hidden", source: "override" },
            { id: filesId, visibility: "more", source: "adopted" },
          ],
        },
      ],
    };
    expect(resolveRegionPlacements(afterReread, "regular", spec)).toMatchObject({
      fromServerResolved: true,
      visibility: { [tasksId]: "hidden", [filesId]: "more" },
    });
  });
});

describe("unadopted Web workbench visibility matches WEB_UI_PLACEMENTS_RELEASED", () => {
  // Explicit allowlists — every newly added Web region/control is checked against
  // WEB_UI_PLACEMENTS_RELEASED by default unless explicitly justified here.
  const NON_UI_PLACEMENTS_WEB_REGIONS = new Set<string>([
    "core/navigation.sidebar-pages",
    "core/overview.cards-and-sections",
  ]);
  // core/message.more declares top-level visibility "hidden" with per-mount defaults in
  // WEB_UI_PLACEMENTS_RELEASED (`mounts.desktop` / `mounts.context` / `mounts.side`);
  // the workbench shows the in-mount shipped defaults.
  const MOUNT_SCOPED_EXCEPTIONS: Readonly<Record<string, Readonly<Record<"regular" | "compact", "pinned" | "more" | "hidden">>>> = {
    "core/message.read-side-threads": { regular: "more", compact: "more" },
    "core/message.send-to-parent": { regular: "pinned", compact: "more" },
    "core/message.promote-side-question": { regular: "pinned", compact: "hidden" },
    "core/message.publish-review": { regular: "more", compact: "more" },
    "core/message.pick-for-forward": { regular: "more", compact: "more" },
  };

  it("matches WEB_UI_PLACEMENTS_RELEASED across every Web region and form factor (empty layout, with and without recommendation)", () => {
    const webRegions = WORKBENCH_REGIONS.filter((region) => region.clients.includes("web"));
    const nonPlacementIds = webRegions.filter((region) => region.owner !== "ui_placements").map((r) => r.id).sort();
    expect(nonPlacementIds).toEqual([...NON_UI_PLACEMENTS_WEB_REGIONS].sort());

    const placementRegions = webRegions.filter((region) => region.owner === "ui_placements");
    const observedMountExceptions = new Set<string>();

    for (const formFactor of ["regular", "compact"] as const) {
      const scopeKey = formFactor === "compact" ? "web:compact" : "web:regular";
      const scope = uIPlacementScope(scopeKey);
      const recBuckets = new Map<string, UIPlacementBucket>();
      for (const region of placementRegions) {
        for (const item of region.items) {
          if (item.hostProtected) continue;
          if (item.formFactors && !item.formFactors.includes(formFactor)) continue;
          const targetRid = item.targetRegionId ?? region.id;
          let bucket = recBuckets.get(targetRid);
          if (!bucket) {
            bucket = { region_id: uIPlacementRegionID(targetRid), scope, entries: [] };
            recBuckets.set(targetRid, bucket);
          }
          // Mirror real server recommendations (where compact header session-overview/new-chat and
          // file preview publish-review/reload/history recommend "more" while shipped released differs).
          const recVis = (formFactor === "compact" && item.compactVisibility)
            ? item.compactVisibility
            : item.defaultVisibility;
          bucket.entries!.push({
            id: uIPlacementID(item.id),
            visibility: recVis,
            binding: { hosts: ["web"] },
          });
        }
      }
      const emptyLayoutWithRec: PublicPlacements = {
        layout: {
          owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
          revision: uIPlacementRevision("empty"),
          baseline: [],
          overrides: [],
        },
        recommendation: { digest: "real-rec", baseline: [...recBuckets.values()] },
        effective: [],
      };

      for (const snapshot of [undefined, emptyLayoutWithRec]) {
        const mode = snapshot ? "adoptable-with-rec" : "bundled-no-snapshot";
        for (const region of placementRegions) {
          const resolved = resolveWorkbenchRegion(region, snapshot, scope, formFactor);
          for (const row of resolved.items) {
            if (row.item.hostProtected) continue;
            const targetRid = row.item.targetRegionId ?? region.id;
            const genEntry =
              WEB_UI_PLACEMENTS_RELEASED[targetRid]?.[scopeKey]?.entries.find(
                (entry) => entry.id === row.item.id,
              ) ??
              (targetRid === "core/composer.actions"
                ? WEB_UI_PLACEMENTS_RELEASED["core/composer.status-bar"]?.[scopeKey]?.entries.find(
                    (entry) => entry.id === row.item.id,
                  )
                : undefined);
            expect(genEntry, `missing WEB_UI_PLACEMENTS_RELEASED entry for ${targetRid}/${row.item.id}@${scopeKey}`).toBeDefined();
            if (genEntry!.mounts) {
              expect(
                row.item.id in MOUNT_SCOPED_EXCEPTIONS,
                `unlisted mount-scoped entry ${targetRid}/${row.item.id}`,
              ).toBe(true);
              observedMountExceptions.add(row.item.id);
              expect(row.visibility, `${mode} ${region.id}/${row.item.id}@${scopeKey}`).toBe(
                MOUNT_SCOPED_EXCEPTIONS[row.item.id]![formFactor],
              );
              continue;
            }
            expect(row.visibility, `${mode} ${region.id}/${row.item.id}@${scopeKey}`).toBe(genEntry!.visibility);
          }
        }
      }
    }

    expect([...observedMountExceptions].sort()).toEqual(Object.keys(MOUNT_SCOPED_EXCEPTIONS).sort());
  });

  it("keeps native scope display defaults unchanged for multi-client regions", () => {
    const header = WORKBENCH_REGIONS.find((r) => r.id === "core/conversation.header")!;
    const iosCompact = resolveWorkbenchRegion(header, undefined, uIPlacementScope("ios:compact"), "compact");
    expect(iosCompact.items.find((r) => r.item.id === "core/conversation.session-overview")?.visibility).toBe("more");
    expect(iosCompact.items.find((r) => r.item.id === "core/conversation.new-chat")?.visibility).toBe("more");
    const webCompact = resolveWorkbenchRegion(header, undefined, uIPlacementScope("web:compact"), "compact");
    expect(webCompact.items.find((r) => r.item.id === "core/conversation.session-overview")?.visibility).toBe("pinned");
    expect(webCompact.items.find((r) => r.item.id === "core/conversation.new-chat")?.visibility).toBe("pinned");
  });
});
