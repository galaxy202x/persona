// Shared Web runtime placement resolver (#28869).
// Prefers server-computed `resolved` regions when present; otherwise merges centralized released defaults
// with `effective` (falling back to client projection) and applies only availability, current-page
// preservation, and the region's declared count rule.
import type { PublicPlacements } from "./ui-placements-client";
import { effectiveUIPlacements, orderPlacementGroup } from "./ui-placements-effective";
import { scopeLayers, webUIPlacementScope, type UIPlacementFormFactor } from "./ui-placements-projection";
import {
  parseUIPlacementVisibility,
  type UIPlacementBucket,
  type UIPlacementCountRule,
  type UIPlacementEntry,
  type UIPlacementIndent,
  type UIPlacementResolvedSource,
  type UIPlacementVisibility,
} from "./ui-placements-wire";

export type { UIPlacementCountRule };
export type UIPlacementEntrySource = UIPlacementResolvedSource;

export interface ResolvedUIPlacementEntry<ID extends string = string> {
  readonly id: ID;
  readonly visibility: UIPlacementVisibility;
  readonly slot?: string;
  readonly variant?: string;
  readonly source: UIPlacementEntrySource;
}

export interface ResolvedUIPlacementRegion<ID extends string = string> {
  readonly scope: string;
  readonly region_id: string;
  readonly mount?: string;
  readonly count_rule: UIPlacementCountRule;
  readonly limit?: number;
  readonly variant?: string;
  readonly indent?: UIPlacementIndent;
  readonly entries: readonly ResolvedUIPlacementEntry<ID>[];
}

export interface ReleasedEntrySpec<ID extends string = string> {
  readonly id: ID;
  readonly visibility: UIPlacementVisibility;
  readonly slot?: string;
  readonly variant?: string;
}

export interface ReleasedRegionSpec<ID extends string = string> {
  readonly regionId: string;
  readonly mount?: string;
  readonly countRule: UIPlacementCountRule;
  readonly limit?: number;
  readonly entries: readonly ReleasedEntrySpec<ID>[];
  /** Optional disjoint co-orderable groups permuted independently when merging offline effective entries. */
  readonly orderGroups?: readonly (readonly ID[])[];
  /** True for regions with user-defined dynamic entry IDs (e.g. saved-prompt/fill_draft/<id>). */
  readonly allowDynamicIds?: boolean;
}

export interface BucketLikeEntry {
  readonly id: string;
  readonly binding?: { readonly hosts: readonly string[] };
  readonly visibility?: string;
  readonly slot?: string;
  readonly variant?: string;
}

export interface BucketLike {
  readonly scope?: string;
  readonly region_id: string;
  readonly entries?: readonly BucketLikeEntry[];
  readonly limit?: number;
  readonly variant?: string;
  readonly indent?: UIPlacementIndent;
}

export interface ResolveRegionOptions<ID extends string = string> {
  /** Pre-selected effective bucket (skips re-projecting from placements when provided). */
  readonly bucket?: BucketLike;
  /** True when `bucket.entries` were already filtered for Web host applicability (so `binding` may be omitted). */
  readonly entriesPreFiltered?: boolean;
  /** Pre-selected server resolved region (takes precedence over bucket and placements). */
  readonly resolvedRegion?: ResolvedUIPlacementRegion;
  /** Return false for entries unavailable on this host/scene/item (omitted and never spend limit). */
  readonly isAvailable?: (id: ID, entry: ResolvedUIPlacementEntry<ID>) => boolean;
  /** Entries that can never be hidden (e.g., core/message.answer-body). */
  readonly protectedIds?: ReadonlySet<ID>;
  /** For `protected_total`: number of fixed host-protected slots occupying the limit budget. */
  readonly protectedCount?: number;
  /** For `protected_total`: active optional entry ID that stays visible even when past limit. */
  readonly currentPageId?: ID;
  /** Optional visibility override before count rules (e.g., legacy fallback or V1 status compatibility). */
  readonly effectiveVisibility?: (entry: ResolvedUIPlacementEntry<ID>) => UIPlacementVisibility;
}

