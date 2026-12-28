// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setPairedToken, setTemporaryViewToken, setToken } from "../api";
import { removeStoredValue, storeValue } from "../compatibility";
import { ConfigurationError, type ConfigurationDocument } from "../configuration/contract";
import { compactionSingleEditorLabsSource } from "../labs-compaction-single-editor";
import { resolveSettingsV2Route } from "./compat-routes";
import {
  COMPACTION_SINGLE_EDITOR_LAB_KEY,
  compactionSingleEditorLab,
  subscribeCompactionSingleEditorLab,
  writeCompactionSingleEditorLab,
} from "./compaction-single-editor-lab";
import {
  beginCompactionSave,
  clearCompactionDraft,
  clearCompactionWriteRefused,
  evaluateCompactionDraft,
  extractConfirmedCompactionFields,
  finishCompactionSave,
  isCompactionDraftDirty,
  isCompactionSaveInFlight,
  isCompactionWriteRefused,
  markCompactionWriteRefused,
  readCompactionDraft,
  resetCompactionDraftMemoryForTest,
  resetCompactionDraftsForTest,
  subscribeCompactionConfirmed,
  writeCompactionDraft,
} from "./compaction-drafts";
import { detectModifiedCategories, searchV2Settings } from "../../views/settings-v2/registry";

const dispatchBeforeUnload = () => {
  const event = new Event("beforeunload", { cancelable: true }) as BeforeUnloadEvent;
  window.dispatchEvent(event);
  return event.defaultPrevented;
};

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  setToken("");
  resetCompactionDraftsForTest();
});

afterEach(() => {
  vi.restoreAllMocks();
  resetCompactionDraftsForTest();
  setToken("");
  localStorage.clear();
  sessionStorage.clear();
});

