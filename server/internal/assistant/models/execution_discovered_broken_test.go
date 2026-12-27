package models

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// plainSettingStore hides SettingsPrefixStore so tests exercise the per-key fallback path too.
type plainSettingStore struct {
	platform.Store
}

// brokenValueHost drives discovered opt-in seeding, health pruning, and pick pruning against MemStore
// with selectable SettingsPrefixStore support and realistic assistant settings decoding.
type brokenValueHost struct {
	*healthCleanupHost
	usePrefix bool
	tasks     []assistantwire.TaskView
	cleared   []string
}

func (h *brokenValueHost) Store() platform.Store {
	if h.usePrefix {
		return h.MemStore()
	}
	return plainSettingStore{h.MemStore()}
}

func (h *brokenValueHost) TaskViews(context.Context) []assistantwire.TaskView {
	return slices.Clone(h.tasks)
}

func (h *brokenValueHost) SavedLauncher(ctx context.Context) (string, bool) {
	var v rootSettings
	if _, err := h.Store().Setting(ctx, settings.ProfileKey, &v); err != nil {
		return "", false
	}
	return v.Launcher, true
}

func (h *brokenValueHost) LogicalUpdatePick(_ context.Context, sid string, _ func(ModelPick, bool) (*ModelPick, bool)) (bool, error) {
	h.cleared = append(h.cleared, sid)
	return true, errors.New("noted, not cleared")
}

func seedBrokenTestInventory(t *testing.T, mem *platformtest.MemStore, launchers []proto.Launcher) {
	t.Helper()
	ctx := t.Context()
	if err := mem.PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{"box-a": launchers}); err != nil {
		t.Fatal(err)
	}
	recs := make([]LauncherHealth, 0, len(launchers))
	picks := make(map[string]ModelPick, len(launchers))
	for _, l := range launchers {
		recs = append(recs, LauncherHealth{
			Machine:   "box-a",
			Launcher:  l.Name,
			Agent:     l.Agent,
			State:     HealthFailing,
			Kind:      ErrKindAuth,
			Error:     "refused",
			CheckedAt: time.Now(),
		})
		picks["s-"+l.Name] = ModelPick{MachineID: "box-a", Launcher: l.Name}
	}
	if err := mem.PutSetting(ctx, LaunchersHealthKey, HealthStore{Records: recs}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, ModelPicksKey, picks); err != nil {
		t.Fatal(err)
	}
}

func healthRecordNames(records []LauncherHealth) []string {
	out := make([]string, 0, len(records))
	for _, r := range records {
		out = append(out, r.Launcher)
	}
	slices.Sort(out)
	return out
}

func assertDiscoveredNotPersisted(t *testing.T, mem *platformtest.MemStore) {
	t.Helper()
	if raw, ok := mem.Raw(discoveredOptInKey); ok {
		t.Fatalf("execution.discovered_opt_in was persisted prematurely: %s", string(raw))
	}
}

