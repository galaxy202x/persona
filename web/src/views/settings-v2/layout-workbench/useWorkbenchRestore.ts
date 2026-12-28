// History v2 four-source rollback controller (#28869 Phase 12-6).
// Consumes `buildLayoutRollbackPlan` and `retryFailedLayoutSources` from `interface-layout-history.ts`
// across four independent storage sources (public, private, sidebar, overview) — never faking cross-source atomicity.
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { getOverviewPrefs } from "../../../lib/overview-cards";
import { saveOverview } from "../../../lib/overview-card-more";
import { getSidebarPrefs, resetSidebarPrefs } from "../../../lib/sidebar-pages";
import { restoreSidebarPrefs } from "../../../lib/sidebar-page-more";
import type { UIPlacementScope } from "../../../lib/ui-placements-wire";
import { toast } from "../../../ui/atoms";
import { WORKBENCH_REGIONS } from "../interface-layout-catalog";
import {
  buildLayoutRollbackPlan,
  layoutHistoryStore,
  retryFailedLayoutSources,
  type LayoutHistoryEntry,
  type LayoutRollbackPlan,
  type LayoutRollbackSource,
} from "../interface-layout-history";
import type { WorkbenchLayout } from "./useWorkbenchLayout";
import { scopeLabelFor, type WorkbenchNavigation } from "./useWorkbenchNavigation";
import type { WorkbenchPersistence } from "./useWorkbenchPersistence";

const PUBLIC_WORKBENCH_REGION_IDS = new Set<string>(
  WORKBENCH_REGIONS.filter((region) => region.owner === "ui_placements").map((region) => region.id),
);

export const ALL_ROLLBACK_SOURCES: readonly LayoutRollbackSource[] = [
  "public",
  "private",
  "sidebar",
  "overview",
];

export type SourceRollbackOutcome = "succeeded" | "failed" | "conflict";

export interface HistoryRollbackReport {
  entryId: string;
  scope: UIPlacementScope;
  plan: LayoutRollbackPlan;
  plannedSources: readonly LayoutRollbackSource[];
  outcomes: Partial<Record<LayoutRollbackSource, SourceRollbackOutcome>>;
  errors: Partial<Record<LayoutRollbackSource, string>>;
}

export interface HistoryRestoreContextValue {
  assistantName: string;
  selectedSources: readonly LayoutRollbackSource[];
  toggleSource: (source: LayoutRollbackSource) => void;
  rollbackReport: HistoryRollbackReport | null;
  retryingSource: LayoutRollbackSource | null;
  dismissRollbackReport: () => void;
  retryRollbackSource: (source: LayoutRollbackSource) => void;
  inspectEntrySources: (entry: LayoutHistoryEntry) => readonly LayoutRollbackSource[];
}

export const HistoryRestoreContext = createContext<HistoryRestoreContextValue | null>(null);

export function useHistoryRestoreContext(): HistoryRestoreContextValue | null {
  return useContext(HistoryRestoreContext);
}

function plannedSourcesOf(plan: LayoutRollbackPlan): LayoutRollbackSource[] {
  const out: LayoutRollbackSource[] = [];
  if (plan.public.length > 0) out.push("public");
  if (plan.private.length > 0) out.push("private");
  if (plan.sidebar.length > 0) out.push("sidebar");
  if (plan.overview.length > 0) out.push("overview");
  return out;
}

/** Drop the public operations already committed by a failed multi-batch rollback attempt. */
function withoutCommittedPublicPrefix(
  plan: LayoutRollbackPlan,
  committedPublicOps: number | undefined,
): LayoutRollbackPlan {
  if (!committedPublicOps) return plan;
  return { ...plan, public: plan.public.slice(committedPublicOps) };
}

