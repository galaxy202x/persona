// Optional per-group routing overrides for a channel (docs/extensions/channels.md). The generic settings contract has
// no array field, so this section owns its row drafts and PUTs the whole list through the channel's partial update.
import { useLayoutEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import {
  CHANNEL_GROUP_POLICIES,
  type ChannelGroupOverride,
  type ChannelGroupPolicy,
} from "../../../lib/channels";
import { Button, IconButton, cx } from "../../../ui/atoms";
import { DisclosureSection } from "../../../ui/DisclosureSection";
import { settingsFieldClass } from "../SettingsParts";

export interface GroupOverridesEditorProps {
  /** Effective overrides from the latest routing document. */
  overrides: ChannelGroupOverride[];
  /** Whether the routing fields are writable right now (manager confirmed, session writable, not blocked). */
  canWrite: boolean;
  /** Whole-list save; resolves after the hub accepted and refreshed the resource. */
  save: (overrides: ChannelGroupOverride[]) => Promise<void>;
  /** Whether a routing field from the form controller is being written. */
  formBusy?: boolean;
  /** Whether the channel resource is currently saving via the direct change path. */
  externalBusy?: boolean;
}

type DraftRow = { key: string; chatId: string; policy: ChannelGroupPolicy };

let rowSeq = 0;
function nextKey(): string {
  rowSeq += 1;
  return `override-row-${rowSeq}`;
}

function toDrafts(overrides: ChannelGroupOverride[]): DraftRow[] {
  return overrides.map((o) => ({ key: nextKey(), chatId: o.chat_id, policy: o.group_policy }));
}

const POLICY_LABEL_KEYS: Record<ChannelGroupPolicy, string> = {
  default: "group_policy_default_title",
  hybrid: "group_policy_hybrid_title",
  topic: "group_policy_topic_title",
  message: "group_policy_message_title",
  shared: "group_policy_shared_title",
};

export function GroupOverridesEditor({ overrides, canWrite, save, formBusy, externalBusy }: GroupOverridesEditorProps) {
  const [rows, setRows] = useState<DraftRow[]>(() => toDrafts(overrides));
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const mountedRef = useRef(true);
  const scopeEpochRef = useRef(0);
  const savingRef = useRef(false);

  useLayoutEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      scopeEpochRef.current += 1;
      savingRef.current = false;
    };
  }, []);

  // The hub's canonical list arrives after a save or a remote refresh; resync only when it actually changed.
  const remoteKey = overrides.map((o) => `${o.chat_id}\u0000${o.group_policy}`).sort().join("\n");
  useLayoutEffect(() => {
    scopeEpochRef.current += 1;
    savingRef.current = false;
    setRows(toDrafts(overrides));
    setError(null);
    setSaving(false);
    return () => {
      scopeEpochRef.current += 1;
      savingRef.current = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [remoteKey]);

  const busy = saving || !!formBusy || !!externalBusy;
  const addRow = () => {
    if (busy || savingRef.current || !canWrite) return;
    setError(null);
    setRows((rs) => [...rs, { key: nextKey(), chatId: "", policy: "hybrid" }]);
  };
  const removeRow = (key: string) => {
    if (busy || savingRef.current || !canWrite) return;
    setRows((rs) => rs.filter((r) => r.key !== key));
  };
  const updateRow = (key: string, patch: Partial<DraftRow>) => {
    if (busy || savingRef.current || !canWrite) return;
    setError(null);
    setRows((rs) => rs.map((r) => (r.key === key ? { ...r, ...patch } : r)));
  };

  const trimmed = rows
    .map((r) => ({ chat_id: r.chatId.trim(), group_policy: r.policy }))
    .filter((r) => r.chat_id.length > 0);
  const chatIds = new Set<string>();
  let duplicate: string | null = null;
  for (const r of trimmed) {
    if (chatIds.has(r.chat_id)) {
      duplicate = r.chat_id;
      break;
    }
    chatIds.add(r.chat_id);
  }
  const dirty = remoteKey !== trimmed.map((r) => `${r.chat_id}\u0000${r.group_policy}`).sort().join("\n");
  const invalid = duplicate !== null || trimmed.some((r) => r.chat_id.length > 256);

  const onSave = async () => {
    if (busy || savingRef.current || !canWrite || !mountedRef.current) return;
    if (duplicate !== null) {
      setError(t("settings-integrations.group_override_duplicate", { chat: duplicate }));
      return;
    }
    if (trimmed.some((r) => r.chat_id.length > 256)) {
      setError(t("settings-integrations.group_override_chat_too_long"));
      return;
    }
    const epoch = scopeEpochRef.current;
    savingRef.current = true;
    setSaving(true);
    setError(null);
    try {
      await save(trimmed);
    } catch {
      // The shared resource surfaces the failure as a form/conflict notice; keep drafts for retry.
      if (mountedRef.current && scopeEpochRef.current === epoch) {
        setError(t("settings-integrations.group_override_save_failed"));
      }
    } finally {
      if (scopeEpochRef.current === epoch) {
        savingRef.current = false;
        if (mountedRef.current) setSaving(false);
      }
    }
  };

  return (
    <DisclosureSection
      className="px-4"
      testId="channel-group-overrides"
      headerTestId="channel-group-overrides-header"
      defaultOpen={overrides.length > 0}
      header={
        <span className="flex min-w-0 flex-1 items-center gap-2">
          <span className="text-meta font-medium text-ink">
            {t("settings-integrations.group_overrides_title")}
          </span>
          {overrides.length > 0 && (
            <span className="rounded-full bg-inset px-2 py-0.5 text-submeta text-ink-3">
              {t("settings-integrations.group_overrides_count", { count: overrides.length })}
            </span>
          )}
        </span>
      }
    >
      <div className="pb-3 pt-1">
        <p className="text-submeta leading-snug text-ink-3">
          {t("settings-integrations.group_overrides_description")}
        </p>
        <div className="mt-2.5 flex flex-col gap-2" data-group-override-rows>
          {rows.length === 0 && (
            <p className="text-submeta text-ink-3">{t("settings-integrations.group_overrides_empty")}</p>
          )}
          {rows.map((row, index) => (
            <div key={row.key} className="flex flex-wrap items-center gap-2" data-group-override-row={index}>
              <input
                type="text"
                value={row.chatId}
                disabled={!canWrite || busy}
                maxLength={256}
                aria-label={t("settings-integrations.group_override_chat_label")}
                placeholder={t("settings-integrations.group_override_chat_placeholder")}
                onChange={(e) => updateRow(row.key, { chatId: e.target.value })}
                className={cx(settingsFieldClass, "min-w-0 flex-1")}
              />
              <select
                value={row.policy}
                disabled={!canWrite || busy}
                aria-label={t("settings-integrations.group_override_policy_label")}
                onChange={(e) => updateRow(row.key, { policy: e.target.value as ChannelGroupPolicy })}
                className={settingsFieldClass}
              >
                {CHANNEL_GROUP_POLICIES.map((p) => (
                  <option key={p} value={p}>{t(`settings-integrations.${POLICY_LABEL_KEYS[p]}`)}</option>
                ))}
              </select>
              <IconButton
                icon="minus"
                label={t("settings-integrations.group_override_remove")}
                disabled={!canWrite || busy}
                onClick={() => removeRow(row.key)}
              />
            </div>
          ))}
        </div>
        <div className="mt-2.5 flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            tone="secondary"
            icon="plus"
            disabled={!canWrite || busy}
            onClick={addRow}
          >
            {t("settings-integrations.group_override_add")}
          </Button>
          <Button
            size="sm"
            tone="primary"
            disabled={!canWrite || busy || !dirty || invalid}
            busy={saving}
            onClick={() => void onSave()}
          >
            {t("settings-integrations.group_override_save")}
          </Button>
          {error && <span role="alert" className={cx("text-submeta text-red")}>{error}</span>}
        </div>
      </div>
    </DisclosureSection>
  );
}
