// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { initI18n, t } from "../../../i18n";
import type { ChannelGroupOverride } from "../../../lib/channels";
import { createPrng } from "../../../test/mbt-engine";
import { GroupOverridesEditor } from "./GroupOverridesEditor";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const setInput = (el: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("GroupOverridesEditor fencing", () => {
  it("deduplicates synchronous Save clicks and drops stale rejections/finally across remoteKey switches and unmount", async () => {
    const saves: Array<{ overrides: ChannelGroupOverride[]; resolve: () => void; reject: (e: unknown) => void }> = [];
    const save = vi.fn((next: ChannelGroupOverride[]) => new Promise<void>((resolve, reject) => {
      saves.push({ overrides: next, resolve, reject });
    }));

    const initial: ChannelGroupOverride[] = [{ chat_id: "chat-a", group_policy: "hybrid" }];
    await act(async () => root.render(
      <GroupOverridesEditor overrides={initial} canWrite save={save} />,
    ));
    await flush();

    // Edit the chat_id so Save becomes enabled.
    const input = host.querySelector<HTMLInputElement>('[data-group-override-row="0"] input')!;
    await act(async () => setInput(input, "chat-a-edited"));

    const saveBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings-integrations.group_override_save"),
    )!;
    expect(saveBtn.disabled).toBe(false);

    // 1. Same-tick double-click on Save must invoke save() ONLY ONCE.
    act(() => {
      saveBtn.click();
      saveBtn.click();
    });
    expect(saves).toHaveLength(1);
    expect(saves[0]!.overrides).toEqual([{ chat_id: "chat-a-edited", group_policy: "hybrid" }]);

    // 2. Remote overrides update (or channel switch) arrives while saves[0] is still in flight.
    const remoteNext: ChannelGroupOverride[] = [{ chat_id: "chat-b", group_policy: "topic" }];
    await act(async () => root.render(
      <GroupOverridesEditor overrides={remoteNext} canWrite save={save} />,
    ));
    await flush();

    // Start a second save on the new remote list before saves[0] settles!
    const input2 = host.querySelector<HTMLInputElement>('[data-group-override-row="0"] input')!;
    expect(input2.value).toBe("chat-b");
    await act(async () => setInput(input2, "chat-b-edited"));
    const saveBtn2 = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings-integrations.group_override_save"),
    )!;
    act(() => saveBtn2.click());
    expect(saves).toHaveLength(2);
    await flush();

    // Now the stale saves[0] rejects late: must NOT show error banner or unlock saveBtn2 while saves[1] is pending!
    saves[0]!.reject(new Error("stale-save-failed"));
    await flush();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(input2.disabled).toBe(true);

    // Unmount while saves[1] is pending and reject late: must settle cleanly.
    act(() => root.unmount());
    saves[1]!.reject(new Error("unmounted-save-failed"));
    await flush();
  });

  it("maintains single-flight saves and remoteKey/unmount isolation across seeded interleavings", async () => {
    const remoteSets: readonly ChannelGroupOverride[][] = [
      [{ chat_id: "chat-1", group_policy: "hybrid" }],
      [{ chat_id: "chat-2", group_policy: "topic" }],
      [{ chat_id: "chat-3", group_policy: "shared" }],
    ];

    const hits = {
      duplicateSaveBlocked: 0,
      staleRejectDropped: 0,
      saveSucceeded: 0,
      saveFailedActive: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6841);

      interface PendingSave {
        epoch: number;
        overrides: ChannelGroupOverride[];
        resolve: () => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingSave[] = [];
      let mounted = true;
      let activeIdx = 0;
      let prevIdx = -1;
      let epoch = 1;

      const save = (next: ChannelGroupOverride[]) => new Promise<void>((resolve, reject) => {
        pending.push({ epoch, overrides: next, resolve, reject });
      });

      const renderEditor = () => {
        act(() => root.render(
          <GroupOverridesEditor overrides={remoteSets[activeIdx]!} canWrite save={save} />,
        ));
      };

      renderEditor();
      await flush();

      for (let step = 0; step < 26; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.75)) {
            const [item] = pending.splice(rng.int(pending.length), 1);
            if (rng.bool(0.5)) item!.reject(new Error("unmounted"));
            else item!.resolve();
            await flush();
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            epoch += 1;
            renderEditor();
            await flush();
          }
          continue;
        }

        if (roll < 20) {
          const others = [0, 1, 2].filter((i) => i !== activeIdx);
          const nextIdx = prevIdx >= 0 && prevIdx !== activeIdx && rng.bool(0.45) ? prevIdx : rng.pick(others);
          if (nextIdx === prevIdx) hits.abaSwitch += 1;
          prevIdx = activeIdx;
          activeIdx = nextIdx;
          epoch += 1;
          renderEditor();
          await flush();
        } else if (roll < 26) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          epoch += 1;
        } else if (roll < 62) {
          const input = host.querySelector<HTMLInputElement>('[data-group-override-row="0"] input');
          if (input && !input.disabled) {
            await act(async () => setInput(input, `chat-${activeIdx}-s${step}`));
            const saveBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
              (b) => b.textContent?.trim() === t("settings-integrations.group_override_save"),
            );
            if (saveBtn && !saveBtn.disabled) {
              const before = pending.length;
              act(() => {
                saveBtn.click();
                saveBtn.click();
              });
              expect(pending.length - before).toBeLessThanOrEqual(1);
              if (pending.length - before === 1) hits.duplicateSaveBlocked += 1;
              await flush();
            }
          }
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.epoch !== epoch);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(pending.length);
          const [item] = pending.splice(idx, 1);
          const isStale = item!.epoch !== epoch;
          const fail = rng.bool(0.5);
          const hadAlertBefore = host.querySelector('[role="alert"]') !== null;

          if (fail) item!.reject(new Error("save-err"));
          else item!.resolve();
          await flush();

          if (isStale) {
            if (fail) {
              if (!hadAlertBefore) expect(host.querySelector('[role="alert"]')).toBeNull();
              hits.staleRejectDropped += 1;
            }
          } else if (fail) {
            expect(host.querySelector('[role="alert"]')).not.toBeNull();
            hits.saveFailedActive += 1;
          } else {
            hits.saveSucceeded += 1;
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

    expect(hits.duplicateSaveBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.staleRejectDropped).toBeGreaterThanOrEqual(3);
    expect(hits.saveSucceeded).toBeGreaterThanOrEqual(2);
    expect(hits.saveFailedActive).toBeGreaterThanOrEqual(2);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
