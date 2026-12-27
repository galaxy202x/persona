import { useDeferredValue, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { clock } from "../../lib/format";
import { stateName } from "../../lib/state-labels";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import {
  deriveTaskStoryDiagram,
  resolveTaskStoryDiagramSelection,
  type TaskStoryDiagramNode,
  type TaskStoryDiagramSelection,
  type TaskStoryDiagramSlot,
  type TaskStoryDiagramState,
  type TaskStoryDiagramStory,
} from "./task-story-diagram";
import { projectTasksDetailToolbar, TASKS_STORY_DIAGRAM } from "./tasks-detail-toolbar-placements";

export interface TaskStoryDiagramProps {
  /** Immutable Task Story snapshot for this one task only. */
  story: TaskStoryDiagramStory;
  /** False when the host's existing story feed is disconnected. */
  connected: boolean;
  /** The host's container/layout decision; narrow scenes retain the complete text flow. */
  narrow?: boolean;
  /** Controlled by the host; resolve current evidence with `resolveTaskStoryDiagramSelection(model, selectedNodeId)`. */
  selectedNodeId?: TaskStoryDiagramSlot | null;
  selectionContext?: (node: TaskStoryDiagramNode) => ReactNode;
  onSelectNode: (selection: TaskStoryDiagramSelection | null) => void;
  className?: string;
}

function stateLabel(state: TaskStoryDiagramState): string {
  if (state === "current") return t("task-story-diagram.current");
  return stateName(state);
}

function StateIcon({ state }: { state: TaskStoryDiagramState }) {
  if (state === "done") return <Icon name="check" size={12} className="shrink-0 text-green" />;
  if (state === "current") return <StatusMark state="working" size="sm" label={false} />;
  if (state === "needs_you") return <StatusMark state="needs_you" size="sm" label={false} />;
  return <span aria-hidden className="size-2 shrink-0 rounded-full border border-ink-3" />;
}

function nodeLabel(node: TaskStoryDiagramNode): string {
  return node.worker_count > 1
    ? t("task-story-diagram.parallel_workers", { count: node.worker_count })
    : node.label;
}

function nodeDetail(node: TaskStoryDiagramNode): string {
  return [
    node.reported ? t("task-story-diagram.reported") : "",
    node.completed_count > 1 ? t("task-story-diagram.completed_steps", { count: node.completed_count }) : "",
    node.blocker_count > 1 ? t("task-story-diagram.attention_items", { count: node.blocker_count }) : "",
  ].filter(Boolean).join(" · ");
}

function nodeBorder(node: TaskStoryDiagramNode): string {
  if (node.current_focus) return "border-accent";
  if (node.state === "not_started") return "border-line-strong";
  return "border-line";
}

function Members({ node, truncate = false }: { node: TaskStoryDiagramNode; truncate?: boolean }) {
  return (
    <ul className="grid gap-1">
      {node.members.map((member) => (
        <li key={member.id} data-member={member.id} data-worker={node.id === "current" ? member.id : undefined}
          className="flex min-w-0 items-center gap-2 text-xs leading-4">
          <StateIcon state={member.state} />
          <span className="shrink-0 text-ink-3">{stateLabel(member.state)}</span>
          <span className={cx("min-w-0 flex-1 text-ink-2", truncate ? "truncate" : "break-words")} title={member.label}>{member.label}</span>
          {member.reported && <span className="shrink-0 text-ink-3">{t("task-story-diagram.reported")}</span>}
        </li>
      ))}
    </ul>
  );
}

const EMPTY_EXPANDED: ReadonlySet<TaskStoryDiagramSlot> = new Set();

/** A read-only, evidence-filtering flowchart. The host scene remains the only evidence source. */
export function TaskStoryDiagram({
  story,
  connected,
  narrow = false,
  selectedNodeId = null,
  selectionContext,
  onSelectNode,
  className,
}: TaskStoryDiagramProps) {
  // Feed revisions are deferrable so React can coalesce websocket bursts. A task switch is never deferred,
  // and expansion/selection updates remain urgent.
  const deferred = useDeferredValue(story);
  const shown = deferred.task_id === story.task_id ? deferred : story;
  const publicPlacements = usePublicUIPlacements();
  const detailPlacement = useMemo(
    () => projectTasksDetailToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const model = useMemo(() => deriveTaskStoryDiagram(shown, { narrow }), [shown, narrow]);
  const selectedNode = model.nodes.find((node) => node.id === selectedNodeId);
  const graph = useRef<HTMLDivElement>(null);
  // Move only the graph, only on opening. Later revisions must respect the reader's scroll.
  useLayoutEffect(() => {
    const viewport = graph.current;
    if (!viewport) return;
    let observer: ResizeObserver | undefined;
    const center = () => {
      const focus = viewport.querySelector<HTMLElement>("[data-current-focus]");
      if (!viewport.clientWidth || !focus) return;
      viewport.scrollLeft = focus.offsetLeft + (focus.offsetWidth - viewport.clientWidth) / 2;
      observer?.disconnect();
    };
    if (viewport.clientWidth) center();
    else if (typeof ResizeObserver !== "undefined") {
      // A folded detail pane mounts before it has a width.
      observer = new ResizeObserver(center);
      observer.observe(viewport);
      return () => observer?.disconnect();
    }
  }, [model.task_id, model.kind, detailPlacement.showStoryDiagram]);
  const id = useId();
  const [expanded, setExpanded] = useState<{ taskId: string; slots: ReadonlySet<TaskStoryDiagramSlot> }>(() => ({
    taskId: story.task_id,
    slots: EMPTY_EXPANDED,
  }));
  const expandedSlots = expanded.taskId === model.task_id ? expanded.slots : EMPTY_EXPANDED;

  const toggleExpanded = (slot: TaskStoryDiagramSlot) => {
    setExpanded((previous) => {
      const before = previous.taskId === model.task_id ? previous.slots : EMPTY_EXPANDED;
      const next = new Set(before);
      if (!next.delete(slot)) next.add(slot);
      return { taskId: model.task_id, slots: next };
    });
  };

  const select = (node: TaskStoryDiagramNode) => {
    onSelectNode(selectedNodeId === node.id ? null : resolveTaskStoryDiagramSelection(model, node.id));
  };
  // Text and graph are two layouts of the same authored controls, not two registered placements.
  const nodeButtons = model.nodes.map((node) => {
    const selected = selectedNodeId === node.id;
    const at = model.kind === "diagram" ? model.layout.nodes.find((candidate) => candidate.id === node.id) : undefined;
    const button = detailPlacement.showStoryDiagram && <button type="button" data-select-node={node.id}
      data-ui-placement={TASKS_STORY_DIAGRAM} aria-pressed={selected}
      aria-current={node.current_focus ? "step" : undefined} title={nodeLabel(node)} onClick={() => select(node)}
      className={model.kind === "text" ? cx(
        "flex w-full min-w-0 items-start gap-2 rounded-control px-2.5 py-2 text-left",
        "focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent",
        selected && "ring-2 ring-accent",
      ) : cx(
        "flex size-full min-w-0 flex-col rounded-control border bg-canvas px-2.5 py-2 text-left",
        "transition-[box-shadow,border-color] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent",
        node.state === "not_started" && "border-dashed",
        node.state === "needs_you" && "shadow-edge-needs",
        nodeBorder(node), selected && "ring-2 ring-accent",
      )}>
      {model.kind === "text" ? <>
        <span className="mt-0.5 flex shrink-0 items-center"><StateIcon state={node.state} /></span>
        <span className="shrink-0 text-ink-3">{stateLabel(node.state)}</span>
        <span className="min-w-0 flex-1 break-words text-ink-2">{nodeLabel(node)}</span>
        {nodeDetail(node) && <span className="shrink-0 text-ink-3">{nodeDetail(node)}</span>}
      </> : <>
        <span className="flex h-5 min-w-0 shrink-0 items-center gap-1.5 text-xs font-medium text-ink-2">
          <StateIcon state={node.state} /><span>{stateLabel(node.state)}</span>
        </span>
        <span className="mt-1 line-clamp-2 max-h-8 min-w-0 shrink-0 overflow-hidden break-words text-xs leading-4 font-medium text-ink">
          {nodeLabel(node)}
        </span>
        <span className="mt-auto flex h-4 min-w-0 items-center pr-5 text-xs leading-4 text-ink-3">
          <span className="truncate">{nodeDetail(node)}</span>
        </span>
      </>}
    </button>;
    return { node, at, button };
  });

  if (detailPlacement.showStoryDiagram) return (
    <section aria-label={t("task-story-diagram.label")} data-task-story-diagram={model.task_id}
      data-source-revision={model.source_revision} data-stale={!connected || undefined}
      className={cx("min-w-0 rounded-control border border-line bg-surface p-3", className)}>
      <header className="mb-3 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
        <h3 className="flex min-w-0 items-center gap-1.5 text-xs font-semibold text-ink">
          <Icon name="workflow" size={14} className="shrink-0 text-ink-3" />
          {t("task-story-diagram.label")}
        </h3>
        <span className="ml-auto flex items-center gap-2 text-xs text-ink-3">
          {!connected && (
            <span className="flex items-center gap-1.5 text-status-needs-ink" data-stale-label="">
              <StatusMark state="offline" size="sm" label={false} />
              {t("task-story-diagram.stale")}
            </span>
          )}
          <span data-updated-at={model.as_of} className="tabular-nums">
            {t("task-story-diagram.updated", { time: clock(model.as_of) || t("task-story-diagram.unknown_time") })}
          </span>
        </span>
      </header>

      {selectedNode && selectionContext && <p role="status" data-task-story-selection={selectedNode.id}
        className="mb-2 text-meta text-ink-2 [overflow-wrap:anywhere]">
        {selectionContext(selectedNode)}
      </p>}
      {model.kind === "text" ? (
        <div data-task-story-diagram-text="" data-fallback-reason={model.reason}>
          <p className="mb-2 text-xs text-ink-3">{t("task-story-diagram.text_view")}</p>
          <ol className="grid gap-1.5">
            {nodeButtons.map(({ node, button }) => (
              <li key={node.id} data-text-node={node.id} data-state={node.state}
                data-current-focus={node.current_focus ? "" : undefined}
                className={cx("min-w-0 rounded-control border bg-canvas text-xs leading-4", nodeBorder(node))}>
                {button}
                {node.members.length > 1 && (
                  <div className="border-t border-line px-2.5 py-2" data-text-members={node.id}>
                    <Members node={node} />
                  </div>
                )}
              </li>
            ))}
          </ol>
        </div>
      ) : (
        <>
          <div className="mb-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-ink-3" data-edge-legend="">
            <span className="flex items-center gap-1.5">
              <span aria-hidden className="w-6 border-t border-ink-3" />
              {t("task-story-diagram.recorded_edges")}
            </span>
            <span className="flex items-center gap-1.5">
              <span aria-hidden className="w-6 border-t border-dashed border-ink-3" />
              {t("task-story-diagram.planned_edges")}
            </span>
          </div>
          <div ref={graph} className="overflow-x-auto overscroll-contain" data-task-story-diagram-graph="">
            <div className="relative" style={{ width: model.layout.width, height: model.layout.height }}>
              <svg width={model.layout.width} height={model.layout.height} viewBox={model.layout.viewBox.join(" ")}
                className="pointer-events-none absolute inset-0 block" aria-hidden>
                {model.layout.edges.map((edge) => (
                  <g key={`${edge.from}>${edge.to}`} data-edge={`${edge.from}>${edge.to}`} data-edge-kind={edge.kind}>
                    <path d={edge.path} fill="none" stroke="var(--ink-3)" strokeWidth={edge.kind === "recorded" ? 1.5 : 1.25}
                      strokeDasharray={edge.kind === "recorded" ? undefined : "5 4"} strokeLinecap="round" data-edge-line="" />
                    {edge.arrow && <path d={edge.arrow} fill="var(--ink-3)" />}
                  </g>
                ))}
              </svg>
              {nodeButtons.map(({ node, at, button }) => {
                if (!at) return null;
                const open = expandedSlots.has(node.id);
                return (
                  <div key={node.id} data-story-node={node.id} data-state={node.state}
                    data-current-focus={node.current_focus ? "" : undefined}
                    className="absolute" style={{ left: at.x, top: at.y, width: at.w, height: at.h }}>
                    {button}
                    {node.worker_count > 1 && (
                      <button type="button" data-expand-node={node.id} aria-expanded={open}
                        aria-controls={`${id}-${node.id}`} aria-label={t("task-story-diagram.toggle_workers", { count: node.worker_count })}
                        onClick={() => toggleExpanded(node.id)}
                        className="absolute right-1 bottom-1 flex size-6 items-center justify-center rounded-control text-ink-3 hover:bg-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent">
                        <Icon name="chevronRight" size={12} className={cx("transition-transform", open && "rotate-90")} />
                      </button>
                    )}
                  </div>
                );
              })}
            </div>
          </div>
          {model.nodes.filter((node) => expandedSlots.has(node.id) && node.worker_count > 1).map((node) => (
            <div key={node.id} id={`${id}-${node.id}`} data-expanded-node={node.id}
              className="mt-2 rounded-control bg-canvas px-2.5 py-2">
              <h4 className="mb-1 text-xs font-medium text-ink-2">{t("task-story-diagram.workers")}</h4>
              <Members node={node} truncate />
            </div>
          ))}
        </>
      )}
    </section>
  );
  return null;
}
