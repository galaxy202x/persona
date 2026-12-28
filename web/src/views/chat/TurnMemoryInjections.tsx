// Per-turn automatically injected reference memories: a quiet, default-collapsed pill above the
// assistant's reply (right below the user's message). Lazy-loaded by SegmentView only when a turn
// actually carries >= 1 injected memory and Settings › Memory › "Show injected memories in chat"
// is enabled, keeping zero overhead on turns without injected memories or when turned off.
import { memo, useId, useState } from "react";
import { t } from "../../i18n";
import type { TurnMemoryInjection, TurnMemorySource } from "../../lib/types";
import { cx } from "../../ui/atoms";
import { DisclosureChevron } from "../../ui/Disclosure";
import { DisclosureBody } from "../../ui/DisclosureSection";
import { Icon, type IconName } from "../../ui/icons";

interface SourceBadgeSpec {
  key: string;
  icon: IconName;
  labelKey: string;
  badgeClass: string;
}

function sourceSpec(source: TurnMemorySource): SourceBadgeSpec {
  switch (source) {
    case "local_kb":
      return {
        key: "local_kb",
        icon: "book",
        labelKey: "chat-turnmemory.source_local_kb",
        badgeClass: "bg-accent-tint text-accent-ink",
      };
    case "project_shared":
      return {
        key: "project_shared",
        icon: "layers",
        labelKey: "chat-turnmemory.source_project_shared",
        badgeClass: "bg-green-tint text-green",
      };
    default:
      return {
        key: "memory",
        icon: "sparkle",
        labelKey: "chat-turnmemory.source_memory",
        badgeClass: "bg-field text-ink-2",
      };
  }
}

export const TurnMemoryInjections = memo(function TurnMemoryInjections({
  memories,
}: {
  memories: readonly TurnMemoryInjection[];
}) {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  if (!memories.length) return null;
  const toggleExpanded = () => setOpen((v) => !v);

  return (
    <div
      role="region"
      aria-label={t("chat-turnmemory.region_label")}
      data-turn-memory={memories.length}
      data-testid="turn-memory-injections"
      className="min-w-0 max-w-full"
    >
      <button
        type="button"
        aria-expanded={open}
        aria-controls={panelId}
        data-testid="turn-memory-capsule"
        onClick={toggleExpanded}
        className={cx(
          "inline-flex max-w-full items-center gap-1.5 rounded-full border border-line bg-inset px-2.5 py-1 text-left text-label font-medium text-ink-2 transition-colors",
          "hover:border-line-strong hover:bg-hover hover:text-ink",
          "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent",
          "[@media(pointer:coarse)]:h-9",
        )}
      >
        <Icon name="sparkles" size={13} className="shrink-0 text-ai" />
        <span className="min-w-0 truncate tabular-nums">
          {t("chat-turnmemory.capsule", { count: memories.length })}
        </span>
        <DisclosureChevron open={open} size={11} className="shrink-0 text-ink-3" />
      </button>

      <DisclosureBody
        open={open}
        id={panelId}
        lazy
        className="mt-1.5 max-w-full overflow-hidden rounded-card border border-line bg-surface shadow-hairline"
      >
        <ul data-testid="turn-memory-list" className="divide-y divide-line">
          {memories.map((item, idx) => {
            const spec = sourceSpec(item.source);
            return (
              <li
                key={`${spec.key}:${idx}:${item.summary}`}
                data-memory-source={spec.key}
                className="flex flex-wrap items-start gap-2 px-3 py-2 sm:flex-nowrap sm:items-start"
              >
                <span
                  className={cx(
                    "inline-flex shrink-0 items-center gap-1 rounded-chip px-1.5 py-0.5 text-submeta font-medium whitespace-nowrap",
                    spec.badgeClass,
                  )}
                >
                  <Icon name={spec.icon} size={11} className="shrink-0" />
                  {t(spec.labelKey)}
                </span>
                <span className="min-w-0 flex-1 text-meta leading-relaxed text-ink break-words [overflow-wrap:anywhere]">
                  {item.summary}
                </span>
              </li>
            );
          })}
        </ul>
      </DisclosureBody>
    </div>
  );
});
