package channelroute_test

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestThreadIdleTTLBounds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		hours int
		want  time.Duration
	}{
		{"zero defaults to 30 days", 0, channelroute.ThreadsKeepFor},
		{"negative defaults to 30 days", -5, channelroute.ThreadsKeepFor},
		{"min int defaults to 30 days", math.MinInt, channelroute.ThreadsKeepFor},
		{"one hour", 1, time.Hour},
		{"exact max hours", channel.MaxThreadIdleHours, time.Duration(channel.MaxThreadIdleHours) * time.Hour},
		{"above max clamps", channel.MaxThreadIdleHours + 10, time.Duration(channel.MaxThreadIdleHours) * time.Hour},
		{"max int clamps", math.MaxInt, time.Duration(channel.MaxThreadIdleHours) * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := channelroute.ThreadIdleTTL(tc.hours); got != tc.want {
				t.Fatalf("ThreadIdleTTL(%d) = %v, want %v", tc.hours, got, tc.want)
			}
		})
	}
}

func TestBindingActiveTTLBoundary(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const ttl = 2 * time.Hour
	for _, tc := range []struct {
		name    string
		binding assistantwire.ChannelThreadBinding
		ttl     time.Duration
		want    bool
	}{
		{
			name:    "exact ttl boundary stays active",
			binding: assistantwire.ChannelThreadBinding{SessionID: "s1", At: now.Add(-ttl)},
			ttl:     ttl,
			want:    true,
		},
		{
			name:    "one nanosecond past ttl expires",
			binding: assistantwire.ChannelThreadBinding{SessionID: "s1", At: now.Add(-ttl - time.Nanosecond)},
			ttl:     ttl,
			want:    false,
		},
		{
			name:    "future timestamp stays active",
			binding: assistantwire.ChannelThreadBinding{SessionID: "s1", At: now.Add(time.Minute)},
			ttl:     ttl,
			want:    true,
		},
		{
			name:    "empty session id is always inactive",
			binding: assistantwire.ChannelThreadBinding{MachineID: "m1", At: now},
			ttl:     ttl,
			want:    false,
		},
		{
			name:    "negative ttl expires current timestamp",
			binding: assistantwire.ChannelThreadBinding{SessionID: "s1", At: now},
			ttl:     -time.Nanosecond,
			want:    false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := channelroute.BindingActive(tc.binding, now, tc.ttl); got != tc.want {
				t.Fatalf("BindingActive = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCloneTopicsNilAndIsolation(t *testing.T) {
	fromNil := channelroute.CloneTopics(nil)
	if fromNil == nil || fromNil.Entities == nil || fromNil.Aliases == nil || len(fromNil.Entities) != 0 || len(fromNil.Aliases) != 0 {
		t.Fatalf("CloneTopics(nil) = %+v, want non-nil empty maps", fromNil)
	}

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	orig := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"t1": {Generation: 2, StructuredKey: "v2:topic:1:g:1", Binding: assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "s1", At: now}},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{"k1": "t1"},
	}
	cloned := channelroute.CloneTopics(orig)
	cloned.Aliases["k2"] = "t1"
	cloned.Entities["t2"] = assistantwire.ChannelTopic{Generation: 9}
	delete(cloned.Aliases, "k1")

	if len(orig.Aliases) != 1 || orig.Aliases["k1"] != "t1" || len(orig.Entities) != 1 || orig.Entities["t1"].Generation != 2 {
		t.Fatalf("mutating clone modified original: %+v", orig)
	}
}

func TestMatchingKeysProtectsAgainstReusedOpaqueKey(t *testing.T) {
	view := channel.View{ID: "chat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: true}}
	topicA := channelroute.TopicKey("g1", "tA")
	topicB := channelroute.TopicKey("g1", "tB")

	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"idA": {Generation: 1, StructuredKey: topicA},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{
			"reused-opaque": "idA",
		},
	}

	// Primary is structured topicB, alias is reused-opaque bound to topicA: drop alias, keep primary and topic.
	rTopic := channelroute.For(view, channel.ThreadModePerTopic)
	kB := rTopic.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g1", TopicID: "tB", Thread: "reused-opaque"})
	if kB.Primary() != topicB || kB.Alias() != "reused-opaque" || kB.Topic() != topicB {
		t.Fatalf("precondition failed: keys = %+v", kB)
	}
	matched := channelroute.MatchingKeys(topics, kB)
	if matched.Primary() != topicB || matched.Alias() != "" || matched.Topic() != topicB {
		t.Fatalf("mismatched structured primary = %+v, want alias cleared and primary/topic preserved", matched)
	}

	// Same structured topicA keeps both primary and alias.
	kA := rTopic.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g1", TopicID: "tA", Thread: "reused-opaque"})
	if got := channelroute.MatchingKeys(topics, kA); got.Primary() != topicA || got.Alias() != "reused-opaque" || got.Topic() != topicA {
		t.Fatalf("matching structured topic altered keys: %+v", got)
	}

	// Primary is reused opaque key (unknown chat kind under message policy), alias is structured topicB:
	// drop both alias and topic while keeping primary.
	rMsg := channelroute.ForSaved(view, channel.ThreadModeChannelDefault, channel.PrivatePolicyTarget(), channel.GroupPolicyMessage(), nil)
	kLegacyPrim := rMsg.Keys(channel.Message{ChatKind: "", ChatID: "g1", TopicID: "tB", Thread: "reused-opaque"})
	if kLegacyPrim.Primary() != "reused-opaque" || kLegacyPrim.Alias() != topicB || kLegacyPrim.Topic() != topicB {
		t.Fatalf("precondition failed for legacy-primary keys: %+v", kLegacyPrim)
	}
	stripped := channelroute.MatchingKeys(topics, kLegacyPrim)
	if stripped.Primary() != "reused-opaque" || stripped.Alias() != "" || stripped.Topic() != "" {
		t.Fatalf("mismatched opaque primary = %+v, want both alias and topic cleared", stripped)
	}

	// nil topics leaves keys untouched.
	if got := channelroute.MatchingKeys(nil, kB); got != kB {
		t.Fatalf("MatchingKeys(nil, kB) = %+v, want %+v", got, kB)
	}
}

func TestBindKeysJoinPrecedenceAndImmutability(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const ttl = 2 * time.Hour
	view := channel.View{ID: "chat", Capabilities: channel.Capabilities{Threads: true}}
	routing := channelroute.For(view, channel.ThreadModePerTopic)
	keys := routing.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g", TopicID: "t", Thread: "opaque"})
	if keys.Primary() == "" || keys.Alias() == "" {
		t.Fatalf("expected dual keys, got %+v", keys)
	}

	for _, tc := range []struct {
		name        string
		primary     assistantwire.ChannelTopic
		alias       assistantwire.ChannelTopic
		wantSession wireids.SessionID
		wantAt      time.Time
		wantGen     uint64
	}{
		{
			name:        "active primary beats newer active alias",
			primary:     assistantwire.ChannelTopic{Generation: 2, Binding: assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "primary", At: now.Add(-time.Hour)}},
			alias:       assistantwire.ChannelTopic{Generation: 4, Binding: assistantwire.ChannelThreadBinding{MachineID: "m2", SessionID: "alias", At: now.Add(-time.Minute)}},
			wantSession: "primary",
			wantAt:      now.Add(-time.Hour),
			wantGen:     5,
		},
		{
			name:        "expired primary falls back to active alias",
			primary:     assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "expired", At: now.Add(-3 * time.Hour)}},
			alias:       assistantwire.ChannelTopic{Generation: 3, Binding: assistantwire.ChannelThreadBinding{MachineID: "m2", SessionID: "active-alias", At: now.Add(-time.Minute)}},
			wantSession: "active-alias",
			wantAt:      now.Add(-time.Minute),
			wantGen:     4,
		},
		{
			name:        "newer reset on alias clears active primary",
			primary:     assistantwire.ChannelTopic{Generation: 2, Binding: assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "active-primary", At: now.Add(-10 * time.Minute)}},
			alias:       assistantwire.ChannelTopic{Generation: 3, Binding: assistantwire.ChannelThreadBinding{At: now.Add(-time.Minute)}},
			wantSession: "",
			wantAt:      now.Add(-time.Minute),
			wantGen:     4,
		},
		{
			name:        "older reset on alias does not clear primary",
			primary:     assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "active-primary", At: now.Add(-time.Minute)}},
			alias:       assistantwire.ChannelTopic{Generation: 2, Binding: assistantwire.ChannelThreadBinding{At: now.Add(-10 * time.Minute)}},
			wantSession: "active-primary",
			wantAt:      now.Add(-time.Minute),
			wantGen:     3,
		},
		{
			name:        "reset on primary is preserved against newer active alias",
			primary:     assistantwire.ChannelTopic{Generation: 2, Binding: assistantwire.ChannelThreadBinding{At: now.Add(-10 * time.Minute)}},
			alias:       assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{MachineID: "m2", SessionID: "active-alias", At: now.Add(-time.Minute)}},
			wantSession: "",
			wantAt:      now.Add(-10 * time.Minute),
			wantGen:     3,
		},
		{
			name:        "both expired keeps primary",
			primary:     assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "old-primary", At: now.Add(-4 * time.Hour)}},
			alias:       assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{MachineID: "m2", SessionID: "old-alias", At: now.Add(-3 * time.Hour)}},
			wantSession: "old-primary",
			wantAt:      now.Add(-4 * time.Hour),
			wantGen:     2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := &assistantwire.ChannelTopics{
				Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
					"id-primary": tc.primary,
					"id-alias":   tc.alias,
				},
				Aliases: map[string]assistantwire.ChannelTopicID{
					keys.Primary(): "id-primary",
					keys.Alias():   "id-alias",
					"extra-alias":  "id-alias",
				},
			}
			snapshot := channelroute.CloneTopics(before)

			after := channelroute.BindKeys(before, keys, "id-primary", now, ttl)

			// Original snapshot must remain untouched.
			if !reflect.DeepEqual(before, snapshot) {
				t.Fatalf("BindKeys mutated input: got %+v, want %+v", before, snapshot)
			}
			if _, stillExists := after.Entities["id-alias"]; stillExists {
				t.Fatalf("joined alias entity was not deleted: %+v", after.Entities)
			}
			for _, k := range []string{keys.Primary(), keys.Alias(), "extra-alias"} {
				if after.Aliases[k] != "id-primary" {
					t.Fatalf("alias %q = %q, want id-primary", k, after.Aliases[k])
				}
			}
			got := after.Entities["id-primary"]
			if got.Binding.SessionID != tc.wantSession || !got.Binding.At.Equal(tc.wantAt) || got.Generation != tc.wantGen || got.StructuredKey != keys.Topic() {
				t.Fatalf("joined entity = %+v, want session=%q at=%v gen=%d structured=%q",
					got, tc.wantSession, tc.wantAt, tc.wantGen, keys.Topic())
			}
		})
	}
}

