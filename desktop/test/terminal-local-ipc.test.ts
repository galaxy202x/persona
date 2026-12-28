import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import type { Socket } from "node:net";
import test from "node:test";
import type { BrowserWindow } from "electron";
import { installTerminalLocalIPC } from "../src/terminal-local-ipc.js";
import { parseHubAddress } from "../src/urls.js";

const hub = parseHubAddress("https://example.com/hub/");
const target = { machineId: "fixture-machine", sessionId: "pane:fixture-pane", paneAddress: "fixture-pane" };

class FakeSocket extends EventEmitter {
  destroyed = false;
  constructor(private readonly reply: unknown) { super(); }
  write(): void {
    if (this.reply !== undefined) {
      queueMicrotask(() => {
        if (!this.destroyed) this.emit("data", Buffer.from(JSON.stringify(this.reply) + "\n"));
      });
    }
  }
  destroy(): void {
    if (this.destroyed) return;
    this.destroyed = true;
    queueMicrotask(() => this.emit("close"));
  }
}

test("terminal-local IPC dispose tolerates destroyed BrowserWindow, WebContents, and IPC without aborting closed cleanup", async () => {
  const sockets: FakeSocket[] = [];
  const handlers = new Map<string, (event: unknown, ...args: unknown[]) => Promise<unknown>>();
  const frame = { url: hub.url.href, origin: hub.url.origin, parent: null, detached: false };
  let contentsDestroyed = false;
  let windowDestroyed = false;

  const contentsEmitter = new EventEmitter();
  const baseContentsRemove = contentsEmitter.removeListener.bind(contentsEmitter);
  let firstRemoveHandlerThrew = false;
  const contents = Object.assign(contentsEmitter, {
    get mainFrame() {
      if (contentsDestroyed) throw new TypeError("Object has been destroyed");
      return frame;
    },
    getURL: () => {
      if (contentsDestroyed) throw new TypeError("Object has been destroyed");
      return frame.url;
    },
    isDestroyed: () => contentsDestroyed,
    isLoadingMainFrame: () => {
      if (contentsDestroyed) throw new TypeError("Object has been destroyed");
      return false;
    },
    removeListener(eventName: string | symbol, listener: (...args: unknown[]) => void) {
      if (contentsDestroyed) throw new TypeError("Object has been destroyed");
      return baseContentsRemove(eventName, listener);
    },
    ipc: {
      handle: (channel: string, handler: (event: unknown, ...args: unknown[]) => Promise<unknown>) => handlers.set(channel, handler),
      removeHandler: (channel: string) => {
        if (contentsDestroyed && !firstRemoveHandlerThrew) {
          firstRemoveHandlerThrew = true;
          throw new TypeError("Object has been destroyed");
        }
        handlers.delete(channel);
      },
    },
  });

  const winEmitter = new EventEmitter();
  const baseWinRemove = winEmitter.removeListener.bind(winEmitter);
  const win = Object.assign(winEmitter, {
    webContents: contents,
    isDestroyed: () => windowDestroyed,
    removeListener(eventName: string | symbol, listener: (...args: unknown[]) => void) {
      if (windowDestroyed) throw new TypeError("Object has been destroyed");
      return baseWinRemove(eventName, listener);
    },
  });

  const dispose = installTerminalLocalIPC(win as unknown as BrowserWindow, hub, async () => {
    const reply = sockets.length === 0 ? { ok: true, machine_id: target.machineId } : { pending: true };
    const socket = new FakeSocket(reply);
    sockets.push(socket);
    return socket as unknown as Socket;
  });
  contents.emit("did-navigate");

  const prepareHandler = handlers.get("desktop:terminal-local-prepare")!;
  const prepared = await prepareHandler({ sender: contents, senderFrame: frame }, target) as { ok: boolean };
  assert.equal(prepared.ok, true);
  assert.equal(sockets.length, 2);
  const streamSocket = sockets[1]!;
  assert.equal(streamSocket.destroyed, false);

  // Electron marks BrowserWindow and WebContents destroyed before firing "closed" and running dispose().
  windowDestroyed = true;
  contentsDestroyed = true;
  assert.doesNotThrow(() => dispose());
  assert.equal(streamSocket.destroyed, true, "active terminal socket must be closed on destroyed-window dispose");
  assert.equal(handlers.size, 1, "remaining IPC handlers must still be removed after one throws");

  // Late lifecycle events arriving on already-destroyed WebContents must also not throw.
  assert.doesNotThrow(() => contents.emit("did-stop-loading"));
  assert.doesNotThrow(() => contents.emit("did-navigate"));
});
