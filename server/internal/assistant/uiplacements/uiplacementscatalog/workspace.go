package uiplacementscatalog

import "github.com/nwverse/persona/server/internal/assistantwire"

func filePreviewRegionDecls() []regionDecl {
	androidPreviewOrder := []assistantwire.UIPlacementID{
		"core/files.view-mode", "core/files.preview-share", "core/files.preview-reload",
	}
	iosPreviewOrder := []assistantwire.UIPlacementID{
		"core/files.preview-reload", "core/files.edit", "core/files.archive-entry-download",
		"core/files.view-mode", "core/files.preview-port", "core/files.archive-filter",
	}
	return []regionDecl{
		{
			id: "core/files.preview-toolbar", domain: "workspace", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": androidPreviewOrder,
				"android:regular": androidPreviewOrder,
				"ios:compact":     iosPreviewOrder,
				"ios:regular":     iosPreviewOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/files.view-mode", pinned, "web", "android", "harmony", "ios").
					recAtBoth("android", more).
					recAtBoth("ios", more),
				hostedEntry("core/files.edit", pinned, "web", "harmony", "ios").
					recAtBoth("ios", more),
				webEntry("core/files.review-comments", pinned),
				webEntry("core/files.publish-review", more).webPreAdoptionMount(pinned),
				hostedEntry("core/files.preview-reload", more, "web", "android", "ios").webPreAdoptionMount(hidden),
				webEntry("core/files.preview-history", more).webPreAdoptionMount(hidden),
				hostedEntry("core/files.preview-port", pinned, "web", "harmony", "ios"),
				// On iOS, the primary surface FileViewer.swift pins archive-entry-download in the preview toolbar by default;
				// ArchiveFileView.swift keeps it in the row context menu unless explicitly pinned (native-only rule, no extra mount).
				hostedEntry("core/files.archive-entry-download", pinned, "web", "harmony", "ios").
					recAtBoth("ios", more).
					hostPreAdoption("ios", pinned),
				hostedEntry("core/files.archive-filter", pinned, "web", "harmony", "ios"),
				hostedEntry("core/files.preview-share", hidden, "android").hostPreAdoption("android", more),
			},
		},
	}
}

