import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import {
  fetchReworkEscalation,
  saveReworkEscalation,
  type ReworkEscalationRequester,
} from "../../lib/rework-escalation-api";
import { Loading, toast } from "../../ui/atoms";
import { RowFailed } from "./SettingsParts";
import { ReworkEscalationSettings } from "./ReworkEscalationSettings";

type LoadState = "loading" | "ready" | "error";

/**
 * The rework escalation document editor's host lifecycle (#31963), embedded as a block inside the Automation page's
 * Supervision & Orchestration Group. It owns its own GET/PUT through the page's manager-scoped `scopedApi` (injected
 * as `requester`, which stamps X-Persona-Manager) so the document stays independent of the `/assistant` profile patch
 * flow; the editor itself stays a pure controlled form.
 */
export function ReworkEscalationCard({
  disabled,
  requester,
}: {
  /** The page's read-only gate: the loaded profile belongs to another manager. */
  disabled?: boolean;
  /** The AutomationPageInner `scopedApi`. Defaults to the global api client. */
  requester?: ReworkEscalationRequester;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [renderedScope, setRenderedScope] = useState<{ requester?: ReworkEscalationRequester; owner: string }>({ requester, owner });
  const [raw, setRaw] = useState<unknown>(null);
  const [loadState, setLoadState] = useState<LoadState>("loading");
  const [loadError, setLoadError] = useState("");
  const [saving, setSaving] = useState(false);
  const [reloadTick, setReloadTick] = useState(0);

  const scopeChanged = renderedScope.requester !== requester || renderedScope.owner !== owner;
  if (scopeChanged) {
    setRenderedScope({ requester, owner });
    setRaw(null);
    setLoadState("loading");
    setLoadError("");
    setSaving(false);
  }
  const activeRaw = scopeChanged ? null : raw;
  const activeLoadState: LoadState = scopeChanged ? "loading" : loadState;
  const activeLoadError = scopeChanged ? "" : loadError;
  const activeSaving = scopeChanged ? false : saving;

  const mountedRef = useRef(false);
  const prevScopeRef = useRef<{ requester?: ReworkEscalationRequester; owner: string }>({ requester, owner });
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const readCtrlRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current.requester !== requester || prevScopeRef.current.owner !== owner) {
      prevScopeRef.current = { requester, owner };
      scopeEpochRef.current++;
      busyRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    }
  }, [requester, owner]);

  useEffect(() => {
    const readEpoch = scopeEpochRef.current;
    const readOwner = owner;
    const controller = new AbortController();
    readCtrlRef.current?.abort();
    readCtrlRef.current = controller;
    setLoadState("loading");
    setLoadError("");
    const isCurrent = () =>
      mountedRef.current
      && !controller.signal.aborted
      && scopeEpochRef.current === readEpoch
      && credentialOwner() === readOwner;
    fetchReworkEscalation(controller.signal, requester).then(
      (doc) => {
        if (!isCurrent()) return;
        setRaw(doc);
        setLoadState("ready");
      },
      (e: unknown) => {
        if (!isCurrent() || isAbort(e)) return;
        setLoadError(errorText(e));
        setLoadState("error");
      },
    );
    return () => {
      controller.abort();
      if (readCtrlRef.current === controller) readCtrlRef.current = null;
    };
  }, [requester, owner, reloadTick]);

  const handleSave = async (wire: Record<string, unknown>) => {
    const saveOwner = credentialOwner();
    if (busyRef.current || disabled || saveOwner !== owner) return;
    const saveEpoch = scopeEpochRef.current;
    busyRef.current = true;
    readCtrlRef.current?.abort();
    readCtrlRef.current = null;
    const isCurrent = () =>
      mountedRef.current
      && scopeEpochRef.current === saveEpoch
      && credentialOwner() === saveOwner;
    setSaving(true);
    try {
      const saved = await saveReworkEscalation(wire, undefined, requester);
      if (!isCurrent()) return;
      // The hub echoes the stored document; re-seed the dirty baseline from it so a server-normalized shape wins.
      setRaw(saved);
      toast(t("settings-configuration.saved"), "ok");
    } catch (e) {
      if (!isCurrent()) return;
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      throw e;
    } finally {
      if (scopeEpochRef.current === saveEpoch && credentialOwner() === saveOwner) {
        busyRef.current = false;
      }
      if (isCurrent()) setSaving(false);
    }
  };

  if (activeLoadState === "loading") {
    return (
      <div className="px-4 py-4" data-rework-escalation-loading="">
        <Loading />
      </div>
    );
  }
  if (activeLoadState === "error") {
    return (
      <RowFailed
        text={activeLoadError || t("settings-configuration.error_failed")}
        retry={t("settings-assistantsettings.retry")}
        onRetry={() => setReloadTick((n) => n + 1)}
      />
    );
  }
  return (
    <div className="px-4 py-3.5" data-rework-escalation-card="">
      <ReworkEscalationSettings raw={activeRaw} disabled={disabled} saving={activeSaving} onSave={handleSave} />
    </div>
  );
}
