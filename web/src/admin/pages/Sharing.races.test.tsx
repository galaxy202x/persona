// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { initI18n, t } from "../../i18n";
import { setCsrf, setTransport } from "../api";
import { adminCatalog } from "../catalog";
import { share } from "../store";
import type { AdminMachine, AdminOwnerOverviewResponse, AdminSessionsResponse, OwnershipInspection } from "../types";
import { Sharing } from "./Sharing";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => { resolve = r; });
  return { promise, resolve };
}

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 12; i++) await act(async () => { await Promise.resolve(); });
};

const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

const topDialog = () => [...document.body.querySelectorAll('[role="dialog"]')].at(-1) ?? null;

const exactButton = (rootEl: ParentNode, label: string) =>
  [...rootEl.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

const setFieldValue = async (el: HTMLInputElement | HTMLTextAreaElement, value: string) => {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")!.set!;
  await act(async () => {
    setter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
  });
};

const MACHINES: AdminMachine[] = [
  { id: "workstation", name: "Workstation", kind: "local", online: true, state: "active" },
];

const TWO_UNBOUND_SESSIONS: AdminSessionsResponse = {
  machine: { id: "workstation", name: "Workstation", online: true },
  total: 2,
  sessions: [
    {
      machine_id: "workstation",
      machine_name: "Workstation",
      session_id: "sess-a",
      title: "Alpha Session",
      agent: "claude",
      status: "idle",
      updated_at: new Date().toISOString(),
      owner_subject: null,
      owner_revision: 0,
    },
    {
      machine_id: "workstation",
      machine_name: "Workstation",
      session_id: "sess-b",
      title: "Beta Session",
      agent: "codex",
      status: "idle",
      updated_at: new Date().toISOString(),
      owner_subject: null,
      owner_revision: 0,
    },
  ],
};

const makeInspection = (id: string, previewText: string): OwnershipInspection => ({
  verification_id: `ver-${id}`,
  verification_version: `v-${id}`,
  incarnation: `inc-${id}`,
  owner_subject: null,
  owner_revision: 0,
  source_kind: "claude",
  complete: true,
  message_count: 2,
  preview: [{ message_id: `m-${id}`, role: "user", text: previewText }],
  expires_at: new Date(Date.now() + 5 * 60_000).toISOString(),
});

beforeEach(async () => {
  await initI18n("zh-Hans", adminCatalog);
  setCsrf("csrf-tok");
  history.replaceState(null, "", "/admin/sharing");
  share({ mesh: null, restart: { required: false, reasons: [] }, canRestart: false, tls: undefined, hubName: "", startedAt: "", hubId: "" });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  setCsrf("");
  vi.restoreAllMocks();
});

describe("Sharing dialog race and double-submit guards", () => {
  it("ignores stale inspectSessionOwnership response from session A after switching to session B", async () => {
    const inspectA = deferred<Response>();
    const inspectB = deferred<Response>();
    const overview: AdminOwnerOverviewResponse = {
      subjects: [{ owner_subject: "sub-1", label: "Alice", revision: 1, devices: [], sessions: [], shares: [] }],
    };

    setTransport(async (url) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      if (path === "/owner-subjects/overview") return reply(overview);
      if (path === "/machines") return reply({ machines: MACHINES, tls: true, restart: { required: false, reasons: [] } });
      if (path === "/sessions") return reply(TWO_UNBOUND_SESSIONS);
      if (path === "/sessions/workstation/sess-a/ownership-inspection") return inspectA.promise;
      if (path === "/sessions/workstation/sess-b/ownership-inspection") return inspectB.promise;
      return reply({});
    });

    history.replaceState(null, "", "/admin/sharing?tab=claim");
    act(() => root.render(<Sharing />));
    await flush();

    const reviewBtns = [...host.querySelectorAll<HTMLButtonElement>("button")].filter(
      (b) => b.textContent?.trim() === t("admin-pages-sharing.review_and_claim"),
    );
    expect(reviewBtns).toHaveLength(2);

    // Open inspection for Session A, cancel while pending, then open Session B.
    await act(async () => reviewBtns[0]!.click());
    await flush();
    await act(async () => exactButton(topDialog()!, t("admin-parts.cancel"))!.click());
    await flush();
    await act(async () => reviewBtns[1]!.click());
    await flush();
    expect(topDialog()!.textContent).toContain("Beta Session");

    // Session A's slower inspection resolves while Session B is loading: must NOT populate Beta Session's dialog.
    inspectA.resolve(reply(makeInspection("a", "SECRET ALPHA CONTENT")));
    await flush();
    expect(topDialog()!.textContent).not.toContain("SECRET ALPHA CONTENT");
    expect(topDialog()!.textContent).toContain(t("admin-pages-sharing.inspect_loading"));

    // Now Session B's inspection resolves cleanly.
    inspectB.resolve(reply(makeInspection("b", "BETA CONTENT")));
    await flush();
    expect(topDialog()!.textContent).toContain("BETA CONTENT");
    expect(topDialog()!.textContent).not.toContain("SECRET ALPHA CONTENT");
  });

  it("blocks duplicate createOwnerSubject and attributeSessionOwner calls on synchronous double-click in InspectAndClaimDialog", async () => {
    const createGate = deferred<Response>();
    const claimGate = deferred<Response>();
    let createCalls = 0;
    let claimCalls = 0;
    const overview: AdminOwnerOverviewResponse = { subjects: [] };

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      if (path === "/owner-subjects/overview") return reply(overview);
      if (path === "/machines") return reply({ machines: MACHINES, tls: true, restart: { required: false, reasons: [] } });
      if (path === "/sessions") return reply(TWO_UNBOUND_SESSIONS);
      if (path === "/sessions/workstation/sess-a/ownership-inspection") {
        return reply(makeInspection("a", "Alpha preview"));
      }
      if (path === "/owner-subjects" && init.method === "POST") {
        createCalls++;
        return createGate.promise;
      }
      if (path === "/sessions/workstation/sess-a/owner" && init.method === "POST") {
        claimCalls++;
        return claimGate.promise;
      }
      return reply({});
    });

    history.replaceState(null, "", "/admin/sharing?tab=claim");
    act(() => root.render(<Sharing />));
    await flush();

    const reviewBtn = exactButton(host, t("admin-pages-sharing.review_and_claim"))!;
    await act(async () => reviewBtn.click());
    await flush();

    await act(async () => exactButton(topDialog()!, t("admin-pages-sharing.inspect_continue"))!.click());
    await flush();

    const confirmBtn = exactButton(topDialog()!, t("admin-pages-sharing.confirm_submit"))!;
    await act(async () => {
      confirmBtn.click();
      confirmBtn.click();
    });
    expect(createCalls).toBe(1);

    createGate.resolve(reply({ owner_subject: "sub-new", label: "我", revision: 1 }));
    await flush();
    expect(claimCalls).toBe(1);

    claimGate.resolve(reply({}));
    await flush();
  });

  it("blocks duplicate createOwnerSubject and revokeAdminShare POSTs on synchronous double-click", async () => {
    const createGate = deferred<Response>();
    const revokeGate = deferred<Response>();
    let createCalls = 0;
    let revokeCalls = 0;

    const overview: AdminOwnerOverviewResponse = {
      subjects: [
        {
          owner_subject: "sub-1",
          label: "Alice",
          revision: 1,
          devices: [],
          sessions: [],
          shares: [
            {
              share_id: "sh-1",
              machine_id: "workstation",
              machine_name: "Workstation",
              session_id: "sess-owned",
              session_title: "Shared note",
              status: "active",
              publication_status: "frozen",
              selection_count: 2,
              include_future: false,
              show_tools: false,
              created_at: new Date().toISOString(),
              expires_at: new Date(Date.now() + 3600_000).toISOString(),
            },
          ],
        },
      ],
    };

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      if (path === "/owner-subjects/overview") return reply(overview);
      if (path === "/machines") return reply({ machines: MACHINES, tls: true, restart: { required: false, reasons: [] } });
      if (path === "/owner-subjects" && init.method === "POST") {
        createCalls++;
        return createGate.promise;
      }
      if (path === "/shares/sh-1" && init.method === "DELETE") {
        revokeCalls++;
        return revokeGate.promise;
      }
      return reply({});
    });

    act(() => root.render(<Sharing />));
    await flush();

    // 1. Double-click CreateOwnerDialog submit
    await act(async () => exactButton(host, t("admin-pages-sharing.new_owner"))!.click());
    await flush();
    await setFieldValue(topDialog()!.querySelector<HTMLInputElement>("input")!, "Bob");
    const createSubmit = exactButton(topDialog()!, t("admin-pages-sharing.create"))!;
    await act(async () => {
      createSubmit.click();
      createSubmit.click();
    });
    expect(createCalls).toBe(1);
    createGate.resolve(reply({ owner_subject: "sub-2", label: "Bob", revision: 1 }));
    await flush();

    // 2. Double-click RevokeShareDialog submit
    await act(async () => exactButton(host, t("admin-pages-sharing.revoke_share"))!.click());
    await flush();
    await setFieldValue(topDialog()!.querySelector<HTMLTextAreaElement>("textarea")!, "Leaked link");
    const revokeSubmit = exactButton(topDialog()!, t("admin-pages-sharing.revoke_confirm_submit"))!;
    await act(async () => {
      revokeSubmit.click();
      revokeSubmit.click();
    });
    expect(revokeCalls).toBe(1);
    revokeGate.resolve(reply({ share_id: "sh-1", revision: 2 }));
    await flush();
  });
});
