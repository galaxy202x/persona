// Which Labs a person is offered and has not seen yet: for the Labs page and its dot, which load after the first screen.
import { COLLABORATION_WORKSPACE_LABS_ID, TERMINAL_LOCAL_OUTPUT_LABS_ID, LABS_CATALOG, UI_LABS, localUILabChoice, type LabId, type LabSettings, type TerminalLabsSettings } from "./labs-catalog";

function isAvailable(id: LabId, settings: LabSettings): boolean {
  if (id === COLLABORATION_WORKSPACE_LABS_ID) {
    return typeof settings.collaboration_roles === "boolean"
      || typeof settings.workspace_checkpoint_rewind === "boolean"
      || typeof settings.worktree_build_cache === "boolean";
  }
  return id === TERMINAL_LOCAL_OUTPUT_LABS_ID || settings[id] !== undefined;
}

export function visibleLabs(settings: LabSettings): LabId[] {
  return LABS_CATALOG.filter((id) => isAvailable(id, settings));
}

export function unseenLabs(settings: LabSettings, terminal: TerminalLabsSettings, seen: readonly string[], pending: readonly string[] = []): LabId[] {
  return LABS_CATALOG.filter((id) => isUnseenLab(id, settings, terminal, seen, pending));
}

export function isUnseenLab(id: LabId, settings: LabSettings, terminal: TerminalLabsSettings, seen: readonly string[], pending: readonly string[]): boolean {
  if (!isAvailable(id, settings) || seen.includes(id) || pending.includes(id)) return false;
  if (id === TERMINAL_LOCAL_OUTPUT_LABS_ID) return !terminal.localOutput;
  if (id === COLLABORATION_WORKSPACE_LABS_ID) {
    return settings.collaboration_roles !== true
      && settings.workspace_checkpoint_rewind !== true
      && settings.worktree_build_cache !== true;
  }
  const value = settings[id];
  return value !== true && !(value === null && UI_LABS.some((lab) => lab === id && localUILabChoice(lab)));
}
