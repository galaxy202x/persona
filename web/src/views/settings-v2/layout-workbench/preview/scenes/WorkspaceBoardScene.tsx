// Pure Workspace Board preview scene (`core/agents.workspace-board-toolbar` + `core/agents.worktree-actions`).
// Renders a dedicated two-column Kanban board (single-column on compact) with a governed toolbar
// and an active Git Worktree card featuring an attached context menu (regular + restrained danger rows).
import { useEffect, useState } from "react";
import { t } from "../../../../../i18n";
import { cx, StatePill } from "../../../../../ui/atoms";
import { Icon } from "../../../../../ui/icons";
import { MenuRowFace, menuRowClass } from "../../../../SidebarLazyAtoms";
import { WorkspaceBoardCardAtom } from "../../../../agents/AgentsAtoms";
import type { ResolvedWorkbenchItem } from "../../../interface-layout-model";
import {
  createPickItem,
  entryOf,
  PreviewZone,
  visibleForBar,
  type PreviewSceneCommonProps,
} from "../previewShared";

const BOARD_REGION = "core/agents.workspace-board-toolbar";
const WORKTREE_REGION = "core/agents.worktree-actions";

const DANGER_WORKTREE_IDS = new Set([
  "core/agents.worktree-close",
  "core/agents.worktree-delete",
  "core/agents.worktree-close-space",
]);

const QUIET_BAR_BTN_CLASS =
  "inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-2 text-label font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink";

const DANGER_QUIET_BTN_CLASS =
  "inline-flex h-7 shrink-0 items-center gap-1 rounded-control px-2 text-label font-medium whitespace-nowrap text-red transition-colors duration-150 hover:bg-red/10";

const MORE_TRIGGER_CLASS =
  "inline-flex h-7 shrink-0 items-center justify-center gap-1 rounded-control px-2 text-label font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink";

