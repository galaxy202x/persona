import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "./ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementCountRule,
  type UIPlacementVisibility,
} from "./ui-placements-wire";
import {
  AGENTS_DIR_NEW_AGENT,
  AGENTS_DIR_NEW_TERMINAL,
  AGENTS_DIR_SHELL,
  AGENTS_DIR_TERMINAL_HISTORY,
  AGENTS_DIRECTORY_DEFAULTS,
  AGENTS_DIRECTORY_ENTRY_IDS,
  AGENTS_DIRECTORY_REGION,
  projectAgentsDirectory,
} from "../views/agents/agents-directory-placements";
import {
  CONVERSATION_TASK_TRAY_BAR,
  CONVERSATION_TASK_TRAY_FINISHED,
  CONVERSATION_TASK_TRAY_NEEDS,
  CONVERSATION_TASK_TRAY_PARKED,
  CONVERSATION_TASK_TRAY_REGION,
  CONVERSATION_TASK_TRAY_REVIEW,
  CONVERSATION_TASK_TRAY_RUNNING,
  CONVERSATION_TASK_TRAY_SUMMARY,
  CONVERSATION_TASK_TRAY_VERIFY,
  CONVERSATION_TASK_TRAY_WRAPUP,
  projectConversationTaskTray,
} from "../views/assistant/conversation-task-tray-placements";
import {
  INBOX_FILTERS,
  INBOX_FOLDERS,
  INBOX_HISTORY,
  INBOX_HISTORY_REFRESH,
  INBOX_LIST_TOOLBAR_REGION,
  INBOX_SEARCH,
  INBOX_SELECTION_ACTIONS,
  INBOX_SOURCE_SCOPES,
  projectInboxListToolbar,
} from "../views/inbox/inbox-list-toolbar-placements";
import {
  projectTasksBoardToolbar,
  TASKS_BOARD_FIND,
  TASKS_BOARD_TOOLBAR_REGION,
  TASKS_OPEN_DETAIL,
} from "../views/tasks/tasks-board-toolbar-placements";

const OWNER = {
  kind: "hub_public" as const,
  hub_scope: "default",
  manager_id: uIPlacementManagerID("assistant"),
};

function makeLimitOnly(
  regionId: string,
  scope: "web:regular" | "web:compact",
  limit: number,
): PublicPlacements {
  const bucket: UIPlacementBucket = {
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(regionId),
    limit,
  };
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("rev-limit-only"),
      baseline: [],
      overrides: [bucket],
    },
    recommendation: {
      digest: "rec-limit-only",
      baseline: [],
    },
    effective: [bucket],
  };
}

function makeAdoptedWithLimit(
  regionId: string,
  scope: "web:regular" | "web:compact",
  entries: ReadonlyArray<{ id: string; visibility: UIPlacementVisibility }>,
  limit: number,
): PublicPlacements {
  const baselineBucket: UIPlacementBucket = {
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(regionId),
    entries: entries.map((e) => ({
      id: uIPlacementID(e.id),
      visibility: e.visibility,
      binding: { hosts: ["web"] },
    })),
  };
  const overrideBucket: UIPlacementBucket = {
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(regionId),
    limit,
  };
  const effectiveBucket: UIPlacementBucket = {
    ...baselineBucket,
    limit,
  };
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("rev-adopted-limit"),
      baseline: [baselineBucket],
      overrides: [overrideBucket],
    },
    recommendation: {
      digest: "rec-adopted-limit",
      baseline: [baselineBucket],
    },
    effective: [effectiveBucket],
  };
}

function makeServerResolved(
  regionId: string,
  scope: "web:regular" | "web:compact",
  countRule: UIPlacementCountRule,
  entries: ReadonlyArray<{ id: string; visibility: UIPlacementVisibility }>,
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
      count_rule: countRule,
      ...(limit !== undefined ? { limit } : {}),
      entries: entries.map((e) => ({
        id: uIPlacementID(e.id),
        visibility: e.visibility,
        source: "override" as const,
      })),
    }],
  };
}

