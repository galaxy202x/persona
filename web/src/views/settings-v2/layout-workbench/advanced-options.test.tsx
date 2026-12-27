// @vitest-environment jsdom
// "Advanced options" (#43015): off, the workbench leaves the rarely adjusted controls out of what it shows. It never
// writes, and every plan and write still covers the complete layout.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n } from "../../../i18n";
import { loadPages } from "../../../lib/lazy-page";
import * as client from "../../../lib/ui-placements-client";
import * as plans from "../../../lib/ui-placements-plan";
import { COMPACT_FOCUS_PRESET_ID } from "../../../lib/ui-placements-edits";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, uIPlacementVariantID,
  type UIPlacementBucket, type UIPlacementPlan,
} from "../../../lib/ui-placements-wire";
import { resetSidebarRowDisplay, setSidebarRowDisplayOption } from "../../../lib/sidebar-display";
import { isAdvancedItem, isAdvancedScene, WORKBENCH_REGIONS, type WorkbenchItemDef } from "../interface-layout-catalog";
import { resolveWorkbenchRegion } from "../interface-layout-model";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";
import { withNavigationPreferences } from "./projection";
import { useWorkbenchController, type WorkbenchController } from "./useWorkbenchController";

// Each test mounts the whole page, some of them twice: more than the default five seconds on a busy machine.
vi.setConfig({ testTimeout: 30_000 });

const KEY = "persona.ui-layout.advanced-options";
const REGULAR = uIPlacementScope("web:regular");
const GLOBAL = uIPlacementScope("global");
const SIDEBAR = "core/navigation.sidebar-conversations";
const CHROME = "core/conversation.chrome";
const TRAY = "core/conversation.task-tray";
const PROCESS = "core/message.process-blocks";
const TASKS = "core/conversation.tasks";
const TIMESTAMP = "core/navigation.conversation-row-timestamp";

