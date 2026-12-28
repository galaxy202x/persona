import { useRef, useState } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, HubTimeoutError } from "../../lib/api";
import { defaultManager } from "../../lib/manager-choice";
import { preloadRoutedAnswer, sendRouted } from "../../lib/feed";
import { type Todo } from "../../lib/todos";
import { personalVerificationAsk } from "../../lib/todos-ask";
import { CardOption } from "../../ui/CardHead";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Button, Dialog } from "../../ui/atoms";

/** The manager has classified this as a goal, never a countable acceptance criterion. */
export function TaskGoal({ todo }: { todo: Todo }) {
  const goal = todo.goal_review;
  if (!goal) return null;
  return <DisclosureSection data-task-goal className="mt-2 min-w-0 text-meta" chevron="end" chevronSize={14} chevronClassName="ml-auto text-ink-3"
    headerClassName="touch-hit flex w-full min-w-0 items-baseline gap-2 text-ink-2"
    header={<><span className="shrink-0">{t("assistant-taskbrief.goal")}</span><span className="min-w-0 truncate">{goal.text}</span></>}>
    <p className="mt-2 whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]">{todo.brief?.request?.text || goal.text}</p>
  </DisclosureSection>;
}

/** Whole-task feedback uses the existing task route; an open verification round keeps its asked_at guard. */
export function GoalReturn({ todo, disabled, option, onBusyChange, onReturned }: { todo: Todo; disabled?: boolean; /** Drawn as one of the card's answer rows (card audit P1). */ option?: { detail: string }; onBusyChange?: (busy: boolean) => void; onReturned?: () => void }) {
  const ask = personalVerificationAsk(todo);
  const origin = todo.origin;
  const [target, setTarget] = useState<{ askedAt?: string; owner: string; todoId: string; origin: string; manager?: string }>();
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef<AbortController | null>(null);
  const [failure, setFailure] = useState("");
  const close = () => {
    request.current?.abort();
    setTarget(undefined);
  };
  if (!origin) return null;
  const submit = async () => {
    if (!target || !reason.trim() || request.current || target.owner !== credentialOwner() || target.todoId !== todo.id) return;
    const controller = new AbortController();
    request.current = controller;
    setFailure("");
    setBusy(true);
    onBusyChange?.(true);
    try {
      const sent = await sendRouted(target.origin, t("criterion-review.goal_return_message", { reason: reason.trim() }), {
        todoId: target.todoId,
        askedAt: target.askedAt ?? "",
        manager: target.manager,
        verification: !!target.askedAt,
        signal: controller.signal,
      });
      if (!sent || controller.signal.aborted) return;
      setTarget(undefined); setReason("");
      onReturned?.();
    } catch (error) {
      if (!controller.signal.aborted) setFailure(error instanceof HubTimeoutError ? t("lib-api.computer_timeout") : errorText(error));
    } finally {
      request.current = null;
      setBusy(false);
      onBusyChange?.(false);
    }
  };
  const openReturn = () => {
    setFailure("");
    void preloadRoutedAnswer();
    setTarget({ askedAt: ask?.asked_at, owner: credentialOwner(), todoId: todo.id, origin, manager: todo.manager ?? defaultManager() });
  };
  return <>
    {option
      ? <CardOption label={t("criterion-review.acceptance_return_short")} detail={option.detail} disabled={disabled} busy={busy} onClick={openReturn} testId="accept-return" onFill />
      : <Button size="sm" tone="secondary" className="touch-hit font-normal!" disabled={disabled || busy} onClick={openReturn}>{t("criterion-review.acceptance_return_short")}</Button>}
    <Dialog open={!!target} onClose={close} title={t("criterion-review.goal_return_title")} footer={<>
      <Button onClick={close}>{t("common.cancel")}</Button>
      <Button tone="primary" busy={busy} disabled={!reason.trim()} onClick={() => void submit()}>{t("criterion-review.acceptance_return_short")}</Button>
    </>}>
      <label className="block text-meta text-ink-2">{t("criterion-review.acceptance_reason")}
        <textarea value={reason} onChange={(e) => setReason(e.target.value)} disabled={busy} maxLength={1000} className="mt-2 min-h-24 w-full rounded-control border border-line bg-field p-3 text-body text-ink" />
      </label>
      {failure && <p role="alert" className="mt-2 text-meta text-danger">{failure}</p>}
    </Dialog>
  </>;
}