func TestBrokenModelProfilesKeepActiveToolsAndSkipPruning(t *testing.T) {
	launchers := []proto.Launcher{
		{Name: "work-shell", Source: "zshrc"},
		{Name: "dsh", Agent: "dsh", Source: "dsh"},
		{Name: "pi-web", Agent: "pi", Source: "pi-files"},
		{Name: "provider-a", Agent: "dsh", Source: "dsh"},
		{Name: "embedded-rt", Agent: "dsh", Source: "embedded-rt"},
		{Name: "pi", Agent: "pi", Source: "zshrc"},
	}
	allNames := []string{"dsh", "embedded-rt", "pi", "pi-web", "provider-a", "work-shell"}

	cases := []struct {
		name           string
		rawProfiles    string
		wantAllowed    []string
		wantDisallowed []string
	}{
		{
			name:           "corrupt_json_syntax",
			rawProfiles:    `{"profiles": [`,
			wantAllowed:    []string{"work-shell"},
			wantDisallowed: []string{"dsh", "pi-web", "provider-a", "embedded-rt", "pi"},
		},
		{
			name:           "wrong_top_level_type",
			rawProfiles:    `["not-an-object"]`,
			wantAllowed:    []string{"work-shell"},
			wantDisallowed: []string{"dsh", "pi-web", "provider-a", "embedded-rt", "pi"},
		},
		{
			name:           "non_array_profiles_field",
			rawProfiles:    `{"revision":1,"profiles":"corrupt"}`,
			wantAllowed:    []string{"work-shell"},
			wantDisallowed: []string{"dsh", "pi-web", "provider-a", "embedded-rt", "pi"},
		},
		{
			name: "broken_sibling_and_partial_profile",
			rawProfiles: `{
				"revision": 2,
				"profiles": [
					{
						"id": "good",
						"name": "Good",
						"purposes": {"assistant": {"provider": "launcher.dsh"}},
						"tiers": {"dev": {"launcher": "pi-web"}}
					},
					{
						"id": "half-broken",
						"updated_at": "not-a-timestamp",
						"purposes": {
							"agent.new": {"provider": "launcher.provider-a", "effort": 123},
							"kb": "corrupt-binding"
						},
						"tiers": {
							"core": {
								"launcher": "embedded-rt",
								"readonly": "not-a-bool",
								"candidates": ["bad-candidate"]
							},
							"broken": 42
						}
					},
					"not-a-profile"
				]
			}`,
			wantAllowed:    []string{"work-shell", "dsh", "pi-web", "provider-a", "embedded-rt"},
			wantDisallowed: []string{"pi"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			h := &brokenValueHost{healthCleanupHost: newHealthCleanupHost(t), usePrefix: true}
			mem := h.MemStore()
			seedBrokenTestInventory(t, mem, launchers)
			if err := mem.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
				Revision: 1,
				Binding:  assistantwire.ModelBinding{Provider: LauncherProvider("work-shell")},
			}); err != nil {
				t.Fatal(err)
			}
			mem.SetRaw(ModelProfilesKey, []byte(tc.rawProfiles))
			c := New(h)

			byName := map[string]proto.Launcher{}
			for _, l := range launchers {
				byName[l.Name] = l
			}
			for _, name := range tc.wantAllowed {
				if !c.IsDiscoveredAllowed(ctx, "box-a", byName[name]) {
					t.Errorf("IsDiscoveredAllowed(%q) = false while model_profiles is broken, want true", name)
				}
			}
			for _, name := range tc.wantDisallowed {
				if c.IsDiscoveredAllowed(ctx, "box-a", byName[name]) {
					t.Errorf("IsDiscoveredAllowed(%q) = true while unreferenced, want false", name)
				}
			}

			view := c.DiscoveredToolsView(ctx, "box-a")
			enabledInView := map[string]bool{}
			for _, tv := range view.Tools {
				enabledInView[tv.Launcher] = tv.Enabled
			}
			for _, name := range tc.wantAllowed {
				if !enabledInView[name] {
					t.Errorf("DiscoveredToolsView(%q).Enabled = false, want true", name)
				}
			}
			for _, name := range tc.wantDisallowed {
				if enabledInView[name] {
					t.Errorf("DiscoveredToolsView(%q).Enabled = true, want false", name)
				}
			}

			assertDiscoveredNotPersisted(t, mem)

			// Health records and conversation picks must stay intact while model_profiles is broken.
			if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, allNames) {
				t.Errorf("HealthRecords while model_profiles is broken = %v, want %v", got, allNames)
			}
			var storedHealth HealthStore
			if _, err := mem.Setting(ctx, LaunchersHealthKey, &storedHealth); err != nil || !slices.Equal(healthRecordNames(storedHealth.Records), allNames) {
				t.Errorf("stored health while model_profiles is broken = %v (%v), want %v", healthRecordNames(storedHealth.Records), err, allNames)
			}
			c.pruneDisallowedModelPicks(ctx, "*")
			if len(h.cleared) != 0 {
				t.Errorf("pruneDisallowedModelPicks cleared %v while model_profiles is broken, want none", h.cleared)
			}
			assertDiscoveredNotPersisted(t, mem)

			// CheckMachine must also keep health records while model_profiles is broken.
			h.standalone = true
			dev := assistantwire.Device{ID: "box-a", Name: "box-a", Reachable: true}
			h.SetDevices(dev)
			h.HandleCalls(launchersOnly([]proto.Launcher{{Name: "codex", Agent: "codex", Source: "path"}, byName["work-shell"]}))
			c.CheckMachine(ctx, dev, HealthConfig{}, false, "")
			if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, allNames) {
				t.Errorf("HealthRecords after CheckMachine while broken = %v, want %v", got, allNames)
			}
			assertDiscoveredNotPersisted(t, mem)

			// Repair model_profiles: seeding must now persist and include the repaired profile's tool.
			repaired := ModelProfiles{
				Revision: 3,
				Profiles: []ModelProfile{{
					ID:   "repaired",
					Name: "Repaired",
					Tiers: map[string]ModelTier{
						"dev": {Launcher: "provider-a"},
					},
				}},
			}
			if err := mem.PutSetting(ctx, ModelProfilesKey, repaired); err != nil {
				t.Fatal(err)
			}
			wantAfterRepair := []string{"provider-a", "work-shell"}
			if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, wantAfterRepair) {
				t.Errorf("HealthRecords after repair = %v, want %v", got, wantAfterRepair)
			}
			var persisted discoveredOptInStore
			if found, err := mem.Setting(ctx, discoveredOptInKey, &persisted); err != nil || !found || !persisted.Initialized {
				t.Fatalf("discovered_opt_in after repair = found:%v err:%v store:%+v", found, err, persisted)
			}
			if !c.IsDiscoveredAllowed(ctx, "box-a", byName["provider-a"]) || !c.IsDiscoveredAllowed(ctx, "box-a", byName["work-shell"]) {
				t.Errorf("expected repaired provider-a and healthy work-shell to stay allowed after seeding")
			}
			if c.IsDiscoveredAllowed(ctx, "box-a", byName["pi"]) {
				t.Errorf("expected unreferenced pi to stay disallowed after seeding")
			}
		})
	}
}

