// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { OkrBoard, OkrGuidanceStatus } from "../api";
import { DirectionOkrSection } from "./DirectionOkrSection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

async function flush() {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

const NOW_ISO = "2026-12-01T10:00:00Z";

function makeBoard(overrides: Partial<OkrBoard> = {}): OkrBoard {
  return {
    direction_id: "dir_alpha",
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
        id: "cycle_1",
        direction_id: "dir_alpha",
        tenure_id: "tenure_1",
        title: "Q4 Quality",
        objective: "Improve latency",
        phase: "tracking",
        period_start: "2026-11-01T00:00:00Z",
        period_end: "2026-12-31T00:00:00Z",
        status: "active",
        revision: 2,
      },
      metrics: [
        {
          id: "m_1",
          direction_id: "dir_alpha",
          title: "P95 latency",
          unit: "ms",
          direction: "lower_is_better",
          baseline: 200,
          target: 100,
          definition_version: "v1",
        },
      ],
      revision: 2,
      updated_at: NOW_ISO,
    },
    metrics: [
      {
        metric: {
          id: "m_1",
          direction_id: "dir_alpha",
          title: "P95 latency",
          unit: "ms",
          direction: "lower_is_better",
          baseline: 200,
          target: 100,
          definition_version: "v1",
        },
        primary_series_id: "s_1",
        series: [
          {
            series: {
              id: "s_1",
              metric_id: "m_1",
              env_fingerprint: "prod",
              role: "primary",
              baseline_observation_id: "obs_0",
            },
            baseline: 200,
            current: 140,
            net_change: -60,
            change_rate: -0.3,
            measurement_trust: "trusted",
            target_status: "not_achieved",
            baseline_observation_id: "obs_0",
            current_observation_id: "obs_1",
            last_measured_at: NOW_ISO,
            freshness_state: "fresh",
            collection_state: "active",
            recent_entries: [],
            updated_at: NOW_ISO,
          },
        ],
      },
    ],
    ...overrides,
  };
}

function makeGuidance(board: OkrBoard, overrides: Partial<OkrGuidanceStatus> = {}): OkrGuidanceStatus {
  return {
    direction_id: board.direction_id,
    tenure_id: board.tenure_id,
    state: "tracking",
    revision: 1,
    muted: false,
    can_propose: true,
    can_decide: true,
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

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => {
    root.unmount();
  });
  host.remove();
  vi.restoreAllMocks();
});

describe("DirectionOkrSection synchronous double-submit guards and tenure fencing", () => {
  it("prevents duplicate control PATCH calls on rapid clicks before React re-renders", async () => {
    const board = makeBoard();
    const patchReq = deferred<Response>();
    const patchCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/controls")) {
        patchCalls.push(url);
        return patchReq.promise;
      }
      if (url.includes("/guidance")) return Promise.resolve(jsonResponse(makeGuidance(board)));
      return Promise.resolve(jsonResponse(board));
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_alpha" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-controls-trigger"]')!.click();
    });

    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-control-alerts_subscribed"] button')!;
    await act(async () => {
      toggle.click();
      toggle.click();
    });

    expect(patchCalls).toHaveLength(1);
    patchReq.resolve(
      jsonResponse({
        ui_visible: true,
        target_accepted: true,
        collection_authorized: true,
        alerts_subscribed: false,
        revision: 4,
      }),
    );
    await flush();
  });

  it("prevents duplicate proposal decision requests on rapid double-clicks", async () => {
    const board = makeBoard();
    const guidance = makeGuidance(board, {
      proposal: {
        id: "prop_1",
        kind: "calibration",
        status: "proposed",
        revision: 2,
        evidence_fingerprint: "fp_1",
        evidence_summary: "Lower P95 target to 90ms",
        expires_at: NOW_ISO,
        draft: { ...board.cycle!.cycle, title: "Tighten target" },
        created_at: NOW_ISO,
        updated_at: NOW_ISO,
        proposed_at: NOW_ISO,
        evidence_refs: [],
      },
    });
    const decideReq = deferred<Response>();
    const decideCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/decide")) {
        decideCalls.push(url);
        return decideReq.promise;
      }
      if (url.includes("/guidance")) return Promise.resolve(jsonResponse(guidance));
      return Promise.resolve(jsonResponse(board));
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_alpha" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    const acceptBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-accept"]')!;
    await act(async () => {
      acceptBtn.click();
      acceptBtn.click();
    });

    expect(decideCalls).toHaveLength(1);
    decideReq.resolve(jsonResponse({ ok: true }));
    await flush();
  });

  it("prevents duplicate manual collection runs with distinct request IDs on rapid double-clicks", async () => {
    const board = makeBoard({
      collection_binding: { state: "bound", manual_allowed: true },
    });
    const runReq = deferred<Response>();
    const runCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/collection/run")) {
        runCalls.push(url);
        return runReq.promise;
      }
      if (url.includes("/guidance")) return Promise.resolve(jsonResponse(makeGuidance(board)));
      return Promise.resolve(jsonResponse(board));
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection directionId="dir_alpha" owner="o1" canWrite refreshTick={0} collectionVisible />,
      );
    });
    await flush();

    const runBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-collection-run"]')!;
    await act(async () => {
      runBtn.click();
      runBtn.click();
    });

    expect(runCalls).toHaveLength(1);
    runReq.resolve(jsonResponse({ request_id: "web-1", state: "committed" }));
    await flush();
  });

  it("prevents duplicate collector authorizations and drops stale collection outcomes across tenure changes", async () => {
    let activeBoard = makeBoard({
      tenure_id: "tenure_1",
      collection_binding: { state: "bound", manual_allowed: true },
    });
    const runReq = deferred<Response>();
    const authReq = deferred<Response>();
    const authCalls: string[] = [];

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/collection/run")) return runReq.promise;
      if (url.includes("/collection/authorize")) {
        authCalls.push(url);
        return authReq.promise;
      }
      if (url.includes("/guidance")) return Promise.resolve(jsonResponse(makeGuidance(activeBoard)));
      return Promise.resolve(jsonResponse(activeBoard));
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection directionId="dir_alpha" owner="o1" canWrite refreshTick={0} collectionVisible />,
      );
    });
    await flush();

    // Start a run on tenure_1.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-collection-run"]')!.click();
    });

    // Reload transitions the board to tenure_2 with manual authorization required.
    activeBoard = makeBoard({
      tenure_id: "tenure_2",
      collection_binding: { state: "bound", manual_allowed: false },
    });
    await act(async () => {
      root.render(
        <DirectionOkrSection directionId="dir_alpha" owner="o1" canWrite refreshTick={1} collectionVisible />,
      );
    });
    await flush();

    // Late run completion from tenure_1 must not display an outcome on tenure_2.
    runReq.resolve(jsonResponse({ request_id: "web-old", state: "failed", reason: "not_eligible" }));
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-collection-outcome"]')).toBeNull();

    // Rapid double-click on authorize on tenure_2 must fire only once.
    const authBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-collection-authorize"]')!;
    await act(async () => {
      authBtn.click();
      authBtn.click();
    });
    expect(authCalls).toHaveLength(1);
    authReq.resolve(jsonResponse({ state: "bound", manual_allowed: true }));
    await flush();
  });
});
