// @vitest-environment jsdom
// Exercise the actual apiOp, auth/manager routing, store/ETag and JSON contracts at the fetch boundary.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setPairedToken, setToken } from "./api";
import { readAssistantSnapshot, writeAssistantSnapshot } from "./assistant-snapshot";
import { groupHoldText } from "./conversation-group-hold";
import { conversationGroups, groupPreview } from "./conversation-groups";
import { captureGroupWrite } from "./conversation-groups-scope";
import { moveChatFromMenu, moveToGroup, renameGroup, resolveMenuGroupAction, saveGroups, ungroup } from "./conversation-groups-save";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "./manager-choice";
import { OP_HEADER } from "./ops";
import { getState, patchAssistant, refreshAssistant, reset, upsertSession } from "./store";
import type { AssistantInfo, ConversationGroup, Session } from "./types";
import type { ToastAction } from "../ui/atoms";

const toast = vi.hoisted(() => vi.fn<(_message: string, _tone: string, _action?: ToastAction) => void>());
vi.mock("../ui/atoms", () => ({ toast }));
const fetcher = vi.fn<typeof fetch>();
const a: ConversationGroup = { tag: "a", color: "blue" }, b: ConversationGroup = { tag: "b", color: "green" };
const chat = (id: string, tags?: string[]): Session => ({ session_id: id, machine_id: "hub", title: id, cwd: "", state: "idle", status: "idle", updated_at: "", tags });
const assistant = (): AssistantInfo => ({ manager: "assistant", main: "main", machine_id: "hub", conversations: [chat("c1", ["a"])], conversation_groups_conditional: true, conversation_groups: [a, b] });
let remote: AssistantInfo;
const fresh = () => Response.json(remote, { headers: { ETag: '"v1"' } });
const conflict = () => Response.json({ code: "groups_changed" }, { status: 409 });
const ack = () => Response.json({ ok: true, changed: true });
const capture = () => { const p = getState().assistant; return captureGroupWrite(p, conversationGroups(p)); };
const writes = () => fetcher.mock.calls.filter(([, init]) => init?.method === "PUT" || init?.method === "POST");
const body = (index = 0) => JSON.parse(String(writes()[index][1]?.body));
const header = (index: number, name: string) => new Headers(writes()[index][1]?.headers).get(name);
const lastUndo = () => toast.mock.calls.find(([, , action]) => action)?.[2];
const hold = () => {
  let reply!: (r: Response) => void;
  fetcher.mockReturnValueOnce(new Promise<Response>(r => { reply = r; }));
  return reply;
};

beforeEach(async () => {
  localStorage.clear();
  setToken("fixture"); // Offline snapshots are not persisted for a signed-out browser.
  remote = assistant();
  fetcher.mockReset().mockImplementation(async () => fresh());
  vi.stubGlobal("fetch", fetcher);
  resetManagerChoice();
  reset();
  toast.mockReset();
  await refreshAssistant();
  fetcher.mockClear();
});
afterEach(() => { resetManagerChoice(); reset(); vi.useRealTimers(); vi.unstubAllGlobals(); });

