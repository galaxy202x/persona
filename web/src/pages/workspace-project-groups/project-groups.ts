import { t } from "../../i18n";
import { api, enc } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import type {
  ProjectGroupOperation, ProjectGroupWorkspaceID, ProjectGroupsRequest, ProjectGroupsResult, WorkspaceProjectEntry, WorkspaceProjectGroup,
} from "../../lib/project-groups-wire";
import type { OwnedWorkspaceTarget } from "../../lib/worktree-actions";

export type ProjectGroupTarget = Pick<OwnedWorkspaceTarget, "machineId" | "manager"> & { workspaceId: ProjectGroupWorkspaceID };

/** Narrow the generated request to the required fields of each editor action. */
type Intent<Op extends ProjectGroupOperation, Keys extends keyof ProjectGroupsRequest = never> =
  { op: Op } & Required<Pick<ProjectGroupsRequest, Keys>>;
export type GroupChange =
  | (Intent<"create", "name"> & Pick<ProjectGroupsRequest, "parent_id">)
  | Intent<"rename", "group_id" | "name">
  | (Intent<"delete", "group_id"> & { confirm: true })
  | Intent<"move", "project_id" | "group_id">
  | Intent<"ungroup", "project_id">;

type Request = Intent<"list"> | (GroupChange & Pick<ProjectGroupsResult, "revision">);

/** Every write names the exact catalog the user reviewed. The response replaces that catalog in host order. */
export async function requestGroups(target: ProjectGroupTarget, request: Request, signal: AbortSignal, current: () => boolean) {
  const json: ProjectGroupsRequest = { kind: "orca", workspace_id: target.workspaceId, ...request };
  const data = await api<ProjectGroupsResult>(`/machines/${enc(target.machineId)}/worktree/project-groups`, {
    method: "POST", headers: { [MANAGER_HEADER]: target.manager }, signal, timeout: 55_000, isAuthContextCurrent: current,
    json,
  });
  if (!data || typeof data.revision !== "string" || !data.revision || !validRows(data.groups) || !validRows(data.projects)
    || data.groups.some((g) => !Number.isSafeInteger(g.project_count) || g.project_count < 0 || typeof g.can_delete !== "boolean")) {
    throw new Error(t("worktree-actions.group_list_invalid"));
  }
  return data;
}

function validRows(rows: readonly (WorkspaceProjectGroup | WorkspaceProjectEntry)[]): boolean {
  return Array.isArray(rows) && rows.every((r) => r && typeof r.id === "string" && r.id
    && typeof r.name === "string" && typeof r.path === "string")
    && new Set(rows.map((r) => r.id)).size === rows.length;
}

/** Number only colliding breadcrumbs, in host order. Keep the distinction visible even when a narrow picker clips the end. */
export function groupOptions(groups: readonly WorkspaceProjectGroup[]) {
  const counts = new Map<string, number>();
  for (const group of groups) counts.set(group.path, (counts.get(group.path) ?? 0) + 1);
  const next = new Map<string, number>();
  return groups.map(({ id, path }) => {
    if (counts.get(path) === 1) return { value: id, label: path };
    const number = (next.get(path) ?? 0) + 1;
    next.set(path, number);
    return { value: id, label: `(${number}) ${path}` };
  });
}
