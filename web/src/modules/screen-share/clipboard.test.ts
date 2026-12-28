// @vitest-environment jsdom
// The clipboard between the browser and the live screen (#34991): what the remote copies lands here, Ctrl/Cmd+V sends
// this clipboard before V reaches the remote, and a refused write waits for the next gesture.
import { describe, expect, it, vi } from "vitest";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { clipboardSync, GESTURE_RETRY_MS, isPasteKey, PASTE_DELAY_MS, PASTE_WAIT_MS, pasteCatcher, type ClipboardRFB, type ClipboardState, type LocalClipboard } from "./clipboard";

class FakeRFB extends EventTarget implements ClipboardRFB {
  pasted: string[] = [];
  keys: [number, string | null, boolean | undefined][] = [];
  log: string[] = [];
  clipboardPasteFrom(text: string) {
    this.pasted.push(text);
    this.log.push(`paste:${text}`);
  }
  sendKey(keysym: number, code: string | null, down?: boolean) {
    this.keys.push([keysym, code, down]);
    this.log.push(`key:${keysym.toString(16)}`);
  }
  copy(text: string) {
    this.dispatchEvent(new CustomEvent("clipboard", { detail: { text } }));
  }
}

const flush = async () => {
  for (let i = 0; i < 5; i++) await Promise.resolve();
};
const keydown = (init: KeyboardEventInit) => new KeyboardEvent("keydown", { code: "KeyV", key: "v", ...init });

function setup(local: LocalClipboard, opts: { control?: boolean; catchPaste?: () => Promise<string | null> } = {}) {
  const rfb = new FakeRFB();
  const states: ClipboardState[] = [];
  let control = opts.control ?? true;
  const waits: number[] = [];
  const sync = clipboardSync({
    rfb,
    local,
    inControl: () => control,
    onState: (s) => states.push(s),
    catchPaste: opts.catchPaste,
    wait: async (ms) => void waits.push(ms),
  });
  return { rfb, sync, states, waits, last: () => states.at(-1)!, setControl: (on: boolean) => (control = on) };
}

describe("isPasteKey", () => {
  it("is Ctrl+V or Cmd+V, with Shift too, never with Alt or bare", () => {
    expect(isPasteKey({ code: "KeyV", key: "v", ctrlKey: true, metaKey: false, altKey: false })).toBe(true);
    expect(isPasteKey({ code: "KeyV", key: "v", ctrlKey: false, metaKey: true, altKey: false })).toBe(true);
    expect(isPasteKey({ code: "KeyV", key: "V", ctrlKey: true, metaKey: false, altKey: false })).toBe(true);
    // a layout where V sits elsewhere still says key "v"
    expect(isPasteKey({ code: "Period", key: "v", ctrlKey: true, metaKey: false, altKey: false })).toBe(true);
    expect(isPasteKey({ code: "KeyV", key: "v", ctrlKey: false, metaKey: false, altKey: false })).toBe(false);
    expect(isPasteKey({ code: "KeyV", key: "v", ctrlKey: true, metaKey: false, altKey: true })).toBe(false);
    expect(isPasteKey({ code: "KeyC", key: "c", ctrlKey: true, metaKey: false, altKey: false })).toBe(false);
  });
});

