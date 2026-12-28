// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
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

const toasts = vi.hoisted(() => [] as { text: string; tone?: string }[]);
vi.mock("../../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../../ui/atoms")>();
  return {
    ...real,
    toast: (text: string, tone?: string) => void toasts.push({ text, tone }),
  };
});

const storeTracker = vi.hoisted(() => ({ hubName: "", calls: [] as Array<Record<string, unknown>> }));
vi.mock("../store", async (orig) => {
  const real = await orig<typeof import("../store")>();
  return {
    ...real,
    share: (patch: Parameters<typeof real.share>[0]) => {
      storeTracker.calls.push(patch as Record<string, unknown>);
      if (typeof patch.hubName === "string") storeTracker.hubName = patch.hubName;
      real.share(patch);
    },
  };
});

import { initI18n } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";
import { setCsrf, setTransport } from "../api";
import { adminCatalog } from "../catalog";
import { share } from "../store";
import type { DoctorReport, MachinesView, Overview } from "../types";
import { OverviewPage } from "./Overview";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const setInput = (el: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

const baseOverview = (name = "Alpha Hub"): Overview => ({
  hub: {
    hub_id: "hub-1",
    name,
    name_set: true,
    default_name: "Default Hub",
    version: "1.0.0",
    started_at: "2026-12-28T00:00:00Z",
    os: "linux",
    arch: "amd64",
    container: false,
    can_restart: false,
  },
  listen: "127.0.0.1:8080",
  public_url: "https://hub.example",
  tls: null,
  endpoints: [],
  machines: { total: 1, online: 1 },
  devices: 1,
  restart: { required: false, reasons: [] },
});

const baseMachines = (): MachinesView => ({
  machines: [],
  tls: false,
  restart: { required: false, reasons: [] },
});

const doctorReport = (item: string): DoctorReport => ({
  items: [{ level: "ok", item, detail: `Detail for ${item}` }],
  next: [],
  ran_at: "2026-12-28T01:00:00Z",
});

const jsonResponse = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });

beforeEach(async () => {
  await initI18n("en", adminCatalog);
  setCsrf("csrf-token");
  storeTracker.hubName = "";
  storeTracker.calls.length = 0;
  share({ hubName: "" });
  toasts.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setTransport((url, init) => fetch(url, init));
  setCsrf("");
  document.body.innerHTML = "";
});

