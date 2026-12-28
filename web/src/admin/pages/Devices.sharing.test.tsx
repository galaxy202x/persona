// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { setCsrf, setTransport } from "../api";
import { share } from "../store";
import type { Device, OwnerSubject } from "../types";
import { toast } from "../../ui/atoms";
import { Devices } from "./Devices";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;

interface RecordedCall {
  method: string;
  path: string;
  body: Record<string, unknown>;
  csrf?: string;
}

const flush = async () => {
  for (let i = 0; i < 12; i++) await act(async () => { await Promise.resolve(); });
};

const rowOf = (name: string) => [...host.querySelectorAll("span.truncate")].find((s) => s.textContent === name)?.closest("div.flex-wrap") ?? null;
const dialog = () => document.body.querySelector('[role="dialog"]');
const findButton = (rootEl: ParentNode, label: string) =>
  [...rootEl.querySelectorAll("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);

beforeEach(() => {
  setCsrf("csrf-tok");
  share({ mesh: null });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  setCsrf("");
  share({ mesh: null });
});

describe("Devices sharing owner enrollment", () => {
  it("shows enrollment status, ineligible reasons, and the new-session attribution note", async () => {
    const subjects: OwnerSubject[] = [{ owner_subject: "sub-1", label: "我", revision: 1 }];
    const devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: "sub-1", binding_revision: 1, revoked: false, enrollable: false },
      },
      {
        id: "d-web", name: "Chrome", kind: "other", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
      {
        id: "d-watch", name: "Apple Watch", kind: "watch", role: "answer",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: false, ineligible_reason: "answer_only_credential" },
      },
      {
        id: "d-link", name: "Desktop Link", kind: "link", role: "link",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: false, ineligible_reason: "link_credential" },
      },
    ];
    setTransport(async (url) => {
      if (url === "/api/v1/admin/devices") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/password-login") return new Response(JSON.stringify({ enabled: false, configured: false, revision: "1" }), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    // Attribution note for newly started Claude / Codex sessions.
    expect(host.textContent).toContain("Claude");
    expect(host.textContent).toContain("Codex");
    expect(host.textContent).toContain("认领");

    // Enrolled phone shows owner label and no Allow sharing button.
    const phoneRow = rowOf("iPhone")!;
    expect(phoneRow.textContent).toContain("可分享");
    expect(phoneRow.textContent).toContain("我");
    expect(findButton(phoneRow, "允许分享")).toBeUndefined();

    // Eligible browser shows unbound tag and Allow sharing button.
    const webRow = rowOf("Chrome")!;
    expect(webRow.textContent).toContain("未登记分享");
    expect(findButton(webRow, "允许分享")).toBeTruthy();

    // Ineligible watch & link show reason and no Allow sharing button.
    const watchRow = rowOf("Apple Watch")!;
    expect(watchRow.textContent).toContain("不支持分享");
    expect(watchRow.textContent).toContain("只答");
    expect(findButton(watchRow, "允许分享")).toBeUndefined();

    const linkRow = rowOf("Desktop Link")!;
    expect(linkRow.textContent).toContain("不支持分享");
    expect(linkRow.textContent).toContain("Persona Link");
    expect(findButton(linkRow, "允许分享")).toBeUndefined();
  });

  it("creates a default owner subject when none exist and binds the device", async () => {
    const calls: RecordedCall[] = [];
    let subjects: OwnerSubject[] = [];
    let devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
    ];
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
        const created: OwnerSubject = { owner_subject: "sub-new", label: String(body.label), revision: 1 };
        subjects = [...subjects, created];
        return new Response(JSON.stringify(created), { status: 201 });
      }
      if (url === "/api/v1/admin/devices/d-phone/owner" && method === "PUT") {
        const sub = String(body.owner_subject);
        devices = devices.map((d) => (d.id === "d-phone" ? { ...d, sharing_owner: { owner_subject: sub, binding_revision: 1, revoked: false, enrollable: false } } : d));
        return new Response(JSON.stringify({ credential_id: "d-phone", owner_subject: sub, binding_revision: 1, revoked: false }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    await act(async () => findButton(rowOf("iPhone")!, "允许分享")!.click());
    await flush();

    const dlg = dialog()!;
    expect(dlg).toBeTruthy();
    const input = dlg.querySelector("input") as HTMLInputElement;
    expect(input.value).toBe("我");

    await act(async () => findButton(dlg, "允许分享")!.click());
    await flush();

    const postSub = calls.find((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects");
    const putOwner = calls.find((c) => c.method === "PUT" && c.path === "/api/v1/admin/devices/d-phone/owner");
    expect(postSub).toBeTruthy();
    expect(postSub!.csrf).toBe("csrf-tok");
    expect(postSub!.body.label).toBe("我");
    expect(String(postSub!.body.reason ?? "").length).toBeGreaterThan(0);

    expect(putOwner).toBeTruthy();
    expect(putOwner!.csrf).toBe("csrf-tok");
    expect(putOwner!.body.owner_subject).toBe("sub-new");
    expect(putOwner!.body.expected_revision).toBe(0);
    expect(String(putOwner!.body.reason ?? "").length).toBeGreaterThan(0);

    expect(rowOf("iPhone")!.textContent).toContain("可分享");
    expect(rowOf("iPhone")!.textContent).toContain("我");
  });

  it("reuses a newly created owner subject when the subsequent device bind fails and is retried", async () => {
    const calls: RecordedCall[] = [];
    let subjects: OwnerSubject[] = [];
    let putAttempts = 0;
    let devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
    ];
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : {};
      calls.push({ method, path: url, body });
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
        const created: OwnerSubject = { owner_subject: "sub-once", label: String(body.label), revision: 1 };
        subjects = [...subjects, created];
        return new Response(JSON.stringify(created), { status: 201 });
      }
      if (url === "/api/v1/admin/devices/d-phone/owner" && method === "PUT") {
        putAttempts++;
        if (putAttempts === 1) return new Response(JSON.stringify({ code: "enrollment_conflict", error: "conflict" }), { status: 409 });
        const sub = String(body.owner_subject);
        devices = devices.map((d) => (d.id === "d-phone" ? { ...d, sharing_owner: { owner_subject: sub, binding_revision: 1, revoked: false, enrollable: false } } : d));
        return new Response(JSON.stringify({ credential_id: "d-phone", owner_subject: sub, binding_revision: 1, revoked: false }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    await act(async () => findButton(rowOf("iPhone")!, "允许分享")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "允许分享")!.click());
    await flush();

    // Dialog stays open after PUT failure, switched to the already-created subject.
    expect(dialog()).toBeTruthy();
    await act(async () => findButton(dialog()!, "允许分享")!.click());
    await flush();

    expect(calls.filter((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects")).toHaveLength(1);
    expect(calls.filter((c) => c.method === "PUT" && c.path === "/api/v1/admin/devices/d-phone/owner")).toHaveLength(2);
    expect(rowOf("iPhone")!.textContent).toContain("可分享");
  });

  it("lets the administrator pick an existing owner subject without creating a duplicate", async () => {
    const calls: RecordedCall[] = [];
    const subjects: OwnerSubject[] = [
      { owner_subject: "sub-1", label: "我", revision: 1 },
      { owner_subject: "sub-2", label: "工作", revision: 1 },
    ];
    let devices: Device[] = [
      {
        id: "d-web", name: "Chrome", kind: "other", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
    ];
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : {};
      calls.push({ method, path: url, body });
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/devices/d-web/owner" && method === "PUT") {
        const sub = String(body.owner_subject);
        devices = devices.map((d) => (d.id === "d-web" ? { ...d, sharing_owner: { owner_subject: sub, binding_revision: 1, revoked: false, enrollable: false } } : d));
        return new Response(JSON.stringify({ credential_id: "d-web", owner_subject: sub, binding_revision: 1, revoked: false }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    await act(async () => findButton(rowOf("Chrome")!, "允许分享")!.click());
    await flush();

    const dlg = dialog()!;
    const workRadio = dlg.querySelector('input[type="radio"][value="sub-2"]') as HTMLInputElement;
    expect(workRadio).toBeTruthy();
    await act(async () => workRadio.click());
    await flush();

    await act(async () => findButton(dlg, "允许分享")!.click());
    await flush();

    expect(calls.some((c) => c.method === "POST" && c.path === "/api/v1/admin/owner-subjects")).toBe(false);
    const putOwner = calls.find((c) => c.method === "PUT" && c.path === "/api/v1/admin/devices/d-web/owner");
    expect(putOwner?.body.owner_subject).toBe("sub-2");
    expect(putOwner?.body.expected_revision).toBe(0);
    expect(rowOf("Chrome")!.textContent).toContain("工作");
  });

  it("requires explicit sign-out confirmation before withdrawing sharing enrollment", async () => {
    const calls: RecordedCall[] = [];
    const subjects: OwnerSubject[] = [{ owner_subject: "sub-1", label: "我", revision: 1 }];
    let devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: "sub-1", binding_revision: 1, revoked: false, enrollable: false },
      },
    ];
    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      const body = typeof init?.body === "string" && init.body ? (JSON.parse(init.body) as Record<string, unknown>) : {};
      const headers = (init?.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/devices/d-phone/owner" && method === "DELETE") {
        devices = [];
        return new Response(JSON.stringify({ credential_id: "d-phone", owner_subject: "sub-1", binding_revision: 2, revoked: true }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    await act(async () => findButton(rowOf("iPhone")!, "撤销分享")!.click());
    await flush();

    // Must explain that the device will be signed out and must not delete before confirmation.
    const dlg = dialog()!;
    expect(dlg).toBeTruthy();
    expect(dlg.textContent).toContain("退出登录");
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);

    // Canceling leaves the device untouched.
    await act(async () => findButton(dlg, "取消")!.click());
    await flush();
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);

    // Reopening and confirming calls DELETE .../owner with expected_revision and CSRF.
    await act(async () => findButton(rowOf("iPhone")!, "撤销分享")!.click());
    await flush();
    await act(async () => findButton(dialog()!, "撤销并退出登录")!.click());
    await flush();

    const del = calls.find((c) => c.method === "DELETE" && c.path === "/api/v1/admin/devices/d-phone/owner");
    expect(del).toBeTruthy();
    expect(del!.csrf).toBe("csrf-tok");
    expect(del!.body.expected_revision).toBe(1);
    expect(String(del!.body.reason ?? "").length).toBeGreaterThan(0);
    expect(rowOf("iPhone")).toBeNull();
  });

  it("directs administrators to the primary hub on member hubs", async () => {
    share({
      mesh: {
        role: "member",
        center: { hub_id: "c1", name: "书房", online: true },
        term: 1,
        hubs: [],
      },
    });
    setTransport(async (url) => {
      if (url === "/api/v1/admin/devices" || url === "/api/v1/admin/owner-subjects") {
        return new Response(JSON.stringify({ code: "member_hub", error: "managed by primary" }), { status: 409 });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    expect(host.textContent).toContain("中心服务器");
    expect(host.textContent).toContain("允许分享");
    expect(findButton(host, "允许分享")).toBeUndefined();
  });

  it("falls back to per-device owner lookup on hubs that omit sharing_owner", async () => {
    const subjects: OwnerSubject[] = [{ owner_subject: "sub-legacy", label: "我", revision: 1 }];
    const devices: Device[] = [
      { id: "d-phone", name: "Legacy Phone", kind: "phone", role: "full" },
      { id: "d-web", name: "Legacy Browser", kind: "other", role: "full" },
    ];
    setTransport(async (url) => {
      if (url === "/api/v1/admin/devices") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/devices/d-phone/owner") return new Response(JSON.stringify({ credential_id: "d-phone", owner_subject: "sub-legacy", binding_revision: 1, revoked: false }), { status: 200 });
      if (url === "/api/v1/admin/devices/d-web/owner") return new Response(JSON.stringify({ credential_id: "d-web", owner_subject: null, binding_revision: 0, revoked: false }), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    expect(rowOf("Legacy Phone")!.textContent).toContain("可分享");
    expect(rowOf("Legacy Phone")!.textContent).toContain("我");
    expect(rowOf("Legacy Browser")!.textContent).toContain("未登记分享");
    expect(findButton(rowOf("Legacy Browser")!, "允许分享")).toBeTruthy();
  });

  it("shows automatic QR enrollment badge and approving device on Devices page", async () => {
    const subjects: OwnerSubject[] = [{ owner_subject: "sub-sole", label: "我", revision: 1 }];
    const devices: Device[] = [
      {
        id: "d-web-auto",
        name: "Work Browser",
        kind: "web",
        role: "full",
        sharing_owner: {
          owner_subject: "sub-sole",
          binding_revision: 1,
          revoked: false,
          enrollable: false,
          auto_enrolled: true,
          approved_by_device_name: "Owner iPhone",
        },
      },
    ];
    setTransport(async (url) => {
      if (url === "/api/v1/admin/devices") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects") return new Response(JSON.stringify({ subjects }), { status: 200 });
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    const row = rowOf("Work Browser")!;
    expect(row).toBeTruthy();
    expect(row.textContent).toContain("可分享 · 我");
    expect(row.textContent).toContain("自动登记");
    expect(row.textContent).toContain("由「Owner iPhone」扫码批准");
  });

  it("prevents duplicate owner-subject creation on rapid form submit + click and drops post-unmount toasts", async () => {
    vi.mocked(toast).mockClear();
    let resolveSubject!: (r: Response) => void;
    let resolveWithdraw!: (r: Response) => void;
    let postSubjectCount = 0;
    let withdrawCount = 0;
    const subjects: OwnerSubject[] = [];
    const devices: Device[] = [
      {
        id: "d-phone", name: "iPhone", kind: "phone", role: "full",
        sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true },
      },
      {
        id: "d-ipad", name: "iPad", kind: "phone", role: "full",
        sharing_owner: { owner_subject: "sub-existing", binding_revision: 1, revoked: false, enrollable: false },
      },
    ];

    setTransport(async (url, init) => {
      const method = init?.method ?? "GET";
      if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
      if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
        postSubjectCount++;
        return new Promise<Response>((resolve) => { resolveSubject = resolve; });
      }
      if (url === "/api/v1/admin/devices/d-ipad/owner" && method === "DELETE") {
        withdrawCount++;
        return new Promise<Response>((resolve) => { resolveWithdraw = resolve; });
      }
      return new Response("{}", { status: 200 });
    });

    await act(async () => root.render(<Devices />));
    await flush();

    // Open EnrollDialog and fire form submit + Allow button click in the same tick before re-render.
    await act(async () => findButton(rowOf("iPhone")!, "允许分享")!.click());
    await flush();
    const dlg = dialog()!;
    const form = dlg.querySelector("form")!;
    const submitBtn = findButton(dlg, "允许分享")!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      submitBtn.click();
    });
    expect(postSubjectCount).toBe(1);

    // Unmount while createOwnerSubject is still pending: late rejection must not toast.
    act(() => root.unmount());
    await act(async () => resolveSubject(new Response(JSON.stringify({ error: "late-boom" }), { status: 500 })));
    await flush();
    expect(vi.mocked(toast)).not.toHaveBeenCalled();

    // Remount and test WithdrawDialog duplicate submit + unmount fencing.
    root = createRoot(host);
    await act(async () => root.render(<Devices />));
    await flush();
    await act(async () => findButton(rowOf("iPad")!, "撤销分享")!.click());
    await flush();
    const withdrawBtn = findButton(dialog()!, "撤销并退出登录")!;
    await act(async () => {
      withdrawBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      withdrawBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    expect(withdrawCount).toBe(1);

    act(() => root.unmount());
    await act(async () => resolveWithdraw(new Response(JSON.stringify({ credential_id: "d-ipad", owner_subject: "sub-existing", binding_revision: 2, revoked: true }), { status: 200 })));
    await flush();
    expect(vi.mocked(toast)).not.toHaveBeenCalled();
  });

  it("enforces busy and mount/epoch fencing across seeded enroll, withdraw, revoke, and unmount interleavings", async () => {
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
      duplicateEnrollBlocked: 0,
      duplicateWithdrawBlocked: 0,
      duplicateRevokeBlocked: 0,
      unmountWhilePendingSuppressedToast: 0,
      enrollCompleted: 0,
      withdrawCompleted: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = mulberry32(seed * 7919);
      vi.mocked(toast).mockClear();

      type OpKind = "subject" | "enroll" | "withdraw" | "revoke";
      interface PendingOp {
        kind: OpKind;
        deviceId?: string;
        mountedAtStart: boolean;
        resolve: (r: Response) => void;
      }

      const pending: PendingOp[] = [];
      let mounted = true;
      let subjectCount = 0;
      let enrollCount = 0;
      let withdrawCount = 0;
      let revokeCount = 0;

      const subjects: OwnerSubject[] = [{ owner_subject: "sub-1", label: "Owner", revision: 1 }];
      const devices: Device[] = [
        { id: "d-1", name: "Phone One", kind: "phone", role: "full", sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true } },
        { id: "d-2", name: "Phone Two", kind: "phone", role: "full", sharing_owner: { owner_subject: "sub-1", binding_revision: 1, revoked: false, enrollable: false } },
        { id: "d-3", name: "Phone Three", kind: "phone", role: "full", sharing_owner: { owner_subject: null, binding_revision: 0, revoked: false, enrollable: true } },
      ];

      setTransport(async (url, init) => {
        const method = init?.method ?? "GET";
        if (url === "/api/v1/admin/devices" && method === "GET") return new Response(JSON.stringify({ devices }), { status: 200 });
        if (url === "/api/v1/admin/owner-subjects" && method === "GET") return new Response(JSON.stringify({ subjects }), { status: 200 });
        if (url === "/api/v1/admin/owner-subjects" && method === "POST") {
          subjectCount++;
          return new Promise<Response>((resolve) => { pending.push({ kind: "subject", mountedAtStart: mounted, resolve }); });
        }
        const ownerMatch = url.match(/^\/api\/v1\/admin\/devices\/([^/]+)\/owner$/);
        if (ownerMatch && method === "PUT") {
          enrollCount++;
          return new Promise<Response>((resolve) => { pending.push({ kind: "enroll", deviceId: ownerMatch[1], mountedAtStart: mounted, resolve }); });
        }
        if (ownerMatch && method === "DELETE") {
          withdrawCount++;
          return new Promise<Response>((resolve) => { pending.push({ kind: "withdraw", deviceId: ownerMatch[1], mountedAtStart: mounted, resolve }); });
        }
        const devMatch = url.match(/^\/api\/v1\/admin\/devices\/([^/]+)$/);
        if (devMatch && method === "DELETE") {
          revokeCount++;
          return new Promise<Response>((resolve) => { pending.push({ kind: "revoke", deviceId: devMatch[1], mountedAtStart: mounted, resolve }); });
        }
        return new Response("{}", { status: 200 });
      });

      await act(async () => root.render(<Devices />));
      await flush();

      for (let step = 0; step < 6; step++) {
        if (!mounted) break;
        const roll = rng();
        if (roll < 0.3 && !dialog()) {
          const row = rowOf("Phone One");
          const btn = row ? findButton(row, "允许分享") : undefined;
          if (btn) {
            await act(async () => btn.click());
            await flush();
            const dlg = dialog();
            const form = dlg?.querySelector("form");
            const allow = dlg ? findButton(dlg, "允许分享") : undefined;
            if (form && allow) {
              const before = enrollCount + subjectCount;
              await act(async () => {
                form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
                allow.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
              });
              expect(enrollCount + subjectCount).toBe(before + 1);
              hits.duplicateEnrollBlocked++;
            }
          }
        } else if (roll < 0.58 && !dialog()) {
          const row = rowOf("Phone Two");
          const btn = row ? findButton(row, "撤销分享") : undefined;
          if (btn) {
            await act(async () => btn.click());
            await flush();
            const dlg = dialog();
            const confirmBtn = dlg ? findButton(dlg, "撤销并退出登录") : undefined;
            if (confirmBtn) {
              const before = withdrawCount;
              await act(async () => {
                confirmBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
                confirmBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
              });
              expect(withdrawCount).toBe(before + 1);
              hits.duplicateWithdrawBlocked++;
            }
          }
        } else if (roll < 0.8 && !dialog() && !pending.some((p) => p.kind === "revoke" && p.deviceId === "d-3")) {
          const row = rowOf("Phone Three");
          const btn = row ? findButton(row, "撤销") : undefined;
          if (btn) {
            await act(async () => btn.click());
            await flush();
            const confirmBtn = findButton(row!, "撤销");
            if (confirmBtn) {
              const before = revokeCount;
              await act(async () => {
                confirmBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
                confirmBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
              });
              expect(revokeCount).toBe(before + 1);
              hits.duplicateRevokeBlocked++;
            }
          }
        } else if (pending.length > 0 && rng() < 0.45) {
          // Unmount mid-flight; settling remaining ops must produce 0 toasts.
          mounted = false;
          vi.mocked(toast).mockClear();
          act(() => root.unmount());
          break;
        } else if (pending.length > 0) {
          const idx = Math.floor(rng() * pending.length);
          const [op] = pending.splice(idx, 1);
          const fail = rng() < 0.25;
          await act(async () => {
            if (fail) {
              op.resolve(new Response(JSON.stringify({ error: "transient" }), { status: 500 }));
            } else if (op.kind === "enroll") {
              hits.enrollCompleted++;
              op.resolve(new Response(JSON.stringify({ credential_id: op.deviceId, owner_subject: "sub-1", binding_revision: 1, revoked: false }), { status: 200 }));
            } else if (op.kind === "withdraw") {
              hits.withdrawCompleted++;
              op.resolve(new Response(JSON.stringify({ credential_id: op.deviceId, owner_subject: "sub-1", binding_revision: 2, revoked: true }), { status: 200 }));
            } else if (op.kind === "revoke") {
              op.resolve(new Response(JSON.stringify({ ok: true }), { status: 200 }));
            } else {
              op.resolve(new Response(JSON.stringify({ owner_subject: "sub-new", label: "Owner", revision: 1 }), { status: 201 }));
            }
          });
          await flush();
        }
      }

      // Drain any pending operations
      while (pending.length > 0) {
        const op = pending.shift()!;
        const toastsBefore = vi.mocked(toast).mock.calls.length;
        await act(async () => {
          op.resolve(new Response(JSON.stringify({ error: "late" }), { status: 500 }));
        });
        await flush();
        if (!mounted) {
          expect(vi.mocked(toast).mock.calls.length).toBe(toastsBefore);
          hits.unmountWhilePendingSuppressedToast++;
        }
      }

      if (mounted) act(() => root.unmount());
      root = createRoot(host);
    }

    expect(hits.duplicateEnrollBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateWithdrawBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateRevokeBlocked).toBeGreaterThanOrEqual(3);
    expect(hits.unmountWhilePendingSuppressedToast).toBeGreaterThanOrEqual(3);
    expect(hits.enrollCompleted + hits.withdrawCompleted).toBeGreaterThanOrEqual(2);
  });
});
