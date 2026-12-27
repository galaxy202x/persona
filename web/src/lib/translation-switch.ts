// Whether the owner switched translation off (model purpose `translate`, docs/assistant/model-config.md "Switching off").
// The Translate buttons only listen here, so drawing a reply asks the hub nothing: a chat reads the purpose once
// (views/chat/CommentMarks.tsx), Settings says what it saved, and a refused translation says it too. On until told.
import { useSyncExternalStore } from "react";
import { credentialOwner } from "./api";

/** The hub's code for a translation it refused because translation is switched off. */
export const TRANSLATION_OFF = "model_switched_off";

const off = new Set<string>();
const listeners = new Set<() => void>();
const keyOf = (manager: string) => `${credentialOwner()}\u0000${manager}`;

export function noteTranslationOff(manager: string, isOff: boolean) {
  const key = keyOf(manager);
  if (off.has(key) === isOff) return;
  if (isOff) off.add(key);
  else off.delete(key);
  listeners.forEach((changed) => changed());
}

const subscribe = (changed: () => void) => {
  listeners.add(changed);
  return () => { listeners.delete(changed); };
};

export function useTranslationOff(manager: string): boolean {
  return useSyncExternalStore(subscribe, () => off.has(keyOf(manager)), () => false);
}
