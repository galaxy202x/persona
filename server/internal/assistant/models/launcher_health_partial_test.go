package models

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func seedHealthStoreRecords(t *testing.T, h *healthCleanupHost, recs ...LauncherHealth) {
	t.Helper()
	if err := h.MemStore().PutSetting(t.Context(), LaunchersHealthKey, HealthStore{Records: recs}); err != nil {
		t.Fatal(err)
	}
}

func readPersistedHealthMap(t *testing.T, h *healthCleanupHost) map[string]LauncherHealth {
	t.Helper()
	var stored HealthStore
	if _, err := h.MemStore().Setting(t.Context(), LaunchersHealthKey, &stored); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]LauncherHealth, len(stored.Records))
	for _, r := range stored.Records {
		out[r.Launcher] = r
	}
	return out
}

func TestCheckMachinePartialListKeepsMissingAndUpdatesReturned(t *testing.T) {
	h := newHealthCleanupHost(t)
	h.standalone = true
	ctx := t.Context()
	dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
	h.SetDevices(dev)

	if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
		ManagedLauncher: proto.ManagedLauncher{Name: "gw", Agent: "claude", BaseURL: "https://gw.example.com"},
		Share:           "all",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := h.MemStore().PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
		Version:     discoveredOptInVersion,
		Initialized: true,
		Enabled: []discoveredOptInEntry{
			{Key: discoveredEntryKey(proto.DiscoveredSourceRuntimeSocket, "dsh", "dsh"), Machine: "box", Source: "dsh", Launcher: "dsh", Enabled: true},
			{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "mycc"), Machine: "box", Source: "zshrc", Launcher: "mycc", Enabled: true},
		},
	}); err != nil {
		t.Fatal(err)
	}

	past := time.Now().UTC().Add(-2 * time.Hour)
	seedHealthStoreRecords(t, h,
		LauncherHealth{Machine: "box", Launcher: "mycc", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "invalid key", CheckedAt: past, Source: HealthSourceCheck, Fails: 2},
		LauncherHealth{Machine: "box", Launcher: "codex", Channel: "native:codex", ChannelKind: proto.ChannelNative, Agent: "codex", State: HealthFailing, Kind: ErrKindTimeout, Error: "timed out", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
		LauncherHealth{Machine: "box", Launcher: "dsh", Agent: "dsh", State: HealthFailing, Kind: ErrKindAuth, Error: "token expired", CheckedAt: past, Source: HealthSourceCheck, Fails: 2},
		LauncherHealth{Machine: "box", Launcher: "gw", Channel: "gw", ChannelKind: proto.ChannelManaged, Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "upstream 401", CheckedAt: past, Source: HealthSourceCheck, Fails: 2},
	)

	var mu sync.Mutex
	partialReply := true
	returned := []proto.Launcher{{Name: "dsh", Agent: "dsh", Source: "dsh"}}
	var probed []string

	h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
		if target != "box" {
			return nil, assistantwire.ErrNoDevice
		}
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case assistantwire.DeviceLaunchersList:
			if partialReply {
				return map[string]any{"launchers": slices.Clone(returned), "partial": true}, nil
			}
			return map[string]any{"launchers": slices.Clone(returned)}, nil
		case assistantwire.DeviceLaunchersCheck:
			raw, _ := json.Marshal(params)
			var req struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(raw, &req)
			probed = append(probed, req.Name)
			return proto.LauncherCheck{OK: true, Millis: 12}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})

	c := New(h)
	// Make dsh the active runtime so whileFailing probes it while failing.
	if err := h.MemStore().PutSetting(ctx, ModelRecordKey("agent.new"), ModelRecord{
		Binding: assistantwire.ModelBinding{Provider: LauncherProvider("dsh")},
	}); err != nil {
		t.Fatal(err)
	}

	c.CheckMachine(ctx, dev, HealthConfig{on: true, Interval: time.Hour}, true, "")

	// Missing shell launchers must keep their failing health records in memory and in the store.
	for _, tc := range []struct {
		name  string
		kind  string
		err   string
		fails int
	}{
		{name: "mycc", kind: ErrKindAuth, err: "invalid key", fails: 2},
		{name: "codex", kind: ErrKindTimeout, err: "timed out", fails: 1},
	} {
		rec, ok := c.LauncherHealth(ctx, "box", tc.name)
		if !ok {
			t.Fatalf("partial list deleted shell launcher %q health record", tc.name)
		}
		if rec.State != HealthFailing || rec.Kind != tc.kind || rec.Error != tc.err || rec.Fails != tc.fails {
			t.Fatalf("shell launcher %q record mutated = %+v", tc.name, rec)
		}
		persisted := readPersistedHealthMap(t, h)
		if p, ok := persisted[tc.name]; !ok || p.State != HealthFailing || p.Error != tc.err || p.Fails != tc.fails {
			t.Fatalf("persisted record for %q = %+v (ok=%v)", tc.name, p, ok)
		}
	}

	// Returned launchers (runtime dsh + managed gw) must still be probed and updated.
	mu.Lock()
	gotProbed := slices.Clone(probed)
	mu.Unlock()
	for _, want := range []string{"dsh", "gw"} {
		if !slices.Contains(gotProbed, want) {
			t.Fatalf("returned launcher %q was not probed during partial check; probed=%v", want, gotProbed)
		}
		if rec, ok := c.LauncherHealth(ctx, "box", want); !ok || rec.State != HealthOK {
			t.Fatalf("returned launcher %q health = %+v (ok=%v), want ok", want, rec, ok)
		}
	}

	// Once a complete list arrives without codex, codex is pruned while mycc stays.
	mu.Lock()
	partialReply = false
	returned = []proto.Launcher{
		{Name: "dsh", Agent: "dsh", Source: "dsh"},
		{Name: "mycc", Agent: "claude", Source: "zshrc"},
	}
	mu.Unlock()
	c.InvalidateLauncherListCache("box")

	c.CheckMachine(ctx, dev, HealthConfig{on: true, Interval: time.Hour}, false, "")

	if _, ok := c.LauncherHealth(ctx, "box", "codex"); ok {
		t.Fatal("complete list did not prune missing launcher codex")
	}
	if persisted := readPersistedHealthMap(t, h); persisted["codex"].Launcher != "" {
		t.Fatalf("complete list left missing launcher codex in store: %+v", persisted["codex"])
	}
	if _, ok := c.LauncherHealth(ctx, "box", "mycc"); !ok {
		t.Fatal("complete list unexpectedly removed listed launcher mycc")
	}
}

