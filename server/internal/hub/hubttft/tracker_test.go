package hubttft

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestHubTTFTFallbackAndNodePassthrough(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)

	// Historical replay without live send/delta stays omitted.
	hist := []proto.Item{{ID: "h1#0", Seq: 1, TS: t0, Role: "assistant", Kind: proto.KindText, Text: "historical"}}
	if tr.Annotate("m1", "s1", hist, false) || hist[0].TTFTMS != nil {
		t.Fatalf("historical replay must omit ttft_ms: %v", hist[0].TTFTMS)
	}

	// Hub fallback path: send armed -> first delta -> session.items without node ttft_ms.
	tr.Arm("m1", "s1", t0)
	ms, ok := tr.FirstToken("m1", "s1", t0.Add(310*time.Millisecond))
	if !ok || ms != 310 {
		t.Fatalf("hub firstToken = %d (%v), want 310 (true)", ms, ok)
	}
	live := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: t0, Role: "user", Kind: proto.KindText, Text: "hello"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(320 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "world"},
	}
	if !tr.Annotate("m1", "s1", live, true) || live[1].TTFTMS == nil || *live[1].TTFTMS != 310 {
		t.Fatalf("hub fallback failed to attach ttft_ms: %+v", live[1].TTFTMS)
	}

	// Node-provided TTFTMS takes precedence and is never overwritten by Hub fallback.
	tr.Arm("m1", "s2", t0)
	tr.FirstToken("m1", "s2", t0.Add(500*time.Millisecond))
	fromNode := []proto.Item{
		{ID: "a2#0", Seq: 1, TS: t0.Add(510 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "fast", TTFTMS: proto.Int64(190)},
		{ID: "a2#1", Seq: 2, TS: t0.Add(700 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "tail"},
	}
	tr.Annotate("m1", "s2", fromNode, true)
	if fromNode[0].TTFTMS == nil || *fromNode[0].TTFTMS != 190 {
		t.Fatalf("node-provided ttft_ms overwritten: %v", fromNode[0].TTFTMS)
	}
	if fromNode[1].TTFTMS != nil {
		t.Fatalf("second item should stay nil after node ttft_ms consumed turn: %v", *fromNode[1].TTFTMS)
	}
}

func TestHubTTFTItemBeforeDeltaAndLatestPageBind(t *testing.T) {
	var tr Tracker
	t0 := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)

	// Item-before-delta ordering: session.items arrives first while armed, then session.delta arrives.
	tr.Arm("m1", "s-order", t0)
	pushed := []proto.Item{
		{ID: "old#0", Seq: 1, TS: t0.Add(-30 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "prior"},
		{ID: "a1#0", Seq: 2, TS: t0.Add(200 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"},
	}
	tr.Annotate("m1", "s-order", pushed, true)
	ms, ok := tr.FirstToken("m1", "s-order", t0.Add(240*time.Millisecond))
	if !ok || ms != 240 {
		t.Fatalf("firstToken = %d (%v), want 240 (true)", ms, ok)
	}
	// Follow-up read of a1#0 (even with allowBind=false) returns 240ms; second item stays nil.
	reread := []proto.Item{
		{ID: "a1#0", Seq: 2, TS: t0.Add(200 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"},
		{ID: "a1#1", Seq: 3, TS: t0.Add(500 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "extra"},
	}
	if !tr.Annotate("m1", "s-order", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 240 {
		t.Fatalf("item-before-delta lost ttft_ms on reread: %+v", reread[0].TTFTMS)
	}
	if reread[1].TTFTMS != nil {
		t.Fatalf("second item must stay nil after awaiting item bound: %v", *reread[1].TTFTMS)
	}

	// Native node ttft_ms arriving while armed consumes the turn so a late delta is ignored.
	tr.Arm("m1", "s-native", t0)
	nativeItems := []proto.Item{
		{ID: "n1#0", Seq: 1, TS: t0.Add(150 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "ok", TTFTMS: proto.Int64(145)},
	}
	tr.Annotate("m1", "s-native", nativeItems, true)
	if _, late := tr.FirstToken("m1", "s-native", t0.Add(400*time.Millisecond)); late {
		t.Fatal("late delta should be ignored after native ttft_ms consumed armed turn")
	}
}

func TestHubTTFTDisarmClearsBoundFallbackAndNativeOverwritesFallback(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	t.Run("disarm clears fallback bound via delta-then-item", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-q1", t0)
		if _, ok := tr.FirstToken("m1", "s-q1", t0.Add(80*time.Millisecond)); !ok {
			t.Fatal("expected FirstToken to record pending fallback")
		}
		live := []proto.Item{{ID: "prev#0", Seq: 1, TS: t0.Add(90 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if !tr.Annotate("m1", "s-q1", live, true) || live[0].TTFTMS == nil || *live[0].TTFTMS != 80 {
			t.Fatalf("expected temporary fallback bind before disarm, got %+v", live[0].TTFTMS)
		}
		// Queued/refused send disarms t0: the bogus fallback binding must be rolled back.
		tr.Disarm("m1", "s-q1", t0)
		reread := []proto.Item{{ID: "prev#0", Seq: 1, TS: t0.Add(90 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if tr.Annotate("m1", "s-q1", reread, false) || reread[0].TTFTMS != nil {
			t.Fatalf("Disarm leaked bound fallback ttft_ms after delta-then-item: %v", reread[0].TTFTMS)
		}
	})

	t.Run("disarm clears fallback bound via item-then-delta", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-q2", t0)
		pushed := []proto.Item{{ID: "prev#1", Seq: 1, TS: t0.Add(50 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		tr.Annotate("m1", "s-q2", pushed, true)
		if _, ok := tr.FirstToken("m1", "s-q2", t0.Add(75*time.Millisecond)); !ok {
			t.Fatal("expected FirstToken to bind awaiting item")
		}
		tr.Disarm("m1", "s-q2", t0)
		reread := []proto.Item{{ID: "prev#1", Seq: 1, TS: t0.Add(50 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "prior turn"}}
		if tr.Annotate("m1", "s-q2", reread, false) || reread[0].TTFTMS != nil {
			t.Fatalf("Disarm leaked bound fallback ttft_ms after item-then-delta: %v", reread[0].TTFTMS)
		}
	})

	t.Run("disarm with different timestamp preserves prior turn binding", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-keep", t0)
		tr.FirstToken("m1", "s-keep", t0.Add(300*time.Millisecond))
		turn1 := []proto.Item{{ID: "t1#0", Seq: 1, TS: t0.Add(310 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "turn 1"}}
		tr.Annotate("m1", "s-keep", turn1, true)
		t1 := t0.Add(2 * time.Second)
		tr.Arm("m1", "s-keep", t1)
		tr.Disarm("m1", "s-keep", t1)
		reread := []proto.Item{{ID: "t1#0", Seq: 1, TS: t0.Add(310 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "turn 1"}}
		if !tr.Annotate("m1", "s-keep", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 300 {
			t.Fatalf("Disarm of newer send erased prior turn binding: %+v", reread[0].TTFTMS)
		}
	})

	t.Run("native ttft_ms overwrites cached fallback and survives disarm", func(t *testing.T) {
		var tr Tracker
		tr.Arm("m1", "s-nat", t0)
		tr.FirstToken("m1", "s-nat", t0.Add(260*time.Millisecond))
		first := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"}}
		tr.Annotate("m1", "s-nat", first, true)
		if first[0].TTFTMS == nil || *first[0].TTFTMS != 260 {
			t.Fatalf("expected initial fallback 260, got %+v", first[0].TTFTMS)
		}
		native := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply", TTFTMS: proto.Int64(185)}}
		tr.Annotate("m1", "s-nat", native, true)
		tr.Disarm("m1", "s-nat", t0)
		reread := []proto.Item{{ID: "m1#0", Seq: 1, TS: t0.Add(270 * time.Millisecond), Role: "assistant", Kind: proto.KindText, Text: "reply"}}
		if !tr.Annotate("m1", "s-nat", reread, false) || reread[0].TTFTMS == nil || *reread[0].TTFTMS != 185 {
			t.Fatalf("expected native ttft_ms 185 to overwrite fallback and survive disarm, got %+v", reread[0].TTFTMS)
		}
	})
}

// Dispatch marks the send's dispatch and arms the session; Returned marks the node's return; a delta with text is the
// first token, marked on the send (first_token) and measured once; a disarmed turn, one with no session and an empty
// delta mark and measure nothing.
func TestDispatchFollowsTheTurnToItsFirstToken(t *testing.T) {
	var out bytes.Buffer
	send := NewTiming(log.New(&out, "", 0), "a1b2", time.Now())
	ctx := WithTiming(context.Background(), send)
	var tr Tracker
	turn := tr.Dispatch(ctx, "m1", "s1")
	turn.Returned(true)
	tr.Delta("m1", "s1", "", time.Now())
	tr.Delta("m1", "s1", "Hello", time.Now())
	tr.Delta("m1", "s1", " world", time.Now())
	tr.Dispatch(ctx, "m1", "s2").Disarm()
	tr.Delta("m1", "s2", "Hello", time.Now())
	tr.Dispatch(ctx, "m1", "").Disarm()
	var phases []string
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		phases = append(phases, strings.TrimPrefix(strings.Fields(line)[2], "phase="))
	}
	want := []string{"dispatch_started", "node_returned", "first_token", "dispatch_started", "first_token_missing", "dispatch_started"}
	if !slices.Equal(phases, want) {
		t.Errorf("marked %v, want %v", phases, want)
	}
	if _, ok := tr.FirstToken("m1", "s2", time.Now()); ok {
		t.Error("a disarmed turn measured its first token")
	}
}

func TestSendTimingOutcomes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		var tr Tracker
		ctx, end := causaltrace.StartSpan(t.Context(), causaltrace.NewRing(1), causaltrace.ProcessHub, "hub", "http", "send", "", "")
		defer end(nil, "")
		_, req := Received(httptest.NewRequestWithContext(ctx, "POST", "/", nil), log.New(&out, "", 0), "client-id", time.Now())
		dispatch := func() Turn { return tr.Dispatch(req.Context(), "m", "s") }
		dispatch().Queued()
		dispatch().Disarm()
		dispatch()
		tr.Completed("m", "s")
		dispatch()
		tr.Delta("m", "s", "private body", time.Now())
		dispatch()
		tr.Annotate("m", "s", []proto.Item{{Role: "assistant", Kind: proto.KindText, TTFTMS: proto.Int64(42)}}, true)
		dispatch()
		<-time.After(time.Millisecond) // the bubble's clock
		dispatch()
		<-time.After(10 * time.Minute) // the bubble's clock
		synctest.Wait()
		dispatch()
		for i := range MaxSessions {
			tr.Arm("m", fmt.Sprint(i), time.Now().Add(time.Second))
		}
		logs := out.String()
		for _, detail := range []string{"reason=queued", "reason=canceled", "reason=completed_without_stream", "reason=superseded", "reason=timeout", "reason=evicted", "source=native", "source=streaming"} {
			if strings.Count(logs, detail) != 1 {
				t.Errorf("expected one %s in %s", detail, logs)
			}
		}
		for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
			if !strings.Contains(line, "trace="+proto.SendTraceID("client-id")+" ") || !strings.Contains(line, "trace_id="+causaltrace.TraceIDOf(ctx)) || strings.Contains(line, "private body") {
				t.Errorf("unexpected line %q", line)
			}
		}
	})
}

func TestConcurrentFirstTokenOutcome(t *testing.T) {
	var tr Tracker
	var out bytes.Buffer
	ctx := WithTiming(t.Context(), NewTiming(log.New(&out, "", 0), "key", time.Now()))
	for range 64 {
		turn := tr.Dispatch(ctx, "m", "s")
		var wg sync.WaitGroup
		wg.Go(turn.Disarm)
		wg.Go(func() { tr.Completed("m", "s") })
		wg.Go(func() { tr.Delta("m", "s", "text", time.Now()) })
		wg.Wait()
	}
	if n := strings.Count(out.String(), "phase=first_token"); n != 64 {
		t.Fatalf("got %d outcomes", n)
	}
}

func TestTrackerNilReceiverCompletedAndDeterministicEviction(t *testing.T) {
	var nilTracker *Tracker
	nilTracker.Completed("m1", "s1")

	t0 := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	for iter := range 16 {
		var tr Tracker
		for i := range MaxSessions {
			tr.Arm("m1", fmt.Sprintf("s-%03d", i), t0)
		}
		// All MaxSessions entries share identical touchedAt=t0; inserting one more must
		// deterministically evict the lexicographically smallest key ("m1", "s-000").
		tr.Arm("m1", "s-extra", t0)
		if _, ok := tr.FirstToken("m1", "s-000", t0.Add(time.Millisecond)); ok {
			t.Fatalf("iter %d: expected lexicographically smallest tied session s-000 to be evicted", iter)
		}
		if _, ok := tr.FirstToken("m1", "s-001", t0.Add(time.Millisecond)); !ok {
			t.Fatalf("iter %d: expected non-smallest tied session s-001 to remain armed", iter)
		}
	}
}
