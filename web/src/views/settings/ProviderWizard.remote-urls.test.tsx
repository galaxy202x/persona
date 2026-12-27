// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { t } from "../../i18n";
import type { ProviderView } from "../../lib/providers";
import { resetReadiness } from "../../lib/readiness";
import { getState } from "../../lib/store";
import { LauncherDetailDialog } from "./ModelProviders";
import { ProviderWizard } from "./ProviderWizard";

vi.mock("./ClaudeAPIWarning", () => ({
  useClaudeAPIWarning: () => ({ warning: "", ready: true, loaded: true }),
  ClaudeAPIWarning: () => null,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Call = { method: string; path: string; body?: Record<string, unknown> };
let calls: Call[] = [];
let detailLauncher: ProviderView & { source: string } = {
  name: "local-gw",
  source: "persona",
  kind: "launcher",
  agent: "claude",
  api: "messages",
  base_url: "http://127.0.0.1:8088",
  remote_base_url: "https://gw.example.com",
  machine_base_urls: { mac: "https://mac.example.com" },
  model: "m1",
  models: [{ id: "m1" }],
  has_key: true,
  auth: "bearer",
};

const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

function hub(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const path = String(input).split("?")[0]!;
  const method = init?.method ?? "GET";
  const body = init?.body ? JSON.parse(String(init.body)) : undefined;
  calls.push({ method, path, body });
  if (path.endsWith("/launchers/presets")) return Promise.resolve(json({ presets: [] }));
  if (path.endsWith("/launchers/discover")) return Promise.resolve(json({ models: [{ id: "m1" }] }));
  if (path.endsWith("/launchers/test")) return Promise.resolve(json({ ok: true, ms: 40, model: "m1" }));
  if (path.includes("/launchers/") && method === "GET") return Promise.resolve(json({ launcher: detailLauncher }));
  if (path.includes("/launchers/") && method === "PUT") return Promise.resolve(json({ launcher: { name: body?.name ?? "local-gw", display_name: body?.display_name ?? "" } }));
  if (path.endsWith("/launchers") && method === "POST") return Promise.resolve(json({ launcher: { name: body?.name || "local-gw", display_name: body?.display_name ?? "" } }));
  return Promise.resolve(json({}));
}

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const text = () => document.body.textContent ?? "";

function setInput(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  act(() => {
    setter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function setSelect(el: HTMLSelectElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
  act(() => {
    setter.call(el, value);
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

function buttonByText(label: string) {
  return [...document.body.querySelectorAll("button")].find((b) => b.textContent?.trim() === label || b.textContent?.includes(label));
}

const MACHINES = [
  { id: "hub-box", name: "Studio Hub", online: true, kind: "local" },
  { id: "mac", name: "MacBook Pro", online: true, kind: "link" },
  { id: "work", name: "Work Linux", online: false, kind: "ssh" },
];

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  Object.assign(getState(), {
    features: ["builtin_presets", "launcher_auto_name", "launcher_scope"],
    machines: MACHINES,
  });
  calls = [];
  resetReadiness();
  vi.stubGlobal("fetch", vi.fn(hub));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

async function renderWizard(existing: ProviderView | "new") {
  const saved = vi.fn();
  const closed = vi.fn();
  act(() => root.render(<ProviderWizard existing={existing} onClose={closed} onSaved={saved} />));
  await flush();
  return { saved, closed };
}

describe("ProviderWizard remote_base_url and machine_base_urls", () => {
  it("shows plain-language guidance and expands fields automatically for a loopback base URL without cross-computer addresses", async () => {
    const loopbackProvider: ProviderView = {
      name: "local-gw",
      kind: "launcher",
      agent: "claude",
      api: "messages",
      base_url: "http://127.0.0.1:8088",
      model: "m1",
      models: [{ id: "m1" }],
      has_key: true,
      auth: "bearer",
      share: "all",
    };
    await renderWizard(loopbackProvider);

    const hint = document.body.querySelector('[data-testid="loopback-base-url-hint"]');
    expect(hint).not.toBeNull();
    expect(hint!.textContent).not.toMatch(/loopback|err_scope_loopback|remote_base_url/i);

    // Remote URL input should already be visible without needing an extra click.
    const remoteInput = document.body.querySelector<HTMLInputElement>('[data-provider-field="remote_base_url"] input');
    expect(remoteInput).not.toBeNull();

    // Entering a valid cross-computer address clears the warning guidance.
    setInput(remoteInput!, "https://gw.example.com");
    await flush();
    expect(document.body.querySelector('[data-testid="loopback-base-url-hint"]')).toBeNull();
  });

  it("keeps cross-computer address fields collapsed by default for a non-loopback base URL without overrides", async () => {
    const publicProvider: ProviderView = {
      name: "public-gw",
      kind: "launcher",
      agent: "claude",
      api: "messages",
      base_url: "https://gw.example.com",
      model: "m1",
      models: [{ id: "m1" }],
      has_key: true,
      auth: "bearer",
      share: "all",
    };
    await renderWizard(publicProvider);

    expect(document.body.querySelector('[data-testid="loopback-base-url-hint"]')).toBeNull();
    const toggle = buttonByText(t("settings-providerwizard.remote_urls_title"));
    expect(toggle).toBeDefined();
    expect(toggle!.getAttribute("aria-expanded")).toBe("false");
    expect(document.body.querySelector('[data-provider-field="remote_base_url"] input')).toBeNull();

    // Expanding reveals the fields on demand.
    act(() => toggle!.click());
    await flush();
    expect(toggle!.getAttribute("aria-expanded")).toBe("true");
    expect(document.body.querySelector('[data-provider-field="remote_base_url"] input')).not.toBeNull();
  });

  it("hydrates existing remote_base_url and machine_base_urls (preserving unknown machine_id) and sends exact PUT payloads for add, edit, remove, and clear", async () => {
    const existing: ProviderView = {
      name: "gate",
      kind: "launcher",
      agent: "claude",
      api: "messages",
      base_url: "http://127.0.0.1:8088",
      remote_base_url: "https://gw.example.com",
      machine_base_urls: {
        work: "https://work-old.example.com",
        "unknown-dev": "http://198.51.100.42:8088",
      },
      model: "m1",
      models: [{ id: "m1" }],
      has_key: true,
      auth: "bearer",
      share: "all",
    };
    await renderWizard(existing);

    const remoteInput = document.body.querySelector<HTMLInputElement>('[data-provider-field="remote_base_url"] input')!;
    expect(remoteInput.value).toBe("https://gw.example.com");

    const rows = [...document.body.querySelectorAll('[data-testid="machine-base-url-row"]')];
    expect(rows).toHaveLength(2);
    const selects = rows.map((r) => r.querySelector<HTMLSelectElement>("select")!);
    const inputs = rows.map((r) => r.querySelector<HTMLInputElement>("input")!);
    expect(selects.map((s) => s.value)).toEqual(["unknown-dev", "work"]);
    expect(inputs.map((i) => i.value)).toEqual(["http://198.51.100.42:8088", "https://work-old.example.com"]);

    // Edit work's URL, add a new row for mac, keep unknown-dev untouched.
    setInput(inputs[1], "  https://work-new.example.com  ");
    const addBtn = buttonByText(t("settings-providerwizard.machine_url_add"))!;
    act(() => addBtn.click());
    await flush();

    const rowsAfterAdd = [...document.body.querySelectorAll('[data-testid="machine-base-url-row"]')];
    expect(rowsAfterAdd).toHaveLength(3);
    const addedSelect = rowsAfterAdd[2].querySelector<HTMLSelectElement>("select")!;
    const addedInput = rowsAfterAdd[2].querySelector<HTMLInputElement>("input")!;
    setSelect(addedSelect, "mac");
    setInput(addedInput, " http://198.51.100.88:9000 ");
    await flush();

    // Save and verify PUT payload preserves unknown-dev (omitted from patch) and sends changed entries trimmed.
    const saveBtn = buttonByText(t("common.save"))!;
    expect(saveBtn.disabled).toBe(false);
    act(() => saveBtn.click());
    await flush();

    const put = calls.find((c) => c.method === "PUT" && c.path.endsWith("/launchers/gate"));
    expect(put).toBeDefined();
    expect(put!.body).not.toHaveProperty("remote_base_url");
    expect(put!.body!.machine_base_urls).toEqual({
      work: "https://work-new.example.com",
      mac: "http://198.51.100.88:9000",
    });
  });

  it("clears remote_base_url and removed machine_base_urls by sending empty strings on PUT", async () => {
    const existing: ProviderView = {
      name: "gate",
      kind: "launcher",
      agent: "claude",
      api: "messages",
      base_url: "http://127.0.0.1:8088",
      remote_base_url: "https://gw.example.com",
      machine_base_urls: {
        mac: "https://mac.example.com",
        work: "https://work.example.com",
      },
      model: "m1",
      models: [{ id: "m1" }],
      has_key: true,
      auth: "bearer",
      share: "all",
    };
    await renderWizard(existing);

    const remoteInput = document.body.querySelector<HTMLInputElement>('[data-provider-field="remote_base_url"] input')!;
    setInput(remoteInput, "");

    // Remove the mac row via its remove button, keep work.
    const firstRow = document.body.querySelector('[data-testid="machine-base-url-row"]')!;
    const removeBtn = firstRow.querySelector<HTMLButtonElement>("button")!;
    act(() => removeBtn.click());
    await flush();

    const saveBtn = buttonByText(t("common.save"))!;
    act(() => saveBtn.click());
    await flush();

    const put = calls.find((c) => c.method === "PUT" && c.path.endsWith("/launchers/gate"));
    expect(put).toBeDefined();
    expect(put!.body!.remote_base_url).toBe("");
    expect(put!.body!.machine_base_urls).toEqual({ mac: "" });
  });

  it("validates invalid URLs, empty computer selection, and duplicate computers and disables Save", async () => {
    const existing: ProviderView = {
      name: "gate",
      kind: "launcher",
      agent: "claude",
      api: "messages",
      base_url: "http://127.0.0.1:8088",
      model: "m1",
      models: [{ id: "m1" }],
      has_key: true,
      auth: "bearer",
      share: "all",
    };
    await renderWizard(existing);

    const remoteInput = document.body.querySelector<HTMLInputElement>('[data-provider-field="remote_base_url"] input')!;
    const saveBtn = () => buttonByText(t("common.save"))!;

    setInput(remoteInput, "ftp://invalid.example.com");
    await flush();
    expect(saveBtn().disabled).toBe(true);
    expect(remoteInput.getAttribute("aria-invalid")).toBe("true");

    // Fix remote URL, then test duplicate machine overrides.
    setInput(remoteInput, "https://gw.example.com");
    await flush();
    expect(saveBtn().disabled).toBe(false);

    const addBtn = buttonByText(t("settings-providerwizard.machine_url_add"))!;
    act(() => addBtn.click());
    act(() => addBtn.click());
    await flush();

    const rows = [...document.body.querySelectorAll('[data-testid="machine-base-url-row"]')];
    expect(rows).toHaveLength(2);
    const s0 = rows[0].querySelector<HTMLSelectElement>("select")!;
    const i0 = rows[0].querySelector<HTMLInputElement>("input")!;
    const s1 = rows[1].querySelector<HTMLSelectElement>("select")!;
    const i1 = rows[1].querySelector<HTMLInputElement>("input")!;

    setSelect(s0, "mac");
    setInput(i0, "https://mac1.example.com");
    setSelect(s1, "mac");
    setInput(i1, "https://mac2.example.com");
    await flush();
    expect(saveBtn().disabled).toBe(true);
    expect(text()).toContain(t("lib-providers.machine_url_duplicate"));

    // Empty machine key also blocks Save.
    setSelect(s1, "");
    await flush();
    expect(saveBtn().disabled).toBe(true);

    // Invalid URL on row also blocks Save.
    setSelect(s1, "work");
    setInput(i1, "https://user:pass@work.example.com");
    await flush();
    expect(saveBtn().disabled).toBe(true);

    // Fixing both re-enables Save.
    setInput(i1, "https://work.example.com");
    await flush();
    expect(saveBtn().disabled).toBe(false);
  });

  it("shows configured remote_base_url and machine_base_urls in LauncherDetailDialog", async () => {
    act(() => root.render(<LauncherDetailDialog name="local-gw" onClose={() => {}} onChanged={() => {}} onEdit={() => {}} />));
    await flush();
    expect(text()).toContain("https://gw.example.com");
    expect(text()).toContain("MacBook Pro");
    expect(text()).toContain("https://mac.example.com");
  });

  it("provides plain-language en, zh-Hans, and ja translations without internal jargon", () => {
    const localesDir = join(__dirname, "../../i18n/locales");
    const wizardKeys = [
      "remote_urls_title",
      "remote_urls_optional",
      "remote_urls_configured",
      "remote_url_loopback_hint",
      "remote_base_url",
      "remote_base_url_hint",
      "machine_base_urls",
      "machine_base_urls_hint",
      "machine_url_add",
      "machine_url_computer",
      "machine_url_select",
      "machine_url_address",
      "machine_url_remove",
      "machine_url_offline",
      "machine_url_unknown",
      "machine_url_cleared",
      "machine_url_no_computers",
    ];
    const libKeys = ["machine_url_pick_machine", "machine_url_duplicate"];
    const settingsKeys = ["remote_base_url", "machine_base_urls"];

    for (const lang of ["en", "zh-Hans", "ja"] as const) {
      const wizard = JSON.parse(readFileSync(join(localesDir, lang, "settings-providerwizard.json"), "utf8")) as Record<string, string>;
      const lib = JSON.parse(readFileSync(join(localesDir, lang, "lib-providers.json"), "utf8")) as Record<string, string>;
      const settings = JSON.parse(readFileSync(join(localesDir, lang, "settings.json"), "utf8")) as Record<string, string>;
      for (const k of wizardKeys) {
        expect(wizard[k], `${lang}/settings-providerwizard.${k}`).toBeTruthy();
        expect(wizard[k], `${lang}/settings-providerwizard.${k} jargon`).not.toMatch(/loopback|err_scope_loopback|remote_base_url|machine_base_urls/i);
      }
      for (const k of libKeys) {
        expect(lib[k], `${lang}/lib-providers.${k}`).toBeTruthy();
      }
      for (const k of settingsKeys) {
        expect(settings[k], `${lang}/settings.${k}`).toBeTruthy();
      }
    }
  });
});