func TestCheckMachinePartialListPreservesMultiEndpointHealth(t *testing.T) {
	h := newHealthCleanupHost(t)
	h.standalone = true
	ctx := t.Context()
	dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
	h.SetDevices(dev)

	now := time.Now().UTC()
	seedHealthStoreRecords(t, h,
		LauncherHealth{
			Machine:     "box",
			Launcher:    "gw",
			Channel:     "gw",
			ChannelKind: proto.ChannelManaged,
			State:       HealthFailing,
			Kind:        ErrKindAuth,
			Error:       "endpoint failed",
			CheckedAt:   now,
			Source:      HealthSourceCheck,
			Fails:       1,
			Endpoints: []assistantwire.EndpointHealth{
				{Launcher: "gw", Protocol: proto.ProtocolAnthropicMessages, State: assistantwire.LauncherHealthState(HealthOK), CheckedAt: now},
				{Launcher: "gw-codex", Protocol: proto.ProtocolOpenAIResponses, State: assistantwire.LauncherHealthState(HealthFailing), Kind: assistantwire.LauncherErrorKind(ErrKindAuth), Error: assistantwire.LauncherErrorText("codex key invalid"), CheckedAt: now},
			},
		},
		LauncherHealth{Machine: "box", Launcher: "mycc", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "shell failed", CheckedAt: now, Source: HealthSourceCheck, Fails: 1},
	)

	partial := true
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == "box" && method == assistantwire.DeviceLaunchersList {
			if partial {
				return map[string]any{"launchers": []proto.Launcher{{Name: "gw", Agent: "claude", Source: "zshrc"}}, "partial": true}, nil
			}
			return map[string]any{"launchers": []proto.Launcher{{Name: "gw", Agent: "claude", Source: "zshrc"}}}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})

	c := New(h)
	c.discoveredAllowAll = true
	c.CheckMachine(ctx, dev, HealthConfig{on: false, Interval: time.Hour}, false, "")

	recs, _ := c.LauncherHealthSnapshot(ctx)
	byName := map[string]LauncherHealth{}
	for _, r := range recs {
		byName[r.Launcher] = r
	}
	if _, ok := byName["mycc"]; !ok {
		t.Fatal("partial list deleted shell launcher mycc")
	}
	if len(byName["gw"].Endpoints) != 2 {
		t.Fatalf("partial list dropped endpoints from multi-endpoint record: %+v", byName["gw"].Endpoints)
	}

	// Complete list prunes the missing endpoint gw-codex and missing shell launcher mycc.
	partial = false
	c.InvalidateLauncherListCache("box")
	c.CheckMachine(ctx, dev, HealthConfig{on: false, Interval: time.Hour}, false, "")

	recs, _ = c.LauncherHealthSnapshot(ctx)
	byName = map[string]LauncherHealth{}
	for _, r := range recs {
		byName[r.Launcher] = r
	}
	if _, ok := byName["mycc"]; ok {
		t.Fatal("complete list did not prune missing shell launcher mycc")
	}
	if len(byName["gw"].Endpoints) != 1 || byName["gw"].Endpoints[0].Launcher != "gw" {
		t.Fatalf("complete list endpoints = %+v, want only gw", byName["gw"].Endpoints)
	}
}

func TestCheckMachinePartialListOnDemandSingleLauncherKeepsMissing(t *testing.T) {
	h := newHealthCleanupHost(t)
	h.standalone = true
	ctx := t.Context()
	dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
	h.SetDevices(dev)

	now := time.Now().UTC()
	seedHealthStoreRecords(t, h,
		LauncherHealth{Machine: "box", Launcher: "mycc", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "shell error", CheckedAt: now, Source: HealthSourceCheck, Fails: 2},
		LauncherHealth{Machine: "box", Launcher: "dsh", Agent: "dsh", State: HealthFailing, Kind: ErrKindAuth, Error: "runtime error", CheckedAt: now, Source: HealthSourceCheck, Fails: 2},
	)

	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target != "box" {
			return nil, assistantwire.ErrNoDevice
		}
		switch method {
		case assistantwire.DeviceLaunchersList:
			return map[string]any{"launchers": []proto.Launcher{{Name: "dsh", Agent: "dsh", Source: "dsh"}}, "partial": true}, nil
		case assistantwire.DeviceLaunchersCheck:
			return proto.LauncherCheck{OK: true, Millis: 5}, nil
		}
		return nil, assistantwire.ErrNoDevice
	})

	c := New(h)
	c.discoveredAllowAll = true
	c.CheckMachine(ctx, dev, HealthConfig{}, false, "dsh")

	if r, ok := c.LauncherHealth(ctx, "box", "dsh"); !ok || r.State != HealthOK {
		t.Fatalf("on-demand checked runtime dsh = %+v (ok=%v), want ok", r, ok)
	}
	if r, ok := c.LauncherHealth(ctx, "box", "mycc"); !ok || r.State != HealthFailing || r.Error != "shell error" {
		t.Fatalf("on-demand check with partial list lost missing shell launcher mycc: %+v (ok=%v)", r, ok)
	}
}

