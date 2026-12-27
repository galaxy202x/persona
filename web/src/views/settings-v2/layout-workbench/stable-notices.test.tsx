// @vitest-environment jsdom
// Notices never move the canvas, single edits undo exactly, and edits save in order (#42754). The fake hub below keeps
// the placement routes' contract: a revision per write, an adoption bound to it, and one protected undo of the last adoption.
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
import { publicPlacementsSnapshot, type PublicPlacements } from "../../../lib/ui-placements-client";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementPresetID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementEntry, type UIPlacementPatch, type UIPlacementPlan, type UIPlacementProtectedUndo,
} from "../../../lib/ui-placements-wire";
import { applyOptimisticPlacementEdits } from "../interface-layout-model";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const OWNER = { kind: "hub_public" as const, hub_scope: "hub-test", manager_id: uIPlacementManagerID("m-owner") };
const HEADER = uIPlacementRegionID("core/conversation.header");
const REGULAR = uIPlacementScope("web:regular");
const TASKS = "core/conversation.tasks";
const FILES = "core/conversation.files";
const SHARE = "core/conversation.share";
const FIND = "core/conversation.find";

const entry = (id: string, visibility: "pinned" | "more"): UIPlacementEntry => ({ id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } });
/** Tasks and Files are adopted; Share and Find are only recommended. */
function initial(): PublicPlacements {
  const bucket = (entries: UIPlacementEntry[]) => ({ region_id: HEADER, scope: uIPlacementScope("global"), entries });
  const adopted = [entry(TASKS, "pinned"), entry(FILES, "pinned")];
  return {
    layout: { owner: OWNER, revision: uIPlacementRevision("r1"), baseline: [bucket(adopted)], overrides: [] },
    recommendation: { digest: "d1", baseline: [bucket([...adopted, entry(SHARE, "more"), entry(FIND, "more")])] },
  };
}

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

function fakeHub(state = initial()) {
  let revision = 1;
  let previous: PublicPlacements | undefined;
  let offline = false;
  const patches: UIPlacementPatch[] = [];
  const failures: number[] = [];
  const gates: Promise<void>[] = [];
  const next = () => uIPlacementRevision(`r${++revision}`);
  const conflict = () => Response.json({ code: "revision_conflict", reread: true }, { status: 409 });

  function serverPlan(): UIPlacementPlan {
    const adoptedIds = new Set(state.layout.baseline.flatMap((b) => (b.entries ?? []).map((e) => e.id as string)));
    const recEntries = state.recommendation.baseline.flatMap((b) => b.entries ?? []);
    const changes = recEntries
      .filter((item) => !adoptedIds.has(item.id as string))
      .map((item) => ({
        key: `${HEADER}:${item.id}:binding`,
        region_id: HEADER,
        id: item.id,
        leaf: "binding" as const,
        write_scope: REGULAR,
        target: { visibility: item.visibility },
        state: "new" as const,
      }));
    return {
      owner: OWNER,
      revision: state.layout.revision,
      scope: REGULAR,
      source: { kind: "recommendation" },
      plan_digest: `plan-${state.layout.revision}-${changes.length}`,
      changes,
    };
  }

  function write(patch: UIPlacementPatch) {
    const [first] = patch.operations;
    if (patch.revision !== state.layout.revision) return conflict();
    if (first?.op === "undo_grouped_adoption") {
      if (first.revision !== state.protected_undo?.revision || !previous) return conflict();
      state = { ...previous, layout: { ...previous.layout, revision: next() } };
      return Response.json({ layout: state.layout });
    }
    if (first?.op === "apply_plan") {
      if (first.revision !== state.layout.revision) return conflict();
      const plan = serverPlan();
      if (first.plan_digest !== plan.plan_digest) return Response.json({ code: "plan_conflict", reread: true }, { status: 409 });
      const { protected_undo: _voided, ...before } = state;
      previous = before;
      const selected = new Set(first.selected);
      const adoptedEntries = plan.changes
        .filter((change) => selected.has(change.key) && change.id && change.target.visibility)
        .map((change) => entry(change.id as string, change.target.visibility as "pinned" | "more"));
      const existing = state.layout.baseline[0]?.entries ?? [];
      const nextBaseline = [{ region_id: HEADER, scope: uIPlacementScope("global"), entries: [...existing, ...adoptedEntries] }];
      const layout = { ...state.layout, baseline: nextBaseline, revision: next() };
      const protected_undo: UIPlacementProtectedUndo = { revision: layout.revision, scopes: [REGULAR] };
      state = { ...before, layout, protected_undo };
      return Response.json({ layout, protected_undo });
    }
    const adoption = patch.operations.find((op) => op.op === "adopt_recommendation");
    if (adoption && adoption.revision !== state.layout.revision) return conflict();
    const { protected_undo: _voided, ...before } = state;
    previous = before;
    const after = applyOptimisticPlacementEdits(before, REGULAR, patch.operations);
    const layout = { ...after.layout, revision: next() };
    const protected_undo: UIPlacementProtectedUndo | undefined = adoption || patch.preset_id
      ? { revision: layout.revision, scopes: [REGULAR], ...(patch.preset_id ? { preset_id: patch.preset_id } : {}) }
      : undefined;
    state = { ...after, layout, ...(protected_undo ? { protected_undo } : {}) };
    return Response.json({ layout, protected_undo });
  }

  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const pathname = new URL(String(input), location.origin).pathname;
    if (pathname === "/api/v1/navigation/placements/plan") {
      if (offline) return Response.json({ error: "offline" }, { status: 503 });
      return Response.json(serverPlan());
    }
    if (pathname !== "/api/v1/navigation/placements") return Response.json({});
    if (offline) return Response.json({ error: "offline" }, { status: 503 });
    if (init?.method !== "PATCH") return Response.json(state);
    const patch = JSON.parse(String(init.body)) as UIPlacementPatch;
    patches.push(patch);
    const status = failures.shift();
    const answer = status ? Response.json({ error: "failed" }, { status }) : write(patch);
    await gates.shift();
    return answer;
  }));
  return {
    patches,
    get state() { return state; },
    /** The next write is committed at once, and answered only when the returned function is called. */
    holdAnswer() {
      let open!: () => void;
      gates.push(new Promise((resolve) => { open = resolve; }));
      return async () => { open(); await flush(); };
    },
    failNext: (status: number) => { failures.push(status); },
    changed: async () => { await act(async () => FakeSocket.last.push({ type: "ui_placements_changed", owner: OWNER })); await flush(); },
    /** Another device writes. */
    elsewhere: (operations: UIPlacementPatch["operations"]) => {
      write({ owner: OWNER, revision: state.layout.revision, operations });
    },
    goOffline: () => { offline = true; },
  };
}

