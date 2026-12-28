// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { LiveExplanation, MeetingExplainerState, PrivateAsk, RecordingLive } from "../../../lib/kb";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../../test/mbt-engine";
import { justMeAsks, justMeRecording } from "./just-me";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (v: T) => void;
  reject: (e: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface PendingRead {
  id: number;
  recordingId: string;
  signal?: AbortSignal;
  d: Deferred<RecordingLive>;
}

interface PendingWrite {
  id: number;
  recordingId: string;
  patch: { enabled?: boolean; context?: string };
  d: Deferred<{ explainer?: MeetingExplainerState; rev?: number }>;
}

const harness = vi.hoisted(() => ({
  listeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
  reads: [] as PendingRead[],
  writes: [] as PendingWrite[],
  toasts: [] as Array<{ text: string; tone?: string }>,
  owner: "owner-1",
  nextReqId: 1,
}));

vi.mock("../../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../../lib/store")>()),
  onHubEvent: (type: string, cb: (msg: Record<string, unknown>) => void) => {
    let set = harness.listeners.get(type);
    if (!set) {
      set = new Set();
      harness.listeners.set(type, set);
    }
    set.add(cb);
    return () => set?.delete(cb);
  },
}));

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  credentialOwner: () => harness.owner,
  api: vi.fn((path: string, init?: { method?: string; json?: Record<string, unknown>; signal?: AbortSignal }) => {
    const liveMatch = /^\/recordings\/([^/]+)\/live$/.exec(path);
    if (liveMatch) {
      const recId = decodeURIComponent(liveMatch[1]!);
      const d = deferred<RecordingLive>();
      harness.reads.push({ id: harness.nextReqId++, recordingId: recId, signal: init?.signal, d });
      return d.promise;
    }
    const expMatch = /^\/recordings\/([^/]+)\/explainer$/.exec(path);
    if (expMatch && init?.method === "PUT") {
      const recId = decodeURIComponent(expMatch[1]!);
      const d = deferred<{ explainer?: MeetingExplainerState; rev?: number }>();
      harness.writes.push({
        id: harness.nextReqId++,
        recordingId: recId,
        patch: (init.json ?? {}) as { enabled?: boolean; context?: string },
        d,
      });
      return d.promise;
    }
    return Promise.resolve({});
  }),
}));

