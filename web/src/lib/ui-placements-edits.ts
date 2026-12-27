import { ApiError, HubTimeoutError, isNetworkFailure } from "./api";
import { acceptedPlacementOrder, scopeLayers } from "./ui-placements-projection";
import { effectiveUIPlacements } from "./ui-placements-effective";
import type { PublicPlacementPatchResult, PublicPlacementReadOnlyReason, PublicPlacements } from "./ui-placements-client";
import {
  uIPlacementPresetID,
  type UIPlacementAdoptRecommendation, type UIPlacementAdoptTimelineBaseline, type UIPlacementApplyPlan,
  type UIPlacementBucket,
  type UIPlacementClearTimelineOverride, type UIPlacementConfirmation,
  type UIPlacementID,
  type UIPlacementLeaf, type UIPlacementOp, type UIPlacementPlan, type UIPlacementPlanChange, type UIPlacementPlanChangeState,
  type UIPlacementPresetID,
  type UIPlacementRegionID,
  type UIPlacementRevision, type UIPlacementScope, type UIPlacementSetTimelinePosition,
  type UIPlacementSetTimelineScene, type UIPlacementSwitchTemplate, type UIPlacementTakeOverTimeline, type UIPlacementTarget,
  type UIPlacementTimelineBucket,
  type UIPlacementTimelineClassID, type UIPlacementTimelineDisclosure, type UIPlacementTimelineGrouping,
  type UIPlacementTimelineLeaf, type UIPlacementTimelinePlanChange, type UIPlacementTimelinePosition, type UIPlacementTimelineStyle,
  type UIPlacementUndoGroupedAdoption,
} from "./ui-placements-wire";

type LocalTarget = Omit<UIPlacementTarget, "scope"> & { scope?: UIPlacementScope };
type ScopedEdit<Op extends UIPlacementOp> =
  Op extends UIPlacementAdoptRecommendation
    ? Omit<Op, "confirmed"> & { confirmed: readonly (Omit<UIPlacementConfirmation, "target"> & { target: LocalTarget })[] }
    : Op extends UIPlacementUndoGroupedAdoption | UIPlacementAdoptTimelineBaseline | UIPlacementApplyPlan | UIPlacementTakeOverTimeline | UIPlacementSwitchTemplate
      ? Op
      : Op extends { target: UIPlacementTarget }
        ? Omit<Op, "target"> & { target: LocalTarget }
        : Op extends { scope: UIPlacementScope }
          ? Omit<Op, "scope"> & { scope?: UIPlacementScope }
          : never;

/** The writer supplies the selected scope to every target or timeline op in the atomic batch that omits an explicit scope. */
export type UIPlacementEdit = ScopedEdit<UIPlacementOp>;

export function scopePlacementEdit(edit: UIPlacementEdit, scope: UIPlacementScope): UIPlacementOp {
  if (edit.op === "adopt_recommendation") {
    return {
      ...edit,
      confirmed: edit.confirmed.map((row) => ({ ...row, target: { ...row.target, scope: row.target.scope ?? scope } })),
    };
  }
  if ("target" in edit) return { ...edit, target: { ...edit.target, scope: edit.target.scope ?? scope } };
  if ("revision" in edit) return edit;
  return { ...edit, scope: edit.scope ?? scope };
}

type PatchConflictReason = Extract<PublicPlacementPatchResult, { status: "conflict" }>["reason"];

export function patchConflict(error: unknown): PatchConflictReason | undefined {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "revision_conflict":
      case "recommendation_conflict":
      case "plan_conflict":
      case "anchor_unavailable":
        return error.code;
    }
    if (error.status === 413) return "payload_too_large";
    if (error.status === 409) return "conflict";
    if (error.status >= 500) return "outcome_unknown";
  }
  if (error instanceof HubTimeoutError || isNetworkFailure(error)) return "outcome_unknown";
}

