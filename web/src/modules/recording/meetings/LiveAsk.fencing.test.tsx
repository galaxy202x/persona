// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import type { ItemsPage } from "../../../lib/types";
import { runMbtAsync } from "../../../test/mbt-engine";
import type { JustMeAsk } from "./just-me";
import type { Recording } from "./recorder";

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

interface PendingItemsRead {
  id: number;
  path: string;
  signal: AbortSignal | undefined;
  ownerAtStart: string;
  cmidHint: string;
  d: Deferred<ItemsPage>;
  settled: boolean;
}

interface PendingAskSend {
  recId: string;
  text: string;
  ownerAtStart: string;
  d: Deferred<void>;
  settled: boolean;
}

const mocks = vi.hoisted(() => ({
  asks: [] as JustMeAsk[],
  recordingId: "rec-a",
  listeners: new Set<() => void>(),
  itemReads: [] as PendingItemsRead[],
  nextReadId: 1,
  askSends: [] as PendingAskSend[],
  ownerGetter: (() => "") as () => string,
  emitAsks() {
    for (const l of [...this.listeners]) l();
  },
}));

vi.mock("../../../lib/api", async (orig) => {
  const actual = await orig<typeof import("../../../lib/api")>();
  mocks.ownerGetter = () => actual.credentialOwner();
  return {
    ...actual,
    api: vi.fn((path: string, opts?: { signal?: AbortSignal }) => {
      if (path.includes("/items?")) {
        const d = deferred<ItemsPage>();
        const activeAsk = mocks.asks[0];
        mocks.itemReads.push({
          id: mocks.nextReadId++,
          path,
          signal: opts?.signal,
          ownerAtStart: actual.credentialOwner(),
          cmidHint: activeAsk?.clientMsgId ?? "",
          d,
          settled: false,
        });
        return d.promise;
      }
      return Promise.resolve({});
    }),
  };
});

vi.mock("../../../lib/store", async (orig) => {
  const actual = await orig<typeof import("../../../lib/store")>();
  return {
    ...actual,
    listenSession: vi.fn(() => () => {}),
  };
});

vi.mock("./just-me", async (orig) => {
  const actual = await orig<typeof import("./just-me")>();
  return {
    ...actual,
    justMeAsks: () => mocks.asks,
    justMeRecording: () => mocks.recordingId,
    subscribeJustMe: (fn: () => void) => {
      mocks.listeners.add(fn);
      return () => {
        mocks.listeners.delete(fn);
      };
    },
    askJustMe: vi.fn((recId: string, text: string) => {
      const d = deferred<void>();
      mocks.askSends.push({
        recId,
        text,
        ownerAtStart: mocks.ownerGetter(),
        d,
        settled: false,
      });
      return d.promise;
    }),
    retryJustMe: vi.fn(async () => {}),
  };
});

import { setToken } from "../../../lib/api";
import { LiveAsk } from "./LiveAsk";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeRec(id: string, phase: Recording["phase"] = "recording"): Recording {
  return {
    phase,
    id,
    title: `Meeting ${id}`,
    source: "mic",
    shared: false,
    screen: false,
    startedAt: 1_764_000_000_000,
    seconds: 10,
    lines: [],
    interim: null,
    link: "live",
    problem: null,
    error: null,
    bookmarks: [],
  };
}

function makeMainChatItems(cmid: string, answerText: string): ItemsPage {
  return {
    items: [
      { role: "user", kind: "text", text: "Q", client_msg_id: cmid },
      { role: "assistant", kind: "text", text: answerText },
    ],
    total: 2,
    truncated: false,
    has_more: false,
    next_before: 0,
  } as unknown as ItemsPage;
}

function setInput(el: HTMLInputElement, value: string): Promise<void> {
  return act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

async function flush(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("live-ask-owner-1");
  mocks.asks = [];
  mocks.recordingId = "rec-a";
  mocks.listeners.clear();
  mocks.itemReads = [];
  mocks.nextReadId = 1;
  mocks.askSends = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
});

