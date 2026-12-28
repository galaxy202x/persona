// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { runMbtAsync } from "../../../test/mbt-engine";
import { recording } from "../module";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

interface PendingApi {
  id: number;
  path: string;
  signal: AbortSignal | undefined;
  dedupe: boolean | undefined;
  d: Deferred<unknown>;
  settled: boolean;
}

const mocks = vi.hoisted(() => ({
  calls: [] as PendingApi[],
  nextId: 1,
}));

vi.mock("../../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../../lib/api")>();
  return {
    ...actual,
    api: vi.fn((path: string, init?: { signal?: AbortSignal; dedupe?: boolean; allowNotModified?: boolean }) => {
      // Ignore global store.ts background refreshAssistant calls (which always set allowNotModified: true).
      if (init?.allowNotModified) return Promise.resolve({});
      if (path === "/assistant" || path === "/kb/recordings") {
        const d = deferred<unknown>();
        mocks.calls.push({
          id: mocks.nextId++,
          path,
          signal: init?.signal,
          dedupe: init?.dedupe,
          d,
          settled: false,
        });
        return d.promise;
      }
      return Promise.resolve({});
    }),
  };
});

// Isolate MeetingsPage's own QuickStart / LiveMeeting / MeetingList fetches from sibling sections.
vi.mock("./TodayMeetingsSection", () => ({
  TodayMeetingsSection: () => null,
  RecordingCalendarBadge: () => null,
}));
vi.mock("./Elsewhere", () => ({
  ElsewhereConfirm: () => null,
  ElsewhereRows: () => null,
  useRecordingsElsewhere: () => [],
}));
vi.mock("./MeetingsExtensionSections", () => ({
  MeetingsExtensionSections: () => null,
}));
vi.mock("./OnlineMeetings", () => ({
  OnlineMeetings: () => null,
  useOnlineMeetingsShown: () => false,
}));
vi.mock("./LarkJoin", () => ({
  LarkJoinCard: () => null,
  LarkPicker: () => null,
  larkPickReady: () => false,
  useLark: () => ({ pick: { event: null, number: "", password: "" }, join: null }),
  useLarkJoinOn: () => false,
}));

import { setToken } from "../../../lib/api";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../../lib/manager-choice";
import { MeetingsPage } from "./MeetingsPage";
import { clearRecording, setRecorderDeps, startRecording, stopRecording } from "./recorder";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

async function flush(): Promise<void> {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en", recording.locales!);
  localStorage.clear();
  clearRecording();
  resetManagerChoice();
  setRosterDefault("mgr-1");
  setToken("meetings-owner-A");
  mocks.calls = [];
  mocks.nextId = 1;
  delete (window as { personaDesktop?: unknown }).personaDesktop;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  clearRecording();
  await act(async () => root.unmount());
  host.remove();
  localStorage.clear();
  resetManagerChoice();
});

const apiCalls = (path: string) => mocks.calls.filter((c) => c.path === path);

