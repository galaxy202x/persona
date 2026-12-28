// @vitest-environment jsdom
// Direction OKR board tests: judgment-first layout, guidance, rollover, controls, empty and collection states.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import zhTaskWorkspace from "../locales/zh-Hans/task-workspace.json";
import jaTaskWorkspace from "../locales/ja/task-workspace.json";
import { TaskWorkspaceCanvas } from "../TaskWorkspaceCanvas";
import type { OkrBoard, OkrGuidanceStatus } from "../api";
import { DirectionOkrSection } from "./DirectionOkrSection";
import { DirectionOkrSlot } from "./DirectionOkrSlot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  const desc = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!;
  desc.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

const NOW_ISO = new Date().toISOString();

const SCENARIO_A_BOARD: OkrBoard = {
  direction_id: "dir_refactor",
  tenure_id: "tenure_1",
  controls: {
    ui_visible: true,
    target_accepted: true,
    collection_authorized: true,
    alerts_subscribed: true,
  },
  controls_revision: 3,
  cycle: {
    cycle: {
      id: "cycle_f6",
      direction_id: "dir_refactor",
      tenure_id: "tenure_1",
      title: "Wave F6 · Core Slimming",
      objective: "Extract business logic from root packages into domain slices",
      phase: "tracking",
      period_start: "2026-11-01T00:00:00Z",
      period_end: "2026-12-31T00:00:00Z",
      status: "active",
      revision: 2,
    },
    metrics: [
      {
        id: "m_loc",
        direction_id: "dir_refactor",
        title: "Production LOC",
        unit: "LOC",
        direction: "lower_is_better",
        baseline: 48200,
        target: 26500,
        definition_version: "v1",
      },
    ],
    revision: 2,
    updated_at: NOW_ISO,
  },
  metrics: [
    {
      metric: {
        id: "m_loc",
        direction_id: "dir_refactor",
        title: "Production LOC",
        unit: "LOC",
        direction: "lower_is_better",
        baseline: 48200,
        target: 26500,
        definition_version: "v1",
      },
      primary_series_id: "s_main",
      series: [
        {
          series: {
            id: "s_main",
            metric_id: "m_loc",
            env_fingerprint: "ci-linux-amd64",
            role: "primary",
            baseline_observation_id: "obs_0",
          },
          baseline: 48200,
          current: 29400,
          net_change: -18800,
          change_rate: -0.39,
          measurement_trust: "trusted",
          target_status: "not_achieved",
          baseline_observation_id: "obs_0",
          current_observation_id: "obs_3",
          last_measured_at: NOW_ISO,
          freshness_state: "fresh",
          collection_state: "active",
          recent_entries: [
            {
              id: "e1",
              from_obs_id: "obs_0",
              to_obs_id: "obs_1",
              delta: -12000,
              to_measured_at: NOW_ISO,
            },
            {
              id: "e2",
              from_obs_id: "obs_1",
              to_obs_id: "obs_2",
              delta: 2300,
              to_measured_at: NOW_ISO,
            },
            {
              id: "e3",
              from_obs_id: "obs_2",
              to_obs_id: "obs_3",
              delta: -9100,
              to_measured_at: NOW_ISO,
            },
          ],
          updated_at: NOW_ISO,
        },
      ],
    },
  ],
};

function makeGuidance(board: OkrBoard, overrides: Partial<OkrGuidanceStatus> = {}): OkrGuidanceStatus {
  return {
    direction_id: board.direction_id,
    tenure_id: board.tenure_id,
    state: "tracking",
    revision: 1,
    muted: false,
    can_propose: true,
    can_decide: false,
    readiness: {
      ready: true,
      delivery_evidence: true,
      baseline_evidence: true,
      missing: [],
      checked_at: NOW_ISO,
    },
    review: {
      cycle_id: board.cycle?.cycle.id,
      ready: false,
      achieved: false,
      metrics: [],
      checked_at: NOW_ISO,
    },
    summary: { ...board, generated_at: NOW_ISO },
    ...overrides,
  };
}