export interface AppliedRegionPlacements<ID extends string = string> {
  readonly scope: string;
  readonly regionId: string;
  readonly countRule: UIPlacementCountRule;
  readonly limit?: number;
  readonly variant?: string;
  readonly indent?: UIPlacementIndent;
  readonly fromServerResolved: boolean;
  readonly hasBucket: boolean;
  /** True when at least one entry is override/adopted or the region carries an explicit limit/variant/indent. */
  readonly live: boolean;
  readonly entries: readonly ResolvedUIPlacementEntry<ID>[];
  readonly order: readonly ID[];
  /** Effective visibility per ID after protected guards and count rules (e.g. spilled pinned becomes "more"). */
  readonly visibility: Readonly<Record<ID, UIPlacementVisibility>>;
  /** IDs whose source is override or adopted. */
  readonly adopted: ReadonlySet<ID>;
  /** Exposed primary IDs in resolved order after availability and count rules. */
  readonly pinned: readonly ID[];
  /** Overflow IDs in resolved order after availability and count rules (spilled pinned first, then explicit more). */
  readonly more: readonly ID[];
  /** Hidden IDs among available entries. */
  readonly hidden: readonly ID[];
  readonly byId: ReadonlyMap<ID, ResolvedUIPlacementEntry<ID>>;
}

const VALID_COUNT_RULES = new Set<string>(["overflow", "content", "truncate", "protected_total", "none"]);

function isCountRule(raw: unknown): raw is UIPlacementCountRule {
  return typeof raw === "string" && VALID_COUNT_RULES.has(raw);
}

function normalizeLimit(raw: number | undefined): number | undefined {
  return typeof raw === "number" && Number.isFinite(raw) && raw >= 0 ? raw : undefined;
}

function normalizeVisibility(raw: string | undefined): UIPlacementVisibility | undefined {
  if (!raw) return undefined;
  const parsed = parseUIPlacementVisibility(raw);
  return typeof parsed === "string" ? parsed : undefined;
}

function normalizeSource(raw: unknown): UIPlacementEntrySource {
  return raw === "override" || raw === "adopted" || raw === "released" ? raw : "adopted";
}

export function resolvedRegionsOf(placements: PublicPlacements | undefined): readonly ResolvedUIPlacementRegion[] | undefined {
  return Array.isArray(placements?.resolved) ? placements.resolved : undefined;
}

export function findResolvedRegion(
  resolved: readonly ResolvedUIPlacementRegion[] | undefined,
  scope: string,
  regionId: string,
  mount?: string,
): ResolvedUIPlacementRegion | undefined {
  if (!resolved?.length) return undefined;
  return resolved.find(
    (item) => item.scope === scope && item.region_id === regionId && (item.mount ?? undefined) === mount,
  );
}

function overriddenEntryIds(
  placements: PublicPlacements | undefined,
  scope: string,
  regionId: string,
): ReadonlySet<string> {
  const overrides = placements?.layout?.overrides;
  if (!overrides?.length) return EMPTY_SET;
  const layers = scopeLayers(scope as ReturnType<typeof webUIPlacementScope>);
  const ids = new Set<string>();
  for (const bucket of overrides) {
    if (bucket.region_id !== regionId || !layers.includes(bucket.scope)) continue;
    for (const entry of bucket.entries ?? []) {
      if (entry.visibility !== undefined || entry.slot !== undefined || entry.variant !== undefined) {
        ids.add(entry.id);
      }
    }
  }
  return ids;
}

const EMPTY_SET: ReadonlySet<string> = new Set();

