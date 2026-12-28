package channelroute

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"pgregory.net/rapid"
)

func TestAnchorsWithInvalidInputsAndDuplicates(t *testing.T) {
	valid := assistantwire.ChannelAnchor{
		Contribution: "chat",
		ChatID:       "group-1",
		TopicID:      "topic-1",
		ReplyTo:      "msg-1",
		Sequence:     1,
	}

	t.Run("invalid arguments are no-ops on nil and non-nil maps", func(t *testing.T) {
		base := Anchors(nil).With("m1", "s1", valid)
		invalids := []struct {
			name    string
			machine string
			session string
			anchor  assistantwire.ChannelAnchor
		}{
			{"empty machine", "", "s1", valid},
			{"empty session", "m1", "", valid},
			{"empty contribution", "m1", "s1", assistantwire.ChannelAnchor{ReplyTo: "r", Sequence: 2}},
			{"empty reply_to", "m1", "s1", assistantwire.ChannelAnchor{Contribution: "c", Sequence: 2}},
			{"zero sequence", "m1", "s1", assistantwire.ChannelAnchor{Contribution: "c", ReplyTo: "r", Sequence: 0}},
			{"negative sequence", "m1", "s1", assistantwire.ChannelAnchor{Contribution: "c", ReplyTo: "r", Sequence: -7}},
		}
		for _, tc := range invalids {
			if got := Anchors(nil).With(tc.machine, tc.session, tc.anchor); got != nil {
				t.Errorf("%s on nil returned non-nil: %+v", tc.name, got)
			}
			if got := base.With(tc.machine, tc.session, tc.anchor); !reflect.DeepEqual(got, base) {
				t.Errorf("%s mutated base: got %+v, want %+v", tc.name, got, base)
			}
		}
	})

	t.Run("duplicate sequence in latest or previous does not flip Shared", func(t *testing.T) {
		a1 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g1", TopicID: "t1", ReplyTo: "r1", Sequence: 1}
		a2 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g1", TopicID: "t1", ReplyTo: "r2", Sequence: 2}
		saved := Anchors(nil).With("m", "s", a1).With("m", "s", a2)

		// Duplicate sequence against latest (even with a different destination) must be ignored.
		dupLatestSeq := assistantwire.ChannelAnchor{Contribution: "other", ChatID: "g2", ReplyTo: "r9", Sequence: 2}
		if got := saved.With("m", "s", dupLatestSeq); !reflect.DeepEqual(got, saved) {
			t.Fatalf("duplicate latest sequence altered anchors: %+v", got)
		}
		// Duplicate (Contribution, ReplyTo) against latest with a different sequence must be ignored.
		dupLatestPair := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g2", ReplyTo: "r2", Sequence: 99}
		if got := saved.With("m", "s", dupLatestPair); !reflect.DeepEqual(got, saved) {
			t.Fatalf("duplicate latest (contribution, reply_to) altered anchors: %+v", got)
		}
		// Duplicate sequence against an entry in Previous (with different destination) must not mark Shared.
		dupPrevSeq := assistantwire.ChannelAnchor{Contribution: "other", ChatID: "g2", ReplyTo: "r8", Sequence: 1}
		after := saved.With("m", "s", dupPrevSeq)
		if !reflect.DeepEqual(after, saved) {
			t.Fatalf("duplicate previous sequence altered anchors: %+v", after)
		}
		if latest, ok := after.Resolve("m", "s", ""); !ok || latest != a2 {
			t.Fatalf("implicit Resolve failed after ignored duplicate: got %+v ok=%v", latest, ok)
		}
	})
}

func TestAnchorsKeyAndIDDelimiterIsolation(t *testing.T) {
	a1 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g1", ReplyTo: "m1", Sequence: 1}
	a2 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g2", ReplyTo: "m2", Sequence: 1}
	a3 := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g3", ReplyTo: "m3", Sequence: 1}

	anchors := Anchors(nil).
		With("a/b", "c", a1).
		With("a", "b/c", a2).
		With("a%2Fb", "c", a3)

	for _, tc := range []struct {
		m, s string
		want assistantwire.ChannelAnchor
	}{
		{"a/b", "c", a1},
		{"a", "b/c", a2},
		{"a%2Fb", "c", a3},
	} {
		got, ok := anchors.Resolve(tc.m, tc.s, "")
		if !ok || got != tc.want {
			t.Fatalf("Resolve(%q, %q) = (%+v, %v), want %+v", tc.m, tc.s, got, ok, tc.want)
		}
	}

	if AnchorID("a:b", "c") == AnchorID("a", "b:c") {
		t.Fatal("AnchorID collided across colon boundary")
	}
	if AnchorID(`a"b`, "c") == AnchorID("a", `b"c`) {
		t.Fatal("AnchorID collided across quote boundary")
	}
}

