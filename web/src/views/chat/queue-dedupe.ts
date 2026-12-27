import { engineSwitchOf } from "../../lib/engine-switch";
import { parseQueued } from "../../lib/queue-parse";
import { isOwnMessage, parseUserText, type AttachedFile, type ChatLine, type Segment, type UserMessage } from "../../lib/turns";

/** Reliable client ids already drawn as transcript bubbles. A merged record keeps several sends in rawInput blocks
 *  while the segment's own client_msg_id holds only the first one. */
export function echoedMessageIds(segments: readonly Segment[]): Set<string> {
  const ids = new Set<string>();
  for (const seg of segments) {
    const user = seg.user;
    if (!user || user.injected) continue;
    if (user.client_msg_id) ids.add(user.client_msg_id);
    for (const block of user.rawInput ?? []) {
      if (block.client_msg_id) ids.add(block.client_msg_id);
    }
  }
  return ids;
}

const CUT_NOTE = /\n…（已截断[\s\S]*$/;
const ELLIPSIS = /(?:\.{3}|…)$/;

function normalize(text: string): string {
  return text.replace(CUT_NOTE, "").replace(/\s+/g, " ").trim();
}

// Only the shorter text can authorize a prefix match, and only with an explicit cut marker.
function clippedPrefix(raw: string, text: string, other: string): boolean {
  if (!CUT_NOTE.test(raw) && !ELLIPSIS.test(text)) return false;
  const prefix = text.replace(ELLIPSIS, "");
  return [...prefix].length >= 8 && other.startsWith(prefix);
}

export function sameWords(a: string, b: string): boolean {
  const x = normalize(a);
  const y = normalize(b);
  return x === y || clippedPrefix(a, x, y) || clippedPrefix(b, y, x);
}

function fileKeys(files: readonly AttachedFile[]): string[] {
  return files.map((f) => `${f.kind}:${f.path}`).sort();
}

// The row's contexts, less the ones segments() keeps out of a message's.
function sameContexts(raw: string, contexts: UserMessage["contexts"]): boolean {
  const queued = parseUserText(raw).contexts.filter((c) => c.kind !== "message-source" && !engineSwitchOf(c));
  const key = ({ kind, title, url, attrs }: UserMessage["contexts"][number]) => JSON.stringify([kind, title ?? "", url ?? "", attrs ?? {}]);
  return queued.length === contexts.length && queued.every((c, i) => key(c) === key(contexts[i]) && sameWords(c.text, contexts[i].text));
}

export function queuedRowMatchesMessage(raw: string, msg: UserMessage): boolean {
  const row = parseQueued(raw);
  const photos = msg.photos ?? [];
  if (row.photos.length !== photos.length + msg.images.length || !photos.every((p) => row.photos.includes(p))) return false;
  const files = fileKeys(msg.files ?? []);
  const queuedFiles = fileKeys(row.files);
  if (files.length !== queuedFiles.length || files.some((key, i) => key !== queuedFiles[i])) return false;
  if (!sameContexts(raw, msg.contexts)) return false;
  // Blank the stand-in words on both sides for the same attachments.
  const carried = row.photos.length + files.length + row.contexts.length;
  const text = parseQueued(msg.text, carried).text;
  return Boolean(text || carried) && sameWords(row.text, text);
}

/** The waiting messages the queue strip still shows: each row stands for one message, the newest first, as the queue
 *  sends its oldest row first. Only their delivery note depends on this, never a row. */
export function messagesInQueue(rows: readonly string[], lines: readonly ChatLine[]): string[] {
  const left = rows.slice();
  const ids: string[] = [];
  for (let i = lines.length - 1; i >= 0 && left.length; i--) {
    const line = lines[i];
    if (line.kind !== "segment") continue;
    const { user, turnWaiting, steps, answer } = line.seg;
    if (!user?.queued || !isOwnMessage(user) || !(line.live || turnWaiting) || steps.length || answer) continue;
    const at = left.findLastIndex((raw) => queuedRowMatchesMessage(raw, user));
    if (at < 0) continue;
    left.splice(at, 1);
    ids.push(user.id);
  }
  return ids;
}
