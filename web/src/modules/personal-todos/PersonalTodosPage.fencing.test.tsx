// @vitest-environment jsdom
// Regression tests for async fencing and synchronous double-submit guards in PersonalTodosPage.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { addCatalogs, initI18n, t } from "../../i18n";
import { chooseManager } from "../../lib/manager-choice";
import { reset as resetStore } from "../../lib/store";
import type { PersonalCalendarEntry, PersonalTodo, PersonalTodoHandoffOffers } from "./api";
import { resetPersonalTodoHandoffsForTests } from "./handoff";
import { personalTodos } from "./module";
import { PersonalTodosPage } from "./PersonalTodosPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

type Deferred<T> = {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
};

function defer<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function setControlValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function makeItem(over: Partial<PersonalTodo> = {}): PersonalTodo {
  return {
    id: "todo_pt1",
    title: "Buy oat milk",
    notes: "Two cartons",
    created_at: "2026-12-01T08:00:00Z",
    updated_at: "2026-12-01T08:00:00Z",
    ...over,
  };
}

function makeOffers(): PersonalTodoHandoffOffers {
  return {
    presets: [],
    targets: [],
    more: 0,
    conversations: [],
    more_conversations: 0,
    main: { machine_id: "m1", session_id: "main-1" },
  };
}

let host: HTMLDivElement;
let root: Root;

