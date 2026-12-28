import { EventEmitter } from "node:events";
import type { BaseWindow, BrowserWindow, WebContentsView } from "electron";

/** Compatibility adapter for existing shell controllers: native window operations belong to the single host,
 * document operations and lifecycle events belong to the view. No BrowserWindow is created for a Hub. */
export function hubViewWindow(host: BaseWindow, view: WebContentsView): BrowserWindow {
  const events = new EventEmitter();
  let destroyed = false;
  const isClosed = () => destroyed || host.isDestroyed() || view.webContents.isDestroyed();
  const finalize = () => {
    if (destroyed) return;
    destroyed = true;
    try {
      if (!host.isDestroyed()) {
        host.removeListener("closed", finalize);
        host.contentView.removeChildView(view);
      }
      // BaseWindow does not own WebContents lifetime. Never clearStorageData here.
      if (!view.webContents.isDestroyed()) {
        view.webContents.removeListener("destroyed", finalize);
        view.webContents.close({ waitForBeforeUnload: false });
      }
    } finally {
      events.emit("closed");
      events.removeAllListeners();
    }
  };
  if (host.isDestroyed() || view.webContents.isDestroyed()) {
    finalize();
  } else {
    host.once("closed", finalize);
    view.webContents.once("destroyed", finalize);
  }
  const local = {
    webContents: view.webContents,
    contentView: host.contentView,
    loadURL: (url: string) => view.webContents.loadURL(url),
    isDestroyed: isClosed,
    destroy: finalize,
    setVibrancy: (type: Parameters<BaseWindow["setVibrancy"]>[0]) => {
      if (!isClosed() && view.getVisible()) host.setVibrancy(type);
    },
    setBackgroundColor: (color: string) => {
      if (isClosed()) return;
      view.setBackgroundColor(color);
      if (view.getVisible()) host.setBackgroundColor(color);
    },
  };
  // The adapter deliberately presents the existing BrowserWindow controller contract. Only host APIs actually
  // used by shell controllers are delegated; WebContents and events above always remain scoped to this view.
  return new Proxy(events, {
    get(target, key) {
      if (key in local) return local[key as keyof typeof local];
      if (key in target) {
        const value = Reflect.get(target, key);
        return typeof value === "function" ? value.bind(target) : value;
      }
      const value = Reflect.get(host, key);
      return typeof value === "function" ? value.bind(host) : value;
    },
  }) as unknown as BrowserWindow;
}
