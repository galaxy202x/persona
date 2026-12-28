// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { MeetingCompanionRows, type MeetingCompanionPatch } from "./MeetingCompanionRows";

interface SaveCall {
  id: number;
  patch: MeetingCompanionPatch;
  owner: string;
  settled: boolean;
  resolve: (ok: boolean) => void;
  reject: (e: Error) => void;
}

const calls: SaveCall[] = [];
let nextCallId = 1;

const makeOnSave = () =>
  vi.fn((patch: MeetingCompanionPatch) =>
    new Promise<boolean>((resolve, reject) => {
      const entry: SaveCall = {
        id: nextCallId++,
        patch,
        owner: credentialOwner(),
        settled: false,
        resolve: (ok) => {
          entry.settled = true;
          resolve(ok);
        },
        reject: (e) => {
          entry.settled = true;
          reject(e);
        },
      };
      calls.push(entry);
    }),
  );

let host: HTMLDivElement;
let root: Root;

const getTextarea = () =>
  host.querySelector<HTMLTextAreaElement>('[data-testid="meeting-live-explainer-context-input"]');
const getSaveButton = () =>
  host.querySelector<HTMLButtonElement>('[data-testid="meeting-live-explainer-context-save"]');
const getSavedNotice = () =>
  host.querySelector<HTMLSpanElement>('[data-testid="meeting-live-explainer-context-saved"]');

const setTextarea = async (value: string) => {
  const el = getTextarea()!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
};

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  nextCallId = 1;
  resetManagerChoice();
  setToken("mcr-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  await initI18n("zh-Hans");
});

