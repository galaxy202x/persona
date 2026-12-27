import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { shellPlacements, type ShellProjection } from "../../../core/ui-contracts";
import { orderPlacementGroup } from "../../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import {
  releasedComposerActionsSpec,
  releasedComposerDraftToolsSpec,
  releasedComposerStatusBarSpec,
  releasedComposerTrailingSpec,
} from "../../../lib/ui-placements-released";
import {
  findResolvedRegion,
  resolvedRegionsOf,
  resolveRegionPlacements,
  type ReleasedRegionSpec,
  type ResolvedUIPlacementEntry,
  type ResolvedUIPlacementRegion,
} from "../../../lib/ui-placements-resolve";
import type { UIPlacementVisibility } from "../../../lib/ui-placements-wire";
import {
  COMPOSER_ACTIONS_DEFAULTS, COMPOSER_ACTIONS_ENTRY_IDS, COMPOSER_ACTIONS_REGION,
  type ComposerActionEntryID, type ComposerPlusMenuEntryID,
} from "../composer-actions-placements";
import {
  COMPOSER_STATUS_BAR_REGION, COMPOSER_STATUS_QUOTA, COMPOSER_STATUS_SOURCE, COMPOSER_STATUS_WORKSPACE,
  type ComposerStatusBarEntryID,
} from "../composer-status-bar-placements";
import { attachmentsMenuPlacementBinding, composerTrailingPlacementBinding, fixedChatKeys } from "../fixed-chat-placements";
import { COMPOSER_DRAFT_TOOLS } from "../composer-draft-placements";

const meter = "core/composer.context-meter";
const trigger = "core/composer.open-attachments";
const permission = "core/composer.permission-mode";
const model = "core/composer.model";
export const COMPOSER_VOICE_CALL = "module/voice/call" as const;
const leftSlot = "in-composer-left" as const;
const rightSlot = "in-composer-right" as const;
const bottomSlot = "bottom-bar" as const;
const statusIds: readonly ComposerEntryID[] = [COMPOSER_STATUS_SOURCE, COMPOSER_STATUS_WORKSPACE, COMPOSER_STATUS_QUOTA];
const adoptedOrder = [...statusIds, ...COMPOSER_ACTIONS_ENTRY_IDS] as readonly (ComposerActionEntryID | ComposerStatusBarEntryID)[];
const originalOrder = [COMPOSER_STATUS_WORKSPACE, ...COMPOSER_ACTIONS_ENTRY_IDS, COMPOSER_STATUS_SOURCE, COMPOSER_STATUS_QUOTA] as const;

export type ComposerEntryID = ComposerActionEntryID | ComposerStatusBarEntryID | typeof COMPOSER_VOICE_CALL;
export type ComposerSlot = typeof leftSlot | typeof rightSlot | typeof bottomSlot;
export type ComposerScene = "agent" | "assistant" | "standalone";
export type ComposerEntry = {
  id: ComposerEntryID;
  slot: ComposerSlot;
  variant?: string;
  visibility: UIPlacementVisibility;
};

export interface ComposerLayoutPlan {
  inComposerLeft: readonly ComposerEntry[];
  inComposerRight: readonly ComposerEntry[];
  inComposer: readonly ComposerEntry[];
  bottomBar: readonly ComposerEntry[];
  overflow: readonly ComposerEntry[];
  hidden: readonly ComposerEntry[];
  needsOverflowTrigger: boolean;
  leadingPermission: boolean;
  live: boolean;
  resourceKinds: ReadonlySet<string>;
  draftTools: ReadonlyMap<string, UIPlacementVisibility>;
  trailingActions: ReadonlySet<string>;
  plusMenuOrder: readonly ComposerPlusMenuEntryID[];
  visibility: Readonly<Record<ComposerEntryID, UIPlacementVisibility>>;
  variants: Readonly<Partial<Record<ComposerEntryID, string>>>;
}

export function isMenuAction(id: ComposerEntryID): id is ComposerPlusMenuEntryID {
  return COMPOSER_ACTIONS_DEFAULTS[id as ComposerActionEntryID] === "more";
}

export function isStatusControl(id: ComposerEntryID) {
  return id === meter || statusIds.includes(id);
}

export function normalizeComposerSlot(id: string, slot?: string): ComposerSlot {
  if (slot === leftSlot || slot === rightSlot || slot === bottomSlot) return slot;
  return slot !== "in-composer" && isStatusControl(id as ComposerEntryID)
    ? bottomSlot
    : id === trigger || id === permission ? leftSlot : rightSlot;
}

