// Derives per-step transcript anchors for PlanReveal and lands on anchored plan steps / work groups on demand.
// Kept out of latest-plan.ts so the chat's first-screen bundle pays zero bytes when no plan is shown.
import type { Segment } from "../../lib/turns";
import { hubPlan, isPlanStep, stepPlan, type PlanList, type PlanStepAnchor, type Todo } from "../../lib/work-groups";
import { prefersReducedMotion, scrollBehavior } from "../../ui/stream/motion";
import { openExpanded } from "./expanded";
import { openToCall } from "./jump";
import { headOf, workHeadCover } from "./work-head";
import { workActionRow, workTaskCard, workWorkflowCard } from "./WorkGroup";

const loadWorkDetails = () => Promise.allSettled([workActionRow.load(), workWorkflowCard.load(), workTaskCard.load()]);

const SCROLLER = "[data-chat-scroll]";
const HIGHLIGHT_MS = 1800;
const SESSION_PLAN_ID = "session-plan";
const activeHighlights = new WeakMap<Element, { cancel: () => void }>();

const normStatus = (s?: string): Todo["status"] => (s === "completed" || s === "in_progress" ? s : "pending");

/** Same turn-start predicate as latest-plan.ts: a message written directly by the user opens a new turn. */
function startsTurn(seg: Segment): boolean {
  const u = seg.user;
  return !!u && !u.injected && !u.from && !u.source && !u.queued && !seg.supervision;
}

function segmentOwnsPlan(seg: Segment, planId: string): boolean {
  for (const st of seg.steps) {
    if (st.id === planId) return true;
    if (st.kind === "fold" && st.item.fold?.tasks?.some((t) => t.source_item_id === planId)) return true;
  }
  return false;
}

/**
 * Derives a minimal DOM anchor for each step in `plan.todos` by walking plan updates (`TodoWrite`, `TaskCreate`,
 * `TaskUpdate`, `TaskList`, and folded task snapshots) across the turn that owns `plan`.
 *
 * - Started steps (`in_progress` / `completed`) anchor to the first tool call (`tool_use_id`) where they entered
 *   `in_progress`, else where they were marked `completed`, else `{ planId }` when no tool call id exists.
 * - Unstarted `pending` steps receive `undefined` so PlanReveal keeps them non-interactive rather than fabricating
 *   a misleading jump target.
 */
