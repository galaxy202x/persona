import { useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import {
  clearRoleIconOverride,
  encodeRoleIconFile,
  resetAllRoleIconOverrides,
  ROLE_ICON_SLOTS,
  setRoleIconOverride,
  useRoleIconOverrides,
  type RoleIconOverrideError,
  type RoleIconSlot,
} from "../../lib/role-icons";
import { Button } from "../../ui/atoms";
import { RpgRoleIcon, rpgRoleLabel } from "../../ui/RoleIconImage";

const ACCEPT_IMAGES = "image/png,image/webp,image/jpeg,image/gif,image/svg+xml";

function errorMessage(reason: RoleIconOverrideError): string {
  switch (reason) {
    case "invalid_format":
      return t("settings-labs.rpg_role_custom_error_format");
    case "too_large":
      return t("settings-labs.rpg_role_custom_error_size");
    case "storage_error":
      return t("settings-labs.rpg_role_custom_error_storage");
    default:
      return t("settings-labs.rpg_role_custom_error_decode");
  }
}

export default function RoleIconOverridesPanel() {
  const overrides = useRoleIconOverrides();
  const [error, setError] = useState<string | null>(null);
  const [busySlot, setBusySlot] = useState<RoleIconSlot | null>(null);
  const inputs = useRef<Partial<Record<RoleIconSlot, HTMLInputElement | null>>>({});
  const mountedRef = useRef(true);
  const opSeqRef = useRef(0);
  const busySlotRef = useRef<RoleIconSlot | null>(null);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      opSeqRef.current += 1;
      busySlotRef.current = null;
    };
  }, []);

  const customCount = ROLE_ICON_SLOTS.filter((slot) => Boolean(overrides[slot])).length;

  const onFileSelected = async (slot: RoleIconSlot, file: File | undefined) => {
    if (!file || !mountedRef.current || busySlotRef.current !== null) return;
    const seq = ++opSeqRef.current;
    busySlotRef.current = slot;
    setError(null);
    setBusySlot(slot);
    try {
      const encoded = await encodeRoleIconFile(file);
      if (!mountedRef.current || opSeqRef.current !== seq) return;
      if (!encoded.ok) {
        setError(errorMessage(encoded.reason));
        return;
      }
      const saved = setRoleIconOverride(slot, encoded.dataUrl);
      if (!saved.ok) {
        setError(errorMessage(saved.reason));
      }
    } finally {
      if (opSeqRef.current === seq) {
        busySlotRef.current = null;
        if (mountedRef.current) setBusySlot(null);
      }
    }
  };

  const resetAll = () => {
    opSeqRef.current += 1;
    busySlotRef.current = null;
    setBusySlot(null);
    setError(null);
    resetAllRoleIconOverrides();
  };

  const resetSlot = (slot: RoleIconSlot) => {
    if (busySlotRef.current === slot) {
      opSeqRef.current += 1;
      busySlotRef.current = null;
      setBusySlot(null);
    }
    setError(null);
    clearRoleIconOverride(slot);
  };

  return (
    <div data-role-icon-overrides className="mt-3 rounded-control border border-line bg-inset/60 p-3">
      <div className="flex items-center justify-between gap-2">
        <div className="min-w-0">
          <div className="text-meta font-medium text-ink">{t("settings-labs.rpg_role_custom_title")}</div>
          <p className="mt-0.5 text-submeta text-ink-3">{t("settings-labs.rpg_role_custom_hint")}</p>
        </div>
        {customCount > 0 && (
          <Button
            tone="quiet"
            size="sm"
            data-role-icon-reset-all
            onClick={resetAll}
          >
            {t("settings-labs.rpg_role_custom_reset_all")}
          </Button>
        )}
      </div>
      {error && (
        <p role="alert" className="mt-2 text-submeta text-red">
          {error}
        </p>
      )}
      <ul className="mt-2.5 divide-y divide-line/70">
        {ROLE_ICON_SLOTS.map((slot) => {
          const isCustom = Boolean(overrides[slot]);
          const label = rpgRoleLabel(slot);
          return (
            <li key={slot} data-role-icon-slot-row={slot} className="flex items-center gap-2.5 py-2 first:pt-0 last:pb-0">
              <RpgRoleIcon role={slot} size={28} />
              <div className="min-w-0 flex-1">
                <div className="truncate text-meta text-ink">{label}</div>
                <div className="text-submeta text-ink-3">
                  {isCustom ? t("settings-labs.rpg_role_custom_status_custom") : t("settings-labs.rpg_role_custom_status_default")}
                </div>
              </div>
              <input
                ref={(el) => { inputs.current[slot] = el; }}
                type="file"
                accept={ACCEPT_IMAGES}
                aria-label={t("settings-labs.rpg_role_custom_upload_aria", { role: label })}
                data-role-icon-input={slot}
                className="sr-only"
                onChange={(e) => {
                  const file = e.currentTarget.files?.[0];
                  e.currentTarget.value = "";
                  void onFileSelected(slot, file);
                }}
              />
              <Button
                tone="secondary"
                size="sm"
                busy={busySlot === slot}
                disabled={busySlot !== null}
                data-role-icon-upload={slot}
                onClick={() => inputs.current[slot]?.click()}
              >
                {t("settings-labs.rpg_role_custom_replace")}
              </Button>
              {isCustom && (
                <Button
                  tone="quiet"
                  size="sm"
                  data-role-icon-reset={slot}
                  onClick={() => resetSlot(slot)}
                >
                  {t("settings-labs.rpg_role_custom_reset")}
                </Button>
              )}
            </li>
          );
        })}
      </ul>
    </div>
  );
}
