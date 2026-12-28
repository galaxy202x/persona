import { BrowserWindow } from "electron";
import { hubPartition } from "./sessions.js";
import { inHub } from "./urls.js";
import type { HubAddress } from "./urls.js";

const SESSION_PROBE_MS = 5_000;

/** Check whether the target profile already has a working sign-in before replacing a healthy window. */
export async function confirmRouteSession(
  target: HubAddress,
  signal: AbortSignal,
  applyPin: (window: BrowserWindow, target: HubAddress) => Promise<void>,
): Promise<boolean> {
  if (signal.aborted) return false;
  const probe = new BrowserWindow({
    show: false,
    webPreferences: { partition: hubPartition(target), sandbox: true, contextIsolation: true, nodeIntegration: false },
  });
  const contents = probe.webContents;
  const contentsID = contents.id;
  const session = contents.session;
  const requests = session.webRequest;
  const socket = new URL("api/v1/ws", target.url);
  socket.protocol = target.url.protocol === "https:" ? "wss:" : "ws:";
  const isHubSocket = (url: string) => url.split("?", 1)[0] === socket.href;
  contents.setWindowOpenHandler(() => ({ action: "deny" }));
  contents.on("will-navigate", event => event.preventDefault());
  contents.on("will-redirect", event => event.preventDefault());
  const sameMainFrame = (frame: unknown): boolean => {
    if (probe.isDestroyed() || (typeof contents.isDestroyed === "function" && contents.isDestroyed())) return false;
    try {
      return frame === contents.mainFrame;
    } catch {
      return false;
    }
  };
  let observing = false;
  try {
    return await new Promise<boolean>(resolve => {
      let ended = false;
      const finish = (verified: boolean) => {
        if (ended) return;
        ended = true;
        clearTimeout(timer);
        signal.removeEventListener("abort", abort);
        contents.removeListener("render-process-gone", abort);
        contents.removeListener("destroyed", abort);
        contents.removeListener("did-fail-load", onFailLoad);
        resolve(verified);
      };
      const abort = () => finish(false);
      const onFailLoad = (...args: unknown[]) => {
        if (args[4] === true) abort();
      };
      const timer = setTimeout(abort, SESSION_PROBE_MS);
      timer.unref?.();
      signal.addEventListener("abort", abort, { once: true });
      contents.once("render-process-gone", abort);
      contents.once("destroyed", abort);
      contents.on("did-fail-load", onFailLoad);
      let pin: Promise<void>;
      try {
        pin = Promise.resolve(applyPin(probe, target));
      } catch {
        abort();
        return;
      }
      void pin.then(() => {
        if (ended) return;
        session.setPermissionRequestHandler((_contents, _permission, callback) => callback(false));
        session.setPermissionCheckHandler(() => false);
        observing = true;
        requests.onBeforeSendHeaders((details, callback) => {
          const read = details.method === "GET" || details.method === "HEAD";
          callback({ cancel: !read || !(inHub(target, details.url) || isHubSocket(details.url)) });
        });
        requests.onHeadersReceived((details, callback) => {
          const verified = !ended && details.webContentsId === contentsID && sameMainFrame(details.frame) &&
            details.initiatorOrigin === target.url.origin && details.resourceType === "webSocket" &&
            isHubSocket(details.url) && details.statusCode === 101;
          // The hub authenticates before upgrading. Stop the provisional socket before it runs the app session.
          callback({ cancel: verified });
          if (verified) finish(true);
        });
        return probe.loadURL(target.url.href);
      }).catch(abort);
    });
  } finally {
    try {
      if (observing) {
        requests.onBeforeSendHeaders(null);
        requests.onHeadersReceived(null);
      }
    } finally {
      if (!probe.isDestroyed()) probe.destroy();
    }
  }
}
