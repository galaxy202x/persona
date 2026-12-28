// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const webauthnMock = vi.hoisted(() => ({
  signInWithAdminSecurityKey: vi.fn(),
  webAuthnBrowserSupported: vi.fn(() => true),
}));
vi.mock("../webauthn", () => webauthnMock);
import { initI18n } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";
import { setCsrf, setTransport } from "../api";
import { adminCatalog } from "../catalog";
import type { AdminState } from "../types";
import { Login, Setup } from "./Auth";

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

const setInput = (el: HTMLInputElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

const clickSync = (el: HTMLElement) => {
  el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
};

const submitSync = (form: HTMLFormElement) => {
  form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
};

const baseState = (over: Partial<AdminState> = {}): AdminState => ({
  password_set: false,
  logged_in: false,
  can_setup: true,
  setup_code_required: false,
  hub_name: "Test Hub",
  version: "1.0.0",
  webauthn_supported: true,
  webauthn_count: 1,
  ...over,
});

beforeEach(async () => {
  await initI18n("en", adminCatalog);
  setCsrf("");
  webauthnMock.signInWithAdminSecurityKey.mockReset();
  webauthnMock.webAuthnBrowserSupported.mockReturnValue(true);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setTransport((url, init) => fetch(url, init));
  setCsrf("");
});

describe("Admin Auth Setup and Login fencing", () => {
  it("deduplicates synchronous Setup submits and suppresses post-unmount onDone/CSRF updates", async () => {
    const gate = deferred<Response>();
    let setupCalls = 0;
    const onDone = vi.fn();

    setTransport(async (url, init) => {
      if (url.endsWith("/setup") && init.method === "POST") {
        setupCalls++;
        if (setupCalls === 1) return gate.promise;
        return new Response(JSON.stringify({ code: "already_set", error: "already set" }), { status: 409 });
      }
      return new Response("{}", { status: 404 });
    });

    await act(async () => root.render(<Setup state={baseState()} onDone={onDone} />));
    const inputs = host.querySelectorAll<HTMLInputElement>('input[type="password"]');
    await act(async () => {
      setInput(inputs[0]!, "correct-horse-99");
      setInput(inputs[1]!, "correct-horse-99");
    });

    const form = host.querySelector<HTMLFormElement>("form")!;
    await act(async () => {
      submitSync(form);
      submitSync(form);
    });
    expect(setupCalls).toBe(1);

    // Unmounting before settlement must suppress onDone.
    act(() => root.unmount());
    await act(async () => gate.resolve(new Response(JSON.stringify({ ...baseState(), password_set: true, logged_in: true, csrf: "csrf-1" }), { status: 200 })));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
  });

  it("blocks concurrent password + security key sign-in and suppresses post-unmount settlements", async () => {
    const loginGate = deferred<Response>();
    const keyGate = deferred<AdminState>();
    let loginCalls = 0;
    const onDone = vi.fn();

    setTransport(async (url, init) => {
      if (url.endsWith("/login") && init.method === "POST") {
        loginCalls++;
        return loginGate.promise;
      }
      return new Response("{}", { status: 404 });
    });
    webauthnMock.signInWithAdminSecurityKey.mockImplementation(() => keyGate.promise);

    await act(async () => root.render(<Login state={baseState({ password_set: true })} onDone={onDone} />));
    const pwInput = host.querySelector<HTMLInputElement>('input[type="password"]')!;
    await act(async () => setInput(pwInput, "admin-password"));

    const form = host.querySelector<HTMLFormElement>("form")!;
    const keyBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.type === "button")!;

    // Synchronous double-submit + security key click must issue only ONE /login and ZERO security key calls.
    await act(async () => {
      submitSync(form);
      submitSync(form);
      clickSync(keyBtn);
    });
    expect(loginCalls).toBe(1);
    expect(webauthnMock.signInWithAdminSecurityKey).toHaveBeenCalledTimes(0);

    // Reject login, then test security key click + password submit race.
    await act(async () => loginGate.resolve(new Response(JSON.stringify({ error: "wrong password" }), { status: 401 })));
    await flush();

    await act(async () => setInput(pwInput, "admin-password-2"));
    await act(async () => {
      clickSync(keyBtn);
      clickSync(keyBtn);
      submitSync(form);
    });
    expect(webauthnMock.signInWithAdminSecurityKey).toHaveBeenCalledTimes(1);
    expect(loginCalls).toBe(1);

    // Unmount while security key sign-in is pending: late resolution must NOT call onDone.
    act(() => root.unmount());
    await act(async () => keyGate.resolve({ ...baseState(), password_set: true, logged_in: true, csrf: "csrf-key" }));
    await flush();
    expect(onDone).not.toHaveBeenCalled();
  });

  it("enforces mutual exclusion and unmount fencing across seeded Setup and Login interleavings", async () => {
    const hits = {
      setupDuplicateBlocked: 0,
      loginPasswordDuplicateBlocked: 0,
      loginKeyVsPasswordBlocked: 0,
      loginSuccessCount: 0,
      setupSuccessCount: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 4099);
      const isSetup = seed % 2 === 1;
      const onDone = vi.fn();

      interface PendingAuth {
        kind: "setup" | "password" | "webauthn";
        resolve: (value: unknown) => void;
        reject: (err: unknown) => void;
      }

      const pending: PendingAuth[] = [];
      let mounted = true;
      let totalIssued = 0;

      setTransport(async (url, init) => {
        if (init.method === "POST" && (url.endsWith("/setup") || url.endsWith("/login"))) {
          totalIssued++;
          const kind = url.endsWith("/setup") ? "setup" : "password";
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind, resolve: resolve as (v: unknown) => void, reject });
          });
        }
        return new Response("{}", { status: 404 });
      });
      webauthnMock.signInWithAdminSecurityKey.mockImplementation(() => {
        totalIssued++;
        return new Promise<AdminState>((resolve, reject) => {
          pending.push({ kind: "webauthn", resolve: resolve as (v: unknown) => void, reject });
        });
      });

      await act(async () => {
        root.render(
          isSetup
            ? <Setup state={baseState()} onDone={onDone} />
            : <Login state={baseState({ password_set: true })} onDone={onDone} />,
        );
      });

      const fillInputs = async () => {
        if (isSetup) {
          const inputs = host.querySelectorAll<HTMLInputElement>('input[type="password"]');
          await act(async () => {
            setInput(inputs[0]!, "long-enough-pw");
            setInput(inputs[1]!, "long-enough-pw");
          });
        } else {
          const pwInput = host.querySelector<HTMLInputElement>('input[type="password"]')!;
          await act(async () => setInput(pwInput, "secret-pw"));
        }
      };

      const settle = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const fail = rng.bool(0.5);
        const doneBefore = onDone.mock.calls.length;
        await act(async () => {
          if (item.kind === "webauthn") {
            if (fail) item.reject(new DOMException("cancelled", "NotAllowedError"));
            else item.resolve({ ...baseState(), password_set: true, logged_in: true, csrf: `csrf-${seed}` });
          } else if (fail) {
            if (item.kind === "setup" && rng.bool(0.35)) {
              item.resolve(new Response(JSON.stringify({ code: "already_set", error: "already set" }), { status: 409 }));
            } else {
              item.resolve(new Response(JSON.stringify({ error: "auth failed" }), { status: 401 }));
            }
          } else {
            item.resolve(new Response(JSON.stringify({ ...baseState(), password_set: true, logged_in: true, csrf: `csrf-${seed}` }), { status: 200 }));
          }
        });
        await flush();

        if (!mounted) {
          expect(onDone.mock.calls.length, `seed=${seed}: unmounted ${item.kind} called onDone`).toBe(doneBefore);
          hits.unmountSettledSafely++;
        } else if (!fail) {
          expect(onDone.mock.calls.length).toBe(doneBefore + 1);
          if (item.kind === "setup") hits.setupSuccessCount++;
          else hits.loginSuccessCount++;
        }
      };

      for (let step = 0; step < 10; step++) {
        if (seed % 4 < 2 && step >= 4 && pending.length > 0) break;
        if (pending.length === 0) {
          await fillInputs();
          const form = host.querySelector<HTMLFormElement>("form")!;
          const before = totalIssued;
          if (isSetup) {
            await act(async () => {
              submitSync(form);
              submitSync(form);
            });
            expect(totalIssued).toBe(before + 1);
            hits.setupDuplicateBlocked++;
          } else if (rng.bool(0.5)) {
            const keyBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.type === "button")!;
            await act(async () => {
              submitSync(form);
              submitSync(form);
              clickSync(keyBtn);
            });
            expect(totalIssued).toBe(before + 1);
            hits.loginPasswordDuplicateBlocked++;
            hits.loginKeyVsPasswordBlocked++;
          } else {
            const keyBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.type === "button")!;
            await act(async () => {
              clickSync(keyBtn);
              clickSync(keyBtn);
              submitSync(form);
            });
            expect(totalIssued).toBe(before + 1);
            hits.loginKeyVsPasswordBlocked++;
          }
        } else {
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

    expect(hits.setupDuplicateBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.loginPasswordDuplicateBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.loginKeyVsPasswordBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.setupSuccessCount).toBeGreaterThanOrEqual(4);
    expect(hits.loginSuccessCount).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(4);
  });
});
