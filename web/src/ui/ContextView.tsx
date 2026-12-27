import { useEffect } from "react";
import { isObject } from "../lib/is-object";
import { onDemand } from "../lib/on-demand";
import { useStore } from "../lib/store";
import { cx } from "./atoms";

const body = onDemand(() => import("./ContextViewBody"));

export type ContextViewDegradeReason = "text_only" | "unsupported_component" | "render_error";

/** The fallback is plain text and can render without loading the visual renderer. */
export function ContextView({
  raw,
  className,
  onDegrade,
}: {
  raw: unknown;
  className?: string;
  onDegrade?: (reason: ContextViewDegradeReason | null) => void;
}) {
  const density = useStore((s) => s.assistant?.visual_answers_density ?? "auto");
  const view = isObject(raw) ? raw : undefined;
  const text = typeof view?.fallback === "string" ? view.fallback : "";
  const available = Boolean(text.trim());
  const module = body.useModule(available && density !== "text_only");
  useEffect(() => {
    if (!onDegrade || !available) return;
    if (density === "text_only") onDegrade("text_only");
  }, [available, density, onDegrade]);
  if (!view || !available) return null;
  const fallback = (
    <p className="text-meta leading-relaxed whitespace-pre-wrap text-ink-2 select-text [overflow-wrap:anywhere]">
      {Array.from(text.slice(0, 4_000)).slice(0, 2_000).join("")}
    </p>
  );
  return (
    <div data-context-view className={cx("min-w-0", className)}>
      {density === "text_only" || !module ? fallback : (
        <module.ContextViewBody
          raw={view}
          fallback={fallback}
          compact={density === "compact"}
          onDegrade={onDegrade}
        />
      )}
    </div>
  );
}