export async function resolveConflict(
  initial: Extract<PublicPlacementPatchResult, { status: "conflict" }>,
  base: PublicPlacements,
  scoped: readonly UIPlacementOp[],
  presetId: UIPlacementPresetID | undefined,
  isCurrent: () => boolean,
  getReadOnly: () => PublicPlacementReadOnlyReason | undefined,
  readLatest: () => Promise<PublicPlacements | undefined>,
  readOnlyFromError: (error: unknown) => PublicPlacementReadOnlyReason | undefined,
  resend: (revision: UIPlacementRevision) => Promise<PublicPlacementPatchResult>,
): Promise<PublicPlacementPatchResult> {
  if (initial.reason === "payload_too_large") {
    return initial;
  }
  let result: PublicPlacementPatchResult = initial;
  for (let replays = 0; result.status === "conflict"; replays++) {
    let latest: PublicPlacements | undefined;
    try {
      latest = await readLatest();
    } catch (refreshError) {
      if (!isCurrent()) return { status: "read_only", reason: "owner_changed" };
      const ro = readOnlyFromError(refreshError);
      if (ro) return { status: "read_only", reason: ro };
      return { ...result, refreshError };
    }
    if (!isCurrent()) return { status: "read_only", reason: "owner_changed" };
    const ro = getReadOnly();
    if (ro || !latest) return { status: "read_only", reason: ro ?? "not_ready" };
    if (
      replays > 0 ||
      Boolean(presetId) ||
      result.reason === "outcome_unknown" ||
      result.reason === "recommendation_conflict" ||
      result.reason === "plan_conflict" ||
      !canReplayPlacementEdits(base, latest, scoped)
    ) {
      return { ...result, latest };
    }
    result = await resend(latest.layout.revision);
  }
  return result;
}

/** Return the server-protected single-step undo edit when the current revision carries a matching marker. */
export function buildUndoGroupedAdoptionEdit(
  snapshot: PublicPlacements | undefined,
): UIPlacementUndoGroupedAdoption | undefined {
  if (!snapshot?.protected_undo) return undefined;
  if (snapshot.protected_undo.revision !== snapshot.layout.revision) return undefined;
  return { op: "undo_grouped_adoption", revision: snapshot.layout.revision };
}

/** Return the atomic baseline adoption edit for the negotiated timeline recommendation, if offered. */
export function buildAdoptTimelineBaselineEdit(
  snapshot: PublicPlacements | undefined,
): UIPlacementAdoptTimelineBaseline | undefined {
  if (!snapshot?.recommendation.timeline || !snapshot.layout.revision || !snapshot.recommendation.digest) {
    return undefined;
  }
  return {
    op: "adopt_timeline_baseline",
    revision: snapshot.layout.revision,
    recommendation_digest: snapshot.recommendation.digest,
  };
}

/** Whether a server diff-plan change (region or timeline) is selected by default (`new` and `update` only; `overrides` and `dormant` stay unchecked). */
export function isPlanChangeDefaultSelected(change: { state: UIPlacementPlanChangeState }): boolean {
  return change.state === "new" || change.state === "update";
}

/** Return every selectable item (region changes plus optional timeline changes) in a server-computed plan. */
export function allPlanChangeItems(
  plan: UIPlacementPlan,
): readonly (UIPlacementPlanChange | UIPlacementTimelinePlanChange)[] {
  return plan.timeline_changes?.length ? [...plan.changes, ...plan.timeline_changes] : plan.changes;
}

/** Return the set of all opaque server keys across both `changes` and `timeline_changes`. */
export function allPlanKeys(plan: UIPlacementPlan): Set<string> {
  return new Set(allPlanChangeItems(plan).map((change) => change.key));
}

/** Return the set of opaque server keys checked by default across both `changes` and `timeline_changes`. */
export function defaultSelectedPlanKeys(plan: UIPlacementPlan): Set<string> {
  return new Set(allPlanChangeItems(plan).filter(isPlanChangeDefaultSelected).map((change) => change.key));
}

