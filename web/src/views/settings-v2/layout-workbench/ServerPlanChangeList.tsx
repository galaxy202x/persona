// Shared server-plan change list renderer used by lazy-loaded OverallAdoptionDialog,
// RegionAdoptionDialog, and PresetApplyDialog when `ui_placements_plan_v1` is active.
import { t } from "../../../i18n";
import type {
  UIPlacementPlan,
  UIPlacementPlanChange,
  UIPlacementTimelinePlanChange,
} from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { getWorkbenchRegion, type WorkbenchItemDef, type WorkbenchRegionDef } from "../interface-layout-catalog";
import { workbenchCatalogItemsById, type ResolvedWorkbenchRegion } from "../interface-layout-model";
import {
  formatServerPlanValue,
  formatServerTimelinePlanValue,
  serverPlanChangeMeta,
  serverTimelinePlanChangeMeta,
} from "./adoption-format";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface ServerPlanRowProps {
  plan: UIPlacementPlan;
  change: UIPlacementPlanChange;
  regionDef: WorkbenchRegionDef | undefined;
  catalogById: ReadonlyMap<string, WorkbenchItemDef>;
  checked: boolean;
  busy: boolean;
  rowAttrPrefix: "overall-adopt" | "adopt" | "preset";
  onToggle: (key: string) => void;
}

export function ServerPlanChangeRow({
  plan,
  change,
  regionDef,
  catalogById,
  checked,
  busy,
  rowAttrPrefix,
  onToggle,
}: ServerPlanRowProps) {
  const meta = serverPlanChangeMeta(change, regionDef, catalogById);
  const beforeText = formatServerPlanValue(change, change.current, regionDef, catalogById);
  const afterText = formatServerPlanValue(change, change.target, regionDef, catalogById);
  const isOverride = change.state === "overrides";
  const isDormant = change.state === "dormant";
  const differentScope = change.write_scope !== plan.scope;
  const impactKey = isOverride
    ? "settings-ui-layout.plan_state_overrides_impact"
    : isDormant
      ? "settings-ui-layout.plan_state_dormant_impact"
      : null;

  const rowDataAttrs: Record<string, string | undefined> = {
    [`data-${rowAttrPrefix}-row`]: change.key,
    [`data-${rowAttrPrefix}-leaf`]: change.leaf,
    "data-plan-state": change.state,
    "data-plan-write-scope": change.write_scope,
    "data-checked": checked ? "true" : "false",
  };
  if (rowAttrPrefix === "preset") {
    rowDataAttrs["data-preset-target-scope"] = change.write_scope;
    rowDataAttrs["data-preset-override"] = isOverride ? "true" : "false";
  } else {
    rowDataAttrs["data-adopt-leaf"] = change.leaf;
    rowDataAttrs["data-adopt-override"] = isOverride ? "true" : "false";
  }

  const checkboxAttr =
    rowAttrPrefix === "overall-adopt"
      ? { "data-overall-adopt-checkbox": change.key }
      : rowAttrPrefix === "adopt"
        ? { "data-adopt-checkbox": change.key }
        : { "data-preset-checkbox": change.key };

  return (
    <label className="uil-adopt-row" {...rowDataAttrs}>
      <input
        type="checkbox"
        className="uil-adopt-checkbox"
        {...checkboxAttr}
        checked={checked}
        disabled={busy}
        onChange={() => onToggle(change.key)}
      />
      <span className="uil-adopt-row-main">
        <span className="uil-adopt-row-title-line">
          <Icon
            name={meta.icon ?? regionDef?.icon ?? "spark"}
            size={12}
            stroke={1.85}
            className="shrink-0 text-ink-2"
          />
          <span className="uil-adopt-row-name">{meta.title}</span>
          {meta.subtitle && <span className="uil-adopt-row-sub">{meta.subtitle}</span>}
          {differentScope && (
            <span
              className="uil-preset-global-badge"
              data-plan-scope-badge={change.key}
              {...(rowAttrPrefix === "preset" ? { "data-preset-global-badge": change.key } : {})}
            >
              {change.write_scope === "global"
                ? t("settings-ui-layout.preset_global_badge")
                : scopeLabelFor(change.write_scope)}
            </span>
          )}
          {isOverride && (
            <span
              className="uil-adopt-custom-badge"
              data-plan-state-badge="overrides"
              {...{ [`data-${rowAttrPrefix}-custom-badge`]: change.key }}
            >
              {t("settings-ui-layout.overall_adopt_custom_badge")}
            </span>
          )}
          {isDormant && (
            <span
              className="uil-adopt-custom-badge uil-adopt-dormant-badge"
              data-plan-state-badge="dormant"
            >
              {t("settings-ui-layout.plan_state_dormant_badge")}
            </span>
          )}
        </span>
        <span
          className="uil-adopt-row-diff"
          data-plan-diff={change.key}
          {...(rowAttrPrefix === "adopt" ? { "data-adopt-diff": change.key } : {})}
        >
          <span className="uil-adopt-val-from">{beforeText}</span>
          <span className="uil-adopt-arrow" aria-hidden="true">→</span>
          <span className="uil-adopt-val-to">{afterText}</span>
        </span>
        {impactKey && (
          <span className="uil-adopt-row-impact" data-plan-impact={change.key}>
            {t(impactKey)}
          </span>
        )}
      </span>
    </label>
  );
}

