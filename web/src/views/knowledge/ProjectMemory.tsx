// A project's effective long-term memory (#33599, PR #44155): the outcomes, decisions and pitfalls Persona keeps in
// memory.jsonl and hands to the model on later snapshots and dispatches. The owner reads them on the project page and
// retires one that is stale (DELETE .../memory/{record}, optional reason); a retired record stops reaching the model
// without being deleted from the store. The section is drawn only once the hub answers the list route: an old hub
// without it answers 404/405/501 and the section stays hidden, exactly like the lessons section.
//
// The desk keeps one controller for the preview, the full-text reader and retirement. Its identity is the credential,
// the assistant and the project (the scope key) plus the open generation: changing any of them drops every pending
// read, dialog, selection and notice so nothing from an old page can paint the new one. A cancelled read is never a
// server withdrawal; opening the project again reads the list anew.
import { Suspense, useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { ApiError, isAbort } from "../../lib/api";
import { plainErrorText } from "./plain-error";
import { ago, whenExact } from "../../lib/format";
import { onHubEvent } from "../../lib/store";
import { lazyPage } from "../../lib/lazy-page";
import { MANAGER_HEADER, messageManager, sameManager } from "../../lib/manager-choice";
import { ONE_PANE } from "../../lib/viewport";
import { Button, Dialog, Loading, cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { SegmentedTrack, onSegmentKey } from "../../ui/Segmented";
import { Card, SectionTitle } from "./KBParts";
import {
  getProjectMemory,
  isProjectMemoryUnavailableStatus,
  retireProjectMemory,
  type ProjectMemoryAuth,
  type ProjectMemoryListOptions,
  type ProjectMemoryRecord,
  type ProjectMemoryRetireResponse,
} from "../../lib/kb-project-memory";

/** Records shown before "Show all". */
const MEMORY_SHOWN = 5;
/** The server clips an owner reason to this many runes (memoryReasonMaxRunes). */
export const MEMORY_REASON_MAX = 500;

const TYPE_KEY: Record<string, string> = {
  outcome: "kind_outcome",
  decision: "kind_decision",
  pitfall: "kind_pitfall",
};

const FILTER_TYPES = ["all", "decision", "outcome", "pitfall"] as const;
type MemoryTypeFilter = (typeof FILTER_TYPES)[number];

/** The reader chunk loads only when a record is opened; the list alone never pulls it. */
export const ProjectMemoryReaderChunk = lazyPage(
  () => import("./ProjectMemoryReader").then((m) => m.ProjectMemoryReader),
  { listed: false },
);

export type ProjectMemoryNoticeTone = "info" | "error";

export interface ProjectMemoryNotice {
  tone: ProjectMemoryNoticeTone;
  text: string;
}

export interface ProjectMemoryViewProps {
  phase: "loading" | "ready" | "error" | "unavailable";
  records: ProjectMemoryRecord[];
  error?: string;
  /** Showing the last successful read while the latest refresh failed. */
  stale?: boolean;
  staleError?: string;
  showAll: boolean;
  typeFilter?: string;
  query?: string;
  selectedId?: string | null;
  selectedRecord?: ProjectMemoryRecord | null;
  /** The record read last, kept marked after returning to the list so the reader lands back on it. */
  lastReadId?: string | null;
  notice?: ProjectMemoryNotice | null;
  retiring: ProjectMemoryRecord | null;
  shownRecord?: ProjectMemoryRecord | null;
  reason: string;
  retireBusy?: boolean;
  retireError?: string;
  now?: number | (() => number);
  formatAgo?: (iso: string) => string;
  onToggleAll: () => void;
  onRetry: () => void;
  onTypeFilterChange: (value: string) => void;
  onQueryChange: (value: string) => void;
  onClearFilters: () => void;
  onOpenRecord: (record: ProjectMemoryRecord) => void;
  onCloseRecord: () => void;
  onDismissNotice?: () => void;
  onOpenRetire: (record: ProjectMemoryRecord) => void;
  onCloseRetire: () => void;
  onReasonChange: (value: string) => void;
  onConfirmRetire: () => void;
}

export interface RetireMemoryDialogViewProps {
  record: ProjectMemoryRecord | null;
  shownRecord?: ProjectMemoryRecord | null;
  reason: string;
  busy?: boolean;
  error?: string;
  now?: number | (() => number);
  formatAgo?: (iso: string) => string;
  onReasonChange: (value: string) => void;
  onConfirm: () => void;
  onClose: () => void;
}

/** The hub calls and optional test/host seams. */
export interface ProjectMemoryDeps {
  list: (signal?: AbortSignal, options?: ProjectMemoryListOptions) => Promise<{ records: ProjectMemoryRecord[] }>;
  retire: (record: string, reason: string, signal?: AbortSignal) => Promise<ProjectMemoryRetireResponse>;
  /** Subscribe to this project's `kb.changed` (`what: "memory"`) frames; defaults to the global hub socket. */
  subscribeChanged?: (listener: () => void) => () => void;
  /** Identity of the open desk: credential, assistant and project. Changing it remounts the controller. */
  scopeKey?: string;
  now?: number | (() => number);
  formatAgo?: (iso: string) => string;
  /** Format thrown errors (defaults to plainErrorText). */
  formatError?: (error: unknown) => string;
  /** Error observer for a failed background read or retire. */
  onError?: (message: string) => void;
  /** Optional custom section renderer (the pilot tabbed page wraps it in a collapsible disclosure). */
  renderView?: (props: ProjectMemoryViewProps) => ReactNode;
}

export interface ProjectMemoryProps {
  deps: ProjectMemoryDeps;
  current: () => boolean;
}

const noopSubscribe = () => () => {};

function resolveNow(now?: number | (() => number)): number | undefined {
  return now === undefined ? undefined : typeof now === "function" ? now() : now;
}

function formatRecordedAt(
  iso: string | undefined,
  formatAgo?: (iso: string) => string,
  now?: number | (() => number),
): string {
  if (!iso) return "";
  if (formatAgo) return formatAgo(iso);
  if (now !== undefined) return ago(iso, resolveNow(now));
  return ago(iso);
}

function safeFormatError(fmt: ((error: unknown) => string) | undefined, error: unknown): string {
  if (!fmt) return plainErrorText(error);
  try {
    return fmt(error);
  } catch {
    return plainErrorText(error);
  }
}

function isUnavailable(error: unknown): boolean {
  return error instanceof ApiError && isProjectMemoryUnavailableStatus(error.status);
}

function normalizeRecords(value: unknown): ProjectMemoryRecord[] {
  if (typeof value !== "object" || value === null) return [];
  const records = (value as { records?: unknown }).records;
  if (!Array.isArray(records)) return [];
  const out: ProjectMemoryRecord[] = [];
  for (const raw of records) {
    if (typeof raw !== "object" || raw === null) continue;
    const record = raw as Partial<ProjectMemoryRecord>;
    if (typeof record.id !== "string" || record.id === "") continue;
    out.push({
      id: record.id,
      type: typeof record.type === "string" ? record.type : "",
      text: typeof record.text === "string" ? record.text : "",
      ...(typeof record.recorded_at === "string" && record.recorded_at ? { recorded_at: record.recorded_at } : {}),
    });
  }
  return out;
}

/** The assistant named by a request's auth headers, matching the page's current assistant. */
function authManager(auth: ProjectMemoryAuth): string | undefined {
  for (const [name, value] of Object.entries(auth.headers ?? {})) {
    if (name.toLowerCase() === MANAGER_HEADER.toLowerCase()) return value;
  }
  return undefined;
}

/** Default subscription: the same `kb.changed` project-memory notification settlement and the model tool emit. */
function subscribeProjectMemoryChanged(
  project: string,
  listener: () => void,
  canonicalId?: () => string | undefined,
  manager?: string,
): () => void {
  return onHubEvent("kb.changed", (msg) => {
    // kb.KindProject is the plural "projects", matching the KB kind used on the project page.
    if (msg.kind !== "projects" || msg.what !== "memory") return;
    // A frame without `manager` belongs to the hub's built-in assistant; only the page's assistant refreshes.
    if (!sameManager(messageManager(msg), manager)) return;
    const eventId = typeof msg.id === "string" ? msg.id.toLowerCase() : "";
    const known = [project, canonicalId?.()]
      .filter((value): value is string => typeof value === "string" && value.length > 0)
      .map((value) => value.toLowerCase());
    // An id-less frame (or a hub that omits it) is addressed to the open page's project; refetch rather than miss it.
    if (eventId && known.length > 0 && !known.includes(eventId)) return;
    listener();
  });
}

function fingerprintScope(value: string): string {
  let h1 = 0x811c9dc5;
  let h2 = 0x01000193;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    h1 = Math.imul(h1 ^ code, 0x01000193);
    h2 = Math.imul(h2 ^ code, 0x01000193) ^ (h2 >>> 13);
  }
  return `${value.length}:${(h1 >>> 0).toString(16)}:${(h2 >>> 0).toString(16)}`;
}

/** Identity of one open desk: credential (owner and token fingerprint), assistant header and project. */
export function projectMemoryScopeKey(project: string, auth: ProjectMemoryAuth): string {
  const headers = Object.entries(auth.headers ?? {})
    .map(([name, value]) => `${name.toLowerCase()}=${value}`)
    .sort();
  return JSON.stringify([auth.tokenOwner ?? "", fingerprintScope(auth.token ?? ""), headers, project]);
}

/** Builds the REST deps for one project, matching the lessons route's auth and encoding. */
export function projectMemoryDeps(
  project: string,
  auth: ProjectMemoryAuth,
  options: { canonicalId?: () => string | undefined } = {},
): ProjectMemoryDeps {
  return {
    list: (signal?: AbortSignal, listOptions?: ProjectMemoryListOptions) =>
      getProjectMemory(project, auth, signal, listOptions),
    retire: (record, reason, signal?: AbortSignal) => retireProjectMemory(project, record, reason, auth, signal),
    subscribeChanged: (listener) =>
      subscribeProjectMemoryChanged(project, listener, options.canonicalId, authManager(auth)),
    scopeKey: projectMemoryScopeKey(project, auth),
  };
}

const depsScopeIds = new WeakMap<object, number>();
let nextDepsScopeId = 1;

function scopeKeyOf(deps: ProjectMemoryDeps): string {
  if (typeof deps.scopeKey === "string" && deps.scopeKey.length > 0) return `scope:${deps.scopeKey}`;
  let id = depsScopeIds.get(deps);
  if (id === undefined) {
    id = nextDepsScopeId++;
    depsScopeIds.set(deps, id);
  }
  return `deps:${id}`;
}

function filterLabel(value: MemoryTypeFilter): string {
  switch (value) {
    case "decision":
      return t("knowledge-projectmemory.kind_decision");
    case "outcome":
      return t("knowledge-projectmemory.kind_outcome");
    case "pitfall":
      return t("knowledge-projectmemory.kind_pitfall");
    default:
      return t("knowledge-projectmemory.filter_all");
  }
}

function queryTokens(query: string): string[] {
  const trimmed = query.trim().toLowerCase();
  return trimmed ? trimmed.split(/\s+/).filter(Boolean) : [];
}

function recordMatches(record: ProjectMemoryRecord, typeFilter: string, tokens: string[]): boolean {
  if (typeFilter !== "all" && record.type !== typeFilter) return false;
  if (tokens.length === 0) return true;
  const text = record.text.toLowerCase();
  return tokens.every((token) => text.includes(token));
}

function typeCounts(records: ProjectMemoryRecord[]): Record<string, number> {
  const counts: Record<string, number> = { all: records.length, decision: 0, outcome: 0, pitfall: 0 };
  for (const record of records) {
    if (record.type === "decision" || record.type === "outcome" || record.type === "pitfall") {
      counts[record.type] = (counts[record.type] ?? 0) + 1;
    }
  }
  return counts;
}

function findRow(root: HTMLElement | null, id: string): HTMLButtonElement | null {
  if (!root) return null;
  for (const el of root.querySelectorAll<HTMLButtonElement>("button[data-memory-row]")) {
    if (el.dataset.memoryRow === id) return el;
  }
  return null;
}

/** Tailwind's `@xl` container breakpoint (36rem), which switches the desk between one column and side by side. */
const XL_CONTAINER_REM = 36;

/** Whether the desk section is actually in its one-column layout. The grid follows the `@container` section's width,
 *  not the viewport, so a wide window beside an open knowledge list can still be one column. Without layout (jsdom),
 *  fall back to the viewport query. */
function singlePaneAt(root: HTMLElement | null): boolean {
  if (!root) return false;
  const width = root.getBoundingClientRect().width;
  if (width > 0) {
    const view = root.ownerDocument?.defaultView;
    const rootPx = view ? Number.parseFloat(view.getComputedStyle(root.ownerDocument.documentElement).fontSize) : 16;
    const rem = Number.isFinite(rootPx) && rootPx > 0 ? rootPx : 16;
    return width < XL_CONTAINER_REM * rem;
  }
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    return window.matchMedia(ONE_PANE).matches;
  }
  return false;
}