func TestResetBindingPreservesAliasesAndStructuredKey(t *testing.T) {
	t0 := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Hour)
	t2 := t1.Add(time.Hour)
	orig := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"t1": {
				Generation:    1,
				StructuredKey: channelroute.TopicKey("g", "root"),
				Binding:       assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "s1", At: t0},
			},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{
			channelroute.TopicKey("g", "root"): "t1",
			"g:root":                           "t1",
		},
	}
	snapshot := channelroute.CloneTopics(orig)

	reset1 := channelroute.ResetBinding(orig, "t1", t1)
	if !reflect.DeepEqual(orig, snapshot) {
		t.Fatalf("ResetBinding mutated original: %+v", orig)
	}
	topic := reset1.Entities["t1"]
	if topic.Generation != 2 || topic.Binding.SessionID != "" || topic.Binding.MachineID != "" || !topic.Binding.At.Equal(t1) {
		t.Fatalf("after first reset: %+v", topic)
	}
	if topic.StructuredKey != channelroute.TopicKey("g", "root") || len(reset1.Aliases) != 2 {
		t.Fatalf("reset lost structured key or aliases: %+v", reset1)
	}
	if channelroute.BindingActive(topic.Binding, t1, channelroute.ThreadsKeepFor) {
		t.Fatal("reset binding must not be active")
	}
	if legacy := channelroute.LegacyBindings(reset1); len(legacy) != 0 {
		t.Fatalf("reset topic must not appear in LegacyBindings: %+v", legacy)
	}

	reset2 := channelroute.ResetBinding(reset1, "t1", t2)
	if reset2.Entities["t1"].Generation != 3 || !reset2.Entities["t1"].Binding.At.Equal(t2) {
		t.Fatalf("after second reset: %+v", reset2.Entities["t1"])
	}
}

