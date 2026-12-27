package codexqueue_test

import (
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestWithdrawalsExternalRemovalAndVerifyDeparture(t *testing.T) {
	var w codexqueue.Withdrawals
	now := time.Now()

	// Arbitrary IDs not noted by Persona or expected via echo are never tracked.
	cands := w.ObserveSnapshot("s1", "/h", "t1", []string{"codex-app-only"}, codexqueue.SourceSQLite, true, now, time.Hour, func(string, string) bool { return false })
	if len(cands) != 0 {
		t.Fatalf("unexpected candidates: %v", cands)
	}
	cands = w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now, time.Hour, func(string, string) bool { return false })
	if len(cands) != 0 {
		t.Fatalf("non-Persona item must never trigger verify: %v", cands)
	}

	// Persona-queued item disappears from an authoritative SQLite snapshot -> verify candidate.
	w.NoteQueued("s1", "/h", "t1", "cid-1", codexqueue.SourceSQLite, now)
	cands = w.ObserveSnapshot("s1", "/h", "t1", []string{"cid-1"}, codexqueue.SourceSQLite, true, now, time.Hour, nil)
	if len(cands) != 0 {
		t.Fatalf("present item should not trigger verify: %v", cands)
	}
	cands = w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now.Add(time.Second), time.Hour, nil)
	if len(cands) != 1 || cands[0].ClientMsgID() != "cid-1" {
		t.Fatalf("expected cid-1 candidate, got %+v", cands)
	}
	// Duplicate snapshots while verification is already running do not spawn duplicate checks.
	if dup := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now.Add(2*time.Second), time.Hour, nil); len(dup) != 0 {
		t.Fatalf("expected no duplicate candidate while pending, got %+v", dup)
	}

	var withdrawnID string
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0, 0},
		func(string, string) (bool, bool, bool) { return false, false, true },
		func(codexqueue.Candidate) (bool, bool) { return false, true },
		func(string, string) bool { return false },
		func(_, cid string) {
			withdrawnID = cid
			w.MarkWithdrawn("s1", cid, now.Add(3*time.Second))
		},
	)
	if withdrawnID != "cid-1" {
		t.Fatalf("expected cid-1 withdrawn, got %q", withdrawnID)
	}
	got := w.MergeWithdrawn("s1", nil, nil, now.Add(4*time.Second))
	if !reflect.DeepEqual(got, []wireids.ClientMsgID{"cid-1"}) {
		t.Fatalf("MergeWithdrawn = %v, want [cid-1]", got)
	}
}

