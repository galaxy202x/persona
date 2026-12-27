import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "./ui-placements-client";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "./ui-placements-wire";
import {
  projectSchedulesAutomationToolbar,
  SCHEDULES_AUTOMATION_TOOLBAR_REGION,
  SCHEDULES_DELETE_ROUTINE,
  SCHEDULES_EDIT_ROUTINE,
  SCHEDULES_FILTER_SOURCES,
  SCHEDULES_NEW_ROUTINE,
  SCHEDULES_REFRESH_SUBSCRIPTIONS,
  SCHEDULES_REMOVE_WATCH,
  SCHEDULES_RUN_ROUTINE,
  SCHEDULES_SKIP_NEXT,
  SCHEDULES_USAGE_TASK_OUTCOMES,
} from "../views/assistant/schedules-automation-placements";
import {
  INBOX_CREATE_TODO,
  INBOX_DETAIL_STATUS,
  INBOX_DETAIL_TOOLBAR_REGION,
  INBOX_HAND_OFF,
  INBOX_HANDOFF_IMAGES,
  INBOX_LINK_TASK,
  INBOX_OPEN_SOURCE,
  INBOX_REPLY_QUOTE,
  projectInboxDetailToolbar,
} from "../views/inbox/inbox-detail-toolbar-placements";
import {
  projectWebPreviewToolbar,
  WEB_PREVIEW_COPY_LINK,
  WEB_PREVIEW_OPEN_TAB,
  WEB_PREVIEW_TOOLBAR_REGION,
} from "../views/link/web-preview-toolbar-placements";
import {
  DEVICES_ACTIONS_REGION,
  DEVICES_ADD_COMPUTER,
  DEVICES_CONNECTION_DETAILS,
  DEVICES_COPY_SETUP,
  DEVICES_LOAD_DEFINITION,
  DEVICES_PAIRED_DEVICES,
  DEVICES_SHARE_SETUP,
  DEVICES_VIEW_MODE,
  projectDevicesActions,
} from "../views/machines/devices-actions-placements";
import {
  MESSAGES_COLLABORATION_MENTIONS,
  MESSAGES_COLLABORATION_QUARANTINE,
  MESSAGES_NEW_COLLABORATION,
  MESSAGES_PIN,
  MESSAGES_REFRESH,
  MESSAGES_SETTINGS,
  MESSAGES_WORKSPACE_TOOLBAR_REGION,
  projectMessagesWorkspaceToolbar,
} from "../views/messages/messages-workspace-placements";
import {
  FILE_BROWSER_COPY_PATH,
  FILE_BROWSER_TOOLBAR_REGION,
  FILE_BROWSER_TOUCHED_ONLY,
  FILE_BROWSER_UPLOAD,
  projectFileBrowserToolbar,
} from "../views/session/files/file-browser-toolbar-placements";
import {
  FILE_EDIT,
  FILE_PREVIEW_HISTORY,
  FILE_PREVIEW_RELOAD,
  FILE_PREVIEW_TOOLBAR_REGION,
  FILE_PUBLISH_REVIEW,
  FILE_REVIEW_COMMENTS,
  FILE_VIEW_MODE,
  projectFilePreviewToolbar,
} from "../views/session/files/file-preview-toolbar-placements";
import {
  projectWorkspaceTabs,
  WORKSPACE_BROWSER,
  WORKSPACE_CHANGES,
  WORKSPACE_GIT,
  WORKSPACE_TABS_REGION,
  WORKSPACE_WORKTREE_MENU,
} from "../views/session/files/workspace-tabs-placements";
import {
  PROJECTS_SPACE_ARCHIVE,
  PROJECTS_SPACE_EDIT_README,
  PROJECTS_SPACE_HISTORY,
  PROJECTS_SPACE_LINK_TODO,
  PROJECTS_SPACE_MUTE,
  PROJECTS_SPACE_NEW_CHAT,
  PROJECTS_SPACE_PIN,
  PROJECTS_SPACE_REFRESH,
  PROJECTS_SPACE_UNLINK_TODO,
  PROJECTS_SPACES_ACTIONS_REGION,
  projectSpacesActions,
} from "../views/spaces/spaces-actions-placements";
import {
  projectTerminalActions,
  TERMINAL_ACTIONS_REGION,
  TERMINAL_HISTORY,
  TERMINAL_NEW,
  TERMINAL_SHORTCUTS,
  TERMINAL_WRAP,
} from "../views/terminal/terminal-actions-placements";

