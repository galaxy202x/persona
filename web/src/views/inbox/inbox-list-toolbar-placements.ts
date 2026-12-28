// Pure runtime projection for `core/inbox.list-toolbar` (#28869 Phase 3-a3 / Phase 5-3).
// Controls visibility, ordering, and optional exposure limit for Inbox filters, search, folders, source scopes,
// history tab switcher, history refresh, and selection actions under Option A per-client scopes
// (`web:regular` / `web:compact`), while preserving unadopted pre-upgrade baselines with zero surprise.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { resolveRegionPlacements, type ReleasedRegionSpec } from "../../lib/ui-placements-resolve";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const INBOX_LIST_TOOLBAR_REGION = "core/inbox.list-toolbar" satisfies WebUIPlacementRegionID;

export const INBOX_FILTERS = "core/inbox.filters" satisfies WebUIPlacementEntryID;
export const INBOX_SEARCH = "core/inbox.search" satisfies WebUIPlacementEntryID;
export const INBOX_FOLDERS = "core/inbox.folders" satisfies WebUIPlacementEntryID;
export const INBOX_SOURCE_SCOPES = "core/inbox.source-scopes" satisfies WebUIPlacementEntryID;
export const INBOX_HISTORY = "core/inbox.history" satisfies WebUIPlacementEntryID;
export const INBOX_HISTORY_REFRESH = "core/inbox.history-refresh" satisfies WebUIPlacementEntryID;
export const INBOX_SELECTION_ACTIONS = "core/inbox.selection-actions" satisfies WebUIPlacementEntryID;

export const inboxListToolbarPlacementBinding = {
  region: INBOX_LIST_TOOLBAR_REGION,
  entries: {
    [INBOX_FILTERS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_SEARCH]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_FOLDERS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_SOURCE_SCOPES]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_HISTORY]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_HISTORY_REFRESH]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [INBOX_SELECTION_ACTIONS]: { defaultVisibility: "pinned" as UIPlacementVisibility },
  },
} as const;

export type InboxListToolbarEntryID = keyof typeof inboxListToolbarPlacementBinding.entries;
export type InboxListControlID = typeof INBOX_FILTERS | typeof INBOX_SEARCH | typeof INBOX_FOLDERS;

const KNOWN_ENTRIES = new Set<string>(Object.keys(inboxListToolbarPlacementBinding.entries));
const LIST_CONTROL_IDS = new Set<string>([INBOX_FILTERS, INBOX_SEARCH, INBOX_FOLDERS]);

const BUNDLED_VISIBLE: readonly InboxListToolbarEntryID[] = [
  INBOX_SEARCH,
  INBOX_FILTERS,
  INBOX_FOLDERS,
  INBOX_SOURCE_SCOPES,
  INBOX_HISTORY,
  INBOX_HISTORY_REFRESH,
  INBOX_SELECTION_ACTIONS,
];

const BUNDLED_LIST_ORDER: readonly InboxListControlID[] = [
  INBOX_SEARCH,
  INBOX_FILTERS,
  INBOX_FOLDERS,
];

export interface ProjectedInboxListToolbar {
  /** Visible entries in projected order (region limit is ignored on Web because Inbox list has no More menu). */
  visible: readonly InboxListToolbarEntryID[];
  /** Visible list-column controls (`search`, `filters`, `folders`) in projected render order. */
  listOrder: readonly InboxListControlID[];
  showFilters: boolean;
  showSearch: boolean;
  showFolders: boolean;
  showSourceScopes: boolean;
  showHistory: boolean;
  showHistoryRefresh: boolean;
  showSelectionActions: boolean;
}

const BUNDLED_FALLBACK: ProjectedInboxListToolbar = {
  visible: BUNDLED_VISIBLE,
  listOrder: BUNDLED_LIST_ORDER,
  showFilters: true,
  showSearch: true,
  showFolders: true,
  showSourceScopes: true,
  showHistory: true,
  showHistoryRefresh: true,
  showSelectionActions: true,
};

export function releasedInboxListToolbarSpec(): ReleasedRegionSpec<InboxListToolbarEntryID> {
  return {
    regionId: INBOX_LIST_TOOLBAR_REGION,
    countRule: "none",
    entries: BUNDLED_VISIBLE.map((id) => ({
      id,
      visibility: inboxListToolbarPlacementBinding.entries[id].defaultVisibility,
    })),
  };
}

export function projectInboxListToolbar(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedInboxListToolbar {
  if (!placements) return BUNDLED_FALLBACK;
  const resolved = resolveRegionPlacements(placements, formFactor, releasedInboxListToolbarSpec());
  if (!resolved.fromServerResolved && !resolved.hasBucket) return BUNDLED_FALLBACK;

  const adoptedIds = new Set<InboxListToolbarEntryID>();
  const rawVisible: InboxListToolbarEntryID[] = [];
  for (const entry of resolved.entries) {
    if (!KNOWN_ENTRIES.has(entry.id)) continue;
    const id = entry.id as InboxListToolbarEntryID;
    adoptedIds.add(id);
    if (entry.visibility === "pinned") {
      rawVisible.push(id);
    }
  }
  if (!adoptedIds.size) return BUNDLED_FALLBACK;

  // Inbox list toolbar has no More/overflow menu on Web, so region limits never remove controls.
  const visible = rawVisible;
  const visibility = new Map(resolved.entries.map((entry) => [entry.id, entry.visibility]));

  const listOrder = visible.filter((id): id is InboxListControlID => LIST_CONTROL_IDS.has(id));
  for (const id of BUNDLED_LIST_ORDER) {
    if (!adoptedIds.has(id) && !listOrder.includes(id)) {
      listOrder.push(id);
    }
  }

  return {
    visible,
    listOrder,
    showFilters: (visibility.get(INBOX_FILTERS) ?? "pinned") === "pinned",
    showSearch: (visibility.get(INBOX_SEARCH) ?? "pinned") === "pinned",
    showFolders: (visibility.get(INBOX_FOLDERS) ?? "pinned") === "pinned",
    showSourceScopes: (visibility.get(INBOX_SOURCE_SCOPES) ?? "pinned") === "pinned",
    showHistory: (visibility.get(INBOX_HISTORY) ?? "pinned") === "pinned",
    showHistoryRefresh: (visibility.get(INBOX_HISTORY_REFRESH) ?? "pinned") === "pinned",
    showSelectionActions: (visibility.get(INBOX_SELECTION_ACTIONS) ?? "pinned") === "pinned",
  };
}
