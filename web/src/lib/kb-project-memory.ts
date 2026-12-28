// Owner-direct project memory routes (#33599, PR #44155; docs/protocol/protocol.md "Project memory"). The owner's
// project page lists the effective outcome/decision/pitfall records the model receives and retires one by id. The
// routes are full-access only and absent from the extension scope table, so an old hub (or an extension token) does
// not have them: callers treat 404/405/501 from the list as "route unavailable" and hide the section.
import { api, enc } from "./api";

/** Effective project memory record as the list route returns it. */
export interface ProjectMemoryRecord {
  id: string;
  /** `outcome`, `decision` or `pitfall` (the server may add kinds; render unknown ones neutrally). */
  type: string;
  text: string;
  /** RFC3339 timestamp the record was written; omitted by older records. */
  recorded_at?: string;
}

export interface ProjectMemoryList {
  records: ProjectMemoryRecord[];
}

/** DELETE resolution: a new tombstone, an existing tombstone, the id itself was a tombstone, or it was hidden. */
export type ProjectMemoryRetireStatus = "created" | "already" | "tombstone" | "hidden";

/** The tombstone the retire route names (the full server record; only `id`/`supersedes_id` are needed by the page). */
export interface ProjectMemoryTombstone {
  id: string;
  supersedes_id?: string;
  [key: string]: unknown;
}

export interface ProjectMemoryRetireResponse {
  status: ProjectMemoryRetireStatus | string;
  /** The written or named tombstone; `null` when the target was only hidden by a newer record. */
  record: ProjectMemoryTombstone | null;
  /** The effective list after the request, newest first. */
  records: ProjectMemoryRecord[];
}

export interface ProjectMemoryAuth {
  token: string;
  tokenOwner: string;
  headers: Record<string, string>;
}

/** The project id is the slug, name or alias the route accepts; encode every path segment. */
export function projectMemoryPath(project: string): string {
  return `/kb/projects/${enc(project)}/memory`;
}

export interface ProjectMemoryListOptions {
  /** Bypass an older in-flight GET's coalescing: an authoritative re-read after a write or a stale record. */
  fresh?: boolean;
}

/** GET /api/v1/kb/projects/{id}/memory: effective records, newest first. */
export function getProjectMemory(
  project: string,
  auth: ProjectMemoryAuth,
  signal?: AbortSignal,
  options?: ProjectMemoryListOptions,
): Promise<ProjectMemoryList> {
  const path = projectMemoryPath(project);
  return api<ProjectMemoryList>(path, {
    ...auth,
    ...(signal ? { signal } : {}),
    ...(options?.fresh ? { dedupe: false } : {}),
  });
}

/**
 * DELETE /api/v1/kb/projects/{id}/memory/{record}: retire one record with an optional one-line reason (<= 500 runes).
 * The body is optional on the server; an empty reason is the normal call.
 */
export function retireProjectMemory(
  project: string,
  record: string,
  reason: string,
  auth: ProjectMemoryAuth,
  signal?: AbortSignal,
): Promise<ProjectMemoryRetireResponse> {
  const path = `${projectMemoryPath(project)}/${enc(record)}`;
  return api<ProjectMemoryRetireResponse>(path, {
    method: "DELETE",
    json: { reason },
    ...auth,
    ...(signal ? { signal } : {}),
  });
}

/** Statuses that mean this hub predates the project-memory routes: hide the section without an error. */
export function isProjectMemoryUnavailableStatus(status: number): boolean {
  return status === 404 || status === 405 || status === 501;
}