describe("Admin OverviewPage NameLine and Doctor fencing", () => {
  it("deduplicates NameLine PUT /hub submits and suppresses post-unmount hubName/toast leaks", async () => {
    const putGates: Array<{ name: string; resolve: (r: Response) => void }> = [];

    setTransport(async (url, init) => {
      if (url.endsWith("/overview") && init.method === "GET") return jsonResponse(baseOverview("Alpha Hub"));
      if (url.endsWith("/machines") && init.method === "GET") return jsonResponse(baseMachines());
      if (url.endsWith("/hub") && init.method === "PUT") {
        const body = JSON.parse(String(init.body ?? "{}")) as { name: string };
        return new Promise<Response>((resolve) => {
          putGates.push({ name: body.name, resolve });
        });
      }
      return jsonResponse({}, 404);
    });

    await act(async () => root.render(<OverviewPage />));
    await flush();

    // Enter rename mode.
    const renameBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Rename"]')!;
    await act(async () => renameBtn.click());

    const input = host.querySelector<HTMLInputElement>('input[aria-label="Server name"]')!;
    await act(async () => setInput(input, "Renamed Hub"));

    const form = input.closest("form")!;
    // Rapid double-submit (and Enter while busy) must fire ONLY ONE PUT /hub.
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(putGates).toHaveLength(1);
    expect(input.disabled).toBe(true);

    // Cancel must also be disabled while busy.
    const cancelBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "Cancel")!;
    expect(cancelBtn.disabled).toBe(true);

    // Unmount while PUT /hub is in flight: late settlement must NOT update shared hubName or emit toast.
    share({ hubName: "Other Hub" });
    act(() => root.unmount());
    await act(async () => putGates[0]!.resolve(jsonResponse({ name: "Renamed Hub", name_set: true })));
    await flush();
    expect(storeTracker.hubName).toBe("Other Hub");
    expect(toasts).toHaveLength(0);
  });

  it("deduplicates Doctor POST /doctor clicks and suppresses post-unmount error toasts", async () => {
    const doctorGates: Array<{ resolve: (r: Response) => void }> = [];

    setTransport(async (url, init) => {
      if (url.endsWith("/overview") && init.method === "GET") return jsonResponse(baseOverview("Alpha Hub"));
      if (url.endsWith("/machines") && init.method === "GET") return jsonResponse(baseMachines());
      if (url.endsWith("/doctor") && init.method === "POST") {
        return new Promise<Response>((resolve) => {
          doctorGates.push({ resolve });
        });
      }
      return jsonResponse({}, 404);
    });

    await act(async () => root.render(<OverviewPage />));
    await flush();

    const runBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Run check"))!;
    // Rapid double-click must issue only ONE POST /doctor.
    await act(async () => {
      runBtn.click();
      runBtn.click();
    });
    expect(doctorGates).toHaveLength(1);

    // Unmount while POST /doctor is pending: late error must NOT emit an error toast.
    act(() => root.unmount());
    await act(async () => doctorGates[0]!.resolve(jsonResponse({ error: "doctor failed" }, 500)));
    await flush();
    expect(toasts).toHaveLength(0);
  });

  it("enforces single-flight rename/doctor mutations and unmount isolation across seeded interleavings", async () => {
    const hits = {
      renameDuplicateBlocked: 0,
      doctorDuplicateBlocked: 0,
      renameSucceeded: 0,
      doctorSucceeded: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 7331);
      toasts.length = 0;

      interface PendingReq {
        kind: "hub-put" | "doctor-post";
        label: string;
        resolve: (r: Response) => void;
      }

      const pending: PendingReq[] = [];
      let mounted = true;
      let serverName = `Hub-${seed}-init`;

      setTransport(async (url, init) => {
        if (url.endsWith("/overview") && init.method === "GET") return jsonResponse(baseOverview(serverName));
        if (url.endsWith("/machines") && init.method === "GET") return jsonResponse(baseMachines());
        if (url.endsWith("/hub") && init.method === "PUT") {
          const body = JSON.parse(String(init.body ?? "{}")) as { name: string };
          return new Promise<Response>((resolve) => {
            pending.push({ kind: "hub-put", label: body.name, resolve });
          });
        }
        if (url.endsWith("/doctor") && init.method === "POST") {
          return new Promise<Response>((resolve) => {
            pending.push({ kind: "doctor-post", label: `Check-${seed}-${pending.length}`, resolve });
          });
        }
        return jsonResponse({}, 404);
      });

      await act(async () => root.render(<OverviewPage />));
      await flush();

      for (let step = 0; step < 20; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.75)) {
            const [req] = pending.splice(rng.int(pending.length), 1);
            const toastsBefore = toasts.length;
            const prevShared = storeTracker.hubName;
            if (rng.bool(0.4)) {
              await act(async () => req!.resolve(jsonResponse({ error: "unmounted-err" }, 500)));
            } else if (req!.kind === "hub-put") {
              await act(async () => req!.resolve(jsonResponse({ name: req!.label, name_set: true })));
            } else {
              await act(async () => req!.resolve(jsonResponse(doctorReport(req!.label))));
            }
            await flush();
            expect(toasts.length).toBe(toastsBefore);
            expect(storeTracker.hubName).toBe(prevShared);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            await act(async () => root.render(<OverviewPage />));
            await flush();
          }
          continue;
        }

        if (roll < 15) {
          share({ hubName: "Sentinel-Unmounted" });
          act(() => root.unmount());
          host.remove();
          mounted = false;
        } else if (roll < 42) {
          // Rename flow with synchronous double-submit.
          const renameBtn = host.querySelector<HTMLButtonElement>('button[aria-label="Rename"]');
          if (renameBtn) {
            await act(async () => renameBtn.click());
          }
          const input = host.querySelector<HTMLInputElement>('input[aria-label="Server name"]');
          if (input && !input.disabled) {
            await act(async () => setInput(input, `Hub-${seed}-s${step}`));
            const form = input.closest("form")!;
            const before = pending.filter((p) => p.kind === "hub-put").length;
            await act(async () => {
              form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
              form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
            });
            const after = pending.filter((p) => p.kind === "hub-put").length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.renameDuplicateBlocked += 1;
          }
        } else if (roll < 70) {
          // Doctor run with synchronous double-click.
          const docBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
            (b) => b.textContent?.includes("Run check") || b.textContent?.includes("Re-run"),
          );
          if (docBtn && !docBtn.disabled) {
            const before = pending.filter((p) => p.kind === "doctor-post").length;
            await act(async () => {
              docBtn.click();
              docBtn.click();
            });
            const after = pending.filter((p) => p.kind === "doctor-post").length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.doctorDuplicateBlocked += 1;
          }
        } else if (pending.length > 0) {
          const [req] = pending.splice(rng.int(pending.length), 1);
          const fail = rng.bool(0.35);
          if (fail) {
            await act(async () => req!.resolve(jsonResponse({ error: `err-${req!.label}` }, 500)));
          } else if (req!.kind === "hub-put") {
            serverName = req!.label;
            await act(async () => req!.resolve(jsonResponse({ name: req!.label, name_set: true })));
            hits.renameSucceeded += 1;
          } else {
            await act(async () => req!.resolve(jsonResponse(doctorReport(req!.label))));
            hits.doctorSucceeded += 1;
          }
          await flush();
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

    expect(hits.renameDuplicateBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.doctorDuplicateBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.renameSucceeded).toBeGreaterThanOrEqual(3);
    expect(hits.doctorSucceeded).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
