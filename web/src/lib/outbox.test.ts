import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const storeEvents = vi.hoisted(() => ({
  changes: new Set<() => void>(),
  hub: new Map<string, Set<() => void>>(),
}));

vi.mock("./store", () => {
  const state = {
    outbox: {} as Record<string, import("./outbox").OutboxEntry[]>,
    sessions: {} as Record<string, import("./types").Session[]>,
    assistant: null as null | { machine_id: string; main?: string; conversations: unknown[] },
    features: [] as string[], // a hub without start receipts: the start goes as it always did (lib/assistant-start.ts)
  };
  return {
    getState: () => state,
    setOutbox: (key: string, list: import("./outbox").OutboxEntry[]) => {
      const outbox = { ...state.outbox };
      if (list.length) outbox[key] = list;
      else delete outbox[key];
      state.outbox = outbox;
      storeEvents.changes.forEach((listener) => listener());
    },
    subscribe: (listener: () => void) => {
      storeEvents.changes.add(listener);
      return () => storeEvents.changes.delete(listener);
    },
    onHubEvent: (event: string, listener: () => void) => {
      const listeners = storeEvents.hub.get(event) ?? new Set();
      listeners.add(listener);
      storeEvents.hub.set(event, listeners);
      return () => listeners.delete(listener);
    },
    refreshAssistant: vi.fn(async () => {}),
  };
});
vi.mock("./router", () => ({ navigate: vi.fn() }));
vi.mock("./edge-auth", async (actual) => ({ ...(await actual<typeof import("./edge-auth")>()), reloadForSignIn: vi.fn(() => true) }));
vi.mock("../ui/atoms", async (actual) => ({ ...(await actual<typeof import("../ui/atoms")>()), toast: vi.fn() }));

import { acceptOutgoing, arrived, canRecoverEdgeAuthToDraft, checkOutbox, conversationSwitching, degradePendingToUnconfirmed, entryReason, FAILED_RETENTION_MS, failureText, forgetOutgoing, discardOutbox, inSendOrder, isFastSettleCommand, keepFailed, keepOutgoing, noteWritten, outboxMessage, outboxWhileLoading, placeFailed, pruneOutboxBefore, registerOutboxRecheck, resetOutboxClaimsForTests, resetRestoredForTests, restoreOutbox, retryCompactionWaiters, retryOutbox, retryOutboxEntry, waitsForCompaction, settle, settleOutbox, SENT_GRACE_MS, startOutboxRechecks, type OutboxEntry } from "./outbox";
import { askPersona, notePendingHandoff, noteSent, queueToSession, sendToSession } from "./outbox-ask";
import { normalizeWords } from "./echo";
import {
  IN_DOUBT_AUTO_CHECK_MAX_AGE_MS,
  IN_DOUBT_BACKOFF_BASE_MS,
  IN_DOUBT_MAX_AUTO_CHECKS,
  inDoubtBackoffMs,
  resendOutbox,
} from "./outbox-receipts";
import { askPersona as askPersonaLoaded, askPersonaOfWithContext } from "./ask-persona";
import { beginMessageSend, messageFeedback, resetMessageFeedback } from "./message-send";
import type { ChatLine } from "./turns";
import { ApiError, credentialOwner, setPairedToken, setToken } from "./api";
import { reloadForSignIn } from "./edge-auth";
import { pickedLauncher, pickedModel, pickLauncher, pickModel } from "./assistant-chat";
import { chooseManager, resetManagerChoice } from "./manager-choice";
import { navigate } from "./router";
import { getState } from "./store";
import { toast } from "../ui/atoms";
import { t } from "../i18n";
import { skillContext, skillDraft, splitSkillDraft } from "./skill-mentions";
import { dismissSignInRequired, preserveForSignInReload } from "./sign-in-preservation";

function response(body: unknown, status = 200) {
  return { ok: status < 400, status, text: async () => JSON.stringify(body) };
}
function interruptedResponse(status: number) {
  return new Response(new ReadableStream<Uint8Array>({
    start(controller) { controller.enqueue(new TextEncoder().encode('{"code":')); },
    pull(controller) { controller.error(new TypeError("connection lost")); },
  }), { status });
}
const outbox = () => getState().outbox as Record<string, OutboxEntry[]>;
const entry = (patch: Partial<OutboxEntry> = {}): OutboxEntry => ({ id: "e1", text: "你好", images: [], at: 1000, state: "sent", ...patch });
const recheckRegistrations: (() => void)[] = [];
const mountedRecheck = (mid: string, sid: string, recheck: () => void) => {
  const cleanup = registerOutboxRecheck(mid, sid, recheck);
  recheckRegistrations.push(cleanup);
  return cleanup;
};
const retryPrompts = [
  { kind: "plain text", text: "Please check this." },
  { kind: "selected skill", text: skillDraft([skillContext({ id: "scoped-reference", name: "review", source: "Project" })], "Please check this.") },
];

beforeEach(() => {
  vi.stubGlobal("localStorage", { getItem: () => "test" });
  credentialOwner();
  for (const k of Object.keys(outbox())) delete outbox()[k];
  (getState() as { assistant: unknown }).assistant = null;
  (getState() as { features: string[] }).features = [];
  vi.clearAllMocks();
});
afterEach(() => {
  for (const cleanup of recheckRegistrations.splice(0)) cleanup();
  resetMessageFeedback();
  resetManagerChoice();
  vi.unstubAllGlobals();
});

describe("which bubbles stay", () => {
  it("goes once the transcript says the same, with as many images", () => {
    expect(arrived(entry(), [{ text: "你好", images: [] }])).toBe(true);
    expect(arrived(entry({ images: [{ mime: "image/png", data: "x" }] }), [{ text: "你好", images: [] }])).toBe(false);
    expect(arrived(entry({ text: '<persona-context kind="context" title="t" url="">x</persona-context>\n\n说说' }), [{ text: "说说", images: [] }])).toBe(true);
  });

  it("degrades un-echoed sent user messages past SENT_GRACE_MS into unconfirmed entries while fast-settling slash commands", () => {
    const users = [{ text: "other", images: [] }];
    const list = [
      entry({ id: "a" }),
      entry({ id: "b", state: "failed" }),
      entry({ id: "c", state: "sending" }),
      entry({ id: "d", text: "ordinary message", at: 1000 - SENT_GRACE_MS }),
      entry({ id: "cmd", text: "/compact", at: 1000 - SENT_GRACE_MS }),
      entry({ id: "old", text: "past retention", at: 1000 - FAILED_RETENTION_MS }),
    ];
    const kept = settle(list, users, 1000);
    expect(kept.map((e) => e.id)).toEqual(["a", "b", "c", "d"]);
    expect(kept.find((e) => e.id === "d")).toMatchObject({
      state: "failed",
      inDoubt: true,
      checkFailed: true,
      unconfirmedEcho: true,
      newId: false,
    });
    const copies = ["u1", "u2", "u3"].map((id) => ({ id, text: "你好", images: [] }));
    const left = settle(list, copies, 1000);
    expect(left.map((e) => e.id)).toEqual(["b", "c", "d"]);
    expect(left.map((e) => e.inChat)).toEqual([undefined, "u2", undefined]); // still on its way: its words stand in for it
    // Once the transcript finally echoes the degraded message, it settles cleanly.
    expect(settle(kept, [{ id: "u4", text: "ordinary message", images: [] }], 1000).map((e) => e.id)).toEqual(["a", "b", "c"]);
  });

  it("gives a line back to the message the hub ties it to, and the one that stood behind it waits for its own (#41269)", () => {
    const claimed = new Set<string>();
    const [a, b] = ["a", "b"].map((id, i) => entry({ id, text: "Continue", state: "sending", at: 1000 + i }));
    const line = { id: "u1", text: "Continue", images: [], ts: "" };
    const stood = settle([a, b], [line], 2000, claimed);
    expect(stood.map((e) => [e.id, e.inChat])).toEqual([["a", "u1"], ["b", undefined]]);
    const freed = settle(stood, [{ ...line, client_msg_id: "b" }], 2000, claimed);
    expect(freed.map((e) => [e.id, e.inChat])).toEqual([["a", undefined]]);
    // the hub took it: it stays until its own line, and another one with the words can be that
    const taken = freed.map((e) => ({ ...e, state: "sent" as const, acceptedAt: 2000 }));
    expect(settle(taken, [{ ...line, client_msg_id: "b" }], 3000, claimed).map((e) => e.id)).toEqual(["a"]);
    expect(settle(taken, [{ ...line, client_msg_id: "b" }, { ...line, id: "u2" }], 3000, claimed)).toEqual([]);
  });

  it("does not fast-settle a lost-image command before image hydration can finish", () => {
    const at = 1000 - SENT_GRACE_MS;
    const lost = entry({ id: "lost-command", text: "/compact", at, acceptedAt: at, lostImages: true });
    const kept = settle([lost], [], 1000);
    expect(kept).toHaveLength(1);
    expect(kept[0]).toMatchObject({ id: "lost-command", state: "failed", lostImages: true, unconfirmedEcho: true });
  });

  it("drops a failed one the hub tied a copy to (it went in after all), and only that one", () => {
    const list = [entry({ id: "a", state: "failed" }), entry({ id: "b", state: "failed" }), entry({ id: "w", state: "failed", wordsOnly: true })];
    expect(settle(list, [{ id: "u1", client_msg_id: "a", text: "改过的字", images: [] }], 1000).map((e) => e.id)).toEqual(["b", "w"]);
    expect(settle(list, [{ id: "u1", text: "你好", images: [] }], 1000).map((e) => e.id)).toEqual(["a", "b", "w"]); // words alone: not it
  });

  it("one the hub took goes once its words reach the transcript; one in doubt, or refused, does not", () => {
    const doubt = entry({ id: "d", state: "failed", inDoubt: true, delivered: true, at: 1_000_000 });
    const unsure = entry({ id: "n", state: "failed", inDoubt: true, at: 1_000_000 });
    const refused = entry({ id: "r", state: "failed", at: 1_000_000 });
    const copy = { id: "u1", text: "你好", images: [], ts: new Date(1_030_000).toISOString() };
    expect(settle([doubt], [copy], 1_040_000).map((e) => e.id)).toEqual([]);
    expect(settle([unsure], [copy], 1_040_000).map((e) => e.id)).toEqual(["n"]); // the same words can be another message's
    expect(settle([unsure], [{ ...copy, client_msg_id: "n" }], 1_040_000).map((e) => e.id)).toEqual([]);
    expect(settle([refused], [copy], 1_040_000).map((e) => e.id)).toEqual(["r"]);
    // an older message with the same words is not its copy, also within the clocks' usual slack
    const older = { id: "u0", text: "你好", images: [], ts: new Date(1_000_000 - 600_000).toISOString() };
    expect(settle([doubt], [older], 1_040_000).map((e) => e.id)).toEqual(["d"]);
    const justBefore = { id: "u2", text: "你好", images: [], ts: new Date(1_000_000 - 60_000).toISOString() };
    expect(settle([doubt], [justBefore], 1_040_000).map((e) => e.id)).toEqual(["d"]);
  });

  it("takes one bubble per copy, never an older message's copy, and a copy only once", () => {
    const list = [entry({ id: "a", at: 1_000_000 }), entry({ id: "b", at: 1_001_000 })];
    const older = { id: "u0", text: "你好", images: [], ts: new Date(1_000_000 - 600_000).toISOString() };
    const copy = { id: "u1", text: "你好", images: [], ts: new Date(1_000_500).toISOString() };
    expect(settle(list, [older], 1_002_000).map((e) => e.id)).toEqual(["a", "b"]);
    const claimed = new Set<string>();
    expect(settle(list, [older, copy], 1_002_000, claimed).map((e) => e.id)).toEqual(["b"]);
    expect(settle(list.slice(1), [older, copy], 1_003_000, claimed).map((e) => e.id)).toEqual(["b"]);
  });

  it("goes when the hub ties an item to its id, whatever the item says; a tie to another bubble leaves it", () => {
    expect(arrived(entry({ id: "a", text: "/compact" }), [{ id: "n1", client_msg_id: "a", text: "压缩上下文", images: [] }])).toBe(true);
    expect(arrived(entry({ id: "a" }), [{ id: "u1", client_msg_id: "b", text: "你好", images: [] }])).toBe(false);
    const list = [entry({ id: "a", text: "继续" }), entry({ id: "b", text: "继续", at: 2000 })];
    const claimed = new Set<string>();
    expect(settle(list, [{ id: "u2", client_msg_id: "b", text: "继续", images: [] }], 3000, claimed).map((e) => e.id)).toEqual(["a"]);
    expect(settle(list, [{ id: "u1", text: "继续", images: [] }], 3000, claimed).map((e) => e.id)).toEqual(["b"]);
  });

  it("finds the prompt that started a conversation by its words (it went in without the bubble's id)", () => {
    noteSent("m", "s", { text: "帮我看看" });
    settleOutbox("m", "s", [{ id: "u1", client_msg_id: "hub-made", text: "帮我看看", images: [] }]);
    expect(outbox()["m/s"]).toBeUndefined();
  });

  it("expires abandoned failed entries after the bounded retention while keeping fresh refusals", () => {
    const now = 10_000_000_000;
    const stale = entry({ id: "stale", state: "failed", newId: true, at: now - FAILED_RETENTION_MS });
    const staleDoubt = entry({ id: "stale-doubt", state: "failed", inDoubt: true, at: now - FAILED_RETENTION_MS - 1 });
    const freshRefusal = entry({ id: "fresh-refusal", state: "failed", newId: true, at: now - FAILED_RETENTION_MS + 1 });
    const freshDoubt = entry({ id: "fresh-doubt", state: "failed", inDoubt: true, at: now - 60_000 });
    expect(settle([stale, staleDoubt, freshRefusal, freshDoubt], [], now).map((e) => e.id)).toEqual(["fresh-refusal", "fresh-doubt"]);
    // A fresh definite refusal is never settled by words alone, so its Retry stays available.
    const copy = { id: "u1", text: "你好", images: [] };
    expect(settle([freshRefusal], [copy], now).map((e) => e.id)).toEqual(["fresh-refusal"]);
  });

  it("shows contexts as cards and images as images", () => {
    const m = outboxMessage(entry({ text: '<persona-context kind="context" title="项目" url="">档案</persona-context>\n\n问题', images: [{ mime: "image/png", data: "AQID" }] }));
    expect(m.text).toBe("问题");
    expect(m.contexts).toEqual([{ kind: "context", title: "项目", url: "", text: "档案" }]);
    expect(m.images[0]).toMatchObject({ kind: "image", role: "user", image: { mime: "image/png", data: "AQID" } });
  });
});

