// The Agents page's half of lib/agents.ts (personal agents, docs/protocol/protocol.md): what only the Agents page, a
// personal agent's menu, the sidebar's hover card and the quota bar use (the quota gauge, a conversation's messages,
// sending and read marks, attachments, the hidden list, the list view's labels and settings). It loads with those lazy
// chunks, so the first screen carries only the session list lib/agents.ts keeps.

import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api } from "./api";
import { changedListeners, emit, list, personalAgentDraftKey, refreshAgentSessions, viewOf } from "./agents";
import type {
  AgentBlock, AgentListView, AgentMessage, AgentOutboxEntry, AgentPrefs, AgentQuota, AgentSession, GroupBy, HideDeps,
  MessagePage, QuotaGauge, QuotaTone, SendResult, ShowMode, SortBy,
} from "./agents";

const finite = (n: unknown): n is number => typeof n === "number" && Number.isFinite(n);

/** The charge to draw for a quota, or null when there is no figure to draw (no quota, or neither remaining nor percent
 * and not exhausted). `show: false` is not a reason to hide it: accounts made before the switch say false by default. */
export function quotaGauge(q: AgentQuota | null | undefined): QuotaGauge | null {
  if (!q || typeof q !== "object") return null;
  const exhausted = q.state === "exhausted";
  let level: number | null = null;
  if (finite(q.percent)) level = q.percent / 100;
  else if (finite(q.remaining)) level = q.remaining > 1 ? q.remaining / 100 : q.remaining;
  else if (exhausted) level = 0;
  if (level === null) return null;
  level = Math.min(1, Math.max(0, level));
  if (exhausted) level = 0;
  const percent = Math.round(level * 100);
  const tone: QuotaTone = q.stale || q.state === "stale" ? "stale" : level <= 0 ? "exhausted" : level <= 0.2 || q.state === "low" ? "low" : "ok";
  const reset = typeof q.resetsAt === "string" ? Date.parse(q.resetsAt) : q.resetsAt;
  return { level, percent, tone, ...(finite(reset) && reset > 0 ? { resetsAt: reset } : {}) };
}

export function fetchMessages(id: string, cursor?: string, limit = 50, signal?: AbortSignal) {
  const q = new URLSearchParams({ limit: String(limit) });
  if (cursor) q.set("cursor", cursor);
  return api<MessagePage>(`${agentPath(id)}/messages?${q}`, { signal }).then((p) => ({ ...p, messages: p.messages ?? [] }));
}

export { personalAgentDraftKey };

export function fetchAgentOutbox(id: string, limit = 100) {
  const q = new URLSearchParams({ session_id: id, limit: String(limit) });
  return api<{ outbox: AgentOutboxEntry[] | null }>(`/agents/outbox?${q}`).then((r) => ({ ...r, outbox: r.outbox ?? [] }));
}

export function sendMessage(id: string, clientId: string, text: string) {
  return api<SendResult>(`${agentPath(id)}/messages`, { method: "POST", json: { clientId, text, origin: "app" } });
}

export function markRead(id: string) {
  return api(`${agentPath(id)}/read`, { method: "POST" });
}

export function fetchHiddenSessions() {
  return api<{ sessions: AgentSession[] | null }>("/agents/hidden").then((r) => r.sessions ?? []);
}

/** The hub and the toasts, for the app; tests pass their own. */
export const personalHideDeps: HideDeps = {
  hide: hideSession,
  unhide: unhideSession,
  refresh: () => refreshAgentSessions(),
  notify: (text, tone, action) => toast(text, tone, action),
};

// Pages come back in position order with the odd swap: merge by externalId, newest copy wins, sort by position.
export function mergeMessages(a: AgentMessage[], b: AgentMessage[]): AgentMessage[] {
  const m = new Map<string, AgentMessage>();
  for (const x of [...a, ...b]) m.set(x.externalId, x);
  return [...m.values()].sort((x, y) => x.position - y.position || x.createTimeMs - y.createTimeMs);
}

/** An attachment's `url` when it is an absolute https:// address with a host and no credentials, else null: a
 *  `javascript:`, `data:`, `file:`, plain `http:` or relative value is never loaded or linked. */
export function safeAttachmentURL(raw: unknown): string | null {
  if (typeof raw !== "string" || !raw.trim()) return null;
  let u: URL;
  try {
    u = new URL(raw.trim());
  } catch {
    return null;
  }
  if (u.protocol !== "https:" || !u.hostname || u.username || u.password) return null;
  return u.href;
}

/** Whether an attachment's `kind` names an image: "image" or a MIME type under image/. */
export function isImageAttachmentKind(kind: unknown): boolean {
  if (typeof kind !== "string") return false;
  const k = kind.trim().toLowerCase();
  return k === "image" || k.startsWith("image/");
}

/** The name an attachment shows: the last part of its `name` (a source may send a whole path on its computer, which is
 *  never shown), else of its safe URL's path, else "". Control characters are dropped and the result is capped. */
