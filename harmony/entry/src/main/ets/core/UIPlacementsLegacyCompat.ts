import type {
  UIPlacementBucket,
  UIPlacementCountRule,
  UIPlacementHost,
  UIPlacementLayout,
  UIPlacementLeaf,
  UIPlacementOwnerRef,
  UIPlacementPlan,
  UIPlacementPlanChange,
  UIPlacementPlanChangeState,
  UIPlacementPlanSource,
  UIPlacementPlanSourceKind,
  UIPlacementProtectedUndo,
  UIPlacementRecommendation,
  UIPlacementResolvedBucket,
  UIPlacementResolvedEntry,
  UIPlacementResolvedSource,
  UIPlacementTimelineBucket,
  UIPlacementTimelineClassID,
  UIPlacementTimelinePlanChange,
  UIPlacementTimelinePosition,
  UIPlacementVisibility,
} from '../models/UIPlacementsWire';

const VALID_COUNT_RULES: ReadonlySet<string> = new Set<string>(['overflow', 'content', 'truncate', 'protected_total', 'none']);
const VALID_VISIBILITIES: ReadonlySet<string> = new Set<string>(['pinned', 'more', 'hidden']);
const VALID_RESOLVED_SOURCES: ReadonlySet<string> = new Set<string>(['override', 'adopted', 'released']);
const VALID_PLAN_SOURCE_KINDS: ReadonlySet<string> = new Set<string>(['recommendation', 'preset']);
const VALID_PLAN_STATES: ReadonlySet<string> = new Set<string>(['new', 'update', 'overrides', 'dormant']);
const VALID_PLAN_LEAVES: ReadonlySet<string> = new Set<string>([
  'binding', 'visibility', 'order', 'limit', 'variant', 'slot', 'entry_variant', 'indent',
]);
const VALID_TIMELINE_POSITIONS: ReadonlySet<string> = new Set<string>(['inside', 'outside']);

export const UI_PLACEMENTS_FEATURE: string = 'ui_placements_v1';
const ENTRY_PRESENTATION_FEATURE: string = 'ui_placements_entry_presentation_v1';
export const UI_PLACEMENTS_RESOLVED_FEATURE: string = 'ui_placements_resolved_v1';
export const UI_PLACEMENTS_PLAN_FEATURE: string = 'ui_placements_plan_v1';
export const UI_PLACEMENTS_TIMELINE_V1_FEATURE: string = 'ui_placements_timeline_v1';
export const UI_PLACEMENTS_TIMELINE_V2_FEATURE: string = 'ui_placements_timeline_v2';
export const ASSISTANT_TIMELINE_V1_FEATURE: string = 'assistant_timeline_v1';
export const HARMONY_RESOLVED_HOST: UIPlacementHost = 'harmony';

export interface UIPlacementRead {
  layout: UIPlacementLayout;
  recommendation: UIPlacementRecommendation;
  // Present only while the server marker is bound to the current layout revision. A stale or
  // malformed marker is dropped, which is the fail-closed availability rule for protected undo.
  protectedUndo?: UIPlacementProtectedUndo;
  entryPresentation?: boolean;
  /** Optional server-computed effective buckets returned with the entry presentation view. */
  effective?: UIPlacementBucket[];
  /** Optional server-computed resolved regions returned when `ui_placements_resolved_v1` is negotiated. */
  resolved?: UIPlacementResolvedBucket[];
  /** True only when the live Hub hello advertised `ui_placements_plan_v1` on the public owner. */
  planSupported?: boolean;
  /** Already-resolved timeline buckets from `?timeline=1` when supported by the public owner. */
  effectiveTimeline?: UIPlacementTimelineBucket[];
  /** True only when the live Hub hello advertised `ui_placements_timeline_v2` on the public owner. */
  timelineV2?: boolean;
}

export interface UIPlacementAccess {
  owner: UIPlacementOwnerRef;
  available: boolean;
  view?: string;
  resolvedHost?: UIPlacementHost;
  planSupported?: boolean;
  timeline?: boolean;
  timelineV2?: boolean;
}

/** The event, and the client feature that asks for it, that replaces a hello's features on the same connection. */
export const FEATURES_CHANGED = 'features_changed';