describe("sending from another page", () => {
  it.each([{ status: 200, state: "sent", sent: true }, { status: 409, state: "failed", sent: false }])("dispatches all 257 queued sends and retains the evicted first HTTP outcome ($state)", async ({ status, state, sent }) => {
    vi.useFakeTimers();
    try {
      let release!: () => void;
      const gate = inSendOrder("m/s", () => new Promise<void>(resolve => { release = resolve; }));
      const fetcher = vi.fn().mockResolvedValue(response({})).mockResolvedValueOnce(response(status === 200 ? {} : { error: "Synthetic send refusal", delivered: "none" }, status));
      vi.stubGlobal("fetch", fetcher);
      const jobs = Array.from({ length: 257 }, (_, i) => queueToSession("m", "s", { text: `Synthetic queued input ${i}` }));
      expect(fetcher).not.toHaveBeenCalled();
      expect(messageFeedback("m", "s", jobs[0].id)).toBeUndefined(); // the UI cache still has its original 256-entry limit
      release(); await gate;
      const results = await Promise.all(jobs.map(job => job.sent));
      expect(fetcher).toHaveBeenCalledTimes(257);
      expect(JSON.parse(fetcher.mock.calls[0][1].body).client_msg_id).toBe(jobs[0].id);
      expect(results[0]).toBe(sent); expect(results.slice(1).every(Boolean)).toBe(true);
      expect(outbox()["m/s"][0]).toMatchObject({ id: jobs[0].id, state });
      expect(messageFeedback("m", "s", jobs[0].id)).toBeUndefined();
    } finally { vi.useRealTimers(); }
  });
  it("shows the message at once and marks it sent", async () => {
    let resolve!: (v: unknown) => void;
    const fetcher = vi.fn().mockReturnValueOnce(new Promise((r) => (resolve = r)));
    vi.stubGlobal("fetch", fetcher);
    const job = sendToSession("m", "s", { text: "看一下" }, { launcher: "codex" });
    expect(outbox()["m/s"]).toHaveLength(1);
    expect(outbox()["m/s"][0].state).toBe("sending");
    const body = JSON.parse(fetcher.mock.calls[0][1].body);
    expect(fetcher.mock.calls[0][0]).toBe("/api/v1/sessions/m/s/messages");
    expect(body).toMatchObject({ text: "看一下", launcher: "codex", client_msg_id: outbox()["m/s"][0].id });
    resolve(response({ ok: true }));
    expect(await job).toBe(true);
    expect(outbox()["m/s"][0].state).toBe("sent");
    settleOutbox("m", "s", [{ text: "看一下", images: [] }]);
    expect(outbox()["m/s"]).toBeUndefined();
  });

  it("settles a retired send as checkable instead of leaving it Sending after a manager switch", async () => {
    let resolve!: (v: unknown) => void;
    vi.stubGlobal("fetch", vi.fn().mockReturnValueOnce(new Promise((r) => { resolve = r; })));
    const sent = sendToSession("m", "s", { text: "keep the original operation" });
    const id = outbox()["m/s"][0].id;
    chooseManager("mgr-b");
    resolve(interruptedResponse(409));
    expect(await sent).toBe(false);
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: true, newId: false });
  });

  it("does not let an old completion overwrite a same-id replacement attempt", async () => {
    const releases: ((v: unknown) => void)[] = [];
    vi.stubGlobal("fetch", vi.fn(() => new Promise((resolve) => releases.push(resolve))));
    const first = sendToSession("m", "s", { text: "same operation" });
    const original = outbox()["m/s"][0];
    chooseManager("mgr-b");
    keepFailed("m", "s", original, new TypeError("Failed to fetch"));
    const retry = retryOutbox("m", "s", original.id);
    expect(outbox()["m/s"][0]).toMatchObject({ id: original.id, state: "sending" });

    releases[0](response({ ok: true }));
    expect(await first).toBe(true);
    expect(outbox()["m/s"][0]).toMatchObject({ id: original.id, state: "sending" });
    await vi.waitFor(() => { expect(releases).toHaveLength(2); });
    releases[1](response({ ok: true }));
    expect(await retry).toBe(true);
    expect(outbox()["m/s"][0]).toMatchObject({ id: original.id, state: "sent" });
  });

  it("says when the Agent reads it only after the question on the computer is answered (#5890)", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(response({ ok: true, waits_on_computer: true })).mockResolvedValueOnce(response({ ok: true })));
    expect(await sendToSession("m", "s", { text: "为什么没得点" })).toBe(true);
    expect(outbox()["m/s"][0].state).toBe("sent");
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("电脑上的问题回复后"), "info");
    vi.mocked(toast).mockClear();
    expect(await sendToSession("m", "s", { text: "还有一条" })).toBe(true);
    expect(toast).not.toHaveBeenCalled();
  });

  it("says when your own message went through a Claude's inbox although Persona's plugin is there", async () => {
    vi.stubGlobal("fetch", vi.fn()
      .mockResolvedValueOnce(response({ ok: true, delivered_as: "relayed", relay_reason: "busy" }))
      .mockResolvedValueOnce(response({ ok: true, delivered_as: "relayed", relay_reason: "plugin_unconfirmed" }))
      .mockResolvedValueOnce(response({ ok: true, delivered_as: "user_input" }))
      .mockResolvedValueOnce(response({ ok: true, delivered_as: "relayed", relay_reason: "no_plugin" }))
      .mockResolvedValueOnce(response({ ok: true, delivered_as: "relayed", relay_reason: "plugin_outdated" })));
    expect(await sendToSession("m", "s", { text: "可以合并" })).toBe(true);
    expect(toast).toHaveBeenLastCalledWith(t("lib-outbox.relayed_busy"), "info");
    expect(await sendToSession("m", "s", { text: "合并吧" })).toBe(true);
    expect(toast).toHaveBeenLastCalledWith(t("lib-outbox.relayed_plugin"), "info");
    vi.mocked(toast).mockClear();
    expect(await sendToSession("m", "s", { text: "合并" })).toBe(true); // in as your input: nothing to say
    expect(await sendToSession("m", "s", { text: "好" })).toBe(true); // no plugin there: it always used the inbox
    expect(toast).not.toHaveBeenCalled();
    // busy, and the session's plugin is from before busy delivery: reopening the session fixes it
    expect(await sendToSession("m", "s", { text: "继续" })).toBe(true);
    expect(toast).toHaveBeenLastCalledWith(t("lib-outbox.relayed_old_plugin"), "info");
  });

  it.each(retryPrompts)("keeps $kind after a refusal and retries as another operation without changing its intent", async ({ text }) => {
    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ code: "input_draft", error: "draft", clearable: "old" }, 409))
      .mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    expect(await sendToSession("m", "s", { text }, { launcher: "claude" })).toBe(false);
    const failed = outbox()["m/s"][0];
    expect(failed).toMatchObject({ state: "failed", error: "电脑上的输入框中还有未发送的内容", clearable: "old" });
    expect(await retryOutbox("m", "s", failed.id, failed.clearable)).toBe(true);
    const again = JSON.parse(fetcher.mock.calls[1][1].body);
    expect(again.launcher).toBe("claude");
    expect(splitSkillDraft(again.text)).toEqual(splitSkillDraft(text));
    expect(again.client_msg_id).not.toBe(failed.id);
    expect(fetcher.mock.calls[1][1].headers.get("X-Persona-Op-Id")).toBe(again.client_msg_id);
    expect(again.clear_draft).toBe("old");
    discardOutbox("m", "s", again.client_msg_id);
    expect(outbox()["m/s"]).toBeUndefined();
  });

  it.each(["done", "missing"] as const)("checks an interrupted 409 against the original receipt and chat draft (%s)", async (receipt) => {
    const fetcher = vi.fn<typeof fetch>().mockResolvedValueOnce(interruptedResponse(409));
    vi.stubGlobal("fetch", fetcher);
    const path = "/api/v1/sessions/m/s/messages";
    const draft = { text: "Check this attachment.", images: [{ mime: "image/png", data: "AQ==" }] };
    const picks = { launcher: "codex", model: "sample-model" };
    const { id, sent } = queueToSession("m", "s", draft, picks);
    expect(await sent).toBe(false);
    const failed = outbox()["m/s"][0];
    fetcher.mockResolvedValueOnce(receipt === "done"
      ? Response.json({ id, kind: "message", target: { path }, state: "done" })
      : Response.json({ code: "not_found", error: "no such operation" }, { status: 404 }));

    expect(await retryOutbox("m", "s", id)).toBe(receipt === "done"); // Check, never an immediate second POST.
    expect(fetcher.mock.calls.map(([url, init]) => [init?.method ?? "GET", url, new Headers(init?.headers).get("X-Persona-Op-Id")])).toEqual([
      ["POST", path, id], ["GET", `/api/v1/ops/${id}`, null],
    ]);
    expect(failed).toMatchObject({ id, ...draft, ...picks, state: "failed", inDoubt: true, newId: false, error: t("lib-outbox.delivery_unknown") });

    if (receipt === "missing") {
      // A missing recent receipt permits an explicit resend, with the original operation ID and payload.
      fetcher.mockResolvedValueOnce(Response.json({ delivered: "yes" }));
      expect(await retryOutbox("m", "s", id)).toBe(true);
    }
    const attempts = fetcher.mock.calls.filter(([, init]) => init?.method === "POST").map(([url, init]) =>
      [url, new Headers(init?.headers).get("X-Persona-Op-Id"), JSON.parse(String(init?.body))]);
    const expected = [path, id, { ...draft, ...picks, client_msg_id: id }];
    expect(attempts).toEqual(receipt === "done" ? [expected] : [expected, expected]);
    expect(outbox()["m/s"]).toMatchObject([{ id, ...draft, ...picks, ...(receipt === "done" ? { state: "failed", inDoubt: true, delivered: true } : { state: "sent" }) }]);
  });

  it.each([
    ["complete empty 409", () => new Response(null, { status: 409 })],
    ["interrupted 403", () => interruptedResponse(403)],
  ] as const)("keeps a %s as a definite refusal", async (_name, refusal) => {
    const fetcher = vi.fn<typeof fetch>().mockResolvedValueOnce(refusal()).mockResolvedValueOnce(Response.json({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    const { id, sent } = queueToSession("m", "s", { text: "Try again" });
    expect(await sent).toBe(false);
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", newId: true, inDoubt: false });
    expect(await retryOutbox("m", "s", id)).toBe(true);
    const [retried] = outbox()["m/s"];
    expect(retried.id).not.toBe(id);
    expect(fetcher.mock.calls.map(([, init]) => new Headers(init?.headers).get("X-Persona-Op-Id"))).toEqual([id, retried.id]);
  });

  it("waits a send refused while compacting and sends it again by itself (#25317)", async () => {
    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ code: "compacting", error: "对话仍在压缩中。", delivered: "none" }, 409))
      .mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    expect(await sendToSession("m", "s", { text: "压缩时发的" })).toBe(false);
    const waiting = outbox()["m/s"][0];
    expect(waiting).toMatchObject({ state: "failed", code: "compacting" });
    expect(waitsForCompaction(waiting)).toBe(true);
    expect(waitsForCompaction({ ...waiting, code: "input_draft" })).toBe(false);
    expect(waitsForCompaction({ ...waiting, inDoubt: true })).toBe(false);
    retryCompactionWaiters("m", "s");
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    expect(JSON.parse(fetcher.mock.calls[1][1].body).text).toBe("压缩时发的");
    await vi.waitFor(() => expect(outbox()["m/s"]?.[0]?.state).toBe("sent"));
  });

  it("keeps an existing conversation's launcher and model on sends and Retry, and drops both on Default", async () => {
    const key = "m/s";
    const saved = { machine_id: "m", main: "s", launcher: "saved-launcher", model: "saved-model", conversations: [] };
    const originalConfig = structuredClone(saved);
    (getState() as { assistant: unknown }).assistant = saved;
    pickLauncher(key, undefined);
    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ ok: true }))
      .mockResolvedValueOnce(response({ code: "input_draft", error: "draft", delivered: "none" }, 409))
      .mockResolvedValue(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    const send = (text: string) => sendToSession("m", "s", { text }, { launcher: pickedLauncher(key), model: pickedModel(key) });
    try {
      pickLauncher(key, "team-api");
      pickModel(key, "claude-sonnet-5-5");
      expect(await send("first")).toBe(true);
      expect(await send("second")).toBe(false);
      const failed = outbox()[key].find((e) => e.text === "second")!;
      expect(failed).toMatchObject({ state: "failed", launcher: "team-api", model: "claude-sonnet-5-5" });
      expect(await retryOutbox("m", "s", failed.id)).toBe(true);

      pickLauncher(key, undefined); // AssistantModelPanel.back: Default clears its model with the launcher.
      expect(pickedModel(key)).toBeUndefined();
      expect(await send("default")).toBe(true);

      const bodies = fetcher.mock.calls.map((call) => JSON.parse(call[1].body));
      expect(fetcher.mock.calls.map((call) => call[0])).toEqual(Array(4).fill("/api/v1/sessions/m/s/messages"));
      for (const [i, text] of ["first", "second", "second"].entries()) {
        expect(bodies[i]).toMatchObject({ text, launcher: "team-api", model: "claude-sonnet-5-5" });
      }
      expect(bodies[2].client_msg_id).not.toBe(bodies[1].client_msg_id);
      expect(bodies[3]).toMatchObject({ text: "default" });
      expect(bodies[3]).not.toHaveProperty("launcher");
      expect(bodies[3]).not.toHaveProperty("model");
      expect((getState() as { assistant: unknown }).assistant).toEqual(originalConfig);
    } finally {
      pickLauncher(key, undefined);
    }
  });

  it("drops stale launcher/model on Retry once the user switches models on a hub with assistant_model_pick", async () => {
    const st = getState() as unknown as { features: string[]; sessions: Record<string, Array<Record<string, unknown>>> };
    const prevFeatures = st.features;
    const prevSessions = st.sessions;
    st.features = ["assistant_model_pick"];
    st.sessions = { m: [{ session_id: "s", machine_id: "m", assistant: true, launcher: "removed-gw", model_pick: { launcher: "new-gw", model: "model-b" } }] };
    const fetcher = vi.fn().mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    try {
      keepFailed("m", "s", { id: "stale-1", text: "still need migration?", images: [], at: Date.now(), launcher: "removed-gw", model: "old-model" },
        new ApiError(409, "launcher missing", { code: "launcher_missing", delivered: "none", launcher: "removed-gw" }));
      expect(await retryOutbox("m", "s", "stale-1")).toBe(true);
      const body = JSON.parse(fetcher.mock.calls[0][1].body);
      expect(body.text).toBe("still need migration?");
      expect(body).not.toHaveProperty("launcher");
      expect(body).not.toHaveProperty("model");
      expect(body.client_msg_id).not.toBe("stale-1");
    } finally {
      st.features = prevFeatures;
      st.sessions = prevSessions;
    }
  });

  it("uses the updated page-local pick (or drops stale launcher_missing) on Retry on legacy hubs", async () => {
    const key = "m/s";
    const st = getState() as { features: string[] };
    const prevFeatures = st.features;
    st.features = [];
    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ code: "launcher_missing", error: "missing", delivered: "none" }, 409))
      .mockResolvedValueOnce(response({ ok: true }))
      .mockResolvedValueOnce(response({ code: "launcher_missing", error: "missing", delivered: "none" }, 409))
      .mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    try {
      pickLauncher(key, "removed-gw");
      pickModel(key, "old-model");
      expect(await sendToSession("m", "s", { text: "first try" }, { launcher: pickedLauncher(key), model: pickedModel(key) })).toBe(false);
      const failed1 = outbox()[key].find((e) => e.text === "first try")!;

      // User switches to another launcher/model before clicking Retry.
      pickLauncher(key, "active-gw");
      pickModel(key, "new-model");
      expect(await retryOutbox("m", "s", failed1.id)).toBe(true);
      expect(JSON.parse(fetcher.mock.calls[1][1].body)).toMatchObject({ text: "first try", launcher: "active-gw", model: "new-model" });

      // If the user instead returns to Default after launcher_missing, Retry omits the deleted launcher.
      expect(await sendToSession("m", "s", { text: "second try" }, { launcher: "removed-gw", model: "old-model" })).toBe(false);
      const failed2 = outbox()[key].find((e) => e.text === "second try")!;
      pickLauncher(key, undefined);
      expect(await retryOutbox("m", "s", failed2.id)).toBe(true);
      const retried2 = JSON.parse(fetcher.mock.calls[3][1].body);
      expect(retried2).toMatchObject({ text: "second try" });
      expect(retried2).not.toHaveProperty("launcher");
      expect(retried2).not.toHaveProperty("model");
    } finally {
      pickLauncher(key, undefined);
      st.features = prevFeatures;
    }
  });

  it("checks an uncertain send under its original id instead of posting another message", async () => {
    const fetcher = vi.fn().mockResolvedValueOnce(response({ error: "timeout", delivered: "unknown" }, 504));
    vi.stubGlobal("fetch", fetcher);
    await sendToSession("m", "s", { text: "x" });
    const id = outbox()["m/s"][0].id;
    fetcher.mockResolvedValueOnce(response({ id, kind: "message", target: { path: "/api/v1/sessions/m/s/messages" }, state: "pending" }));
    expect(await retryOutbox("m", "s", id)).toBe(false);
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(fetcher.mock.calls[1][0]).toBe(`/api/v1/ops/${id}`);
    expect(fetcher.mock.calls[1][1].method).toBeUndefined(); // GET, never another message POST
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: true, newId: false });
  });

  it("settles an applied check under the original id and keeps ordinary echo reconciliation", async () => {
    const id = "123e4567-e89b-42d3-a456-426614174000";
    keepFailed("m", "s", { id, text: "再发一次", images: [], at: Date.now() - 100_000 }, new ApiError(502, "x", { delivered: "unknown" }));
    const fetcher = vi.fn().mockResolvedValue(response({ id, kind: "message", target: { path: "/api/v1/sessions/m/s/messages" }, state: "done" }));
    vi.stubGlobal("fetch", fetcher);
    const recheck = vi.fn();
    mountedRecheck("m", "s", recheck);
    expect(await checkOutbox("m", "s", id)).toBe("unread");
    expect(recheck).toHaveBeenCalledOnce();
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: true, delivered: true });
    expect(fetcher).toHaveBeenCalledOnce();
    settleOutbox("m", "s", [{ id: "line-1", client_msg_id: id, text: "原消息已到", images: [] }]);
    expect(outbox()["m/s"]).toBeUndefined();
  });

  it("notes a prompt that started a conversation as sent", () => {
    noteSent("m", "new", { text: "开始", images: [{ mime: "image/png", data: "x" }] });
    expect(outbox()["m/new"][0]).toMatchObject({ state: "sent", text: "开始" });
  });
});

