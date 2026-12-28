// @vitest-environment jsdom
// Regression for persisted inbox.scope isolation when credentials change before the lazy inbox-scopes module loads.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InboxScope } from "./inbox-scopes";

const reviewer: InboxScope = {
  id: "ext.id/agents/agent:reviewer",
  name: "Reviewer",
  provider: "Agents",
  provider_id: "ext.id/agents",
  session: { machine_id: "m1", session_id: "s1" },
};
const release: InboxScope = {
  id: "ext.id/agents/agent:release",
  name: "Release bot",
  provider: "Agents",
  provider_id: "ext.id/agents",
};

const flush = async () => {
  for (let i = 0; i < 20; i++) await Promise.resolve();
};

const json = (v: unknown, status = 200) =>
  new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

let requests: { url: string; auth: string | null }[] = [];

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  requests = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const auth = new Headers(init?.headers).get("Authorization");
      requests.push({ url, auth });
      if (url.includes("/inbox/scopes")) return Promise.resolve(json({ scopes: [reviewer, release] }));
      if (url.includes("/inbox?")) {
        const q = new URLSearchParams(url.slice(url.indexOf("?") + 1));
        const id = q.get("scope") ?? "";
        const name = id === reviewer.id ? reviewer.name : release.name;
        return Promise.resolve(json({ items: [{ id: "item-1" }], scope: { id, name, channels: [] } }));
      }
      return Promise.resolve(json({}));
    }),
  );
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  localStorage.clear();
  sessionStorage.clear();
});

async function persistPickAsAccountA(scope: InboxScope = reviewer, manager = "") {
  vi.resetModules();
  const api = await import("./api");
  const scopes = await import("./inbox-scopes");
  api.setToken("synthetic-token-a");
  scopes.activateInboxScopes(manager);
  scopes.chooseScope(scope);
  await flush();
  expect(scopes.getInboxScopes().pick?.id).toBe(scope.id);
  expect(localStorage.getItem(scopes.SCOPE_KEY)).not.toBeNull();
  requests = [];
}

