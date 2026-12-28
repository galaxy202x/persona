// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import type { LauncherQuotaAnswer } from "../../lib/quota";
import { createPrng } from "../../test/mbt-engine";
import { LauncherQuota } from "./LauncherQuota";

interface ApiCall {
  id: number;
  path: string;
  name: string;
  refresh: boolean;
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: LauncherQuotaAnswer) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
let nextCallId = 1;

function parseCall(path: string): { name: string; refresh: boolean } {
  const url = new URL(`https://example.test${path}`);
  const match = /^\/launchers\/([^/]+)\/quota$/.exec(url.pathname);
  return {
    name: match ? decodeURIComponent(match[1]) : "",
    refresh: url.searchParams.get("refresh") === "1",
  };
}

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, options?: { signal?: AbortSignal }) =>
      new Promise<LauncherQuotaAnswer>((resolve, reject) => {
        const parsed = parseCall(path);
        const entry: ApiCall = {
          id: nextCallId++,
          path,
          name: parsed.name,
          refresh: parsed.refresh,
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

const mkAnswer = (gatewayName: string, ratio = 0.4): LauncherQuotaAnswer => ({
  checked_at: "2026-12-28T12:00:00Z",
  quota: {
    gateway: gatewayName.toLowerCase(),
    gateway_name: gatewayName,
    budget: [{ label: "Weekly", used_ratio: ratio, unit: "percent" }],
  },
});

let host: HTMLDivElement;
let root: Root;

const getRefreshBtn = () =>
  host.querySelector<HTMLButtonElement>(`button[aria-label="${t("settings-launcherquota.refresh")}"]`);

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  nextCallId = 1;
  setToken("launcher-quota-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("LauncherQuota fencing", () => {
  it("resets stale quota, error, and refresh flag on launcher switch and aborts superseded GET", async () => {
    await act(async () => setToken("lq-owner-a"));
    await act(async () => root.render(<LauncherQuota name="claude" />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ name: "claude", refresh: false });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    await act(async () => calls[0].resolve(mkAnswer("GatewayClaude")));
    expect(host.textContent).toContain("GatewayClaude");

    // Click refresh twice in the same tick -> only one ?refresh=1 GET fires.
    await act(async () => {
      getRefreshBtn()!.click();
      getRefreshBtn()!.click();
    });
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({ name: "claude", refresh: true });

    // Switch launcher in place while claude's refresh GET is still in flight.
    await act(async () => root.render(<LauncherQuota name="codex" />));
    expect(calls[1].signal?.aborted).toBe(true);
    // Claude's quota must disappear synchronously, and codex must NOT inherit ?refresh=1!
    expect(host.textContent).not.toContain("GatewayClaude");
    expect(calls).toHaveLength(3);
    expect(calls[2]).toMatchObject({ name: "codex", refresh: false });

    // Late resolution of claude's aborted GET must not overwrite codex's loading state.
    await act(async () => calls[1].resolve(mkAnswer("GatewayClaudeLate")));
    expect(host.textContent).not.toContain("GatewayClaudeLate");

    // Unmount aborts codex's in-flight GET.
    await act(async () => root.unmount());
    expect(calls[2].signal?.aborted).toBe(true);
  });

  it("reloads and clears stale quota when credentialOwner switches on the same launcher name", async () => {
    await act(async () => setToken("lq-owner-1"));
    const owner1 = credentialOwner();

    await act(async () => root.render(<LauncherQuota name="claude" />));
    expect(calls[0]).toMatchObject({ name: "claude", owner: owner1, refresh: false });
    await act(async () => calls[0].resolve(mkAnswer("OwnerOneGW")));
    expect(host.textContent).toContain("OwnerOneGW");

    // Trigger manual refresh on Owner 1, then switch to Owner 2.
    await act(async () => getRefreshBtn()!.click());
    const owner1Refresh = calls[1];
    expect(owner1Refresh).toMatchObject({ name: "claude", owner: owner1, refresh: true });

    await act(async () => setPairedToken("lq-owner-2"));
    const owner2 = credentialOwner();
    expect(owner2).not.toBe(owner1);
    expect(owner1Refresh.signal?.aborted).toBe(true);
    expect(host.textContent).not.toContain("OwnerOneGW");
    expect(calls[2]).toMatchObject({ name: "claude", owner: owner2, refresh: false });

    // Late rejection from Owner 1 must not show an error on Owner 2.
    await act(async () => owner1Refresh.reject(new Error("owner1-boom")));
    expect(host.textContent).not.toContain("owner1-boom");

    await act(async () => calls[2].resolve(mkAnswer("OwnerTwoGW")));
    expect(host.textContent).toContain("OwnerTwoGW");
  });

  it("bounded seeded interleaving property holds across owner/launcher switches, refreshes, and unmount", async () => {
    const seeds = [37, 67, 97, 131, 163];
    const launchers = ["claude", "codex"] as const;
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitchSameLauncher: 0,
      launcherSwitch: 0,
      staleGetAborted: 0,
      liveRefreshDispatched: 0,
      doubleRefreshBlocked: 0,
      liveResolve: 0,
      liveReject: 0,
      unmountAbort: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`lq-init-s${seed}`));
      let curOwner = credentialOwner();
      let curName: string = launchers[0];
      let mounted = true;
      let loadEpoch = 1;
      let activeGetId: number | null = null;
      const model: {
        gateway: string | null;
        error: string | null;
        loading: boolean;
      } = { gateway: null, error: null, loading: true };

      interface Tracked {
        call: ApiCall;
        loadEpoch: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = (expectRefresh?: boolean) => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            if (expectRefresh !== undefined) expect(c.refresh).toBe(expectRefresh);
            tracked.set(c.id, { call: c, loadEpoch });
            activeGetId = c.id;
          }
        }
      };

      await act(async () => root.render(<LauncherQuota name={curName} />));
      syncNewCalls(false);

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          if (!mounted || req.loadEpoch !== loadEpoch || req.call.id !== activeGetId) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const liveGets = [...tracked.values()].filter(
          (r) => !r.call.settled && mounted && r.loadEpoch === loadEpoch,
        );
        expect(liveGets.length).toBeLessThanOrEqual(1);

        if (!mounted) return;
        const text = host.textContent ?? "";
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner || req.call.name !== curName) {
            expect(text).not.toContain(`GW-${req.call.owner}-${req.call.name}-${req.call.id}`);
            expect(text).not.toContain(`ERR-${req.call.owner}-${req.call.name}-${req.call.id}`);
          }
        }
        if (model.error) {
          expect(text).toContain(model.error);
        } else if (model.gateway) {
          expect(text).toContain(model.gateway);
        }
      };

      for (let step = 0; step < 36; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => mounted && r.loadEpoch === loadEpoch);
        const staleReqs = pending.filter((r) => r !== liveGet);
        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
            await act(async () => {
              if (rng.bool(0.5)) req.call.resolve(mkAnswer(`GW-${req.call.owner}-${req.call.name}-${req.call.id}`));
              else req.call.reject(new Error(`ERR-${req.call.owner}-${req.call.name}-${req.call.id}`));
            });
          } else {
            mounted = true;
            loadEpoch++;
            activeGetId = null;
            model.gateway = null;
            model.error = null;
            model.loading = true;
            root = createRoot(host);
            await act(async () => root.render(<LauncherQuota name={curName} />));
            syncNewCalls(false);
          }
          continue;
        }

        if (action < 30 && liveGet) {
          if (rng.bool(0.7)) {
            const gw = `GW-${liveGet.call.owner}-${liveGet.call.name}-${liveGet.call.id}`;
            model.gateway = gw;
            model.error = null;
            model.loading = false;
            hits.liveResolve++;
            await act(async () => liveGet.call.resolve(mkAnswer(gw)));
          } else {
            const err = `ERR-${liveGet.call.owner}-${liveGet.call.name}-${liveGet.call.id}`;
            model.error = err;
            model.loading = false;
            hits.liveReject++;
            await act(async () => liveGet.call.reject(new Error(err)));
          }
        } else if (action < 48 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          expect(req.call.signal?.aborted).toBe(true);
          hits.staleGetAborted++;
          await act(async () => {
            if (rng.bool(0.5)) req.call.resolve(mkAnswer(`GW-${req.call.owner}-${req.call.name}-${req.call.id}`));
            else req.call.reject(new Error(`ERR-${req.call.owner}-${req.call.name}-${req.call.id}`));
          });
        } else if (action < 68 && !model.loading) {
          const btn = getRefreshBtn();
          if (btn) {
            const before = calls.length;
            const doDouble = rng.bool(0.5);
            loadEpoch++;
            model.loading = true;
            hits.liveRefreshDispatched++;
            await act(async () => {
              btn.click();
              if (doDouble) btn.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleRefreshBlocked++;
            syncNewCalls(true);
          }
        } else if (action < 79) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          loadEpoch++;
          activeGetId = null;
          model.gateway = null;
          model.error = null;
          model.loading = true;
          hits.ownerSwitchSameLauncher++;
          syncNewCalls(false);
        } else if (action < 90) {
          curName = curName === launchers[0] ? launchers[1] : launchers[0];
          loadEpoch++;
          activeGetId = null;
          model.gateway = null;
          model.error = null;
          model.loading = true;
          hits.launcherSwitch++;
          await act(async () => root.render(<LauncherQuota name={curName} />));
          syncNewCalls(false);
        } else {
          if (liveGet) hits.unmountAbort++;
          mounted = false;
          loadEpoch++;
          activeGetId = null;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.ownerSwitchSameLauncher).toBeGreaterThan(0);
    expect(hits.launcherSwitch).toBeGreaterThan(0);
    expect(hits.staleGetAborted).toBeGreaterThan(0);
    expect(hits.liveRefreshDispatched).toBeGreaterThan(0);
    expect(hits.doubleRefreshBlocked).toBeGreaterThan(0);
    expect(hits.liveResolve).toBeGreaterThan(0);
    expect(hits.liveReject).toBeGreaterThan(0);
    expect(hits.unmountAbort).toBeGreaterThan(0);
  });
});
