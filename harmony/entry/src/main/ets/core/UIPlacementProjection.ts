import { parseUIPlacementVisibility } from '../models/UIPlacementsWire';
import type {
  UIPlacementApplyPlan,
  UIPlacementBucket,
  UIPlacementConfirmation,
  UIPlacementEntry,
  UIPlacementEntryChoices,
  UIPlacementID,
  UIPlacementLayout,
  UIPlacementLeaf,
  UIPlacementOp,
  UIPlacementPatch,
  UIPlacementPlan,
  UIPlacementPlanChange,
  UIPlacementPlanValue,
  UIPlacementPresetID,
  UIPlacementRecommendation,
  UIPlacementRegionID,
  UIPlacementTarget,
  UIPlacementTimelinePlanChange,
  UIPlacementUndoGroupedAdoption,
  UIPlacementVariantID,
  UIPlacementVisibility,
} from '../models/UIPlacementsWire';
import type { UIPlacementEditorStatus } from './UIPlacementReads';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';
import { findResolvedRegion, resolveRegionWithFallback } from './UIPlacementResolve';
import type { HarmonyReleasedEntry, HarmonyReleasedRegion } from './UIPlacementResolve';

export type UIPlacementFormFactor = 'compact' | 'regular';

export function harmonyPlacementScope(formFactor: UIPlacementFormFactor): string {
  return 'harmony:' + formFactor;
}

export interface UIPlacementRegion {
  id: UIPlacementRegionID;
  entries: readonly UIPlacementID[];
  variants: readonly UIPlacementVariantID[];
}

export interface ProjectedPlacementBucket extends UIPlacementBucket {
  entry_choices?: UIPlacementEntryChoices[];
}

function layers(sheet: readonly UIPlacementBucket[], region: UIPlacementRegionID, scopes: readonly string[]): UIPlacementBucket[] {
  const result: UIPlacementBucket[] = [];
  for (const scope of scopes) {
    const layer = sheet.find((bucket: UIPlacementBucket) => bucket?.scope === scope && bucket.region_id === region);
    if (layer) result.push(layer);
  }
  return result;
}

// A partial order moves only the named entries, leaving the other slots in place.
function applyOrder(ids: string[], order: readonly string[]): string[] {
  const available = new Set(ids);
  const ranked = new Set(order.filter((id: string) => available.has(id)));
  const ordered = Array.from(ranked);
  let index = 0;
  return ids.map((id: string) => ranked.has(id) ? ordered[index++] : id);
}

// The server appends dormant anchors before the first permutation. Only the caller knows which entries to show.
function orderWithAnchors(entryIds: readonly UIPlacementID[], orders: readonly UIPlacementID[][]): UIPlacementID[] {
  const members = new Set(entryIds);
  for (const order of orders) {
    for (const id of order) members.add(id);
  }
  let ids = Array.from(members);
  for (const order of orders) {
    if (order.length > 1) ids = applyOrder(ids, order);
  }
  return ids;
}

function acceptedOrder(entryIds: readonly UIPlacementID[], buckets: readonly UIPlacementBucket[]): UIPlacementID[] {
  return orderWithAnchors(entryIds, buckets.map((bucket: UIPlacementBucket) => Array.isArray(bucket.order) ? bucket.order : []));
}

