// Links between a to-do and an Agent or a space, made and undone from their menus and dialogs, which load after the first screen.
import { ApiError, enc } from "./api";

export async function linkAgentToTodo(todoId: string, mid: string, sid: string): Promise<void> {
  const id = enc(todoId);
  // Dynamic import keeps the route-negotiation helper (and its protocol-match tables) out of the first-screen graph:
  // this binding runs only from link/unlink dialogs and menus, never at startup.
  const { apiTaskTwin, taskOwnerHeaders } = await import("./task-twin");
  await apiTaskTwin(`/tasks/${id}/agents/${enc(mid)}/${enc(sid)}`, `/todos/${id}/agents/${enc(mid)}/${enc(sid)}`, {
    method: "PUT", headers: taskOwnerHeaders(id),
  });
}

export async function linkSpaceToTodo(
  todoId: string,
  mid: string,
  space: string,
): Promise<{ ok: boolean; linked: number }> {
  const id = enc(todoId);
  const { apiTaskTwin, taskOwnerHeaders } = await import("./task-twin");
  return await apiTaskTwin<{ ok: boolean; linked: number }>(`/tasks/${id}/spaces/${enc(mid)}/${enc(space)}`, `/todos/${id}/spaces/${enc(mid)}/${enc(space)}`, {
    method: "PUT",
    headers: taskOwnerHeaders(id),
  });
}

export async function unlinkSpaceFromTodo(todoId: string, mid: string, space: string): Promise<void> {
  const id = enc(todoId);
  const { apiTaskTwin, taskOwnerHeaders } = await import("./task-twin");
  await apiTaskTwin(`/tasks/${id}/spaces/${enc(mid)}/${enc(space)}`, `/todos/${id}/spaces/${enc(mid)}/${enc(space)}`, {
    method: "DELETE",
    headers: taskOwnerHeaders(id),
  });
}

/**
 * Check if an error from the spaces (or decisions, #1618) endpoints is a legacy hub 404 (route does not exist).
 * In Persona hub, jsonRouteErrors produces code === "not_found" and error === "Not Found"
 * for unregistered routes. Handlers themselves return specific messages like "todo not found"
 * or a localized "todo does not exist". Only a route-level 404 (code === "not_found" and error === "Not Found", or non-JSON 404)
 * marks the hub as legacy; other 404s are ordinary business failures (#881 review).
 */
export function isLegacySpacesRouteError(e: unknown): boolean {
  if (!(e instanceof ApiError) || e.status !== 404) return false;
  if (!e.isJson) return true;
  return e.body?.code === "not_found" && e.body?.error === "Not Found";
}
