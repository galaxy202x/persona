// The pipeline-state reads the task tray, the dock and the task lists need on the first screen. The rest of
// role-pipeline-status.ts (words, tones, stopped stages, summaries) and the recovery UI load with the pipeline
// views that draw them. The shared rules live in lib/role-pipeline-attention.ts so the headless needs-you
// projections read the same source as the dock and the tray.
import type { RolePipelineEffectiveState, RolePipelineState } from "../../lib/task-core-wire";
import {
  isOpenPipelineState as isOpenPipelineStateRule,
  rolePipelineEffectiveState as rolePipelineEffectiveStateRule,
  rolePipelineInConversation as rolePipelineInConversationRule,
  rolePipelineVisibleInDock as rolePipelineVisibleInDockRule,
  type AttentionSource,
  type DockTodo,
  type EffectiveSource,
} from "../../lib/role-pipeline-attention";

export type { AttentionSource, DockTodo, EffectiveSource };

/** The server's effective state for a summary, or the raw state for an older manager that omits it. */
export function rolePipelineEffectiveState(source: EffectiveSource): RolePipelineEffectiveState | undefined {
  return rolePipelineEffectiveStateRule(source);
}

/** True while the pipeline is an open collaboration run for conversation/dock/tray filters: everything except the
 *  settled states (completed, cancelled, task_waiting, closed). */
export function isOpenPipelineState(state: RolePipelineEffectiveState | RolePipelineState | undefined): boolean {
  return isOpenPipelineStateRule(state);
}

/** Whether the dock shows this pipeline. The server's visible_in_dock is authoritative; closed, cancelled,
 *  superseded and completed tasks never show. An older manager falls back to its effective state and the task's own
 *  closure clocks, keeping only a real failed start that closed on launch. */
export function rolePipelineVisibleInDock(todo: DockTodo): boolean {
  return rolePipelineVisibleInDockRule(todo);
}

/** The conversation-task membership shared by the tray, the dock and the task lists: the server attribution fields
 *  first (origin, supervisor, direction), then the conversation's own plans, task cards and feed for an older Hub.
 *  The main conversation watches every task. */
export function rolePipelineInConversation(
  todo: Pick<DockTodo, "id" | "origin" | "effective_direction_id" | "direction_id" | "supervision">,
  conversation: string,
  isMain: boolean,
  handedOut?: ReadonlySet<string>,
): boolean {
  return rolePipelineInConversationRule(todo, conversation, isMain, handedOut);
}
