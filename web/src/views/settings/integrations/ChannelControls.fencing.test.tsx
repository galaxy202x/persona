// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../../i18n";
import type { ChannelDetail, ChannelPrompt } from "../../../lib/channels";
import { createPrng } from "../../../test/mbt-engine";
import type { ChannelController } from "../useChannelController";

interface PendingBind {
  channelName: string;
  step: string;
  vals: Record<string, string>;
  ownerAtStart: string;
  instanceId: number;
  scopeEpochAtStart: number;
  cancelledAtStart: number;
  quiet: boolean;
  resolve: (p: ChannelPrompt) => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  toasts: [] as { text: string; tone?: string }[],
  forgetCalls: 0,
}));

const setOwner = (next: string) => {
  harness.currentOwner = next;
  harness.ownerListeners.forEach((fn) => fn());
};

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  credentialOwner: () => harness.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    harness.ownerListeners.add(listener);
    return () => harness.ownerListeners.delete(listener);
  },
}));

vi.mock("../../../lib/channels", async (orig) => ({
  ...(await orig<typeof import("../../../lib/channels")>()),
  forgetChannels: () => {
    harness.forgetCalls += 1;
  },
}));

vi.mock("../../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../../ui/atoms")>()),
  toast: (text: string, tone?: string) => {
    harness.toasts.push({ text, tone });
  },
}));

const { BindSteps, ChannelBindingBlock } = await import("./ChannelControls");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
};

const buttonsByText = (label: string) =>
  [...document.body.querySelectorAll<HTMLButtonElement>("button")].filter(
    (b) => b.textContent?.trim() === label,
  );

beforeEach(async () => {
  await initI18n("en");
  harness.currentOwner = "owner-a";
  harness.ownerListeners.clear();
  harness.toasts.length = 0;
  harness.forgetCalls = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
});

