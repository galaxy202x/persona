// Settings v2 › Interface Layout Workbench (#28869 Phase 10-5 / 12-2 / 12-3 / 12-6).
// Thin lazy-loaded composition shell backed by layout-workbench controller hooks, modular views,
// scene-lazy preview canvas, unified canvas drag context, single-edit undo toast, and modular stylesheets.
import { Suspense, useCallback, useState } from "react";
import { createPortal } from "react-dom";
import { lazyPage } from "../../lib/lazy-page";
import { useTheme } from "../theme";
import { ControlFloatBar } from "./layout-workbench/ControlFloatBar";
import type { LayoutTransferMode } from "./layout-workbench/LayoutTransferDialog";
import { RegionQuickPopover } from "./layout-workbench/RegionQuickPopover";
import { UndoToast } from "./layout-workbench/UndoToast";
import { useStageScale } from "./layout-workbench/useStageScale";
import { useWorkbenchController } from "./layout-workbench/useWorkbenchController";
import type { InterfaceLayoutPageProps } from "./layout-workbench/useWorkbenchNavigation";
import { HistoryRestoreContext } from "./layout-workbench/useWorkbenchRestore";
import { WorkbenchFeed } from "./layout-workbench/WorkbenchFeed";
import { WorkbenchInspector } from "./layout-workbench/WorkbenchInspector";
import { WorkbenchStage } from "./layout-workbench/WorkbenchStage";
import { WorkbenchToolbar } from "./layout-workbench/WorkbenchToolbar";
import "./interface-layout.css";

const ServerRegionAdoptionDialog = lazyPage(() =>
  import("./layout-workbench/ServerPlanDialogs").then((m) => m.ServerRegionAdoptionDialog),
);

const ServerOverallAdoptionDialog = lazyPage(() =>
  import("./layout-workbench/ServerPlanDialogs").then((m) => m.ServerOverallAdoptionDialog),
);

const ServerPresetApplyDialog = lazyPage(() =>
  import("./layout-workbench/ServerPlanDialogs").then((m) => m.ServerPresetApplyDialog),
);

const LayoutTransferDialog = lazyPage(() =>
  import("./layout-workbench/LayoutTransferDialog").then((m) => m.LayoutTransferDialog),
);

const TimelineWorkbenchScene = lazyPage(() =>
  import("./layout-workbench/BackgroundScene").then((m) => m.TimelineWorkbenchScene),
);

const BackgroundTakeoverDialog = lazyPage(() =>
  import("./layout-workbench/BackgroundTakeoverDialog").then((m) => m.TimelineTakeoverDialog),
);

export type { InterfaceLayoutPageProps } from "./layout-workbench/useWorkbenchNavigation";