describe("remote → this clipboard", () => {
  it("writes what the remote copies, UTF-8 included, and says it is here", async () => {
    const write = vi.fn(async () => {});
    const { rfb, last } = setup({ write });
    rfb.copy("héllo 中文 🙂");
    expect(last()).toMatchObject({ remote: "héllo 中文 🙂", copied: false });
    await flush();
    expect(write).toHaveBeenCalledWith("héllo 中文 🙂");
    expect(last()).toMatchObject({ remote: "héllo 中文 🙂", copied: true });
  });

  it("writes a refused text on the next gesture on the screen, once, and not after GESTURE_RETRY_MS", async () => {
    let allowed = false;
    const write = vi.fn(async () => {
      if (!allowed) throw new DOMException("no gesture", "NotAllowedError");
    });
    let t = 1000;
    const rfb = new FakeRFB();
    const states: ClipboardState[] = [];
    const sync = clipboardSync({ rfb, local: { write }, inControl: () => true, onState: (s) => states.push(s), now: () => t });
    rfb.copy("late write");
    await flush();
    expect(states.at(-1)?.copied).toBe(false);
    allowed = true; // a click: the browser lets the page write now
    sync.gesture();
    await flush();
    expect(write).toHaveBeenLastCalledWith("late write");
    expect(states.at(-1)?.copied).toBe(true);
    sync.gesture();
    expect(write).toHaveBeenCalledTimes(2); // once only

    allowed = false;
    rfb.copy("too old");
    await flush();
    t += GESTURE_RETRY_MS + 1;
    allowed = true;
    sync.gesture();
    await flush();
    expect(write).toHaveBeenCalledTimes(3); // the refused try only: something may have been copied here since
    expect(states.at(-1)?.copied).toBe(false);
  });

  it("a browser with no Async Clipboard keeps the text, not copied", async () => {
    const { rfb, sync, last } = setup({});
    rfb.copy("x");
    await flush();
    sync.gesture();
    await flush();
    expect(last()).toMatchObject({ remote: "x", copied: false });
  });

  it("stops listening when stopped", async () => {
    const { rfb, sync, states } = setup({ write: async () => {} });
    sync.stop();
    rfb.copy("late");
    await flush();
    expect(states).toEqual([]);
  });
});

describe("this clipboard → remote", () => {
  it("Ctrl+V reads this clipboard, sends it, waits, then presses V on the remote", async () => {
    const { rfb, sync, waits } = setup({ read: async () => "from here" });
    expect(sync.key(keydown({ ctrlKey: true }))).toBe("taken");
    await flush();
    expect(rfb.log).toEqual(["paste:from here", "key:76"]);
    expect(rfb.keys).toEqual([[0x76, "KeyV", undefined]]);
    expect(waits).toEqual([PASTE_DELAY_MS]);
  });

  it("Ctrl+Shift+V presses Shift's V, and text the remote already holds is not sent again", async () => {
    const { rfb, sync, waits } = setup({ read: async () => "same", write: async () => {} });
    rfb.copy("same");
    expect(sync.key(keydown({ ctrlKey: true, shiftKey: true, key: "V" }))).toBe("taken");
    await flush();
    expect(rfb.pasted).toEqual([]);
    expect(rfb.keys).toEqual([[0x56, "KeyV", undefined]]);
    expect(waits).toEqual([]);
  });

  it("sends local text again after the remote copied something else", async () => {
    let local = "A";
    const { rfb, sync } = setup({ read: async () => local, write: async () => {} });
    sync.key(keydown({ ctrlKey: true }));
    await flush();
    rfb.copy("B");
    local = "A";
    sync.key(keydown({ ctrlKey: true }));
    await flush();
    expect(rfb.pasted).toEqual(["A", "A"]);
  });

  it("a refused read still presses V (the remote pastes its own clipboard)", async () => {
    const { rfb, sync } = setup({
      read: async () => {
        throw new DOMException("denied", "NotAllowedError");
      },
    });
    expect(sync.key(keydown({ metaKey: true }))).toBe("taken");
    await flush();
    expect(rfb.pasted).toEqual([]);
    expect(rfb.keys).toEqual([[0x76, "KeyV", undefined]]);
  });

  it("leaves the key alone view only, for other keys, and where nothing can be read", () => {
    const viewOnly = setup({ read: async () => "x" }, { control: false });
    expect(viewOnly.sync.key(keydown({ ctrlKey: true }))).toBe(false);
    const other = setup({ read: async () => "x" });
    expect(other.sync.key(keydown({ ctrlKey: true, code: "KeyC", key: "c" }))).toBe(false);
    expect(other.sync.key(new KeyboardEvent("keyup", { code: "KeyV", key: "v", ctrlKey: true }))).toBe(false);
    const none = setup({});
    expect(none.sync.key(keydown({ ctrlKey: true }))).toBe(false);
  });

});

