// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setPairedToken, setToken } from "./api";
import { dismissMessage, sendMessage, undoDismissMessage } from "./feed-actions";
import { getFeedState, loadFeed, receiveFeedItems, type FeedItem } from "./feed";
import { BUILTIN_MANAGER, noteConversation, resetManagerChoice } from "./manager-choice";
import { resetRoster, setRoster, type Manager } from "./managers";

const legacy: Manager = { id: BUILTIN_MANAGER, name: "Assistant", online: true };
const defer = <T,>() => {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => { resolve = r; });
  return { promise, resolve };
};

function roster(conversation: string) {
  setRoster({ managers: [legacy], default: legacy.id });
  noteConversation(conversation, legacy.id);
}

function requestUrl(input: string | URL | Request): string {
  return typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
}

function draftCard(conversation: string, overrides: Partial<FeedItem> = {}): FeedItem {
  return {
    id: "shared-draft",
    conversation,
    at: "2026-12-14T00:01:00Z",
    kind: "message",
    ref: "inbox-shared",
    body: { draft: "Old login draft", todo_id: "todo-1" },
    ...overrides,
  };
}

beforeEach(() => {
  localStorage.clear();
  resetRoster();
  resetManagerChoice();
  setPairedToken("login-1");
  credentialOwner();
});