describe("ChannelControls concurrency and scope fencing", () => {
  it("blocks duplicate synchronous bind submissions and suppresses quiet polls while manual submission is in flight", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const calls: { step: string; vals: Record<string, string>; resolve: (p: ChannelPrompt) => void }[] = [];
    const bind = vi.fn((step: string, vals: Record<string, string>) =>
      new Promise<ChannelPrompt>((resolve) => {
        calls.push({ step, vals, resolve });
      }),
    );

    act(() =>
      root.render(<BindSteps c={{ name: "Slack", bind: "code" }} bind={bind} onDone={async () => {}} />),
    );
    await flush();

    // Rapid double-click on Start button must issue only one bind("", {}) call.
    const startBtn = host.querySelector<HTMLButtonElement>("button")!;
    act(() => {
      startBtn.click();
      startBtn.click();
    });
    expect(calls).toHaveLength(1);

    // Resolve with a polled form step (device_code with interval=1).
    calls.shift()!.resolve({
      step: "code",
      kind: "device_code",
      user_code: "ABCD-1234",
      interval: 1,
    });
    await flush();
    expect(host.textContent).toContain("ABCD-1234");

    // Advance timer to trigger one poll; poll runs quietly.
    await act(async () => { vi.advanceTimersByTime(1000); });
    await flush();
    expect(calls).toHaveLength(1);
    const poll1 = calls.shift()!;

    // Owner switches while poll1 is in flight -> UI resets synchronously and stale poll1 completion is ignored.
    await act(async () => setOwner("owner-b"));
    await flush();
    expect(host.textContent).not.toContain("ABCD-1234");

    poll1.resolve({ step: "code", kind: "device_code", user_code: "STALE-9999", interval: 1 });
    await flush();
    expect(host.textContent).not.toContain("STALE-9999");
  });

  it("delivers same-scope onDone reconciliation after local unmount while blocking post-unmount toasts and cross-owner callbacks", async () => {
    const calls: { resolve: (p: ChannelPrompt) => void }[] = [];
    const bind = vi.fn(() => new Promise<ChannelPrompt>((resolve) => calls.push({ resolve })));
    const onDone = vi.fn(async () => {});

    act(() =>
      root.render(<BindSteps c={{ name: "Telegram", bind: "qr" }} bind={bind} onDone={onDone} />),
    );
    await flush();

    act(() => host.querySelector<HTMLButtonElement>("button")!.click());
    expect(calls).toHaveLength(1);

    // Local unmount (same owner) while bind is in flight.
    act(() => root.unmount());
    calls.shift()!.resolve({ done: true, account: "@tg-bot" });
    await flush();

    // Same-scope reconciliation runs without emitting post-unmount toasts.
    expect(onDone).toHaveBeenCalledTimes(1);
    expect(harness.forgetCalls).toBe(1);
    expect(harness.toasts).toHaveLength(0);

    // Repeat with owner switch after unmount: cross-owner completion must NOT call onDone.
    root = createRoot(host);
    onDone.mockClear();
    harness.forgetCalls = 0;
    act(() =>
      root.render(<BindSteps c={{ name: "Telegram", bind: "qr" }} bind={bind} onDone={onDone} />),
    );
    await flush();
    act(() => host.querySelector<HTMLButtonElement>("button")!.click());
    expect(calls).toHaveLength(1);

    act(() => root.unmount());
    await act(async () => setOwner("owner-b"));
    calls.shift()!.resolve({ done: true, account: "@tg-stale" });
    await flush();

    expect(onDone).not.toHaveBeenCalled();
    expect(harness.forgetCalls).toBe(0);
    expect(harness.toasts).toHaveLength(0);
  });

  it("serializes ChannelBindingBlock unbind confirmation and fences stale unbind toast across resourceKey switches", async () => {
    const unbindResolvers: ((ok: boolean) => void)[] = [];
    const makeCtl = (resourceKey: string, name: string): ChannelController => ({
      resourceKey,
      detail: {
        id: resourceKey,
        name,
        kind: "im",
        source: "builtin",
        installed: true,
        enabled: true,
        state: "connected",
        capabilities: { push: true },
        bind: "qr",
        account: { name: `${name} Acc` },
      } as ChannelDetail,
      error: "",
      conflict: "",
      loading: false,
      busy: "",
      testFeedback: null,
      load: async () => {},
      bind: vi.fn(),
      change: async () => {},
      unbind: vi.fn(() => new Promise<boolean>((resolve) => unbindResolvers.push(resolve))),
      runTest: async () => {},
    });

    const ctlA = makeCtl("alpha/ch-a", "Alpha");
    const ctlB = makeCtl("beta/ch-b", "Beta");

    act(() => root.render(<ChannelBindingBlock ctl={ctlA} />));
    await flush();

    // Open unbind dialog and rapidly double-click confirm Unbind.
    act(() => buttonsByText(t("settings-channels.unbind"))[0]!.click());
    await flush();
    const confirmBtns = buttonsByText(t("settings-channels.unbind"));
    const confirmBtn = confirmBtns[confirmBtns.length - 1]!;
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(unbindResolvers).toHaveLength(1);

    // Switch channel resourceKey while unbind is in flight -> dialog closes synchronously and late resolution does not toast.
    act(() => root.render(<ChannelBindingBlock ctl={ctlB} />));
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    unbindResolvers.shift()!(true);
    await flush();
    expect(harness.toasts).toHaveLength(0);
  });

  it("satisfies concurrency, cancel, unmount reconciliation, and owner fencing invariants across bounded interleavings (16 seeds)", async () => {
    const channels = [
      { name: "ChA", bind: "qr" as const },
      { name: "ChB", bind: "qr" as const },
    ];
    const hits = {
      dupBlocked: 0,
      liveDone: 0,
      sameScopeUnmountDone: 0,
      crossScopeDropped: 0,
      cancelledDropped: 0,
      unmountOwnerSwitchBlocked: 0,
      ownerSwitch: 0,
      channelSwitch: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6151);
      harness.currentOwner = "owner-a";
      harness.toasts.length = 0;
      harness.forgetCalls = 0;

      const pending: PendingBind[] = [];
      let activeIdx = 0;
      let mounted = true;
      let nextInstanceId = 1;
      let curInstanceId = 1;
      const instScopeEpoch = new Map<number, number>([[1, 0]]);
      const instCancelEpoch = new Map<number, number>([[1, 0]]);
      let doneCount = 0;

      const makeBind = (channelName: string) =>
        (step: string, vals: Record<string, string>) =>
          new Promise<ChannelPrompt>((resolve, reject) => {
            pending.push({
              channelName,
              step,
              vals,
              ownerAtStart: harness.currentOwner,
              instanceId: curInstanceId,
              scopeEpochAtStart: instScopeEpoch.get(curInstanceId) ?? 0,
              cancelledAtStart: instCancelEpoch.get(curInstanceId) ?? 0,
              quiet: step !== "",
              resolve,
              reject,
            });
          });

      const renderCur = () => {
        const ch = channels[activeIdx]!;
        act(() =>
          root.render(
            <BindSteps
              c={ch}
              bind={makeBind(ch.name)}
              onDone={async () => {
                doneCount += 1;
              }}
            />,
          ),
        );
      };

      const settleReq = async (req: PendingBind, outcome: "done" | "step" | "error") => {
        const doneBefore = doneCount;
        const toastsBefore = harness.toasts.length;
        const sameScope =
          (instScopeEpoch.get(req.instanceId) ?? -1) === req.scopeEpochAtStart &&
          harness.currentOwner === req.ownerAtStart;
        const notCancelled = (instCancelEpoch.get(req.instanceId) ?? -1) === req.cancelledAtStart;
        const isLive = mounted && curInstanceId === req.instanceId && sameScope && notCancelled;

        if (outcome === "error") req.reject(new Error(`err-${req.channelName}`));
        else if (outcome === "done") req.resolve({ done: true, account: `acc-${req.channelName}` });
        else req.resolve({ step: "scan", kind: "qr", qr: { size: 2, rows: ["10", "01"] }, interval: 60 });
        await flush();

        if (outcome === "done") {
          if (isLive) {
            expect(doneCount).toBe(doneBefore + 1);
            expect(harness.toasts.length).toBe(toastsBefore + 1);
            hits.liveDone += 1;
          } else if ((!mounted || curInstanceId !== req.instanceId) && sameScope && notCancelled) {
            expect(doneCount).toBe(doneBefore + 1);
            expect(harness.toasts.length).toBe(toastsBefore);
            hits.sameScopeUnmountDone += 1;
          } else {
            expect(doneCount).toBe(doneBefore);
            expect(harness.toasts.length).toBe(toastsBefore);
            if (!sameScope) {
              hits.crossScopeDropped += 1;
              if (!mounted && harness.currentOwner !== req.ownerAtStart) hits.unmountOwnerSwitchBlocked += 1;
            } else if (!notCancelled) {
              hits.cancelledDropped += 1;
            }
          }
        } else if (outcome === "error") {
          expect(doneCount).toBe(doneBefore);
          if (isLive && !req.quiet) expect(harness.toasts.length).toBe(toastsBefore + 1);
          else expect(harness.toasts.length).toBe(toastsBefore);
        } else {
          expect(doneCount).toBe(doneBefore);
          expect(harness.toasts.length).toBe(toastsBefore);
        }
      };

      renderCur();
      await flush();

      for (let step = 0; step < 34; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (roll < 20) {
            const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
            await act(async () => setOwner(nextOwner));
            hits.ownerSwitch += 1;
            await flush();
          } else if (pending.length > 0 && rng.bool(0.75)) {
            const idx = rng.int(pending.length);
            const [req] = pending.splice(idx, 1);
            await settleReq(req!, rng.bool(0.7) ? "done" : "error");
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            nextInstanceId += 1;
            curInstanceId = nextInstanceId;
            instScopeEpoch.set(curInstanceId, 0);
            instCancelEpoch.set(curInstanceId, 0);
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 14) {
          activeIdx = activeIdx === 0 ? 1 : 0;
          instScopeEpoch.set(curInstanceId, (instScopeEpoch.get(curInstanceId) ?? 0) + 1);
          hits.channelSwitch += 1;
          renderCur();
          await flush();
        } else if (roll < 22) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          instScopeEpoch.set(curInstanceId, (instScopeEpoch.get(curInstanceId) ?? 0) + 1);
          hits.ownerSwitch += 1;
          await act(async () => setOwner(nextOwner));
          await flush();
        } else if (roll < 34) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
        } else if (roll < 44) {
          const cancelBtn = buttonsByText(t("common.cancel"))[0];
          if (cancelBtn && !cancelBtn.disabled) {
            instCancelEpoch.set(curInstanceId, (instCancelEpoch.get(curInstanceId) ?? 0) + 1);
            act(() => cancelBtn.click());
            await flush();
          }
        } else if (roll < 70) {
          const startBtn = host.querySelector<HTMLButtonElement>("button");
          if (startBtn && !startBtn.disabled && startBtn.textContent?.trim() !== t("common.cancel")) {
            const before = pending.length;
            act(() => {
              startBtn.click();
              startBtn.click();
            });
            expect(pending.length - before).toBeLessThanOrEqual(1);
            if (pending.length - before === 1) hits.dupBlocked += 1;
            await flush();
          }
        } else if (pending.length > 0) {
          const idx = rng.int(pending.length);
          const [req] = pending.splice(idx, 1);
          const outcome = rng.bool(0.55) ? "done" : rng.bool(0.5) ? "step" : "error";
          await settleReq(req!, outcome);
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

    expect(hits.dupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.liveDone).toBeGreaterThanOrEqual(4);
    expect(hits.sameScopeUnmountDone).toBeGreaterThanOrEqual(2);
    expect(hits.crossScopeDropped).toBeGreaterThanOrEqual(3);
    expect(hits.unmountOwnerSwitchBlocked).toBeGreaterThanOrEqual(1);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.channelSwitch).toBeGreaterThanOrEqual(3);
  });
});
