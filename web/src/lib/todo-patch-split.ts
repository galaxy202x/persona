// The strict domain path's split of a to-do patch (lib/todo-writes.ts): only that write reads it, so it loads with it.

/**
 * Personal scheduling fields that belong to the Personal To-dos module and must never be forwarded as-is to the Core
 * `PATCH /tasks/{id}` wire. Core owns the instant `due_at` scalar; day-level `due_date` and `remind_at` are the
 * personal domain's schedule projection. The legacy merged `/todos/{id}` handler accepts both, which is why the
 * partition is applied only on the strict domain path.
 */
export const PERSONAL_SCHEDULE_PATCH_KEYS = ["due_date", "remind_at"] as const;

/** A patch shaped like the wide `TodoPatch` (structural to avoid importing the circular todos module). */
export type DomainTodoPatch = Record<string, unknown>;

/** Split a wide Todo patch into the Core-safe subset and the personal-schedule subset. */
export function splitTodoPatchByDomain(patch: DomainTodoPatch): { core: DomainTodoPatch; personal: DomainTodoPatch } {
  const core: DomainTodoPatch = {};
  const personal: DomainTodoPatch = {};
  for (const [key, value] of Object.entries(patch)) {
    if ((PERSONAL_SCHEDULE_PATCH_KEYS as readonly string[]).includes(key)) personal[key] = value;
    else core[key] = value;
  }
  return { core, personal };
}
