// Independent "Background & Timeline" workbench scene (#37328 Slice 3).
// Lazily loaded only when the user selects the Background & Timeline scene so first-screen and initial settings
// chunks pay 0 B. All preview grouping & protection enforcement runs through pure `projectTimeline()`.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import type { TimelineLockReason } from "../../../lib/assistant-timeline-wire";
import type { TimelineGroup, TimelineProjectedEntry } from "../../../lib/timeline-projection";
import type {
  UIPlacementTimelineClassID,
  UIPlacementTimelineDisclosure,
  UIPlacementTimelineGrouping,
  UIPlacementTimelinePosition,
  UIPlacementTimelineStyle,
} from "../../../lib/ui-placements-wire";
import { cx } from "../../../ui/atoms";
import { DisclosureBody, DisclosureHeader, DisclosureSection } from "../../../ui/DisclosureSection";
import { Icon } from "../../../ui/icons";
import { scrollBehavior } from "../../../ui/stream/motion";
import { TimelineAssistantBehaviorSection } from "./BackgroundBehaviorSection";
import {
  TIMELINE_PROTECTED_RULES,
  buildTimelinePreviewProjection,
  resolveTimelineWorkbenchState,
  type ResolvedTimelineClass,
  type TimelineLeafProvenance,
  type TimelinePreviewItem,
} from "./background-scene-model";
import type { WorkbenchController } from "./useWorkbenchController";
import { scopeLabelFor } from "./useWorkbenchNavigation";

type ClassFilter = "all" | "inside" | "outside" | "overridden";
type OutsideArchetype = "divider" | "card" | "notice";

export interface TimelineWorkbenchSceneProps {
  controller: WorkbenchController;
  previewDark: boolean;
  fullscreen?: boolean;
  inspectorOpen?: boolean;
}

function provenanceLabel(prov: TimelineLeafProvenance<unknown>): string {
  if (prov.overriddenInScope || prov.sourceKind === "override") {
    return t("settings-ui-layout.tl_source_overridden");
  }
  if (prov.sourceKind === "inherited_override" && prov.sourceScope) {
    return t("settings-ui-layout.tl_source_inherited_scope", { scope: scopeLabelFor(prov.sourceScope) });
  }
  if (prov.sourceKind === "baseline" && prov.sourceScope) {
    return t("settings-ui-layout.tl_source_baseline_scope", { scope: scopeLabelFor(prov.sourceScope) });
  }
  return t("settings-ui-layout.tl_source_default");
}

function lockReasonLabel(reason: TimelineLockReason | undefined): string {
  switch (reason) {
    case "pending":
      return t("settings-ui-layout.tl_lock_badge_pending");
    case "owner_content":
      return t("settings-ui-layout.tl_lock_badge_owner");
    case "failure_or_alert":
      return t("settings-ui-layout.tl_lock_badge_alert");
    default:
      return t("settings-ui-layout.tl_lock_badge_unconfirmed");
  }
}

function disclosureOptionLabel(value: UIPlacementTimelineDisclosure): string {
  return value === "expanded"
    ? t("settings-ui-layout.tl_disclosure_expanded")
    : t("settings-ui-layout.tl_disclosure_collapsed");
}

function groupingOptionLabel(value: UIPlacementTimelineGrouping): string {
  if (value === "same_class") return t("settings-ui-layout.tl_grouping_same_class");
  if (value === "single") return t("settings-ui-layout.tl_grouping_single");
  return t("settings-ui-layout.tl_grouping_adjacent");
}

function styleOptionLabel(value: UIPlacementTimelineStyle): string {
  return value === "card"
    ? t("settings-ui-layout.tl_style_card")
    : t("settings-ui-layout.tl_style_compact");
}

function classTitleFor(entry: ResolvedTimelineClass): string {
  return entry.meta ? t(entry.meta.titleKey) : entry.classId;
}

function classDescFor(entry: ResolvedTimelineClass): string {
  return entry.meta ? t(entry.meta.descKey) : t("settings-ui-layout.tl_class_unknown_desc");
}

function outsideArchetypeFor(classId: UIPlacementTimelineClassID | undefined): OutsideArchetype {
  switch (classId) {
    case "compaction_recap":
    case "auto_rollover":
    case "mode_change":
    case "device_handoff":
      return "divider";
    case "today_briefing":
    case "active_task_card":
    case "answered_receipt":
    case "draft_suggestion":
    case "dynamic_view_report":
      return "card";
    default:
      return "notice";
  }
}

function cardToneFor(classId: UIPlacementTimelineClassID | undefined): "accent" | "success" | "neutral" {
  if (classId === "today_briefing" || classId === "active_task_card") return "accent";
  if (classId === "answered_receipt") return "success";
  return "neutral";
}

interface PreviewGroupCardProps {
  group: TimelineGroup<TimelinePreviewItem>;
  defaultOpen: boolean;
  focusedClassId: UIPlacementTimelineClassID | null;
  onFocusClass: (classId: UIPlacementTimelineClassID) => void;
}