describe("MeetingCompanionRows fencing", () => {
  it("blocks same-tick double-save, recovers from rejection without wedging, and replaces stale saved-notice timers", async () => {
    vi.useFakeTimers();
    await act(async () => setToken("mcr-owner-a"));
    chooseManager("mgr-a");
    const onSave = makeOnSave();

    await act(async () =>
      root.render(
        <MeetingCompanionRows
          liveExplainer={true}
          liveExplainerContext=""
          privateAskEnabled={true}
          privateAskMode="direct"
          disabled={false}
          onSave={onSave}
        />,
      ),
    );
    await setTextarea("First draft");

    // Same-tick double-click on Save must dispatch only one onSave call.
    await act(async () => {
      getSaveButton()!.click();
      getSaveButton()!.click();
    });
    expect(calls).toHaveLength(1);
    expect(getTextarea()?.disabled).toBe(true);

    // Rejecting onSave must recover savingContext so the user can retry.
    await act(async () => calls[0].reject(new Error("boom")));
    expect(getTextarea()?.disabled).toBe(false);
    expect(getSavedNotice()).toBeNull();

    // Save 1 succeeds -> savedNotice appears and 2000ms timer starts.
    await act(async () => getSaveButton()!.click());
    expect(calls).toHaveLength(2);
    await act(async () => calls[1].resolve(true));
    expect(getSavedNotice()).not.toBeNull();

    // Advance 1500ms, edit & save 2 -> timer must reset to a fresh 2000ms (not vanish 500ms later!).
    await act(async () => {
      vi.advanceTimersByTime(1500);
    });
    await setTextarea("Second draft");
    await act(async () => getSaveButton()!.click());
    await act(async () => calls[2].resolve(true));
    expect(getSavedNotice()).not.toBeNull();

    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    expect(getSavedNotice()).not.toBeNull();

    await act(async () => {
      vi.advanceTimersByTime(1400);
    });
    expect(getSavedNotice()).toBeNull();
  });

  it("resets draft/saving/notice and fences late settlements across credential-owner and manager switches", async () => {
    await act(async () => setToken("mcr-owner-a"));
    chooseManager("mgr-a");
    const onSave = makeOnSave();

    await act(async () =>
      root.render(
        <MeetingCompanionRows
          liveExplainer={true}
          liveExplainerContext="Initial"
          privateAskEnabled={true}
          privateAskMode="direct"
          disabled={false}
          onSave={onSave}
        />,
      ),
    );
    await setTextarea("Owner A draft");
    await act(async () => getSaveButton()!.click());
    const callA = calls[0];
    expect(getTextarea()?.disabled).toBe(true);

    // Switch credential owner while callA is in flight: draft resets, textarea unlocks.
    await act(async () => setPairedToken("mcr-owner-b"));
    expect(getTextarea()?.disabled).toBe(false);
    expect(getTextarea()?.value).toBe("Initial");

    // Late resolution from Owner A must not flash "Saved" on Owner B.
    await act(async () => callA.resolve(true));
    expect(getSavedNotice()).toBeNull();

    // Switch manager while saving: unlocks and suppresses stale notice.
    await setTextarea("Mgr A draft");
    await act(async () => getSaveButton()!.click());
    const callMgrA = calls[1];
    await act(async () => chooseManager("mgr-b"));
    expect(getTextarea()?.disabled).toBe(false);
    expect(getTextarea()?.value).toBe("Initial");
    await act(async () => callMgrA.resolve(true));
    expect(getSavedNotice()).toBeNull();
  });

  it("bounded seeded interleaving property holds across save/reject/double-click/owner/manager switches and unmount", async () => {
    const seeds = [59, 89, 127, 163, 197];
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["mcr-tok-a", "mcr-tok-b"] as const;
    const hits = {
      saveOkLive: 0,
      saveFalseLive: 0,
      saveRejectLive: 0,
      staleSettled: 0,
      doubleClickBlocked: 0,
      ownerSwitch: 0,
      managerSwitch: 0,
      unmountMidSave: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;
      const onSave = makeOnSave();

      await act(async () => setPairedToken(`mcr-init-s${seed}`));
      let curManager: (typeof managers)[number] = managers[0];
      await act(async () => chooseManager(curManager));
      let mounted = true;
      let scopeEpoch = 1;
      let mountToken = 1;
      const storedCtx: Record<string, string> = {
        "mgr-a": "base-a",
        "mgr-b": "base-b",
      };
      const model = {
        draft: storedCtx[curManager],
        saving: false,
        savedNotice: false,
      };

      interface Tracked {
        call: SaveCall;
        scopeEpoch: number;
        mountToken: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) tracked.set(c.id, { call: c, scopeEpoch, mountToken });
        }
      };

      const renderCurrent = async () => {
        await act(async () =>
          root.render(
            <MeetingCompanionRows
              liveExplainer={true}
              liveExplainerContext={storedCtx[curManager]}
              privateAskEnabled={true}
              privateAskMode="direct"
              disabled={false}
              onSave={onSave}
            />,
          ),
        );
      };
      await renderCurrent();

      const assertInvariants = () => {
        const liveCalls = [...tracked.values()].filter(
          (r) => !r.call.settled && mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken,
        );
        expect(liveCalls.length).toBeLessThanOrEqual(1);

        if (!mounted) return;
        expect(getTextarea()?.value).toBe(model.draft);
        expect(getTextarea()?.disabled).toBe(model.saving);
        expect(Boolean(getSavedNotice())).toBe(model.savedNotice);
      };

      for (let step = 0; step < 50; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveCall = pending.find(
          (r) => mounted && r.scopeEpoch === scopeEpoch && r.mountToken === mountToken,
        );
        const staleCalls = pending.filter((r) => r !== liveCall);
        const action = rng.int(100);

        if (!mounted) {
          if (staleCalls.length > 0 && action < 55) {
            const req = rng.pick(staleCalls);
            hits.staleSettled++;
            if (rng.bool(0.5)) await act(async () => req.call.resolve(true));
            else await act(async () => req.call.reject(new Error(`unm-err-${req.call.id}`)));
          } else {
            mounted = true;
            mountToken++;
            scopeEpoch++;
            model.draft = storedCtx[curManager];
            model.saving = false;
            model.savedNotice = false;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 26 && liveCall) {
          const outcome = rng.int(3);
          if (outcome === 0) {
            model.saving = false;
            model.savedNotice = true;
            hits.saveOkLive++;
            await act(async () => liveCall.call.resolve(true));
          } else if (outcome === 1) {
            model.saving = false;
            hits.saveFalseLive++;
            await act(async () => liveCall.call.resolve(false));
          } else {
            model.saving = false;
            hits.saveRejectLive++;
            await act(async () => liveCall.call.reject(new Error(`err-${liveCall.call.id}`)));
          }
        } else if (action < 44 && staleCalls.length > 0) {
          const req = rng.pick(staleCalls);
          hits.staleSettled++;
          if (rng.bool(0.6)) await act(async () => req.call.resolve(true));
          else await act(async () => req.call.reject(new Error(`stale-err-${req.call.id}`)));
        } else if (action < 76 && !model.saving) {
          if (model.draft.trim() === storedCtx[curManager].trim()) {
            const nextText = `draft-${seed}-${step}`;
            model.draft = nextText;
            model.savedNotice = false;
            await setTextarea(nextText);
          } else {
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            model.saving = true;
            model.savedNotice = false;
            await act(async () => {
              getSaveButton()!.click();
              if (doDouble) getSaveButton()!.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleClickBlocked++;
            syncNewCalls();
          }
        } else if (action < 84) {
          const tok = rng.pick(tokens);
          scopeEpoch++;
          model.draft = storedCtx[curManager];
          model.saving = false;
          model.savedNotice = false;
          hits.ownerSwitch++;
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
        } else if (action < 92) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          scopeEpoch++;
          model.draft = storedCtx[curManager];
          model.saving = false;
          model.savedNotice = false;
          hits.managerSwitch++;
          await act(async () => chooseManager(curManager));
          await renderCurrent();
        } else {
          if (liveCall) hits.unmountMidSave++;
          mounted = false;
          model.saving = false;
          model.savedNotice = false;
          await act(async () => root.unmount());
        }
      }

      assertInvariants();
      if (mounted) {
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.saveOkLive).toBeGreaterThan(0);
    expect(hits.saveFalseLive).toBeGreaterThan(0);
    expect(hits.saveRejectLive).toBeGreaterThan(0);
    expect(hits.staleSettled).toBeGreaterThan(0);
    expect(hits.doubleClickBlocked).toBeGreaterThan(0);
    expect(hits.ownerSwitch).toBeGreaterThan(0);
    expect(hits.managerSwitch).toBeGreaterThan(0);
    expect(hits.unmountMidSave).toBeGreaterThan(0);
  });
});
