// @vitest-environment jsdom
// Project memory section (#33599, PR #44155): lists effective records with type/time/text; retires with an optional
// reason and confirmation, removes immediately, rolls back on failure and shows the hub's list; an old hub without the
// route (404/405/501) hides the section silently; kb.changed memory frames refresh it. The desk adds type filters, body
// search, the lazy full-text reader, four distinct states and identity isolation for project/assistant/credential.
import { readFileSync } from "node:fs";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => {
  const listeners = new Map<string, Set<(message: Record<string, unknown>) => void>>();
  return {
    listeners,
    onHubEvent: vi.fn((type: string, listener: (message: Record<string, unknown>) => void) => {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type)!.add(listener);
      return () => listeners.get(type)?.delete(listener);
    }),
  };
});

const apiSpy = vi.hoisted(() => ({ fn: vi.fn() }));
const readerGate = vi.hoisted(() => ({ wait: null as Promise<void> | null }));

vi.mock("../../lib/store", () => ({ onHubEvent: hub.onHubEvent }));

vi.mock("./ProjectMemoryReader", async () => {
  if (readerGate.wait) await readerGate.wait;
  return await vi.importActual<typeof import("./ProjectMemoryReader")>("./ProjectMemoryReader");
});

vi.mock("../../lib/api", async (orig) => {
  const real = await orig<typeof import("../../lib/api")>();
  apiSpy.fn.mockImplementation((...args: Parameters<typeof real.api>) => real.api(...args));
  return { ...real, api: (...args: Parameters<typeof real.api>) => apiSpy.fn(...args) };
});

import { initI18n, t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { ago } from "../../lib/format";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { idleImports } from "../../startup-preload";
import { projectMemoryDeps, ProjectMemory, ProjectMemoryReaderChunk, projectMemoryScopeKey } from "./ProjectMemory";
import type { ProjectMemoryDeps } from "./ProjectMemory";
import type { ProjectMemoryRecord, ProjectMemoryRetireResponse } from "../../lib/kb-project-memory";
import { runMbtAsync, type AsyncMbtModel } from "../../test/mbt-engine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;

const NOW = Date.UTC(2026, 11, 27, 8, 0, 0);
const WHEN = new Date(NOW - 2 * 3600_000).toISOString();

const MEMORY: ProjectMemoryRecord[] = [
  { id: "dec-1", type: "decision", text: "Ship the memory route behind full credentials.", recorded_at: WHEN },
  { id: "pit-1", type: "pitfall", text: "Never fetch the personal fork.", recorded_at: WHEN },
  { id: "out-1", type: "outcome", text: "Owner route merged.", recorded_at: WHEN },
  { id: "dec-2", type: "decision", text: "Keep the UI in web/.", recorded_at: WHEN },
  { id: "pit-2", type: "pitfall", text: "Avoid the shared git stash.", recorded_at: WHEN },
  { id: "out-2", type: "outcome", text: "Gates green.", recorded_at: WHEN },
];

const listOf = (records: ProjectMemoryRecord[] = MEMORY) => vi.fn(async () => ({ records }));

interface PendingListGet {
  signal: AbortSignal;
  resolve: (value: { records: ProjectMemoryRecord[] }) => void;
  reject: (error: unknown) => void;
}

/** Each list call stays pending until the test settles its own handle, so reads can be settled out of order. */
function deferredList() {
  const gets: PendingListGet[] = [];
  const list = vi.fn((signal?: AbortSignal) =>
    new Promise<{ records: ProjectMemoryRecord[] }>((resolve, reject) => {
      gets.push({ signal: signal!, resolve, reject });
    }),
  );
  return { list, gets };
}

const retireResult = (records: ProjectMemoryRecord[]): ProjectMemoryRetireResponse => ({
  status: "created",
  record: { id: records[0]?.id ?? "x" },
  records,
});

const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const buttons = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("button")].filter((b) => b.textContent?.trim() === label);
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');

async function mount(deps: ProjectMemoryDeps) {
  await act(async () => root.render(<ProjectMemory deps={deps} current={() => true} />));
  await flush();
}

function setValue(el: HTMLTextAreaElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
  set.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

function setInputValue(el: HTMLInputElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  set.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

const originalMatchMedia = window.matchMedia;

function stubNarrow(matches: boolean) {
  Object.defineProperty(window, "matchMedia", {
    configurable: true,
    writable: true,
    value: vi.fn((query: string) => ({
      matches,
      media: query,
      onchange: null,
      addListener: vi.fn(),
      removeListener: vi.fn(),
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(() => false),
    })),
  });
}

function stubDeskWidth(width: number) {
  const desk = host.querySelector<HTMLElement>("[data-project-memory]")!;
  Object.defineProperty(desk, "getBoundingClientRect", {
    configurable: true,
    value: () => ({ x: 0, y: 0, top: 0, left: 0, right: width, bottom: 0, width, height: 0, toJSON: () => ({}) }),
  });
  return desk;
}

async function waitForReader() {
  for (let i = 0; i < 200; i++) {
    if (document.querySelector("[data-project-memory-reader]")) return;
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 10));
    });
  }
  throw new Error("project memory reader did not load");
}

const rowOf = (id: string) => host.querySelector<HTMLButtonElement>(`[data-memory-row="${id}"]`);
const readerOf = () => host.querySelector<HTMLElement>("[data-project-memory-reader]");
const searchOf = () => host.querySelector<HTMLInputElement>("[data-memory-search]");

beforeEach(async () => {
  await initI18n("en");
  resetManagerChoice();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  hub.listeners.clear();
  hub.onHubEvent.mockClear();
  resetManagerChoice();
  Object.defineProperty(window, "matchMedia", { configurable: true, writable: true, value: originalMatchMedia });
});