const settle = async (turns = 8) => {
  for (let i = 0; i < turns; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

beforeEach(async () => {
  localStorage.clear();
  resetPersonalTodoHandoffsForTests();
  await initI18n("en");
  await addCatalogs(personalTodos.locales!);
  chooseManager("alpha");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  if (root) act(() => root.unmount());
  host?.remove();
  resetPersonalTodoHandoffsForTests();
  resetStore();
  act(() => chooseManager(null));
  vi.useRealTimers();
  vi.restoreAllMocks();
  localStorage.clear();
});

describe("PersonalTodosPage fencing and double-submit guards", () => {
  it("aborts superseded calendar item fetch and ignores late response so drawer stays on latest selection", async () => {
    const today = new Date();
    const pad = (n: number) => String(n).padStart(2, "0");
    const todayStr = `${today.getFullYear()}-${pad(today.getMonth() + 1)}-${pad(today.getDate())}`;

    const entryA: PersonalCalendarEntry = {
      id: "todo_cal_a",
      title: "Morning review",
      day: todayStr,
      all_day: true,
      done: false,
      reminding: false,
    };
    const entryB: PersonalCalendarEntry = {
      id: "todo_cal_b",
      title: "Afternoon sync",
      day: todayStr,
      all_day: true,
      done: false,
      reminding: false,
    };

    const fetchA = defer<Response>();
    let signalA: AbortSignal | undefined;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      if (url.pathname === "/api/v1/modules/personal-todos/items") return Response.json({ items: [] });
      if (url.pathname === "/api/v1/modules/personal-todos/calendar") {
        return Response.json({ time_zone: "UTC", entries: [entryA, entryB] });
      }
      if (url.pathname.endsWith("/handoff")) return Response.json(makeOffers());
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_cal_a") {
        signalA = init?.signal ?? undefined;
        return fetchA.promise;
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_cal_b") {
        return Response.json({ item: makeItem({ id: "todo_cal_b", title: "Afternoon sync" }) });
      }
      return new Response("{}", { status: 404 });
    });

    await act(async () => root.render(<PersonalTodosPage path={["calendar", "month", todayStr]} />));
    await settle();

    const findEntry = (title: string) =>
      [...host.querySelectorAll<HTMLElement>('[data-testid="todo-calendar-entry"]')].find((e) =>
        e.textContent?.includes(title),
      )!;

    act(() => findEntry("Morning review").click());
    await settle(2);
    act(() => findEntry("Afternoon sync").click());
    await settle();

    expect(signalA?.aborted).toBe(true);
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')?.getAttribute("data-item-id")).toBe("todo_cal_b");

    // Even if the superseded request settles late, it must not hijack the open drawer.
    act(() => fetchA.resolve(Response.json({ item: makeItem({ id: "todo_cal_a", title: "Morning review" }) })));
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')?.getAttribute("data-item-id")).toBe("todo_cal_b");
    expect(host.querySelector<HTMLTextAreaElement>('[data-testid="drawer-title-input"]')?.value).toBe("Afternoon sync");
  });

  it("blocks synchronous double-submit in quick-add composer before React commits busy state", async () => {
    const createDeferred = defer<Response>();
    let postCount = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: [] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "POST") {
        postCount++;
        return createDeferred.promise;
      }
      return new Response("{}", { status: 404 });
    });

    await act(async () => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    const input = host.querySelector<HTMLInputElement>('[data-testid="personal-todos-title-input"]')!;
    const form = host.querySelector<HTMLFormElement>('[data-testid="personal-todos-quick-add"]')!;
    act(() => setControlValue(input, "Submit once"));
    await settle(2);

    act(() => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    await settle(2);

    expect(postCount).toBe(1);

    act(() => createDeferred.resolve(Response.json({ item: makeItem({ id: "todo_once", title: "Submit once" }) }, { status: 201 })));
    await settle();
    expect(host.textContent).toContain("Submit once");
  });

  it("blocks synchronous double-click on delete confirmation before React commits deleting state", async () => {
    const item = makeItem({ id: "todo_del1", title: "Remove me" });
    const deleteDeferred = defer<Response>();
    let deleteCount = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: [item] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_del1" && method === "DELETE") {
        deleteCount++;
        return deleteDeferred.promise;
      }
      return new Response("{}", { status: 404 });
    });

    await act(async () => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    const moreBtn = host.querySelector<HTMLButtonElement>(
      `button[aria-label="${t("personal-todos.more_actions", { title: item.title })}"]`,
    )!;
    act(() => moreBtn.click());
    await settle();

    const deleteMenuItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes(t("personal-todos.delete")),
    )!;
    act(() => deleteMenuItem.click());
    await settle();

    const confirmBtn = host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-delete-confirm-btn"]')!;
    act(() => {
      confirmBtn.click();
      confirmBtn.click();
    });
    await settle(2);

    expect(deleteCount).toBe(1);

    act(() => deleteDeferred.resolve(new Response(null, { status: 204 })));
    await settle();
    expect(host.querySelector('[data-item-id="todo_del1"]')).toBeNull();
  });

  it("fences out-of-order toggle-done responses so an older PATCH cannot overwrite a newer toggle", async () => {
    const item = makeItem({ id: "todo_tog1", title: "Toggle target", done_at: null });
    const patch1 = defer<Response>();
    const patch2 = defer<Response>();
    let patchCount = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: [item] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_tog1" && method === "PATCH") {
        patchCount++;
        return patchCount === 1 ? patch1.promise : patch2.promise;
      }
      return new Response("{}", { status: 404 });
    });

    await act(async () => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    // Toggle 1: mark done (in-flight).
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-checkbox"]')!.click());
    await settle(2);

    // Switch to Done filter to toggle it back open before patch 1 settles.
    const doneTab = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.startsWith(t("personal-todos.filter_done")),
    )!;
    act(() => doneTab.click());
    await settle(2);

    // Toggle 2: reopen (in-flight).
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-checkbox"]')!.click());
    await settle(2);

    // Switch back to Active filter; item is optimistically active.
    const activeTab = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) =>
      b.textContent?.startsWith(t("personal-todos.filter_active")),
    )!;
    act(() => activeTab.click());
    await settle(2);
    expect(patchCount).toBe(2);

    // Newer PATCH #2 finishes first (done_at: null).
    act(() => patch2.resolve(Response.json({ item: { ...item, done_at: null } })));
    await settle();

    // Older PATCH #1 settles second (done_at set) — must be ignored!
    act(() => patch1.resolve(Response.json({ item: { ...item, done_at: "2026-12-01T10:00:00Z" } })));
    await settle();

    const row = host.querySelector<HTMLElement>('[data-item-id="todo_tog1"]');
    expect(row).not.toBeNull();
    expect(row?.querySelector('[data-testid="personal-todo-checkbox"]')?.getAttribute("aria-checked")).toBe("false");
  });

  it("blocks synchronous double-submit in ImportRemindersDialog before React commits busy state", async () => {
    const importDeferred = defer<Response>();
    let importCount = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: [] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/import/reminders" && method === "POST") {
        importCount++;
        return importDeferred.promise;
      }
      return new Response("{}", { status: 404 });
    });

    await act(async () => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-import-btn"]')!.click());
    await settle();

    const textarea = document.querySelector<HTMLTextAreaElement>('[data-testid="personal-todos-import-input"]')!;
    act(() => setControlValue(textarea, "Buy milk\nCall dentist"));
    await settle(2);

    const submitBtn = document.querySelector<HTMLButtonElement>('[data-testid="personal-todos-import-submit"]')!;
    act(() => {
      submitBtn.click();
      submitBtn.click();
    });
    await settle(2);

    expect(importCount).toBe(1);

    act(() => importDeferred.resolve(Response.json({ created: 2, updated: 0, unchanged: 0, skipped: 0 })));
    await settle();
    expect(document.querySelector('[data-testid="personal-todos-import-result"]')).not.toBeNull();
  });
});
