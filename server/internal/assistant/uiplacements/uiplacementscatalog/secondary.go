package uiplacementscatalog

import "github.com/nwverse/persona/server/internal/assistantwire"

func inboxListRegionDecls() []regionDecl {
	webInboxListOrder := []assistantwire.UIPlacementID{
		"core/inbox.search", "core/inbox.filters", "core/inbox.folders",
		"core/inbox.source-scopes", "core/inbox.history", "core/inbox.history-refresh",
		"core/inbox.selection-actions",
	}
	androidInboxListOrder := []assistantwire.UIPlacementID{
		"core/inbox.source-scopes", "core/inbox.filters", "core/inbox.search",
		"core/inbox.selection-actions", "core/inbox.collaboration-groups",
	}
	harmonyInboxListOrder := []assistantwire.UIPlacementID{
		"core/inbox.history", "core/inbox.filters", "core/inbox.search",
		"core/inbox.source-scopes", "core/inbox.folders", "core/inbox.history-refresh",
		"core/inbox.selection-actions",
	}
	iosInboxListOrder := []assistantwire.UIPlacementID{
		"core/inbox.source-scopes", "core/inbox.filters", "core/inbox.folders",
		"core/inbox.search", "core/inbox.history", "core/inbox.selection-actions",
	}
	return []regionDecl{
		{
			id: "core/inbox.list-toolbar", domain: "secondary", countRule: CountRuleTruncate,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"web:compact":     webInboxListOrder,
				"web:regular":     webInboxListOrder,
				"android:compact": androidInboxListOrder,
				"android:regular": androidInboxListOrder,
				"harmony:compact": harmonyInboxListOrder,
				"harmony:regular": harmonyInboxListOrder,
				"ios:compact":     iosInboxListOrder,
				"ios:regular":     iosInboxListOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/inbox.filters", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/inbox.search", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/inbox.folders", pinned, "web", "harmony", "ios"),
				hostedEntry("core/inbox.source-scopes", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/inbox.history", pinned, "web", "harmony", "ios", "macos"),
				hostedEntry("core/inbox.history-refresh", pinned, "web", "harmony"),
				// iPhone phoneToolbar places selection-actions in moreMenu by default (InboxView.swift);
				// iPad ordinaryToolbar keeps it pinned.
				hostedEntry("core/inbox.selection-actions", pinned, "web", "android", "harmony", "ios").
					scopePreAdoption("ios:compact", more),
				hostedEntry("core/inbox.collaboration-groups", hidden, "android"),
			},
		},
	}
}

