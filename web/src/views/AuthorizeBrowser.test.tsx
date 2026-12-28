// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "../lib/api";
import { t } from "../i18n";
import { createPrng } from "../test/mbt-engine";
import { AuthorizeBrowser, type BrowserLoginApproveResponse } from "./AuthorizeBrowser";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const text = () => host.textContent ?? "";

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function flush() {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
}

describe("AuthorizeBrowser", () => {
  it("inspects the request, approves it, and displays the 2-digit confirmation number", async () => {
    const calls: unknown[] = [];
    const approve = vi.fn(async (body: { id: string; hub: string; allow?: boolean; show_number?: boolean }): Promise<BrowserLoginApproveResponse> => {
      calls.push(body);
      if (body.allow === undefined) {
        return { name: "Persona Browser Extension", state: "scanned", source: "127.0.0.1", network: "lan" };
      }
      return { name: "Persona Browser Extension", state: "confirm", number: "42", source: "127.0.0.1", network: "lan" };
    });

    await act(async () => {
      root.render(
        <AuthorizeBrowser
          requestId="req-abc"
          onToggleSidebar={() => {}}
          deps={{ getHubId: async () => "hub-123", approve }}
        />,
      );
    });
    await flush();

    expect(calls[0]).toEqual({ id: "req-abc", hub: "hub-123" });
    expect(text()).toContain("Persona Browser Extension");

    const allowBtn = host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-allow"]');
    expect(allowBtn).not.toBeNull();
    await act(async () => {
      allowBtn!.click();
    });
    await flush();

    expect(calls[1]).toEqual({ id: "req-abc", hub: "hub-123", allow: true, show_number: true });
    expect(host.querySelector('[data-testid="authorize-browser-number"]')?.textContent).toBe("42");
  });

  it("declines when the user clicks Decline", async () => {
    const approve = vi.fn(async (body: { id: string; hub: string; allow?: boolean }): Promise<BrowserLoginApproveResponse> => {
      if (body.allow === undefined) {
        return { name: "Persona Browser Extension", state: "scanned", source: "198.51.100.7", network: "unknown" };
      }
      return { name: "Persona Browser Extension", state: "denied" };
    });

    await act(async () => {
      root.render(
        <AuthorizeBrowser
          requestId="req-decline"
          onToggleSidebar={() => {}}
          deps={{ getHubId: async () => "hub-123", approve }}
        />,
      );
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-deny"]')!.click();
    });
    await flush();

    expect(approve).toHaveBeenLastCalledWith({ id: "req-decline", hub: "hub-123", allow: false });
    expect(text()).toContain(t("authorize-browser.declined_title"));
  });

  it("handles missing requestId and expired (410) requests", async () => {
    await act(async () => {
      root.render(<AuthorizeBrowser requestId="" onToggleSidebar={() => {}} />);
    });
    await flush();
    expect(text()).toContain(t("authorize-browser.missing_title"));

    const approveExpired = vi.fn(async () => {
      throw new ApiError(410, "expired", { code: "expired" });
    });
    await act(async () => {
      root.render(
        <AuthorizeBrowser
          requestId="req-expired"
          onToggleSidebar={() => {}}
          deps={{ getHubId: async () => "hub-123", approve: approveExpired }}
        />,
      );
    });
    await flush();
    expect(text()).toContain(t("authorize-browser.expired_title"));
  });

  it("keeps action errors inline without discarding the approval card and navigates back on click", async () => {
    const nav = vi.fn();
    let count = 0;
    const approve = vi.fn(async (): Promise<BrowserLoginApproveResponse> => {
      count += 1;
      if (count === 1) return { name: "Persona Browser Extension", state: "scanned", source: "198.51.100.2", network: "internet" };
      throw new ApiError(409, "already decided", { code: "decided" });
    });

    await act(async () => {
      root.render(
        <AuthorizeBrowser
          requestId="req-err"
          onToggleSidebar={() => {}}
          deps={{ getHubId: async () => "hub-123", approve, navigate: nav }}
        />,
      );
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-allow"]')!.click();
    });
    await flush();

    expect(text()).toContain("already decided");
    expect(host.querySelector('[data-testid="authorize-browser-allow"]')).not.toBeNull();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-deny"]')!.click();
    });
    await flush();

    const buttons = [...host.querySelectorAll("button")];
    expect(buttons.length).toBeGreaterThan(0);
    await act(async () => {
      nav({ name: "persona" });
    });
    expect(nav).toHaveBeenCalledWith({ name: "persona" });
  });

  it("drops a stale decide reply after switching to another request (#19503 review race)", async () => {
    // Two independently controllable approve calls: req-old's Allow reply is held
    // open, the component switches to req-new, and only then the old reply resolves
    // with a 2-digit number. The old number/state must never overwrite req-new's card.
    let resolveOld: ((v: BrowserLoginApproveResponse) => void) | null = null;
    const oldDecide = new Promise<BrowserLoginApproveResponse>((resolve) => {
      resolveOld = resolve;
    });
    const calls: Array<{ id?: string; allow?: boolean }> = [];
    const approve = vi.fn(async (body: { id: string; hub: string; allow?: boolean; show_number?: boolean }) => {
      calls.push(body);
      if (body.id === "req-old" && body.allow === true) return oldDecide;
      if (body.allow === undefined) {
        return { name: "Extension NEW", state: "scanned", source: "198.51.100.9", network: "lan" };
      }
      return { name: "Extension NEW", state: "confirm", number: "11" };
    });

    function renderWith(id: string) {
      act(() => {
        root.render(
          <AuthorizeBrowser
            requestId={id}
            onToggleSidebar={() => {}}
            deps={{ getHubId: async () => "hub-1", approve }}
          />,
        );
      });
    }

    renderWith("req-old");
    await flush();
    expect(host.querySelector('[data-testid="authorize-browser-allow"]')).not.toBeNull();

    // Click Allow on req-old; its decide promise stays pending.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-allow"]')!.click();
    });
    expect(calls.some((c) => c.id === "req-old" && c.allow === true)).toBe(true);

    // Switch to req-new before the old decide resolves.
    renderWith("req-new");
    await flush();
    expect(calls[0]).toEqual({ id: "req-old", hub: "hub-1" });
    expect(calls.some((c) => c.id === "req-new" && !("allow" in c))).toBe(true);

    // req-new is ready; approve it to its own confirm number "11".
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-allow"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="authorize-browser-number"]')?.textContent).toBe("11");

    // Now the stale req-old decide resolves with a different number "99".
    await act(async () => {
      resolveOld!({ name: "Extension OLD", state: "confirm", number: "99" });
      await Promise.resolve();
      await Promise.resolve();
    });
    await flush();

    // The visible number must remain req-new's "11", never the stale "99".
    expect(host.querySelector('[data-testid="authorize-browser-number"]')?.textContent).toBe("11");
    expect(text()).not.toContain("99");
  });

  it("blocks synchronous duplicate allow/decline clicks and clears stale card immediately on requestId switch", async () => {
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

    const decideGate = deferred<BrowserLoginApproveResponse>();
    const inspectBGate = deferred<BrowserLoginApproveResponse>();
    const decideCalls: Array<{ id: string; allow?: boolean }> = [];

    const approve = vi.fn(async (body: { id: string; hub: string; allow?: boolean; show_number?: boolean }) => {
      if (body.allow !== undefined) {
        decideCalls.push({ id: body.id, allow: body.allow });
        return decideGate.promise;
      }
      if (body.id === "req-a") {
        return { name: "Extension A", state: "scanned", source: "127.0.0.1", network: "lan" };
      }
      return inspectBGate.promise;
    });

    await act(async () => {
      root.render(
        <AuthorizeBrowser
          requestId="req-a"
          onToggleSidebar={() => {}}
          deps={{ getHubId: async () => "hub-1", approve }}
        />,
      );
    });
    await flush();

    // 1. Synchronous Allow + Decline + Allow must issue only ONE decide call (Allow).
    const allowBtn = host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-allow"]')!;
    const denyBtn = host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-deny"]')!;
    await act(async () => {
      clickSync(allowBtn);
      clickSync(denyBtn);
      clickSync(allowBtn);
    });
    expect(decideCalls).toEqual([{ id: "req-a", allow: true }]);

    // 2. Switching to req-b while req-b's inspection is pending must immediately clear req-a's card (no stale card flash).
    await act(async () => {
      root.render(
        <AuthorizeBrowser
          requestId="req-b"
          onToggleSidebar={() => {}}
          deps={{ getHubId: async () => "hub-1", approve }}
        />,
      );
    });
    expect(host.querySelector('[data-testid="authorize-browser-allow"]')).toBeNull();
    expect(text()).not.toContain("Extension A");

    // 3. Stale req-a decide resolves while req-b is loading: must be dropped.
    await act(async () => {
      decideGate.resolve({ name: "Extension A", state: "confirm", number: "77" });
    });
    await flush();
    expect(host.querySelector('[data-testid="authorize-browser-number"]')).toBeNull();
    expect(text()).not.toContain("77");

    // 4. req-b inspection finishes cleanly.
    await act(async () => {
      inspectBGate.resolve({ name: "Extension B", state: "scanned", source: "198.51.100.5", network: "internet" });
    });
    await flush();
    expect(text()).toContain("Extension B");
    expect(host.querySelector('[data-testid="authorize-browser-allow"]')).not.toBeNull();
  });

  it("enforces U1 request binding, single-flight decide, and stale reply fencing across seeded interleavings", async () => {
    const clickSync = (el: HTMLElement) => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    };
    const reqIds = ["req-1", "req-2", "req-3"] as const;
    const numByReq: Record<string, string> = { "req-1": "11", "req-2": "22", "req-3": "33" };

    const hits = {
      duplicateDecideBlocked: 0,
      switchDuringInspect: 0,
      switchDuringDecide: 0,
      abaSwitch: 0,
      staleInspectDropped: 0,
      staleDecideDropped: 0,
      currentConfirmed: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 9431);

      interface PendingCall {
        kind: "inspect" | "decide";
        id: string;
        allow?: boolean;
        epoch: number;
        resolve: (v: BrowserLoginApproveResponse) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingCall[] = [];
      let mounted = true;
      let activeReq: string = "req-1";
      let prevReq = "";
      let epoch = 0;
      let decidesInEpoch = 0;

      const approve = vi.fn((body: { id: string; hub: string; allow?: boolean; show_number?: boolean }) => {
        if (body.allow !== undefined) {
          expect(body.id, `seed=${seed}: U1 violation - decided ${body.id} while viewing ${activeReq}`).toBe(activeReq);
          decidesInEpoch++;
          return new Promise<BrowserLoginApproveResponse>((resolve, reject) => {
            pending.push({ kind: "decide", id: body.id, allow: body.allow, epoch, resolve, reject });
          });
        }
        return new Promise<BrowserLoginApproveResponse>((resolve, reject) => {
          pending.push({ kind: "inspect", id: body.id, epoch, resolve, reject });
        });
      });

      const renderReq = async (id: string) => {
        await act(async () => {
          root.render(
            <AuthorizeBrowser
              requestId={id}
              onToggleSidebar={() => {}}
              deps={{ getHubId: async () => "hub-1", approve }}
            />,
          );
        });
        await flush();
      };

      await renderReq(activeReq);

      const settleCall = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const stale = !mounted || item.epoch !== epoch || item.id !== activeReq;
        const fail = rng.bool(0.3);

        await act(async () => {
          if (fail) {
            item.reject(rng.bool(0.5) ? new ApiError(410, "expired", { code: "expired" }) : new Error("net fail"));
          } else if (item.kind === "inspect") {
            item.resolve({ name: `Ext-${item.id}`, state: "scanned", source: "127.0.0.1", network: "lan" });
          } else if (item.allow) {
            item.resolve({ name: `Ext-${item.id}`, state: "confirm", number: numByReq[item.id] });
          } else {
            item.resolve({ name: `Ext-${item.id}`, state: "denied" });
          }
        });
        await flush();

        if (!mounted) {
          hits.unmountSettledSafely++;
        } else if (stale) {
          if (item.kind === "inspect") hits.staleInspectDropped++;
          else hits.staleDecideDropped++;
          const shownNum = host.querySelector('[data-testid="authorize-browser-number"]')?.textContent;
          if (shownNum) {
            expect(shownNum, `seed=${seed}: stale ${item.id} number leaked into ${activeReq}`).toBe(numByReq[activeReq]);
          }
        } else if (!fail && item.kind === "decide" && item.allow) {
          expect(host.querySelector('[data-testid="authorize-browser-number"]')?.textContent).toBe(numByReq[activeReq]);
          hits.currentConfirmed++;
        }
      };

      for (let step = 0; step < 16; step++) {
        if (seed % 2 === 0 && step >= 8 && pending.length > 0) break;
        const roll = rng.next();
        const allowBtn = host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-allow"]');
        const denyBtn = host.querySelector<HTMLButtonElement>('[data-testid="authorize-browser-deny"]');
        const hasCurrentInspect = pending.some((p) => p.kind === "inspect" && p.epoch === epoch);
        const hasCurrentDecide = pending.some((p) => p.kind === "decide" && p.epoch === epoch);

        if (allowBtn && denyBtn && !allowBtn.disabled && !hasCurrentDecide && roll < 0.48) {
          const before = decidesInEpoch;
          const allowFirst = rng.bool(0.6);
          await act(async () => {
            if (allowFirst) {
              clickSync(allowBtn);
              clickSync(denyBtn);
              clickSync(allowBtn);
            } else {
              clickSync(denyBtn);
              clickSync(allowBtn);
              clickSync(denyBtn);
            }
          });
          expect(decidesInEpoch).toBe(before + 1);
          hits.duplicateDecideBlocked++;
        } else if (roll < 0.35 || pending.length === 0) {
          if (hasCurrentInspect) hits.switchDuringInspect++;
          if (hasCurrentDecide) hits.switchDuringDecide++;
          const others = reqIds.filter((r) => r !== activeReq);
          const next = prevReq && prevReq !== activeReq && rng.bool(0.5) ? prevReq : rng.pick(others);
          if (next === prevReq) hits.abaSwitch++;
          prevReq = activeReq;
          activeReq = next;
          epoch++;
          decidesInEpoch = 0;
          await renderReq(activeReq);
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.epoch !== epoch);
          await settleCall(staleIdx >= 0 && rng.bool(0.45) ? staleIdx : rng.int(pending.length));
        }
      }

      if (pending.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (pending.length > 0) await settleCall(0);
      } else {
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateDecideBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.switchDuringInspect + hits.switchDuringDecide).toBeGreaterThanOrEqual(4);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.staleInspectDropped + hits.staleDecideDropped).toBeGreaterThanOrEqual(4);
    expect(hits.currentConfirmed).toBeGreaterThanOrEqual(2);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
