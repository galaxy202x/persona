// The states a face is drawn in, for the pickers and the upload of faces, which load after the first screen.
import { t } from "../i18n";
import type { PersonaState } from "./persona";
import { stateName } from "./state-labels";

/** The five states in the order the phone shows them (PersonaState.allCases), with their names. */
export const PERSONA_STATES: { id: PersonaState; title: string }[] = [
  { id: "idle", title: t("lib-persona.state_idle") },
  { id: "thinking", title: t("lib-persona.state_thinking") },
  { id: "working", title: stateName("working") },
  { id: "needs_you", title: stateName("needs_you") },
  { id: "offline", title: t("lib-persona.state_offline") },
];