export function attachmentName(name: unknown, url: string | null): string {
  const base = (s: string) => s.split(/[\\/]/).filter(Boolean).pop() ?? "";
  const clean = (s: string) => s.replace(/[\u0000-\u001f\u007f]/g, "").trim().slice(0, 200);
  const own = typeof name === "string" ? clean(base(name)) : "";
  if (own) return own;
  if (!url) return "";
  try {
    return clean(base(decodeURIComponent(new URL(url).pathname)));
  } catch {
    return clean(base(new URL(url).pathname));
  }
}

/** What a message says in the open: words, a reaction, an attachment. */
export type SaidBlock =
  | { kind: "text"; text: string }
  | { kind: "reaction"; emoji: string }
  | { kind: "attachment"; name: string; image: boolean; url: string | null };

/** What an agent did on the way: a thought, a tool call, what a tool answered, work in the background, or a block this
 *  page has no drawing for. Told in words and `name: value` lines, never as the block's JSON. */
export interface WorkStep {
  kind: "step";
  of: "thinking" | "tool" | "result" | "background" | "subagent" | "other";
  /** The tool's or the job's own name, or an unknown block's type in words; "" when `of` says it. */
  name: string;
  text: string;
  state: "" | "running" | "failed";
  fields: StepField[];
}
export interface StepField { name: string; value: string }

const STEP_OF: Record<string, WorkStep["of"]> = {
  thinking: "thinking", reasoning: "thinking", "redacted-thinking": "thinking",
  "tool-call": "tool", "tool-use": "tool", "tool-result": "result", "background-task": "background", subagent: "subagent",
};
/** Where a step keeps its words; the first that has any is its text. */
const WORDS = ["text", "summary", "thinking", "lastMessage", "output", "content", "message", "title", "description"];
/** Keys nobody reads: ids, and moments as bare numbers. */
const skipped = (key: string, value: unknown) => /^id$|(?:Id|ID|_id)$/.test(key) || (typeof value === "number" && /(?:At|_at|Ms|_ms)$/.test(key));
/** The most lines a step's fields take, and how deep they go: far past any call somebody reads, so an opened step shows
 *  all of it. What lies beyond is one "…", for an answer that would hold the page up. */
const FIELD_LINES = 500;
const FIELD_DEPTH = 32;

