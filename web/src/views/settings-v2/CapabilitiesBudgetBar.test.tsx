// @vitest-environment jsdom
// Settings v2 › Skills › Context budget (#28440): the always-loaded budget wall is a single-layer fold. The title keeps
// the percentage / aggregate badge, the healthy default stays folded, and over/near budget, an error, a non-default
// override, a search/TOC reveal event, or the #context-budget deep link open it. Manual fold is respected.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { SETTINGS_TOC_REVEAL_EVENT } from "../settings/SettingsToc";
import { CapabilitiesBudgetBar, type CapabilitiesBudgetBarProps } from "./CapabilitiesBudgetBar";
import type { CapabilityUsage } from "./capabilities-api";

vi.mock("./ToolSurfaceControl", () => ({ ToolSurfaceControl: () => null }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const totals = {
  calls_total: 10,
  calls_direct: 8,
  calls_folded: 2,
  calls_error: 0,
  fold_rate: 0.2,
  error_rate: 0,
  avg_duration_ms: 12,
};

function usage(eager: number, budget: number): CapabilityUsage {
  return {
    window: "7d",
    start_day: "2026-12-18",
    end_day: "2026-12-24",
    scene: "main",
    loading_scene: "main",
    eager_context_bytes: eager,
    recommended_budget_bytes: budget,
    totals,
    items: [],
  };
}

function props(over: Partial<CapabilitiesBudgetBarProps> = {}): CapabilitiesBudgetBarProps {
  return {
    manager: "m1",
    usage: usage(1_000, 10_000),
    loading: false,
    error: "",
    unsupported: false,
    windowRange: "7d",
    scene: "main",
    overrideCount: 0,
    resetting: false,
    onWindowChange: vi.fn(),
    onSceneChange: vi.fn(),
    onResetAll: vi.fn(async () => {}),
    onRetry: vi.fn(),
    onSurfaceChanged: vi.fn(),
    ...over,
  };
}

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 3; i++) await act(async () => { await new Promise((ok) => setTimeout(ok, 0)); });
};
const renderBar = async (p: CapabilitiesBudgetBarProps) => {
  act(() => root.render(<CapabilitiesBudgetBar {...p} />));
  await flush();
};
const section = () => host.querySelector<HTMLElement>('[data-settings-group="context-budget"]')!;
const toggle = () => section()?.querySelector<HTMLButtonElement>("[data-group-title] button[aria-expanded]");
const expanded = () => toggle()?.getAttribute("aria-expanded") === "true";

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  window.location.hash = "";
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  window.location.hash = "";
});

describe("Context budget fold", () => {
  it("is folded by default for a healthy budget and keeps the percentage badge in the title", async () => {
    await renderBar(props());
    expect(toggle()).not.toBeNull();
    expect(expanded()).toBe(false);
    expect(toggle()?.textContent).toContain(t("settings-v2.cap_budget_pct", { pct: 10 }));
    // The detailed byte wall is still mounted but hidden behind the fold.
    expect(host.querySelector("[data-cap-budget-used]")).not.toBeNull();
  });

  it("reveals automatically when the budget is over", async () => {
    await renderBar(props({ usage: usage(12_000, 10_000) }));
    expect(expanded()).toBe(true);
  });

  it("reveals automatically when the budget is near the limit", async () => {
    // 90% is at/above the 0.85 near threshold but below over (100%).
    await renderBar(props({ usage: usage(9_000, 10_000) }));
    expect(expanded()).toBe(true);
  });

  it("reveals automatically on an error", async () => {
    await renderBar(props({ error: "boom" }));
    expect(expanded()).toBe(true);
    expect(host.textContent).toContain("boom");
  });

  it("reveals automatically when non-default overrides exist", async () => {
    await renderBar(props({ overrideCount: 2 }));
    expect(expanded()).toBe(true);
  });

  it("stays folded for a healthy aggregate view without a percentage pill", async () => {
    await renderBar(props({ scene: "all", usage: usage(0, 0) }));
    expect(expanded()).toBe(false);
    expect(host.querySelector("[data-cap-aggregate-badge]")).not.toBeNull();
  });

  it("toggles open and closed by hand", async () => {
    await renderBar(props());
    expect(expanded()).toBe(false);
    await act(async () => toggle()!.click());
    expect(expanded()).toBe(true);
    await act(async () => toggle()!.click());
    expect(expanded()).toBe(false);
  });

  it("does not force a manual fold back open while the reveal condition stays true", async () => {
    await renderBar(props({ usage: usage(12_000, 10_000) }));
    expect(expanded()).toBe(true);
    await act(async () => toggle()!.click());
    expect(expanded()).toBe(false);
    // Re-render with the same over-budget condition: the effect dep is unchanged, so the manual fold holds.
    await renderBar(props({ usage: usage(13_000, 10_000) }));
    expect(expanded()).toBe(false);
  });

  it("opens on the settings TOC/search reveal event", async () => {
    await renderBar(props());
    expect(expanded()).toBe(false);
    await act(async () => section().dispatchEvent(new Event(SETTINGS_TOC_REVEAL_EVENT)));
    expect(expanded()).toBe(true);
  });

  it("opens on the #context-budget deep link", async () => {
    window.location.hash = "context-budget";
    await renderBar(props());
    expect(expanded()).toBe(true);
  });
});
