// @vitest-environment jsdom
// A conversation's project dialog (#31854): the suggested project is offered first and marked, one tap binds it with a
// PUT, and a bound conversation can be taken out of its project.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  view: { conversation_id: "conv1", project: "", suggestions: [{ project: "release", name: "Release train" }] } as Record<string, unknown>,
  puts: [] as unknown[],
  notesGetStatus: 200,
  notesGet: { notes: "", notes_at: null as string | null },
  notesPuts: [] as unknown[],
  notesConflictOnce: null as { notes: string; notes_at: string | null } | null,
  workspace: true,
  customApi: null as null | ((path: string, init?: { method?: string; json?: Record<string, unknown>; signal?: AbortSignal }) => Promise<unknown>),
}));
vi.mock("../../lib/project-workspace", () => ({ useProjectWorkspace: () => hub.workspace }));
vi.mock("../../lib/api", async (original) => {
  const real = await original<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn(async (path: string, init?: { method?: string; json?: Record<string, unknown>; signal?: AbortSignal }) => {
      if (hub.customApi) return hub.customApi(path, init);
      if (path === "/assistant/conversations/conv1/project") {
        if (init?.method === "PUT") {
          hub.puts.push(init.json);
          const proj = String(init.json!.project ?? "");
          hub.view = { conversation_id: "conv1", project: proj, name: proj ? "Release train" : undefined };
        }
        return hub.view;
      }
      if (path === "/assistant/directions/conv1") {
        if (hub.notesGetStatus !== 200) throw new real.ApiError(hub.notesGetStatus, "not found", { code: "direction_not_found" });
        return hub.notesGet;
      }
      if (path === "/assistant/directions/conv1/notes" && init?.method === "PUT") {
        if (hub.notesConflictOnce) {
          const conflict = hub.notesConflictOnce;
          hub.notesConflictOnce = null;
          throw new real.ApiError(409, "notes changed", { code: "notes_changed", notes: conflict.notes, notes_at: conflict.notes_at });
        }
        hub.notesPuts.push(init.json);
        const kept = String(init.json?.notes ?? "").trim();
        hub.notesGet = { notes: kept, notes_at: "2026-12-25T01:00:00Z" };
        return hub.notesGet;
      }
      throw new real.ApiError(404, "not found", {});
    }),
  };
});

import { ApiError } from "../../lib/api";
import { createPrng } from "../../test/mbt-engine";
import { clearConversationNotesDrafts, ConversationProjectDialog } from "./ConversationProjectDialog";
import { t } from "../../i18n";

const projects = [
  { slug: "garden", name: "Garden", long: false },
  { slug: "release", name: "Release train", long: false },
];

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  clearConversationNotesDrafts();
  hub.view = { conversation_id: "conv1", project: "", suggestions: [{ project: "release", name: "Release train" }] };
  hub.puts = [];
  hub.notesGetStatus = 200;
  hub.notesGet = { notes: "", notes_at: null };
  hub.notesPuts = [];
  hub.notesConflictOnce = null;
  hub.workspace = true;
  hub.customApi = null;
  history.replaceState(null, "", "/");
});