func TestBrokenAssistantSettingsKeepActiveToolsAndSkipPruning(t *testing.T) {
	cases := []struct {
		name           string
		rawAssistant   string
		expectAsstTool bool
		repairedTool   string
	}{
		{
			name:           "corrupt_json_syntax",
			rawAssistant:   `{"launcher":`,
			expectAsstTool: false,
			repairedTool:   "embedded-rt",
		},
		{
			name:           "wrong_launcher_type",
			rawAssistant:   `{"launcher": 42}`,
			expectAsstTool: false,
			repairedTool:   "embedded-rt",
		},
		{
			name:           "partially_broken_sibling_field",
			rawAssistant:   `{"launcher":"embedded-rt","collaboration_roles":"not-a-bool"}`,
			expectAsstTool: true,
			repairedTool:   "embedded-rt",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s, f := discoveredTestService(t)
			mem := f.Store().(*platformtest.MemStore)
			if err := mem.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
				Revision: 1,
				Binding:  assistantwire.ModelBinding{Provider: LauncherProvider("work-shell")},
			}); err != nil {
				t.Fatal(err)
			}
			if err := mem.PutSetting(ctx, LaunchersHealthKey, HealthStore{
				Records: []LauncherHealth{
					{Machine: "box-a", Launcher: "work-shell", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "refused", CheckedAt: time.Now()},
					{Machine: "box-a", Launcher: "embedded-rt", Agent: "dsh", State: HealthFailing, Kind: ErrKindAuth, Error: "refused", CheckedAt: time.Now()},
					{Machine: "box-a", Launcher: "pi", Agent: "pi", State: HealthFailing, Kind: ErrKindAuth, Error: "refused", CheckedAt: time.Now()},
				},
			}); err != nil {
				t.Fatal(err)
			}
			if err := mem.PutSetting(ctx, ModelPicksKey, map[string]ModelPick{
				"side-work":     {MachineID: "box-a", Launcher: "work-shell"},
				"side-embedded": {MachineID: "box-a", Launcher: "embedded-rt"},
				"side-pi":       {MachineID: "box-a", Launcher: "pi"},
			}); err != nil {
				t.Fatal(err)
			}

			// Corrupt assistant setting and clear serviceHost's settings cache.
			mem.SetRaw(settings.ProfileKey, []byte(tc.rawAssistant))
			f.prefs.Store(&settingsBook{})

			workShell := proto.Launcher{Name: "work-shell", Source: "zshrc"}
			embeddedRT := proto.Launcher{Name: "embedded-rt", Agent: "dsh", Source: "embedded-rt"}
			piTool := proto.Launcher{Name: "pi", Agent: "pi", Source: "zshrc"}

			if !s.IsDiscoveredAllowed(ctx, "box-a", workShell) {
				t.Errorf("healthy work-shell must stay allowed while assistant setting is broken")
			}
			if got := s.IsDiscoveredAllowed(ctx, "box-a", embeddedRT); got != tc.expectAsstTool {
				t.Errorf("IsDiscoveredAllowed(embedded-rt) = %v, want %v", got, tc.expectAsstTool)
			}
			if s.IsDiscoveredAllowed(ctx, "box-a", piTool) {
				t.Errorf("unreferenced pi must stay disallowed while assistant setting is broken")
			}

			// Single-entry PUT must refuse to freeze an incomplete list.
			rec := httptest.NewRecorder()
			f.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/execution/discovered",
				strings.NewReader(`{"machine":"box-a","source":"zshrc","launcher":"pi","enabled":true}`)))
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), i18n.T(i18n.Default, "assistant-execution.err_opt_in_unread")) {
				t.Fatalf("PUT while assistant setting is broken: %d %s", rec.Code, rec.Body.String())
			}

			// Health records and picks must stay untouched while assistant setting is broken.
			wantAll := []string{"embedded-rt", "pi", "work-shell"}
			if got := healthRecordNames(s.HealthRecords(ctx, "", "")); !slices.Equal(got, wantAll) {
				t.Errorf("HealthRecords while assistant setting is broken = %v, want %v", got, wantAll)
			}
			s.pruneDisallowedModelPicks(ctx, "*")
			var storedPicks map[string]ModelPick
			if _, err := mem.Setting(ctx, ModelPicksKey, &storedPicks); err != nil || len(storedPicks) != 3 {
				t.Errorf("ModelPicks while assistant setting is broken = %+v (%v), want all 3 kept", storedPicks, err)
			}
			assertDiscoveredNotPersisted(t, mem)

			// Repair assistant setting: seeding persists both work-shell and embedded-rt, pruning only pi.
			if err := mem.PutSetting(ctx, settings.ProfileKey, rootSettings{Launcher: tc.repairedTool}); err != nil {
				t.Fatal(err)
			}
			f.prefs.Store(&settingsBook{})

			wantRepaired := []string{"embedded-rt", "work-shell"}
			if got := healthRecordNames(s.HealthRecords(ctx, "", "")); !slices.Equal(got, wantRepaired) {
				t.Errorf("HealthRecords after assistant repair = %v, want %v", got, wantRepaired)
			}
			if !s.IsDiscoveredAllowed(ctx, "box-a", embeddedRT) || !s.IsDiscoveredAllowed(ctx, "box-a", workShell) {
				t.Errorf("expected repaired embedded-rt and healthy work-shell to be allowed")
			}
			if s.IsDiscoveredAllowed(ctx, "box-a", piTool) {
				t.Errorf("expected unreferenced pi to remain disallowed after repair")
			}
			var persisted discoveredOptInStore
			if found, err := mem.Setting(ctx, discoveredOptInKey, &persisted); err != nil || !found || !persisted.Initialized {
				t.Fatalf("discovered_opt_in after repair = found:%v err:%v store:%+v", found, err, persisted)
			}
		})
	}
}

