import { hubServes, moduleFeature } from "../core/module-host";
import { t } from "../i18n";
import { CONFIGURATION_VERSION, ConfigurationError, type ConfigurationSource } from "./configuration/contract";
import { confirmedDefaultManager } from "./manager-choice";
import { onRoster } from "./managers";
import { onHubEvent } from "./store";
import { uiLabFormSource } from "./ui-lab-source";

const HEALTH_MAIN_CHAT = "health_main_chat";

/** The assistant runs this conversation while its Health extension is on, which `module.health` says; the web has no
 *  Health module of its own (#41609). */
export function healthMainChatLabsSource(manager: string): ConfigurationSource {
  const served = () => hubServes(moduleFeature("health"), undefined, manager, true);
  const field = HEALTH_MAIN_CHAT;
  const source = uiLabFormSource(manager, field, field, (on, revision, supported) => ({
    schema_version: CONFIGURATION_VERSION, id: "health-main-chat",
    // the form drops a reread of the same revision; while Health is off nothing is written against this one
    revision: supported && !served() ? `${revision}+off` : revision,
    title: t("settings-labs.health_workspace_area"),
    groups: [{ id: "health-main-chat", title: t("settings-labs.trial"), fields: [{
      id: field, kind: "toggle", default: false,
      title: t("settings-labs.health_main_chat_title"),
      description: t("settings-labs.health_main_chat_hint"),
      ...(!supported || !served() ? {
        read_only: true,
        disabled_reason: t(supported ? "settings-labs.health_workspace_requires_health" : "settings-labs.health_main_chat_unsupported"),
      } : {}),
      details: [
        { title: t("settings-labs.scope"), description: t("settings-labs.health_strength_atlas_scope") },
        { title: t("settings-labs.activation"), description: t("settings-labs.health_main_chat_activation") },
        { title: t("settings-labs.rollback"), description: t("settings-labs.health_main_chat_rollback") },
      ],
    }] }],
    values: { [field]: supported && revision !== "hub:null" && on },
  }));
  return {
    ...source,
    subscribe(changed) {
      const stopForm = source.subscribe?.(changed);
      // what served() reads: the roster's flags, which change without a new hello, else the hello's
      const stopRoster = onRoster(changed);
      const stopHello = onHubEvent("hello", () => changed());
      return () => { stopForm?.(); stopRoster(); stopHello(); };
    },
    update(update, signal) {
      if (!served() || !update.revision.startsWith("hub:") || confirmedDefaultManager() !== manager) {
        throw new ConfigurationError("configuration_unavailable");
      }
      return source.update(update, signal);
    },
  };
}
