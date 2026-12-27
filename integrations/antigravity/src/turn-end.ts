// The line about a turn that did work and ended with no reply (#41315): why it stopped, on which launcher and with which
// model. It has counts and names only, never words of the conversation. The node writes the same line for Claude Code
// (server/internal/node/assistant/turnend).
//
// It only watches. The runtime hands it text and numbers, so it has no way to the conversation, and it reads
// Antigravity's record off the file itself: everything the runtime reads the record with settles something on the way
// (message receipts, queued inputs, handoff ids).
import { open } from "node:fs/promises";
import { join } from "node:path";
import { extractBackground } from "./background.js";
import { normalizeStepType } from "./errors.js";
import { isCompletedGenericResult, isPlannerErrorStep, mapToolCall, parseTranscriptBuffer } from "./map.js";

interface EndStep {
  step_index?: number;
  type?: string;
  status?: string;
  content?: unknown;
  model?: unknown;
  created_at?: string;
  tool_calls?: readonly unknown[];
}

/** What the line needs of the turn. All of it is text and numbers. */
export interface TurnEnd {
  readonly id: string;
  readonly brainDir: string;
  readonly launcher: string;
  readonly asked?: string;
  readonly stop?: string;
  readonly startedAt: number;
  readonly endedAt: number;
}

const STOP_REASONS = new Set(["end_turn", "max_tokens", "max_turn_requests", "refusal"]);
const FINISH = "mcp__persona__supervision_finish", QUIET = "mcp__persona__schedule_run_quiet";

function scanWork(steps: readonly EndStep[]) {
  let reply = 0, tools = 0, tr = 0, open = true, quiet = false, last = "", user = false;
  for (let i = steps.length - 1; i >= 0; i--) {
    const step = steps[i]!, type = normalizeStepType(step.type), calls = Array.isArray(step.tool_calls) ? step.tool_calls : [], planner = type === "PLANNER_RESPONSE";
    last ||= type === "USER_INPUT" ? "none" : type === "GENERIC" || calls.length ? "tool_use" : planner ? "thinking" : "other";
    if (!user) {
      if (type === "USER_INPUT") user = true;
      else if (type === "GENERIC" && isCompletedGenericResult(step)) tr++;
    }
    tools += calls.length;
    if (!open) continue;
    const names = calls.map(call => { const { name, args } = (call ?? {}) as { name?: string; args?: unknown }; return mapToolCall(name, args).toolName; });
    quiet ||= names.includes(QUIET);
    open = type !== "USER_INPUT" && names.every(name => name === FINISH || name === QUIET);
    if (open && !reply && planner && typeof step.content === "string") reply = [...step.content.trim()].length;
  }
  return { reply, tools, quiet, last: last || "none", tr };
}

export function turnCancelStats(turn?: {
  readonly liveSteps?: readonly EndStep[];
  readonly streamingText?: string;
  readonly liveToolsById?: ReadonlyMap<string, { resultStep?: EndStep | null }>;
} | null, extraSteps?: readonly EndStep[]) {
  const lw = scanWork(Array.isArray(turn?.liveSteps) ? turn.liveSteps : []), ew = extraSteps?.length ? scanWork(extraSteps) : void 0;
  let mr = 0;
  if (turn?.liveToolsById) for (const e of turn.liveToolsById.values()) if (e?.resultStep && normalizeStepType(e.resultStep.type) === "GENERIC" && isCompletedGenericResult(e.resultStep)) mr++;
  const toolResults = Math.max(lw.tr, ew?.tr ?? 0, mr);
  return {
    tools: Math.max(lw.tools, ew?.tools ?? 0, turn?.liveToolsById?.size ?? 0, toolResults),
    toolResults,
    replyChars: Math.max(typeof turn?.streamingText === "string" ? [...turn.streamingText.trim()].length : 0, lw.reply, ew?.reply ?? 0),
    quiet: lw.quiet || Boolean(ew?.quiet),
  };
}

