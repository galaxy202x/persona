// A region's recommendation updates, in its fixed header: the list under it stays where it is (#42754).
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import type { WorkbenchController } from "./useWorkbenchController";

export function RegionAdoptButton({ regionId, controller }: { regionId: string; controller: WorkbenchController }) {
  const { layout, status, adoption, overallAdoption } = controller;
  const region = adoption.serverRegionsById.get(regionId);
  if (!region || region.safeCount === 0 || !layout.publicWritable || overallAdoption.dismissed) return null;
  const customCount = region.overrideCount + region.dormantCount;
  const label = [
    t("settings-ui-layout.adopt_banner_title", { count: region.totalChanges }),
    t("settings-ui-layout.adopt_banner_safe", { count: region.safeCount }),
    ...(customCount > 0 ? [t("settings-ui-layout.adopt_banner_custom_kept", { count: customCount })] : []),
  ].join(" · ");
  return (
    <button
      type="button"
      className="uil-region-adopt-btn"
      data-testid="uil-region-adopt-trigger"
      data-adopt-trigger={regionId}
      aria-haspopup="dialog"
      aria-label={label}
      title={label}
      disabled={!status.canWritePlacements}
      onClick={() => adoption.expand(regionId)}
    >
      <Icon name="spark" size={12} stroke={1.9} />
      <span>{region.totalChanges}</span>
    </button>
  );
}
