// Pure model and representative preview builder for the Background & Timeline workbench scene (#37328 Slice 3).
// Consumes server-supplied `recommendation.timeline`, `layout.timeline`, and `effective_timeline` without hardcoding
// protocol overrides, and delegates all grouping/protection simulation directly to `timeline-projection.ts`.
import {
  timelineEntryID,
  timelineEventID,
  timelineItemID,
  type TimelineEntryMeta,
  type TimelineLockReason,
} from "../../../lib/assistant-timeline-wire";
import {
  projectTimeline,
  type TimelineProjection,
  type TimelineProjectionInput,
} from "../../../lib/timeline-projection";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../../lib/ui-placements-edits";
import { scopeLayers } from "../../../lib/ui-placements-projection";
import {
  uIPlacementScope,
  type UIPlacementScope,
  type UIPlacementTimelineBucket,
  UIPlacementTimelineCatalogEntry,
  UIPlacementTimelineClassID,
  UIPlacementTimelineDisclosure,
  UIPlacementTimelineGrouping,
  UIPlacementTimelinePosition,
  UIPlacementTimelineStyle,
} from "../../../lib/ui-placements-wire";
import type { IconName } from "../../../ui/icons";

export type TimelineSemanticGroupId =
  | "background_runs"
  | "automation_notices"
  | "cards_reports"
  | "session_markers"
  | "other";

export type TimelineLeafSourceKind = "override" | "inherited_override" | "baseline" | "default";

export interface TimelineLeafProvenance<T> {
  value: T;
  sourceKind: TimelineLeafSourceKind;
  sourceScope?: UIPlacementScope;
  overriddenInScope: boolean;
}

export interface TimelineClassMeta {
  group: TimelineSemanticGroupId;
  titleKey: string;
  descKey: string;
  icon: IconName;
  // Preview sample copy is optional: classes without a representative preview entry stay out of the preview.
  sampleTitleKey?: string;
  sampleMetaKey?: string;
}

export interface ResolvedTimelineClass {
  classId: UIPlacementTimelineClassID;
  hosts: readonly string[];
  defaultPosition: UIPlacementTimelinePosition;
  position: TimelineLeafProvenance<UIPlacementTimelinePosition>;
  group: TimelineSemanticGroupId;
  meta?: TimelineClassMeta;
}

export interface ResolvedTimelineGroup {
  id: TimelineSemanticGroupId;
  titleKey: string;
  descKey: string;
  classes: readonly ResolvedTimelineClass[];
}

export interface ResolvedTimelineWorkbenchState {
  supported: boolean;
  adopted: boolean;
  scope: UIPlacementScope;
  classes: readonly ResolvedTimelineClass[];
  groups: readonly ResolvedTimelineGroup[];
  disclosures: readonly UIPlacementTimelineDisclosure[];
  groupings: readonly UIPlacementTimelineGrouping[];
  styles: readonly UIPlacementTimelineStyle[];
  initialDisclosure: TimelineLeafProvenance<UIPlacementTimelineDisclosure>;
  grouping: TimelineLeafProvenance<UIPlacementTimelineGrouping>;
  style: TimelineLeafProvenance<UIPlacementTimelineStyle>;
  effectiveBucket: UIPlacementTimelineBucket | undefined;
  insideCount: number;
  outsideCount: number;
  overrideCountInScope: number;
  hasOverridesInScope: boolean;
}

export interface TimelineProtectedRule {
  id: string;
  lockReason: TimelineLockReason;
  titleKey: string;
  descKey: string;
  icon: IconName;
}

export interface TimelinePreviewItem {
  id: string;
  kind: "movable" | "protected";
  classId?: UIPlacementTimelineClassID;
  lockReason?: TimelineLockReason;
  titleKey: string;
  subtitleKey: string;
  time: string;
  icon: IconName;
}

