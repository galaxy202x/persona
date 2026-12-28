package channelroute_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestGuestOccupantAndSnapshotAccessors(t *testing.T) {
	at := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	occ := channelroute.NewGuestOccupant("v2:direct:dm1", "topic-1", 7, "sess-1", "mac-1", at, true, true)
	if occ.Key() != "v2:direct:dm1" || occ.TopicID() != "topic-1" || occ.Generation() != 7 ||
		occ.SessionID() != "sess-1" || occ.MachineID() != "mac-1" || !occ.Known() || !occ.Active() {
		t.Fatalf("unexpected occupant accessors: %+v", occ)
	}

	snap := channelroute.NewGuestThreadSnapshot(true, "v2:direct:dm1", 42, []channelroute.GuestOccupant{occ})
	if !snap.Loaded() || snap.Primary() != "v2:direct:dm1" || snap.Generation() != 42 || len(snap.Owners()) != 1 || snap.Owners()[0] != occ {
		t.Fatalf("unexpected snapshot accessors: %+v", snap)
	}
}

func TestGuestOccupantsBoundariesAndReadOnly(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const ttl = 2 * time.Hour

	// Empty Keys yields empty occupants slice.
	if got := channelroute.GuestOccupants(nil, channelroute.Keys{}, now, ttl); len(got) != 0 {
		t.Fatalf("empty Keys occupants = %+v, want empty", got)
	}

	// nil topics still returns unknown/inactive occupant entries for primary and alias.
	legacy := channelroute.For(channel.View{Capabilities: channel.Capabilities{Threads: true}}, "")
	guestKeys := legacy.Keys(channelroute.GuestThreadMessage("dm1", "root1"))
	fromNil := channelroute.GuestOccupants(nil, guestKeys, now, ttl)
	if len(fromNil) != 2 {
		t.Fatalf("nil topics occupants len = %d, want 2", len(fromNil))
	}
	for _, o := range fromNil {
		if o.Known() || o.Active() || o.TopicID() != "" || o.Generation() != 0 {
			t.Fatalf("nil topics occupant should be unknown/inactive: %+v", o)
		}
	}

	// Dangling alias (alias points to absent entity) reports Known() == false.
	dangling := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{},
		Aliases: map[string]assistantwire.ChannelTopicID{
			channelroute.DirectKey("dm1"): "missing-entity",
		},
	}
	owners := channelroute.GuestOccupants(dangling, guestKeys, now, ttl)
	if len(owners) != 2 || owners[0].Known() || owners[0].Active() {
		t.Fatalf("dangling alias should be unknown/inactive: %+v", owners)
	}

	// GuestOccupants applies DirectMainFallbackKeys for bare legacy direct messages when pin is active.
	pinned := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"pin-topic": {
				Generation: 5,
				Binding:    assistantwire.ChannelThreadBinding{MachineID: "mac-9", SessionID: "sess-pin", At: now.Add(-time.Minute)},
			},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{
			channelroute.DirectKey("dm1"): "pin-topic",
		},
	}
	bareDM := legacy.Keys(channel.Message{ID: "m1", ChatID: "dm1", ChatKind: channel.ChatKindDirect, Thread: "dm1:m1"})
	pinnedOwners := channelroute.GuestOccupants(pinned, bareDM, now, ttl)
	if len(pinnedOwners) != 1 || pinnedOwners[0].Key() != channelroute.DirectKey("dm1") ||
		!pinnedOwners[0].Known() || !pinnedOwners[0].Active() ||
		pinnedOwners[0].MachineID() != "mac-9" || pinnedOwners[0].SessionID() != "sess-pin" || pinnedOwners[0].Generation() != 5 {
		t.Fatalf("bare DM fallback occupant = %+v", pinnedOwners)
	}
}

