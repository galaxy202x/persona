// Just me while a meeting records in this browser (docs/web/web.md "Meetings", Just me; the hub's side is
// docs/assistant/meeting-minutes.md "Just me"):
// - Default ("direct") mode: POST /api/v1/recordings/{id}/just-me answers asynchronously via the independent
//   direct private-ask model (with live captions, auto-explanations, optional follow-up card reference, and
//   prior private Q&A history), persisted on the hub and pushed via `meeting_live` (`private_asks`).
// - Explicit ("main_chat") mode: preserves the legacy flow sending the question to the main chat and reading
//   its answer back from the main chat's items.
import { api } from "../../../lib/api";
import { uuid } from "../../../lib/format";
import type { PrivateAsk } from "../../../lib/kb";
import type { Item } from "../../../lib/types";

/** Optional reference to an auto-explanation card when the listener clicks "Follow up". */
export interface JustMeRef {
  explanationId?: string;
  term?: string;
  at?: number;
  clock?: string;
}

/** One question asked here, and where it went. */
export interface JustMeAsk {
  /** The request's id (a retry after a definite failure takes a new one, as the phone does). */
  id: string;
  text: string;
  state: "sending" | "sent" | "answered" | "failed";
  /** Channel used ("direct" independent model vs "main_chat" follow-main-chat). */
  mode?: "direct" | "main_chat";
  /** Direct-mode answer text (when resolved directly by the hub). */
  answer?: string;
  /** Direct-mode model name that answered (when reported). */
  model?: string;
  /** Error code when failed (e.g. private_ask_disabled, model_timeout). */
  error?: string;
  /** Optional follow-up explanation reference attached to this question. */
  ref?: JustMeRef;
  /** Where the hub sent it in main_chat mode: the main chat, and the message's id there. */
  conversation?: { machine_id: string; session_id: string };
  clientMsgId?: string;
}

export interface JustMeResponse {
  mode?: string;
  private_ask?: PrivateAsk;
  conversation?: { machine_id?: string; session_id?: string };
  client_msg_id?: string;
}

export interface JustMeDeps {
  post: (recording: string, body: Record<string, unknown>) => Promise<JustMeResponse>;
  uuid: () => string;
}

const browserDeps: JustMeDeps = {
  post: (recording, body) => api(`/recordings/${encodeURIComponent(recording)}/just-me`, { method: "POST", json: body }),
  uuid,
};

let deps: JustMeDeps = browserDeps;
let recordingId = "";
let recordingGen = 0;
let asks: JustMeAsk[] = [];
const listeners = new Set<() => void>();
const notify = () => listeners.forEach((l) => l());

/** Tests: another way to send. */
export function setJustMeDeps(d: Partial<JustMeDeps> | null): void {
  deps = d ? { ...browserDeps, ...d } : browserDeps;
}

export function justMeAsks(): JustMeAsk[] {
  return asks;
}

/** The recording the questions belong to ("" before the first). */
export function justMeRecording(): string {
  return recordingId;
}

export function subscribeJustMe(l: () => void): () => void {
  listeners.add(l);
  return () => void listeners.delete(l);
}

function update(id: string, patch: Partial<JustMeAsk>) {
  asks = asks.map((a) => (a.id === id ? { ...a, ...patch } : a));
  notify();
}

function refFromHub(p: PrivateAsk): JustMeRef | undefined {
  if (!p.ref_explanation_id && !p.ref_term) return undefined;
  return {
    ...(p.ref_explanation_id ? { explanationId: p.ref_explanation_id } : {}),
    ...(p.ref_term ? { term: p.ref_term } : {}),
    ...(typeof p.ref_at === "number" ? { at: p.ref_at } : {}),
  };
}

