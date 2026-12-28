// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { CLIENT_PROTOCOL, MIN_HUB_PROTOCOL, resetClientCompatRefusal, setToken } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { BackgroundAiPage } from "./BackgroundAiPage";

const managerMock = vi.hoisted(() => ({ current: "" }));
const patchAssistantMock = vi.hoisted(() => vi.fn());

vi.mock("../../lib/manager-choice", async (original) => ({
  ...await original<typeof import("../../lib/manager-choice")>(),
  useShownManager: () => managerMock.current,
}));
vi.mock("../../lib/store", async (original) => ({
  ...await original<typeof import("../../lib/store")>(),
  patchAssistant: (...args: unknown[]) => patchAssistantMock(...args),
}));

let prevActEnv: boolean | undefined;

async function waitForCondition(check: () => boolean, attempts = 25): Promise<void> {
  for (let i = 0; i < attempts; i++) {
    if (check()) return;
    await act(async () => { await Promise.resolve(); });
  }
  expect(check()).toBe(true);
}

beforeEach(async () => {
  const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
  prevActEnv = g.IS_REACT_ACT_ENVIRONMENT;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  managerMock.current = "";
  patchAssistantMock.mockReset();
  await initI18n("en");
  setToken("test-token");
});

afterEach(async () => {
  const g = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean };
  g.IS_REACT_ACT_ENVIRONMENT = prevActEnv;
  vi.unstubAllGlobals();
  resetClientCompatRefusal();
  setToken("");
  await initI18n("zh-Hans");
});