export function planStepAnchors(segs: readonly Segment[], plan: PlanList & { id?: string }): ReadonlyArray<PlanStepAnchor | undefined> {
  if (!plan.todos.length) return [];
  if (!segs.length) return plan.todos.map((todo) => todo.anchor);
  // The session plan is a synthetic fallback with no transcript step owning its id. Do not scan loaded history for it:
  // keep the O(plan size) plan-id fallback, which the chip's own visibility gate can disable when work steps are hidden.
  if (plan.id === SESSION_PLAN_ID) {
    return plan.todos.map((todo) => todo.anchor ?? (todo.status === "pending" ? undefined : { planId: SESSION_PLAN_ID }));
  }

  let endIdx = -1;
  if (plan.id) {
    for (let i = segs.length - 1; i >= 0; i--) {
      if (segmentOwnsPlan(segs[i], plan.id)) {
        endIdx = i;
        break;
      }
    }
  }
  const scanEnd = endIdx >= 0 ? endIdx : segs.length - 1;
  let startIdx = 0;
  for (let i = scanEnd; i >= 0; i--) {
    if (startsTurn(segs[i])) {
      startIdx = i;
      break;
    }
  }

  const inProgById = new Map<string, string>();
  const doneById = new Map<string, string>();
  const inProgBySlot = new Map<string, string>();
  const doneBySlot = new Map<string, string>();
  const inProgByText = new Map<string, string>();
  const doneByText = new Map<string, string>();
  let finalIds: (string | undefined)[] = [];

  const clearAll = () => {
    inProgById.clear();
    doneById.clear();
    inProgBySlot.clear();
    doneBySlot.clear();
    inProgByText.clear();
    doneByText.clear();
    finalIds = [];
  };

  const record = (call: string, id: string | undefined, content: string, index: number, status: Todo["status"]) => {
    const norm = content.trim();
    const taskId = id && id.startsWith("task:") ? id : undefined;
    if (status === "in_progress") {
      if (taskId && !inProgById.has(taskId)) inProgById.set(taskId, call);
      if (norm) {
        if (index >= 0) {
          const slot = `${index}\0${norm}`;
          if (!inProgBySlot.has(slot)) inProgBySlot.set(slot, call);
        }
        if (!inProgByText.has(norm)) inProgByText.set(norm, call);
      }
    } else if (status === "completed") {
      if (taskId && !doneById.has(taskId)) doneById.set(taskId, call);
      if (norm) {
        if (index >= 0) {
          const slot = `${index}\0${norm}`;
          if (!doneBySlot.has(slot)) doneBySlot.set(slot, call);
        }
        if (!doneByText.has(norm)) doneByText.set(norm, call);
      }
    }
  };

  for (let i = startIdx; i <= scanEnd; i++) {
    for (const st of segs[i].steps) {
      if (st.kind === "fold") {
        const fold = st.item.fold;
        for (const snap of fold?.tasks ?? []) {
          const call = snap.source_tool_use_id;
          if (!call) continue;
          const isTodoReplace = snap.replace === "todo";
          snap.entries.forEach((entry, idx) => {
            const status = normStatus(entry.status ?? snap.fallback_status);
            record(call, entry.id, entry.subject ?? "", isTodoReplace ? idx : -1, status);
          });
        }
        if (plan.id && st.id === plan.id && fold?.plan_snapshot) {
          finalIds = fold.plan_snapshot.items.flatMap((it) => (it.subject || it.active_form ? [it.id] : []));
        } else if (plan.id && fold?.tasks) {
          const matched = fold.tasks.findLast((snap) => snap.source_item_id === plan.id);
          if (matched) finalIds = matched.entries.flatMap((e) => (e.subject ? [e.id] : []));
        }
        continue;
      }
      if (st.kind !== "tool" || !isPlanStep(st)) continue;
      const call = st.use.tool_use_id;
      const hub = hubPlan(st);
      if (hub) {
        if (hub.items.length === 0) {
          clearAll();
          continue;
        }
        const items = hub.items.flatMap((it) => {
          const content = it.subject || it.active_form || "";
          return content ? [{ id: it.id, content, status: normStatus(it.status) }] : [];
        });
        if (call) items.forEach((it, idx) => record(call, it.id, it.content, idx, it.status));
        if (plan.id && st.id === plan.id) finalIds = items.map((it) => it.id);
        continue;
      }
      const own = stepPlan(st);
      if (!own) continue;
      if (own.todos.length === 0) {
        clearAll();
        continue;
      }
      if (call) own.todos.forEach((todo, idx) => record(call, undefined, todo.content, idx, todo.status));
      if (plan.id && st.id === plan.id) finalIds = own.todos.map(() => undefined);
    }
  }

  return plan.todos.map((todo, i): PlanStepAnchor | undefined => {
    if (todo.anchor) return todo.anchor;
    const id = finalIds[i];
    const taskId = id && id.startsWith("task:") ? id : undefined;
    const norm = todo.content.trim();
    const slot = norm ? `${i}\0${norm}` : "";

    if (todo.status === "pending") {
      // Only keep an anchor for a pending step if this exact step previously entered in_progress in the same turn.
      const prior = (taskId ? inProgById.get(taskId) : undefined) ?? (slot ? inProgBySlot.get(slot) : undefined);
      return prior ? { call: prior } : undefined;
    }

    const inProg =
      (taskId ? inProgById.get(taskId) : undefined) ??
      (slot ? inProgBySlot.get(slot) : undefined) ??
      (norm ? inProgByText.get(norm) : undefined);
    if (inProg) return { call: inProg };

    const done =
      (taskId ? doneById.get(taskId) : undefined) ??
      (slot ? doneBySlot.get(slot) : undefined) ??
      (norm ? doneByText.get(norm) : undefined);
    if (done) return { call: done };

    return plan.id ? { planId: plan.id } : undefined;
  });
}