func TestBrokenModelRecordMixedWithHealthyKeepsToolsAndProtectsTool(t *testing.T) {
	launchers := []proto.Launcher{
		{Name: "work-shell", Source: "zshrc"},
		{Name: "dsh", Agent: "dsh", Source: "dsh"},
		{Name: "broken-tool", Agent: "dsh", Source: "dsh"},
		{Name: "other-tool", Agent: "pi", Source: "zshrc"},
	}
	allNames := []string{"broken-tool", "dsh", "other-tool", "work-shell"}
	byName := map[string]proto.Launcher{}
	for _, l := range launchers {
		byName[l.Name] = l
	}

	cases := []struct {
		name             string
		rawBrokenRecord  string
		expectSalvagedOn bool
	}{
		{
			name:             "corrupt_json_syntax",
			rawBrokenRecord:  `{"binding":`,
			expectSalvagedOn: false,
		},
		{
			name:             "corrupt_binding_type",
			rawBrokenRecord:  `{"revision":1,"binding":"not-an-object"}`,
			expectSalvagedOn: false,
		},
		{
			name:             "corrupt_provider_type",
			rawBrokenRecord:  `{"revision":1,"binding":{"provider":123}}`,
			expectSalvagedOn: false,
		},
		{
			name:             "corrupt_revision_with_valid_binding",
			rawBrokenRecord:  `{"revision":"bad","binding":{"provider":"launcher.broken-tool"}}`,
			expectSalvagedOn: true,
		},
		{
			name:             "corrupt_effort_with_valid_provider",
			rawBrokenRecord:  `{"revision":1,"binding":{"provider":"launcher.broken-tool","effort":999}}`,
			expectSalvagedOn: true,
		},
	}

	if _, ok := any(plainSettingStore{}).(SettingsPrefixStore); ok {
		t.Fatal("plainSettingStore must not implement SettingsPrefixStore")
	}
	for _, usePrefix := range []bool{true, false} {
		storeLabel := "plain_store"
		if usePrefix {
			storeLabel = "prefix_store"
		}
		for _, tc := range cases {
			t.Run(storeLabel+"/"+tc.name, func(t *testing.T) {
				ctx := t.Context()
				h := &brokenValueHost{
					healthCleanupHost: newHealthCleanupHost(t),
					usePrefix:         usePrefix,
					tasks:             []assistantwire.TaskView{{ID: "job1"}},
				}
				mem := h.MemStore()
				seedBrokenTestInventory(t, mem, launchers)

				if err := mem.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
					Revision: 1,
					Binding:  assistantwire.ModelBinding{Provider: LauncherProvider("work-shell")},
				}); err != nil {
					t.Fatal(err)
				}
				if err := mem.PutSetting(ctx, ModelRecordKey("task.job1"), ModelRecord{
					Revision: 1,
					Binding:  assistantwire.ModelBinding{Provider: LauncherProvider("dsh")},
				}); err != nil {
					t.Fatal(err)
				}
				// Corrupt one active model record (agent.new).
				mem.SetRaw(ModelRecordKey("agent.new"), []byte(tc.rawBrokenRecord))

				c := New(h)

				// Healthy records' tools must stay ON; unreferenced tool must stay OFF.
				if !c.IsDiscoveredAllowed(ctx, "box-a", byName["work-shell"]) {
					t.Errorf("healthy work-shell must stay allowed when agent.new is broken")
				}
				if !c.IsDiscoveredAllowed(ctx, "box-a", byName["dsh"]) {
					t.Errorf("healthy task dsh must stay allowed when agent.new is broken")
				}
				if got := c.IsDiscoveredAllowed(ctx, "box-a", byName["broken-tool"]); got != tc.expectSalvagedOn {
					t.Errorf("IsDiscoveredAllowed(broken-tool) = %v, want %v", got, tc.expectSalvagedOn)
				}
				if c.IsDiscoveredAllowed(ctx, "box-a", byName["other-tool"]) {
					t.Errorf("unreferenced other-tool must stay disallowed")
				}

				// Must NOT persist execution.discovered_opt_in while an active record is broken.
				assertDiscoveredNotPersisted(t, mem)

				// Health records and picks must NOT be pruned while an active record is broken.
				if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, allNames) {
					t.Errorf("HealthRecords while agent.new is broken = %v, want %v", got, allNames)
				}
				c.pruneDisallowedModelPicks(ctx, "*")
				if len(h.cleared) != 0 {
					t.Errorf("pruneDisallowedModelPicks cleared %v while agent.new is broken, want none", h.cleared)
				}
				assertDiscoveredNotPersisted(t, mem)

				// Repair the broken record: broken-tool must NOT be lost for good.
				if err := mem.PutSetting(ctx, ModelRecordKey("agent.new"), ModelRecord{
					Revision: 2,
					Binding:  assistantwire.ModelBinding{Provider: LauncherProvider("broken-tool")},
				}); err != nil {
					t.Fatal(err)
				}

				wantRepaired := []string{"broken-tool", "dsh", "work-shell"}
				if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, wantRepaired) {
					t.Errorf("HealthRecords after repair = %v, want %v", got, wantRepaired)
				}
				for _, name := range wantRepaired {
					if !c.IsDiscoveredAllowed(ctx, "box-a", byName[name]) {
						t.Errorf("IsDiscoveredAllowed(%q) = false after repair, want true", name)
					}
				}
				if c.IsDiscoveredAllowed(ctx, "box-a", byName["other-tool"]) {
					t.Errorf("unreferenced other-tool must stay disallowed after repair")
				}
				c.pruneDisallowedModelPicks(ctx, "*")
				if !slices.Equal(h.cleared, []string{"s-other-tool"}) {
					t.Errorf("picks cleared after repair = %v, want [s-other-tool]", h.cleared)
				}
				var persisted discoveredOptInStore
				if found, err := mem.Setting(ctx, discoveredOptInKey, &persisted); err != nil || !found || !persisted.Initialized {
					t.Fatalf("discovered_opt_in after repair = found:%v err:%v store:%+v", found, err, persisted)
				}
			})
		}
	}
}

