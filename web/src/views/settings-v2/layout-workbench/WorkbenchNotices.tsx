// The workbench's notices share one fixed place in the toolbar, so none of them can move the canvas (#42754).
// The most important one is shown; the list of all of them, in full, floats over the page.
import { useLayoutEffect, useRef, type ReactNode } from "react";
import { t } from "../../../i18n";
import { COMPACT_FOCUS_PRESET_ID } from "../../../lib/ui-placements-edits";
import { Icon, type IconName } from "../../../ui/icons";
import type { WorkbenchController } from "./useWorkbenchController";
import { scopeLabelFor } from "./useWorkbenchNavigation";

interface WorkbenchNotice {
  id: string;
  tone: "warning" | "accent";
  icon: IconName;
  text: string;
  detail?: ReactNode;
  /** Identifies the notice in the page: its test id and what it is about. */
  data: Record<`data-${string}`, string | number | undefined>;
  action?: { label: string; testId: string; disabled: boolean; opensDialog?: boolean; run: () => void };
  dismiss?: { label: string; testId: string; run: () => void };
}

/** Every current notice, most important first: read-only, conflict or failure, undo, recommendation. */
function workbenchNotices({ layout, status, protectedUndo, overallAdoption }: WorkbenchController): WorkbenchNotice[] {
  const { readOnlyReason } = layout;
  const { canWritePlacements } = status;
  const notices: WorkbenchNotice[] = [];
  if (readOnlyReason === "unsupported" || readOnlyReason === "owner_unavailable") {
    const offline = readOnlyReason === "owner_unavailable";
    notices.push({
      id: "read-only",
      tone: "warning",
      icon: offline ? "warning" : "info",
      text: t(offline ? "settings-ui-layout.readonly_offline" : "settings-ui-layout.readonly_unsupported"),
      data: { "data-testid": "uil-readonly-banner", "data-reason": readOnlyReason },
    });
  }
  const conflicts = [
    { id: "conflict", text: status.conflictNotice, testId: "uil-conflict-banner", run: status.dismissConflict },
    { id: "private-conflict", text: status.privateConflictNotice, testId: "uil-private-conflict-banner", run: status.dismissPrivateConflict },
  ];
  for (const { id, text, testId, run } of conflicts) {
    if (!text) continue;
    notices.push({
      id, tone: "warning", icon: "warning", text,
      data: { "data-testid": testId },
      dismiss: { label: t("settings-ui-layout.popover_close"), testId: `${testId}-dismiss`, run },
    });
  }
  const undo = readOnlyReason ? undefined : protectedUndo.available;
  if (undo) {
    const preset = undo.preset_id;
    notices.push({
      id: "undo",
      tone: "accent",
      icon: "undo",
      text: t(
        preset === COMPACT_FOCUS_PRESET_ID
          ? "settings-ui-layout.protected_undo_preset_compact_focus_hint"
          : preset
            ? "settings-ui-layout.protected_undo_preset_generic_hint"
            : "settings-ui-layout.protected_undo_hint",
      ),
      detail: undo.scopes?.map((scope) => (
        <span key={scope} className="uil-pop-scope-pill" data-protected-undo-scope={scope}>{scopeLabelFor(scope)}</span>
      )),
      data: {
        "data-testid": "uil-protected-undo-banner",
        "data-protected-undo-revision": undo.revision,
        "data-protected-undo-preset": preset || undefined,
      },
      action: {
        label: protectedUndo.undoing
          ? t("settings-ui-layout.undo_in_progress")
          : t(preset ? "settings-ui-layout.protected_undo_preset_btn" : "settings-ui-layout.protected_undo_btn"),
        testId: "uil-protected-undo-btn",
        disabled: !canWritePlacements || protectedUndo.undoing || status.busy,
        run: () => void protectedUndo.execute(),
      },
    });
  }
  if (overallAdoption.canShowBanner && overallAdoption.serverSummary) {
    const { serverSummary } = overallAdoption;
    const customCount = serverSummary.overrideCount + serverSummary.dormantCount;
    notices.push({
      id: "recommendation",
      tone: "accent",
      icon: "spark",
      text: t("settings-ui-layout.overall_adopt_banner_title", { count: serverSummary.totalChanges }),
      detail: [
        t("settings-ui-layout.overall_adopt_banner_regions", { count: serverSummary.regionCount }),
        ...(serverSummary.safeCount > 0 ? [t("settings-ui-layout.adopt_banner_safe", { count: serverSummary.safeCount })] : []),
        ...(customCount > 0 ? [t("settings-ui-layout.adopt_banner_custom_kept", { count: customCount })] : []),
      ].join(" · "),
      data: {
        "data-testid": "uil-overall-adopt-banner",
        "data-overall-adopt-digest": serverSummary.digest,
        "data-overall-adopt-scope": serverSummary.scope,
        "data-overall-adopt-total": serverSummary.totalChanges,
      },
      action: {
        label: t("settings-ui-layout.overall_adopt_review_btn"),
        testId: "uil-overall-adopt-trigger",
        disabled: !canWritePlacements,
        opensDialog: true,
        run: overallAdoption.expand,
      },
      dismiss: {
        label: t("settings-ui-layout.overall_adopt_dismiss_btn"),
        testId: "uil-overall-adopt-dismiss",
        run: overallAdoption.dismiss,
      },
    });
  }
  return notices;
}

