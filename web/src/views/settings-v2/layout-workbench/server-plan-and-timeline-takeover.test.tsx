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

import { registerModule, resetModulesForTest } from "../../../core/module-host";
import { forgetModuleSwitches } from "../../../core/module-switch";
import { initI18n, t } from "../../../i18n";
import { setPairedToken } from "../../../lib/api";
import { UI_PLACEMENTS_FEATURE } from "../../../lib/early-contract";
import { chooseManager, setRosterDefault } from "../../../lib/manager-choice";
import { setRoster } from "../../../lib/managers";
import { connect, reset } from "../../../lib/store";
import {
  patchPublicUIPlacements,
  publicPlacementsCapabilities,
  publicPlacementsSnapshot,
  type PublicPlacements,
} from "../../../lib/ui-placements-client";
import { fetchPublicUIPlacementPlan } from "../../../lib/ui-placements-plan";
import {
  buildApplyPlanEdit,
  buildTakeOverTimelineBatch,
  canReplayPlacementEdits,
  COMPACT_FOCUS_PRESET_ID,
  defaultSelectedPlanKeys,
  listInactiveTimelineChoices,
} from "../../../lib/ui-placements-edits";
import {
  UIPLACEMENT_TIMELINE_CLASS_IDS,
  UIPLACEMENT_TIMELINE_DISCLOSURES,
  UIPLACEMENT_TIMELINE_GROUPINGS,
  UIPLACEMENT_TIMELINE_STYLES,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementPresetID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementOwnerRef,
  type UIPlacementPatch,
  type UIPlacementPlan,
  type UIPlacementTimelineBucket,
  type UIPlacementTimelineClassID,
} from "../../../lib/ui-placements-wire";
import { AssistantScopeBar } from "../AssistantScopeBar";
import { AutomationPage } from "../AutomationPage";
import { InterfaceLayoutPage } from "../InterfaceLayoutPage";

const FIXTURE_DIR = resolve(process.cwd(), "../spec/fixtures/ui-placements");
const PLAN_FIXTURES = JSON.parse(readFileSync(resolve(FIXTURE_DIR, "plan.json"), "utf8")).cases as Array<{
  name: string;
  input: { patch: UIPlacementPatch };
  expected: { plan: UIPlacementPlan; rejection: { code: string; reread: boolean } };
}>;
const TIMELINE_COMPAT_FIXTURES = JSON.parse(
  readFileSync(resolve(FIXTURE_DIR, "timeline-compat.json"), "utf8"),
).cases as Array<{
  name: string;
  input: { layout: PublicPlacements["layout"]; patch: UIPlacementPatch };
  expected: { already_adopted_rejection: { code: string; reread: boolean } };
}>;

const OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "example-hub",
  manager_id: uIPlacementManagerID("layout-manager"),
};

const INSIDE_DEFAULTS = new Set<UIPlacementTimelineClassID>([
  "supervision",
  "conversation_relay",
  "patrol_followup",
  "scheduled_task",
  "settled_approval",
  "extension_info",
  "task_done_notice",
]);

class MockSocket {
  static OPEN = 1;
  static last: MockSocket;
  readyState = MockSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() {
    MockSocket.last = this;
  }
  send(message: string) {
    this.sent.push(message);
  }
  close() {
    this.readyState = 3;
  }
  push(message: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(message) });
  }
}

const flush = async (ticks = 10) => {
  for (let i = 0; i < ticks; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

function makeBaseSnapshot(opts?: {
  revision?: string;
  adopted?: boolean;
  timelineOverrides?: UIPlacementTimelineBucket[];
  withPresets?: boolean;
}): PublicPlacements {
  const catalog = UIPLACEMENT_TIMELINE_CLASS_IDS.map((class_id) => ({
    class_id,
    hosts: ["web"],
    default_position: INSIDE_DEFAULTS.has(class_id) ? ("inside" as const) : ("outside" as const),
  }));
  const tlBaseline: UIPlacementTimelineBucket = {
    scope: uIPlacementScope("global"),
    entries: catalog.map((c) => ({ class_id: c.class_id, position: c.default_position })),
    initial_disclosure: "collapsed",
    grouping: "adjacent",
    style: "compact",
  };
  const processBucket = {
    scope: uIPlacementScope("web:regular"),
    region_id: uIPlacementRegionID("core/message.process-blocks"),
    entries: [
      { id: uIPlacementID("core/message.background-activity"), visibility: "hidden" as const, binding: { hosts: ["web"] } },
      { id: uIPlacementID("core/message.thinking-block"), visibility: "pinned" as const, binding: { hosts: ["web"] } },
      { id: uIPlacementID("core/message.work-steps"), visibility: "pinned" as const, binding: { hosts: ["web"] } },
      { id: uIPlacementID("core/message.answer-body"), visibility: "pinned" as const, binding: { hosts: ["web"] } },
    ],
  };
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision(opts?.revision ?? "r1"),
      baseline: [processBucket],
      overrides: [],
      timeline: {
        adopted: opts?.adopted ?? false,
        baseline: opts?.adopted ? [tlBaseline] : [],
        overrides: opts?.timelineOverrides ?? [],
      },
    },
    recommendation: {
      digest: "timeline-recommendation-v2",
      baseline: [processBucket],
      ...(opts?.withPresets
        ? {
            presets: [{ id: COMPACT_FOCUS_PRESET_ID, overrides: [] }],
          }
        : {}),
      timeline: {
        catalog,
        baseline: [tlBaseline],
        disclosures: [...UIPLACEMENT_TIMELINE_DISCLOSURES],
        groupings: [...UIPLACEMENT_TIMELINE_GROUPINGS],
        styles: [...UIPLACEMENT_TIMELINE_STYLES],
      },
    },
    effective: [processBucket],
    effective_timeline: [
      {
        scope: uIPlacementScope("web:regular"),
        entries: catalog.map((c) => ({ class_id: c.class_id, position: c.default_position })),
        initial_disclosure: "collapsed",
        grouping: "adjacent",
        style: "compact",
      },
    ],
  };
}

beforeAll(async () => {
  await Promise.all([
    import("./ServerPlanDialogs"),
    import("./BackgroundScene"),
    import("./BackgroundTakeoverDialog"),
  ]);
});

