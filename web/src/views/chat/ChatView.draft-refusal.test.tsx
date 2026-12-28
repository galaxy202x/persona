// @vitest-environment jsdom
// A send refused because the computer's input box holds unsent text (409 `input_draft`, #6409): the composer emptied
// at the send and the words wait in the chat as a failed bubble, so "Clear and send" retries that bubble and never
// leaves the same words in the web box, where Enter would send them twice. What was typed while the dialog was open
// stays in the box, and a retry that fails again keeps the words in the failed bubble.
import { pinDraftPreview } from "../../test/composer-placements";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import { setQuotes } from "../../lib/drafts";
import { storedValue } from "../../lib/compatibility";
import { outboxEntry } from "../../lib/outbox";

const viewport = vi.hoisted(() => {
  const viewport = { narrow: false, fine: false };
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    get matches() { return query.includes("fine") ? viewport.fine : viewport.narrow && query.includes("max-width"); },
    addEventListener() {}, removeEventListener() {},
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return viewport;
});

const captured = vi.hoisted(() => ({
  session: { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session,
}));
// one transcript object for every render, as the hook keeps one
const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "" }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) => select({ ...store.getState(), sessions: { hub: [captured.session] } }),
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "c1" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView } = await import("../shell/chat/ChatView");
const { useCardKeys } = await import("./Interactions");
const { useShortcuts } = await import("../../lib/use-shortcuts");
const { currentPlatform } = await import("../../lib/shortcuts");
const { t } = await import("../../i18n");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const DRAFT_KEY = "draft:hub/c1";
const TERMINAL_DRAFT = "half-typed at the computer";

let host: HTMLDivElement;
let root: Root;
let fetcher: ReturnType<typeof vi.fn>;
const flush = async () => {
  for (let i = 0; i < 4; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const box = () => host.querySelector<HTMLTextAreaElement>("textarea")!;
const typeInto = (text: string) =>
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(box(), text);
    box().dispatchEvent(new Event("input", { bubbles: true }));
  });
const sendButton = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!;
const pressEnter = () => act(() => void box().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })));
// open, not still leaving: a closing dialog keeps its body for the exit animation
const openDialog = () => document.body.querySelector<HTMLElement>('[role="dialog"][aria-modal="true"]');
const dialogOpen = () => openDialog() !== null;
const buttonIn = (scope: ParentNode | null, label: string) => [...(scope?.querySelectorAll<HTMLButtonElement>("button") ?? [])].find((b) => b.textContent === label);
// the dialog's button; the failed bubble in the chat offers its own (OutboxBubbles)
const clearAndSend = () => buttonIn(openDialog(), t("chat-chatview.clear_and_send"));
const bubbleClearAndSend = () => buttonIn(host, t("chat-outboxbubbles.clear_and_send"));
const posts = () => fetcher.mock.calls.filter(([url]) => String(url).endsWith("/sessions/hub/c1/messages")).map(([, init]) => JSON.parse(String((init as RequestInit).body)));
// past the composer's 250 ms debounce that saves what is typed
const saved = () => act(async () => { await new Promise((r) => setTimeout(r, 300)); });

const refused = () =>
  new Response(JSON.stringify({ error: "There is a draft in the terminal.", code: "input_draft", delivered: "none", draft: TERMINAL_DRAFT, clearable: TERMINAL_DRAFT }), { status: 409, headers: { "Content-Type": "application/json" } });
const ok = () => new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } });

/** The hub's answers to the conversation's sends, in order; anything else answers `{}`. */
const answering = (...replies: (() => Response)[]) =>
  fetcher.mockImplementation(async (url) => {
    if (String(url).endsWith("/sessions/hub/c1/messages")) return (replies.shift() ?? ok)();
    return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
  });

/** Types `text`, sends it, and waits for the refusal's dialog. */
const sendRefused = async (text: string) => {
  act(() => root.render(<ChatView mid="hub" sid="c1" />));
  await flush();
  typeInto(text);
  act(() => sendButton().click());
  await flush();
  expect(posts()).toHaveLength(1);
  expect(dialogOpen()).toBe(true);
  expect(clearAndSend()).toBeDefined();
};

beforeEach(() => {
  localStorage.clear();
  setQuotes("hub/c1", []);
  captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle", agent: "claude" } as Session;
  transcript.items = [];
  fetcher = vi.fn();
  vi.stubGlobal("fetch", fetcher);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  viewport.narrow = viewport.fine = false;
  vi.unstubAllGlobals();
});

