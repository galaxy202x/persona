// Shared server-plan diff formatting helpers used exclusively by lazy-loaded dialogs.
// Kept out of eager workbench chunks so FIRST_SCREEN_BUDGET stays untouched.
import { t } from "../../../i18n";
import type {
  UIPlacementID,
  UIPlacementPlanChange,
  UIPlacementPlanValue,
  UIPlacementTimelinePlanChange,
  UIPlacementTimelinePosition,
} from "../../../lib/ui-placements-wire";
import type { WorkbenchItemDef, WorkbenchRegionDef } from "../interface-layout-catalog";
import { TIMELINE_CLASS_META } from "./background-scene-model";
import { entryVariantLabelFor } from "./EntryPresentationControls";
import { indentAnchorLabel } from "./RegionIndentControls";
import { formatLimitTextFor, visibilityLabelFor } from "./workbenchFormatters";

function formatSlotValue(slot: string): string {
  if (slot === "in-composer-left") return t("settings-ui-layout.dest_in_composer_left");
  if (slot === "in-composer-right") return t("settings-ui-layout.dest_in_composer_right");
  if (slot === "in-composer") return t("settings-ui-layout.dest_in_composer");
  if (slot === "bottom-bar") return t("settings-ui-layout.dest_bottom_bar");
  return slot;
}

function formatOrderList(
  order: readonly UIPlacementID[],
  catalogById: ReadonlyMap<string, WorkbenchItemDef>,
): string {
  const labels: string[] = [];
  for (const id of order) {
    const def = catalogById.get(id);
    if (def) labels.push(t(def.titleKey));
  }
  if (!labels.length) return t("settings-ui-layout.copy_diff_value_default");
  if (labels.length <= 3) return labels.join(" · ");
  return t("settings-ui-layout.plan_order_summary", {
    items: labels.slice(0, 3).join(" · "),
    more: labels.length - 3,
  });
}

export function formatServerPlanValue(
  change: UIPlacementPlanChange,
  value: UIPlacementPlanValue | undefined,
  region: WorkbenchRegionDef | undefined,
  catalogById: ReadonlyMap<string, WorkbenchItemDef>,
): string {
  if (!value) {
    if (change.leaf === "binding") return t("settings-ui-layout.adopt_value_unadopted");
    if (change.leaf === "limit") {
      return region ? formatLimitTextFor(region, undefined) : t("settings-ui-layout.limit_unlimited");
    }
    return t("settings-ui-layout.copy_diff_value_default");
  }

  if (change.leaf === "binding") {
    const parts: string[] = [];
    if (value.visibility) {
      parts.push(
        region ? visibilityLabelFor(region, value.visibility, change.id) : t(`settings-ui-layout.vis_${value.visibility}`),
      );
    }
    if (value.slot) parts.push(formatSlotValue(value.slot));
    if (value.entry_variant) {
      parts.push(change.id ? entryVariantLabelFor(change.id, value.entry_variant) : value.entry_variant);
    }
    return parts.length ? parts.join(" · ") : t("settings-ui-layout.adopt_value_unadopted");
  }

  if (change.leaf === "visibility" && value.visibility) {
    return region ? visibilityLabelFor(region, value.visibility, change.id) : t(`settings-ui-layout.vis_${value.visibility}`);
  }

  if (change.leaf === "slot" && value.slot) {
    return formatSlotValue(value.slot);
  }

  if (change.leaf === "entry_variant" && value.entry_variant) {
    return change.id ? entryVariantLabelFor(change.id, value.entry_variant) : value.entry_variant;
  }

  if (change.leaf === "order" && value.order?.length) {
    return formatOrderList(value.order, catalogById);
  }

  if (change.leaf === "limit") {
    if (value.limit === undefined) {
      return region ? formatLimitTextFor(region, undefined) : t("settings-ui-layout.limit_unlimited");
    }
    return region ? formatLimitTextFor(region, value.limit) : t("settings-ui-layout.limit_unit", { count: value.limit });
  }

  if (change.leaf === "variant" && value.variant) {
    const found = region?.variants.find((v) => v.id === value.variant);
    return found ? t(found.titleKey) : value.variant;
  }

  if (change.leaf === "indent" && value.indent) {
    const heading = value.indent.heading_units ?? 0;
    const row = value.indent.row_units ?? 0;
    const anchor = value.indent.anchor ?? "disclosure";
    return t("settings-ui-layout.indent_summary", {
      heading: String(heading),
      row: String(row),
      anchor: indentAnchorLabel(anchor),
    });
  }

  return t("settings-ui-layout.copy_diff_value_default");
}

export function formatServerTimelinePlanValue(position: UIPlacementTimelinePosition | undefined): string {
  if (!position) return t("settings-ui-layout.adopt_value_unadopted");
  return position === "inside"
    ? t("settings-ui-layout.tl_pos_inside")
    : t("settings-ui-layout.tl_pos_outside");
}

export function serverTimelinePlanChangeMeta(
  change: UIPlacementTimelinePlanChange,
): { title: string; subtitle: string; icon: WorkbenchItemDef["icon"] } {
  const meta = TIMELINE_CLASS_META[change.class_id];
  if (meta) {
    return {
      title: t(meta.titleKey),
      subtitle: t("settings-ui-layout.plan_field_timeline_position"),
      icon: meta.icon,
    };
  }
  return {
    title: change.class_id,
    subtitle: t("settings-ui-layout.plan_field_timeline_position"),
    icon: "activity",
  };
}

export function serverPlanChangeMeta(
  change: UIPlacementPlanChange,
  region: WorkbenchRegionDef | undefined,
  catalogById: ReadonlyMap<string, WorkbenchItemDef>,
): { title: string; subtitle?: string; icon?: WorkbenchItemDef["icon"] } {
  if (change.leaf === "order" && !change.id) {
    return {
      title: t("settings-ui-layout.plan_adopt_recommended_order"),
      icon: "list",
    };
  }
  if (change.id) {
    const def = catalogById.get(change.id);
    const title = def ? t(def.titleKey) : change.id;
    const subtitle =
      change.leaf === "slot"
        ? t("settings-ui-layout.adopt_field_slot")
        : change.leaf === "entry_variant"
          ? t("settings-ui-layout.adopt_field_variant")
          : change.leaf === "order"
            ? t("settings-ui-layout.adopt_field_order")
            : undefined;
    return { title, subtitle, icon: def?.icon };
  }
  if (change.leaf === "limit") {
    return {
      title: region?.limitConfig?.labelKey ? t(region.limitConfig.labelKey) : t("settings-ui-layout.adopt_field_limit"),
    };
  }
  if (change.leaf === "variant") return { title: t("settings-ui-layout.adopt_field_variant") };
  if (change.leaf === "indent") return { title: t("settings-ui-layout.adopt_field_indent") };
  return { title: change.leaf };
}