describe("atomic conversation group writes", () => {
  it("sends exactly the captured array, even [] with nonempty filter entries, to the picked manager on every retry", async () => {
    remote = { ...remote, manager: "second", conversation_groups: [], conversation_tag_filters: ["legacy"] };
    chooseManager("second");
    await vi.waitFor(() => expect(capture()?.scope.manager).toBe("second"));
    fetcher.mockClear();
    const action = capture()!;
    fetcher.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockImplementationOnce(async () => {
      remote = { ...remote, conversation_groups: [b], conversations: [chat("c1", ["a", "b"])] };
      return ack();
    });
    await expect(moveToGroup(action, action.profile.conversations[0], "b", "green")).resolves.toMatchObject({ manager: "second" });
    expect(writes().map(([url]) => url)).toEqual(Array(2).fill("/api/v1/assistant/conversations/c1/group"));
    for (const n of [0, 1]) {
      expect(header(n, OP_HEADER)).toBe(action.opId);
      expect(header(n, MANAGER_HEADER)).toBe("second");
      expect(body(n)).toEqual({ group: "b", color: "green", expected_conversation_groups: [] });
    }
    const [url, read] = fetcher.mock.lastCall!;
    expect(url).toBe("/api/v1/assistant");
    expect(new Headers(read?.headers).get(MANAGER_HEADER)).toBe("second");
    expect(new Headers(read?.headers).has("If-None-Match")).toBe(false);
  });

  it("confirms removal of the final tag when the read omits tags and derives the CAS from filters", async () => {
    remote = { ...remote, conversation_groups: null, conversation_tag_filters: ["a"] };
    await refreshAssistant();
    const action = capture()!;
    fetcher.mockImplementationOnce(async () => { remote.conversations = [chat("c1")]; return ack(); });
    const confirmed = await moveToGroup(action, action.profile.conversations[0], "");
    expect(confirmed).toBe(getState().assistant);
    expect(confirmed?.conversations[0].tags).toBeUndefined();
    expect(body()).toEqual({ group: "", expected_conversation_groups: [a] });
  });

  it.each(["409", "interrupted 409", "unmarked 503", "delivered:none", "delivered:unknown", "dropped response", "202:pending", "202:unknown", "202:delivered"])("only uncertain delivery can be confirmed by a matching fresh read (%s)", async mode => {
    const action = capture()!;
    vi.useFakeTimers();
    fetcher.mockImplementation(async (_url, init) => {
      if (init?.method !== "PUT") return fresh();
      remote.conversation_groups = [b]; // Also possible after a refusal: another client made the same change.
      if (mode.startsWith("202:")) {
        const state = mode.split(":")[1];
        return Response.json(state === "delivered" ? { delivered: "unknown" } : { state }, { status: 202 });
      }
      if (mode === "409") return conflict();
      if (mode === "interrupted 409") { const r = conflict(); r.text = async () => { throw new TypeError("connection lost"); }; return r; }
      if (mode === "dropped response") throw new TypeError("Failed to fetch");
      if (mode === "unmarked 503") return new Response(null, { status: 503 });
      return Response.json({ code: "timeout", delivered: mode.split(":")[1] }, { status: 504 });
    });
    const result = ungroup(action, "a");
    await vi.runAllTimersAsync();
    await result;
    expect(getState().assistant?.conversation_groups).toEqual([b]);
    const uncertain = mode.startsWith("202:") || mode === "delivered:unknown" || mode === "dropped response";
    expect(!!lastUndo()).toBe(uncertain);
    expect(toast.mock.calls.some(([, tone]) => tone === "error")).toBe(!uncertain);
    const reads = fetcher.mock.calls.filter(([url]) => url === "/api/v1/assistant");
    expect(reads).toHaveLength(1);
    expect(new Headers(reads[0][1]?.headers).get(MANAGER_HEADER)).toBe(action.scope.manager);
    expect(new Headers(reads[0][1]?.headers).has("If-None-Match")).toBe(false);
    expect(new Set(writes().map((_, n) => header(n, OP_HEADER)))).toEqual(new Set([action.opId]));
    if (mode === "dropped response" || mode === "unmarked 503") expect(writes().length).toBeGreaterThan(1);
    else expect(writes()).toHaveLength(1);
  });

  it.each(["no write answer", "no change", "read failed", "wrong manager", "missing rows", "accepted only", "different post-state", "only 304"])("does not offer Undo with %s", async mode => {
    const action = capture()!;
    fetcher.mockImplementationOnce(async () => {
      if (mode !== "different post-state") remote.conversation_groups = [b];
      return mode === "no write answer" ? Response.json({}) : mode === "no change" ? Response.json({ ok: true, changed: false }) : ack();
    });
    if (mode === "only 304") fetcher.mockResolvedValueOnce(new Response(null, { status: 304 })).mockResolvedValueOnce(new Response(null, { status: 304 }));
    if (mode === "read failed") fetcher.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    if (mode === "wrong manager") fetcher.mockResolvedValueOnce(Response.json({ ...remote, conversation_groups: [b], manager: "other" }));
    if (mode === "missing rows") fetcher.mockResolvedValueOnce(Response.json({ ...remote, conversation_groups: [b], conversations: undefined }));
    if (mode === "accepted only") fetcher.mockResolvedValueOnce(Response.json({ ...remote, conversation_groups: [b] }, { status: 202 }));
    await ungroup(action, "a");
    expect(lastUndo()).toBeUndefined();
  });

  it("clears only the preview after a refusal and failed reconcile; a later 304 and disk snapshot retain the original groups and tags", async () => {
    const action = capture()!;
    const reply = hold();
    const saving = renameGroup(action, "a", "new");
    expect(groupPreview(action.profile)).toMatchObject({ groups: [{ ...a, tag: "new" }, b], tags: new Map([["c1", ["new"]]]) });
    expect(action.profile.conversation_groups).toEqual([a, b]);
    fetcher.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    reply(conflict());
    await expect(saving).resolves.toBeUndefined();
    expect(groupPreview(action.profile).profile).toBeUndefined();
    fetcher.mockResolvedValueOnce(new Response(null, { status: 304 }));
    await refreshAssistant();
    expect(new Headers(fetcher.mock.lastCall![1]?.headers).get("If-None-Match")).toBe('"v1"');
    expect(getState().assistant).toMatchObject({ conversation_groups: [a, b], conversations: [{ tags: ["a"] }] });
    expect(readAssistantSnapshot("")?.assistant).toMatchObject({ conversation_groups: [a, b], conversations: [{ tags: ["a"] }] });
  });

  it("releases even a no-op preview when a read fails, without allowing the same logical action to be submitted twice", async () => {
    const action = capture()!;
    fetcher.mockResolvedValueOnce(Response.json({ ok: true, changed: false })).mockRejectedValueOnce(new TypeError("Failed to fetch"));
    await expect(saveGroups(action, action.expected)).resolves.toBeUndefined();
    expect(capture()).toBeDefined();
    await expect(saveGroups(action, [])).resolves.toBeUndefined();
    expect(writes()).toHaveLength(1);
  });

  it("does not mistake an unset list with the same filter projection for an explicitly saved []", async () => {
    remote = { ...remote, conversation_groups: null, conversation_tag_filters: [] };
    await refreshAssistant();
    fetcher.mockResolvedValueOnce(Response.json({ code: "timeout", delivered: "unknown" }, { status: 504 }));
    await expect(saveGroups(capture()!, [])).resolves.toBeUndefined();
    expect(body()).toEqual({ conversation_groups: [], expected_conversation_groups: [] });
  });

  it.each(["valid", "stale row", "stale filter"])("confirms a rename only with the complete renamed list, rows and filter entries: %s", async mode => {
    remote = { ...remote, conversations: [chat("c1", ["extra", "a", "new"])], conversation_tag_filters: ["a", "extra", "new"] };
    await refreshAssistant();
    const action = capture()!;
    fetcher.mockImplementationOnce(async () => {
      remote.conversation_groups = [{ ...a, tag: "new" }, b];
      if (mode !== "stale row") remote.conversations = [chat("c1", ["extra", "new"])];
      if (mode !== "stale filter") remote.conversation_tag_filters = ["new", "extra"];
      return Response.json({ code: "timeout", delivered: "unknown" }, { status: 504 });
    });
    expect(!!await renameGroup(action, "a", "new")).toBe(mode === "valid");
    expect(body()).toEqual({ from: "a", to: "new", expected_conversation_groups: [a, b] });
    expect(header(0, OP_HEADER)).toBe(action.opId);
  });

  it("preserves explicit [] on rename rather than falling back to filter entries", async () => {
    remote = { ...remote, conversation_groups: [], conversation_tag_filters: ["a"] };
    await refreshAssistant();
    fetcher.mockResolvedValueOnce(conflict());
    await expect(renameGroup(capture()!, "a", "new")).resolves.toBeUndefined();
    expect(body()).toEqual({ from: "a", to: "new", expected_conversation_groups: [] });
  });

  it.each(["different groups", "missing row", "different tags", "no change"])("requires the authoritative move result, not %s", async wrong => {
    const action = capture()!;
    fetcher.mockImplementationOnce(async () => {
      remote.conversation_groups = wrong === "different groups" ? [b, a] : [a, b];
      remote.conversations = wrong === "missing row" ? [] : [chat("c1", wrong === "different tags" ? ["a", "b"] : ["b"])];
      return wrong === "no change" ? Response.json({ ok: true, changed: false }) : ack();
    });
    await expect(moveToGroup(action, action.profile.conversations[0], "b")).resolves.toBeUndefined();
  });

  it.each(["profile", "order", "color", "settings revision", "manager round trip", "same-token pairing"])("does not dispatch a deferred action after a change of %s", async change => {
    const action = capture()!;
    if (change === "profile") await refreshAssistant();
    if (change === "order") action.profile.conversation_groups!.reverse();
    if (change === "color") action.profile.conversation_groups![0].color = "pink";
    if (change === "settings revision") action.profile.settings_revision = "replacement";
    if (change === "manager round trip") { chooseManager("other"); chooseManager(null); }
    if (change === "same-token pairing") setPairedToken(action.scope.token);
    await expect(saveGroups(action, [])).resolves.toBeUndefined();
    expect(writes()).toEqual([]);
  });

  it.each(["manager round trip", "same-token pairing"])("does not accept an in-flight read or offer Undo after %s", async change => {
    const action = capture()!;
    fetcher.mockResolvedValueOnce(ack());
    const reply = hold();
    const result = ungroup(action, "a");
    await vi.waitFor(() => expect(fetcher.mock.lastCall?.[0]).toBe("/api/v1/assistant"));
    if (change === "manager round trip") { chooseManager("other"); chooseManager(null); }
    else setPairedToken(action.scope.token);
    reply(Response.json({ ...remote, conversation_groups: [b] }));
    await result;
    expect(lastUndo()).toBeUndefined();
    expect(getState().assistant?.conversation_groups).not.toEqual([b]);
    expect(writes()).toHaveLength(1);
  });

  it.each(["owner", "manager", "refresh", "revision", "groups", "tags", "archive"])("retires a pre-push action after a change of %s", async change => {
    const action = capture()!;
    const target = action.profile.conversations[0];
    upsertSession({ ...target, state: "working" });
    expect(capture()).toBeDefined();
    if (change === "owner") setPairedToken("synthetic-second");
    if (change === "manager") { chooseManager("other"); chooseManager(null); }
    if (change === "refresh") await refreshAssistant();
    if (change === "revision") patchAssistant({ settings_revision: "next" });
    if (change === "groups") patchAssistant({ conversation_groups: [b, a] });
    if (change === "tags") {
      upsertSession({ ...target, tags: ["changed"] });
      upsertSession(target);
    }
    if (change === "archive") upsertSession({ ...target, archived: true });
    await moveToGroup(action, target, "b");
    expect(writes()).toEqual([]);
  });

  it("keeps a pending preview and excludes another write through a runtime push", async () => {
    const action = capture()!;
    const target = action.profile.conversations[0];
    const reply = hold();
    const pending = moveToGroup(action, target, "b");
    await vi.waitFor(() => expect(writes()).toHaveLength(1));
    upsertSession({ ...target, state: "working" });
    expect(groupPreview(getState().assistant).tags.get("c1")).toEqual(["b"]);
    expect(capture()).toBeUndefined();
    reply(conflict());
    await pending;
    expect(groupPreview(getState().assistant).profile).toBeUndefined();
    expect(capture()).toBeDefined();
  });

  it("cannot bind a profile without a known manager, or a profile answering on behalf of another manager", async () => {
    delete remote.manager;
    await refreshAssistant();
    expect(capture()).toBeUndefined();
    remote.manager = "other";
    await refreshAssistant();
    expect(capture()).toBeUndefined();
  });

  it("a cached profile or an old capability grants no action", async () => {
    remote.conversation_groups_conditional = false;
    await refreshAssistant();
    expect(capture()).toBeUndefined();
    reset();
    writeAssistantSnapshot("", "assistant", assistant());
    const reply = hold();
    const load = refreshAssistant();
    expect(getState().assistant?.conversation_groups_conditional).toBe(true);
    expect(capture()).toBeUndefined();
    reply(fresh());
    await load;
  });

  it.each(["unchanged", "unrelated refresh", "same-token pairing", "other manager"])("Undo has its own op id and only uses the confirmed post-state: %s", async change => {
    const action = capture()!;
    fetcher.mockImplementationOnce(async () => { remote.conversation_groups = [b]; return ack(); });
    await ungroup(action, "a");
    const undo = lastUndo()!;
    expect(undo).toBeDefined();
    if (change === "unrelated refresh") { remote.conversation_groups = [{ tag: "extra", color: "purple" }, b]; await refreshAssistant(); }
    if (change === "same-token pairing") setPairedToken(action.scope.token);
    if (change === "other manager") chooseManager("other");
    if (change === "unchanged") fetcher.mockImplementationOnce(async () => { remote.conversation_groups = [a, b]; return ack(); });
    undo.run();
    if (change !== "unchanged") { expect(writes()).toHaveLength(1); return; }
    await vi.waitFor(() => expect(getState().assistant?.conversation_groups).toEqual([a, b]));
    expect(header(1, OP_HEADER)).toBeTruthy();
    expect(header(1, OP_HEADER)).not.toBe(action.opId);
    expect(body(1)).toEqual({ expected_conversation_groups: [b], conversation_groups: [a, b] });
  });

  it("rebinds a racing menu move to the latest settings_revision within the same scope while refusing deleted chats, missing groups, or stale scopes", async () => {
    remote = { ...remote, settings_revision: "rev-1", conversation_pins_orthogonal: true, leaders: ["c1"] };
    await refreshAssistant();
    fetcher.mockClear();
    const initialProfile = getState().assistant!;
    const initialAction = capture()!;
    const read = () => ({
      profile: initialProfile,
      groups: conversationGroups(initialProfile),
      chats: initialProfile.conversations,
    });

    // Advance settings_revision in store ahead of React's committed snapshot.
    patchAssistant({ settings_revision: "rev-2" });
    fetcher.mockImplementationOnce(async () => {
      remote = { ...remote, settings_revision: "rev-3", conversations: [chat("c1", ["b"])] };
      return ack();
    });
    const confirmed = await moveChatFromMenu(initialAction, initialProfile.conversations[0], "b", read);
    expect(confirmed?.conversations[0].tags).toEqual(["b"]);
    expect(writes()).toHaveLength(1);
    expect(body(0)).toEqual({ group: "b", expected_conversation_groups: [a, b] });

    // Target group removed in live profile -> refused without dispatching a write.
    const action2 = capture()!;
    const p2 = getState().assistant!;
    patchAssistant({ settings_revision: "rev-4", conversation_groups: [a] });
    expect(resolveMenuGroupAction(action2, p2.conversations[0], () => ({ profile: p2, groups: [a, b], chats: p2.conversations }), "b")).toEqual({ hold: "changed" });

    // Target chat deleted in live profile -> refused without dispatching a write.
    patchAssistant({ settings_revision: "rev-5", conversation_groups: [a, b] });
    const action3 = capture()!;
    const p3 = getState().assistant!;
    upsertSession({ ...p3.conversations[0], deleted: true });
    expect(resolveMenuGroupAction(action3, p3.conversations[0], () => ({ profile: p3, groups: [a, b], chats: p3.conversations }), "b")).toEqual({ hold: "changed" });

    // Scope retired by same-token re-pair -> refused.
    setPairedToken(action3.scope.token);
    expect(resolveMenuGroupAction(action3, p3.conversations[0], () => ({ profile: p3, groups: [a, b], chats: p3.conversations }), "b")).toEqual({ hold: "changed" });
    expect(writes()).toHaveLength(1);
  });

  it("rechecks task hold against liveProfile instead of a stale inNoGroup closure when recent_task_chats flips from true to false", async () => {
    const taskChat: Session = { ...chat("c-task", ["a"]), origin: "task" };
    const plainChat: Session = { ...chat("c-plain", ["a"]), origin: "user" };
    const dirChat: Session = { ...chat("lead-1", ["a"]), origin: "user" };
    remote = {
      ...remote,
      settings_revision: "rev-1",
      recent_task_chats: true,
      conversation_pins_orthogonal: true,
      leaders: ["lead-1"],
      conversations: [taskChat, plainChat, dirChat],
    };
    await refreshAssistant();
    fetcher.mockClear();

    const initialProfile = getState().assistant!;
    const initialAction = capture()!;
    // Stale closure captured at menu-open time when recent_task_chats was true.
    const staleInNoGroup = (s: Session) => (!initialProfile.recent_task_chats && s.origin === "task" ? "task" as const : undefined);
    const read = () => ({
      profile: initialProfile,
      groups: conversationGroups(initialProfile),
      chats: initialProfile.conversations,
      inNoGroup: staleInNoGroup,
    });

    // Live profile turns off recent_task_chats before React commits; stale closure still returns undefined.
    patchAssistant({ recent_task_chats: false, settings_revision: "rev-2" });
    expect(staleInNoGroup(taskChat)).toBeUndefined();
    expect(resolveMenuGroupAction(initialAction, taskChat, read, "b")).toEqual({ hold: "task" });
    await expect(moveChatFromMenu(initialAction, taskChat, "b", read)).resolves.toBeUndefined();
    expect(writes()).toEqual([]);
    expect(toast).toHaveBeenLastCalledWith(groupHoldText("task"), "info");

    // Even when recent_task_chats flips without advancing settings_revision, liveProfile still blocks the task row.
    patchAssistant({ recent_task_chats: false, settings_revision: "rev-1" });
    expect(resolveMenuGroupAction(initialAction, taskChat, read, "b")).toEqual({ hold: "task" });

    // Task hold takes precedence over pinned hold when both apply on liveProfile.
    patchAssistant({
      recent_task_chats: false,
      settings_revision: "rev-3",
      pinned_conversations: [{ conversation_id: "c-task", machine_id: "hub" }],
    });
    expect(resolveMenuGroupAction(initialAction, taskChat, read, "b")).toEqual({ hold: "task" });

    // Non-task ordinary chats and unpinned directions still rebind and succeed when recent_task_chats is false.
    patchAssistant({ recent_task_chats: false, settings_revision: "rev-4", pinned_conversations: [] });
    fetcher.mockImplementationOnce(async () => {
      remote = {
        ...remote,
        recent_task_chats: false,
        settings_revision: "rev-5",
        conversations: [taskChat, { ...plainChat, tags: ["b"] }, dirChat],
      };
      return ack();
    });
    const movedPlain = await moveChatFromMenu(initialAction, plainChat, "b", read);
    expect(movedPlain?.conversations.find((c) => c.session_id === "c-plain")?.tags).toEqual(["b"]);
    expect(writes()).toHaveLength(1);

    const dirAction = capture()!;
    const dirProfile = getState().assistant!;
    patchAssistant({ recent_task_chats: false, settings_revision: "rev-6" });
    const dirResolved = resolveMenuGroupAction(dirAction, dirChat, () => ({
      profile: dirProfile,
      groups: conversationGroups(dirProfile),
      chats: dirProfile.conversations,
    }), "b");
    expect("context" in dirResolved).toBe(true);

    // When recent_task_chats stays true across a revision bump, moving the task chat succeeds; pinning it returns pinned hold.
    remote = { ...remote, recent_task_chats: true, settings_revision: "rev-7", pinned_conversations: [] };
    await refreshAssistant();
    fetcher.mockClear();
    const keepOnProfile = getState().assistant!;
    const keepOnAction = capture()!;
    const keepOnRead = () => ({
      profile: keepOnProfile,
      groups: conversationGroups(keepOnProfile),
      chats: keepOnProfile.conversations,
      inNoGroup: (s: Session) => (!keepOnProfile.recent_task_chats && s.origin === "task" ? "task" as const : undefined),
    });
    patchAssistant({ settings_revision: "rev-8" });
    fetcher.mockImplementationOnce(async () => {
      remote = {
        ...remote,
        recent_task_chats: true,
        settings_revision: "rev-9",
        conversations: [{ ...taskChat, tags: ["b"] }, { ...plainChat, tags: ["b"] }, dirChat],
      };
      return ack();
    });
    const movedTask = await moveChatFromMenu(keepOnAction, taskChat, "b", keepOnRead);
    expect(movedTask?.conversations.find((c) => c.session_id === "c-task")?.tags).toEqual(["b"]);
    expect(writes()).toHaveLength(1);

    const pinAction = capture()!;
    const pinProfile = getState().assistant!;
    patchAssistant({ settings_revision: "rev-10", pinned_conversations: [{ conversation_id: "c-task", machine_id: "hub" }] });
    expect(resolveMenuGroupAction(pinAction, pinProfile.conversations[0], () => ({
      profile: pinProfile,
      groups: conversationGroups(pinProfile),
      chats: pinProfile.conversations,
    }), "b")).toEqual({ hold: "pinned" });

    // Hidden Pinned section lets pinned chats join groups during rebind too.
    const hiddenPinResolved = resolveMenuGroupAction(pinAction, pinProfile.conversations[0], () => ({
      profile: pinProfile,
      groups: conversationGroups(pinProfile),
      chats: pinProfile.conversations,
      holdOptions: { showPinnedSection: false },
    }), "b");
    expect("context" in hiddenPinResolved).toBe(true);
  });

  it("blocks older-hub fallback task chats and derived non-mine transitions while preserving derived task-origin directions", async () => {
    const fallbackTask: Session = { ...chat("c-fallback", ["a"]), origin: "" };
    const dirTask: Session = { ...chat("lead-task", ["a"]), origin: "task" };
    const plainChat: Session = { ...chat("c-user", ["a"]), origin: "user" };
    remote = {
      ...remote,
      settings_revision: "rev-1",
      recent_task_chats: true,
      conversation_pins_orthogonal: true,
      leaders: ["lead-task"],
      conversations: [fallbackTask, dirTask, plainChat],
    };
    await refreshAssistant();
    fetcher.mockClear();

    const p1 = getState().assistant!;
    const act1 = capture()!;
    const taskChats = { ids: new Set(["c-fallback"]), excluded: new Set<string>(), titles: [] };
    patchAssistant({ recent_task_chats: false, settings_revision: "rev-2" });
    expect(resolveMenuGroupAction(act1, fallbackTask, () => ({
      profile: p1,
      groups: conversationGroups(p1),
      chats: p1.conversations,
      holdOptions: { taskChats },
    }), "b")).toEqual({ hold: "task" });

    // In derived sidebar, a direction that started as a scheduled task stays in Mine even when recent_task_chats is false.
    const derivedDir = resolveMenuGroupAction(act1, dirTask, () => ({
      profile: p1,
      groups: conversationGroups(p1),
      chats: p1.conversations,
      holdOptions: { derived: true, taskChats },
    }), "b");
    expect("context" in derivedDir).toBe(true);

    // In derived sidebar, a non-leader chat whose live origin turns into "task" leaves Mine and is blocked.
    const act2 = capture()!;
    const p2 = getState().assistant!;
    upsertSession({ ...plainChat, origin: "task" });
    expect(resolveMenuGroupAction(act2, plainChat, () => ({
      profile: p2,
      groups: conversationGroups(p2),
      chats: p2.conversations,
      holdOptions: { derived: true, taskChats },
    }), "b")).toEqual({ hold: "changed" });
    expect(writes()).toEqual([]);
  });
});
