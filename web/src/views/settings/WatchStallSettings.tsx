import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { chosenManager, MANAGER_HEADER } from "../../lib/manager-choice";
import { toast } from "../../ui/atoms";
import { Group, Row, settingsFieldClass, Switch } from "./SettingsParts";

interface WatchStallProfile {
  manager?: string;
  watch_stall_guard?: boolean;
  watch_max_wait_minutes?: number;
  watch_stall_after_minutes?: number;
  watch_stall_escalate_minutes?: number;
}

interface Draft {
  maxWait: string;
  stallAfter: string;
  escalate: string;
}

function draftFrom(stored: WatchStallProfile | null): Draft {
  return {
    maxWait: String(stored?.watch_max_wait_minutes ?? 240),
    stallAfter: String(stored?.watch_stall_after_minutes ?? 90),
    escalate: String(stored?.watch_stall_escalate_minutes ?? 30),
  };
}

/** Watch stall bounds are server-owned effective values; this page writes the four settings. */
export function WatchStallSettings({ manager, profile, onSaved }: {
  manager: string;
  profile: object | null;
  onSaved?: (profile: WatchStallProfile) => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const current = profile as WatchStallProfile | null;
  const stored = current;
  const scopeKey = JSON.stringify([manager, owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [on, setOn] = useState<boolean | undefined>(stored?.watch_stall_guard);
  const [draft, setDraft] = useState<Draft>(() => draftFrom(stored));
  const [busy, setBusy] = useState(false);

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setOn(stored?.watch_stall_guard);
    setDraft(draftFrom(stored));
    setBusy(false);
  }
  const activeOn = renderedScope === scopeKey ? on : stored?.watch_stall_guard;
  const activeDraft = renderedScope === scopeKey ? draft : draftFrom(stored);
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

  useEffect(() => {
    setOn(stored?.watch_stall_guard);
    setDraft(draftFrom(stored));
  }, [stored, manager, owner]);

  if (!stored || typeof stored.watch_stall_guard !== "boolean") return null;
  const readOnly = current?.manager !== manager;
  const label = t("settings-watch-stall.title");

  const savePatch = async (patch: Partial<WatchStallProfile>, onError?: () => void) => {
    if (busyRef.current || readOnly || credentialOwner() !== owner) return;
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
    try {
      const saved = await api<WatchStallProfile>("/assistant", {
        method: "PUT",
        headers: { [MANAGER_HEADER]: targetManager },
        json: patch,
      });
      if (saved.manager !== targetManager) throw new Error(t("settings-watch-stall.unconfirmed"));
      if (!sameScope()) return;
      if (localLive() && typeof saved.watch_stall_guard === "boolean") {
        setOn(saved.watch_stall_guard);
      }
      deliverSaved?.(saved);
    } catch (e) {
      if (!localLive()) return;
      onError?.();
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (sameScope()) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };

  const saveNumber = (field: keyof Draft, raw: string, key: keyof WatchStallProfile, min: number, max: number) => {
    // A cleared field must not become 0 (Number("") === 0), which the server treats as
    // "disable this detector". Reject blanks before numeric conversion and restore the saved
    // (or built-in default) value, matching the initial draft.
    const fallback = key === "watch_max_wait_minutes" ? 240
      : key === "watch_stall_after_minutes" ? 90
        : 30;
    const savedText = String(stored?.[key] ?? fallback);
    const trimmed = raw.trim();
    if (trimmed === "") {
      setDraft((d) => ({ ...d, [field]: savedText }));
      return;
    }
    const value = Number(trimmed);
    if (!Number.isInteger(value) || value < min || value > max) return;
    void savePatch(
      { [key]: value } as Partial<WatchStallProfile>,
      () => setDraft((d) => ({ ...d, [field]: savedText })),
    );
  };

  const numberRow = (field: keyof Draft, key: keyof WatchStallProfile, labelKey: string, min: number, max: number) => (
    <Row label={t(labelKey)} hint={t("settings-watch-stall.minutes_hint", { min, max })} wrapHint>
      <input
        type="number" inputMode="numeric" step={1} min={min} max={max}
        className={`w-24 ${settingsFieldClass}`}
        value={activeDraft[field]} disabled={activeBusy || readOnly || !activeOn}
        aria-label={t(labelKey)}
        onChange={(e) => setDraft((d) => ({ ...d, [field]: e.target.value }))}
        onBlur={(e) => saveNumber(field, e.target.value, key, min, max)}
      />
    </Row>
  );

  return (
    <Group title={label}>
      <Row anchor="watch-stall-guard" label={t("settings-watch-stall.enable")} hint={t("settings-watch-stall.hint")} wrapHint>
        <Switch
          on={activeOn === true}
          disabled={activeBusy || readOnly}
          label={t("settings-watch-stall.enable")}
          onChange={(next) => {
            if (busyRef.current || readOnly || credentialOwner() !== owner) return;
            const before = activeOn === true;
            setOn(next);
            // Roll the optimistic switch back if the hub rejects the write, so the control keeps
            // showing the effective setting instead of an unsaved state.
            void savePatch({ watch_stall_guard: next }, () => setOn(before));
          }}
        />
      </Row>
      {numberRow("maxWait", "watch_max_wait_minutes", "settings-watch-stall.max_wait", 0, 1440)}
      {numberRow("stallAfter", "watch_stall_after_minutes", "settings-watch-stall.stall_after", 0, 1440)}
      {numberRow("escalate", "watch_stall_escalate_minutes", "settings-watch-stall.escalate", 1, 120)}
    </Group>
  );
}
