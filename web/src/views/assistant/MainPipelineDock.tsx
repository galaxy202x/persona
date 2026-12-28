// Collapsible Dynamic-Island-style live role-pipeline capsule and in-place expanded dock card for Assistant chats
// (main conversation and direction leaders). Lazy-loaded from Tasks.tsx only while collaboration_roles is enabled.
// Zero idle animation, plain-language collapsed surface (super rules 0 and 4), progressive disclosure when expanded.
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { conversationHandedOutIds, directUserInteraction } from "../../lib/assistant-entries";
import { useFeed } from "../../lib/feed";
import { openTask } from "../../lib/handoff";
import { sameManager } from "../../lib/manager-choice";
import {
  announceRolePipelineChange, cancelRolePipeline, hotSwapRole, newRolePipelineKey, readCollaborationRoles, resumeRolePipeline, shortHead,
  type CollaborationRole,
} from "../../lib/role-pipeline";
import { navigate } from "../../lib/router";
import { refreshTodos, useStore } from "../../lib/store";
import type { RolePipelineEffectiveState } from "../../lib/task-core-wire";
import type { Todo } from "../../lib/todos";
import { Button, cx, EASE, IconButton, Menu, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { MOVE_MS, reducedMotion, SETTLE_MS } from "../../ui/motion";
import { MicroStageBar, stageKindLabel } from "./PipelineLaunchReceipt";
import RolePipelineMiniRail from "./RolePipelineMiniRail";
import { PipelineAttentionSummary, PipelineRecoveryActions, PipelineTechnicalDetails, rolePipelineRecoveryError } from "./role-pipeline-recovery";
import { VerifySeatPills } from "./role-pipeline-seats";
import {
  rolePipelineAttention, rolePipelineAttentionWord, rolePipelineAutoProcessing, rolePipelineDockOwnsCount, rolePipelineEffectiveState,
  rolePipelineHandlerText, rolePipelineHasLiveDirectAsk, rolePipelineInConversation, rolePipelineNeedsOwner, rolePipelineParked,
  rolePipelineResumeLabelKey, rolePipelineStateWord, rolePipelineTone, rolePipelineVisibleInDock, useStoppedStages, type StoppedStage,
} from "./role-pipeline-status";

const LINGER_COMPLETED_MS = 3000;
const HANDOFF_FLASH_MS = 1500;

const EMPTY_FEED: never[] = [];
const EMPTY_CARDS: never[] = [];

const ACTIVE_STATES: ReadonlySet<RolePipelineEffectiveState> = new Set([
  "ready",
  "running",
  "rework",
  "pending_review",
  "needs_user",
  "blocked",
  "receipt_missing",
  "interrupted",
  "usage_limit",
  "failed",
]);

function urgencyRank(todo: Todo, stopped: StoppedStage | undefined): number {
  const attention = rolePipelineAttention(todo.role_pipeline);
  if (attention === "terminal") return 7; // completed linger
  if (attention === "owner_action_required") return stopped ? (stopped.red ? 0 : 1) : 1;
  const state = rolePipelineEffectiveState(todo.role_pipeline);
  if (state === "rework") return 2;
  if (state === "running") return 3;
  if (state === "pending_review") return 4;
  return 5;
}

function stateLabel(state: RolePipelineEffectiveState, stopped?: StoppedStage): string {
  return rolePipelineStateWord(state, stopped);
}

function stagePillTone(done: boolean, current: boolean, sentBack: boolean, rework: boolean, needsUser: boolean, blocked: boolean, stopped?: StoppedStage): string {
  const attention = rework || needsUser || blocked;
  if (current && stopped) {
    return stopped.red ? "border-red/35 bg-red-tint text-red" : "border-orange/45 bg-orange-tint text-orange";
  }
  if (attention && sentBack) return "border-orange/45 bg-orange-tint text-orange";
  if (current) {
    if (attention) return "border-orange/50 bg-orange-tint text-orange";
    return "border-accent/35 bg-accent-tint/50 text-ink";
  }
  if (done) return "border-green/35 bg-green-tint text-ink-2";
  return "border-line bg-inset text-ink-3";
}

function stateBadgeClass(state: RolePipelineEffectiveState, stopped?: StoppedStage): string {
  const tone = rolePipelineTone(state, stopped);
  if (tone === "red") return "bg-red-tint text-red";
  if (tone === "orange") return "bg-orange-tint text-orange";
  if (tone === "green") return "bg-green-tint text-green";
  if (state === "running") return "bg-accent-tint text-accent-ink";
  return "bg-field text-ink-2";
}

interface MainPipelineDockProps {
  mode: "capsule" | "panel";
  conversation: string;
  isMain: boolean;
  manager?: string;
  open: boolean;
  panelId: string;
  onToggle: () => void;
  onClose: () => void;
  onHasItemsChange?: (has: boolean) => void;
  capsuleClassName: string;
}

/** Tracks active pipelines plus a short 3s green completion linger for runs observed active on this mount. */
function useConversationPipelines(conversation: string, isMain: boolean, manager: string | undefined) {
  const on = useStore((s) => s.assistant?.collaboration_roles === true);
  const todos = useStore((s) => s.todos);
  const interactions = useStore((s) => s.interactions);
  const plans = useFeed((s) => s.plans);
  const cards = useFeed((s) => s.taskCards[conversation] ?? EMPTY_CARDS);
  const feed = useFeed((s) => s.feeds[conversation] ?? EMPTY_FEED);
  const handedOut = useMemo(() => conversationHandedOutIds(conversation, cards, feed, plans), [conversation, cards, feed, plans]);
  const isVisibleInConversation = useCallback((todo: Todo, target: string, main: boolean, owner: string | undefined): boolean => {
    if (!todo.role_pipeline) return false;
    if (owner && !sameManager(todo.manager, owner)) return false;
    return rolePipelineInConversation(todo, target, main, handedOut);
  }, [handedOut]);
  const seenActiveRef = useRef<Set<string>>(new Set());
  const lingerTimersRef = useRef<Map<string, number>>(new Map());
  const [lingering, setLingering] = useState<ReadonlySet<string>>(() => new Set());

  const activeTodos = useMemo(() => {
    if (!on) return [];
    const active = todos.filter((todo) => {
      if (!isVisibleInConversation(todo, conversation, isMain, manager)) return false;
      const state = todo.role_pipeline!.state;
      if (todo.done_at) return false;
      return ACTIVE_STATES.has(state);
    }).filter((todo) => {
      const state = rolePipelineEffectiveState(todo.role_pipeline);
      return !!state && ACTIVE_STATES.has(state);
    });
    // A real startup failure is settled with a done_at only because its task closed on launch; keep it visible.
    const failed = todos.filter((todo) =>
      isVisibleInConversation(todo, conversation, isMain, manager) &&
      rolePipelineEffectiveState(todo.role_pipeline) === "failed");
    const candidates = failed.length === 0 ? active : [...new Map([...active, ...failed].map((todo) => [todo.id, todo])).values()];
    // The server's visible_in_dock is authoritative; closed, cancelled, superseded and completed tasks never linger.
    return candidates.filter(rolePipelineVisibleInDock);
  }, [on, todos, conversation, isMain, manager, isVisibleInConversation]);

  const completedLingeringTodos = useMemo(() => {
    if (!on || lingering.size === 0) return [];
    return todos.filter((todo) => {
      if (!isVisibleInConversation(todo, conversation, isMain, manager)) return false;
      return lingering.has(todo.id) && todo.role_pipeline!.state === "completed";
    });
  }, [on, todos, conversation, isMain, manager, lingering, isVisibleInConversation]);

  useEffect(() => {
    if (!on) return;
    const activeIds = new Set(activeTodos.map((x) => x.id));
    for (const id of activeIds) seenActiveRef.current.add(id);

    for (const todo of todos) {
      if (!isVisibleInConversation(todo, conversation, isMain, manager)) continue;
      if (rolePipelineEffectiveState(todo.role_pipeline) === "completed" && seenActiveRef.current.has(todo.id) && !lingerTimersRef.current.has(todo.id)) {
        seenActiveRef.current.delete(todo.id);
        setLingering((prev) => {
          const next = new Set(prev);
          next.add(todo.id);
          return next;
        });
        const timer = window.setTimeout(() => {
          lingerTimersRef.current.delete(todo.id);
          setLingering((prev) => {
            if (!prev.has(todo.id)) return prev;
            const next = new Set(prev);
            next.delete(todo.id);
            return next;
          });
        }, LINGER_COMPLETED_MS);
        lingerTimersRef.current.set(todo.id, timer);
      }
    }
  }, [on, todos, activeTodos, conversation, isMain, manager, isVisibleInConversation]);

  useEffect(() => {
    const timers = lingerTimersRef.current;
    return () => {
      for (const id of timers.values()) window.clearTimeout(id);
      timers.clear();
    };
  }, []);

  const combined = useMemo(() => {
    const map = new Map<string, Todo>();
    for (const todo of activeTodos) map.set(todo.id, todo);
    for (const todo of completedLingeringTodos) map.set(todo.id, todo);
    return [...map.values()];
  }, [activeTodos, completedLingeringTodos]);

  const rawStops = useStoppedStages(combined);
  const sorted = useMemo(() => {
    return combined
      .map((todo, i) => ({ todo, stopped: rawStops[i], hasLiveAsk: rolePipelineHasLiveDirectAsk(todo, interactions, directUserInteraction) }))
      .sort((a, b) => {
        const rankDiff = urgencyRank(a.todo, a.stopped) - urgencyRank(b.todo, b.stopped);
        if (rankDiff !== 0) return rankDiff;
        return (b.todo.role_pipeline!.updated_at || "").localeCompare(a.todo.role_pipeline!.updated_at || "");
      });
  }, [combined, rawStops, interactions]);

  return { on, items: sorted };
}

/** One-shot brief handoff cue ("调查完成 → 实现") when a single pipeline advances stages. */
function useStageHandoff(todo: Todo | undefined): string | null {
  const prevRef = useRef<{ id: string; current: number; kind: string } | null>(null);
  const timerRef = useRef<number | null>(null);
  const [flash, setFlash] = useState<string | null>(null);

  useEffect(() => {
    if (!todo?.role_pipeline) {
      prevRef.current = null;
      setFlash(null);
      return;
    }
    const rp = todo.role_pipeline;
    const currentKind = rp.stages[rp.current]?.kind ?? "custom";
    const prev = prevRef.current;
    if (prev && prev.id === todo.id && rp.current > prev.current && rolePipelineEffectiveState(rp) === "running") {
      setFlash(t("role-pipeline.dock_handoff", { from: stageKindLabel(prev.kind), to: stageKindLabel(currentKind) }));
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
      timerRef.current = window.setTimeout(() => {
        timerRef.current = null;
        setFlash(null);
      }, HANDOFF_FLASH_MS);
    }
    prevRef.current = { id: todo.id, current: rp.current, kind: currentKind };
  }, [todo?.id, todo?.role_pipeline?.current, todo?.role_pipeline?.state, todo?.role_pipeline?.effective_state, todo?.role_pipeline?.stages]);

  useEffect(() => () => {
    if (timerRef.current !== null) window.clearTimeout(timerRef.current);
  }, []);

  return flash;
}

/** Default-exported dock widget rendered in capsule mode (in the capsule row) or panel mode (expanded card above). */
export default function MainPipelineDock(props: MainPipelineDockProps) {
  const { on, items } = useConversationPipelines(props.conversation, props.isMain, props.manager);
  const hasItems = on && items.length > 0;
  const { onHasItemsChange, open, onClose } = props;

  useEffect(() => {
    onHasItemsChange?.(hasItems);
  }, [hasItems, onHasItemsChange]);

  useEffect(() => {
    if (open && !hasItems) onClose();
  }, [open, hasItems, onClose]);

  useEffect(() => {
    if (!open || props.mode !== "panel") return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, props.mode, onClose]);

  if (!hasItems) return null;
  if (props.mode === "capsule") {
    return (
      <PipelineCapsule
        items={items}
        open={props.open}
        panelId={props.panelId}
        onToggle={props.onToggle}
        className={props.capsuleClassName}
      />
    );
  }
  if (!props.open) return null;
  return (
    <PipelineExpandedPanel
      items={items}
      panelId={props.panelId}
      conversation={props.conversation}
      isMain={props.isMain}
      manager={props.manager}
      onClose={props.onClose}
    />
  );
}

function PipelineCapsule({
  items,
  open,
  panelId,
  onToggle,
  className,
}: {
  items: { todo: Todo; stopped?: StoppedStage; hasLiveAsk?: boolean }[];
  open: boolean;
  panelId: string;
  onToggle: () => void;
  className: string;
}) {
  const single = items.length === 1 ? items[0] : undefined;
  const handoffText = useStageHandoff(single?.todo);
  const hasFatal = items.some((x) => x.stopped?.red);
  // Only a pipeline with no scope home and no live direct ask is counted on the dock surface; a scope-homed or
  // live-asked pipeline is a non-additive view of its owning tray/tree count (U8-PIPELINE-ONCE).
  const ownerNeeds = items.filter((x) => rolePipelineNeedsOwner(x.todo)).length;
  const needsCount = items.filter((x) => rolePipelineDockOwnsCount(x.todo, x.hasLiveAsk)).length;
  const autoCount = items.filter((x) => rolePipelineAutoProcessing(x.todo)).length;
  const reworkCount = items.filter((x) => rolePipelineAutoProcessing(x.todo) && rolePipelineEffectiveState(x.todo.role_pipeline) === "rework").length;
  const allGreen = items.every((x) => rolePipelineEffectiveState(x.todo.role_pipeline) === "completed" || rolePipelineEffectiveState(x.todo.role_pipeline) === "pending_review");
  const isAlert = ownerNeeds > 0 || reworkCount > 0;
  const reduce = reducedMotion();

  let labelText: string;
  if (single) {
    const rp = single.todo.role_pipeline!;
    const state = rolePipelineEffectiveState(rp)!;
    const attentionState = rolePipelineAttention(rp);
    const total = rp.total || rp.stages.length;
    const stepNum = Math.min(total, Math.max(1, rp.current + 1));
    const currentStage = rp.stages[rp.current];
    const kindWord = currentStage ? stageKindLabel(currentStage.kind) : stageKindLabel("custom");
    const prefix = attentionState === "terminal"
      ? ""
      : [rolePipelineAttentionWord(rp), attentionState === "auto_processing" ? rolePipelineHandlerText(rp, false) : ""].filter(Boolean).join(" · ") + " · ";
    let core: string;
    if (single.stopped) {
      core = `${single.stopped.label} · ${kindWord} ${stepNum}/${total}`;
    } else if (state === "completed") {
      core = `${t("role-pipeline.state_completed")} · ${total}/${total}`;
    } else if (state === "pending_review") {
      core = `${t("role-pipeline.state_pending_review")} · ${total}/${total}`;
    } else if (state === "needs_user") {
      core = `${rolePipelineParked(single.todo) ? t("todos.status_parked") : t("role-pipeline.state_needs_user")} · ${kindWord} ${stepNum}/${total}`;
    } else if (state === "blocked") {
      core = `${t("role-pipeline.state_blocked")} · ${kindWord} ${stepNum}/${total}`;
    } else if (state === "rework") {
      core = `${t("role-pipeline.state_rework")} · ${kindWord} ${stepNum}/${total}`;
    } else if (state === "ready") {
      core = t("role-pipeline.dock_queued", { current: stepNum, total });
    } else if (state !== "running") {
      core = rolePipelineStateWord(state);
    } else if (handoffText) {
      core = handoffText;
    } else {
      core = t("role-pipeline.dock_single_stage", { stage: kindWord, current: stepNum, total });
    }
    labelText = `${prefix}${core}`;
  } else {
    const suffix = needsCount > 0
      ? t("role-pipeline.dock_multi_needs", { count: needsCount })
      : reworkCount > 0
        ? t("role-pipeline.dock_multi_rework", { count: reworkCount })
        : autoCount > 0
          ? t("role-pipeline.dock_multi_auto", { count: autoCount })
          : "";
    labelText = `${t("role-pipeline.pulse", { count: items.length })}${suffix}`;
  }

  const toneClass = open
    ? "bg-surface text-ink shadow-btn border border-line"
    : hasFatal
      ? "bg-red-tint border border-red/35 text-red hover:opacity-95"
      : isAlert
        ? "bg-orange-tint border border-orange/35 text-orange hover:opacity-95"
        : allGreen
          ? "bg-green-tint border border-green/35 text-green hover:opacity-95"
          : "bg-surface border border-line/80 text-ink shadow-card hover:bg-hover";

  const ariaLabel = `${labelText} · ${t(open ? "role-pipeline.dock_collapse" : "role-pipeline.dock_expand")}`;

  return (
    <button
      type="button"
      data-pipeline-dock-capsule
      data-pipeline-dock-count={items.length}
      data-pipeline-dock-needs={needsCount}
      data-pipeline-dock-attention={single ? rolePipelineAttention(single.todo.role_pipeline) : ownerNeeds > 0 ? "owner_action_required" : "auto_processing"}
      data-pipeline-dock-handler={single?.todo.role_pipeline?.handler?.kind}
      data-pipeline-dock-state={single ? rolePipelineEffectiveState(single.todo.role_pipeline) : isAlert ? "attention" : "active"}
      aria-expanded={open}
      aria-controls={open ? panelId : undefined}
      aria-label={ariaLabel}
      onClick={onToggle}
      style={reduce ? undefined : { animation: `fade-up ${SETTLE_MS}ms ${EASE} both` }}
      className={cx(
        className,
        "gap-2 font-medium transition-colors",
        toneClass,
      )}
    >
      {single ? (
        <MicroStageBar summary={single.todo.role_pipeline!} stopped={single.stopped} ignite={rolePipelineEffectiveState(single.todo.role_pipeline) === "running" && single.todo.role_pipeline!.current === 0 && !single.todo.role_pipeline!.last_head} />
      ) : (
        <Icon name="workflow" size={13} className="shrink-0 opacity-85" />
      )}
      <span data-pipeline-dock-label className="whitespace-nowrap tabular-nums">
        {labelText}
      </span>
      {single && (
        <span className="hidden max-w-[140px] truncate text-label font-normal text-ink-3 sm:inline">
          {single.todo.title}
        </span>
      )}
      <Icon
        name="chevron"
        size={12}
        stroke={2.2}
        className={cx("shrink-0 opacity-70 transition-transform", !open && "rotate-180")}
        style={{ transitionDuration: `${MOVE_MS}ms`, transitionTimingFunction: EASE }}
      />
    </button>
  );
}

function PipelineExpandedPanel({
  items,
  panelId,
  conversation,
  isMain,
  manager,
  onClose,
}: {
  items: { todo: Todo; stopped?: StoppedStage; hasLiveAsk?: boolean }[];
  panelId: string;
  conversation: string;
  isMain: boolean;
  manager?: string;
  onClose: () => void;
}) {
  const headingId = useId();
  const reduce = reducedMotion();

  if (items.length === 1) {
    return (
      <section
        id={panelId}
        aria-labelledby={headingId}
        data-pipeline-dock-panel="single"
        style={reduce ? undefined : { animation: `fade-up ${SETTLE_MS}ms ${EASE} both` }}
        className="flex max-h-[48vh] min-h-0 flex-col overflow-y-auto overscroll-contain rounded-card border border-line bg-surface shadow-card"
      >
        <SinglePipelineCard entry={items[0]} headingId={headingId} onClose={onClose} />
      </section>
    );
  }

  const ownerNeeds = items.filter((x) => rolePipelineNeedsOwner(x.todo)).length;
  const needsCount = items.filter((x) => rolePipelineDockOwnsCount(x.todo, x.hasLiveAsk)).length;
  const autoCount = items.filter((x) => rolePipelineAutoProcessing(x.todo)).length;
  const reworkCount = items.filter((x) => rolePipelineAutoProcessing(x.todo) && rolePipelineEffectiveState(x.todo.role_pipeline) === "rework").length;
  const titleSuffix = needsCount > 0
    ? t("role-pipeline.dock_multi_needs", { count: needsCount })
    : reworkCount > 0
      ? t("role-pipeline.dock_multi_rework", { count: reworkCount })
      : autoCount > 0
        ? t("role-pipeline.dock_multi_auto", { count: autoCount })
        : "";

  return (
    <section
      id={panelId}
      aria-labelledby={headingId}
      data-pipeline-dock-panel="multi"
      style={reduce ? undefined : { animation: `fade-up ${SETTLE_MS}ms ${EASE} both` }}
      className="flex max-h-[48vh] min-h-0 flex-col overflow-hidden rounded-card border border-line bg-surface shadow-card"
    >
      <div className="flex shrink-0 items-center gap-1 border-b border-line py-1.5 pr-1.5 pl-3">
        <Icon name="workflow" size={14} className="shrink-0 text-ink-3" />
        <h2 id={headingId} className="min-w-0 flex-1 truncate text-meta font-semibold text-ink">
          {t("role-pipeline.dock_title_multi", { count: items.length })}
          {titleSuffix && <span className={cx("font-normal", ownerNeeds > 0 || reworkCount > 0 ? "text-orange" : "text-ink-3")}>{titleSuffix}</span>}
        </h2>
        <Button
          tone="quiet"
          size="sm"
          className="touch-hit pr-1 pl-2"
          onClick={() => {
            onClose();
            navigate({ name: "todos", view: "list", ...(isMain ? {} : { conversation, manager }) });
          }}
        >
          {t("role-pipeline.dock_all_tasks")}
          <Icon name="chevronRight" size={12} />
        </Button>
        <IconButton icon="x" label={t("role-pipeline.dock_collapse")} size={28} iconSize={14} onClick={onClose} />
      </div>
      <div className="flex min-h-0 flex-col divide-y divide-line overflow-y-auto overscroll-contain">
        {items.map(({ todo, stopped }) => {
          const rp = todo.role_pipeline!;
          return (
            <div key={todo.id} data-pipeline-dock-item={todo.id} className="flex min-w-0 flex-col gap-1 px-3 py-2 transition-colors hover:bg-hover/60">
              <div className="flex min-w-0 items-center gap-2">
                <button
                  type="button"
                  onClick={() => { onClose(); openTask(todo.id); }}
                  className="min-w-0 flex-1 truncate text-left text-meta font-medium text-ink hover:underline"
                >
                  {todo.title}
                </button>
                <span className={cx("shrink-0 rounded-full px-2 py-0.5 text-submeta font-medium whitespace-nowrap", stateBadgeClass(rolePipelineEffectiveState(rp)!, stopped))}>
                  {stateLabel(rolePipelineEffectiveState(rp)!, stopped)}
                </span>
                <button
                  type="button"
                  aria-label={t("role-pipeline.dock_view_details")}
                  onClick={() => { onClose(); openTask(todo.id); }}
                  className="touch-hit flex size-6 shrink-0 items-center justify-center rounded-full text-ink-3 hover:bg-hover hover:text-ink"
                >
                  <Icon name="chevronRight" size={13} />
                </button>
              </div>
              <PipelineAttentionSummary summary={rp} className="text-xs" />
              <RolePipelineMiniRail todo={todo} className="mt-0" showAttention={false} showRecovery={false} />
              <PipelineRecoveryActions compact todoId={todo.id} manager={todo.manager} summary={rp} className="mt-0.5" />
            </div>
          );
        })}
      </div>
    </section>
  );
}

function SinglePipelineCard({
  entry,
  headingId,
  onClose,
}: {
  entry: { todo: Todo; stopped?: StoppedStage };
  headingId: string;
  onClose: () => void;
}) {
  const { todo, stopped } = entry;
  const rp = todo.role_pipeline!;
  const [roles, setRoles] = useState<CollaborationRole[] | null>(null);
  const [busy, setBusy] = useState(false);
  const menu = useMenu();

  const state = rolePipelineEffectiveState(rp)!;
  const attentionState = rolePipelineAttention(rp);
  const ownerAction = attentionState === "owner_action_required";
  const rework = state === "rework";
  const needsUser = state === "needs_user";
  const blocked = state === "blocked";
  const attention = ownerAction || rework;
  const active = state === "running" || state === "rework" || state === "blocked" || state === "ready" ||
    (stopped !== undefined && state !== "task_waiting" && state !== "closed");
  const canSwap = state === "running" || state === "rework" || state === "ready" ||
    (stopped !== undefined && (rp.state === "running" || rp.state === "rework" || rp.state === "ready") && state !== "task_waiting" && state !== "closed");
  const hasSuggested = (rp.suggested_actions?.length ?? 0) > 0;
  const canResume = blocked && !stopped && !hasSuggested;
  const canCancel = state !== "pending_review" && state !== "completed" && state !== "cancelled" && state !== "task_waiting" && state !== "closed";
  const currentStage = rp.stages[rp.current];
  const parallelCurrent = (currentStage?.verify_seats?.length ?? 0) > 1;
  const hasParallelSeats = (currentStage?.verify_seats?.length ?? 0) > 0;
  const total = rp.total || rp.stages.length;
  const stepNum = Math.min(total, Math.max(1, rp.current + 1));

  const openSwap = useCallback((e: React.MouseEvent<HTMLElement>) => {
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
      expectedRevision: rp.revision, idempotencyKey: newRolePipelineKey(),
    }).then(async () => {
      announceRolePipelineChange(todo.id);
      await refreshTodos();
      toast(t("role-pipeline.hot_swapped", { role: role.role }), "ok");
    }).catch(async (err) => {
      const { text, refresh } = rolePipelineRecoveryError(err);
      if (refresh) { announceRolePipelineChange(todo.id); await refreshTodos(); }
      toast(text, "error");
    }).finally(() => setBusy(false));
  }, [menu, rp.revision, todo.id, todo.manager]);

  const resume = useCallback(() => {
    setBusy(true);
    void resumeRolePipeline(todo.id, todo.manager).then(async () => {
      announceRolePipelineChange(todo.id);
      await refreshTodos();
    }).catch(async (err) => {
      const { text, refresh } = rolePipelineRecoveryError(err);
      if (refresh) { announceRolePipelineChange(todo.id); await refreshTodos(); }
      toast(text, "error");
    }).finally(() => setBusy(false));
  }, [todo.id, todo.manager]);

  const cancel = useCallback(() => {
    setBusy(true);
    void cancelRolePipeline(todo.id, todo.manager, { expectedRevision: rp.revision, idempotencyKey: newRolePipelineKey() }).then(async () => {
      announceRolePipelineChange(todo.id);
      await refreshTodos();
    }).catch(async (err) => {
      const { text, refresh } = rolePipelineRecoveryError(err);
      if (refresh) { announceRolePipelineChange(todo.id); await refreshTodos(); }
      toast(text, "error");
    }).finally(() => setBusy(false));
  }, [rp.revision, todo.id, todo.manager]);

  const pulseText = stopped
    ? stopped.label
    : rp.human_reason || (attention
      ? rolePipelineStateWord(state)
      : rp.last_swap
        ? t("role-pipeline.hot_swap_receipt", { from: rp.last_swap.from_role, to: rp.last_swap.to_role })
        : state === "ready"
          ? t("role-pipeline.dock_pulse_queued")
          : state === "pending_review"
            ? t("role-pipeline.dock_pulse_review")
            : state === "completed"
              ? t("role-pipeline.dock_pulse_completed")
              : state === "task_waiting" || state === "closed" || state === "cancelled"
                ? rolePipelineStateWord(state)
                : t("role-pipeline.dock_pulse_waiting"));

  return (
    <div data-pipeline-attention={attentionState} data-pipeline-handler={rp.handler?.kind} className="flex flex-col gap-2.5 p-3">
      <div className="flex min-w-0 items-center gap-2">
        <Icon name="workflow" size={14} className="shrink-0 text-ink-3" />
        <button
          type="button"
          id={headingId}
          onClick={() => { onClose(); openTask(todo.id); }}
          className="min-w-0 flex-1 truncate text-left text-meta font-semibold text-ink hover:underline"
        >
          {todo.title}
        </button>
        <span className={cx("shrink-0 rounded-full px-2 py-0.5 text-submeta font-medium whitespace-nowrap", stateBadgeClass(state, stopped))}>
          {stateLabel(state, stopped)}
        </span>
        {rework && rp.max_rework_rounds > 0 && (
          <span className="shrink-0 rounded-full border border-orange/45 bg-orange-tint px-1.5 py-px text-submeta font-medium text-orange tabular-nums">
            {t("role-pipeline.rework_count", { count: rp.rework_rounds, max: rp.max_rework_rounds })}
          </span>
        )}
        <IconButton icon="x" label={t("role-pipeline.dock_collapse")} size={28} iconSize={14} onClick={onClose} />
      </div>

      <div className="flex flex-col gap-1.5">
        <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-label">
          {rp.stages.map((stage, i) => {
            const isCurrent = (active || needsUser) && (!!stage.current || i === rp.current);
            const isDone = !!stage.done && !(rework && stage.sent_back) && !isCurrent;
            const halted = isCurrent && stopped;
            const glyph = (attention && stage.sent_back) || (blocked && isCurrent) || halted ? "!" : isDone ? "✓" : isCurrent ? "●" : "○";
            return (
              <span key={`${stage.id}-${i}`} className="inline-flex items-center gap-1.5">
                <span
                  data-dock-stage={i}
                  className={cx(
                    "inline-flex items-center gap-1 whitespace-nowrap rounded-full border px-2 py-0.5 transition-colors",
                    stagePillTone(isDone, isCurrent, !!stage.sent_back, rework, needsUser, blocked, halted || undefined),
                  )}
                  style={{ transitionDuration: `${MOVE_MS}ms`, transitionTimingFunction: EASE }}
                >
                  <span aria-hidden className="text-xs">{glyph}</span>
                  <span className="font-medium">{stageKindLabel(stage.kind)}</span>
                  <span className="font-normal opacity-75">{stage.role}</span>
                </span>
                {i < rp.stages.length - 1 && <span aria-hidden className="text-ink-3/70">→</span>}
              </span>
            );
          })}
        </div>
        {parallelCurrent && currentStage?.verify_seats && (
          <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-label">
            <span className="shrink-0 text-ink-3">{t("role-pipeline.parallel_label")}</span>
            <VerifySeatPills seats={currentStage.verify_seats} live={state === "running" || state === "rework"} />
          </div>
        )}
      </div>

      <PipelineAttentionSummary summary={rp} className="text-label" />

      <div className="flex min-w-0 items-center gap-2 rounded-control bg-inset px-2.5 py-1.5 text-label">
        <span className="shrink-0 font-medium text-ink-3 tabular-nums">
          {t("role-pipeline.dock_stage_label", { current: stepNum, total })}
        </span>
        {rp.last_head && <span className="shrink-0 font-mono text-ink-3">{shortHead(rp.last_head)}</span>}
        <span
          data-pipeline-dock-pulse
          className={cx("min-w-0 flex-1 truncate", (attention || stopped) ? (stopped?.red ? "text-red" : "text-orange") : "text-ink-2")}
        >
          {pulseText}
        </span>
      </div>

      <PipelineTechnicalDetails summary={rp} />

      <div className="flex flex-wrap items-center justify-end gap-2">
        {canCancel && !canResume && (
          <Button
            tone="quiet"
            size="sm"
            disabled={busy}
            onClick={cancel}
            testId="pipeline-dock-cancel"
          >
            {t("role-pipeline.cancel")}
          </Button>
        )}
        {canResume && (
          <>
            <Button
              tone="quiet"
              size="sm"
              disabled={busy}
              onClick={cancel}
              testId="pipeline-dock-cancel"
            >
              {t("role-pipeline.cancel")}
            </Button>
            <Button
              tone="secondary"
              size="sm"
              disabled={busy}
              onClick={resume}
              testId="pipeline-dock-resume"
            >
              {t(rolePipelineResumeLabelKey(rp))}
            </Button>
          </>
        )}
        <PipelineRecoveryActions todoId={todo.id} manager={todo.manager} summary={rp} revision={rp.revision} onChanged={() => refreshTodos()} />
        {canSwap && (
          <Button
            tone="secondary"
            size="sm"
            icon="arrowLeftRight"
            disabled={busy || hasParallelSeats}
            onClick={openSwap}
            testId="pipeline-dock-swap"
          >
            {t("role-pipeline.hot_swap")}
          </Button>
        )}
        <Button
          tone="primary"
          size="sm"
          onClick={() => { onClose(); openTask(todo.id); }}
          testId="pipeline-dock-details"
        >
          {t("role-pipeline.dock_view_details")}
          <Icon name="chevronRight" size={12} />
        </Button>
      </div>

      {menu.anchor && (
        <Menu
          anchor={menu.anchor}
          onClose={menu.close}
          width={250}
          items={(roles ?? []).map((role) => ({
            key: role.role,
            label: `${role.role} · ${role.name}`,
            detail: [role.capability, role.readonly ? t("role-pipeline.readonly") : role.worktree ? t("role-pipeline.worktree") : ""].filter(Boolean).join(" · "),
            checked: currentStage?.role === role.role,
            onSelect: () => swapTo(role),
          }))}
        />
      )}
    </div>
  );
}
