import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import {
  uIPlacementEntryVariantID, uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision,
  uIPlacementScope, uIPlacementSlotID, type UIPlacementBucket, type UIPlacementEntry,
  type UIPlacementResolvedBucket, type UIPlacementResolvedEntry, type UIPlacementResolvedSource, type UIPlacementVisibility,
} from "../../../lib/ui-placements-wire";
import { COMPOSER_ACTIONS_ENTRY_IDS, COMPOSER_ACTIONS_REGION } from "../composer-actions-placements";
import { projectComposerDraftTools } from "../composer-draft-placements";
import { COMPOSER_STATUS_BAR_REGION } from "../composer-status-bar-placements";
import { resolveComposerLayout, type ComposerEntry, type ComposerScene } from "./resolve";

const regular = uIPlacementScope("web:regular");
const actionIds = ["model", "context-meter", "permission-mode"];
const statusIds = ["status-quota", "status-source", "status-workspace"];
const entry = (name: string): UIPlacementEntry => ({
  id: uIPlacementID(`core/composer.${name}`), binding: { hosts: ["web"] }, visibility: "pinned",
});
const names = (entries: readonly ComposerEntry[]) => entries.map(({ id }) => id.replace("core/composer.", ""));

function snapshot(actions: boolean, status: boolean): PublicPlacements {
  const baseline: UIPlacementBucket[] = [];
  if (actions) baseline.push({ scope: regular, region_id: COMPOSER_ACTIONS_REGION, entries: actionIds.map(entry) });
  if (status) baseline.push({ scope: regular, region_id: uIPlacementRegionID(COMPOSER_STATUS_BAR_REGION), entries: statusIds.map(entry) });
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("first"), baseline, overrides: [],
    },
    recommendation: { digest: "catalog", baseline },
  };
}

