// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import type { TreeEntry } from "../../lib/kb-tree";
import { setRosterDefault } from "../../lib/manager-choice";
import { Toasts } from "../../ui/atoms";
import { KnowledgeMap } from "./KnowledgeMap";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
type Request = { url: string; init: RequestInit; resolve: (value: Response) => void; done?: boolean };
let requests: Request[];
let host: HTMLDivElement;
let root: Root;
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
const answer = async (match: (r: Request) => boolean, value: unknown, status = 200) => {
  const r = requests.find((x) => !x.done && match(x));
  if (!r) throw new Error(`no request: ${requests.filter((x) => !x.done).map((x) => `${x.init?.method ?? "GET"} ${x.url}`).join(", ")}`);
  r.done = true;
  await act(async () => r.resolve(json(value, status)));
};
const get = (path: string) => (r: Request) => (r.init?.method ?? "GET") === "GET" && r.url.endsWith(path);
const put = (path: string) => (r: Request) => r.init?.method === "PUT" && r.url.endsWith(path);
const body = (r: Request) => JSON.parse(String(r.init.body));
const flushRequests = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};

const p = (id: string, name: string, extra: Partial<TreeEntry> = {}): TreeEntry => ({ kind: "projects", id, name, relevance: 0, extra: "short · active", ...extra });
const items = [
  p("garden-app", "Garden app", { tags: ["home"] }),
  p("seeds", "Seeds", { parent: "garden-app", milestones: [{ id: "m1", title: "Beta out", target: "2026-12-15", state: "open" }] }),
  p("docs-site", "Docs site"),
];

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setToken("synthetic-owner-a");
  setRosterDefault("assistant");
  requests = [];
  vi.stubGlobal("fetch", vi.fn((url: string, init: RequestInit) => new Promise<Response>((resolve) => requests.push({ url, init: init ?? {}, resolve }))));
  Element.prototype.scrollTo = vi.fn() as unknown as Element["scrollTo"];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

async function openTree() {
  act(() => root.render(<><KnowledgeMap onToggleSidebar={() => {}} /><Toasts /></>));
  const tab = [...host.querySelectorAll('[role="radio"]')].find((b) => b.textContent === "Project tree")!;
  await act(async () => (tab as HTMLElement).click());
  await answer(get("/kb/projects"), { items, tags: ["home"] });
}
const node = (id: string) => host.querySelector(`[data-node="${id}"]`) as SVGGElement;