func TestGuestOwnershipChangedEveryFieldAndTimezone(t *testing.T) {
	atUTC := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	atPlus8 := atUTC.In(time.FixedZone("UTC+8", 8*3600))

	baseA := channelroute.NewGuestOccupant("k1", "t1", 2, "s1", "m1", atUTC, true, true)
	baseB := channelroute.NewGuestOccupant("k2", "t2", 3, "s2", "m2", atUTC, true, false)

	// Identical, reordered, and same-instant different-timezone slices must report unchanged.
	if channelroute.GuestOwnershipChanged([]channelroute.GuestOccupant{baseA, baseB}, []channelroute.GuestOccupant{baseB, baseA}) {
		t.Fatal("reordered occupants must not report changed")
	}
	sameInstant := channelroute.NewGuestOccupant("k1", "t1", 2, "s1", "m1", atPlus8, true, true)
	if channelroute.GuestOwnershipChanged([]channelroute.GuestOccupant{baseA}, []channelroute.GuestOccupant{sameInstant}) {
		t.Fatal("same instant in different timezone must not report changed")
	}
	if channelroute.GuestOwnershipChanged(nil, nil) {
		t.Fatal("two empty snapshots must not report changed")
	}

	// Mutating any single field or key membership must report changed.
	for name, mutated := range map[string][]channelroute.GuestOccupant{
		"added key":   {baseA, baseB},
		"removed key": {},
		"renamed key": {channelroute.NewGuestOccupant("k-other", "t1", 2, "s1", "m1", atUTC, true, true)},
		"topicID":     {channelroute.NewGuestOccupant("k1", "t-other", 2, "s1", "m1", atUTC, true, true)},
		"generation":  {channelroute.NewGuestOccupant("k1", "t1", 3, "s1", "m1", atUTC, true, true)},
		"sessionID":   {channelroute.NewGuestOccupant("k1", "t1", 2, "s-other", "m1", atUTC, true, true)},
		"machineID":   {channelroute.NewGuestOccupant("k1", "t1", 2, "s1", "m-other", atUTC, true, true)},
		"boundAt":     {channelroute.NewGuestOccupant("k1", "t1", 2, "s1", "m1", atUTC.Add(time.Nanosecond), true, true)},
		"known":       {channelroute.NewGuestOccupant("k1", "t1", 2, "s1", "m1", atUTC, false, true)},
		"active":      {channelroute.NewGuestOccupant("k1", "t1", 2, "s1", "m1", atUTC, true, false)},
	} {
		if !channelroute.GuestOwnershipChanged([]channelroute.GuestOccupant{baseA}, mutated) {
			t.Errorf("mutation %q was not detected as ownership change", name)
		}
	}
}

func TestRapidGuestOwnershipChangedEquivalence(t *testing.T) {
	baseTime := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	tzs := []*time.Location{time.UTC, time.FixedZone("UTC+8", 8*3600), time.FixedZone("UTC-5", -5*3600)}

	drawOccupants := func(rt *rapid.T, prefix string) []channelroute.GuestOccupant {
		keys := []string{"k1", "k2", "k3", "k4"}
		n := rapid.IntRange(0, len(keys)).Draw(rt, prefix+"N")
		out := make([]channelroute.GuestOccupant, n)
		for i := range n {
			at := baseTime.Add(time.Duration(rapid.IntRange(0, 10).Draw(rt, fmt.Sprintf("%sAt%d", prefix, i))) * time.Second)
			tz := rapid.SampledFrom(tzs).Draw(rt, fmt.Sprintf("%sTZ%d", prefix, i))
			out[i] = channelroute.NewGuestOccupant(
				keys[i],
				assistantwire.ChannelTopicID(rapid.SampledFrom([]string{"", "t1", "t2"}).Draw(rt, fmt.Sprintf("%sTid%d", prefix, i))),
				rapid.Uint64Range(0, 3).Draw(rt, fmt.Sprintf("%sGen%d", prefix, i)),
				rapid.SampledFrom([]string{"", "s1", "s2"}).Draw(rt, fmt.Sprintf("%sSess%d", prefix, i)),
				rapid.SampledFrom([]string{"", "m1", "m2"}).Draw(rt, fmt.Sprintf("%sMac%d", prefix, i)),
				at.In(tz),
				rapid.Bool().Draw(rt, fmt.Sprintf("%sKnown%d", prefix, i)),
				rapid.Bool().Draw(rt, fmt.Sprintf("%sAct%d", prefix, i)),
			)
		}
		return out
	}

	var changedCount, unchangedCount int
	rapid.Check(t, func(rt *rapid.T) {
		a := drawOccupants(rt, "a")
		b := drawOccupants(rt, "b")

		// Reflexivity, timezone equivalence, and permutation invariance on every iteration.
		shuffledA := slices.Clone(a)
		for i := len(shuffledA) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, fmt.Sprintf("shuf%d", i))
			shuffledA[i], shuffledA[j] = shuffledA[j], shuffledA[i]
		}
		if channelroute.GuestOwnershipChanged(a, shuffledA) {
			rt.Fatalf("shuffled slice reported changed: a=%+v shuffled=%+v", a, shuffledA)
		}
		unchangedCount++

		// Symmetry over distinct-key slices.
		ab := channelroute.GuestOwnershipChanged(a, b)
		ba := channelroute.GuestOwnershipChanged(b, a)
		if ab != ba {
			rt.Fatalf("asymmetric result: changed(a,b)=%v changed(b,a)=%v", ab, ba)
		}
		// Appending a fresh key must always trigger a symmetric change detection.
		extended := append(slices.Clone(a), channelroute.NewGuestOccupant("k-extra", "t-extra", 1, "s", "m", baseTime, true, true))
		if !channelroute.GuestOwnershipChanged(a, extended) || !channelroute.GuestOwnershipChanged(extended, a) {
			rt.Fatalf("added key failed symmetric change detection for a=%+v", a)
		}
		changedCount++
	})
	if changedCount == 0 || unchangedCount == 0 {
		t.Fatalf("property test was vacuous: changed=%d unchanged=%d", changedCount, unchangedCount)
	}
}

