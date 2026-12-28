/** Resolve an authenticated roster before opening any manager-owned state. */
export function resolveManagerScope(requested: string, defaultId: string, managerIds: readonly string[]): string {
  const fallback = defaultId.trim();
  if (!fallback) throw new Error('invalid_manager_roster');
  // A fresh or external-assistant Hub can legitimately return managers: [] while advertising its default id.
  if (managerIds.length === 0) return fallback;
  if (!managerIds.includes(fallback)) throw new Error('invalid_manager_roster');
  return requested && managerIds.includes(requested) ? requested : fallback;
}

/** Validate that a decoded roster response carries a managers array before resolving scope. */
export function requireManagerList(raw: Object | undefined): readonly Object[] {
  if (!Array.isArray(raw)) throw new Error('invalid_manager_roster');
  return raw as Object[];
}
