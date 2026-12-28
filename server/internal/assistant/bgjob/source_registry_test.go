package bgjob

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

// fictionalSource is a trusted internal source with an identity the bgjob
// package has never known. Registering it must be the only change needed to
// reconcile, poll and wake its jobs.
type fictionalSource struct {
	mu     sync.RWMutex
	kind   string
	target string
	title  string
	snaps  []w.JobSnapshot
	wakes  chan string
	reads  int
}

func (s *fictionalSource) JobIdentity() (string, string) { return s.kind, s.target }
func (s *fictionalSource) JobTitle(key string) string    { return s.title + key }
func (s *fictionalSource) JobWakes() <-chan string       { return s.wakes }
func (s *fictionalSource) JobSnapshots(context.Context) []w.JobSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	s.reads++
	return s.snaps
}
func (s *fictionalSource) setSnaps(snaps []w.JobSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.snaps = snaps
}
func (s *fictionalSource) snapshot(key string, state w.JobState) w.JobSnapshot {
	return w.JobSnapshot{JobKey: key, State: state}
}

// blockingSource never returns until its read context is cancelled.
type blockingSource struct {
	kind, target string
}

func (b *blockingSource) JobIdentity() (string, string) { return b.kind, b.target }
func (b *blockingSource) JobTitle(key string) string    { return "Slow " + key }
func (b *blockingSource) JobWakes() <-chan string       { return nil }
func (b *blockingSource) JobSnapshots(ctx context.Context) []w.JobSnapshot {
	<-ctx.Done()
	return nil
}

type dueCall struct {
	now               time.Time
	kind, target, key string
}

type sourceStore struct {
	mu       sync.Mutex
	jobs     map[string]w.Job
	profile  ownerProfile
	dueCalls []dueCall
	saves    int
	signals  []string
	// failSave injects a revision-style failure for recovery checks.
	failSave bool
}

func newSourceStore() *sourceStore {
	return &sourceStore{
		jobs:    map[string]w.Job{},
		profile: ownerProfile{Main: "main", BackgroundSupervisor: "bg"},
	}
}

func (s *sourceStore) JobStore() Store               { return s }
func (s *sourceStore) JobReady(context.Context) bool { return true }
func (s *sourceStore) JobCaller(context.Context) w.Caller {
	return w.Caller{Session: "main", Main: true, Trusted: true}
}
func (s *sourceStore) JobRoute(context.Context, string) (string, string, bool, bool) {
	return "main", "parent", false, true
}
func (s *sourceStore) JobSignal(kind, _ string, _ w.Wake) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.signals = append(s.signals, kind)
	return true
}
func (s *sourceStore) JobLink(context.Context, string, string) string { return "" }
func (s *sourceStore) Logf(string, ...any)                            {}

func (s *sourceStore) Setting(_ context.Context, key string, out any) (bool, error) {
	if key == settings.ProfileKey {
		*out.(*ownerProfile) = s.profile
		return true, nil
	}
	*out.(*bool) = false
	return true, nil
}
func (s *sourceStore) SupervisedJobsWritable(context.Context) error { return nil }

func (s *sourceStore) DueSupervisedJobs(_ context.Context, now time.Time, kind, target, key string) ([]w.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dueCalls = append(s.dueCalls, dueCall{now: now, kind: kind, target: target, key: key})
	var out []w.Job
	for _, j := range s.jobs {
		if !j.Enabled {
			continue
		}
		if j.ObservedState == w.StateCompleted && (j.Shadow || j.CompletedNotifiedAt != nil) {
			continue
		}
		if key != "" {
			if j.ProbeKind != kind || j.ProbeTarget != target || j.ProbeSpec.Source != key {
				continue
			}
		} else if j.NextPollAt.After(now) {
			continue
		}
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].NextPollAt.Equal(out[j].NextPollAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].NextPollAt.Before(out[j].NextPollAt)
	})
	if len(out) > 64 {
		out = out[:64]
	}
	return out, nil
}

func (s *sourceStore) SupervisorJobs(_ context.Context, owner w.SupervisorID) ([]w.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []w.Job
	for _, j := range s.jobs {
		if j.SupervisorID == owner {
			out = append(out, j)
		}
	}
	return out, nil
}
func (s *sourceStore) SupervisedJob(_ context.Context, id w.JobID) (w.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[string(id)]
	if !ok {
		return w.Job{}, pgx.ErrNoRows
	}
	return j, nil
}

