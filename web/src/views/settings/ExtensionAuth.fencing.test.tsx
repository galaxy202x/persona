// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { ExtensionAuth, LoopbackAuthPoll, LoopbackAuthStart } from "../../lib/extension-auth";
import { bindScopedAssistant, ownedAssistant } from "../../lib/scoped-assistant-api";
import { createPrng } from "../../test/mbt-engine";

interface DeferredLogout {
  id: string;
  clientKey: string;
  ownerAtStart: string;
  instanceId: number;
  scopeEpochAtStart: number;
  resolve: (auth: ExtensionAuth) => void;
  reject: (reason?: unknown) => void;
}

const state = vi.hoisted(() => ({
  currentOwner: "owner-a",
  ownerListeners: new Set<() => void>(),
  authListeners: new Set<(id: string, auth: ExtensionAuth, manager: string) => void>(),
  logouts: [] as DeferredLogout[],
  canceledTokens: [] as { id: string; token: string }[],
  loopbackStarts: [] as { id: string; resolve: (v: LoopbackAuthStart) => void }[],
  loopbackPolls: [] as { id: string; token: string; resolve: (v: LoopbackAuthPoll) => void }[],
  toasts: [] as { text: string; tone?: string }[],
  tagInstanceId: 1,
  tagInstanceScopeEpoch: 0,
}));

const setOwner = (next: string) => {
  state.currentOwner = next;
  state.ownerListeners.forEach((fn) => fn());
};

const emitAuthPush = (id: string, auth: ExtensionAuth, manager: string) => {
  state.authListeners.forEach((fn) => fn(id, auth, manager));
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

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => state.currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    state.ownerListeners.add(listener);
    return () => state.ownerListeners.delete(listener);
  },
}));

vi.mock("../../lib/extension-auth", async (orig) => ({
  ...(await orig<typeof import("../../lib/extension-auth")>()),
  authLogout: (id: string, client?: { key: string }) =>
    new Promise<ExtensionAuth>((resolve, reject) => {
      state.logouts.push({
        id,
        clientKey: client?.key ?? "",
        ownerAtStart: state.currentOwner,
        instanceId: state.tagInstanceId,
        scopeEpochAtStart: state.tagInstanceScopeEpoch,
        resolve,
        reject,
      });
    }),
  authStep: vi.fn(() => new Promise(() => {})),
  isLoopbackOrigin: () => true,
  startLoopbackAuth: (id: string) =>
    new Promise<LoopbackAuthStart>((resolve) => {
      state.loopbackStarts.push({ id, resolve });
    }),
  pollLoopbackAuth: (id: string, token: string) =>
    new Promise<LoopbackAuthPoll>((resolve) => {
      state.loopbackPolls.push({ id, token, resolve });
    }),
  cancelLoopbackAuth: (id: string, token: string) => {
    state.canceledTokens.push({ id, token });
    return Promise.resolve();
  },
  onAuthChange: (listener: (id: string, auth: ExtensionAuth, manager: string) => void) => {
    state.authListeners.add(listener);
    return () => state.authListeners.delete(listener);
  },
}));

vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => state.toasts.push({ text, tone }),
}));

const { AuthGroup, SignInDialog } = await import("./ExtensionAuth");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const signedInAuth = (title = "GitHub"): ExtensionAuth => ({
  title,
  state: "signed_in",
  account: "alice",
});

const signedOutAuth = (title = "GitHub"): ExtensionAuth => ({
  title,
  state: "signed_out",
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const signOutBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent?.trim() === t("settings-extensionauth.sign_out"),
  );
const signInBtn = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) =>
      b.textContent?.trim() === t("lib-extension-auth.sign_in_again") ||
      b.textContent?.trim() === t("lib-extension-auth.sign_in"),
  );

