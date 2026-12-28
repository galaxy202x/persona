// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: vi.fn() }));

import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { toast } from "../../ui/atoms";
import { recording } from "./module";
import { RecordingRenameDialog } from "./RecordingRename";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface PendingReq {
  id: number;
  url: string;
  title: string;
  manager: string;
  ownerTag: string;
  signal?: AbortSignal;
  resolve: (value: Response) => void;
  reject: (err: unknown) => void;
}

const jsonResp = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

async function flush(): Promise<void> {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let host: HTMLDivElement;
let root: Root;
let reqs: PendingReq[];
let nextReqId: number;
let currentOwnerTag: string;
let tokenSeq = 0;

const field = () => document.querySelector<HTMLInputElement>("input")!;
const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label)!;

const typeTitle = (value: string) =>
  act(() => {
    const el = field();
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });

function switchOwner(tag: string) {
  currentOwnerTag = tag;
  setToken(`rename-${tag}-${++tokenSeq}`);
}

beforeEach(async () => {
  await initI18n("en", recording.locales!);
  localStorage.clear();
  vi.mocked(toast).mockClear();
  reqs = [];
  nextReqId = 1;
  switchOwner("owner-a");
  vi.stubGlobal(
    "fetch",
    vi.fn((input: string | URL | Request, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const body = init?.body ? (JSON.parse(String(init.body)) as { title?: string }) : {};
      const hdrs = new Headers(init?.headers);
      const manager = hdrs.get(MANAGER_HEADER) ?? "";
      return new Promise<Response>((resolve, reject) => {
        reqs.push({
          id: nextReqId++,
          url,
          title: body.title ?? "",
          manager,
          ownerTag: currentOwnerTag,
          signal: init?.signal ?? undefined,
          resolve,
          reject,
        });
      });
    }),
  );
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("RecordingRenameDialog scope and concurrency fencing", () => {
  it("resets busy lock, closeability, and draft input when switching recordings mid-save", async () => {
    const onClose = vi.fn();
    const onDone = vi.fn();
    const render = (id: string, name: string, manager = "m1") =>
      act(() => {
        root.render(
          <RecordingRenameDialog
            id={id}
            name={name}
            source="model"
            auth={{ headers: { [MANAGER_HEADER]: manager } }}
            onClose={onClose}
            onDone={onDone}
          />,
        );
      });

    render("rec-a", "Meeting A");
    typeTitle("Renamed A");
    await act(async () => button("Save").click());
    expect(reqs).toHaveLength(1);
    expect(button("Cancel").disabled).toBe(true);

    // Switch to rec-b while rec-a's PUT is still in flight.
    render("rec-b", "Meeting B");
    await flush();

    // rec-b must start with its own title, unlocked Cancel, and be able to save immediately.
    expect(reqs[0]!.signal?.aborted).toBe(true);
    expect(field().value).toBe("Meeting B");
    expect(button("Cancel").disabled).toBe(false);

    // Stale rec-a response settles — must not toast, call onDone, or close rec-b.
    await act(async () => reqs[0]!.resolve(jsonResp({ name: "Renamed A", name_source: "renamed" })));
    await flush();
    expect(toast).not.toHaveBeenCalled();
    expect(onDone).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();

    // User can rename and save rec-b without being permanently wedged.
    typeTitle("Renamed B");
    await act(async () => button("Save").click());
    expect(reqs).toHaveLength(2);
    expect(reqs[1]!.url).toContain("/recordings/rec-b/title");
    await act(async () => reqs[1]!.resolve(jsonResp({ name: "Renamed B", name_source: "renamed" })));
    await flush();
    expect(onDone).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("fences same-id manager and credential owner switches against stale PUT completions", async () => {
    const onClose = vi.fn();
    const onDone = vi.fn();
    const render = (manager: string, name: string) =>
      act(() => {
        root.render(
          <RecordingRenameDialog
            id="shared-id"
            name={name}
            source="model"
            auth={{ headers: { [MANAGER_HEADER]: manager } }}
            onClose={onClose}
            onDone={onDone}
          />,
        );
      });

    // Manager 1 starts a rename on shared-id, then Manager 2 opens the same id.
    render("m1", "M1 Original");
    typeTitle("M1 Renamed");
    await act(async () => button("Save").click());
    expect(reqs).toHaveLength(1);

    render("m2", "M2 Original");
    await flush();
    expect(field().value).toBe("M2 Original");
    expect(button("Cancel").disabled).toBe(false);

    // Late Manager 1 completion must be ignored completely.
    await act(async () => reqs[0]!.resolve(jsonResp({ name: "M1 Renamed", name_source: "renamed" })));
    await flush();
    expect(toast).not.toHaveBeenCalled();
    expect(onDone).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();

    // Manager 2 starts a rename, then credential owner switches before it settles.
    typeTitle("M2 Renamed");
    await act(async () => button("Save").click());
    expect(reqs).toHaveLength(2);

    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(field().value).toBe("M2 Original");
    expect(button("Cancel").disabled).toBe(false);

    await act(async () => reqs[1]!.resolve(jsonResp({ error: "boom" }, 500)));
    await flush();
    expect(toast).not.toHaveBeenCalled();
    expect(onDone).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("maintains busy-lock, draft isolation, and settlement fencing across bounded seeded scope/owner interleavings", async () => {
    type Scope = { id: "rec-a" | "rec-b"; manager: "m1" | "m2"; initialName: string };
    const SCOPES: readonly Scope[] = [
      { id: "rec-a", manager: "m1", initialName: "Alpha M1" },
      { id: "rec-b", manager: "m1", initialName: "Beta M1" },
      { id: "rec-a", manager: "m2", initialName: "Alpha M2" },
    ];

    type Action =
      | { kind: "type"; text: string }
      | { kind: "save" }
      | { kind: "switchScope"; target: Scope }
      | { kind: "switchOwner" }
      | { kind: "settle"; reqId: number; ok: boolean };

    interface PendingModelReq {
      id: number;
      epoch: number;
    }

    interface ModelState {
      scope: Scope;
      epoch: number;
      draft: string;
      busy: boolean;
      doneCalls: number;
      closeCalls: number;
      toastCalls: number;
      pending: PendingModelReq[];
    }

    const cov = {
      switchIdDuringFlight: 0,
      switchManagerSameIdDuringFlight: 0,
      switchOwnerDuringFlight: 0,
      staleOkDropped: 0,
      staleFailDropped: 0,
      freshOkApplied: 0,
      freshFailUnlocked: 0,
      saveAfterSwitchUnlocked: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      let epochCounter = 1;
      let doneCalls = 0;
      let closeCalls = 0;
      let switchedAfterFlight = false;
      const byId = new Map<number, PendingReq>();

      const renderScope = (sc: Scope) =>
        act(() => {
          root.render(
            <RecordingRenameDialog
              id={sc.id}
              name={sc.initialName}
              source="model"
              auth={{ headers: { [MANAGER_HEADER]: sc.manager } }}
              onClose={() => { closeCalls += 1; }}
              onDone={() => { doneCalls += 1; }}
            />,
          );
        });

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { inputValue: string; cancelDisabled: boolean; doneCalls: number; closeCalls: number; toastCalls: number }
      > = {
        name: "recording-rename-scope-fencing",
        async initial() {
          reqs = [];
          byId.clear();
          vi.mocked(toast).mockClear();
          epochCounter = 1;
          doneCalls = 0;
          closeCalls = 0;
          switchedAfterFlight = false;
          await act(async () => root.unmount());
          root = createRoot(host);
          switchOwner(`mbt-s${seed}-o1`);
          renderScope(SCOPES[0]!);
          return {
            scope: SCOPES[0]!,
            epoch: epochCounter,
            draft: SCOPES[0]!.initialName,
            busy: false,
            doneCalls: 0,
            closeCalls: 0,
            toastCalls: 0,
            pending: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (!s.busy) {
            list.push({ kind: "type", text: rng.pick(["Draft One", "Draft Two", "Draft Three"]) });
            if (s.draft.trim() !== s.scope.initialName.trim()) {
              list.push({ kind: "save" });
            }
          }
          const others = SCOPES.filter((sc) => sc.id !== s.scope.id || sc.manager !== s.scope.manager);
          list.push({ kind: "switchScope", target: rng.pick(others) });
          list.push({ kind: "switchOwner" });
          if (s.pending.length > 0) {
            const p = rng.pick(s.pending);
            list.push({ kind: "settle", reqId: p.id, ok: rng.bool() });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pending: [...s.pending] };
          switch (action.kind) {
            case "type": {
              typeTitle(action.text);
              next.draft = action.text;
              break;
            }
            case "save": {
              const beforeLen = reqs.length;
              if (switchedAfterFlight) cov.saveAfterSwitchUnlocked += 1;
              await act(async () => button("Save").click());
              expect(reqs.length).toBe(beforeLen + 1);
              const created = reqs[reqs.length - 1]!;
              byId.set(created.id, created);
              next.busy = true;
              next.pending.push({ id: created.id, epoch: s.epoch });
              break;
            }
            case "switchScope": {
              if (s.busy) {
                switchedAfterFlight = true;
                if (s.scope.id !== action.target.id) cov.switchIdDuringFlight += 1;
                else cov.switchManagerSameIdDuringFlight += 1;
              }
              epochCounter += 1;
              renderScope(action.target);
              await flush();
              next.scope = action.target;
              next.epoch = epochCounter;
              next.draft = action.target.initialName;
              next.busy = false;
              break;
            }
            case "switchOwner": {
              if (s.busy) {
                switchedAfterFlight = true;
                cov.switchOwnerDuringFlight += 1;
              }
              epochCounter += 1;
              await act(async () => switchOwner(`mbt-s${seed}-o${epochCounter}`));
              await flush();
              next.epoch = epochCounter;
              next.draft = s.scope.initialName;
              next.busy = false;
              break;
            }
            case "settle": {
              const entry = next.pending.find((p) => p.id === action.reqId)!;
              next.pending = next.pending.filter((p) => p.id !== action.reqId);
              const req = byId.get(action.reqId)!;
              byId.delete(action.reqId);
              await act(async () => {
                if (action.ok) req.resolve(jsonResp({ name: req.title, name_source: "renamed" }));
                else req.resolve(jsonResp({ error: "server_error" }, 500));
              });
              await flush();

              if (entry.epoch !== next.epoch) {
                if (action.ok) cov.staleOkDropped += 1;
                else cov.staleFailDropped += 1;
              } else if (action.ok) {
                cov.freshOkApplied += 1;
                next.doneCalls += 1;
                next.closeCalls += 1;
                next.toastCalls += 1;
              } else {
                cov.freshFailUnlocked += 1;
                next.busy = false;
                next.toastCalls += 1;
              }
              break;
            }
          }

          return {
            state: next,
            observed: {
              inputValue: field().value,
              cancelDisabled: button("Cancel").disabled,
              doneCalls,
              closeCalls,
              toastCalls: vi.mocked(toast).mock.calls.length,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.inputValue !== stateAfter.draft) {
            errs.push(`inputValue=${JSON.stringify(observed.inputValue)} expected=${JSON.stringify(stateAfter.draft)}`);
          }
          if (observed.cancelDisabled !== stateAfter.busy) {
            errs.push(`cancelDisabled=${String(observed.cancelDisabled)} expected=${String(stateAfter.busy)}`);
          }
          if (observed.doneCalls !== stateAfter.doneCalls) {
            errs.push(`doneCalls=${observed.doneCalls} expected=${stateAfter.doneCalls}`);
          }
          if (observed.closeCalls !== stateAfter.closeCalls) {
            errs.push(`closeCalls=${observed.closeCalls} expected=${stateAfter.closeCalls}`);
          }
          if (observed.toastCalls !== stateAfter.toastCalls) {
            errs.push(`toastCalls=${observed.toastCalls} expected=${stateAfter.toastCalls}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.switchIdDuringFlight).toBeGreaterThan(0);
    expect(cov.switchManagerSameIdDuringFlight).toBeGreaterThan(0);
    expect(cov.switchOwnerDuringFlight).toBeGreaterThan(0);
    expect(cov.staleOkDropped).toBeGreaterThan(0);
    expect(cov.staleFailDropped).toBeGreaterThan(0);
    expect(cov.freshOkApplied).toBeGreaterThan(0);
    expect(cov.freshFailUnlocked).toBeGreaterThan(0);
    expect(cov.saveAfterSwitchUnlocked).toBeGreaterThan(0);
  });
});
