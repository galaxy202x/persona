// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner } from "../../lib/api";

const api = vi.hoisted(() => vi.fn());
const toast = vi.hoisted(() => vi.fn());
const events = vi.hoisted(() => ({} as Record<string, ((event: Record<string, unknown>) => void)[]>));
vi.mock("../../lib/store", async (orig) => ({ ...(await orig<typeof import("../../lib/store")>()), onHubEvent: (type: string, fn: (event: Record<string, unknown>) => void) => {
  (events[type] ??= []).push(fn);
  return () => { events[type] = events[type].filter((cb) => cb !== fn); };
} }));
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));
import { ApiError } from "../../lib/api";
import { assistantEntries, messageWaits } from "../../lib/assistant-entries";
import { cardDismissed, getFeedState, later, loadFeed, useFeed, type FeedItem } from "../../lib/feed";
import { dismissMessage, sendMessage, undoDismissMessage } from "../../lib/feed-actions";
import { resetInboxForTests } from "../../lib/inbox";
import { chooseManager, noteConversation, resetManagerChoice } from "../../lib/manager-choice";
import { reset } from "../../lib/store";
import { FeedLineView } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
const BASE_DRAFT: FeedItem = { id: "demo-draft", conversation: "demo-main", at: "2026-11-10T08:00:00Z", kind: "message", ref: "demo-inbox", body: { draft: "The synthetic checks are ready.", text: "Are the checks ready?" } };
let draft: FeedItem;
let dismissed: FeedItem;
const push = (item: FeedItem, manager = "assistant") => events.assistant_feed.forEach((fn) => fn({ item, manager }));
const needs = () => assistantEntries({ conversation: draft.conversation, todos: [], sessions: [], interactions: [], plans: {}, feed: getFeedState().feeds[draft.conversation] ?? [], deferred: getFeedState().later }).needsYou;
const button = (name: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === name)!;
/** Later and Don't handle are in the card's ⋯ menu (#23314): its row by name, opening the menu when it is closed. */
const menuItem = (name: string) => {
  if (!document.querySelector('[role="menuitem"]')) act(() => button("").click());
  return [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.startsWith(name))!;
};
function Pending() {
  const feed = useFeed((s) => s.feeds[draft.conversation] ?? []);
  return <>{feed.filter((it) => messageWaits(it)).map((item) => <FeedLineView key={item.id} item={item} />)}</>;
}

async function openDraft() {
  api.mockResolvedValueOnce({ items: [], cursor: "attention" })
    .mockResolvedValueOnce({ id: draft.ref, status: "noise", now: "folded" });
  await act(async () => {
    root.render(<Pending />);
    await import("./MessageDraft");
  });
  await vi.waitFor(() => expect(api.mock.calls.map(([path]) => path))
    .toEqual(["/inbox?sources=all&folded=omit&since=0", "/inbox/demo-inbox"]));
  api.mockClear();
}

