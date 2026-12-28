// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";

interface DeferredReq {
  method: string;
  path: string;
  epoch: number;
  signal?: AbortSignal;
  resolve: (value: unknown) => void;
  reject: (reason?: unknown) => void;
}

let currentOwner = "owner-a";
const ownerListeners = new Set<() => void>();
const setOwner = (next: string) => {
  currentOwner = next;
  ownerListeners.forEach((fn) => fn());
};

const requests: DeferredReq[] = [];
let tagEpoch = 1;

vi.hoisted(() => {
  window.matchMedia ??= ((media: string) => ({
    media,
    matches: false,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
});

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  credentialOwner: () => currentOwner,
  subscribeCredentialOwner: (listener: () => void) => {
    ownerListeners.add(listener);
    return () => ownerListeners.delete(listener);
  },
  api: (path: string, init?: { method?: string; signal?: AbortSignal }) =>
    new Promise((resolve, reject) => {
      requests.push({
        method: init?.method ?? "GET",
        path,
        epoch: tagEpoch,
        signal: init?.signal,
        resolve,
        reject,
      });
    }),
}));

const toasts: { text: string; tone?: string }[] = [];
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (text: string, tone?: string) => toasts.push({ text, tone }),
}));

vi.mock("./ConnectDevice", () => ({ ConnectDevice: () => null }));
vi.mock("./BrowserExtensionCard", () => ({ BrowserExtensionCard: ({ children }: { children?: React.ReactNode }) => <div>{children}</div> }));

const { Devices } = await import("./Devices");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeTokens = (prefix: string) => ({
  current: `${prefix}-cur`,
  online: [`${prefix}-cur`],
  tokens: [
    { id: `${prefix}-cur`, name: `${prefix} Current Browser`, kind: "web", role: "full" },
    { id: `${prefix}-phone`, name: `${prefix} Phone`, kind: "phone", role: "full" },
    { id: `${prefix}-b1`, name: `${prefix} Browser 1`, kind: "web", role: "full" },
    { id: `${prefix}-b2`, name: `${prefix} Browser 2`, kind: "web", role: "full" },
  ],
});

const flush = async () => {
  await act(async () => {
    await Promise.resolve();
    await Promise.resolve();
  });
};

const buttonsWithText = (text: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === text);

