// Holding noVNC's framebuffer update requests while the live screen's video shows (#6558), as the iPhone holds its RFB
// client's: Screen Sharing then encodes nothing for a picture nobody sees. noVNC has no API for it; every request goes
// through its static `RFB.messages.fbUpdateRequest(sock, …)`, so a wrapper drops the requests of a held connection and,
// when the hold ends, sends the last one it dropped, which starts noVNC's request loop again and lets the picture catch
// up. A noVNC without that function (another version) can't be held: video still shows, and RFB keeps updating
// underneath, more bandwidth for the same picture. The class is the connection's own (`rfb.constructor`), so this chunk
// doesn't import noVNC (it stays in the screen page's chunk).

type Request = (sock: unknown, incremental: boolean, x?: number, y?: number, w?: number, h?: number) => void;
type Messages = { fbUpdateRequest?: Request };
type HoldState = { last: [unknown, boolean, ...unknown[]] | null; needsFull: boolean };

const holds = new WeakMap<object, HoldState>();
const originals = new WeakMap<Messages, Request>();

function messages(rfb: object): Messages | null {
  const m = (rfb.constructor as { messages?: Messages } | undefined)?.messages;
  return m && typeof m.fbUpdateRequest === "function" ? m : null;
}

function install(m: Messages): Request | null {
  const existing = originals.get(m);
  if (existing) return existing;
  const send = m.fbUpdateRequest;
  if (!send) return null;
  originals.set(m, send);
  m.fbUpdateRequest = function (this: unknown, sock: unknown, incremental: boolean, ...rest: unknown[]) {
    const held = sock && typeof sock === "object" ? holds.get(sock) : undefined;
    if (held) {
      if (!incremental) held.needsFull = true;
      held.last = [sock, incremental, ...rest];
      return;
    }
    return send.call(this, sock as never, incremental, ...(rest as [number?, number?, number?, number?]));
  };
  return send;
}

/** Holds (or releases) `rfb`'s update requests. False when this noVNC can't be held, and nothing is changed. */
export function holdUpdates(rfb: object, on: boolean): boolean {
  const sock = (rfb as { _sock?: unknown })._sock;
  const m = messages(rfb);
  if (!m || !sock || typeof sock !== "object") return false;
  const original = install(m);
  if (!original) return false;
  if (on) {
    if (!holds.has(sock)) holds.set(sock, { last: null, needsFull: false });
    return true;
  }
  const held = holds.get(sock);
  holds.delete(sock);
  if (held?.last) {
    const [target, incremental, ...rest] = held.last;
    original.apply(m, [target, held.needsFull ? false : incremental, ...rest] as never);
  }
  return true;
}