function combine(region: UIPlacementRegion, scope: string, buckets: UIPlacementBucket[]): UIPlacementBucket {
  const byId = new Map<UIPlacementID, UIPlacementEntry>();
  const result: UIPlacementBucket = { region_id: region.id, scope, entries: [] };
  for (const bucket of buckets) {
    for (const entry of Array.isArray(bucket.entries) ? bucket.entries : []) {
      if (!entry || !region.entries.includes(entry.id)) continue;
      let accepted = byId.get(entry.id);
      if (!accepted) {
        accepted = { id: entry.id };
        byId.set(entry.id, accepted);
      }
      if (Array.isArray(entry.binding?.hosts)) accepted.binding = entry.binding;
      if (entry.slot !== undefined) accepted.slot = entry.slot;
      if (entry.variant !== undefined) accepted.variant = entry.variant;
      if (entry.visibility !== undefined) {
        const visibility = parseUIPlacementVisibility(entry.visibility);
        if (typeof visibility === 'string') accepted.visibility = visibility;
      }
    }
    if (bucket.limit !== undefined && Number.isInteger(bucket.limit) && bucket.limit >= 0) result.limit = bucket.limit;
    if (bucket.variant !== undefined && region.variants.includes(bucket.variant)) result.variant = bucket.variant;
  }

  const ids = acceptedOrder(Array.from(byId.keys()), buckets);
  result.entries = ids.filter((id: UIPlacementID) => byId.has(id)).map((id: UIPlacementID) => byId.get(id)!);
  return result;
}

export function resolveUIPlacementBuckets(region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  baseline: readonly UIPlacementBucket[], overrides: readonly UIPlacementBucket[] = []): UIPlacementBucket {
  const clientScope = harmonyPlacementScope(formFactor);
  const scopes = ['global', formFactor, clientScope];
  return combine(region, clientScope, [
    ...layers(baseline, region.id, scopes),
    ...layers(overrides, region.id, scopes),
  ]);
}

/** The recommendation supplies current availability. Presentation leaves come from the accepted layout. */
export function projectUIPlacements(layout: UIPlacementLayout, recommendation: UIPlacementRecommendation,
  region: UIPlacementRegion, formFactor: UIPlacementFormFactor): ProjectedPlacementBucket {
  const accepted: ProjectedPlacementBucket = resolveUIPlacementBuckets(region, formFactor, layout.baseline, layout.overrides);
  const active = resolveUIPlacementBuckets(region, formFactor, recommendation.baseline);
  const entries: UIPlacementEntry[] = [];
  for (const entry of accepted.entries ?? []) {
    const binding = entry.binding;
    if (!entry.visibility || !binding?.hosts.includes('harmony')) continue;
    const available = active.entries?.find((candidate: UIPlacementEntry) => candidate.id === entry.id);
    if (!available?.binding?.hosts.includes('harmony')) continue;
    entry.binding = { group: binding.group, hosts: ['harmony'] };
    entries.push(entry);
  }
  accepted.entries = entries;
  if (Array.isArray(recommendation.entry_choices)) {
    const byId = new Map<UIPlacementID, UIPlacementEntryChoices>();
    for (const scope of ['global', formFactor, accepted.scope]) {
      for (const choice of recommendation.entry_choices) {
        if (choice.scope !== scope || choice.region_id !== region.id || !hasHarmonyBinding(entryIn(active, choice.id))) continue;
        let merged = byId.get(choice.id);
        if (!merged) {
          merged = { scope: accepted.scope, region_id: region.id, id: choice.id };
          byId.set(choice.id, merged);
        }
        if (choice.slots !== undefined) merged.slots = choice.slots;
        if (choice.variants !== undefined) merged.variants = choice.variants;
        if (choice.visibilities !== undefined) merged.visibilities = choice.visibilities;
      }
    }
    accepted.entry_choices = Array.from(byId.values());
  }
  return accepted;
}

export type UIPlacementChoice = UIPlacementVisibility | 'restore';

export interface UIPlacementOption {
  id: UIPlacementID;
  label: string;
  defaultVisibility: UIPlacementVisibility;
  // An existing native menu can predate its first accepted Hub binding.
  unboundVisibility?: UIPlacementVisibility;
  fixedOrder?: boolean;
  menuOnly?: boolean;
}

export interface UIPlacementRow {
  region: UIPlacementRegion;
  id: UIPlacementID;
  label: string;
  visibility: UIPlacementVisibility;
  canEdit: boolean;
  canRestore: boolean;
  menuOnly?: boolean;
  moveUp?: UIPlacementID;
  moveDown?: UIPlacementID;
}

