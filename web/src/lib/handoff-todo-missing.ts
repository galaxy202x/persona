// What a hand-off card says while its to-do is not there: the card loads after the first screen.
import { HANDOFF_TODO_LEGACY_GRACE_MS, type MissingTodoInput, type MissingTodoState } from "./handoff-todo-sync";

/**
 * The only `gone` decision: no placement explanation, no refresh in flight, and either the watermark is caught up or,
 * on a hub without watermarks, an explicit refetch and the grace window have both passed.
 */
export function missingTodoState(input: MissingTodoInput): MissingTodoState {
  if (input.placementWait?.trim()) return "placementWait";
  const { sync } = input;
  if (!input.todoId || !sync.loaded || sync.refreshPending) return "starting";
  if (input.entryWriteSeq && sync.syncedWriteSeq) {
    return sync.syncedWriteSeq >= input.entryWriteSeq ? "gone" : "starting";
  }
  if (sync.legacyRefetchDone && (sync.legacyElapsedMs ?? 0) >= HANDOFF_TODO_LEGACY_GRACE_MS) return "gone";
  return "starting";
}
