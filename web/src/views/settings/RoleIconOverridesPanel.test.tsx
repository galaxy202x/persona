// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  encodeRoleIconFile: vi.fn(),
}));

vi.mock("../../lib/role-icons", async (orig) => {
  const real = await orig<typeof import("../../lib/role-icons")>();
  return {
    ...real,
    encodeRoleIconFile: (...args: unknown[]) => mocks.encodeRoleIconFile(...args),
  };
});

import { initI18n } from "../../i18n";
import {
  clearRoleIconOverride,
  resetAllRoleIconOverrides,
  setRoleIconOverride,
  type RoleIconOverrideError,
  type RoleIconSlot,
} from "../../lib/role-icons";
import { createPrng } from "../../test/mbt-engine";
import RoleIconOverridesPanel from "./RoleIconOverridesPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

type EncodeRes = { ok: true; dataUrl: string } | { ok: false; reason: RoleIconOverrideError };

const VALID_DATA_URL = (tag: string) => `data:image/png;base64,${btoa(tag)}`;

const selectFile = (slot: RoleIconSlot, name: string) => {
  const input = host.querySelector<HTMLInputElement>(`[data-role-icon-input="${slot}"]`)!;
  const file = new File(["img"], name, { type: "image/png" });
  Object.defineProperty(input, "files", { configurable: true, value: [file] });
  input.dispatchEvent(new Event("change", { bubbles: true }));
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  resetAllRoleIconOverrides();
  mocks.encodeRoleIconFile.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  localStorage.clear();
  resetAllRoleIconOverrides();
});

