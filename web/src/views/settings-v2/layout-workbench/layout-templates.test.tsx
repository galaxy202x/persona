// @vitest-environment jsdom
// The two built-in arrangements and the person's own (#44011): switching asks nothing and shows at once, a first edit on
// a template is undone as a whole, and a hub without templates shows no choice. The hub decides and stores all of it.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n, t } from "../../../i18n";
import { setPairedToken } from "../../../lib/api";
import { UI_PLACEMENTS_FEATURE } from "../../../lib/early-contract";
import { loadPages } from "../../../lib/lazy-page";
import { connect, reset as resetStore } from "../../../lib/store";
import { publicPlacementsSnapshot, type PublicPlacements, type WebPlacementPatch } from "../../../lib/ui-placements-client";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementPatch, type UIPlacementResolvedBucket, type UIPlacementTemplate, type UIPlacementVisibility,
} from "../../../lib/ui-placements-wire";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const OWNER = { kind: "hub_public" as const, hub_scope: "hub-test", manager_id: uIPlacementManagerID("m-owner") };
const HEADER = uIPlacementRegionID("core/conversation.header");
const REGULAR = uIPlacementScope("web:regular");
const TASKS = "core/conversation.tasks", FILES = "core/conversation.files";

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = 1;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  constructor() { FakeSocket.last = this; }
  send() {}
  close() { this.readyState = 3; }
  push(message: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(message) }); }
}

type Values = Record<string, UIPlacementVisibility>;
const SHOWN: Record<"standard" | "compact", Values> = {
  standard: { [TASKS]: "pinned", [FILES]: "pinned" },
  compact: { [TASKS]: "pinned", [FILES]: "more" },
};

function fakeHub({ templates = true, recovery = true } = {}) {
  let revision = 1;
  let state: { mode: UIPlacementTemplate; custom?: Values; previous?: Values } = { mode: "standard" };
  let before: typeof state | undefined;
  let templatesDown = false;
  const patches: WebPlacementPatch[] = [];
  const failures: number[] = [];
  const gates: Promise<void>[] = [];
  const values = () => state.mode === "custom" ? state.custom! : SHOWN[state.mode];
  const bucket = (from: Values): UIPlacementResolvedBucket => ({
    scope: REGULAR, region_id: HEADER, count_rule: "overflow",
    entries: Object.entries(from).map(([id, visibility]) => ({ id: uIPlacementID(id), visibility, source: "override" as const })),
  });
  const view = (): PublicPlacements => {
    const entries = Object.entries(values()).map(([id, visibility]) => ({ id: uIPlacementID(id), visibility, binding: { hosts: ["web" as const] } }));
    return {
      layout: { owner: OWNER, revision: uIPlacementRevision(`r${revision}`), baseline: [{ scope: uIPlacementScope("global"), region_id: HEADER, entries }], overrides: [] },
      recommendation: { digest: "d1", baseline: [] },
      effective: [{ scope: REGULAR, region_id: HEADER, entries }],
      resolved: [bucket(values())],
      ...(before ? { protected_undo: { revision: uIPlacementRevision(`r${revision}`), scopes: [REGULAR] } } : {}),
      ...(templates ? { web_template: { mode: state.mode, has_custom: Boolean(state.custom), ...(recovery && state.previous ? { has_previous_custom: true } : {}) } } : {}),
    };
  };
  function write(patch: WebPlacementPatch) {
    if (patch.revision !== `r${revision}`) return Response.json({ code: "revision_conflict", reread: true }, { status: 409 });
    const [first] = patch.operations;
    if (first?.op === "switch_template") {
      state = { ...state, mode: first.template };
      before = undefined;
    } else if (first?.op === "swap_custom") {
      state = { mode: "custom", custom: state.previous, previous: state.custom };
      before = undefined;
    } else if (first?.op === "undo_grouped_adoption") {
      state = before!;
      before = undefined;
    } else {
      const custom = { ...values() };
      for (const op of patch.operations) if (op.op === "set_visibility") custom[op.target.id!] = op.visibility;
      before = state.mode === "custom" ? undefined : state;
      state = { mode: "custom", custom, previous: before ? before.custom : state.previous };
    }
    revision++;
    const { layout, protected_undo } = view();
    return Response.json({ layout, protected_undo });
  }
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), location.origin);
    if (url.pathname !== "/api/v1/navigation/placements") return Response.json({});
    if (url.searchParams.get("templates") === "layouts") {
      if (templatesDown) return Response.json({ error: "offline" }, { status: 503 });
      return Response.json({ ...view(), web_template: { ...view().web_template, standard: [bucket(SHOWN.standard)], compact: [bucket(SHOWN.compact)] } });
    }
    if (init?.method !== "PATCH") return Response.json(view());
    const patch = JSON.parse(String(init.body)) as WebPlacementPatch;
    patches.push(patch);
    await gates.shift();
    const status = failures.shift();
    return status ? Response.json({ error: "failed" }, { status }) : write(patch);
  }));
  return {
    patches, get state() { return state; }, set state(next) { state = next; },
    hold() {
      let open!: () => void;
      gates.push(new Promise((resolve) => { open = resolve; }));
      return async () => { open(); await flush(); };
    },
    failNext: (status: number) => { failures.push(status); },
    set templatesDown(down: boolean) { templatesDown = down; },
    changed: async () => { await act(async () => FakeSocket.last.push({ type: "ui_placements_changed", owner: OWNER })); await flush(); },
  };
}

