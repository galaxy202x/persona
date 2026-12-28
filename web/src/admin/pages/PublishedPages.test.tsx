// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({
    matches: false,
    media,
    addEventListener() {},
    removeEventListener() {},
  })) as typeof window.matchMedia;
});
const toastMock = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: toastMock,
}));
import { initI18n, t } from "../../i18n";
import { createPrng } from "../../test/mbt-engine";
import { setCsrf, setTransport } from "../api";
import { adminCatalog } from "../catalog";
import { share } from "../store";
import type { AdminArtifactsListResponse } from "../types";
import { PublishedPages } from "./PublishedPages";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface RecordedCall {
  method: string;
  path: string;
  body?: Record<string, unknown>;
  csrf?: string;
}

const SAMPLE_LIST: AdminArtifactsListResponse = {
  enabled: true,
  public_origin: "https://pages.example.com",
  mode: "path",
  default_network: "standard",
  paused: false,
  pause_reason: "",
  pause_updated_at: null as string | null,
  storage_bytes: 1_572_864,
  blob_count: 14,
  limits: {
    max_site_bytes: 20_971_520,
    max_file_bytes: 10_485_760,
    max_files_per_site: 200,
    max_active_per_owner: 50,
    max_versions_per_site: 20,
    max_pending_drafts_per_owner: 10,
    max_total_hub_bytes: 536_870_912,
  },
  artifacts: [
    {
      artifact_id: "art_1",
      owner_subject: "sub_alice",
      owner_label: "Alice",
      title: "Q2 Status Board",
      status: "active",
      expired: false,
      current_version: 3,
      revision: 6,
      network_level: "standard",
      allow_downloads: false,
      total_bytes: 42_000,
      file_count: 5,
      auto_update_enabled: true,
      view_count: 31,
      expires_at: "2026-12-14T00:00:00Z",
      created_at: "2026-12-01T10:00:00Z",
      updated_at: "2026-12-06T12:00:00Z",
    },
    {
      artifact_id: "art_2",
      owner_subject: "sub_bob",
      owner_label: "Bob",
      title: "Open Network Tool",
      status: "active",
      expired: false,
      current_version: 1,
      revision: 2,
      network_level: "open",
      allow_downloads: true,
      total_bytes: 18_400,
      file_count: 2,
      auto_update_enabled: false,
      view_count: 8,
      expires_at: null,
      created_at: "2026-12-02T09:00:00Z",
      updated_at: "2026-12-02T09:00:00Z",
    },
    {
      artifact_id: "art_3",
      owner_subject: "sub_alice",
      owner_label: "Alice",
      title: "Revoked Draft Demo",
      status: "revoked",
      expired: false,
      current_version: 1,
      revision: 3,
      network_level: "offline",
      allow_downloads: false,
      total_bytes: 4_096,
      file_count: 1,
      auto_update_enabled: false,
      view_count: 2,
      revoked_at: "2026-12-05T15:00:00Z",
      revoked_by_kind: "admin",
      revoked_reason: "Prior audit takedown",
      created_at: "2026-12-01T08:00:00Z",
      updated_at: "2026-12-05T15:00:00Z",
    },
  ],
};

let host: HTMLDivElement;
let root: Root;