func (s *sourceStore) SaveSupervisedJob(_ context.Context, j w.Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSave {
		return errors.New("injected save failure")
	}
	cur, ok := s.jobs[string(j.ID)]
	if ok && cur.Revision != j.Revision {
		return errors.New("revision conflict")
	}
	// Emulate the partial unique index on one active identity.
	if j.Enabled && j.ObservedState != w.StateCompleted {
		for id, other := range s.jobs {
			if id == string(j.ID) {
				continue
			}
			if other.DedupKey == j.DedupKey && other.Enabled && other.ObservedState != w.StateCompleted {
				return &pgconn.PgError{Code: "23505"}
			}
		}
	}
	j.Revision++
	s.jobs[string(j.ID)] = j
	s.saves++
	return nil
}

func (s *sourceStore) SupervisedJobsByProbe(_ context.Context, kind, target string) ([]w.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []w.Job
	for _, j := range s.jobs {
		if j.ProbeKind == kind && j.ProbeTarget == target {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

func (s *sourceStore) jobsFor(kind, target string) []w.Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []w.Job
	for _, j := range s.jobs {
		if j.ProbeKind == kind && j.ProbeTarget == target {
			out = append(out, j)
		}
	}
	return out
}

func (s *sourceStore) get(id string) w.Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jobs[id]
}

// TestSourceRegistrationOnlyNeedsTheRegistry proves a brand-new trusted source
// is accepted with no bgjob or database edit and an unregistered builtin
// target is refused.
func TestSourceRegistrationOnlyNeedsTheRegistry(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		store := newSourceStore()
		src := &fictionalSource{
			kind: "builtin", target: "fiction_line", title: "Fiction line ",
			wakes: make(chan string, 16),
		}
		m := New(store, src)
		key := rapid.StringMatching(`[a-z0-9_]{1,12}`).Draw(rt, "key")
		args := func(target, source string) []byte {
			return []byte(`{"title":"Fiction","probe_kind":"builtin","probe_target":"` + target +
				`","probe_spec":{"source":"` + source + `"}}`)
		}
		if _, err := m.call(t.Context(), "bgjob_register", args("fiction_line", key)); err != nil {
			t.Fatalf("registered source rejected: %v", err)
		}
		jobs := store.jobsFor("builtin", "fiction_line")
		if len(jobs) != 1 {
			t.Fatalf("registered %d jobs, want 1", len(jobs))
		}
		j := jobs[0]
		if j.ProbeSpec.Source != key || j.DedupKey != sourceIdentity("builtin", "fiction_line", key) {
			t.Fatalf("identity not derived from registered source: %+v", j)
		}
		if j.Title != "Fiction" {
			t.Fatalf("registration title changed: %q", j.Title)
		}
		// The same identity is refused a second active row (unique index).
		if _, err := m.call(t.Context(), "bgjob_register", args("fiction_line", key)); err == nil || err.Error() != "job_already_registered" {
			t.Fatalf("duplicate registration: %v", err)
		}
		// An unregistered builtin target is unsupported, not silently treated as history.
		if _, err := m.call(t.Context(), "bgjob_register", args("other_line", key)); !errors.Is(err, errInvalid) {
			t.Fatalf("unregistered target accepted: %v", err)
		}
		// The source supplies its own validation shape: no tool/job key on this family.
		bad := []byte(`{"title":"Fiction","probe_kind":"builtin","probe_target":"fiction_line","probe_spec":{"source":"` + key + `","job_key":"x"}}`)
		if _, err := m.call(t.Context(), "bgjob_register", bad); !errors.Is(err, errInvalid) {
			t.Fatalf("job_key accepted for snapshot source: %v", err)
		}
	})
}

type lifeModel struct {
	src         *fictionalSource
	desired     map[string]w.JobState
	unreadable  bool
	globalStop  bool
	removedAt   map[string]time.Time
	everDone    map[string]bool
	prevEnabled map[string]bool
	pollKey     string
}

func TestSourceReconcileLifecycleRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		store := newSourceStore()
		src := &fictionalSource{
			kind: "builtin", target: "fiction_line", title: "Fiction source ",
			wakes: make(chan string, 64),
		}
		m := New(store, src)
		now := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
		keys := []string{"alpha", "beta", "gamma"}
		model := lifeModel{
			desired:     map[string]w.JobState{},
			removedAt:   map[string]time.Time{},
			everDone:    map[string]bool{},
			prevEnabled: map[string]bool{},
		}
		states := []w.JobState{w.StateRunning, w.StatePaused, w.StateFailed, w.StateCompleted, w.StateResting}

		runReconcile := func(force bool) {
			m.reconcileSources(t.Context(), store, now, force)
		}

		for step := 0; step < 60; step++ {
			model.pollKey = ""
			op := rapid.IntRange(0, 5).Draw(rt, "op")
			key := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, "key")]
			switch op {
			case 0: // add or update a desired key, sometimes duplicated in the snapshot list
				model.globalStop = false
				state := states[rapid.IntRange(0, len(states)-1).Draw(rt, "state")]
				model.desired[key] = state
				delete(model.removedAt, key)
				if state == w.StateCompleted {
					model.pollKey = key
				}
				snaps := make([]w.JobSnapshot, 0, len(model.desired))
				for k, st := range model.desired {
					snaps = append(snaps, src.snapshot(k, st))
				}
				if rapid.Bool().Draw(rt, "duplicate") {
					snaps = append(snaps, src.snapshot(key, state))
				}
				if model.unreadable {
					// Recovery: a read now succeeds again.
					model.unreadable = false
				}
				src.setSnaps(snaps)
			case 1: // remove a desired key (source disappeared)
				model.unreadable = false
				model.globalStop = false
				delete(model.desired, key)
				model.removedAt[key] = now
				snaps := make([]w.JobSnapshot, 0, len(model.desired))
				for k, st := range model.desired {
					snaps = append(snaps, src.snapshot(k, st))
				}
				src.setSnaps(snaps)
			case 2: // source temporarily unreadable
				model.unreadable = true
				src.setSnaps(nil)
			case 3: // advance time, including past the removal grace
				delta := rapid.Int64Range(0, int64(3*time.Hour)).Draw(rt, "deltaNs")
				now = now.Add(time.Duration(delta))
			case 4: // restart: a fresh module over the same durable store
				m = New(store, src)
				// The fresh module restarts its missing-source grace clock.
				for k := range model.desired {
					delete(model.removedAt, k)
				}
				for k := range keys {
					if _, ok := model.desired[keys[k]]; !ok {
						model.removedAt[keys[k]] = now
					}
				}
			case 5: // global intentional stop and recovery
				model.unreadable = false
				model.globalStop = rapid.Bool().Draw(rt, "stop")
				if model.globalStop {
					src.setSnaps([]w.JobSnapshot{{State: w.StateUnavailable, Expected: true, ReasonCode: "intentional_stop"}})
				} else {
					snaps := make([]w.JobSnapshot, 0, len(model.desired))
					for k, st := range model.desired {
						snaps = append(snaps, src.snapshot(k, st))
					}
					src.setSnaps(snaps)
				}
			}

			if !model.unreadable {
				runReconcile(true)
				if model.pollKey != "" {
					// The observation path persists the completed state, as the
					// production loop does on a wake-driven round.
					m.round(t.Context(), &wakeScope{kind: "builtin", target: "fiction_line", key: model.pollKey}, now, false)
				}
			} else {
				before := snapshotEnabled(store)
				runReconcile(true)
				after := snapshotEnabled(store)
				if !reflect.DeepEqual(before, after) {
					t.Fatalf("unreadable source changed registrations: before=%v after=%v", before, after)
				}
			}
			assertIdentityInvariants(t, store, src, now, model)
		}
	})
}

func snapshotEnabled(store *sourceStore) map[string]bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	out := map[string]bool{}
	for id, j := range store.jobs {
		out[id] = j.Enabled
	}
	return out
}

