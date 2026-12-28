// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { TaskPlan } from "../../lib/feed";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { planContentHash, type SecondOpinionResponse } from "../../lib/second-opinion";
import { createPrng } from "../../test/mbt-engine";
import SecondOpinionPanel from "./SecondOpinionPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let digests: Promise<ArrayBuffer>[] = [];

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

// The panel hashes the plan with crypto.subtle.digest, which resolves off the microtask queue, so flush() alone can
// return before a new hash lands (#27896). settle() waits inside act for every digest started so far, then for one
// macrotask so the panel's own continuation (microtasks) has set the hash, then flushes as before.
const settle = async () => {
  await act(async () => {
    await Promise.allSettled(digests);
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
  await flush();
};

beforeEach(() => {
  const digest = crypto.subtle.digest.bind(crypto.subtle);
  digests = [];
  vi.spyOn(crypto.subtle, "digest").mockImplementation((...args: Parameters<SubtleCrypto["digest"]>) => {
    const pending = digest(...args);
    digests.push(pending);
    return pending;
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("SecondOpinionPanel anti-rubber-stamp and stale hash behavior", () => {
  it("renders neutral no_blocking_found with uncovered scope (no green approve) and flags stale badge after edit", async () => {
    const planV1: TaskPlan = {
      id: "plan-so-1",
      state: "open",
      conversation: "conv-1",
      tasks: [{ title: "Rollout", prompt: "Deploy v2", machine: "m1", cwd: "/repo" }],
    };
    const hashV1 = await planContentHash(planV1.id, planV1.tasks);
    const response: SecondOpinionResponse = {
      opinion_id: "so_1",
      kind: "plan",
      plan_id: planV1.id,
      outcome: "no_blocking_found",
      summary: "No blocking issues found in the submitted steps.",
      findings: [],
      uncovered_scope: ["Production database load was not inspected."],
      content_hash: hashV1,
      report_markdown: "",
      provider: "launcher.reviewer",
      model: "review-model",
      cached: false,
      advisory_only: true,
      quota: { direction_id: "dir-1", used: 1, limit: 10, resets_at: "2026-12-07T00:00:00Z" },
    };

    const requests: { url: string; body: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      requests.push({ url: String(url), body: JSON.parse(String(init?.body ?? "{}")) });
      return new Response(JSON.stringify(response), { status: 200, headers: { "Content-Type": "application/json" } });
    }));

    act(() => root.render(<SecondOpinionPanel kind="plan" plan={planV1} />));
    await flush();

    expect(requests).toHaveLength(1);
    expect(requests[0]!.url).toContain("/modules/second-opinion/review");
    const outcomeBadge = host.querySelector("[data-second-opinion-outcome='no_blocking_found']");
    expect(outcomeBadge).not.toBeNull();
    expect(outcomeBadge!.className).not.toContain("green");
    expect(host.innerHTML).not.toContain("bg-green");
    expect(host.innerHTML).not.toContain("text-green");
    expect(host.textContent).toContain(t("assistant-second-opinion.outcome_no_blocking"));
    expect(host.textContent).toContain("Production database load was not inspected.");
    expect(host.textContent).toContain(t("assistant-second-opinion.advisory_only"));
    expect(host.querySelector("[data-second-opinion-stale]")).toBeNull();

    // Mutate the plan task prompt -> content_hash diverges -> orange stale badge appears immediately.
    const planV2: TaskPlan = {
      ...planV1,
      tasks: [{ title: "Rollout", prompt: "Deploy v2 with migration", machine: "m1", cwd: "/repo" }],
    };
    act(() => root.render(<SecondOpinionPanel kind="plan" plan={planV2} />));
    await settle();

    const stale = host.querySelector("[data-second-opinion-stale]");
    expect(stale).not.toBeNull();
    expect(stale!.className).toContain("bg-orange-tint");
    expect(stale!.className).toContain("text-orange");
    expect(stale!.textContent).toContain(t("assistant-second-opinion.stale_badge"));

    // Clicking Re-evaluate sends force_refresh: true.
    const reEvalBtn = stale!.querySelector("button");
    expect(reEvalBtn).not.toBeNull();
    act(() => reEvalBtn!.click());
    await flush();
    expect(requests).toHaveLength(2);
    expect(requests[1]!.body.force_refresh).toBe(true);
  });

  it("renders blocking findings with evidence and what_would_change_decision", async () => {
    const planV1: TaskPlan = {
      id: "plan-so-2",
      state: "open",
      conversation: "conv-1",
      tasks: [{ title: "Schema change", prompt: "Drop column", machine: "m1", cwd: "/repo" }],
    };
    const hashV1 = await planContentHash(planV1.id, planV1.tasks);
    const response: SecondOpinionResponse = {
      opinion_id: "so_2",
      kind: "plan",
      plan_id: planV1.id,
      outcome: "blocking_found",
      summary: "Destructive migration lacks backup step.",
      findings: [{
        severity: "blocking",
        title: "Missing rollback",
        detail: "Dropping a column without backfill cannot be undone.",
        evidence_ref: "Task 1: Drop column",
        what_would_change_decision: "Add a two-phase expand/contract migration.",
      }],
      uncovered_scope: ["Migration table row count unknown."],
      content_hash: hashV1,
      report_markdown: "",
      provider: "launcher.reviewer",
      model: "review-model",
      cached: true,
      advisory_only: true,
      quota: { direction_id: "dir-1", used: 2, limit: 10, resets_at: "2026-12-07T00:00:00Z" },
    };

    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(response), { status: 200, headers: { "Content-Type": "application/json" } })));

    act(() => root.render(<SecondOpinionPanel kind="plan" plan={planV1} />));
    await flush();

    expect(host.querySelector("[data-second-opinion-outcome='blocking_found']")).not.toBeNull();
    expect(host.querySelector("[data-second-opinion-finding='blocking']")).not.toBeNull();
    expect(host.textContent).toContain("Missing rollback");
    expect(host.textContent).toContain("Task 1: Drop column");
    expect(host.textContent).toContain("Add a two-phase expand/contract migration.");
  });

  it("cancels superseded slow responses, disables stale button while loading, and resets on target switch", async () => {
    const plan1: TaskPlan = {
      id: "plan-race-1",
      state: "open",
      conversation: "conv-1",
      tasks: [{ title: "Step A", prompt: "Original", machine: "m1", cwd: "/repo" }],
    };
    const plan1Edited: TaskPlan = {
      ...plan1,
      tasks: [{ title: "Step A", prompt: "Edited", machine: "m1", cwd: "/repo" }],
    };
    const plan2: TaskPlan = {
      id: "plan-race-2",
      state: "open",
      conversation: "conv-1",
      tasks: [{ title: "Step B", prompt: "Other plan", machine: "m1", cwd: "/repo" }],
    };
    const hash1 = await planContentHash(plan1.id, plan1.tasks);
    const hash1Edited = await planContentHash(plan1Edited.id, plan1Edited.tasks);
    const hash2 = await planContentHash(plan2.id, plan2.tasks);

    const pending: { resolve: (r: Response) => void; signal?: AbortSignal | null; body: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => new Promise<Response>((resolve) => {
      pending.push({
        resolve,
        signal: init?.signal,
        body: JSON.parse(String(init?.body ?? "{}")),
      });
    })));

    const makeResp = (id: string, planId: string, summary: string, contentHash: string): Response =>
      new Response(JSON.stringify({
        opinion_id: id,
        kind: "plan",
        plan_id: planId,
        outcome: "no_blocking_found",
        summary,
        findings: [],
        uncovered_scope: ["runtime"],
        content_hash: contentHash,
        report_markdown: "",
        provider: "launcher.reviewer",
        model: "review-model",
        cached: false,
        advisory_only: true,
        quota: { direction_id: "dir-1", used: 1, limit: 10, resets_at: "2026-12-07T00:00:00Z" },
      } satisfies SecondOpinionResponse), { status: 200, headers: { "Content-Type": "application/json" } });

    act(() => root.render(<SecondOpinionPanel kind="plan" plan={plan1} />));
    await flush();
    expect(pending).toHaveLength(1);
    pending[0]!.resolve(makeResp("so_r1", plan1.id, "Initial review v1", hash1));
    await flush();
    expect(host.querySelector("[data-second-opinion-summary]")?.textContent).toBe("Initial review v1");

    // Edit plan1 -> stale banner appears; click Re-evaluate -> stale button disables while loading.
    act(() => root.render(<SecondOpinionPanel kind="plan" plan={plan1Edited} />));
    await settle();
    const staleBtn = host.querySelector<HTMLButtonElement>("[data-second-opinion-stale] button")!;
    expect(staleBtn).not.toBeNull();
    expect(staleBtn.disabled).toBe(false);
    act(() => staleBtn.click());
    await flush();
    expect(pending).toHaveLength(2);
    expect(host.querySelector<HTMLButtonElement>("[data-second-opinion-stale] button")?.disabled).toBe(true);

    // Switch target to plan2 while request #2 is still in flight: request #2 must be aborted, old opinion cleared, request #3 started.
    act(() => root.render(<SecondOpinionPanel kind="plan" plan={plan2} />));
    await flush();
    expect(pending[1]!.signal?.aborted).toBe(true);
    expect(pending).toHaveLength(3);
    expect(host.querySelector("[data-second-opinion-summary]")).toBeNull();

    // Resolve newer request #3 first, then resolve stale request #2 late: UI must keep #3 and never revert to #2.
    pending[2]!.resolve(makeResp("so_r3", plan2.id, "Fresh review for plan2", hash2));
    await flush();
    expect(host.querySelector("[data-second-opinion-summary]")?.textContent).toBe("Fresh review for plan2");

    pending[1]!.resolve(makeResp("so_r2_late", plan1.id, "Stale late review from plan1", hash1Edited));
    await flush();
    expect(host.querySelector("[data-second-opinion-summary]")?.textContent).toBe("Fresh review for plan2");
  });

  it("blocks duplicate synchronous Re-evaluate clicks, isolates manager switches, and preserves stale hash across manager/autoRun changes", async () => {
    const plan: TaskPlan = {
      id: "plan-mgr-1",
      state: "open",
      conversation: "conv-1",
      tasks: [{ title: "Deploy", prompt: "Step 1", machine: "m1", cwd: "/repo" }],
    };
    const hashV1 = await planContentHash(plan.id, plan.tasks);

    const pending: Array<{
      manager: string | null;
      signal?: AbortSignal | null;
      body: Record<string, unknown>;
      resolve: (r: Response) => void;
    }> = [];

    vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => new Promise<Response>((resolve) => {
      pending.push({
        manager: new Headers(init?.headers).get(MANAGER_HEADER),
        signal: init?.signal,
        body: JSON.parse(String(init?.body ?? "{}")),
        resolve,
      });
    })));

    const makeResp = (id: string, summary: string, contentHash: string): Response =>
      new Response(JSON.stringify({
        opinion_id: id,
        kind: "plan",
        plan_id: plan.id,
        outcome: "no_blocking_found",
        summary,
        findings: [],
        uncovered_scope: ["scope"],
        content_hash: contentHash,
        report_markdown: "",
        provider: "launcher.reviewer",
        model: "review-model",
        cached: false,
        advisory_only: true,
        quota: { direction_id: "dir-1", used: 1, limit: 10, resets_at: "2026-12-07T00:00:00Z" },
      } satisfies SecondOpinionResponse), { status: 200, headers: { "Content-Type": "application/json" } });

    act(() => root.render(<SecondOpinionPanel kind="plan" plan={plan} manager="mgr-a" />));
    await flush();
    expect(pending).toHaveLength(1);
    expect(pending[0]!.manager).toBe("mgr-a");
    pending[0]!.resolve(makeResp("so-a", "Manager A review", hashV1));
    await settle();
    expect(host.querySelector("[data-second-opinion-summary]")?.textContent).toBe("Manager A review");

    // 1. Synchronous double-click on Re-evaluate must send ONLY ONE force_refresh request (never double-charge quota).
    const reEvalBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("assistant-second-opinion.re_evaluate"),
    )!;
    act(() => {
      reEvalBtn.click();
      reEvalBtn.click();
    });
    expect(pending).toHaveLength(2);
    expect(pending[1]!.body.force_refresh).toBe(true);

    // 2. Switching manager on the same plan.id must abort mgr-a's in-flight request, clear Manager A review,
    //    fetch against mgr-b, and keep currentHash working so stale hash detection is NOT broken!
    act(() => root.render(<SecondOpinionPanel kind="plan" plan={plan} manager="mgr-b" />));
    await settle();
    expect(pending[1]!.signal?.aborted).toBe(true);
    expect(pending).toHaveLength(3);
    expect(pending[2]!.manager).toBe("mgr-b");
    expect(host.querySelector("[data-second-opinion-summary]")).toBeNull();

    // Resolve mgr-b with a mismatched content_hash ("stale-hash-from-server"): stale badge MUST appear!
    pending[2]!.resolve(makeResp("so-b", "Manager B review", "stale-hash-from-server"));
    await settle();
    expect(host.querySelector("[data-second-opinion-summary]")?.textContent).toBe("Manager B review");
    expect(host.querySelector("[data-second-opinion-stale]")).not.toBeNull();

    // Late mgr-a response must NOT overwrite Manager B review!
    pending[1]!.resolve(makeResp("so-a-late", "Manager A stale late", hashV1));
    await flush();
    expect(host.querySelector("[data-second-opinion-summary]")?.textContent).toBe("Manager B review");
  });

  it("maintains single-flight re-evaluations and manager/target/unmount isolation across seeded interleavings", async () => {
    const targets: readonly { plan: TaskPlan; manager: string; label: string }[] = [
      {
        plan: { id: "p1", state: "open", conversation: "c1", tasks: [{ title: "A", prompt: "Do A", machine: "m1", cwd: "/a" }] },
        manager: "mgr-a",
        label: "p1-mgr-a",
      },
      {
        plan: { id: "p1", state: "open", conversation: "c1", tasks: [{ title: "A", prompt: "Do A", machine: "m1", cwd: "/a" }] },
        manager: "mgr-b",
        label: "p1-mgr-b",
      },
      {
        plan: { id: "p2", state: "open", conversation: "c2", tasks: [{ title: "B", prompt: "Do B", machine: "m1", cwd: "/b" }] },
        manager: "mgr-a",
        label: "p2-mgr-a",
      },
    ];

    const hits = {
      duplicateReEvalBlocked: 0,
      crossTargetDropped: 0,
      managerSwitchSamePlan: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 8741);

      interface PendingReview {
        label: string;
        epoch: number;
        resolve: (r: Response) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingReview[] = [];
      let mounted = true;
      let activeIdx = 0;
      let prevIdx = -1;
      let epoch = 1;

      vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve, reject) => {
        pending.push({ label: targets[activeIdx]!.label, epoch, resolve, reject });
      })));

      const makeResp = (label: string): Response =>
        new Response(JSON.stringify({
          opinion_id: `so-${label}`,
          kind: "plan",
          plan_id: label.split("-")[0]!,
          outcome: "no_blocking_found",
          summary: `Summary-${label}`,
          findings: [],
          uncovered_scope: ["scope"],
          content_hash: "server-hash",
          report_markdown: "",
          provider: "launcher.reviewer",
          model: "review-model",
          cached: false,
          advisory_only: true,
          quota: { direction_id: "dir-1", used: 1, limit: 10, resets_at: "2026-12-07T00:00:00Z" },
        } satisfies SecondOpinionResponse), { status: 200, headers: { "Content-Type": "application/json" } });

      const renderCurrent = () => {
        const cur = targets[activeIdx]!;
        act(() => root.render(<SecondOpinionPanel kind="plan" plan={cur.plan} manager={cur.manager} />));
      };

      renderCurrent();
      await flush();

      for (let step = 0; step < 26; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (pending.length > 0 && rng.bool(0.75)) {
            const [req] = pending.splice(rng.int(pending.length), 1);
            if (rng.bool(0.4)) req!.reject(new Error("unmounted-err"));
            else req!.resolve(makeResp(req!.label));
            await flush();
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            epoch += 1;
            renderCurrent();
            await flush();
          }
          continue;
        }

        if (roll < 22) {
          const others = [0, 1, 2].filter((i) => i !== activeIdx);
          const nextIdx = prevIdx >= 0 && prevIdx !== activeIdx && rng.bool(0.45) ? prevIdx : rng.pick(others);
          if (nextIdx === prevIdx) hits.abaSwitch += 1;
          if (targets[activeIdx]!.plan.id === targets[nextIdx]!.plan.id && targets[activeIdx]!.manager !== targets[nextIdx]!.manager) {
            hits.managerSwitchSamePlan += 1;
          }
          prevIdx = activeIdx;
          activeIdx = nextIdx;
          epoch += 1;
          renderCurrent();
          await flush();
        } else if (roll < 28) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          epoch += 1;
        } else if (roll < 55) {
          const reEvalBtns = [...host.querySelectorAll<HTMLButtonElement>("button")].filter(
            (b) => b.textContent?.trim() === t("assistant-second-opinion.re_evaluate") && !b.disabled,
          );
          if (reEvalBtns.length > 0) {
            const before = pending.length;
            act(() => {
              reEvalBtns[0]!.click();
              reEvalBtns[0]!.click();
              if (reEvalBtns[1]) reEvalBtns[1].click();
            });
            expect(pending.length - before).toBeLessThanOrEqual(1);
            if (pending.length - before === 1) hits.duplicateReEvalBlocked += 1;
            await flush();
          }
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.epoch !== epoch);
          const idx = staleIdx >= 0 && rng.bool(0.55) ? staleIdx : rng.int(pending.length);
          const [req] = pending.splice(idx, 1);
          const isStale = req!.epoch !== epoch;
          if (rng.bool(0.3)) req!.reject(new Error(`fail-${req!.label}`));
          else req!.resolve(makeResp(req!.label));
          await flush();

          if (isStale) {
            hits.crossTargetDropped += 1;
          }
          const summary = host.querySelector("[data-second-opinion-summary]")?.textContent ?? "";
          const curLabel = targets[activeIdx]!.label;
          for (const other of targets) {
            if (other.label !== curLabel) {
              expect(summary).not.toBe(`Summary-${other.label}`);
            }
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

    expect(hits.duplicateReEvalBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.crossTargetDropped).toBeGreaterThanOrEqual(6);
    expect(hits.managerSwitchSamePlan).toBeGreaterThanOrEqual(3);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