func TestBrokenDormantModelRecordDoesNotBlockSeeding(t *testing.T) {
	ctx := t.Context()
	h := &brokenValueHost{healthCleanupHost: newHealthCleanupHost(t), usePrefix: true}
	mem := h.MemStore()
	launchers := []proto.Launcher{
		{Name: "work-shell", Source: "zshrc"},
		{Name: "other-tool", Agent: "pi", Source: "zshrc"},
	}
	seedBrokenTestInventory(t, mem, launchers)
	if err := mem.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
		Revision: 1,
		Binding:  assistantwire.ModelBinding{Provider: LauncherProvider("work-shell")},
	}); err != nil {
		t.Fatal(err)
	}
	// Dormant retired key with corrupt JSON must remain inert and never block seeding.
	mem.SetRaw("model_config.task.rt_dormant", []byte(`{corrupt`))

	c := New(h)
	if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, []string{"work-shell"}) {
		t.Fatalf("HealthRecords with broken dormant key = %v, want [work-shell]", got)
	}
	var persisted discoveredOptInStore
	if found, err := mem.Setting(ctx, discoveredOptInKey, &persisted); err != nil || !found || !persisted.Initialized {
		t.Fatalf("expected seeding to persist despite broken dormant key: found=%v err=%v store=%+v", found, err, persisted)
	}
}