function NoticeAction({ action, listed }: { action: NonNullable<WorkbenchNotice["action"]>; listed?: boolean }) {
  return (
    <button
      type="button"
      className="uil-adopt-review-btn"
      data-testid={listed ? undefined : action.testId}
      title={listed ? undefined : action.label}
      aria-haspopup={action.opensDialog ? "dialog" : undefined}
      disabled={action.disabled}
      onClick={action.run}
    >
      {action.label}
    </button>
  );
}

export function WorkbenchNotices({ controller }: { controller: WorkbenchController }) {
  const { noticesRef, noticesOpen, toggleMenu, closeMenu } = controller.navigation.toolbar;
  const notices = workbenchNotices(controller);
  const [top] = notices;
  const open = noticesOpen && Boolean(top);

  // A notice can leave while the keyboard is on one of its buttons. Keep the focus here rather than lose it to the page.
  const focused = useRef<Element | null>(null);
  useLayoutEffect(() => {
    if (!focused.current || focused.current.isConnected || document.activeElement !== document.body) return;
    focused.current = null;
    const place = noticesRef.current;
    (place?.querySelector<HTMLElement>("[data-notice-expand]") ?? place)?.focus({ preventScroll: true });
  });

  return (
    <div
      ref={noticesRef}
      className="uil-notices"
      data-testid="uil-notices"
      data-empty={top ? undefined : "true"}
      tabIndex={-1}
      onFocus={(e) => { focused.current = e.target; }}
      onBlur={(e) => { if (e.relatedTarget) focused.current = null; }}
    >
      <div className="uil-notice-live" role="status">
        {top && (
          <div key={top.id} className="uil-notice" data-tone={top.tone} {...top.data}>
            <Icon name={top.icon} size={14} className="uil-notice-icon" />
            <span className="uil-notice-text" title={top.text}>{top.text}</span>
            {top.action && <NoticeAction action={top.action} />}
            {top.dismiss && (
              <button
                type="button"
                className="uil-notice-icon-btn"
                data-testid={top.dismiss.testId}
                aria-label={top.dismiss.label}
                title={top.dismiss.label}
                onClick={top.dismiss.run}
              >
                <Icon name="x" size={12} stroke={2} />
              </button>
            )}
            <button
              type="button"
              className="uil-notice-icon-btn"
              data-testid="uil-notices-expand"
              data-notice-expand=""
              aria-haspopup="dialog"
              aria-expanded={open}
              aria-label={t("settings-ui-layout.notices_show_all", { count: notices.length })}
              title={t("settings-ui-layout.notices_show_all", { count: notices.length })}
              onClick={() => toggleMenu("notices")}
            >
              {notices.length > 1 && <span className="uil-notice-count">{notices.length}</span>}
              <Icon name="chevron" size={11} stroke={2} />
            </button>
          </div>
        )}
      </div>
      {open && (
        <div
          className="uil-locate-menu uil-notice-list"
          role="dialog"
          data-testid="uil-notices-list"
          aria-label={t("settings-ui-layout.notices_show_all", { count: notices.length })}
        >
          {notices.map((notice) => (
            <div key={notice.id} className="uil-notice-item" data-notice-item={notice.id} data-tone={notice.tone}>
              <Icon name={notice.icon} size={14} className="uil-notice-icon" />
              <div className="uil-notice-item-copy">
                <span>{notice.text}</span>
                {notice.detail && <span className="uil-notice-item-detail">{notice.detail}</span>}
                {(notice.action || notice.dismiss) && (
                  <div className="uil-notice-item-actions" onClick={() => closeMenu("notices")}>
                    {notice.action && <NoticeAction action={notice.action} listed />}
                    {notice.dismiss && (
                      <button type="button" className="uil-subtle-btn" onClick={notice.dismiss.run}>{notice.dismiss.label}</button>
                    )}
                  </div>
                )}
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
