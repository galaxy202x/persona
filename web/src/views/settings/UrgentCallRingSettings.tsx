// Settings › Notifications › Urgent calls (#20818): whether an urgent call rings the computers too, besides the phones
// (the manager's assistant.urgent_call.ring_computers, on by default; docs/assistant/urgent-call.md "Who rings"). Shown
// only where the hub has it: an older hub (no ring_computers), a device that may not change it, or a manager without
// urgent calls shows nothing. The PUT sends the settings back as read with the switch changed.
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { Group, Row, Switch } from "./SettingsParts";

type UrgentSettings = Record<string, unknown> & { ring_computers?: boolean };

function isUrgentSettings(v: unknown): v is UrgentSettings {
  return Boolean(v) && typeof v === "object" && !Array.isArray(v)
    && typeof (v as UrgentSettings).ring_computers === "boolean";
}

export function UrgentCallRingSettings() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [renderedOwner, setRenderedOwner] = useState(owner);
  const [set, setSet] = useState<UrgentSettings | null>(null);
  const [saving, setSaving] = useState(false);

  if (renderedOwner !== owner) {
    setRenderedOwner(owner);
    setSet(null);
    setSaving(false);
  }
  const activeSet = renderedOwner === owner ? set : null;
  const activeSaving = renderedOwner === owner ? saving : false;

  const mountedRef = useRef(false);
  const ownerEpochRef = useRef(0);
  const savingRef = useRef(false);
  const getCtrlRef = useRef<AbortController | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      ownerEpochRef.current++;
      savingRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    ownerEpochRef.current++;
    savingRef.current = false;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    return () => {
      ownerEpochRef.current++;
      savingRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, [owner]);

  useEffect(() => {
    if (credentialOwner() !== owner) return;
    const started = ownerEpochRef.current;
    const ac = new AbortController();
    getCtrlRef.current = ac;
    const current = () =>
      !ac.signal.aborted &&
      mountedRef.current &&
      started === ownerEpochRef.current &&
      credentialOwner() === owner;

    api<{ settings?: UrgentSettings; can_write?: boolean }>("/assistant/urgent-call", { signal: ac.signal })
      .then(
        (r) => {
          if (current() && r && typeof r === "object" && r.can_write !== false && isUrgentSettings(r.settings)) {
            setSet(r.settings);
          }
        },
        () => {},
      )
      .finally(() => {
        if (getCtrlRef.current === ac) getCtrlRef.current = null;
      });
    return () => {
      ac.abort();
      if (getCtrlRef.current === ac) getCtrlRef.current = null;
    };
  }, [owner]);

  if (!activeSet) return null;
  const change = async (on: boolean) => {
    if (savingRef.current || !activeSet || credentialOwner() !== owner) return;
    const started = ownerEpochRef.current;
    const targetOwner = owner;
    const payload = { ...activeSet, ring_computers: on };
    const current = () =>
      mountedRef.current &&
      started === ownerEpochRef.current &&
      credentialOwner() === targetOwner;

    savingRef.current = true;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    setSaving(true);
    try {
      const r = await api<{ settings?: UrgentSettings }>("/assistant/urgent-call", { method: "PUT", json: payload });
      if (!current()) return;
      if (r && typeof r === "object" && isUrgentSettings(r.settings)) setSet(r.settings);
    } catch {
      // the switch shows what is saved
    } finally {
      if (started === ownerEpochRef.current && credentialOwner() === targetOwner) {
        savingRef.current = false;
        if (mountedRef.current) setSaving(false);
      }
    }
  };
  return (
    <Group title={t("settings-notifications.urgent_title")} anchor="urgent">
      <Row icon="call" anchor="notify-urgent-computers" label={t("settings-notifications.urgent_computers")}>
        <Switch on={activeSet.ring_computers === true} onChange={(on) => void change(on)} disabled={activeSaving} label={t("settings-notifications.urgent_computers")} />
      </Row>
    </Group>
  );
}
