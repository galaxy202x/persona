// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({
  createManager: vi.fn(),
  renewCode: vi.fn(),
  toasts: [] as { text: string; tone?: string }[],
}));

vi.mock("../lib/managers-admin", async (orig) => {
  const real = await orig<typeof import("../lib/managers-admin")>();
  return {
    ...real,
    createManager: (...args: unknown[]) => mocks.createManager(...args),
    renewCode: (...args: unknown[]) => mocks.renewCode(...args),
  };
});

vi.mock("../ui/atoms", async (orig) => {
  const real = await orig<typeof import("../ui/atoms")>();
  return {
    ...real,
    toast: (text: string, tone?: string) => void mocks.toasts.push({ text, tone }),
  };
});

import { t } from "../i18n";
import type { InstallCode, Manager } from "../lib/managers";
import { createPrng } from "../test/mbt-engine";
import { CodeDialog, NewManager, type ShownCode } from "./ManagerInstall";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => { await Promise.resolve(); });
  }
};

const setInput = (el: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

const expiredShown = (id: string, name: string, fresh = false): ShownCode => ({
  id,
  name,
  fresh,
  code: { code: `OLD-${id}`, expires_at: "2020-01-01T00:00:00Z" },
});

const freshCode = (tag: string): InstallCode => ({
  code: `NEW-${tag}`,
  expires_at: "2099-01-01T00:00:00Z",
});

const makeManager = (id: string, name: string): Manager => ({
  id,
  name,
  online: false,
});

beforeEach(() => {
  mocks.createManager.mockReset();
  mocks.renewCode.mockReset();
  mocks.toasts.length = 0;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("ManagerInstall fencing", () => {
  it("deduplicates synchronous NewManager submits and suppresses stale callbacks/errors across close, reopen, and unmount", async () => {
    const pending: Array<{
      name: string;
      resolve: (v: InstallCode & { manager: Manager }) => void;
      reject: (e: unknown) => void;
    }> = [];
    mocks.createManager.mockImplementation((name: string) => new Promise((resolve, reject) => {
      pending.push({ name, resolve, reject });
    }));

    const onClose = vi.fn();
    const onMade = vi.fn();

    act(() => root.render(<NewManager open onClose={onClose} onMade={onMade} />));
    const input = document.querySelector<HTMLInputElement>("input")!;
    await act(async () => setInput(input, "Alpha"));

    const createBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings-managers.create"),
    )!;
    const form = document.querySelector<HTMLFormElement>("form")!;

    // Synchronous double submit (button click + form submit before re-render) must send only ONE POST.
    act(() => {
      createBtn.click();
      createBtn.click();
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(pending).toHaveLength(1);

    // Close and reopen while Alpha creation is still in flight.
    act(() => root.render(<NewManager open={false} onClose={onClose} onMade={onMade} />));
    act(() => root.render(<NewManager open onClose={onClose} onMade={onMade} />));
    await flush();

    // Late rejection from superseded Alpha create must NOT leak error into reopened empty dialog.
    pending[0]!.reject(new Error("alpha-boom"));
    await flush();
    expect(document.querySelector('[role="alert"]')).toBeNull();
    expect(onMade).not.toHaveBeenCalled();

    // Start a second creation ("Beta"), then close and resolve late: must NOT call onMade.
    const input2 = document.querySelector<HTMLInputElement>("input")!;
    await act(async () => setInput(input2, "Beta"));
    const createBtn2 = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings-managers.create"),
    )!;
    act(() => { createBtn2.click(); });
    expect(pending).toHaveLength(2);

    act(() => root.render(<NewManager open={false} onClose={onClose} onMade={onMade} />));
    await flush();
    pending[1]!.resolve({ ...freshCode("beta"), manager: makeManager("m-beta", "Beta") });
    await flush();
    expect(onMade).not.toHaveBeenCalled();
  });

  it("deduplicates CodeDialog renewCode clicks and fences stale codes and error toasts across manager switches and close", async () => {
    const pending: Array<{
      id: string;
      name: string;
      resolve: (v: { id: string; code: InstallCode }) => void;
      reject: (e: unknown) => void;
    }> = [];
    mocks.renewCode.mockImplementation((id: string, name: string) => new Promise((resolve, reject) => {
      pending.push({ id, name, resolve, reject });
    }));

    const onClose = vi.fn();
    const onCode = vi.fn();

    act(() => root.render(<CodeDialog shown={expiredShown("mgr-a", "Alpha")} onClose={onClose} onCode={onCode} />));
    await flush();

    const renewBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings-managers.new_code"),
    )!;

    // Synchronous double-click on "New installation code" must send only ONE renewCode request.
    act(() => {
      renewBtn.click();
      renewBtn.click();
    });
    expect(pending).toHaveLength(1);

    // Switch CodeDialog to Manager B while Manager A's renewCode is in flight.
    act(() => root.render(<CodeDialog shown={expiredShown("mgr-b", "Beta")} onClose={onClose} onCode={onCode} />));
    await flush();

    // Manager A's renewCode resolves late: must NOT invoke onCode with Manager A's code while viewing Manager B!
    pending[0]!.resolve({ id: "mgr-a", code: freshCode("mgr-a") });
    await flush();
    expect(onCode).not.toHaveBeenCalled();

    // Start renewCode for Manager B, then close dialog and reject late: must NOT toast error after close.
    const renewBtnB = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings-managers.new_code"),
    )!;
    act(() => { renewBtnB.click(); });
    expect(pending).toHaveLength(2);

    act(() => root.render(<CodeDialog shown={null} onClose={onClose} onCode={onCode} />));
    await flush();
    pending[1]!.reject(new Error("beta-renew-failed"));
    await flush();
    expect(mocks.toasts).toHaveLength(0);
    expect(onCode).not.toHaveBeenCalled();
  });

  it("maintains single-flight submits and scope isolation across seeded NewManager and CodeDialog interleavings", async () => {
    const managers = [
      { id: "mgr-a", name: "Alpha" },
      { id: "mgr-b", name: "Beta" },
      { id: "mgr-c", name: "Gamma" },
    ] as const;

    const hits = {
      createDuplicateBlocked: 0,
      renewDuplicateBlocked: 0,
      staleCreateDropped: 0,
      staleRenewDropped: 0,
      staleRenewErrorSuppressed: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6133);
      mocks.toasts.length = 0;

      interface PendingOp {
        kind: "create" | "renew";
        targetId: string;
        epoch: number;
        resolve: (v: unknown) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingOp[] = [];
      let mounted = true;
      let createOpen = true;
      let createEpoch = 1;
      let shown: ShownCode | null = expiredShown(managers[0].id, managers[0].name);
      let prevManagerId = "";
      let codeEpoch = 1;
      const madeEvents: Array<{ epoch: number; id: string }> = [];
      const codeEvents: Array<{ epoch: number; activeId: string; deliveredId: string }> = [];

      mocks.createManager.mockImplementation((name: string) => new Promise((resolve, reject) => {
        pending.push({ kind: "create", targetId: name, epoch: createEpoch, resolve: resolve as (v: unknown) => void, reject });
      }));
      mocks.renewCode.mockImplementation((id: string) => new Promise((resolve, reject) => {
        pending.push({ kind: "renew", targetId: id, epoch: codeEpoch, resolve: resolve as (v: unknown) => void, reject });
      }));

      const renderBoth = () => {
        const activeCreateEpoch = createEpoch;
        const activeCodeEpoch = codeEpoch;
        const activeShownId = shown?.id ?? "";
        act(() => root.render(
          <>
            <NewManager
              open={createOpen}
              onClose={() => {}}
              onMade={(m) => madeEvents.push({ epoch: activeCreateEpoch, id: m.id })}
            />
            <CodeDialog
              shown={shown}
              onClose={() => {}}
              onCode={(_c, id) => codeEvents.push({ epoch: activeCodeEpoch, activeId: activeShownId, deliveredId: id })}
            />
          </>,
        ));
      };

      renderBoth();
      await flush();

      for (let step = 0; step < 26; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.7)) {
            const [op] = pending.splice(rng.int(pending.length), 1);
            const madeBefore = madeEvents.length;
            const codeBefore = codeEvents.length;
            const toastsBefore = mocks.toasts.length;
            if (rng.bool(0.4)) op!.reject(new Error(`unmounted-${op!.targetId}`));
            else if (op!.kind === "create") op!.resolve({ ...freshCode(op!.targetId), manager: makeManager(op!.targetId, op!.targetId) });
            else op!.resolve({ id: op!.targetId, code: freshCode(op!.targetId) });
            await flush();
            expect(madeEvents.length).toBe(madeBefore);
            expect(codeEvents.length).toBe(codeBefore);
            expect(mocks.toasts.length).toBe(toastsBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.appendChild(host);
            root = createRoot(host);
            mounted = true;
            createOpen = true;
            createEpoch += 1;
            codeEpoch += 1;
            shown = expiredShown(rng.pick(managers).id, "Remounted");
            renderBoth();
            await flush();
          }
          continue;
        }

        if (roll < 16) {
          // Toggle NewManager open/closed.
          createOpen = !createOpen;
          createEpoch += 1;
          renderBoth();
          await flush();
        } else if (roll < 34) {
          // Switch CodeDialog to a different manager or close it (including ABA switches).
          if (shown && rng.bool(0.25)) {
            prevManagerId = shown.id;
            shown = null;
          } else {
            const others = managers.filter((m) => m.id !== shown?.id);
            const pick = prevManagerId && prevManagerId !== shown?.id && rng.bool(0.45)
              ? managers.find((m) => m.id === prevManagerId)!
              : rng.pick(others);
            if (shown && pick.id === prevManagerId) hits.abaSwitch += 1;
            if (shown) prevManagerId = shown.id;
            shown = expiredShown(pick.id, pick.name);
          }
          codeEpoch += 1;
          renderBoth();
          await flush();
        } else if (roll < 40) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          createEpoch += 1;
          codeEpoch += 1;
        } else if (roll < 58 && createOpen) {
          // Attempt synchronous double-submit on NewManager.
          const input = document.querySelector<HTMLInputElement>("input");
          if (input && !input.disabled) {
            await act(async () => setInput(input, `Mgr-${seed}-${step}`));
            const btnNow = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
              (b) => b.textContent?.trim() === t("settings-managers.create"),
            );
            if (btnNow && !btnNow.disabled) {
              const before = pending.filter((p) => p.kind === "create").length;
              act(() => {
                btnNow.click();
                btnNow.click();
              });
              const after = pending.filter((p) => p.kind === "create").length;
              expect(after - before).toBeLessThanOrEqual(1);
              if (after - before === 1) hits.createDuplicateBlocked += 1;
              await flush();
            }
          }
        } else if (roll < 76 && shown) {
          // Attempt synchronous double-click on CodeDialog renew button.
          const renewBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
            (b) => b.textContent?.trim() === t("settings-managers.new_code"),
          );
          if (renewBtn && !renewBtn.disabled) {
            const before = pending.filter((p) => p.kind === "renew").length;
            act(() => {
              renewBtn.click();
              renewBtn.click();
            });
            const after = pending.filter((p) => p.kind === "renew").length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.renewDuplicateBlocked += 1;
            await flush();
          }
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) =>
            p.kind === "create" ? (!createOpen || p.epoch !== createEpoch) : (!shown || p.epoch !== codeEpoch),
          );
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(pending.length);
          const [op] = pending.splice(idx, 1);
          const isStale = op!.kind === "create"
            ? (!createOpen || op!.epoch !== createEpoch)
            : (!shown || op!.epoch !== codeEpoch);
          const fail = rng.bool(0.4);
          const madeBefore = madeEvents.length;
          const codeBefore = codeEvents.length;
          const toastsBefore = mocks.toasts.length;

          if (fail) {
            op!.reject(new Error(`err-${op!.targetId}`));
          } else if (op!.kind === "create") {
            op!.resolve({ ...freshCode(op!.targetId), manager: makeManager(op!.targetId, op!.targetId) });
          } else {
            op!.resolve({ id: op!.targetId, code: freshCode(op!.targetId) });
          }
          await flush();

          if (isStale) {
            expect(madeEvents.length).toBe(madeBefore);
            expect(codeEvents.length).toBe(codeBefore);
            expect(mocks.toasts.length).toBe(toastsBefore);
            if (op!.kind === "create") hits.staleCreateDropped += 1;
            else {
              hits.staleRenewDropped += 1;
              if (fail) hits.staleRenewErrorSuppressed += 1;
            }
          } else if (!fail && op!.kind === "renew") {
            expect(codeEvents[codeEvents.length - 1]?.deliveredId).toBe(shown?.id);
          }
        }
      }

      if (mounted) {
        act(() => root.unmount());
        host.remove();
      }
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
    }

    expect(hits.createDuplicateBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.renewDuplicateBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.staleCreateDropped).toBeGreaterThanOrEqual(3);
    expect(hits.staleRenewDropped).toBeGreaterThanOrEqual(3);
    expect(hits.staleRenewErrorSuppressed).toBeGreaterThanOrEqual(2);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
