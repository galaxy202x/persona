package models

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func capsReadTestSettings() executionSettings {
	return executionSettings{Runtimes: []proto.RuntimeCapability{{
		Runtime:   "custom",
		Protocols: []proto.WireProtocol{proto.ProtocolAnthropicMessages},
		Managed:   true,
	}}}
}

func capsReadTestChannel() StoredChannel {
	return StoredChannel{
		Name:      "relay",
		BaseURL:   "https://relay.example.com",
		Endpoints: []proto.ChannelEndpoint{{Protocol: proto.ProtocolAnthropicMessages}},
		AliasNames: []ChannelAliasName{{
			Runtime: "custom",
			Name:    "relay-custom",
		}},
	}
}

func capsReadSeedChannel(t *testing.T, st *platformtest.MemStore) {
	t.Helper()
	if err := st.PutSetting(t.Context(), ExecChannelsKey, []StoredChannel{capsReadTestChannel()}); err != nil {
		t.Fatal(err)
	}
}

func capsReadSeedExecution(t *testing.T, st *platformtest.MemStore) {
	t.Helper()
	if err := st.PutSetting(t.Context(), executionSettingsKey, capsReadTestSettings()); err != nil {
		t.Fatal(err)
	}
}

func capsReadHasLauncher(list []StoredLauncher, name string) bool {
	return slices.ContainsFunc(list, func(l StoredLauncher) bool { return l.Name == name })
}

// A failed assistant.execution read returns the built-ins for that call only. It neither caches the absence of the
// custom runtimes nor advances the channel generation, so recovery is visible immediately.
func TestRuntimeCapsFailedExecutionReadDoesNotPoisonCache(t *testing.T) {
	ctx := t.Context()
	mem := &platformtest.MemStore{}
	capsReadSeedExecution(t, mem)
	c := New(&managedCacheTestHost{store: mem})

	c.execChannels.Mu.Lock()
	beforeGen := c.execChannels.gen
	c.execChannels.Mu.Unlock()
	mem.FailKey(executionSettingsKey, errors.New("database unavailable"))

	caps := c.RuntimeCaps(ctx)
	if _, ok := caps["custom"]; ok {
		t.Fatalf("caps while assistant.execution is unread contain the custom runtime: %+v", caps)
	}
	if _, ok := caps["claude"]; !ok {
		t.Fatalf("caps while assistant.execution is unread lost the built-in runtimes: %+v", caps)
	}
	c.execChannels.Mu.Lock()
	uncached := c.execChannels.caps == nil && c.execChannels.capsAt.IsZero() && c.execChannels.gen == beforeGen
	c.execChannels.Mu.Unlock()
	if !uncached {
		t.Fatal("a failed assistant.execution read wrote the runtime cache or advanced its generation")
	}

	mem.FailKey(executionSettingsKey, nil)
	caps, ok := c.runtimeCapsKnown(ctx)
	if !ok {
		t.Fatal("runtimeCapsKnown = false after assistant.execution recovered")
	}
	if _, ok := caps["custom"]; !ok {
		t.Fatalf("custom runtime is missing immediately after recovery: %+v", caps)
	}
	c.execChannels.Mu.Lock()
	cached := c.execChannels.caps != nil && !c.execChannels.capsAt.IsZero() && c.execChannels.gen == beforeGen+1
	c.execChannels.Mu.Unlock()
	if !cached {
		t.Fatal("a successful assistant.execution read did not cache and advance the runtime generation")
	}
}