function mergeDirectFields(
  existing: JustMeAsk | undefined,
  incoming: { state: JustMeAsk["state"]; answer?: string; model?: string; error?: string },
): Pick<JustMeAsk, "state" | "answer" | "model" | "error"> {
  if (existing?.state === "answered") {
    const answer = incoming.answer || existing.answer;
    const model = incoming.model || existing.model;
    return {
      state: "answered",
      ...(answer ? { answer } : {}),
      ...(model ? { model } : {}),
    };
  }
  if (existing?.state === "failed" && incoming.state === "sent") {
    return {
      state: "failed",
      ...(existing.error ? { error: existing.error } : {}),
    };
  }
  if (incoming.state === "answered") {
    return {
      state: "answered",
      ...(incoming.answer ? { answer: incoming.answer } : {}),
      ...(incoming.model ? { model: incoming.model } : {}),
    };
  }
  if (incoming.state === "failed") {
    return {
      state: "failed",
      ...(incoming.error ? { error: incoming.error } : {}),
    };
  }
  return { state: "sent" };
}

function askFromHub(p: PrivateAsk, existing?: JustMeAsk): JustMeAsk {
  const ref = refFromHub(p) ?? existing?.ref;
  const mode: "direct" | "main_chat" =
    p.mode === "main_chat" || (!p.mode && existing?.mode === "main_chat") ? "main_chat" : "direct";
  if (mode === "main_chat") {
    const conv =
      p.conversation?.machine_id && p.conversation?.session_id
        ? { machine_id: p.conversation.machine_id, session_id: p.conversation.session_id }
        : existing?.conversation;
    const clientMsgId = p.client_msg_id || existing?.clientMsgId || `just-me-${p.id}`;
    return {
      id: p.id,
      text: p.question,
      state: p.state === "failed" ? "failed" : "sent",
      mode: "main_chat",
      ...(conv ? { conversation: conv } : {}),
      clientMsgId,
      ...(p.error ? { error: p.error } : {}),
      ...(ref ? { ref } : {}),
    };
  }
  const incomingState: JustMeAsk["state"] = p.state === "answered" ? "answered" : p.state === "failed" ? "failed" : "sent";
  const merged = mergeDirectFields(existing, {
    state: incomingState,
    answer: p.answer,
    model: p.model,
    error: p.error,
  });
  return {
    id: p.id,
    text: p.question,
    mode: "direct",
    ...merged,
    ...(ref ? { ref } : {}),
  };
}

/** Merges hub-persisted private Q&As into the current meeting's list while preserving main_chat coordinates. */
export function syncDirectPrivateAsks(recording: string, hubAsks: readonly PrivateAsk[] | null | undefined): void {
  if (!recording || !Array.isArray(hubAsks)) return;
  if (recording !== recordingId) {
    recordingGen++;
    asks = hubAsks.map((h) => askFromHub(h));
    recordingId = recording;
    notify();
    return;
  }
  const prevById = new Map<string, JustMeAsk>();
  for (const local of asks) {
    prevById.set(local.id.toLowerCase(), local);
  }
  const byId = new Map<string, JustMeAsk>();
  const order: string[] = [];
  for (const h of hubAsks) {
    const key = h.id.toLowerCase();
    byId.set(key, askFromHub(h, prevById.get(key)));
    order.push(key);
  }
  const merged: JustMeAsk[] = [];
  const emitted = new Set<string>();
  for (const key of order) {
    if (emitted.has(key)) continue;
    emitted.add(key);
    merged.push(byId.get(key)!);
  }
  for (const local of asks) {
    const key = local.id.toLowerCase();
    if (emitted.has(key)) continue;
    emitted.add(key);
    merged.push(local);
  }
  if (
    merged.length === asks.length &&
    merged.every((m, i) =>
      m.id === asks[i].id &&
      m.mode === asks[i].mode &&
      m.state === asks[i].state &&
      m.answer === asks[i].answer &&
      m.error === asks[i].error &&
      m.model === asks[i].model &&
      m.conversation?.machine_id === asks[i].conversation?.machine_id &&
      m.conversation?.session_id === asks[i].conversation?.session_id &&
      m.clientMsgId === asks[i].clientMsgId
    )
  ) {
    return;
  }
  asks = merged;
  notify();
}

