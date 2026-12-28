// @vitest-environment jsdom
// Tests for PR 7 (#41219): opt-in Direction OKR custom presentation decoding,
// ContextView reuse (matrix_grid / table / chart), same-snapshot 144-row pagination,
// snapshot/layout drift detection, whole-view degradation, visibility-aware bounded refresh,
// strict identity-switch state clearing, and 3-locale i18n parity.
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { setToken } from "../../../lib/api";
import { loadPages } from "../../../lib/lazy-page";
import { getState, reset } from "../../../lib/store";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import jaTaskWorkspace from "../locales/ja/task-workspace.json";
import zhTaskWorkspace from "../locales/zh-Hans/task-workspace.json";
import {
  decodeOkrPresentation,
  fetchDirectionOkrBoard,
  type OkrBoard,
  type OkrGuidanceStatus,
  type OkrPresentationView,
} from "../api";
import { DirectionOkrSection } from "./DirectionOkrSection";
import { OkrPresentationPanel } from "./OkrPresentationPanel";
import {
  computePresentationPageRange,
  detectPresentationDrift,
  extractPresentationAnchor,
} from "./okr-presentation-model";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({
    media,
    matches: false,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

await loadPages();

const NOW_ISO = "2026-12-25T10:00:00Z";

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

// ContextView loads its renderer and sections on demand.
const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
};

function makeBoard(overrides: Partial<OkrBoard> = {}): OkrBoard {
  return {
    direction_id: "dir_migration",
    tenure_id: "tenure_1",
    controls: {
      ui_visible: true,
      target_accepted: true,
      collection_authorized: true,
      alerts_subscribed: true,
    },
    controls_revision: 2,
    cycle: {
      cycle: {
        id: "cycle_1",
        direction_id: "dir_migration",
        tenure_id: "tenure_1",
        title: "Q4 Migration Wave",
        objective: "Converge modules onto shared runtime",
        phase: "tracking",
        period_start: "2026-10-01T00:00:00Z",
        period_end: "2026-12-31T00:00:00Z",
        status: "active",
        revision: 1,
      },
      metrics: [
        {
          id: "m_migrated",
          direction_id: "dir_migration",
          title: "Migrated modules",
          unit: "%",
          direction: "higher_is_better",
          baseline: 20,
          target: 100,
          definition_version: "v1",
        },
      ],
      revision: 1,
      updated_at: NOW_ISO,
    },
    metrics: [
      {
        metric: {
          id: "m_migrated",
          direction_id: "dir_migration",
          title: "Migrated modules",
          unit: "%",
          direction: "higher_is_better",
          baseline: 20,
          target: 100,
          definition_version: "v1",
        },
        primary_series_id: "s_main",
        series: [
          {
            series: {
              id: "s_main",
              metric_id: "m_migrated",
              env_fingerprint: "ci-linux",
              role: "primary",
              baseline_observation_id: "obs_0",
            },
            baseline: 20,
            current: 84,
            net_change: 64,
            change_rate: 3.2,
            measurement_trust: "trusted",
            target_status: "not_achieved",
            baseline_observation_id: "obs_0",
            current_observation_id: "obs_144",
            recent_entries: [],
            last_measured_at: NOW_ISO,
            freshness_state: "fresh",
            collection_state: "active",
            has_timestamps: true,
            updated_at: NOW_ISO,
          },
        ],
      },
    ],
    ...overrides,
  };
}

function makeGuidance(board: OkrBoard): OkrGuidanceStatus {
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
  };
}

function makeMatrixPage(page: number, overrides: Partial<OkrPresentationView> = {}): OkrPresentationView {
  const pageSize = 16;
  const totalRows = 144;
  const start = (page - 1) * pageSize;
  const count = Math.min(pageSize, totalRows - start);
  const rowLabels = Array.from({ length: count }, (_, idx) => {
    const n = String(start + idx).padStart(3, "0");
    return `mod-${n}`;
  });
  const cells = rowLabels.flatMap((label, idx) => [
    { label },
    { label: idx % 2 === 0 ? "done" : "active" },
    { label: `${(start + idx) % 100}%` },
  ]);
  return {
    status: "active",
    layout_revision: 1,
    schema_version: "migration-stages-v1",
    contract_fingerprint: "fp-abc",
    observation_id: "obs_144",
    fact_digest: "digest-144",
    measured_at: NOW_ISO,
    freshness_state: "fresh",
    kind: "matrix_grid",
    page,
    page_size: pageSize,
    total_rows: totalRows,
    has_more: page * pageSize < totalRows,
    view: {
      title: "Stage matrix",
      fallback: `Stage matrix: rows ${start + 1}-${start + count} of ${totalRows}\n${rowLabels[0]}: done`,
      sections: [
        {
          key: "facts",
          title: "Stage matrix",
          items: [
            {
              type: "matrix_grid",
              title: "Stage matrix",
              columns: 3,
              row_labels: rowLabels,
              col_labels: ["Target", "Stage", "Pct (%)"],
              cells,
            },
          ],
        },
      ],
    },
    ...overrides,
  };
}

