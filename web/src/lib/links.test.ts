import { describe, expect, it, vi } from "vitest";
import { registerModule, resetModulesForTest } from "../core/module-host";
import { currentLanguage, initI18n } from "../i18n";
import { externalReview } from "../test/external-review-fixture";
import { optInModules } from "../test/opt-in-modules";
import { applyCompleteSessions, getState, markConversationDeleted, rememberSessionRow, rowHints } from "./store";
import { clearConversationDeletions } from "./conversation-deleted";

// router.ts listens to popstate at load (no window in node); links.ts only needs navigate from it.
vi.mock("./router", async (importOriginal) => {
  const router = await importOriginal<typeof import("./router")>();
  return { parse: router.parse, routePath: router.routePath, navigate: vi.fn(), routeAt: () => null };
});
const toastMock = vi.hoisted(() => vi.fn());
vi.mock("../ui/atoms", () => ({ toast: (...args: unknown[]) => toastMock(...args) }));
vi.mock("./api", () => ({ api: vi.fn(), enc: encodeURIComponent, onCredentialChange: () => () => {}, onClientCompatRefusal: () => () => {}, credentialOwner: () => "test-owner", getToken: () => "tok", isTemporaryViewSession: () => false, isWriteBlockedByCompat: () => false, ApiError: class extends Error { status: number; body: Record<string, unknown>; code?: string; constructor(status: number, m: string, body: Record<string, unknown> = {}) { super(m); this.status = status; this.body = body; this.code = typeof body.code === "string" ? body.code : undefined; } } }));

import { api, ApiError } from "./api";
import { parseUserText } from "./turns";
import { closePanel, getPanel } from "./panel";
import { setAgentOpenMode } from "./agent-open";
import { navigate } from "./router";
import { lookupConversationScheme, resetConversationLookupRuntime } from "./conversation-lookup";
import { NARROW } from "./viewport";
import {
  activatePendingLink,
  activeComposer,
  auxClickLink,
  clickLink,
  isPendingConversationLink,
  contextTextLabel,
  conversationSchemePath,
  editMessage,
  linkHref,
  parseConversationScheme,
  prefetchLink,
  resetConversationLookupCache,
  resolveConversationMatch,
  resolveConversationTarget,
  usableComposer,
  whenComposer,
} from "./link-more";
import {
  addContext,
  contextXML,
  docKind,
  getContexts,
  hubOrigins,
  linkRoute,
  newContext,
  openLink,
  opensInApp,
  registerComposer,
  removeContext,
  withContexts,
  WHOLE,
} from "./links";
import { BR, docErrorFromBody, loadDoc, mediaURL, orderedNumbers, prepareMarkdown, readDoc, type DocNode, type Get } from "../views/link/feishu-doc";

