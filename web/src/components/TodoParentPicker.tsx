import { useEffect, useMemo, useRef, useState } from "react";
import { t } from "../i18n";
import {
  buildReorganizeRequest,
  eligibleParentTargets,
  type ReorganizeTarget,
  type TodoReorganizeRequest,
} from "../lib/todo-reorganize";
import type { Todo } from "../lib/todos";
import { Button } from "../ui/atoms";

function valueToParentTarget(value: string): ReorganizeTarget {
  const trimmed = value.trim();
  if (!trimmed) return { mode: "clear" };
  return { mode: "set", id: trimmed };
}

/**
 * Compact single-item parent goal (`part_of`) picker panel rendered inside `TodoDetail`
 * strictly when `todos_v2 === true` (#16100).
 *
 * Applies the parent goal (`part_of`) through the injected `onApply` (the owning feature's module client posts to
 * the Task Workspace reorganize route) with `part_of` only (`transfer_supervision: false`)
 * so running Agents are never interrupted.
 */
export function TodoParentPicker({
  todoId,
  currentParentId,
  currentParentTitle,
  todos,
  onApply,
  onClose,
}: {
  todoId: string;
  currentParentId?: string;
  currentParentTitle?: string;
  todos: readonly Todo[];
  onApply: (req: TodoReorganizeRequest) => Promise<void>;
  onClose: () => void;
}) {
  const normalizedCurrent = currentParentId?.trim() ?? "";
  const [draft, setDraft] = useState(() => ({
    todoId,
    selectedValue: normalizedCurrent,
    searchQuery: "",
  }));
  const [submitState, setSubmitState] = useState<{
    todoId: string;
    action: "apply" | "promote" | null;
    error: string | null;
  }>({ todoId, action: null, error: null });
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
      searchQuery: "",
    });
    setSubmitState({ todoId, action: null, error: null });
    // Reset only when switching to a different to-do; prop refreshes on the same to-do preserve the user's draft.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [todoId]);

  const currentDraft =
    draft.todoId === todoId ? draft : { todoId, selectedValue: normalizedCurrent, searchQuery: "" };
  const submittingAction = submitState.todoId === todoId ? submitState.action : null;
  const error = submitState.todoId === todoId ? submitState.error : null;
  const submitting = submittingAction !== null;

  const options = useMemo(() => {
    const eligible = eligibleParentTargets(todos, [todoId]).filter(
      (td) => !td.done_at && !td.part_of?.trim(),
    );
    const list = eligible.map((td) => ({ id: td.id, title: td.title }));
    if (normalizedCurrent && !list.some((item) => item.id === normalizedCurrent)) {
      list.push({
        id: normalizedCurrent,
        title: currentParentTitle?.trim() || normalizedCurrent,
      });
    }
    return list;
  }, [todos, todoId, normalizedCurrent, currentParentTitle]);

  const optionIds = useMemo(() => new Set(options.map((item) => item.id)), [options]);
  const selectedMissing = Boolean(currentDraft.selectedValue && !optionIds.has(currentDraft.selectedValue));
  const selectedValue = selectedMissing ? normalizedCurrent : currentDraft.selectedValue;
  const searchQuery = currentDraft.searchQuery;

  useEffect(() => {
    if (selectedMissing) {
      setDraft((prev) => (prev.todoId === todoId ? { ...prev, selectedValue: normalizedCurrent } : prev));
    }
  }, [selectedMissing, todoId, normalizedCurrent]);

  const filteredOptions = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return options;
    return options.filter((item) => item.id === selectedValue || item.title.toLowerCase().includes(q));
  }, [options, searchQuery, selectedValue]);

  const hasSearchMatch = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return true;
    return options.some((item) => item.title.toLowerCase().includes(q));
  }, [options, searchQuery]);

  const changed = selectedValue.trim() !== normalizedCurrent;
  const request = useMemo(() => {
    if (!changed) return null;
    return buildReorganizeRequest({
      ids: [todoId],
      partOf: valueToParentTarget(selectedValue),
      direction: { mode: "keep" },
      includeChildren: false,
      transferSupervision: false,
    });
  }, [changed, todoId, selectedValue]);

  const promoteRequest = useMemo(() => {
    if (!normalizedCurrent) return null;
    return buildReorganizeRequest({
      ids: [todoId],
      partOf: { mode: "clear" },
      direction: { mode: "keep" },
      includeChildren: false,
      transferSupervision: false,
    });
  }, [normalizedCurrent, todoId]);

  const submitRequest = async (req: TodoReorganizeRequest | null, action: "apply" | "promote") => {
    if (!req || submittingRef.current) return;
    const epoch = epochRef.current;
    submittingRef.current = true;
    setSubmitState({ todoId, action, error: null });
    try {
      await onApply(req);
      if (!mountedRef.current || epochRef.current !== epoch) return;
      onClose();
    } catch (e) {
      if (!mountedRef.current || epochRef.current !== epoch) return;
      setSubmitState({ todoId, action: null, error: e instanceof Error ? e.message : String(e) });
    } finally {
      if (epochRef.current === epoch) {
        submittingRef.current = false;
        if (mountedRef.current) {
          setSubmitState((prev) => (prev.todoId === todoId ? { ...prev, action: null } : prev));
        }
      }
    }
  };

  return (
    <section
      aria-label={t("todos.detail_change_parent_region")}
      data-testid="todo-detail-parent-panel"
      className="mb-3 rounded-control border border-line bg-surface p-3"
    >
      <div className="flex flex-col gap-2">
        <div className="flex flex-col gap-1.5">
          <span className="text-label font-medium text-ink-2">{t("todos.reorganize_part_of_label")}</span>
          <input
            type="search"
            value={searchQuery}
            disabled={submitting}
            data-testid="todo-detail-parent-search"
            aria-label={t("todos.detail_parent_search_aria")}
            placeholder={t("todos.detail_parent_search_placeholder")}
            onChange={(e) => setDraft({ ...currentDraft, searchQuery: e.target.value })}
            className="h-7 w-full min-w-0 rounded-control border border-line bg-inset px-2 text-xs text-ink outline-none placeholder:text-ink-3 focus-visible:ring-2 focus-visible:ring-accent/40 disabled:opacity-50"
          />
          <select
            data-testid="todo-detail-parent-select"
            aria-label={t("todos.reorganize_part_of_label")}
            value={selectedValue}
            disabled={submitting}
            onChange={(e) => {
              const val = e.target.value;
              setDraft({ ...currentDraft, selectedValue: val });
              setSubmitState((prev) => (prev.todoId === todoId ? { ...prev, error: null } : prev));
            }}
            className="h-8 w-full min-w-0 rounded-control border border-line bg-inset px-2 text-xs text-ink focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 disabled:opacity-50"
          >
            <option value="">{t("todos.detail_parent_standalone")}</option>
            {filteredOptions.map((p) => (
              <option key={p.id} value={p.id}>
                {p.title}
              </option>
            ))}
          </select>
          {!hasSearchMatch && (
            <p data-testid="todo-detail-parent-no-match" className="text-submeta text-ink-3">
              {t("todos.detail_parent_search_empty")}
            </p>
          )}
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2 pt-0.5">
          <span className="text-submeta text-ink-3">{t("todos.detail_change_parent_hint")}</span>
          <div className="flex flex-wrap items-center gap-1.5">
            {promoteRequest && (
              <Button
                tone="quiet"
                size="sm"
                busy={submittingAction === "promote"}
                disabled={submitting}
                onClick={() => void submitRequest(promoteRequest, "promote")}
                testId="todo-detail-parent-promote"
                className="whitespace-nowrap text-xs"
              >
                {t("todos.detail_promote_top_level")}
              </Button>
            )}
            <Button
              tone="quiet"
              size="sm"
              disabled={submitting}
              onClick={onClose}
              testId="todo-detail-parent-cancel"
              className="whitespace-nowrap text-xs"
            >
              {t("common.cancel")}
            </Button>
            <Button
              tone="accent"
              size="sm"
              busy={submittingAction === "apply"}
              disabled={!request || submitting}
              onClick={() => void submitRequest(request, "apply")}
              testId="todo-detail-parent-apply"
              className="whitespace-nowrap text-xs"
            >
              {t("todos.reorganize_apply")}
            </Button>
          </div>
        </div>

        {error && (
          <p role="alert" data-testid="todo-detail-parent-error" className="text-xs text-red">
            {error}
          </p>
        )}
      </div>
    </section>
  );
}