export const TIMELINE_SEMANTIC_GROUPS: readonly {
  id: TimelineSemanticGroupId;
  titleKey: string;
  descKey: string;
}[] = [
  {
    id: "background_runs",
    titleKey: "settings-ui-layout.tl_group_background_runs",
    descKey: "settings-ui-layout.tl_group_background_runs_desc",
  },
  {
    id: "automation_notices",
    titleKey: "settings-ui-layout.tl_group_automation_notices",
    descKey: "settings-ui-layout.tl_group_automation_notices_desc",
  },
  {
    id: "cards_reports",
    titleKey: "settings-ui-layout.tl_group_cards_reports",
    descKey: "settings-ui-layout.tl_group_cards_reports_desc",
  },
  {
    id: "session_markers",
    titleKey: "settings-ui-layout.tl_group_session_markers",
    descKey: "settings-ui-layout.tl_group_session_markers_desc",
  },
  {
    id: "other",
    titleKey: "settings-ui-layout.tl_group_other",
    descKey: "settings-ui-layout.tl_group_other_desc",
  },
];

// Every wire class keeps its name/description/icon here even when the server catalog no longer offers it for new
// settings (mode_change/compaction_recap): saved overrides and the recommendation plan/takeover dialogs still address
// them. The list of rows itself is catalog-driven, and preview samples are optional per class.
export const TIMELINE_CLASS_META: Readonly<Record<UIPlacementTimelineClassID, TimelineClassMeta>> = {
  supervision: {
    group: "background_runs",
    titleKey: "settings-ui-layout.tl_class_supervision",
    descKey: "settings-ui-layout.tl_class_supervision_desc",
    icon: "eye",
    sampleTitleKey: "settings-ui-layout.tl_sample_supervision_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_supervision_meta",
  },
  conversation_relay: {
    group: "background_runs",
    titleKey: "settings-ui-layout.tl_class_conversation_relay",
    descKey: "settings-ui-layout.tl_class_conversation_relay_desc",
    icon: "forward",
    sampleTitleKey: "settings-ui-layout.tl_sample_conversation_relay_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_conversation_relay_meta",
  },
  patrol_followup: {
    group: "background_runs",
    titleKey: "settings-ui-layout.tl_class_patrol_followup",
    descKey: "settings-ui-layout.tl_class_patrol_followup_desc",
    icon: "activity",
    sampleTitleKey: "settings-ui-layout.tl_sample_patrol_followup_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_patrol_followup_meta",
  },
  scheduled_task: {
    group: "background_runs",
    titleKey: "settings-ui-layout.tl_class_scheduled_task",
    descKey: "settings-ui-layout.tl_class_scheduled_task_desc",
    icon: "clock",
    sampleTitleKey: "settings-ui-layout.tl_sample_scheduled_task_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_scheduled_task_meta",
  },
  settled_dispatch: {
    group: "background_runs",
    titleKey: "settings-ui-layout.tl_class_settled_dispatch",
    descKey: "settings-ui-layout.tl_class_settled_dispatch_desc",
    icon: "check",
    sampleTitleKey: "settings-ui-layout.tl_sample_settled_dispatch_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_settled_dispatch_meta",
  },
  settled_approval: {
    group: "background_runs",
    titleKey: "settings-ui-layout.tl_class_settled_approval",
    descKey: "settings-ui-layout.tl_class_settled_approval_desc",
    icon: "check",
    sampleTitleKey: "settings-ui-layout.tl_sample_settled_approval_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_settled_approval_meta",
  },
  inbox_auto_forward: {
    group: "automation_notices",
    titleKey: "settings-ui-layout.tl_class_inbox_auto_forward",
    descKey: "settings-ui-layout.tl_class_inbox_auto_forward_desc",
    icon: "inbox",
    sampleTitleKey: "settings-ui-layout.tl_sample_inbox_auto_forward_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_inbox_auto_forward_meta",
  },
  extension_info: {
    group: "automation_notices",
    titleKey: "settings-ui-layout.tl_class_extension_info",
    descKey: "settings-ui-layout.tl_class_extension_info_desc",
    icon: "info",
    sampleTitleKey: "settings-ui-layout.tl_sample_extension_info_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_extension_info_meta",
  },
  task_done_notice: {
    group: "automation_notices",
    titleKey: "settings-ui-layout.tl_class_task_done_notice",
    descKey: "settings-ui-layout.tl_class_task_done_notice_desc",
    icon: "check",
    sampleTitleKey: "settings-ui-layout.tl_sample_task_done_notice_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_task_done_notice_meta",
  },
  auto_rollover: {
    group: "automation_notices",
    titleKey: "settings-ui-layout.tl_class_auto_rollover",
    descKey: "settings-ui-layout.tl_class_auto_rollover_desc",
    icon: "rotateLeft",
    sampleTitleKey: "settings-ui-layout.tl_sample_auto_rollover_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_auto_rollover_meta",
  },
  today_briefing: {
    group: "cards_reports",
    titleKey: "settings-ui-layout.tl_class_today_briefing",
    descKey: "settings-ui-layout.tl_class_today_briefing_desc",
    icon: "spark",
    sampleTitleKey: "settings-ui-layout.tl_sample_today_briefing_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_today_briefing_meta",
  },
  active_task_card: {
    group: "cards_reports",
    titleKey: "settings-ui-layout.tl_class_active_task_card",
    descKey: "settings-ui-layout.tl_class_active_task_card_desc",
    icon: "todo",
    sampleTitleKey: "settings-ui-layout.tl_sample_active_task_card_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_active_task_card_meta",
  },
  answered_receipt: {
    group: "cards_reports",
    titleKey: "settings-ui-layout.tl_class_answered_receipt",
    descKey: "settings-ui-layout.tl_class_answered_receipt_desc",
    icon: "list",
    sampleTitleKey: "settings-ui-layout.tl_sample_answered_receipt_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_answered_receipt_meta",
  },
  draft_suggestion: {
    group: "cards_reports",
    titleKey: "settings-ui-layout.tl_class_draft_suggestion",
    descKey: "settings-ui-layout.tl_class_draft_suggestion_desc",
    icon: "compose",
    sampleTitleKey: "settings-ui-layout.tl_sample_draft_suggestion_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_draft_suggestion_meta",
  },
  dynamic_view_report: {
    group: "cards_reports",
    titleKey: "settings-ui-layout.tl_class_dynamic_view_report",
    descKey: "settings-ui-layout.tl_class_dynamic_view_report_desc",
    icon: "file",
    sampleTitleKey: "settings-ui-layout.tl_sample_dynamic_view_report_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_dynamic_view_report_meta",
  },
  compaction_recap: {
    group: "session_markers",
    titleKey: "settings-ui-layout.tl_class_compaction_recap",
    descKey: "settings-ui-layout.tl_class_compaction_recap_desc",
    icon: "layers",
  },
  mode_change: {
    group: "session_markers",
    titleKey: "settings-ui-layout.tl_class_mode_change",
    descKey: "settings-ui-layout.tl_class_mode_change_desc",
    icon: "flag",
  },
  device_handoff: {
    group: "session_markers",
    titleKey: "settings-ui-layout.tl_class_device_handoff",
    descKey: "settings-ui-layout.tl_class_device_handoff_desc",
    icon: "machine",
    sampleTitleKey: "settings-ui-layout.tl_sample_device_handoff_title",
    sampleMetaKey: "settings-ui-layout.tl_sample_device_handoff_meta",
  },
};

