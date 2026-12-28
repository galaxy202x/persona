// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { ClaudeDirsState } from "../../lib/agent-settings";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { createPrng } from "../../test/mbt-engine";
import { ClaudeDirs } from "./ClaudeDirs";

interface ApiCall {
  id: number;
  path: string;
  method: "GET" | "PUT";
  machine: string;
  owner: string;
  json?: { blocked: string[] };
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: unknown) => void;
  reject: (e: Error) => void;
}

const calls: ApiCall[] = [];
const toasts: { text: string; tone?: string }[] = [];
let nextCallId = 1;

function parseMachine(path: string): string {
  const match = /^\/machines\/([^/]+)\/claude-dirs/.exec(path);
  return match ? decodeURIComponent(match[1]) : "";
}

vi.mock("../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../lib/api")>();
  return {
    ...actual,
    api: (path: string, options?: { method?: string; json?: { blocked: string[] }; signal?: AbortSignal }) =>
      new Promise((resolve, reject) => {
        const entry: ApiCall = {
          id: nextCallId++,
          path,
          method: options?.method === "PUT" ? "PUT" : "GET",
          machine: parseMachine(path),
          owner: actual.credentialOwner(),
          json: options?.json,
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

const mkState = (home: string, dirName: string, blocked: string[] = []): ClaudeDirsState => ({
  home,
  live: true,
  blocked,
  dirs: [
    { path: `${home}/.claude`, default: true, source: "default", running: 0 },
    { path: `${home}/${dirName}`, source: "found", running: 0, blocked: blocked.includes(`~/${dirName}`) },
  ],
});

let host: HTMLDivElement;
let root: Root;

const getInput = () => host.querySelector<HTMLInputElement>("input");
const getBlockBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent === t("settings-claudedirs.block") || b.textContent === t("settings-claudedirs.unblock"),
  );
const getAddBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].filter(
    (b) => b.textContent === t("settings-claudedirs.block"),
  ).at(-1);

function typePattern(el: HTMLInputElement, value: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  toasts.length = 0;
  nextCallId = 1;
  setToken("claude-dirs-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("ClaudeDirs fencing", () => {
  it("reloads and resets state, input, and busy lock when credentialOwner switches with the same mid, dropping prior owner GET/PUT", async () => {
    await act(async () => setToken("cd-owner-a"));
    const ownerA = credentialOwner();

    await act(async () => root.render(<ClaudeDirs mid="computer" name="Computer" />));
    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({ method: "GET", machine: "computer", owner: ownerA });
    expect(calls[0].signal).toBeInstanceOf(AbortSignal);
    expect(calls[0].signal?.aborted).toBe(false);

    await act(async () => calls[0].resolve(mkState("/home/a", ".claude-owner-a")));
    expect(host.textContent).toContain(".claude-owner-a");

    // Type a draft and start a PUT under Owner A.
    await act(async () => typePattern(getInput()!, "~/.owner-a-draft/*"));
    await act(async () => getBlockBtn()!.click());
    const putA = calls[1];
    expect(putA).toMatchObject({ method: "PUT", machine: "computer", owner: ownerA });
    expect(getBlockBtn()!.disabled).toBe(true);

    // Switch credentialOwner while keeping mid="computer" (same key in AgentSettings).
    await act(async () => setPairedToken("cd-owner-b"));
    const ownerB = credentialOwner();
    expect(ownerB).not.toBe(ownerA);

    // Owner A's directories and draft must disappear synchronously while Owner B loads.
    expect(host.textContent).not.toContain(".claude-owner-a");
    expect(calls).toHaveLength(3);
    expect(calls[2]).toMatchObject({ method: "GET", machine: "computer", owner: ownerB });

    // Owner A's late PUT resolution must NOT leak Owner A's state or toast into Owner B.
    await act(async () => putA.resolve(mkState("/home/a", ".claude-owner-a", ["~/.claude-owner-a"])));
    expect(host.textContent).not.toContain(".claude-owner-a");
    expect(toasts).toHaveLength(0);

    // Owner B resolves cleanly with empty draft and unlocked controls.
    await act(async () => calls[2].resolve(mkState("/home/b", ".claude-owner-b")));
    expect(host.textContent).toContain(".claude-owner-b");
    expect(getInput()!.value).toBe("");
    expect(getBlockBtn()!.disabled).toBe(false);
  });

  it("preserves a newer typed draft when an earlier add() PUT succeeds and aborts GET on mid/owner change and unmount", async () => {
    await act(async () => setToken("cd-draft-preserve"));
    await act(async () => root.render(<ClaudeDirs mid="m1" name="M1" />));
    const get1 = calls[0];
    await act(async () => get1.resolve(mkState("/home/u", ".claude-work")));

    // Submit "~/.first/*" via add(), then edit input to "~/.second/*" before PUT resolves.
    await act(async () => typePattern(getInput()!, "~/.first/*"));
    await act(async () => getAddBtn()!.click());
    const addPut = calls[1];
    expect(addPut).toMatchObject({ method: "PUT", json: { blocked: ["~/.first/*"] } });

    await act(async () => typePattern(getInput()!, "~/.second/*"));
    await act(async () => addPut.resolve(mkState("/home/u", ".claude-work", ["~/.first/*"])));
    // Must keep "~/.second/*" instead of clobbering it with "".
    expect(getInput()!.value).toBe("~/.second/*");

    // Switching mid aborts in-flight GET, and unmount aborts subsequent GET.
    await act(async () => root.render(<ClaudeDirs mid="m2" name="M2" />));
    const get2 = calls[2];
    expect(get2.signal?.aborted).toBe(false);
    await act(async () => root.unmount());
    expect(get2.signal?.aborted).toBe(true);
  });

  it("bounded seeded interleaving property holds across owner/machine switches, retries, double-clicks, and unmount", async () => {
    const seeds = [61, 97, 137, 167, 199];
    const machines = ["m1", "m2"] as const;
    const tokens = ["tok-a", "tok-b"] as const;
    const hits = {
      ownerSwitchSameMachine: 0,
      machineSwitch: 0,
      staleGetAborted: 0,
      stalePutDropped: 0,
      livePutSucceeded: 0,
      livePutFailed: 0,
      doubleClickBlocked: 0,
      unmountDrop: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      toasts.length = 0;
      nextCallId = 1;

      await act(async () => setPairedToken(`cd-init-s${seed}`));
      let curOwner = credentialOwner();
      let curMachine: string = machines[0];
      let mounted = true;
      let viewEpoch = 1;
      let activeGetId: number | null = null;
      const model: {
        dirName: string | null;
        blocked: boolean;
        busy: boolean;
        error: string | null;
        expectedToasts: number;
      } = { dirName: null, blocked: false, busy: false, error: null, expectedToasts: 0 };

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
        model.dirName = null;
        model.blocked = false;
        model.busy = false;
        model.error = null;
      };

      await act(async () => root.render(<ClaudeDirs mid={curMachine} name={curMachine} />));
      syncNewCalls();

      const assertInvariants = () => {
        for (const req of tracked.values()) {
          if (req.call.method === "GET" && (!mounted || req.viewEpoch !== viewEpoch || req.call.id !== activeGetId)) {
            expect(req.call.signal?.aborted).toBe(true);
          }
        }
        const livePuts = [...tracked.values()].filter(
          (r) => !r.call.settled && r.call.method === "PUT" && mounted && r.viewEpoch === viewEpoch,
        );
        expect(livePuts.length).toBeLessThanOrEqual(1);
        expect(toasts.length).toBe(model.expectedToasts);

        if (!mounted) return;
        const text = host.textContent ?? "";
        for (const req of tracked.values()) {
          if (req.call.owner !== curOwner || req.call.machine !== curMachine) {
            expect(text).not.toContain(`.d-${req.call.owner}-${req.call.machine}-${req.call.id}`);
            expect(text).not.toContain(`gerr-${req.call.owner}-${req.call.machine}-${req.call.id}`);
          }
        }
        if (model.error) {
          expect(text).toContain(model.error);
        } else if (model.dirName) {
          expect(text).toContain(model.dirName);
          const btn = getBlockBtn();
          expect(btn).toBeTruthy();
          expect(btn!.disabled).toBe(model.busy);
        }
      };

      for (let step = 0; step < 38; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveGet = pending.find((r) => r.call.method === "GET" && mounted && r.viewEpoch === viewEpoch);
        const livePut = pending.find((r) => r.call.method === "PUT" && mounted && r.viewEpoch === viewEpoch);
        const staleReqs = pending.filter((r) => r !== liveGet && r !== livePut);
        const action = rng.int(100);

        if (!mounted) {
          if (staleReqs.length > 0 && action < 55) {
            const req = rng.pick(staleReqs);
            if (req.call.method === "GET") {
              expect(req.call.signal?.aborted).toBe(true);
              hits.staleGetAborted++;
            } else {
              hits.stalePutDropped++;
            }
            hits.unmountDrop++;
            await act(async () => {
              if (rng.bool(0.5)) req.call.resolve(mkState("/home/s", `.d-${req.call.owner}-${req.call.machine}-${req.call.id}`));
              else req.call.reject(new Error(`gerr-${req.call.owner}-${req.call.machine}-${req.call.id}`));
            });
          } else {
            mounted = true;
            startNewView();
            root = createRoot(host);
            await act(async () => root.render(<ClaudeDirs mid={curMachine} name={curMachine} />));
            syncNewCalls();
          }
          continue;
        }

        if (action < 24 && liveGet) {
          if (rng.bool(0.8)) {
            const d = `.d-${liveGet.call.owner}-${liveGet.call.machine}-${liveGet.call.id}`;
            model.dirName = d;
            model.blocked = false;
            model.error = null;
            await act(async () => liveGet.call.resolve(mkState("/home/u", d)));
          } else {
            const err = `gerr-${liveGet.call.owner}-${liveGet.call.machine}-${liveGet.call.id}`;
            model.dirName = null;
            model.error = err;
            await act(async () => liveGet.call.reject(new Error(err)));
          }
        } else if (action < 52 && livePut) {
          if (rng.bool(0.55)) {
            const nextBlocked = (livePut.call.json?.blocked.length ?? 0) > 0;
            model.blocked = nextBlocked;
            model.busy = false;
            model.expectedToasts++;
            hits.livePutSucceeded++;
            const d = model.dirName ?? ".claude-x";
            await act(async () => livePut.call.resolve(mkState("/home/u", d, nextBlocked ? [`~/${d}`] : [])));
          } else {
            model.busy = false;
            model.expectedToasts++;
            hits.livePutFailed++;
            await act(async () => livePut.call.reject(new Error(`perr-${livePut.call.id}`)));
          }
        } else if (action < 62 && staleReqs.length > 0) {
          const req = rng.pick(staleReqs);
          if (req.call.method === "GET") {
            expect(req.call.signal?.aborted).toBe(true);
            hits.staleGetAborted++;
          } else {
            hits.stalePutDropped++;
          }
          await act(async () => {
            if (rng.bool(0.5)) req.call.resolve(mkState("/home/s", `.d-${req.call.owner}-${req.call.machine}-${req.call.id}`));
            else req.call.reject(new Error(`gerr-${req.call.owner}-${req.call.machine}-${req.call.id}`));
          });
        } else if (action < 76 && model.dirName !== null && !model.busy) {
          const btn = getBlockBtn();
          if (btn) {
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            model.busy = true;
            await act(async () => {
              btn.click();
              if (doDouble) btn.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleClickBlocked++;
            syncNewCalls();
          }
        } else if (action >= 76 && action < 85) {
          const tok = rng.pick(tokens);
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
          curOwner = credentialOwner();
          hits.ownerSwitchSameMachine++;
          startNewView();
          syncNewCalls();
        } else if (action >= 85 && action < 93) {
          curMachine = curMachine === machines[0] ? machines[1] : machines[0];
          hits.machineSwitch++;
          startNewView();
          await act(async () => root.render(<ClaudeDirs mid={curMachine} name={curMachine} />));
          syncNewCalls();
        } else if (action >= 93) {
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
    expect(hits.stalePutDropped).toBeGreaterThan(0);
    expect(hits.livePutSucceeded).toBeGreaterThan(0);
    expect(hits.livePutFailed).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.unmountDrop).toBeGreaterThan(0);
  });
});
