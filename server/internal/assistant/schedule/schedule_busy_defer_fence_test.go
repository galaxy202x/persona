package schedule

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type failOnceDelayedWaitsStore struct {
	platform.Store
	mu       sync.Mutex
	failNext int
	reads    int
	second   chan struct{}
}

func (s *failOnceDelayedWaitsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == DelayedWaitsKey {
		s.mu.Lock()
		s.reads++
		n := s.reads
		if s.failNext > 0 {
			s.failNext--
			s.mu.Unlock()
			return false, errors.New("transient delayed_waits read failure")
		}
		ch := s.second
		if n >= 2 && ch != nil {
			s.second = nil
		}
		s.mu.Unlock()
		ok, err := s.Store.Setting(ctx, key, out)
		if n >= 2 && ch != nil {
			close(ch)
		}
		return ok, err
	}
	return s.Store.Setting(ctx, key, out)
}

func TestSettleBusyBudgetExhaustedFencedOrRecoveredClaimDoesNotDuplicate(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	started := now.Add(-31 * time.Minute)
	newWait := func(id, token string, task Task, unknown bool) DelayedWait {
		return DelayedWait{
			ID:      id,
			Kind:    DelayedScheduledDispatch,
			Claim:   token,
			Unknown: unknown,
			At:      now.Add(time.Hour),
			Dispatch: &ScheduledRunDispatch{
				TaskID:       task.ID,
				Kind:         task.Kind(),
				Repeat:       task.Repeat,
				Title:        task.Title,
				Due:          started.Add(-time.Minute),
				StartedAt:    started,
				MachineID:    "mac",
				SessionID:    "chat-1",
				BusySince:    started,
				BusyAttempts: 3,
			},
		}
	}

	t.Run("one_off_fenced_unknown_aborts_without_run_or_push", func(t *testing.T) {
		task := Task{
			ID: "fu-fenced", Title: "Fenced follow-up", Prompt: "go", Repeat: RepeatOnce,
			MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, _ := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking})
		c.sched.Tasks = []Task{task}
		c.sched.now = func() time.Time { return now }

		w := newWait("wait-fenced-1", "token-a", task, true)
		if err := c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
			doc.Waits = append(doc.Waits, w)
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}

		c.deferBusyScheduledDispatch(t.Context(), task, w, "token-a", errors.New("runner_still_running"), "mac", "chat-1")
		if len(c.sched.Runs) != 0 {
			t.Fatalf("fenced busy settle recorded unexpected runs: %+v", c.sched.Runs)
		}
		if h.pushCount() != 0 {
			t.Fatalf("fenced busy settle sent unexpected push: count=%d", h.pushCount())
		}
	})

	t.Run("one_off_already_recovered_does_not_duplicate_run_or_push", func(t *testing.T) {
		task := Task{
			ID: "fu-recovered", Title: "Recovered follow-up", Prompt: "go", Repeat: RepeatOnce,
			MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, _ := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking})
		c.sched.Tasks = []Task{task}
		c.sched.now = func() time.Time { return now }

		w := newWait("wait-recovered-1", "token-a", task, false)
		if err := c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
			doc.Waits = append(doc.Waits, w)
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}

		// Another manager incarnation recovers the claimed wait first (marks Unknown, records delivery_unknown, pushes once, removes wait).
		if ok := c.recoverClaimedScheduledDispatch(t.Context(), w); !ok {
			t.Fatal("recoverClaimedScheduledDispatch returned false")
		}
		runsAfterRecovery := len(c.sched.Runs)
		pushesAfterRecovery := h.pushCount()
		if runsAfterRecovery != 1 || pushesAfterRecovery != 1 {
			t.Fatalf("recovery state: runs=%d pushes=%d, want 1/1", runsAfterRecovery, pushesAfterRecovery)
		}

		// Stale manager's exhausted deferBusyScheduledDispatch must not append a second run or send a second push.
		c.deferBusyScheduledDispatch(t.Context(), task, w, "token-a", errors.New("runner_still_running"), "mac", "chat-1")
		if len(c.sched.Runs) != runsAfterRecovery {
			t.Fatalf("stale busy settle duplicated run after recovery: runs=%+v", c.sched.Runs)
		}
		if h.pushCount() != pushesAfterRecovery {
			t.Fatalf("stale busy settle sent duplicate push after recovery: pushes=%d, want %d", h.pushCount(), pushesAfterRecovery)
		}
	})

	t.Run("recurring_superseded_claim_token_aborts", func(t *testing.T) {
		task := Task{
			ID: "rt-superseded", Title: "Superseded routine", Prompt: "go", Repeat: RepeatInterval, EveryMinutes: 30,
			Enabled: true, MachineID: "mac", SessionID: "chat-1", RunMachineID: "mac", RunSessionID: "chat-1",
		}
		needsYou := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
		c, h, _ := newBusyScheduleHarness(t, task.ID, needsYou)
		c.sched.Tasks = []Task{task}
		c.sched.now = func() time.Time { return now }

		w := newWait("wait-superseded-1", "token-new", task, false)
		if err := c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
			doc.Waits = append(doc.Waits, w)
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}

		c.deferBusyScheduledDispatch(t.Context(), task, w, "token-stale", errors.New("runner_still_running"), "mac", "chat-1")
		if len(c.sched.Runs) != 0 || h.pushCount() != 0 {
			t.Fatalf("stale token recorded runs=%d pushes=%d, want 0/0", len(c.sched.Runs), h.pushCount())
		}
	})

	t.Run("concurrent_exhausted_settle_and_recovery_settle_once", func(t *testing.T) {
		for iter := range 20 {
			task := Task{
				ID: "fu-race", Title: "Concurrent settle follow-up", Prompt: "go", Repeat: RepeatOnce,
				MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
			}
			c, h, _ := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking})
			c.sched.Tasks = []Task{task}
			c.sched.now = func() time.Time { return now }

			w := newWait("wait-race-1", "token-race", task, false)
			if err := c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
				doc.Waits = append(doc.Waits, w)
				return true, nil
			}); err != nil {
				t.Fatal(err)
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				c.deferBusyScheduledDispatch(t.Context(), task, w, "token-race", errors.New("runner_still_running"), "mac", "chat-1")
			}()
			go func() {
				defer wg.Done()
				<-start
				_ = c.recoverClaimedScheduledDispatch(t.Context(), w)
			}()
			close(start)
			wg.Wait()

			if len(c.sched.Runs) != 1 || h.pushCount() != 1 {
				t.Fatalf("iter %d: concurrent settle and recovery produced runs=%d pushes=%d, want 1/1 (runs=%+v)",
					iter, len(c.sched.Runs), h.pushCount(), c.sched.Runs)
			}
			doc, err := c.ReadDelayedWaits(t.Context())
			if err != nil || len(doc.Waits) != 0 {
				t.Fatalf("iter %d: delayed waits not drained: err=%v waits=%+v", iter, err, doc.Waits)
			}
		}
	})

	t.Run("transient_wait_read_error_does_not_write_unfenced_run", func(t *testing.T) {
		task := Task{
			ID: "fu-read-err", Title: "Read error follow-up", Prompt: "go", Repeat: RepeatOnce,
			MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, base := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking})
		secondRead := make(chan struct{})
		flaky := &failOnceDelayedWaitsStore{Store: base.Store(), failNext: 1, second: secondRead}
		h.store = flaky
		c.sched.Tasks = []Task{task}
		c.sched.RecoveryWait = 10 * time.Millisecond
		c.sched.now = func() time.Time { return now }

		// Wait is already fenced in storage, but the first DelayedWaits read fails transiently.
		w := newWait("wait-read-err-1", "token-a", task, true)
		if err := base.Store().PutSetting(t.Context(), DelayedWaitsKey, DelayedWaitDoc{Waits: []DelayedWait{w}}); err != nil {
			t.Fatal(err)
		}

		c.deferBusyScheduledDispatch(t.Context(), task, w, "token-a", errors.New("runner_still_running"), "mac", "chat-1")
		if len(c.sched.Runs) != 0 || h.pushCount() != 0 {
			t.Fatalf("read error still recorded runs=%d pushes=%d", len(c.sched.Runs), h.pushCount())
		}
		select {
		case <-secondRead:
		case <-time.After(2 * time.Second):
			t.Fatal("exhausted busy settle did not retry after transient delayed_waits read error")
		}
		c.WaitInflight()
		if len(c.sched.Runs) != 0 || h.pushCount() != 0 {
			t.Fatalf("fenced wait recorded runs=%d pushes=%d after recovery retry", len(c.sched.Runs), h.pushCount())
		}
	})
}

func TestBusyBudgetExhaustedClaimFenceProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
		started := now.Add(-31 * time.Minute)
		repeat := rapid.SampledFrom([]string{RepeatOnce, RepeatInterval}).Draw(rt, "repeat")
		task := Task{
			ID: "task-prop", Title: "Prop task", Prompt: "go", Repeat: repeat, EveryMinutes: 30,
			Enabled: repeat == RepeatInterval, MachineID: "mac", SessionID: "chat-1",
			RunMachineID: "mac", RunSessionID: "chat-1", CreatedBy: "assistant",
		}
		needsYou := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
		c, h, _ := newBusyScheduleHarness(t, task.ID, needsYou)
		c.sched.Tasks = []Task{task}
		c.sched.now = func() time.Time { return now }

		w := DelayedWait{
			ID:    "wait-prop",
			Kind:  DelayedScheduledDispatch,
			Claim: "tok-owner",
			At:    now.Add(time.Hour),
			Dispatch: &ScheduledRunDispatch{
				TaskID:       task.ID,
				Kind:         task.Kind(),
				Repeat:       task.Repeat,
				Title:        task.Title,
				Due:          started.Add(-time.Minute),
				StartedAt:    started,
				MachineID:    "mac",
				SessionID:    "chat-1",
				BusySince:    started,
				BusyAttempts: 3,
			},
		}

		// Choose stored claim state: 0=active, 1=fenced(Unknown), 2=other token, 3=missing, 4=recovered first, 5=watching.
		mode := rapid.IntRange(0, 5).Draw(rt, "claimState")
		switch mode {
		case 0:
			_ = c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
				doc.Waits = []DelayedWait{w}
				return true, nil
			})
		case 1:
			fenced := w
			fenced.Unknown = true
			_ = c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
				doc.Waits = []DelayedWait{fenced}
				return true, nil
			})
		case 2:
			other := w
			other.Claim = "tok-other"
			_ = c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
				doc.Waits = []DelayedWait{other}
				return true, nil
			})
		case 3:
			// absent from DelayedWaits
		case 4:
			_ = c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
				doc.Waits = []DelayedWait{w}
				return true, nil
			})
			if !c.recoverClaimedScheduledDispatch(t.Context(), w) {
				rt.Fatal("recoverClaimedScheduledDispatch failed")
			}
		case 5:
			watching := w
			dCopy := *w.Dispatch
			dCopy.RunID = "run_existing"
			watching.Dispatch = &dCopy
			_ = c.UpdateDelayedWaits(t.Context(), func(doc *DelayedWaitDoc) (bool, error) {
				doc.Waits = []DelayedWait{watching}
				return true, nil
			})
		}

		runsBefore := len(c.sched.Runs)
		pushesBefore := h.pushCount()
		c.deferBusyScheduledDispatch(t.Context(), task, w, "tok-owner", errors.New("runner_still_running"), "mac", "chat-1")

		if mode == 0 {
			if len(c.sched.Runs) != runsBefore+1 || h.pushCount() != pushesBefore+1 {
				rt.Fatalf("active claim did not settle once: runs=%d->%d pushes=%d->%d",
					runsBefore, len(c.sched.Runs), pushesBefore, h.pushCount())
			}
			doc, err := c.ReadDelayedWaits(t.Context())
			if err != nil || len(doc.Waits) != 0 {
				rt.Fatalf("active claim wait not cleared: err=%v waits=%+v", err, doc.Waits)
			}
		} else {
			if len(c.sched.Runs) != runsBefore || h.pushCount() != pushesBefore {
				rt.Fatalf("mode=%d non-active claim settled unexpectedly: runs=%d->%d pushes=%d->%d",
					mode, runsBefore, len(c.sched.Runs), pushesBefore, h.pushCount())
			}
		}
	})
}