/** The agreed list, 127 controls. Every other control in the catalog is advanced. */
const COMMON: Record<string, string[]> = {
  "core/navigation.sidebar-header":
    ["core/navigation.search-chats", "core/navigation.open-split", "core/navigation.theme", "core/navigation.fullscreen"],
  "core/navigation.sidebar-conversations":
    ["core/navigation.conversation-create", "core/navigation.conversation-create-direction", "core/navigation.conversation-hover-card", "core/navigation.conversation-pinned-section", "core/navigation.conversation-tag-groups", "core/navigation.conversation-waiting-section", "core/navigation.conversation-recent-section"],
  "core/navigation.sidebar-agents":
    ["core/navigation.sidebar-agents-section", "core/navigation.sidebar-agents-add", "core/navigation.sidebar-history", "core/navigation.sidebar-terminal"],
  "core/navigation.sidebar-footer": ["core/navigation.sidebar-spaces", "core/navigation.sidebar-usage"],
  "core/navigation.mobile-tab-bar": ["core/navigation.phone-messages", "core/navigation.phone-external-chats"],
  "core/conversation.header":
    ["core/conversation.tasks", "core/conversation.locate-in-sidebar", "core/conversation.session-overview", "core/conversation.files", "core/conversation.new-chat", "core/conversation.share", "core/conversation.find", "core/conversation.knowledge", "core/conversation.ask-on-side", "core/conversation.terminal", "core/conversation.git", "core/conversation.review-changes", "core/conversation.chat-width"],
  "core/conversation.chrome": ["core/conversation.nav-rail", "core/conversation.question-outline"],
  "core/message.process-blocks": ["core/message.background-activity"],
  "core/message.footer":
    ["core/message.copy", "core/message.fork", "core/message.quote", "core/message.translate", "core/message.turn-usage", "core/message.scroll-to-top", "core/message.forward", "core/message.share-image", "core/message.star", "core/message.react"],
  "core/message.selection-toolbar":
    ["core/message.selection-copy", "core/message.selection-share", "core/message.selection-translate", "core/message.selection-ask-on-side"],
  "core/composer.actions":
    ["core/composer.open-attachments", "core/composer.model", "core/composer.context-meter", "core/composer.permission-mode", "core/composer.follow-up-mode", "core/composer.attach-local", "core/composer.attach-plan", "module/voice/dictation"],
  "core/composer.trailing-actions": ["module/voice/call"],
  "core/composer.status-bar": ["core/composer.status-source", "core/composer.status-workspace", "core/composer.status-quota"],
  "core/overview.cards-and-sections":
    ["core/overview.computers", "core/overview.tokens", "core/overview.knowledge", "core/overview.persona"],
  "core/files.workspace-tabs":
    ["core/files.workspace-browser", "core/files.workspace-git", "core/files.workspace-changes", "core/files.workspace-review"],
  "core/files.browser-toolbar": ["core/files.tree", "core/files.hidden-files", "core/files.touched-only", "core/files.upload"],
  "core/files.preview-toolbar": ["core/files.view-mode", "core/files.edit", "core/files.review-comments", "core/files.preview-history"],
  "core/terminal.history-and-pane-actions":
    ["core/terminal.new", "core/terminal.history", "core/terminal.shortcuts", "core/terminal.files", "core/terminal.pane-actions"],
  "core/inbox.list-toolbar":
    ["core/inbox.filters", "core/inbox.search", "core/inbox.folders", "core/inbox.source-scopes", "core/inbox.history"],
  "core/inbox.detail-toolbar": ["core/inbox.link-task", "core/inbox.create-todo", "core/inbox.open-source", "core/inbox.hand-off"],
  "core/tasks.board-toolbar": ["core/tasks.board-find"],
  "core/tasks.direction-okr": ["module/task-workspace/direction-okr"],
  "core/tasks.detail-toolbar": ["core/tasks.open-deliverables", "core/tasks.handoff", "core/tasks.watch-info", "core/tasks.story-diagram"],
  "core/schedules.automation-toolbar": ["core/schedules.new-routine", "core/schedules.run-routine", "core/schedules.filter-sources"],
  "core/messages.workspace-toolbar":
    ["core/messages.pin", "core/messages.new-collaboration", "core/messages.settings", "core/messages.collaboration-mentions"],
  "core/devices.actions":
    ["core/devices.view-mode", "core/devices.load-definition", "core/devices.add-computer", "core/devices.paired-devices"],
  "core/projects.spaces-actions": ["core/projects.space-history", "core/projects.space-new-chat", "core/projects.space-link-todo"],
  "core/agents.directory-actions":
    ["core/agents.directory-search", "core/agents.directory-filters", "core/agents.directory-grouping", "core/agents.directory-sort", "core/agents.directory-style", "core/agents.directory-new-agent", "core/agents.directory-terminal-history"],
  "core/agents.launch-bar":
    ["core/agents.launch-machine", "core/agents.launch-workspace", "core/agents.launch-empty-start", "core/agents.launch-recent-setups", "core/agents.launch-worktree", "core/agents.launch-compare-runs", "core/agents.launch-engine-host"],
  "core/overview.header": ["core/overview.follow-all"],
  "core/media.online-meetings": ["module/recording/online-meetings"],
};
const COMMON_IDS = new Set(Object.values(COMMON).flat());
const ADVANCED_IDS = WORKBENCH_REGIONS.flatMap((region) => region.items.filter((item) => !item.hostProtected && !COMMON_IDS.has(item.id)).map((item) => item.id as string));
const LEFT_OUT_REGIONS = WORKBENCH_REGIONS.map((region) => region.id as string).filter((id) => !(id in COMMON) && id !== "core/navigation.sidebar-pages");
/** The regions this layout has adopted. */
const ADOPTED = new Set<string>([SIDEBAR, CHROME, TRAY, PROCESS, "core/conversation.header", "core/composer.actions"]);
/** Recommended, not adopted yet: the overall recommendation has something to add among the advanced controls. */
const NOT_ADOPTED = new Set(["core/conversation.goal-bar", "core/conversation.task-tray-needs"]);

function snapshot(overrides: UIPlacementBucket[] = [
  { region_id: uIPlacementRegionID("core/conversation.header"), scope: REGULAR, entries: [{ id: uIPlacementID(TASKS), visibility: "hidden" }] },
  { region_id: uIPlacementRegionID(SIDEBAR), scope: REGULAR, entries: [{ id: uIPlacementID(TIMESTAMP), visibility: "hidden" }] },
  { region_id: uIPlacementRegionID(PROCESS), scope: REGULAR, entries: [{ id: uIPlacementID("core/message.work-steps"), visibility: "hidden" }] },
  { region_id: uIPlacementRegionID(TRAY), scope: REGULAR, entries: [{ id: uIPlacementID("core/conversation.task-tray-running"), visibility: "hidden" }] },
]): client.PublicPlacements {
  const buckets = (adoptedOnly: boolean): UIPlacementBucket[] => WORKBENCH_REGIONS
    .filter((region) => ADOPTED.has(region.id))
    .map((region) => ({
      region_id: uIPlacementRegionID(region.id), scope: GLOBAL,
      entries: region.items
        .filter((item) => !item.hostProtected && !(adoptedOnly && NOT_ADOPTED.has(item.id)))
        .map((item) => ({ id: uIPlacementID(item.id), visibility: "pinned" as const, binding: { hosts: ["web"] as "web"[] } })),
    }));
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("r1"), baseline: buckets(true), overrides,
    },
    recommendation: { digest: "d1", baseline: buckets(false) },
  };
}

