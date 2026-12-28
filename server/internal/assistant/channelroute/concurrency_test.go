package channelroute

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestConcurrentAnchorsReadWriteAndSendReply(t *testing.T) {
	seed := Anchors(nil).With("m1", "s1", assistantwire.ChannelAnchor{
		Contribution: "c0",
		ChatID:       "g0",
		TopicID:      "t0",
		ReplyTo:      "msg-0",
		Sequence:     1,
	})
	var current atomic.Pointer[Anchors]
	current.Store(&seed)

	const (
		writers = 4
		readers = 6
		iters   = 40
	)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var errCount atomic.Int64
	var sends atomic.Int64

	// Writers derive new immutable Anchors snapshots concurrently via With and Without.
	for w := range writers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for i := range iters {
				snap := *current.Load()
				contrib := fmt.Sprintf("c%d", worker+1)
				next := snap.With("m1", "s1", assistantwire.ChannelAnchor{
					Contribution: contrib,
					ChatID:       assistantwire.ChannelChatID(fmt.Sprintf("g%d", worker+1)),
					ReplyTo:      fmt.Sprintf("msg-%d-%d", worker, i),
					Sequence:     int64(10 + worker*iters + i),
				})
				if i%7 == 0 {
					next = next.Without(contrib)
				}
				// Verify original snapshot was not mutated when deriving next.
				if _, ok := snap.Lookup("m1", "s1"); !ok {
					errCount.Add(1)
				}
				copyNext := next
				current.Store(&copyNext)
			}
		}(w)
	}

	// Readers concurrently Lookup, Resolve, and SendReply against published snapshots.
	seedID := AnchorID("c0", "msg-0")
	args := fmt.Appendf(nil, `{"anchor":%q,"text":"ack","ref":"r1"}`, seedID)
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range iters {
				snap := *current.Load()
				if _, ok := snap.Lookup("m1", "s1"); !ok {
					errCount.Add(1)
				}
				if got, ok := snap.Resolve("m1", "s1", seedID); ok {
					if got.Contribution != "c0" || got.ReplyTo != "msg-0" {
						errCount.Add(1)
					}
					if _, err := snap.SendReply("m1", "s1", args, func(a assistantwire.ChannelAnchor, id string, p channel.SendParams) error {
						if a.ReplyTo != "msg-0" || id != seedID || p.Text != "ack" {
							errCount.Add(1)
						}
						sends.Add(1)
						return nil
					}); err != nil {
						errCount.Add(1)
					}
				}
			}
		}()
	}

	close(start)
	wg.Wait()

	if errCount.Load() != 0 {
		t.Fatalf("concurrent anchor checks recorded %d errors", errCount.Load())
	}
	if sends.Load() == 0 {
		t.Fatal("expected at least one concurrent SendReply execution")
	}
	// Seed snapshot captured before all concurrent work must remain bit-for-bit intact.
	if got, ok := seed.Resolve("m1", "s1", ""); !ok || got.ReplyTo != "msg-0" {
		t.Fatalf("seed snapshot was mutated: got=%+v ok=%v", got, ok)
	}
}

