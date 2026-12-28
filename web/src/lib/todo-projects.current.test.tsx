// @vitest-environment jsdom
// The To-dos page's projects are the current assistant's knowledge base's: another assistant made current reads its
// own, and the last one's are never shown for it meanwhile (docs/assistant/managers.md "The current assistant").
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { setToken } from "./api";
import { chooseManager, resetManagerChoice } from "./manager-choice";
import { resetRoster, setRoster } from "./managers";
import { loadTodoProjects, useTodoProjects, type TodoProject } from "./todo-projects";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => {
  vi.unstubAllGlobals();
  resetRoster();
  resetManagerChoice();
  setToken("");
});

it("reads the projects again for another assistant made current, showing none of the last one's meanwhile", async () => {
  const asked: string[] = [];
  const pending: (() => void)[] = [];
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init: RequestInit = {}) => {
    const manager = new Headers(init.headers).get("X-Persona-Manager") ?? "default";
    const path = new URL(String(input), "http://hub.example.com").pathname;
    // the store reads the new assistant's page too when the pick changes (lib/store.ts): not this list's
    if (path !== "/api/v1/kb/projects") return Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }));
    asked.push(`${path} ${manager}`);
    const body = JSON.stringify({ items: [{ id: `p-${manager}`, name: `Project of ${manager}`, extra: "short · active" }] });
    const answer = () => new Response(body, { headers: { "Content-Type": "application/json" } });
    // the second assistant's answer waits until released
    return manager === "m-2" ? new Promise<Response>((resolve) => pending.push(() => resolve(answer()))) : Promise.resolve(answer());
  }));
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "助手", online: true }, { id: "m-2", name: "工作", online: true }] });
  const shown: TodoProject[][] = [];
  function Probe() {
    shown.push(useTodoProjects());
    return null;
  }
  const root = createRoot(document.createElement("div"));
  const settle = () => act(async () => {
    for (let i = 0; i < 5; i++) await new Promise((resolve) => setTimeout(resolve, 0));
  });
  await act(async () => root.render(<Probe />));
  await settle();
  expect(asked).toEqual(["/api/v1/kb/projects default"]);
  expect(shown.at(-1)!.map((p) => p.slug)).toEqual(["p-default"]);

  await act(async () => chooseManager("m-2"));
  await settle();
  expect(asked).toEqual(["/api/v1/kb/projects default", "/api/v1/kb/projects m-2"]);
  expect(shown.at(-1)).toEqual([]);
  await act(async () => pending.forEach((go) => go()));
  await settle();
  expect(shown.at(-1)!.map((p) => p.slug)).toEqual(["p-m-2"]);
  await act(async () => root.unmount());
});

it("drops stale assistant responses so a slow prior manager read cannot wipe the current manager's projects", async () => {
  let resolveDefault!: (res: Response) => void;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init: RequestInit = {}) => {
    const manager = new Headers(init.headers).get("X-Persona-Manager") ?? "default";
    const path = new URL(String(input), "http://hub.example.com").pathname;
    if (path !== "/api/v1/kb/projects") return Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }));
    const body = (id: string) => JSON.stringify({ items: [{ id, name: id, extra: "short · active" }] });
    if (manager === "default") return new Promise<Response>((resolve) => { resolveDefault = resolve; });
    return Promise.resolve(new Response(body("p-m2"), { headers: { "Content-Type": "application/json" } }));
  }));
  setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Primary", online: true }, { id: "m-2", name: "Work", online: true }] });
  let latest: TodoProject[] = [];
  function Probe() {
    latest = useTodoProjects();
    return null;
  }
  const root = createRoot(document.createElement("div"));
  const flush = () => act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve();
  });
  try {
    // Start an un-aborted refresh on default assistant, then mount and switch to m-2.
    const slowDefault = loadTodoProjects();
    await act(async () => root.render(<Probe />));
    await act(async () => chooseManager("m-2"));
    await flush();
    expect(latest.map((p) => p.slug)).toEqual(["p-m2"]);

    // Slow default-assistant read now resolves; it must NOT overwrite m-2's loaded list.
    resolveDefault(new Response(JSON.stringify({ items: [{ id: "p-old", name: "Old", extra: "short · active" }] }), { headers: { "Content-Type": "application/json" } }));
    await slowDefault;
    await flush();
    expect(latest.map((p) => p.slug)).toEqual(["p-m2"]);
  } finally {
    await act(async () => root.unmount());
  }
});

it("clears cached projects and reloads when the signed-in credential changes", async () => {
  setToken("token-a");
  let tokenForFetch = "";
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init: RequestInit = {}) => {
    const path = new URL(String(input), "http://hub.example.com").pathname;
    if (path !== "/api/v1/kb/projects") return Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }));
    tokenForFetch = new Headers(init.headers).get("Authorization") ?? "";
    if (tokenForFetch === "Bearer token-b") {
      // Account B has no knowledge base (404) -> must see empty list, never Account A's projects.
      return Promise.resolve(new Response(JSON.stringify({ error: "not found" }), { status: 404, headers: { "Content-Type": "application/json" } }));
    }
    return Promise.resolve(new Response(JSON.stringify({ items: [{ id: "secret-a", name: "Secret A", extra: "short · active" }] }), { headers: { "Content-Type": "application/json" } }));
  }));
  let latest: TodoProject[] = [];
  function Probe() {
    latest = useTodoProjects();
    return null;
  }
  const root = createRoot(document.createElement("div"));
  const flush = () => act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve();
  });
  try {
    await act(async () => root.render(<Probe />));
    await flush();
    expect(latest.map((p) => p.slug)).toEqual(["secret-a"]);

    await act(async () => setToken("token-b"));
    await flush();
    expect(latest).toEqual([]);
    expect(tokenForFetch).toBe("Bearer token-b");
  } finally {
    await act(async () => root.unmount());
  }
});

it("drops an in-flight Account A project fetch that resolves after switching to Account B", async () => {
  setToken("token-a");
  let resolveA!: (res: Response) => void;
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init: RequestInit = {}) => {
    const path = new URL(String(input), "http://hub.example.com").pathname;
    if (path !== "/api/v1/kb/projects") return Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } }));
    const auth = new Headers(init.headers).get("Authorization") ?? "";
    if (auth === "Bearer token-a") return new Promise<Response>((resolve) => { resolveA = resolve; });
    return Promise.resolve(new Response(JSON.stringify({ items: [{ id: "project-b", name: "Project B", extra: "short · active" }] }), { headers: { "Content-Type": "application/json" } }));
  }));
  let latest: TodoProject[] = [];
  function Probe() {
    latest = useTodoProjects();
    return null;
  }
  const root = createRoot(document.createElement("div"));
  const flush = () => act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve();
  });
  try {
    const reqA = loadTodoProjects();
    await act(async () => root.render(<Probe />));
    await act(async () => setToken("token-b"));
    await flush();
    expect(latest.map((p) => p.slug)).toEqual(["project-b"]);

    // Account A's slow request settles after Account B is active and loaded.
    resolveA(new Response(JSON.stringify({ items: [{ id: "secret-a", name: "Secret A", extra: "short · active" }] }), { headers: { "Content-Type": "application/json" } }));
    await reqA;
    await flush();
    expect(latest.map((p) => p.slug)).toEqual(["project-b"]);
  } finally {
    await act(async () => root.unmount());
  }
});