export const TIMELINE_PROTECTED_RULES: readonly TimelineProtectedRule[] = [
  {
    id: "pending",
    lockReason: "pending",
    titleKey: "settings-ui-layout.tl_protected_pending_title",
    descKey: "settings-ui-layout.tl_protected_pending_desc",
    icon: "flag",
  },
  {
    id: "owner_content",
    lockReason: "owner_content",
    titleKey: "settings-ui-layout.tl_protected_owner_title",
    descKey: "settings-ui-layout.tl_protected_owner_desc",
    icon: "chat",
  },
  {
    id: "failure_or_alert",
    lockReason: "failure_or_alert",
    titleKey: "settings-ui-layout.tl_protected_alert_title",
    descKey: "settings-ui-layout.tl_protected_alert_desc",
    icon: "alert",
  },
  {
    id: "unconfirmed",
    lockReason: "unconfirmed",
    titleKey: "settings-ui-layout.tl_protected_unconfirmed_title",
    descKey: "settings-ui-layout.tl_protected_unconfirmed_desc",
    icon: "lock",
  },
];

function findBucket(
  sheet: readonly UIPlacementTimelineBucket[] | undefined,
  scope: UIPlacementScope,
): UIPlacementTimelineBucket | undefined {
  return sheet?.find((bucket) => bucket.scope === scope);
}