func workspaceRegionDecls() []regionDecl {
	androidBrowserOrder := []assistantwire.UIPlacementID{
		"core/files.open-terminal-here", "core/files.download-folder-zip", "core/files.hidden-files",
		"core/files.copy-path", "core/files.download", "core/files.browser-share",
		"core/files.rename", "core/files.move", "core/files.compress", "core/files.delete",
	}
	harmonyBrowserOrder := []assistantwire.UIPlacementID{
		"core/files.copy-path", "core/files.hidden-files", "core/files.new-text",
		"core/files.new-folder", "core/files.upload", "core/files.open",
		"core/files.copy-to", "core/files.download", "core/files.rename",
		"core/files.move", "core/files.delete",
	}
	iosBrowserOrder := []assistantwire.UIPlacementID{
		"core/files.download", "core/files.copy-path", "core/files.hidden-files",
		"core/files.new-folder", "core/files.new-text", "core/files.upload",
		"core/files.rename", "core/files.copy-to", "core/files.move", "core/files.delete",
	}
	androidWorkspaceOrder := []assistantwire.UIPlacementID{
		"core/files.workspace-browser", "core/files.workspace-git", "core/files.git-refresh",
		"core/files.git-history", "core/files.workspace-review", "core/files.git-branches",
		"core/files.git-stashes", "core/files.git-push", "core/files.git-stage-all",
	}
	androidTerminalOrder := []assistantwire.UIPlacementID{
		"core/terminal.new", "core/terminal.settings", "core/terminal.wrap",
		"core/terminal.find", "core/terminal.line-input", "core/terminal.shortcuts",
	}
	iosTerminalOrder := []assistantwire.UIPlacementID{
		"core/terminal.new", "core/terminal.rename-tab", "core/terminal.close-tab",
		"core/terminal.settings", "core/terminal.wrap", "core/terminal.history",
		"core/terminal.reconnect", "core/terminal.shortcuts",
	}
	return []regionDecl{
		{
			id: "core/files.browser-toolbar", domain: "workspace", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": androidBrowserOrder,
				"android:regular": androidBrowserOrder,
				"harmony:compact": harmonyBrowserOrder,
				"harmony:regular": harmonyBrowserOrder,
				"ios:compact":     iosBrowserOrder,
				"ios:regular":     iosBrowserOrder,
			},
			entries: []entryDecl{
				webEntry("core/files.tree", more),
				hostedEntry("core/files.hidden-files", more, "web", "android", "harmony", "ios"),
				webEntry("core/files.touched-only", hidden),
				hostedEntry("core/files.new-folder", more, "web", "harmony", "ios"),
				hostedEntry("core/files.new-text", more, "web", "harmony", "ios"),
				hostedEntry("core/files.upload", pinned, "web", "harmony", "ios").
					recAtBoth("harmony", more).
					recAtBoth("ios", more),
				hostedEntry("core/files.open", more, "web", "harmony"),
				hostedEntry("core/files.download", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/files.rename", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/files.move", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/files.copy-to", more, "web", "harmony", "ios"),
				hostedEntry("core/files.copy-path", pinned, "web", "android", "harmony", "ios").
					recAtBoth("harmony", more).
					recAtBoth("ios", more).
					recAtBoth("android", more),
				hostedEntry("core/files.delete", more, "web", "android", "harmony", "ios"),
				hostedEntry("core/files.open-terminal-here", hidden, "android").hostPreAdoption("android", more),
				hostedEntry("core/files.download-folder-zip", hidden, "android").hostPreAdoption("android", more),
				hostedEntry("core/files.compress", hidden, "android").hostPreAdoption("android", more),
				hostedEntry("core/files.browser-share", hidden, "android").hostPreAdoption("android", more),
			},
		},
		{
			id: "core/files.workspace-tabs", domain: "workspace", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": androidWorkspaceOrder,
				"android:regular": androidWorkspaceOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/files.workspace-browser", pinned, "web", "android", "harmony", "ios").
					recAt("harmony:compact", more).
					recAtBoth("ios", more),
				hostedEntry("core/files.workspace-git", pinned, "web", "android", "harmony", "ios").
					recAt("harmony:compact", more).
					recAtBoth("ios", more),
				webEntry("core/files.workspace-changes", pinned),
				hostedEntry("core/files.workspace-review", pinned, "web", "ios", "android").
					recAtBoth("android", hidden),
				hostedEntry("core/files.git-refresh", pinned, "web", "android", "harmony").
					recAtBoth("harmony", more),
				hostedEntry("core/files.git-history", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/files.git-branches", hidden, "android"),
				hostedEntry("core/files.git-stashes", hidden, "android"),
				hostedEntry("core/files.git-push", hidden, "android"),
				hostedEntry("core/files.git-stage-all", hidden, "android"),
				hostedEntry("core/files.diff-scope", pinned, "web", "ios"),
				webEntry("core/files.diff-view", pinned),
				hostedEntry("core/files.review-commit", pinned, "web", "ios"),
				webEntry("core/files.worktree-menu", more),
			},
		},
		{
			id: "core/terminal.history-and-pane-actions", domain: "workspace", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": androidTerminalOrder,
				"android:regular": androidTerminalOrder,
				"ios:compact":     iosTerminalOrder,
				"ios:regular":     iosTerminalOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/terminal.new", pinned, "web", "android", "harmony", "ios"),
				hostedEntry("core/terminal.history", pinned, "web", "harmony", "ios"),
				hostedEntry("core/terminal.rename-tab", more, "web", "harmony", "ios").
					recAtBoth("harmony", pinned),
				hostedEntry("core/terminal.close-tab", more, "web", "harmony", "ios").
					recAtBoth("harmony", pinned),
				hostedEntry("core/terminal.shortcuts", pinned, "web", "android", "harmony", "ios").
					recAtBoth("android", hidden),
				hostedEntry("core/terminal.wrap", more, "web", "android", "ios").
					recAtBoth("ios", pinned),
				webEntry("core/terminal.files", more),
				hostedEntry("core/terminal.settings", more, "web", "android", "ios").
					recAtBoth("ios", pinned).
					recAtBoth("android", pinned),
				hostedEntry("core/terminal.reconnect", more, "web", "ios").
					recAtBoth("ios", pinned),
				webEntry("core/terminal.pane-actions", more),
				hostedEntry("core/terminal.find", hidden, "android"),
				hostedEntry("core/terminal.line-input", hidden, "android"),
			},
		},
	}
}

func linkPreviewRegionDecls() []regionDecl {
	androidLinkOrder := []assistantwire.UIPlacementID{
		"core/web-and-document-preview.copy-link", "core/web-and-document-preview.open-app",
		"core/web-and-document-preview.open-tab", "core/web-and-document-preview.share",
	}
	return []regionDecl{
		{
			id: "core/web-and-document-preview.toolbar", domain: "workspace", countRule: CountRuleOverflow,
			releasedOrders: map[assistantwire.UIPlacementScope][]assistantwire.UIPlacementID{
				"android:compact": androidLinkOrder,
				"android:regular": androidLinkOrder,
			},
			entries: []entryDecl{
				hostedEntry("core/web-and-document-preview.copy-link", more, "web", "android", "ios"),
				hostedEntry("core/web-and-document-preview.open-tab", pinned, "web", "android", "ios").
					recAtBoth("android", more).
					recAtBoth("ios", more),
				hostedEntry("core/web-and-document-preview.open-app", hidden, "android").hostPreAdoption("android", more),
				hostedEntry("core/web-and-document-preview.share", hidden, "android").hostPreAdoption("android", more),
			},
		},
	}
}