export interface NativePlacementActions {
  visibility: Map<UIPlacementID, UIPlacementVisibility>;
  edited: Set<UIPlacementID>;
  /** Explicit order leaves from `read.layout.baseline` / `read.layout.overrides` for this host scope. */
  orders: UIPlacementID[][];
  presentation?: ProjectedPlacementBucket;
}

/** Use server `resolved` when present; otherwise merge released constants with `effective`/projected layout. */
export function nativePlacementActions(read: UIPlacementRead | undefined, region: UIPlacementRegion,
  formFactor: UIPlacementFormFactor, options: readonly UIPlacementOption[], pinOnlyOnEdit: boolean): NativePlacementActions {
  const visibility = new Map<UIPlacementID, UIPlacementVisibility>();
  for (const option of options) visibility.set(option.id, option.unboundVisibility ?? option.defaultVisibility);
  const edited = new Set<UIPlacementID>();
  const orders: UIPlacementID[][] = [];
  if (!read) return { visibility, edited, orders };
  const clientScope = harmonyPlacementScope(formFactor);
  const scopes = ['global', formFactor, clientScope];
  for (const bucket of [...layers(read.layout.baseline, region.id, scopes), ...layers(read.layout.overrides, region.id, scopes)]) {
    if (Array.isArray(bucket.order) && bucket.order.length) orders.push(bucket.order);
  }
  const serverResolved = findResolvedRegion(read.resolved, clientScope, region.id);
  if (serverResolved) {
    // Only core/conversation.header enforces a numeric limit; nativePlacementActions keeps with/without-resolved parity without static limit trimming.
    const released: HarmonyReleasedRegion = {
      regionId: region.id,
      countRule: 'none',
      entries: options.map((option: UIPlacementOption): HarmonyReleasedEntry => ({
        id: option.id,
        visibility: option.unboundVisibility ?? option.defaultVisibility,
      })),
    };
    const resolved = resolveRegionWithFallback(read, clientScope, released).bucket;
    const presentationEntries: UIPlacementEntry[] = [];
    for (const entry of resolved.entries) {
      if (entry.source === 'override') edited.add(entry.id);
      if (pinOnlyOnEdit && entry.visibility === 'pinned' && visibility.get(entry.id) === 'more' && entry.source !== 'override') {
        // Preserve native menu-only safety until explicitly overridden.
      } else {
        visibility.set(entry.id, entry.visibility);
      }
      const wireEntry: UIPlacementEntry = { id: entry.id, visibility: entry.visibility, binding: { hosts: ['harmony'] } };
      if (entry.slot !== undefined) wireEntry.slot = entry.slot;
      if (entry.variant !== undefined) wireEntry.variant = entry.variant;
      presentationEntries.push(wireEntry);
    }
    let presentation: ProjectedPlacementBucket | undefined;
    if (read.entryPresentation) {
      const projected = projectUIPlacements(read.layout, read.recommendation, region, formFactor);
      presentation = {
        scope: resolved.scope,
        region_id: resolved.region_id,
        entries: presentationEntries,
        limit: resolved.limit,
        variant: resolved.variant,
        indent: resolved.indent,
        entry_choices: projected.entry_choices,
      };
    }
    return { visibility, edited, orders, presentation };
  }
  const projected = projectUIPlacements(read.layout, read.recommendation, region, formFactor);
  const overrides = resolveUIPlacementBuckets(region, formFactor, [], read.layout.overrides);
  for (const entry of projected.entries ?? []) {
    if (hasVisibilityOverride(overrides, entry.id)) edited.add(entry.id);
    // A Web baseline can already pin a message action when HarmonyOS adopts only its binding.
    if (pinOnlyOnEdit && entry.visibility === 'pinned' && visibility.get(entry.id) === 'more' && !edited.has(entry.id)) continue;
    if (entry.visibility) visibility.set(entry.id, entry.visibility);
  }
  return { visibility, edited, orders, presentation: read.entryPresentation ? projected : undefined };
}