/** Filter a server-computed diff plan to one region while preserving its authoritative revision, digest, scope, and source. */
export function filterPlanByRegion(plan: UIPlacementPlan, regionId: UIPlacementRegionID): UIPlacementPlan {
  const { timeline_changes: _omitted, ...rest } = plan;
  return {
    ...rest,
    changes: plan.changes.filter((change) => change.region_id === regionId),
  };
}

/**
 * Build the batch-exclusive `apply_plan` operation from a server-computed plan and user-checked opaque keys.
 * Collects selected keys from both `changes` and `timeline_changes` verbatim without client-side parsing or synthesis.
 */
export function buildApplyPlanEdit(
  plan: UIPlacementPlan,
  selectedKeys: ReadonlySet<string>,
): UIPlacementApplyPlan | undefined {
  const selected: string[] = [];
  for (const change of allPlanChangeItems(plan)) {
    if (selectedKeys.has(change.key)) selected.push(change.key);
  }
  if (!selected.length) return undefined;
  return {
    op: "apply_plan",
    revision: plan.revision,
    plan_digest: plan.plan_digest,
    scope: plan.scope,
    source: plan.source,
    selected,
  };
}

export type InactiveTimelineChoice =
  | {
      key: string;
      scope: UIPlacementScope;
      kind: "position";
      classId: UIPlacementTimelineClassID;
      position: UIPlacementTimelinePosition;
    }
  | {
      key: string;
      scope: UIPlacementScope;
      kind: "initial_disclosure";
      value: UIPlacementTimelineDisclosure;
    }
  | {
      key: string;
      scope: UIPlacementScope;
      kind: "grouping";
      value: UIPlacementTimelineGrouping;
    }
  | {
      key: string;
      scope: UIPlacementScope;
      kind: "style";
      value: UIPlacementTimelineStyle;
    };

/**
 * List previously saved timeline overrides that have not yet taken effect because the public timeline is unadopted.
 * Returns an empty list once the timeline is already adopted.
 */
export function listInactiveTimelineChoices(snapshot: PublicPlacements | undefined): InactiveTimelineChoice[] {
  const timeline = snapshot?.layout.timeline;
  if (!timeline || timeline.adopted) return [];
  const items: InactiveTimelineChoice[] = [];
  for (const bucket of timeline.overrides) {
    for (const entry of bucket.entries ?? []) {
      if (entry.position === undefined) continue;
      items.push({
        key: `${bucket.scope}:position:${entry.class_id}`,
        scope: bucket.scope,
        kind: "position",
        classId: entry.class_id,
        position: entry.position,
      });
    }
    if (bucket.initial_disclosure !== undefined) {
      items.push({
        key: `${bucket.scope}:initial_disclosure`,
        scope: bucket.scope,
        kind: "initial_disclosure",
        value: bucket.initial_disclosure,
      });
    }
    if (bucket.grouping !== undefined) {
      items.push({
        key: `${bucket.scope}:grouping`,
        scope: bucket.scope,
        kind: "grouping",
        value: bucket.grouping,
      });
    }
    if (bucket.style !== undefined) {
      items.push({
        key: `${bucket.scope}:style`,
        scope: bucket.scope,
        kind: "style",
        value: bucket.style,
      });
    }
  }
  return items;
}

/**
 * Build an atomic `take_over_timeline` batch (always placing `take_over_timeline` first, followed by any initial
 * timeline edits requested on the user's first edit).
 */