func TestDirectMainFallbackBoundaries(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const ttl = 2 * time.Hour
	legacy := channelroute.For(channel.View{Capabilities: channel.Capabilities{Threads: true}}, "")
	bareWithThread := legacy.Keys(channel.Message{ID: "om_1", ChatID: "dm1", ChatKind: channel.ChatKindDirect, Thread: "dm1:om_1"})
	bareNoThread := legacy.Keys(channel.Message{ID: "om_2", ChatID: "dm1", ChatKind: channel.ChatKindDirect, Thread: ""})

	// nil topics returns keys unchanged.
	if got := channelroute.DirectMainFallbackKeys(nil, bareWithThread, now, ttl); got != bareWithThread {
		t.Fatalf("nil topics altered keys: %+v", got)
	}

	// Own primary already aliased (even to an expired or unbound topic) must NOT be redirected to the pin.
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"pin": {Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "s-pin", At: now}},
			"own": {Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "", At: now.Add(-10 * time.Hour)}},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{
			channelroute.DirectKey("dm1"): "pin",
			"dm1:om_1":                    "own",
		},
	}
	if got := channelroute.DirectMainFallbackKeys(topics, bareWithThread, now, ttl); got.Primary() != "dm1:om_1" {
		t.Fatalf("already-aliased primary redirected to %q, want dm1:om_1", got.Primary())
	}

	// Bare direct message with empty legacy Thread still resolves to an active pin.
	if got := channelroute.DirectMainFallbackKeys(topics, bareNoThread, now, ttl); got.Primary() != channelroute.DirectKey("dm1") {
		t.Fatalf("bare DM without thread = %q, want DirectKey", got.Primary())
	}

	// Exact TTL boundary on pin: age == ttl redirects, age == ttl+1ns keeps dynamic primary.
	exactTTL := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"pin": {Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "s-pin", At: now.Add(-ttl)}},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{channelroute.DirectKey("dm1"): "pin"},
	}
	if got := channelroute.DirectMainFallbackKeys(exactTTL, bareWithThread, now, ttl); got.Primary() != channelroute.DirectKey("dm1") {
		t.Fatalf("exact ttl pin did not apply: %+v", got)
	}

	pastTTL := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"pin": {Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "s-pin", At: now.Add(-ttl - time.Nanosecond)}},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{channelroute.DirectKey("dm1"): "pin"},
	}
	if got := channelroute.DirectMainFallbackKeys(pastTTL, bareWithThread, now, ttl); got.Primary() != "dm1:om_1" {
		t.Fatalf("expired pin redirected: %+v", got)
	}

	// Reset pin (Generation > 1, empty SessionID) and dangling pin alias must not redirect.
	resetPin := channelroute.ResetBinding(exactTTL, "pin", now)
	if got := channelroute.DirectMainFallbackKeys(resetPin, bareWithThread, now, ttl); got.Primary() != "dm1:om_1" {
		t.Fatalf("reset pin redirected: %+v", got)
	}
	danglingPin := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{},
		Aliases:  map[string]assistantwire.ChannelTopicID{channelroute.DirectKey("dm1"): "ghost"},
	}
	if got := channelroute.DirectMainFallbackKeys(danglingPin, bareWithThread, now, ttl); got.Primary() != "dm1:om_1" {
		t.Fatalf("dangling pin redirected: %+v", got)
	}
}

