// The goal an Agent works toward (docs/integrations/agent-goal.md, iOS GoalBar / GoalSheet), over the composer as cindy's
// goal indicator (#5421, `GoalIndicator`): one line, the goal mark, its status, the objective and what it has spent; red
// while it is held up (blocked, out of usage or budget). A click shows all of it, the latest check's reason, and direct
// goal actions (update, clear, and pause/resume for Codex) when the session accepts `/goal`.
import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { goalHeadline, goalStatusLabel, goalUsage } from "../../lib/goal";
import { useComposition } from "../../lib/ime";
import {
  buildGoalSetCommand,
  canPauseGoalCommand,
  GOAL_CLEAR_COMMAND,
  GOAL_CONDITION_MAX,
  GOAL_PAUSE_COMMAND,
  GOAL_RESUME_COMMAND,
  goalConditionLength,
  isReservedGoalCondition,
  normalizeGoalCondition,
} from "./goal-actions";
import { outboxKey } from "../../lib/outbox";
import { getState } from "../../lib/store";
import type { GoalInfo, Session } from "../../lib/types";
import { Button, cx, Dialog } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { textareaClass } from "../assistant/parts";

export const GOAL_BAR_BASE = "flex w-full min-w-0 shrink-0 items-center gap-2 rounded-[8px] border bg-field px-2.5 py-1.5 text-left text-[12px] transition-colors hover:bg-hover";

/** The statuses that need the owner (cindy's attention statuses): drawn red. */
const HELD = new Set(["blocked", "usage_limited", "budget_limited"]);

type BusyAction = "save" | "clear" | "pause" | "resume" | null;

export interface GoalBarProps {
  goal: GoalInfo;
  /** Sends a `/goal ...` command on the current session; omit in read-only or unsupported sessions. */
  onSendGoalCommand?: (command: string) => Promise<boolean>;
  /** Current session, used to determine whether Codex `/goal pause` and `/goal resume` are supported. */
  session?: Session;
  assistant?: boolean;
  /** Explicit override for Codex `/goal pause` and `/goal resume` support (primarily for unit tests). */
  canPauseResume?: boolean;
}