describe("LiveAsk answer polling, retry scope, and submit fencing", () => {
  it("resets cached main_chat answer when clientMsgId changes on retry, aborts stale reads, and stops polling on failed asks", async () => {
    vi.useFakeTimers();
    mocks.recordingId = "rec-a";
    mocks.asks = [
      {
        id: "ask-1",
        text: "What is the budget?",
        state: "sent",
        mode: "main_chat",
        conversation: { machine_id: "m1", session_id: "s1" },
        clientMsgId: "cmid-1",
      },
    ];

    await act(async () => {
      root.render(<LiveAsk rec={makeRec("rec-a")} mode="main_chat" />);
    });

    expect(mocks.itemReads).toHaveLength(1);
    const read1 = mocks.itemReads[0];
    await act(async () => {
      read1.settled = true;
      read1.d.resolve(makeMainChatItems("cmid-1", "Very long first attempt answer that exceeds the retry answer length"));
    });
    await flush();
    expect(host.textContent).toContain("Very long first attempt answer");

    // Retry replaces clientMsgId on the SAME ask.id (AskRow stays mounted with key={ask.id}).
    mocks.asks = [
      {
        ...mocks.asks[0],
        clientMsgId: "cmid-2",
      },
    ];
    await act(async () => {
      mocks.emitAsks();
    });

    // Previous attempt's answer must disappear immediately, not linger!
    expect(host.textContent).not.toContain("Very long first attempt answer");
    expect(mocks.itemReads).toHaveLength(2);
    const read2 = mocks.itemReads[1];

    // Shorter answer for cmid-2 must be accepted (not rejected by keptAnswer comparing against cmid-1!).
    await act(async () => {
      read2.settled = true;
      read2.d.resolve(makeMainChatItems("cmid-2", "Short v2"));
    });
    await flush();
    expect(host.textContent).toContain("Short v2");

    // Start another retry (cmid-3), leave read3 pending, then transition ask to "failed".
    mocks.asks = [
      {
        ...mocks.asks[0],
        clientMsgId: "cmid-3",
      },
    ];
    await act(async () => {
      mocks.emitAsks();
    });
    expect(mocks.itemReads).toHaveLength(3);
    const read3 = mocks.itemReads[2];

    mocks.asks = [
      {
        ...mocks.asks[0],
        state: "failed",
      },
    ];
    await act(async () => {
      mocks.emitAsks();
    });
    expect(read3.signal?.aborted).toBe(true);

    // Advancing timers while failed must NOT poll /items!
    const readsBeforeTimers = mocks.itemReads.length;
    await act(async () => {
      vi.advanceTimersByTime(12_000);
    });
    expect(mocks.itemReads.length).toBe(readsBeforeTimers);
  });

  it("clears cached main_chat answer and drops late responses across credential owner switches", async () => {
    mocks.recordingId = "rec-a";
    mocks.asks = [
      {
        id: "ask-1",
        text: "Private question",
        state: "sent",
        mode: "main_chat",
        conversation: { machine_id: "m1", session_id: "s1" },
        clientMsgId: "cmid-a",
      },
    ];

    await act(async () => {
      root.render(<LiveAsk rec={makeRec("rec-a")} mode="main_chat" />);
    });
    expect(mocks.itemReads).toHaveLength(1);
    const read1 = mocks.itemReads[0];

    // Switch credential owner while read1 is in flight.
    await act(async () => {
      setToken("live-ask-owner-2");
    });
    await flush();
    expect(read1.signal?.aborted).toBe(true);

    // Late resolution of owner 1's fetch must NOT appear under owner 2.
    await act(async () => {
      read1.settled = true;
      read1.d.resolve(makeMainChatItems("cmid-a", "Secret answer from Owner 1"));
    });
    await flush();
    expect(host.textContent).not.toContain("Secret answer from Owner 1");
  });

  it("resets draft across rec.id switches, blocks form submit during starting phase, and fences onAfterSend", async () => {
    const onAfterSend = vi.fn();

    await act(async () => {
      root.render(<LiveAsk rec={makeRec("rec-a", "starting")} onAfterSend={onAfterSend} />);
    });

    // Programmatic form submit while phase === "starting" must be ignored.
    const input = host.querySelector<HTMLInputElement>('[data-testid="meeting-ask-input"]')!;
    await setInput(input, "Too early");
    const form = host.querySelector<HTMLFormElement>("form")!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(mocks.askSends).toHaveLength(0);

    // Move to recording, keep draft, then switch to rec-b -> draft must clear.
    await act(async () => {
      root.render(<LiveAsk rec={makeRec("rec-a", "recording")} onAfterSend={onAfterSend} />);
    });
    await setInput(host.querySelector<HTMLInputElement>('[data-testid="meeting-ask-input"]')!, "Draft for rec-a");

    await act(async () => {
      root.render(<LiveAsk rec={makeRec("rec-b", "recording")} onAfterSend={onAfterSend} />);
    });
    expect(host.querySelector<HTMLInputElement>('[data-testid="meeting-ask-input"]')!.value).toBe("");

    // Submit on rec-b, then switch to rec-c before askJustMe resolves -> onAfterSend must NOT fire.
    await setInput(host.querySelector<HTMLInputElement>('[data-testid="meeting-ask-input"]')!, "Question on B");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="meeting-ask-send"]')!.click();
    });
    expect(mocks.askSends).toHaveLength(1);
    const sendB = mocks.askSends[0];

    await act(async () => {
      root.render(<LiveAsk rec={makeRec("rec-c", "recording")} onAfterSend={onAfterSend} />);
    });
    await act(async () => {
      sendB.settled = true;
      sendB.d.resolve();
    });
    await flush();
    expect(onAfterSend).not.toHaveBeenCalled();
  });

  it("MBT: preserves attempt/owner answer isolation, draft scoping, and onAfterSend fencing under seeded interleavings", async () => {
    const cov = {
      retryShorterAnswerShown: 0,
      staleReadDropped: 0,
      failedStoppedReads: 0,
      staleOnAfterSendDropped: 0,
      ownerSwitchCleared: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      mocks.itemReads = [];
      mocks.nextReadId = 1;
      mocks.askSends = [];
      let recId: "rec-a" | "rec-b" = "rec-a";
      let ownerSeq = 1;
      setToken(`mbt-la-${seed}-${ownerSeq}`);
      let cmidSeq = 1;
      let askFailed = false;
      let badAfterSend = 0;
      let allowAfterSend = false;

      const makeAsk = (): JustMeAsk => ({
        id: "ask-shared",
        text: "Shared ask",
        state: askFailed ? "failed" : "sent",
        mode: "main_chat",
        conversation: { machine_id: "m1", session_id: "s1" },
        clientMsgId: `cmid-${cmidSeq}`,
      });

      mocks.recordingId = recId;
      mocks.asks = [makeAsk()];

      const onAfterSend = () => {
        if (!allowAfterSend) badAfterSend += 1;
      };

      const renderCurrent = async () => {
        await act(async () => {
          root.render(<LiveAsk rec={makeRec(recId)} mode="main_chat" onAfterSend={onAfterSend} />);
        });
      };

      await renderCurrent();

      type Action =
        | { type: "retryNewCmid" }
        | { type: "toggleFailed" }
        | { type: "switchRec" }
        | { type: "switchOwner" }
        | { type: "typeAndSubmit" }
        | { type: "resolveRead"; idx: number; short: boolean }
        | { type: "resolveSend"; idx: number };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "LiveAsk.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const openReads = mocks.itemReads.filter((x) => !x.settled);
            const openSends = mocks.askSends.filter((x) => !x.settled);
            const choices: Action[] = [
              { type: "retryNewCmid" },
              { type: "toggleFailed" },
              { type: "switchRec" },
              { type: "switchOwner" },
              { type: "typeAndSubmit" },
            ];
            if (openReads.length > 0) {
              const idx = rng.int(openReads.length);
              choices.push(
                { type: "resolveRead", idx, short: true },
                { type: "resolveRead", idx, short: false },
              );
            }
            if (openSends.length > 0) {
              choices.push({ type: "resolveSend", idx: rng.int(openSends.length) });
            }
            return choices;
          },
          step: async (state, action) => {
            const openReads = mocks.itemReads.filter((x) => !x.settled);
            const openSends = mocks.askSends.filter((x) => !x.settled);

            if (action.type === "retryNewCmid") {
              cmidSeq += 1;
              askFailed = false;
              mocks.asks = [makeAsk()];
              await act(async () => {
                mocks.emitAsks();
              });
            } else if (action.type === "toggleFailed") {
              askFailed = !askFailed;
              const beforeReads = mocks.itemReads.length;
              mocks.asks = [makeAsk()];
              await act(async () => {
                mocks.emitAsks();
              });
              if (askFailed && mocks.itemReads.length === beforeReads) {
                cov.failedStoppedReads += 1;
              }
            } else if (action.type === "switchRec") {
              recId = recId === "rec-a" ? "rec-b" : "rec-a";
              mocks.recordingId = recId;
              await renderCurrent();
            } else if (action.type === "switchOwner") {
              ownerSeq += 1;
              await act(async () => {
                setToken(`mbt-la-${seed}-${ownerSeq}`);
              });
              await flush();
              cov.ownerSwitchCleared += 1;
            } else if (action.type === "typeAndSubmit") {
              const input = host.querySelector<HTMLInputElement>('[data-testid="meeting-ask-input"]')!;
              await setInput(input, `Draft-${recId}-${cmidSeq}`);
              await act(async () => {
                host.querySelector<HTMLButtonElement>('[data-testid="meeting-ask-send"]')!.click();
              });
            } else if (action.type === "resolveRead" && openReads.length > 0) {
              const pick = openReads[action.idx % openReads.length];
              const curOwner = mocks.ownerGetter();
              const curCmid = `cmid-${cmidSeq}`;
              const isFresh =
                !askFailed &&
                pick.ownerAtStart === curOwner &&
                pick.cmidHint === curCmid &&
                !pick.signal?.aborted;
              const answerTag = action.short
                ? `ANS[${pick.ownerAtStart}|${pick.cmidHint}]`
                : `ANS[${pick.ownerAtStart}|${pick.cmidHint}] long-detailed-payload-text`;
              pick.settled = true;
              await act(async () => {
                pick.d.resolve(makeMainChatItems(pick.cmidHint, answerTag));
              });
              await flush();
              if (!isFresh) cov.staleReadDropped += 1;
              else if (action.short && cmidSeq > 1) cov.retryShorterAnswerShown += 1;
            } else if (action.type === "resolveSend" && openSends.length > 0) {
              const pick = openSends[action.idx % openSends.length];
              const curOwner = mocks.ownerGetter();
              const isFresh = pick.recId === recId && pick.ownerAtStart === curOwner;
              allowAfterSend = isFresh;
              pick.settled = true;
              await act(async () => {
                pick.d.resolve();
              });
              await flush();
              if (!isFresh) cov.staleOnAfterSendDropped += 1;
              allowAfterSend = false;
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            if (badAfterSend > 0) violations.push(`unauthorized onAfterSend fired ${badAfterSend} time(s)`);
            const text = host.textContent ?? "";
            const curOwner = mocks.ownerGetter();
            const curCmid = `cmid-${cmidSeq}`;
            const matches = [...text.matchAll(/ANS\[([^|\]]+)\|([^\]]+)\]/g)];
            for (const m of matches) {
              const [, ansOwner, ansCmid] = m;
              if (askFailed) {
                violations.push(`answer ${m[0]} rendered while ask is failed`);
              } else if (ansOwner !== curOwner || ansCmid !== curCmid) {
                violations.push(`stale answer ${m[0]} rendered for active (${curOwner}|${curCmid})`);
              }
            }
            const input = host.querySelector<HTMLInputElement>('[data-testid="meeting-ask-input"]');
            const otherRec = recId === "rec-a" ? "rec-b" : "rec-a";
            if (input && input.value.includes(`Draft-${otherRec}-`)) {
              violations.push(`draft leaked from ${otherRec}: ${input.value}`);
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.retryShorterAnswerShown).toBeGreaterThan(0);
    expect(cov.staleReadDropped).toBeGreaterThan(0);
    expect(cov.failedStoppedReads).toBeGreaterThan(0);
    expect(cov.staleOnAfterSendDropped).toBeGreaterThan(0);
    expect(cov.ownerSwitchCleared).toBeGreaterThan(0);
  });
});
