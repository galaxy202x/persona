// A command's output with its terminal colours (lib/ansi.ts). Only an opened row draws one, and only for an output that
// has terminal codes, so ActionRow.tsx loads this file then.
import { useMemo } from "react";
import { parseAnsi } from "../../lib/ansi";
import { cx } from "../../ui/atoms";

const ANSI_DIM_VAR: Record<string, string> = {
  "text-red": "var(--red)",
  "text-green": "var(--green)",
  "text-orange": "var(--orange)",
  "text-accent-ink": "var(--accent-ink)",
  "text-[var(--term-magenta)]": "var(--term-magenta)",
  "text-[var(--term-cyan)]": "var(--term-cyan)",
};

export function AnsiOutput({ text }: { text: string }) {
  const runs = useMemo(() => parseAnsi(text), [text]);
  if (!runs) return <>{text}</>;
  return (
    <>
      {runs.map((run, i) => {
        const dimVar = run.dim && run.fg ? ANSI_DIM_VAR[run.fg] : undefined;
        const fg = run.dim && !dimVar ? "text-ink-3" : run.fg;
        const style = dimVar ? { color: `color-mix(in srgb, ${dimVar} 72%, var(--ink-3))` } : undefined;
        return fg || style || run.bold || run.italic || run.underline ? (
          <span
            key={i}
            style={style}
            className={cx(
              !style && fg,
              run.bold && "font-semibold",
              run.italic && "italic",
              run.underline && "underline",
            )}
          >
            {run.text}
          </span>
        ) : (
          <span key={i}>{run.text}</span>
        );
      })}
    </>
  );
}
