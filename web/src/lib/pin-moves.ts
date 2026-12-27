// Pins as a menu changes them, which loads after the first screen.
import { agentKey, spaceKey, type AgentPins } from "./pins";
import type { Session } from "./types";

/** A key taken out of the list, or put first (iOS PinsStore.toggle). */
export function toggled(list: string[], key: string): string[] {
  return list.includes(key) ? list.filter((k) => k !== key) : [key, ...list];
}

export function togglePin(s: Pick<Session, "machine_id" | "session_id">, p: AgentPins): AgentPins {
  return { ...p, sessions: toggled(p.sessions, agentKey(s)) };
}

export function toggleSpacePin(machineId: string, spaceName: string, p: AgentPins): AgentPins {
  return { ...p, spaces: toggled(p.spaces, spaceKey(machineId, spaceName)) };
}

/** `key` moved next to `target` in the pin order, before it or (`after`) after it: a row dragged in the Pinned group. The
 *  hub keeps the order (PUT /pins), so every device lists the pinned Agents so. Either one not pinned leaves the pins. */
export function movedPin(p: AgentPins, key: string, target: string, after: boolean): AgentPins {
  if (key === target || !p.sessions.includes(key) || !p.sessions.includes(target)) return p;
  const rest = p.sessions.filter((k) => k !== key);
  const at = rest.indexOf(target) + (after ? 1 : 0);
  return { ...p, sessions: [...rest.slice(0, at), key, ...rest.slice(at)] };
}