const flush = async (times = 14) => { for (let i = 0; i < times; i++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); }); };
const find = (selector: string) => document.querySelector<HTMLElement>(selector);
const byId = (id: string) => find(`[data-testid="${id}"]`);
const pick = (id: string, mode: string) => find(`[data-feed-slot="${HEADER}"] [data-vis-btn="${id}:${mode}"], [data-feed-slot="${HEADER}"] [data-entry-vis-btn="${id}:${mode}"]`)!;
const click = async (element: Element | null) => { expect(element).not.toBeNull(); await act(async () => (element as HTMLElement).click()); await flush(); };
const shown = (id: string) => ["pinned", "more", "hidden"].find((mode) => pick(id, mode)?.getAttribute("aria-pressed") === "true");
const row = (id: string) => find(`[data-feed-slot="${HEADER}"] [data-deck-row="${id}"]`)!;

let host: HTMLDivElement;
let root: Root;

async function openPage() {
  setPairedToken("test-token");
  connect();
  FakeSocket.last.onopen!();
  FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE, "ui_placements_plan_v1"], ui_placements_owner: OWNER });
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

describe("a single edit", () => {
  it("shows only the bottom undo on a first adoption, and undo takes the adoption back too", async () => {
    const hub = fakeHub();
    await openPage();
    const before = structuredClone(hub.state.layout);
    expect(row(SHARE).dataset.entrySource).toBe("adoptable");
    await click(pick(SHARE, "hidden"));
    expect(hub.patches[0].operations.map((op) => op.op)).toEqual(["adopt_recommendation", "set_visibility"]);
    expect(publicPlacementsSnapshot()?.protected_undo).toBeDefined();
    expect(byId("uil-protected-undo-banner")).toBeNull();
    expect(byId("uil-undo-toast")).not.toBeNull();

    await click(byId("uil-undo-action"));
    expect(hub.patches[1].operations).toEqual([{ op: "undo_grouped_adoption", revision: "r2" }]);
    expect({ ...hub.state.layout, revision: before.revision }).toEqual(before);
    expect(row(SHARE).dataset.entrySource).toBe("adoptable");
    expect(shown(SHARE)).toBe("more");
    expect(byId("uil-undo-toast")).toBeNull();
  });

  it("undoes an edit of an adopted control by its own setting", async () => {
    const hub = fakeHub();
    await openPage();
    await click(pick(TASKS, "hidden"));
    await click(byId("uil-undo-action"));
    expect(hub.patches[1].operations).toMatchObject([{ op: "clear_override", leaf: "visibility" }]);
    expect(shown(TASKS)).toBe("pinned");
  });

  it("does not flash the notice when the layout is reread before the save answers", async () => {
    const hub = fakeHub();
    await openPage();
    const answer = hub.holdAnswer();
    await click(pick(SHARE, "hidden"));
    await hub.changed();
    // The page already has the new marker, and does not know yet that its own edit made it.
    expect(publicPlacementsSnapshot()?.protected_undo?.revision).toBe("r2");
    expect(byId("uil-protected-undo-banner")).toBeNull();
    await answer();
    expect(byId("uil-protected-undo-banner")).toBeNull();
    expect(byId("uil-undo-toast")).not.toBeNull();
  });

  it("keeps a notice that was there before while the edit is being saved", async () => {
    const state = initial();
    state.protected_undo = { revision: state.layout.revision, scopes: [REGULAR] };
    const hub = fakeHub(state);
    await openPage();
    expect(byId("uil-protected-undo-banner")).not.toBeNull();
    const answer = hub.holdAnswer();
    await click(pick(SHARE, "hidden"));
    expect(byId("uil-protected-undo-banner")).not.toBeNull();
    await answer();
    expect(byId("uil-protected-undo-banner")).toBeNull();
  });

  it("reports a voided undo instead of only clearing the setting", async () => {
    const hub = fakeHub();
    await openPage();
    await click(pick(SHARE, "hidden"));
    hub.elsewhere([{ op: "set_visibility", target: { scope: REGULAR, region_id: HEADER, id: uIPlacementID(TASKS) }, visibility: "more" }]);
    await hub.changed();
    await click(byId("uil-undo-action"));
    expect(hub.patches.slice(1).flatMap((patch) => patch.operations.map((op) => op.op)).filter((op) => op !== "undo_grouped_adoption")).toEqual([]);
    expect(byId("uil-conflict-banner")?.textContent).toContain(t("settings-ui-layout.protected_undo_conflict"));
    expect(shown(SHARE)).toBe("hidden");
    expect(byId("uil-undo-toast")).toBeNull();
  });
});

