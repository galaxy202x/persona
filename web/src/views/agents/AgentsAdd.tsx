import { useMemo } from "react";
import { t } from "../../i18n";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { PHONE, useMedia } from "../../lib/viewport";
import { IconButton } from "../../ui/atoms";
import { SectionAdd } from "../SectionAdd";
import { AGENTS_DIR_NEW_AGENT, projectAgentsDirectory } from "./agents-directory-placements";

/** The full-page staged composer owns + directly. `className`: the section's + (SectionAdd's), not the header's. */
export function AgentsAdd({ onNewAgent, header = false, className, placementId }: { onNewAgent: () => void; onNavigate?: () => void; header?: boolean; className?: string; placementId?: string }) {
  const menu = { open: onNewAgent };
  const publicPlacements = usePublicUIPlacements();
  const formFactor = useMedia(PHONE) ? "compact" : "regular";
  const projected = useMemo(() => {
    const directory = projectAgentsDirectory(publicPlacements, formFactor);
    return { ...directory, addMenuOrder: directory.addMenuOrder.filter((id) => id === AGENTS_DIR_NEW_AGENT) };
  }, [publicPlacements, formFactor]);

  const items = projected.addMenuOrder;

  return <>
    {items.length > 0 && (header
      ? (
          /* trigger for projected core/agents.directory-actions add menu */
          <IconButton icon="plus" label={t("sidebar.new_agent")} onClick={menu.open} />
        )
      : <SectionAdd label={t("sidebar.new_agent")} onClick={menu.open} className={className} placementId={placementId} />)}
  </>;
}