describe("ComposerLayoutPlan", () => {
  it("requires a pinned draft tool for this Web layout, even when the hub recommends it", () => {
    const base = snapshot(false, false);
    const tools = {
      scope: regular, region_id: uIPlacementRegionID("core/composer.draft-tools"),
      entries: [entry("draft-preview")],
    };
    base.recommendation.baseline = [tools];
    const visible = (snapshot: PublicPlacements | undefined, factor: "regular" | "compact" = "regular") =>
      projectComposerDraftTools(resolveComposerLayout(snapshot, factor, "assistant").draftTools).showPreview;
    expect(visible(undefined)).toBe(false);
    expect(visible(base)).toBe(false);
    const enabled = { ...base, effective: [tools] };
    expect(visible(enabled)).toBe(true);
    expect(visible(enabled, "compact")).toBe(false);
    for (const setting of [
      { ...entry("draft-preview"), visibility: "hidden" as const },
      { ...entry("draft-preview"), binding: { hosts: ["ios"] } },
      { ...entry("draft-preview"), binding: undefined },
    ]) expect(visible({ ...base, effective: [{ ...tools, entries: [setting] }] })).toBe(false);
  });

  it("legacy non-unified mode applies the status limit only to historical status controls, including explicit zero", () => {
    const base = snapshot(true, true);
    const withLimit = (limit: number) => ({
      ...base,
      layout: {
        ...base.layout,
        baseline: base.layout.baseline.map((bucket) =>
          bucket.region_id === COMPOSER_STATUS_BAR_REGION ? { ...bucket, limit } : bucket),
      },
    });
    const capped = resolveComposerLayout(withLimit(1), "regular");
    expect(names(capped.bottomBar.filter(({ id }) => statusIds.includes(id.replace("core/composer.", ""))))).toHaveLength(1);
    expect(names(capped.overflow.filter(({ id }) => statusIds.includes(id.replace("core/composer.", ""))))).toHaveLength(2);

    const zero = resolveComposerLayout(withLimit(0), "regular");
    expect(zero.bottomBar.some(({ id }) => statusIds.includes(id.replace("core/composer.", "")))).toBe(false);
    expect(names(zero.overflow)).toEqual(expect.arrayContaining(statusIds));

    // No limit keeps all adopted status controls in the bottom bar.
    expect(names(resolveComposerLayout(base, "regular").bottomBar)).toEqual(expect.arrayContaining(statusIds));
  });

  it("unified mode applies the actions limit to every merged composer item, including explicit zero", () => {
    const base = snapshot(true, true);
    const mergedIds = [...statusIds, ...actionIds];
    const unified = (limit: number) => ({
      ...base,
      effective: [{
        scope: regular, region_id: COMPOSER_ACTIONS_REGION,
        entries: mergedIds.map(entry), limit,
      }],
    });

    const capped = resolveComposerLayout(unified(2), "regular");
    expect([...capped.inComposer, ...capped.bottomBar]).toHaveLength(2);
    expect(names(capped.overflow).filter((id) => mergedIds.includes(id))).toHaveLength(mergedIds.length - 2);

    const zero = resolveComposerLayout(unified(0), "regular");
    expect(zero.inComposer).toEqual([]);
    expect(zero.bottomBar).toEqual([]);
    expect(names(zero.overflow)).toEqual(expect.arrayContaining(mergedIds));
  });
  it.each([[false, false], [true, false], [false, true], [true, true]])(
    "keeps both scenes in place on upgrade and variant-only edits (actions: %s, status: %s)", (actions, status) => {
      const legacy = snapshot(actions, status);
      const ids = [...(status ? statusIds : []), ...(actions ? actionIds : [])];
      const upgraded = { ...legacy, effective: [{ scope: regular, region_id: COMPOSER_ACTIONS_REGION, entries: ids.map(entry) }] };
      for (const scene of ["agent", "assistant"] as const) {
        const original = resolveComposerLayout(legacy, "regular", scene);
        expect(names(original.bottomBar)).toEqual(scene === "assistant" ? ["status-source", "context-meter"] : status
          ? [...statusIds, "context-meter"] : ["status-workspace", "context-meter", "status-source", "status-quota"]);
        expect(resolveComposerLayout(upgraded, "regular", scene)).toEqual(original);
        const changed = { ...upgraded, effective: upgraded.effective.map((bucket) => ({ ...bucket,
          entries: bucket.entries.map((item) => ({ ...item, variant: uIPlacementEntryVariantID(item.id.endsWith("context-meter") ? "ring" : "compact") })),
        })) };
        const edited = resolveComposerLayout(changed, "regular", scene);
        expect(names(edited.bottomBar)).toEqual(names(original.bottomBar));
        expect(names(edited.inComposer)).toEqual(names(original.inComposer));
      }
    },
  );

  it.each(["compact", "regular"] as const)("appends the hidden follow-up control without shifting partial %s layouts", (factor) => {
    const followUp = { ...entry("follow-up-mode"), visibility: "hidden" as const };
    expect(COMPOSER_ACTIONS_ENTRY_IDS.at(-1)).toBe(followUp.id);
    for (const scene of ["agent", "assistant", "standalone"] as const) {
      for (const saved of [[], ["model"], ["permission-mode", "model"], ["model", "open-attachments", "context-meter"]]) {
        const project = (entries: UIPlacementEntry[]) => resolveComposerLayout({
          ...snapshot(false, false),
          effective: [{ scope: uIPlacementScope(`web:${factor}`), region_id: COMPOSER_ACTIONS_REGION, entries }],
        }, factor, scene);
        const entries = saved.map(entry);
        const original = project(entries);
        expect(project([...entries, followUp])).toEqual(original);
        if (saved.length < 2) {
          expect(names(original.inComposer)).toEqual(["open-attachments", "model", "module/voice/dictation", "permission-mode"]);
        }
      }
    }
  });

  it("uses the scoped effective interleaving, retains hidden slots and ignores missing Web bindings", () => {
    const source = snapshot(true, true);
    const bottom = uIPlacementSlotID("bottom-bar");
    const inside = uIPlacementSlotID("in-composer");
    source.effective = [
      { scope: uIPlacementScope("web:compact"), region_id: COMPOSER_ACTIONS_REGION,
        entries: [{ ...entry("status-quota"), binding: { hosts: ["ios"] } }, entry("context-meter")] },
      { scope: regular, region_id: COMPOSER_ACTIONS_REGION, entries: [
        { ...entry("permission-mode"), slot: bottom }, { ...entry("status-source"), slot: inside },
        { ...entry("context-meter"), slot: inside, variant: uIPlacementEntryVariantID("ring") },
        { ...entry("status-quota"), slot: bottom, visibility: "more" },
        { ...entry("status-workspace"), slot: inside, visibility: "hidden" }, { ...entry("model"), slot: bottom },
      ] },
    ];
    const plan = resolveComposerLayout(source, "regular");
    expect(names(plan.bottomBar)).toEqual(["permission-mode", "model"]);
    expect(names(plan.inComposer).filter((name) => name.startsWith("status-") || name === "context-meter")).toEqual(["status-source", "context-meter"]);
    expect(plan.variants["core/composer.context-meter"]).toBe("ring");
    expect(names(plan.overflow)).toContain("status-quota");
    expect(plan.hidden).toMatchObject([
      { id: "core/composer.status-workspace", slot: "in-composer-right" },
      { id: "core/composer.follow-up-mode", slot: "in-composer-right" },
    ]);
    expect(names(resolveComposerLayout(source, "regular", "standalone").inComposer)).toEqual(expect.arrayContaining(["model", "permission-mode"]));
    expect(names(resolveComposerLayout(source, "compact").bottomBar)).toEqual(["status-workspace", "context-meter", "status-source", "status-quota"]);
  });

  it("maps legacy in-composer to canonical left/right slots and honors explicit left/right/bottom-bar ordering", () => {
    const legacyInside = uIPlacementSlotID("in-composer");
    const left = uIPlacementSlotID("in-composer-left");
    const right = uIPlacementSlotID("in-composer-right");
    const bottom = uIPlacementSlotID("bottom-bar");
    const source = snapshot(true, true);
    source.effective = [{
      scope: regular,
      region_id: COMPOSER_ACTIONS_REGION,
      entries: [
        { ...entry("open-attachments"), slot: legacyInside },
        { ...entry("permission-mode"), slot: legacyInside },
        { ...entry("model"), slot: legacyInside },
        { id: uIPlacementID("module/voice/dictation"), binding: { hosts: ["web"] }, visibility: "pinned", slot: legacyInside },
        { ...entry("context-meter"), slot: legacyInside },
      ],
    }];
    const legacyPlan = resolveComposerLayout(source, "regular");
    expect(names(legacyPlan.inComposerLeft)).toEqual(["open-attachments", "permission-mode"]);
    expect(names(legacyPlan.inComposerRight)).toEqual(["model", "module/voice/call", "module/voice/dictation", "context-meter"]);

    // Explicit cross-side placement: move model + status-source to left, permission-mode to right, voice/call to left.
    source.effective = [
      {
        scope: regular,
        region_id: COMPOSER_ACTIONS_REGION,
        entries: [
          { ...entry("model"), slot: left },
          { ...entry("open-attachments"), slot: left },
          { ...entry("status-source"), slot: left },
          { ...entry("permission-mode"), slot: right },
          { ...entry("context-meter"), slot: bottom },
        ],
      },
      {
        scope: regular,
        region_id: uIPlacementRegionID("core/composer.trailing-actions"),
        entries: [{ id: uIPlacementID("module/voice/call"), binding: { hosts: ["web"] }, visibility: "pinned", slot: left }],
      },
    ];
    const explicitPlan = resolveComposerLayout(source, "regular");
    expect(names(explicitPlan.inComposerLeft)).toEqual(["model", "open-attachments", "status-source", "module/voice/call"]);
    expect(names(explicitPlan.inComposerRight)).toEqual(["module/voice/dictation", "permission-mode"]);
    expect(names(explicitPlan.bottomBar)).toContain("context-meter");

    // Moving module/voice/call to bottom-bar places it in bottomBar and keeps inComposerLeft/Right clean.
    source.effective[1]!.entries![0]!.slot = bottom;
    const callBottom = resolveComposerLayout(source, "regular");
    expect(callBottom.bottomBar.some(({ id, slot }) => id === "module/voice/call" && slot === "bottom-bar")).toBe(true);
    expect(callBottom.inComposerLeft.some(({ id }) => id === "module/voice/call")).toBe(false);
    expect(callBottom.inComposerRight.some(({ id }) => id === "module/voice/call")).toBe(false);
  });

  it("skips assistant-hidden workspace and quota status entries before spending the shared limit", () => {
    const base = snapshot(true, true);
    base.effective = [{
      scope: regular,
      region_id: COMPOSER_ACTIONS_REGION,
      limit: 2,
      entries: [
        entry("status-workspace"),
        entry("status-quota"),
        entry("status-source"),
        entry("open-attachments"),
        entry("model"),
      ],
    }];
    const plan = resolveComposerLayout(base, "regular", "assistant");
    // Workspace and quota are skipped in assistant scene without consuming the limit of 2,
    // so status-source + open-attachments both stay pinned (2 visible items, not 0).
    expect([...plan.inComposer, ...plan.bottomBar].map(({ id }) => id)).toEqual([
      "core/composer.open-attachments",
      "core/composer.status-source",
    ]);
    expect(plan.overflow.some(({ id }) => id === "core/composer.model")).toBe(true);
  });
});

