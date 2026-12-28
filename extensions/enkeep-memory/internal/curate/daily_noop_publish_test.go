package curate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type failingAfterUsageModel struct {
	err error
}

func (m *failingAfterUsageModel) Complete(_ context.Context, _ model.Request) (model.Response, error) {
	return model.Response{}, m.err
}

type failingDaySource struct {
	kbsrc.Source
	onDay func()
	err   error
}

func (f *failingDaySource) Day(_ context.Context, _, _ string) (wire.KBDayResult, error) {
	if f.onDay != nil {
		f.onDay()
	}
	return wire.KBDayResult{}, f.err
}

func openServeSplitCurator(t *testing.T, dir string, seed map[string]*entry.Entry) *Curator {
	t.Helper()
	c := openCkptCurator(t, dir, newCkptStepModel(ckptClock()), ckptClock(), true)
	c.Live = &Live{}
	c.St.Lock()
	for id, e := range seed {
		c.St.S.Entries[id] = e
	}
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatalf("Save seed: %v", err)
	}
	if _, err := c.St.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		c.St.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	c.St.Unlock()
	_ = c.St.Close()

	serveSt, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions serve: %v", err)
	}
	t.Cleanup(func() { _ = serveSt.Close() })
	c.St = serveSt
	c.St.Lock()
	c.Publish()
	c.St.Unlock()
	return c
}

// TestRunDailyFailureZeroWritesEmitsZeroPublishAndSnapshotMatchesDisk proves that
// when a daily pass aborts before commit with zero durable writes (no pause, no
// usage note), rollback emits 0 Publish() calls, preserves unchanged split
// sidecar handles and warm readCache entries, and keeps historical lazy evidence
// readable on the pre-rollback live snapshot without error.
func TestRunDailyFailureZeroWritesEmitsZeroPublishAndSnapshotMatchesDisk(t *testing.T) {
	dir := t.TempDir()
	c := openServeSplitCurator(t, dir, map[string]*entry.Entry{
		"e-lazy-warm": {
			ID: "e-lazy-warm", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Use staged checks before releasing orchard builds", Count: 3, First: "2026-12-01", Last: "2026-12-05",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/meadow-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "check early"},
				{Source: entry.SrcChat, Ref: "chats/meadow-2", Day: "2026-12-05", Who: entry.WhoSelf, Role: "user", Quote: "check twice"},
			},
			MemberSummary: &entry.MemberSummary{Resolved: 2, AllTagged: true},
		},
		"e-lazy-cold": {
			ID: "e-lazy-cold", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Archive seasonal checklists after verification", Count: 3, First: "2026-11-10", Last: "2026-12-05",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/meadow-hist", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user", Quote: "historical quote"},
				{Source: entry.SrcChat, Ref: "chats/meadow-cur", Day: "2026-12-05", Who: entry.WhoSelf, Role: "user", Quote: "current quote"},
			},
			MemberSummary: &entry.MemberSummary{Resolved: 2, AllTagged: false},
		},
	})

	snapBefore := c.Live.Snapshot()
	if snapBefore == nil || snapBefore.State == nil {
		t.Fatal("live snapshot is nil before daily pass")
	}
	// Pre-warm readCache for e-lazy-warm only; leave e-lazy-cold uncached so
	// reading it after rollback exercises a live disk lookup on the old snapshot.
	if ev := snapBefore.State.EntryEvidence(snapBefore.State.Entries["e-lazy-warm"]); len(ev) != 2 {
		t.Fatalf("pre-warm e-lazy-warm evidence len = %d, want 2", len(ev))
	}

	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	reloadsBefore := c.St.TxnReloads()
	c.Src = &failingDaySource{Source: c.Src, err: context.DeadlineExceeded}
	_, err := c.RunDaily(context.Background(), ckptDay, false)
	if err == nil {
		t.Fatal("expected RunDaily to fail on KB read timeout")
	}
	if c.St.TxnReloads() <= reloadsBefore {
		t.Fatalf("expected poisoned daily transaction to trigger ReloadFromDiskLocked (reloads %d -> %d)", reloadsBefore, c.St.TxnReloads())
	}
	if c.St.LastReloadSwappedSplit() {
		t.Fatal("expected unchanged split sidecar handles to be preserved across ReloadFromDiskLocked")
	}
	if got := publishCalls.Load(); got != 0 {
		t.Fatalf("Publish() calls on zero-write daily failure = %d, want 0", got)
	}

	snap := c.Live.Snapshot()
	if snap != snapBefore {
		t.Fatal("expected live snapshot pointer to stay unchanged when zero writes occurred")
	}
	// 1. Pre-warmed entry must hit the preserved readCache with 0 extra disk reads
	//    (closing the old split sidecar would have cleared the readCache domain).
	evReads0 := snap.State.EvidenceDiskReads()
	if ev := snap.State.EntryEvidence(snap.State.Entries["e-lazy-warm"]); len(ev) != 2 {
		t.Fatalf("post-rollback e-lazy-warm evidence len = %d, want 2", len(ev))
	}
	if delta := snap.State.EvidenceDiskReads() - evReads0; delta != 0 {
		t.Fatalf("expected preserved readCache hit for e-lazy-warm after rollback, got %d extra disk reads", delta)
	}
	// 2. Never-cached historical entry must read full dehydrated evidence cleanly from disk on the old snapshot.
	coldEv := snap.State.EntryEvidence(snap.State.Entries["e-lazy-cold"])
	if len(coldEv) != 2 || coldEv[0].Ref != "chats/meadow-hist" || coldEv[0].Day != "2026-11-10" || coldEv[0].QuoteRef == "" {
		t.Fatalf("old snapshot historical evidence mismatch: %+v", coldEv)
	}

	// 3. Verify live snapshot equals reloaded disk state across all entries.
	c.St.Lock()
	defer c.St.Unlock()
	if len(snap.State.Entries) != len(c.St.S.Entries) {
		t.Fatalf("live entries=%d != disk entries=%d", len(snap.State.Entries), len(c.St.S.Entries))
	}
	for id, diskE := range c.St.S.Entries {
		liveE := snap.State.Entries[id]
		if liveE == nil {
			t.Fatalf("entry %s missing from live snapshot", id)
		}
		lb, _ := json.Marshal(snap.State.EntryEvidence(liveE))
		db, _ := json.Marshal(c.St.S.EntryEvidence(diskE))
		if string(lb) != string(db) {
			t.Fatalf("entry %s evidence mismatch: live=%s disk=%s", id, lb, db)
		}
		if id == "e-lazy-warm" {
			ms := snap.State.MemberSummaryOf(liveE)
			if ms == nil || ms.Resolved != 2 || !ms.AllTagged {
				t.Fatalf("expected lazy MemberSummary read on live snapshot to succeed, got %+v", ms)
			}
		}
	}
}