beforeEach(async () => {
  await initI18n("en");
  currentOwner = "owner-a";
  ownerListeners.clear();
  requests.length = 0;
  toasts.length = 0;
  tagEpoch = 1;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("Devices credential revocation fencing", () => {
  it("blocks synchronous duplicate single-device and bulk-browser DELETE requests", async () => {
    act(() => root.render(<Devices />));
    await flush();
    requests.shift()!.resolve(makeTokens("acctA"));
    await flush();

    // Open single-device revoke confirmation and double-click Confirm.
    const revokeBtns = buttonsWithText(t("settings.revoke"));
    expect(revokeBtns.length).toBeGreaterThanOrEqual(1);
    act(() => revokeBtns[0]!.click());
    await flush();

    const confirmBtn = buttonsWithText(t("settings.confirm_revoke"))[0]!;
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(requests.filter((r) => r.method === "DELETE")).toHaveLength(1);

    requests.find((r) => r.method === "DELETE")!.resolve({});
    await flush();
    // Resolve the post-revoke reload GET.
    requests.filter((r) => r.method === "GET").at(-1)!.resolve(makeTokens("acctA"));
    await flush();

    // Open bulk revoke-other-browsers confirmation and double-click Confirm.
    const bulkBtn = buttonsWithText(t("settings.revoke_other_browsers"))[0]!;
    act(() => bulkBtn.click());
    await flush();
    const bulkConfirm = buttonsWithText(t("settings.confirm_revoke_other_browsers"))[0]!;
    const deletesBefore = requests.filter((r) => r.method === "DELETE").length;
    act(() => {
      bulkConfirm.click();
      bulkConfirm.click();
    });
    expect(requests.filter((r) => r.method === "DELETE")).toHaveLength(deletesBefore + 1);
  });

  it("halts bulk browser revocation mid-loop and suppresses leaked reloads/toasts on credential switch or unmount", async () => {
    act(() => root.render(<Devices />));
    await flush();
    requests.shift()!.resolve(makeTokens("acctA"));
    await flush();

    act(() => buttonsWithText(t("settings.revoke_other_browsers"))[0]!.click());
    await flush();
    act(() => buttonsWithText(t("settings.confirm_revoke_other_browsers"))[0]!.click());
    await flush();

    const firstDelete = requests.find((r) => r.method === "DELETE")!;
    expect(firstDelete.path).toBe("/auth/tokens/acctA-b1");

    // Switch credential owner while the first DELETE of the bulk loop is in flight.
    await act(async () => setOwner("owner-b"));
    await flush();
    expect(host.textContent).not.toContain("acctA Current Browser");

    const deletesBefore = requests.filter((r) => r.method === "DELETE").length;
    const getsBefore = requests.filter((r) => r.method === "GET").length;

    // Resolve first DELETE from acctA -> loop MUST stop and must NOT delete acctA-b2, toast, or call load().
    firstDelete.resolve({});
    await flush();
    expect(requests.filter((r) => r.method === "DELETE")).toHaveLength(deletesBefore);
    expect(requests.filter((r) => r.method === "GET")).toHaveLength(getsBefore);
    expect(toasts).toHaveLength(0);

    // Resolve owner-b GET, start a single revoke, then unmount before it settles.
    requests.filter((r) => r.method === "GET").at(-1)!.resolve(makeTokens("acctB"));
    await flush();
    expect(host.textContent).toContain("acctB Phone");

    act(() => buttonsWithText(t("settings.revoke"))[0]!.click());
    await flush();
    act(() => buttonsWithText(t("settings.confirm_revoke"))[0]!.click());
    const singleDelete = requests.filter((r) => r.method === "DELETE").at(-1)!;
    const getsBeforeUnmount = requests.filter((r) => r.method === "GET").length;

    act(() => root.unmount());
    singleDelete.resolve({});
    await flush();
    expect(requests.filter((r) => r.method === "GET")).toHaveLength(getsBeforeUnmount);
    expect(toasts).toHaveLength(0);
  });

  it("drops stale pre-revoke GET responses so they cannot resurrect revoked credentials", async () => {
    act(() => root.render(<Devices />));
    await flush();
    requests.shift()!.resolve(makeTokens("acctA"));
    await flush();

    // Start a retry/refresh GET via unmount-less sequence? Simulate by revoking while an older GET is still in flight:
    // Switch owner to owner-b -> triggers GET #1; immediately switch back? Better: start initial load, resolve with error,
    // click Retry twice so GET #1 stays pending while GET #2 resolves, then revoke!
    await act(async () => setOwner("owner-b"));
    await flush();
    const get1 = requests.filter((r) => r.method === "GET").at(-1)!;
    get1.reject(new Error("temporary"));
    await flush();

    const retryBtn = buttonsWithText(t("settings.retry"))[0]!;
    act(() => retryBtn.click());
    const staleGet = requests.filter((r) => r.method === "GET").at(-1)!;
    act(() => retryBtn.click());
    const freshGet = requests.filter((r) => r.method === "GET").at(-1)!;

    freshGet.resolve({
      current: "fresh-cur",
      online: ["fresh-cur"],
      tokens: [{ id: "fresh-cur", name: "Fresh Only", kind: "web", role: "full" }],
    });
    await flush();
    expect(host.textContent).toContain("Fresh Only");

    // Stale earlier GET resolves later with old device -> must be dropped!
    staleGet.resolve(makeTokens("staleRevoked"));
    await flush();
    expect(host.textContent).toContain("Fresh Only");
    expect(host.textContent).not.toContain("staleRevoked Phone");
  });

  it("preserves credential isolation and lock invariants across seeded random interleavings (MBT)", async () => {
    const hits = {
      singleDupBlocked: 0,
      bulkDupBlocked: 0,
      staleDeleteDropped: 0,
      staleGetDropped: 0,
      ownerSwitch: 0,
      abaOwnerSwitch: 0,
      unmountSettledSafely: 0,
      liveRevokeToasted: 0,
    };

    const owners = ["owner-a", "owner-b", "owner-c"];

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 7331);
      requests.length = 0;
      toasts.length = 0;
      currentOwner = owners[0]!;
      let prevOwner = "";
      let mounted = true;
      tagEpoch = 1;

      const renderDevices = () => {
        act(() => root.render(<Devices />));
      };

      renderDevices();
      await flush();

      for (let step = 0; step < 34; step++) {
        const roll = rng.int(100);
        if (!mounted) {
          if (requests.length > 0 && rng.bool(0.7)) {
            const [op] = requests.splice(rng.int(requests.length), 1);
            const toastsBefore = toasts.length;
            const reqsBefore = requests.length;
            if (rng.bool(0.4)) op!.reject(new Error("unmounted-err"));
            else op!.resolve(op!.method === "DELETE" ? {} : makeTokens(`unm-${seed}-${step}`));
            await flush();
            expect(toasts.length).toBe(toastsBefore);
            expect(requests.length).toBe(reqsBefore);
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.append(host);
            root = createRoot(host);
            mounted = true;
            tagEpoch += 1;
            renderDevices();
            await flush();
          }
          continue;
        }

        if (roll < 18) {
          const others = owners.filter((o) => o !== currentOwner);
          const next = prevOwner && prevOwner !== currentOwner && rng.bool(0.5) ? prevOwner : rng.pick(others);
          if (next === prevOwner) hits.abaOwnerSwitch += 1;
          prevOwner = currentOwner;
          tagEpoch += 1;
          await act(async () => setOwner(next));
          hits.ownerSwitch += 1;
          await flush();
        } else if (roll < 25) {
          act(() => root.unmount());
          host.remove();
          mounted = false;
          tagEpoch += 1;
        } else if (roll < 48) {
          // Single-device revoke double-click attempt (or prime live GET if not yet loaded).
          const revBtn = buttonsWithText(t("settings.revoke"))[0];
          if (revBtn && !revBtn.disabled) {
            act(() => revBtn.click());
            await flush();
            const confirm = buttonsWithText(t("settings.confirm_revoke"))[0];
            if (confirm && !confirm.disabled) {
              const before = requests.filter((r) => r.method === "DELETE").length;
              act(() => {
                confirm.click();
                confirm.click();
              });
              const after = requests.filter((r) => r.method === "DELETE").length;
              expect(after - before).toBeLessThanOrEqual(1);
              if (after - before === 1) hits.singleDupBlocked += 1;
              await flush();
            }
          } else {
            const liveGetIdx = requests.findIndex((r) => r.method === "GET" && r.epoch === tagEpoch);
            if (liveGetIdx >= 0) {
              const [op] = requests.splice(liveGetIdx, 1);
              op!.resolve(makeTokens(`tok-e${op!.epoch}`));
              await flush();
            }
          }
        } else if (roll < 68) {
          // Bulk browser revoke double-click attempt.
          const bulkBtn = buttonsWithText(t("settings.revoke_other_browsers"))[0];
          if (bulkBtn && !bulkBtn.disabled) {
            act(() => bulkBtn.click());
            await flush();
            const confirm = buttonsWithText(t("settings.confirm_revoke_other_browsers"))[0];
            if (confirm && !confirm.disabled) {
              const before = requests.filter((r) => r.method === "DELETE").length;
              act(() => {
                confirm.click();
                confirm.click();
              });
              const after = requests.filter((r) => r.method === "DELETE").length;
              expect(after - before).toBeLessThanOrEqual(1);
              if (after - before === 1) hits.bulkDupBlocked += 1;
              await flush();
            }
          }
        } else if (requests.length > 0) {
          const staleDelIdx = requests.findIndex((r) => r.method === "DELETE" && r.epoch !== tagEpoch);
          const staleIdx = staleDelIdx >= 0 ? staleDelIdx : requests.findIndex((r) => r.epoch !== tagEpoch);
          const idx = staleIdx >= 0 && rng.bool(0.6) ? staleIdx : rng.int(requests.length);
          const [op] = requests.splice(idx, 1);
          const isStale = op!.epoch !== tagEpoch;
          const fail = rng.bool(0.35);
          const marker = `tok-${seed}-${step}-e${op!.epoch}`;
          const toastsBefore = toasts.length;
          const reqsBefore = requests.length;

          if (fail) op!.reject(new Error(`err-${marker}`));
          else if (op!.method === "DELETE") op!.resolve({});
          else op!.resolve(makeTokens(marker));
          await flush();

          if (isStale) {
            expect(toasts.length).toBe(toastsBefore);
            expect(requests.length).toBe(reqsBefore);
            expect(host.textContent).not.toContain(`${marker} Phone`);
            if (op!.method === "DELETE") hits.staleDeleteDropped += 1;
            else hits.staleGetDropped += 1;
          } else if (op!.method === "DELETE" && toasts.length > toastsBefore) {
            hits.liveRevokeToasted += 1;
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

    expect(hits.singleDupBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.bulkDupBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.staleDeleteDropped).toBeGreaterThanOrEqual(3);
    expect(hits.staleGetDropped).toBeGreaterThanOrEqual(3);
    expect(hits.ownerSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.abaOwnerSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    expect(hits.liveRevokeToasted).toBeGreaterThanOrEqual(4);
  });
});
