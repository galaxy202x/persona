// The pipeline recovery surface: quick actions recommended by the server (suggested_actions), a plain-language
// attention/handler line, and the folded technical-details area. Lazy-loaded with the pipeline views; never on the
// first screen. All writes carry an idempotency key and the summary's revision when one is known.
import { useCallback, useState } from "react";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import {
  announceRolePipelineChange, newRolePipelineKey, recoverRolePipeline, type RolePipelineRecoveryKind,
} from "../../lib/role-pipeline";
import { refreshTodos } from "../../lib/store";
import { ROLE_PIPELINE_RECOVERY_KINDS, type RolePipelineSummary } from "../../lib/task-core-wire";
import { Button, cx, toast } from "../../ui/atoms";
import { askConfirm } from "../../ui/confirm";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { rolePipelineAttentionValue, rolePipelineAttentionWord, rolePipelineHandlerText } from "./role-pipeline-status";

export function rolePipelineRecoveryLabel(action: RolePipelineRecoveryKind): string {
  switch (action) {
    case "retry_stage": return t("role-pipeline.recovery_retry_stage");
    case "retry_start": return t("role-pipeline.recovery_retry_start");
    case "nudge_receipt": return t("role-pipeline.recovery_nudge_receipt");
    case "unblock": return t("role-pipeline.recovery_unblock");
    case "skip_review": return t("role-pipeline.recovery_skip_review");
    case "handoff_supervisor": return t("role-pipeline.recovery_handoff_supervisor");
    case "archive": return t("role-pipeline.recovery_archive");
  }
}

/** Friendly error text for a recovery refusal: never the raw internal error. A 409 or stale revision also asks the
 *  caller to refresh the pipeline, so the next attempt uses the new revision. A stage that could not start is the one
 *  refusal the server words for the reader: why, and that trying again gives the same answer. */
export function rolePipelineRecoveryError(error: unknown): { text: string; refresh: boolean } {
  const status = error instanceof ApiError || (typeof error === "object" && error !== null && "status" in error)
    ? Number((error as { status?: number }).status) : 0;
  if (status === 409) {
    const said = error instanceof ApiError && error.code === "pipeline_stage_not_started" ? error.message.trim() : "";
    return { text: said || t("role-pipeline.recovery_err_refresh"), refresh: true };
  }
  if (status === 400 || status === 403 || status === 404 || status === 405) {
    return { text: t("role-pipeline.recovery_err_not_allowed"), refresh: true };
  }
  return { text: t("role-pipeline.recovery_err_failed"), refresh: false };
}

/** The server-recommended attention category and current handler/progress line shared by every pipeline surface. */
export function PipelineAttentionSummary({ summary, showHandler = true, showProgress = true, className }: {
  summary?: RolePipelineSummary;
  showHandler?: boolean;
  showProgress?: boolean;
  className?: string;
}) {
  const attention = rolePipelineAttentionValue(summary);
  if (!summary || attention === "terminal") return null;
  const word = rolePipelineAttentionWord(summary);
  const handler = showHandler ? rolePipelineHandlerText(summary) : "";
  const total = summary.total || summary.stages.length;
  const step = Math.min(total, Math.max(1, summary.current + 1));
  return (
    <span data-pipeline-attention={attention} data-pipeline-handler={summary.handler?.kind} className={cx("inline-flex min-w-0 items-center gap-1.5", className)}>
      <span data-pipeline-attention-word className={cx("shrink-0 font-medium", attention === "owner_action_required" ? "text-orange" : "text-accent-ink")}>
        {word}
      </span>
      {handler && <span data-pipeline-handler-label className="min-w-0 truncate text-ink-2">{handler}</span>}
      {showProgress && total > 0 && (
        <span data-pipeline-progress className="shrink-0 text-ink-3 tabular-nums">
          {t("role-pipeline.receipt_stage_ratio", { current: step, total })}
        </span>
      )}
    </span>
  );
}

/** The folded diagnostic area. Closed by default; raw paths, commits, commands and low-level errors live here only. */
export function PipelineTechnicalDetails({ summary, className }: { summary?: RolePipelineSummary; className?: string }) {
  const detail = summary?.technical_detail?.trim();
  if (!detail) return null;
  return (
    <div data-pipeline-technical-details className={className}>
      <DisclosureSection
        lazy
        header={t("role-pipeline.technical_details")}
        headerClassName="flex min-h-8 items-center gap-1.5 text-label font-medium text-ink-2 pointer-coarse:min-h-11"
        bodyClassName="mt-1 min-w-0"
      >
        <pre data-pipeline-technical-detail className="m-0 max-h-48 overflow-auto rounded-control bg-inset p-2 font-mono text-label whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]">
          {detail}
        </pre>
      </DisclosureSection>
    </div>
  );
}

/** Buttons for the server's suggested_actions only. skip_review asks for a second confirmation before calling. */
export function PipelineRecoveryActions({
  todoId, manager, summary, revision, className, compact = false, onChanged,
}: {
  todoId: string;
  manager?: string;
  summary?: RolePipelineSummary;
  revision?: number;
  className?: string;
  compact?: boolean;
  onChanged?: () => void | Promise<void>;
}) {
  const [busy, setBusy] = useState<RolePipelineRecoveryKind | null>(null);
  const actions = (summary?.suggested_actions ?? []).filter((action): action is RolePipelineRecoveryKind =>
    (ROLE_PIPELINE_RECOVERY_KINDS as readonly string[]).includes(action));
  const recover = useCallback(async (action: RolePipelineRecoveryKind) => {
    if (busy) return;
    if (action === "skip_review") {
      const ok = await askConfirm({
        title: t("role-pipeline.recovery_skip_review_confirm_title"),
        message: t("role-pipeline.recovery_skip_review_confirm_message"),
        confirmLabel: t("role-pipeline.recovery_skip_review_confirm_label"),
        destructive: true,
      });
      if (!ok) return;
    }
    setBusy(action);
    try {
      await recoverRolePipeline(todoId, manager, action, { expectedRevision: revision ?? summary?.revision, idempotencyKey: newRolePipelineKey() });
      announceRolePipelineChange(todoId);
      await refreshTodos();
      await onChanged?.();
      toast(t("role-pipeline.recovery_done"), "ok");
    } catch (err) {
      const { text, refresh } = rolePipelineRecoveryError(err);
      if (refresh) {
        announceRolePipelineChange(todoId);
        await refreshTodos();
        await onChanged?.();
      }
      toast(text, "error");
    } finally {
      setBusy(null);
    }
  }, [busy, manager, onChanged, revision, summary?.revision, todoId]);
  if (!summary || actions.length === 0) return null;
  return (
    <div data-pipeline-recovery data-pipeline-recovery-compact={compact || undefined}
      className={cx("flex min-w-0 flex-wrap items-center gap-1.5", className)}>
      {!compact && <span className="shrink-0 text-label font-medium text-ink-2">{t("role-pipeline.recovery_title")}</span>}
      {actions.map((action) => (
        <Button
          key={action}
          size="sm"
          tone={action === "archive" ? "quiet" : "secondary"}
          disabled={busy !== null}
          busy={busy === action}
          testId={`pipeline-recover-${action}`}
          data-recovery-action={action}
          onClick={() => void recover(action)}
        >
          {rolePipelineRecoveryLabel(action)}
        </Button>
      ))}
    </div>
  );
}
