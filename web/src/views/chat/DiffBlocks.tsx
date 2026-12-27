// An edit's lines with their numbers, their changed words and what is left out between them. Drawn only in an opened
// row, a permission card and the changes panel, none of them on a first screen, so ActionRow.tsx loads this file then.
import { useMemo } from "react";
import type { Op } from "../../lib/diff-lines";
import { cx } from "../../ui/atoms";
import { t } from "../../i18n";

const DIFF_CONTEXT = 3;
const INTRALINE_MAX_CHARS = 500;
const INTRALINE_MAX_CELLS = 2500;

export interface DiffSegment {
  text: string;
  changed: boolean;
}

function pushSegment(out: DiffSegment[], text: string, changed: boolean) {
  if (!text) return;
  const last = out[out.length - 1];
  if (last && last.changed === changed) last.text += text;
  else out.push({ text, changed });
}

function tokenizeLine(line: string): string[] {
  return line.match(/[\p{L}\p{N}_$]+|\s+|./gu) ?? [];
}

/** Fast intraline word/token diff with prefix/suffix trimming and O(N*M) cap for long lines. */
export function computeIntralineDiff(oldLine: string, newLine: string): { oldParts: DiffSegment[]; newParts: DiffSegment[] } {
  if (oldLine === newLine) {
    return {
      oldParts: oldLine ? [{ text: oldLine, changed: false }] : [],
      newParts: newLine ? [{ text: newLine, changed: false }] : [],
    };
  }
  if (oldLine.length > INTRALINE_MAX_CHARS || newLine.length > INTRALINE_MAX_CHARS) {
    return {
      oldParts: oldLine ? [{ text: oldLine, changed: false }] : [],
      newParts: newLine ? [{ text: newLine, changed: false }] : [],
    };
  }
  const a = tokenizeLine(oldLine);
  const b = tokenizeLine(newLine);
  let prefix = 0;
  while (prefix < a.length && prefix < b.length && a[prefix] === b[prefix]) prefix++;
  let suffix = 0;
  while (suffix < a.length - prefix && suffix < b.length - prefix && a[a.length - 1 - suffix] === b[b.length - 1 - suffix]) suffix++;

  const prefixText = a.slice(0, prefix).join("");
  const suffixText = suffix > 0 ? a.slice(a.length - suffix).join("") : "";
  const midA = a.slice(prefix, a.length - suffix);
  const midB = b.slice(prefix, b.length - suffix);

  const oldParts: DiffSegment[] = [];
  const newParts: DiffSegment[] = [];
  pushSegment(oldParts, prefixText, false);
  pushSegment(newParts, prefixText, false);

  if (midA.length === 0 || midB.length === 0 || midA.length * midB.length > INTRALINE_MAX_CELLS) {
    pushSegment(oldParts, midA.join(""), true);
    pushSegment(newParts, midB.join(""), true);
  } else {
    const m = midA.length;
    const n = midB.length;
    const dp = new Uint16Array((m + 1) * (n + 1));
    const stride = n + 1;
    for (let i = m - 1; i >= 0; i--) {
      for (let j = n - 1; j >= 0; j--) {
        dp[i * stride + j] =
          midA[i] === midB[j]
            ? dp[(i + 1) * stride + (j + 1)] + 1
            : Math.max(dp[(i + 1) * stride + j], dp[i * stride + (j + 1)]);
      }
    }
    let i = 0;
    let j = 0;
    while (i < m && j < n) {
      if (midA[i] === midB[j]) {
        pushSegment(oldParts, midA[i], false);
        pushSegment(newParts, midB[j], false);
        i++;
        j++;
      } else if (dp[(i + 1) * stride + j] >= dp[i * stride + (j + 1)]) {
        pushSegment(oldParts, midA[i++], true);
      } else {
        pushSegment(newParts, midB[j++], true);
      }
    }
    while (i < m) pushSegment(oldParts, midA[i++], true);
    while (j < n) pushSegment(newParts, midB[j++], true);
  }

  pushSegment(oldParts, suffixText, false);
  pushSegment(newParts, suffixText, false);
  return { oldParts, newParts };
}

type LineRow = { kind: "same" | "add" | "del"; text: string; oldLine: number | null; newLine: number | null; segments?: DiffSegment[] };

type NumberedRow = LineRow | { kind: "gap"; skipped?: number };

/** Number each line of a diff block (old / new), collapse long unchanged stretches into `⋯` gap rows,
 *  and compute intraline word-diffs for equal-length contiguous `del`/`add` hunks. */