func secondaryPageRegionDecls() []regionDecl {
	androidInboxDetailOrder := []assistantwire.UIPlacementID{
		"core/inbox.detail-status", "core/inbox.hand-off", "core/inbox.reply-quote",
	}
	harmonyInboxDetailOrder := []assistantwire.UIPlacementID{
		"core/inbox.detail-status", "core/inbox.hand-off", "core/inbox.create-todo", "core/inbox.reply-quote",
	}
	iosInboxDetailOrder := []assistantwire.UIPlacementID{
		"core/inbox.detail-status", "core/inbox.create-todo", "core/inbox.open-source",
		"core/inbox.hand-off", "core/inbox.reply-quote",
	}
	harmonyTaskDetailOrder := []assistantwire.UIPlacementID{
		"core/tasks.handoff", "core/tasks.done-check", "core/tasks.quiet",
		"core/tasks.open-deliverables", "core/tasks.delete",
	}
	iosTaskDetailOrder := []assistantwire.UIPlacementID{
		"core/tasks.quiet", "core/tasks.handoff", "core/tasks.delete",
	}
	return []regionDecl{
		{
			id: "core/inbox.detail-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": androidInboxDetailOrder,
				"android:regular": androidInboxDetailOrder,
				"harmony:compact": harmonyInboxDetailOrder,
				"harmony:regular": harmonyInboxDetailOrder,
				"ios:compact":     iosInboxDetailOrder,
				"ios:regular":     iosInboxDetailOrder,
			},
			entries: []entryDecl{
				webEntry("core/inbox.link-task", pinned).recAt("web:compact", more),
				hostedEntry("core/inbox.create-todo", pinned, "web", "harmony", "ios").
					recAt("web:compact", more).
					recAtBoth("ios", more),
				hostedEntry("core/inbox.open-source", more, "web", "ios").
					recAtBoth("ios", pinned),
				hostedEntry("core/inbox.hand-off", more, "web", "android", "harmony", "ios").
					recAtBoth("ios", pinned).
					recAtBoth("android", pinned).
					recAtBoth("harmony", pinned),
				hostedEntry("core/inbox.detail-status", pinned, "web", "android", "harmony", "ios").
					recAtBoth("ios", more),
				hostedEntry("core/inbox.reply-quote", pinned, "web", "android", "harmony", "ios").
					recAtBoth("ios", more),
				webEntry("core/inbox.handoff-images", hidden),
			},
		},
		{
			id: "core/overview.header", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/overview.follow-all", pinned),
			},
		},
		{
			id: "core/tasks.board-toolbar", domain: "secondary", countRule: CountRuleTruncate,
			entries: []entryDecl{
				hostedEntry("core/tasks.board-find", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/tasks.open-detail", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/tasks.open-workspace", hidden, "android"),
			},
		},
		{
			id: "core/tasks.direction-okr", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("module/task-workspace/direction-okr", pinned),
				webEntry("module/task-workspace/direction-okr-collection", hidden),
			},
		},
		{
			id: "core/tasks.detail-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"harmony:compact": harmonyTaskDetailOrder,
				"harmony:regular": harmonyTaskDetailOrder,
				"ios:compact":     iosTaskDetailOrder,
				"ios:regular":     iosTaskDetailOrder,
			},
			entries: []entryDecl{
				webEntry("core/tasks.split", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.merge", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.parent", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.subtask", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.trace", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.add-gate", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.add-decision", hidden).webPreAdoptionMount(more),
				webEntry("core/tasks.external-run", hidden).webPreAdoptionMount(more),
				hostedEntry("core/tasks.done-check", more, "web", "android", "harmony").
					recAtBoth("android", pinned).
					recAtBoth("harmony", pinned),
				hostedEntry("core/tasks.quiet", more, "web", "android", "harmony", "ios").
					recAtBoth("harmony", pinned),
				webEntry("core/tasks.refresh", more),
				hostedEntry("core/tasks.delete", more, "web", "android", "harmony", "ios").
					recAtBoth("harmony", pinned),
				hostedEntry("core/tasks.open-deliverables", pinned, "web", "harmony"),
				hostedEntry("core/tasks.handoff", pinned, "web", "harmony", "ios"),
				webEntry("core/tasks.watch-info", pinned),
				webEntry("core/tasks.role-pipeline", hidden),
				webEntry("core/tasks.story-diagram", hidden),
				webEntry("core/tasks.story-claim-link", hidden),
				webEntry("core/tasks.story-latest-claim", hidden),
				webEntry("core/tasks.story-recorded-claim", hidden),
				webEntry("core/tasks.story-reported-claim", hidden),
				webEntry("core/tasks.story-summary-change", hidden),
				webEntry("core/tasks.story-scene-change", hidden),
				webEntry("core/tasks.story-event-evidence", hidden),
				webEntry("core/tasks.story-history-events", hidden),
				webEntry("core/tasks.story-origin-event", hidden),
				webEntry("core/tasks.story-prior-decisions", hidden),
				webEntry("core/tasks.story-journey-body", hidden),
				webEntry("core/tasks.story-scene-journey", hidden),
				webEntry("core/tasks.story-shared-journey", hidden),
			},
		},
		{
			id: "core/schedules.automation-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/schedules.new-routine", pinned),
				webEntry("core/schedules.run-routine", more),
				webEntry("core/schedules.skip-next", more),
				webEntry("core/schedules.edit-routine", more),
				webEntry("core/schedules.delete-routine", more),
				webEntry("core/schedules.remove-watch", pinned),
				webEntry("core/schedules.refresh-subscriptions", pinned),
				webEntry("core/schedules.filter-sources", pinned),
				webEntry("core/schedules.usage-task-outcomes", hidden),
			},
		},
		{
			id: "core/schedules.attention", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("core/schedules.attention-open-chat", hidden).webPreAdoptionMount(pinned),
				webEntry("core/schedules.attention-discuss-main", hidden).webPreAdoptionMount(pinned),
				webEntry("core/schedules.attention-mark-handled", hidden).webPreAdoptionMount(pinned),
				webEntry("core/schedules.attention-mark-seen", hidden).webPreAdoptionMount(pinned),
				webEntry("core/schedules.attention-toggle-quiet", hidden).webPreAdoptionMount(pinned),
			},
		},
		{
			id: "core/devices.actions", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/devices.view-mode", pinned),
				webEntry("core/devices.load-definition", pinned),
				webEntry("core/devices.add-computer", pinned),
				webEntry("core/devices.copy-setup", pinned),
				webEntry("core/devices.share-setup", pinned),
				webEntry("core/devices.connection-details", pinned),
				webEntry("core/devices.paired-devices", pinned),
			},
		},
		{
			id: "core/projects.spaces-actions", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/projects.space-history", pinned),
				webEntry("core/projects.space-new-chat", pinned),
				webEntry("core/projects.space-refresh", pinned),
				webEntry("core/projects.space-pin", more),
				webEntry("core/projects.space-mute", more),
				webEntry("core/projects.space-edit-readme", more),
				webEntry("core/projects.space-archive", more),
				webEntry("core/projects.space-link-todo", pinned),
				webEntry("core/projects.space-unlink-todo", more),
			},
		},
		{
			id: "core/messages.workspace-toolbar", domain: "secondary", countRule: CountRuleOverflow,
			entries: []entryDecl{
				webEntry("core/messages.pin", pinned),
				webEntry("core/messages.refresh", pinned),
				hostedEntry("core/messages.new-collaboration", pinned, "web", "android").recAtBoth("android", hidden),
				webEntry("core/messages.settings", pinned),
				hostedEntry("core/messages.collaboration-mentions", pinned, "web", "android").recAtBoth("android", hidden),
				webEntry("core/messages.collaboration-quarantine", pinned),
				webEntry("core/messages.collaboration-next-round", hidden),
				webEntry("core/messages.collaboration-chair-advice", hidden),
				webEntry("core/messages.collaboration-result-links", hidden),
			},
		},
		{
			id: "core/todos.calendar-options", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/todos.device-events", hidden, "android"),
			},
		},
		{
			id: "core/published.card-actions", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/published.manage-data", hidden, "android"),
				hostedEntry("core/published.permanent-delete", hidden, "android"),
			},
		},
		{
			id: "core/settings.meeting-auto-join", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("module/lark/meeting-auto-join", hidden),
			},
		},
		{
			id: "core/media.online-meetings", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("module/recording/online-meetings", hidden),
			},
		},
		{
			id: "core/media.health-starter", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				webEntry("module/health/starter-prompts", pinned),
				webEntry("module/health/starter-retry", pinned),
			},
		},
		{
			id: "core/conversation.delivery-actions", domain: "secondary", countRule: CountRuleNone,
			entries: []entryDecl{
				hostedEntry("core/conversation.stop-background-and-send", hidden, "android"),
			},
		},
	}
}