function resolveRawEntries<ID extends string>(
  placements: PublicPlacements | undefined,
  scope: string,
  spec: ReleasedRegionSpec<ID>,
  options?: Pick<ResolveRegionOptions<ID>, "bucket" | "entriesPreFiltered" | "resolvedRegion">,
): {
  entries: ResolvedUIPlacementEntry<ID>[];
  countRule: UIPlacementCountRule;
  limit?: number;
  variant?: string;
  indent?: UIPlacementIndent;
  fromServerResolved: boolean;
  hasBucket: boolean;
} {
  const specById = new Map<string, ReleasedEntrySpec<ID>>(spec.entries.map((item) => [item.id, item]));
  const serverRegion = options?.resolvedRegion ?? findResolvedRegion(resolvedRegionsOf(placements), scope, spec.regionId, spec.mount);

  if (serverRegion) {
    const entries: ResolvedUIPlacementEntry<ID>[] = [];
    const seen = new Set<string>();
    for (const raw of serverRegion.entries ?? []) {
      const vis = normalizeVisibility(raw.visibility);
      if (!vis || seen.has(raw.id)) continue;
      if (!spec.allowDynamicIds && !specById.has(raw.id)) continue;
      seen.add(raw.id);
      const rel = specById.get(raw.id);
      entries.push({
        id: raw.id as ID,
        visibility: vis,
        slot: raw.slot ?? rel?.slot,
        variant: raw.variant ?? rel?.variant,
        source: normalizeSource(raw.source),
      });
    }
    if (!spec.allowDynamicIds) {
      for (const rel of spec.entries) {
        if (seen.has(rel.id)) continue;
        entries.push({
          id: rel.id,
          visibility: rel.visibility,
          slot: rel.slot,
          variant: rel.variant,
          source: "released",
        });
      }
    }
    return {
      entries,
      countRule: isCountRule(serverRegion.count_rule) ? serverRegion.count_rule : spec.countRule,
      limit: normalizeLimit(serverRegion.limit) ?? normalizeLimit(spec.limit),
      variant: serverRegion.variant,
      indent: serverRegion.indent,
      fromServerResolved: true,
      hasBucket: true,
    };
  }

  const bucket: BucketLike | undefined = options?.bucket ?? (
    placements
      ? effectiveUIPlacements(placements, scope as ReturnType<typeof webUIPlacementScope>)
        .find((item) => item.region_id === spec.regionId)
      : undefined
  );

  const liveById = new Map<ID, BucketLikeEntry & { readonly visibility: UIPlacementVisibility }>();
  for (const entry of bucket?.entries ?? []) {
    if (!options?.entriesPreFiltered && !entry.binding?.hosts.includes("web")) continue;
    if (options?.entriesPreFiltered && entry.binding && !entry.binding.hosts.includes("web")) continue;
    const vis = normalizeVisibility(entry.visibility);
    if (!vis) continue;
    if (!spec.allowDynamicIds && !specById.has(entry.id)) continue;
    liveById.set(entry.id as ID, { ...entry, visibility: vis });
  }

  const overrides = overriddenEntryIds(placements, scope, spec.regionId);
  let orderedIds: ID[];
  if (spec.allowDynamicIds) {
    orderedIds = [...liveById.keys()];
  } else if (spec.orderGroups?.length) {
    orderedIds = spec.entries.map((item) => item.id);
    for (const group of spec.orderGroups) {
      const groupSet = new Set<string>(group);
      const slots: number[] = [];
      for (let i = 0; i < orderedIds.length; i++) {
        if (groupSet.has(orderedIds[i]!)) slots.push(i);
      }
      const permuted = orderPlacementGroup(group, liveById);
      for (let k = 0; k < slots.length && k < permuted.length; k++) {
        orderedIds[slots[k]!] = permuted[k]!;
      }
    }
  } else {
    orderedIds = orderPlacementGroup(spec.entries.map((item) => item.id), liveById);
  }

  const entries: ResolvedUIPlacementEntry<ID>[] = orderedIds.map((id) => {
    const live = liveById.get(id);
    const rel = specById.get(id);
    return {
      id,
      visibility: live ? live.visibility : rel!.visibility,
      slot: live?.slot ?? rel?.slot,
      variant: live?.variant ?? rel?.variant,
      source: live ? (overrides.has(id) ? "override" : "adopted") : "released",
    };
  });

  return {
    entries,
    countRule: spec.countRule,
    limit: normalizeLimit(bucket?.limit) ?? normalizeLimit(spec.limit),
    variant: bucket?.variant,
    indent: bucket?.indent,
    fromServerResolved: false,
    hasBucket: Boolean(bucket),
  };
}

/**
 * Shared runtime resolver for Web UI placement regions.
 * 1. Uses server `resolved` when available; otherwise merges centralized released defaults with `effective`.
 * 2. Applies only runtime availability, host-protected non-hideable guards, current-page preservation,
 *    and the region's count rule (`overflow`, `content`, `truncate`, `protected_total`, `none`).
 */