func TestAnchorsWithoutBoundariesAndNilSafe(t *testing.T) {
	if got := Anchors(nil).Without("chat"); got != nil {
		t.Fatalf("nil.Without returned %+v, want nil", got)
	}
	if _, ok := Anchors(nil).Lookup("m", "s"); ok {
		t.Fatal("nil.Lookup must fail")
	}
	if _, ok := Anchors(nil).Lookup("", "s"); ok {
		t.Fatal("empty machine Lookup must fail")
	}
	if _, ok := Anchors(nil).Lookup("m", ""); ok {
		t.Fatal("empty session Lookup must fail")
	}

	// Removing an absent contribution must leave an existing conversation untouched.
	a1 := assistantwire.ChannelAnchor{Contribution: "c1", ChatID: "g1", ReplyTo: "r1", Sequence: 1}
	a2 := assistantwire.ChannelAnchor{Contribution: "c2", ChatID: "g2", ReplyTo: "r2", Sequence: 2}
	saved := Anchors(nil).With("m", "s", a1).With("m", "s", a2)
	unchanged := saved.Without("c3")
	if !reflect.DeepEqual(unchanged, saved) {
		t.Fatalf("Without(absent) altered anchors: %+v", unchanged)
	}
	// Removing latest contribution promotes highest remaining Previous anchor and clears Shared.
	promoted := saved.Without("c2")
	if got, ok := promoted.Resolve("m", "s", ""); !ok || got != a1 {
		t.Fatalf("Without(latest) did not promote remaining single anchor: %+v ok=%v", got, ok)
	}
	// Removing the sole remaining contribution deletes the conversation key completely.
	empty := promoted.Without("c1")
	if len(empty) != 0 {
		t.Fatalf("Without(last) left stale keys: %+v", empty)
	}
}

func TestSendReplyErrorPropagationAndEnvelope(t *testing.T) {
	anchor := assistantwire.ChannelAnchor{Contribution: "chat", ChatID: "g1", ReplyTo: "m1", Sequence: 1}
	anchors := Anchors(nil).With("machine", "session", anchor)

	// Transport error from send callback propagates verbatim with empty confirmation text.
	wantErr := errors.New("delivery unavailable")
	out, err := anchors.SendReply("machine", "session", []byte(`{"text":"hello"}`), func(assistantwire.ChannelAnchor, string, channel.SendParams) error {
		return wantErr
	})
	if !errors.Is(err, wantErr) || out != "" {
		t.Fatalf("SendReply error = (%q, %v), want (\"\", %v)", out, err, wantErr)
	}

	// Non-object and empty JSON payloads are rejected before invoking send.
	for _, bad := range []string{"", "null", "[]", `"text"`, "42"} {
		if _, err := anchors.SendReply("machine", "session", []byte(bad), func(assistantwire.ChannelAnchor, string, channel.SendParams) error {
			t.Fatalf("invalid payload %q reached send", bad)
			return nil
		}); err == nil {
			t.Errorf("SendReply accepted invalid payload %q", bad)
		}
	}

	// ObserveReplyEnvelope produces deterministic anonymous summary and matches nil vs empty option slices.
	envNil := ObserveReplyEnvelope("Check ch_9f8e7d6c and task 305132802.", nil, nil)
	envEmpty := ObserveReplyEnvelope("Check ch_9f8e7d6c and task 305132802.", []string{}, []string{})
	if !envNil.Result().Checked() || !envNil.Result().HasFindings() {
		t.Fatalf("expected findings from ObserveReplyEnvelope, got %+v", envNil.Observations())
	}
	if envNil.TelemetrySummary("").DraftHash() == "" || envNil.TelemetrySummary("").DraftHash() != envEmpty.TelemetrySummary("").DraftHash() {
		t.Fatalf("draft hash mismatch: nil=%q empty=%q",
			envNil.TelemetrySummary("").DraftHash(), envEmpty.TelemetrySummary("").DraftHash())
	}
}

func TestRapidAnchorKeyAndIDNoCollisions(t *testing.T) {
	part := rapid.OneOf(
		rapid.String(),
		rapid.StringMatching(`[a-zA-Z0-9:/%\\" ]{0,14}`),
		rapid.SampledFrom([]string{"", "/", "%2F", "%25", ":", `"`, `\"`, "a/b", "a:b"}),
	)
	var checked int
	rapid.Check(t, func(rt *rapid.T) {
		a1 := part.Draw(rt, "a1")
		b1 := part.Draw(rt, "b1")
		a2 := part.Draw(rt, "a2")
		b2 := part.Draw(rt, "b2")
		if a1 == a2 && b1 == b2 {
			return
		}
		checked++
		if anchorKey(a1, b1) == anchorKey(a2, b2) {
			rt.Fatalf("anchorKey collision: (%q,%q) and (%q,%q) -> %q", a1, b1, a2, b2, anchorKey(a1, b1))
		}
		if AnchorID(a1, b1) == AnchorID(a2, b2) {
			rt.Fatalf("AnchorID collision: (%q,%q) and (%q,%q)", a1, b1, a2, b2)
		}
	})
	if checked == 0 {
		t.Fatal("no distinct pairs checked")
	}
}

