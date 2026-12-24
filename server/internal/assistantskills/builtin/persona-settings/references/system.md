# System

| Setting | Where to look |
| --- | --- |
| Modules | Optional features and their settings. List with `{"action":"list","category":"modules"}` and get the `modules` key before proposing a change. Preserve other module selections. The change takes effect when the manager next starts. |
| Devices | Paired devices and computers. Open Devices in Settings for pairing, removal, and device management. |
| Hub | Hub status, version, update, and recovery. Hub-owned settings `account.language`, `sessions.manual_read`, `notifications.low_distraction`, and blocked Claude/Codex directories are exposed in `persona_settings`. Open Hub in Settings for update/recovery controls absent from the catalog. |
| Labs | List shared manager Labs with `{"action":"list","category":"labs"}`, then get or set the exact `labs.<id>` key (including `labs.collaboration_roles`, `labs.worktree_build_cache`, `labs.readable_work_rows`, `labs.covered_by_task`, `labs.health_strength_atlas`, and `labs.*` aliases for `sidebar_derived_nav` / `memory_dreaming` / `sota_tool_surface`). Browser-local Labs (such as `device.labs.terminal_local_output`, `device.labs.side_workspace`, `device.labs.graph_narrow`, `device.labs.kb_topic_tree`, `device.labs.selection_menu`, `device.labs.session_insights`, `device.labs.health_workspace`, and `device.labs.health_dashboard`) live under `scope: "device"`. |

Use the catalog's exact key and advertised actions for shared changes. Identify the assistant, hub, or device affected and explain when the change takes effect. For a risky change use the setting owner's phone card, or direct the owner to its Settings control when the tool cannot request it.

In Settings under Safety approvals, the owner can let the Assistant change reversible settings directly. The switch
`assistant.auto_approve_reversible_settings` is off by default. Changes to the switch itself, `labs.visual_answers_lane2b`,
and `labs.workspace_checkpoint_rewind` always need the owner's explicit confirmation.

With the switch enabled, Tier 1 Labs changes are recorded in decision history with the original saved value. To undo
one, use the exact restore arguments in that decision, including an unset value when recorded. Read the current value
before retrying after a conflict.