func TestConcurrentTopicsSnapshotReadsAndCopyOnWriteTransitions(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const ttl = 2 * time.Hour
	view := channel.View{ID: "chat", Capabilities: channel.Capabilities{Threads: true}}
	legacy := For(view, "")
	guestKeys := legacy.Keys(GuestThreadMessage("dm-race", "root-1"))
	bareKeys := legacy.Keys(channel.Message{ID: "m1", ChatID: "dm-race", ChatKind: channel.ChatKindDirect, Thread: "dm-race:m1"})

	initial := BindKeys(nil, guestKeys, "t-guest", now, ttl)
	ent := initial.Entities["t-guest"]
	ent.Binding = assistantwire.ChannelThreadBinding{MachineID: "mac-1", SessionID: "sess-1", At: now}
	initial.Entities["t-guest"] = ent

	var current atomic.Pointer[assistantwire.ChannelTopics]
	current.Store(initial)

	const (
		writers = 3
		readers = 6
		iters   = 35
	)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var errCount atomic.Int64
	var reads atomic.Int64

	// Writers derive copy-on-write snapshots via BindKeys, ResetBinding, and CloneTopics+Prune.
	for w := range writers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			rTopic := For(view, channel.ThreadModePerTopic)
			for i := range iters {
				snap := current.Load()
				msgKeys := rTopic.Keys(channel.Message{
					ChatKind: channel.ChatKindTopic,
					ChatID:   "g1",
					TopicID:  fmt.Sprintf("topic-%d-%d", worker, i%5),
					Thread:   fmt.Sprintf("opaque-%d-%d", worker, i%5),
				})
				id := assistantwire.ChannelTopicID(fmt.Sprintf("ent-%d-%d", worker, i%5))
				next := BindKeys(snap, msgKeys, id, now.Add(time.Duration(i)*time.Second), ttl)
				if i%4 == 0 {
					next = ResetBinding(next, id, now.Add(time.Duration(i+1)*time.Second))
				}
				if i%5 == 0 {
					pruned := CloneTopics(next)
					Prune(pruned, now.Add(time.Duration(i+2)*time.Second), ThreadsKeepFor, func(tid assistantwire.ChannelTopicID) bool {
						return tid == "t-guest"
					})
					next = pruned
				}
				current.Store(next)
			}
		}(w)
	}

	// Readers exercise ResolveRouteKeys, GuestOccupants, GuestOwnershipChanged, and LegacyBindings concurrently.
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for range iters {
				snap := current.Load()
				resolved := ResolveRouteKeys(snap, bareKeys, now, ttl)
				if resolved.Primary() != DirectKey("dm-race") {
					errCount.Add(1)
				}
				o1 := GuestOccupants(snap, guestKeys, now, ttl)
				o2 := GuestOccupants(snap, guestKeys, now, ttl)
				if len(o1) != 2 || GuestOwnershipChanged(o1, o2) {
					errCount.Add(1)
				}
				legacyRows := LegacyBindings(snap)
				if legacyRows[DirectKey("dm-race")] == nil || legacyRows[DirectKey("dm-race")].SessionID != wireids.SessionID("sess-1") {
					errCount.Add(1)
				}
				reads.Add(1)
			}
		}()
	}

	close(start)
	wg.Wait()

	if errCount.Load() != 0 {
		t.Fatalf("concurrent topic operations recorded %d errors", errCount.Load())
	}
	if reads.Load() != readers*iters {
		t.Fatalf("reads = %d, want %d", reads.Load(), readers*iters)
	}
}

func TestConcurrentRoutingPolicyAndRevisionEvaluation(t *testing.T) {
	view := channel.View{
		ID:           "examplechat",
		Source:       channel.SourcePlugin,
		Installed:    true,
		Enabled:      true,
		Target:       &channel.Target{Kind: channel.TargetConversation, MachineID: "m1", SessionID: "s1", Title: "Title"},
		Capabilities: channel.Capabilities{Threads: true},
	}
	overrides := []channel.GroupOverride{
		channel.NewGroupOverride("g-b", channel.GroupPolicyTopic()),
		channel.NewGroupOverride("g-a", channel.GroupPolicyShared()),
	}
	features := map[string]bool{channel.FeatureAsks: true, channel.FeaturePushes: false}
	transport := map[string]*channel.TargetOverride{view.ID: {Mode: channel.TargetOverrideThreads}}
	routing := ForSaved(view, channel.ThreadModePerTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), overrides)
	wantRev := RevisionWithPolicy(view, 5, view.Target, channel.ThreadModePerTopic, 12, features,
		channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), overrides)

	const (
		workers = 8
		iters   = 40
	)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var errCount atomic.Int64

	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			for range iters {
				kDM := routing.Keys(channel.Message{ChatKind: channel.ChatKindDirect, ChatID: "dm1", Thread: "dm1:1"})
				kGrp := routing.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g-c", TopicID: "t1", Thread: "leg"})
				kOv := routing.Keys(channel.Message{ChatKind: channel.ChatKindTopic, ChatID: "g-a", TopicID: "t1", Thread: "leg"})
				if kDM.Primary() != DirectKey("dm1") || kGrp.Primary() != GroupKey("g-c") || kGrp.Alias() != TopicKey("g-c", "t1") || kOv.Primary() != GroupKey("g-a") || kOv.Topic() != "" {
					errCount.Add(1)
				}
				if rev := RevisionWithPolicy(view, 5, view.Target, channel.ThreadModePerTopic, 12, features,
					channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), overrides); rev != wantRev {
					errCount.Add(1)
				}
				if ov := TargetOverrideFor(view, channel.ThreadModePerTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), overrides, transport); ov == nil || ov.Mode != channel.TargetOverrideGroupsAndTopics {
					errCount.Add(1)
				}
				p, g, sorted := DisplayRouting(channel.ThreadModePerTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), overrides)
				if p != channel.PrivatePolicyPerChat() || g != channel.GroupPolicyMessage() || len(sorted) != 2 || sorted[0].ChatID() != "g-a" {
					errCount.Add(1)
				}
				if worker%2 == 0 {
					nextG := channel.GroupPolicyTopic()
					if _, np, ng, _, err := ApplyRoutingUpdate(view, nil, nil, &nextG, nil, channel.ThreadModePerTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicyMessage(), overrides); err != nil || np != channel.PrivatePolicyPerChat() || ng != nextG {
						errCount.Add(1)
					}
				}
			}
		}(w)
	}

	close(start)
	wg.Wait()

	if errCount.Load() != 0 {
		t.Fatalf("concurrent routing/policy/revision evaluation recorded %d errors", errCount.Load())
	}
	if view.Target.Title != "Title" || overrides[0].ChatID() != "g-b" {
		t.Fatal("shared inputs were mutated during concurrent evaluation")
	}
}