export function WorkspaceBoardScene({
  formFactor,
  regionsById,
  activeRegionId,
  focusedItemId,
  showHidden,
  onSelectZone,
  onSelectItem,
}: PreviewSceneCommonProps) {
  const [expanded, setExpanded] = useState(false);
  const pickItem = createPickItem(onSelectItem);
  const isCompact = formFactor === "compact";

  useEffect(() => {
    if (!expanded) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") setExpanded(false);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [expanded]);

  const boardRegion = regionsById.get("core/agents.workspace-board-toolbar")!;
  const worktreeRegion = regionsById.get("core/agents.worktree-actions")!;

  const boardSplit = visibleForBar(boardRegion.items, showHidden, boardRegion.limit);
  const wtSplit = visibleForBar(worktreeRegion.items, showHidden, worktreeRegion.limit);

  const boardOverflowCount =
    boardRegion.limit === undefined
      ? 0
      : Math.max(
          0,
          boardRegion.items.filter((e) => !e.item.hostProtected && e.visibility === "pinned").length -
            boardRegion.limit,
        );

  const boardOverflowIds = new Set(boardSplit.overflow.map((e) => e.item.id));
  const wtOverflowIds = new Set(wtSplit.overflow.map((e) => e.item.id));

  const boardSelect = entryOf(boardRegion, "core/agents.board-select");
  const boardMove = entryOf(boardRegion, "core/agents.board-move");
  const boardPin = entryOf(boardRegion, "core/agents.board-pin");
  const boardRename = entryOf(boardRegion, "core/agents.board-rename");
  const boardReorder = entryOf(boardRegion, "core/agents.board-reorder");

  const wtOpen = entryOf(worktreeRegion, "core/agents.worktree-open");
  const wtNewAgent = entryOf(worktreeRegion, "core/agents.worktree-new-agent");
  const wtNewChild = entryOf(worktreeRegion, "core/agents.worktree-new-child");
  const wtGroups = entryOf(worktreeRegion, "core/agents.worktree-project-groups");
  const wtRename = entryOf(worktreeRegion, "core/agents.worktree-rename");
  const wtCopyName = entryOf(worktreeRegion, "core/agents.worktree-copy-name");
  const wtCopyPath = entryOf(worktreeRegion, "core/agents.worktree-copy-path");
  const wtParent = entryOf(worktreeRegion, "core/agents.worktree-parent");
  const wtClose = entryOf(worktreeRegion, "core/agents.worktree-close");
  const wtDelete = entryOf(worktreeRegion, "core/agents.worktree-delete");
  const wtCloseSpace = entryOf(worktreeRegion, "core/agents.worktree-close-space");

  const shown = (entry: ResolvedWorkbenchItem | undefined): boolean =>
    Boolean(entry && (boardOverflowIds.has(entry.item.id) || wtOverflowIds.has(entry.item.id)));

  const hasWtNormalInMenu = wtSplit.overflow.some((e) => !DANGER_WORKTREE_IDS.has(e.item.id));
  const hasWtDangerInMenu = wtSplit.overflow.some((e) => DANGER_WORKTREE_IDS.has(e.item.id));
  const boardMenuOpen = expanded && boardSplit.overflow.length > 0;

  const toggleExpanded = (e: React.MouseEvent<HTMLButtonElement>) => {
    e.stopPropagation();
    onSelectZone(BOARD_REGION, null);
    setExpanded((prev) => !prev);
  };

  return (
    <div
      className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-page text-ink"
      data-testid="uil-preview-workspace-board"
      data-compact={isCompact ? "true" : undefined}
    >
      {/* Top: Governed Workspace Board Header & Toolbar */}
      {boardRegion && (
        <PreviewZone
          regionId={BOARD_REGION}
          activeRegionId={activeRegionId}
          focusedItemId={focusedItemId}
          onSelectZone={onSelectZone}
          className={cx("shrink-0 border-b border-line bg-page", boardMenuOpen && "z-30")}
        >
          <header
            className={cx(
              "flex flex-wrap items-center justify-between gap-2",
              isCompact ? "px-3 py-2" : "min-h-12 px-5 py-2",
            )}
          >
            <div className="flex min-w-0 items-center gap-2">
              <span
                aria-hidden="true"
                className="flex size-6 shrink-0 items-center justify-center rounded-control bg-field text-accent-ink"
              >
                <Icon name="grid" size={13} />
              </span>
              <h3 className="m-0 truncate text-card-title font-semibold text-ink">
                {t("workspaceboard.title")}
              </h3>
              {!isCompact && (
                <div
                  aria-hidden="true"
                  className="inline-flex items-center rounded-full bg-inset p-0.5 text-submeta shadow-hairline"
                >
                  <span className="rounded-full bg-surface px-2 py-0.5 font-medium text-ink shadow-btn">
                    {t("workspaceboard.view_manual")}
                  </span>
                  <span className="px-2 py-0.5 text-ink-3">{t("workspaceboard.view_auto")}</span>
                </div>
              )}
            </div>

            <div className="flex shrink-0 flex-wrap items-center gap-1">
              {boardSplit.exposed.map((entry) => (
                <button
                  key={entry.item.id}
                  type="button"
                  className={QUIET_BAR_BTN_CLASS}
                  data-ui-placement={entry.item.id}
                  data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                  data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                  data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                  onClick={pickItem(BOARD_REGION, entry.item.id)}
                >
                  <Icon name={entry.item.icon} size={13} className="shrink-0 text-ink-3" />
                  <span className="truncate">{t(entry.item.titleKey)}</span>
                </button>
              ))}

              {boardSplit.overflow.length > 0 && (
                <div className="relative">
                  <button
                    type="button"
                    aria-label={t("settings-ui-layout.item_header_more")}
                    aria-haspopup="menu"
                    aria-expanded={boardMenuOpen}
                    data-testid="uil-board-toolbar-more"
                    className={cx(MORE_TRIGGER_CLASS, boardMenuOpen && "bg-hover text-ink")}
                    onClick={toggleExpanded}
                  >
                    <Icon name="more" size={14} />
                    {boardOverflowCount > 0 && (
                      <span className="text-submeta tabular-nums text-ink-3">+{boardOverflowCount}</span>
                    )}
                  </button>
                  {boardMenuOpen && (
                    <div
                      role="menu"
                      data-testid="uil-board-toolbar-menu"
                      className="absolute top-full right-0 z-50 mt-1.5 flex min-w-52 flex-col rounded-card border border-line bg-surface p-1.5 shadow-overlay"
                    >
                      {shown(boardSelect) && (
                        <button
                          type="button"
                          role="menuitem"
                          className={menuRowClass({ className: "h-7 px-2 text-label" })}
                          data-ui-placement="core/agents.board-select"
                          data-ui-focused={focusedItemId === "core/agents.board-select" ? "true" : undefined}
                          onClick={pickItem("core/agents.workspace-board-toolbar", "core/agents.board-select")}
                        >
                          <MenuRowFace icon={boardSelect!.item.icon} label={t(boardSelect!.item.titleKey)} />
                        </button>
                      )}
                      {shown(boardMove) && (
                        <button
                          type="button"
                          role="menuitem"
                          className={menuRowClass({ className: "h-7 px-2 text-label" })}
                          data-ui-placement="core/agents.board-move"
                          data-ui-focused={focusedItemId === "core/agents.board-move" ? "true" : undefined}
                          onClick={pickItem("core/agents.workspace-board-toolbar", "core/agents.board-move")}
                        >
                          <MenuRowFace icon={boardMove!.item.icon} label={t(boardMove!.item.titleKey)} />
                        </button>
                      )}
                      {shown(boardPin) && (
                        <button
                          type="button"
                          role="menuitem"
                          className={menuRowClass({ className: "h-7 px-2 text-label" })}
                          data-ui-placement="core/agents.board-pin"
                          data-ui-focused={focusedItemId === "core/agents.board-pin" ? "true" : undefined}
                          onClick={pickItem("core/agents.workspace-board-toolbar", "core/agents.board-pin")}
                        >
                          <MenuRowFace icon={boardPin!.item.icon} label={t(boardPin!.item.titleKey)} />
                        </button>
                      )}
                      {shown(boardRename) && (
                        <button
                          type="button"
                          role="menuitem"
                          className={menuRowClass({ className: "h-7 px-2 text-label" })}
                          data-ui-placement="core/agents.board-rename"
                          data-ui-focused={focusedItemId === "core/agents.board-rename" ? "true" : undefined}
                          onClick={pickItem("core/agents.workspace-board-toolbar", "core/agents.board-rename")}
                        >
                          <MenuRowFace icon={boardRename!.item.icon} label={t(boardRename!.item.titleKey)} />
                        </button>
                      )}
                      {shown(boardReorder) && (
                        <button
                          type="button"
                          role="menuitem"
                          className={menuRowClass({ className: "h-7 px-2 text-label" })}
                          data-ui-placement="core/agents.board-reorder"
                          data-ui-focused={focusedItemId === "core/agents.board-reorder" ? "true" : undefined}
                          onClick={pickItem("core/agents.workspace-board-toolbar", "core/agents.board-reorder")}
                        >
                          <MenuRowFace icon={boardReorder!.item.icon} label={t(boardReorder!.item.titleKey)} />
                        </button>
                      )}
                    </div>
                  )}
                </div>
              )}
            </div>
          </header>
        </PreviewZone>
      )}

      {/* Main Kanban Columns */}
      <div
        className={cx(
          "min-h-0 flex-1 overflow-y-auto",
          isCompact ? "p-3 pb-8" : "px-5 py-4 pb-8",
        )}
      >
        <div className={cx("grid items-start gap-4", isCompact ? "grid-cols-1" : "grid-cols-2")}>
          {/* Column 1: Working (with active Git Worktree card + attached menu) */}
          <section className="flex min-w-0 flex-col gap-3 rounded-card border border-line/70 bg-inset/50 p-3">
            <div aria-hidden="true" className="flex items-center justify-between px-0.5">
              <span className="flex items-center gap-1.5 text-label font-semibold text-ink">
                <span className="size-2 rounded-full bg-green" />
                <span>{t("lib-state-labels.working")}</span>
              </span>
              <span className="rounded-chip bg-field px-1.5 py-px text-submeta tabular-nums text-ink-3">2</span>
            </div>

            {worktreeRegion && (
              <PreviewZone
                regionId={WORKTREE_REGION}
                activeRegionId={activeRegionId}
                focusedItemId={focusedItemId}
                onSelectZone={onSelectZone}
                className="flex flex-col gap-2"
              >
                <WorkspaceBoardCardAtom
                  title="feat/ui-layout-atoms"
                  cwd="git worktree · ~/workspace/persona"
                  pinned
                  selected={activeRegionId === WORKTREE_REGION}
                  trailing={
                    <span
                      aria-hidden="true"
                      className="flex size-7 shrink-0 items-center justify-center rounded-control bg-hover text-ink"
                    >
                      <Icon name="more" size={14} />
                    </span>
                  }
                  footer={
                    <div className="flex w-full flex-col gap-2">
                      <div aria-hidden="true" className="flex items-center gap-2 text-submeta text-ink-3">
                        <StatePill state="working" />
                        <span>macbook-pro</span>
                      </div>
                      {wtSplit.exposed.length > 0 && (
                        <div className="flex w-full flex-wrap items-center gap-1 border-t border-line pt-2">
                          {wtSplit.exposed.map((entry) => (
                            <button
                              key={entry.item.id}
                              type="button"
                              className={
                                DANGER_WORKTREE_IDS.has(entry.item.id)
                                  ? DANGER_QUIET_BTN_CLASS
                                  : QUIET_BAR_BTN_CLASS
                              }
                              data-ui-placement={entry.item.id}
                              data-ui-protected={entry.item.hostProtected ? "true" : undefined}
                              data-ui-focused={focusedItemId === entry.item.id ? "true" : undefined}
                              data-ui-ghost={showHidden && entry.visibility === "hidden" ? "true" : undefined}
                              onClick={pickItem(WORKTREE_REGION, entry.item.id)}
                            >
                              <Icon
                                name={entry.item.icon}
                                size={13}
                                className={cx("shrink-0", !DANGER_WORKTREE_IDS.has(entry.item.id) && "text-ink-3")}
                              />
                              <span className="truncate">{t(entry.item.titleKey)}</span>
                            </button>
                          ))}
                        </div>
                      )}
                    </div>
                  }
                />

                {/* Attached Worktree Context Menu (open by default for direct 1-click governance) */}
                {wtSplit.overflow.length > 0 && (
                  <div
                    role="menu"
                    data-testid="uil-worktree-context-menu"
                    className={cx(
                      "flex flex-col rounded-card border border-line bg-surface p-1.5 shadow-overlay",
                      isCompact ? "w-full" : "ml-auto w-60",
                    )}
                  >
                    {shown(wtOpen) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ className: "h-7 px-2 text-label" })}
                        data-ui-placement="core/agents.worktree-open"
                        data-ui-focused={focusedItemId === "core/agents.worktree-open" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-open")}
                      >
                        <MenuRowFace icon={wtOpen!.item.icon} label={t(wtOpen!.item.titleKey)} />
                      </button>
                    )}
                    {shown(wtNewAgent) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ className: "h-7 px-2 text-label" })}
                        data-ui-placement="core/agents.worktree-new-agent"
                        data-ui-focused={focusedItemId === "core/agents.worktree-new-agent" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-new-agent")}
                      >
                        <MenuRowFace icon={wtNewAgent!.item.icon} label={t(wtNewAgent!.item.titleKey)} />
                      </button>
                    )}
                    {shown(wtNewChild) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ className: "h-7 px-2 text-label" })}
                        data-ui-placement="core/agents.worktree-new-child"
                        data-ui-focused={focusedItemId === "core/agents.worktree-new-child" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-new-child")}
                      >
                        <MenuRowFace icon={wtNewChild!.item.icon} label={t(wtNewChild!.item.titleKey)} />
                      </button>
                    )}
                    {shown(wtGroups) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ className: "h-7 px-2 text-label" })}
                        data-ui-placement="core/agents.worktree-project-groups"
                        data-ui-focused={focusedItemId === "core/agents.worktree-project-groups" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-project-groups")}
                      >
                        <MenuRowFace icon={wtGroups!.item.icon} label={t(wtGroups!.item.titleKey)} />
                      </button>
                    )}
                    {shown(wtRename) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ className: "h-7 px-2 text-label" })}
                        data-ui-placement="core/agents.worktree-rename"
                        data-ui-focused={focusedItemId === "core/agents.worktree-rename" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-rename")}
                      >
                        <MenuRowFace icon={wtRename!.item.icon} label={t(wtRename!.item.titleKey)} />
                      </button>
                    )}
                    {shown(wtCopyName) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ className: "h-7 px-2 text-label" })}
                        data-ui-placement="core/agents.worktree-copy-name"
                        data-ui-focused={focusedItemId === "core/agents.worktree-copy-name" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-copy-name")}
                      >
                        <MenuRowFace icon={wtCopyName!.item.icon} label={t(wtCopyName!.item.titleKey)} />
                      </button>
                    )}
                    {shown(wtCopyPath) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ className: "h-7 px-2 text-label" })}
                        data-ui-placement="core/agents.worktree-copy-path"
                        data-ui-focused={focusedItemId === "core/agents.worktree-copy-path" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-copy-path")}
                      >
                        <MenuRowFace icon={wtCopyPath!.item.icon} label={t(wtCopyPath!.item.titleKey)} />
                      </button>
                    )}
                    {shown(wtParent) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ className: "h-7 px-2 text-label" })}
                        data-ui-placement="core/agents.worktree-parent"
                        data-ui-focused={focusedItemId === "core/agents.worktree-parent" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-parent")}
                      >
                        <MenuRowFace icon={wtParent!.item.icon} label={t(wtParent!.item.titleKey)} />
                      </button>
                    )}

                    {hasWtNormalInMenu && hasWtDangerInMenu && (
                      <div className="mx-1 my-1 h-px bg-line" aria-hidden="true" />
                    )}

                    {shown(wtClose) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ danger: true, className: "h-7 px-2 text-label hover:bg-red/10" })}
                        data-ui-placement="core/agents.worktree-close"
                        data-ui-focused={focusedItemId === "core/agents.worktree-close" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-close")}
                      >
                        <MenuRowFace icon={wtClose!.item.icon} label={t(wtClose!.item.titleKey)} danger />
                      </button>
                    )}
                    {shown(wtDelete) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ danger: true, className: "h-7 px-2 text-label hover:bg-red/10" })}
                        data-ui-placement="core/agents.worktree-delete"
                        data-ui-focused={focusedItemId === "core/agents.worktree-delete" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-delete")}
                      >
                        <MenuRowFace icon={wtDelete!.item.icon} label={t(wtDelete!.item.titleKey)} danger />
                      </button>
                    )}
                    {shown(wtCloseSpace) && (
                      <button
                        type="button"
                        role="menuitem"
                        className={menuRowClass({ danger: true, className: "h-7 px-2 text-label hover:bg-red/10" })}
                        data-ui-placement="core/agents.worktree-close-space"
                        data-ui-focused={focusedItemId === "core/agents.worktree-close-space" ? "true" : undefined}
                        onClick={pickItem("core/agents.worktree-actions", "core/agents.worktree-close-space")}
                      >
                        <MenuRowFace icon={wtCloseSpace!.item.icon} label={t(wtCloseSpace!.item.titleKey)} danger />
                      </button>
                    )}
                  </div>
                )}
              </PreviewZone>
            )}

            <div aria-hidden="true" className="opacity-75">
              <WorkspaceBoardCardAtom
                title="fix/ws-reconnect"
                cwd="git worktree · ~/workspace/persona"
                footer={
                  <div className="flex items-center gap-2 text-submeta text-ink-3">
                    <StatePill state="working" />
                    <span>studio-mac</span>
                  </div>
                }
              />
            </div>
          </section>

          {/* Column 2: To Review (decorative sibling column for authentic Kanban balance) */}
          <section
            aria-hidden="true"
            className="flex min-w-0 flex-col gap-3 rounded-card border border-line/70 bg-inset/50 p-3"
          >
            <div className="flex items-center justify-between px-0.5">
              <span className="flex items-center gap-1.5 text-label font-semibold text-ink">
                <span className="size-2 rounded-full bg-orange" />
                <span>{t("workspaceboard.auto_lane_review")}</span>
              </span>
              <span className="rounded-chip bg-field px-1.5 py-px text-submeta tabular-nums text-ink-3">2</span>
            </div>

            <WorkspaceBoardCardAtom
              title="feat/staged-new-agent"
              cwd="~/workspace/persona"
              pinned
              footer={
                <div className="flex items-center gap-2 text-submeta text-ink-3">
                  <StatePill state="needs_you" />
                  <span>macbook-pro</span>
                </div>
              }
            />

            <WorkspaceBoardCardAtom
              title="docs/release-checklist"
              cwd="~/workspace/docs"
              footer={
                <div className="flex items-center gap-2 text-submeta text-ink-3">
                  <StatePill state="idle" />
                  <span>studio-mac</span>
                </div>
              }
            />
          </section>
        </div>
      </div>
    </div>
  );
}
