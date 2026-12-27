// Coverage audit for #42214: compares limit-only layouts (no adopted entries) against
// pre-adopted + limit layouts across every limitConfig-bearing region in WORKBENCH_REGIONS.
// Calls each surface's real runtime placement resolver on both regular and compact form factors
// without modifying runtime code or relaxing assertions.
import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { WEB_UI_PLACEMENTS_RELEASED } from "../../lib/ui-placements-released.gen";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  type UIPlacementBucket,
  type UIPlacementEntry,
} from "../../lib/ui-placements-wire";
import { projectAgentsDirectory } from "../agents/agents-directory-placements";
import { projectSchedulesAutomationToolbar } from "../assistant/schedules-automation-placements";
import { resolveComposerLayout } from "../chat/composer-layout/resolve";
import {
  isHeaderPlacementID,
  projectConversationHeaderPlacements,
  resolveConversationHeaderPlacements,
} from "../chat/conversation-header-placements";
import { resolveMessageFooterPlacements } from "../chat/message-footer-placements";
import { resolveSelectionToolbarPlacements } from "../chat/selection-toolbar-placements";
import { projectInboxDetailToolbar } from "../inbox/inbox-detail-toolbar-placements";
import { projectWebPreviewToolbar } from "../link/web-preview-toolbar-placements";
import { projectDevicesActions } from "../machines/devices-actions-placements";
import { projectMessagesWorkspaceToolbar } from "../messages/messages-workspace-placements";
import { projectMobileTabBar } from "../phone-tab-bar-placements";
import { projectFileBrowserToolbar } from "../session/files/file-browser-toolbar-placements";
import { projectFilePreviewToolbar } from "../session/files/file-preview-toolbar-placements";
import { projectWorkspaceTabs } from "../session/files/workspace-tabs-placements";
import { projectSidebarConversations, projectSidebarHeader } from "../sidebar-placements";
import { projectSpacesActions } from "../spaces/spaces-actions-placements";
import { projectTasksDetailToolbar } from "../tasks/tasks-detail-toolbar-placements";
import { projectTerminalActions } from "../terminal/terminal-actions-placements";
import { WORKBENCH_REGIONS, type WorkbenchRegionDef } from "./interface-layout-catalog";
import { resolveWorkbenchRegion } from "./interface-layout-model";

interface NormalizedRuntimeResult {
  readonly visible: readonly string[];
  readonly overflow: readonly string[];
  readonly order?: readonly string[];
  readonly limit?: number;
  readonly extra?: Record<string, unknown>;
}

type RuntimeResolver = (snapshot: PublicPlacements, formFactor: UIPlacementFormFactor) => NormalizedRuntimeResult;

const OWNER = {
  kind: "hub_public" as const,
  hub_scope: "limit-parity-audit",
  manager_id: uIPlacementManagerID("layout-owner"),
};

const ALL_HEADER_OFFERED = WORKBENCH_REGIONS
  .find((r) => r.id === "core/conversation.header")!
  .items.map((item) => item.id)
  .filter(isHeaderPlacementID)
  .map((id) => ({
    id,
    onSelect: () => {},
  }));

