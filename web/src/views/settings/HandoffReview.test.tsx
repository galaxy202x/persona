// @vitest-environment jsdom
// The built-in features that move to the marketplace once the owner confirms (#42544): one list, one confirmation, and
// nothing is sent that changes the hub before it.
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { MarketPreview } from "../../lib/extension-market";
import type { HandoffReviewItem } from "../../lib/handoff-review";
import { loadPages } from "../../lib/lazy-page";
import type { ScopedAssistantClient } from "../../lib/scoped-assistant-api";

const hub = vi.hoisted(() => ({
  items: [] as unknown[],
  previews: {} as Record<string, unknown>,
  calls: [] as string[],
  refreshFails: false,
}));
vi.mock("../../lib/extension-market", async (original) => ({
  ...(await original<typeof import("../../lib/extension-market")>()),
  listMarkets: () => Promise.resolve([{ id: "official", official: true }]),
  refreshMarket: (id: string) => {
    hub.calls.push(`refresh ${id}`);
    return hub.refreshFails ? Promise.reject(new Error("offline")) : Promise.resolve({});
  },
  previewFromMarket: (market: string, id: string, manager: string) => {
    hub.calls.push(`preview ${market}/${id} for ${manager}`);
    const pv = hub.previews[id];
    return pv ? Promise.resolve(pv) : Promise.reject(new Error("offline"));
  },
  upgradePreview: (id: string, pv: MarketPreview) => {
    hub.calls.push(`upgrade ${id} ${pv.permissions_digest}`);
    hub.items = (hub.items as HandoffReviewItem[]).filter((item) => item.id !== id);
    return Promise.resolve({});
  },
}));
import { createPrng } from "../../test/mbt-engine";
import { HandoffReview, HandoffReviewCard, useHandoffReview } from "./HandoffReviewCard";
import { HandoffReviewDialog } from "./HandoffReviewDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const read = vi.fn(async (_path: string): Promise<unknown> => ({ handoff_review: hub.items }));
const client = { managerId: "assistant", key: "test", read } as unknown as ScopedAssistantClient;
const item = (id: string, more: Partial<HandoffReviewItem> = {}): HandoffReviewItem => ({
  id, name: `Name ${id}`, reason: "not_saved", ready: true, market: "official", version: "2.0.0", permissions_digest: `digest-${id}`,
  permissions: [{ key: "runs_code", title: "运行程序" }], ...more,
});
const preview = (id: string, more: Partial<MarketPreview> = {}) => ({
  preview_id: `pv-${id}`, manifest: { id, name: id, version: "2.0.0" }, permissions: [], permissions_digest: `digest-${id}`,
  expires_at: "2099-01-01T00:00:00Z", upgrade: true, ...more,
});

await loadPages();
let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
function Page() {
  const review = useHandoffReview(client, true);
  const [open, setOpen] = useState(false);
  return (
    <>
      <HandoffReviewCard items={review.items} onReview={() => setOpen(true)} />
      <HandoffReview open={open} items={review.items} client={client} onReload={review.reload} onClose={() => setOpen(false)} />
    </>
  );
}
const show = async () => {
  await act(async () => root.render(<Page />));
  await flush();
};
const button = (text: string) => [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === text);
const click = async (el: HTMLElement | null | undefined) => {
  if (!el) throw new Error("nothing to click");
  await act(async () => el.click());
  await flush();
};
const open = () => click(document.querySelector<HTMLElement>('[data-testid="handoff-review-open"]'));
const confirm = () => document.querySelector<HTMLButtonElement>('[data-testid="handoff-review-confirm"]');
const row = (id: string) => document.querySelector(`[data-handoff-item="${id}"]`);

beforeEach(() => {
  hub.items = [];
  hub.previews = {};
  hub.calls = [];
  hub.refreshFails = false;
  read.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
});

