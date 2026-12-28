// The execution catalog and one combination's verdict, read for a picker (lib/execution.ts). A hub without the routes
// (older than the four dimensions) answers 404: the catalog is then null and the pickers keep their launcher lists.
import { useCallback, useEffect, useState } from "react";
import { ApiError, errorText } from "../../lib/api";
import { cleanSpec, peekExecutionCatalog, readExecutionCatalog, validateExecution, type CombinationVerdict, type ExecutionCatalog, type ExecutionSpec } from "../../lib/execution";

export interface CatalogState {
  catalog: ExecutionCatalog | null;
  loading: boolean;
  error: string;
  /** The hub has no catalog (404: older than the four dimensions). */
  missing: boolean;
  reload: () => void;
}

/** GET /execution/catalog (?machine=&purpose=). `controlled`: a catalog given by the caller (tests, a parent that read it). */
export function useExecutionCatalog(machine: string | undefined, enabled = true, controlled?: ExecutionCatalog | null, purpose?: string): CatalogState {
  const [catalog, setCatalog] = useState<ExecutionCatalog | null>(() => (enabled && controlled === undefined ? (peekExecutionCatalog(machine, purpose) ?? null) : null));
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [missing, setMissing] = useState(() => (enabled && controlled === undefined ? peekExecutionCatalog(machine, purpose) === null : false));
  const [round, setRound] = useState(0);
  const on = enabled && controlled === undefined;
  useEffect(() => {
    if (!on) return;
    let live = true;
    const cached = peekExecutionCatalog(machine, purpose);
    if (cached !== undefined) {
      setCatalog(cached);
      setMissing(cached === null);
    } else {
      setLoading(true);
    }
    setError("");
    readExecutionCatalog(machine || undefined, purpose || undefined, { force: round > 0 })
      .then((c) => {
        if (!live) return;
        setCatalog(c);
        setMissing(c === null);
      })
      .catch((e) => {
        if (!live) return;
        if (peekExecutionCatalog(machine, purpose) === undefined) setCatalog(null);
        const gone = e instanceof ApiError && e.status === 404;
        setMissing(gone);
        setError(gone ? "" : errorText(e));
      })
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [on, machine, purpose, round]);
  const reload = useCallback(() => setRound((n) => n + 1), []);
  if (controlled !== undefined) return { catalog: controlled, loading: false, error: "", missing: controlled === null, reload };
  return { catalog, loading: on && loading, error, missing, reload };
}

/** POST /execution/validate for `spec` on `machine`, a moment after it last changed; null until answered, and when the
 *  hub could not say (a check that fails blocks nothing). `known`: a verdict the caller has already (the catalog's). */
export function useVerdict(spec: ExecutionSpec | null, machine: string | undefined, known?: CombinationVerdict | null, purpose?: string): { verdict: CombinationVerdict | null; checking: boolean } {
  const [state, setState] = useState<{ key: string; verdict: CombinationVerdict | null; checking: boolean }>({
    key: "",
    verdict: null,
    checking: false,
  });
  const key = spec ? JSON.stringify([cleanSpec(spec), machine ?? "", purpose ?? ""]) : "";
  useEffect(() => {
    if (!spec || known) {
      setState({ key, verdict: null, checking: false });
      return;
    }
    let live = true;
    setState({ key, verdict: null, checking: true });
    const timer = setTimeout(() => {
      validateExecution(spec, machine || undefined, purpose || undefined)
        .then((v) => live && setState({ key, verdict: v && typeof v.level === "string" ? v : null, checking: false }))
        .catch(() => live && setState({ key, verdict: null, checking: false }));
    }, 200);
    return () => {
      live = false;
      clearTimeout(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `key` stands for spec, machine and purpose
  }, [key, known]);
  if (known) return { verdict: known, checking: false };
  if (!spec) return { verdict: null, checking: false };
  return state.key === key
    ? { verdict: state.verdict, checking: state.checking }
    : { verdict: null, checking: true };
}