const flush = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
const choices = () => Array.from(document.querySelectorAll<HTMLElement>("[data-conversation-project-item]"));
function setTextarea(el: HTMLTextAreaElement, value: string) {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("ConversationProjectDialog", () => {
  it("offers the suggestion first and binds it with one tap", async () => {
    const closed = vi.fn();
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();
    const buttons = choices();
    expect(buttons.map((b) => b.textContent)).toEqual([expect.stringContaining("Release train"), "Garden"]);
    expect(buttons[0].textContent).toContain(t("assistant-conversation-project.suggested"));
    await act(async () => { buttons[0].click(); });
    await flush();
    expect(hub.puts).toEqual([{ project: "release" }]);
    expect(closed).toHaveBeenCalled();
  });

  it("takes a bound conversation out of its project", async () => {
    hub.view = { conversation_id: "conv1", project: "release", name: "Release train" };
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={() => {}} projects={projects} />));
    await flush();
    expect(choices()[0].getAttribute("aria-pressed")).toBe("true");
    const remove = Array.from(document.querySelectorAll("button")).find((b) => b.textContent === t("assistant-conversation-project.remove"));
    expect(remove).toBeTruthy();
    await act(async () => { remove!.click(); });
    await flush();
    expect(hub.puts).toEqual([{ project: "" }]);
  });

  it("loads and saves standing notes for ordinary conversations and handles 404 fallback + 409 notes_changed conflict", async () => {
    hub.notesGetStatus = 404;
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={() => {}} projects={projects} />));
    await flush();
    const textarea = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!;
    expect(textarea.value).toBe("");
    expect(document.querySelector('[role="alert"]')).toBeNull();

    // Trigger 409 notes_changed on first save, then overwrite using the server's latest notes_at.
    hub.notesConflictOnce = { notes: "Server edited note", notes_at: "2026-12-25T00:30:00Z" };
    await act(async () => setTextarea(textarea, "  Check rollback plan  "));
    const saveBtn = document.querySelector<HTMLButtonElement>("[data-conversation-notes-save]")!;
    expect(saveBtn.disabled).toBe(false);
    await act(async () => { saveBtn.click(); });
    await flush();

    expect(document.querySelector("[data-conversation-notes-conflict]")).not.toBeNull();
    const overwriteBtn = document.querySelector<HTMLButtonElement>("[data-conversation-notes-overwrite]")!;
    await act(async () => { overwriteBtn.click(); });
    await flush();

    expect(hub.notesPuts).toEqual([{ notes: "  Check rollback plan  ", notes_at: "2026-12-25T00:30:00Z" }]);
    expect(textarea.value).toBe("Check rollback plan");
    expect(document.querySelector("[data-conversation-notes-conflict]")).toBeNull();
  });

  it("keeps the dialog open when saving or removing a project with unsaved notes and preserves drafts across reopen", async () => {
    const closed = vi.fn();
    hub.notesGet = { notes: "Initial rule", notes_at: "2026-12-25T00:00:00Z" };
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();

    // Verify design-system Tailwind height tokens (no arbitrary [...px] classes).
    const listEl = document.querySelector<HTMLUListElement>("[data-conversation-project-choices]")!;
    const textarea = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!;
    expect(listEl.className).toContain("max-h-44");
    expect(listEl.className).not.toMatch(/(?:min|max)-h-\[\d+px\]/);
    expect(textarea.className).toContain("min-h-20");
    expect(textarea.className).not.toMatch(/(?:min|max)-h-\[\d+px\]/);

    // Edit standing notes without saving, then bind a project: dialog must stay open and preserve the draft.
    await act(async () => setTextarea(textarea, "Initial rule + unsaved edit"));
    await act(async () => { choices()[0].click(); });
    await flush();
    expect(hub.puts).toEqual([{ project: "release" }]);
    expect(closed).not.toHaveBeenCalled();
    expect(choices()[0].getAttribute("aria-pressed")).toBe("true");
    expect(textarea.value).toBe("Initial rule + unsaved edit");

    // Removing the bound project with unsaved notes also keeps the dialog open and preserves the draft.
    const remove = Array.from(document.querySelectorAll("button")).find((b) => b.textContent === t("assistant-conversation-project.remove"));
    expect(remove).toBeTruthy();
    await act(async () => { remove!.click(); });
    await flush();
    expect(hub.puts).toEqual([{ project: "release" }, { project: "" }]);
    expect(closed).not.toHaveBeenCalled();
    expect(textarea.value).toBe("Initial rule + unsaved edit");

    // Close and reopen: unsaved draft is restored for the same conversation until saved.
    act(() => root.render(<ConversationProjectDialog open={false} conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();
    const reopenedTextarea = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!;
    expect(reopenedTextarea.value).toBe("Initial rule + unsaved edit");

    // Saving notes clears the cached draft so subsequent reopens show the persisted server value.
    const saveBtn = document.querySelector<HTMLButtonElement>("[data-conversation-notes-save]")!;
    await act(async () => { saveBtn.click(); });
    await flush();
    expect(hub.notesPuts).toEqual([{ notes: "Initial rule + unsaved edit", notes_at: "2026-12-25T00:00:00Z" }]);

    hub.notesGet = { notes: "Updated on server", notes_at: "2026-12-25T02:00:00Z" };
    act(() => root.render(<ConversationProjectDialog open={false} conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();
    expect(document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!.value).toBe("Updated on server");
  });

  it("blocks blind notes save when GET /directions/{id} returns 500 with a cached draft and recovers on Retry", async () => {
    const closed = vi.fn();
    // Seed an unsaved draft first by opening, editing, and closing.
    hub.notesGet = { notes: "Authoritative v1", notes_at: "2026-12-25T00:00:00Z" };
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();
    const initialInput = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!;
    await act(async () => setTextarea(initialInput, "Local cached draft"));
    act(() => root.render(<ConversationProjectDialog open={false} conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();

    // Reopen while GET /directions/conv1 returns HTTP 500: cached draft stays visible, but input & Save are disabled.
    hub.notesGetStatus = 500;
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();

    const failedInput = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!;
    const saveBtn = document.querySelector<HTMLButtonElement>("[data-conversation-notes-save]")!;
    const retryBtn = document.querySelector<HTMLButtonElement>("[data-conversation-notes-retry]")!;
    expect(failedInput.value).toBe("Local cached draft");
    expect(failedInput.disabled).toBe(true);
    expect(saveBtn.disabled).toBe(true);
    expect(document.querySelector("[data-conversation-notes-error]")).not.toBeNull();
    expect(retryBtn).not.toBeNull();

    // Retry once server recovers: restores authoritative notes_at while keeping cached draft, and Save sends real notes_at.
    hub.notesGetStatus = 200;
    hub.notesGet = { notes: "Authoritative v1", notes_at: "2026-12-25T03:00:00Z" };
    await act(async () => { retryBtn.click(); });
    await flush();

    expect(document.querySelector("[data-conversation-notes-retry]")).toBeNull();
    expect(failedInput.disabled).toBe(false);
    expect(failedInput.value).toBe("Local cached draft");
    expect(saveBtn.disabled).toBe(false);

    await act(async () => { saveBtn.click(); });
    await flush();
    expect(hub.notesPuts).toEqual([{ notes: "Local cached draft", notes_at: "2026-12-25T03:00:00Z" }]);
  });

  it("opens the bound project's KB detail from its enabled current row", async () => {
    hub.view = { conversation_id: "conv1", project: "release", name: "Release train" };
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={() => {}} projects={projects} />));
    await flush();
    const current = choices()[0] as HTMLButtonElement;
    expect(current.tagName).toBe("BUTTON");
    expect(current.disabled).toBe(false);
    expect(current.getAttribute("aria-pressed")).toBe("true");
    expect(current.getAttribute("title")).toBe(t("assistant-conversation-project.open_project", { name: "Release train" }));

    await act(async () => { current.click(); });
    expect(window.location.pathname).toBe("/kb/projects/release");
    // Navigating out does not PUT the binding again.
    expect(hub.puts).toEqual([]);
  });

  it("keeps the current row disabled when the workspace trial is off", async () => {
    hub.workspace = false;
    hub.view = { conversation_id: "conv1", project: "release", name: "Release train" };
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={() => {}} projects={projects} />));
    await flush();
    const current = choices()[0];
    expect(current.tagName).toBe("BUTTON");
    expect((current as HTMLButtonElement).disabled).toBe(true);
    expect(current.getAttribute("aria-pressed")).toBe("true");
  });

  it("blocks duplicate synchronous submits and fences stale project/notes loads and writes across conversation switches", async () => {
    type Deferred<T = unknown> = {
      path: string;
      method: string;
      json?: Record<string, unknown>;
      resolve: (v: T) => void;
      reject: (e: unknown) => void;
    };
    const pending: Deferred[] = [];
    hub.customApi = (path, init) => new Promise((resolve, reject) => {
      pending.push({ path, method: init?.method ?? "GET", json: init?.json, resolve, reject });
    });

    const closed = vi.fn();
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();

    // Resolve initial conv1 loads.
    pending.find((p) => p.path === "/assistant/conversations/conv1/project" && p.method === "GET")!
      .resolve({ conversation_id: "conv1", project: "", suggestions: [] });
    pending.find((p) => p.path === "/assistant/directions/conv1" && p.method === "GET")!
      .resolve({ notes: "conv1-base", notes_at: "2026-12-25T00:00:00Z" });
    pending.length = 0;
    await flush();

    // 1. Synchronous double-click on project row must issue only ONE PUT.
    const row = choices().find((b) => b.textContent?.includes("Release train")) as HTMLButtonElement;
    act(() => {
      row.click();
      row.click();
    });
    const projectPuts = pending.filter((p) => p.path === "/assistant/conversations/conv1/project" && p.method === "PUT");
    expect(projectPuts).toHaveLength(1);

    // 2. Switch conversation to conv2 while conv1 PUT is still in flight; start conv2 load.
    act(() => root.render(<ConversationProjectDialog open conversationId="conv2" onClose={closed} projects={projects} />));
    await flush();

    // Resolve conv2 loads.
    const conv2ProjectGet = pending.find((p) => p.path === "/assistant/conversations/conv2/project" && p.method === "GET")!;
    const conv2NotesGet = pending.find((p) => p.path === "/assistant/directions/conv2" && p.method === "GET")!;
    conv2ProjectGet.resolve({ conversation_id: "conv2", project: "garden", name: "Garden", suggestions: [] });
    conv2NotesGet.resolve({ notes: "conv2-base", notes_at: "2026-12-25T02:00:00Z" });
    await flush();

    // Late conv1 PUT resolves now: must NOT overwrite conv2's project or call onClose.
    projectPuts[0].resolve({ conversation_id: "conv1", project: "release", name: "Release train" });
    await flush();
    expect(closed).not.toHaveBeenCalled();
    const gardenBtn = choices().find((b) => b.textContent?.includes("Garden"))!;
    expect(gardenBtn.getAttribute("aria-pressed")).toBe("true");
    const releaseBtn = choices().find((b) => b.textContent?.includes("Release train"))!;
    expect(releaseBtn.getAttribute("aria-pressed")).toBe("false");

    // 3. Edit conv2 notes and double-click Save synchronously: only ONE PUT /notes must be issued.
    const ta2 = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!;
    await act(async () => setTextarea(ta2, "conv2-draft-edited"));
    const saveNotesBtn = document.querySelector<HTMLButtonElement>("[data-conversation-notes-save]")!;
    act(() => {
      saveNotesBtn.click();
      saveNotesBtn.click();
    });
    const conv2NotesPuts = pending.filter((p) => p.path === "/assistant/directions/conv2/notes" && p.method === "PUT");
    expect(conv2NotesPuts).toHaveLength(1);

    // 4. Switch to conv3 while conv2 notes PUT is in flight; edit conv3 draft; then settle conv2 notes PUT.
    act(() => root.render(<ConversationProjectDialog open conversationId="conv3" onClose={closed} projects={projects} />));
    await flush();
    const conv3ProjectGet = pending.find((p) => p.path === "/assistant/conversations/conv3/project" && p.method === "GET")!;
    const conv3NotesGet = pending.find((p) => p.path === "/assistant/directions/conv3" && p.method === "GET")!;
    conv3ProjectGet.resolve({ conversation_id: "conv3", project: "", suggestions: [] });
    conv3NotesGet.resolve({ notes: "conv3-base", notes_at: "2026-12-25T03:00:00Z" });
    await flush();

    const ta3 = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!;
    await act(async () => setTextarea(ta3, "conv3-private-draft"));

    // Late conv2 notes PUT resolves: must NOT overwrite conv3 textarea or store conv3's draft under conv2!
    conv2NotesPuts[0].resolve({ notes: "conv2-draft-edited", notes_at: "2026-12-25T02:01:00Z" });
    await flush();
    expect(document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!.value).toBe("conv3-private-draft");

    // Reopen conv2: must NOT see conv3's private draft leaked into conv2's unsaved drafts!
    act(() => root.render(<ConversationProjectDialog open conversationId="conv2" onClose={closed} projects={projects} />));
    await flush();
    const conv2Reload = pending.filter((p) => p.path === "/assistant/directions/conv2" && p.method === "GET").pop()!;
    conv2Reload.resolve({ notes: "conv2-draft-edited", notes_at: "2026-12-25T02:01:00Z" });
    await flush();
    expect(document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]")!.value).toBe("conv2-draft-edited");

    // 5. Late conv3 loadConversationProject (stale GET resolving after abort when switching to conv1) must NOT overwrite conv1.
    const conv1ProjGetBefore = pending.length;
    act(() => root.render(<ConversationProjectDialog open conversationId="conv1" onClose={closed} projects={projects} />));
    await flush();
    const staleConv1Get = pending.slice(conv1ProjGetBefore).find((p) => p.path === "/assistant/conversations/conv1/project" && p.method === "GET")!;
    act(() => root.render(<ConversationProjectDialog open conversationId="conv2" onClose={closed} projects={projects} />));
    await flush();
    const freshConv2Get = pending.filter((p) => p.path === "/assistant/conversations/conv2/project" && p.method === "GET").pop()!;
    freshConv2Get.resolve({ conversation_id: "conv2", project: "garden", name: "Garden", suggestions: [] });
    await flush();
    // Now resolve the already-aborted conv1 GET with "release": must NOT overwrite conv2's "garden"!
    staleConv1Get.resolve({ conversation_id: "conv1", project: "release", name: "Release train", suggestions: [] });
    await flush();
    expect(choices().find((b) => b.textContent?.includes("Garden"))!.getAttribute("aria-pressed")).toBe("true");
    expect(choices().find((b) => b.textContent?.includes("Release train"))!.getAttribute("aria-pressed")).toBe("false");
  });

  it("maintains conversation isolation, single-flight writes, and clean late settlements across seeded interleavings", async () => {
    const convs = ["conv1", "conv2", "conv3"] as const;
    const expectedProj: Record<string, string> = { conv1: "release", conv2: "garden", conv3: "" };
    const hits = {
      duplicateProjectSaveBlocked: 0,
      duplicateNotesSaveBlocked: 0,
      crossConvProjectLoadDropped: 0,
      crossConvProjectWriteDropped: 0,
      crossConvNotesWriteDropped: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 9137);
      clearConversationNotesDrafts();

      interface PendingReq {
        kind: "proj-get" | "proj-put" | "notes-get" | "notes-put";
        convId: string;
        epoch: number;
        json?: Record<string, unknown>;
        resolve: (v: unknown) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingReq[] = [];
      let mounted = true;
      let open = true;
      let activeConv: string = convs[0];
      let prevConv = "";
      let epoch = 1;
      let closeCallsInEpoch = 0;
      const onClose = () => { closeCallsInEpoch += 1; };

      hub.customApi = (path, init) => new Promise((resolve, reject) => {
        const method = init?.method ?? "GET";
        let kind: PendingReq["kind"];
        let convId = "";
        const mProj = /^\/assistant\/conversations\/([^/]+)\/project$/.exec(path);
        const mNotes = /^\/assistant\/directions\/([^/]+)\/notes$/.exec(path);
        const mDir = /^\/assistant\/directions\/([^/]+)$/.exec(path);
        if (mProj) {
          convId = decodeURIComponent(mProj[1]);
          kind = method === "PUT" ? "proj-put" : "proj-get";
        } else if (mNotes) {
          convId = decodeURIComponent(mNotes[1]);
          kind = "notes-put";
        } else if (mDir) {
          convId = decodeURIComponent(mDir[1]);
          kind = "notes-get";
        } else {
          reject(new ApiError(404, "not found", {}));
          return;
        }
        pending.push({ kind, convId, epoch, json: init?.json, resolve, reject });
      });

      const renderDialog = () => {
        act(() => root.render(
          <ConversationProjectDialog open={open} conversationId={activeConv} onClose={onClose} projects={projects} />,
        ));
      };
      renderDialog();
      await flush();

      for (let step = 0; step < 34; step++) {
        const action = rng.int(100);
        if (!mounted) {
          // Settle a pending request while unmounted, then remount.
          if (pending.length > 0 && rng.bool(0.7)) {
            const idx = rng.int(pending.length);
            const [req] = pending.splice(idx, 1);
            if (req.kind === "proj-get" || req.kind === "proj-put") {
              req.resolve({ conversation_id: req.convId, project: expectedProj[req.convId], suggestions: [] });
            } else {
              req.resolve({ notes: `saved-${req.convId}`, notes_at: "2026-12-25T05:00:00Z" });
            }
            await flush();
            hits.unmountSettledSafely += 1;
          } else {
            host = document.createElement("div");
            document.body.appendChild(host);
            root = createRoot(host);
            mounted = true;
            open = true;
            epoch += 1;
            closeCallsInEpoch = 0;
            renderDialog();
            await flush();
          }
          continue;
        }

        if (action < 16) {
          // Switch conversation (often returning to previous -> ABA).
          const nextConv = prevConv && rng.bool(0.45) ? prevConv : rng.pick(convs);
          if (nextConv !== activeConv) {
            if (nextConv === prevConv) hits.abaSwitch += 1;
            prevConv = activeConv;
            activeConv = nextConv;
            open = true;
            epoch += 1;
            closeCallsInEpoch = 0;
            renderDialog();
            await flush();
          }
        } else if (action < 24) {
          // Toggle open false -> true.
          open = !open;
          epoch += 1;
          closeCallsInEpoch = 0;
          renderDialog();
          await flush();
        } else if (action < 29) {
          // Unmount while requests may be in flight.
          act(() => root.unmount());
          host.remove();
          mounted = false;
          epoch += 1;
          closeCallsInEpoch = 0;
        } else if (action < 46 && open) {
          // Try double-clicking a project choice if loaded and not busy.
          const btns = choices().filter((b) => !(b as HTMLButtonElement).disabled && b.getAttribute("aria-pressed") !== "true") as HTMLButtonElement[];
          if (btns.length > 0) {
            const before = pending.filter((p) => p.kind === "proj-put").length;
            const target = rng.pick(btns);
            act(() => {
              target.click();
              target.click();
            });
            const after = pending.filter((p) => p.kind === "proj-put").length;
            expect(after - before).toBeLessThanOrEqual(1);
            if (after - before === 1) hits.duplicateProjectSaveBlocked += 1;
            await flush();
          }
        } else if (action < 68 && open) {
          // Edit notes & try double-clicking Save Notes synchronously.
          const ta = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]");
          const saveBtn = document.querySelector<HTMLButtonElement>("[data-conversation-notes-save]");
          if (ta && !ta.disabled) {
            const draftVal = `draft-${activeConv}-s${step}`;
            await act(async () => setTextarea(ta, draftVal));
            if (saveBtn && !saveBtn.disabled) {
              const before = pending.filter((p) => p.kind === "notes-put").length;
              act(() => {
                saveBtn.click();
                saveBtn.click();
              });
              const after = pending.filter((p) => p.kind === "notes-put").length;
              expect(after - before).toBeLessThanOrEqual(1);
              if (after - before === 1) hits.duplicateNotesSaveBlocked += 1;
              await flush();
            }
          }
        } else if (pending.length > 0) {
          // Settle an arbitrary pending request (bias toward stale writes and active loads so both write starts and cross-scope settlements are heavily exercised).
          const staleWrites = pending.map((p, i) => ({ p, i })).filter(({ p }) => p.convId !== activeConv && (p.kind === "proj-put" || p.kind === "notes-put"));
          const activeGets = pending.map((p, i) => ({ p, i })).filter(({ p }) => p.convId === activeConv && (p.kind === "proj-get" || p.kind === "notes-get"));
          let idx: number;
          if (staleWrites.length > 0 && rng.bool(0.5)) {
            idx = rng.pick(staleWrites).i;
          } else if (activeGets.length > 0 && rng.bool(0.65)) {
            idx = rng.pick(activeGets).i;
          } else {
            idx = rng.int(pending.length);
          }
          const [req] = pending.splice(idx, 1);
          const isStale = !open || req.convId !== activeConv || req.epoch !== epoch;
          const fail = rng.bool(0.3);
          const closesBefore = closeCallsInEpoch;
          if (fail) {
            if (req.kind === "notes-put" && rng.bool(0.5)) {
              req.reject(new ApiError(409, "conflict", { code: "notes_changed", notes: `conflict-${req.convId}`, notes_at: "2026-12-25T09:00:00Z" }));
            } else {
              req.reject(new ApiError(500, `boom-${req.convId}`, {}));
            }
          } else if (req.kind === "proj-get") {
            req.resolve({ conversation_id: req.convId, project: expectedProj[req.convId], suggestions: [] });
          } else if (req.kind === "proj-put") {
            const proj = String(req.json?.project ?? "");
            req.resolve({ conversation_id: req.convId, project: proj, suggestions: [] });
          } else if (req.kind === "notes-get") {
            req.resolve({ notes: `base-${req.convId}`, notes_at: "2026-12-25T01:00:00Z" });
          } else {
            req.resolve({ notes: `saved-${req.convId}`, notes_at: "2026-12-25T02:00:00Z" });
          }
          await flush();

          if (isStale) {
            // A stale settlement must never trigger onClose or leak another conversation's error/conflict into the active dialog.
            expect(closeCallsInEpoch).toBe(closesBefore);
            if (req.convId !== activeConv && open) {
              const errEl = document.querySelector("[data-conversation-notes-error]");
              if (errEl) expect(errEl.textContent).not.toContain(`boom-${req.convId}`);
              const ta = document.querySelector<HTMLTextAreaElement>("[data-conversation-notes-input]");
              if (ta && !ta.value.startsWith(`draft-${activeConv}`) && ta.value !== "") {
                expect(ta.value).not.toContain(req.convId);
              }
            }
            if (req.kind === "proj-get" && req.convId !== activeConv) hits.crossConvProjectLoadDropped += 1;
            if (req.kind === "proj-put" && req.convId !== activeConv) hits.crossConvProjectWriteDropped += 1;
            if (req.kind === "notes-put" && req.convId !== activeConv) hits.crossConvNotesWriteDropped += 1;
          }
        }
      }

      if (!mounted) {
        host = document.createElement("div");
        document.body.appendChild(host);
        root = createRoot(host);
      } else {
        act(() => root.unmount());
        host.remove();
        host = document.createElement("div");
        document.body.appendChild(host);
        root = createRoot(host);
      }
    }

    // Anti-vacuity assertions: ensure every concurrency hazard class was genuinely exercised.
    expect(hits.duplicateProjectSaveBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateNotesSaveBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.crossConvProjectLoadDropped).toBeGreaterThanOrEqual(3);
    expect(hits.crossConvProjectWriteDropped).toBeGreaterThanOrEqual(2);
    expect(hits.crossConvNotesWriteDropped).toBeGreaterThanOrEqual(2);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});