describe("ComposerLayoutPlan server resolved parity (#42226)", () => {
  const SCENES: readonly ComposerScene[] = ["agent", "assistant", "standalone"];
  const FACTORS = ["regular", "compact"] as const;

  const effEntry = (
    id: string,
    visibility: UIPlacementVisibility,
    extra?: { slot?: string; variant?: string },
  ): UIPlacementEntry => ({
    id: uIPlacementID(id),
    binding: { hosts: ["web"] },
    visibility,
    ...(extra?.slot ? { slot: uIPlacementSlotID(extra.slot) } : {}),
    ...(extra?.variant ? { variant: uIPlacementEntryVariantID(extra.variant) } : {}),
  });

  const resEntry = (
    id: string,
    visibility: UIPlacementVisibility,
    source: UIPlacementResolvedSource,
    extra?: { slot?: string; variant?: string },
  ): UIPlacementResolvedEntry => ({
    id: uIPlacementID(id),
    visibility,
    source,
    ...(extra?.slot ? { slot: uIPlacementSlotID(extra.slot) } : {}),
    ...(extra?.variant ? { variant: uIPlacementEntryVariantID(extra.variant) } : {}),
  });

  const releasedActionsEntries = (): UIPlacementResolvedEntry[] => [
    resEntry("core/composer.open-attachments", "pinned", "released", { slot: "in-composer-left" }),
    resEntry("core/composer.model", "pinned", "released", { slot: "in-composer-right", variant: "full" }),
    resEntry("module/voice/dictation", "pinned", "released", { slot: "in-composer-right" }),
    resEntry("core/composer.context-meter", "pinned", "released", { slot: "bottom-bar", variant: "bar" }),
    resEntry("core/composer.attach-local", "more", "released", { slot: "in-composer-right" }),
    resEntry("core/composer.attach-plan", "more", "released", { slot: "in-composer-right" }),
    resEntry("core/composer.reference-file", "more", "released", { slot: "in-composer-right" }),
    resEntry("core/composer.reference-session", "more", "released", { slot: "in-composer-right" }),
    resEntry("core/composer.reference-skill", "more", "released", { slot: "in-composer-right" }),
    resEntry("core/composer.permission-mode", "pinned", "released", { slot: "in-composer-left", variant: "label" }),
    resEntry("core/composer.follow-up-mode", "hidden", "released", { slot: "in-composer-right" }),
  ];

  const releasedStatusEntries = (): UIPlacementResolvedEntry[] => [
    resEntry("core/composer.status-source", "pinned", "released", { slot: "bottom-bar", variant: "label" }),
    resEntry("core/composer.status-workspace", "pinned", "released", { slot: "bottom-bar", variant: "workspace-branch" }),
    resEntry("core/composer.status-quota", "pinned", "released", { slot: "bottom-bar", variant: "summary" }),
  ];

  const releasedAuxBuckets = (scope: "web:regular" | "web:compact"): UIPlacementResolvedBucket[] => [
    {
      scope: uIPlacementScope(scope),
      region_id: uIPlacementRegionID("core/composer.draft-tools"),
      count_rule: "none",
      entries: [resEntry("core/composer.draft-preview", "hidden", "released")],
    },
    {
      scope: uIPlacementScope(scope),
      region_id: uIPlacementRegionID("core/composer.trailing-actions"),
      count_rule: "overflow",
      entries: [resEntry("module/voice/call", "pinned", "released", { slot: "in-composer-right" })],
    },
    {
      scope: uIPlacementScope(scope),
      region_id: uIPlacementRegionID("core/composer.attachments-menu"),
      count_rule: "none",
      entries: [
        resEntry("core/composer.reference-role", "more", "released"),
        resEntry("core/composer.reference-workspace", "more", "released"),
        resEntry("core/composer.reference-direction", "more", "released"),
        resEntry("core/composer.reference-repository", "more", "released"),
      ],
    },
  ];

  function makeServerFixture(
    effective: UIPlacementBucket[],
    resolved: UIPlacementResolvedBucket[],
  ): { withoutResolved: PublicPlacements; withResolved: PublicPlacements } {
    const withoutResolved: PublicPlacements = {
      ...snapshot(false, false),
      effective,
    };
    return {
      withoutResolved,
      withResolved: { ...withoutResolved, resolved },
    };
  }

  // Real #42226 fixture 1: completely unadopted (all entries source=released, separate status-bar per width).
  const unadoptedFixture = () => makeServerFixture(
    [],
    (["web:compact", "web:regular"] as const).flatMap((scope): UIPlacementResolvedBucket[] => [
      { scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION), count_rule: "overflow", entries: releasedActionsEntries() },
      { scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(COMPOSER_STATUS_BAR_REGION), count_rule: "overflow", entries: releasedStatusEntries() },
      ...releasedAuxBuckets(scope),
    ]),
  );

  // Real #42226 fixture 2: status bar adopted only on web:regular (merged into actions, no status-bar bucket),
  // partial status adoption (status-source pinned, status-quota hidden, status-workspace released),
  // interleaved with actions, hidden items, and limit: 1; web:compact stays separate & unadopted.
  const oneWidthPartialInterleavedFixture = () => makeServerFixture(
    [
      {
        scope: regular,
        region_id: COMPOSER_ACTIONS_REGION,
        limit: 1,
        entries: [
          effEntry("core/composer.status-source", "pinned", { slot: "bottom-bar" }),
          effEntry("core/composer.open-attachments", "more", { slot: "in-composer-left" }),
          effEntry("core/composer.reference-session", "pinned", { slot: "bottom-bar" }),
          effEntry("core/composer.status-quota", "hidden", { slot: "in-composer-right" }),
          effEntry("core/composer.reference-skill", "pinned", { slot: "in-composer-left" }),
          effEntry("core/composer.attach-local", "hidden"),
          effEntry("core/composer.permission-mode", "more", { slot: "in-composer-left" }),
          effEntry("core/composer.model", "hidden", { slot: "in-composer-right" }),
        ],
      },
    ],
    [
      { scope: uIPlacementScope("web:compact"), region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION), count_rule: "overflow", entries: releasedActionsEntries() },
      { scope: uIPlacementScope("web:compact"), region_id: uIPlacementRegionID(COMPOSER_STATUS_BAR_REGION), count_rule: "overflow", entries: releasedStatusEntries() },
      ...releasedAuxBuckets("web:compact"),
      {
        scope: regular,
        region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION),
        count_rule: "overflow",
        limit: 1,
        entries: [
          resEntry("core/composer.status-source", "pinned", "adopted", { slot: "bottom-bar", variant: "label" }),
          resEntry("core/composer.status-workspace", "pinned", "released", { slot: "bottom-bar", variant: "workspace-branch" }),
          resEntry("core/composer.open-attachments", "more", "override", { slot: "in-composer-left" }),
          resEntry("core/composer.reference-session", "pinned", "override", { slot: "bottom-bar" }),
          resEntry("core/composer.status-quota", "hidden", "adopted", { slot: "in-composer-right", variant: "summary" }),
          resEntry("module/voice/dictation", "pinned", "released", { slot: "in-composer-right" }),
          resEntry("core/composer.context-meter", "pinned", "released", { slot: "bottom-bar", variant: "bar" }),
          resEntry("core/composer.reference-skill", "pinned", "override", { slot: "in-composer-left" }),
          resEntry("core/composer.attach-plan", "more", "released", { slot: "in-composer-right" }),
          resEntry("core/composer.reference-file", "more", "released", { slot: "in-composer-right" }),
          resEntry("core/composer.attach-local", "hidden", "adopted", { slot: "in-composer-right" }),
          resEntry("core/composer.permission-mode", "more", "override", { slot: "in-composer-left", variant: "label" }),
          resEntry("core/composer.model", "hidden", "override", { slot: "in-composer-right", variant: "full" }),
          resEntry("core/composer.follow-up-mode", "hidden", "released", { slot: "in-composer-right" }),
        ],
      },
      ...releasedAuxBuckets("web:regular"),
    ],
  );

  // Real #42226 fixture 3: adopted entries without explicit variant/slot in `effective`,
  // while server `resolved` fills launch defaults (`status-quota` summary, `model` full, `permission-mode` in-composer-left/label).
  const omittedVariantAndSlotFixture = () => makeServerFixture(
    [
      {
        scope: uIPlacementScope("web:compact"),
        region_id: COMPOSER_ACTIONS_REGION,
        entries: [
          effEntry("core/composer.status-source", "hidden", { slot: "bottom-bar" }),
          effEntry("core/composer.status-quota", "hidden"),
          effEntry("core/composer.status-workspace", "pinned", { slot: "in-composer-left" }),
        ],
      },
      {
        scope: regular,
        region_id: COMPOSER_ACTIONS_REGION,
        entries: [
          effEntry("core/composer.status-source", "more", { slot: "bottom-bar" }),
          effEntry("core/composer.status-workspace", "hidden", { slot: "in-composer-right" }),
          effEntry("core/composer.status-quota", "pinned"),
          effEntry("core/composer.reference-session", "more", { slot: "in-composer-left" }),
          effEntry("core/composer.attach-local", "more", { slot: "bottom-bar" }),
          effEntry("core/composer.reference-file", "hidden", { slot: "bottom-bar" }),
          effEntry("module/voice/dictation", "more", { slot: "in-composer-right" }),
          effEntry("core/composer.model", "pinned", { slot: "in-composer-right" }),
          effEntry("core/composer.permission-mode", "pinned"),
        ],
      },
    ],
    [
      {
        scope: uIPlacementScope("web:compact"),
        region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION),
        count_rule: "overflow",
        entries: [
          resEntry("core/composer.status-source", "hidden", "adopted", { slot: "bottom-bar", variant: "label" }),
          resEntry("core/composer.status-quota", "hidden", "override", { slot: "bottom-bar", variant: "summary" }),
          resEntry("core/composer.status-workspace", "pinned", "override", { slot: "in-composer-left", variant: "workspace-branch" }),
          ...releasedActionsEntries(),
        ],
      },
      ...releasedAuxBuckets("web:compact"),
      {
        scope: regular,
        region_id: uIPlacementRegionID(COMPOSER_ACTIONS_REGION),
        count_rule: "overflow",
        entries: [
          resEntry("core/composer.status-source", "more", "adopted", { slot: "bottom-bar", variant: "label" }),
          resEntry("core/composer.status-workspace", "hidden", "adopted", { slot: "in-composer-right", variant: "workspace-branch" }),
          resEntry("core/composer.status-quota", "pinned", "adopted", { slot: "bottom-bar", variant: "summary" }),
          resEntry("core/composer.open-attachments", "pinned", "released", { slot: "in-composer-left" }),
          resEntry("core/composer.reference-session", "more", "adopted", { slot: "in-composer-left" }),
          resEntry("core/composer.attach-local", "more", "override", { slot: "bottom-bar" }),
          resEntry("core/composer.context-meter", "pinned", "released", { slot: "bottom-bar", variant: "bar" }),
          resEntry("core/composer.reference-file", "hidden", "adopted", { slot: "bottom-bar" }),
          resEntry("core/composer.attach-plan", "more", "released", { slot: "in-composer-right" }),
          resEntry("module/voice/dictation", "more", "adopted", { slot: "in-composer-right" }),
          resEntry("core/composer.model", "pinned", "override", { slot: "in-composer-right", variant: "full" }),
          resEntry("core/composer.reference-skill", "more", "released", { slot: "in-composer-right" }),
          resEntry("core/composer.permission-mode", "pinned", "adopted", { slot: "in-composer-left", variant: "label" }),
          resEntry("core/composer.follow-up-mode", "hidden", "released", { slot: "in-composer-right" }),
        ],
      },
      ...releasedAuxBuckets("web:regular"),
    ],
  );

  it.each([
    ["completely unadopted", unadoptedFixture],
    ["one-width partial status, hidden items, and actions interleaving", oneWidthPartialInterleavedFixture],
    ["adopted without explicit variant or slot", omittedVariantAndSlotFixture],
  ] as const)(
    "matches effective 1:1 across wide/narrow and all scenes: %s",
    (_label, make) => {
      const { withoutResolved, withResolved } = make();
      for (const factor of FACTORS) {
        for (const scene of SCENES) {
          expect(resolveComposerLayout(withResolved, factor, scene), `${factor}:${scene}`).toEqual(
            resolveComposerLayout(withoutResolved, factor, scene),
          );
        }
      }
    },
  );

  describe("does not treat server-filled launch defaults on adopted entries as explicit variant or slot choices", () => {
    const withExplicitOverride = (
      base: PublicPlacements,
      patch: (item: UIPlacementEntry) => UIPlacementEntry,
    ): PublicPlacements => ({
      ...base,
      effective: base.effective!.map((bucket) =>
        bucket.scope === regular && bucket.region_id === COMPOSER_ACTIONS_REGION
          ? { ...bucket, entries: (bucket.entries ?? []).map(patch) }
          : bucket,
      ),
    });

    it("keeps status-quota variant undefined when effective omits it (AgentStatusLine narrow-screen hide)", () => {
      const { withoutResolved, withResolved } = omittedVariantAndSlotFixture();
      expect(resolveComposerLayout(withResolved, "regular", "agent").variants["core/composer.status-quota"]).toBeUndefined();
      expect(resolveComposerLayout(withoutResolved, "regular", "agent").variants["core/composer.status-quota"]).toBeUndefined();

      const setSummary = (item: UIPlacementEntry) =>
        item.id === "core/composer.status-quota" ? { ...item, variant: uIPlacementEntryVariantID("summary") } : item;
      expect(resolveComposerLayout(withExplicitOverride(withResolved, setSummary), "regular", "agent").variants["core/composer.status-quota"]).toBe("summary");
      expect(resolveComposerLayout(withExplicitOverride(withoutResolved, setSummary), "regular", "agent").variants["core/composer.status-quota"]).toBe("summary");
    });

    it("keeps model variant undefined when effective omits it (ModelPill full-branch guard)", () => {
      const { withoutResolved, withResolved } = omittedVariantAndSlotFixture();
      expect(resolveComposerLayout(withResolved, "regular", "agent").variants["core/composer.model"]).toBeUndefined();
      expect(resolveComposerLayout(withoutResolved, "regular", "agent").variants["core/composer.model"]).toBeUndefined();

      const setFull = (item: UIPlacementEntry) =>
        item.id === "core/composer.model" ? { ...item, variant: uIPlacementEntryVariantID("full") } : item;
      expect(resolveComposerLayout(withExplicitOverride(withResolved, setFull), "regular", "agent").variants["core/composer.model"]).toBe("full");
      expect(resolveComposerLayout(withExplicitOverride(withoutResolved, setFull), "regular", "agent").variants["core/composer.model"]).toBe("full");
    });

    it("keeps leadingPermission true when effective omits permission-mode slot", () => {
      const { withoutResolved, withResolved } = omittedVariantAndSlotFixture();
      const fromResolved = resolveComposerLayout(withResolved, "regular", "agent");
      expect(fromResolved.leadingPermission).toBe(true);
      expect(fromResolved.variants["core/composer.permission-mode"]).toBeUndefined();
      expect(resolveComposerLayout(withoutResolved, "regular", "agent").leadingPermission).toBe(true);

      const setLeft = (item: UIPlacementEntry) =>
        item.id === "core/composer.permission-mode" ? { ...item, slot: uIPlacementSlotID("in-composer-left") } : item;
      expect(resolveComposerLayout(withExplicitOverride(withResolved, setLeft), "regular", "agent").leadingPermission).toBe(false);
      expect(resolveComposerLayout(withExplicitOverride(withoutResolved, setLeft), "regular", "agent").leadingPermission).toBe(false);
    });
  });
});
