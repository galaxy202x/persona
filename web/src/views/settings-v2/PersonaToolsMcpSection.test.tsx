// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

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

import { initI18n } from "../../i18n";
import {
  PersonaToolsMcpSection,
  type PersonaToolsMcpSectionProps,
} from "./PersonaToolsMcpSection";
import type { CapabilityUsageEntry, ManagedMCPServers } from "./capabilities-api";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const quietTool: CapabilityUsageEntry = {
  name: "quiet_tool",
  kind: "tool",
  source: "persona",
  calls_total: 3,
  calls_direct: 2,
  calls_folded: 1,
  calls_error: 0,
  fold_rate: 1 / 3,
  error_rate: 0,
  avg_duration_ms: 25,
  schema_bytes: 512,
  effective_state: "folded",
  default_state: "folded",
  pin_override: "default",
  sensitive_locked: false,
  recommendation: "none",
  visibility: "allowed",
  description: "Quiet tool description.",
};

const mcpUsage: CapabilityUsageEntry = {
  ...quietTool,
  name: "figma-mcp",
  kind: "mcp_server",
  source: "external_mcp",
  calls_total: 9,
  calls_direct: 9,
  calls_folded: 0,
  fold_rate: 0,
  schema_bytes: 0,
  effective_state: "excluded",
  default_state: "excluded",
};

const mcpState: ManagedMCPServers = {
  extensions_available: true,
  mcp_servers: [
    {
      name: "figma-mcp",
      source: "custom",
      transport: "stdio",
      command: "npx",
      enabled: true,
      pin_mode: "default",
      env_keys: ["FIGMA_TOKEN"],
      has_secrets: true,
    },
  ],
};

function props(overrides: Partial<PersonaToolsMcpSectionProps> = {}): PersonaToolsMcpSectionProps {
  return {
    scene: "main",
    usageLoading: false,
    usageError: "",
    usageUnsupported: false,
    toolEntries: [quietTool],
    mcpUsageByName: new Map([[mcpUsage.name, mcpUsage]]),
    mcpState,
    mcpLoading: false,
    mcpError: "",
    mcpUnsupported: false,
    installedExtensions: null,
    busyKey: null,
    onSetToolPin: vi.fn(async () => {}),
    onToggleToolVisibility: vi.fn(async () => {}),
    onSaveMCPServer: vi.fn(async () => {}),
    onRetryUsage: vi.fn(),
    onRetryMcp: vi.fn(),
    ...overrides,
  };
}

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

async function renderSection(overrides: Partial<PersonaToolsMcpSectionProps> = {}) {
  await act(async () => {
    root.render(<PersonaToolsMcpSection {...props(overrides)} />);
  });
  await flush();
}

async function click(element: HTMLElement) {
  await act(async () => element.click());
  await flush();
}

async function enterSearch(input: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await flush();
}

function toolsAdvancedToggle() {
  const toggle = host.querySelector<HTMLButtonElement>('[data-testid="cap-tools-advanced-toggle"]');
  expect(toggle).not.toBeNull();
  return toggle!;
}

function expectToolsAdvancedOpen(open: boolean) {
  const toggle = toolsAdvancedToggle();
  expect(toggle.getAttribute("aria-expanded")).toBe(String(open));
  const body = document.getElementById(toggle.getAttribute("aria-controls") || "");
  expect(body).not.toBeNull();
  expect(body!.closest("[inert]") !== null).toBe(!open);
}

