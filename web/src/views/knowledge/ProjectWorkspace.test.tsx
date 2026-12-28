// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { hasProjectDesks, projectDesks } from "./ProjectWorkspace";
import { briefLines, materialGroups } from "./project-materials";
import { projectWorkspaceSource } from "../../lib/labs-project-workspace";
import { CONFIGURATION_VERSION } from "../../lib/configuration/contract";

const storageKey = "persona.labs.project_workspace";

describe("Project workspace pilot", () => {
  const desk = { name: "Lake train", direction_id: "test-01", project: "travel", folder: "trips/directions/rail" };
  it("keeps multiple directions scoped to the exact project slug and ignores unrelated entries", () => {
    const second = { ...desk, name: "Walks", direction_id: "test-02", folder: "trips/directions/walk" };
    const index = JSON.stringify([desk, { ...desk, project: "other" }, second]);
    expect(projectDesks(index, "travel")).toEqual([desk, second]);
    expect(projectDesks(index, "renamed")).toEqual([]);
  });
  it("does not treat arbitrary paths or missing identities as workspaces", () => {
    const bad = [null, { ...desk, direction_id: "" }, ...["..", "file://", "/trips/directions/lake", "trips/directions/..", "trips/directions/lake/file"].map((folder) => ({ ...desk, folder }))];
    expect(projectDesks(JSON.stringify(bad), "travel")).toEqual([]);
  });
  it("defaults off with no stored choice and honors an explicit opt-in", async () => {
    localStorage.removeItem(storageKey);
    expect(await projectWorkspaceSource.read()).toMatchObject({
      values: { project_workspace: false },
      groups: [{ fields: [{ id: "project_workspace", default: false }] }],
    });
    localStorage.setItem(storageKey, "1");
    expect(await projectWorkspaceSource.read()).toMatchObject({ values: { project_workspace: true } });
    localStorage.removeItem(storageKey);
  });
  it("flips the choice through the settings source and reset returns to the off default", async () => {
    localStorage.removeItem(storageKey);
    const read = () => projectWorkspaceSource.read() as Promise<{ revision: string; values: Record<string, unknown> }>;

    let doc = await read();
    await projectWorkspaceSource.update({
      schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: doc.revision,
      changes: { project_workspace: true },
    });
    expect(localStorage.getItem(storageKey)).toBe("1");
    doc = await read();
    expect(doc.values.project_workspace).toBe(true);

    await projectWorkspaceSource.update({
      schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: doc.revision,
      changes: { project_workspace: false },
    });
    expect(localStorage.getItem(storageKey)).toBe("0");
    doc = await read();
    expect(doc.values.project_workspace).toBe(false);

    await projectWorkspaceSource.update({
      schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: doc.revision,
      reset: ["project_workspace"],
    });
    expect(localStorage.getItem(storageKey)).toBeNull();
    doc = await read();
    expect(doc.values.project_workspace).toBe(false);
  });
  it("refuses an update whose revision is stale", async () => {
    localStorage.removeItem(storageKey);
    await expect(projectWorkspaceSource.update({
      schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: "stale",
      changes: { project_workspace: true },
    })).rejects.toMatchObject({ code: "configuration_conflict" });
    expect(localStorage.getItem(storageKey)).toBeNull();
  });
  it("reports active workspace desks only after loading completes with a valid root and at least one desk", () => {
    expect(hasProjectDesks({ desks: [desk], mid: "mac", cwd: "/assistant", loading: false })).toBe(true);
    expect(hasProjectDesks({ desks: [desk], mid: "mac", cwd: "/assistant", loading: "" })).toBe(true);
    expect(hasProjectDesks({ desks: [desk], mid: "mac", cwd: "/assistant", loading: true })).toBe(false);
    expect(hasProjectDesks({ desks: [], mid: "mac", cwd: "/assistant", loading: false })).toBe(false);
    expect(hasProjectDesks({ desks: undefined, mid: "mac", cwd: "/assistant", loading: false })).toBe(false);
    expect(hasProjectDesks({ desks: [desk], mid: undefined, cwd: "/assistant", loading: false })).toBe(false);
    expect(hasProjectDesks({ desks: [desk], mid: "mac", cwd: undefined, loading: false })).toBe(false);
  });
});

describe("Project reading and browsing", () => {
  it("separates a short overview from links and keeps decision order", () => {
    expect(briefLines("# Goal\n\n**Planning** a walk\n[Files](./FILES.md)", false)).toEqual(["Planning a walk"]);
    expect(briefLines("## Decisions\nBackground\n- Walk\n- Take the train\n- Pack", true)).toEqual(["Walk", "Take the train"]);
  });
  it("only lists local snapshot links in named groups", () => {
    const groups = materialGroups("## Plans\n- [Plan](./topics/design/files/路线.md) · 2026-12-26\n## Proof\n- [Test](./topics/proof/files/v2.png)\n- [Other](../shared.md)\n- [Bad](./topics/x/files/../key)\n- [Web](https://example.com/)\n- [Bad](./topics/../files/secret)");
    expect(groups.map(({ name, files }) => [name, files.length])).toEqual([["Plans", 1], ["Proof", 1]]);
    expect(groups[0].files[0]).toMatchObject({ date: "2026-12-26", type: "MD", title: "Plan" });
    expect(materialGroups("unknown")).toEqual([]);
  });
});