const RUNTIME_RESOLVERS: Record<string, RuntimeResolver> = {
  "core/navigation.sidebar-header": (snapshot, formFactor) => {
    const res = projectSidebarHeader(snapshot, formFactor);
    return {
      visible: [...res.barOrder],
      overflow: [
        ...(res.showThemeInMenu ? ["core/navigation.theme"] : []),
        ...(res.showFullscreenInMenu ? ["core/navigation.fullscreen"] : []),
      ],
      order: [...res.barOrder],
      extra: {
        showSearch: res.showSearch,
        showSplit: res.showSplit,
        showThemeInMenu: res.showThemeInMenu,
        showFullscreenInBar: res.showFullscreenInBar,
        showFullscreenInMenu: res.showFullscreenInMenu,
      },
    };
  },
  "core/navigation.sidebar-conversations": (snapshot, formFactor) => {
    const res = projectSidebarConversations(snapshot, formFactor);
    const visible: string[] = [...res.actions, ...res.sectionOrder];
    if (res.showStatusCounts) visible.push("core/navigation.conversation-status-counts");
    if (res.showHoverCard) visible.push("core/navigation.conversation-hover-card");
    if (res.showViewAll) visible.push("core/navigation.conversation-view-all");
    if (res.showDirectionTodos) visible.push("core/navigation.direction-todos");
    if (res.showDirectionDetails) visible.push("core/navigation.direction-details");
    if (res.showCreateDirection) visible.push("core/navigation.create-direction");
    return {
      visible,
      overflow: [],
      order: [...res.actions, ...res.sectionOrder],
      limit: res.limit,
      extra: {
        showDisplay: res.showDisplay,
        showCreate: res.showCreate,
        recentLimit: res.recentLimit,
      },
    };
  },
  "core/navigation.mobile-tab-bar": (snapshot) => {
    const res = projectMobileTabBar(snapshot, {
      hasExternal: true,
      legacyMessagesHome: true,
    });
    return {
      visible: [...res.optionalTabs],
      overflow: [],
      order: [...res.optionalTabs],
      limit: res.limit,
      extra: { allowMessagesRoute: res.allowMessagesRoute },
    };
  },
  "core/conversation.header": (snapshot, formFactor) => {
    const projected = projectConversationHeaderPlacements(
      snapshot.layout,
      snapshot.recommendation,
      snapshot.effective,
    );
    const width = formFactor === "compact" ? 390 : 1200;
    const res = resolveConversationHeaderPlacements(width, ALL_HEADER_OFFERED, projected);
    return {
      visible: res.toolbar.map((item) => item.key),
      overflow: res.overflow.map((item) => item.key),
      order: [...res.toolbar.map((item) => item.key), ...res.overflow.map((item) => item.key)],
      limit: projected[formFactor].limit,
    };
  },
  "core/message.footer": (snapshot, formFactor) => {
    const res = resolveMessageFooterPlacements(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.order],
    };
  },
  "core/message.selection-toolbar": (snapshot, formFactor) => {
    const res = resolveSelectionToolbarPlacements(snapshot, formFactor);
    return {
      visible: [...res.visible],
      overflow: [],
      order: [...res.order],
    };
  },
  "core/composer.actions": (snapshot, formFactor) => {
    const res = resolveComposerLayout(snapshot, formFactor, "agent");
    return {
      visible: [
        ...res.inComposerLeft.map((e) => e.id),
        ...res.inComposerRight.map((e) => e.id),
        ...res.bottomBar.map((e) => e.id),
      ],
      overflow: res.overflow.map((e) => e.id),
      order: [
        ...res.inComposerLeft.map((e) => e.id),
        ...res.inComposerRight.map((e) => e.id),
        ...res.bottomBar.map((e) => e.id),
        ...res.overflow.map((e) => e.id),
      ],
    };
  },
  "core/composer.status-bar": (snapshot, formFactor) => {
    const res = resolveComposerLayout(snapshot, formFactor, "agent");
    return {
      visible: [
        ...res.inComposerLeft.map((e) => e.id),
        ...res.inComposerRight.map((e) => e.id),
        ...res.bottomBar.map((e) => e.id),
      ],
      overflow: res.overflow.map((e) => e.id),
      order: [
        ...res.inComposerLeft.map((e) => e.id),
        ...res.inComposerRight.map((e) => e.id),
        ...res.bottomBar.map((e) => e.id),
        ...res.overflow.map((e) => e.id),
      ],
    };
  },
  "core/messages.workspace-toolbar": (snapshot, formFactor) => {
    const res = projectMessagesWorkspaceToolbar(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.pinned, ...res.more],
      limit: res.limit,
    };
  },
  "core/files.browser-toolbar": (snapshot, formFactor) => {
    const res = projectFileBrowserToolbar(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.order],
      limit: res.limit,
    };
  },
  "core/files.workspace-tabs": (snapshot, formFactor) => {
    const res = projectWorkspaceTabs(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.order],
      limit: res.limit,
    };
  },
  "core/files.preview-toolbar": (snapshot, formFactor) => {
    const res = projectFilePreviewToolbar(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.pinned, ...res.more],
      limit: res.limit,
      extra: {
        previewPort: res.previewPort,
        archiveEntryDownload: res.archiveEntryDownload,
        archiveFilter: res.archiveFilter,
      },
    };
  },
  "core/terminal.history-and-pane-actions": (snapshot, formFactor) => {
    const res = projectTerminalActions(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.order],
      limit: res.limit,
    };
  },
  "core/inbox.detail-toolbar": (snapshot, formFactor) => {
    const res = projectInboxDetailToolbar(snapshot, formFactor);
    return {
      visible: [...res.pinnedHeader],
      overflow: [...res.moreHeader],
      order: [...res.pinnedHeader, ...res.moreHeader],
      extra: {
        showDetailStatus: res.showDetailStatus,
        showReplyQuote: res.showReplyQuote,
      },
    };
  },
  "core/tasks.detail-toolbar": (snapshot, formFactor) => {
    const res = projectTasksDetailToolbar(snapshot, formFactor);
    return {
      visible: [...res.pinnedHeader],
      overflow: [...res.moreHeader],
      order: [...res.pinnedHeader, ...res.moreHeader],
      limit: res.limit,
      extra: {
        showDeliverables: res.showDeliverables,
        showWatchInfo: res.showWatchInfo,
        showStoryDiagram: res.showStoryDiagram,
      },
    };
  },
  "core/schedules.automation-toolbar": (snapshot, formFactor) => {
    const res = projectSchedulesAutomationToolbar(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.pinned, ...res.more],
      limit: res.limit,
    };
  },
  "core/devices.actions": (snapshot, formFactor) => {
    const res = projectDevicesActions(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.pinned, ...res.more],
      limit: res.limit,
    };
  },
  "core/projects.spaces-actions": (snapshot, formFactor) => {
    const res = projectSpacesActions(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.activeOrder],
      limit: res.limit,
    };
  },
  "core/web-and-document-preview.toolbar": (snapshot, formFactor) => {
    const res = projectWebPreviewToolbar(snapshot, formFactor);
    return {
      visible: [...res.pinned],
      overflow: [...res.more],
      order: [...res.pinned, ...res.more],
      limit: res.limit,
    };
  },
  "core/agents.directory-actions": (snapshot, formFactor) => {
    const res = projectAgentsDirectory(snapshot, formFactor);
    const visible = res.order.filter((id) => res.visibility[id] === "pinned");
    const overflow = res.order.filter((id) => res.visibility[id] === "more");
    return {
      visible,
      overflow,
      order: [...res.order],
    };
  },
};