beforeEach(() => {
  // A page reads its credential before it has any feed state; the first read counts as a credential change and
  // empties the feed (#32670), so read it before the test fills the feed.
  credentialOwner();
  draft = { ...BASE_DRAFT, body: { ...BASE_DRAFT.body } };
  dismissed = { ...draft, body: { ...draft.body, dismissed_at: "2026-11-10T08:01:00Z", dismissal_id: "demo-receipt" } };
  api.mockReset().mockResolvedValue({});
  toast.mockReset();
  reset();
  resetInboxForTests();
  resetManagerChoice();
  Object.assign(getFeedState(), { feeds: { [draft.conversation]: [draft] }, later: {}, busy: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("dismiss a task-progress reply draft", () => {
  it("offers one primary Send and secondary Later / Don't handle, with Undo", async () => {
    await openDraft();
    api.mockResolvedValueOnce({ item: dismissed, dismissal_id: "demo-receipt" });
    await vi.waitFor(async () => {
      await act(async () => {});
      expect(button("发送")).toBeDefined();
    });
    expect(button("发送").className).toContain("bg-accent");
    // Send is the card's one answer; Later and Don't handle wait in ⋯
    expect(button("稍后")).toBeUndefined();
    expect(button("不处理")).toBeUndefined();
    expect(menuItem("稍后")).toBeDefined();
    { const dismiss = menuItem("不处理"); await act(async () => dismiss.click()); }
    expect(api.mock.calls).toEqual([["/assistant/feed/demo-draft/dismiss", { method: "POST", json: { draft: draft.body!.draft }, headers: { "X-Persona-Manager": "assistant" } }]]);
    expect(needs()).toHaveLength(0);
    expect(host.querySelector("textarea")).toBeNull();
    expect(toast).toHaveBeenCalledWith("已设为不处理，草稿未发送", "ok", expect.objectContaining({ label: "撤销" }));
    const undo = toast.mock.calls[0][2];
    api.mockResolvedValueOnce({ item: draft });
    await act(async () => undo.run());
    expect(api.mock.calls[1]).toEqual(["/assistant/feed/demo-draft/undo-dismiss", { method: "POST", json: { dismissal_id: "demo-receipt" }, headers: { "X-Persona-Manager": "assistant" } }]);
    expect(host.querySelector("textarea")).not.toBeNull();
    expect(needs()).toHaveLength(1);
    expect(cardDismissed(getFeedState().feeds[draft.conversation][0])).toBeUndefined();
  });

  it("shares synchronous admission with Send and never sends a dismissed stale card", async () => {
    let finish!: (value: unknown) => void;
    api.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    const first = dismissMessage(draft);
    await Promise.all([sendMessage(draft, "Do not send this"), dismissMessage(draft)]);
    expect(api).toHaveBeenCalledTimes(1);
    expect(getFeedState().busy[draft.id]).toBe(true);
    finish({ item: dismissed, dismissal_id: "demo-receipt" });
    await first;
    await sendMessage(draft, "Do not send this either");
    expect(api).toHaveBeenCalledTimes(1);
    expect(getFeedState().busy[draft.id]).toBe(false);
    expect(cardDismissed(getFeedState().feeds[draft.conversation][0])).toEqual({ at: "2026-11-10T08:01:00Z", id: "demo-receipt" });
  });

  it("does not dismiss while Send is admitted", async () => {
    let finish!: (value: unknown) => void;
    api.mockResolvedValueOnce({ id: draft.ref })
      .mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    const sending = sendMessage(draft, "Send this once");
    expect(await dismissMessage(draft)).toBeUndefined();
    await vi.waitFor(() => expect(api).toHaveBeenCalledTimes(2));
    finish({});
    await sending;
    expect(api.mock.calls[1][0]).toContain("/reply");
  });

  it("keeps the card on failure and permits retry without modifying the task", async () => {
    await openDraft();
    api.mockRejectedValueOnce(new ApiError(409, "Synthetic stale draft", {}));
    { const dismiss = menuItem("不处理"); await act(async () => dismiss.click()); }
    expect(needs()).toHaveLength(1);
    expect(menuItem("不处理").disabled).toBe(false);
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("Synthetic stale draft"), "error");
    expect(getFeedState().feeds[draft.conversation][0]).toEqual(draft);
    api.mockResolvedValueOnce({ item: dismissed, dismissal_id: "demo-receipt" });
    { const dismiss = menuItem("不处理"); await act(async () => dismiss.click()); }
    expect(needs()).toHaveLength(0);
    expect(api.mock.calls.every(([path]) => path.endsWith("/dismiss"))).toBe(true);
  });

  // #41321: the hub files the Inbox item elsewhere and answers Dismiss with 409 task_draft_stale, carrying the
  // latest projected item. The card must reconcile like an assistant_feed event and leave Needs you without an error.
  it("digests the 409 task_draft_stale item and clears the card from Needs you", async () => {
    await openDraft();
    const filed = { ...draft, body: { ...draft.body, filed_at: "2026-11-10T08:03:00Z" } };
    api.mockRejectedValueOnce(new ApiError(409, "Draft changed", {
      code: "task_draft_stale", error: "Draft changed", item: filed,
    }));
    { const dismiss = menuItem("不处理"); await act(async () => dismiss.click()); }
    expect(needs()).toHaveLength(0);
    expect(getFeedState().feeds[draft.conversation][0]).toEqual(filed);
    expect(messageWaits(getFeedState().feeds[draft.conversation][0])).toBe(false);
    // No misleading "dismissed"/failure toast; the stale card is gone, so the 409 cannot be retried in a loop.
    expect(toast).not.toHaveBeenCalled();
    expect(api.mock.calls.filter(([path]) => path.endsWith("/dismiss"))).toHaveLength(1);
  });

  it("refreshes the feed once when an older hub's stale 409 omits the item", async () => {
    const filed = { ...draft, body: { ...draft.body, filed_at: "2026-11-10T08:03:00Z" } };
    api.mockImplementation(async (path: string) => {
      if (path.endsWith("/dismiss")) {
        throw new ApiError(409, "Draft changed", { code: "task_draft_stale", error: "Draft changed" });
      }
      if (path.includes("/assistant/conversations/") && path.includes("/feed")) return { items: [filed] };
      return {};
    });
    await expect(dismissMessage(draft)).resolves.toBeUndefined();
    expect(needs()).toHaveLength(0);
    expect(getFeedState().feeds[draft.conversation][0]).toEqual(filed);
    expect(api.mock.calls.some(([path]) => path.includes("/assistant/conversations/") && path.includes("/feed"))).toBe(true);
    expect(toast).not.toHaveBeenCalled();
  });

  it("keeps a non-task_draft_stale 409 visible and leaves the card pending", async () => {
    await openDraft();
    api.mockRejectedValueOnce(new ApiError(409, "View changed", { code: "view_changed" }));
    { const dismiss = menuItem("不处理"); await act(async () => dismiss.click()); }
    expect(needs()).toHaveLength(1);
    expect(getFeedState().feeds[draft.conversation][0]).toEqual(draft);
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("View changed"), "error");
  });

  it("removes a card from Needs you on a live assistant_feed broadcast carrying filed_at", () => {
    const filed = { ...draft, body: { ...draft.body, filed_at: "2026-11-10T08:03:00Z" } };
    push(filed);
    expect(needs()).toHaveLength(0);
    expect(messageWaits(getFeedState().feeds[draft.conversation][0])).toBe(false);
  });

  // #42824 follow-up: POST /inbox/{ref}/reply is the Send path. Its terminal 409s are task_draft_dismissed (the task
  // draft was dismissed) and inbox_item_done (the Inbox item was filed elsewhere); the coded body carries no projected
  // item, so the card converges through one bounded feed re-read. task_draft_stale belongs to the feed dismiss route.
  it.each(["task_draft_dismissed", "inbox_item_done"])(
    "converges Send on the real reply 409 %s and re-reads the feed",
    async (code) => {
      const filed = { ...draft, body: { ...draft.body, filed_at: "2026-11-10T08:03:00Z" } };
      api.mockImplementation(async (path: string) => {
        if (path === `/inbox/${draft.ref}`) return { id: draft.ref };
        if (path.endsWith("/reply")) {
          throw new ApiError(409, code, { code, error: code, retryable: false, delivered: "none" });
        }
        if (path.includes("/assistant/conversations/") && path.includes("/feed")) return { items: [filed] };
        return {};
      });
      await expect(sendMessage(draft, "Send this once")).resolves.toBe(false);
      expect(needs()).toHaveLength(0);
      expect(getFeedState().feeds[draft.conversation][0]).toEqual(filed);
      expect(api.mock.calls.filter(([path]) => path.endsWith("/reply"))).toHaveLength(1);
      expect(api.mock.calls.filter(([path]) => path.includes("/assistant/conversations/") && path.includes("/feed"))).toHaveLength(1);
      expect(toast).not.toHaveBeenCalled();
    },
  );

  it.each(["outbound_sender_changed", "mail_reply_target_changed"])(
    "passes the non-terminal reply 409 %s through without re-reading the feed",
    async (code) => {
      api.mockImplementation(async (path: string) => {
        if (path === `/inbox/${draft.ref}`) return { id: draft.ref };
        if (path.endsWith("/reply")) {
          throw new ApiError(409, "Changed", { code, error: "Changed" });
        }
        return {};
      });
      await expect(sendMessage(draft, "Send this once")).rejects.toBeInstanceOf(ApiError);
      expect(getFeedState().feeds[draft.conversation][0]).toEqual(draft);
      expect(api.mock.calls.some(([path]) => path.includes("/assistant/conversations/") && path.includes("/feed"))).toBe(false);
      expect(getFeedState().busy[draft.id]).toBe(false);
    },
  );

  it("reconciles Undo on a stale conflict with the filed projection instead of failing", async () => {
    Object.assign(getFeedState(), { feeds: { [draft.conversation]: [dismissed] } });
    const filed = { ...dismissed, body: { ...dismissed.body, filed_at: "2026-11-10T08:03:00Z" } };
    api.mockRejectedValueOnce(new ApiError(409, "Draft changed", { code: "task_draft_stale", item: filed }));
    await expect(undoDismissMessage(dismissed, "demo-receipt")).resolves.toBe(false);
    expect(needs()).toHaveLength(0);
  });

  it("keeps a dismissed card gone after reload while new same-ref progress is eligible", async () => {
    Object.assign(getFeedState(), { feeds: {} });
    const next: FeedItem = { ...draft, id: "demo-new-progress", at: "2026-11-10T08:02:00Z", body: { ...draft.body, draft: "New progress is ready." } };
    api.mockResolvedValueOnce({ items: [dismissed, next] });
    await loadFeed(draft.conversation);
    expect(needs().map((it) => it.key)).toEqual(["message:demo-new-progress"]);
    later(dismissed.id);
    expect(needs().map((it) => it.key)).toEqual(["message:demo-new-progress"]);
  });

  it("routes Dismiss and Undo to the card's manager even after selecting another assistant", async () => {
    noteConversation(draft.conversation, "demo-owner");
    chooseManager("demo-other");
    api.mockImplementation(async (path: string) => path.endsWith("/undo-dismiss") ? { item: draft } : path.endsWith("/dismiss") ? { item: dismissed, dismissal_id: "demo-receipt" } : {});
    await dismissMessage(draft);
    await undoDismissMessage(draft, "demo-receipt");
    expect(api.mock.calls.filter(([path]) => path.startsWith("/assistant/feed/")).map(([, opts]) => opts.headers)).toEqual([{ "X-Persona-Manager": "demo-owner" }, { "X-Persona-Manager": "demo-owner" }]);
  });

  it("Later hides only this card locally, not a later draft for the same Inbox reference", () => {
    const next = { ...draft, id: "demo-next-local", body: { ...draft.body, draft: "A later progress draft" } };
    Object.assign(getFeedState(), { feeds: { [draft.conversation]: [draft, next] } });
    later(draft.id);
    expect(needs().map((it) => it.key)).toEqual(["message:demo-next-local"]);
    expect(cardDismissed(draft)).toBeUndefined();
    expect(api).not.toHaveBeenCalled();
  });

  it("renders a persisted dismissal as not sent, without an editor or actions", async () => {
    await act(async () => root.render(<FeedLineView item={dismissed} />));
    expect(host.textContent).toContain("已设为不处理，草稿未发送");
    expect(host.querySelector("textarea")).toBeNull();
    expect(host.querySelector("button")).toBeNull();
    expect(messageWaits(dismissed)).toBe(false);
  });

  it.each([false, true])("a delayed feed read cannot roll back an accepted decision (Undo=%s)", async (undo) => {
    let finish!: (value: unknown) => void;
    const initial = undo ? dismissed : draft;
    Object.assign(getFeedState(), { feeds: { [draft.conversation]: [initial] } });
    api.mockImplementation((path: string) => path.includes("/feed?") ? new Promise((resolve) => { finish = resolve; }) : Promise.resolve(undo ? { item: draft } : { item: dismissed, dismissal_id: "demo-receipt" }));
    const reading = loadFeed(draft.conversation);
    await Promise.resolve();
    if (undo) await undoDismissMessage(initial, "demo-receipt");
    else await dismissMessage(initial);
    finish({ items: [initial] });
    await reading;
    expect(needs()).toHaveLength(undo ? 1 : 0);
    expect(Boolean(cardDismissed(getFeedState().feeds[draft.conversation][0]))).toBe(!undo);
  });

  it("a late Undo response cannot erase a newer sent receipt", async () => {
    Object.assign(getFeedState(), { feeds: { [draft.conversation]: [dismissed] } });
    let finish!: (value: unknown) => void;
    api.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    const restoring = undoDismissMessage(dismissed, "demo-receipt");
    const sent = { ...draft, body: { ...draft.body, sent_at: "2026-11-10T08:03:00Z", sent: "Sent from another client" } };
    push(sent);
    finish({ item: draft });
    expect(await restoring).toBe(false);
    expect(getFeedState().feeds[draft.conversation][0]).toEqual(sent);
    expect(needs()).toHaveLength(0);
  });

  it("a late Dismiss response cannot erase a newer filed receipt", async () => {
    let finish!: (value: unknown) => void;
    api.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }));
    const hiding = dismissMessage(draft);
    const filed = { ...draft, body: { ...draft.body, filed_at: "2026-11-10T08:03:00Z" } };
    push(filed);
    finish({ item: dismissed, dismissal_id: "demo-receipt" });
    await hiding;
    expect(getFeedState().feeds[draft.conversation][0]).toEqual(filed);
    expect(needs()).toHaveLength(0);
  });

  it("names the default owner explicitly through the real REST transport after a manager switch", async () => {
    noteConversation(draft.conversation, "assistant");
    chooseManager("demo-other");
    api.mockImplementation(async (path: string) => path.endsWith("/dismiss") ? { item: dismissed, dismissal_id: "demo-receipt" } : {});
    await dismissMessage(draft);
    const [path, opts] = api.mock.calls.find(([path]) => path.endsWith("/dismiss"))!;
    const fetcher = vi.fn(async (_url: string, _init?: RequestInit) => ({ ok: true, status: 200, headers: new Headers(), text: async () => JSON.stringify({ item: dismissed, dismissal_id: "demo-receipt" }) }));
    vi.stubGlobal("fetch", fetcher);
    const real = await vi.importActual<typeof import("../../lib/api")>("../../lib/api");
    await real.api(path, opts);
    expect(new Headers(fetcher.mock.calls[0][1]?.headers).get("X-Persona-Manager")).toBe("assistant");
  });

  it("captures a WebSocket-only card's manager before selection changes", async () => {
    push({ ...draft, body: { ...draft.body } }, "demo-realtime-owner");
    chooseManager("demo-other");
    api.mockImplementation(async (path: string) => path.endsWith("/undo-dismiss") ? { item: draft } : path.endsWith("/dismiss") ? { item: dismissed, dismissal_id: "demo-receipt" } : {});
    await dismissMessage(draft);
    await undoDismissMessage(draft, "demo-receipt");
    expect(api.mock.calls.filter(([path]) => path.startsWith("/assistant/feed/")).map(([, opts]) => opts.headers)).toEqual([{ "X-Persona-Manager": "demo-realtime-owner" }, { "X-Persona-Manager": "demo-realtime-owner" }]);
  });

  it("keeps a newer pending card when Undo is refused; no optimistic resurrection", async () => {
    Object.assign(getFeedState(), { feeds: { [draft.conversation]: [dismissed] } });
    api.mockRejectedValueOnce(new ApiError(409, "Synthetic newer progress", {}));
    await expect(undoDismissMessage(draft, "demo-receipt")).rejects.toThrow("Synthetic newer progress");
    expect(needs()).toHaveLength(0);
    expect(getFeedState().feeds[draft.conversation][0]).toEqual(dismissed);
    expect(getFeedState().busy[draft.id]).toBe(false);
  });

  it("routes an itemless 409 feed re-read to the card's manager starting before the card's timestamp", async () => {
    const newer: FeedItem = { id: "demo-newer", conversation: draft.conversation, at: "2026-11-10T09:00:00Z", kind: "notice", body: { text: "Later notice" } };
    const filed: FeedItem = { ...draft, body: { ...draft.body, filed_at: "2026-11-10T08:03:00Z" } };
    push({ ...draft, body: { ...draft.body } }, "demo-secondary");
    Object.assign(getFeedState(), { feeds: { [draft.conversation]: [getFeedState().feeds[draft.conversation][0], newer] } });
    chooseManager("demo-other");
    api.mockImplementation(async (path: string) => {
      if (path.endsWith("/dismiss")) {
        throw new ApiError(409, "Draft changed", { code: "task_draft_stale", error: "Draft changed" });
      }
      if (path.includes("/assistant/conversations/") && path.includes("/feed")) return { items: [filed, newer] };
      return {};
    });
    await expect(dismissMessage(draft)).resolves.toBeUndefined();
    const feedCall = api.mock.calls.find(([path]) => path.includes("/assistant/conversations/") && path.includes("/feed"));
    expect(feedCall).toBeDefined();
    expect(feedCall![0]).toContain(`since=${encodeURIComponent("2026-11-10T07:59:59.999Z")}`);
    expect(feedCall![1]).toEqual(expect.objectContaining({ headers: { "X-Persona-Manager": "demo-secondary" } }));
    expect(needs()).toHaveLength(0);
    expect(getFeedState().feeds[draft.conversation].find((it) => it.id === draft.id)).toEqual(filed);
    expect(toast).not.toHaveBeenCalled();
  });

  it("surfaces the 409 error when an itemless conflict refresh still leaves the draft unsettled", async () => {
    api.mockImplementation(async (path: string) => {
      if (path.endsWith("/dismiss")) {
        throw new ApiError(409, "Draft changed", { code: "task_draft_stale", error: "Draft changed" });
      }
      if (path.includes("/assistant/conversations/") && path.includes("/feed")) return { items: [draft] };
      return {};
    });
    await expect(dismissMessage(draft)).rejects.toMatchObject({ status: 409, message: "Draft changed" });
    expect(getFeedState().busy[draft.id]).toBe(false);
    expect(needs()).toHaveLength(1);
  });

  it("coalesces an itemless 409 conflict refresh behind an in-flight loadFeed with its manager and beforeAt", async () => {
    let finishFirst!: (value: unknown) => void;
    const filed: FeedItem = { ...draft, body: { ...draft.body, filed_at: "2026-11-10T08:03:00Z" } };
    push({ ...draft, body: { ...draft.body } }, "demo-secondary");
    chooseManager("demo-other");
    let feedCalls = 0;
    api.mockImplementation(async (path: string) => {
      if (path.endsWith("/dismiss")) {
        throw new ApiError(409, "Draft changed", { code: "task_draft_stale", error: "Draft changed" });
      }
      if (path.includes("/assistant/conversations/") && path.includes("/feed")) {
        feedCalls++;
        if (feedCalls === 1) return new Promise((resolve) => { finishFirst = resolve; });
        return { items: [filed] };
      }
      return {};
    });
    const firstRead = loadFeed(draft.conversation);
    await vi.waitFor(() => expect(finishFirst).toBeTypeOf("function"));
    const dismissing = dismissMessage(draft);
    await vi.waitFor(() => expect(api.mock.calls.some(([path]) => path.endsWith("/dismiss"))).toBe(true));
    finishFirst({ items: [] });
    await Promise.all([firstRead, dismissing]);
    const feedRequests = api.mock.calls.filter(([path]) => path.includes("/assistant/conversations/") && path.includes("/feed"));
    expect(feedRequests).toHaveLength(2);
    expect(feedRequests[1][0]).toContain(`since=${encodeURIComponent("2026-11-10T07:59:59.999Z")}`);
    expect(feedRequests[1][1]).toEqual(expect.objectContaining({ headers: { "X-Persona-Manager": "demo-secondary" } }));
    expect(needs()).toHaveLength(0);
    expect(getFeedState().feeds[draft.conversation][0]).toEqual(filed);
  });

  it("refreshes every queued manager when concurrent itemless 409 conflicts share an in-flight loadFeed", async () => {
    let finishFirst!: (value: unknown) => void;
    const secondDraft: FeedItem = {
      ...draft,
      id: "demo-draft-tertiary",
      ref: "demo-inbox-tertiary",
      at: "2026-11-10T08:02:00Z",
      body: { ...draft.body, draft: "Second manager draft" },
    };
    const filedFirst: FeedItem = { ...draft, body: { ...draft.body, filed_at: "2026-11-10T08:03:00Z" } };
    const filedSecond: FeedItem = { ...secondDraft, body: { ...secondDraft.body, filed_at: "2026-11-10T08:04:00Z" } };
    push({ ...draft, body: { ...draft.body } }, "demo-secondary");
    push({ ...secondDraft, body: { ...secondDraft.body } }, "demo-tertiary");
    chooseManager("demo-other");
    let feedCalls = 0;
    api.mockImplementation(async (path: string, opts?: { headers?: Record<string, string> }) => {
      if (path.endsWith("/dismiss")) {
        throw new ApiError(409, "Draft changed", { code: "task_draft_stale", error: "Draft changed" });
      }
      if (path.includes("/assistant/conversations/") && path.includes("/feed")) {
        feedCalls++;
        if (feedCalls === 1) return new Promise((resolve) => { finishFirst = resolve; });
        const owner = opts?.headers?.["X-Persona-Manager"];
        if (owner === "demo-secondary") return { items: [filedFirst] };
        if (owner === "demo-tertiary") return { items: [filedSecond] };
        return { items: [] };
      }
      return {};
    });
    const firstRead = loadFeed(draft.conversation);
    await vi.waitFor(() => expect(finishFirst).toBeTypeOf("function"));
    const dismissingFirst = dismissMessage(draft);
    const dismissingSecond = dismissMessage(secondDraft);
    await vi.waitFor(() => expect(api.mock.calls.filter(([path]) => path.endsWith("/dismiss"))).toHaveLength(2));
    finishFirst({ items: [] });
    await Promise.all([firstRead, dismissingFirst, dismissingSecond]);
    const feedRequests = api.mock.calls.filter(([path]) => path.includes("/assistant/conversations/") && path.includes("/feed"));
    expect(feedRequests).toHaveLength(3);
    expect(feedRequests[1][0]).toContain(`since=${encodeURIComponent("2026-11-10T07:59:59.999Z")}`);
    expect(feedRequests[1][1]).toEqual(expect.objectContaining({ headers: { "X-Persona-Manager": "demo-secondary" } }));
    expect(feedRequests[2][0]).toContain(`since=${encodeURIComponent("2026-11-10T08:01:59.999Z")}`);
    expect(feedRequests[2][1]).toEqual(expect.objectContaining({ headers: { "X-Persona-Manager": "demo-tertiary" } }));
    expect(needs()).toHaveLength(0);
    expect(getFeedState().feeds[draft.conversation].find((it) => it.id === draft.id)).toEqual(filedFirst);
    expect(getFeedState().feeds[draft.conversation].find((it) => it.id === secondDraft.id)).toEqual(filedSecond);
  });
});