describe("checking an uncertain send", () => {
  const id = "123e4567-e89b-42d3-a456-426614174001";
  const failed = () => keepFailed("m", "s", { id, text: "到了吗", images: [], at: 1000 }, new ApiError(502, "x", { delivered: "unknown" }));
  const receipt = (state: string, extra: Record<string, unknown> = {}) => response({ id, kind: "message", target: { path: "/api/v1/sessions/m/s/messages" }, state, ...extra });

  it.each([
    { name: "pending", state: "pending", status: 200 },
    { name: "unknown", state: "unknown", status: 200 },
    { name: "unexpected 404", state: "missing", status: 404, unavailable: true },
    { name: "network failure", state: "network", status: 0, unavailable: true },
    { name: "hub failure", state: "unavailable", status: 503, unavailable: true },
  ])("$name keeps the original id uncertain and performs no write", async ({ state, status, unavailable }) => {
    failed();
    const fetcher = vi.fn();
    if (status === 0) fetcher.mockRejectedValue(new TypeError("offline"));
    else fetcher.mockResolvedValue(status >= 400 ? response({ error: "lookup failed" }, status) : receipt(state));
    vi.stubGlobal("fetch", fetcher);
    const recheck = vi.fn();
    mountedRecheck("m", "s", recheck);
    expect(await checkOutbox("m", "s", id)).toBe(unavailable ? "unavailable" : "unknown");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: true, newId: false });
    expect(recheck).toHaveBeenCalledOnce();
    expect(fetcher).toHaveBeenCalledOnce();
    expect(fetcher.mock.calls[0][1].method).toBeUndefined();
  });

  it("offers retry with the same ID when the hub has no receipt for a recent send", async () => {
    keepFailed("m", "s", { id, text: "a recent send", images: [], at: Date.now() }, new ApiError(502, "x", { delivered: "unknown" }));
    const fetcher = vi.fn().mockResolvedValue(response({ code: "not_found", error: "no such operation" }, 404));
    vi.stubGlobal("fetch", fetcher);
    expect(await checkOutbox("m", "s", id)).toBe("not_applied");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: false, newId: false });
    expect(fetcher).toHaveBeenCalledOnce();
  });

  it("checks the original again if it wins admission before a same-ID retry", async () => {
    keepFailed("m", "s", { id, text: "a send racing reconnect", images: [], at: Date.now() }, new ApiError(502, "x", { delivered: "unknown" }));
    const fetcher = vi.fn().mockResolvedValueOnce(response({ code: "not_found", error: "no such operation" }, 404))
      .mockResolvedValueOnce(response({ code: "op_id_reused" }, 409))
      .mockResolvedValueOnce(receipt("done"));
    vi.stubGlobal("fetch", fetcher);
    expect(await checkOutbox("m", "s", id)).toBe("not_applied");
    expect(await retryOutbox("m", "s", id)).toBe(false);
    expect(outbox()["m/s"][0]).toMatchObject({ id, inDoubt: true, newId: false });
    expect(await retryOutbox("m", "s", id)).toBe(true);
    expect(fetcher.mock.calls.map(([url, init]) => [url, init.method ?? "GET"])).toEqual([
      [`/api/v1/ops/${id}`, "GET"], ["/api/v1/sessions/m/s/messages", "POST"], [`/api/v1/ops/${id}`, "GET"],
    ]);
  });

  it.each([
    { name: "expired", at: () => 1000, code: undefined },
    { name: "held", at: () => Date.now(), code: "peer_held" },
  ])("a missing receipt keeps an $name send uncertain", async ({ at, code }) => {
    keepFailed("m", "s", { id, text: "an earlier send", images: [], at: at() }, new ApiError(502, "x", { delivered: "unknown", code }));
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ code: "not_found", error: "no such operation" }, 404)));
    expect(await checkOutbox("m", "s", id)).toBe("unknown");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: true });
  });

  it.each([
    { delivery: "yes", result: "unread", entryState: "failed" },
    { delivery: "none", result: "not_applied", entryState: "failed" },
    { delivery: "unknown", result: "unknown", entryState: "failed" },
  ])("uses the saved delivery outcome $delivery even on an unknown operation", async ({ delivery, result, entryState }) => {
    failed();
    const body = Buffer.from(JSON.stringify({ delivered: delivery, error: "the node stopped answering" })).toString("base64");
    const fetcher = vi.fn().mockResolvedValue(receipt("unknown", { result: { status: 502, body } }));
    vi.stubGlobal("fetch", fetcher);
    expect(await checkOutbox("m", "s", id)).toBe(result);
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: entryState });
    expect(fetcher).toHaveBeenCalledOnce();
  });

  it("does not accept a receipt for another target", async () => {
    failed();
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(receipt("done", { target: { path: "/api/v1/sessions/m/other/messages" } })));
    expect(await checkOutbox("m", "s", id)).toBe("unknown");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: true });
  });

  it.each([
    { state: "done", wanted: "unread", entry: { state: "failed", inDoubt: true, delivered: true } },
    { state: "failed", wanted: "not_applied", entry: { state: "failed", inDoubt: false, newId: true } },
  ])("accepts the hub's decoded target for an escaped session id: $state", async ({ state, wanted, entry }) => {
    const sid = "row/with/slashes", key = `m/${sid}`;
    keepFailed("m", sid, { id, text: "escaped target", images: [], at: 1000 }, new ApiError(502, "x", { delivered: "unknown" }));
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ id, kind: "message", target: { path: "/api/v1/sessions/m/row/with/slashes/messages" }, state })));
    expect(await checkOutbox("m", sid, id)).toBe(wanted);
    expect(outbox()[key][0]).toMatchObject({ id, ...entry });
  });

  it("rejects another decoded target for an escaped session id", async () => {
    const sid = "row/with/slashes", key = `m/${sid}`;
    keepFailed("m", sid, { id, text: "escaped target", images: [], at: 1000 }, new ApiError(502, "x", { delivered: "unknown" }));
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ id, kind: "message", target: { path: "/api/v1/sessions/m/row/with/other/messages" }, state: "done" })));
    expect(await checkOutbox("m", sid, id)).toBe("unknown");
    expect(outbox()[key][0]).toMatchObject({ id, state: "failed", inDoubt: true, newId: false });
  });

  it("accepts the hub's decoded target when the session id contains a literal percent escape", async () => {
    const sid = "row%2Fwith", key = `m/${sid}`;
    keepFailed("m", sid, { id, text: "literal percent", images: [], at: 1000 }, new ApiError(502, "x", { delivered: "unknown" }));
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({ id, kind: "message", target: { path: "/api/v1/sessions/m/row%2Fwith/messages" }, state: "done" })));
    expect(await checkOutbox("m", sid, id)).toBe("unread");
    expect(outbox()[key][0]).toMatchObject({ id, state: "failed", inDoubt: true, delivered: true });
  });

  it("keeps literal percent escapes intact and still accepts the encoded compatibility target", async () => {
    const sid = "row%2Fwith", key = `m/${sid}`;
    keepFailed("m", sid, { id, text: "literal percent", images: [], at: 1000 }, new ApiError(502, "x", { delivered: "unknown" }));
    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ id, kind: "message", target: { path: "/api/v1/sessions/m/row/with/messages" }, state: "done" }))
      .mockResolvedValueOnce(response({ id, kind: "message", target: { path: "/api/v1/sessions/m/row%252Fwith/messages" }, state: "done" }));
    vi.stubGlobal("fetch", fetcher);
    expect(await checkOutbox("m", sid, id)).toBe("unknown");
    expect(outbox()[key][0]).toMatchObject({ id, state: "failed", inDoubt: true });
    expect(await checkOutbox("m", sid, id)).toBe("unread");
    expect(outbox()[key][0]).toMatchObject({ id, state: "failed", inDoubt: true, delivered: true });
    expect(fetcher).toHaveBeenCalledTimes(2);
  });

  // An uncertain send the receipt says a dialog refused (#7343): the failed bubble carries dialog_open, as a live
  // refusal does, so the terminal button shows the dialog waits; a receipt without a code leaves none.
  it("keeps the code of a definite failure the receipt saved", async () => {
    failed();
    const body = (b: Record<string, unknown>) => Buffer.from(JSON.stringify(b)).toString("base64");
    const fetcher = vi.fn().mockResolvedValueOnce(receipt("failed", { result: { status: 409, body: body({ error: "a dialog is open", code: "dialog_open", delivered: "none" }) } }));
    vi.stubGlobal("fetch", fetcher);
    expect(await checkOutbox("m", "s", id)).toBe("not_applied");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: false, newId: true, code: "dialog_open" });
    delete outbox()["m/s"];
    failed();
    fetcher.mockResolvedValueOnce(receipt("failed", { result: { status: 400, body: body({ error: "会话已结束", delivered: "none" }) } }));
    expect(await checkOutbox("m", "s", id)).toBe("not_applied");
    expect(outbox()["m/s"][0].code).toBeUndefined();
  });

  it("a definite failure restores ordinary Retry, which then uses a new id", async () => {
    failed();
    const body = Buffer.from(JSON.stringify({ error: "会话已结束", delivered: "none" })).toString("base64");
    const fetcher = vi.fn().mockResolvedValueOnce(receipt("failed", { result: { status: 400, body } }));
    vi.stubGlobal("fetch", fetcher);
    expect(await checkOutbox("m", "s", id)).toBe("not_applied");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: false, newId: true, error: "会话已结束" });

    fetcher.mockResolvedValueOnce(response({ ok: true }));
    expect(await retryOutbox("m", "s", id)).toBe(true);
    expect(fetcher.mock.calls[1][0]).toBe("/api/v1/sessions/m/s/messages");
    expect(JSON.parse(fetcher.mock.calls[1][1].body).client_msg_id).not.toBe(id);
  });

  it("a replacement view receives an in-flight Check without a second click", async () => {
    failed();
    let answer!: (value: unknown) => void;
    const fetcher = vi.fn().mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    vi.stubGlobal("fetch", fetcher);
    const unmounted = vi.fn(), remounted = vi.fn();
    const leave = mountedRecheck("m", "s", unmounted);
    const checking = checkOutbox("m", "s", id);
    mountedRecheck("m", "s", remounted);
    leave(); // an old view's cleanup cannot remove the replacement's registration
    answer(receipt("pending"));
    expect(await checking).toBe("unknown");
    expect(unmounted).not.toHaveBeenCalled();
    expect(remounted).toHaveBeenCalledOnce();
    expect(fetcher).toHaveBeenCalledOnce();
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: true, newId: false });
  });

  it("all mounted views receive the same in-flight Check", async () => {
    failed();
    let answer!: (value: unknown) => void;
    const fetcher = vi.fn().mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    vi.stubGlobal("fetch", fetcher);
    const first = vi.fn(), second = vi.fn();
    mountedRecheck("m", "s", first);
    mountedRecheck("m", "s", second);
    const checking = checkOutbox("m", "s", id);
    answer(receipt("pending"));
    expect(await checking).toBe("unknown");
    expect(first).toHaveBeenCalledOnce();
    expect(second).toHaveBeenCalledOnce();
    expect(fetcher).toHaveBeenCalledOnce();
  });

  it("unmounting one of two views keeps the other registered for its in-flight Check", async () => {
    failed();
    let answer!: (value: unknown) => void;
    const fetcher = vi.fn().mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    vi.stubGlobal("fetch", fetcher);
    const remaining = vi.fn(), closed = vi.fn();
    mountedRecheck("m", "s", remaining);
    const unmount = mountedRecheck("m", "s", closed);
    const checking = checkOutbox("m", "s", id);
    unmount();
    answer(receipt("pending"));
    expect(await checking).toBe("unknown");
    expect(remaining).toHaveBeenCalledOnce();
    expect(closed).not.toHaveBeenCalled();
    expect(fetcher).toHaveBeenCalledOnce();
  });

  it("a second click joins the same in-flight read", async () => {
    failed();
    let answer!: (value: unknown) => void;
    const fetcher = vi.fn().mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    vi.stubGlobal("fetch", fetcher);
    const recheck = vi.fn();
    mountedRecheck("m", "s", recheck);
    const checking = checkOutbox("m", "s", id);
    expect(checkOutbox("m", "s", id)).toBe(checking);
    answer(receipt("pending"));
    expect(await checking).toBe("unknown");
    expect(recheck).toHaveBeenCalledOnce();
    expect(fetcher).toHaveBeenCalledOnce();
  });

  it("an unmounted view is not called when its in-flight Check completes", async () => {
    failed();
    let answer!: (value: unknown) => void;
    const fetcher = vi.fn().mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    vi.stubGlobal("fetch", fetcher);
    const recheck = vi.fn();
    const unmount = mountedRecheck("m", "s", recheck);
    const checking = checkOutbox("m", "s", id);
    unmount();
    answer(receipt("pending"));
    expect(await checking).toBe("unknown");
    expect(recheck).not.toHaveBeenCalled();
    expect(fetcher).toHaveBeenCalledOnce();
  });

  it("a late applied answer cannot overwrite a replacement or another conversation", async () => {
    failed();
    const other = "123e4567-e89b-42d3-a456-426614174002";
    keepFailed("m", "other", { id: other, text: "别的会话", images: [], at: 1000 }, new ApiError(502, "x", { delivered: "unknown" }));
    let answer!: (value: unknown) => void;
    const fetcher = vi.fn().mockReturnValue(new Promise((resolve) => { answer = resolve; }));
    vi.stubGlobal("fetch", fetcher);
    const recheck = vi.fn();
    mountedRecheck("m", "s", recheck);
    const checking = checkOutbox("m", "s", id);
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledOnce()); // asked, not answered
    discardOutbox("m", "s", id);
    keepFailed("m", "s", { id, text: "后来重新写的", images: [], at: 2000 }, new ApiError(502, "x", { delivered: "unknown" }));
    answer(receipt("done"));
    expect(await checking).toBe("stale");
    expect(outbox()["m/s"][0]).toMatchObject({ id, text: "后来重新写的", state: "failed", inDoubt: true });
    expect(outbox()["m/other"][0]).toMatchObject({ id: other, text: "别的会话", state: "failed", inDoubt: true });
    expect(recheck).not.toHaveBeenCalled();
    expect(fetcher).toHaveBeenCalledOnce();
  });
});

