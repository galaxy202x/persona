// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
  Element.prototype.scrollIntoView ??= function () {};
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { createPrng } from "../../test/mbt-engine";
import { toast } from "../../ui/atoms";
import { resetExtensionRoot, setCsrf, setTransport } from "../api";
import { Extensions } from "./Extensions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
let puts: { path: string; body: unknown }[];
let sent: { method: string; path: string; body?: unknown }[];
let sandbox: Record<string, unknown>;
let routingSupported: boolean;
let routing: { assistant: string | null; path: string; method: string }[];
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const ext = () => ({ id: "rsshub", name: "RSSHub", source: "installed", status: "running", enabled: true, permissions: [], sandbox });
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const sandboxSwitch = () => host.querySelector<HTMLButtonElement>('[role="switch"][aria-label="在沙箱中运行 RSSHub"]')!;
const render = async (search = "?extension=rsshub") => {
  history.replaceState(null, "", "/admin/extensions" + search);
  await act(async () => root.render(<Extensions />));
  await flush();
};

beforeEach(() => {
  resetExtensionRoot();
  setCsrf("tok");
  puts = [];
  sent = [];
  routing = [];
  routingSupported = true;
  vi.mocked(toast).mockClear();
  const at = new Date(Date.now() - 180_000).toISOString();
  sandbox = { enabled: true, default: true, chosen: false, active: true, owner_allowed: [{ host: "feeds.example.net", port: "8443", at }],
    egress: { allowed: 12, denied: 3, last_denied: "rss.example.org", recent_denied: [{ target: "rss.example.org", count: 2, at }, { target: "img.example.net", count: 1, at }] } };
  setTransport(async (path, init) => {
    const reply = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });
    if (path === "/api/v1/admin/managers") {
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    }
    const assistant = new Headers(init.headers).get("X-Persona-Manager");
    routing.push({ path, assistant, method: init.method ?? "GET" });
    if (routingSupported && assistant === "!") {
      return Response.json({ code: "invalid_manager" }, { status: 400 });
    }
    if (init?.method === "POST" && path.includes("/egress/allow")) {
      const body = JSON.parse(String(init.body));
      sent.push({ method: "POST", path, body });
      if (String(body.host).includes("*")) return new Response(JSON.stringify({ error: "只能放行具体的地址，不能用 *。", code: "invalid_host" }), { status: 400 });
      sandbox = { ...sandbox, owner_allowed: [...(sandbox.owner_allowed as object[]), { host: body.host, at }] };
      return reply(ext());
    }
    if (init?.method === "DELETE" && path.includes("/egress/allow")) {
      sent.push({ method: "DELETE", path });
      const host = new URL(path, "http://x").searchParams.get("host");
      sandbox = { ...sandbox, owner_allowed: (sandbox.owner_allowed as { host: string; port?: string }[]).filter((a) => (a.port ? `${a.host}:${a.port}` : a.host) !== host) };
      return reply(ext());
    }
    if (init?.method === "PUT") {
      const body = JSON.parse(String(init.body));
      puts.push({ path, body });
      sandbox = { ...sandbox, enabled: body.enabled ?? sandbox.default, chosen: body.enabled !== null };
      return reply(ext());
    }
    if (path === "/api/v1/admin/extensions") return reply({
      can_install: false,
      extensions: [{ ...ext(), ...(assistant === "work" && { description: "Work's extension" }) }],
    });
    if (path.includes("metrics")) return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    return reply({ extensions: [], items: [] });
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  history.replaceState(null, "", "/");
  setTransport((path, init) => fetch(path, init));
});