/** A field being edited owns Escape, so the section's reading-pane handler must leave it alone. */
function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return true;
  if (target.isContentEditable) return true;
  return target.closest('[contenteditable]:not([contenteditable="false"])') !== null;
}

/** Whether `target` belongs to the row of the record with `id` (its open or retire control, or its list item). */
function isRetiredRowTarget(root: HTMLElement | null, target: HTMLElement, id: string): boolean {
  const owner = target.closest<HTMLElement>("[data-memory-row], [data-memory-row-retire]");
  if (owner && (owner.dataset.memoryRow === id || owner.dataset.memoryRowRetire === id)) return true;
  const item = findRow(root, id)?.closest<HTMLElement>("li");
  return Boolean(item && item.contains(target));
}

/** After a retirement only a lost focus (or one still on the removed row) is restored; the user's own focus stays. */
function shouldRestoreAfterRemoval(root: HTMLElement | null, id: string): boolean {
  const active = typeof document !== "undefined" ? document.activeElement : null;
  if (!active || active === document.body) return true;
  if (!(active instanceof HTMLElement)) return false;
  if (!active.isConnected) return true;
  return isRetiredRowTarget(root, active, id);
}

/** Focus a list row that is still there after a removal, then the Show all button, the search field or the section. */
function restoreFocusAfterRemoval(root: HTMLElement | null, nextId: string | null, prevId: string | null): void {
  if (!root) return;
  const neighbor = (nextId ? findRow(root, nextId) : null) ?? (prevId ? findRow(root, prevId) : null);
  const target = neighbor ?? root.querySelector<HTMLButtonElement>("button[data-memory-row]");
  if (target) {
    target.focus();
    target.scrollIntoView?.({ block: "nearest" });
    return;
  }
  const showAll = root.querySelector<HTMLElement>("[data-show-all]");
  if (showAll) {
    showAll.focus();
    return;
  }
  const search = root.querySelector<HTMLElement>("[data-memory-search]");
  if (search) {
    search.focus();
    return;
  }
  root.focus();
}