export function groupServerPlanByRegion(
  plan: UIPlacementPlan,
  regionsById?: ReadonlyMap<string, ResolvedWorkbenchRegion>,
) {
  const order: string[] = [];
  const byRegion = new Map<string, UIPlacementPlanChange[]>();
  for (const change of plan.changes) {
    const list = byRegion.get(change.region_id);
    if (list) list.push(change);
    else {
      order.push(change.region_id);
      byRegion.set(change.region_id, [change]);
    }
  }
  return order.map((regionId) => {
    const resolved = regionsById?.get(regionId);
    const regionDef = resolved?.region ?? getWorkbenchRegion(regionId);
    const catalogById = workbenchCatalogItemsById(regionId, regionsById);
    const changes = byRegion.get(regionId)!;
    const safeChanges = changes.filter((c) => c.state === "new" || c.state === "update");
    const optInChanges = changes.filter((c) => c.state === "overrides" || c.state === "dormant");
    return {
      regionId,
      regionDef,
      catalogById,
      changes: [...safeChanges, ...optInChanges],
      optInCount: optInChanges.length,
    };
  });
}

export interface ServerTimelinePlanRowProps {
  plan: UIPlacementPlan;
  change: UIPlacementTimelinePlanChange;
  checked: boolean;
  busy: boolean;
  rowAttrPrefix: "overall-adopt" | "preset";
  onToggle: (key: string) => void;
}

export function orderServerTimelineChanges(
  changes: readonly UIPlacementTimelinePlanChange[] | undefined,
): { changes: UIPlacementTimelinePlanChange[]; optInCount: number } {
  if (!changes?.length) return { changes: [], optInCount: 0 };
  const safe = changes.filter((c) => c.state === "new" || c.state === "update");
  const optIn = changes.filter((c) => c.state === "overrides" || c.state === "dormant");
  return {
    changes: [...safe, ...optIn],
    optInCount: optIn.length,
  };
}

export function ServerTimelinePlanChangeRow({
  plan,
  change,
  checked,
  busy,
  rowAttrPrefix,
  onToggle,
}: ServerTimelinePlanRowProps) {
  const meta = serverTimelinePlanChangeMeta(change);
  const beforeText = formatServerTimelinePlanValue(change.current);
  const afterText = formatServerTimelinePlanValue(change.target);
  const isOverride = change.state === "overrides";
  const isDormant = change.state === "dormant";
  const differentScope = change.write_scope !== plan.scope;
  const impactKey = isOverride
    ? "settings-ui-layout.plan_state_overrides_impact"
    : isDormant
      ? "settings-ui-layout.plan_state_dormant_impact"
      : null;

  const rowDataAttrs: Record<string, string | undefined> = {
    [`data-${rowAttrPrefix}-row`]: change.key,
    "data-plan-timeline-class": change.class_id,
    "data-plan-state": change.state,
    "data-plan-write-scope": change.write_scope,
    "data-checked": checked ? "true" : "false",
  };
  if (rowAttrPrefix === "preset") {
    rowDataAttrs["data-preset-target-scope"] = change.write_scope;
    rowDataAttrs["data-preset-override"] = isOverride ? "true" : "false";
  } else {
    rowDataAttrs["data-adopt-override"] = isOverride ? "true" : "false";
  }

  const checkboxAttr =
    rowAttrPrefix === "overall-adopt"
      ? { "data-overall-adopt-checkbox": change.key }
      : { "data-preset-checkbox": change.key };

  return (
    <label className="uil-adopt-row" {...rowDataAttrs}>
      <input
        type="checkbox"
        className="uil-adopt-checkbox"
        {...checkboxAttr}
        checked={checked}
        disabled={busy}
        onChange={() => onToggle(change.key)}
      />
      <span className="uil-adopt-row-main">
        <span className="uil-adopt-row-title-line">
          <Icon name={meta.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />
          <span className="uil-adopt-row-name">{meta.title}</span>
          <span className="uil-adopt-row-sub">{meta.subtitle}</span>
          {differentScope && (
            <span
              className="uil-preset-global-badge"
              data-plan-scope-badge={change.key}
              {...(rowAttrPrefix === "preset" ? { "data-preset-global-badge": change.key } : {})}
            >
              {change.write_scope === "global"
                ? t("settings-ui-layout.preset_global_badge")
                : scopeLabelFor(change.write_scope)}
            </span>
          )}
          {isOverride && (
            <span
              className="uil-adopt-custom-badge"
              data-plan-state-badge="overrides"
              {...{ [`data-${rowAttrPrefix}-custom-badge`]: change.key }}
            >
              {t("settings-ui-layout.overall_adopt_custom_badge")}
            </span>
          )}
          {isDormant && (
            <span
              className="uil-adopt-custom-badge uil-adopt-dormant-badge"
              data-plan-state-badge="dormant"
            >
              {t("settings-ui-layout.plan_state_dormant_badge")}
            </span>
          )}
        </span>
        <span className="uil-adopt-row-diff" data-plan-diff={change.key}>
          <span className="uil-adopt-val-from">{beforeText}</span>
          <span className="uil-adopt-arrow" aria-hidden="true">→</span>
          <span className="uil-adopt-val-to">{afterText}</span>
        </span>
        {impactKey && (
          <span className="uil-adopt-row-impact" data-plan-impact={change.key}>
            {t(impactKey)}
          </span>
        )}
      </span>
    </label>
  );
}