const flush = async (times = 14) => { for (let i = 0; i < times; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); }); };
const find = (selector: string) => document.querySelector<HTMLElement>(selector);
const byId = (id: string) => find(`[data-testid="${id}"]`);
const click = async (element: Element | null) => { expect(element).not.toBeNull(); await act(async () => (element as HTMLElement).click()); await flush(); };
const choices = () => [...document.querySelectorAll<HTMLElement>("[data-template-btn]")].map((el) => el.dataset.templateBtn);
const mode = () => find('[data-template-btn][aria-pressed="true"]')?.dataset.templateBtn;
const choose = (template: string) => click(find(`[data-template-btn="${template}"]`));
const pick = (id: string, visibility: string) => find(`[data-feed-slot="${HEADER}"] [data-vis-btn="${id}:${visibility}"], [data-feed-slot="${HEADER}"] [data-entry-vis-btn="${id}:${visibility}"]`);
const shown = (id: string) => ["pinned", "more", "hidden"].find((value) => pick(id, value)?.getAttribute("aria-pressed") === "true");

let host: HTMLDivElement;
let root: Root;

async function openPage(features: string[] = ["ui_placements_templates_v1"]) {
  setPairedToken("test-token");
  connect();
  FakeSocket.last.onopen!();
  FakeSocket.last.push({
    type: "hello", ui_placements_owner: OWNER,
    features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_resolved_v1", ...features],
  });
  await vi.waitFor(() => expect(publicPlacementsSnapshot()).toBeDefined());
  await act(async () => root.render(<InterfaceLayoutPage />));
  await flush();
}

beforeAll(async () => { await loadPages(); }, 60_000);