function buildDiffRows(diffs: Op[][]): NumberedRow[] {
  const rows: NumberedRow[] = [];
  diffs.forEach((block, blockIdx) => {
    if (blockIdx > 0) rows.push({ kind: "gap" });
    let oldLine = 1;
    let newLine = 1;
    const numbered: LineRow[] = block.map((l) => {
      if (l.kind === "same") return { kind: "same", text: l.text, oldLine: oldLine++, newLine: newLine++ };
      if (l.kind === "del") return { kind: "del", text: l.text, oldLine: oldLine++, newLine: null };
      return { kind: "add", text: l.text, oldLine: null, newLine: newLine++ };
    });
    const hasChanges = numbered.some((r) => r.kind !== "same");
    if (!hasChanges) {
      rows.push(...numbered);
      return;
    }
    const keep = new Uint8Array(numbered.length);
    for (let i = 0; i < numbered.length; i++) {
      if (numbered[i].kind !== "same") {
        const from = Math.max(0, i - DIFF_CONTEXT);
        const to = Math.min(numbered.length - 1, i + DIFF_CONTEXT);
        for (let j = from; j <= to; j++) keep[j] = 1;
      }
    }
    let i = 0;
    while (i < numbered.length) {
      if (keep[i]) {
        rows.push(numbered[i++]);
      } else {
        let j = i;
        while (j < numbered.length && !keep[j]) j++;
        // only collapse if skipping more than 1 line; otherwise just show the single line
        if (j - i > 1) rows.push({ kind: "gap", skipped: j - i });
        else rows.push(numbered[i]);
        i = j;
      }
    }
  });
  // Pair contiguous equal-length del/add blocks for intraline word-diff highlighting
  let i = 0;
  while (i < rows.length) {
    if (rows[i].kind !== "del") {
      i++;
      continue;
    }
    let delEnd = i;
    while (delEnd < rows.length && rows[delEnd].kind === "del") delEnd++;
    let addEnd = delEnd;
    while (addEnd < rows.length && rows[addEnd].kind === "add") addEnd++;
    const delCount = delEnd - i;
    const addCount = addEnd - delEnd;
    if (delCount > 0 && delCount === addCount) {
      for (let k = 0; k < delCount; k++) {
        const delRow = rows[i + k] as LineRow;
        const addRow = rows[delEnd + k] as LineRow;
        const { oldParts, newParts } = computeIntralineDiff(delRow.text, addRow.text);
        delRow.segments = oldParts;
        addRow.segments = newParts;
      }
    }
    i = addEnd;
  }
  return rows;
}

type SplitDiffRow = { kind: "gap"; skipped?: number } | { kind: "pair"; left?: LineRow; right?: LineRow };

function toSplitDiffRows(rows: NumberedRow[]): SplitDiffRow[] {
  const out: SplitDiffRow[] = [];
  for (let i = 0; i < rows.length; ) {
    const r = rows[i];
    if (r.kind === "gap") {
      out.push({ kind: "gap", skipped: r.skipped });
      i++;
      continue;
    }
    if (r.kind === "same") {
      out.push({ kind: "pair", left: r, right: r });
      i++;
      continue;
    }
    const dels: LineRow[] = [];
    const adds: LineRow[] = [];
    while (i < rows.length && rows[i].kind === "del") dels.push(rows[i++] as LineRow);
    while (i < rows.length && rows[i].kind === "add") adds.push(rows[i++] as LineRow);
    const n = Math.max(dels.length, adds.length);
    for (let k = 0; k < n; k++) out.push({ kind: "pair", left: dels[k], right: adds[k] });
  }
  return out;
}

function renderDiffLineText(r: LineRow) {
  return r.segments && r.segments.length > 0
    ? r.segments.map((seg, si) =>
        seg.changed ? (
          <span
            key={si}
            className={cx("rounded-xs font-medium", r.kind === "del" ? "bg-diff-del-fg/20" : "bg-diff-add-fg/20")}
            data-diff-intraline
          >
            {seg.text}
          </span>
        ) : (
          <span key={si}>{seg.text}</span>
        ),
      )
    : r.text || " ";
}