func TestRestoreRunsAndAsksDeterministic(t *testing.T) {
	// Empty live returns stored unchanged and count 0.
	sRuns := []*channel.Run{{ID: "r1", Label: "stored-1"}, {ID: "r2", Label: "stored-2"}}
	gotRuns, n := channelroute.RestoreRuns(sRuns, nil)
	if n != 0 || len(gotRuns) != 2 || gotRuns[0].Label != "stored-1" || gotRuns[1].Label != "stored-2" {
		t.Fatalf("RestoreRuns(stored, nil) = (%+v, %d)", gotRuns, n)
	}

	// Overlapping ID replaces in place, new IDs append, duplicate live IDs collapse to last live item.
	liveRuns := []*channel.Run{
		{ID: "r2", Label: "live-2"},
		{ID: "r3", Label: "live-3-first"},
		{ID: "r3", Label: "live-3-final"},
	}
	gotRuns, n = channelroute.RestoreRuns(sRuns, liveRuns)
	if n != 3 || len(gotRuns) != 3 ||
		gotRuns[0].ID != "r1" || gotRuns[0].Label != "stored-1" ||
		gotRuns[1].ID != "r2" || gotRuns[1].Label != "live-2" ||
		gotRuns[2].ID != "r3" || gotRuns[2].Label != "live-3-final" {
		t.Fatalf("RestoreRuns merge = (%+v, %d)", gotRuns, n)
	}

	// RestoreAsks from nil stored.
	liveAsks := []*channel.Ask{
		{ID: "a1", Title: "ask-1"},
		{ID: "a2", Title: "ask-2"},
		{ID: "a1", Title: "ask-1-updated"},
	}
	gotAsks, n := channelroute.RestoreAsks(nil, liveAsks)
	if n != 3 || len(gotAsks) != 2 ||
		gotAsks[0].ID != "a1" || gotAsks[0].Title != "ask-1-updated" ||
		gotAsks[1].ID != "a2" || gotAsks[1].Title != "ask-2" {
		t.Fatalf("RestoreAsks from nil = (%+v, %d)", gotAsks, n)
	}
}