// TestRunDailyFailureAfterCommitStartedEmitsPublish verifies that once Stage 5
// commit has started (CommitTxn / state or cold writes), a subsequent failure
// always emits Publish() during rollback even when pause == nil, noted == 0,
// and LastReloadSwappedSplit() == false.
func TestRunDailyFailureAfterCommitStartedEmitsPublish(t *testing.T) {
	dir := t.TempDir()
	c := openCkptCurator(t, dir, &failingAfterUsageModel{err: errors.New("unexpected model call")}, ckptClock(), false)
	c.Live = &Live{}
	c.St.Lock()
	c.St.S.Entries["e-commit-fail"] = &entry.Entry{
		ID: "e-commit-fail", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
		Text: "Keep nightly verification deterministic", Count: 3, First: "2026-12-01", Last: "2026-12-05",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/c-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "verify nightly"},
		},
	}
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatalf("Save seed: %v", err)
	}
	c.Publish()
	c.St.Unlock()
	// Use an empty day source and failing model so noted == 0 and pause == nil,
	// then fail right inside Stage 5 Save after commitStarted is set.
	c.Src = &failingDaySource{Source: c.Src, err: nil}
	c.St.BeforeStateWriteHook = func() error {
		return errors.New("injected Stage 5 state write failure after commit started")
	}

	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	_, err := c.RunDaily(context.Background(), ckptDay, false)
	if err == nil || !strings.Contains(err.Error(), "injected Stage 5") {
		t.Fatalf("expected injected Stage 5 error from RunDaily, got %v", err)
	}
	if c.St.LastReloadSwappedSplit() {
		t.Fatal("expected non-split store to have LastReloadSwappedSplit() == false so commitStarted is tested in isolation")
	}
	if got := c.St.LastReloadReplayedHistory(); got != 0 {
		t.Fatalf("expected LastReloadReplayedHistory() == 0, got %d", got)
	}
	if got := publishCalls.Load(); got < 1 {
		t.Fatalf("Publish() calls after commit-started failure = %d, want >= 1", got)
	}
}

