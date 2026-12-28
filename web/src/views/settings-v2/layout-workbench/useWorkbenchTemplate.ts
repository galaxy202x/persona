// Which arrangement Web shows: one of the two built-in templates or the person's own. The hub decides and stores it.
import { useCallback, useEffect, useRef, useState } from "react";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { UIPLACEMENT_TEMPLATES, type UIPlacementTemplate } from "../../../lib/ui-placements-wire";
import type { PendingPublicPreview, WorkbenchLayout } from "./useWorkbenchLayout";
import type { WorkbenchPersistence } from "./useWorkbenchPersistence";

export type TemplateChoice = UIPlacementTemplate | "swap_custom";

export function useWorkbenchTemplate(
  { snapshot, effectiveScope }: Pick<WorkbenchLayout, "snapshot" | "effectiveScope">,
  { runPlacementPatch, dismissUndo }: Pick<WorkbenchPersistence, "runPlacementPatch" | "dismissUndo">,
  pendingPreviews: readonly PendingPublicPreview[],
) {
  const snapshotRef = useRef(snapshot);
  snapshotRef.current = snapshot;
  const chooseSeqRef = useRef(0);
  useEffect(() => () => {
    chooseSeqRef.current += 1;
  }, []);
  /** The template just picked, shown at once. `over` is the layout on screen when the hub confirmed it. */
  const [picked, setPicked] = useState<{ template: UIPlacementTemplate; over?: PublicPlacements } | null>(null);
  const state = snapshot?.web_template;
  // An edit on a template makes the arrangement the person's own; the hub's answer then says whether it still is.
  const editing = pendingPreviews.some(({ scope, operations, savedOver }) =>
    scope.startsWith("web:") && operations.length > 0 && (!savedOver || savedOver === snapshot)
      && !operations.some((op) => op.op === "undo_grouped_adoption"));
  const mode = picked && (!picked.over || picked.over === snapshot)
    ? picked.template
    : editing ? "custom" : state?.mode;

  const choose = useCallback(async (choice: TemplateChoice) => {
    const base = snapshotRef.current;
    if (!base || choice === mode) return;
    const seq = ++chooseSeqRef.current;
    const template = choice === "swap_custom" ? "custom" : choice;
    setPicked({ template });
    // The undo on offer belongs to the arrangement being left.
    dismissUndo();
    const { revision } = base.layout;
    const result = await runPlacementPatch(choice === "swap_custom"
      ? [{ op: "swap_custom", revision }]
      : [{ op: "switch_template", revision, template }], {
      skipUndo: true, skipHistory: true, skipOptimistic: true,
    });
    if (chooseSeqRef.current !== seq) return;
    const shown = snapshotRef.current;
    setPicked(result?.status === "saved" && shown?.layout.revision !== result.revision ? { template, over: shown } : null);
  }, [dismissUndo, mode, runPlacementPatch]);

  return {
    /** Templates are for Web, and an older hub has none. */
    available: Boolean(state && UIPLACEMENT_TEMPLATES.includes(state.mode)) && effectiveScope.startsWith("web:"),
    mode,
    hasCustom: Boolean(state?.has_custom) || mode === "custom",
    choose,
    hasPreviousCustom: state?.has_previous_custom === true,
  };
}