vi.mock("../../../ui/atoms", async (orig) => {
  const actual = await orig<typeof import("../../../ui/atoms")>();
  return {
    ...actual,
    toast: (text: string, tone?: string) => {
      harness.toasts.push({ text, tone });
    },
  };
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function setInputValue(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function makeLive(opts: {
  enabled: boolean;
  context?: string;
  explanations?: LiveExplanation[];
  privateAsks?: PrivateAsk[];
  revs?: { explainer?: number; explanations?: number; private_asks?: number };
}): RecordingLive {
  return {
    next: 1,
    fed: 0,
    attendance: "off",
    explainer: { enabled: opts.enabled, context: opts.context ?? "" },
    explanations: opts.explanations ?? [],
    private_asks: opts.privateAsks ?? [],
    private_ask_enabled: true,
    private_ask_mode: "direct",
    revs: {
      explainer: opts.revs?.explainer ?? 1,
      explanations: opts.revs?.explanations ?? 1,
      private_asks: opts.revs?.private_asks ?? 1,
    },
  };
}

async function flush() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

beforeEach(async () => {
  const { addCatalogs, initI18n } = await import("../../../i18n");
  const { recording } = await import("../module");
  await initI18n("en");
  if (recording.locales) await addCatalogs(recording.locales);
  harness.listeners.clear();
  harness.reads = [];
  harness.writes = [];
  harness.toasts = [];
  harness.owner = "owner-1";
  harness.nextReqId = 1;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("LiveExplainer & useMeetingCompanionLive fencing", () => {
  it("fences in-flight GET /live across recordingId switches and never re-fetches stale closure", async () => {
    const { LiveExplainer, useMeetingCompanionLive } = await import("./LiveExplainer");
    let latest!: ReturnType<typeof useMeetingCompanionLive>;

    function Probe({ recordingId, active }: { recordingId: string; active: boolean }) {
      const companion = useMeetingCompanionLive(recordingId, active);
      latest = companion;
      return <LiveExplainer companion={companion} canFollowUp={false} onFollowUp={() => {}} />;
    }

    await act(async () => {
      root.render(<Probe recordingId="rec-a" active={true} />);
    });
    expect(harness.reads).toHaveLength(1);
    const readA = harness.reads[0]!;
    expect(readA.recordingId).toBe("rec-a");

    // Switch to rec-b while rec-a's initial live read is still in flight.
    await act(async () => {
      root.render(<Probe recordingId="rec-b" active={true} />);
    });
    expect(readA.signal?.aborted).toBe(true);
    // rec-b must immediately start its own read instead of being queued behind rec-a.
    expect(harness.reads.filter((r) => r.recordingId === "rec-b")).toHaveLength(1);
    const readB = harness.reads.find((r) => r.recordingId === "rec-b")!;

    // Resolve rec-b first, then resolve stale rec-a late.
    await act(async () => {
      readB.d.resolve(
        makeLive({
          enabled: true,
          context: "Context B",
          explanations: [{ id: "exp-b", term: "TermB", at: 10, explanation: "From B" }],
          privateAsks: [{ id: "ask-b", question: "Q B", asked_at: "2026-01-01T00:00:10Z", state: "answered", answer: "A B", mode: "direct" }],
          revs: { explainer: 2, explanations: 2, private_asks: 2 },
        }),
      );
    });
    await flush();

    await act(async () => {
      readA.d.resolve(
        makeLive({
          enabled: false,
          context: "Stale A",
          explanations: [{ id: "exp-a", term: "StaleA", at: 5, explanation: "From A" }],
          privateAsks: [{ id: "ask-a", question: "Stale Q", asked_at: "2026-01-01T00:00:05Z", state: "answered", answer: "Stale A", mode: "direct" }],
          revs: { explainer: 9, explanations: 9, private_asks: 9 },
        }),
      );
    });
    await flush();

    expect(latest.explainer.enabled).toBe(true);
    expect(latest.explainer.context).toBe("Context B");
    expect(latest.explanations.map((x) => x.term)).toEqual(["TermB"]);
    expect(justMeRecording()).toBe("rec-b");
    expect(justMeAsks().map((a) => a.text)).toEqual(["Q B"]);
    // Must not have spawned a stale re-fetch of rec-a from rec-a's finally closure.
    expect(harness.reads.filter((r) => r.recordingId === "rec-a")).toHaveLength(1);
  });

  it("does not allow a stale in-flight GET /live to revert a freshly committed updateExplainer mutation", async () => {
    const { useMeetingCompanionLive } = await import("./LiveExplainer");
    let latest!: ReturnType<typeof useMeetingCompanionLive>;

    function Probe() {
      latest = useMeetingCompanionLive("rec-1", true);
      return null;
    }

    await act(async () => {
      root.render(<Probe />);
    });
    const stalePoll = harness.reads[0]!;

    // User toggles explainer ON while the initial poll is still in flight.
    let writeDone!: Promise<boolean>;
    await act(async () => {
      writeDone = latest.updateExplainer({ enabled: true, context: "Distributed systems" });
    });
    expect(harness.writes).toHaveLength(1);
    await act(async () => {
      harness.writes[0]!.d.resolve({
        explainer: { enabled: true, context: "Distributed systems" },
        rev: 3,
      });
    });
    expect(await writeDone).toBe(true);
    expect(latest.explainer.enabled).toBe(true);
    expect(latest.explainer.context).toBe("Distributed systems");

    // Now the earlier poll resolves with older rev=1 (enabled: false, context: "").
    await act(async () => {
      stalePoll.d.resolve(
        makeLive({
          enabled: false,
          context: "",
          explanations: [{ id: "e1", term: "Raft", at: 3, explanation: "Consensus" }],
          revs: { explainer: 1, explanations: 2, private_asks: 1 },
        }),
      );
    });
    await flush();

    // Newer explanations still apply, while stale explainer rev=1 must NOT revert committed rev=3.
    expect(latest.explainer.enabled).toBe(true);
    expect(latest.explainer.context).toBe("Distributed systems");
    expect(latest.explanations.map((e) => e.term)).toEqual(["Raft"]);
  });

  it("serializes concurrent updateExplainer calls and fences stale success/error across recording switches and unmount", async () => {
    const { useMeetingCompanionLive } = await import("./LiveExplainer");
    let latest!: ReturnType<typeof useMeetingCompanionLive>;

    function Probe({ recordingId }: { recordingId: string }) {
      latest = useMeetingCompanionLive(recordingId, true);
      return null;
    }

    await act(async () => {
      root.render(<Probe recordingId="rec-a" />);
    });

    // Two synchronous updateExplainer calls before React re-renders: second must be ignored.
    let p1!: Promise<boolean>;
    let p2!: Promise<boolean>;
    await act(async () => {
      p1 = latest.updateExplainer({ enabled: true });
      p2 = latest.updateExplainer({ enabled: false });
    });
    expect(harness.writes).toHaveLength(1);
    expect(await p2).toBe(false);
    expect(latest.updating).toBe(true);

    // Switch to rec-b while rec-a's PUT is still in flight.
    await act(async () => {
      root.render(<Probe recordingId="rec-b" />);
    });
    expect(latest.updating).toBe(false);

    // Reject rec-a's in-flight PUT: must NOT toast or affect rec-b.
    await act(async () => {
      harness.writes[0]!.d.reject(new Error("network down"));
    });
    expect(await p1).toBe(false);
    expect(harness.toasts).toHaveLength(0);

    // Start a PUT on rec-b, then unmount before it fails: must NOT toast after unmount.
    let p3!: Promise<boolean>;
    await act(async () => {
      p3 = latest.updateExplainer({ enabled: true });
    });
    expect(harness.writes).toHaveLength(2);
    await act(async () => {
      root.unmount();
    });
    await act(async () => {
      harness.writes[1]!.d.reject(new Error("boom after unmount"));
    });
    expect(await p3).toBe(false);
    expect(harness.toasts).toHaveLength(0);
    // Re-create root so afterEach unmount stays clean.
    root = createRoot(host);
  });

  it("preserves user context draft in LiveExplainer while editing across background polls", async () => {
    const { LiveExplainer, useMeetingCompanionLive } = await import("./LiveExplainer");

    function Probe() {
      const companion = useMeetingCompanionLive("rec-edit", true, {
        explainerSupported: true,
        explainerEnabled: true,
        explainerContext: "Initial",
      });
      return <LiveExplainer companion={companion} canFollowUp={false} onFollowUp={() => {}} />;
    }

    await act(async () => {
      root.render(<Probe />);
    });
    await act(async () => {
      harness.reads[0]!.d.resolve(makeLive({ enabled: true, context: "Initial", revs: { explainer: 1 } }));
    });
    await flush();

    // Open editor and type an unsaved draft.
    await act(async () => {
      (host.querySelector('[data-testid="meeting-explainer-context-btn"]') as HTMLButtonElement).click();
    });
    const input = host.querySelector('[data-testid="meeting-explainer-context-input"]') as HTMLInputElement;
    await act(async () => {
      setInputValue(input, "My in-progress context edit");
    });

    // Background poll arrives with an updated server context: active draft must not be overwritten.
    await act(async () => {
      for (const cb of harness.listeners.get("meeting_live") ?? []) {
        cb({ recording_id: "rec-edit", changed: ["explainer"], revs: { explainer: 2 } });
      }
    });
    expect(harness.reads).toHaveLength(2);
    await act(async () => {
      harness.reads[1]!.d.resolve(makeLive({ enabled: true, context: "Server sync", revs: { explainer: 2 } }));
    });
    await flush();

    const stillOpen = host.querySelector('[data-testid="meeting-explainer-context-input"]') as HTMLInputElement | null;
    expect(stillOpen).not.toBeNull();
    expect(stillOpen!.value).toBe("My in-progress context edit");
  });

  it("satisfies bounded deterministic seeded MBT interleavings across switches, polls, and mutations", async () => {
    const { useMeetingCompanionLive } = await import("./LiveExplainer");

    const cov = {
      switchDuringRead: 0,
      switchDuringWrite: 0,
      staleReadIgnored: 0,
      staleRevReadIgnored: 0,
      staleWriteIgnored: 0,
      duplicateWriteBlocked: 0,
      writeSucceeded: 0,
      readApplied: 0,
      toggleInactive: 0,
    };

    type RecId = "rec-a" | "rec-b";
    interface TrackedRead {
      reqId: number;
      recId: RecId;
      scopeEpoch: number;
      readEpoch: number;
      writeGenAtStart: number;
    }
    interface TrackedWrite {
      reqId: number;
      recId: RecId;
      scopeEpoch: number;
      enabled: boolean;
      context: string;
    }
    interface ModelState {
      recId: RecId;
      active: boolean;
      scopeEpoch: number;
      readEpoch: number;
      writeGen: number;
      explainerRev: number;
      explanationsRev: number;
      enabled: boolean;
      context: string;
      terms: string[];
      updating: boolean;
      pendingReads: TrackedRead[];
      pendingWrites: TrackedWrite[];
      nextServerRev: number;
    }

    type Action =
      | { kind: "switch_rec"; recId: RecId }
      | { kind: "toggle_active" }
      | { kind: "trigger_refresh" }
      | { kind: "resolve_read"; reqId: number; staleRev: boolean; enabled: boolean; term: string }
      | { kind: "reject_read"; reqId: number }
      | { kind: "start_write"; enabled: boolean; context: string; rapidDouble: boolean }
      | { kind: "resolve_write"; reqId: number }
      | { kind: "reject_write"; reqId: number };

    for (let seed = 1; seed <= 20; seed++) {
      harness.listeners.clear();
      harness.reads = [];
      harness.writes = [];
      harness.toasts = [];
      harness.nextReqId = 1;

      let latest!: ReturnType<typeof useMeetingCompanionLive>;
      let setProps!: (next: { recId: RecId; active: boolean }) => void;

      function Harness() {
        const [p, setP] = useState<{ recId: RecId; active: boolean }>({ recId: "rec-a", active: true });
        setProps = setP;
        latest = useMeetingCompanionLive(p.recId, p.active, {
          explainerSupported: true,
          explainerEnabled: false,
          explainerContext: "",
        });
        return null;
      }

      await act(async () => {
        root.render(<Harness />);
      });

      const seenReadIds = new Set<number>();
      const seenWriteIds = new Set<number>();

      const captureNewReads = (scopeEpoch: number, readEpoch: number, writeGen: number): TrackedRead[] => {
        const added: TrackedRead[] = [];
        for (const r of harness.reads) {
          if (seenReadIds.has(r.id)) continue;
          seenReadIds.add(r.id);
          added.push({
            reqId: r.id,
            recId: r.recordingId as RecId,
            scopeEpoch,
            readEpoch,
            writeGenAtStart: writeGen,
          });
        }
        return added;
      };

      const model: AsyncMbtModel<
        ModelState,
        Action,
        { enabled: boolean; context: string; terms: string[]; updating: boolean }
      > = {
        name: "LiveExplainerCompanionFencing",
        initial(): ModelState {
          const initialReads = captureNewReads(1, 1, 0);
          return {
            recId: "rec-a",
            active: true,
            scopeEpoch: 1,
            readEpoch: 1,
            writeGen: 0,
            explainerRev: -1,
            explanationsRev: -1,
            enabled: false,
            context: "",
            terms: [],
            updating: false,
            pendingReads: initialReads,
            pendingWrites: [],
            nextServerRev: 1,
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          const other: RecId = s.recId === "rec-a" ? "rec-b" : "rec-a";
          list.push({ kind: "switch_rec", recId: other });
          list.push({ kind: "toggle_active" });
          if (s.active) list.push({ kind: "trigger_refresh" });
          list.push({
            kind: "start_write",
            enabled: !s.enabled,
            context: `ctx-${s.nextServerRev}`,
            rapidDouble: rng.bool(0.4),
          });
          if (s.pendingReads.length > 0) {
            const pick = rng.pick(s.pendingReads);
            list.push({
              kind: "resolve_read",
              reqId: pick.reqId,
              staleRev: rng.bool(0.4),
              enabled: rng.bool(0.5),
              term: `T${pick.reqId}`,
            });
            list.push({ kind: "reject_read", reqId: pick.reqId });
          }
          if (s.pendingWrites.length > 0) {
            const pick = rng.pick(s.pendingWrites);
            list.push({ kind: "resolve_write", reqId: pick.reqId });
            list.push({ kind: "reject_write", reqId: pick.reqId });
          }
          return list;
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            terms: [...s.terms],
            pendingReads: [...s.pendingReads],
            pendingWrites: [...s.pendingWrites],
          };

          switch (action.kind) {
            case "switch_rec": {
              if (s.pendingReads.some((r) => r.scopeEpoch === s.scopeEpoch)) cov.switchDuringRead += 1;
              if (s.pendingWrites.some((w) => w.scopeEpoch === s.scopeEpoch)) cov.switchDuringWrite += 1;
              next.recId = action.recId;
              next.scopeEpoch += 1;
              next.readEpoch += 1;
              next.writeGen = 0;
              next.explainerRev = -1;
              next.explanationsRev = -1;
              next.enabled = false;
              next.context = "";
              next.terms = [];
              next.updating = false;
              await act(async () => {
                setProps({ recId: action.recId, active: s.active });
              });
              await flush();
              next.pendingReads.push(...captureNewReads(next.scopeEpoch, next.readEpoch, next.writeGen));
              break;
            }
            case "toggle_active": {
              next.active = !s.active;
              next.readEpoch += 1;
              if (!next.active) cov.toggleInactive += 1;
              await act(async () => {
                setProps({ recId: s.recId, active: next.active });
              });
              await flush();
              next.pendingReads.push(...captureNewReads(next.scopeEpoch, next.readEpoch, next.writeGen));
              break;
            }
            case "trigger_refresh": {
              await act(async () => {
                latest.refreshNow();
              });
              await flush();
              next.pendingReads.push(...captureNewReads(next.scopeEpoch, next.readEpoch, next.writeGen));
              break;
            }
            case "resolve_read": {
              const tracked = next.pendingReads.find((r) => r.reqId === action.reqId)!;
              next.pendingReads = next.pendingReads.filter((r) => r.reqId !== action.reqId);
              const raw = harness.reads.find((r) => r.id === action.reqId)!;
              const isCurrent = tracked.scopeEpoch === s.scopeEpoch && tracked.readEpoch === s.readEpoch;
              const expRev =
                action.staleRev && s.explainerRev > 0
                  ? Math.max(0, s.explainerRev - 1)
                  : next.nextServerRev++;
              const listRev = next.nextServerRev++;
              await act(async () => {
                raw.d.resolve(
                  makeLive({
                    enabled: action.enabled,
                    context: `poll-${action.reqId}`,
                    explanations: [{ id: `e-${action.reqId}`, term: action.term, at: 1, explanation: "desc" }],
                    revs: { explainer: expRev, explanations: listRev, private_asks: listRev },
                  }),
                );
              });
              await flush();
              if (!isCurrent) {
                cov.staleReadIgnored += 1;
              } else {
                const explainerIsStale =
                  (tracked.writeGenAtStart !== s.writeGen && expRev <= s.explainerRev) ||
                  expRev < s.explainerRev;
                if (explainerIsStale) {
                  cov.staleRevReadIgnored += 1;
                } else {
                  next.enabled = action.enabled;
                  next.context = `poll-${action.reqId}`;
                  next.explainerRev = Math.max(s.explainerRev, expRev);
                  cov.readApplied += 1;
                }
                if (listRev >= s.explanationsRev) {
                  next.terms = [action.term];
                  next.explanationsRev = Math.max(s.explanationsRev, listRev);
                }
              }
              next.pendingReads.push(...captureNewReads(next.scopeEpoch, next.readEpoch, next.writeGen));
              break;
            }
            case "reject_read": {
              const tracked = next.pendingReads.find((r) => r.reqId === action.reqId)!;
              next.pendingReads = next.pendingReads.filter((r) => r.reqId !== action.reqId);
              const raw = harness.reads.find((r) => r.id === action.reqId)!;
              await act(async () => {
                raw.d.reject(new Error("poll failed"));
              });
              await flush();
              if (tracked.scopeEpoch !== s.scopeEpoch || tracked.readEpoch !== s.readEpoch) {
                cov.staleReadIgnored += 1;
              }
              next.pendingReads.push(...captureNewReads(next.scopeEpoch, next.readEpoch, next.writeGen));
              break;
            }
            case "start_write": {
              const writesBefore = harness.writes.length;
              await act(async () => {
                void latest.updateExplainer({ enabled: action.enabled, context: action.context });
                if (action.rapidDouble) {
                  void latest.updateExplainer({ enabled: !action.enabled, context: "dropped-double" });
                }
              });
              await flush();
              const spawned = harness.writes.slice(writesBefore).filter((w) => !seenWriteIds.has(w.id));
              if (s.updating || action.rapidDouble) cov.duplicateWriteBlocked += 1;
              if (!s.updating) {
                next.updating = true;
                for (const w of spawned) {
                  seenWriteIds.add(w.id);
                  next.pendingWrites.push({
                    reqId: w.id,
                    recId: w.recordingId as RecId,
                    scopeEpoch: s.scopeEpoch,
                    enabled: action.enabled,
                    context: action.context,
                  });
                }
              }
              break;
            }
            case "resolve_write": {
              const tracked = next.pendingWrites.find((w) => w.reqId === action.reqId)!;
              next.pendingWrites = next.pendingWrites.filter((w) => w.reqId !== action.reqId);
              const raw = harness.writes.find((w) => w.id === action.reqId)!;
              const rev = next.nextServerRev++;
              await act(async () => {
                raw.d.resolve({
                  explainer: { enabled: tracked.enabled, context: tracked.context },
                  rev,
                });
              });
              await flush();
              if (tracked.scopeEpoch === s.scopeEpoch) {
                next.updating = false;
                next.writeGen += 1;
                next.explainerRev = Math.max(s.explainerRev, rev);
                next.enabled = tracked.enabled;
                next.context = tracked.context;
                cov.writeSucceeded += 1;
              } else {
                cov.staleWriteIgnored += 1;
              }
              break;
            }
            case "reject_write": {
              const tracked = next.pendingWrites.find((w) => w.reqId === action.reqId)!;
              next.pendingWrites = next.pendingWrites.filter((w) => w.reqId !== action.reqId);
              const raw = harness.writes.find((w) => w.id === action.reqId)!;
              await act(async () => {
                raw.d.reject(new Error("put failed"));
              });
              await flush();
              if (tracked.scopeEpoch === s.scopeEpoch) {
                next.updating = false;
              } else {
                cov.staleWriteIgnored += 1;
              }
              break;
            }
          }

          return {
            state: next,
            observed: {
              enabled: latest.explainer.enabled,
              context: latest.explainer.context ?? "",
              terms: latest.explanations.map((e) => e.term),
              updating: latest.updating,
            },
          };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.enabled !== stateAfter.enabled) {
            errs.push(`enabled=${String(observed.enabled)} expected=${String(stateAfter.enabled)}`);
          }
          if (observed.context !== stateAfter.context) {
            errs.push(`context=${JSON.stringify(observed.context)} expected=${JSON.stringify(stateAfter.context)}`);
          }
          if (JSON.stringify(observed.terms) !== JSON.stringify(stateAfter.terms)) {
            errs.push(`terms=${JSON.stringify(observed.terms)} expected=${JSON.stringify(stateAfter.terms)}`);
          }
          if (observed.updating !== stateAfter.updating) {
            errs.push(`updating=${String(observed.updating)} expected=${String(stateAfter.updating)}`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps: 25 });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
      await act(async () => {
        root.unmount();
      });
      root = createRoot(host);
    }

    expect(cov.switchDuringRead).toBeGreaterThan(0);
    expect(cov.switchDuringWrite).toBeGreaterThan(0);
    expect(cov.staleReadIgnored).toBeGreaterThan(0);
    expect(cov.staleRevReadIgnored).toBeGreaterThan(0);
    expect(cov.staleWriteIgnored).toBeGreaterThan(0);
    expect(cov.duplicateWriteBlocked).toBeGreaterThan(0);
    expect(cov.writeSucceeded).toBeGreaterThan(0);
    expect(cov.readApplied).toBeGreaterThan(0);
    expect(cov.toggleInactive).toBeGreaterThan(0);
  });
});
