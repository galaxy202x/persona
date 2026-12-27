// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, expectTypeOf, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { ProjectGroups } from "./ProjectGroups";
import {
  projectGroupID, projectGroupWorkspaceID, workspaceProjectID, type ProjectGroupID, type ProjectGroupWorkspaceID,
  type ProjectGroupsRequest, type ProjectGroupsResult, type WorkspaceProjectID,
} from "../../lib/project-groups-wire";
import type { GroupChange, ProjectGroupTarget } from "./project-groups";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLElement;
let root: Root;
let current: boolean;
let calls: { url: string; headers: Headers; body: Record<string, unknown> }[];
let reply: (body: Record<string, unknown>) => Promise<Response>;
const onChanged = vi.fn();
const catalog = (): ProjectGroupsResult => ({
  revision: "r1",
  groups: [
    { id: projectGroupID("personal"), name: "Personal", path: "Personal", can_delete: false, project_count: 0 },
    { id: projectGroupID("notes"), name: "Notes", path: "Personal / Notes", parent_id: projectGroupID("personal"), can_delete: true, project_count: 1 },
  ],
  projects: [
    { id: workspaceProjectID("editor"), name: "Editor", path: "/notes/editor", group_id: projectGroupID("notes") },
    { id: workspaceProjectID("second"), name: "Editor", path: "/projects/editor" },
  ],
});
const target: ProjectGroupTarget = { manager: "chosen", machineId: "computer", workspaceId: projectGroupWorkspaceID("selected") };
const open = async (enabled = true) => {
  await act(async () => root.render(<ProjectGroups target={target} enabled={enabled} projectId={workspaceProjectID("editor")}
    isCurrent={() => current} onChanged={onChanged} onClose={vi.fn()} />));
};
const button = (name: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((el) => el.textContent === name)!;
const click = (name: string) => act(async () => button(name).click());
const select = (index: number) => document.querySelectorAll<HTMLSelectElement>("select")[index]!;
const change = (el: HTMLInputElement | HTMLSelectElement, value: string) => act(async () => {
  Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!.call(el, value);
  el.dispatchEvent(new Event(el instanceof HTMLInputElement ? "input" : "change", { bubbles: true }));
});

beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  current = true;
  calls = [];
  onChanged.mockClear();
  reply = async () => Response.json(catalog());
  vi.stubGlobal("fetch", (url: string, init: RequestInit) => {
    const body = JSON.parse(String(init.body));
    calls.push({ url, headers: new Headers(init.headers), body });
    return reply(body);
  });
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

it("keeps the catalog workspace, project and group ids distinct through the editor", () => {
  type Move = Extract<GroupChange, { op: "move" }>;
  expectTypeOf<ProjectGroupTarget["workspaceId"]>().toEqualTypeOf<ProjectGroupsRequest["workspace_id"]>();
  expectTypeOf<Move["project_id"]>().toEqualTypeOf<WorkspaceProjectID>();
  expectTypeOf<Move["group_id"]>().toEqualTypeOf<ProjectGroupID>();
  expectTypeOf<WorkspaceProjectID>().not.toExtend<ProjectGroupID>();
  expectTypeOf<ProjectGroupWorkspaceID>().not.toExtend<WorkspaceProjectID>();
  expectTypeOf<ProjectGroupWorkspaceID>().not.toExtend<ProjectGroupID>();
});

it("uses the selected manager and revision, moving and ungrouping projects by id even when names match", async () => {
  const data = catalog();
  reply = async (body) => {
    if (body.op === "move") { data.projects[1].group_id = projectGroupID("personal"); data.revision = "r2"; }
    if (body.op === "ungroup") { delete data.projects[1].group_id; data.revision = "r3"; }
    return Response.json(data);
  };
  await open();
  expect(calls[0].url).toBe("/api/v1/machines/computer/worktree/project-groups");
  expect(calls[0].headers.get(MANAGER_HEADER)).toBe("chosen");
  expect(calls[0].body).toEqual({ kind: "orca", workspace_id: "selected", op: "list" });
  expect(select(0).value).toBe("editor");
  expect(select(1).value).toBe("notes");
  expect(button("Save").disabled).toBe(true);
  await change(select(0), "second");
  expect(select(1).value).toBe("");
  await change(select(1), "personal");
  await click("Save");
  expect(calls[1].body).toEqual({ kind: "orca", workspace_id: "selected", op: "move", project_id: "second", group_id: "personal", revision: "r1" });
  await change(select(1), "");
  await click("Save");
  expect(calls[2].body).toEqual({ kind: "orca", workspace_id: "selected", op: "ungroup", project_id: "second", revision: "r2" });
  expect(onChanged).toHaveBeenCalledTimes(2);
});

it("creates nested and top level groups without automatically moving a project", async () => {
  await open();
  await click("Create");
  await change(select(0), "notes");
  await change(document.querySelector("input")!, "  Plans ");
  await click("Save");
  expect(calls[1].body).toEqual({ kind: "orca", workspace_id: "selected", op: "create", name: "Plans", parent_id: "notes", revision: "r1" });
  await change(select(0), "");
  await change(document.querySelector("input")!, "Travel");
  await click("Save");
  expect(calls[2].body).toEqual({ kind: "orca", workspace_id: "selected", op: "create", name: "Travel", revision: "r1" });
});

it("keeps a refused rename as a draft and requires a fresh read before a new write", async () => {
  await open();
  await click("Rename");
  expect(document.querySelector("input")!.value).toBe("Notes");
  await change(document.querySelector("input")!, "Draft name");
  reply = async () => Response.json({ error: "Catalog changed" }, { status: 409 });
  await act(async () => { button("Save").click(); button("Save").click(); });
  expect(calls).toHaveLength(2);
  expect(button("Save")).toBeUndefined();
  expect(document.querySelector('[role="alert"]')).toBeTruthy();
  reply = async () => Response.json({ ...catalog(), revision: "r2" });
  await click("Refresh");
  expect(calls[2].body.op).toBe("list");
  expect(document.querySelector("input")!.value).toBe("Draft name");
  await click("Save");
  expect(calls[3].body).toEqual({ kind: "orca", workspace_id: "selected", op: "rename", name: "Draft name", group_id: "notes", revision: "r2" });
});

it("requires explicit confirmation and disables deletion for protected groups", async () => {
  await open();
  await click("Delete");
  await change(select(0), "personal");
  expect(button("Delete group").disabled).toBe(true);
  expect(document.body.textContent).toContain("protected");
  await change(select(0), "notes");
  await click("Delete group");
  expect(document.body.textContent).toContain("1 project will leave this group");
  expect(document.body.textContent).toContain("Projects and files will be kept");
  await click("Cancel");
  expect(calls).toHaveLength(1);
  await click("Delete group");
  await click("Delete group");
  expect(calls[1].body).toEqual({ kind: "orca", workspace_id: "selected", op: "delete", group_id: "notes", revision: "r1", confirm: true });
});

it("rejects incomplete catalogs and refuses stale-owner callbacks", async () => {
  reply = async () => Response.json({ ...catalog(), revision: "" });
  await open();
  expect(button("Save")).toBeUndefined();
  reply = async () => Response.json(catalog());
  await click("Refresh");
  await change(select(1), "personal");
  current = false;
  await click("Save");
  expect(calls.map((c) => c.body.op)).toEqual(["list", "list"]);
});

it("distinguishes duplicate breadcrumbs all the way through confirmation and never substitutes a vanished target", async () => {
  const data = catalog();
  data.groups.push({ ...data.groups[1], id: projectGroupID("second-notes") });
  reply = async () => Response.json(data);
  await open();
  await click("Delete");
  expect([...select(0).options].map((o) => o.text)).toEqual([
    "Choose a group", "Personal", "(1) Personal / Notes", "(2) Personal / Notes",
  ]);
  await change(select(0), "second-notes");
  await click("Delete group");
  expect(document.body.textContent).toContain("(2) Personal / Notes");
  reply = async () => Response.json({ error: "Catalog changed" }, { status: 409 });
  await click("Delete group");
  expect(calls[1].body.group_id).toBe("second-notes");
  await click("Refresh");
  expect(button("Delete group")).toBeUndefined();
  reply = async () => Response.json({ ...catalog(), revision: "r2" });
  await click("Refresh");
  expect(button("Delete group").disabled).toBe(true);
  expect(document.body.textContent).toContain("no longer available");
  await change(select(0), "notes");
  await click("Delete group");
  expect(calls.map((c) => c.body.op)).toEqual(["list", "delete", "list", "list"]);
  expect(document.body.textContent).toContain("Delete this group?");
});