/** Resolves the `[data-chat-scroll]` container owning `origin` (works for both PlanChip in-stream and PlanPill in-dock). */
export function findPlanScroller(origin: HTMLElement | null): HTMLElement | null {
  if (!origin) return null;
  const direct = origin.closest<HTMLElement>(SCROLLER);
  if (direct) return direct;
  const dock = origin.closest<HTMLElement>("[data-chat-dock]");
  const sibling = dock?.parentElement?.querySelector<HTMLElement>(SCROLLER) ?? null;
  return sibling ?? document.querySelector<HTMLElement>(SCROLLER);
}

const FOCUSABLE_SELECTOR =
  'button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), summary, [tabindex]:not([tabindex="-1"]), [contenteditable="true"], [contenteditable=""]';

/** The landed transcript row/chip for an anchor, within the same chat scroller as the opening trigger. */
export function planLandingTarget(anchor: PlanStepAnchor, origin: HTMLElement | null): HTMLElement | null {
  const scroller = findPlanScroller(origin);
  if (!scroller) return null;
  if (anchor.call) {
    return scroller.querySelector<HTMLElement>(`[data-tool-use="${escapeAttr(anchor.call)}"]`);
  }
  if (anchor.planId) {
    return scroller.querySelector<HTMLElement>(`[data-plan-id="${escapeAttr(anchor.planId)}"]`);
  }
  return null;
}

/** Focuses a focusable landing target once the jump has rendered it; otherwise leaves focus on the trigger. */
export function restorePlanFocus(anchor: PlanStepAnchor, origin: HTMLElement | null): void {
  // One clock for the whole deadline: mixing performance.now() (time origin) with Date.now() (epoch) makes the
  // deadline look long expired in real browsers. Date.now is also the clock Vitest's fake timers advance.
  const started = Date.now();
  let attempts = 0;
  const tick = () => {
    const target = planLandingTarget(anchor, origin);
    if (target) {
      if (target.matches(FOCUSABLE_SELECTOR) && document.activeElement === origin) target.focus();
      return;
    }
    if (attempts++ < 100 && Date.now() - started < 4000) {
      setTimeout(tick, 50);
    } else if (origin && document.activeElement === document.body) {
      origin.focus();
    }
  };
  setTimeout(tick, 0);
}

