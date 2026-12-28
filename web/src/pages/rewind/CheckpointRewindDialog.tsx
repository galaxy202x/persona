// Read-only checkpoint file diff preview + confirmation dialog for "Code and conversation (checkpoint)" rewind.
// Loaded lazily off the first screen on demand so FIRST_SCREEN_BUDGET adds zero bytes.
import { useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import type { CheckpointPreview } from "../../lib/rewind";
import { loadCheckpointPreview } from "../../lib/rewind-checkpoints";
import { Button, Dialog, Spinner } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export interface CheckpointRewindDialogProps {
  open: boolean;
  mid: string;
  sid: string;
  turn: number;
  changed: number;
  promptPreview: string;
  onConfirm: () => Promise<void>;
  onClose: () => void;
}

type PreviewState =
  | { status: "loading" }
  | { status: "ready"; data: CheckpointPreview }
  | { status: "unsupported" }
  | { status: "error"; message: string };

export default function CheckpointRewindDialog({
  open,
  mid,
  sid,
  turn,
  changed,
  promptPreview,
  onConfirm,
  onClose,
}: CheckpointRewindDialogProps) {
  const [preview, setPreview] = useState<PreviewState>({ status: "loading" });
  const [attempt, setAttempt] = useState(0);
  const [expanded, setExpanded] = useState(true);
  const [running, setRunning] = useState(false);
  const [runError, setRunError] = useState("");
  const runningRef = useRef(false);
  const mountedRef = useRef(true);
  const confirmGenRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      confirmGenRef.current++;
      runningRef.current = false;
    };
  }, []);

  useEffect(() => {
    confirmGenRef.current++;
    runningRef.current = false;
    setRunning(false);
    setRunError("");
  }, [open, mid, sid, turn]);

  useEffect(() => {
    if (!open || turn <= 0) return;
    const ctl = new AbortController();
    setPreview({ status: "loading" });
    void loadCheckpointPreview(mid, sid, turn, ctl.signal).then(
      (data) => {
        if (ctl.signal.aborted) return;
        setPreview(data ? { status: "ready", data } : { status: "unsupported" });
      },
      (e: unknown) => {
        if (ctl.signal.aborted) return;
        setPreview({ status: "error", message: errorText(e) });
      },
    );
    return () => ctl.abort();
  }, [open, mid, sid, turn, attempt]);

  const fallbackSummary = changed > 0
    ? t("rewind.checkpoint_detail", { turn, files: changed })
    : t("rewind.checkpoint_detail_empty", { turn });

  const close = () => {
    if (!running && !runningRef.current) onClose();
  };

  const confirm = async () => {
    if (running || runningRef.current) return;
    const gen = ++confirmGenRef.current;
    runningRef.current = true;
    setRunning(true);
    setRunError("");
    try {
      await onConfirm();
      if (!mountedRef.current || confirmGenRef.current !== gen) return;
      runningRef.current = false;
      setRunning(false);
      onClose();
    } catch (e: unknown) {
      if (!mountedRef.current || confirmGenRef.current !== gen) return;
      runningRef.current = false;
      setRunError(e instanceof Error ? e.message : errorText(e));
      setRunning(false);
    }
  };

  const totalFiles = preview.status === "ready" ? preview.data.restore_count + preview.data.remove_count : 0;

  return (
    <Dialog
      open={open}
      onClose={close}
      title={t("rewind.checkpoint_preview_title")}
      width={520}
      footer={
        <>
          <Button tone="quiet" disabled={running} onClick={close}>
            {t("common.cancel")}
          </Button>
          <Button tone="danger" busy={running} disabled={preview.status === "loading"} testId="checkpoint-rewind-confirm" onClick={() => void confirm()}>
            {t("rewind.checkpoint_preview_confirm_action")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-3 text-sm text-ink" data-checkpoint-rewind-dialog>
        <p className="text-meta leading-relaxed text-ink-2">
          {t("rewind.checkpoint_preview_intro", { turn })}
        </p>

        {promptPreview.trim() && (
          <div className="rounded-control bg-field px-3 py-2 text-sm text-ink line-clamp-2 [overflow-wrap:anywhere]" data-checkpoint-rewind-prompt>
            {promptPreview.trim()}
          </div>
        )}

        <div className="flex items-start gap-2 rounded-control border border-line bg-surface-2 px-3 py-2 text-label text-ink-2" data-checkpoint-rewind-safety>
          <Icon name="shield" size={14} className="mt-0.5 shrink-0 text-accent-ink" />
          <span>{t("rewind.checkpoint_preview_safety_note")}</span>
        </div>

        {preview.status === "loading" && (
          <p role="status" className="flex items-center gap-2 text-label text-ink-2" data-checkpoint-preview-loading>
            <Spinner />
            <span>{t("rewind.checkpoint_preview_loading")}</span>
          </p>
        )}

        {preview.status === "unsupported" && (
          <p className="rounded-control bg-field px-3 py-2 text-label text-ink-2" data-checkpoint-preview-fallback>
            {t("rewind.checkpoint_preview_fallback", { summary: fallbackSummary })}
          </p>
        )}

        {preview.status === "error" && (
          <div className="flex flex-wrap items-center gap-2 rounded-control bg-field px-3 py-2 text-label" data-checkpoint-preview-error>
            <span className="min-w-0 flex-1 text-red [overflow-wrap:anywhere]">{preview.message}</span>
            <Button size="sm" tone="quiet" disabled={running} onClick={() => setAttempt((n) => n + 1)}>
              {t("rewind.checkpoint_preview_retry")}
            </Button>
          </div>
        )}

        {preview.status === "ready" && (
          <div className="flex flex-col gap-2" data-checkpoint-preview-ready>
            {totalFiles === 0 ? (
              <p className="rounded-control bg-field px-3 py-2 text-label text-ink-2" data-checkpoint-preview-empty>
                {t("rewind.checkpoint_preview_no_diff", { turn })}
              </p>
            ) : (
              <div className="flex flex-col gap-2 rounded-control border border-line bg-field px-3 py-2">
                <div className="flex flex-wrap items-center justify-between gap-2 text-label">
                  <div className="flex flex-wrap items-center gap-3 font-medium">
                    {preview.data.restore_count > 0 && (
                      <span className="text-ink" data-checkpoint-restore-count={preview.data.restore_count}>
                        {t("rewind.checkpoint_preview_summary_restore", { count: preview.data.restore_count })}
                      </span>
                    )}
                    {preview.data.remove_count > 0 && (
                      <span className="text-red" data-checkpoint-remove-count={preview.data.remove_count}>
                        {t("rewind.checkpoint_preview_summary_remove", { count: preview.data.remove_count })}
                      </span>
                    )}
                  </div>
                  <button
                    type="button"
                    data-checkpoint-preview-toggle
                    aria-expanded={expanded}
                    onClick={() => setExpanded((v) => !v)}
                    className="inline-flex items-center gap-1 rounded-chip px-1.5 py-0.5 text-label text-ink-2 transition-colors hover:bg-hover hover:text-ink"
                  >
                    <Icon name={expanded ? "chevron-down" : "chevron-right"} size={14} />
                    <span>{t(expanded ? "rewind.checkpoint_preview_toggle_hide" : "rewind.checkpoint_preview_toggle_show")}</span>
                  </button>
                </div>

                {expanded && (
                  <div className="flex max-h-56 flex-col gap-2.5 overflow-y-auto pt-1" data-checkpoint-preview-files>
                    {preview.data.restore_files.length > 0 && (
                      <div className="flex flex-col gap-1">
                        <div className="text-submeta font-medium text-ink-3">
                          {t("rewind.checkpoint_preview_restore_heading", { count: preview.data.restore_count })}
                        </div>
                        <ul className="flex flex-col gap-0.5 font-mono text-label text-ink" data-checkpoint-restore-list>
                          {preview.data.restore_files.map((path) => (
                            <li key={`r:${path}`} className="truncate" title={path}>
                              <span className="me-1.5 text-accent-ink">~</span>
                              {path}
                            </li>
                          ))}
                        </ul>
                      </div>
                    )}
                    {preview.data.remove_files.length > 0 && (
                      <div className="flex flex-col gap-1">
                        <div className="text-submeta font-medium text-ink-3">
                          {t("rewind.checkpoint_preview_remove_heading", { count: preview.data.remove_count })}
                        </div>
                        <ul className="flex flex-col gap-0.5 font-mono text-label text-red" data-checkpoint-remove-list>
                          {preview.data.remove_files.map((path) => (
                            <li key={`d:${path}`} className="truncate" title={path}>
                              <span className="me-1.5">-</span>
                              {path}
                            </li>
                          ))}
                        </ul>
                      </div>
                    )}
                    {preview.data.truncated && (
                      <p className="text-submeta text-ink-3" data-checkpoint-preview-truncated>
                        {t("rewind.checkpoint_preview_truncated", { limit: preview.data.limit || 50 })}
                      </p>
                    )}
                  </div>
                )}
              </div>
            )}
          </div>
        )}

        {runError && (
          <p role="alert" className="text-label break-words text-red">
            {runError}
          </p>
        )}
      </div>
    </Dialog>
  );
}
