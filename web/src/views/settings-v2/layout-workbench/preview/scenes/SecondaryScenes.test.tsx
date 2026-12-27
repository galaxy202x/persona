// @vitest-environment jsdom
// Regression tests for the 5 lazy secondary preview scenes (#28869 Phase 12-7):
// Messages, Schedules, Devices, Spaces, and Web & Document Preview.
// Covers authoritative projection (pinned / more overflow / hidden X-Ray), zone & item selection,
// desktop + compact viewports, catalog scene mapping, toolbar switcher, and WorkbenchSearch auto-scene switching.
import { act, type ReactElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n, t } from "../../../../../i18n";
import { loadPages } from "../../../../../lib/lazy-page";
import type { PublicPlacements } from "../../../../../lib/ui-placements-client";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../../../../lib/ui-placements-projection";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "../../../../../lib/ui-placements-wire";
import {
  WORKBENCH_REGIONS,
  getWorkbenchRegion,
  type WorkbenchScene,
} from "../../../interface-layout-catalog";
import { InterfaceLayoutPreview } from "../../../InterfaceLayoutPreview";
import type { ResolvedWorkbenchRegion } from "../../../interface-layout-model";
import { createWorkbenchProjection, withNavigationPreferences } from "../../projection";
import { useWorkbenchController } from "../../useWorkbenchController";
import { WorkbenchToolbar } from "../../WorkbenchToolbar";
import { AgentsScene } from "./AgentsScene";
import { DevicesScene } from "./DevicesScene";
import { FilesScene } from "./FilesScene";
import { InboxScene } from "./InboxScene";
import { MessagesScene } from "./MessagesScene";
import { NewAgentScene } from "./NewAgentScene";
import { OverviewScene } from "./OverviewScene";
import { SchedulesScene } from "./SchedulesScene";
import { SpacesScene } from "./SpacesScene";
import { TasksScene } from "./TasksScene";
import { TerminalScene } from "./TerminalScene";
import { WebDocumentPreviewScene } from "./WebDocumentPreviewScene";
import { WorkspaceBoardScene } from "./WorkspaceBoardScene";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeAll(async () => {
  await initI18n("en");
  await loadPages();
}, 60_000);

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  localStorage.removeItem("persona.ui-layout.advanced-options");
  act(() => {
    root.unmount();
  });
  host.remove();
  vi.restoreAllMocks();
});

function buildRegions(
  regionId: string,
  entries: ReadonlyArray<{ id: string; visibility: UIPlacementVisibility }>,
  formFactor: UIPlacementFormFactor = "regular",
  limit?: number,
) {
  const baseline: UIPlacementBucket[] = [
    {
      region_id: uIPlacementRegionID(regionId),
      scope: uIPlacementScope("global"),
      ...(limit !== undefined ? { limit } : {}),
      entries: entries.map((e) => ({
        id: uIPlacementID(e.id),
        binding: { hosts: ["web"] },
        visibility: e.visibility,
      })),
    },
  ];
  const snapshot: PublicPlacements = {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("rev-1"),
      baseline,
      overrides: [],
    },
    recommendation: { digest: "catalog", baseline },
  };
  const base = createWorkbenchProjection(snapshot)(webUIPlacementScope(formFactor), formFactor);
  return withNavigationPreferences(base, [], false).regionsById;
}

function withVisibility(
  regions: ReadonlyMap<string, ResolvedWorkbenchRegion>,
  regionId: string,
  entries: ReadonlyArray<{ id: string; visibility: UIPlacementVisibility }>,
  limit: number,
) {
  const region = regions.get(regionId)!;
  const states = new Map(entries.map((entry) => [entry.id, entry.visibility]));
  const next = new Map(regions);
  next.set(regionId, {
    ...region,
    limit,
    items: region.items.map((entry) => ({
      ...entry,
      visibility: entry.item.hostProtected ? entry.visibility : states.get(entry.item.id) ?? "hidden",
    })),
  });
  return next;
}

describe("Phase 12-7 secondary scene catalog & lazy coverage", () => {
  it("maps each of the 5 regions to its dedicated WorkbenchScene and keeps zero unmapped regions", () => {
    const expected: Record<string, WorkbenchScene> = {
      "core/agents.directory-actions": "agents",
      "core/agents.row-menu": "agents",
      "core/agents.history-actions": "agents",
      "core/agents.launch-bar": "new_agent",
      "core/agents.workspace-board-toolbar": "workspace_board",
      "core/agents.worktree-actions": "workspace_board",
      "core/messages.workspace-toolbar": "messages",
      "core/schedules.automation-toolbar": "schedules",
      "core/devices.actions": "devices",
      "core/projects.spaces-actions": "spaces",
      "core/web-and-document-preview.toolbar": "web_preview",
    };

    for (const [regionId, scene] of Object.entries(expected)) {
      const def = getWorkbenchRegion(regionId);
      expect(def?.scene).toBe(scene);
      expect(t(`settings-ui-layout.scene_${scene}`)).not.toBe(`settings-ui-layout.scene_${scene}`);
    }

    const validScenes = new Set<WorkbenchScene>([
      "chat",
      "files",
      "terminal",
      "inbox",
      "overview",
      "tasks",
      "agents",
      "new_agent",
      "workspace_board",
      "messages",
      "schedules",
      "devices",
      "spaces",
      "web_preview",
    ]);
    for (const region of WORKBENCH_REGIONS) {
      expect(validScenes.has(region.scene)).toBe(true);
    }
  });
});