export function placementOwner(raw: Object | undefined): UIPlacementOwnerRef | undefined {
  const owner = raw as UIPlacementOwnerRef | undefined;
  return (owner?.kind === 'hub_public' || owner?.kind === 'assistant_private') &&
    typeof owner.hub_scope === 'string' && !!owner.hub_scope &&
    typeof owner.manager_id === 'string' && !!owner.manager_id ? owner : undefined;
}

export function samePlacementOwner(left: UIPlacementOwnerRef, right: UIPlacementOwnerRef): boolean {
  return left.kind === right.kind && left.hub_scope === right.hub_scope && left.manager_id === right.manager_id;
}

// An older Hub has no owner identity. A current Hub names its owner even when reads are offline.
export function publicPlacementAccess(hello: Record<string, Object>, hubScope: string): UIPlacementAccess | undefined {
  const owner = placementOwner(hello['ui_placements_owner']);
  if (owner?.kind !== 'hub_public' || owner.hub_scope !== hubScope || hello['hub_id'] !== hubScope) return undefined;
  const features = hello['features'];
  if (!Array.isArray(features) || !features.includes(UI_PLACEMENTS_FEATURE)) return { owner, available: false };
  const view = features.includes(ENTRY_PRESENTATION_FEATURE) ? ENTRY_PRESENTATION_FEATURE : '';
  const timelineV2 = features.includes(UI_PLACEMENTS_TIMELINE_V2_FEATURE);
  const timeline = timelineV2 || features.includes(UI_PLACEMENTS_TIMELINE_V1_FEATURE);
  const access: UIPlacementAccess = { owner, available: true, view };
  // Per Contract 2.1, `resolved=<host>` may only be requested alongside `view=ui_placements_entry_presentation_v1`.
  if (view && features.includes(UI_PLACEMENTS_RESOLVED_FEATURE)) access.resolvedHost = HARMONY_RESOLVED_HOST;
  if (features.includes(UI_PLACEMENTS_PLAN_FEATURE)) access.planSupported = true;
  if (timeline) access.timeline = true;
  if (timelineV2) access.timelineV2 = true;
  return access;
}

export function decodePlacementLayout(raw: Record<string, Object> | undefined, expected: UIPlacementOwnerRef): UIPlacementLayout | undefined {
  const layout = raw?.['layout'] as UIPlacementLayout | undefined;
  const owner = placementOwner(layout?.owner);
  if (!layout || !owner || !samePlacementOwner(owner, expected) ||
    typeof layout.revision !== 'string' || !layout.revision || !Array.isArray(layout.baseline) ||
    !Array.isArray(layout.overrides)) return undefined;
  return layout;
}

// Decode the single protected-undo marker. It is usable only when its committed revision equals the
// current layout revision; an older Hub omits the member entirely and a concurrent edit leaves a stale
// marker that must not be exposed. The large previous image stays server-side and is never projected.
export function decodePlacementProtectedUndo(raw: Object | undefined, layoutRevision: string): UIPlacementProtectedUndo | undefined {
  const marker = raw as UIPlacementProtectedUndo | undefined;
  if (!marker || typeof marker.revision !== 'string' || marker.revision.length === 0 ||
    marker.revision !== layoutRevision) return undefined;
  const decoded: UIPlacementProtectedUndo = { revision: marker.revision };
  if (Array.isArray(marker.scopes)) {
    const scopes: string[] = [];
    for (const scope of marker.scopes as Object[]) {
      if (typeof scope === 'string' && scope.length > 0) scopes.push(scope);
    }
    if (scopes.length > 0) decoded.scopes = scopes;
  }
  if (typeof marker.preset_id === 'string' && marker.preset_id.length > 0) decoded.preset_id = marker.preset_id;
  return decoded;
}