func TestWithdrawalsSafetyGuards(t *testing.T) {
	var w codexqueue.Withdrawals
	now := time.Now()

	// Consumed (Send-now) items are never flagged withdrawn when removed.
	w.NoteQueued("s1", "/h", "t1", "cid-steer", codexqueue.SourceWire, now)
	w.MarkConsumed("s1", "cid-steer", now.Add(time.Second))
	if cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceWire, true, now.Add(2*time.Second), time.Hour, nil); len(cands) != 0 {
		t.Fatalf("consumed item triggered verify: %+v", cands)
	}

	// Wire-queued item is not triggered by an unrelated SQLite snapshot.
	w.NoteQueued("s1", "/h", "t1", "cid-wire", codexqueue.SourceWire, now)
	if cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now.Add(time.Second), time.Hour, nil); len(cands) != 0 {
		t.Fatalf("wire item must not verify from SQLite snapshot: %+v", cands)
	}
	cands := w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceWire, true, now.Add(2*time.Second), time.Hour, nil)
	if len(cands) != 1 {
		t.Fatalf("expected wire candidate, got %+v", cands)
	}

	// If transcript finds the item, it is never withdrawn.
	called := false
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0},
		func(string, string) (bool, bool, bool) { return true, false, true },
		func(codexqueue.Candidate) (bool, bool) { return false, true },
		nil,
		func(string, string) { called = true },
	)
	if called {
		t.Fatal("item present in transcript must never be marked withdrawn")
	}

	// If queue is unreadable on re-check, do not mark withdrawn.
	w.NoteQueued("s1", "/h", "t1", "cid-unreadable", codexqueue.SourceSQLite, now)
	cands = w.ObserveSnapshot("s1", "/h", "t1", nil, codexqueue.SourceSQLite, true, now.Add(time.Second), time.Hour, nil)
	w.VerifyDeparture(
		cands[0],
		[]time.Duration{0},
		func(string, string) (bool, bool, bool) { return false, false, true },
		func(codexqueue.Candidate) (bool, bool) { return false, false },
		nil,
		func(string, string) { called = true },
	)
	if called {
		t.Fatal("unreadable queue must not mark withdrawn")
	}

	// MergeWithdrawn drops IDs that later matched a transcript line and caps to WithdrawnMax.
	base := now
	echoMap := map[string]time.Time{"matched": base, "old": base.Add(-codexqueue.WithdrawnKeep - time.Second)}
	for i := 0; i < codexqueue.WithdrawnMax+4; i++ {
		id := string(rune('a' + i))
		w.MarkWithdrawn("s2", id, base.Add(time.Duration(i)*time.Second))
	}
	got := w.MergeWithdrawn("s2", echoMap, func(_, cid string) bool { return cid == "matched" }, base.Add(time.Minute))
	if len(got) != codexqueue.WithdrawnMax {
		t.Fatalf("len(MergeWithdrawn) = %d, want %d", len(got), codexqueue.WithdrawnMax)
	}
	for _, id := range got {
		if id == "matched" || id == "old" {
			t.Fatalf("unexpected id %q in %v", id, got)
		}
	}

	// ClearWithdrawn removes a withdrawn verdict once a late rollout line self-repairs it.
	w.MarkWithdrawn("s3", "cid-repair", now)
	if !w.ClearWithdrawn("s3", "cid-repair") {
		t.Fatal("ClearWithdrawn should report true when removing an existing withdrawal")
	}
	if w.ClearWithdrawn("s3", "cid-repair") {
		t.Fatal("ClearWithdrawn should report false when already cleared")
	}
	if got := w.MergeWithdrawn("s3", nil, nil, now.Add(time.Second)); len(got) != 0 {
		t.Fatalf("MergeWithdrawn after ClearWithdrawn = %v, want empty", got)
	}
}

func TestWireCacheBackwardClockAndRefreshSafety(t *testing.T) {
	var q codexqueue.WireCache[string]
	base := time.Unix(1_700_000_000, 0).UTC()
	ttl := 5 * time.Minute

	q.Remember("th1", []string{"first"}, base)
	// Backward wall-clock step must expire Cached and clear stale texts on Append.
	earlier := base.Add(-time.Second)
	if texts, ok := q.Cached("th1", earlier, ttl); ok || len(texts) != 0 {
		t.Fatalf("Cached on backward clock = (%v, %v), want (nil, false)", texts, ok)
	}
	q.Append("th1", "fresh", earlier, ttl)
	if texts, ok := q.Cached("th1", earlier, ttl); !ok || !slices.Equal(texts, []string{"fresh"}) {
		t.Fatalf("Append on backward clock = (%v, %v), want ([fresh], true)", texts, ok)
	}

	// Nil list callback must be a safe no-op and leave no active refresh entry.
	q.Refresh("th-nil", "r1", nil, nil)
	if ch := q.ActiveRefreshDone("th-nil"); ch != nil {
		t.Fatal("nil list callback left an active refresh entry")
	}

	// A panicking list callback must recover, clear refreshing state, and allow subsequent refreshes.
	q.Refresh("th-panic", "r1", func(string, string) ([]string, []string, error) {
		panic("boom")
	}, nil)
	if done := q.ActiveRefreshDone("th-panic"); done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for panicking Refresh to settle")
		}
	}
	var ran atomic.Bool
	shared := []string{"ok-item"}
	committed := make(chan struct{})
	q.Refresh("th-panic", "r2", func(string, string) ([]string, []string, error) {
		ran.Store(true)
		return shared, nil, nil
	}, func(string, []string) {
		close(committed)
	})
	select {
	case <-committed:
	case <-time.After(2 * time.Second):
		t.Fatal("subsequent Refresh after panic never ran")
	}
	if !ran.Load() {
		t.Fatal("expected recovery Refresh to run")
	}
	// Mutating the slice returned by list must not mutate the cached snapshot.
	shared[0] = "mutated"
	if got, ok := q.Cached("th-panic", time.Now(), time.Minute); !ok || !slices.Equal(got, []string{"ok-item"}) {
		t.Fatalf("cached slice aliased caller slice: got (%v, %v), want ([ok-item], true)", got, ok)
	}
}

