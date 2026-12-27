// Whether a terminal draws its own output (Labs): for the terminals and the Labs page, which load after the first screen.
import { storePreference, subscribePreference } from "./labs";

export const TERMINAL_LOCAL_OUTPUT_KEY = "persona.labs.terminal_local_output";

const terminalLocalOutputListeners = new Set<() => void>();

/** Local terminal output is opt-in on this installation. Unreadable or unknown values leave it off. */
export function terminalLocalOutputEnabled(): boolean {
  try {
    return localStorage.getItem(TERMINAL_LOCAL_OUTPUT_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeTerminalLocalOutput(enabled: boolean): boolean {
  return storePreference(TERMINAL_LOCAL_OUTPUT_KEY, enabled ? "1" : null, terminalLocalOutputListeners);
}

export function subscribeTerminalLocalOutput(listener: (enabled: boolean) => void): () => void {
  return subscribePreference(TERMINAL_LOCAL_OUTPUT_KEY, terminalLocalOutputListeners, (event) => {
    // Storage events carry the historical change even if the tab sees both an off and an on after the fact.
    listener(event ? event.newValue === "1" : terminalLocalOutputEnabled());
  });
}