func TestPruneExactExpiryKeptProtectionAndTieBreaking(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const keepFor = 24 * time.Hour

	t.Run("exact expiry boundary, dangling alias cleanup, and kept override", func(t *testing.T) {
		topics := &assistantwire.ChannelTopics{
			Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
				"exact":        {Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "s1", At: now.Add(-keepFor)}},
				"expired":      {Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "s2", At: now.Add(-keepFor - time.Nanosecond)}},
				"expired-kept": {Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "s3", At: now.Add(-keepFor - time.Hour)}},
			},
			Aliases: map[string]assistantwire.ChannelTopicID{
				"k-exact":        "exact",
				"k-expired":      "expired",
				"k-expired-kept": "expired-kept",
				"k-dangling":     "missing-id",
			},
		}
		channelroute.Prune(topics, now, keepFor, func(id assistantwire.ChannelTopicID) bool {
			return id == "expired-kept"
		})
		if _, ok := topics.Entities["exact"]; !ok || topics.Aliases["k-exact"] != "exact" {
			t.Fatalf("exact expiry boundary was pruned: %+v", topics)
		}
		if _, ok := topics.Entities["expired"]; ok || topics.Aliases["k-expired"] != "" {
			t.Fatalf("expired non-kept entity survived: %+v", topics)
		}
		if _, ok := topics.Entities["expired-kept"]; !ok || topics.Aliases["k-expired-kept"] != "expired-kept" {
			t.Fatalf("kept expired entity was pruned: %+v", topics)
		}
		if _, ok := topics.Aliases["k-dangling"]; ok {
			t.Fatalf("dangling alias survived Prune: %+v", topics.Aliases)
		}
	})

	t.Run("deterministic ID tie-breaking and multi-alias atomicity over budget", func(t *testing.T) {
		for round := range 5 {
			topics := &assistantwire.ChannelTopics{
				Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{},
				Aliases:  map[string]assistantwire.ChannelTopicID{},
			}
			// Create ThreadsKeep+3 aliases across entities sharing the exact same timestamp.
			// Entity "id-000" owns 2 aliases; evicting id-000 (2), id-001 (1) brings len(Aliases) to ThreadsKeep.
			for i := range channelroute.ThreadsKeep + 2 {
				id := assistantwire.ChannelTopicID(fmt.Sprintf("id-%04d", i))
				topics.Entities[id] = assistantwire.ChannelTopic{
					Generation: 1,
					Binding:    assistantwire.ChannelThreadBinding{SessionID: wireids.SessionID(id), At: now},
				}
				topics.Aliases[fmt.Sprintf("a-%04d", i)] = id
			}
			topics.Aliases["a-0000-second"] = "id-0000" // total aliases = ThreadsKeep + 3

			channelroute.Prune(topics, now, keepFor, func(id assistantwire.ChannelTopicID) bool {
				return id == "id-0001" // protect id-0001 despite earlier ID
			})
			if len(topics.Aliases) != channelroute.ThreadsKeep {
				t.Fatalf("round %d: aliases = %d, want %d", round, len(topics.Aliases), channelroute.ThreadsKeep)
			}
			if _, ok := topics.Entities["id-0000"]; ok || topics.Aliases["a-0000"] != "" || topics.Aliases["a-0000-second"] != "" {
				t.Fatalf("round %d: lowest non-kept tied id-0000 and both its aliases should be evicted", round)
			}
			if _, ok := topics.Entities["id-0001"]; !ok {
				t.Fatalf("round %d: kept id-0001 was evicted", round)
			}
			if _, ok := topics.Entities["id-0002"]; ok {
				t.Fatalf("round %d: next lowest non-kept tied id-0002 should be evicted", round)
			}
			if _, ok := topics.Entities["id-0003"]; !ok {
				t.Fatalf("round %d: id-0003 should survive once budget reached", round)
			}
		}
	})

	t.Run("kept entities exceeding alias budget all survive", func(t *testing.T) {
		topics := &assistantwire.ChannelTopics{
			Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{},
			Aliases:  map[string]assistantwire.ChannelTopicID{},
		}
		for i := range channelroute.ThreadsKeep + 5 {
			id := assistantwire.ChannelTopicID(fmt.Sprintf("kept-%04d", i))
			topics.Entities[id] = assistantwire.ChannelTopic{
				Generation: 1,
				Binding:    assistantwire.ChannelThreadBinding{SessionID: wireids.SessionID(id), At: now},
			}
			topics.Aliases[fmt.Sprintf("k-%04d", i)] = id
		}
		topics.Entities["unkept"] = assistantwire.ChannelTopic{
			Generation: 1,
			Binding:    assistantwire.ChannelThreadBinding{SessionID: "u", At: now},
		}
		topics.Aliases["k-unkept"] = "unkept"

		channelroute.Prune(topics, now, keepFor, func(id assistantwire.ChannelTopicID) bool {
			return strings.HasPrefix(string(id), "kept-")
		})
		if _, ok := topics.Entities["unkept"]; ok || topics.Aliases["k-unkept"] != "" {
			t.Fatal("non-kept entity should be evicted when kept entities exceed budget")
		}
		if len(topics.Entities) != channelroute.ThreadsKeep+5 || len(topics.Aliases) != channelroute.ThreadsKeep+5 {
			t.Fatalf("kept entities count = %d/%d, want all %d preserved",
				len(topics.Entities), len(topics.Aliases), channelroute.ThreadsKeep+5)
		}
	})
}