export function buildTakeOverTimelineBatch(
  snapshot: PublicPlacements | undefined,
  opts: {
    keepInactiveChoices: boolean;
    followUpOps?: readonly UIPlacementEdit[];
  },
): UIPlacementEdit[] {
  if (!snapshot?.recommendation.timeline || !snapshot.layout.revision || !snapshot.recommendation.digest) {
    return [];
  }
  const takeOver: UIPlacementTakeOverTimeline = {
    op: "take_over_timeline",
    revision: snapshot.layout.revision,
    recommendation_digest: snapshot.recommendation.digest,
    keep_inactive_choices: opts.keepInactiveChoices,
  };
  return [takeOver, ...(opts.followUpOps ?? [])];
}

/** Build exact-scope `clear_timeline_override` operations for every recognized timeline override at `scope`. */
export function buildResetTimelineScopeOps(
  snapshot: PublicPlacements | undefined,
  scope: UIPlacementScope,
): UIPlacementEdit[] {
  const timeline = snapshot?.layout.timeline;
  const rec = snapshot?.recommendation.timeline;
  if (!timeline || !rec) return [];
  const catalogIds = new Set<string>(rec.catalog.map((entry) => entry.class_id));
  const ops: UIPlacementEdit[] = [];
  const clearedClasses = new Set<string>();
  let clearedDisclosure = false;
  let clearedGrouping = false;
  let clearedStyle = false;
  for (const bucket of timeline.overrides) {
    if (bucket.scope !== scope) continue;
    for (const entry of bucket.entries ?? []) {
      if (entry.position === undefined || !catalogIds.has(entry.class_id) || clearedClasses.has(entry.class_id)) continue;
      clearedClasses.add(entry.class_id);
      ops.push({ op: "clear_timeline_override", scope, leaf: "position", class_id: entry.class_id });
    }
    if (bucket.initial_disclosure !== undefined && !clearedDisclosure) {
      clearedDisclosure = true;
      ops.push({ op: "clear_timeline_override", scope, leaf: "initial_disclosure" });
    }
    if (bucket.grouping !== undefined && !clearedGrouping) {
      clearedGrouping = true;
      ops.push({ op: "clear_timeline_override", scope, leaf: "grouping" });
    }
    if (bucket.style !== undefined && !clearedStyle) {
      clearedStyle = true;
      ops.push({ op: "clear_timeline_override", scope, leaf: "style" });
    }
  }
  return ops;
}

function placementHostsMatchScope(scope: UIPlacementScope, hosts: readonly string[]): boolean {
  const separator = scope.indexOf(":");
  return separator < 0 ? hosts.length > 0 : hosts.includes(scope.slice(0, separator));
}

/** Copy selected entries present in both scopes and defined styles available in the destination. Moves preserve the
 * relative order of entries outside the selection. */
export function copyUIPlacementRegion(
  state: PublicPlacements,
  { region_id, from, to, entryIDs }: {
    region_id: UIPlacementRegionID;
    from: UIPlacementScope;
    to: UIPlacementScope;
    entryIDs: readonly UIPlacementID[];
  },
): { scope: UIPlacementScope; operations: UIPlacementEdit[] } {
  const operations: UIPlacementEdit[] = [];
  const forScope = (scope: UIPlacementScope) =>
    effectiveUIPlacements(state, scope).find((bucket) => bucket.region_id === region_id);
  const source = forScope(from);
  const destination = forScope(to);
  const scopes = scopeLayers(to);
  const recommended = scopes.flatMap((scope) => state.recommendation.baseline
    .filter((bucket) => bucket.region_id === region_id && bucket.scope === scope));
  if (!source || !destination || !recommended.length) return { scope: to, operations };

  const destinationEntries = new Map(destination.entries
    ?.filter(({ binding }) => binding && placementHostsMatchScope(to, binding.hosts))
    .map((entry) => [entry.id, entry]));
  if (destination.entries?.length && !destinationEntries.size) return { scope: to, operations };
  const selected = new Set(entryIDs);
  const entries = (source.entries ?? []).filter(({ id, binding }) =>
    selected.has(id) && destinationEntries.has(id) && binding && placementHostsMatchScope(from, binding.hosts));
  for (const { id, visibility } of entries) {
    if (visibility !== undefined && visibility !== destinationEntries.get(id)?.visibility) {
      operations.push({ op: "set_visibility", target: { region_id, id }, visibility });
    }
  }
  if (source.limit !== undefined && source.limit !== destination.limit) {
    operations.push({ op: "set_limit", target: { region_id }, limit: source.limit });
  }
  const variant = source.variant;
  if (variant !== undefined && variant !== destination.variant) {
    const defaultVariant = recommended.findLast((bucket) => bucket.variant !== undefined)?.variant;
    const offered = state.recommendation.variant_choices?.some((choice) =>
      choice.region_id === region_id && scopes.includes(choice.scope) && choice.variants.includes(variant));
    if (variant === defaultVariant || offered) operations.push({ op: "set_variant", target: { region_id }, variant });
  }

  const desiredOrder = entries.map(({ id }) => id);
  const common = new Set(desiredOrder);
  const currentOrder = [...destinationEntries.keys()].filter((id) => common.has(id));
  operations.push(...placementOrderEdits(region_id, currentOrder, desiredOrder));
  return { scope: to, operations };
}

