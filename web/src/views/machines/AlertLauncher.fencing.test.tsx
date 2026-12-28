// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LauncherSection } from "./AlertLauncher";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import type { LauncherHealthRecord } from "../../lib/machine-alerts";
import type { Launcher, Machine } from "../../lib/types";
import { t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";

interface ApiCall {
  id: number;
  path: string;
  method: "GET" | "POST";
  machine: string;
  launcher?: string;
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
let nextCallId = 1;

function parseCall(path: string, method: "GET" | "POST"): { machine: string; launcher?: string } {
  if (method === "GET") {
    const match = /^\/machines\/([^/]+)\/launchers$/.exec(path);
    return { machine: match ? decodeURIComponent(match[1]) : "" };
  }
  const url = new URL(`https://example.test${path}`);
  return {
    machine: url.searchParams.get("machine") ?? "",
    launcher: url.searchParams.get("launcher") ?? undefined,
  };
}

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, options?: { method?: string; signal?: AbortSignal }) =>
      new Promise((resolve, reject) => {
        const method: "GET" | "POST" = options?.method === "POST" ? "POST" : "GET";
        const parsed = parseCall(path, method);
        const entry: ApiCall = {
          id: nextCallId++,
          path,
          method,
          machine: parsed.machine,
          launcher: parsed.launcher,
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

const mkMachine = (id: string, online = true): Machine => ({
  id,
  name: id.toUpperCase(),
  online,
} as Machine);

const mkFailing = (machine: string, launcher = "claude"): LauncherHealthRecord => ({
  machine,
  launcher,
  state: "failing",
  kind: "error",
  error: `err-${machine}-${launcher}`,
});

const mkOk = (machine: string, launcher = "claude"): LauncherHealthRecord => ({
  machine,
  launcher,
  state: "ok",
});

let host: HTMLDivElement;
let root: Root;

const getTestBtn = () => host.querySelector<HTMLButtonElement>('button[data-testid="test-again"]');
const getStatus = () => host.querySelector<HTMLElement>('[data-testid="failing-launchers"] [role="status"]');

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  nextCallId = 1;
  setToken("alert-launcher-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("AlertLauncher fencing", () => {
  it("resets list, checked status, and busy state on machine switch and aborts superseded GET", async () => {
    await act(async () => setToken("alert-owner-a"));
    const records: LauncherHealthRecord[] = [mkFailing("mac-a", "claude"), mkFailing("mac-b", "claude")];
    const onRecords = vi.fn();
    const onReload = vi.fn();

    await act(async () =>
      root.render(<LauncherSection machine={mkMachine("mac-a")} records={records} onRecords={onRecords} onReload={onReload} />),
    );
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", machine: "mac-a" });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    await act(async () =>
      calls[0].resolve({ launchers: [{ name: "codex" } as Launcher] }),
    );
    expect(host.querySelector('[data-testid="healthy-launchers"]')?.textContent).toContain("Codex");

    // Start a check on mac-a and double-click in the same tick: only one POST must fire.
    await act(async () => {
      getTestBtn()!.click();
      getTestBtn()!.click();
    });
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(1);
    const postA = calls[1];
    expect(postA).toMatchObject({ method: "POST", machine: "mac-a", launcher: "claude" });

    // Complete mac-a check so checked["claude"] is set on mac-a.
    await act(async () => postA.resolve({ records: [mkOk("mac-a", "claude")] }));
    expect(getStatus()?.textContent).toBe(t("machines-alerts.launcher_works"));
    expect(onRecords).toHaveBeenCalledTimes(1);

    // Switch to mac-b in place (unkeyed, as MachineAlertSheet renders it).
    await act(async () =>
      root.render(<LauncherSection machine={mkMachine("mac-b")} records={records} onRecords={onRecords} onReload={onReload} />),
    );
    // mac-a's healthy list and "Works now" status must not leak onto mac-b.
    expect(host.querySelector('[data-testid="healthy-launchers"]')).toBeNull();
    expect(getStatus()).toBeNull();
    expect(calls[2]).toMatchObject({ method: "GET", machine: "mac-b" });

    // Unmount aborts mac-b's in-flight GET.
    await act(async () => root.unmount());
    expect(calls[2].signal?.aborted).toBe(true);
  });

  it("delivers same-owner onRecords/onReload after local unmount, but suppresses cross-owner callbacks and local state", async () => {
    await act(async () => setToken("alert-owner-same"));
    const records: LauncherHealthRecord[] = [mkFailing("mac-a", "claude")];
    const onRecords = vi.fn();
    const onReload = vi.fn();

    await act(async () =>
      root.render(<LauncherSection machine={mkMachine("mac-a")} records={records} onRecords={onRecords} onReload={onReload} />),
    );
    await act(async () => calls[0].resolve({ launchers: [] }));

    // Trigger check, then close the sheet (local unmount) while staying on the same owner.
    await act(async () => getTestBtn()!.click());
    const postSame = calls[1];
    await act(async () => root.unmount());

    // Resolving after local unmount under the SAME owner still reconciles parent health records.
    await act(async () => postSame.resolve({ records: [] }));
    expect(onRecords).toHaveBeenCalledWith([]);
    expect(onReload).toHaveBeenCalledTimes(1);

    // Remount under Owner A, start a check, then switch credentialOwner to Owner B on the same machine ID.
    root = createRoot(host);
    onRecords.mockClear();
    onReload.mockClear();
    await act(async () =>
      root.render(<LauncherSection machine={mkMachine("mac-a")} records={records} onRecords={onRecords} onReload={onReload} />),
    );
    const getA = calls[2];
    await act(async () => getA.resolve({ launchers: [{ name: "codex" } as Launcher] }));
    await act(async () => getTestBtn()!.click());
    const postCross = calls[3];
    expect(getTestBtn()!.disabled).toBe(true);

    await act(async () => setPairedToken("alert-owner-other"));
    // Owner B's view must synchronously reset healthy launchers, status, and busy lock, and re-fetch GET.
    expect(host.querySelector('[data-testid="healthy-launchers"]')).toBeNull();
    expect(getTestBtn()!.disabled).toBe(false);
    expect(calls[4]).toMatchObject({ method: "GET", machine: "mac-a", owner: credentialOwner() });

    // Owner A's late POST settlement must NOT call onRecords/onReload or leak status onto Owner B.
    await act(async () => postCross.resolve({ records: [mkOk("mac-a", "claude")] }));
    expect(onRecords).not.toHaveBeenCalled();
    expect(onReload).not.toHaveBeenCalled();
    expect(getStatus()).toBeNull();
  });

  it("bounded seeded interleaving property holds across machine/owner switches, double-clicks, and local unmount", async () => {
    const seeds = [13, 37, 61, 89, 127];
    const machines = ["mac-a", "mac-b"] as const;
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitchSameMachine: 0,
      machineSwitch: 0,
      staleGetAborted: 0,
      sameOwnerPostReconciledUnmounted: 0,
      sameOwnerPostReconciledOtherMachine: 0,
      crossOwnerPostDropped: 0,
      livePostSucceeded: 0,
      livePostFailed: 0,
      doubleClickBlocked: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`alert-init-s${seed}`));
      let curOwner = credentialOwner();
      let curMachine: string = machines[0];
      let mounted = true;
      let viewEpoch = 1;
      let activeGetId: number | null = null;
      let expectedHealthy: string | null = null; // null = loading/failed
      let expectedChecking = false;
      let expectedStatus: string | null = null;
      let expectedOnRecords = 0;
      let expectedOnReload = 0;

      const records: LauncherHealthRecord[] = [mkFailing("mac-a", "claude"), mkFailing("mac-b", "claude")];
      const onRecords = vi.fn();
      const onReload = vi.fn();

      interface Tracked {
        call: ApiCall;
        viewEpoch: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) {
            tracked.set(c.id, { call: c, viewEpoch });
            if (c.method === "GET") activeGetId = c.id;
          }
        }
      };
      const startNewView = () => {
        viewEpoch++;
        activeGetId = null;
        expectedHealthy = null;
        expectedChecking = false;
        expectedStatus = null;
      };

      await act(async () =>
        root.render(<LauncherSection machine={mkMachine(curMachine)} records={records} onRecords={onRecords} onReload={onReload} />),
      );
      syncNewCalls();

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          if (req.call.method === "GET" && (!mounted || req.viewEpoch !== viewEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const livePosts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "POST" && mounted && r.viewEpoch === viewEpoch,
        );
        expect(livePosts.length).toBeLessThanOrEqual(1);
        expect(onRecords).toHaveBeenCalledTimes(expectedOnRecords);
        expect(onReload).toHaveBeenCalledTimes(expectedOnReload);

        if (!mounted) return;
        const healthyList = host.querySelector('[data-testid="healthy-launchers"]');
        if (expectedHealthy === null) {
          expect(healthyList).toBeNull();
        } else {
          expect(healthyList?.textContent).toContain(expectedHealthy);
        }
        const btn = getTestBtn();
        expect(btn).not.toBeNull();
        expect(btn!.disabled).toBe(expectedChecking);
        const st = getStatus();
        if (expectedStatus === null) {
          expect(st).toBeNull();
        } else {
          expect(st?.textContent).toBe(expectedStatus);
        }
      };

      for (let step = 0; step < 36; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && r.viewEpoch === viewEpoch);
        const livePost = pending.find((r) => r.call.method === "POST" && mounted && r.viewEpoch === viewEpoch);
        const staleReqs = pending.filter((r) => !mounted || r.viewEpoch !== viewEpoch);
        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            if (req.call.method === "GET") {
              expect(req.call.signal?.aborted).toBe(true);
              hits.staleGetAborted++;
              await act(async () => req.call.resolve({ launchers: [{ name: `alt-${req.call.id}` } as Launcher] }));
            } else {
              const sameOwner = req.call.owner === curOwner;
              const succeed = rng.bool(0.7);
              if (succeed && sameOwner) {
                const empty = rng.bool(0.4);
                expectedOnRecords++;
                if (empty) expectedOnReload++;
                hits.sameOwnerPostReconciledUnmounted++;
                await act(async () => req.call.resolve({ records: empty ? [] : [mkOk(req.call.machine, "claude")] }));
              } else if (succeed) {
                hits.crossOwnerPostDropped++;
                await act(async () => req.call.resolve({ records: [mkOk(req.call.machine, "claude")] }));
              } else {
                if (!sameOwner) hits.crossOwnerPostDropped++;
                await act(async () => req.call.reject(new Error(`err-${req.call.id}`)));
              }
            }
          } else {
            mounted = true;
            startNewView();
            root = createRoot(host);
            await act(async () =>
              root.render(<LauncherSection machine={mkMachine(curMachine)} records={records} onRecords={onRecords} onReload={onReload} />),
            );
            syncNewCalls();
          }
          continue;
        }

        if (action < 22 && liveGet) {
          if (rng.bool(0.75)) {
            const label = `alt-${liveGet.call.owner}-${liveGet.call.machine}-${liveGet.call.id}`;
            expectedHealthy = label;
            await act(async () => liveGet.call.resolve({ launchers: [{ name: label, display_name: label } as Launcher] }));
          } else {
            expectedHealthy = null;
            await act(async () => liveGet.call.reject(new Error(`get-fail-${liveGet.call.id}`)));
          }
        } else if (action < 42 && livePost) {
          if (rng.bool(0.6)) {
            const empty = rng.bool(0.35);
            expectedOnRecords++;
            if (empty) expectedOnReload++;
            expectedChecking = false;
            expectedStatus = empty ? t("machines-alerts.launcher_no_result") : t("machines-alerts.launcher_works");
            hits.livePostSucceeded++;
            await act(async () => livePost.call.resolve({ records: empty ? [] : [mkOk(livePost.call.machine, "claude")] }));
          } else {
            const msg = `boom-${livePost.call.id}`;
            expectedChecking = false;
            expectedStatus = t("machines-alerts.launcher_check_failed", { error: msg });
            hits.livePostFailed++;
            await act(async () => livePost.call.reject(new Error(msg)));
          }
        } else if (action < 58 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
            await act(async () => req.call.resolve({ launchers: [{ name: `stale-${req.call.id}` } as Launcher] }));
          } else {
            const sameOwner = req.call.owner === curOwner;
            const succeed = rng.bool(0.7);
            if (succeed && sameOwner) {
              const empty = rng.bool(0.4);
              expectedOnRecords++;
              if (empty) expectedOnReload++;
              hits.sameOwnerPostReconciledOtherMachine++;
              await act(async () => req.call.resolve({ records: empty ? [] : [mkOk(req.call.machine, "claude")] }));
            } else if (succeed) {
              hits.crossOwnerPostDropped++;
              await act(async () => req.call.resolve({ records: [mkOk(req.call.machine, "claude")] }));
            } else {
              if (!sameOwner) hits.crossOwnerPostDropped++;
              await act(async () => req.call.reject(new Error(`stale-err-${req.call.id}`)));
            }
          }
        } else if (action < 74 && !expectedChecking) {
          const btn = getTestBtn()!;
          const before = calls.length;
          const doDouble = rng.bool(0.45);
          expectedChecking = true;
          await act(async () => {
            btn.click();
            if (doDouble) btn.click();
          });
          expect(calls.length - before).toBe(1);
          if (doDouble) hits.doubleClickBlocked++;
          syncNewCalls();
        } else if (action < 84) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          hits.ownerSwitchSameMachine++;
          startNewView();
          syncNewCalls();
        } else if (action < 93) {
          curMachine = curMachine === machines[0] ? machines[1] : machines[0];
          hits.machineSwitch++;
          startNewView();
          await act(async () =>
            root.render(<LauncherSection machine={mkMachine(curMachine)} records={records} onRecords={onRecords} onReload={onReload} />),
          );
          syncNewCalls();
        } else {
          mounted = false;
          startNewView();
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
    expect(hits.sameOwnerPostReconciledUnmounted).toBeGreaterThan(0);
    expect(hits.sameOwnerPostReconciledOtherMachine).toBeGreaterThan(0);
    expect(hits.crossOwnerPostDropped).toBeGreaterThan(0);
    expect(hits.livePostSucceeded).toBeGreaterThan(0);
    expect(hits.livePostFailed).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
  });
});
