// Reads a hub hint wakes, shared by every view in this page that follows the same path (#15910). A busy fleet sends a
// `sessions_list` hint for every agent's update; a counts read that answered each one made a request per hint per open
// list, so the browser's requests rose with the socket's frames. Here one path has one reader: the first hint after a
// quiet stretch reads at once, the hints of the next window share one read at its end, and a hint that lands while a
// read is out gets one trailing read after it, so the last change of a burst is always read. Every follower of the
// path gets each answer.
import { api, credentialOwner, getToken, isAppTooOld, onCredentialChange } from "./api";
import { isResumed } from "./reconnect";
import { onShownHint } from "./shown-hints";
import { onHubEvent } from "./store";
import { documentPage } from "./visible-poll";

type Page = typeof documentPage;

interface Follower { value: (v: unknown) => void; error: (e: unknown) => void }
type ReadResult = { value: unknown } | { error: unknown };

interface Reader {
  path: string;
  followers: Set<Follower>;
  controller: AbortController;
  page: Page;
  /** Bumped on credential changes to fence late responses from prior accounts. */
  generation: number;
  /** When the last read came back (0 before the first): the window counts from there, so a slow hub still gets a
   *  quiet stretch between a burst's reads. */
  doneAt: number;
  reading: boolean;
  /** A hint came while the read was out: read once more after it. */
  dirty: boolean;
  /** Refresh when the page is shown again (deferred while hidden). */
  refreshOnShow: boolean;
  timer?: ReturnType<typeof setTimeout>;
  retryTimer?: ReturnType<typeof setTimeout>;
  last?: ReadResult;
  off: () => void;
}

/** The hints of one window share one read: the same window as a SessionList's (`invalidate` in lib/session-list.ts). */
export const HINT_WINDOW_MS = 2_000;
const RETRY_MS = 5_000;

const readers = new Map<string, Reader>();
let credentialWatched = false;

function keyOf(event: string, path: string): string { return `${event}\u0000${path}`; }

function resetReaderForCredential(key: string, reader: Reader): void {
  reader.generation++;
  reader.controller.abort();
  reader.controller = new AbortController();
  clearTimeout(reader.timer);
  reader.timer = undefined;
  clearTimeout(reader.retryTimer);
  reader.retryTimer = undefined;
  reader.reading = false;
  reader.dirty = false;
  reader.doneAt = 0;
  reader.last = undefined;
  if (!reader.followers.size || readers.get(key) !== reader) return;
  const hasToken = typeof getToken === "function" ? Boolean(getToken()) : false;
  if (!hasToken) {
    reader.refreshOnShow = false;
    return;
  }
  if (reader.page.visible()) {
    reader.refreshOnShow = false;
    read(key, reader, reader.path);
  } else {
    reader.refreshOnShow = true;
  }
}

function ensureCredentialWatch(): void {
  if (credentialWatched) return;
  credentialWatched = true;
  if (typeof credentialOwner === "function") credentialOwner();
  if (typeof onCredentialChange === "function") {
    onCredentialChange(() => {
      for (const [key, reader] of [...readers.entries()]) {
        resetReaderForCredential(key, reader);
      }
    });
  }
}

function read(key: string, reader: Reader, path: string): void {
  clearTimeout(reader.timer);
  reader.timer = undefined;
  clearTimeout(reader.retryTimer);
  reader.retryTimer = undefined;
  if (readers.get(key) !== reader || isAppTooOld()) return;
  const gen = reader.generation;
  const owner = typeof credentialOwner === "function" ? credentialOwner() : "";
  const { signal } = reader.controller;
  reader.reading = true;
  reader.dirty = false;
  const settle = (last: ReadResult) => {
    if (readers.get(key) !== reader || reader.generation !== gen) return;
    if (typeof credentialOwner === "function" && credentialOwner() !== owner) return;
    reader.reading = false;
    reader.doneAt = Date.now();
    reader.last = last;
    for (const follower of [...reader.followers]) {
      if (readers.get(key) !== reader || reader.generation !== gen) return;
      if (!reader.followers.has(follower)) continue;
      if ("value" in last) follower.value(last.value);
      else follower.error(last.error);
    }
    if (readers.get(key) !== reader || reader.generation !== gen) return;
    if (isAppTooOld()) {
      reader.dirty = false;
      return;
    }
    if (reader.dirty) {
      if (reader.page.visible()) hint(key, reader, path);
      else {
        reader.dirty = false;
        reader.refreshOnShow = true;
      }
    } else if ("error" in last && reader.page.visible()) {
      reader.retryTimer = setTimeout(() => {
        reader.retryTimer = undefined;
        if (readers.get(key) === reader && reader.generation === gen && reader.page.visible() && !isAppTooOld()) {
          read(key, reader, path);
        }
      }, RETRY_MS);
    }
  };
  void api<unknown>(path, { signal }).then((value) => settle({ value }), (error: unknown) => {
    if (signal.aborted) return;
    settle({ error });
  });
}

