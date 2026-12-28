package uiplacementscatalog_test

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementscatalog"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestGeneratedFilesAreUpToDate(t *testing.T) {
	files, err := uiplacementscatalog.GeneratedFiles()
	if err != nil {
		t.Fatal(err)
	}
	root := repoRoot(t)
	update := os.Getenv("UPDATE_UI_CATALOG") == "1"
	for _, file := range files {
		full := filepath.Join(root, filepath.FromSlash(file.Path()))
		if update {
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, file.Content(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("%s: %v (run UPDATE_UI_CATALOG=1 go test ./internal/assistant/uiplacements/uiplacementscatalog -run TestGeneratedFilesAreUpToDate)", file.Path(), err)
		}
		if !bytes.Equal(want, file.Content()) {
			t.Errorf("%s is out of date; regenerate with UPDATE_UI_CATALOG=1 go test ./internal/assistant/uiplacements/uiplacementscatalog -run TestGeneratedFilesAreUpToDate", file.Path())
		}
	}
}

func TestCatalogInvariants(t *testing.T) {
	cat := uiplacementscatalog.PublicCatalog()
	if cat.SchemaVersion() != 1 {
		t.Fatalf("schema version = %d, want 1", cat.SchemaVersion())
	}
	regions := cat.Regions()
	if len(regions) == 0 {
		t.Fatal("catalog has no regions")
	}
	seenRegions := map[assistantwire.UIPlacementRegionID]bool{}
	allEntries := map[assistantwire.UIPlacementRegionID]map[assistantwire.UIPlacementID]bool{}
	for _, region := range regions {
		rid := region.RegionID()
		if seenRegions[rid] {
			t.Fatalf("duplicate region %s", rid)
		}
		seenRegions[rid] = true
		if region.Domain() == "" {
			t.Errorf("%s: missing domain", rid)
		}
		entries := map[assistantwire.UIPlacementID]uiplacementscatalog.EntryDef{}
		allEntries[rid] = map[assistantwire.UIPlacementID]bool{}
		for _, entry := range region.Entries() {
			if _, dup := entries[entry.ID()]; dup {
				t.Fatalf("%s: duplicate entry %s", rid, entry.ID())
			}
			entries[entry.ID()] = entry
			allEntries[rid][entry.ID()] = true
		}
		for _, scope := range region.Scopes() {
			sr, _ := region.Scope(scope)
			rel, ok := sr.Released()
			if !ok {
				t.Errorf("%s %s: missing released region state", rid, scope)
				continue
			}
			var supported []assistantwire.UIPlacementID
			for _, entry := range region.Entries() {
				if _, ok := entry.Scope(scope); ok {
					supported = append(supported, entry.ID())
				}
			}
			gotOrder := rel.Order()
			slices.Sort(gotOrder)
			wantSorted := slices.Clone(supported)
			slices.Sort(wantSorted)
			if !slices.Equal(gotOrder, wantSorted) {
				t.Errorf("%s %s: released order %v does not match supported entries %v", rid, scope, rel.Order(), supported)
			}
		}
	}

	// Verify presets reference only real catalog regions and entries.
	for _, preset := range uiplacementscatalog.PublicPresets() {
		for _, bucket := range preset.Overrides {
			regionEntries, ok := allEntries[bucket.RegionID]
			if !ok {
				t.Errorf("preset %s references unknown region %s", preset.ID, bucket.RegionID)
				continue
			}
			for _, entry := range bucket.Entries {
				if !regionEntries[entry.ID] {
					t.Errorf("preset %s references unknown entry %s in %s", preset.ID, entry.ID, bucket.RegionID)
				}
			}
		}
	}

	// The session overview still releases what Web showed before its recommendation. The other two follow theirs since
	// the Standard template (#44011).
	header, ok := cat.Region(uiplacementscatalog.ConversationHeader)
	if !ok {
		t.Fatal("missing conversation header region")
	}
	for _, entry := range header.Entries() {
		switch entry.ID() {
		case uiplacementscatalog.ConversationLocate, uiplacementscatalog.ConversationOverview, uiplacementscatalog.ConversationNewChat:
			se, ok := entry.Scope("web:compact")
			want := assistantwire.UIPlacementVisibilityMore
			if entry.ID() == uiplacementscatalog.ConversationOverview {
				want = assistantwire.UIPlacementVisibilityPinned
			}
			if !ok || se.Released().Visibility() != want || se.Recommended().Visibility() != assistantwire.UIPlacementVisibilityMore {
				t.Errorf("%s web:compact = %+v, want released=%s recommended=more", entry.ID(), se, want)
			}
		}
	}
}