it.each(["disconnected", "terminal-ready"] as const)(
  "keeps an active draft and IME selection across %s without changing send permissions",
  async (change) => {
    answering();
    const render = async (offline?: string) => {
      await act(async () => root.render(<ChatView mid="hub" sid="c1" inPage offline={offline} />));
      await flush();
    };
    const writable = captured.session;
    await render();
    const field = box();
    act(() => field.focus());
    typeInto("a draft");
    field.setSelectionRange(2, 4);
    act(() => { field.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })); });

    const disconnected = change === "disconnected";
    const terminalReady = change === "terminal-ready";
    if (terminalReady) {
      captured.session = { ...writable, capabilities: { read: true, send: true, terminal: true } };
    }
    await render(disconnected ? "Offline" : undefined);
    expect(box()).toBe(field);
    expect(document.activeElement).toBe(field);
    expect(field.disabled).toBe(false);
    expect([field.selectionStart, field.selectionEnd]).toEqual([2, 4]);
    typeInto("a longer draft");
    act(() => { field.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true })); });
    expect(sendButton().disabled).toBe(!terminalReady);
    await saved(); // Past the IME tail, the keyboard shortcut must still respect send capability.
    expect(storedValue(DRAFT_KEY)).toBe("a longer draft");
    if (!terminalReady) act(() => { field.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true })); });
    await flush();
    expect(posts()).toHaveLength(0);

    captured.session = writable;
    await render();
    expect(document.activeElement).toBe(field);
    expect(field.value).toBe("a longer draft");
    expect(sendButton().disabled).toBe(false);
  },
);

// A stopped Agent that can be resumed keeps the composer, and its next message resumes it (#40706); one that cannot gets
// the read-only footer. The draft survives both.
it.each([false, true])("keeps the saved draft while the Agent is stopped and on recovery (resumable %s)", async (terminal) => {
  answering();
  const writable = captured.session;
  const render = async () => {
    await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
  };
  await render();
  act(() => box().focus());
  typeInto("keep this draft");
  captured.session = { ...writable, status: "offline", state: "offline", capabilities: { read: true, send: false, terminal } };
  await render();
  await flush();
  if (terminal) {
    expect(box().value).toBe("keep this draft");
    await saved(); // the composer is still open, so the draft is stored by its own timer, not by closing
  } else expect(box()).toBeNull();
  expect(storedValue(DRAFT_KEY)).toBe("keep this draft");
  captured.session = writable;
  await render();
  expect(box().value).toBe("keep this draft");
  expect(posts()).toHaveLength(0);
});

