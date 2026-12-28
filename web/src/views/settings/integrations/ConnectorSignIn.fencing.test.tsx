// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../../i18n";
import type { ConnectorPrompt } from "../../../lib/connectors";
import { bindScopedAssistant, ownedAssistant } from "../../../lib/scoped-assistant-api";
import { createPrng } from "../../../test/mbt-engine";

interface DeferredLogin {
  id: string;
  step: string;
  values: Record<string, string>;
  clientKey: string;
  epoch: number;
  resolve: (prompt: ConnectorPrompt) => void;
  reject: (reason?: unknown) => void;
}

const state = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  logins: [] as DeferredLogin[],
  toasts: [] as { text: string; tone?: string }[],
  tagEpoch: 1,
}));

const setOwner = (next: string) => {
  state.currentOwner = next;
  state.ownerListeners.forEach((fn) => fn());
};

const logins = state.logins;
const toasts = state.toasts;

vi.mock("../../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../../lib/api")>()),
  credentialOwner: () => state.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    state.ownerListeners.add(listener);
    return () => state.ownerListeners.delete(listener);
  },
}));

vi.mock("../../../lib/connectors", async (orig) => ({
  ...(await orig<typeof import("../../../lib/connectors")>()),
  connectorLogin: (id: string, step: string, values: Record<string, string>, client: { key: string }) =>
    new Promise<ConnectorPrompt>((resolve, reject) => {
      state.logins.push({ id, step, values, clientKey: client.key, epoch: state.tagEpoch, resolve, reject });
    }),
}));

vi.mock("../../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../../ui/atoms")>()),
  toast: (text: string, tone?: string) => state.toasts.push({ text, tone }),
}));

const { SignInSteps } = await import("./ConnectorSignIn");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const fieldPrompt = (step: string, label = "Token"): ConnectorPrompt => ({
  step,
  fields: [{ name: "token", label }],
});

const buttonsWithText = (text: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === text);

const setInput = (input: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
};

