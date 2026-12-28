// The weekly review's hub routes (docs/assistant/weekly-review.md "API"); their bodies are the generated wire types.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { integrationHref } from "../../lib/settings-href";
import type { WeeklyReview, WeeklyReviewList, WeeklyReviewMeetingPick, WeeklyReviewSettings } from "../../lib/weekly-review-wire";

const managerHeaders = (manager?: string): HeadersInit | undefined =>
  manager ? { [MANAGER_HEADER]: manager } : undefined;

/** The presenter's address for a review. */
export const reviewPath = (id: string, manager?: string) =>
  `/reviews/${encodeURIComponent(id)}${manager ? `?manager=${encodeURIComponent(manager)}` : ""}`;

export const reviewSettingsHref = (manager?: string) =>
  integrationHref({ kind: "builtin_module", id: "weekly-review" }, manager);

export const listReviews = (manager?: string) =>
  api<WeeklyReviewList>("/weekly-reviews", manager ? { headers: managerHeaders(manager) } : undefined);
export const getReview = (id: string, signal?: AbortSignal, manager?: string) =>
  api<WeeklyReview>(`/weekly-reviews/${encodeURIComponent(id)}`, { signal, headers: managerHeaders(manager) });
/** Prepares the last seven days now: the hub answers at once with the review as preparing. */
export const startReview = (manager?: string) =>
  api<WeeklyReview>("/weekly-reviews", { method: "POST", ...(manager ? { headers: managerHeaders(manager) } : {}) });
/** The owner's pick for a review's meeting; the hub answers the review with its meeting as it is now. */
export const pickMeeting = (id: string, pick: WeeklyReviewMeetingPick, manager?: string) =>
  api<WeeklyReview>(`/weekly-reviews/${encodeURIComponent(id)}/meeting`, { method: "POST", json: pick, headers: managerHeaders(manager) });
export const getReviewSettings = (manager?: string) =>
  api<WeeklyReviewSettings>("/weekly-review/settings", manager ? { headers: managerHeaders(manager) } : undefined);
export const putReviewSettings = (v: WeeklyReviewSettings, manager?: string) =>
  api<WeeklyReviewSettings>("/weekly-review/settings", { method: "PUT", json: v, ...(manager ? { headers: managerHeaders(manager) } : {}) });

/** How often a review being prepared is read again. */
export const PREPARING_POLL_MS = 2000;

/** One review, read again while the hub is still preparing it (the hub sends no event when it is ready). */
export function useReview(id: string, pollPreparing = true, manager?: string): { review: WeeklyReview | null; error: string | null; reload: () => void; replace: (r: WeeklyReview) => void } {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scope = `${owner}\0${id}\0${manager ?? ""}`;
  const [loaded, setLoaded] = useState<{ scope: string; review: WeeklyReview | null }>({ scope, review: null });
  const [failed, setFailed] = useState<{ scope: string; error: string | null }>({ scope, error: null });
  const [round, setRound] = useState(0);
  const activeAbortRef = useRef<AbortController | null>(null);
  const timerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const readSeqRef = useRef(0);

  useEffect(() => {
    let active = true;
    const ac = new AbortController();
    const requestOwner = owner;
    const seq = ++readSeqRef.current;
    activeAbortRef.current = ac;
    if (timerRef.current !== undefined) {
      clearTimeout(timerRef.current);
      timerRef.current = undefined;
    }
    setLoaded((prev) => (prev.scope === scope ? prev : { scope, review: null }));
    setFailed((prev) => (prev.scope === scope ? prev : { scope, error: null }));
    const current = () =>
      active && !ac.signal.aborted && readSeqRef.current === seq && credentialOwner() === requestOwner;
    const read = () => {
      if (!current()) return;
      getReview(id, ac.signal, manager).then((r) => {
        if (!current()) return;
        setLoaded({ scope, review: r });
        setFailed({ scope, error: null });
        if (pollPreparing && r.state === "preparing") {
          timerRef.current = setTimeout(read, PREPARING_POLL_MS);
        }
      }, (e: unknown) => {
        if (current() && !isAbort(e)) setFailed({ scope, error: errorText(e) });
      });
    };
    read();
    return () => {
      active = false;
      if (readSeqRef.current === seq) readSeqRef.current += 1;
      ac.abort();
      if (activeAbortRef.current === ac) activeAbortRef.current = null;
      if (timerRef.current !== undefined) {
        clearTimeout(timerRef.current);
        timerRef.current = undefined;
      }
    };
  }, [id, pollPreparing, manager, owner, scope, round]);
  const reload = useCallback(() => {
    setFailed({ scope, error: null });
    setRound((n) => n + 1);
  }, [scope]);
  const replace = useCallback((r: WeeklyReview) => {
    if (credentialOwner() !== owner) return;
    readSeqRef.current += 1;
    activeAbortRef.current?.abort();
    activeAbortRef.current = null;
    if (timerRef.current !== undefined) {
      clearTimeout(timerRef.current);
      timerRef.current = undefined;
    }
    setLoaded({ scope, review: r });
    setFailed({ scope, error: null });
  }, [owner, scope]);
  return {
    review: loaded.scope === scope ? loaded.review : null,
    error: failed.scope === scope ? failed.error : null,
    reload,
    replace,
  };
}
