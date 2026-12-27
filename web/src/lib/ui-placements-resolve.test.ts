import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "./ui-placements-client";
import {
  releasedSpecFromDefaults,
  resolveRegionPlacements,
} from "./ui-placements-resolve";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementMountID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  uIPlacementSlotID,
  uIPlacementVariantID,
  type UIPlacementBucket,
  type UIPlacementResolvedBucket,
  type UIPlacementVisibility,
} from "./ui-placements-wire";

const OWNER = {
  kind: "hub_public" as const,
  hub_scope: "hub-resolve-test",
  manager_id: uIPlacementManagerID("m1"),
};

const REGION = "core/test.region";
type EntryID = "core/test.a" | "core/test.b" | "core/test.c" | "core/test.d";
const IDS: readonly EntryID[] = ["core/test.a", "core/test.b", "core/test.c", "core/test.d"];
const DEFAULTS: Readonly<Record<EntryID, UIPlacementVisibility>> = {
  "core/test.a": "pinned",
  "core/test.b": "pinned",
  "core/test.c": "more",
  "core/test.d": "hidden",
};

function makeSnapshot(opts?: {
  baseline?: UIPlacementBucket[];
  overrides?: UIPlacementBucket[];
  effective?: UIPlacementBucket[];
  resolved?: UIPlacementResolvedBucket[];
}): PublicPlacements {
  const baseline = opts?.baseline ?? [];
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("r1"),
      baseline,
      overrides: opts?.overrides ?? [],
    },
    recommendation: {
      digest: "d1",
      baseline: [
        {
          scope: uIPlacementScope("global"),
          region_id: uIPlacementRegionID(REGION),
          entries: IDS.map((id) => ({ id: uIPlacementID(id), visibility: DEFAULTS[id], binding: { hosts: ["web"] } })),
        },
      ],
    },
    ...(opts?.effective ? { effective: opts.effective } : {}),
    ...(opts?.resolved ? { resolved: opts.resolved } : {}),
  };
}

