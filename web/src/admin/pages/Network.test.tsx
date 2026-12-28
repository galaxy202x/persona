// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
vi.mock("../webauthn", () => ({
  webAuthnBrowserSupported: () => true,
  registerAdminSecurityKey: vi.fn(),
}));

import { toast } from "../../ui/atoms";
import { setCsrf, setTransport } from "../api";
import { share } from "../store";
import type { NetworkView, WebAuthnCredential, WebAuthnCredentialsResponse } from "../types";
import { registerAdminSecurityKey } from "../webauthn";
import { Network } from "./Network";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 12; i++) await act(async () => { await Promise.resolve(); });
};
const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
const areaSetter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
const setInput = (el: HTMLInputElement, value: string) => {
  act(() => {
    setter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};
const setArea = (el: HTMLTextAreaElement, value: string) => {
  act(() => {
    areaSetter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

const baseNetwork = (patch: Partial<NetworkView> = {}): NetworkView => ({
  public_url: "http://hub.example.com:18660",
  public_url_from_env: false,
  listen: ":18660",
  advertise: ["https://hub.example.com:18662"],
  advertise_ipv6: false,
  advertise_lan: true,
  tls: { listen: ":18662", port: 18662, fp: "abcdef1234567890" },
  restart: { required: false, reasons: [] },
  endpoints: [],
  security: { trusted_cidrs: [], allow_public_plaintext: false },
  admin: { access: "any", cidrs: [], session_hours: 24, from_env: false, container: false },
  you: { address: "127.0.0.1", tls: false, allowed: { any: true, lan: true, loopback: true, cidrs: true } },
  ...patch,
});

const baseKeys = (): WebAuthnCredentialsResponse => ({
  supported: true,
  credentials: [
    {
      id: "key-1",
      name: "YubiKey",
      transports: ["usb"],
      backup_eligible: false,
      backup_state: false,
      created_at: "2026-11-01T00:00:00Z",
      clone_warning: false,
    },
  ],
});

beforeEach(() => {
  vi.mocked(toast).mockClear();
  vi.mocked(registerAdminSecurityKey).mockReset();
  setCsrf("csrf-tok");
  share({ restart: { required: false, reasons: [] }, tls: null });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  setCsrf("");
  share({ restart: { required: false, reasons: [] }, tls: null });
});

describe("Network admin page mutation fencing and public URL sync", () => {
  it("syncs PublicCard fields after saving trimmed values so Save/Revert clear dirty state, and prevents duplicate PUTs", async () => {
    let publicPuts = 0;
    let resolvePut!: (r: Response) => void;
    const view = baseNetwork();
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      if (url === "/api/v1/admin/network" && method === "GET") return new Response(JSON.stringify(view), { status: 200 });
      if (url === "/api/v1/admin/webauthn/credentials" && method === "GET") return new Response(JSON.stringify(baseKeys()), { status: 200 });
      if (url === "/api/v1/admin/network/public" && method === "PUT") {
        publicPuts++;
        return new Promise<Response>((resolve) => { resolvePut = resolve; });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Network />));
    await flush();

    const urlInput = host.querySelector<HTMLInputElement>('input[placeholder="http://hub.example.com:18660"]')!;
    const advArea = host.querySelector<HTMLTextAreaElement>('textarea[placeholder="https://hub.example.com:18662"]')!;
    expect(urlInput).toBeTruthy();
    setInput(urlInput, "  https://new.example.com:18660  ");
    setArea(advArea, "https://new.example.com:18662\n\n");

    const saveBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "保存") as HTMLButtonElement;
    expect(saveBtn.disabled).toBe(false);

    // Synchronous double-click must send only one PUT.
    await act(async () => {
      saveBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      saveBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    expect(publicPuts).toBe(1);

    const updated = baseNetwork({ public_url: "https://new.example.com:18660", advertise: ["https://new.example.com:18662"] });
    await act(async () => resolvePut(new Response(JSON.stringify(updated), { status: 200 })));
    await flush();

    expect(urlInput.value).toBe("https://new.example.com:18660");
    expect(advArea.value).toBe("https://new.example.com:18662");
    expect(saveBtn.disabled).toBe(true);
  });

  it("prevents PasswordCard double-submit from sending a second doomed POST and drops post-unmount toasts", async () => {
    let pwPosts = 0;
    let resolvePw!: (r: Response) => void;
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      if (url === "/api/v1/admin/network" && method === "GET") return new Response(JSON.stringify(baseNetwork()), { status: 200 });
      if (url === "/api/v1/admin/webauthn/credentials" && method === "GET") return new Response(JSON.stringify(baseKeys()), { status: 200 });
      if (url === "/api/v1/admin/password" && method === "POST") {
        pwPosts++;
        return new Promise<Response>((resolve) => { resolvePw = resolve; });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Network />));
    await flush();

    const pwInputs = [...host.querySelectorAll<HTMLInputElement>('input[type="password"]')];
    expect(pwInputs).toHaveLength(3);
    setInput(pwInputs[0]!, "old-password-1");
    setInput(pwInputs[1]!, "new-password-123");
    setInput(pwInputs[2]!, "new-password-123");

    const form = pwInputs[0]!.closest("form")!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(pwPosts).toBe(1);

    // Unmount mid-flight: late response must not emit toast.
    act(() => root.unmount());
    await act(async () => resolvePw(new Response(JSON.stringify({ ok: true }), { status: 200 })));
    await flush();
    expect(vi.mocked(toast)).not.toHaveBeenCalled();
  });

  it("enforces synchronous busyRef and unmount fencing across seeded Network card mutations", async () => {
    const mulberry32 = (seed: number) => {
      let state = seed >>> 0;
      return () => {
        state = (state + 0x6d2b79f5) >>> 0;
        let value = state;
        value = Math.imul(value ^ (value >>> 15), value | 1);
        value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
        return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
      };
    };

    const hits = {
      accessDupBlocked: 0,
      publicDupBlocked: 0,
      passwordDupBlocked: 0,
      keyAddRemoveRaceBlocked: 0,
      unmountSuppressedToast: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = mulberry32(seed * 7919);
      vi.mocked(toast).mockClear();
      vi.mocked(registerAdminSecurityKey).mockReset();

      type Kind = "access" | "public" | "password" | "key-add" | "key-del";
      const pending: { kind: Kind; resolve: (r: Response) => void; resolveVoid?: () => void }[] = [];
      let mounted = true;
      let accessCount = 0;
      let publicCount = 0;
      let passwordCount = 0;
      let keyAddCount = 0;
      let keyDelCount = 0;
      const curView = baseNetwork();

      vi.mocked(registerAdminSecurityKey).mockImplementation((name: string) => {
        keyAddCount++;
        return new Promise<WebAuthnCredential>((resolve) => {
          const resolveKey = () =>
            resolve({
              id: `key-${seed}`,
              name,
              transports: ["usb"],
              backup_eligible: false,
              backup_state: false,
              created_at: "2026-11-01T00:00:00Z",
            });
          pending.push({ kind: "key-add", resolve: resolveKey, resolveVoid: resolveKey });
        });
      });

      setTransport(async (url, init) => {
        const method = init?.method ?? "GET";
        if (url === "/api/v1/admin/network" && method === "GET") return new Response(JSON.stringify(curView), { status: 200 });
        if (url === "/api/v1/admin/webauthn/credentials" && method === "GET") return new Response(JSON.stringify(baseKeys()), { status: 200 });
        if (url === "/api/v1/admin/network/access" && method === "PUT") {
          accessCount++;
          return new Promise<Response>((resolve) => { pending.push({ kind: "access", resolve }); });
        }
        if (url === "/api/v1/admin/network/public" && method === "PUT") {
          publicCount++;
          return new Promise<Response>((resolve) => { pending.push({ kind: "public", resolve }); });
        }
        if (url === "/api/v1/admin/password" && method === "POST") {
          passwordCount++;
          return new Promise<Response>((resolve) => { pending.push({ kind: "password", resolve }); });
        }
        if (url.startsWith("/api/v1/admin/webauthn/credentials/") && method === "DELETE") {
          keyDelCount++;
          return new Promise<Response>((resolve) => { pending.push({ kind: "key-del", resolve }); });
        }
        return new Response("{}", { status: 200 });
      });

      await act(async () => root.render(<Network />));
      await flush();

      const pick = seed % 4;
      if (pick === 0) {
        // AccessCard double-click
        const radios = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
        const lanRadio = radios.find((r) => r.textContent?.includes("lan"))!;
        act(() => lanRadio.click());
        await flush();
        const applyBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "应用") as HTMLButtonElement;
        await act(async () => {
          applyBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
          applyBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
        });
        expect(accessCount).toBe(1);
        hits.accessDupBlocked++;
      } else if (pick === 1) {
        // PublicCard double-click
        const urlInput = host.querySelector<HTMLInputElement>('input[placeholder="http://hub.example.com:18660"]')!;
        setInput(urlInput, `https://s${seed}.example.com:18660`);
        const saveBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "保存") as HTMLButtonElement;
        await act(async () => {
          saveBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
          saveBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
        });
        expect(publicCount).toBe(1);
        hits.publicDupBlocked++;
      } else if (pick === 2) {
        // PasswordCard double-submit
        const pwInputs = [...host.querySelectorAll<HTMLInputElement>('input[type="password"]')];
        setInput(pwInputs[0]!, "old-pass-1");
        setInput(pwInputs[1]!, "new-pass-123");
        setInput(pwInputs[2]!, "new-pass-123");
        const form = pwInputs[0]!.closest("form")!;
        await act(async () => {
          form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
          form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
        });
        expect(passwordCount).toBe(1);
        hits.passwordDupBlocked++;
      } else {
        // SecurityKeysCard simultaneous add + remove race
        const removeBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "移除") as HTMLButtonElement;
        const addBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("添加安全密钥")) as HTMLButtonElement;
        const addForm = addBtn.closest("form")!;
        await act(async () => {
          if (rng() < 0.5) {
            removeBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
            removeBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
            addForm.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
          } else {
            addForm.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
            addForm.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
            removeBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
          }
        });
        expect(keyAddCount + keyDelCount).toBe(1);
        hits.keyAddRemoveRaceBlocked++;
      }

      if (rng() < 0.6) {
        mounted = false;
        vi.mocked(toast).mockClear();
        act(() => root.unmount());
      }

      while (pending.length > 0) {
        const op = pending.shift()!;
        const toastsBefore = vi.mocked(toast).mock.calls.length;
        await act(async () => {
          if (op.resolveVoid) op.resolveVoid();
          else op.resolve(new Response(JSON.stringify(curView), { status: 200 }));
        });
        await flush();
        if (!mounted) {
          expect(vi.mocked(toast).mock.calls.length).toBe(toastsBefore);
          hits.unmountSuppressedToast++;
        }
      }

      if (mounted) act(() => root.unmount());
      root = createRoot(host);
    }

    expect(hits.accessDupBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.publicDupBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.passwordDupBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.keyAddRemoveRaceBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSuppressedToast).toBeGreaterThanOrEqual(4);
  });
});
