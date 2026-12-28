// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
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

import { initI18n, t } from "../../../i18n";
import { setPairedToken } from "../../../lib/api";
import { UI_PLACEMENTS_FEATURE } from "../../../lib/early-contract";
import { chooseManager, setRosterDefault } from "../../../lib/manager-choice";
import { connect, reset } from "../../../lib/store";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import {
  UIPLACEMENT_TIMELINE_CLASS_IDS,
  UIPLACEMENT_TIMELINE_DISCLOSURES,
  UIPLACEMENT_TIMELINE_GROUPINGS,
  UIPLACEMENT_TIMELINE_STYLES,
  uIPlacementManagerID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementOwnerRef,
  type UIPlacementPatch,
  type UIPlacementTimelineBucket,
  type UIPlacementTimelineClassID,
} from "../../../lib/ui-placements-wire";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";
import {
  buildTimelinePreviewProjection,
  resolveTimelineWorkbenchState,
} from "./background-scene-model";
import { serverTimelinePlanChangeMeta } from "./adoption-format";

const INSIDE_DEFAULTS = new Set<UIPlacementTimelineClassID>([
  "supervision",
  "conversation_relay",
  "patrol_followup",
  "scheduled_task",
  "settled_approval",
  "extension_info",
  "task_done_notice",
]);

const OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "hub-tl-test",
  manager_id: uIPlacementManagerID("assistant-main"),
};

class MockSocket {
  static OPEN = 1;
  static last: MockSocket;
  readyState = MockSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() { MockSocket.last = this; }
  send(message: string) { this.sent.push(message); }
  close() { this.readyState = 3; }
  push(message: Record<string, unknown>) { this.onmessage?.({ data: JSON.stringify(message) }); }
}

function makeTimelineSnapshot(opts?: {
  revision?: string;
  adopted?: boolean;
  overrides?: UIPlacementTimelineBucket[];
  protectedUndo?: PublicPlacements["protected_undo"];
  catalogIds?: readonly UIPlacementTimelineClassID[];
}): PublicPlacements {
  const catalogIds = opts?.catalogIds ?? UIPLACEMENT_TIMELINE_CLASS_IDS;
  const catalog = catalogIds.map((class_id) => ({
    class_id,
    hosts: ["web"],
    default_position: INSIDE_DEFAULTS.has(class_id) ? ("inside" as const) : ("outside" as const),
  }));
  const baselineBucket: UIPlacementTimelineBucket = {
    scope: uIPlacementScope("global"),
    entries: catalog.map((c) => ({ class_id: c.class_id, position: c.default_position })),
    initial_disclosure: "collapsed",
    grouping: "adjacent",
    style: "compact",
  };
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision(opts?.revision ?? "rev-tl-1"),
      baseline: [],
      overrides: [],
      timeline: {
        adopted: opts?.adopted ?? false,
        baseline: opts?.adopted ? [baselineBucket] : [],
        overrides: opts?.overrides ?? [],
      },
    },
    recommendation: {
      digest: "digest-tl-v1",
      baseline: [],
      timeline: {
        catalog,
        baseline: [baselineBucket],
        disclosures: [...UIPLACEMENT_TIMELINE_DISCLOSURES],
        groupings: [...UIPLACEMENT_TIMELINE_GROUPINGS],
        styles: [...UIPLACEMENT_TIMELINE_STYLES],
      },
    },
    effective: [],
    effective_timeline: [
      {
        scope: uIPlacementScope("web:regular"),
        entries: catalog.map((c) => {
          const ov = opts?.overrides?.find((b) => b.scope === "web:regular")?.entries?.find((e) => e.class_id === c.class_id);
          const gOv = opts?.overrides?.find((b) => b.scope === "global")?.entries?.find((e) => e.class_id === c.class_id);
          return { class_id: c.class_id, position: ov?.position ?? gOv?.position ?? c.default_position };
        }),
        initial_disclosure:
          opts?.overrides?.find((b) => b.scope === "web:regular")?.initial_disclosure ??
          opts?.overrides?.find((b) => b.scope === "global")?.initial_disclosure ??
          "collapsed",
        grouping:
          opts?.overrides?.find((b) => b.scope === "web:regular")?.grouping ??
          opts?.overrides?.find((b) => b.scope === "global")?.grouping ??
          "adjacent",
        style:
          opts?.overrides?.find((b) => b.scope === "web:regular")?.style ??
          opts?.overrides?.find((b) => b.scope === "global")?.style ??
          "compact",
      },
    ],
    ...(opts?.protectedUndo ? { protected_undo: opts.protectedUndo } : {}),
  };
}

