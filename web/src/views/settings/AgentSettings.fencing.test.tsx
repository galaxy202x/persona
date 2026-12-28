// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { AgentSetting } from "../../lib/agent-settings";
import { createPrng } from "../../test/mbt-engine";

interface DeferredCall {
  path: string;
  method: string;
  json?: { key: string; value: unknown };
  signal?: AbortSignal;
  epoch: number;
  resolve: (v: unknown) => void;
  reject: (e: unknown) => void;
}

const state = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  calls: [] as DeferredCall[],
  toasts: [] as { text: string; tone?: string }[],
  tagEpoch: 1,
  machines: [
    { id: "m-1", name: "Work", online: true },
    { id: "m-2", name: "Home", online: true },
  ],
}));

const setOwner = (next: string) => {
  state.currentOwner = next;
  state.ownerListeners.forEach((fn) => fn());
};

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => state.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    state.ownerListeners.add(listener);
    return () => state.ownerListeners.delete(listener);
  },
  api: (path: string, init?: { method?: string; json?: { key: string; value: unknown }; signal?: AbortSignal }) =>
    new Promise((resolve, reject) => {
      state.calls.push({
        path,
        method: init?.method ?? "GET",
        json: init?.json,
        signal: init?.signal,
        epoch: state.tagEpoch,
        resolve,
        reject,
      });
    }),
}));

vi.mock("../../lib/current-assistant", () => ({
  useScopedMachines: () => state.machines,
}));
vi.mock("./ClaudeDirs", () => ({ ClaudeDirs: () => null }));
vi.mock("./LiveReplies", () => ({ LiveReplies: () => null }));
vi.mock("../DefaultLauncherHealthBanner", () => ({ DefaultLauncherHealthBanner: () => null }));
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => state.toasts.push({ text, tone }),
}));