describe("inbox-scopes persisted pick isolation before lazy chunk import", () => {
  it("does not restore Account A's persisted pick when Account B signs in before inbox-scopes is imported", async () => {
    await persistPickAsAccountA();

    // Fresh module graph (e.g. Inbox chunk not loaded yet): 401 sign-out then Account B login.
    vi.resetModules();
    const api = await import("./api");
    api.setToken("");
    api.setToken("synthetic-token-b");

    // Account B opens Inbox for the first time; inbox-scopes loads lazily now.
    const scopes = await import("./inbox-scopes");
    scopes.activateInboxScopes("");
    await flush();

    expect(scopes.getInboxScopes().pick).toBeNull();
    expect(localStorage.getItem(scopes.SCOPE_KEY)).toBeNull();
    expect(requests.some((r) => r.url.includes("scope="))).toBe(false);
  });

  it("does not restore a persisted pick after sign-out and re-login with the same token before inbox-scopes loads", async () => {
    await persistPickAsAccountA();

    vi.resetModules();
    const api = await import("./api");
    api.setToken("");
    api.setToken("synthetic-token-a");

    const scopes = await import("./inbox-scopes");
    scopes.activateInboxScopes("");
    await flush();

    expect(scopes.getInboxScopes().pick).toBeNull();
    expect(localStorage.getItem(scopes.SCOPE_KEY)).toBeNull();
    expect(requests.some((r) => r.url.includes("scope="))).toBe(false);
  });

  it("does not restore a persisted pick after setPairedToken re-pairs the same token before inbox-scopes loads", async () => {
    await persistPickAsAccountA();

    vi.resetModules();
    const api = await import("./api");
    api.setPairedToken("synthetic-token-a");

    const scopes = await import("./inbox-scopes");
    scopes.activateInboxScopes("");
    await flush();

    expect(scopes.getInboxScopes().pick).toBeNull();
    expect(localStorage.getItem(scopes.SCOPE_KEY)).toBeNull();
  });

  it("does not restore a persisted pick after another tab replaces persona.token directly in localStorage", async () => {
    await persistPickAsAccountA();

    vi.resetModules();
    localStorage.setItem("persona.token", "synthetic-token-other-tab");

    const scopes = await import("./inbox-scopes");
    scopes.activateInboxScopes("");
    await flush();

    expect(scopes.getInboxScopes().pick).toBeNull();
    expect(localStorage.getItem(scopes.SCOPE_KEY)).toBeNull();
  });

  it("does not restore Account A's persisted pick after sign-out to unauthenticated state before inbox-scopes loads", async () => {
    await persistPickAsAccountA();

    vi.resetModules();
    const api = await import("./api");
    api.setToken("");

    const scopes = await import("./inbox-scopes");
    scopes.activateInboxScopes("");
    await flush();

    expect(scopes.getInboxScopes().pick).toBeNull();
    expect(localStorage.getItem(scopes.SCOPE_KEY)).toBeNull();
  });

  it("does not restore Account A's pick when switching to a temporary view link token before inbox-scopes loads", async () => {
    await persistPickAsAccountA();

    vi.resetModules();
    const api = await import("./api");
    api.setToken("");
    api.setTemporaryViewToken("jv_synthetic-view-link");

    const scopes = await import("./inbox-scopes");
    scopes.activateInboxScopes("");
    await flush();

    expect(scopes.getInboxScopes().pick).toBeNull();
    expect(localStorage.getItem(scopes.SCOPE_KEY)).toBeNull();
  });

  it("still restores the same account's persisted pick across a reload without credential change", async () => {
    await persistPickAsAccountA();

    // Simulate reload with the exact same persisted credentials (no sign-out or token replacement).
    vi.resetModules();
    const scopes = await import("./inbox-scopes");
    scopes.activateInboxScopes("");
    await flush();

    expect(scopes.getInboxScopes().pick).toEqual(reviewer);
    expect(requests.some((r) => r.url.includes(encodeURIComponent(reviewer.id)))).toBe(true);
  });

  it("never leaks persisted picks across seeded credential transitions and lazy module reloads", async () => {
    const mulberry32 = (seed: number) => {
      let state = seed >>> 0;
      return () => {
        state = (state + 0x6d2b79f5) >>> 0;
        let value = state;
        value = Math.imul(value ^ (value >>> 15), value | 1);
        value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
        return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
      };
    };

    const hits = {
      sameAccountReloadRestored: 0,
      crossAccountBeforeImportBlocked: 0,
      reSignInSameTokenBlocked: 0,
      pairedRenewBlocked: 0,
      crossTabStorageSwapBlocked: 0,
    };

    for (let seed = 1; seed <= 12; seed++) {
      localStorage.clear();
      sessionStorage.clear();
      const rng = mulberry32(seed * 7919);
      let activeToken = `synthetic-acct-${seed}-0`;
      let activePick: InboxScope | null = null;
      let acctSeq = 0;

      vi.resetModules();
      let api = await import("./api");
      api.setToken(activeToken);

      for (let step = 0; step < 8; step++) {
        const roll = rng();
        if (roll < 0.35) {
          // Load lazy inbox-scopes and pick a scope for the current account
          const scopes = await import("./inbox-scopes");
          scopes.activateInboxScopes("");
          const nextPick = rng() < 0.5 ? reviewer : release;
          scopes.chooseScope(nextPick);
          await flush();
          activePick = nextPick;
          expect(scopes.getInboxScopes().pick?.id).toBe(activePick.id);
        } else if (roll < 0.52) {
          // Reload without changing credentials: activePick MUST survive
          vi.resetModules();
          api = await import("./api");
          const scopes = await import("./inbox-scopes");
          scopes.activateInboxScopes("");
          await flush();
          expect(scopes.getInboxScopes().pick?.id ?? null).toBe(activePick?.id ?? null);
          if (activePick) hits.sameAccountReloadRestored++;
        } else {
          // Reset modules BEFORE changing credentials so inbox-scopes is unloaded during the transition
          const hadPick = activePick !== null;
          vi.resetModules();
          api = await import("./api");
          const transition = Math.floor(rng() * 4);
          if (transition === 0) {
            activeToken = `synthetic-acct-${seed}-${++acctSeq}`;
            api.setToken("");
            api.setToken(activeToken);
            if (hadPick) hits.crossAccountBeforeImportBlocked++;
          } else if (transition === 1) {
            api.setToken("");
            api.setToken(activeToken);
            if (hadPick) hits.reSignInSameTokenBlocked++;
          } else if (transition === 2) {
            api.setPairedToken(activeToken);
            if (hadPick) hits.pairedRenewBlocked++;
          } else {
            activeToken = `synthetic-acct-${seed}-${++acctSeq}`;
            localStorage.setItem("persona.token", activeToken);
            if (hadPick) hits.crossTabStorageSwapBlocked++;
          }
          activePick = null;
          requests = [];
          const scopes = await import("./inbox-scopes");
          scopes.activateInboxScopes("");
          await flush();
          expect(scopes.getInboxScopes().pick).toBeNull();
          expect(requests.some((r) => r.url.includes("scope="))).toBe(false);
        }
      }
    }

    expect(hits.sameAccountReloadRestored).toBeGreaterThanOrEqual(4);
    expect(hits.crossAccountBeforeImportBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.reSignInSameTokenBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.pairedRenewBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.crossTabStorageSwapBlocked).toBeGreaterThanOrEqual(2);
  });
});
