// Settings v2 polished Models page (Refs #23508):
// Reuses native ModelsSettings + Models (preserving sub-view switching, purpose/translation jumps,
// and ProviderWizard/ProviderImport lazy boundaries) with unified 13.5px L2 headings, compact
// captions, and a consolidated Context Compaction card when the assistant profile exposes it.
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import {
  beginCompactionSave,
  clearCompactionDraft,
  clearCompactionWriteRefused,
  extractConfirmedCompactionFields,
  finishCompactionSave,
  isCompactionSaveInFlight,
  isCompactionWriteRefused,
  readCompactionDraft,
  subscribeCompactionConfirmed,
  subscribeCompactionDrafts,
  writeCompactionDraft,
  type CompactionSaveLease,
} from "../../lib/settings/compaction-drafts";
import { useCompactionSingleEditorLab } from "../../lib/settings/compaction-single-editor-lab";
import { useStore } from "../../lib/store";
import { Models } from "../settings/ModelProviders";
import { AutoCompactSettings, type AutoCompactDraftStore, type AutoCompactProfile } from "../settings/AutoCompactSettings";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import type { OpenIntegrationHandler } from "../settings/extension-detail-jump";
import type { ModelsPage } from "../settings/models-pages";
import { ModelsSettings } from "../settings/ModelsSettings";
import { AGENT_KINDS, type AgentTab } from "../settings/nav";
import { Group } from "../settings/SettingsParts";
import type { V2CategoryId } from "./registry";

export interface ModelsPageV2Props {
  requested: ModelsPage;
  manager?: string;
  linkedManager?: string;
  purpose: string | null;
  onNavigate: (cat: V2CategoryId, opts?: { sub?: string | null; view?: ModelsPage; anchor?: string }) => void;
  onOpenIntegration?: OpenIntegrationHandler;
  onAssistantProfile?: (manager: string, profile: Record<string, unknown>) => void;
}

type AssistantCompactionState = AutoCompactProfile & { manager?: string; writable?: boolean; read_only?: boolean };

function hasCompactionFields(info: AssistantCompactionState | null): info is AssistantCompactionState {
  if (!info) return false;
  return (
    typeof info.main_compact_window === "number" ||
    typeof info.idle_auto_compact === "boolean" ||
    typeof info.agy_idle_auto_compact === "boolean" ||
    typeof info.idle_release_minutes === "number"
  );
}

export function ModelsPageV2({
  requested,
  manager,
  linkedManager,
  purpose,
  onNavigate,
  onOpenIntegration,
  onAssistantProfile,
}: ModelsPageV2Props) {
  const compactionSingleEditor = useCompactionSingleEditorLab();
  return (
    <div className="sv2-models-page" data-sv2-models-page="">
      <ModelsSettings
        requested={requested}
        onPage={(view) => onNavigate("models", { view })}
        manager={linkedManager ?? manager}
        providers={<Models />}
        purpose={purpose}
        onPurpose={(id) => onNavigate("models", id ? { sub: id } : { view: "uses" })}
        onProviders={() => onNavigate("models", { view: "connections", anchor: "settings-providers" })}
        onOpenIntegration={onOpenIntegration}
        onJump={(target) => {
          if (target === "providers") {
            onNavigate("models", { view: "connections", anchor: "settings-providers" });
          } else if (target.startsWith("purpose:")) {
            onNavigate("models", { sub: target.slice("purpose:".length) });
          } else if (target.startsWith("agent:")) {
            const ag = target.slice("agent:".length);
            if ((AGENT_KINDS as readonly string[]).includes(ag)) {
              onNavigate("agents", { anchor: `settings-${ag as AgentTab}` });
            }
          }
        }}
      />
      {!compactionSingleEditor && (
        <ModelsAutoCompactBlock manager={linkedManager} onAssistantProfile={onAssistantProfile} />
      )}
    </div>
  );
}