function resolveSceneLeaf<T extends string>(
  layers: readonly UIPlacementScope[],
  exactScope: UIPlacementScope,
  recBaseline: readonly UIPlacementTimelineBucket[],
  layoutBaseline: readonly UIPlacementTimelineBucket[],
  layoutOverrides: readonly UIPlacementTimelineBucket[],
  pick: (bucket: UIPlacementTimelineBucket | undefined) => T | undefined,
  effectiveValue: T | undefined,
  fallback: T,
): TimelineLeafProvenance<T> {
  let value: T = fallback;
  let sourceKind: TimelineLeafSourceKind = "default";
  let sourceScope: UIPlacementScope | undefined;

  for (const layer of layers) {
    const recVal = pick(findBucket(recBaseline, layer));
    if (recVal !== undefined) {
      value = recVal;
      sourceKind = "default";
      sourceScope = layer;
    }
  }
  for (const layer of layers) {
    const baseVal = pick(findBucket(layoutBaseline, layer));
    if (baseVal !== undefined) {
      value = baseVal;
      sourceKind = "baseline";
      sourceScope = layer;
    }
  }
  for (const layer of layers) {
    const ovVal = pick(findBucket(layoutOverrides, layer));
    if (ovVal !== undefined) {
      value = ovVal;
      sourceKind = layer === exactScope ? "override" : "inherited_override";
      sourceScope = layer;
    }
  }
  const overriddenInScope = pick(findBucket(layoutOverrides, exactScope)) !== undefined;
  return {
    value: effectiveValue ?? value,
    sourceKind,
    sourceScope,
    overriddenInScope,
  };
}

function resolveClassPosition(
  catalogEntry: UIPlacementTimelineCatalogEntry,
  layers: readonly UIPlacementScope[],
  exactScope: UIPlacementScope,
  layoutBaseline: readonly UIPlacementTimelineBucket[],
  layoutOverrides: readonly UIPlacementTimelineBucket[],
  effectiveBucket: UIPlacementTimelineBucket | undefined,
): TimelineLeafProvenance<UIPlacementTimelinePosition> {
  const classId = catalogEntry.class_id;
  let value: UIPlacementTimelinePosition = catalogEntry.default_position;
  let sourceKind: TimelineLeafSourceKind = "default";
  let sourceScope: UIPlacementScope | undefined;

  const entryPositionOf = (bucket: UIPlacementTimelineBucket | undefined) =>
    bucket?.entries?.find((entry) => entry.class_id === classId)?.position;

  for (const layer of layers) {
    const basePos = entryPositionOf(findBucket(layoutBaseline, layer));
    if (basePos !== undefined) {
      value = basePos;
      sourceKind = "baseline";
      sourceScope = layer;
    }
  }
  for (const layer of layers) {
    const ovPos = entryPositionOf(findBucket(layoutOverrides, layer));
    if (ovPos !== undefined) {
      value = ovPos;
      sourceKind = layer === exactScope ? "override" : "inherited_override";
      sourceScope = layer;
    }
  }
  const effectivePos = entryPositionOf(effectiveBucket);
  const overriddenInScope = entryPositionOf(findBucket(layoutOverrides, exactScope)) !== undefined;
  return {
    value: effectivePos ?? value,
    sourceKind,
    sourceScope,
    overriddenInScope,
  };
}

/**
 * Resolve the complete Background & Timeline workbench state for `scope` directly from server data.
 * Never invents missing server support: when `snapshot?.recommendation.timeline` is absent, returns `supported: false`.
 */