func TestRapidRestoreRunsAndAsksModel(t *testing.T) {
	var overlapObserved, dupLiveObserved int

	rapid.Check(t, func(rt *rapid.T) {
		idPool := []string{"id1", "id2", "id3", "id4", "id5", "id6"}

		// Build stored with at least 2 unique IDs.
		storedCount := rapid.IntRange(2, len(idPool)).Draw(rt, "storedN")
		usedStored := map[string]bool{}
		storedRuns := make([]*channel.Run, 0, storedCount)
		storedAsks := make([]*channel.Ask, 0, storedCount)
		for i := range storedCount {
			id := idPool[i]
			if rapid.Bool().Draw(rt, fmt.Sprintf("pickS%d", i)) {
				id = rapid.SampledFrom(idPool).Draw(rt, fmt.Sprintf("sid%d", i))
			}
			if usedStored[id] {
				continue
			}
			usedStored[id] = true
			storedRuns = append(storedRuns, &channel.Run{ID: id, Label: fmt.Sprintf("stored-%s", id)})
			storedAsks = append(storedAsks, &channel.Ask{ID: id, Title: fmt.Sprintf("stored-%s", id)})
		}
		if len(storedRuns) == 0 {
			usedStored[idPool[0]] = true
			storedRuns = append(storedRuns, &channel.Run{ID: idPool[0], Label: "stored-id1"})
			storedAsks = append(storedAsks, &channel.Ask{ID: idPool[0], Title: "stored-id1"})
		}

		// Build live with >= len(idPool)+1 items so duplicate live IDs occur on every iteration,
		// and ensure at least one live item overlaps stored.
		liveCount := rapid.IntRange(len(idPool)+1, len(idPool)+5).Draw(rt, "liveN")
		liveRuns := make([]*channel.Run, liveCount)
		liveAsks := make([]*channel.Ask, liveCount)
		seenLive := map[string]bool{}
		for i := range liveCount {
			id := rapid.SampledFrom(idPool).Draw(rt, fmt.Sprintf("lid%d", i))
			if i == 0 {
				id = storedRuns[0].ID
			}
			if usedStored[id] {
				overlapObserved++
			}
			if seenLive[id] {
				dupLiveObserved++
			}
			seenLive[id] = true
			tag := fmt.Sprintf("live-%d-%s", i, id)
			liveRuns[i] = &channel.Run{ID: id, Label: tag}
			liveAsks[i] = &channel.Ask{ID: id, Title: tag}
		}

		// Independent specification model:
		// Order = stored IDs in original order, followed by new live IDs in first-seen order;
		// value for each ID = last live item with that ID if present, else stored item.
		wantOrder := make([]string, 0, len(idPool))
		wantTag := make(map[string]string, len(idPool))
		for _, r := range storedRuns {
			wantOrder = append(wantOrder, r.ID)
			wantTag[r.ID] = r.Label
		}
		for _, r := range liveRuns {
			if _, ok := wantTag[r.ID]; !ok {
				wantOrder = append(wantOrder, r.ID)
			}
			wantTag[r.ID] = r.Label
		}

		gotRuns, runCount := channelroute.RestoreRuns(slices.Clone(storedRuns), liveRuns)
		gotAsks, askCount := channelroute.RestoreAsks(slices.Clone(storedAsks), liveAsks)
		if runCount != len(liveRuns) || askCount != len(liveAsks) {
			rt.Fatalf("counts = (%d, %d), want %d", runCount, askCount, len(liveRuns))
		}
		if len(gotRuns) != len(wantOrder) || len(gotAsks) != len(wantOrder) {
			rt.Fatalf("lengths = (%d, %d), want %d", len(gotRuns), len(gotAsks), len(wantOrder))
		}
		for i, id := range wantOrder {
			if gotRuns[i].ID != id || gotRuns[i].Label != wantTag[id] {
				rt.Fatalf("run[%d] = (%q, %q), want (%q, %q)", i, gotRuns[i].ID, gotRuns[i].Label, id, wantTag[id])
			}
			if gotAsks[i].ID != id || gotAsks[i].Title != wantTag[id] {
				rt.Fatalf("ask[%d] = (%q, %q), want (%q, %q)", i, gotAsks[i].ID, gotAsks[i].Title, id, wantTag[id])
			}
		}

		// Idempotency: re-applying the same live slice produces identical ordered items.
		gotRuns2, _ := channelroute.RestoreRuns(slices.Clone(gotRuns), liveRuns)
		if !reflect.DeepEqual(gotRuns2, gotRuns) {
			rt.Fatalf("RestoreRuns not idempotent:\n first  %+v\n second %+v", gotRuns, gotRuns2)
		}
	})

	if overlapObserved == 0 || dupLiveObserved == 0 {
		t.Fatalf("property test was vacuous: overlap=%d dupLive=%d", overlapObserved, dupLiveObserved)
	}
}

func TestSendCardAndEditCardBoundaries(t *testing.T) {
	ask := &wire.ChannelAsk{Token: "tok"}

	t.Run("SendCard forwards context, translates wrapped CodeNoButtons, preserves other RPC errors", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var gotCtxErr error
		call := func(c context.Context, _ string, _, _ any) error {
			gotCtxErr = c.Err()
			return fmt.Errorf("wrapped: %w", &rpc.Error{Code: assistantwire.CodeNoButtons, Message: "unsupported"})
		}
		// MaxText=0 means no split limit -> 1 piece.
		view := channel.View{ID: "bot", Capabilities: channel.Capabilities{MaxText: 0}}
		if _, err := channelroute.SendCard(ctx, call, view, "ref", "Choose one", "m1", ask); !errors.Is(err, channel.ErrNoButtons) {
			t.Fatalf("wrapped CodeNoButtons err = %v, want channel.ErrNoButtons", err)
		}
		if !errors.Is(gotCtxErr, context.Canceled) {
			t.Fatalf("SendCard did not propagate caller context: %v", gotCtxErr)
		}

		otherRPC := &rpc.Error{Code: assistantwire.CodeCannotSend, Message: "cannot send"}
		callOther := func(context.Context, string, any, any) error { return otherRPC }
		if _, err := channelroute.SendCard(t.Context(), callOther, view, "ref", "Choose one", "m1", ask); errors.Is(err, channel.ErrNoButtons) || !errors.Is(err, otherRPC) {
			t.Fatalf("non-NoButtons RPC error = %v, want %v", err, otherRPC)
		}
	})

	t.Run("EditCard sets bounded deadline, cancels context on return, and redacts text from error logs", func(t *testing.T) {
		var capturedCtx context.Context
		var hasDeadline bool
		call := func(ctx context.Context, _ string, _, _ any) error {
			capturedCtx = ctx
			_, hasDeadline = ctx.Deadline()
			return errors.New("rpc timeout")
		}
		var logged []string
		secretText := "CONFIDENTIAL_CARD_BODY_12345"
		channelroute.EditCard(call, func(f string, args ...any) {
			logged = append(logged, fmt.Sprintf(f, args...))
		}, "bot", "m9", secretText)

		if !hasDeadline {
			t.Fatal("EditCard call context must have a finite timeout deadline")
		}
		if capturedCtx == nil || !errors.Is(capturedCtx.Err(), context.Canceled) {
			t.Fatalf("EditCard must cancel its timeout context on return, got err=%v", capturedCtx.Err())
		}
		if len(logged) != 1 || strings.Contains(logged[0], secretText) || !strings.Contains(logged[0], "bot") {
			t.Fatalf("EditCard log = %q, want channel id and no card text", logged)
		}
	})
}