func TestReleasedForHostMatchesDecoderContractForAllFiveHosts(t *testing.T) {
	source := uiplacementscatalog.DefaultReleasedSource()
	editable := func(v assistantwire.UIPlacementVisibility) bool {
		return v == assistantwire.UIPlacementVisibilityPinned ||
			v == assistantwire.UIPlacementVisibilityMore ||
			v == assistantwire.UIPlacementVisibilityHidden
	}
	for _, host := range assistantwire.UIPlacementHosts {
		buckets := source.ReleasedForHost(host)
		if len(buckets) == 0 {
			t.Fatalf("host %s returned empty released buckets", host)
		}
		type targetKey struct {
			scope  assistantwire.UIPlacementScope
			region assistantwire.UIPlacementRegionID
			mount  assistantwire.UIPlacementMountID
		}
		seenTargets := map[targetKey]bool{}
		for _, b := range buckets {
			if b.Scope == "" || b.RegionID == "" {
				t.Fatalf("host %s: empty scope or region in bucket %+v", host, b)
			}
			tk := targetKey{scope: b.Scope, region: b.RegionID, mount: b.Mount}
			if seenTargets[tk] {
				t.Fatalf("host %s: duplicate released bucket for %+v", host, tk)
			}
			seenTargets[tk] = true
			if !b.CountRule.Valid() {
				t.Fatalf("host %s %+v: invalid count_rule %q", host, tk, b.CountRule)
			}
			if b.Limit != nil && *b.Limit < 0 {
				t.Fatalf("host %s %+v: negative limit %d", host, tk, *b.Limit)
			}
			if b.Indent != nil {
				if !b.Indent.Anchor.Valid() {
					t.Fatalf("host %s %+v: invalid indent anchor %q", host, tk, b.Indent.Anchor)
				}
				if b.Indent.HeadingUnits != nil && *b.Indent.HeadingUnits < 0 {
					t.Fatalf("host %s %+v: negative heading_units", host, tk)
				}
				if b.Indent.RowUnits != nil && *b.Indent.RowUnits < 0 {
					t.Fatalf("host %s %+v: negative row_units", host, tk)
				}
			}
			seenEntries := map[assistantwire.UIPlacementID]bool{}
			for _, e := range b.Entries {
				if e.ID == "" || seenEntries[e.ID] {
					t.Fatalf("host %s %+v: empty or duplicate entry %q", host, tk, e.ID)
				}
				seenEntries[e.ID] = true
				if !editable(e.Visibility) {
					t.Fatalf("host %s %+v %s: non-editable visibility %q", host, tk, e.ID, e.Visibility)
				}
				if e.Source != assistantwire.UIPlacementResolvedSourceReleased {
					t.Fatalf("host %s %+v %s: source = %q, want released", host, tk, e.ID, e.Source)
				}
			}
		}
		if host == assistantwire.UIPlacementHostWeb {
			// Verify multi-mount buckets on core/message.more (desktop vs context vs side, no unmounted bucket).
			var foundDesktop, foundContext, foundSide, foundUnmounted bool
			for _, b := range buckets {
				if b.Scope == "web:regular" && b.RegionID == "core/message.more" {
					switch b.Mount {
					case "":
						foundUnmounted = true
					case "desktop":
						foundDesktop = true
						for _, e := range b.Entries {
							if e.ID == "core/message.promote-side-question" && e.Visibility != assistantwire.UIPlacementVisibilityPinned {
								t.Errorf("desktop promote-side-question = %q, want pinned", e.Visibility)
							}
							if e.ID == "core/message.send-to-parent" && e.Visibility != assistantwire.UIPlacementVisibilityPinned {
								t.Errorf("desktop send-to-parent = %q, want pinned", e.Visibility)
							}
						}
					case "context":
						foundContext = true
						for _, e := range b.Entries {
							if e.ID == "core/message.promote-side-question" && e.Visibility != assistantwire.UIPlacementVisibilityHidden {
								t.Errorf("context promote-side-question = %q, want hidden", e.Visibility)
							}
							if e.ID == "core/message.send-to-parent" && e.Visibility != assistantwire.UIPlacementVisibilityMore {
								t.Errorf("context send-to-parent = %q, want more", e.Visibility)
							}
						}
					case "side":
						foundSide = true
					}
				}
			}
			if !foundDesktop || !foundContext || !foundSide || foundUnmounted {
				t.Errorf("core/message.more mounts: desktop=%v context=%v side=%v unmounted=%v, want true/true/true/false",
					foundDesktop, foundContext, foundSide, foundUnmounted)
			}
		}
		for _, b := range buckets {
			if b.Mount == "pre_adoption" || b.Mount == "fixed" {
				t.Errorf("host %s %s %s: governance-only mount %q must never appear in ReleasedForHost", host, b.Scope, b.RegionID, b.Mount)
			}
			if b.Limit != nil {
				if !(host == assistantwire.UIPlacementHostWeb && b.RegionID == "core/navigation.sidebar-conversations" && *b.Limit == 5) {
					t.Errorf("host %s %s %s: unexpected released limit %d (only web sidebar-conversations has released limit 5)",
						host, b.Scope, b.RegionID, *b.Limit)
				}
			}
		}
	}
	if got := source.ReleasedForHost("unknown"); got != nil {
		t.Errorf("unknown host returned %d buckets, want nil", len(got))
	}
}