describe("ProjectMemory lazy reader boundary", () => {
  it("keeps ProjectMemoryReader out of static imports and idle preloads", () => {
    const source = readFileSync(`${process.cwd()}/src/views/knowledge/ProjectMemory.tsx`, "utf8");
    expect(source).not.toMatch(/^\s*import\s+(?!type\b)[^;]*from\s+["']\.\/ProjectMemoryReader["']/m);
    expect(source).toMatch(/lazyPage\([\s\S]*?import\("\.\/ProjectMemoryReader"\)[\s\S]*?\)/);
    expect(source).toContain("{ listed: false }");
    expect(idleImports(source)).toEqual([]);
  });

  it("does not load the reader chunk before a record is opened and shows a loading state while it is on its way", async () => {
    stubNarrow(true);
    expect(ProjectMemoryReaderChunk.ready()).toBe(false);
    await mount({ list: listOf(MEMORY), retire: vi.fn() });
    expect(host.textContent).toContain(MEMORY[0]!.text);
    expect(ProjectMemoryReaderChunk.ready()).toBe(false);
    // Expanding the list still does not load the reader.
    await act(async () => buttons(t("knowledge-projectmemory.show_all", { count: MEMORY.length }))[0]!.click());
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(MEMORY.length);
    expect(ProjectMemoryReaderChunk.ready()).toBe(false);
    expect(readerOf()).toBeNull();
    // Opening a record with the chunk still on its way shows a visible status on a phone instead of a blank page.
    let release!: () => void;
    readerGate.wait = new Promise<void>((resolve) => {
      release = resolve;
    });
    try {
      await act(async () => rowOf("dec-1")!.click());
      await flush();
      expect(readerOf()).toBeNull();
      expect(rowOf("dec-1")!.closest(".hidden")).toBeTruthy();
      const loading = host.querySelector<HTMLElement>("[data-memory-reader-loading]");
      expect(loading).toBeTruthy();
      expect(loading!.querySelector('[role="status"]')).toBeTruthy();
      expect(loading!.textContent).toContain(t("common.loading"));
    } finally {
      readerGate.wait = null;
      release();
    }
    await waitForReader();
    expect(host.querySelector("[data-memory-reader-loading]")).toBeNull();
    expect(ProjectMemoryReaderChunk.ready()).toBe(true);
    expect(readerOf()!.textContent).toContain(MEMORY[0]!.text);
  });
});

describe("ProjectMemory", () => {
  it("lists type label, time and text for each record", async () => {
    await mount({ list: listOf(MEMORY.slice(0, 3)), retire: vi.fn(), formatAgo: () => ago(WHEN, NOW) });
    const text = host.textContent ?? "";
    expect(text).toContain(t("knowledge-projectmemory.title"));
    expect(text).toContain(t("knowledge-projectmemory.kind_decision"));
    expect(text).toContain(t("knowledge-projectmemory.kind_pitfall"));
    expect(text).toContain(t("knowledge-projectmemory.kind_outcome"));
    expect(text).toContain("Ship the memory route behind full credentials.");
    expect(text).toContain(ago(WHEN, NOW));
    expect(host.querySelectorAll("li")).toHaveLength(3);
    expect(buttons(t("knowledge-projectmemory.retire"))).toHaveLength(3);
  });

  it("shows an empty state when the project has no effective memory", async () => {
    await mount({ list: listOf([]), retire: vi.fn() });
    expect(host.textContent).toContain(t("knowledge-projectmemory.title"));
    expect(host.textContent).toContain(t("knowledge-projectmemory.empty"));
    expect(host.querySelectorAll("li")).toHaveLength(0);
  });

  it("caps the list at five with Show all", async () => {
    await mount({ list: listOf(MEMORY), retire: vi.fn() });
    expect(host.querySelectorAll("li")).toHaveLength(5);
    const more = buttons(t("knowledge-projectmemory.show_all", { count: MEMORY.length }))[0];
    expect(more).toBeDefined();
    await act(async () => more.click());
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(6);
  });

  it.each([404, 405, 501])("hides completely on old hub status %s without an error", async (status) => {
    await mount({
      list: vi.fn(async () => { throw new ApiError(status, "not supported", {}); }),
      retire: vi.fn(),
    });
    expect(host.innerHTML).toBe("");
    expect(host.textContent).not.toContain(t("knowledge-projectmemory.load_failed", { error: "" }));
  });

  it("shows a retryable load error for other failures and recovers", async () => {
    let fail = true;
    const list = vi.fn(async () => {
      if (fail) throw new ApiError(500, "boom", {});
      return { records: MEMORY.slice(0, 1) };
    });
    await mount({ list, retire: vi.fn(), formatError: (e) => (e instanceof ApiError ? e.message : String(e)) });
    expect(host.textContent).toContain(t("knowledge-projectmemory.load_failed", { error: "boom" }));
    expect(buttons(t("knowledge-projectmemory.retry"))).toHaveLength(1);
    fail = false;
    await act(async () => buttons(t("knowledge-projectmemory.retry"))[0].click());
    await flush();
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
  });

  it("strips a trailing HTTP status tail from the default load error text", async () => {
    await mount({
      list: vi.fn(async () => { throw new ApiError(500, "boom", { user_message: "Project memory could not be loaded." }); }),
      retire: vi.fn(),
    });
    expect(host.textContent).toContain("Project memory could not be loaded.");
    expect(host.textContent).not.toContain("HTTP 500");
  });

  it("asks before retiring, sends the optional reason, removes immediately and adopts the hub list", async () => {
    let resolveDelete!: (value: ProjectMemoryRetireResponse) => void;
    const pending = new Promise<ProjectMemoryRetireResponse>((res) => { resolveDelete = res; });
    const retire = vi.fn(() => pending);
    await mount({ list: listOf(MEMORY.slice(0, 2)), retire });

    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    expect(retire).not.toHaveBeenCalled();
    expect(dialog()).toBeTruthy();
    expect(document.body.textContent).toContain(t("knowledge-projectmemory.retire_body"));
    const area = document.querySelector<HTMLTextAreaElement>("textarea")!;
    await act(async () => setValue(area, "  obsolete now  "));

    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(retire).toHaveBeenCalledWith("dec-1", "  obsolete now  ", expect.any(AbortSignal));
    // Immediate optimistic removal before the answer arrives.
    expect(host.textContent).not.toContain("Ship the memory route behind full credentials.");

    await act(async () => resolveDelete(retireResult([MEMORY[1]])));
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).toContain("Never fetch the personal fork.");
    expect(host.textContent).not.toContain("Ship the memory route behind full credentials.");
  });

  it("retries without a reason and disables confirm over the reason limit", async () => {
    const retire = vi.fn(async () => retireResult([]));
    await mount({ list: listOf(MEMORY.slice(0, 1)), retire });
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    const area = document.querySelector<HTMLTextAreaElement>("textarea")!;
    await act(async () => setValue(area, "x".repeat(501)));
    expect(buttons(t("knowledge-projectmemory.retire")).at(-1)!.disabled).toBe(true);
    await act(async () => setValue(area, ""));
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(retire).toHaveBeenCalledWith("dec-1", "", expect.any(AbortSignal));
  });

  it("rolls the row back and shows the failure, then succeeds on retry", async () => {
    let fail = true;
    const retire = vi.fn(async () => {
      if (fail) throw new Error("Synthetic failure");
      return retireResult([MEMORY[1]]);
    });
    await mount({ list: listOf(MEMORY.slice(0, 2)), retire });
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0].click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    // The optimistic removal is rolled back and the dialog stays with an error.
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
    expect(document.body.textContent).toContain(t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }));
    expect(dialog()).toBeTruthy();

    fail = false;
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).toContain("Never fetch the personal fork.");
  });

  it("fences an in-flight list read so a slow GET cannot resurrect a retired record", async () => {
    const { list, gets } = deferredList();
    const retire = vi.fn(async () => retireResult([MEMORY[1]!]));
    let notify: () => void = () => {};
    await mount({ list, retire, subscribeChanged: (listener) => { notify = listener; return () => {}; } });

    await act(async () => gets[0]!.resolve({ records: MEMORY.slice(0, 2) }));
    await flush();

    // A kb.changed refresh is already in flight when the owner confirms retirement.
    await act(async () => notify());
    await flush();
    expect(list).toHaveBeenCalledTimes(2);
    const fencedGet = gets[1]!;
    expect(fencedGet.signal.aborted).toBe(false);

    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());

    // Starting retirement cancels and invalidates that older list read.
    expect(fencedGet.signal.aborted).toBe(true);
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).toContain("Never fetch the personal fork.");

    // The fence queues one catch-up read after settle; it must be a fresh, non-aborted GET.
    const catchUp = gets[gets.length - 1]!;
    expect(catchUp.signal).not.toBe(fencedGet.signal);
    expect(catchUp.signal.aborted).toBe(false);

    // The slow fenced GET answers after the fast DELETE; its stale list must not repaint the retired row.
    await act(async () => fencedGet.resolve({ records: MEMORY.slice(0, 2) }));
    await flush();
    expect(host.textContent).not.toContain("Ship the memory route behind full credentials.");
    expect(host.textContent).toContain("Never fetch the personal fork.");

    // The catch-up read converges to the hub's authoritative list.
    await act(async () => catchUp.resolve({ records: [MEMORY[1]!] }));
    await flush();
    expect(host.textContent).not.toContain("Ship the memory route behind full credentials.");
    expect(host.textContent).toContain("Never fetch the personal fork.");
  });

  it("keeps the failure rollback authoritative over a list read already in flight", async () => {
    const { list, gets } = deferredList();
    const retire = vi.fn(async () => {
      throw new Error("Synthetic failure");
    });
    let notify: () => void = () => {};
    await mount({ list, retire, subscribeChanged: (listener) => { notify = listener; return () => {}; } });

    await act(async () => gets[0]!.resolve({ records: MEMORY.slice(0, 2) }));
    await flush();

    await act(async () => notify());
    await flush();
    const fencedGet = gets[1]!;

    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(fencedGet.signal.aborted).toBe(true);
    await flush();
    // The DELETE failed: the snapshot is restored and the dialog keeps the error.
    expect(dialog()).toBeTruthy();
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
    expect(document.body.textContent).toContain(t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }));

    // The fence still queues a catch-up read after the failed settle.
    const catchUp = gets[gets.length - 1]!;
    expect(catchUp.signal).not.toBe(fencedGet.signal);
    expect(catchUp.signal.aborted).toBe(false);

    // The old read resolves late with a list that also has a newer record; it must not overwrite the rollback.
    await act(async () => fencedGet.resolve({ records: [MEMORY[0]!, MEMORY[1]!, MEMORY[2]!] }));
    await flush();
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
    expect(host.textContent).not.toContain("Owner route merged.");
    expect(dialog()).toBeTruthy();
    expect(document.body.textContent).toContain(t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }));

    // The catch-up read converges to the hub truth without dismissing the error dialog.
    await act(async () => catchUp.resolve({ records: [MEMORY[0]!, MEMORY[1]!, MEMORY[2]!] }));
    await flush();
    expect(host.textContent).toContain("Owner route merged.");
    expect(dialog()).toBeTruthy();
    expect(document.body.textContent).toContain(t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }));
  });

  it("queues a catch-up refresh after retirement fences a GET or suppresses a change event", async () => {
    const server: ProjectMemoryRecord[] = [MEMORY[0]!, MEMORY[1]!];
    const gets: Array<{
      signal: AbortSignal;
      resolve: (value: { records: ProjectMemoryRecord[] }) => void;
    }> = [];
    const list = vi.fn((signal?: AbortSignal) =>
      new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => {
        gets.push({ signal: signal!, resolve });
      }),
    );
    let resolveDelete!: (value: ProjectMemoryRetireResponse) => void;
    const retire = vi.fn(
      () => new Promise<ProjectMemoryRetireResponse>((resolve) => { resolveDelete = resolve; }),
    );
    let notify: () => void = () => {};
    await mount({ list, retire, subscribeChanged: (listener) => { notify = listener; return () => {}; } });

    await act(async () => gets[0]!.resolve({ records: server }));
    await flush();

    // A kb.changed refresh is in flight when retirement starts and gets fenced.
    server.push(MEMORY[2]!);
    await act(async () => notify());
    await flush();
    expect(gets).toHaveLength(2);
    const fencedGet = gets[1]!;

    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(fencedGet.signal.aborted).toBe(true);

    // Another write arrives while the DELETE is busy; the event is suppressed but must not be forgotten.
    server.push(MEMORY[3]!);
    await act(async () => notify());
    await flush();

    // The DELETE answer is built before those concurrent writes; the hub truth has already dropped the target.
    await act(async () => resolveDelete(retireResult([MEMORY[1]!])));
    server.splice(server.findIndex((record) => record.id === MEMORY[0]!.id), 1);
    await flush();
    expect(dialog()).toBeNull();

    // A single catch-up GET after settle must converge to the latest server truth.
    expect(gets.length).toBeGreaterThan(2);
    const catchUp = gets[gets.length - 1]!;
    expect(catchUp.signal.aborted).toBe(false);
    await act(async () => catchUp.resolve({ records: server }));
    await flush();
    expect(host.textContent).toContain(MEMORY[1]!.text);
    expect(host.textContent).toContain(MEMORY[2]!.text);
    expect(host.textContent).toContain(MEMORY[3]!.text);
    expect(host.textContent).not.toContain(MEMORY[0]!.text);
  });

  it("keeps the failure dialog and error while the catch-up refresh converges the list", async () => {
    const server: ProjectMemoryRecord[] = [MEMORY[0]!, MEMORY[1]!];
    const gets: Array<{
      signal: AbortSignal;
      resolve: (value: { records: ProjectMemoryRecord[] }) => void;
    }> = [];
    const list = vi.fn((signal?: AbortSignal) =>
      new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => {
        gets.push({ signal: signal!, resolve });
      }),
    );
    let rejectDelete!: (error: unknown) => void;
    const retire = vi.fn(
      () => new Promise<ProjectMemoryRetireResponse>((_resolve, reject) => { rejectDelete = reject; }),
    );
    let notify: () => void = () => {};
    await mount({ list, retire, subscribeChanged: (listener) => { notify = listener; return () => {}; } });

    await act(async () => gets[0]!.resolve({ records: server }));
    await flush();

    server.push(MEMORY[2]!);
    await act(async () => notify());
    await flush();
    const fencedGet = gets[1]!;

    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    expect(fencedGet.signal.aborted).toBe(true);
    server.push(MEMORY[3]!);
    await act(async () => notify());
    await flush();

    await act(async () => rejectDelete(new Error("Synthetic failure")));
    await flush();
    expect(dialog()).toBeTruthy();
    expect(document.body.textContent).toContain(
      t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }),
    );
    expect(host.textContent).toContain(MEMORY[0]!.text);

    // The post-settle catch-up read updates only the list; the open error dialog survives it.
    expect(gets.length).toBeGreaterThan(2);
    const catchUp = gets[gets.length - 1]!;
    await act(async () => catchUp.resolve({ records: server }));
    await flush();
    expect(host.textContent).toContain(MEMORY[2]!.text);
    expect(host.textContent).toContain(MEMORY[3]!.text);
    expect(host.textContent).toContain(MEMORY[0]!.text);
    expect(dialog()).toBeTruthy();
    expect(document.body.textContent).toContain(
      t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }),
    );

    // The fenced pre-DELETE GET answers late with an extra ghost record; it must not paint it or clear the error.
    await act(async () => fencedGet.resolve({ records: [MEMORY[0]!, MEMORY[1]!, MEMORY[4]!] }));
    await flush();
    expect(host.textContent).not.toContain(MEMORY[4]!.text);
    expect(dialog()).toBeTruthy();
    expect(document.body.textContent).toContain(
      t("knowledge-projectmemory.retire_failed", { error: "Synthetic failure" }),
    );
  });

  it("refreshes when the subscribed project memory change event fires", async () => {
    let current = MEMORY.slice(0, 1);
    const list = vi.fn(async () => ({ records: current }));
    let notify: () => void = () => {};
    await mount({ list, retire: vi.fn(), subscribeChanged: (listener) => { notify = listener; return () => {}; } });
    expect(list).toHaveBeenCalledTimes(1);
    current = MEMORY.slice(0, 2);
    await act(async () => notify());
    await flush();
    expect(list).toHaveBeenCalledTimes(2);
    expect(host.textContent).toContain("Never fetch the personal fork.");
  });

  it("default subscription accepts only this project's kb.changed memory frames", () => {
    const deps = projectMemoryDeps("proj", { token: "t", tokenOwner: "o", headers: {} });
    const listener = vi.fn();
    const off = deps.subscribeChanged!(listener);
    const frame = (message: Record<string, unknown>) =>
      hub.listeners.get("kb.changed")!.forEach((l) => l(message));

    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory" });
    expect(listener).toHaveBeenCalledTimes(1);
    frame({ type: "kb.changed", kind: "projects", id: "other", what: "memory" });
    frame({ type: "kb.changed", kind: "topics", id: "proj", what: "memory" });
    frame({ type: "kb.changed", kind: "project", id: "proj", what: "memory" });
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "facts" });
    expect(listener).toHaveBeenCalledTimes(1);

    // Canonical slug matches even when the route id was an alias.
    const depsAlias = projectMemoryDeps("alias-name", { token: "t", tokenOwner: "o", headers: {} }, {
      canonicalId: () => "proj",
    });
    const aliasListener = vi.fn();
    depsAlias.subscribeChanged!(aliasListener);
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory" });
    expect(aliasListener).toHaveBeenCalledTimes(1);
    off();
  });

  it("filters kb.changed frames by the current assistant and the message manager", () => {
    const frame = (message: Record<string, unknown>) =>
      hub.listeners.get("kb.changed")!.forEach((l) => l(message));

    // Roster default is another manager; the built-in assistant still accepts unlabeled frames.
    setRosterDefault("other-default");
    const builtin = projectMemoryDeps("proj", {
      token: "t",
      tokenOwner: "o",
      headers: { "X-Persona-Manager": "assistant" },
    });
    const builtinListener = vi.fn();
    const offBuiltin = builtin.subscribeChanged!(builtinListener);
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory" });
    expect(builtinListener).toHaveBeenCalledTimes(1);
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory", manager: "assistant" });
    expect(builtinListener).toHaveBeenCalledTimes(2);
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory", manager: "other-default" });
    expect(builtinListener).toHaveBeenCalledTimes(2);
    offBuiltin();

    // An explicit other assistant ignores unlabeled frames and the built-in assistant's frames.
    const explicit = projectMemoryDeps("proj", {
      token: "t",
      tokenOwner: "o",
      headers: { "X-Persona-Manager": "other-default" },
    });
    const explicitListener = vi.fn();
    const offExplicit = explicit.subscribeChanged!(explicitListener);
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory" });
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory", manager: "assistant" });
    expect(explicitListener).not.toHaveBeenCalled();
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory", manager: "other-default" });
    expect(explicitListener).toHaveBeenCalledTimes(1);
    offExplicit();

    // Reverse isolation: with the built-in assistant as default, another assistant's stamped frame is ignored.
    resetManagerChoice();
    const defaultBuiltin = projectMemoryDeps("proj", {
      token: "t",
      tokenOwner: "o",
      headers: { "X-Persona-Manager": "assistant" },
    });
    const defaultListener = vi.fn();
    const offDefault = defaultBuiltin.subscribeChanged!(defaultListener);
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory", manager: "other-default" });
    expect(defaultListener).not.toHaveBeenCalled();
    frame({ type: "kb.changed", kind: "projects", id: "proj", what: "memory" });
    expect(defaultListener).toHaveBeenCalledTimes(1);
    offDefault();
  });

  // -----------------------------------------------------------------------------------------------------------
  // Bounded seeded model-based verification of the list/retire fence (REVIEW.md "New-FSM anti-rot"). The harness
  // drives the real ProjectMemory with deferred list/retire requests and an independent server-truth reference
  // model. Every step performs one legal interleaving (external write + kb.changed, arbitrary GET/DELETE settle
  // order, abort/cancel) and checks the fence invariants; a final drain proves zero missing/ghost records.
  // -----------------------------------------------------------------------------------------------------------
  type ModelDeleteStatus = "inflight" | "success" | "failure" | "canceled";

  interface ModelGet {
    seq: number;
    signal: AbortSignal;
    snapshot: ProjectMemoryRecord[];
    resolve: (value: { records: ProjectMemoryRecord[] }) => void;
    reject: (error: unknown) => void;
    settled: boolean;
  }

  interface ModelDelete {
    id: string;
    signal: AbortSignal;
    startSnapshot: ProjectMemoryRecord[];
    resolve: (value: ProjectMemoryRetireResponse) => void;
    reject: (error: unknown) => void;
    settled: boolean;
    interrupted: boolean;
    busyEvents: number;
  }

  interface MemoryObserved {
    uiIds: string[];
    dialogOpen: boolean;
    dialogError: string;
  }

  interface MemoryState {
    serverIds: string[];
    activeId: string | null;
    failureId: string | null;
    statuses: Array<[string, ModelDeleteStatus]>;
  }

  type MemoryAction =
    | { kind: "emit_change" }
    | { kind: "external_add"; id: string }
    | { kind: "external_remove"; id: string }
    | { kind: "get_ok"; seq: number }
    | { kind: "get_fail"; seq: number }
    | { kind: "start_retire"; id: string }
    | { kind: "settle_delete_ok"; id: string; early: boolean }
    | { kind: "settle_delete_fail"; id: string }
    | { kind: "cancel_delete"; id: string }
    | { kind: "retry_delete"; id: string }
    | { kind: "close_error_dialog" };

  interface MemoryCoverage {
    steps: number;
    startRetire: number;
    interruptedAtStart: number;
    busyEvents: number;
    deleteOk: number;
    deleteFail: number;
    deleteCancel: number;
    retry: number;
    closeError: number;
    addDuringBusy: number;
    removeDuringBusy: number;
    abortedGetSettled: number;
    outOfOrderGetSettled: number;
    getFail: number;
    earlyResponse: number;
    dirtySettle: number;
    failureDialogRefreshed: number;
  }

  const MODEL_FAIL_MESSAGE = "synthetic model failure";

  function createMemoryFenceHarness(coverage: MemoryCoverage) {
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);
    const initial: ProjectMemoryRecord[] = [
      { id: "m-1", type: "decision", text: "Seeded decision one.", recorded_at: WHEN },
      { id: "m-2", type: "pitfall", text: "Seeded pitfall two.", recorded_at: WHEN },
      { id: "m-3", type: "outcome", text: "Seeded outcome three.", recorded_at: WHEN },
    ];
    const cloneRecords = (records: ProjectMemoryRecord[]) => records.map((record) => ({ ...record }));
    let server = cloneRecords(initial);
    const known = new Map(initial.map((record) => [record.id, { ...record }]));
    const gets: ModelGet[] = [];
    let live: ModelDelete | null = null;
    let failureId: string | null = null;
    const statusById = new Map<string, ModelDeleteStatus>();
    let nextNote = 0;
    let notify: () => void = () => {};
    let lastGetCheck: { aborted: boolean; before: string[] } | null = null;
    let lastSettle: { dirty: boolean; getsBefore: number } | null = null;

    const retireLabel = () => t("knowledge-projectmemory.retire");

    const list = vi.fn((signal?: AbortSignal) =>
      new Promise<{ records: ProjectMemoryRecord[] }>((resolve, reject) => {
        gets.push({
          seq: gets.length + 1,
          signal: signal!,
          snapshot: cloneRecords(server),
          resolve,
          reject,
          settled: false,
        });
      }),
    );
    const retire = vi.fn((id: string, _reason: string, signal?: AbortSignal) =>
      new Promise<ProjectMemoryRetireResponse>((resolve, reject) => {
        // The component tracks only the latest list controller: the start fence aborted it just before retire().
        // Older handles can stay unsettled while already sequence-invalidated, so count only a pending latest read.
        const interrupted = gets.length > 0 && !gets[gets.length - 1]!.settled;
        live = {
          id,
          signal: signal!,
          startSnapshot: cloneRecords(server),
          resolve,
          reject,
          settled: false,
          interrupted,
          busyEvents: 0,
        };
        statusById.set(id, "inflight");
      }),
    );
    const deps: ProjectMemoryDeps = {
      list,
      retire,
      subscribeChanged: (listener) => {
        notify = listener;
        return () => {
          notify = () => {};
        };
      },
    };

    const emit = () => {
      if (live && !live.settled) {
        live.busyEvents += 1;
        coverage.busyEvents++;
      }
      notify();
    };

    const uiIds = (): string[] => {
      const listEl = host.querySelector("ul");
      if (!listEl) return [];
      const ids: string[] = [];
      for (const li of listEl.querySelectorAll("li")) {
        const text = li.textContent ?? "";
        const match = [...known.keys()].find((id) => text.includes(known.get(id)!.text));
        if (match) ids.push(match);
      }
      return ids;
    };

    const dialogError = (): string => dialog()?.querySelector('[role="alert"]')?.textContent ?? "";

    const observed = (): MemoryObserved => ({
      uiIds: uiIds(),
      dialogOpen: !!dialog(),
      dialogError: dialogError(),
    });

    const snapshot = (): MemoryState => ({
      serverIds: server.map((record) => record.id),
      activeId: live?.id ?? null,
      failureId,
      statuses: [...statusById.entries()],
    });

    async function settleGet(get: ModelGet, mode: "ok" | "fail") {
      if (get.settled) return;
      if (gets.some((other) => !other.settled && other.seq !== get.seq)) coverage.outOfOrderGetSettled++;
      const before = uiIds();
      get.settled = true;
      if (mode === "fail") {
        coverage.getFail++;
        await act(async () => get.reject(new ApiError(500, "model get failure", {})));
      } else {
        await act(async () => get.resolve({ records: cloneRecords(get.snapshot) }));
      }
      await flush();
      lastGetCheck = { aborted: get.signal.aborted, before };
      if (get.signal.aborted) coverage.abortedGetSettled++;
      else if (failureId) coverage.failureDialogRefreshed++;
    }

    function rowButton(id: string): HTMLButtonElement | undefined {
      const record = known.get(id);
      if (!record) return undefined;
      const li = [...host.querySelectorAll("li")].find((el) => (el.textContent ?? "").includes(record.text));
      return li
        ? [...li.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent?.trim() === retireLabel())
        : undefined;
    }

    async function clickDialogConfirm() {
      const confirm = buttons(retireLabel()).at(-1);
      if (!confirm) throw new Error("model: retire confirm button missing");
      await act(async () => confirm.click());
      await flush();
    }

    async function clickDialogCancel() {
      const cancel = [...(dialog()?.querySelectorAll<HTMLButtonElement>("button") ?? [])].find(
        (button) => button.textContent?.trim() === t("common.cancel"),
      );
      if (!cancel) throw new Error("model: dialog cancel button missing");
      await act(async () => cancel.click());
      await flush();
    }

    async function startRetire(id: string) {
      const row = rowButton(id);
      if (!row) throw new Error(`model: retire row for ${id} missing`);
      await act(async () => row.click());
      await flush();
      await clickDialogConfirm();
      if (!live) throw new Error(`model: DELETE for ${id} did not start`);
      coverage.startRetire++;
      if (live.interrupted) coverage.interruptedAtStart++;
    }

    async function settleDeleteOk(action: Extract<MemoryAction, { kind: "settle_delete_ok" }>) {
      const deleteCall = live;
      if (!deleteCall || deleteCall.id !== action.id) return;
      const dirty = deleteCall.interrupted || deleteCall.busyEvents > 0;
      const getsBefore = gets.length;
      server = server.filter((record) => record.id !== deleteCall.id);
      deleteCall.settled = true;
      live = null;
      statusById.set(deleteCall.id, "success");
      coverage.deleteOk++;
      if (action.early) coverage.earlyResponse++;
      const payload = action.early
        ? deleteCall.startSnapshot.filter((record) => record.id !== deleteCall.id)
        : server;
      await act(async () => deleteCall.resolve(retireResult(cloneRecords(payload))));
      await flush();
      lastSettle = { dirty, getsBefore };
      if (dirty) coverage.dirtySettle++;
    }

    async function settleDeleteFail(action: Extract<MemoryAction, { kind: "settle_delete_fail" }>) {
      const deleteCall = live;
      if (!deleteCall || deleteCall.id !== action.id) return;
      const dirty = deleteCall.interrupted || deleteCall.busyEvents > 0;
      const getsBefore = gets.length;
      deleteCall.settled = true;
      live = null;
      failureId = deleteCall.id;
      statusById.set(deleteCall.id, "failure");
      coverage.deleteFail++;
      await act(async () => deleteCall.reject(new Error(MODEL_FAIL_MESSAGE)));
      await flush();
      lastSettle = { dirty, getsBefore };
      if (dirty) coverage.dirtySettle++;
    }

    async function cancelDelete(action: Extract<MemoryAction, { kind: "cancel_delete" }>) {
      const deleteCall = live;
      if (!deleteCall || deleteCall.id !== action.id) return;
      const dirty = deleteCall.interrupted || deleteCall.busyEvents > 0;
      const getsBefore = gets.length;
      deleteCall.settled = true;
      live = null;
      failureId = null;
      statusById.set(deleteCall.id, "canceled");
      coverage.deleteCancel++;
      // The UI disables cancel while busy; rejecting with AbortError exercises the same abort branch an unmount or
      // request teardown takes, without reaching past the busy guard.
      await act(async () => deleteCall.reject(new DOMException("The operation was aborted.", "AbortError")));
      await flush();
      lastSettle = { dirty, getsBefore };
      if (dirty) coverage.dirtySettle++;
    }

    const model: AsyncMbtModel<MemoryState, MemoryAction, MemoryObserved> = {
      name: "ProjectMemoryRetireFence",
      initial: async () => {
        await act(async () => root.render(<ProjectMemory deps={deps} current={() => true} />));
        await flush();
        await settleGet(gets[0]!, "ok");
        return snapshot();
      },
      actions() {
        const choices: MemoryAction[] = [];
        const pendingGets = gets.filter((get) => !get.settled);
        const removable = server.filter((record) => record.id !== live?.id && record.id !== failureId);
        if (live) {
          choices.push({ kind: "settle_delete_ok", id: live.id, early: true });
          choices.push({ kind: "settle_delete_ok", id: live.id, early: false });
          choices.push({ kind: "settle_delete_fail", id: live.id });
          choices.push({ kind: "cancel_delete", id: live.id });
          choices.push({ kind: "emit_change" });
          choices.push({ kind: "external_add", id: `x-${nextNote++}` });
          for (const id of removable.map((record) => record.id)) {
            choices.push({ kind: "external_remove", id });
          }
          for (const get of pendingGets) {
            choices.push({ kind: "get_ok", seq: get.seq });
            choices.push({ kind: "get_fail", seq: get.seq });
          }
        } else if (failureId) {
          choices.push({ kind: "retry_delete", id: failureId });
          choices.push({ kind: "close_error_dialog" });
          choices.push({ kind: "emit_change" });
          choices.push({ kind: "external_add", id: `x-${nextNote++}` });
          for (const id of removable.map((record) => record.id)) {
            choices.push({ kind: "external_remove", id });
          }
          for (const get of pendingGets) {
            choices.push({ kind: "get_ok", seq: get.seq });
            choices.push({ kind: "get_fail", seq: get.seq });
          }
        } else {
          choices.push({ kind: "emit_change" });
          choices.push({ kind: "external_add", id: `x-${nextNote++}` });
          for (const id of removable.map((record) => record.id)) {
            choices.push({ kind: "external_remove", id });
          }
          // A user can only retire a row currently painted; when a catch-up GET is still in flight the UI may lag the
          // server truth, so choose from the observed list rather than the reference model.
          for (const id of uiIds()) choices.push({ kind: "start_retire", id });
          for (const get of pendingGets) {
            choices.push({ kind: "get_ok", seq: get.seq });
            choices.push({ kind: "get_fail", seq: get.seq });
          }
        }
        return choices;
      },
      async step(_stateBefore, action) {
        lastGetCheck = null;
        lastSettle = null;
        coverage.steps++;
        switch (action.kind) {
          case "emit_change":
            await act(async () => emit());
            await flush();
            break;
          case "external_add": {
            const record: ProjectMemoryRecord = {
              id: action.id,
              type: "outcome",
              text: `Seeded external note ${action.id}.`,
              recorded_at: WHEN,
            };
            server.push({ ...record });
            known.set(record.id, { ...record });
            await act(async () => emit());
            await flush();
            if (live) coverage.addDuringBusy++;
            break;
          }
          case "external_remove":
            server = server.filter((record) => record.id !== action.id);
            await act(async () => emit());
            await flush();
            if (live) coverage.removeDuringBusy++;
            break;
          case "get_ok":
            await settleGet(gets.find((get) => get.seq === action.seq)!, "ok");
            break;
          case "get_fail":
            await settleGet(gets.find((get) => get.seq === action.seq)!, "fail");
            break;
          case "start_retire":
            await startRetire(action.id);
            break;
          case "settle_delete_ok":
            await settleDeleteOk(action);
            break;
          case "settle_delete_fail":
            await settleDeleteFail(action);
            break;
          case "cancel_delete":
            await cancelDelete(action);
            break;
          case "retry_delete":
            await clickDialogConfirm();
            if (live) {
              failureId = null;
              statusById.set(live.id, "inflight");
              coverage.retry++;
            }
            break;
          case "close_error_dialog":
            await clickDialogCancel();
            failureId = null;
            coverage.closeError++;
            break;
        }
        return { state: snapshot(), observed: observed() };
      },
      invariants({ observed: current }) {
        const problems: string[] = [];
        for (const [id, status] of statusById) {
          const present = current.uiIds.includes(id);
          if ((status === "inflight" || status === "success") && present) {
            problems.push(`retired record ${id} visible after ${status}`);
          }
          // A failed/canceled retire rolls the row back while the hub still holds it. A later external delete can
          // remove that same row legitimately, after which a fresh read dropping it is the required convergence.
          const stillOnServer = server.some((record) => record.id === id);
          if ((status === "failure" || status === "canceled") && stillOnServer && !present) {
            problems.push(`rolled-back record ${id} missing despite still being on the server`);
          }
        }
        if (failureId) {
          if (!current.dialogOpen) problems.push(`failure dialog for ${failureId} disappeared`);
          if (!current.dialogError.includes(MODEL_FAIL_MESSAGE)) {
            problems.push(`failure error text for ${failureId} was swallowed by a refresh`);
          }
        } else if (live && !current.dialogOpen) {
          problems.push("busy retire dialog disappeared before settle");
        } else if (!live && !failureId && current.dialogOpen) {
          problems.push("dialog stayed open with no active or failed retirement");
        }
        if (lastGetCheck?.aborted && current.uiIds.join("|") !== lastGetCheck.before.join("|")) {
          problems.push("an aborted pre-DELETE GET repainted the list");
        }
        const settle = lastSettle;
        if (settle?.dirty) {
          const fresh = gets.filter((get) => get.seq > settle.getsBefore);
          if (fresh.length === 0) problems.push("fenced/suppressed settle did not queue a catch-up GET");
          else if (fresh.some((get) => get.signal.aborted)) problems.push("the catch-up GET was aborted");
        }
        return problems;
      },
    };

    async function drainAndConverge(seed: number) {
      if (live) await settleDeleteOk({ kind: "settle_delete_ok", id: live.id, early: false });
      for (const get of [...gets]) {
        if (!get.settled) await settleGet(get, "ok");
      }
      await flush();
      // One final idle frame forces a fresh read even when no write was queued; it must not dismiss an open error.
      await act(async () => emit());
      await flush();
      const finalGet = gets[gets.length - 1];
      if (finalGet && !finalGet.settled) {
        finalGet.settled = true;
        await act(async () => finalGet.resolve({ records: cloneRecords(server) }));
        await flush();
      }
      for (const get of gets) {
        if (!get.settled) await settleGet(get, "ok");
      }
      await flush();
      const uiIdsNow = uiIds();
      const truthIds = server.map((record) => record.id);
      if (uiIdsNow.join("|") !== truthIds.join("|")) {
        throw new Error(`seed ${seed}: UI ${JSON.stringify(uiIdsNow)} != server truth ${JSON.stringify(truthIds)}`);
      }
      if (failureId) {
        if (!dialog()) throw new Error(`seed ${seed}: failure dialog disappeared during final refresh`);
        if (!dialogError().includes(MODEL_FAIL_MESSAGE)) {
          throw new Error(`seed ${seed}: failure error swallowed during final refresh`);
        }
        coverage.failureDialogRefreshed++;
      }
    }

    function cleanup() {
      act(() => root.unmount());
      host.remove();
    }

    return { model, drainAndConverge, cleanup };
  }

  it("converges across bounded seeded interleavings of reads, writes and retirement", async () => {
    const SEED_COUNT = 40;
    const STEPS_PER_SEED = 24;
    const coverage: MemoryCoverage = {
      steps: 0,
      startRetire: 0,
      interruptedAtStart: 0,
      busyEvents: 0,
      deleteOk: 0,
      deleteFail: 0,
      deleteCancel: 0,
      retry: 0,
      closeError: 0,
      addDuringBusy: 0,
      removeDuringBusy: 0,
      abortedGetSettled: 0,
      outOfOrderGetSettled: 0,
      getFail: 0,
      earlyResponse: 0,
      dirtySettle: 0,
      failureDialogRefreshed: 0,
    };

    for (let seed = 1; seed <= SEED_COUNT; seed++) {
      const harness = createMemoryFenceHarness(coverage);
      try {
        const result = await runMbtAsync(harness.model, seed, { steps: STEPS_PER_SEED });
        if (!result.ok) {
          const violation = result.violation!;
          const trace = result.steps.map((step) => JSON.stringify(step.action)).join("\n");
          expect.fail(
            `seed ${seed} step ${violation.stepIndex} (${JSON.stringify(violation.action)}): `
            + `${violation.invariant}\nobserved=${JSON.stringify(violation.observed)}\nTRACE:\n${trace}`,
          );
        }
        await harness.drainAndConverge(seed);
      } finally {
        harness.cleanup();
      }
    }

    // Non-vacuity: every fence edge and settle order must have been exercised across the fixed seed set.
    expect(coverage.steps).toBeGreaterThanOrEqual(SEED_COUNT * STEPS_PER_SEED);
    expect(coverage.startRetire).toBeGreaterThan(SEED_COUNT);
    expect(coverage.interruptedAtStart).toBeGreaterThan(10);
    expect(coverage.busyEvents).toBeGreaterThan(10);
    expect(coverage.deleteOk).toBeGreaterThan(10);
    expect(coverage.deleteFail).toBeGreaterThan(5);
    expect(coverage.deleteCancel).toBeGreaterThan(5);
    expect(coverage.addDuringBusy).toBeGreaterThan(5);
    expect(coverage.removeDuringBusy).toBeGreaterThan(5);
    expect(coverage.abortedGetSettled).toBeGreaterThan(10);
    expect(coverage.outOfOrderGetSettled).toBeGreaterThan(5);
    expect(coverage.getFail).toBeGreaterThan(5);
    expect(coverage.earlyResponse).toBeGreaterThan(5);
    expect(coverage.dirtySettle).toBeGreaterThan(10);
    expect(coverage.failureDialogRefreshed).toBeGreaterThan(5);
  }, 300_000);
});

