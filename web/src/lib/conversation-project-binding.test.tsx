// @vitest-environment jsdom
// The direction-header project binding (#42786) reads once per direction only while the Labs trial is on, never leaks
// the previous conversation's name when switching, and follows rebind/remove without crossing owners or managers.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  views: new Map<string, { project: string; name?: string }>(),
  gets: [] as string[],
}));
vi.mock("./api", async (original) => {
  const real = await original<typeof import("./api")>();
  return {
    ...real,
    api: vi.fn(async (path: string, init?: { method?: string; json?: Record<string, unknown> }) => {
      const m = path.match(/^\/assistant\/conversations\/([^/]+)\/project$/);
      const id = m ? decodeURIComponent(m[1]) : "";
      if (init?.method === "PUT") {
        const project = String(init.json?.project ?? "");
        const name = project ? (hub.views.get(id)?.name ?? project) : undefined;
        const view = { conversation_id: id, project, name };
        hub.views.set(id, { project, name });
        return view;
      }
      hub.gets.push(id);
      const cur = hub.views.get(id) ?? { project: "" };
      return { conversation_id: id, project: cur.project, name: cur.name };
    }),
  };
});

import { useConversationProjectBinding } from "./conversation-project";
import { saveConversationProject } from "./conversation-project-choices";

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  hub.views.clear();
  hub.gets.length = 0;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  history.replaceState(null, "", "/");
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
const text = () => host.textContent ?? "";

function Harness({ id, enabled }: { id?: string; enabled: boolean }) {
  const view = useConversationProjectBinding(id, enabled);
  const label = view?.project ? `${view.project}:${view.name ?? ""}` : "";
  return <span data-binding>{label}</span>;
}

describe("useConversationProjectBinding", () => {
  it("reads once per direction while enabled and nothing when disabled or without an id", async () => {
    hub.views.set("dir1", { project: "release", name: "Release train" });
    act(() => root.render(<Harness id="dir1" enabled={false} />));
    await flush();
    expect(hub.gets).toEqual([]);
    expect(text()).toBe("");

    act(() => root.render(<Harness id="dir1" enabled />));
    expect(text()).toBe(""); // no stale identity before the scoped read lands
    await flush();
    expect(text()).toBe("release:Release train");
    expect(hub.gets).toEqual(["dir1"]);

    act(() => root.render(<Harness id="dir1" enabled />));
    await flush();
    expect(hub.gets).toEqual(["dir1"]);

    act(() => root.render(<Harness id={undefined} enabled />));
    await flush();
    expect(hub.gets).toEqual(["dir1"]);
  });

  it("renders nothing for an unlinked direction", async () => {
    hub.views.set("dir2", { project: "" });
    act(() => root.render(<Harness id="dir2" enabled />));
    await flush();
    expect(text()).toBe("");
  });

  it("switches identity without a stale flash and follows rebind and remove", async () => {
    hub.views.set("dir1", { project: "release", name: "Release train" });
    hub.views.set("dir2", { project: "garden", name: "Garden" });
    act(() => root.render(<Harness id="dir1" enabled />));
    await flush();
    expect(text()).toBe("release:Release train");

    act(() => root.render(<Harness id="dir2" enabled />));
    expect(text()).toBe("");
    await flush();
    expect(text()).toBe("garden:Garden");

    await act(async () => { await saveConversationProject("dir2", ""); });
    await flush();
    expect(text()).toBe("");

    await act(async () => { await saveConversationProject("dir1", "garden"); });
    await flush();
    // The still-mounted dir2 reader must not jump to dir1's update.
    expect(text()).toBe("");
  });
});
