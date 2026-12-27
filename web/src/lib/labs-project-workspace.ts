import { t } from "../i18n";
import { checkUpdate, CONFIGURATION_VERSION, ConfigurationError, type ConfigurationDocument, type ConfigurationSource } from "./configuration/contract";
import { field, enabled, subscribe, key, listeners } from "./project-workspace";

function document_(): ConfigurationDocument {
  const value = enabled();
  return {
    schema_version: CONFIGURATION_VERSION, id: "project-workspace", revision: String(value),
    title: t("knowledge-kbdetail.workspace"),
    groups: [{ id: "project", title: t("settings-labs.trial"), fields: [{
      id: field, kind: "toggle", default: false,
      title: t("knowledge-kbdetail.trial_title"), description: t("knowledge-kbdetail.trial_hint"),
      details: [{ title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") }],
    }] }],
    values: { [field]: value },
  };
}

export const projectWorkspaceSource: ConfigurationSource = {
  key: "labs:project-workspace",
  read: async () => document_(),
  update: async (update) => {
    const refused = checkUpdate(document_(), update);
    if (refused) throw refused;
    const value = update.reset?.includes(field) ? null : update.changes?.[field] === true;
    if (!saveWorkspaceChoice(value)) throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
    return document_();
  },
  subscribe,
};

function saveWorkspaceChoice(value: boolean | null) {
  try {
    if (value === null) localStorage.removeItem(key);
    else localStorage.setItem(key, value ? "1" : "0");
  } catch { return false; }
  listeners.forEach((listener) => listener());
  return true;
}
