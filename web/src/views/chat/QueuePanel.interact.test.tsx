// @vitest-environment jsdom
// The queued messages at the top of the composer, as cindy's pending queue (#5327): each row's actions and the hub
// requests they make, reordering from the handle by keyboard and by dragging, the fold past four rows, Send now at one
// press, relayed rows and their delivery action, and the quote previews for queued messages (#27291).
// The markup checks are in ChatDock.test.tsx.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { api, ApiError, setToken } from "../../lib/api";
import { getQuotes, onDraftEvent, setQuotes, withQuoteBlock, type DraftEvent } from "../../lib/drafts";
import type { Session } from "../../lib/types";
import { resetSignedURLCache } from "../../lib/url-sign";
import { mockUrlSignResponse } from "../../test/url-sign-fixture";
import { QueuePanel } from "../shell/chat/QueuePanel";

vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api: vi.fn() }));
const calls = () => vi.mocked(api).mock.calls.map(([path, init]) => [path, (init as { json?: unknown } | undefined)?.json]);

const session = { machine_id: "m", session_id: "s", agent: "claude", state: "working", cwd: "/tmp/x", queued: ["第一条", "第二条", "第三条"] } as unknown as Session;

let host: HTMLDivElement;
let root: Root;
const render = (ui: React.ReactNode) => act(() => root.render(ui));

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  vi.mocked(api).mockReset();
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

const rows = () => [...host.querySelectorAll<HTMLElement>("[data-queue-row]")];
const texts = () => rows().map((r) => r.querySelector("[data-queue-row-body]")!.textContent);
const within = (row: number, sel: string) => rows()[row].querySelector<HTMLElement>(sel)!;
const click = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("click", { bubbles: true })));
const key = (el: Element, k: string) => act(() => el.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })));
const settle = () => act(() => new Promise((r) => setTimeout(r, 0)));