// ambiguousCASDelayedWaitsStore wraps platform.Store to implement scheduledrun.CASStore and inject
// lost-reply CompareSetting errors (where the write either committed or rolled back before returning an error)
// plus optional subsequent read failures and an onAfterCommitFail hook simulating external fencing during an outage.
type ambiguousCASDelayedWaitsStore struct {
	platform.Store
	mu                  sync.Mutex
	commitThenFail      int
	failWithoutCommit   int
	failReadsAfterCAS   int
	casFailed           bool
	okReadsAfterCAS     int
	wantOKReadsAfterCAS int
	onAfterCommitFail   func()
	casCalls            int
	settledReadCh       chan struct{}
}

func (s *ambiguousCASDelayedWaitsStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == DelayedWaitsKey {
		s.mu.Lock()
		if s.casFailed && s.failReadsAfterCAS > 0 {
			s.failReadsAfterCAS--
			hook := s.onAfterCommitFail
			s.onAfterCommitFail = nil
			s.mu.Unlock()
			if hook != nil {
				hook()
			}
			return false, errors.New("transient delayed_waits read failure after lost CAS reply")
		}
		var ch chan struct{}
		if s.casFailed {
			s.okReadsAfterCAS++
			if s.settledReadCh != nil && s.wantOKReadsAfterCAS > 0 && s.okReadsAfterCAS >= s.wantOKReadsAfterCAS {
				ch = s.settledReadCh
				s.settledReadCh = nil
			}
		}
		s.mu.Unlock()
		ok, err := s.Store.Setting(ctx, key, out)
		if ch != nil {
			close(ch)
		}
		return ok, err
	}
	return s.Store.Setting(ctx, key, out)
}

