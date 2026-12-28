// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { getState, reset } from "../../lib/store";
import type { TodoAsk } from "../../lib/todos";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../../lib/ui-placements-wire";
import { CONVERSATION_DECISION_REPLY_IMAGES, CONVERSATION_TASK_TRAY_REGION } from "./conversation-task-tray-placements";
import { DecisionReply, type ReplyTodo } from "./DecisionReply";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const hoisted = vi.hoisted(() => ({
  placements: undefined as PublicPlacements | undefined,
  fitResult: { mime: "image/png", data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==" } as { mime: string; data: string } | null,
  fitDelay: null as Promise<{ mime: string; data: string } | null> | null,
}));

vi.mock("../../lib/ui-placements-client", async (orig) => {
  const actual = await orig<typeof import("../../lib/ui-placements-client")>();
  return { ...actual, usePublicUIPlacements: () => hoisted.placements };
});

vi.mock("../../lib/image-scale", () => ({
  fitPicture: vi.fn(() => hoisted.fitDelay ?? Promise.resolve(hoisted.fitResult)),
}));

const AT = "2026-12-28T08:00:00Z";
const ASK: TodoAsk = {
  outcome: "decide",
  verdict: "Needs your decision: pick layout",
  question: "Use compact or spacious header?",
  asked_at: AT,
  options: [
    { label: "Compact", leads_to: "less padding" },
    { label: "Spacious", leads_to: "keep padding" },
  ],
};

function makeTodo(overrides: Partial<ReplyTodo> = {}): ReplyTodo {
  return { id: "todo-img-1", title: "Header layout", origin: "conv-main", ...overrides };
}

function makeFile(name: string, type = "image/png"): File {
  return new File([new Uint8Array([137, 80, 78, 71])], name, { type });
}

function placementsWithButton(): PublicPlacements {
  const baseline = {
    scope: uIPlacementScope("global"),
    region_id: uIPlacementRegionID(CONVERSATION_TASK_TRAY_REGION),
    entries: [{
      id: uIPlacementID(CONVERSATION_DECISION_REPLY_IMAGES),
      visibility: "hidden" as const,
      binding: { hosts: ["web"] },
    }],
  };
  const overrides = (["web:regular", "web:compact"] as const).map((scope) => ({
    scope: uIPlacementScope(scope),
    region_id: uIPlacementRegionID(CONVERSATION_TASK_TRAY_REGION),
    entries: [{
      id: uIPlacementID(CONVERSATION_DECISION_REPLY_IMAGES),
      visibility: "pinned" as const,
      binding: { hosts: ["web"] },
    }],
  }));
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "hub-1", manager_id: uIPlacementManagerID("default") },
      revision: uIPlacementRevision("rev-1"),
      baseline: [baseline],
      overrides,
    },
    recommendation: { digest: "d1", baseline: [baseline] },
  };
}

let host: HTMLDivElement;
let root: Root;
let revoked: string[];
let urlSeq = 0;