/** What a string spells as JSON, for the sources that send a tool's input or its answer so; undefined for words. */
function spelled(text: string): object | undefined {
  if (!/^\s*[[{]/.test(text)) return undefined;
  try {
    const value: unknown = JSON.parse(text);
    return value && typeof value === "object" ? value : undefined;
  } catch {
    return undefined;
  }
}

/** Adds a value as lines of its own words: `command: go test ./...`, `edits.0.path: a.go`. It is read no further than the
 *  step shows it. */
function addFields(lines: StepField[], value: unknown, name = "", depth = 0) {
  if (lines.length > FIELD_LINES) return;
  const inner = typeof value === "string" ? (spelled(value) ?? value) : value;
  if (inner === null || inner === undefined || inner === "") return;
  if (typeof inner !== "object") lines.push({ name, value: String(inner) });
  else if (Array.isArray(inner) && inner.every((x) => typeof x !== "object")) {
    if (inner.length) lines.push({ name, value: inner.join(", ") });
  } else if (depth === FIELD_DEPTH) lines.push({ name, value: "…" });
  else for (const [key, x] of Object.entries(inner)) addFields(lines, x, name ? `${name}.${key}` : key, depth + 1);
}

/** The words under a key: a string, or the texts of a list of text blocks (a tool's answer in some sources). */
function wordsOf(value: unknown): string {
  if (typeof value === "string") return value.trim();
  if (!Array.isArray(value) || !value.length) return "";
  const texts = value.map((x) => (x && typeof x === "object" ? (x as { text?: unknown }).text : undefined));
  return texts.every((x) => typeof x === "string") ? texts.join("\n").trim() : "";
}

function stepOf(b: AgentBlock, of: WorkStep["of"]): WorkStep {
  const said = WORDS.find((key) => wordsOf(b[key]));
  const words = said ? wordsOf(b[said]) : "";
  const named = ["name", "label"].find((key) => typeof b[key] === "string" && String(b[key]).trim());
  const answer = spelled(words);
  const told = new Set(["type", "status", "state", "input", said, named]);
  const rest = Object.fromEntries(Object.entries(b).filter(([key, value]) => !told.has(key) && !skipped(key, value)));
  const fields: StepField[] = [];
  // a thought is its words: what else its block holds is the model's signature
  if (of !== "thinking") for (const x of [answer, b.input, rest]) addFields(fields, x);
  const state = String(b.status ?? b.state ?? "");
  return {
    kind: "step", of,
    name: named ? String(b[named]).trim() : of === "other" ? String(b.type ?? "").replace(/[-_]+/g, " ").trim() : "",
    text: answer ? "" : words,
    state: /fail|error/i.test(state) ? "failed" : /^(?:running|working|in[-_ ]progress|pending|started)$/i.test(state) ? "running" : "",
    fields: fields.length > FIELD_LINES ? [...fields.slice(0, FIELD_LINES), { name: "", value: "…" }] : fields,
  };
}

/** How the page reads a block, given its message's role: a source may say by the role alone that the words are a thought
 *  (Orca's "reasoning") or a tool's answer. Whatever is no known block is a step. */
export function blockView(b: AgentBlock, role = "assistant"): SaidBlock | WorkStep {
  const type = String(b.type ?? "").replaceAll("_", "-");
  if (type === "text" && typeof b.text === "string") {
    if (role === "reasoning" || role === "thinking") return stepOf(b, "thinking");
    return role === "tool" ? stepOf(b, "result") : { kind: "text", text: b.text };
  }
  if (type === "reaction" && typeof b.emoji === "string" && b.emoji) return { kind: "reaction", emoji: b.emoji };
  // a picture sent to an Orca chat is only its place on that computer: its name is all there is to show
  const picture = type === "image-ref";
  if (type === "attachment" || picture) {
    const url = safeAttachmentURL(b.url);
    return { kind: "attachment", name: attachmentName(b.name ?? b.path, url), image: picture || isImageAttachmentKind(b.kind), url };
  }
  return stepOf(b, STEP_OF[type] ?? "other");
}

/** Everything an agent did on the way in one turn. A step's `key` is its message and its place there: by it an opened
 *  line stays open while its turn grows, at either end. */
export type TurnWork = { kind: "tool"; steps: { key: string; step: WorkStep }[] };
/** A row of the page: a message and what it draws, in order: its own words, and its turn's work if that began in it. */
export type PageRow = { m: AgentMessage; parts: (SaidBlock | TurnWork)[] };

/** Text or a thought without words: nothing said, no thought. */
const blank = (v: SaidBlock | WorkStep) => (v.kind === "text" || (v.kind === "step" && v.of === "thinking")) && !v.text.trim();

/** The page's rows, in order. A turn runs from one thing the user said to the next, and all its steps are one part, where
 *  the first of them came (super rule 2); every message keeps its own words. A message with neither has no row. */
export function pageRows(messages: readonly AgentMessage[]): PageRow[] {
  let work: TurnWork | undefined;
  return messages.map((m) => {
    const read = (m.blocks ?? []).map((b) => blockView(b, m.role));
    // some sources send a tool's answer under the user's name: that is still the same turn
    if (m.role === "user" && read.some((v) => v.kind !== "step" && !blank(v))) work = undefined;
    const parts: PageRow["parts"] = [];
    for (const [i, v] of read.entries()) {
      if (blank(v)) continue;
      if (v.kind !== "step") {
        parts.push(v);
        continue;
      }
      if (!work) parts.push((work = { kind: "tool", steps: [] }));
      work.steps.push({ key: `${m.externalId}/${i}`, step: v });
    }
    return { m, parts };
  }).filter((row) => row.parts.length);
}

export function onAgentsChanged(l: (ids: string[]) => void) {
  changedListeners.add(l);
  return () => {
    changedListeners.delete(l);
  };
}

export function setLocalRead(id: string) {
  if (list.sessions.some((s) => s.id === id && s.unreadCount)) emit({ sessions: list.sessions.map((s) => (s.id === id ? { ...s, unreadCount: 0 } : s)) });
}

export const GROUP_LABEL: Record<GroupBy, string> = { date: t("lib-agents.group_date"), provider: t("lib-agents.group_provider"), none: t("lib-agents.group_none") };
export const SORT_LABEL: Record<SortBy, string> = { updated: t("lib-agents.sort_updated"), unread: t("lib-agents.sort_unread"), name: t("lib-agents.sort_name") };
export const SHOW_LABEL: Record<ShowMode, string> = { all: t("lib-agents.show_all"), unread: t("lib-agents.show_unread"), sendable: t("lib-agents.show_sendable") };

export function assignSection(p: AgentPrefs, id: string, section: string | null): AgentPrefs {
  const assign = { ...p.assign };
  if (section) assign[id] = section;
  else delete assign[id];
  return { ...p, assign };
}
export function addSection(p: AgentPrefs, name: string, id = `s${Date.now().toString(36)}`): AgentPrefs {
  return { ...p, sections: [...p.sections, { id, name: name.trim() }] };
}
// "Reset to default" resets the view only; pins and sections stay.
export const resetView = (p: AgentPrefs): AgentPrefs => ({ ...p, view: {} });
export function setView(p: AgentPrefs, patch: AgentListView): AgentPrefs {
  return { ...p, view: { ...p.view, ...patch } };
}
export function toggleProvider(p: AgentPrefs, provider: string): AgentPrefs {
  const cur = viewOf(p).providers;
  return setView(p, { providers: cur.includes(provider) ? cur.filter((x) => x !== provider) : [...cur, provider] });
}

export const agentPath = (id: string) => `/agents/sessions/${encodeURIComponent(id)}`;

// "Remove from list" (POST …/hide): the conversation stays in its source and comes back by itself when it gets a new
// message; …/unhide brings it back by hand. Hidden ones are left out of the list and its counts by the hub.
export function hideSession(id: string) {
  return api(`${agentPath(id)}/hide`, { method: "POST" });
}

export function unhideSession(id: string) {
  return api(`${agentPath(id)}/unhide`, { method: "POST" });
}
