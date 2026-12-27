package uiplacementscatalog

import "github.com/nwverse/persona/server/internal/assistantwire"

func agentRegionDecls() []regionDecl {
	webDirectoryOrder := []assistantwire.UIPlacementID{
		"core/agents.directory-search", "core/agents.directory-filters", "core/agents.directory-grouping",
		"core/agents.directory-sort", "core/agents.directory-style", "core/agents.directory-terminal-history",
		"core/agents.directory-new-agent", "core/agents.directory-new-terminal", "core/agents.directory-shell",
		"core/agents.directory-new-in-group", "core/agents.directory-group-actions",
	}
	androidDirectoryOrder := []assistantwire.UIPlacementID{
		"core/agents.directory-new-agent", "core/agents.directory-search", "core/agents.directory-filters",
		"core/agents.directory-grouping", "core/agents.directory-sort", "core/agents.directory-style",
		"core/agents.directory-terminal-history", "core/agents.directory-new-in-group",
		"core/agents.directory-group-actions", "core/agents.directory-include-hidden", "core/agents.directory-bots",
	}
	iosDirectoryOrder := []assistantwire.UIPlacementID{
		"core/agents.directory-grouping", "core/agents.directory-sort", "core/agents.directory-style",
		"core/agents.directory-new-agent", "core/agents.directory-search", "core/agents.directory-filters",
		"core/agents.directory-shell", "core/agents.directory-new-in-group", "core/agents.directory-group-actions",
	}
	macosDirectoryOrder := []assistantwire.UIPlacementID{
		"core/agents.directory-filters", "core/agents.directory-search",
	}
	harmonyCompactDirectoryOrder := []assistantwire.UIPlacementID{
		"core/agents.directory-search", "core/agents.directory-filters", "core/agents.directory-style",
		"core/agents.directory-grouping", "core/agents.directory-new-agent",
		"core/agents.directory-new-in-group", "core/agents.directory-group-actions",
	}
	androidRowOrder := []assistantwire.UIPlacementID{
		"core/agents.row-share", "core/agents.row-pin", "core/agents.row-mute",
		"core/agents.row-link-todo", "core/agents.row-unlink-todo", "core/agents.row-attach",
		"core/agents.row-fork", "core/agents.row-rename", "core/agents.row-hand-off",
		"core/agents.row-seen", "core/agents.row-copy-resume", "core/agents.row-copy-folder",
		"core/agents.row-close", "core/agents.row-delete", "core/agents.row-archive",
	}
	harmonyRowOrder := []assistantwire.UIPlacementID{
		"core/agents.row-pin", "core/agents.row-mute", "core/agents.row-seen",
		"core/agents.row-rename", "core/agents.row-close", "core/agents.row-delete",
	}
	iosRowOrder := []assistantwire.UIPlacementID{
		"core/agents.row-attach", "core/agents.row-seen", "core/agents.row-rename",
		"core/agents.row-pin", "core/agents.row-mute", "core/agents.row-link-todo",
		"core/agents.row-unlink-todo", "core/agents.row-move-direction", "core/agents.row-hand-off",
		"core/agents.row-copy-folder", "core/agents.row-copy-resume", "core/agents.row-close",
		"core/agents.row-delete",
	}
	harmonyWorktreeOrder := []assistantwire.UIPlacementID{
		"core/agents.worktree-open", "core/agents.worktree-new-agent", "core/agents.worktree-copy-path",
		"core/agents.worktree-copy-name", "core/agents.worktree-parent", "core/agents.worktree-new-child",
		"core/agents.worktree-rename", "core/agents.worktree-delete", "core/agents.worktree-close-space",
	}
	iosWorktreeOrder := []assistantwire.UIPlacementID{
		"core/agents.worktree-open", "core/agents.worktree-new-agent", "core/agents.worktree-new-child",
		"core/agents.worktree-rename", "core/agents.worktree-copy-path", "core/agents.worktree-copy-name",
		"core/agents.worktree-parent", "core/agents.worktree-delete",
	}
	boardReleasedOrder := []assistantwire.UIPlacementID{
		"core/agents.board-select", "core/agents.board-rename", "core/agents.board-pin",
		"core/agents.board-reorder", "core/agents.board-move",
	}
	return []regionDecl{
		{
			id: "core/agents.directory-actions", domain: "agents", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"web:compact":     webDirectoryOrder,
				"web:regular":     webDirectoryOrder,
				"android:compact": androidDirectoryOrder,
				"android:regular": androidDirectoryOrder,
				"harmony:compact": harmonyCompactDirectoryOrder,
				"ios:compact":     iosDirectoryOrder,
				"ios:regular":     iosDirectoryOrder,
				"macos:regular":   macosDirectoryOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/agents.directory-search", pinned, "web", "android", "harmony", "ios", "macos").
					recAtBoth("android", more).
					recAt("harmony:compact", more).
					recAtBoth("ios", hidden).
					hostPreAdoption("ios", pinned),
				hostedEntry("core/agents.directory-filters", pinned, "web", "android", "harmony", "ios", "macos"),
				hostedEntry("core/agents.directory-grouping", pinned, "web", "android", "harmony", "ios").
					recAtBoth("ios", more).
					recAt("harmony:regular", more),
				hostedEntry("core/agents.directory-sort", pinned, "web", "android", "ios").
					recAtBoth("android", more).
					recAtBoth("ios", more),
				hostedEntry("core/agents.directory-style", more, "web", "android", "ios").
					recAt("harmony:compact", more, "harmony"),
				hostedEntry("core/agents.directory-new-agent", pinned, "web", "android", "harmony", "ios").
					recAt("web:compact", more),
				webEntry("core/agents.directory-new-terminal", more),
				hostedEntry("core/agents.directory-shell", more, "web", "ios"),
				hostedEntry("core/agents.directory-terminal-history", pinned, "web", "android").
					recAtBoth("android", more),
				hostedEntry("core/agents.directory-new-in-group", pinned, "web", "android", "harmony", "ios").
					recAtBoth("harmony", more),
				hostedEntry("core/agents.directory-group-actions", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.directory-include-hidden", hidden, "android"),
				hostedEntry("core/agents.directory-bots", hidden, "android"),
			},
		},
		{
			id: "core/agents.row-menu", domain: "agents", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": androidRowOrder,
				"android:regular": androidRowOrder,
				"harmony:compact": harmonyRowOrder,
				"harmony:regular": harmonyRowOrder,
				"ios:compact":     iosRowOrder,
				"ios:regular":     iosRowOrder,
			},
			entries: []entryDecl{
				// On iOS (AgentActionMenu.swift:AgentActionLayout.topIDs), markSeen, rename, and pin stay at the menu top level by default.
				hostedEntry("core/agents.row-seen", more, "web", "android", "harmony", "ios").hostPreAdoption("ios", pinned),
				webEntry("core/agents.row-promote-unread", hidden),
				hostedEntry("core/agents.row-attach", more, "web", "android", "ios"),
				webEntry("core/agents.row-open-spatial", more),
				webEntry("core/agents.row-open-split", more),
				hostedEntry("core/agents.row-pin", more, "web", "android", "harmony", "ios").hostPreAdoption("ios", pinned),
				webEntry("core/agents.row-select", hidden),
				hostedEntry("core/agents.row-rename", more, "web", "android", "harmony", "ios").hostPreAdoption("ios", pinned),
				hostedEntry("core/agents.row-mute", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.row-hand-off", more, "web", "android", "ios"),
				hostedEntry("core/agents.row-link-todo", more, "web", "android", "ios"),
				hostedEntry("core/agents.row-unlink-todo", more, "web", "android", "ios"),
				hostedEntry("core/agents.row-move-direction", more, "web", "ios"),
				hostedEntry("core/agents.row-copy-folder", more, "web", "android", "ios"),
				hostedEntry("core/agents.row-copy-resume", more, "web", "android", "ios"),
				hostedEntry("core/agents.row-archive", more, "web", "android"),
				// On iOS (AgentActionMenu.swift:AgentActionLayout), live idle/done/unknown terminal agents offer both
				// close and delete simultaneously (Models.swift: state.isLive && canClose, and canDelete). Native
				// layout places close in the single top-level destructive `last` slot (pinned) and puts delete under
				// More; when close is absent (e.g. offline sessions), native layout conditionally promotes delete to
				// `last` — that conditional fallback is a native-only rule and is not modeled as a second visibility.
				hostedEntry("core/agents.row-close", more, "web", "android", "harmony", "ios").hostPreAdoption("ios", pinned),
				hostedEntry("core/agents.row-delete", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.row-share", hidden, "android").hostPreAdoption("android", more),
				hostedEntry("core/agents.row-fork", hidden, "android").hostPreAdoption("android", more),
			},
		},
		{
			id: "core/agents.worktree-actions", domain: "agents", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"harmony:compact": harmonyWorktreeOrder,
				"harmony:regular": harmonyWorktreeOrder,
				"ios:compact":     iosWorktreeOrder,
				"ios:regular":     iosWorktreeOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/agents.worktree-open", more, "web", "harmony", "ios"),
				hostedEntry("core/agents.worktree-new-agent", more, "web", "harmony", "ios"),
				hostedEntry("core/agents.worktree-new-child", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.worktree-project-groups", hidden, "web", "android"),
				hostedEntry("core/agents.worktree-rename", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.worktree-copy-name", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.worktree-copy-path", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.worktree-parent", more, "web", "harmony", "ios"),
				webEntry("core/agents.worktree-close", more),
				hostedEntry("core/agents.worktree-delete", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.worktree-close-space", more, "web", "harmony"),
			},
		},
		{
			// The Agents history page has no "More" overflow menu; numeric limits must not drop controls.
			id: "core/agents.history-actions", domain: "agents", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/agents.history-filter", pinned, "web", "android", "harmony"),
				hostedEntry("core/agents.history-resume", pinned, "web", "android"),
				hostedEntry("core/agents.history-refresh", pinned, "web", "android"),
				hostedEntry("core/agents.history-restore", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/agents.history-compare-runs", more, "web", "android"),
			},
		},
		{
			id: "core/agents.workspace-board-toolbar", domain: "agents", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"web:compact":     boardReleasedOrder,
				"web:regular":     boardReleasedOrder,
				"android:compact": boardReleasedOrder,
				"android:regular": boardReleasedOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/agents.board-select", pinned, "web", "android"),
				hostedEntry("core/agents.board-move", more, "web", "android"),
				hostedEntry("core/agents.board-pin", more, "web", "android"),
				hostedEntry("core/agents.board-rename", more, "web", "android"),
				hostedEntry("core/agents.board-reorder", more, "web", "android"),
			},
		},
		{
			id: "core/agents.launch-bar", domain: "agents", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/agents.launch-machine", pinned),
				webEntry("core/agents.launch-workspace", pinned),
				webEntry("core/agents.launch-empty-start", pinned),
				webEntry("core/agents.launch-recent-setups", pinned),
				webEntry("core/agents.launch-worktree", hidden),
				webEntry("core/agents.launch-compare-runs", hidden),
				webEntry("core/agents.launch-engine-host", hidden),
			},
		},
	}
}
