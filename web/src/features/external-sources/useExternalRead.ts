import { useCallback, useEffect, useState, useSyncExternalStore } from "react";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";

type Reading<T> =
  | { data: T; error?: never }
  | { data?: never; error: unknown };

/** A read belongs to its parameters, credential owner, and retry attempt, even while the previous request settles. */
export function useExternalRead<T>(read: ((signal: AbortSignal) => Promise<T>) | null) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [attempt, setAttempt] = useState(0);
  const [result, setResult] = useState<{ read: typeof read; attempt: number; owner: string; value: Reading<T> }>();
  useEffect(() => {
    if (!read) return;
    const controller = new AbortController();
    const requestOwner = owner;
    const keep = (value: Reading<T>) => {
      if (!controller.signal.aborted && credentialOwner() === requestOwner) {
        setResult({ read, attempt, owner: requestOwner, value });
      }
    };
    void read(controller.signal).then((data) => keep({ data }), (error) => keep({ error }));
    return () => controller.abort();
  }, [read, attempt, owner]);

  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  const value = result?.read === read && result.attempt === attempt && result.owner === owner ? result.value : undefined;
  return { data: value?.data, error: value?.error, loading: Boolean(read && !value), retry };
}