beforeEach(async () => {
  await initI18n("en");
  state.currentOwner = "owner-a";
  state.ownerListeners.clear();
  state.authListeners.clear();
  state.logouts.length = 0;
  state.canceledTokens.length = 0;
  state.loopbackStarts.length = 0;
  state.loopbackPolls.length = 0;
  state.toasts.length = 0;
  state.tagInstanceId = 1;
  state.tagInstanceScopeEpoch = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("ExtensionAuth concurrency and scope fencing", () => {
  it("blocks synchronous duplicate authLogout requests on rapid Sign out clicks", async () => {
    const client = bindScopedAssistant(ownedAssistant("work"), { kind: "extension", id: "ext-a" });
    const onChange = vi.fn();
    act(() => {
      root.render(<AuthGroup id="ext-a" client={client} auth={signedInAuth("Ext A")} enabled onChange={onChange} />);
    });

    const btn = signOutBtn()!;
    act(() => {
      btn.click();
      btn.click();
    });
    expect(state.logouts).toHaveLength(1);
  });

  it("delivers same-scope onChange reconciliation after local unmount without emitting post-unmount toasts", async () => {
    const client = bindScopedAssistant(ownedAssistant("work"), { kind: "extension", id: "ext-a" });
    const onChange = vi.fn();

    act(() => {
      root.render(<AuthGroup id="ext-a" client={client} auth={signedInAuth("Ext A")} enabled onChange={onChange} />);
    });

    act(() => signOutBtn()!.click());
    const pending = state.logouts.shift()!;

    // Local unmount in the SAME (id, client, owner) scope while signOut is in flight.
    act(() => root.unmount());
    const nextAuth = signedOutAuth("Ext A");
    pending.resolve(nextAuth);
    await flush();

    // Parent reconciliation callback MUST still fire for the persisted same-scope sign-out,
    // while stale local UI toasts MUST be suppressed after unmount.
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith(nextAuth);
    expect(state.toasts).toHaveLength(0);
  });

  it("suppresses cross-extension, cross-assistant, and cross-account onChange/toasts and closes SignInDialog on scope switch", async () => {
    const clientA = bindScopedAssistant(ownedAssistant("work"), { kind: "extension", id: "ext-a" });
    const clientB = bindScopedAssistant(ownedAssistant("personal"), { kind: "extension", id: "ext-b" });
    const onChangeA = vi.fn();
    const onChangeB = vi.fn();

    act(() => {
      root.render(<AuthGroup id="ext-a" client={clientA} auth={signedInAuth("Ext A")} enabled onChange={onChangeA} />);
    });

    // Open sign-in dialog on ext-a, then switch to ext-b -> dialog MUST close on scope switch.
    act(() => signInBtn()!.click());
    await flush();
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();

    act(() => {
      root.render(<AuthGroup id="ext-b" client={clientB} auth={signedInAuth("Ext B")} enabled onChange={onChangeB} />);
    });
    await flush();
    expect(document.querySelector('[role="dialog"]')).toBeNull();

    // Start signOut on ext-b, switch back to ext-a -> ext-b's settlement MUST NOT call onChange or toast.
    act(() => signOutBtn()!.click());
    const logoutB = state.logouts.shift()!;

    act(() => {
      root.render(<AuthGroup id="ext-a" client={clientA} auth={signedInAuth("Ext A")} enabled onChange={onChangeA} />);
    });
    expect(signOutBtn()!.disabled).toBe(false);

    logoutB.resolve(signedOutAuth("Ext B"));
    await flush();
    expect(onChangeA).not.toHaveBeenCalled();
    expect(onChangeB).not.toHaveBeenCalled();
    expect(state.toasts).toHaveLength(0);

    // Start signOut on ext-a, switch credentialOwner -> settlement MUST NOT call onChange or toast.
    act(() => signOutBtn()!.click());
    const logoutA = state.logouts.shift()!;
    await act(async () => setOwner("owner-b"));
    await flush();

    logoutA.resolve(signedOutAuth("Ext A"));
    await flush();
    expect(onChangeA).not.toHaveBeenCalled();
    expect(state.toasts).toHaveLength(0);
  });

  it("ignores cross-manager extension_auth pushes during loopback OAuth and revokes loopback token on owner switch", async () => {
    const clientWork = bindScopedAssistant(ownedAssistant("work"), { kind: "extension", id: "ext-a" });
    const onDone = vi.fn();
    const onClose = vi.fn();

    act(() => {
      root.render(
        <SignInDialog
          id="ext-a"
          client={clientWork}
          title="Ext A"
          flows={["loopback_oauth", "steps"]}
          onClose={onClose}
          onDone={onDone}
        />,
      );
    });
    await flush();
    expect(state.loopbackStarts).toHaveLength(1);

    state.loopbackStarts.shift()!.resolve({
      session_token: "tok-work-1",
      callback_url: "http://127.0.0.1:3000/cb/tok-work-1",
      prompt: {
        step: "oauth",
        kind: "loopback_oauth",
        url: "https://accounts.example.com/auth?state=s1",
        state: "s1",
      },
    });
    await flush();

    // Push from a DIFFERENT assistant manager ("personal") for the same extension id MUST be ignored.
    act(() => {
      emitAuthPush("ext-a", { title: "Ext A", state: "signed_in", account: "wrong-assistant@example.com" }, "personal");
    });
    await flush();
    expect(onDone).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();

    // Switching credentialOwner MUST retire the active SignInFlow and revoke its loopback token.
    await act(async () => setOwner("owner-b"));
    await flush();
    expect(state.canceledTokens).toEqual([{ id: "ext-a", token: "tok-work-1" }]);

    // New SignInFlow under owner-b starts fresh and completes ONLY when manager matches "work".
    expect(state.loopbackStarts).toHaveLength(1);
    state.loopbackStarts.shift()!.resolve({
      session_token: "tok-work-2",
      callback_url: "http://127.0.0.1:3000/cb/tok-work-2",
      prompt: {
        step: "oauth",
        kind: "loopback_oauth",
        url: "https://accounts.example.com/auth?state=s2",
        state: "s2",
      },
    });
    await flush();

    act(() => {
      emitAuthPush("ext-a", { title: "Ext A", state: "signed_in", account: "work-user@example.com" }, "work");
    });
    await flush();
    expect(onDone).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("holds logout lock, cross-scope drop, and same-scope unmount reconciliation across seeded interleavings (MBT)", async () => {
    const hits = {
      dupLogoutBlocked: 0,
      crossScopeDropped: 0,
      sameScopeUnmountReconciled: 0,
      unmountedOwnerSwitchBlocked: 0,
      abaSwitch: 0,
      ownerSwitch: 0,
      liveLogoutCommitted: 0,
    };

    const scopes = [
      { id: "ext-a", title: "Ext A", client: bindScopedAssistant(ownedAssistant("work"), { kind: "extension", id: "ext-a" }) },
      { id: "ext-b", title: "Ext B", client: bindScopedAssistant(ownedAssistant("personal"), { kind: "extension", id: "ext-b" }) },
      { id: "ext-c", title: "Ext C", client: bindScopedAssistant(ownedAssistant("ops"), { kind: "extension", id: "ext-c" }) },
    ];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 2971);
      state.logouts.length = 0;
      state.toasts.length = 0;
      state.currentOwner = "owner-a";
      let activeIdx = 0;
      let prevIdx = -1;
      let mounted = true;
      let nextInstanceId = 1;
      const instanceScopeEpoch = new Map<number, number>([[1, 0]]);
      state.tagInstanceId = 1;
      state.tagInstanceScopeEpoch = 0;
      const changeEvents: { deliveredTitle?: string }[] = [];

      const renderCur = () => {
        const sc = scopes[activeIdx]!;
        act(() => {
          root.render(
            <AuthGroup
              id={sc.id}
              client={sc.client}
              auth={signedInAuth(sc.title)}
              enabled
              onChange={(next) => {
                changeEvents.push({ deliveredTitle: next?.title });
              }}
            />,
          );
        });
      };

      const settleOp = async (op: DeferredLogout, fail: boolean) => {
        const changesBefore = changeEvents.length;
        const toastsBefore = state.toasts.length;
        const curInstScopeEpoch = instanceScopeEpoch.get(op.instanceId) ?? -1;
        const sameInstanceScope = curInstScopeEpoch === op.scopeEpochAtStart && state.currentOwner === op.ownerAtStart;
        const isLive = mounted && state.tagInstanceId === op.instanceId && sameInstanceScope;

        if (fail) op.reject(new Error(`err-${op.id}`));
        else op.resolve(signedOutAuth(op.id));
        await flush();

        if (isLive) {
          expect(state.toasts.length).toBe(toastsBefore + 1);
          if (!fail) {
            expect(changeEvents.length).toBe(changesBefore + 1);
            expect(changeEvents[changeEvents.length - 1]!.deliveredTitle).toBe(op.id);
            hits.liveLogoutCommitted += 1;
          } else {
            expect(changeEvents.length).toBe(changesBefore);
          }
        } else {
          // Never toast when unmounted or cross-scope.
          expect(state.toasts.length).toBe(toastsBefore);
          if (!fail && sameInstanceScope) {
            // Same-scope local unmount reconciliation MUST still notify parent.
            expect(changeEvents.length).toBe(changesBefore + 1);
            expect(changeEvents[changeEvents.length - 1]!.deliveredTitle).toBe(op.id);
            hits.sameScopeUnmountReconciled += 1;
          } else {
            expect(changeEvents.length).toBe(changesBefore);
            if (!sameInstanceScope) {
              hits.crossScopeDropped += 1;
              if (!mounted && state.currentOwner !== op.ownerAtStart) {
                hits.unmountedOwnerSwitchBlocked += 1;
              }
            }
          }
        }
      };

      renderCur();
      await flush();

      for (let step = 0; step < 34; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (roll < 20) {
            const nextOwner = state.currentOwner === "owner-a" ? "owner-b" : "owner-a";
            await act(async () => setOwner(nextOwner));
            hits.ownerSwitch += 1;
            await flush();
          } else if (state.logouts.length > 0 && rng.bool(0.75)) {
            const sameIdx = state.logouts.findIndex(
              (l) => (instanceScopeEpoch.get(l.instanceId) ?? -1) === l.scopeEpochAtStart && l.ownerAtStart === state.currentOwner,
            );
            const idx = sameIdx >= 0 && rng.bool(0.55) ? sameIdx : rng.int(state.logouts.length);
            const [op] = state.logouts.splice(idx, 1);
            await settleOp(op!, rng.bool(0.25));
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            nextInstanceId += 1;
            state.tagInstanceId = nextInstanceId;
            state.tagInstanceScopeEpoch = 0;
            instanceScopeEpoch.set(nextInstanceId, 0);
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
          state.tagInstanceScopeEpoch += 1;
          instanceScopeEpoch.set(state.tagInstanceId, state.tagInstanceScopeEpoch);
          renderCur();
          await flush();
        } else if (roll < 26) {
          const nextOwner = state.currentOwner === "owner-a" ? "owner-b" : "owner-a";
          state.tagInstanceScopeEpoch += 1;
          instanceScopeEpoch.set(state.tagInstanceId, state.tagInstanceScopeEpoch);
          await act(async () => setOwner(nextOwner));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 38) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
        } else if (roll < 68) {
          const btn = signOutBtn();
          if (btn && !btn.disabled) {
            const before = state.logouts.length;
            act(() => {
              btn.click();
              btn.click();
            });
            expect(state.logouts.length - before).toBeLessThanOrEqual(1);
            if (state.logouts.length - before === 1) hits.dupLogoutBlocked += 1;
            await flush();
          }
        } else if (state.logouts.length > 0) {
          const staleIdx = state.logouts.findIndex(
            (l) =>
              l.instanceId !== state.tagInstanceId ||
              (instanceScopeEpoch.get(l.instanceId) ?? -1) !== l.scopeEpochAtStart ||
              l.ownerAtStart !== state.currentOwner,
          );
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(state.logouts.length);
          const [op] = state.logouts.splice(idx, 1);
          await settleOp(op!, rng.bool(0.35));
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

    expect(hits.dupLogoutBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.crossScopeDropped).toBeGreaterThanOrEqual(3);
    expect(hits.sameScopeUnmountReconciled).toBeGreaterThanOrEqual(2);
    expect(hits.unmountedOwnerSwitchBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.liveLogoutCommitted).toBeGreaterThanOrEqual(4);
  });
});