func TestLegacyBindingsAndRestoreTopicsBoundaries(t *testing.T) {
	if got := channelroute.LegacyBindings(nil); got != nil {
		t.Fatalf("LegacyBindings(nil) = %v, want nil", got)
	}

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"bound":   {Generation: 1, Binding: assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "s1", At: now}},
			"unbound": {Generation: 1, Binding: assistantwire.ChannelThreadBinding{At: now}},
			"reset":   {Generation: 2, Binding: assistantwire.ChannelThreadBinding{At: now}},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{
			"k-bound":    "bound",
			"k-unbound":  "unbound",
			"k-reset":    "reset",
			"k-dangling": "ghost",
		},
	}
	rows := channelroute.LegacyBindings(topics)
	if len(rows) != 1 || rows["k-bound"] == nil || rows["k-bound"].SessionID != "s1" {
		t.Fatalf("LegacyBindings = %+v, want only k-bound", rows)
	}
	// Mutating returned pointer must not mutate topics.
	rows["k-bound"].SessionID = "mutated"
	if topics.Entities["bound"].Binding.SessionID != "s1" {
		t.Fatal("mutating LegacyBindings result mutated ChannelTopics")
	}

	// RestoreTopics ignores empty keys, nil bindings, and empty sessions; isolates same session across machines;
	// merges same (machine, session) keeping latest At and v2:topic: StructuredKey.
	topicKey := channelroute.TopicKey("g1", "root")
	restored1 := channelroute.RestoreTopics(map[string]*assistantwire.ChannelThreadBinding{
		"":         {MachineID: "m1", SessionID: "s1", At: now},
		"nil-row":  nil,
		"no-sess":  {MachineID: "m1", SessionID: "", At: now},
		"legacy-k": {MachineID: "m1", SessionID: "shared", At: now.Add(-time.Hour)},
		topicKey:   {MachineID: "m1", SessionID: "shared", At: now},
		"other-m":  {MachineID: "m2", SessionID: "shared", At: now},
	}, "seed-1")
	if len(restored1.Aliases) != 3 || len(restored1.Entities) != 2 {
		t.Fatalf("restored aliases=%d entities=%d, want 3 aliases and 2 entities", len(restored1.Aliases), len(restored1.Entities))
	}
	sharedID := restored1.Aliases["legacy-k"]
	if sharedID == "" || restored1.Aliases[topicKey] != sharedID {
		t.Fatalf("same (machine, session) did not share entity: %+v", restored1.Aliases)
	}
	if restored1.Aliases["other-m"] == sharedID {
		t.Fatal("different machines with same session id must not share one topic entity")
	}
	ent := restored1.Entities[sharedID]
	if ent.Generation != 1 || !ent.Binding.At.Equal(now) || ent.StructuredKey != topicKey {
		t.Fatalf("merged entity = %+v, want gen=1 latest At and StructuredKey=%q", ent, topicKey)
	}

	restored2 := channelroute.RestoreTopics(map[string]*assistantwire.ChannelThreadBinding{
		"legacy-k": {MachineID: "m1", SessionID: "shared", At: now},
	}, "seed-2")
	if restored2.Aliases["legacy-k"] == sharedID {
		t.Fatal("distinct import seeds must derive distinct topic IDs")
	}
}

