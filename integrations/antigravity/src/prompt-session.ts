interface PromptResult {
  stopReason?: string;
}

interface PromptOptions {
  cancelled: () => boolean;
  signal?: AbortSignal;
  expectedProc?: object;
  onSent?: () => void;
  prepareParams?: (params: object) => object;
  detached?: () => boolean;
  confirmNoActivity?: () => boolean;
}

interface PromptTransport {
  proc: object;
  assertWritable?(): void;
  prompt(sessionId: string, blocks: readonly unknown[], options: PromptOptions): Promise<PromptResult>;
}

type Outcome = { result?: PromptResult; failure?: unknown; semantic?: never } |
  { semantic: true; result?: never; failure?: never };

interface Request {
  controller: AbortController;
  done: Promise<void>;
  sent: boolean;
  detached: boolean;
}

interface SteerOptions {
  cancelled?: () => boolean;
  beforeSend?: () => void;
  onSent: () => void;
  onUnsent?: () => void;
}

export class PromptSession {
  readonly acp: PromptTransport;
  readonly #sessionId: string;
  readonly #child: object;
  #observer?: Request;
  #wake?: () => void;
  #settle?: (observe: boolean) => void;
  #finish?: () => void;
  #waiting?: () => boolean;
  /** The last open request of the foreground has ended, and how. Undefined while one is open or was dropped unanswered: agy
   *  may still work on that. */
  ended?: Outcome;
  #dropped = false;

  constructor(acp: PromptTransport, sessionId: string) {
    this.acp = acp;
    this.#sessionId = sessionId;
    this.#child = acp.proc;
  }

  get open() {
    return !!this.#observer && this.acp.proc === this.#child;
  }

  /** The turn waits for an answer of agy, which has got every message of it. Not once its foreground has settled, also
   *  when the turn itself goes on behind a background command: finish() has nothing to end then. */
  get canFinish() {
    return !!this.#waiting?.();
  }

  wake() {
    this.#wake?.();
  }

  /** The turn is over though agy left a request of it unanswered: it goes on as if every request had been answered. */
  finish() {
    this.#finish?.();
  }

  settle(observe = true) {
    if (!observe) {
      this.#observer?.controller.abort();
      this.#observer = undefined;
    }
    this.#settle?.(observe);
    this.wake();
  }

