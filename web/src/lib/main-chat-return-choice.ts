// Where Main chat opens again, as Settings › General shows and saves it. The first screen only reads it (main-chat-return.ts).
import { useSyncExternalStore } from "react";
import { KEY, mainChatReturnPosition, type MainChatReturnPosition } from "./main-chat-return";

const listeners = new Set<() => void>();

export function setMainChatReturnPosition(position: MainChatReturnPosition): void {
  try {
    if (position === "restore") localStorage.setItem(KEY, "restore");
    else localStorage.removeItem(KEY);
  } catch {
    // Storage unavailable. The browser keeps the default.
  }
  listeners.forEach((listener) => listener());
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  window.addEventListener("storage", listener);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", listener);
  };
}

export const useMainChatReturnPosition = () => useSyncExternalStore(subscribe, mainChatReturnPosition, () => "latest");