describe("resolveRegionPlacements", () => {
  it("prefers server resolved over effective and layout, honoring mount, source, slot, variant, and count_rule", () => {
    const spec = releasedSpecFromDefaults(REGION, "overflow", IDS, DEFAULTS, "context");
    const snapshot = makeSnapshot({
      effective: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(REGION),
          limit: 1,
          entries: [
            { id: uIPlacementID("core/test.a"), visibility: "hidden", binding: { hosts: ["web"] } },
          ],
        },
      ],
      resolved: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(REGION),
          mount: uIPlacementMountID("context"),
          count_rule: "overflow",
          limit: 2,
          variant: uIPlacementVariantID("compact"),
          entries: [
            {
              id: uIPlacementID("core/test.c"),
              visibility: "pinned",
              slot: uIPlacementSlotID("left"),
              variant: uIPlacementEntryVariantID("icon-label"),
              source: "override",
            },
            { id: uIPlacementID("core/test.a"), visibility: "pinned", source: "adopted" },
            { id: uIPlacementID("core/test.b"), visibility: "pinned", source: "released" },
            { id: uIPlacementID("core/test.d"), visibility: "hidden", source: "released" },
          ],
        },
      ],
    });

    const applied = resolveRegionPlacements(snapshot, "regular", spec);
    expect(applied.fromServerResolved).toBe(true);
    expect(applied.live).toBe(true);
    expect(applied.variant).toBe("compact");
    expect(applied.order).toEqual(["core/test.c", "core/test.a", "core/test.b", "core/test.d"]);
    expect(applied.pinned).toEqual(["core/test.c", "core/test.a"]);
    expect(applied.more).toEqual(["core/test.b"]);
    expect(applied.hidden).toEqual(["core/test.d"]);
    expect(applied.visibility["core/test.b"]).toBe("more");
    expect(applied.byId.get("core/test.c")).toMatchObject({
      slot: "left",
      variant: "icon-label",
      source: "override",
    });
    expect([...applied.adopted]).toEqual(["core/test.c", "core/test.a"]);
  });

  it("merges released defaults with effective when resolved is absent, permuting only adopted slots and ignoring dormant entries", () => {
    const spec = releasedSpecFromDefaults(REGION, "overflow", IDS, DEFAULTS);
    const snapshot: PublicPlacements = makeSnapshot({
      effective: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(REGION),
          entries: [
            { id: uIPlacementID("core/test.c"), visibility: "pinned", binding: { hosts: ["web"] }, slot: uIPlacementSlotID("top") },
            // Dormant / non-web entries must not affect order or visibility.
            { id: uIPlacementID("core/test.b"), visibility: "hidden" },
            { id: uIPlacementID("core/test.d"), visibility: "pinned", binding: { hosts: ["ios"] } },
            { id: uIPlacementID("core/test.a"), visibility: "more", binding: { hosts: ["web"] }, variant: uIPlacementEntryVariantID("compact") },
          ],
        },
      ],
    });

    const applied = resolveRegionPlacements(snapshot, "regular", spec);
    expect(applied.fromServerResolved).toBe(false);
    // Only a and c are adopted for Web, so they swap positions 0 and 2 while b (1) and d (3) stay put.
    expect(applied.order).toEqual(["core/test.c", "core/test.b", "core/test.a", "core/test.d"]);
    expect(applied.pinned).toEqual(["core/test.c", "core/test.b"]);
    expect(applied.more).toEqual(["core/test.a"]);
    expect(applied.hidden).toEqual(["core/test.d"]);
    expect(applied.byId.get("core/test.b")?.source).toBe("released");
    expect(applied.byId.get("core/test.c")?.slot).toBe("top");
    expect(applied.byId.get("core/test.a")?.variant).toBe("compact");
  });

  it("applies availability before spending limit and protects non-hideable entries", () => {
    const spec = releasedSpecFromDefaults(REGION, "overflow", IDS, DEFAULTS);
    const snapshot = makeSnapshot({
      effective: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(REGION),
          limit: 1,
          entries: [
            { id: uIPlacementID("core/test.a"), visibility: "pinned", binding: { hosts: ["web"] } },
            { id: uIPlacementID("core/test.b"), visibility: "hidden", binding: { hosts: ["web"] } },
            { id: uIPlacementID("core/test.c"), visibility: "pinned", binding: { hosts: ["web"] } },
          ],
        },
      ],
    });

    const applied = resolveRegionPlacements(snapshot, "regular", spec, {
      isAvailable: (id) => id !== "core/test.a",
      protectedIds: new Set<EntryID>(["core/test.b"]),
    });
    // `a` is unavailable so it does not consume limit 1; protected `b` stays pinned and takes the 1 slot; `c` spills to more.
    expect(applied.pinned).toEqual(["core/test.b"]);
    expect(applied.more).toEqual(["core/test.c"]);
    expect(applied.visibility["core/test.b"]).toBe("pinned");
    expect(applied.visibility["core/test.c"]).toBe("more");
  });

  it("enforces all count rules: none, content, truncate, and protected_total", () => {
    const bucket: UIPlacementBucket = {
      scope: uIPlacementScope("web:compact"),
      region_id: uIPlacementRegionID(REGION),
      limit: 1,
      entries: [
        { id: uIPlacementID("core/test.a"), visibility: "pinned", binding: { hosts: ["web"] } },
        { id: uIPlacementID("core/test.b"), visibility: "pinned", binding: { hosts: ["web"] } },
        { id: uIPlacementID("core/test.c"), visibility: "more", binding: { hosts: ["web"] } },
      ],
    };
    const snapshot = makeSnapshot({ effective: [bucket] });

    // `none`: limit never removes or demotes controls (pages without a More entry).
    const none = resolveRegionPlacements(snapshot, "compact", releasedSpecFromDefaults(REGION, "none", IDS, DEFAULTS));
    expect(none.pinned).toEqual(["core/test.a", "core/test.b"]);
    expect(none.more).toEqual(["core/test.c"]);
    expect(none.visibility["core/test.b"]).toBe("pinned");

    // `content`: raw limit handed to host without mutating entries.
    const content = resolveRegionPlacements(snapshot, "compact", releasedSpecFromDefaults(REGION, "content", IDS, DEFAULTS));
    expect(content.pinned).toEqual(["core/test.a", "core/test.b"]);
    expect(content.limit).toBe(1);

    // `truncate`: truncates visible (non-hidden) entries directly.
    const truncate = resolveRegionPlacements(snapshot, "compact", releasedSpecFromDefaults(REGION, "truncate", IDS, DEFAULTS));
    expect(truncate.pinned).toEqual(["core/test.a"]);
    expect(truncate.more).toEqual([]);

    // `protected_total`: 3 protected slots + limit 4 -> 1 optional slot; currentPageId stays visible past limit; limit 0 is unlimited.
    const protectedSnap = makeSnapshot({ effective: [{ ...bucket, limit: 4 }] });
    const protectedRes = resolveRegionPlacements(
      protectedSnap,
      "compact",
      releasedSpecFromDefaults(REGION, "protected_total", IDS, DEFAULTS),
      { protectedCount: 3, currentPageId: "core/test.b" },
    );
    expect(protectedRes.pinned).toEqual(["core/test.a", "core/test.b"]);

    const unlimitedSnap = makeSnapshot({ effective: [{ ...bucket, limit: 0 }] });
    const unlimitedRes = resolveRegionPlacements(
      unlimitedSnap,
      "compact",
      releasedSpecFromDefaults(REGION, "protected_total", IDS, DEFAULTS),
      { protectedCount: 3 },
    );
    expect(unlimitedRes.pinned).toEqual(["core/test.a", "core/test.b"]);
  });

  it("permutes disjoint co-orderable groups independently when orderGroups is specified", () => {
    const groupA = ["core/test.a", "core/test.b"] as const;
    const groupB = ["core/test.c", "core/test.d"] as const;
    const bucket: UIPlacementBucket = {
      scope: uIPlacementScope("web:regular"),
      region_id: uIPlacementRegionID(REGION),
      // Entry from groupB appears before a single entry from groupA while groupA's second item is unadopted.
      entries: [
        { id: uIPlacementID("core/test.d"), visibility: "pinned", binding: { hosts: ["web"] } },
        { id: uIPlacementID("core/test.a"), visibility: "pinned", binding: { hosts: ["web"] } },
        { id: uIPlacementID("core/test.c"), visibility: "pinned", binding: { hosts: ["web"] } },
      ],
    };
    const snapshot = makeSnapshot({ effective: [bucket] });
    const spec = {
      ...releasedSpecFromDefaults(REGION, "none", IDS, DEFAULTS),
      orderGroups: [groupA, groupB],
    };
    const applied = resolveRegionPlacements(snapshot, "regular", spec);
    // Group A keeps [a, b] in slots 0..1; Group B permutes to [d, c] in slots 2..3.
    expect(applied.order).toEqual(["core/test.a", "core/test.b", "core/test.d", "core/test.c"]);
  });
});