  async run(blocks: readonly unknown[], options: {
    cancelled: () => boolean;
    continuing: boolean;
    beforeSend?: () => void;
    onSent?: () => void;
    confirmNoActivity?: () => boolean;
    startSteering?: (send: (blocks: readonly unknown[], options: SteerOptions) => void) => void;
    stopSteering: () => void;
    onLatestReply?: (reply: PromptResult) => void;
    drain: (pending: Promise<unknown>, failure: unknown) => Promise<boolean>;
  }): Promise<Outcome> {
    const pending = new Set<Request>();
    let resolve!: (outcome: Outcome) => void;
    const promise = new Promise<Outcome>(done => { resolve = done; });
    let outcome: Outcome | undefined;
    let latest: Request | undefined;
    let result: PromptResult | undefined;
    const send = (blocks: readonly unknown[], expectedProc: object | undefined, steer?: SteerOptions) => {
      const controller = new AbortController();
      const request: Request = { controller, sent: false, detached: false, done: Promise.resolve() };
      pending.add(request);
      const completed = (reply?: PromptResult, failure?: unknown) => {
        pending.delete(request);
        if (this.#observer === request) {
          this.#observer = undefined;
          // A stop and the loss of the process are the whole session's, whichever request says so.
          if (!this.#dropped || reply?.stopReason === "cancelled" || failure !== undefined && this.acp.proc !== this.#child) {
            this.ended = { result: reply, failure };
          }
          this.wake();
        }
        if (request.detached) return;
        if (!request.sent && steer?.onUnsent) {
          steer.onUnsent();
          if (!pending.size) resolve({ result });
          return;
        }
        // A cancel applies to the whole session: whichever sibling answers it first is the turn's outcome, even when
        // the latest prompt has not returned yet.
        if (latest === request || reply?.stopReason === "cancelled") result = reply;
        if (failure || reply?.stopReason === "cancelled" || !pending.size) resolve({ result, failure });
        else if (latest === request && reply) options.onLatestReply?.(reply);
      };
      request.done = this.acp.prompt(this.#sessionId, blocks, {
        cancelled: () => request.detached || options.cancelled() || !!steer?.cancelled?.(),
        expectedProc, signal: controller.signal,
        detached: () => request.detached,
        confirmNoActivity: options.confirmNoActivity,
        prepareParams: steer?.beforeSend && (params => {
          // beforeSend can mark a queued input dispatched. Refuse a write that cannot happen first, so an input that
          // never reached agy stays sendable instead of in doubt (#38490). Nothing awaits between here and the write.
          this.acp.assertWritable?.();
          steer.beforeSend?.();
          return params;
        }),
        onSent: () => { request.sent = true; latest = request; steer?.onSent(); },
      }).then(reply => completed(reply), failure => completed(undefined, failure));
    };
    this.#waiting = () => [...pending].every(request => request.sent);
    this.#finish = () => {
      this.#observer?.controller.abort();
      this.#observer = undefined;
      for (const request of pending) {
        request.detached = true;
        request.controller.abort();
      }
      pending.clear();
      resolve({ result: { stopReason: "end_turn" } });
    };
    this.#settle = observe => {
      // Keep one native receipt for the open session. Only this foreground owns the other requests.
      if (observe) {
        const sent = [...pending].filter(request => request.sent);
        this.#observer ??= sent[0];
        this.#dropped = sent.length !== 1 || sent[0] !== this.#observer;
        this.ended = undefined;
      }
      for (const request of pending) {
        request.detached = true;
        if (request !== this.#observer) request.controller.abort();
      }
      pending.clear();
      resolve({ semantic: true });
    };
    try {
      send(blocks, options.continuing ? this.#child : undefined, options.onSent ? {
        beforeSend: options.beforeSend, onSent: options.onSent,
      } : undefined);
      options.startSteering?.((blocks, steer) => send(blocks, this.#child, steer));
      outcome = await promise;
      return outcome;
    } finally {
      this.#settle = this.#finish = this.#waiting = undefined;
      options.stopSteering();
      // A cancelled turn owes its remaining prompts nothing: they belong to the turn that is over. Abort them at once
      // instead of draining them, which used to hold a Stop for up to 2 s after the reply had already ended.
      const cancelledOutcome = outcome?.result?.stopReason === "cancelled" || options.cancelled();
      if (pending.size && (!outcome || cancelledOutcome ||
          !(await options.drain(Promise.all([...pending].map(request => request.done)), outcome.failure)))) {
        for (const request of pending) request.controller.abort();
      }
    }
  }

  async next<Entry>(head: () => Entry | undefined, options: {
    abandoned: () => boolean;
    ready: () => boolean;
    compatible: (entry: Entry) => boolean;
    timeoutMs: number;
    expired: (entry: Entry) => void;
  }): Promise<Entry | undefined> {
    let waiting: Entry | undefined, settled: boolean | undefined;
    let deadline = 0;
    while (!options.abandoned()) {
      const entry = head(), ready = options.ready();
      // The end of its request ends the turn, also one that late words of its reply made look at work again.
      if (this.open ? ready && entry && options.compatible(entry) : ready || this.ended) return entry;
      if (entry !== waiting || ready && !settled && !deadline) { // anew once the foreground has settled
        waiting = entry;
        deadline = entry ? performance.now() + options.timeoutMs : 0;
      }
      settled = ready;
      if (entry && deadline && performance.now() >= deadline) {
        options.expired(entry);
        deadline = 0;
        continue;
      }
      await new Promise<void>(resolve => {
        const timer = deadline ? setTimeout(() => this.wake(), Math.max(0, deadline - performance.now())) : undefined;
        this.#wake = () => {
          clearTimeout(timer);
          this.#wake = undefined;
          resolve();
        };
      });
    }
    return undefined;
  }
}
import { setTimeout as delay } from "node:timers/promises";
import { contextWrapped, findContextBlocks, findLeadingContextBlocks, hasContextKind, stripViewErrors } from "../../runtime-sdk/lib/compat.js";
import { acpResourceError, exportedNotFound, normalizeStepStatus, normalizeStepType, streamedNotFound } from "./errors.js";
import type { PromptRetryMarker as RetryMarker } from "./prompt-notice.js";
import { inspectImage } from "./media-guard.js";
import { cleanUserText, completedReply, isCompactCommand } from "./map.js";
import { backgroundNotice, toolName } from "./background.js";
import { explicitInput, isDoneStepStatus, lastRelevantStep } from "./turn-lifecycle.js";
import type { TurnStep } from "./turn-lifecycle.js";

