package channelroute_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"pgregory.net/rapid"
)

func isolationView(threads bool) channel.View {
	return channel.View{
		ID:           "examplechat",
		Source:       channel.SourcePlugin,
		Installed:    true,
		Capabilities: channel.Capabilities{Threads: threads},
	}
}

type legacyEquivalentPair struct {
	private channel.PrivatePolicy
	group   channel.GroupPolicy
}

var legacyEquivalentPairs = []legacyEquivalentPair{
	{channel.PrivatePolicyTarget(), channel.GroupPolicyDefault()},
	{channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid()},
	{channel.PrivatePolicyTarget(), channel.GroupPolicyTopic()},
	{channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid()},
}

var allPolicyPairs = []legacyEquivalentPair{
	{channel.PrivatePolicyTarget(), channel.GroupPolicyDefault()},
	{channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid()},
	{channel.PrivatePolicyTarget(), channel.GroupPolicyTopic()},
	{channel.PrivatePolicyTarget(), channel.GroupPolicyMessage()},
	{channel.PrivatePolicyTarget(), channel.GroupPolicyShared()},
	{channel.PrivatePolicyPerChat(), channel.GroupPolicyDefault()},
	{channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid()},
	{channel.PrivatePolicyPerChat(), channel.GroupPolicyTopic()},
	{channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage()},
	{channel.PrivatePolicyPerChat(), channel.GroupPolicyShared()},
}

func isLegacyEquivalentPair(private channel.PrivatePolicy, group channel.GroupPolicy) bool {
	for _, pair := range legacyEquivalentPairs {
		if pair.private == private && pair.group == group {
			return true
		}
	}
	return false
}

// Adding or removing an unrelated group override must not change any route key of a message that does not match it.
func TestOverrideIsolationAcrossAddAndRemove(t *testing.T) {
	unrelated := []channel.GroupOverride{channel.NewGroupOverride("oc_unrelated", channel.GroupPolicyMessage())}
	messages := []struct {
		name string
		msg  channel.Message
	}{
		{"guest window", channelroute.GuestThreadMessage("dm_guest", "om_root")},
		{"group flat", msg(channel.ChatKindGroup, "oc_main", "", "oc_main:msg1")},
		{"group padded chat", msg(channel.ChatKindGroup, " oc_main ", "", "oc_main:padded")},
		{"group missing ids", channel.Message{ChatKind: channel.ChatKindGroup, Thread: "opaque"}},
		{"group topic pair", msg(channel.ChatKindGroup, "oc_main", "omt_1", "oc_main:msg1")},
		{"topic kind flat", msg(channel.ChatKindTopic, "oc_main", "", "oc_main:flat")},
		{"direct bare", msg(channel.ChatKindDirect, "dm_guest", "", "dm_guest:msg1")},
		{"direct topic", msg(channel.ChatKindDirect, "dm_guest", "om_root", "dm_guest:om_root")},
		{"unknown kind", msg("future", "oc_main", "", "opaque")},
	}

	for _, threads := range []bool{true, false} {
		view := isolationView(threads)
		for _, pair := range legacyEquivalentPairs {
			before := channelroute.ForSaved(view, channel.ThreadModePerTopic, pair.private, pair.group, nil)
			added := channelroute.ForSaved(view, channel.ThreadModePerTopic, pair.private, pair.group, unrelated)
			removed := channelroute.ForSaved(view, channel.ThreadModePerTopic, pair.private, pair.group, nil)
			legacy := channelroute.For(view, channelroute.ProjectMode(pair.private, pair.group))

			for _, tc := range messages {
				want := legacy.Keys(tc.msg)
				gotBefore := before.Keys(tc.msg)
				gotAdded := added.Keys(tc.msg)
				gotRemoved := removed.Keys(tc.msg)
				if gotBefore != want || gotAdded != want || gotRemoved != want {
					t.Errorf("threads=%t %s/%s %s: before=%+v added=%+v removed=%+v want=%+v",
						threads, pair.private, pair.group, tc.name, gotBefore, gotAdded, gotRemoved, want)
				}
				if gotBefore != gotAdded || gotBefore != gotRemoved {
					t.Errorf("threads=%t %s/%s %s: add/remove changed keys: before=%+v added=%+v removed=%+v",
						threads, pair.private, pair.group, tc.name, gotBefore, gotAdded, gotRemoved)
				}
			}
		}
	}
}