func (s *ambiguousCASDelayedWaitsStore) CompareSetting(ctx context.Context, key string, expected int64, val any) (bool, error) {
	if key != DelayedWaitsKey {
		if cas, ok := s.Store.(scheduledrun.CASStore); ok {
			return cas.CompareSetting(ctx, key, expected, val)
		}
		return true, s.Store.PutSetting(ctx, key, val)
	}
	s.mu.Lock()
	s.casCalls++
	if s.failWithoutCommit > 0 {
		s.failWithoutCommit--
		s.casFailed = true
		s.mu.Unlock()
		return false, errors.New("injected non-committed CompareSetting error")
	}
	doCommitFail := false
	if s.commitThenFail > 0 {
		s.commitThenFail--
		s.casFailed = true
		doCommitFail = true
	}
	s.mu.Unlock()

	var saved bool
	var err error
	if cas, ok := s.Store.(scheduledrun.CASStore); ok {
		saved, err = cas.CompareSetting(ctx, key, expected, val)
	} else {
		var cur DelayedWaitDoc
		if _, rerr := s.Store.Setting(ctx, key, &cur); rerr != nil {
			return false, rerr
		}
		if cur.Revision != expected {
			return false, nil
		}
		err = s.Store.PutSetting(ctx, key, val)
		saved = err == nil
	}
	if err != nil {
		return false, err
	}
	if !saved {
		return false, nil
	}
	if doCommitFail {
		return false, errors.New("lost reply after CompareSetting committed")
	}
	return true, nil
}