describe("the project tree view", () => {
  it("draws sub-projects under their parent with milestone flags, and by tag", async () => {
    await openTree();
    expect(node("garden-app")).toBeTruthy();
    expect(node("seeds")).toBeTruthy();
    expect(host.querySelector('[data-node="seeds"] [data-flag="open"]')?.textContent).toBe("12-15");
    const byTag = [...host.querySelectorAll('[role="radio"]')].find((b) => b.textContent === "By tag")!;
    await act(async () => (byTag as HTMLElement).click());
    expect(host.textContent).toContain("#home");
    expect(host.textContent).toContain("No tag");
  });

  it("moves a project with Move to…, offers Undo, and refuses itself and what is below it", async () => {
    await openTree();
    await act(async () => node("garden-app").dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, clientX: 10, clientY: 10 })));
    const move = [...document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent?.includes("Move to…")) as HTMLElement;
    await act(async () => move.click());
    const rows = [...document.querySelectorAll('[role="menuitem"]')] as HTMLElement[];
    const seeds = rows.find((r) => r.textContent?.includes("Seeds"))!;
    expect((seeds as HTMLButtonElement).disabled).toBe(true);
    expect(seeds.textContent).toContain("It’s under this project");
    const docs = rows.find((r) => r.textContent?.includes("Docs site"))!;
    await act(async () => docs.click());
    const sent = requests.find(put("/kb/projects/garden-app"))!;
    expect(body(sent)).toEqual({ parent: "docs-site" });
    await answer(put("/kb/projects/garden-app"), { id: "garden-app", undo: { parent: "" } });
    expect(document.body.textContent).toContain("Moved “Garden app” under “Docs site”");
    const undo = [...document.querySelectorAll("button")].find((b) => b.textContent === "Undo")!;
    await act(async () => undo.click());
    const back = requests.filter(put("/kb/projects/garden-app")).at(-1)!;
    expect(body(back)).toEqual({ parent: "" });
  });

  it("puts a project back where it was when the hub refuses the move", async () => {
    await openTree();
    await act(async () => node("docs-site").dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, clientX: 10, clientY: 10 })));
    await act(async () => ([...document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent?.includes("Move to…")) as HTMLElement).click());
    await act(async () => ([...document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent?.includes("Seeds")) as HTMLElement).click());
    await answer(put("/kb/projects/docs-site"), { error: "That parent project doesn’t exist.", code: "parent_not_found" }, 400);
    expect(document.body.textContent).toContain("Couldn’t move it");
  });

  it("opens a project's home with its parent, sub-projects and milestones, without a placeholder tab", async () => {
    await openTree();
    await act(async () => node("garden-app").dispatchEvent(new MouseEvent("click", { bubbles: true })));
    await answer(get("/kb/projects/garden-app"), { detail: { kind: "projects", id: "garden-app", path: "", log: [] }, tree: { ancestors: [], children: [], milestones: [], depth: 1 } });
    const home = host.querySelector('aside [data-project-home="garden-app"]')!;
    expect(home.querySelector('[role="tablist"]')).toBeNull();
    expect(home.textContent).not.toContain("Report");
    expect(home.textContent).toContain("Top level (no parent)");
    expect(home.textContent).toContain("Seeds");
    expect(home.textContent).toContain("No notes on this project from yesterday.");
    const add = [...home.querySelectorAll("button")].find((b) => b.textContent === "Add")!;
    await act(async () => add.click());
    const form = home.querySelector("[data-milestone-form]") as HTMLFormElement;
    const title = form.querySelector("#ms-title") as HTMLInputElement;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(title, "Launch");
      title.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => form.requestSubmit());
    expect(body(requests.find(put("/kb/projects/garden-app"))!)).toEqual({ milestone: { title: "Launch", target: "", state: "open" } });
  });

  it("locks milestone save and remove while in flight and sends one PUT per rapid double click", async () => {
    await openTree();
    await act(async () => node("garden-app").dispatchEvent(new MouseEvent("click", { bubbles: true })));
    await answer(get("/kb/projects/garden-app"), { detail: { kind: "projects", id: "garden-app", path: "", log: [] }, tree: { ancestors: [], children: [], milestones: [], depth: 1 } });
    const home = host.querySelector('aside [data-project-home="garden-app"]')!;
    const add = [...home.querySelectorAll("button")].find((b) => b.textContent === "Add")!;
    await act(async () => add.click());
    const form = home.querySelector("[data-milestone-form]") as HTMLFormElement;
    const title = form.querySelector("#ms-title") as HTMLInputElement;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(title, "Launch");
      title.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const save = [...form.querySelectorAll("button")].find((b) => b.textContent === "Save") as HTMLButtonElement;
    await act(async () => {
      form.requestSubmit();
      form.requestSubmit();
      save.click();
    });
    expect(requests.filter(put("/kb/projects/garden-app"))).toHaveLength(1);
    expect(save.disabled).toBe(true);
    expect(save.getAttribute("aria-busy")).toBe("true");

    // Removing an existing milestone is guarded the same way.
    await act(async () => node("seeds").dispatchEvent(new MouseEvent("click", { bubbles: true })));
    await answer(get("/kb/projects/seeds"), { detail: { kind: "projects", id: "seeds", path: "", log: [] }, tree: { ancestors: [], children: [], milestones: [{ id: "m1", title: "Beta out", target: "2026-12-15", state: "open" }], depth: 2 } });
    const seedsHome = host.querySelector('aside [data-project-home="seeds"]')!;
    const row = [...seedsHome.querySelectorAll("button")].find((b) => b.textContent?.includes("Beta out"))!;
    await act(async () => row.click());
    const removeForm = seedsHome.querySelector("[data-milestone-form]") as HTMLFormElement;
    const remove = [...removeForm.querySelectorAll("button")].find((b) => b.textContent === "Remove") as HTMLButtonElement;
    await act(async () => {
      remove.click();
      remove.click();
    });
    expect(requests.filter(put("/kb/projects/seeds"))).toHaveLength(1);
    expect(remove.disabled).toBe(true);
  });

  it("keeps the milestone lock after closing and reopening the narrow-screen sheet", async () => {
    await openTree();
    await act(async () => node("garden-app").dispatchEvent(new MouseEvent("click", { bubbles: true })));
    await answer(get("/kb/projects/garden-app"), { detail: { kind: "projects", id: "garden-app", path: "", log: [] }, tree: { ancestors: [], children: [], milestones: [], depth: 1 } });
    const sheet = host.querySelector("[data-tree-sheet]")!;
    expect(sheet).toBeTruthy();
    const add = [...sheet.querySelectorAll("button")].find((b) => b.textContent === "Add")!;
    await act(async () => add.click());
    const form = sheet.querySelector("[data-milestone-form]") as HTMLFormElement;
    const title = form.querySelector("#ms-title") as HTMLInputElement;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(title, "Launch");
      title.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      form.requestSubmit();
      form.requestSubmit();
    });
    expect(requests.filter(put("/kb/projects/garden-app"))).toHaveLength(1);
    expect([...form.querySelectorAll("button")].find((b) => b.textContent === "Save")?.getAttribute("aria-busy")).toBe("true");

    // Close the sheet (unmounts its panel) and reopen it while the save is still in flight.
    const close = sheet.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!;
    await act(async () => close.click());
    expect(host.querySelector("[data-tree-sheet]")).toBeNull();
    await act(async () => node("garden-app").dispatchEvent(new MouseEvent("click", { bubbles: true })));
    await answer(get("/kb/projects/garden-app"), { detail: { kind: "projects", id: "garden-app", path: "", log: [] }, tree: { ancestors: [], children: [], milestones: [], depth: 1 } });
    const reopened = host.querySelector("[data-tree-sheet]")!;
    const addAgain = [...reopened.querySelectorAll("button")].find((b) => b.textContent === "Add")!;
    await act(async () => addAgain.click());
    const reopenedForm = reopened.querySelector("[data-milestone-form]") as HTMLFormElement;
    const saveAgain = [...reopenedForm.querySelectorAll("button")].find((b) => b.textContent === "Save") as HTMLButtonElement;
    expect(saveAgain.disabled).toBe(true);
    expect(saveAgain.getAttribute("aria-busy")).toBe("true");
  });

  it("does not let an old project's milestone success close another project's draft editor", async () => {
    await openTree();
    await act(async () => node("garden-app").dispatchEvent(new MouseEvent("click", { bubbles: true })));
    await answer(get("/kb/projects/garden-app"), { detail: { kind: "projects", id: "garden-app", path: "", log: [] }, tree: { ancestors: [], children: [], milestones: [], depth: 1 } });
    const garden = host.querySelector('aside [data-project-home="garden-app"]')!;
    await act(async () => [...garden.querySelectorAll("button")].find((b) => b.textContent === "Add")!.click());
    const oldForm = garden.querySelector("[data-milestone-form]") as HTMLFormElement;
    const oldTitle = oldForm.querySelector("#ms-title") as HTMLInputElement;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(oldTitle, "Old");
      oldTitle.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => oldForm.requestSubmit());
    expect(requests.filter(put("/kb/projects/garden-app"))).toHaveLength(1);

    // Switch to another project and start a draft while the old save is still pending.
    await act(async () => node("seeds").dispatchEvent(new MouseEvent("click", { bubbles: true })));
    await answer(get("/kb/projects/seeds"), { detail: { kind: "projects", id: "seeds", path: "", log: [] }, tree: { ancestors: [], children: [], milestones: [], depth: 2 } });
    const seeds = host.querySelector('aside [data-project-home="seeds"]')!;
    await act(async () => [...seeds.querySelectorAll("button")].find((b) => b.textContent === "Add")!.click());
    const draftForm = seeds.querySelector("[data-milestone-form]") as HTMLFormElement;
    const draftTitle = draftForm.querySelector("#ms-title") as HTMLInputElement;
    await act(async () => {
      const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      set.call(draftTitle, "New draft");
      draftTitle.dispatchEvent(new Event("input", { bubbles: true }));
    });

    await answer(put("/kb/projects/garden-app"), { id: "garden-app", undo: { milestones: [] } });
    await flushRequests();
    const stillThere = host.querySelector('aside [data-project-home="seeds"] [data-milestone-form]') as HTMLFormElement | null;
    expect(stillThere).not.toBeNull();
    expect((stillThere!.querySelector("#ms-title") as HTMLInputElement).value).toBe("New draft");
  });

  it("strips a trailing HTTP status tail from a failed project move toast", async () => {
    await openTree();
    await act(async () => node("docs-site").dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, clientX: 10, clientY: 10 })));
    await act(async () => ([...document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent?.includes("Move to…")) as HTMLElement).click());
    await act(async () => ([...document.querySelectorAll('[role="menuitem"]')].find((b) => b.textContent?.includes("Seeds")) as HTMLElement).click());
    await answer(put("/kb/projects/docs-site"), { user_message: "That parent could not be saved." }, 500);
    expect(document.body.textContent).toContain("That parent could not be saved.");
    expect(document.body.textContent).not.toContain("HTTP 500");
  });

  it("drags a project onto another: invalid targets dim with the reason, the drop moves it", async () => {
    await openTree();
    const zoom = Number(/(\d+)%/.exec(host.textContent ?? "")![1]) / 100;
    const spot = (id: string) => {
      const m = /translate\(([-\d.]+)px,\s*([-\d.]+)px\)/.exec(node(id).style.transform)!;
      return { clientX: (Number(m[1]) + 6) * zoom, clientY: (Number(m[2]) + 6) * zoom };
    };
    const from = spot("garden-app"), to = spot("docs-site"), below = spot("seeds");
    const fire = (target: EventTarget, type: string, at: { clientX: number; clientY: number }) => act(async () => {
      target.dispatchEvent(Object.assign(new MouseEvent(type, { bubbles: true, button: 0, ...at }), { pointerId: 1, pointerType: "mouse" }));
    });
    await fire(node("garden-app"), "pointerdown", from);
    await fire(window, "pointermove", below);
    expect(node("seeds").getAttribute("data-drop")).toBe("no");
    expect(host.textContent).toContain("It’s under this project");
    expect(host.querySelector("[data-drag-ghost]")).toBeTruthy();
    await fire(window, "pointermove", to);
    expect(node("docs-site").getAttribute("data-drop")).toBe("ok");
    await fire(window, "pointerup", to);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    expect(body(requests.find(put("/kb/projects/garden-app"))!)).toEqual({ parent: "docs-site" });
  });

  it("drags onto the project under the pointer, the ghost beside it, after closing a branch moved the map", async () => {
    await openTree();
    const svg = host.querySelector<SVGSVGElement>("svg[data-map]")!;
    const toggle = [...svg.querySelectorAll<SVGGElement>("g[role=button]")].find((g) => g.getAttribute("aria-label") === "Collapse Garden app")!;
    await act(async () => toggle.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    const [vx, vy] = svg.getAttribute("viewBox")!.split(" ").map(Number);
    expect([vx, vy]).not.toEqual([0, 0]); // the map moved to keep Garden app in place
    const zoom = Number(/(\d+)%/.exec(host.textContent ?? "")![1]) / 100;
    // a point 6 px inside a node, in the drawing's units, and where that is on screen (the drawing starts at the viewBox)
    const inside = (id: string) => /translate\(([-\d.]+)px,\s*([-\d.]+)px\)/.exec(node(id).style.transform)!.slice(1).map((v) => Number(v) + 6);
    const screen = ([x, y]: number[]) => ({ clientX: (x - vx) * zoom, clientY: (y - vy) * zoom });
    const fire = (target: EventTarget, type: string, at: { clientX: number; clientY: number }) => act(async () => {
      target.dispatchEvent(Object.assign(new MouseEvent(type, { bubbles: true, button: 0, ...at }), { pointerId: 1, pointerType: "mouse" }));
    });
    await fire(node("garden-app"), "pointerdown", screen(inside("garden-app")));
    await fire(window, "pointermove", screen(inside("docs-site")));
    expect(node("docs-site").getAttribute("data-drop")).toBe("ok");
    const [gx, gy] = /translate\(([-\d.]+),([-\d.]+)\)/.exec(host.querySelector("[data-drag-ghost]")!.getAttribute("transform")!)!.slice(1).map(Number);
    const [px, py] = inside("docs-site");
    expect([gx - px, gy - py]).toEqual([12, -14]);
    // letting go drops it on the project under the pointer
    await fire(window, "pointerup", screen(inside("docs-site")));
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const move = requests.find(put("/kb/projects/garden-app"));
    expect(move, "the drop moved Garden app").toBeDefined();
    expect(body(move!)).toEqual({ parent: "docs-site" });
  });
});
