// @vitest-environment jsdom
// Pilot and default project views (#42497): retiring the last project-memory record must not unmount the section, its
// reader or its confirm dialog while the DELETE is in flight or after a failure rollback. The hub is faked over fetch.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { EntryDetail } from "./KBDetail";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const RECORD = {
  id: "dec-1",
  type: "decision",
  text: "Persist the weekly review decision.",
  recorded_at: new Date(Date.UTC(2026, 11, 27, 8, 0, 0)).toISOString(),
};
const detail = {
  detail: { kind: "projects", id: "site", path: "", meta: { name: "Website" }, summary: "# Website" },
};

let host: HTMLDivElement;
let root: Root;
let failDelete: ((error: unknown) => void) | null;
let resolveDelete: (() => void) | null;

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

const flush = async (rounds = 12) => {
  for (let i = 0; i < rounds; i++) await act(async () => { await Promise.resolve(); });
};

const buttons = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === label);
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');
const rowOf = () => host.querySelector<HTMLButtonElement>(`[data-memory-row="${RECORD.id}"]`);
const readerOf = () => host.querySelector<HTMLElement>("[data-project-memory-reader]");

async function waitForReader() {
  for (let i = 0; i < 200; i++) {
    if (readerOf()) return;
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 10));
    });
  }
  throw new Error("project memory reader did not load");
}

function installFetch() {
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit = {}) => {
    const u = String(url);
    if (u.includes("/memory/") && init.method === "DELETE") {
      return new Promise<Response>((resolve, reject) => {
        failDelete = reject;
        resolveDelete = () => resolve(json({ status: "created", record: { id: RECORD.id }, records: [] }));
      });
    }
    if (u.endsWith("/memory") && !init.method) return Promise.resolve(json({ records: [RECORD] }));
    if (u.endsWith("/lessons") && !init.method) return Promise.resolve(json({ enabled: true, lessons: [] }));
    if (u.endsWith("/kb/projects/site") && !init.method) return Promise.resolve(json(detail));
    return Promise.resolve(json({}));
  }));
}

async function mountProject(pilot: boolean) {
  localStorage.clear();
  if (pilot) localStorage.setItem("persona.labs.project_workspace", "1");
  resetManagerChoice();
  setToken("synthetic-owner-a");
  setRosterDefault("assistant");
  failDelete = null;
  resolveDelete = null;
  installFetch();
  history.replaceState(null, "", "/kb/projects/site");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<EntryDetail kind="projects" id="site" reloadKey={0} onToggleSidebar={() => {}} onBack={() => {}} onOpen={() => {}} onSaved={() => {}} />));
  await flush();
}

beforeEach(async () => {
  await initI18n("en");
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  resetManagerChoice();
  vi.unstubAllGlobals();
  history.replaceState(null, "", "/");
});

async function openPilotMemory() {
  // Open the lazy Memory disclosure; its list GET has already loaded the single record.
  const memoryHeader = [...document.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")]
    .find((b) => b.textContent?.includes(t("knowledge-kbdetail.memory")));
  expect(memoryHeader).toBeDefined();
  await act(async () => memoryHeader!.click());
  await flush();
  expect(host.textContent).toContain(RECORD.text);
}

async function openReaderFromRow() {
  expect(rowOf()).toBeTruthy();
  await act(async () => rowOf()!.click());
  await waitForReader();
  expect(readerOf()!.textContent).toContain(RECORD.text);
}

describe("pilot project memory retirement keeps its dialog and reader mounted", () => {
  it("stays mounted and busy while retiring the only record, and shows the error after rollback", async () => {
    await mountProject(true);
    await openPilotMemory();
    await openReaderFromRow();

    // Open the confirm dialog from the reader and start a DELETE that stays in flight.
    await act(async () => readerOf()!.querySelector<HTMLButtonElement>("[data-memory-reader-retire]")!.click());
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());

    // Optimistic removal empties the list; the pilot guard must keep the section, reader and dialog mounted and busy.
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    expect(readerOf()!.textContent).toContain(RECORD.text);
    const confirm = buttons(t("knowledge-projectmemory.retire")).at(-1)!;
    expect(confirm).toBeDefined();
    expect(confirm.getAttribute("aria-busy")).toBe("true");
    expect(confirm.disabled).toBe(true);
    expect(rowOf()).toBeNull();

    // The DELETE fails: rollback restores the row and the still-mounted dialog reports the error.
    await act(async () => failDelete!(new Error("network down")));
    await flush();
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    expect(readerOf()!.textContent).toContain(RECORD.text);
    const alert = dialog()!.querySelector('[role="alert"]');
    expect(alert).toBeTruthy();
    expect(alert!.textContent).toContain(t("knowledge-projectmemory.retire_failed", { error: "" }).trimEnd());
    expect(host.textContent).toContain(RECORD.text);
    expect(rowOf()).toBeTruthy();
  });

  it("keeps the disclosure, reader and dialog mounted until the last record retires, then shows the empty state", async () => {
    await mountProject(true);
    await openPilotMemory();
    await openReaderFromRow();

    await act(async () => readerOf()!.querySelector<HTMLButtonElement>("[data-memory-reader-retire]")!.click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    expect(rowOf()).toBeNull();

    await act(async () => resolveDelete!());
    await flush();
    expect(dialog()).toBeNull();
    expect(readerOf()).toBeNull();
    expect(host.querySelector("[data-memory-empty]")).toBeTruthy();
    expect(host.textContent).toContain(t("knowledge-projectmemory.empty_title"));
    expect(host.textContent).toContain(t("knowledge-projectmemory.empty"));
    const memoryHeader = [...document.querySelectorAll<HTMLButtonElement>("button[aria-expanded]")]
      .find((b) => b.textContent?.includes(t("knowledge-kbdetail.memory")));
    expect(memoryHeader).toBeDefined();
  });
});

describe("default project memory retirement keeps its dialog and reader mounted", () => {
  it("keeps the reader and dialog mounted across the last-record retire, rollback and success", async () => {
    await mountProject(false);
    // The default project page shows the memory section directly, with no disclosure to open.
    expect(host.textContent).toContain(t("knowledge-projectmemory.title"));
    expect(host.textContent).toContain(RECORD.text);
    await openReaderFromRow();

    await act(async () => readerOf()!.querySelector<HTMLButtonElement>("[data-memory-reader-retire]")!.click());
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    expect(readerOf()!.textContent).toContain(RECORD.text);
    expect(buttons(t("knowledge-projectmemory.retire")).at(-1)!.getAttribute("aria-busy")).toBe("true");
    expect(rowOf()).toBeNull();

    // Refused or failed write: the row rolls back and both the reader and the dialog stay.
    await act(async () => failDelete!(new Error("read-only hub")));
    await flush();
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    expect(dialog()!.querySelector('[role="alert"]')!.textContent).toContain("read-only hub");
    expect(rowOf()).toBeTruthy();
    expect(host.textContent).toContain(RECORD.text);

    // Retry succeeds: the last record goes, the reader closes and the supported empty state appears.
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    await act(async () => resolveDelete!());
    await flush();
    expect(dialog()).toBeNull();
    expect(readerOf()).toBeNull();
    expect(host.querySelector("[data-memory-empty]")).toBeTruthy();
    expect(host.textContent).toContain(t("knowledge-projectmemory.empty_title"));
  });
});