export function resolveRegionPlacements<ID extends string>(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
  spec: ReleasedRegionSpec<ID>,
  options?: ResolveRegionOptions<ID>,
): AppliedRegionPlacements<ID> {
  const scope = webUIPlacementScope(formFactor);
  const raw = resolveRawEntries(placements, scope, spec, options);

  const byId = new Map<ID, ResolvedUIPlacementEntry<ID>>();
  const adopted = new Set<ID>();
  const order: ID[] = [];
  const visibility = {} as Record<ID, UIPlacementVisibility>;
  const pinned: ID[] = [];
  const spilled: ID[] = [];
  const explicitMore: ID[] = [];
  const hidden: ID[] = [];

  const maxOptional = raw.countRule === "protected_total"
    ? (raw.limit !== undefined && raw.limit > 0
      ? Math.max(0, raw.limit - (options?.protectedCount ?? 0))
      : Number.MAX_SAFE_INTEGER)
    : undefined;

  for (const entry of raw.entries) {
    byId.set(entry.id, entry);
    order.push(entry.id);
    if (entry.source !== "released") adopted.add(entry.id);

    let vis = options?.effectiveVisibility ? options.effectiveVisibility(entry) : entry.visibility;
    if (options?.protectedIds?.has(entry.id) && vis === "hidden") {
      vis = "pinned";
    }
    visibility[entry.id] = vis;

    if (options?.isAvailable && !options.isAvailable(entry.id, entry)) {
      continue;
    }

    switch (raw.countRule) {
      case "overflow":
        if (vis === "pinned") {
          if (raw.limit === undefined || pinned.length < raw.limit) {
            pinned.push(entry.id);
          } else {
            visibility[entry.id] = "more";
            spilled.push(entry.id);
          }
        } else if (vis === "more") {
          explicitMore.push(entry.id);
        } else {
          hidden.push(entry.id);
        }
        break;
      case "truncate":
        if (vis !== "hidden") {
          if (raw.limit === undefined || pinned.length < raw.limit) {
            pinned.push(entry.id);
          }
        } else {
          hidden.push(entry.id);
        }
        break;
      case "protected_total":
        if (vis === "pinned") {
          if (pinned.length < maxOptional!) {
            pinned.push(entry.id);
          }
        } else if (vis === "more") {
          explicitMore.push(entry.id);
        } else {
          hidden.push(entry.id);
        }
        break;
      case "content":
      case "none":
        if (vis === "pinned") {
          pinned.push(entry.id);
        } else if (vis === "more") {
          explicitMore.push(entry.id);
        } else {
          hidden.push(entry.id);
        }
        break;
    }
  }

  if (
    raw.countRule === "protected_total" &&
    options?.currentPageId !== undefined &&
    !pinned.includes(options.currentPageId)
  ) {
    pinned.push(options.currentPageId);
  }

  const live =
    adopted.size > 0 ||
    raw.limit !== undefined ||
    raw.variant !== undefined ||
    raw.indent !== undefined;

  return {
    scope,
    regionId: spec.regionId,
    countRule: raw.countRule,
    limit: raw.limit,
    variant: raw.variant,
    indent: raw.indent,
    fromServerResolved: raw.fromServerResolved,
    hasBucket: raw.hasBucket,
    live,
    entries: raw.entries,
    order,
    visibility,
    adopted,
    pinned,
    more: [...spilled, ...explicitMore],
    hidden,
    byId,
  };
}

/** Helper to build a `ReleasedRegionSpec` from an ordered ID list and visibility map. */
export function releasedSpecFromDefaults<ID extends string>(
  regionId: string,
  countRule: UIPlacementCountRule,
  order: readonly ID[],
  defaults: Readonly<Record<ID, UIPlacementVisibility>>,
  mount?: string,
): ReleasedRegionSpec<ID> {
  return {
    regionId,
    ...(mount ? { mount } : {}),
    countRule,
    entries: order.map((id) => ({ id, visibility: defaults[id] })),
  };
}

export type { UIPlacementBucket, UIPlacementEntry };