const flush = async (ticks = 8) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

// InterfaceLayoutPage loads this scene lazily (import("./layout-workbench/BackgroundScene")). Loaded here first, picking the
// Timeline scene in a test draws it without waiting on a cold module load, which can outlast vi.waitFor's default second.
beforeAll(async () => {
  await import("./BackgroundScene");
});

describe("Background & Timeline independent workbench scene (#37328 Slice 3)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    setPairedToken("test-session");
    setRosterDefault("assistant-main");
    chooseManager(null);
    await initI18n("en");
    vi.stubGlobal("WebSocket", MockSocket);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    reset();
    vi.unstubAllGlobals();
    await initI18n("zh-Hans");
  });

  it("projects representative groups and keeps all protected rows outside regardless of class toggles", () => {
    const allInsideOverrides: UIPlacementTimelineBucket[] = [{
      scope: uIPlacementScope("web:regular"),
      entries: UIPLACEMENT_TIMELINE_CLASS_IDS.map((class_id) => ({ class_id, position: "inside" })),
      initial_disclosure: "expanded",
      grouping: "same_class",
      style: "card",
    }];
    const snap = makeTimelineSnapshot({ adopted: true, overrides: allInsideOverrides });
    const state = resolveTimelineWorkbenchState(snap, uIPlacementScope("web:regular"));
    expect(state.supported).toBe(true);
    expect(state.classes).toHaveLength(UIPLACEMENT_TIMELINE_CLASS_IDS.length);
    expect(state.insideCount).toBe(UIPLACEMENT_TIMELINE_CLASS_IDS.length);
    expect(state.outsideCount).toBe(0);

    const projected = buildTimelinePreviewProjection(state);
    expect(projected.mode).toBe("timeline");
    // Owner message, pending approval, and failure alert remain locked outside even when every class is inside.
    const protectedOutside = projected.outside.filter((e) => e.reason === "protected_class" || e.reason === "locked_outside");
    expect(protectedOutside).toHaveLength(3);
    // Two consecutive supervision rows merge under same_class, while distinct classes stay separate groups.
    expect(projected.groups.some((g) => g.classId === "supervision" && g.entries.length === 2)).toBe(true);
    expect(projected.groups.every((g) => g.disclosure === "expanded" && g.style === "card")).toBe(true);
  });

  it("lists only the server catalog classes and drops retired samples from the preview", () => {
    // New server catalog: mode_change and compaction_recap are retired; the other 16 classes remain.
    const retired = new Set<UIPlacementTimelineClassID>(["mode_change", "compaction_recap"]);
    const catalogIds = UIPLACEMENT_TIMELINE_CLASS_IDS.filter((id) => !retired.has(id));
    const snap = makeTimelineSnapshot({ catalogIds });
    const state = resolveTimelineWorkbenchState(snap, uIPlacementScope("web:regular"));
    expect(state.classes).toHaveLength(16);
    expect(state.classes.map((item) => item.classId)).not.toContain("mode_change");
    expect(state.classes.map((item) => item.classId)).not.toContain("compaction_recap");

    const projected = buildTimelinePreviewProjection(state);
    const previewEntries = [
      ...projected.groups.flatMap((group) => group.entries),
      ...projected.outside,
    ];
    const previewClasses = previewEntries
      .map((entry) => entry.input.data?.classId)
      .filter((id): id is UIPlacementTimelineClassID => Boolean(id));
    expect(previewClasses).not.toContain("mode_change");
    expect(previewClasses).not.toContain("compaction_recap");
    // The retained device handoff marker still demonstrates the divider archetype.
    expect(previewClasses).toContain("device_handoff");
  });

  it("labels a recommendation change for a retired class with its localized name, not the class id", () => {
    // Saved inside choices still produce baseline recommendation changes; the plan row must keep a human name.
    const change = {
      key: "timeline:mode_change:position",
      class_id: "mode_change" as const,
      write_scope: uIPlacementScope("global"),
      current: "inside" as const,
      target: "outside" as const,
      state: "update" as const,
    };
    expect(serverTimelinePlanChangeMeta(change).title).toBe(t("settings-ui-layout.tl_class_mode_change"));
    expect(serverTimelinePlanChangeMeta(change).title).not.toBe("mode_change");

    const recapChange = {
      ...change,
      key: "timeline:compaction_recap:position",
      class_id: "compaction_recap" as const,
    };
    expect(serverTimelinePlanChangeMeta(recapChange).title).toBe(
      t("settings-ui-layout.tl_class_compaction_recap"),
    );
  });

  it("keeps the localized names for retired classes when an older hub still lists them", () => {
    // The web follows the catalog without client-side filtering, so an old server's 18-class catalog keeps rendering;
    // names/descriptions stay available even though dedicated preview samples were removed.
    const snap = makeTimelineSnapshot();
    const state = resolveTimelineWorkbenchState(snap, uIPlacementScope("web:regular"));
    expect(state.classes).toHaveLength(UIPLACEMENT_TIMELINE_CLASS_IDS.length);
    const mode = state.classes.find((item) => item.classId === "mode_change");
    const compaction = state.classes.find((item) => item.classId === "compaction_recap");
    expect(mode?.meta?.titleKey).toBe("settings-ui-layout.tl_class_mode_change");
    expect(compaction?.meta?.titleKey).toBe("settings-ui-layout.tl_class_compaction_recap");
    expect(t(mode!.meta!.titleKey)).toBe("Mode changes");
    expect(t(compaction!.meta!.titleKey)).toBe("Context compaction recaps");
    expect(mode?.meta?.sampleTitleKey).toBeUndefined();
    expect(compaction?.meta?.sampleTitleKey).toBeUndefined();
  });

  it("supports class toggles, scene strategy switches, baseline adoption, protected undo, scope switching, and isolated assistant behavior writes", async () => {
    let current = makeTimelineSnapshot({ revision: "rev-tl-1", adopted: false });
    let profile = {
      manager: "assistant-main",
      main_background_to_notifications: false,
      main_tasks_quiet: true,
      interject_background: false,
    };
    const placementPatches: UIPlacementPatch[] = [];
    const assistantPuts: Array<{ manager: string | null; body: Record<string, unknown> }> = [];
    let revSeq = 1;

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, window.location.origin);
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/navigation/placements") {
          if (method === "GET") return Response.json(current);
          if (method === "PATCH") {
            const patch = JSON.parse(String(init?.body)) as UIPlacementPatch;
            placementPatches.push(patch);
            revSeq += 1;
            const nextRev = `rev-tl-${revSeq}`;
            let adopted = Boolean(current.layout.timeline?.adopted);
            let overrides = [...(current.layout.timeline?.overrides ?? [])];
            let protectedUndo: PublicPlacements["protected_undo"];

            for (const op of patch.operations) {
              if (op.op === "adopt_timeline_baseline") {
                adopted = true;
                overrides = [];
                protectedUndo = {
                  revision: uIPlacementRevision(nextRev),
                  scopes: [uIPlacementScope("global")],
                };
              } else if (op.op === "undo_grouped_adoption") {
                adopted = false;
                overrides = [];
                protectedUndo = undefined;
              } else if (op.op === "set_timeline_position") {
                const idx = overrides.findIndex((b) => b.scope === op.scope);
                const bucket: UIPlacementTimelineBucket = idx >= 0
                  ? { ...overrides[idx]!, entries: [...(overrides[idx]!.entries ?? [])] }
                  : { scope: op.scope, entries: [] };
                const eIdx = bucket.entries!.findIndex((e) => e.class_id === op.class_id);
                if (eIdx >= 0) bucket.entries![eIdx] = { class_id: op.class_id, position: op.position };
                else bucket.entries!.push({ class_id: op.class_id, position: op.position });
                if (idx >= 0) overrides[idx] = bucket;
                else overrides.push(bucket);
              } else if (op.op === "set_timeline_scene") {
                const idx = overrides.findIndex((b) => b.scope === op.scope);
                const bucket: UIPlacementTimelineBucket = idx >= 0 ? { ...overrides[idx]! } : { scope: op.scope };
                if (op.initial_disclosure) bucket.initial_disclosure = op.initial_disclosure;
                if (op.grouping) bucket.grouping = op.grouping;
                if (op.style) bucket.style = op.style;
                if (idx >= 0) overrides[idx] = bucket;
                else overrides.push(bucket);
              } else if (op.op === "clear_timeline_override") {
                const idx = overrides.findIndex((b) => b.scope === op.scope);
                if (idx >= 0) {
                  const bucket: UIPlacementTimelineBucket = {
                    ...overrides[idx]!,
                    entries: overrides[idx]!.entries?.map((e) => ({ ...e })),
                  };
                  if (op.leaf === "position" && op.class_id && bucket.entries) {
                    bucket.entries = bucket.entries.filter((e) => e.class_id !== op.class_id);
                  } else if (op.leaf === "initial_disclosure") delete bucket.initial_disclosure;
                  else if (op.leaf === "grouping") delete bucket.grouping;
                  else if (op.leaf === "style") delete bucket.style;
                  overrides[idx] = bucket;
                }
              }
            }
            current = makeTimelineSnapshot({ revision: nextRev, adopted, overrides, protectedUndo });
            return Response.json({
              layout: current.layout,
              ...(protectedUndo ? { protected_undo: protectedUndo } : {}),
            });
          }
        }
        if (url.pathname === "/api/v1/assistant") {
          if (method === "GET") return Response.json(profile);
          if (method === "PUT") {
            const body = JSON.parse(String(init?.body)) as Record<string, unknown>;
            const headers = new Headers(init?.headers);
            assistantPuts.push({ manager: headers.get("X-Persona-Manager"), body });
            profile = { ...profile, ...body };
            return Response.json(profile);
          }
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen!();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_timeline_v1"],
      ui_placements_owner: OWNER,
    });

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush(12);

    // 1. Open Scene selector and verify Background & Timeline sits right alongside Conversation in primary scenes.
    const sceneTrigger = host.querySelector<HTMLButtonElement>('[data-testid="uil-scene-trigger"]')!;
    await act(async () => sceneTrigger.click());
    await flush(4);
    const sceneButtons = Array.from(host.querySelectorAll<HTMLButtonElement>('[data-testid="uil-scene-menu"] [data-scene-btn]')).map(
      (btn) => btn.dataset.sceneBtn,
    );
    expect(sceneButtons.slice(0, 2)).toEqual(["chat", "timeline"]);

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scene-btn="timeline"]')!.click();
    });
    await vi.waitFor(() => {
      expect(host.querySelector('[data-testid="uil-timeline-workbench"]')).not.toBeNull();
    });
    await flush(12);

    // 2. Verify all 18 catalog classes render, protected rows stay outside, and zero <details> elements exist.
    expect(host.querySelector('[data-testid="uil-timeline-workbench"]')?.getAttribute("data-timeline-supported")).toBe("true");
    expect(host.querySelectorAll('[data-timeline-class-row]').length).toBe(UIPLACEMENT_TIMELINE_CLASS_IDS.length);
    expect(host.querySelectorAll('[data-testid="uil-timeline-preview-protected-row"]').length).toBe(3);
    expect(host.querySelectorAll("details").length).toBe(0);

    // 3. Adopt recommended baseline -> fires adopt_timeline_baseline and shows protected undo banner.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-timeline-adopt-btn"]')!.click();
    });
    await flush(14);
    expect(placementPatches[0]?.operations).toEqual([
      { op: "adopt_timeline_baseline", revision: "rev-tl-1", recommendation_digest: "digest-tl-v1" },
    ]);
    expect(host.querySelector('[data-testid="uil-protected-undo-banner"]')).not.toBeNull();

    // 4. Undo grouped adoption via existing protected undo banner.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-protected-undo-btn"]')!.click();
    });
    await flush(14);
    expect(placementPatches[1]?.operations).toEqual([
      { op: "undo_grouped_adoption", revision: "rev-tl-2" },
    ]);
    expect(host.querySelector('[data-testid="uil-protected-undo-banner"]')).toBeNull();

    // 5. Toggle `today_briefing` to `inside` and switch scene strategy (`expanded`, `same_class`, `card`).
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-tl-pos-btn="today_briefing:inside"]')!.click();
    });
    await flush(14);
    expect(placementPatches[2]?.operations).toEqual([
      { op: "set_timeline_position", scope: "web:regular", class_id: "today_briefing", position: "inside" },
    ]);

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-timeline-disclosure-opt="expanded"]')!.click();
    });
    await flush(14);
    expect(placementPatches[3]?.operations).toEqual([
      { op: "set_timeline_scene", scope: "web:regular", initial_disclosure: "expanded" },
    ]);
    expect(
      host.querySelector('[data-testid="uil-timeline-preview-group"]')?.getAttribute("data-timeline-group-open"),
    ).toBe("true");

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-timeline-grouping-opt="same_class"]')!.click();
    });
    await flush(14);
    expect(placementPatches[4]?.operations).toEqual([
      { op: "set_timeline_scene", scope: "web:regular", grouping: "same_class" },
    ]);

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-timeline-style-opt="card"]')!.click();
    });
    await flush(14);
    expect(placementPatches[5]?.operations).toEqual([
      { op: "set_timeline_scene", scope: "web:regular", style: "card" },
    ]);

    // 6. Reset single class override -> emits clear_timeline_override with class_id.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-tl-reset-class="today_briefing"]')!.click();
    });
    await flush(14);
    expect(placementPatches[6]?.operations).toEqual([
      { op: "clear_timeline_override", scope: "web:regular", leaf: "position", class_id: "today_briefing" },
    ]);

    // 7. Reset remaining scope overrides in one atomic batch.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-timeline-reset-scope-btn"]')!.click();
    });
    await flush(14);
    expect(placementPatches[7]?.operations).toEqual([
      { op: "clear_timeline_override", scope: "web:regular", leaf: "initial_disclosure" },
      { op: "clear_timeline_override", scope: "web:regular", leaf: "grouping" },
      { op: "clear_timeline_override", scope: "web:regular", leaf: "style" },
    ]);

    // Verify zero assistant profile PUTs happened during all layout edits!
    expect(assistantPuts).toHaveLength(0);

    // 8. Switch editing scope to `global` and edit -> writes to `global` scope.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click();
    });
    await flush(4);
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scope-value="global"]')!.click();
    });
    await flush(8);
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-tl-pos-btn="supervision:outside"]')!.click();
    });
    await flush(14);
    expect(placementPatches[8]?.operations).toEqual([
      { op: "set_timeline_position", scope: "global", class_id: "supervision", position: "outside" },
    ]);

    // 9. Named Assistant Behavior section writes strictly to `/assistant` with X-Persona-Manager and NEVER patches ui_placements.
    const patchCountBeforeBehavior = placementPatches.length;
    const rhythmSelect = host.querySelector<HTMLSelectElement>('[data-testid="uil-tl-rhythm-select"]')!;
    expect(rhythmSelect.value).toBe("queue");
    await act(async () => {
      rhythmSelect.value = "immediate";
      rhythmSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush(12);
    expect(assistantPuts).toEqual([
      { manager: "assistant-main", body: { interject_background: true } },
    ]);
    expect(placementPatches).toHaveLength(patchCountBeforeBehavior);
  });

  it("renders the real chat shell preview (header, stream archetypes, composer, expandable protected rules) and supports fullscreen layout without shrinking cards", async () => {
    const current = makeTimelineSnapshot({ revision: "rev-tl-chat-1", adopted: true });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string) => {
        const url = new URL(input, window.location.origin);
        if (url.pathname === "/api/v1/navigation/placements") return Response.json(current);
        if (url.pathname === "/api/v1/assistant") {
          return Response.json({
            manager: "assistant-main",
            main_background_to_notifications: false,
            main_tasks_quiet: true,
            interject_background: false,
          });
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen!();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_timeline_v1"],
      ui_placements_owner: OWNER,
    });

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush(12);

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-scene-trigger"]')!.click();
    });
    await flush(4);
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scene-btn="timeline"]')!.click();
    });
    await vi.waitFor(() => {
      expect(host.querySelector('[data-testid="uil-timeline-chat-shell"]')).not.toBeNull();
    });
    await flush(12);

    // 1. Real chat shell chrome: header, stream, and static composer shell.
    expect(host.querySelector('[data-testid="uil-timeline-chat-header"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-timeline-preview-stream"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-timeline-chat-composer"]')?.getAttribute("data-composer-preview")).toBe("static");

    // 2. Native chat message archetypes inside the stream: user bubble, approval card, alert card, cards, and hairline dividers.
    expect(host.querySelector('[data-testid="uil-timeline-preview-protected-row"][data-lock-reason="owner_content"] .uil-tl-chat-user-bubble')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-timeline-preview-protected-row"][data-lock-reason="pending"] .uil-tl-chat-approval-actions')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-timeline-preview-protected-row"][data-lock-reason="failure_or_alert"].uil-tl-chat-alert')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-timeline-preview-outside-row"][data-preview-class="today_briefing"]')?.getAttribute("data-outside-archetype")).toBe("card");
    expect(host.querySelector('[data-testid="uil-timeline-preview-outside-row"][data-preview-class="device_handoff"]')?.getAttribute("data-outside-archetype")).toBe("divider");

    // 3. Expandable protected rules disclosure starts collapsed and opens on click.
    const protectedToggle = host.querySelector<HTMLButtonElement>('[data-testid="uil-timeline-protected-toggle"]')!;
    expect(protectedToggle.getAttribute("aria-expanded")).toBe("false");
    await act(async () => protectedToggle.click());
    await flush(4);
    expect(protectedToggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelectorAll('[data-protected-rule]').length).toBe(4);

    // 4. Enter fullscreen workbench mode and confirm all three right-hand cards + strategy rows render in portal.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-fullscreen-toggle"]')!.click();
    });
    await flush(10);
    const fsScene = document.body.querySelector('[data-testid="uil-timeline-workbench"]');
    expect(fsScene?.classList.contains("uil-tl-scene-fullscreen")).toBe(true);
    expect(document.body.querySelectorAll('[data-timeline-scene-leaf]').length).toBe(3);
    expect(document.body.querySelectorAll('[data-timeline-class-row]').length).toBe(UIPLACEMENT_TIMELINE_CLASS_IDS.length);
    expect(document.body.querySelector('[data-testid="uil-timeline-behavior-section"]')).not.toBeNull();

    // 5. Guard CSS scroll/non-shrinking contract so fullscreen cards can never collapse to 0px again.
    const css = readFileSync(resolve(__dirname, "styles/background-scene.css"), "utf8");
    expect(css).toMatch(/\.uil-tl-card\s*\{[^}]*flex:\s*0\s+0\s+auto;/s);
    expect(css).toMatch(/\.uil-tl-preview-col\s*>\s*\*,\s*\.uil-tl-controls-col\s*>\s*\*\s*\{[^}]*flex:\s*0\s+0\s+auto;/s);
    expect(css).toMatch(/\.uil-tl-scene-fullscreen\s+\.uil-tl-controls-col\s*\{[^}]*overflow-y:\s*auto;/s);
  });
});
