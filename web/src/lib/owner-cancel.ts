// A card answer has no cancellation flag. Show the exact answer and require an explicit
// decision to abandon the finding. The manager verifies the ask round and binding atomically.
import { t } from "../i18n";
import { askConfirm } from "../ui/confirm";
import { api, credentialOwner, enc } from "./api";
import { invalidateDomainDetailCache } from "./domain-detail-cache";
import { taskOwnerHeaders } from "./task-twin";
import type { TodoDecision } from "./todos";

type FollowUp = { id: string; title: string; manager?: string; state_revision?: number };
type Card = TodoDecision & { ask_id?: string };

export async function cancelFollowUp(task: FollowUp, method: "POST" | "PATCH" | "DELETE", manager = task.manager): Promise<boolean> {
  const owner = credentialOwner();
  const id = enc(task.id);
  const headers = taskOwnerHeaders(id, manager);
  const path = `/tasks/${id}`;
  const { decisions } = await api<{ decisions: Card[] }>(`${path}/decisions?all=1`, { headers });
  if (owner !== credentialOwner()) return false;
  const card = decisions.findLast(d => d.source === "card" || d.source === "manual" || d.source === "thread");
  if (card?.source !== "card" || card.todo_id !== task.id || !card.id || card.superseded_by ||
      !card.ask_id || !card.source_message || !card.choice.trim()) {
    throw new Error(t("assistant-taskpanel.close_guard_investigation_handoff"));
  }
  const confirmed = await askConfirm({
    title: t("tasks-core.cancel_follow_up_title", { title: task.title }),
    message: t("tasks-core.cancel_follow_up_effect", { question: card.question, choice: card.choice }),
    confirmLabel: t(method === "DELETE" ? "tasks-core.action_delete" : "tasks-core.cancel_follow_up"),
    destructive: true,
  });
  if (!confirmed || owner !== credentialOwner()) return false;
  await api(method === "POST" ? `${path}/cancel` : path, {
    method, headers,
    json: {
      ...(method === "PATCH" ? { done: true } : {}),
      owner_cancel_decision_id: card.id,
      expected_version: task.state_revision,
    },
  });
  invalidateDomainDetailCache(task.id);
  return owner === credentialOwner();
}
