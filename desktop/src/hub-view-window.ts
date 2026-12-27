import { EventEmitter } from "node:events";
import { BaseWindow, WebContentsView } from "electron";
import type { BrowserWindow } from "electron";

/** Compatibility adapter for existing shell controllers: native window operations belong to the single host,
 * document operations and lifecycle events belong to the view. No BrowserWindow is created for a Hub. */
export function hubViewWindow(host: BaseWindow, view: WebContentsView): BrowserWindow {
  const events = new EventEmitter();
  let destroyed = false;
  const local = {
    webContents: view.webContents,
    contentView: host.contentView,
    loadURL: (url: string) => view.webContents.loadURL(url),
    isDestroyed: () => destroyed || host.isDestroyed() || view.webContents.isDestroyed(),
    destroy: () => {
      if (destroyed) return;
      destroyed = true;
      if (!host.isDestroyed()) host.contentView.removeChildView(view);
      // BaseWindow does not own WebContents lifetime. Never clearStorageData here.
      if (!view.webContents.isDestroyed()) view.webContents.close({ waitForBeforeUnload: false });
      events.emit("closed");
      events.removeAllListeners();
    },
    setVibrancy: (type: Parameters<BaseWindow["setVibrancy"]>[0]) => {
      if (view.getVisible()) host.setVibrancy(type);
    },
    setBackgroundColor: (color: string) => {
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