describe("BackgroundAiPage transport", () => {
  it("sends Authorization and client protocol headers on load and PUT, and rejects malformed HTTP 200 saves without patching state", async () => {
    let getAssistantResponse = () => new Response(JSON.stringify({ inbox_triage_enabled: false }), { status: 200, headers: { "Content-Type": "application/json" } });
    let putResponse = () => new Response("not-json-body", { status: 200, headers: { "Content-Type": "text/plain" } });
    const fetcher = vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (u.endsWith("/api/v1/model-config")) {
        return new Response(JSON.stringify({ purposes: [], providers: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (u.endsWith("/api/v1/assistant") && (init?.method ?? "GET") === "GET") {
        return getAssistantResponse();
      }
      if (u.endsWith("/api/v1/assistant") && init?.method === "PUT") {
        return putResponse();
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetcher);

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    try {
      await act(async () => {
        root.render(createElement(BackgroundAiPage));
      });
      await waitForCondition(() => container.querySelector('button[role="switch"]') !== null);

      expect(fetcher).toHaveBeenCalledTimes(2);
      for (const [, init] of fetcher.mock.calls) {
        const headers = new Headers(init?.headers);
        expect(headers.get("Authorization")).toBe("Bearer test-token");
        expect(headers.get("X-Persona-Client-Protocol")).toBe(String(CLIENT_PROTOCOL));
        expect(headers.get("X-Persona-Min-Hub-Protocol")).toBe(String(MIN_HUB_PROTOCOL));
      }

      // Trigger toggle with malformed 200 response: must fail closed and NOT patch local state.
      const toggle = container.querySelector('button[role="switch"]') as HTMLButtonElement;
      expect(toggle.getAttribute("aria-checked")).toBe("false");
      await act(async () => { toggle.click(); });
      await waitForCondition(() => fetcher.mock.calls.length === 3 && toggle.disabled === false);
      expect(patchAssistantMock).not.toHaveBeenCalled();
      expect(toggle.getAttribute("aria-checked")).toBe("false");

      // Null-typed field in JSON HTTP 200 with an unrelated reread ({ ok: true }) fails closed without patching state.
      putResponse = () => new Response(JSON.stringify({ inbox_triage_enabled: null }), { status: 200, headers: { "Content-Type": "application/json" } });
      getAssistantResponse = () => new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      await act(async () => { toggle.click(); });
      await waitForCondition(() => fetcher.mock.calls.length === 5 && toggle.disabled === false);
      expect(patchAssistantMock).not.toHaveBeenCalled();
      expect(toggle.getAttribute("aria-checked")).toBe("false");

      // Valid JSON acknowledgement updates state and sends protocol headers + payload.
      putResponse = () => new Response(JSON.stringify({ inbox_triage_enabled: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      await act(async () => { toggle.click(); });
      await waitForCondition(() => patchAssistantMock.mock.calls.length === 1);
      const putInit = fetcher.mock.calls[5]?.[1];
      const putHeaders = new Headers(putInit?.headers);
      expect(putHeaders.get("X-Persona-Client-Protocol")).toBe(String(CLIENT_PROTOCOL));
      expect(JSON.parse(String(putInit?.body))).toEqual({ inbox_triage_enabled: true });
      expect(toggle.getAttribute("aria-checked")).toBe("true");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });

  it("reloads profile when shown manager changes and refuses editing when /assistant fails", async () => {
    let failAssistant = true;
    const fetcher = vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (u.endsWith("/api/v1/model-config")) {
        return new Response(JSON.stringify({ purposes: [], providers: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (u.endsWith("/api/v1/assistant")) {
        if (failAssistant) return new Response(JSON.stringify({ error: "unavailable" }), { status: 503, headers: { "Content-Type": "application/json" } });
        const mgr = new Headers(init?.headers).get(MANAGER_HEADER) ?? "default";
        return new Response(JSON.stringify({ inbox_triage_enabled: mgr === "mgr-b" }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetcher);

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    try {
      managerMock.current = "mgr-a";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => container.textContent?.includes("unavailable") === true);
      expect(container.querySelectorAll('button[role="switch"]').length).toBe(0);

      failAssistant = false;
      managerMock.current = "mgr-b";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => container.querySelector('button[role="switch"]')?.getAttribute("aria-checked") === "true");
      const lastAssistantCall = [...fetcher.mock.calls].reverse().find(([u]) => String(u).endsWith("/api/v1/assistant"));
      expect(new Headers(lastAssistantCall?.[1]?.headers).get(MANAGER_HEADER)).toBe("mgr-b");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });

  it("shows translation's own switch as the master one, with automatic mail translation under it", async () => {
    const reply = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
    const writes: [string, unknown][] = [];
    vi.stubGlobal("fetch", vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (init?.method === "PATCH" || init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { disabled?: boolean };
        writes.push([u, body]);
        return reply({ purpose: { id: "translate", revision: 3, can_disable: true, ...(body.disabled ? { disabled: true } : {}) } });
      }
      if (u.endsWith("/api/v1/model-config")) return reply({ purposes: [{ id: "translate", revision: 2, can_disable: true, fields: [] }], providers: [] });
      if (u.endsWith("/api/v1/assistant")) return reply({ inbox_translate_enabled: true });
      return reply({});
    }));
    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    const button = (label: string) => container.querySelector<HTMLButtonElement>(`button[role="switch"][aria-label="${label}"]`);
    try {
      managerMock.current = "mgr-a";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => button("Translation switch") !== null);
      expect(button("Translation switch")!.getAttribute("aria-checked")).toBe("true");
      expect(button("Translate new mail automatically")!.getAttribute("aria-checked")).toBe("true");
      await act(async () => button("Translation switch")!.click());
      await waitForCondition(() => button("Translation switch")!.getAttribute("aria-checked") === "false");
      expect(writes).toEqual([[expect.stringContaining("/model-config/purposes/translate"), { revision: 2, disabled: true }]]);
      expect(button("Translate new mail automatically")!.disabled).toBe(true);
      expect(container.textContent).toContain("Turn on Translation first");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });

  it("fences in-flight model saves across manager switches, sends X-Persona-Manager, and resets model busy/error state", async () => {
    const reply = (body: unknown, status = 200) =>
      new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    const providers = [
      { id: "prov-a", name: "Provider A", kind: "api", models: [{ id: "model-a1", name: "Model A1" }, { id: "model-a2", name: "Model A2" }] },
      { id: "prov-b", name: "Provider B", kind: "api", models: [{ id: "model-b1", name: "Model B1" }] },
    ];
    let resolvePatch!: (res: Response) => void;
    let patchManagerHeader: string | null = null;
    const patchStarted = new Promise<void>((resolve) => {
      vi.stubGlobal("fetch", vi.fn<typeof fetch>(async (url, init) => {
        const u = String(url);
        const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
        if (init?.method === "PATCH" && u.includes("/model-config/purposes/inbox.triage")) {
          patchManagerHeader = mgr;
          resolve();
          return await new Promise<Response>((r) => { resolvePatch = r; });
        }
        if (u.endsWith("/api/v1/model-config")) {
          if (mgr === "mgr-a") {
            return reply({
              purposes: [{ id: "inbox.triage", kind: "api", revision: 1, fields: ["provider", "model"], override: { provider: "prov-a", model: "model-a1" } }],
              providers,
            });
          }
          return reply({
            purposes: [{ id: "inbox.triage", kind: "api", revision: 7, fields: ["provider", "model"], override: { provider: "prov-b", model: "model-b1" } }],
            providers,
          });
        }
        if (u.endsWith("/api/v1/assistant")) return reply({ inbox_triage_enabled: true });
        if (u.endsWith("/api/v1/assistant/modules")) return reply({ enabled: [], disabled: [], opt_in: [], loaded: [], restart_required: false });
        return reply({});
      }));
    });

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    const selectOf = () => container.querySelector<HTMLSelectElement>('select[aria-label="Inbox triage and decisions model"]');
    try {
      managerMock.current = "mgr-a";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => selectOf()?.value === JSON.stringify(["prov-a", "model-a1"]));

      // Start model change on mgr-a and keep PATCH in flight.
      await act(async () => {
        const el = selectOf()!;
        const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
        setter.call(el, JSON.stringify(["prov-a", "model-a2"]));
        el.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await patchStarted;
      expect(patchManagerHeader).toBe("mgr-a");

      // Switch to mgr-b while mgr-a's PATCH is still pending.
      managerMock.current = "mgr-b";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => selectOf()?.value === JSON.stringify(["prov-b", "model-b1"]));
      expect(selectOf()!.disabled).toBe(false);

      // Late resolution from mgr-a must NOT overwrite mgr-b's purpose/model.
      await act(async () => {
        resolvePatch(reply({
          purpose: { id: "inbox.triage", kind: "api", revision: 2, fields: ["provider", "model"], override: { provider: "prov-a", model: "model-a2" } },
          providers,
        }));
      });
      await waitForCondition(() => selectOf() !== null);
      expect(selectOf()!.value).toBe(JSON.stringify(["prov-b", "model-b1"]));
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });

  it("clears prior manager model errors on manager switch and ignores late failures from the previous manager", async () => {
    const reply = (body: unknown, status = 200) =>
      new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    const providers = [
      { id: "prov-a", name: "Provider A", kind: "api", models: [{ id: "model-a1", name: "Model A1" }, { id: "model-a2", name: "Model A2" }] },
    ];
    let resolveSecondPatch!: (res: Response) => void;
    let patchCount = 0;
    vi.stubGlobal("fetch", vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      if (init?.method === "PATCH" && u.includes("/model-config/purposes/inbox.triage")) {
        patchCount += 1;
        if (patchCount === 1) return reply({ error: "mgr-a-model-boom" }, 500);
        return await new Promise<Response>((r) => { resolveSecondPatch = r; });
      }
      if (u.endsWith("/api/v1/model-config")) {
        return reply({
          purposes: [{ id: "inbox.triage", kind: "api", revision: 1, fields: ["provider", "model"], override: { provider: "prov-a", model: "model-a1" } }],
          providers,
        });
      }
      if (u.endsWith("/api/v1/assistant")) return reply({ inbox_triage_enabled: true });
      if (u.endsWith("/api/v1/assistant/modules")) return reply({ enabled: [], disabled: [], opt_in: [], loaded: [], restart_required: false });
      return reply({});
    }));

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    const selectOf = () => container.querySelector<HTMLSelectElement>('select[aria-label="Inbox triage and decisions model"]');
    const triggerChange = async (value: string) => {
      await act(async () => {
        const el = selectOf()!;
        const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
        setter.call(el, value);
        el.dispatchEvent(new Event("change", { bubbles: true }));
      });
    };
    try {
      managerMock.current = "mgr-a";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => selectOf() !== null);

      await triggerChange(JSON.stringify(["prov-a", "model-a2"]));
      await waitForCondition(() => container.textContent?.includes("mgr-a-model-boom") === true);

      // Switching to mgr-b must clear mgr-a's model error.
      managerMock.current = "mgr-b";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => selectOf() !== null);
      expect(container.textContent).not.toContain("mgr-a-model-boom");

      // Start an in-flight failure on mgr-b, switch to mgr-c, then let mgr-b fail: must not leak onto mgr-c.
      await triggerChange(JSON.stringify(["prov-a", "model-a2"]));
      await waitForCondition(() => patchCount === 2);
      managerMock.current = "mgr-c";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => selectOf() !== null);

      await act(async () => { resolveSecondPatch(reply({ error: "mgr-b-late-boom" }, 500)); });
      await waitForCondition(() => selectOf() !== null);
      expect(container.textContent).not.toContain("mgr-b-late-boom");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });

  it("fences in-flight recording module saves across manager switches", async () => {
    const reply = (body: unknown, status = 200) =>
      new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    let resolvePut!: (res: Response) => void;
    let putStarted = false;
    vi.stubGlobal("fetch", vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
      if (u.endsWith("/api/v1/assistant/modules") && init?.method === "PUT") {
        putStarted = true;
        return await new Promise<Response>((r) => { resolvePut = r; });
      }
      if (u.endsWith("/api/v1/assistant/modules")) {
        return reply(
          mgr === "mgr-a"
            ? { enabled: ["recording"], disabled: [], opt_in: [], loaded: ["recording"], restart_required: false }
            : { enabled: [], disabled: ["recording"], opt_in: [], loaded: [], restart_required: false },
        );
      }
      if (u.endsWith("/api/v1/model-config")) return reply({ purposes: [], providers: [] });
      if (u.endsWith("/api/v1/assistant")) return reply({ inbox_triage_enabled: false });
      return reply({});
    }));

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    const recSwitch = () => container.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Recording module"]');
    try {
      managerMock.current = "mgr-a";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => recSwitch()?.getAttribute("aria-checked") === "true");

      // Toggle recording off on mgr-a, keep PUT in flight.
      await act(async () => { recSwitch()!.click(); });
      await waitForCondition(() => putStarted);

      // Switch to mgr-b where recording is currently disabled.
      managerMock.current = "mgr-b";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => recSwitch()?.getAttribute("aria-checked") === "false");

      // Late mgr-a PUT response with enabled:["recording"] must NOT overwrite mgr-b's disabled state.
      await act(async () => {
        resolvePut(reply({ enabled: ["recording"], disabled: [], opt_in: [], loaded: ["recording"], restart_required: false }));
      });
      await waitForCondition(() => recSwitch() !== null);
      expect(recSwitch()!.getAttribute("aria-checked")).toBe("false");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });

  it("aborts stale reads and reloads modules and profile when another tab replaces credentials", async () => {
    const reply = (body: unknown, status = 200) =>
      new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    let tokenAModulesSignal: AbortSignal | undefined;
    let resolveTokenAModules!: (res: Response) => void;
    let tokenAModulesStarted = false;

    const fetcher = vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      const auth = new Headers(init?.headers).get("Authorization");
      if (u.endsWith("/api/v1/assistant/modules")) {
        if (auth === "Bearer token-a") {
          tokenAModulesStarted = true;
          tokenAModulesSignal = init?.signal ?? undefined;
          return await new Promise<Response>((resolve, reject) => {
            resolveTokenAModules = resolve;
            init?.signal?.addEventListener("abort", () => reject(new DOMException("Aborted", "AbortError")), { once: true });
          });
        }
        return reply({ enabled: ["recording"], disabled: [], opt_in: [], loaded: ["recording"], restart_required: false });
      }
      if (u.endsWith("/api/v1/model-config")) return reply({ purposes: [], providers: [] });
      if (u.endsWith("/api/v1/assistant")) return reply({ inbox_triage_enabled: auth === "Bearer token-b" });
      return reply({});
    });
    vi.stubGlobal("fetch", fetcher);

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    const recSwitch = () => container.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Recording module"]');
    const triageSwitch = () => container.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Inbox triage and decisions switch"]');
    try {
      setToken("token-a");
      managerMock.current = "mgr-a";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => tokenAModulesStarted && triageSwitch() !== null);
      expect(triageSwitch()!.getAttribute("aria-checked")).toBe("false");
      expect(recSwitch()).toBeNull();

      // Simulate another browser tab replacing the stored credential while Settings stays mounted.
      await act(async () => {
        localStorage.setItem("persona.token", "token-b");
        window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "token-b" }));
      });
      await waitForCondition(() => recSwitch() !== null);

      expect(tokenAModulesSignal?.aborted).toBe(true);
      expect(recSwitch()!.getAttribute("aria-checked")).toBe("true");
      expect(recSwitch()!.disabled).toBe(false);
      expect(triageSwitch()!.getAttribute("aria-checked")).toBe("true");

      // A late non-aborted resolution from token-a must not overwrite token-b's modules.
      await act(async () => {
        resolveTokenAModules(reply({ enabled: [], disabled: ["recording"], opt_in: [], loaded: [], restart_required: false }));
      });
      await waitForCondition(() => recSwitch() !== null);
      expect(recSwitch()!.getAttribute("aria-checked")).toBe("true");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });

  it("resets in-flight switch and model busy flags and reloads cleanly when another tab replaces credentials during saves", async () => {
    const reply = (body: unknown, status = 200) =>
      new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
    const providers = [
      { id: "prov-a", name: "Provider A", kind: "api", models: [{ id: "model-a1", name: "Model A1" }, { id: "model-a2", name: "Model A2" }] },
      { id: "prov-b", name: "Provider B", kind: "api", models: [{ id: "model-b1", name: "Model B1" }] },
    ];
    let resolveTokenAPut!: (res: Response) => void;
    let resolveTokenAPatch!: (res: Response) => void;
    let tokenAPutStarted = false;
    let tokenAPatchStarted = false;

    vi.stubGlobal("fetch", vi.fn<typeof fetch>(async (url, init) => {
      const u = String(url);
      const auth = new Headers(init?.headers).get("Authorization");
      if (u.endsWith("/api/v1/assistant") && init?.method === "PUT") {
        tokenAPutStarted = true;
        return await new Promise<Response>((r) => { resolveTokenAPut = r; });
      }
      if (u.includes("/model-config/purposes/inbox.triage") && init?.method === "PATCH") {
        tokenAPatchStarted = true;
        return await new Promise<Response>((r) => { resolveTokenAPatch = r; });
      }
      if (u.endsWith("/api/v1/model-config")) {
        return reply({
          purposes: [{
            id: "inbox.triage",
            kind: "api",
            revision: auth === "Bearer token-b" ? 5 : 1,
            fields: ["provider", "model"],
            override: auth === "Bearer token-b"
              ? { provider: "prov-b", model: "model-b1" }
              : { provider: "prov-a", model: "model-a1" },
          }],
          providers,
        });
      }
      if (u.endsWith("/api/v1/assistant")) return reply({ inbox_triage_enabled: auth === "Bearer token-b" });
      if (u.endsWith("/api/v1/assistant/modules")) return reply({ enabled: [], disabled: [], opt_in: [], loaded: [], restart_required: false });
      return reply({});
    }));

    const container = document.createElement("div");
    document.body.appendChild(container);
    const root = createRoot(container);
    const triageSwitch = () => container.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Inbox triage and decisions switch"]');
    const modelSelect = () => container.querySelector<HTMLSelectElement>('select[aria-label="Inbox triage and decisions model"]');
    try {
      setToken("token-a");
      managerMock.current = "mgr-a";
      await act(async () => { root.render(createElement(BackgroundAiPage)); });
      await waitForCondition(() => triageSwitch() !== null && modelSelect() !== null);

      // Start both a switch PUT and a model PATCH under token-a and leave them pending.
      await act(async () => { triageSwitch()!.click(); });
      await act(async () => {
        const el = modelSelect()!;
        const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
        setter.call(el, JSON.stringify(["prov-a", "model-a2"]));
        el.dispatchEvent(new Event("change", { bubbles: true }));
      });
      await waitForCondition(() => tokenAPutStarted && tokenAPatchStarted);
      expect(triageSwitch()!.disabled).toBe(true);
      expect(modelSelect()!.disabled).toBe(true);

      // Replace credentials in another tab while both saves are in flight.
      await act(async () => {
        localStorage.setItem("persona.token", "token-b");
        window.dispatchEvent(new StorageEvent("storage", { key: "persona.token", newValue: "token-b" }));
      });
      await waitForCondition(() => modelSelect()?.value === JSON.stringify(["prov-b", "model-b1"]));

      // Stale token-a saves finish after credential swap: controls must NOT remain stuck busy or receive stale data/errors.
      await act(async () => {
        resolveTokenAPut(reply({ error: "token-a-put-boom" }, 500));
        resolveTokenAPatch(reply({
          purpose: { id: "inbox.triage", kind: "api", revision: 2, fields: ["provider", "model"], override: { provider: "prov-a", model: "model-a2" } },
          providers,
        }));
      });
      await waitForCondition(() => triageSwitch() !== null);
      expect(triageSwitch()!.disabled).toBe(false);
      expect(modelSelect()!.disabled).toBe(false);
      expect(triageSwitch()!.getAttribute("aria-checked")).toBe("true");
      expect(modelSelect()!.value).toBe(JSON.stringify(["prov-b", "model-b1"]));
      expect(container.textContent).not.toContain("token-a-put-boom");
    } finally {
      await act(async () => root.unmount());
      container.remove();
    }
  });
});