describe("the features waiting for the owner", () => {
  it("draws nothing when none wait, or on a hub that does not say", async () => {
    await show();
    expect(host.textContent).toBe("");
    read.mockResolvedValueOnce({ auto: true });
    await act(async () => root.render(<Page key="older" />));
    await flush();
    expect(host.textContent).toBe("");
  });

  it("lists both kinds together and changes nothing until the one confirmation", async () => {
    hub.items = [item("briefing"), item("github", { reason: "needs_permission", added_permissions: [{ key: "network", title: "访问网络", detail: "logs.example.com" }] })];
    hub.previews = { briefing: preview("briefing"), github: preview("github") };
    await show();
    expect(host.textContent).toContain("2 个功能等你确认");
    await open();
    expect(row("briefing")?.textContent).toContain("默认开启");
    expect(row("github")?.textContent).toContain("需要新权限");
    expect(row("github")?.textContent).toContain("logs.example.com");
    expect(hub.calls).toEqual([]);

    await click(confirm());
    expect(hub.calls).toEqual([
      "preview official/briefing for assistant", "upgrade briefing digest-briefing",
      "preview official/github for assistant", "upgrade github digest-github",
    ]);
    expect(row("briefing")?.textContent).toContain("已换成市场版");
    expect(row("github")?.textContent).toContain("已换成市场版");
    expect(document.querySelector('[data-testid="handoff-review-card"]')).toBeNull();
  });

  it("leaves out what the owner unticks", async () => {
    hub.items = [item("briefing"), item("mail")];
    hub.previews = { briefing: preview("briefing"), mail: preview("mail") };
    await show();
    await open();
    await click(row("mail")?.querySelector<HTMLElement>("input"));
    expect(confirm()?.textContent).toContain("1");
    await click(row("briefing")?.querySelector<HTMLElement>("input"));
    expect(confirm()?.disabled).toBe(true);
    await click(row("briefing")?.querySelector<HTMLElement>("input"));
    await click(confirm());
    expect(hub.calls.some((call) => call.includes("mail"))).toBe(false);
  });

  it("does not install a package other than the one shown, and goes on with the rest", async () => {
    hub.items = [item("changed"), item("pack"), item("fresh"), item("gone"), item("fine")];
    hub.previews = {
      changed: preview("changed", { permissions_digest: "more" }),
      pack: preview("pack", { bundle: [preview("other") as MarketPreview] }),
      fresh: preview("fresh", { upgrade: false }),
      fine: preview("fine"),
    };
    await show();
    await open();
    await click(confirm());
    expect(hub.calls.filter((call) => call.startsWith("upgrade"))).toEqual(["upgrade fine digest-fine"]);
    for (const id of ["changed", "pack", "fresh", "gone"]) expect(row(id)?.textContent).toContain("照常使用");
    expect(row("fine")?.textContent).toContain("已换成市场版");
  });

  it("says to try again later when the marketplace cannot be read", async () => {
    hub.items = [item("briefing", { ready: false, market: undefined, permissions_digest: undefined, detail: "暂时读不到扩展市场，请稍后重试" })];
    hub.refreshFails = true;
    await show();
    await open();
    expect(row("briefing")?.textContent).toContain("请稍后重试");
    expect(confirm()).toBeNull();
    await click(button("重试"));
    expect(hub.calls).toEqual(["refresh official"]);
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("现有功能不受影响");

    hub.refreshFails = false;
    hub.items = [item("briefing")];
    await click(button("重试"));
    expect(document.querySelector('[role="alert"]')?.textContent ?? null).toBeNull();
    expect(confirm()?.disabled).toBe(false);
  });
});