function buildPayload(ask: JustMeAsk): Record<string, unknown> {
  const body: Record<string, unknown> = { id: ask.id, text: ask.text, accept_direct: true };
  if (ask.ref?.explanationId) body.ref_explanation_id = ask.ref.explanationId;
  if (ask.ref?.term) body.ref_term = ask.ref.term;
  if (typeof ask.ref?.at === "number" && Number.isFinite(ask.ref.at)) body.ref_at = ask.ref.at;
  return body;
}

async function send(recording: string, ask: JustMeAsk, gen: number) {
  try {
    const r = await deps.post(recording, buildPayload(ask));
    if (gen !== recordingGen || recording !== recordingId) return;
    const live = asks.find((a) => a.id === ask.id);
    if (!live) return;
    if (r.mode === "direct" || (r.private_ask && r.private_ask.mode !== "main_chat" && !r.conversation)) {
      const a = r.private_ask;
      const incomingState: JustMeAsk["state"] = a?.state === "answered" ? "answered" : a?.state === "failed" ? "failed" : "sent";
      const merged = mergeDirectFields(live, {
        state: incomingState,
        answer: a?.answer,
        model: a?.model,
        error: a?.error,
      });
      asks = asks.map((item) => (item.id === ask.id ? {
        id: item.id,
        text: item.text,
        mode: "direct",
        ...merged,
        ...(item.ref ? { ref: item.ref } : {}),
      } : item));
      notify();
      return;
    }
    if (live.state === "answered") return;
    const mid = r.conversation?.machine_id ?? "";
    const sid = r.conversation?.session_id ?? "";
    update(ask.id, {
      state: "sent",
      mode: "main_chat",
      conversation: mid && sid ? { machine_id: mid, session_id: sid } : undefined,
      clientMsgId: r.client_msg_id || `just-me-${ask.id}`,
    });
  } catch (e) {
    if (gen !== recordingGen || recording !== recordingId) return;
    const live = asks.find((a) => a.id === ask.id);
    if (!live || live.state === "answered" || live.state === "sent") return;
    const code = e && typeof e === "object" && "code" in e && typeof (e as { code?: unknown }).code === "string"
      ? (e as { code: string }).code
      : undefined;
    update(ask.id, code ? { state: "failed", error: code } : { state: "failed" });
  }
}

/** Asks `text` privately about meeting `recording`. Settles once the hub took it or it failed. */
export function askJustMe(recording: string, text: string, ref?: JustMeRef): Promise<void> {
  const words = text.trim();
  if (!words) return Promise.resolve();
  if (recording !== recordingId) {
    recordingGen++;
    asks = [];
    recordingId = recording;
  }
  const gen = recordingGen;
  const ask: JustMeAsk = { id: deps.uuid(), text: words, state: "sending", ...(ref ? { ref } : {}) };
  asks = [...asks, ask];
  notify();
  return send(recording, ask, gen);
}

/** Asks a failed question again under a new id: the hub replays a definite failure for the old one. */
export function retryJustMe(id: string): Promise<void> {
  const old = asks.find((a) => a.id === id && a.state === "failed");
  if (!old) return Promise.resolve();
  const gen = recordingGen;
  const ask: JustMeAsk = { id: deps.uuid(), text: old.text, state: "sending", ...(old.ref ? { ref: old.ref } : {}) };
  asks = asks.map((a) => (a.id === id ? ask : a));
  notify();
  return send(recordingId, ask, gen);
}

/** The answer to the message `clientMsgId` in a chat's items: the assistant's texts after it, up to the next user text
 *  of any kind (an injected one too); null while the message isn't among the items, text null before the first. */
export function justMeAnswer(items: Item[], clientMsgId: string): { text: string | null } | null {
  const wanted = clientMsgId.toLowerCase();
  const start = items.findIndex((i) => i.client_msg_id?.toLowerCase() === wanted);
  if (!wanted || start < 0) return null;
  const texts: string[] = [];
  for (const item of items.slice(start + 1)) {
    if (item.client_msg_id?.toLowerCase() === wanted) continue;
    if (item.role === "user" && item.kind === "text") break;
    if (item.role === "assistant" && item.kind === "text" && !item.narration && item.text?.trim()) texts.push(item.text.trim());
  }
  return { text: texts.length ? texts.join("\n\n") : null };
}