export function resolveTimelineWorkbenchState(
  snapshot: PublicPlacements | undefined,
  scope: UIPlacementScope,
): ResolvedTimelineWorkbenchState {
  const rec = snapshot?.recommendation.timeline;
  const timeline = snapshot?.layout.timeline;
  if (!rec) {
    return {
      supported: false,
      adopted: false,
      scope,
      classes: [],
      groups: [],
      disclosures: [],
      groupings: [],
      styles: [],
      initialDisclosure: { value: "collapsed", sourceKind: "default", overriddenInScope: false },
      grouping: { value: "adjacent", sourceKind: "default", overriddenInScope: false },
      style: { value: "compact", sourceKind: "default", overriddenInScope: false },
      effectiveBucket: undefined,
      insideCount: 0,
      outsideCount: 0,
      overrideCountInScope: 0,
      hasOverridesInScope: false,
    };
  }

  const layers = scopeLayers(scope).map(uIPlacementScope);
  const layoutBaseline = timeline?.baseline ?? [];
  const layoutOverrides = timeline?.overrides ?? [];
  const serverEffective = snapshot?.effective_timeline?.find((bucket) => bucket.scope === scope);

  const initialDisclosure = resolveSceneLeaf(
    layers,
    scope,
    rec.baseline,
    layoutBaseline,
    layoutOverrides,
    (bucket) => bucket?.initial_disclosure,
    serverEffective?.initial_disclosure,
    rec.disclosures[0] ?? "collapsed",
  );
  const grouping = resolveSceneLeaf(
    layers,
    scope,
    rec.baseline,
    layoutBaseline,
    layoutOverrides,
    (bucket) => bucket?.grouping,
    serverEffective?.grouping,
    rec.groupings[0] ?? "adjacent",
  );
  const style = resolveSceneLeaf(
    layers,
    scope,
    rec.baseline,
    layoutBaseline,
    layoutOverrides,
    (bucket) => bucket?.style,
    serverEffective?.style,
    rec.styles[0] ?? "compact",
  );

  const classes: ResolvedTimelineClass[] = rec.catalog.map((catalogEntry) => {
    const meta = TIMELINE_CLASS_META[catalogEntry.class_id];
    return {
      classId: catalogEntry.class_id,
      hosts: catalogEntry.hosts,
      defaultPosition: catalogEntry.default_position,
      position: resolveClassPosition(
        catalogEntry,
        layers,
        scope,
        layoutBaseline,
        layoutOverrides,
        serverEffective,
      ),
      group: meta?.group ?? "other",
      meta,
    };
  });

  const groups: ResolvedTimelineGroup[] = TIMELINE_SEMANTIC_GROUPS.map((def) => ({
    ...def,
    classes: classes.filter((item) => item.group === def.id),
  })).filter((group) => group.classes.length > 0);

  const effectiveBucket: UIPlacementTimelineBucket = {
    scope,
    entries: classes.map((item) => ({
      class_id: item.classId,
      position: item.position.value,
    })),
    initial_disclosure: initialDisclosure.value,
    grouping: grouping.value,
    style: style.value,
  };

  const insideCount = classes.filter((item) => item.position.value === "inside").length;
  const overrideCountInScope =
    classes.filter((item) => item.position.overriddenInScope).length +
    (initialDisclosure.overriddenInScope ? 1 : 0) +
    (grouping.overriddenInScope ? 1 : 0) +
    (style.overriddenInScope ? 1 : 0);

  return {
    supported: true,
    adopted: Boolean(timeline?.adopted),
    scope,
    classes,
    groups,
    disclosures: rec.disclosures,
    groupings: rec.groupings,
    styles: rec.styles,
    initialDisclosure,
    grouping,
    style,
    effectiveBucket,
    insideCount,
    outsideCount: classes.length - insideCount,
    overrideCountInScope,
    hasOverridesInScope: overrideCountInScope > 0,
  };
}

