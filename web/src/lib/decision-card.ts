import { decisionDismissed } from "./supervision";
import { ownerDeliveryApproval } from "./todo-triage";
import { answerableDecisionAsk } from "./todo-blockers";
import { activeDecisionLater, askOptions, isCancelled, openAsk, type Todo, type TodoAsk } from "./todos";

/** The decision a task still waits on with an answer to submit. One marked to wait for the briefing counts: that defers
 *  its notification, not the card. */
export function openDecisionAsk(todo: Todo): TodoAsk | undefined {
  if (todo.done_at || isCancelled(todo) || decisionDismissed(todo)) return undefined;
  const ask = openAsk(todo);
  if (ask?.outcome === "decide" && (ask.questions?.length || askOptions(ask).length || ask.recommend)) return ask;
}

/** The decision a Needs you row opens as its card, in the tray and in the task's side panel alike. A row listed for a
 *  delivery that waits on the owner draws its open decision even while that is held for the briefing: the gate's own
 *  line has neither the question nor its options. `deferred`: the owner put this round aside here. */
export function rowDecisionAsk(todo: Todo, deferred = false): TodoAsk | undefined {
  const answerable = answerableDecisionAsk(todo, deferred);
  if (answerable || deferred || activeDecisionLater(todo) || !ownerDeliveryApproval(todo)) return answerable;
  return openDecisionAsk(todo);
}