export const EMPTY_RESPONSE = "No response returned. Please try again.";

/** Context blocks carried alongside the message. */
interface PromptSource { text?: string; context?: string }
interface ImageInput { mime: string; data: string }
interface PromptImage { type: "image"; mimeType: string; data: string }
type PromptBlock = PromptImage | { type: "text"; text: string } |
  { type: "resource"; resource: { uri: string; mimeType: string; text: string } };

// Only durable user-request and provenance records stay in persona-context:///typed.txt, which agy
// copies into USER_REQUEST and future checkpoints. Ephemeral per-turn or one-shot context blocks
// (compaction-recovery, skill-instructions, file-instructions, pinned-shared-skills, transient
// context/connector envelopes, live snapshots) travel in file:///.persona-snapshot so agy delivers
// them to the current turn in ADDITIONAL_METADATA without replaying them into every CHECKPOINT.
const DURABLE_REQUEST_CONTEXT_KINDS = [
  "forward",
  "quote",
  "quoted-message",
  "message-source",
  "owner-request",
  "side-conversation",
  "engine-switch",
  "meeting-speech",
  "selection",
  "file",
  "skill",
  "workspace",
] as const;

export function buildPromptBlocks({ context, text }: PromptSource, images: readonly ImageInput[]): PromptBlock[] {
  const blocks: PromptBlock[] = [];
  const resource = (uri: string, text: string) => blocks.push({ type: "resource", resource: { uri, mimeType: "text/plain", text } });
  if (typeof context === "string" && context.trim()) {
    // Keep only durable request/provenance records in USER_REQUEST; keep ephemeral typed context
    // alongside the live snapshot in the virtual whole-file buffer.
    const remaining: string[] = [];
    let snapshot = context.trim(), start = 0;
    for (const block of findLeadingContextBlocks(snapshot).blocks) {
      if (!block.attrs.trim() || block.name !== block.closeName ||
          !hasContextKind(block.attrs, DURABLE_REQUEST_CONTEXT_KINDS, true)) continue;
      resource("persona-context:///typed.txt", snapshot.slice(block.start, block.end));
      const gap = snapshot.slice(start, block.start).trim();
      if (gap) remaining.push(gap);
      start = block.end;
    }
    const tail = snapshot.slice(start).trim();
    if (tail) remaining.push(tail);
    snapshot = remaining.join("\n\n");
    // agy copies non-file resources into USER_REQUEST and then into every checkpoint.
    // A whole-file URI puts the supplied editor buffer in ADDITIONAL_METADATA. No file is written.
    if (snapshot) {
      const { end } = findLeadingContextBlocks(snapshot);
      const wrapped = end > 0 && !stripViewErrors(snapshot.slice(end)).trim();
      resource("file:///.persona-snapshot", wrapped ? snapshot : `<persona-context>\n${snapshot}\n</persona-context>`);
    }
  }
  if (text) {
    if (typeof text === "string" && !text.trimStart().startsWith("/")) {
      // Real agy concatenates [text, resource] without a separator; ensure a newline boundary before any
      // trailing persona-context:// resource so its exported label stays on its own line. Whole-file
      // snapshots (file:///.persona-snapshot) export as virtual editor mentions and need no newline.
      const hasContextResource = blocks.some(
        block => block.type === "resource" && block.resource.uri.startsWith("persona-context://"),
      );
      blocks.unshift({ type: "text", text: hasContextResource && !text.endsWith("\n") ? `${text}\n` : text });
    } else {
      blocks.push({ type: "text", text });
    }
  }
  let refused = 0;
  for (const image of images) {
    if (inspectImage(Buffer.from(image.data, "base64")).ok) {
      blocks.push({ type: "image", mimeType: image.mime, data: image.data });
    } else {
      refused++;
    }
  }
  if (refused) blocks.push({ type: "text", text: `[${refused} attached picture${refused > 1 ? "s were" : " was"} incomplete or damaged and not sent; tell the user and go on without it]` });
  return blocks;
}