func TestRapidRestoreTopicsAndLegacyBindingsRoundTrip(t *testing.T) {
	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var sharedConvObserved, skippedRowObserved int

	rapid.Check(t, func(rt *rapid.T) {
		seed := assistantwire.ChannelTopicID(rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(rt, "seed"))
		// Drawing >= 8 valid rows across 2x3=6 conversations guarantees shared conversations by pigeonhole.
		n := rapid.IntRange(8, 20).Draw(rt, "rowCount")
		rows := make(map[string]*assistantwire.ChannelThreadBinding, n+2)
		rows[""] = &assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "s1", At: baseTime}
		rows["nil-row"] = nil
		type conv struct{ m, s string }
		validByKey := make(map[string]assistantwire.ChannelThreadBinding)
		maxAtByConv := make(map[conv]time.Time)
		keysByConv := make(map[conv][]string)

		for i := range n {
			var key string
			switch rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("keyKind%d", i)) {
			case 0:
				key = channelroute.TopicKey(
					rapid.SampledFrom([]string{"g1", "g2", "g:3"}).Draw(rt, fmt.Sprintf("chat%d", i)),
					fmt.Sprintf("t%d", i),
				)
			case 1:
				key = channelroute.GroupKey(fmt.Sprintf("g-%d", i))
			default:
				key = fmt.Sprintf("opaque-%d", i)
			}

			switch rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("rowKind%d", i)) {
			case 0:
				rows[key] = &assistantwire.ChannelThreadBinding{
					MachineID: wireids.MachineID(rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, fmt.Sprintf("m%d", i))),
					SessionID: "",
					At:        baseTime.Add(time.Duration(rapid.IntRange(0, 100).Draw(rt, fmt.Sprintf("sec%d", i))) * time.Second),
				}
			default:
				rows[key] = &assistantwire.ChannelThreadBinding{
					MachineID: wireids.MachineID(rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, fmt.Sprintf("m%d", i))),
					SessionID: wireids.SessionID(rapid.SampledFrom([]string{"s1", "s2", "s3"}).Draw(rt, fmt.Sprintf("s%d", i))),
					At:        baseTime.Add(time.Duration(rapid.IntRange(0, 1000).Draw(rt, fmt.Sprintf("sec%d", i))) * time.Second),
				}
			}
		}

		// Independent specification model over the final deduplicated input map.
		for k, b := range rows {
			if k == "" || b == nil || b.SessionID == "" {
				skippedRowObserved++
				continue
			}
			validByKey[k] = *b
			c := conv{string(b.MachineID), string(b.SessionID)}
			keysByConv[c] = append(keysByConv[c], k)
			if prev, ok := maxAtByConv[c]; !ok || b.At.After(prev) {
				maxAtByConv[c] = b.At
			}
		}
		for _, ks := range keysByConv {
			if len(ks) >= 2 {
				sharedConvObserved++
			}
		}

		restored := channelroute.RestoreTopics(rows, seed)
		if len(restored.Aliases) != len(validByKey) {
			rt.Fatalf("aliases = %d, want %d valid keys", len(restored.Aliases), len(validByKey))
		}
		if len(restored.Entities) != len(keysByConv) {
			rt.Fatalf("entities = %d, want %d distinct conversations", len(restored.Entities), len(keysByConv))
		}

		// Two keys share an entity ID iff they belong to the same (MachineID, SessionID).
		for c, ks := range keysByConv {
			slices.Sort(ks)
			firstID := restored.Aliases[ks[0]]
			if firstID == "" {
				rt.Fatalf("missing alias for %q", ks[0])
			}
			ent, ok := restored.Entities[firstID]
			if !ok || ent.Generation != 1 {
				rt.Fatalf("entity for %q missing or gen != 1: %+v", ks[0], ent)
			}
			if !ent.Binding.At.Equal(maxAtByConv[c]) || string(ent.Binding.MachineID) != c.m || string(ent.Binding.SessionID) != c.s {
				rt.Fatalf("entity binding = %+v, want (%s,%s) at %v", ent.Binding, c.m, c.s, maxAtByConv[c])
			}
			for _, k := range ks[1:] {
				if restored.Aliases[k] != firstID {
					rt.Fatalf("keys %q and %q for same conversation mapped to different entities %q vs %q",
						ks[0], k, firstID, restored.Aliases[k])
				}
			}
		}

		// Projecting back to LegacyBindings and restoring again with the same seed is strictly idempotent.
		projected := channelroute.LegacyBindings(restored)
		if len(projected) != len(validByKey) {
			rt.Fatalf("projected len = %d, want %d", len(projected), len(validByKey))
		}
		for k, orig := range validByKey {
			got := projected[k]
			c := conv{string(orig.MachineID), string(orig.SessionID)}
			if got == nil || got.MachineID != orig.MachineID || got.SessionID != orig.SessionID || !got.At.Equal(maxAtByConv[c]) {
				rt.Fatalf("projected[%q] = %+v, want (%s,%s) at %v", k, got, c.m, c.s, maxAtByConv[c])
			}
		}
		roundTripped := channelroute.RestoreTopics(projected, seed)
		if !reflect.DeepEqual(roundTripped, restored) {
			rt.Fatalf("RestoreTopics(LegacyBindings(t), seed) is not idempotent:\n got  %+v\n want %+v", roundTripped, restored)
		}
	})

	if sharedConvObserved == 0 || skippedRowObserved == 0 {
		t.Fatalf("property test coverage was vacuous: sharedConv=%d skippedRows=%d", sharedConvObserved, skippedRowObserved)
	}
}