// The reported flips stay fixed for every thread capability setting: guest windows under target policies stay on the
// channel target, ordinary flat groups under per_topic stay on the target, and hybrid groups without ids stay unrouted.
func TestOverrideIsolationExpectedLegacyKeys(t *testing.T) {
	unrelated := []channel.GroupOverride{channel.NewGroupOverride("oc_unrelated", channel.GroupPolicyMessage())}
	guest := channelroute.GuestThreadMessage("dm_guest", "om_root")
	flatGroup := msg(channel.ChatKindGroup, "oc_main", "", "oc_main:msg1")
	missingIDs := channel.Message{ChatKind: channel.ChatKindGroup, Thread: "opaque"}

	for _, threads := range []bool{true, false} {
		view := isolationView(threads)

		for _, group := range []channel.GroupPolicy{channel.GroupPolicyDefault(), channel.GroupPolicyHybrid(), channel.GroupPolicyTopic()} {
			for _, overrides := range [][]channel.GroupOverride{nil, unrelated} {
				routing := channelroute.ForSaved(view, channel.ThreadModePerTopic, channel.PrivatePolicyTarget(), group, overrides)
				if got := routing.Keys(guest); got != (channelroute.Keys{}) {
					t.Errorf("threads=%t target/%s overrides=%d guest = %+v, want zero Keys", threads, group, len(overrides), got)
				}
			}
		}

		topicGroup := channelroute.ForSaved(view, channel.ThreadModePerTopic, channel.PrivatePolicyTarget(), channel.GroupPolicyTopic(), unrelated)
		if got := topicGroup.Keys(flatGroup); got != (channelroute.Keys{}) {
			t.Errorf("threads=%t target/topic flat group = %+v, want zero Keys", threads, got)
		}

		hybridGroup := channelroute.ForSaved(view, channel.ThreadModePerTopic, channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid(), unrelated)
		if got := hybridGroup.Keys(missingIDs); got != (channelroute.Keys{}) {
			t.Errorf("threads=%t target/hybrid group without ids = %+v, want zero Keys", threads, got)
		}

		perChat := channelroute.ForSaved(view, channel.ThreadModePerTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid(), unrelated)
		wantTopic := channelroute.TopicKey("dm_guest", "om_root")
		if got := perChat.Keys(guest); got.Primary() != wantTopic || got.Alias() != "dm_guest:om_root" || got.Topic() != wantTopic {
			t.Errorf("threads=%t per_chat/hybrid guest = %+v, want topic %q with legacy alias", threads, got, wantTopic)
		}
	}
}

