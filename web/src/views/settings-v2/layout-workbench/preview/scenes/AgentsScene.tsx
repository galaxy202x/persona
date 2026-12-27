// Pure Agents directory preview scene (lazy-loaded on scene selection).
// Mirrors the live Agents directory header (`core/agents.directory-actions`),
// active agent list with attached context menu (`core/agents.row-menu`),
// and compact history bar (`core/agents.history-actions`).
import { useEffect, useState } from "react";
import { t } from "../../../../../i18n";
import { cx } from "../../../../../ui/atoms";
import { Icon } from "../../../../../ui/icons";
import { MenuRowFace, menuRowClass } from "../../../../SidebarLazyAtoms";
import {
  AGENT_FILTER_GROUP_CLASS,
  AgentDirectoryRowShell,
  AgentFilterChipFace,
  agentFilterChipClass,
} from "../../../../agents/AgentsAtoms";
import type { ResolvedWorkbenchItem, ResolvedWorkbenchRegion } from "../../../interface-layout-model";
import {
  createPickItem,
  PreviewZone,
  realButtonClass,
  type PreviewSceneCommonProps,
} from "../previewShared";

const DIR_REGION = "core/agents.directory-actions";
const ROW_MENU_REGION = "core/agents.row-menu";
const HISTORY_REGION = "core/agents.history-actions";

const DANGER_AGENT_IDS = new Set([
  "protected/agents.row-stop",
  "core/agents.row-delete",
]);

// `directory-terminal-history` has no More menu on Web, so limit never collapses it.
const DIR_LIMIT_EXEMPT_IDS = new Set([
  "core/agents.directory-terminal-history",
]);

const ROW_MENU_DEFAULT_VISIBLE = 5;

type EntryPresentation = "directory" | "bar-quiet" | "menu-row";

interface PartitionedRegion {
  exposed: ResolvedWorkbenchItem[];
  tucked: ResolvedWorkbenchItem[];
  overflowCount: number;
}

function partitionAgentsRegion(
  region: ResolvedWorkbenchRegion | undefined,
  showHidden: boolean,
): PartitionedRegion {
  if (!region) return { exposed: [], tucked: [], overflowCount: 0 };
  const allShown = region.items.filter((e) => e.visibility !== "hidden" || showHidden);
  const limit = region.limit;
  const protectedShown = allShown.filter((e) => e.item.hostProtected);
  const exemptShown = region.region.id === DIR_REGION
    ? allShown.filter((e) => !e.item.hostProtected && e.visibility === "pinned" && DIR_LIMIT_EXEMPT_IDS.has(e.item.id))
    : [];
  const optionalShown = allShown.filter((e) => !e.item.hostProtected && !exemptShown.includes(e));
  // Only non-exempt pinned actions spend the exposed-prefix budget, matching projectAgentsDirectory (#42331).
  // Entries explicitly in More keep their own visibility and never crowd out a pinned item;
  // an explicit zero (unlike an absent limit) spills the whole pinned prefix, while
  // `directory-terminal-history` neither collapses under limit nor spends a limit slot.
  let pinnedSeen = 0;
  const exposedOptional = optionalShown.filter((entry) => {
    if (entry.visibility !== "pinned") return true;
    return limit === undefined || pinnedSeen++ < limit;
  });
  const overflowCount = limit === undefined
    ? 0
    : optionalShown.filter((e) => e.visibility === "pinned").length
      - optionalShown.filter((e) => e.visibility === "pinned" && exposedOptional.includes(e)).length;

  const exposed: ResolvedWorkbenchItem[] = [...protectedShown];
  const spilled: ResolvedWorkbenchItem[] = [];
  const more: ResolvedWorkbenchItem[] = [];
  for (const entry of allShown) {
    if (entry.item.hostProtected) continue;
    if (entry.visibility === "more") {
      more.push(entry);
    } else if (exemptShown.includes(entry) || exposedOptional.includes(entry)) {
      exposed.push(entry);
    } else {
      spilled.push(entry);
    }
  }
  return { exposed, tucked: spilled.concat(more), overflowCount };
}

function orderDangerLast(entries: readonly ResolvedWorkbenchItem[]): ResolvedWorkbenchItem[] {
  const normal: ResolvedWorkbenchItem[] = [];
  const danger: ResolvedWorkbenchItem[] = [];
  for (const entry of entries) {
    if (DANGER_AGENT_IDS.has(entry.item.id)) danger.push(entry);
    else normal.push(entry);
  }
  return normal.concat(danger);
}