function PreviewGroupCard({
  group,
  defaultOpen,
  focusedClassId,
  onFocusClass,
}: PreviewGroupCardProps) {
  const [open, setOpen] = useState(defaultOpen);
  useEffect(() => {
    setOpen(defaultOpen);
  }, [defaultOpen]);

  const count = group.entries.length;
  const firstItem = group.entries[0]?.input.data;
  const latestTime = group.entries[count - 1]?.input.data?.time ?? firstItem?.time ?? "";
  const summaryLabel =
    count === 1 && firstItem
      ? t(firstItem.titleKey)
      : t("settings-ui-layout.tl_preview_group_summary", { count });
  const bodyId = `uil-tl-group-${group.key}`;
  const isCard = group.style === "card";

  return (
    <section
      className={cx("uil-tl-preview-group", isCard ? "uil-tl-style-card" : "uil-tl-style-compact")}
      data-testid="uil-timeline-preview-group"
      data-timeline-grouping={group.grouping}
      data-timeline-style={group.style}
      data-timeline-disclosure={group.disclosure}
      data-timeline-group-open={open ? "true" : "false"}
      data-timeline-group-count={String(count)}
    >
      <DisclosureHeader
        open={open}
        onToggle={() => setOpen((v) => !v)}
        controls={bodyId}
        chevron="end"
        chevronSize={13}
        chevronClassName="text-ink-3"
        className="uil-tl-preview-group-head"
        testId="uil-timeline-preview-group-toggle"
      >
        <Icon name="layers" size={13} stroke={1.9} className="shrink-0 text-ink-3" />
        <span className="uil-tl-preview-group-title">{summaryLabel}</span>
        {isCard && (
          <span className="uil-tl-group-pos-chip">{t("settings-ui-layout.tl_pos_inside")}</span>
        )}
        {latestTime && <span className="uil-tl-preview-time">{latestTime}</span>}
      </DisclosureHeader>

      <DisclosureBody open={open} id={bodyId} className="uil-tl-preview-group-body">
        <div className="uil-tl-preview-group-items">
          {group.entries.map((entry) => {
            const item = entry.input.data;
            if (!item) return null;
            const focused = item.classId !== undefined && focusedClassId === item.classId;
            return (
              <button
                key={entry.key}
                type="button"
                className="uil-tl-preview-group-item"
                data-preview-class={item.classId}
                data-focused={focused ? "true" : undefined}
                onClick={() => {
                  if (item.classId) onFocusClass(item.classId);
                }}
              >
                <Icon name={item.icon} size={12} stroke={1.9} className="uil-tl-preview-item-icon shrink-0 text-ink-3" />
                <span className="uil-tl-preview-item-copy">
                  <span className="uil-tl-preview-item-title">{t(item.titleKey)}</span>
                  {isCard && (
                    <span className="uil-tl-preview-item-sub">{t(item.subtitleKey)}</span>
                  )}
                </span>
                <span className="uil-tl-preview-time">{item.time}</span>
              </button>
            );
          })}
        </div>
      </DisclosureBody>
    </section>
  );
}

