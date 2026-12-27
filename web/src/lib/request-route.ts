// Where a waiting question opens: for what answers or lists them, which loads after the first screen.
import { requestHome, requestHomeMachine } from "./child-sessions";
import type { Route } from "./router";
import { isSide, sideFoldOn } from "./side-fold";
import type { Interaction } from "./types";

/** A script with no session opens its card, never an empty conversation URL; a child session's card opens its
 *  parent's page, where it is answered (#5120); a lead's worker's opens the worker's link, which is the lead's page with
 *  the worker in its Team panel (#5180, App); a side session's opens the side's link, which is its parent's page with
 *  the side in its Side sessions panel, and a card of a row that belongs to a side the side's link too (#7944, App). */
export function requestRoute(ix: Pick<Interaction, "id" | "machine_id" | "session_id" | "folded_under" | "folded_under_machine_id" | "folded_as" | "folded_side">): Route {
  if (ix.session_id === "") return { name: "request", id: ix.id };
  if (isSide(ix)) return { name: "session", mid: ix.machine_id, sid: ix.session_id, view: "chat" };
  if (ix.folded_side && sideFoldOn()) return { name: "session", mid: ix.machine_id, sid: ix.folded_side, view: "chat" };
  if (ix.folded_as === "worker") return { name: "session", mid: ix.machine_id, sid: ix.session_id, view: "chat" };
  return { name: "session", mid: requestHomeMachine(ix), sid: requestHome(ix), view: "chat" };
}