describe("No-More Web regions ignore limit even under truncate", () => {
  const allTrayEntries = [
    CONVERSATION_TASK_TRAY_BAR,
    CONVERSATION_TASK_TRAY_NEEDS,
    CONVERSATION_TASK_TRAY_RUNNING,
    CONVERSATION_TASK_TRAY_VERIFY,
    CONVERSATION_TASK_TRAY_PARKED,
    CONVERSATION_TASK_TRAY_REVIEW,
    CONVERSATION_TASK_TRAY_FINISHED,
    CONVERSATION_TASK_TRAY_WRAPUP,
    CONVERSATION_TASK_TRAY_SUMMARY,
  ].map((id) => ({ id, visibility: "pinned" as UIPlacementVisibility }));

  const allCapsules = ["needs", "running", "verify", "parked", "review", "finished", "wrapup", "summary"];

  it.each([0, 1])("core/conversation.task-tray keeps all capsules at limit=%i across limit-only, adopted+limit, and server resolved truncate", (limit) => {
    const limitOnly = projectConversationTaskTray(makeLimitOnly(CONVERSATION_TASK_TRAY_REGION, "web:regular", limit), "regular");
    const adopted = projectConversationTaskTray(makeAdoptedWithLimit(CONVERSATION_TASK_TRAY_REGION, "web:regular", allTrayEntries, limit), "regular");
    const server = projectConversationTaskTray(makeServerResolved(CONVERSATION_TASK_TRAY_REGION, "web:regular", "truncate", allTrayEntries, limit), "regular");

    for (const projected of [limitOnly, adopted, server]) {
      expect(projected).toEqual({ showBar: true, capsuleOrder: allCapsules });
    }
  });

  it("core/conversation.task-tray still honors explicit hide and custom order", () => {
    const server = projectConversationTaskTray(
      makeServerResolved(
        CONVERSATION_TASK_TRAY_REGION,
        "web:regular",
        "truncate",
        [
          { id: CONVERSATION_TASK_TRAY_BAR, visibility: "pinned" },
          { id: CONVERSATION_TASK_TRAY_SUMMARY, visibility: "pinned" },
          { id: CONVERSATION_TASK_TRAY_PARKED, visibility: "hidden" },
          { id: CONVERSATION_TASK_TRAY_NEEDS, visibility: "pinned" },
        ],
        1,
      ),
      "regular",
    );
    expect(server.showBar).toBe(true);
    expect(server.capsuleOrder[0]).toBe("summary");
    expect(server.capsuleOrder).not.toContain("parked");
    expect(server.capsuleOrder).toHaveLength(7);
  });

  const allInboxEntries = [
    INBOX_SEARCH,
    INBOX_FILTERS,
    INBOX_FOLDERS,
    INBOX_SOURCE_SCOPES,
    INBOX_HISTORY,
    INBOX_HISTORY_REFRESH,
    INBOX_SELECTION_ACTIONS,
  ].map((id) => ({ id, visibility: "pinned" as UIPlacementVisibility }));

  it.each([0, 1])("core/inbox.list-toolbar keeps all controls at limit=%i across limit-only, adopted+limit, and server resolved truncate", (limit) => {
    const limitOnly = projectInboxListToolbar(makeLimitOnly(INBOX_LIST_TOOLBAR_REGION, "web:regular", limit), "regular");
    const adopted = projectInboxListToolbar(makeAdoptedWithLimit(INBOX_LIST_TOOLBAR_REGION, "web:regular", allInboxEntries, limit), "regular");
    const server = projectInboxListToolbar(makeServerResolved(INBOX_LIST_TOOLBAR_REGION, "web:regular", "truncate", allInboxEntries, limit), "regular");

    for (const projected of [limitOnly, adopted, server]) {
      expect(projected.visible).toEqual(allInboxEntries.map((e) => e.id));
      expect(projected.listOrder).toEqual([INBOX_SEARCH, INBOX_FILTERS, INBOX_FOLDERS]);
      expect(projected.showSearch).toBe(true);
      expect(projected.showFilters).toBe(true);
      expect(projected.showFolders).toBe(true);
      expect(projected.showSourceScopes).toBe(true);
      expect(projected.showHistory).toBe(true);
      expect(projected.showHistoryRefresh).toBe(true);
      expect(projected.showSelectionActions).toBe(true);
    }
  });

  it("core/inbox.list-toolbar still honors explicit hide and custom order", () => {
    const server = projectInboxListToolbar(
      makeServerResolved(
        INBOX_LIST_TOOLBAR_REGION,
        "web:regular",
        "truncate",
        [
          { id: INBOX_FOLDERS, visibility: "pinned" },
          { id: INBOX_SEARCH, visibility: "pinned" },
          { id: INBOX_FILTERS, visibility: "hidden" },
          { id: INBOX_SOURCE_SCOPES, visibility: "pinned" },
          { id: INBOX_HISTORY, visibility: "pinned" },
          { id: INBOX_HISTORY_REFRESH, visibility: "pinned" },
          { id: INBOX_SELECTION_ACTIONS, visibility: "pinned" },
        ],
        1,
      ),
      "regular",
    );
    expect(server.listOrder).toEqual([INBOX_FOLDERS, INBOX_SEARCH]);
    expect(server.showFilters).toBe(false);
    expect(server.showSelectionActions).toBe(true);
  });

  const allTaskBoardEntries = [
    TASKS_BOARD_FIND,
    TASKS_OPEN_DETAIL,
  ].map((id) => ({ id, visibility: "pinned" as UIPlacementVisibility }));

  it.each([0, 1])("core/tasks.board-toolbar keeps all controls at limit=%i across limit-only, adopted+limit, and server resolved truncate", (limit) => {
    const limitOnly = projectTasksBoardToolbar(makeLimitOnly(TASKS_BOARD_TOOLBAR_REGION, "web:regular", limit), "regular");
    const adopted = projectTasksBoardToolbar(makeAdoptedWithLimit(TASKS_BOARD_TOOLBAR_REGION, "web:regular", allTaskBoardEntries, limit), "regular");
    const server = projectTasksBoardToolbar(makeServerResolved(TASKS_BOARD_TOOLBAR_REGION, "web:regular", "truncate", allTaskBoardEntries, limit), "regular");

    for (const projected of [limitOnly, adopted, server]) {
      expect(projected.visible).toEqual([TASKS_BOARD_FIND, TASKS_OPEN_DETAIL]);
      expect(projected.showBoardFind).toBe(true);
      expect(projected.showOpenDetail).toBe(true);
    }
  });

  it("core/tasks.board-toolbar still honors explicit hide and custom order", () => {
    const server = projectTasksBoardToolbar(
      makeServerResolved(
        TASKS_BOARD_TOOLBAR_REGION,
        "web:regular",
        "truncate",
        [
          { id: TASKS_OPEN_DETAIL, visibility: "pinned" },
          { id: TASKS_BOARD_FIND, visibility: "hidden" },
        ],
        0,
      ),
      "regular",
    );
    expect(server.visible).toEqual([TASKS_OPEN_DETAIL]);
    expect(server.showBoardFind).toBe(false);
    expect(server.showOpenDetail).toBe(true);
  });
});