function MemoryRow({
  record,
  selected,
  lastRead,
  busy,
  now,
  formatAgo,
  onOpen,
  onRetire,
}: {
  record: ProjectMemoryRecord;
  selected: boolean;
  lastRead: boolean;
  busy: boolean;
  now?: number | (() => number);
  formatAgo?: (iso: string) => string;
  onOpen: () => void;
  onRetire: () => void;
}) {
  const labelKey = TYPE_KEY[record.type] ?? "kind_other";
  const when = formatRecordedAt(record.recorded_at, formatAgo, now);
  const exact = record.recorded_at ? whenExact(record.recorded_at) : "";
  const current = selected || lastRead;
  const badge = selected
    ? t("knowledge-projectmemory.reading_badge")
    : lastRead
      ? t("knowledge-projectmemory.last_read_badge")
      : "";
  return (
    <li className={cx("relative", current && "bg-hover/60")}>
      <div className="flex min-w-0 items-start gap-1">
        <button
          type="button"
          data-memory-row={record.id}
          aria-current={current ? "true" : undefined}
          onClick={onOpen}
          className={cx(
            "flex min-h-11 min-w-0 flex-1 flex-col items-start gap-0.5 rounded-control border-l-2 px-4 py-2.5 text-left transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent sm:min-h-8 sm:py-2",
            current ? "border-accent" : "border-transparent",
          )}
        >
          <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5 text-submeta">
            <span className="shrink-0 font-semibold text-ink-2">{t(`knowledge-projectmemory.${labelKey}`)}</span>
            {when && (
              <span className="shrink-0 text-ink-3">
                <time dateTime={record.recorded_at} title={exact || when}>{when}</time>
              </span>
            )}
            {badge && (
              <span className="shrink-0 rounded-full bg-accent-tint px-1.5 text-submeta font-medium text-accent-ink">
                {badge}
              </span>
            )}
          </span>
          <span className="line-clamp-3 break-words text-meta leading-relaxed text-ink select-text sm:line-clamp-2">{record.text}</span>
        </button>
        <div className="flex shrink-0 items-center pr-2">
          <Button
            tone="quiet"
            icon="trash"
            disabled={busy}
            onClick={onRetire}
            className="min-h-11 sm:min-h-8"
            data-memory-row-retire={record.id}
          >
            {t("knowledge-projectmemory.retire")}
          </Button>
        </div>
      </div>
    </li>
  );
}

/** Pure presentational retire confirmation dialog with an optional reason. */
export function RetireMemoryDialogView({
  record,
  shownRecord,
  reason,
  busy = false,
  error = "",
  now,
  formatAgo,
  onReasonChange,
  onConfirm,
  onClose,
}: RetireMemoryDialogViewProps) {
  const label = useId();
  const shown = record ?? shownRecord ?? null;
  const over = [...reason].length > MEMORY_REASON_MAX;
  const when = shown ? formatRecordedAt(shown.recorded_at, formatAgo, now) : "";
  return (
    <Dialog
      open={!!record}
      onClose={() => !busy && onClose()}
      title={t("knowledge-projectmemory.retire_title")}
      width={460}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose} className="min-h-11 sm:min-h-8">
            {t("common.cancel")}
          </Button>
          <Button tone="danger" icon="trash" busy={busy} disabled={over} onClick={onConfirm} className="min-h-11 sm:min-h-8">
            {t("knowledge-projectmemory.retire")}
          </Button>
        </>
      }
    >
      {shown && (
        <div className="rounded-control bg-field p-3">
          <div className="flex flex-wrap items-baseline gap-x-2 text-submeta">
            <span className="font-semibold text-ink-2">{t(`knowledge-projectmemory.${TYPE_KEY[shown.type] ?? "kind_other"}`)}</span>
            {when && <span className="text-ink-3">{when}</span>}
          </div>
          <p className="mt-1 break-words text-meta leading-relaxed text-ink">{shown.text}</p>
        </div>
      )}
      <p className="mt-3 text-label leading-relaxed text-ink-2">{t("knowledge-projectmemory.retire_body")}</p>
      <label htmlFor={label} className="mt-3 block text-label text-ink-2">{t("knowledge-projectmemory.reason_label")}</label>
      <textarea
        id={label}
        value={reason}
        onChange={(event) => onReasonChange(event.target.value)}
        disabled={busy}
        rows={2}
        maxLength={MEMORY_REASON_MAX * 2}
        placeholder={t("knowledge-projectmemory.reason_placeholder")}
        className="mt-1 min-h-11 w-full resize-y rounded-control bg-field p-3 text-sm leading-relaxed text-ink shadow-btn outline-none focus:ring-1 focus:ring-accent disabled:opacity-70"
      />
      <p className="mt-1 text-submeta leading-relaxed text-ink-3">
        {over
          ? t("knowledge-projectmemory.reason_too_long", { max: MEMORY_REASON_MAX })
          : t("knowledge-projectmemory.reason_hint", { max: MEMORY_REASON_MAX })}
      </p>
      {error && (
        <p role="alert" className="mt-2 break-words text-label text-red">
          {t("knowledge-projectmemory.retire_failed", { error })}
        </p>
      )}
    </Dialog>
  );
}