function makeMovableMeta(classId: UIPlacementTimelineClassID, seq: number): TimelineEntryMeta {
  const sourceKind =
    classId === "device_handoff"
      ? "mode_change"
      : classId === "today_briefing" ||
          classId === "active_task_card" ||
          classId === "answered_receipt" ||
          classId === "draft_suggestion" ||
          classId === "dynamic_view_report"
        ? "feed"
        : "transcript";
  return {
    id: timelineEntryID(`preview:${classId}:${seq}`),
    class_id: classId,
    eligibility: "movable",
    anchor:
      sourceKind === "mode_change"
        ? { source_kind: "mode_change", event_id: timelineEventID(`ev-${seq}`) }
        : sourceKind === "feed"
          ? { source_kind: "feed", item_id: timelineItemID(`item-${seq}`) }
          : { source_kind: "transcript", seq },
  };
}

function makeProtectedMeta(id: string, lockReason: TimelineLockReason, seq: number): TimelineEntryMeta {
  return {
    id: timelineEntryID(`preview:protected:${id}`),
    class_id: "protected",
    eligibility: "locked_outside",
    lock_reason: lockReason,
    anchor: { source_kind: "transcript", seq },
  };
}

/**
 * Build a deterministic, side-effect-free chronological preview projection using the real `projectTimeline()` engine.
 * Includes adjacent same-class and mixed-class movable entries plus locked protected rows so switching any class
 * position or scene strategy (`initial_disclosure`, `grouping`, `style`) immediately updates the realistic timeline.
 */
export function buildTimelinePreviewProjection(
  state: ResolvedTimelineWorkbenchState,
): TimelineProjection<TimelinePreviewItem> {
  const catalogSet = new Set<UIPlacementTimelineClassID>(state.classes.map((item) => item.classId));
  const inputs: TimelineProjectionInput<TimelinePreviewItem>[] = [];
  let seq = 1;

  const pushProtected = (
    id: string,
    lockReason: TimelineLockReason,
    titleKey: string,
    subtitleKey: string,
    time: string,
    icon: IconName,
  ) => {
    const meta = makeProtectedMeta(id, lockReason, seq++);
    inputs.push({
      key: `protected:${id}`,
      id: `protected:${id}`,
      meta,
      data: { id, kind: "protected", lockReason, titleKey, subtitleKey, time, icon },
    });
  };

  const pushMovable = (
    key: string,
    classId: UIPlacementTimelineClassID,
    time: string,
    overrideTitleKey?: string,
  ) => {
    if (!catalogSet.has(classId)) return;
    const info = TIMELINE_CLASS_META[classId];
    const titleKey = overrideTitleKey ?? info?.sampleTitleKey;
    // Classes without representative sample copy do not get a preview row.
    if (!info || !titleKey || !info.sampleMetaKey) return;
    const meta = makeMovableMeta(classId, seq++);
    inputs.push({
      key,
      id: key,
      meta,
      data: {
        id: key,
        kind: "movable",
        classId,
        titleKey,
        subtitleKey: info.sampleMetaKey,
        time,
        icon: info.icon,
      },
    });
  };

  // 1. Owner message stays locked outside at the top.
  pushProtected(
    "owner-msg",
    "owner_content",
    "settings-ui-layout.tl_preview_owner_title",
    "settings-ui-layout.tl_preview_owner_sub",
    "09:30",
    "chat",
  );

  // 2. Adjacent background run entries (two supervision rows + scheduled task + settled approval)
  //    clearly demonstrate `adjacent` vs `same_class` vs `single` grouping!
  pushMovable("mv-supervision-1", "supervision", "09:34");
  pushMovable("mv-supervision-2", "supervision", "09:36", "settings-ui-layout.tl_sample_supervision_title_2");
  pushMovable("mv-scheduled-1", "scheduled_task", "09:38");
  pushMovable("mv-approval-1", "settled_approval", "09:40");
  pushMovable("mv-extension-1", "extension_info", "09:41");

  // 3. Pending approval card splits every background group and stays locked outside.
  pushProtected(
    "pending-approval",
    "pending",
    "settings-ui-layout.tl_preview_pending_title",
    "settings-ui-layout.tl_preview_pending_sub",
    "09:42",
    "flag",
  );

  // 4. Cards, briefings, receipts, and session markers demonstrate toggling outside <-> inside live.
  pushMovable("mv-briefing-1", "today_briefing", "09:44");
  pushMovable("mv-task-card-1", "active_task_card", "09:46");
  pushMovable("mv-task-done-1", "task_done_notice", "09:48");
  pushMovable("mv-receipt-1", "answered_receipt", "09:50");
  pushMovable("mv-handoff-1", "device_handoff", "09:54");

  // 5. Failure/alert notice stays locked outside regardless of layout settings.
  pushProtected(
    "failure-alert",
    "failure_or_alert",
    "settings-ui-layout.tl_preview_alert_title",
    "settings-ui-layout.tl_preview_alert_sub",
    "09:56",
    "alert",
  );

  return projectTimeline(inputs, state.effectiveBucket);
}