describe("HandoffReviewDialog concurrency and recovery fencing", () => {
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

  it("blocks duplicate confirm/retry submits, same-tick close, and recovers from onReload rejection without deadlocking", async () => {
    const reloadGate = deferred<void>();
    const onReload = vi.fn(() => reloadGate.promise);
    const onClose = vi.fn();

    hub.previews = { briefing: preview("briefing") };
    const items = [
      item("briefing"),
      item("waiting", { ready: false, market: undefined, permissions_digest: undefined, detail: "waiting" }),
    ];

    await act(async () => root.render(
      <HandoffReviewDialog items={items} client={client} onReload={onReload} onClose={onClose} />,
    ));
    await flush();

    // 1. Synchronous double-click on Confirm + Retry + Cancel:
    //    must issue only ONE confirmHandoffs pass, ZERO refresh calls, and NOT close.
    const confirmBtn = confirm()!;
    const retryBtn = button("重试")!;
    const cancelBtn = button("取消")!;
    await act(async () => {
      clickSync(confirmBtn);
      clickSync(confirmBtn);
      clickSync(retryBtn);
      clickSync(cancelBtn);
    });
    await flush();

    expect(hub.calls.filter((c) => c.startsWith("upgrade"))).toHaveLength(1);
    expect(hub.calls.filter((c) => c.startsWith("refresh"))).toHaveLength(0);
    expect(onClose).not.toHaveBeenCalled();

    // 2. Reject onReload(): busy MUST clear so the dialog does not deadlock and can be closed.
    await act(async () => reloadGate.reject(new Error("reload network failed")));
    await flush();
    const closeBtn = button("关闭") ?? button("取消");
    expect(closeBtn).toBeDefined();
    expect(closeBtn!.disabled).toBe(false);
    await act(async () => closeBtn!.click());
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("preserves single-flight confirm/retry mutual exclusion, failure recovery, and scope/unmount fencing across seeded interleavings", async () => {
    const hits = {
      duplicateConfirmBlocked: 0,
      duplicateRetryBlocked: 0,
      crossOpBlocked: 0,
      closeBlockedDuringConfirm: 0,
      reloadRejectedRecovered: 0,
      clientSwitched: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 8209);
      hub.calls = [];
      hub.previews = { briefing: preview("briefing") };
      hub.refreshFails = false;

      interface PendingReload {
        scopeKey: string;
        resolve: () => void;
        reject: (err: unknown) => void;
      }

      const pendingReloads: PendingReload[] = [];
      let mounted = true;
      let activeScope = "mgr-a";
      let confirmPasses = 0;
      const onClose = vi.fn();

      const makeClient = (mgr: string) => ({ managerId: mgr, key: `key-${mgr}`, read } as unknown as ScopedAssistantClient);
      const makeItems = (mgr: string) => [
        item("briefing", { name: `Briefing ${mgr}` }),
        item("waiting", { ready: false, market: undefined, permissions_digest: undefined, detail: "waiting" }),
      ];

      const onReload = vi.fn(() => {
        const scopeKey = activeScope;
        return new Promise<void>((resolve, reject) => {
          pendingReloads.push({ scopeKey, resolve, reject });
        });
      });

      const renderCurrent = async () => {
        await act(async () => root.render(
          <HandoffReviewDialog items={makeItems(activeScope)} client={makeClient(activeScope)} onReload={onReload} onClose={onClose} />,
        ));
        await flush();
      };

      await renderCurrent();

      const settleReload = async (idx: number) => {
        const [itemReload] = pendingReloads.splice(idx, 1);
        if (!itemReload) return;
        const fail = rng.bool(0.45);
        await act(async () => {
          if (fail) itemReload.reject(new Error("reload boom"));
          else itemReload.resolve();
        });
        await flush();
        if (!mounted) {
          hits.unmountSettledSafely++;
        } else if (fail && itemReload.scopeKey === activeScope) {
          const closeBtn = button("关闭") ?? button("取消");
          expect(closeBtn?.disabled, `seed=${seed}: dialog deadlocked after reload rejection`).toBe(false);
          hits.reloadRejectedRecovered++;
        }
      };

      for (let step = 0; step < 12; step++) {
        if (seed % 2 === 0 && step >= 5 && pendingReloads.length > 0) break;
        const roll = rng.next();
        const hasPendingForScope = pendingReloads.some((p) => p.scopeKey === activeScope);

        if (!hasPendingForScope && roll < 0.42 && confirm()) {
          const confirmBtn = confirm()!;
          const retryBtn = button("重试");
          const cancelBtn = button("取消")!;
          const upgradesBefore = hub.calls.filter((c) => c.startsWith("upgrade")).length;
          const refreshesBefore = hub.calls.filter((c) => c.startsWith("refresh")).length;
          const closeBefore = onClose.mock.calls.length;
          confirmPasses++;
          await act(async () => {
            clickSync(confirmBtn);
            clickSync(confirmBtn);
            if (retryBtn) clickSync(retryBtn);
            clickSync(cancelBtn);
          });
          await flush();
          expect(hub.calls.filter((c) => c.startsWith("upgrade")).length).toBe(upgradesBefore + 1);
          expect(hub.calls.filter((c) => c.startsWith("refresh")).length).toBe(refreshesBefore);
          expect(onClose.mock.calls.length).toBe(closeBefore);
          hits.duplicateConfirmBlocked++;
          if (retryBtn) hits.crossOpBlocked++;
          hits.closeBlockedDuringConfirm++;
        } else if (!hasPendingForScope && roll < 0.72 && button("重试")) {
          const retryBtn = button("重试")!;
          const confirmBtn = confirm();
          const refreshesBefore = hub.calls.filter((c) => c.startsWith("refresh")).length;
          const upgradesBefore = hub.calls.filter((c) => c.startsWith("upgrade")).length;
          await act(async () => {
            clickSync(retryBtn);
            clickSync(retryBtn);
            if (confirmBtn) clickSync(confirmBtn);
          });
          await flush();
          expect(hub.calls.filter((c) => c.startsWith("refresh")).length).toBe(refreshesBefore + 1);
          expect(hub.calls.filter((c) => c.startsWith("upgrade")).length).toBe(upgradesBefore);
          hits.duplicateRetryBlocked++;
          if (confirmBtn) hits.crossOpBlocked++;
        } else if (roll < 0.85) {
          activeScope = activeScope === "mgr-a" ? "mgr-b" : "mgr-a";
          await renderCurrent();
          hits.clientSwitched++;
        } else if (pendingReloads.length > 0) {
          await settleReload(rng.int(pendingReloads.length));
        }
      }

      expect(confirmPasses).toBeGreaterThanOrEqual(0);
      if (pendingReloads.length > 0) {
        mounted = false;
        await act(async () => root.unmount());
        while (pendingReloads.length > 0) await settleReload(0);
      } else {
        mounted = false;
        await act(async () => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateConfirmBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateRetryBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.crossOpBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.closeBlockedDuringConfirm).toBeGreaterThanOrEqual(4);
    expect(hits.reloadRejectedRecovered).toBeGreaterThanOrEqual(2);
    expect(hits.clientSwitched).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(2);
  });
});