// A matching topic override keeps the legacy opaque-thread fallback for flat messages, while unrelated groups keep
// their channel policy. Adding or removing another unrelated override leaves every key unchanged, including padded
// chat ids and a direct chat with the same id as the override.
func TestMatchedTopicOverrideKeepsLegacyFallback(t *testing.T) {
	locked := []channel.GroupOverride{channel.NewGroupOverride("oc_oncall", channel.GroupPolicyTopic())}
	extra := append(append([]channel.GroupOverride(nil), locked...), channel.NewGroupOverride("oc_unrelated", channel.GroupPolicyShared()))
	removed := append([]channel.GroupOverride(nil), locked...)
	messages := []channel.Message{
		msg(channel.ChatKindGroup, "oc_oncall", "omt_9", "oc_oncall:t"),
		msg(channel.ChatKindGroup, "oc_oncall", "", "oc_oncall:flat"),
		msg(channel.ChatKindGroup, " oc_oncall ", "", "oc_oncall:padded"),
		msg(channel.ChatKindTopic, "oc_oncall", "omt_9", "oc_oncall:topic"),
		msg(channel.ChatKindDirect, "oc_oncall", "", "oc_oncall:dm"),
		msg(channel.ChatKindDirect, " oc_oncall ", "", "oc_oncall:dm-padded"),
		msg(channel.ChatKindGroup, "oc_other", "", "oc_other:flat"),
	}

	for _, threads := range []bool{true, false} {
		view := isolationView(threads)
		for _, tc := range []struct {
			name    string
			private channel.PrivatePolicy
			group   channel.GroupPolicy
			checks  []struct {
				name        string
				msg         channel.Message
				wantPrimary string
			}
		}{
			{
				name:    "target/shared",
				private: channel.PrivatePolicyTarget(),
				group:   channel.GroupPolicyShared(),
				checks: []struct {
					name        string
					msg         channel.Message
					wantPrimary string
				}{
					{"topic pair", messages[0], channelroute.TopicKey("oc_oncall", "omt_9")},
					{"flat", messages[1], "oc_oncall:flat"},
					{"padded flat", messages[2], "oc_oncall:padded"},
					{"topic kind pair", messages[3], channelroute.TopicKey("oc_oncall", "omt_9")},
					{"same-id direct", messages[4], ""},
					{"padded same-id direct", messages[5], ""},
					{"other group", messages[6], channelroute.GroupKey("oc_other")},
				},
			},
			{
				name:    "target/hybrid",
				private: channel.PrivatePolicyTarget(),
				group:   channel.GroupPolicyHybrid(),
				checks: []struct {
					name        string
					msg         channel.Message
					wantPrimary string
				}{
					{"topic pair", messages[0], channelroute.TopicKey("oc_oncall", "omt_9")},
					{"flat", messages[1], "oc_oncall:flat"},
					{"padded flat", messages[2], "oc_oncall:padded"},
					{"topic kind pair", messages[3], channelroute.TopicKey("oc_oncall", "omt_9")},
					{"same-id direct", messages[4], ""},
					{"padded same-id direct", messages[5], ""},
					{"other group", messages[6], channelroute.GroupKey("oc_other")},
				},
			},
		} {
			withLocked := channelroute.ForSaved(view, channel.ThreadModePerTopic, tc.private, tc.group, locked)
			withExtra := channelroute.ForSaved(view, channel.ThreadModePerTopic, tc.private, tc.group, extra)
			afterRemove := channelroute.ForSaved(view, channel.ThreadModePerTopic, tc.private, tc.group, removed)
			for _, m := range messages {
				want := withLocked.Keys(m)
				if got := withExtra.Keys(m); got != want {
					t.Fatalf("threads=%t %s add unrelated override changed %+v: got=%+v want=%+v", threads, tc.name, m, got, want)
				}
				if got := afterRemove.Keys(m); got != want {
					t.Fatalf("threads=%t %s remove unrelated override changed %+v: got=%+v want=%+v", threads, tc.name, m, got, want)
				}
			}
			for _, check := range tc.checks {
				if got := withLocked.Keys(check.msg); got.Primary() != check.wantPrimary {
					t.Fatalf("threads=%t %s %s = %+v, want primary %q", threads, tc.name, check.name, got, check.wantPrimary)
				}
			}
		}
	}
}