type topicsMachine struct {
	topics      *assistantwire.ChannelTopics
	now         time.Time
	ttl         time.Duration
	keepFor     time.Duration
	nextTopicNo int
	// Independent reference tracking for monotonicity and bound-session checks.
	maxGenSeen map[assistantwire.ChannelTopicID]uint64
	opsRun     int
	joinsRun   int
	resetsRun  int
	prunesRun  int
}

func (m *topicsMachine) init() {
	m.topics = channelroute.CloneTopics(nil)
	m.now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	m.ttl = 2 * time.Hour
	m.keepFor = 6 * time.Hour
	m.maxGenSeen = map[assistantwire.ChannelTopicID]uint64{}
}

func (m *topicsMachine) allocID() assistantwire.ChannelTopicID {
	m.nextTopicNo++
	return assistantwire.ChannelTopicID(fmt.Sprintf("topic-%03d", m.nextTopicNo))
}

func (m *topicsMachine) JoinOpaqueAndTopic(rt *rapid.T) {
	view := channel.View{ID: "chat", Capabilities: channel.Capabilities{Threads: true}}
	routing := channelroute.For(view, channel.ThreadModePerTopic)
	suffix := m.allocID()
	opaqueKey := "join-leg-" + string(suffix)
	topicName := "join-top-" + string(suffix)

	// Step 1: bind opaque key alone (no StructuredKey).
	opaqueKeys := routing.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g-join", Thread: opaqueKey})
	aliasID := m.allocID()
	m.topics = channelroute.BindKeys(m.topics, opaqueKeys, aliasID, m.now, m.ttl)
	if rapid.Bool().Draw(rt, "aliasSession") {
		ent := m.topics.Entities[aliasID]
		ent.Binding = assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "s-alias", At: m.now}
		m.topics.Entities[aliasID] = ent
	}
	if rapid.Bool().Draw(rt, "aliasReset") {
		m.topics = channelroute.ResetBinding(m.topics, aliasID, m.now.Add(time.Second))
	}

	// Step 2: bind structured topic alone on a distinct entity.
	topicOnlyKeys := routing.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g-join", TopicID: topicName})
	primaryID := m.allocID()
	m.topics = channelroute.BindKeys(m.topics, topicOnlyKeys, primaryID, m.now, m.ttl)
	if rapid.Bool().Draw(rt, "primarySession") {
		ent := m.topics.Entities[primaryID]
		ent.Binding = assistantwire.ChannelThreadBinding{MachineID: "m1", SessionID: "s-primary", At: m.now}
		m.topics.Entities[primaryID] = ent
	}
	if rapid.Bool().Draw(rt, "primaryReset") {
		m.topics = channelroute.ResetBinding(m.topics, primaryID, m.now)
	}

	// Step 3: join both via dual-key message and check independent join-precedence oracle.
	dualKeys := channelroute.ResolveRouteKeys(m.topics,
		routing.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g-join", TopicID: topicName, Thread: opaqueKey}),
		m.now, m.ttl)
	before := channelroute.CloneTopics(m.topics)
	primEnt, aliasEnt := before.Entities[primaryID], before.Entities[aliasID]
	next := channelroute.BindKeys(m.topics, dualKeys, primaryID, m.now, m.ttl)
	if !reflect.DeepEqual(m.topics, before) {
		rt.Fatal("BindKeys mutated caller topics during join")
	}
	wantGen := max(primEnt.Generation, aliasEnt.Generation) + 1
	if next.Entities[primaryID].Generation != wantGen {
		rt.Fatalf("join generation = %d, want %d", next.Entities[primaryID].Generation, wantGen)
	}
	if _, exists := next.Entities[aliasID]; exists {
		rt.Fatalf("joined alias entity %q still exists", aliasID)
	}
	primReset := primEnt.Generation > 1 && primEnt.Binding.SessionID == ""
	aliasReset := aliasEnt.Generation > 1 && aliasEnt.Binding.SessionID == ""
	wantBinding := primEnt.Binding
	if (aliasReset && aliasEnt.Binding.At.After(primEnt.Binding.At)) ||
		(!primReset && !channelroute.BindingActive(primEnt.Binding, m.now, m.ttl) && channelroute.BindingActive(aliasEnt.Binding, m.now, m.ttl)) {
		wantBinding = aliasEnt.Binding
	}
	if next.Entities[primaryID].Binding != wantBinding {
		rt.Fatalf("join binding = %+v, want %+v", next.Entities[primaryID].Binding, wantBinding)
	}
	m.topics = next
	m.joinsRun++
	m.opsRun++
}

