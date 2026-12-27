import { Suspense, useCallback, useEffect, useState } from "react";
import { t } from "../../i18n";
import { readHandoffReview, type HandoffReviewItem } from "../../lib/handoff-review";
import { lazyPage } from "../../lib/lazy-page";
import type { ScopedAssistantClient } from "../../lib/scoped-assistant-api";
import type { PausedFeature } from "../../lib/update-pauses";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const HandoffReviewDialog = lazyPage(() => import("./HandoffReviewDialog").then((m) => m.HandoffReviewDialog));

/** The features waiting for the owner. A failed read shows nothing: the features keep working either way. */
export function useHandoffReview(client: ScopedAssistantClient, enabled: boolean) {
  const [found, setFound] = useState<{ client: ScopedAssistantClient; items: HandoffReviewItem[] } | null>(null);
  const reload = useCallback(
    () => readHandoffReview(client).then((items) => setFound({ client, items }), () => {}),
    [client],
  );
  useEffect(() => {
    if (enabled) void reload();
  }, [enabled, reload]);
  // Another assistant's answer is never shown for this one.
  return { items: enabled && found?.client === client ? found.items : [], reload };
}

/** The one entry to the list, drawn only while something waits. It serves the owner of this Persona, before and after
 *  an update. */
export function HandoffReviewCard({ items, onReview }: { items: readonly HandoffReviewItem[]; onReview: () => void }) {
  if (items.length === 0) return null;
  return (
    <section
      data-testid="handoff-review-card"
      aria-label={t("settings-handoffreview.card_title", { count: items.length })}
      className="mb-4 flex flex-col gap-3 rounded-card bg-surface px-4 py-3 shadow-card sm:flex-row sm:items-center"
    >
      <div className="flex min-w-0 flex-1 items-start gap-3 sm:items-center">
        <span className="flex size-9 shrink-0 items-center justify-center rounded-control bg-accent-tint text-accent-ink">
          <Icon name="extension" size={16} />
        </span>
        <div className="min-w-0 flex-1">
          <h3 className="text-meta font-semibold text-ink">{t("settings-handoffreview.card_title", { count: items.length })}</h3>
          <p className="mt-0.5 text-label leading-relaxed text-ink-2">{t("settings-handoffreview.card_body")}</p>
        </div>
      </div>
      <Button tone="secondary" testId="handoff-review-open" onClick={onReview} className="touch-hit shrink-0 self-end whitespace-nowrap max-sm:min-h-11 sm:self-auto pointer-coarse:min-h-11">
        {t("settings-handoffreview.review")}
      </Button>
    </section>
  );
}

/** The list with its one confirmation, loaded when it is opened. */
export function HandoffReview({ open, items, client, onReload, onClose }: {
  open: boolean;
  items: readonly HandoffReviewItem[];
  client: ScopedAssistantClient;
  onReload: () => Promise<void>;
  onClose: () => void;
}) {
  if (!open) return null;
  return (
    <Suspense fallback={null}>
      <HandoffReviewDialog items={items} client={client} onReload={onReload} onClose={onClose} />
    </Suspense>
  );
}

/** Said in an update's confirmation: what stops afterwards. It never keeps the update from starting. */
export function PausedFeatures({ features }: { features: readonly PausedFeature[] }) {
  if (features.length === 0) return null;
  return (
    <div role="note" data-testid="paused-features" className="flex items-start gap-2.5 rounded-control bg-orange-tint px-3 py-2.5">
      <Icon name="info" size={15} className="mt-0.5 shrink-0 text-orange" />
      <div className="min-w-0 flex-1 space-y-1.5">
        <p className="text-meta font-semibold leading-snug break-words text-ink">{t("settings-handoffreview.pauses_title", { count: features.length })}</p>
        <ul className="list-disc space-y-0.5 pl-4 text-label leading-relaxed text-ink">
          {features.map((feature) => <li key={feature.id} className="break-words">{feature.name}</li>)}
        </ul>
        <p className="text-label leading-relaxed break-words text-ink-2">{t("settings-handoffreview.pauses_body")}</p>
      </div>
    </div>
  );
}
