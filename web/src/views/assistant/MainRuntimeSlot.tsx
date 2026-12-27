import { lazy, Suspense } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { activityOf } from "../../lib/format";
import { stateName } from "../../lib/state-labels";
import { useProjectWorkspace } from "../../lib/project-workspace";
import type { Session } from "../../lib/types";
import { useStore } from "../../lib/store";
import { Icon } from "../../ui/icons";

// Keep the execution query and tooltip out of the shared startup bundle.
const Badge = lazy(() => import("./MainRuntimeBadge").then((m) => ({ default: m.MainRuntimeBadge })));
const StatusPill = lazy(() => import("./MainRuntimeBadge").then((m) => ({ default: m.RuntimeStatusPill })));
const RotationNotice = lazy(() => import("./MainRotationNotice").then((m) => ({ default: m.MainRotationNotice })));

export function MainRuntimeSlot({ portal, ...props }: { sid?: string; starting?: boolean; inline?: boolean; portal?: Element | null }) {
  const content = <Suspense fallback={null}><Badge {...props} /></Suspense>;
  if (portal !== undefined) return portal ? createPortal(content, portal) : null;
  return content;
}

/** The main execution report never describes a direction. Use the direction's own live row. */
export function directionRuntimeSummary(session: Session): string {
  if (session.starting) return t("main-runtime.direction_starting");
  const state = activityOf(session);
  if (state === "unknown") return "";
  return t("main-runtime.direction_state", { state: state === "idle" ? t("main-runtime.ready") : stateName(state) });
}

/** Only the main chat can rotate into a separate archive. A direction keeps its previous sections in this chat. */
export function MainRotationSlot({ sid, manager, section }: { sid?: string; manager?: string; section?: number }) {
  const rotated = useStore((s) => Boolean(s.assistant?.main_rotated_from && (s.assistant.main || undefined) === sid));
  if (section) {
    return <span>{t("assistant-assistantchat.fresh_section_notice", { number: section })}</span>;
  }
  return rotated ? <Suspense fallback={null}><RotationNotice sid={sid} manager={manager} /></Suspense> : null;
}

/** Main execution has a dedicated report. Directions already receive live state on the conversation row. */
export function PersistentAssistantStatus({ sid, manager, direction, section, showRuntime, runtimePortal }: {
  sid: string; manager?: string; direction?: Session; section?: number; showRuntime: boolean; runtimePortal?: Element | null;
}) {
  const trial = useProjectWorkspace();
  if (!direction) return <MainRotationSlot sid={sid} manager={manager} />;
  if (direction.session_id !== sid) return null;
  // A stopped direction is still a direction. Preserve its precise state in the tooltip.
  const state = activityOf(direction);
  const idleMark = showRuntime && trial && !direction.starting && (state === "idle" || state === "offline");
  const runtime = !showRuntime || idleMark ? "" : !trial ? directionRuntimeSummary(direction)
    : direction.starting ? t("chat-chatview.starting_agent") : state === "unknown" ? "" : stateName(state);
  if (!runtime && !idleMark && !section) return null;
  const inlineMode = runtimePortal !== undefined;
  const mark = idleMark ? (
    <span
      data-direction-idle-icon
      role="img"
      aria-label={t("sidebar.direction_badge")}
      title={directionRuntimeSummary(direction)}
      className="ml-1 inline-flex shrink-0 items-center text-ink-3"
    >
      <Icon name="target" size={13} stroke={2} />
    </span>
  ) : null;
  const inlineRuntime = inlineMode && runtimePortal && (mark || runtime)
    ? createPortal(mark ?? <Suspense fallback={null}><StatusPill summary={runtime} inline /></Suspense>, runtimePortal)
    : null;
  if (inlineMode && !section) return inlineRuntime;
  return (
    <>
      {inlineRuntime}
      <div role="status" className="flex shrink-0 flex-wrap items-center justify-end gap-x-4 px-4 py-1 text-xs text-ink-2">
        {section && <MainRotationSlot sid={sid} manager={manager} section={section} />}
        {!inlineMode && mark}
        {!inlineMode && runtime && <span data-main-runtime>{runtime}</span>}
      </div>
    </>
  );
}