export function nativeActionOrder(ids: string[], layout: NativePlacementActions): string[] {
  if (layout.orders.length === 0) return ids;
  const visible = new Set(ids);
  return orderWithAnchors(ids, layout.orders).filter((id: string) => visible.has(id));
}

function hasHarmonyBinding(entry: UIPlacementEntry | undefined): boolean {
  return entry?.binding?.hosts.includes('harmony') === true;
}

export function entryIn(bucket: UIPlacementBucket | undefined, id: UIPlacementID): UIPlacementEntry | undefined {
  return Array.isArray(bucket?.entries) ? bucket.entries.find((entry: UIPlacementEntry) => entry?.id === id) : undefined;
}

export function scopedOverride(read: UIPlacementRead, region: UIPlacementRegion, formFactor: UIPlacementFormFactor): UIPlacementBucket | undefined {
  return read.layout.overrides.find((bucket: UIPlacementBucket) =>
    bucket?.scope === harmonyPlacementScope(formFactor) && bucket.region_id === region.id);
}

function hasVisibilityOverride(bucket: UIPlacementBucket | undefined, id: UIPlacementID): boolean {
  const visibility = entryIn(bucket, id)?.visibility;
  return visibility !== undefined && typeof parseUIPlacementVisibility(visibility) === 'string';
}

export function placementEditorWritable(status: UIPlacementEditorStatus): boolean {
  return status === 'ready' || status === 'conflict' || status === 'failed';
}

export function harmonyPlacementRows(read: UIPlacementRead | undefined, region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  status: UIPlacementEditorStatus, options: readonly UIPlacementOption[], native?: NativePlacementActions): UIPlacementRow[] {
  const projected = read && !native ? projectUIPlacements(read.layout, read.recommendation, region, formFactor) : undefined;
  const recommended = read ? resolveUIPlacementBuckets(region, formFactor, read.recommendation.baseline) : undefined;
  const override = read ? scopedOverride(read, region, formFactor) : undefined;
  const writable = !!read?.recommendation.digest && placementEditorWritable(status);
  const ids = options.map((option: UIPlacementOption) => option.id);
  const ordered = native ? nativeActionOrder(ids, native) : applyOrder(ids, (projected?.entries ?? []).map((entry: UIPlacementEntry) => entry.id));
  const byID = new Map(options.map((option: UIPlacementOption): [UIPlacementID, UIPlacementOption] => [option.id, option]));
  const last = new Map<UIPlacementVisibility, UIPlacementRow>();
  return ordered.map((id: UIPlacementID): UIPlacementRow => {
    const option = byID.get(id)!;
    const canEdit = writable && hasHarmonyBinding(entryIn(recommended, option.id));
    const visibility = native?.visibility.get(id) ?? entryIn(projected, id)?.visibility ?? option.defaultVisibility;
    const row: UIPlacementRow = {
      region, id, label: option.label, visibility, canEdit, canRestore: canEdit && hasVisibilityOverride(override, id),
    };
    if (option.menuOnly) row.menuOnly = true;
    if (!option.fixedOrder && (visibility === 'pinned' || (native && visibility === 'more')) &&
      hasHarmonyBinding(entryIn(recommended, id))) {
      const previous = last.get(visibility);
      if (previous) {
        row.moveUp = previous.id;
        previous.moveDown = id;
      }
      last.set(visibility, row);
    }
    return row;
  });
}

export function placementMovePatch(read: UIPlacementRead, formFactor: UIPlacementFormFactor,
  row: UIPlacementRow, delta: -1 | 1): UIPlacementPatch | undefined {
  const neighbor = delta < 0 ? row.moveUp : row.moveDown;
  if (!row.canEdit || !neighbor) return undefined;
  const target: UIPlacementTarget = {
    scope: harmonyPlacementScope(formFactor), region_id: row.region.id, id: delta < 0 ? row.id : neighbor,
  };
  const anchor: UIPlacementTarget = { ...target, id: delta < 0 ? neighbor : row.id };
  const operations = placementBindingOperations(read, row.region, formFactor, target, row.visibility);
  operations.push(...placementBindingOperations(read, row.region, formFactor, anchor, row.visibility));
  operations.push({ op: 'move_before', target, before_id: anchor.id! });
  return { owner: read.layout.owner, revision: read.layout.revision, operations };
}