describe("compaction single-editor Web Labs switch", () => {
  it("defaults to off, toggles cleanly, notifies subscribers separately, enforces revisions, and supports reset", async () => {
    expect(compactionSingleEditorLab()).toBe(false);
    const source = compactionSingleEditorLabsSource();
    const sourceChanged = vi.fn();
    const prefChanged = vi.fn();
    const unsubSource = source.subscribe!(sourceChanged);
    const unsubPref = subscribeCompactionSingleEditorLab(prefChanged);
    try {
      const doc = (await source.read()) as ConfigurationDocument;
      expect(doc.id).toBe("compaction-single-editor");
      expect(doc.title).toBe(t("settings-labs.area_compaction_single_editor"));
      expect(doc.values.compaction_single_editor).toBe(false);
      expect(doc.groups[0].fields[0]).toMatchObject({
        id: "compaction_single_editor",
        kind: "toggle",
        default: false,
        details: [
          { description: t("settings-labs.scope_browser") },
          { title: t("settings-labs.activation") },
          { title: t("settings-labs.rollback") },
        ],
      });

      const onDoc = (await source.update({
        id: doc.id,
        schema_version: doc.schema_version,
        revision: doc.revision,
        changes: { compaction_single_editor: true },
      })) as ConfigurationDocument;
      expect(compactionSingleEditorLab()).toBe(true);
      expect(localStorage.getItem(COMPACTION_SINGLE_EDITOR_LAB_KEY)).toBe("1");
      expect(onDoc.values.compaction_single_editor).toBe(true);
      expect(sourceChanged).toHaveBeenCalledTimes(1);
      expect(prefChanged).toHaveBeenCalledTimes(1);

      // Stale revision must be rejected by checkUpdate.
      await expect(
        source.update({
          id: doc.id,
          schema_version: doc.schema_version,
          revision: doc.revision,
          changes: { compaction_single_editor: false },
        }),
      ).rejects.toBeInstanceOf(ConfigurationError);

      await source.update({
        id: doc.id,
        schema_version: doc.schema_version,
        revision: onDoc.revision,
        reset: ["compaction_single_editor"],
      });
      expect(compactionSingleEditorLab()).toBe(false);
      expect(localStorage.getItem(COMPACTION_SINGLE_EDITOR_LAB_KEY)).toBeNull();

      sourceChanged.mockClear();
      prefChanged.mockClear();

      // Unrelated storage key must not notify subscribers.
      window.dispatchEvent(new StorageEvent("storage", { key: "other.key" }));
      expect(sourceChanged).not.toHaveBeenCalled();
      expect(prefChanged).not.toHaveBeenCalled();

      // Matching storage key notifies both subscribers once each.
      window.dispatchEvent(new StorageEvent("storage", { key: COMPACTION_SINGLE_EDITOR_LAB_KEY }));
      expect(sourceChanged).toHaveBeenCalledTimes(1);
      expect(prefChanged).toHaveBeenCalledTimes(1);
    } finally {
      unsubSource();
      unsubPref();
    }

    // Detached listeners must not fire after unsubscribe.
    sourceChanged.mockClear();
    prefChanged.mockClear();
    window.dispatchEvent(new StorageEvent("storage", { key: COMPACTION_SINGLE_EDITOR_LAB_KEY }));
    expect(sourceChanged).not.toHaveBeenCalled();
    expect(prefChanged).not.toHaveBeenCalled();
  });

  it("fails closed when localStorage throws or holds unknown values, and reports storage_failed on update", async () => {
    localStorage.setItem(COMPACTION_SINGLE_EDITOR_LAB_KEY, "true");
    expect(compactionSingleEditorLab()).toBe(false);
    const source = compactionSingleEditorLabsSource();
    const doc = (await source.read()) as ConfigurationDocument;

    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("blocked");
    });
    expect(compactionSingleEditorLab()).toBe(false);
    expect(writeCompactionSingleEditorLab(true)).toBe(false);
    await expect(
      source.update({
        id: doc.id,
        schema_version: doc.schema_version,
        revision: doc.revision,
        changes: { compaction_single_editor: true },
      }),
    ).rejects.toMatchObject({ code: "storage_failed" });
  });

  it("wires default localStorage reads into resolveSettingsV2Route, searchV2Settings, and detectModifiedCategories", () => {
    const modelsLink = new URL("https://example.invalid/settings?tab=models&manager=work#idle-release");
    expect(resolveSettingsV2Route(modelsLink)).toEqual({ category: "models", anchor: "idle-release" });
    expect(searchV2Settings(t("settings-autocompact.release_title")).items).toContainEqual(
      expect.objectContaining({ category: "models", anchor: "idle-release" }),
    );
    expect(detectModifiedCategories({ main_compact_window: 0 }).has("models")).toBe(true);
    expect(detectModifiedCategories({ main_compact_window: 0 }).has("automation")).toBe(false);

    writeCompactionSingleEditorLab(true);
    expect(resolveSettingsV2Route(modelsLink)).toEqual({ category: "automation", anchor: "idle-release" });
    expect(searchV2Settings(t("settings-autocompact.release_title")).items).toContainEqual(
      expect.objectContaining({ category: "automation", anchor: "idle-release" }),
    );
    expect(detectModifiedCategories({ main_compact_window: 0 }).has("automation")).toBe(true);
    expect(detectModifiedCategories({ main_compact_window: 0 }).has("models")).toBe(false);
  });
});