export function cancelledAfterToolsWithoutReply(turn: {
  readonly liveSteps: readonly EndStep[];
  readonly streamingText: string;
  readonly liveToolsById?: ReadonlyMap<string, { resultStep?: EndStep | null }>;
  readonly yielded?: boolean;
  readonly compaction?: unknown;
  readonly silentFinishReady?: boolean;
  readonly cutFor?: unknown;
  readonly gateStopped?: boolean;
  readonly gateRuleDenials?: readonly unknown[];
  readonly retried?: boolean;
  readonly cancelMeta?: { readonly source?: string };
}, extraSteps?: readonly EndStep[]) {
  const src = turn.cancelMeta?.source;
  if (turn.yielded || turn.compaction || turn.silentFinishReady || turn.cutFor || turn.gateStopped || turn.gateRuleDenials?.length || turn.retried || src === "session_close" || src === "startup_rollback" || turn.streamingText.trim()) return;
  const s = turnCancelStats(turn, extraSteps);
  return s.replyChars <= 0 && !s.quiet && s.toolResults > 0 ? s : void 0;
}

/** What a turn's steps did: the tool calls of the whole turn, a message sent into it included; the length of the reply to
 *  its last message, the words after the last tool call since; and whether it closed with nothing to say by design. A
 *  call that only closes a round leaves the words before it standing as the reply. */
export function workOf(steps: readonly EndStep[]) {
  const { tr: _, ...w } = scanWork(steps);
  return w;
}

/** What a turn did that ended with no reply after some work; undefined for any other turn. One that did nothing is not
 *  one: it is retried, then an error. Nor is one that was stopped, a compaction, one whose reply was already handed over
 *  (yielded), or one with nothing to say by design (supervision's silent finish, a quiet scheduled run). */
export function workWithoutReply(turn: {
  readonly liveSteps: readonly EndStep[]; readonly streamingText: string; readonly yielded?: boolean; readonly compaction?: unknown; readonly silentFinishReady?: boolean;
}, stop?: string) {
  if (stop === "cancelled" || turn.yielded || turn.compaction || turn.silentFinishReady || turn.streamingText.trim()) return;
  const work = workOf(turn.liveSteps);
  return work.reply || work.quiet || !work.tools ? undefined : work;
}

const TAIL_BYTES = 4 * 1024 * 1024;

async function tailOf(file: string): Promise<{ whole: boolean; steps: EndStep[] }> {
  let handle;
  try {
    handle = await open(file, "r");
    const { size } = await handle.stat(), from = Math.max(0, size - TAIL_BYTES);
    const { buffer, bytesRead } = await handle.read(Buffer.alloc(size - from), 0, size - from, from);
    const text = buffer.subarray(0, bytesRead); // from within a file: its first line is a cut one
    if (from) {
      const nl = text.indexOf(10);
      if (nl < 0) return { whole: false, steps: [] };
      return { whole: false, steps: parseTranscriptBuffer(text.subarray(nl + 1)).out };
    }
    return { whole: true, steps: parseTranscriptBuffer(text).out };
  } catch {
    return { whole: true, steps: [] }; // no record: no reply is in it
  } finally {
    await handle?.close();
  }
}

/** The end of Antigravity's own record of a conversation, off its files: the full export, or the compact one when that is
 *  all there is or it is ahead. */
export async function recordIn(brainDir: string) {
  const [full, compact] = await Promise.all(["transcript_full.jsonl", "transcript.jsonl"]
    .map(name => tailOf(join(brainDir, ".system_generated", "logs", name))));
  const last = (tail: { steps: EndStep[] }) => {
    for (let i = tail.steps.length - 1; i >= 0; i--) {
      const idx = tail.steps[i]!.step_index;
      if (typeof idx === "number" && Number.isFinite(idx)) return idx;
    }
    return -1;
  };
  return !full!.steps.length && compact!.steps.length || last(compact!) > last(full!) ? compact! : full!;
}

// Steps that are no end of a turn: what Antigravity notes down after it.
const NOTES = new Set(["CHECKPOINT", "SYSTEM_MESSAGE", "CONVERSATION_HISTORY", "EPHEMERAL_MESSAGE"]);

