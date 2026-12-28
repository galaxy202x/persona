import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { conversationDeletionScope } from "../../lib/conversation-deleted";

export const DIRECTION_CLEAR_FEATURE = "assistant_direction_clear";

export type DirectionClearReceipt = { epoch: number; history: string; clear_floor_seq: number; clear_floor_at: string };

export function useDirectionClear(mid: string, sid: string, enabled: boolean, history: string | undefined,
  onCleared: (receipt: DirectionClearReceipt) => void, onRefresh: () => void) {
  const key = JSON.stringify([conversationDeletionScope(), mid, sid]);
  const [ready, setReady] = useState<{ scope: string; epoch?: number }>();
  const [busyKeys, setBusyKeys] = useState<ReadonlySet<string>>(() => new Set());
  const [error, setError] = useState<{ scope: string; text: string; id: number }>();
  const [refresh, setRefresh] = useState(0);
  const eligibility = JSON.stringify([key, history, refresh]);
  const current = useRef<{ key: string; enabled: boolean; onCleared: typeof onCleared; onRefresh: typeof onRefresh }>(null!);
  current.current = { key, enabled, onCleared, onRefresh };
  useEffect(() => {
    if (!enabled) return;
    const ctl = new AbortController();
    void import("../../lib/conversation-switch").then(({ directionClearState }) =>
      directionClearState({ machine_id: mid, session_id: sid }, ctl.signal, history, refresh)).then((state) => {
        if (ctl.signal.aborted) return;
        const epoch = state.direction_clear === true && Number.isSafeInteger(state.epoch) && state.epoch > 0 ? state.epoch : undefined;
        setReady({ scope: eligibility, epoch });
      }, () => { if (!ctl.signal.aborted) setReady({ scope: eligibility }); });
    return () => ctl.abort();
  }, [mid, sid, enabled, eligibility]);
  const epoch = enabled && ready?.scope === eligibility ? ready.epoch : undefined;
  const dismissError = useCallback(() => setError((cur) => (cur?.scope === key ? undefined : cur)), [key]);
  const setBusy = useCallback((targetKey: string, active: boolean) => {
    setBusyKeys((prev) => {
      if (prev.has(targetKey) === active) return prev;
      const next = new Set(prev);
      if (active) next.add(targetKey);
      else next.delete(targetKey);
      return next;
    });
  }, []);

  const pressing = useRef(new Set<string>());
  const clear = useCallback(async (): Promise<boolean> => {
    if (!epoch || pressing.current.has(key)) return false;
    pressing.current.add(key);
    try {
      const { runDirectionClear } = await import("./directionClearRun");
      return await runDirectionClear({ key, mid, sid, epoch, current, setBusy, setRefresh, setError, dismissError, onCleared: current.current.onCleared });
    } catch (e) {
      if (current.current.key === key && current.current.enabled) {
        setError((prev) => ({ scope: key, text: t("assistant-assistantchat.clear_failed", { error: errorText(e) }), id: (prev?.id ?? 0) + 1 }));
      }
      return false;
    } finally {
      pressing.current.delete(key);
    }
  }, [dismissError, epoch, key, mid, setBusy, sid]);
  const isBusy = busyKeys.has(key);
  return useMemo(() => {
    const currentError = enabled && error?.scope === key ? error : undefined;
    return {
      available: !!epoch,
      checking: enabled && ready?.scope !== eligibility,
      busy: isBusy,
      error: currentError?.text,
      errorId: currentError?.id ?? 0,
      dismissError,
      clear,
    };
  }, [epoch, enabled, ready, eligibility, isBusy, key, error, dismissError, clear]);
}