func TestDiscoveredNormalDecodeAndGrandfatheringUnchanged(t *testing.T) {
	ctx := t.Context()
	h := &brokenValueHost{
		healthCleanupHost: newHealthCleanupHost(t),
		usePrefix:         true,
		tasks:             []assistantwire.TaskView{{ID: "t1"}},
	}
	mem := h.MemStore()
	launchers := []proto.Launcher{
		{Name: "work-shell", Source: "zshrc"},
		{Name: "dsh", Agent: "dsh", Source: "dsh"},
		{Name: "pi-web", Agent: "pi", Source: "pi-files"},
		{Name: "provider-a", Agent: "dsh", Source: "dsh"},
		{Name: "embedded-rt", Agent: "dsh", Source: "embedded-rt"},
		{Name: "pi", Agent: "pi", Source: "zshrc"},
	}
	seedBrokenTestInventory(t, mem, launchers)

	if err := mem.PutSetting(ctx, ModelRecordKey("assistant"), ModelRecord{
		Revision: 1,
		Binding:  assistantwire.ModelBinding{Provider: LauncherProvider("work-shell")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, ModelRecordKey("task.t1"), ModelRecord{
		Revision: 1,
		Binding:  assistantwire.ModelBinding{Provider: LauncherProvider("dsh")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, ModelProfilesKey, ModelProfiles{
		Revision: 1,
		Profiles: []ModelProfile{{
			ID:   "main",
			Name: "Main",
			Tiers: map[string]ModelTier{
				"strong": {
					Launcher: "pi-web",
					Candidates: []TierCandidate{
						{Launcher: "pi-web"},
						{Channel: "shell:provider-a"},
					},
				},
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mem.PutSetting(ctx, settings.ProfileKey, rootSettings{Launcher: "embedded-rt"}); err != nil {
		t.Fatal(err)
	}

	c := New(h)
	view := c.DiscoveredToolsView(ctx, "box-a")
	refsByLauncher := map[string][]string{}
	enabledByLauncher := map[string]bool{}
	for _, tv := range view.Tools {
		refsByLauncher[tv.Launcher] = tv.References
		enabledByLauncher[tv.Launcher] = tv.Enabled
	}
	wantOn := []string{"dsh", "embedded-rt", "pi-web", "provider-a", "work-shell"}
	for _, name := range wantOn {
		if !enabledByLauncher[name] {
			t.Errorf("normal decode: %q enabled = false, want true", name)
		}
	}
	if enabledByLauncher["pi"] {
		t.Errorf("normal decode: unreferenced pi enabled = true, want false")
	}
	if !slices.Contains(refsByLauncher["pi-web"], "profile:main.tier.core") {
		t.Errorf("normal decode: expected seeded tier migration label profile:main.tier.core, got %v", refsByLauncher["pi-web"])
	}
	if !slices.Contains(refsByLauncher["embedded-rt"], "assistant.settings") {
		t.Errorf("normal decode: expected assistant.settings ref for embedded-rt, got %v", refsByLauncher["embedded-rt"])
	}

	var persisted discoveredOptInStore
	if found, err := mem.Setting(ctx, discoveredOptInKey, &persisted); err != nil || !found || !persisted.Initialized {
		t.Fatalf("normal decode did not persist initialized store: found=%v err=%v store=%+v", found, err, persisted)
	}
	if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, wantOn) {
		t.Errorf("normal decode HealthRecords = %v, want %v", got, wantOn)
	}
	c.pruneDisallowedModelPicks(ctx, "*")
	if !slices.Equal(h.cleared, []string{"s-pi"}) {
		t.Errorf("normal decode cleared picks = %v, want [s-pi]", h.cleared)
	}
}

func TestDiscoveredBrokenValuesRapidProperties(t *testing.T) {
	toolPool := []proto.Launcher{
		{Name: "tool-0", Agent: "dsh", Source: "dsh"},
		{Name: "tool-1", Agent: "dsh", Source: "dsh"},
		{Name: "tool-2", Agent: "pi", Source: "zshrc"},
		{Name: "tool-3", Agent: "claude", Source: "path"},
		{Name: "tool-4", Agent: "dsh", Source: "embedded-rt"},
		{Name: "tool-5", Agent: "pi", Source: "pi-files"},
	}
	allToolNames := []string{"tool-0", "tool-1", "tool-2", "tool-3", "tool-4", "tool-5"}
	recordIDs := []string{"assistant", "agent.new", "task.job1"}

	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		usePrefix := rapid.Bool().Draw(rt, "usePrefix")
		h := &brokenValueHost{
			healthCleanupHost: newHealthCleanupHost(t),
			usePrefix:         usePrefix,
			tasks:             []assistantwire.TaskView{{ID: "job1"}},
		}
		mem := h.MemStore()
		seedBrokenTestInventory(t, mem, toolPool)

		expectedAllowed := map[string]bool{}
		repairedAllowed := map[string]bool{}
		hasBrokenActive := false
		repairActions := []func(){}

		// 1. Model records: absent | healthy | partial_broken | fully_broken.
		for _, id := range recordIDs {
			mode := rapid.IntRange(0, 3).Draw(rt, "rec_"+id)
			key := ModelRecordKey(id)
			switch mode {
			case 0: // absent
			case 1: // healthy
				name := rapid.SampledFrom(allToolNames).Draw(rt, "rec_tool_"+id)
				if err := mem.PutSetting(ctx, key, ModelRecord{
					Revision: 1,
					Binding:  assistantwire.ModelBinding{Provider: LauncherProvider(name)},
				}); err != nil {
					rt.Fatal(err)
				}
				expectedAllowed[name] = true
				repairedAllowed[name] = true
			case 2: // partial broken (intact binding.provider)
				name := rapid.SampledFrom(allToolNames).Draw(rt, "rec_partial_"+id)
				variant := rapid.IntRange(0, 1).Draw(rt, "rec_partial_var_"+id)
				if variant == 0 {
					mem.SetRaw(key, []byte(fmt.Sprintf(`{"revision":"bad","binding":{"provider":"launcher.%s"}}`, name)))
				} else {
					mem.SetRaw(key, []byte(fmt.Sprintf(`{"binding":{"provider":"launcher.%s","effort":123}}`, name)))
				}
				expectedAllowed[name] = true
				hasBrokenActive = true
				repairTool := rapid.SampledFrom(allToolNames).Draw(rt, "rec_repair_"+id)
				repairedAllowed[repairTool] = true
				repairActions = append(repairActions, func() {
					if err := mem.PutSetting(ctx, key, ModelRecord{
						Revision: 2,
						Binding:  assistantwire.ModelBinding{Provider: LauncherProvider(repairTool)},
					}); err != nil {
						rt.Fatal(err)
					}
				})
			case 3: // fully broken
				payload := rapid.SampledFrom([]string{`{broken`, `{"binding":"bad"}`, `{"binding":{"provider":99}}`, `[]`}).Draw(rt, "rec_bad_"+id)
				mem.SetRaw(key, []byte(payload))
				hasBrokenActive = true
				repairTool := rapid.SampledFrom(allToolNames).Draw(rt, "rec_repair_"+id)
				repairedAllowed[repairTool] = true
				repairActions = append(repairActions, func() {
					if err := mem.PutSetting(ctx, key, ModelRecord{
						Revision: 2,
						Binding:  assistantwire.ModelBinding{Provider: LauncherProvider(repairTool)},
					}); err != nil {
						rt.Fatal(err)
					}
				})
			}
		}

		// 2. Dormant model record: absent | healthy | broken (must ALWAYS be inert).
		dormantMode := rapid.IntRange(0, 2).Draw(rt, "dormant")
		switch dormantMode {
		case 1:
			mem.SetRaw("model_config.task.rt_old", []byte(`{"binding":{"provider":"launcher.tool-5"}}`))
		case 2:
			mem.SetRaw("model_config.task.rt_old", []byte(`{corrupt`))
		}

		// 3. Model profiles: absent | healthy | partial_broken | fully_broken.
		profMode := rapid.IntRange(0, 3).Draw(rt, "profiles")
		switch profMode {
		case 1: // healthy
			t1 := rapid.SampledFrom(allToolNames).Draw(rt, "prof_t1")
			t2 := rapid.SampledFrom(allToolNames).Draw(rt, "prof_t2")
			if err := mem.PutSetting(ctx, ModelProfilesKey, ModelProfiles{
				Revision: 1,
				Profiles: []ModelProfile{{
					ID:       "p1",
					Purposes: map[string]assistantwire.ModelBinding{"assistant": {Provider: LauncherProvider(t1)}},
					Tiers:    map[string]ModelTier{"dev": {Launcher: t2}},
				}},
			}); err != nil {
				rt.Fatal(err)
			}
			expectedAllowed[t1] = true
			expectedAllowed[t2] = true
			repairedAllowed[t1] = true
			repairedAllowed[t2] = true
		case 2: // partial broken
			goodTool := rapid.SampledFrom(allToolNames).Draw(rt, "prof_good")
			salvageTool := rapid.SampledFrom(allToolNames).Draw(rt, "prof_salvage")
			raw := fmt.Sprintf(`{"profiles":[{"id":"ok","tiers":{"dev":{"launcher":%q}}},{"id":"bad","updated_at":"nope","tiers":{"core":{"launcher":%q,"readonly":"bad"}}},"corrupt"]}`,
				goodTool, salvageTool)
			mem.SetRaw(ModelProfilesKey, []byte(raw))
			expectedAllowed[goodTool] = true
			expectedAllowed[salvageTool] = true
			hasBrokenActive = true
			repairTool := rapid.SampledFrom(allToolNames).Draw(rt, "prof_repair")
			repairedAllowed[repairTool] = true
			repairActions = append(repairActions, func() {
				if err := mem.PutSetting(ctx, ModelProfilesKey, ModelProfiles{
					Revision: 2,
					Profiles: []ModelProfile{{ID: "repaired", Tiers: map[string]ModelTier{"dev": {Launcher: repairTool}}}},
				}); err != nil {
					rt.Fatal(err)
				}
			})
		case 3: // fully broken
			payload := rapid.SampledFrom([]string{`{broken`, `{"profiles":"bad"}`, `[]`, `"str"`}).Draw(rt, "prof_bad")
			mem.SetRaw(ModelProfilesKey, []byte(payload))
			hasBrokenActive = true
			repairTool := rapid.SampledFrom(allToolNames).Draw(rt, "prof_repair")
			repairedAllowed[repairTool] = true
			repairActions = append(repairActions, func() {
				if err := mem.PutSetting(ctx, ModelProfilesKey, ModelProfiles{
					Revision: 2,
					Profiles: []ModelProfile{{ID: "repaired", Tiers: map[string]ModelTier{"dev": {Launcher: repairTool}}}},
				}); err != nil {
					rt.Fatal(err)
				}
			})
		}

		// 4. Assistant settings: absent | healthy | partial_broken | fully_broken.
		asstMode := rapid.IntRange(0, 3).Draw(rt, "assistant")
		switch asstMode {
		case 1: // healthy
			name := rapid.SampledFrom(allToolNames).Draw(rt, "asst_tool")
			if err := mem.PutSetting(ctx, settings.ProfileKey, rootSettings{Launcher: name}); err != nil {
				rt.Fatal(err)
			}
			expectedAllowed[name] = true
			repairedAllowed[name] = true
		case 2: // partial broken (intact launcher)
			name := rapid.SampledFrom(allToolNames).Draw(rt, "asst_partial")
			mem.SetRaw(settings.ProfileKey, []byte(fmt.Sprintf(`{"launcher":%q,"collaboration_roles":"bad"}`, name)))
			expectedAllowed[name] = true
			hasBrokenActive = true
			repairTool := rapid.SampledFrom(allToolNames).Draw(rt, "asst_repair")
			repairedAllowed[repairTool] = true
			repairActions = append(repairActions, func() {
				if err := mem.PutSetting(ctx, settings.ProfileKey, rootSettings{Launcher: repairTool}); err != nil {
					rt.Fatal(err)
				}
			})
		case 3: // fully broken
			payload := rapid.SampledFrom([]string{`{broken`, `{"launcher":123}`, `[]`}).Draw(rt, "asst_bad")
			mem.SetRaw(settings.ProfileKey, []byte(payload))
			hasBrokenActive = true
			repairTool := rapid.SampledFrom(allToolNames).Draw(rt, "asst_repair")
			repairedAllowed[repairTool] = true
			repairActions = append(repairActions, func() {
				if err := mem.PutSetting(ctx, settings.ProfileKey, rootSettings{Launcher: repairTool}); err != nil {
					rt.Fatal(err)
				}
			})
		}

		c := New(h)

		// Invariant 1 & 2: exact allowlist for healthy + salvaged tools, no permission relaxation.
		for _, l := range toolPool {
			got := c.IsDiscoveredAllowed(ctx, "box-a", l)
			want := expectedAllowed[l.Name]
			if got != want {
				rt.Fatalf("IsDiscoveredAllowed(%q) = %v, want %v (broken=%v)", l.Name, got, want, hasBrokenActive)
			}
		}

		// Invariant 3 & 4: persistence and pruning honesty.
		if hasBrokenActive {
			if _, persisted := mem.Raw(discoveredOptInKey); persisted {
				rt.Fatalf("discovered_opt_in persisted while an active setting is broken")
			}
			if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, allToolNames) {
				rt.Fatalf("HealthRecords pruned while broken: got %v, want %v", got, allToolNames)
			}
			c.pruneDisallowedModelPicks(ctx, "*")
			if len(h.cleared) != 0 {
				rt.Fatalf("pruneDisallowedModelPicks cleared %v while broken", h.cleared)
			}

			// Repair every broken source and verify full grandfathering + exact pruning.
			for _, repair := range repairActions {
				repair()
			}
			wantAfter := make([]string, 0, len(repairedAllowed))
			wantCleared := make([]string, 0, len(allToolNames))
			for _, name := range allToolNames {
				if repairedAllowed[name] {
					wantAfter = append(wantAfter, name)
				} else {
					wantCleared = append(wantCleared, "s-"+name)
				}
			}
			if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, wantAfter) {
				rt.Fatalf("HealthRecords after repair = %v, want %v", got, wantAfter)
			}
			var stored discoveredOptInStore
			if found, err := mem.Setting(ctx, discoveredOptInKey, &stored); err != nil || !found || !stored.Initialized {
				rt.Fatalf("discovered_opt_in not persisted after repair: found=%v err=%v store=%+v", found, err, stored)
			}
			for _, l := range toolPool {
				if got := c.IsDiscoveredAllowed(ctx, "box-a", l); got != repairedAllowed[l.Name] {
					rt.Fatalf("IsDiscoveredAllowed(%q) after repair = %v, want %v", l.Name, got, repairedAllowed[l.Name])
				}
			}
			c.pruneDisallowedModelPicks(ctx, "*")
			slices.Sort(h.cleared)
			if !slices.Equal(h.cleared, wantCleared) {
				rt.Fatalf("picks cleared after repair = %v, want %v", h.cleared, wantCleared)
			}
		} else {
			var stored discoveredOptInStore
			if found, err := mem.Setting(ctx, discoveredOptInKey, &stored); err != nil || !found || !stored.Initialized {
				rt.Fatalf("discovered_opt_in not persisted on clean settings: found=%v err=%v store=%+v", found, err, stored)
			}
			wantClean := make([]string, 0, len(expectedAllowed))
			wantCleared := make([]string, 0, len(allToolNames))
			for _, name := range allToolNames {
				if expectedAllowed[name] {
					wantClean = append(wantClean, name)
				} else {
					wantCleared = append(wantCleared, "s-"+name)
				}
			}
			if got := healthRecordNames(c.HealthRecords(ctx, "", "")); !slices.Equal(got, wantClean) {
				rt.Fatalf("HealthRecords on clean settings = %v, want %v", got, wantClean)
			}
			c.pruneDisallowedModelPicks(ctx, "*")
			slices.Sort(h.cleared)
			if !slices.Equal(h.cleared, wantCleared) {
				rt.Fatalf("picks cleared on clean settings = %v, want %v", h.cleared, wantCleared)
			}
		}
	})
}