export function exportedWork(step: TurnStep) {
  const type = normalizeStepType(step.type);
  return type === "GENERIC" || type === "CHECKPOINT" || step.tool_calls?.length ||
    type === "PLANNER_RESPONSE" && typeof step.content === "string" && step.content.trim();
}

interface RetryTurn {
  userText: string;
  streamingText: string;
  toolActivity?: boolean;
  unverifiedTool?: boolean;
  liveToolsById?: ReadonlyMap<string, { step: TurnStep; idx: number; resultStep?: TurnStep | null }>;
  exportedBaseMax: number;
  inputCount: number;
  priorPending: readonly TurnStep[];
  liveSteps: readonly TurnStep[];
  startedIso: string;
  activeThoughtStep: TurnStep | null;
  pendingThought: string;
  retry?: AbortController;
}

// A continuation is a new model request. Only allow local reads that are safe
// to repeat even if the model ignores the instruction. Never infer this from
// the command text, a display title or an MCP tool's arguments.
function conflictingInput(input: unknown) {
  return input != null && (typeof input !== "object" || Array.isArray(input) ||
    Object.keys(input).some(key => /command|cmd|content|replacement|edits|new_string/i.test(key)));
}

function conflictingKind(kind: unknown) {
  return kind != null && kind !== "read" && kind !== "search";
}

function repeatableRead(call: unknown) {
  const tool = call as { name?: unknown; args?: unknown; kind?: unknown } | undefined;
  if (conflictingKind(tool?.kind) || conflictingInput(tool?.args)) return "";
  const name = toolName(tool?.name);
  return /^(?:view_file|read_file|view_file_outline|view_code_item|grep_search|find_by_name|list_dir)$/.test(name) ? name : "";
}

// ACP IDs may be reused across session/prompt calls. Invalidate recovery
// before a later event can overwrite the old name or reuse a DONE result.
// Keep the live history itself intact for the transcript renderer.
export function observePromptTool(turn: RetryTurn, update: {
  sessionUpdate: string; toolCallId?: string; status?: string; name?: string; _meta?: { toolName?: string };
  kind?: string; rawInput?: unknown; input?: unknown;
}) {
  if (turn.unverifiedTool) return;
  const id = update.toolCallId;
  const previous = id && turn.liveToolsById?.get(id);
  const start = update.sessionUpdate === "tool_call";
  const name = update._meta?.toolName || update.name;
  const ambiguous = start ? !!previous || !name : !previous || !!previous.resultStep;
  if (typeof id !== "string" || !id.trim() || ambiguous || update.status === "failed" ||
      update.name && toolName(update.name) !== toolName(name) ||
      conflictingKind(update.kind) || conflictingInput(update.rawInput) || conflictingInput(update.input) ||
      name && !repeatableRead({ name })) {
    turn.unverifiedTool = true;
  }
}