describe("the protected undo notice", () => {
  it("shows for a bulk adoption", async () => {
    const hub = fakeHub();
    await openPage();
    await click(find(`[data-feed-slot="${HEADER}"] [data-adopt-trigger]`));
    await click(byId("uil-adopt-confirm"));
    expect(hub.patches).toHaveLength(1);
    expect(byId("uil-protected-undo-banner")?.textContent).toContain("You can undo your last layout change.");
  });

  it("shows for a preset, with its own words", async () => {
    const state = initial();
    state.protected_undo = { revision: state.layout.revision, preset_id: uIPlacementPresetID("compact_focus"), scopes: [REGULAR] };
    fakeHub(state);
    await openPage();
    expect(byId("uil-protected-undo-banner")?.textContent).toContain("Compact Focus");
  });

  it("shows for a marker this page did not make: after a reload, or from another device", async () => {
    const hub = fakeHub();
    await openPage();
    await click(pick(SHARE, "hidden"));
    expect(byId("uil-protected-undo-banner")).toBeNull();
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush();
    expect(byId("uil-protected-undo-banner")?.dataset.protectedUndoRevision).toBe("r2");
    await click(pick(TASKS, "more"));
    expect(byId("uil-protected-undo-banner")).toBeNull();
    expect(hub.patches).toHaveLength(2);
  });
});

