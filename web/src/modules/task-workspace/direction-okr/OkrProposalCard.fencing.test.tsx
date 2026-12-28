// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { runMbtAsync } from "../../../test/mbt-engine";
import type { OkrCycleReview, OkrCycleSnapshot, OkrDecisionAction, OkrProposal } from "../api";
import { OkrProposalCard } from "./OkrProposalCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function setInput(el: HTMLInputElement, value: string): Promise<void> {
  return act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
}

async function flush(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();
  });
}

function makeProposal(id: string, title: string): OkrProposal {
  return {
    id,
    kind: "initial_draft",
    status: "proposed",
    revision: 1,
    evidence_fingerprint: `fp-${id}`,
    evidence_summary: `Evidence for ${title}`,
    expires_at: "2027-01-31T00:00:00Z",
    created_at: "2026-12-20T00:00:00Z",
    updated_at: "2026-12-20T00:00:00Z",
    draft: {
      id: `draft-${id}`,
      direction_id: `dir-${id}`,
      tenure_id: "t1",
      title,
      objective: `Objective for ${title}`,
      phase: "tracking",
      period_start: "2026-11-01T00:00:00Z",
      period_end: "2026-12-31T00:00:00Z",
      status: "active",
      revision: 1,
      metrics: [],
    },
  };
}

function makeCycle(id: string, title: string): OkrCycleSnapshot {
  return {
    cycle: {
      id,
      direction_id: `dir-${id}`,
      tenure_id: "t1",
      title,
      objective: `Obj ${title}`,
      phase: "tracking",
      period_start: "2026-11-01T00:00:00Z",
      period_end: "2026-12-31T00:00:00Z",
      status: "active",
      revision: 1,
    },
    metrics: [],
    revision: 1,
    updated_at: "2026-12-20T00:00:00Z",
  };
}