export function placementResetPatch(read: UIPlacementRead, region: UIPlacementRegion,
  formFactor: UIPlacementFormFactor): UIPlacementPatch | undefined {
  const overrides = scopedOverride(read, region, formFactor);
  if (!overrides || !read.recommendation.digest) return undefined;
  const recommended = resolveUIPlacementBuckets(region, formFactor, read.recommendation.baseline);
  const scope = harmonyPlacementScope(formFactor);
  const operations: UIPlacementOp[] = [];
  for (const id of region.entries) {
    if (!hasHarmonyBinding(entryIn(recommended, id))) continue;
    const target: UIPlacementTarget = { scope, region_id: region.id, id };
    if (hasVisibilityOverride(overrides, id)) operations.push({ op: 'clear_override', target, leaf: 'visibility' });
    if (overrides.order?.includes(id)) operations.push({ op: 'clear_override', target, leaf: 'order' });
  }
  if (overrides.limit !== undefined && recommended.entries?.some(hasHarmonyBinding)) {
    operations.push({ op: 'clear_override', target: { scope, region_id: region.id }, leaf: 'limit' });
  }
  // The placement protocol caps a transaction at 64 operations. Large prompt libraries can need another transaction.
  return operations.length ? { owner: read.layout.owner, revision: read.layout.revision, operations: operations.slice(0, 64) } : undefined;
}

export function placementBindingOperations(read: UIPlacementRead, region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  target: UIPlacementTarget, adoptVisibility?: UIPlacementVisibility): UIPlacementOp[] {
  const accepted = resolveUIPlacementBuckets(region, formFactor, read.layout.baseline, read.layout.overrides);
  const entry = entryIn(accepted, target.id!);
  if (hasHarmonyBinding(entry)) return [];
  const confirmed: UIPlacementConfirmation[] = [{ target, leaf: 'binding' }];
  if (adoptVisibility && entry?.visibility !== undefined && entry.visibility !== adoptVisibility) {
    confirmed.push({ target, leaf: 'visibility' });
  }
  return [{ op: 'adopt_recommendation', revision: read.layout.revision, recommendation_digest: read.recommendation.digest, confirmed }];
}

export function placementVisibilityPatch(read: UIPlacementRead, region: UIPlacementRegion, formFactor: UIPlacementFormFactor,
  id: UIPlacementID, choice: UIPlacementChoice, adoptNativeDefault: boolean = false): UIPlacementPatch | undefined {
  const recommended = resolveUIPlacementBuckets(region, formFactor, read.recommendation.baseline);
  const recommendation = entryIn(recommended, id);
  if (!read.recommendation.digest || !hasHarmonyBinding(recommendation)) return undefined;
  const target: UIPlacementTarget = { scope: harmonyPlacementScope(formFactor), region_id: region.id, id };
  const revision = read.layout.revision;
  const operations: UIPlacementOp[] = [];
  if (choice === 'restore') {
    if (!hasVisibilityOverride(scopedOverride(read, region, formFactor), id)) return undefined;
    operations.push({ op: 'clear_override', target, leaf: 'visibility' });
  } else {
    operations.push(...placementBindingOperations(read, region, formFactor, target, adoptNativeDefault ? recommendation?.visibility : undefined));
    operations.push({ op: 'set_visibility', target, visibility: choice });
  }
  return { owner: read.layout.owner, revision, operations };
}

export const COMPACT_FOCUS_PRESET_ID: UIPlacementPresetID = 'compact_focus';