/** Pure presentational section for a project's memory and its retire dialog. */
export function ProjectMemoryView({
  phase,
  records,
  error = "",
  stale = false,
  staleError = "",
  showAll,
  typeFilter = "all",
  query = "",
  selectedId = null,
  selectedRecord = null,
  lastReadId = null,
  notice = null,
  retiring,
  shownRecord,
  reason,
  retireBusy = false,
  retireError = "",
  now,
  formatAgo,
  onToggleAll,
  onRetry,
  onTypeFilterChange,
  onQueryChange,
  onClearFilters,
  onOpenRecord,
  onCloseRecord,
  onDismissNotice,
  onOpenRetire,
  onCloseRetire,
  onReasonChange,
  onConfirmRetire,
}: ProjectMemoryViewProps) {
  const titleId = useId();
  const searchId = useId();
  const sectionRef = useRef<HTMLElement>(null);
  const prevReadingRef = useRef<string | null>(null);
  const retireTargetRef = useRef<{ id: string; nextId: string | null; prevId: string | null } | null>(null);
  const prevRetireRef = useRef<{ id: string; busy: boolean } | null>(null);
  const retirePendingRef = useRef(false);

  const reading = selectedRecord ?? (selectedId ? records.find((r) => r.id === selectedId) ?? null : null);
  const readingId = reading?.id ?? null;

  // Opening another record while a 404 retirement waits for its authoritative read drops the pending focus handoff.
  useEffect(() => {
    const anchor = retireTargetRef.current;
    if (!anchor || !readingId || readingId === anchor.id) return;
    retireTargetRef.current = null;
    retirePendingRef.current = false;
  }, [readingId]);

  useEffect(() => {
    const prev = prevReadingRef.current;
    prevReadingRef.current = readingId;
    if (readingId || !prev) return;
    const root = sectionRef.current;
    if (!root) return;
    const row = findRow(root, prev);
    if (row) {
      row.focus();
      row.scrollIntoView?.({ block: "nearest" });
      return;
    }
    const anchor = retireTargetRef.current?.id === prev ? retireTargetRef.current : null;
    if (anchor) {
      retireTargetRef.current = null;
      retirePendingRef.current = false;
      if (!shouldRestoreAfterRemoval(root, prev)) return;
      restoreFocusAfterRemoval(root, anchor.nextId, anchor.prevId);
      return;
    }
    restoreFocusAfterRemoval(root, null, null);
  }, [readingId]);

  // Note the visible neighbours of a row when its retire dialog opens, before the optimistic removal unmounts it.
  useEffect(() => {
    if (!retiring || retireBusy) return;
    const ordered = showAll
      ? records.filter((record) => recordMatches(record, typeFilter, queryTokens(query)))
      : records;
    const index = ordered.findIndex((record) => record.id === retiring.id);
    if (index < 0) return;
    retireTargetRef.current = {
      id: retiring.id,
      nextId: ordered[index + 1]?.id ?? null,
      prevId: ordered[index - 1]?.id ?? null,
    };
    retirePendingRef.current = false;
  }, [retiring, retireBusy, records, showAll, typeFilter, query]);

  // A successful retirement closes the dialog after the reconciled list has replaced the row: put the focus on the
  // next valid row, Show all or the search field however the row was opened and whatever the desk layout is.
  useEffect(() => {
    const prev = prevRetireRef.current;
    prevRetireRef.current = retiring ? { id: retiring.id, busy: retireBusy } : null;
    if (!prev || retiring || retireBusy) return;
    if (!prev.busy) {
      retireTargetRef.current = null;
      retirePendingRef.current = false;
      return;
    }
    if (records.some((record) => record.id === prev.id)) {
      // A 404 restored the snapshot and queued an authoritative read: keep the anchor until that list drops the row.
      retirePendingRef.current = true;
      return;
    }
    const anchor = retireTargetRef.current?.id === prev.id ? retireTargetRef.current : null;
    retireTargetRef.current = null;
    retirePendingRef.current = false;
    const root = sectionRef.current;
    if (!shouldRestoreAfterRemoval(root, prev.id)) return;
    restoreFocusAfterRemoval(root, anchor?.nextId ?? null, anchor?.prevId ?? null);
  }, [retiring, retireBusy, records]);

  // The authoritative read after a 404 retires: restore once the reconciled list drops the row, and drop the anchor
  // if that read fails or the desk leaves its ready state so nothing from the old page can steer focus later.
  useEffect(() => {
    if (!retirePendingRef.current) return;
    if (stale || phase === "loading" || phase === "error" || phase === "unavailable") {
      retirePendingRef.current = false;
      retireTargetRef.current = null;
      return;
    }
    const anchor = retireTargetRef.current;
    if (!anchor) {
      retirePendingRef.current = false;
      return;
    }
    if (records.some((record) => record.id === anchor.id)) return;
    retirePendingRef.current = false;
    retireTargetRef.current = null;
    const root = sectionRef.current;
    if (!shouldRestoreAfterRemoval(root, anchor.id)) return;
    restoreFocusAfterRemoval(root, anchor.nextId, anchor.prevId);
  }, [records, phase, stale]);

  // A user who moves focus to another control while a 404 retirement waits keeps it; unmount drops the anchor too.
  useEffect(() => {
    const onFocusIn = (event: FocusEvent) => {
      if (!retirePendingRef.current) return;
      const anchor = retireTargetRef.current;
      const target = event.target;
      if (!anchor || !(target instanceof HTMLElement) || !target.isConnected) return;
      if (isRetiredRowTarget(sectionRef.current, target, anchor.id)) return;
      retireTargetRef.current = null;
      retirePendingRef.current = false;
    };
    document.addEventListener("focusin", onFocusIn);
    return () => {
      document.removeEventListener("focusin", onFocusIn);
      retirePendingRef.current = false;
      retireTargetRef.current = null;
    };
  }, []);

  if (phase === "unavailable" || phase === "loading") return null;

  const expanded = showAll;
  const counts = typeCounts(records);
  const tokens = queryTokens(query);
  const visible = expanded ? records.filter((record) => recordMatches(record, typeFilter, tokens)) : records;
  const shown = expanded ? visible : records.slice(0, MEMORY_SHOWN);
  const hasDesk = records.length > 0 || reading !== null;
  const activeFilter = FILTER_TYPES.includes(typeFilter as MemoryTypeFilter) ? (typeFilter as MemoryTypeFilter) : "all";

  const onKeyDown = (event: React.KeyboardEvent<HTMLElement>) => {
    if (event.key !== "Escape") return;
    if (retiring || retireBusy) return;
    if (isEditableTarget(event.target)) return;
    if (reading && singlePaneAt(sectionRef.current)) {
      event.stopPropagation();
      onCloseRecord();
    }
  };

  const retiringCard = (
    <Card>
      <div role="status" className="flex items-center gap-2 px-4 py-3 text-label text-ink-2">
        <Icon name="clock" size={14} className="shrink-0 text-ink-3" />
        {t("knowledge-projectmemory.retiring")}
      </div>
    </Card>
  );

  return (
    <section
      ref={sectionRef}
      aria-labelledby={titleId}
      data-project-memory
      data-memory-phase={phase}
      data-memory-stale={stale ? "true" : undefined}
      onKeyDown={onKeyDown}
      tabIndex={-1}
      className="@container min-w-0 outline-none"
    >
      <SectionTitle title={<span id={titleId}>{t("knowledge-projectmemory.title")}</span>} count={phase === "ready" ? records.length : undefined} />
      {phase === "error" ? (
        <Card>
          <div role="alert" className="flex flex-col gap-3 px-4 py-4">
            <div className="flex items-start gap-2">
              <Icon name="circle-alert" size={16} className="mt-0.5 shrink-0 text-red" />
              <div className="min-w-0">
                <p className="text-meta font-medium text-ink">{t("knowledge-projectmemory.unavailable_title")}</p>
                <p className="mt-0.5 break-words text-label leading-relaxed text-ink-2">
                  {t("knowledge-projectmemory.load_failed", { error })}
                </p>
              </div>
            </div>
            <div>
              <Button tone="quiet" icon="rotate-cw" onClick={onRetry} className="min-h-11 sm:min-h-8">
                {t("knowledge-projectmemory.retry")}
              </Button>
            </div>
          </div>
        </Card>
      ) : (
        <>
          {stale && (
            <div
              role="status"
              data-memory-stale-banner
              className="mb-2 flex flex-wrap items-start gap-2 rounded-control bg-field px-3 py-2 text-label text-ink-2"
            >
              <Icon name="clock" size={15} className="mt-0.5 shrink-0 text-ink-3" />
              <div className="min-w-0 flex-1">
                <p className="font-medium text-ink">{t("knowledge-projectmemory.stale_title")}</p>
                <p className="break-words leading-relaxed text-ink-3">
                  {t("knowledge-projectmemory.stale_body", { error: staleError })}
                </p>
              </div>
              <Button tone="quiet" icon="rotate-cw" onClick={onRetry} className="min-h-11 sm:min-h-8">
                {t("knowledge-projectmemory.retry")}
              </Button>
            </div>
          )}
          {notice && (
            <div
              role={notice.tone === "error" ? "alert" : "status"}
              data-memory-notice={notice.tone}
              className={cx(
                "mb-2 flex flex-wrap items-start gap-2 rounded-control px-3 py-2 text-label leading-relaxed",
                notice.tone === "error" ? "bg-danger-wash text-red" : "bg-field text-ink-2",
              )}
            >
              <Icon name={notice.tone === "error" ? "circle-alert" : "info"} size={15} className="mt-0.5 shrink-0" />
              <p className="min-w-0 flex-1 break-words">{notice.text}</p>
              {onDismissNotice && (
                <button
                  type="button"
                  onClick={onDismissNotice}
                  className="inline-flex min-h-11 shrink-0 items-center rounded-control px-2 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink sm:min-h-8"
                >
                  {t("knowledge-projectmemory.dismiss")}
                </button>
              )}
            </div>
          )}
          {hasDesk ? (
            <>
              {expanded && records.length > 0 && (
                <div className="mb-2 flex flex-col gap-2">
                  <label
                    htmlFor={searchId}
                    className="flex min-h-11 items-center gap-2 rounded-control bg-surface px-3 shadow-btn focus-within:ring-1 focus-within:ring-accent sm:min-h-9"
                  >
                    <Icon name="search" size={14} className="shrink-0 text-ink-3" />
                    <input
                      id={searchId}
                      data-memory-search
                      type="search"
                      value={query}
                      onChange={(event) => onQueryChange(event.target.value)}
                      placeholder={t("knowledge-projectmemory.search_placeholder")}
                      aria-label={t("knowledge-projectmemory.search_label")}
                      className="min-h-11 min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3 [&::-webkit-search-cancel-button]:hidden sm:min-h-9"
                    />
                    {query !== "" && (
                      <button
                        type="button"
                        data-memory-clear-search
                        aria-label={t("knowledge-projectmemory.clear_search")}
                        title={t("knowledge-projectmemory.clear_search")}
                        onClick={() => onQueryChange("")}
                        className="flex size-11 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink sm:size-7"
                      >
                        <Icon name="x" size={14} />
                      </button>
                    )}
                  </label>
                  <div className="flex flex-wrap items-center gap-2">
                    <SegmentedTrack
                      role="radiogroup"
                      label={t("knowledge-projectmemory.filter_label")}
                      className="flex flex-wrap gap-0.5 rounded-control p-0.5"
                      thumbClassName="rounded-chip"
                    >
                      {FILTER_TYPES.map((value, i) => {
                        const active = activeFilter === value;
                        return (
                          <button
                            key={value}
                            type="button"
                            role="radio"
                            aria-checked={active}
                            tabIndex={active ? 0 : -1}
                            data-selected={active}
                            data-memory-filter={value}
                            onClick={() => onTypeFilterChange(value)}
                            onKeyDown={(event) =>
                              onSegmentKey(event, i, FILTER_TYPES.length, (j) => onTypeFilterChange(FILTER_TYPES[j]!))
                            }
                            className={cx(
                              "relative z-[1] flex min-h-11 flex-1 items-center justify-center gap-1 rounded-chip px-2.5 text-tree-row whitespace-nowrap transition-colors duration-150 sm:min-h-8 sm:flex-none",
                              active ? "font-medium text-ink" : "text-ink-3 hover:text-ink-2",
                            )}
                          >
                            <span>{filterLabel(value)}</span>
                            <span className="text-submeta tabular-nums opacity-70">{counts[value] ?? 0}</span>
                          </button>
                        );
                      })}
                    </SegmentedTrack>
                    <span className="text-submeta tabular-nums text-ink-3" role="status" data-memory-count>
                      {t("knowledge-projectmemory.showing_count", { shown: visible.length, total: records.length })}
                    </span>
                  </div>
                </div>
              )}
              <div className={cx("grid min-w-0 gap-3", reading && "@xl:grid-cols-[minmax(0,1.08fr)_minmax(0,1fr)]")}>
                <div className={cx("min-w-0", reading && "hidden @xl:block")}>
                  {records.length === 0 ? (
                    retireBusy ? retiringCard : null
                  ) : (
                    <Card>
                      {shown.length === 0 ? (
                        <div data-memory-no-results className="flex flex-col items-center gap-2 px-4 py-6 text-center">
                          <span aria-hidden className="flex size-9 items-center justify-center rounded-full bg-field text-ink-3">
                            <Icon name="search" size={17} />
                          </span>
                          <p className="text-meta font-medium text-ink">{t("knowledge-projectmemory.no_results_title")}</p>
                          <p className="max-w-[320px] text-label leading-relaxed text-ink-3">
                            {t("knowledge-projectmemory.no_results_body")}
                          </p>
                          <Button tone="quiet" onClick={onClearFilters} className="min-h-11 sm:min-h-8">
                            {t("knowledge-projectmemory.clear_filters")}
                          </Button>
                        </div>
                      ) : (
                        <ul className="divide-y divide-line">
                          {shown.map((record) => (
                            <MemoryRow
                              key={record.id}
                              record={record}
                              selected={readingId === record.id}
                              lastRead={!readingId && lastReadId === record.id}
                              busy={retireBusy && retiring?.id === record.id}
                              now={now}
                              formatAgo={formatAgo}
                              onOpen={() => onOpenRecord(record)}
                              onRetire={() => onOpenRetire(record)}
                            />
                          ))}
                        </ul>
                      )}
                      {records.length > MEMORY_SHOWN && (
                        <button
                          type="button"
                          data-show-all
                          aria-expanded={showAll}
                          onClick={onToggleAll}
                          className="flex min-h-11 w-full items-center gap-1.5 whitespace-nowrap px-4 text-left text-tree-row font-medium text-accent-ink transition-colors hover:bg-hover sm:min-h-9"
                        >
                          {showAll ? t("knowledge-kbparts.collapse") : t("knowledge-projectmemory.show_all", { count: records.length })}
                          <Icon name="chevron" size={12} stroke={2.2} className={cx("transition-transform duration-200", showAll && "rotate-180")} />
                        </button>
                      )}
                    </Card>
                  )}
                </div>
                {reading && (
                  <div className="min-w-0">
                    <Suspense
                      fallback={
                        <div
                          data-memory-reader-loading
                          className="flex min-h-24 items-center justify-center rounded-card bg-surface px-4 py-6 shadow-card"
                        >
                          <Loading />
                        </div>
                      }
                    >
                      <ProjectMemoryReaderChunk
                        record={reading}
                        typeLabel={t(`knowledge-projectmemory.${TYPE_KEY[reading.type] ?? "kind_other"}`)}
                        now={now}
                        formatAgo={formatAgo}
                        busy={retireBusy}
                        onBack={onCloseRecord}
                        onRetire={() => onOpenRetire(reading)}
                      />
                    </Suspense>
                  </div>
                )}
              </div>
            </>
          ) : retireBusy ? (
            retiringCard
          ) : (
            <Card>
              <div className="flex flex-col items-center gap-2 px-4 py-6 text-center" data-memory-empty>
                <span aria-hidden className="flex size-9 items-center justify-center rounded-full bg-field text-ink-3">
                  <Icon name="book" size={17} />
                </span>
                <p className="text-meta font-medium text-ink">{t("knowledge-projectmemory.empty_title")}</p>
                <p className="max-w-[360px] text-label leading-relaxed text-ink-3">{t("knowledge-projectmemory.empty")}</p>
              </div>
            </Card>
          )}
          <p className="mt-2 px-1 text-submeta leading-relaxed text-ink-3">{t("knowledge-projectmemory.footer")}</p>
        </>
      )}
      <RetireMemoryDialogView
        record={retiring}
        shownRecord={shownRecord}
        reason={reason}
        busy={retireBusy}
        error={retireError}
        now={now}
        formatAgo={formatAgo}
        onReasonChange={onReasonChange}
        onConfirm={onConfirmRetire}
        onClose={onCloseRetire}
      />
    </section>
  );
}