function PreviewOutsideRow({
  entry,
  style,
  focusedClassId,
  onFocusClass,
}: {
  entry: TimelineProjectedEntry<TimelinePreviewItem>;
  style: UIPlacementTimelineStyle;
  focusedClassId: UIPlacementTimelineClassID | null;
  onFocusClass: (classId: UIPlacementTimelineClassID) => void;
}) {
  const item = entry.input.data;
  if (!item) return null;

  if (item.kind === "protected") {
    // 1. User's own message: authentic right-aligned Persona user bubble.
    if (item.lockReason === "owner_content") {
      return (
        <div
          className="uil-tl-chat-user-row"
          data-testid="uil-timeline-preview-protected-row"
          data-lock-reason={item.lockReason}
        >
          <div className="uil-tl-chat-user-bubble">{t(item.subtitleKey)}</div>
          <div className="uil-tl-chat-user-meta">
            <span>{t(item.titleKey)}</span>
            <span aria-hidden="true">·</span>
            <span className="uil-tl-preview-time">{item.time}</span>
            <span className="uil-tl-lock-pill" data-lock-reason={item.lockReason}>
              <Icon name="lock" size={10} />
              <span>{lockReasonLabel(item.lockReason)}</span>
            </span>
          </div>
        </div>
      );
    }

    // 2. Pending approval card: authentic Persona interactive confirmation card.
    if (item.lockReason === "pending") {
      return (
        <div
          className="uil-tl-chat-card uil-tl-chat-approval"
          data-testid="uil-timeline-preview-protected-row"
          data-lock-reason={item.lockReason}
        >
          <div className="uil-tl-chat-card-head">
            <span className="uil-tl-chat-card-lead">
              <span className="uil-tl-chat-icon-tile uil-tl-tile-pending">
                <Icon name="shield" size={13} stroke={1.9} />
              </span>
              <span className="uil-tl-chat-card-title">{t(item.titleKey)}</span>
            </span>
            <span className="uil-tl-chat-card-tail">
              <span className="uil-tl-lock-pill" data-lock-reason={item.lockReason}>
                <Icon name="lock" size={10} />
                <span>{lockReasonLabel(item.lockReason)}</span>
              </span>
              <span className="uil-tl-preview-time">{item.time}</span>
            </span>
          </div>
          <p className="uil-tl-chat-card-sub">{t(item.subtitleKey)}</p>
          <div className="uil-tl-chat-approval-actions" aria-hidden="true">
            <span className="uil-tl-chat-btn-primary">{t("settings-ui-layout.sample_approve_btn")}</span>
            <span className="uil-tl-chat-btn-secondary">{t("settings-ui-layout.sample_deny_btn")}</span>
          </div>
        </div>
      );
    }

    // 3. Failure / alert notice: authentic Persona inline error card.
    const isAlert = item.lockReason === "failure_or_alert";
    return (
      <div
        className={cx("uil-tl-chat-card uil-tl-chat-protected", isAlert && "uil-tl-chat-alert")}
        data-testid="uil-timeline-preview-protected-row"
        data-lock-reason={item.lockReason}
      >
        <div className="uil-tl-chat-card-head">
          <span className="uil-tl-chat-card-lead">
            <span className={cx("uil-tl-chat-icon-tile", isAlert && "uil-tl-tile-alert")}>
              <Icon name={item.icon} size={13} stroke={1.9} />
            </span>
            <span className="uil-tl-chat-card-title">{t(item.titleKey)}</span>
          </span>
          <span className="uil-tl-chat-card-tail">
            <span className="uil-tl-lock-pill" data-lock-reason={item.lockReason}>
              <Icon name="lock" size={10} />
              <span>{lockReasonLabel(item.lockReason)}</span>
            </span>
            <span className="uil-tl-preview-time">{item.time}</span>
          </span>
        </div>
        <p className="uil-tl-chat-card-sub">{t(item.subtitleKey)}</p>
      </div>
    );
  }

  const focused = item.classId !== undefined && focusedClassId === item.classId;
  const archetype = outsideArchetypeFor(item.classId);

  // Session markers (compaction recap, device handoff, mode change, auto rollover): real hairline chat divider.
  if (archetype === "divider") {
    return (
      <button
        type="button"
        className={cx("uil-tl-chat-divider-btn", style === "card" && "uil-tl-chat-divider-rich")}
        data-testid="uil-timeline-preview-outside-row"
        data-outside-archetype="divider"
        data-preview-class={item.classId}
        data-focused={focused ? "true" : undefined}
        onClick={() => {
          if (item.classId) onFocusClass(item.classId);
        }}
      >
        <span className="uil-tl-chat-divider-line" aria-hidden="true" />
        <span className="uil-tl-chat-divider-pill">
          <Icon name={item.icon} size={11} stroke={1.9} className="shrink-0 text-ink-3" />
          <span className="uil-tl-chat-divider-label">{t(item.titleKey)}</span>
          <span className="uil-tl-preview-time">{item.time}</span>
        </span>
        <span className="uil-tl-chat-divider-line" aria-hidden="true" />
      </button>
    );
  }

  // Structured feed cards (briefing, active task card, answered receipt, draft, dynamic report): real chat card surface.
  if (archetype === "card") {
    const tone = cardToneFor(item.classId);
    const isLiveTask = item.classId === "active_task_card";
    return (
      <button
        type="button"
        className={cx(
          "uil-tl-chat-card uil-tl-chat-outside-card",
          style === "compact" && "uil-tl-chat-card-compact",
        )}
        data-testid="uil-timeline-preview-outside-row"
        data-outside-archetype="card"
        data-preview-class={item.classId}
        data-focused={focused ? "true" : undefined}
        onClick={() => {
          if (item.classId) onFocusClass(item.classId);
        }}
      >
        <div className="uil-tl-chat-card-head">
          <span className="uil-tl-chat-card-lead">
            <span className={cx("uil-tl-chat-icon-tile", `uil-tl-tile-${tone}`)}>
              <Icon name={item.icon} size={13} stroke={1.9} />
            </span>
            <span className="uil-tl-chat-card-title">{t(item.titleKey)}</span>
            {isLiveTask && <span className="uil-tl-live-dot" aria-hidden="true" />}
          </span>
          <span className="uil-tl-chat-card-tail">
            <span className="uil-tl-outside-tag">{t("settings-ui-layout.tl_pos_outside")}</span>
            <span className="uil-tl-preview-time">{item.time}</span>
          </span>
        </div>
        <p className="uil-tl-chat-card-sub">{t(item.subtitleKey)}</p>
      </button>
    );
  }

  // Standalone assistant/background notices toggled outside: real Persona `.chat-source` / collaboration message block.
  return (
    <button
      type="button"
      className={cx(
        "uil-tl-chat-notice",
        style === "card" && "uil-tl-chat-notice-card",
      )}
      data-testid="uil-timeline-preview-outside-row"
      data-outside-archetype="notice"
      data-preview-class={item.classId}
      data-focused={focused ? "true" : undefined}
      onClick={() => {
        if (item.classId) onFocusClass(item.classId);
      }}
    >
      <div className="uil-tl-chat-card-head">
        <span className="uil-tl-chat-card-lead">
          <Icon name={item.icon} size={13} stroke={1.9} className="shrink-0 text-ink-2" />
          <span className="uil-tl-chat-notice-title">{t(item.titleKey)}</span>
        </span>
        <span className="uil-tl-chat-card-tail">
          <span className="uil-tl-outside-tag">{t("settings-ui-layout.tl_pos_outside")}</span>
          <span className="uil-tl-preview-time">{item.time}</span>
        </span>
      </div>
      <p className="uil-tl-chat-card-sub">{t(item.subtitleKey)}</p>
    </button>
  );
}