describe("core/agents.directory-actions overflow with Terminal History preserved", () => {
  const adoptedRegularEntries = AGENTS_DIRECTORY_ENTRY_IDS.map((id) => ({
    id,
    visibility: AGENTS_DIRECTORY_DEFAULTS[id],
  }));

  it("keeps Terminal History in toolbar at limit=0 while spilling New Agent into + menu, matching limit-only and adopted+limit", () => {
    const limitOnly = projectAgentsDirectory(makeLimitOnly(AGENTS_DIRECTORY_REGION, "web:regular", 0), "regular");
    const adopted = projectAgentsDirectory(makeAdoptedWithLimit(AGENTS_DIRECTORY_REGION, "web:regular", adoptedRegularEntries, 0), "regular");
    const server = projectAgentsDirectory(makeServerResolved(AGENTS_DIRECTORY_REGION, "web:regular", "overflow", adoptedRegularEntries, 0), "regular");

    expect(limitOnly).toEqual(adopted);
    expect(server).toEqual(adopted);

    expect(limitOnly.live).toBe(true);
    expect(limitOnly.toolbarOrder).toEqual([AGENTS_DIR_TERMINAL_HISTORY]);
    expect(limitOnly.showTerminalHistoryInline).toBe(true);
    expect(limitOnly.visibility[AGENTS_DIR_TERMINAL_HISTORY]).toBe("pinned");

    expect(limitOnly.showNewAgentInline).toBe(false);
    expect(limitOnly.visibility[AGENTS_DIR_NEW_AGENT]).toBe("more");
    expect(limitOnly.addMenuOrder).toEqual([AGENTS_DIR_NEW_AGENT, AGENTS_DIR_NEW_TERMINAL, AGENTS_DIR_SHELL]);
  });

  it("matches limit-only and adopted+limit at positive limits and honors explicit hide on Terminal History", () => {
    const limitOnly4 = projectAgentsDirectory(makeLimitOnly(AGENTS_DIRECTORY_REGION, "web:regular", 4), "regular");
    const adopted4 = projectAgentsDirectory(makeAdoptedWithLimit(AGENTS_DIRECTORY_REGION, "web:regular", adoptedRegularEntries, 4), "regular");
    expect(limitOnly4).toEqual(adopted4);
    expect(limitOnly4.toolbarOrder).toEqual([AGENTS_DIR_TERMINAL_HISTORY]);
    expect(limitOnly4.showNewAgentInline).toBe(false);

    const hiddenHistory = projectAgentsDirectory(
      makeServerResolved(
        AGENTS_DIRECTORY_REGION,
        "web:regular",
        "overflow",
        adoptedRegularEntries.map((e) =>
          e.id === AGENTS_DIR_TERMINAL_HISTORY ? { ...e, visibility: "hidden" as UIPlacementVisibility } : e,
        ),
        0,
      ),
      "regular",
    );
    expect(hiddenHistory.toolbarOrder).toEqual([]);
    expect(hiddenHistory.showTerminalHistoryInline).toBe(false);
    expect(hiddenHistory.visibility[AGENTS_DIR_TERMINAL_HISTORY]).toBe("hidden");
  });
});
