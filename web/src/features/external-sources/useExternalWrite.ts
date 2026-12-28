import { useCallback, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";

function externalWriteError(error: unknown): string {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "external_binding_exists": return t("external-sources.duplicate");
      case "external_target_not_found": return t("external-sources.target_gone");
      case "external_binding_not_found": return t("external-sources.binding_gone");
    }
  }
  return errorText(error);
}

/** Serialize writes and apply results only to the dialog, view, scope, and login that initiated them. */
export function useExternalWrite(scope = "") {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const effectiveScope = `${owner}\0${scope}`;
  const effectiveScopeRef = useRef(effectiveScope);
  effectiveScopeRef.current = effectiveScope;

  const alive = useRef(false);
  const epochRef = useRef(1);
  const activeIdRef = useRef(0);
  const nextWriteIdRef = useRef(0);

  const [busyState, setBusyState] = useState<{ scope: string; epoch: number; value: boolean }>({
    scope: effectiveScope,
    epoch: 1,
    value: false,
  });
  const [errorState, setErrorState] = useState<{ scope: string; epoch: number; message: string }>({
    scope: effectiveScope,
    epoch: 1,
    message: "",
  });

  const busy = busyState.scope === effectiveScope && busyState.value;
  const error = errorState.scope === effectiveScope ? errorState.message : "";

  useLayoutEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      epochRef.current += 1;
      activeIdRef.current = 0;
    };
  }, []);

  useLayoutEffect(() => {
    const nextEpoch = ++epochRef.current;
    activeIdRef.current = 0;
    setBusyState({ scope: effectiveScope, epoch: nextEpoch, value: false });
    setErrorState({ scope: effectiveScope, epoch: nextEpoch, message: "" });
  }, [effectiveScope]);

  const clearError = useCallback(() => {
    setErrorState({ scope: effectiveScopeRef.current, epoch: epochRef.current, message: "" });
  }, []);

  const reset = useCallback(() => {
    const nextEpoch = ++epochRef.current;
    activeIdRef.current = 0;
    setBusyState({ scope: effectiveScopeRef.current, epoch: nextEpoch, value: false });
    setErrorState({ scope: effectiveScopeRef.current, epoch: nextEpoch, message: "" });
  }, []);

  async function write<T>(request: () => Promise<T>, done: (value: T) => void) {
    if (activeIdRef.current !== 0) return;
    const writeScope = effectiveScopeRef.current;
    const epoch = epochRef.current;
    const ownerAtStart = credentialOwner();
    const id = ++nextWriteIdRef.current;
    const current = () =>
      alive.current && epochRef.current === epoch && effectiveScopeRef.current === writeScope && ownerAtStart === credentialOwner();
    activeIdRef.current = id;
    setBusyState({ scope: writeScope, epoch, value: true });
    setErrorState({ scope: writeScope, epoch, message: "" });
    try {
      const result = await request();
      if (current()) done(result);
    } catch (failure) {
      if (current()) setErrorState({ scope: writeScope, epoch, message: externalWriteError(failure) });
    } finally {
      if (activeIdRef.current === id) {
        activeIdRef.current = 0;
        if (alive.current) {
          setBusyState((prev) => (prev.epoch === epoch ? { scope: writeScope, epoch, value: false } : prev));
        }
      }
    }
  }

  return { busy, error, write, clearError, reset };
}
