// Judgment-first key result list for cycles that carry lead-authored key_results.
// The collapsed row always shows status, title, biggest gap and next action; acceptance,
// reason, evidence, verification and linked numbers appear only when expanded.
// Cycles without key_results keep the legacy metric-first rendering in DirectionOkrSection.
import { useState } from "react";
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import { DisclosureBody, DisclosureHeader } from "../../../ui/DisclosureSection";
import { When } from "../../../ui/When";
import type {
  OkrKeyResult,
  OkrKeyResultStatus,
  OkrMetricBoard,
} from "../api";
import { OkrMetricCard } from "./OkrMetricCard";
import type { OkrTimeWindow } from "./okr-model";

export interface OkrKeyResultListProps {
  keyResults: readonly OkrKeyResult[];
  metricBoards: readonly OkrMetricBoard[];
  timeWindow: OkrTimeWindow;
  onSelectWindow: (next: OkrTimeWindow) => void;
  onRefresh?: () => void;
  nowMs: number;
}

function statusLabel(status: OkrKeyResultStatus): string {
  switch (status) {
    case "met":
      return t("task-workspace.okr_kr_status_met");
    case "partial":
      return t("task-workspace.okr_kr_status_partial");
    case "not_met":
      return t("task-workspace.okr_kr_status_not_met");
    case "paused":
      return t("task-workspace.okr_kr_status_paused");
  }
}

function statusTone(status: OkrKeyResultStatus): "green" | "accent" | "danger" | "muted" {
  switch (status) {
    case "met":
      return "green";
    case "partial":
      return "accent";
    case "not_met":
      return "danger";
    case "paused":
      return "muted";
  }
}

// Render only http(s) and site-local paths as links. The server validates these at the write
// boundary; this keeps the href sink safe for stored data without adding a second business rule.
function safeHref(url: string): string | null {
  if (url.startsWith("/") && !url.startsWith("//")) return url;
  try {
    const parsed = new URL(url);
    if (parsed.protocol === "http:" || parsed.protocol === "https:") return url;
  } catch {
    return null;
  }
  return null;
}