func TestSettleBusyBudgetExhaustedAmbiguousCASReconciles(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	started := now.Add(-31 * time.Minute)
	newWait := func(id, token string, task Task) DelayedWait {
		return DelayedWait{
			ID:    id,
			Kind:  DelayedScheduledDispatch,
			Claim: token,
			At:    now.Add(time.Hour),
			Dispatch: &ScheduledRunDispatch{
				TaskID:       task.ID,
				Kind:         task.Kind(),
				Repeat:       task.Repeat,
				Title:        task.Title,
				Due:          started.Add(-time.Minute),
				StartedAt:    started,
				MachineID:    "mac",
				SessionID:    "chat-1",
				BusySince:    started,
				BusyAttempts: 3,
			},
		}
	}

	t.Run("lost_reply_after_commit_reconciles_immediately_without_stranding", func(t *testing.T) {
		task := Task{
			ID: "fu-lost-reply-imm", Title: "Lost reply follow-up", Prompt: "go", Repeat: RepeatOnce,
			MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, base := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking})
		amb := &ambiguousCASDelayedWaitsStore{Store: base.Store(), commitThenFail: 1}
		h.store = amb
		c.sched.Tasks = []Task{task}
		c.sched.RecoveryWait = 10 * time.Millisecond
		c.sched.now = func() time.Time { return now }

		w := newWait("wait-lost-imm", "token-a", task)
		if err := base.Store().PutSetting(t.Context(), DelayedWaitsKey, DelayedWaitDoc{Waits: []DelayedWait{w}}); err != nil {
			t.Fatal(err)
		}

		c.deferBusyScheduledDispatch(t.Context(), task, w, "token-a", errors.New("runner_still_running"), "mac", "chat-1")
		c.WaitInflight()

		if len(c.sched.Runs) != 1 || h.pushCount() != 1 {
			t.Fatalf("lost-reply immediate reconcile: runs=%d pushes=%d, want 1/1", len(c.sched.Runs), h.pushCount())
		}
		if c.sched.Runs[0].Status != RunFailed || c.sched.Runs[0].DeliveryUnknown {
			t.Fatalf("unexpected run record: %+v", c.sched.Runs[0])
		}
		doc, err := c.ReadDelayedWaits(t.Context())
		if err != nil || len(doc.Waits) != 0 {
			t.Fatalf("wait stranded after lost-reply CAS commit: err=%v waits=%+v", err, doc.Waits)
		}
	})

	t.Run("lost_reply_after_commit_with_read_outage_reconciles_on_retry", func(t *testing.T) {
		task := Task{
			ID: "fu-lost-reply-retry", Title: "Lost reply retry follow-up", Prompt: "go", Repeat: RepeatOnce,
			MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, base := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking})
		settledRead := make(chan struct{})
		amb := &ambiguousCASDelayedWaitsStore{
			Store:               base.Store(),
			commitThenFail:      1,
			failReadsAfterCAS:   1, // fail immediate reconciliation read so retryLater() must recover it
			wantOKReadsAfterCAS: 1,
			settledReadCh:       settledRead,
		}
		h.store = amb
		c.sched.Tasks = []Task{task}
		c.sched.RecoveryWait = 10 * time.Millisecond
		c.sched.now = func() time.Time { return now }

		w := newWait("wait-lost-retry", "token-a", task)
		if err := base.Store().PutSetting(t.Context(), DelayedWaitsKey, DelayedWaitDoc{Waits: []DelayedWait{w}}); err != nil {
			t.Fatal(err)
		}

		c.deferBusyScheduledDispatch(t.Context(), task, w, "token-a", errors.New("runner_still_running"), "mac", "chat-1")
		select {
		case <-settledRead:
		case <-time.After(2 * time.Second):
			t.Fatal("retry after lost-reply CAS commit + read outage did not run")
		}
		c.WaitInflight()

		if len(c.sched.Runs) != 1 || h.pushCount() != 1 {
			t.Fatalf("lost-reply retry reconcile: runs=%d pushes=%d, want 1/1", len(c.sched.Runs), h.pushCount())
		}
		doc, err := c.ReadDelayedWaits(t.Context())
		if err != nil || len(doc.Waits) != 0 {
			t.Fatalf("wait stranded after lost-reply CAS retry: err=%v waits=%+v", err, doc.Waits)
		}
	})

	t.Run("non_committed_cas_error_retries_and_settles_once", func(t *testing.T) {
		task := Task{
			ID: "rt-cas-err", Title: "Non-committed CAS error routine", Prompt: "go", Repeat: RepeatInterval, EveryMinutes: 30,
			Enabled: true, MachineID: "mac", SessionID: "chat-1", RunMachineID: "mac", RunSessionID: "chat-1",
		}
		needsYou := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
		c, h, base := newBusyScheduleHarness(t, task.ID, needsYou)
		settledRead := make(chan struct{})
		amb := &ambiguousCASDelayedWaitsStore{
			Store:               base.Store(),
			failWithoutCommit:   1,
			failReadsAfterCAS:   1,
			wantOKReadsAfterCAS: 1,
			settledReadCh:       settledRead,
		}
		h.store = amb
		c.sched.Tasks = []Task{task}
		c.sched.RecoveryWait = 10 * time.Millisecond
		c.sched.now = func() time.Time { return now }

		w := newWait("wait-noncommit", "token-a", task)
		if err := base.Store().PutSetting(t.Context(), DelayedWaitsKey, DelayedWaitDoc{Waits: []DelayedWait{w}}); err != nil {
			t.Fatal(err)
		}

		c.deferBusyScheduledDispatch(t.Context(), task, w, "token-a", errors.New("runner_still_running"), "mac", "chat-1")
		select {
		case <-settledRead:
		case <-time.After(2 * time.Second):
			t.Fatal("retry after non-committed CAS error did not run")
		}
		c.WaitInflight()

		if len(c.sched.Runs) != 1 || h.pushCount() != 1 {
			t.Fatalf("non-committed CAS retry: runs=%d pushes=%d, want 1/1", len(c.sched.Runs), h.pushCount())
		}
		doc, err := c.ReadDelayedWaits(t.Context())
		if err != nil || len(doc.Waits) != 0 {
			t.Fatalf("wait not drained after non-committed CAS retry: err=%v waits=%+v", err, doc.Waits)
		}
	})

	t.Run("lost_reply_after_commit_then_fenced_before_retry_aborts", func(t *testing.T) {
		task := Task{
			ID: "fu-lost-fenced", Title: "Lost reply fenced follow-up", Prompt: "go", Repeat: RepeatOnce,
			MachineID: "mac", SessionID: "chat-1", CreatedBy: "assistant",
		}
		c, h, base := newBusyScheduleHarness(t, task.ID, proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusWorking})
		settledRead := make(chan struct{})
		amb := &ambiguousCASDelayedWaitsStore{
			Store:               base.Store(),
			commitThenFail:      1,
			failReadsAfterCAS:   1,
			wantOKReadsAfterCAS: 1,
			settledReadCh:       settledRead,
			onAfterCommitFail: func() {
				var doc DelayedWaitDoc
				_, _ = base.Store().Setting(t.Context(), DelayedWaitsKey, &doc)
				for i := range doc.Waits {
					doc.Waits[i].Unknown = true
				}
				doc.Revision++
				_ = base.Store().PutSetting(t.Context(), DelayedWaitsKey, doc)
			},
		}
		h.store = amb
		c.sched.Tasks = []Task{task}
		c.sched.RecoveryWait = 10 * time.Millisecond
		c.sched.now = func() time.Time { return now }

		w := newWait("wait-lost-fenced", "token-a", task)
		if err := base.Store().PutSetting(t.Context(), DelayedWaitsKey, DelayedWaitDoc{Waits: []DelayedWait{w}}); err != nil {
			t.Fatal(err)
		}

		c.deferBusyScheduledDispatch(t.Context(), task, w, "token-a", errors.New("runner_still_running"), "mac", "chat-1")
		select {
		case <-settledRead:
		case <-time.After(2 * time.Second):
			t.Fatal("retry after lost-reply + outage did not run")
		}
		c.WaitInflight()

		if len(c.sched.Runs) != 0 || h.pushCount() != 0 {
			t.Fatalf("fenced wait after lost-reply CAS settled unexpectedly: runs=%d pushes=%d", len(c.sched.Runs), h.pushCount())
		}
	})
}