describe("ProjectMemory desk", () => {
  it("derives the desk identity from credential, assistant and project", () => {
    const auth = { token: "tok-a", tokenOwner: "owner-a", headers: { "X-Persona-Manager": "assistant" } };
    const key = projectMemoryScopeKey("project-a", auth);
    expect(projectMemoryScopeKey("project-a", { ...auth })).toBe(key);
    expect(projectMemoryScopeKey("project-b", auth)).not.toBe(key);
    expect(projectMemoryScopeKey("project-a", { ...auth, headers: { "X-Persona-Manager": "other" } })).not.toBe(key);
    expect(projectMemoryScopeKey("project-a", { ...auth, token: "tok-b" })).not.toBe(key);
    expect(projectMemoryScopeKey("project-a", { ...auth, tokenOwner: "owner-b" })).not.toBe(key);
    expect(key).not.toContain("tok-a");
  });

  it("bypasses in-flight GET coalescing only for a fresh re-read", async () => {
    apiSpy.fn.mockClear();
    apiSpy.fn.mockResolvedValue({ records: [] });
    const deps = projectMemoryDeps("proj", { token: "tok", tokenOwner: "owner", headers: { "X-Persona-Manager": "assistant" } });
    await deps.list(undefined);
    await deps.list(undefined, { fresh: true });
    expect(apiSpy.fn).toHaveBeenCalledTimes(2);
    const first = apiSpy.fn.mock.calls[0]!;
    const second = apiSpy.fn.mock.calls[1]!;
    expect(first[0]).toBe("/kb/projects/proj/memory");
    expect(first[1].dedupe).toBeUndefined();
    expect(second[1].dedupe).toBe(false);
    expect(second[1].method).toBeUndefined();
  });

  it("distinguishes the supported empty state from the unavailable state", async () => {
    await mount({ list: listOf([]), retire: vi.fn() });
    expect(host.querySelector("[data-memory-empty]")).toBeTruthy();
    expect(host.textContent).toContain(t("knowledge-projectmemory.empty_title"));
    expect(host.textContent).toContain(t("knowledge-projectmemory.empty"));
    expect(host.textContent).not.toContain(t("knowledge-projectmemory.no_results_title"));
    expect(host.textContent).not.toContain(t("knowledge-projectmemory.unavailable_title"));

    const failed = vi.fn(async () => {
      throw new ApiError(500, "hub is restarting", {});
    });
    await act(async () => root.render(<ProjectMemory deps={{ list: failed, retire: vi.fn(), formatError: (e) => (e instanceof ApiError ? e.message : String(e)) }} current={() => true} />));
    await flush();
    expect(host.querySelector("[data-memory-empty]")).toBeNull();
    expect(host.textContent).toContain(t("knowledge-projectmemory.unavailable_title"));
    expect(host.textContent).toContain(t("knowledge-projectmemory.load_failed", { error: "hub is restarting" }));
    expect(host.textContent).not.toContain(t("knowledge-projectmemory.empty_title"));
  });

  it("opens full text from a short list without expanding, shows time and source, and returns to the original row", async () => {
    stubNarrow(true);
    await mount({ list: listOf(MEMORY.slice(0, 3)), retire: vi.fn(), formatAgo: () => "2 hours ago" });
    expect(host.querySelector("[data-show-all]")).toBeNull();
    const row = rowOf("pit-1")!;
    expect(row).toBeTruthy();
    await act(async () => row.click());
    await waitForReader();
    const reader = readerOf()!;
    expect(reader.textContent).toContain("Never fetch the personal fork.");
    expect(reader.textContent).toContain("2 hours ago");
    expect(reader.textContent).toContain(t("knowledge-projectmemory.reader_source"));
    expect(reader.textContent).toContain(t("knowledge-projectmemory.reader_heading"));
    expect(reader.querySelector("a")).toBeNull();
    expect(document.activeElement).toBe(reader.querySelector("[data-reader-back]"));
    expect(rowOf("pit-1")!.getAttribute("aria-current")).toBe("true");
    expect(rowOf("pit-1")!.textContent).toContain(t("knowledge-projectmemory.reading_badge"));
    // Back returns to the list and lands on the original record.
    await act(async () => reader.querySelector<HTMLButtonElement>("[data-reader-back]")!.click());
    await flush();
    expect(readerOf()).toBeNull();
    const backRow = rowOf("pit-1")!;
    expect(document.activeElement).toBe(backRow);
    expect(backRow.getAttribute("aria-current")).toBe("true");
    expect(backRow.textContent).toContain(t("knowledge-projectmemory.last_read_badge"));
  });

  it("filters by type, searches body text, and shows a no-results state distinct from empty", async () => {
    await mount({ list: listOf(MEMORY), retire: vi.fn() });
    await act(async () => host.querySelector<HTMLButtonElement>("[data-show-all]")!.click());
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(MEMORY.length);
    expect(host.textContent).toContain(t("knowledge-projectmemory.showing_count", { shown: 6, total: 6 }));
    expect(host.querySelector('[data-memory-filter="all"]')!.getAttribute("aria-checked")).toBe("true");

    // Type filter.
    const decision = host.querySelector<HTMLButtonElement>('[data-memory-filter="decision"]')!;
    await act(async () => decision.click());
    await flush();
    expect(decision.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('[data-memory-filter="all"]')!.getAttribute("aria-checked")).toBe("false");
    expect(host.querySelectorAll("li")).toHaveLength(2);
    expect(host.textContent).toContain("Ship the memory route behind full credentials.");
    expect(host.textContent).toContain("Keep the UI in web/.");
    expect(host.textContent).not.toContain("Never fetch the personal fork.");
    expect(host.textContent).toContain(t("knowledge-projectmemory.showing_count", { shown: 2, total: 6 }));

    // Body search narrows further (case-insensitive, all words).
    const search = searchOf()!;
    await act(async () => setInputValue(search, "KEEP ui"));
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(1);
    expect(host.textContent).toContain("Keep the UI in web/.");

    // No results is its own state, not the empty state.
    await act(async () => setInputValue(search, "zzz nothing"));
    await flush();
    expect(host.querySelector("[data-memory-no-results]")).toBeTruthy();
    expect(host.textContent).toContain(t("knowledge-projectmemory.no_results_title"));
    expect(host.textContent).not.toContain(t("knowledge-projectmemory.empty_title"));
    expect(host.querySelector("[data-memory-empty]")).toBeNull();

    // Clear filters restores the full expanded list.
    await act(async () => buttons(t("knowledge-projectmemory.clear_filters"))[0]!.click());
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(MEMORY.length);
    expect(searchOf()!.value).toBe("");

    // Clear search button empties the field.
    await act(async () => setInputValue(searchOf()!, "owner"));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>("[data-memory-clear-search]")!.click());
    await flush();
    expect(searchOf()!.value).toBe("");

    // Collapsing resets the filter and returns to the five-row preview.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-memory-filter="pitfall"]')!.click());
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(2);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-show-all]")!.click());
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(5);
    expect(host.querySelector("[data-memory-search]")).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>("[data-show-all]")!.click());
    await flush();
    expect(host.querySelector('[data-memory-filter="all"]')!.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelectorAll("li")).toHaveLength(6);
  });

  it("supports keyboard filtering, reading and cancelling", async () => {
    stubNarrow(true);
    await mount({ list: listOf(MEMORY), retire: vi.fn() });
    await act(async () => host.querySelector<HTMLButtonElement>("[data-show-all]")!.click());
    await flush();
    const all = host.querySelector<HTMLButtonElement>('[data-memory-filter="all"]')!;
    await act(async () => all.focus());
    await act(async () => {
      all.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-memory-filter="decision"]')!.getAttribute("aria-checked")).toBe("true");
    expect(document.activeElement).toBe(host.querySelector('[data-memory-filter="decision"]'));
    // Search field is reachable and labelled.
    const search = searchOf()!;
    expect(search.getAttribute("aria-label")).toBe(t("knowledge-projectmemory.search_label"));
    await act(async () => setInputValue(search, "memory route"));
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(1);
    const row = rowOf("dec-1")!;
    await act(async () => {
      row.focus();
      row.click();
    });
    await waitForReader();
    expect(document.activeElement).toBe(readerOf()!.querySelector("[data-reader-back]"));
    // Escape cancels reading and returns to the record.
    await act(async () => {
      readerOf()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(readerOf()).toBeNull();
    expect(document.activeElement).toBe(rowOf("dec-1"));
    // The retire confirmation can also be cancelled from the keyboard with Escape.
    await act(async () => host.querySelector<HTMLButtonElement>('[data-memory-row-retire="dec-1"]')!.click());
    expect(dialog()).toBeTruthy();
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(dialog()).toBeNull();
  });

  it("keeps the last read list and marks it stale when a refresh fails, then clears on retry", async () => {
    let fail = false;
    const list = vi.fn(async () => {
      if (fail) throw new ApiError(500, "refresh failed", {});
      return { records: MEMORY.slice(0, 2) };
    });
    let notify: () => void = () => {};
    const onError = vi.fn();
    await mount({
      list,
      retire: vi.fn(),
      subscribeChanged: (listener) => {
        notify = listener;
        return () => {};
      },
      formatError: (e) => (e instanceof ApiError ? e.message : String(e)),
      onError,
    });
    expect(host.textContent).toContain(MEMORY[0]!.text);
    fail = true;
    await act(async () => notify());
    await flush();
    // Old data stays readable and is marked as the last read.
    expect(host.textContent).toContain(MEMORY[0]!.text);
    expect(host.textContent).toContain(MEMORY[1]!.text);
    expect(host.querySelector("[data-memory-stale-banner]")).toBeTruthy();
    expect(host.textContent).toContain(t("knowledge-projectmemory.stale_title"));
    expect(host.textContent).toContain(t("knowledge-projectmemory.stale_body", { error: "refresh failed" }));
    expect(host.querySelector("[data-memory-empty]")).toBeNull();
    expect(onError).toHaveBeenCalledWith("refresh failed");
    // Retry succeeds and clears the stale mark.
    fail = false;
    await act(async () => buttons(t("knowledge-projectmemory.retry"))[0]!.click());
    await flush();
    expect(host.querySelector("[data-memory-stale-banner]")).toBeNull();
    expect(host.textContent).toContain(MEMORY[0]!.text);
  });

  it("blocks a double-click on the retire confirm and sends one DELETE", async () => {
    let resolveDelete!: (value: ProjectMemoryRetireResponse) => void;
    const retire = vi.fn(
      () =>
        new Promise<ProjectMemoryRetireResponse>((resolve) => {
          resolveDelete = resolve;
        }),
    );
    await mount({ list: listOf(MEMORY.slice(0, 2)), retire });
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    const confirm = buttons(t("knowledge-projectmemory.retire")).at(-1)!;
    await act(async () => {
      confirm.click();
      confirm.click();
      confirm.click();
    });
    await flush();
    expect(retire).toHaveBeenCalledTimes(1);
    const busyConfirm = buttons(t("knowledge-projectmemory.retire")).at(-1)!;
    expect(busyConfirm.disabled).toBe(true);
    expect(busyConfirm.getAttribute("aria-busy")).toBe("true");
    await act(async () => resolveDelete(retireResult([MEMORY[1]!])));
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).not.toContain(MEMORY[0]!.text);
  });

  it("rolls back and keeps the readable list when retirement is refused", async () => {
    const retire = vi.fn(async () => {
      throw new ApiError(403, "The knowledge base is read-only.", { code: "kb_read_only" });
    });
    await mount({
      list: listOf(MEMORY.slice(0, 2)),
      retire,
      formatError: (e) => (e instanceof ApiError ? e.message : String(e)),
    });
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    // The list is restored and stays readable; the dialog and the section both say why.
    expect(host.textContent).toContain(MEMORY[0]!.text);
    expect(host.textContent).toContain(MEMORY[1]!.text);
    expect(dialog()).toBeTruthy();
    expect(dialog()!.querySelector('[role="alert"]')!.textContent).toContain("The knowledge base is read-only.");
    expect(host.querySelector('[data-memory-notice="error"]')!.textContent).toContain("The knowledge base is read-only.");
    await act(async () => {
      const cancel = [...dialog()!.querySelectorAll<HTMLButtonElement>("button")].find(
        (b) => b.textContent?.trim() === t("common.cancel"),
      )!;
      cancel.click();
    });
    await flush();
    expect(dialog()).toBeNull();
    // Reading still works after the refusal.
    await act(async () => rowOf("dec-1")!.click());
    await waitForReader();
    expect(readerOf()!.textContent).toContain(MEMORY[0]!.text);
  });

  it("re-reads authoritatively with a fresh GET after a DELETE answers 404", async () => {
    const server: ProjectMemoryRecord[] = [MEMORY[0]!, MEMORY[1]!];
    const calls: Array<{ fresh: boolean | undefined }> = [];
    const list = vi.fn(async (_signal?: AbortSignal, options?: { fresh?: boolean }) => {
      calls.push({ fresh: options?.fresh });
      return { records: server.map((r) => ({ ...r })) };
    });
    const retire = vi.fn(async () => {
      server.splice(0, 1);
      throw new ApiError(404, "project memory record not found", {});
    });
    await mount({
      list,
      retire,
      formatError: (e) => (e instanceof ApiError ? e.message : String(e)),
    });
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(host.textContent).toContain(t("knowledge-projectmemory.gone_notice"));
    expect(list.mock.calls.length).toBeGreaterThanOrEqual(2);
    expect(calls[calls.length - 1]!.fresh).toBe(true);
    expect(host.textContent).toContain(MEMORY[1]!.text);
    expect(host.textContent).not.toContain(MEMORY[0]!.text);
  });

  it("coalesces several kb.changed frames during a retire into at most one catch-up read", async () => {
    const server: ProjectMemoryRecord[] = [MEMORY[0]!, MEMORY[1]!];
    const gets: Array<{ signal: AbortSignal; fresh: boolean | undefined; resolve: (value: { records: ProjectMemoryRecord[] }) => void }> = [];
    const list = vi.fn(
      (signal?: AbortSignal, options?: { fresh?: boolean }) =>
        new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => {
          gets.push({ signal: signal!, fresh: options?.fresh, resolve });
        }),
    );
    let resolveDelete!: (value: ProjectMemoryRetireResponse) => void;
    const retire = vi.fn(
      () =>
        new Promise<ProjectMemoryRetireResponse>((resolve) => {
          resolveDelete = resolve;
        }),
    );
    let notify: () => void = () => {};
    await mount({
      list,
      retire,
      subscribeChanged: (listener) => {
        notify = listener;
        return () => {};
      },
    });
    await act(async () => gets[0]!.resolve({ records: server }));
    await flush();
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    const before = gets.length;
    await act(async () => {
      notify();
      notify();
      notify();
    });
    await flush();
    expect(gets.length).toBe(before);
    await act(async () => resolveDelete(retireResult([MEMORY[1]!])));
    await flush();
    expect(gets.length).toBe(before + 1);
    const catchUp = gets[gets.length - 1]!;
    expect(catchUp.fresh).toBe(true);
    expect(catchUp.signal.aborted).toBe(false);
    await act(async () => catchUp.resolve({ records: [MEMORY[1]!] }));
    await flush();
    expect(host.textContent).toContain(MEMORY[1]!.text);
    expect(host.textContent).not.toContain(MEMORY[0]!.text);
  });

  it("keeps the reader and confirm dialog mounted while the last record retires", async () => {
    let rejectDelete!: (error: unknown) => void;
    let resolveDelete!: (value: ProjectMemoryRetireResponse) => void;
    let attempt = 0;
    const retire = vi.fn(
      () =>
        new Promise<ProjectMemoryRetireResponse>((resolve, reject) => {
          attempt += 1;
          if (attempt === 1) rejectDelete = reject;
          else resolveDelete = resolve;
        }),
    );
    await mount({ list: listOf(MEMORY.slice(0, 1)), retire });
    await act(async () => rowOf("dec-1")!.click());
    await waitForReader();
    await act(async () => host.querySelector<HTMLButtonElement>("[data-memory-reader-retire]")!.click());
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    // The optimistic list is empty, yet the reader and dialog stay mounted and busy.
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    expect(readerOf()!.textContent).toContain(MEMORY[0]!.text);
    expect(host.querySelector("[data-memory-row]")).toBeNull();
    expect(buttons(t("knowledge-projectmemory.retire")).at(-1)!.getAttribute("aria-busy")).toBe("true");
    // Failure rolls back the row and keeps the reader open with the error.
    await act(async () => rejectDelete(new Error("network down")));
    await flush();
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    expect(rowOf("dec-1")!.textContent).toContain(MEMORY[0]!.text);
    expect(dialog()!.querySelector('[role="alert"]')!.textContent).toContain("network down");
    // Retry succeeds: the last record goes, the reader closes and the empty state appears.
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeTruthy();
    expect(readerOf()).toBeTruthy();
    await act(async () => resolveDelete(retireResult([])));
    await flush();
    expect(dialog()).toBeNull();
    expect(readerOf()).toBeNull();
    expect(host.querySelector("[data-memory-empty]")).toBeTruthy();
    expect(host.textContent).toContain(t("knowledge-projectmemory.empty_title"));
  });

  it("isolates a project, assistant or credential switch and re-reads when the project opens again", async () => {
    const recordA: ProjectMemoryRecord = { id: "a-1", type: "decision", text: "Old project decision.", recorded_at: WHEN };
    const recordB: ProjectMemoryRecord = { id: "b-1", type: "outcome", text: "New project outcome.", recorded_at: WHEN };
    const recordC: ProjectMemoryRecord = { id: "c-1", type: "pitfall", text: "Other credential pitfall.", recorded_at: WHEN };
    const makeList = () => {
      const gets: Array<{ signal: AbortSignal; resolve: (value: { records: ProjectMemoryRecord[] }) => void }> = [];
      const list = vi.fn(
        (signal?: AbortSignal) =>
          new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => {
            gets.push({ signal: signal!, resolve });
          }),
      );
      return { list, gets };
    };
    const a = makeList();
    const b = makeList();
    const c = makeList();
    let notifyA: () => void = () => {};
    const depsA: ProjectMemoryDeps = {
      list: a.list,
      retire: vi.fn(),
      scopeKey: "owner-a|assistant|project-a",
      subscribeChanged: (listener) => {
        notifyA = listener;
        return () => {};
      },
    };
    const depsB: ProjectMemoryDeps = { list: b.list, retire: vi.fn(), scopeKey: "owner-a|assistant|project-b" };
    const depsC: ProjectMemoryDeps = { list: c.list, retire: vi.fn(), scopeKey: "owner-b|assistant|project-a" };
    await act(async () => root.render(<ProjectMemory deps={depsA} current={() => true} />));
    await flush();
    await act(async () => a.gets[0]!.resolve({ records: [recordA] }));
    await flush();
    expect(host.textContent).toContain(recordA.text);
    await act(async () => notifyA());
    await flush();
    const staleRead = a.gets[1]!;
    expect(staleRead.signal.aborted).toBe(false);
    await act(async () => buttons(t("knowledge-projectmemory.retire"))[0]!.click());
    expect(dialog()).toBeTruthy();

    // Switch project: the old read is cancelled at once; the old prompt and list never show in the new page.
    await act(async () => root.render(<ProjectMemory deps={depsB} current={() => true} />));
    await flush();
    expect(staleRead.signal.aborted).toBe(true);
    expect(dialog()).toBeNull();
    expect(host.textContent).not.toContain(recordA.text);
    expect(host.textContent).not.toContain(t("knowledge-projectmemory.retire_title"));
    await act(async () => staleRead.resolve({ records: [recordA] }));
    await flush();
    expect(host.textContent).not.toContain(recordA.text);
    expect(b.list).toHaveBeenCalledTimes(1);
    await act(async () => b.gets[0]!.resolve({ records: [recordB] }));
    await flush();
    expect(host.textContent).toContain(recordB.text);

    // Switch credential (same project id, different owner): old list dropped, new scope reads itself.
    await act(async () => root.render(<ProjectMemory deps={depsC} current={() => true} />));
    await flush();
    expect(host.textContent).not.toContain(recordB.text);
    expect(c.list).toHaveBeenCalledTimes(1);
    await act(async () => c.gets[0]!.resolve({ records: [recordC] }));
    await flush();
    expect(host.textContent).toContain(recordC.text);

    // Returning to project A opens it again and re-reads: the cancelled read was not a server withdrawal.
    await act(async () => root.render(<ProjectMemory deps={depsA} current={() => true} />));
    await flush();
    expect(a.list).toHaveBeenCalledTimes(3);
    const backRead = a.gets[2]!;
    expect(backRead.signal.aborted).toBe(false);
    await act(async () => backRead.resolve({ records: [recordA] }));
    await flush();
    expect(host.textContent).toContain(recordA.text);
  });

  it("cancels an in-flight read when the credential or assistant stops being current", async () => {
    const gets: Array<{ signal: AbortSignal; resolve: (value: { records: ProjectMemoryRecord[] }) => void }> = [];
    const list = vi.fn(
      (signal?: AbortSignal) =>
        new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => {
          gets.push({ signal: signal!, resolve });
        }),
    );
    let isCurrent = true;
    const deps: ProjectMemoryDeps = { list, retire: vi.fn() };
    await act(async () => root.render(<ProjectMemory deps={deps} current={() => isCurrent} />));
    await flush();
    expect(gets).toHaveLength(1);
    expect(gets[0]!.signal.aborted).toBe(false);
    isCurrent = false;
    await act(async () => root.render(<ProjectMemory deps={deps} current={() => isCurrent} />));
    await flush();
    expect(gets[0]!.signal.aborted).toBe(true);
    await act(async () => gets[0]!.resolve({ records: [MEMORY[0]!] }));
    await flush();
    expect(host.textContent).not.toContain(MEMORY[0]!.text);
  });

  it("cancels the in-flight read on unmount without a withdrawal and reads again on return", async () => {
    const gets: Array<{ signal: AbortSignal; resolve: (value: { records: ProjectMemoryRecord[] }) => void }> = [];
    const list = vi.fn(
      (signal?: AbortSignal) =>
        new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => {
          gets.push({ signal: signal!, resolve });
        }),
    );
    const deps: ProjectMemoryDeps = { list, retire: vi.fn() };
    await act(async () => root.render(<ProjectMemory deps={deps} current={() => true} />));
    await flush();
    expect(gets).toHaveLength(1);
    expect(gets[0]!.signal.aborted).toBe(false);
    await act(async () => root.unmount());
    expect(gets[0]!.signal.aborted).toBe(true);
    // Leaving cancels only the browser read; opening the project again reads the authoritative list anew.
    root = createRoot(host);
    await act(async () => root.render(<ProjectMemory deps={deps} current={() => true} />));
    await flush();
    expect(list).toHaveBeenCalledTimes(2);
    expect(gets[1]!.signal.aborted).toBe(false);
    await act(async () => gets[1]!.resolve({ records: [MEMORY[0]!] }));
    await flush();
    expect(host.textContent).toContain(MEMORY[0]!.text);
  });
});