describe("automatic delivery checks", () => {
  const page = Object.assign(new EventTarget(), { visibilityState: "hidden" });
  const browser = new EventTarget();
  const hubHello = () => storeEvents.hub.get("hello")?.forEach((listener) => listener());
  const sendInDoubt = (sid: string, id: string, at = Date.now()) =>
    keepFailed("m", sid, { id, text: "An uncertain message", images: [], at }, new ApiError(502, "Delivery unknown", { delivered: "unknown" }));
  const receipt = (sid: string, id: string, state: string) =>
    response({ id, kind: "message", target: { path: `/api/v1/sessions/m/${sid}/messages` }, state });
  let stop: () => void;

  beforeEach(async () => {
    vi.useFakeTimers();
    page.visibilityState = "hidden";
    vi.stubGlobal("document", page);
    vi.stubGlobal("window", browser);
    vi.stubGlobal("navigator", { onLine: true });
    stop = startOutboxRechecks();
    await vi.advanceTimersByTimeAsync(250); // an empty outbox at startup
  });

  afterEach(() => {
    stop();
    vi.useRealTimers();
  });

  it.each([
    ["WebSocket hello", hubHello],
    ["network online", () => browser.dispatchEvent(new Event("online"))],
    ["tab visible", () => { page.visibilityState = "visible"; page.dispatchEvent(new Event("visibilitychange")); }],
    ["window focus", () => { page.visibilityState = "visible"; browser.dispatchEvent(new Event("focus")); }],
  ] as const)("reconciles every uncertain message after %s using GET only", async (_label, recover) => {
    sendInDoubt("a", "first");
    sendInDoubt("other/chat", "second");
    keepFailed("m", "a", { id: "refused", text: "An ordinary refusal", images: [], at: 1000 }, new ApiError(400, "Refused", {}));
    const fetcher = vi.fn((_input: string, _init: RequestInit) => Promise.resolve(response(null, 404)))
      .mockResolvedValueOnce(receipt("a", "first", "done"))
      .mockResolvedValueOnce(receipt("other/chat", "second", "failed"));
    vi.stubGlobal("fetch", fetcher);
    recover();
    await vi.advanceTimersByTimeAsync(250);

    expect(fetcher.mock.calls.map(([path, init]) => [path, init.method ?? "GET"])).toEqual([
      ["/api/v1/ops/first", "GET"], ["/api/v1/ops/second", "GET"],
    ]);
    expect(outbox()["m/a"][0]).toMatchObject({ id: "first", state: "failed", inDoubt: true, delivered: true });
    expect(outbox()["m/other/chat"][0]).toMatchObject({ id: "second", state: "failed", inDoubt: false, newId: true });
    expect(outbox()["m/a"][1]).toMatchObject({ id: "refused", state: "failed" });
    expect(toast).not.toHaveBeenCalled();
  });

  it("debounces bursts, joins in-flight checks, and refreshes the conversation once", async () => {
    sendInDoubt("a", "first");
    sendInDoubt("a", "second");
    const reload = vi.fn();
    mountedRecheck("m", "a", reload);
    const answers = new Map<string, (r: ReturnType<typeof response>) => void>();
    const fetcher = vi.fn((path: string, _init: RequestInit) =>
      new Promise<ReturnType<typeof response>>((resolve) => answers.set(path.split("/").at(-1)!, resolve)));
    vi.stubGlobal("fetch", fetcher);

    hubHello();
    page.visibilityState = "visible";
    page.dispatchEvent(new Event("visibilitychange"));
    await vi.advanceTimersByTimeAsync(100);
    browser.dispatchEvent(new Event("focus"));
    browser.dispatchEvent(new Event("online"));
    await vi.advanceTimersByTimeAsync(249);
    expect(fetcher).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(outbox()["m/a"].every((e) => !e.checkFailed)).toBe(true);

    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(fetcher).toHaveBeenCalledTimes(2);
    answers.get("first")!(receipt("a", "first", "done"));
    answers.get("second")!(response(null, 404));
    await vi.advanceTimersByTimeAsync(0);
    expect(reload).toHaveBeenCalledOnce();
    expect(outbox()["m/a"][1]).toMatchObject({ id: "second", inDoubt: true, checkFailed: true });
    expect(fetcher.mock.calls.every(([path, init]) => path.startsWith("/api/v1/ops/") && !init.method)).toBe(true);
  });

  // The terminal runner types a picture as "[Image attached: <path>]" before the words, so the transcript has no image item.
  const typedPicture = (id: string, ts: string) =>
    ({ id, text: "[Image attached: /tmp/persona-tui-1/image-1-1.png]\n\nIs the example report ready", images: [], ts });

  it("recognises a sent picture the terminal typed as a path", () => {
    const at = Date.now();
    const sent = { id: "pic", text: "Is the example report ready", images: [{ mime: "image/png", data: "AAAA" }], at };
    expect(arrived(sent, [typedPicture("line-1", new Date(at + 1000).toISOString())])).toBe(true);
    // two pictures sent, one typed: not its copy
    expect(arrived({ ...sent, images: [...sent.images, ...sent.images] }, [typedPicture("line-1", new Date(at + 1000).toISOString())])).toBe(false);
  });

  it.each(["png", "jpg", "jpeg", "gif", "webp"])("takes the terminal's own %s marker for a picture and not for words", (ext) => {
    const text = `[Image attached: /tmp/persona-tui-42/image-3-0.${ext}]`;
    const at = Date.now();
    expect(normalizeWords(`${text}\n\nReady`)).toBe("Ready");
    expect(arrived({ id: "pic", text: "", images: [{ mime: "image/png", data: "AAAA" }], at }, [{ id: "line-1", text, images: [], ts: new Date(at + 1000).toISOString() }])).toBe(true);
  });

  it("keeps the words of a picture note a person typed", () => {
    const at = Date.now(), ts = new Date(at + 1000).toISOString();
    const note = "[Image attached: the sales chart]";
    expect(arrived({ id: "note", text: note, images: [], at }, [{ id: "line-1", text: note, images: [], ts }])).toBe(true);
    // nor is it the picture of another message
    const picture = { id: "pic", text: "Is the example report ready", images: [{ mime: "image/png", data: "AAAA" }], at };
    expect(arrived(picture, [{ id: "line-1", text: `${note}\n\n${picture.text}`, images: [], ts }])).toBe(false);
    expect(arrived({ ...picture, text: "" }, [{ id: "line-1", text: note, images: [], ts }])).toBe(false);
  });

  // The hub stamps every receipt with one clock (client_ops.created_at), whatever the computers' clocks say.
  const first = "11111111-1111-4111-8111-111111111111", second = "22222222-2222-4222-8222-222222222222";
  const stamped = (id: string, state: string, created: string, extra: object = {}) =>
    response({ id, kind: "message", target: { path: "/api/v1/sessions/m/a/messages" }, state, created_at: created, ...extra });
  const receipts = (all: Record<string, ReturnType<typeof response>>) => {
    const fetcher = vi.fn((path: string) => Promise.resolve(all[path.split("/").at(-1)!] ?? response(null, 404)));
    vi.stubGlobal("fetch", fetcher);
    return fetcher;
  };
  const doubt = (id: string, text: string, at: number) =>
    keepFailed("m", "a", { id, text, images: [], at }, new ApiError(502, "Delivery unknown", { delivered: "unknown" }));
  const kept = (id: string, text: string, at: number, acceptedAt: number, images = 1) => {
    const stored = new Map([[`outbox-msg:m/a/${id}`, JSON.stringify({ id, text, at, acceptedAt, state: "sent", images })]]);
    vi.stubGlobal("localStorage", {
      get length() { return stored.size; }, key: (i: number) => [...stored.keys()][i] ?? null,
      getItem: (key: string) => key.startsWith("outbox-msg:") ? stored.get(key) ?? null : "test",
      setItem: (key: string, value: string) => stored.set(key, value), removeItem: (key: string) => stored.delete(key),
    });
    resetRestoredForTests();
    restoreOutbox("m", "a");
  };

  const seg = (id: string, ts: number, client?: string): ChatLine =>
    ({ kind: "segment", id, seg: { user: { id, client_msg_id: client, ts: new Date(ts).toISOString(), text: id, images: [] } } }) as unknown as ChatLine;
  const later = (at: number, client: string | undefined = second) => [{ id: "line-9", client_msg_id: client, text: "A later question", images: [], ts: new Date(at).toISOString() }];

  it.each([["the hub says the model has not been seen to read it", { model_input: "unconfirmed" }], ["the hub does not say (an older one)", {}]])("keeps a delivered message where it was sent, however many follow, when %s", async (_name, extra) => {
    const at = Date.now() - 20 * 60_000;
    page.visibilityState = "visible";
    receipts({ [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z", extra), [second]: stamped(second, "done", "2026-12-24T10:00:09Z") });
    kept(first, "An earlier question", at, at);
    await vi.advanceTimersByTimeAsync(250);
    for (const ms of [9000, 300_000, 600_000]) { settleOutbox("m", "a", later(at + ms)); await vi.advanceTimersByTimeAsync(1000); }
    expect(outbox()["m/a"]).toHaveLength(1);
    expect(outbox()["m/a"][0]).toMatchObject({ id: first, state: "failed", inDoubt: true, delivered: true });
    expect(entryReason(outbox()["m/a"][0])).toBe(t("lib-outbox.delivered_unread"));
    const { before, rest } = placeFailed([seg("q-later", at + 300_000)], outbox()["m/a"]);
    expect(before.get("q-later")?.map((e) => e.id)).toEqual([first]);
    expect(rest).toEqual([]);
  });

  it("lets go of a message once the model read it, with nothing after it and its copy not loaded", async () => {
    const at = Date.now() - 1000;
    page.visibilityState = "visible";
    receipts({ [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "read" }) });
    kept(first, "An earlier question", at, at);
    await vi.advanceTimersByTimeAsync(250);
    expect(outbox()["m/a"]).toBeUndefined();
  });

  it("keeps a cancelled message and calls it cancelled, not unread", async () => {
    const at = Date.now() - 1000;
    page.visibilityState = "visible";
    const fetcher = receipts({ [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "cancelled" }) });
    kept(first, "An earlier question", at, at);
    await vi.advanceTimersByTimeAsync(250);
    settleOutbox("m", "a", later(at + 300_000));
    expect(outbox()["m/a"]).toHaveLength(1);
    expect(entryReason(outbox()["m/a"][0])).toBe(t("lib-outbox.cancelled"));
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(outbox()["m/a"]).toHaveLength(1);
    expect(entryReason(outbox()["m/a"][0])).toBe(t("lib-outbox.cancelled"));
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(fetcher).toHaveBeenCalledTimes(2); // once more on the signal, and no polling
  });

  it.each([["a reconnect", () => hubHello()], ["focus", () => { browser.dispatchEvent(new Event("focus")); }], ["the end of the turn", () => {
    (getState() as { sessions: Record<string, unknown[]> }).sessions = { m: [{ session_id: "a", state: "idle", status: "idle" }] };
    storeEvents.changes.forEach((listener) => listener());
  }]])("lets go of a cancelled message at %s once it turned out read", async (_name, wake) => {
    const at = Date.now() - 1000;
    page.visibilityState = "visible";
    (getState() as { sessions: Record<string, unknown[]> }).sessions = { m: [{ session_id: "a", state: "working", status: "working" }] };
    const all = { [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "cancelled" }) };
    receipts(all);
    kept(first, "An earlier question", at, at);
    await vi.advanceTimersByTimeAsync(250);
    expect(outbox()["m/a"][0]).toMatchObject({ cancelled: true });
    storeEvents.changes.forEach((listener) => listener());
    all[first] = stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "read" });
    wake();
    await vi.advanceTimersByTimeAsync(250);
    expect(outbox()["m/a"]).toBeUndefined();
    (getState() as { sessions: Record<string, unknown[]> }).sessions = {};
  });

  it("asks about a cancelled message once more after its late read can no longer come, and then stops", async () => {
    const at = Date.now() - 1000;
    page.visibilityState = "visible";
    const all = { [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "cancelled" }) };
    const fetcher = receipts(all);
    kept(first, "An earlier question", at, at);
    await vi.advanceTimersByTimeAsync(250);
    expect(fetcher).toHaveBeenCalledTimes(1);
    vi.setSystemTime(at + 26 * 60 * 60_000);
    fetcher.mockResolvedValueOnce(response(null, 502)); // no answer settles nothing
    for (const calls of [2, 3, 3, 3]) {
      hubHello();
      await vi.advanceTimersByTimeAsync(250);
      expect(fetcher).toHaveBeenCalledTimes(calls);
    }
    expect(entryReason(outbox()["m/a"][0])).toBe(t("lib-outbox.cancelled"));
  });

  it("finds a read that came while nothing asked, after the time for late reads", async () => {
    const at = Date.now() - 1000;
    page.visibilityState = "visible";
    const all = { [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "cancelled" }) };
    receipts(all);
    kept(first, "An earlier question", at, at);
    await vi.advanceTimersByTimeAsync(250);
    vi.setSystemTime(at + 30 * 60 * 60_000);
    all[first] = stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "read" });
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(outbox()["m/a"]).toBeUndefined();
  });

  it.each([["focus", () => { browser.dispatchEvent(new Event("focus")); }], ["the end of the turn", () => {
    (getState() as { sessions: Record<string, unknown[]> }).sessions = { m: [{ session_id: "a", state: "idle", status: "idle" }] };
    storeEvents.changes.forEach((listener) => listener());
  }]])("asks again at %s and lets go once it was read, without polling", async (_name, wake) => {
    const at = Date.now() - 1000;
    page.visibilityState = "visible";
    (getState() as { sessions: Record<string, unknown[]> }).sessions = { m: [{ session_id: "a", state: "working", status: "working" }] };
    const all = { [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "unconfirmed" }) };
    const fetcher = receipts(all);
    kept(first, "An earlier question", at, at);
    const reload = vi.fn();
    mountedRecheck("m", "a", reload);
    await vi.advanceTimersByTimeAsync(250);
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(fetcher).toHaveBeenCalledOnce();
    reload.mockClear();
    all[first] = stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "read" });
    wake();
    await vi.advanceTimersByTimeAsync(250);
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(outbox()["m/a"]).toBeUndefined();
    (getState() as { sessions: Record<string, unknown[]> }).sessions = {};
  });

  it("puts a kept message before one sent seconds later, by this tab's clock or by the hub's", async () => {
    const at = Date.now() - 20 * 60_000;
    const lines = [seg("q-before", at - 5000, "33333333-3333-4333-8333-333333333333"), seg("q-later", at + 9000, second)];
    const lost: OutboxEntry = { id: first, text: "Never delivered", images: [], at, state: "failed" };
    expect([...placeFailed(lines, [lost], undefined, (id) => id === second ? at + 8000 : undefined).before.keys()]).toEqual(["q-later"]);
    // another tab sent it: the hub's receipts tell the order
    page.visibilityState = "visible";
    receipts({ [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z"), [second]: stamped(second, "done", "2026-12-24T10:00:09Z"),
      "33333333-3333-4333-8333-333333333333": stamped("33333333-3333-4333-8333-333333333333", "done", "2026-12-24T09:59:55Z") });
    kept(first, "An earlier question", at, at);
    await vi.advanceTimersByTimeAsync(250);
    settleOutbox("m", "a", [{ id: "q-before", client_msg_id: "33333333-3333-4333-8333-333333333333", text: "x", images: [], ts: new Date(at - 5000).toISOString() }, ...later(at + 9000)]);
    await vi.dynamicImportSettled();
    await vi.advanceTimersByTimeAsync(0);
    expect([...placeFailed(lines, outbox()["m/a"]).before.keys()]).toEqual(["q-later"]);
  });

  it("sends an unread message again only when asked, as a new message", async () => {
    const at = Date.now() - 1000;
    page.visibilityState = "visible";
    const posts: string[] = [];
    vi.stubGlobal("fetch", vi.fn((_path: string, init: RequestInit = {}) => {
      if (init.method === "POST") { posts.push(JSON.parse(String(init.body)).client_msg_id); return Promise.resolve(response({ ok: true })); }
      return Promise.resolve(stamped(first, "done", "2026-12-24T10:00:00.1Z", { model_input: "unconfirmed" }));
    }));
    kept(first, "An earlier question", at, at, 0);
    await vi.advanceTimersByTimeAsync(250);
    expect(posts).toEqual([]);
    const sent = resendOutbox("m", "a", first);
    await vi.advanceTimersByTimeAsync(0);
    expect(await sent).toBe(true);
    expect(posts).toHaveLength(1);
    expect(posts[0]).not.toBe(first);
  });

  it("asks once for a message a reload brought back, and keeps it when the hub does not confirm it", async () => {
    const at = Date.now() - 1000;
    page.visibilityState = "visible";
    const fetcher = receipts({ [first]: stamped(first, "pending", "2026-12-24T10:00:00.1Z") });
    kept(first, "Never delivered", at, at);
    await vi.advanceTimersByTimeAsync(2000);
    expect(fetcher).toHaveBeenCalledOnce();
    settleOutbox("m", "a", [{ id: "line-9", client_msg_id: second, text: "A later question", images: [], ts: new Date(at + 300_000).toISOString() }]);
    await vi.advanceTimersByTimeAsync(1000);
    expect(outbox()["m/a"]).toHaveLength(1);
    expect(outbox()["m/a"][0]).toMatchObject({ id: first, state: "sent" });
  });

  it("never lets a message without a receipt go because a later one is in", async () => {
    const at = Date.now();
    doubt(first, "Never delivered", at);
    receipts({ [first]: stamped(first, "unknown", "2026-12-24T10:00:00.1Z"), [second]: stamped(second, "done", "2026-12-24T10:00:09Z") });
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    const seen = [{ id: "line-9", client_msg_id: second, text: "A later question", images: [], ts: new Date(at + 600_000).toISOString() }];
    for (let i = 0; i < 3; i++) { settleOutbox("m", "a", seen); await vi.advanceTimersByTimeAsync(1000); }
    expect(outbox()["m/a"]).toHaveLength(1);
  });

  it.each([["left in doubt", { state: "failed", inDoubt: true }], ["cut off while it was sent", { state: "sending" }]])("does not take the first of two equal picture messages for the second, which was %s, after a reload", async (_name, state) => {
    const at = Date.now();
    const stored = new Map([[`outbox-msg:m/a/${second}`, JSON.stringify({ id: second, text: "Is the example report ready", at, images: 1, ...state })]]);
    vi.stubGlobal("localStorage", {
      get length() { return stored.size; }, key: (i: number) => [...stored.keys()][i] ?? null,
      getItem: (key: string) => key.startsWith("outbox-msg:") ? stored.get(key) ?? null : "test",
      setItem: (key: string, value: string) => stored.set(key, value), removeItem: (key: string) => stored.delete(key),
    });
    resetRestoredForTests();
    resetOutboxClaimsForTests();
    restoreOutbox("m", "a");
    settleOutbox("m", "a", [typedPicture("line-1", new Date(at - 3000).toISOString())]);
    expect(outbox()["m/a"]).toHaveLength(1);
    // its own copy, written after it, still settles it once the hub's receipt says it went
    receipts({ [second]: stamped(second, "done", new Date(at).toISOString()) });
    expect(await checkOutbox("m", "a", second)).toBe("unread");
    settleOutbox("m", "a", [typedPicture("line-2", new Date(at + 1000).toISOString())]);
    expect(outbox()["m/a"]).toBeUndefined();
  });

  it("does not count a message the hub keeps for later as delivered", async () => {
    const at = Date.now();
    doubt(first, "Kept for later", at);
    const body = btoa(JSON.stringify({ delivered: "later", undelivered: { id: first, text: "Kept for later", state: "waiting", at: "2026-12-24T10:00:00Z" } }));
    receipts({ [first]: stamped(first, "done", "2026-12-24T10:00:00.1Z", { result: { status: 200, body } }), [second]: stamped(second, "done", "2026-12-24T10:00:09Z") });
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    const seen = [{ id: "line-9", client_msg_id: second, text: "A later question", images: [], ts: new Date(at + 600_000).toISOString() }];
    for (let i = 0; i < 2; i++) { settleOutbox("m", "a", seen); await vi.advanceTimersByTimeAsync(1000); }
    expect(outbox()["m/a"]).toHaveLength(1);
  });

  it("keeps the second of two messages with the same words when only the first is in the transcript", async () => {
    const at = Date.now();
    doubt(first, "Continue with the example", at);
    doubt(second, "Continue with the example", at + 5000);
    receipts({ [first]: stamped(first, "done", "2026-12-24T10:00:00Z"), [second]: stamped(second, "done", "2026-12-24T10:00:05Z") });
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    const seen = [{ id: "line-8", client_msg_id: first, text: "Continue with the example", images: [], ts: new Date(at + 1000).toISOString() }];
    for (let i = 0; i < 3; i++) { settleOutbox("m", "a", seen); await vi.advanceTimersByTimeAsync(1000); }
    expect(outbox()["m/a"].map((e) => e.id)).toEqual([second]);
  });

  it("tries an inconclusive receipt again on a later recovery after backoff", async () => {
    sendInDoubt("a", "first");
    const fetcher = vi.fn((_input: string, _init: RequestInit) => Promise.resolve(receipt("a", "first", "done")))
      .mockResolvedValueOnce(receipt("a", "first", "pending"));
    vi.stubGlobal("fetch", fetcher);
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(outbox()["m/a"][0]).toMatchObject({ inDoubt: true, checkFailed: true, autoCheckCount: 1 });

    // Inside the backoff window, another recovery signal does not re-poll.
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(fetcher).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(IN_DOUBT_BACKOFF_BASE_MS);
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(outbox()["m/a"][0]).toMatchObject({ state: "failed", inDoubt: true, delivered: true, checkFailed: true });
    expect(outbox()["m/a"][0].autoCheckCount).toBeUndefined();
    expect(outbox()["m/a"][0].autoCheckStopped).toBeUndefined();
    expect(fetcher.mock.calls.map(([, init]) => init.method ?? "GET")).toEqual(["GET", "GET"]);
  });

  it("stops automatic polling immediately when the hub reports a terminal unknown or op_timed_out receipt, while keeping manual Check and Resend", async () => {
    const stored = new Map<string, string>();
    vi.stubGlobal("localStorage", {
      get length() { return stored.size; },
      key: (i: number) => [...stored.keys()][i] ?? null,
      getItem: (key: string) => key.startsWith("outbox-msg:") ? stored.get(key) ?? null : "test",
      setItem: (key: string, value: string) => stored.set(key, value),
      removeItem: (key: string) => stored.delete(key),
    });
    const at = Date.now();
    doubt(first, "Preserved user draft", at);
    const timeoutBody = btoa(JSON.stringify({ code: "op_timed_out", delivered: "unknown", error: "operation timed out" }));
    const terminalReceipt = stamped(first, "unknown", "2026-12-25T10:00:00Z", {
      terminal: true,
      result: { status: 504, body: timeoutBody, content_type: "application/json" },
    });
    const posts: string[] = [];
    const fetcher = vi.fn((path: string, init: RequestInit = {}) => {
      if (init.method === "POST") {
        posts.push(JSON.parse(String(init.body)).client_msg_id);
        return Promise.resolve(response({ ok: true }));
      }
      if (path.endsWith(`/ops/${first}`)) return Promise.resolve(terminalReceipt);
      return Promise.resolve(response(null, 404));
    });
    vi.stubGlobal("fetch", fetcher);

    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(outbox()["m/a"][0]).toMatchObject({
      id: first,
      text: "Preserved user draft",
      state: "failed",
      inDoubt: true,
      checkFailed: true,
      autoCheckStopped: true,
    });

    // Repeated recovery signals across hours do not poll again.
    for (let i = 0; i < 10; i++) {
      await vi.advanceTimersByTimeAsync(60_000);
      hubHello();
      browser.dispatchEvent(new Event("online"));
      page.visibilityState = "visible";
      browser.dispatchEvent(new Event("focus"));
      await vi.advanceTimersByTimeAsync(250);
    }
    expect(fetcher).toHaveBeenCalledTimes(1);

    // Reloading into a new page instance preserves autoCheckStopped and does not restart polling.
    const saved = JSON.parse(stored.get(`outbox-msg:m/a/${first}`) ?? "null") as { autoCheckStopped?: boolean };
    expect(saved?.autoCheckStopped).toBe(true);
    getState().outbox = {};
    resetRestoredForTests();
    restoreOutbox("m", "a");
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(outbox()["m/a"][0]).toMatchObject({
      id: first,
      text: "Preserved user draft",
      inDoubt: true,
      checkFailed: true,
      autoCheckStopped: true,
    });

    // Manual Check still works on demand.
    expect(await checkOutbox("m", "a", first)).toBe("unknown");
    expect(fetcher).toHaveBeenCalledTimes(2);

    // When the hub is temporarily unavailable on recheck, explicit Resend does not duplicate-send blindly.
    fetcher.mockResolvedValueOnce(response({ error: "unavailable" }, 503));
    const onUnavailable = vi.fn();
    expect(await resendOutbox("m", "a", first, onUnavailable)).toBe(false);
    expect(onUnavailable).toHaveBeenCalledWith("unavailable");
    expect(posts).toHaveLength(0);

    // Explicit manual Resend checks once, sees terminal unknown, and then sends with a fresh op ID while preserving text.
    const resent = resendOutbox("m", "a", first);
    await vi.advanceTimersByTimeAsync(0);
    expect(await resent).toBe(true);
    expect(posts).toHaveLength(1);
    expect(posts[0]).not.toBe(first);
    expect(outbox()["m/a"][0]).toMatchObject({
      id: posts[0],
      text: "Preserved user draft",
      state: "sent",
    });
  });

  it("applies exponential backoff and stops after IN_DOUBT_MAX_AUTO_CHECKS against an older hub that keeps returning pending", async () => {
    const at = Date.now();
    doubt(first, "Draft waiting on legacy hub", at);
    const fetcher = receipts({ [first]: stamped(first, "pending", "2026-12-25T10:00:00Z") });

    // Attempt 1 fires immediately after debounce.
    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(outbox()["m/a"][0]).toMatchObject({ autoCheckCount: 1 });

    // Walk through attempts 2..IN_DOUBT_MAX_AUTO_CHECKS, verifying early signals are throttled.
    for (let attempt = 2; attempt <= IN_DOUBT_MAX_AUTO_CHECKS; attempt++) {
      const wait = inDoubtBackoffMs(attempt - 1);
      await vi.advanceTimersByTimeAsync(wait - 500);
      hubHello();
      await vi.advanceTimersByTimeAsync(250);
      expect(fetcher).toHaveBeenCalledTimes(attempt - 1);

      await vi.advanceTimersByTimeAsync(250);
      hubHello();
      await vi.advanceTimersByTimeAsync(250);
      expect(fetcher).toHaveBeenCalledTimes(attempt);
    }

    expect(outbox()["m/a"][0]).toMatchObject({
      id: first,
      text: "Draft waiting on legacy hub",
      inDoubt: true,
      checkFailed: true,
      autoCheckCount: IN_DOUBT_MAX_AUTO_CHECKS,
      autoCheckStopped: true,
    });

    // Simulate 12 hours of per-minute reconnect/focus signals: zero further polls.
    for (let minute = 0; minute < 720; minute += 60) {
      await vi.advanceTimersByTimeAsync(60 * 60_000);
      hubHello();
      await vi.advanceTimersByTimeAsync(250);
    }
    expect(fetcher).toHaveBeenCalledTimes(IN_DOUBT_MAX_AUTO_CHECKS);
  });

  it("gives an aged unchecked inDoubt entry one final check and stops without the 20-step pending loop when still inconclusive", async () => {
    const oldAt = Date.now() - IN_DOUBT_AUTO_CHECK_MAX_AGE_MS - 60_000;
    const stored = new Map([
      [`outbox-msg:m/a/${first}`, JSON.stringify({ id: first, text: "Old restored draft", at: oldAt, state: "failed", inDoubt: true, unconfirmedEcho: true, images: 0 })],
    ]);
    vi.stubGlobal("localStorage", {
      get length() { return stored.size; },
      key: (i: number) => [...stored.keys()][i] ?? null,
      getItem: (key: string) => key.startsWith("outbox-msg:") ? stored.get(key) ?? null : "test",
      setItem: (key: string, value: string) => stored.set(key, value),
      removeItem: (key: string) => stored.delete(key),
    });
    const fetcher = receipts({ [first]: stamped(first, "pending", "2026-12-25T09:00:00Z") });
    page.visibilityState = "visible";
    resetRestoredForTests();
    restoreOutbox("m", "a");
    await vi.advanceTimersByTimeAsync(60_000);

    // Exactly one GET (no 20x PENDING_ASKS burst) and immediately converged to autoCheckStopped.
    expect(fetcher).toHaveBeenCalledTimes(1);
    expect(outbox()["m/a"][0]).toMatchObject({
      id: first,
      text: "Old restored draft",
      inDoubt: true,
      checkFailed: true,
      autoCheckStopped: true,
    });

    hubHello();
    await vi.advanceTimersByTimeAsync(250);
    expect(fetcher).toHaveBeenCalledTimes(1);
  });
});