func TestConcurrentSendPiecesAndObservationLoggerSwap(t *testing.T) {
	channelObserveMu.Lock()
	origLogf := channelObserveLogf
	channelObserveMu.Unlock()
	t.Cleanup(func() {
		channelObserveMu.Lock()
		channelObserveLogf = origLogf
		channelObserveMu.Unlock()
	})

	var logged atomic.Int64
	countingLogf := func(string, ...any) {
		logged.Add(1)
	}

	// Verify nil logger path directly before concurrent swapping.
	channelObserveMu.Lock()
	channelObserveLogf = nil
	channelObserveMu.Unlock()
	view := channel.View{ID: "im_race", Kind: channel.KindIM, Capabilities: channel.Capabilities{MaxText: 200}}
	reply := channel.SendParams{Ref: "r-nil", Text: "Check task 305132802 right away.", Kind: channel.OutAnswer, ReplyTo: "m1"}
	if err := SendPieces(view, reply, proto.ToneCardRef{}, nil, func(map[string]any) error { return nil }); err != nil {
		t.Fatalf("SendPieces with nil logger failed: %v", err)
	}

	const (
		senders = 6
		iters   = 25
	)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var errCount atomic.Int64

	// Swap channelObserveLogf between nil and countingLogf under channelObserveMu while senders run.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := range iters * 2 {
			channelObserveMu.Lock()
			if i%2 == 0 {
				channelObserveLogf = countingLogf
			} else {
				channelObserveLogf = nil
			}
			channelObserveMu.Unlock()
		}
		channelObserveMu.Lock()
		channelObserveLogf = countingLogf
		channelObserveMu.Unlock()
	}()

	for s := range senders {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			for i := range iters {
				p := channel.SendParams{
					Ref:     fmt.Sprintf("r-%d-%d", id, i),
					Text:    "Review task 305132802 before deploy.",
					Kind:    channel.OutAnswer,
					ReplyTo: "m1",
				}
				if err := SendPieces(view, p, proto.ToneCardRef{}, nil, func(map[string]any) error { return nil }); err != nil {
					errCount.Add(1)
				}
			}
		}(s)
	}

	close(start)
	wg.Wait()

	// Final deterministic send after logger settles captures anonymous unresolved_entities and draft_hash without leaks.
	var captured []string
	channelObserveMu.Lock()
	channelObserveLogf = func(format string, args ...any) {
		logged.Add(1)
		captured = append(captured, fmt.Sprintf(format, args...))
	}
	channelObserveMu.Unlock()
	unresolvedReply := channel.SendParams{
		Ref:     "r-final",
		Text:    "See PR #42 and task 305132802 for details.",
		Kind:    channel.OutAnswer,
		ReplyTo: "m1",
	}
	if err := SendPieces(view, unresolvedReply, proto.ToneCardRef{}, nil, func(map[string]any) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if errCount.Load() != 0 {
		t.Fatalf("concurrent SendPieces recorded %d errors", errCount.Load())
	}
	if logged.Load() == 0 || len(captured) != 1 {
		t.Fatalf("expected observation log capture, logged=%d captured=%v", logged.Load(), captured)
	}
	if !strings.Contains(captured[0], "draft_hash=") || !strings.Contains(captured[0], "unresolved_entities=1") {
		t.Fatalf("expected anonymous draft_hash and unresolved_entities=1 in %q", captured[0])
	}
	for _, rawToken := range []string{"PR #42", "305132802"} {
		if strings.Contains(captured[0], rawToken) {
			t.Fatalf("observation log leaked raw token %q: %q", rawToken, captured[0])
		}
	}
}