func assertIdentityInvariants(t *testing.T, store *sourceStore, src *fictionalSource, now time.Time, model lifeModel) {
	t.Helper()
	kind, target := src.JobIdentity()
	jobs := store.jobsFor(kind, target)
	byKey := map[string][]w.Job{}
	for _, j := range jobs {
		key := j.ProbeSpec.Source
		if j.DedupKey != sourceIdentity(kind, target, key) {
			t.Fatalf("dedup key changed for %q: %q", key, j.DedupKey)
		}
		byKey[key] = append(byKey[key], j)
		if j.ObservedState == w.StateCompleted {
			model.everDone[string(j.ID)] = true
		}
		if model.everDone[string(j.ID)] && j.ObservedState != w.StateCompleted {
			t.Fatalf("completed job %s reopened as %s", j.ID, j.ObservedState)
		}
	}
	for key, rows := range byKey {
		active := 0
		for _, j := range rows {
			if j.ObservedState != w.StateCompleted {
				active++
			}
		}
		if active > 1 {
			t.Fatalf("identity %s has %d active jobs", key, active)
		}
		_, desired := model.desired[key]
		for _, j := range rows {
			if j.ManagementMode != "managed" || j.ObservedState == w.StateCompleted {
				model.prevEnabled[string(j.ID)] = j.Enabled
				continue
			}
			removedAt := model.removedAt[key]
			elapsed := !removedAt.IsZero() && now.Sub(removedAt) >= removedSourceGrace
			prev, known := model.prevEnabled[string(j.ID)]
			if known && prev && !j.Enabled && !model.globalStop {
				if desired || !elapsed {
					t.Fatalf("managed job %s suspended before removal grace: desired=%v elapsed=%v", j.ID, desired, elapsed)
				}
			}
			if !desired && !model.unreadable && !model.globalStop && elapsed {
				if j.Enabled || !j.ReconcileSuspended {
					t.Fatalf("removed managed job %s not suspended after grace: %+v", j.ID, j)
				}
			}
			model.prevEnabled[string(j.ID)] = j.Enabled
		}
	}
}

// TestSourceWakeScopesTheDueQuery proves a wake carries the registered source
// identity and key into the parameterized query and forces a fresh read.
func TestSourceWakeScopesTheDueQuery(t *testing.T) {
	store := newSourceStore()
	src := &fictionalSource{kind: "builtin", target: "fiction_line", title: "Fiction ", wakes: make(chan string, 8)}
	m := New(store, src)
	now := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	src.setSnaps([]w.JobSnapshot{src.snapshot("alpha", w.StateFailed)})
	m.reconcileSources(t.Context(), store, now, true)
	jobs := store.jobsFor("builtin", "fiction_line")
	if len(jobs) != 1 {
		t.Fatalf("created %d jobs", len(jobs))
	}
	store.mu.Lock()
	j := jobs[0]
	j.NextPollAt = now.Add(time.Hour)
	store.jobs[string(j.ID)] = j
	store.mu.Unlock()

	src.setSnaps([]w.JobSnapshot{src.snapshot("alpha", w.StateRunning)})
	m.round(t.Context(), &wakeScope{kind: "builtin", target: "fiction_line", key: "alpha"}, now, false)
	if len(store.dueCalls) == 0 {
		t.Fatal("wake did not run a due query")
	}
	last := store.dueCalls[len(store.dueCalls)-1]
	if last.kind != "builtin" || last.target != "fiction_line" || last.key != "alpha" {
		t.Fatalf("due query not scoped to source: %+v", last)
	}
	got := store.get(string(j.ID))
	if got.ObservedState != w.StateRunning {
		t.Fatalf("wake did not observe the fresh snapshot: %s", got.ObservedState)
	}

	// A wake for an unknown identity queries that identity and finds nothing.
	m.round(t.Context(), &wakeScope{kind: "builtin", target: "other", key: "alpha"}, now.Add(time.Second), false)
	last = store.dueCalls[len(store.dueCalls)-1]
	if last.target != "other" {
		t.Fatalf("unknown scope was rewritten to known source: %+v", last)
	}
}

// TestSourceLoopWakeAndClose proves the aggregator labels wakes and stops on
// cancellation without further writes.
func TestSourceLoopWakeAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newSourceStore()
		src := &fictionalSource{kind: "builtin", target: "fiction_line", title: "Fiction ", wakes: make(chan string, 8)}
		src.setSnaps([]w.JobSnapshot{src.snapshot("alpha", w.StateRunning)})
		m := New(store, src)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			m.loop(ctx)
		}()
		synctest.Wait()
		if len(store.jobs) != 1 {
			t.Fatalf("startup round did not reconcile one job: jobs=%d", len(store.jobs))
		}
		savesAfterStartup := store.saves

		src.wakes <- "alpha"
		synctest.Wait()
		var last dueCall
		if len(store.dueCalls) == 0 {
			t.Fatal("wake did not run a due query")
		}
		last = store.dueCalls[len(store.dueCalls)-1]
		if last.kind != "builtin" || last.target != "fiction_line" || last.key != "alpha" {
			t.Fatalf("wake not scoped to the registered source: %+v", last)
		}
		if store.saves <= savesAfterStartup {
			t.Fatalf("wake round did not persist the observation: %d -> %d", savesAfterStartup, store.saves)
		}
		select {
		case <-done:
			t.Fatal("loop exited before cancel")
		default:
		}

		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("loop did not stop after cancel")
		}
		savesAtExit := store.saves
		// The ticker is frozen inside the synctest bubble; a further drain must
		// not produce another write after the loop goroutine exited.
		synctest.Wait()
		if store.saves != savesAtExit {
			t.Fatalf("loop wrote after close: %d -> %d", savesAtExit, store.saves)
		}
	})
}

