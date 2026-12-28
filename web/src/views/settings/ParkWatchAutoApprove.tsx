import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { chosenManager, MANAGER_HEADER } from "../../lib/manager-choice";
import { toast } from "../../ui/atoms";
import { Group, Row, Switch } from "./SettingsParts";

interface ParkWatchProfile {
  manager?: string;
  park_watch_auto_approve?: boolean;
}

/** Command-watch approval lives apart from supervision and task follow-up so its write and rollback stay local. */
export function ParkWatchAutoApprove({ manager, profile, onSaved }: {
  manager: string;
  profile: object | null;
  onSaved?: (profile: ParkWatchProfile) => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const current = profile as ParkWatchProfile | null;
  const stored = current?.park_watch_auto_approve;
  const scopeKey = JSON.stringify([manager, owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [value, setValue] = useState(stored);
  const [busy, setBusy] = useState(false);

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setValue(stored);
    setBusy(false);
  }
  const activeValue = renderedScope === scopeKey ? value : stored;
  const activeBusy = renderedScope === scopeKey ? busy : false;

  const mountedRef = useRef(false);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const onSavedRef = useRef(onSaved);
  useLayoutEffect(() => {
    onSavedRef.current = onSaved;
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current++;
      busyRef.current = false;
    }
  }, [scopeKey]);

  useEffect(() => { setValue(stored); }, [stored, manager, owner]);

  if (typeof stored !== "boolean" || typeof activeValue !== "boolean" || !profile) return null;
  const readOnly = current?.manager !== manager;
  const label = t("settings-park-watch.auto_approve");

  const save = async (on: boolean) => {
    if (busyRef.current || readOnly || activeValue === on || credentialOwner() !== owner) return;
    const before = activeValue;
    const started = scopeEpochRef.current;
    const targetManager = manager;
    const targetOwner = owner;
    const startChosen = chosenManager();
    const deliverSaved = onSavedRef.current;
    const sameScope = () =>
      started === scopeEpochRef.current &&
      credentialOwner() === targetOwner &&
      chosenManager() === startChosen;
    const localLive = () => mountedRef.current && sameScope();

    busyRef.current = true;
    setBusy(true);
    setValue(on);
    try {
      const saved = await api<ParkWatchProfile>("/assistant", {
        method: "PUT",
        headers: { [MANAGER_HEADER]: targetManager },
        json: { park_watch_auto_approve: on },
      });
      if (saved.manager !== targetManager || saved.park_watch_auto_approve !== on) {
        throw new Error(t("settings-park-watch.unconfirmed"));
      }
      if (!sameScope()) return;
      if (localLive()) setValue(saved.park_watch_auto_approve);
      deliverSaved?.(saved);
    } catch (e) {
      if (!localLive()) return;
      setValue(before);
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (sameScope()) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };

  return (
    <Group title={t("settings-park-watch.title")}>
      <Row anchor="park-watch-auto-approve" label={label} hint={t("settings-park-watch.hint")} wrapHint>
        <Switch on={activeValue} onChange={(on) => void save(on)} disabled={activeBusy || readOnly} label={label} />
      </Row>
    </Group>
  );
}