interface DialogState {
  target: ProjectMemoryRecord;
  reason: string;
  busy: boolean;
  error: string;
}

interface DeskState {
  phase: "loading" | "ready" | "error" | "unavailable";
  records: ProjectMemoryRecord[];
  error: string;
  stale: boolean;
  staleError: string;
  loaded: boolean;
  showAll: boolean;
  typeFilter: MemoryTypeFilter;
  query: string;
  selectedId: string | null;
  selectedRecord: ProjectMemoryRecord | null;
  lastReadId: string | null;
  dialog: DialogState | null;
  shownRecord: ProjectMemoryRecord | null;
  notice: ProjectMemoryNotice | null;
}

const INITIAL_STATE: DeskState = {
  phase: "loading",
  records: [],
  error: "",
  stale: false,
  staleError: "",
  loaded: false,
  showAll: false,
  typeFilter: "all",
  query: "",
  selectedId: null,
  selectedRecord: null,
  lastReadId: null,
  dialog: null,
  shownRecord: null,
  notice: null,
};

type LoadReason = "initial" | "refresh" | "catchup" | "retry" | "gone";

function reconcileAfterLoad(prev: DeskState, records: ProjectMemoryRecord[]): DeskState {
  const empty = records.length === 0;
  let selectedId = prev.selectedId;
  let selectedRecord = prev.selectedRecord;
  if (selectedId) {
    const found = records.find((record) => record.id === selectedId) ?? null;
    if (found) {
      selectedRecord = found;
    } else if (prev.dialog?.busy && prev.dialog.target.id === selectedId) {
      // Keep the reading pane and its snapshot while the last record's retirement is in flight.
    } else {
      selectedId = null;
      selectedRecord = null;
    }
  }
  return {
    ...prev,
    phase: "ready",
    records,
    error: "",
    stale: false,
    staleError: "",
    loaded: true,
    showAll: empty ? false : prev.showAll,
    typeFilter: empty ? "all" : prev.typeFilter,
    query: empty ? "" : prev.query,
    selectedId,
    selectedRecord,
    lastReadId: prev.lastReadId && records.some((record) => record.id === prev.lastReadId) ? prev.lastReadId : null,
  };
}