export function GoalBar({ goal, onSendGoalCommand, session, assistant, canPauseResume }: GoalBarProps) {
  const [open, setOpen] = useState(false);
  const ime = useComposition();
  const [editing, setEditing] = useState(false);
  const [confirmingClear, setConfirmingClear] = useState(false);
  const [draft, setDraft] = useState(goal.objective);
  const [busy, setBusy] = useState<BusyAction>(null);
  const [failed, setFailed] = useState(false);
  const busyRef = useRef(false);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);

  useEffect(() => {
    if (!open) return;
    setEditing(false);
    setConfirmingClear(false);
    setDraft(goal.objective);
    setFailed(false);
    // Reset draft only when the dialog opens so live status pushes never overwrite text the user is editing.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const status = goalStatusLabel(goal);
  const headline = goalHeadline(goal);
  const usage = goalUsage(goal);
  const held = HELD.has(goal.status);
  const actionable = Boolean(onSendGoalCommand);
  const pauseSupported = canPauseResume ?? canPauseGoalCommand(session, assistant);
  const canPause = actionable && pauseSupported && goal.status === "active";
  const canResume = actionable && pauseSupported && goal.status === "paused";

  const normalizedDraft = normalizeGoalCondition(draft);
  const reservedDraft = isReservedGoalCondition(normalizedDraft);
  const tooLongDraft = goalConditionLength(normalizedDraft) > GOAL_CONDITION_MAX;
  const setCommand = buildGoalSetCommand(draft);

  const close = () => {
    if (busyRef.current) return;
    setOpen(false);
  };

  const runCommand = async (action: Exclude<BusyAction, null>, command: string) => {
    if (!onSendGoalCommand || busyRef.current) return;
    busyRef.current = true;
    setBusy(action);
    setFailed(false);
    const key = session ? outboxKey(session.machine_id, session.session_id) : "";
    const before = key ? new Set((getState().outbox[key] ?? []).map((e) => e.id)) : null;
    try {
      const sent = await onSendGoalCommand(command);
      if (!mountedRef.current) return;
      const retainedFailure = Boolean(
        sent && key && before &&
        (getState().outbox[key] ?? []).some((e) => !before.has(e.id) && e.state === "failed" && e.text === command),
      );
      if (sent && !retainedFailure) {
        setEditing(false);
        setConfirmingClear(false);
        setOpen(false);
      } else {
        setFailed(true);
      }
    } catch {
      if (mountedRef.current) setFailed(true);
    } finally {
      busyRef.current = false;
      if (mountedRef.current) setBusy(null);
    }
  };

  const onCancel = () => {
    setEditing(false);
    setConfirmingClear(false);
    setDraft(goal.objective);
    setFailed(false);
  };

  const onExpand = (e: React.MouseEvent<HTMLElement>) => {
    setFailed(false);
    if (e.currentTarget.dataset.goalMode === "clear") {
      setEditing(false);
      setConfirmingClear(true);
      return;
    }
    setConfirmingClear(false);
    setDraft(goal.objective);
    setEditing(true);
  };

  const onConfirm = () => {
    if (confirmingClear) {
      void runCommand("clear", GOAL_CLEAR_COMMAND);
      return;
    }
    if (!setCommand) return;
    void runCommand("save", setCommand);
  };

  const onSend = (e: React.MouseEvent<HTMLElement>) => {
    const action = e.currentTarget.dataset.goalAction;
    if (action === "pause") void runCommand("pause", GOAL_PAUSE_COMMAND);
    else if (action === "resume") void runCommand("resume", GOAL_RESUME_COMMAND);
  };

  const footer = actionable ? (
    editing ? (
      <>
        <Button
          tone="quiet"
          disabled={busy !== null}
          data-goal-cancel-edit
          onClick={onCancel}
        >
          {t("common.cancel")}
        </Button>
        <Button
          tone="primary"
          busy={busy === "save"}
          disabled={busy !== null || !setCommand}
          data-goal-save
          onClick={onConfirm}
        >
          {t("agent-goal.save")}
        </Button>
      </>
    ) : confirmingClear ? (
      <>
        <Button
          tone="quiet"
          disabled={busy !== null}
          data-goal-cancel-clear
          onClick={onCancel}
        >
          {t("common.cancel")}
        </Button>
        <Button
          tone="danger"
          busy={busy === "clear"}
          disabled={busy !== null}
          data-goal-confirm-clear
          onClick={onConfirm}
        >
          {t("agent-goal.clear_confirm")}
        </Button>
      </>
    ) : (
      <div className="flex w-full flex-wrap items-center justify-between gap-2">
        <Button
          tone="danger"
          disabled={busy !== null}
          data-goal-clear
          data-goal-mode="clear"
          onClick={onExpand}
        >
          {t("agent-goal.clear")}
        </Button>
        <div className="flex items-center gap-2">
          {canPause && (
            <Button
              tone="secondary"
              busy={busy === "pause"}
              disabled={busy !== null}
              data-goal-pause
              data-goal-action="pause"
              onClick={onSend}
            >
              {t("agent-goal.pause")}
            </Button>
          )}
          {canResume && (
            <Button
              tone="secondary"
              busy={busy === "resume"}
              disabled={busy !== null}
              data-goal-resume
              data-goal-action="resume"
              onClick={onSend}
            >
              {t("agent-goal.resume")}
            </Button>
          )}
          <Button
            tone="primary"
            disabled={busy !== null}
            data-goal-edit
            data-goal-mode="edit"
            onClick={onExpand}
          >
            {t("agent-goal.edit")}
          </Button>
        </div>
      </div>
    )
  ) : undefined;

  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        aria-label={t("agent-goal.chip_label", { status, headline })}
        title={t("agent-goal.chip_title", { status, headline })}
        data-goal-bar={goal.status}
        className={cx(GOAL_BAR_BASE, held ? "border-red/40" : "border-line")}
      >
        <Icon name="target" size={13} stroke={2} className={cx("shrink-0", held ? "text-red" : "text-ink-2")} />
        <span className={cx("shrink-0 font-medium whitespace-nowrap", held ? "text-red" : "text-ink-2")}>{status}</span>
        <span className="min-w-0 flex-1 truncate text-ink">{headline}</span>
        {usage && <span className="shrink-0 whitespace-nowrap text-ink-3 tabular-nums max-sm:hidden">{usage}</span>}
      </button>
      <Dialog open={open} onClose={close} title={t("agent-goal.title")} width={520} footer={footer}>
        <div className="flex flex-col gap-3" data-goal-dialog>
          <div className={cx("flex items-center gap-1.5 text-meta font-semibold", held ? "text-red" : "text-ink-2")}>
            <Icon name="target" size={14} stroke={2.2} className="shrink-0" />
            <span className="whitespace-nowrap">{status}</span>
            {usage && <span className="truncate font-normal text-ink-3">{usage}</span>}
          </div>
          {actionable && editing ? (
            <form
              className="flex flex-col gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                onConfirm();
              }}
            >
              <label className="flex flex-col gap-1.5">
                <span className="text-submeta font-medium text-ink-2">{t("agent-goal.input_label")}</span>
                <textarea
                  value={draft}
                  autoFocus
                  rows={4}
                  disabled={busy !== null}
                  data-goal-input
                  placeholder={t("agent-goal.input_placeholder")}
                  onChange={(e) => {
                    setDraft(e.target.value);
                    if (failed) setFailed(false);
                  }}
                  {...ime.handlers}
                  onBlur={ime.onBlur}
                  onKeyDown={(e) => {
                    if (ime.busy(e.nativeEvent)) return;
                    if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
                      e.preventDefault();
                      onConfirm();
                    }
                  }}
                  className={cx(textareaClass, "min-h-24")}
                />
              </label>
              {reservedDraft && (
                <p className="text-submeta text-red" role="alert" data-goal-validation>
                  {t("agent-goal.input_reserved")}
                </p>
              )}
              {tooLongDraft && (
                <p className="text-submeta text-red" role="alert" data-goal-validation>
                  {t("agent-goal.input_too_long", { max: GOAL_CONDITION_MAX })}
                </p>
              )}
            </form>
          ) : (
            <p className="text-meta leading-relaxed whitespace-pre-wrap text-ink select-text">{goal.objective}</p>
          )}
          {goal.reason && (
            <div className="flex flex-col gap-1 rounded-card bg-stripe-bg px-3.5 py-3 shadow-hairline">
              <span className="text-submeta font-semibold text-ink-3">{t(goal.status === "complete" ? "agent-goal.reason_met" : "agent-goal.reason_check")}</span>
              <p className="text-meta leading-relaxed whitespace-pre-wrap text-ink-2 select-text">{goal.reason}</p>
            </div>
          )}
          {actionable && confirmingClear && (
            <p className="text-submeta text-red" role="alert" data-goal-clear-confirm>
              {t("agent-goal.clear_confirm_hint")}
            </p>
          )}
          {failed && (
            <p className="text-submeta text-red" role="alert" data-goal-error>
              {t("agent-goal.action_failed")}
            </p>
          )}
        </div>
      </Dialog>
    </>
  );
}