describe("问 Persona", () => {
  it("opens the main conversation at once and sends there, with its picked launcher", async () => {
    (getState() as { assistant: unknown }).assistant = { machine_id: "hub", main: "main1", conversations: [] };
    pickLauncher("hub/main1", "codex");
    const fetcher = vi.fn().mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    await askPersona("说说进展");
    expect(navigate).toHaveBeenCalledWith({ name: "persona", sid: "main1" });
    expect(outbox()["hub/main1"][0].text).toBe("说说进展");
    expect(JSON.parse(fetcher.mock.calls[0][1].body)).toMatchObject({ text: "说说进展", launcher: "codex" });
    pickLauncher("hub/main1", undefined);
  });

  it("starts the main conversation when there is none, and shows the prompt there", async () => {
    const fetcher = vi.fn().mockResolvedValueOnce(response({ session: { machine_id: "hub", session_id: "new1" } }));
    vi.stubGlobal("fetch", fetcher);
    await askPersona("说说进展");
    expect(fetcher.mock.calls[0][0]).toBe("/api/v1/assistant/conversations");
    expect(JSON.parse(fetcher.mock.calls[0][1].body)).toEqual({ prompt: "说说进展", main: true });
    expect(outbox()["hub/new1"][0]).toMatchObject({ state: "sent", text: "说说进展" });
    expect(navigate).toHaveBeenCalledWith({ name: "persona", sid: "new1" });
  });
  it("pins a new main conversation to the chosen manager and one explicit op id", async () => {
    (getState() as { features: string[] }).features = ["assistant_start_ops"];
    chooseManager("mgr-a");
    const fetcher = vi.fn().mockResolvedValueOnce(response({ session: { machine_id: "hub", session_id: "new-main" } }));
    vi.stubGlobal("fetch", fetcher);
    await askPersona("start once");
    const [url, init] = fetcher.mock.calls[0];
    const parsed = new URL(String(url), "http://hub");
    const opId = parsed.searchParams.get("defer_start");
    expect(opId).toMatch(/^[0-9a-f-]{36}$/);
    const headers = new Headers(init?.headers);
    expect(headers.get("X-Persona-Op-Id")).toBe(opId);
    expect(headers.get("X-Persona-Manager")).toBe("mgr-a");
  });
  it("keeps the manager and op id captured before the lazy chunk loads", async () => {
    (getState() as { features: string[] }).features = ["assistant_start_ops"];
    const context = { credential: credentialOwner(), manager: "mgr-a", opId: "11111111-1111-4111-8111-111111111111" };
    chooseManager("mgr-b");
    const fetcher = vi.fn().mockResolvedValueOnce(response({ session: { machine_id: "hub", session_id: "new-main" } }));
    vi.stubGlobal("fetch", fetcher);
    await askPersonaLoaded("start with the click context", context);
    const [url, init] = fetcher.mock.calls[0];
    expect(new URL(String(url), "http://hub").searchParams.get("defer_start")).toBe(context.opId);
    expect(new Headers(init?.headers).get("X-Persona-Manager")).toBe("mgr-a");
  });

  it("aborts a loaded send whose click credential has retired", async () => {
    const context = { credential: credentialOwner(), manager: "mgr-a", opId: "11111111-1111-4111-8111-111111111111" };
    vi.stubGlobal("localStorage", { getItem: () => "test", setItem: () => {}, removeItem: () => {} });
    setPairedToken("replacement");
    const fetcher = vi.fn();
    vi.stubGlobal("fetch", fetcher);
    await expect(askPersonaLoaded("do not send under a new login", context)).rejects.toMatchObject({ name: "AbortError" });
    expect(fetcher).not.toHaveBeenCalled();
  });

  it("aborts an owner's loaded send when its click credential has retired", async () => {
    const context = { credential: credentialOwner(), opId: "11111111-1111-4111-8111-111111111111" };
    vi.stubGlobal("localStorage", { getItem: () => "test", setItem: () => {}, removeItem: () => {} });
    setPairedToken("replacement");
    const fetcher = vi.fn();
    vi.stubGlobal("fetch", fetcher);
    await expect(askPersonaOfWithContext("mgr-a", "old click", context)).rejects.toMatchObject({ name: "AbortError" });
    expect(fetcher).not.toHaveBeenCalled();
  });
});

describe("where a failed message goes (#1122)", () => {
  // an exchange whose message was sent from here (`cmid`, written at `at`) or typed elsewhere (`ts` only)
  const line = (id: string, user: { cmid?: string; ts?: number }): ChatLine =>
    ({ kind: "segment", id, live: false, seg: { id, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [], user: { id: `${id}u`, text: "x", images: [], contexts: [], client_msg_id: user.cmid, ts: user.ts === undefined ? undefined : new Date(user.ts).toISOString() } } }) as ChatLine;

  it("goes right before the first message written after it; with none after, and while sending, at the end", () => {
    noteWritten("later", 5_000_000);
    const lines = [line("l1", { ts: 1_000_000 }), line("l2", { cmid: "later" }), line("l3", { cmid: "later2" })];
    const failed = entry({ id: "f", state: "failed", at: 4_000_000 });
    const last = entry({ id: "g", state: "failed", at: 9_000_000 });
    const sending = entry({ id: "s", state: "sending", at: 2_000_000 });
    const { before, rest } = placeFailed(lines, [last, failed, sending]);
    expect([...before.entries()].map(([id, es]) => [id, es.map((e) => e.id)])).toEqual([["l2", ["f"]]]);
    expect(rest.map((e) => e.id)).toEqual(["s", "g"]);
  });

  it("goes by the computer's time for a message typed there, with two minutes' slack for its clock", () => {
    const failed = entry({ id: "f", state: "failed", at: 10_000_000 });
    expect(placeFailed([line("l1", { ts: 10_000_000 + 60_000 })], [failed]).rest.map((e) => e.id)).toEqual(["f"]);
    expect([...placeFailed([line("l1", { ts: 10_000_000 + 180_000 })], [failed]).before.keys()]).toEqual(["l1"]);
  });

  it("keeps failed real messages outside a quiet supervision wrapper at its original input time", () => {
    const quiet: ChatLine = { kind: "supervision", id: "quiet", live: false, lines: [line("child", { ts: 10_000_000 + 180_000 })] };
    const failed = entry({ id: "f", state: "failed", at: 10_000_000 });
    const placed = placeFailed([quiet], [failed]);
    expect([...placed.before.keys()]).toEqual(["quiet"]);
    expect(placed.rest).toEqual([]);
  });

  it("a message refused because its conversation is switching stays a failed bubble that says so, with Retry", () => {
    const refused = new ApiError(409, "This conversation is busy.", { code: "busy", error: "This conversation is busy.", delivered: "none", reason: "switching", retryable: true }, true);
    expect(conversationSwitching(refused)).toBe(true);
    expect(failureText(refused)).toBe(t("lib-outbox.conversation_switching"));
    keepFailed("m", "s", { id: "sw1", text: "切换中发的", images: [], at: 1000 }, refused);
    // kept where it was sent, with why, and a definite refusal: Retry sends it again as a new operation
    expect(outbox()["m/s"]).toEqual([expect.objectContaining({ id: "sw1", state: "failed", text: "切换中发的", error: t("lib-outbox.conversation_switching"), code: "busy", newId: true })]);
    // a plain busy refusal keeps the server's own words
    const busy = new ApiError(409, "This conversation is busy.", { code: "busy", error: "This conversation is busy.", delivered: "none" }, true);
    expect(conversationSwitching(busy)).toBe(false);
    expect(failureText(busy)).not.toBe(t("lib-outbox.conversation_switching"));
  });

  it("holds restored failures while loading while keeping current-session sends and failures", () => {
    const list = [
      entry({ id: "restored-failed", state: "failed", restored: true }),
      entry({ id: "fresh-failed", state: "failed", newId: true }),
      entry({ id: "sending", state: "sending" }),
      entry({ id: "sent", state: "sent", restored: true }),
    ];
    expect(outboxWhileLoading(list).map((e) => e.id)).toEqual(["fresh-failed", "sending", "sent"]);
  });

  it("omits failed entries older than the loaded history window and reveals them as older pages load", () => {
    const oldest = Date.parse("2026-12-10T10:00:00Z");
    const newer = Date.parse("2026-12-12T10:00:00Z");
    const day = 86_400_000;
    const lines = [line("l1", { ts: oldest }), line("l2", { ts: newer })];
    const recent = entry({ id: "recent", state: "failed", at: oldest + 60_000 });
    const old = entry({ id: "old", state: "failed", at: oldest - 3 * day });
    const sending = entry({ id: "sending", state: "sending", at: oldest - 3 * day });
    const scoped = placeFailed(lines, [old, recent, sending], oldest);
    expect([...scoped.before.entries()].map(([id, es]) => [id, es.map((e) => e.id)])).toEqual([["l2", ["recent"]]]);
    expect(scoped.rest.map((e) => e.id)).toEqual(["sending"]);
    // Two minutes of clock slack around the oldest loaded line.
    const withinSlack = entry({ id: "slack", state: "failed", at: oldest - 120_000 });
    const beforeSlack = entry({ id: "before-slack", state: "failed", at: oldest - 120_001 });
    const slack = placeFailed(lines, [withinSlack, beforeSlack], oldest);
    expect([...slack.before.entries()].map(([id, es]) => [id, es.map((e) => e.id)])).toEqual([["l2", ["slack"]]]);
    expect(slack.rest).toEqual([]);
    // The older page arrives: the old failure returns at its chronological place.
    const loaded = placeFailed(lines, [old, recent], oldest - 7 * day);
    expect([...loaded.before.entries()].map(([id, es]) => [id, es.map((e) => e.id)])).toEqual([["l1", ["old"]], ["l2", ["recent"]]]);
    // No older history remains (hasMore false): every failed entry is in scope again.
    expect([...placeFailed(lines, [old, recent]).before.keys()]).toEqual(["l1", "l2"]);
  });

  it("keepFailed puts the composer's message in the outbox as failed, with why", () => {
    keepFailed("m", "s", { id: "k1", text: "你好", images: [], at: 1000 }, new Error("断了"));
    expect(outbox()["m/s"]).toEqual([expect.objectContaining({ id: "k1", state: "failed", error: "断了", text: "你好" })]);
  });
});