func TestSendPiecesEmptyMultiPieceImagesAndMidStreamFailure(t *testing.T) {
	t.Run("whitespace-only text with no images sends nothing", func(t *testing.T) {
		view := channel.View{ID: "chat", Capabilities: channel.Capabilities{MaxText: 100}}
		var calls int
		err := channelroute.SendPieces(view, channel.SendParams{Ref: "r0", Text: "   \n\t  ", Kind: channel.OutAnswer}, proto.ToneCardRef{}, nil, func(map[string]any) error {
			calls++
			return nil
		})
		if err != nil || calls != 0 {
			t.Fatalf("empty SendPieces: err=%v calls=%d, want nil and 0", err, calls)
		}
	})

	t.Run("multi-piece send numbers refs and attaches images only to last piece", func(t *testing.T) {
		view := channel.View{ID: "chat", Capabilities: channel.Capabilities{MaxText: 15, ImagesOut: true}}
		blobs := []channel.Blob{{Name: "p.jpg", MIME: "image/jpeg", Data: []byte("img")}}
		var sent []map[string]any
		err := channelroute.SendPieces(
			view,
			channel.SendParams{Ref: "ans-1", Text: "First piece.\nSecond piece.\nThird piece.", Kind: channel.OutAnswer, ReplyTo: "m1"},
			proto.ToneCardRef{},
			func(text string) (string, []channel.Blob) { return text, blobs },
			func(params map[string]any) error {
				sent = append(sent, params)
				return nil
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		if len(sent) < 2 {
			t.Fatalf("expected >= 2 pieces, got %d", len(sent))
		}
		for i, p := range sent {
			wantRef := fmt.Sprintf("ans-1#%d", i)
			if p["ref"] != wantRef {
				t.Fatalf("piece %d ref = %v, want %q", i, p["ref"], wantRef)
			}
			_, hasImages := p["images"]
			wantImages := i == len(sent)-1
			if hasImages != wantImages {
				t.Fatalf("piece %d hasImages = %v, want %v", i, hasImages, wantImages)
			}
		}
	})

	t.Run("mid-stream send error stops immediately without sending remaining pieces", func(t *testing.T) {
		view := channel.View{ID: "chat", Capabilities: channel.Capabilities{MaxText: 15}}
		wantErr := errors.New("piece 1 failed")
		var sentRefs []string
		err := channelroute.SendPieces(
			view,
			channel.SendParams{Ref: "ans-2", Text: "Line one ok.\nLine two ok.\nLine three ok.", Kind: channel.OutAnswer},
			proto.ToneCardRef{},
			nil,
			func(params map[string]any) error {
				sentRefs = append(sentRefs, params["ref"].(string))
				if len(sentRefs) == 2 {
					return wantErr
				}
				return nil
			},
		)
		if !errors.Is(err, wantErr) || len(sentRefs) != 2 {
			t.Fatalf("mid-stream error = %v after refs %v, want error after 2 pieces", err, sentRefs)
		}
	})
}
