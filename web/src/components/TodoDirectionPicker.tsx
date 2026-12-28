import { useEffect, useMemo, useRef, useState } from "react";
import { t } from "../i18n";
import {
  buildReorganizeRequest,
  canTransferSupervision,
  type ReorganizeDirectionOption,
  type ReorganizeTarget,
  type TodoReorganizeRequest,
} from "../lib/todo-reorganize";
import { Button, cx } from "../ui/atoms";

function valueToDirectionTarget(value: string): ReorganizeTarget {
  const trimmed = value.trim();
  if (!trimmed) return { mode: "clear" };
  return { mode: "set", id: trimmed };
}

/**
 * Compact single-item direction picker panel rendered inside `TodoDetail`
 * strictly when `todos_v2 === true` (#15653, #16138).
 *
 * Applies a reorganize draft through the injected `onApply` (the owning feature's module client posts to the
 * Task Workspace reorganize route) with `include_children` defaulting to
 * `true` when the item has subtasks (so parent/child goals stay aligned unless
 * the user opts out) and `transfer_supervision` defaulting to `false` so
 * running Agents are never interrupted unless the user opts in.
 */
export function TodoDirectionPicker({
  todoId,
  currentDirectionId,
  currentDirectionLabel,
  currentDirectionInherited = false,
  childCount,
  directions,
  onApply,
  onClose,
}: {
  todoId: string;
  currentDirectionId?: string;
  currentDirectionLabel?: string;
  /** True when `currentDirectionId` is inherited (not explicitly set on `todo.direction_id`). */
  currentDirectionInherited?: boolean;
  childCount: number;
  directions: readonly ReorganizeDirectionOption[];
  onApply: (req: TodoReorganizeRequest) => Promise<void>;
  onClose: () => void;
}) {
  const normalizedCurrent = currentDirectionId?.trim() ?? "";
  const inherited = Boolean(currentDirectionInherited && normalizedCurrent);
  const [draft, setDraft] = useState(() => ({
    todoId,
    selectedValue: normalizedCurrent,
    includeChildren: true,
    transferSupervision: false,
  }));
  const [submitState, setSubmitState] = useState<{ todoId: string; submitting: boolean; error: string | null }>({
    todoId,
    submitting: false,
    error: null,
  });
  const mountedRef = useRef(true);
  const epochRef = useRef(0);
  const submittingRef = useRef(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      epochRef.current += 1;
      submittingRef.current = false;
    };
  }, []);

  useEffect(() => {
    epochRef.current += 1;
    submittingRef.current = false;
    setDraft({
      todoId,
      selectedValue: normalizedCurrent,
      includeChildren: true,
      transferSupervision: false,
    });
    setSubmitState({ todoId, submitting: false, error: null });
    // Reset only when switching to a different to-do; prop refreshes on the same to-do preserve the user's draft.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [todoId]);

  const currentDraft =
    draft.todoId === todoId
      ? draft
      : { todoId, selectedValue: normalizedCurrent, includeChildren: true, transferSupervision: false };
  const submitting = submitState.todoId === todoId ? submitState.submitting : false;
  const error = submitState.todoId === todoId ? submitState.error : null;

  const options = useMemo(() => {
    if (!normalizedCurrent || directions.some((d) => d.id === normalizedCurrent)) {
      return directions;
    }
    return [
      ...directions,
      {
        id: normalizedCurrent,
        label: currentDirectionLabel?.trim() || normalizedCurrent,
        active: false,
      },
    ];
  }, [directions, normalizedCurrent, currentDirectionLabel]);

  const optionIds = useMemo(() => new Set(options.map((d) => d.id)), [options]);
  const selectedMissing = Boolean(currentDraft.selectedValue && !optionIds.has(currentDraft.selectedValue));
  const selectedValue = selectedMissing ? normalizedCurrent : currentDraft.selectedValue;
  const includeChildren = currentDraft.includeChildren;
  const transferSupervision = currentDraft.transferSupervision;

  useEffect(() => {
    if (selectedMissing) {
      setDraft((prev) => (prev.todoId === todoId ? { ...prev, selectedValue: normalizedCurrent } : prev));
    }
  }, [selectedMissing, todoId, normalizedCurrent]);

  const activeDirectionIds = useMemo(
    () => new Set(directions.filter((d) => d.active).map((d) => d.id)),
    [directions],
  );

  const directionTarget = useMemo(() => valueToDirectionTarget(selectedValue), [selectedValue]);
  const transferAllowed = canTransferSupervision(directionTarget, activeDirectionIds);

  useEffect(() => {
    if (!transferAllowed && transferSupervision) {
      setDraft((prev) => (prev.todoId === todoId ? { ...prev, transferSupervision: false } : prev));
    }
  }, [transferAllowed, transferSupervision, todoId]);

  const changed =
    selectedValue.trim() !== normalizedCurrent ||
    (inherited && selectedValue.trim() !== "");
  const request = useMemo(() => {
    if (!changed) return null;
    return buildReorganizeRequest({
      ids: [todoId],
      partOf: { mode: "keep" },
      direction: directionTarget,
      includeChildren: childCount > 0 && includeChildren,
      transferSupervision,
      activeDirectionIds,
    });
  }, [changed, todoId, directionTarget, childCount, includeChildren, transferSupervision, activeDirectionIds]);

  const handleSubmit = async () => {
    if (!request || submittingRef.current) return;
    const epoch = epochRef.current;
    submittingRef.current = true;
    setSubmitState({ todoId, submitting: true, error: null });
    try {
      await onApply(request);
      if (!mountedRef.current || epochRef.current !== epoch) return;
      onClose();
    } catch (e) {
      if (!mountedRef.current || epochRef.current !== epoch) return;
      setSubmitState({ todoId, submitting: false, error: e instanceof Error ? e.message : String(e) });
    } finally {
      if (epochRef.current === epoch) {
        submittingRef.current = false;
        if (mountedRef.current) {
          setSubmitState((prev) => (prev.todoId === todoId ? { ...prev, submitting: false } : prev));
        }
      }
    }
  };

  return (
    <section
      aria-label={t("todos.detail_change_direction_region")}
      data-testid="todo-detail-direction-panel"
      className="mb-3 rounded-control border border-line bg-surface p-3"
    >
      <div className="flex flex-col gap-2">
        {inherited && (
          <p data-testid="todo-detail-direction-inherited" className="text-submeta text-ink-3">
            {t("todos.detail_direction_inherited_picker_hint", {
              name: currentDirectionLabel?.trim() || normalizedCurrent,
            })}
          </p>
        )}
        <label className="flex flex-col gap-1">
          <span className="text-label font-medium text-ink-2">{t("todos.reorganize_direction_label")}</span>
          <select
            data-testid="todo-detail-direction-select"
            aria-label={t("todos.reorganize_direction_label")}
            value={selectedValue}
            disabled={submitting}
            onChange={(e) => {
              const val = e.target.value;
              setDraft({ ...currentDraft, selectedValue: val });
              setSubmitState((prev) => (prev.todoId === todoId ? { ...prev, error: null } : prev));
            }}
            className="h-8 w-full min-w-0 rounded-control border border-line bg-inset px-2 text-xs text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 disabled:opacity-50"
          >
            <option value="">{t("todos.reorganize_direction_clear")}</option>
            {options.map((d) => (
              <option key={d.id} value={d.id}>
                {d.label}
              </option>
            ))}
          </select>
        </label>

        {(childCount > 0 || transferAllowed) && (
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-ink-2">
            {childCount > 0 && (
              <label className="inline-flex cursor-pointer items-center gap-1.5 select-none">
                <input
                  type="checkbox"
                  data-testid="todo-direction-include-children"
                  checked={includeChildren}
                  disabled={submitting}
                  onChange={(e) => setDraft({ ...currentDraft, includeChildren: e.target.checked })}
                  className="size-3.5 accent-accent"
                />
                <span>{t("todos.direction_include_children", { count: childCount })}</span>
              </label>
            )}
            {transferAllowed && (
              <label
                className={cx(
                  "inline-flex cursor-pointer items-center gap-1.5 select-none text-ink-2",
                )}
              >
                <input
                  type="checkbox"
                  data-testid="todo-detail-direction-transfer-supervision"
                  checked={transferSupervision}
                  disabled={submitting}
                  onChange={(e) => setDraft({ ...currentDraft, transferSupervision: e.target.checked })}
                  className="size-3.5 accent-accent"
                />
                <span>{t("todos.reorganize_transfer_supervision")}</span>
              </label>
            )}
          </div>
        )}

        <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
          <span className="text-submeta text-ink-3">{t("todos.detail_change_direction_hint")}</span>
          <div className="flex items-center gap-1.5">
            <Button
              tone="quiet"
              size="sm"
              disabled={submitting}
              onClick={onClose}
              testId="todo-detail-direction-cancel"
              className="whitespace-nowrap text-xs"
            >
              {t("common.cancel")}
            </Button>
            <Button
              tone="accent"
              size="sm"
              busy={submitting}
              disabled={!request || submitting}
              onClick={() => void handleSubmit()}
              testId="todo-detail-direction-apply"
              className="whitespace-nowrap text-xs"
            >
              {t("todos.reorganize_apply")}
            </Button>
          </div>
        </div>

        {error && (
          <p role="alert" data-testid="todo-detail-direction-error" className="text-xs text-red">
            {error}
          </p>
        )}
      </div>
    </section>
  );
}
