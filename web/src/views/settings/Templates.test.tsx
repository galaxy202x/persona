// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const toastMock = vi.hoisted(() => vi.fn());
const planTemplateMock = vi.hoisted(() => vi.fn());
const applyTemplateMock = vi.hoisted(() => vi.fn());

vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: toastMock,
}));
vi.mock("../../lib/templates", async (original) => {
  const actual = await original<typeof import("../../lib/templates")>();
  return {
    ...actual,
    planTemplate: planTemplateMock,
    applyTemplate: applyTemplateMock,
  };
});

import { createPrng } from "../../test/mbt-engine";
import type { PersonaTemplate, TemplateItem } from "../../lib/templates";
import { TemplatesGroup } from "./Templates";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const deferred = <T,>() => {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
};

const clickSync = (el: HTMLElement) => {
  el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
};

const dialog = () => document.body.querySelector<HTMLElement>('[role="dialog"]');
const changeItem = (label: string, status: TemplateItem["status"] = "change"): TemplateItem => ({
  part: "browser",
  label,
  detail: `${label}-detail`,
  status,
});

beforeEach(() => {
  localStorage.clear();
  toastMock.mockClear();
  planTemplateMock.mockReset();
  applyTemplateMock.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const openUseButtons = () =>
  [...host.querySelectorAll<HTMLButtonElement>("[data-settings-row^='template-'] button")]
    .filter((b) => !b.closest("[data-settings-row='template-import']"))
    .filter((_, idx) => idx % 2 === 1); // [Share, Use] pairs per built-in row

const footerButtons = () => {
  const btns = [...(dialog()?.querySelectorAll<HTMLButtonElement>("button") ?? [])];
  // Dialog may include a header close IconButton (aria-label only, empty text); footer buttons have visible text.
  return btns.filter((b) => (b.textContent?.trim() ?? "") !== "");
};

const CUSTOM_JSON = JSON.stringify({
  persona_template: 1,
  id: "custom-compact",
  name: "Custom Compact",
  browser: { phone_nav: "tabs" },
});

const setInput = (el: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

const openTemplateByIndex = async (idx: number) => {
  if (idx === 0) {
    await act(async () => openUseButtons()[0]!.click());
  } else {
    const importRow = host.querySelector("[data-settings-row='template-import']")!;
    const field = importRow.querySelector<HTMLInputElement>("input")!;
    const previewBtn = importRow.querySelector<HTMLButtonElement>("button")!;
    await act(async () => setInput(field, CUSTOM_JSON));
    await act(async () => previewBtn.click());
  }
  await flush();
};

describe("TemplatesGroup concurrency and epoch fencing", () => {
  it("blocks ABA stale preview overwrites, duplicate applies, mid-apply close, and handles apply rejection/unmount", async () => {
    const plan1 = deferred<TemplateItem[]>();
    const plan2 = deferred<TemplateItem[]>();
    const applyGate1 = deferred<TemplateItem[]>();
    const applyGate2 = deferred<TemplateItem[]>();
    let planCall = 0;
    let applyCall = 0;

    planTemplateMock.mockImplementation(() => {
      planCall++;
      return planCall === 1 ? plan1.promise : plan2.promise;
    });
    applyTemplateMock.mockImplementation(() => {
      applyCall++;
      return applyCall === 1 ? applyGate1.promise : applyGate2.promise;
    });

    await act(async () => root.render(<TemplatesGroup />));
    await flush();

    // 1. ABA reopen of the SAME built-in template: stale plan1 must NOT overwrite plan2.
    const useA = openUseButtons()[0]!;
    await act(async () => useA.click());
    await flush();
    expect(dialog()).not.toBeNull();
    // Cancel while plan1 is still pending, then reopen the exact same built-in template.
    await act(async () => footerButtons()[0]!.click());
    await act(async () => useA.click());
    await flush();
    expect(planCall).toBe(2);

    // Resolve stale plan1: dialog must STILL be waiting on plan2 (no plan1 item rendered, Apply still disabled).
    await act(async () => plan1.resolve([changeItem("STALE-PLAN-1")]));
    await flush();
    expect(dialog()!.textContent).not.toContain("STALE-PLAN-1");

    // Resolve current plan2: now plan2 renders and Apply enables.
    await act(async () => plan2.resolve([changeItem("CURRENT-PLAN-2")]));
    await flush();
    expect(dialog()!.textContent).toContain("CURRENT-PLAN-2");

    // 2. Synchronous double-click on Apply + Cancel in the same tick: only 1 applyTemplate call and dialog stays open.
    const [cancelBtn, applyBtn] = footerButtons();
    await act(async () => {
      clickSync(applyBtn!);
      clickSync(applyBtn!);
      clickSync(cancelBtn!);
    });
    expect(applyCall).toBe(1);
    expect(dialog()).not.toBeNull();

    // 3. Reject apply1 unexpectedly: busy must clear and an alert error must be rendered (not permanently stuck).
    await act(async () => applyGate1.reject(new Error("boom applying")));
    await flush();
    expect(dialog()!.querySelector('[role="alert"]')?.textContent).toContain("boom applying");
    const retryApplyBtn = footerButtons()[1]!;
    expect(retryApplyBtn.disabled).toBe(false);

    // 4. Start apply2, unmount while in flight, resolve apply2: must NOT emit stale toast.
    toastMock.mockClear();
    await act(async () => clickSync(retryApplyBtn));
    expect(applyCall).toBe(2);
    act(() => root.unmount());
    await act(async () => applyGate2.resolve([changeItem("APPLIED-2", "applied")]));
    await flush();
    expect(toastMock).not.toHaveBeenCalled();
  });

  it("preserves preview epoch ordering, single-flight apply, and unmount safety across seeded interleavings", async () => {
    const hits = {
      abaPreviewBlocked: 0,
      crossTemplatePreviewBlocked: 0,
      duplicateApplyBlocked: 0,
      closeBlockedDuringApply: 0,
      applyFailedRecovered: 0,
      applySucceeded: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6823);

      interface PendingOp {
        kind: "plan" | "apply";
        templateId: string;
        epoch: number;
        marker: string;
        resolve: (items: TemplateItem[]) => void;
        reject: (err: unknown) => void;
      }

      const pending: PendingOp[] = [];
      let mounted = true;
      let openTemplateIdx: number | null = null;
      let prevTemplateIdx: number | null = null;
      let dialogEpoch = 0;
      let applyInFlight = false;
      let applyCalls = 0;
      let opCounter = 0;

      planTemplateMock.mockImplementation((tpl: PersonaTemplate) => {
        const marker = `PLAN-${tpl.id}-${++opCounter}`;
        return new Promise<TemplateItem[]>((resolve, reject) => {
          pending.push({ kind: "plan", templateId: tpl.id, epoch: dialogEpoch, marker, resolve, reject });
        });
      });
      applyTemplateMock.mockImplementation((tpl: PersonaTemplate) => {
        applyCalls++;
        const marker = `APPLY-${tpl.id}-${++opCounter}`;
        return new Promise<TemplateItem[]>((resolve, reject) => {
          pending.push({ kind: "apply", templateId: tpl.id, epoch: dialogEpoch, marker, resolve, reject });
        });
      });

      await act(async () => root.render(<TemplatesGroup />));
      await flush();
      const totalTemplates = 2;

      const settle = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const fail = rng.bool(0.3);
        toastMock.mockClear();

        if (item.kind === "plan") {
          const stale = !mounted || openTemplateIdx === null || item.epoch !== dialogEpoch;
          await act(async () => {
            if (fail) item.reject(new Error(`err-${item.marker}`));
            else item.resolve([changeItem(item.marker, "change")]);
          });
          await flush();
          if (!mounted) {
            hits.unmountSettledSafely++;
          } else if (stale && dialog()) {
            expect(dialog()!.textContent, `seed=${seed}: stale ${item.marker} leaked into dialog`).not.toContain(item.marker);
            if (prevTemplateIdx === openTemplateIdx) hits.abaPreviewBlocked++;
            else hits.crossTemplatePreviewBlocked++;
          }
        } else {
          applyInFlight = false;
          await act(async () => {
            if (fail) item.reject(new Error(`err-${item.marker}`));
            else item.resolve([changeItem(item.marker, "applied")]);
          });
          await flush();
          if (!mounted) {
            expect(toastMock, `seed=${seed}: unmounted apply emitted toast`).not.toHaveBeenCalled();
            hits.unmountSettledSafely++;
          } else if (fail) {
            expect(dialog()!.querySelector('[role="alert"]')?.textContent).toContain(`err-${item.marker}`);
            hits.applyFailedRecovered++;
          } else {
            expect(dialog()!.textContent).toContain(item.marker);
            expect(toastMock).toHaveBeenCalledTimes(1);
            hits.applySucceeded++;
          }
        }
      };

      for (let step = 0; step < 20; step++) {
        if (seed % 2 === 0 && step >= 10 && pending.length > 0) break;
        const roll = rng.next();

        if (openTemplateIdx === null) {
          const pickIdx: number = prevTemplateIdx !== null && rng.bool(0.5) ? prevTemplateIdx : rng.int(totalTemplates);
          dialogEpoch++;
          openTemplateIdx = pickIdx;
          await openTemplateByIndex(pickIdx);
        } else if (!applyInFlight) {
          const btns = footerButtons();
          const cancelBtn = btns[0]!;
          const applyBtn = btns[1];
          const canApply = Boolean(applyBtn && !applyBtn.disabled);

          if (canApply && roll < 0.7) {
            const before = applyCalls;
            applyInFlight = true;
            await act(async () => {
              clickSync(applyBtn!);
              clickSync(applyBtn!);
              clickSync(cancelBtn);
            });
            expect(applyCalls).toBe(before + 1);
            expect(dialog()).not.toBeNull();
            hits.duplicateApplyBlocked++;
            hits.closeBlockedDuringApply++;
          } else if (roll < 0.45 || (!canApply && pending.length === 0)) {
            // Close and reopen (either ABA same template or different template)
            prevTemplateIdx = openTemplateIdx;
            await act(async () => cancelBtn.click());
            openTemplateIdx = null;
            dialogEpoch++;
            if (rng.bool(0.75)) {
              const nextIdx: number = rng.bool(0.5) ? prevTemplateIdx : (prevTemplateIdx + 1) % totalTemplates;
              dialogEpoch++;
              openTemplateIdx = nextIdx;
              await openTemplateByIndex(nextIdx);
            }
          } else if (pending.length > 0) {
            const staleIdx = pending.findIndex((p) => p.kind === "plan" && p.epoch !== dialogEpoch);
            await settle(staleIdx >= 0 && rng.bool(0.7) ? staleIdx : rng.int(pending.length));
          }
        } else if (pending.length > 0) {
          await settle(rng.int(pending.length));
        }
      }

      if (pending.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (pending.length > 0) await settle(0);
      } else {
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.abaPreviewBlocked + hits.crossTemplatePreviewBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateApplyBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.closeBlockedDuringApply).toBeGreaterThanOrEqual(6);
    expect(hits.applyFailedRecovered).toBeGreaterThanOrEqual(2);
    expect(hits.applySucceeded).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(4);
  });
});
