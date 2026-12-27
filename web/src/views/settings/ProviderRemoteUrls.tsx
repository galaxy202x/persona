// Settings › Model providers › Connect › "Addresses for other computers" (models_launchers_baseurl.go):
// edits `remote_base_url` and `machine_base_urls` with progressive disclosure. When the main Base URL points at this
// computer alone (127.0.0.1 / localhost / ::1) and no cross-computer address is configured yet, it opens automatically
// with plain-language guidance; otherwise it stays folded unless overrides are already configured.
import { t } from "../../i18n";
import {
  hasConfiguredRemoteBaseUrls,
  machineBaseUrlProblems,
  needsLoopbackRemoteHint,
  remoteBaseUrlProblem,
  type MachineBaseUrlRow,
  type ProviderForm,
} from "../../lib/providers";
import type { Machine } from "../../lib/types";
import { Button, cx, IconButton } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Disclosure, INPUT, ringed, TextField } from "./ProviderFields";

export function ProviderRemoteUrls({
  f,
  setF,
  machines,
  savedMachineUrlIds,
  open,
  onToggle,
  tried,
}: {
  f: ProviderForm;
  setF: React.Dispatch<React.SetStateAction<ProviderForm>>;
  machines: Pick<Machine, "id" | "name" | "online" | "trust">[];
  savedMachineUrlIds: ReadonlySet<string>;
  open: boolean;
  onToggle: () => void;
  tried: boolean;
}) {
  const showLoopbackHint = needsLoopbackRemoteHint(f);
  const configured = hasConfiguredRemoteBaseUrls(f);
  const remoteError = remoteBaseUrlProblem(f.remote_base_url) || undefined;
  const rowProblems = machineBaseUrlProblems(f.machine_base_urls, savedMachineUrlIds);
  const confirmedMachines = machines.filter((m) => m.trust !== "pending");
  const knownIds = new Set(machines.map((m) => m.id));

  const updateRow = (index: number, patch: Partial<MachineBaseUrlRow>) =>
    setF((x) => ({
      ...x,
      machine_base_urls: x.machine_base_urls.map((row, i) => (i === index ? { ...row, ...patch } : row)),
    }));

  const removeRow = (index: number) =>
    setF((x) => ({
      ...x,
      machine_base_urls: x.machine_base_urls.filter((_, i) => i !== index),
    }));

  const addRow = () =>
    setF((x) => {
      const used = new Set(x.machine_base_urls.map((r) => r.machine_id.trim()).filter(Boolean));
      const nextMachine = confirmedMachines.find((m) => !used.has(m.id))?.id ?? "";
      return {
        ...x,
        machine_base_urls: [...x.machine_base_urls, { machine_id: nextMachine, url: "" }],
      };
    });

  const machineLabel = (m: Pick<Machine, "id" | "name" | "online">) =>
    m.online ? m.name || m.id : t("settings-providerwizard.machine_url_offline", { computer: m.name || m.id });

  return (
    <div className="flex flex-col gap-2">
      {showLoopbackHint && (
        <div role="status" data-testid="loopback-base-url-hint" className="flex items-start gap-2.5 rounded-card bg-orange-tint p-3 text-submeta leading-relaxed text-ink">
          <Icon name="warning" size={14} stroke={2.2} className="mt-0.5 shrink-0 text-orange" />
          <span className="min-w-0 flex-1 break-words">{t("settings-providerwizard.remote_url_loopback_hint")}</span>
        </div>
      )}
      <Disclosure
        title={t("settings-providerwizard.remote_urls_title")}
        open={open}
        onToggle={onToggle}
        badge={open ? undefined : configured ? t("settings-providerwizard.remote_urls_configured") : t("settings-providerwizard.remote_urls_optional")}
      >
        <TextField
          field="remote_base_url"
          label={t("settings-providerwizard.remote_base_url")}
          value={f.remote_base_url}
          onChange={(v) => setF((x) => ({ ...x, remote_base_url: v }))}
          mono
          inputMode="url"
          placeholder="https://…"
          error={remoteError}
          hint={t("settings-providerwizard.remote_base_url_hint")}
        />
        <div className="flex min-w-0 flex-col gap-2" data-provider-field="machine_base_urls">
          <div>
            <span className="block text-label font-medium text-ink-2">{t("settings-providerwizard.machine_base_urls")}</span>
            <span className="mt-0.5 block text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.machine_base_urls_hint")}</span>
          </div>
          {f.machine_base_urls.length > 0 && (
            <div className="flex flex-col gap-2">
              {f.machine_base_urls.map((row, index) => {
                const problem = rowProblems[index] ?? { machine: "", url: "" };
                const id = row.machine_id.trim();
                const isUnknown = !!id && !knownIds.has(id);
                const isPendingSelected = !!id && machines.some((m) => m.id === id && m.trust === "pending");
                const showMachineErr = !!problem.machine && (tried || !!row.url.trim() || !!id);
                const showUrlErr = !!problem.url && (tried || !!row.url.trim());
                const errText = (showMachineErr && problem.machine) || (showUrlErr && problem.url) || "";
                const clearedSaved = !errText && !!id && !row.url.trim() && savedMachineUrlIds.has(id);
                const options = [
                  ...confirmedMachines,
                  ...(isPendingSelected ? machines.filter((m) => m.id === id) : []),
                ];
                return (
                  <div key={index} data-testid="machine-base-url-row" className="flex flex-col gap-1.5 rounded-card bg-surface p-3 shadow-btn">
                    <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
                      <select
                        value={row.machine_id}
                        aria-label={t("settings-providerwizard.machine_url_computer")}
                        aria-invalid={showMachineErr ? true : undefined}
                        onChange={(e) => updateRow(index, { machine_id: e.target.value })}
                        className={cx(ringed(INPUT, showMachineErr ? problem.machine : undefined), "min-w-0 sm:w-auto")}
                      >
                        <option value="">{t("settings-providerwizard.machine_url_select")}</option>
                        {isUnknown && (
                          <option value={row.machine_id}>{t("settings-providerwizard.machine_url_unknown", { id })}</option>
                        )}
                        {options.map((m) => (
                          <option key={m.id} value={m.id}>
                            {machineLabel(m)}
                          </option>
                        ))}
                      </select>
                      <div className="flex min-w-0 flex-1 items-center gap-2">
                        <input
                          value={row.url}
                          aria-label={t("settings-providerwizard.machine_url_address")}
                          aria-invalid={showUrlErr ? true : undefined}
                          onChange={(e) => updateRow(index, { url: e.target.value })}
                          placeholder="https://…"
                          inputMode="url"
                          autoComplete="off"
                          spellCheck={false}
                          className={cx(ringed(INPUT, showUrlErr ? problem.url : undefined), "min-w-0 flex-1 font-mono")}
                        />
                        <IconButton
                          icon="x"
                          label={t("settings-providerwizard.machine_url_remove")}
                          size={32}
                          iconSize={12}
                          onClick={() => removeRow(index)}
                        />
                      </div>
                    </div>
                    {errText ? (
                      <p role="alert" className="text-submeta leading-relaxed text-red">
                        {errText}
                      </p>
                    ) : clearedSaved ? (
                      <p className="text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.machine_url_cleared")}</p>
                    ) : null}
                  </div>
                );
              })}
            </div>
          )}
          {confirmedMachines.length > 0 ? (
            <Button tone="secondary" icon="plus" className="self-start" onClick={addRow}>
              {t("settings-providerwizard.machine_url_add")}
            </Button>
          ) : (
            <p className="text-submeta leading-relaxed text-ink-3">{t("settings-providerwizard.machine_url_no_computers")}</p>
          )}
        </div>
      </Disclosure>
    </div>
  );
}