describe("where a link opens", () => {
  it("keeps Settings fragments on same-hub page links behind a base path", () => {
    const path = "/settings?tab=persona#repositories";
    expect(linkRoute("https://hub.example.com/base" + path, false, "https://hub.example.com", "/base"))
      .toEqual({ kind: "page", path });
  });

  it("reads Feishu documents in the panel, like the phone's FeishuLinks.isDoc", () => {
    for (const u of [
      "https://example.feishu.cn/docx/AbC123",
      "https://example.feishu.cn/wiki/AbC123?from=x",
      "https://example.larkoffice.com/docs/AbC",
      "https://sub.example.larksuite.com/sheets/AbC",
      "https://example.feishu.cn/mindnotes/AbC",
      "https://example.feishu.cn/slides/AbC",
      "https://example.feishu.cn/file/AbC",
      "https://feishu.cn/docx/AbC",
    ]) {
      expect(linkRoute(u).kind, u).toBe("doc");
      expect(opensInApp(u), u).toBe(true);
    }
    expect(linkRoute("https://example.feishu.cn/docx/AbC")).toEqual({ kind: "doc", doc: "doc" });
    expect(docKind("https://example.feishu.cn/wiki/AbC")).toBe("wiki");
    expect(docKind("https://example.feishu.cn/sheets/AbC")).toBe("sheet");
  });

  it("sends a Base to the tab: the reader can't show one", () => {
    const u = "https://example.feishu.cn/base/AbC";
    expect(linkRoute(u)).toEqual({ kind: "doc", doc: "bitable" });
    expect(opensInApp(u)).toBe(false);
  });

  it("opens other Feishu pages and look-alike hosts as web pages", () => {
    expect(linkRoute("https://example.feishu.cn/calendar/event/1").kind).toBe("web");
    expect(linkRoute("https://example.feishu.cn/minutes/obcn1").kind).toBe("web");
    expect(linkRoute("https://notfeishu.cn/docx/AbC").kind).toBe("web");
    expect(linkRoute("https://feishu.cn.example.com/docx/AbC").kind).toBe("web");
    expect(linkRoute("https://example.com/").kind).toBe("web");
    expect(linkRoute("http://127.0.0.1:5173/").kind).toBe("web");
    expect(opensInApp("https://example.com/docx/AbC")).toBe(false);
  });

  it("reads 公司圈 share links as the post", () => {
    expect(linkRoute("https://example.feishu.cn/client/moments/detail?postId=12345")).toEqual({ kind: "moments", id: "12345" });
    expect(linkRoute("https://example.feishu.cn/client/moments/detail?postId=abc").kind).toBe("web");
  });

  it("opens Feishu documents and 公司圈 posts as ordinary pages on a hub without lark", () => {
    expect(linkRoute("https://example.feishu.cn/docx/AbC", false).kind).toBe("web");
    expect(linkRoute("https://example.feishu.cn/client/moments/detail?postId=12345", false).kind).toBe("web");
    expect(linkRoute("https://example.feishu.cn/docx/AbC", true)).toEqual({ kind: "doc", doc: "doc" });
    expect(linkRoute("persona://session/macbook/abc-1", false).kind).toBe("session");
  });

  it("moves to a conversation for persona://session links, and gives them an in-app href", () => {
    for (const scheme of ["persona"]) {
      expect(linkRoute(`${scheme}://session/macbook/abc-1`)).toEqual({ kind: "session", mid: "macbook", sid: "abc-1" });
      expect(linkHref(`${scheme}://session/mac%20book/abc-1`)).toBe("/s/mac%20book/abc-1");
      expect(opensInApp(`${scheme}://session/macbook/abc-1`)).toBe(true);
      expect(linkRoute(`${scheme}://pair?token=x`).kind).toBe("none");
      expect(linkRoute(`${scheme}://session/macbook`).kind).toBe("app"); // read when opened: it names no page, so nothing opens
    }
    expect(linkRoute("other://session/macbook/abc-1").kind).toBe("none");
    expect(linkHref("https://example.com/a")).toBe("https://example.com/a");
    expect(linkRoute("persona://pair?token=x").kind).toBe("none");
  });

  it("opens app links to every page of the route table (docs/protocol/deep-links.md, #9930)", () => {
    // an Agent's as persona://session links always did; the table's other forms are read when opened (lib/deep-links.ts)
    for (const app of ["persona://open/inbox/i-1", "persona://session/m/s?at=m1", "persona://task/t-1", "persona://kb/docs/a", "persona://settings/extensions/gh", "persona://extension/w/today"]) {
      expect(linkRoute(app), app).toEqual({ kind: "app", url: app });
      expect(opensInApp(app), app).toBe(true);
    }
    for (const none of ["persona://pair?url=x", "persona://ask?text=hi", "persona://link?code=x"]) {
      expect(linkRoute(none).kind, none).toBe("none");
    }
  });

  it("knows this hub's own agent and task pages, and only this hub's", () => {
    const hub = "https://hub.example.com";
    expect(linkRoute(`${hub}/s/m1/abc-1`, false, hub)).toEqual({ kind: "agent", mid: "m1", sid: "abc-1" });
    expect(linkRoute(`${hub}/s/mac%20book/abc-1?view=chat`, false, hub)).toEqual({ kind: "agent", mid: "mac book", sid: "abc-1" });
    expect(linkRoute(`${hub}/todos?id=todo_1`, false, hub)).toEqual({ kind: "task", id: "todo_1" });
    expect(linkRoute(`${hub}/todos/todo_1`, false, hub)).toEqual({ kind: "task", id: "todo_1" });
    expect(linkRoute(`${hub}/todos/todo_1?manager=mgr-b`, false, hub)).toEqual({ kind: "task", id: "todo_1", manager: "mgr-b" });
    expect(linkRoute(`${hub}/todos?id=todo_1&manager=mgr-b`, false, hub)).toEqual({ kind: "task", id: "todo_1", manager: "mgr-b" });
    // the same paths elsewhere, and what does not name a page, stay web pages
    expect(linkRoute("https://other.example.com/s/m1/abc-1", false, hub).kind).toBe("web");
    expect(linkRoute("http://hub.example.com/s/m1/abc-1", false, hub).kind).toBe("web");
    expect(linkRoute(`${hub}/s/m1/abc-1`, false, "").kind).toBe("web");
    expect(linkRoute(`${hub}/s/m1`, false, hub).kind).toBe("web");
    expect(linkRoute(`${hub}/s/m1/abc-1/more`, false, hub).kind).toBe("page"); // the router draws its agent
    expect(linkRoute(`${hub}/admin`, false, hub).kind).toBe("web");
    expect(linkRoute(`${hub}/share/abc`, false, hub).kind).toBe("web");
    // embedded credentials are rejected completely rather than falling through to window.open
    expect(linkRoute(`https://user:pw@hub.example.com/s/m1/abc-1`, false, hub).kind).toBe("none");
    // the app's other pages (the Inbox, settings, knowledge…) open in place (docs/protocol/deep-links.md, #9930)
    for (const path of ["/todos", "/inbox", "/inbox/assistant%3A9f?manager=m2", "/settings?tab=extensions&extension=gh", "/overview", "/persona", "/persona/new", "/kb/spells/x"]) {
      expect(linkRoute(`${hub}${path}`, false, hub), path).toEqual({ kind: "page", path });
    }
    // one message of an agent's conversation
    expect(linkRoute(`${hub}/s/m1/abc-1?at=msg%231`, false, hub)).toEqual({ kind: "page", path: "/s/m1/abc-1?at=msg%231" });
    expect(linkRoute(`${hub}/persona/c-1?at=m1`, false, hub)).toEqual({ kind: "page", path: "/persona/c-1?at=m1" });
    expect(linkRoute(`${hub}/s/m1/%E0%A4%A`, false, hub).kind).toBe("web");
    // its conversations; /persona/new and the main page are pages of the table, in place
    expect(linkRoute(`${hub}/persona/conv-1`, false, hub)).toEqual({ kind: "conversation", sid: "conv-1" });
    expect(linkRoute(`${hub}/persona/conv-1?x=1#y`, false, hub)).toEqual({ kind: "conversation", sid: "conv-1" });
    expect(linkRoute(`${hub}/persona/conv-1/more`, false, hub).kind).toBe("page");
    // the hub's advertised addresses are its own too, whichever one this page was opened at
    const lan = "http://192.0.2.10:18660";
    expect(linkRoute(`${hub}/s/m1/abc-1`, false, [lan, hub])).toEqual({ kind: "agent", mid: "m1", sid: "abc-1" });
    expect(linkRoute(`${lan}/todos?id=todo_1`, false, [hub, lan])).toEqual({ kind: "task", id: "todo_1" });
    expect(linkRoute("https://other.example.com/s/m1/abc-1", false, [lan, hub]).kind).toBe("web");
    // the href stays the link itself, so ⌘-click opens that page in a tab
    expect(linkHref(`${hub}/todos?id=todo_1`)).toBe(`${hub}/todos?id=todo_1`);
  });

  it("opens this hub's agent and task links in the panel on a wide screen, as pages on a narrow one (#5424)", () => {
    const hub = "https://hub.example.com";
    vi.stubGlobal("location", { origin: hub, href: `${hub}/persona`, pathname: "/persona", search: "" });
    const narrow = { value: false };
    vi.stubGlobal("matchMedia", (q: string) => ({ get matches() { return q === NARROW && narrow.value; }, addEventListener() {}, removeEventListener() {} }));
    try {
      const before = vi.mocked(navigate).mock.calls.length;
      openLink(`${hub}/s/m1/abc-1`);
      expect(getPanel()).toEqual({ kind: "agent", mid: "m1", sid: "abc-1" });
      openLink(`${hub}/todos?id=todo_1`);
      expect(getPanel()).toEqual({ kind: "task", todo: "todo_1" });
      openLink(`${hub}/todos/todo_1?manager=mgr-url`, undefined, "mgr-context");
      expect(getPanel()).toEqual({ kind: "task", todo: "todo_1", manager: "mgr-url" });
      openLink(`${hub}/todos/todo_1`, undefined, "mgr-context");
      expect(getPanel()).toEqual({ kind: "task", todo: "todo_1", manager: "mgr-context" });
      expect(vi.mocked(navigate).mock.calls.length).toBe(before);
      closePanel();
      narrow.value = true;
      openLink(`${hub}/s/m1/abc-1`);
      openLink(`${hub}/todos?id=todo_1`);
      expect(getPanel()).toBeNull();
      // away from a Persona conversation (this mock's routeAt knows no page) a link's page names nowhere it came from;
      // from one it names the conversation (lib/handoff.ts openLinkPage, #13164: lib/handoff.test.ts)
      expect(vi.mocked(navigate).mock.calls.slice(-2)).toEqual([[{ name: "session", mid: "m1", sid: "abc-1" }, false, null], [{ name: "todos", id: "todo_1" }, false, null]]);
    } finally {
      closePanel();
      vi.unstubAllGlobals();
    }
  });

  it("prefers a task URL's explicit manager over chat context and round-trips manager-stamped URLs", () => {
    const hub = "https://hub.example.com";
    const stamped = `${hub}/todos/todo_1?manager=mgr-url`;
    vi.stubGlobal("location", { origin: hub, href: `${hub}/persona`, pathname: "/persona", search: "" });
    vi.stubGlobal("matchMedia", (q: string) => ({ get matches() { return q === NARROW && false; }, addEventListener() {}, removeEventListener() {} }));
    try {
      expect(linkRoute(stamped, false, hub)).toEqual({ kind: "task", id: "todo_1", manager: "mgr-url" });
      expect(linkHref(stamped)).toBe(stamped);
      setAgentOpenMode("page");
      openLink(stamped, undefined, "mgr-context");
      expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "todos", id: "todo_1", manager: "mgr-url" }, false, null]);
    } finally {
      closePanel();
      setAgentOpenMode("panel");
      vi.unstubAllGlobals();
    }
  });

  it("opens this hub's agent and task links as pages at every width, never in the panel, set to Full page (#5096)", () => {
    const hub = "https://hub.example.com";
    vi.stubGlobal("location", { origin: hub, href: `${hub}/persona`, pathname: "/persona", search: "" });
    const narrow = { value: false };
    // viewport.ts keeps the list it got, so `matches` follows `narrow`
    vi.stubGlobal("matchMedia", (q: string) => ({ get matches() { return q === NARROW && narrow.value; }, addEventListener() {}, removeEventListener() {} }));
    setAgentOpenMode("page");
    try {
      expect(opensInApp(`${hub}/s/m1/abc-1`)).toBe(true);
      expect(opensInApp("https://other.example.com/s/m1/abc-1")).toBe(false);
      for (const n of [false, true]) {
        narrow.value = n;
        openLink(`${hub}/s/m1/abc-1`);
        // a task the store does not know yet: its to-do's page (with an Agent on it, that Agent's page; lib/handoff.test.ts)
        openLink(`${hub}/todos?id=todo_1`);
        expect(getPanel()).toBeNull();
        expect(vi.mocked(navigate).mock.calls.slice(-2)).toEqual([[{ name: "session", mid: "m1", sid: "abc-1" }, false, null], [{ name: "todos", id: "todo_1" }, false, null]]);
      }
      // a conversation moves there on any screen
      narrow.value = false;
      expect(opensInApp(`${hub}/persona/conv-1`)).toBe(true);
      openLink(`${hub}/persona/conv-1`);
      expect(getPanel()).toBeNull();
      expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "persona", sid: "conv-1" }]);
    } finally {
      setAgentOpenMode("panel");
      vi.unstubAllGlobals();
    }
  });

  it("reads the hub's advertised origins from its hello, including a loopback public_url omitted from endpoints", () => {
    expect(hubOrigins([{ url: "https://hub.example.com/" }, { url: "http://192.0.2.10:18660" }, { url: "ftp://x" }, { url: 1 }, "x", null])).toEqual([
      "https://hub.example.com",
      "http://192.0.2.10:18660",
    ]);
    expect(hubOrigins([{ url: "http://192.0.2.10:18660" }], "http://127.0.0.1:18660/")).toEqual([
      "http://127.0.0.1:18660",
      "http://192.0.2.10:18660",
    ]);
    expect(hubOrigins(undefined)).toEqual([]);
  });

  it("ignores malformed percent escapes in conversation links", () => {
    for (const scheme of ["persona"]) {
      for (const suffix of ["%", "%E0%A4%A", "%FF"]) {
        expect(linkRoute(`${scheme}://session/desktop/${suffix}`)).toEqual({ kind: "none" });
        expect(opensInApp(`${scheme}://session/desktop/${suffix}`)).toBe(false);
      }
    }
  });

  it("leaves what is not http(s) alone", () => {
    expect(linkRoute("mailto:me@example.com").kind).toBe("system");
    expect(linkRoute("tel:10086").kind).toBe("system");
    expect(linkRoute("javascript:alert(1)").kind).toBe("none");
    expect(linkRoute("file:///etc/hosts").kind).toBe("none");
    expect(linkRoute("not a url").kind).toBe("none");
    expect(linkRoute("/relative/path").kind).toBe("none");
    expect(opensInApp("javascript:alert(1)")).toBe(false);
  });

  it("rejects single-slash relative URLs, userinfo, backslashes, control chars, and unsafe linkHref schemes", () => {
    const { conn, features } = getState();
    const openSpy = vi.fn();
    vi.stubGlobal("window", { open: openSpy });
    try {
      for (const bad of [
        "https:/admin",
        "https:admin",
        "https://user:pw@evil.example/a",
        "https://@evil.example/a",
        "https://good.example\\@evil.example/a",
        "https://evil.example/a\tb",
        "https://user:@example.feishu.cn/docx/AbC",
        "https://@example.feishu.cn/docx/AbC",
        "persona://user:pw@session/macbook/abc-1",
        "mailto:",
        "tel:",
        "mailto://user:pw@evil.example",
        "mailto:me@example.com\r\nBcc:evil@example.com",
        "javascript:alert(1)",
        "data:text/html,hi",
        "file:///etc/hosts",
        "//evil.example/a",
        "/admin",
        "/api/../admin",
        "/api/..",
      ]) {
        expect(linkRoute(bad, true), bad).toEqual({ kind: "none" });
        expect(linkHref(bad), bad).toBeUndefined();
        openLink(bad);
      }
      expect(openSpy).not.toHaveBeenCalled();

      // Same-origin /api/ download/media paths and known in-app relative routes remain valid.
      expect(linkHref("/api/v1/media/1?token=t")).toBe("/api/v1/media/1?token=t");
      // The legacy review route belongs to a default-off module, including in a Markdown link.
      resetModulesForTest();
      registerModule(externalReview);
      expect(linkRoute("/reviews/rev_123")).toEqual({ kind: "none" });
      expect(linkHref("/reviews/rev_123")).toBeUndefined();
      expect(opensInApp("/reviews/rev_123")).toBe(false);
      optInModules("external-review");
      expect(linkRoute("/reviews/rev_123")).toEqual({ kind: "page", path: "/reviews/rev_123" });
      expect(linkHref("/reviews/rev_123")).toBe("/reviews/rev_123");
      expect(opensInApp("/reviews/rev_123")).toBe(true);
      openLink("/reviews/rev_123");
      expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual(["/reviews/rev_123"]);
      expect(linkHref("mailto:me@example.com")).toBe("mailto:me@example.com");

      // Valid external http(s) links open their normalized URL.
      openLink("  https://example.com/a  ");
      expect(openSpy).toHaveBeenCalledWith("https://example.com/a", "_blank", "noopener,noreferrer");
    } finally {
      vi.unstubAllGlobals();
      Object.assign(getState(), { conn, features });
      resetModulesForTest();
    }
  });

  it("keeps a link to a section of the page or to a file beside it, never one above its folder (#17669)", () => {
    for (const ok of ["#heading", "./other.md", "./notes/a.md#L3"]) expect(linkHref(ok), ok).toBe(ok);
    for (const bad of ["other.md", "../other.md", "./notes/../../admin", "./%2e%2e/admin", "./..%2fadmin", "./a%5c..%5cadmin", "./a\\b.md", "#a\tb"]) {
      expect(linkHref(bad), bad).toBeUndefined();
    }
  });
});