func TestReleasedForHostMatchesFreshUnadoptedReality(t *testing.T) {
	source := uiplacementscatalog.DefaultReleasedSource()
	findBucket := func(buckets []assistantwire.UIPlacementResolvedBucket, scope assistantwire.UIPlacementScope, region assistantwire.UIPlacementRegionID, mount assistantwire.UIPlacementMountID) assistantwire.UIPlacementResolvedBucket {
		t.Helper()
		for _, b := range buckets {
			if b.Scope == scope && b.RegionID == region && b.Mount == mount {
				return b
			}
		}
		t.Fatalf("missing bucket %s %s mount=%q", scope, region, mount)
		return assistantwire.UIPlacementResolvedBucket{}
	}
	visMap := func(b assistantwire.UIPlacementResolvedBucket) map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility {
		out := make(map[assistantwire.UIPlacementID]assistantwire.UIPlacementVisibility, len(b.Entries))
		for _, e := range b.Entries {
			out[e.ID] = e.Visibility
		}
		return out
	}

	web := source.ReleasedForHost(assistantwire.UIPlacementHostWeb)

	// 1. Desktop conversation header: 4 pinned buttons in BUNDLED_HEADER_ORDER, no released limit.
	headerReg := findBucket(web, "web:regular", uiplacementscatalog.ConversationHeader, "")
	if headerReg.Limit != nil {
		t.Errorf("web:regular conversation.header limit = %d, want nil", *headerReg.Limit)
	}
	var pinnedHeader []assistantwire.UIPlacementID
	for _, e := range headerReg.Entries {
		if e.Visibility == assistantwire.UIPlacementVisibilityPinned {
			pinnedHeader = append(pinnedHeader, e.ID)
		}
	}
	wantPinnedHeader := []assistantwire.UIPlacementID{
		uiplacementscatalog.ConversationLocate,
		uiplacementscatalog.ConversationOverview,
		uiplacementscatalog.ConversationFiles,
		uiplacementscatalog.ConversationTasks,
	}
	if !slices.Equal(pinnedHeader, wantPinnedHeader) {
		t.Errorf("web:regular conversation.header pinned = %v, want %v", pinnedHeader, wantPinnedHeader)
	}

	// 2. Sidebar conversations: Web released limit 5 (RECENT_DEFAULT), non-Web hosts have no released limit.
	for _, scope := range []assistantwire.UIPlacementScope{"web:compact", "web:regular"} {
		sb := findBucket(web, scope, "core/navigation.sidebar-conversations", "")
		if sb.Limit == nil || *sb.Limit != 5 {
			t.Errorf("%s sidebar-conversations limit = %v, want 5", scope, sb.Limit)
		}
	}

	// 3. Sidebar Agents section: pre-adoption archives and mark-all-seen are pinned unmounted.
	agents := findBucket(web, "web:regular", "core/navigation.sidebar-agents", "")
	if agents.Limit != nil {
		t.Errorf("web:regular sidebar-agents limit = %d, want nil", *agents.Limit)
	}
	agentsVis := visMap(agents)
	for _, id := range []assistantwire.UIPlacementID{"core/navigation.sidebar-agents-archives", "core/navigation.sidebar-agents-mark-all-seen"} {
		if agentsVis[id] != assistantwire.UIPlacementVisibilityPinned {
			t.Errorf("sidebar-agents %s = %q, want pinned", id, agentsVis[id])
		}
	}

	// 4. Tasks detail toolbar: pre-adoption overflow actions are "more" unmounted.
	taskDetail := findBucket(web, "web:regular", "core/tasks.detail-toolbar", "")
	taskVis := visMap(taskDetail)
	for _, id := range []assistantwire.UIPlacementID{
		"core/tasks.split", "core/tasks.merge", "core/tasks.parent", "core/tasks.subtask",
		"core/tasks.trace", "core/tasks.add-gate", "core/tasks.add-decision", "core/tasks.external-run",
	} {
		if taskVis[id] != assistantwire.UIPlacementVisibilityMore {
			t.Errorf("tasks.detail-toolbar %s = %q, want more", id, taskVis[id])
		}
	}

	// 5. Schedules attention: pre-adoption actions are "pinned" unmounted.
	sched := findBucket(web, "web:regular", "core/schedules.attention", "")
	schedVis := visMap(sched)
	for _, id := range []assistantwire.UIPlacementID{
		"core/schedules.attention-open-chat", "core/schedules.attention-discuss-main",
		"core/schedules.attention-mark-handled", "core/schedules.attention-mark-seen",
		"core/schedules.attention-toggle-quiet",
	} {
		if schedVis[id] != assistantwire.UIPlacementVisibilityPinned {
			t.Errorf("schedules.attention %s = %q, want pinned", id, schedVis[id])
		}
	}

	// 6. Mobile tab bar: no released limit, protected_total rule, phone-external-chats pinned & phone-messages hidden.
	tabBar := findBucket(web, "web:compact", uiplacementscatalog.MobileTabBar, "")
	if tabBar.Limit != nil {
		t.Errorf("mobile-tab-bar limit = %d, want nil", *tabBar.Limit)
	}
	if tabBar.CountRule != assistantwire.UIPlacementCountRuleProtectedTotal {
		t.Errorf("mobile-tab-bar count_rule = %q, want protected_total", tabBar.CountRule)
	}
	tabVis := visMap(tabBar)
	if tabVis[uiplacementscatalog.PhoneMessages] != assistantwire.UIPlacementVisibilityHidden ||
		tabVis["core/navigation.phone-external-chats"] != assistantwire.UIPlacementVisibilityPinned {
		t.Errorf("mobile-tab-bar vis = %v, want phone-messages=hidden phone-external-chats=pinned", tabVis)
	}

	// 7. Composer status-bar & trailing-actions count_rule = overflow, voice call is pinned unmounted.
	statusBar := findBucket(web, "web:regular", "core/composer.status-bar", "")
	if statusBar.CountRule != assistantwire.UIPlacementCountRuleOverflow {
		t.Errorf("composer.status-bar count_rule = %q, want overflow", statusBar.CountRule)
	}
	trailing := findBucket(web, "web:regular", "core/composer.trailing-actions", "")
	if trailing.CountRule != assistantwire.UIPlacementCountRuleOverflow {
		t.Errorf("composer.trailing-actions count_rule = %q, want overflow", trailing.CountRule)
	}
	if visMap(trailing)["module/voice/call"] != assistantwire.UIPlacementVisibilityPinned {
		t.Errorf("composer.trailing-actions module/voice/call = %q, want pinned", visMap(trailing)["module/voice/call"])
	}

	// 8. core/message.more: exactly 3 mounts (desktop, context, side) and no unmounted bucket.
	for _, scope := range []assistantwire.UIPlacementScope{"web:compact", "web:regular"} {
		desktop := visMap(findBucket(web, scope, "core/message.more", "desktop"))
		context := visMap(findBucket(web, scope, "core/message.more", "context"))
		side := visMap(findBucket(web, scope, "core/message.more", "side"))
		if desktop["core/message.send-to-parent"] != assistantwire.UIPlacementVisibilityPinned ||
			desktop["core/message.promote-side-question"] != assistantwire.UIPlacementVisibilityPinned ||
			desktop["core/message.pick-for-forward"] != assistantwire.UIPlacementVisibilityHidden {
			t.Errorf("%s message.more desktop = %v", scope, desktop)
		}
		if context["core/message.send-to-parent"] != assistantwire.UIPlacementVisibilityMore ||
			context["core/message.promote-side-question"] != assistantwire.UIPlacementVisibilityHidden ||
			context["core/message.pick-for-forward"] != assistantwire.UIPlacementVisibilityMore {
			t.Errorf("%s message.more context = %v", scope, context)
		}
		if side["core/message.send-to-parent"] != assistantwire.UIPlacementVisibilityMore ||
			side["core/message.promote-side-question"] != assistantwire.UIPlacementVisibilityHidden ||
			side["core/message.pick-for-forward"] != assistantwire.UIPlacementVisibilityHidden {
			t.Errorf("%s message.more side = %v", scope, side)
		}
	}

	// 9. Native pre-adoption visibility (Android 9, iOS 11, Harmony 7) is projected directly unmounted.
	android := source.ReleasedForHost(assistantwire.UIPlacementHostAndroid)
	if visMap(findBucket(android, "android:compact", "core/agents.row-menu", ""))["core/agents.row-share"] != assistantwire.UIPlacementVisibilityMore {
		t.Error("android core/agents.row-share must release as more")
	}
	if visMap(findBucket(android, "android:compact", "core/files.browser-toolbar", ""))["core/files.open-terminal-here"] != assistantwire.UIPlacementVisibilityMore {
		t.Error("android core/files.open-terminal-here must release as more")
	}
	ios := source.ReleasedForHost(assistantwire.UIPlacementHostIos)
	if visMap(findBucket(ios, "ios:compact", "core/composer.actions", ""))["module/voice/call"] != assistantwire.UIPlacementVisibilityPinned {
		t.Error("ios module/voice/call must release as pinned")
	}
	if visMap(findBucket(ios, "ios:compact", "core/message.footer", ""))["core/message.select-messages"] != assistantwire.UIPlacementVisibilityMore {
		t.Error("ios core/message.select-messages must release as more")
	}
	if visMap(findBucket(ios, "ios:compact", "core/model.agy-accounts", ""))["core/model.agy-manage-accounts"] != assistantwire.UIPlacementVisibilityPinned {
		t.Error("ios core/model.agy-manage-accounts must release as pinned")
	}
	harmony := source.ReleasedForHost(assistantwire.UIPlacementHostHarmony)
	if visMap(findBucket(harmony, "harmony:compact", "core/message.footer", ""))["core/message.ask-on-side"] != assistantwire.UIPlacementVisibilityMore {
		t.Error("harmony core/message.ask-on-side must release as more")
	}
	if visMap(findBucket(harmony, "harmony:compact", "core/composer.actions", ""))["core/composer.mention"] != assistantwire.UIPlacementVisibilityMore {
		t.Error("harmony core/composer.mention must release as more")
	}
}