// Adding or removing any group override that does not match the current message never changes the message's full
// route keys. Every iteration checks all policy pairs, including the legacy-equivalent ones, and messages matching a
// kept override plus a same-id direct chat, so a single rapid check still covers both zero-to-one and one-to-zero
// transitions for unmatched and matched messages.
func TestRapidOverrideToggleKeepsUnmatchedRoute(t *testing.T) {
	allModes := []channel.ThreadMode{
		"", channel.ThreadModeChannelDefault, channel.ThreadModePerGroupAndTopic,
		channel.ThreadModePerTopic, channel.ThreadModePerChatAndTopic, "unknown_mode",
	}
	allGroup := []channel.GroupPolicy{
		channel.GroupPolicyDefault(), channel.GroupPolicyHybrid(),
		channel.GroupPolicyTopic(), channel.GroupPolicyMessage(), channel.GroupPolicyShared(),
	}
	allKinds := []channel.ChatKind{channel.ChatKindDirect, channel.ChatKindGroup, channel.ChatKindTopic, "future", "DIRECT"}
	chats := []string{"", "g1", "g2", "dm1", "a:b"}
	overrideChats := []string{"ov1", "ov2"}
	topicIDs := []string{"", "t1", "t:2"}
	threads := []string{"", "opaque", "g1:t1", channelroute.TopicKey("g1", "t1"), channelroute.GroupKey("g1")}

	rapid.Check(t, func(rt *rapid.T) {
		view := isolationView(rapid.Bool().Draw(rt, "threadsCap"))
		mode := rapid.SampledFrom(allModes).Draw(rt, "mode")

		toggleChat := rapid.SampledFrom(overrideChats).Draw(rt, "toggleChat")
		keepChat := rapid.SampledFrom(overrideChats).Draw(rt, "keepChat")
		if keepChat == toggleChat {
			for _, candidate := range overrideChats {
				if candidate != toggleChat {
					keepChat = candidate
					break
				}
			}
		}
		toggle := channel.NewGroupOverride(toggleChat, rapid.SampledFrom(allGroup).Draw(rt, "togglePolicy"))
		keep := channel.NewGroupOverride(keepChat, rapid.SampledFrom(allGroup).Draw(rt, "keepPolicy"))

		fixedMessages := []channel.Message{
			channelroute.GuestThreadMessage("dm_guest", "root1"),
			{ChatKind: channel.ChatKindGroup, ChatID: "g1", Thread: "g1:t1"},
			{ChatKind: channel.ChatKindGroup, Thread: "opaque"},
			{ChatKind: channel.ChatKindGroup, ChatID: "g2", TopicID: "t1", Thread: "g2:t1"},
			{ChatKind: channel.ChatKindTopic, ChatID: "g1", Thread: "g1:flat"},
			{ChatKind: channel.ChatKindDirect, ChatID: "dm1", Thread: "dm1:t1"},
			{ChatKind: "future", ChatID: "g1", Thread: "opaque"},
			{ChatKind: channel.ChatKindGroup, ChatID: keepChat, Thread: keepChat + ":flat"},
			{ChatKind: channel.ChatKindGroup, ChatID: " " + keepChat + "\t", Thread: keepChat + ":padded"},
			{ChatKind: channel.ChatKindTopic, ChatID: keepChat, TopicID: "t1", Thread: keepChat + ":t1"},
			{ChatKind: channel.ChatKindDirect, ChatID: keepChat, Thread: keepChat + ":dm"},
			{ChatKind: channel.ChatKindDirect, ChatID: " " + keepChat + " ", Thread: keepChat + ":dm-padded"},
		}
		randomMessage := channel.Message{
			ChatKind: rapid.SampledFrom(allKinds).Draw(rt, "kind"),
			ChatID:   rapid.SampledFrom(chats).Draw(rt, "chat"),
			TopicID:  rapid.SampledFrom(topicIDs).Draw(rt, "topicID"),
			Thread:   rapid.SampledFrom(threads).Draw(rt, "thread"),
		}
		if rapid.Bool().Draw(rt, "guest") {
			chatID := rapid.SampledFrom([]string{"dm_guest", "dm_other"}).Draw(rt, "guestChat")
			rootID := rapid.SampledFrom([]string{"root1", "root2"}).Draw(rt, "guestRoot")
			randomMessage = channelroute.GuestThreadMessage(chatID, rootID)
		}
		messages := append(append([]channel.Message(nil), fixedMessages...), randomMessage)

		for _, pair := range allPolicyPairs {
			private, group := pair.private, pair.group
			base := channelroute.ForSaved(view, mode, private, group, nil)
			added := channelroute.ForSaved(view, mode, private, group, []channel.GroupOverride{toggle})
			removed := channelroute.ForSaved(view, mode, private, group, nil)
			withKeep := channelroute.ForSaved(view, mode, private, group, []channel.GroupOverride{keep})
			keepPlusToggle := channelroute.ForSaved(view, mode, private, group, []channel.GroupOverride{keep, toggle})
			keepAfterRemove := channelroute.ForSaved(view, mode, private, group, []channel.GroupOverride{keep})
			legacy := channelroute.For(view, channelroute.ProjectMode(private, group))

			for _, m := range messages {
				wantToggle := base.Keys(m)
				for name, routing := range map[string]channelroute.Routing{
					"added":   added,
					"removed": removed,
				} {
					if got := routing.Keys(m); got != wantToggle {
						rt.Fatalf("%s changed unmatched route: got=%+v want=%+v msg=%+v private=%s group=%s",
							name, got, wantToggle, m, private, group)
					}
				}
				if isLegacyEquivalentPair(private, group) {
					if legacyKeys := legacy.Keys(m); wantToggle != legacyKeys {
						rt.Fatalf("legacy-equivalent policy diverged from legacy mode: got=%+v legacy=%+v msg=%+v",
							wantToggle, legacyKeys, m)
					}
				}

				wantKeep := withKeep.Keys(m)
				for name, routing := range map[string]channelroute.Routing{
					"keepPlusToggle":  keepPlusToggle,
					"keepAfterRemove": keepAfterRemove,
				} {
					if got := routing.Keys(m); got != wantKeep {
						rt.Fatalf("%s changed matched-override route: got=%+v want=%+v msg=%+v private=%s group=%s",
							name, got, wantKeep, m, private, group)
					}
				}
			}
		}
	})
}
