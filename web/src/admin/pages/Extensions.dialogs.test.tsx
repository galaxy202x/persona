// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
import { t } from "../../i18n";
import { resetExtensionRoot, setCsrf, setTransport } from "../api";
import type { AdminExtension, ExtensionPreview } from "../types";
import { Extensions } from "./Extensions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const deferred = <T,>() => {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => { resolve = r; });
  return { promise, resolve };
};

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const dialogButton = (label: string) =>
  [...(dialog()?.querySelectorAll("button") ?? [])].find((b) => b.textContent?.trim() === label) as HTMLButtonElement | undefined;

const typeInput = async (el: HTMLInputElement, value: string) => {
  await act(async () => {
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    setter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
};

const makeExt = (id: string, name: string, extra: Partial<AdminExtension> = {}): AdminExtension => ({
  id,
  name,
  version: "1.0.0",
  kind: "connectors",
  source: "installed",
  status: "running",
  enabled: true,
  permissions: [],
  ...extra,
});

const makePreview = (id: string, name: string, digest: string, permTitle: string, upgrade = true): ExtensionPreview => ({
  preview_id: `pv-${id}`,
  upgrade,
  manifest: { id, name, version: "2.0.0" },
  permissions: [{ key: `perm-${id}`, title: permTitle }],
  permissions_digest: digest,
  expires_at: "2099-01-01T00:00:00Z",
} as ExtensionPreview);

beforeEach(() => {
  resetExtensionRoot();
  setCsrf("tok");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  setTransport((path, init) => fetch(path, init));
  resetExtensionRoot();
  setCsrf("");
});

describe("admin Extensions dialog fencing", () => {
  it("ignores a stale upgrade preview after switching extensions so the wrong preview cannot be upgraded", async () => {
    const previewA = deferred<Response>();
    const previewB = deferred<Response>();
    const upgradeCalls: { path: string; body: unknown }[] = [];
    const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      const body = init?.body ? JSON.parse(String(init.body)) : undefined;
      if (path === "/extensions") {
        return reply({ can_install: true, upload_most: 200 << 20, extensions: [makeExt("ext-a", "Alpha"), makeExt("ext-b", "Beta")] });
      }
      if (path === "/extensions/preview" && init?.method === "POST") {
        if (body?.upgrade === "ext-a") return previewA.promise;
        if (body?.upgrade === "ext-b") return previewB.promise;
      }
      if (path.endsWith("/upgrade") && init?.method === "POST") {
        upgradeCalls.push({ path, body });
        return reply(makeExt("ext-b", "Beta", { version: "2.0.0" }));
      }
      return reply({}, 404);
    });

    await act(async () => root.render(<Extensions />));
    await flush();

    const upgradeBtns = [...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === t("admin-pages-extensionmarket.upgrade"));
    expect(upgradeBtns).toHaveLength(2);

    // Start previewing upgrade for ext-a, then cancel while preview is still in flight.
    await act(async () => upgradeBtns[0].click());
    await flush();
    await typeInput(dialog()!.querySelector<HTMLInputElement>("input")!, "/opt/ext-a");
    await act(async () => dialogButton(t("admin-pages-extensions.preview"))!.click());
    await flush();
    await act(async () => dialogButton(t("admin-parts.cancel"))!.click());
    await flush();

    // Open upgrade for ext-b and start its preview.
    await act(async () => upgradeBtns[1].click());
    await flush();
    await typeInput(dialog()!.querySelector<HTMLInputElement>("input")!, "/opt/ext-b");
    expect(dialogButton(t("admin-pages-extensions.preview"))!.disabled).toBe(false);
    await act(async () => dialogButton(t("admin-pages-extensions.preview"))!.click());
    await flush();

    // ext-a's late preview resolves while ext-b is still loading: must be ignored.
    await act(async () => previewA.resolve(reply(makePreview("ext-a", "Alpha", "digest-a", "Run shell commands"))));
    await flush();
    expect(dialog()?.textContent ?? "").not.toContain("Run shell commands");
    expect(dialogButton(t("admin-pages-extensionmarket.upgrade"))).toBeUndefined();

    // ext-b's preview resolves: must show ext-b's permissions and submit ext-b's preview.
    await act(async () => previewB.resolve(reply(makePreview("ext-b", "Beta", "digest-b", "Read calendar"))));
    await flush();
    expect(dialog()?.textContent ?? "").toContain("Read calendar");
    expect(dialog()?.textContent ?? "").not.toContain("Run shell commands");

    await act(async () => dialogButton(t("admin-pages-extensionmarket.upgrade"))!.click());
    await flush();
    expect(upgradeCalls).toEqual([{ path: "/extensions/ext-b/upgrade", body: { preview_id: "pv-ext-b", permissions_digest: "digest-b" } }]);
  });

  it("prevents synchronous double-submit when confirming an install in InstallDialog", async () => {
    const installDef = deferred<Response>();
    let installCount = 0;
    const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      if (path === "/extensions") return reply({ can_install: true, upload_most: 200 << 20, extensions: [] });
      if (path === "/extensions/preview" && init?.method === "POST") {
        return reply(makePreview("ext-a", "Alpha", "digest-a", "Read files", false));
      }
      if (path === "/extensions/install" && init?.method === "POST") {
        installCount++;
        return installDef.promise;
      }
      return reply({}, 404);
    });

    await act(async () => root.render(<Extensions />));
    await flush();

    const installBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(t("admin-pages-extensions.install_extension"))) as HTMLButtonElement;
    await act(async () => installBtn.click());
    await flush();
    await typeInput(dialog()!.querySelector<HTMLInputElement>("input")!, "/opt/ext-a");
    await act(async () => dialogButton(t("admin-pages-extensions.preview"))!.click());
    await flush();

    const agreeBtn = dialogButton(t("admin-pages-extensionmarket.agree_install"))!;
    expect(agreeBtn).toBeTruthy();
    await act(async () => {
      agreeBtn.click();
      agreeBtn.click();
    });
    await flush();
    expect(installCount).toBe(1);

    await act(async () => installDef.resolve(reply(makeExt("ext-a", "Alpha"))));
    await flush();
    expect(dialog()).toBeNull();
  });

  it("fences RollBackDialog across closing and reopening on another extension", async () => {
    const rollbackA = deferred<Response>();
    const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

    setTransport(async (url, init) => {
      const path = url.replace("/api/v1/admin", "").replace(/\?.*$/, "");
      if (path === "/extensions") {
        return reply({
          can_install: true,
          upload_most: 200 << 20,
          extensions: [
            makeExt("ext-a", "Alpha", { previous_version: "0.9.0" }),
            makeExt("ext-b", "Beta", { previous_version: "0.8.0" }),
          ],
        });
      }
      if (path === "/extensions/ext-a/rollback" && init?.method === "POST") return rollbackA.promise;
      return reply({}, 404);
    });

    await act(async () => root.render(<Extensions />));
    await flush();

    const rollbackBtns = [...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === t("admin-pages-extensions.roll_back"));
    expect(rollbackBtns).toHaveLength(2);

    // Start rollback on ext-a, then cancel and open rollback on ext-b.
    await act(async () => rollbackBtns[0].click());
    await flush();
    await act(async () => dialogButton(t("admin-pages-extensions.back_to", { version: "0.9.0" }))!.click());
    await flush();
    await act(async () => dialogButton(t("admin-parts.cancel"))!.click());
    await flush();

    await act(async () => rollbackBtns[1].click());
    await flush();
    const confirmB = dialogButton(t("admin-pages-extensions.back_to", { version: "0.8.0" }))!;
    expect(confirmB).toBeTruthy();
    expect(confirmB.disabled).toBe(false);

    // Late failure from ext-a must not leak into ext-b's rollback dialog.
    await act(async () => rollbackA.resolve(reply({ error: "rollback-a-boom" }, 500)));
    await flush();
    expect(dialog()?.textContent ?? "").toContain("Beta");
    expect(dialog()?.textContent ?? "").not.toContain("rollback-a-boom");
  });
});