func TestPlanningSeamsComeFromCatalog(t *testing.T) {
	source := uiplacementscatalog.DefaultReleasedSource()
	fold := source.LegacyFoldTarget()
	if fold == nil || fold.Scope != "global" || fold.RegionID != uiplacementscatalog.MessageProcessBlocks || fold.ID != uiplacementscatalog.MessageBackgroundActivity {
		t.Fatalf("unexpected legacy fold target: %+v", fold)
	}
	if got := source.PresetGlobalEntries(uiplacementscatalog.CompactFocusPresetID); !slices.Equal(got, []assistantwire.UIPlacementID{uiplacementscatalog.MessageBackgroundActivity}) {
		t.Fatalf("compact_focus global entries = %+v, want [%s]", got, uiplacementscatalog.MessageBackgroundActivity)
	}
	globalPreset := source.PresetGlobalTargets(uiplacementscatalog.CompactFocusPresetID)
	if !slices.Equal(globalPreset, []assistantwire.UIPlacementTarget{*fold}) {
		t.Fatalf("compact_focus global targets = %+v, want [%+v]", globalPreset, *fold)
	}
	if got := source.ProtectedEntries(); len(got) != 0 {
		t.Fatalf("protected entries = %+v, want empty (answer-body is visibility-locked, not immovable)", got)
	}
	wantLocked := []assistantwire.UIPlacementTarget{{
		Scope:    "global",
		RegionID: uiplacementscatalog.MessageProcessBlocks,
		ID:       "core/message.answer-body",
	}}
	if got := source.VisibilityLockedEntries(); !slices.Equal(got, wantLocked) {
		t.Fatalf("visibility-locked entries = %+v, want %+v", got, wantLocked)
	}
}