const flush = async (times = 14) => { for (let i = 0; i < times; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); }); };
/** Long enough for the frames in which a located control is looked for. */
const frames = async () => { for (let i = 0; i < 4; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 60)); }); };
const find = (selector: string) => document.querySelector<HTMLElement>(selector);
const byId = (id: string) => find(`[data-testid="${id}"]`);
const canvas = (id: string) => find(`[data-uil-slot] [data-ui-placement="${id}"], [data-uil-slot][data-ui-placement="${id}"]`);
/** Every control on the canvas and in the lists, read in one pass. */
const shownIds = () => ({
  canvas: new Set([...document.querySelectorAll<HTMLElement>("[data-uil-slot] [data-ui-placement]")].map((el) => el.dataset.uiPlacement)),
  lists: new Set([...document.querySelectorAll<HTMLElement>("[data-deck-row]")].map((el) => el.dataset.deckRow)),
});
const advancedSwitch = () => byId("uil-advanced-toggle") as HTMLButtonElement;
const isOn = () => advancedSwitch().getAttribute("aria-checked") === "true";
const click = async (element: Element | null) => { expect(element).not.toBeNull(); await act(async () => (element as HTMLElement).click()); await flush(); };
const hiddenCount = () => Number(byId("uil-hud-hidden-count")?.textContent ?? 0);
const filterText = (filter: string) => find(`[data-feed-filter="${filter}"]`)!.textContent!;
const numberIn = (text: string) => Number(/\d+/.exec(text)![0]);
const openScenes = async () => { await click(byId("uil-scene-trigger")); return [...document.querySelectorAll<HTMLElement>("[data-scene-btn]")].map((el) => el.dataset.sceneBtn!); };
const goTo = async (scene: string) => { await openScenes(); await click(find(`[data-scene-btn="${scene}"]`)); };
const sceneNow = () => byId("uil-scene-trigger")!.dataset.activeScene;
const activeCards = () => [...document.querySelectorAll<HTMLElement>('[data-feed-slot][data-active="true"]')].map((el) => el.dataset.feedSlot);
const search = async (text: string) => {
  const input = byId("uil-search-input") as HTMLInputElement;
  await act(async () => {
    input.focus();
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await flush();
};

let host: HTMLDivElement;
let root: Root;
let patch: ReturnType<typeof vi.spyOn>;
let fetchSpy: ReturnType<typeof vi.fn>;

const mount = async () => { root = createRoot(host); await act(async () => root.render(<InterfaceLayoutPage />)); await flush(); };

beforeAll(async () => { await loadPages(); }, 60_000);

beforeEach(async () => {
  localStorage.clear();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("IntersectionObserver", class { observe() {} unobserve() {} disconnect() {} });
  fetchSpy = vi.fn(async () => Response.json({}));
  vi.stubGlobal("fetch", fetchSpy);
  await initI18n("en");
  vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(snapshot());
  vi.spyOn(client, "usePublicUIPlacementsReadOnly").mockReturnValue(undefined);
  vi.spyOn(client, "usePrivateUIPlacements").mockReturnValue(undefined);
  vi.spyOn(client, "usePrivateUIPlacementsReadOnly").mockReturnValue("not_ready");
  patch = vi.spyOn(client, "patchPublicUIPlacements").mockResolvedValue({ status: "saved", revision: uIPlacementRevision("r2") });
  host = document.createElement("div");
  document.body.append(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetSidebarRowDisplay();
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("the marks", () => {
  // These need no page.
  beforeEach(() => { root = createRoot(host); });

  it("are exactly the 127 agreed controls, each in its region", () => {
    const marked = WORKBENCH_REGIONS.flatMap((region) => region.items.filter((item) => item.common).map((item) => `${region.id} ${item.id}`));
    expect(marked.sort()).toEqual(Object.entries(COMMON).flatMap(([region, ids]) => ids.map((id) => `${region} ${id}`)).sort());
    expect(marked).toHaveLength(127);
    // The sidebar's pages are not in the catalog: their region is marked instead, and no other is.
    expect(WORKBENCH_REGIONS.filter((region) => region.common).map((region) => region.id)).toEqual(["core/navigation.sidebar-pages"]);
  });

  it("make a control added without one advanced", () => {
    const region = WORKBENCH_REGIONS.find(({ id }) => id === "core/message.footer")!;
    const added = { ...region.items[0]!, id: "core/message.added-later", common: undefined } as unknown as WorkbenchItemDef;
    expect(isAdvancedItem(added)).toBe(true);
    const resolved = resolveWorkbenchRegion({ ...region, items: [...region.items, added] }, undefined, REGULAR, "regular");
    const ids = (advanced: boolean) => withNavigationPreferences([resolved], [], false, undefined, advanced).visibleRegions[0]!.items.map((entry) => entry.item.id);
    expect(ids(false)).not.toContain(added.id);
    expect(ids(true)).toContain(added.id);
  });

  it("leave out only the scenes that have nothing common", () => {
    expect([...new Set(WORKBENCH_REGIONS.map((region) => region.scene))].filter(isAdvancedScene).sort()).toEqual(["web_preview", "workspace_board"]);
    expect(isAdvancedScene("timeline")).toBe(false);
  });
});

describe("the switch", () => {
  it("is off by default and remembered in this browser", async () => {
    await mount();
    expect(advancedSwitch().getAttribute("role")).toBe("switch");
    expect(advancedSwitch().title).toBe("Show controls that are rarely adjusted");
    expect(isOn()).toBe(false);
    expect(localStorage.getItem(KEY)).toBeNull();
    await click(advancedSwitch());
    expect(isOn()).toBe(true);
    act(() => root.unmount());
    await mount();
    expect(isOn()).toBe(true);
    await click(advancedSwitch());
    act(() => root.unmount());
    await mount();
    expect(isOn()).toBe(false);
  });

  it("starts off and still works when the browser refuses storage", async () => {
    const refuse = () => { throw new Error("refused"); };
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(refuse);
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(refuse);
    await mount();
    expect(isOn()).toBe(false);
    await click(advancedSwitch());
    expect(isOn()).toBe(true);
  });

  it("says how many advanced controls are customized, and nothing when none is", async () => {
    await mount();
    expect(find(".uil-advanced-label")!.textContent).toBe("Advanced options · 3 customized");
    expect(advancedSwitch().getAttribute("aria-label")).toBe("Advanced options · 3 customized");
    // The order, style and limit of a region that is left out are settings too: only this tells. The header's own limit is on screen.
    vi.mocked(client.usePublicUIPlacements).mockReturnValue(snapshot([
      { region_id: uIPlacementRegionID(TRAY), scope: REGULAR, order: [uIPlacementID("core/conversation.task-tray-summary")] },
      { region_id: uIPlacementRegionID("core/conversation.interactive-cards"), scope: REGULAR, variant: uIPlacementVariantID("compact") },
      { region_id: uIPlacementRegionID("core/web-and-document-preview.toolbar"), scope: REGULAR, limit: 1 },
      { region_id: uIPlacementRegionID("core/conversation.header"), scope: REGULAR, limit: 2 },
    ]));
    await act(async () => root.render(<InterfaceLayoutPage />));
    expect(find(".uil-advanced-label")!.textContent).toBe("Advanced options · 3 customized");
    vi.mocked(client.usePublicUIPlacements).mockReturnValue(snapshot([]));
    await act(async () => root.render(<InterfaceLayoutPage />));
    expect(find(".uil-advanced-label")!.textContent).toBe("Advanced options");
  });

  it("writes nothing and keeps the canvas where it is", async () => {
    await mount();
    await click(byId("uil-zoom-in"));
    const frame = () => byId("uil-zoom-reset")!.textContent + [...document.querySelectorAll<HTMLElement>("[class*=uil-stage]")].map((el) => el.getAttribute("style")).join("|");
    const before = frame();
    fetchSpy.mockClear();
    await click(advancedSwitch());
    expect(frame()).toBe(before);
    await click(advancedSwitch());
    expect(frame()).toBe(before);
    expect(patch).not.toHaveBeenCalled();
    expect(fetchSpy).not.toHaveBeenCalled();
  });
});

describe("what the workbench shows", () => {
  it("leaves the advanced controls and regions out of the canvas and lists of every scene", async () => {
    await mount();
    await click(byId("uil-show-hidden-toggle"));
    const lists = shownIds().lists;
    expect(ADVANCED_IDS.filter((id) => lists.has(id))).toEqual([]);
    expect(LEFT_OUT_REGIONS.filter((id) => find(`[data-feed-slot="${id}"]`))).toEqual([]);
    const scenes = await openScenes();
    await click(byId("uil-scene-trigger"));
    const missing = ["web_preview", "workspace_board"];
    expect(scenes).toHaveLength(13);
    expect(scenes.filter((scene) => missing.includes(scene))).toEqual([]);
    for (const scene of scenes.filter((id) => id !== "timeline")) {
      await goTo(scene);
      expect(sceneNow()).toBe(scene);
      const drawn = shownIds().canvas;
      expect(ADVANCED_IDS.filter((id) => drawn.has(id)), scene).toEqual([]);
      expect(LEFT_OUT_REGIONS.filter((id) => find(`[data-uil-slot="${id}"]`)), scene).toEqual([]);
      const own = WORKBENCH_REGIONS.filter((region) => region.scene === scene && region.id in COMMON).map((region) => region.id as string);
      expect(own.some((id) => find(`[data-uil-slot="${id}"]`)), scene).toBe(true);
      expect(isOn(), scene).toBe(false);
    }
  });

  it("keeps the common neighbours, and shows everything when on", async () => {
    await mount();
    await click(byId("uil-show-hidden-toggle"));
    const off = shownIds();
    for (const id of ["core/message.background-activity", "core/conversation.nav-rail", "core/navigation.conversation-recent-section", "protected/sidebar.main-chat"]) {
      expect(off.canvas.has(id), id).toBe(true);
    }
    expect(off.lists.has("core/conversation.question-outline")).toBe(true);
    // Locked entries come and go with their region.
    expect(off.lists.has("protected/sidebar.main-chat")).toBe(true);
    expect(off.lists.has("protected/interaction.approve")).toBe(false);
    for (const trigger of ["uil-preview-hover-card-trigger", "uil-preview-conv-menu-trigger", "uil-preview-usage-popover-trigger"]) expect(byId(trigger), trigger).toBeNull();
    await click(advancedSwitch());
    const on = shownIds();
    for (const id of ["core/conversation.topics-bar", "core/conversation.goal-bar", "core/message.thinking-block", "core/conversation.task-tray-needs", TIMESTAMP, "protected/interaction.approve"]) {
      expect(on.canvas.has(id), id).toBe(true);
    }
    // Controls of modules that are off stay away either way.
    expect(ADVANCED_IDS.filter((id) => !on.lists.has(id) && !id.startsWith("module/"))).toEqual([]);
    for (const trigger of ["uil-preview-hover-card-trigger", "uil-preview-conv-menu-trigger", "uil-preview-usage-popover-trigger"]) expect(byId(trigger), trigger).not.toBeNull();
    expect(await openScenes()).toHaveLength(15);
  });

  it("leaves them out of the filters and counts too", async () => {
    await mount();
    const counts = () => ({ hud: hiddenCount(), hidden: numberIn(filterText("hidden")), modified: numberIn(filterText("modified")), all: numberIn(filterText("all")) });
    const off = counts();
    await click(advancedSwitch());
    const on = counts();
    vi.mocked(client.usePublicUIPlacements).mockReturnValue(snapshot([]));
    await act(async () => root.render(<InterfaceLayoutPage />));
    // One common control was hidden and three advanced ones, in four regions.
    expect(counts()).toEqual({ ...on, hud: on.hud - 4, hidden: on.hidden - 4, modified: on.modified - 4 });
    await click(advancedSwitch());
    expect(counts()).toEqual({ ...off, hud: off.hud - 1, hidden: off.hidden - 1, modified: off.modified - 1 });
    expect(on.all - off.all).toBe(LEFT_OUT_REGIONS.length - 1); // the health module's region is away either way
    vi.mocked(client.usePublicUIPlacements).mockReturnValue(snapshot());
    await act(async () => root.render(<InterfaceLayoutPage />));
    await click(find('[data-feed-filter="modified"]'));
    expect([...document.querySelectorAll<HTMLElement>("[data-feed-slot]")].map((el) => el.dataset.feedSlot)).toEqual(["core/conversation.header"]);
  });

  it("draws background where a region was: it cannot be selected and does not turn the switch on", async () => {
    await mount();
    await goTo("agents");
    const agent = [...document.querySelectorAll<HTMLElement>('[data-testid="uil-preview-agents"] *')].find((el) => el.textContent === "Claude Code · feat/staged-new-agent")!;
    expect(agent.closest("[data-uil-slot]")).toBeNull();
    expect(byId("uil-agents-row-context-menu")).toBeNull();
    await click(agent);
    await goTo("files");
    const page = [...byId("uil-real-file-sidepanel")!.querySelectorAll("h4")][0]!;
    expect(page.closest("[data-uil-slot]")).toBeNull();
    await click(page);
    expect(isOn()).toBe(false);
    expect(byId("uil-region-popover")).toBeNull();
  });

  it("keeps a plain reply that cannot be selected", async () => {
    await mount();
    const reply = byId("uil-preview-plain-reply")!;
    expect(reply.textContent).not.toBe("");
    expect(reply.closest("[data-uil-slot], [data-ui-placement]")).toBeNull();
    const active = () => [...document.querySelectorAll<HTMLElement>("[data-zone-active]")].map((el) => el.dataset.uilSlot);
    const before = active();
    await click(reply);
    expect(active()).toEqual(before);
    expect(byId("uil-region-popover")).toBeNull();
    expect(canvas("core/message.copy")).not.toBeNull();
    await click(advancedSwitch());
    expect(byId("uil-preview-plain-reply")).toBeNull();
  });

  it("does not mention row details hidden on this browser while they are left out", async () => {
    // Hiding on one browser only applies while the layout is read-only.
    vi.mocked(client.usePublicUIPlacementsReadOnly).mockReturnValue("unsupported");
    setSidebarRowDisplayOption("timestamp", false);
    await mount();
    expect(byId("uil-preview-local-row-mask")).toBeNull();
    await click(advancedSwitch());
    expect(byId("uil-preview-local-row-mask")).not.toBeNull();
  });
});

describe("reaching an advanced control", () => {
  it("search finds it, says it is advanced, turns the switch on and selects it", async () => {
    await mount();
    // Browsing without a query follows the switch.
    await act(async () => byId("uil-search-input")!.focus());
    await flush();
    await click(byId("uil-search-filter-hidden"));
    expect(find(`[data-search-result="${TIMESTAMP}"]`)).toBeNull();
    const browsed = numberIn(byId("uil-search-filter-hidden")!.textContent!);

    await search("timestamp");
    const hit = find(`[data-search-result="${TIMESTAMP}"]`);
    expect(hit?.querySelector("[data-search-advanced]")?.textContent).toBe("Advanced");
    await click(hit);
    await frames();
    expect(isOn()).toBe(true);
    expect(localStorage.getItem(KEY)).toBe("1");
    expect(find(`[data-feed-slot="${SIDEBAR}"]`)!.dataset.selectedItem).toBe(TIMESTAMP);
    expect(canvas(TIMESTAMP)!.dataset.uiFocused).toBe("true");
    expect(byId("uil-quick-popover")).not.toBeNull();

    await act(async () => byId("uil-search-input")!.focus());
    await flush();
    expect(numberIn(byId("uil-search-filter-hidden")!.textContent!)).toBeGreaterThanOrEqual(browsed + 3);
  });

  it("locating the all-advanced region turns the switch on too", async () => {
    await mount();
    await search("assistant task tray");
    const region = [...document.querySelectorAll<HTMLElement>('[data-search-kind="region"]')].find((el) => el.dataset.searchResult === TRAY);
    expect(region?.querySelector("[data-search-advanced]")).not.toBeNull();
    await click(region!);
    await frames();
    expect(isOn()).toBe(true);
    expect(find(`[data-uil-slot="${TRAY}"]`)!.dataset.zoneActive).toBe("true");
  });
});

describe("reaching a scene or region that is left out", () => {
  it("search opens the scene, turns the switch on, and turning it off returns to the chat", async () => {
    await mount();
    await search("rename card");
    const hit = find('[data-search-result="core/agents.board-rename"]');
    expect(hit?.querySelector("[data-search-advanced]")).not.toBeNull();
    await click(hit);
    await frames();
    expect(isOn()).toBe(true);
    expect(sceneNow()).toBe("workspace_board");
    await click(advancedSwitch());
    expect(isOn()).toBe(false);
    expect(sceneNow()).toBe("chat");
    expect(activeCards()).toEqual(["core/conversation.header"]);
    expect(document.activeElement).toBe(advancedSwitch());
  });

  it("returns to the chat even when something common was selected", async () => {
    localStorage.setItem(KEY, "1");
    await mount();
    await click(canvas("core/message.copy"));
    await goTo("web_preview");
    await click(advancedSwitch());
    expect(sceneNow()).toBe("chat");
    expect(isOn()).toBe(false);
  });

  it("a region that only has a style is advanced too, and the scene stays", async () => {
    await mount();
    await search("file preview");
    const hit = [...document.querySelectorAll<HTMLElement>('[data-search-kind="region"]')].find((el) => el.dataset.searchResult === "core/files.preview");
    expect(hit?.querySelector("[data-search-advanced]")).not.toBeNull();
    await click(hit!);
    await frames();
    expect(isOn()).toBe(true);
    expect(sceneNow()).toBe("files");
    await click(advancedSwitch());
    expect(sceneNow()).toBe("files");
    expect(activeCards()).toEqual(["core/files.browser-toolbar"]);
  });
});

describe("turning it off", () => {
  it("clears a selected advanced control and its popover, and keeps the focus on the switch", async () => {
    localStorage.setItem(KEY, "1");
    await mount();
    await click(canvas("core/message.turn-sources"));
    expect(byId("uil-quick-popover")).not.toBeNull();
    await click(advancedSwitch());
    expect(byId("uil-quick-popover")).toBeNull();
    expect(find("[data-selected-item]")).toBeNull();
    expect(find("[data-ui-focused]")).toBeNull();
    expect(isOn()).toBe(false);
    expect(document.activeElement).toBe(advancedSwitch());
  });

  it("leaves the task tray for a region that is still there", async () => {
    localStorage.setItem(KEY, "1");
    await mount();
    await click(canvas("core/conversation.task-tray-finished"));
    await click(advancedSwitch());
    expect(isOn()).toBe(false);
    expect(activeCards()).toEqual(["core/conversation.header"]);
  });

  it("keeps the selection of any other control", async () => {
    localStorage.setItem(KEY, "1");
    await mount();
    await click(canvas("core/message.copy"));
    await click(advancedSwitch());
    expect(find('[data-feed-slot="core/message.footer"]')!.dataset.selectedItem).toBe("core/message.copy");
  });
});

describe("plans and writes", () => {
  let controller: WorkbenchController;
  function Harness() { controller = useWorkbenchController(); return null; }
  const harness = async () => { root = createRoot(host); await act(async () => root.render(<Harness />)); };
  const lastOps = () => (patch.mock.calls.at(-1) as [{ operations: unknown[] }])[0].operations;
  const opsOf = async (run: () => void) => { patch.mockClear(); await act(async () => run()); await flush(2); expect(patch).toHaveBeenCalledTimes(1); return lastOps(); };

  /** What the server would answer: it plans the complete layout and knows nothing of the switch. */
  const serverPlan = (source: UIPlacementPlan["source"]): UIPlacementPlan => ({
    owner: snapshot().layout.owner, revision: uIPlacementRevision("r1"), scope: REGULAR, source, plan_digest: "p1",
    changes: [["core/conversation.header", TASKS], [CHROME, "core/conversation.goal-bar"], [TRAY, "core/conversation.task-tray-needs"]].map(([region, id]) => ({
      key: `${region}:${id}:visibility`, region_id: uIPlacementRegionID(region!), id: uIPlacementID(id!), leaf: "visibility", write_scope: REGULAR,
      target: { visibility: "pinned" }, state: "update",
    })),
  });

  async function everything(on: boolean) {
    localStorage.setItem(KEY, on ? "1" : "0");
    const state = snapshot();
    state.recommendation.presets = [{ id: COMPACT_FOCUS_PRESET_ID, overrides: [] }];
    vi.mocked(client.usePublicUIPlacements).mockReturnValue(state);
    vi.spyOn(plans, "usePublicUIPlacementsCapabilities").mockReturnValue({ ...client.publicPlacementsCapabilities(), planV1: true });
    vi.spyOn(plans, "fetchPublicUIPlacementPlan").mockImplementation(async ({ source }) => serverPlan(source));
    await harness();
    expect(controller.navigation.advancedOptions).toBe(on);
    await act(async () => controller.navigation.setPendingCopyTarget(uIPlacementScope("web:compact")));
    const shown = (id: string) => controller.layout.shownRegionsById.get(id)!;
    await act(async () => controller.preset.expand());
    await flush(2);
    const out = {
      overall: controller.overallAdoption.serverPlan,
      summary: controller.overallAdoption.serverSummary,
      preset: controller.preset.serverPlan,
      restore: controller.restore.resetPlan,
      copy: controller.copyDiff.plan,
      canReset: [PROCESS, SIDEBAR, CHROME].map((id) => controller.status.canResetRegion(shown(id))),
      resetSidebar: await opsOf(() => controller.edits.handleResetRegion(shown(SIDEBAR))),
      resetProcess: await opsOf(() => controller.edits.handleResetRegion(shown(PROCESS))),
    };
    act(() => root.unmount());
    return out;
  }

  it("are the same with the switch off and on", async () => {
    const off = await everything(false);
    const on = await everything(true);
    expect(off).toEqual(on);
    // And they do cover the advanced controls.
    expect(off.summary?.totalChanges).toBe(3);
    for (const part of [off.overall, off.preset, off.restore, off.copy]) expect(JSON.stringify(part)).toContain("core/conversation.task-tray-");
    expect(JSON.stringify(off.overall)).toContain("core/conversation.goal-bar");
    expect(JSON.stringify(off.resetSidebar)).toContain(TIMESTAMP);
    expect(off.canReset).toEqual([true, true, false]);
    root = createRoot(host);
  });

  it("moving a control one step passes over the controls that are left out", async () => {
    await harness();
    const recent = "core/navigation.conversation-recent-section";
    const direction = "core/navigation.conversation-create-direction";
    const shown = controller.layout.shownRegionsById.get(SIDEBAR)!;
    const ops = await opsOf(() => controller.edits.handleReorder(shown, direction, -1));
    // Eight advanced controls lie between the two: one step still puts it before the control above it on screen.
    expect(ops).toEqual([expect.objectContaining({ op: "move_before", target: expect.objectContaining({ id: direction }), before_id: recent })]);
  });

  it("stepping a composer control passes over them too", async () => {
    await harness();
    const region = "core/composer.actions", mode = "core/composer.permission-mode";
    const above = (ids: readonly string[]) => ids[ids.indexOf(mode) - 1]!;
    const listed = (map: ReadonlyMap<string, { items: { item: { id: string } }[] }>) => map.get(region)!.items.map((entry) => entry.item.id);
    const neighbour = above(listed(controller.layout.shownRegionsById));
    // The control right above it in the complete region is one that is left out.
    expect(ADVANCED_IDS).toContain(above(listed(controller.layout.regionsById)));
    const operations = await opsOf(() => controller.edits.handleComposerStepOrder(mode, -1)) as { op: string; target: { id: string }; before_id: string }[];
    // Replay the moves on the complete order: the shown controls end up with these two swapped and nothing else moved.
    const order = controller.layout.regionsById.get(region)!.items.map((entry) => entry.item.id as string).filter((id) => !id.startsWith("protected/"));
    const shown = () => order.filter((id) => COMMON_IDS.has(id));
    const expected = shown();
    expected.splice(expected.indexOf(neighbour), 2, mode, neighbour);
    for (const { op, target, before_id } of operations) {
      expect(op).toBe("move_before");
      order.splice(order.indexOf(target.id), 1);
      order.splice(order.indexOf(before_id), 0, target.id);
    }
    expect(shown()).toEqual(expected);
  });

  it("moving a control that is not adopted keeps what it shows now, the same with the switch off and on", async () => {
    const share = "core/conversation.share";
    const header = uIPlacementRegionID("core/conversation.header");
    // Recommended on the toolbar, but shown in More today.
    const state = snapshot([]);
    for (const bucket of state.layout.baseline) if (bucket.region_id === header) bucket.entries = bucket.entries!.filter(({ id }) => id !== share);
    vi.mocked(client.usePublicUIPlacements).mockReturnValue(state);
    const move = async (on: boolean) => {
      localStorage.setItem(KEY, on ? "1" : "0");
      await harness();
      const region = controller.layout.shownRegionsById.get(header)!;
      const visibility = region.items.find((entry) => entry.item.id === share)!.visibility;
      const operations = await opsOf(() => controller.edits.handleMoveItem(region, share, TASKS, "before"));
      act(() => root.unmount());
      return { visibility, operations };
    };
    const off = await move(false);
    expect(off).toEqual(await move(true));
    expect(off.visibility).not.toBe("pinned");
    expect(off.operations).toContainEqual({ op: "set_visibility", target: { region_id: header, id: share }, visibility: off.visibility });
    root = createRoot(host);
  });
});
