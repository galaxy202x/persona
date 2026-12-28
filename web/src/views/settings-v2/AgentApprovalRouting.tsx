import { useId, useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, subscribeCredentialOwner, type api } from "../../lib/api";
import { chosenManager } from "../../lib/manager-choice";
import { toast } from "../../ui/atoms";
import { Group, Row, settingsFieldClass } from "../settings/SettingsParts";
import { plainErrorText } from "./plain-error-text";

export interface AgentRoutingProfile {
  agent_card_supervision?: string;
  agent_cards_to_owner?: boolean;
}

type Profile = AgentRoutingProfile & { manager?: string };

// The ordinary Agent settings in ask_owner.go affect cards that still need review.
// A dispatched Agent keeps its supervisor in every scope except "off".
const scopes = ["main_only", "supervised", "all", "off"];
const legacyScopes = ["all", "off"];

function scopeOf(info: AgentRoutingProfile): string | undefined {
  if (typeof info.agent_card_supervision === "string") return info.agent_card_supervision;
  // Hubs predating the four choices only support the original on/off switch.
  if (typeof info.agent_cards_to_owner === "boolean") return info.agent_cards_to_owner ? "off" : "all";
  return undefined;
}

export function AgentApprovalRouting({ info, manager, scopedApi, onSaved }: {
  info: Profile;
  manager: string;
  scopedApi: typeof api;
  onSaved: (patch: AgentRoutingProfile) => void;
}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const scopeKey = JSON.stringify([manager, owner]);
  const followsGlobalPick = new URLSearchParams(location.search).get("manager") !== manager;
  const [renderedScope, setRenderedScope] = useState(scopeKey);
  const [busy, setBusy] = useState(false);
  const hintId = useId();

  if (renderedScope !== scopeKey) {
    setRenderedScope(scopeKey);
    setBusy(false);
  }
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

  const scope = scopeOf(info);
  if (scope === undefined) return null;
  const modern = typeof info.agent_card_supervision === "string";
  const choices = modern ? scopes : legacyScopes;
  const known = choices.includes(scope);
  const disabled = activeBusy || info.manager !== manager;
  const save = async (next: string) => {
    const saveOwner = credentialOwner();
    if (busyRef.current || disabled || next === scope || !choices.includes(next) || saveOwner !== owner) return;
    const saveEpoch = scopeEpochRef.current;
    const saveManager = manager;
    const saveFollowsGlobalPick = followsGlobalPick;
    busyRef.current = true;
    const sameScope = () =>
      scopeEpochRef.current === saveEpoch
      && credentialOwner() === saveOwner
      && (!saveFollowsGlobalPick || !chosenManager() || chosenManager() === saveManager);
    const stillMountedInScope = () => mountedRef.current && sameScope();
    setBusy(true);
    try {
      const json = modern ? { agent_card_supervision: next } : { agent_cards_to_owner: next === "off" };
      const r = await scopedApi<Profile>("/assistant", { method: "PUT", json });
      if (!sameScope()) return;
      if (r.manager !== saveManager || scopeOf(r) !== next) {
        throw new Error(t("settings-agent-approval-routing.unconfirmed"));
      }
      onSavedRef.current({ agent_card_supervision: r.agent_card_supervision, agent_cards_to_owner: r.agent_cards_to_owner });
    } catch (error) {
      if (stillMountedInScope()) {
        toast(t("settings-assistantsettings.save_failed", { error: plainErrorText(error) }), "error");
      }
    } finally {
      if (scopeEpochRef.current === saveEpoch && credentialOwner() === saveOwner) {
        busyRef.current = false;
      }
      if (stillMountedInScope()) setBusy(false);
    }
  };

  return (
    <Group
      anchor="agent-approval-routing"
      title={t("settings-agent-approval-routing.title")}
      footer={t("settings-agent-approval-routing.boundary", { answered: t("chat-delegate.answered_title") })}
    >
      <Row
        label={known
          ? t(scope === "off" ? "settings-agent-approval-routing.owner" : "settings-agent-approval-routing.supervisor")
          : t("settings-agent-approval-routing.unknown")}
        hint={known ? t(`settings-agent-approval-routing.hint_${scope}`) : undefined}
        hintId={hintId}
        wrapLabel
        wrapHint
        stackOnNarrow
      >
        <select
          className={settingsFieldClass}
          aria-label={t("settings-agent-approval-routing.title")}
          aria-describedby={known ? hintId : undefined}
          value={scope}
          disabled={disabled}
          onChange={(event) => void save(event.target.value)}
        >
          {!known && <option disabled value={scope}>{scope}</option>}
          {choices.map((id) => <option key={id} value={id}>{t(`settings-agent-approval-routing.scope_${id}`)}</option>)}
        </select>
      </Row>
    </Group>
  );
}