func TestPublicCatalogCachedAndReleasedBucketsIsolated(t *testing.T) {
	cat1 := uiplacementscatalog.PublicCatalog()
	cat2 := uiplacementscatalog.PublicCatalog()
	if !reflect.DeepEqual(cat1.Regions(), cat2.Regions()) {
		t.Fatal("repeated PublicCatalog calls diverged")
	}

	// Mutating slices returned by Catalog/RegionDef/RegionScopeState accessors must not affect subsequent reads.
	regions := cat1.Regions()
	if len(regions) == 0 {
		t.Fatal("PublicCatalog returned no regions")
	}
	firstRegionID := regions[0].RegionID()
	regions[0] = uiplacementscatalog.RegionDef{}
	if got := uiplacementscatalog.PublicCatalog().Regions()[0].RegionID(); got != firstRegionID {
		t.Fatalf("mutating Regions() slice corrupted cached catalog: got %q, want %q", got, firstRegionID)
	}

	// Repeated ReleasedForHost calls return equal results, and mutating returned buckets, entries, limits, or
	// indents must not leak into subsequent calls.
	for _, host := range assistantwire.UIPlacementHosts {
		before := uiplacementscatalog.ReleasedForHost(host)
		again := uiplacementscatalog.ReleasedForHost(host)
		if !reflect.DeepEqual(before, again) {
			t.Fatalf("host %s repeated ReleasedForHost calls diverged", host)
		}
		for i := range again {
			if len(again[i].Entries) > 0 {
				again[i].Entries[0].Visibility = assistantwire.UIPlacementVisibilityHidden
				again[i].Entries[0].ID = "core/mutated.entry"
			}
			if again[i].Limit != nil {
				*again[i].Limit = 999
			}
			if again[i].Indent != nil {
				if again[i].Indent.HeadingUnits != nil {
					*again[i].Indent.HeadingUnits = 12
				}
				again[i].Indent.Anchor = assistantwire.UIPlacementIndentAnchorDot
			}
			again[i].Scope = "mutated:regular"
		}
		after := uiplacementscatalog.ReleasedForHost(host)
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("host %s mutating returned ReleasedForHost buckets affected subsequent call", host)
		}
	}
}