func TestCheckMachineLegacyNodeOmittingPartialPrunesMissing(t *testing.T) {
	h := newHealthCleanupHost(t)
	h.standalone = true
	ctx := t.Context()
	dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
	h.SetDevices(dev)

	now := time.Now().UTC()
	seedHealthStoreRecords(t, h,
		LauncherHealth{Machine: "box", Launcher: "mycc", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "shell error", CheckedAt: now, Source: HealthSourceCheck, Fails: 1},
		LauncherHealth{Machine: "box", Launcher: "dsh", Agent: "dsh", State: HealthOK, CheckedAt: now, Source: HealthSourceCheck},
	)

	// Legacy node wire payload without any "partial" key at all.
	h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
		if target == "box" && method == assistantwire.DeviceLaunchersList {
			return json.RawMessage(`{"launchers":[{"name":"dsh","agent":"dsh","source":"dsh"}]}`), nil
		}
		return nil, assistantwire.ErrNoDevice
	})

	c := New(h)
	c.discoveredAllowAll = true
	c.CheckMachine(ctx, dev, HealthConfig{on: false, Interval: time.Hour}, false, "")

	if _, ok := c.LauncherHealth(ctx, "box", "mycc"); ok {
		t.Fatal("legacy node omitting partial field must still prune missing launcher mycc")
	}
	if persisted := readPersistedHealthMap(t, h); persisted["mycc"].Launcher != "" {
		t.Fatalf("legacy node omitting partial field left mycc in store: %+v", persisted["mycc"])
	}
	if _, ok := c.LauncherHealth(ctx, "box", "dsh"); !ok {
		t.Fatal("legacy node check unexpectedly pruned listed launcher dsh")
	}
}

func TestZshrcLaunchersPartialKeepsShellSnapshotAndNativeHealth(t *testing.T) {
	t.Run("warm snapshot preserves shell entries and native health", func(t *testing.T) {
		h := newHealthCleanupHost(t)
		ctx := t.Context()
		now := time.Now().UTC()
		dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}

		if err := h.MemStore().PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{
			"box": {
				{Name: "mycc", Agent: "claude", Source: "zshrc"},
				{Name: "codex", Agent: "codex", Source: "zshrc"},
				{Name: "dsh", Agent: "dsh", Source: "dsh"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		if err := h.MemStore().PutSetting(ctx, launchersMetaKey, map[string]launcherMeta{
			"box": {Shell: "zsh", RCFile: "~/.zshrc", SyncedAt: now.Add(-10 * time.Minute)},
		}); err != nil {
			t.Fatal(err)
		}
		seedHealthStoreRecords(t, h,
			LauncherHealth{Machine: "box", Launcher: "codex", Channel: "native:codex", ChannelKind: proto.ChannelNative, Agent: "codex", State: HealthFailing, Kind: ErrKindAuth, Error: "codex auth", CheckedAt: now.Add(-2 * time.Minute), Source: HealthSourceCheck, Fails: 1},
		)

		partial := true
		h.SetDevices(dev)
		h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
			switch {
			case target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList:
				return map[string]any{"devices": []assistantwire.Device{dev}, "complete": true}, nil
			case target == "box" && method == assistantwire.DeviceLaunchersList:
				if partial {
					return map[string]any{"launchers": []proto.Launcher{{Name: "dsh", Agent: "dsh", Source: "dsh"}}, "shell": "zsh", "rc_file": "~/.zshrc", "partial": true}, nil
				}
				return map[string]any{"launchers": []proto.Launcher{{Name: "dsh", Agent: "dsh", Source: "dsh"}}, "shell": "zsh", "rc_file": "~/.zshrc"}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})

		c := New(h)
		c.discoveredAllowAll = true
		c.ZshrcLaunchers(ctx, true)

		seen, _ := c.ZshrcLaunchersLastSeen(ctx)
		if len(seen) != 1 {
			t.Fatalf("seen machines = %d, want 1", len(seen))
		}
		var names []string
		for _, l := range seen[0].Launchers {
			names = append(names, l.Name)
		}
		slices.Sort(names)
		if !slices.Equal(names, []string{"codex", "dsh", "mycc"}) {
			t.Fatalf("partial sync wiped shell launchers from snapshot: got %v, want [codex dsh mycc]", names)
		}
		recs := c.HealthRecords(ctx, "", "box")
		if !slices.ContainsFunc(recs, func(r LauncherHealth) bool { return r.Channel == "native:codex" }) {
			t.Fatalf("partial sync hid native:codex health record: got %+v", recs)
		}

		// Once a complete sync arrives without codex, snapshot and unexposed residual filtering catch up.
		partial = false
		c.InvalidateLauncherListCache("box")
		c.ZshrcLaunchers(ctx, true)

		seen, _ = c.ZshrcLaunchersLastSeen(ctx)
		names = nil
		for _, l := range seen[0].Launchers {
			names = append(names, l.Name)
		}
		if !slices.Equal(names, []string{"dsh"}) {
			t.Fatalf("complete sync snapshot = %v, want [dsh]", names)
		}
		recs = c.HealthRecords(ctx, "", "box")
		if slices.ContainsFunc(recs, func(r LauncherHealth) bool { return r.Channel == "native:codex" }) {
			t.Fatalf("complete sync without codex kept unexposed native:codex residual: %+v", recs)
		}
	})

	t.Run("cold snapshot partial sync keeps native not_in_terminal health visible", func(t *testing.T) {
		h := newHealthCleanupHost(t)
		ctx := t.Context()
		now := time.Now().UTC()
		dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}

		seedHealthStoreRecords(t, h,
			LauncherHealth{Machine: "box", Launcher: "codex", Channel: "native:codex", ChannelKind: proto.ChannelNative, Agent: "codex", State: HealthBlocked, Kind: ErrKindNotInTerminal, Error: "bash: codex: command not found", CheckedAt: now.Add(-time.Minute), Source: HealthSourceStart, Fails: 1},
		)

		h.SetDevices(dev)
		h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
			switch {
			case target == assistantwire.DeviceAll && method == assistantwire.DeviceDevicesList:
				return map[string]any{"devices": []assistantwire.Device{dev}, "complete": true}, nil
			case target == "box" && method == assistantwire.DeviceLaunchersList:
				return map[string]any{"launchers": []proto.Launcher{{Name: "dsh", Agent: "dsh", Source: "dsh"}}, "shell": "zsh", "rc_file": "~/.zshrc", "partial": true}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})

		c := New(h)
		c.discoveredAllowAll = true
		c.ZshrcLaunchers(ctx, true)

		recs := c.HealthRecords(ctx, "", "box")
		if !slices.ContainsFunc(recs, func(r LauncherHealth) bool { return r.Channel == "native:codex" }) {
			t.Fatalf("cold partial sync hid native:codex health record: got %+v", recs)
		}
	})
}

func TestCheckMachinePartialListProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := &unreadHost{healthCleanupHost: newHealthCleanupHost(t)}
		h.standalone = true
		ctx := t.Context()
		dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
		h.SetDevices(dev)

		shellCount := rapid.IntRange(1, 5).Draw(rt, "shellCount")
		runtimeCount := rapid.IntRange(1, 3).Draw(rt, "runtimeCount")
		hasManaged := rapid.Bool().Draw(rt, "hasManaged")
		// 0: legacy (partial key omitted), 1: explicit partial=false, 2: partial=true
		wireMode := rapid.IntRange(0, 2).Draw(rt, "wireMode")
		settingsUnread := rapid.Bool().Draw(rt, "settingsUnread")

		shellNames := make([]string, shellCount)
		for i := range shellCount {
			shellNames[i] = fmt.Sprintf("shell-%d", i)
		}
		runtimeNames := make([]string, runtimeCount)
		for i := range runtimeCount {
			runtimeNames[i] = fmt.Sprintf("rt-%d", i)
		}

		// Draw which shell launchers appear in the node's reply (always empty when partial=true to model shell scan failure,
		// or arbitrary subset when non-partial).
		listedShell := map[string]bool{}
		var replyLaunchers []proto.Launcher
		for _, name := range runtimeNames {
			replyLaunchers = append(replyLaunchers, proto.Launcher{Name: name, Agent: name, Source: name})
		}
		if wireMode != 2 {
			for _, name := range shellNames {
				if rapid.Bool().Draw(rt, "keep_"+name) {
					listedShell[name] = true
					replyLaunchers = append(replyLaunchers, proto.Launcher{Name: name, Agent: "claude", Source: "zshrc"})
				}
			}
		}

		if hasManaged {
			if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
				ManagedLauncher: proto.ManagedLauncher{Name: "gw-managed", Agent: "claude", BaseURL: "https://gw.example.com"},
				Share:           "all",
			}}); err != nil {
				rt.Fatal(err)
			}
		}
		var enabledEntries []discoveredOptInEntry
		for _, name := range runtimeNames {
			enabledEntries = append(enabledEntries, discoveredOptInEntry{
				Key: discoveredEntryKey(proto.DiscoveredSourceRuntimeSocket, name, name), Machine: "box", Source: name, Launcher: name, Enabled: true,
			})
		}
		for _, name := range shellNames {
			enabledEntries = append(enabledEntries, discoveredOptInEntry{
				Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", name), Machine: "box", Source: "zshrc", Launcher: name, Enabled: true,
			})
		}
		if err := h.MemStore().PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
			Version:     discoveredOptInVersion,
			Initialized: true,
			Enabled:     enabledEntries,
		}); err != nil {
			rt.Fatal(err)
		}

		past := time.Now().UTC().Add(-2 * time.Hour)
		var seed []LauncherHealth
		for _, name := range shellNames {
			seed = append(seed, LauncherHealth{
				Machine: "box", Launcher: name, Agent: "claude", State: HealthFailing, Kind: ErrKindAuth,
				Error: "shell-" + name, CheckedAt: past, Source: HealthSourceCheck, Fails: 2,
			})
		}
		for _, name := range runtimeNames {
			seed = append(seed, LauncherHealth{
				Machine: "box", Launcher: name, Agent: name, State: HealthFailing, Kind: ErrKindAuth,
				Error: "rt-" + name, CheckedAt: past, Source: HealthSourceCheck, Fails: 2,
			})
		}
		if hasManaged {
			seed = append(seed, LauncherHealth{
				Machine: "box", Launcher: "gw-managed", Channel: "gw-managed", ChannelKind: proto.ChannelManaged,
				Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "gw-err",
				CheckedAt: past, Source: HealthSourceCheck, Fails: 2,
			})
		}
		seedHealthStoreRecords(t, h.healthCleanupHost, seed...)

		h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
			if target != "box" {
				return nil, assistantwire.ErrNoDevice
			}
			switch method {
			case assistantwire.DeviceLaunchersList:
				switch wireMode {
				case 0:
					raw, _ := json.Marshal(map[string]any{"launchers": replyLaunchers})
					return json.RawMessage(raw), nil
				case 1:
					return map[string]any{"launchers": replyLaunchers, "partial": false}, nil
				default:
					return map[string]any{"launchers": replyLaunchers, "partial": true}, nil
				}
			case assistantwire.DeviceLaunchersCheck:
				return proto.LauncherCheck{OK: true, Millis: 7}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})

		c := New(h)
		if settingsUnread {
			h.unread = discoveredOptInKey
		}

		c.CheckMachine(ctx, dev, HealthConfig{on: true, Interval: time.Hour}, true, "")

		h.unread = ""
		recs, _ := c.LauncherHealthSnapshot(ctx)
		got := make(map[string]LauncherHealth, len(recs))
		for _, r := range recs {
			got[r.Launcher] = r
		}

		expectPrune := wireMode != 2 && !settingsUnread
		for _, name := range shellNames {
			rec, ok := got[name]
			if expectPrune && !listedShell[name] {
				if ok {
					rt.Fatalf("wireMode=%d settingsUnread=%v: missing shell launcher %q was not pruned", wireMode, settingsUnread, name)
				}
				continue
			}
			if !ok {
				rt.Fatalf("wireMode=%d settingsUnread=%v: shell launcher %q was unexpectedly deleted", wireMode, settingsUnread, name)
			}
			if !listedShell[name] && (rec.State != HealthFailing || rec.Error != "shell-"+name) {
				rt.Fatalf("missing shell launcher %q record altered = %+v", name, rec)
			}
			if listedShell[name] && !settingsUnread && rec.State != HealthOK {
				rt.Fatalf("listed shell launcher %q was not updated to ok = %+v", name, rec)
			}
		}
		for _, name := range runtimeNames {
			if _, ok := got[name]; !ok {
				rt.Fatalf("wireMode=%d settingsUnread=%v: runtime launcher %q disappeared", wireMode, settingsUnread, name)
			}
		}
		if hasManaged {
			rec, ok := got["gw-managed"]
			if !ok {
				rt.Fatalf("managed launcher disappeared")
			}
			if rec.State != HealthOK {
				rt.Fatalf("managed launcher gw-managed was not updated to ok: %+v", rec)
			}
		}
	})
}

func TestMergePartialLauncherSourceProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sources := []string{"", "zshrc", "path", "dsh", "antigravity", proto.ExternalLauncherSource}
		drawList := func(label string) []proto.Launcher {
			n := rapid.IntRange(0, 6).Draw(rt, label+"_n")
			out := make([]proto.Launcher, 0, n)
			for i := range n {
				src := rapid.SampledFrom(sources).Draw(rt, fmt.Sprintf("%s_src_%d", label, i))
				base := rapid.StringMatching(`[a-z][a-z0-9-]{0,5}`).Draw(rt, fmt.Sprintf("%s_name_%d", label, i))
				if src == proto.ExternalLauncherSource {
					base = proto.ExternalLauncherName("ext", base)
				}
				out = append(out, proto.Launcher{Name: base, Source: src, Agent: "claude"})
			}
			return out
		}
		current := drawList("current")
		incoming := drawList("incoming")
		merged := mergePartialLauncherSource(current, incoming)

		isExt := func(l proto.Launcher) bool {
			return proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource
		}
		hasName := func(list []proto.Launcher, name string) bool {
			return slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name })
		}

		// Every previously seen external or shell launcher remains present.
		for _, l := range current {
			if (isExt(l) || l.Source == "" || MachineSource(l.Source)) && !hasName(merged, l.Name) {
				rt.Fatalf("merged dropped preserved launcher %+v; current=%+v incoming=%+v merged=%+v", l, current, incoming, merged)
			}
		}
		// Every non-external incoming launcher is present in merged.
		for _, l := range incoming {
			if !isExt(l) && !hasName(merged, l.Name) {
				rt.Fatalf("merged dropped incoming overlay %+v; merged=%+v", l, merged)
			}
		}
		// Incoming non-external entries override same-named shell entries without introducing duplicates from incoming.
		incomingNonExt := map[string]bool{}
		for _, l := range incoming {
			if !isExt(l) {
				incomingNonExt[l.Name] = true
			}
		}
		counts := map[string]int{}
		for _, l := range merged {
			if !isExt(l) {
				counts[l.Name]++
				if incomingNonExt[l.Name] && counts[l.Name] > 1 {
					rt.Fatalf("duplicate non-external launcher %q in merged=%+v", l.Name, merged)
				}
			}
		}
	})
}