export function placementOrderEdits(
  region_id: UIPlacementRegionID,
  current: readonly UIPlacementID[],
  desiredOrder: readonly UIPlacementID[],
): UIPlacementEdit[] {
  const currentOrder = [...current];
  const operations: UIPlacementEdit[] = [];
  // Place the suffix first so that each anchor already precedes the entries that should follow it.
  for (let i = desiredOrder.length - 2; i >= 0; i--) {
    const id = desiredOrder[i];
    const before_id = desiredOrder[i + 1];
    const index = currentOrder.indexOf(id);
    if (index >= 0 && currentOrder[index + 1] === before_id) continue;
    if (index >= 0) currentOrder.splice(index, 1);
    const anchor = currentOrder.indexOf(before_id);
    if (anchor >= 0) currentOrder.splice(anchor, 0, id);
    operations.push({ op: "move_before", target: { region_id, id }, before_id });
  }
  return operations;
}

type LeafEdit = Exclude<UIPlacementOp,
  UIPlacementAdoptRecommendation | UIPlacementUndoGroupedAdoption |
  UIPlacementAdoptTimelineBaseline | UIPlacementSetTimelinePosition |
  UIPlacementSetTimelineScene | UIPlacementClearTimelineOverride |
  UIPlacementApplyPlan | UIPlacementTakeOverTimeline | UIPlacementSwitchTemplate>;
const editedLeaf = {
  set_visibility: "visibility", move_before: "order", set_limit: "limit", set_variant: "variant",
  set_slot: "slot", set_entry_variant: "entry_variant", set_indent: "indent",
} as const satisfies Record<Exclude<LeafEdit["op"], "clear_override">, UIPlacementLeaf>;