// TestRunDailyFailureInCommitTxnEmitsPublish verifies that when CommitTxn()
// itself fails (e.g., staged items-v3.txn.json promotion fails before stage1 /
// Save runs), RunDaily still treats commit as started and emits Publish()
// during rollback even when pause == nil, noted == 0, and split is unused.
func TestRunDailyFailureInCommitTxnEmitsPublish(t *testing.T) {
	dir := t.TempDir()
	c := openCkptCurator(t, dir, &failingAfterUsageModel{err: errors.New("unexpected model call")}, ckptClock(), false)
	c.Live = &Live{}
	c.St.Lock()
	c.St.S.Entries["e-commit-txn-fail"] = &entry.Entry{
		ID: "e-commit-txn-fail", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
		Text: "CommitTxn failure still publishes rollback snapshot", Count: 3, First: "2026-12-01", Last: "2026-12-05",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/c-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "commit txn check"},
		},
	}
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatalf("Save seed: %v", err)
	}
	// Seed items-v3.json so AcquireItems()/release stages items-v3.txn.json during the daily transaction.
	if err := os.WriteFile(filepath.Join(dir, store.ItemsSidecarFile), []byte("{}\n"), 0o600); err != nil {
		c.St.Unlock()
		t.Fatalf("write items sidecar: %v", err)
	}
	c.Publish()
	c.St.Unlock()

	c.Src = &failingDaySource{Source: c.Src, err: nil}
	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	var preCommitErr error
	hooks := DailyCommitHooks{
		PreCommit: func(string, *store.Run) {
			rel, err := c.St.AcquireItems()
			if err != nil {
				preCommitErr = err
				return
			}
			rel()
			// Remove staged items-v3.txn.json so CommitTxn()'s os.Rename fails directly.
			if err := os.Remove(filepath.Join(dir, "items-v3.txn.json")); err != nil {
				preCommitErr = err
			}
		},
	}

	_, err := c.RunDaily(WithDailyCommitHooks(context.Background(), hooks), ckptDay, false)
	if preCommitErr != nil {
		t.Fatalf("PreCommit setup failed: %v", preCommitErr)
	}
	if err == nil || !strings.Contains(err.Error(), "promote staged items") {
		t.Fatalf("expected CommitTxn promote-staged-items error from RunDaily, got %v", err)
	}
	if c.St.LastReloadSwappedSplit() {
		t.Fatal("expected non-split store to have LastReloadSwappedSplit() == false so commitStarted is tested in isolation")
	}
	if got := c.St.LastReloadReplayedHistory(); got != 0 {
		t.Fatalf("expected LastReloadReplayedHistory() == 0, got %d", got)
	}
	if got := publishCalls.Load(); got < 1 {
		t.Fatalf("Publish() calls after CommitTxn() failure = %d, want >= 1", got)
	}
}

// TestRunDailyFailurePreservesConcurrentLiveDeltaMarkWrong verifies that when a
// user marks an entry wrong via LiveDelta while a daily pass is in flight and
// the pass then fails before commit (0 Publish), the mark_wrong withdrawal
// stays in effect and is immediately readable on the effective state.
func TestRunDailyFailurePreservesConcurrentLiveDeltaMarkWrong(t *testing.T) {
	dir := t.TempDir()
	c := openServeSplitCurator(t, dir, map[string]*entry.Entry{
		"e-live-mark": {
			ID: "e-live-mark", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Rule to mark wrong during daily pass", Count: 3, First: "2026-12-01", Last: "2026-12-05",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "wrong rule"},
				{Source: entry.SrcChat, Ref: "chats/c-2", Day: "2026-12-05", Who: entry.WhoSelf, Role: "user", Quote: "second sighting"},
			},
		},
	})

	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	var markErr error
	c.Src = &failingDaySource{
		Source: c.Src,
		onDay: func() {
			// Concurrent user mark_wrong while daily pass holds runMu and txnActive.
			_, markErr = c.MarkWrongLiveDelta([]string{"e-live-mark"}, "user", "marked wrong mid-daily")
		},
		err: context.DeadlineExceeded,
	}
	_, err := c.RunDaily(context.Background(), ckptDay, false)
	if err == nil {
		t.Fatal("expected RunDaily to fail on KB read timeout")
	}
	if markErr != nil {
		t.Fatalf("MarkWrongLiveDelta failed during daily pass: %v", markErr)
	}
	if got := publishCalls.Load(); got != 0 {
		t.Fatalf("Publish() calls on pre-commit daily failure = %d, want 0", got)
	}

	// EffectiveState over Live.Snapshot() must immediately reflect the user's mark_wrong.
	eff, _, _ := c.EffectiveState(c.Live.Snapshot().State)
	if got := eff.Entries["e-live-mark"]; got == nil || got.Live() {
		t.Fatalf("expected e-live-mark to be non-live (marked wrong) immediately after rollback, got %+v", got)
	}

	// Draining LiveDelta persists the withdrawal cleanly into the main store.
	if _, err := c.TryDrainLiveDelta(); err != nil {
		t.Fatalf("TryDrainLiveDelta: %v", err)
	}
	c.St.Lock()
	persisted := c.St.S.Entries["e-live-mark"]
	c.St.Unlock()
	if persisted == nil || persisted.Live() {
		t.Fatalf("expected persisted e-live-mark to be non-live after drain, got %+v", persisted)
	}
}

