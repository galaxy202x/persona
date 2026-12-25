// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, credentialOwner } from "./api";
import { cardFiled, currentCard, getFeedState, type FeedItem } from "./feed";
import { dismissMessage, undoDismissMessage } from "./feed-actions";
import { noteConversation, resetManagerChoice } from "./manager-choice";
import { reset } from "./store";

const conversation = "demo-dismiss-conversation";
const cardAt = "2026-12-25T05:00:00.000Z";
const filedAt = "2026-12-25T05:36:20.000Z";

function messageCard(extra: Record<string, unknown> = {}): FeedItem {
  return {
    id: "feed-draft-1",
    conversation,
    at: cardAt,
    kind: "message",
    ref: "inbox-item-1",
    body: { todo_id: "todo-1", draft: "Original draft", ...extra },
  };
}

const jsonResp = (status: number, body: unknown) => ({
  ok: status >= 200 && status < 300,
  status,
  headers: new Headers(),
  text: async () => JSON.stringify(body),
});

beforeEach(() => {
  reset();
  resetManagerChoice();
  localStorage.setItem("persona.token", "demo");
  credentialOwner();
  Object.assign(getFeedState(), { feeds: {}, later: {}, busy: {} });
  noteConversation(conversation, "demo-mgr");
});

afterEach(() => {
  vi.unstubAllGlobals();
  resetManagerChoice();
});

describe("dismissMessage 409 task_draft_stale reconciliation", () => {
  it("applies inline 409 filed item and settles silently without throwing", async () => {
    const initial = messageCard();
    const filed = messageCard({ filed_at: filedAt });
    Object.assign(getFeedState(), { feeds: { [conversation]: [initial] } });

    vi.stubGlobal("fetch", vi.fn(async () => jsonResp(409, {
      code: "task_draft_stale",
      error: "Draft changed",
      item: filed,
    })));

    const receipt = await dismissMessage(initial);
    expect(receipt).toBeUndefined();
    expect(cardFiled(currentCard(initial))?.at).toBe(filedAt);
    expect(getFeedState().busy[initial.id]).toBeFalsy();
  });

  it("updates local draft and still throws 409 when the card remains open with a newer draft", async () => {
    const initial = messageCard();
    const updated = messageCard({ draft: "Updated draft" });
    Object.assign(getFeedState(), { feeds: { [conversation]: [initial] } });

    vi.stubGlobal("fetch", vi.fn(async () => jsonResp(409, {
      code: "task_draft_stale",
      error: "Draft changed",
      item: updated,
    })));

    await expect(dismissMessage(initial)).rejects.toBeInstanceOf(ApiError);
    expect((currentCard(initial).body as Record<string, unknown>)?.draft).toBe("Updated draft");
    expect(cardFiled(currentCard(initial))).toBeUndefined();
  });

  it("falls back to targeted paginated feed read from before card.at on older hubs omitting 409 item", async () => {
    const initial = messageCard();
    const filed = messageCard({ filed_at: filedAt });
    Object.assign(getFeedState(), { feeds: { [conversation]: [initial] } });

    const requests: URL[] = [];
    vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
      const u = new URL(url, "http://example.test");
      requests.push(u);
      if (init?.method === "POST") {
        return jsonResp(409, { code: "task_draft_stale", error: "Draft changed" });
      }
      return jsonResp(200, { items: [filed], next_cursor: "" });
    }));

    const receipt = await dismissMessage(initial);
    expect(receipt).toBeUndefined();
    expect(requests).toHaveLength(2);
    expect(requests[1].pathname).toBe(`/api/v1/assistant/conversations/${conversation}/feed`);
    expect(requests[1].searchParams.get("paginate")).toBe("1");
    expect(requests[1].searchParams.get("since")).toBe(new Date(Date.parse(cardAt) - 1000).toISOString());
    expect(cardFiled(currentCard(initial))?.at).toBe(filedAt);
  });

  it("reconciles inline 409 item on undoDismissMessage before rethrowing", async () => {
    const dismissed = messageCard({ dismissed_at: cardAt, dismissal_id: "dec-1" });
    const filed = messageCard({ filed_at: filedAt });
    Object.assign(getFeedState(), { feeds: { [conversation]: [dismissed] } });

    vi.stubGlobal("fetch", vi.fn(async () => jsonResp(409, {
      code: "task_draft_stale",
      error: "Draft changed",
      item: filed,
    })));

    await expect(undoDismissMessage(dismissed, "dec-1")).rejects.toBeInstanceOf(ApiError);
    expect(cardFiled(currentCard(dismissed))?.at).toBe(filedAt);
  });
});