describe("ProjectMemory layout-aware focus and Escape", () => {
  it("focuses Back when the desk container is one column on a wide viewport", async () => {
    stubNarrow(false);
    await mount({ list: listOf(MEMORY.slice(0, 3)), retire: vi.fn() });
    stubDeskWidth(400);
    const row = rowOf("pit-1")!;
    await act(async () => {
      row.focus();
      row.click();
    });
    await waitForReader();
    expect(document.activeElement).toBe(readerOf()!.querySelector("[data-reader-back]"));
  });

  it("keeps the reading pane open on Escape from the search field and in side-by-side layout", async () => {
    stubNarrow(false);
    await mount({ list: listOf(MEMORY), retire: vi.fn() });
    stubDeskWidth(900);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-show-all]")!.click());
    await flush();
    const row = rowOf("pit-1")!;
    await act(async () => {
      row.focus();
      row.click();
    });
    await waitForReader();
    // Side by side, opening keeps the focus on the row and Escape does nothing.
    expect(document.activeElement).toBe(row);
    await act(async () => {
      readerOf()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(readerOf()).toBeTruthy();
    // In a one-column container Escape goes back as Back does, except while editing the search field.
    stubDeskWidth(400);
    const search = searchOf()!;
    await act(async () => {
      search.focus();
      setInputValue(search, "fork");
      search.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(readerOf()).toBeTruthy();
    await act(async () => {
      readerOf()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(readerOf()).toBeNull();
    expect(document.activeElement).toBe(rowOf("pit-1"));
  });

  it("restores focus to the next valid row after retiring a row that is not open", async () => {
    const remaining = [MEMORY[0]!, MEMORY[2]!];
    await mount({ list: listOf(MEMORY.slice(0, 3)), retire: vi.fn(async () => retireResult(remaining)) });
    const opener = host.querySelector<HTMLButtonElement>('[data-memory-row-retire="pit-1"]')!;
    await act(async () => {
      opener.focus();
      opener.click();
    });
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(rowOf("pit-1")).toBeNull();
    expect(document.activeElement).toBe(rowOf("out-1"));
  });

  it("restores focus to the next row after retiring the record open in the reader", async () => {
    stubNarrow(true);
    const remaining = [MEMORY[0]!, MEMORY[2]!];
    await mount({ list: listOf(MEMORY.slice(0, 3)), retire: vi.fn(async () => retireResult(remaining)) });
    const row = rowOf("pit-1")!;
    await act(async () => {
      row.focus();
      row.click();
    });
    await waitForReader();
    await act(async () => readerOf()!.querySelector<HTMLButtonElement>("[data-memory-reader-retire]")!.click());
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(readerOf()).toBeNull();
    expect(document.activeElement).toBe(rowOf("out-1"));
  });

  it("restores focus after retiring a record in the collapsed preview", async () => {
    const remaining = MEMORY.filter((record) => record.id !== "pit-2");
    await mount({ list: listOf(MEMORY), retire: vi.fn(async () => retireResult(remaining)) });
    expect(host.querySelectorAll("li")).toHaveLength(5);
    expect(searchOf()).toBeNull();
    const opener = host.querySelector<HTMLButtonElement>('[data-memory-row-retire="pit-2"]')!;
    await act(async () => {
      opener.focus();
      opener.click();
    });
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(rowOf("pit-2")).toBeNull();
    // The sixth record takes the freed preview slot and receives the focus.
    expect(rowOf("out-2")).toBeTruthy();
    expect(document.activeElement).toBe(rowOf("out-2"));
  });

  it("restores focus after a 404 retire when the authoritative read removes the row", async () => {
    const remaining = [MEMORY[0]!, MEMORY[2]!];
    let reads = 0;
    const pending: Array<(value: { records: ProjectMemoryRecord[] }) => void> = [];
    const list = vi.fn((_signal?: AbortSignal) => {
      reads += 1;
      if (reads === 1) return Promise.resolve({ records: MEMORY.slice(0, 3) });
      return new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => pending.push(resolve));
    });
    const retire = vi.fn(async () => {
      throw new ApiError(404, "gone", {});
    });
    await mount({ list, retire });
    const opener = host.querySelector<HTMLButtonElement>('[data-memory-row-retire="pit-1"]')!;
    await act(async () => {
      opener.focus();
      opener.click();
    });
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    // The 404 closes the dialog while the snapshot still holds the row; the fresh read is still in flight.
    expect(dialog()).toBeNull();
    expect(reads).toBe(2);
    expect(rowOf("pit-1")).toBeTruthy();
    await act(async () => pending[0]!({ records: remaining }));
    await flush();
    expect(rowOf("pit-1")).toBeNull();
    expect(document.activeElement).toBe(rowOf("out-1"));
  });

  it("falls back to Show all when retiring leaves no visible rows", async () => {
    const extra: ProjectMemoryRecord = { id: "dec-3", type: "decision", text: "Unique zebra token.", recorded_at: WHEN };
    const records = [...MEMORY, extra];
    const remaining = records.filter((record) => record.id !== "dec-3");
    await mount({ list: listOf(records), retire: vi.fn(async () => retireResult(remaining)) });
    await act(async () => host.querySelector<HTMLButtonElement>("[data-show-all]")!.click());
    await flush();
    await act(async () => setInputValue(searchOf()!, "zebra"));
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(1);
    const opener = host.querySelector<HTMLButtonElement>('[data-memory-row-retire="dec-3"]')!;
    await act(async () => {
      opener.focus();
      opener.click();
    });
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(host.querySelector("[data-memory-no-results]")).toBeTruthy();
    const showAll = host.querySelector<HTMLButtonElement>("[data-show-all]")!;
    expect(showAll).toBeTruthy();
    expect(document.activeElement).toBe(showAll);
  });

  it("falls back to the search field when retiring leaves no visible rows and no Show all", async () => {
    const remaining = MEMORY.slice(1);
    await mount({ list: listOf(MEMORY), retire: vi.fn(async () => retireResult(remaining)) });
    await act(async () => host.querySelector<HTMLButtonElement>("[data-show-all]")!.click());
    await flush();
    await act(async () => setInputValue(searchOf()!, "Ship"));
    await flush();
    expect(host.querySelectorAll("li")).toHaveLength(1);
    const opener = host.querySelector<HTMLButtonElement>('[data-memory-row-retire="dec-1"]')!;
    await act(async () => {
      opener.focus();
      opener.click();
    });
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(host.querySelector("[data-memory-no-results]")).toBeTruthy();
    expect(host.querySelector("[data-show-all]")).toBeNull();
    expect(document.activeElement).toBe(searchOf());
  });

  it("keeps the reading pane open on Escape from textarea, select and contenteditable targets", async () => {
    stubNarrow(true);
    await mount({ list: listOf(MEMORY.slice(0, 3)), retire: vi.fn() });
    const row = rowOf("pit-1")!;
    await act(async () => {
      row.focus();
      row.click();
    });
    await waitForReader();
    const section = host.querySelector<HTMLElement>("[data-project-memory]")!;
    const textarea = document.createElement("textarea");
    const select = document.createElement("select");
    const editable = document.createElement("div");
    editable.setAttribute("contenteditable", "true");
    section.append(textarea, select, editable);
    for (const target of [textarea, select, editable]) {
      await act(async () => {
        target.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      });
      await flush();
      expect(readerOf()).toBeTruthy();
    }
  });

  it("keeps the user's chosen record focused when a pending 404 read removes the retired row", async () => {
    stubNarrow(false);
    const records = MEMORY.slice(0, 4);
    const pending: Array<(value: { records: ProjectMemoryRecord[] }) => void> = [];
    let reads = 0;
    const list = vi.fn((_signal?: AbortSignal) => {
      reads += 1;
      if (reads === 1) return Promise.resolve({ records });
      return new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => pending.push(resolve));
    });
    const retire = vi.fn(async () => {
      throw new ApiError(404, "gone", {});
    });
    await act(async () => root.render(<ProjectMemory deps={{ list, retire }} current={() => true} />));
    await flush();
    stubDeskWidth(900);
    const opener = host.querySelector<HTMLButtonElement>('[data-memory-row-retire="pit-1"]')!;
    await act(async () => {
      opener.focus();
      opener.click();
    });
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(rowOf("pit-1")).toBeTruthy();
    expect(reads).toBe(2);
    // While the authoritative read is pending, the user opens another record.
    const chosen = rowOf("dec-2")!;
    await act(async () => {
      chosen.focus();
      chosen.click();
    });
    await waitForReader();
    expect(document.activeElement).toBe(chosen);
    await act(async () =>
      pending[0]!({ records: records.filter((record) => record.id !== "pit-1") }),
    );
    await flush();
    expect(rowOf("pit-1")).toBeNull();
    expect(document.activeElement).toBe(rowOf("dec-2"));
  });

  it("keeps focus in the search field when a pending 404 read removes the retired row", async () => {
    stubNarrow(false);
    const records = MEMORY.slice(0, 6);
    const pending: Array<(value: { records: ProjectMemoryRecord[] }) => void> = [];
    let reads = 0;
    const list = vi.fn((_signal?: AbortSignal) => {
      reads += 1;
      if (reads === 1) return Promise.resolve({ records });
      return new Promise<{ records: ProjectMemoryRecord[] }>((resolve) => pending.push(resolve));
    });
    const retire = vi.fn(async () => {
      throw new ApiError(404, "gone", {});
    });
    await act(async () => root.render(<ProjectMemory deps={{ list, retire }} current={() => true} />));
    await flush();
    stubDeskWidth(900);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-show-all]")!.click());
    await flush();
    const opener = host.querySelector<HTMLButtonElement>('[data-memory-row-retire="pit-1"]')!;
    await act(async () => {
      opener.focus();
      opener.click();
    });
    expect(dialog()).toBeTruthy();
    await act(async () => buttons(t("knowledge-projectmemory.retire")).at(-1)!.click());
    await flush();
    expect(dialog()).toBeNull();
    expect(reads).toBe(2);
    const search = searchOf()!;
    await act(async () => search.focus());
    expect(document.activeElement).toBe(search);
    await act(async () =>
      pending[0]!({ records: records.filter((record) => record.id !== "pit-1") }),
    );
    await flush();
    expect(rowOf("pit-1")).toBeNull();
    expect(document.activeElement).toBe(searchOf());
  });
});