// Both managed-launcher read paths report unknown when the custom runtimes are unread and keep no snapshot that
// treats the channel alias as absent. The next read, even in the same request memo, retries and sees it.
func TestStoredLaunchersFailedExecutionReadUnknownAndNotCached(t *testing.T) {
	for _, freshRead := range []bool{false, true} {
		name := "process cache"
		if freshRead {
			name = "fresh request read"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			mem := &platformtest.MemStore{}
			capsReadSeedChannel(t, mem)
			capsReadSeedExecution(t, mem)
			c := New(&managedCacheTestHost{store: mem})
			readCtx := ctx
			if freshRead {
				readCtx = c.freshModelRead(ctx)
			}

			mem.FailKey(executionSettingsKey, errors.New("database unavailable"))
			list, known := c.StoredLaunchersKnown(readCtx)
			if known {
				t.Fatalf("StoredLaunchersKnown = (len=%d, known=true) while assistant.execution is unread", len(list))
			}
			mc := &c.models.managedCache
			mc.mu.Lock()
			snap := mc.snap
			mc.mu.Unlock()
			if snap != nil {
				t.Fatal("the managed launchers process cache kept a snapshot built without custom runtimes")
			}
			if freshRead {
				memo, _ := readCtx.Value(SettingsMemoKey{}).(*settingsMemo)
				if memo == nil {
					t.Fatal("fresh read has no settings memo")
				}
				memo.mu.Lock()
				managed := memo.managed
				memo.mu.Unlock()
				if managed != nil {
					t.Fatal("the request memo kept managed launchers built without custom runtimes")
				}
			}

			mem.FailKey(executionSettingsKey, nil)
			list, known = c.StoredLaunchersKnown(readCtx)
			if !known {
				t.Fatal("StoredLaunchersKnown is still unknown after assistant.execution recovered")
			}
			if !capsReadHasLauncher(list, "relay-custom") {
				t.Fatalf("recovered launchers = %+v, want the custom-runtime channel alias relay-custom", list)
			}
			if !freshRead {
				mc.mu.Lock()
				snap = mc.snap
				mc.mu.Unlock()
				if snap == nil {
					t.Fatal("a successful cold read did not cache its managed-launchers snapshot")
				}
			}
		})
	}
}

// Mutation validation must not act on a launcher list missing custom-runtime aliases. A merely absent setting is
// still a valid empty runtime declaration.
func TestReadStoredLaunchersFailedExecutionRead(t *testing.T) {
	ctx := t.Context()
	mem := &platformtest.MemStore{}
	c := New(&managedCacheTestHost{store: mem})

	mem.FailKey(executionSettingsKey, errors.New("database unavailable"))
	if _, err := c.ReadStoredLaunchers(ctx); !errors.Is(err, errRuntimeCapsRead) || !errors.Is(err, errManagedLaunchersRead) {
		t.Fatalf("ReadStoredLaunchers error = %v, want errRuntimeCapsRead wrapped by errManagedLaunchersRead", err)
	}

	mem.FailKey(executionSettingsKey, nil)
	if _, err := c.ReadStoredLaunchers(ctx); err != nil {
		t.Fatalf("ReadStoredLaunchers with assistant.execution absent: %v", err)
	}
}

// Health pruning keys managed channel aliases by the runtime declarations. While those declarations are unread it
// must leave the alias's failure record alone; after recovery the alias is managed, so the record still stays.
func TestHealthRecordsKeepCustomChannelAliasWhenExecutionReadFails(t *testing.T) {
	ctx := t.Context()
	h := newHealthCleanupHost(t)
	mem := h.MemStore()
	capsReadSeedChannel(t, mem)
	capsReadSeedExecution(t, mem)
	record := LauncherHealth{
		Machine:   "box",
		Launcher:  "relay-custom",
		Agent:     "custom",
		State:     HealthFailing,
		Kind:      ErrKindAuth,
		Error:     "refused",
		CheckedAt: time.Now(),
	}
	if err := mem.PutSetting(ctx, LaunchersHealthKey, HealthStore{Records: []LauncherHealth{record}}); err != nil {
		t.Fatal(err)
	}
	c := New(h)

	mem.FailKey(executionSettingsKey, errors.New("database unavailable"))
	records := c.HealthRecords(ctx, "", "")
	if !slices.ContainsFunc(records, func(r LauncherHealth) bool { return r.Launcher == "relay-custom" }) {
		t.Fatalf("HealthRecords while assistant.execution is unread = %+v, want relay-custom kept", records)
	}

	mem.FailKey(executionSettingsKey, nil)
	list, known := c.StoredLaunchersKnown(ctx)
	if !known || !capsReadHasLauncher(list, "relay-custom") {
		t.Fatalf("StoredLaunchersKnown after recovery = (known=%v, list=%+v), want relay-custom", known, list)
	}
	records = c.HealthRecords(ctx, "", "")
	if !slices.ContainsFunc(records, func(r LauncherHealth) bool { return r.Launcher == "relay-custom" }) {
		t.Fatalf("HealthRecords after recovery = %+v, want relay-custom intact", records)
	}
	var stored HealthStore
	if _, err := mem.Setting(ctx, LaunchersHealthKey, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Records) != 1 || stored.Records[0].Launcher != "relay-custom" {
		t.Fatalf("stored health records = %+v, want only relay-custom", stored.Records)
	}
}