func TestWithdrawalsBackwardClockAndSortedCandidates(t *testing.T) {
	var w codexqueue.Withdrawals
	base := time.Unix(1_700_000_000, 0).UTC()
	earlier := base.Add(-time.Second)

	// Withdrawn entries and echoWithdrawn timestamps in the future (backward clock step) expire.
	w.MarkWithdrawn("s1", "cid-mem", base)
	echoWithdrawn := map[string]time.Time{"cid-echo": base}
	if got := w.MergeWithdrawn("s1", echoWithdrawn, nil, earlier); len(got) != 0 {
		t.Fatalf("MergeWithdrawn on backward clock = %v, want empty", got)
	}

	// Tracked item aged out on backward clock step (maxTrackAge > 0) is dropped without verify.
	w.NoteQueued("s-track", "/h", "t1", "cid-future", codexqueue.SourceSQLite, base)
	if cands := w.ObserveSnapshot("s-track", "/h", "t1", nil, codexqueue.SourceSQLite, true, earlier, time.Hour, nil); len(cands) != 0 {
		t.Fatalf("ObserveSnapshot on backward clock returned candidates: %+v", cands)
	}

	// Multiple vanished items must be returned in deterministic sorted ClientMsgID order.
	for range 20 {
		var w2 codexqueue.Withdrawals
		ids := []string{"cid-e", "cid-b", "cid-d", "cid-a", "cid-c"}
		for _, id := range ids {
			w2.NoteQueued("s-sort", "/h", "t1", id, codexqueue.SourceSQLite, base)
		}
		cands := w2.ObserveSnapshot("s-sort", "/h", "t1", nil, codexqueue.SourceSQLite, true, base.Add(time.Second), time.Hour, nil)
		gotIDs := make([]string, len(cands))
		for i, c := range cands {
			gotIDs[i] = c.ClientMsgID()
		}
		wantIDs := []string{"cid-a", "cid-b", "cid-c", "cid-d", "cid-e"}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("ObserveSnapshot candidate order = %v, want %v", gotIDs, wantIDs)
		}
	}
}

func TestRapidCodexQueueClockWindowsOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Unix(1_700_000_000, 0).UTC()
		ttlSec := rapid.Int64Range(-10, 3600).Draw(rt, "ttlSec")
		deltaSec := rapid.Int64Range(-3600, 7200).Draw(rt, "deltaSec")
		ttl := time.Duration(ttlSec) * time.Second
		now := base.Add(time.Duration(deltaSec) * time.Second)
		wantFresh := ttlSec >= 0 && deltaSec >= 0 && deltaSec <= ttlSec

		var q codexqueue.WireCache[string]
		q.Remember("t1", []string{"a"}, base)
		texts, ok := q.Cached("t1", now, ttl)
		if ok != wantFresh {
			rt.Fatalf("WireCache.Cached ok=%v want %v (ttl=%d delta=%d)", ok, wantFresh, ttlSec, deltaSec)
		}
		if wantFresh && !slices.Equal(texts, []string{"a"}) {
			rt.Fatalf("WireCache.Cached texts=%v want [a]", texts)
		}

		// Withdrawn retention against WithdrawnKeep.
		wDeltaSec := rapid.Int64Range(-3600, int64(codexqueue.WithdrawnKeep/time.Second)+3600).Draw(rt, "wDeltaSec")
		wNow := base.Add(time.Duration(wDeltaSec) * time.Second)
		wantWithdrawn := wDeltaSec >= 0 && time.Duration(wDeltaSec)*time.Second <= codexqueue.WithdrawnKeep

		var w codexqueue.Withdrawals
		w.MarkWithdrawn("s1", "cid-1", base)
		got := w.MergeWithdrawn("s1", nil, nil, wNow)
		if (len(got) == 1) != wantWithdrawn {
			rt.Fatalf("MergeWithdrawn len=%d wantWithdrawn=%v (wDelta=%d)", len(got), wantWithdrawn, wDeltaSec)
		}
	})
}
