// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import { setToken } from "../lib/api";
import type { Session } from "../lib/types";
import { loadMarkdown } from "../ui/MarkdownOnDemand";
import { ShareError, SharesClient } from "./client";
import { SharingModel } from "./model";
import SharingDialog, { formatTimeRange, PlainMessage, selectedCount, sharingError } from "./SharingDialog";
import type { ShareMetadata } from "./types";
const response = (data: unknown, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });
const now = () => new Date(Date.now() + 600000).toISOString();
const share = (patch: Partial<ShareMetadata> = {}): ShareMetadata => ({ share_id: "share-1", revision: 1, content_version: 1, selection: { mode: "all", count: 101 }, include_future: false, show_tools: false, created_at: new Date().toISOString(), updated_at: new Date().toISOString(), expires_at: now(), status: "active", publication_status: "frozen", pause_reason: null, ...patch });
function setup(fetch: typeof globalThis.fetch) { vi.stubGlobal("fetch", fetch); const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => true); return new SharingModel(client, () => {}); }
beforeAll(() => loadMarkdown());
beforeEach(() => setToken("synthetic-credential-a"));
afterEach(() => { vi.unstubAllGlobals(); setToken(""); localStorage.removeItem("persona.share.open_at"); });
describe("sharing uses the frozen HTTP contract", () => {
  it("pins explicit authority, never retries creation, and fences credential A/B/A", async () => {
    let finish!: (res: Response) => void; let current = true;
    const fetch = vi.fn<typeof globalThis.fetch>(() => new Promise((resolve) => { finish = resolve; })); vi.stubGlobal("fetch", fetch);
    const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => current);
    const list = client.list(); const init = fetch.mock.calls[0][1]!;
    expect(init).toMatchObject({ credentials: "omit", cache: "no-store", redirect: "error" });
    expect(init.headers).toMatchObject({ Authorization: "Bearer synthetic-credential-a", "X-Persona-Manager": "assistant-synthetic" });
    setToken("synthetic-credential-b"); setToken("synthetic-credential-a"); finish(response({ shares: [] })); await expect(list).rejects.toMatchObject({ code: "scope_changed" });
    current = false; await expect(client.list()).rejects.toMatchObject({ code: "scope_changed" }); expect(fetch).toHaveBeenCalledTimes(1); client.dispose();
  });
  it("uses the existing CSPRNG UUID fallback when an HTTP app has no crypto.randomUUID", async () => {
    const real = crypto; vi.stubGlobal("crypto", { getRandomValues: (a: Uint8Array) => real.getRandomValues(a) });
    const fetch = vi.fn<typeof globalThis.fetch>(async () => response({ share: share(), public_url: `https://share.example.test/share/${"A".repeat(64)}` })); vi.stubGlobal("fetch", fetch);
    const client = new SharesClient("assistant-synthetic", "computer-synthetic", "session-synthetic", () => true);
    await client.create({ snapshot_id: "snapshot-1", snapshot_version: "version-1", selection: { mode: "all" }, include_future: false, show_tools: false, expires_in_days: 3 }, { sensitive_content: true, policy_version: 1, preview_id: "preview" });
    expect(JSON.parse(String(fetch.mock.calls[0][1]?.body)).client_request_id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/); client.dispose();
  });
  it("renders safe Markdown in share previews: GFM features work, raw HTML stays text, only http/https links, no remote images", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const sampleMarkdown = [
      "## Heading",
      "",
      "Some **bold**, *italic*, and `inlineCode`.",
      "",
      "- list item one",
      "- list item two",
      "",
      "> quoted line",
      "",
      "| Col A | Col B |",
      "| --- | --- |",
      "| val1 | val2 |",
      "",
      "```ts",
      "const x = 1;",
      "```",
      "",
      "[Safe HTTPS](https://example.test/docs) [Safe HTTP](http://example.test/info)",
      "[Bad JS](javascript:alert(1)) [Bad Mail](mailto:user@example.test) [Bad App](persona://session/m/s) [Bad Rel](/etc/passwd)",
      "![Remote tracker](https://tracker.example.test/pixel.png)",
      "<script>window.__xss=1</script><img src=x onerror=alert(1)><b>rawHtml</b>",
    ].join("\n");

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(PlainMessage, { message: { message_id: "md-1", role: "assistant", text: sampleMarkdown } })));
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });

      expect(host.querySelector("h2")?.textContent).toBe("Heading");
      expect(host.querySelector("strong")?.textContent).toBe("bold");
      expect(host.querySelector("em")?.textContent).toBe("italic");
      expect([...host.querySelectorAll("code")].some((el) => el.textContent === "inlineCode")).toBe(true);
      expect(host.querySelector("pre code")?.textContent).toContain("const x = 1;");
      expect(host.querySelectorAll("ul li").length).toBe(2);
      expect(host.querySelector("blockquote")?.textContent).toContain("quoted line");
      expect(host.querySelectorAll("table td").length).toBe(2);

      // Only http/https links render as <a>.
      const links = [...host.querySelectorAll("a")].map((a) => a.getAttribute("href"));
      expect(links).toEqual(["https://example.test/docs", "http://example.test/info"]);
      for (const a of host.querySelectorAll("a")) {
        expect(a.getAttribute("rel")).toContain("noopener");
      }

      // No remote images or raw HTML elements rendered.
      expect(host.querySelectorAll("img").length).toBe(0);
      expect(host.querySelectorAll("script").length).toBe(0);
      expect(host.querySelectorAll("b").length).toBe(0);
      expect(host.textContent).toContain("[Remote tracker]");
      expect(host.textContent).toContain("Bad JS");
      expect(host.textContent).toContain("Bad Mail");
      expect(host.textContent).toContain("Bad App");
      expect(host.textContent).toContain("<script>");
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it("labels preview assistant messages with the Persona name or the generic Agent word by kind", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const message = { message_id: "p-1", role: "assistant" as const, text: "I use seed-lite." };
    try {
      await act(async () => root.render(createElement(PlainMessage, { message, kind: "assistant" })));
      expect(host.querySelector(".share-label")?.textContent).toBe("Persona");
      await act(async () => root.render(createElement(PlainMessage, { message, kind: "assistant", assistantName: "Nova" })));
      expect(host.querySelector(".share-label")?.textContent).toBe("Nova");
      await act(async () => root.render(createElement(PlainMessage, { message, kind: "agent" })));
      expect(host.querySelector(".share-label")?.textContent).toBe("Agent");
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it("renders only non-empty tool results in the authenticated share preview", async () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n("en");
    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    const message = {
      message_id: "exec-1",
      role: "assistant" as const,
      text: "Done.",
      execution: [
        // Completed Codex MCP call whose result had no publishable text: the
        // server records empty/whitespace-only result entries (completed-empty marker).
        { kind: "tool" as const, tool_id: "t-image", name: "mcp__example__frame", arguments: "{}", results: [{ text: "" }, { text: "\n" }] },
        { kind: "tool" as const, tool_id: "t-ok", name: "Bash", arguments: '{"command":"echo ok"}', results: [{ text: "ok output" }] },
        // Genuinely pending call with no result record.
        { kind: "tool" as const, tool_id: "t-pending", name: "Bash", arguments: '{"command":"sleep"}' },
      ],
    };
    try {
      await act(async () => root.render(createElement(PlainMessage, { message })));
      // The work disclosure is folded and mounts its panel on click.
      const toggle = host.querySelector<HTMLButtonElement>(".share-work button");
      expect(toggle).not.toBeNull();
      await act(async () => { toggle?.click(); await Promise.resolve(); });
      for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });

      const pres = [...host.querySelectorAll("pre")].map((el) => el.textContent ?? "");
      expect(pres).toContain("ok output");
      // Empty and whitespace-only marker results (and the pending call) must not
      // produce an empty/blank result block; the preview filters with trim().
      expect(pres.some((text) => text.trim().length === 0)).toBe(false);
      expect(host.textContent).toContain("mcp__example__frame");
      expect(host.textContent).toContain("ok output");
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it.each([
    { lang: "en", kind: "agent", message: "Couldn't retrieve a copy of this link. Your previously shared links were kept." },
    { lang: "zh-Hans", kind: "assistant", message: "无法取回这个链接。此前分享的链接已保留。" },
    { lang: "ja", kind: "agent", message: "このリンクを取得できませんでした。共有済みのリンクは保持されています。" },
  ] as const)("explains a link recovery conflict in $lang", async ({ lang, kind, message }) => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    await initI18n(lang);
    const session = { machine_id: "computer-synthetic", session_id: "session-synthetic", manager: "assistant-synthetic" } as Session;
    const issuePath = `/api/v1/${kind}-shares/share-1/link`;
    let errorCode = "share_link_unrecoverable";
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (init?.method === "POST" && String(url).endsWith(issuePath)) {
        return response({ code: errorCode }, 409);
      }
      return response({ shares: [share()] });
    });
    vi.stubGlobal("fetch", fetch);

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(createElement(SharingDialog, { session, targetKind: kind, onClose: () => {} })));
      const issueButton = await vi.waitFor(() => {
        const button = document.querySelector<HTMLButtonElement>('[data-sharing-issue-link="share-1"]');
        expect(button).not.toBeNull();
        return button!;
      });
      await act(async () => issueButton.click());
      await vi.waitFor(() => expect(document.querySelector('[role="alert"]')?.textContent).toContain(message));
      expect(document.querySelector('[role="alert"]')?.textContent).not.toContain(errorCode);
      expect(document.querySelector("[data-sharing-link], [data-sharing-legacy-issued]")).toBeNull();

      errorCode = "unrecognized_share_error";
      await act(async () => issueButton.click());
      await vi.waitFor(() => expect(document.querySelector('[role="alert"]')?.textContent).toContain(sharingError("failure")));
      expect(document.querySelector('[role="alert"]')?.textContent).not.toContain(errorCode);
      expect(fetch.mock.calls.filter(([url, init]) => init?.method === "POST" && String(url).endsWith(issuePath))).toHaveLength(2);
    } finally {
      await act(async () => root.unmount());
      host.remove();
      await initI18n("zh-Hans");
    }
  });

  it("counts a selection against the complete catalog and names a time range once per day", () => {
    const c = { total_messages: 10, messages: [{ message_id: "a" }, { message_id: "b" }] };
    expect(selectedCount(c, { mode: "all" })).toBe(10);
    expect(selectedCount(c, { mode: "individual", message_ids: ["a"] })).toBe(1);
    expect(selectedCount(c, { mode: "from", from_message_id: "b" })).toBe(9);
    expect(selectedCount(c, { mode: "from", from_message_id: "missing" })).toBeNull();
    expect(formatTimeRange(null, null)).toBe("");
    const day = "2026-12-08T10:00:00Z";
    expect(formatTimeRange(day, day)).not.toContain("–");
  });

  it("accepts valid same-origin share URLs while still rejecting invalid shapes", async () => {
    const sameOriginLink = `${location.origin}/share/${"A".repeat(64)}`;
    const fetch = vi.fn<typeof globalThis.fetch>(async (url, init) => {
      if (String(url).endsWith("/link") && init?.method === "POST") {
        if (String(url).includes("/bad-path/")) {
          return response({ share: share({ share_id: "bad-path" }), public_url: "https://share.example.com/not-share/short" });
        }
        return response({ share: share({ share_id: "same-origin" }), public_url: sameOriginLink });
      }
      return response({
        shares: [
          share({ share_id: "same-origin", public_url: sameOriginLink }),
          share({ share_id: "bad-path", public_url: "https://share.example.com/not-share/short" }),
          share({ share_id: "bad-query", public_url: `https://share.example.com/share/${"C".repeat(64)}?x=1` }),
          share({ share_id: "good", public_url: `https://share.example.com/share/${"B".repeat(64)}` }),
        ],
      });
    });
    const model = setup(fetch);
    await model.list();
    expect(model.state.shares.find((s) => s.share_id === "same-origin")?.public_url).toBe(sameOriginLink);
    expect(model.state.shares.find((s) => s.share_id === "bad-path")?.public_url).toBeUndefined();
    expect(model.state.shares.find((s) => s.share_id === "bad-query")?.public_url).toBeUndefined();
    expect(model.state.shares.find((s) => s.share_id === "good")?.public_url).toBe(`https://share.example.com/share/${"B".repeat(64)}`);
    await model.issueLink("same-origin");
    expect(model.state.error).toBeNull();
    expect(model.state.shares.find((s) => s.share_id === "same-origin")?.public_url).toBe(sameOriginLink);
    await model.issueLink("bad-path");
    expect(model.state.error).toBe("invalid_response");
    expect(model.state.shares.find((s) => s.share_id === "bad-path")?.public_url).toBeUndefined();
    model.dispose();
  });

  it("ignores stale morePreview completions and errors after options change and a new preview starts", async () => {
    const expires = now();
    let previewCount = 0;
    const pageRequests: { previewId: string; resolve: (p: unknown) => void; reject: (e: unknown) => void }[] = [];
    const client = {
      targetKind: "agent" as const,
      valid: () => true,
      dispose: () => {},
      site: async () => ({ origin: "https://share.example.test", source: "settings", ready: true, http: false, private_network: false, can_edit: true }),
      list: async () => ({ shares: [] }),
      catalog: async () => ({
        can_share: true, reason: null, can_include_future: false,
        snapshot_id: "snap-1", snapshot_version: "v1", expires_at: expires, complete: true,
        messages: [{ message_id: "m2", role: "user" as const, text: "hi", selectable: true }], next_cursor: null,
      }),
      preview: async () => {
        previewCount++;
        return {
          preview_id: `prev-${previewCount}`, expires_at: expires, policy_version: 1,
          selected_count: 2, omitted_count: 0,
          messages: [{ message_id: `m-new-${previewCount}`, role: "user" as const, text: "latest" }],
          next_cursor: `cur-${previewCount}`,
        };
      },
      previewPage: (previewId: string) => new Promise((resolve, reject) => { pageRequests.push({ previewId, resolve, reject }); }),
    };
    const model = new SharingModel(client as unknown as SharesClient, () => {});
    await model.open();
    await model.preview();

    const staleMore = model.morePreview();
    expect(model.state.loadingOlderPreview).toBe(true);
    expect(pageRequests).toHaveLength(1);

    // User changes policy options, invalidating prev-1, generates prev-2, and starts loading older messages on prev-2.
    model.change({ showTools: true });
    await model.preview();
    const freshMore = model.morePreview();
    expect(model.state.loadingOlderPreview).toBe(true);
    expect(pageRequests).toHaveLength(2);

    // Stale prev-1 pagination rejects; it must not clear prev-2's loading flag or set an error on prev-2.
    pageRequests[0]!.reject(new ShareError("expired"));
    await staleMore;
    expect(model.state.loadingOlderPreview).toBe(true);
    expect(model.state.error).toBeNull();

    pageRequests[1]!.resolve({
      preview_id: "prev-2", expires_at: expires, policy_version: 1,
      selected_count: 2, omitted_count: 0,
      messages: [{ message_id: "m-old-2", role: "user", text: "older" }],
      next_cursor: null,
    });
    await freshMore;
    expect(model.state.loadingOlderPreview).toBe(false);
    expect(model.state.error).toBeNull();
    expect(model.state.preview?.messages.map((m) => m.message_id)).toEqual(["m-old-2", "m-new-2"]);
    model.dispose();
  });

  it("resets loadingMoreSealed and fences stale sealed pagination when switching shares", async () => {
    const shareA = share({ share_id: "share-a" });
    const shareB = share({ share_id: "share-b" });
    const pendingPages: { id: string; resolve: (p: unknown) => void; reject: (e: unknown) => void }[] = [];
    const client = {
      targetKind: "agent" as const,
      valid: () => true,
      dispose: () => {},
      get: async (id: string) => ({ share: id === "share-a" ? shareA : shareB, can_widen: false, reason: null }),
      messages: (id: string, cursor?: string) => {
        if (!cursor) {
          return Promise.resolve({
            revision: 1, content_version: 1,
            messages: [{ message_id: `${id}-m1`, role: "user" as const, text: "first" }],
            next_cursor: `${id}-cur-2`,
          });
        }
        return new Promise((resolve, reject) => { pendingPages.push({ id, resolve, reject }); });
      },
    };
    const model = new SharingModel(client as unknown as SharesClient, () => {});
    await model.edit("share-a");
    const staleMore = model.moreSealed();
    expect(model.state.loadingMoreSealed).toBe(true);

    // Leaving Share A clears loadingMoreSealed so Share B can paginate immediately.
    model.closeEdit();
    expect(model.state.loadingMoreSealed).toBe(false);

    await model.edit("share-b");
    const freshMore = model.moreSealed();
    expect(model.state.loadingMoreSealed).toBe(true);
    expect(pendingPages).toHaveLength(2);

    pendingPages[0]!.reject(new ShareError("failure"));
    await staleMore;
    expect(model.state.loadingMoreSealed).toBe(true);
    expect(model.state.error).toBeNull();

    pendingPages[1]!.resolve({
      revision: 1, content_version: 1,
      messages: [{ message_id: "share-b-m2", role: "assistant", text: "second" }],
      next_cursor: null,
    });
    await freshMore;
    expect(model.state.loadingMoreSealed).toBe(false);
    expect(model.state.error).toBeNull();
    expect(model.state.sealed?.messages.map((m) => m.message_id)).toEqual(["share-b-m1", "share-b-m2"]);
    model.dispose();
  });

  it("resets loadingMoreCatalog and fences stale catalog pagination across refreshCatalog", async () => {
    const expires = now();
    let snapSeq = 0;
    const pendingPages: { snapshotId: string; resolve: (p: unknown) => void; reject: (e: unknown) => void }[] = [];
    const client = {
      targetKind: "agent" as const,
      valid: () => true,
      dispose: () => {},
      site: async () => ({ origin: "https://share.example.test", source: "settings", ready: true, http: false, private_network: false, can_edit: true }),
      list: async () => ({ shares: [] }),
      catalog: (snapshotId?: string, cursor?: string) => {
        if (!cursor) {
          snapSeq++;
          return Promise.resolve({
            can_share: true, reason: null, can_include_future: false,
            snapshot_id: `snap-${snapSeq}`, snapshot_version: "v1", expires_at: expires, complete: true,
            messages: [{ message_id: `s${snapSeq}-m1`, role: "user" as const, text: "one", selectable: true }],
            next_cursor: `cur-${snapSeq}`,
          });
        }
        return new Promise((resolve, reject) => { pendingPages.push({ snapshotId: snapshotId!, resolve, reject }); });
      },
    };
    const model = new SharingModel(client as unknown as SharesClient, () => {});
    await model.open();
    const staleMore = model.moreCatalog();
    expect(model.state.loadingMoreCatalog).toBe(true);

    await model.refreshCatalog();
    expect(model.state.loadingMoreCatalog).toBe(false);

    const freshMore = model.moreCatalog();
    expect(model.state.loadingMoreCatalog).toBe(true);
    expect(pendingPages).toHaveLength(2);

    pendingPages[0]!.reject(new ShareError("revision_conflict"));
    await staleMore;
    expect(model.state.loadingMoreCatalog).toBe(true);
    expect(model.state.error).toBeNull();

    pendingPages[1]!.resolve({
      can_share: true, reason: null, can_include_future: false,
      snapshot_id: "snap-2", snapshot_version: "v1", expires_at: expires, complete: true,
      messages: [{ message_id: "s2-m2", role: "assistant", text: "two", selectable: true }],
      next_cursor: null,
    });
    await freshMore;
    expect(model.state.loadingMoreCatalog).toBe(false);
    expect(model.state.error).toBeNull();
    expect(model.state.catalog?.messages.map((m) => m.message_id)).toEqual(["s2-m1", "s2-m2"]);
    model.dispose();
  });

});