function buildAuditSnapshots(region: WorkbenchRegionDef, formFactor: UIPlacementFormFactor, limit: number) {
  const scope = webUIPlacementScope(formFactor);
  const regionId = uIPlacementRegionID(region.id);
  const recEntries: UIPlacementEntry[] = region.items
    .filter((item) => !item.hostProtected)
    .map((item) => ({
      id: uIPlacementID(item.id),
      visibility: (formFactor === "compact" && item.compactVisibility)
        ? item.compactVisibility
        : (item.releasedVisibility ?? item.defaultVisibility),
      binding: { hosts: ["web"] },
    }));
  const recommendation = {
    digest: "audit-rec",
    baseline: [{ scope, region_id: regionId, entries: recEntries }],
  };

  // Untouched base snapshot before the user edits `limit`.
  const untouched: PublicPlacements = {
    layout: { owner: OWNER, revision: uIPlacementRevision("r0"), baseline: [], overrides: [] },
    recommendation,
    effective: projectUIPlacements(
      { owner: OWNER, revision: uIPlacementRevision("r0"), baseline: [], overrides: [] },
      recommendation,
      scope,
    ),
  };

  // Layout A: only `limit` written at scope, no adopted entries (#42214 behavior).
  const layoutA = {
    owner: OWNER,
    revision: uIPlacementRevision("rA"),
    baseline: [] as UIPlacementBucket[],
    overrides: [{ scope, region_id: regionId, limit }],
  };
  const snapshotA: PublicPlacements = {
    layout: layoutA,
    recommendation,
    effective: projectUIPlacements(layoutA, recommendation, scope),
  };

  // Layout B: pre-adopt + limit using the shipped released order and visibility for that scope,
  // falling back to the workbench row's visibility only for entries absent from the released catalog.
  const resolvedBefore = resolveWorkbenchRegion(region, untouched, scope, formFactor);
  const releasedScope = formFactor === "compact" ? "web:compact" : "web:regular";
  const releasedEntries = WEB_UI_PLACEMENTS_RELEASED[region.id]?.[releasedScope]?.entries ?? [];
  const releasedRank = new Map(releasedEntries.map((entry, index) => [entry.id, index]));
  const releasedVisibility = new Map(releasedEntries.map((entry) => [entry.id, entry.visibility]));
  const adoptedEntries: UIPlacementEntry[] = resolvedBefore.items
    .filter((row) => row.source === "adoptable" && !row.item.visibilityLocked)
    .map((row, index) => ({ row, index }))
    .sort((a, b) => {
      const ra = releasedRank.get(a.row.item.id) ?? Number.MAX_SAFE_INTEGER;
      const rb = releasedRank.get(b.row.item.id) ?? Number.MAX_SAFE_INTEGER;
      return ra !== rb ? ra - rb : a.index - b.index;
    })
    .map(({ row }) => ({
      id: uIPlacementID(row.item.id),
      visibility: releasedVisibility.get(row.item.id) ?? row.visibility,
      binding: { hosts: ["web"] },
    }));
  const layoutB = {
    owner: OWNER,
    revision: uIPlacementRevision("rB"),
    baseline: adoptedEntries.length ? [{ scope, region_id: regionId, entries: adoptedEntries }] : [],
    overrides: [{ scope, region_id: regionId, limit }],
  };
  const snapshotB: PublicPlacements = {
    layout: layoutB,
    recommendation,
    effective: projectUIPlacements(layoutB, recommendation, scope),
  };

  return { snapshotA, snapshotB };
}