describe("contract fixture conformance for plan.json and timeline-compat.json", () => {
  it("selects only new/update by default, preserves opaque keys verbatim, and never replays apply_plan", () => {
    const recCase = PLAN_FIXTURES.find((c) => c.name === "recommendation_plan_all_leaves_and_states")!;
    const plan = recCase.expected.plan;
    const defaults = defaultSelectedPlanKeys(plan);

    // `new` and `update` are selected; `overrides` and `dormant` are unchecked by default.
    expect(defaults.has("core/agents.history-actions:core/agents.history-new:binding")).toBe(true);
    expect(defaults.has("core/agents.history-actions:core/agents.history-filter:visibility")).toBe(true);
    expect(defaults.has("core/agents.history-actions::order")).toBe(true);
    expect(defaults.has("core/composer.actions:core/composer.model:slot")).toBe(false);
    expect(defaults.has("core/composer.actions:core/composer.model:entry_variant")).toBe(false);
    expect(defaults.has("core/agents.history-actions::limit")).toBe(false);

    const fixtureSelected = new Set([
      "core/agents.history-actions:core/agents.history-filter:visibility",
      "core/agents.history-actions::order",
    ]);
    const op = buildApplyPlanEdit(plan, fixtureSelected);
    expect(op).toEqual(recCase.input.patch.operations[0]);
    expect(buildApplyPlanEdit(plan, new Set())).toBeUndefined();

    const snap = makeBaseSnapshot();
    expect(canReplayPlacementEdits(snap, snap, [op!])).toBe(false);

    // Preset fixture combines region `changes` and separate `timeline_changes` in one `apply_plan.selected`.
    const presetCase = PLAN_FIXTURES.find((c) => c.name === "preset_plan_with_timeline_position")!;
    const presetDefaults = defaultSelectedPlanKeys(presetCase.expected.plan);
    expect([...presetDefaults]).toEqual([
      "core/agents.history-actions::limit",
      "timeline:mode_change:position",
      "timeline:patrol_followup:position",
    ]);
    expect(buildApplyPlanEdit(presetCase.expected.plan, presetDefaults)).toEqual(
      presetCase.input.patch.operations[0],
    );
  });

  it("extracts previously saved inactive timeline choices and builds take_over_timeline as the first op", () => {
    const keepCase = TIMELINE_COMPAT_FIXTURES.find((c) => c.name === "take_over_timeline_keep_inactive_and_edit")!;
    const snap: PublicPlacements = {
      ...makeBaseSnapshot({ revision: "r1", adopted: false }),
      layout: keepCase.input.layout,
    };

    const inactive = listInactiveTimelineChoices(snap);
    expect(inactive).toEqual([
      {
        key: "web:regular:position:mode_change",
        scope: uIPlacementScope("web:regular"),
        kind: "position",
        classId: "mode_change",
        position: "inside",
      },
    ]);

    const followUpOps = keepCase.input.patch.operations.slice(1);
    const batch = buildTakeOverTimelineBatch(snap, {
      keepInactiveChoices: true,
      followUpOps,
    });
    expect(batch).toEqual(keepCase.input.patch.operations);
    expect(canReplayPlacementEdits(snap, snap, [batch[0]! as UIPlacementPatch["operations"][number]])).toBe(false);
  });
});

