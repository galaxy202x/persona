// Rewinding a Persona conversation to any point (docs/protocol/protocol.md "Rewinding to any point"): the rule for which points can
// be chosen (spec/fixtures/rewind-edit/rewind_points.json), and the two calls. Editing keeps its own rule
// (rewind-edit.ts). Loaded with the picker (pages/rewind), off the first screen.
import { t } from "../i18n";
import { api, ApiError, sessionPath } from "./api";
import { rewindFailure, type RewindResult } from "./rewind";
import { evaluateRewindEdit, type RewindEditItemInput, type RewindEditSessionInput } from "./rewind-edit";

export type RewindPointBlock =
  | "archived" | "read_only" | "guest" | "unsupported" | "not_yours" | "retired_segment" | "before_compact"
  | "switching" | "offline" | "needs_you" | "working" | "queued";

export interface RewindPointInput {
  viewer_role: string;
  session: RewindEditSessionInput & { can_fork?: boolean };
  item: RewindEditItemInput;
}

export interface RewindPoint {
  can_rewind: boolean;
  /** A turn is running: the rewind stops it first. */
  needs_stop: boolean;
  block_reason: RewindPointBlock | null;
  /** What the row offers instead of a rewind that cannot be done. */
  alternative: "branch" | null;
  /** The message is the owner's: its words go back into the composer. */
  restores_text: boolean;
}

const refused = (block_reason: RewindPointBlock, alternative: RewindPoint["alternative"] = null): RewindPoint =>
  ({ can_rewind: false, needs_stop: false, block_reason, alternative, restores_text: false });

/** Whether an item can be rewound to. With capabilities.rewind_any_point nobody's turn is refused for who started it, and a
 *  running turn or waiting messages are no reason either; without it (older servers and computers, other engines) only what
 *  evaluateRewindEdit allows is offered, so nothing is that would then fail. */
export function evaluateRewindPoint(input: RewindPointInput): RewindPoint {
  const { session, item } = input;
  const own = evaluateRewindEdit(input);
  const mine = own.block_reason !== "non_user_item";
  if (!session.capabilities?.rewind_any_point) {
    if (own.can_rewind) return { can_rewind: true, needs_stop: false, block_reason: null, alternative: null, restores_text: !item.image_only };
    if (!mine) return refused("not_yours");
    const reason = own.block_reason;
    if (reason === null || reason === "non_user_item" || reason === "image_only" || reason === "images_unsupported") return refused("unsupported");
    return refused(reason, reason === "before_compact" && session.can_fork ? "branch" : null);
  }
  if (session.archived) return refused("archived");
  if (input.viewer_role !== "full" || session.read_only || session.capabilities.send === false) return refused("read_only");
  if (session.guest) return refused("guest");
  if (session.is_subagent || session.session_id.includes("@") || session.capabilities.rewind !== true) return refused("unsupported");
  if (item.retired_segment) return refused("retired_segment");
  if (item.before_compact) return refused("before_compact", session.can_fork ? "branch" : null);
  if (session.switching) return refused("switching");
  const running = session.state === "working" || session.state === "needs_you" || (session.pending_interactions ?? 0) > 0 || Boolean(session.starting);
  return { can_rewind: true, needs_stop: running, block_reason: null, alternative: null, restores_text: mine && item.kind === "text" && Boolean(item.text?.trim()) };
}

export interface RewindPreview {
  target_item_id: string;
  /** The cut starts earlier than the point asked for. */
  moved?: boolean;
  mid_turn?: boolean;
  turns: number;
  first_message?: boolean;
  supervision?: number;
  relayed?: number;
  working?: boolean;
  waiting?: number;
  /** Tasks that still need attention are brought up once more, and senders see that their message was rewound. Not from an older hub. */
  told_again?: boolean;
  /** The last line it takes away: sent back with the rewind, which is refused once more has come. */
  boundary?: string;
}

/** What a rewind to an item would do. `restore: "preview"` is a value older hubs refuse, so they never take it for a rewind. */
export function previewRewind(mid: string, sid: string, itemId: string, signal?: AbortSignal): Promise<RewindPreview> {
  return api<RewindPreview>(`${sessionPath(mid, sid)}/rewind`, { method: "POST", json: { target_item_id: itemId, restore: "preview" }, signal });
}

/** Rewinds to before an item named by its exact id. Rejects with the reason in the error's message. */
export async function rewindToPoint(mid: string, sid: string, itemId: string, opts: { stop: boolean; history?: string; boundary?: string }): Promise<RewindResult> {
  try {
    return await api<RewindResult>(`${sessionPath(mid, sid)}/rewind`, {
      method: "POST",
      json: { target_item_id: itemId, restore: "conversation", reason: "rewind", ...(opts.stop ? { stop: true } : {}), ...(opts.history ? { expected_history: opts.history } : {}), ...(opts.boundary ? { expected_boundary: opts.boundary } : {}) },
    });
  } catch (e) {
    throw new Error(rewindPointFailure(e));
  }
}

export function rewindPointFailure(e: unknown): string {
  // the running turn did not stop in time: the chat is as it was, and the same press may do next time
  if (e instanceof ApiError && e.code === "rewind_busy" && e.body.reason === "not_stopped") return t("chat-rewind-list.error_not_stopped");
  if (e instanceof ApiError && (e.code === "rewind_mismatch" || e.code === "rewind_busy")) return t("chat-rewind-list.error_changed");
  if (e instanceof ApiError && e.code === "rewind_before_compact") return t("chat-rewind-list.blocked_before_compact");
  if (e instanceof ApiError && e.code === "rewind_retired_segment") return t("chat-rewind-list.blocked_retired");
  return rewindFailure(e);
}