export function meterVariant(value?: string) {
  return value === "ring" || value === "percent" ? value : "bar";
}

export function resolveComposerLayout(snapshot: PublicPlacements | undefined, factor: UIPlacementFormFactor, scene: ComposerScene = "agent") {
  const resolved = resolvedRegionsOf(snapshot);
  return planComposerBuckets(shellPlacements(snapshot, factor), scene, Boolean(snapshot?.effective), resolved, factor);
}

// Only optional tools participate. Input, delivery, interruption and recovery belong to the host.
export function planComposerBuckets(
  buckets: readonly ShellProjection[],
  scene: ComposerScene,
  unified: boolean,
  resolved?: readonly ResolvedUIPlacementRegion[],
  formFactor: UIPlacementFormFactor = "regular",
): ComposerLayoutPlan {
  const scope = webUIPlacementScope(formFactor);
  const bucketOf = (id: string) => buckets.find((b) => b.region_id === id);
  const actionsBucket = bucketOf(COMPOSER_ACTIONS_REGION);
  const statusBucket = bucketOf(COMPOSER_STATUS_BAR_REGION);
  const trailingBucket = bucketOf(composerTrailingPlacementBinding.region);

  const resolvedDraft = resolveRegionPlacements(undefined, formFactor, releasedComposerDraftToolsSpec(), {
    bucket: bucketOf(COMPOSER_DRAFT_TOOLS),
    resolvedRegion: findResolvedRegion(resolved, scope, COMPOSER_DRAFT_TOOLS),
  });
  const draftTools = new Map<string, UIPlacementVisibility>();
  for (const entry of resolvedDraft.entries) {
    if (entry.source !== "released") draftTools.set(entry.id, entry.visibility);
  }

  const resolvedTrailing = resolveRegionPlacements(undefined, formFactor, releasedComposerTrailingSpec(), {
    bucket: trailingBucket,
    resolvedRegion: findResolvedRegion(resolved, scope, composerTrailingPlacementBinding.region),
  });

  const actionsSpec = releasedComposerActionsSpec();
  const statusSpec = releasedComposerStatusBarSpec();
  const defaultsById = new Map<string, UIPlacementVisibility>([
    ...actionsSpec.entries.map((e): [string, UIPlacementVisibility] => [e.id, e.visibility]),
    ...statusSpec.entries.map((e): [string, UIPlacementVisibility] => [e.id, e.visibility]),
  ]);

  const isAvailableInScene = (id: string) =>
    !(scene === "assistant" && (id === COMPOSER_STATUS_WORKSPACE || id === COMPOSER_STATUS_QUOTA));

  const resolvedActionsRegion = findResolvedRegion(resolved, scope, COMPOSER_ACTIONS_REGION);
  const resolvedStatusRegion = findResolvedRegion(resolved, scope, COMPOSER_STATUS_BAR_REGION);

  let order: readonly (ComposerActionEntryID | ComposerStatusBarEntryID)[];
  const modeById = new Map<ComposerEntryID, UIPlacementVisibility>();
  const metaById = new Map<ComposerEntryID, { slot?: string; variant?: string; adopted: boolean }>();
  const explicitMetaOf = (entries: ShellProjection["entries"] | undefined) => {
    const map = new Map<string, { slot?: string; variant?: string }>();
    for (const entry of entries ?? []) {
      if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
      map.set(entry.id, { slot: entry.slot, variant: entry.variant });
    }
    return map;
  };

  if (unified) {
    const mergedEntries = [
      ...(statusBucket?.entries ?? []),
      ...(actionsBucket?.entries ?? []),
    ];
    const explicitMerged = explicitMetaOf(mergedEntries);
    const hasAdoptedStatus = scene === "assistant"
      || Boolean(resolvedActionsRegion?.entries.some((e) => e.source !== "released" && statusIds.includes(e.id as ComposerEntryID)))
      || Boolean(resolvedStatusRegion?.entries.some((e) => e.source !== "released" && statusIds.includes(e.id as ComposerEntryID)))
      || mergedEntries.some((e) => e.binding?.hosts.includes("web") && e.visibility && statusIds.includes(e.id as ComposerEntryID));
    const baseOrder = hasAdoptedStatus ? adoptedOrder : originalOrder;
    const unifiedSpec: ReleasedRegionSpec<ComposerActionEntryID | ComposerStatusBarEntryID> = {
      regionId: COMPOSER_ACTIONS_REGION,
      countRule: "overflow",
      entries: baseOrder.map((id) => ({ id, visibility: defaultsById.get(id) ?? "pinned" })),
    };
    let mergedResolvedRegion: ResolvedUIPlacementRegion | undefined;
    if (resolvedActionsRegion || resolvedStatusRegion) {
      const statusEntries = resolvedStatusRegion?.entries ?? [];
      const actionEntries: readonly ResolvedUIPlacementEntry[] = resolvedActionsRegion
        ? resolvedActionsRegion.entries
        : actionsSpec.entries.map((e) => ({ id: e.id, visibility: e.visibility, source: "released" as const }));
      const actionsHasStatus = actionEntries.some((e) => statusIds.includes(e.id as ComposerEntryID));
      let combinedEntries: ResolvedUIPlacementEntry[];
      if (actionsHasStatus) {
        const seen = new Set(actionEntries.map((e) => e.id));
        combinedEntries = [...actionEntries, ...statusEntries.filter((e) => !seen.has(e.id))];
      } else if (hasAdoptedStatus) {
        combinedEntries = [...statusEntries, ...actionEntries];
      } else {
        const workspaceEntry: ResolvedUIPlacementEntry =
          statusEntries.find((e) => e.id === COMPOSER_STATUS_WORKSPACE) ?? {
            id: COMPOSER_STATUS_WORKSPACE,
            visibility: defaultsById.get(COMPOSER_STATUS_WORKSPACE) ?? "pinned",
            source: "released",
          };
        const trailingStatus = statusEntries.filter((e) => e.id !== COMPOSER_STATUS_WORKSPACE);
        combinedEntries = [workspaceEntry, ...actionEntries, ...trailingStatus];
      }
      mergedResolvedRegion = {
        scope,
        region_id: COMPOSER_ACTIONS_REGION,
        count_rule: resolvedActionsRegion?.count_rule ?? "overflow",
        limit: resolvedActionsRegion?.limit,
        variant: resolvedActionsRegion?.variant,
        indent: resolvedActionsRegion?.indent,
        entries: combinedEntries,
      };
    }
    const mergedBucket = actionsBucket || statusBucket
      ? { region_id: COMPOSER_ACTIONS_REGION, entries: mergedEntries, limit: actionsBucket?.limit }
      : undefined;
    const applied = resolveRegionPlacements(undefined, formFactor, unifiedSpec, {
      bucket: mergedBucket,
      resolvedRegion: mergedResolvedRegion,
      isAvailable: (id) => isAvailableInScene(id),
    });
    order = applied.order;
    for (const id of applied.order) {
      modeById.set(id, applied.visibility[id]);
      const entry = applied.byId.get(id);
      const explicit = explicitMerged.get(id);
      metaById.set(id, {
        // Server `resolved` fills launch default slot/variant on adopted entries; keep only what local `effective` explicitly wrote.
        slot: applied.fromServerResolved ? explicit?.slot : entry?.slot,
        variant: applied.fromServerResolved ? explicit?.variant : entry?.variant,
        adopted: applied.adopted.has(id),
      });
    }
  } else {
    const explicitActions = explicitMetaOf(actionsBucket?.entries);
    const explicitStatus = explicitMetaOf(statusBucket?.entries);
    const appliedActions = resolveRegionPlacements(undefined, formFactor, actionsSpec, {
      bucket: actionsBucket,
      resolvedRegion: resolvedActionsRegion,
      isAvailable: (id) => isAvailableInScene(id),
    });
    const appliedStatus = resolveRegionPlacements(undefined, formFactor, statusSpec, {
      bucket: statusBucket,
      resolvedRegion: resolvedStatusRegion,
      effectiveVisibility: (entry) => (entry.visibility === "more" ? "pinned" : entry.visibility),
      isAvailable: (id) => isAvailableInScene(id),
    });
    const adoptedInOrder = new Map<string, true>();
    for (const id of appliedStatus.order) {
      if (appliedStatus.adopted.has(id)) adoptedInOrder.set(id, true);
    }
    for (const id of appliedActions.order) {
      if (appliedActions.adopted.has(id)) adoptedInOrder.set(id, true);
    }
    const adoptedStatus = scene === "assistant" || statusIds.some((id) => appliedStatus.adopted.has(id as ComposerStatusBarEntryID));
    order = orderPlacementGroup(adoptedStatus ? adoptedOrder : originalOrder, adoptedInOrder);
    for (const id of appliedActions.order) {
      modeById.set(id, appliedActions.visibility[id]);
      const entry = appliedActions.byId.get(id);
      const explicit = explicitActions.get(id);
      metaById.set(id, {
        slot: appliedActions.fromServerResolved ? explicit?.slot : entry?.slot,
        variant: appliedActions.fromServerResolved ? explicit?.variant : entry?.variant,
        adopted: appliedActions.adopted.has(id),
      });
    }
    for (const id of appliedStatus.order) {
      modeById.set(id, appliedStatus.visibility[id]);
      const entry = appliedStatus.byId.get(id);
      const explicit = explicitStatus.get(id);
      metaById.set(id, {
        slot: appliedStatus.fromServerResolved ? explicit?.slot : entry?.slot,
        variant: appliedStatus.fromServerResolved ? explicit?.variant : entry?.variant,
        adopted: appliedStatus.adopted.has(id),
      });
    }
  }

  const explicitCall = explicitMetaOf(trailingBucket?.entries).get(COMPOSER_VOICE_CALL);
  modeById.set(COMPOSER_VOICE_CALL, resolvedTrailing.visibility[COMPOSER_VOICE_CALL]);
  const callEntry = resolvedTrailing.byId.get(COMPOSER_VOICE_CALL);
  metaById.set(COMPOSER_VOICE_CALL, {
    slot: resolvedTrailing.fromServerResolved ? explicitCall?.slot : callEntry?.slot,
    variant: resolvedTrailing.fromServerResolved ? explicitCall?.variant : callEntry?.variant,
    adopted: resolvedTrailing.adopted.has(COMPOSER_VOICE_CALL),
  });

  const visibility = { ...COMPOSER_ACTIONS_DEFAULTS } as Record<ComposerEntryID, UIPlacementVisibility>;
  const variants: Partial<Record<ComposerEntryID, string>> = {};
  const inComposerLeft: ComposerEntry[] = [];
  const inComposerRight: ComposerEntry[] = [];
  const inComposer: ComposerEntry[] = [];
  const bottomBar: ComposerEntry[] = [];
  const overflow: ComposerEntry[] = [];
  const hidden: ComposerEntry[] = [];

  for (const id of [...order, COMPOSER_VOICE_CALL] as readonly ComposerEntryID[]) {
    const isCall = id === COMPOSER_VOICE_CALL;
    const mode = modeById.get(id) ?? visibility[id] ?? "pinned";
    const meta = metaById.get(id);
    if (!isAvailableInScene(id)) {
      visibility[id] = mode;
      continue;
    }
    visibility[id] = mode;
    const slot = normalizeComposerSlot(id, unified && scene !== "standalone" && meta?.adopted ? meta.slot : undefined);
    if (unified && meta?.adopted && meta.variant) variants[id] = meta.variant;
    const resolvedEntry: ComposerEntry = { id, visibility: mode, slot, variant: variants[id] };
    if (mode === "hidden") {
      if (!isCall || meta?.adopted) hidden.push(resolvedEntry);
    } else if (mode === "more") {
      if (id !== trigger) overflow.push(resolvedEntry);
    } else if (slot === bottomSlot) bottomBar.push(resolvedEntry);
    else {
      if (!isCall) inComposer.push(resolvedEntry);
      if (slot === leftSlot) inComposerLeft.push(resolvedEntry);
      else if (isCall) {
        const i = inComposerRight.findIndex((e) => e.id === model);
        inComposerRight.splice(i >= 0 ? i + 1 : inComposerRight.length, 0, resolvedEntry);
      } else inComposerRight.push(resolvedEntry);
    }
  }

  const needsOverflowTrigger = visibility[trigger] === "pinned" || overflow.some(({ id }) => visibility[trigger] === "more" || !isMenuAction(id));
  return {
    inComposerLeft, inComposerRight, inComposer, bottomBar, overflow, hidden, needsOverflowTrigger,
    leadingPermission: visibility[permission] === "pinned" && (!unified || scene === "standalone" || !(metaById.get(permission)?.adopted && metaById.get(permission)?.slot)),
    // Adopting only a new hidden action must not reorder the existing resource groups.
    live: COMPOSER_ACTIONS_ENTRY_IDS.some((id) => metaById.get(id)?.adopted && COMPOSER_ACTIONS_DEFAULTS[id] !== "hidden"),
    resourceKinds: fixedChatKeys(buckets, attachmentsMenuPlacementBinding, resolved, formFactor),
    draftTools,
    trailingActions: fixedChatKeys(buckets, composerTrailingPlacementBinding, resolved, formFactor),
    visibility, variants, plusMenuOrder: order.filter(isMenuAction),
  };
}