func TestCheckMachinePartialListRetestsRetainedMissingLauncher(t *testing.T) {
	t.Run("http test again probes retained missing shell and native launchers while keeping others", func(t *testing.T) {
		s, f := launcherHealthHubL2(t)
		ctx := t.Context()
		f.mu.Lock()
		f.hello.Agents.LauncherHealth.Enabled = nil // default: periodic checks off
		f.checks = map[string]proto.LauncherCheck{
			"box/mycc":  {OK: true, Agent: "claude", Millis: 14},
			"box/codex": {OK: false, Agent: "codex", Error: "new upstream 503"},
		}
		f.mu.Unlock()

		if err := s.host.Store().PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
			Version:     discoveredOptInVersion,
			Initialized: true,
			Enabled: []discoveredOptInEntry{
				{Key: discoveredEntryKey(proto.DiscoveredSourceRuntimeSocket, "dsh", "dsh"), Machine: "box", Source: "dsh", Launcher: "dsh", Enabled: true},
				{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "mycc"), Machine: "box", Source: "zshrc", Launcher: "mycc", Enabled: true},
				{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "path", "pathcli"), Machine: "box", Source: "path", Launcher: "pathcli", Enabled: true},
			},
		}); err != nil {
			t.Fatal(err)
		}
		s.discoveredAllowAll = false

		past := time.Now().UTC().Add(-2 * time.Hour)
		s.RecordHealth(ctx, "box", "mycc", HealthResult{Agent: "claude", Err: "invalid key", Source: HealthSourceCheck, At: past})
		s.RecordHealth(ctx, "box", "codex", HealthResult{Agent: "codex", Err: "old timeout", Source: HealthSourceCheck, At: past})
		s.RecordHealth(ctx, "box", "pathcli", HealthResult{Agent: "claude", Err: "old path failure", Source: HealthSourceCheck, At: past})
		s.RecordHealth(ctx, "l4", "other-box-only", HealthResult{Agent: "claude", Err: "l4 failure", Source: HealthSourceCheck, At: past})

		partial := true
		f.answerNode(assistantwire.DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
			if device == "box" {
				if partial {
					return map[string]any{"launchers": []proto.Launcher{dshRuntimeLauncher}, "partial": true}, nil
				}
				return map[string]any{"launchers": []proto.Launcher{dshRuntimeLauncher}}, nil
			}
			return map[string]any{"launchers": []proto.Launcher{{Name: "work"}}}, nil
		})

		postCheck := func(launcher string) []LauncherHealth {
			t.Helper()
			var resp struct {
				Records []LauncherHealth `json:"records"`
			}
			raw := postJSON(t, s, "/api/v1/launchers/health/check?machine=box&launcher="+launcher)
			if err := json.Unmarshal(raw, &resp); err != nil {
				t.Fatalf("decode check response: %v", err)
			}
			return resp.Records
		}

		// Retesting retained missing shell launcher mycc probes it and transitions it to OK.
		got := postCheck("mycc")
		if len(got) != 1 || got[0].Launcher != "mycc" || got[0].State != HealthOK {
			t.Fatalf("test again of retained shell launcher mycc = %+v, want 1 ok record", got)
		}
		if r, ok := s.LauncherHealth(ctx, "box", "mycc"); !ok || r.State != HealthOK {
			t.Fatalf("stored mycc health after retest = %+v (ok=%v), want ok", r, ok)
		}
		// Other missing retained launchers stay untouched and unprobed.
		if r, ok := s.LauncherHealth(ctx, "box", "codex"); !ok || r.State != HealthFailing || r.Error != "old timeout" {
			t.Fatalf("retesting mycc altered codex record = %+v (ok=%v)", r, ok)
		}
		if r, ok := s.LauncherHealth(ctx, "box", "pathcli"); !ok || r.State != HealthFailing || r.Error != "old path failure" {
			t.Fatalf("retesting mycc altered pathcli record = %+v (ok=%v)", r, ok)
		}

		// Retesting retained missing native launcher codex when still failing updates its error and timestamp.
		got = postCheck("codex")
		if len(got) != 1 || got[0].Launcher != "codex" || got[0].State != HealthFailing || got[0].Error != "new upstream 503" {
			t.Fatalf("test again of retained failing codex = %+v, want refreshed failing record", got)
		}
		if !got[0].CheckedAt.After(past) {
			t.Fatalf("refreshed codex CheckedAt = %v, want after %v", got[0].CheckedAt, past)
		}

		// Retesting cold-start PATH launcher (no seen snapshot yet, opted in via source=path) succeeds.
		got = postCheck("pathcli")
		if len(got) != 1 || got[0].Launcher != "pathcli" || got[0].State != HealthOK {
			t.Fatalf("test again of retained path launcher pathcli = %+v, want 1 ok record", got)
		}

		// Complete list (partial=false) without codex prunes codex instead of probing it.
		before := len(checkedNow(f))
		partial = false
		s.InvalidateLauncherListCache("box")
		got = postCheck("codex")
		if len(got) != 0 {
			t.Fatalf("complete list without codex should not probe codex; got %+v", got)
		}
		if len(checkedNow(f)) != before {
			t.Fatalf("complete list unexpectedly probed missing launcher: %v", checkedNow(f)[before:])
		}
		if _, ok := s.LauncherHealth(ctx, "box", "codex"); ok {
			t.Fatal("complete list did not prune missing launcher codex")
		}
	})

	t.Run("rejects unknown, disallowed, hidden, desktop, external, and out-of-scope targets on partial list", func(t *testing.T) {
		h := newHealthCleanupHost(t)
		h.standalone = true
		ctx := t.Context()
		dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
		other := assistantwire.Device{ID: "other", Name: "other", Online: true, Reachable: true}
		h.SetDevices(dev, other)

		if err := h.MemStore().PutSetting(ctx, LaunchersManagedKey, []StoredLauncher{{
			ManagedLauncher: proto.ManagedLauncher{Name: "scoped-gw", Agent: "claude", BaseURL: "https://gw.example.com"},
			Share:           ShareSelected,
			ScopeMachines:   []string{"other"},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := h.MemStore().PutSetting(ctx, LaunchersHiddenKey, []string{"hidden-sh"}); err != nil {
			t.Fatal(err)
		}
		if err := h.MemStore().PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
			Version:     discoveredOptInVersion,
			Initialized: true,
			Enabled: []discoveredOptInEntry{
				{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "allowed-sh"), Machine: "box", Source: "zshrc", Launcher: "allowed-sh", Enabled: true},
				{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "hidden-sh"), Machine: "box", Source: "zshrc", Launcher: "hidden-sh", Enabled: true},
				{Key: discoveredEntryKey(proto.DiscoveredSourceDesktopApp, proto.SourceClaudeDesktop, ClaudeDesktopLauncher), Machine: "box", Source: proto.SourceClaudeDesktop, Launcher: ClaudeDesktopLauncher, Enabled: true},
			},
		}); err != nil {
			t.Fatal(err)
		}

		past := time.Now().UTC().Add(-time.Hour)
		seedHealthStoreRecords(t, h,
			LauncherHealth{Machine: "box", Launcher: "allowed-sh", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "box", Launcher: "hidden-sh", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "box", Launcher: "disabled-sh", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "box", Launcher: ClaudeDesktopLauncher, Agent: "claude", State: HealthFailing, Kind: ErrKindOther, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "box", Launcher: "codex-app", Agent: "codex", State: HealthFailing, Kind: ErrKindOther, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "box", Launcher: "scoped-gw", Channel: "scoped-gw", ChannelKind: proto.ChannelManaged, Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "box", Launcher: "deleted-gw", Channel: "deleted-gw", ChannelKind: proto.ChannelManaged, Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "box", Launcher: "seen-desktop", Agent: "claude", State: HealthFailing, Kind: ErrKindOther, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "box", Launcher: proto.ExternalLauncherName("vendor", "tool"), Agent: "claude", State: HealthFailing, Kind: ErrKindOther, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
			LauncherHealth{Machine: "other", Launcher: "remote-only", Agent: "claude", State: HealthFailing, Kind: ErrKindAuth, Error: "err", CheckedAt: past, Source: HealthSourceCheck, Fails: 1},
		)
		if err := h.MemStore().PutSetting(ctx, LaunchersZshrcKey, map[string][]proto.Launcher{
			"box": {
				{Name: "allowed-sh", Agent: "claude", Source: "zshrc"},
				{Name: "seen-desktop", Agent: "claude", Source: proto.SourceClaudeDesktop},
			},
		}); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var probed []string
		h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
			if target != "box" {
				return nil, assistantwire.ErrNoDevice
			}
			switch method {
			case assistantwire.DeviceLaunchersList:
				return map[string]any{
					"launchers": []proto.Launcher{
						{Name: "dsh", Agent: "dsh", Source: "dsh"},
						{Name: ClaudeDesktopLauncher, Agent: "claude", Source: proto.SourceClaudeDesktop},
					},
					"partial": true,
				}, nil
			case assistantwire.DeviceLaunchersCheck:
				raw, _ := json.Marshal(params)
				var req struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(raw, &req)
				mu.Lock()
				probed = append(probed, req.Name)
				mu.Unlock()
				return proto.LauncherCheck{OK: true, Millis: 9}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})

		c := New(h)
		rejected := []string{
			"does-not-exist",
			"bad;id",
			"remote-only",
			proto.ShellChannel("allowed-sh"),
			"hidden-sh",
			"disabled-sh",
			ClaudeDesktopLauncher,
			"codex-app",
			"seen-desktop",
			"scoped-gw",
			"deleted-gw",
			proto.ExternalLauncherName("vendor", "tool"),
		}
		for _, name := range rejected {
			out, _ := c.CheckMachine(ctx, dev, HealthConfig{}, false, name)
			if len(out) != 0 {
				t.Fatalf("partial CheckMachine(only=%q) returned records %+v, want empty", name, out)
			}
		}
		mu.Lock()
		gotProbed := slices.Clone(probed)
		mu.Unlock()
		if len(gotProbed) != 0 {
			t.Fatalf("rejected targets triggered probes: %v", gotProbed)
		}

		// Allowed retained shell launcher still probes cleanly.
		out, _ := c.CheckMachine(ctx, dev, HealthConfig{}, false, "allowed-sh")
		if len(out) != 1 || out[0].Launcher != "allowed-sh" || out[0].State != HealthOK {
			t.Fatalf("partial CheckMachine(only=allowed-sh) = %+v, want 1 ok record", out)
		}
	})
}

