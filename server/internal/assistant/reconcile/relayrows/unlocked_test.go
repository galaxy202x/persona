package relayrows

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"
	"testing"
)

func TestUnlockedOverlappingFailuresPreserveWholeStateRetry(t *testing.T) {
	const conv = "conv-a"
	ctx := t.Context()
	st := newFakeStore()
	base := testMsg{Text: "base"}
	first := testMsg{Text: "first"}
	second := testMsg{Text: "second"}
	external := testMsg{Text: "external"}
	book, live := openReadyBook(t, st, testDoc{Queue: map[string][]testMsg{conv: {base}}})
	persisted := cloneTestDoc(live)
	loaded := true
	var mu sync.Mutex

	entered := make(chan struct{})
	release := make(chan struct{})
	rolledBack := make(chan struct{})
	calls := 0
	st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
		calls++
		if calls == 1 {
			close(entered)
			<-release
		} else {
			// The second rollback must be last, regardless of stripe lock scheduling.
			<-rolledBack
		}
		return true, 0, false, io.ErrUnexpectedEOF
	}
	var firstErr error
	go func() {
		mu.Lock()
		defer mu.Unlock()
		live.Queue[conv] = append(live.Queue[conv], first)
		firstErr = book.Unlocked(ctx, &mu, &live, &persisted, &loaded, conv)
		close(rolledBack)
	}()

	select {
	case <-entered:
	case <-rolledBack:
		t.Fatalf("first write returned before reaching the store: %v", firstErr)
	}
	mu.Lock()
	// Holding mu keeps the first registration alive until the second write joins it.
	close(release)
	live.Queue[conv] = append(live.Queue[conv], second)
	secondErr := book.Unlocked(ctx, &mu, &live, &persisted, &loaded, conv)
	mu.Unlock()
	<-rolledBack
	if calls != 2 || !errors.Is(firstErr, io.ErrUnexpectedEOF) || !errors.Is(secondErr, io.ErrUnexpectedEOF) {
		t.Fatalf("got %d compares and errors (%v, %v), want two transient failures", calls, firstErr, secondErr)
	}
	if got := persisted.Queue[conv]; !slices.Equal(got, []testMsg{base}) {
		t.Errorf("rollback included an unsaved message: %v", got)
	}
	if len(book.flying) != 0 {
		t.Errorf("registrations after both failures: %v", book.flying)
	}

	// Retry the whole document against a row another writer has advanced.
	st.onCompare = nil
	st.putDirect("assistant.relay.conv:"+conv, map[string]any{"queue": []testMsg{base, external}})
	var fresh testDoc
	rev, _, err := book.SettingWithRevision(ctx, "assistant.relay", &fresh)
	if err != nil {
		t.Fatal(err)
	}
	merged := mergeTestDocDelta(persisted, live, fresh)
	if _, saved, err := book.CompareSettingRevision(ctx, "assistant.relay", rev, merged); err != nil || !saved {
		t.Fatalf("whole-state retry: saved=%v err=%v", saved, err)
	}
	var stored testDoc
	if _, _, err := book.SettingWithRevision(ctx, "assistant.relay", &stored); err != nil {
		t.Fatal(err)
	}
	if got, want := stored.Queue[conv], []testMsg{base, external, first, second}; !slices.Equal(got, want) {
		t.Fatalf("stored queue after retry = %v, want %v", got, want)
	}
}

func TestAdmitUnlockedReleasesInFlightOnFollowUpPanic(t *testing.T) {
	const conv = "conv-a"
	st := newFakeStore()
	book, live := openReadyBook(t, st, testDoc{Queue: map[string][]testMsg{conv: {{Text: "base"}}}})
	persisted := cloneTestDoc(live)
	loaded := true
	var mu sync.Mutex

	failure := errors.New("follow-up panic")
	calls := 0
	st.onCompare = func(key string, expected int64, value any) (bool, int64, bool, error) {
		calls++
		if calls == 1 {
			rev, saved, err := st.compare(key, expected, value)
			book.Invalidate()
			return true, rev, saved, err
		}
		mu.Lock()
		defer mu.Unlock()
		if f := book.flying[conv]; f == nil || f.count != 1 {
			t.Fatalf("missing follow-up registration: %+v", f)
		}
		panic(failure)
	}

	mu.Lock()
	defer func() {
		if got := recover(); got != failure {
			t.Errorf("panic = %v, want %v", got, failure)
		}
		if mu.TryLock() {
			t.Error("caller lock was not restored")
		}
		defer mu.Unlock()
		assertStripeReleased(t, book, "assistant.relay"+rowInfix+conv)
		if f := book.flying[conv]; f != nil {
			t.Errorf("follow-up registration leaked: %+v", f)
		}
	}()
	_ = AdmitUnlocked(t.Context(), book, &mu, &live, &persisted, &loaded, conv, true, cloneTestDoc,
		func(cand *testDoc) { cand.Queue[conv] = append(cand.Queue[conv], testMsg{Text: "admitted"}) },
		mergeTestDocDelta, nil, nil)
}