function hint(key: string, reader: Reader, path: string): void {
  if (readers.get(key) !== reader) return;
  if (reader.reading) { reader.dirty = true; return; }
  if (reader.timer !== undefined) return; // the window's read is set already: this hint shares it
  const wait = reader.doneAt + HINT_WINDOW_MS - Date.now();
  if (wait <= 0) read(key, reader, path);
  else reader.timer = setTimeout(() => {
    reader.timer = undefined;
    if (readers.get(key) === reader) read(key, reader, path);
  }, wait);
}

/** Follow `path`'s answer, read now (or, when another view already follows it, its last answer at once and a read
 *  within the window) and after each `event` hint, shared as above. Failed reads retry while visible. A fresh socket
 *  baseline also refreshes the read, since missed hints will not replay. Hints while hidden wait for the page to be
 *  shown (`onShownHint`). The last follower to leave cancels pending work. */
export function followHinted<T>(event: string, path: string, value: (v: T) => void, error: (e: unknown) => void, page: Page = documentPage): () => void {
  ensureCredentialWatch();
  const key = keyOf(event, path);
  const follower: Follower = { value: value as (v: unknown) => void, error };
  let reader = readers.get(key);
  if (!reader) {
    const created: Reader = {
      path,
      followers: new Set(),
      controller: new AbortController(),
      page,
      generation: 0,
      doneAt: 0,
      reading: false,
      dirty: false,
      refreshOnShow: false,
      off: () => {},
    };
    readers.set(key, created);
    const offHint = onShownHint(event, () => hint(key, created, path), page);
    const failed = () => created.last !== undefined && "error" in created.last;
    const offHello = onHubEvent("hello", (msg) => {
      const resumed = isResumed(msg);
      if (!page.visible()) {
        created.refreshOnShow ||= !resumed;
      } else if (!resumed || (failed() && !created.reading)) {
        hint(key, created, path);
      }
    });
    const offPage = page.subscribe(() => {
      if (!page.visible()) {
        if (created.timer !== undefined) {
          clearTimeout(created.timer);
          created.timer = undefined;
          created.refreshOnShow = true;
        }
        clearTimeout(created.retryTimer);
        created.retryTimer = undefined;
        return;
      }
      if (created.refreshOnShow || (failed() && !created.reading)) {
        created.refreshOnShow = false;
        hint(key, created, path);
      }
    });
    created.off = () => { offHint(); offHello(); offPage(); };
    created.followers.add(follower);
    read(key, created, path);
    reader = created;
  } else {
    reader.followers.add(follower);
    const last = reader.last;
    if (last) {
      if ("value" in last) follower.value(last.value);
      else follower.error(last.error);
    }
    // a read out now answers this follower too. Otherwise a failed last read (a Retry) is read again at once, and a
    // last answer that may be a window old gets one more read, shared with the others and inside the window.
    if (readers.get(key) === reader && !reader.reading) {
      if (last && "error" in last) read(key, reader, path);
      else hint(key, reader, path);
    }
  }
  const held = reader;
  return () => {
    if (!held.followers.delete(follower) || held.followers.size) return;
    if (readers.get(key) === held) readers.delete(key);
    clearTimeout(held.timer);
    held.timer = undefined;
    clearTimeout(held.retryTimer);
    held.retryTimer = undefined;
    held.controller.abort();
    held.off();
  };
}