function concreteFailure(step: TurnStep) {
  const type = normalizeStepType(step.type);
  if (type === "ERROR_MESSAGE" && !exportedNotFound(step)) return step.error || step.content;
  if (type === "PLANNER_RESPONSE") return step.error;
  return undefined;
}

// Keep this protocol marker in sync with the node's direct transcript reader.
const CONTINUE = "<persona-context>Continue from the last tool result. Do not repeat completed actions.</persona-context>";

interface PromptError extends Error {
  code?: string;
  noPromptReplay?: boolean;
  signInReplaced?: boolean;
}

export function promptWork(turn: Pick<RetryTurn, "streamingText" | "toolActivity">, steps: readonly TurnStep[]) {
  return !!(turn.streamingText.trim() || turn.toolActivity || steps.some(exportedWork));
}

export function atOrAfter(at: number, bound: number) {
  return at >= (at % 1_000 === 0 ? Math.floor(bound / 1_000) * 1_000 : bound);
}

// The hub can append a recovery record after compaction. Saved queue and retry text never carry it.
// Match strictly balanced context blocks (quote-aware, nested name-checked) and require a standalone
// ASCII-folded kind="compaction-recovery" attribute so quotes with embedded ">" / data-kind / U+212A
// or mismatched inner tags never lose user prose.
const COMPACTION_RECOVERY_KINDS = ["compaction-recovery"] as const;

function stripCompactionRecovery(text: string): string {
  const blocks = findContextBlocks(text, true);
  if (!blocks.length) return text;
  let out = "", prev = 0, changed = false;
  for (const b of blocks) {
    if (b.name !== b.closeName || !hasContextKind(b.attrs, COMPACTION_RECOVERY_KINDS, true)) continue;
    changed = true;
    out += text.slice(prev, b.start);
    prev = b.end;
  }
  return changed ? out + text.slice(prev) : text;
}

export function comparableInput(text: string) {
  return text.replace(/^\/plan(?:\s+|$)/, "").replace(/<attached_images>[\s\S]*?<\/attached_images>/g, "").trim();
}

export function comparablePromptText(text: unknown) {
  return comparableInput(stripCompactionRecovery(cleanUserText(text)));
}

// Keep only the evidence needed after the prompt returns. A pending export must
// not retain the live turn, its tools or the previous transcript.
export function capturePendingInput(turn: RetryTurn & { exportBaseInputs: number; exportBranch: string }, prior: {
  expiresAt: number;
  replyText: string;
}) {
  if (!turn.priorPending.length || turn.inputCount <= turn.exportBaseInputs + 1) return;
  const text = comparablePromptText(turn.userText);
  const startedAt = Date.parse(turn.startedIso);
  const inputs = turn.priorPending.filter(explicitInput);
  const priorReplies = new Set(turn.priorPending.filter(completedReply).map(step => step.content.trim()));
  priorReplies.add(prior.replyText.trim());
  return {
    expectedOrdinal: turn.inputCount,
    branch: turn.exportBranch,
    exportBaseInputs: turn.exportBaseInputs,
    exportedBaseMax: turn.exportedBaseMax,
    repeated: inputs.some(step => comparablePromptText(step.content) === text),
    priorLastInputMs: Date.parse(inputs.at(-1)?.created_at ?? ""),
    priorExpiresAt: prior.expiresAt,
    priorReplies,
    matches(step: TurnStep, ms: number) {
      return (Number.isFinite(ms) ? atOrAfter(ms, startedAt) : !!text) && comparablePromptText(step.content) === text;
    },
  };
}

function emptyPrompt(turn: RetryTurn, result: PromptResult | undefined, steps: readonly TurnStep[]) {
  return !isCompactCommand(turn.userText) && result?.stopReason === "end_turn" &&
    normalizeStepType(turn.liveSteps[0]?.type) === "USER_INPUT" && !promptWork(turn, steps) && !steps.some(step =>
      normalizeStepType(step.type) === "ERROR_MESSAGE" ||
      ["ERROR", "CANCELLED", "CANCELED"].includes(normalizeStepStatus(step.status)));
}