describe("the browser's own paste", () => {
  it("takes the text the native paste carries, with no read and no prompt, and leaves the key's default to the browser", async () => {
    const read = vi.fn(async () => "never asked");
    const { rfb, sync } = setup({ read }, { catchPaste: async () => "pasted natively" });
    expect(sync.key(keydown({ ctrlKey: true }))).toBe("native");
    await flush();
    expect(read).not.toHaveBeenCalled();
    expect(rfb.log).toEqual(["paste:pasted natively", "key:76"]);
  });

  it("falls back to the Async Clipboard read when no paste came", async () => {
    const { rfb, sync } = setup({ read: async () => "read instead" }, { catchPaste: async () => null });
    expect(sync.key(keydown({ ctrlKey: true }))).toBe("native");
    await flush();
    expect(rfb.pasted).toEqual(["read instead"]);
  });
});

describe("pasteCatcher", () => {
  it("focuses a hidden box at once, resolves with the pasted text, removes it and gives focus back", async () => {
    const refocus = vi.fn();
    const caught = pasteCatcher(document, refocus)();
    const box = document.activeElement as HTMLTextAreaElement;
    expect(box.tagName).toBe("TEXTAREA");
    const paste = new Event("paste", { cancelable: true }) as Event & { clipboardData: { getData: (t: string) => string } };
    paste.clipboardData = { getData: (t) => (t === "text/plain" ? "native text" : "") };
    box.dispatchEvent(paste);
    expect(await caught).toBe("native text");
    expect(paste.defaultPrevented).toBe(true);
    expect(box.isConnected).toBe(false);
    expect(refocus).toHaveBeenCalledOnce();
  });

  it("resolves null when no paste comes in time", async () => {
    vi.useFakeTimers();
    try {
      const refocus = vi.fn();
      const caught = pasteCatcher(document, refocus)();
      vi.advanceTimersByTime(PASTE_WAIT_MS);
      expect(await caught).toBeNull();
      expect(refocus).toHaveBeenCalledOnce();
      expect(document.querySelector("textarea")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("pull on coming back", () => {
  it("sends changed text only where reading needs no prompt", async () => {
    const read = vi.fn(async () => "copied elsewhere");
    const granted = setup({ read, readAllowed: async () => true });
    await granted.sync.pull();
    expect(granted.rfb.pasted).toEqual(["copied elsewhere"]);
    await granted.sync.pull();
    expect(granted.rfb.pasted).toEqual(["copied elsewhere"]); // unchanged: not sent twice

    const read2 = vi.fn(async () => "x");
    const prompt = setup({ read: read2, readAllowed: async () => false });
    await prompt.sync.pull();
    expect(read2).not.toHaveBeenCalled(); // never a permission prompt or paste popup by itself
    expect(prompt.rfb.pasted).toEqual([]);
  });

  it("does nothing view only, and never echoes the remote's own text back", async () => {
    const viewOnly = setup({ read: async () => "x", readAllowed: async () => true }, { control: false });
    await viewOnly.sync.pull();
    expect(viewOnly.rfb.pasted).toEqual([]);

    const echo = setup({ read: async () => "remote text", readAllowed: async () => true, write: async () => {} });
    echo.rfb.copy("remote text");
    await flush();
    await echo.sync.pull();
    expect(echo.rfb.pasted).toEqual([]);
  });

  it("ignores stale remote write failures/resolutions when the same text is copied again", async () => {
    const writes: Array<{ text: string; resolve: () => void; reject: (err: Error) => void }> = [];
    const write = vi.fn(
      (text: string) =>
        new Promise<void>((resolve, reject) => {
          writes.push({ text, resolve, reject });
        }),
    );
    const { rfb, sync, last } = setup({ write });

    // First remote copy of "A" stays pending while "B" and a fresh "A" succeed.
    rfb.copy("A");
    rfb.copy("B");
    writes[1]!.resolve();
    rfb.copy("A");
    writes[2]!.resolve();
    await flush();
    expect(last()).toMatchObject({ remote: "A", copied: true });

    // Stale first write("A") now rejects: it must not re-arm pending or trigger a gesture overwrite.
    writes[0]!.reject(new Error("stale refusal"));
    await flush();
    sync.gesture();
    await flush();
    expect(write).toHaveBeenCalledTimes(3);

    // Stale gesture write must not mark a newer uncopied remote copy of the same text as copied.
    rfb.copy("C");
    writes[3]!.reject(new Error("no gesture"));
    await flush();
    sync.gesture(); // writes[4] pending for first "C"
    rfb.copy("D");
    writes[5]!.resolve();
    rfb.copy("C"); // writes[6] still pending
    await flush();
    expect(last()).toMatchObject({ remote: "C", copied: false });
    writes[4]!.resolve();
    await flush();
    expect(last()).toMatchObject({ remote: "C", copied: false });
  });

  it("does not invoke local.read() if stopped or switched view-only while awaiting catchPaste or readAllowed", async () => {
    const read = vi.fn(async () => "secret");
    let resolveCatch!: (value: string | null) => void;
    const { rfb, sync, setControl } = setup(
      { read },
      { catchPaste: () => new Promise<string | null>((r) => { resolveCatch = r; }) },
    );
    expect(sync.key(keydown({ ctrlKey: true }))).toBe("native");
    setControl(false);
    resolveCatch(null);
    await flush();
    expect(read).not.toHaveBeenCalled();
    expect(rfb.pasted).toEqual([]);
    expect(rfb.keys).toEqual([]);

    const read2 = vi.fn(async () => "secret");
    let resolveAllowed!: (value: boolean) => void;
    const pulled = setup({
      read: read2,
      readAllowed: () => new Promise<boolean>((r) => { resolveAllowed = r; }),
    });
    const pendingPull = pulled.sync.pull();
    pulled.sync.stop();
    resolveAllowed(true);
    await pendingPull;
    expect(read2).not.toHaveBeenCalled();
    expect(pulled.rfb.pasted).toEqual([]);
  });

  it("drops stale pull() completions superseded by a remote copy, Ctrl+V paste, or newer pull()", async () => {
    // 1) Remote copy arrives while pull() is awaiting local.read()
    const reads: Array<(v: string) => void> = [];
    const s1 = setup({
      readAllowed: async () => true,
      read: () => new Promise<string>((r) => { reads.push(r); }),
      write: async () => {},
    });
    const p1 = s1.sync.pull();
    await flush();
    expect(reads).toHaveLength(1);
    s1.rfb.copy("remote-fresh");
    await flush();
    reads[0]!("stale-local");
    await p1;
    expect(s1.rfb.pasted).toEqual([]);

    // 2) Overlapping pulls: pull #1 enters read(), then pull #2 finishes with "B" before pull #1 resolves with stale "A"
    const reads2: Array<(v: string) => void> = [];
    const s2 = setup({
      readAllowed: async () => true,
      read: () => new Promise<string>((r) => { reads2.push(r); }),
    });
    const pa = s2.sync.pull();
    await flush();
    expect(reads2).toHaveLength(1);
    const pb = s2.sync.pull();
    await flush();
    expect(reads2).toHaveLength(2);
    reads2[1]!("B");
    await pb;
    reads2[0]!("A");
    await pa;
    expect(s2.rfb.pasted).toEqual(["B"]);
  });

  it("fences overlapping Ctrl+V pastes so an older slow paste cannot clobber or double-press KeyV", async () => {
    const catches: Array<(v: string | null) => void> = [];
    const waitResolvers: Array<() => void> = [];
    const rfb = new FakeRFB();
    const sync = clipboardSync({
      rfb,
      local: { read: async () => "fallback" },
      inControl: () => true,
      catchPaste: () => new Promise<string | null>((r) => { catches.push(r); }),
      wait: () => new Promise<void>((r) => { waitResolvers.push(r); }),
    });

    expect(sync.key(keydown({ ctrlKey: true }))).toBe("native");
    expect(sync.key(keydown({ ctrlKey: true }))).toBe("native");
    expect(catches).toHaveLength(2);

    // Newer paste #2 resolves first with "B"
    catches[1]!("B");
    await flush();
    expect(rfb.pasted).toEqual(["B"]);
    expect(waitResolvers).toHaveLength(1);
    waitResolvers[0]!();
    await flush();
    expect(rfb.log).toEqual(["paste:B", "key:76"]);

    // Older paste #1 resolves late with stale "A": must NOT send "A" or inject a second KeyV
    catches[0]!("A");
    await flush();
    expect(rfb.pasted).toEqual(["B"]);
    expect(rfb.log).toEqual(["paste:B", "key:76"]);
  });

  it("cancels superseded or stopped pasteCatcher textareas without stealing focus or leaking DOM nodes", async () => {
    vi.useFakeTimers();
    try {
      const refocus = vi.fn();
      const catcher = pasteCatcher(document, refocus);
      const rfb = new FakeRFB();
      const sync = clipboardSync({
        rfb,
        local: {},
        inControl: () => true,
        catchPaste: catcher,
        wait: async () => {},
      });

      // First Ctrl+V opens hidden textarea #1; second Ctrl+V supersedes it immediately
      sync.key(keydown({ ctrlKey: true }));
      const firstBox = document.activeElement as HTMLTextAreaElement;
      expect(firstBox.tagName).toBe("TEXTAREA");

      sync.key(keydown({ ctrlKey: true }));
      const secondBox = document.activeElement as HTMLTextAreaElement;
      expect(secondBox.tagName).toBe("TEXTAREA");
      expect(secondBox).not.toBe(firstBox);
      expect(firstBox.isConnected).toBe(false);
      expect(document.querySelectorAll("textarea")).toHaveLength(1);
      expect(refocus).not.toHaveBeenCalled();

      // Stopping sync cancels textarea #2 without calling refocus on a torn-down screen
      sync.stop();
      expect(secondBox.isConnected).toBe(false);
      expect(document.querySelectorAll("textarea")).toHaveLength(0);
      vi.advanceTimersByTime(PASTE_WAIT_MS * 2);
      expect(refocus).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it("preserves pull/paste ordering and fencing across bounded seeded interleavings", async () => {
    interface PendingPull {
      id: number;
      epoch: number;
      seq: number;
      stage: "allowed" | "read";
      resolveAllowed: (ok: boolean) => void;
      resolveRead?: (text: string) => void;
    }

    interface PendingPaste {
      id: number;
      seq: number;
      stage: "catch" | "wait";
      keysym: number;
      resolveCatch: (text: string | null) => void;
      resolveWait?: () => void;
    }

    type Action =
      | { kind: "pull" }
      | { kind: "settle_pull_allowed"; pullId: number; allowed: boolean }
      | { kind: "settle_pull_read"; pullId: number; text: string }
      | { kind: "paste_key"; shift: boolean }
      | { kind: "settle_paste_catch"; pasteId: number; text: string | null }
      | { kind: "settle_paste_wait"; pasteId: number }
      | { kind: "remote_copy"; text: string }
      | { kind: "toggle_control" }
      | { kind: "stop" };

    interface ModelState {
      stopped: boolean;
      inControl: boolean;
      syncEpoch: number;
      pullSeq: number;
      pasteSeq: number;
      remoteHas: string | null;
      pendingPulls: PendingPull[];
      pendingPastes: PendingPaste[];
      expectedLog: string[];
    }

    const cov = {
      stalePullDroppedByRemote: 0,
      stalePullDroppedByNewerPull: 0,
      stalePullDroppedByPaste: 0,
      freshPullSent: 0,
      stalePasteDropped: 0,
      freshPasteCompleted: 0,
      stoppedDrop: 0,
    };

    const TEXTS = ["alpha", "beta", "gamma"] as const;

    for (let seed = 1; seed <= 25; seed++) {
      let rfb!: FakeRFB;
      let sync!: ReturnType<typeof clipboardSync>;
      let control = true;
      let nextPullId = 1;
      let nextPasteId = 1;
      let pullAllowedQueue: Array<(ok: boolean) => void> = [];
      let pullReadQueue: Array<(text: string) => void> = [];
      let catchQueue: Array<(text: string | null) => void> = [];
      let waitQueue: Array<() => void> = [];

      const model: AsyncMbtModel<ModelState, Action, { log: string[] }> = {
        name: "screen-share-clipboard-fencing",
        async initial() {
          rfb = new FakeRFB();
          control = true;
          nextPullId = 1;
          nextPasteId = 1;
          pullAllowedQueue = [];
          pullReadQueue = [];
          catchQueue = [];
          waitQueue = [];
          sync = clipboardSync({
            rfb,
            local: {
              readAllowed: () => new Promise<boolean>((r) => { pullAllowedQueue.push(r); }),
              read: () => new Promise<string>((r) => { pullReadQueue.push(r); }),
              write: async () => {},
            },
            inControl: () => control,
            catchPaste: () => new Promise<string | null>((r) => { catchQueue.push(r); }),
            wait: () => new Promise<void>((r) => { waitQueue.push(r); }),
          });
          return {
            stopped: false,
            inControl: true,
            syncEpoch: 0,
            pullSeq: 0,
            pasteSeq: 0,
            remoteHas: null,
            pendingPulls: [],
            pendingPastes: [],
            expectedLog: [],
          };
        },
        actions(s: ModelState, rng: Prng): readonly Action[] {
          const list: Action[] = [];
          if (!s.stopped) {
            list.push({ kind: "pull" });
            list.push({ kind: "paste_key", shift: rng.bool(0.3) });
            list.push({ kind: "remote_copy", text: rng.pick(TEXTS) });
            list.push({ kind: "toggle_control" });
            if (s.pendingPulls.length > 0 || s.pendingPastes.length > 0) {
              list.push({ kind: "stop" });
            }
          }
          for (const p of s.pendingPulls) {
            if (p.stage === "allowed") {
              list.push({ kind: "settle_pull_allowed", pullId: p.id, allowed: rng.bool(0.9) });
              list.push({ kind: "settle_pull_allowed", pullId: p.id, allowed: true });
            } else {
              list.push({ kind: "settle_pull_read", pullId: p.id, text: rng.pick(TEXTS) });
              list.push({ kind: "settle_pull_read", pullId: p.id, text: rng.pick(TEXTS) });
            }
          }
          for (const k of s.pendingPastes) {
            if (k.stage === "catch") {
              list.push({ kind: "settle_paste_catch", pasteId: k.id, text: rng.pick(TEXTS) });
            } else {
              list.push({ kind: "settle_paste_wait", pasteId: k.id });
            }
          }
          return list.length > 0 ? list : [{ kind: "remote_copy", text: "alpha" }];
        },
        async step(s: ModelState, action: Action) {
          const next: ModelState = {
            ...s,
            pendingPulls: s.pendingPulls.map((p) => ({ ...p })),
            pendingPastes: s.pendingPastes.map((k) => ({ ...k })),
            expectedLog: [...s.expectedLog],
          };

          switch (action.kind) {
            case "pull": {
              const beforeLen = pullAllowedQueue.length;
              void sync.pull();
              if (!s.stopped && s.inControl) {
                next.pullSeq += 1;
                const resolver = pullAllowedQueue[beforeLen]!;
                next.pendingPulls.push({
                  id: nextPullId++,
                  epoch: s.syncEpoch,
                  seq: next.pullSeq,
                  stage: "allowed",
                  resolveAllowed: resolver,
                });
              }
              break;
            }
            case "settle_pull_allowed": {
              const idx = next.pendingPulls.findIndex((p) => p.id === action.pullId);
              const p = next.pendingPulls[idx]!;
              const readBefore = pullReadQueue.length;
              p.resolveAllowed(action.allowed);
              await flush();
              const active = !s.stopped && s.inControl && action.allowed && p.seq === s.pullSeq && p.epoch === s.syncEpoch;
              if (active) {
                p.stage = "read";
                p.resolveRead = pullReadQueue[readBefore]!;
              } else {
                next.pendingPulls.splice(idx, 1);
                if (s.stopped) cov.stoppedDrop += 1;
                else if (action.allowed && p.seq !== s.pullSeq) cov.stalePullDroppedByNewerPull += 1;
                else if (action.allowed && p.epoch !== s.syncEpoch) cov.stalePullDroppedByRemote += 1;
              }
              break;
            }
            case "settle_pull_read": {
              const idx = next.pendingPulls.findIndex((p) => p.id === action.pullId);
              const p = next.pendingPulls[idx]!;
              next.pendingPulls.splice(idx, 1);
              p.resolveRead!(action.text);
              await flush();
              const active = !s.stopped && s.inControl && p.seq === s.pullSeq && p.epoch === s.syncEpoch;
              if (active) {
                if (action.text !== "" && action.text !== s.remoteHas) {
                  next.syncEpoch += 1;
                  next.remoteHas = action.text;
                  next.expectedLog.push(`paste:${action.text}`);
                  cov.freshPullSent += 1;
                }
              } else if (s.stopped) {
                cov.stoppedDrop += 1;
              } else if (p.seq !== s.pullSeq) {
                cov.stalePullDroppedByNewerPull += 1;
              } else if (p.epoch !== s.syncEpoch) {
                cov.stalePullDroppedByRemote += 1;
              }
              break;
            }
            case "paste_key": {
              const beforeCatch = catchQueue.length;
              sync.key(keydown({ ctrlKey: true, shiftKey: action.shift, key: action.shift ? "V" : "v" }));
              if (!s.stopped && s.inControl) {
                if (s.pendingPulls.some((p) => p.epoch === s.syncEpoch)) {
                  cov.stalePullDroppedByPaste += 1;
                }
                next.pasteSeq += 1;
                next.syncEpoch += 1;
                next.pendingPastes.push({
                  id: nextPasteId++,
                  seq: next.pasteSeq,
                  stage: "catch",
                  keysym: action.shift ? 0x56 : 0x76,
                  resolveCatch: catchQueue[beforeCatch]!,
                });
              }
              break;
            }
            case "settle_paste_catch": {
              const idx = next.pendingPastes.findIndex((k) => k.id === action.pasteId);
              const k = next.pendingPastes[idx]!;
              const waitBefore = waitQueue.length;
              k.resolveCatch(action.text);
              await flush();
              const active = !s.stopped && s.inControl && k.seq === s.pasteSeq;
              if (!active) {
                next.pendingPastes.splice(idx, 1);
                if (s.stopped) cov.stoppedDrop += 1;
                else cov.stalePasteDropped += 1;
              } else if (action.text !== null && action.text !== "" && action.text !== s.remoteHas) {
                next.syncEpoch += 1;
                next.remoteHas = action.text;
                next.expectedLog.push(`paste:${action.text}`);
                k.stage = "wait";
                k.resolveWait = waitQueue[waitBefore]!;
              } else {
                next.pendingPastes.splice(idx, 1);
                next.expectedLog.push(`key:${k.keysym.toString(16)}`);
                cov.freshPasteCompleted += 1;
              }
              break;
            }
            case "settle_paste_wait": {
              const idx = next.pendingPastes.findIndex((k) => k.id === action.pasteId);
              const k = next.pendingPastes[idx]!;
              next.pendingPastes.splice(idx, 1);
              k.resolveWait!();
              await flush();
              if (!s.stopped && s.inControl && k.seq === s.pasteSeq) {
                next.expectedLog.push(`key:${k.keysym.toString(16)}`);
                cov.freshPasteCompleted += 1;
              } else if (s.stopped) {
                cov.stoppedDrop += 1;
              } else {
                cov.stalePasteDropped += 1;
              }
              break;
            }
            case "remote_copy": {
              rfb.copy(action.text);
              await flush();
              if (!s.stopped) {
                next.syncEpoch += 1;
                next.remoteHas = action.text;
              }
              break;
            }
            case "toggle_control": {
              control = !s.inControl;
              next.inControl = control;
              break;
            }
            case "stop": {
              sync.stop();
              next.stopped = true;
              next.syncEpoch += 1;
              next.pullSeq += 1;
              next.pasteSeq += 1;
              break;
            }
          }

          return { state: next, observed: { log: [...rfb.log] } };
        },
        invariants({ stateAfter, observed }) {
          if (JSON.stringify(observed.log) !== JSON.stringify(stateAfter.expectedLog)) {
            return [`log mismatch: got=${JSON.stringify(observed.log)} expected=${JSON.stringify(stateAfter.expectedLog)}`];
          }
          return [];
        },
      };

      const res = await runMbtAsync(model, seed, { steps: 35 });
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    }

    expect(cov.stalePullDroppedByRemote).toBeGreaterThan(0);
    expect(cov.stalePullDroppedByNewerPull).toBeGreaterThan(0);
    expect(cov.stalePullDroppedByPaste).toBeGreaterThan(0);
    expect(cov.freshPullSent).toBeGreaterThan(0);
    expect(cov.stalePasteDropped).toBeGreaterThan(0);
    expect(cov.freshPasteCompleted).toBeGreaterThan(0);
    expect(cov.stoppedDrop).toBeGreaterThan(0);
  });
});