describe("MeetingsPage concurrency and credential/manager fencing", () => {
  it("clears QuickStart readiness/explainer state and MeetingList rows on credential and manager switches, aborts stale fetches, and drops late responses", async () => {
    await act(async () => root.render(<MeetingsPage />));
    await flush();

    expect(apiCalls("/assistant")).toHaveLength(1);
    expect(apiCalls("/kb/recordings")).toHaveLength(1);
    const asstA = apiCalls("/assistant")[0]!;
    const recA = apiCalls("/kb/recordings")[0]!;

    // Owner A / mgr-1: hub not ready, explainer enabled with private context, and one meeting in MeetingList.
    await act(async () => {
      asstA.settled = true;
      asstA.d.resolve({
        meeting_transcription_ready: false,
        meeting_live_explainer: true,
        meeting_live_explainer_context: "Secret Owner A topic",
      });
      recA.settled = true;
      recA.d.resolve({
        items: [{ id: "m-a1", kind: "recordings", name: "Owner A Standup", recording_kind: "meeting" }],
      });
    });
    await flush();

    const startBtnBefore = host.querySelector<HTMLButtonElement>('[data-testid="meeting-start"]')!;
    expect(startBtnBefore.disabled).toBe(true);
    expect(host.querySelector<HTMLInputElement>('[data-testid="meeting-quickstart-explainer-context"]')?.value).toBe(
      "Secret Owner A topic",
    );
    expect(host.textContent).toContain("Owner A Standup");

    // Switch credential owner to Owner B: Owner A's hubBlocked, explainer context, and MeetingList must clear immediately.
    await act(async () => {
      setToken("meetings-owner-B");
    });
    await flush();

    expect(host.querySelector<HTMLButtonElement>('[data-testid="meeting-start"]')!.disabled).toBe(false);
    expect(host.querySelector('[data-testid="meeting-quickstart-explainer-context"]')).toBeNull();
    expect(host.textContent).not.toContain("Owner A Standup");
    expect(apiCalls("/assistant")).toHaveLength(2);
    expect(apiCalls("/kb/recordings")).toHaveLength(2);
    const asstB1 = apiCalls("/assistant")[1]!;
    const recB1 = apiCalls("/kb/recordings")[1]!;

    // Switch manager to mgr-2 while Owner B / mgr-1 fetches are still in flight: both must abort immediately.
    await act(async () => {
      chooseManager("mgr-2");
    });
    await flush();

    expect(asstB1.signal?.aborted).toBe(true);
    expect(recB1.signal?.aborted).toBe(true);
    expect(apiCalls("/assistant")).toHaveLength(3);
    expect(apiCalls("/kb/recordings")).toHaveLength(3);
    const asstB2 = apiCalls("/assistant")[2]!;
    const recB2 = apiCalls("/kb/recordings")[2]!;

    // Late resolution of Owner B / mgr-1 requests must be dropped.
    await act(async () => {
      asstB1.settled = true;
      asstB1.d.resolve({
        meeting_transcription_ready: false,
        meeting_live_explainer: true,
        meeting_live_explainer_context: "Stale mgr-1 topic",
      });
      recB1.settled = true;
      recB1.d.resolve({
        items: [{ id: "m-b1", kind: "recordings", name: "Stale mgr-1 Meeting", recording_kind: "meeting" }],
      });
    });
    await flush();
    expect(host.textContent).not.toContain("Stale mgr-1 Meeting");
    expect(host.querySelector('[data-testid="meeting-quickstart-explainer-context"]')).toBeNull();

    // Resolving Owner B / mgr-2 commits cleanly.
    await act(async () => {
      asstB2.settled = true;
      asstB2.d.resolve({ meeting_transcription_ready: true });
      recB2.settled = true;
      recB2.d.resolve({
        items: [{ id: "m-b2", kind: "recordings", name: "Fresh mgr-2 Review", recording_kind: "meeting" }],
      });
    });
    await flush();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="meeting-start"]')!.disabled).toBe(false);
    expect(host.textContent).toContain("Fresh mgr-2 Review");
  });

  it("reloads MeetingList when a recorded meeting ends and preserves existing rows on transient refresh errors", async () => {
    const emptyKept = {
      save: async () => {},
      add: async () => {},
      read: async () => [],
      bounds: async () => null,
      drop: async () => {},
      remove: async () => {},
      forget: async () => {},
      meetings: async () => [],
    };
    setRecorderDeps({
      openAudio: async () => ({
        shared: false,
        start: async () => {},
        pause: () => {},
        onShareEnded: () => {},
        close: () => {},
      }),
      openSocket: () => ({
        binaryType: "",
        readyState: 1,
        onopen: null,
        onmessage: null,
        onclose: null,
        send: vi.fn(),
        close: vi.fn(),
      }),
      upload: async () => ({ transcription: "hub" }),
      uploadAudio: async () => ({ gaps: [] }),
      kept: emptyKept,
      locks: null,
      setTimer: () => 0,
      clearTimer: () => {},
    });

    await act(async () => root.render(<MeetingsPage />));
    await flush();

    // Resolve initial /assistant and /kb/recordings.
    const asst0 = apiCalls("/assistant")[0]!;
    const rec0 = apiCalls("/kb/recordings")[0]!;
    await act(async () => {
      asst0.settled = true;
      asst0.d.resolve({ meeting_transcription_ready: true });
      rec0.settled = true;
      rec0.d.resolve({
        items: [{ id: "m-existing", kind: "recordings", name: "Existing Meeting", recording_kind: "meeting" }],
      });
    });
    await flush();
    expect(host.textContent).toContain("Existing Meeting");

    // Start and stop a recording so refreshKey transitions to the ended recording ID.
    await act(async () => {
      await startRecording("mic", "New Session", "hub");
    });
    await flush();
    // LiveMeeting also queries /assistant; resolve it and stop recording.
    await act(async () => {
      await stopRecording();
    });
    await flush();

    // MeetingList must trigger a fresh /kb/recordings reload when refreshKey changes.
    expect(apiCalls("/kb/recordings")).toHaveLength(2);
    const recReload = apiCalls("/kb/recordings")[1]!;

    // A transient error on reload must preserve "Existing Meeting" rather than wiping the list to empty.
    await act(async () => {
      recReload.settled = true;
      recReload.d.reject(new Error("temporary outage"));
    });
    await flush();
    expect(host.textContent).toContain("Existing Meeting");
  });

  it("MBT: preserves QuickStart and MeetingList credential/manager isolation and abort invariants under seeded interleavings", async () => {
    const cov = {
      ownerSwitched: 0,
      managerSwitched: 0,
      staleAssistantDropped: 0,
      staleRecordingsDropped: 0,
      freshAssistantCommitted: 0,
      freshRecordingsCommitted: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      localStorage.clear();
      clearRecording();
      resetManagerChoice();
      setRosterDefault("m1");
      mocks.calls = [];
      mocks.nextId = 1;

      let ownerTag: "A" | "B" = "A";
      let ownerSeq = 1;
      let mgrTag: "m1" | "m2" = "m1";
      let epoch = 1;
      let scope = `${ownerTag}|${mgrTag}`;
      setToken(`mbt-meetings-${ownerTag}-${ownerSeq}`);

      interface Tracked {
        req: PendingApi;
        scope: string;
        epoch: number;
      }
      const tracked: Tracked[] = [];
      let captured = 0;
      const capture = () => {
        while (captured < mocks.calls.length) {
          tracked.push({ req: mocks.calls[captured]!, scope, epoch });
          captured += 1;
        }
      };

      await act(async () => root.render(<MeetingsPage />));
      await flush();
      capture();

      type Action =
        | { type: "switchOwner" }
        | { type: "switchManager" }
        | { type: "settleLatest"; path: "/assistant" | "/kb/recordings"; ok: boolean }
        | { type: "settle"; index: number; ok: boolean };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "recording.meetings.page.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const pending = tracked.filter((t) => !t.req.settled);
            const hasLatestAsst = pending.some(
              (t) => t.req.path === "/assistant" && t.scope === scope && t.epoch === epoch && !t.req.signal?.aborted,
            );
            const hasLatestRec = pending.some(
              (t) => t.req.path === "/kb/recordings" && t.scope === scope && t.epoch === epoch && !t.req.signal?.aborted,
            );
            const choices: Action[] = [{ type: "switchOwner" }, { type: "switchManager" }];
            if (hasLatestAsst) {
              choices.push({ type: "settleLatest", path: "/assistant", ok: true });
            }
            if (hasLatestRec) {
              choices.push(
                { type: "settleLatest", path: "/kb/recordings", ok: true },
                { type: "settleLatest", path: "/kb/recordings", ok: false },
              );
            }
            if (pending.length > 0) {
              const idx = rng.int(pending.length);
              choices.push(
                { type: "settle", index: idx, ok: true },
                { type: "settle", index: idx, ok: false },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            if (action.type === "switchOwner") {
              ownerTag = ownerTag === "A" ? "B" : "A";
              ownerSeq += 1;
              epoch += 1;
              scope = `${ownerTag}|${mgrTag}`;
              await act(async () => {
                setToken(`mbt-meetings-${ownerTag}-${ownerSeq}`);
              });
              await flush();
              capture();
              cov.ownerSwitched += 1;
            } else if (action.type === "switchManager") {
              mgrTag = mgrTag === "m1" ? "m2" : "m1";
              epoch += 1;
              scope = `${ownerTag}|${mgrTag}`;
              await act(async () => {
                chooseManager(mgrTag === "m1" ? null : mgrTag);
              });
              await flush();
              capture();
              cov.managerSwitched += 1;
            } else if (action.type === "settleLatest" || action.type === "settle") {
              const pending = tracked.filter((t) => !t.req.settled);
              const pick =
                action.type === "settleLatest"
                  ? pending.find(
                      (t) =>
                        t.req.path === action.path && t.scope === scope && t.epoch === epoch && !t.req.signal?.aborted,
                    )
                  : pending.length > 0
                    ? pending[action.index % pending.length]
                    : undefined;
              if (pick) {
                const isLatest = pick.scope === scope && pick.epoch === epoch && !pick.req.signal?.aborted;
                await act(async () => {
                  pick.req.settled = true;
                  if (pick.req.path === "/assistant") {
                    if (action.ok) {
                      pick.req.d.resolve({
                        meeting_transcription_ready: pick.scope.startsWith("B"),
                        meeting_live_explainer: true,
                        meeting_live_explainer_context: `CTX[${pick.scope}]#${pick.req.id}`,
                      });
                    } else {
                      pick.req.d.reject(new Error("assistant err"));
                    }
                  } else {
                    if (action.ok) {
                      pick.req.d.resolve({
                        items: [
                          {
                            id: `rec-${pick.req.id}`,
                            kind: "recordings",
                            name: `MEET[${pick.scope}]#${pick.req.id}`,
                            recording_kind: "meeting",
                          },
                        ],
                      });
                    } else {
                      pick.req.d.reject(new Error("recordings err"));
                    }
                  }
                });
                await flush();
                capture();
                if (pick.req.path === "/assistant") {
                  if (!isLatest) cov.staleAssistantDropped += 1;
                  else if (action.ok) cov.freshAssistantCommitted += 1;
                } else {
                  if (!isLatest) cov.staleRecordingsDropped += 1;
                  else if (action.ok) cov.freshRecordingsCommitted += 1;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const text = host.textContent ?? "";
            const meetMatch = /MEET\[([^\]]+)\]/.exec(text);
            if (meetMatch && meetMatch[1] !== scope) {
              violations.push(`foreign meeting list scope ${meetMatch[1]} rendered under active scope ${scope}`);
            }
            const ctxInput = host.querySelector<HTMLInputElement>('[data-testid="meeting-quickstart-explainer-context"]');
            const ctxVal = ctxInput?.value ?? "";
            const ctxMatch = /CTX\[([^\]]+)\]/.exec(ctxVal);
            if (ctxMatch && ctxMatch[1] !== scope) {
              violations.push(`foreign explainer context scope ${ctxMatch[1]} rendered under active scope ${scope}`);
            }
            for (const t of tracked) {
              if (!t.req.settled && (t.scope !== scope || t.epoch !== epoch) && !t.req.signal?.aborted) {
                violations.push(
                  `superseded ${t.req.path} #${t.req.id} (${t.scope} epoch ${t.epoch}) not aborted under ${scope} epoch ${epoch}`,
                );
              }
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      await act(async () => root.unmount());
      root = createRoot(host);
    }

    expect(cov.ownerSwitched).toBeGreaterThan(0);
    expect(cov.managerSwitched).toBeGreaterThan(0);
    expect(cov.staleAssistantDropped).toBeGreaterThan(0);
    expect(cov.staleRecordingsDropped).toBeGreaterThan(0);
    expect(cov.freshAssistantCommitted).toBeGreaterThan(0);
    expect(cov.freshRecordingsCommitted).toBeGreaterThan(0);
  });
});