func TestCommitScopedUnlockedPanicReleasesOnlyItsOwnReferences(t *testing.T) {
	const conv = "conv-a"
	st := newFakeStore()
	book, live := openBenchBook(t, st, benchHeadDoc{
		Queue:            map[string][]testMsg{conv: {{Text: "base"}}},
		SupervisePending: map[string]testMsg{"pending": {Text: "pending"}},
	})
	persisted := CloneState(live)
	loaded := true
	var mu sync.Mutex

	// Another writer already owns one reference to each scope.
	row, head := &inFlight{count: 1}, &inFlight{count: 1}
	book.flying = map[string]*inFlight{conv: row}
	book.flyingHead = head
	failure := errors.New("scoped follow-up panic")
	calls := 0
	book.store = &observingStore{fakeStore: st, onMulti: func(map[string]int64, map[string]any) {
		calls++
		if calls == 1 {
			book.Invalidate()
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if row.count != 2 || head.count != 2 {
			t.Fatalf("follow-up did not register both scopes: row=%d head=%d", row.count, head.count)
		}
		panic(failure)
	}}

	mu.Lock()
	defer mu.Unlock()
	defer func() {
		if got := recover(); got != failure {
			t.Fatalf("panic = %v, want %v", got, failure)
		}
		assertStripeReleased(t, book, "assistant.relay"+rowInfix+conv)
		assertStripeReleased(t, book, "assistant.relay")
		if book.flying[conv] != row || row.count != 1 || book.flyingHead != head || head.count != 1 {
			t.Errorf("expected only the original references, got row=%+v head=%+v", book.flying[conv], book.flyingHead)
		}
	}()
	_, _ = CommitScopedUnlocked(t.Context(), book, &mu, &live, &persisted, &loaded, conv, true, true,
		func(cand *benchHeadDoc) bool {
			cand.Queue[conv] = append(cand.Queue[conv], testMsg{Text: "admitted"})
			delete(cand.SupervisePending, "pending")
			return true
		}, mergeBenchDocDelta, nil, nil)
}

func assertStripeReleased(t *testing.T, book *Book, key string) {
	t.Helper()
	stripe := book.lockFor(key)
	if !stripe.TryLock() {
		t.Fatalf("stripe for %q still locked after panic", key)
	}
	stripe.Unlock()
}

// Run another writer synchronously in a precise gap between releasing the state
// lock and taking the stripe, or between dropping the stripe and rolling back.
type interleavedLocker struct {
	*sync.Mutex
	afterUnlock func()
	beforeLock  func()
}

func (m *interleavedLocker) Unlock() {
	m.Mutex.Unlock()
	if run := m.afterUnlock; run != nil {
		m.afterUnlock = nil
		run()
	}
}

func (m *interleavedLocker) Lock() {
	if run := m.beforeLock; run != nil {
		m.beforeLock = nil
		run()
	}
	m.Mutex.Lock()
}

func TestUnlockedRollbackFollowsOverlappingCommits(t *testing.T) {
	const a, b = "conv-a", "conv-b"
	for _, tc := range []struct {
		name                      string
		failFirst, triple, scoped bool
	}{
		{name: "success then failure"},
		{name: "failure then success", failFirst: true},
		{name: "two delayed rollbacks across conversations", failFirst: true, triple: true},
		{name: "failure then scoped commit", failFirst: true, scoped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := newFakeStore()
			book, live := openReadyBook(t, st, testDoc{Queue: map[string][]testMsg{
				a: {{Text: "base"}}, b: {{Text: "other"}},
			}})
			persisted := cloneTestDoc(live)
			loaded := true
			var mu sync.Mutex
			outer := &interleavedLocker{Mutex: &mu}
			live.Queue[a] = append(live.Queue[a], testMsg{Text: "first"})
			var committed testDoc
			save := func() {
				mu.Lock()
				defer mu.Unlock()
				want := 1
				if tc.triple {
					want++
				}
				if book.flying[a].count != want || book.flying[b].count != want {
					t.Fatalf("expected %d pending writers per conversation", want)
				}
				if tc.scoped {
					ok, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, a, false, true,
						func(cand *testDoc) bool {
							cand.Queue[a] = append(cand.Queue[a], testMsg{Text: "scoped"})
							return true
						}, mergeTestDocDelta, nil, nil)
					if !ok || err != nil {
						t.Fatalf("scoped commit: saved=%v err=%v", ok, err)
					}
				} else {
					live.Queue[a] = append(live.Queue[a], testMsg{Text: "second"})
					live.Queue[b] = append(live.Queue[b], testMsg{Text: "independent"})
					if err := book.Unlocked(ctx, &mu, &live, &persisted, &loaded, a, b); err != nil {
						t.Fatal(err)
					}
				}
				committed = cloneTestDoc(live)
				live.Queue[a] = append(live.Queue[a], testMsg{Text: "pending"})
			}
			saveThenFail := func() {
				save()
				st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
					return true, 0, false, io.ErrUnexpectedEOF
				}
			}
			if !tc.failFirst {
				outer.afterUnlock = saveThenFail
			} else {
				beforeRollback := save
				if tc.triple {
					beforeRollback = func() {
						mu.Lock()
						defer mu.Unlock()
						inner := &interleavedLocker{Mutex: &mu, afterUnlock: saveThenFail}
						if err := book.Unlocked(ctx, inner, &live, &persisted, &loaded, a, b); !errors.Is(err, io.ErrUnexpectedEOF) {
							t.Fatalf("middle write: %v", err)
						}
					}
				}
				st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
					st.onCompare = nil
					outer.beforeLock = beforeRollback
					return true, 0, false, io.ErrUnexpectedEOF
				}
			}

			mu.Lock()
			err := book.Unlocked(ctx, outer, &live, &persisted, &loaded, a, b)
			mu.Unlock()
			if !errors.Is(err, io.ErrUnexpectedEOF) || len(book.flying) != 0 {
				t.Fatalf("write error=%v registrations=%v", err, book.flying)
			}
			var stored testDoc
			if _, _, err := book.SettingWithRevision(ctx, "assistant.relay", &stored); err != nil {
				t.Fatal(err)
			}
			for _, conv := range []string{a, b} {
				want := committed.Queue[conv]
				if !slices.Equal(stored.Queue[conv], want) || !slices.Equal(persisted.Queue[conv], want) {
					t.Errorf("%s: stored=%v persisted=%v want=%v", conv, stored.Queue[conv], persisted.Queue[conv], want)
				}
			}
		})
	}
}