describe("Markdown drafts in Assistant conversations", () => {
  beforeEach(() => { pinDraftPreview(); });
  const preview = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composeroverlays.message_preview")}"]`);
  const pane = () => host.querySelector<HTMLElement>(`[role="region"][aria-label="${t("chat-composeroverlays.message_preview")}"]`);

  it("returns to the selected draft after a waiting card loses its focused answer", async () => {
    const { getState } = await import("../../lib/store");
    const state = getState();
    const previous = state.interactions;
    viewport.fine = true;
    answering(ok);
    Object.assign(captured.session, { assistant: true, status: "working", state: "needs_you" });
    state.interactions = [{
      id: "ix_draft", machine_id: "hub", session_id: "c1", kind: "question", tool_name: "AskUserQuestion",
      questions: [{ header: "Review", question: "Which version?", options: [{ label: "First version" }] }],
      created_at: "2020-01-01T00:00:00Z",
    } as (typeof previous)[number]];
    const show = () => root.render(<ChatView mid="hub" sid="c1" assistant />);
    try {
      await act(async () => show());
      const field = host.querySelector<HTMLTextAreaElement>("textarea[data-composer-input]")!;
      typeInto("**selected** draft");
      field.setSelectionRange(2, 10);
      await act(async () => vi.dynamicImportSettled());
      await act(async () => preview()!.click());
      await act(async () => vi.dynamicImportSettled());
      const answer = [...host.querySelectorAll<HTMLButtonElement>("[data-pending-card] button")]
        .find((b) => b.textContent?.includes("First version"))!;
      act(() => answer.focus());
      expect(document.activeElement).toBe(answer);
      act(() => answer.click());
      state.interactions = [];
      await act(async () => show());
      await flush();
      expect(pane()).toBeNull();
      expect(document.activeElement).toBe(field);
      expect([field.selectionStart, field.selectionEnd]).toEqual([2, 10]);
      expect(field.value).toBe("**selected** draft");
      expect(posts()).toHaveLength(0);
    } finally {
      state.interactions = previous;
    }
  });

  it.each(["Mod+I", "card Escape", "Mod+I after collapse"])("returns from a focused preview to its editor on %s", async (command) => {
    function Shell() {
      useShortcuts({ route: { name: "split" }, narrow: false, toggleDrawer: vi.fn() });
      const card = useCardKeys();
      return (
        <main>
          <div data-split-pane><div contentEditable data-composer-input="" /></div>
          <div data-split-pane data-focused="true">
            <div {...card.root} />
            <ChatView mid="hub" sid="c1" assistant />
          </div>
        </main>
      );
    }
    const collapse = command === "Mod+I after collapse";
    viewport.narrow = collapse;
    transcript.items = [{ id: "first", seq: 1, role: "assistant", kind: "text", text: "Hello" }];
    answering(ok);
    await act(async () => root.render(<Shell />));
    if (collapse) act(() => host.querySelector<HTMLButtonElement>("[data-composer-collapsed-bar]")!.click());
    const field = box();
    const source = "# Weekend";
    typeInto(source);
    field.setSelectionRange(2, 6);
    await act(async () => vi.dynamicImportSettled());
    await act(async () => preview()!.click());
    const region = pane()!;
    expect(document.activeElement).toBe(region);
    // jsdom has no layout. Both panes are visible, only one holds this conversation.
    const rects = [new DOMRect(0, 0, 100, 32)] as unknown as DOMRectList;
    host.querySelector<HTMLElement>("[data-split-pane] [contenteditable]")!.getClientRects = () => rects;
    if (collapse) act(() => host.querySelector<HTMLButtonElement>("[data-composer-collapse-btn]")!.click());
    else region.getClientRects = () => rects;
    const card = host.querySelector<HTMLElement>("[data-card-keys]")!;
    if (command === "card Escape") act(() => card.focus());
    const mac = currentPlatform() === "mac";
    const key = new KeyboardEvent("keydown", {
      bubbles: true, cancelable: true,
      ...(command === "card Escape" ? { key: "Escape" } : { key: "i", metaKey: mac, ctrlKey: !mac }),
    });
    act(() => void document.activeElement!.dispatchEvent(key));
    expect(key.defaultPrevented).toBe(true);
    if (collapse) await act(async () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve())));
    expect(pane()).toBeNull();
    expect(document.activeElement).toBe(field);
    expect([field.selectionStart, field.selectionEnd]).toEqual([2, 6]);
    expect(field.value).toBe(source);
    expect(posts()).toHaveLength(0);
  });

  it.each([["preview", "q"], ["link", "q"], ["preview", "1"], ["link", "1"]])("focuses the editor during printable keydown from the %s (%s)", async (from, character) => {
    viewport.fine = true;
    answering(ok);
    await act(async () => root.render(
      <>
        <div data-split-pane><button>Other pane</button></div>
        <div data-split-pane data-focused="true"><ChatView mid="hub" sid="c1" assistant /></div>
      </>,
    ));
    const field = box();
    const source = "A [walk](https://example.com)";
    typeInto(source);
    field.setSelectionRange(3, 3);
    await act(async () => vi.dynamicImportSettled());
    await act(async () => preview()!.click());
    await act(async () => vi.dynamicImportSettled());
    const target = from === "link" ? pane()!.querySelector("a")! : pane()!;
    act(() => target.focus());
    expect(document.activeElement).toBe(target);
    const key = (init: KeyboardEventInit = {}) => new KeyboardEvent("keydown", { key: character, bubbles: true, cancelable: true, ...init });
    if (from === "preview") act(() => {
      host.querySelector("button")!.dispatchEvent(key());
      target.dispatchEvent(key({ isComposing: true }));
      target.dispatchEvent(key({ keyCode: 229 }));
      target.dispatchEvent(key({ ctrlKey: true }));
    });
    expect(document.activeElement).toBe(target);
    const event = key();
    // jsdom doesn't insert text. The browser needs the editor focused before the key's default action.
    act(() => {
      target.dispatchEvent(event);
      expect(document.activeElement === field).toBe(true);
    });
    expect(event.defaultPrevented).toBe(false);
    expect(pane()).toBeNull();
    expect(field.value).toBe(source);
    expect([field.selectionStart, field.selectionEnd]).toEqual([3, 3]);
    expect(posts()).toHaveLength(0);
  });

  it("returns to editing and sends the original Markdown once on Enter", async () => {
    viewport.fine = true;
    answering(ok);
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    const source = "    Notes\n\n# Weekend\n\n**Park**  \nLunch\n";
    typeInto(source);
    await act(async () => vi.dynamicImportSettled());
    await act(async () => preview()!.click());
    await act(async () => vi.dynamicImportSettled());
    expect(pane()?.querySelector("strong")?.textContent).toBe("Park");
    expect(posts()).toHaveLength(0);
    act(() => void pane()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(document.activeElement).toBe(box());
    expect(box().value).toBe(source);
    pressEnter();
    await flush();
    expect(posts().map((post) => post.text)).toEqual([source]);
    expect(preview()).toBeNull();
  });

  it("shares one bounded field with the preview and sends directly from a narrow chat", async () => {
    viewport.narrow = true;
    answering(ok);
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    const area = box();
    const source = "# Weekend\n\n" + "- **Park**\n".repeat(12);
    typeInto(source);
    await act(async () => vi.dynamicImportSettled());
    await act(async () => preview()!.click());
    await act(async () => vi.dynamicImportSettled());
    const body = pane()!;
    expect(area).toBe(box());
    expect(area.style.display).toBe("none");
    expect(body.parentElement).toBe(area.parentElement);
    const surface = body.closest<HTMLElement>("[data-composer-surface]")!;
    expect(surface.style.maxHeight).toContain("--dock-max");
    expect(surface.contains(sendButton())).toBe(true);
    expect(sendButton().disabled).toBe(false);
    act(() => sendButton().click());
    await flush();
    expect(posts().map((post) => post.text)).toEqual([source]);
    expect(pane()).toBeNull();
    expect(box().style.display).toBe("");
    expect(box().value).toBe("");
    expect(document.activeElement).not.toBe(area);
  });

  it("keeps a wide chat preview within the dock when pasted chips wrap across rows", async () => {
    viewport.fine = true;
    answering(ok);
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant />));
    const blocks = Array.from({ length: 36 }, (_, i) => `# Part ${i + 1}\n\n` + "- Plan a walk\n".repeat(15));
    act(() => {
      for (const text of blocks) {
        const paste = new Event("paste", { bubbles: true, cancelable: true });
        Object.defineProperty(paste, "clipboardData", { value: { getData: () => text } });
        box().dispatchEvent(paste);
      }
    });
    await act(async () => vi.dynamicImportSettled());
    await act(async () => preview()!.click());
    await act(async () => vi.dynamicImportSettled());
    const surface = pane()!.closest<HTMLElement>("[data-composer-surface]")!;
    const tray = surface.querySelector<HTMLElement>("[data-composer-staged-area]")!;
    expect(tray.querySelectorAll("[data-pasted-chip]")).toHaveLength(blocks.length);
    expect(surface.style.maxHeight).toContain("--dock-max");
    const remove = tray.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composeroverlays.pasted_remove")}"]`)!;
    act(() => remove.click());
    expect(pane()!.querySelector("h1")?.textContent).toBe("Part 2");
    const field = box();
    // Browsers ignore focus on display:none fields. jsdom would accept it.
    const focus = field.focus.bind(field);
    field.focus = (options) => { if (field.style.display !== "none") focus(options); };
    act(() => sendButton().click());
    await flush();
    expect(posts().map((post) => post.text)).toEqual([blocks.slice(1).join("\n\n")]);
    expect(surface.style.maxHeight).toBe("");
    expect(document.activeElement).toBe(field);
  });

  it("closes the preview on a session switch and keeps each draft in its own conversation", async () => {
    answering();
    const show = async (sid: string) => {
      captured.session = { ...captured.session, session_id: sid, assistant: true };
      await act(async () => root.render(<ChatView mid="hub" sid={sid} />));
    };
    await show("c1");
    typeInto("# First");
    await act(async () => vi.dynamicImportSettled());
    await act(async () => preview()!.click());
    await act(async () => vi.dynamicImportSettled());
    expect(pane()?.querySelector("h1")?.textContent).toBe("First");
    await show("c2");
    expect(pane()).toBeNull();
    expect(box().value).toBe("");
    typeInto("# Second");
    expect(preview()?.getAttribute("aria-expanded")).toBe("false");
    await show("c1");
    expect(box().value).toBe("# First");
    expect(pane()).toBeNull();
    await show("c2");
    expect(box().value).toBe("# Second");
  });

  it.each([undefined, "health"])("keeps the preview out of Agent and dedicated space fields (%s)", async (space) => {
    answering();
    captured.session = { ...captured.session, space, assistant: Boolean(space) };
    await act(async () => root.render(<ChatView mid="hub" sid="c1" assistant={Boolean(space)} />));
    typeInto("**Notes**");
    expect(preview()).toBeNull();
    expect(pane()).toBeNull();
  });
});

describe("Clear and send after the computer's box refused a send (input_draft, #6409)", () => {
  it.each(["dialog", "failed bubble"])("sends once from the %s, clearing the computer's draft, and leaves the web box and its saved draft empty", async (from) => {
    answering(refused, ok);
    await sendRefused("hello");
    // the refused words wait in the chat, not in the box
    expect(box().value).toBe("");
    expect(storedValue(DRAFT_KEY)).toBeNull();
    expect(bubbleClearAndSend()).toBeDefined();

    if (from === "failed bubble") {
      // "Not now" first: the bubble's own button is what is left
      await act(async () => buttonIn(openDialog(), t("chat-chatview.not_now"))!.click());
      await flush();
      expect(dialogOpen()).toBe(false);
      await act(async () => bubbleClearAndSend()!.click());
    } else await act(async () => clearAndSend()!.click());
    await flush();
    await saved();

    const [first, retry] = posts();
    expect(posts()).toHaveLength(2);
    expect(retry.text).toBe("hello");
    expect(retry.clear_draft).toBe(TERMINAL_DRAFT);
    // the hub answered the refused one: the retry is another operation
    expect(retry.client_msg_id).not.toBe(first.client_msg_id);
    expect(outboxEntry("hub", "c1", retry.client_msg_id)?.state).toBe("sent");
    expect(dialogOpen()).toBe(false);
    expect(box().value).toBe("");
    expect(storedValue(DRAFT_KEY)).toBeNull();

    // Enter in the box now has nothing to send: no second copy
    pressEnter();
    await flush();
    expect(posts()).toHaveLength(2);
  });

  // A folded paste is one line, and the node still cannot clear it: no `clearable`, and no reason made up for it.
  it("sends the user to the computer, without calling the draft multi-line, when it cannot be cleared from here", async () => {
    const paste = "[Pasted text #1 +12 lines]";
    answering(() => new Response(JSON.stringify({ error: "There is a draft in the terminal.", code: "input_draft", delivered: "none", draft: paste }), { status: 409, headers: { "Content-Type": "application/json" } }));
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    typeInto("hello");
    act(() => sendButton().click());
    await flush();

    const dialog = openDialog();
    expect(dialog?.querySelector("pre")?.textContent).toBe(paste);
    expect(dialog?.querySelector("p")?.textContent).toBe(t("chat-chatview.draft_on_computer"));
    expect(clearAndSend()).toBeUndefined();
    expect(bubbleClearAndSend()).toBeUndefined();
  });

  it("keeps what was typed in the box while the dialog was open", async () => {
    answering(refused, ok);
    await sendRefused("hello");
    typeInto("a follow-up I am still writing");
    await saved();

    await act(async () => clearAndSend()!.click());
    await flush();
    await saved();

    expect(posts()).toHaveLength(2);
    expect(posts()[1].text).toBe("hello");
    expect(box().value).toBe("a follow-up I am still writing");
    expect(storedValue(DRAFT_KEY)).toBe("a follow-up I am still writing");
  });

  it("keeps the words when the retry fails too: a failed bubble with Retry, never put back for a second send", async () => {
    answering(refused, () => new Response(JSON.stringify({ error: "The computer is offline.", code: "machine_offline", delivered: "none" }), { status: 502, headers: { "Content-Type": "application/json" } }));
    await sendRefused("hello");

    await act(async () => clearAndSend()!.click());
    await flush();

    const retry = posts()[1];
    expect(posts()).toHaveLength(2);
    const kept = outboxEntry("hub", "c1", retry.client_msg_id);
    expect(kept?.state).toBe("failed");
    expect(kept?.text).toBe("hello");
    expect(host.textContent).toContain("hello");
    expect(box().value).toBe("");
    pressEnter();
    await flush();
    expect(posts()).toHaveLength(2);
  });
});