/** What the record has of a turn: whether the page shows an end for it from there, a reply that did not come with the
 *  turn or an error; the model that answered; and the steps there were when the turn ended. The record's times are whole
 *  seconds. whole: it is all of the record; the end of a long one can begin within the turn. */
export function recordOf<Step extends EndStep>(steps: readonly Step[], startedAt: number, endedAt: number, whole = true) {
  const at = (step: Step) => typeof step.created_at === "string" ? Date.parse(step.created_at) : NaN;
  const later = steps.findIndex(step => at(step) > endedAt), before = later < 0 ? steps : steps.slice(0, later);
  let from = before.length - 1;
  while (from >= 0 && normalizeStepType(before[from]!.type) !== "USER_INPUT") from--;
  const startFloor = Math.floor(startedAt / 1000) * 1000, fromAt = from < 0 ? NaN : at(before[from]!);
  if (from < 0 ? whole : fromAt < startFloor) return { shown: false, model: "", before };
  const next = steps.findIndex((step, i) => i > from && normalizeStepType(step.type) === "USER_INPUT");
  const own = steps.slice(Math.max(from, 0), next < 0 ? undefined : next);
  const real = own.filter(step => !NOTES.has(normalizeStepType(step.type)));
  if (Number.isNaN(fromAt) && !real.some(step => at(step) >= startFloor)) return { shown: false, model: "", before };
  const end = real.at(-1), model = real.filter(step => normalizeStepType(step.type) === "PLANNER_RESPONSE" && typeof step.model === "string" && step.model).at(-1)?.model;
  const failed = normalizeStepType(end?.type) === "ERROR_MESSAGE" || isPlannerErrorStep(end);
  return { shown: failed || workOf(own).reply > 0, model: typeof model === "string" ? model : "", before };
}

// A name as one word: what is in quotes is taken out of a log line before it goes to a log service. A local model can be
// named by its path: only the file's name stays. Nothing of a URL does, nor what follows a "?" or "#": a key can be there.
const PATH = /^[/~.]|^[A-Za-z]:\/|\\/;
const word = (name = "") => {
  if (name.includes("://")) return "url";
  const own = PATH.test(name) ? name.split(/[/\\]/).at(-1)! : name;
  return own.split(/[?#]/)[0]!.replace(/[^\w.:/@-]/g, "_").slice(0, 80) || "-";
};

/** The line about such a turn, or undefined when the page has its end from the record. runtime_text_chars is always 0, for
 *  the same reason. */
export async function lookAtTurnEnd(work: ReturnType<typeof workOf>, end: TurnEnd) {
  const { steps, whole } = await recordIn(end.brainDir), { shown, model, before } = recordOf(steps, end.startedAt, end.endedAt, whole);
  if (shown) return;
  const stop = !end.stop ? "none" : STOP_REASONS.has(end.stop) ? end.stop : "other";
  const background = extractBackground(before, end.id, end.endedAt).running.length > 0;
  return `conversation ${end.id.slice(0, 8)}: turn_end_without_text runtime=agy launcher=${word(end.launcher)} asked_model=${word(end.asked)} reported_model=${word(model)} ` +
    `stop=${stop} tools=${work.tools} last_step=${work.last} runtime_text_chars=0 background=${background} elapsed_ms=${Math.round(end.endedAt - end.startedAt)}`;
}

/** Logs a turn that did work and ended with no reply, once Antigravity's record has had its time to come (waitMs). */
export function noteTurnEnd(turn: Parameters<typeof workWithoutReply>[0], end: TurnEnd, waitMs: number, log: (line: string) => void, stopped: () => boolean) {
  let work: ReturnType<typeof workWithoutReply>;
  try { work = workWithoutReply(turn, end.stop); } catch { /* A log line is no reason to fail a turn. */ }
  if (!work) return;
  const done = work;
  setTimeout(() => {
    if (stopped()) return;
    lookAtTurnEnd(done, end).then(line => { if (line && !stopped()) log(line); }).catch(() => { /* Nor the companion. */ });
  }, waitMs).unref();
}