func TestUnlockedCommitBeforeFailedSnapshotRefresh(t *testing.T) {
	const conv = "conv-a"
	st := newFakeStore()
	book, live := openReadyBook(t, st, testDoc{Queue: map[string][]testMsg{conv: {{Text: "base"}}}})
	persisted := cloneTestDoc(live)
	var mu sync.Mutex
	live.Queue[conv] = append(live.Queue[conv], testMsg{Text: "committed"})
	want := slices.Clone(live.Queue[conv])
	calls := 0
	st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
		calls++
		if calls == 1 {
			mu.Lock()
			live.Queue[conv] = append(live.Queue[conv], testMsg{Text: "unsaved"})
			mu.Unlock()
			return false, 0, false, nil
		}
		return true, 0, false, io.ErrUnexpectedEOF
	}
	mu.Lock()
	err := book.Unlocked(t.Context(), &mu, &live, &persisted, nil, conv)
	mu.Unlock()
	if calls != 2 || !errors.Is(err, io.ErrUnexpectedEOF) || len(book.flying) != 0 || !slices.Equal(persisted.Queue[conv], want) {
		t.Fatalf("compares=%d err=%v registrations=%v persisted=%v want=%v", calls, err, book.flying, persisted.Queue[conv], want)
	}
}

func TestCommitScopedUnlockedOverlappingFollowUpFailurePreservesWholeRetry(t *testing.T) {
	const conv, head = "conv-a", "assistant.relay"
	ctx := t.Context()
	st := newFakeStore()
	base := testMsg{Text: "base"}
	first := testMsg{Text: "first"}
	second := testMsg{Text: "second"}
	external := testMsg{Text: "external"}
	initial := benchHeadDoc{
		Queue:            map[string][]testMsg{conv: {base}},
		SupervisePending: map[string]testMsg{"remove": {Text: "remove"}},
	}
	book, live := openBenchBook(t, st, initial)
	persisted := CloneState(live)
	loaded := true
	var mu sync.Mutex
	outer := &interleavedLocker{Mutex: &mu}
	// The row is staged by Unlocked. Model a matching outstanding head reference.
	book.flyingHead = &inFlight{count: 1, before: mustHeadJSON(t, &persisted, nil)}
	live.SupervisePending["keep"] = testMsg{Text: "keep"}
	persisted.SupervisePending["keep"] = live.SupervisePending["keep"]
	live.Queue[conv] = append(live.Queue[conv], first)

	calls := 0
	book.store = &observingStore{fakeStore: st, onMultiHook: func(expected map[string]int64, values map[string]any) (bool, map[string]int64, bool, error) {
		calls++
		if calls == 1 {
			revs, saved, err := st.CompareSettingsRevisions(ctx, expected, values)
			// An independent save replaces both rows before the scoped writer returns.
			st.putDirect(head+rowInfix+conv, map[string]any{"queue": []testMsg{base, external}})
			st.putDirect(head, map[string]any{"supervise_pending": initial.SupervisePending})
			book.Invalidate()
			return true, revs, saved, err
		}
		return true, nil, false, io.ErrUnexpectedEOF
	}}
	st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
		st.onCompare = nil
		outer.beforeLock = func() {
			mu.Lock()
			defer mu.Unlock()
			var retryErr error
			ok, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, conv, true, true,
				func(cand *benchHeadDoc) bool {
					cand.Queue[conv] = append(cand.Queue[conv], second)
					delete(cand.SupervisePending, "remove")
					return true
				}, mergeBenchDocDelta, nil, func(err error) { retryErr = err })
			if !ok || err != nil || !errors.Is(retryErr, io.ErrUnexpectedEOF) {
				t.Fatalf("scoped saved=%v err=%v retry=%v", ok, err, retryErr)
			}
			if book.flying[conv].count != 1 || book.flyingHead.count != 1 {
				t.Fatal("follow-up did not leave the original references intact")
			}
			book.flyingHead = nil
		}
		return true, 0, false, io.ErrUnexpectedEOF
	}
	mu.Lock()
	err := book.Unlocked(ctx, outer, &live, &persisted, &loaded, conv)
	mu.Unlock()
	if !errors.Is(err, io.ErrUnexpectedEOF) || calls != 2 || len(book.flying) != 0 || book.flyingHead != nil {
		t.Fatalf("row error=%v scoped compares=%d registrations=%v head=%v", err, calls, book.flying, book.flyingHead)
	}
	if !slices.Equal(persisted.Queue[conv], initial.Queue[conv]) || !maps.Equal(persisted.SupervisePending, initial.SupervisePending) {
		t.Errorf("follow-up rollback included staged changes: %+v", persisted)
	}

	var fresh, stored benchHeadDoc
	rev, _, err := book.SettingWithRevision(ctx, head, &fresh)
	if err != nil {
		t.Fatal(err)
	}
	merged := mergeBenchDocDelta(persisted, live, fresh)
	book.store = st
	if _, saved, err := book.CompareSettingRevision(ctx, head, rev, merged); err != nil || !saved {
		t.Fatalf("whole retry: saved=%v err=%v", saved, err)
	}
	if _, _, err := book.SettingWithRevision(ctx, head, &stored); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stored.Queue[conv], []testMsg{base, external, first, second}) || !maps.Equal(stored.SupervisePending, map[string]testMsg{"keep": {Text: "keep"}}) {
		t.Fatalf("stored after retry: %+v", stored)
	}
}

