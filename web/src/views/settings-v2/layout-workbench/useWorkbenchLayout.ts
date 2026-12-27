import { useMemo, useSyncExternalStore } from "react";
import { useShownManager } from "../../../lib/manager-choice";
import { currentRoster, managerOf, onRoster } from "../../../lib/managers";
import { useOverviewPrefs } from "../../../lib/overview-card-more";
import { useSavedPromptRowSnapshot } from "../../../lib/saved-prompt-rows";
import { useSidebarRowDisplay } from "../../../lib/sidebar-display";
import { chosen, useSidebarPrefs } from "../../../lib/sidebar-pages";
import {
  usePrivateUIPlacements,
  usePrivateUIPlacementsReadOnly,
  usePublicUIPlacements,
  usePublicUIPlacementsReadOnly,
  type PublicPlacements,
} from "../../../lib/ui-placements-client";
import { usePublicUIPlacementsCapabilities } from "../../../lib/ui-placements-plan";
import type { UIPlacementEdit } from "../../../lib/ui-placements-edits";
import { scopeLayers } from "../../../lib/ui-placements-projection";
import type { UIPlacementRevision, UIPlacementScope } from "../../../lib/ui-placements-wire";
import { applyOptimisticPlacementEdits, hasRecommendedPrivateSavedPrompts, resolvePrivateSavedPromptsRegion } from "../interface-layout-model";
import { useWorkbenchEntryAvailability } from "./module-gating";
import { createWorkbenchProjection, selectFeedDomains, withNavigationPreferences } from "./projection";
import type { WorkbenchNavigation } from "./useWorkbenchNavigation";

/** An edit shown before the canonical layout has it. */
export interface PendingPublicPreview {
  scope: UIPlacementScope;
  operations: readonly UIPlacementEdit[];
  /** The canonical snapshot when the save was acknowledged. The next one includes the edit and ends the preview. */
  savedOver?: PublicPlacements;
  /** Set while a single edit is being saved: the protected undo that was already available before it, if any. */
  singleEdit?: { undoBefore: UIPlacementRevision | undefined };
  /** Still being adjusted: shown, but not sent yet, so no other edit is made on top of it. */
  draft?: true;
}

/** `snapshot` with the edits it does not have yet, as seen from `scope`. */
export function withPendingEdits(snapshot: PublicPlacements, previews: readonly PendingPublicPreview[], scope: UIPlacementScope) {
  return previews.reduce(
    (shown, { scope: editScope, operations, savedOver }) =>
      operations.length > 0 && (!savedOver || savedOver === snapshot) && scopeLayers(scope).includes(editScope)
        ? applyOptimisticPlacementEdits(shown, editScope, operations, scope)
        : shown,
    snapshot,
  );
}

