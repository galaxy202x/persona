// Settings › Labs › Single auto-compaction editor. Local to this browser, off by default.
import { t } from "../i18n";
import {
  checkUpdate,
  CONFIGURATION_VERSION,
  ConfigurationError,
  type ConfigurationDocument,
  type ConfigurationSource,
  type ConfigurationUpdate,
} from "./configuration/contract";
import {
  compactionSingleEditorLab,
  subscribeCompactionSingleEditorLab,
  writeCompactionSingleEditorLab,
} from "./settings/compaction-single-editor-lab";

export const COMPACTION_SINGLE_EDITOR_ID = "compaction-single-editor";
const FIELD = "compaction_single_editor";

function document_(): ConfigurationDocument {
  const enabled = compactionSingleEditorLab();
  return {
    schema_version: CONFIGURATION_VERSION,
    id: COMPACTION_SINGLE_EDITOR_ID,
    revision: String(enabled),
    title: t("settings-labs.area_compaction_single_editor"),
    groups: [
      {
        id: "compaction-single-editor",
        title: t("settings-labs.trial"),
        fields: [
          {
            id: FIELD,
            kind: "toggle",
            default: false,
            title: t("settings-labs.compaction_single_editor_title"),
            description: t("settings-labs.compaction_single_editor_hint"),
            details: [
              { title: t("settings-labs.scope"), description: t("settings-labs.scope_browser") },
              { title: t("settings-labs.activation"), description: t("settings-labs.compaction_single_editor_activation") },
              { title: t("settings-labs.rollback"), description: t("settings-labs.compaction_single_editor_rollback") },
            ],
          },
        ],
      },
    ],
    values: { [FIELD]: enabled },
  };
}

export function compactionSingleEditorLabsSource(): ConfigurationSource {
  return {
    key: `labs:${COMPACTION_SINGLE_EDITOR_ID}`,
    read: async () => document_(),
    update: async (u: ConfigurationUpdate) => {
      const refused = checkUpdate(document_(), u);
      if (refused) throw refused;
      const next = u.reset?.includes(FIELD) ? null : u.changes?.[FIELD] === true;
      if (!writeCompactionSingleEditorLab(next)) {
        throw new ConfigurationError("storage_failed", t("settings-labs.save_failed"));
      }
      return document_();
    },
    subscribe: subscribeCompactionSingleEditorLab,
  };
}