const { AgentSettings } = await import("./AgentSettings");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const row = (key: string, value: boolean | null, title = key): AgentSetting => ({
  key,
  title,
  detail: "",
  type: "bool",
  default: false,
  value,
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const sw = (label: string) => host.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${label}"]`);
const machineSelect = () =>
  host.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-agentsettings.which_computer")}"]`);
const puts = () => state.calls.filter((c) => c.method === "PUT");
const gets = () => state.calls.filter((c) => c.method === "GET");

beforeEach(async () => {
  await initI18n("en");
  state.currentOwner = "owner-a";
  state.ownerListeners.clear();
  state.calls.length = 0;
  state.toasts.length = 0;
  state.tagEpoch = 1;
  localStorage.clear();
  localStorage.setItem("persona.agentSettings.applyAll", "0");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("AgentSettings concurrency and scope fencing", () => {
  it("blocks synchronous duplicate PUTs for the same key while still allowing concurrent different keys", async () => {
    act(() => root.render(<AgentSettings agent="claude" />));
    await flush();
    gets()[0]!.resolve({ settings: [row("optA", false), row("optB", false)] });
    await flush();

    // Synchronous double-click on optA sends only one PUT.
    act(() => {
      sw("optA")!.click();
      sw("optA")!.click();
    });
    expect(puts().filter((p) => p.json?.key === "optA")).toHaveLength(1);

    // Concurrent click on optB is still allowed.
    act(() => sw("optB")!.click());
    expect(puts().filter((p) => p.json?.key === "optB")).toHaveLength(1);
  });

  it("prevents Claude PUT completions from overwriting Codex settings on the same machine", async () => {
    act(() => root.render(<AgentSettings agent="claude" />));
    await flush();
    gets()[0]!.resolve({ settings: [row("sharedOpt", false, "Claude Opt")] });
    await flush();

    act(() => sw("Claude Opt")!.click());
    const claudePut = puts()[0]!;
    expect(claudePut.path).toContain("/claude-settings");

    // Switch agent prop from claude to codex on the SAME machine m-1.
    act(() => root.render(<AgentSettings agent="codex" />));
    await flush();
    const codexGet = gets().find((g) => g.path.includes("/codex-settings"))!;
    codexGet.resolve({ settings: [row("codexOpt", false, "Codex Only Opt")] });
    await flush();
    expect(host.textContent).toContain("Codex Only Opt");
    expect(sw("Codex Only Opt")?.disabled).toBe(false);

    // Late Claude PUT resolves -> MUST NOT overwrite Codex settings or show a toast!
    claudePut.resolve({ settings: [row("sharedOpt", true, "Claude Leaked Opt")] });
    await flush();
    expect(host.textContent).toContain("Codex Only Opt");
    expect(host.textContent).not.toContain("Claude Leaked Opt");
    expect(state.toasts).toHaveLength(0);
  });

  it("clears busy state and drops late PUT/pushToAll completions across machine switches, credentialOwner switches, and unmount", async () => {
    act(() => root.render(<AgentSettings agent="claude" />));
    await flush();
    gets()[0]!.resolve({ settings: [row("optA", false)] });
    await flush();

    act(() => sw("optA")!.click());
    const m1Put = puts()[0]!;

    // Switch machine from m-1 to m-2 -> optA on m-2 must NOT inherit m-1's busy spinner.
    act(() => {
      const sel = machineSelect()!;
      sel.value = "m-2";
      sel.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    gets().find((g) => g.path.includes("/m-2/"))!.resolve({ settings: [row("optA", false)] });
    await flush();
    expect(sw("optA")!.disabled).toBe(false);

    // Stale m-1 PUT rejects -> must NOT flip m-2 or emit a toast.
    m1Put.reject(new Error("m-1 failed"));
    await flush();
    expect(state.toasts).toHaveLength(0);

    // Start PUT on m-2, switch credentialOwner -> drops stale completion and reloads.
    act(() => sw("optA")!.click());
    const ownerAPut = puts().at(-1)!;
    await act(async () => setOwner("owner-b"));
    await flush();
    expect(sw("optA")).toBeNull();
    ownerAPut.resolve({ settings: [row("optA", true)] });
    await flush();
    expect(state.toasts).toHaveLength(0);

    // Load owner-b, trigger pushToAll, unmount -> resolving PUT must not toast.
    gets().at(-1)!.resolve({ settings: [row("optA", false)] });
    await flush();
    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-agentsettings.more", { title: "optA" })}"]`)!;
    act(() => moreBtn.click());
    await flush();
    const pushItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes(t("settings-agentsettings.push_all")),
    )!;
    act(() => pushItem.click());
    const pushPut = puts().at(-1)!;
    act(() => root.unmount());
    pushPut.resolve({});
    await flush();
    expect(state.toasts).toHaveLength(0);
  });

  it("maintains per-key lock and scope isolation across seeded random interleavings (MBT)", async () => {
    const hits = {
      dupKeyBlocked: 0,
      stalePutDropped: 0,
      staleGetDropped: 0,
      agentSwitch: 0,
      machineSwitch: 0,
      ownerSwitch: 0,
      unmountSettledSafely: 0,
      liveSaveToasted: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 5903);
      state.calls.length = 0;
      state.toasts.length = 0;
      localStorage.clear();
      localStorage.setItem("persona.agentSettings.applyAll", "0");
      state.currentOwner = "owner-a";
      let activeAgent: "claude" | "codex" = "claude";
      let activeMid = "m-1";
      let mounted = true;
      state.tagEpoch = 1;

      const renderCur = () => {
        act(() => root.render(<AgentSettings agent={activeAgent} />));
      };

      renderCur();
      await flush();

      for (let step = 0; step < 32; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (state.calls.length > 0 && rng.bool(0.7)) {
            const [op] = state.calls.splice(rng.int(state.calls.length), 1);
            const toastsBefore = state.toasts.length;
            if (rng.bool(0.4)) op!.reject(new Error("unm-err"));
            else op!.resolve({ settings: [row("optA", true, `Unm-${seed}-${step}`)] });
            await flush();
            expect(state.toasts.length).toBe(toastsBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            state.tagEpoch += 1;
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 15) {
          activeAgent = activeAgent === "claude" ? "codex" : "claude";
          state.tagEpoch += 1;
          hits.agentSwitch += 1;
          renderCur();
          await flush();
        } else if (roll < 27) {
          const sel = machineSelect();
          if (sel) {
            activeMid = activeMid === "m-1" ? "m-2" : "m-1";
            state.tagEpoch += 1;
            act(() => {
              sel.value = activeMid;
              sel.dispatchEvent(new Event("change", { bubbles: true }));
            });
            hits.machineSwitch += 1;
            await flush();
          }
        } else if (roll < 35) {
          state.tagEpoch += 1;
          await act(async () => setOwner(state.currentOwner === "owner-a" ? "owner-b" : "owner-a"));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 42) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          state.tagEpoch += 1;
        } else if (roll < 68) {
          const key = rng.bool(0.5) ? "optA" : "optB";
          const toggle = sw(key);
          if (toggle && !toggle.disabled) {
            const before = puts().filter((p) => p.json?.key === key).length;
            act(() => {
              toggle.click();
              toggle.click();
            });
            const after = puts().filter((p) => p.json?.key === key).length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.dupKeyBlocked += 1;
            await flush();
          } else {
            const liveGetIdx = state.calls.findIndex((c) => c.method === "GET" && c.epoch === state.tagEpoch);
            if (liveGetIdx >= 0) {
              const [op] = state.calls.splice(liveGetIdx, 1);
              op!.resolve({ settings: [row("optA", false), row("optB", false)] });
              await flush();
            }
          }
        } else if (state.calls.length > 0) {
          const stalePutIdx = state.calls.findIndex((c) => c.method === "PUT" && c.epoch !== state.tagEpoch);
          const staleIdx = stalePutIdx >= 0 ? stalePutIdx : state.calls.findIndex((c) => c.epoch !== state.tagEpoch);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(state.calls.length);
          const [op] = state.calls.splice(idx, 1);
          const isStale = op!.epoch !== state.tagEpoch;
          const fail = rng.bool(0.35);
          const marker = `Leak-${seed}-${step}-e${op!.epoch}`;
          const toastsBefore = state.toasts.length;

          if (fail) op!.reject(new Error(`err-${marker}`));
          else if (op!.method === "PUT") op!.resolve({ settings: [row(op!.json?.key ?? "optA", Boolean(op!.json?.value), isStale ? marker : (op!.json?.key ?? "optA"))] });
          else op!.resolve({ settings: [row("optA", false, isStale ? marker : "optA"), row("optB", false)] });
          await flush();

          if (isStale) {
            expect(state.toasts.length).toBe(toastsBefore);
            expect(host.textContent).not.toContain(marker);
            if (op!.method === "PUT") hits.stalePutDropped += 1;
            else hits.staleGetDropped += 1;
          } else if (op!.method === "PUT") {
            expect(state.toasts.length).toBe(toastsBefore + 1);
            hits.liveSaveToasted += 1;
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.append(host);
      root = createRoot(host);
    }

    expect(hits.dupKeyBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.stalePutDropped).toBeGreaterThanOrEqual(3);
    expect(hits.staleGetDropped).toBeGreaterThanOrEqual(3);
    expect(hits.agentSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.machineSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    expect(hits.liveSaveToasted).toBeGreaterThanOrEqual(4);
  });
});
