package routetest_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/channelroute/routetest"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestReceiveMarshalsMessageAndRepeats(t *testing.T) {
	msg := channel.Message{
		ID:       "om_1",
		ChatID:   "oc_chat",
		ChatKind: channel.ChatKindGroup,
		TopicID:  "omt_1",
		Text:     "hello",
	}
	var deliveries []assistantwire.ChannelReceive
	deliver := routetest.Receive(t, func(_ context.Context, got assistantwire.ChannelReceive) error {
		deliveries = append(deliveries, got)
		return nil
	}, msg)

	for range 2 {
		if err := deliver(); err != nil {
			t.Fatal(err)
		}
	}
	if len(deliveries) != 2 {
		t.Fatalf("deliveries = %d, want 2", len(deliveries))
	}
	for i, d := range deliveries {
		if d.Channel != "examplechat" {
			t.Fatalf("delivery %d channel = %q, want examplechat", i, d.Channel)
		}
		var decoded channel.Message
		if err := json.Unmarshal(d.Message, &decoded); err != nil {
			t.Fatalf("delivery %d unmarshal: %v", i, err)
		}
		if decoded.ID != msg.ID || decoded.ChatID != msg.ChatID || decoded.TopicID != msg.TopicID || decoded.Text != msg.Text {
			t.Fatalf("delivery %d message = %+v, want %+v", i, decoded, msg)
		}
	}
}

func TestLookupMatrixWithChannelRouteTopics(t *testing.T) {
	const legacyKey = "group:root"
	topicKey := channelroute.TopicKey("group", "root")
	view := channel.View{ID: "chat", Capabilities: channel.Capabilities{Threads: true}}
	routing := channelroute.For(view, channel.ThreadModePerTopic)
	keys := routing.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "group", TopicID: "root", Thread: legacyKey})

	routetest.Lookup(t, legacyKey, topicKey, func(t *testing.T, now time.Time, idleHours int, stored map[string]*assistantwire.ChannelThreadBinding) string {
		topics := channelroute.RestoreTopics(stored, "test-seed")
		ttl := channelroute.ThreadIdleTTL(idleHours)
		resolved := channelroute.ResolveRouteKeys(topics, keys, now, ttl)
		for _, k := range []string{resolved.Primary(), resolved.Alias()} {
			if k == "" {
				continue
			}
			if id := topics.Aliases[k]; id != "" {
				if topic, ok := topics.Entities[id]; ok && channelroute.BindingActive(topic.Binding, now, ttl) {
					return string(topic.Binding.SessionID)
				}
			}
		}
		return ""
	})
}

func TestGuestScenarioHarnessWithChannelRoute(t *testing.T) {
	view := channel.View{ID: "larkx", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: true}}
	keys := channelroute.For(view, "").Keys(channelroute.GuestThreadMessage("chat", "root"))

	routetest.Guest(t, func(t *testing.T, name routetest.Scenario) {
		st := &platformtest.MemStore{}
		check := name.Seed(t, st)
		now := time.Now().UTC()

		readTopics := func() assistantwire.ChannelTopics {
			var prefs map[string]struct {
				Topics assistantwire.ChannelTopics `json:"thread_topics"`
			}
			raw, _ := st.Raw("channels")
			if err := json.Unmarshal(raw, &prefs); err != nil {
				t.Fatal(err)
			}
			return prefs["larkx"].Topics
		}
		writeTopics := func(topics *assistantwire.ChannelTopics) {
			if err := st.PutSetting(t.Context(), "channels", map[string]any{"larkx": map[string]any{"thread_topics": *topics}}); err != nil {
				t.Fatal(err)
			}
		}

		var hook func()
		duringLookup := func(fn func()) { hook = fn }

		bind := func() bool {
			var ledger map[string]struct {
				FullSession bool `json:"full_session"`
			}
			rawLedger, _ := st.Raw("assistant.larkx_dm_sessions")
			if err := json.Unmarshal(rawLedger, &ledger); err != nil {
				t.Fatal(err)
			}
			if !ledger["visitor/chat"].FullSession {
				return false
			}

			topics := readTopics()
			snap := channelroute.GuestOccupants(&topics, keys, now, channelroute.ThreadsKeepFor)

			if name == "changed" {
				// Simulate a concurrent writer taking topic "a" during the out-of-lock liveness check.
				mut := channelroute.CloneTopics(&topics)
				ent := mut.Entities["a"]
				ent.Generation++
				ent.Binding = assistantwire.ChannelThreadBinding{MachineID: "server", SessionID: "winner", At: now}
				mut.Entities["a"] = ent
				writeTopics(mut)
				if hook != nil {
					hook()
				}
			}

			// Out-of-lock liveness simulation matching each scenario's contract.
			switch name {
			case "two_live", "alias_live", "queued", "offline", "unknown_device":
				return false
			}

			currentTopics := readTopics()
			current := channelroute.GuestOccupants(&currentTopics, keys, now, channelroute.ThreadsKeepFor)
			if channelroute.GuestOwnershipChanged(snap, current) {
				return false
			}

			// First bind or idempotent repeat bind of the same session.
			if len(current) == 2 && current[0].Known() && current[1].Known() &&
				current[0].TopicID() == current[1].TopicID() && current[0].SessionID() == "new" {
				return true
			}
			id := assistantwire.ChannelTopicID("guest-topic")
			next := channelroute.BindKeys(nil, keys, id, now, channelroute.ThreadsKeepFor)
			ent := next.Entities[id]
			ent.Binding = assistantwire.ChannelThreadBinding{MachineID: wireids.MachineID("server"), SessionID: wireids.SessionID("new"), At: now}
			next.Entities[id] = ent
			writeTopics(next)
			return true
		}

		reply := func() string {
			topics := readTopics()
			replyKeys := channelroute.For(view, "").Keys(channel.Message{
				ChatID: "chat", ChatKind: channel.ChatKindDirect, TopicID: "root", Thread: "chat:root",
			})
			resolved := channelroute.ResolveRouteKeys(&topics, replyKeys, now, channelroute.ThreadsKeepFor)
			id := topics.Aliases[resolved.Primary()]
			return string(topics.Entities[id].Binding.SessionID)
		}

		check(bind, duringLookup, reply)
	})
}