const OWNER = {
  kind: "hub_public" as const,
  hub_scope: "default",
  manager_id: uIPlacementManagerID("assistant"),
};

function makeLimitOnly(regionId: string, scope: "web:regular" | "web:compact", limit: number): PublicPlacements {
  const bucket: UIPlacementBucket = {
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(regionId),
    limit,
  };
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("rev-1"),
      baseline: [],
      overrides: [bucket],
    },
    recommendation: {
      digest: "rec-1",
      baseline: [],
    },
    effective: [bucket],
  };
}

function makePartialHide(
  regionId: string,
  scope: "web:regular" | "web:compact",
  hiddenId: string,
): PublicPlacements {
  const bucket: UIPlacementBucket = {
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(regionId),
    entries: [{
      id: uIPlacementID(hiddenId),
      visibility: "hidden" as UIPlacementVisibility,
      binding: { hosts: ["web"] },
    }],
  };
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("rev-2"),
      baseline: [],
      overrides: [bucket],
    },
    recommendation: {
      digest: "rec-2",
      baseline: [],
    },
    effective: [bucket],
  };
}

function makeWithResolved(
  regionId: string,
  scope: "web:regular" | "web:compact",
  entries: ReadonlyArray<{ id: string; visibility: UIPlacementVisibility; variant?: string }>,
  limit?: number,
): PublicPlacements {
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("rev-resolved"),
      baseline: [],
      overrides: [],
    },
    recommendation: {
      digest: "rec-resolved",
      baseline: [],
    },
    effective: [],
    resolved: [{
      scope: uIPlacementScope(scope),
      region_id: uIPlacementRegionID(regionId),
      count_rule: "overflow",
      ...(limit !== undefined ? { limit } : {}),
      entries: entries.map((e) => ({
        id: uIPlacementID(e.id),
        visibility: e.visibility,
        ...(e.variant ? { variant: uIPlacementEntryVariantID(e.variant) } : {}),
        source: "override" as const,
      })),
    }],
  };
}

