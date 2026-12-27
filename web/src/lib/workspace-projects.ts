import type { HostWorkspace } from "./workspace-catalog";

/** A grouped folder can share a placeholder project id with every other folder. Older catalogs keep their
 *  existing section names and keys. */
export const groupedFolder = (w: HostWorkspace) => w.workspace_kind === "folder-workspace" && Boolean(projectGroupName(w));

export function projectGroupName(w?: HostWorkspace): string | undefined {
  if (!w?.project_id && w?.workspace_kind !== "folder-workspace") return undefined;
  return w?.project_group_id?.trim() ? w.project_group_name?.trim() || undefined : undefined;
}

export function projectGroupKey(w?: HostWorkspace): string | undefined {
  return w && projectGroupName(w) ? JSON.stringify([w.machine_id, w.source, w.project_group_id]) : undefined;
}

/** Show the host's breadcrumb only where it supplied a group. Keep it out of editable titles and request bodies. */
export function groupedProjectLabel(w?: HostWorkspace): string | undefined {
  if (!w) return undefined;
  const name = projectGroupName(w);
  const project = w.project_name?.trim();
  return name && project && project !== name && !groupedFolder(w) ? `${name} › ${project}` : name;
}

export type ProjectSection<T> = { key?: string; name?: string; items: T[] };

/** Scope groups by host identity, never their display names. In a user-selected activity order the first visible
 *  member places its group. Structural lists and pickers follow the host's group and project ranks. */
export function projectSections<T>(
  items: readonly T[], row: (item: T) => HostWorkspace | undefined, structural = true,
): ProjectSection<T>[] {
  type Section = ProjectSection<T> & { order: number };
  // A position key keeps an ungrouped row exactly where the user's sort put it. Every row enters one bucket.
  const groups = new Map<string | number, Section>();
  for (const [index, item] of items.entries()) {
    const w = row(item);
    const key = projectGroupKey(w);
    const bucket = key ?? index;
    const group: Section = groups.get(bucket) ?? {
      key, name: projectGroupName(w), items: [], order: key ? w?.project_group_order ?? Infinity : Infinity,
    };
    group.items.push(item);
    groups.set(bucket, group);
  }
  const sections = [...groups.values()];
  if (structural) {
    sections.sort((a, b) => a.order - b.order);
    for (const group of groups.values()) {
      group.items.sort((a, b) => (row(a)?.project_order ?? Infinity) - (row(b)?.project_order ?? Infinity));
    }
  }
  return sections;
}

export function orderedProjects<T>(items: T[], row: (item: T) => HostWorkspace): T[] {
  return items.some((item) => projectGroupName(row(item))) ? projectSections(items, row).flatMap((group) => group.items) : items;
}