func TestRapidAnchorsPermutationEvictionAndUnbindModel(t *testing.T) {
	destKey := func(a assistantwire.ChannelAnchor) (string, bool) {
		if a.ChatID == "" {
			return "", false
		}
		return fmt.Sprintf("%q|%q|%q", a.Contribution, a.ChatID, cmp.Or(string(a.TopicID), a.ReplyTo)), true
	}
	modelSingleDest := func(list []assistantwire.ChannelAnchor) bool {
		if len(list) == 0 {
			return false
		}
		if len(list) == 1 {
			return true
		}
		first, ok := destKey(list[0])
		if !ok {
			return false
		}
		for _, a := range list[1:] {
			k, ok := destKey(a)
			if !ok || k != first {
				return false
			}
		}
		return true
	}

	verifyModel := func(rt *rapid.T, input []assistantwire.ChannelAnchor, dropContrib string) {
		perm := slices.Clone(input)
		for i := len(perm) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("swap%d", i))
			perm[i], perm[j] = perm[j], perm[i]
		}

		var fromOrig, fromPerm, midSnap Anchors
		for i, a := range input {
			fromOrig = fromOrig.With("m", "s", a)
			if i == len(input)/2 {
				midSnap = fromOrig
			}
		}
		midLatest, midOK := midSnap.Lookup("m", "s")
		for _, a := range perm {
			fromPerm = fromPerm.With("m", "s", a)
		}
		if gotMid, ok := midSnap.Lookup("m", "s"); ok != midOK || gotMid != midLatest {
			rt.Fatalf("later With mutated earlier snapshot: got (%+v,%v), want (%+v,%v)", gotMid, ok, midLatest, midOK)
		}

		sortedDesc := slices.Clone(input)
		slices.SortFunc(sortedDesc, func(a, b assistantwire.ChannelAnchor) int {
			return cmp.Compare(b.Sequence, a.Sequence)
		})
		retained := sortedDesc[:min(len(sortedDesc), anchorsPerConversation)]
		evicted := sortedDesc[min(len(sortedDesc), anchorsPerConversation):]

		wantImplicitOK := modelSingleDest(input)
		origLatest, origOK := fromOrig.Lookup("m", "s")
		permLatest, permOK := fromPerm.Lookup("m", "s")
		if !origOK || !permOK || origLatest != sortedDesc[0] || permLatest != sortedDesc[0] {
			rt.Fatalf("Lookup mismatch: orig=%+v perm=%+v want=%+v", origLatest, permLatest, sortedDesc[0])
		}
		_, origImpOK := fromOrig.Resolve("m", "s", "")
		_, permImpOK := fromPerm.Resolve("m", "s", "")
		if origImpOK != wantImplicitOK || permImpOK != wantImplicitOK {
			rt.Fatalf("implicit Resolve mismatch: orig=%v perm=%v want=%v (n=%d)", origImpOK, permImpOK, wantImplicitOK, len(input))
		}

		for _, a := range retained {
			id := AnchorID(a.Contribution, a.ReplyTo)
			g1, ok1 := fromOrig.Resolve("m", "s", id)
			g2, ok2 := fromPerm.Resolve("m", "s", id)
			if !ok1 || !ok2 || g1 != a || g2 != a {
				rt.Fatalf("retained anchor seq=%d missing or mismatched: orig=(%+v,%v) perm=(%+v,%v)", a.Sequence, g1, ok1, g2, ok2)
			}
		}
		for _, a := range evicted {
			id := AnchorID(a.Contribution, a.ReplyTo)
			if _, ok := fromOrig.Resolve("m", "s", id); ok {
				rt.Fatalf("evicted anchor seq=%d remained resolvable in orig", a.Sequence)
			}
			if _, ok := fromPerm.Resolve("m", "s", id); ok {
				rt.Fatalf("evicted anchor seq=%d remained resolvable in perm", a.Sequence)
			}
		}

		removedAny := slices.ContainsFunc(retained, func(a assistantwire.ChannelAnchor) bool {
			return a.Contribution == dropContrib
		})
		afterDrop := fromPerm.Without(dropContrib)
		var remaining []assistantwire.ChannelAnchor
		for _, a := range retained {
			if a.Contribution != dropContrib {
				remaining = append(remaining, a)
			}
		}
		if len(remaining) == 0 {
			if _, ok := afterDrop.Lookup("m", "s"); ok {
				rt.Fatalf("conversation should be removed when all retained anchors belong to %q", dropContrib)
			}
			return
		}
		gotLatest, ok := afterDrop.Lookup("m", "s")
		if !ok || gotLatest != remaining[0] {
			rt.Fatalf("after Without(%q), Lookup=(%+v,%v), want %+v", dropContrib, gotLatest, ok, remaining[0])
		}
		for _, a := range remaining {
			if got, ok := afterDrop.Resolve("m", "s", AnchorID(a.Contribution, a.ReplyTo)); !ok || got != a {
				rt.Fatalf("remaining anchor seq=%d lost after Without(%q)", a.Sequence, dropContrib)
			}
		}
		for _, a := range retained {
			if a.Contribution == dropContrib {
				if _, ok := afterDrop.Resolve("m", "s", AnchorID(a.Contribution, a.ReplyTo)); ok {
					rt.Fatalf("dropped anchor seq=%d survived Without(%q)", a.Sequence, dropContrib)
				}
			}
		}
		if removedAny {
			wantAfterImp := modelSingleDest(remaining)
			_, gotAfterImp := afterDrop.Resolve("m", "s", "")
			if gotAfterImp != wantAfterImp {
				rt.Fatalf("after Without(%q), implicit Resolve=%v want=%v", dropContrib, gotAfterImp, wantAfterImp)
			}
		}
	}

	t.Run("top64_eviction_and_permutation_invariance", func(t *testing.T) {
		var evictionCases int
		rapid.Check(t, func(rt *rapid.T) {
			n := rapid.IntRange(anchorsPerConversation+1, anchorsPerConversation+12).Draw(rt, "n")
			input := make([]assistantwire.ChannelAnchor, n)
			for i := range n {
				seq := int64(i + 1)
				input[i] = assistantwire.ChannelAnchor{
					Contribution: rapid.SampledFrom([]string{"c1", "c2", "c3"}).Draw(rt, fmt.Sprintf("c%d", i)),
					ChatID:       assistantwire.ChannelChatID(rapid.SampledFrom([]string{"", "g1", "g2"}).Draw(rt, fmt.Sprintf("g%d", i))),
					TopicID:      assistantwire.ChannelTopicID(rapid.SampledFrom([]string{"", "t1", "t2"}).Draw(rt, fmt.Sprintf("t%d", i))),
					ReplyTo:      fmt.Sprintf("msg-%d", seq),
					Sequence:     seq,
				}
			}
			dropContrib := rapid.SampledFrom([]string{"c1", "c2", "c3"}).Draw(rt, "dropContrib")
			verifyModel(rt, input, dropContrib)
			evictionCases++
		})
		if evictionCases == 0 {
			t.Fatal("eviction subtest was vacuous")
		}
	})

	t.Run("single_topic_and_unbind_recovery", func(t *testing.T) {
		var recoveryCases int
		rapid.Check(t, func(rt *rapid.T) {
			sameCount := rapid.IntRange(1, 10).Draw(rt, "sameCount")
			otherCount := rapid.IntRange(1, 6).Draw(rt, "otherCount")
			singleInput := make([]assistantwire.ChannelAnchor, sameCount)
			for i := range sameCount {
				seq := int64(i + 1)
				var topicID assistantwire.ChannelTopicID
				replyTo := fmt.Sprintf("child-%d", seq)
				if i == 0 {
					replyTo = "root-msg"
				} else {
					topicID = "root-msg"
				}
				singleInput[i] = assistantwire.ChannelAnchor{
					Contribution: "c1",
					ChatID:       "group-1",
					TopicID:      topicID,
					ReplyTo:      replyTo,
					Sequence:     seq,
				}
			}
			// Verify pure single-topic permutation invariance first.
			verifyModel(rt, singleInput, "absent")

			// Mix in anchors from a second contribution and verify Without("c2") recovers implicit resolution.
			mixed := slices.Clone(singleInput)
			for i := range otherCount {
				seq := int64(sameCount + i + 1)
				mixed = append(mixed, assistantwire.ChannelAnchor{
					Contribution: "c2",
					ChatID:       "group-2",
					TopicID:      "other-topic",
					ReplyTo:      fmt.Sprintf("other-%d", seq),
					Sequence:     seq,
				})
			}
			verifyModel(rt, mixed, "c2")
			recoveryCases++
		})
		if recoveryCases == 0 {
			t.Fatal("recovery subtest was vacuous")
		}
	})
}