const LIMIT_REGIONS = WORKBENCH_REGIONS.filter((region) => Boolean(region.limitConfig));

describe("limit-only vs pre-adopt+limit runtime parity across all limitConfig workbench regions (#42214)", () => {
  it("covers every region in WORKBENCH_REGIONS declaring limitConfig with zero omissions", () => {
    const catalogIds = LIMIT_REGIONS.map((r) => r.id).sort();
    const testedIds = Object.keys(RUNTIME_RESOLVERS).sort();
    expect(testedIds).toEqual(catalogIds);
  });

  for (const region of LIMIT_REGIONS) {
    const minAllowed = Math.min(...region.limitConfig!.options);
    const limits = Array.from(new Set([1, minAllowed]));

    for (const formFactor of ["regular", "compact"] as const) {
      for (const limit of limits) {
        it(`${region.id} (${formFactor}, limit=${limit}): limit-only matches pre-adopt+limit`, () => {
          const resolver = RUNTIME_RESOLVERS[region.id];
          expect(resolver, `missing resolver for ${region.id}`).toBeDefined();
          const { snapshotA, snapshotB } = buildAuditSnapshots(region, formFactor, limit);
          const resultA = resolver!(snapshotA, formFactor);
          const resultB = resolver!(snapshotB, formFactor);
          expect(resultA).toEqual(resultB);
        });
      }
    }
  }
});
