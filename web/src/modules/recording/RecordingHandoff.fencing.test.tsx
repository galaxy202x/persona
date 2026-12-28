// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const world = vi.hoisted(() => ({ sessions: {} as Record<string, unknown[]>, machines: [] as unknown[] }));
vi.mock("../../lib/store", async (orig) => {
  const real = await orig<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(sel: (s: ReturnType<typeof real.getState>) => T) =>
      real.useStore((s) => sel({ ...s, sessions: world.sessions, machines: world.machines } as ReturnType<typeof real.getState>)),
  };
});
vi.mock("../../lib/sessions", async (orig) => {
  const real = await orig<typeof import("../../lib/sessions")>();
  return { ...real, useCompleteAgentSessions: vi.fn(() => ({ sessions: Object.values(world.sessions).flat() })) };
});
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: vi.fn() }));

import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import type { Machine, Session } from "../../lib/types";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { recording } from "./module";
import {
  meetingAgents,
  RecordingHandoffDialog,
  useRecordingHandoff,
  type MeetingHandoff,
} from "./RecordingHandoff";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface PendingReq {
  id: number;
  url: string;
  body: Record<string, unknown>;
  manager: string;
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

const machines = [{ id: "mac", name: "Work Mac", online: true }] as Machine[];
const makeAgent = (id: string, title: string) =>
  ({
    machine_id: "mac",
    session_id: id,
    title,
    cwd: "/code",
    status: "idle",
    state: "idle",
    updated_at: "2026-11-15T10:00:00Z",
  }) as Session;

const site = makeAgent("site", "Website redesign");
const board = makeAgent("board", "Data board");

const makeHandoff = (extra: Partial<MeetingHandoff> = {}): MeetingHandoff => ({
  id: "h1",
  at: "2026-11-15T11:00:00Z",
  machine_id: "mac",
  session_id: "site",
  title: "Website redesign",
  state: "sent",
  ...extra,
});

let host: HTMLDivElement;
let root: Root;
let reqs: PendingReq[];
let nextReqId: number;
let tokenSeq = 0;

const textarea = () => document.querySelector<HTMLTextAreaElement>("textarea")!;
const button = (label: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label)!;

const typeAsk = (value: string) =>
  act(() => {
    const el = textarea();
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });

function switchOwner(tag: string) {
  setToken(`handoff-${tag}-${++tokenSeq}`);
}

beforeEach(async () => {
  await initI18n("en", recording.locales!);
  localStorage.clear();
  switchOwner("owner-a");
  world.sessions = { mac: [site, board] };
  world.machines = machines;
  reqs = [];
  nextReqId = 1;
  vi.stubGlobal(
    "fetch",
    vi.fn((input: string | URL | Request, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {};
      const hdrs = new Headers(init?.headers);
      return new Promise<Response>((resolve, reject) => {
        reqs.push({
          id: nextReqId++,
          url,
          body,
          manager: hdrs.get(MANAGER_HEADER) ?? "",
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

describe("RecordingHandoff scope and concurrency fencing", () => {
  it("resets busy lock, closeability, draft text, and aborts superseded POST when switching recordings mid-send", async () => {
    const onClose = vi.fn();
    const onDone = vi.fn();
    const agents = meetingAgents([site, board], machines);

    const render = (id: string, manager = "m1") =>
      act(() => {
        root.render(
          <RecordingHandoffDialog
            id={id}
            agents={agents}
            hasTranscript
            auth={{ headers: { [MANAGER_HEADER]: manager } }}
            onClose={onClose}
            onDone={onDone}
          />,
        );
      });

    render("rec-a");
    typeAsk("Follow up on meeting A");
    await act(async () => button("Send").click());
    expect(reqs).toHaveLength(1);
    expect(button("Cancel").disabled).toBe(true);

    // Switch to rec-b while rec-a's POST is still in flight.
    render("rec-b");
    await flush();

    expect(reqs[0]!.signal?.aborted).toBe(true);
    expect(textarea().value).toBe("");
    expect(button("Cancel").disabled).toBe(false);

    // Late rec-a settlement must not call onDone or onClose on rec-b.
    await act(async () => reqs[0]!.resolve(jsonResp({ handoff: makeHandoff({ id: "h-a" }) })));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();

    // rec-b must not be wedged and can submit normally.
    typeAsk("Follow up on meeting B");
    await act(async () => button("Send").click());
    expect(reqs).toHaveLength(2);
    expect(reqs[1]!.url).toContain("/recordings/rec-b/handoff");
    await act(async () => reqs[1]!.resolve(jsonResp({ handoff: makeHandoff({ id: "h-b" }) })));
    await flush();
    expect(onDone).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("isolates same-id manager/credential switches in RecordingHandoffDialog and useRecordingHandoff", async () => {
    const onClose = vi.fn();
    const onDone = vi.fn();
    const agents = meetingAgents([site, board], machines);

    const renderDialog = (manager: string) =>
      act(() => {
        root.render(
          <RecordingHandoffDialog
            id="shared-rec"
            agents={agents}
            hasTranscript
            auth={{ headers: { [MANAGER_HEADER]: manager } }}
            onClose={onClose}
            onDone={onDone}
          />,
        );
      });

    renderDialog("m1");
    typeAsk("Manager 1 note");
    await act(async () => button("Send").click());
    expect(reqs).toHaveLength(1);

    // Switch to manager m2 with the same recording id.
    renderDialog("m2");
    await flush();
    expect(textarea().value).toBe("");
    expect(button("Cancel").disabled).toBe(false);

    await act(async () => reqs[0]!.resolve(jsonResp({ handoff: makeHandoff({ id: "h-m1" }) })));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();

    // Start under m2, then switch credential owner before it settles.
    typeAsk("Owner A note");
    await act(async () => button("Send").click());
    expect(reqs).toHaveLength(2);

    await act(async () => switchOwner("owner-b"));
    await flush();
    expect(textarea().value).toBe("");
    expect(button("Cancel").disabled).toBe(false);

    await act(async () => reqs[1]!.resolve(jsonResp({ handoff: makeHandoff({ id: "h-o1", state: "failed", problem: "unavailable" }) })));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(document.querySelector("[role=alert]")).toBeNull();

    // Verify useRecordingHandoff isolates made handoffs across credential and scope switches for the same id.
    let latest: MeetingHandoff | null = null;
    let setMade: ((h: MeetingHandoff | null) => void) | null = null;
    function HookProbe({ recId, scope }: { recId: string; scope?: string }) {
      const h = useRecordingHandoff(undefined, false, recId, scope);
      latest = h.latest;
      setMade = h.setMade;
      return null;
    }

    await act(async () => root.render(<HookProbe recId="shared-rec" scope="m1" />));
    const madeM1 = makeHandoff({ id: "made-m1" });
    await act(async () => setMade!(madeM1));
    expect(latest).toEqual(madeM1);

    // Switching manager scope with the same recId must hide m1's made handoff.
    await act(async () => root.render(<HookProbe recId="shared-rec" scope="m2" />));
    expect(latest).toBeNull();

    // Switching back to m1 then switching credential owner must hide prior owner's made handoff.
    await act(async () => root.render(<HookProbe recId="shared-rec" scope="m1" />));
    await act(async () => setMade!(madeM1));
    expect(latest).toEqual(madeM1);
    await act(async () => switchOwner("owner-c"));
    await flush();
    expect(latest).toBeNull();
  });

  it("preserves busy lock, error/draft isolation, and settlement fencing across bounded seeded scope/owner interleavings", async () => {
    type Scope = { id: "rec-a" | "rec-b"; manager: "m1" | "m2" };
    const SCOPES: readonly Scope[] = [
      { id: "rec-a", manager: "m1" },
      { id: "rec-b", manager: "m1" },
      { id: "rec-a", manager: "m2" },
    ];
    const agents = meetingAgents([site, board], machines);

    type Action =
      | { kind: "type"; text: string }
      | { kind: "send" }
      | { kind: "switchScope"; target: Scope }
      | { kind: "switchOwner" }
      | { kind: "settle"; reqId: number; outcome: "sent" | "failed_handoff" | "http_error" };

    interface PendingModelReq {
      id: number;
      epoch: number;
    }

    interface ModelState {
      scope: Scope;
      epoch: number;
      text: string;
      busy: boolean;
      hasError: boolean;
      doneCalls: number;
      closeCalls: number;
      pending: PendingModelReq[];
    }

    const cov = {
      switchIdDuringFlight: 0,
      switchManagerSameIdDuringFlight: 0,
      switchOwnerDuringFlight: 0,
      staleSentDropped: 0,
      staleFailDropped: 0,
      freshSentApplied: 0,
      freshFailedHandoffUnlocked: 0,
      freshHttpErrorUnlocked: 0,
      sendAfterSwitchUnlocked: 0,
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
            <RecordingHandoffDialog
              id={sc.id}
              agents={agents}
              hasTranscript
              auth={{ headers: { [MANAGER_HEADER]: sc.manager } }}
              onClose={() => { closeCalls += 1; }}
              onDone={() => { doneCalls += 1; }}
            />,
          );
        });

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { textValue: string; cancelDisabled: boolean; hasError: boolean; doneCalls: number; closeCalls: number }
      > = {
        name: "recording-handoff-scope-fencing",
        async initial() {
          reqs = [];
          byId.clear();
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
            text: "",
            busy: false,
            hasError: false,
            doneCalls: 0,
            closeCalls: 0,
            pending: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (!s.busy) {
            list.push({ kind: "type", text: rng.pick(["Note one", "Note two", ""]) });
            list.push({ kind: "send" });
          }
          const others = SCOPES.filter((sc) => sc.id !== s.scope.id || sc.manager !== s.scope.manager);
          list.push({ kind: "switchScope", target: rng.pick(others) });
          list.push({ kind: "switchOwner" });
          if (s.pending.length > 0) {
            const p = rng.pick(s.pending);
            list.push({
              kind: "settle",
              reqId: p.id,
              outcome: rng.pick(["sent", "failed_handoff", "http_error"] as const),
            });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = { ...s, pending: [...s.pending] };
          switch (action.kind) {
            case "type": {
              typeAsk(action.text);
              next.text = action.text;
              break;
            }
            case "send": {
              const beforeLen = reqs.length;
              if (switchedAfterFlight) cov.sendAfterSwitchUnlocked += 1;
              await act(async () => button("Send").click());
              expect(reqs.length).toBe(beforeLen + 1);
              const created = reqs[reqs.length - 1]!;
              byId.set(created.id, created);
              next.busy = true;
              next.hasError = false;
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
              next.text = "";
              next.busy = false;
              next.hasError = false;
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
              next.text = "";
              next.busy = false;
              next.hasError = false;
              break;
            }
            case "settle": {
              const entry = next.pending.find((p) => p.id === action.reqId)!;
              next.pending = next.pending.filter((p) => p.id !== action.reqId);
              const req = byId.get(action.reqId)!;
              byId.delete(action.reqId);
              await act(async () => {
                if (action.outcome === "sent") {
                  req.resolve(jsonResp({ handoff: makeHandoff({ id: `h-${req.id}`, state: "sent" }) }));
                } else if (action.outcome === "failed_handoff") {
                  req.resolve(jsonResp({ handoff: makeHandoff({ id: `h-${req.id}`, state: "failed", problem: "unavailable" }) }));
                } else {
                  req.resolve(jsonResp({ error: "running", code: "meeting_running" }, 409));
                }
              });
              await flush();

              if (entry.epoch !== next.epoch) {
                if (action.outcome === "sent") cov.staleSentDropped += 1;
                else cov.staleFailDropped += 1;
              } else if (action.outcome === "sent") {
                cov.freshSentApplied += 1;
                next.doneCalls += 1;
                next.closeCalls += 1;
              } else if (action.outcome === "failed_handoff") {
                cov.freshFailedHandoffUnlocked += 1;
                next.doneCalls += 1;
                next.busy = false;
                next.hasError = true;
              } else {
                cov.freshHttpErrorUnlocked += 1;
                next.busy = false;
                next.hasError = true;
              }
              break;
            }
          }

          return {
            state: next,
            observed: {
              textValue: textarea().value,
              cancelDisabled: button("Cancel").disabled,
              hasError: document.querySelector("[role=alert]") !== null,
              doneCalls,
              closeCalls,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.textValue !== stateAfter.text) {
            errs.push(`textValue=${JSON.stringify(observed.textValue)} expected=${JSON.stringify(stateAfter.text)}`);
          }
          if (observed.cancelDisabled !== stateAfter.busy) {
            errs.push(`cancelDisabled=${String(observed.cancelDisabled)} expected=${String(stateAfter.busy)}`);
          }
          if (observed.hasError !== stateAfter.hasError) {
            errs.push(`hasError=${String(observed.hasError)} expected=${String(stateAfter.hasError)}`);
          }
          if (observed.doneCalls !== stateAfter.doneCalls) {
            errs.push(`doneCalls=${observed.doneCalls} expected=${stateAfter.doneCalls}`);
          }
          if (observed.closeCalls !== stateAfter.closeCalls) {
            errs.push(`closeCalls=${observed.closeCalls} expected=${stateAfter.closeCalls}`);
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
    expect(cov.staleSentDropped).toBeGreaterThan(0);
    expect(cov.staleFailDropped).toBeGreaterThan(0);
    expect(cov.freshSentApplied).toBeGreaterThan(0);
    expect(cov.freshFailedHandoffUnlocked).toBeGreaterThan(0);
    expect(cov.freshHttpErrorUnlocked).toBeGreaterThan(0);
    expect(cov.sendAfterSwitchUnlocked).toBeGreaterThan(0);
  });
});
