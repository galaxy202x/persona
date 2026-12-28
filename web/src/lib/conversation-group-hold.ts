// Why the groups cannot be changed now, in the menu's greyed items and on a drop. A module of its own: the sidebar's group
// headings load before the rest of the strings are in, and conversation-group-actions.ts comes with them.
import { t } from "../i18n";
import type { GroupHold } from "./conversation-groups-scope";

export const groupHoldText = (hold: GroupHold): string => ({
  saving: t("conversation-groups.hold_saving"), loading: t("conversation-groups.hold_loading"),
  changed: t("conversation-groups.hold_changed"), task: t("conversation-groups.hold_task"),
})[hold];