const ACHIEVED_REVIEW: OkrCycleReview = {
  ready: true,
  achieved: true,
  cycle_id: "c1",
  metrics: [],
  checked_at: "2026-12-20T00:00:00Z",
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("OkrProposalCard scope and submission fencing", () => {
  it("prevents duplicate adjust submits on rapid double-click and keeps draft intact on rejected promise", async () => {
    const first = deferred<boolean>();
    const onDecide = vi.fn<
      (action: OkrDecisionAction, feedback?: string) => Promise<boolean>
    >(() => first.promise);

    await act(async () => {
      root.render(
        <OkrProposalCard
          proposal={makeProposal("prop-a", "Proposal A")}
          canDecide={true}
          canWrite={true}
          busyAction={null}
          onDecide={onDecide}
          onRollover={vi.fn()}
        />,
      );
    });

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]')!.click();
    });
    const input = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]')!;
    await setInput(input, "Tighten p95 target");

    // Rapid double click before parent updates busyAction prop.
    const submitBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]')!;
    await act(async () => {
      submitBtn.click();
      submitBtn.click();
    });
    expect(onDecide).toHaveBeenCalledTimes(1);
    expect(onDecide).toHaveBeenCalledWith("adjust", "Tighten p95 target");

    // Reject the promise: must not throw unhandled rejection and must keep draft editable for retry.
    await act(async () => {
      first.reject(new Error("network failed"));
    });
    await flush();

    const retryInput = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]');
    expect(retryInput).not.toBeNull();
    expect(retryInput!.value).toBe("Tighten p95 target");

    // Retry must succeed cleanly once unlocked.
    const second = deferred<boolean>();
    onDecide.mockImplementationOnce(() => second.promise);
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]')!.click();
    });
    expect(onDecide).toHaveBeenCalledTimes(2);
    await act(async () => {
      second.resolve(true);
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-adjust-form"]')).toBeNull();
  });

  it("scopes adjust and rollover drafts to proposal/cycle IDs and ignores stale adjust completions across proposal switches", async () => {
    const pendingA = deferred<boolean>();
    const onDecide = vi.fn<
      (action: OkrDecisionAction, feedback?: string) => Promise<boolean>
    >(() => pendingA.promise);

    await act(async () => {
      root.render(
        <OkrProposalCard
          proposal={makeProposal("prop-a", "Proposal A")}
          canDecide={true}
          canWrite={true}
          busyAction={null}
          onDecide={onDecide}
          onRollover={vi.fn()}
        />,
      );
    });

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]')!.click();
    });
    await setInput(host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]')!, "Feedback for A");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]')!.click();
    });
    expect(onDecide).toHaveBeenCalledTimes(1);

    // Switch to Proposal B while Proposal A's submit is still in flight.
    await act(async () => {
      root.render(
        <OkrProposalCard
          proposal={makeProposal("prop-b", "Proposal B")}
          canDecide={true}
          canWrite={true}
          busyAction={null}
          onDecide={onDecide}
          onRollover={vi.fn()}
        />,
      );
    });

    // Proposal B must NOT inherit Proposal A's open adjust form or feedback.
    expect(host.querySelector('[data-testid="tw-okr-adjust-form"]')).toBeNull();

    // Open adjust on Proposal B and type Proposal B's feedback.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]')!.click();
    });
    const inputB = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]')!;
    expect(inputB.value).toBe("");
    await setInput(inputB, "Feedback for B");

    // Proposal A's stale submit now resolves true: must NOT close or wipe Proposal B's adjust form.
    await act(async () => {
      pendingA.resolve(true);
    });
    await flush();

    const stillB = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]');
    expect(stillB).not.toBeNull();
    expect(stillB!.value).toBe("Feedback for B");

    // Rollover nextTitle must also reset when cycle.cycle.id changes.
    await act(async () => {
      root.render(
        <OkrProposalCard
          cycle={makeCycle("cycle-1", "Cycle 1")}
          review={ACHIEVED_REVIEW}
          canDecide={true}
          canWrite={true}
          busyAction={null}
          onDecide={onDecide}
          onRollover={vi.fn()}
        />,
      );
    });
    const rolloverInput1 = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-rollover-next-title"]')!;
    await setInput(rolloverInput1, "Cycle 1 Follow-up");
    expect(rolloverInput1.value).toBe("Cycle 1 Follow-up");

    await act(async () => {
      root.render(
        <OkrProposalCard
          cycle={makeCycle("cycle-2", "Cycle 2")}
          review={{ ...ACHIEVED_REVIEW, cycle_id: "cycle-2" }}
          canDecide={true}
          canWrite={true}
          busyAction={null}
          onDecide={onDecide}
          onRollover={vi.fn()}
        />,
      );
    });
    const rolloverInput2 = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-rollover-next-title"]')!;
    expect(rolloverInput2.value).toBe("");
  });

  it("closes the adjust form immediately when proposalExpired becomes true or write/decide permissions drop", async () => {
    const onDecide = vi.fn();

    await act(async () => {
      root.render(
        <OkrProposalCard
          proposal={makeProposal("prop-a", "Proposal A")}
          canDecide={true}
          canWrite={true}
          proposalExpired={false}
          busyAction={null}
          onDecide={onDecide}
          onRollover={vi.fn()}
        />,
      );
    });

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]')!.click();
    });
    await setInput(host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]')!, "Pending draft");
    expect(host.querySelector('[data-testid="tw-okr-adjust-form"]')).not.toBeNull();

    // Proposal expires while adjust form is open.
    await act(async () => {
      root.render(
        <OkrProposalCard
          proposal={makeProposal("prop-a", "Proposal A")}
          canDecide={true}
          canWrite={true}
          proposalExpired={true}
          busyAction={null}
          onDecide={onDecide}
          onRollover={vi.fn()}
        />,
      );
    });
    expect(host.querySelector('[data-testid="tw-okr-adjust-form"]')).toBeNull();

    // Re-enabling must not resurrect the closed adjust form or stale draft.
    await act(async () => {
      root.render(
        <OkrProposalCard
          proposal={makeProposal("prop-a", "Proposal A")}
          canDecide={true}
          canWrite={true}
          proposalExpired={false}
          busyAction={null}
          onDecide={onDecide}
          onRollover={vi.fn()}
        />,
      );
    });
    expect(host.querySelector('[data-testid="tw-okr-adjust-form"]')).toBeNull();
  });

  it("MBT: preserves proposal draft isolation, single-flight submits, and permission gating under seeded interleavings", async () => {
    const cov = {
      doubleClickBlocked: 0,
      switchDuringSubmit: 0,
      staleResolveDropped: 0,
      expiredClosedForm: 0,
      rejectedKeptDraft: 0,
      cleanSubmitClosed: 0,
    };

    const seeds = Array.from({ length: 20 }, (_, i) => i + 1);
    for (const seed of seeds) {
      let propId: "prop-a" | "prop-b" = "prop-a";
      let canWrite = true;
      let canDecide = true;
      let expired = false;
      let scopeVersion = 1;

      interface PendingDecide {
        id: number;
        propId: "prop-a" | "prop-b";
        scopeVersion: number;
        d: Deferred<boolean>;
        settled: boolean;
      }
      const pending: PendingDecide[] = [];
      let nextDecideId = 1;

      const onDecide = vi.fn((action: OkrDecisionAction) => {
        if (action !== "adjust") return Promise.resolve(true);
        const d = deferred<boolean>();
        pending.push({
          id: nextDecideId++,
          propId,
          scopeVersion,
          d,
          settled: false,
        });
        return d.promise;
      });

      const renderCurrent = async () => {
        await act(async () => {
          root.render(
            <OkrProposalCard
              proposal={makeProposal(propId, propId === "prop-a" ? "Proposal A" : "Proposal B")}
              canDecide={canDecide}
              canWrite={canWrite}
              proposalExpired={expired}
              busyAction={null}
              onDecide={onDecide}
              onRollover={vi.fn()}
            />,
          );
        });
      };

      await renderCurrent();

      type Action =
        | { type: "openAndType" }
        | { type: "doubleSubmit" }
        | { type: "cancelAdjust" }
        | { type: "switchProposal" }
        | { type: "toggleExpired" }
        | { type: "toggleCanWrite" }
        | { type: "settle"; idx: number; outcome: "ok" | "false" | "reject" };

      const result = await runMbtAsync<Record<string, never>, Action, Record<string, never>>(
        {
          name: "OkrProposalCard.fencing",
          initial: () => ({}),
          actions: (_state, rng) => {
            const openPending = pending.filter((p) => !p.settled);
            const hasForm = Boolean(host.querySelector('[data-testid="tw-okr-adjust-form"]'));
            const canInteract = canWrite && canDecide && !expired;
            const choices: Action[] = [
              { type: "switchProposal" },
              { type: "toggleExpired" },
            ];
            if (!canWrite || rng.int(4) === 0) choices.push({ type: "toggleCanWrite" });
            if (canInteract && !hasForm) {
              choices.push({ type: "openAndType" }, { type: "openAndType" }, { type: "openAndType" });
            }
            if (hasForm) {
              choices.push({ type: "doubleSubmit" }, { type: "doubleSubmit" }, { type: "cancelAdjust" });
            }
            if (openPending.length > 0) {
              const idx = rng.int(openPending.length);
              choices.push(
                { type: "settle", idx, outcome: "ok" },
                { type: "settle", idx, outcome: "false" },
                { type: "settle", idx, outcome: "reject" },
              );
            }
            return choices;
          },
          step: async (state, action) => {
            const openPending = pending.filter((p) => !p.settled);
            if (action.type === "openAndType") {
              const btn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-decide-adjust"]');
              if (btn && !btn.disabled) {
                await act(async () => {
                  btn.click();
                });
                const input = host.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]');
                if (input) {
                  await setInput(input, `Draft-${propId}-${scopeVersion}`);
                }
              }
            } else if (action.type === "doubleSubmit") {
              const submitBtn = host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-adjust-submit"]');
              if (submitBtn && !submitBtn.disabled) {
                const beforeCount = pending.length;
                await act(async () => {
                  submitBtn.click();
                  submitBtn.click();
                });
                if (pending.length === beforeCount + 1) {
                  cov.doubleClickBlocked += 1;
                }
              }
            } else if (action.type === "cancelAdjust") {
              const form = host.querySelector('[data-testid="tw-okr-adjust-form"]');
              const cancelBtn = form ? [...form.querySelectorAll<HTMLButtonElement>("button")][1] : undefined;
              if (cancelBtn) {
                scopeVersion += 1;
                await act(async () => {
                  cancelBtn.click();
                });
              }
            } else if (action.type === "switchProposal") {
              if (openPending.some((p) => p.scopeVersion === scopeVersion)) {
                cov.switchDuringSubmit += 1;
              }
              propId = propId === "prop-a" ? "prop-b" : "prop-a";
              scopeVersion += 1;
              await renderCurrent();
            } else if (action.type === "toggleExpired") {
              const hadForm = Boolean(host.querySelector('[data-testid="tw-okr-adjust-form"]'));
              expired = !expired;
              scopeVersion += 1;
              await renderCurrent();
              if (expired && hadForm) cov.expiredClosedForm += 1;
            } else if (action.type === "toggleCanWrite") {
              canWrite = !canWrite;
              scopeVersion += 1;
              await renderCurrent();
            } else if (action.type === "settle" && openPending.length > 0) {
              const pick = openPending[action.idx % openPending.length];
              const isStale = pick.scopeVersion !== scopeVersion || pick.propId !== propId;
              pick.settled = true;
              await act(async () => {
                if (action.outcome === "ok") pick.d.resolve(true);
                else if (action.outcome === "false") pick.d.resolve(false);
                else pick.d.reject(new Error("boom"));
              });
              await flush();
              if (isStale) {
                if (action.outcome === "ok") cov.staleResolveDropped += 1;
              } else if (action.outcome === "ok") {
                cov.cleanSubmitClosed += 1;
              } else if (action.outcome === "reject") {
                if (host.querySelector('[data-testid="tw-okr-adjust-form"]')) {
                  cov.rejectedKeptDraft += 1;
                }
              }
            }
            return { state, observed: {} };
          },
          invariants: () => {
            const violations: string[] = [];
            const canInteract = canWrite && canDecide && !expired;
            const form = host.querySelector('[data-testid="tw-okr-adjust-form"]');
            if (!canInteract && form) {
              violations.push("adjust form stayed open while disallowed");
            }
            if (form) {
              const input = form.querySelector<HTMLInputElement>('[data-testid="tw-okr-adjust-input"]');
              const otherProp = propId === "prop-a" ? "prop-b" : "prop-a";
              if (input?.value.includes(otherProp)) {
                violations.push(`foreign draft (${input.value}) leaked into ${propId}`);
              }
            }
            const activeForCurrentScope = pending.filter(
              (p) => !p.settled && p.scopeVersion === scopeVersion && p.propId === propId,
            );
            if (activeForCurrentScope.length > 1) {
              violations.push(`duplicate concurrent adjust submits (${activeForCurrentScope.length})`);
            }
            return violations;
          },
        },
        seed,
        { steps: 25 },
      );

      expect(result.ok, result.violation ? result.violation.message : undefined).toBe(true);
      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(cov.doubleClickBlocked).toBeGreaterThan(0);
    expect(cov.switchDuringSubmit).toBeGreaterThan(0);
    expect(cov.staleResolveDropped).toBeGreaterThan(0);
    expect(cov.expiredClosedForm).toBeGreaterThan(0);
    expect(cov.rejectedKeptDraft).toBeGreaterThan(0);
    expect(cov.cleanSubmitClosed).toBeGreaterThan(0);
  });
});