export function decodePlacementResolved(raw: Object | undefined): UIPlacementResolvedBucket[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const buckets: UIPlacementResolvedBucket[] = [];
  for (const item of raw as Object[]) {
    const candidate = item as UIPlacementResolvedBucket | undefined;
    if (!candidate || typeof candidate !== 'object' ||
      typeof candidate.scope !== 'string' || !candidate.scope ||
      typeof candidate.region_id !== 'string' || !candidate.region_id ||
      !Array.isArray(candidate.entries)) continue;
    if (!VALID_COUNT_RULES.has(candidate.count_rule)) continue;
    const countRule = candidate.count_rule as UIPlacementCountRule;
    const entries: UIPlacementResolvedEntry[] = [];
    for (const rawEntry of candidate.entries) {
      if (!rawEntry || typeof rawEntry.id !== 'string' || !rawEntry.id) continue;
      if (!VALID_VISIBILITIES.has(rawEntry.visibility) || !VALID_RESOLVED_SOURCES.has(rawEntry.source)) continue;
      const visibility = rawEntry.visibility as UIPlacementVisibility;
      const source = rawEntry.source as UIPlacementResolvedSource;
      const entry: UIPlacementResolvedEntry = { id: rawEntry.id, visibility, source };
      if (typeof rawEntry.slot === 'string' && rawEntry.slot.length > 0) entry.slot = rawEntry.slot;
      if (typeof rawEntry.variant === 'string' && rawEntry.variant.length > 0) entry.variant = rawEntry.variant;
      entries.push(entry);
    }
    const bucket: UIPlacementResolvedBucket = {
      scope: candidate.scope,
      region_id: candidate.region_id,
      count_rule: countRule,
      entries,
    };
    if (typeof candidate.mount === 'string' && candidate.mount.length > 0) bucket.mount = candidate.mount;
    if (typeof candidate.limit === 'number' && Number.isInteger(candidate.limit) && candidate.limit >= 0) bucket.limit = candidate.limit;
    if (typeof candidate.variant === 'string' && candidate.variant.length > 0) bucket.variant = candidate.variant;
    if (candidate.indent && typeof candidate.indent === 'object') bucket.indent = candidate.indent;
    buckets.push(bucket);
  }
  return buckets;
}

export function decodeEffectiveTimeline(raw: Object | undefined): UIPlacementTimelineBucket[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  const buckets: UIPlacementTimelineBucket[] = [];
  for (const item of raw as Object[]) {
    const bucket = item as UIPlacementTimelineBucket | undefined;
    if (!bucket || typeof bucket !== 'object' || typeof bucket.scope !== 'string' || bucket.scope.length === 0) continue;
    buckets.push(bucket);
  }
  return buckets;
}

export function decodePlacementRead(raw: Record<string, Object> | undefined, expected: UIPlacementOwnerRef): UIPlacementRead | undefined {
  const layout = decodePlacementLayout(raw, expected);
  const recommendation = raw?.['recommendation'] as UIPlacementRecommendation | undefined;
  if (!layout || !recommendation || !Array.isArray(recommendation.baseline)) return undefined;
  const read: UIPlacementRead = { layout, recommendation };
  const protectedUndo = decodePlacementProtectedUndo(raw?.['protected_undo'] as Object | undefined, layout.revision);
  if (protectedUndo) read.protectedUndo = protectedUndo;
  if (Array.isArray(raw?.['effective'])) read.effective = raw?.['effective'] as UIPlacementBucket[];
  const resolved = decodePlacementResolved(raw?.['resolved'] as Object | undefined);
  if (resolved) read.resolved = resolved;
  const effectiveTimeline = decodeEffectiveTimeline(raw?.['effective_timeline'] as Object | undefined);
  if (effectiveTimeline) read.effectiveTimeline = effectiveTimeline;
  return read;
}

/**
 * Decode a server-computed diff plan (`GET /api/v1/navigation/placements/plan`).
 * Opaque keys must be unique across both `changes` and optional `timeline_changes`.
 */