function makeTablePresentation(totalRows = 8): OkrPresentationView {
  const rows = Array.from({ length: totalRows }, (_, idx) => [
    `pkg-${idx + 1}`,
    idx % 2 === 0 ? "done" : "active",
    `${(idx + 1) * 10}`,
  ]);
  return {
    status: "active",
    layout_revision: 2,
    schema_version: "migration-stages-v1",
    contract_fingerprint: "fp-table",
    observation_id: "obs_table",
    fact_digest: "digest-table",
    measured_at: NOW_ISO,
    freshness_state: "fresh",
    kind: "table",
    page: 1,
    page_size: 100,
    total_rows: totalRows,
    has_more: false,
    view: {
      title: "Module table",
      fallback: `Module table: rows 1-${totalRows} of ${totalRows}`,
      sections: [
        {
          key: "facts",
          title: "Module table",
          items: [
            {
              type: "table",
              title: "Module table",
              columns: [{ title: "Target" }, { title: "Stage" }, { title: "Pct (%)" }],
              rows,
            },
          ],
        },
      ],
    },
  };
}

function makeChartPresentation(): OkrPresentationView {
  return {
    status: "active",
    layout_revision: 3,
    schema_version: "migration-stages-v1",
    contract_fingerprint: "fp-chart",
    observation_id: "obs_chart",
    fact_digest: "digest-chart",
    measured_at: NOW_ISO,
    freshness_state: "stale",
    kind: "chart",
    page: 1,
    page_size: 120,
    total_rows: 144,
    has_more: true,
    view: {
      title: "Completion distribution",
      fallback: "Completion distribution: rows 1-120 of 144",
      sections: [
        {
          key: "facts",
          title: "Completion distribution",
          items: [
            {
              type: "chart",
              kind: "bar",
              title: "Completion distribution",
              series: [
                {
                  name: "Progress (%)",
                  points: [
                    { label: "mod-000", value: 80 },
                    { label: "mod-001", value: 0, missing: true },
                    { label: "mod-002", value: 95 },
                  ],
                },
              ],
            },
          ],
        },
      ],
    },
  };
}

