// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({
    matches: false, media, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { t } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import type { ImportedProvider, ImportResult } from "../../lib/providers";
import { getState } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";
import { ProviderImport } from "./ProviderImport";

interface ApiCall {
  id: number;
  method: "GET" | "POST";
  path: string;
  machine: string;
  alias?: string;
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, options?: { method?: string; json?: { machine?: string; alias?: string }; signal?: AbortSignal }) =>
      new Promise((resolve, reject) => {
        const method: "GET" | "POST" = options?.method === "POST" ? "POST" : "GET";
        const url = new URL(`https://example.test${path}`);
        const machine = method === "GET" ? (url.searchParams.get("machine") ?? "") : (options?.json?.machine ?? "");
        const alias = method === "GET" ? (url.searchParams.get("alias") ?? undefined) : options?.json?.alias;
        const entry: ApiCall = {
          id: nextCallId++,
          method,
          path,
          machine,
          alias,
          owner: actual.credentialOwner(),
          signal: options?.signal,
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        calls.push(entry);
      }),
  };
});

vi.mock("../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      toasts.push({ text, tone });
    },
  };
});

const mkProvider = (name: string): ImportedProvider => ({
  name,
  base_url: "https://gw.example.com",
  auth: "bearer",
  has_key: true,
  model: "model-1",
  models: [{ id: "model-1" }],
  aliases: [name],
  sources: [{ alias: name, file: "~/.zshrc", hide: "none" }],
});

const BOTH_MACHINES: Machine[] = [
  { id: "laptop", name: "Laptop", online: true } as Machine,
  { id: "desk", name: "Desk", online: true } as Machine,
];

let host: HTMLDivElement;
let root: Root;

