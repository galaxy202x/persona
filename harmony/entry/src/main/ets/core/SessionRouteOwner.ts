/** A presentation target belongs to its directory row, independently of the primary window. */
export interface SessionRouteOwner {
  readonly profile: string;
  readonly manager: string;
}

/** Older per-manager rows may omit their own group or manager. Never borrow a different Hub's manager. */
export function sessionRouteOwner(group: string, manager: string, currentProfile: string,
  currentManager: string): SessionRouteOwner {
  const profile = (group || '').trim() || currentProfile;
  const explicit = (manager || '').trim();
  return { profile: profile, manager: explicit || (profile === currentProfile ? currentManager : '') };
}