describe("OKR custom presentation API decoding & pure model", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("omits presentation query params on default reads and encodes explicit opt-in pagination params", async () => {
    const urls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      urls.push(url);
      if (url.includes("presentation=view")) {
        return json({ ...makeBoard(), presentation: makeMatrixPage(2) });
      }
      return json(makeBoard());
    });

    const defaultBoard = await fetchDirectionOkrBoard("dir_migration");
    expect(defaultBoard.presentation).toBeUndefined();
    expect(urls[0]).not.toContain("presentation=");
    expect(urls[0]).not.toContain("page=");
    expect(urls[0]).not.toContain("observation_id=");

    const optInBoard = await fetchDirectionOkrBoard("dir_migration", {
      tenureId: "tenure_1",
      presentation: "view",
      page: 2,
      observationId: "obs_144",
    });
    expect(urls[1]).toContain("tenure_id=tenure_1");
    expect(urls[1]).toContain("presentation=view");
    expect(urls[1]).toContain("page=2");
    expect(urls[1]).toContain("observation_id=obs_144");
    expect(optInBoard.presentation?.status).toBe("active");
    expect(optInBoard.presentation?.page).toBe(2);
    expect(optInBoard.presentation?.total_rows).toBe(144);
  });

  it("normalizes presentation payloads defensively and rejects unknown statuses", () => {
    expect(decodeOkrPresentation(null)).toBeUndefined();
    expect(decodeOkrPresentation({ status: "unknown_future_status" })).toBeUndefined();

    const parsed = decodeOkrPresentation({
      status: "active",
      kind: "matrix_grid",
      page: 1.9,
      page_size: 16,
      total_rows: 144,
      has_more: true,
      layout_revision: 3,
      observation_id: "obs_1",
      fact_digest: "dig_1",
      freshness_state: "fresh",
      view: JSON.stringify({ fallback: "Summary", sections: [] }),
    });
    expect(parsed).toMatchObject({
      status: "active",
      kind: "matrix_grid",
      page: 1,
      page_size: 16,
      total_rows: 144,
      has_more: true,
      layout_revision: 3,
      observation_id: "obs_1",
      fact_digest: "dig_1",
      freshness_state: "fresh",
      view: { fallback: "Summary", sections: [] },
    });
  });

  it("computes 144-row pagination ranges, complete-scope flags, and snapshot/layout drift", () => {
    const page1 = computePresentationPageRange({ page: 1, page_size: 16, total_rows: 144, has_more: true });
    expect(page1).toEqual({
      page: 1,
      pageSize: 16,
      totalRows: 144,
      totalPages: 9,
      startRow: 1,
      endRow: 16,
      isCompleteScope: false,
      hasPrev: false,
      hasNext: true,
    });

    const page9 = computePresentationPageRange({ page: 9, page_size: 16, total_rows: 144, has_more: false });
    expect(page9.startRow).toBe(129);
    expect(page9.endRow).toBe(144);
    expect(page9.hasPrev).toBe(true);
    expect(page9.hasNext).toBe(false);
    expect(page9.isCompleteScope).toBe(false);

    const complete = computePresentationPageRange({ page: 1, page_size: 100, total_rows: 8, has_more: false });
    expect(complete.isCompleteScope).toBe(true);
    expect(complete.totalPages).toBe(1);

    const anchor = extractPresentationAnchor(makeMatrixPage(1));
    expect(detectPresentationDrift(anchor, makeMatrixPage(2))).toBeNull();
    expect(detectPresentationDrift(anchor, makeMatrixPage(2, { observation_id: "obs_999" }))).toBe("snapshot_changed");
    expect(detectPresentationDrift(anchor, makeMatrixPage(2, { fact_digest: "digest-new" }))).toBe("snapshot_changed");
    expect(detectPresentationDrift(anchor, { status: "coherence_conflict" })).toBe("snapshot_changed");
    expect(detectPresentationDrift(anchor, makeMatrixPage(2, { layout_revision: 2 }))).toBe("layout_changed");
    expect(detectPresentationDrift(anchor, { status: "contract_changed" })).toBe("layout_changed");
  });

  it("keeps en, zh-Hans, and ja task-workspace locale keys in exact parity", () => {
    const enKeys = Object.keys(enTaskWorkspace).filter((k) => k.startsWith("okr_presentation_")).sort();
    const zhKeys = Object.keys(zhTaskWorkspace).filter((k) => k.startsWith("okr_presentation_")).sort();
    const jaKeys = Object.keys(jaTaskWorkspace).filter((k) => k.startsWith("okr_presentation_")).sort();
    expect(enKeys.length).toBeGreaterThanOrEqual(20);
    expect(zhKeys).toEqual(enKeys);
    expect(jaKeys).toEqual(enKeys);
    for (const key of enKeys) {
      expect((enTaskWorkspace as Record<string, string>)[key]?.trim().length).toBeGreaterThan(0);
      expect((zhTaskWorkspace as Record<string, string>)[key]?.trim().length).toBeGreaterThan(0);
      expect((jaTaskWorkspace as Record<string, string>)[key]?.trim().length).toBeGreaterThan(0);
    }
  });
});