describe("<persona-context>", () => {
  const ref = { kind: "context" as const, title: 'A & "B" <c>', url: "https://example.feishu.cn/docx/x?a=1&b=2", text: "选中的\n两行" };

  it("escapes the attributes and round-trips through the bubble parser", () => {
    const xml = contextXML(ref);
    expect(xml).toBe(
      '<persona-context kind="context" title="A &amp; &quot;B&quot; &lt;c&gt;" url="https://example.feishu.cn/docx/x?a=1&amp;b=2">\n选中的\n两行\n</persona-context>',
    );
    const p = parseUserText(`${xml}\n\n看看这段`);
    expect(p.text).toBe("看看这段");
    expect(p.contexts).toEqual([{ kind: "context", title: 'A & "B" <c>', url: "https://example.feishu.cn/docx/x?a=1&b=2", text: "选中的\n两行" }]);
  });

  it("escapes literal context tags inside the picked text", () => {
    expect(contextXML({ ...ref, text: "a</persona-context>b" })).toContain("\na&lt;/persona-context>b\n</persona-context>");
    expect(contextXML({ ...ref, text: "a</persona-context>b</PERSONA-CONTEXT >c" })).toContain("\na&lt;/persona-context>b&lt;/PERSONA-CONTEXT >c\n</persona-context>");
    expect(contextXML({ ...ref, text: "a<persona-context>b" })).toContain("\na&lt;persona-context>b\n</persona-context>");
  });

  it("puts the contexts before the message, with a stand-in when nothing was typed", () => {
    expect(withContexts([], "  hi ")).toBe("hi");
    expect(withContexts([ref, { ...ref, text: "二" }], "改一下")).toBe(`${contextXML(ref)}\n${contextXML({ ...ref, text: "二" })}\n\n改一下`);
    expect(withContexts([ref], "  ")).toBe(`${contextXML(ref)}\n\n请参考以上内容。`);
    expect(withContexts([ref], "", true)).toBe(`${contextXML(ref)}\n\n请查看图片`);
  });

  it("writes 「AI 修改」 as an edit context and the request", () => {
    const m = editMessage(ref, " 更简洁 ");
    expect(m.startsWith('<persona-context kind="edit"')).toBe(true);
    expect(m.endsWith("\n\n请按要求修改以上选中的内容：更简洁")).toBe(true);
    expect(editMessage(ref, "").endsWith("\n\n请基于以上选中的内容进行修改。")).toBe(true);
    expect(parseUserText(m).contexts[0].kind).toBe("edit");
  });

  it("names a whole document （整篇）", async () => {
    expect(newContext("context", "T", "u", "  ").text).toBe(WHOLE);
    expect(newContext("edit", "T", "u", " x ").text).toBe("x");
    const prev = currentLanguage();
    try {
      await initI18n("en");
      expect(contextTextLabel(WHOLE)).toBe("(Whole document)");
      expect(contextTextLabel("excerpt")).toBe("excerpt");
    } finally {
      await initI18n(prev);
    }
  });
});

describe("contexts waiting in a composer", () => {
  it("adds once per passage and removes by id", () => {
    const a = newContext("context", "T", "https://x", "one");
    addContext("k1", a);
    addContext("k1", { ...a, id: "other" }); // the same passage again
    expect(getContexts("k1")).toHaveLength(1);
    const b = newContext("edit", "T", "https://x", "one");
    addContext("k1", b);
    expect(getContexts("k1").map((r) => r.kind)).toEqual(["context", "edit"]);
    expect(getContexts("k2")).toEqual([]);
    removeContext("k1", a.id);
    removeContext("k1", b.id);
    expect(getContexts("k1")).toEqual([]);
  });

  it("knows the composer last mounted or focused, and hands waiting work to the one that mounts", () => {
    const sent: string[] = [];
    const one = { key: "one", send: async (t: string) => (sent.push(`one:${t}`), true), focus() {} };
    const two = { key: "two", send: async (t: string) => (sent.push(`two:${t}`), true), focus() {} };
    const offOne = registerComposer(one);
    const offTwo = registerComposer(two);
    expect(activeComposer()).toBe(two);
    offTwo();
    expect(activeComposer()).toBe(one);
    whenComposer("two", (c) => void c.send("later"));
    expect(sent).toEqual([]);
    const offTwoAgain = registerComposer(two);
    expect(sent).toEqual(["two:later"]);
    offTwoAgain();
    offOne();
    expect(activeComposer()).toBeUndefined();
  });

  it("passes over a composer that can't send, and reports work no composer took", () => {
    vi.useFakeTimers();
    const readOnly = { key: "ro", send: async () => false, focus() {}, ready: () => false };
    const off = registerComposer(readOnly);
    expect(activeComposer()).toBe(readOnly);
    expect(usableComposer()).toBeUndefined();
    let expired = false;
    whenComposer("never", () => {}, () => (expired = true), 100);
    vi.advanceTimersByTime(150);
    expect(expired).toBe(true);
    off();
    vi.useRealTimers();
  });
});

describe("reading a Feishu document", () => {
  const url = "https://example.feishu.cn/docx/AbC";
  const fail = (status: number, body: Record<string, unknown>) => docErrorFromBody(status, body);

  it("uses the Markdown export when allowed", async () => {
    const get: Get = async (p) => {
      expect(p).toContain("format=markdown");
      return { title: "T", markdown: "# T\n\nbody", authority: { copy: false } };
    };
    expect(await readDoc(url, undefined, get)).toEqual({ kind: "markdown", title: "T", markdown: "# T\n\nbody", copy: false, partial: false, revision: expect.stringMatching(/^sha256:[a-f0-9]{64}$/) });
  });

  it("falls back to the JSON tree when export is forbidden", async () => {
    const asked: string[] = [];
    const get: Get = async (p) => {
      asked.push(p.includes("markdown") ? "md" : "json");
      if (p.includes("markdown")) throw fail(403, { error: { code: "DOCUMENT_EXPORT_FORBIDDEN" } });
      return { title: "T", content: { type: "doc", content: [{ type: "paragraph" }] } };
    };
    const c = await readDoc(url, undefined, get);
    expect(asked).toEqual(["md", "json"]);
    expect(c.kind).toBe("tree");
  });

  it("takes a tree answered to the Markdown request without asking again", async () => {
    let n = 0;
    const get: Get = async () => (n++, { title: "T", content: { type: "doc", content: [] } });
    expect((await readDoc(url, undefined, get)).kind).toBe("tree");
    expect(n).toBe(1);
  });

  it("says what it can't show", async () => {
    expect((await readDoc("https://example.feishu.cn/base/AbC", "表", async () => ({}))).kind).toBe("unsupported");
    const board = await readDoc("https://example.feishu.cn/wiki/AbC", undefined, async () => ({ title: "B", content: { type: "doc" }, object: { kind: "whiteboard", token: "t", image: "/api/v1/x" } }));
    expect(board).toMatchObject({ kind: "unsupported", doc: "whiteboard", image: "/api/v1/x" });
    const odd = await readDoc(url, "T", async () => {
      throw fail(422, { error: { code: "DOCUMENT_FORMAT_UNSUPPORTED" } });
    });
    expect(odd).toMatchObject({ kind: "unsupported", title: "T" });
  });

  it("explains failures", async () => {
    await expect(readDoc(url, undefined, async () => { throw fail(404, { error: { code: "DOCUMENT_NOT_FOUND" } }); })).rejects.toThrow("文档不存在或已被删除");
    expect(fail(401, { error: { code: "AUTH_SESSION_EXPIRED" } }).message).toContain("尚未登录飞书");
    expect(fail(502, { error: "lark: the Lark gateway is not configured (set lark.token or lark.container in hub.json)", code: "upstream_error" }).message).toContain("尚未接入飞书");
    expect(fail(403, { error: "forbidden", code: "forbidden" }).message).toBe("没有访问权限");
  });
});