function ModelsAutoCompactBlock({
  manager,
  onAssistantProfile,
}: {
  manager?: string;
  onAssistantProfile?: (manager: string, profile: Record<string, unknown>) => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <ModelsAutoCompactInner
          key={`${target}:${owner}`}
          manager={target}
          owner={owner}
          onAssistantProfile={onAssistantProfile}
        />
      )}
    </ConfigurationManager>
  );
}

function ModelsAutoCompactInner({
  manager,
  owner,
  onAssistantProfile,
}: {
  manager: string;
  owner: string;
  onAssistantProfile?: (manager: string, profile: Record<string, unknown>) => void;
}) {
  const readOnlySession = useStore((s) => s.readOnlySession);
  const [info, setInfo] = useState<AssistantCompactionState | null>(null);
  const [recoveredDraft, setRecoveredDraft] = useState(false);
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    return subscribeCompactionConfirmed(manager, (confirmed) => {
      if (!mountedRef.current || owner !== credentialOwner()) return;
      setInfo((cur) => (cur ? { ...cur, ...confirmed } : cur));
    });
  }, [manager, owner]);

  useEffect(() => {
    let dead = false;
    setInfo(null);
    setRecoveredDraft(false);
    api<AssistantCompactionState>("/assistant", { headers: { [MANAGER_HEADER]: manager } })
      .then((res) => {
        if (!dead && res && typeof res === "object") setInfo(res);
      })
      .catch(() => {
        if (!dead) setInfo(null);
      });
    return () => {
      dead = true;
    };
  }, [manager]);

  useEffect(() => {
    if (!info || info.manager !== manager || owner !== credentialOwner()) return;
    if (info.writable === true || info.read_only === false) {
      clearCompactionWriteRefused(manager);
    }
    onAssistantProfile?.(manager, info as unknown as Record<string, unknown>);
  }, [info, manager, owner, onAssistantProfile]);

  const draftStore = useMemo<AutoCompactDraftStore>(() => ({
    read: () => readCompactionDraft(manager)?.draft ?? null,
    write: (draft) => writeCompactionDraft(manager, draft, "models"),
    clear: () => clearCompactionDraft(manager),
    subscribe: subscribeCompactionDrafts,
    isWriteRefused: () => isCompactionWriteRefused(manager),
    isSaveInFlight: () => isCompactionSaveInFlight(manager),
    beginSave: (fields) => beginCompactionSave(manager, fields, "models"),
    finishSave: (lease, outcome) => finishCompactionSave(lease as CompactionSaveLease, outcome).remaining,
  }), [manager]);

  if (!hasCompactionFields(info)) return null;

  const saveAutoCompact = async (patch: AutoCompactProfile): Promise<AutoCompactProfile> => {
    const saved = await api<AssistantCompactionState>("/assistant", {
      method: "PUT",
      json: patch,
      headers: { [MANAGER_HEADER]: manager },
    });
    if (!saved || typeof saved !== "object" || Array.isArray(saved)) {
      return saved as unknown as AutoCompactProfile;
    }
    if (saved.manager !== manager) {
      throw new Error(t("settings-autocompact.wrong_assistant"));
    }
    const confirmed = extractConfirmedCompactionFields(patch, saved);
    if (mountedRef.current && owner === credentialOwner() && Object.keys(confirmed).length > 0) {
      setInfo((cur) => (cur ? { ...cur, ...confirmed } : saved));
    }
    return saved;
  };

  return (
    <div className="sv2-models-compaction" data-sv2-models-compaction="">
      <Group title={t("settings-v2.section_context_compaction")} anchor="auto-compaction" collapsible reveal={recoveredDraft}>
        <div className="sv2-flat-groups" data-sv2-flat-groups="">
          <AutoCompactSettings
            key={manager}
            profile={info}
            readOnly={readOnlySession || info.manager !== manager}
            readOnlySession={readOnlySession}
            draftStore={draftStore}
            onRecoveredDraft={setRecoveredDraft}
            onSave={saveAutoCompact}
          />
        </div>
      </Group>
    </div>
  );
}