async function flush() {
  for (let i = 0; i < 12; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

function jsonResponse(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

beforeEach(async () => {
  await initI18n("en", adminCatalog);
  toastMock.mockClear();
  setCsrf("csrf-admin-1");
  share({ mesh: { role: "center", peers: [] } as never });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("Admin PublishedPages", () => {
  it("renders unconfigured notice when artifacts.public_origin is not set", async () => {
    setTransport((url) => {
      if (url === "/api/v1/admin/artifacts") {
        return jsonResponse({ ...SAMPLE_LIST, enabled: false, public_origin: "", artifacts: [] });
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    expect(host.textContent).toContain(t("admin-pages-published.disabled_title"));
  });

  it("shows member-hub read-only notice on member_hub 409", async () => {
    setTransport(() => jsonResponse({ code: "member_hub", error: "managed by center" }, 409));

    act(() => root.render(<PublishedPages />));
    await flush();

    expect(host.textContent).toContain(t("admin-pages-published.member_detail"));
  });

  it("renders tokenless inventory without exposing any public links, and pauses/resumes globally", async () => {
    const calls: RecordedCall[] = [];
    let state = structuredClone(SAMPLE_LIST);

    setTransport((url, init) => {
      const method = (init.method ?? "GET").toUpperCase();
      const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      const headers = (init.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/artifacts" && method === "GET") {
        return jsonResponse(state);
      }
      if (url === "/api/v1/admin/artifacts/pause" && method === "PUT") {
        const paused = Boolean(body?.paused);
        const reason = String(body?.reason ?? "");
        const updatedAt = "2026-12-06T20:00:00Z";
        state = { ...state, paused, pause_reason: reason, pause_updated_at: updatedAt };
        return jsonResponse({ paused, pause_reason: reason, pause_updated_at: updatedAt });
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    expect(host.textContent).toContain("Q2 Status Board");
    expect(host.textContent).toContain("Alice");
    expect(host.textContent).toContain("Open Network Tool");
    expect(host.textContent).toContain("Prior audit takedown");
    expect(host.textContent).toContain(t("admin-pages-published.no_links_note"));
    // Privacy invariant: zero published site links (/s/) or preview links (/p/) anywhere in DOM.
    expect(host.innerHTML).not.toContain("/s/");
    expect(host.innerHTML).not.toContain("/p/");

    // Pause all public pages with a reason
    const pauseBtn = host.querySelector<HTMLButtonElement>('[data-action="open-pause"]')!;
    act(() => pauseBtn.click());
    await flush();

    const reasonInput = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>('[role="dialog"] input, [role="dialog"] textarea')!;
    act(() => {
      const proto = reasonInput instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(reasonInput, "Emergency maintenance");
      reasonInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    const confirmPause = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-pause"]')!;
    act(() => confirmPause.click());
    await flush();

    const pauseCall = calls.find((c) => c.path === "/api/v1/admin/artifacts/pause" && c.method === "PUT");
    expect(pauseCall).toEqual({
      method: "PUT",
      path: "/api/v1/admin/artifacts/pause",
      body: { paused: true, reason: "Emergency maintenance" },
      csrf: "csrf-admin-1",
    });
    expect(host.textContent).toContain("Emergency maintenance");

    // Resume publishing
    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-action="resume-publishing"]')!;
    act(() => resumeBtn.click());
    await flush();

    const resumeCall = calls.filter((c) => c.path === "/api/v1/admin/artifacts/pause")[1];
    expect(resumeCall?.body).toEqual({ paused: false, reason: "" });
  });

  it("forces an active page offline only when a non-empty reason is supplied", async () => {
    const calls: RecordedCall[] = [];
    let state = structuredClone(SAMPLE_LIST);

    setTransport((url, init) => {
      const method = (init.method ?? "GET").toUpperCase();
      const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      const headers = (init.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/artifacts" && method === "GET") return jsonResponse(state);
      if (url === "/api/v1/admin/artifacts/art_2/revoke" && method === "POST") {
        const reason = String(body?.reason ?? "");
        state = {
          ...state,
          artifacts: state.artifacts.map((a) =>
            a.artifact_id === "art_2"
              ? { ...a, status: "revoked", revoked_by_kind: "admin", revoked_reason: reason, revoked_at: "2026-12-06T20:10:00Z" }
              : a,
          ),
        };
        return jsonResponse({ artifact_id: "art_2", status: "revoked", reason });
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    const forceOfflineBtn = host.querySelector<HTMLButtonElement>('[data-action="force-offline"][data-artifact-id="art_2"]')!;
    act(() => forceOfflineBtn.click());
    await flush();

    // Confirm button must be disabled while reason is blank
    const confirmRevoke = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-force-offline"]')!;
    expect(confirmRevoke.disabled).toBe(true);

    const reasonInput = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>('[role="dialog"] input, [role="dialog"] textarea')!;
    act(() => {
      const proto = reasonInput instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(reasonInput, "Leaked internal report");
      reasonInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    expect(confirmRevoke.disabled).toBe(false);
    act(() => confirmRevoke.click());
    await flush();

    const revokeCall = calls.find((c) => c.path === "/api/v1/admin/artifacts/art_2/revoke");
    expect(revokeCall).toEqual({
      method: "POST",
      path: "/api/v1/admin/artifacts/art_2/revoke",
      body: { reason: "Leaked internal report" },
      csrf: "csrf-admin-1",
    });
    expect(host.textContent).toContain("Leaked internal report");
  });

  it("permanently deletes a revoked page only with a non-empty reason and expected_revision", async () => {
    const calls: RecordedCall[] = [];
    let state = structuredClone(SAMPLE_LIST);

    setTransport((url, init) => {
      const method = (init.method ?? "GET").toUpperCase();
      const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      const headers = (init.headers ?? {}) as Record<string, string>;
      calls.push({ method, path: url, body, csrf: headers["X-Persona-CSRF"] });

      if (url === "/api/v1/admin/artifacts" && method === "GET") return jsonResponse(state);
      if (url === "/api/v1/admin/artifacts/art_3/permanent-delete" && method === "POST") {
        const reason = String(body?.reason ?? "");
        state = {
          ...state,
          artifacts: state.artifacts.filter((a) => a.artifact_id !== "art_3"),
        };
        return jsonResponse({
          artifact_id: "art_3",
          deleted: true,
          reason,
          audit_id: "99",
          notified_credentials: 1,
        });
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    // Permanent delete is shown ONLY on already-revoked art_3, never on active art_1 or art_2.
    expect(host.querySelector('[data-action="permanent-delete"][data-artifact-id="art_1"]')).toBeNull();
    expect(host.querySelector('[data-action="permanent-delete"][data-artifact-id="art_2"]')).toBeNull();
    const deleteBtn = host.querySelector<HTMLButtonElement>('[data-action="permanent-delete"][data-artifact-id="art_3"]');
    expect(deleteBtn).not.toBeNull();

    act(() => deleteBtn!.click());
    await flush();

    const dialog = document.body.querySelector('[role="dialog"]');
    expect(dialog?.textContent).toContain("Revoked Draft Demo");
    expect(dialog?.textContent).toContain("Alice");

    // Confirm button stays disabled until a non-empty reason is entered.
    const confirmBtn = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-permanent-delete"]')!;
    expect(confirmBtn.disabled).toBe(true);

    const reasonInput = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>('[role="dialog"] input, [role="dialog"] textarea')!;
    act(() => {
      const proto = reasonInput instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(reasonInput, "Retention cleanup");
      reasonInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    expect(confirmBtn.disabled).toBe(false);
    act(() => confirmBtn.click());
    await flush();

    const deleteCall = calls.find((c) => c.path === "/api/v1/admin/artifacts/art_3/permanent-delete");
    expect(deleteCall).toEqual({
      method: "POST",
      path: "/api/v1/admin/artifacts/art_3/permanent-delete",
      body: { expected_revision: 3, reason: "Retention cleanup" },
      csrf: "csrf-admin-1",
    });
    expect(host.textContent).not.toContain("Revoked Draft Demo");
    expect(host.textContent).toContain("Q2 Status Board");
  });

  it("shows hub-wide and per-page page-data totals only without exposing keys or values", async () => {
    const withState: AdminArtifactsListResponse = {
      ...structuredClone(SAMPLE_LIST),
      state_bytes: 31_744,
      state_key_count: 25,
      limits: {
        ...SAMPLE_LIST.limits,
        max_state_total_hub_bytes: 1_073_741_824,
      },
      artifacts: SAMPLE_LIST.artifacts.map((a, i) => ({
        ...a,
        state_bytes: i === 0 ? 18_432 : i === 1 ? 0 : 13_312,
        state_key_count: i === 0 ? 14 : i === 1 ? 0 : 11,
      })),
    };

    setTransport((url) => {
      if (url === "/api/v1/admin/artifacts") return jsonResponse(withState);
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    // Hub total line shows bytes / hub limit and key count
    expect(host.querySelector('[data-admin-state-total]')?.textContent).toContain("31 KB / 1.00 GB");
    expect(host.textContent).toContain("25");
    // Per-page totals shown on rows; 0-data page shows 0 B
    expect(host.querySelector('[data-admin-artifact-state="art_1"]')?.textContent).toContain("18 KB");
    expect(host.querySelector('[data-admin-artifact-state="art_1"]')?.textContent).toContain("14");
    expect(host.querySelector('[data-admin-artifact-state="art_2"]')?.textContent).toContain("0 B");
    expect(host.querySelector('[data-admin-artifact-state="art_3"]')?.textContent).toContain("13 KB");
    // Admin must never render any link or data-inspection button
    expect(host.querySelector('[data-action="open-state"]')).toBeNull();
    expect(host.innerHTML).not.toContain("/state");
  });

  it("blocks duplicate pause/resume/revoke/permanent-delete submits and suppresses post-unmount side effects", async () => {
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
    const typeReason = (val: string) => {
      const inputEl = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>('[role="dialog"] input, [role="dialog"] textarea')!;
      const proto = inputEl instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(inputEl, val);
      inputEl.dispatchEvent(new Event("input", { bubbles: true }));
    };

    let state = structuredClone(SAMPLE_LIST);
    let pauseCalls = 0;
    let resumeCalls = 0;
    let revokeCalls = 0;
    let deleteCalls = 0;
    let getCalls = 0;
    const pauseGate = deferred<Response>();
    const resumeGate = deferred<Response>();
    const revokeGate = deferred<Response>();
    const deleteGate = deferred<Response>();

    setTransport((url, init) => {
      const method = (init.method ?? "GET").toUpperCase();
      const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : undefined;
      if (url === "/api/v1/admin/artifacts" && method === "GET") {
        getCalls++;
        return jsonResponse(state);
      }
      if (url === "/api/v1/admin/artifacts/pause" && method === "PUT") {
        if (body?.paused) {
          pauseCalls++;
          return pauseGate.promise;
        }
        resumeCalls++;
        return resumeGate.promise;
      }
      if (url === "/api/v1/admin/artifacts/art_2/revoke" && method === "POST") {
        revokeCalls++;
        return revokeGate.promise;
      }
      if (url === "/api/v1/admin/artifacts/art_3/permanent-delete" && method === "POST") {
        deleteCalls++;
        return deleteGate.promise;
      }
      return jsonResponse({});
    });

    act(() => root.render(<PublishedPages />));
    await flush();

    // 1. Synchronous double-click on Confirm Pause must issue only one PUT /pause.
    act(() => host.querySelector<HTMLButtonElement>('[data-action="open-pause"]')!.click());
    await flush();
    const confirmPause = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-pause"]')!;
    await act(async () => {
      clickSync(confirmPause);
      clickSync(confirmPause);
    });
    expect(pauseCalls).toBe(1);
    await act(async () => pauseGate.resolve(new Response(JSON.stringify({ paused: true, pause_reason: "", pause_updated_at: "2026-12-06T20:00:00Z" }), { status: 200 })));
    await flush();

    // 2. Synchronous double-click on Resume must issue only one PUT /pause.
    const resumeBtn = host.querySelector<HTMLButtonElement>('[data-action="resume-publishing"]')!;
    await act(async () => {
      clickSync(resumeBtn);
      clickSync(resumeBtn);
    });
    expect(resumeCalls).toBe(1);
    await act(async () => resumeGate.resolve(new Response(JSON.stringify({ paused: false, pause_reason: "", pause_updated_at: "2026-12-06T20:01:00Z" }), { status: 200 })));
    await flush();

    // 3. Synchronous double-click on Force Offline confirm must issue only one POST /revoke.
    act(() => host.querySelector<HTMLButtonElement>('[data-action="force-offline"][data-artifact-id="art_2"]')!.click());
    await flush();
    act(() => typeReason("Security audit"));
    await flush();
    const confirmRevoke = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-force-offline"]')!;
    await act(async () => {
      clickSync(confirmRevoke);
      clickSync(confirmRevoke);
    });
    expect(revokeCalls).toBe(1);
    await act(async () => revokeGate.resolve(new Response(JSON.stringify({ artifact_id: "art_2", status: "revoked", revision: 3, reason: "Security audit" }), { status: 200 })));
    await flush();

    // 4. Synchronous form submit + button click on Permanent Delete must issue only one POST /permanent-delete.
    act(() => host.querySelector<HTMLButtonElement>('[data-action="permanent-delete"][data-artifact-id="art_3"]')!.click());
    await flush();
    act(() => typeReason("Cleanup"));
    await flush();
    const form = document.body.querySelector<HTMLFormElement>('[role="dialog"] form')!;
    const confirmDelete = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-permanent-delete"]')!;
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      clickSync(confirmDelete);
    });
    expect(deleteCalls).toBe(1);

    // 5. Unmount while permanent delete is in flight and reject with 409: must NOT emit toast or reload.
    toastMock.mockClear();
    const getsBeforeUnmount = getCalls;
    act(() => root.unmount());
    await act(async () => deleteGate.resolve(new Response(JSON.stringify({ code: "revision_conflict", error: "stale revision" }), { status: 409 })));
    await flush();
    expect(toastMock).not.toHaveBeenCalled();
    expect(getCalls).toBe(getsBeforeUnmount);
  });

  it("maintains single-flight kill-switch, revoke, and permanent-delete fencing across seeded interleavings", async () => {
    const clickSync = (el: HTMLElement) => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    };
    const typeReason = (val: string) => {
      const inputEl = document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>('[role="dialog"] input, [role="dialog"] textarea')!;
      const proto = inputEl instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
      Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(inputEl, val);
      inputEl.dispatchEvent(new Event("input", { bubbles: true }));
    };

    const hits = {
      duplicatePauseBlocked: 0,
      duplicateResumeBlocked: 0,
      duplicateRevokeBlocked: 0,
      duplicateDeleteBlocked: 0,
      closeBlockedDuringFlight: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 6133);
      const state = structuredClone(SAMPLE_LIST);
      state.artifacts.push({
        ...SAMPLE_LIST.artifacts[2]!,
        artifact_id: "art_4",
        title: "Second Revoked Site",
      });

      interface PendingOp {
        kind: "pause" | "resume" | "revoke" | "delete";
        id?: string;
        resolve: (r: Response) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingOp[] = [];
      let mounted = true;
      let pauseWrites = 0;
      let resumeWrites = 0;
      let revokeWrites = 0;
      let deleteWrites = 0;

      setTransport((url, init) => {
        const method = (init.method ?? "GET").toUpperCase();
        const body = typeof init.body === "string" && init.body ? JSON.parse(init.body) : undefined;
        if (url === "/api/v1/admin/artifacts" && method === "GET") return jsonResponse(state);
        if (url === "/api/v1/admin/artifacts/pause" && method === "PUT") {
          const isPause = Boolean(body?.paused);
          if (isPause) pauseWrites++;
          else resumeWrites++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: isPause ? "pause" : "resume", resolve, reject });
          });
        }
        const revokeMatch = /^\/api\/v1\/admin\/artifacts\/([^/]+)\/revoke$/.exec(url);
        if (revokeMatch && method === "POST") {
          revokeWrites++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "revoke", id: revokeMatch[1], resolve, reject });
          });
        }
        const deleteMatch = /^\/api\/v1\/admin\/artifacts\/([^/]+)\/permanent-delete$/.exec(url);
        if (deleteMatch && method === "POST") {
          deleteWrites++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ kind: "delete", id: deleteMatch[1], resolve, reject });
          });
        }
        return jsonResponse({});
      });

      act(() => root.render(<PublishedPages />));
      await flush();

      const settle = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const fail = rng.bool(0.35);
        toastMock.mockClear();
        await act(async () => {
          if (fail) {
            if (item.kind === "delete" && rng.bool(0.5)) {
              item.resolve(new Response(JSON.stringify({ code: "revision_conflict", error: "conflict" }), { status: 409 }));
            } else {
              item.reject(new Error(`${item.kind} fail`));
            }
          } else if (item.kind === "pause" || item.kind === "resume") {
            state.paused = item.kind === "pause";
            item.resolve(new Response(JSON.stringify({ paused: state.paused, pause_reason: "", pause_updated_at: "2026-12-06T20:00:00Z" }), { status: 200 }));
          } else if (item.kind === "revoke") {
            item.resolve(new Response(JSON.stringify({ artifact_id: item.id, status: "revoked", revision: 9, reason: "audit" }), { status: 200 }));
          } else {
            item.resolve(new Response(JSON.stringify({ artifact_id: item.id, deleted: true }), { status: 200 }));
          }
        });
        await flush();
        if (!mounted) {
          expect(toastMock, `seed=${seed}: unmounted ${item.kind} emitted toast`).not.toHaveBeenCalled();
          hits.unmountSettledSafely++;
        }
      };

      for (let step = 0; step < 12; step++) {
        if (seed % 2 === 0 && step >= 4 && pending.length > 0) break;
        const roll = rng.next();
        const hasDialog = document.body.querySelector('[role="dialog"]') !== null;
        const hasPausePending = pending.some((p) => p.kind === "pause" || p.kind === "resume");
        const hasRevokePending = pending.some((p) => p.kind === "revoke");
        const hasDeletePending = pending.some((p) => p.kind === "delete");

        if (hasDialog && pending.length === 0) {
          const cancel = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === t("common.cancel"));
          if (cancel) {
            act(() => cancel.click());
            await flush();
          }
          continue;
        }

        if (!hasDialog && roll < 0.3 && !hasPausePending) {
          const openPause = host.querySelector<HTMLButtonElement>('[data-action="open-pause"]');
          const resumeBtn = host.querySelector<HTMLButtonElement>('[data-action="resume-publishing"]');
          if (openPause) {
            act(() => openPause.click());
            await flush();
            const confirm = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-pause"]')!;
            const cancel = [...document.body.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === t("common.cancel"))!;
            const before = pauseWrites;
            await act(async () => {
              clickSync(confirm);
              clickSync(confirm);
              clickSync(cancel);
            });
            expect(pauseWrites).toBe(before + 1);
            expect(document.body.querySelector('[role="dialog"]')).not.toBeNull();
            hits.duplicatePauseBlocked++;
            hits.closeBlockedDuringFlight++;
          } else if (resumeBtn) {
            const before = resumeWrites;
            await act(async () => {
              clickSync(resumeBtn);
              clickSync(resumeBtn);
            });
            expect(resumeWrites).toBe(before + 1);
            hits.duplicateResumeBlocked++;
          }
        } else if (!hasDialog && roll < 0.55 && !hasRevokePending) {
          const revokeBtns = [...host.querySelectorAll<HTMLButtonElement>('[data-action="force-offline"]')];
          if (revokeBtns.length > 0) {
            act(() => rng.pick(revokeBtns).click());
            await flush();
            act(() => typeReason("Audit action"));
            await flush();
            const confirm = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-force-offline"]')!;
            const before = revokeWrites;
            await act(async () => {
              clickSync(confirm);
              clickSync(confirm);
            });
            expect(revokeWrites).toBe(before + 1);
            hits.duplicateRevokeBlocked++;
          }
        } else if (!hasDialog && roll < 0.8 && !hasDeletePending) {
          const deleteBtns = [...host.querySelectorAll<HTMLButtonElement>('[data-action="permanent-delete"]')];
          if (deleteBtns.length > 0) {
            act(() => rng.pick(deleteBtns).click());
            await flush();
            act(() => typeReason("Retention purge"));
            await flush();
            const confirm = document.body.querySelector<HTMLButtonElement>('[data-action="confirm-permanent-delete"]')!;
            const form = document.body.querySelector<HTMLFormElement>('[role="dialog"] form')!;
            const before = deleteWrites;
            await act(async () => {
              form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
              clickSync(confirm);
            });
            expect(deleteWrites).toBe(before + 1);
            hits.duplicateDeleteBlocked++;
          }
        } else if (pending.length > 0) {
          await settle(rng.int(pending.length));
        }
      }

      if (seed % 2 === 0 && pending.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (pending.length > 0) await settle(0);
      } else {
        while (pending.length > 0) await settle(0);
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicatePauseBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateResumeBlocked).toBeGreaterThanOrEqual(2);
    expect(hits.duplicateRevokeBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateDeleteBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.closeBlockedDuringFlight).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(2);
  });
});