// Build the single-step protected undo. It carries only the revision and never a preset_id: the server
// restores the exact pre-image from its side and rejects any concurrent revision mismatch.
export function protectedUndoPatch(read: UIPlacementRead | undefined): UIPlacementPatch | undefined {
  const marker = read?.protectedUndo;
  if (!read || !marker || marker.revision !== read.layout.revision) return undefined;
  const operation: UIPlacementUndoGroupedAdoption = { op: 'undo_grouped_adoption', revision: marker.revision };
  return { owner: read.layout.owner, revision: marker.revision, operations: [operation] };
}

// --- Server-computed diff plans (`ui_placements_plan_v1`, Contract 2.2) -----------------------------
// Clients never compute recommendation or preset diffs locally and treat `change.key` as an opaque string.

export interface ServerPlanRegionGroup {
  readonly regionId: UIPlacementRegionID;
  readonly changes: readonly UIPlacementPlanChange[];
}

/** Return every opaque key in a server plan across both `changes` and optional `timeline_changes`. */
export function planAllKeys(plan: UIPlacementPlan): string[] {
  const keys = plan.changes.map((change: UIPlacementPlanChange) => change.key);
  for (const timelineChange of plan.timeline_changes ?? []) keys.push(timelineChange.key);
  return keys;
}

/** Return opaque keys eligible for one-click preset application: excludes `dormant` items. */
export function presetApplicableKeys(plan: UIPlacementPlan): string[] {
  const keys: string[] = [];
  for (const change of plan.changes) {
    if (change.state !== 'dormant') keys.push(change.key);
  }
  for (const timelineChange of plan.timeline_changes ?? []) {
    if (timelineChange.state !== 'dormant') keys.push(timelineChange.key);
  }
  return keys;
}

/** Number of changes a preset will actually submit (excluding `dormant` items). */
export function presetChangeCount(plan: UIPlacementPlan): number {
  return presetApplicableKeys(plan).length;
}

/** Total number of selectable changes in a server plan (`changes` + `timeline_changes`). */
export function planTotalChangeCount(plan: UIPlacementPlan): number {
  return plan.changes.length + (plan.timeline_changes?.length ?? 0);
}

/** Default-checked opaque keys from a server plan (`changes` and `timeline_changes`): `new`/`update` selected. */
export function defaultSelectedPlanKeys(plan: UIPlacementPlan): Set<string> {
  const keys = new Set<string>();
  for (const change of plan.changes) {
    if (change.state === 'new' || change.state === 'update') keys.add(change.key);
  }
  for (const timelineChange of plan.timeline_changes ?? []) {
    if (timelineChange.state === 'new' || timelineChange.state === 'update') keys.add(timelineChange.key);
  }
  return keys;
}

/** Group server plan changes by `region_id`, preserving server order. */
export function groupPlanChangesByRegion(plan: UIPlacementPlan): ServerPlanRegionGroup[] {
  const order: UIPlacementRegionID[] = [];
  const byRegion = new Map<UIPlacementRegionID, UIPlacementPlanChange[]>();
  for (const change of plan.changes) {
    let list = byRegion.get(change.region_id);
    if (!list) {
      list = [];
      byRegion.set(change.region_id, list);
      order.push(change.region_id);
    }
    list.push(change);
  }
  return order.map((regionId: UIPlacementRegionID): ServerPlanRegionGroup => ({
    regionId,
    changes: byRegion.get(regionId)!,
  }));
}

export function planOverrideCount(plan: UIPlacementPlan): number {
  let count = 0;
  for (const change of plan.changes) {
    if (change.state === 'overrides') count++;
  }
  for (const timelineChange of plan.timeline_changes ?? []) {
    if (timelineChange.state === 'overrides') count++;
  }
  return count;
}

/** Number of global-scope changes a preset will actually submit (excluding `dormant` items). */
export function presetGlobalChangeCount(plan: UIPlacementPlan): number {
  let count = 0;
  for (const change of plan.changes) {
    if (change.write_scope === 'global' && change.state !== 'dormant') count++;
  }
  for (const timelineChange of plan.timeline_changes ?? []) {
    if (timelineChange.write_scope === 'global' && timelineChange.state !== 'dormant') count++;
  }
  return count;
}