func (m *topicsMachine) BindLegacyOpaque(rt *rapid.T) {
	view := channel.View{ID: "chat", Capabilities: channel.Capabilities{Threads: true}}
	routing := channelroute.For(view, channel.ThreadModePerTopic)
	msg := channel.Message{
		ChatKind: channel.ChatKindTopic,
		ChatID:   rapid.SampledFrom([]string{"g1", "g2"}).Draw(rt, "chat"),
		TopicID:  "",
		Thread:   rapid.SampledFrom([]string{"leg1", "leg2", "leg3"}).Draw(rt, "thread"),
	}
	keys := channelroute.ResolveRouteKeys(m.topics, routing.Keys(msg), m.now, m.ttl)
	if keys.Primary() == "" {
		return
	}
	id := m.topics.Aliases[keys.Primary()]
	if id == "" {
		id = m.allocID()
	}
	before := channelroute.CloneTopics(m.topics)
	next := channelroute.BindKeys(m.topics, keys, id, m.now, m.ttl)
	if !reflect.DeepEqual(m.topics, before) {
		rt.Fatal("BindKeys mutated caller topics on opaque bind")
	}
	m.topics = next
	m.opsRun++
}

func (m *topicsMachine) BindMessage(rt *rapid.T) {
	view := channel.View{ID: "chat", Capabilities: channel.Capabilities{Threads: true}}
	routing := channelroute.For(view, channel.ThreadModePerTopic)
	msg := channel.Message{
		ChatKind: channel.ChatKindTopic,
		ChatID:   rapid.SampledFrom([]string{"g1", "g2"}).Draw(rt, "chat"),
		TopicID:  rapid.SampledFrom([]string{"t1", "t2", "t3", "t4"}).Draw(rt, "topic"),
		Thread:   rapid.SampledFrom([]string{"", "leg1", "leg2", "leg3"}).Draw(rt, "thread"),
	}
	keys := channelroute.ResolveRouteKeys(m.topics, routing.Keys(msg), m.now, m.ttl)
	if keys.Primary() == "" {
		return
	}
	primaryID := m.topics.Aliases[keys.Primary()]
	aliasID := m.topics.Aliases[keys.Alias()]
	id := cmp.Or(primaryID, aliasID)
	if id == "" {
		id = m.allocID()
	}
	joining := primaryID != "" && aliasID != "" && primaryID != aliasID
	if joining {
		m.joinsRun++
	}
	before := channelroute.CloneTopics(m.topics)
	next := channelroute.BindKeys(m.topics, keys, id, m.now, m.ttl)
	if !reflect.DeepEqual(m.topics, before) {
		rt.Fatal("BindKeys mutated caller topics")
	}
	if joining {
		primEnt, aliasEnt := before.Entities[primaryID], before.Entities[aliasID]
		wantGen := max(primEnt.Generation, aliasEnt.Generation) + 1
		if next.Entities[primaryID].Generation != wantGen {
			rt.Fatalf("join generation = %d, want %d", next.Entities[primaryID].Generation, wantGen)
		}
		if _, exists := next.Entities[aliasID]; exists {
			rt.Fatalf("joined alias entity %q still exists", aliasID)
		}
		// Independent join binding precedence check.
		primReset := primEnt.Generation > 1 && primEnt.Binding.SessionID == ""
		aliasReset := aliasEnt.Generation > 1 && aliasEnt.Binding.SessionID == ""
		wantBinding := primEnt.Binding
		if (aliasReset && aliasEnt.Binding.At.After(primEnt.Binding.At)) ||
			(!primReset && !channelroute.BindingActive(primEnt.Binding, m.now, m.ttl) && channelroute.BindingActive(aliasEnt.Binding, m.now, m.ttl)) {
			wantBinding = aliasEnt.Binding
		}
		if next.Entities[primaryID].Binding != wantBinding {
			rt.Fatalf("join binding = %+v, want %+v", next.Entities[primaryID].Binding, wantBinding)
		}
	}
	m.topics = next
	m.opsRun++
}

func (m *topicsMachine) AttachSession(rt *rapid.T) {
	if len(m.topics.Entities) == 0 {
		return
	}
	ids := slices.Sorted(maps.Keys(m.topics.Entities))
	id := rapid.SampledFrom(ids).Draw(rt, "entity")
	ent := m.topics.Entities[id]
	ent.Binding = assistantwire.ChannelThreadBinding{
		MachineID: "m1",
		SessionID: wireids.SessionID(rapid.SampledFrom([]string{"s1", "s2", "s3", "s4"}).Draw(rt, "session")),
		At:        m.now,
	}
	m.topics.Entities[id] = ent
	m.opsRun++
}