describe("a document read as another manager (the chat's the link was in)", () => {
  it("is read, kept and read ahead apart from the default's, which names none", async () => {
    const doc = "https://example.feishu.cn/docx/Kept1";
    vi.mocked(api).mockImplementation(async () => ({ title: "T", markdown: "body" }));
    const named = () => vi.mocked(api).mock.calls.filter(([p]) => String(p).includes("Kept1")).map(([, init]) => (init?.headers as Record<string, string> | undefined)?.["X-Persona-Manager"]);
    try {
      await loadDoc(doc, undefined, false, "m-2");
      await loadDoc(doc, undefined, false, "m-2");
      await loadDoc(doc);
      await loadDoc(doc, undefined, false, "assistant");
      expect(named()).toEqual(["m-2", undefined]);
      prefetchLink(doc, "m-3");
      await loadDoc(doc, undefined, false, "m-3");
      expect(named()).toEqual(["m-2", undefined, "m-3"]);
    } finally {
      vi.mocked(api).mockReset();
    }
  });

  it("links its media and the hub's files as that manager without embedding tokens", () => {
    const md = "Body\n\n![pic](</api/v1/lark/raw/m?x=1>) [file](</api/v1/lark/raw/f>) [site](https://example.com/api/v1/x)";
    expect(prepareMarkdown(md, "", "k", "/persona", "m-2")).toBe("Body\n\n![pic](</persona/api/v1/lark/raw/m?x=1&manager=m-2>) [file](</persona/file?target=%2Fapi%2Fv1%2Flark%2Fraw%2Ff%3Fmanager%3Dm-2>) [site](https://example.com/api/v1/x)");
    expect(prepareMarkdown(md, "", "k", "/persona", "assistant")).toBe(prepareMarkdown(md, "", "k", "/persona"));
    expect(mediaURL("http://127.0.0.1:3000/api/documents/media/abc", "m-2", "k")).toMatch(/\/api\/v1\/lark\/raw\/documents\/media\/abc\?manager=m-2$/);
    expect(mediaURL("http://127.0.0.1:3000/api/documents/media/abc", undefined, "k")).toMatch(/\/api\/v1\/lark\/raw\/documents\/media\/abc$/);
    expect(mediaURL("https://example.com/pic.png", "m-2")).toBe("https://example.com/pic.png");
  });
});

describe("the Markdown export", () => {
  it("drops the title and source lines, moves media under the hub without tokens, and turns <br> into breaks", () => {
    const md = "# 标题\n\n[Source](<https://example.feishu.cn/docx/x>)\n\n正文\n\n![图](<http://127.0.0.1:3000/api/documents/media/abc?x=1>)\n\n| a | b |\n| --- | --- |\n| 1<br>2 | 3 |\n\n```\nkeep <br> here\n```";
    const out = prepareMarkdown(md, "标题", "t k");
    expect(out.startsWith("正文")).toBe(true);
    expect(out).toContain("![图](</api/v1/lark/raw/documents/media/abc?x=1>)");
    expect(out).not.toContain("token=");
    expect(out).toContain(`| 1${BR}2 | 3 |`);
    expect(out).toContain("keep <br> here");
  });

  it("keeps a first heading that is not the title", () => {
    expect(prepareMarkdown("# 另一个\n正文", "标题")).toBe("# 另一个\n正文");
  });

  it("puts the hub's media under the sub-path the page is served at", () => {
    const out = prepareMarkdown("正文\n\n![图](</api/v1/lark/raw/m?x=1>) [文件](</api/v1/lark/raw/f>) [站外](https://example.com/api/v1/x)", "", "k", "/persona");
    expect(out).toContain("![图](</persona/api/v1/lark/raw/m?x=1>)");
    expect(out).toContain("[文件](</persona/file?target=%2Fapi%2Fv1%2Flark%2Fraw%2Ff>)");
    expect(out).toContain("[站外](https://example.com/api/v1/x)");
  });
});

describe("the JSON tree", () => {
  it("keeps counting one-item ordered lists until a restart", () => {
    const ol = (attrs?: Record<string, unknown>): DocNode => ({ type: "orderedList", attrs, content: [{ type: "listItem" }] });
    expect(orderedNumbers([ol(), ol(), { type: "paragraph" }, ol(), ol({ restart: true, start: 5 }), ol()])).toEqual([1, 2, undefined, 1, 5, 6]);
  });
});