/** `omitted`: lines cut off the end (foldDiffs' `hidden`), said by a last gap row. */
export function DiffBlocks({ diffs, mode = "unified", wrap = false, omitted = 0 }: { diffs: Op[][]; mode?: "unified" | "split"; wrap?: boolean; omitted?: number }) {
  const rows = useMemo((): NumberedRow[] => (omitted > 0 ? [...buildDiffRows(diffs), { kind: "gap", skipped: omitted }] : buildDiffRows(diffs)), [diffs, omitted]);
  const split = useMemo(() => (mode === "split" ? toSplitDiffRows(rows) : null), [mode, rows]);
  if (split) {
    return (
      <div className="min-w-fit overflow-hidden rounded-control py-1 font-mono text-xs leading-[1.6] shadow-hairline dark:border dark:border-line-strong dark:shadow-none" data-diff-mode="split">
        {split.map((row, i) =>
          row.kind === "gap" ? (
            <div key={i} className="flex min-w-fit items-center bg-inset/80 py-0.5 text-submeta text-ink-3 select-none" data-diff-gap>
              <span className="w-9 shrink-0 border-r border-line pr-1.5 text-right tabular-nums">⋯</span>
              <span className="px-3 text-submeta text-ink-3">{row.skipped ? t("chat-actionrow.diff_skipped", { count: row.skipped }) : "⋯"}</span>
            </div>
          ) : (
            <div key={i} className="grid min-w-full grid-cols-2" data-diff-split-row>
              <div className={cx("flex min-w-0 border-r border-line pr-2", row.left?.kind === "del" && "bg-diff-del-bg", !row.left && "bg-inset/40")} data-diff-line={row.left?.kind}>
                <span className={cx("w-9 shrink-0 border-r border-line pr-1.5 text-right text-submeta tabular-nums select-none", row.left?.kind === "del" ? "text-diff-del-fg" : "text-ink-3")}>
                  {row.left?.oldLine ?? ""}
                </span>
                <span className={cx("w-5 shrink-0 text-center select-none", row.left?.kind === "del" ? "text-diff-del-fg" : "text-ink-3")}>
                  {row.left?.kind === "del" ? "−" : " "}
                </span>
                <span className="min-w-0 flex-1 whitespace-pre-wrap [overflow-wrap:anywhere] text-ink">
                  {row.left ? renderDiffLineText(row.left) : " "}
                </span>
              </div>
              <div className={cx("flex min-w-0 pr-2", row.right?.kind === "add" && "bg-diff-add-bg", !row.right && "bg-inset/40")} data-diff-line={row.right?.kind}>
                <span className={cx("w-9 shrink-0 border-r border-line pr-1.5 text-right text-submeta tabular-nums select-none", row.right?.kind === "add" ? "text-diff-add-fg" : "text-ink-3")}>
                  {row.right?.newLine ?? ""}
                </span>
                <span className={cx("w-5 shrink-0 text-center select-none", row.right?.kind === "add" ? "text-diff-add-fg" : "text-ink-3")}>
                  {row.right?.kind === "add" ? "+" : " "}
                </span>
                <span className="min-w-0 flex-1 whitespace-pre-wrap [overflow-wrap:anywhere] text-ink">
                  {row.right ? renderDiffLineText(row.right) : " "}
                </span>
              </div>
            </div>
          ),
        )}
      </div>
    );
  }
  const numCol = wrap ? "w-7" : "w-9";
  const signCol = wrap ? "w-5" : "w-6";
  return (
    <div className={cx(wrap ? "w-full" : "min-w-fit", "overflow-hidden rounded-control py-1 font-mono text-xs leading-[1.6] shadow-hairline dark:border dark:border-line-strong dark:shadow-none")} data-diff-mode="unified" data-diff-wrap={wrap ? "true" : undefined}>
      {rows.map((r, i) =>
        r.kind === "gap" ? (
          <div key={i} className={cx("flex items-center bg-inset/80 py-0.5 text-submeta text-ink-3 select-none", wrap ? "min-w-0" : "min-w-fit")} data-diff-gap>
            <span className={cx(numCol, "shrink-0 pr-1.5 text-right tabular-nums")}>⋯</span>
            <span className={cx(numCol, "shrink-0 border-r border-line pr-1.5 text-right tabular-nums")}>⋯</span>
            <span className={cx(signCol, "shrink-0 text-center")}>⋯</span>
            {r.skipped ? <span className="pr-3 text-submeta text-ink-3">{t("chat-actionrow.diff_skipped", { count: r.skipped })}</span> : null}
          </div>
        ) : (
          <div key={i} className={cx("flex pr-3", wrap ? "min-w-0" : "min-w-fit", r.kind === "add" && "bg-diff-add-bg", r.kind === "del" && "bg-diff-del-bg")} data-diff-line={r.kind}>
            <span className={cx(numCol, "shrink-0 pr-1.5 text-right text-submeta tabular-nums select-none", r.kind === "add" ? "text-diff-add-fg" : r.kind === "del" ? "text-diff-del-fg" : "text-ink-3")}>
              {r.oldLine ?? ""}
            </span>
            <span className={cx(numCol, "shrink-0 border-r border-line pr-1.5 text-right text-submeta tabular-nums select-none", r.kind === "add" ? "text-diff-add-fg" : r.kind === "del" ? "text-diff-del-fg" : "text-ink-3")}>
              {r.newLine ?? ""}
            </span>
            <span className={cx(signCol, "shrink-0 text-center select-none", r.kind === "add" ? "text-diff-add-fg" : r.kind === "del" ? "text-diff-del-fg" : "text-ink-3")}>
              {r.kind === "add" ? "+" : r.kind === "del" ? "−" : " "}
            </span>
            <span className={wrap ? "min-w-0 flex-1 whitespace-pre-wrap [overflow-wrap:anywhere] text-ink" : "whitespace-pre text-ink"}>{renderDiffLineText(r)}</span>
          </div>
        ),
      )}
    </div>
  );
}