func (m *topicsMachine) Reset(rt *rapid.T) {
	if len(m.topics.Entities) == 0 {
		return
	}
	ids := slices.Sorted(maps.Keys(m.topics.Entities))
	id := rapid.SampledFrom(ids).Draw(rt, "entity")
	before := channelroute.CloneTopics(m.topics)
	prevGen := before.Entities[id].Generation
	next := channelroute.ResetBinding(m.topics, id, m.now)
	if !reflect.DeepEqual(m.topics, before) {
		rt.Fatal("ResetBinding mutated caller topics")
	}
	if next.Entities[id].Generation != prevGen+1 || next.Entities[id].Binding.SessionID != "" {
		rt.Fatalf("reset entity invalid: %+v (prevGen=%d)", next.Entities[id], prevGen)
	}
	m.topics = next
	m.resetsRun++
	m.opsRun++
}

func (m *topicsMachine) AdvanceClock(rt *rapid.T) {
	step := time.Duration(rapid.IntRange(1, 240).Draw(rt, "minutes")) * time.Minute
	m.now = m.now.Add(step)
	m.opsRun++
}

func (m *topicsMachine) Prune(rt *rapid.T) {
	var keepID assistantwire.ChannelTopicID
	if len(m.topics.Entities) > 0 && rapid.Bool().Draw(rt, "keepOne") {
		ids := slices.Sorted(maps.Keys(m.topics.Entities))
		keepID = rapid.SampledFrom(ids).Draw(rt, "keepID")
	}
	keep := func(id assistantwire.ChannelTopicID) bool { return keepID != "" && id == keepID }
	channelroute.Prune(m.topics, m.now, m.keepFor, keep)

	// Kept entity must survive even if expired.
	if keepID != "" {
		if _, ok := m.topics.Entities[keepID]; !ok {
			rt.Fatalf("Prune removed kept entity %q", keepID)
		}
	}
	// No non-kept expired entity may survive.
	for id, ent := range m.topics.Entities {
		if !keep(id) && m.now.Sub(ent.Binding.At) > m.keepFor {
			rt.Fatalf("expired non-kept entity %q survived Prune (age=%v > %v)", id, m.now.Sub(ent.Binding.At), m.keepFor)
		}
	}
	// Prune must be strictly idempotent at the same timestamp.
	again := channelroute.CloneTopics(m.topics)
	channelroute.Prune(again, m.now, m.keepFor, keep)
	if !reflect.DeepEqual(again, m.topics) {
		rt.Fatalf("second Prune mutated state:\n first  %+v\n second %+v", m.topics, again)
	}
	m.prunesRun++
	m.opsRun++
}

func (m *topicsMachine) Check(rt *rapid.T) {
	// 1. Referential integrity: every alias must point to an existing entity.
	for key, id := range m.topics.Aliases {
		if _, ok := m.topics.Entities[id]; !ok {
			rt.Fatalf("dangling alias %q -> %q", key, id)
		}
	}
	// 2. Monotonic generation per surviving entity.
	for id, ent := range m.topics.Entities {
		if ent.Generation < 1 {
			rt.Fatalf("entity %q has generation %d < 1", id, ent.Generation)
		}
		if prev, ok := m.maxGenSeen[id]; ok && ent.Generation < prev {
			rt.Fatalf("entity %q generation regressed %d -> %d", id, prev, ent.Generation)
		}
		m.maxGenSeen[id] = ent.Generation
	}
	// 3. LegacyBindings matches the exact set of aliases pointing to entities with non-empty SessionID.
	legacy := channelroute.LegacyBindings(m.topics)
	expectedCount := 0
	for key, id := range m.topics.Aliases {
		ent := m.topics.Entities[id]
		if ent.Binding.SessionID != "" {
			expectedCount++
			row := legacy[key]
			if row == nil || *row != ent.Binding {
				rt.Fatalf("LegacyBindings[%q] = %+v, want %+v", key, row, ent.Binding)
			}
		} else if _, exists := legacy[key]; exists {
			rt.Fatalf("unbound/reset key %q leaked into LegacyBindings", key)
		}
	}
	if len(legacy) != expectedCount {
		rt.Fatalf("LegacyBindings len = %d, want %d", len(legacy), expectedCount)
	}
}

func TestRapidTopicsStateMachine(t *testing.T) {
	var totalOps, totalJoins, totalResets, totalPrunes int
	rapid.Check(t, func(rt *rapid.T) {
		sm := &topicsMachine{}
		sm.init()
		rt.Repeat(rapid.StateMachineActions(sm))
		totalOps += sm.opsRun
		totalJoins += sm.joinsRun
		totalResets += sm.resetsRun
		totalPrunes += sm.prunesRun
	})
	if totalOps == 0 || totalJoins == 0 || totalResets == 0 || totalPrunes == 0 {
		t.Fatalf("state machine coverage was vacuous: ops=%d joins=%d resets=%d prunes=%d",
			totalOps, totalJoins, totalResets, totalPrunes)
	}
}
