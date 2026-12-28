// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../../i18n";
import type { BotCredentials, FeishuBotStatus, TokenSourceView } from "../../../lib/feishu-bot";
import { bindScopedAssistant, ownedAssistant } from "../../../lib/scoped-assistant-api";
import { createPrng } from "../../../test/mbt-engine";

interface DeferredCall {
  kind: "test" | "switch" | "clear";
  clientKey: string;
  ownerAtStart: string;
  instanceId: number;
  scopeEpochAtStart: number;
  resolve: (status: FeishuBotStatus) => void;
  reject: (err: unknown) => void;
}

const harness = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  calls: [] as DeferredCall[],
  tagInstanceId: 1,
  tagScopeEpoch: 0,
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

vi.mock("../../../lib/feishu-bot", async (orig) => ({
  ...(await orig<typeof import("../../../lib/feishu-bot")>()),
  testTokenSource: (client: { key: string }) =>
    new Promise<FeishuBotStatus>((resolve, reject) => {
      harness.calls.push({
        kind: "test",
        clientKey: client.key,
        ownerAtStart: harness.currentOwner,
        instanceId: harness.tagInstanceId,
        scopeEpochAtStart: harness.tagScopeEpoch,
        resolve,
        reject,
      });
    }),
  switchTokenSource: (_body: unknown, client: { key: string }) =>
    new Promise<FeishuBotStatus>((resolve, reject) => {
      harness.calls.push({
        kind: "switch",
        clientKey: client.key,
        ownerAtStart: harness.currentOwner,
        instanceId: harness.tagInstanceId,
        scopeEpochAtStart: harness.tagScopeEpoch,
        resolve,
        reject,
      });
    }),
  updateBot: (_body: unknown, client: { key: string }) =>
    new Promise<FeishuBotStatus>((resolve, reject) => {
      harness.calls.push({
        kind: "clear",
        clientKey: client.key,
        ownerAtStart: harness.currentOwner,
        instanceId: harness.tagInstanceId,
        scopeEpochAtStart: harness.tagScopeEpoch,
        resolve,
        reject,
      });
    }),
}));

const { TokenProviderRows, UseAnotherApp } = await import("./FeishuBotTokenSource");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeClient = (manager: string) =>
  bindScopedAssistant(ownedAssistant(manager), { kind: "extension", id: "feishu-bot" });

const makeView = (provider = "prov-a"): TokenSourceView => ({
  source: "extension",
  provider,
  providerName: `Provider ${provider}`,
  providers: [
    { id: "prov-a", name: "Provider A", extension: "ext-a" },
    { id: "prov-b", name: "Provider B", extension: "ext-b" },
  ],
  status: null,
  configSecretIgnored: false,
  configTokenSourceInvalid: false,
});

const form: BotCredentials = { appID: "cli_123", appSecret: "", domain: "feishu" };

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

const passThroughRun = async (
  _what: string,
  call: () => Promise<FeishuBotStatus>,
): Promise<boolean> => {
  try {
    await call();
    return true;
  } catch {
    return false;
  }
};