describe("compaction draft evaluation and response filtering", () => {
  const defaultProfile = {
    main_compact_window: 400_000,
    idle_auto_compact: true,
    idle_auto_compact_minutes: 30,
    idle_auto_compact_tokens: 300_000,
    agy_idle_auto_compact: true,
    agy_idle_auto_compact_minutes: 10,
    agy_idle_auto_compact_tokens: 200_000,
    idle_release_minutes: 20,
  };

  it("evaluates numeric bounds, whitespace, zero window, disabled toggles, readOnly, and mainUnsupported", () => {
    expect(evaluateCompactionDraft({ main_compact_window: "0" }, defaultProfile)).toMatchObject({
      patch: { main_compact_window: 0 },
      hasChangesOrErrors: true,
    });
    expect(evaluateCompactionDraft({ main_compact_window: "   " }, defaultProfile).invalid.has("main_compact_window")).toBe(true);
    expect(evaluateCompactionDraft({ main_compact_window: "500000" }, defaultProfile, { mainUnsupported: true })).toMatchObject({
      patch: {},
      hasChangesOrErrors: false,
    });
    expect(evaluateCompactionDraft({ idle_release_minutes: "35" }, defaultProfile, { readOnly: true })).toMatchObject({
      patch: {},
      hasChangesOrErrors: false,
    });
    // Invalid child value under a turned-off toggle does not block saving the toggle itself,
    // while still counting as an unsaved input so temporary toggle flips do not discard it.
    const masked = evaluateCompactionDraft(
      { idle_auto_compact: false, idle_auto_compact_minutes: "0" },
      defaultProfile,
    );
    expect(masked.invalid.size).toBe(0);
    expect(masked.patch).toEqual({ idle_auto_compact: false });
    expect(masked.hasUnsavedInputs).toBe(true);

    // Profile with idle compaction OFF: temporarily turning the switch back off preserves both valid and invalid child edits.
    const idleOffProfile = { ...defaultProfile, idle_auto_compact: false };
    const validHidden = evaluateCompactionDraft(
      { idle_auto_compact: false, idle_auto_compact_minutes: "45" },
      idleOffProfile,
    );
    expect(validHidden.patch).toEqual({});
    expect(validHidden.hasChangesOrErrors).toBe(false);
    expect(validHidden.hasUnsavedInputs).toBe(true);
    expect(isCompactionDraftDirty({ idle_auto_compact: false, idle_auto_compact_minutes: "45" }, idleOffProfile)).toBe(true);

    const invalidHidden = evaluateCompactionDraft(
      { idle_auto_compact: false, idle_auto_compact_minutes: "0" },
      idleOffProfile,
    );
    expect(invalidHidden.patch).toEqual({});
    expect(invalidHidden.invalid.size).toBe(0);
    expect(invalidHidden.hasChangesOrErrors).toBe(false);
    expect(invalidHidden.hasUnsavedInputs).toBe(true);
    expect(isCompactionDraftDirty({ idle_auto_compact: false, idle_auto_compact_minutes: "0" }, idleOffProfile)).toBe(true);
  });

  it("tracks per-field revisions, deduplicates cross-instance saves, and never drops newer edits on stale settlement", () => {
    setToken("rev-token", "rev-id");
    const confirmedEvents: unknown[] = [];
    const unsub = subscribeCompactionConfirmed("assistant", (fields) => confirmedEvents.push(fields));
    try {
      writeCompactionDraft("assistant", { main_compact_window: "500000", idle_release_minutes: "28" }, "automation");
      const lease = beginCompactionSave("assistant", ["main_compact_window", "idle_release_minutes"], "automation");
      expect(lease).not.toBeNull();
      expect(isCompactionSaveInFlight("assistant")).toBe(true);
      // Same credential + assistant cannot start a second concurrent save across instances.
      expect(beginCompactionSave("assistant", ["idle_release_minutes"], "automation")).toBeNull();
      // A different assistant can still save independently.
      const workLease = beginCompactionSave("work", ["idle_release_minutes"], "automation");
      expect(workLease).not.toBeNull();
      finishCompactionSave(workLease!, {});

      // User re-enters the same assistant and edits idle_release_minutes to 29 before lease #1 returns.
      writeCompactionDraft("assistant", { main_compact_window: "500000", idle_release_minutes: "29" }, "automation");

      // Stale lease #1 confirms both 500000 and 28: only untouched main_compact_window is removed; 29 survives.
      const settled = finishCompactionSave(lease!, {
        confirmed: { main_compact_window: 500_000, idle_release_minutes: 28 },
        profile: defaultProfile,
      });
      expect(isCompactionSaveInFlight("assistant")).toBe(false);
      expect(settled.remaining).toEqual({ idle_release_minutes: "29" });
      expect(readCompactionDraft("assistant")?.draft).toEqual({ idle_release_minutes: "29" });
      expect(confirmedEvents).toEqual([{ main_compact_window: 500_000, idle_release_minutes: 28 }]);
    } finally {
      unsub();
    }
  });

  it("persists 403 write refusals per credential and assistant until credential change or confirmed writability", () => {
    setToken("ro-token-a", "ro-id-a");
    expect(isCompactionWriteRefused("assistant")).toBe(false);

    markCompactionWriteRefused("assistant");
    expect(isCompactionWriteRefused("assistant")).toBe(true);
    expect(isCompactionWriteRefused("work")).toBe(false);

    // Survives simulated remount / reload under the same credential.
    resetCompactionDraftMemoryForTest();
    expect(isCompactionWriteRefused("assistant")).toBe(true);

    // Confirmed save clears the 403 refusal for that assistant.
    writeCompactionDraft("assistant", { idle_release_minutes: "25" }, "automation");
    const lease = beginCompactionSave("assistant", ["idle_release_minutes"], "automation")!;
    finishCompactionSave(lease, { confirmed: { idle_release_minutes: 25 }, profile: defaultProfile });
    expect(isCompactionWriteRefused("assistant")).toBe(false);

    // Recording 403 via finishCompactionSave persists and clears when credential changes.
    writeCompactionDraft("assistant", { idle_release_minutes: "26" }, "automation");
    const lease2 = beginCompactionSave("assistant", ["idle_release_minutes"], "automation")!;
    finishCompactionSave(lease2, { writeRefused: true });
    expect(isCompactionWriteRefused("assistant")).toBe(true);
    clearCompactionWriteRefused("assistant");
    expect(isCompactionWriteRefused("assistant")).toBe(false);

    markCompactionWriteRefused("assistant");
    setToken("ro-token-b", "ro-id-b");
    expect(isCompactionWriteRefused("assistant")).toBe(false);
  });

  it("extracts only submitted fields echoed back with matching value and type", () => {
    const patch = { idle_release_minutes: 25, main_compact_window: 500_000, idle_auto_compact: false };
    const saved = {
      idle_release_minutes: 25,
      main_compact_window: 999_999, // mismatched
      idle_auto_compact: "false" as unknown as boolean, // wrong type
      agy_idle_auto_compact: false, // unsubmitted
      idle_auto_compact_minutes: Number.NaN, // non-finite
    };
    expect(extractConfirmedCompactionFields(patch, saved)).toEqual({ idle_release_minutes: 25 });
  });
});