export function useWorkbenchLayout(
  { formFactor, effectiveScope, activeRegionId, feedFilter, advancedOptions }: WorkbenchNavigation,
  pendingPreviews: readonly PendingPublicPreview[] = [],
) {
  const snapshot = usePublicUIPlacements();
  const capabilities = usePublicUIPlacementsCapabilities();
  const timelineTakenOver = capabilities.timelineV2 && Boolean(snapshot?.layout.timeline?.adopted);
  /** What the next edit is made on: every edit that was sent, without the one still being adjusted. */
  const editBase = useMemo(
    () => snapshot && withPendingEdits(snapshot, pendingPreviews.filter(({ draft }) => !draft), effectiveScope),
    [effectiveScope, pendingPreviews, snapshot],
  );
  const displaySnapshot = useMemo(
    () => editBase && withPendingEdits(editBase, pendingPreviews.filter(({ draft }) => draft), effectiveScope),
    [editBase, effectiveScope, pendingPreviews],
  );
  const readOnlyReason = usePublicUIPlacementsReadOnly();
  const privateSnapshot = usePrivateUIPlacements();
  const privateReadOnlyReason = usePrivateUIPlacementsReadOnly();
  const sidebarPrefs = useSidebarPrefs();
  const rowDisplay = useSidebarRowDisplay();
  const localDirectionBadge = readOnlyReason && effectiveScope.startsWith("web:") ? rowDisplay.directionBadge : undefined;
  const overviewPrefs = useOverviewPrefs();
  const roster = useSyncExternalStore(onRoster, currentRoster);
  const shownManagerId = useShownManager();
  const assistantName = managerOf(roster, shownManagerId)?.name || "Persona";
  // Always send explicit editingScope so changing previewViewport never reroutes writes (#28869 Phase 12-4).
  const explicitPatchScope = effectiveScope;

  const publicWritable = !readOnlyReason && Boolean(snapshot);
  const privateWritable =
    !privateReadOnlyReason &&
    Boolean(privateSnapshot) &&
    privateSnapshot?.layout.owner.manager_id === shownManagerId;

  const hasPrivateRecommendations = useMemo(
    () => hasRecommendedPrivateSavedPrompts(privateSnapshot, effectiveScope, shownManagerId),
    [privateSnapshot, effectiveScope, shownManagerId],
  );
  const savedPromptCatalog = useSavedPromptRowSnapshot(hasPrivateRecommendations);
  const privateResolved = useMemo(
    () => resolvePrivateSavedPromptsRegion(privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId),
    [privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId],
  );
  const previewPinnedSavedPrompts = useMemo(
    () =>
      privateResolved.items
        .filter((entry) => entry.visibility === "pinned")
        .map((entry) => ({ id: entry.id, name: entry.name || entry.promptId })),
    [privateResolved.items],
  );

  const sidebarNavModified = useMemo(() => chosen(sidebarPrefs), [sidebarPrefs]);
  const { isAvailable: isEntryAvailable, availabilityKey } = useWorkbenchEntryAvailability(shownManagerId);

  const projectScope = useMemo(
    () => {
      void availabilityKey;
      return createWorkbenchProjection(displaySnapshot, isEntryAvailable);
    },
    [availabilityKey, displaySnapshot, isEntryAvailable],
  );
  const projected = projectScope(effectiveScope, formFactor);
  const projection = useMemo(
    () => withNavigationPreferences(projected, overviewPrefs, sidebarNavModified, localDirectionBadge, advancedOptions),
    [projected, overviewPrefs, sidebarNavModified, localDirectionBadge, advancedOptions],
  );
  const {
    resolvedRegions, regionsById, searchableRegions, visibleRegions, shownRegionsById, customizedAdvancedCount, overviewModified,
  } = projection;
  const activeResolved = projection.activeRegion(activeRegionId);
  const activeRegion = activeResolved.region;

  // Aggregate counts for topbar & feed filters.
  const privateHiddenCount = useMemo(
    () => privateResolved.items.filter((entry) => entry.visibility === "hidden").length,
    [privateResolved.items],
  );

  const totalHiddenCount = useMemo(
    () =>
      visibleRegions.reduce(
        (sum, res) => sum + res.items.filter((entry) => entry.visibility === "hidden").length,
        0,
      ) + privateHiddenCount,
    [privateHiddenCount, visibleRegions],
  );

  const modifiedRegionCount = useMemo(
    () => visibleRegions.filter((res) => res.modified).length + (privateResolved.modified ? 1 : 0),
    [privateResolved.modified, visibleRegions],
  );

  const feedDomains = useMemo(() => selectFeedDomains(visibleRegions, feedFilter), [feedFilter, visibleRegions]);

  const showPrivateSavedPromptsInFeed =
    feedFilter === "all" ||
    feedFilter === "chat" ||
    (feedFilter === "modified" && privateResolved.modified) ||
    (feedFilter === "hidden" && privateHiddenCount > 0);

  return {
    snapshot, editBase, displaySnapshot, privateSnapshot, capabilities, timelineTakenOver, sidebarPrefs, overviewPrefs, shownManagerId, assistantName,
    formFactor, effectiveScope, explicitPatchScope, readOnlyReason, privateReadOnlyReason,
    publicWritable, privateWritable, sidebarNavModified, overviewModified,
    resolvedRegions, regionsById, searchableRegions, visibleRegions, shownRegionsById, customizedAdvancedCount, activeResolved, activeRegion, privateResolved, previewPinnedSavedPrompts,
    totalHiddenCount, modifiedRegionCount, feedDomains, showPrivateSavedPromptsInFeed, isEntryAvailable,
  };
}

export type WorkbenchLayout = ReturnType<typeof useWorkbenchLayout>;
