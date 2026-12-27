// Confirmation & live preview dialog for the first public timeline edit under `ui_placements_timeline_v2`.
// Explains that unified timeline rules apply to all assistants, previews the resulting layout, and lets the
// user choose whether to keep or discard previously saved inactive timeline choices before submitting `take_over_timeline`.
import { useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import {
  listInactiveTimelineChoices,
  type InactiveTimelineChoice,
  type UIPlacementEdit,
} from "../../../lib/ui-placements-edits";
import type {
  UIPlacementScope,
  UIPlacementTimelineDisclosure,
  UIPlacementTimelineGrouping,
  UIPlacementTimelineStyle,
} from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import {
  TIMELINE_CLASS_META,
  buildTakeoverPreviewState,
  buildTimelinePreviewProjection,
} from "./background-scene-model";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface TimelineTakeoverDialogProps {
  snapshot: PublicPlacements;
  scope: UIPlacementScope;
  pendingOps: readonly UIPlacementEdit[];
  canWrite: boolean;
  busy: boolean;
  conflictNotice: string | null;
  onConfirm: (keepInactiveChoices: boolean) => void;
  onCancel: () => void;
}

function disclosureLabel(value: UIPlacementTimelineDisclosure): string {
  return value === "expanded"
    ? t("settings-ui-layout.tl_disclosure_expanded")
    : t("settings-ui-layout.tl_disclosure_collapsed");
}

function groupingLabel(value: UIPlacementTimelineGrouping): string {
  if (value === "same_class") return t("settings-ui-layout.tl_grouping_same_class");
  if (value === "single") return t("settings-ui-layout.tl_grouping_single");
  return t("settings-ui-layout.tl_grouping_adjacent");
}

function styleLabel(value: UIPlacementTimelineStyle): string {
  return value === "card"
    ? t("settings-ui-layout.tl_style_card")
    : t("settings-ui-layout.tl_style_compact");
}

function formatInactiveChoice(choice: InactiveTimelineChoice): { title: string; value: string } {
  if (choice.kind === "position") {
    const meta = TIMELINE_CLASS_META[choice.classId];
    return {
      title: meta ? t(meta.titleKey) : choice.classId,
      value:
        choice.position === "inside"
          ? t("settings-ui-layout.tl_pos_inside")
          : t("settings-ui-layout.tl_pos_outside"),
    };
  }
  if (choice.kind === "initial_disclosure") {
    return {
      title: t("settings-ui-layout.tl_leaf_disclosure"),
      value: disclosureLabel(choice.value),
    };
  }
  if (choice.kind === "grouping") {
    return {
      title: t("settings-ui-layout.tl_leaf_grouping"),
      value: groupingLabel(choice.value),
    };
  }
  return {
    title: t("settings-ui-layout.tl_leaf_style"),
    value: styleLabel(choice.value),
  };
}

function describePendingEdit(op: UIPlacementEdit): { title: string; value: string } | null {
  if (op.op === "set_timeline_position") {
    const meta = TIMELINE_CLASS_META[op.class_id];
    return {
      title: meta ? t(meta.titleKey) : op.class_id,
      value:
        op.position === "inside"
          ? t("settings-ui-layout.tl_pos_inside")
          : t("settings-ui-layout.tl_pos_outside"),
    };
  }
  if (op.op === "set_timeline_scene") {
    if (op.initial_disclosure !== undefined) {
      return {
        title: t("settings-ui-layout.tl_leaf_disclosure"),
        value: disclosureLabel(op.initial_disclosure),
      };
    }
    if (op.grouping !== undefined) {
      return {
        title: t("settings-ui-layout.tl_leaf_grouping"),
        value: groupingLabel(op.grouping),
      };
    }
    if (op.style !== undefined) {
      return {
        title: t("settings-ui-layout.tl_leaf_style"),
        value: styleLabel(op.style),
      };
    }
  }
  return null;
}

export function TimelineTakeoverDialog({
  snapshot,
  scope,
  pendingOps,
  canWrite,
  busy,
  conflictNotice,
  onConfirm,
  onCancel,
}: TimelineTakeoverDialogProps) {
  const inactiveChoices = useMemo(() => listInactiveTimelineChoices(snapshot), [snapshot]);
  const [keepInactive, setKeepInactive] = useState(false);
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  useEffect(() => {
    setKeepInactive(false);
  }, [snapshot.layout.revision, scope]);

  const previewState = useMemo(
    () => buildTakeoverPreviewState(snapshot, scope, keepInactive, pendingOps),
    [keepInactive, pendingOps, scope, snapshot],
  );
  const previewProjection = useMemo(() => buildTimelinePreviewProjection(previewState), [previewState]);
  const pendingSummaries = useMemo(
    () => pendingOps.map(describePendingEdit).filter((item): item is { title: string; value: string } => item !== null),
    [pendingOps],
  );

  if (typeof document === "undefined") return null;

  const scopeLabel = scopeLabelFor(scope);
  const canSubmit = canWrite && !busy;

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

  return (
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-timeline-takeover-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog uil-tl-takeover-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-timeline-takeover-dialog"
        data-takeover-scope={scope}
        data-keep-inactive={keepInactive ? "true" : "false"}
        aria-label={t("settings-ui-layout.tl_takeover_title")}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name="activity" size={14} stroke={1.9} className="shrink-0 text-accent-ink" />
            <h3 className="uil-pop-title">{t("settings-ui-layout.tl_takeover_title")}</h3>
            <span className="uil-pop-scope-pill">{scopeLabel}</span>
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-timeline-takeover-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          {/* Mandatory all-assistants impact explanation */}
          <div className="uil-copy-notice uil-copy-notice-warn" role="note" data-testid="uil-timeline-takeover-all-assistants">
            <Icon name="info" size={13} className="shrink-0" />
            <div className="min-w-0">
              <div className="uil-tl-takeover-impact-title">
                {t("settings-ui-layout.tl_takeover_all_assistants_title")}
              </div>
              <p className="uil-tl-takeover-impact-desc">
                {t("settings-ui-layout.tl_takeover_all_assistants_desc")}
              </p>
            </div>
          </div>

          {conflictNotice && (
            <div
              className="uil-copy-notice uil-copy-notice-warn"
              role="alert"
              data-testid="uil-timeline-takeover-conflict-notice"
            >
              <Icon name="warning" size={13} className="shrink-0" />
              <span>{conflictNotice}</span>
            </div>
          )}

          {/* Pending first edit */}
          {pendingSummaries.length > 0 && (
            <div className="uil-adopt-group" data-testid="uil-timeline-takeover-pending">
              <div className="uil-adopt-group-head">{t("settings-ui-layout.tl_takeover_pending_heading")}</div>
              <div className="uil-adopt-rows" role="list">
                {pendingSummaries.map((item, idx) => (
                  <div key={`${item.title}-${idx}`} className="uil-adopt-row uil-preset-row" role="listitem">
                    <span className="uil-adopt-row-main">
                      <span className="uil-adopt-row-title-line">
                        <span className="uil-adopt-row-name">{item.title}</span>
                      </span>
                      <span className="uil-adopt-row-diff">
                        <span className="uil-adopt-val-to">{item.value}</span>
                      </span>
                    </span>
                  </div>
                ))}
              </div>
            </div>
          )}

          {/* Previously saved but inactive choices */}
          {inactiveChoices.length > 0 && (
            <div className="uil-adopt-group" data-testid="uil-timeline-takeover-inactive-section">
              <div className="uil-adopt-group-head uil-adopt-group-head-override">
                {t("settings-ui-layout.tl_takeover_inactive_heading", { count: inactiveChoices.length })}
              </div>
              <p className="uil-tl-takeover-inactive-desc">
                {t("settings-ui-layout.tl_takeover_inactive_desc")}
              </p>
              <div className="uil-adopt-rows" role="list" data-testid="uil-timeline-takeover-inactive-list">
                {inactiveChoices.map((choice) => {
                  const formatted = formatInactiveChoice(choice);
                  return (
                    <div
                      key={choice.key}
                      className="uil-adopt-row uil-preset-row"
                      role="listitem"
                      data-inactive-choice={choice.key}
                    >
                      <span className="uil-adopt-row-main">
                        <span className="uil-adopt-row-title-line">
                          <span className="uil-adopt-row-name">{formatted.title}</span>
                          <span className="uil-pop-scope-pill">{scopeLabelFor(choice.scope)}</span>
                        </span>
                        <span className="uil-adopt-row-diff">
                          <span className="uil-adopt-val-to">{formatted.value}</span>
                        </span>
                      </span>
                    </div>
                  );
                })}
              </div>

              <div
                className="uil-tl-takeover-choice-group"
                role="radiogroup"
                aria-label={t("settings-ui-layout.tl_takeover_choice_aria")}
              >
                <label className="uil-tl-takeover-radio" data-checked={!keepInactive ? "true" : "false"}>
                  <input
                    type="radio"
                    name="tl-takeover-inactive"
                    value="discard"
                    data-testid="uil-timeline-takeover-discard"
                    checked={!keepInactive}
                    disabled={busy}
                    onChange={() => setKeepInactive(false)}
                  />
                  <span className="uil-tl-takeover-radio-copy">
                    <span className="uil-tl-takeover-radio-title">
                      {t("settings-ui-layout.tl_takeover_discard_label")}
                    </span>
                    <span className="uil-tl-takeover-radio-desc">
                      {t("settings-ui-layout.tl_takeover_discard_desc")}
                    </span>
                  </span>
                </label>

                <label className="uil-tl-takeover-radio" data-checked={keepInactive ? "true" : "false"}>
                  <input
                    type="radio"
                    name="tl-takeover-inactive"
                    value="keep"
                    data-testid="uil-timeline-takeover-keep"
                    checked={keepInactive}
                    disabled={busy}
                    onChange={() => setKeepInactive(true)}
                  />
                  <span className="uil-tl-takeover-radio-copy">
                    <span className="uil-tl-takeover-radio-title">
                      {t("settings-ui-layout.tl_takeover_keep_label")}
                    </span>
                    <span className="uil-tl-takeover-radio-desc">
                      {t("settings-ui-layout.tl_takeover_keep_desc")}
                    </span>
                  </span>
                </label>
              </div>
            </div>
          )}

          {/* Resulting timeline preview */}
          <div className="uil-adopt-group" data-testid="uil-timeline-takeover-preview">
            <div className="uil-adopt-group-head uil-preset-group-head">
              <span className="uil-preset-group-title">
                <Icon name="eye" size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                <span>{t("settings-ui-layout.tl_takeover_preview_heading")}</span>
              </span>
              <span className="uil-preset-group-count" data-testid="uil-timeline-takeover-preview-counts">
                {t("settings-ui-layout.tl_count_inside", { count: previewState.insideCount })} ·{" "}
                {t("settings-ui-layout.tl_count_outside", { count: previewState.outsideCount })}
              </span>
            </div>
            <div className="uil-tl-takeover-preview-meta">
              <span>{disclosureLabel(previewState.initialDisclosure.value)}</span>
              <span aria-hidden="true">·</span>
              <span>{groupingLabel(previewState.grouping.value)}</span>
              <span aria-hidden="true">·</span>
              <span>{styleLabel(previewState.style.value)}</span>
            </div>
            <div className="uil-tl-takeover-preview-rows" data-testid="uil-timeline-takeover-preview-rows">
              {previewProjection.rows.map((row) =>
                row.kind === "group" ? (
                  <div key={row.key} className="uil-tl-takeover-preview-row uil-tl-takeover-preview-group">
                    <Icon name="layers" size={12} stroke={1.85} className="shrink-0 text-ink-3" />
                    <span className="truncate">
                      {t("settings-ui-layout.tl_preview_group_summary", { count: row.entries.length })}
                    </span>
                    <span className="uil-tl-takeover-preview-chip">{t("settings-ui-layout.tl_pos_inside")}</span>
                  </div>
                ) : row.entry.input.data ? (
                  <div key={row.entry.key} className="uil-tl-takeover-preview-row">
                    <Icon
                      name={row.entry.input.data.icon}
                      size={12}
                      stroke={1.85}
                      className="shrink-0 text-ink-3"
                    />
                    <span className="truncate">{t(row.entry.input.data.titleKey)}</span>
                    <span className="uil-tl-takeover-preview-chip">
                      {row.entry.input.data.kind === "protected"
                        ? t("settings-ui-layout.protected_short")
                        : t("settings-ui-layout.tl_pos_outside")}
                    </span>
                  </div>
                ) : null,
              )}
            </div>
          </div>

          <div className="uil-restore-reassurance">
            <Icon name="undo" size={12} className="shrink-0" />
            <span>{t("settings-ui-layout.tl_takeover_reassurance")}</span>
          </div>
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note">
            {t("settings-ui-layout.tl_takeover_footer_scope")}
          </span>
          <div className="uil-copy-dialog-actions">
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-timeline-takeover-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-timeline-takeover-confirm"
              disabled={!canSubmit}
              onClick={() => onConfirm(keepInactive)}
            >
              {busy
                ? t("settings-ui-layout.preset_applying")
                : t("settings-ui-layout.tl_takeover_confirm_btn")}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
