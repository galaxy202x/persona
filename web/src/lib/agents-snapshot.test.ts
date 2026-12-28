// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "./api";
import { keepAgentsSnapshot, readAgentsSnapshot, resetAgentsSnapshot, SNAPSHOT_MAX_BYTES, SNAPSHOT_MAX_ROWS, snapshotJSON } from "./agents-snapshot";
import type { Session } from "./types";

const row = (i: number, patch: Partial<Session> = {}): Session => ({
  machine_id: "mac", session_id: `s${i}`, title: `Agent ${i}`, cwd: "/src", status: "idle", state: "idle",
  updated_at: new Date(Date.UTC(2026, 11, 1, 0, i)).toISOString(), ...patch,
});
const mac = { id: "mac", name: "MacBook", online: true };

beforeEach(() => {
  vi.useFakeTimers();
  localStorage.clear();
  localStorage.setItem("persona.token", "token");
  resetAgentsSnapshot();
});
afterEach(() => {
  resetAgentsSnapshot();
  vi.useRealTimers();
});

describe("the last Agents list (local first)", () => {
  it("is written a few seconds after the list changes and read back as it was", () => {
    keepAgentsSnapshot([mac], [row(1), row(2)], 1_000);
    expect(readAgentsSnapshot()).toBeNull();
    vi.advanceTimersByTime(3_000);
    expect(readAgentsSnapshot()).toEqual({ at: 1_000, machines: [mac], sessions: [row(2), row(1)] });
  });

  it("keeps only the newest rows, and half of them when that is still too large", () => {
    const many = Array.from({ length: SNAPSHOT_MAX_ROWS + 20 }, (_, i) => row(i));
    const kept = JSON.parse(snapshotJSON({ at: 1, machines: [mac], sessions: many })!) as { sessions: Session[] };
    expect(kept.sessions).toHaveLength(SNAPSHOT_MAX_ROWS);
    expect(kept.sessions[0]!.session_id).toBe(`s${SNAPSHOT_MAX_ROWS + 19}`);

    const big = (n: number) => Array.from({ length: n }, (_, i) => row(i, { last_text: "x".repeat(Math.ceil(SNAPSHOT_MAX_BYTES / n) + 10) }));
    expect(JSON.parse(snapshotJSON({ at: 1, machines: [], sessions: big(10) })!).sessions).toHaveLength(5);
    expect(snapshotJSON({ at: 1, machines: [], sessions: big(1) })).toBeNull();
  });

  it("belongs to the sign-in that kept it", () => {
    keepAgentsSnapshot([mac], [row(1)], 1_000);
    vi.advanceTimersByTime(3_000);
    localStorage.setItem("persona.token", "another");
    expect(readAgentsSnapshot()).toBeNull();
  });

  it("is never one that is malformed or empty", () => {
    keepAgentsSnapshot([mac], [], 1_000);
    vi.advanceTimersByTime(3_000);
    expect(readAgentsSnapshot()).toBeNull();
    const key = Object.keys(localStorage).find((k) => k.endsWith(":agents-list"));
    expect(key).toBeUndefined();
  });

  it("drops a pending snapshot write if another tab changes credentials before flush", () => {
    setToken("token-a");
    keepAgentsSnapshot([mac], [row(1, { title: "Account A private" })], 1_000);
    // Another tab switches accounts before the 3s debounce timer fires.
    localStorage.setItem("persona.token", "token-b");
    vi.advanceTimersByTime(3_000);
    window.dispatchEvent(new Event("pagehide"));
    expect(readAgentsSnapshot()).toBeNull();
  });

  it("clears pending write and timer on sign-out even when useAgentsSnapshot never mounted", () => {
    setToken("token-a");
    keepAgentsSnapshot([mac], [row(1, { title: "Account A private" })], 1_000);
    // Signing out before any useAgentsSnapshot mount leaves shownScope === null === feedCacheScope().
    setToken("");
    // Another tab then signs in as Account B before the stale timer fires.
    localStorage.setItem("persona.token", "token-b");
    vi.advanceTimersByTime(3_000);
    expect(readAgentsSnapshot()).toBeNull();
  });

  it("cancels the pending flush timer on credential switch instead of letting it fire later", () => {
    setToken("token-a");
    keepAgentsSnapshot([mac], [row(1, { title: "Account A" })], 1_000);
    const clearSpy = vi.spyOn(globalThis, "clearTimeout");
    try {
      setToken("token-b");
      expect(clearSpy).toHaveBeenCalled();
    } finally {
      clearSpy.mockRestore();
    }
    vi.advanceTimersByTime(3_000);
    expect(readAgentsSnapshot()).toBeNull();
  });
});
