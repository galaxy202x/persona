// The full-text reading pane of a project's memory desk: loaded lazily on the first opened record so the list alone
// never pulls this chunk. It reads only the fields the hub's project memory route returns (id, type, text and the
// optional recorded_at): a memory names its own project, and no original conversation link is guessed or fabricated.
import { useEffect, useId, useRef } from "react";
import { t } from "../../i18n";
import { ago, whenExact } from "../../lib/format";
import type { ProjectMemoryRecord } from "../../lib/kb-project-memory";
import { ONE_PANE } from "../../lib/viewport";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export interface ProjectMemoryReaderProps {
  record: ProjectMemoryRecord;
  typeLabel: string;
  now?: number | (() => number);
  formatAgo?: (iso: string) => string;
  busy?: boolean;
  onBack: () => void;
  onRetire: () => void;
}

function resolveNow(now?: number | (() => number)): number | undefined {
  return now === undefined ? undefined : typeof now === "function" ? now() : now;
}

function recordedLabel(
  iso: string | undefined,
  formatAgo?: (iso: string) => string,
  now?: number | (() => number),
): string {
  if (!iso) return "";
  if (formatAgo) return formatAgo(iso);
  if (now !== undefined) return ago(iso, resolveNow(now));
  return ago(iso);
}

/** Tailwind's `@xl` container breakpoint (36rem), which switches the desk between one column and side by side. */
const XL_CONTAINER_REM = 36;

/** Whether the desk draws its single-column reading pane right now. The list and the Back control follow the
 *  `@container` section's width, not the viewport, so a wide window beside an open knowledge list can still be one
 *  column. Without layout (jsdom), fall back to the viewport query. */
function singlePaneAt(anchor: HTMLElement | null): boolean {
  if (!anchor) return false;
  const view = anchor.ownerDocument?.defaultView;
  if (view && view.getComputedStyle(anchor).display === "none") return false;
  const container = anchor.closest<HTMLElement>("[data-project-memory]");
  const width = container?.getBoundingClientRect().width ?? 0;
  if (width > 0) {
    const rootPx = view ? Number.parseFloat(view.getComputedStyle(anchor.ownerDocument.documentElement).fontSize) : 16;
    const rem = Number.isFinite(rootPx) && rootPx > 0 ? rootPx : 16;
    return width < XL_CONTAINER_REM * rem;
  }
  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    return window.matchMedia(ONE_PANE).matches;
  }
  return false;
}

/** Full text of one memory record, with its type, recorded time, source note and the retire action. */
export function ProjectMemoryReader({
  record,
  typeLabel,
  now,
  formatAgo,
  busy = false,
  onBack,
  onRetire,
}: ProjectMemoryReaderProps) {
  const headingId = useId();
  const backRef = useRef<HTMLButtonElement>(null);
  const when = recordedLabel(record.recorded_at, formatAgo, now);
  const exact = whenExact(record.recorded_at);
  // On a single-column desk the reader replaces the list; move focus to its Back control so keyboard users land in
  // the opened pane. On a side-by-side layout focus stays on the list row that was chosen.
  useEffect(() => {
    const back = backRef.current;
    if (back && singlePaneAt(back)) back.focus();
  }, [record.id]);
  return (
    <article
      data-project-memory-reader
      data-memory-id={record.id}
      aria-labelledby={headingId}
      className="min-w-0 rounded-card bg-surface shadow-card"
    >
      <header className="flex items-start gap-2 border-b border-line px-4 py-3">
        <button
          ref={backRef}
          type="button"
          data-reader-back
          onClick={onBack}
          disabled={busy}
          className="inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center gap-1.5 rounded-control px-2 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink disabled:opacity-45 @xl:hidden"
        >
          <Icon name="arrow-left" size={15} stroke={2.1} />
          {t("knowledge-projectmemory.reader_back")}
        </button>
        <div className="min-w-0 flex-1">
          <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-submeta">
            <span className="shrink-0 rounded-full bg-field px-2 py-0.5 text-submeta font-semibold text-ink-2">{typeLabel}</span>
            <span className="min-w-0 break-words text-ink-3">{t("knowledge-projectmemory.reader_source")}</span>
          </div>
          <h3 id={headingId} tabIndex={-1} className="mt-1 text-meta font-semibold text-ink outline-none">
            {t("knowledge-projectmemory.reader_heading")}
          </h3>
        </div>
        <button
          type="button"
          data-reader-close
          onClick={onBack}
          disabled={busy}
          aria-label={t("knowledge-projectmemory.reader_close")}
          title={t("knowledge-projectmemory.reader_close")}
          className="hidden min-h-8 min-w-8 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink disabled:opacity-45 @xl:inline-flex"
        >
          <Icon name="x" size={15} />
        </button>
      </header>
      <div className="px-4 py-3">
        {record.recorded_at ? (
          <p className="text-submeta text-ink-3" data-memory-recorded-at>
            <Icon name="clock" size={12} className="mr-1 inline-block align-[-2px]" />
            <time dateTime={record.recorded_at} title={exact || when}>
              {when || exact}
            </time>
            {exact && when && exact !== when && <span> - {exact}</span>}
          </p>
        ) : (
          <p className="text-submeta text-ink-3" data-memory-recorded-at>
            {t("knowledge-projectmemory.time_unknown")}
          </p>
        )}
        <p className="mt-2 whitespace-pre-wrap break-words text-meta leading-relaxed text-ink select-text">{record.text}</p>
        <p className="mt-3 text-submeta leading-relaxed text-ink-3">{t("knowledge-projectmemory.reader_note")}</p>
        <div className="mt-4 flex justify-end">
          <Button
            tone="quiet"
            icon="trash"
            disabled={busy}
            onClick={onRetire}
            className="min-h-11 sm:min-h-8"
            data-memory-reader-retire
          >
            {t("knowledge-projectmemory.retire")}
          </Button>
        </div>
      </div>
    </article>
  );
}