export function TimelineWorkbenchScene({
  controller,
  previewDark,
  fullscreen = false,
  inspectorOpen = true,
}: TimelineWorkbenchSceneProps) {
  const { layout, status, navigation, edits, timelineTakeover } = controller;
  const { displaySnapshot, effectiveScope, assistantName, shownManagerId } = layout;
  const { canWritePlacements, busy, isSaving } = status;
  const { jumpToManagement } = navigation;
  const {
    handleSetTimelinePosition,
    handleSetTimelineScene,
    handleClearTimelineOverride,
    handleAdoptTimelineBaseline,
    handleResetTimelineScope,
  } = edits;

  const [classFilter, setClassFilter] = useState<ClassFilter>("all");
  const [focusedClassId, setFocusedClassId] = useState<UIPlacementTimelineClassID | null>(null);
  const classRowRefs = useRef<Map<string, HTMLElement | null>>(new Map());

  const state = useMemo(
    () => resolveTimelineWorkbenchState(displaySnapshot, effectiveScope),
    [displaySnapshot, effectiveScope],
  );
  const preview = useMemo(() => buildTimelinePreviewProjection(state), [state]);
  const scopeLabel = scopeLabelFor(effectiveScope);

  const handleFocusClassFromPreview = useCallback((classId: UIPlacementTimelineClassID) => {
    setFocusedClassId(classId);
    setClassFilter("all");
    requestAnimationFrame(() => {
      classRowRefs.current.get(classId)?.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
    });
  }, []);

  const filteredGroups = useMemo(() => {
    if (classFilter === "all") return state.groups;
    return state.groups
      .map((group) => ({
        ...group,
        classes: group.classes.filter((item) => {
          if (classFilter === "inside") return item.position.value === "inside";
          if (classFilter === "outside") return item.position.value === "outside";
          return item.position.overriddenInScope;
        }),
      }))
      .filter((group) => group.classes.length > 0);
  }, [classFilter, state.groups]);

  // Legacy Hub graceful degradation when `ui_placements_timeline_v1` is not advertised.
  if (!state.supported) {
    return (
      <div
        className={cx("uil-tl-scene", fullscreen && "uil-tl-scene-fullscreen")}
        data-testid="uil-timeline-workbench"
        data-timeline-supported="false"
      >
        <div className="uil-tl-unsupported" data-testid="uil-timeline-unsupported" role="status">
          <div className="uil-tl-unsupported-icon">
            <Icon name="activity" size={18} stroke={1.9} />
          </div>
          <div className="uil-tl-unsupported-copy">
            <h2 className="uil-tl-unsupported-title">{t("settings-ui-layout.tl_unsupported_title")}</h2>
            <p className="uil-tl-unsupported-desc">{t("settings-ui-layout.tl_unsupported_desc")}</p>
          </div>
        </div>
        <div className="uil-tl-unsupported-behavior">
          <TimelineAssistantBehaviorSection
            managerId={shownManagerId}
            assistantName={assistantName}
            onJumpToAutomation={jumpToManagement}
          />
        </div>
      </div>
    );
  }

  const showControlsColumn = !fullscreen || inspectorOpen;

  return (
    <div
      className={cx("uil-tl-scene", fullscreen && "uil-tl-scene-fullscreen")}
      data-testid="uil-timeline-workbench"
      data-timeline-supported="true"
      data-timeline-adopted={state.adopted ? "true" : "false"}
      data-timeline-scope={effectiveScope}
    >
      {/* Top Scene Context Strip: Scope, Adoption State & Reset */}
      <div className="uil-tl-header" data-testid="uil-timeline-header">
        <div className="uil-tl-header-copy">
          <div className="uil-tl-header-title-row">
            <h2 className="uil-tl-header-title">{t("settings-ui-layout.scene_timeline")}</h2>
            <span className="uil-tl-scope-badge" data-testid="uil-timeline-scope-badge">
              {scopeLabel}
            </span>
            <span
              className={cx("uil-tl-adopt-pill", !state.adopted && "uil-tl-adopt-pill-pending")}
              data-testid="uil-timeline-adoption-badge"
            >
              {t(state.adopted ? "settings-ui-layout.tl_status_adopted" : "settings-ui-layout.tl_status_unadopted")}
            </span>
          </div>
          <p className="uil-tl-header-desc">{t("settings-ui-layout.tl_header_desc")}</p>
        </div>

        <div className="uil-tl-header-actions">
          {(!timelineTakeover.enabled || !state.adopted) && (
            <button
              type="button"
              className={cx("uil-tl-action-btn", !state.adopted && "uil-tl-action-btn-primary")}
              data-testid="uil-timeline-adopt-btn"
              disabled={!canWritePlacements || busy}
              onClick={handleAdoptTimelineBaseline}
            >
              <Icon name="spark" size={13} stroke={1.9} />
              <span>
                {timelineTakeover.enabled
                  ? t("settings-ui-layout.tl_takeover_trigger_btn")
                  : t(state.adopted ? "settings-ui-layout.tl_readopt_baseline" : "settings-ui-layout.tl_adopt_baseline")}
              </span>
            </button>
          )}

          <button
            type="button"
            className="uil-subtle-btn uil-tl-reset-scope-btn"
            data-testid="uil-timeline-reset-scope-btn"
            disabled={!canWritePlacements || busy || !state.hasOverridesInScope}
            onClick={handleResetTimelineScope}
          >
            <Icon name="rotateLeft" size={12} stroke={1.9} />
            <span>
              {t("settings-ui-layout.tl_reset_scope", { count: state.overrideCountInScope })}
            </span>
          </button>
        </div>
      </div>

      {timelineTakeover.needsTakeover && (
        <div className="uil-copy-notice" role="note" data-testid="uil-timeline-takeover-hint">
          <Icon name="info" size={13} className="shrink-0 text-accent-ink" />
          <span>{t("settings-ui-layout.tl_takeover_scene_hint")}</span>
        </div>
      )}

      {/* Main Studio Workspace: Real Chat Preview Shell + Unified Policy & Behavior Controls */}
      <div className={cx("uil-tl-workspace", !showControlsColumn && "uil-tl-workspace-preview-only")}>
        {/* Left: Authentic Persona Chat Shell driven live by projectTimeline() + Expandable Protected Area */}
        <div
          className={cx("uil-tl-preview-col", previewDark && "dark")}
          data-theme={previewDark ? "dark" : "light"}
          data-testid="uil-timeline-preview-stage"
        >
          <div className="uil-tl-chat-shell" data-testid="uil-timeline-chat-shell">
            {/* Real Chat Topbar */}
            <header className="uil-tl-chat-header" data-testid="uil-timeline-chat-header">
              <div className="uil-tl-chat-header-lead">
                <span className="uil-tl-chat-avatar" aria-hidden="true">
                  <Icon name="spark" size={13} stroke={1.9} />
                </span>
                <div className="uil-tl-chat-header-titles">
                  <span className="uil-tl-chat-header-name">{assistantName}</span>
                  <span className="uil-tl-chat-header-sub">
                    {t("settings-ui-layout.tl_preview_title")}
                  </span>
                </div>
              </div>

              <div className="uil-tl-chat-header-tail">
                <span className="uil-tl-preview-stats">
                  <span>{t("settings-ui-layout.tl_count_inside", { count: state.insideCount })}</span>
                  <span aria-hidden="true">·</span>
                  <span>{t("settings-ui-layout.tl_count_outside", { count: state.outsideCount })}</span>
                </span>
                <span className="uil-tl-chat-header-chrome" aria-hidden="true">
                  <Icon name="search" size={14} stroke={1.9} />
                  <Icon name="more" size={14} stroke={1.9} />
                </span>
              </div>
            </header>

            {/* Real Chat Message Stream */}
            <div className="uil-tl-chat-stream" data-testid="uil-timeline-preview-stream">
              {preview.rows.map((row) =>
                row.kind === "group" ? (
                  <PreviewGroupCard
                    key={row.key}
                    group={row}
                    defaultOpen={row.disclosure === "expanded"}
                    focusedClassId={focusedClassId}
                    onFocusClass={handleFocusClassFromPreview}
                  />
                ) : (
                  <PreviewOutsideRow
                    key={row.entry.key}
                    entry={row.entry}
                    style={state.style.value}
                    focusedClassId={focusedClassId}
                    onFocusClass={handleFocusClassFromPreview}
                  />
                ),
              )}
            </div>

            {/* Real Chat Composer Shell (Static Display State) */}
            <div
              className="uil-tl-chat-composer"
              data-testid="uil-timeline-chat-composer"
              data-composer-preview="static"
            >
              <div className="uil-tl-chat-composer-box">
                <div className="uil-tl-chat-composer-placeholder">
                  {t("settings-ui-layout.tl_preview_composer_placeholder", { assistant: assistantName })}
                </div>
                <div className="uil-tl-chat-composer-bar" aria-hidden="true">
                  <div className="uil-tl-chat-composer-left">
                    <span className="uil-tl-chat-composer-icon">
                      <Icon name="plus" size={14} stroke={2} />
                    </span>
                    <span className="uil-tl-chat-composer-pill">
                      <Icon name="spark" size={11} stroke={1.9} />
                      <span>Claude Sonnet 4.5</span>
                    </span>
                  </div>
                  <span className="uil-tl-chat-composer-send">
                    <Icon name="up" size={14} stroke={2.4} />
                  </span>
                </div>
              </div>
            </div>
          </div>

          {/* Expandable Protected & Locked Outside Explanation Card (uses DisclosureSection) */}
          <DisclosureSection
            defaultOpen={false}
            className="uil-tl-protected-card"
            headerClassName="uil-tl-protected-head"
            bodyClassName="uil-tl-protected-body"
            bodyId="uil-tl-protected-list"
            chevron="end"
            chevronSize={13}
            chevronClassName="text-ink-3"
            testId="uil-timeline-protected-section"
            headerTestId="uil-timeline-protected-toggle"
            header={
              <span className="uil-tl-protected-head-inner">
                <Icon name="lock" size={13} stroke={1.9} className="shrink-0 text-ink-2" />
                <span className="uil-tl-protected-title">{t("settings-ui-layout.tl_protected_title")}</span>
                <span className="uil-tl-protected-count">{TIMELINE_PROTECTED_RULES.length}</span>
              </span>
            }
          >
            <p className="uil-tl-protected-intro">{t("settings-ui-layout.tl_protected_intro")}</p>
            <ul className="uil-tl-protected-list">
              {TIMELINE_PROTECTED_RULES.map((rule) => (
                <li key={rule.id} className="uil-tl-protected-item" data-protected-rule={rule.lockReason}>
                  <Icon name={rule.icon} size={13} stroke={1.9} className="uil-tl-protected-item-icon" />
                  <div className="min-w-0">
                    <div className="uil-tl-protected-item-title">{t(rule.titleKey)}</div>
                    <div className="uil-tl-protected-item-desc">{t(rule.descKey)}</div>
                  </div>
                </li>
              ))}
            </ul>
          </DisclosureSection>
        </div>

        {/* Right: Scene Strategy, 18-Class Orchestrator & Named Assistant Behavior */}
        {showControlsColumn && (
          <div className="uil-tl-controls-col" data-testid="uil-timeline-controls">
            {/* 1. Scene-level Display Strategy */}
            <section
              className="uil-tl-card"
              data-testid="uil-timeline-scene-controls"
              aria-label={t("settings-ui-layout.tl_strategy_title")}
            >
              <div className="uil-tl-card-head">
                <div className="uil-tl-card-title-group">
                  <Icon name="layers" size={14} stroke={1.9} className="shrink-0 text-ink-2" />
                  <div className="min-w-0">
                    <h3 className="uil-tl-card-title">{t("settings-ui-layout.tl_strategy_title")}</h3>
                    <p className="uil-tl-card-desc">{t("settings-ui-layout.tl_strategy_desc")}</p>
                  </div>
                </div>
              </div>

              <div className="uil-tl-card-body uil-tl-strategy-rows">
                {/* Initial Disclosure */}
                <div className="uil-tl-strategy-row" data-timeline-scene-leaf="initial_disclosure" aria-busy={isSaving("timeline", "initial_disclosure") || undefined}>
                  <div className="uil-tl-strategy-meta">
                    <span className="uil-tl-row-label">{t("settings-ui-layout.tl_leaf_disclosure")}</span>
                    <span
                      className={cx("uil-tl-source-tag", state.initialDisclosure.overriddenInScope && "uil-tl-source-tag-override")}
                      data-source-kind={state.initialDisclosure.sourceKind}
                    >
                      {provenanceLabel(state.initialDisclosure)}
                    </span>
                  </div>
                  <div className="uil-tl-strategy-actions">
                    <div
                      className="uil-seg"
                      role="radiogroup"
                      aria-label={t("settings-ui-layout.tl_leaf_disclosure")}
                    >
                      {state.disclosures.map((opt) => {
                        const checked = state.initialDisclosure.value === opt;
                        return (
                          <button
                            key={opt}
                            type="button"
                            role="radio"
                            aria-checked={checked}
                            className="uil-seg-btn"
                            data-active={checked ? "true" : undefined}
                            data-timeline-disclosure-opt={opt}
                            disabled={!canWritePlacements}
                            onClick={() => {
                              if (!checked) handleSetTimelineScene({ initial_disclosure: opt });
                            }}
                          >
                            {disclosureOptionLabel(opt)}
                          </button>
                        );
                      })}
                    </div>
                    {state.initialDisclosure.overriddenInScope && (
                      <button
                        type="button"
                        className="uil-tl-leaf-reset"
                        data-testid="uil-tl-reset-disclosure"
                        aria-label={t("settings-ui-layout.tl_reset_leaf_aria", { leaf: t("settings-ui-layout.tl_leaf_disclosure") })}
                        title={t("settings-ui-layout.tl_reset_leaf")}
                        disabled={!canWritePlacements}
                        onClick={() => handleClearTimelineOverride("initial_disclosure")}
                      >
                        <Icon name="rotateLeft" size={12} stroke={1.9} />
                      </button>
                    )}
                  </div>
                </div>

                {/* Grouping Mode */}
                <div className="uil-tl-strategy-row" data-timeline-scene-leaf="grouping" aria-busy={isSaving("timeline", "grouping") || undefined}>
                  <div className="uil-tl-strategy-meta">
                    <span className="uil-tl-row-label">{t("settings-ui-layout.tl_leaf_grouping")}</span>
                    <span
                      className={cx("uil-tl-source-tag", state.grouping.overriddenInScope && "uil-tl-source-tag-override")}
                      data-source-kind={state.grouping.sourceKind}
                    >
                      {provenanceLabel(state.grouping)}
                    </span>
                  </div>
                  <div className="uil-tl-strategy-actions">
                    <div
                      className="uil-seg"
                      role="radiogroup"
                      aria-label={t("settings-ui-layout.tl_leaf_grouping")}
                    >
                      {state.groupings.map((opt) => {
                        const checked = state.grouping.value === opt;
                        return (
                          <button
                            key={opt}
                            type="button"
                            role="radio"
                            aria-checked={checked}
                            className="uil-seg-btn"
                            data-active={checked ? "true" : undefined}
                            data-timeline-grouping-opt={opt}
                            disabled={!canWritePlacements}
                            onClick={() => {
                              if (!checked) handleSetTimelineScene({ grouping: opt });
                            }}
                          >
                            {groupingOptionLabel(opt)}
                          </button>
                        );
                      })}
                    </div>
                    {state.grouping.overriddenInScope && (
                      <button
                        type="button"
                        className="uil-tl-leaf-reset"
                        data-testid="uil-tl-reset-grouping"
                        aria-label={t("settings-ui-layout.tl_reset_leaf_aria", { leaf: t("settings-ui-layout.tl_leaf_grouping") })}
                        title={t("settings-ui-layout.tl_reset_leaf")}
                        disabled={!canWritePlacements}
                        onClick={() => handleClearTimelineOverride("grouping")}
                      >
                        <Icon name="rotateLeft" size={12} stroke={1.9} />
                      </button>
                    )}
                  </div>
                </div>

                {/* Visual Style */}
                <div className="uil-tl-strategy-row" data-timeline-scene-leaf="style" aria-busy={isSaving("timeline", "style") || undefined}>
                  <div className="uil-tl-strategy-meta">
                    <span className="uil-tl-row-label">{t("settings-ui-layout.tl_leaf_style")}</span>
                    <span
                      className={cx("uil-tl-source-tag", state.style.overriddenInScope && "uil-tl-source-tag-override")}
                      data-source-kind={state.style.sourceKind}
                    >
                      {provenanceLabel(state.style)}
                    </span>
                  </div>
                  <div className="uil-tl-strategy-actions">
                    <div
                      className="uil-seg"
                      role="radiogroup"
                      aria-label={t("settings-ui-layout.tl_leaf_style")}
                    >
                      {state.styles.map((opt) => {
                        const checked = state.style.value === opt;
                        return (
                          <button
                            key={opt}
                            type="button"
                            role="radio"
                            aria-checked={checked}
                            className="uil-seg-btn"
                            data-active={checked ? "true" : undefined}
                            data-timeline-style-opt={opt}
                            disabled={!canWritePlacements}
                            onClick={() => {
                              if (!checked) handleSetTimelineScene({ style: opt });
                            }}
                          >
                            {styleOptionLabel(opt)}
                          </button>
                        );
                      })}
                    </div>
                    {state.style.overriddenInScope && (
                      <button
                        type="button"
                        className="uil-tl-leaf-reset"
                        data-testid="uil-tl-reset-style"
                        aria-label={t("settings-ui-layout.tl_reset_leaf_aria", { leaf: t("settings-ui-layout.tl_leaf_style") })}
                        title={t("settings-ui-layout.tl_reset_leaf")}
                        disabled={!canWritePlacements}
                        onClick={() => handleClearTimelineOverride("style")}
                      >
                        <Icon name="rotateLeft" size={12} stroke={1.9} />
                      </button>
                    )}
                  </div>
                </div>
              </div>
            </section>

            {/* 2. Configurable Message Categories */}
            <section
              className="uil-tl-card"
              data-testid="uil-timeline-class-list"
              aria-label={t("settings-ui-layout.tl_classes_title")}
            >
              <div className="uil-tl-card-head uil-tl-classes-head">
                <div className="uil-tl-card-title-group">
                  <Icon name="activity" size={14} stroke={1.9} className="shrink-0 text-ink-2" />
                  <div className="min-w-0">
                    <h3 className="uil-tl-card-title">
                      {t("settings-ui-layout.tl_classes_title")}
                      <span className="uil-tl-count-chip">{state.classes.length}</span>
                    </h3>
                    <p className="uil-tl-card-desc">{t("settings-ui-layout.tl_classes_desc")}</p>
                  </div>
                </div>

                <div
                  className="uil-tl-filter-pills"
                  role="group"
                  aria-label={t("settings-ui-layout.tl_filter_aria")}
                >
                  {(
                    [
                      ["all", t("settings-ui-layout.tl_filter_all")],
                      ["inside", t("settings-ui-layout.tl_pos_inside")],
                      ["outside", t("settings-ui-layout.tl_pos_outside")],
                      ["overridden", t("settings-ui-layout.tl_filter_overridden")],
                    ] as const
                  ).map(([id, label]) => (
                    <button
                      key={id}
                      type="button"
                      className="uil-tl-filter-pill"
                      data-tl-filter={id}
                      aria-pressed={classFilter === id}
                      onClick={() => setClassFilter(id)}
                    >
                      {label}
                    </button>
                  ))}
                </div>
              </div>

              <div className="uil-tl-card-body">
                {filteredGroups.length === 0 ? (
                  <p className="uil-tl-empty-filter">{t("settings-ui-layout.tl_filter_empty")}</p>
                ) : (
                  filteredGroups.map((group) => (
                    <div key={group.id} className="uil-tl-class-group" data-timeline-group={group.id}>
                      <div className="uil-tl-class-group-head">
                        <span className="uil-tl-class-group-title">{t(group.titleKey)}</span>
                        <span className="uil-tl-class-group-count">{group.classes.length}</span>
                      </div>

                      <div className="uil-tl-class-rows" role="list">
                        {group.classes.map((entry) => {
                          const pos = entry.position.value;
                          const isFocused = focusedClassId === entry.classId;
                          const title = classTitleFor(entry);
                          const setPos = (next: UIPlacementTimelinePosition) => {
                            if (pos !== next) handleSetTimelinePosition(entry.classId, next);
                          };
                          return (
                            <div
                              key={entry.classId}
                              ref={(el) => {
                                classRowRefs.current.set(entry.classId, el);
                              }}
                              role="listitem"
                              className="uil-tl-class-row"
                              data-timeline-class-row={entry.classId}
                              aria-busy={isSaving("timeline", entry.classId) || undefined}
                              data-timeline-position={pos}
                              data-focused={isFocused ? "true" : undefined}
                              onClick={() => setFocusedClassId(entry.classId)}
                            >
                              <div className="uil-tl-class-copy">
                                <div className="uil-tl-class-title-line">
                                  <Icon
                                    name={entry.meta?.icon ?? "activity"}
                                    size={13}
                                    stroke={1.9}
                                    className="shrink-0 text-ink-3"
                                  />
                                  <span className="uil-tl-row-label">{title}</span>
                                  <span
                                    className={cx(
                                      "uil-tl-source-tag",
                                      entry.position.overriddenInScope && "uil-tl-source-tag-override",
                                    )}
                                    data-source-kind={entry.position.sourceKind}
                                  >
                                    {provenanceLabel(entry.position)}
                                  </span>
                                </div>
                                <span className="uil-tl-row-desc">{classDescFor(entry)}</span>
                              </div>

                              <div className="uil-tl-class-controls">
                                <div
                                  className="uil-seg"
                                  role="radiogroup"
                                  aria-label={title}
                                >
                                  <button
                                    type="button"
                                    role="radio"
                                    aria-checked={pos === "inside"}
                                    className="uil-seg-btn"
                                    data-active={pos === "inside" ? "true" : undefined}
                                    data-tl-pos-btn={`${entry.classId}:inside`}
                                    disabled={!canWritePlacements}
                                    onClick={(e) => {
                                      e.stopPropagation();
                                      setPos("inside");
                                    }}
                                  >
                                    {t("settings-ui-layout.tl_pos_inside")}
                                  </button>
                                  <button
                                    type="button"
                                    role="radio"
                                    aria-checked={pos === "outside"}
                                    className="uil-seg-btn"
                                    data-active={pos === "outside" ? "true" : undefined}
                                    data-tl-pos-btn={`${entry.classId}:outside`}
                                    disabled={!canWritePlacements}
                                    onClick={(e) => {
                                      e.stopPropagation();
                                      setPos("outside");
                                    }}
                                  >
                                    {t("settings-ui-layout.tl_pos_outside")}
                                  </button>
                                </div>

                                {entry.position.overriddenInScope && (
                                  <button
                                    type="button"
                                    className="uil-tl-leaf-reset"
                                    data-tl-reset-class={entry.classId}
                                    aria-label={t("settings-ui-layout.tl_reset_leaf_aria", { leaf: title })}
                                    title={t("settings-ui-layout.tl_reset_leaf")}
                                    disabled={!canWritePlacements}
                                    onClick={(e) => {
                                      e.stopPropagation();
                                      handleClearTimelineOverride("position", entry.classId);
                                    }}
                                  >
                                    <Icon name="rotateLeft" size={12} stroke={1.9} />
                                  </button>
                                )}
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    </div>
                  ))
                )}
              </div>
            </section>

            {/* 3. Named Assistant Behavior Section (isolated from layout scope) */}
            <TimelineAssistantBehaviorSection
              managerId={shownManagerId}
              assistantName={assistantName}
              onJumpToAutomation={jumpToManagement}
            />
          </div>
        )}
      </div>
    </div>
  );
}