function KeyResultRow({
  result,
  metricBoards,
  timeWindow,
  onSelectWindow,
  onRefresh,
  nowMs,
}: Omit<OkrKeyResultListProps, "keyResults"> & { result: OkrKeyResult }) {
  const [open, setOpen] = useState(false);
  const linkedMetrics = (result.metric_ids ?? [])
    .map((id) => metricBoards.find((board) => board.metric.id === id))
    .filter((board): board is OkrMetricBoard => Boolean(board));
  const verified = Boolean(result.verified_commit || result.verified_at);
  const bodyId = `okr-kr-body-${result.id}`;

  return (
    <article
      className="flex min-w-0 flex-col gap-1.5 rounded-card border border-line bg-surface p-3"
      data-testid={`tw-okr-kr-${result.id}`}
      data-status={result.status}
    >
      <DisclosureHeader
        open={open}
        onToggle={() => setOpen((value) => !value)}
        controls={bodyId}
        testId={`tw-okr-kr-toggle-${result.id}`}
        className="flex w-full min-w-0 items-center gap-2 text-left"
      >
        <span className="tw-okr-pill shrink-0" data-tone={statusTone(result.status)}>
          {statusLabel(result.status)}
        </span>
        <span className="min-w-0 flex-1 whitespace-pre-wrap break-words text-card-title font-semibold text-ink">
          {result.title}
        </span>
      </DisclosureHeader>

      {(result.gap || result.next) && (
        <div className="flex min-w-0 flex-col gap-1 pl-1">
          {result.gap && (
            <p
              className="flex min-w-0 flex-col gap-0.5 text-meta text-ink-2"
              data-testid={`tw-okr-kr-gap-${result.id}`}
            >
              <span className="text-submeta font-medium text-ink-3">
                {t("task-workspace.okr_kr_gap")}
              </span>
              <span className="whitespace-pre-wrap break-words">{result.gap}</span>
            </p>
          )}
          {result.next && (
            <p
              className="flex min-w-0 flex-col gap-0.5 text-meta text-ink-2"
              data-testid={`tw-okr-kr-next-${result.id}`}
            >
              <span className="text-submeta font-medium text-ink-3">
                {t("task-workspace.okr_kr_next")}
              </span>
              <span className="whitespace-pre-wrap break-words">{result.next}</span>
            </p>
          )}
        </div>
      )}

      <DisclosureBody open={open} id={bodyId} lazy>
        <div
          className="flex min-w-0 flex-col gap-3 pt-2"
          data-testid={`tw-okr-kr-detail-${result.id}`}
        >
          <section className="flex min-w-0 flex-col gap-1">
            <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
              {t("task-workspace.okr_kr_acceptance")}
            </h4>
            <p className="whitespace-pre-wrap break-words text-meta text-ink-2">
              {result.acceptance}
            </p>
          </section>
          <section className="flex min-w-0 flex-col gap-1">
            <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
              {t("task-workspace.okr_kr_reason")}
            </h4>
            <p className="whitespace-pre-wrap break-words text-meta text-ink-2">
              {result.reason}
            </p>
          </section>

          {result.evidence && result.evidence.length > 0 && (
            <section className="flex min-w-0 flex-col gap-1.5">
              <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
                {t("task-workspace.okr_kr_evidence")}
              </h4>
              <ul className="flex min-w-0 flex-col gap-1.5">
                {result.evidence.map((link, index) => {
                  const href = safeHref(link.url);
                  return (
                    <li key={`${link.url}-${index}`} className="flex min-w-0">
                      {href ? (
                        <a
                          href={href}
                          className="tw-okr-ref-chip max-w-full"
                          {...(href.startsWith("http")
                            ? { target: "_blank", rel: "noopener noreferrer" }
                            : {})}
                        >
                          <Icon name="link" size={12} className="shrink-0" />
                          <span className="break-words">{link.title}</span>
                        </a>
                      ) : (
                        <span className="tw-okr-ref-chip max-w-full">
                          <Icon name="link" size={12} className="shrink-0" />
                          <span className="break-words">{link.title}</span>
                        </span>
                      )}
                    </li>
                  );
                })}
              </ul>
            </section>
          )}

          <section className="flex min-w-0 flex-col gap-1">
            <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
              {t("task-workspace.okr_kr_verified")}
            </h4>
            {verified ? (
              <p
                className="flex min-w-0 flex-wrap items-center gap-2 text-meta text-ink-2"
                data-testid={`tw-okr-kr-verified-${result.id}`}
              >
                {result.verified_commit && (
                  <code className="rounded-chip bg-inset px-1.5 py-0.5 text-submeta text-ink-2">
                    {result.verified_commit}
                  </code>
                )}
                {result.verified_at && <When at={result.verified_at} />}
              </p>
            ) : (
              <p className="text-submeta text-ink-3">
                {t("task-workspace.okr_kr_verified_none")}
              </p>
            )}
          </section>

          {linkedMetrics.length > 0 && (
            <section className="flex min-w-0 flex-col gap-1.5">
              <h4 className="text-submeta font-semibold uppercase tracking-wide text-ink-3">
                {t("task-workspace.okr_kr_supporting_numbers")}
              </h4>
              <div className="flex min-w-0 flex-col gap-3">
                {linkedMetrics.map((board) => (
                  <OkrMetricCard
                    key={board.metric.id}
                    metricBoard={board}
                    timeWindow={timeWindow}
                    onSelectWindow={onSelectWindow}
                    onRefresh={onRefresh}
                    nowMs={nowMs}
                  />
                ))}
              </div>
            </section>
          )}
        </div>
      </DisclosureBody>
    </article>
  );
}

export function OkrKeyResultList(props: OkrKeyResultListProps) {
  const { keyResults, metricBoards } = props;
  const linkedMetricIds = new Set(
    keyResults.flatMap((result) => result.metric_ids ?? []),
  );
  const otherMetrics = metricBoards.filter((board) => !linkedMetricIds.has(board.metric.id));
  const [otherOpen, setOtherOpen] = useState(false);
  const otherBodyId = "okr-other-numbers-body";

  return (
    <div className="flex min-w-0 flex-col gap-2.5" data-testid="tw-okr-kr-list">
      <h3 className="text-card-title font-semibold text-ink">
        {t("task-workspace.okr_kr_list_label")}
      </h3>
      {keyResults.map((result) => (
        <KeyResultRow key={result.id} result={result} {...props} />
      ))}

      {otherMetrics.length > 0 && (
        <section className="flex min-w-0 flex-col gap-1.5 rounded-card border border-line bg-surface p-3">
          <DisclosureHeader
            open={otherOpen}
            onToggle={() => setOtherOpen((value) => !value)}
            controls={otherBodyId}
            testId="tw-okr-other-numbers-toggle"
            className="flex w-full min-w-0 items-center gap-2 text-left"
          >
            <span className="min-w-0 flex-1 text-card-title font-semibold text-ink">
              {t("task-workspace.okr_other_numbers")}
            </span>
            <span className="shrink-0 text-submeta tabular-nums text-ink-3">
              {otherMetrics.length}
            </span>
          </DisclosureHeader>
          <DisclosureBody open={otherOpen} id={otherBodyId} lazy>
            <div className="flex min-w-0 flex-col gap-3 pt-2">
              {otherMetrics.map((board) => (
                <OkrMetricCard
                  key={board.metric.id}
                  metricBoard={board}
                  timeWindow={props.timeWindow}
                  onSelectWindow={props.onSelectWindow}
                  onRefresh={props.onRefresh}
                  nowMs={props.nowMs}
                />
              ))}
            </div>
          </DisclosureBody>
        </section>
      )}
    </div>
  );
}