func TestCheckMachineChannelPartialListRetestsRetainedMissingChannel(t *testing.T) {
	s, f := launcherHealthHubL2(t)
	ctx := t.Context()
	f.mu.Lock()
	f.hello.Agents.LauncherHealth.Enabled = nil
	f.checks = map[string]proto.LauncherCheck{
		"box/mycc":  {OK: true, Agent: "claude", Millis: 11},
		"box/codex": {OK: true, Agent: "codex", Millis: 15},
	}
	f.mu.Unlock()

	if err := s.host.Store().PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
		Version:     discoveredOptInVersion,
		Initialized: true,
		Enabled: []discoveredOptInEntry{
			{Key: discoveredEntryKey(proto.DiscoveredSourceShellPath, "zshrc", "mycc"), Machine: "box", Source: "zshrc", Launcher: "mycc", Enabled: true},
		},
	}); err != nil {
		t.Fatal(err)
	}
	s.discoveredAllowAll = false

	past := time.Now().UTC().Add(-time.Hour)
	s.RecordHealth(ctx, "box", "mycc", HealthResult{Agent: "claude", Err: "shell key invalid", Source: HealthSourceCheck, At: past})
	s.RecordHealth(ctx, "box", "codex", HealthResult{Agent: "codex", Err: "codex failed", Source: HealthSourceCheck, At: past})
	s.RecordHealth(ctx, "box", ClaudeDesktopLauncher, HealthResult{Agent: "claude", Err: "desktop failed", Source: HealthSourceCheck, At: past})

	f.answerNode(assistantwire.DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
		if device == "box" {
			return map[string]any{"launchers": []proto.Launcher{dshRuntimeLauncher}, "partial": true}, nil
		}
		return map[string]any{"launchers": []proto.Launcher{{Name: "work"}}}, nil
	})

	postChannel := func(ch string) []LauncherHealth {
		t.Helper()
		var resp struct {
			Records []LauncherHealth `json:"records"`
		}
		raw := postJSON(t, s, "/api/v1/execution/health/check?machine=box&channel="+ch)
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode channel check response: %v", err)
		}
		return resp.Records
	}

	got := postChannel(proto.ShellChannel("mycc"))
	if len(got) != 1 || got[0].Launcher != "mycc" || got[0].State != HealthOK {
		t.Fatalf("channel check for shell:mycc on partial list = %+v, want 1 ok record", got)
	}
	// Missing native:codex record is still preserved until checked itself.
	if r, ok := s.LauncherHealth(ctx, "box", "codex"); !ok || r.State != HealthFailing {
		t.Fatalf("checking shell:mycc altered native:codex = %+v (ok=%v)", r, ok)
	}

	got = postChannel(proto.NativeChannel("codex"))
	if len(got) != 1 || got[0].Launcher != "codex" || got[0].State != HealthOK {
		t.Fatalf("channel check for native:codex on partial list = %+v, want 1 ok record", got)
	}

	before := len(checkedNow(f))
	for _, bad := range []string{proto.ShellChannel("unknown-sh"), proto.ShellChannel(ClaudeDesktopLauncher), "bogus-channel"} {
		if recs := postChannel(bad); len(recs) != 0 {
			t.Fatalf("channel check for %q returned %+v, want empty", bad, recs)
		}
	}
	if len(checkedNow(f)) != before {
		t.Fatalf("rejected channels triggered probes: %v", checkedNow(f)[before:])
	}
}

func TestCheckMachinePartialListExplicitOnlyProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := newHealthCleanupHost(t)
		h.standalone = true
		ctx := t.Context()
		dev := assistantwire.Device{ID: "box", Name: "box", Online: true, Reachable: true}
		h.SetDevices(dev)

		partial := rapid.Bool().Draw(rt, "partial")
		hasRecord := rapid.Bool().Draw(rt, "hasRecord")
		inList := rapid.Bool().Draw(rt, "inList")
		hidden := rapid.Bool().Draw(rt, "hidden")
		optIn := rapid.Bool().Draw(rt, "optIn")
		isDesktop := rapid.Bool().Draw(rt, "isDesktop")
		keepSibling := rapid.Bool().Draw(rt, "keepSibling")

		targetName := "my-shell"
		targetSource := "zshrc"
		if isDesktop {
			targetName = ClaudeDesktopLauncher
			targetSource = proto.SourceClaudeDesktop
		}

		if hidden {
			if err := h.MemStore().PutSetting(ctx, LaunchersHiddenKey, []string{targetName}); err != nil {
				rt.Fatal(err)
			}
		}
		var enabled []discoveredOptInEntry
		if optIn {
			kind := proto.DiscoveredSourceShellPath
			if isDesktop {
				kind = proto.DiscoveredSourceDesktopApp
			}
			enabled = append(enabled, discoveredOptInEntry{
				Key: discoveredEntryKey(kind, targetSource, targetName), Machine: "box", Source: targetSource, Launcher: targetName, Enabled: true,
			})
		}
		if err := h.MemStore().PutSetting(ctx, discoveredOptInKey, discoveredOptInStore{
			Version:     discoveredOptInVersion,
			Initialized: true,
			Enabled:     enabled,
		}); err != nil {
			rt.Fatal(err)
		}

		past := time.Now().UTC().Add(-time.Hour)
		var seed []LauncherHealth
		if hasRecord {
			seed = append(seed, LauncherHealth{
				Machine: "box", Launcher: targetName, Agent: "claude",
				State: HealthFailing, Kind: ErrKindAuth, Error: "prior", CheckedAt: past, Source: HealthSourceCheck, Fails: 1,
			})
		}
		if keepSibling {
			seed = append(seed, LauncherHealth{
				Machine: "box", Launcher: "sibling-sh", Agent: "claude",
				State: HealthFailing, Kind: ErrKindAuth, Error: "sibling-err", CheckedAt: past, Source: HealthSourceCheck, Fails: 2,
			})
		}
		if len(seed) > 0 {
			seedHealthStoreRecords(t, h, seed...)
		}

		reply := []proto.Launcher{{Name: "dsh", Agent: "dsh", Source: "dsh"}}
		if inList {
			reply = append(reply, proto.Launcher{Name: targetName, Agent: "claude", Source: targetSource})
		}

		var mu sync.Mutex
		var probed []string
		h.HandleCalls(func(_ context.Context, target, method string, params any) (any, error) {
			if target != "box" {
				return nil, assistantwire.ErrNoDevice
			}
			switch method {
			case assistantwire.DeviceLaunchersList:
				return map[string]any{"launchers": reply, "partial": partial}, nil
			case assistantwire.DeviceLaunchersCheck:
				raw, _ := json.Marshal(params)
				var req struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal(raw, &req)
				mu.Lock()
				probed = append(probed, req.Name)
				mu.Unlock()
				return proto.LauncherCheck{OK: true, Millis: 5}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})

		c := New(h)
		out, _ := c.CheckMachine(ctx, dev, HealthConfig{}, false, targetName)

		wantProbe := !isDesktop && !hidden && optIn && (inList || (partial && hasRecord))
		mu.Lock()
		gotProbed := slices.Clone(probed)
		mu.Unlock()
		if wantProbe {
			if !slices.Equal(gotProbed, []string{targetName}) {
				rt.Fatalf("wantProbe=true (partial=%v hasRecord=%v inList=%v hidden=%v optIn=%v isDesktop=%v): probed=%v",
					partial, hasRecord, inList, hidden, optIn, isDesktop, gotProbed)
			}
			if len(out) != 1 || out[0].Launcher != targetName || out[0].State != HealthOK {
				rt.Fatalf("want ok record for %q, got %+v", targetName, out)
			}
		} else {
			if len(gotProbed) != 0 || len(out) != 0 {
				rt.Fatalf("wantProbe=false (partial=%v hasRecord=%v inList=%v hidden=%v optIn=%v isDesktop=%v): probed=%v out=%+v",
					partial, hasRecord, inList, hidden, optIn, isDesktop, gotProbed, out)
			}
		}

		if keepSibling {
			_, siblingExists := c.LauncherHealth(ctx, "box", "sibling-sh")
			if partial && !siblingExists {
				rt.Fatal("partial explicit check deleted sibling missing shell launcher")
			}
			if !partial && siblingExists {
				rt.Fatal("complete explicit check failed to prune sibling missing shell launcher")
			}
		}
	})
}