describe("DirectionOkrSection", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeAll(async () => {
    await initI18n("en", {
      en: async () => ({
        default: Object.fromEntries(
          Object.entries(enTaskWorkspace).map(([k, v]) => [`task-workspace.${k}`, v]),
        ),
        fallbacks: {},
      }),
    });
  });

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.restoreAllMocks();
  });

  it("handles proactive proposal 4-way decision choices and 4-way independent permission switches", async () => {
    const emptyBoard: OkrBoard = {
      direction_id: "dir_prop",
      tenure_id: "tenure_1",
      controls: {
        ui_visible: true,
        target_accepted: false,
        collection_authorized: true,
        alerts_subscribed: false,
      },
      controls_revision: 4,
      metrics: [],
    };
    const guidanceWithProposal = makeGuidance(emptyBoard, {
      state: "proposed",
      can_decide: true,
      proposal: {
        id: "prop_1",
        kind: "initial_draft",
        status: "proposed",
        revision: 2,
        evidence_fingerprint: "fp_abc",
        evidence_refs: ["report/loc-2026-12"],
        evidence_summary: "Found 48,200 production LOC with clear extraction boundaries.",
        expires_at: new Date(Date.now() + 7 * 86400 * 1000).toISOString(),
        created_at: NOW_ISO,
        updated_at: NOW_ISO,
        draft: {
          id: "c_draft",
          direction_id: "dir_prop",
          tenure_id: "tenure_1",
          title: "Wave F6 Draft",
          phase: "planning",
          period_start: NOW_ISO,
          period_end: NOW_ISO,
          status: "draft",
          metrics: [
            {
              id: "m1",
              direction_id: "dir_prop",
              title: "Production LOC",
              unit: "LOC",
              direction: "lower_is_better",
              baseline: 48200,
              target: 26500,
              definition_version: "v1",
            },
          ],
        },
      },
    });

    const calls: Array<{ url: string; method: string; body: Record<string, unknown> | null }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : null;
      calls.push({ url, method, body });
      if (url.includes("/controls") && method === "PUT") {
        emptyBoard.controls = { ...emptyBoard.controls, collection_authorized: false };
        emptyBoard.controls_revision = 5;
        emptyBoard.collection_binding = { state: "off" };
        return json({
          direction_id: "dir_prop",
          tenure_id: "tenure_1",
          ui_visible: true,
          target_accepted: false,
          collection_authorized: false,
          alerts_subscribed: false,
          revision: 5,
        });
      }
      if (url.includes("/proposals/prop_1/decide")) {
        return json({
          direction_id: "dir_prop",
          tenure_id: "tenure_1",
          proposal_id: "prop_1",
          proposal_revision: 2,
          decision: body?.decision ?? "accept",
          state: "tracking",
          guidance_revision: 3,
        });
      }
      if (url.includes("/guidance")) return json(guidanceWithProposal);
      return json(emptyBoard);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_prop" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    // Verify all 4 proposal actions are present
    expect(host.querySelector('[data-testid="tw-okr-decide-accept"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-decide-adjust"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-decide-snooze"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-decide-mute"]')).not.toBeNull();

    // Test Adjust flow with feedback
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]')!.click();
    });
    const adjustInput = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]')!;
    await act(async () => {
      setInputValue(adjustInput, "Target 28,000 LOC instead");
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]')!.click();
    });
    await flush();

    const adjustCall = calls.find((c) => c.url.includes("/proposals/prop_1/decide"));
    expect(adjustCall?.body).toMatchObject({
      decision: "adjust",
      expected_version: 2,
      feedback: "Target 28,000 LOC instead",
    });

    // Test 4-way independent controls: toggling collection_authorized patches ONLY that field
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-controls-trigger"]')!.click();
    });
    const collectionSwitch = host.querySelector<HTMLButtonElement>(
      '[data-testid="tw-okr-control-collection_authorized"] button[role="switch"]',
    )!;
    await act(async () => {
      collectionSwitch.click();
    });
    await flush();

    const controlCall = calls.find((c) => c.url.includes("/controls") && c.method === "PUT");
    expect(controlCall?.body).toEqual({
      direction_id: "dir_prop",
      tenure_id: "tenure_1",
      expected_revision: 4,
      collection_authorized: false,
    });
    expect(controlCall?.body).not.toHaveProperty("ui_visible");
    expect(controlCall?.body).not.toHaveProperty("target_accepted");
    expect(controlCall?.body).not.toHaveProperty("alerts_subscribed");
    const controlIndex = calls.findIndex((c) => c.url.includes("/controls") && c.method === "PUT");
    const reload = calls.slice(controlIndex + 1);
    expect(reload.some((c) => c.url.split("?")[0]?.endsWith("/okr/directions/dir_prop"))).toBe(true);
    expect(reload.some((c) => c.url.includes("/guidance"))).toBe(true);
    expect(reload.every((c) => c.method === "GET")).toBe(true);
  });

  it("renders a restrained one-line empty state when no cycle/proposal exists and degrades silently on 503", async () => {
    const emptyBoard: OkrBoard = {
      direction_id: "dir_empty",
      tenure_id: "tenure_1",
      controls: { ui_visible: true, target_accepted: false, collection_authorized: false, alerts_subscribed: false },
      controls_revision: 0,
      metrics: [],
    };
    const mutedGuidance = makeGuidance(emptyBoard, { state: "muted", muted: true });

    let mode: "muted" | "unavailable" = "muted";
    const calls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      calls.push(url);
      if (mode === "unavailable") {
        return json({ code: "storage_unavailable", message: "Records disabled" }, 503);
      }
      if (url.includes("/guidance/unmute")) {
        return json({ decision: "unmute", state: "silent_observing", guidance_revision: 2 });
      }
      if (url.includes("/guidance")) return json(mutedGuidance);
      return json(emptyBoard);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_empty" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-empty-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-section"]')).toBeNull();

    // Unmute button invokes /guidance/unmute
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-unmute-btn"]')!.click();
    });
    await flush();
    expect(calls.some((u) => u.includes("/guidance/unmute"))).toBe(true);

    // 503 storage_unavailable degrades completely silently (null render)
    mode = "unavailable";
    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_empty" owner="o1" canWrite refreshTick={1} />);
    });
    await flush();
    expect(host.innerHTML).toBe("");
  });

  it("places OKR section strictly below urgent write conflicts & pending decisions and above active tasks", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/okr/directions/dir_refactor/guidance")) return json(makeGuidance(SCENARIO_A_BOARD));
      if (url.includes("/okr/directions/dir_refactor")) return json(SCENARIO_A_BOARD);
      return json({}, 404);
    });

    await act(async () => {
      root.render(
        <TaskWorkspaceCanvas
          manager="assistant"
          owner="o1"
          canWrite
          loading={false}
          board={{
            status_groups: [
              {
                key: "in_progress",
                total_count: 1,
                visible_count: 1,
                entries: [{ todo_id: "t1" as never }],
              },
            ],
            direction_groups: [
              {
                direction_id: "dir_refactor" as never,
                label: "Core Slimming",
                counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 2, total: 4 },
                todo_ids: ["t1" as never],
              },
            ],
            project_groups: [],
            pending_decisions: [
              {
                todo_id: "t1" as never,
                ask_id: "ask_1" as never,
                asked_at: NOW_ISO,
                ask: { verdict: "Confirm schema cutover", asked_at: NOW_ISO },
              },
            ],
            counts: {
              needs_you: 1,
              can_wait: 0,
              in_progress: 1,
              pending_review: 0,
              waiting: 0,
              todo: 0,
              someday: 0,
              done: 2,
              cancelled: 0,
              open_total: 1,
            },
            sidebar_tree: {
              directions: [],
              done_total: 2,
              cancelled_total: 0,
            } as never,
          }}
          directionHistory={null}
          onShowDirectionHistory={() => {}}
          activeTab="overview"
          onSelectTab={() => {}}
          directionFilter="dir_refactor"
          directionLabel="Core Slimming"
          onSelectDirection={() => {}}
          scopedTaskIds={new Set(["t1"])}
          scopedConflicts={[
            {
              task_a: "t1",
              task_b: "t2",
              repo_key: "org/repo",
              layer: "static",
              action: "serialize",
            },
          ]}
          conflictsLoading={false}
          conflictsError={null}
          pendingDecisionCount={1}
          mergeTrainCount={0}
          refreshTick={0}
          taskById={new Map()}
          hydratedTitles={{}}
          directionByTask={new Map()}
          directionOptions={[]}
          workspaceTaskOptions={[]}
          resolveTitle={(id) => `Task ${id}`}
          onSelectTask={() => {}}
          onRefresh={() => {}}
          onRefreshConflicts={() => {}}
          onDecisionCountChange={() => {}}
          onMergeTrainCountChange={() => {}}
        />,
      );
    });
    await flush();

    const conflictBanner = host.querySelector('[data-testid="tw-board-conflict-banner"]')!;
    const decisionsSection = host.querySelector('[data-testid="tw-overview-decisions"]')!;
    const okrSection = host.querySelector('[data-testid="tw-okr-section"]')!;
    const tasksSection = host.querySelector('[data-testid="tw-overview-tasks"]')!;

    expect(conflictBanner).not.toBeNull();
    expect(decisionsSection).not.toBeNull();
    expect(okrSection).not.toBeNull();
    expect(tasksSection).not.toBeNull();

    // Verify exact vertical hierarchy: conflicts -> decisions -> OKR -> active tasks
    expect(conflictBanner.compareDocumentPosition(decisionsSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(decisionsSection.compareDocumentPosition(okrSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(okrSection.compareDocumentPosition(tasksSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(okrSection.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });

  it("mounts DirectionOkrSlot with placement attribute by default", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(SCENARIO_A_BOARD));
      return json(SCENARIO_A_BOARD);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSlot directionId="dir_refactor" owner="o1" canWrite refreshTick={0} />,
      );
    });
    await flush();

    const section = host.querySelector('[data-testid="tw-okr-section"]');
    expect(section?.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });

  it("supports end-of-cycle rollover actions when review is achieved and compact restore when ui_visible is false", async () => {
    const achievedBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      controls: { ...SCENARIO_A_BOARD.controls, ui_visible: true },
    };
    const achievedGuidance = makeGuidance(achievedBoard, {
      review: {
        cycle_id: "cycle_f6",
        ready: true,
        achieved: true,
        metrics: [
          { metric_id: "m_loc", achieved: true, target_status: "achieved", measurement_trust: "trusted" },
        ],
        checked_at: NOW_ISO,
      },
    });
    const calls: Array<{ url: string; body: Record<string, unknown> | null }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = String(input);
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : null;
      calls.push({ url, body });
      if (url.includes("/cycles/cycle_f6/rollover")) {
        return json({
          direction_id: "dir_refactor",
          tenure_id: "tenure_1",
          action: body?.action,
          review: achievedGuidance.review,
        });
      }
      if (url.includes("/guidance")) return json(achievedGuidance);
      return json(achievedBoard);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_refactor" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-rollover-card"]')).not.toBeNull();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-rollover-archive-only"]')!.click();
    });
    await flush();

    const rolloverCall = calls.find((c) => c.url.includes("/cycles/cycle_f6/rollover"));
    expect(rolloverCall?.body).toMatchObject({
      action: "archive_only",
      expected_revision: 2,
      review_confirmed: true,
    });

    // When ui_visible is false, only a minimal one-line restore bar renders
    const hiddenBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      controls: { ...SCENARIO_A_BOARD.controls, ui_visible: false },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(hiddenBoard));
      return json(hiddenBoard);
    });
    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_refactor" owner="o1" canWrite refreshTick={1} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-hidden-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-section"]')).toBeNull();
  });

  it("keeps the collection action hidden by default and absent on old servers", async () => {
    const boundBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      collection_binding: { state: "bound", manual_allowed: true, last_measured_at: NOW_ISO },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(boundBoard));
      return json(boundBoard);
    });

    // Default: no opt-in placement, so the post-upgrade board is unchanged.
    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_refactor" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-collection-panel"]')).toBeNull();

    // Opt-in enabled, but an older hub does not publish collection_binding.
    const oldBoard: OkrBoard = { ...SCENARIO_A_BOARD, collection_binding: undefined };
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(oldBoard));
      return json(oldBoard);
    });
    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_refactor"
          owner="o1"
          canWrite
          refreshTick={1}
          collectionVisible
          collectionPlacement="module/task-workspace/direction-okr-collection"
        />,
      );
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-collection-panel"]')).toBeNull();
  });

  it("shows collection status and the empty measurement state only when opted in", async () => {
    const unmeasuredBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      collection_binding: { state: "bound", manual_allowed: true },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/guidance")) return json(makeGuidance(unmeasuredBoard));
      return json(unmeasuredBoard);
    });
    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_refactor"
          owner="o1"
          canWrite
          refreshTick={0}
          collectionVisible
          collectionPlacement="module/task-workspace/direction-okr-collection"
        />,
      );
    });
    await flush();

    const panel = host.querySelector('[data-testid="tw-okr-collection-panel"]');
    expect(panel?.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr-collection");
    expect(panel?.textContent).toContain("No measurement recorded yet.");
    expect(host.querySelector('[data-testid="tw-okr-collection-run"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-collection-measured"]')).toBeNull();
  });

  it("runs a manual measurement with a client identity and reloads the board", async () => {
    const boundBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      collection_binding: { state: "bound", manual_allowed: true },
    };
    const calls: Array<{ url: string; init?: RequestInit }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = String(input);
      calls.push({ url, init });
      if (url.includes("/collection/run")) {
        return json({
          request_id: "web-test",
          state: "committed",
          last_measured_at: NOW_ISO,
        });
      }
      if (url.includes("/guidance")) return json(makeGuidance(boundBoard));
      return json({ ...boundBoard, collection_binding: { ...boundBoard.collection_binding!, last_measured_at: NOW_ISO, manual_state: "committed" } });
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_refactor"
          owner="o1"
          canWrite
          refreshTick={0}
          collectionVisible
        />,
      );
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-collection-run"]')!.click();
    });
    await flush();

    const runCall = calls.find((c) => c.url.includes("/collection/run"));
    expect(runCall).toBeDefined();
    expect(runCall?.init?.method).toBe("POST");
    const body = JSON.parse(String(runCall?.init?.body));
    expect(String(body.request_id)).toMatch(/^web-[A-Za-z0-9_-]+$/);

    // The board is re-read after completion rather than trusting the run acknowledgement.
    const boardGets = calls.filter((c) => c.url.includes("/okr/directions/dir_refactor") && !c.url.includes("/collection/")).length;
    expect(boardGets).toBeGreaterThanOrEqual(2);
    expect(host.querySelector('[data-testid="tw-okr-collection-measured"]')?.textContent).toContain("Last measured");
  });

  it("offers collector authorization when the task is bound but manual runs are not approved", async () => {
    const pendingBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      collection_binding: { state: "bound", manual_allowed: false },
    };
    const calls: Array<{ url: string; init?: RequestInit }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = String(input);
      calls.push({ url, init });
      if (url.includes("/collection/authorize")) return json(pendingBoard.collection_binding);
      if (url.includes("/guidance")) return json(makeGuidance(pendingBoard));
      return json(pendingBoard);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_refactor"
          owner="o1"
          canWrite
          refreshTick={0}
          collectionVisible
        />,
      );
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-collection-run"]')).toBeNull();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-collection-authorize"]')!.click();
    });
    await flush();
    const authorizeCall = calls.find((c) => c.url.includes("/collection/authorize"));
    expect(authorizeCall?.init?.method).toBe("POST");
  });

  it("surfaces a failed manual request reason without another execution", async () => {
    const boundBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      collection_binding: { state: "bound", manual_allowed: true, manual_state: "failed" },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/collection/run")) {
        return json({ request_id: "web-test", state: "failed", reason: "not_eligible" });
      }
      if (url.includes("/guidance")) return json(makeGuidance(boundBoard));
      return json(boundBoard);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_refactor"
          owner="o1"
          canWrite
          refreshTick={0}
          collectionVisible
        />,
      );
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-collection-run"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-collection-outcome"]')?.textContent).toContain(
      "no longer valid",
    );
  });

  it("keeps en, zh-Hans, and ja task-workspace OKR locale keys in exact parity", () => {
    const enKeys = Object.keys(enTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    const zhKeys = Object.keys(zhTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    const jaKeys = Object.keys(jaTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    expect(enKeys.length).toBeGreaterThan(80);
    expect(zhKeys).toEqual(enKeys);
    expect(jaKeys).toEqual(enKeys);
  });
});