function reconcileAfterRetire(prev: DeskState, records: ProjectMemoryRecord[], targetId: string): DeskState {
  const empty = records.length === 0;
  let selectedId = prev.selectedId;
  let selectedRecord = prev.selectedRecord;
  if (selectedId) {
    if (selectedId === targetId) {
      selectedId = null;
      selectedRecord = null;
    } else {
      const found = records.find((record) => record.id === selectedId) ?? null;
      if (found) {
        selectedRecord = found;
      } else {
        selectedId = null;
        selectedRecord = null;
      }
    }
  }
  return {
    ...prev,
    phase: "ready",
    records,
    error: "",
    stale: false,
    staleError: "",
    loaded: true,
    showAll: empty ? false : prev.showAll,
    typeFilter: empty ? "all" : prev.typeFilter,
    query: empty ? "" : prev.query,
    selectedId,
    selectedRecord,
    lastReadId:
      prev.lastReadId && prev.lastReadId !== targetId && records.some((record) => record.id === prev.lastReadId)
        ? prev.lastReadId
        : null,
    dialog: null,
    notice: null,
  };
}

export function ProjectMemory({ deps, current }: ProjectMemoryProps) {
  const scopeKey = useMemo(() => scopeKeyOf(deps), [deps]);
  return <ProjectMemoryController key={scopeKey} deps={deps} current={current} />;
}