/** Escapes an attribute value safely even in test environments without `CSS.escape`. */
export function escapeAttr(value: string): string {
  return typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(value) : value.replace(/["\\]/g, "\\$&");
}

/** Applies a brief, gentle design-token highlight (`var(--accent-tint)`) without flashing or lingering inline styles. */
export function highlightLanded(scroller: Element | null, target: HTMLElement): void {
  const key = scroller ?? target.ownerDocument.body;
  activeHighlights.get(key)?.cancel();

  const clearAttr = () => {
    delete target.dataset.planJumpHighlight;
  };
  target.dataset.planJumpHighlight = "true";

  const fades = !prefersReducedMotion();
  const tint = "var(--accent-tint)";
  const computed = typeof getComputedStyle === "function" ? getComputedStyle(target) : null;
  const resting = computed?.backgroundColor || "transparent";
  const rounded = computed && (!computed.borderRadius || computed.borderRadius === "0px") ? { borderRadius: "var(--radius-control)" } : {};
  const anim = target.animate?.(
    [
      { backgroundColor: tint, ...rounded, offset: 0 },
      { backgroundColor: tint, ...rounded, offset: fades ? 0.55 : 0.75 },
      { backgroundColor: fades ? resting : tint, ...rounded, offset: 1 },
    ],
    { duration: HIGHLIGHT_MS, easing: "ease-out" },
  );

  let timer: ReturnType<typeof setTimeout> | undefined;
  let cleaned = false;
  const finish = () => {
    if (cleaned) return;
    cleaned = true;
    if (timer !== undefined) clearTimeout(timer);
    clearAttr();
    if (activeHighlights.get(key)?.cancel === cancel) activeHighlights.delete(key);
  };
  const cancel = () => {
    anim?.cancel();
    finish();
  };

  activeHighlights.set(key, { cancel });
  if (anim && typeof anim.addEventListener === "function") {
    anim.addEventListener("finish", finish, { once: true });
    anim.addEventListener("cancel", finish, { once: true });
  }
  timer = setTimeout(finish, HIGHLIGHT_MS + 100);
}

/** Smoothly centers `target` inside `[data-chat-scroll]`, accounting for sticky work headers and `prefers-reduced-motion`. */
export function scrollElementInScroller(scroller: HTMLElement, target: HTMLElement): void {
  const scRect = scroller.getBoundingClientRect();
  const rowRect = target.getBoundingClientRect();
  const cover = workHeadCover(target);
  const centerOffset = (scroller.clientHeight - cover - rowRect.height) / 2 + cover;
  const top = Math.max(0, scroller.scrollTop + rowRect.top - scRect.top - Math.max(cover, centerOffset));
  if (typeof scroller.scrollTo === "function") {
    scroller.scrollTo({ top, behavior: scrollBehavior() });
  } else {
    scroller.scrollTop = top;
  }
}

/** Opens a collapsed `[data-work-group]` through `openExpanded` (when scoped) or its disclosure button fallback. */
function expandWorkGroup(group: HTMLElement, scope?: string): void {
  const groupId = group.getAttribute("data-group-id");
  if (scope && groupId) {
    openExpanded([scope + groupId]);
    return;
  }
  const toggle = group.querySelector<HTMLButtonElement>(":scope > button[aria-expanded=\"false\"], :scope > [data-work-head] > button[aria-expanded=\"false\"]");
  toggle?.click();
}

const nextFrame = () => new Promise<void>((resolve) => {
  if (typeof requestAnimationFrame === "function") requestAnimationFrame(() => resolve());
  else setTimeout(resolve, 16);
});

/** Lands on the work group carrying `[data-plan-id]` inside ChatView, expanding it if collapsed and highlighting its header. */
export async function landOnPlanChip({ planId, scope, current, scroller, start, land }: {
  planId: string;
  scope: string;
  current: () => boolean;
  scroller: () => HTMLElement | null;
  start: () => void;
  land: (row: HTMLElement, topOffset: number) => void;
}): Promise<boolean> {
  const selector = `[data-plan-id="${escapeAttr(planId)}"]`;
  let chip: HTMLElement | null = null;
  for (let n = 0; n < 20 && !chip; n++) {
    if (!current()) return false;
    chip = scroller()?.querySelector<HTMLElement>(selector) ?? null;
    if (!chip) await nextFrame();
  }
  const sc = scroller();
  if (!chip || !sc || !current()) return false;
  const group = chip.closest<HTMLElement>("[data-work-group]");
  if (group) expandWorkGroup(group, scope);
  start();
  await nextFrame();
  if (!current()) return false;
  const target = (group ? headOf(group) : null) ?? chip;
  land(target, -(sc.clientHeight - target.getBoundingClientRect().height) / 3);
  highlightLanded(sc, target);
  return true;
}

/** Direct DOM fallback jump when PlanChip / PlanPill is rendered outside ChatView's jump handlers (e.g. standalone views/tests). */
export async function landOnStepDom({ anchor, scope, origin }: {
  anchor: PlanStepAnchor;
  scope?: string;
  origin: HTMLElement | null;
}): Promise<boolean> {
  const sc = findPlanScroller(origin);
  if (!sc) return false;

  if (anchor.call) {
    const details = loadWorkDetails();
    if (scope) openToCall(scope, anchor.call);
    await details;
    const selector = `[data-tool-use="${escapeAttr(anchor.call)}"]`;
    let row: HTMLElement | null = null;
    for (let n = 0; n < 20; n++) {
      row = sc.querySelector<HTMLElement>(selector);
      if (row) break;
      await nextFrame();
    }
    if (!row) return false;
    scrollElementInScroller(sc, row);
    highlightLanded(sc, row);
    return true;
  }

  if (anchor.planId) {
    const chip = sc.querySelector<HTMLElement>(`[data-plan-id="${escapeAttr(anchor.planId)}"]`);
    if (!chip) return false;
    const group = chip.closest<HTMLElement>("[data-work-group]");
    if (group) expandWorkGroup(group, scope);
    await nextFrame();
    const target = (group ? headOf(group) : null) ?? chip;
    scrollElementInScroller(sc, target);
    highlightLanded(sc, target);
    return true;
  }

  return false;
}
