import { useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { Button } from "../../ui/atoms";
import { Group, Row } from "../../views/settings/SettingsParts";
import {
  isExternalSourcesUnsupported,
  normalizeExternalBindingSummary,
  type ExternalRef,
} from "./api";
import { ChannelDefaultsDialog, type ChannelChoice } from "./ChannelDefaultsDialog";
import { ConnectedWorkGroup, useExternalBindingSummary } from "./ConnectedWorkGroup";
import { channelInput, PROVIDERS, refKey } from "./draft";
import { externalRefLabel, providerLabel } from "./ReferenceFields";

export interface ExternalSourceSettingsProps {
  manager: string;
  provider?: string;
  channel?: string;
  /** Known account IDs and their visible names, when the integration already lists them. */
  accounts?: { channel: string; name: string }[];
  /** Host-provided wording where the blocks appear without their usual page context (an extension's details). */
  copy?: ExternalSourceSettingsCopy;
}

export interface ExternalSourceSettingsCopy {
  channelDefaultsTitle?: string;
  channelHint?: string;
  flowsTitle?: string;
  flowsHint?: string;
  /** An empty list is not useful where the block is secondary: leave it out until something is connected. */
  hideEmptyFlows?: boolean;
}

export function channelChoices(provider: string | undefined, accounts: ExternalSourceSettingsProps["accounts"], refs: ExternalRef[]) {
  const choices = new Map<string, ChannelChoice>();
  function add(ref: ExternalRef | null, label?: string) {
    if (ref && !choices.has(refKey(ref))) {
      choices.set(refKey(ref), { ref, label: label || externalRefLabel(ref) });
    }
  }
  for (const account of accounts ?? []) if (provider) add(channelInput(provider, account.channel), account.name);
  for (const name of provider ? [provider] : PROVIDERS) add(channelInput(name, ""));
  for (const ref of refs) add(channelInput(ref.provider, ref.channel ?? ""));
  return [...choices.values()];
}

export function ExternalSourceSettings({ manager, provider, channel, accounts, copy }: ExternalSourceSettingsProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([owner, manager, provider ?? "", channel ?? ""]);
  const [editingScope, setEditingScope] = useState<string | null>(null);
  const editing = editingScope === scopeKey;
  useEffect(() => {
    setEditingScope((cur) => (cur === scopeKey ? cur : null));
  }, [scopeKey]);

  const summary = useExternalBindingSummary(manager, provider, channel);
  const { bindings } = useMemo(() => normalizeExternalBindingSummary(summary.data), [summary.data]);
  if (isExternalSourcesUnsupported(summary.error)) return null;

  const showChannelDefaults = !summary.loading;

  return (
    <div data-external-source-settings>
      {showChannelDefaults && (
        <Group title={copy?.channelDefaultsTitle ?? t("external-sources.channel_defaults")} footer={copy?.channelHint ?? t("external-sources.channel_hint")}>
          {provider
            ? <Row label={providerLabel(provider)} wrapHint>
                <Button tone="quiet" className="min-h-11" icon="pencil" onClick={() => setEditingScope(credentialOwner() === owner ? scopeKey : null)}>{t("external-sources.edit_defaults")}</Button>
              </Row>
            : <div className="px-4 py-2">
                <Button tone="quiet" className="min-h-11" icon="pencil" onClick={() => setEditingScope(credentialOwner() === owner ? scopeKey : null)}>{t("external-sources.edit_defaults")}</Button>
              </div>}
        </Group>
      )}
      <ConnectedWorkGroup
        manager={manager}
        provider={provider}
        channel={channel}
        summary={summary}
        title={copy?.flowsTitle}
        footer={copy?.flowsHint}
        hideEmpty={copy?.hideEmptyFlows}
      />
      {editing && (
        <ChannelDefaultsDialog
          key={scopeKey}
          manager={manager}
          provider={provider}
          channel={channel}
          channels={channelChoices(provider, accounts, bindings.map((binding) => binding.external_ref))}
          onClose={() => setEditingScope(null)}
        />
      )}
    </div>
  );
}