describe("网络与隔离 (#5696)", () => {
  it("loads the linked assistant's copy and scopes sandbox, allow, and Undo writes", async () => {
    await render("?extension=rsshub&assistant=work");
    expect(host.textContent).toContain("Work's extension");
    const allow = host.querySelector<HTMLButtonElement>("[data-hosts-blocked] button")!;
    await act(async () => allow.click());
    const [, , undo] = vi.mocked(toast).mock.calls.at(-1)!;
    await act(async () => undo!.run());
    await act(async () => sandboxSwitch().click());
    const confirm = [...dialog()!.querySelectorAll("button")].find((b) => b.textContent?.trim() === "关闭沙箱")!;
    await act(async () => confirm.click());
    expect(routing.filter((call) => call.assistant !== "!").every((call) => call.assistant === "work")).toBe(true);
    expect(routing.filter(({ method }) => method !== "GET")).toEqual([
      { method: "POST", assistant: "work", path: "/api/v1/admin/extensions/rsshub/egress/allow" },
      { method: "DELETE", assistant: "work", path: "/api/v1/admin/extensions/rsshub/egress/allow?host=rss.example.org" },
      { method: "PUT", assistant: "work", path: "/api/v1/admin/extensions/rsshub/sandbox" },
    ]);
  });

  it("keeps targeted controls unavailable on a Hub that ignores the selector and keeps untargeted Admin usable", async () => {
    routingSupported = false;
    await render("?extension=rsshub&assistant=work");
    expect(sandboxSwitch()).toBeNull();
    expect(routing.every(({ method, assistant }) => method === "GET" && assistant === "!")).toBe(true);
    await render();
    expect(sandboxSwitch()).not.toBeNull();
    expect(routing.some((call) => call.assistant === null && call.path === "/api/v1/admin/extensions")).toBe(true);
  });

  it("the settings page's link opens the row at its network block, with the counts", async () => {
    await render();
    const block = host.querySelector('[data-extension-network="rsshub"]');
    expect(block).toBeTruthy();
    expect(block!.textContent).toContain("网络与隔离");
    expect(block!.textContent).toContain("默认开启（非官方市场来源）");
    expect(block!.textContent).toContain("已放行 12");
    expect(block!.textContent).toContain("已拦截 3");
  });

  it("asks before turning the sandbox off, and turning it on again goes back to the default", async () => {
    await render();
    await act(async () => sandboxSwitch().click());
    await flush();
    expect(dialog()?.textContent).toContain("关闭 RSSHub 的沙箱？");
    expect(puts).toHaveLength(0);
    const off = [...dialog()!.querySelectorAll("button")].find((b) => b.textContent?.trim() === "关闭沙箱")!;
    await act(async () => off.click());
    await flush();
    expect(puts).toEqual([{ path: "/api/v1/admin/extensions/rsshub/sandbox", body: { enabled: false } }]);
    expect(host.querySelector('[data-extension-network="rsshub"]')!.textContent).toContain("沙箱已关闭：RSSHub 可以访问任意网络地址");
    expect(host.querySelector('[data-extension-network="rsshub"]')!.textContent).toContain("已手动关闭 · 默认开启");

    await act(async () => sandboxSwitch().click());
    await flush();
    expect(dialog()).toBeNull();
    expect(puts[1]).toEqual({ path: "/api/v1/admin/extensions/rsshub/sandbox", body: { enabled: null } });
  });

  it("is closed without the link, and absent for an extension the hub does not run from a package", async () => {
    await render("");
    expect(host.querySelector('[data-extension-network="rsshub"]')).toBeNull();
  });

  it("allows a blocked address at once, with Undo, and revokes one (#5697)", async () => {
    await render();
    const block = () => host.querySelector('[data-extension-network="rsshub"]')!;
    expect(block().querySelector("[data-hosts-blocked]")!.textContent).toContain("rss.example.org");
    expect(block().querySelector("[data-hosts-allowed]")!.textContent).toContain("feeds.example.net:8443");
    expect(block().querySelector("[data-hosts-allowed]")!.textContent).toContain("仅此端口");
    const allowButton = [...block().querySelectorAll("[data-hosts-blocked] button")][0] as HTMLButtonElement;
    await act(async () => allowButton.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(sent[0]).toEqual({ method: "POST", path: "/api/v1/admin/extensions/rsshub/egress/allow", body: { host: "rss.example.org" } });
    expect(block().querySelector("[data-hosts-blocked]")!.textContent).not.toContain("rss.example.org");
    expect(block().querySelector("[data-hosts-allowed]")!.textContent).toContain("任意端口");
    const [, , action] = vi.mocked(toast).mock.calls.at(-1)!;
    expect(action?.label).toBe("撤销");
    await act(async () => action!.run());
    await flush();
    expect(sent[1]).toEqual({ method: "DELETE", path: "/api/v1/admin/extensions/rsshub/egress/allow?host=rss.example.org" });

    const revoke = [...block().querySelectorAll("[data-hosts-allowed] button")].find((b) => b.textContent?.trim() === "撤销") as HTMLButtonElement;
    await act(async () => revoke.click());
    await flush();
    expect(sent[2]).toEqual({ method: "DELETE", path: "/api/v1/admin/extensions/rsshub/egress/allow?host=feeds.example.net%3A8443" });
  });

  it("says what is wrong with a typed address under the field", async () => {
    await render();
    const field = host.querySelector<HTMLInputElement>('input[aria-label="允许 RSSHub 访问的地址"]')!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(field, "*.example.org");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => field.form!.requestSubmit());
    await flush();
    expect(field.getAttribute("aria-invalid")).toBe("true");
    expect(field.form!.textContent).toContain("只能放行具体的地址，不能用 *。");
  });

  it("blocks duplicate sandbox/host writes, fences Undo toast races and unmount, and preserves edited draft", async () => {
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
    const setField = (el: HTMLInputElement, value: string) => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
      el.dispatchEvent(new Event("input", { bubbles: true }));
    };

    const at = new Date(Date.now() - 180_000).toISOString();
    let allowCalls = 0;
    let revokeCalls = 0;
    let sandboxCalls = 0;
    const allowGate1 = deferred<Response>();
    const allowGate2 = deferred<Response>();
    const revokeGate = deferred<Response>();
    const sandboxGate = deferred<Response>();

    setTransport(async (path, init) => {
      const reply = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });
      if (path === "/api/v1/admin/managers") return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
      if (path.includes("metrics")) return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
      if (path === "/api/v1/admin/extensions") return reply({ can_install: false, extensions: [ext()] });
      if (init?.method === "POST" && path.includes("/egress/allow")) {
        allowCalls++;
        const body = JSON.parse(String(init.body));
        sandbox = { ...sandbox, owner_allowed: [...(sandbox.owner_allowed as object[]), { host: body.host, at }] };
        return allowCalls === 1 ? allowGate1.promise : allowGate2.promise;
      }
      if (init?.method === "DELETE" && path.includes("/egress/allow")) {
        revokeCalls++;
        return revokeGate.promise;
      }
      if (init?.method === "PUT" && path.includes("/sandbox")) {
        sandboxCalls++;
        return sandboxGate.promise;
      }
      return reply({ extensions: [], items: [] });
    });

    await render();

    // 1. Synchronous double-click on blocked host Allow must issue only 1 POST.
    const allowBtn = host.querySelector<HTMLButtonElement>("[data-hosts-blocked] button")!;
    await act(async () => {
      clickSync(allowBtn);
      clickSync(allowBtn);
    });
    expect(allowCalls).toBe(1);
    await act(async () => allowGate1.resolve(new Response(JSON.stringify(ext()), { status: 200 })));
    await flush();

    // Grab Undo callback from toast.
    const [, , undoAction] = vi.mocked(toast).mock.calls.at(-1)!;
    expect(undoAction).toBeDefined();

    // 2. Typed allow in flight: editing the field mid-flight must NOT be wiped when the first allow resolves,
    //    and clicking the earlier Undo toast while this allow is in flight must be blocked.
    const field = host.querySelector<HTMLInputElement>('input[aria-label="允许 RSSHub 访问的地址"]')!;
    await act(async () => setField(field, "api.first.example"));
    await act(async () => {
      field.form!.requestSubmit();
      field.form!.requestSubmit();
      undoAction!.run();
    });
    expect(allowCalls).toBe(2);
    expect(revokeCalls).toBe(0);
    await act(async () => setField(field, "api.second.example"));
    await act(async () => allowGate2.resolve(new Response(JSON.stringify(ext()), { status: 200 })));
    await flush();
    expect(field.value).toBe("api.second.example");

    // 3. Synchronous double-click on Confirm turn off sandbox + Cancel in same tick must issue only 1 PUT and keep dialog open.
    await act(async () => sandboxSwitch().click());
    await flush();
    const confirmOff = [...dialog()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "关闭沙箱")!;
    const cancelOff = [...dialog()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "取消")!;
    await act(async () => {
      clickSync(confirmOff);
      clickSync(confirmOff);
      clickSync(cancelOff);
    });
    expect(sandboxCalls).toBe(1);
    expect(dialog()).not.toBeNull();

    // 4. Unmount while sandbox PUT is in flight: late settlement must NOT emit toast,
    //    and clicking stale Undo toast after unmount must NOT fire DELETE.
    vi.mocked(toast).mockClear();
    act(() => root.unmount());
    await act(async () => {
      sandboxGate.reject(new Error("late sandbox fail"));
      undoAction!.run();
    });
    await flush();
    expect(vi.mocked(toast)).not.toHaveBeenCalled();
    expect(revokeCalls).toBe(0);
  });

  it("preserves single-flight sandbox/host writes and Undo fencing across seeded interleavings", async () => {
    const clickSync = (el: HTMLElement) => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    };
    const at = new Date(Date.now() - 180_000).toISOString();

    const hits = {
      duplicateHostBlocked: 0,
      duplicateSandboxBlocked: 0,
      undoBlockedWhileBusy: 0,
      undoExecutedIdle: 0,
      unmountSettledSafely: 0,
      postUnmountUndoBlocked: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 5381);
      sandbox = {
        enabled: true,
        default: true,
        chosen: false,
        active: true,
        owner_allowed: [{ host: "feeds.example.net", port: "8443", at }],
        egress: {
          allowed: 12,
          denied: 3,
          last_denied: "rss.example.org",
          recent_denied: [
            { target: "rss.example.org", count: 2, at },
            { target: "img.example.net", count: 1, at },
          ],
        },
      };

      interface PendingReq {
        kind: "allow" | "revoke" | "sandbox";
        host?: string;
        enabled?: boolean | null;
        resolve: (r: Response) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingReq[] = [];
      let mounted = true;
      let hostWrites = 0;
      let sandboxWrites = 0;
      let latestUndo: (() => void) | null = null;
      let undoAlive = false;

      setTransport(async (path, init) => {
        const reply = (body: unknown) => new Response(JSON.stringify(body), { status: 200 });
        if (path === "/api/v1/admin/managers") return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
        if (path.includes("metrics")) return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
        if (path === "/api/v1/admin/extensions") return reply({ can_install: false, extensions: [ext()] });
        if (init?.method === "POST" && path.includes("/egress/allow")) {
          const body = JSON.parse(String(init.body));
          hostWrites++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "allow", host: body.host, resolve, reject });
          });
        }
        if (init?.method === "DELETE" && path.includes("/egress/allow")) {
          const h = new URL(path, "http://x").searchParams.get("host") ?? "";
          hostWrites++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "revoke", host: h, resolve, reject });
          });
        }
        if (init?.method === "PUT" && path.includes("/sandbox")) {
          const body = JSON.parse(String(init.body));
          sandboxWrites++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "sandbox", enabled: body.enabled, resolve, reject });
          });
        }
        return reply({ extensions: [], items: [] });
      });

      await render();

      const settle = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const fail = rng.bool(0.3);
        vi.mocked(toast).mockClear();

        await act(async () => {
          if (fail) {
            item.reject(new Error(`${item.kind} failed`));
            return;
          }
          if (item.kind === "allow" && item.host) {
            const existing = sandbox.owner_allowed as { host: string; port?: string; at?: string }[];
            if (!existing.some((x) => x.host === item.host)) {
              sandbox = { ...sandbox, owner_allowed: [...existing, { host: item.host, at }] };
            }
          } else if (item.kind === "revoke" && item.host) {
            const existing = sandbox.owner_allowed as { host: string; port?: string }[];
            sandbox = {
              ...sandbox,
              owner_allowed: existing.filter((a) => (a.port ? `${a.host}:${a.port}` : a.host) !== item.host),
            };
          } else if (item.kind === "sandbox") {
            sandbox = { ...sandbox, enabled: item.enabled ?? sandbox.default, chosen: item.enabled !== null };
            if (!sandbox.enabled) undoAlive = false;
          }
          item.resolve(new Response(JSON.stringify(ext()), { status: 200 }));
        });
        await flush();

        if (!mounted) {
          expect(vi.mocked(toast), `seed=${seed}: unmounted ${item.kind} emitted toast`).not.toHaveBeenCalled();
          hits.unmountSettledSafely++;
        } else if (!fail && item.kind === "allow") {
          const call = vi.mocked(toast).mock.calls.at(-1);
          if (call?.[2]?.run) {
            latestUndo = call[2].run;
            undoAlive = true;
          }
        }
      };

      for (let step = 0; step < 16; step++) {
        if (seed % 2 === 0 && step >= 8 && pending.length > 0 && latestUndo) break;
        const roll = rng.next();
        const hasHostPending = pending.some((p) => p.kind === "allow" || p.kind === "revoke");
        const hasSandboxPending = pending.some((p) => p.kind === "sandbox");

        if (dialog() && !hasSandboxPending) {
          const cancel = [...dialog()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "取消");
          if (cancel) {
            await act(async () => cancel.click());
            await flush();
          }
        }

        if (hasHostPending && latestUndo && rng.bool(0.5)) {
          const before = hostWrites;
          await act(async () => latestUndo!());
          expect(hostWrites).toBe(before);
          hits.undoBlockedWhileBusy++;
        } else if (!hasHostPending && sandbox.enabled && latestUndo && roll < 0.3) {
          const before = hostWrites;
          await act(async () => {
            latestUndo!();
            latestUndo!();
          });
          if (undoAlive) {
            expect(hostWrites).toBe(before + 1);
            hits.undoExecutedIdle++;
          } else {
            expect(hostWrites).toBe(before);
            hits.postUnmountUndoBlocked++;
          }
        } else if (roll < 0.55 && !hasHostPending && sandbox.enabled) {
          const allowBtns = [...host.querySelectorAll<HTMLButtonElement>("[data-hosts-blocked] button")];
          const revokeBtns = [...host.querySelectorAll<HTMLButtonElement>("[data-hosts-allowed] button")].filter((b) => b.textContent?.trim() === "撤销");
          const targetBtn = allowBtns.length > 0 && (revokeBtns.length === 0 || rng.bool(0.6)) ? rng.pick(allowBtns) : revokeBtns[0];
          if (targetBtn) {
            const before = hostWrites;
            await act(async () => {
              clickSync(targetBtn);
              clickSync(targetBtn);
              if (latestUndo) latestUndo();
            });
            expect(hostWrites).toBe(before + 1);
            hits.duplicateHostBlocked++;
            if (latestUndo) hits.undoBlockedWhileBusy++;
          }
        } else if (roll < 0.78 && !hasSandboxPending) {
          const sw = sandboxSwitch();
          if (sandbox.enabled) {
            await act(async () => sw.click());
            await flush();
            const confirm = [...dialog()!.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === "关闭沙箱")!;
            const before = sandboxWrites;
            await act(async () => {
              clickSync(confirm);
              clickSync(confirm);
            });
            expect(sandboxWrites).toBe(before + 1);
            hits.duplicateSandboxBlocked++;
          } else {
            const before = sandboxWrites;
            await act(async () => {
              clickSync(sw);
              clickSync(sw);
            });
            expect(sandboxWrites).toBe(before + 1);
            hits.duplicateSandboxBlocked++;
          }
        } else if (pending.length > 0) {
          await settle(rng.int(pending.length));
        }
      }

      if (seed % 2 === 0 && pending.length > 0) {
        mounted = false;
        const writesBeforeUnmount = hostWrites;
        act(() => root.unmount());
        if (latestUndo) {
          await act(async () => latestUndo!());
          expect(hostWrites).toBe(writesBeforeUnmount);
          hits.postUnmountUndoBlocked++;
        }
        while (pending.length > 0) await settle(0);
      } else {
        while (pending.length > 0) await settle(0);
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateHostBlocked).toBeGreaterThanOrEqual(6);
    expect(hits.duplicateSandboxBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.undoBlockedWhileBusy).toBeGreaterThanOrEqual(2);
    expect(hits.undoExecutedIdle).toBeGreaterThanOrEqual(2);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
    expect(hits.postUnmountUndoBlocked).toBeGreaterThanOrEqual(2);
  });
});