export function useWorkbenchRestore(
  layout: WorkbenchLayout,
  persistence: WorkbenchPersistence,
  { closeMenu }: WorkbenchNavigation["toolbar"],
) {
  const {
    snapshot, privateSnapshot, shownManagerId, assistantName, effectiveScope,
    publicWritable, privateWritable, readOnlyReason, privateReadOnlyReason,
  } = layout;
  const {
    currentPayload, currentPayloadFingerprint, runPlacementPatch, runPrivatePlacementPatch,
  } = persistence;
  const [restoringHistoryId, setRestoringHistoryId] = useState<string | null>(null);
  const [retryingSource, setRetryingSource] = useState<LayoutRollbackSource | null>(null);
  // Default history rollback touches public + private only; global sidebar/overview stay opt-in (design §6.2).
  const [selectedSources, setSelectedSources] = useState<LayoutRollbackSource[]>(["public", "private"]);
  const [rollbackReport, setRollbackReport] = useState<HistoryRollbackReport | null>(null);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const restoringRef = useRef(false);
  const retryingRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    setRollbackReport(null);
    return () => {
      scopeEpochRef.current += 1;
    };
  }, [effectiveScope, shownManagerId]);

  const toggleSource = useCallback((source: LayoutRollbackSource) => {
    setSelectedSources((prev) =>
      prev.includes(source) ? prev.filter((item) => item !== source) : [...prev, source],
    );
  }, []);

  const dismissRollbackReport = useCallback(() => setRollbackReport(null), []);

  const executeSingleSource = useCallback(
    async (
      source: LayoutRollbackSource,
      plan: LayoutRollbackPlan,
    ): Promise<{ outcome: SourceRollbackOutcome; error?: string; committedPublicOps?: number }> => {
      if (source === "public") {
        if (!publicWritable) {
          const msg = t(
            readOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          );
          return { outcome: "failed", error: msg };
        }
        let committedPublicOps = 0;
        const result = await runPlacementPatch(plan.public, {
          skipHistory: true,
          skipUndo: true,
          onBatchCommitted: (count) => { committedPublicOps = count; },
        });
        const progress = { committedPublicOps };
        if (!result) return { outcome: "failed", error: t("settings-ui-layout.save_failed_reverted"), ...progress };
        if (result.status === "saved") return { outcome: "succeeded" };
        if (result.status === "conflict") {
          return {
            outcome: "conflict",
            error: t(
              result.reason === "outcome_unknown"
                ? "settings-ui-layout.save_failed_reverted"
                : "settings-ui-layout.conflict_refreshed",
            ),
            ...progress,
          };
        }
        return {
          outcome: "failed",
          error: t(
            result.reason === "owner_unavailable"
              ? "settings-ui-layout.readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
          ),
          ...progress,
        };
      }

      if (source === "private") {
        if (!privateWritable) {
          const msg = t(
            privateReadOnlyReason === "owner_unavailable"
              ? "settings-ui-layout.private_readonly_offline_short"
              : "settings-ui-layout.readonly_unsupported_short",
            { assistant: assistantName },
          );
          return { outcome: "failed", error: msg };
        }
        try {
          const result = await runPrivatePlacementPatch(plan.private, { skipHistory: true, skipUndo: true });
          if (!result) return { outcome: "failed", error: t("settings-ui-layout.save_failed_reverted") };
          if (result.status === "saved") return { outcome: "succeeded" };
          if (result.status === "conflict") {
            return {
              outcome: "conflict",
              error: t("settings-ui-layout.private_conflict_refreshed", { assistant: assistantName }),
            };
          }
          return {
            outcome: "failed",
            error: t(
              result.reason === "owner_unavailable"
                ? "settings-ui-layout.private_readonly_offline_short"
                : "settings-ui-layout.readonly_unsupported_short",
              { assistant: assistantName },
            ),
          };
        } catch {
          return { outcome: "failed", error: t("settings-ui-layout.save_failed_reverted") };
        }
      }

      if (source === "sidebar") {
        try {
          for (const edit of plan.sidebar) {
            if (edit.op === "restore") restoreSidebarPrefs(edit.value);
            else resetSidebarPrefs();
          }
          return { outcome: "succeeded" };
        } catch {
          return { outcome: "failed", error: t("settings-ui-layout.history_source_failed_local") };
        }
      }

      try {
        for (const edit of plan.overview) {
          if (edit.op === "restore") saveOverview([...edit.value]);
          else saveOverview([]);
        }
        return { outcome: "succeeded" };
      } catch {
        return { outcome: "failed", error: t("settings-ui-layout.history_source_failed_local") };
      }
    },
    [
      assistantName,
      privateReadOnlyReason,
      privateWritable,
      publicWritable,
      readOnlyReason,
      runPlacementPatch,
      runPrivatePlacementPatch,
    ],
  );

  const inspectEntrySources = useCallback(
    (entry: LayoutHistoryEntry): readonly LayoutRollbackSource[] => {
      const fullPlan = buildLayoutRollbackPlan(entry, {
        publicSnapshot: snapshot,
        privateSnapshot,
        scope: effectiveScope,
        managerId: shownManagerId,
        sidebarPrefs: getSidebarPrefs(),
        overviewPrefs: getOverviewPrefs(),
        sources: ALL_ROLLBACK_SOURCES,
        allowedRegionIds: PUBLIC_WORKBENCH_REGION_IDS,
      });
      return plannedSourcesOf(fullPlan);
    },
    [effectiveScope, privateSnapshot, shownManagerId, snapshot],
  );

  const handleRollbackSnapshot = useCallback(
    async (entry: LayoutHistoryEntry, sourcesOverride?: readonly LayoutRollbackSource[]) => {
      if (restoringRef.current || retryingRef.current) return;
      if (entry.fingerprint === currentPayloadFingerprint) {
        toast(t("settings-ui-layout.history_rollback_noop"), "info");
        return;
      }

      const activeSources = sourcesOverride ?? selectedSources;
      if (!activeSources.length) {
        toast(t("settings-ui-layout.history_select_source_hint"), "info");
        return;
      }

      const plan = buildLayoutRollbackPlan(entry, {
        publicSnapshot: snapshot,
        privateSnapshot,
        scope: effectiveScope,
        managerId: shownManagerId,
        sidebarPrefs: getSidebarPrefs(),
        overviewPrefs: getOverviewPrefs(),
        sources: activeSources,
        allowedRegionIds: PUBLIC_WORKBENCH_REGION_IDS,
      });

      const plannedSources = plannedSourcesOf(plan);
      if (!plannedSources.length) {
        const allDiffSources = inspectEntrySources(entry);
        toast(
          t(
            allDiffSources.length > 0
              ? "settings-ui-layout.history_rollback_unselected_sources"
              : "settings-ui-layout.history_rollback_noop",
          ),
          "info",
        );
        return;
      }

      const epoch = scopeEpochRef.current;
      restoringRef.current = true;
      setRestoringHistoryId(entry.id);
      setRollbackReport(null);
      try {
        // Record current state first so rollback itself is reversible.
        layoutHistoryStore.captureBeforeAction(effectiveScope, currentPayload, "before_rollback");

        const outcomes: Partial<Record<LayoutRollbackSource, SourceRollbackOutcome>> = {};
        const errors: Partial<Record<LayoutRollbackSource, string>> = {};
        let reportPlan = plan;

        // Execute each independent storage source separately without pretending cross-source atomicity.
        for (const source of plannedSources) {
          if (scopeEpochRef.current !== epoch) return;
          const { outcome, error, committedPublicOps } = await executeSingleSource(source, plan);
          if (scopeEpochRef.current !== epoch) return;
          outcomes[source] = outcome;
          if (error) errors[source] = error;
          if (source === "public") {
            reportPlan = outcome === "succeeded"
              ? { ...reportPlan, public: [] }
              : withoutCommittedPublicPrefix(reportPlan, committedPublicOps);
          }
        }
        if (scopeEpochRef.current !== epoch) return;

        const allSucceeded = plannedSources.every((src) => outcomes[src] === "succeeded");
        if (allSucceeded) {
          setRollbackReport(null);
          closeMenu("history");
          toast(t("settings-ui-layout.history_rollback_done", { scope: scopeLabelFor(effectiveScope) }), "ok");
        } else {
          setRollbackReport({
            entryId: entry.id,
            scope: effectiveScope,
            plan: reportPlan,
            plannedSources,
            outcomes,
            errors,
          });
        }
      } finally {
        restoringRef.current = false;
        if (mountedRef.current) setRestoringHistoryId(null);
      }
    },
    [
      closeMenu,
      currentPayload,
      currentPayloadFingerprint,
      effectiveScope,
      executeSingleSource,
      inspectEntrySources,
      privateSnapshot,
      selectedSources,
      shownManagerId,
      snapshot,
    ],
  );

  const handleRetryRollbackSource = useCallback(
    async (source: LayoutRollbackSource) => {
      if (restoringRef.current || retryingRef.current || !rollbackReport || rollbackReport.outcomes[source] !== "failed" || retryingSource) return;
      const retryPlan = retryFailedLayoutSources(rollbackReport.plan, { [source]: "failed" });
      if (!plannedSourcesOf(retryPlan).includes(source)) return;

      const epoch = scopeEpochRef.current;
      retryingRef.current = true;
      setRetryingSource(source);
      try {
        const { outcome, error, committedPublicOps } = await executeSingleSource(source, retryPlan);
        if (scopeEpochRef.current !== epoch) return;
        const nextOutcomes = { ...rollbackReport.outcomes, [source]: outcome };
        const nextErrors = { ...rollbackReport.errors };
        if (error) nextErrors[source] = error;
        else delete nextErrors[source];
        const nextPlan = source === "public"
          ? {
              ...rollbackReport.plan,
              public: outcome === "succeeded"
                ? []
                : withoutCommittedPublicPrefix(retryPlan, committedPublicOps).public,
            }
          : rollbackReport.plan;

        const allSucceeded = rollbackReport.plannedSources.every((src) => nextOutcomes[src] === "succeeded");
        if (allSucceeded) {
          setRollbackReport(null);
          toast(t("settings-ui-layout.history_rollback_done", { scope: scopeLabelFor(effectiveScope) }), "ok");
        } else {
          setRollbackReport({
            ...rollbackReport,
            plan: nextPlan,
            outcomes: nextOutcomes,
            errors: nextErrors,
          });
        }
      } finally {
        retryingRef.current = false;
        if (mountedRef.current) setRetryingSource(null);
      }
    },
    [effectiveScope, executeSingleSource, retryingSource, rollbackReport],
  );

  const historyContext = useMemo<HistoryRestoreContextValue>(
    () => ({
      assistantName,
      selectedSources,
      toggleSource,
      rollbackReport,
      retryingSource,
      dismissRollbackReport,
      retryRollbackSource: (source) => void handleRetryRollbackSource(source),
      inspectEntrySources,
    }),
    [
      assistantName,
      dismissRollbackReport,
      handleRetryRollbackSource,
      inspectEntrySources,
      retryingSource,
      rollbackReport,
      selectedSources,
      toggleSource,
    ],
  );

  return {
    restoringHistoryId, handleRollbackSnapshot,
    selectedSources, toggleSource, rollbackReport, retryingSource, dismissRollbackReport,
    handleRetryRollbackSource, inspectEntrySources, historyContext,
  };
}
