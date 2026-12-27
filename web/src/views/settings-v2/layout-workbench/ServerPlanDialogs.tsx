// Lazy-loaded server-computed diff plan (`ui_placements_plan_v1`) modal bodies for the Settings v2
// Interface Layout workbench (#42204). Mounted into document.body by InterfaceLayoutPage's portal host.
import { useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import {
  allPlanChangeItems,
  allPlanKeys,
  defaultSelectedPlanKeys,
  isPlanChangeDefaultSelected,
} from "../../../lib/ui-placements-edits";
import type { UIPlacementPlan, UIPlacementScope } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import { workbenchCatalogItemsById, type ResolvedWorkbenchRegion } from "../interface-layout-model";
import {
  groupServerPlanByRegion,
  orderServerTimelineChanges,
  ServerPlanChangeRow,
  ServerTimelinePlanChangeRow,
} from "./ServerPlanChangeList";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface ServerRegionAdoptionDialogProps {
  serverPlan: UIPlacementPlan;
  resolved: ResolvedWorkbenchRegion;
  canWrite: boolean;
  busy: boolean;
  conflictNotice?: string | null;
  onConfirmServerPlan: (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => void;
  onCancel: () => void;
  onDismiss?: () => void;
}

export function ServerRegionAdoptionDialog({
  serverPlan,
  resolved,
  canWrite,
  busy,
  conflictNotice = null,
  onConfirmServerPlan,
  onCancel,
  onDismiss,
}: ServerRegionAdoptionDialogProps) {
  const [selected, setSelected] = useState<Set<string>>(() => defaultSelectedPlanKeys(serverPlan));
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  const planKey = `${resolved.region.id}|${serverPlan.scope}|${serverPlan.revision}|${serverPlan.plan_digest}`;
  useEffect(() => {
    setSelected(defaultSelectedPlanKeys(serverPlan));
  }, [planKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const catalogById = useMemo(() => {
    const byId = workbenchCatalogItemsById(resolved.region.id);
    for (const item of resolved.region.items) {
      if (!byId.has(item.id)) byId.set(item.id, item);
    }
    return byId;
  }, [resolved.region.id, resolved.region.items]);

  const confirmToggle = (key: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

  const areaTitle = t(resolved.region.titleKey);
  const safeChanges = serverPlan.changes.filter(isPlanChangeDefaultSelected);
  const overrideChanges = serverPlan.changes.filter((c) => c.state === "overrides");
  const dormantChanges = serverPlan.changes.filter((c) => c.state === "dormant");
  const selectedCount = serverPlan.changes.filter((c) => selected.has(c.key)).length;
  const scopeLabel = scopeLabelFor(serverPlan.scope);
  const canApply = canWrite && !busy && selectedCount > 0;

  return (
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-adopt-dialog-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-adopt-dialog"
        data-plan-mode="server"
        data-adopt-region={resolved.region.id}
        data-adopt-scope={serverPlan.scope}
        aria-label={t("settings-ui-layout.adopt_title", { area: areaTitle })}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name={resolved.region.icon} size={14} stroke={1.9} />
            <h3 className="uil-pop-title">{t("settings-ui-layout.adopt_title", { area: areaTitle })}</h3>
            <span className="uil-pop-scope-pill">{scopeLabel}</span>
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-adopt-dialog-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          {conflictNotice && (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-adopt-conflict-notice">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>{conflictNotice}</span>
            </div>
          )}

          <div className="uil-adopt-groups">
            {safeChanges.length > 0 && (
              <div className="uil-adopt-group" data-adopt-group="safe">
                <div className="uil-adopt-group-head">
                  {t("settings-ui-layout.adopt_group_safe", { count: safeChanges.length })}
                </div>
                <div className="uil-adopt-rows">
                  {safeChanges.map((change) => (
                    <ServerPlanChangeRow
                      key={change.key}
                      plan={serverPlan}
                      change={change}
                      regionDef={resolved.region}
                      catalogById={catalogById}
                      checked={selected.has(change.key)}
                      busy={busy}
                      rowAttrPrefix="adopt"
                      onToggle={confirmToggle}
                    />
                  ))}
                </div>
              </div>
            )}

            {overrideChanges.length > 0 && (
              <div className="uil-adopt-group" data-adopt-group="override">
                <div className="uil-adopt-group-head uil-adopt-group-head-override">
                  {t("settings-ui-layout.adopt_group_override", { count: overrideChanges.length })}
                </div>
                <div className="uil-adopt-rows">
                  {overrideChanges.map((change) => (
                    <ServerPlanChangeRow
                      key={change.key}
                      plan={serverPlan}
                      change={change}
                      regionDef={resolved.region}
                      catalogById={catalogById}
                      checked={selected.has(change.key)}
                      busy={busy}
                      rowAttrPrefix="adopt"
                      onToggle={confirmToggle}
                    />
                  ))}
                </div>
              </div>
            )}

            {dormantChanges.length > 0 && (
              <div className="uil-adopt-group" data-adopt-group="dormant">
                <div className="uil-adopt-group-head uil-adopt-group-head-override">
                  {t("settings-ui-layout.plan_group_dormant", { count: dormantChanges.length })}
                </div>
                <div className="uil-adopt-rows">
                  {dormantChanges.map((change) => (
                    <ServerPlanChangeRow
                      key={change.key}
                      plan={serverPlan}
                      change={change}
                      regionDef={resolved.region}
                      catalogById={catalogById}
                      checked={selected.has(change.key)}
                      busy={busy}
                      rowAttrPrefix="adopt"
                      onToggle={confirmToggle}
                    />
                  ))}
                </div>
              </div>
            )}
          </div>

          <div className="uil-restore-reassurance">
            <Icon name="info" size={12} className="shrink-0" />
            <span>{t("settings-ui-layout.adopt_reassurance")}</span>
          </div>
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note" data-testid="uil-adopt-selected-count">
            {t("settings-ui-layout.adopt_selected_count", {
              selected: selectedCount,
              total: serverPlan.changes.length,
            })}
          </span>
          <div className="uil-copy-dialog-actions">
            {onDismiss && (
              <button
                type="button"
                className="uil-subtle-btn"
                data-testid="uil-adopt-dismiss"
                disabled={busy}
                onClick={onDismiss}
              >
                {t("settings-ui-layout.overall_adopt_dismiss_btn")}
              </button>
            )}
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-adopt-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-adopt-confirm"
              disabled={!canApply}
              onClick={() => onConfirmServerPlan(serverPlan, selected)}
            >
              {busy
                ? t("settings-ui-layout.preset_applying")
                : t("settings-ui-layout.adopt_apply_selected", { count: selectedCount })}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

export interface ServerOverallAdoptionDialogProps {
  serverPlan: UIPlacementPlan | null;
  loading?: boolean;
  loadError?: string | null;
  regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  canWrite: boolean;
  busy: boolean;
  conflictNotice: string | null;
  onConfirmServerPlan: (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => void;
  onRetryLoad?: () => void;
  onCancel: () => void;
}

export function ServerOverallAdoptionDialog({
  serverPlan,
  loading = false,
  loadError = null,
  regionsById,
  canWrite,
  busy,
  conflictNotice,
  onConfirmServerPlan,
  onRetryLoad,
  onCancel,
}: ServerOverallAdoptionDialogProps) {
  const [selected, setSelected] = useState<Set<string>>(() =>
    serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set(),
  );
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  const planKey = serverPlan
    ? `${serverPlan.scope}|${serverPlan.revision}|${serverPlan.plan_digest}|${serverPlan.changes.length}|${serverPlan.timeline_changes?.length ?? 0}`
    : "none";
  useEffect(() => {
    setSelected(serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set());
  }, [planKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const serverRegionGroups = useMemo(
    () => (serverPlan ? groupServerPlanByRegion(serverPlan, regionsById) : []),
    [regionsById, serverPlan],
  );
  const serverTimelineGroup = useMemo(
    () => orderServerTimelineChanges(serverPlan?.timeline_changes),
    [serverPlan],
  );

  const confirmToggle = (key: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

  const scopeLabel = serverPlan ? scopeLabelFor(serverPlan.scope) : "";
  const allItems = serverPlan ? allPlanChangeItems(serverPlan) : [];
  const totalChanges = allItems.length;
  const safeCount = allItems.filter(isPlanChangeDefaultSelected).length;
  const selectedChanges = allItems.filter((c) => selected.has(c.key));
  const selectedCount = selectedChanges.length;
  const selectedSafeCount = selectedChanges.filter(isPlanChangeDefaultSelected).length;
  const selectedOverrideCount = selectedChanges.filter((c) => c.state === "overrides").length;
  const selectedDormantCount = selectedChanges.filter((c) => c.state === "dormant").length;
  const isSafeOnlySelection =
    selectedSafeCount === safeCount && selectedOverrideCount === 0 && selectedDormantCount === 0;
  const isAllSelection = selectedCount === totalChanges && totalChanges > 0;
  const canApply = Boolean(serverPlan && canWrite && !busy && !loading && selectedCount > 0);

  return (
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-overall-adopt-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog uil-overall-adopt-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-overall-adopt-dialog"
        data-plan-mode="server"
        data-adopt-scope={serverPlan?.scope}
        data-adopt-digest={serverPlan?.plan_digest}
        data-adopt-revision={serverPlan?.revision}
        aria-label={t("settings-ui-layout.overall_adopt_title")}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name="spark" size={14} stroke={1.9} className="shrink-0 text-accent-ink" />
            <h3 className="uil-pop-title">{t("settings-ui-layout.overall_adopt_title")}</h3>
            {scopeLabel && <span className="uil-pop-scope-pill">{scopeLabel}</span>}
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-overall-adopt-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          {loading && !serverPlan ? (
            <div className="uil-copy-notice" role="status" data-testid="uil-overall-adopt-loading">
              <span>{t("settings-ui-layout.plan_loading")}</span>
            </div>
          ) : loadError && !serverPlan ? (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-overall-adopt-load-error">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>{loadError}</span>
              {onRetryLoad && (
                <button type="button" className="uil-subtle-btn ml-auto" onClick={onRetryLoad}>
                  {t("settings-ui-layout.plan_retry_btn")}
                </button>
              )}
            </div>
          ) : serverPlan ? (
            <>
              <div className="uil-preset-intro" data-testid="uil-overall-adopt-intro">
                <p className="uil-preset-intro-desc">
                  {t("settings-ui-layout.overall_adopt_scope_note", { scope: scopeLabel })}
                </p>
                <div className="uil-overall-adopt-quickbar" role="group" aria-label={t("settings-ui-layout.overall_adopt_quick_aria")}>
                  <button
                    type="button"
                    className="uil-overall-adopt-quick-btn"
                    data-testid="uil-overall-adopt-select-safe"
                    aria-pressed={isSafeOnlySelection}
                    disabled={busy || loading}
                    onClick={() => setSelected(defaultSelectedPlanKeys(serverPlan))}
                  >
                    {t("settings-ui-layout.overall_adopt_select_safe", { count: safeCount })}
                  </button>
                  <button
                    type="button"
                    className="uil-overall-adopt-quick-btn"
                    data-testid="uil-overall-adopt-select-all"
                    aria-pressed={isAllSelection}
                    disabled={busy || loading || totalChanges === 0}
                    onClick={() => setSelected(allPlanKeys(serverPlan))}
                  >
                    {t("settings-ui-layout.overall_adopt_select_all", { count: totalChanges })}
                  </button>
                </div>
              </div>

              {conflictNotice && (
                <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-overall-adopt-conflict-notice">
                  <Icon name="warning" size={13} className="shrink-0" />
                  <span>{conflictNotice}</span>
                </div>
              )}

              {totalChanges === 0 ? (
                <div className="uil-copy-notice" data-testid="uil-overall-adopt-noop">
                  <Icon name="check" size={13} className="shrink-0 text-accent-ink" />
                  <span>{t("settings-ui-layout.plan_already_up_to_date")}</span>
                </div>
              ) : (
                <div className="uil-adopt-groups" data-testid="uil-overall-adopt-regions">
                  {serverRegionGroups.map(({ regionId, regionDef, catalogById, changes, optInCount }) => (
                    <div key={regionId} className="uil-adopt-group" data-overall-adopt-region={regionId}>
                      <div className="uil-adopt-group-head uil-preset-group-head">
                        <span className="uil-preset-group-title">
                          {regionDef && (
                            <Icon name={regionDef.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                          )}
                          <span>{regionDef ? t(regionDef.titleKey) : regionId}</span>
                        </span>
                        <span className="uil-preset-group-count">
                          {optInCount > 0
                            ? t("settings-ui-layout.overall_adopt_region_counts_custom", {
                                total: changes.length,
                                custom: optInCount,
                              })
                            : t("settings-ui-layout.copy_diff_count", { count: changes.length })}
                        </span>
                      </div>
                      <div className="uil-adopt-rows">
                        {changes.map((change) => (
                          <ServerPlanChangeRow
                            key={change.key}
                            plan={serverPlan}
                            change={change}
                            regionDef={regionDef}
                            catalogById={catalogById}
                            checked={selected.has(change.key)}
                            busy={busy || loading}
                            rowAttrPrefix="overall-adopt"
                            onToggle={confirmToggle}
                          />
                        ))}
                      </div>
                    </div>
                  ))}
                  {serverTimelineGroup.changes.length > 0 && (
                    <div className="uil-adopt-group" data-overall-adopt-timeline-group="true">
                      <div className="uil-adopt-group-head uil-preset-group-head">
                        <span className="uil-preset-group-title">
                          <Icon name="activity" size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                          <span>{t("settings-ui-layout.scene_timeline")}</span>
                        </span>
                        <span className="uil-preset-group-count">
                          {serverTimelineGroup.optInCount > 0
                            ? t("settings-ui-layout.overall_adopt_region_counts_custom", {
                                total: serverTimelineGroup.changes.length,
                                custom: serverTimelineGroup.optInCount,
                              })
                            : t("settings-ui-layout.copy_diff_count", { count: serverTimelineGroup.changes.length })}
                        </span>
                      </div>
                      <div className="uil-adopt-rows">
                        {serverTimelineGroup.changes.map((change) => (
                          <ServerTimelinePlanChangeRow
                            key={change.key}
                            plan={serverPlan}
                            change={change}
                            checked={selected.has(change.key)}
                            busy={busy || loading}
                            rowAttrPrefix="overall-adopt"
                            onToggle={confirmToggle}
                          />
                        ))}
                      </div>
                    </div>
                  )}
                </div>
              )}

              {selectedOverrideCount > 0 && (
                <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-overall-adopt-override-note">
                  <Icon name="info" size={13} className="shrink-0" />
                  <span>
                    {t("settings-ui-layout.overall_adopt_override_notice", { count: selectedOverrideCount })}
                  </span>
                </div>
              )}

              {selectedDormantCount > 0 && (
                <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-overall-adopt-dormant-note">
                  <Icon name="info" size={13} className="shrink-0" />
                  <span>
                    {t("settings-ui-layout.plan_dormant_selected_notice", { count: selectedDormantCount })}
                  </span>
                </div>
              )}

              <div className="uil-restore-reassurance" data-testid="uil-overall-adopt-reassurance">
                <Icon name="undo" size={12} className="shrink-0" />
                <span>{t("settings-ui-layout.overall_adopt_reassurance")}</span>
              </div>
            </>
          ) : null}
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note" data-testid="uil-overall-adopt-selected-count">
            {t("settings-ui-layout.adopt_selected_count", {
              selected: selectedCount,
              total: totalChanges,
            })}
          </span>
          <div className="uil-copy-dialog-actions">
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-overall-adopt-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-overall-adopt-confirm"
              disabled={!canApply}
              onClick={() => serverPlan && onConfirmServerPlan(serverPlan, selected)}
            >
              {busy
                ? t("settings-ui-layout.preset_applying")
                : t("settings-ui-layout.adopt_apply_selected", { count: selectedCount })}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

export interface ServerPresetApplyDialogProps {
  serverPlan: UIPlacementPlan | null;
  loading?: boolean;
  loadError?: string | null;
  regionsById?: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  scope?: UIPlacementScope;
  presetId?: string;
  canWrite: boolean;
  busy: boolean;
  conflictNotice: string | null;
  onConfirmServerPlan: (plan: UIPlacementPlan, selectedKeys: ReadonlySet<string>) => void;
  onRetryLoad?: () => void;
  onCancel: () => void;
}

export function ServerPresetApplyDialog({
  serverPlan,
  loading = false,
  loadError = null,
  regionsById,
  scope,
  presetId,
  canWrite,
  busy,
  conflictNotice,
  onConfirmServerPlan,
  onRetryLoad,
  onCancel,
}: ServerPresetApplyDialogProps) {
  const [selected, setSelected] = useState<Set<string>>(() =>
    serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set(),
  );
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  const serverPlanKey = serverPlan
    ? `${serverPlan.scope}|${serverPlan.revision}|${serverPlan.plan_digest}|${serverPlan.changes.length}|${serverPlan.timeline_changes?.length ?? 0}`
    : "none";
  useEffect(() => {
    setSelected(serverPlan ? defaultSelectedPlanKeys(serverPlan) : new Set());
  }, [serverPlanKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const serverGroupedChanges = useMemo(
    () => (serverPlan ? groupServerPlanByRegion(serverPlan, regionsById) : []),
    [regionsById, serverPlan],
  );
  const serverTimelineGroup = useMemo(
    () => orderServerTimelineChanges(serverPlan?.timeline_changes),
    [serverPlan],
  );

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

  const activeScope = serverPlan?.scope ?? scope;
  const scopeLabel = activeScope ? scopeLabelFor(activeScope) : "";
  const activePresetId = serverPlan?.source.preset_id ?? presetId ?? "";
  const allItems = serverPlan ? allPlanChangeItems(serverPlan) : [];
  const totalChanges = allItems.length;
  const safeCount = allItems.filter(isPlanChangeDefaultSelected).length;
  const selectedChanges = allItems.filter((c) => selected.has(c.key));
  const selectedCount = selectedChanges.length;
  const selectedSafeCount = selectedChanges.filter(isPlanChangeDefaultSelected).length;
  const selectedOverrideCount = selectedChanges.filter((c) => c.state === "overrides").length;
  const selectedDormantCount = selectedChanges.filter((c) => c.state === "dormant").length;
  const isSafeOnlySelection =
    selectedSafeCount === safeCount && selectedOverrideCount === 0 && selectedDormantCount === 0;
  const isAllSelection = selectedCount === totalChanges && totalChanges > 0;
  const hasChanges = totalChanges > 0;
  const canApply = Boolean(serverPlan && canWrite && !busy && !loading && selectedCount > 0);

  const toggleKey = (key: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  return (
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-preset-dialog-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog uil-preset-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-preset-dialog"
        data-plan-mode="server"
        data-preset-id={activePresetId}
        data-preset-scope={activeScope}
        data-preset-revision={serverPlan?.revision}
        data-preset-digest={serverPlan?.plan_digest}
        aria-label={t("settings-ui-layout.preset_compact_focus_title")}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name="sparkles" size={14} stroke={1.9} />
            <h3 className="uil-pop-title">{t("settings-ui-layout.preset_compact_focus_title")}</h3>
            {scopeLabel && <span className="uil-pop-scope-pill">{scopeLabel}</span>}
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-preset-dialog-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          <div className="uil-preset-intro" data-testid="uil-preset-intro">
            <p className="uil-preset-intro-desc">{t("settings-ui-layout.preset_compact_focus_desc")}</p>
            {scopeLabel && (
              <p className="uil-preset-intro-scope">
                {t("settings-ui-layout.preset_compact_focus_scope_note", { scope: scopeLabel })}
              </p>
            )}
            {serverPlan && hasChanges && (
              <div className="uil-overall-adopt-quickbar" role="group" aria-label={t("settings-ui-layout.overall_adopt_quick_aria")}>
                <button
                  type="button"
                  className="uil-overall-adopt-quick-btn"
                  data-testid="uil-preset-select-safe"
                  aria-pressed={isSafeOnlySelection}
                  disabled={busy || loading}
                  onClick={() => setSelected(defaultSelectedPlanKeys(serverPlan))}
                >
                  {t("settings-ui-layout.overall_adopt_select_safe", { count: safeCount })}
                </button>
                <button
                  type="button"
                  className="uil-overall-adopt-quick-btn"
                  data-testid="uil-preset-select-all"
                  aria-pressed={isAllSelection}
                  disabled={busy || loading}
                  onClick={() => setSelected(allPlanKeys(serverPlan))}
                >
                  {t("settings-ui-layout.overall_adopt_select_all", { count: totalChanges })}
                </button>
              </div>
            )}
          </div>

          {conflictNotice && (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-preset-conflict-notice">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>{conflictNotice}</span>
            </div>
          )}

          {loading && !serverPlan ? (
            <div className="uil-copy-notice" role="status" data-testid="uil-preset-loading">
              <span>{t("settings-ui-layout.plan_loading")}</span>
            </div>
          ) : loadError && !serverPlan ? (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-preset-load-error">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>{loadError}</span>
              {onRetryLoad && (
                <button type="button" className="uil-subtle-btn ml-auto" onClick={onRetryLoad}>
                  {t("settings-ui-layout.plan_retry_btn")}
                </button>
              )}
            </div>
          ) : serverPlan && !hasChanges ? (
            <div className="uil-copy-notice" data-testid="uil-preset-noop">
              <Icon name="check" size={13} className="shrink-0 text-accent-ink" />
              <span>{t("settings-ui-layout.preset_already_matched")}</span>
            </div>
          ) : serverPlan ? (
            <>
              <div className="uil-adopt-groups" data-testid="uil-preset-diff-groups">
                {serverGroupedChanges.map(({ regionId, regionDef, catalogById, changes }) => (
                  <div key={regionId} className="uil-adopt-group" data-preset-region={regionId}>
                    <div className="uil-adopt-group-head uil-preset-group-head">
                      <span className="uil-preset-group-title">
                        {regionDef && (
                          <Icon name={regionDef.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                        )}
                        <span>{regionDef ? t(regionDef.titleKey) : regionId}</span>
                      </span>
                      <span className="uil-preset-group-count">
                        {t("settings-ui-layout.copy_diff_count", { count: changes.length })}
                      </span>
                    </div>
                    <div className="uil-adopt-rows" role="list">
                      {changes.map((change) => (
                        <ServerPlanChangeRow
                          key={change.key}
                          plan={serverPlan}
                          change={change}
                          regionDef={regionDef}
                          catalogById={catalogById}
                          checked={selected.has(change.key)}
                          busy={busy || loading}
                          rowAttrPrefix="preset"
                          onToggle={toggleKey}
                        />
                      ))}
                    </div>
                  </div>
                ))}
                {serverTimelineGroup.changes.length > 0 && (
                  <div className="uil-adopt-group" data-preset-timeline-group="true">
                    <div className="uil-adopt-group-head uil-preset-group-head">
                      <span className="uil-preset-group-title">
                        <Icon name="activity" size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                        <span>{t("settings-ui-layout.scene_timeline")}</span>
                      </span>
                      <span className="uil-preset-group-count">
                        {t("settings-ui-layout.copy_diff_count", { count: serverTimelineGroup.changes.length })}
                      </span>
                    </div>
                    <div className="uil-adopt-rows" role="list">
                      {serverTimelineGroup.changes.map((change) => (
                        <ServerTimelinePlanChangeRow
                          key={change.key}
                          plan={serverPlan}
                          change={change}
                          checked={selected.has(change.key)}
                          busy={busy || loading}
                          rowAttrPrefix="preset"
                          onToggle={toggleKey}
                        />
                      ))}
                    </div>
                  </div>
                )}
              </div>

              {selectedOverrideCount > 0 && (
                <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-preset-override-note">
                  <Icon name="info" size={13} className="shrink-0" />
                  <span>
                    {t("settings-ui-layout.preset_override_notice", { count: selectedOverrideCount })}
                  </span>
                </div>
              )}

              {selectedDormantCount > 0 && (
                <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-preset-dormant-note">
                  <Icon name="info" size={13} className="shrink-0" />
                  <span>
                    {t("settings-ui-layout.plan_dormant_selected_notice", { count: selectedDormantCount })}
                  </span>
                </div>
              )}

              <div className="uil-restore-reassurance" data-testid="uil-preset-undo-reassurance">
                <Icon name="undo" size={12} className="shrink-0" />
                <span>{t("settings-ui-layout.preset_undo_reassurance")}</span>
              </div>
            </>
          ) : null}
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note" data-testid="uil-preset-change-count">
            {hasChanges
              ? t("settings-ui-layout.adopt_selected_count", {
                  selected: selectedCount,
                  total: totalChanges,
                })
              : t("settings-ui-layout.preset_matched_short")}
          </span>
          <div className="uil-copy-dialog-actions">
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-preset-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-preset-confirm"
              disabled={!canApply}
              onClick={() => serverPlan && onConfirmServerPlan(serverPlan, selected)}
            >
              {busy
                ? t("settings-ui-layout.preset_applying")
                : t("settings-ui-layout.adopt_apply_selected", { count: selectedCount })}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