const QUIET_BAR_BTN_CLASS =
  "inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-1.5 text-label font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink";

const DANGER_QUIET_BTN_CLASS =
  "inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-1.5 text-label font-medium whitespace-nowrap text-red transition-colors duration-150 hover:bg-red/10";

const SEARCH_PILL_CLASS =
  "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-control border border-line bg-inset/80 px-2.5 text-label text-ink-3 whitespace-nowrap transition-colors duration-150 hover:bg-hover hover:text-ink";

const MORE_TRIGGER_CLASS =
  "inline-flex h-7 shrink-0 items-center justify-center gap-1 rounded-control px-2 text-label font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink";

export function AgentsScene({
  formFactor,
  regionsById,
  activeRegionId,
  focusedItemId,
  showHidden,
  onSelectZone,
  onSelectItem,
}: PreviewSceneCommonProps) {
  const [openMenu, setOpenMenu] = useState<string | null>(null);
  const [rowMenuExpanded, setRowMenuExpanded] = useState(false);
  const pickItem = createPickItem(onSelectItem);
  const isCompact = formFactor === "compact";

  useEffect(() => {
    if (!openMenu) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpenMenu(null);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [openMenu]);

  const toggleExpanded = (menuKey: string) => (e: React.MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation();
    if (menuKey === ROW_MENU_REGION) {
      onSelectZone(ROW_MENU_REGION, null);
      setRowMenuExpanded((prev) => !prev);
      return;
    }
    onSelectZone(menuKey, null);
    setOpenMenu((prev) => (prev === menuKey ? null : menuKey));
  };

  const renderEntryControl = (
    regionId: string,
    entry: ResolvedWorkbenchItem,
    presentation: EntryPresentation,
    extraClassName?: string,
  ) => {
    const id = entry.item.id;
    const isDanger = DANGER_AGENT_IDS.has(id);
    const isFilter = presentation === "directory" && id === "core/agents.directory-filters";
    const isSearch = presentation === "directory" && id === "core/agents.directory-search";
    const isNewAgent = presentation === "directory" && id === "core/agents.directory-new-agent";

    let className: string;
    if (presentation === "menu-row") {
      className = menuRowClass({
        danger: isDanger,
        className: cx("h-7 px-2 text-label", isDanger && "hover:bg-red/10", extraClassName),
      });
    } else if (isFilter) {
      className = cx(AGENT_FILTER_GROUP_CLASS, "px-1 py-0.5", extraClassName);
    } else if (isSearch) {
      className = cx(SEARCH_PILL_CLASS, extraClassName);
    } else if (isNewAgent) {
      className = cx(realButtonClass("primary"), extraClassName);
    } else if (isDanger) {
      className = cx(DANGER_QUIET_BTN_CLASS, extraClassName);
    } else {
      className = cx(QUIET_BAR_BTN_CLASS, extraClassName);
    }

    return (
      <button
        key={entry.item.id}
        type="button"
        role={presentation === "menu-row" ? "menuitem" : undefined}
        className={className}
        data-ui-placement={entry.item.id}
        data-ui-protected={entry.item.hostProtected ? "true" : undefined}
        data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
        data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
        onClick={pickItem(regionId, entry.item.id)}
      >
        {presentation === "menu-row" ? (
          <MenuRowFace icon={entry.item.icon} label={t(entry.item.titleKey)} danger={isDanger} />
        ) : isFilter ? (
          <>
            <span className={agentFilterChipClass(true)}>
              <AgentFilterChipFace label={t("agentspage.dir_filter_all")} />
            </span>
            <span className={agentFilterChipClass(false)}>
              <AgentFilterChipFace label={t("lib-state-labels.needs_you")} count={1} urgent />
            </span>
          </>
        ) : (
          <>
            <Icon
              name={entry.item.icon}
              size={13}
              className={cx("shrink-0", !isNewAgent && !isDanger && "text-ink-3")}
            />
            <span className="truncate">{t(entry.item.titleKey)}</span>
          </>
        )}
      </button>
    );
  };

  const renderMenuList = (regionId: string, entries: readonly ResolvedWorkbenchItem[]) => {
    const ordered = orderDangerLast(entries);
    const firstDangerIdx = ordered.findIndex((e) => DANGER_AGENT_IDS.has(e.item.id));
    return ordered.map((entry, idx) => (
      <div key={entry.item.id}>
        {firstDangerIdx > 0 && idx === firstDangerIdx && (
          <div className="mx-1 my-1 h-px bg-line" aria-hidden="true" />
        )}
        {renderEntryControl(regionId, entry, "menu-row")}
      </div>
    ));
  };

  // 1. Directory Header (`core/agents.directory-actions`)
  const dirRegion = regionsById.get(DIR_REGION);
  const dir = partitionAgentsRegion(dirRegion, showHidden);
  const dirLeadIds = new Set(["core/agents.directory-filters", "core/agents.directory-search"]);
  const dirLead = dir.exposed.filter((e) => dirLeadIds.has(e.item.id));
  const dirPrimary = dir.exposed.filter((e) => e.item.id === "core/agents.directory-new-agent");
  const dirSecondary = dir.exposed.filter(
    (e) => !dirLeadIds.has(e.item.id) && e.item.id !== "core/agents.directory-new-agent",
  );
  const dirMenuOpen = openMenu === DIR_REGION && dir.tucked.length > 0;

  // 2. Active Agent Row + Attached Context Menu (`core/agents.row-menu`)
  const rowRegion = regionsById.get(ROW_MENU_REGION);
  const row = partitionAgentsRegion(rowRegion, showHidden);
  const rowExposedNormal = row.exposed.filter((e) => !DANGER_AGENT_IDS.has(e.item.id));
  const rowExposedDanger = row.exposed.filter((e) => DANGER_AGENT_IDS.has(e.item.id));
  const rowTuckedNormal = row.tucked.filter((e) => !DANGER_AGENT_IDS.has(e.item.id));
  const rowTuckedDanger = row.tucked.filter((e) => DANGER_AGENT_IDS.has(e.item.id));
  const rowDangerEntries = rowExposedDanger.concat(rowTuckedDanger);
  // Keep the attached context menu realistically populated yet compact: show pinned/ghost rows first,
  // fill up to 5 regular rows from `more` in resting state, and fold the rest under "More actions".
  const rowPreviewTake = Math.max(0, ROW_MENU_DEFAULT_VISIBLE - rowExposedNormal.length);
  const rowPrimaryNormal = rowExposedNormal.concat(rowTuckedNormal.slice(0, rowPreviewTake));
  const rowFoldedNormal = rowTuckedNormal.slice(rowPreviewTake);
  const rowFocusInFolded = Boolean(
    focusedItemId && rowFoldedNormal.some((e) => e.item.id === focusedItemId),
  );
  const rowShowFolded = rowMenuExpanded || rowFocusInFolded;

  // 3. History & Archive Bar (`core/agents.history-actions`)
  const historyResolved = regionsById.get(HISTORY_REGION);
  const historyRegion = historyResolved?.leftOut ? undefined : historyResolved;
  const history = partitionAgentsRegion(historyRegion, showHidden);
  const historyMenuOpen = openMenu === HISTORY_REGION && history.tucked.length > 0;

  return (
    <div
      className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-page text-ink"
      data-testid="uil-preview-agents"
      data-compact={isCompact ? "true" : undefined}
    >
      {/* Top: Real Agents Directory Header */}
      {dirRegion && (
        <PreviewZone
          regionId={DIR_REGION}
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className={cx("shrink-0 border-b border-line bg-page", dirMenuOpen && "z-30")}
        >
          <header
            className={cx(
              "flex flex-wrap items-center justify-between gap-2",
              isCompact ? "px-3 py-2" : "min-h-12 px-5 py-2",
            )}
          >
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <div className="inline-flex shrink-0 items-center gap-1.5">
                <span
                  aria-hidden="true"
                  className="flex size-6 shrink-0 items-center justify-center rounded-control bg-field text-accent-ink"
                >
                  <Icon name="agent" size={13} />
                </span>
                <h3 className="m-0 text-card-title font-semibold whitespace-nowrap text-ink">
                  {t("settings-ui-layout.scene_agents")}
                </h3>
              </div>
              {dirLead.map((entry) => renderEntryControl(DIR_REGION, entry, "directory"))}
            </div>

            <div className="flex flex-wrap items-center justify-end gap-1">
              {dirSecondary.map((entry) => renderEntryControl(DIR_REGION, entry, "directory"))}
              {dirPrimary.map((entry) => renderEntryControl(DIR_REGION, entry, "directory"))}
              {dir.tucked.length > 0 && (
                <div className="relative">
                  <button
                    type="button"
                    aria-label={t("settings-ui-layout.item_header_more")}
                    aria-haspopup="menu"
                    aria-expanded={dirMenuOpen}
                    data-testid="uil-agents-dir-more"
                    className={cx(MORE_TRIGGER_CLASS, dirMenuOpen && "bg-hover text-ink")}
                    onClick={toggleExpanded(DIR_REGION)}
                  >
                    <Icon name="more" size={14} />
                    {dir.overflowCount > 0 && (
                      <span className="text-submeta tabular-nums text-ink-3">+{dir.overflowCount}</span>
                    )}
                  </button>
                  {dirMenuOpen && (
                    <div
                      role="menu"
                      data-testid="uil-agents-dir-menu"
                      className="absolute top-full right-0 z-50 mt-1.5 flex min-w-52 flex-col rounded-card border border-line bg-surface p-1.5 shadow-overlay"
                    >
                      {renderMenuList(DIR_REGION, dir.tucked)}
                    </div>
                  )}
                </div>
              )}
            </div>
          </header>
        </PreviewZone>
      )}

      {/* Main Pure Agents Directory: Running Sessions + Attached Row Menu + Compact History */}
      <div
        className={cx(
          "min-h-0 flex-1 overflow-y-auto",
          isCompact ? "p-3 pb-8" : "px-6 py-5 pb-8",
        )}
      >
        <div className="mx-auto flex w-full max-w-4xl flex-col gap-5">
          {/* Active Agents List + Attached Floating Context Menu */}
          {rowRegion && (
            <PreviewZone
              regionId={ROW_MENU_REGION}
              leftOut={rowRegion.leftOut}
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className="relative flex flex-col gap-2"
            >
              <AgentDirectoryRowShell
                active={activeRegionId === ROW_MENU_REGION}
                avatar={
                  <span className="flex size-8 items-center justify-center rounded-full bg-field text-accent-ink">
                    <Icon name="robot" size={15} />
                  </span>
                }
                title="Claude Code · feat/staged-new-agent"
                state="working"
                meta={
                  <>
                    <span className="inline-flex items-center gap-1">
                      <Icon name="machine" size={12} className="shrink-0 text-ink-3" />
                      <span>macbook-pro</span>
                    </span>
                    <span className="font-mono text-submeta text-ink-3">~/workspace/persona</span>
                  </>
                }
                trailing={!rowRegion.leftOut && (
                  <span
                    aria-hidden="true"
                    className="flex size-7 items-center justify-center rounded-control bg-hover text-ink"
                  >
                    <Icon name="more" size={14} />
                  </span>
                )}
              />

              {/* Background sibling rows on desktop so the attached context menu reads like a real list overlay */}
              <div className="relative">
                {(!isCompact || rowRegion.leftOut) && (
                  <div aria-hidden="true" className={cx("pointer-events-none flex flex-col gap-2", !rowRegion.leftOut && "opacity-70")}>
                    <AgentDirectoryRowShell
                      avatar={
                        <span className="flex size-8 items-center justify-center rounded-full bg-field text-ink-2">
                          <Icon name="terminal" size={14} />
                        </span>
                      }
                      title="Codex · fix/workspace-sync"
                      state="idle"
                      meta={
                        <>
                          <span className="inline-flex items-center gap-1">
                            <Icon name="machine" size={12} className="shrink-0 text-ink-3" />
                            <span>macbook-pro</span>
                          </span>
                          <span className="font-mono text-submeta text-ink-3">~/workspace/persona</span>
                        </>
                      }
                    />
                    <AgentDirectoryRowShell
                      avatar={
                        <span className="flex size-8 items-center justify-center rounded-full bg-field text-ink-2">
                          <Icon name="robot" size={15} />
                        </span>
                      }
                      title="Claude Code · docs/release-notes"
                      state="needs_you"
                      meta={
                        <>
                          <span className="inline-flex items-center gap-1">
                            <Icon name="machine" size={12} className="shrink-0 text-ink-3" />
                            <span>studio-mac</span>
                          </span>
                          <span className="font-mono text-submeta text-ink-3">~/workspace/docs</span>
                        </>
                      }
                    />
                  </div>
                )}

                {/* Attached right-click / row overflow context menu */}
                {!rowRegion.leftOut && <div
                  role="menu"
                  data-testid="uil-agents-row-context-menu"
                  className={cx(
                    "flex flex-col rounded-card border border-line bg-surface p-1.5 shadow-overlay",
                    isCompact ? "w-full" : "relative z-20 -mt-32 ml-auto w-60",
                  )}
                >
                  {rowPrimaryNormal.map((entry) =>
                    renderEntryControl(ROW_MENU_REGION, entry, "menu-row"),
                  )}
                  {rowFoldedNormal.length > 0 && (
                    <>
                      <button
                        type="button"
                        aria-expanded={rowShowFolded}
                        data-testid="uil-agents-row-more-toggle"
                        className={menuRowClass({
                          dim: true,
                          className: "h-7 px-2 text-label",
                        })}
                        onClick={toggleExpanded(ROW_MENU_REGION)}
                      >
                        <Icon name="more" size={13} className="shrink-0 text-ink-3" />
                        <span className="min-w-0 flex-1 truncate">
                          {t("settings-ui-layout.sample_agents_more_actions")}
                        </span>
                        <span className="shrink-0 text-submeta tabular-nums text-ink-3">
                          +{rowFoldedNormal.length}
                        </span>
                        <Icon
                          name="chevron"
                          size={11}
                          className={cx(
                            "shrink-0 text-ink-3 transition-transform duration-150",
                            !rowShowFolded && "-rotate-90",
                          )}
                        />
                      </button>
                      {rowShowFolded &&
                        rowFoldedNormal.map((entry) =>
                          renderEntryControl(ROW_MENU_REGION, entry, "menu-row"),
                        )}
                    </>
                  )}
                  {rowDangerEntries.length > 0 && (
                    <>
                      {(rowPrimaryNormal.length > 0 || rowFoldedNormal.length > 0) && (
                        <div className="mx-1 my-1 h-px bg-line" aria-hidden="true" />
                      )}
                      {rowDangerEntries.map((entry) =>
                        renderEntryControl(ROW_MENU_REGION, entry, "menu-row"),
                      )}
                    </>
                  )}
                </div>}
              </div>
            </PreviewZone>
          )}

          {/* Compact History & Archive Bar */}
          {historyRegion && (
            <PreviewZone
              regionId={HISTORY_REGION}
              activeRegionId={activeRegionId}
              focusedItemId={focusedItemId}
              onSelectZone={onSelectZone}
              className={cx(
                "flex flex-col rounded-card border border-line bg-surface shadow-card",
                historyMenuOpen && "z-30",
              )}
            >
              <div className="flex flex-wrap items-center justify-between gap-1.5 px-3.5 py-2.5">
                <div className="flex min-w-0 items-center gap-1.5 text-label font-semibold text-ink">
                  <Icon name="history" size={13} className="shrink-0 text-ink-3" />
                  <span className="truncate">{t("agentspage.dir_history")}</span>
                </div>
                <div className="flex flex-wrap items-center gap-0.5">
                  {history.exposed.map((entry) =>
                    renderEntryControl(HISTORY_REGION, entry, "bar-quiet"),
                  )}
                  {history.tucked.length > 0 && (
                    <div className="relative">
                      <button
                        type="button"
                        aria-label={t("settings-ui-layout.item_header_more")}
                        aria-haspopup="menu"
                        aria-expanded={historyMenuOpen}
                        data-testid="uil-agents-history-more"
                        className={cx(MORE_TRIGGER_CLASS, historyMenuOpen && "bg-hover text-ink")}
                        onClick={toggleExpanded(HISTORY_REGION)}
                      >
                        <Icon name="more" size={14} />
                      </button>
                      {historyMenuOpen && (
                        <div
                          role="menu"
                          data-testid="uil-agents-history-menu"
                          className="absolute right-0 bottom-full z-50 mb-1.5 flex min-w-48 flex-col rounded-card border border-line bg-surface p-1.5 shadow-overlay"
                        >
                          {renderMenuList(HISTORY_REGION, history.tucked)}
                        </div>
                      )}
                    </div>
                  )}
                </div>
              </div>
              <div
                aria-hidden="true"
                className="flex items-center justify-between gap-2 border-t border-line px-3.5 py-2.5 text-submeta text-ink-3"
              >
                <span className="flex min-w-0 items-center gap-2">
                  <Icon name="check" size={12} className="shrink-0 text-green" />
                  <span className="truncate font-medium text-ink-2">
                    {t("settings-ui-layout.sample_agents_history_title")}
                  </span>
                </span>
                <span className="shrink-0 whitespace-nowrap">
                  {t("settings-ui-layout.sample_agents_history_meta")}
                </span>
              </div>
            </PreviewZone>
          )}
        </div>
      </div>
    </div>
  );
}
