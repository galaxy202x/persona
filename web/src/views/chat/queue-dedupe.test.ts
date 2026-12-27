import { describe, expect, it } from "vitest";
import { segments, type ChatLine, type UserMessage } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { echoedMessageIds, messagesInQueue, queuedRowMatchesMessage, sameWords } from "./queue-dedupe";

const msg = (text: string, extra: Partial<UserMessage> = {}): UserMessage => ({
  id: `u-${text}`,
  text,
  images: [],
  queued: true,
  contexts: [],
  ...extra,
});

describe("sameWords prefix rule", () => {
  it("requires exact equality without a truncation marker", () => {
    expect(sameWords("帮我看看这个日志有没有报错", "帮我看看这个日志有没有报错，有的话修掉")).toBe(false);
  });

  it("accepts exact equality", () => {
    expect(sameWords("插话：结束时回复 done2", "插话：结束时回复 done2")).toBe(true);
  });

  it("accepts a prefix when the transcript side carries the hub cut note", () => {
    const long = "x".repeat(200);
    const clipped = `${long.slice(0, 120)}\n…（已截断，共 200 字节）`;
    expect(sameWords(clipped, long)).toBe(true);
  });

  it("accepts a prefix when the queue preview ends in an ellipsis", () => {
    const long = "y".repeat(200);
    const preview = `${long.slice(0, 120)}…`;
    expect(sameWords(preview, long)).toBe(true);
  });

  it("does not accept a short prefix below the minimum length even with an ellipsis", () => {
    expect(sameWords("好的…", "好的，继续")).toBe(false);
  });

  it("does not treat a normal sentence ending with … as a preview unless it is a prefix", () => {
    expect(sameWords("这是一个正常的句子结尾带省略号……", "这是另一条完全不同的内容")).toBe(false);
  });

  it("rejects a plain prefix when only the longer side is clipped", () => {
    expect(sameWords("abcdefgh", "abcdefgh more…")).toBe(false);
  });
});

describe("queuedRowMatchesMessage", () => {
  it("checks photo counts and available paths even for image-only sends", () => {
    const raw = "请看图片\n<attached_images>\n/a.png\n</attached_images>";
    expect(queuedRowMatchesMessage(raw, msg("请看图片", { photos: ["/a.png"] }))).toBe(true);
    expect(queuedRowMatchesMessage(raw, msg("请看图片", { photos: ["/b.png"] }))).toBe(false);
    expect(queuedRowMatchesMessage(raw, msg("请看图片"))).toBe(false);
    expect(queuedRowMatchesMessage(raw, msg("请看图片", { images: [{ id: "img", seq: 1, role: "user", kind: "image" }] }))).toBe(true);
  });

  it("compares file kind and path along with text", () => {
    const input = msg("Review", { files: [{ kind: "file", path: "/a.pdf", name: "a.pdf" }] });
    expect(queuedRowMatchesMessage('Review <persona-file kind="file" path="/a.pdf"/>', input)).toBe(true);
    expect(queuedRowMatchesMessage('Review <persona-file kind="file" path="/b.pdf"/>', input)).toBe(false);
    expect(queuedRowMatchesMessage("Review", input)).toBe(false);
  });

  const quote = (title: string, body: string) => `<persona-context kind="quote" title="${title}" url="">\n${body}\n</persona-context>`;
  // The bubble the transcript makes of the same wire text.
  const echo = (raw: string) => segments([{ id: "u", seq: 1, role: "user", kind: "text", text: raw, queued: true }])[0].user!;

  it("matches a context-only send whose words are the stand-in", () => {
    const raw = `${quote("Notes", "First passage")}\n\nSee the context above.`;
    expect(queuedRowMatchesMessage(raw, echo(raw))).toBe(true);
    expect(queuedRowMatchesMessage(`${quote("Notes", "Second passage")}\n\nSee the context above.`, echo(raw))).toBe(false);
  });

  it("matches a file-only send whose words are the stand-in", () => {
    const raw = 'See the context above. <persona-file kind="file" path="/a.pdf"/>';
    expect(queuedRowMatchesMessage(raw, echo(raw))).toBe(true);
  });

  it("tells equal words with different contexts apart", () => {
    const raw = `${quote("Notes", "First passage")}\n\nExplain this`;
    expect(queuedRowMatchesMessage(raw, echo(raw))).toBe(true);
    expect(queuedRowMatchesMessage(`${quote("Notes", "Second passage")}\n\nExplain this`, echo(raw))).toBe(false);
    expect(queuedRowMatchesMessage(`${quote("Other", "First passage")}\n\nExplain this`, echo(raw))).toBe(false);
    expect(queuedRowMatchesMessage("Explain this", echo(raw))).toBe(false);
  });

  it("matches a context the hub cut and ignores the one naming the message's source", () => {
    const raw = `${quote("Notes", "x".repeat(200))}\n\nExplain this`;
    const cut = `${quote("Notes", `${"x".repeat(80)}\n…（已截断，共 200 字节）`)}\n\nExplain this`;
    expect(queuedRowMatchesMessage(raw, echo(cut))).toBe(true);
    const source = '<persona-context kind="message-source" title="" url="">\nx\n</persona-context>';
    expect(queuedRowMatchesMessage(`${source}\n${raw}`, msg("Explain this", { contexts: echo(raw).contexts }))).toBe(true);
  });
});

describe("messagesInQueue", () => {
  const line = (id: string, text: string, seg: object = {}, live = false) =>
    ({ kind: "segment", id, live, seg: { id, user: msg(text, { id }), steps: [], turnWaiting: true, ...seg } }) as unknown as ChatLine;
  const two = [line("a", "Same"), line("b", "Same", { turnWaiting: undefined }, true)];

  it("gives k matching rows to the newest k waiting messages", () => {
    expect(messagesInQueue([], two)).toEqual([]);
    expect(messagesInQueue(["Same"], two)).toEqual(["b"]);
    expect(messagesInQueue(["Same", "Same"], two)).toEqual(["b", "a"]);
    expect(messagesInQueue(["Same", "Other"], [...two, line("c", "Third")])).toEqual(["b"]);
  });

  it("skips messages that no longer wait", () => {
    expect(messagesInQueue(["Same"], [two[0], line("b", "Same", { steps: [{}] }), line("c", "Same", { turnWaiting: undefined })])).toEqual(["a"]);
  });
});

describe("echoedMessageIds", () => {
  const userItem = (id: string, seq: number, client_msg_id?: string, extra: Partial<Item> = {}): Item => ({
    id, seq, role: "user", kind: "text", text: "hello", client_msg_id, ...extra,
  });

  it("collects every id kept in a merged record's rawInput, not only the segment id", () => {
    // One transcript record can combine several independently queued sends (turns.replayed-input.test.ts): the
    // segment keeps only the first id on user.client_msg_id and the rest live in rawInput.
    const items = [userItem("mixed#0", 1, "one-send"), userItem("mixed#1", 1, "other-send")];
    expect([...echoedMessageIds(segments(items))].sort()).toEqual(["one-send", "other-send"]);
  });

  it("skips injected records and messages without an id", () => {
    const items: Item[] = [
      userItem("sys#0", 1, "injected-id", { injected: { kind: "system", state: "supervise", line: "Review" } }),
      userItem("plain#0", 2),
    ];
    expect(echoedMessageIds(segments(items)).size).toBe(0);
  });
});
