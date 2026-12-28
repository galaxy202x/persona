// Shared request, polling, toggle and action state for a machine's extension control sections (BrowserSection,
// ComputerSection, IPhoneSection): one latest-wins request line per machine (#5455), visibility-aware polling,
// and switch/action error handling.
import { useEffect, useRef, useState } from "react";
import { api, enc, errorText } from "../../lib/api";
import { documentPage, latestRequest, visiblePoll } from "../../lib/visible-poll";
import { toast } from "../../ui/atoms";

export interface MachineExtensionControlOptions<T extends { enabled: boolean }> {
  mid: string;
  resource: string;
  initial: T;
  online: boolean;
  readTimeoutMs?: number;
  merge?: (fresh: T | null, initial: T) => T;
  pollEvery: (shown: T) => number;
  toggleError: (on: boolean, error: string) => string;
}

export function useMachineExtensionControl<T extends { enabled: boolean }>({
  mid,
  resource,
  initial,
  online,
  readTimeoutMs,
  merge,
  pollEvery,
  toggleError,
}: MachineExtensionControlOptions<T>) {
  const scopeKey = `${mid}\0${resource}`;
  // What the hub said since the page opened (newer than the machine list's), scoped to the active machine & resource.
  const [freshState, setFreshState] = useState<{ key: string; value: T } | null>(null);
  const [savingKey, setSavingKey] = useState<string | null>(null);
  const [actingKey, setActingKey] = useState<string | null>(null);
  const [checkingKey, setCheckingKey] = useState<string | null>(null);

  const fresh = freshState?.key === scopeKey ? freshState.value : null;
  const saving = savingKey === scopeKey;
  const acting = actingKey === scopeKey;
  const checking = checkingKey === scopeKey;
  const shown = merge ? merge(fresh, initial) : (fresh ?? initial);
  const enabled = shown.enabled;
  const pollMs = pollEvery(shown);
  const endpoint = `/machines/${enc(mid)}/${resource}`;

  // One request line per machine: disposed when another machine is shown or the page unmounts, so older answers never land.
  // Declared before the effects that read through it, so it exists when they first run.
  const reads = useRef<ReturnType<typeof latestRequest<T>> | null>(null);
  const toggleSeq = useRef(0);
  const actionSeq = useRef(0);
  const checkSeq = useRef(0);
  const savingRef = useRef(false);
  const actingRef = useRef(false);
  const checkingRef = useRef(false);
  const writeSeq = useRef(0);
  const latestAppliedWrite = useRef(0);
  useEffect(() => {
    setFreshState(null);
    setSavingKey(null);
    setActingKey(null);
    setCheckingKey(null);
    savingRef.current = false;
    actingRef.current = false;
    checkingRef.current = false;
    toggleSeq.current++;
    actionSeq.current++;
    checkSeq.current++;
    writeSeq.current++;
    latestAppliedWrite.current = 0;
    // A failed read leaves the machine list's copy (or the last answer) on screen.
    const line = latestRequest<T>((value) => setFreshState({ key: scopeKey, value }), () => {});
    reads.current = line;
    return () => {
      line.dispose();
      if (reads.current === line) reads.current = null;
      savingRef.current = false;
      actingRef.current = false;
      checkingRef.current = false;
      toggleSeq.current++;
      actionSeq.current++;
      checkSeq.current++;
      writeSeq.current++;
      latestAppliedWrite.current = 0;
    };
  }, [scopeKey]);

  const refresh = () =>
    reads.current?.run(() =>
      api<T>(endpoint, readTimeoutMs !== undefined ? { timeout: readTimeoutMs, dedupe: false } : { dedupe: false }),
    ) ?? Promise.resolve();
  const refreshRef = useRef(refresh);
  refreshRef.current = refresh;

  // Runs a write and shows its answer as the latest one (an older read still in flight is dropped). If another machine
  // is shown by the time it comes back, both its answer and its failure belong to the machine left behind and are dropped.
  // Out-of-order writes on the same machine never let an older write overwrite a newer applied write.
  const write = async (send: () => Promise<T>) => {
    const line = reads.current;
    const order = ++writeSeq.current;
    try {
      const value = await send();
      if (line && line === reads.current && order >= latestAppliedWrite.current) {
        latestAppliedWrite.current = order;
        void line.run(() => Promise.resolve(value));
      }
    } catch (e) {
      if (line && line === reads.current) throw e;
    }
  };

  useEffect(() => {
    if (online && enabled) void refreshRef.current();
  }, [mid, resource, online, enabled]);

  useEffect(() => {
    if (!pollMs) return;
    // visiblePoll asks right away when it starts; the page just asked (on open or with the action that started this).
    let started = false;
    const stop = visiblePoll(() => { if (started) void refreshRef.current(); }, pollMs, documentPage);
    started = true;
    return stop;
  }, [mid, resource, pollMs]);

  const toggle = async (on: boolean) => {
    if (savingRef.current || !reads.current) return;
    savingRef.current = true;
    const seq = ++toggleSeq.current;
    setSavingKey(scopeKey);
    try {
      await write(() => api<T>(endpoint, { method: "PUT", json: { enabled: on } }));
    } catch (e) {
      if (toggleSeq.current === seq) toast(toggleError(on, errorText(e)), "error");
    } finally {
      if (toggleSeq.current === seq) {
        savingRef.current = false;
        setSavingKey(null);
      }
    }
  };

  const postAction = async (action: string, json?: Record<string, unknown>) => {
    if (actingRef.current || !reads.current) return;
    actingRef.current = true;
    const seq = ++actionSeq.current;
    setActingKey(scopeKey);
    try {
      await write(() => api<T>(`${endpoint}/${action}`, json !== undefined ? { method: "POST", json } : { method: "POST" }));
    } catch (e) {
      if (actionSeq.current === seq) toast(errorText(e), "error");
    } finally {
      if (actionSeq.current === seq) {
        actingRef.current = false;
        setActingKey(null);
      }
    }
  };

  const recheck = async () => {
    if (checkingRef.current || !reads.current) return;
    checkingRef.current = true;
    const seq = ++checkSeq.current;
    setCheckingKey(scopeKey);
    try {
      await refresh();
    } finally {
      if (checkSeq.current === seq) {
        checkingRef.current = false;
        setCheckingKey(null);
      }
    }
  };

  return { shown, enabled, saving, acting, checking, toggle, postAction, recheck };
}