// TestRunDailyFailureSwappedSplitEmitsPublish verifies that if ReloadFromDiskLocked
// replaces the split sidecar handles during rollback (e.g. disk split manifest
// advanced), RunDaily always emits Publish() so readers never hold closed handles.
func TestRunDailyFailureSwappedSplitEmitsPublish(t *testing.T) {
	dir := t.TempDir()
	c := openServeSplitCurator(t, dir, map[string]*entry.Entry{
		"e-swap-1": {
			ID: "e-swap-1", Facet: entry.Work, Grain: entry.Class, Status: entry.Stable,
			Text: "Track split manifest transitions safely", Count: 2, First: "2026-12-01", Last: "2026-12-05",
			Evidence: []entry.Evidence{
				{Source: entry.SrcChat, Ref: "chats/c-1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "split check"},
				{Source: entry.SrcChat, Ref: "chats/c-2", Day: "2026-12-05", Who: entry.WhoSelf, Role: "user", Quote: "split check 2"},
			},
		},
	})

	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	// Simulate an external split manifest advance on disk while daily is in flight.
	var extErr error
	c.Src = &failingDaySource{
		Source: c.Src,
		onDay: func() {
			extSt, err := store.Open(dir)
			if err != nil {
				extErr = err
				return
			}
			extSt.Lock()
			extSt.S.Entries["e-swap-1"].Text = "Updated split manifest text"
			extErr = extSt.Save()
			extSt.Unlock()
			_ = extSt.Close()
		},
		err: context.DeadlineExceeded,
	}

	_, err := c.RunDaily(context.Background(), ckptDay, false)
	if err == nil {
		t.Fatal("expected RunDaily to fail on KB read timeout")
	}
	if extErr != nil {
		t.Fatalf("external split save: %v", extErr)
	}
	if !c.St.LastReloadSwappedSplit() {
		t.Fatal("expected ReloadFromDiskLocked to report LastReloadSwappedSplit() == true")
	}
	if got := publishCalls.Load(); got < 1 {
		t.Fatalf("Publish() calls after swapped-split rollback = %d, want >= 1", got)
	}
	if got := c.Live.Snapshot().State.Entries["e-swap-1"].Text; got != "Updated split manifest text" {
		t.Fatalf("expected live snapshot to reflect reloaded split state, got %q", got)
	}
}

// TestRunDailyFailureWithQuotaPauseEmitsSinglePublish verifies that when a daily
// pass fails with a quota pause (writing pause state to disk), it publishes
// once (never twice).
func TestRunDailyFailureWithQuotaPauseEmitsSinglePublish(t *testing.T) {
	dir := t.TempDir()
	c := openCkptCurator(t, dir, newCkptStepModel(ckptClock()), ckptClock(), true)
	c.Live = &Live{}
	c.St.Lock()
	c.Publish()
	c.St.Unlock()

	var publishCalls atomic.Int32
	c.OnPublish = func(*store.State) { publishCalls.Add(1) }

	c.Model = &failingAfterUsageModel{err: &model.RateLimitError{
		StatusCode: 429,
		Message:    "synthetic quota exceeded",
	}}
	_, err := c.RunDaily(context.Background(), ckptDay, false)
	if err == nil || (!strings.Contains(err.Error(), "rate") && !strings.Contains(err.Error(), "quota")) {
		t.Fatalf("expected rate-limit error from RunDaily, got %v", err)
	}
	if got := publishCalls.Load(); got != 1 {
		t.Fatalf("Publish() calls on quota-paused daily failure = %d, want 1", got)
	}
}