// TestSourceReadTimeoutKeepsOtherSourcesReconciling proves a source that
// stalls until its read deadline is bounded by the same 5s timeout the
// watcher used before the registry, so a second source still converges. The
// synthetic clock (synctest) advances without really waiting five seconds.
func TestSourceReadTimeoutKeepsOtherSourcesReconciling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := newSourceStore()
		slow := &blockingSource{kind: "builtin", target: "fiction_slow"}
		fast := &fictionalSource{kind: "builtin", target: "fiction_fast", title: "Fast ", wakes: make(chan string, 8)}
		fast.setSnaps([]w.JobSnapshot{fast.snapshot("alpha", w.StateRunning)})
		m := New(store, slow, fast)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan struct{})
		go func() {
			defer close(done)
			m.reconcileSources(ctx, store, time.Now(), true)
		}()
		// Block on a synthetic timer past the 5s read deadline so synctest
		// advances its clock; the stalled read then returns and the fast source
		// is reconciled in the same round.
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Fatal("reconcile stayed blocked on a source without a read deadline")
		}
		synctest.Wait()
		if jobs := store.jobsFor("builtin", "fiction_fast"); len(jobs) != 1 {
			t.Fatalf("the healthy source did not reconcile: %d jobs", len(jobs))
		}
		if m.lastCoverage != "" {
			t.Fatalf("partial coverage was logged despite an unreadable source: %q", m.lastCoverage)
		}

		// The read-only coverage path applies the same deadline and reports
		// unavailable instead of hanging on the stalled source.
		covDone := make(chan struct{})
		var err error
		go func() {
			defer close(covDone)
			_, err = m.sourceCoverage(ctx, store)
		}()
		select {
		case <-covDone:
		case <-time.After(6 * time.Second):
			t.Fatal("coverage read stayed blocked on the stalled source")
		}
		if !errors.Is(err, errUnavailable) {
			t.Fatalf("coverage error = %v, want errUnavailable", err)
		}
	})
}

// TestSourceDuplicateSnapshotsAndCompletedRows is a deterministic edge of the
// rapid lifecycle: repeated keys never create duplicates and completed rows
// are never reopened by reconcile.
func TestSourceDuplicateSnapshotsAndCompletedRows(t *testing.T) {
	now := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	store := newSourceStore()
	src := &fictionalSource{kind: "builtin", target: "fiction_line", title: "Fiction ", wakes: make(chan string, 8)}
	m := New(store, src)
	src.setSnaps([]w.JobSnapshot{
		src.snapshot("alpha", w.StateFailed),
		src.snapshot("alpha", w.StateFailed),
	})
	m.reconcileSources(t.Context(), store, now, true)
	if jobs := store.jobsFor("builtin", "fiction_line"); len(jobs) != 1 {
		t.Fatalf("duplicate snapshots created %d jobs", len(jobs))
	}

	// Mark the row completed with a notification pending, then reconcile again:
	// no new row and no state transition.
	j := store.jobsFor("builtin", "fiction_line")[0]
	j.ObservedState = w.StateCompleted
	j.CompletedNotifiedAt = nil
	j.Revision = 1
	store.jobs[string(j.ID)] = j
	src.setSnaps([]w.JobSnapshot{src.snapshot("alpha", w.StateCompleted)})
	m2 := New(store, src) // restart
	m2.reconcileSources(t.Context(), store, now.Add(time.Minute), true)
	got := store.get(string(j.ID))
	if got.ObservedState != w.StateCompleted || len(store.jobsFor("builtin", "fiction_line")) != 1 {
		t.Fatalf("completed row reopened/duplicated: %+v %d rows", got, len(store.jobsFor("builtin", "fiction_line")))
	}
}