beforeEach(async () => {
  await initI18n("en");
  harness.currentOwner = "owner-a";
  harness.ownerListeners.clear();
  harness.calls.length = 0;
  harness.tagInstanceId = 1;
  harness.tagScopeEpoch = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("FeishuBotTokenSource concurrency and scope fencing", () => {
  it("blocks duplicate synchronous TokenProviderRows tests and recovers cleanly when run() rejects", async () => {
    const client = makeClient("mgr-a");
    const reloadAll = vi.fn(async () => {});
    const rejectingRun = vi.fn(() => Promise.reject(new Error("transport crash")));

    act(() =>
      root.render(
        <TokenProviderRows
          view={makeView("prov-a")}
          form={form}
          client={client}
          savedAppID="cli_123"
          paired={false}
          larkcli={false}
          run={passThroughRun}
          reloadAll={reloadAll}
        />,
      ),
    );
    await flush();

    // Rapid double-click on Test again must fire only one testTokenSource call.
    const testBtn = buttonsByText(t("settings-feishubot.token_test_again"))[0]!;
    act(() => {
      testBtn.click();
      testBtn.click();
    });
    expect(harness.calls).toHaveLength(1);
    harness.calls.shift()!.resolve({} as FeishuBotStatus);
    await flush();

    // Unexpected rejection from run() must NOT leave testing stuck true.
    act(() =>
      root.render(
        <TokenProviderRows
          view={makeView("prov-a")}
          form={form}
          client={client}
          savedAppID="cli_123"
          paired={false}
          larkcli={false}
          run={rejectingRun}
          reloadAll={reloadAll}
        />,
      ),
    );
    await flush();
    const btn2 = buttonsByText(t("settings-feishubot.token_test_again"))[0]!;
    act(() => btn2.click());
    await flush();
    expect(btn2.disabled).toBe(false);
  });

  it("fences TokenProviderRows failure banner and reloadAll across client/owner switches while keeping same-scope unmount reconciliation", async () => {
    const clientA = makeClient("mgr-a");
    const clientB = makeClient("mgr-b");
    const reloadAll = vi.fn(async () => {});

    act(() =>
      root.render(
        <TokenProviderRows
          view={makeView("prov-a")}
          form={form}
          client={clientA}
          savedAppID="cli_123"
          paired={false}
          larkcli={false}
          run={passThroughRun}
          reloadAll={reloadAll}
        />,
      ),
    );
    await flush();

    act(() => buttonsByText(t("settings-feishubot.token_test_again"))[0]!.click());
    expect(harness.calls).toHaveLength(1);
    const callA = harness.calls.shift()!;

    // Switch to clientB while callA is in flight -> callA failure must NOT show in clientB or call reloadAll.
    act(() =>
      root.render(
        <TokenProviderRows
          view={makeView("prov-b")}
          form={form}
          client={clientB}
          savedAppID="cli_456"
          paired={false}
          larkcli={false}
          run={passThroughRun}
          reloadAll={reloadAll}
        />,
      ),
    );
    await flush();

    callA.reject(new Error("stale A token failure"));
    await flush();
    expect(reloadAll).not.toHaveBeenCalled();
    expect(host.textContent).not.toContain("stale A token failure");

    // Start test on clientB, locally unmount (same owner), then fail: reloadAll reconciles server status without setState.
    act(() => buttonsByText(t("settings-feishubot.token_test_again"))[0]!.click());
    expect(harness.calls).toHaveLength(1);
    const callB = harness.calls.shift()!;
    act(() => root.unmount());

    callB.reject(new Error("server recorded failure"));
    await flush();
    expect(reloadAll).toHaveBeenCalledTimes(1);
  });

  it("serializes UseAnotherApp clear, recovers from run() rejection, and closes confirmation dialog on scope switch", async () => {
    const clientA = makeClient("mgr-a");
    const clientB = makeClient("mgr-b");

    act(() =>
      root.render(<UseAnotherApp appID="cli_a" owner="Alice" client={clientA} run={passThroughRun} />),
    );
    await flush();

    // Open confirm dialog, switch client -> dialog must close immediately so user cannot clear wrong assistant's app.
    act(() => buttonsByText(t("settings-feishubot.token_use_another_app"))[0]!.click());
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).not.toBeNull();

    act(() =>
      root.render(<UseAnotherApp appID="cli_b" owner="Bob" client={clientB} run={passThroughRun} />),
    );
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    // Open confirm dialog on clientB and double-click Confirm -> only 1 updateBot call.
    act(() => buttonsByText(t("settings-feishubot.token_use_another_app"))[0]!.click());
    await flush();
    const confirmBtn = buttonsByText(t("settings-feishubot.token_clear_confirm"))[0]!;
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(harness.calls).toHaveLength(1);
    harness.calls.shift()!.resolve({} as FeishuBotStatus);
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();

    // Unexpected rejection from run() must NOT deadlock busy / lock the dialog open.
    const rejectingRun = vi.fn(() => Promise.reject(new Error("boom")));
    act(() =>
      root.render(<UseAnotherApp appID="cli_b" owner="Bob" client={clientB} run={rejectingRun} />),
    );
    await flush();
    act(() => buttonsByText(t("settings-feishubot.token_use_another_app"))[0]!.click());
    await flush();
    const confirmBtn2 = buttonsByText(t("settings-feishubot.token_clear_confirm"))[0]!;
    act(() => confirmBtn2.click());
    await flush();
    expect(confirmBtn2.disabled).toBe(false);
    act(() => buttonsByText(t("common.cancel"))[0]!.click());
    await flush();
    expect(document.body.querySelector('[role="dialog"]')).toBeNull();
  });

  it("satisfies concurrency, failure-reconciliation, and scope invariants across bounded interleavings (16 seeds)", async () => {
    const scopes = [
      { client: makeClient("mgr-a"), view: makeView("prov-a") },
      { client: makeClient("mgr-b"), view: makeView("prov-b") },
    ];
    const hits = {
      dupTestBlocked: 0,
      liveFailureReloaded: 0,
      sameScopeUnmountReloaded: 0,
      crossScopeReloadBlocked: 0,
      unmountOwnerSwitchBlocked: 0,
      clientSwitch: 0,
      ownerSwitch: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 4999);
      harness.currentOwner = "owner-a";
      harness.calls.length = 0;

      let activeIdx = 0;
      let mounted = true;
      let nextInstanceId = 1;
      harness.tagInstanceId = 1;
      harness.tagScopeEpoch = 0;
      const instScopeEpoch = new Map<number, number>([[1, 0]]);
      let reloadCount = 0;

      const renderCur = () => {
        const sc = scopes[activeIdx]!;
        act(() =>
          root.render(
            <TokenProviderRows
              view={sc.view}
              form={form}
              client={sc.client}
              savedAppID="cli_123"
              paired={false}
              larkcli={false}
              run={passThroughRun}
              reloadAll={async () => {
                reloadCount += 1;
              }}
            />,
          ),
        );
      };

      const settleCall = async (call: DeferredCall, fail: boolean) => {
        const reloadsBefore = reloadCount;
        const sameScope =
          (instScopeEpoch.get(call.instanceId) ?? -1) === call.scopeEpochAtStart &&
          harness.currentOwner === call.ownerAtStart;
        const isLive = mounted && harness.tagInstanceId === call.instanceId && sameScope;

        if (fail) call.reject(new Error(`err-${call.clientKey}`));
        else call.resolve({} as FeishuBotStatus);
        await flush();

        if (!fail) {
          expect(reloadCount).toBe(reloadsBefore);
          return;
        }
        if (isLive) {
          expect(reloadCount).toBe(reloadsBefore + 1);
          hits.liveFailureReloaded += 1;
        } else if (sameScope) {
          expect(reloadCount).toBe(reloadsBefore + 1);
          hits.sameScopeUnmountReloaded += 1;
        } else {
          expect(reloadCount).toBe(reloadsBefore);
          hits.crossScopeReloadBlocked += 1;
          if (!mounted && harness.currentOwner !== call.ownerAtStart) {
            hits.unmountOwnerSwitchBlocked += 1;
          }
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
          } else if (harness.calls.length > 0 && rng.bool(0.75)) {
            const [call] = harness.calls.splice(rng.int(harness.calls.length), 1);
            await settleCall(call!, rng.bool(0.75));
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            nextInstanceId += 1;
            harness.tagInstanceId = nextInstanceId;
            harness.tagScopeEpoch = 0;
            instScopeEpoch.set(nextInstanceId, 0);
            renderCur();
            await flush();
          }
          continue;
        }

        if (roll < 15) {
          activeIdx = activeIdx === 0 ? 1 : 0;
          harness.tagScopeEpoch += 1;
          instScopeEpoch.set(harness.tagInstanceId, harness.tagScopeEpoch);
          hits.clientSwitch += 1;
          renderCur();
          await flush();
        } else if (roll < 24) {
          const nextOwner = harness.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          harness.tagScopeEpoch += 1;
          instScopeEpoch.set(harness.tagInstanceId, harness.tagScopeEpoch);
          hits.ownerSwitch += 1;
          await act(async () => setOwner(nextOwner));
          await flush();
        } else if (roll < 36) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
        } else if (roll < 68) {
          const btn = buttonsByText(t("settings-feishubot.token_test_again"))[0];
          if (btn && !btn.disabled) {
            const before = harness.calls.length;
            act(() => {
              btn.click();
              btn.click();
            });
            expect(harness.calls.length - before).toBeLessThanOrEqual(1);
            if (harness.calls.length - before === 1) hits.dupTestBlocked += 1;
            await flush();
          }
        } else if (harness.calls.length > 0) {
          const [call] = harness.calls.splice(rng.int(harness.calls.length), 1);
          await settleCall(call!, rng.bool(0.65));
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

    expect(hits.dupTestBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.liveFailureReloaded).toBeGreaterThanOrEqual(4);
    expect(hits.sameScopeUnmountReloaded).toBeGreaterThanOrEqual(2);
    expect(hits.crossScopeReloadBlocked).toBeGreaterThanOrEqual(3);
    expect(hits.unmountOwnerSwitchBlocked).toBeGreaterThanOrEqual(1);
    expect(hits.clientSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
  });
});