describe("DirectionOkrSection + OkrPresentationPanel integration", () => {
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
    root = createRoot(host, { onCaughtError: () => {} });
    Object.assign(getState(), { assistant: { visual_answers_density: "auto" } });
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    setToken("");
    reset();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("stays collapsed by default with zero presentation requests, preserves authoritative header, and pages 144 matrix rows on the same snapshot", async () => {
    const baseBoard = makeBoard();
    const urls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      urls.push(url);
      if (url.includes("/guidance")) return json(makeGuidance(baseBoard));
      if (url.includes("presentation=view")) {
        const parsed = new URL(url, "http://localhost");
        const page = Number(parsed.searchParams.get("page") || "1");
        return json({ ...baseBoard, presentation: makeMatrixPage(page) });
      }
      return json(baseBoard);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_migration"
          manager="assistant"
          owner="owner-1"
          canWrite
          refreshTick={0}
        />,
      );
    });
    await flush();

    // Default upgrade layout: authoritative header + current trend are visible; custom presentation stays collapsed.
    expect(host.querySelector('[data-testid="tw-okr-cycle-title"]')?.textContent).toBe("Q4 Migration Wave");
    expect(host.querySelector('[data-testid="tw-okr-current-value"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-target-progress"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-trend-chart"]')).not.toBeNull();
    expect(urls.some((u) => u.includes("presentation=view"))).toBe(false);

    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.getAttribute("aria-controls")).toBeTruthy();

    // Expand opt-in custom presentation -> fetches page 1 without observation_id
    await act(async () => {
      toggle.click();
    });
    await flush();
    await act(async () => {
      await import("../../../ui/ContextViewBody");
      await import("../../../views/extensions/ViewBody");
      await import("../../../views/extensions/ViewBody14");
    });
    await flush();

    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const page1Req = urls.find((u) => u.includes("presentation=view"));
    expect(page1Req).toContain("page=1");
    expect(page1Req).not.toContain("observation_id=");

    // Renders matrix_grid via ContextView with row range, page status, layout revision, and authoritative header intact
    expect(host.querySelector('[data-v14-component="matrix_grid"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-presentation-scope"]')?.textContent).toContain("1–16");
    expect(host.querySelector('[data-testid="tw-okr-presentation-scope"]')?.textContent).toContain("144");
    expect(host.querySelector('[data-testid="tw-okr-presentation-page-info"]')?.textContent).toContain("Page 1 of 9");
    expect(host.querySelector('[data-testid="tw-okr-presentation-revision"]')?.textContent).toContain("v1");
    expect(host.querySelector('[data-testid="tw-okr-cycle-title"]')?.textContent).toBe("Q4 Migration Wave");

    // Next page pins observation_id from page 1
    const nextBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-presentation-next"]')!;
    const prevBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-presentation-prev"]')!;
    expect(prevBtn.disabled).toBe(true);
    expect(nextBtn.disabled).toBe(false);

    await act(async () => {
      nextBtn.click();
    });
    await flush();

    const page2Req = urls.filter((u) => u.includes("presentation=view"))[1]!;
    expect(page2Req).toContain("page=2");
    expect(page2Req).toContain("observation_id=obs_144");
    expect(host.querySelector('[data-testid="tw-okr-presentation-scope"]')?.textContent).toContain("17–32");
    expect(host.querySelector('[data-testid="tw-okr-presentation-page-info"]')?.textContent).toContain("Page 2 of 9");
    expect(host.querySelector('[data-v14-component="matrix_grid"]')?.textContent).toContain("mod-016");
  });

  it("renders complete-scope table and chart layouts through ContextView", async () => {
    const baseBoard = makeBoard();
    let mode: "table" | "chart" = "table";
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/guidance")) return json(makeGuidance(baseBoard));
      if (url.includes("presentation=view")) {
        return json({
          ...baseBoard,
          presentation: mode === "table" ? makeTablePresentation(8) : makeChartPresentation(),
        });
      }
      return json(baseBoard);
    });

    await act(async () => {
      root.render(
        <OkrPresentationPanel directionId="dir_migration" tenureId="tenure_1" owner="owner-1" refreshTick={0} />,
      );
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();

    const scope = host.querySelector('[data-testid="tw-okr-presentation-scope"]');
    expect(scope?.getAttribute("data-complete")).toBe("true");
    expect(scope?.textContent).toContain("All 8 rows");
    expect(host.querySelector('[data-testid="tw-okr-presentation-pager"]')).toBeNull();
    expect(host.querySelector('[data-context-view-visual] table')?.textContent).toContain("pkg-1");

    // Switch server response to chart and manually refresh
    mode = "chart";
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-presentation-refresh"]')!.click();
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-presentation-kind"]')?.textContent).toBe("Chart");
    expect(host.querySelector('[data-testid="tw-okr-presentation-freshness"]')?.textContent).toBe("Data stale");
    expect(host.querySelector('[data-testid="tw-okr-presentation-pager"]')).not.toBeNull();
    expect(host.querySelector('[data-context-view-visual]')).not.toBeNull();
  });

  it("detects snapshot/layout drift on pagination and reloads latest snapshot in one click", async () => {
    const baseBoard = makeBoard();
    let driftOnPage2 = true;
    const urls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      urls.push(url);
      const parsed = new URL(url, "http://localhost");
      const page = Number(parsed.searchParams.get("page") || "1");
      if (page === 2 && driftOnPage2) {
        return json({
          ...baseBoard,
          presentation: makeMatrixPage(2, {
            observation_id: "obs_newer",
            fact_digest: "digest-newer",
          }),
        });
      }
      return json({
        ...baseBoard,
        presentation: makeMatrixPage(page, {
          observation_id: driftOnPage2 ? "obs_144" : "obs_newer",
          fact_digest: driftOnPage2 ? "digest-144" : "digest-newer",
          layout_revision: driftOnPage2 ? 1 : 2,
        }),
      });
    });

    await act(async () => {
      root.render(
        <OkrPresentationPanel directionId="dir_migration" tenureId="tenure_1" owner="owner-1" refreshTick={0} />,
      );
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();

    // Paging to page 2 encounters a newer snapshot -> drift banner appears and page 1 rows stay unmixed
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-presentation-next"]')!.click();
    });
    await flush();

    const driftBanner = host.querySelector('[data-testid="tw-okr-presentation-drift"]');
    expect(driftBanner).not.toBeNull();
    expect(driftBanner?.getAttribute("data-drift")).toBe("snapshot_changed");
    expect(host.querySelector('[data-testid="tw-okr-presentation-page-info"]')?.textContent).toContain("Page 1 of 9");

    // Clicking "Load latest snapshot" clears observation_id and loads page 1 of the latest snapshot
    driftOnPage2 = false;
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-presentation-reload-latest"]')!.click();
    });
    await flush();

    const reloadReq = urls[urls.length - 1]!;
    expect(reloadReq).toContain("page=1");
    expect(reloadReq).not.toContain("observation_id=");
    expect(host.querySelector('[data-testid="tw-okr-presentation-drift"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-presentation-revision"]')?.textContent).toContain("v2");
  });

  it("degrades cleanly as a whole for view_too_large, contract_changed, and unsupported critical components", async () => {
    const baseBoard = makeBoard();
    let currentPresentation: OkrPresentationView = {
      status: "view_too_large",
      reason: "exceeds 32 KiB limit",
    };

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/guidance")) return json(makeGuidance(baseBoard));
      if (url.includes("presentation=view")) {
        return json({ ...baseBoard, presentation: currentPresentation });
      }
      return json(baseBoard);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId="dir_migration"
          manager="assistant"
          owner="owner-1"
          canWrite
          refreshTick={0}
        />,
      );
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-presentation-too-large"]')).not.toBeNull();
    expect(host.querySelector('[data-context-view-visual]')).toBeNull();
    // Authoritative board above stays intact
    expect(host.querySelector('[data-testid="tw-okr-cycle-title"]')?.textContent).toBe("Q4 Migration Wave");

    // Unsupported critical component alongside valid text -> whole view degrades to plain text + degraded notice
    currentPresentation = {
      status: "active",
      kind: "matrix_grid",
      page: 1,
      page_size: 16,
      total_rows: 16,
      has_more: false,
      view: {
        title: "Future view",
        fallback: "Plain text summary for 16 rows",
        sections: [
          {
            items: [
              { type: "text", text: "Must not render half-broken" },
              { type: "unsupported_future_cube", cells: [1, 2] },
            ],
          },
        ],
      },
    };
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-refresh"]')!.click();
    });
    await flush();

    expect(host.querySelector('[data-context-view-visual]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-presentation-degraded"]')).not.toBeNull();
    expect(host.querySelector('[data-context-view]')?.textContent).toBe("Plain text summary for 16 rows");
    expect(host.textContent).not.toContain("Must not render half-broken");
  });

  it("refreshes only while expanded and visible, stops at maxAutoRefreshes, and pauses when hidden", async () => {
    vi.useFakeTimers();
    let visibility: DocumentVisibilityState = "visible";
    const visSpy = vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);

    let count = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(() => {
      count += 1;
      return json({ ...makeBoard(), presentation: makeMatrixPage(1) });
    });

    await act(async () => {
      root.render(
        <OkrPresentationPanel
          directionId="dir_migration"
          tenureId="tenure_1"
          owner="owner-1"
          refreshTick={0}
          refreshIntervalMs={1000}
          maxAutoRefreshes={2}
        />,
      );
    });

    // Collapsed: advancing timers triggers zero fetches
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5000);
    });
    expect(count).toBe(0);

    // Expand: 1 initial fetch
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(count).toBe(1);

    // Hide tab: advancing timers triggers zero fetches
    visibility = "hidden";
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await vi.advanceTimersByTimeAsync(5000);
    });
    expect(count).toBe(1);

    // Show tab again: fires at most 2 bounded auto-refreshes, then pauses
    visibility = "visible";
    await act(async () => {
      document.dispatchEvent(new Event("visibilitychange"));
      await vi.advanceTimersByTimeAsync(1000);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(count).toBe(2);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1000);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(count).toBe(3);

    // Budget exhausted -> no further polling
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(count).toBe(3);
    expect(host.querySelector('[data-testid="tw-okr-presentation-refresh-paused"]')).not.toBeNull();

    visSpy.mockRestore();
  });

  it("clears custom presentation state immediately on direction, tenure/cycle, or account switch", async () => {
    const dirA = makeBoard({ direction_id: "dir_a", tenure_id: "tenure_a" });
    const dirB = makeBoard({
      direction_id: "dir_b",
      tenure_id: "tenure_b",
      cycle: {
        ...dirA.cycle!,
        cycle: { ...dirA.cycle!.cycle, id: "cycle_b", direction_id: "dir_b", title: "Direction B Cycle" },
      },
    });
    let currentBoard = dirA;

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/guidance")) return json(makeGuidance(currentBoard));
      if (url.includes("presentation=view")) {
        return json({ ...currentBoard, presentation: makeTablePresentation(4) });
      }
      return json(currentBoard);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSection directionId="dir_a" manager="assistant" owner="account-1" canWrite refreshTick={0} />,
      );
    });
    await flush();

    // Open presentation on Direction A
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-presentation-meta"]')).not.toBeNull();
    expect(host.textContent).toContain("pkg-1");

    // 1) Switch direction -> immediately collapsed & cleared
    currentBoard = dirB;
    await act(async () => {
      root.render(
        <DirectionOkrSection directionId="dir_b" manager="assistant" owner="account-1" canWrite refreshTick={0} />,
      );
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-toggle-presentation"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="tw-okr-presentation-meta"]')).toBeNull();
    expect(host.textContent).not.toContain("pkg-1");

    // Open on Direction B, then switch tenure/cycle on the same direction -> cleared!
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-presentation-meta"]')).not.toBeNull();

    currentBoard = {
      ...dirB,
      tenure_id: "tenure_b_next",
      cycle: {
        ...dirB.cycle!,
        cycle: { ...dirB.cycle!.cycle, id: "cycle_b_2", tenure_id: "tenure_b_next" },
      },
    };
    await act(async () => {
      root.render(
        <DirectionOkrSection directionId="dir_b" manager="assistant" owner="account-1" canWrite refreshTick={1} />,
      );
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-toggle-presentation"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="tw-okr-presentation-meta"]')).toBeNull();

    // 2) Open again, then trigger credential/account change -> immediately cleared!
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-presentation-meta"]')).not.toBeNull();

    await act(async () => {
      setToken("tok-b");
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-toggle-presentation"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-testid="tw-okr-presentation-meta"]')).toBeNull();
  });

  it("invalidates cached presentation when refreshTick advances while collapsed so re-expanding loads fresh data", async () => {
    let version = 1;
    let fetchCount = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(() => {
      fetchCount += 1;
      return json({
        ...makeBoard(),
        presentation: makeMatrixPage(1, {
          layout_revision: version,
          observation_id: `obs_v${version}`,
          fact_digest: `dig_v${version}`,
        }),
      });
    });

    const renderPanel = async (refreshTick: number) => {
      await act(async () => {
        root.render(
          <StrictMode>
            <OkrPresentationPanel
              directionId="dir_migration"
              tenureId="tenure_1"
              owner="owner-1"
              refreshTick={refreshTick}
              refreshIntervalMs={0}
            />
          </StrictMode>,
        );
      });
      await flush();
    };

    await renderPanel(0);
    // Expand -> fetches v1
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();
    expect(fetchCount).toBe(1);
    expect(host.querySelector('[data-testid="tw-okr-presentation-revision"]')?.textContent).toContain("v1");

    // Collapse
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();

    // Parent refreshes to v2 while collapsed: must NOT fetch while collapsed
    version = 2;
    await renderPanel(1);
    expect(fetchCount).toBe(1);

    // Re-expand: must fetch fresh v2 instead of showing stale v1
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await flush();
    expect(fetchCount).toBe(2);
    expect(host.querySelector('[data-testid="tw-okr-presentation-revision"]')?.textContent).toContain("v2");
  });

  it("resets state and aborts/ignores in-flight fetches when directionId or tenureId props change directly", async () => {
    const pending: Array<{ url: string; signal?: AbortSignal; resolve: (r: Response) => void }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = String(input);
      return new Promise<Response>((resolve) => {
        pending.push({ url, signal: init?.signal ?? undefined, resolve });
      });
    });

    await act(async () => {
      root.render(
        <OkrPresentationPanel directionId="dir_a" tenureId="ten_a" owner="owner-1" refreshTick={0} refreshIntervalMs={0} />,
      );
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    expect(pending).toHaveLength(1);

    // Switch directionId/tenureId props directly (without React key remount) while dir_a fetch is in flight
    await act(async () => {
      root.render(
        <OkrPresentationPanel directionId="dir_b" tenureId="ten_b" owner="owner-1" refreshTick={0} refreshIntervalMs={0} />,
      );
    });
    await flush();

    expect(pending[0]!.signal?.aborted).toBe(true);
    expect(host.querySelector('[data-testid="tw-okr-toggle-presentation"]')?.getAttribute("aria-expanded")).toBe("false");

    // Resolve dir_a's stale fetch anyway: must NOT populate dir_b
    await act(async () => {
      pending[0]!.resolve(
        new Response(JSON.stringify({ ...makeBoard({ direction_id: "dir_a" }), presentation: makeTablePresentation(4) }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }),
      );
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-presentation-meta"]')).toBeNull();
  });

  it("blocks synchronous duplicate pagination clicks before re-render and invalidates late responses after collapse", async () => {
    const pending: Array<{ url: string; resolve: (r: Response) => void }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      return new Promise<Response>((resolve) => {
        pending.push({ url, resolve });
      });
    });

    await act(async () => {
      root.render(
        <OkrPresentationPanel directionId="dir_migration" tenureId="tenure_1" owner="owner-1" refreshTick={0} refreshIntervalMs={0} />,
      );
    });
    // Expand and resolve page 1
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    expect(pending).toHaveLength(1);
    await act(async () => {
      pending[0]!.resolve(
        new Response(JSON.stringify({ ...makeBoard(), presentation: makeMatrixPage(1) }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }),
      );
    });
    await flush();

    // Synchronously double-click Next Page before React re-renders
    const nextBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-presentation-next"]')!;
    await act(async () => {
      nextBtn.click();
      nextBtn.click();
    });
    // Only ONE page-2 request should have been dispatched
    expect(pending).toHaveLength(2);

    // Collapse while page 2 is in flight, then resolve page 2 (ignoring abort signal): must NOT advance to page 2
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
    });
    await act(async () => {
      pending[1]!.resolve(
        new Response(JSON.stringify({ ...makeBoard(), presentation: makeMatrixPage(2) }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        }),
      );
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-presentation-page-info"]')?.textContent).toContain("Page 1 of 9");
  });

  it("preserves collapsed refresh invalidation, single-flight paging, and scope fencing across bounded seeded interleavings", async () => {
    interface PendingFetch {
      id: number;
      scope: string;
      seq: number;
      page: number;
      version: number;
      signal?: AbortSignal;
      resolve: (r: Response) => void;
    }

    type Action =
      | { kind: "toggle" }
      | { kind: "bump_refresh" }
      | { kind: "double_next" }
      | { kind: "switch_dir"; dir: "dir_a" | "dir_b" }
      | { kind: "resolve_fetch"; fetchId: number };

    interface ModelState {
      dir: "dir_a" | "dir_b";
      refreshTick: number;
      serverVersion: number;
      open: boolean;
      loaded: boolean;
      shownVersion: number | null;
      shownPage: number | null;
      fgFetchId: number | null;
      activeSeq: number;
      pendingFetches: PendingFetch[];
    }

    const cov = {
      refreshedWhileCollapsed: 0,
      reexpandedAfterCollapsedRefresh: 0,
      doubleNextBlocked: 0,
      staleFetchDropped: 0,
      freshFetchApplied: 0,
      dirSwitchReset: 0,
    };

    const microFlush = async () => {
      for (let i = 0; i < 6; i++) {
        await act(async () => {
          await Promise.resolve();
        });
      }
    };

    for (let seed = 1; seed <= 25; seed++) {
      let nextFetchId = 1;
      let activeDir: "dir_a" | "dir_b" = "dir_a";
      let serverVersion = 1;
      let seqCounter = 0;
      let fetchCalls = 0;
      let queue: PendingFetch[] = [];

      vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
        fetchCalls += 1;
        const url = String(input);
        const parsed = new URL(url, "http://localhost");
        const page = Number(parsed.searchParams.get("page") || "1");
        const ver = serverVersion;
        const dir = activeDir;
        const seq = ++seqCounter;
        return new Promise<Response>((resolve) => {
          queue.push({ id: nextFetchId++, scope: dir, seq, page, version: ver, signal: init?.signal ?? undefined, resolve });
        });
      });

      const renderState = async (dir: "dir_a" | "dir_b", refreshTick: number) => {
        await act(async () => {
          root.render(
            <OkrPresentationPanel directionId={dir} tenureId={`ten_${dir}`} owner="owner-1" refreshTick={refreshTick} refreshIntervalMs={0} />,
          );
        });
        await microFlush();
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { fetchDelta: number; expanded: boolean; shownRev: string | null; shownPage: string | null }
      > = {
        name: "okr-presentation-panel-fencing",
        async initial() {
          nextFetchId = 1;
          activeDir = "dir_a";
          serverVersion = 1;
          seqCounter = 0;
          fetchCalls = 0;
          queue = [];
          await act(async () => root.unmount());
          root = createRoot(host, { onCaughtError: () => {} });
          await renderState("dir_a", 0);
          return {
            dir: "dir_a",
            refreshTick: 0,
            serverVersion: 1,
            open: false,
            loaded: false,
            shownVersion: null,
            shownPage: null,
            fgFetchId: null,
            activeSeq: 0,
            pendingFetches: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          list.push({ kind: "toggle" });
          list.push({ kind: "bump_refresh" });
          if (s.open && s.shownPage === 1 && s.fgFetchId === null) {
            list.push({ kind: "double_next" });
            list.push({ kind: "double_next" });
          }
          list.push({ kind: "switch_dir", dir: s.dir === "dir_a" ? "dir_b" : "dir_a" });
          if (s.pendingFetches.length > 0) {
            const p = rng.pick(s.pendingFetches);
            list.push({ kind: "resolve_fetch", fetchId: p.id });
            const fg = s.pendingFetches.find((f) => f.id === s.fgFetchId);
            if (fg) list.push({ kind: "resolve_fetch", fetchId: fg.id });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const beforeCalls = fetchCalls;
          const next: ModelState = {
            ...s,
            pendingFetches: [...s.pendingFetches],
          };

          switch (action.kind) {
            case "toggle": {
              const willOpen = !s.open;
              await act(async () => {
                host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-toggle-presentation"]')!.click();
              });
              await microFlush();
              next.open = willOpen;
              if (willOpen && !s.loaded && s.fgFetchId === null) {
                if (s.shownVersion !== null && s.shownVersion < s.serverVersion) {
                  cov.reexpandedAfterCollapsedRefresh += 1;
                }
                const spawned = queue.shift()!;
                next.fgFetchId = spawned.id;
                next.activeSeq = spawned.seq;
                next.pendingFetches.push(spawned);
              } else if (!willOpen) {
                next.fgFetchId = null;
                next.activeSeq = ++seqCounter;
              }
              break;
            }
            case "bump_refresh": {
              serverVersion += 1;
              next.serverVersion = serverVersion;
              next.refreshTick = s.refreshTick + 1;
              await renderState(s.dir, next.refreshTick);
              if (s.open) {
                const spawned = queue.shift()!;
                next.fgFetchId = spawned.id;
                next.activeSeq = spawned.seq;
                next.pendingFetches.push(spawned);
              } else {
                if (s.loaded) cov.refreshedWhileCollapsed += 1;
                next.loaded = false;
              }
              break;
            }
            case "double_next": {
              const btn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-presentation-next"]')!;
              await act(async () => {
                btn.click();
                btn.click();
              });
              await microFlush();
              cov.doubleNextBlocked += 1;
              const spawned = queue.shift()!;
              next.fgFetchId = spawned.id;
              next.activeSeq = spawned.seq;
              next.pendingFetches.push(spawned);
              break;
            }
            case "switch_dir": {
              if (s.open || s.loaded) cov.dirSwitchReset += 1;
              activeDir = action.dir;
              await renderState(action.dir, s.refreshTick);
              next.dir = action.dir;
              next.open = false;
              next.loaded = false;
              next.shownVersion = null;
              next.shownPage = null;
              next.fgFetchId = null;
              next.activeSeq = ++seqCounter;
              break;
            }
            case "resolve_fetch": {
              const req = next.pendingFetches.find((f) => f.id === action.fetchId)!;
              next.pendingFetches = next.pendingFetches.filter((f) => f.id !== action.fetchId);
              const isFresh = req.scope === s.dir && req.id === s.fgFetchId && !req.signal?.aborted;
              await act(async () => {
                req.resolve(
                  new Response(
                    JSON.stringify({
                      ...makeBoard({ direction_id: req.scope }),
                      presentation: makeMatrixPage(req.page, {
                        layout_revision: req.version,
                        observation_id: `obs_v${req.version}`,
                        fact_digest: `dig_v${req.version}`,
                      }),
                    }),
                    { status: 200, headers: { "Content-Type": "application/json" } },
                  ),
                );
              });
              await microFlush();
              if (isFresh) {
                cov.freshFetchApplied += 1;
                next.loaded = true;
                next.fgFetchId = null;
                // Keep same-snapshot anchor check: only update shownVersion/shownPage if no drift
                if (req.page === 1 || s.shownVersion === req.version) {
                  next.shownVersion = req.version;
                  next.shownPage = req.page;
                }
              } else {
                cov.staleFetchDropped += 1;
              }
              break;
            }
          }

          return {
            state: next,
            observed: {
              fetchDelta: fetchCalls - beforeCalls,
              expanded: host.querySelector('[data-testid="tw-okr-toggle-presentation"]')?.getAttribute("aria-expanded") === "true",
              shownRev: host.querySelector('[data-testid="tw-okr-presentation-revision"]')?.textContent ?? null,
              shownPage: host.querySelector('[data-testid="tw-okr-presentation-page-info"]')?.textContent ?? null,
            },
          };
        },
        invariants({ stateBefore, stateAfter, action, observed }) {
          const errs: string[] = [];
          if (action.kind === "double_next" && observed.fetchDelta !== 1) {
            errs.push(`double_next fetchDelta=${observed.fetchDelta} expected=1`);
          }
          if (action.kind === "bump_refresh" && !stateBefore.open && observed.fetchDelta !== 0) {
            errs.push(`collapsed bump_refresh fetched (${observed.fetchDelta})`);
          }
          if (observed.expanded !== stateAfter.open) {
            errs.push(`expanded=${String(observed.expanded)} expected=${String(stateAfter.open)}`);
          }
          if (stateAfter.shownVersion === null) {
            if (observed.shownRev !== null) errs.push(`unexpected rev="${observed.shownRev}" after reset`);
          } else if (observed.shownRev && !observed.shownRev.includes(`v${stateAfter.shownVersion}`)) {
            errs.push(`rev="${observed.shownRev}" expected v${stateAfter.shownVersion}`);
          }
          if (stateAfter.shownPage !== null && observed.shownPage && !observed.shownPage.includes(`Page ${stateAfter.shownPage} of 9`)) {
            errs.push(`page="${observed.shownPage}" expected Page ${stateAfter.shownPage}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps: 30 });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    }

    expect(cov.refreshedWhileCollapsed).toBeGreaterThan(0);
    expect(cov.reexpandedAfterCollapsedRefresh).toBeGreaterThan(0);
    expect(cov.doubleNextBlocked).toBeGreaterThan(0);
    expect(cov.staleFetchDropped).toBeGreaterThan(0);
    expect(cov.freshFetchApplied).toBeGreaterThan(0);
    expect(cov.dirSwitchReset).toBeGreaterThan(0);
  });
});
