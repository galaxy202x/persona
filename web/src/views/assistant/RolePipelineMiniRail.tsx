// The compact concurrent-pipeline rail for trays, boards and lists. It reads the to-do's already-projected
// role_pipeline summary (no request per row) and only loads the role catalog when its quick-swap menu is opened.
import { useCallback, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { hotSwapRole, newRolePipelineKey, readCollaborationRoles, shortHead, type CollaborationRole } from "../../lib/role-pipeline";
import { refreshTodos, useStore } from "../../lib/store";
import type { RolePipelineSummary } from "../../lib/task-core-wire";
import { cx, Menu, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import {
  normalizeRolePipelineSummary, rolePipelineAttention, rolePipelineEffectiveState, rolePipelineStateWord, rolePipelineTone,
  useStoppedStage, type StoppedStage,
} from "./role-pipeline-status";
import { PipelineAttentionSummary, PipelineRecoveryActions, rolePipelineRecoveryError } from "./role-pipeline-recovery";
import { VerifySeatPills } from "./role-pipeline-seats";

const stageTone = (done: boolean, current: boolean, sentBack: boolean, rework: boolean, stopped?: StoppedStage) =>
  stopped ? (stopped.red ? "border-red/30 bg-red-tint text-red" : "border-orange/40 bg-orange-tint text-orange")
    : sentBack ? "border-orange/40 bg-orange-tint text-orange"
    : current ? (rework ? "border-orange/50 bg-orange-tint text-orange" : "border-accent/30 bg-accent-tint/40 text-ink")
      : done ? "border-green/30 bg-green-tint text-ink-2"
        : "border-line bg-inset text-ink-3";

/** The compact fields a to-do projection and a Core Task summary share; the rail reads nothing else. */
export interface RolePipelineMiniSource {
  id: string;
  manager?: string;
  role_pipeline?: RolePipelineSummary;
}

/** A one- or two-line rail of the to-do's stages, state, last receipt and swap tag. */
export default function RolePipelineMiniRail({ todo, className, showAttention = true, showRecovery = true }: { todo: RolePipelineMiniSource; className?: string; showAttention?: boolean; showRecovery?: boolean }) {
  const on = useStore((s) => s.assistant?.collaboration_roles === true);
  const summary = todo.role_pipeline;
  const [roles, setRoles] = useState<CollaborationRole[] | null>(null);
  const [busy, setBusy] = useState(false);
  const menu = useMenu();

  const openSwap = useCallback((e: React.MouseEvent<HTMLButtonElement>) => {
    if (menu.anchor) { menu.close(); return; }
    const anchor = e.currentTarget;
    if (roles) { menu.openAt(anchor); return; }
    setBusy(true);
    void readCollaborationRoles(todo.manager).then((list) => {
      setRoles(list);
      menu.openAt(anchor);
    }).catch((err) => toast(errorText(err), "error")).finally(() => setBusy(false));
  }, [menu, roles, todo.manager]);

  const swapTo = useCallback((role: CollaborationRole) => {
    menu.close();
    setBusy(true);
    void hotSwapRole(todo.id, todo.manager, role.role, t("role-pipeline.hot_swap_reason"), {
      runtime: role.runtime, model: role.model, launcher: role.launcher,
      expectedRevision: summary?.revision, idempotencyKey: newRolePipelineKey(),
    }).then(async () => {
      await refreshTodos();
      toast(t("role-pipeline.hot_swapped", { role: role.role }), "ok");
    }).catch((err) => {
      const { text, refresh } = rolePipelineRecoveryError(err);
      if (refresh) void refreshTodos();
      toast(text, "error");
    }).finally(() => setBusy(false));
  }, [menu, summary?.revision, todo.id, todo.manager]);

  // The server's effective_state is authoritative; only an older manager without it falls back to the task status.
  const stopped = useStoppedStage(todo.id, todo.manager, summary);
  if (!on || !summary) return null;
  const data = normalizeRolePipelineSummary(summary);
  const state = rolePipelineEffectiveState(data)!;
  const seatsLive = state === "running" || state === "rework";
  const tone = rolePipelineTone(state, stopped);
  const attentionState = rolePipelineAttention(data);
  const ownerAction = attentionState === "owner_action_required";
  const blocked = state === "blocked";
  const rework = state === "rework" || state === "needs_user";
  const attention = ownerAction || rework || blocked;
  const active = state === "running" || state === "rework" || stopped !== undefined && state !== "task_waiting" && state !== "closed";
  const parallelCurrent = (data.stages[data.current]?.verify_seats?.length ?? 0) > 1;
  const currentActive = state === "ready" || state === "running" || attention || stopped !== undefined;
  // A review that already passed must not keep painting the old sent-back state orange. The projection clears these
  // while it is not actively reworking, and this guard keeps an older manager's summary from doing it too.
  const finding = attention ? data.human_reason : undefined;
  const swapTag = !finding && data.last_swap ? `${data.last_swap.from_role} → ${data.last_swap.to_role}` : "";
  return (
    <section data-role-pipeline-mini={state} data-role-pipeline-attention={attentionState}
      data-role-pipeline-handler={data.handler?.kind} aria-label={t("role-pipeline.mini_title")}
      className={cx("mt-1 flex min-w-0 flex-col gap-1", className)}>
      {showAttention && <PipelineAttentionSummary summary={data} className="text-xs" />}
      <div className="flex min-w-0 flex-wrap items-center gap-1 text-xs">
        <Icon name="workflow" size={12} className="shrink-0 text-ink-3" />
        {data.stages.map((stage, i) => {
          const isCurrent = (!!stage.current || i === data.current) && currentActive;
          const halted = isCurrent ? stopped : undefined;
          return (
            <span key={`${stage.id}-${i}`} className="flex items-center gap-1">
              <span data-mini-stage={i} data-mini-stage-stopped={halted?.stop}
                className={cx("whitespace-nowrap rounded-full border px-1.5 py-px", stageTone(!!stage.done, isCurrent, rework && !!stage.sent_back, attention, halted))}>
                {(rework && stage.sent_back) || (blocked && isCurrent) || halted ? "!" : stage.done ? "✓" : isCurrent ? "●" : "○"} {stage.role}
              </span>
              {i < data.stages.length - 1 && <span className="text-ink-3" aria-hidden>→</span>}
            </span>
          );
        })}
        {stopped && (
          <span data-role-pipeline-mini-stopped={stopped.stop}
            className={cx("whitespace-nowrap rounded-full border px-1.5 py-px font-medium", stopped.red ? "border-red/30 bg-red-tint text-red" : "border-orange/40 bg-orange-tint text-orange")}>
            {stopped.label}
          </span>
        )}
        {(state === "task_waiting" || state === "closed" || blocked) && (
          <span data-role-pipeline-mini-state={state}
            className={cx("whitespace-nowrap rounded-full border px-1.5 py-px font-medium",
              tone === "orange" ? "border-orange/40 bg-orange-tint text-orange" : "border-line bg-field text-ink-3")}>
            {rolePipelineStateWord(state)}
          </span>
        )}
        {state === "rework" && data.max_rework_rounds > 0 && (
          <span data-role-pipeline-mini-rework className="whitespace-nowrap rounded-full border border-orange/50 bg-orange-tint px-1.5 py-px font-medium text-orange">
            {t("role-pipeline.rework_count", { count: data.rework_rounds, max: data.max_rework_rounds })}
          </span>
        )}
        {active && (
          <button type="button" data-role-pipeline-mini-swap disabled={busy || parallelCurrent} onClick={openSwap}
            className="touch-hit flex shrink-0 items-center gap-0.5 rounded-full border border-line bg-surface px-1.5 py-px text-ink-2 hover:bg-hover disabled:opacity-50">
            <Icon name="arrowLeftRight" size={10} /> {t("role-pipeline.swap_short")}
          </button>
        )}
      </div>
      {data.stages.map((stage, i) => (stage.verify_seats?.length ?? 0) > 1 ? (
        <div key={`seats-${stage.id}-${i}`} data-role-pipeline-mini-seats={i} className="flex min-w-0 flex-wrap items-center gap-1 text-xs">
          <span className="shrink-0 text-ink-3">{t("role-pipeline.parallel_label")}</span>
          <VerifySeatPills seats={stage.verify_seats!} live={seatsLive && i === data.current} />
        </div>
      ) : null)}
      {(shortHead(data.last_head) || finding || swapTag) && (
        <div className="flex min-w-0 items-center gap-1.5 text-xs text-ink-3">
          {shortHead(data.last_head) && <span className="shrink-0 font-mono">{shortHead(data.last_head)}</span>}
          {finding && <span data-role-pipeline-mini-finding title={finding} className="line-clamp-3 min-w-0 text-orange [overflow-wrap:anywhere]">{finding}</span>}
          {swapTag && <span data-role-pipeline-mini-swap-tag className="min-w-0 truncate">{swapTag}</span>}
        </div>
      )}
      {showRecovery && <PipelineRecoveryActions compact todoId={todo.id} manager={todo.manager} summary={data} revision={data.revision} />}
      {menu.anchor && (
        <Menu anchor={menu.anchor} onClose={menu.close} width={250} items={(roles ?? []).map((role) => ({
          key: role.role,
          label: `${role.role} · ${role.name}`,
          detail: [role.capability, role.readonly ? t("role-pipeline.readonly") : role.worktree ? t("role-pipeline.worktree") : ""].filter(Boolean).join(" · "),
          checked: data.stages[data.current]?.role === role.role,
          onSelect: () => swapTo(role),
        }))} />
      )}
    </section>
  );
}
