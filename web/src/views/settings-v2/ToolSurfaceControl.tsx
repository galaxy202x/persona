import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { chosenManager } from "../../lib/manager-choice";
import { Button, Dialog, Switch } from "../../ui/atoms";
import { Row, RowFailed, SettingsHint } from "../settings/SettingsParts";
import {
  getToolSurface,
  isUnsupportedCapabilityError,
  putToolSurface,
  type ToolSurfaceConfig,
  type ToolSurfaceMode,
} from "./capabilities-api";

export function ToolSurfaceControl({ manager, onChanged }: { manager: string; onChanged: () => void }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([manager, owner]);
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [config, setConfig] = useState<ToolSurfaceConfig | null>(null);
  const [error, setError] = useState("");
  const [saveError, setSaveError] = useState("");
  const [reload, setReload] = useState(0);
  const [pending, setPending] = useState<ToolSurfaceMode | null>(null);
  const [saving, setSaving] = useState(false);
  const hint = useId();
  const confirmation = useId();

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setConfig(null);
    setError("");
    setSaveError("");
    setPending(null);
    setSaving(false);
  }
  const activeConfig = renderedScope === scopeKey ? config : null;
  const activeError = renderedScope === scopeKey ? error : "";
  const activeSaveError = renderedScope === scopeKey ? saveError : "";
  const activePending = renderedScope === scopeKey ? pending : null;
  const activeSaving = renderedScope === scopeKey ? saving : false;

  const mountedRef = useRef(false);
  const prevScopeRef = useRef(scopeKey);
  const scopeEpochRef = useRef(0);
  const busyRef = useRef(false);
  const readCtrlRef = useRef<AbortController | null>(null);
  const onChangedRef = useRef(onChanged);
  useLayoutEffect(() => {
    onChangedRef.current = onChanged;
  });

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    if (prevScopeRef.current !== scopeKey) {
      prevScopeRef.current = scopeKey;
      scopeEpochRef.current++;
      busyRef.current = false;
      readCtrlRef.current?.abort();
      readCtrlRef.current = null;
    }
  }, [scopeKey]);

  useEffect(() => {
    const readEpoch = scopeEpochRef.current;
    const readOwner = owner;
    const controller = new AbortController();
    readCtrlRef.current?.abort();
    readCtrlRef.current = controller;
    setError("");
    const isCurrent = () =>
      mountedRef.current
      && !controller.signal.aborted
      && scopeEpochRef.current === readEpoch
      && credentialOwner() === readOwner;
    getToolSurface(manager, controller.signal).then(
      (value) => {
        if (isCurrent()) setConfig(value);
      },
      (failure) => {
        if (!isCurrent() || isAbort(failure)) return;
        if (isUnsupportedCapabilityError(failure) || (failure instanceof ApiError && failure.status === 403)) {
          setConfig(null);
          return;
        }
        setError(errorText(failure));
      },
    );
    return () => {
      controller.abort();
      if (readCtrlRef.current === controller) readCtrlRef.current = null;
    };
  }, [manager, owner, reload]);

  if (activeError) return <RowFailed text={activeError} retry={t("settings-skills.retry")} onRetry={() => setReload((n) => n + 1)} />;
  if (!activeConfig || !isMode(activeConfig.configured_mode) || !isMode(activeConfig.effective_mode)) return null;
  const locked = Boolean(activeConfig.file_mode) || activeConfig.source === "manager_file";
  const scope = t(activeConfig.includes_directions ? "settings-v2.cap_surface_scope_directions" : "settings-v2.cap_surface_scope_main");
  const apply = async () => {
    const saveOwner = credentialOwner();
    if (!activePending || busyRef.current || activeSaving || locked || saveOwner !== owner) return;
    const saveEpoch = scopeEpochRef.current;
    const saveManager = manager;
    const saveChosen = chosenManager();
    const targetMode = activePending;
    const expectedMode = activeConfig.configured_mode;
    busyRef.current = true;
    readCtrlRef.current?.abort();
    readCtrlRef.current = null;
    const sameScope = () =>
      scopeEpochRef.current === saveEpoch
      && credentialOwner() === saveOwner
      && chosenManager() === saveChosen;
    const stillMountedInScope = () => mountedRef.current && sameScope();
    setSaving(true);
    setSaveError("");
    try {
      const value = await putToolSurface(saveManager, targetMode, expectedMode);
      if (!sameScope()) return;
      if (mountedRef.current) setConfig(value);
      onChangedRef.current();
    } catch (failure) {
      if (!sameScope()) return;
      if (failure instanceof ApiError && failure.status === 409) {
        if (mountedRef.current) {
          setConfig(null);
          setReload((n) => n + 1);
          setSaveError(t("settings-v2.cap_surface_conflict"));
        }
        onChangedRef.current();
      } else if (mountedRef.current) {
        setSaveError(t("settings-v2.cap_surface_save_failed", { error: errorText(failure) }));
      }
    } finally {
      if (scopeEpochRef.current === saveEpoch && credentialOwner() === saveOwner) {
        busyRef.current = false;
      }
      if (stillMountedInScope()) {
        setSaving(false);
        setPending(null);
      }
    }
  };
  const close = () => { if (!activeSaving && !busyRef.current) setPending(null); };
  return (
    <>
      <Row
        anchor="main-tool-surface"
        label={t("settings-v2.cap_surface_title")}
        hint={
          <>
            {scope}{" "}
            {t("settings-v2.cap_surface_active", { mode: modeLabel(activeConfig.effective_mode) })}
            {" "}
            {activeConfig.source === "load_all_tools" ? t("settings-v2.cap_surface_paused") : t("settings-v2.cap_surface_hint")}
            {locked && <> {t("settings-v2.cap_surface_file")}</>}
          </>
        }
        hintId={hint}
        wrapHint
        wrapLabel
      >
        <Switch
          label={t("settings-v2.cap_surface_title")}
          describedBy={hint}
          on={(activeConfig.file_mode ?? activeConfig.configured_mode) === "compact"}
          disabled={locked || activeSaving}
          onChange={(on) => {
            setSaveError("");
            setPending(on ? "compact" : "legacy");
          }}
        />
      </Row>
      {activeSaveError && <SettingsHint alert>{activeSaveError}</SettingsHint>}
      <Dialog
        open={activePending !== null}
        onClose={close}
        title={t("settings-v2.cap_surface_confirm_title")}
        describedBy={confirmation}
        footer={
          <div className="flex flex-wrap justify-end gap-2">
            <Button tone="quiet" disabled={activeSaving} onClick={close}>{t("common.cancel")}</Button>
            <Button tone="primary" busy={activeSaving} disabled={activeSaving} testId="cap-surface-confirm" onClick={() => void apply()}>
              {t("settings-v2.cap_surface_confirm_action")}
            </Button>
          </div>
        }
      >
        <p id={confirmation} className="text-meta leading-relaxed text-ink-2">
          {scope}{" "}
          {t(activePending === "compact" ? "settings-v2.cap_surface_confirm_compact" : "settings-v2.cap_surface_confirm_legacy")}
        </p>
      </Dialog>
    </>
  );
}

function isMode(value: unknown): value is ToolSurfaceMode {
  return value === "legacy" || value === "compact";
}

function modeLabel(mode: ToolSurfaceMode): string {
  return t(mode === "compact" ? "settings-v2.cap_surface_compact" : "settings-v2.cap_surface_legacy");
}