describe("compaction draft isolation and persistence", () => {
  const defaultProfile = {
    main_compact_window: 400_000,
    idle_auto_compact: true,
    idle_auto_compact_minutes: 30,
    idle_auto_compact_tokens: 300_000,
    agy_idle_auto_compact: true,
    agy_idle_auto_compact_minutes: 10,
    agy_idle_auto_compact_tokens: 200_000,
    idle_release_minutes: 20,
  };

  it("preserves invalid inputs, survives reload, and never exposes raw credentials in storage", () => {
    const secretToken = "tok-super-secret-value-12345";
    setToken(secretToken, "tok-id-a");

    writeCompactionDraft("assistant", { main_compact_window: "1", idle_release_minutes: "35" }, "automation");

    expect(sessionStorage.length).toBeGreaterThan(0);
    for (let i = 0; i < sessionStorage.length; i++) {
      const k = sessionStorage.key(i)!;
      const v = sessionStorage.getItem(k) ?? "";
      expect(k).not.toContain(secretToken);
      expect(v).not.toContain(secretToken);
      expect(k).not.toContain("tok-id-a");
      expect(v).not.toContain("tok-id-a");
    }

    resetCompactionDraftMemoryForTest();
    const restored = readCompactionDraft("assistant");
    expect(restored?.draft).toEqual({ main_compact_window: "1", idle_release_minutes: "35" });
    expect(restored?.source).toBe("automation");

    const evaluated = evaluateCompactionDraft(restored!.draft, defaultProfile);
    expect(evaluated.invalid.has("main_compact_window")).toBe(true);
    expect(evaluated.patch).toEqual({ idle_release_minutes: 35 });
    expect(isCompactionDraftDirty(restored!.draft, defaultProfile)).toBe(true);
  });

  it("survives a real cold module reload even when credentialOwner() publishes its initial owner", async () => {
    setToken("cold-reload-token", "cold-id");
    writeCompactionDraft("assistant", { main_compact_window: "1", idle_release_minutes: "38" }, "automation");
    expect(sessionStorage.length).toBe(1);

    // Simulate a full browser page refresh: fresh JS module graph with existing localStorage + sessionStorage.
    vi.resetModules();
    const freshApi = await import("../api");
    const freshDrafts = await import("./compaction-drafts");

    // Calling credentialOwner() in the fresh realm triggers api.ts's initial publication ("credential-1").
    expect(freshApi.credentialOwner()).toBe("credential-1");
    expect(freshDrafts.readCompactionDraft("assistant")?.draft).toEqual({
      main_compact_window: "1",
      idle_release_minutes: "38",
    });

    // A genuine credential change after cold load MUST still purge drafts.
    freshApi.setToken("different-token", "other-id");
    expect(freshDrafts.readCompactionDraft("assistant")).toBeNull();
    expect(sessionStorage.length).toBe(0);
    freshDrafts.resetCompactionDraftsForTest();
  });

  it("isolates drafts strictly across Hub origin/subpath, credential, and Assistant", () => {
    setToken("token-alpha", "id-alpha");
    writeCompactionDraft("assistant", { main_compact_window: "250000" }, "automation", {
      origin: "https://hub-a.example",
      base: "/app-a",
    });

    expect(readCompactionDraft("work", { origin: "https://hub-a.example", base: "/app-a" })).toBeNull();
    expect(readCompactionDraft("assistant", { origin: "https://hub-b.example", base: "/app-a" })).toBeNull();
    expect(readCompactionDraft("assistant", { origin: "https://hub-a.example", base: "/app-b" })).toBeNull();
    expect(
      readCompactionDraft("assistant", { origin: "https://hub-a.example", base: "/app-a" })?.draft,
    ).toEqual({ main_compact_window: "250000" });

    setToken("token-beta", "id-beta");
    expect(readCompactionDraft("assistant", { origin: "https://hub-a.example", base: "/app-a" })).toBeNull();

    writeCompactionDraft("assistant", { idle_release_minutes: "40" }, "automation");
    expect(readCompactionDraft("assistant")?.draft).toEqual({ idle_release_minutes: "40" });
    setPairedToken("token-beta", "id-beta");
    expect(readCompactionDraft("assistant")).toBeNull();

    writeCompactionDraft("assistant", { idle_release_minutes: "41" }, "automation");
    resetCompactionDraftMemoryForTest();
    localStorage.setItem("persona.token", "token-gamma");
    expect(readCompactionDraft("assistant")).toBeNull();

    localStorage.removeItem("persona.token");
    setTemporaryViewToken("jv_readonly_token_1");
    expect(readCompactionDraft("assistant")).toBeNull();
  });

  it("purges drafts and disarms beforeunload on cross-tab sign-out or tokenId change even when unmounted", () => {
    setToken("cross-tab-token", "id-1");
    writeCompactionDraft("assistant", { idle_release_minutes: "33" }, "automation");
    expect(dispatchBeforeUnload()).toBe(true);

    // Another tab signs out (removes canonical + legacy alias keys and fires storage event).
    removeStoredValue("persona.token");
    removeStoredValue("persona.tokenId");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.token" }));
    expect(readCompactionDraft("assistant")).toBeNull();
    expect(dispatchBeforeUnload()).toBe(false);

    // Another tab changes tokenId alone.
    setToken("cross-tab-token-2", "id-2");
    writeCompactionDraft("assistant", { idle_release_minutes: "34" }, "automation");
    expect(dispatchBeforeUnload()).toBe(true);
    storeValue("persona.tokenId", "id-3");
    window.dispatchEvent(new StorageEvent("storage", { key: "persona.tokenId" }));
    expect(readCompactionDraft("assistant")).toBeNull();
    expect(dispatchBeforeUnload()).toBe(false);
  });

  it("ignores corrupted or empty storage records without losing valid drafts for beforeunload", () => {
    sessionStorage.setItem("persona.compaction-draft.v1:0000corrupt", "{bad json");
    sessionStorage.setItem("persona.compaction-draft.v1:0000empty", JSON.stringify({ v: 1, draft: {} }));
    resetCompactionDraftMemoryForTest();
    expect(dispatchBeforeUnload()).toBe(false);

    writeCompactionDraft("assistant", { main_compact_window: "1" }, "automation");
    resetCompactionDraftMemoryForTest();
    expect(dispatchBeforeUnload()).toBe(true);

    clearCompactionDraft("assistant");
    expect(dispatchBeforeUnload()).toBe(false);
  });

  it("falls back to in-memory isolation when sessionStorage throws", () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("QuotaExceededError");
    });
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => {
      throw new Error("SecurityError");
    });

    writeCompactionDraft("assistant", { idle_release_minutes: "29" }, "models");
    expect(readCompactionDraft("assistant")?.draft).toEqual({ idle_release_minutes: "29" });
    expect(readCompactionDraft("other")).toBeNull();
    clearCompactionDraft("assistant");
    expect(readCompactionDraft("assistant")).toBeNull();
  });
});
