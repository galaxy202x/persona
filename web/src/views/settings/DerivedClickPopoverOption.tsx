// Sub-option inside Settings › Labs › "Separate chats and work in the sidebar": controls whether a plain click on a
// conversation row also opens the derived work popover. Defaults to on (the historical behavior); turning it off keeps
// the count hint as the keyboard-accessible opener. It uses the same configuration source/controller as every Labs
// field so manager sync, optimistic pending state and conflict handling stay consistent.
import { useEffect, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { sidebarDerivedClickPopoverLabsSource } from "../../lib/labs-sidebar-derived-click-popover";
import { ConfigurationController } from "../../lib/configuration/controller";
import type { ConfigurationDocument } from "../../lib/configuration/contract";
import { useSidebarDerivedClickPopover } from "../../lib/derived-click-popover";
import { Switch } from "../../ui/atoms";
import { problemText } from "./configuration/ConfigurationForm";

export interface DerivedClickPopoverOptionProps {
  manager: string;
  inactiveInSingleColumn?: boolean;
  onSwitchToThreeColumn?: () => void;
  /** Avoid eager GET /api/v1/assistant on mount (used inside Interface Layout Workbench to preserve zero-fetch mount). */
  passiveRead?: boolean;
}

export function DerivedClickPopoverOption({
  manager,
  inactiveInSingleColumn = false,
  onSwitchToThreeColumn,
  passiveRead = false,
}: DerivedClickPopoverOptionProps) {
  const [ctl, setCtl] = useState<ConfigurationController | null>(null);
  const [passivePending, setPassivePending] = useState<boolean | undefined>(undefined);
  const [passiveError, setPassiveError] = useState<Parameters<typeof problemText>[0] | null>(null);
  const storeValue = useSidebarDerivedClickPopover(manager || undefined);

  useEffect(() => {
    if (passiveRead) {
      setCtl(null);
      return;
    }
    const controller = new ConfigurationController(sidebarDerivedClickPopoverLabsSource(manager));
    setCtl(controller);
    controller.start();
    return () => controller.dispose();
  }, [manager, passiveRead]);

  const state = useSyncExternalStore(
    (l) => ctl?.subscribe(l) ?? (() => {}),
    () => ctl?.snapshot() ?? null,
  );
  const ready = passiveRead || Boolean(ctl && state && state.phase === "ready" && state.doc);
  if (!ready && !inactiveInSingleColumn) {
    return (
      <div
        data-sidebar-derived-click-popover
        className="mt-2"
      />
    );
  }
  const fieldId = "sidebar_derived_click_popover";
  const field = !passiveRead && ready ? state!.doc!.groups[0]?.fields[0] : undefined;
  const fs = (!passiveRead && ready ? state!.fields[fieldId] : undefined) ?? {};
  const shown = passiveRead
    ? (passivePending ?? storeValue)
    : ((fs.pending as boolean | undefined) ?? (ready ? (state!.doc!.values[fieldId] as boolean | undefined) : undefined) ?? true);
  const can = passiveRead ? passivePending === undefined : (ready ? ctl!.canWrite(fieldId) : false);
  const error = passiveRead ? passiveError : (ready ? (fs.error ?? state!.formError) : null);

  const handleToggle = (on: boolean) => {
    if (!passiveRead) {
      ctl?.choose(fieldId, on);
      return;
    }
    setPassivePending(on);
    setPassiveError(null);
    const source = sidebarDerivedClickPopoverLabsSource(manager);
    void source.read()
      .then((raw) => {
        const doc = raw as ConfigurationDocument;
        return source.update({
          schema_version: doc.schema_version,
          id: doc.id,
          revision: doc.revision,
          changes: { [fieldId]: on },
        });
      })
      .catch((err) => {
        setPassiveError(err);
      })
      .finally(() => {
        setPassivePending(undefined);
      });
  };

  return (
    <div
      data-sidebar-derived-click-popover
      data-three-column-only={inactiveInSingleColumn ? "true" : undefined}
      className="mt-2 rounded-control border border-line bg-inset/40 p-3"
    >
      <div className="flex items-start gap-3">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-meta text-ink">{t("settings-labs.sidebar_derived_click_popover_title")}</span>
            {inactiveInSingleColumn ? (
              <span
                data-three-column-only-badge="true"
                className="rounded-chip border border-line bg-surface px-1.5 py-0.5 text-submeta font-medium text-ink-2"
              >
                {t("settings-ui-layout.variant_conv_three_column_only_badge")}
              </span>
            ) : null}
          </div>
          <p className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-labs.sidebar_derived_click_popover_hint")}</p>
        </div>
        {passiveRead ? (
          <div
            className="uil-filter-tabs shrink-0"
            role="group"
            aria-label={t("settings-labs.sidebar_derived_click_popover_title")}
          >
            <button
              type="button"
              className="uil-filter-tab"
              aria-pressed={shown === true}
              disabled={!can || inactiveInSingleColumn}
              onClick={() => {
                if (shown !== true) handleToggle(true);
              }}
            >
              {t("settings-v2.copy_value_on")}
            </button>
            <button
              type="button"
              className="uil-filter-tab"
              aria-pressed={shown !== true}
              disabled={!can || inactiveInSingleColumn}
              onClick={() => {
                if (shown === true) handleToggle(false);
              }}
            >
              {t("settings-v2.copy_value_off")}
            </button>
          </div>
        ) : field || inactiveInSingleColumn ? (
          <Switch
            on={shown === true}
            onChange={handleToggle}
            disabled={!can || inactiveInSingleColumn}
            label={t("settings-labs.sidebar_derived_click_popover_title")}
          />
        ) : null}
      </div>
      {inactiveInSingleColumn ? (
        <div
          data-three-column-only-note="true"
          className="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-surface px-2.5 py-1.5 text-submeta leading-snug text-ink-2"
        >
          <span>{t("settings-ui-layout.variant_conv_three_column_only_hint")}</span>
          {onSwitchToThreeColumn ? (
            <button
              type="button"
              data-switch-three-column-btn="true"
              className="shrink-0 font-medium text-accent-ink hover:underline"
              onClick={onSwitchToThreeColumn}
            >
              {t("settings-ui-layout.variant_conv_switch_three_column")}
            </button>
          ) : null}
        </div>
      ) : null}
      {error ? <p role="alert" className="mt-1.5 text-submeta leading-snug text-red">{problemText(error)}</p> : null}
    </div>
  );
}