describe("server-driven plan UI, error handling, and timeline takeover (#42204 / #37328)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    localStorage.clear();
    // The complete workbench: some of these controls are advanced.
    localStorage.setItem("persona.ui-layout.advanced-options", "1");
    setPairedToken("test-session");
    setRosterDefault("layout-manager");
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
    setRoster(null);
    resetModulesForTest();
    forgetModuleSwitches();
    vi.unstubAllGlobals();
    await initI18n("zh-Hans");
  });

  it("tracks capabilities, fetches /navigation/placements/plan, and handles 409 plan_conflict, 413, and 500 without auto-replay", async () => {
    const recPlan = PLAN_FIXTURES[0]!.expected.plan;
    const snap = makeBaseSnapshot({ revision: "r1", withPresets: true });
    let patchBehavior: "plan_conflict" | "too_large" | "server_error" = "plan_conflict";
    const planRequests: string[] = [];
    const patchCalls: UIPlacementPatch[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, window.location.origin);
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/navigation/placements/plan") {
          planRequests.push(url.pathname + url.search);
          return Response.json(recPlan);
        }
        if (url.pathname === "/api/v1/navigation/placements") {
          if (method === "GET") return Response.json(snap);
          if (method === "PATCH") {
            patchCalls.push(JSON.parse(String(init?.body)) as UIPlacementPatch);
            if (patchBehavior === "plan_conflict") {
              return Response.json({ code: "plan_conflict", reread: true }, { status: 409 });
            }
            if (patchBehavior === "too_large") {
              return Response.json({ code: "payload_too_large" }, { status: 413 });
            }
            return Response.json({ code: "internal" }, { status: 500 });
          }
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [
        UI_PLACEMENTS_FEATURE,
        "ui_placements_entry_presentation_v1",
        "ui_placements_composer_slots_v1",
        "ui_placements_timeline_v1",
        "ui_placements_plan_v1",
        "ui_placements_timeline_v2",
      ],
      ui_placements_owner: OWNER,
    });
    await flush();

    expect(publicPlacementsCapabilities()).toEqual({ planV1: true, timelineV2: true });
    expect(publicPlacementsSnapshot()?.layout.revision).toBe("r1");

    const fetched = await fetchPublicUIPlacementPlan({
      scope: uIPlacementScope("web:regular"),
      source: { kind: "recommendation" },
    });
    expect(fetched.plan_digest).toBe("plan-digest-rec-1");
    expect(planRequests[0]).toContain("view=ui_placements_entry_presentation_v1");
    expect(planRequests[0]).toContain("scope=web%3Aregular");
    expect(planRequests[0]).toContain("source=recommendation");

    const op = buildApplyPlanEdit(fetched, defaultSelectedPlanKeys(fetched))!;

    patchBehavior = "plan_conflict";
    const conflictRes = await patchPublicUIPlacements({
      base: publicPlacementsSnapshot(),
      formFactor: "regular",
      scope: uIPlacementScope("web:regular"),
      operations: [op],
    });
    expect(conflictRes.status).toBe("conflict");
    if (conflictRes.status === "conflict") expect(conflictRes.reason).toBe("plan_conflict");
    expect(patchCalls).toHaveLength(1);

    patchBehavior = "too_large";
    const tooLargeRes = await patchPublicUIPlacements({
      base: publicPlacementsSnapshot(),
      formFactor: "regular",
      scope: uIPlacementScope("web:regular"),
      operations: [op],
    });
    expect(tooLargeRes).toEqual({ status: "conflict", reason: "payload_too_large" });
    expect(patchCalls).toHaveLength(2);

    patchBehavior = "server_error";
    const unknownRes = await patchPublicUIPlacements({
      base: publicPlacementsSnapshot(),
      formFactor: "regular",
      scope: uIPlacementScope("web:regular"),
      operations: [op],
    });
    expect(unknownRes.status).toBe("conflict");
    if (unknownRes.status === "conflict") expect(unknownRes.reason).toBe("outcome_unknown");
    expect(patchCalls).toHaveLength(3);
  });

  it("renders server recommendation and preset plans with overrides/dormant unchecked, single order row, apply_plan submit, and refresh-on-409 without replay", async () => {
    const recPlanV1 = PLAN_FIXTURES[0]!.expected.plan;
    const recPlanV2: UIPlacementPlan = {
      ...recPlanV1,
      revision: uIPlacementRevision("r2"),
      plan_digest: "plan-digest-rec-2",
    };
    const presetPlan = PLAN_FIXTURES[1]!.expected.plan;

    let currentSnap = makeBaseSnapshot({ revision: "r1", withPresets: true });
    let recPlanVersion = 1;
    let firstRecPatchConflicts = true;
    const planFetches: string[] = [];
    const patchCalls: UIPlacementPatch[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, window.location.origin);
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/navigation/placements/plan") {
          planFetches.push(url.search);
          if (url.searchParams.get("source") === "preset") {
            return Response.json({ ...presetPlan, revision: currentSnap.layout.revision });
          }
          return Response.json(recPlanVersion === 1 ? recPlanV1 : recPlanV2);
        }
        if (url.pathname === "/api/v1/navigation/placements") {
          if (method === "GET") return Response.json(currentSnap);
          if (method === "PATCH") {
            const patch = JSON.parse(String(init?.body)) as UIPlacementPatch;
            patchCalls.push(patch);
            const firstOp = patch.operations[0];
            if (firstOp?.op === "apply_plan" && firstOp.source.kind === "recommendation" && firstRecPatchConflicts) {
              firstRecPatchConflicts = false;
              recPlanVersion = 2;
              currentSnap = makeBaseSnapshot({ revision: "r2", withPresets: true });
              return Response.json({ code: "plan_conflict", reread: true }, { status: 409 });
            }
            currentSnap = makeBaseSnapshot({ revision: "r3", withPresets: true });
            return Response.json({ layout: currentSnap.layout });
          }
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [
        UI_PLACEMENTS_FEATURE,
        "ui_placements_entry_presentation_v1",
        "ui_placements_composer_slots_v1",
        "ui_placements_timeline_v1",
        "ui_placements_plan_v1",
      ],
      ui_placements_owner: OWNER,
    });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(16);

    // 1. Open overall recommendation preview from server plan.
    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-trigger"]');
    expect(trigger).not.toBeNull();
    await act(async () => trigger!.click());
    await flush();

    const dialog = document.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-dialog"]')!;
    expect(dialog.dataset.planMode).toBe("server");
    expect(dialog.dataset.adoptDigest).toBe("plan-digest-rec-1");

    // Verify single region-level "Adopt recommended order" row.
    const orderRow = dialog.querySelector<HTMLElement>('[data-overall-adopt-row="core/agents.history-actions::order"]')!;
    expect(orderRow.textContent).toContain(t("settings-ui-layout.plan_adopt_recommended_order"));

    // Verify overrides & dormant are unchecked by default with impact descriptions.
    const overrideCheckbox = dialog.querySelector<HTMLInputElement>(
      '[data-overall-adopt-checkbox="core/composer.actions:core/composer.model:slot"]',
    )!;
    const dormantCheckbox = dialog.querySelector<HTMLInputElement>(
      '[data-overall-adopt-checkbox="core/composer.actions:core/composer.model:entry_variant"]',
    )!;
    expect(overrideCheckbox.checked).toBe(false);
    expect(dormantCheckbox.checked).toBe(false);
    expect(
      dialog.querySelector('[data-plan-impact="core/composer.actions:core/composer.model:slot"]')?.textContent,
    ).toContain(t("settings-ui-layout.plan_state_overrides_impact"));
    expect(
      dialog.querySelector('[data-plan-impact="core/composer.actions:core/composer.model:entry_variant"]')?.textContent,
    ).toContain(t("settings-ui-layout.plan_state_dormant_impact"));

    // Opt in dormant item and verify dormant warning notice appears.
    await act(async () => dormantCheckbox.click());
    expect(dialog.querySelector('[data-testid="uil-overall-adopt-dormant-note"]')).not.toBeNull();

    // Submit -> server returns 409 plan_conflict -> dialog stays open, refreshes plan to r2, does NOT auto-replay.
    await act(async () => dialog.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-confirm"]')!.click());
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-dialog"]')?.dataset.adoptDigest).toBe(
        "plan-digest-rec-2",
      );
    });

    expect(patchCalls).toHaveLength(1);
    expect(patchCalls[0]!.operations).toEqual([
      {
        op: "apply_plan",
        revision: "r1",
        plan_digest: "plan-digest-rec-1",
        scope: "web:regular",
        source: { kind: "recommendation" },
        selected: [
          "core/agents.history-actions:core/agents.history-filter:visibility",
          "core/composer.actions:core/composer.model:entry_variant",
          "core/agents.history-actions::order",
          "core/agents.history-actions::variant",
          "core/navigation.sidebar-conversations::indent",
        ],
      },
    ]);
    expect(document.querySelector('[data-testid="uil-overall-adopt-conflict-notice"]')?.textContent).toContain(
      t("settings-ui-layout.plan_expired_refreshed"),
    );

    // Close overall dialog and test server-driven Preset dialog.
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-cancel"]')!.click());
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-preset-trigger"]')!.click());
    await vi.waitFor(() => {
      expect(document.querySelector<HTMLElement>('[data-testid="uil-preset-dialog"]')?.dataset.presetDigest).toBe(
        "plan-digest-preset-1",
      );
    });

    const presetDialog = document.querySelector<HTMLElement>('[data-testid="uil-preset-dialog"]')!;
    expect(presetDialog.dataset.planMode).toBe("server");
    // Region changes and timeline_changes are rendered in separate groups.
    expect(presetDialog.querySelector('[data-preset-region="core/agents.history-actions"]')).not.toBeNull();
    const timelineGroup = presetDialog.querySelector<HTMLElement>('[data-preset-timeline-group="true"]')!;
    expect(timelineGroup).not.toBeNull();
    expect(
      timelineGroup.querySelector('[data-plan-scope-badge="timeline:mode_change:position"]')?.textContent,
    ).toBe(t("settings-ui-layout.preset_global_badge"));
    expect(
      timelineGroup.querySelector('[data-preset-row="timeline:patrol_followup:position"]'),
    ).not.toBeNull();

    await act(async () => presetDialog.querySelector<HTMLButtonElement>('[data-testid="uil-preset-confirm"]')!.click());
    await vi.waitFor(() => expect(patchCalls).toHaveLength(2));

    expect(patchCalls[1]!.preset_id).toBeUndefined();
    expect(patchCalls[1]!.operations).toEqual([
      {
        op: "apply_plan",
        revision: "r2",
        plan_digest: "plan-digest-preset-1",
        scope: "web:regular",
        source: { kind: "preset", preset_id: "compact_focus" },
        selected: [
          "core/agents.history-actions::limit",
          "timeline:mode_change:position",
          "timeline:patrol_followup:position",
        ],
      },
    ]);
    expect(planFetches.some((q) => q.includes("source=preset") && q.includes("preset=compact_focus"))).toBe(true);
  }, 30_000);

  it("shows all-assistants preview and inactive choices on first timeline edit under v2, submits take_over_timeline, and hides legacy fold switches once adopted", async () => {
    const inactiveOverrides: UIPlacementTimelineBucket[] = [
      {
        scope: uIPlacementScope("web:regular"),
        entries: [{ class_id: "mode_change", position: "inside" }],
      },
    ];
    let currentSnap = makeBaseSnapshot({
      revision: "r1",
      adopted: false,
      timelineOverrides: inactiveOverrides,
    });
    const patchCalls: UIPlacementPatch[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, window.location.origin);
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/navigation/placements") {
          if (method === "GET") return Response.json(currentSnap);
          if (method === "PATCH") {
            const patch = JSON.parse(String(init?.body)) as UIPlacementPatch;
            patchCalls.push(patch);
            currentSnap = makeBaseSnapshot({ revision: "r2", adopted: true });
            return Response.json({ layout: currentSnap.layout });
          }
        }
        if (url.pathname === "/api/v1/assistant") {
          return Response.json({
            manager: "layout-manager",
            main_tasks_quiet: true,
            main_background_folded: true,
            main_background_to_notifications: false,
            interject_background: false,
          });
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [
        UI_PLACEMENTS_FEATURE,
        "ui_placements_entry_presentation_v1",
        "ui_placements_timeline_v1",
        "ui_placements_timeline_v2",
      ],
      ui_placements_owner: OWNER,
      roster: {
        default: "layout-manager",
        managers: [
          { id: "layout-manager", name: "Main", online: true },
          { id: "assistant-b", name: "Work", online: true },
        ],
      },
    });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(16);

    // Switch to Background & Timeline scene.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-scene-trigger"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-scene-btn="timeline"]')!.click());
    await vi.waitFor(() => {
      expect(host.querySelector<HTMLButtonElement>('[data-tl-pos-btn="supervision:outside"]')).not.toBeNull();
    });

    // First edit: toggle `supervision` to `outside` -> opens takeover dialog instead of writing directly.
    await act(async () =>
      host.querySelector<HTMLButtonElement>('[data-tl-pos-btn="supervision:outside"]')!.click(),
    );
    await flush();

    expect(patchCalls).toHaveLength(0);
    const dialog = document.querySelector<HTMLElement>('[data-testid="uil-timeline-takeover-dialog"]')!;
    expect(dialog).not.toBeNull();
    expect(dialog.querySelector('[data-testid="uil-timeline-takeover-all-assistants"]')?.textContent).toContain(
      t("settings-ui-layout.tl_takeover_all_assistants_title"),
    );
    expect(dialog.querySelector('[data-inactive-choice="web:regular:position:mode_change"]')).not.toBeNull();

    // Preview counts change when toggling from Discard (default) to Keep inactive choices.
    const countsBefore = dialog.querySelector('[data-testid="uil-timeline-takeover-preview-counts"]')?.textContent;
    await act(async () => dialog.querySelector<HTMLInputElement>('[data-testid="uil-timeline-takeover-keep"]')!.click());
    const countsAfter = dialog.querySelector('[data-testid="uil-timeline-takeover-preview-counts"]')?.textContent;
    expect(countsAfter).not.toBe(countsBefore);

    // Confirm submits take_over_timeline first followed by set_timeline_position.
    await act(async () =>
      dialog.querySelector<HTMLButtonElement>('[data-testid="uil-timeline-takeover-confirm"]')!.click(),
    );
    await vi.waitFor(() => expect(patchCalls).toHaveLength(1));
    await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.timeline?.adopted).toBe(true));

    expect(patchCalls[0]!.operations).toEqual([
      {
        op: "take_over_timeline",
        revision: "r1",
        recommendation_digest: "timeline-recommendation-v2",
        keep_inactive_choices: true,
      },
      {
        op: "set_timeline_position",
        scope: "web:regular",
        class_id: "supervision",
        position: "outside",
      },
    ]);

    // After adoption under v2, legacy fold row is hidden in AutomationPage and process-blocks editor,
    // and main_background_folded is excluded from AssistantScopeBar settings copy dialog.
    await act(async () => root.render(<AutomationPage manager="layout-manager" onTriageModel={() => {}} />));
    await vi.waitFor(() => expect(host.querySelector('[data-settings-row="quiet-tasks"]')).not.toBeNull());
    expect(host.querySelector('[data-settings-row="background-folded"]')).toBeNull();

    await act(async () => root.render(<AssistantScopeBar assistantScoped />));
    await flush(8);
    const copyBtn = host.querySelector<HTMLButtonElement>('[data-testid="settings-copy-open"]');
    if (copyBtn) {
      await act(async () => copyBtn.click());
      await flush(8);
      expect(document.querySelector('[data-settings-copy-key="main_background_folded"]')).toBeNull();
    }

    await act(async () => root.render(<InterfaceLayoutPage />));
    await vi.waitFor(() => expect(host.querySelector('[data-deck-row="core/message.thinking-block"]')).not.toBeNull());
    expect(host.querySelector('[data-deck-row="core/message.background-activity"]')).toBeNull();
  }, 30_000);

  it("keeps legacy fold switch visible when ui_placements_timeline_v2 is absent", async () => {
    const snap = makeBaseSnapshot({ revision: "r1", adopted: true });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string) => {
        const url = new URL(input, window.location.origin);
        if (url.pathname === "/api/v1/navigation/placements") return Response.json(snap);
        if (url.pathname === "/api/v1/assistant") {
          return Response.json({
            manager: "layout-manager",
            main_tasks_quiet: true,
            main_background_folded: true,
          });
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_timeline_v1"],
      ui_placements_owner: OWNER,
    });
    await flush(10);

    await act(async () => root.render(<AutomationPage manager="layout-manager" onTriageModel={() => {}} />));
    await vi.waitFor(() => expect(host.querySelector('[data-settings-row="background-folded"]')).not.toBeNull());
  });

  it("hides bulk adopt banners and presets without ui_placements_plan_v1 while keeping single-item editing working", async () => {
    const headerRegion = uIPlacementRegionID("core/conversation.header");
    const tasksId = uIPlacementID("core/conversation.tasks");
    const shareId = uIPlacementID("core/conversation.share");
    const webRegular = uIPlacementScope("web:regular");
    const globalScope = uIPlacementScope("global");

    let currentSnap: PublicPlacements = {
      ...makeBaseSnapshot({ revision: "r-no-plan-1", withPresets: true }),
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("r-no-plan-1"),
        baseline: [
          {
            scope: globalScope,
            region_id: headerRegion,
            limit: 4,
            entries: [{ id: tasksId, visibility: "pinned", binding: { hosts: ["web"] } }],
          },
        ],
        overrides: [],
      },
      recommendation: {
        digest: "digest-no-plan",
        baseline: [
          {
            scope: globalScope,
            region_id: headerRegion,
            limit: 4,
            entries: [
              { id: tasksId, visibility: "pinned", binding: { hosts: ["web"] } },
              { id: shareId, visibility: "more", binding: { hosts: ["web"] } },
            ],
          },
        ],
        presets: [{ id: COMPACT_FOCUS_PRESET_ID, overrides: [] }],
      },
      effective: [
        {
          scope: webRegular,
          region_id: headerRegion,
          limit: 4,
          entries: [{ id: tasksId, visibility: "pinned", binding: { hosts: ["web"] } }],
        },
      ],
    };

    const patches: UIPlacementPatch[] = [];
    const planRequests: string[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = new URL(String(input), window.location.origin);
        if (url.pathname === "/api/v1/navigation/placements/plan") {
          planRequests.push(url.toString());
          return Response.json({ error: "unsupported" }, { status: 404 });
        }
        if (url.pathname === "/api/v1/navigation/placements") {
          if (init?.method === "PATCH") {
            const patch = JSON.parse(String(init.body)) as UIPlacementPatch;
            patches.push(patch);
            currentSnap = {
              ...currentSnap,
              layout: {
                ...currentSnap.layout,
                revision: uIPlacementRevision("r-no-plan-2"),
                overrides: [
                  {
                    scope: webRegular,
                    region_id: headerRegion,
                    entries: [{ id: tasksId, visibility: "more" }],
                  },
                ],
              },
              effective: [
                {
                  scope: webRegular,
                  region_id: headerRegion,
                  limit: 4,
                  entries: [{ id: tasksId, visibility: "more", binding: { hosts: ["web"] } }],
                },
              ],
            };
            return Response.json({ layout: currentSnap.layout });
          }
          return Response.json(currentSnap);
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1"],
      ui_placements_owner: OWNER,
    });
    await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.revision).toBe("r-no-plan-1"));
    expect(publicPlacementsCapabilities().planV1).toBe(false);

    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(12);

    // Without ui_placements_plan_v1: no /plan calls, no overall/region adopt banners, and no presets trigger.
    expect(planRequests).toHaveLength(0);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-region-adopt-banner"]')).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click());
    await flush(4);
    expect(host.querySelector('[data-testid="uil-preset-trigger"]')).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click());

    // Single-item editing still works normally.
    const moreBtn = host.querySelector<HTMLButtonElement>(
      `[data-vis-btn="${tasksId}:more"]`,
    );
    expect(moreBtn).not.toBeNull();
    await act(async () => moreBtn!.click());
    await flush(12);

    expect(patches).toHaveLength(1);
    expect(patches[0]!.operations).toEqual([
      {
        op: "set_visibility",
        target: { region_id: headerRegion, scope: webRegular, id: tasksId },
        visibility: "more",
      },
    ]);
  });

  it("keeps dismissed recommendations hidden when revision and plan_digest change but recommendation.digest stays the same, and resurfaces on a new recommendation.digest", async () => {
    const recPlanBase = PLAN_FIXTURES[0]!.expected.plan;
    let currentSnap = makeBaseSnapshot({ revision: "r-dismiss-1" });
    currentSnap.recommendation.digest = "rec-digest-stable";
    let currentPlan: UIPlacementPlan = {
      ...recPlanBase,
      revision: uIPlacementRevision("r-dismiss-1"),
      plan_digest: "plan-digest-rev-1",
    };

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string) => {
        const url = new URL(input, window.location.origin);
        if (url.pathname === "/api/v1/navigation/placements/plan") {
          return Response.json(currentPlan);
        }
        if (url.pathname === "/api/v1/navigation/placements") {
          return Response.json(currentSnap);
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_plan_v1"],
      ui_placements_owner: OWNER,
    });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await vi.waitFor(() =>
      expect(host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')).not.toBeNull(),
    );

    expect(
      host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')?.dataset.overallAdoptDigest,
    ).toBe("rec-digest-stable");

    // Dismiss recommendation banner.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-dismiss"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();

    // User edits an unrelated layout item: both layout.revision and plan_digest change, recommendation.digest does NOT.
    currentSnap = makeBaseSnapshot({ revision: "r-dismiss-2" });
    currentSnap.recommendation.digest = "rec-digest-stable";
    currentPlan = {
      ...recPlanBase,
      revision: uIPlacementRevision("r-dismiss-2"),
      plan_digest: "plan-digest-rev-2",
    };
    await act(async () => {
      MockSocket.last.push({ type: "ui_placements_changed", owner: OWNER });
    });
    await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.revision).toBe("r-dismiss-2"));
    await flush(12);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();

    // When the server publishes a newer recommendation.digest, the banner resurfaces.
    currentSnap = makeBaseSnapshot({ revision: "r-dismiss-3" });
    currentSnap.recommendation.digest = "rec-digest-next";
    currentPlan = {
      ...recPlanBase,
      revision: uIPlacementRevision("r-dismiss-3"),
      plan_digest: "plan-digest-rev-3",
    };
    await act(async () => {
      MockSocket.last.push({ type: "ui_placements_changed", owner: OWNER });
    });
    await vi.waitFor(() =>
      expect(
        host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')?.dataset.overallAdoptDigest,
      ).toBe("rec-digest-next"),
    );
  });

  it("mounts server-plan overall notice in toolbar, region adopt button in header, and skips /plan on shared scopes", async () => {
    const recPlan = PLAN_FIXTURES[0]!.expected.plan;
    const snap = makeBaseSnapshot({ revision: recPlan.revision });
    const planFetches: string[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string) => {
        const url = new URL(input, window.location.origin);
        if (url.pathname === "/api/v1/navigation/placements/plan") {
          planFetches.push(url.search);
          return Response.json(recPlan);
        }
        if (url.pathname === "/api/v1/navigation/placements") {
          return Response.json(snap);
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_plan_v1"],
      ui_placements_owner: OWNER,
    });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await vi.waitFor(() =>
      expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).not.toBeNull(),
    );

    // Overall notice sits inside the fixed toolbar notice slot, not above the canvas.
    // Unknown fixture entry core/agents.history-new is filtered out before counting.
    const toolbar = host.querySelector('[data-testid="uil-topbar-row-primary"]')!;
    const notice = host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')!;
    expect(toolbar.contains(notice)).toBe(true);
    expect(notice.dataset.overallAdoptTotal).toBe(String(recPlan.changes.length - 1));

    // Per-region adopt trigger sits in the fixed region header, not inside the region list body.
    const regionTrigger = host.querySelector<HTMLButtonElement>(
      '[data-feed-slot="core/agents.history-actions"] [data-adopt-trigger="core/agents.history-actions"]',
    );
    expect(regionTrigger).not.toBeNull();
    expect(regionTrigger?.closest(".uil-inspector-head")).not.toBeNull();
    expect(host.querySelector('[data-feed-slot="core/agents.history-actions"] .uil-inspector-body [data-adopt-trigger]')).toBeNull();

    // Switching editing scope to shared "global" skips GET /plan (server only accepts <host>:compact|regular)
    // and hides the server-plan preset trigger.
    const fetchesBeforeGlobal = planFetches.length;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-scope-value="global"]')!.click());
    await flush(10);
    expect(planFetches.length).toBe(fetchesBeforeGlobal);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click());
    await flush();
    expect(host.querySelector('[data-testid="uil-preset-trigger"]')).toBeNull();
  });

  it("filters unknown regions, controls, order IDs, and timeline classes from real server plans without leaking raw IDs or submitting them", async () => {
    registerModule({
      id: "voice",
      feature: "module:voice",
      title: () => "Voice",
      description: () => "",
      load: async () => ({}),
    });
    const webRegularExcerpt: UIPlacementPlan = {
      owner: OWNER,
      revision: uIPlacementRevision("r-filter-1"),
      scope: uIPlacementScope("web:regular"),
      source: { kind: "recommendation" },
      plan_digest: "plan-filter-web-1",
      changes: [
        // Known regions/controls from real server plan output:
        {
          key: "core/conversation.header::limit",
          region_id: uIPlacementRegionID("core/conversation.header"),
          leaf: "limit",
          write_scope: uIPlacementScope("web:regular"),
          target: { limit: 4 },
          state: "update",
        },
        {
          key: "core/composer.trailing-actions:module/voice/call:binding",
          region_id: uIPlacementRegionID("core/composer.trailing-actions"),
          id: uIPlacementID("module/voice/call"),
          leaf: "binding",
          write_scope: uIPlacementScope("web:regular"),
          target: { visibility: "pinned" },
          state: "new",
        },
        {
          key: "core/tasks.detail-toolbar:core/tasks.split:binding",
          region_id: uIPlacementRegionID("core/tasks.detail-toolbar"),
          id: uIPlacementID("core/tasks.split"),
          leaf: "binding",
          write_scope: uIPlacementScope("web:regular"),
          target: { visibility: "hidden" },
          state: "new",
        },
        // Mixed order change: includes unknown ID alongside known items -> kept, unknown ID omitted from rendered label.
        {
          key: "core/agents.history-actions::order",
          region_id: uIPlacementRegionID("core/agents.history-actions"),
          leaf: "order",
          write_scope: uIPlacementScope("web:regular"),
          current: {
            order: [
              uIPlacementID("core/agents.history-filter"),
              uIPlacementID("core/agents.unknown-order-item"),
              uIPlacementID("core/agents.history-refresh"),
            ],
          },
          target: {
            order: [
              uIPlacementID("core/agents.history-refresh"),
              uIPlacementID("core/agents.unknown-order-item"),
              uIPlacementID("core/agents.history-filter"),
            ],
          },
          state: "update",
        },
        // Order change with zero recognized displayable controls -> filtered out completely.
        {
          key: "core/conversation.header::order",
          region_id: uIPlacementRegionID("core/conversation.header"),
          leaf: "order",
          write_scope: uIPlacementScope("web:regular"),
          target: { order: [uIPlacementID("core/conversation.unknown-only")] },
          state: "update",
        },
        // Unknown regions from real server plan output (41 items in legacy empty-baseline upgrades, targeting hidden):
        {
          key: "core/conversation.header-actions:core/conversation.team:binding",
          region_id: uIPlacementRegionID("core/conversation.header-actions"),
          id: uIPlacementID("core/conversation.team"),
          leaf: "binding",
          write_scope: uIPlacementScope("web:regular"),
          target: { visibility: "hidden" },
          state: "new",
        },
        {
          key: "core/conversation.header-overflow:core/conversation.mark-read:binding",
          region_id: uIPlacementRegionID("core/conversation.header-overflow"),
          id: uIPlacementID("core/conversation.mark-read"),
          leaf: "binding",
          write_scope: uIPlacementScope("web:regular"),
          target: { visibility: "hidden" },
          state: "new",
        },
      ],
      timeline_changes: [
        {
          key: "timeline:unknown_future_class:position",
          class_id: "unknown_future_class" as UIPlacementPlan["timeline_changes"] extends (infer T)[] | undefined
            ? T extends { class_id: infer C }
              ? C
              : never
            : never,
          write_scope: uIPlacementScope("global"),
          current: "outside",
          target: "inside",
          state: "new",
        },
      ],
    };

    const iosCompactExcerpt: UIPlacementPlan = {
      owner: OWNER,
      revision: uIPlacementRevision("r-filter-1"),
      scope: uIPlacementScope("ios:compact"),
      source: { kind: "recommendation" },
      plan_digest: "plan-filter-ios-1",
      changes: [
        // Known in workbench catalog:
        {
          key: "core/conversation.header::limit",
          region_id: uIPlacementRegionID("core/conversation.header"),
          leaf: "limit",
          write_scope: uIPlacementScope("ios:compact"),
          target: { limit: 3 },
          state: "update",
        },
        {
          key: "core/composer.actions:module/voice/call:binding",
          region_id: uIPlacementRegionID("core/composer.actions"),
          id: uIPlacementID("module/voice/call"),
          leaf: "binding",
          write_scope: uIPlacementScope("ios:compact"),
          target: { visibility: "pinned" },
          state: "new",
        },
        {
          key: "core/agents.row-menu:core/agents.row-pin:binding",
          region_id: uIPlacementRegionID("core/agents.row-menu"),
          id: uIPlacementID("core/agents.row-pin"),
          leaf: "binding",
          write_scope: uIPlacementScope("ios:compact"),
          target: { visibility: "more" },
          state: "new",
        },
        // Unknown mobile-only controls from real ios:compact server plan:
        {
          key: "core/message.footer:core/message.select-messages:binding",
          region_id: uIPlacementRegionID("core/message.footer"),
          id: uIPlacementID("core/message.select-messages"),
          leaf: "binding",
          write_scope: uIPlacementScope("ios:compact"),
          target: { visibility: "more" },
          state: "new",
        },
        {
          key: "core/composer.actions:core/composer.camera:binding",
          region_id: uIPlacementRegionID("core/composer.actions"),
          id: uIPlacementID("core/composer.camera"),
          leaf: "binding",
          write_scope: uIPlacementScope("ios:compact"),
          target: { visibility: "more" },
          state: "new",
        },
        {
          key: "core/composer.actions:module/glasses/photo:binding",
          region_id: uIPlacementRegionID("core/composer.actions"),
          id: uIPlacementID("module/glasses/photo"),
          leaf: "binding",
          write_scope: uIPlacementScope("ios:compact"),
          target: { visibility: "more" },
          state: "new",
        },
      ],
    };

    const unknownOnlyPlan: UIPlacementPlan = {
      owner: OWNER,
      revision: uIPlacementRevision("r-filter-2"),
      scope: uIPlacementScope("web:regular"),
      source: { kind: "recommendation" },
      plan_digest: "plan-unknown-only",
      changes: [
        {
          key: "core/conversation.header-actions:core/conversation.team:binding",
          region_id: uIPlacementRegionID("core/conversation.header-actions"),
          id: uIPlacementID("core/conversation.team"),
          leaf: "binding",
          write_scope: uIPlacementScope("web:regular"),
          target: { visibility: "hidden" },
          state: "new",
        },
      ],
    };

    let currentSnap = makeBaseSnapshot({ revision: "r-filter-1" });
    let useUnknownOnly = false;
    const patchCalls: UIPlacementPatch[] = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, window.location.origin);
        const method = init?.method ?? "GET";
        if (url.pathname === "/api/v1/navigation/placements/plan") {
          const scope = url.searchParams.get("scope");
          if (scope === "ios:compact") return Response.json(iosCompactExcerpt);
          return Response.json(useUnknownOnly ? unknownOnlyPlan : webRegularExcerpt);
        }
        if (url.pathname === "/api/v1/navigation/placements") {
          if (method === "GET") return Response.json(currentSnap);
          if (method === "PATCH") {
            const patch = JSON.parse(String(init?.body)) as UIPlacementPatch;
            patchCalls.push(patch);
            return Response.json({ layout: currentSnap.layout });
          }
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_plan_v1"],
      ui_placements_owner: OWNER,
    });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await vi.waitFor(() =>
      expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).not.toBeNull(),
    );

    // 1. web:regular excerpt: only the 4 recognized items count and display; zero raw core/ or module/ IDs.
    expect(
      host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')?.dataset.overallAdoptTotal,
    ).toBe("4");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-trigger"]')!.click());
    await flush();

    const webDialog = document.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-dialog"]')!;
    expect(webDialog.textContent).not.toMatch(/\b(?:core|module)\//);
    const webCheckboxes = [...webDialog.querySelectorAll<HTMLInputElement>("[data-overall-adopt-checkbox]")];
    expect(webCheckboxes).toHaveLength(4);
    expect(webCheckboxes.every((cb) => cb.checked)).toBe(true);

    // Submitting apply_plan omits unknown regions, unknown-only order, and unknown timeline class;
    // HTTP 200 with unchanged revision (server no-op) is accepted as saved (dialog closes, no error).
    await act(async () => webDialog.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-confirm"]')!.click());
    await vi.waitFor(() => expect(document.querySelector('[data-testid="uil-overall-adopt-dialog"]')).toBeNull());
    expect(patchCalls).toHaveLength(1);
    expect(patchCalls[0]!.operations[0]).toEqual({
      op: "apply_plan",
      revision: "r-filter-1",
      plan_digest: "plan-filter-web-1",
      scope: "web:regular",
      source: { kind: "recommendation" },
      selected: [
        "core/conversation.header::limit",
        "core/composer.trailing-actions:module/voice/call:binding",
        "core/tasks.detail-toolbar:core/tasks.split:binding",
        "core/agents.history-actions::order",
      ],
    });
    expect(host.querySelector('[data-testid="uil-conflict-banner"]')).toBeNull();

    // 2. Switch to ios:compact: only the 3 recognized items display and submit; zero raw core/ or module/ IDs.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-scope-value="ios:compact"]')!.click());
    await vi.waitFor(() =>
      expect(
        host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')?.dataset.overallAdoptScope,
      ).toBe("ios:compact"),
    );
    expect(
      host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')?.dataset.overallAdoptTotal,
    ).toBe("3");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-trigger"]')!.click());
    await flush();

    const iosDialog = document.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-dialog"]')!;
    expect(iosDialog.textContent).not.toMatch(/\b(?:core|module)\//);
    await act(async () => iosDialog.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-confirm"]')!.click());
    await vi.waitFor(() => expect(patchCalls).toHaveLength(2));
    expect(patchCalls[1]!.operations[0]).toEqual({
      op: "apply_plan",
      revision: "r-filter-1",
      plan_digest: "plan-filter-ios-1",
      scope: "ios:compact",
      source: { kind: "recommendation" },
      selected: [
        "core/conversation.header::limit",
        "core/composer.actions:module/voice/call:binding",
        "core/agents.row-menu:core/agents.row-pin:binding",
      ],
    });

    // 3. When a plan has only unknown regions/controls, both overall banner and region triggers stay hidden.
    useUnknownOnly = true;
    currentSnap = makeBaseSnapshot({ revision: "r-filter-2" });
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-scope-value="web:regular"]')!.click());
    await flush(12);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-region-adopt-trigger"]')).toBeNull();
  }, 30_000);

  it("never shows another device's plan after switching scope, shows loadError when new scope fails, and keeps same-scope banner steady on revision refresh", async () => {
    const webPlan: UIPlacementPlan = {
      owner: OWNER,
      revision: uIPlacementRevision("r-sw-1"),
      scope: uIPlacementScope("web:regular"),
      source: { kind: "recommendation" },
      plan_digest: "plan-sw-web-1",
      changes: [
        {
          key: "core/conversation.header::limit",
          region_id: uIPlacementRegionID("core/conversation.header"),
          leaf: "limit",
          write_scope: uIPlacementScope("web:regular"),
          target: { limit: 4 },
          state: "update",
        },
      ],
    };
    const webPresetPlan: UIPlacementPlan = {
      owner: OWNER,
      revision: uIPlacementRevision("r-sw-1"),
      scope: uIPlacementScope("web:regular"),
      source: { kind: "preset", preset_id: uIPlacementPresetID("compact_focus") },
      plan_digest: "plan-sw-preset-web-1",
      changes: [
        {
          key: "core/conversation.header::limit",
          region_id: uIPlacementRegionID("core/conversation.header"),
          leaf: "limit",
          write_scope: uIPlacementScope("web:regular"),
          target: { limit: 3 },
          state: "update",
        },
      ],
    };

    let currentSnap = makeBaseSnapshot({ revision: "r-sw-1", withPresets: true });
    let holdWebRec = false;
    const webRecGate: { release: (() => void) | null } = { release: null };
    let holdIosRec = false;
    const iosRecGate: { release: (() => void) | null } = { release: null };
    let failIosPreset = false;

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string) => {
        const url = new URL(input, window.location.origin);
        if (url.pathname === "/api/v1/navigation/placements/plan") {
          const scope = url.searchParams.get("scope");
          const source = url.searchParams.get("source");
          if (scope === "ios:compact" && source === "preset" && failIosPreset) {
            return Response.json({ error: "unavailable" }, { status: 503 });
          }
          if (scope === "ios:compact" && source === "recommendation") {
            if (holdIosRec) {
              await new Promise<void>((resolve) => {
                iosRecGate.release = resolve;
              });
            }
            return Response.json({ error: "unavailable" }, { status: 503 });
          }
          if (scope === "web:regular" && source === "preset") {
            return Response.json(webPresetPlan);
          }
          if (holdWebRec) {
            await new Promise<void>((resolve) => {
              webRecGate.release = resolve;
            });
          }
          return Response.json({ ...webPlan, revision: currentSnap.layout.revision, plan_digest: `plan-${currentSnap.layout.revision}` });
        }
        if (url.pathname === "/api/v1/navigation/placements") {
          return Response.json(currentSnap);
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_plan_v1"],
      ui_placements_owner: OWNER,
    });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await vi.waitFor(() =>
      expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).not.toBeNull(),
    );

    // 1. Same scope, revision changes while refreshed plan is in-flight -> banner stays visible without flickering.
    holdWebRec = true;
    currentSnap = makeBaseSnapshot({ revision: "r-sw-2", withPresets: true });
    await act(async () => {
      MockSocket.last.push({ type: "ui_placements_changed", owner: OWNER });
    });
    await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.revision).toBe("r-sw-2"));
    expect(host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')?.dataset.overallAdoptScope).toBe(
      "web:regular",
    );
    webRecGate.release?.();
    holdWebRec = false;
    await flush(8);

    // 2. Load web:regular preset plan, close it, then switch scope to ios:compact while ios plan is pending/failing.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-preset-trigger"]')!.click());
    await vi.waitFor(() =>
      expect(document.querySelector<HTMLElement>('[data-testid="uil-preset-dialog"]')?.dataset.presetScope).toBe(
        "web:regular",
      ),
    );
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="uil-preset-cancel"]')!.click());
    await flush();

    holdIosRec = true;
    failIosPreset = true;
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-scope-value="ios:compact"]')!.click());
    await flush();

    // Immediately while ios:compact plan is in-flight, web:regular banner & region trigger must be gone.
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-region-adopt-trigger"]')).toBeNull();

    // Even after ios:compact recommendation fails, web:regular plan does not reappear.
    iosRecGate.release?.();
    await flush(8);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();

    // Opening preset on ios:compact when fetch fails displays loadError (never stale web:regular preset).
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-preset-trigger"]')!.click());
    await vi.waitFor(() =>
      expect(document.querySelector('[data-testid="uil-preset-load-error"]')).not.toBeNull(),
    );
    expect(document.querySelector('[data-preset-region]')).toBeNull();
  }, 30_000);

  it("rejects mismatched plan scope/preset_id in fetchPublicUIPlacementPlan and treats no-op apply_plan 200 as saved while keeping non-plan unchanged revision as outcome_unknown", async () => {
    const snap = makeBaseSnapshot({ revision: "r-noop-1" });
    let planOverride: Partial<UIPlacementPlan> = {};

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, window.location.origin);
        if (url.pathname === "/api/v1/navigation/placements/plan") {
          return Response.json({
            owner: OWNER,
            revision: "r-noop-1",
            scope: "web:regular",
            source: { kind: "preset", preset_id: "compact_focus" },
            plan_digest: "dig-1",
            changes: [],
            ...planOverride,
          });
        }
        if (url.pathname === "/api/v1/navigation/placements") {
          if (init?.method === "PATCH") {
            // Unchanged revision receipt (server no-op on apply_plan; invalid/unknown outcome for other ops).
            return Response.json({ layout: snap.layout });
          }
          return Response.json(snap);
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE, "ui_placements_entry_presentation_v1", "ui_placements_plan_v1"],
      ui_placements_owner: OWNER,
    });
    await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.revision).toBe("r-noop-1"));

    // Mismatched scope is rejected.
    planOverride = { scope: uIPlacementScope("ios:compact") };
    await expect(
      fetchPublicUIPlacementPlan({
        scope: uIPlacementScope("web:regular"),
        source: { kind: "preset", preset_id: uIPlacementPresetID("compact_focus") },
      }),
    ).rejects.toThrow(/Invalid public UI placement plan response/);

    // Mismatched preset_id is rejected.
    planOverride = {
      scope: uIPlacementScope("web:regular"),
      source: { kind: "preset", preset_id: uIPlacementPresetID("other_preset") },
    };
    await expect(
      fetchPublicUIPlacementPlan({
        scope: uIPlacementScope("web:regular"),
        source: { kind: "preset", preset_id: uIPlacementPresetID("compact_focus") },
      }),
    ).rejects.toThrow(/Invalid public UI placement plan response/);

    // No-op singleton apply_plan with unchanged revision resolves saved.
    const applyRes = await patchPublicUIPlacements({
      base: publicPlacementsSnapshot(),
      formFactor: "regular",
      scope: uIPlacementScope("web:regular"),
      operations: [
        {
          op: "apply_plan",
          revision: uIPlacementRevision("r-noop-1"),
          plan_digest: "dig-1",
          scope: uIPlacementScope("web:regular"),
          source: { kind: "recommendation" },
          selected: ["core/conversation.header::limit"],
        },
      ],
    });
    expect(applyRes).toEqual({ status: "saved", revision: "r-noop-1" });

    // Non-apply_plan op with unchanged revision still resolves outcome_unknown.
    const editRes = await patchPublicUIPlacements({
      base: publicPlacementsSnapshot(),
      formFactor: "regular",
      scope: uIPlacementScope("web:regular"),
      operations: [
        {
          op: "set_limit",
          target: { region_id: uIPlacementRegionID("core/conversation.header") },
          limit: 3,
        },
      ],
    });
    expect(editRes).toMatchObject({ status: "conflict", reason: "outcome_unknown" });
  });

  it("keeps main_background_folded checked by default in SettingsCopyDialog under timeline_v2 before takeover, and hides/omits it after takeover", async () => {
    let currentSnap = makeBaseSnapshot({ revision: "r-copy-1", adopted: false });
    const previewPayloads: Array<{ keys: string[] }> = [];

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, window.location.origin);
        if (url.pathname === "/api/v1/navigation/placements") return Response.json(currentSnap);
        if (url.pathname === "/api/v1/assistant/settings/copy/preview") {
          const body = JSON.parse(String(init?.body)) as { keys: string[] };
          previewPayloads.push(body);
          return Response.json({
            source: "layout-manager",
            source_revision: "s1",
            source_values: body.keys.map((key) => ({ key, value: true })),
            targets: [{ manager: "second-manager", status: "ok", revision: "t1", changed_keys: body.keys }],
          });
        }
        return Response.json({});
      }),
    );

    connect();
    MockSocket.last.onopen?.();
    MockSocket.last.push({
      type: "hello",
      default_manager: "layout-manager",
      managers: [
        { id: "layout-manager", name: "Main", online: true },
        { id: "second-manager", name: "Helper", online: true },
      ],
      features: [
        UI_PLACEMENTS_FEATURE,
        "ui_placements_entry_presentation_v1",
        "ui_placements_timeline_v1",
        "ui_placements_timeline_v2",
      ],
      ui_placements_owner: OWNER,
    });
    await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.revision).toBe("r-copy-1"));

    // Before takeover (v2 present, adopted=false): main_background_folded is visible, checked by default, and sent in preview.
    setRoster({
      default: "layout-manager",
      managers: [
        { id: "layout-manager", name: "Main", online: true, default: true },
        { id: "second-manager", name: "Helper", online: true },
      ],
    });
    await act(async () => root.render(<AssistantScopeBar assistantScoped />));
    await flush(6);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="settings-copy-open"]')!.click());
    await vi.waitFor(() => expect(previewPayloads.length).toBeGreaterThanOrEqual(1));
    const foldCheckboxBefore = document.querySelector<HTMLInputElement>(
      '[data-settings-copy-key="main_background_folded"] input[type="checkbox"]',
    );
    expect(foldCheckboxBefore).not.toBeNull();
    expect(foldCheckboxBefore?.checked).toBe(true);
    expect(previewPayloads[0]!.keys).toContain("main_background_folded");

    // Once timeline is taken over (adopted=true): main_background_folded disappears and is excluded from preview/apply keys.
    currentSnap = makeBaseSnapshot({ revision: "r-copy-2", adopted: true });
    await act(async () => {
      MockSocket.last.push({ type: "ui_placements_changed", owner: OWNER });
    });
    await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.timeline?.adopted).toBe(true));
    await vi.waitFor(() =>
      expect(document.querySelector('[data-settings-copy-key="main_background_folded"]')).toBeNull(),
    );
    await vi.waitFor(() =>
      expect(previewPayloads.at(-1)?.keys).not.toContain("main_background_folded"),
    );
  });

  it("ships all new plan and timeline-takeover strings across en, zh-Hans, and ja", () => {
    const en = JSON.parse(readFileSync(resolve(process.cwd(), "src/i18n/locales/en/settings-ui-layout.json"), "utf8"));
    const zh = JSON.parse(readFileSync(resolve(process.cwd(), "src/i18n/locales/zh-Hans/settings-ui-layout.json"), "utf8"));
    const ja = JSON.parse(readFileSync(resolve(process.cwd(), "src/i18n/locales/ja/settings-ui-layout.json"), "utf8"));

    const sharedKeys = [
      "plan_adopt_recommended_order",
      "plan_already_up_to_date",
      "plan_dormant_selected_notice_other",
      "plan_expired_refreshed",
      "plan_field_timeline_position",
      "plan_group_dormant",
      "plan_load_failed",
      "plan_loading",
      "plan_order_summary",
      "plan_outcome_unknown",
      "plan_payload_too_large",
      "plan_retry_btn",
      "plan_state_dormant_badge",
      "plan_state_dormant_impact",
      "plan_state_overrides_impact",
      "tl_takeover_all_assistants_desc",
      "tl_takeover_all_assistants_title",
      "tl_takeover_already_adopted",
      "tl_takeover_choice_aria",
      "tl_takeover_confirm_btn",
      "tl_takeover_conflict_refreshed",
      "tl_takeover_discard_desc",
      "tl_takeover_discard_label",
      "tl_takeover_done",
      "tl_takeover_footer_scope",
      "tl_takeover_inactive_desc",
      "tl_takeover_inactive_heading",
      "tl_takeover_keep_desc",
      "tl_takeover_keep_label",
      "tl_takeover_pending_heading",
      "tl_takeover_preview_heading",
      "tl_takeover_reassurance",
      "tl_takeover_scene_hint",
      "tl_takeover_title",
      "tl_takeover_trigger_btn",
    ];

    expect(typeof en.plan_dormant_selected_notice_one).toBe("string");
    for (const key of sharedKeys) {
      expect(en[key], `en.${key}`).toBeTruthy();
      expect(zh[key], `zh-Hans.${key}`).toBeTruthy();
      expect(ja[key], `ja.${key}`).toBeTruthy();
    }
  });
});
