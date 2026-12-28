// Just me while a meeting records in this browser (docs/web/web.md "Meetings", Just me): the question goes to the hub
// with its id and text, where it went is kept, a failure is asked again under a new id, another meeting starts the list
// again; and the answer is the assistant's texts after the message, up to the next user text, as the phone reads it.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item } from "../../../lib/types";

const item = (seq: number, role: Item["role"], text: string, extra: Partial<Item> = {}): Item => ({ id: `i${seq}`, seq, role, kind: "text", text, ...extra });

beforeEach(() => vi.resetModules());
afterEach(() => vi.unstubAllGlobals());

describe("Just me", () => {
  it("sends a question with a v4 ID when randomUUID is unavailable", async () => {
    const browserCrypto = globalThis.crypto;
    vi.stubGlobal("crypto", { getRandomValues: browserCrypto.getRandomValues.bind(browserCrypto) });
    const j = await import("./just-me");
    const post = vi.fn(async () => ({}));
    j.setJustMeDeps({ post });
    await j.askJustMe("rec-1", "Did we agree on the date?");
    const [ask] = j.justMeAsks();
    expect(ask.id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
    expect(post).toHaveBeenCalledWith("rec-1", { id: ask.id, text: ask.text, accept_direct: true });
    expect(ask).toMatchObject({ state: "sent", mode: "main_chat", clientMsgId: `just-me-${ask.id}` });
  });

  it("sends the question with accept_direct and keeps where it went", async () => {
    const j = await import("./just-me");
    const post = vi.fn(async () => ({ conversation: { machine_id: "m1", session_id: "s1" }, client_msg_id: "just-me-q1" }));
    j.setJustMeDeps({ post, uuid: () => "q1" });
    await j.askJustMe("rec-1", "  Did we agree on the date?  ");
    expect(post).toHaveBeenCalledWith("rec-1", { id: "q1", text: "Did we agree on the date?", accept_direct: true });
    expect(j.justMeAsks()).toEqual([{ id: "q1", text: "Did we agree on the date?", state: "sent", mode: "main_chat", conversation: { machine_id: "m1", session_id: "s1" }, clientMsgId: "just-me-q1" }]);
    await j.askJustMe("rec-1", "   ");
    expect(post).toHaveBeenCalledTimes(1);
  });

  it("reads immediate direct answer from private_ask and preserves main_chat coordinates during sync", async () => {
    const j = await import("./just-me");
    let n = 0;
    const post = vi.fn(async (_rec: string, body: Record<string, unknown>) => {
      if (body.text === "Direct Q") {
        return {
          mode: "direct",
          private_ask: {
            id: String(body.id),
            question: "Direct Q",
            mode: "direct",
            state: "answered",
            answer: "Fast direct answer",
            model: "fast-model",
            asked_at: "2026-12-24T10:00:00Z",
          },
        };
      }
      return {
        mode: "main_chat",
        conversation: { machine_id: "m1", session_id: "s-main" },
        client_msg_id: "just-me-q2",
      };
    });
    j.setJustMeDeps({ post, uuid: () => `q${++n}` });

    await j.askJustMe("rec-1", "Direct Q");
    expect(j.justMeAsks()[0]).toMatchObject({
      id: "q1",
      mode: "direct",
      state: "answered",
      answer: "Fast direct answer",
      model: "fast-model",
    });

    await j.askJustMe("rec-1", "Main chat Q");
    // Simulate a hub live sync whose record has mode="main_chat" (and even omits conversation).
    j.syncDirectPrivateAsks("rec-1", [
      { id: "q1", question: "Direct Q", mode: "direct", state: "answered", answer: "Fast direct answer", model: "fast-model", asked_at: "2026-12-24T10:00:00Z" },
      { id: "q2", question: "Main chat Q", mode: "main_chat", state: "answered", asked_at: "2026-12-24T10:01:00Z" },
    ]);
    expect(j.justMeAsks()[1]).toMatchObject({
      id: "q2",
      mode: "main_chat",
      state: "sent",
      conversation: { machine_id: "m1", session_id: "s-main" },
      clientMsgId: "just-me-q2",
    });
  });

  it("asks a failed question again under a new id", async () => {
    const j = await import("./just-me");
    let n = 0;
    const post = vi.fn(async () => ({ conversation: { machine_id: "m1", session_id: "s1" } }));
    post.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    j.setJustMeDeps({ post, uuid: () => `q${++n}` });
    await j.askJustMe("rec-1", "Who owns the release?");
    expect(j.justMeAsks()[0].state).toBe("failed");
    await j.retryJustMe("q1");
    expect(j.justMeAsks()).toMatchObject([{ id: "q2", state: "sent", mode: "main_chat", clientMsgId: "just-me-q2" }]);
    expect(post.mock.calls.map((c) => (c as unknown[])[1])).toEqual([
      { id: "q1", text: "Who owns the release?", accept_direct: true },
      { id: "q2", text: "Who owns the release?", accept_direct: true },
    ]);
  });

  it("starts again for another meeting", async () => {
    const j = await import("./just-me");
    let n = 0;
    j.setJustMeDeps({ post: async () => ({}), uuid: () => `q${++n}` });
    await j.askJustMe("rec-1", "one");
    await j.askJustMe("rec-2", "two");
    expect(j.justMeAsks().map((a) => a.text)).toEqual(["two"]);
    expect(j.justMeRecording()).toBe("rec-2");
  });

  it("keeps the answer shown once the main chat's newest turns move past its question", async () => {
    const { keptAnswer } = await import("./LiveAsk");
    expect(keptAnswer({ text: "Bo owns it." }, null)).toEqual({ text: "Bo owns it." });
    expect(keptAnswer({ text: "Bo owns it." }, { text: null })).toEqual({ text: "Bo owns it." });
    expect(keptAnswer({ text: "Bo" }, { text: "Bo owns it." })).toEqual({ text: "Bo owns it." });
    expect(keptAnswer(null, { text: null })).toEqual({ text: null });
    expect(keptAnswer(null, null)).toBeNull();
  });

  it("reads the answer after the message, up to the next user text", async () => {
    const { justMeAnswer } = await import("./just-me");
    const items = [
      item(1, "user", "earlier"),
      item(2, "assistant", "earlier answer"),
      item(3, "user", "context + question", { client_msg_id: "JUST-ME-q1" }),
      item(4, "assistant", "Thinking out loud", { narration: true }),
      item(5, "assistant", "", { kind: "tool_use" }),
      item(6, "assistant", "Bo owns it."),
      item(7, "assistant", "Ask for a draft."),
      item(8, "user", "a task's notice", { injected: { kind: "task" } as Item["injected"] }),
      item(9, "assistant", "not this answer"),
    ];
    expect(justMeAnswer(items, "just-me-q1")).toEqual({ text: "Bo owns it.\n\nAsk for a draft." });
    expect(justMeAnswer(items.slice(0, 4), "just-me-q1")).toEqual({ text: null });
    expect(justMeAnswer(items, "just-me-other")).toBeNull();
  });

  it("does not let a late pending HTTP response, late HTTP failure, or stale sync regress an answered direct ask", async () => {
    const j = await import("./just-me");
    let resolvePost!: (v: unknown) => void;
    let rejectPost2!: (e: unknown) => void;
    let n = 0;
    const post = vi.fn()
      .mockImplementationOnce(() => new Promise((res) => { resolvePost = res; }))
      .mockImplementationOnce(() => new Promise((_res, rej) => { rejectPost2 = rej; }));
    j.setJustMeDeps({ post, uuid: () => `q${++n}` });

    const p1 = j.askJustMe("rec-1", "What is SLA?");
    // WebSocket sync delivers the direct answer before the POST response returns.
    j.syncDirectPrivateAsks("rec-1", [
      { id: "q1", question: "What is SLA?", mode: "direct", state: "answered", answer: "99.95% uptime", model: "fast-model", asked_at: "2026-12-24T10:00:00Z" },
    ]);
    expect(j.justMeAsks()[0]).toMatchObject({ id: "q1", state: "answered", answer: "99.95% uptime" });

    // Late POST response arrives with state "pending" (initial accepted snapshot); must not revert to "sent".
    resolvePost({ mode: "direct", private_ask: { id: "q1", question: "What is SLA?", mode: "direct", state: "pending", asked_at: "2026-12-24T10:00:00Z" } });
    await p1;
    expect(j.justMeAsks()[0]).toMatchObject({ id: "q1", state: "answered", answer: "99.95% uptime", model: "fast-model" });

    // Stale sync snapshot arrives with state "pending" and no answer; must not lose the answer.
    j.syncDirectPrivateAsks("rec-1", [
      { id: "q1", question: "What is SLA?", mode: "direct", state: "pending", asked_at: "2026-12-24T10:00:00Z" },
    ]);
    expect(j.justMeAsks()[0]).toMatchObject({ id: "q1", state: "answered", answer: "99.95% uptime", model: "fast-model" });

    // Second ask: WS delivers answer, then HTTP connection drops; must remain answered.
    const p2 = j.askJustMe("rec-1", "Who is on call?");
    j.syncDirectPrivateAsks("rec-1", [
      { id: "q1", question: "What is SLA?", mode: "direct", state: "answered", answer: "99.95% uptime", model: "fast-model", asked_at: "2026-12-24T10:00:00Z" },
      { id: "q2", question: "Who is on call?", mode: "direct", state: "answered", answer: "Alice", model: "fast-model", asked_at: "2026-12-24T10:01:00Z" },
    ]);
    rejectPost2(new TypeError("Failed to fetch"));
    await p2;
    expect(j.justMeAsks().find((a) => a.id === "q2")).toMatchObject({ id: "q2", state: "answered", answer: "Alice" });
  });

  it("enforces monotone reconciliation and recording-epoch fencing across bounded seeded interleavings", async () => {
    const { runMbtAsync } = await import("../../../test/mbt-engine");
    const j = await import("./just-me");

    type Deferred = { promise: Promise<unknown>; resolve: (v: unknown) => void; reject: (e: unknown) => void };
    const mkDeferred = (): Deferred => {
      let resolve!: (v: unknown) => void;
      let reject!: (e: unknown) => void;
      const promise = new Promise<unknown>((res, rej) => { resolve = res; reject = rej; });
      return { promise, resolve, reject };
    };

    type RefAsk = { id: string; text: string; state: "sending" | "sent" | "answered" | "failed"; answer?: string; error?: string };
    type PendingPost = { reqId: number; rec: string; gen: number; askId: string; text: string; deferred: Deferred; done: Promise<void> };
    type PostOutcome = "direct_pending" | "direct_answered" | "direct_failed" | "error" | "not_found";
    type SyncState = "pending" | "answered" | "failed";

    type Action =
      | { kind: "ask"; rec: "rec-a" | "rec-b"; text: string }
      | { kind: "retry"; askId: string }
      | { kind: "sync"; rec: "rec-a" | "rec-b"; targetId: string; state: SyncState }
      | { kind: "settle"; reqId: number; outcome: PostOutcome };

    interface ModelState {
      rec: string;
      gen: number;
      nextUuid: number;
      nextReqId: number;
      asks: RefAsk[];
      pending: PendingPost[];
    }

    const cov = {
      postPendingAfterWsAnswered: 0,
      postErrorAfterWsAnswered: 0,
      post404AfterWsAnswered: 0,
      staleSyncPendingAfterAnswered: 0,
      staleSyncPendingAfterFailed: 0,
      wsAnswerRecoveredAfterHttpError: 0,
      staleRecordingPostDropped: 0,
      retriedFailedAsk: 0,
    };

    const mergeDirect = (existing: RefAsk | undefined, incoming: { state: "sent" | "answered" | "failed"; answer?: string; error?: string }, id: string, text: string): RefAsk => {
      if (existing?.state === "answered") {
        return { id, text, state: "answered", answer: incoming.answer || existing.answer };
      }
      if (existing?.state === "failed" && incoming.state === "sent") {
        return { id, text, state: "failed", ...(existing.error ? { error: existing.error } : {}) };
      }
      if (incoming.state === "answered") return { id, text, state: "answered", ...(incoming.answer ? { answer: incoming.answer } : {}) };
      if (incoming.state === "failed") return { id, text, state: "failed", ...(incoming.error ? { error: incoming.error } : {}) };
      return { id, text, state: "sent" };
    };

    const runSeed = async (seed: number, steps: number) => {
      const rawCalls: Array<{ rec: string; id: string; deferred: Deferred }> = [];
      let nextId = 0;

      const model: import("../../../test/mbt-engine").AsyncMbtModel<ModelState, Action, { rec: string; asks: RefAsk[]; extraCalls: number }> = {
        name: "just-me-reconcile",
        initial() {
          rawCalls.length = 0;
          nextId = 0;
          j.setJustMeDeps({
            uuid: () => `q${++nextId}`,
            post: (recording, body) => {
              const deferred = mkDeferred();
              rawCalls.push({ rec: recording, id: String(body.id), deferred });
              return deferred.promise as Promise<import("./just-me").JustMeResponse>;
            },
          });
          // Start cleanly on a sentinel recording then switch on first action.
          j.syncDirectPrivateAsks(`init-${seed}`, []);
          return {
            rec: `init-${seed}`,
            gen: 1,
            nextUuid: 0,
            nextReqId: 1,
            asks: [],
            pending: [],
          };
        },
        actions(s, rng) {
          const list: Action[] = [];
          const recs: readonly ("rec-a" | "rec-b")[] = ["rec-a", "rec-b"];
          if (s.asks.length < 4) {
            list.push({ kind: "ask", rec: rng.pick(recs), text: `Q-${s.nextReqId}` });
          }
          for (const a of s.asks) {
            if (a.state === "failed") list.push({ kind: "retry", askId: a.id });
            list.push({ kind: "sync", rec: s.rec === "rec-b" ? "rec-b" : "rec-a", targetId: a.id, state: rng.pick(["pending", "answered", "failed"] as const) });
          }
          if (s.pending.length > 0 && rng.bool(0.35)) {
            list.push({ kind: "ask", rec: s.rec === "rec-a" ? "rec-b" : "rec-a", text: `Switch-${s.nextReqId}` });
          }
          for (const req of s.pending) {
            list.push({ kind: "settle", reqId: req.reqId, outcome: rng.pick(["direct_pending", "direct_answered", "direct_failed", "error", "not_found"] as const) });
          }
          return list;
        },
        async step(prev, action) {
          const s: ModelState = {
            rec: prev.rec,
            gen: prev.gen,
            nextUuid: prev.nextUuid,
            nextReqId: prev.nextReqId,
            asks: prev.asks.map((a) => ({ ...a })),
            pending: [...prev.pending],
          };

          if (action.kind === "ask") {
            if (action.rec !== s.rec) {
              s.rec = action.rec;
              s.gen++;
              s.asks = [];
            }
            const id = `q${++s.nextUuid}`;
            s.asks.push({ id, text: action.text, state: "sending" });
            const done = j.askJustMe(action.rec, action.text);
            const raw = rawCalls.shift();
            if (!raw || raw.rec !== action.rec || raw.id !== id) throw new Error(`unexpected post call for ${id}`);
            s.pending.push({ reqId: s.nextReqId++, rec: action.rec, gen: s.gen, askId: id, text: action.text, deferred: raw.deferred, done });
          } else if (action.kind === "retry") {
            const idx = s.asks.findIndex((a) => a.id === action.askId && a.state === "failed");
            if (idx !== -1) {
              cov.retriedFailedAsk++;
              const old = s.asks[idx]!;
              const id = `q${++s.nextUuid}`;
              s.asks[idx] = { id, text: old.text, state: "sending" };
              const done = j.retryJustMe(action.askId);
              const raw = rawCalls.shift();
              if (!raw || raw.id !== id) throw new Error(`unexpected retry call for ${id}`);
              s.pending.push({ reqId: s.nextReqId++, rec: s.rec, gen: s.gen, askId: id, text: old.text, deferred: raw.deferred, done });
            }
          } else if (action.kind === "sync") {
            if (action.rec !== s.rec) {
              s.rec = action.rec;
              s.gen++;
              s.asks = [];
            }
            const existing = s.asks.find((a) => a.id === action.targetId);
            if (existing) {
              if (existing.state === "answered" && action.state === "pending") cov.staleSyncPendingAfterAnswered++;
              if (existing.state === "failed" && action.state === "pending") cov.staleSyncPendingAfterFailed++;
              if (existing.state === "failed" && action.state === "answered") cov.wsAnswerRecoveredAfterHttpError++;
              const hubItem = {
                id: existing.id,
                question: existing.text,
                mode: "direct",
                state: action.state,
                ...(action.state === "answered" ? { answer: `ans-${existing.id}` } : {}),
                ...(action.state === "failed" ? { error: "model_timeout" } : {}),
                asked_at: "2026-12-24T10:00:00Z",
              };
              j.syncDirectPrivateAsks(action.rec, [hubItem]);
              const merged = mergeDirect(
                existing,
                {
                  state: action.state === "answered" ? "answered" : action.state === "failed" ? "failed" : "sent",
                  ...(action.state === "answered" ? { answer: `ans-${existing.id}` } : {}),
                  ...(action.state === "failed" ? { error: "model_timeout" } : {}),
                },
                existing.id,
                existing.text,
              );
              const rest = s.asks.filter((a) => a.id !== existing.id);
              s.asks = [merged, ...rest];
            }
          } else if (action.kind === "settle") {
            const idx = s.pending.findIndex((p) => p.reqId === action.reqId);
            const req = s.pending.splice(idx, 1)[0]!;
            const currentRec = req.gen === s.gen && req.rec === s.rec;
            const liveIdx = currentRec ? s.asks.findIndex((a) => a.id === req.askId) : -1;
            const live = liveIdx !== -1 ? s.asks[liveIdx] : undefined;
            if (!currentRec) cov.staleRecordingPostDropped++;

            if (action.outcome === "error" || action.outcome === "not_found") {
              if (live?.state === "answered") {
                if (action.outcome === "error") cov.postErrorAfterWsAnswered++;
                else cov.post404AfterWsAnswered++;
              }
              const err = action.outcome === "not_found" ? Object.assign(new Error("not found"), { code: "not_found" }) : new Error("network down");
              req.deferred.reject(err);
              await req.done;
              if (live && live.state !== "answered" && live.state !== "sent") {
                s.asks[liveIdx] = {
                  ...live,
                  state: "failed",
                  ...(action.outcome === "not_found" ? { error: "not_found" } : {}),
                };
              }
            } else {
              if (live?.state === "answered" && action.outcome === "direct_pending") cov.postPendingAfterWsAnswered++;
              const hubState = action.outcome === "direct_answered" ? "answered" : action.outcome === "direct_failed" ? "failed" : "pending";
              req.deferred.resolve({
                mode: "direct",
                private_ask: {
                  id: req.askId,
                  question: req.text,
                  mode: "direct",
                  state: hubState,
                  ...(hubState === "answered" ? { answer: `post-ans-${req.askId}` } : {}),
                  ...(hubState === "failed" ? { error: "model_failed" } : {}),
                  asked_at: "2026-12-24T10:00:00Z",
                },
              });
              await req.done;
              if (live) {
                s.asks[liveIdx] = mergeDirect(
                  live,
                  {
                    state: hubState === "answered" ? "answered" : hubState === "failed" ? "failed" : "sent",
                    ...(hubState === "answered" ? { answer: `post-ans-${req.askId}` } : {}),
                    ...(hubState === "failed" ? { error: "model_failed" } : {}),
                  },
                  live.id,
                  live.text,
                );
              }
            }
          }

          const actual: RefAsk[] = j.justMeAsks().map((a) => ({
            id: a.id,
            text: a.text,
            state: a.state,
            ...(a.answer ? { answer: a.answer } : {}),
            ...(a.error ? { error: a.error } : {}),
          }));
          return { state: s, observed: { rec: j.justMeRecording(), asks: actual, extraCalls: rawCalls.length } };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.extraCalls !== 0) errs.push(`unexpected posts: ${observed.extraCalls}`);
          if (observed.rec !== stateAfter.rec) errs.push(`rec ${observed.rec} != ${stateAfter.rec}`);
          if (JSON.stringify(observed.asks) !== JSON.stringify(stateAfter.asks)) {
            errs.push(`asks mismatch:\nactual:   ${JSON.stringify(observed.asks)}\nexpected: ${JSON.stringify(stateAfter.asks)}`);
          }
          return errs;
        },
      };

      return runMbtAsync(model, seed, { steps });
    };

    for (let seed = 4001; seed <= 4060; seed++) {
      const res = await runSeed(seed, 50);
      if (!res.ok) {
        const trace = res.steps.map((st) => `${st.index}: ${JSON.stringify(st.action)}`).join("\n");
        expect.fail(`seed ${seed} failed at step ${res.violation?.stepIndex}: ${res.violation?.message}\n${trace}`);
      }
    }

    expect(cov.postPendingAfterWsAnswered).toBeGreaterThan(0);
    expect(cov.postErrorAfterWsAnswered).toBeGreaterThan(0);
    expect(cov.post404AfterWsAnswered).toBeGreaterThan(0);
    expect(cov.staleSyncPendingAfterAnswered).toBeGreaterThan(0);
    expect(cov.staleSyncPendingAfterFailed).toBeGreaterThan(0);
    expect(cov.wsAnswerRecoveredAfterHttpError).toBeGreaterThan(0);
    expect(cov.staleRecordingPostDropped).toBeGreaterThan(0);
    expect(cov.retriedFailedAsk).toBeGreaterThan(0);
  });
});
