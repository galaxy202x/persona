// "Also show botmux sessions" in a machine page's header, beside its engine (#2575, #2842, iOS BotmuxSwitchModel): whether
// this computer's botmux sessions are listed beside its engine's, one click to flip. GET / PUT
// /api/v1/machines/{mid}/botmux {"on"}; the hub keeps it per machine (hub.json's machines[].botmux is the default, on
// when unset) and tells the node at once.
import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, enc, errorText, subscribeCredentialOwner } from "../../lib/api";
import { cx, toast } from "../../ui/atoms";
import { t } from "../../i18n";

export function BotmuxSwitch({ machineID }: { machineID: string }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([machineID, owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [on, setOn] = useState<boolean | null>(null); // null until the hub answered
  const [saving, setSaving] = useState(false);
  const hintID = useId();

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setOn(null);
    setSaving(false);
  }
  const activeOn = renderedScope === scopeKey ? on : null;
  const activeSaving = renderedScope === scopeKey ? saving : false;

  const mountedRef = useRef(false);
  const scopeEpochRef = useRef(0);
  const savingRef = useRef(false);
  const getCtrlRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current++;
      savingRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    scopeEpochRef.current++;
    savingRef.current = false;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    return () => {
      scopeEpochRef.current++;
      savingRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, [scopeKey]);

  useEffect(() => {
    if (credentialOwner() !== owner) return;
    const started = scopeEpochRef.current;
    const ac = new AbortController();
    getCtrlRef.current = ac;
    const current = () =>
      !ac.signal.aborted &&
      mountedRef.current &&
      started === scopeEpochRef.current &&
      credentialOwner() === owner;

    api<{ on: boolean }>(`/machines/${enc(machineID)}/botmux`, { signal: ac.signal })
      .then((r) => {
        if (!current()) return;
        setOn(r.on);
      })
      .catch(() => {
        if (!current()) return;
        setOn(null); // an older hub has no such route: no switch
      })
      .finally(() => {
        if (getCtrlRef.current === ac) getCtrlRef.current = null;
      });
    return () => {
      ac.abort();
      if (getCtrlRef.current === ac) getCtrlRef.current = null;
    };
  }, [machineID, owner, scopeKey]);

  if (activeOn === null) return null;

  const change = async (next: boolean) => {
    if (savingRef.current || activeOn === null || credentialOwner() !== owner) return;
    const started = scopeEpochRef.current;
    const previous = activeOn;
    const current = () =>
      mountedRef.current &&
      started === scopeEpochRef.current &&
      credentialOwner() === owner;

    savingRef.current = true;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    setSaving(true);
    setOn(next);
    try {
      const r = await api<{ on: boolean }>(`/machines/${enc(machineID)}/botmux`, { method: "PUT", json: { on: next } });
      if (!current()) return;
      setOn(r.on);
    } catch (e) {
      if (!current()) return;
      setOn(previous);
      toast(t("machines-botmuxswitch.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (started === scopeEpochRef.current && credentialOwner() === owner) {
        savingRef.current = false;
        if (mountedRef.current) setSaving(false);
      }
    }
  };

  // The pill names the setting and its state. The footer explains its effect on hover and to a screen reader.
  return (
    <button
      type="button"
      role="switch"
      aria-checked={activeOn}
      aria-label={t("machines-botmuxswitch.label")}
      aria-describedby={hintID}
      title={t("machines-botmuxswitch.footer")}
      data-testid="botmux-switch"
      disabled={activeSaving}
      onClick={() => void change(!activeOn)}
      className={cx(
        "touch-hit inline-flex h-5 items-center gap-1 whitespace-nowrap rounded-full px-1.5 text-[11px] font-medium shadow-hairline transition-colors disabled:opacity-60",
        activeOn ? "bg-accent-tint text-accent-ink" : "bg-inset text-ink-2 enabled:hover:bg-hover",
      )}
    >
      <span className={cx("size-1.5 shrink-0 rounded-full", activeOn ? "bg-accent" : "bg-ink-3")} />
      {t("machines-botmuxswitch.label")}
      <span>· {activeOn ? t("machines-botmuxswitch.on") : t("machines-botmuxswitch.off")}</span>
      <span id={hintID} className="sr-only">{t("machines-botmuxswitch.footer")}</span>
    </button>
  );
}
