// Saves workbench edits one at a time, each on the revision the previous save returned (#42754).
import { useCallback, useMemo, useRef, useState } from "react";
import type { PublicPlacementPatchResult, PublicPlacements } from "../../../lib/ui-placements-client";
import type { UIPlacementEdit } from "../../../lib/ui-placements-edits";
import type { UIPlacementRevision, UIPlacementScope } from "../../../lib/ui-placements-wire";
import type { PendingPublicPreview } from "./useWorkbenchLayout";

/** Operations whose revision / digest is explicitly confirmed by the user and must never be rebased or retried. */
function isPinnedRevisionEdit(op: UIPlacementEdit): boolean {
  return op.op === "apply_plan" || op.op === "take_over_timeline" || op.op === "undo_grouped_adoption";
}

/** Move an edit built before its predecessor was saved onto the revision that save returned. An undo, server plan
 * apply, or timeline takeover keeps the revision it was previewed against so stale writes are always rejected. */
function rebaseEdit(op: UIPlacementEdit, revision: UIPlacementRevision): UIPlacementEdit {
  return op.op === "adopt_recommendation" || op.op === "adopt_timeline_baseline" ? { ...op, revision } : op;
}

/** The control an edit belongs to: a timeline class or leaf, an entry, or a whole region (order, limit, style). */
function savingKeys(op: UIPlacementEdit): string[] {
  if (op.op === "adopt_recommendation") return op.confirmed.map(({ target }) => savingKey(target.region_id, target.id));
  if (op.op === "set_timeline_position") return [savingKey("timeline", op.class_id)];
  if (op.op === "clear_timeline_override") return [savingKey("timeline", op.class_id ?? op.leaf)];
  if (op.op === "set_timeline_scene") {
    return (["initial_disclosure", "grouping", "style"] as const).filter((leaf) => op[leaf] !== undefined).map((leaf) => savingKey("timeline", leaf));
  }
  return "target" in op ? [savingKey(op.target.region_id, op.target.id)] : [];
}

const savingKey = (area: string, id = "") => `${area}\0${id}`;

export function usePlacementSaveQueue(canonical: () => PublicPlacements | undefined) {
  const [waiting, setWaiting] = useState<readonly { operations: readonly UIPlacementEdit[] }[]>([]);
  const queue = useRef({
    tail: Promise.resolve(),
    length: 0,
    failures: 0,
    /** The last saved revision, and the snapshot that was on screen then: until it is replaced, it lacks that save. */
    committed: undefined as { revision: UIPlacementRevision; over: PublicPlacements | undefined } | undefined,
    /** Every edit still queued, or saved over the snapshot on screen (`savedOver`), oldest first. */
    edits: [] as PendingPublicPreview[],
  }).current;

  /** Resolves to null, without sending anything, when an edit this one was made on top of could not be saved. */
  const enqueue = useCallback(
    async (
      shown: PublicPlacements,
      scope: UIPlacementScope,
      operations: readonly UIPlacementEdit[],
      send: (base: PublicPlacements, operations: readonly UIPlacementEdit[]) => Promise<PublicPlacementPatchResult>,
    ): Promise<PublicPlacementPatchResult | null> => {
      const follows = queue.length > 0;
      const { failures, tail } = queue;
      const entry: PendingPublicPreview = { scope, operations };
      queue.edits = [...queue.edits.filter(({ savedOver }) => !savedOver || savedOver === canonical()), entry];
      let done!: () => void;
      queue.tail = new Promise((resolve) => { done = resolve; });
      queue.length++;
      setWaiting((list) => [...list, entry]);
      let saved = false;
      try {
        if (follows) await tail;
        if (queue.failures !== failures) return null;
        const pinned = operations.some(isPinnedRevisionEdit);
        const { committed } = queue;
        const revision = committed && (follows || committed.over === canonical()) ? committed.revision : undefined;
        const base = revision ? { ...shown, layout: { ...shown.layout, revision } } : shown;
        const rebased = revision ? operations.map((op) => rebaseEdit(op, revision)) : operations;
        let result = await send(base, rebased);
        // The client compares an adoption with its own copy, which can still lack the previous save. Having reread the
        // layout, it holds the very revision this edit was made on: nothing conflicts.
        if (
          !pinned &&
          result.status === "conflict" &&
          result.reason === "revision_conflict" &&
          revision &&
          result.latest?.layout.revision === revision
        ) {
          result = await send(base, rebased);
        }
        if (result.status === "saved") {
          saved = true;
          queue.committed = { revision: result.revision, over: canonical() };
          entry.savedOver = canonical();
        }
        return result;
      } finally {
        if (!saved && queue.failures === failures) {
          queue.failures++;
          queue.edits = queue.edits.filter(({ savedOver }) => savedOver);
          // A conflict has reread the layout, which is now the one to build on.
          if (queue.committed?.over !== canonical()) queue.committed = undefined;
        }
        queue.length--;
        setWaiting((list) => list.filter((item) => item !== entry));
        done();
      }
    },
    [canonical, queue],
  );

  /** The edits the snapshot on screen lacks. One that failed, and those made on top of it, are not among them. */
  const unread = useCallback(
    (): PendingPublicPreview[] => queue.edits
      .filter(({ savedOver }) => !savedOver || savedOver === canonical())
      .map(({ scope, operations }) => ({ scope, operations })),
    [canonical, queue],
  );

  const savingNow = useMemo(() => new Set(waiting.flatMap(({ operations }) => operations.flatMap(savingKeys))), [waiting]);
  /** Whether an edit of this control is still being saved. `area` is a region, or "timeline" for its classes and leaves. */
  const isSaving = useCallback((area: string, id?: string) => savingNow.has(savingKey(area, id)), [savingNow]);

  return { saving: waiting.length > 0, isSaving, enqueue, unread };
}