export function createPromptRetries(options: {
  exported: (id: string, turn: RetryTurn) => readonly TurnStep[];
  signInRequired: RegExp;
  delayMs: number;
  onRetries?: (id: string, markers: readonly RetryMarker[]) => void;
}) {
  const promptRetries = new Map<string, RetryMarker[]>();

  function transient401(error: unknown) {
    if (!error) return false;
    const fields = error as { message?: string; error?: string; code?: string; turn_error?: string; content?: string; data?: unknown };
    const text = typeof error === "string" ? error : `${fields.message ?? fields.error ?? ""} ${fields.code ?? ""} ${fields.turn_error ?? ""} ${fields.content ?? ""} ${JSON.stringify(fields.data ?? "")}`;
    return /\b401\b/.test(text) && /\bUNAUTHENTICATED\b/i.test(text) &&
      /missing (?:the )?(?:required )?(?:authentication |auth )?credentials?\b/i.test(text) && !options.signInRequired.test(text);
  }

  function withoutRetriedInputs(id: string, steps: TurnStep[]) {
    const retries = promptRetries.get(id);
    if (!retries) return steps;
    const hidden = new Set<TurnStep>();
    let visible = steps;
    for (const retry of retries) {
      let inputs = 0;
      let first = false, afterFailure = false;
      for (const [index, step] of visible.entries()) {
        if (hidden.has(step)) continue;
        const input = explicitInput(step);
        if (input) inputs++;
        if (step.step_index! <= retry.base || inputs < retry.inputCount) continue;
        const at = Date.parse(step.created_at!);
        if (!Number.isNaN(at) && (!atOrAfter(at, retry.startedAt) || at > retry.endedAt)) break;
        if (input) {
          if (first) {
            const matches = retry.recovery === "continue" ? step.content?.includes(CONTINUE) && !comparablePromptText(step.content) :
              retry.recovery !== "stop" && comparablePromptText(step.content) === retry.text;
            if (matches && atOrAfter(at, retry.retriedAt)) hidden.add(step);
            break;
          }
          if (comparablePromptText(step.content) !== retry.text) break;
          first = true;
        } else {
          if (retry.recovery && first) {
            if (exportedNotFound(step)) {
              hidden.add(step);
              continue;
            }
            // An empty planner after an error would reset the transcript's
            // last error. Keep tool-bearing planners and real replies intact.
            const planner = normalizeStepType(step.type) === "PLANNER_RESPONSE";
            const warning = planner && streamedNotFound(step.content ?? "");
            if (afterFailure && planner && !step.error && !step.tool_calls?.length &&
                !step.thinking && isDoneStepStatus(step.status) && (!step.content?.trim() || warning)) {
              hidden.add(step);
              continue;
            }
            const message = concreteFailure(step);
            afterFailure = !!message;
            const missing = message && !("turn_error" in step) && acpResourceError({ message }).resourceError === "model_not_found";
            if (missing || warning) {
              // Keep any attached tool calls at their original indices.
              if (visible === steps) visible = steps.slice();
              visible[index] = { ...step, ...warning && { content: "" },
                ...missing && { turn_error: { turn_error: message, turn_error_kind: "user" } } };
              if (warning) continue;
            }
          }
          if (exportedWork(step)) {
            if (first && (retry.recovery === "continue" || retry.recovery === "stop")) continue;
            break;
          }
          if (!retry.recovery && normalizeStepType(step.type) === "ERROR_MESSAGE" && at <= retry.retriedAt && transient401(step)) hidden.add(step);
        }
      }
    }
    return hidden.size ? visible.filter(step => !hidden.has(step)) : visible;
  }

  function promptSteps(id: string, turn: RetryTurn) {
    let inputs = 0;
    return options.exported(id, turn).filter(step => {
      if (explicitInput(step)) inputs++;
      return step.step_index! > turn.exportedBaseMax &&
        (turn.priorPending.length ? inputs === turn.inputCount : inputs <= turn.inputCount);
    });
  }

  // Compare the whole logical turn, including earlier attempts. A completed
  // call cannot vouch for a missing, failed or still-running sibling.
  function recoveryMode(turn: RetryTurn, steps: readonly TurnStep[]) {
    if (turn.unverifiedTool || !streamedNotFound(turn.streamingText)) return;
    const reads = [];
    for (const { step, idx, resultStep } of turn.liveToolsById?.values() ?? []) {
      const name = repeatableRead(step.tool_calls?.[idx]);
      if (!name || !isDoneStepStatus(resultStep?.status) || resultStep?.error || backgroundNotice(resultStep?.content)) return;
      reads.push(name);
    }
    if (!reads.length && (turn.toolActivity || turn.liveSteps.some(exportedWork))) return;

    let owner = false, calls = 0, results = 0, nextResult = 0;
    for (const step of steps) {
      const { status, content, tool_calls, step_index } = step;
      const type = normalizeStepType(step.type);
      const done = isDoneStepStatus(status);
      if (step.truncated_fields?.length || status && !done || tool_calls?.length && type !== "PLANNER_RESPONSE") return;
      if (exportedNotFound(step)) continue;
      if (step.error) return;
      if (explicitInput(step)) {
        if (owner || comparablePromptText(content) !== comparablePromptText(turn.userText) ||
            !atOrAfter(Date.parse(step.created_at!), Date.parse(turn.startedIso))) return;
        owner = true;
      } else if (type === "PLANNER_RESPONSE") {
        if (content?.trim() && !streamedNotFound(content)) return;
        if (!tool_calls?.length) continue;
        if (!owner || !done || step_index === undefined || calls !== results) return;
        nextResult = step_index + 1;
        for (const call of tool_calls) {
          if (repeatableRead(call) !== reads[calls++]) return;
        }
      } else if (type === "GENERIC") {
        if (!done || results >= calls || step_index !== nextResult++ || backgroundNotice(content)) return;
        results++;
      } else return;
    }
    // A delayed export can catch up during backoff, but it must be complete before the write.
    if (!owner || calls !== reads.length || results !== calls) return;
    return reads.length ? "continue" : "replay";
  }

  interface RetryOptions {
    cancelled: () => boolean;
    closeError: () => PromptError | undefined;
    blocked: () => boolean;
    send: (continuation?: string, beforeSend?: () => void) => Promise<Outcome>;
    allowAuthRetry: boolean;
  }

  async function retryPrompt(id: string, turn: RetryTurn, request: Outcome & RetryOptions): Promise<Outcome | undefined> {
    const { result, failure, cancelled, allowAuthRetry } = request;
    if (!failure && streamedNotFound(turn.streamingText)) {
      let outcome: Outcome | undefined;
      let stop = result?.stopReason;
      for (let attempt = 0; attempt < 2 && !cancelled() && stop === "end_turn"; attempt++) {
        if (turn.unverifiedTool || request.blocked() || isCompactCommand(turn.userText) ||
            normalizeStepType(turn.liveSteps[0]?.type) !== "USER_INPUT") break;
        const next = await retryOnce(id, turn, request, turn.toolActivity ? "continue" : "replay");
        if (!next) break;
        if (next.failure || !next.result) return next;
        outcome = next;
        stop = next.result.stopReason;
        if (!streamedNotFound(turn.streamingText)) break;
      }
      // No further input to hide. Suppress the exported warning paired with the final notice.
      const warning = streamedNotFound(turn.streamingText);
      if (warning || !turn.streamingText.trim()) {
        const concrete = promptSteps(id, turn).some(concreteFailure);
        if (warning || concrete) recordRetry(id, turn, "stop");
        if (cancelled() || stop === "cancelled" || concrete) turn.streamingText = "";
      }
      return outcome;
    }

    if (cancelled() || result?.stopReason === "cancelled" || (failure as PromptError | undefined)?.noPromptReplay ||
        promptWork(turn, []) || failure && (!allowAuthRetry || !transient401(failure))) return;
    const steps = promptSteps(id, turn);
    const last = lastRelevantStep(steps);
    const authRetry = allowAuthRetry && (failure || normalizeStepType(last?.type) === "ERROR_MESSAGE" &&
      atOrAfter(Date.parse(last!.created_at!), Date.parse(turn.startedIso)) && transient401(last));
    if (promptWork(turn, steps) || !authRetry && !emptyPrompt(turn, result, steps)) return;
    return retryOnce(id, turn, request, authRetry ? "auth" : "empty");
  }

  function recordRetry(id: string, turn: RetryTurn, recovery?: RetryMarker["recovery"]) {
    const retriedAt = Date.now();
    const marker = { base: turn.exportedBaseMax, inputCount: turn.inputCount, text: comparablePromptText(turn.userText),
      startedAt: Date.parse(turn.startedIso), retriedAt, endedAt: recovery === "stop" ? retriedAt : Infinity, recovery };
    const markers = [...promptRetries.get(id) ?? [], marker];
    promptRetries.set(id, markers);
    options.onRetries?.(id, markers);
    return marker;
  }

  async function retryOnce(id: string, turn: RetryTurn, request: Outcome & RetryOptions,
      mode: "auth" | "empty" | "replay" | "continue"): Promise<Outcome | undefined> {
    const { result, cancelled, closeError, send } = request;
    const before = closeError();
    if (before?.signInReplaced) return { failure: before };
    const retry = turn.retry = new AbortController();
    try {
      await delay(options.delayMs, undefined, { signal: retry.signal });
    } catch (error) {
      if (!retry.signal.aborted) throw error;
    } finally {
      turn.retry = undefined;
    }
    if (retry.signal.reason?.signInReplaced) return { failure: retry.signal.reason };
    const after = closeError();
    if (after?.signInReplaced) return { failure: after };
    if (cancelled() || retry.signal.aborted) return;
    const recovery = mode === "auth" || mode === "empty" ? undefined : mode;
    const liveCount = turn.liveSteps.length;
    let priorIndex = turn.exportedBaseMax;
    let marker: RetryMarker | undefined;
    const stopped = new Error("Retry stopped");
    // ACP can await its proxy after backoff. Check again at the write boundary,
    // before clearing the warning or registering an input that might never be sent.
    function prepare() {
      if (marker) return;
      if (recovery) {
        const steps = promptSteps(id, turn);
        if (request.blocked() || recoveryMode(turn, steps) !== recovery) throw stopped;
        priorIndex = steps.at(-1)?.step_index ?? turn.exportedBaseMax;
      }
      marker = recordRetry(id, turn, recovery);
      turn.streamingText = turn.pendingThought = "";
      turn.activeThoughtStep = null;
    }
    if (!recovery) {
      const steps = promptSteps(id, turn);
      if (mode === "auth" ? promptWork(turn, steps) : !emptyPrompt(turn, result, steps)) return;
      prepare();
    }
    try {
      const outcome = await send(mode === "continue" ? CONTINUE : undefined, recovery ? prepare : undefined);
      if (outcome.failure === stopped) return;
      if (!outcome.result || outcome.failure || cancelled()) return outcome;
      // A tool from an earlier attempt must not disguise an empty continuation.
      const steps = promptSteps(id, turn);
      const continuation = mode === "continue";
      const current = continuation ? { ...turn, toolActivity: turn.liveSteps.slice(liveCount).some(exportedWork) } : turn;
      return emptyPrompt(current, outcome.result, continuation ? steps.filter(s => s.step_index! > priorIndex) : steps)
        ? { failure: Object.assign(new Error(EMPTY_RESPONSE), { emptyResponse: true }) }
        : outcome;
    } finally {
      if (marker) {
        marker.endedAt = Date.now();
        options.onRetries?.(id, promptRetries.get(id) ?? []);
      }
    }
  }

  return { promptRetries, withoutRetriedInputs, retryPrompt };
}
