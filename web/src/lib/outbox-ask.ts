// Sends that later pages and dialogs hand to the outbox: a question for Persona, a handoff, a start. The outbox itself is outbox.ts.
import { credentialOwner } from "./api";
import type { Seen } from "./echo";
import { uuid } from "./format";
import { chosenManager, noteConversation, otherManager } from "./manager-choice";
import { beginMessageSend } from "./message-send";
import { lastUsers, outboxKey, noteWritten, write, list, deliver, update, homes, type OutboxImage, type OutboxEntry } from "./outbox";

/** What the chat showed last of its user messages, for a receipt check (outbox-receipts.ts). */
export const usersShown = (mid: string, sid: string): Seen[] => lastUsers.get(outboxKey(mid, sid)) ?? [];

/** Shows the message in that conversation and sends it; false when it didn't go (the bubble says why). */
export function sendToSession(mid: string, sid: string, out: { text: string; images?: OutboxImage[] }, opts: { launcher?: string; model?: string } = {}): Promise<boolean> {
  return queueToSession(mid, sid, out, opts).sent;
}

/** sendToSession, also naming the entry it made: for a place that offers its own retry of it (the overview's Continue). */
export function queueToSession(mid: string, sid: string, out: { text: string; images?: OutboxImage[] }, opts: { launcher?: string; model?: string } = {}): { id: string; sent: Promise<boolean> } {
  const key = outboxKey(mid, sid);
  const e: OutboxEntry = { id: uuid(), text: out.text, images: out.images ?? [], at: Date.now(), state: "sending", launcher: opts.launcher, model: opts.model };
  const flight = beginMessageSend(mid, sid, e.id, e.text, { hasImages: e.images.length > 0 });
  noteWritten(e.id, e.at);
  write(key, [...list(key), e]);
  return { id: e.id, sent: deliver(mid, sid, e, undefined, flight) };
}

/** Shows an accepted Inbox turn until its manager confirms delivery. */
export function notePendingHandoff(mid: string, sid: string, id: string, text: string, inboxItemId: string, images?: OutboxImage[]) {
  const key = outboxKey(mid, sid);
  write(key, [...list(key), { id, text, images: images ?? [], inboxItemId, at: Date.now(), state: "sending" }]);
  return (sent: boolean) => {
    if (sent) update(key, id, { state: "sent", acceptedAt: Date.now() });
    else write(key, list(key).filter((entry) => entry.id !== id));
  };
}

/** A message that already went in another way (the prompt that started a conversation): its bubble until the transcript has it. */
export function noteSent(mid: string, sid: string, out: { text: string; images?: OutboxImage[]; inboxItemId?: string }) {
  const key = outboxKey(mid, sid);
  write(key, [...list(key), {
    id: uuid(), wordsOnly: true, text: out.text, images: out.images ?? [], inboxItemId: out.inboxItemId, at: Date.now(), state: "sent",
  }]);
}

/** Ask Persona loads its manager/op-id orchestration only when the owner uses it. */
export function askPersona(text: string): Promise<void> {
  const context = { credential: credentialOwner(), manager: chosenManager() ?? undefined, opId: uuid() };
  return import("./ask-persona").then((m) => m.askPersona(text, context));
}

/** owner's conversation sid, on computer machine (owner none: the default's): its requests go to owner, and its page
 *  shows it on that computer, whichever assistant is current. */
export function adoptConversation(owner: string | undefined, sid: string, machine: string) {
  noteConversation(sid, otherManager(owner));
  if (sid && machine) homes.set(sid, { machine, manager: owner });
}