function observedLeaf(state: PublicPlacements, edit: LeafEdit, leaf: UIPlacementLeaf) {
  const { scope, region_id, id } = edit.target;
  const scopes = scopeLayers(scope);
  const atScope = (sheet: UIPlacementBucket[]) => scopes.map((layer) =>
    sheet.find((bucket) => bucket.scope === layer && bucket.region_id === region_id));
  const overrides = atScope(state.layout.overrides);
  const layers = [...atScope(state.layout.baseline), ...overrides];
  const available = atScope(state.recommendation.baseline);
  const binding = (buckets: typeof layers, entryID: UIPlacementID) => {
    const value = buckets.flatMap((bucket) => bucket?.entries ?? [])
      .findLast((entry) => entry.id === entryID && entry.binding)?.binding;
    return value && { group: value.group, hosts: value.hosts };
  };
  const entryBinding = id === undefined ? undefined : [binding(layers, id), binding(available, id)];
  const anchor = edit.op === "move_before"
    ? [binding(layers, edit.before_id), binding(available, edit.before_id)]
    : undefined;
  let values;
  if (leaf === "order") {
    const buckets = layers.filter((bucket) => bucket !== undefined);
    const ids = buckets.flatMap((bucket) => bucket.entries?.map((entry) => entry.id) ?? []);
    const effective = state.effective?.find((bucket) => bucket.scope === scope && bucket.region_id === region_id);
    values = [acceptedPlacementOrder(ids, buckets), overrides.at(-1)?.order ?? [], effective?.entries?.map((entry) => entry.id)];
  } else if (leaf === "visibility") {
    values = layers.map((bucket) => bucket?.entries?.find((entry) => entry.id === id)?.visibility);
  } else if (leaf === "indent") {
    const choice = state.recommendation.indent_choices?.find((item) => item.scope === scope && item.region_id === region_id);
    if (!choice) return { values: "", anchorAvailable: false };
    values = [choice, ...layers.map((bucket) => bucket?.indent)];
  } else if (leaf === "limit" || leaf === "variant") {
    values = layers.map((bucket) => bucket?.[leaf]);
  }
  // Distinguish an explicit override from inheritance. A move needs a still accepted and registered anchor.
  const anchorAvailable = anchor?.every((value) => value && placementHostsMatchScope(scope, value.hosts)) ?? true;
  return { values: JSON.stringify([values, entryBinding, anchor]), anchorAvailable };
}

type TimelineLeafEdit = UIPlacementSetTimelinePosition | UIPlacementSetTimelineScene | UIPlacementClearTimelineOverride;

function observedTimelineLeaf(state: PublicPlacements, edit: TimelineLeafEdit): { values: string; available: boolean } {
  const rec = state.recommendation.timeline;
  const timeline = state.layout.timeline;
  if (!rec || !timeline) return { values: "", available: false };
  const scopes = scopeLayers(edit.scope);
  if (!scopes.length) return { values: "", available: false };
  const atScope = (sheet: readonly UIPlacementTimelineBucket[]) =>
    scopes.map((layer) => sheet.find((bucket) => bucket.scope === layer));
  const recLayers = atScope(rec.baseline);
  const baseLayers = atScope(timeline.baseline);
  const overrideLayers = atScope(timeline.overrides);
  const effective = state.effective_timeline?.find((bucket) => bucket.scope === edit.scope);

  if (edit.op === "set_timeline_position" || (edit.op === "clear_timeline_override" && edit.leaf === "position")) {
    const classId: UIPlacementTimelineClassID | undefined = edit.class_id;
    const catalogEntry = classId ? rec.catalog.find((item) => item.class_id === classId) : undefined;
    if (!classId || !catalogEntry) return { values: "", available: false };
    const positions = (layers: readonly (UIPlacementTimelineBucket | undefined)[]) =>
      layers.map((bucket) => bucket?.entries?.find((entry) => entry.class_id === classId)?.position);
    const effectivePosition = effective?.entries?.find((entry) => entry.class_id === classId)?.position;
    return {
      available: true,
      values: JSON.stringify([
        Boolean(timeline.adopted),
        catalogEntry.default_position,
        catalogEntry.hosts,
        positions(baseLayers),
        positions(overrideLayers),
        effectivePosition,
      ]),
    };
  }

  const sceneLeaves: UIPlacementTimelineLeaf[] =
    edit.op === "clear_timeline_override"
      ? [edit.leaf]
      : [
          ...(edit.initial_disclosure !== undefined ? (["initial_disclosure"] as const) : []),
          ...(edit.grouping !== undefined ? (["grouping"] as const) : []),
          ...(edit.style !== undefined ? (["style"] as const) : []),
        ];
  if (!sceneLeaves.length) return { values: "", available: false };

  const observed = sceneLeaves.map((leaf) => {
    if (leaf === "initial_disclosure") {
      return [
        rec.disclosures,
        recLayers.map((b) => b?.initial_disclosure),
        baseLayers.map((b) => b?.initial_disclosure),
        overrideLayers.map((b) => b?.initial_disclosure),
        effective?.initial_disclosure,
      ];
    }
    if (leaf === "grouping") {
      return [
        rec.groupings,
        recLayers.map((b) => b?.grouping),
        baseLayers.map((b) => b?.grouping),
        overrideLayers.map((b) => b?.grouping),
        effective?.grouping,
      ];
    }
    if (leaf === "style") {
      return [
        rec.styles,
        recLayers.map((b) => b?.style),
        baseLayers.map((b) => b?.style),
        overrideLayers.map((b) => b?.style),
        effective?.style,
      ];
    }
    return null;
  });

  const choicesValid =
    edit.op !== "set_timeline_scene" ||
    ((edit.initial_disclosure === undefined || rec.disclosures.includes(edit.initial_disclosure)) &&
      (edit.grouping === undefined || rec.groupings.includes(edit.grouping)) &&
      (edit.style === undefined || rec.styles.includes(edit.style)));

  return {
    available: choicesValid,
    values: JSON.stringify([Boolean(timeline.adopted), observed]),
  };
}

