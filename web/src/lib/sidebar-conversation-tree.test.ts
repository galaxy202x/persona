// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { readSidebarConversationTreeEnabled, subscribeSidebarConversationTree, writeSidebarConversationTreeEnabled } from "./sidebar-conversation-tree";

const key = "persona.sidebar-conversation-tree";

afterEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
});

describe("sidebar conversation tree preference", () => {
  it("starts on, persists Off as '0', and clears the override when turned back On", () => {
    const updates: boolean[] = [];
    const unsubscribe = subscribeSidebarConversationTree(() => updates.push(readSidebarConversationTreeEnabled()));
    try {
      expect(readSidebarConversationTreeEnabled()).toBe(true);
      expect(writeSidebarConversationTreeEnabled(false)).toBe(true);
      expect(localStorage.getItem(key)).toBe("0");
      expect(readSidebarConversationTreeEnabled()).toBe(false);
      expect(writeSidebarConversationTreeEnabled(false)).toBe(true);
      expect(writeSidebarConversationTreeEnabled(true)).toBe(true);
      expect(localStorage.getItem(key)).toBeNull();
      expect(readSidebarConversationTreeEnabled()).toBe(true);
      expect(updates).toEqual([false, true]);
    } finally {
      unsubscribe();
    }
  });

  it("treats legacy '1' as On without spurious notifications when setting On", () => {
    localStorage.setItem(key, "1");
    expect(readSidebarConversationTreeEnabled()).toBe(true);
    const updates: boolean[] = [];
    const unsubscribe = subscribeSidebarConversationTree(() => updates.push(readSidebarConversationTreeEnabled()));
    try {
      expect(writeSidebarConversationTreeEnabled(true)).toBe(true);
      expect(localStorage.getItem(key)).toBeNull();
      expect(updates).toEqual([]);
    } finally {
      unsubscribe();
    }
  });

  it("follows another tab's writes and clear events, and detaches on unsubscribe", () => {
    const updates: boolean[] = [];
    const unsubscribe = subscribeSidebarConversationTree(() => updates.push(readSidebarConversationTreeEnabled()));
    const storageEvent = (changedKey: string | null) => window.dispatchEvent(new StorageEvent("storage", { key: changedKey }));
    try {
      localStorage.setItem(key, "0");
      storageEvent("unrelated-setting");
      storageEvent(key);
      localStorage.clear();
      storageEvent(null);
      expect(updates).toEqual([false, true]);
    } finally {
      unsubscribe();
    }
    storageEvent(key);
    expect(updates).toEqual([false, true]);
  });

  it("preserves legacy off on upgrade when an existing browser profile has no saved opt-in", () => {
    // Old build: user enabled then disabled (removing KEY), leaving other profile keys behind.
    localStorage.setItem("persona.theme", "dark");
    expect(readSidebarConversationTreeEnabled()).toBe(false);
    expect(localStorage.getItem(key)).toBe("0");
    expect(localStorage.getItem("persona.sidebar-conversation-tree.v2")).toBe("1");

    // Explicitly opting back in works and survives future reads even with legacy keys present.
    expect(writeSidebarConversationTreeEnabled(true)).toBe(true);
    expect(localStorage.getItem(key)).toBeNull();
    expect(readSidebarConversationTreeEnabled()).toBe(true);
  });

  it("keeps legacy explicit opt-in ('1') enabled on upgrade even with existing profile keys", () => {
    localStorage.setItem("persona.token", "tok");
    localStorage.setItem(key, "1");
    expect(readSidebarConversationTreeEnabled()).toBe(true);
  });

  it("defaults to On when storage is unavailable", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("Storage unavailable"); });
    expect(readSidebarConversationTreeEnabled()).toBe(true);
    expect(writeSidebarConversationTreeEnabled(false)).toBe(false);
  });
});