function ProjectMemoryController({ deps, current }: ProjectMemoryProps) {
  const [state, setState] = useState<DeskState>(INITIAL_STATE);
  const stateRef = useRef(state);
  stateRef.current = state;

  const depsRef = useRef(deps);
  depsRef.current = deps;
  const currentRef = useRef(current);
  currentRef.current = current;

  const genRef = useRef(0);
  const listAbortRef = useRef<AbortController | null>(null);
  const retireAbortRef = useRef<AbortController | null>(null);
  const loadSeqRef = useRef(0);
  const busyRef = useRef(false);
  /**
   * A list read was fenced at retirement start or a kb.changed frame arrived while the retire request owned the
   * section. The fence/discard can swallow that write's refresh, so one catch-up runLoad is queued after settle.
   */
  const refreshQueuedRef = useRef(false);

  const stillCurrent = (): boolean => {
    try {
      return currentRef.current();
    } catch {
      return false;
    }
  };
  const isLive = (gen: number): boolean => gen === genRef.current && stillCurrent();

  const commit = (gen: number, updater: (prev: DeskState) => DeskState) => {
    if (!isLive(gen)) return;
    const next = updater(stateRef.current);
    stateRef.current = next;
    setState(next);
  };

  const formatError = (error: unknown) => safeFormatError(depsRef.current.formatError, error);
  const reportError = (message: string) => {
    try {
      depsRef.current.onError?.(message);
    } catch {
      // Observers must never break the view.
    }
  };

  /**
   * Retirement is authoritative: abort any list read already in flight and retire its sequence so a slow GET cannot
   * paint a pre-retire list over the DELETE result or over a failure rollback. Mirrors ProjectLessons' pending-list
   * fence (abort the controller and bump the list sequence when a remove settles).
   */
  const fenceListLoad = (): boolean => {
    const pending = listAbortRef.current;
    if (pending) {
      pending.abort();
      listAbortRef.current = null;
    }
    loadSeqRef.current += 1;
    return pending !== null;
  };

  const runLoad = async (opts: { fresh?: boolean; reason?: LoadReason } = {}) => {
    const gen = genRef.current;
    if (!isLive(gen)) return;
    const controller = new AbortController();
    listAbortRef.current?.abort();
    listAbortRef.current = controller;
    const seq = ++loadSeqRef.current;
    try {
      const list = await depsRef.current.list(controller.signal, opts.fresh ? { fresh: true } : undefined);
      if (seq !== loadSeqRef.current || !isLive(gen)) return;
      const records = normalizeRecords(list);
      commit(gen, (prev) => reconcileAfterLoad(prev, records));
    } catch (error) {
      if (seq !== loadSeqRef.current || !isLive(gen)) return;
      if (isAbort(error)) return;
      const message = formatError(error);
      if (isUnavailable(error) && !stateRef.current.loaded) {
        commit(gen, (prev) => ({
          ...prev,
          phase: "unavailable",
          records: [],
          error: "",
          stale: false,
          staleError: "",
          selectedId: null,
          selectedRecord: null,
        }));
        return;
      }
      if (stateRef.current.loaded || stateRef.current.phase === "ready") {
        // A background refresh failure keeps the list already shown and marks it as the last read.
        commit(gen, (prev) => (prev.phase === "ready" ? { ...prev, stale: true, staleError: message } : prev));
        reportError(message);
        return;
      }
      commit(gen, (prev) => ({ ...prev, phase: "error", records: [], error: message, stale: false, staleError: "" }));
    } finally {
      if (listAbortRef.current === controller) listAbortRef.current = null;
    }
  };

  useEffect(() => {
    genRef.current += 1;
    void runLoad({ reason: "initial" });
    const subscribe = depsRef.current.subscribeChanged;
    const unsubscribe = subscribe
      ? subscribe(() => {
          if (!stillCurrent()) return;
          // The retire request's own response is authoritative while it is in flight. Remember the frame so its
          // external write is re-read once retirement settles instead of being dropped by the busy fence.
          if (busyRef.current) {
            refreshQueuedRef.current = true;
            return;
          }
          void runLoad({ reason: "refresh", fresh: true });
        })
      : noopSubscribe();
    return () => {
      genRef.current += 1;
      const pendingList = listAbortRef.current;
      listAbortRef.current = null;
      pendingList?.abort();
      const pendingRetire = retireAbortRef.current;
      retireAbortRef.current = null;
      pendingRetire?.abort();
      busyRef.current = false;
      refreshQueuedRef.current = false;
      unsubscribe();
    };
    // deps is memoized by the page; runLoad reads deps through depsRef.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [deps]);

  // Switching the credential or assistant (current() false) cancels every read and write at once so no old response
  // or prompt can paint the page now owned by another identity.
  useEffect(() => {
    if (stillCurrent()) return;
    genRef.current += 1;
    const pendingList = listAbortRef.current;
    listAbortRef.current = null;
    pendingList?.abort();
    const pendingRetire = retireAbortRef.current;
    retireAbortRef.current = null;
    pendingRetire?.abort();
    busyRef.current = false;
    refreshQueuedRef.current = false;
  });

  const toggleAll = () => {
    const gen = genRef.current;
    commit(gen, (prev) =>
      prev.showAll
        ? { ...prev, showAll: false, typeFilter: "all", query: "" }
        : { ...prev, showAll: true, typeFilter: "all", query: "" },
    );
  };

  const setTypeFilter = (value: string) => {
    const next: MemoryTypeFilter = FILTER_TYPES.includes(value as MemoryTypeFilter) ? (value as MemoryTypeFilter) : "all";
    commit(genRef.current, (prev) => ({ ...prev, typeFilter: next }));
  };

  const setQuery = (value: string) => {
    commit(genRef.current, (prev) => ({ ...prev, query: value }));
  };

  const clearFilters = () => {
    commit(genRef.current, (prev) => ({ ...prev, typeFilter: "all", query: "" }));
  };

  const openRecord = (record: ProjectMemoryRecord) => {
    if (busyRef.current) return;
    commit(genRef.current, (prev) => ({
      ...prev,
      selectedId: record.id,
      selectedRecord: record,
      lastReadId: record.id,
    }));
  };

  const closeRecord = () => {
    if (busyRef.current) return;
    commit(genRef.current, (prev) => ({ ...prev, selectedId: null, selectedRecord: null }));
  };

  const dismissNotice = () => {
    commit(genRef.current, (prev) => ({ ...prev, notice: null }));
  };

  const openRetire = (record: ProjectMemoryRecord) => {
    if (busyRef.current) return;
    commit(genRef.current, (prev) => ({
      ...prev,
      shownRecord: record,
      dialog: { target: record, reason: "", busy: false, error: "" },
      notice: null,
    }));
  };

  const closeRetire = () => {
    if (busyRef.current || stateRef.current.dialog?.busy) return;
    retireAbortRef.current?.abort();
    retireAbortRef.current = null;
    commit(genRef.current, (prev) => ({ ...prev, dialog: null }));
  };

  const changeReason = (value: string) => {
    commit(genRef.current, (prev) =>
      prev.dialog && !prev.dialog.busy ? { ...prev, dialog: { ...prev.dialog, reason: value } } : prev,
    );
  };

  const confirmRetire = async () => {
    // Synchronously block a second confirm (double click) before any state update or await.
    if (busyRef.current) return;
    const gen = genRef.current;
    if (!isLive(gen)) return;
    const active = stateRef.current.dialog;
    if (!active || active.busy) return;
    const target = active.target;
    if ([...active.reason].length > MEMORY_REASON_MAX) return;

    busyRef.current = true;
    // Cancel and invalidate a list GET that a kb.changed refresh started before retirement: it must not resolve later
    // and overwrite the optimistic list, the DELETE answer or the failure rollback. The aborted read may already carry
    // an external write, so queue one catch-up read after the request settles.
    if (fenceListLoad()) refreshQueuedRef.current = true;

    // Remove immediately for feedback; restore the snapshot if the request fails (rollback).
    const snapshot = stateRef.current.records;
    commit(gen, (prev) => ({
      ...prev,
      records: prev.records.filter((record) => record.id !== target.id),
      dialog: prev.dialog ? { ...prev.dialog, busy: true, error: "" } : prev.dialog,
      notice: null,
      // Keep the reading pane mounted with its snapshot when the record being read is the one retiring.
      selectedRecord: prev.selectedId === target.id ? (prev.selectedRecord ?? target) : prev.selectedRecord,
    }));

    const controller = new AbortController();
    retireAbortRef.current = controller;
    try {
      const result = await depsRef.current.retire(target.id, active.reason, controller.signal);
      if (!isLive(gen)) return;
      // Re-fence at settle so a list read that was somehow still pending cannot clobber the authoritative answer.
      fenceListLoad();
      const records = normalizeRecords(result);
      commit(gen, (prev) => reconcileAfterRetire(prev, records, target.id));
    } catch (error) {
      if (!isLive(gen)) return;
      fenceListLoad();
      if (isAbort(error)) {
        // Close was requested: restore so the list stays consistent with the server.
        commit(gen, (prev) => ({ ...prev, phase: "ready", records: snapshot, dialog: null }));
        return;
      }
      const gone = error instanceof ApiError && error.status === 404;
      if (gone) {
        // The record is already gone or no longer valid: close the dialog, keep the readable list and re-read the
        // authoritative list with a fresh GET that bypasses any older coalesced read.
        commit(gen, (prev) => ({
          ...prev,
          phase: "ready",
          records: snapshot,
          dialog: null,
          notice: { tone: "info", text: t("knowledge-projectmemory.gone_notice") },
        }));
        refreshQueuedRef.current = true;
        return;
      }
      const message = formatError(error);
      commit(gen, (prev) => ({
        ...prev,
        phase: "ready",
        records: snapshot,
        dialog: prev.dialog ? { ...prev.dialog, busy: false, error: message } : prev.dialog,
        notice: { tone: "error", text: t("knowledge-projectmemory.retire_failed", { error: message }) },
      }));
      reportError(message);
    } finally {
      if (retireAbortRef.current === controller) retireAbortRef.current = null;
      if (busyRef.current) {
        busyRef.current = false;
        if (isLive(gen) && refreshQueuedRef.current) {
          refreshQueuedRef.current = false;
          void runLoad({ fresh: true, reason: "catchup" });
        } else {
          refreshQueuedRef.current = false;
        }
      }
    }
  };

  const retry = () => {
    void runLoad({ fresh: true, reason: "retry" });
  };

  const viewProps: ProjectMemoryViewProps = {
    phase: state.phase,
    records: state.records,
    error: state.error,
    stale: state.stale,
    staleError: state.staleError,
    showAll: state.showAll,
    typeFilter: state.typeFilter,
    query: state.query,
    selectedId: state.selectedId,
    selectedRecord: state.selectedRecord,
    lastReadId: state.lastReadId,
    notice: state.notice,
    retiring: state.dialog?.target ?? null,
    shownRecord: state.shownRecord,
    reason: state.dialog?.reason ?? "",
    retireBusy: state.dialog?.busy ?? false,
    retireError: state.dialog?.error ?? "",
    now: deps.now,
    formatAgo: deps.formatAgo,
    onToggleAll: toggleAll,
    onRetry: retry,
    onTypeFilterChange: setTypeFilter,
    onQueryChange: setQuery,
    onClearFilters: clearFilters,
    onOpenRecord: openRecord,
    onCloseRecord: closeRecord,
    onDismissNotice: dismissNotice,
    onOpenRetire: openRetire,
    onCloseRetire: closeRetire,
    onReasonChange: changeReason,
    onConfirmRetire: () => void confirmRetire(),
  };

  if (deps.renderView) return <>{deps.renderView(viewProps)}</>;
  return <ProjectMemoryView {...viewProps} />;
}