describe("Secondary scenes authoritative projection (pinned, more, hidden X-Ray, focus, selection)", () => {
  it("MessagesScene consumes pinned, more overflow menu, hidden X-Ray, and click callbacks without fetch", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();

    const regionId = "core/messages.workspace-toolbar";
    const regionsById = buildRegions(regionId, [
      { id: "core/messages.pin", visibility: "pinned" },
      { id: "core/messages.refresh", visibility: "more" },
      { id: "core/messages.new-collaboration", visibility: "hidden" },
      { id: "core/messages.settings", visibility: "pinned" },
      { id: "core/messages.collaboration-mentions", visibility: "pinned" },
      { id: "core/messages.collaboration-quarantine", visibility: "hidden" },
    ]);

    act(() => {
      root.render(
        <MessagesScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId="core/messages.pin"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    expect(host.querySelector('[data-ui-placement="core/messages.pin"][data-ui-focused="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/messages.collaboration-mentions"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/messages.refresh"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/messages.new-collaboration"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/messages.collaboration-quarantine"]')).toBeNull();

    const moreLabel = t("settings-ui-layout.item_header_more");
    // Open overflow menu and pick `core/messages.refresh`
    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${moreLabel}"]`)!;
    await act(async () => moreBtn.click());
    const menuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(menuItems.length).toBe(1);
    await act(async () => menuItems[0]!.click());
    expect(onSelectItem).toHaveBeenCalledWith(regionId, "core/messages.refresh", moreBtn);

    // Enable X-Ray hidden reveal
    act(() => {
      root.render(
        <MessagesScene
          formFactor="compact"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId={null}
          showHidden={true}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    const ghostBtn = host.querySelector<HTMLElement>('[data-ui-placement="core/messages.new-collaboration"][data-ui-ghost="true"]')!;
    expect(ghostBtn).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/messages.collaboration-quarantine"][data-ui-ghost="true"]')).not.toBeNull();
    await act(async () => ghostBtn.click());
    expect(onSelectItem).toHaveBeenCalledWith(regionId, "core/messages.new-collaboration", ghostBtn);

    const zone = host.querySelector<HTMLElement>(`[data-uil-slot="${regionId}"]`)!;
    await act(async () => zone.click());
    expect(onSelectZone).toHaveBeenCalledWith(regionId, zone);
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("SchedulesScene exposes pinned items, splits row vs header overflow menus, and ghosts hidden controls", async () => {
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const regionId = "core/schedules.automation-toolbar";
    const regionsById = buildRegions(regionId, [
      { id: "core/schedules.new-routine", visibility: "pinned" },
      { id: "core/schedules.run-routine", visibility: "pinned" },
      { id: "core/schedules.skip-next", visibility: "more" },
      { id: "core/schedules.edit-routine", visibility: "more" },
      { id: "core/schedules.delete-routine", visibility: "hidden" },
      { id: "core/schedules.remove-watch", visibility: "pinned" },
      { id: "core/schedules.refresh-subscriptions", visibility: "more" },
      { id: "core/schedules.filter-sources", visibility: "hidden" },
    ]);

    act(() => {
      root.render(
        <SchedulesScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId="core/schedules.run-routine"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    expect(host.querySelector('[data-ui-placement="core/schedules.new-routine"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/schedules.run-routine"][data-ui-focused="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/schedules.remove-watch"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/schedules.delete-routine"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/schedules.filter-sources"]')).toBeNull();

    // Two overflow buttons: header overflow (refresh-subscriptions) + row overflow (skip-next, edit-routine)
    const moreLabel = t("settings-ui-layout.item_header_more");
    const moreBtns = [...host.querySelectorAll<HTMLButtonElement>(`button[aria-label="${moreLabel}"]`)];
    expect(moreBtns).toHaveLength(2);
    await act(async () => moreBtns[1]!.click());
    const rowMenuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(rowMenuItems).toHaveLength(2);
    await act(async () => rowMenuItems[0]!.click());
    expect(onSelectItem).toHaveBeenCalledWith(regionId, "core/schedules.skip-next", moreBtns[1]);

    // X-Ray shows hidden controls
    act(() => {
      root.render(
        <SchedulesScene
          formFactor="compact"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId={null}
          showHidden={true}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelector('[data-ui-placement="core/schedules.delete-routine"][data-ui-ghost="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/schedules.filter-sources"][data-ui-ghost="true"]')).not.toBeNull();
  });

  it("DevicesScene renders cards, view-mode, setup actions, footnote, overflow menu, and ghosted hidden controls", async () => {
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const regionId = "core/devices.actions";
    const regionsById = buildRegions(regionId, [
      { id: "core/devices.view-mode", visibility: "pinned" },
      { id: "core/devices.load-definition", visibility: "hidden" },
      { id: "core/devices.add-computer", visibility: "pinned" },
      { id: "core/devices.copy-setup", visibility: "pinned" },
      { id: "core/devices.share-setup", visibility: "more" },
      { id: "core/devices.connection-details", visibility: "pinned" },
      { id: "core/devices.paired-devices", visibility: "more" },
    ]);

    act(() => {
      root.render(
        <DevicesScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId="core/devices.view-mode"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    expect(host.querySelector('[data-ui-placement="core/devices.view-mode"][data-ui-focused="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/devices.add-computer"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/devices.copy-setup"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/devices.load-definition"]')).toBeNull();

    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
    await act(async () => moreBtn.click());
    const items = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(items).toHaveLength(2);
    await act(async () => items[0]!.click());
    expect(onSelectItem).toHaveBeenCalledWith(regionId, "core/devices.share-setup", moreBtn);

    act(() => {
      root.render(
        <DevicesScene
          formFactor="compact"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId={null}
          showHidden={true}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelector('[data-ui-placement="core/devices.load-definition"][data-ui-ghost="true"]')).not.toBeNull();
  });

  it("SpacesScene handles header actions, linked task controls, Space Notes edit button, overflow, and X-Ray", async () => {
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const regionId = "core/projects.spaces-actions";
    const regionsById = buildRegions(regionId, [
      { id: "core/projects.space-history", visibility: "pinned" },
      { id: "core/projects.space-new-chat", visibility: "pinned" },
      { id: "core/projects.space-refresh", visibility: "hidden" },
      { id: "core/projects.space-pin", visibility: "more" },
      { id: "core/projects.space-mute", visibility: "more" },
      { id: "core/projects.space-edit-readme", visibility: "pinned" },
      { id: "core/projects.space-archive", visibility: "more" },
      { id: "core/projects.space-link-todo", visibility: "pinned" },
      { id: "core/projects.space-unlink-todo", visibility: "hidden" },
    ]);

    act(() => {
      root.render(
        <SpacesScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId="core/projects.space-edit-readme"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    expect(host.querySelector('[data-ui-placement="core/projects.space-history"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/projects.space-edit-readme"][data-ui-focused="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/projects.space-link-todo"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/projects.space-refresh"]')).toBeNull();

    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
    await act(async () => moreBtn.click());
    const items = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(items).toHaveLength(3);
    await act(async () => items[0]!.click());
    expect(onSelectItem).toHaveBeenCalledWith(regionId, "core/projects.space-pin", moreBtn);

    act(() => {
      root.render(
        <SpacesScene
          formFactor="compact"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId={null}
          showHidden={true}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelector('[data-ui-placement="core/projects.space-refresh"][data-ui-ghost="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/projects.space-unlink-todo"][data-ui-ghost="true"]')).not.toBeNull();
  });

  it("WebDocumentPreviewScene mirrors PanelHeader toolbar projection in desktop and phone views", async () => {
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const regionId = "core/web-and-document-preview.toolbar";
    const regionsById = buildRegions(regionId, [
      { id: "core/web-and-document-preview.copy-link", visibility: "more" },
      { id: "core/web-and-document-preview.open-tab", visibility: "pinned" },
    ]);

    act(() => {
      root.render(
        <WebDocumentPreviewScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId={regionId}
          focusedItemId="core/web-and-document-preview.open-tab"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    const openTab = host.querySelector<HTMLElement>('[data-ui-placement="core/web-and-document-preview.open-tab"][data-ui-focused="true"]')!;
    expect(openTab).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/web-and-document-preview.copy-link"]')).toBeNull();
    await act(async () => openTab.click());
    expect(onSelectItem).toHaveBeenCalledWith(regionId, "core/web-and-document-preview.open-tab", openTab);

    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-ui-layout.item_header_more")}"]`)!;
    await act(async () => moreBtn.click());
    const items = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')];
    expect(items).toHaveLength(1);
    await act(async () => items[0]!.click());
    expect(onSelectItem).toHaveBeenCalledWith(regionId, "core/web-and-document-preview.copy-link", moreBtn);

    // Hidden X-Ray in compact phone view
    const hiddenRegions = buildRegions(
      regionId,
      [
        { id: "core/web-and-document-preview.copy-link", visibility: "hidden" },
        { id: "core/web-and-document-preview.open-tab", visibility: "pinned" },
      ],
      "compact",
    );
    act(() => {
      root.render(
        <WebDocumentPreviewScene
          formFactor="compact"
          regionsById={hiddenRegions}
          activeRegionId={regionId}
          focusedItemId={null}
          showHidden={true}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelector('[data-ui-placement="core/web-and-document-preview.copy-link"][data-ui-ghost="true"]')).not.toBeNull();
  });
});

describe("WorkbenchToolbar & WorkbenchSearch secondary scene integration", () => {
  function Harness() {
    const controller = useWorkbenchController({});
    const { navigation, layout, sidebar } = controller;
    return (
      <div ref={navigation.workbenchRef}>
        <WorkbenchToolbar controller={controller} />
        <div data-testid="active-scene">{navigation.scene}</div>
        <InterfaceLayoutPreview
          assistantName={layout.assistantName}
          formFactor={navigation.previewViewport}
          scene={navigation.scene}
          regionsById={layout.regionsById}
          navArrangement={sidebar.navArrangement}
          activeRegionId={navigation.activeRegionId}
          focusedItemId={navigation.focusedItemId}
          showHidden={navigation.showHidden}
          onSelectZone={navigation.handleSelectZone}
          onSelectItem={navigation.handleSelectItem}
        />
      </div>
    );
  }

  it("switches all 5 secondary scenes via the unified Scene dropdown and via WorkbenchSearch auto-scene navigation", async () => {
    // Two of these scenes have advanced controls only.
    localStorage.setItem("persona.ui-layout.advanced-options", "1");
    await act(async () => {
      root.render(<Harness />);
    });

    // 1. Switch through the unified Scene dropdown in WorkbenchToolbar
    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="uil-scene-trigger"]')!;
    expect(trigger).not.toBeNull();

    const secondaryChecks: Array<{ scene: WorkbenchScene; testId: string }> = [
      { scene: "new_agent", testId: "uil-preview-new-agent" },
      { scene: "workspace_board", testId: "uil-preview-workspace-board" },
      { scene: "messages", testId: "uil-preview-messages" },
      { scene: "schedules", testId: "uil-preview-schedules" },
      { scene: "devices", testId: "uil-preview-devices" },
      { scene: "spaces", testId: "uil-preview-spaces" },
      { scene: "web_preview", testId: "uil-preview-web-preview" },
    ];

    for (const { scene, testId } of secondaryChecks) {
      await act(async () => trigger.click());
      const option = host.querySelector<HTMLButtonElement>(`[data-scene-btn="${scene}"]`)!;
      expect(option).not.toBeNull();
      await act(async () => option.click());
      expect(host.querySelector('[data-testid="active-scene"]')?.textContent).toBe(scene);
      expect(host.querySelector(`[data-testid="${testId}"]`)).not.toBeNull();
      expect(trigger.dataset.activeScene).toBe(scene);
    }

    // Return to Chat via unified Scene dropdown
    await act(async () => trigger.click());
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scene-btn="chat"]')!.click();
    });
    expect(host.querySelector('[data-testid="active-scene"]')?.textContent).toBe("chat");

    // 2. Selecting items from each of the 5 regions via WorkbenchSearch automatically switches to the true scene & highlights item
    const searchChecks: Array<{ query: string; itemId: string; expectedScene: WorkbenchScene; testId: string }> = [
      {
        query: t("settings-ui-layout.item_messages_new_collab"),
        itemId: "core/messages.new-collaboration",
        expectedScene: "messages",
        testId: "uil-preview-messages",
      },
      {
        query: t("settings-ui-layout.item_schedules_new_routine"),
        itemId: "core/schedules.new-routine",
        expectedScene: "schedules",
        testId: "uil-preview-schedules",
      },
      {
        query: t("settings-ui-layout.item_devices_add_computer"),
        itemId: "core/devices.add-computer",
        expectedScene: "devices",
        testId: "uil-preview-devices",
      },
      {
        query: t("settings-ui-layout.item_spaces_new_chat"),
        itemId: "core/projects.space-new-chat",
        expectedScene: "spaces",
        testId: "uil-preview-spaces",
      },
      {
        query: t("settings-ui-layout.item_web_preview_open_tab"),
        itemId: "core/web-and-document-preview.open-tab",
        expectedScene: "web_preview",
        testId: "uil-preview-web-preview",
      },
    ];

    const input = host.querySelector<HTMLInputElement>('[data-testid="uil-search-input"]')!;
    const setInputValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;

    for (const { query, itemId, expectedScene, testId } of searchChecks) {
      await act(async () => {
        input.focus();
        setInputValue.call(input, query);
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      const resultBtn = host.querySelector<HTMLButtonElement>(`[data-search-result="${itemId}"]`)!;
      expect(resultBtn, `expected search result for ${itemId}`).not.toBeNull();
      await act(async () => resultBtn.click());
      expect(host.querySelector('[data-testid="active-scene"]')?.textContent).toBe(expectedScene);
      expect(host.querySelector(`[data-testid="${testId}"]`)).not.toBeNull();
      expect(host.querySelector(`[data-ui-placement="${itemId}"][data-ui-focused="true"]`)).not.toBeNull();
    }
  });
});

describe("Toolbar limit overflow parity across secondary scenes", () => {
  it("folds excess pinned entries into the overflow menu when region.limit is configured", async () => {
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const moreLabel = t("settings-ui-layout.item_header_more");

    // 1. TerminalScene: limit = 1 exposes 1 action and spills the 2nd into More
    const termRegionId = "core/terminal.history-and-pane-actions";
    const termRegions = buildRegions(
      termRegionId,
      [
        { id: "core/terminal.new", visibility: "pinned" },
        { id: "core/terminal.history", visibility: "pinned" },
        { id: "core/terminal.wrap", visibility: "pinned" },
      ],
      "regular",
      1,
    );
    act(() => {
      root.render(
        <TerminalScene
          formFactor="regular"
          regionsById={termRegions}
          activeRegionId={termRegionId}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelectorAll(`[data-uil-slot="${termRegionId}"] [data-ui-placement]`)).toHaveLength(1);
    const termMore = host.querySelector<HTMLButtonElement>(`button[aria-label="${moreLabel}"]`)!;
    expect(termMore).not.toBeNull();
    await act(async () => termMore.click());
    expect(document.querySelectorAll('[role="menuitem"]').length).toBeGreaterThanOrEqual(2);
    await act(async () => termMore.click());

    // 2. FilesScene: limit = 1 on preview-toolbar folds excess pinned icons into More
    const filesRegionId = "core/files.preview-toolbar";
    const filesRegions = buildRegions(
      filesRegionId,
      [
        { id: "core/files.view-mode", visibility: "pinned" },
        { id: "core/files.edit", visibility: "pinned" },
        { id: "core/files.review-comments", visibility: "pinned" },
      ],
      "regular",
      1,
    );
    act(() => {
      root.render(
        <FilesScene
          formFactor="regular"
          regionsById={filesRegions}
          activeRegionId={filesRegionId}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelectorAll(`[data-uil-slot="${filesRegionId}"] [data-ui-placement]`)).toHaveLength(4);

    // 3. InboxScene: Web list-toolbar has no More menu so a saved limit = 2 never removes controls;
    //    limit = 1 on detail-toolbar still folds excess pinned actions into the More menu
    const inboxRegionId = "core/inbox.list-toolbar";
    const inboxRegions = new Map(
      buildRegions(
        inboxRegionId,
        [
          { id: "core/inbox.filters", visibility: "pinned" },
          { id: "core/inbox.search", visibility: "pinned" },
          { id: "core/inbox.folders", visibility: "pinned" },
          { id: "core/inbox.history", visibility: "pinned" },
        ],
        "regular",
        2,
      ),
    );
    const inboxDetailId = "core/inbox.detail-toolbar";
    const inboxDetailBase = inboxRegions.get(inboxDetailId)!;
    inboxRegions.set(inboxDetailId, {
      ...inboxDetailBase,
      limit: 1,
      items: inboxDetailBase.items.map((e) => ({ ...e, visibility: "pinned" })),
    });
    act(() => {
      root.render(
        <InboxScene
          formFactor="regular"
          regionsById={inboxRegions}
          activeRegionId={inboxRegionId}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(inboxRegions.get(inboxRegionId)?.region.limitConfig).toBeUndefined();
    expect(host.querySelector('[data-ui-placement="core/inbox.filters"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/inbox.search"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/inbox.folders"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/inbox.history"]')).not.toBeNull();
    expect(host.querySelector(`[data-uil-slot="${inboxRegionId}"]`)?.textContent).not.toContain("+");
    expect(host.querySelector(`[data-uil-slot="${inboxDetailId}"] button[aria-label="${moreLabel}"]`)).not.toBeNull();

    // 4. TasksScene: Web board-toolbar has no More menu so a saved limit = 1 never removes controls;
    //    limit = 1 on detail-toolbar still folds excess pinned actions into the More menu
    const tasksRegionId = "core/tasks.board-toolbar";
    const tasksRegions = new Map(
      buildRegions(
        tasksRegionId,
        [
          { id: "core/tasks.board-find", visibility: "pinned" },
          { id: "core/tasks.open-detail", visibility: "pinned" },
        ],
        "regular",
        1,
      ),
    );
    const tasksDetailId = "core/tasks.detail-toolbar";
    const tasksDetailBase = tasksRegions.get(tasksDetailId)!;
    tasksRegions.set(tasksDetailId, {
      ...tasksDetailBase,
      limit: 1,
      items: tasksDetailBase.items.map((e) => ({ ...e, visibility: "pinned" })),
    });
    act(() => {
      root.render(
        <TasksScene
          formFactor="regular"
          regionsById={tasksRegions}
          activeRegionId={tasksRegionId}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(tasksRegions.get(tasksRegionId)?.region.limitConfig).toBeUndefined();
    expect(host.querySelector('[data-ui-placement="core/tasks.board-find"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/tasks.open-detail"]')).not.toBeNull();
    expect(host.querySelector(`[data-uil-slot="${tasksRegionId}"]`)?.textContent).not.toContain("+");
    expect(host.querySelector(`[data-uil-slot="${tasksDetailId}"] button[aria-label="${moreLabel}"]`)).not.toBeNull();

    // 5. AgentsScene: limit = 2 on directory-actions truncates excess controls with +2 indicator
    const agentsRegionId = "core/agents.directory-actions";
    const agentsRegions = withVisibility(buildRegions(agentsRegionId, [], "regular", 2), agentsRegionId, [
      { id: "core/agents.directory-search", visibility: "pinned" },
      { id: "core/agents.directory-filters", visibility: "pinned" },
      { id: "core/agents.directory-new-agent", visibility: "pinned" },
      { id: "core/agents.directory-new-terminal", visibility: "pinned" },
    ], 2);
    act(() => {
      root.render(
        <AgentsScene
          formFactor="regular"
          regionsById={agentsRegions}
          activeRegionId={agentsRegionId}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    const expectedAgentsOverflow =
      agentsRegions.get(agentsRegionId)!.items.filter((e) => !e.item.hostProtected && e.visibility === "pinned").length - 2;
    expect(host.querySelectorAll(`[data-uil-slot="${agentsRegionId}"] [data-ui-placement]`)).toHaveLength(2);
    expect(host.querySelector(`[data-uil-slot="${agentsRegionId}"]`)?.textContent).toContain(`+${expectedAgentsOverflow}`);

    // 6. OverviewScene: saved limit = 0 never removes Follow all or Arrange and renders no +N pill
    const overviewRegionId = "core/overview.header";
    const overviewRegions = buildRegions(
      overviewRegionId,
      [{ id: "core/overview.follow-all", visibility: "pinned" }],
      "regular",
      0,
    );
    act(() => {
      root.render(
        <OverviewScene
          formFactor="regular"
          regionsById={overviewRegions}
          activeRegionId={overviewRegionId}
          focusedItemId={null}
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(overviewRegions.get(overviewRegionId)?.region.limitConfig).toBeUndefined();
    expect(host.querySelector('[data-ui-placement="core/overview.follow-all"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="protected/overview.arrange"]')).not.toBeNull();
    expect(host.querySelector(`[data-uil-slot="${overviewRegionId}"]`)?.textContent).not.toContain("+");
  });

  it("keeps directory-terminal-history visible in AgentsScene without spending a limit slot, while explicit hidden hides it", () => {
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const render = (node: ReactElement) => act(() => root.render(node));
    const agentsRegionId = "core/agents.directory-actions";

    // 1. Explicit limit 0 spills all other pinned actions but keeps directory-terminal-history visible.
    const zeroRegions = withVisibility(buildRegions(agentsRegionId, [], "regular", 0), agentsRegionId, [
      { id: "core/agents.directory-search", visibility: "pinned" },
      { id: "core/agents.directory-filters", visibility: "pinned" },
      { id: "core/agents.directory-terminal-history", visibility: "pinned" },
    ], 0);
    render(
      <AgentsScene
        formFactor="regular"
        regionsById={zeroRegions}
        activeRegionId={agentsRegionId}
        focusedItemId={null}
        showHidden={false}
        onSelectZone={onSelectZone}
        onSelectItem={onSelectItem}
      />,
    );
    expect(host.querySelector('[data-ui-placement="core/agents.directory-terminal-history"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.directory-search"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.directory-filters"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-agents-dir-more"]')?.textContent).toContain("+2");

    // 2. Wide limit 5 with directory-terminal-history reordered ahead of other pinned items:
    //    terminal-history does not spend a slot, so all 5 non-exempt pinned controls (including New Agent)
    //    and terminal-history stay exposed, and only the 6th non-exempt pinned item spills (+1).
    const baseFive = buildRegions(agentsRegionId, [
      { id: "core/agents.directory-terminal-history", visibility: "pinned" },
      { id: "core/agents.directory-search", visibility: "pinned" },
      { id: "core/agents.directory-filters", visibility: "pinned" },
      { id: "core/agents.directory-grouping", visibility: "pinned" },
      { id: "core/agents.directory-sort", visibility: "pinned" },
      { id: "core/agents.directory-new-agent", visibility: "pinned" },
      { id: "core/agents.directory-new-in-group", visibility: "pinned" },
    ], "regular", 5);
    const fiveRegion = baseFive.get(agentsRegionId)!;
    const fiveOrderedIds = [
      "core/agents.directory-terminal-history",
      "core/agents.directory-search",
      "core/agents.directory-filters",
      "core/agents.directory-grouping",
      "core/agents.directory-sort",
      "core/agents.directory-new-agent",
      "core/agents.directory-new-in-group",
    ];
    const fiveById = new Map<string, (typeof fiveRegion.items)[number]>(
      fiveRegion.items.map((entry) => [entry.item.id, entry]),
    );
    const fiveRegions = new Map(baseFive);
    fiveRegions.set(agentsRegionId, {
      ...fiveRegion,
      limit: 5,
      items: fiveOrderedIds.map((id) => ({ ...fiveById.get(id)!, visibility: "pinned" as const })),
    });
    render(
      <AgentsScene
        formFactor="regular"
        regionsById={fiveRegions}
        activeRegionId={agentsRegionId}
        focusedItemId={null}
        showHidden={false}
        onSelectZone={onSelectZone}
        onSelectItem={onSelectItem}
      />,
    );
    expect(host.querySelector('[data-ui-placement="core/agents.directory-terminal-history"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.directory-new-agent"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.directory-new-in-group"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-agents-dir-more"]')?.textContent).toContain("+1");

    // 3. Explicit hidden still hides directory-terminal-history.
    const hiddenRegions = withVisibility(buildRegions(agentsRegionId, [], "regular", 0), agentsRegionId, [
      { id: "core/agents.directory-search", visibility: "pinned" },
      { id: "core/agents.directory-terminal-history", visibility: "hidden" },
    ], 0);
    render(
      <AgentsScene
        formFactor="regular"
        regionsById={hiddenRegions}
        activeRegionId={agentsRegionId}
        focusedItemId={null}
        showHidden={false}
        onSelectZone={onSelectZone}
        onSelectItem={onSelectItem}
      />,
    );
    expect(host.querySelector('[data-ui-placement="core/agents.directory-terminal-history"]')).toBeNull();
  });

  it("honors explicit limit zero, counts only pinned Agents actions, and keeps Files tail controls outside the cap", async () => {
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();
    const render = (node: ReactElement) => act(() => root.render(node));

    // 1. Explicit zero on the Files header hides the two capped header actions while the three
    //    independent tail controls remain visible.
    const filesRegionId = "core/files.preview-toolbar";
    const filesRegions = withVisibility(buildRegions(filesRegionId, [], "regular", 0), filesRegionId, [
      { id: "core/files.view-mode", visibility: "pinned" },
      { id: "core/files.edit", visibility: "pinned" },
      { id: "core/files.preview-port", visibility: "pinned" },
      { id: "core/files.archive-entry-download", visibility: "pinned" },
      { id: "core/files.archive-filter", visibility: "pinned" },
    ], 0);
    render(
      <FilesScene formFactor="regular" regionsById={filesRegions} activeRegionId={filesRegionId}
        focusedItemId={null} showHidden={false} onSelectZone={onSelectZone} onSelectItem={onSelectItem} />,
    );
    expect(host.querySelector('[data-ui-placement="core/files.view-mode"]')).toBeNull();
    for (const id of ["core/files.preview-port", "core/files.archive-entry-download", "core/files.archive-filter"]) {
      expect(host.querySelector(`[data-ui-placement="${id}"]`), id).not.toBeNull();
    }

    // 2. Agents: a `more` entry between pinned actions does not spend the limit prefix.
    const agentsRegionId = "core/agents.directory-actions";
    const agentsRegions = withVisibility(buildRegions(agentsRegionId, [], "regular", 2), agentsRegionId, [
      { id: "core/agents.directory-search", visibility: "pinned" },
      { id: "core/agents.directory-style", visibility: "more" },
      { id: "core/agents.directory-filters", visibility: "pinned" },
      { id: "core/agents.directory-new-agent", visibility: "pinned" },
    ], 2);
    render(
      <AgentsScene formFactor="regular" regionsById={agentsRegions} activeRegionId={agentsRegionId}
        focusedItemId={null} showHidden={false} onSelectZone={onSelectZone} onSelectItem={onSelectItem} />,
    );
    expect(host.querySelector('[data-ui-placement="core/agents.directory-search"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.directory-filters"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.directory-new-agent"]')).toBeNull();

    // 3. Explicit zero on the Inbox detail toolbar spills every pinned header action.
    const inboxRegionId = "core/inbox.detail-toolbar";
    const inboxRegions = withVisibility(buildRegions(inboxRegionId, [], "regular", 0), inboxRegionId, [
      { id: "core/inbox.link-task", visibility: "pinned" },
      { id: "core/inbox.create-todo", visibility: "pinned" },
    ], 0);
    render(
      <InboxScene formFactor="regular" regionsById={inboxRegions} activeRegionId={inboxRegionId}
        focusedItemId={null} showHidden={false} onSelectZone={onSelectZone} onSelectItem={onSelectItem} />,
    );
    expect(host.querySelector('[data-ui-placement="core/inbox.link-task"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/inbox.create-todo"]')).toBeNull();
  });

  it("AgentsScene renders pure Agents directory, attached row menu, and compact history without New Agent or Board clutter", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();

    const regionsById = buildRegions("core/agents.directory-actions", []);

    act(() => {
      root.render(
        <AgentsScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId="core/agents.directory-actions"
          focusedItemId="core/agents.directory-new-agent"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    // Pure Agents scene hosts only the 3 directory/row/history regions.
    for (const regionId of [
      "core/agents.directory-actions",
      "core/agents.row-menu",
      "core/agents.history-actions",
    ]) {
      expect(host.querySelector(`[data-uil-slot="${regionId}"]`), regionId).not.toBeNull();
    }
    for (const excluded of [
      "core/agents.launch-bar",
      "core/agents.workspace-board-toolbar",
      "core/agents.worktree-actions",
    ]) {
      expect(host.querySelector(`[data-uil-slot="${excluded}"]`), excluded).toBeNull();
    }

    // 1. Directory header exposes pinned controls and tucks `more` controls inside the overflow menu.
    expect(host.querySelector('[data-ui-placement="core/agents.directory-filters"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.directory-new-agent"][data-ui-focused="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.directory-style"]')).toBeNull();
    const dirMoreBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-agents-dir-more"]')!;
    expect(dirMoreBtn).not.toBeNull();
    await act(async () => dirMoreBtn.click());
    const dirMenu = host.querySelector('[data-testid="uil-agents-dir-menu"]')!;
    expect(dirMenu).not.toBeNull();
    const dirStyleItem = dirMenu.querySelector<HTMLButtonElement>('[data-ui-placement="core/agents.directory-style"]')!;
    expect(dirStyleItem).not.toBeNull();
    await act(async () => dirStyleItem.click());
    expect(onSelectItem).toHaveBeenCalledWith("core/agents.directory-actions", "core/agents.directory-style", dirStyleItem);

    // 2. Attached row context menu renders restrained danger rows (never solid bg-danger-fill) and folds excess `more` items.
    const rowMenu = host.querySelector('[data-testid="uil-agents-row-context-menu"]')!;
    const stopBtn = rowMenu.querySelector<HTMLButtonElement>('[data-ui-placement="protected/agents.row-stop"][data-ui-protected="true"]')!;
    expect(stopBtn).not.toBeNull();
    expect(stopBtn.className).toContain("text-red");
    expect(stopBtn.className).not.toContain("bg-danger-fill");
    expect(rowMenu.querySelector('[data-ui-placement="core/agents.row-promote-unread"]')).toBeNull();
    const rowMoreToggle = rowMenu.querySelector<HTMLButtonElement>('[data-testid="uil-agents-row-more-toggle"]')!;
    expect(rowMoreToggle).not.toBeNull();
    await act(async () => rowMoreToggle.click());
    expect(rowMenu.querySelector('[data-ui-placement="core/agents.row-copy-resume"]')).not.toBeNull();

    // 3. History bar exposes pinned items and opens its More menu cleanly.
    expect(host.querySelector('[data-ui-placement="core/agents.history-filter"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.history-compare-runs"]')).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-agents-history-more"]')!.click());
    expect(host.querySelector('[data-testid="uil-agents-history-menu"] [data-ui-placement="core/agents.history-compare-runs"]')).not.toBeNull();

    // 4. Compact form factor + X-Ray reveal hidden items as ghost elements.
    act(() => {
      root.render(
        <AgentsScene
          formFactor="compact"
          regionsById={regionsById}
          activeRegionId="core/agents.row-menu"
          focusedItemId={null}
          showHidden={true}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelector('[data-testid="uil-preview-agents"][data-compact="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.row-promote-unread"][data-ui-ghost="true"]')).not.toBeNull();
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("NewAgentScene renders a dedicated centered /agents/new preview with frameless launch bar, Options menu, and Recent Setups", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();

    const regionsById = buildRegions("core/agents.launch-bar", []);

    act(() => {
      root.render(
        <NewAgentScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId="core/agents.launch-bar"
          focusedItemId="core/agents.launch-machine"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    expect(host.querySelector('[data-testid="uil-preview-new-agent"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.launch-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.directory-actions"]')).toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.row-menu"]')).toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.worktree-actions"]')).toBeNull();

    // Pinned launch bar controls + recent setups strip are exposed; secondary options default to hidden until enabled.
    expect(host.querySelector('[data-ui-placement="core/agents.launch-machine"][data-ui-focused="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.launch-workspace"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.launch-empty-start"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.launch-recent-setups"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.launch-worktree"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-new-agent-launch-more"]')).toBeNull();

    // When a secondary launch option is enabled as `more`, it renders behind the Options trigger.
    const launchWithMore = new Map(regionsById);
    const baseLaunchForMore = launchWithMore.get("core/agents.launch-bar")!;
    launchWithMore.set("core/agents.launch-bar", {
      ...baseLaunchForMore,
      items: baseLaunchForMore.items.map((e) =>
        e.item.id === "core/agents.launch-worktree" ? { ...e, visibility: "more" } : e,
      ),
    });
    act(() => {
      root.render(
        <NewAgentScene
          formFactor="regular"
          regionsById={launchWithMore}
          activeRegionId="core/agents.launch-bar"
          focusedItemId="core/agents.launch-machine"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    const launchMoreBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-new-agent-launch-more"]')!;
    expect(launchMoreBtn).not.toBeNull();
    await act(async () => launchMoreBtn.click());
    const launchWorktreeItem = host.querySelector<HTMLButtonElement>(
      '[data-testid="uil-new-agent-launch-menu"] [data-ui-placement="core/agents.launch-worktree"]',
    )!;
    expect(launchWorktreeItem).not.toBeNull();
    await act(async () => launchWorktreeItem.click());
    expect(onSelectItem).toHaveBeenCalledWith("core/agents.launch-bar", "core/agents.launch-worktree", launchWorktreeItem);

    // Compact + X-Ray reveal hidden recent-setups as a ghost control.
    const launchHidden = new Map(regionsById);
    const baseLaunch = launchHidden.get("core/agents.launch-bar")!;
    launchHidden.set("core/agents.launch-bar", {
      ...baseLaunch,
      items: baseLaunch.items.map((e) =>
        e.item.id === "core/agents.launch-recent-setups" ? { ...e, visibility: "hidden" } : e,
      ),
    });
    act(() => {
      root.render(
        <NewAgentScene
          formFactor="compact"
          regionsById={launchHidden}
          activeRegionId="core/agents.launch-bar"
          focusedItemId={null}
          showHidden={true}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelector('[data-testid="uil-preview-new-agent"][data-compact="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.launch-recent-setups"][data-ui-ghost="true"]')).not.toBeNull();
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it("WorkspaceBoardScene renders dedicated board toolbar, Kanban columns, and attached Worktree context menu", async () => {
    const fetchSpy = vi.fn();
    vi.stubGlobal("fetch", fetchSpy);
    const onSelectZone = vi.fn();
    const onSelectItem = vi.fn();

    const regionsById = buildRegions("core/agents.workspace-board-toolbar", []);

    act(() => {
      root.render(
        <WorkspaceBoardScene
          formFactor="regular"
          regionsById={regionsById}
          activeRegionId="core/agents.worktree-actions"
          focusedItemId="core/agents.worktree-open"
          showHidden={false}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });

    expect(host.querySelector('[data-testid="uil-preview-workspace-board"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.workspace-board-toolbar"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.worktree-actions"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.directory-actions"]')).toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.launch-bar"]')).toBeNull();

    // Board toolbar exposes pinned controls and tucks `more` items into its More menu.
    expect(host.querySelector('[data-ui-placement="core/agents.board-select"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.board-move"]')).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-board-toolbar-more"]')!.click());
    const boardMoveItem = host.querySelector<HTMLButtonElement>(
      '[data-testid="uil-board-toolbar-menu"] [data-ui-placement="core/agents.board-move"]',
    )!;
    expect(boardMoveItem).not.toBeNull();
    await act(async () => boardMoveItem.click());
    expect(onSelectItem).toHaveBeenCalledWith("core/agents.workspace-board-toolbar", "core/agents.board-move", boardMoveItem);

    // Attached Worktree context menu exposes regular and restrained destructive actions cleanly.
    const wtMenu = host.querySelector('[data-testid="uil-worktree-context-menu"]')!;
    expect(wtMenu).not.toBeNull();
    expect(wtMenu.querySelector('[data-ui-placement="core/agents.worktree-open"][data-ui-focused="true"]')).not.toBeNull();
    const wtDeleteItem = wtMenu.querySelector<HTMLButtonElement>('[data-ui-placement="core/agents.worktree-delete"]')!;
    expect(wtDeleteItem).not.toBeNull();
    expect(wtDeleteItem.className).toContain("text-red");
    expect(wtDeleteItem.className).not.toContain("bg-danger-fill");
    await act(async () => wtDeleteItem.click());
    expect(onSelectItem).toHaveBeenCalledWith("core/agents.worktree-actions", "core/agents.worktree-delete", wtDeleteItem);

    // Compact + X-Ray reveal hidden worktree actions as ghost controls.
    const wtHidden = new Map(regionsById);
    const baseWt = wtHidden.get("core/agents.worktree-actions")!;
    wtHidden.set("core/agents.worktree-actions", {
      ...baseWt,
      items: baseWt.items.map((e) =>
        e.item.id === "core/agents.worktree-parent" ? { ...e, visibility: "hidden" } : e,
      ),
    });
    act(() => {
      root.render(
        <WorkspaceBoardScene
          formFactor="compact"
          regionsById={wtHidden}
          activeRegionId="core/agents.worktree-actions"
          focusedItemId={null}
          showHidden={true}
          onSelectZone={onSelectZone}
          onSelectItem={onSelectItem}
        />,
      );
    });
    expect(host.querySelector('[data-testid="uil-preview-workspace-board"][data-compact="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/agents.worktree-parent"][data-ui-ghost="true"]')).not.toBeNull();
    expect(fetchSpy).not.toHaveBeenCalled();
  });
});