describe("the notices' place", () => {
  const place = () => byId("uil-notices")!;
  const top = () => place().querySelector("[data-tone][data-testid]")?.getAttribute("data-testid");

  it("stays in the toolbar and shows the most important notice, the rest in the floating list", async () => {
    const state = initial();
    state.protected_undo = { revision: state.layout.revision, scopes: [REGULAR] };
    const hub = fakeHub(state);
    await openPage();
    const toolbar = byId("uil-topbar-row-primary")!;
    expect(toolbar.contains(place())).toBe(true);
    expect(top()).toBe("uil-protected-undo-banner");

    hub.failNext(500);
    await click(pick(TASKS, "more"));
    expect(top()).toBe("uil-conflict-banner");
    expect(place().querySelector('[role="status"]')?.textContent).toContain(t("settings-ui-layout.save_failed_reverted"));

    await click(byId("uil-notices-expand"));
    const items = () => [...document.querySelectorAll("[data-notice-item]")].map((item) => item.getAttribute("data-notice-item"));
    expect(items()).toEqual(["conflict", "undo", "recommendation"]);

    hub.goOffline();
    await hub.changed();
    expect(top()).toBe("uil-readonly-banner");
    expect(items()).toEqual(["read-only", "conflict"]);

    // Escape closes the list before anything behind it.
    await act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true })); });
    expect(byId("uil-notices-list")).toBeNull();
    // Nothing outside the toolbar shows a notice above the canvas.
    expect([...byId("interface-layout-page")!.children].some((child) => child.matches('[role="status"]'))).toBe(false);
  });

  it("keeps the keyboard focus when the focused notice leaves", async () => {
    fakeHub();
    await openPage();
    const dismiss = byId("uil-overall-adopt-dismiss")!;
    dismiss.focus();
    await click(dismiss);
    expect(byId("uil-overall-adopt-banner")).toBeNull();
    expect(document.activeElement).toBe(place());
  });

  it("puts a region's recommendation in its header, not above its list", async () => {
    fakeHub();
    await openPage();
    const button = find(`[data-feed-slot="${HEADER}"] [data-adopt-trigger]`)!;
    expect(button.closest(".uil-inspector-head")).not.toBeNull();
    expect(button.getAttribute("aria-label")).toContain("2 recommended updates available");
    await click(byId("uil-fullscreen-toggle"));
    expect(find(".uil-inspector-side [data-adopt-trigger]")?.closest(".uil-inspector-head")).not.toBeNull();
    expect(find(".uil-inspector-body [data-adopt-trigger]")).toBeNull();
  });
});

describe("consecutive edits", () => {
  it("save in order, each on the revision the previous save returned, and mark only their own control", async () => {
    const hub = fakeHub();
    await openPage();
    // Some shipped controls cannot be edited at all.
    const locked = () => document.querySelectorAll(".uil-seg-btn:disabled, .uil-step-btn:disabled, .uil-drag-handle:disabled").length;
    const lockedBefore = locked();
    const answer = hub.holdAnswer();
    await click(pick(SHARE, "hidden"));
    await click(pick(FIND, "hidden"));
    await click(pick(TASKS, "more"));
    // Only the first is on its way. All three are on screen, and nothing is locked.
    expect(hub.patches).toHaveLength(1);
    expect([shown(SHARE), shown(FIND), shown(TASKS)]).toEqual(["hidden", "hidden", "more"]);
    expect([SHARE, FIND, TASKS, FILES].map((id) => row(id).getAttribute("aria-busy"))).toEqual(["true", "true", "true", null]);
    expect(locked()).toBe(lockedBefore);

    await answer();
    expect(hub.patches.map((patch) => patch.revision)).toEqual(["r1", "r2", "r3"]);
    expect(hub.patches[1].operations[0]).toMatchObject({ op: "adopt_recommendation", revision: "r2" });
    expect(hub.state.layout.overrides[0].entries?.map(({ id, visibility }) => [id, visibility])).toEqual([[SHARE, "hidden"], [FIND, "hidden"], [TASKS, "more"]]);
    expect([shown(SHARE), shown(FIND), shown(TASKS)]).toEqual(["hidden", "hidden", "more"]);
    expect(document.querySelectorAll('[aria-busy="true"]')).toHaveLength(0);
    expect(byId("uil-conflict-banner")).toBeNull();
  });

  it("return to the saved layout and say so when one cannot be saved, with the edits made on top of it", async () => {
    const hub = fakeHub();
    await openPage();
    await click(pick(FILES, "more"));
    hub.failNext(500);
    const answer = hub.holdAnswer();
    await click(pick(SHARE, "hidden"));
    await click(pick(TASKS, "hidden"));
    await answer();
    expect(hub.patches).toHaveLength(2);
    expect([shown(FILES), shown(SHARE), shown(TASKS)]).toEqual(["more", "more", "pinned"]);
    expect(byId("uil-conflict-banner")?.textContent).toContain(t("settings-ui-layout.save_failed_reverted"));
    expect(document.querySelectorAll('[aria-busy="true"]')).toHaveLength(0);

    // The queue is not stuck, and the next edit is based on what is really saved.
    await click(pick(TASKS, "hidden"));
    expect(hub.patches[2].revision).toBe("r2");
    expect(shown(TASKS)).toBe("hidden");
    expect(byId("uil-conflict-banner")).toBeNull();
  });
});