describe("conversation:// and persona://conversation/ links", () => {
  it("parses valid conversation scheme forms and rejects unsafe or malformed ones", () => {
    expect(parseConversationScheme("conversation://agy-aaaa1111-2222-3333-4444-555555555555"))
      .toEqual({ sid: "agy-aaaa1111-2222-3333-4444-555555555555" });
    expect(parseConversationScheme("conversation://aaaa1111-2222-3333-4444-555555555555/"))
      .toEqual({ sid: "aaaa1111-2222-3333-4444-555555555555" });
    expect(parseConversationScheme("conversation://computer/agy-aaaa1111-2222-3333-4444-555555555555"))
      .toEqual({ mid: "computer", sid: "agy-aaaa1111-2222-3333-4444-555555555555" });
    expect(parseConversationScheme("persona://conversation/agy-aaaa1111-2222-3333-4444-555555555555"))
      .toEqual({ sid: "agy-aaaa1111-2222-3333-4444-555555555555" });
    expect(parseConversationScheme("persona://CONVERSATION/agy-aaaa1111-2222-3333-4444-555555555555"))
      .toEqual({ sid: "agy-aaaa1111-2222-3333-4444-555555555555" });
    expect(parseConversationScheme("persona://conversation/computer/agy-aaaa1111-2222-3333-4444-555555555555"))
      .toEqual({ mid: "computer", sid: "agy-aaaa1111-2222-3333-4444-555555555555" });

    for (const bad of [
      "",
      "conversation://",
      "conversation:agy-123",
      "conversation:///agy-123",
      "conversation:////m///s",
      "conversation://a/b//",
      "conversation://@agy-123",
      "conversation://:@agy-123",
      "conversation://u:p@agy-123",
      "conversation://box:8080/agy-123",
      "conversation://agy-123:00080",
      "conversation://agy-123:",
      "conversation://agy-123?",
      "conversation://agy-123?x=1",
      "conversation://agy-123#",
      "conversation://agy-123#frag",
      "conversation://..",
      "conversation://m/..",
      "conversation://m/.",
      "conversation://m/%2e%2e",
      "conversation://%2e%2e",
      "conversation://foo%255cbar",
      "conversation://new",
      "conversation://computer/new",
      "conversation://a/b/c",
      "conversation://a%2Fb",
      "conversation://a\\b",
      "conversation://%E0%A4%A",
      "persona:conversation/agy-123",
      "persona:///conversation/agy-123",
      "persona://conversation/",
      "persona://conversation/new",
      "persona://conversation/m/..",
      "persona://conversation/a/b/c",
      "https://example.com/persona/conv-1",
    ]) {
      expect(parseConversationScheme(bad), bad).toBeNull();
    }
  });

  it("resolves exact IDs, bare Antigravity UUIDs, Agent sessions, rev tombstones, prototype keys, and multi-manager routing", () => {
    const prev = {
      assistant: getState().assistant,
      sessions: getState().sessions,
      sessionSummaries: getState().sessionSummaries,
      loaded: getState().loaded,
    };
    getState().loaded = true;
    const bareUuid = "aaaa1111-2222-3333-4444-555555555555";
    const agySid = `agy-${bareUuid}`;
    const agentUuid = "bbbb1111-2222-3333-4444-555555555555";
    const agentSid = `agy-${agentUuid}`;
    const exactUuid = "11111111-2222-3333-4444-555555555555";
    const deletedUuid = "cccc1111-2222-3333-4444-555555555555";
    const deletedSid = `agy-${deletedUuid}`;
    getState().assistant = {
      machine_id: "computer",
      conversations: [
        { machine_id: "computer", session_id: agySid, title: "Release pack", cwd: "", status: "idle", assistant: true },
        { machine_id: "computer", session_id: exactUuid, title: "Claude chat", cwd: "", status: "idle", assistant: true },
        { machine_id: "computer", session_id: `agy-${exactUuid}`, title: "Agy twin", cwd: "", status: "idle", assistant: true },
      ],
    };
    getState().sessions = {
      "worker-box": [
        { machine_id: "worker-box", session_id: agentSid, title: "Worker", cwd: "", status: "working", rev: 2 },
        { machine_id: "worker-box", session_id: deletedSid, title: "Gone", cwd: "", status: "idle", deleted: true, rev: 10 },
      ],
    };
    // Stale summary with lower rev must not resurrect the rev-10 tombstone above.
    getState().sessionSummaries = [
      { machine_id: "worker-box", session_id: deletedSid, title: "Stale", cwd: "", status: "idle", rev: 5 },
    ];
    vi.stubGlobal("matchMedia", (q: string) => ({ matches: q === NARROW, addEventListener() {}, removeEventListener() {} }));
    try {
      expect(linkHref(`conversation://${agySid}`)).toBe(`/persona/${agySid}`);
      expect(linkHref(`conversation://${bareUuid}`)).toBe(`/persona/${agySid}`);
      expect(linkHref(`persona://conversation/${bareUuid}`)).toBe(`/persona/${agySid}`);
      // Exact match wins over agy-<id>
      expect(resolveConversationTarget({ sid: exactUuid })).toEqual({ kind: "conversation", sid: exactUuid });
      // Non-assistant Agent session opens under /s/<machine>/<session>
      expect(linkHref(`conversation://${agentUuid}`)).toBe(`/s/worker-box/${agentSid}`);
      // Deleted tombstone (rev 10 > stale summary rev 5) and unknown IDs fall back to /persona/<id>
      expect(linkHref(`conversation://${deletedUuid}`)).toBe(`/persona/${deletedUuid}`);
      expect(linkHref("conversation://unknown-id")).toBe("/persona/unknown-id");
      // Prototype property names as machine ID must not throw or access Object.prototype
      expect(linkHref("conversation://toString/agy-123")).toBe("/persona/agy-123?machine=toString");
      expect(linkHref("conversation://constructor/agy-123")).toBe("/persona/agy-123?machine=constructor");

      // Multi-manager routing: uncached links keep the chat manager; default-manager rows stay pinned under another active manager
      expect(linkHref("conversation://uncached-work", "work")).toBe("/persona/uncached-work?manager=work");
      getState().assistant = {
        machine_id: "computer",
        manager: "work",
        conversations: [
          { machine_id: "computer", session_id: "agy-work-1", title: "Work chat", cwd: "", status: "idle", assistant: true, manager: "work" },
        ],
      };
      getState().sessionSummaries = [
        { machine_id: "computer", session_id: agySid, title: "Default chat", cwd: "", status: "idle", assistant: true },
      ];
      expect(linkHref(`conversation://${bareUuid}`, "work")).toBe(`/persona/${agySid}?manager=assistant`);
      expect(linkHref("conversation://work-1", "work")).toBe("/persona/agy-work-1?manager=work");

      // Subpath BASE = "/persona": BASE + conversationSchemePath round-trips cleanly through linkRoute
      const subPath = conversationSchemePath("conversation://work-1", "work");
      expect(subPath).toBe("/persona/agy-work-1?manager=work");
      expect(linkRoute(`/persona${subPath}`, false, "https://hub.example.com", "/persona"))
        .toEqual({ kind: "conversation", sid: "agy-work-1", manager: "work" });

      // Reset assistant to default and verify clickLink navigation
      getState().assistant = {
        machine_id: "computer",
        conversations: [
          { machine_id: "computer", session_id: agySid, title: "Release pack", cwd: "", status: "idle", assistant: true },
        ],
      };
      let prevented = false;
      const ev = {
        defaultPrevented: false,
        button: 0,
        metaKey: false,
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        preventDefault() { prevented = true; },
      } as unknown as React.MouseEvent;
      clickLink(ev, `conversation://${bareUuid}`);
      expect(prevented).toBe(true);
      expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "persona", sid: agySid }]);

      prevented = false;
      clickLink(ev, `conversation://${agentUuid}`);
      expect(prevented).toBe(true);
      expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "session", mid: "worker-box", sid: agentSid }, false, null]);
    } finally {
      Object.assign(getState(), prev);
      vi.unstubAllGlobals();
    }
  });

  it("resolves agentSummaries, taskRows, and rowHints without falling back to Persona", () => {
    const prev = {
      assistant: getState().assistant,
      sessions: getState().sessions,
      sessionSummaries: getState().sessionSummaries,
      agentSummaries: getState().agentSummaries,
      taskRows: getState().taskRows,
      cardRowVersion: getState().cardRowVersion,
      conn: getState().conn,
      features: getState().features,
      machines: getState().machines,
    };
    resetConversationLookupCache();
    rowHints.clear();
    try {
      const agUuid = "12121212-2222-3333-4444-555555555555";
      const taskUuid = "23232323-2222-3333-4444-555555555555";
      const hintUuid = "34343434-2222-3333-4444-555555555555";
      getState().conn = "online";
      getState().features = ["sessions_list", "sessions_lookup"];
      getState().machines = [{ id: "worker-box", name: "Worker", online: true }];
      getState().agentSummaries = [
        { machine_id: "worker-box", session_id: `agy-${agUuid}`, title: "Paged agent", cwd: "", status: "idle", rev: 1 },
      ];
      getState().taskRows = {
        "worker-box\0task-1": { machine_id: "worker-box", session_id: `agy-${taskUuid}`, title: "Task agent", cwd: "", status: "working", rev: 2 },
      };
      rememberSessionRow({ machine_id: "worker-box", session_id: `agy-${hintUuid}`, title: "Hint agent", cwd: "", status: "idle", rev: 3 });

      expect(linkHref(`conversation://${agUuid}`)).toBe(`/s/worker-box/agy-${agUuid}`);
      expect(linkHref(`conversation://${taskUuid}`)).toBe(`/s/worker-box/agy-${taskUuid}`);
      expect(linkHref(`conversation://${hintUuid}`)).toBe(`/s/worker-box/agy-${hintUuid}`);
    } finally {
      rowHints.clear();
      Object.assign(getState(), prev);
      resetConversationLookupCache();
    }
  });

  it("holds unmatched links pending and resolves off-page Agents via bounded deduplicated exact lookup before fallback", async () => {
    const prev = {
      assistant: getState().assistant,
      sessions: getState().sessions,
      sessionSummaries: getState().sessionSummaries,
      agentSummaries: getState().agentSummaries,
      taskRows: getState().taskRows,
      cardRowVersion: getState().cardRowVersion,
      conn: getState().conn,
      loaded: getState().loaded,
      rev: getState().rev,
      features: getState().features,
      machines: getState().machines,
    };
    const exactPage = (sessions: unknown[]) => ({ sessions, remove: [], has_more: false, revision: "r1", total: sessions.length });
    resetConversationLookupCache();
    resetConversationLookupRuntime();
    clearConversationDeletions();
    rowHints.clear();
    vi.mocked(api).mockReset();
    vi.mocked(navigate).mockReset();
    vi.stubGlobal("matchMedia", (q: string) => ({ matches: q === NARROW, addEventListener() {}, removeEventListener() {} }));
    try {
      const offpageUuid = "45454545-2222-3333-4444-555555555555";
      const offpageSid = `agy-${offpageUuid}`;
      const missingUuid = "56565656-2222-3333-4444-555555555555";
      const errUuid = "67676767-2222-3333-4444-555555555555";
      const staleUuid = "78787878-2222-3333-4444-555555555555";
      const freshUuid = "89898989-2222-3333-4444-555555555555";
      const legacyUuid = "91919191-2222-3333-4444-555555555555";
      getState().conn = "online";
      getState().loaded = true;
      getState().features = ["sessions_list", "sessions_lookup"];
      getState().assistant = { machine_id: "computer", conversations: [] };
      getState().machines = [
        { id: "computer", name: "Main", online: true },
        { id: "worker-box", name: "Worker", online: true },
      ];

      // Unmatched link on a paging hub stays pending instead of emitting /persona/<id>
      expect(conversationSchemePath(`conversation://${offpageUuid}`)).toBeNull();
      expect(linkHref(`conversation://${offpageUuid}`)).toBe(`/persona/${offpageUuid}`);

      let resolveWorker!: (v: ReturnType<typeof exactPage>) => void;
      vi.mocked(api).mockImplementation((path: string) => {
        if (path.includes(`session_id=${offpageSid}`) && path.includes("machine_id=worker-box")) {
          return new Promise((res) => { resolveWorker = res; });
        }
        if (path.includes(`session_id=${errUuid}`)) {
          return Promise.reject(new Error("network down"));
        }
        if (path.includes(`session_id=${legacyUuid}`)) {
          // Old hub ignoring session_id returns invalid exact-lookup shape (has_more: true)
          return Promise.resolve({ sessions: [], remove: [], has_more: true, revision: "r1", total: 10 });
        }
        if (path.includes(`session_id=agy-${staleUuid}`) && path.includes("machine_id=worker-box")) {
          return new Promise((res) => setTimeout(() => res(exactPage([
            { machine_id: "worker-box", session_id: `agy-${staleUuid}`, title: "Stale", cwd: "", status: "idle" },
          ])), 30));
        }
        if (path.includes(`session_id=agy-${freshUuid}`) && path.includes("machine_id=worker-box")) {
          return Promise.resolve(exactPage([
            { machine_id: "worker-box", session_id: `agy-${freshUuid}`, title: "Fresh", cwd: "", status: "idle" },
          ]));
        }
        return Promise.resolve(exactPage([]));
      });

      const makeEv = () => {
        const ev = {
          defaultPrevented: false,
          button: 0,
          metaKey: false,
          ctrlKey: false,
          shiftKey: false,
          altKey: false,
          preventDefault() { ev.defaultPrevented = true; },
        };
        return ev as unknown as React.MouseEvent;
      };

      // Concurrent hover + click deduplicates into one exact lookup
      prefetchLink(`conversation://${offpageUuid}`);
      const clickEv = makeEv();
      clickLink(clickEv, `conversation://${offpageUuid}`);
      expect(clickEv.defaultPrevented).toBe(true);
      expect(navigate).not.toHaveBeenCalled();

      // Wait for exact sid probe to finish and agy-<id> probe to hit worker-box
      await vi.waitFor(() => expect(typeof resolveWorker).toBe("function"));
      resolveWorker(exactPage([
        { machine_id: "worker-box", session_id: offpageSid, title: "Paged Agent", cwd: "", status: "working" },
      ]));
      await vi.waitFor(() => {
        expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "session", mid: "worker-box", sid: offpageSid }, false, null]);
      });
      expect(linkHref(`conversation://${offpageUuid}`)).toBe(`/s/worker-box/${offpageSid}`);
      // Must have probed each (machine, sid) only once despite hover + click
      const offpageCalls = vi.mocked(api).mock.calls.filter(([p]) => String(p).includes(offpageUuid));
      expect(offpageCalls).toHaveLength(4); // 2 machines x (exact + agy-)

      // Confirmed miss releases pending state and caches negative lookup until machines/rev change
      vi.mocked(api).mockClear();
      vi.mocked(navigate).mockClear();
      expect(await lookupConversationScheme({ sid: missingUuid })).toBe("miss");
      expect(linkHref(`conversation://${missingUuid}`)).toBe(`/persona/${missingUuid}`);
      const missCalls = vi.mocked(api).mock.calls.length;
      expect(await lookupConversationScheme({ sid: missingUuid })).toBe("miss");
      expect(vi.mocked(api).mock.calls.length).toBe(missCalls);
      clickLink(makeEv(), `conversation://${missingUuid}`);
      expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "persona", sid: missingUuid }]);

      // Adding a new machine invalidates the previous negative lookup cleanly (pure scope key)
      getState().machines = [...getState().machines, { id: "worker-box-2", name: "Worker 2", online: true }];
      expect(conversationSchemePath(`conversation://${missingUuid}`)).toBeNull();
      expect(linkHref(`conversation://${missingUuid}`)).toBe(`/persona/${missingUuid}`);
      getState().machines = getState().machines.slice(0, 2);

      // Old hub returning invalid lookup shape treats lookup as unsupported and falls back cleanly on click
      vi.mocked(navigate).mockClear();
      clickLink(makeEv(), `conversation://${legacyUuid}`);
      await vi.waitFor(() => {
        expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "persona", sid: legacyUuid }]);
      });

      // Transient network error must NOT fall back to /persona/<id> or record confirmed miss
      vi.mocked(navigate).mockClear();
      clickLink(makeEv(), `conversation://${errUuid}`);
      await new Promise((r) => setTimeout(r, 15));
      expect(navigate).not.toHaveBeenCalled();
      expect(conversationSchemePath(`conversation://${errUuid}`)).toBeNull();
      expect(linkHref(`conversation://${errUuid}`)).toBe(`/persona/${errUuid}`);

      // Stale click is canceled when a newer click (including a side-panel link) happens first
      vi.mocked(navigate).mockClear();
      clickLink(makeEv(), `conversation://${staleUuid}`);
      clickLink(makeEv(), `conversation://${freshUuid}`);
      await vi.waitFor(() => {
        expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "session", mid: "worker-box", sid: `agy-${freshUuid}` }, false, null]);
      });
      await new Promise((r) => setTimeout(r, 45));
      expect(vi.mocked(navigate).mock.calls).toHaveLength(1);

      // Clicking a non-conversation in-app link (side panel) also cancels an in-flight conversation:// click
      vi.mocked(navigate).mockClear();
      const panelUuid = "92929292-2222-3333-4444-555555555555";
      vi.mocked(api).mockImplementationOnce(() => new Promise((res) => setTimeout(() => res(exactPage([
        { machine_id: "worker-box", session_id: panelUuid, title: "Delayed", cwd: "", status: "idle" },
      ])), 25)));
      clickLink(makeEv(), `conversation://${panelUuid}`);
      clickLink(makeEv(), "/todos/todo_1");
      await new Promise((r) => setTimeout(r, 45));
      expect(vi.mocked(navigate).mock.calls.some(([r]) => typeof r === "object" && r && "sid" in r && r.sid === panelUuid)).toBe(false);
    } finally {
      rowHints.clear();
      clearConversationDeletions();
      Object.assign(getState(), prev);
      resetConversationLookupCache();
      resetConversationLookupRuntime();
      vi.unstubAllGlobals();
    }
  });

  it("scopes exact lookups strictly to the active manager, ignores archives-only hubs, handles >8 machines, and respects deletions", async () => {
    const prev = {
      assistant: getState().assistant,
      sessions: getState().sessions,
      sessionSummaries: getState().sessionSummaries,
      agentSummaries: getState().agentSummaries,
      taskRows: getState().taskRows,
      cardRowVersion: getState().cardRowVersion,
      conn: getState().conn,
      loaded: getState().loaded,
      rev: getState().rev,
      features: getState().features,
      machines: getState().machines,
    };
    const exactPage = (sessions: unknown[]) => ({ sessions, remove: [], has_more: false, revision: "r1", total: sessions.length });
    resetConversationLookupCache();
    resetConversationLookupRuntime();
    clearConversationDeletions();
    rowHints.clear();
    vi.mocked(api).mockReset();
    try {
      // 1. agent_session_archives alone (without sessions_lookup) must NOT trigger exact lookup
      getState().conn = "online";
      getState().loaded = true;
      getState().features = ["agent_session_archives"];
      getState().machines = [{ id: "computer", name: "Main", online: true }];
      expect(linkHref("conversation://archives-only-id")).toBe("/persona/archives-only-id");
      expect(api).not.toHaveBeenCalled();

      // 2. Multi-manager scoping: probing in manager "work" must ONLY query "work" machines (never default/other managers)
      getState().features = ["sessions_list", "sessions_lookup"];
      getState().assistant = { machine_id: "default-box", manager: "assistant", conversations: [] };
      getState().machines = [
        { id: "default-box", name: "Default", online: true },
        { id: "work-box", name: "Work", online: true, manager: "work" },
        { id: "other-box", name: "Other", online: true, manager: "other" },
      ];
      vi.mocked(api).mockImplementation((path: string) => {
        if (path.includes("machine_id=default-box") || path.includes("machine_id=other-box")) {
          return Promise.reject(new ApiError(403, "forbidden", { code: "other_manager" }));
        }
        return Promise.resolve(exactPage([]));
      });
      const workMiss = await lookupConversationScheme({ sid: "work-only-miss" }, "work");
      expect(workMiss).toBe("miss");
      const probedPaths = vi.mocked(api).mock.calls.map(([p]) => String(p));
      expect(probedPaths.every((p) => p.includes("machine_id=work-box"))).toBe(true);
      expect(probedPaths.some((p) => p.includes("default-box") || p.includes("other-box"))).toBe(false);
      // 403 on an explicit foreign machine is treated as not-visible rather than deadlocking clicks
      const explicitForeign = await lookupConversationScheme({ mid: "other-box", sid: "foreign-sid" }, "work");
      expect(explicitForeign).toBe("miss");

      // 3. >8 machines truncation must NOT cache a false confirmed miss
      vi.mocked(api).mockReset();
      vi.mocked(api).mockResolvedValue(exactPage([]));
      getState().machines = Array.from({ length: 10 }, (_, i) => ({ id: `box-${i}`, name: `Box ${i}`, online: true }));
      const trunc = await lookupConversationScheme({ sid: "many-machines-sid" });
      expect(trunc).toBe("truncated");
      expect(conversationSchemePath("conversation://many-machines-sid")).toBeNull();
      expect(linkHref("conversation://many-machines-sid")).toBe("/persona/many-machines-sid");
      // Clicking a truncated (>8 machines) lookup must NOT fall back to /persona/<sid>; it surfaces failure feedback instead.
      vi.mocked(navigate).mockClear();
      toastMock.mockClear();
      const truncEv = {
        defaultPrevented: false,
        button: 0,
        metaKey: false,
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        preventDefault() { truncEv.defaultPrevented = true; },
      };
      clickLink(truncEv as unknown as React.MouseEvent, "conversation://many-machines-sid");
      await vi.waitFor(() => expect(toastMock).toHaveBeenCalledTimes(1));
      expect(vi.mocked(navigate)).not.toHaveBeenCalled();

      // 4. Deleting a rowHints-only session via markConversationDeleted immediately invalidates cachedIndex
      const hintSid = "agy-del-hint-1";
      getState().machines = [{ id: "worker-box", name: "Worker", online: true }];
      getState().features = [];
      rememberSessionRow({ machine_id: "worker-box", session_id: hintSid, title: "Temp", cwd: "", status: "idle", rev: 1 });
      expect(resolveConversationMatch({ sid: "del-hint-1" }).matched).toBe(true);
      markConversationDeleted("worker-box", hintSid);
      expect(resolveConversationMatch({ sid: "del-hint-1" }).matched).toBe(false);
    } finally {
      rowHints.clear();
      clearConversationDeletions();
      Object.assign(getState(), prev);
      resetConversationLookupCache();
      resetConversationLookupRuntime();
    }
  });

  it("waits for cold-startup hydration even with restored initialAssistant and during hello->refresh window", async () => {
    const prev = {
      assistant: getState().assistant,
      sessions: getState().sessions,
      sessionSummaries: getState().sessionSummaries,
      agentSummaries: getState().agentSummaries,
      taskRows: getState().taskRows,
      cardRowVersion: getState().cardRowVersion,
      conn: getState().conn,
      loaded: getState().loaded,
      rev: getState().rev,
      features: getState().features,
      machines: getState().machines,
    };
    resetConversationLookupCache();
    resetConversationLookupRuntime();
    rowHints.clear();
    vi.mocked(navigate).mockReset();
    vi.stubGlobal("matchMedia", (q: string) => ({ matches: q === NARROW, addEventListener() {}, removeEventListener() {} }));
    try {
      const coldUuid = "90909090-2222-3333-4444-555555555555";
      const coldSid = `agy-${coldUuid}`;
      // Returning user has initialAssistant restored from localStorage while loaded === false and zero Agent rows exist
      getState().conn = "connecting";
      getState().loaded = false;
      getState().features = [];
      getState().machines = [];
      getState().assistant = {
        machine_id: "computer",
        conversations: [{ machine_id: "computer", session_id: "agy-restored-chat", title: "Restored", cwd: "", status: "idle", assistant: true }],
      };
      getState().sessions = { "worker-box": [] };
      getState().sessionSummaries = [];
      getState().agentSummaries = [];
      getState().taskRows = {};

      // Already-matched restored Persona conversation resolves immediately
      expect(linkHref("conversation://restored-chat")).toBe("/persona/agy-restored-chat");
      // Unmatched target stays pending during conn === "connecting" AND during conn === "online", loaded === false,
      // even after runtimeSessions.load() publishes unrelated sessionSummaries before /machines settles.
      expect(conversationSchemePath(`conversation://${coldUuid}`)).toBeNull();
      expect(linkHref(`conversation://${coldUuid}`)).toBe(`/persona/${coldUuid}`);
      getState().conn = "online";
      getState().sessionSummaries = [
        { machine_id: "other-box", session_id: "unrelated-sess", title: "Other", cwd: "", status: "idle" },
      ];
      expect(conversationSchemePath(`conversation://${coldUuid}`)).toBeNull();
      expect(linkHref(`conversation://${coldUuid}`)).toBe(`/persona/${coldUuid}`);

      const ev = {
        defaultPrevented: false,
        button: 0,
        metaKey: false,
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        preventDefault() { ev.defaultPrevented = true; },
      };
      clickLink(ev as unknown as React.MouseEvent, `conversation://${coldUuid}`);
      expect(ev.defaultPrevented).toBe(true);
      expect(navigate).not.toHaveBeenCalled();

      applyCompleteSessions([
        { machine_id: "worker-box", session_id: coldSid, title: "Cold Agent", cwd: "", status: "idle", rev: 1 },
      ]);
      await vi.waitFor(() => {
        expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "session", mid: "worker-box", sid: coldSid }, false, null]);
      });
    } finally {
      rowHints.clear();
      Object.assign(getState(), prev);
      resetConversationLookupCache();
      resetConversationLookupRuntime();
      vi.unstubAllGlobals();
    }
  });

  it("reuses a state-keyed session index across repeated conversation-link resolutions (R4)", () => {
    resetConversationLookupCache();
    let scans = 0;
    const rawSummaries = Array.from({ length: 120 }, (_, i) => ({
      machine_id: "worker-box",
      session_id: `agy-sess-${i}`,
      title: `Session ${i}`,
      cwd: "",
      status: "idle" as const,
      rev: 1,
    }));
    const trackedSummaries = new Proxy(rawSummaries, {
      get(target, prop, receiver) {
        if (prop === Symbol.iterator) {
          scans += 1;
          return target[Symbol.iterator].bind(target);
        }
        return Reflect.get(target, prop, receiver);
      },
    });
    const baseState = {
      assistant: null,
      sessions: {},
      sessionSummaries: trackedSummaries,
      agentSummaries: [],
      taskRows: {},
      cardRowVersion: 1,
    };

    for (let i = 0; i < 120; i += 1) {
      const match = resolveConversationMatch({ sid: `sess-${i}` }, undefined, baseState);
      expect(match.matched).toBe(true);
      expect(match.target).toEqual({ kind: "agent", mid: "worker-box", sid: `agy-sess-${i}` });
      expect(match.row?.title).toBe(`Session ${i}`);
    }
    // Unrelated state snapshot copy sharing identical session references must reuse the index
    resolveConversationMatch({ sid: "sess-42" }, undefined, { ...baseState });
    expect(scans).toBe(1);

    // Replacing sessionSummaries invalidates and rebuilds once
    const nextSummaries = new Proxy([...rawSummaries], {
      get(target, prop, receiver) {
        if (prop === Symbol.iterator) {
          scans += 1;
          return target[Symbol.iterator].bind(target);
        }
        return Reflect.get(target, prop, receiver);
      },
    });
    resolveConversationMatch({ sid: "sess-1" }, undefined, { ...baseState, sessionSummaries: nextSummaries });
    expect(scans).toBe(2);
    resetConversationLookupCache();
  });

  it("fences late exact-lookup responses against account reset (rev) and surfaces a retryable toast on failure", async () => {
    const prev = {
      assistant: getState().assistant,
      sessions: getState().sessions,
      sessionSummaries: getState().sessionSummaries,
      agentSummaries: getState().agentSummaries,
      taskRows: getState().taskRows,
      cardRowVersion: getState().cardRowVersion,
      conn: getState().conn,
      loaded: getState().loaded,
      rev: getState().rev,
      features: getState().features,
      machines: getState().machines,
    };
    const exactPage = (sessions: unknown[]) => ({ sessions, remove: [], has_more: false, revision: "r1", total: sessions.length });
    resetConversationLookupCache();
    resetConversationLookupRuntime();
    clearConversationDeletions();
    rowHints.clear();
    vi.mocked(api).mockReset();
    vi.mocked(navigate).mockReset();
    toastMock.mockReset();
    vi.stubGlobal("matchMedia", (q: string) => ({ matches: q === NARROW, addEventListener() {}, removeEventListener() {} }));
    try {
      getState().conn = "online";
      getState().loaded = true;
      getState().rev = 10;
      getState().features = ["sessions_list", "sessions_lookup"];
      getState().machines = [{ id: "worker-box", name: "Worker", online: true }];

      // 1. Account reset while exact lookup is in flight must discard late hit and cancel navigation
      const resetUuid = "a1a1a1a1-2222-3333-4444-555555555555";
      const resetSid = `agy-${resetUuid}`;
      let resolveOld!: (v: ReturnType<typeof exactPage>) => void;
      vi.mocked(api).mockImplementation((path: string) => {
        if (path.includes(`session_id=${resetUuid}`)) {
          return new Promise((res) => { resolveOld = res; });
        }
        return Promise.resolve(exactPage([]));
      });
      const makeEv = (extra: Record<string, unknown> = {}) => {
        const ev = {
          defaultPrevented: false,
          button: 0,
          metaKey: false,
          ctrlKey: false,
          shiftKey: false,
          altKey: false,
          preventDefault() { ev.defaultPrevented = true; },
          ...extra,
        };
        return ev as unknown as React.MouseEvent;
      };
      expect(isPendingConversationLink(`conversation://${resetUuid}`)).toBe(true);
      const lookupPromise = lookupConversationScheme({ sid: resetUuid }, undefined, "click");
      clickLink(makeEv(), `conversation://${resetUuid}`);
      await vi.waitFor(() => expect(typeof resolveOld).toBe("function"));

      // Simulate account reset (clears rowHints and increments rev)
      rowHints.clear();
      getState().rev = 11;
      resolveOld(exactPage([{ machine_id: "worker-box", session_id: resetSid, title: "Old Account", cwd: "", status: "idle" }]));
      expect(await lookupPromise).toBe("stale");
      await new Promise((r) => setTimeout(r, 15));
      expect(rowHints.size).toBe(0);
      expect(navigate).not.toHaveBeenCalled();

      // 2. Transient lookup error surfaces an error toast, and clicking again immediately retries (bypassing error cooldown) and navigates
      const retryUuid = "b2b2b2b2-2222-3333-4444-555555555555";
      const retrySid = `agy-${retryUuid}`;
      let fail = true;
      vi.mocked(api).mockImplementation((path: string) => {
        if (fail) return Promise.reject(new Error("hub down"));
        if (path.includes(`session_id=${retrySid}`)) {
          return Promise.resolve(exactPage([{ machine_id: "worker-box", session_id: retrySid, title: "Recovered", cwd: "", status: "idle" }]));
        }
        return Promise.resolve(exactPage([]));
      });
      clickLink(makeEv(), `conversation://${retryUuid}`);
      await vi.waitFor(() => expect(toastMock).toHaveBeenCalledTimes(1));
      const [, tone] = toastMock.mock.calls[0] as [string, string];
      expect(tone).toBe("error");

      fail = false;
      clickLink(makeEv(), `conversation://${retryUuid}`);
      await vi.waitFor(() => {
        expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "session", mid: "worker-box", sid: retrySid }, false, null]);
      });

      // 3. Pending modifier-click, middle-click (auxClickLink), and keyboard Enter (activatePendingLink) open resolved target
      const modUuid = "c3c3c3c3-2222-3333-4444-555555555555";
      const modSid = `agy-${modUuid}`;
      vi.mocked(api).mockImplementation((path: string) => {
        if (path.includes(`session_id=${modSid}`)) {
          return Promise.resolve(exactPage([{ machine_id: "worker-box", session_id: modSid, title: "Tab Agent", cwd: "", status: "idle" }]));
        }
        return Promise.resolve(exactPage([]));
      });
      const fakeTab = { opener: {} as unknown, closed: false, location: { href: "" }, close: vi.fn() };
      vi.stubGlobal("window", { open: vi.fn(() => fakeTab) });
      const modEv = makeEv({ metaKey: true });
      clickLink(modEv, `conversation://${modUuid}`);
      expect(modEv.defaultPrevented).toBe(true);
      expect(fakeTab.opener).toBeNull();
      await vi.waitFor(() => expect(fakeTab.location.href).toBe(`/s/worker-box/${modSid}`));

      // Middle-click on another pending link opens in new tab
      const midUuid = "d4d4d4d4-2222-3333-4444-555555555555";
      const midSid = `agy-${midUuid}`;
      vi.mocked(api).mockImplementation((path: string) => {
        if (path.includes(`session_id=${midSid}`)) {
          return Promise.resolve(exactPage([{ machine_id: "worker-box", session_id: midSid, title: "Mid Agent", cwd: "", status: "idle" }]));
        }
        return Promise.resolve(exactPage([]));
      });
      const fakeMidTab = { opener: {} as unknown, closed: false, location: { href: "" }, close: vi.fn() };
      vi.stubGlobal("window", { open: vi.fn(() => fakeMidTab) });
      const midEv = makeEv({ button: 1 });
      auxClickLink(midEv, `conversation://${midUuid}`);
      expect(midEv.defaultPrevented).toBe(true);
      await vi.waitFor(() => expect(fakeMidTab.location.href).toBe(`/s/worker-box/${midSid}`));

      // Keyboard Enter on a pending link resolves and navigates
      const keyUuid = "e5e5e5e5-2222-3333-4444-555555555555";
      const keySid = `agy-${keyUuid}`;
      vi.mocked(api).mockImplementation((path: string) => {
        if (path.includes(`session_id=${keySid}`)) {
          return Promise.resolve(exactPage([{ machine_id: "worker-box", session_id: keySid, title: "Key Agent", cwd: "", status: "idle" }]));
        }
        return Promise.resolve(exactPage([]));
      });
      const keyEv = {
        key: "Enter",
        defaultPrevented: false,
        metaKey: false,
        ctrlKey: false,
        shiftKey: false,
        altKey: false,
        preventDefault() { keyEv.defaultPrevented = true; },
      };
      activatePendingLink(keyEv as unknown as React.KeyboardEvent, `conversation://${keyUuid}`);
      expect(keyEv.defaultPrevented).toBe(true);
      await vi.waitFor(() => {
        expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "session", mid: "worker-box", sid: keySid }, false, null]);
      });

      // 4. Rapid Cmd-clicks on two pending links resolve both tabs independently, and closing a pre-opened tab does not hijack the current tab
      const tab1Uuid = "f6f6f6f6-2222-3333-4444-555555555555";
      const tab1Sid = `agy-${tab1Uuid}`;
      const tab2Uuid = "17171717-2222-3333-4444-555555555555";
      const tab2Sid = `agy-${tab2Uuid}`;
      const closedUuid = "28282828-2222-3333-4444-555555555555";
      const closedSid = `agy-${closedUuid}`;
      const navCallsBefore = vi.mocked(navigate).mock.calls.length;
      const fakeTab1 = { opener: {} as unknown, closed: false, location: { href: "" }, close: vi.fn() };
      const fakeTab2 = { opener: {} as unknown, closed: false, location: { href: "" }, close: vi.fn() };
      const fakeClosedTab = { opener: {} as unknown, closed: false, location: { href: "" }, close: vi.fn() };
      let resolveClosed!: (v: ReturnType<typeof exactPage>) => void;
      vi.mocked(api).mockImplementation((path: string) => {
        if (path.includes(`session_id=${tab1Sid}`)) {
          return Promise.resolve(exactPage([{ machine_id: "worker-box", session_id: tab1Sid, title: "Tab 1", cwd: "", status: "idle" }]));
        }
        if (path.includes(`session_id=${tab2Sid}`)) {
          return Promise.resolve(exactPage([{ machine_id: "worker-box", session_id: tab2Sid, title: "Tab 2", cwd: "", status: "idle" }]));
        }
        if (path.includes(`session_id=${closedSid}`)) {
          return new Promise((r) => { resolveClosed = r; });
        }
        return Promise.resolve(exactPage([]));
      });
      const tabQueue = [fakeTab1, fakeTab2, fakeClosedTab];
      vi.stubGlobal("window", { open: vi.fn(() => tabQueue.shift() ?? null) });
      clickLink(makeEv({ metaKey: true }), `conversation://${tab1Uuid}`);
      clickLink(makeEv({ metaKey: true }), `conversation://${tab2Uuid}`);
      await vi.waitFor(() => {
        expect(fakeTab1.location.href).toBe(`/s/worker-box/${tab1Sid}`);
        expect(fakeTab2.location.href).toBe(`/s/worker-box/${tab2Sid}`);
      });
      expect(fakeTab1.close).not.toHaveBeenCalled();

      clickLink(makeEv({ metaKey: true }), `conversation://${closedUuid}`);
      await vi.waitFor(() => expect(typeof resolveClosed).toBe("function"));
      fakeClosedTab.closed = true;
      resolveClosed(exactPage([{ machine_id: "worker-box", session_id: closedSid, title: "Closed Tab", cwd: "", status: "idle" }]));
      await new Promise((r) => setTimeout(r, 15));
      expect(fakeClosedTab.location.href).toBe("");
      expect(vi.mocked(navigate).mock.calls.length).toBe(navCallsBefore);

      // 5. Machine roster change mid-request without bumping rev does not accept a stale miss or fall back to Persona;
      //    instead it returns "rescope", retries on the updated machine scope, and finds the target on the new machine.
      const rescopeUuid = "39393939-2222-3333-4444-555555555555";
      const rescopeSid = `agy-${rescopeUuid}`;
      let releaseFirst: (() => void) | undefined;
      let holdFirst = true;
      vi.mocked(api).mockImplementation((path: string) => {
        if (path.includes("machine_id=extra-box") && path.includes(`session_id=${rescopeSid}`)) {
          return Promise.resolve(exactPage([{ machine_id: "extra-box", session_id: rescopeSid, title: "New Machine Agent", cwd: "", status: "idle" }]));
        }
        if (holdFirst && path.includes("machine_id=worker-box") && path.includes(rescopeUuid)) {
          holdFirst = false;
          return new Promise((resolve) => {
            releaseFirst = () => resolve(exactPage([]));
          });
        }
        return Promise.resolve(exactPage([]));
      });
      clickLink(makeEv(), `conversation://${rescopeUuid}`);
      await vi.waitFor(() => expect(typeof releaseFirst).toBe("function"));
      const joinedRescope = lookupConversationScheme({ sid: rescopeUuid }, undefined, "click");
      // Replace machines array (simulating a machines push) while keeping rev unchanged
      getState().machines = [
        ...getState().machines,
        { id: "extra-box", name: "Extra", online: true },
      ];
      releaseFirst!();
      expect(await joinedRescope).toBe("rescope");
      await vi.waitFor(() => {
        expect(vi.mocked(navigate).mock.calls.at(-1)).toEqual([{ name: "session", mid: "extra-box", sid: rescopeSid }, false, null]);
      });

      // 6. Failed modifier-click lookup notifies with an error toast BEFORE closing the pre-opened blank tab
      const failTabUuid = "4a4a4a4a-2222-3333-4444-555555555555";
      vi.mocked(api).mockRejectedValue(new Error("hub offline"));
      const events: string[] = [];
      toastMock.mockClear();
      toastMock.mockImplementation(() => {
        events.push("toast");
      });
      const fakeFailTab = {
        opener: {} as unknown,
        closed: false,
        location: { href: "" },
        close: vi.fn(() => {
          fakeFailTab.closed = true;
          events.push("close");
        }),
      };
      vi.stubGlobal("window", { open: vi.fn(() => fakeFailTab) });
      clickLink(makeEv({ metaKey: true }), `conversation://${failTabUuid}`);
      await vi.waitFor(() => expect(fakeFailTab.close).toHaveBeenCalledTimes(1));
      expect(toastMock).toHaveBeenCalledTimes(1);
      expect(events).toEqual(["toast", "close"]);

      // 7. Non-reactive direct linkHref() caller renders operable fallback href="/persona/<id>", and Cmd-clicking it
      //    after prefetch resolves opens the resolved /s/<mid>/<sid> URL rather than the stale fallback href.
      const staleDomUuid = "5b5b5b5b-2222-3333-4444-555555555555";
      const staleDomSid = `agy-${staleDomUuid}`;
      expect(linkHref(`conversation://${staleDomUuid}`)).toBe(`/persona/${staleDomUuid}`);
      expect(conversationSchemePath(`conversation://${staleDomUuid}`)).toBeNull();
      rememberSessionRow({ machine_id: "worker-box", session_id: staleDomSid, title: "Resolved Agent", cwd: "", status: "idle" });
      const openedUrls: string[] = [];
      vi.stubGlobal("window", {
        open: vi.fn((u: string) => {
          openedUrls.push(u);
          return { closed: false };
        }),
      });
      class FakeAnchor {
        getAttribute(name: string) {
          return name === "href" ? `/persona/${staleDomUuid}` : null;
        }
      }
      vi.stubGlobal("HTMLAnchorElement", FakeAnchor);
      const staleModEv = makeEv({ metaKey: true, currentTarget: new FakeAnchor() });
      clickLink(staleModEv, `conversation://${staleDomUuid}`);
      expect(staleModEv.defaultPrevented).toBe(true);
      expect(openedUrls).toEqual([`/s/worker-box/${staleDomSid}`]);
    } finally {
      rowHints.clear();
      clearConversationDeletions();
      Object.assign(getState(), prev);
      resetConversationLookupCache();
      resetConversationLookupRuntime();
      vi.unstubAllGlobals();
    }
  });
});