func TestOrderGroupsCatalogDeclarations(t *testing.T) {
	source := uiplacementscatalog.DefaultReleasedSource()
	groups := source.OrderGroups()
	want := map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID{
		"core/navigation.sidebar-conversations": {
			{
				"core/navigation.conversation-display",
				"core/navigation.conversation-create",
			},
			{
				"core/navigation.conversation-pinned-section",
				"core/navigation.conversation-tag-groups",
				"core/navigation.conversation-waiting-section",
				"core/navigation.conversation-recent-section",
			},
		},
		"core/navigation.sidebar-hover-card": {
			{
				"core/navigation.hover-activity",
				"core/navigation.hover-machine",
				"core/navigation.hover-workspace",
				"core/navigation.hover-branch",
				"core/navigation.hover-source",
				"core/navigation.hover-todo",
			},
		},
		uiplacementscatalog.MessageProcessBlocks: {
			{
				"core/message.turn-memory",
				"core/message.thinking-block",
				"core/message.work-steps",
				"core/message.answer-body",
				"core/message.turn-sources",
				"core/message.turn-changes",
			},
		},
	}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("OrderGroups() = %+v, want %+v", groups, want)
	}
	if !reflect.DeepEqual(uiplacementscatalog.OrderGroups(), want) {
		t.Fatal("package OrderGroups() diverged from ReleasedSource.OrderGroups()")
	}

	// Ungrouped regions return nil OrderGroups().
	cat := uiplacementscatalog.PublicCatalog()
	if reg, ok := cat.Region(uiplacementscatalog.ConversationHeader); !ok || reg.OrderGroups() != nil {
		t.Fatalf("ConversationHeader OrderGroups() = %+v (ok=%v), want nil", reg.OrderGroups(), ok)
	}

	// Mutating returned map or slices must not leak into subsequent calls.
	groups["core/navigation.sidebar-conversations"][0][0] = "core/mutated.entry"
	delete(groups, uiplacementscatalog.MessageProcessBlocks)
	if after := source.OrderGroups(); !reflect.DeepEqual(after, want) {
		t.Fatalf("mutating OrderGroups() leaked into subsequent call: %+v", after)
	}
}