export function canReplayPlacementEdits(previous: PublicPlacements, latest: PublicPlacements, operations: readonly UIPlacementOp[]) {
  return operations.every((edit) => {
    if (
      edit.op === "adopt_recommendation" ||
      edit.op === "undo_grouped_adoption" ||
      edit.op === "adopt_timeline_baseline" ||
      edit.op === "apply_plan" ||
      edit.op === "take_over_timeline" ||
      edit.op === "switch_template"
    ) {
      return false;
    }
    if (edit.op === "set_timeline_position" || edit.op === "set_timeline_scene" || edit.op === "clear_timeline_override") {
      const before = observedTimelineLeaf(previous, edit);
      const now = observedTimelineLeaf(latest, edit);
      return before.available && now.available && before.values === now.values;
    }
    const leaf = edit.op === "clear_override" ? edit.leaf : editedLeaf[edit.op];
    if (leaf === "slot" || leaf === "entry_variant") return false;
    const before = observedLeaf(previous, edit, leaf);
    const now = observedLeaf(latest, edit, leaf);
    return before.anchorAvailable && now.anchorAvailable && before.values === now.values;
  });
}

/** Server PATCH upper bounds (`server/internal/assistant/uiplacements/uiplacementshttp/routes.go`). */
export const MAX_UI_PLACEMENT_OPERATIONS = 64;
export const MAX_UI_PLACEMENT_CONFIRMED_LEAVES = 256;

/**
 * Split operations into sequential batches of at most `maxPerBatch` (default 64),
 * keeping `[clear_override(indent), set_indent]` pairs together in the same batch when possible.
 */
export function chunkPlacementOperations(
  ops: readonly UIPlacementEdit[],
  maxPerBatch: number = MAX_UI_PLACEMENT_OPERATIONS,
): UIPlacementEdit[][] {
  if (!ops.length) return [];
  const limit = Math.max(1, maxPerBatch);
  if (ops.length <= limit) return [[...ops]];

  const batches: UIPlacementEdit[][] = [];
  let current: UIPlacementEdit[] = [];
  for (let i = 0; i < ops.length; i++) {
    const op = ops[i]!;
    const next = ops[i + 1];
    const isIndentPairStart =
      op.op === "clear_override" &&
      op.leaf === "indent" &&
      next?.op === "set_indent" &&
      next.target.region_id === op.target.region_id;

    if (isIndentPairStart && current.length === limit - 1 && limit >= 2) {
      batches.push(current);
      current = [];
    }
    current.push(op);
    if (current.length >= limit) {
      batches.push(current);
      current = [];
    }
  }
  if (current.length) batches.push(current);
  return batches;
}

export const COMPACT_FOCUS_PRESET_ID = uIPlacementPresetID("compact_focus");