describe("QueuePanel row actions", () => {
  it("returns to its own preview editor after deleting a queued message", async () => {
    const { registerPreviewEditor } = await import("../../lib/dock-focus");
    vi.stubGlobal("matchMedia", (query: string) => ({ matches: query.includes("fine"), addEventListener() {} }));
    vi.mocked(api).mockResolvedValue({ queue: session.queued });
    render(<>
      <textarea data-composer-input="" />
      <div>
        <div data-composer-top=""><QueuePanel session={session} draftKey="qp-preview" canEdit /></div>
        <div data-composer-input="" tabIndex={0} />
      </div>
    </>);
    const edit = vi.fn();
    const unregister = registerPreviewEditor(host.querySelector<HTMLElement>("div[data-composer-input]")!, edit);
    try {
      click(within(0, "[data-queue-delete]"));
      await settle();
      expect(edit).toHaveBeenCalledTimes(1);
    } finally {
      unregister();
      vi.unstubAllGlobals();
    }
  });

  it("keeps unconfirmed rows reviewable and hides only the next unsent input on Send now", async () => {
    const runtime: Session = {
      ...session, agent: "agy", source_kind: "runtime", capabilities: { queue_edit: true, queue_send_now: true },
      queued: ["Earlier", "Next", "Later"], queued_unconfirmed: [0, 2],
    };
    vi.mocked(api).mockResolvedValue({});
    render(<QueuePanel session={runtime} draftKey="qp-review" canEdit />);
    expect(host.querySelector("[data-queue-header]")?.textContent).toContain(t("chat-queuepanel.status_short"));
    expect(within(0, "[data-send-now]")).toBeNull();
    expect(within(0, "[data-queue-edit]")).not.toBeNull();
    expect(within(2, "[data-queue-delete]")).not.toBeNull();
    expect(rows()[0].getAttribute("aria-label")).toContain(t("chat-queuepanel.unconfirmed"));
    click(within(1, "[data-send-now]"));
    await settle();
    expect(texts()).toEqual(["Earlier", "Later"]);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
  });

  it("binds a review edit to the displayed queue even for identical photo-only rows", async () => {
    vi.mocked(api).mockResolvedValue({ queue: ["", ""] });
    const runtime: Session = { ...session, agent: "agy", source_kind: "runtime", capabilities: { queue_edit: true },
      queued: ["", ""], queued_unconfirmed: [0] };
    render(<QueuePanel session={runtime} draftKey="qp-stale-review" canEdit />);
    click(within(0, "[data-queue-delete]"));
    await settle();
    expect(calls()).toEqual([["/sessions/m/s/queue", { keep: [1], expected_queue: ["", ""], expected_unconfirmed: [0] }]]);
  });

  it("pulls a message back to edit or deletes it, re-queueing the others in order", async () => {
    vi.mocked(api).mockResolvedValue({ queue: ["第一条", "第二条", "第三条"] });
    render(<QueuePanel session={session} draftKey="qp-edit" canEdit />);
    click(within(1, "[data-queue-edit]"));
    await settle();
    render(<QueuePanel session={{ ...session, queued: ["第一条", "第三条"] }} draftKey="qp-edit" canEdit />);
    click(within(1, "[data-queue-delete]"));
    await settle();
    expect(calls()).toEqual([
      ["/sessions/m/s/queue", { keep: [0, 2] }],
      ["/sessions/m/s/queue", { keep: [0] }],
    ]);
  });

  it("hides deleted rows immediately, hides the whole panel when deleting the last item, and rolls back on failure", async () => {
    let rejectDelete!: (e: Error) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise((_r, rej) => { rejectDelete = rej; }));
    render(<QueuePanel session={{ ...session, queued: ["唯一一条"] }} draftKey="qp-del-last" canEdit />);
    expect(rows()).toHaveLength(1);
    click(within(0, "[data-queue-delete]"));
    // Hidden immediately at 0ms before HTTP resolves, while keeping rollback active on failure.
    expect(rows()).toHaveLength(0);
    expect(host.querySelector("[data-queue-panel]")).toBeNull();
    rejectDelete(new Error("boom"));
    await settle();
    expect(texts()).toEqual(["唯一一条"]);

    let resolveDelete!: (v: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise((r) => { resolveDelete = r; }));
    render(<QueuePanel session={session} draftKey="qp-del-multi" canEdit />);
    click(within(1, "[data-queue-delete]"));
    expect(texts()).toEqual(["第一条", "第三条"]);
    expect(rows().every((r) => [...r.querySelectorAll("button")].every((b) => b.hasAttribute("disabled") || b.getAttribute("aria-disabled") === "true"))).toBe(true);
    resolveDelete({ queue: ["第一条", "第二条", "第三条"] });
    await settle();
    // Stays hidden after 200 while waiting for the pushed queue update.
    expect(texts()).toEqual(["第一条", "第三条"]);
  });

  it("hides pulled-back and send-now rows once accepted, respecting runtime send-now scope", async () => {
    let resolvePull!: (v: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise((r) => { resolvePull = r; }));
    render(<QueuePanel session={session} draftKey="qp-pull-hide" canEdit />);
    click(within(1, "[data-queue-edit]"));
    // Spinner shows while pulling back; row disappears as soon as pull-back succeeds.
    expect(texts()).toEqual(["第一条", "第二条", "第三条"]);
    resolvePull({ queue: ["第一条", "第二条", "第三条"] });
    await settle();
    expect(texts()).toEqual(["第一条", "第三条"]);

    // Non-runtime Send now hides all own rows upon acceptance.
    let resolveSend!: (v: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise((r) => { resolveSend = r; }));
    render(<QueuePanel session={{ ...session, queued: ["甲", "乙"] }} draftKey="qp-sendnow-all" canEdit />);
    click(within(0, "[data-send-now]"));
    expect(texts()).toEqual(["甲", "乙"]);
    resolveSend({});
    await settle();
    expect(rows()).toHaveLength(0);

    // Runtime Send now sends only the first queued message, so remaining rows stay visible.
    let resolveRuntimeSend!: (v: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise((r) => { resolveRuntimeSend = r; }));
    const runtime: Session = { ...session, agent: "agy", source_kind: "runtime", capabilities: { queue_send_now: true }, queued: ["先发", "保留"] };
    render(<QueuePanel session={runtime} draftKey="qp-sendnow-rt" canEdit />);
    click(within(0, "[data-send-now]"));
    resolveRuntimeSend({});
    await settle();
    expect(texts()).toEqual(["保留"]);
  });

  it("hides a withdrawn in-flight optimistic row immediately and still deletes once confirmed", async () => {
    vi.mocked(api).mockResolvedValue({ queue: ["确认后"] });
    const cancelQueued = vi.fn(() => false);
    const target = { id: "opt-1", raw: "确认后", before: [] };
    const view = (queued: string[], posting: boolean) => render(
      <QueuePanel
        session={{ ...session, queued }}
        draftKey="qp-withdraw"
        canEdit
        pending={[target]}
        optimistic={[{ ...target, posting }]}
        cancelQueued={cancelQueued}
      />,
    );
    view([], true);
    expect(texts()).toEqual(["确认后"]);
    click(within(0, "[data-queue-delete]"));
    expect(cancelQueued).toHaveBeenCalledWith("opt-1");
    expect(rows()).toHaveLength(0);
    expect(host.querySelector("[data-queue-panel]")).toBeNull();

    // The HTTP reply can arrive first. Give the queue push time to confirm which row to delete.
    view([], false);
    await settle();
    expect(api).not.toHaveBeenCalled();
    view(["确认后"], false);
    await settle();
    expect(calls()).toEqual([["/sessions/m/s/queue", { keep: [] }]]);
    expect(rows()).toHaveLength(0);
  });

  it.each(["delete", "edit"])("completes %s locally once the target POST settles without a queue row", async (action) => {
    const target = { id: "unconfirmed", raw: "Pull this back", images: [{ mime: "image/png", data: "AAAA" }] };
    const other = { id: "other", raw: "Still sending", posting: true };
    const onQueueRemoved = vi.fn();
    const onNotify = vi.fn();
    const events: DraftEvent[] = [];
    const draftKey = "qp-withdraw-local";
    const unsubscribe = onDraftEvent(draftKey, (e) => events.push(e));
    const view = (optimistic: Array<{ id: string; raw: string; posting: boolean }>) => render(
      <QueuePanel
        session={{ ...session, state: "idle", queued: [] }}
        draftKey={draftKey}
        canEdit
        optimistic={optimistic}
        cancelQueued={() => false}
        onQueueRemoved={onQueueRemoved}
        onNotify={onNotify}
      />,
    );
    try {
      view([{ ...target, posting: true }, other]);
      click(within(0, `[data-queue-${action}]`));
      await settle();
      expect(onQueueRemoved).not.toHaveBeenCalled();
      expect(events).toEqual([]);

      view([{ ...target, posting: false }, other]);
      await settle();
      expect(api).not.toHaveBeenCalled();
      expect(onQueueRemoved).toHaveBeenCalledExactlyOnceWith([target.id]);
      expect(onNotify).toHaveBeenCalledExactlyOnceWith(t(action === "delete" ? "chat-queuepanel.deleted" : "chat-queuepanel.pulled_back"), "ok");
      expect(events).toEqual(action === "delete" ? [] : [
        { type: "append", text: target.raw },
        { type: "image", image: { name: "photo-1.png", ...target.images[0] } },
      ]);
      view([other]);
      expect(texts()).toEqual([other.raw]);
      expect(within(0, "[data-queue-edit]").hasAttribute("disabled")).toBe(false);
    } finally {
      unsubscribe();
    }
  });

  it("completes a stale local withdrawal while the session keeps working", async () => {
    vi.useFakeTimers();
    try {
      const onQueueRemoved = vi.fn();
      render(
        <QueuePanel
          session={{ ...session, queued: [] }}
          draftKey="qp-withdraw-working"
          canEdit
          optimistic={[{ id: "unconfirmed", raw: "Missing from queue" }]}
          cancelQueued={() => false}
          onQueueRemoved={onQueueRemoved}
        />,
      );
      click(within(0, "[data-queue-delete]"));
      expect(onQueueRemoved).not.toHaveBeenCalled();
      await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
      expect(onQueueRemoved).toHaveBeenCalledExactlyOnceWith(["unconfirmed"]);
      expect(api).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it("drops optimistic hold when own count shrinks via queued_relayed even if queued strings stay unchanged", async () => {
    vi.mocked(api).mockResolvedValue({ queue: ["第一条", "第二条"] });
    render(<QueuePanel session={{ ...session, queued: ["第一条", "第二条"] }} draftKey="qp-own-shrink" canEdit />);
    // Delete index 0 so holdOrder is [1] (an index that becomes out-of-bounds once own shrinks to 1).
    click(within(0, "[data-queue-delete]"));
    await settle();
    expect(texts()).toEqual(["第二条"]);

    // Hub increases queued_relayed to 1 while `queued` strings stay identical.
    render(<QueuePanel session={{ ...session, queued: ["第一条", "第二条"], queued_relayed: 1 }} draftKey="qp-own-shrink" canEdit />);
    expect(texts()).toEqual(["第一条"]);
    expect(within(0, "[data-queue-delete]").hasAttribute("disabled")).toBe(false);
  });

  it("sends every queued message at one press from the first row only, with no dialog; its tooltip and description say what happens", async () => {
    vi.mocked(api).mockResolvedValue({});
    render(<QueuePanel session={session} draftKey="qp-send" canEdit />);
    expect(host.querySelectorAll("[data-send-now]")).toHaveLength(1);
    const send = within(0, "[data-send-now]");
    expect(within(1, "[data-send-now]")).toBeNull();
    expect(within(2, "[data-send-now]")).toBeNull();
    expect(send.getAttribute("aria-label")).toBe("立即将所有排队消息发送给 Claude，无需等待下一步");
    expect(document.getElementById(send.getAttribute("aria-describedby")!)!.textContent).toContain("Claude 将立即收到这些消息");
    expect(send.title).toBe("立即将所有排队消息发送给 Claude，无需等待下一步\nClaude 将立即收到这些消息，无需等待下一步。正在运行的命令会转至后台继续执行，正在生成的回复则会结合你的消息重新开始。");
    click(send);
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
    await settle();
  });

  it("renders Send now only on the first queued row for single and multi-item queues while keeping non-first row controls (#42243)", async () => {
    vi.mocked(api).mockResolvedValue({});
    // 1 queued item: the sole row renders Send now plus edit/delete.
    render(<QueuePanel session={{ ...session, queued: ["唯一一条"] }} draftKey="qp-42243-single" canEdit />);
    expect(rows()).toHaveLength(1);
    expect(host.querySelectorAll("[data-send-now]")).toHaveLength(1);
    expect(within(0, "[data-send-now]")).not.toBeNull();
    expect(within(0, "[data-queue-edit]")).not.toBeNull();
    expect(within(0, "[data-queue-delete]")).not.toBeNull();

    // 3 queued items (Claude, Codex, runtime): only row 0 gets Send now; rows 1 & 2 keep edit/delete/handle.
    for (const [label, target] of [
      ["claude", session],
      ["codex", { ...session, agent: "codex" } as Session],
      ["runtime", { ...session, agent: "agy", source_kind: "runtime", capabilities: { queue_edit: true, queue_send_now: true } } as Session],
    ] as const) {
      render(<QueuePanel session={target} draftKey={`qp-42243-${label}`} canEdit />);
      expect(texts()).toEqual(["第一条", "第二条", "第三条"]);
      expect(host.querySelectorAll("[data-send-now]")).toHaveLength(1);
      expect(within(0, "[data-send-now]")).not.toBeNull();
      expect(within(1, "[data-send-now]")).toBeNull();
      expect(within(2, "[data-send-now]")).toBeNull();
      for (const i of [0, 1, 2]) {
        expect(within(i, "[data-queue-handle]")).not.toBeNull();
        expect(within(i, "[data-queue-edit]")).not.toBeNull();
        expect(within(i, "[data-queue-delete]")).not.toBeNull();
      }
    }

    // Reordering row 2 to the head moves Send now to the new first row.
    render(<QueuePanel session={session} draftKey="qp-42243-reorder" canEdit />);
    key(within(2, "[data-queue-handle]"), "Home");
    await settle();
    expect(texts()).toEqual(["第三条", "第一条", "第二条"]);
    expect(host.querySelectorAll("[data-send-now]")).toHaveLength(1);
    expect(within(0, "[data-send-now]")).not.toBeNull();
    expect(within(1, "[data-send-now]")).toBeNull();
    expect(within(2, "[data-send-now]")).toBeNull();

    // When queue_edit is false and queue_send_now is true, non-first rows omit the actions container cleanly.
    const sendOnlyRuntime: Session = {
      ...session, agent: "agy", source_kind: "runtime", capabilities: { queue_edit: false, queue_send_now: true },
    };
    render(<QueuePanel session={sendOnlyRuntime} draftKey="qp-42243-send-only" canEdit />);
    expect(host.querySelectorAll("[data-send-now]")).toHaveLength(1);
    expect(within(0, "[data-send-now]")).not.toBeNull();
    expect(within(1, "[data-queue-actions]")).toBeNull();
    expect(within(2, "[data-queue-actions]")).toBeNull();
  });

  it.each([[true, true], [false, true], [true, false], [false, false]])("respects runtime queue capabilities (edit %s, steer %s)", (queue_edit, queue_send_now) => {
    const runtime: Session = { ...session, agent: "agy", source_kind: "runtime", capabilities: { queue_edit, queue_send_now } };
    render(<QueuePanel session={runtime} draftKey="qp-runtime-capabilities" canEdit />);
    expect(Boolean(rows()[0].querySelector("[data-queue-edit]"))).toBe(queue_edit);
    expect(Boolean(rows()[0].querySelector("[data-send-now]"))).toBe(queue_send_now);
  });

  it.each(["edit", "delete"])("sends the visible Codex queue when choosing %s", async (action) => {
    const queued = ["First Codex note", "Second Codex note"];
    vi.mocked(api).mockResolvedValue({ queue: queued });
    render(<QueuePanel session={{ ...session, agent: "codex", source_kind: "codex_app_server", queued }} draftKey="qp-codex-edit" canEdit />);
    click(within(1, `[data-queue-${action}]`));
    await settle();
    expect(calls()).toEqual([["/sessions/m/s/queue", { keep: [0], expected_queue: queued }]]);
  });

  it("offers Send now for a pane Codex session whose node advertises no explicit queue capability (#21867)", async () => {
    vi.mocked(api).mockResolvedValue({});
    const codex: Session = { ...session, agent: "codex", source_kind: undefined, capabilities: undefined, queued: ["First queued Codex note"] } as unknown as Session;
    render(<QueuePanel session={codex} draftKey="qp-codex-send" canEdit />);
    // Edit/delete stay (queue_edit fallback), and Send now is offered for Codex too.
    expect(rows()[0].querySelector("[data-queue-edit]")).not.toBeNull();
    const send = within(0, "[data-send-now]");
    click(send);
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
    await settle();
  });

  it.each(["claude", "codex"])("applies %s Send now to the right local rows through a late projection", async (agent) => {
    const single = agent === "codex";
    const entries = ["First", "Second"].map((raw) => ({
      id: raw, raw, before: [], posting: false, queued: true,
    }));
    const draw = (queued: string[]) => render(
      <QueuePanel session={{ ...session, agent, queued }} persona={single ? undefined : "Nova"}
        draftKey="local-scope" canEdit pending={entries} optimistic={entries} />,
    );
    vi.mocked(api).mockResolvedValue({});
    draw([]);
    expect(within(1, "[data-send-now]")).toBeNull();
    click(within(0, "[data-send-now]"));
    await settle();
    for (const queued of [[], ["First", "Second"]]) {
      draw(queued);
      expect(within(0, "[data-send-now]")).toBeNull();
      expect(Boolean(within(1, "[data-send-now]"))).toBe(single);
      expect(Boolean(within(1, "[data-queue-edit]"))).toBe(single);
    }
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
  });

  it.each([false, true])("preserves an unconfirmed first occurrence when sending the second (late append: %s)", async (append) => {
    const draw = (queued: string[]) => render(
      <QueuePanel session={{ ...session, source_kind: "runtime", queued, queued_unconfirmed: [0],
        capabilities: { queue_edit: true, queue_send_now: true } }} draftKey="review" canEdit />,
    );
    vi.mocked(api).mockResolvedValue({});
    draw(["Same", "Same"]);
    const review = rows()[0];
    click(within(1, "[data-send-now]"));
    await settle();
    if (append) draw(["Same", "Same", "Later"]);
    draw(append ? ["Same", "Later"] : ["Same"]);
    expect(rows()[0]).toBe(review);
    expect(within(0, "[data-send-now]")).toBeNull();
    expect(within(0, "[data-queue-edit]").hasAttribute("disabled")).toBe(false);
    expect(within(0, "[data-queue-delete]").hasAttribute("disabled")).toBe(false);
  });

  it("keeps the second identical input actionable after Send now consumes the first", async () => {
    const draw = (queued: string[]) => render(
      <QueuePanel session={{ ...session, agent: "codex", queued }} draftKey="same" canEdit />,
    );
    vi.mocked(api).mockResolvedValue({});
    draw(["Same", "Same"]);
    const second = rows()[1];
    click(within(0, "[data-send-now]"));
    await settle();
    draw(["Same"]);
    expect(rows()[0]).toBe(second);
    expect(within(0, "[data-send-now]").hasAttribute("disabled")).toBe(false);
    expect(within(0, "[data-queue-edit]").hasAttribute("disabled")).toBe(false);
  });

  it("keeps the runtime action on the queue head when another accepted row awaits projection", async () => {
    const runtime: Session = { ...session, source_kind: "runtime", queued: ["First"], capabilities: { queue_send_now: true, queue_edit: true } };
    const entry = { id: "second", raw: "Second", before: ["First"], queued: true, posting: false };
    const draw = (session: Session) => render(
      <QueuePanel session={session} draftKey="mixed" canEdit pending={[entry]} optimistic={[entry]} />,
    );
    vi.mocked(api).mockResolvedValue({});
    draw(runtime);
    expect(within(0, "[data-queue-edit]").hasAttribute("disabled")).toBe(true);
    expect(within(0, "[data-send-now]").hasAttribute("disabled")).toBe(false);
    expect(within(1, "[data-send-now]")).toBeNull();
    click(within(0, "[data-send-now]"));
    await settle();
    // A stale snapshot can add the second row before removing the already sent head.
    draw({ ...runtime, queued: ["First", entry.raw] });
    expect(within(0, "[data-send-now]")).toBeNull();
    expect(within(1, "[data-send-now]").textContent).toBe(t("chat-queuepanel.send_now"));
    render(<QueuePanel session={{ ...runtime, queued: [entry.raw] }} draftKey="mixed" canEdit pending={[entry]} />);
    expect(texts()).toEqual([entry.raw]);
    expect(within(0, "[data-send-now]").textContent).toBe(t("chat-queuepanel.send_now"));
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
  });

  it("lets the Claude Assistant check its queue from a queued receipt and recover from a refusal", async () => {
    const entry = { id: "write", raw: "Check the plan", posting: false, queued: true };
    const onSendNow = vi.fn().mockRejectedValueOnce(new Error("Nothing queued"));
    render(<QueuePanel session={{ ...session, queued: [] }} persona="Nova" canEdit draftKey="write"
      optimistic={[entry]} onSendNow={onSendNow} onNotify={vi.fn()} />);
    expect(host.querySelector("[data-queue-header]")?.textContent).toContain(t("chat-queuepanel.status"));
    click(within(0, "[data-send-now]"));
    await settle();
    expect(onSendNow).toHaveBeenCalledTimes(1);
    expect(within(0, "[data-send-now]").hasAttribute("disabled")).toBe(false);
  });

  it.each([
    ["claude", { ...session, agent: "claude", queued: [] }],
    ["agy", { ...session, agent: "agy", queued: [], capabilities: { send: true, queue_edit: false, queue_send_now: true } }],
  ] as const)("offers Send now at once for a %s queued receipt and sends it now", async (_agent, target) => {
    vi.mocked(api).mockResolvedValue({});
    const entry = { id: "opt-queued", raw: "Check the logs", posting: false, queued: true };
    render(<QueuePanel session={target as unknown as Session} draftKey={`qp-receipt-${_agent}`} canEdit optimistic={[entry]} />);
    expect(rows()).toHaveLength(1);
    expect(texts()).toEqual(["Check the logs"]);
    const send = within(0, "[data-send-now]");
    expect(send).not.toBeNull();
    expect(send.textContent).toContain(t("chat-queuepanel.send_now"));
    expect(send.hasAttribute("disabled")).toBe(false);
    click(send);
    await settle();
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
    expect(within(0, "[data-send-now]")).toBeNull();
  });

  it.each([
    ["claude", { ...session, agent: "claude", queued: [] }, undefined],
    ["agy", { ...session, agent: "agy", queued: [], capabilities: { send: true, queue_edit: false, queue_send_now: true } }, undefined],
    ["persona-claude", { ...session, agent: "claude", queued: [] }, "Nova"],
  ] as const)("never offers Send now for a %s follow-up with an unknown queue receipt", (_agent, target, persona) => {
    const entry = { id: "opt-unknown", raw: "Check the logs", posting: false };
    const sessionRow = target as unknown as Session;
    render(<QueuePanel session={sessionRow} persona={persona as string | undefined} draftKey={`qp-unknown-${_agent}`} canEdit optimistic={[entry]} />);
    expect(rows()).toHaveLength(1);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    // The same local send opens Send now once the server projects its queue row.
    render(<QueuePanel session={{ ...sessionRow, queued: ["Check the logs"] }} persona={persona as string | undefined} draftKey={`qp-unknown-${_agent}`} canEdit pending={[{ ...entry, before: [] }]} optimistic={[entry]} />);
    expect(rows()).toHaveLength(1);
    expect(host.querySelector("[data-send-now]")).not.toBeNull();
  });

  it("keeps Send now off for a posting, offline, unsupported, runtime or non-queue follow-up", () => {
    const entry = { id: "opt", raw: "Next", posting: false };
    const receipt = { ...entry, queued: true };
    const claude = { ...session, agent: "claude", queued: [] } as unknown as Session;
    render(<QueuePanel session={claude} draftKey="qp-gate-posting" canEdit optimistic={[{ ...entry, posting: true }]} />);
    expect(rows()).toHaveLength(1);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    expect(host.querySelector("[data-queue-header]")?.textContent).toContain(t("chat-segmentview.sending"));
    render(<QueuePanel session={claude} draftKey="qp-gate-offline" canEdit offline optimistic={[receipt]} />);
    expect(rows()).toHaveLength(1);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    render(<QueuePanel session={{ ...claude, queued: ["Next"] }} draftKey="qp-gate-offline-confirmed" canEdit offline />);
    expect(rows()).toHaveLength(1);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    render(<QueuePanel session={claude} draftKey="qp-gate-online" canEdit offline={false} optimistic={[receipt]} />);
    expect(host.querySelector("[data-send-now]")).not.toBeNull();
    render(<QueuePanel session={{ ...claude, capabilities: { queue_send_now: false } }} draftKey="qp-gate-cap" canEdit optimistic={[receipt]} />);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    expect(host.textContent).toContain(t("chat-queuepanel.send_now_unavailable"));
    render(<QueuePanel session={{ ...claude, capabilities: { queue_send_now: false } }} draftKey="qp-gate-cap-unknown" canEdit optimistic={[entry]} />);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    render(<QueuePanel session={{ ...claude, source_kind: "runtime" } as unknown as Session} draftKey="qp-gate-runtime" canEdit optimistic={[receipt]} />);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    render(<QueuePanel session={{ ...claude, agent: "cursor" } as unknown as Session} draftKey="qp-gate-other" canEdit optimistic={[receipt]} />);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    render(<QueuePanel session={{ ...claude, agent: "agy" } as unknown as Session} persona="Nova" draftKey="qp-gate-persona-agy" canEdit optimistic={[entry]} />);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    render(<QueuePanel session={claude} draftKey="qp-gate-refused" canEdit optimistic={[{ ...entry, queued: false }]} />);
    expect(host.querySelector("[data-send-now]")).toBeNull();
  });

  it("hides an echoed optimistic follow-up at once and keeps the remaining rows actionable", () => {
    const first = { id: "echoed", raw: "First", posting: false, queued: true };
    const second = { id: "kept", raw: "Second", posting: false, queued: true };
    const claude = { ...session, agent: "claude", queued: [] } as unknown as Session;
    render(<QueuePanel session={claude} draftKey="qp-gate-echo" canEdit optimistic={[first, second]} echoedIds={new Set(["echoed"])} />);
    expect(texts()).toEqual(["Second"]);
    expect(within(0, "[data-send-now]")).not.toBeNull();
    render(<QueuePanel session={claude} draftKey="qp-gate-echo-all" canEdit optimistic={[first]} echoedIds={new Set(["echoed"])} />);
    expect(host.querySelector("[data-queue-panel]")).toBeNull();
    expect(host.querySelector("[data-send-now]")).toBeNull();
  });

  it("resets Send now state when the session or assistant manager changes", async () => {
    vi.mocked(api).mockResolvedValue({});
    const entry = { id: "shared-id", raw: "Next", posting: false, queued: true };
    const one = { ...session, agent: "claude", queued: [], manager: "one" } as unknown as Session;
    const two = { ...one, session_id: "s2" } as unknown as Session;
    const otherAssistant = { ...one, manager: "two" } as unknown as Session;
    render(<QueuePanel session={one} draftKey="qp-switch" canEdit optimistic={[entry]} />);
    click(within(0, "[data-send-now]"));
    await settle();
    expect(within(0, "[data-send-now]")).toBeNull();
    render(<QueuePanel session={two} draftKey="qp-switch" canEdit optimistic={[entry]} />);
    expect(within(0, "[data-send-now]")).not.toBeNull();
    click(within(0, "[data-send-now]"));
    await settle();
    expect(within(0, "[data-send-now]")).toBeNull();
    render(<QueuePanel session={otherAssistant} draftKey="qp-switch" canEdit optimistic={[entry]} />);
    expect(within(0, "[data-send-now]")).not.toBeNull();
    expect(calls()).toEqual([
      ["/sessions/m/s/queue/send-now", {}],
      ["/sessions/m/s2/queue/send-now", {}],
    ]);
  });

  it("keeps a pending Codex action and distinguishes sending from queued in the compact strip", () => {
    const post = { id: "msg", raw: "Check the plan", posting: true };
    const codex = { ...session, agent: "codex", queued: [] };
    render(<QueuePanel session={codex} draftKey="qp-short" canEdit compact optimistic={[post]} />);
    const summary = host.querySelector("[data-queue-strip] > button")!;
    expect(summary.textContent).toContain(t("chat-segmentview.sending"));
    expect(summary.textContent).not.toContain(t("chat-queuepanel.summary", { count: 1 }));
    click(summary);
    expect(within(0, "[data-send-now]")).not.toBeNull();
  });

  it("explains unavailable Send now before and after projection without enabling unconfirmed rows", () => {
    const entry = { id: "msg", raw: "Next", before: [], posting: false, queued: true };
    const disabled = { ...session, capabilities: { queue_send_now: false }, queued: [] };
    render(<QueuePanel session={disabled} draftKey="qp-off" canEdit persona="Nova" optimistic={[entry]} />);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    expect(host.textContent).toContain(t("chat-queuepanel.send_now_unavailable"));
    render(<QueuePanel session={{ ...disabled, queued: [entry.raw] }} draftKey="qp-off" canEdit persona="Nova" />);
    expect(host.textContent).toContain(t("chat-queuepanel.send_now_unavailable"));
    expect(host.querySelector("[data-send-now]")).toBeNull();
    render(<QueuePanel session={{ ...session, queued: [entry.raw], queued_unconfirmed: [0] }}
      draftKey="qp-off" canEdit pending={[entry]} optimistic={[entry]} />);
    expect(texts()).toEqual([entry.raw]);
    expect(host.querySelector("[data-send-now]")).toBeNull();
    expect(host.textContent).toContain(t("chat-queuepanel.unconfirmed"));
  });

  it("offers Send now on the in-flight optimistic Codex row before the server projection returns (#21867 real UI)", async () => {
    vi.mocked(api).mockResolvedValue({});
    // Real default /t acceptance: POST already answered {queued:true} and the
    // app-server holds the entry, but the session push has not carried
    // session.queued yet, so only the optimistic row (i=-1) is on screen.
    const codex: Session = { ...session, agent: "codex", source_kind: undefined, capabilities: { queue_send_now: true }, queued: [] } as unknown as Session;
    render(
      <QueuePanel
        session={codex}
        draftKey="qp-codex-optimistic-send"
        canEdit
        optimistic={[{ id: "opt-busy-1", raw: "Marker optimistic follow-up" }]}
      />,
    );
    expect(rows()).toHaveLength(1);
    const send = rows()[0].querySelector<HTMLElement>("[data-send-now]");
    expect(send).not.toBeNull();
    click(send!);
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
    await settle();
  });

  it("hides Send now for a Codex row whose node explicitly disables it (external owner, Desktop, no app-server route) (#21867)", () => {
    const codex: Session = {
      ...session, agent: "codex", source_kind: "codex_app_server",
      capabilities: { queue_edit: false, queue_send_now: false }, queued: ["Native read-only queue"],
    } as unknown as Session;
    render(<QueuePanel session={codex} draftKey="qp-codex-disabled" canEdit />);
    expect(rows()[0].querySelector("[data-send-now]")).toBeNull();
  });

  it("says in the Persona chat's words what sending now does", () => {
    const persona = { ...session, agent: undefined, assistant: true, queued: ["我的"] } as unknown as Session;
    render(<QueuePanel session={persona} draftKey="qp-persona-send" canEdit persona="Nova" />);
    const send = within(0, "[data-send-now]");
    expect(send.getAttribute("aria-label")).toBe("立即将所有排队消息发送给 Nova，无需等待下一步");
    expect(document.getElementById(send.getAttribute("aria-describedby")!)!.textContent).toContain("Nova 将立即收到这些消息");
  });

  it("explains that a runtime assistant steers the next queued message when possible, or stops its turn", () => {
    const runtime: Session = { ...session, agent: "agy", assistant: true, source_kind: "runtime", capabilities: { queue_send_now: true } };
    render(<QueuePanel session={runtime} draftKey="qp-runtime-assistant-send" canEdit persona="Nova" />);
    const send = within(0, "[data-send-now]");
    const tip = "立即发送下一条排队消息";
    const body = "支持时 Nova 会直接把下一条排队消息送入当前回复；否则停止当前轮次并立即开始处理。其余消息仍按原顺序排队。";
    expect(send.getAttribute("aria-label")).toBe(tip);
    expect(document.getElementById(send.getAttribute("aria-describedby")!)!.textContent).toBe(body);
    expect(send.title).toBe(`${tip}\n${body}`);
  });

  it("shows a spinner where the busy row's actions were and takes no other action meanwhile", async () => {
    let answer: (v: unknown) => void = () => {};
    vi.mocked(api).mockReturnValue(new Promise((r) => (answer = r)));
    render(<QueuePanel session={session} draftKey="qp-busy" canEdit />);
    click(within(0, "[data-queue-edit]"));
    expect(rows()[0].querySelector("[data-queue-actions]")).toBeNull();
    expect(within(1, "[data-queue-delete]").hasAttribute("disabled")).toBe(true);
    click(within(1, "[data-queue-delete]"));
    expect(api).toHaveBeenCalledTimes(1);
    answer({ queue: session.queued });
    await settle();
    // Row 0 is held out after edit succeeded; row 1 becomes the new index 0 and unlocks cleanly.
    expect(texts()).toEqual(["第二条", "第三条"]);
    render(<QueuePanel session={{ ...session, queued: ["第二条", "第三条"] }} draftKey="qp-busy" canEdit />);
    expect(within(0, "[data-queue-delete]").hasAttribute("disabled")).toBe(false);
  });

  it("collapses the relayed rows into one line, which opens to their read-only rows (#4342, #6394)", () => {
    const persona = { ...session, agent: undefined, assistant: true, queued: ["我的", "来自「日报」：汇总"], queued_relayed: 1 } as unknown as Session;
    render(<QueuePanel session={persona} draftKey="qp-relayed" canEdit persona="Nova" />);
    // collapsed: the owner's row stays, the relayed one is only the summary line
    expect(rows()).toHaveLength(1);
    const summary = host.querySelector<HTMLElement>("[data-queue-relayed-summary]")!;
    expect(summary.textContent).toContain("1 条消息来自其他对话 · 对话空闲后送达");
    expect(summary.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-queue-relayed-list]")).toBeNull();
    // the user's own row has nothing to move past
    expect(rows()[0].querySelector("[data-queue-handle]")).toBeNull();
    expect(rows()[0].querySelector("[data-send-now]")).not.toBeNull();
    // open: the relayed row appears, still with no handle and no actions, and the note says where it came from
    click(summary);
    expect(summary.getAttribute("aria-expanded")).toBe("true");
    expect(rows()).toHaveLength(2);
    expect(rows()[1].querySelector("button")).toBeNull();
    expect(rows()[1].querySelector("[data-queue-note]")).toBeNull();
    expect(rows()[1].querySelector("[data-queue-from]")!.textContent).toBe("日报");
    click(summary);
    expect(host.querySelector("[data-queue-relayed-list]")).toBeNull();
    expect(rows()).toHaveLength(1);
  });

  it("only shows a runtime Agent's queue: the node takes no edit, reorder or Send now there (#8142)", () => {
    // a Claude Code Agent on Paseo: its queue is Claude Code's, read off its transcript
    const paseo = { ...session, source_kind: "runtime", source_instance_id: "paseo", launcher: "my-claude" } as unknown as Session;
    render(<QueuePanel session={paseo} draftKey="qp-runtime" canEdit />);
    expect(texts()).toEqual(["第一条", "第二条", "第三条"]);
    for (const r of rows()) expect(r.querySelector("button")).toBeNull();
    expect(host.querySelector("[data-queue-explain]")).toBeNull();
  });

  it("renders queued terminal agy follow-ups with Send now and no edit actions (#14871)", async () => {
    vi.mocked(api).mockResolvedValue({});
    const agy = { ...session, agent: "agy", queued: ["Check the linter..."] } as unknown as Session;
    const candidate = {
      id: "c1",
      raw: "Check the linter output carefully",
      images: [{ mime: "image/png", data: "AAAA" }],
      before: [],
    };
    render(<QueuePanel session={agy} draftKey="qp-agy" canEdit pending={[candidate]} />);
    expect(texts()).toEqual(["Check the linter..."]);
    expect(rows()[0].querySelector("[data-queue-edit]")).toBeNull();
    expect(rows()[0].querySelector("[data-queue-delete]")).toBeNull();
    expect(rows()[0].querySelector("[data-queue-photo-thumb]")).not.toBeNull();
    const send = within(0, "[data-send-now]");
    click(send);
    expect(calls()).toEqual([["/sessions/m/s/queue/send-now", {}]]);
    await settle();
  });
});

describe("QueuePanel reorder", () => {
  it("moves a message with ↑ ↓ Home End on its handle, keeping the new order until the hub pushes it", async () => {
    vi.mocked(api).mockResolvedValue({});
    render(<QueuePanel session={session} draftKey="qp-keys" canEdit />);
    const handle = within(2, "[data-queue-handle]");
    handle.focus();
    key(handle, "ArrowUp");
    expect(calls()).toEqual([["/sessions/m/s/queue", { keep: [0, 2, 1] }]]);
    // shown in its new place at once, and the focus stays on it
    expect(texts()).toEqual(["第一条", "第三条", "第二条"]);
    expect(document.activeElement).toBe(handle);
    // nothing else moves until the hub has it
    key(handle, "ArrowUp");
    expect(api).toHaveBeenCalledTimes(1);
    await settle();
    render(<QueuePanel session={{ ...session, queued: ["第一条", "第三条", "第二条"] }} draftKey="qp-keys" canEdit />);
    key(within(1, "[data-queue-handle]"), "Home");
    key(within(0, "[data-queue-handle]"), "End");
    expect(calls().slice(1)).toEqual([["/sessions/m/s/queue", { keep: [1, 0, 2] }]]);
    await settle();
    render(<QueuePanel session={{ ...session, queued: ["第三条", "第一条", "第二条"] }} draftKey="qp-keys" canEdit />);
    key(within(0, "[data-queue-handle]"), "End");
    key(within(2, "[data-queue-handle]"), "ArrowDown");
    expect(calls().slice(2)).toEqual([["/sessions/m/s/queue", { keep: [1, 2, 0] }]]);
  });

  it("goes back to the hub's order when the reorder fails", async () => {
    vi.mocked(api).mockRejectedValue(new Error("nope"));
    render(<QueuePanel session={session} draftKey="qp-fail" canEdit />);
    key(within(0, "[data-queue-handle]"), "ArrowDown");
    expect(texts()).toEqual(["第二条", "第一条", "第三条"]);
    await settle();
    expect(texts()).toEqual(["第一条", "第二条", "第三条"]);
  });

  it("drags a message by its handle to where the pointer lets go", async () => {
    vi.mocked(api).mockResolvedValue({});
    render(<QueuePanel session={session} draftKey="qp-drag" canEdit />);
    // rows 24 px tall from the top of the page
    rows().forEach((r, i) => (r.getBoundingClientRect = () => ({ top: i * 24, height: 24, bottom: i * 24 + 24, left: 0, right: 300, width: 300, x: 0, y: i * 24, toJSON: () => ({}) })));
    const pointer = (type: string, y: number, at: EventTarget = window) => act(() => void at.dispatchEvent(new PointerEvent(type, { clientY: y, pointerId: 1, button: 0, bubbles: true })));
    pointer("pointerdown", 12, within(0, "[data-queue-handle]"));
    pointer("pointermove", 40);
    expect(texts()).toEqual(["第二条", "第一条", "第三条"]);
    pointer("pointermove", 70);
    expect(texts()).toEqual(["第二条", "第三条", "第一条"]);
    expect(api).not.toHaveBeenCalled();
    pointer("pointerup", 70);
    expect(calls()).toEqual([["/sessions/m/s/queue", { keep: [1, 2, 0] }]]);
    await settle();
    // let go where it started: nothing sent
    render(<QueuePanel session={{ ...session, queued: ["第二条", "第三条", "第一条"] }} draftKey="qp-drag" canEdit />);
    rows().forEach((r, i) => (r.getBoundingClientRect = () => ({ top: i * 24, height: 24, bottom: i * 24 + 24, left: 0, right: 300, width: 300, x: 0, y: i * 24, toJSON: () => ({}) })));
    pointer("pointerdown", 36, within(1, "[data-queue-handle]"));
    pointer("pointermove", 30);
    pointer("pointerup", 30);
    expect(api).toHaveBeenCalledTimes(1);
  });
});

describe("QueuePanel fold", () => {
  it("shows three of five or more with N more, opens to all and folds back", () => {
    render(<QueuePanel session={{ ...session, queued: ["一", "二", "三", "四", "五", "六"] }} draftKey="qp-fold" canEdit />);
    expect(texts()).toEqual(["一", "二", "三"]);
    const fold = host.querySelector<HTMLButtonElement>("[data-queue-fold]")!;
    expect(fold.textContent).toBe("还有 3 条");
    click(fold);
    expect(texts()).toEqual(["一", "二", "三", "四", "五", "六"]);
    expect(fold.textContent).toBe("收起");
    expect(fold.getAttribute("aria-expanded")).toBe("true");
    click(fold);
    expect(texts()).toHaveLength(3);
  });

  it("opens when a keyboard move takes a row past the fold, so it stays in view", () => {
    vi.mocked(api).mockResolvedValue({});
    render(<QueuePanel session={{ ...session, queued: ["一", "二", "三", "四", "五"] }} draftKey="qp-fold-move" canEdit />);
    key(within(0, "[data-queue-handle]"), "End");
    expect(calls()).toEqual([["/sessions/m/s/queue", { keep: [1, 2, 3, 4, 0] }]]);
    expect(texts()).toEqual(["二", "三", "四", "五", "一"]);
  });
});

// jsdom has no layout: a cut line is simulated by the getters of scrollWidth / clientWidth
describe("QueuePanel relayed group", () => {
  const persona = (queued: string[], relayed: number) => ({ ...session, agent: undefined, assistant: true, queued, queued_relayed: relayed }) as unknown as Session;
  const show = (queued: string[], relayed: number) => render(<QueuePanel session={persona(queued, relayed)} draftKey="qp-rg" canEdit persona="Nova" />);
  const group = () => host.querySelector<HTMLElement>("[data-queue-relayed-group]")!;
  const summary = () => host.querySelector<HTMLElement>("[data-queue-relayed-summary]")!;
  const deliver = () => host.querySelector<HTMLButtonElement>("[data-queue-deliver-now]")!;
  const ownList = () => host.querySelector('[role="list"].px-1\\.5.pt-1\\.5');
  const toggle = (row: number) => within(row, "[data-queue-relayed-toggle]");
  const body = (row: number) => within(row, "[data-queue-row-body]");

  const proto = HTMLElement.prototype;
  const saved = { sw: Object.getOwnPropertyDescriptor(proto, "scrollWidth"), cw: Object.getOwnPropertyDescriptor(proto, "clientWidth") };
  const cutLines = (cut: boolean) => {
    Object.defineProperty(proto, "scrollWidth", { configurable: true, get: () => (cut ? 300 : 100) });
    Object.defineProperty(proto, "clientWidth", { configurable: true, get: () => 100 });
  };
  afterEach(() => {
    for (const [k, d] of [["scrollWidth", saved.sw], ["clientWidth", saved.cw]] as const) {
      if (d) Object.defineProperty(proto, k, d);
      else delete (proto as unknown as Record<string, unknown>)[k];
    }
  });

  it("renders nothing without a queue", () => {
    render(<QueuePanel session={{ ...session, queued: [] }} draftKey="qp-rg" canEdit />);
    expect(host.innerHTML).toBe("");
  });

  it("draws no relayed group for one own message", () => {
    render(<QueuePanel session={{ ...session, queued: ["只有一条"] }} draftKey="qp-rg" canEdit />);
    expect(rows()).toHaveLength(1);
    expect(host.querySelector("[data-queue-relayed-group]")).toBeNull();
    expect(host.querySelector("[data-queue-relayed-summary]")).toBeNull();
  });

  it("draws neither an own list nor a hairline when only relayed messages are queued", () => {
    show(["来自「主对话」：帮我看下日程", "来自「日报」：汇总"], 2);
    expect(ownList()).toBeNull();
    expect(host.querySelectorAll('[role="list"]')).toHaveLength(0);
    expect(group().className).not.toContain("border-t");
    expect(summary().textContent).toBe("2 条消息来自其他对话 · 对话空闲后送达");
    expect(summary().querySelector("svg")).not.toBeNull();
    click(summary());
    expect(rows()).toHaveLength(2);
    expect(rows().map((r) => r.querySelector("[data-queue-from]")!.textContent)).toEqual(["主对话", "日报"]);
    expect(texts()).toEqual(["帮我看下日程", "汇总"]);
    expect(host.textContent).not.toContain("来自「主对话」：");
    expect(rows()[0].getAttribute("aria-label")).toBe("第 1 条排队消息：来自「主对话」 · 帮我看下日程 · 对话空闲后送达");
    expect(rows()[0].querySelector("[data-queue-note]")).toBeNull();
  });

  it("shows no-wake relays arriving with the next message in an idle chat", () => {
    const idle = { ...persona(["来自「日报」（不唤醒）：备忘"], 1), state: "idle" } as Session;
    render(<QueuePanel session={idle} draftKey="qp-rg" canEdit persona="Nova" />);
    expect(summary().textContent).toBe("1 条暂存消息来自其他对话 · 未自动唤醒，你下次发消息时带上");
    expect(deliver().className).toContain("text-ink-2");
    expect(rows()).toHaveLength(0);
    click(summary());
    expect(summary().textContent).toBe("1 条暂存消息来自其他对话 · 未自动唤醒，你下次发消息时带上");
    expect(within(0, "[data-queue-from]").textContent).toBe("日报");
    expect(texts()).toEqual(["备忘"]);
    expect(rows()[0].getAttribute("aria-label")).toBe("第 1 条排队消息：来自「日报」 · 备忘 · 未自动唤醒，你下次发消息时带上");
    expect(rows()[0].querySelector("button")).toBeNull();
    expect(host.textContent).not.toContain("对话空闲后送达");
  });

  it("renders singular and plural quiet relay summaries clearly across locales", async () => {
    const one = { ...persona(["来自「日报」（不唤醒）：备忘"], 1), state: "idle" } as Session;
    const two = { ...persona(["来自「日报」（不唤醒）：备忘一", "来自「周报」（不唤醒）：备忘二"], 2), state: "idle" } as Session;
    try {
      await initI18n("en");
      render(<QueuePanel session={one} draftKey="qp-rg-en-1" canEdit persona="Nova" />);
      expect(summary().textContent).toBe("1 note from another chat · Held quietly for your next message");
      render(<QueuePanel session={two} draftKey="qp-rg-en-2" canEdit persona="Nova" />);
      expect(summary().textContent).toBe("2 notes from other chats · Held quietly for your next message");

      await initI18n("ja");
      render(<QueuePanel session={two} draftKey="qp-rg-ja-2" canEdit persona="Nova" />);
      expect(summary().textContent).toBe("別の会話からの静かなメモ2件 · 自動返信せず、次のメッセージに含まれます");

      await initI18n("zh-Hans");
      render(<QueuePanel session={two} draftKey="qp-rg-zh-2" canEdit persona="Nova" />);
      expect(summary().textContent).toBe("2 条暂存消息来自其他对话 · 未自动唤醒，你下次发消息时带上");
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("shows deferred timing separately while keeping Deliver now available", () => {
    const deferred = "来自「日报」（稍后唤醒）：备忘";
    render(<QueuePanel session={persona([deferred], 1)} draftKey="qp-rg" canEdit persona="Nova" />);
    expect(summary().textContent).toBe("1 条消息来自其他对话 · 随下一轮消息或按时送达");
    expect(deliver()).not.toBeNull();
    click(summary());
    expect(rows()[0].getAttribute("aria-label")).toBe("第 1 条排队消息：来自「日报」 · 备忘 · 随下一轮消息或按时送达");
  });

  it("offers delivery only for editable, online, non-compacting chats with quiet relays", () => {
    const quiet = "来自「日报」（不唤醒）：备忘";
    const view = (row: Session, canEdit = true, offline = false) => render(
      <QueuePanel session={row} draftKey="qp-rg" canEdit={canEdit} offline={offline} persona="Nova" />,
    );
    const waiting = persona([quiet], 1);
    view(persona([quiet, "来自「日报」：会自动送达"], 1));
    expect(deliver()).toBeNull(); // A lookalike in the user's own queue isn't a relay.
    view(waiting, false);
    expect(deliver()).toBeNull();
    view(waiting, true, true);
    expect(deliver()).toBeNull();
    view({ ...waiting, compaction: { state: "running", started_at: "2026-01-01T00:00:00Z" } });
    expect(deliver()).toBeNull();
    expect(summary()).not.toBeNull();
    view(waiting);
    expect(deliver()).not.toBeNull();
    expect(summary().textContent).toContain("未自动唤醒，你下次发消息时带上");
    click(summary());
    expect(texts()).toEqual(["备忘"]);
  });

  it("queues quiet relays once without a body or opening the disclosure, then waits for the hub's queue update", async () => {
    let resolveDelivery!: (value: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise((resolve) => { resolveDelivery = resolve; }));
    const onNotify = vi.fn();
    const automatic = "来自「主对话」：帮我看下日程";
    const waiting = { ...persona(["来自「日报」（不唤醒）：备忘", automatic], 2), session_id: "target/1" };
    const view = (row: Session) => render(<QueuePanel session={row} draftKey="qp-rg" canEdit offline={false} onNotify={onNotify} />);
    view(waiting);
    const button = deliver();
    expect(button.parentElement).toBe(summary().parentElement);
    expect(button.classList.contains("touch-hit")).toBe(true);
    expect(button.textContent).toBe(t("chat-queuepanel.deliver_now"));
    act(() => { button.click(); button.click(); });
    expect(vi.mocked(api).mock.calls).toEqual([
      ["/assistant/conversations/target%2F1/relays/deliver", { method: "POST", isAuthContextCurrent: expect.any(Function) }],
    ]);
    expect(button.disabled).toBe(true);
    expect(button.getAttribute("aria-busy")).toBe("true");
    expect(summary().getAttribute("aria-expanded")).toBe("false");
    expect(onNotify).not.toHaveBeenCalled();

    resolveDelivery({ queued_count: 1 });
    await settle();
    expect(onNotify).toHaveBeenCalledWith("1 条消息已加入投递队列。", "ok");
    expect(summary().textContent).toBe("2 条消息来自其他对话");
    expect(deliver().disabled).toBe(false);
    view({ ...waiting, queued: [automatic], queued_relayed: 1 });
    expect(deliver()).toBeNull();
    expect(summary().textContent).toContain("对话空闲后送达");
  });

  it("keeps the quiet banner on a failed request and distinguishes a retry that queued nothing", async () => {
    vi.mocked(api).mockRejectedValueOnce(new Error("unavailable")).mockResolvedValueOnce({ queued_count: 0 });
    const onNotify = vi.fn();
    render(<QueuePanel session={persona(["来自「日报」（不唤醒）：备忘"], 1)} draftKey="qp-rg" canEdit offline={false} onNotify={onNotify} />);
    click(deliver());
    await settle();
    expect(onNotify).toHaveBeenLastCalledWith(t("chat-queuepanel.delivery_failed"), "error");
    expect(summary().textContent).toContain("未自动唤醒，你下次发消息时带上");
    expect(deliver().disabled).toBe(false);
    click(deliver());
    await settle();
    expect(vi.mocked(api)).toHaveBeenCalledTimes(2);
    expect(onNotify).toHaveBeenLastCalledWith(t("chat-queuepanel.delivery_empty"), "ok");
  });

  it.each(["success", "failure"])("ignores a stale delivery %s after an A–B–A session switch", async (outcome) => {
    let finishOld!: () => void;
    let finishNew!: (value: unknown) => void;
    vi.mocked(api)
      .mockReturnValueOnce(new Promise((resolve, reject) => {
        finishOld = () => outcome === "success" ? resolve({ queued_count: 1 }) : reject(new Error("unavailable"));
      }))
      .mockReturnValueOnce(new Promise((resolve) => { finishNew = resolve; }));
    const onNotify = vi.fn();
    const waiting = persona(["来自「日报」（不唤醒）：备忘"], 1);
    const view = (row: Session) => render(<QueuePanel session={row} draftKey="qp-rg" canEdit offline={false} onNotify={onNotify} />);
    view(waiting);
    click(deliver());
    view({ ...waiting, session_id: "other" });
    expect(deliver().disabled).toBe(false);
    view(waiting);
    click(deliver());
    finishOld();
    await settle();
    expect(onNotify).not.toHaveBeenCalled();
    expect(deliver().disabled).toBe(true);
    finishNew({ queued_count: 2 });
    await settle();
    expect(onNotify).toHaveBeenCalledExactlyOnceWith("2 条消息已加入投递队列。", "ok");
    expect(deliver().disabled).toBe(false);
  });

  it("shows per-row notes when quiet and deferred relays are mixed", () => {
    show(["来自「日报」（不唤醒）：备忘", "来自「行程」（稍后唤醒）：提醒"], 2);
    expect(summary().textContent).toBe("2 条消息来自其他对话");
    click(summary());
    expect(rows().map((row) => row.querySelector("[data-queue-note]")?.textContent)).toEqual([
      "未自动唤醒，你下次发消息时带上", "随下一轮消息或按时送达",
    ]);
  });

  it("shows per-row delivery notes for a mixed relay group", () => {
    show(["来自「日报」（不唤醒）：备忘", "来自「主对话」：帮我看下日程", "督办消息"], 3);
    expect(summary().textContent).toBe("3 条消息来自其他对话");
    click(summary());
    expect(texts()).toEqual(["备忘", "帮我看下日程", "督办消息"]);
    expect(rows().map((row) => row.querySelector("[data-queue-note]")?.textContent)).toEqual([
      "未自动唤醒，你下次发消息时带上", "对话空闲后送达", "对话空闲后送达",
    ]);
    expect(rows().map((row) => row.getAttribute("aria-label"))).toEqual([
      "第 1 条排队消息：来自「日报」 · 备忘 · 未自动唤醒，你下次发消息时带上",
      "第 2 条排队消息：来自「主对话」 · 帮我看下日程 · 对话空闲后送达",
      "第 3 条排队消息：其他对话 · 督办消息 · 对话空闲后送达",
    ]);
  });

  it("keeps the own rows' actions and a hairline above the relayed group with several of each", () => {
    show(["我的一", "我的二", "来自「主对话」：甲", "来自「日报」：乙"], 2);
    expect(ownList()).not.toBeNull();
    expect(group().className).toContain("border-t border-line");
    expect(summary().textContent).toContain("2 条消息来自其他对话");
    click(summary());
    expect(rows()).toHaveLength(4);
    for (const i of [0, 1]) {
      expect(within(i, "[data-queue-edit]")).not.toBeNull();
      expect(within(i, "[data-queue-delete]")).not.toBeNull();
    }
    for (const i of [2, 3]) {
      expect(rows()[i].querySelector("button")).toBeNull();
      expect(rows()[i].querySelector("[data-queue-relayed-toggle]")).toBeNull();
    }
  });

  it("shows a relayed line that is not a conversation_send as its raw text, with no from label", () => {
    show(["日报的通知", "督办消息"], 2);
    click(summary());
    expect(host.querySelector("[data-queue-from]")).toBeNull();
    expect(texts()).toEqual(["日报的通知", "督办消息"]);
    expect(rows()[0].getAttribute("aria-label")).toBe("第 1 条排队消息：其他对话 · 日报的通知 · 对话空闲后送达");
    expect(rows()[0].querySelector("[data-queue-note]")).toBeNull();
  });

  it("has no send icon on a relayed row", () => {
    show(["来自「主对话」：甲"], 1);
    click(summary());
    expect(rows()[0].querySelector("svg")).toBeNull();
  });

  it("opens a cut relayed line in place with its toggle, and closes it again", () => {
    cutLines(true);
    show(["来自「主对话」：一段很长很长的话"], 1);
    click(summary());
    expect(toggle(0).getAttribute("aria-expanded")).toBe("false");
    expect(toggle(0).getAttribute("aria-label")).toBe("展开全文");
    expect(body(0).className).toContain("truncate");
    click(toggle(0));
    expect(toggle(0).getAttribute("aria-expanded")).toBe("true");
    expect(toggle(0).getAttribute("aria-label")).toBe("收起");
    expect(body(0).className).not.toContain("truncate");
    expect(body(0).className).toContain("whitespace-pre-wrap");
    click(toggle(0));
    expect(toggle(0).getAttribute("aria-expanded")).toBe("false");
    expect(body(0).className).toContain("truncate");
  });

  it("toggles a cut relayed line by a click on the row, unless text is selected", () => {
    cutLines(true);
    show(["来自「主对话」：一段很长很长的话"], 1);
    click(summary());
    click(body(0));
    expect(toggle(0).getAttribute("aria-expanded")).toBe("true");
    click(body(0));
    expect(toggle(0).getAttribute("aria-expanded")).toBe("false");
    const sel = vi.spyOn(window, "getSelection").mockReturnValue({ toString: () => "很长" } as unknown as Selection);
    click(body(0));
    sel.mockRestore();
    expect(toggle(0).getAttribute("aria-expanded")).toBe("false");
  });

  it("measures again on closing, so a line opened while cut and widened to fit keeps no toggle", () => {
    cutLines(true);
    show(["来自「主对话」：一段很长很长的话"], 1);
    click(summary());
    click(toggle(0));
    expect(toggle(0).getAttribute("aria-expanded")).toBe("true");
    cutLines(false); // the composer widened while the line was open
    expect(toggle(0).getAttribute("aria-expanded")).toBe("true");
    click(toggle(0));
    expect(host.querySelector("[data-queue-relayed-toggle]")).toBeNull();
    expect(body(0).className).toContain("truncate");
    click(body(0));
    expect(body(0).className).toContain("truncate");
  });

  it("offers no toggle when the relayed line fits", () => {
    cutLines(false);
    show(["来自「主对话」：短"], 1);
    click(summary());
    expect(host.querySelector("[data-queue-relayed-toggle]")).toBeNull();
    click(body(0));
    expect(body(0).className).toContain("truncate");
  });
});

describe("QueuePanel status, always-visible Send now and photo thumbnails (#10871)", () => {
  const photo = (name: string) => `/Users/me/.persona/uploads/2026-11-20/${name}.png`;
  const withPhotos = (...names: string[]) => `[Image #1]\n<attached_images>\n${names.map((n) => `path: ${photo(n)}`).join("\n")}\n</attached_images>`;
  const errorImg = (img: HTMLImageElement) => act(() => void img.dispatchEvent(new Event("error")));

  it("shows the queued status header in full layout and keeps Send now visible without hover on the first row", () => {
    render(<QueuePanel session={session} draftKey="qp-10871-status" canEdit />);
    const header = host.querySelector<HTMLElement>("[data-queue-header]");
    expect(header).not.toBeNull();
    expect(header!.textContent).toContain("已排队，尚未发送");

    const firstRow = rows()[0];
    const firstActions = firstRow.querySelector<HTMLElement>("[data-queue-actions]")!;
    const firstSendNow = firstRow.querySelector<HTMLButtonElement>("[data-send-now]")!;
    expect(firstActions.className).not.toContain("opacity-0");
    expect(firstSendNow.className).not.toContain("opacity-0");
    expect(firstSendNow.textContent).toContain("立即发送");
    expect(firstSendNow.title).toContain("立即将所有排队消息发送给 Claude");

    const secondActions = rows()[1].querySelector<HTMLElement>("[data-queue-actions]")!;
    expect(secondActions.className).toContain("opacity-0");
    expect(rows()[1].querySelector("[data-send-now]")).toBeNull();
  });

  it("omits the full-layout status header in compact mode", () => {
    render(<QueuePanel session={session} draftKey="qp-10871-compact" canEdit compact />);
    expect(host.querySelector("[data-queue-header]")).toBeNull();
  });

  it("renders thumbnails for server-saved photo paths and falls back from thumb to inline download to icon", async () => {
    resetSignedURLCache();
    setToken("tok-test");
    vi.mocked(api).mockImplementation((path, init) =>
      path === "/auth/url-sign" ? (Promise.resolve(mockUrlSignResponse(init)) as ReturnType<typeof api>) : Promise.resolve({} as never),
    );
    try {
      const raw = withPhotos("shot1");
      render(<QueuePanel session={{ ...session, queued: [raw] }} draftKey="qp-10871-thumb" canEdit />);
      await settle();
      const img = rows()[0].querySelector<HTMLImageElement>("[data-queue-photo-thumb]")!;
      expect(img).not.toBeNull();
      expect(img.src).toContain("/file/thumb?");
      expect(img.src).toContain(encodeURIComponent(photo("shot1")));
      expect(img.src).toContain("sig=v1.test");
      expect(img.src).not.toContain("token=");

      const thumb = () => rows()[0].querySelector<HTMLImageElement>("[data-queue-photo-thumb]")!;
      // first error: the same thumbnail signed again (#39379), then the inline file download
      errorImg(img);
      await settle();
      expect(thumb().src).toContain("/file/thumb?");
      errorImg(thumb());
      await settle();
      const inlineImg = thumb();
      expect(inlineImg.src).toContain("/file/download?");
      expect(inlineImg.src).toContain("inline=1");
      expect(inlineImg.src).toContain("sig=v1.test");

      // the download fails too and the file is gone (the probe's 404): fall back gracefully to photo icon
      vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 404 })));
      errorImg(inlineImg);
      await settle();
      errorImg(thumb());
      await settle();
      expect(rows()[0].querySelector("[data-queue-photo-thumb]")).toBeNull();
      expect(rows()[0].querySelector("[data-queue-photo-fallback] svg")).not.toBeNull();
    } finally {
      vi.unstubAllGlobals();
      resetSignedURLCache();
    }
  });

  it("uses local preview data URLs when freshly queued and collapses more than three photos into a +N badge", async () => {
    resetSignedURLCache();
    setToken("tok-test");
    vi.mocked(api).mockImplementation((path, init) =>
      path === "/auth/url-sign" ? (Promise.resolve(mockUrlSignResponse(init)) as ReturnType<typeof api>) : Promise.resolve({} as never),
    );
    try {
      const dataUrl = "data:image/png;base64,iVBORw0KGgo=";
      const fivePhotos = withPhotos("p1", "p2", "p3", "p4", "p5");
      render(
        <QueuePanel
          session={{ ...session, queued: [fivePhotos] }}
          draftKey="qp-10871-multi"
          canEdit
          pending={[{ id: "local", raw: fivePhotos, before: [], images: [{ mime: "image/png", data: "iVBORw0KGgo=" }] }]}
        />,
      );
      await settle();
      const thumbs = [...rows()[0].querySelectorAll<HTMLImageElement>("[data-queue-photo-thumb]")];
      expect(thumbs).toHaveLength(3);
      expect(thumbs[0].getAttribute("src")).toBe(dataUrl);
      expect(thumbs[1].getAttribute("src")).toContain(encodeURIComponent(photo("p2")));
      expect(thumbs[1].getAttribute("src")).toContain("sig=v1.test");
      expect(thumbs[2].getAttribute("src")).toContain(encodeURIComponent(photo("p3")));
      expect(thumbs[2].getAttribute("src")).toContain("sig=v1.test");
      const overflow = rows()[0].querySelector<HTMLElement>("[data-queue-photo-overflow]");
      expect(overflow?.textContent).toBe("+2");
    } finally {
      resetSignedURLCache();
    }
  });
});

describe("QueuePanel pull-back lifecycle and cross-session isolation", () => {
  it("still restores text and images to the originating draft when unmounting after the last queued item empties before HTTP resolves", async () => {
    let resolvePull!: (v: unknown) => void;
    vi.mocked(api).mockReturnValue(new Promise((r) => { resolvePull = r; }));
    const draftEvents: DraftEvent[] = [];
    const unsub = onDraftEvent("qp-unmount-last", (e) => draftEvents.push(e));
    try {
      const single = { ...session, queued: ["最后一条排队消息"] } as unknown as Session;
      render(<QueuePanel session={single} draftKey="qp-unmount-last" canEdit />);
      click(within(0, "[data-queue-edit]"));
      expect(calls()).toEqual([["/sessions/m/s/queue", { keep: [] }]]);

      // Queue-emptying push unmounts QueuePanel while the composer for qp-unmount-last stays mounted.
      render(null);
      expect(host.innerHTML).toBe("");

      resolvePull({
        queue: ["最后一条排队消息"],
        images: [[{ mime: "image/png", data: "AAAA" }]],
      });
      await settle();

      expect(draftEvents).toEqual([
        { type: "append", text: "最后一条排队消息" },
        { type: "image", image: { name: "photo-1.png", mime: "image/png", data: "AAAA" } },
      ]);
    } finally {
      unsub();
    }
  });

  it("never restores into session B or unlocks session A2 on cross-session / ABA switches while an edit pull-back is in flight", async () => {
    let resolveA1!: (v: unknown) => void;
    let resolveA2!: (v: unknown) => void;
    vi.mocked(api)
      .mockReturnValueOnce(new Promise((r) => { resolveA1 = r; }))
      .mockReturnValueOnce(new Promise((r) => { resolveA2 = r; }));

    const eventsA: DraftEvent[] = [];
    const eventsB: DraftEvent[] = [];
    const unsubA = onDraftEvent("qp-aba-a", (e) => eventsA.push(e));
    const unsubB = onDraftEvent("qp-aba-b", (e) => eventsB.push(e));
    try {
      const sessionA = { ...session, machine_id: "m-a", session_id: "s-a", queued: ["A 第一条", "A 第二条"] } as unknown as Session;
      const sessionB = { ...session, machine_id: "m-b", session_id: "s-b", queued: ["B 第一条"] } as unknown as Session;

      // Start pull-back in session A (request #1 stays pending).
      render(<QueuePanel session={sessionA} draftKey="qp-aba-a" canEdit />);
      click(within(0, "[data-queue-edit]"));
      expect(within(1, "[data-queue-delete]").hasAttribute("disabled")).toBe(true);

      // Switch to session B while A1 is in flight: B is interactive and unlocked.
      render(<QueuePanel session={sessionB} draftKey="qp-aba-b" canEdit />);
      expect(within(0, "[data-queue-delete]").hasAttribute("disabled")).toBe(false);

      // ABA: return to session A and start delete #2 on row 1.
      render(<QueuePanel session={sessionA} draftKey="qp-aba-a" canEdit />);
      expect(within(1, "[data-queue-delete]").hasAttribute("disabled")).toBe(false);
      click(within(1, "[data-queue-delete]"));
      expect(within(0, "[data-queue-edit]").hasAttribute("disabled")).toBe(true);

      // Stale A1 edit resolves late: restores strictly to A's draft (never B) and does NOT unlock A2.
      resolveA1({
        queue: ["A 第一条", "A 第二条"],
        images: [[{ mime: "image/png", data: "BBBB" }]],
      });
      await settle();

      expect(eventsB).toEqual([]);
      expect(eventsA).toEqual([
        { type: "append", text: "A 第一条" },
        { type: "image", image: { name: "photo-1.png", mime: "image/png", data: "BBBB" } },
      ]);
      expect(within(0, "[data-queue-edit]").hasAttribute("disabled")).toBe(true);

      // Active A2 delete resolves: row 1 remains held out until the pushed queue arrives, then unlocks cleanly.
      resolveA2({ queue: ["A 第一条", "A 第二条"] });
      await settle();
      expect(texts()).toEqual(["A 第一条"]);
      render(<QueuePanel session={{ ...sessionA, queued: ["A 第一条"] }} draftKey="qp-aba-a" canEdit />);
      expect(within(0, "[data-queue-edit]").hasAttribute("disabled")).toBe(false);
    } finally {
      unsubA();
      unsubB();
    }
  });
});

// Interactive Claude Code: the row names what can be taken back; the session queue stays empty.
describe("QueuePanel interactive withdrawal", () => {
  const typed = { id: "typed", raw: "Same", queued: true, posting: false };
  const waits = { id: "waits", raw: "Same", queued: true, posting: false };
  const row = (ids: string[] | undefined): Session => ({
    ...session, queued: [], capabilities: { queue_edit: false, queue_withdraw: ids?.map((id) => ({ client_msg_id: id, text: "Same" })) },
  });
  function draw(optimistic: { id: string; raw: string; queued?: boolean; posting?: boolean }[], ids: string[] | undefined) {
    const removed = vi.fn(), notify = vi.fn(), restore = vi.fn();
    render(<QueuePanel session={row(ids)} draftKey="qp-interactive" canEdit persona="Persona" optimistic={optimistic}
      cancelQueued={() => false} onQueueRemoved={removed} onNotify={notify} onRestoreQueued={restore} />);
    return { removed, notify, restore };
  }

  it("offers Edit and Delete only for a message Claude Code was not given", () => {
    draw([typed, waits], ["waits"]);
    expect(texts()).toEqual(["Same", "Same"]);
    expect(rows().map((r) => [Boolean(r.querySelector("[data-queue-edit]")), Boolean(r.querySelector("[data-queue-delete]"))]))
      .toEqual([[false, false], [true, true]]);
    expect(host.querySelector("[data-queue-handle]")).toBeNull();
  });

  it.each(["delete", "edit"])("%s names the message and succeeds only on the answer", async (action) => {
    let answer!: (r: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise((r) => { answer = r; }));
    const { removed, notify, restore } = draw([typed, waits], ["waits"]);
    click(within(1, `[data-queue-${action}]`));
    await settle();
    expect(calls()).toEqual([["/sessions/m/s/queue/withdraw", { client_msg_id: "waits" }]]);
    expect([removed, notify, restore].map((f) => f.mock.calls.length)).toEqual([0, 0, 0]);
    answer({ client_msg_id: "waits", queue: ["Same"], images: [[{ mime: "image/png", data: "AA==" }]] });
    await settle();
    expect(removed).toHaveBeenCalledExactlyOnceWith(["waits"]);
    expect(notify).toHaveBeenCalledExactlyOnceWith(t(action === "delete" ? "chat-queuepanel.deleted" : "chat-queuepanel.pulled_back"), "ok");
    expect(restore).toHaveBeenCalledTimes(action === "edit" ? 1 : 0);
    if (action === "edit") expect([restore.mock.calls[0][2].text, restore.mock.calls[0][3].length]).toEqual(["Same", 1]);
  });

  it.each(["delete", "edit"])("%s of a message given meanwhile says so at once and keeps it", async (action) => {
    vi.mocked(api).mockRejectedValueOnce(new ApiError(409, "Claude has it", { code: "queue_taken" }));
    const { removed, notify, restore } = draw([waits], ["waits"]);
    click(within(0, `[data-queue-${action}]`));
    await settle();
    expect(notify).toHaveBeenCalledExactlyOnceWith("Claude has it", "error");
    expect(texts()).toEqual(["Same"]);
    expect(removed).not.toHaveBeenCalled();
    expect(restore).not.toHaveBeenCalled();
  });

  it.each(["delete", "edit"])("%s claims nothing when the answer names no such message", async (action) => {
    vi.mocked(api).mockResolvedValueOnce({ queue: ["B", "C"] });
    const { removed, notify, restore } = draw([waits], ["waits"]);
    click(within(0, `[data-queue-${action}]`));
    await settle();
    expect(notify.mock.calls.map(([, tone]) => tone)).toEqual(["error"]);
    expect(texts()).toEqual(["Same"]);
    expect(removed).not.toHaveBeenCalled();
    expect(restore).not.toHaveBeenCalled();
  });

  it("asks for a message whose send has not answered, and never settles it locally", async () => {
    vi.mocked(api).mockRejectedValueOnce(new ApiError(409, "Claude has it", { code: "queue_taken" }));
    const { removed, notify } = draw([{ ...waits, queued: false, posting: true }], []);
    click(within(0, "[data-queue-delete]"));
    await settle();
    expect(calls()).toEqual([["/sessions/m/s/queue/withdraw", { client_msg_id: "waits" }]]);
    expect(notify).toHaveBeenCalledExactlyOnceWith("Claude has it", "error");
    expect(removed).not.toHaveBeenCalled();
  });
});

describe("QueuePanel quotes and comments (#27291)", () => {
  const two = [
    { text: "评测接入对齐报告", comment: { body: "排进待办" } },
    { text: "基准测试认领", comment: { body: "接一下我们的部分" } },
  ];
  const previews = (row: number) => [...rows()[row].querySelectorAll<HTMLElement>("[data-comment-preview], [data-quote-preview]")];
  const more = (row: number) => [...rows()[row].querySelectorAll("[data-queue-more-quotes]")].map((m) => [m.textContent, m.classList.contains("hidden")]);

  it("draws the comments a message leads with as the sent bubble's one-line previews, then its words, never the raw blocks", () => {
    render(<QueuePanel session={{ ...session, queued: [withQuoteBlock(two, "周五前提醒我"), "第二条"] }} draftKey="qp-quotes" canEdit />);
    expect(texts()[0]).not.toMatch(/Comment|Selected text|>/);
    expect(previews(0).map((p) => [p.querySelector("[data-comment-preview-excerpt]")!.textContent, p.querySelector("[data-comment-preview-note]")!.textContent]))
      .toEqual([["评测接入对齐报告", "排进待办"], ["基准测试认领", "接一下我们的部分"]]);
    expect(within(0, "[data-queue-row-words]").textContent).toBe("周五前提醒我");
    // the second preview gives way to "+1" on a line too narrow for both (a container query decides which shows)
    expect(previews(0)[1].closest("[data-queue-wide-quote]")?.className).toBe("hidden @min-[24rem]/qrow:contents");
    expect(previews(0)[0].closest("[data-queue-wide-quote]")).toBeNull();
    expect(more(0)).toEqual([["+1", false]]);
    // the label (and the tooltip of a cut line) says it all in words
    expect(rows()[0].getAttribute("aria-label")).toBe("第 1 条排队消息：“评测接入对齐报告” 排进待办 · “基准测试认领” 接一下我们的部分 · 周五前提醒我");
    // a row without quotes keeps its one paragraph
    expect(within(1, "[data-queue-row-body]").tagName).toBe("P");
    expect(previews(1)).toEqual([]);
  });

  it("counts the quotes past two, and draws a plain quote as its words", () => {
    const three = [...two, { text: "第三处", comment: { body: "也看看" } }];
    render(<QueuePanel session={{ ...session, queued: [withQuoteBlock(three, ""), withQuoteBlock([{ text: "周三的会挪到周四" }], "通知参会的人")] }} draftKey="qp-quotes" canEdit />);
    expect(previews(0)).toHaveLength(2);
    expect(more(0)).toEqual([["+2", false], ["+1", true]]);
    expect(rows()[0].querySelector("[data-queue-row-words]")).toBeNull();
    expect(previews(1).map((p) => [p.hasAttribute("data-quote-preview"), p.textContent])).toEqual([[true, "周三的会挪到周四"]]);
    expect(within(1, "[data-queue-row-words]").textContent).toBe("通知参会的人");
    expect(rows()[1].getAttribute("aria-label")).toBe("第 2 条排队消息：“周三的会挪到周四” · 通知参会的人");
  });

  it("puts the whole message in the tooltip only when a preview or the words are cut", () => {
    const proto = HTMLElement.prototype;
    const saved = { sw: Object.getOwnPropertyDescriptor(proto, "scrollWidth"), cw: Object.getOwnPropertyDescriptor(proto, "clientWidth") };
    const cut = (on: boolean) => {
      Object.defineProperty(proto, "scrollWidth", { configurable: true, get(this: HTMLElement) { return on && this.hasAttribute("data-comment-preview-note") ? 300 : 100; } });
      Object.defineProperty(proto, "clientWidth", { configurable: true, get: () => 100 });
    };
    try {
      render(<QueuePanel session={{ ...session, queued: [withQuoteBlock(two, "周五前提醒我")] }} draftKey="qp-quotes" canEdit />);
      const body = within(0, "[data-queue-row-body]");
      cut(false);
      act(() => body.dispatchEvent(new MouseEvent("pointerover", { bubbles: true })));
      expect(body.hasAttribute("title")).toBe(false);
      cut(true);
      act(() => body.dispatchEvent(new MouseEvent("pointerover", { bubbles: true })));
      expect(body.title).toBe("“评测接入对齐报告” 排进待办 · “基准测试认领” 接一下我们的部分 · 周五前提醒我");
    } finally {
      for (const [k, d] of [["scrollWidth", saved.sw], ["clientWidth", saved.cw]] as const) {
        if (d) Object.defineProperty(proto, k, d);
        else delete (proto as unknown as Record<string, unknown>)[k];
      }
    }
  });

  it("pulls a quoted message back to edit as it was composed: its comments above the box, its words in it (#29430)", async () => {
    const raw = withQuoteBlock(two, "周五前提醒我");
    vi.mocked(api).mockResolvedValue({ queue: [raw, "第二条"] });
    const events: DraftEvent[] = [];
    const unsub = onDraftEvent("qp-quotes-edit", (e) => events.push(e));
    try {
      render(<QueuePanel session={{ ...session, queued: [raw, "第二条"] }} draftKey="qp-quotes-edit" canEdit />);
      click(within(0, "[data-queue-edit]"));
      await settle();
      expect(calls()).toEqual([["/sessions/m/s/queue", { keep: [1] }]]);
      expect(events).toEqual([{ type: "append", text: "周五前提醒我" }]);
      expect(getQuotes("qp-quotes-edit").list.map((q) => [q.text, q.comment?.body])).toEqual(two.map((q) => [q.text, q.comment.body]));
      // sent again, it is the same message
      expect(withQuoteBlock(getQuotes("qp-quotes-edit").list, "周五前提醒我")).toBe(raw);
    } finally {
      unsub();
      setQuotes("qp-quotes-edit", []);
    }
  });
});

describe("receipt withdrawal", () => {
  beforeEach(() => { vi.useFakeTimers(); });
  afterEach(() => { vi.useRealTimers(); });
  const advance = (ms = 4001) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
  const page = (queued: string[], state: Session["state"] = "working", relayed = 0) => ({
    sessions: [{ ...session, state, queued, queued_relayed: relayed }], remove: [], total: 1, has_more: false, revision: "fresh",
  });
  function start(action: string, index = 0, raw = ["A"], state: Session["state"] = "working", local = false) {
    const entries = raw.map((text, i) => ({ id: "send-" + i, raw: text, before: [], queued: !local, posting: false }));
    const removed = vi.fn(), notify = vi.fn(), restore = vi.fn();
    const draw = (queued: string[]) => render(
      <QueuePanel session={{ ...session, state, queued }} draftKey="receipt" canEdit pending={entries}
        optimistic={entries} cancelQueued={() => false} onQueueRemoved={removed} onNotify={notify} onRestoreQueued={restore} />,
    );
    draw([]);
    click(within(index, '[data-queue-' + action + ']'));
    return { removed, notify, restore, draw };
  }

  for (const action of ["delete", "edit"]) {
    it.each([0, 1].flatMap(index => [true, false].map(same => ({ index, same }))))(
      action + " checks the queue before withdrawing index=$index same=$same", async ({ index, same }) => {
        const raw = ["A", same ? "A" : "B"];
        const queue = [...raw, "C"];
        let confirm!: (answer: unknown) => void;
        vi.mocked(api).mockResolvedValueOnce(page([...queue, "relay"], "working", 1))
          .mockReturnValueOnce(new Promise(resolve => { confirm = resolve; }));
        const { removed, notify, restore } = start(action, index, raw);
        await advance();
        expect(calls()).toEqual([
          ["/sessions?summary=0&limit=50&machine_id=m&session_id=s", undefined],
          ["/sessions/m/s/queue", { keep: [1 - index, 2], expected_queue: queue }],
        ]);
        expect(removed).not.toHaveBeenCalled();
        expect(notify).not.toHaveBeenCalled();
        expect(restore).not.toHaveBeenCalled();
        confirm({ queue });
        await advance(0);
        expect(removed).toHaveBeenCalledExactlyOnceWith(["send-" + index]);
        expect(notify).toHaveBeenCalledExactlyOnceWith(t(action === "delete" ? "chat-queuepanel.deleted" : "chat-queuepanel.pulled_back"), "ok");
        expect(restore).toHaveBeenCalledTimes(action === "edit" ? 1 : 0);
        if (action === "edit") expect(restore.mock.calls[0][2].text).toBe(raw[index]);
      },
    );

    it.each(["unknown", "working"] as const)(action + " preserves a missing %s row until retry", async (state) => {
      vi.mocked(api).mockResolvedValueOnce(page([], state));
      const { removed, notify, restore } = start(action, 0, ["A"], state);
      await advance(1);
      expect(removed).not.toHaveBeenCalled();
      expect(notify).not.toHaveBeenCalled();
      await advance();
      expect(texts()).toEqual(["A"]);
      expect(removed).not.toHaveBeenCalled();
      expect(restore).not.toHaveBeenCalled();
      expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
    });

    it(action + " clears a consumed message after two fresh idle reads", async () => {
      vi.mocked(api).mockResolvedValueOnce(page([], "idle")).mockResolvedValueOnce(page([], "idle"));
      const { removed, notify, restore } = start(action, 0, ["A"], "idle");
      await advance(10);
      expect(removed).not.toHaveBeenCalled();
      await advance(3990);
      expect(api).toHaveBeenCalledTimes(2);
      for (const [, init] of vi.mocked(api).mock.calls) expect(init).toMatchObject({ dedupe: false });
      expect(removed).toHaveBeenCalledExactlyOnceWith(["send-0"]);
      expect(restore).not.toHaveBeenCalled();
      expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.already_sent"), "error");
    });

    it(action + " keeps the row on lookup failure", async () => {
      vi.mocked(api).mockRejectedValueOnce(new Error("offline"));
      const { removed, notify, restore } = start(action);
      await advance();
      expect(removed).not.toHaveBeenCalled();
      expect(restore).not.toHaveBeenCalled();
      expect(texts()).toEqual(["A"]);
      expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
    });

    it(action + " keeps the local fallback for an unaccepted send", async () => {
      const { removed, restore } = start(action, 0, ["A"], "idle", true);
      await advance();
      expect(api).not.toHaveBeenCalled();
      expect(removed).toHaveBeenCalledExactlyOnceWith(["send-0"]);
      expect(restore).toHaveBeenCalledTimes(action === "edit" ? 1 : 0);
    });
  }

  it.each(["delete", "edit"])("%s of a listed row claims nothing when the node answers another queue", async (action) => {
    vi.mocked(api).mockResolvedValueOnce({ queue: ["B"] });
    const removed = vi.fn(), notify = vi.fn(), restore = vi.fn();
    render(<QueuePanel session={{ ...session, queued: ["A"] }} draftKey="old" canEdit onQueueRemoved={removed} onNotify={notify} onRestoreQueued={restore} />);
    click(within(0, `[data-queue-${action}]`));
    await advance(5);
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
    expect(removed).not.toHaveBeenCalled();
    expect(restore).not.toHaveBeenCalled();
    expect(texts()).toEqual(["A"]);
  });

  describe("where the node checks expected_queue", () => {
    const checked = { capabilities: { queue_expected: true } };
    const first = { id: "q1", raw: "Q1", before: [] as string[], queued: true, posting: false };
    const second = { id: "q2", raw: "Q2", before: [] as string[], queued: true, posting: false };
    const read = (queued: string[], extra: Partial<Session> = checked) => {
      const answer = page(queued);
      return { ...answer, sessions: [{ ...answer.sessions[0], ...extra }] };
    };
    const changed = () => new ApiError(409, "changed", { code: "queue_changed" });
    function open(queued: string[], pending = [first, second], extra: Partial<Session> = checked) {
      const removed = vi.fn(), notify = vi.fn(), restore = vi.fn();
      const draw = (queue: string[]) => render(
        <QueuePanel session={{ ...session, ...extra, queued: queue }} draftKey="checked" canEdit pending={pending} optimistic={pending}
          cancelQueued={() => false} onQueueRemoved={removed} onNotify={notify} onRestoreQueued={restore} />,
      );
      draw(queued);
      return { removed, notify, restore, draw };
    }
    const edits = () => calls().filter(([path]) => path === "/sessions/m/s/queue").map(([, json]) => json);

    it.each(["delete", "edit"])("%s takes the first message out while the second has not shown", async (action) => {
      vi.mocked(api).mockResolvedValueOnce(read(["Q1"])).mockResolvedValueOnce({ queue: ["Q1"] });
      const { removed, notify, restore } = open([]);
      click(within(0, `[data-queue-${action}]`));
      await advance(5);
      expect(edits()).toEqual([{ keep: [], expected_queue: ["Q1"] }]);
      expect(removed).toHaveBeenCalledExactlyOnceWith(["q1"]);
      expect(notify).toHaveBeenCalledExactlyOnceWith(t(action === "delete" ? "chat-queuepanel.deleted" : "chat-queuepanel.pulled_back"), "ok");
      expect(restore.mock.calls.map((c) => c[2].text)).toEqual(action === "edit" ? ["Q1"] : []);
    });

    it("does the same when a push already shows the first", async () => {
      vi.mocked(api).mockResolvedValue({ queue: ["Q1"] });
      const { draw, removed } = open([]);
      draw(["Q1"]);
      click(within(0, "[data-queue-delete]"));
      await advance(5);
      expect(edits()).toEqual([{ keep: [], expected_queue: ["Q1"] }]);
      expect(removed).toHaveBeenCalledExactlyOnceWith(["q1"]);
    });

    it("never sends a refused edit again: the same words can be another message by then", async () => {
      const ids = ["first"];
      const dropped: string[] = [];
      const queue = () => ids.map((id) => id === "other" ? "Q2" : "Q1");
      vi.mocked(api).mockImplementation(async (path, init) => {
        if (path !== "/sessions/m/s/queue") return read(queue());
        if (ids[0] === "first") {
          ids.splice(0, 1, "second", "other");
          throw changed();
        }
        const { keep } = (init as { json: { keep: number[] } }).json;
        dropped.push(...ids.filter((_, i) => !keep.includes(i)));
        return { queue: queue() };
      });
      const { removed, notify } = open(["Q1"], []);
      click(within(0, "[data-queue-delete]"));
      await advance();
      expect({ dropped, edits: edits().length }).toEqual({ dropped: [], edits: 1 });
      expect(removed).not.toHaveBeenCalled();
      expect(texts()).toEqual(["Q1"]);
      expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
    });

    it.each(["delete", "edit"])("sends no %s of a listed row after the deadline of its click", async (action) => {
      const { inSendOrder, outboxKey } = await import("../../lib/outbox");
      let release!: () => void;
      const turn = inSendOrder(outboxKey("m", "s"), () => new Promise<void>((resolve) => { release = resolve; }));
      vi.mocked(api).mockResolvedValue({ queue: ["Q1"] });
      const { removed, notify, restore } = open(["Q1"], []);
      click(within(0, `[data-queue-${action}]`));
      await advance(5000);
      release();
      await turn;
      await advance(5);
      expect(edits()).toEqual([]);
      expect(removed).not.toHaveBeenCalled();
      expect(restore).not.toHaveBeenCalled();
      expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
    });

    it("waits for every message when the fresh read no longer has the check", async () => {
      vi.mocked(api).mockResolvedValueOnce(read(["Q1"], {})).mockResolvedValue({ queue: ["Q1", "Q2"] });
      const { removed, notify } = open([]);
      click(within(0, "[data-queue-delete]"));
      await advance();
      expect(edits()).toEqual([]);
      expect(removed).not.toHaveBeenCalled();
      expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
    });

    it("still waits for a message with the same words", async () => {
      vi.mocked(api).mockResolvedValue(read(["Q1"]));
      const { removed, notify } = open([], [first, { ...second, raw: "Q1" }]);
      click(within(0, "[data-queue-delete]"));
      await advance();
      expect(edits()).toEqual([]);
      expect(removed).not.toHaveBeenCalled();
      expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
    });

    it("waits for every message on an older node, before and after the read", async () => {
      vi.mocked(api).mockResolvedValue(read(["Q1"], {}));
      const { draw, removed, notify } = open([], undefined, {});
      click(within(0, "[data-queue-delete]"));
      await advance(5);
      draw(["Q1"]);
      await advance();
      expect(edits()).toEqual([]);
      expect(removed).not.toHaveBeenCalled();
      expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
    });
  });

  it("reports a queue_taken refusal between the check and edit without restoring a draft", async () => {
    vi.mocked(api).mockResolvedValueOnce(page(["A"]))
      .mockRejectedValueOnce(new ApiError(409, "taken", { code: "queue_taken" }));
    const { removed, notify, restore } = start("edit");
    await advance();
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.already_sent"), "error");
    expect(removed).toHaveBeenCalledExactlyOnceWith(["send-0"]);
    expect(restore).not.toHaveBeenCalled();
  });

  it("does not assume an acknowledged write without a queue flag is still local", async () => {
    const notify = vi.fn(), removed = vi.fn();
    const entry = { id: "write", raw: "A", posting: false, acceptedAt: Date.now() };
    vi.mocked(api).mockResolvedValueOnce(page([]));
    render(<QueuePanel session={{ ...session, queued: [] }} draftKey="write" canEdit
      optimistic={[entry]} onQueueRemoved={removed} onNotify={notify} />);
    click(within(0, "[data-queue-delete]"));
    await advance();
    expect(removed).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });

  it("lets a push during the lookup win exactly once", async () => {
    let answer!: (value: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise(resolve => { answer = resolve; }))
      .mockResolvedValueOnce(page(["A"])).mockResolvedValueOnce({ queue: ["A"] });
    const { draw, removed, notify } = start("delete");
    await advance(1);
    draw(["A"]);
    await advance(1);
    answer(page([], "idle"));
    await advance();
    expect(calls().filter(([path]) => path === "/sessions/m/s/queue")).toHaveLength(1);
    expect(removed).toHaveBeenCalledExactlyOnceWith(["send-0"]);
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.deleted"), "ok");
  });

  it("ignores a lookup that finishes after the retry deadline", async () => {
    let answer!: (value: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise(resolve => { answer = resolve; }));
    const { removed, notify } = start("delete");
    await advance();
    answer(page(["A"]));
    await advance(1);
    expect(api).toHaveBeenCalledTimes(1);
    expect(removed).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });

  it("never reuses a lookup started before the receipt", async () => {
    vi.mocked(api).mockResolvedValueOnce(page([]));
    start("delete");
    await advance();
    expect(api).toHaveBeenCalledWith(expect.stringContaining("summary=0"), expect.objectContaining({ dedupe: false }));
  });

  it("rejects an older lookup missing a newer queue push", async () => {
    let answer!: (value: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(new Promise(resolve => { answer = resolve; }));
    const { draw, removed, notify } = start("delete");
    await advance(1);
    draw(["New"]);
    answer(page(["A"]));
    await advance();
    expect(api).toHaveBeenCalledTimes(1);
    expect(removed).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });

  it("does not guess which identical send survived", async () => {
    vi.mocked(api).mockResolvedValueOnce(page(["A"]));
    const { removed, notify } = start("delete", 0, ["A", "A"]);
    await advance();
    expect(removed).not.toHaveBeenCalled();
    expect(api).toHaveBeenCalledTimes(1);
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });

  it("uses the legacy list and refuses a changed edit response", async () => {
    vi.mocked(api).mockResolvedValueOnce({}).mockResolvedValueOnce({ sessions: page(["A"]).sessions })
      .mockResolvedValueOnce({ queue: ["B"] });
    const { removed, notify, restore } = start("edit");
    await advance();
    expect(calls().map(([path]) => path)).toEqual([
      "/sessions?summary=0&limit=50&machine_id=m&session_id=s", "/sessions", "/sessions/m/s/queue",
    ]);
    expect(removed).not.toHaveBeenCalled();
    expect(restore).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledWith(expect.any(String), "error");
  });

  for (const action of ["delete", "edit"]) {
    it(action + " reserves an exact match before a preview", async () => {
      const queue = ["Plan...", "Plan tomorrow", "C"];
      vi.mocked(api).mockResolvedValueOnce(page(queue)).mockResolvedValueOnce({ queue });
      const { notify, restore } = start(action, 0, ["Plan tomorrow"]);
      await advance(5);
      expect({ body: calls()[1][1], ok: notify.mock.calls[0][1], draft: restore.mock.calls[0]?.[2].text }).toEqual({
        body: { keep: [0, 2], expected_queue: queue },
        ok: "ok",
        draft: action === "edit" ? "Plan tomorrow" : undefined,
      });
    });
    it(action + " idle read precedes queue push", async () => {
      vi.mocked(api)
        .mockResolvedValueOnce(page([], "idle"))
        .mockResolvedValueOnce({ queue: ["A"] });
      const { removed, notify, draw } = start(action, 0, ["A"], "idle");
      await advance(10);
      const premature = removed.mock.calls.length;
      const sent = notify.mock.calls.some(([s]) => s === t("chat-queuepanel.already_sent"));
      draw(["A"]);
      await advance(10);
      expect({ premature, sent, posts: calls().slice(1) }).toEqual({
        premature: 0,
        sent: false,
        posts: [["/sessions/m/s/queue", { keep: [] }]],
      });
    });
  }
  it("reads the queue only after earlier sends finish and keeps the new message", async () => {
    const { inSendOrder, outboxKey } = await import("../../lib/outbox");
    let release!: () => void;
    const turn = inSendOrder(
      outboxKey("m", "s"),
      () =>
        new Promise<void>((resolve) => {
          release = resolve;
        })
    );
    const queue = ["A"];
    vi.mocked(api)
      .mockImplementationOnce(async () => page([...queue]))
      .mockResolvedValueOnce({ queue });
    const { notify } = start("delete");
    await advance(5);
    const early = calls().length;
    queue.push("B");
    release();
    await turn;
    await advance(5);
    expect(early).toBe(0);
    expect(calls()[1]).toEqual(["/sessions/m/s/queue", { keep: [1], expected_queue: ["A", "B"] }]);
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.deleted"), "ok");
  });

  it("does not start a lookup after spending the deadline behind an earlier send", async () => {
    const { inSendOrder, outboxKey } = await import("../../lib/outbox");
    let release!: () => void;
    const turn = inSendOrder(
      outboxKey("m", "s"),
      () =>
        new Promise<void>((resolve) => {
          release = resolve;
        })
    );
    vi.mocked(api)
      .mockResolvedValueOnce(page(["A"]))
      .mockResolvedValueOnce({ queue: ["A"] });
    const { notify, removed } = start("delete");
    await advance();
    release();
    await turn;
    await advance(1);
    expect(api).not.toHaveBeenCalled();
    expect(removed).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });

  it.each([
    ["Plan...", "Plan…"],
    ["Plan tomorrow", "Plan tomorrow"],
  ])("keeps the message when either %s or %s could be the target", async (first, second) => {
    vi.mocked(api)
      .mockResolvedValueOnce(page([first, second]))
      .mockResolvedValueOnce({ queue: [first, second] });
    const { notify, removed, restore } = start("edit", 0, ["Plan tomorrow"]);
    await advance();
    expect(api).toHaveBeenCalledTimes(1);
    expect(removed).not.toHaveBeenCalled();
    expect(restore).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });

  it("withdraws a row found on the second read", async () => {
    vi.mocked(api)
      .mockResolvedValueOnce(page([], "idle"))
      .mockResolvedValueOnce(page(["A", "B"]))
      .mockResolvedValueOnce({ queue: ["A", "B"] });
    const { notify } = start("delete");
    await advance();
    expect(calls()[2]).toEqual(["/sessions/m/s/queue", { keep: [1], expected_queue: ["A", "B"] }]);
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.deleted"), "ok");
  });

  it.each(["pending", "settled"])("rejects a mismatched edit reply when a push takes over a %s read", async (phase) => {
    if (phase === "pending") {
      // The new turn waits behind the aborted read, so it takes a fresh snapshot.
      vi.mocked(api)
        .mockReturnValueOnce(new Promise(() => {}))
        .mockResolvedValueOnce(page(["A"]));
    } else {
      vi.mocked(api).mockResolvedValueOnce(page([]));
    }
    vi.mocked(api).mockResolvedValueOnce({ queue: ["B"] });
    const { draw, notify, restore, removed } = start("edit");
    await advance(5);
    draw(["A"]);
    await advance(5);
    expect(calls().filter(([path]) => path === "/sessions/m/s/queue")).toHaveLength(1);
    expect(notify).toHaveBeenCalledExactlyOnceWith(expect.any(String), "error");
    expect(restore).not.toHaveBeenCalled();
    expect(removed).not.toHaveBeenCalled();
  });

  it.each(["switch", "unmount"])("ignores a response after %s", async (mode) => {
    let resolve!: (v: unknown) => void;
    vi.mocked(api)
      .mockReturnValueOnce(
        new Promise((r) => {
          resolve = r;
        })
      )
      .mockResolvedValueOnce({ queue: ["A"] });
    const { notify, removed, restore } = start("edit");
    await advance(1);
    if (mode === "switch") render(<QueuePanel session={{ ...session, session_id: "other" }} draftKey="other" canEdit />);
    if (mode === "unmount") render(null);
    resolve(page(["A"]));
    await advance();
    expect([calls().length, notify.mock.calls.length, removed.mock.calls.length, restore.mock.calls.length]).toEqual([1, 0, 0, 0]);
  });
  it.each(["delete", "edit"])("settles local %s in an unknown session", async (action) => {
    const { removed, restore } = start(action, 0, ["A"], "unknown", true);
    await advance(3999);
    expect(removed).not.toHaveBeenCalled();
    await advance(2);
    expect(removed).toHaveBeenCalledOnce();
    expect(restore).toHaveBeenCalledTimes(action === "edit" ? 1 : 0);
    expect(api).not.toHaveBeenCalled();
  });
  it.each(["delete", "edit"])("cancels before POST for %s", async (action) => {
    const removed = vi.fn(),
      restore = vi.fn(),
      cancel = vi.fn(() => true);
    render(
      <QueuePanel
        session={{ ...session, queued: [] }}
        draftKey="local"
        canEdit
        optimistic={[{ id: "a", raw: "A", posting: true }]}
        cancelQueued={cancel}
        onRestoreQueued={restore}
        onQueueRemoved={removed}
      />
    );
    click(within(0, "[data-queue-" + action + "]"));
    await advance(1);
    expect(cancel).toHaveBeenCalledExactlyOnceWith("a");
    expect(removed).toHaveBeenCalledOnce();
    expect(restore).toHaveBeenCalledTimes(action === "edit" ? 1 : 0);
    expect(api).not.toHaveBeenCalled();
  });
  it("submits only once on a rapid double click", async () => {
    let resolve!: (v: unknown) => void;
    vi.mocked(api)
      .mockReturnValueOnce(
        new Promise((r) => {
          resolve = r;
        })
      )
      .mockResolvedValueOnce({ queue: ["A"] });
    const removed = vi.fn(),
      notify = vi.fn(),
      restore = vi.fn();
    const a = { id: "a", raw: "A", before: [], posting: false, queued: true };
    render(
      <QueuePanel
        session={{ ...session, queued: [] }}
        draftKey="double"
        canEdit
        pending={[a]}
        optimistic={[a]}
        onQueueRemoved={removed}
        onNotify={notify}
        onRestoreQueued={restore}
      />
    );
    const button = within(0, "[data-queue-edit]");
    act(() => {
      button.click();
      button.click();
    });
    await advance(1);
    resolve(page(["A"]));
    await advance();
    expect([calls().length, notify.mock.calls.length, removed.mock.calls.length, restore.mock.calls.length]).toEqual([2, 1, 1, 1]);
  });
  it("does not count a second reference to the same pending ID as a second send", async () => {
    const entry = { id: "one", raw: "A", before: [], queued: true, posting: false };
    const removed = vi.fn(), notify = vi.fn();
    vi.mocked(api).mockResolvedValueOnce(page(["A", "A"])).mockResolvedValueOnce({ queue: ["A", "A"] });
    render(<QueuePanel session={{ ...session, queued: [] }} draftKey="duplicate" canEdit
      pending={[entry, { ...entry }]} optimistic={[entry]} onQueueRemoved={removed} onNotify={notify} />);
    click(within(0, "[data-queue-delete]"));
    await advance();
    expect(api).toHaveBeenCalledTimes(1);
    expect(removed).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });

  it("removes a consumed row from the rendered pending list after two idle reads", async () => {
    const { partitionPendingForRender, removeWithdrawnQueuedIds } = await import("./queue-handoff");
    let pending = [{ id: "consumed", raw: "A", before: [], queued: true, queueing: true, at: Date.now() }];
    const notify = vi.fn();
    const show = () => render(
      <QueuePanel session={{ ...session, state: "idle", queued: [] }} canEdit draftKey="consumed"
        pending={pending} optimistic={partitionPendingForRender(pending, [], "idle").optimisticQueue}
        onQueueRemoved={ids => { pending = removeWithdrawnQueuedIds(pending, ids); }} onNotify={notify} />,
    );
    vi.mocked(api).mockResolvedValueOnce(page([], "idle")).mockResolvedValueOnce(page([], "idle"));
    show();
    click(within(0, "[data-queue-edit]"));
    await advance(100);
    show();
    expect(texts()).toEqual(["A"]);
    await advance(3900);
    show();
    expect(texts()).toEqual([]);
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.already_sent"), "error");
  });

  it("a second identical row is still queued after FIFO dequeue", async () => {
    const a = { id: "new", raw: "A", before: ["A"], posting: false, queued: true };
    const removed = vi.fn(),
      notify = vi.fn();
    vi.mocked(api).mockResolvedValueOnce(page(["A"], "idle"));
    render(
      <QueuePanel
        session={{ ...session, queued: ["A"] }}
        draftKey="fifo"
        canEdit
        pending={[a]}
        optimistic={[a]}
        onQueueRemoved={removed}
        onNotify={notify}
      />
    );
    expect(texts()).toEqual(["A", "A"]);
    click(within(1, "[data-queue-delete]"));
    await advance();
    expect({ dropped: removed.mock.calls, sent: notify.mock.calls[0][0] === t("chat-queuepanel.already_sent") }).toEqual({
      dropped: [],
      sent: false,
    });
  });
  it("a peer projection at 3900ms must not extend withdrawal deadline", async () => {
    vi.mocked(api).mockReturnValueOnce(new Promise(() => {}));
    const { draw, notify } = start("delete", 0, ["A", "B"]);
    await advance(3900);
    draw(["A"]);
    await advance(101);
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });
  it("a working push then stale idle read with write receipt only", async () => {
    let answer!: (v: unknown) => void;
    vi.mocked(api).mockReturnValueOnce(
      new Promise((r) => {
        answer = r;
      })
    );
    const a = { id: "a", raw: "A", posting: false, before: [], acceptedAt: Date.now(), queueing: true, at: Date.now() };
    const { partitionPendingForRender, removeWithdrawnQueuedIds } = await import("./queue-handoff");
    let pending = [a];
    const notify = vi.fn();
    const show = (queued: string[]) =>
      render(
        <QueuePanel
          session={{ ...session, state: "working", queued }}
          pending={pending}
          optimistic={partitionPendingForRender(pending, queued, "working").optimisticQueue}
          canEdit
          draftKey="write"
          onNotify={notify}
          onQueueRemoved={(ids) => {
            pending = removeWithdrawnQueuedIds(pending, ids);
          }}
        />
      );
    show([]);
    click(within(0, "[data-queue-edit]"));
    await advance(1);
    show([]);
    answer(page([], "idle"));
    await advance(10);
    show([]);
    const visible = texts();
    show(["A"]);
    await advance(10);
    expect({
      visible,
      claimed: notify.mock.calls.some(([s]) => s === t("chat-queuepanel.already_sent")),
      projected: texts(),
    }).toEqual({ visible: ["A"], claimed: false, projected: ["A"] });
  });
  it("keeps the row when the second read fails", async () => {
    vi.mocked(api).mockResolvedValueOnce(page([], "idle")).mockRejectedValueOnce(new Error("offline"));
    const { removed, notify, restore } = start("edit");
    await advance();
    expect(removed).not.toHaveBeenCalled();
    expect(restore).not.toHaveBeenCalled();
    expect(notify).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.withdraw_retry"), "error");
  });

  it("a projection after four seconds cannot start a POST", async () => {
    const { partitionPendingForRender, acceptQueuedIds } = await import("./queue-handoff");
    let pending = ["A", "B"].map((raw) => ({
      id: raw,
      raw,
      posting: false,
      before: [],
      queued: true,
      queueing: true,
      at: Date.now(),
    }));
    const notify = vi.fn();
    const show = (queued: string[]) =>
      render(
        <QueuePanel
          session={{ ...session, queued }}
          canEdit
          draftKey="delay"
          pending={pending}
          optimistic={partitionPendingForRender(pending, queued, "working").optimisticQueue}
          onAccepted={(ids) => {
            pending = acceptQueuedIds(pending, ids);
          }}
          onNotify={notify}
        />
      );
    vi.mocked(api)
      .mockReturnValueOnce(new Promise(() => {}))
      .mockResolvedValueOnce({ queue: ["A", "B"] });
    show([]);
    click(within(0, "[data-queue-delete]"));
    await advance(3900);
    show(["A"]);
    await advance(1100);
    show(["A", "B"]);
    await advance(1);
    expect({ posts: calls().slice(1), tone: notify.mock.calls[0]?.[1] }).toEqual({ posts: [], tone: "error" });
  });
  it("excludes a write-only receipt from the idle queue strip", async () => {
    const { partitionPendingForRender } = await import("./queue-handoff");
    const a = { id: "a", raw: "A", posting: false, acceptedAt: Date.now(), at: Date.now(), queueing: true };
    expect(partitionPendingForRender([a], [], "idle").optimisticQueue).toEqual([]);
    expect(partitionPendingForRender([a], [], "working").optimisticQueue).toEqual([a]);
  });
});