beforeEach(() => {
  reset();
  hoisted.placements = undefined;
  hoisted.fitDelay = null;
  hoisted.fitResult = { mime: "image/png", data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==" };
  revoked = [];
  urlSeq = 0;
  vi.spyOn(URL, "createObjectURL").mockImplementation(() => `blob:test-${++urlSeq}`);
  vi.spyOn(URL, "revokeObjectURL").mockImplementation((u: string) => { revoked.push(u); });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const flush = () => act(async () => {
  await vi.dynamicImportSettled();
  for (let i = 0; i < 6; i++) await Promise.resolve();
});

function setTextarea(el: HTMLTextAreaElement, value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("DecisionReply image attachments", () => {
  it("gates attach button on decision_reply_images feature and core/conversation.decision-reply-images placement", async () => {
    // Neither feature nor placement: button hidden, paste ignored.
    act(() => root.render(<DecisionReply id="dr-1" todo={makeTodo()} ask={ASK} target={{ askId: `todo:decision@${AT}` }} />));
    expect(host.querySelector("[data-decision-reply-attach]")).toBeNull();

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    const pasteIgnored = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
    Object.defineProperty(pasteIgnored, "clipboardData", { value: { files: [makeFile("a.png")], items: [] } });
    act(() => { textarea.dispatchEvent(pasteIgnored); });
    expect(pasteIgnored.defaultPrevented).toBe(false);
    expect(host.querySelector("[data-decision-reply-attachments]")).toBeNull();

    // Feature enabled, placement default-hidden: button stays hidden (zero UI drift), but paste works!
    getState().features = ["decision_reply_images"];
    act(() => root.render(<DecisionReply id="dr-1" todo={makeTodo()} ask={ASK} target={{ askId: `todo:decision@${AT}` }} />));
    expect(host.querySelector("[data-decision-reply-attach]")).toBeNull();

    const pasteAllowed = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
    Object.defineProperty(pasteAllowed, "clipboardData", { value: { files: [makeFile("pasted.png")], items: [] } });
    await act(async () => { textarea.dispatchEvent(pasteAllowed); });
    await flush();
    expect(pasteAllowed.defaultPrevented).toBe(true);
    expect(host.querySelectorAll("[data-attachment-id]")).toHaveLength(1);

    // Placement explicitly pinned: attach button renders with data-ui-placement.
    hoisted.placements = placementsWithButton();
    act(() => root.render(<DecisionReply id="dr-1" todo={makeTodo()} ask={ASK} target={{ askId: `todo:decision@${AT}` }} />));
    expect(host.querySelector("[data-decision-reply-attach]")?.getAttribute("data-ui-placement")).toBe(CONVERSATION_DECISION_REPLY_IMAGES);
  });

  it("supports file picker, remove, image-only send via asks route, and revokes blob URLs on remove and round switch", async () => {
    const requests: { url: string; body: Record<string, unknown> }[] = [];
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        requests.push({ url, body: JSON.parse(String(init.body)) });
        return Promise.resolve(new Response(JSON.stringify({ delivered: "sent" }), { headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } }));
    }));

    getState().features = ["decision_reply_images"];
    hoisted.placements = placementsWithButton();
    const onAnswered = vi.fn();
    act(() => root.render(
      <DecisionReply id="dr-2" todo={makeTodo()} ask={ASK} target={{ askId: `todo:decision@${AT}` }} onAnswered={onAnswered} />,
    ));

    const input = host.querySelector<HTMLInputElement>("[data-decision-reply-file-input]")!;
    Object.defineProperty(input, "files", { configurable: true, value: [makeFile("shot1.png"), makeFile("shot2.png")] });
    await act(async () => { input.dispatchEvent(new Event("change", { bubbles: true })); });
    await flush();
    expect(host.querySelectorAll("[data-attachment-id]")).toHaveLength(2);

    // Remove the first thumbnail and verify its object URL is revoked.
    const removeButtons = host.querySelectorAll<HTMLButtonElement>("[data-attachment-id] button");
    expect(removeButtons.length).toBeGreaterThanOrEqual(2);
    act(() => removeButtons[0].click());
    expect(host.querySelectorAll("[data-attachment-id]")).toHaveLength(1);
    expect(revoked).toContain("blob:test-1");

    // Submit image-only (no text typed).
    const submitBtn = host.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    expect(submitBtn.disabled).toBe(false);
    await act(async () => { submitBtn.click(); });
    await flush();

    expect(requests).toHaveLength(1);
    expect(requests[0].url).toContain("/asks/");
    expect(requests[0].body.text).toBeUndefined();
    expect(requests[0].body.images).toEqual([
      { mime: "image/png", data: hoisted.fitResult!.data, name: "shot2.png" },
    ]);
    expect(onAnswered).toHaveBeenCalledTimes(1);
    expect(host.querySelector("[data-decision-done]")?.textContent).toBe(t("assistant-decisionrow.answer_recorded"));
  });

  it("supports drag-and-drop, text+image send via conversation route, and retains draft+images on failure", async () => {
    const requests: { url: string; body: Record<string, unknown> }[] = [];
    let failFirst = true;
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        requests.push({ url, body: JSON.parse(String(init.body)) });
        if (failFirst) {
          failFirst = false;
          return Promise.resolve(new Response(JSON.stringify({ error: "image rejected" }), {
            status: 400,
            headers: { "Content-Type": "application/json" },
          }));
        }
        return Promise.resolve(new Response(JSON.stringify({ item: { id: "it-1" } }), { headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } }));
    }));

    getState().features = ["decision_reply_images"];
    act(() => root.render(
      <DecisionReply id="dr-3" todo={makeTodo()} ask={ASK} target={{ conversation: "conv-main" }} />,
    ));
    await vi.dynamicImportSettled();

    const form = host.querySelector<HTMLFormElement>("[data-decision-reply]")!;
    const dropEv = new Event("drop", { bubbles: true, cancelable: true }) as DragEvent;
    Object.defineProperty(dropEv, "dataTransfer", { value: { files: [makeFile("mock.png")], types: ["Files"] } });
    await act(async () => { form.dispatchEvent(dropEv); });
    await flush();

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Use this spacing");

    // First submit fails (400): text and thumbnail must remain intact.
    await act(async () => { host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click(); });
    await flush();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("image rejected");
    expect(textarea.value).toBe("Use this spacing");
    expect(host.querySelectorAll("[data-attachment-id]")).toHaveLength(1);

    // Retry succeeds via conversation route with both text and images.
    await act(async () => { host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click(); });
    await flush();
    expect(requests).toHaveLength(2);
    expect(requests[1].url).toContain("/assistant/conversations/conv-main/route");
    expect(requests[1].body).toMatchObject({
      todo_id: "todo-img-1",
      asked_at: AT,
      text: "Use this spacing",
      images: [{ mime: "image/png", data: hoisted.fitResult!.data, name: "mock.png" }],
    });
    expect(host.querySelector("[data-decision-done]")).not.toBeNull();
  });

  it("blocks send while images are preparing and cleans up object URLs on round change", async () => {
    let finishFit!: (val: { mime: string; data: string } | null) => void;
    hoisted.fitDelay = new Promise((resolve) => { finishFit = resolve; });
    getState().features = ["decision_reply_images"];
    act(() => root.render(
      <DecisionReply id="dr-4" todo={makeTodo()} ask={ASK} target={{ askId: `todo:decision@${AT}` }} />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Wait for image");
    const pasteEv = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
    Object.defineProperty(pasteEv, "clipboardData", { value: { files: [makeFile("slow.png")], items: [] } });
    act(() => { textarea.dispatchEvent(pasteEv); });
    await flush();

    // While preparing, tile renders with data-preparing and submit is disabled.
    expect(host.querySelector("[data-preparing]")).not.toBeNull();
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);

    // Switching ask round revokes pending object URL and resets state.
    act(() => root.render(
      <DecisionReply id="dr-4" todo={makeTodo()} ask={{ ...ASK, asked_at: "2026-12-28T09:00:00Z" }} target={{ askId: "todo:decision@2026-12-28T09:00:00Z" }} />,
    ));
    expect(revoked).toContain("blob:test-1");
    expect(host.querySelector("[data-decision-reply-attachments]")).toBeNull();

    // Late resolution from previous round is safely ignored.
    finishFit({ mime: "image/png", data: "AAAA" });
    await flush();
    expect(host.querySelector("[data-decision-reply-attachments]")).toBeNull();
  });

  it("blocks Enter/Submit synchronously before the lazy image helper resolves and recovers if fit throws", async () => {
    const posts: string[] = [];
    vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        posts.push(String(url));
        return Promise.resolve(new Response(JSON.stringify({ delivered: "sent" }), { headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } }));
    }));
    let rejectFit!: (err: unknown) => void;
    hoisted.fitDelay = new Promise((_resolve, reject) => { rejectFit = reject; });
    getState().features = ["decision_reply_images"];

    act(() => root.render(
      <DecisionReply id="dr-race" todo={makeTodo()} ask={ASK} target={{ askId: `todo:decision@${AT}` }} />,
    ));

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Check attached screenshot");

    // Paste an image and press Enter immediately in the same tick before async helpers settle.
    const pasteEv = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
    Object.defineProperty(pasteEv, "clipboardData", { value: { files: [makeFile("race.png")], items: [] } });
    act(() => {
      textarea.dispatchEvent(pasteEv);
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    expect(posts).toHaveLength(0);
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(true);

    // If fitPicture throws unexpectedly, the preparing tile is cleaned up and submit is re-enabled.
    rejectFit(new Error("canvas decode failed"));
    await flush();
    expect(host.querySelector("[data-preparing]")).toBeNull();
    expect(host.querySelectorAll("[data-attachment-id]")).toHaveLength(0);
    expect(host.querySelector('[role="alert"]')?.textContent).toBe(t("assistant-decisionrow.reply_images_invalid"));
    expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')!.disabled).toBe(false);
  });

  it("keeps draft and attached images intact on non-ask_stale 409 route conflict", async () => {
    vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
      if (init?.method === "POST") {
        return Promise.resolve(new Response(JSON.stringify({ code: "conflict", delivered: "none", error: "Temporary route conflict" }), {
          status: 409,
          headers: { "Content-Type": "application/json" },
        }));
      }
      return Promise.resolve(new Response(JSON.stringify({ todos: [] }), { headers: { "Content-Type": "application/json" } }));
    }));

    getState().features = ["decision_reply_images"];
    const onAnswered = vi.fn();
    act(() => root.render(
      <DecisionReply id="dr-409" todo={makeTodo()} ask={ASK} target={{ conversation: "conv-main" }} onAnswered={onAnswered} />,
    ));
    await vi.dynamicImportSettled();

    const textarea = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    setTextarea(textarea, "Do not discard me");
    const pasteEv = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
    Object.defineProperty(pasteEv, "clipboardData", { value: { files: [makeFile("keep.png")], items: [] } });
    await act(async () => { textarea.dispatchEvent(pasteEv); });
    await flush();

    await act(async () => { host.querySelector<HTMLButtonElement>('button[type="submit"]')!.click(); });
    await flush();

    expect(onAnswered).not.toHaveBeenCalled();
    expect(host.querySelector("[data-decision-done]")).toBeNull();
    expect(textarea.value).toBe("Do not discard me");
    expect(host.querySelectorAll("[data-attachment-id]")).toHaveLength(1);
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Temporary route conflict");
  });
});