beforeEach(async () => {
  await initI18n("en");
  state.currentOwner = "owner-a";
  state.ownerListeners.clear();
  logins.length = 0;
  toasts.length = 0;
  state.tagEpoch = 1;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("ConnectorSignIn SignInSteps concurrency and lifecycle fencing", () => {
  it("blocks synchronous duplicate start and step submissions", async () => {
    const client = bindScopedAssistant(ownedAssistant("work"), { kind: "connector", id: "github" });
    const reload = vi.fn(async () => {});
    act(() => root.render(<SignInSteps client={client} c={{ id: "github", name: "GitHub", status: "not_signed_in" }} reload={reload} />));

    const startBtn = host.querySelector<HTMLButtonElement>("button")!;
    act(() => {
      startBtn.click();
      startBtn.click();
    });
    expect(logins).toHaveLength(1);

    logins.shift()!.resolve(fieldPrompt("step-1"));
    await flush();

    const input = host.querySelector<HTMLInputElement>("input")!;
    act(() => setInput(input, "secret-123"));
    const nextBtn = buttonsWithText(t("settings-hubconnector.next"))[0]!;
    act(() => {
      nextBtn.click();
      nextBtn.click();
    });
    expect(logins).toHaveLength(1);
  });

  it("does not resurrect cancelled prompts when an in-flight poll or login request settles after Cancel", async () => {
    vi.useFakeTimers();
    try {
      const client = bindScopedAssistant(ownedAssistant("work"), { kind: "connector", id: "github" });
      const reload = vi.fn(async () => {});
      act(() => root.render(<SignInSteps client={client} c={{ id: "github", name: "GitHub", status: "not_signed_in" }} reload={reload} />));

      act(() => host.querySelector<HTMLButtonElement>("button")!.click());
      logins.shift()!.resolve({ step: "qr-step", kind: "qr", qr: { size: 2, rows: ["##", ".."] }, interval: 1 });
      await flush();
      expect(buttonsWithText(t("common.cancel"))).toHaveLength(1);

      // Advance timer to start a background poll while QR is displayed.
      await act(async () => {
        vi.advanceTimersByTime(1100);
      });
      expect(logins).toHaveLength(1);
      const inFlightPoll = logins.shift()!;

      // User clicks Cancel while the poll is still in flight.
      reload.mockClear();
      act(() => buttonsWithText(t("common.cancel"))[0]!.click());
      await flush();
      expect(host.textContent).toContain(t("settings-hubconnector.sign_in_to", { name: "GitHub" }));

      // The cancelled poll resolves with either another step or done -> MUST be dropped!
      inFlightPoll.resolve({ step: "qr-step", kind: "qr", qr: { size: 2, rows: ["##", ".."] }, interval: 1 });
      await flush();
      expect(host.textContent).toContain(t("settings-hubconnector.sign_in_to", { name: "GitHub" }));
      expect(buttonsWithText(t("common.cancel"))).toHaveLength(0);
      expect(toasts).toHaveLength(0);
      expect(reload).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it("resets prompt and drops late completions across connector, assistant, and credentialOwner switches", async () => {
    const clientA = bindScopedAssistant(ownedAssistant("work"), { kind: "connector", id: "github" });
    const clientB = bindScopedAssistant(ownedAssistant("personal"), { kind: "connector", id: "lark" });
    const reloadA = vi.fn(async () => {});
    const reloadB = vi.fn(async () => {});

    act(() => root.render(<SignInSteps client={clientA} c={{ id: "github", name: "GitHub", status: "not_signed_in" }} reload={reloadA} />));
    act(() => host.querySelector<HTMLButtonElement>("button")!.click());
    const loginA = logins.shift()!;

    // Switch to connector B / assistant B while loginA is in flight.
    act(() => root.render(<SignInSteps client={clientB} c={{ id: "lark", name: "Lark", status: "not_signed_in" }} reload={reloadB} />));
    expect(host.textContent).toContain("Lark");

    // loginA completes with done -> MUST NOT toast or call reloadA/reloadB or overwrite Lark's prompt.
    loginA.resolve({ done: true, account: "alice" });
    await flush();
    expect(toasts).toHaveLength(0);
    expect(reloadA).not.toHaveBeenCalled();
    expect(reloadB).not.toHaveBeenCalled();

    // Start login on B, show fields step, then switch credentialOwner -> prompt resets immediately and late submit is dropped.
    act(() => host.querySelector<HTMLButtonElement>("button")!.click());
    logins.shift()!.resolve(fieldPrompt("b-step", "App Secret"));
    await flush();
    expect(host.textContent).toContain("App Secret");

    act(() => setInput(host.querySelector<HTMLInputElement>("input")!, "val"));
    act(() => buttonsWithText(t("settings-hubconnector.next"))[0]!.click());
    const submitB = logins.shift()!;
    reloadB.mockClear();

    await act(async () => setOwner("owner-b"));
    await flush();
    expect(host.textContent).not.toContain("App Secret");

    submitB.resolve({ done: true, account: "bob" });
    await flush();
    expect(toasts).toHaveLength(0);
    expect(reloadB).not.toHaveBeenCalled();
  });

  it("maintains step/scope fencing invariants across seeded random interleavings (MBT)", async () => {
    const hits = {
      startDupBlocked: 0,
      submitDupBlocked: 0,
      cancelDroppedStale: 0,
      scopeSwitchDroppedStale: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
      liveDoneDelivered: 0,
    };

    const scopes = [
      { id: "github", name: "GitHub", client: bindScopedAssistant(ownedAssistant("work"), { kind: "connector", id: "github" }) },
      { id: "lark", name: "Lark", client: bindScopedAssistant(ownedAssistant("personal"), { kind: "connector", id: "lark" }) },
      { id: "slack", name: "Slack", client: bindScopedAssistant(ownedAssistant("ops"), { kind: "connector", id: "slack" }) },
    ];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 4327);
      logins.length = 0;
      toasts.length = 0;
      state.currentOwner = "owner-a";
      let mounted = true;
      let activeIdx = 0;
      let prevIdx = -1;
      state.tagEpoch = 1;
      const reloadEvents: { epoch: number; id: string }[] = [];

      const renderCur = () => {
        const snapEpoch = state.tagEpoch;
        const sc = scopes[activeIdx]!;
        act(() => root.render(
          <SignInSteps
            client={sc.client}
            c={{ id: sc.id, name: sc.name, status: "not_signed_in" }}
            reload={async () => {
              reloadEvents.push({ epoch: snapEpoch, id: sc.id });
            }}
          />,
        ));
      };

      renderCur();
      await flush();

      for (let step = 0; step < 30; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (logins.length > 0 && rng.bool(0.7)) {
            const [op] = logins.splice(rng.int(logins.length), 1);
            const toastsBefore = toasts.length;
            const reloadsBefore = reloadEvents.length;
            if (rng.bool(0.4)) op!.reject(new Error("unmounted-err"));
            else op!.resolve({ done: true, account: "u" });
            await flush();
            expect(toasts.length).toBe(toastsBefore);
            expect(reloadEvents.length).toBe(reloadsBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            activeIdx = rng.int(scopes.length);
            state.tagEpoch += 1;
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 18) {
          const others = [0, 1, 2].filter((i) => i !== activeIdx);
          const next = prevIdx >= 0 && prevIdx !== activeIdx && rng.bool(0.5) ? prevIdx : rng.pick(others);
          if (next === prevIdx) hits.abaSwitch += 1;
          prevIdx = activeIdx;
          activeIdx = next;
          state.tagEpoch += 1;
          renderCur();
          await flush();
        } else if (roll < 25) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          state.tagEpoch += 1;
        } else if (roll < 36 && buttonsWithText(t("common.cancel")).length > 0) {
          const cancelBtn = buttonsWithText(t("common.cancel"))[0]!;
          if (!cancelBtn.disabled) {
            state.tagEpoch += 1;
            act(() => cancelBtn.click());
            await flush();
            const stale = logins.findIndex((l) => l.epoch !== state.tagEpoch);
            if (stale >= 0) {
              const [op] = logins.splice(stale, 1);
              const toastsBefore = toasts.length;
              op!.resolve({ done: true, account: "late" });
              await flush();
              expect(toasts.length).toBe(toastsBefore);
              hits.cancelDroppedStale += 1;
            }
          }
        } else if (roll < 68) {
          const nextBtns = buttonsWithText(t("settings-hubconnector.next"));
          if (nextBtns.length > 0) {
            const input = host.querySelector<HTMLInputElement>("input");
            if (input && !input.disabled) {
              act(() => setInput(input, `val-${seed}-${step}`));
              const btn = buttonsWithText(t("settings-hubconnector.next"))[0];
              if (btn && !btn.disabled) {
                const before = logins.length;
                act(() => {
                  btn.click();
                  btn.click();
                });
                expect(logins.length - before).toBeLessThanOrEqual(1);
                if (logins.length - before === 1) hits.submitDupBlocked += 1;
                await flush();
              }
            }
          } else {
            const startBtn = host.querySelector<HTMLButtonElement>("button");
            if (startBtn && !startBtn.disabled) {
              const before = logins.length;
              act(() => {
                startBtn.click();
                startBtn.click();
              });
              expect(logins.length - before).toBeLessThanOrEqual(1);
              if (logins.length - before === 1) hits.startDupBlocked += 1;
              await flush();
            }
          }
        } else if (logins.length > 0) {
          const staleIdx = logins.findIndex((l) => l.epoch !== state.tagEpoch);
          const idx = staleIdx >= 0 && rng.bool(0.55) ? staleIdx : rng.int(logins.length);
          const [op] = logins.splice(idx, 1);
          const isStale = op!.epoch !== state.tagEpoch;
          const fail = rng.bool(0.3);
          const done = !fail && rng.bool(0.45);
          const toastsBefore = toasts.length;
          const reloadsBefore = reloadEvents.length;

          if (fail) op!.reject(new Error(`err-${op!.id}`));
          else if (done) op!.resolve({ done: true, account: `acct-${seed}-${step}` });
          else op!.resolve(fieldPrompt(`step-${seed}-${step}`, `Field-${seed}-${step}`));
          await flush();

          if (isStale) {
            expect(toasts.length).toBe(toastsBefore);
            expect(reloadEvents.length).toBe(reloadsBefore);
            hits.scopeSwitchDroppedStale += 1;
          } else if (done) {
            expect(toasts.length).toBe(toastsBefore + 1);
            expect(reloadEvents.length).toBe(reloadsBefore + 1);
            hits.liveDoneDelivered += 1;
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

    expect(hits.startDupBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.submitDupBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.scopeSwitchDroppedStale).toBeGreaterThanOrEqual(3);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    expect(hits.liveDoneDelivered).toBeGreaterThanOrEqual(4);
  });
});