export function decodePlacementPlan(
  raw: Record<string, Object> | undefined,
  expectedOwner: UIPlacementOwnerRef,
  expectedScope: string,
  expectedSource: UIPlacementPlanSource,
): UIPlacementPlan | undefined {
  if (!raw || typeof raw !== 'object') return undefined;
  const owner = placementOwner(raw['owner']);
  if (!owner || !samePlacementOwner(owner, expectedOwner)) return undefined;
  const revision = raw['revision'];
  const scope = raw['scope'];
  const digest = raw['plan_digest'];
  const rawSource = raw['source'] as UIPlacementPlanSource | undefined;
  const rawChanges = raw['changes'];
  if (typeof revision !== 'string' || !revision ||
    typeof scope !== 'string' || scope !== expectedScope ||
    typeof digest !== 'string' || !digest ||
    !rawSource || typeof rawSource !== 'object' ||
    typeof rawSource.kind !== 'string' || !VALID_PLAN_SOURCE_KINDS.has(rawSource.kind) ||
    rawSource.kind !== expectedSource.kind ||
    !Array.isArray(rawChanges)) {
    return undefined;
  }
  if (expectedSource.kind === 'preset' && rawSource.preset_id !== expectedSource.preset_id) return undefined;
  if (expectedSource.kind === 'recommendation' && rawSource.preset_id !== undefined && rawSource.preset_id !== '') {
    return undefined;
  }
  const source: UIPlacementPlanSource = { kind: rawSource.kind as UIPlacementPlanSourceKind };
  if (typeof rawSource.preset_id === 'string' && rawSource.preset_id.length > 0) source.preset_id = rawSource.preset_id;

  const changes: UIPlacementPlanChange[] = [];
  const seenKeys = new Set<string>();
  for (const item of rawChanges as Object[]) {
    const candidate = item as UIPlacementPlanChange | undefined;
    if (!candidate || typeof candidate !== 'object' ||
      typeof candidate.key !== 'string' || !candidate.key || seenKeys.has(candidate.key) ||
      typeof candidate.region_id !== 'string' || !candidate.region_id ||
      typeof candidate.leaf !== 'string' || !VALID_PLAN_LEAVES.has(candidate.leaf) ||
      typeof candidate.write_scope !== 'string' || !candidate.write_scope ||
      typeof candidate.state !== 'string' || !VALID_PLAN_STATES.has(candidate.state) ||
      !candidate.target || typeof candidate.target !== 'object') {
      return undefined;
    }
    seenKeys.add(candidate.key);
    const change: UIPlacementPlanChange = {
      key: candidate.key,
      region_id: candidate.region_id,
      leaf: candidate.leaf as UIPlacementLeaf,
      write_scope: candidate.write_scope,
      target: candidate.target,
      state: candidate.state as UIPlacementPlanChangeState,
    };
    if (typeof candidate.id === 'string' && candidate.id.length > 0) change.id = candidate.id;
    if (candidate.current && typeof candidate.current === 'object') change.current = candidate.current;
    changes.push(change);
  }

  const plan: UIPlacementPlan = { owner, revision, scope, source, plan_digest: digest, changes };

  const rawTimelineChanges = raw['timeline_changes'];
  if (rawTimelineChanges !== undefined) {
    if (!Array.isArray(rawTimelineChanges)) return undefined;
    const timelineChanges: UIPlacementTimelinePlanChange[] = [];
    for (const item of rawTimelineChanges as Object[]) {
      const candidate = item as UIPlacementTimelinePlanChange | undefined;
      if (!candidate || typeof candidate !== 'object' ||
        typeof candidate.key !== 'string' || !candidate.key || seenKeys.has(candidate.key) ||
        typeof candidate.class_id !== 'string' || !candidate.class_id ||
        typeof candidate.write_scope !== 'string' || !candidate.write_scope ||
        typeof candidate.target !== 'string' || !VALID_TIMELINE_POSITIONS.has(candidate.target) ||
        typeof candidate.state !== 'string' || !VALID_PLAN_STATES.has(candidate.state)) {
        return undefined;
      }
      if (candidate.current !== undefined &&
        (typeof candidate.current !== 'string' || !VALID_TIMELINE_POSITIONS.has(candidate.current))) {
        return undefined;
      }
      seenKeys.add(candidate.key);
      const timelineChange: UIPlacementTimelinePlanChange = {
        key: candidate.key,
        class_id: candidate.class_id as UIPlacementTimelineClassID,
        write_scope: candidate.write_scope,
        target: candidate.target as UIPlacementTimelinePosition,
        state: candidate.state as UIPlacementPlanChangeState,
      };
      if (candidate.current !== undefined) timelineChange.current = candidate.current as UIPlacementTimelinePosition;
      timelineChanges.push(timelineChange);
    }
    plan.timeline_changes = timelineChanges;
  }

  return plan;
}