describe("RoleIconOverridesPanel fencing", () => {
  it("prevents Reset/Reset All and unmount from being overwritten by an in-flight upload, and blocks concurrent uploads", async () => {
    const pending: Array<{ file: File; resolve: (r: EncodeRes) => void }> = [];
    mocks.encodeRoleIconFile.mockImplementation((file: File) => new Promise<EncodeRes>((resolve) => {
      pending.push({ file, resolve });
    }));

    // Pre-populate an override on main_chat so Reset and Reset All are visible.
    setRoleIconOverride("main_chat", VALID_DATA_URL("initial"));
    await act(async () => root.render(<RoleIconOverridesPanel />));
    await flush();

    // 1. Synchronous double file selection must launch ONLY ONE encodeRoleIconFile call.
    act(() => {
      selectFile("main_chat", "first.png");
      selectFile("main_chat", "second.png");
    });
    expect(pending).toHaveLength(1);
    await flush();

    // 2. Click Reset on main_chat (or Reset all) while encodeRoleIconFile is still in flight.
    const resetBtn = host.querySelector<HTMLButtonElement>('[data-role-icon-reset="main_chat"]')!;
    await act(async () => resetBtn.click());
    await flush();
    expect(host.querySelector('[data-role-icon-reset="main_chat"]')).toBeNull();

    // Late resolution of the superseded encode MUST NOT resurrect main_chat's custom override!
    pending[0]!.resolve({ ok: true, dataUrl: VALID_DATA_URL("stale-upload") });
    await flush();
    expect(host.querySelector('[data-role-icon-reset="main_chat"]')).toBeNull();
    expect(localStorage.getItem("persona.labs.role_icon_overrides")).toBeNull();

    // 3. Start upload on worker, unmount before encode settles: must NOT write to localStorage post-unmount.
    act(() => selectFile("worker", "worker.png"));
    expect(pending).toHaveLength(2);
    act(() => root.unmount());
    pending[1]!.resolve({ ok: true, dataUrl: VALID_DATA_URL("unmounted-upload") });
    await flush();
    expect(localStorage.getItem("persona.labs.role_icon_overrides")).toBeNull();

    // Cleanup helper reference sanity.
    clearRoleIconOverride("worker");
  });

  it("maintains single-flight encoding, reset precedence, and unmount isolation across seeded interleavings", async () => {
    const slots: readonly RoleIconSlot[] = ["main_chat", "worker", "subagent"];
    const hits = {
      duplicateUploadBlocked: 0,
      resetInvalidatedUpload: 0,
      resetAllInvalidatedUpload: 0,
      uploadSucceeded: 0,
      uploadDecodeError: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 5107);
      localStorage.clear();
      resetAllRoleIconOverrides();

      interface PendingEncode {
        slot: RoleIconSlot;
        epoch: number;
        tag: string;
        resolve: (r: EncodeRes) => void;
      }

      const pending: PendingEncode[] = [];
      let mounted = true;
      let opEpoch = 1;
      const expected = new Map<RoleIconSlot, string>();

      // Seed one custom override so Reset/Reset All can fire early.
      const initUrl = VALID_DATA_URL(`init-${seed}`);
      setRoleIconOverride("main_chat", initUrl);
      expected.set("main_chat", initUrl);

      let nextSlotForMock: RoleIconSlot = "main_chat";
      mocks.encodeRoleIconFile.mockImplementation((file: File) => new Promise<EncodeRes>((resolve) => {
        pending.push({ slot: nextSlotForMock, epoch: opEpoch, tag: file.name, resolve });
      }));

      await act(async () => root.render(<RoleIconOverridesPanel />));
      await flush();

      const assertMatchesModel = () => {
        const raw = localStorage.getItem("persona.labs.role_icon_overrides");
        const stored: Record<string, string> = raw ? (JSON.parse(raw) as Record<string, string>) : {};
        for (const s of slots) {
          expect(stored[s]).toBe(expected.get(s));
        }
      };

      for (let step = 0; step < 26; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.75)) {
            const [item] = pending.splice(rng.int(pending.length), 1);
            item!.resolve({ ok: true, dataUrl: VALID_DATA_URL(`unmounted-${item!.tag}`) });
            await flush();
            assertMatchesModel();
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            opEpoch += 1;
            await act(async () => root.render(<RoleIconOverridesPanel />));
            await flush();
          }
          continue;
        }

        if (roll < 12) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          opEpoch += 1;
        } else if (roll < 42) {
          // Try synchronous double file selection on a slot.
          const slot = rng.pick(slots);
          nextSlotForMock = slot;
          const before = pending.length;
          act(() => {
            selectFile(slot, `s${seed}-${step}-a.png`);
            selectFile(slot, `s${seed}-${step}-b.png`);
          });
          expect(pending.length - before).toBeLessThanOrEqual(1);
          if (pending.length - before === 1) hits.duplicateUploadBlocked += 1;
          await flush();
        } else if (roll < 56) {
          // Click single-slot Reset if available.
          const slot = rng.pick(slots);
          const resetBtn = host.querySelector<HTMLButtonElement>(`[data-role-icon-reset="${slot}"]`);
          if (resetBtn) {
            await act(async () => resetBtn.click());
            expected.delete(slot);
            if (pending.some((p) => p.slot === slot && p.epoch === opEpoch)) {
              opEpoch += 1;
              hits.resetInvalidatedUpload += 1;
            }
            await flush();
            assertMatchesModel();
          }
        } else if (roll < 68) {
          // Click Reset All if available.
          const resetAllBtn = host.querySelector<HTMLButtonElement>("[data-role-icon-reset-all]");
          if (resetAllBtn) {
            await act(async () => resetAllBtn.click());
            expected.clear();
            if (pending.some((p) => p.epoch === opEpoch)) {
              opEpoch += 1;
              hits.resetAllInvalidatedUpload += 1;
            }
            await flush();
            assertMatchesModel();
          }
        } else if (pending.length > 0) {
          const [item] = pending.splice(rng.int(pending.length), 1);
          const isStale = item!.epoch !== opEpoch;
          const fail = rng.bool(0.35);
          if (fail) {
            item!.resolve({ ok: false, reason: "decode_error" });
            if (!isStale) hits.uploadDecodeError += 1;
          } else {
            const url = VALID_DATA_URL(`ok-${item!.tag}`);
            item!.resolve({ ok: true, dataUrl: url });
            if (!isStale) {
              expected.set(item!.slot, url);
              hits.uploadSucceeded += 1;
            }
          }
          await flush();
          assertMatchesModel();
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

    expect(hits.duplicateUploadBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.resetInvalidatedUpload + hits.resetAllInvalidatedUpload).toBeGreaterThanOrEqual(3);
    expect(hits.uploadSucceeded).toBeGreaterThanOrEqual(4);
    expect(hits.uploadDecodeError).toBeGreaterThanOrEqual(2);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
