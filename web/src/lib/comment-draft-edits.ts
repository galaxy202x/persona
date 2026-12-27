// Changing a comment that waits in the composer: for the cards that show and edit one, which load after the first screen.
import { clampComment } from "./comments";
import { getQuotes, putQuotes, removeQuote, type CommentImage } from "./drafts";

export function setCommentImages(key: string, id: string, update: (images: readonly CommentImage[]) => readonly CommentImage[]) {
  const st = getQuotes(key);
  const list = st.list.map((q) => q.id === id && q.comment ? { ...q, images: update(q.images ?? []) } : q);
  putQuotes(key, { ...st, list });
}

/** The note of a comment card; `done` closes it for writing. */
export function setNote(key: string, id: string, body: string, done = false) {
  const st = getQuotes(key);
  const list = st.list.map((q) => (q.id === id && q.comment ? { ...q, comment: { ...q.comment, body: clampComment(body) } } : q));
  putQuotes(key, done ? { list, editing: null, fresh: false } : { ...st, list });
}

/** Esc in a note: a new card goes, an older one goes back to the start of this edit. */
export function cancelNote(key: string, id: string, previous: string, images?: readonly CommentImage[]) {
  const st = getQuotes(key);
  if (st.fresh && st.editing === id) removeQuote(key, id);
  else {
    const list = st.list.map((q) => q.id === id && q.comment ? { ...q, images, comment: { ...q.comment, body: clampComment(previous) } } : q);
    putQuotes(key, { list, editing: null, fresh: false });
  }
}