export function InterfaceLayoutPage({ onNavigate }: InterfaceLayoutPageProps) {
  const controller = useWorkbenchController({ onNavigate });
  const [transferMode, setTransferMode] = useState<LayoutTransferMode | null>(null);
  const { navigation, layout, sidebar, restore, status, undo, adoption, overallAdoption, preset, timelineTakeover, edits } = controller;
  const {
    formFactor,
    scene,
    fullscreen,
    inspectorOpen,
    showHidden,
    activeRegionId,
    focusedItemId,
    setFloatBar,
    setRegionPopover,
    workbenchRef,
    handleSelectZone,
    handleSelectItem,
  } = navigation;
  const { assistantName, regionsById, shownRegionsById, previewPinnedSavedPrompts } = layout;
  const { navArrangement } = sidebar;
  const { canWritePlacements } = status;

  const liveTheme = useTheme();
  const previewDark =
    liveTheme === "dark" ||
    (liveTheme === "system" &&
      typeof document !== "undefined" &&
      document.documentElement.classList.contains("dark"));

  const handleCanvasInteractStart = useCallback(() => {
    setFloatBar(null);
    setRegionPopover(null);
  }, [setFloatBar, setRegionPopover]);

  const {
    stageViewportRef,
    baseW,
    baseH,
    effectiveScale,
    pan,
    scaledW,
    scaledH,
    zoomPercent,
    isViewModified,
    stepZoom,
    zoomByFactor,
    setPan,
    applyPinchTransform,
    resetView,
  } = useStageScale({
    formFactor,
    fullscreen,
    inspectorOpen,
    scene,
    onInteractStart: handleCanvasInteractStart,
  });

  const handleStageSelectItem = useCallback(
    (regionId: string, itemId: string, anchor: HTMLElement | null) => {
      if (regionId === "core/message.process-blocks" && itemId === "core/message.background-activity") {
        setFloatBar(null);
        setRegionPopover(null);
        navigation.setScene("timeline");
        return;
      }
      handleSelectItem(regionId, itemId, anchor);
    },
    [handleSelectItem, navigation, setFloatBar, setRegionPopover],
  );

  const topbarEl = (
    <WorkbenchToolbar
      controller={controller}
      previewDark={previewDark}
      effectiveScale={effectiveScale}
      zoomPercent={zoomPercent}
      isViewModified={isViewModified}
      onStepZoom={stepZoom}
      onResetView={resetView}
      onOpenTransfer={setTransferMode}
    />
  );

  const stageEl = (
    <WorkbenchStage
      stageViewportRef={stageViewportRef}
      previewDark={previewDark}
      baseW={baseW}
      baseH={baseH}
      effectiveScale={effectiveScale}
      pan={pan}
      scaledW={scaledW}
      scaledH={scaledH}
      zoomPercent={zoomPercent}
      assistantName={assistantName}
      formFactor={formFactor}
      scene={scene}
      regionsById={shownRegionsById}
      navArrangement={navArrangement}
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      showHidden={showHidden}
      pinnedSavedPrompts={previewPinnedSavedPrompts}
      canWritePlacements={canWritePlacements}
      onComposerDrop={edits.handleCanvasComposerDrop}
      onComposerStepOrder={edits.handleComposerStepOrder}
      onComposerSwitchSlot={edits.handleComposerSwitchSlot}
      onPanChange={setPan}
      onZoomByFactor={zoomByFactor}
      onPinchTransform={applyPinchTransform}
      onInteractStart={handleCanvasInteractStart}
      onSelectZone={handleSelectZone}
      onSelectItem={handleStageSelectItem}
    />
  );

  const workbenchContent = (
    <HistoryRestoreContext.Provider value={restore.historyContext}>
      <div
        ref={workbenchRef}
        className="uil-root"
        data-interface-layout-page=""
        data-uil-fullscreen={fullscreen ? "true" : undefined}
        data-testid="interface-layout-page"
      >
        {fullscreen ? (
          <div className="uil-fs-shell">
            {topbarEl}
            {scene === "timeline" ? (
              <div className="uil-fs-body">
                <Suspense fallback={null}>
                  <TimelineWorkbenchScene
                    controller={controller}
                    previewDark={previewDark}
                    fullscreen
                    inspectorOpen={inspectorOpen}
                  />
                </Suspense>
              </div>
            ) : (
              <div className="uil-fs-body">
                <div className="uil-fs-stage-col">{stageEl}</div>
                {inspectorOpen && (
                  <aside className="uil-fs-inspector-col">
                    <WorkbenchInspector controller={controller} />
                  </aside>
                )}
              </div>
            )}
          </div>
        ) : (
          <>
            <div className="uil-workbench">
              {topbarEl}
              {scene === "timeline" ? (
                <Suspense fallback={null}>
                  <TimelineWorkbenchScene controller={controller} previewDark={previewDark} />
                </Suspense>
              ) : (
                stageEl
              )}
            </div>
            {scene !== "timeline" && <WorkbenchFeed controller={controller} />}
          </>
        )}
      </div>
    </HistoryRestoreContext.Provider>
  );

  const overlays = (
    <>
      <ControlFloatBar controller={controller} effectiveScale={effectiveScale} />
      <RegionQuickPopover controller={controller} effectiveScale={effectiveScale} />
      <UndoToast
        item={undo.pending}
        undoing={undo.undoing}
        onUndo={() => void undo.execute()}
        onDismiss={undo.dismiss}
      />
      {adoption.activeServerPlan && adoption.activeResolved && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <ServerRegionAdoptionDialog
              serverPlan={adoption.activeServerPlan}
              resolved={adoption.activeResolved}
              canWrite={canWritePlacements}
              busy={status.busy}
              conflictNotice={adoption.conflictNotice}
              onConfirmServerPlan={(plan, selectedKeys) => void adoption.confirmServerPlan(plan, selectedKeys)}
              onCancel={adoption.closePreview}
              onDismiss={overallAdoption.dismiss}
            />
          </Suspense>,
          document.body,
        )}
      {overallAdoption.open && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <ServerOverallAdoptionDialog
              serverPlan={overallAdoption.serverPlan}
              loading={overallAdoption.loading}
              loadError={overallAdoption.loadError}
              regionsById={regionsById}
              canWrite={canWritePlacements}
              busy={status.busy}
              conflictNotice={overallAdoption.conflictNotice}
              onConfirmServerPlan={(plan, selectedKeys) => void overallAdoption.confirmServerPlan(plan, selectedKeys)}
              onRetryLoad={overallAdoption.retryLoad}
              onCancel={overallAdoption.closePreview}
            />
          </Suspense>,
          document.body,
        )}
      {preset.open && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <ServerPresetApplyDialog
              serverPlan={preset.serverPlan}
              loading={preset.loading}
              loadError={preset.loadError}
              regionsById={regionsById}
              scope={layout.effectiveScope}
              presetId={preset.presetId}
              canWrite={canWritePlacements}
              busy={status.busy}
              conflictNotice={preset.conflictNotice}
              onConfirmServerPlan={(plan, selectedKeys) => void preset.confirmServerPlan(plan, selectedKeys)}
              onRetryLoad={preset.retryLoad}
              onCancel={preset.closePreview}
            />
          </Suspense>,
          document.body,
        )}
      {timelineTakeover.pending && layout.snapshot && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <BackgroundTakeoverDialog
              snapshot={layout.snapshot}
              scope={timelineTakeover.pending.scope}
              pendingOps={timelineTakeover.pending.followUpOps}
              canWrite={canWritePlacements}
              busy={status.busy}
              conflictNotice={timelineTakeover.conflictNotice}
              onConfirm={(keepInactive) => void timelineTakeover.confirm(keepInactive)}
              onCancel={timelineTakeover.cancel}
            />
          </Suspense>,
          document.body,
        )}
      {transferMode && typeof document !== "undefined" &&
        createPortal(
          <Suspense fallback={null}>
            <LayoutTransferDialog
              mode={transferMode}
              controller={controller}
              onClose={() => setTransferMode(null)}
            />
          </Suspense>,
          document.body,
        )}
    </>
  );

  if (fullscreen && typeof document !== "undefined") {
    return (
      <>
        {createPortal(workbenchContent, document.body)}
        {overlays}
      </>
    );
  }
  return (
    <>
      {workbenchContent}
      {overlays}
    </>
  );
}