afterEach(() => {
  setToken("");
  resetRoster();
  resetManagerChoice();
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("draft 409 conflict reconciliation across credential switches", () => {
  it("silently finishes sendMessage when credentials switch during itemless 409 feed re-read", async () => {
    const conversation = "send-409-relogin";
    roster(conversation);
    const oldCard = draftCard(conversation);
    const newCard = draftCard(conversation, { body: { draft: "New login draft", todo_id: "todo-2" } });
    const oldFiled = draftCard(conversation, { body: { ...oldCard.body, filed_at: "2026-12-14T00:02:00Z" } });
    receiveFeedItems([oldCard]);

    const oldFeedStarted = defer<void>();
    const oldFeedResponse = defer<Response>();
    let feedCalls = 0;

    vi.stubGlobal("fetch", vi.fn((input: string | URL | Request) => {
      const url = requestUrl(input);
      if (url.endsWith(`/inbox/${oldCard.ref}`)) {
        return Promise.resolve(Response.json({ id: oldCard.ref, manager: BUILTIN_MANAGER }));
      }
      if (url.endsWith(`/inbox/${oldCard.ref}/reply`)) {
        return Promise.resolve(Response.json(
          { code: "task_draft_dismissed", error: "Draft dismissed" },
          { status: 409 },
        ));
      }
      if (url.includes(`/assistant/conversations/${conversation}/feed`)) {
        feedCalls += 1;
        if (feedCalls === 1) {
          oldFeedStarted.resolve();
          return oldFeedResponse.promise;
        }
        return Promise.resolve(Response.json({ items: [newCard], next_cursor: "" }));
      }
      return Promise.resolve(Response.json({}));
    }));

    const sending = sendMessage(oldCard, "Old login draft");
    await oldFeedStarted.promise;

    setPairedToken("login-2");
    expect(getFeedState().feeds[conversation]).toBeUndefined();
    await loadFeed(conversation);
    expect(getFeedState().feeds[conversation]).toEqual([newCard]);

    oldFeedResponse.resolve(Response.json({ items: [oldFiled], next_cursor: "" }));
    await expect(sending).resolves.toBeUndefined();
    expect(feedCalls).toBe(2);
    expect(getFeedState().feeds[conversation]).toEqual([newCard]);
    expect(getFeedState().busy).toEqual({});
  });

  it("silently finishes dismissMessage when credentials switch during itemless 409 feed re-read", async () => {
    const conversation = "dismiss-409-relogin";
    roster(conversation);
    const oldCard = draftCard(conversation);
    const newCard = draftCard(conversation, { body: { draft: "New login draft", todo_id: "todo-2" } });
    const oldFiled = draftCard(conversation, { body: { ...oldCard.body, filed_at: "2026-12-14T00:02:00Z" } });
    receiveFeedItems([oldCard]);

    const oldFeedStarted = defer<void>();
    const oldFeedResponse = defer<Response>();
    let feedCalls = 0;

    vi.stubGlobal("fetch", vi.fn((input: string | URL | Request) => {
      const url = requestUrl(input);
      if (url.endsWith(`/assistant/feed/${oldCard.id}/dismiss`)) {
        return Promise.resolve(Response.json(
          { code: "task_draft_stale", error: "Draft changed" },
          { status: 409 },
        ));
      }
      if (url.includes(`/assistant/conversations/${conversation}/feed`)) {
        feedCalls += 1;
        if (feedCalls === 1) {
          oldFeedStarted.resolve();
          return oldFeedResponse.promise;
        }
        return Promise.resolve(Response.json({ items: [newCard], next_cursor: "" }));
      }
      return Promise.resolve(Response.json({}));
    }));

    const dismissing = dismissMessage(oldCard);
    await oldFeedStarted.promise;

    setPairedToken("login-2");
    expect(getFeedState().feeds[conversation]).toBeUndefined();
    await loadFeed(conversation);
    expect(getFeedState().feeds[conversation]).toEqual([newCard]);

    oldFeedResponse.resolve(Response.json({ items: [oldFiled], next_cursor: "" }));
    await expect(dismissing).resolves.toBeUndefined();
    expect(feedCalls).toBe(2);
    expect(getFeedState().feeds[conversation]).toEqual([newCard]);
    expect(getFeedState().busy).toEqual({});
  });

  it("silently finishes undoDismissMessage when credentials switch during itemless 409 feed re-read", async () => {
    const conversation = "undo-409-relogin";
    roster(conversation);
    const oldCard = draftCard(conversation, {
      body: { draft: "Old login draft", todo_id: "todo-1", dismissed_at: "2026-12-14T00:01:30Z", dismissal_id: "receipt-1" },
    });
    const newCard = draftCard(conversation, { body: { draft: "New login draft", todo_id: "todo-2" } });
    const oldFiled = draftCard(conversation, { body: { ...oldCard.body, filed_at: "2026-12-14T00:02:00Z" } });
    receiveFeedItems([oldCard]);

    const oldFeedStarted = defer<void>();
    const oldFeedResponse = defer<Response>();
    let feedCalls = 0;

    vi.stubGlobal("fetch", vi.fn((input: string | URL | Request) => {
      const url = requestUrl(input);
      if (url.endsWith(`/assistant/feed/${oldCard.id}/undo-dismiss`)) {
        return Promise.resolve(Response.json(
          { code: "task_draft_stale", error: "Draft changed" },
          { status: 409 },
        ));
      }
      if (url.includes(`/assistant/conversations/${conversation}/feed`)) {
        feedCalls += 1;
        if (feedCalls === 1) {
          oldFeedStarted.resolve();
          return oldFeedResponse.promise;
        }
        return Promise.resolve(Response.json({ items: [newCard], next_cursor: "" }));
      }
      return Promise.resolve(Response.json({}));
    }));

    const undoing = undoDismissMessage(oldCard, "receipt-1");
    await oldFeedStarted.promise;

    setPairedToken("login-2");
    expect(getFeedState().feeds[conversation]).toBeUndefined();
    await loadFeed(conversation);
    expect(getFeedState().feeds[conversation]).toEqual([newCard]);

    oldFeedResponse.resolve(Response.json({ items: [oldFiled], next_cursor: "" }));
    await expect(undoing).resolves.toBe(false);
    expect(feedCalls).toBe(2);
    expect(getFeedState().feeds[conversation]).toEqual([newCard]);
    expect(getFeedState().busy).toEqual({});
  });
});