describe("Limit-only overflow runtime parity across 10 Web regions", () => {
  it("core/messages.workspace-toolbar keeps defaults and spills overflow on limit-only", () => {
    const res = projectMessagesWorkspaceToolbar(makeLimitOnly(MESSAGES_WORKSPACE_TOOLBAR_REGION, "web:regular", 2), "regular");
    expect(res.pinned).toEqual([MESSAGES_PIN, MESSAGES_REFRESH]);
    expect(res.more).toEqual([
      MESSAGES_NEW_COLLABORATION,
      MESSAGES_SETTINGS,
      MESSAGES_COLLABORATION_MENTIONS,
      MESSAGES_COLLABORATION_QUARANTINE,
    ]);
    expect(res.headerPinned).toEqual([MESSAGES_PIN, MESSAGES_REFRESH]);
    expect(res.headerMore).toEqual([MESSAGES_NEW_COLLABORATION, MESSAGES_SETTINGS]);
    expect(res.limit).toBe(2);

    const hidden = projectMessagesWorkspaceToolbar(makePartialHide(MESSAGES_WORKSPACE_TOOLBAR_REGION, "web:regular", MESSAGES_REFRESH), "regular");
    expect(hidden.hidden.has(MESSAGES_REFRESH)).toBe(true);
    expect(hidden.pinned).toContain(MESSAGES_PIN);
    expect(hidden.pinned).toContain(MESSAGES_SETTINGS);

    const srv = projectMessagesWorkspaceToolbar(
      makeWithResolved(MESSAGES_WORKSPACE_TOOLBAR_REGION, "web:regular", [{ id: MESSAGES_SETTINGS, visibility: "pinned" }], 1),
      "regular",
    );
    expect(srv.pinned).toEqual([MESSAGES_SETTINGS]);
    expect(srv.more).toContain(MESSAGES_PIN);
  });

  it("core/files.preview-toolbar keeps header + tail defaults and spills header overflow on limit-only", () => {
    const res = projectFilePreviewToolbar(makeLimitOnly(FILE_PREVIEW_TOOLBAR_REGION, "web:regular", 2), "regular");
    expect(res.pinned).toEqual([FILE_VIEW_MODE, FILE_EDIT]);
    expect(res.more).toEqual([FILE_REVIEW_COMMENTS, FILE_PUBLISH_REVIEW]);
    expect(res.hidden.has(FILE_PREVIEW_RELOAD)).toBe(true);
    expect(res.hidden.has(FILE_PREVIEW_HISTORY)).toBe(true);
    expect(res.previewPort).toBe("pinned");
    expect(res.archiveEntryDownload).toBe("pinned");
    expect(res.archiveFilter).toBe("pinned");
    expect(res.limit).toBe(2);

    const zero = projectFilePreviewToolbar(makeLimitOnly(FILE_PREVIEW_TOOLBAR_REGION, "web:compact", 0), "compact");
    expect(zero.pinned).toEqual([]);
    expect(zero.more).toEqual([FILE_VIEW_MODE, FILE_EDIT, FILE_REVIEW_COMMENTS, FILE_PUBLISH_REVIEW]);
    expect(zero.previewPort).toBe("pinned");
  });

  it("core/schedules.automation-toolbar keeps defaults and spills overflow on limit-only", () => {
    const res = projectSchedulesAutomationToolbar(makeLimitOnly(SCHEDULES_AUTOMATION_TOOLBAR_REGION, "web:regular", 2), "regular");
    expect(res.pinned).toEqual([SCHEDULES_NEW_ROUTINE, SCHEDULES_REMOVE_WATCH]);
    expect(res.more).toEqual([
      SCHEDULES_REFRESH_SUBSCRIPTIONS,
      SCHEDULES_FILTER_SOURCES,
      SCHEDULES_RUN_ROUTINE,
      SCHEDULES_SKIP_NEXT,
      SCHEDULES_EDIT_ROUTINE,
      SCHEDULES_DELETE_ROUTINE,
    ]);
    expect(res.visibility[SCHEDULES_USAGE_TASK_OUTCOMES]).toBe("hidden");
    expect(res.limit).toBe(2);
  });

  it("core/devices.actions keeps all 7 defaults and spills overflow on limit-only", () => {
    const res = projectDevicesActions(makeLimitOnly(DEVICES_ACTIONS_REGION, "web:regular", 3), "regular");
    expect(res.pinned).toEqual([DEVICES_VIEW_MODE, DEVICES_LOAD_DEFINITION, DEVICES_ADD_COMPUTER]);
    expect(res.more).toEqual([
      DEVICES_COPY_SETUP,
      DEVICES_SHARE_SETUP,
      DEVICES_CONNECTION_DETAILS,
      DEVICES_PAIRED_DEVICES,
    ]);
    expect(res.hidden.size).toBe(0);
    expect(res.limit).toBe(3);
  });

  it("core/projects.spaces-actions keeps defaults and spills overflow on limit-only", () => {
    const res = projectSpacesActions(makeLimitOnly(PROJECTS_SPACES_ACTIONS_REGION, "web:regular", 2), "regular");
    expect(res.pinned).toEqual([PROJECTS_SPACE_HISTORY, PROJECTS_SPACE_NEW_CHAT]);
    expect(res.more).toEqual([
      PROJECTS_SPACE_REFRESH,
      PROJECTS_SPACE_LINK_TODO,
      PROJECTS_SPACE_PIN,
      PROJECTS_SPACE_MUTE,
      PROJECTS_SPACE_EDIT_README,
      PROJECTS_SPACE_ARCHIVE,
      PROJECTS_SPACE_UNLINK_TODO,
    ]);
    expect(res.hidden.size).toBe(0);
    expect(res.limit).toBe(2);
  });

  it("core/web-and-document-preview.toolbar keeps defaults and spills overflow on limit-only", () => {
    const res = projectWebPreviewToolbar(makeLimitOnly(WEB_PREVIEW_TOOLBAR_REGION, "web:regular", 0), "regular");
    expect(res.pinned).toEqual([]);
    expect(res.more).toEqual([WEB_PREVIEW_OPEN_TAB, WEB_PREVIEW_COPY_LINK]);
    expect(res.hidden.size).toBe(0);
    expect(res.limit).toBe(0);
  });

  it("core/files.browser-toolbar honors limit-only cap by spilling pinned entries to more", () => {
    const res = projectFileBrowserToolbar(makeLimitOnly(FILE_BROWSER_TOOLBAR_REGION, "web:regular", 1), "regular");
    expect(res.live).toBe(true);
    expect(res.pinned).toEqual([FILE_BROWSER_UPLOAD]);
    expect(res.more).toContain(FILE_BROWSER_COPY_PATH);
    expect(res.visibility[FILE_BROWSER_COPY_PATH]).toBe("more");
    expect(res.visibility[FILE_BROWSER_TOUCHED_ONLY]).toBe("hidden");
    expect(res.limit).toBe(1);
  });

  it("core/files.workspace-tabs honors limit-only cap by spilling pinned entries to more", () => {
    const res = projectWorkspaceTabs(makeLimitOnly(WORKSPACE_TABS_REGION, "web:regular", 2), "regular");
    expect(res.pinned).toEqual([WORKSPACE_BROWSER, WORKSPACE_GIT]);
    expect(res.visibility[WORKSPACE_CHANGES]).toBe("more");
    expect(res.more).toContain(WORKSPACE_CHANGES);
    expect(res.more).toContain(WORKSPACE_WORKTREE_MENU);
    expect(res.limit).toBe(2);
  });

  it("core/terminal.history-and-pane-actions honors limit-only cap by spilling pinned entries to more", () => {
    const res = projectTerminalActions(makeLimitOnly(TERMINAL_ACTIONS_REGION, "web:regular", 1), "regular");
    expect(res.pinned).toEqual([TERMINAL_NEW]);
    expect(res.visibility[TERMINAL_HISTORY]).toBe("more");
    expect(res.visibility[TERMINAL_SHORTCUTS]).toBe("more");
    expect(res.more).toContain(TERMINAL_HISTORY);
    expect(res.more).toContain(TERMINAL_SHORTCUTS);
    expect(res.more).toContain(TERMINAL_WRAP);
    expect(res.limit).toBe(1);
  });

  it("core/inbox.detail-toolbar honors limit-only cap on header actions while keeping non-header defaults", () => {
    const regular = projectInboxDetailToolbar(makeLimitOnly(INBOX_DETAIL_TOOLBAR_REGION, "web:regular", 1), "regular");
    expect(regular.pinnedHeader).toEqual([INBOX_LINK_TASK]);
    expect(regular.moreHeader).toEqual([INBOX_CREATE_TODO, INBOX_OPEN_SOURCE, INBOX_HAND_OFF]);
    expect(regular.showDetailStatus).toBe(true);
    expect(regular.showReplyQuote).toBe(true);
    expect(regular.showHandoffImages).toBe(false);
    expect(regular.visibility[INBOX_DETAIL_STATUS]).toBe("pinned");
    expect(regular.visibility[INBOX_REPLY_QUOTE]).toBe("pinned");
    expect(regular.visibility[INBOX_HANDOFF_IMAGES]).toBe("hidden");
    expect(regular.limit).toBe(1);

    const compact = projectInboxDetailToolbar(makeLimitOnly(INBOX_DETAIL_TOOLBAR_REGION, "web:compact", 1), "compact");
    expect(compact.pinnedHeader).toEqual([]);
    expect(compact.moreHeader).toEqual([INBOX_LINK_TASK, INBOX_CREATE_TODO, INBOX_OPEN_SOURCE, INBOX_HAND_OFF]);
    expect(compact.showDetailStatus).toBe(true);
  });
});
