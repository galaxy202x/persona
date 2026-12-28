// Real-time auto-explainer & live companion subscription for an active meeting:
// - Shares one GET /api/v1/recordings/{id}/live?parts=explainer,explanations,private_asks stream
//   driven by `meeting_live` hub events + visible fallback polling (5 s).
// - Allows toggling real-time auto-explanations and updating the per-meeting context mid-meeting via
//   PUT /api/v1/recordings/{id}/explainer without interrupting transcription or private Q&A.
// - Renders owner-private explanation cards with concept, timestamp, concise explanation, and a
//   one-click "Follow up" button that feeds the concept + timestamp straight into PrivateAsk.
import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { api, credentialOwner, enc } from "../../../lib/api";
import type { LiveExplanation, MeetingExplainerState, PrivateAsk, RecordingLive } from "../../../lib/kb";
import { onHubEvent } from "../../../lib/store";
import { documentPage, visiblePoll } from "../../../lib/visible-poll";
import { Button, Switch, cx, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { liveClock } from "./meeting-parts";
import { syncDirectPrivateAsks, type JustMeRef } from "./just-me";

const COMPANION_PARTS = "explainer,explanations,private_asks";
const LIVE_POLL_MS = 5000;
const EXPLAINER_CONTEXT_MAX = 600;

export interface MeetingCompanionLive {
  explainerSupported: boolean;
  explainer: MeetingExplainerState;
  explanations: LiveExplanation[];
  privateAsks: PrivateAsk[];
  privateAskEnabled: boolean;
  privateAskMode: "direct" | "main_chat";
  loaded: boolean;
  updating: boolean;
  updateExplainer: (patch: { enabled?: boolean; context?: string }) => Promise<boolean>;
  refreshNow: () => void;
}

/** Subscribes to owner-private live explainer + direct private-ask updates for an active recording. */
export function useMeetingCompanionLive(
  recordingId: string,
  active: boolean,
  initial?: {
    explainerSupported?: boolean;
    explainerEnabled?: boolean;
    explainerContext?: string;
    privateAskEnabled?: boolean;
    privateAskMode?: "direct" | "main_chat";
  },
): MeetingCompanionLive {
  const [explainerSupported, setExplainerSupported] = useState<boolean>(initial?.explainerSupported === true);
  const [explainer, setExplainer] = useState<MeetingExplainerState>(() => ({
    enabled: initial?.explainerEnabled === true,
    context: initial?.explainerContext ?? "",
  }));
  const [explanations, setExplanations] = useState<LiveExplanation[]>([]);
  const [privateAsks, setPrivateAsks] = useState<PrivateAsk[]>([]);
  const [privateAskEnabled, setPrivateAskEnabled] = useState<boolean>(initial?.privateAskEnabled !== false);
  const [privateAskMode, setPrivateAskMode] = useState<"direct" | "main_chat">(
    initial?.privateAskMode === "main_chat" ? "main_chat" : "direct",
  );
  const [loaded, setLoaded] = useState(false);
  const [updating, setUpdating] = useState(false);

  const revsRef = useRef<Record<string, number>>({});
  const readingRef = useRef(false);
  const queuedRef = useRef(false);
  const aliveRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const readEpochRef = useRef(0);
  const explainerWriteGenRef = useRef(0);
  const readAbortRef = useRef<AbortController | null>(null);
  const updatingRef = useRef(false);
  const readRef = useRef<() => void>(() => {});

  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      scopeEpochRef.current += 1;
      readEpochRef.current += 1;
      readAbortRef.current?.abort();
      readAbortRef.current = null;
      readingRef.current = false;
      queuedRef.current = false;
      updatingRef.current = false;
    };
  }, []);

  useEffect(() => {
    scopeEpochRef.current += 1;
    readEpochRef.current += 1;
    readAbortRef.current?.abort();
    readAbortRef.current = null;
    readingRef.current = false;
    queuedRef.current = false;
    updatingRef.current = false;
    explainerWriteGenRef.current = 0;
    revsRef.current = {};
    setUpdating(false);
    setLoaded(false);
    setExplanations([]);
    setPrivateAsks([]);
    setExplainerSupported(initial?.explainerSupported === true);
    setExplainer({
      enabled: initial?.explainerEnabled === true,
      context: initial?.explainerContext ?? "",
    });
    if (initial?.privateAskEnabled !== undefined) setPrivateAskEnabled(initial.privateAskEnabled);
    if (initial?.privateAskMode) setPrivateAskMode(initial.privateAskMode);
    // Reset only when switching to a different recording id.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [recordingId]);

  useEffect(() => {
    if (!loaded && initial?.explainerSupported === true) {
      setExplainerSupported(true);
    }
  }, [loaded, initial?.explainerSupported]);

  const applyLive = useCallback((id: string, live: RecordingLive | null | undefined, writeGenAtStart: number) => {
    if (!live || !aliveRef.current) return;
    const knownExplainerRev = revsRef.current.explainer;
    const incomingExplainerRev = typeof live.revs?.explainer === "number" ? live.revs.explainer : undefined;
    const explainerStale =
      (writeGenAtStart !== explainerWriteGenRef.current &&
        (incomingExplainerRev === undefined || incomingExplainerRev <= (knownExplainerRev ?? -1))) ||
      (incomingExplainerRev !== undefined && knownExplainerRev !== undefined && incomingExplainerRev < knownExplainerRev);

    const knownExpListRev = revsRef.current.explanations;
    const incomingExpListRev = typeof live.revs?.explanations === "number" ? live.revs.explanations : undefined;
    const explanationsStale =
      incomingExpListRev !== undefined && knownExpListRev !== undefined && incomingExpListRev < knownExpListRev;

    const knownAsksRev = revsRef.current.private_asks;
    const incomingAsksRev = typeof live.revs?.private_asks === "number" ? live.revs.private_asks : undefined;
    const asksStale =
      incomingAsksRev !== undefined && knownAsksRev !== undefined && incomingAsksRev < knownAsksRev;

    if (live.revs) {
      for (const part of ["explainer", "explanations", "private_asks"] as const) {
        const rev = live.revs[part];
        if (typeof rev === "number") revsRef.current[part] = Math.max(revsRef.current[part] ?? 0, rev);
      }
    }
    if (!explainerStale) {
      if (live.explainer && typeof live.explainer.enabled === "boolean") {
        setExplainerSupported(true);
        setExplainer({
          enabled: live.explainer.enabled === true,
          context: live.explainer.context ?? "",
          context_set: live.explainer.context_set,
          updated_at: live.explainer.updated_at,
        });
      } else {
        setExplainerSupported(false);
      }
    }
    if (!explanationsStale && Array.isArray(live.explanations)) {
      setExplanations(live.explanations);
    }
    if (!asksStale && Array.isArray(live.private_asks)) {
      setPrivateAsks(live.private_asks);
      syncDirectPrivateAsks(id, live.private_asks);
    }
    if (typeof live.private_ask_enabled === "boolean") {
      setPrivateAskEnabled(live.private_ask_enabled);
    }
    if (live.private_ask_mode === "direct" || live.private_ask_mode === "main_chat") {
      setPrivateAskMode(live.private_ask_mode);
    }
    setLoaded(true);
  }, []);

  const read = useCallback(() => {
    if (!recordingId || !active) return;
    if (readingRef.current) {
      queuedRef.current = true;
      return;
    }
    readingRef.current = true;
    const targetId = recordingId;
    const scopeEpoch = scopeEpochRef.current;
    const readEpoch = readEpochRef.current;
    const writeGenAtStart = explainerWriteGenRef.current;
    const owner = credentialOwner();
    const ac = new AbortController();
    readAbortRef.current = ac;
    api<RecordingLive>(`/recordings/${enc(targetId)}/live`, {
      query: { parts: COMPANION_PARTS },
      dedupe: false,
      signal: ac.signal,
    })
      .then((live) => {
        if (
          !aliveRef.current ||
          ac.signal.aborted ||
          scopeEpochRef.current !== scopeEpoch ||
          readEpochRef.current !== readEpoch ||
          credentialOwner() !== owner
        ) {
          return;
        }
        applyLive(targetId, live, writeGenAtStart);
      })
      .catch(() => {
        // Older hubs or transient errors stay quiet; the next event or poll retries.
      })
      .finally(() => {
        if (readAbortRef.current === ac) {
          readAbortRef.current = null;
          readingRef.current = false;
        }
        if (
          queuedRef.current &&
          aliveRef.current &&
          !ac.signal.aborted &&
          scopeEpochRef.current === scopeEpoch &&
          readEpochRef.current === readEpoch &&
          credentialOwner() === owner
        ) {
          queuedRef.current = false;
          readRef.current();
        }
      });
  }, [recordingId, active, applyLive]);

  readRef.current = read;

  useEffect(() => {
    readEpochRef.current += 1;
    readAbortRef.current?.abort();
    readAbortRef.current = null;
    readingRef.current = false;
    queuedRef.current = false;
    if (!recordingId || !active) return;
    read();
    const stopPoll = visiblePoll(read, LIVE_POLL_MS, documentPage);
    const offEvent = onHubEvent("meeting_live", (msg) => {
      const evId = typeof msg.recording_id === "string" ? msg.recording_id : "";
      if (!evId || evId.toLowerCase() !== recordingId.toLowerCase()) return;
      const changed = Array.isArray(msg.changed) ? msg.changed.filter((x): x is string => typeof x === "string") : [];
      const relevant = changed.filter((p) => p === "explainer" || p === "explanations" || p === "private_asks");
      if (relevant.length === 0) return;
      const revs = msg.revs && typeof msg.revs === "object" ? (msg.revs as Record<string, unknown>) : null;
      const newer = relevant.some((p) => {
        const rev = revs?.[p];
        return typeof rev !== "number" || rev > (revsRef.current[p] ?? -1);
      });
      if (newer) read();
    });
    return () => {
      readEpochRef.current += 1;
      readAbortRef.current?.abort();
      readAbortRef.current = null;
      readingRef.current = false;
      queuedRef.current = false;
      stopPoll();
      offEvent();
    };
  }, [recordingId, active, read]);

  const updateExplainer = useCallback(
    async (patch: { enabled?: boolean; context?: string }): Promise<boolean> => {
      if (!recordingId || updatingRef.current) return false;
      const targetId = recordingId;
      const scopeEpoch = scopeEpochRef.current;
      const owner = credentialOwner();
      updatingRef.current = true;
      setUpdating(true);
      try {
        const res = await api<{ explainer?: MeetingExplainerState; rev?: number }>(
          `/recordings/${enc(targetId)}/explainer`,
          { method: "PUT", json: patch },
        );
        if (!aliveRef.current || scopeEpochRef.current !== scopeEpoch || credentialOwner() !== owner) return false;
        explainerWriteGenRef.current += 1;
        if (typeof res.rev === "number") {
          revsRef.current.explainer = Math.max(revsRef.current.explainer ?? 0, res.rev);
        }
        if (res.explainer) {
          setExplainer({
            enabled: res.explainer.enabled === true,
            context: res.explainer.context ?? "",
            context_set: res.explainer.context_set,
            updated_at: res.explainer.updated_at,
          });
        } else {
          setExplainer((cur) => ({
            ...cur,
            ...(patch.enabled !== undefined ? { enabled: patch.enabled } : {}),
            ...(patch.context !== undefined ? { context: patch.context, context_set: true } : {}),
          }));
        }
        return true;
      } catch {
        if (aliveRef.current && scopeEpochRef.current === scopeEpoch && credentialOwner() === owner) {
          toast(t("recording.meet_explainer_update_failed"), "error");
        }
        return false;
      } finally {
        if (scopeEpochRef.current === scopeEpoch) {
          updatingRef.current = false;
          if (aliveRef.current) setUpdating(false);
        }
      }
    },
    [recordingId],
  );

  return {
    explainerSupported,
    explainer,
    explanations,
    privateAsks,
    privateAskEnabled,
    privateAskMode,
    loaded,
    updating,
    updateExplainer,
    refreshNow: read,
  };
}

export function LiveExplainer({
  companion,
  disabled,
  canFollowUp,
  onFollowUp,
}: {
  companion: MeetingCompanionLive;
  disabled?: boolean;
  canFollowUp: boolean;
  onFollowUp: (ref: JustMeRef) => void;
}) {
  const { explainerSupported, explainer, explanations, updating, updateExplainer } = companion;
  const [editingContext, setEditingContext] = useState(false);
  const [draft, setDraft] = useState(explainer.context ?? "");
  const mountedRef = useRef(true);
  const savingRef = useRef(false);
  const editEpochRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      editEpochRef.current += 1;
      savingRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (!editingContext) setDraft(explainer.context ?? "");
  }, [explainer.context, editingContext]);

  useEffect(() => {
    if (!explainerSupported && editingContext) {
      editEpochRef.current += 1;
      setEditingContext(false);
    }
  }, [explainerSupported, editingContext]);

  if (!explainerSupported && explanations.length === 0) return null;

  const toggleEditContext = () => {
    editEpochRef.current += 1;
    setEditingContext((v) => {
      const next = !v;
      if (next) setDraft(explainer.context ?? "");
      return next;
    });
  };

  const saveContext = async () => {
    if (savingRef.current) return;
    const epoch = editEpochRef.current;
    const trimmed = draft.trim();
    savingRef.current = true;
    try {
      const ok = await updateExplainer({ context: trimmed });
      if (ok && mountedRef.current && editEpochRef.current === epoch) {
        setEditingContext(false);
      }
    } finally {
      savingRef.current = false;
    }
  };

  return (
    <div
      data-testid="meeting-explainer-panel"
      data-enabled={explainer.enabled ? "on" : "off"}
      className="flex flex-col gap-2.5 rounded-card border border-line bg-inset/60 p-3"
    >
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <div className="flex min-w-0 flex-1 items-center gap-1.5">
          <Icon name="sparkles" size={14} className={cx("shrink-0", explainer.enabled ? "text-accent-ink" : "text-ink-3")} />
          <h3 className="truncate text-meta font-semibold text-ink">{t("recording.meet_explainer_title")}</h3>
          <span className="inline-flex shrink-0 items-center gap-1 rounded-full bg-field px-1.5 py-0.5 text-submeta text-ink-3">
            <Icon name="lock" size={10} />
            {t("recording.meet_explainer_private_badge")}
          </span>
        </div>
        {explainerSupported && (
          <>
            <button
              type="button"
              data-testid="meeting-explainer-context-btn"
              disabled={disabled || updating}
              onClick={toggleEditContext}
              className="inline-flex items-center gap-1 rounded-control px-2 py-1 text-label text-ink-2 hover:bg-hover disabled:opacity-40"
            >
              <Icon name="pencil" size={12} />
              <span>{t("recording.meet_explainer_context_edit")}</span>
            </button>
            <Switch
              on={explainer.enabled}
              onChange={(next) => void updateExplainer({ enabled: next })}
              disabled={disabled || updating}
              label={t("recording.meet_explainer_toggle")}
              testId="meeting-explainer-toggle"
            />
          </>
        )}
      </div>

      {explainerSupported && editingContext && (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            void saveContext();
          }}
          className="flex items-center gap-2"
        >
          <input
            value={draft}
            maxLength={EXPLAINER_CONTEXT_MAX}
            onChange={(e) => setDraft(e.target.value)}
            placeholder={t("recording.meet_explainer_context_placeholder")}
            aria-label={t("recording.meet_explainer_context_label")}
            data-testid="meeting-explainer-context-input"
            className="h-8 min-w-0 flex-1 rounded-control border border-line bg-surface px-2.5 text-label text-ink outline-none placeholder:text-ink-3 focus:border-accent"
          />
          <Button
            type="submit"
            size="sm"
            tone="secondary"
            testId="meeting-explainer-context-save"
            disabled={disabled || updating}
          >
            {t("recording.meet_explainer_context_save")}
          </Button>
        </form>
      )}

      {!editingContext && explainer.context?.trim() && (
        <p className="truncate text-label text-ink-3" data-testid="meeting-explainer-context-preview">
          {explainer.context.trim()}
        </p>
      )}

      <div data-testid="meeting-explanations" className="flex max-h-72 flex-col gap-2 overflow-y-auto">
        {explanations.length === 0 ? (
          <p className="py-1 text-label leading-relaxed text-ink-3">
            {explainer.enabled ? t("recording.meet_explainer_waiting") : t("recording.meet_explainer_off")}
          </p>
        ) : (
          explanations.map((item) => {
            const clock = item.clock || liveClock(item.at * 1000);
            return (
              <article
                key={item.id}
                data-testid="meeting-explanation-card"
                className="flex flex-col gap-1 rounded-control border border-line/80 bg-surface px-3 py-2 shadow-xs"
              >
                <div className="flex min-w-0 items-center gap-2">
                  <span className="min-w-0 flex-1 truncate text-meta font-semibold text-ink">{item.term}</span>
                  <span className="shrink-0 rounded bg-field px-1.5 py-0.5 text-submeta text-ink-3 tabular-nums">
                    {clock}
                  </span>
                  {canFollowUp && (
                    <button
                      type="button"
                      data-testid="meeting-explanation-followup"
                      onClick={() =>
                        onFollowUp({
                          explanationId: item.id,
                          term: item.term,
                          at: item.at,
                          clock,
                        })
                      }
                      className="shrink-0 rounded-control px-2 py-0.5 text-label font-medium text-accent-ink hover:bg-accent-tint"
                    >
                      {t("recording.meet_explainer_follow_up")}
                    </button>
                  )}
                </div>
                <p className="whitespace-pre-wrap text-label leading-relaxed text-ink-2">{item.explanation}</p>
              </article>
            );
          })
        )}
      </div>
    </div>
  );
}
