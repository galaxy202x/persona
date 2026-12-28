// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";
import type { IncomingCallView } from "./IncomingCall";

const { api } = vi.hoisted(() => ({ api: vi.fn() }));
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));

const { UrgentCallFallback } = await import("./UrgentCallFallback");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred {
  kind: "send" | "state";
  callId: string;
  epoch: number;
  text?: string;
  resolve: (value?: unknown) => void;
  reject: (reason?: unknown) => void;
}

function makeCall(id: string, title = `Call ${id}`, opener = `Opening ${id}`): IncomingCallView {
  return {
    id,
    title,
    machine_id: `box-${id}`,
    conversation_id: `conv-${id}`,
    context_packet: { opening_line: opener },
  } as unknown as IncomingCallView;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  api.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const field = () => host.querySelector<HTMLInputElement>('[data-testid="walkie-talkie-input"]');
const sendBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="walkie-talkie-send"]');
const hangupBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="walkie-talkie-hangup"]');

const setInput = (input: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
};

describe("UrgentCallFallback concurrency fencing", () => {
  it("blocks synchronous duplicate send and duplicate hangup submissions", async () => {
    const pending: Deferred[] = [];
    const onDone = vi.fn();
    api.mockImplementation((path: string, init?: { json?: { text?: string } }) => new Promise((resolve, reject) => {
      pending.push({
        kind: path.endsWith("/send") ? "send" : "state",
        callId: "call-1",
        epoch: 1,
        text: init?.json?.text,
        resolve,
        reject,
      });
    }));

    act(() => root.render(<UrgentCallFallback call={makeCall("call-1")} onDone={onDone} />));
    act(() => setInput(field()!, "Hold on"));
    act(() => {
      sendBtn()!.click();
      sendBtn()!.click();
    });
    expect(pending.filter((p) => p.kind === "send")).toHaveLength(1);

    pending[0]!.resolve({});
    await flush();
    expect(host.textContent).toContain("Hold on");

    act(() => {
      hangupBtn()!.click();
      hangupBtn()!.click();
    });
    expect(pending.filter((p) => p.kind === "state")).toHaveLength(1);

    pending[1]!.resolve({});
    await flush();
    expect(onDone).toHaveBeenCalledTimes(1);
  });

  it("suppresses stale onDone after unmount when a replacement call takes over", async () => {
    const pending: Deferred[] = [];
    const onDone = vi.fn();
    api.mockImplementation((path: string) => new Promise((resolve, reject) => {
      pending.push({
        kind: path.endsWith("/send") ? "send" : "state",
        callId: "call-1",
        epoch: 1,
        resolve,
        reject,
      });
    }));

    act(() => root.render(<UrgentCallFallback key="call-1" call={makeCall("call-1")} onDone={onDone} />));
    act(() => hangupBtn()!.click());
    expect(pending).toHaveLength(1);

    // IncomingCallHost switches key to call-2, unmounting call-1 before its state POST settles.
    act(() => root.render(<UrgentCallFallback key="call-2" call={makeCall("call-2")} onDone={onDone} />));

    pending[0]!.resolve({});
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(host.textContent).toContain("Opening call-2");
  });

  it("resets transcript and fences late send/hangup completions across in-place call switches including ABA", async () => {
    const pending: Deferred[] = [];
    const onDone = vi.fn();
    api.mockImplementation((path: string, init?: { json?: { text?: string } }) => new Promise((resolve, reject) => {
      const m = /calls\/([^/]+)\/state|sessions\/conv-([^/]+)\/send/.exec(path);
      pending.push({
        kind: path.endsWith("/send") ? "send" : "state",
        callId: m?.[1] ?? m?.[2] ?? "",
        epoch: 0,
        text: init?.json?.text,
        resolve,
        reject,
      });
    }));

    const call1 = makeCall("call-1", "First Call", "First opener");
    const call2 = makeCall("call-2", "Second Call", "Second opener");
    act(() => root.render(<UrgentCallFallback call={call1} onDone={onDone} />));
    act(() => setInput(field()!, "Reply for call 1"));
    act(() => sendBtn()!.click());
    act(() => hangupBtn()!.click());
    expect(pending).toHaveLength(2);

    // Switch in place to call-2.
    act(() => root.render(<UrgentCallFallback call={call2} onDone={onDone} />));
    expect(host.textContent).toContain("Second opener");
    expect(host.textContent).not.toContain("First opener");
    expect(field()!.value).toBe("");

    // Late send from call-1 resolves while on call-2 -> must not leak into call-2 transcript.
    pending[0]!.resolve({});
    await flush();
    expect(host.textContent).not.toContain("Reply for call 1");

    // ABA switch back to call-1 -> stale hangup from first call-1 epoch must not dismiss the new call-1 epoch.
    act(() => root.render(<UrgentCallFallback call={call1} onDone={onDone} />));
    pending[1]!.resolve({});
    await flush();
    expect(onDone).not.toHaveBeenCalled();
  });

  it("holds send/hangup isolation across seeded random interleavings (MBT)", async () => {
    const hits = {
      sendDupBlocked: 0,
      hangupDupBlocked: 0,
      staleSendDropped: 0,
      staleHangupDropped: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
      liveHangupDelivered: 0,
    };

    const callPool = [makeCall("c1", "Call 1", "Opener 1"), makeCall("c2", "Call 2", "Opener 2"), makeCall("c3", "Call 3", "Opener 3")];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 7919);
      let mounted = true;
      let currentEpoch = 1;
      let activeCall = callPool[0]!;
      let prevCallId = "";
      const pending: Deferred[] = [];
      const doneEvents: { epoch: number; callId: string }[] = [];

      api.mockReset();
      api.mockImplementation((path: string, init?: { json?: { text?: string } }) => new Promise((resolve, reject) => {
        const kind = path.endsWith("/send") ? "send" : "state";
        pending.push({
          kind,
          callId: activeCall.id,
          epoch: currentEpoch,
          text: init?.json?.text,
          resolve,
          reject,
        });
      }));

      const renderCurrent = () => {
        const epochSnapshot = currentEpoch;
        const callSnapshot = activeCall;
        act(() => root.render(
          <UrgentCallFallback
            call={callSnapshot}
            onDone={() => doneEvents.push({ epoch: epochSnapshot, callId: callSnapshot.id })}
          />,
        ));
      };

      renderCurrent();
      await flush();

      for (let step = 0; step < 26; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.7)) {
            const [op] = pending.splice(rng.int(pending.length), 1);
            const doneBefore = doneEvents.length;
            if (rng.bool(0.4)) op!.reject(new Error(`unmounted-${op!.callId}`));
            else op!.resolve({});
            await flush();
            expect(doneEvents.length).toBe(doneBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            activeCall = rng.pick(callPool);
            currentEpoch += 1;
            renderCurrent();
            await flush();
          }
          continue;
        }

        if (roll < 20) {
          // Switch to another call (including ABA back to prevCallId).
          const others = callPool.filter((c) => c.id !== activeCall.id);
          const next = prevCallId && prevCallId !== activeCall.id && rng.bool(0.5)
            ? callPool.find((c) => c.id === prevCallId)!
            : rng.pick(others);
          if (next.id === prevCallId) hits.abaSwitch += 1;
          prevCallId = activeCall.id;
          activeCall = next;
          currentEpoch += 1;
          renderCurrent();
          await flush();
        } else if (roll < 28) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          currentEpoch += 1;
        } else if (roll < 55) {
          // Synchronous double-click on Send.
          const input = field();
          if (input && !input.disabled) {
            const msg = `msg-${seed}-${step}`;
            act(() => setInput(input, msg));
            const btn = sendBtn();
            if (btn && !btn.disabled) {
              const before = pending.filter((p) => p.kind === "send").length;
              act(() => {
                btn.click();
                btn.click();
              });
              const after = pending.filter((p) => p.kind === "send").length;
              expect(after - before).toBeLessThanOrEqual(1);
              if (after - before === 1) hits.sendDupBlocked += 1;
              await flush();
            }
          }
        } else if (roll < 74) {
          // Synchronous double-click on Hangup.
          const btn = hangupBtn();
          if (btn && !btn.disabled) {
            const before = pending.filter((p) => p.kind === "state").length;
            act(() => {
              btn.click();
              btn.click();
            });
            const after = pending.filter((p) => p.kind === "state").length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.hangupDupBlocked += 1;
            await flush();
          }
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.epoch !== currentEpoch);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(pending.length);
          const [op] = pending.splice(idx, 1);
          const isStale = op!.epoch !== currentEpoch;
          const fail = rng.bool(0.4);
          const doneBefore = doneEvents.length;

          if (fail) op!.reject(new Error(`err-${op!.callId}`));
          else op!.resolve({});
          await flush();

          if (isStale) {
            expect(doneEvents.length).toBe(doneBefore);
            if (op!.kind === "send") {
              if (op!.text) expect(host.textContent).not.toContain(op!.text);
              hits.staleSendDropped += 1;
            } else {
              hits.staleHangupDropped += 1;
            }
          } else if (op!.kind === "state") {
            expect(doneEvents.length).toBe(doneBefore + 1);
            expect(doneEvents[doneEvents.length - 1]).toEqual({ epoch: currentEpoch, callId: activeCall.id });
            hits.liveHangupDelivered += 1;
          }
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

    expect(hits.sendDupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.hangupDupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.staleSendDropped).toBeGreaterThanOrEqual(3);
    expect(hits.staleHangupDropped).toBeGreaterThanOrEqual(3);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    expect(hits.liveHangupDelivered).toBeGreaterThanOrEqual(4);
  });
});