func TestUnlockedRollbackSkipsOnlyRowWithNewerUntrackedCommit(t *testing.T) {
	const a, b = "conv-a", "conv-b"
	ctx := t.Context()
	st := newFakeStore()
	book, live := openReadyBook(t, st, testDoc{Queue: map[string][]testMsg{
		a: {{Text: "base"}}, b: {{Text: "other"}},
	}})
	persisted := cloneTestDoc(live)
	live.Queue[a] = append(live.Queue[a], testMsg{Text: "unsaved"})
	live.Queue[b] = append(live.Queue[b], testMsg{Text: "independent"})
	var mu sync.Mutex
	outer := &interleavedLocker{Mutex: &mu}
	st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
		st.onCompare = nil
		outer.beforeLock = func() {
			// A plain Flush has no caller lock or callback to update the shared snapshot.
			if err := book.Flush(ctx, b, func() (json.RawMessage, bool) {
				mu.Lock()
				defer mu.Unlock()
				CopyConversation(&persisted, &live, b)
				raw, err := section(&live, b)
				return raw, err == nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		return true, 0, false, io.ErrUnexpectedEOF
	}
	mu.Lock()
	err := book.Unlocked(ctx, outer, &live, &persisted, nil, a, b)
	mu.Unlock()
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(book.flying) != 0 || !slices.Equal(persisted.Queue[a], []testMsg{{Text: "base"}}) || !slices.Equal(persisted.Queue[b], live.Queue[b]) {
		t.Fatalf("error=%v registrations=%v persisted=%v", err, book.flying, persisted.Queue)
	}
}

func TestCommitScopedUnlockedInvalidatedCommitAllowsLaterRollback(t *testing.T) {
	testStaleCommitRollback(t, true)
}

func TestFlushLockedWholeSaveAllowsLaterRollback(t *testing.T) {
	testStaleCommitRollback(t, false)
}

func testStaleCommitRollback(t *testing.T, scoped bool) {
	t.Helper()
	const conv, head = "conv-a", "assistant.relay"
	ctx := t.Context()
	st := newFakeStore()
	base, pending := testMsg{Text: "base"}, testMsg{Text: "pending"}
	book, live := openReadyBook(t, st, testDoc{Queue: map[string][]testMsg{conv: {base}}})
	persisted := cloneTestDoc(live)
	loaded := true
	var mu sync.Mutex
	outer := &interleavedLocker{Mutex: &mu}
	// Keep the first registration alive across the stale compare and a later
	// failed write that starts after the whole-state generation has changed.
	live.Queue[conv] = append(live.Queue[conv], pending)
	want := slices.Clone(live.Queue[conv])
	afterFailure := func() {
		st.onCompare = func(key string, expected int64, value any) (bool, int64, bool, error) {
			rev, saved, err := st.compare(key, expected, value)
			if err != nil || !saved {
				t.Fatalf("initial compare saved=%v err=%v", saved, err)
			}
			mu.Lock()
			defer mu.Unlock()
			persisted.Queue[conv] = []testMsg{base}
			raw, err := section(&persisted, conv)
			if err != nil {
				t.Fatal(err)
			}
			replacement := st.putDirect(key, raw)
			if scoped {
				book.Invalidate()
			} else {
				book.applied(nil, map[string]int64{key: replacement}, map[string]any{key: raw})
				book.SyncInFlight(&persisted)
			}
			st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
				return true, 0, false, io.ErrUnexpectedEOF
			}
			return true, rev, true, nil
		}
		if scoped {
			mu.Lock()
			want = append(want, testMsg{Text: "scoped"})
			var followErr error
			ok, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, conv, false, true,
				func(cand *testDoc) bool {
					cand.Queue[conv] = append(cand.Queue[conv], testMsg{Text: "scoped"})
					return true
				}, mergeTestDocDelta, nil, func(err error) { followErr = err })
			mu.Unlock()
			if !ok || err != nil || !errors.Is(followErr, io.ErrUnexpectedEOF) {
				t.Fatalf("saved=%v err=%v follow-up=%v", ok, err, followErr)
			}
		} else {
			err := book.Flush(ctx, conv, func() (json.RawMessage, bool) {
				raw, err := section(&live, conv)
				return raw, err == nil
			})
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("flush error=%v", err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		err := book.Unlocked(ctx, &mu, &live, &persisted, &loaded, conv)
		if !errors.Is(err, io.ErrUnexpectedEOF) || !slices.Equal(persisted.Queue[conv], []testMsg{base}) {
			t.Fatalf("later rollback error=%v persisted=%v", err, persisted.Queue)
		}
	}
	st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
		outer.beforeLock = afterFailure
		return true, 0, false, io.ErrUnexpectedEOF
	}
	mu.Lock()
	err := book.Unlocked(ctx, outer, &live, &persisted, &loaded, conv)
	mu.Unlock()
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(book.flying) != 0 {
		t.Fatalf("outer error=%v registrations=%v", err, book.flying)
	}
	st.onCompare = nil
	var fresh, stored testDoc
	rev, _, err := book.SettingWithRevision(ctx, head, &fresh)
	if err != nil {
		t.Fatal(err)
	}
	if _, saved, err := book.CompareSettingRevision(ctx, head, rev, mergeTestDocDelta(persisted, live, fresh)); err != nil || !saved {
		t.Fatalf("whole retry saved=%v err=%v", saved, err)
	}
	if _, _, err := book.SettingWithRevision(ctx, head, &stored); err != nil || !slices.Equal(stored.Queue[conv], want) {
		t.Fatalf("stored=%v err=%v", stored.Queue, err)
	}
}

func TestCommitScopedUnlockedConflictRefreshesActiveBaselines(t *testing.T) {
	const conv, head = "conv-a", "assistant.relay"
	ctx := t.Context()
	st := newFakeStore()
	base, local, remote := testMsg{Text: "base"}, testMsg{Text: "local"}, testMsg{Text: "remote"}
	book, live := openBenchBook(t, st, benchHeadDoc{
		Queue:            map[string][]testMsg{conv: {base}},
		SupervisePending: map[string]testMsg{"base": base},
	})
	persisted := CloneState(live)
	book.flyingHead = &inFlight{count: 1, before: mustHeadJSON(t, &persisted, nil)}
	live.SupervisePending["local"] = local
	persisted.SupervisePending["local"] = local
	live.Queue[conv] = append(live.Queue[conv], local)
	loaded := true
	var mu sync.Mutex
	outer := &interleavedLocker{Mutex: &mu}
	st.onCompare = func(string, int64, any) (bool, int64, bool, error) {
		outer.beforeLock = func() {
			mu.Lock()
			defer mu.Unlock()
			st.putDirect(head+rowInfix+conv, map[string]any{"queue": []testMsg{base, remote}})
			st.putDirect(head, map[string]any{"supervise_pending": map[string]testMsg{"remote": remote}})
			attempts := 0
			ok, err := CommitScopedUnlocked(ctx, book, &mu, &live, &persisted, &loaded, conv, true, true,
				func(cand *benchHeadDoc) bool {
					attempts++
					// Stop after the reread so a successful retry cannot mask a stale baseline.
					delete(cand.SupervisePending, "base")
					return attempts == 1
				}, mergeBenchDocDelta, nil, nil)
			if ok || err != nil || attempts != 2 {
				t.Fatalf("saved=%v err=%v attempts=%d", ok, err, attempts)
			}
			var baseline benchHeadDoc
			if err := applyFlightBaseline(&baseline, conv, book.flying[conv], book.flyingHead, true, nil); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(baseline.Queue[conv], []testMsg{base, remote}) || !maps.Equal(baseline.SupervisePending, map[string]testMsg{"remote": remote}) {
				t.Fatalf("reread baseline=%+v", baseline)
			}
			book.flyingHead = nil
		}
		return true, 0, false, io.ErrUnexpectedEOF
	}
	mu.Lock()
	err := book.Unlocked(ctx, outer, &live, &persisted, &loaded, conv)
	mu.Unlock()
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(book.flying) != 0 || !slices.Equal(persisted.Queue[conv], []testMsg{base, remote}) || !maps.Equal(persisted.SupervisePending, map[string]testMsg{"remote": remote}) {
		t.Fatalf("rollback err=%v persisted=%+v registrations=%v", err, persisted, book.flying)
	}
	if !slices.Equal(live.Queue[conv], []testMsg{base, remote, local}) || !maps.Equal(live.SupervisePending, map[string]testMsg{"remote": remote, "local": local}) {
		t.Fatalf("merged live state=%+v", live)
	}
}
