// Settings › Hub › Sharing links (#26515, #26752): conversation share links use this hub's own public address by
// default, and an optional separate address can be set here (applied at once, with no restart;
// server/internal/hub/sharing_site.go). When the hub is only reachable on a private network, this offers a one-click
// fix from the browser's current internet address where available or a plain address field.
import { useEffect, useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, ApiError, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { publicBrowserOrigin } from "../../sharing/model";
import type { SharingSite } from "../../sharing/types";
import { Button, toast } from "../../ui/atoms";
import { Group, Row, settingsInputClass } from "./SettingsParts";
import { SettingsChapter } from "./SettingsToc";

const SITE_ERRORS = new Set(["site_invalid", "site_private_address", "site_same_as_app", "site_conflict", "site_private_network", "site_config", "site_member_hub", "site_needs_admin"]);
const errorKey = (code: string) => `settings-hubsettings.sharing_${SITE_ERRORS.has(code) ? code : "site_failure"}`;

function isSharingSite(v: unknown): v is SharingSite {
  return Boolean(v) && typeof v === "object" && !Array.isArray(v)
    && typeof (v as SharingSite).can_edit === "boolean"
    && typeof (v as SharingSite).origin === "string";
}

export function SharingSiteSettings() {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [renderedOwner, setRenderedOwner] = useState(owner);
  const [site, setSite] = useState<SharingSite | null | undefined>(undefined);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  if (renderedOwner !== owner) {
    setRenderedOwner(owner);
    setSite(undefined);
    setValue("");
    setBusy(false);
    setError("");
  }
  const activeSite = renderedOwner === owner ? site : undefined;
  const activeValue = renderedOwner === owner ? value : "";
  const activeBusy = renderedOwner === owner ? busy : false;
  const activeError = renderedOwner === owner ? error : "";

  const mountedRef = useRef(false);
  const ownerEpochRef = useRef(0);
  const busyRef = useRef(false);
  const getCtrlRef = useRef<AbortController | null>(null);
  const id = useId();

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      ownerEpochRef.current++;
      busyRef.current = false;
      getCtrlRef.current?.abort();
      getCtrlRef.current = null;
    };
  }, []);

  useLayoutEffect(() => {
    ownerEpochRef.current++;
    busyRef.current = false;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    return () => {
      ownerEpochRef.current++;
      busyRef.current = false;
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

    api<SharingSite>("/sharing/site", { signal: ac.signal })
      .then(
        (v) => {
          if (!current()) return;
          // Only a hub that knows the route answers with its shape; anything else hides the chapter.
          const known = isSharingSite(v);
          setSite(known ? v : null);
          if (known) setValue(v.source === "settings" ? v.origin : "");
        },
        () => {
          if (current()) setSite(null);
        },
      )
      .finally(() => {
        if (getCtrlRef.current === ac) getCtrlRef.current = null;
      });
    return () => {
      ac.abort();
      if (getCtrlRef.current === ac) getCtrlRef.current = null;
    };
  }, [owner]);

  // An older hub without the route has nothing to show here, and no chapter in the table of contents.
  if (!activeSite) return null;
  const save = async (origin: string) => {
    if (busyRef.current || credentialOwner() !== owner) return;
    const started = ownerEpochRef.current;
    const targetOwner = owner;
    const current = () =>
      mountedRef.current &&
      started === ownerEpochRef.current &&
      credentialOwner() === targetOwner;

    busyRef.current = true;
    getCtrlRef.current?.abort();
    getCtrlRef.current = null;
    setBusy(true);
    setError("");
    try {
      const next = await api<SharingSite>("/sharing/site", { method: "PUT", json: { origin } });
      if (!current()) return;
      if (!isSharingSite(next)) {
        setError(t(errorKey("")));
        return;
      }
      setSite(next);
      setValue(next.source === "settings" ? next.origin : "");
      toast(t(origin ? "settings-hubsettings.sharing_saved" : next.default_origin ? "settings-hubsettings.sharing_restored_default" : "settings-hubsettings.sharing_cleared"), "ok");
    } catch (e) {
      if (!current()) return;
      const code = e instanceof ApiError && e.body && typeof e.body.code === "string" ? e.body.code : "";
      setError(t(errorKey(code)));
    } finally {
      if (started === ownerEpochRef.current && credentialOwner() === targetOwner) {
        busyRef.current = false;
        if (mountedRef.current) setBusy(false);
      }
    }
  };
  const readOnly = !activeSite.can_edit;
  const reason = activeSite.reason === "config" ? "settings-hubsettings.sharing_from_config"
    : activeSite.reason === "private_network" ? "settings-hubsettings.sharing_site_private_network"
      : activeSite.reason === "member_hub" ? "settings-hubsettings.sharing_site_member_hub"
        : activeSite.private_network && !activeSite.origin ? "settings-hubsettings.sharing_private_needs_admin"
          : "settings-hubsettings.sharing_site_needs_admin";
  const trimmed = activeValue.trim();
  const savedOrigin = activeSite.source === "settings" ? activeSite.origin : "";
  const canSave = Boolean(trimmed) && trimmed !== savedOrigin;
  const suggested = !activeSite.origin ? publicBrowserOrigin() : "";
  const hasOrigin = Boolean(activeSite.origin);
  return (
    <SettingsChapter id="hub-sharing" title={t("settings-toc.hub_sharing")}>
    <Group anchor="hub-sharing-site" footer={t(hasOrigin ? "settings-hubsettings.sharing_footer_change" : "settings-hubsettings.sharing_footer_private")}>
      {readOnly ? (
        <Row label={t("settings-hubsettings.sharing_address")} hint={t(reason)} wrapHint wrapValue stackOnNarrow>
          <span className="font-mono text-meta" data-settings-sharing-site>{activeSite.origin || t("settings-hubsettings.sharing_not_set")}</span>
        </Row>
      ) : hasOrigin ? (
        <>
          <Row
            label={t("settings-hubsettings.sharing_current_address")}
            hint={t(activeSite.source === "default" ? "settings-hubsettings.sharing_using_default" : "settings-hubsettings.sharing_using_custom")}
            wrapHint
            wrapValue
            stackOnNarrow
          >
            <span className="font-mono text-meta" data-settings-sharing-current>{activeSite.origin}</span>
          </Row>
          <form className="flex flex-col gap-2 px-4 py-3" data-settings-sharing-site onSubmit={(e) => { e.preventDefault(); if (canSave) void save(trimmed); }}>
            <label htmlFor={id} className="text-meta text-ink">{t("settings-hubsettings.sharing_separate_address")}</label>
            <p className="text-submeta text-ink-3">{t("settings-hubsettings.sharing_separate_hint")}</p>
            <div className="flex flex-wrap gap-2">
              <input id={id} className={`${settingsInputClass} min-w-0 flex-1 basis-56 font-mono`} type="url" inputMode="url" autoComplete="off" spellCheck={false}
                placeholder="https://share.example.com" value={activeValue} onChange={(e) => setValue(e.target.value)} disabled={activeBusy}
                aria-invalid={Boolean(activeError) || undefined} aria-describedby={activeError ? `${id}-error` : undefined} />
              <Button type="submit" tone="primary" className="whitespace-nowrap" disabled={!canSave || activeBusy} busy={activeBusy} testId="settings-sharing-save">{t("settings-hubsettings.sharing_save")}</Button>
              {activeSite.source === "settings" && (
                <Button type="button" className="whitespace-nowrap" onClick={() => void save("")} disabled={activeBusy} testId="settings-sharing-reset">
                  {t(activeSite.default_origin ? "settings-hubsettings.sharing_use_default" : "settings-hubsettings.sharing_clear")}
                </Button>
              )}
            </div>
            {activeError && <p id={`${id}-error`} role="alert" className="text-meta text-red">{activeError}</p>}
            {!activeError && !canSave && (
              <p className="text-submeta text-ink-3" data-settings-sharing-hint>
                {t(trimmed ? "settings-hubsettings.sharing_save_hint_unchanged" : "settings-hubsettings.sharing_save_hint_empty")}
              </p>
            )}
            {activeSite.http && !activeError && <p className="text-meta text-orange">{t("settings-hubsettings.sharing_http_note")}</p>}
          </form>
        </>
      ) : (
        <form className="flex flex-col gap-2 px-4 py-3" data-settings-sharing-site onSubmit={(e) => { e.preventDefault(); if (canSave) void save(trimmed); }}>
          <label htmlFor={id} className="text-meta text-ink">{t("settings-hubsettings.sharing_address")}</label>
          <p className="text-submeta text-ink-3">{t("settings-hubsettings.sharing_private_hint")}</p>
          {suggested && (
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-field px-3 py-2" data-settings-sharing-suggested>
              <span className="min-w-0 break-all font-mono text-meta text-ink">{suggested}</span>
              <Button type="button" tone="primary" size="sm" className="whitespace-nowrap" disabled={activeBusy} busy={activeBusy} onClick={() => void save(suggested)} testId="settings-sharing-use-current">
                {t("settings-hubsettings.sharing_use_current")}
              </Button>
            </div>
          )}
          <div className="flex flex-wrap gap-2">
            <input id={id} className={`${settingsInputClass} min-w-0 flex-1 basis-56 font-mono`} type="url" inputMode="url" autoComplete="off" spellCheck={false}
              placeholder="https://persona.example.com" value={activeValue} onChange={(e) => setValue(e.target.value)} disabled={activeBusy}
              aria-invalid={Boolean(activeError) || undefined} aria-describedby={activeError ? `${id}-error` : undefined} />
            <Button type="submit" tone="primary" className="whitespace-nowrap" disabled={!canSave || activeBusy} busy={activeBusy} testId="settings-sharing-save">{t("settings-hubsettings.sharing_save")}</Button>
          </div>
          {activeError && <p id={`${id}-error`} role="alert" className="text-meta text-red">{activeError}</p>}
          {!activeError && !canSave && (
            <p className="text-submeta text-ink-3" data-settings-sharing-hint>{t("settings-hubsettings.sharing_save_hint_private")}</p>
          )}
        </form>
      )}
    </Group>
    </SettingsChapter>
  );
}