describe("messages kept across a reload", () => {
  const store = new Map<string, string>();
  const fakeStorage = {
    get length() { return store.size; },
    key: (i: number) => [...store.keys()][i] ?? null,
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
    removeItem: (k: string) => void store.delete(k),
  };
  const reload = () => {
    delete outbox()["m/s"];
    resetOutboxClaimsForTests();
    resetRestoredForTests();
  };
  beforeEach(() => {
    store.clear();
    delete outbox()["m/s"];
    resetOutboxClaimsForTests();
    resetRestoredForTests();
    vi.stubGlobal("localStorage", fakeStorage);
    credentialOwner();
  });

  it.each(retryPrompts)("restores $kind after a reload, and Retry preserves the same identity and payload", async ({ text }) => {
    keepFailed("m", "s", { id: "a1", text, images: [], at: Date.now(), launcher: "codex" }, new TypeError("Failed to fetch"));
    expect(store.size).toBe(1);
    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "a1", text, launcher: "codex", state: "failed", restored: true }]);
    const fetcher = vi.fn().mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    expect(await retryOutbox("m", "s", "a1")).toBe(true);
    const retried = JSON.parse(fetcher.mock.calls[0][1].body);
    expect(retried).toMatchObject({ client_msg_id: "a1", launcher: "codex" });
    expect(splitSkillDraft(retried.text)).toEqual(splitSkillDraft(text));
    expect(store.size).toBe(1); // accepted, still waiting for its transcript copy
    settleOutbox("m", "s", [{ id: "accepted-retry", client_msg_id: "a1", text: "accepted", images: [] }]);
    expect(outbox()["m/s"]).toBeUndefined();
    expect([...store.keys()]).toEqual([]);
  });

  const dialog = "Choose a workspace";
  const refusal = { code: "dialog_open", delivered: "none", dialog, machine_id: "other-box", session_id: "blocked-session" };
  const blocker = { dialog, dialogMachine: "other-box", dialogSession: "blocked-session" };

  it("keeps the dialog and its terminal across a reload and clears them on successful retry", async () => {
    const refused = new ApiError(409, "a dialog is open", refusal);
    keepFailed("m", "s", { id: "d1", text: "go on", images: [], at: Date.now() }, refused);
    expect(outbox()["m/s"]).toMatchObject([{ id: "d1", state: "failed", code: "dialog_open", ...blocker }]);
    expect(failureText(refused)).toContain(dialog);
    reload();
    restoreOutbox("m", "s");
    const [restored] = outbox()["m/s"];
    expect(restored).toMatchObject({ id: "d1", state: "failed", code: "dialog_open", restored: true, ...blocker });
    expect(entryReason(restored)).toContain(dialog);
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(response({ ok: true })));
    expect(await retryOutbox("m", "s", "d1")).toBe(true);
    const sent = outbox()["m/s"].find((e) => e.text === "go on")!;
    expect(sent).toMatchObject({ state: "sent" });
    const kept = [...store.values()].map((v) => JSON.parse(v) as Partial<OutboxEntry>);
    expect(kept.length).toBe(1);
    for (const key of ["code", "dialog", "dialogMachine", "dialogSession"] as const) {
      expect(sent[key]).toBeUndefined();
      expect(kept[0]).not.toHaveProperty(key);
    }
  });

  it("restores the dialog and its terminal when Check finds a definite refusal", async () => {
    const id = "123e4567-e89b-42d3-a456-426614174001";
    keepFailed("m", "s", { id, text: "go on", images: [], at: Date.now() }, new ApiError(502, "no response", { delivered: "unknown" }));
    const body = Buffer.from(JSON.stringify({ error: "a dialog is open", ...refusal })).toString("base64");
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response({
      id, kind: "message", target: { path: "/api/v1/sessions/m/s/messages" }, state: "failed", result: { status: 423, body },
    })));
    expect(await checkOutbox("m", "s", id)).toBe("not_applied");
    reload();
    restoreOutbox("m", "s");
    const [restored] = outbox()["m/s"];
    expect(restored).toMatchObject({ state: "failed", inDoubt: false, code: "dialog_open", ...blocker });
    expect(entryReason(restored)).toContain(dialog);
  });

  it.each([undefined, "", "  ", 42])("keeps the existing fallback for dialog title %s", (title) => {
    const refused = new ApiError(409, "a dialog is open", { code: "dialog_open", delivered: "none", dialog: title });
    keepFailed("m", "s", { id: "d1", text: "go on", images: [], at: Date.now() }, refused);
    reload();
    restoreOutbox("m", "s");
    expect(entryReason(outbox()["m/s"][0])).toBe(t("lib-outbox.dialog_open"));
  });

  it("shows the title and the missing-images warning when only the message text survived a reload", () => {
    keepFailed("m", "s", { id: "d1", text: "go on", images: [{ mime: "image/png", data: "AA==" }], at: Date.now() }, new ApiError(409, "a dialog is open", refusal));
    reload();
    restoreOutbox("m", "s");
    const [restored] = outbox()["m/s"];
    expect(entryReason(restored)).toContain(dialog);
    expect(entryReason(restored)).toContain(t("lib-outbox.not_confirmed_images"));
  });

  it("restores an uncertain message with uncertainty copy when no error was stored", () => {
    keepOutgoing("m/s", { id: "uncertain", text: "Read the summary", images: [], at: Date.now(), state: "failed", inDoubt: true });
    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"][0]).toMatchObject({ inDoubt: true, error: t("lib-outbox.delivery_unknown") });
  });

  it("restores an accepted message as pending with its original id, never resends, and settles once", async () => {
    const fetcher = vi.fn().mockResolvedValue(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    await sendToSession("m", "s", { text: "Is the museum open?" });
    const { id, at } = outbox()["m/s"][0];
    expect(store.size).toBe(1);
    reload();
    restoreOutbox("m", "s");
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id, at, state: "sent", restored: true, error: undefined }]);
    expect(await retryOutbox("m", "s", id)).toBe(false);
    expect(fetcher).toHaveBeenCalledTimes(1);
    settleOutbox("m", "s", [{ id: "accepted-copy", client_msg_id: id, text: "Is the museum open?", images: [] }]);
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.size).toBe(0);
    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toBeUndefined();
  });

  it.each(["sending", "failed", undefined] as const)("restores another tab's %s entry only on the first visit per page", (state) => {
    restoreOutbox("m", "s"); // this page opened before the other tab started its send
    keepOutgoing("m/s", entry({ id: "other-tab", text: "Still in the other tab", state, at: Date.now() }));
    restoreOutbox("m", "s");
    settleOutbox("m", "s", [{ id: "unrelated-copy", text: "A different message", images: [] }]);
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.has("outbox-msg:m/s/other-tab")).toBe(true);

    // Another conversation still gets its own first restoration.
    keepOutgoing("m/other", entry({ id: "first-visit", state, at: Date.now() }));
    restoreOutbox("m", "other");
    expect(outbox()["m/other"]).toMatchObject([{ id: "first-visit", state: "failed", restored: true }]);

    reload();
    restoreOutbox("m", "s");
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "other-tab", state: "failed", restored: true }]);
  });

  it("reads localStorage again only once what it keeps, the store's list or the sends in flight changed", () => {
    restoreOutbox("m", "s");
    const reads = vi.spyOn(fakeStorage, "length", "get");
    restoreOutbox("m", "s");
    restoreOutbox("m", "s");
    expect(reads).not.toHaveBeenCalled();

    // another tab's send, accepted: its stored copy changes, and the next transcript update brings it back
    keepOutgoing("m/s", entry({ id: "other-tab", text: "Sent from another tab", state: "sent", acceptedAt: Date.now(), at: Date.now() }));
    restoreOutbox("m", "s");
    expect(reads).toHaveBeenCalled();
    expect(outbox()["m/s"]).toMatchObject([{ id: "other-tab", state: "sent", restored: true }]);

    reads.mockClear();
    restoreOutbox("m", "s");
    expect(reads).not.toHaveBeenCalled();
    restoreOutbox("m", "s", ["sending-here"]);
    expect(reads).toHaveBeenCalled();

    reads.mockClear();
    delete outbox()["m/s"];
    restoreOutbox("m", "s", ["sending-here"]);
    expect(reads).toHaveBeenCalled();
    reads.mockRestore();
  });

  it("restores a newly accepted entry after the first visit and again on navigation without resending", async () => {
    const fetcher = vi.fn();
    vi.stubGlobal("fetch", fetcher);
    restoreOutbox("m", "s");
    keepOutgoing("m/s", entry({ id: "later-accepted", text: "Accepted in another tab", state: "sending", at: Date.now() }));
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toBeUndefined();
    acceptOutgoing("m/s", "later-accepted");
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "later-accepted", state: "sent" }]);
    delete outbox()["m/s"]; // revisit in the same page: the first-visit guard stays set
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "later-accepted", state: "sent" }]);
    expect(await retryOutbox("m", "s", "later-accepted")).toBe(false);
    expect(fetcher).not.toHaveBeenCalled();
  });

  it("matches an untagged copy after a slow acceptance and reload using the original send time", () => {
    const at = Date.now() - 180_000;
    keepOutgoing("m/s", entry({ id: "slow", text: "A slow reply", at, state: "sending" }));
    acceptOutgoing("m/s", "slow");
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "slow", at, state: "sent" }]);
    settleOutbox("m", "s", [{ id: "slow-copy", text: "A slow reply", images: [], ts: new Date(at).toISOString() }]);
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.size).toBe(0);
  });

  it("degrades un-echoed accepted copies past SENT_GRACE_MS on reload while fast-settling slash commands", () => {
    const clock = vi.spyOn(Date, "now").mockReturnValue(1000);
    try {
      keepOutgoing("m/s", entry({ id: "accepted", text: "Real user message", state: "sending" }));
      acceptOutgoing("m/s", "accepted");
      keepOutgoing("m/s", entry({ id: "cmd", text: "/compact", state: "sending" }));
      acceptOutgoing("m/s", "cmd");
      keepOutgoing("m/s", entry({ id: "unconfirmed", state: "sending" }));
      clock.mockReturnValue(1000 + SENT_GRACE_MS - 1);
      restoreOutbox("m", "s");
      expect(outbox()["m/s"]).toMatchObject([
        { id: "accepted", at: 1000, state: "sent" },
        { id: "cmd", at: 1000, state: "sent" },
        { id: "unconfirmed", state: "failed" },
      ]);
      reload();
      clock.mockReturnValue(1000 + SENT_GRACE_MS);
      restoreOutbox("m", "s");
      expect(outbox()["m/s"]).toMatchObject([
        { id: "accepted", state: "failed", inDoubt: true, checkFailed: undefined, unconfirmedEcho: true, newId: false },
        { id: "unconfirmed", state: "failed", inDoubt: true, unconfirmedEcho: true, newId: false },
      ]);
      expect(store.has("outbox-msg:m/s/accepted")).toBe(true);
      expect(store.has("outbox-msg:m/s/cmd")).toBe(false);
      expect(store.has("outbox-msg:m/s/unconfirmed")).toBe(true);
    } finally {
      clock.mockRestore();
    }
  });

  it("counts a kept ChatView flight as unsent work before it enters the outbox store", () => {
    store.clear();
    delete outbox()["m/s"];
    keepOutgoing("m/s", { id: "chat-flight", text: "Synthetic in-flight words", images: [], at: Date.now() });
    expect(outbox()["m/s"]).toBeUndefined();
    expect(preserveForSignInReload()).toBe(false);
    forgetOutgoing("m/s", "chat-flight");
    dismissSignInRequired();
  });

  it("reconciles via checkOutbox before resending: never re-posts when applied or pending, only re-posts on not_applied or missing", async () => {
    expect(isFastSettleCommand({ text: "/compact", images: [] })).toBe(true);
    expect(isFastSettleCommand({ text: "/clear_history", images: [] })).toBe(true);
    expect(isFastSettleCommand({ text: "/compact now", images: [] })).toBe(false);
    expect(isFastSettleCommand({ text: '<persona-file path="/tmp/a.pdf" name="a.pdf" />\n\n/compact', images: [] })).toBe(false);
    expect(isFastSettleCommand({ text: '<persona-context kind="page" title="Synthetic">Body</persona-context>\n\n/compact', images: [] })).toBe(false);
    expect(isFastSettleCommand({ text: "/compact?full=1", images: [] })).toBe(false);
    expect(isFastSettleCommand({ text: "Check /compact docs", images: [] })).toBe(false);
    expect(isFastSettleCommand({ text: "/compact", images: [{ mime: "image/png", data: "AA==" }] })).toBe(false);

    // 1. resend-after-delivered: GET /ops/:id reports done -> says it was delivered and unread, 0 POST /messages
    const deliveredId = "11111111-1111-4111-8111-111111111111";
    degradePendingToUnconfirmed("m", "s", {
      id: deliveredId, text: "Already delivered", images: [], at: Date.now(), acceptedAt: Date.now(),
    });
    expect(outbox()["m/s"]).toMatchObject([
      { id: deliveredId, text: "Already delivered", state: "failed", inDoubt: true, checkFailed: true, unconfirmedEcho: true, newId: false },
    ]);
    const doneFetch = vi.fn().mockResolvedValueOnce(response({
      id: deliveredId, kind: "message", state: "done", target: { path: "/api/v1/sessions/m/s/messages" },
    }));
    vi.stubGlobal("fetch", doneFetch);
    const doneChecks: string[] = [];
    expect(await resendOutbox("m", "s", deliveredId, (r) => doneChecks.push(r))).toBe(false);
    expect(doneChecks).toEqual(["unread"]);
    expect(doneFetch).toHaveBeenCalledTimes(1);
    expect(String(doneFetch.mock.calls[0][0])).toContain(`/ops/${deliveredId}`);
    expect(outbox()["m/s"]).toMatchObject([{ id: deliveredId, state: "failed", inDoubt: true, delivered: true, unconfirmedEcho: true }]);

    // 2. pending receipt -> never re-posts silently; keeps bubble and reports unknown
    const pendingId = "22222222-2222-4222-8222-222222222222";
    degradePendingToUnconfirmed("m", "s", {
      id: pendingId, text: "Still pending on hub", images: [], at: Date.now(), acceptedAt: Date.now(),
    });
    const pendingFetch = vi.fn().mockResolvedValueOnce(response({
      id: pendingId, kind: "message", state: "pending", target: { path: "/api/v1/sessions/m/s/messages" },
    }));
    vi.stubGlobal("fetch", pendingFetch);
    const pendingChecks: string[] = [];
    expect(await resendOutbox("m", "s", pendingId, (r) => pendingChecks.push(r))).toBe(false);
    expect(pendingChecks).toEqual(["unknown"]);
    expect(pendingFetch).toHaveBeenCalledTimes(1);
    expect(outbox()["m/s"].find((e) => e.id === pendingId)).toMatchObject({ state: "failed", inDoubt: true, checkFailed: true });

    // 3. confirmed failed receipt -> re-posts under a fresh UUID
    const failedId = "33333333-3333-4333-8333-333333333333";
    degradePendingToUnconfirmed("m", "s", {
      id: failedId, text: "Confirmed not applied", images: [], at: Date.now(), acceptedAt: Date.now(),
    });
    const failedFetch = vi.fn()
      .mockResolvedValueOnce(response({
        id: failedId, kind: "message", state: "failed", target: { path: "/api/v1/sessions/m/s/messages" },
      }))
      .mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", failedFetch);
    expect(await resendOutbox("m", "s", failedId)).toBe(true);
    expect(failedFetch).toHaveBeenCalledTimes(2);
    const body = JSON.parse(failedFetch.mock.calls[1][1].body);
    expect(body.client_msg_id).not.toBe(failedId);
    expect(body.text).toBe("Confirmed not applied");

    // 4. explicit missing recent UUID receipt (404 not_found) -> posts once
    const missingId = "44444444-4444-4444-8444-444444444444";
    degradePendingToUnconfirmed("m", "s", {
      id: missingId, text: "Missing recent op", images: [], at: Date.now(), acceptedAt: Date.now(),
    });
    const missingFetch = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ code: "not_found", error: "no such operation" }), {
        status: 404, headers: { "Content-Type": "application/json" },
      }))
      .mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", missingFetch);
    expect(await resendOutbox("m", "s", missingId)).toBe(true);
    expect(missingFetch).toHaveBeenCalledTimes(2);
    expect(JSON.parse(missingFetch.mock.calls[1][1].body).text).toBe("Missing recent op");
  });

  it("uses neutral waiting-echo copy without presetting checkFailed when a delivered message degrades while working", () => {
    const id = "55555555-5555-4555-8555-555555555555";
    getState().sessions = {
      m: [{ machine_id: "m", session_id: "s", title: "Main", cwd: "/code", state: "working", status: "working" } as import("./types").Session],
    };
    try {
      const flight = beginMessageSend("m", "s", id, "Working delivered message");
      flight.finish("delivered");
      degradePendingToUnconfirmed("m", "s", {
        id, text: "Working delivered message", images: [], at: Date.now(), acceptedAt: Date.now(),
      });
      expect(outbox()["m/s"]).toMatchObject([{
        id,
        state: "failed",
        inDoubt: true,
        checkFailed: undefined,
        unconfirmedEcho: true,
        newId: false,
        error: t("lib-outbox.delivered_waiting_echo"),
      }]);
    } finally {
      getState().sessions = {};
    }
  });

  it("merges a degraded pending send into the richer stored record instead of replacing it", () => {
    const id = "merge-pending";
    outbox()["m/s"] = [entry({
      id,
      text: "Original words",
      state: "sent",
      at: 5_000,
      acceptedAt: 5_500,
      launcher: "old-launcher",
      model: "old-model",
      code: "peer_held",
      relay: "plugin_outdated",
      inboxItemId: "inbox-42",
      lostImages: true,
      dialogMachine: "m",
      dialogSession: "s",
    })];

    degradePendingToUnconfirmed("m", "s", {
      id,
      text: "Original words",
      images: [],
      at: 5_000,
      acceptedAt: 5_500,
      launcher: "send-time-launcher",
      model: "send-time-model",
      editGroupId: "group-7",
      reuseImagesFromItemId: "source-9",
      afterRewind: true,
    });

    expect(outbox()["m/s"]).toHaveLength(1);
    expect(outbox()["m/s"][0]).toMatchObject({
      id,
      state: "failed",
      inDoubt: true,
      unconfirmedEcho: true,
      acceptedAt: 5_500,
      launcher: "send-time-launcher",
      model: "send-time-model",
      editGroupId: "group-7",
      reuseImagesFromItemId: "source-9",
      afterRewind: true,
      code: "peer_held",
      relay: "plugin_outdated",
      inboxItemId: "inbox-42",
      dialogMachine: "m",
      dialogSession: "s",
      lostImages: true,
      images: [],
    });
  });

  it("keeps an accepted operation unconfirmed without restarting the transcript grace period", async () => {
    const now = Date.now();
    const id = "77777777-7777-4777-8777-777777777777";
    degradePendingToUnconfirmed("m", "s", {
      id, text: "Applied once", images: [], at: now - 2_000, acceptedAt: now - 1_000,
    });
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(response({
      id, kind: "message", state: "done", target: { path: "/api/v1/sessions/m/s/messages" },
    })));

    expect(await checkOutbox("m", "s", id)).toBe("unread");
    expect(outbox()["m/s"].find((e) => e.id === id)).toMatchObject({
      state: "failed", acceptedAt: now - 1_000, delivered: true, inDoubt: true, unconfirmedEcho: true,
    });
    expect(JSON.parse(store.get(`outbox-msg:m/s/${id}`)!).acceptedAt).toBe(now - 1_000);

    const clock = vi.spyOn(Date, "now").mockReturnValue(now + SENT_GRACE_MS + 1_000);
    try {
      settleOutbox("m", "s", []);
      expect(outbox()["m/s"].find((e) => e.id === id)).toMatchObject({ state: "failed", delivered: true });
    } finally {
      clock.mockRestore();
    }
  });

  it("retryOutboxEntry rejects a recovered entry whose images were lost instead of posting without them", async () => {
    const id = "lost-images-retry";
    outbox()["m/s"] = [entry({ id, text: "Bring the screenshot", state: "failed", newId: true, lostImages: true })];
    const fetcher = vi.fn();
    vi.stubGlobal("fetch", fetcher);

    const result = retryOutboxEntry("m", "s", id);
    expect(result.id).toBe(id);
    expect(await result.sent).toBe(false);
    expect(fetcher).not.toHaveBeenCalled();
    expect(outbox()["m/s"].find((e) => e.id === id)).toMatchObject({ state: "failed", lostImages: true, images: [] });
  });

  it("keeps lostImages and the original image count across flushes and another reload", async () => {
    const now = Date.now();
    const id = "lost-count-across-reloads";
    const at = now - SENT_GRACE_MS - 1_000;
    keepOutgoing("m/s", {
      id, text: "/compact", images: [{ mime: "image/png", data: "AAAA" }], at, acceptedAt: at, state: "sent",
    });

    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", lostImages: true, images: [] });
    expect(JSON.parse(store.get(`outbox-msg:m/s/${id}`)!).images).toBe(1);

    // A preservation flush before hydration must not rewrite the count to zero or drop the marker.
    keepOutgoing("m/s", outbox()["m/s"][0]);
    expect(JSON.parse(store.get(`outbox-msg:m/s/${id}`)!)).toMatchObject({ images: 1, lostImages: true });

    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", lostImages: true, images: [] });
    expect(await retryOutboxEntry("m", "s", id).sent).toBe(false);
  });

  it("refuses resendOutbox without sending when reload dropped attached images (lostImages=true)", async () => {
    const now = 10_000_000_000;
    const clock = vi.spyOn(Date, "now").mockReturnValue(now);
    const fetcher = vi.fn();
    vi.stubGlobal("fetch", fetcher);
    try {
      const id = "66666666-6666-4666-8666-666666666666";
      keepOutgoing("m/s", {
        id,
        text: "Check attached screenshot",
        images: [{ mime: "image/png", data: "AAAA" }],
        at: now - SENT_GRACE_MS - 1_000,
        acceptedAt: now - SENT_GRACE_MS - 1_000,
        state: "sent",
      });
      reload();
      restoreOutbox("m", "s");
      expect(outbox()["m/s"]).toMatchObject([{
        id,
        state: "failed",
        inDoubt: true,
        unconfirmedEcho: true,
        lostImages: true,
        images: [],
        error: t("lib-outbox.not_confirmed_images"),
      }]);
      expect(await resendOutbox("m", "s", id)).toBe(false);
      expect(fetcher).not.toHaveBeenCalled();
    } finally {
      clock.mockRestore();
    }
  });

  it("expires abandoned failed entries past retention on restore while keeping fresh refusals retryable", async () => {
    const now = 10_000_000_000;
    const clock = vi.spyOn(Date, "now").mockReturnValue(now);
    try {
      keepOutgoing("m/s", entry({ id: "stale", text: "Old failure", at: now - FAILED_RETENTION_MS, state: "failed", error: "refused", newId: true }));
      keepFailed("m", "s", { id: "fresh", text: "Fresh refusal", images: [], at: now - 60_000 }, new ApiError(409, "refused", { error: "refused", delivered: "none" }));
      reload();
      restoreOutbox("m", "s");
      expect(outbox()["m/s"]).toEqual([expect.objectContaining({ id: "fresh", state: "failed", restored: true, newId: true })]);
      expect(store.has("outbox-msg:m/s/stale")).toBe(false);
      expect(store.has("outbox-msg:m/s/fresh")).toBe(true);
      const fetcher = vi.fn().mockResolvedValueOnce(response({ ok: true }));
      vi.stubGlobal("fetch", fetcher);
      expect(await retryOutbox("m", "s", "fresh")).toBe(true);
      expect(JSON.parse(fetcher.mock.calls[0][1].body).client_msg_id).not.toBe("fresh");
      expect(outbox()["m/s"].find((e) => e.text === "Fresh refusal")?.state).toBe("sent");
    } finally {
      clock.mockRestore();
    }
  });

  it("forgets stored failed words once settle passes retention", () => {
    const now = 10_000_000_000;
    const clock = vi.spyOn(Date, "now").mockReturnValue(now);
    try {
      keepFailed("m", "s", { id: "old-settle", text: "Old failure", images: [], at: now - FAILED_RETENTION_MS }, new ApiError(409, "refused", { error: "refused", delivered: "none" }));
      expect(store.has("outbox-msg:m/s/old-settle")).toBe(true);
      settleOutbox("m", "s", []);
      expect(outbox()["m/s"]).toBeUndefined();
      expect(store.size).toBe(0);
    } finally {
      clock.mockRestore();
    }
  });

  it("prunes failed entries before a conversation clear floor in memory and storage, keeping fresh refusals", async () => {
    const floor = Date.parse("2026-12-16T10:00:00Z");
    const refusal = () => new ApiError(409, "refused", { error: "refused", delivered: "none" });
    keepFailed("m", "s", { id: "before", text: "Before clear", images: [], at: floor - 60_000 }, refusal());
    keepFailed("m", "s", { id: "after", text: "After clear", images: [], at: floor + 60_000 }, refusal());
    notePendingHandoff("m", "s", "sending", "In flight", "inbox-item");
    keepOutgoing("m/s", entry({ id: "stored-before", text: "Stored before clear", at: floor - 1, state: "failed", error: "refused", newId: true }));
    expect(pruneOutboxBefore("m", "s", "2026-12-16T10:00:00Z")).toBe(2);
    expect(outbox()["m/s"].map((e) => e.id)).toEqual(["after", "sending"]);
    expect(store.has("outbox-msg:m/s/before")).toBe(false);
    expect(store.has("outbox-msg:m/s/stored-before")).toBe(false);
    expect(store.has("outbox-msg:m/s/after")).toBe(true);
    expect(store.has("outbox-msg:m/s/sending")).toBe(true);
    const fetcher = vi.fn().mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    expect(await retryOutbox("m", "s", "after")).toBe(true);
    expect(JSON.parse(fetcher.mock.calls[0][1].body).client_msg_id).not.toBe("after");
  });

  it("does not revive an echo settled before acceptance or overwrite another tab's cleanup", () => {
    keepOutgoing("m/s", entry({ id: "early", state: "sending" }));
    restoreOutbox("m", "s");
    settleOutbox("m", "s", [{ id: "early-copy", client_msg_id: "early", text: "copy", images: [] }]);
    acceptOutgoing("m/s", "early");
    expect(store.size).toBe(0);

    noteSent("m", "s", { text: "Accepted in this tab" });
    const accepted = outbox()["m/s"][0];
    forgetOutgoing("m/s", accepted.id); // another tab saw the transcript first
    keepFailed("m", "s", { id: "failed", text: "Another message", images: [], at: Date.now() }, new TypeError("Failed to fetch"));
    expect(store.has(`outbox-msg:m/s/${accepted.id}`)).toBe(false);
    expect(store.has("outbox-msg:m/s/failed")).toBe(true);
  });

  it("keeps sessions separate and restores prompts that must match by words", () => {
    const at = Date.now();
    keepOutgoing("m/other", entry({ id: "same", at, text: "Other conversation" }));
    keepOutgoing("m/s", entry({ id: "same", at, text: "This conversation" }));
    restoreOutbox("m", "s");
    settleOutbox("m", "s", [{ id: "session-copy", client_msg_id: "same", text: "This conversation", images: [] }]);
    expect(store.has("outbox-msg:m/other/same")).toBe(true);
    expect(store.has("outbox-msg:m/s/same")).toBe(false);

    noteSent("m", "s", { text: "Start a conversation" });
    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ state: "sent", wordsOnly: true }]);
    settleOutbox("m", "s", [{ id: "start-copy", client_msg_id: "hub-generated", text: "Start a conversation", images: [] }]);
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.size).toBe(1); // only the other conversation
  });

  it("restores the Inbox item identity until the handoff reaches the transcript", () => {
    const text = "Summarize the update.";
    const inboxItemId = "lark:example:42";
    noteSent("m", "s", { text, inboxItemId });

    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ state: "sent", text, inboxItemId }]);
    settleOutbox("m", "s", [{ id: "handoff-copy", client_msg_id: "hub-generated", text, images: [] }]);
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.size).toBe(0);
  });

  it("a restored uncertain send keeps its reason and Check, never a new id", () => {
    keepFailed("m", "s", { id: "a6", text: "到了吗", images: [], at: Date.now() }, new ApiError(502, "x", { delivered: "unknown" }));
    const reason = outbox()["m/s"][0].error;
    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "a6", error: reason, inDoubt: true, newId: false }]);
  });

  it("persists a real unknown failure as Check and its definite check result as Retry across reloads", async () => {
    const fetcher = vi.fn().mockResolvedValueOnce(response({ error: "lost answer", delivered: "unknown" }, 502));
    vi.stubGlobal("fetch", fetcher);
    expect(await sendToSession("m", "s", { text: "keep this uncertainty" })).toBe(false);
    const { id, at } = outbox()["m/s"][0], reason = outbox()["m/s"][0].error;
    const saved = () => JSON.parse(store.get(`outbox-msg:m/s/${id}`)!);
    expect(saved()).toMatchObject({ id, state: "failed", inDoubt: true, newId: false, error: reason });

    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", restored: true, inDoubt: true, newId: false, error: reason });

    const body = Buffer.from(JSON.stringify({ error: "会话已结束", delivered: "none" })).toString("base64");
    fetcher.mockResolvedValueOnce(response({ id, kind: "message", target: { path: "/api/v1/sessions/m/s/messages" }, state: "failed", result: { status: 400, body } }));
    expect(await checkOutbox("m", "s", id)).toBe("not_applied");
    expect(saved()).toMatchObject({ id, state: "failed", inDoubt: false, newId: true, error: "会话已结束" });
    const older = { id: "older-identical", text: "keep this uncertainty", images: [], ts: new Date(at - 60_000).toISOString() };
    settleOutbox("m", "s", [older]);
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", inDoubt: false, newId: true, error: "会话已结束" });
    expect(saved()).toMatchObject({ id, state: "failed", inDoubt: false, newId: true });

    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", restored: true, inDoubt: false, newId: true, error: "会话已结束" });
    settleOutbox("m", "s", [older]);
    expect(outbox()["m/s"][0]).toMatchObject({ id, state: "failed", restored: true, inDoubt: false, newId: true, error: "会话已结束" });
    expect(saved()).toMatchObject({ id, state: "failed", inDoubt: false, newId: true });
    fetcher.mockResolvedValueOnce(response({ ok: true }));
    expect(await retryOutbox("m", "s", id)).toBe(true);
    const retry = fetcher.mock.calls.at(-1)!;
    expect(retry[0]).toBe("/api/v1/sessions/m/s/messages");
    expect(JSON.parse(retry[1].body)).toMatchObject({ text: "keep this uncertainty", client_msg_id: expect.not.stringMatching(id) });
    expect(store.has(`outbox-msg:m/s/${id}`)).toBe(false);
    const retried = outbox()["m/s"][0];
    expect(retried).toMatchObject({ state: "sent", text: "keep this uncertainty" });
    expect(retried.id).not.toBe(id);
    const persisted = JSON.parse(store.get(`outbox-msg:m/s/${retried.id}`)!);
    expect(persisted).toMatchObject({ id: retried.id, state: "sent" });
    expect(persisted).not.toHaveProperty("newId");
    expect(persisted).not.toHaveProperty("inDoubt");
  });

  it("a restored same-id unconfirmed send still settles on a valid current echo", () => {
    const at = Date.now();
    keepOutgoing("m/s", entry({ id: "same-id-restored", text: "Continue", at, state: "sending" }));
    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"][0]).toMatchObject({ id: "same-id-restored", state: "failed", restored: true });
    expect(outbox()["m/s"][0].newId).not.toBe(true);
    settleOutbox("m", "s", [{ id: "equal-words", text: "Continue", images: [], ts: new Date(at + 1000).toISOString() }]);
    expect(outbox()["m/s"]).toHaveLength(1); // equal words are no proof that this one went
    settleOutbox("m", "s", [{ id: "current-copy", client_msg_id: "same-id-restored", text: "Continue", images: [], ts: new Date(at + 2000).toISOString() }]);
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.has("outbox-msg:m/s/same-id-restored")).toBe(false);
  });

  it("a message whose send timed out but went in shows as sent, not as failed to send again", () => {
    // The hub answered 502 delivered "unknown" after its 90 s (the node wrote the message after it stopped waiting).
    keepFailed("m", "s", { id: "a7", text: "前端页面上也有多次显示发送失败", images: [], at: Date.now() }, new ApiError(502, "x", { delivered: "unknown" }));
    expect(outbox()["m/s"]).toMatchObject([{ id: "a7", state: "failed", inDoubt: true }]);
    // Its line reaches the transcript a little later. Words alone could be typed at the computer: the hub's tie says whose.
    const line = { id: "line-9", text: "前端页面上也有多次显示发送失败", images: [], ts: new Date(Date.now() + 30_000).toISOString() };
    settleOutbox("m", "s", [line]);
    expect(outbox()["m/s"]).toMatchObject([{ id: "a7", state: "failed", inDoubt: true }]);
    settleOutbox("m", "s", [{ ...line, client_msg_id: "a7" }]);
    expect(outbox()["m/s"]).toBeUndefined();
  });

  it("a message still sending when the page closed comes back too", () => {
    keepOutgoing("m/s", { id: "a2", text: "发出去了吗", images: [], at: Date.now() });
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "a2", state: "failed", restored: true }]);
  });

  it("does not show twice when the transcript has it, by its id, or by its words once accepted", () => {
    keepOutgoing("m/s", { id: "a3", text: "第一条消息内容", images: [], at: 2000 });
    keepOutgoing("m/s", { id: "a4", text: "第二条消息内容", images: [], at: 2000, state: "sent", acceptedAt: 2000 });
    restoreOutbox("m", "s");
    settleOutbox("m", "s", [
      { id: "u1", client_msg_id: "a3", text: "第一条消息内容", images: [] },
      { id: "u2", text: "第二条消息内容", images: [], ts: new Date(3000).toISOString() },
    ]);
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.size).toBe(0);
  });

  it("keeps Clear and send available after a reload", async () => {
    const fetcher = vi.fn()
      .mockResolvedValueOnce(response({ code: "input_draft", error: "draft", clearable: "old terminal draft" }, 409))
      .mockResolvedValueOnce(response({ ok: true }));
    vi.stubGlobal("fetch", fetcher);
    expect(await sendToSession("m", "s", { text: "message from the web" })).toBe(false);
    const failed = outbox()["m/s"][0];
    expect(failed).toMatchObject({ state: "failed", clearable: "old terminal draft", newId: true });
    reload();
    restoreOutbox("m", "s");
    const restored = outbox()["m/s"][0];
    expect(await retryOutbox("m", "s", restored.id, restored.clearable)).toBe(true);
    const again = JSON.parse(fetcher.mock.calls[1][1].body);
    expect(again).toMatchObject({ text: "message from the web", clear_draft: "old terminal draft" });
    expect(again.client_msg_id).not.toBe(failed.id);
    expect(restored.clearable).toBe("old terminal draft");
  });

  it("forgets a deleted message", () => {
    keepFailed("m", "s", { id: "a5", text: "别发了", images: [], at: 1000 }, new TypeError("Failed to fetch"));
    discardOutbox("m", "s", "a5");
    expect(store.size).toBe(0);
  });

  it("puts a deleted message back where it was on Undo, kept for reloads again (#4626)", () => {
    keepFailed("m", "s", { id: "a6", text: "第一条", images: [], at: 1000 }, new TypeError("Failed to fetch"));
    keepFailed("m", "s", { id: "a7", text: "第二条", images: [], at: 2000 }, new TypeError("Failed to fetch"));
    const undo = discardOutbox("m", "s", "a6")!;
    expect(outbox()["m/s"].map((e) => e.id)).toEqual(["a7"]);
    expect(store.size).toBe(1);
    undo();
    expect(outbox()["m/s"].map((e) => e.id)).toEqual(["a6", "a7"]);
    expect(outbox()["m/s"][0]).toMatchObject({ state: "failed", text: "第一条" });
    expect(store.size).toBe(2);
    undo(); // there already: no second copy
    expect(outbox()["m/s"]).toHaveLength(2);
    expect(discardOutbox("m", "s", "gone")).toBeUndefined();
  });

  it("keeps attached images in memory across same-tab navigation without persisting image bytes to localStorage", () => {
    const imgs = [
      { mime: "image/jpeg", data: "AAAA" },
      { mime: "image/png", data: "BBBB" },
    ];
    const at = Date.now();
    restoreOutbox("m", "s");
    keepOutgoing("m/s", { id: "img-msg", text: "Check these two screenshots", images: imgs, at });
    acceptOutgoing("m/s", "img-msg", at);
    const saved = JSON.parse(store.get("outbox-msg:m/s/img-msg")!);
    expect(saved.images).toBe(2);
    expect(store.get("outbox-msg:m/s/img-msg")).not.toContain("AAAA");
    expect(store.get("outbox-msg:m/s/img-msg")).not.toContain("BBBB");

    // Client-side switch away and back (same tab: in-memory images survive).
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "img-msg", text: "Check these two screenshots", state: "sent", images: imgs }]);

    // Once settled by the transcript echo, both localStorage and in-memory images are cleaned up.
    settleOutbox("m", "s", [{ id: "echo-1", client_msg_id: "img-msg", text: "Check these two screenshots", images: [] }]);
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.size).toBe(0);

    // After a full page reload (in-memory cleared), an unconfirmed message with images still reports lost images.
    keepOutgoing("m/s", { id: "img-reload", text: "Lost after reload", images: imgs, at, state: "sending" });
    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "img-reload", images: [], state: "failed", restored: true, error: t("lib-outbox.not_confirmed_images") }]);
  });

  it("preserves image-only metadata so its pictures can be restored after a full reload", () => {
    const imgs = [{ mime: "image/jpeg", data: "CCCC" }];
    const at = Date.now();
    restoreOutbox("m", "s");
    keepOutgoing("m/s", { id: "img-only", text: "", images: imgs, at });
    acceptOutgoing("m/s", "img-only", at);
    expect(store.size).toBe(1);
    expect(JSON.parse(store.get("outbox-msg:m/s/img-only")!).images).toBe(1);

    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "img-only", text: "", state: "sent", images: imgs }]);

    settleOutbox("m", "s", [{ id: "echo-only", client_msg_id: "img-only", text: "", images: [{}] }]);
    expect(outbox()["m/s"]).toBeUndefined();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toBeUndefined();
  });
  it("clears private in-memory images on logout but restores the kept text after pairing again", () => {
    setPairedToken("test");
    keepFailed("m", "s", { id: "private-image", text: "recover my words", images: [{ mime: "image/png", data: "SECRET" }], at: Date.now() }, new TypeError("offline"));
    restoreOutbox("m", "s"); // this page already visited the conversation before logout
    setToken("");
    delete outbox()["m/s"]; // store.reset() does this in the app
    expect(store.has("outbox-msg:m/s/private-image")).toBe(true);

    setPairedToken("test");
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id: "private-image", text: "recover my words", images: [], lostImages: true, state: "failed", restored: true }]);
  });

  it("keeps the original operation recoverable when an in-flight send retires on logout", async () => {
    setPairedToken("test");
    let resolve!: (v: unknown) => void;
    vi.stubGlobal("fetch", vi.fn().mockReturnValueOnce(new Promise((r) => { resolve = r; })));
    const sent = sendToSession("m", "s", { text: "do not duplicate" });
    const id = outbox()["m/s"][0].id;
    setToken("");
    delete outbox()["m/s"];
    resolve(response({ error: "signed out", delivered: "none" }, 409));
    expect(await sent).toBe(false);
    expect(outbox()["m/s"]).toBeUndefined();
    expect(JSON.parse(store.get(`outbox-msg:m/s/${id}`)!)).toMatchObject({ state: "sending" });

    setPairedToken("test");
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ id, state: "failed" }]);
  });

  it.each([
    { label: "302 redirect", reply: () => new Response(null, { status: 302 }) },
    { label: "511 HTML auth refusal", reply: () => new Response("<html>sign in</html>", { status: 511, headers: { "Content-Type": "text/html" } }) },
  ])("recovers plain text to draft without persisting a red failed outbox bubble on edge auth $label", async ({ reply }) => {
    setPairedToken("test");
    vi.mocked(reloadForSignIn).mockClear();
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(reply()));
    const ok = await sendToSession("m", "s", { text: "check status after login" });
    expect(ok).toBe(false);
    expect(reloadForSignIn).toHaveBeenCalledOnce();
    expect(toast).toHaveBeenCalledWith(t("lib-api.edge_auth_expired"), "error");
    expect(outbox()["m/s"] ?? []).toEqual([]);
    expect([...store.keys()].filter((k) => k.startsWith("outbox-msg:m/s/"))).toEqual([]);
    expect(store.get("draft:m/s")).toBe("check status after login");

    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toBeUndefined();
    expect(store.get("draft:m/s")).toBe("check status after login");
  });

  it.each([
    { label: "302 redirect", reply: () => new Response(null, { status: 302 }) },
    { label: "511 HTML auth refusal", reply: () => new Response("<html>sign in</html>", { status: 511, headers: { "Content-Type": "text/html" } }) },
  ])("preserves an existing failed bubble when retryOutbox hits edge auth $label", async ({ reply }) => {
    setPairedToken("test");
    keepFailed(
      "m",
      "s",
      { id: "prior-failed", text: "Long failed message that must not vanish on retry", images: [], at: Date.now() },
      new ApiError(409, "input draft present", { code: "input_draft", clearable: "stale input", delivered: "none" }),
    );
    const before = outbox()["m/s"]?.[0];
    expect(before).toMatchObject({ id: "prior-failed", state: "failed", clearable: "stale input", newId: true });

    vi.mocked(reloadForSignIn).mockClear();
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(reply()));
    const ok = await retryOutbox("m", "s", "prior-failed", "stale input");
    expect(ok).toBe(false);
    expect(reloadForSignIn).toHaveBeenCalledOnce();
    expect(toast).toHaveBeenCalledWith(t("lib-api.edge_auth_expired"), "error");
    const after = outbox()["m/s"]?.[0];
    expect(after).toMatchObject({
      text: "Long failed message that must not vanish on retry",
      state: "failed",
      code: "input_draft",
      clearable: "stale input",
    });

    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([
      {
        text: "Long failed message that must not vanish on retry",
        state: "failed",
        code: "input_draft",
        clearable: "stale input",
      },
    ]);
  });

  it("keeps a structured handoff retryable across reload instead of dropping context on edge auth", async () => {
    setPairedToken("test");
    vi.mocked(reloadForSignIn).mockClear();
    vi.stubGlobal("fetch", vi.fn().mockResolvedValueOnce(new Response(null, { status: 302 })));
    const payload = '<persona-context kind="inbox" title="Quarterly review">Detailed notes</persona-context>\n\nSummarize the key blockers';
    const ok = await sendToSession("m", "s", { text: payload });
    expect(ok).toBe(false);
    expect(reloadForSignIn).toHaveBeenCalledOnce();
    expect(outbox()["m/s"]).toMatchObject([{ text: payload, state: "failed", code: "edge_auth_required", newId: false }]);
    expect(store.get("draft:m/s")).toBeUndefined();

    reload();
    restoreOutbox("m", "s");
    expect(outbox()["m/s"]).toMatchObject([{ text: payload, state: "failed", code: "edge_auth_required" }]);
  });

  it("recovers plain text to draft and drops pre-saved outgoing entry when keepFailed receives edge_auth_required", () => {
    const key = "m/s";
    keepOutgoing(key, { id: "edge-1", text: "draft words", images: [], at: Date.now(), state: "sending" });
    expect(store.has("outbox-msg:m/s/edge-1")).toBe(true);

    keepFailed("m", "s", { id: "edge-1", text: "draft words", images: [], at: Date.now() }, new ApiError(302, t("lib-api.edge_auth_expired"), { code: "edge_auth_required", reloading: true }, false));
    expect(outbox()[key] ?? []).toEqual([]);
    expect(store.has("outbox-msg:m/s/edge-1")).toBe(false);
    expect(store.get("draft:m/s")).toBe("draft words");
  });

  it("classifies plain vs structured payloads consistently in canRecoverEdgeAuthToDraft", () => {
    expect(canRecoverEdgeAuthToDraft({ text: "plain words", images: [] })).toBe(true);
    expect(canRecoverEdgeAuthToDraft({ text: "   ", images: [] })).toBe(false);
    expect(canRecoverEdgeAuthToDraft({ text: "with image", images: [{ mime: "image/png", data: "AA==" }] })).toBe(false);
    expect(canRecoverEdgeAuthToDraft({ text: '<persona-context kind="page">body</persona-context>\n\nask', images: [] })).toBe(false);
    expect(canRecoverEdgeAuthToDraft({ text: '<persona-file path="/tmp/a.pdf" name="a.pdf" />\n\nask', images: [] })).toBe(false);
    expect(canRecoverEdgeAuthToDraft({ text: "> Original quoted passage\n\nReply to it", images: [] })).toBe(false);
    expect(canRecoverEdgeAuthToDraft({ text: "Comment without a leading quote block", images: [], quote: true })).toBe(false);
    expect(canRecoverEdgeAuthToDraft({ text: "edited prompt", images: [], reuseImagesFromItemId: "item-1" })).toBe(false);
    expect(canRecoverEdgeAuthToDraft({ text: "edited prompt", images: [], editGroupId: "grp-1" })).toBe(false);
    expect(canRecoverEdgeAuthToDraft({ text: "rewound prompt", images: [], afterRewind: true })).toBe(false);
  });

  it("skips corrupt or null localStorage entries instead of aborting restoreOutbox and pruneOutboxBefore", () => {
    const now = Date.now();
    store.set("outbox-msg:m/s/corrupt-json", "{broken");
    store.set("outbox-msg:m/s/null-entry", "null");
    store.set("outbox-msg:m/s/valid-sent", JSON.stringify({ id: "valid-sent", text: "still recoverable", at: now, state: "sent", acceptedAt: now }));
    store.set("outbox-msg:m/s/old-failed", JSON.stringify({ id: "old-failed", text: "expired before clear", at: now - 10_000, state: "failed" }));

    restoreOutbox("m", "s");
    expect(outbox()["m/s"]?.map((e) => e.id)).toEqual(["old-failed", "valid-sent"]);

    reload();
    store.set("outbox-msg:m/s/corrupt-json", "{broken");
    store.set("outbox-msg:m/s/null-entry", "null");
    store.set("outbox-msg:m/s/old-failed", JSON.stringify({ id: "old-failed", text: "expired before clear", at: now - 10_000, state: "failed" }));
    expect(pruneOutboxBefore("m", "s", now)).toBe(1);
    expect(store.has("outbox-msg:m/s/old-failed")).toBe(false);
  });
});

describe("inSendOrder", () => {
  it("stops waiting for a POST that hung", async () => {
    vi.useFakeTimers();
    try {
      void inSendOrder("hung", () => new Promise(() => {}));
      const next = vi.fn(async () => {});
      void inSendOrder("hung", next);
      await vi.advanceTimersByTimeAsync(5 * 60_000);
      expect(next).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(60_000);
      expect(next).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("runs a conversation's sends one at a time, past a failure", async () => {
    let fail!: (e: Error) => void;
    const first = inSendOrder("k", () => new Promise((_, reject) => (fail = reject)));
    const second = vi.fn(async () => "two");
    const after = inSendOrder("k", second);
    await Promise.resolve();
    expect(second).not.toHaveBeenCalled();
    fail(new Error("no"));
    await expect(first).rejects.toThrow("no");
    await expect(after).resolves.toBe("two");
  });
});
