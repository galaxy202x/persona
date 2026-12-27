// A hand-off card that names a to-do the local list does not hold must not call it deleted until a list read at least
// as new as the card's creation write proves it is absent. Shared with the Apple and Android implementations through
// spec/fixtures/handoff-todo-sync/cases.json.

export const HANDOFF_TODO_LEGACY_GRACE_MS = 2000;

export interface MissingTodoSync {
  /** At least one complete to-do list read has answered. */
  loaded: boolean;
  /** Write high-water mark of the list the client holds; absent from an older hub. */
  syncedWriteSeq?: number;
  /** A list read, including the push loop's pending follow-up, is still under way. */
  refreshPending?: boolean;
  /** For an older hub: an explicit full refetch was started after the unknown id was first seen. */
  legacyRefetchDone?: boolean;
  /** Milliseconds since that explicit refetch completed (or since the id was first seen). */
  legacyElapsedMs?: number;
}

export interface MissingTodoInput {
  todoId?: string;
  /** The sequence attached to the plan task or feed item; absent from an older hub. */
  entryWriteSeq?: number;
  placementWait?: string;
  sync: MissingTodoSync;
}

export type MissingTodoState = "gone" | "starting" | "placementWait";