beforeEach(async () => {
  await initI18n("en");
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  });
  vi.stubGlobal("IntersectionObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("PersonaToolsMcpSection progressive disclosure", () => {
  it("folds expert controls and diagnostics by default without hiding core actions or nesting folds", async () => {
    await renderSection();

    expectToolsAdvancedOpen(false);
    expect(host.querySelector('[data-cap-tool-metrics="quiet_tool"]')).toBeNull();
    expect(host.querySelector('[data-cap-tool-detail="quiet_tool"]')).toBeNull();
    expect(host.querySelector('[data-cap-state-badge="quiet_tool"]')?.textContent).toBe("Default · On demand");
    expect(host.querySelector('[data-cap-pin-control="quiet_tool"]')).not.toBeNull();
    expect(host.querySelector('[data-cap-tool-row="quiet_tool"] [role="switch"]')).not.toBeNull();
    expect(host.querySelector('[data-settings-group="tools-mcp"] [data-group-title] button[aria-expanded]')).toBeNull();

    await click(toolsAdvancedToggle());
    expectToolsAdvancedOpen(true);
    const advancedBody = document.getElementById(toolsAdvancedToggle().getAttribute("aria-controls") || "")!;
    expect(advancedBody.querySelector("[data-cap-tool-row]")).toBeNull();
    expect(advancedBody.querySelector("[data-cap-tool-sort]")).not.toBeNull();

    await click(host.querySelector<HTMLButtonElement>('[data-cap-tool-expand="quiet_tool"]')!);
    expect(host.querySelector('[data-cap-tool-detail="quiet_tool"]')?.textContent).toContain("Quiet tool description.");
    expect(host.querySelector('[data-cap-tool-metrics="quiet_tool"]')?.textContent).toContain("3 calls");
    expect(host.querySelector('[data-cap-tool-metrics="quiet_tool"]')?.textContent).toContain("512 B");

    await click(host.querySelector<HTMLButtonElement>('[data-testid="cap-tab-mcp"]')!);
    const row = host.querySelector<HTMLElement>('[data-cap-mcp-row="figma-mcp"]')!;
    expect(row.querySelector('[data-cap-mcp-expand="figma-mcp"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(row.querySelector('[data-cap-mcp-detail="figma-mcp"]')).toBeNull();
    expect(row.querySelector('[data-testid="cap-mcp-edit-figma-mcp"]')).not.toBeNull();
    expect(row.querySelector('[data-testid="cap-mcp-delete-figma-mcp"]')).not.toBeNull();
    expect(row.querySelector('[role="switch"]')).not.toBeNull();
    expect(row.textContent).not.toContain("FIGMA_TOKEN");
    expect(row.textContent).not.toContain("npx");
  });

  it("reveals the matching tool and MCP diagnostics on search", async () => {
    await renderSection();
    const toolSearch = host.querySelector<HTMLInputElement>('input[aria-label="Search Persona tools…"]')!;
    await enterSearch(toolSearch, "quiet");

    expectToolsAdvancedOpen(true);
    expect(host.querySelector<HTMLButtonElement>('[data-cap-tool-expand="quiet_tool"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-cap-tool-metrics="quiet_tool"]')).not.toBeNull();

    await click(host.querySelector<HTMLButtonElement>('[data-testid="cap-tab-mcp"]')!);
    const row = host.querySelector<HTMLElement>('[data-cap-mcp-row="figma-mcp"]')!;
    const mcpSearch = host.querySelector<HTMLInputElement>('input[aria-label="Search external MCP servers…"]')!;
    await enterSearch(mcpSearch, "figma");
    expect(row.querySelector('[data-cap-mcp-expand="figma-mcp"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(row.querySelector('[data-cap-mcp-detail="figma-mcp"]')?.textContent).toContain("stdio");
    expect(row.querySelector('[data-cap-mcp-detail="figma-mcp"]')?.textContent).toContain("npx");
    expect(row.querySelector('[data-cap-mcp-detail="figma-mcp"]')?.textContent).toContain("FIGMA_TOKEN");
    expect(row.querySelector('[data-testid="cap-mcp-edit-figma-mcp"]')).not.toBeNull();
  });

  it("reveals errors automatically while keeping the alert visible after a manual fold", async () => {
    await renderSection({
      toolEntries: [{ ...quietTool, calls_error: 1, error_rate: 1 / 3 }],
    });

    expectToolsAdvancedOpen(true);
    expect(host.querySelector('[data-cap-tool-attention="quiet_tool"]')?.textContent).toContain("Err");
    const rowToggle = host.querySelector<HTMLButtonElement>('[data-cap-tool-expand="quiet_tool"]')!;
    expect(rowToggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-cap-tool-metrics="quiet_tool"]')).not.toBeNull();

    await click(toolsAdvancedToggle());
    await click(rowToggle);
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 500));
    });
    await flush();
    expectToolsAdvancedOpen(false);
    expect(rowToggle.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-cap-tool-attention="quiet_tool"]')?.textContent).toContain("Err");
  });

  it("reveals non-default overrides without moving the pin controls into the fold", async () => {
    await renderSection({
      toolEntries: [{ ...quietTool, effective_state: "eager", pin_override: "pinned" }],
    });

    expectToolsAdvancedOpen(true);
    expect(host.querySelector<HTMLButtonElement>('[data-cap-tool-expand="quiet_tool"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector('[data-cap-default-ref="quiet_tool"]')?.textContent).toContain("On demand");
    expect(host.querySelector('[data-cap-pin-control="quiet_tool"]')).not.toBeNull();
    expect(host.querySelector('[data-cap-tool-detail="quiet_tool"]')?.textContent).toContain("Default policy");
  });

  it("reveals only the sibling advanced toolbar for a direct tools-mcp anchor", async () => {
    history.replaceState(null, "", "/settings?tab=skills#tools-mcp");
    await renderSection();

    expectToolsAdvancedOpen(true);
    expect(host.querySelector<HTMLButtonElement>('[data-cap-tool-expand="quiet_tool"]')?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-cap-pin-control="quiet_tool"]')).not.toBeNull();
  });
});