/**
 * Simulate the timeline state that will take effect after `take_over_timeline` with the selected
 * `keepInactiveChoices` option plus any pending initial timeline edits.
 */
export function buildTakeoverPreviewState(
  snapshot: PublicPlacements | undefined,
  scope: UIPlacementScope,
  keepInactiveChoices: boolean,
  pendingOps: readonly UIPlacementEdit[],
): ResolvedTimelineWorkbenchState {
  const rec = snapshot?.recommendation.timeline;
  if (!snapshot || !rec) {
    return resolveTimelineWorkbenchState(snapshot, scope);
  }
  const overrides: UIPlacementTimelineBucket[] = keepInactiveChoices
    ? (snapshot.layout.timeline?.overrides ?? []).map((bucket) => ({
        ...bucket,
        ...(bucket.entries ? { entries: bucket.entries.map((entry) => ({ ...entry })) } : {}),
      }))
    : [];

  const ensureBucket = (targetScope: UIPlacementScope): UIPlacementTimelineBucket => {
    let bucket = overrides.find((item) => item.scope === targetScope);
    if (!bucket) {
      bucket = { scope: targetScope };
      overrides.push(bucket);
    }
    return bucket;
  };

  for (const op of pendingOps) {
    if (op.op === "set_timeline_position") {
      const targetScope = op.scope ?? scope;
      const bucket = ensureBucket(targetScope);
      bucket.entries ??= [];
      const existing = bucket.entries.find((entry) => entry.class_id === op.class_id);
      if (existing) existing.position = op.position;
      else bucket.entries.push({ class_id: op.class_id, position: op.position });
    } else if (op.op === "set_timeline_scene") {
      const targetScope = op.scope ?? scope;
      const bucket = ensureBucket(targetScope);
      if (op.initial_disclosure !== undefined) bucket.initial_disclosure = op.initial_disclosure;
      if (op.grouping !== undefined) bucket.grouping = op.grouping;
      if (op.style !== undefined) bucket.style = op.style;
    } else if (op.op === "clear_timeline_override") {
      const targetScope = op.scope ?? scope;
      const bucket = overrides.find((item) => item.scope === targetScope);
      if (bucket) {
        if (op.leaf === "position" && op.class_id && bucket.entries) {
          bucket.entries = bucket.entries.filter((entry) => entry.class_id !== op.class_id);
        } else if (op.leaf === "initial_disclosure") {
          delete bucket.initial_disclosure;
        } else if (op.leaf === "grouping") {
          delete bucket.grouping;
        } else if (op.leaf === "style") {
          delete bucket.style;
        }
      }
    }
  }

  const simulated: PublicPlacements = {
    ...snapshot,
    layout: {
      ...snapshot.layout,
      timeline: {
        adopted: true,
        baseline: rec.baseline.map((bucket) => ({
          ...bucket,
          ...(bucket.entries ? { entries: bucket.entries.map((entry) => ({ ...entry })) } : {}),
        })),
        overrides,
      },
    },
    // Omit stale server effective_timeline so resolveTimelineWorkbenchState computes fresh effective values from simulated layers.
    effective_timeline: undefined,
  };
  return resolveTimelineWorkbenchState(simulated, scope);
}