beforeEach(async () => {
  localStorage.clear();
  resetStore();
  await initI18n("en");
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("IntersectionObserver", class { observe() {} unobserve() {} disconnect() {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetStore();
  localStorage.clear();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("the layout choice", () => {
  it("switches at once, asks nothing, and offers Custom only when there is one", async () => {
    const hub = fakeHub();
    await openPage();
    expect(choices()).toEqual(["standard", "compact"]);
    expect(mode()).toBe("standard");

    const answer = hub.hold();
    await choose("compact");
    // The choice shows before the hub answers; the layout itself changes in one go with the answer.
    expect(mode()).toBe("compact");
    expect(find('[role="dialog"], [role="alertdialog"]')).toBeNull();
    expect(shown(FILES)).toBe("pinned");
    await answer();
    expect(hub.patches.map((patch) => patch.operations)).toEqual([[{ op: "switch_template", revision: "r1", template: "compact" }]]);
    expect(mode()).toBe("compact");
    expect(shown(FILES)).toBe("more");
    expect(choices()).toEqual(["standard", "compact"]);
    expect(byId("uil-undo-toast")).toBeNull();
  });

  it("goes back when the hub refuses, and says so", async () => {
    const hub = fakeHub();
    await openPage();
    hub.failNext(500);
    await choose("compact");
    expect(mode()).toBe("standard");
    expect(hub.state.mode).toBe("standard");
    expect(byId("uil-conflict-banner")).not.toBeNull();
  });

  it("makes a first edit the person's own arrangement, and undo brings back the template and the one kept before", async () => {
    const hub = fakeHub();
    hub.state = { mode: "compact", custom: { [TASKS]: "hidden", [FILES]: "hidden" } };
    await openPage();
    expect(choices()).toEqual(["standard", "compact", "custom"]);
    // The cards in the list are only drawn again when something in them changed, so read them after every step.
    expect([shown(TASKS), shown(FILES)]).toEqual(["pinned", "more"]);
    await click(pick(TASKS, "more"));
    expect(mode()).toBe("custom");
    expect([shown(TASKS), shown(FILES)]).toEqual(["more", "more"]);
    expect(hub.state.custom).toEqual({ [TASKS]: "more", [FILES]: "more" });

    await click(byId("uil-undo-action"));
    expect(hub.patches.at(-1)!.operations).toEqual([{ op: "undo_grouped_adoption", revision: "r2" }]);
    expect(mode()).toBe("compact");
    expect([shown(TASKS), shown(FILES)]).toEqual(["pinned", "more"]);
    expect(hub.state.custom).toEqual({ [TASKS]: "hidden", [FILES]: "hidden" });
    await click(byId("uil-tools-trigger"));
    expect(byId("uil-swap-custom")).toBeNull();
    await click(byId("uil-tools-trigger"));
    await choose("standard");
    expect([shown(TASKS), shown(FILES)]).toEqual(["pinned", "pinned"]);
    await choose("compact");
    expect([shown(TASKS), shown(FILES)]).toEqual(["pinned", "more"]);
    await choose("custom");
    expect([shown(TASKS), shown(FILES)]).toEqual(["hidden", "hidden"]);
  });

  it.each(["standard", "compact"])("keeps one Custom and swaps both ways after repeated edits on %s", async (template) => {
    const hub = fakeHub();
    hub.state = { mode: "custom", custom: { [TASKS]: "hidden", [FILES]: "hidden" } };
    await openPage();
    await choose(template);
    await click(byId("uil-tools-trigger"));
    expect(byId("uil-swap-custom")).toBeNull();
    await click(byId("uil-tools-trigger"));
    const saved = "Your previous custom layout was saved.";
    await click(pick(TASKS, "more"));
    expect(byId("uil-undo-toast")?.textContent).toContain(saved);
    expect(byId("uil-undo-action")).not.toBeNull();
    expect(find('[role="dialog"], [role="alertdialog"]')).toBeNull();
    await click(pick(FILES, "hidden"));
    expect(byId("uil-undo-toast")?.textContent).not.toContain(saved);
    expect([shown(TASKS), shown(FILES)]).toEqual(["more", "hidden"]);
    for (const [revision, tasks] of [["r4", "hidden"], ["r5", "more"]]) {
      await click(byId("uil-tools-trigger"));
      expect(byId("uil-swap-custom")?.textContent).toContain("Restore prior custom layout");
      await click(byId("uil-swap-custom"));
      expect(hub.patches.at(-1)).toEqual({ owner: OWNER, revision, operations: [{ op: "swap_custom", revision }] });
      expect(choices()).toEqual(["standard", "compact", "custom"]);
      expect(mode()).toBe("custom");
      expect([shown(TASKS), shown(FILES)]).toEqual([tasks, "hidden"]);
      expect(find('[role="dialog"], [role="alertdialog"]')).toBeNull();
      expect(byId("uil-undo-toast")).toBeNull();
    }
  });

  it.each([false, true])("does not promise recovery without a saved copy (hub supports recovery: %s)", async (recovery) => {
    const hub = fakeHub({ recovery });
    if (!recovery) hub.state = { mode: "compact", custom: { [TASKS]: "hidden" } };
    await openPage();
    await click(pick(TASKS, "more"));
    expect(byId("uil-undo-toast")?.textContent).not.toContain("Your previous custom layout was saved.");
    await click(byId("uil-tools-trigger"));
    expect(byId("uil-swap-custom")).toBeNull();
  });

  it("rereads a conflicting swap without replaying it and lets the user try again", async () => {
    const hub = fakeHub();
    hub.state = { mode: "standard", custom: { [TASKS]: "more" }, previous: { [TASKS]: "hidden" } };
    await openPage();
    await click(byId("uil-tools-trigger"));
    hub.failNext(409);
    await click(byId("uil-swap-custom"));
    expect(hub.patches).toHaveLength(1);
    expect(mode()).toBe("standard");
    expect(byId("uil-conflict-banner")).not.toBeNull();
    await click(byId("uil-tools-trigger"));
    await click(byId("uil-swap-custom"));
    expect(mode()).toBe("custom");
    expect(shown(TASKS)).toBe("hidden");
  });

  it("sends a switch made right after an edit on the revision that edit was saved as", async () => {
    const hub = fakeHub();
    await openPage();
    const answer = hub.hold();
    await click(pick(TASKS, "more"));
    await choose("compact");
    await answer();
    expect(hub.patches[1]).toMatchObject({ revision: "r2", operations: [{ op: "switch_template", revision: "r2", template: "compact" }] });
    expect(mode()).toBe("compact");
    expect(choices()).toContain("custom");
  });

  it("is not there on a hub without templates, nor while a native app's layout is edited", async () => {
    fakeHub({ templates: false });
    await openPage([]);
    expect(byId("uil-template-switch")).toBeNull();
    await click(byId("uil-tools-trigger"));
    expect(byId("uil-template-diff-trigger")).toBeNull();
    act(() => root.unmount());

    resetStore();
    fakeHub();
    root = createRoot(host);
    await openPage();
    expect(byId("uil-template-switch")).not.toBeNull();
    await click(byId("uil-scope-trigger"));
    await click(find('[data-scope-value="ios:compact"]'));
    expect(byId("uil-template-switch")).toBeNull();
  });
});

describe("how Standard and Compact differ", () => {
  it("lists only what differs, from the hub, and can be tried again", async () => {
    const hub = fakeHub();
    await openPage();
    hub.templatesDown = true;
    await click(byId("uil-tools-trigger"));
    // The entries this replaces are gone.
    for (const gone of ["uil-preset-trigger", "uil-restore-all-trigger"]) expect(byId(gone)).toBeNull();
    await click(byId("uil-template-diff-trigger"));
    const dialog = () => byId("uil-template-diff")!;
    // Outside the page, whose transform would put a fixed dialog off screen.
    expect(host.contains(dialog())).toBe(false);
    expect(dialog().textContent).toContain(t("settings-ui-layout.template_diff_failed"));
    hub.templatesDown = false;
    await click([...dialog().querySelectorAll("button")].find((el) => el.textContent === t("settings-ui-layout.plan_retry_btn"))!);
    const rows = [...dialog().querySelectorAll<HTMLElement>("[data-template-diff-row]")];
    expect(rows.map((row) => row.dataset.templateDiffRow)).toEqual([FILES]);
    const [, standard, compact] = [...rows[0]!.querySelectorAll("td")].map((cell) => cell.textContent);
    expect(standard).not.toBe(compact);
    expect(hub.patches).toEqual([]);
  });

  it("keeps the newer template selection when an earlier in-flight switch PATCH finishes first", async () => {
    const hub = fakeHub();
    hub.state = { mode: "standard", custom: { [TASKS]: "hidden", [FILES]: "more" } };
    await openPage();
    expect(choices()).toEqual(["standard", "compact", "custom"]);
    expect(mode()).toBe("standard");

    const releaseFirst = hub.hold();
    const releaseSecond = hub.hold();

    await choose("compact");
    expect(mode()).toBe("compact");

    await choose("custom");
    expect(mode()).toBe("custom");

    // First PATCH ("compact") settles while second PATCH ("custom") is still in flight:
    // the active button must stay on "custom" instead of snapping back to "compact".
    await releaseFirst();
    expect(mode()).toBe("custom");

    await releaseSecond();
    expect(mode()).toBe("custom");
    expect(hub.state.mode).toBe("custom");
  });
});

describe("390px phone single-control edit stability (#45099)", () => {
  it("keeps Sidebar Header rows, Hidden count (+1 only), and compact preview stable when hiding Split overview at 390px", async () => {
    const originalWidth = window.innerWidth;
    Object.defineProperty(window, "innerWidth", { configurable: true, writable: true, value: 390 });
    try {
      const SIDEBAR_HEADER = uIPlacementRegionID("core/navigation.sidebar-header");
      const COMPACT = uIPlacementScope("web:compact");
      const OPEN_SPLIT = "core/navigation.open-split";
      const SEARCH = "core/navigation.search-chats";
      const THEME = "core/navigation.theme";
      const FULLSCREEN = "core/navigation.fullscreen";
      let rev = 1;
      let openSplitVis: UIPlacementVisibility = "pinned";
      let tplMode: UIPlacementTemplate = "standard";

      const makeEntries = (scope: "web:regular" | "web:compact") => [
        { id: uIPlacementID(SEARCH), visibility: "pinned" as const, binding: { hosts: ["web" as const] } },
        { id: uIPlacementID(OPEN_SPLIT), visibility: scope === "web:compact" ? openSplitVis : ("pinned" as const), binding: { hosts: ["web" as const] } },
        { id: uIPlacementID(THEME), visibility: "more" as const, binding: { hosts: ["web" as const] } },
        { id: uIPlacementID(FULLSCREEN), visibility: "hidden" as const, binding: { hosts: ["web" as const] } },
      ];
      const view = (): PublicPlacements => {
        const reg = { scope: REGULAR, region_id: SIDEBAR_HEADER, entries: makeEntries("web:regular") };
        const cmp = { scope: COMPACT, region_id: SIDEBAR_HEADER, entries: makeEntries("web:compact") };
        return {
          layout: {
            owner: OWNER,
            revision: uIPlacementRevision(`r${rev}`),
            baseline: [reg, cmp],
            overrides: openSplitVis !== "pinned"
              ? [{ scope: COMPACT, region_id: SIDEBAR_HEADER, entries: [{ id: uIPlacementID(OPEN_SPLIT), visibility: openSplitVis }] }]
              : [],
          },
          recommendation: { digest: "d-phone", baseline: [reg, cmp] },
          effective: [reg, cmp],
          resolved: [
            {
              scope: REGULAR, region_id: SIDEBAR_HEADER, count_rule: "overflow",
              entries: makeEntries("web:regular").map(({ id, visibility }) => ({ id, visibility, source: "released" as const })),
            },
            {
              scope: COMPACT, region_id: SIDEBAR_HEADER, count_rule: "overflow",
              entries: makeEntries("web:compact").map(({ id, visibility }) => ({
                id, visibility, source: id === OPEN_SPLIT && openSplitVis !== "pinned" ? ("override" as const) : ("released" as const),
              })),
            },
          ],
          web_template: { mode: tplMode, has_custom: tplMode === "custom" },
        };
      };

      let releasePatch!: () => void;
      const patchGate = new Promise<void>((resolve) => { releasePatch = resolve; });
      vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(String(input), location.origin);
        if (url.pathname !== "/api/v1/navigation/placements") return Response.json({});
        if (init?.method !== "PATCH") return Response.json(view());
        const body = JSON.parse(String(init.body)) as UIPlacementPatch;
        await patchGate;
        for (const op of body.operations) {
          if (op.op === "set_visibility" && op.target.id === OPEN_SPLIT) {
            openSplitVis = op.visibility;
            tplMode = "custom";
          }
        }
        rev++;
        const snap = view();
        return Response.json({ layout: snap.layout, protected_undo: { revision: snap.layout.revision, scopes: [COMPACT] } });
      }));

      await openPage();
      const card = () => find(`[data-feed-slot="${SIDEBAR_HEADER}"]`)!;
      const rowIds = () => [...card().querySelectorAll<HTMLElement>("[data-deck-row]")].map((el) => el.dataset.deckRow);
      const hiddenCount = () => {
        const text = find('[data-feed-filter="hidden"]')?.textContent ?? "";
        const m = /(\d+)/.exec(text);
        return m ? Number(m[1]) : -1;
      };

      expect(byId("uil-scope-trigger")?.dataset.activeScope).toBe("web:compact");
      expect(byId("uil-scope-strip")).toBeNull();
      const rowsBefore = rowIds();
      expect(rowsBefore).not.toContain("protected/sidebar.collapse");
      const hiddenBefore = hiddenCount();
      expect(hiddenBefore).toBeGreaterThanOrEqual(0);

      // Click Hide on Split overview; verify both immediate optimistic render and post-save render.
      const hideBtn = card().querySelector<HTMLButtonElement>(`[data-vis-btn="${OPEN_SPLIT}:hidden"]`)!;
      expect(hideBtn).not.toBeNull();
      await act(async () => { hideBtn.click(); });
      await flush(3);

      // Optimistic state: no desktop-only Collapse sidebar, Hidden count +1 only, no scope-mismatch strip.
      expect(rowIds()).toEqual(rowsBefore);
      expect(hiddenCount()).toBe(hiddenBefore + 1);
      expect(byId("uil-scope-strip")).toBeNull();
      expect(byId("uil-scope-trigger")?.dataset.activeScope).toBe("web:compact");
      expect(card().querySelector(`[data-vis-btn="${OPEN_SPLIT}:hidden"]`)?.getAttribute("aria-pressed")).toBe("true");

      // After PATCH completes and GET refreshes: still stable.
      releasePatch();
      await flush();
      expect(rowIds()).toEqual(rowsBefore);
      expect(hiddenCount()).toBe(hiddenBefore + 1);
      expect(byId("uil-scope-strip")).toBeNull();
      expect(card().querySelector(`[data-vis-btn="${OPEN_SPLIT}:hidden"]`)?.getAttribute("aria-pressed")).toBe("true");
    } finally {
      Object.defineProperty(window, "innerWidth", { configurable: true, writable: true, value: originalWidth });
    }
  });
});