/** Format a non-order server plan leaf value (`current` or `target`) into a compact raw token for UI labeling. */
export function formatPlanValue(value: UIPlacementPlanValue | undefined, leaf?: UIPlacementLeaf): string | undefined {
  if (!value) return undefined;
  if (leaf === 'entry_variant' && value.entry_variant !== undefined) return value.entry_variant;
  if (leaf === 'slot' && value.slot !== undefined) return value.slot;
  if (leaf === 'variant' && value.variant !== undefined) return value.variant;
  if (value.visibility !== undefined) return value.visibility;
  if (value.entry_variant !== undefined) return value.entry_variant;
  if (value.variant !== undefined) return value.variant;
  if (value.slot !== undefined) return value.slot;
  if (value.limit !== undefined) return String(value.limit);
  if (value.indent !== undefined) {
    return String(value.indent.heading_units ?? 0) + ':' +
      String(value.indent.row_units ?? 0) + ':' +
      String(value.indent.anchor ?? 'disclosure');
  }
  return undefined;
}

/** Format a server plan leaf value (`current` or `target`) for user-facing display, resolving `order` IDs via `entryLabel`. */
export function formatPlanValueLabel(
  regionId: UIPlacementRegionID,
  value: UIPlacementPlanValue | undefined,
  leaf: UIPlacementLeaf,
  entryLabel: (regionId: UIPlacementRegionID, entryId: UIPlacementID) => string,
  valueLabel: (value: string | undefined) => string,
): string | undefined {
  if (!value) return undefined;
  if (leaf === 'order') {
    if (!Array.isArray(value.order) || value.order.length === 0) return undefined;
    return value.order.map((id: UIPlacementID) => entryLabel(regionId, id)).join(' · ');
  }
  const raw = formatPlanValue(value, leaf);
  if (raw !== undefined) return valueLabel(raw);
  if (Array.isArray(value.order) && value.order.length > 0) {
    return value.order.map((id: UIPlacementID) => entryLabel(regionId, id)).join(' · ');
  }
  return undefined;
}

/**
 * Build the batch-exclusive `apply_plan` PATCH for selected opaque keys from a server-computed plan
 * across both `plan.changes` and optional `plan.timeline_changes`.
 * Fails closed (`undefined`) when the Hub lacks `ui_placements_plan_v1`, the plan owner/revision is stale,
 * or no valid opaque keys from the plan are selected.
 */
export function applyServerPlanPatch(
  read: UIPlacementRead | undefined,
  plan: UIPlacementPlan | undefined,
  selectedKeys: readonly string[],
): UIPlacementPatch | undefined {
  if (!read || read.planSupported !== true || !plan || !plan.plan_digest) return undefined;
  if (plan.revision !== read.layout.revision) return undefined;
  if (plan.owner.kind !== read.layout.owner.kind ||
    plan.owner.hub_scope !== read.layout.owner.hub_scope ||
    plan.owner.manager_id !== read.layout.owner.manager_id) {
    return undefined;
  }
  const validKeys = new Set<string>(planAllKeys(plan));
  const selected: string[] = [];
  const seen = new Set<string>();
  for (const key of selectedKeys) {
    if (!validKeys.has(key) || seen.has(key)) continue;
    seen.add(key);
    selected.push(key);
  }
  if (selected.length === 0) return undefined;
  const op: UIPlacementApplyPlan = {
    op: 'apply_plan',
    revision: plan.revision,
    plan_digest: plan.plan_digest,
    scope: plan.scope,
    source: plan.source,
    selected,
  };
  return { owner: read.layout.owner, revision: plan.revision, operations: [op] };
}

/** Owner + form-factor + recommendation digest key used to dismiss a recommendation notice until a new recommendation arrives. */
export function overallRecommendationDismissKey(scopeKey: string, formFactor: UIPlacementFormFactor,
  recommendationDigest: string): string {
  return JSON.stringify([scopeKey, formFactor, recommendationDigest]);
}