func TestBusyBudgetExhaustedAmbiguousCASProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
		started := now.Add(-31 * time.Minute)
		repeat := rapid.SampledFrom([]string{RepeatOnce, RepeatInterval}).Draw(rt, "repeat")
		commitOnErr := rapid.Bool().Draw(rt, "commitOnErr")
		failImmediateRead := rapid.Bool().Draw(rt, "failImmediateRead")
		// externalAction only applies during a read outage between the failed CAS and retry.
		externalAction := rapid.SampledFrom([]string{"none", "fence_unknown", "delete_wait", "replace_claim"}).Draw(rt, "externalAction")

		task := Task{
			ID: "task-cas-prop", Title: "CAS prop task", Prompt: "go", Repeat: repeat, EveryMinutes: 30,
			Enabled: repeat == RepeatInterval, MachineID: "mac", SessionID: "chat-1",
			RunMachineID: "mac", RunSessionID: "chat-1", CreatedBy: "assistant",
		}
		needsYou := proto.Session{MachineID: "mac", SessionID: "chat-1", Status: proto.StatusDone, State: proto.StateNeedsYou, PendingInteractions: 1}
		c, h, base := newBusyScheduleHarness(t, task.ID, needsYou)

		settledRead := make(chan struct{})
		amb := &ambiguousCASDelayedWaitsStore{Store: base.Store()}
		if commitOnErr {
			amb.commitThenFail = 1
		} else {
			amb.failWithoutCommit = 1
		}
		needsRetry := !commitOnErr || failImmediateRead
		if failImmediateRead {
			amb.failReadsAfterCAS = 1
			if externalAction != "none" {
				amb.onAfterCommitFail = func() {
					var doc DelayedWaitDoc
					_, _ = base.Store().Setting(t.Context(), DelayedWaitsKey, &doc)
					switch externalAction {
					case "fence_unknown":
						for i := range doc.Waits {
							doc.Waits[i].Unknown = true
						}
					case "delete_wait":
						doc.Waits = nil
					case "replace_claim":
						for i := range doc.Waits {
							doc.Waits[i].Claim = "tok-external"
						}
					}
					doc.Revision++
					_ = base.Store().PutSetting(t.Context(), DelayedWaitsKey, doc)
				}
			}
		}
		if needsRetry {
			amb.settledReadCh = settledRead
			if !commitOnErr && !failImmediateRead {
				// First post-CAS read is immediate reconciliation (sees old token); second is the retry.
				amb.wantOKReadsAfterCAS = 2
			} else {
				amb.wantOKReadsAfterCAS = 1
			}
		}
		h.store = amb
		c.sched.Tasks = []Task{task}
		c.sched.RecoveryWait = 2 * time.Millisecond
		c.sched.now = func() time.Time { return now }

		w := DelayedWait{
			ID:    "wait-cas-prop",
			Kind:  DelayedScheduledDispatch,
			Claim: "tok-owner",
			At:    now.Add(time.Hour),
			Dispatch: &ScheduledRunDispatch{
				TaskID:       task.ID,
				Kind:         task.Kind(),
				Repeat:       task.Repeat,
				Title:        task.Title,
				Due:          started.Add(-time.Minute),
				StartedAt:    started,
				MachineID:    "mac",
				SessionID:    "chat-1",
				BusySince:    started,
				BusyAttempts: 3,
			},
		}
		if err := base.Store().PutSetting(t.Context(), DelayedWaitsKey, DelayedWaitDoc{Waits: []DelayedWait{w}}); err != nil {
			rt.Fatal(err)
		}

		c.deferBusyScheduledDispatch(t.Context(), task, w, "tok-owner", errors.New("runner_still_running"), "mac", "chat-1")
		if needsRetry {
			select {
			case <-settledRead:
			case <-time.After(2 * time.Second):
				rt.Fatal("scheduled retry did not run")
			}
		}
		c.WaitInflight()

		fenced := failImmediateRead && externalAction != "none"
		if fenced {
			if len(c.sched.Runs) != 0 || h.pushCount() != 0 {
				rt.Fatalf("fenced externalAction=%s settled unexpectedly: runs=%d pushes=%d",
					externalAction, len(c.sched.Runs), h.pushCount())
			}
		} else {
			if len(c.sched.Runs) != 1 || h.pushCount() != 1 {
				rt.Fatalf("commitOnErr=%v failImmediateRead=%v did not settle once: runs=%d pushes=%d",
					commitOnErr, failImmediateRead, len(c.sched.Runs), h.pushCount())
			}
			doc, err := c.ReadDelayedWaits(t.Context())
			if err != nil || len(doc.Waits) != 0 {
				rt.Fatalf("wait stranded: err=%v waits=%+v", err, doc.Waits)
			}
		}
	})
}
