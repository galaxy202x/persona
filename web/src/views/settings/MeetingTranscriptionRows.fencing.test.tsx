// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { credentialOwner, setPairedToken, setToken } from "../../lib/api";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { MeetingGlossaryRow } from "./MeetingTranscriptionRows";

interface SaveCall {
  id: number;
  terms: string[];
  owner: string;
  settled: boolean;
  resolve: (ok: boolean) => void;
  reject: (e: Error) => void;
}

const calls: SaveCall[] = [];
let nextCallId = 1;

const makeOnSave = () =>
  vi.fn((terms: string[]) =>
    new Promise<boolean>((resolve, reject) => {
      const entry: SaveCall = {
        id: nextCallId++,
        terms,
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

const editButton = () => host.querySelector<HTMLButtonElement>('[data-testid="meeting-glossary-edit"]');
const saveButton = () => document.querySelector<HTMLButtonElement>('[data-testid="meeting-glossary-save"]');
const cancelButton = () =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].find(
    (b) => b.textContent?.trim() === t("settings-assistantsettings.meeting_glossary_cancel"),
  ) ?? null;
const termList = () => document.querySelector<HTMLUListElement>('[data-testid="meeting-glossary-terms"]');
const termInput = () => document.querySelector<HTMLInputElement>('[data-testid="meeting-glossary-input"]');

beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  calls.length = 0;
  nextCallId = 1;
  resetManagerChoice();
  setToken("mtg-init");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  await initI18n("zh-Hans");
});

describe("MeetingGlossaryRow fencing", () => {
  it("blocks same-tick double-save, recovers from rejection without wedging, and prevents close during in-flight save", async () => {
    await act(async () => setToken("mtg-owner-a"));
    chooseManager("mgr-a");
    const onSave = makeOnSave();

    await act(async () => root.render(<MeetingGlossaryRow terms={["Persona"]} disabled={false} onSave={onSave} />));
    await act(async () => editButton()!.click());
    expect(termList()).not.toBeNull();

    // Same-tick double-click on Save must invoke onSave only once.
    await act(async () => {
      saveButton()!.click();
      saveButton()!.click();
    });
    expect(calls).toHaveLength(1);
    expect(cancelButton()?.disabled).toBe(true);
    expect(termInput()?.disabled).toBe(true);

    // Clicking Cancel while saving must not close the dialog.
    await act(async () => cancelButton()!.click());
    expect(termList()).not.toBeNull();

    // Rejecting onSave must recover saving state instead of permanently wedging the dialog.
    await act(async () => calls[0].reject(new Error("network")));
    expect(termList()).not.toBeNull();
    expect(cancelButton()?.disabled).toBe(false);

    // Retry save must now be admitted and close the dialog on ok=true.
    await act(async () => saveButton()!.click());
    expect(calls).toHaveLength(2);
    await act(async () => calls[1].resolve(true));
    expect(termList()).toBeNull();
  });

  it("closes stale editor and fences late save settlement across credential-owner and manager switches", async () => {
    await act(async () => setToken("mtg-owner-a"));
    chooseManager("mgr-a");
    const onSave = makeOnSave();

    await act(async () => root.render(<MeetingGlossaryRow terms={["Alpha"]} disabled={false} onSave={onSave} />));
    await act(async () => editButton()!.click());
    await act(async () => saveButton()!.click());
    const callA = calls[0];

    // Switch credential owner while callA is in flight: dialog must close and unlock admission.
    await act(async () => setPairedToken("mtg-owner-b"));
    expect(termList()).toBeNull();

    // Open a new dialog under Owner B.
    await act(async () => editButton()!.click());
    expect(termList()).not.toBeNull();

    // Late ok=true from Owner A's callA must NOT close Owner B's newly opened dialog.
    await act(async () => callA.resolve(true));
    expect(termList()).not.toBeNull();

    // Switch chosen manager to mgr-b: dialog must close immediately.
    await act(async () => chooseManager("mgr-b"));
    expect(termList()).toBeNull();
  });

  it("bounded seeded interleaving property holds across save/reject/double-click/owner/manager switches and unmount", async () => {
    const seeds = [53, 83, 113, 151, 191];
    const managers = ["mgr-a", "mgr-b"] as const;
    const tokens = ["mtg-tok-a", "mtg-tok-b"] as const;
    const hits = {
      saveOkLive: 0,
      saveFalseLive: 0,
      saveRejectLive: 0,
      staleSettled: 0,
      doubleClickBlocked: 0,
      ownerSwitch: 0,
      managerSwitch: 0,
      cancelBlockedWhileSaving: 0,
      unmountMidSave: 0,
    };

    for (const seed of seeds) {
      const rng = createPrng(seed);
      calls.length = 0;
      nextCallId = 1;
      const onSave = makeOnSave();

      await act(async () => setPairedToken(`mtg-init-s${seed}`));
      let curManager: (typeof managers)[number] = managers[0];
      await act(async () => chooseManager(curManager));
      let mounted = true;
      let scopeEpoch = 1;
      let dialogEpoch = 0;
      let mountToken = 1;
      const model = {
        open: false,
        saving: false,
      };

      interface Tracked {
        call: SaveCall;
        scopeEpoch: number;
        dialogEpoch: number;
        mountToken: number;
      }
      const tracked = new Map<number, Tracked>();
      const syncNewCalls = () => {
        for (const c of calls) {
          if (!tracked.has(c.id)) tracked.set(c.id, { call: c, scopeEpoch, dialogEpoch, mountToken });
        }
      };

      const renderCurrent = async () => {
        await act(async () => root.render(<MeetingGlossaryRow terms={["Term1"]} disabled={false} onSave={onSave} />));
      };
      await renderCurrent();

      const assertInvariants = () => {
        const liveCalls = [...tracked.values()].filter(
          (r) => !r.call.settled && mounted && r.scopeEpoch === scopeEpoch && r.dialogEpoch === dialogEpoch && r.mountToken === mountToken,
        );
        expect(liveCalls.length).toBeLessThanOrEqual(1);

        if (!mounted) return;
        expect(Boolean(termList())).toBe(model.open);
        if (model.open) {
          expect(cancelButton()?.disabled).toBe(model.saving);
          expect(termInput()?.disabled).toBe(model.saving);
        }
      };

      for (let step = 0; step < 52; step++) {
        assertInvariants();
        const pending = [...tracked.values()].filter((r) => !r.call.settled);
        const liveCall = pending.find(
          (r) => mounted && r.scopeEpoch === scopeEpoch && r.dialogEpoch === dialogEpoch && r.mountToken === mountToken,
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
            model.open = false;
            model.saving = false;
            root = createRoot(host);
            await renderCurrent();
          }
          continue;
        }

        if (action < 26 && liveCall) {
          const outcome = rng.int(3);
          if (outcome === 0) {
            model.saving = false;
            model.open = false;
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
        } else if (action < 62 && !model.open) {
          model.open = true;
          dialogEpoch++;
          await act(async () => editButton()!.click());
        } else if (action < 78 && model.open && !model.saving) {
          if (rng.bool(0.75)) {
            const before = calls.length;
            const doDouble = rng.bool(0.45);
            model.saving = true;
            await act(async () => {
              saveButton()!.click();
              if (doDouble) saveButton()!.click();
            });
            expect(calls.length - before).toBe(1);
            if (doDouble) hits.doubleClickBlocked++;
            syncNewCalls();
          } else {
            model.open = false;
            dialogEpoch++;
            await act(async () => cancelButton()!.click());
          }
        } else if (action < 83 && model.open && model.saving) {
          hits.cancelBlockedWhileSaving++;
          await act(async () => cancelButton()!.click());
        } else if (action < 89) {
          const tok = rng.pick(tokens);
          scopeEpoch++;
          dialogEpoch++;
          model.open = false;
          model.saving = false;
          hits.ownerSwitch++;
          await act(async () => setPairedToken(`${tok}-s${seed}-${step}`));
        } else if (action < 95) {
          curManager = curManager === managers[0] ? managers[1] : managers[0];
          scopeEpoch++;
          dialogEpoch++;
          model.open = false;
          model.saving = false;
          hits.managerSwitch++;
          await act(async () => chooseManager(curManager));
        } else {
          if (liveCall) hits.unmountMidSave++;
          mounted = false;
          model.open = false;
          model.saving = false;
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
    expect(hits.cancelBlockedWhileSaving).toBeGreaterThan(0);
    expect(hits.unmountMidSave).toBeGreaterThan(0);
  });
});
