// What the project picker lists and saves: for the dialog, which loads after the first screen.
import { api, credentialOwner } from "./api";
import { listeners, path, type ConversationProject } from "./conversation-project";
import { shownManager } from "./manager-choice";
import type { TodoProject } from "./todo-projects";

/** What the picker lists: the suggested projects first, in the hub's order, then the others by name; the bound
 *  project stays even when the list does not have it. */
export function conversationProjectChoices(view: ConversationProject | undefined, list: TodoProject[]): TodoProject[] {
  const out: TodoProject[] = [];
  const seen = new Set<string>();
  const add = (p: TodoProject) => {
    if (!p.slug || seen.has(p.slug)) return;
    seen.add(p.slug);
    out.push(p);
  };
  if (view?.project) add(list.find((p) => p.slug === view.project) ?? { slug: view.project, name: view.name || view.project, long: false });
  for (const s of view?.suggestions ?? []) add(list.find((p) => p.slug === s.project) ?? { slug: s.project, name: s.name || s.project, long: false });
  for (const p of [...list].sort((a, b) => a.name.localeCompare(b.name))) add(p);
  return out;
}

/** Binds the conversation to project (a slug); "" takes it out of its project. Answers the binding as now saved. */
export async function saveConversationProject(id: string, project: string): Promise<ConversationProject> {
  const owner = credentialOwner();
  const manager = shownManager();
  const view = await api<ConversationProject>(path(id), { method: "PUT", json: { project } });
  listeners.forEach((listener) => listener({ owner, manager, view }));
  return view;
}