const importButton = () =>
  [...document.body.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
    b.textContent?.startsWith(t("settings-providerimport.import")),
  );

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  setToken("provider-import-init");
  Object.assign(getState(), { machines: BOTH_MACHINES });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("ProviderImport fencing", () => {
  it("reloads on credentialOwner switch with the same machine ID, aborts prior GET, and drops stale POST outcomes/toasts", async () => {
    await act(async () => setToken("pi-owner-a"));
    const ownerA = credentialOwner();
    const onClose = vi.fn();
    const onImported = vi.fn();

    await act(async () =>
      root.render(<ProviderImport open onClose={onClose} onImported={onImported} />),
    );
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", machine: "laptop", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    await act(async () => calls[0].resolve({ providers: [mkProvider("prov_owner_a")] }));
    expect(document.body.textContent).toContain("prov_owner_a");

    // Start POST import under Owner A.
    await act(async () => importButton()!.click());
    expect(calls).toHaveLength(2);
    const postA = calls[1];
    expect(postA).toMatchObject({ method: "POST", machine: "laptop", owner: ownerA });
    expect(importButton()!.disabled).toBe(true);

    // Switch credentialOwner while keeping the same machine ID ("laptop") in store.
    await act(async () => setPairedToken("pi-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);

    // Owner A's preview must disappear synchronously, and Owner B's GET must fire.
    expect(document.body.textContent).not.toContain("prov_owner_a");
    expect(calls).toHaveLength(3);
    expect(calls[2]).toMatchObject({ method: "GET", machine: "laptop", owner: ownerB });

    // Resolve Owner B's preview: Import button must NOT be locked by Owner A's in-flight POST.
    await act(async () => calls[2].resolve({ providers: [mkProvider("prov_owner_b")] }));
    expect(document.body.textContent).toContain("prov_owner_b");
    expect(importButton()!.disabled).toBe(false);

    // Owner A's late POST settlement (success) must NOT toast, call onImported, or close Owner B's dialog.
    await act(async () => postA.resolve({ created: ["prov_owner_a"], updated: [] } satisfies ImportResult));
    expect(toasts).toHaveLength(0);
    expect(onImported).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("drops stale removed machine selection on reopen instead of fetching a non-existent machine", async () => {
    await act(async () => setToken("pi-stale-machine"));
    const onClose = vi.fn();
    const onImported = vi.fn();

    await act(async () =>
      root.render(<ProviderImport open onClose={onClose} onImported={onImported} />),
    );
    expect(calls[0]).toMatchObject({ method: "GET", machine: "laptop" });

    // Close dialog, then remove "laptop" from the machine list and keep only "desk".
    await act(async () =>
      root.render(<ProviderImport open={false} onClose={onClose} onImported={onImported} />),
    );
    expect(calls[0].signal?.aborted).toBe(true);

    Object.assign(getState(), { machines: [{ id: "desk", name: "Desk", online: true } as Machine] });
    await act(async () =>
      root.render(<ProviderImport open onClose={onClose} onImported={onImported} />),
    );
    expect(calls[1]).toMatchObject({ method: "GET", machine: "desk" });
    expect(document.body.querySelector<HTMLSelectElement>("select")?.value).toBe("desk");
  });

  it("bounded seeded interleaving property holds across owner/machine switches, open/close, double-clicks, and unmount", async () => {
    const seeds = [31, 59, 83, 113, 151];
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitchSameMachine: 0,
      machineSwitch: 0,
      staleGetAborted: 0,
      crossOwnerPostDropped: 0,
      sameOwnerPostSucceeded: 0,
      sameOwnerPostFailed: 0,
      doubleClickBlocked: 0,
      unmountSameOwnerReported: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      Object.assign(getState(), { machines: BOTH_MACHINES });
      await act(async () => setPairedToken(`pi-init-s${seed}`));
      let curOwner = credentialOwner();
      let mounted = true;
      let open = true;
      let curMachine = "laptop";
      let ownerEpoch = 1;
      let viewEpoch = 1;
      let activeGetId: number | null = null;
      const model: {
        previewProvider: string | null;
        pendingOwnerPost: { callId: number; viewEpoch: number } | null;
        expectedImported: number;
        expectedClosed: number;
        expectedToasts: number;
      } = {
        previewProvider: null,
        pendingOwnerPost: null,
        expectedImported: 0,
        expectedClosed: 0,
        expectedToasts: 0,
      };

      const onClose = vi.fn();
      const onImported = vi.fn();

      interface Tracked {
        call: ApiCall;
        ownerEpoch: number;
        viewEpoch: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, ownerEpoch, viewEpoch });
            if (c.method === "GET") activeGetId = c.id;
          }
        }
      };

      await act(async () => root.render(<ProviderImport open={open} onClose={onClose} onImported={onImported} />));
      syncNewCalls();

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          if (req.call.method === "GET" && (!mounted || !open || req.viewEpoch !== viewEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const livePosts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "POST" && r.ownerEpoch === ownerEpoch,
        );
        expect(livePosts.length).toBeLessThanOrEqual(1);
        expect(onImported).toHaveBeenCalledTimes(model.expectedImported);
        expect(onClose).toHaveBeenCalledTimes(model.expectedClosed);
        expect(toasts.length).toBe(model.expectedToasts);

        if (!mounted || !open) return;
        const bodyText = document.body.textContent ?? "";
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner) {
            expect(bodyText).not.toContain(`prov_${req.call.owner}_${req.call.id}`);
          }
        }
        if (model.previewProvider) {
          expect(bodyText).toContain(model.previewProvider);
          const btn = importButton();
          expect(btn).toBeTruthy();
          expect(btn!.disabled).toBe(model.pendingOwnerPost !== null);
        }
      };

      for (let step = 0; step < 44; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && open && r.viewEpoch === viewEpoch);
        const curOwnerPost = pending.find((r) => r.call.method === "POST" && r.ownerEpoch === ownerEpoch);
        const staleReqs = pending.filter((r) => r !== liveGet && r !== curOwnerPost);
        const action = rng.int(100);

        if (!mounted) {
          if (pending.length > 0 && action < 60) {
            const req = rng.pick(pending);
            if (req.call.method === "GET") {
              expect(req.call.signal?.aborted).toBe(true);
              hits.staleGetAborted++;
              await act(async () => req.call.resolve({ providers: [mkProvider(`prov_${req.call.owner}_${req.call.id}`)] }));
            } else {
              const sameOwner = req.call.owner === curOwner;
              const succeed = rng.bool(0.6);
              if (sameOwner) {
                model.pendingOwnerPost = null;
                model.expectedToasts++;
                hits.unmountSameOwnerReported++;
                if (succeed) hits.sameOwnerPostSucceeded++;
                else hits.sameOwnerPostFailed++;
              } else {
                hits.crossOwnerPostDropped++;
              }
              await act(async () => {
                if (succeed) req.call.resolve({ created: ["ok"], updated: [] } satisfies ImportResult);
                else req.call.reject(new Error(`err-${req.call.id}`));
              });
            }
          } else {
            mounted = true;
            open = true;
            curMachine = "laptop";
            viewEpoch++;
            activeGetId = null;
            model.previewProvider = null;
            model.pendingOwnerPost = null;
            // New mount starts a fresh pending ref.
            ownerEpoch++;
            root = createRoot(host);
            await act(async () => root.render(<ProviderImport open={open} onClose={onClose} onImported={onImported} />));
            syncNewCalls();
          }
          continue;
        }

        if (action < 22 && liveGet) {
          if (rng.bool(0.8)) {
            const prov = `prov_${liveGet.call.owner}_${liveGet.call.id}`;
            model.previewProvider = prov;
            await act(async () => liveGet.call.resolve({ providers: [mkProvider(prov)] }));
          } else {
            model.previewProvider = null;
            await act(async () => liveGet.call.reject(new Error(`get-err-${liveGet.call.id}`)));
          }
        } else if (action < 42 && curOwnerPost) {
          const sameView = open && curOwnerPost.viewEpoch === viewEpoch;
          model.pendingOwnerPost = null;
          if (rng.bool(0.6)) {
            model.expectedToasts++;
            model.expectedImported++;
            if (sameView) model.expectedClosed++;
            hits.sameOwnerPostSucceeded++;
            await act(async () => curOwnerPost.call.resolve({ created: ["ok"], updated: [] } satisfies ImportResult));
          } else {
            if (!sameView) model.expectedToasts++;
            hits.sameOwnerPostFailed++;
            await act(async () => curOwnerPost.call.reject(new Error(`post-err-${curOwnerPost.call.id}`)));
          }
        } else if (action < 56 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
            await act(async () => req.call.resolve({ providers: [mkProvider(`prov_${req.call.owner}_${req.call.id}`)] }));
          } else {
            // Stale POST belongs to a prior owner or prior unmounted instance.
            if (req.call.owner === curOwner) {
              // Prior unmounted instance under same owner: still reports toast only.
              model.expectedToasts++;
              hits.unmountSameOwnerReported++;
            } else {
              hits.crossOwnerPostDropped++;
            }
            await act(async () => {
              if (rng.bool(0.5)) req.call.resolve({ created: ["stale"], updated: [] } satisfies ImportResult);
              else req.call.reject(new Error(`stale-err-${req.call.id}`));
            });
          }
        } else if (action < 70 && open && model.previewProvider && !model.pendingOwnerPost) {
          const btn = importButton();
          if (btn) {
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            await act(async () => {
              btn.click();
              if (doDouble) btn.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleClickBlocked++;
            syncNewCalls();
            const post = calls[calls.length - 1];
            model.pendingOwnerPost = { callId: post.id, viewEpoch };
          }
        } else if (action < 80) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          ownerEpoch++;
          viewEpoch++;
          activeGetId = null;
          curMachine = "laptop";
          model.previewProvider = null;
          model.pendingOwnerPost = null;
          hits.ownerSwitchSameMachine++;
          syncNewCalls();
        } else if (action < 88 && open) {
          const nextMachine = curMachine === "laptop" ? "desk" : "laptop";
          const sel = document.body.querySelector<HTMLSelectElement>("select");
          if (sel) {
            curMachine = nextMachine;
            viewEpoch++;
            activeGetId = null;
            model.previewProvider = null;
            hits.machineSwitch++;
            await act(async () => {
              sel.value = nextMachine;
              sel.dispatchEvent(new Event("change", { bubbles: true }));
            });
            syncNewCalls();
          }
        } else if (action < 93) {
          open = !open;
          viewEpoch++;
          activeGetId = null;
          model.previewProvider = null;
          await act(async () => root.render(<ProviderImport open={open} onClose={onClose} onImported={onImported} />));
          syncNewCalls();
        } else {
          mounted = false;
          viewEpoch++;
          activeGetId = null;
          model.previewProvider = null;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitchSameMachine).toBeGreaterThan(0);
    expect(hits.machineSwitch).toBeGreaterThan(0);
    expect(hits.staleGetAborted).toBeGreaterThan(0);
    expect(hits.crossOwnerPostDropped).toBeGreaterThan(0);
    expect(hits.sameOwnerPostSucceeded).toBeGreaterThan(0);
    expect(hits.sameOwnerPostFailed).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unmountSameOwnerReported).toBeGreaterThan(0);
  });
});
