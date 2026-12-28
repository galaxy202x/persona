import { useCallback, useEffect, useLayoutEffect, useReducer, useRef, useState, useSyncExternalStore } from "react";
import { loadAgyProfiles, type AgyProfilesResponse } from "./agy-profiles";
import { credentialOwner, errorText, subscribeCredentialOwner } from "./api";

export function useAgyProfiles(mid: string, online: boolean) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scope = JSON.stringify([mid, owner]);
  const [revision, retry] = useReducer((value) => value + 1, 0);
  const activeScope = useRef(scope);
  const read = useRef(0);
  const write = useRef(0);
  const savingScopeRef = useRef<string | null>(null);
  const [savingScope, setSavingScope] = useState<string>();
  const [snapshot, setSnapshot] = useState<{ scope: string; data?: AgyProfilesResponse; error?: string; loading?: boolean }>();

  useLayoutEffect(() => {
    activeScope.current = scope;
    savingScopeRef.current = null;
    setSavingScope(undefined);
    return () => {
      activeScope.current = "";
      read.current++;
      write.current++;
      savingScopeRef.current = null;
    };
  }, [scope]);

  const setData = useCallback((data: AgyProfilesResponse) => {
    if (activeScope.current !== scope || credentialOwner() !== owner) return;
    read.current++;
    write.current++;
    savingScopeRef.current = null;
    setSnapshot({ scope, data });
    setSavingScope(undefined);
    retry();
  }, [owner, scope]);

  const mutate = async (update: () => Promise<AgyProfilesResponse>) => {
    if (!mid || activeScope.current !== scope || savingScopeRef.current === scope || credentialOwner() !== owner) {
      return false;
    }
    const sequence = ++write.current;
    read.current++;
    savingScopeRef.current = scope;
    setSavingScope(scope);
    const isCurrent = () =>
      sequence === write.current &&
      activeScope.current === scope &&
      credentialOwner() === owner;
    try {
      const data = await update();
      if (!isCurrent()) return false;
      setData(data);
      return true;
    } catch (error) {
      if (!isCurrent()) return false;
      throw error;
    } finally {
      if (savingScopeRef.current === scope && sequence === write.current) {
        savingScopeRef.current = null;
      }
      if (sequence === write.current && activeScope.current === scope) {
        setSavingScope(undefined);
      }
    }
  };

  useEffect(() => {
    if (!mid || !online) return;
    const sequence = ++read.current;
    const targetOwner = owner;
    const controller = new AbortController();
    setSnapshot((previous) => ({ scope, loading: true, data: previous?.scope === scope ? previous.data : undefined }));
    void loadAgyProfiles(mid, controller.signal).then(
      (data) => {
        if (!controller.signal.aborted && sequence === read.current && activeScope.current === scope && credentialOwner() === targetOwner) {
          setSnapshot({ scope, data });
        }
      },
      (error) => {
        if (!controller.signal.aborted && sequence === read.current && activeScope.current === scope && credentialOwner() === targetOwner) {
          setSnapshot((previous) => ({ scope, data: previous?.scope === scope ? previous.data : undefined, error: errorText(error) }));
        }
      },
    );
    return () => controller.abort();
  }, [mid, online, owner, scope, revision]);

  return { ...(snapshot?.scope === scope ? snapshot : undefined), saving: savingScope === scope, retry, mutate, setData };
}
