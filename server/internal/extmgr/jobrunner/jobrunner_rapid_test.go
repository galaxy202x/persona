package jobrunner_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	contract "github.com/nwverse/persona/server/internal/extension/hostmodule"
	hmguard "github.com/nwverse/persona/server/internal/extmgr/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/jobrunner"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"pgregory.net/rapid"
)

// rapidJRClock is a mutex-protected deterministic clock shared by concurrent runners.
type rapidJRClock struct {
	mu  sync.Mutex
	now time.Time
}

func newRapidJRClock(start time.Time) *rapidJRClock {
	return &rapidJRClock{now: start.UTC()}
}

func (c *rapidJRClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *rapidJRClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

// rapidJRTarget is a hub on_call target whose outcome depends on the job's dedup key.
type rapidJRTarget struct {
	mu         sync.Mutex
	eligible   bool
	modes      map[string]string
	retryDelta map[string]time.Duration
	now        func() time.Time
	calls      []string
}

func (p *rapidJRTarget) IsHubOnCall(_ contract.ModuleExtensionID, _ string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.eligible
}

func (p *rapidJRTarget) DispatchJob(_ context.Context, claimed jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	dedup := claimed.Job().Dedup
	p.calls = append(p.calls, claimed.Job().ID)
	switch p.modes[dedup] {
	case "unknown":
		return jobrunner.UnknownOutcome(), nil
	case "retry":
		delta := p.retryDelta[dedup]
		if delta <= 0 {
			delta = time.Second
		}
		return jobrunner.RetryOutcome(p.now().Add(delta).UnixMilli()), nil
	default:
		return jobrunner.AckOutcome(), nil
	}
}

func (p *rapidJRTarget) callSnapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

type rapidJRTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

func rapidJRDeclare(rt rapidJRTB, runner *jobrunner.Runner, ext contract.ModuleExtensionID, key string, dispatch bool, leaseSeconds, concurrency int) {
	rt.Helper()
	decl, err := jobrunner.NewQueueDeclaration(ext, key, dispatch, leaseSeconds, concurrency, jobrunner.TargetHubOnCall)
	if err != nil {
		rt.Fatalf("NewQueueDeclaration(%q, %q) error = %v", ext, key, err)
	}
	if err := runner.DeclareQueue(decl); err != nil {
		rt.Fatalf("DeclareQueue(%q, %q) error = %v", ext, key, err)
	}
}

func rapidJRCloseTo(a, b time.Time) bool { return a.UnixMilli() == b.UnixMilli() }

// TestRapidJobRunnerDeclarationOutcomeContract checks queue declaration validation boundaries,
// outcome algebra and ClaimedJob accessors.
func TestRapidJobRunnerDeclarationOutcomeContract(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ext := rapid.SampledFrom([]string{"", "Bad", "rapid-ext", "a_b-1", string(make([]byte, 40))}).Draw(rt, "ext")
		key := rapid.SampledFrom([]string{"", "queue/rapid", "bad key", "q", "queue/" + string(make([]byte, 200))}).Draw(rt, "key")
		dispatch := rapid.Bool().Draw(rt, "dispatch")
		lease := rapid.SampledFrom([]int{-1, 0, 1, 30, jobrunner.MaxLeaseSeconds, jobrunner.MaxLeaseSeconds + 1}).Draw(rt, "lease")
		concurrency := rapid.SampledFrom([]int{-1, 0, 1, jobrunner.MaxQueueConcurrency, jobrunner.MaxQueueConcurrency + 1}).Draw(rt, "concurrency")
		target := rapid.SampledFrom([]string{"", jobrunner.TargetHubOnCall, "node", "other"}).Draw(rt, "target")

		extID := contract.ModuleExtensionID(ext)
		wantErr := error(nil)
		switch {
		case !extID.Valid() || !extension.ValidStorageKey(key):
			wantErr = jobrunner.ErrInvalidQueue
		case target != "" && target != jobrunner.TargetHubOnCall:
			wantErr = jobrunner.ErrUnsupportedTarget
		case lease < 0 || lease > jobrunner.MaxLeaseSeconds:
			wantErr = jobrunner.ErrInvalidQueue
		case concurrency < 0 || concurrency > jobrunner.MaxQueueConcurrency:
			wantErr = jobrunner.ErrInvalidQueue
		}
		decl, err := jobrunner.NewQueueDeclaration(extID, key, dispatch, lease, concurrency, target)
		if wantErr != nil {
			if !errors.Is(err, wantErr) {
				rt.Fatalf("NewQueueDeclaration(%q, %q, %v, %d, %d, %q) error = %v, want %v",
					ext, key, dispatch, lease, concurrency, target, err, wantErr)
			}
		} else {
			if err != nil {
				rt.Fatalf("NewQueueDeclaration(%q, %q, %v, %d, %d, %q) error = %v", ext, key, dispatch, lease, concurrency, target, err)
			}
			wantLease := lease
			if wantLease == 0 {
				wantLease = jobrunner.DefaultLeaseSeconds
			}
			wantConc := concurrency
			if wantConc == 0 {
				wantConc = jobrunner.DefaultMaxConcurrency
			}
			if decl.Extension() != extID || decl.Key() != key || decl.Dispatch() != dispatch ||
				decl.LeaseSeconds() != wantLease || decl.MaxConcurrency() != wantConc ||
				decl.Target() != jobrunner.TargetHubOnCall {
				rt.Fatalf("declaration = ext=%q key=%q dispatch=%v lease=%d conc=%d target=%q, want %q %q %v %d %d %q",
					decl.Extension(), decl.Key(), decl.Dispatch(), decl.LeaseSeconds(), decl.MaxConcurrency(), decl.Target(),
					extID, key, dispatch, wantLease, wantConc, jobrunner.TargetHubOnCall)
			}
		}

		// Outcome constructors partition into exactly one of ack, retry or unknown.
		kind := rapid.SampledFrom([]string{"ack", "retry", "unknown"}).Draw(rt, "outcomeKind")
		notBefore := rapid.Int64Range(-5, 1<<40).Draw(rt, "notBefore")
		var outcome jobrunner.Outcome
		switch kind {
		case "ack":
			outcome = jobrunner.AckOutcome()
		case "retry":
			outcome = jobrunner.RetryOutcome(notBefore)
		default:
			outcome = jobrunner.UnknownOutcome()
		}
		sides := 0
		for _, ok := range []bool{outcome.IsAck(), outcome.IsRetry(), outcome.IsUnknown()} {
			if ok {
				sides++
			}
		}
		if sides != 1 {
			rt.Fatalf("outcome kind %s sides = ack:%v retry:%v unknown:%v, want exactly one",
				kind, outcome.IsAck(), outcome.IsRetry(), outcome.IsUnknown())
		}
		if kind == "ack" && !outcome.IsAck() {
			rt.Fatalf("AckOutcome() = ack:%v", outcome.IsAck())
		}
		if kind == "retry" && (!outcome.IsRetry() || outcome.NotBefore() != notBefore) {
			rt.Fatalf("RetryOutcome(%d) = retry:%v notBefore:%d", notBefore, outcome.IsRetry(), outcome.NotBefore())
		}
		if kind == "unknown" && !outcome.IsUnknown() {
			rt.Fatal("UnknownOutcome() is not unknown")
		}
		if (jobrunner.Outcome{}).IsUnknown() != true {
			rt.Fatal("the zero Outcome must be unknown")
		}
	})
}

// TestRapidJobRunnerQueueLimit checks the per-extension queue declaration cap: 64 distinct
// dispatch queues fit, the 65th is refused, and updating an existing queue at the cap succeeds.
func TestRapidJobRunnerQueueLimit(t *testing.T) {
	ext := contract.ModuleExtensionID("rapid-limit")
	runner := jobrunner.NewRunner(jobrunner.NewStateStore(), newRapidJRTarget(nil))
	for i := range jobrunner.MaxQueuesPerExtension {
		rapidJRDeclare(t, runner, ext, fmt.Sprintf("queue/rapid-%d", i), true, 30, 1)
	}
	extra, err := jobrunner.NewQueueDeclaration(ext, "queue/rapid-overflow", true, 30, 1, jobrunner.TargetHubOnCall)
	if err != nil {
		t.Fatalf("NewQueueDeclaration overflow error = %v", err)
	}
	if err := runner.DeclareQueue(extra); !errors.Is(err, jobrunner.ErrInvalidQueue) {
		t.Fatalf("DeclareQueue beyond cap error = %v, want ErrInvalidQueue", err)
	}
	update, err := jobrunner.NewQueueDeclaration(ext, "queue/rapid-0", true, 45, 2, jobrunner.TargetHubOnCall)
	if err != nil {
		t.Fatalf("NewQueueDeclaration update error = %v", err)
	}
	if err := runner.DeclareQueue(update); err != nil {
		t.Fatalf("DeclareQueue update at cap error = %v, want nil", err)
	}
	var zero jobrunner.QueueDeclaration
	if err := runner.DeclareQueue(zero); !errors.Is(err, jobrunner.ErrInvalidQueue) {
		t.Fatalf("DeclareQueue(zero) error = %v, want ErrInvalidQueue", err)
	}
}

func newRapidJRTarget(modes map[string]string) *rapidJRTarget {
	return &rapidJRTarget{eligible: true, modes: modes, retryDelta: map[string]time.Duration{}}
}

// TestRapidJobRunnerStateStoreDispatchModel drives the StateStore plus Runner with generated
// queues, jobs, duplicates/conflicts and outcomes, comparing every observable result with an
// independent reference model.
func TestRapidJobRunnerStateStoreDispatchModel(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ext := contract.ModuleExtensionID("rapid-model")
	keys := []string{"queue/rapid-a", "queue/rapid-b"}

	rapid.Check(t, func(rt *rapid.T) {
		nJobs := rapid.IntRange(0, 6).Draw(rt, "nJobs")
		type spec struct {
			key         string
			dedup       string
			data        string
			notBeforeMs int64
			mode        string
			retryDelta  time.Duration
			id          string
		}
		specs := make([]*spec, 0, nJobs)
		for i := range nJobs {
			key := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, fmt.Sprintf("key%d", i))]
			offset := rapid.SampledFrom([]int64{0, 15_000, 45_000}).Draw(rt, fmt.Sprintf("notBefore%d", i))
			mode := rapid.SampledFrom([]string{"ack", "unknown", "retry"}).Draw(rt, fmt.Sprintf("mode%d", i))
			delta := rapid.SampledFrom([]time.Duration{5 * time.Second, 25 * time.Second}).Draw(rt, fmt.Sprintf("delta%d", i))
			specs = append(specs, &spec{
				key:         key,
				dedup:       fmt.Sprintf("%s#d%d", key[len(key)-1:], i),
				data:        fmt.Sprintf("data-%d", i),
				notBeforeMs: base.Add(time.Duration(offset) * time.Millisecond).UnixMilli(),
				mode:        mode,
				retryDelta:  delta,
			})
		}

		store := jobrunner.NewStateStore()
		for i, sp := range specs {
			id, err := store.Enqueue(context.Background(), ext, sp.key, sp.dedup, []byte(sp.data), sp.notBeforeMs, base)
			if err != nil || id == "" {
				rt.Fatalf("Enqueue spec %d error = %v, id = %q", i, err, id)
			}
			sp.id = id
		}

		// Extra enqueue operations: idempotent repeats, conflicts, and invalid requests.
		extraOps := rapid.IntRange(0, 4).Draw(rt, "extraOps")
		for i := range extraOps {
			if len(specs) == 0 {
				break
			}
			sp := specs[rapid.IntRange(0, len(specs)-1).Draw(rt, fmt.Sprintf("dupSpec%d", i))]
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("dupKind%d", i)) {
			case 0, 1: // exact repeat is idempotent
				id, err := store.Enqueue(context.Background(), ext, sp.key, sp.dedup, []byte(sp.data), sp.notBeforeMs, base)
				if err != nil || id != sp.id {
					rt.Fatalf("repeat enqueue error = %v, id = %q, want %q", err, id, sp.id)
				}
			case 2: // conflicting data
				if _, err := store.Enqueue(context.Background(), ext, sp.key, sp.dedup, []byte(sp.data+"-other"), sp.notBeforeMs, base); !errors.Is(err, storage.ErrConflict) {
					rt.Fatalf("conflicting data enqueue error = %v, want ErrConflict", err)
				}
			default: // conflicting not_before
				if _, err := store.Enqueue(context.Background(), ext, sp.key, sp.dedup, []byte(sp.data), sp.notBeforeMs+1, base); !errors.Is(err, storage.ErrConflict) {
					rt.Fatalf("conflicting deadline enqueue error = %v, want ErrConflict", err)
				}
			}
		}
		if rapid.Bool().Draw(rt, "invalidEnqueue") {
			if _, err := store.Enqueue(context.Background(), ext, keys[0], "", []byte("x"), base.UnixMilli(), base); !errors.Is(err, storage.ErrInvalid) {
				rt.Fatalf("empty dedup enqueue error = %v, want ErrInvalid", err)
			}
			if _, err := store.Enqueue(context.Background(), ext, "bad key!", "d", []byte("x"), base.UnixMilli(), base); !errors.Is(err, storage.ErrInvalid) {
				rt.Fatalf("bad key enqueue error = %v, want ErrInvalid", err)
			}
		}

		clock := newRapidJRClock(base)
		advance := rapid.SampledFrom([]time.Duration{0, 5 * time.Second, 20 * time.Second, 60 * time.Second}).Draw(rt, "advance")
		now := clock.Advance(advance)

		runnerEnabled := rapid.Bool().Draw(rt, "runnerEnabled")
		extEnabled := rapid.Bool().Draw(rt, "extEnabled")
		targetEligible := rapid.Bool().Draw(rt, "targetEligible")
		dispatchFlags := make([]int, len(keys)) // 0 undeclared, 1 pull-only declared, 2 dispatch
		modesMap := map[string]string{}
		retryDelta := map[string]time.Duration{}
		for i, sp := range specs {
			modesMap[sp.dedup] = sp.mode
			retryDelta[sp.dedup] = sp.retryDelta
			_ = i
		}
		target := &rapidJRTarget{
			eligible:   targetEligible,
			modes:      modesMap,
			retryDelta: retryDelta,
			now:        clock.Now,
		}
		runner := jobrunner.NewRunner(store, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner("rapid-owner"))
		runner.SetEnabled(runnerEnabled)
		extReady := false
		if extEnabled {
			if _, err := runner.EnableExtension(ext); (err == nil) != runnerEnabled {
				rt.Fatalf("EnableExtension error = %v with runnerEnabled=%v", err, runnerEnabled)
			} else if err == nil {
				extReady = true
			}
		}
		for i, key := range keys {
			flag := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("dispatchFlag%d", i))
			dispatchFlags[i] = flag
			if flag == 0 {
				continue
			}
			lease := rapid.IntRange(1, jobrunner.MaxLeaseSeconds).Draw(rt, fmt.Sprintf("lease%d", i))
			conc := rapid.IntRange(1, jobrunner.MaxQueueConcurrency).Draw(rt, fmt.Sprintf("conc%d", i))
			rapidJRDeclare(rt, runner, ext, key, flag == 2, lease, conc)
		}

		// Reference model: NextWake sees the earliest pending deadline in every declared dispatch queue.
		var wantWake time.Time
		hasWake := false
		if runnerEnabled && extReady {
			for i, key := range keys {
				if dispatchFlags[i] != 2 {
					continue
				}
				for _, sp := range specs {
					if sp.key != key {
						continue
					}
					due := time.UnixMilli(sp.notBeforeMs).UTC()
					if !hasWake || due.Before(wantWake) {
						wantWake, hasWake = due, true
					}
				}
			}
		}
		nextWake, gotWake, err := runner.NextWake(context.Background())
		if err != nil {
			rt.Fatalf("NextWake() error = %v", err)
		}
		if hasWake != gotWake || (hasWake && !rapidJRCloseTo(nextWake, wantWake)) {
			rt.Fatalf("NextWake() = (%v, %v, %v), want (%v, %v, nil)", nextWake, gotWake, err, wantWake, hasWake)
		}

		// Reference model: which jobs are due and dispatchable in one pass.
		active := runnerEnabled && extReady && targetEligible
		type outcome struct {
			dispatched bool
			state      string
			notBefore  int64
		}
		want := make([]outcome, len(specs))
		wantDispatched := 0
		for i, sp := range specs {
			want[i] = outcome{state: "pending", notBefore: sp.notBeforeMs}
			keyIdx := slices.Index(keys, sp.key)
			dispatch := active && dispatchFlags[keyIdx] == 2
			due := sp.notBeforeMs <= now.UnixMilli()
			if dispatch && due {
				wantDispatched++
				want[i].dispatched = true
				switch sp.mode {
				case "ack":
					want[i].state = "completed"
					want[i].notBefore = sp.notBeforeMs
				case "unknown":
					want[i].state = "unknown"
					want[i].notBefore = sp.notBeforeMs
				default:
					want[i].state = "pending"
					want[i].notBefore = now.Add(sp.retryDelta).UnixMilli()
				}
			}
		}
		n, err := runner.RunOnce(context.Background())
		if err != nil {
			rt.Fatalf("RunOnce() error = %v", err)
		}
		if n != wantDispatched {
			rt.Fatalf("RunOnce() dispatched %d, want %d (active=%v flags=%v now=%v)", n, wantDispatched, active, dispatchFlags, now)
		}
		if calls := target.callSnapshot(); len(calls) != wantDispatched {
			rt.Fatalf("target calls = %d, want %d", len(calls), wantDispatched)
		}
		for i, sp := range specs {
			view, ok := store.InspectJob(ext, sp.key, sp.id, now)
			if !ok {
				rt.Fatalf("InspectJob(spec %d) missing", i)
			}
			wantAttempts := 0
			if want[i].dispatched {
				wantAttempts = 1
			}
			if view.State != want[i].state || view.Attempts != wantAttempts || view.NotBefore != want[i].notBefore {
				rt.Fatalf("spec %d (%s mode=%s) job = state=%s attempts=%d notBefore=%d, want state=%s attempts=%d notBefore=%d",
					i, sp.dedup, sp.mode, view.State, view.Attempts, view.NotBefore, want[i].state, wantAttempts, want[i].notBefore)
			}
			if view.ID != sp.id || view.Dedup != sp.dedup {
				rt.Fatalf("spec %d identity = (%q, %q), want (%q, %q)", i, view.ID, view.Dedup, sp.id, sp.dedup)
			}
		}

		// A second pass at the same instant cannot dispatch any job again (retries are future).
		if n2, err := runner.RunOnce(context.Background()); err != nil || n2 != 0 {
			rt.Fatalf("second RunOnce() = (%d, %v), want (0, nil)", n2, err)
		}
		if calls := target.callSnapshot(); len(calls) != wantDispatched {
			rt.Fatalf("second pass target calls = %d, want %d", len(calls), wantDispatched)
		}

		// Pull-only and undeclared queues keep their due pending jobs claimable through PullClaim.
		for i, key := range keys {
			if dispatchFlags[i] == 2 {
				continue
			}
			var dueIDs []string
			for j, sp := range specs {
				if sp.key == key && want[j].state == "pending" && want[j].notBefore <= now.UnixMilli() && !want[j].dispatched {
					dueIDs = append(dueIDs, sp.id)
				}
			}
			claimed, ok, err := store.PullClaim(context.Background(), ext, key, "guest-run", 30, now)
			if err != nil {
				rt.Fatalf("PullClaim(%s) error = %v", key, err)
			}
			if ok != (len(dueIDs) > 0) {
				rt.Fatalf("PullClaim(%s) ok = %v, want %v (due=%v)", key, ok, len(dueIDs) > 0, dueIDs)
			}
			if ok && !slices.Contains(dueIDs, claimed.ID) {
				rt.Fatalf("PullClaim(%s) returned %q, want one of %v", key, claimed.ID, dueIDs)
			}
		}

		snap, err := store.Snapshot(ext)
		if err != nil || len(snap) == 0 {
			rt.Fatalf("Snapshot() = (%d bytes, %v), want a valid document", len(snap), err)
		}
	})
}

// TestRapidJobRunnerConcurrentClaimOnce runs several managers concurrently over shared due jobs:
// each job is claimed and dispatched exactly once and ends completed.
func TestRapidJobRunnerConcurrentClaimOnce(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ext := contract.ModuleExtensionID("rapid-race")
	const key = "queue/rapid-race"

	rapid.Check(t, func(rt *rapid.T) {
		nJobs := rapid.IntRange(1, 8).Draw(rt, "nJobs")
		nManagers := rapid.IntRange(2, 3).Draw(rt, "nManagers")
		clock := newRapidJRClock(base)
		store := jobrunner.NewStateStore()
		ids := make([]string, 0, nJobs)
		for i := range nJobs {
			dedup := fmt.Sprintf("job-%d", i)
			id, err := store.Enqueue(context.Background(), ext, key, dedup, []byte(dedup), base.UnixMilli(), base)
			if err != nil {
				rt.Fatalf("Enqueue(%s) error = %v", dedup, err)
			}
			ids = append(ids, id)
		}
		target := newRapidJRTarget(nil)
		runners := make([]*jobrunner.Runner, nManagers)
		for i := range nManagers {
			r := jobrunner.NewRunner(store, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner(fmt.Sprintf("rapid-mgr-%d", i)))
			r.SetEnabled(true)
			if _, err := r.EnableExtension(ext); err != nil {
				rt.Fatalf("EnableExtension error = %v", err)
			}
			rapidJRDeclare(rt, r, ext, key, true, 30, 4)
			runners[i] = r
		}

		start := make(chan struct{})
		type result struct {
			n   int
			err error
		}
		results := make(chan result, nManagers)
		var wg sync.WaitGroup
		for _, r := range runners {
			wg.Add(1)
			go func(r *jobrunner.Runner) {
				defer wg.Done()
				<-start
				n, err := r.RunOnce(context.Background())
				results <- result{n: n, err: err}
			}(r)
		}
		close(start)
		wg.Wait()
		close(results)
		total := 0
		for res := range results {
			if res.err != nil {
				rt.Fatalf("RunOnce() error = %v", res.err)
			}
			total += res.n
		}
		if total != nJobs {
			rt.Fatalf("total dispatches = %d, want %d", total, nJobs)
		}
		calls := target.callSnapshot()
		if len(calls) != nJobs {
			rt.Fatalf("target calls = %d, want %d", len(calls), nJobs)
		}
		seen := map[string]int{}
		for _, id := range calls {
			seen[id]++
		}
		for _, id := range ids {
			if seen[id] != 1 {
				rt.Fatalf("job %s dispatched %d times, want 1", id, seen[id])
			}
			view, ok := store.InspectJob(ext, key, id, base)
			if !ok || view.State != "completed" || view.Attempts != 1 {
				rt.Fatalf("job %s = (%+v, %v), want completed with 1 attempt", id, view, ok)
			}
		}
	})
}

// TestRapidJobRunnerDisableFencesInflight checks that disabling an extension while its target call
// is in flight freezes the lease as unknown instead of letting a late ack complete it.
func TestRapidJobRunnerDisableFencesInflight(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ext := contract.ModuleExtensionID("rapid-fence")
	const key = "queue/rapid-fence"

	store := jobrunner.NewStateStore()
	id, err := store.Enqueue(context.Background(), ext, key, "fence-job", []byte("payload"), base.UnixMilli(), base)
	if err != nil {
		t.Fatalf("Enqueue() error = %v", err)
	}
	clock := newRapidJRClock(base)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	target := &rapidJRFenceTarget{started: started, release: release, calls: &calls}
	runner := jobrunner.NewRunner(store, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner("rapid-fence-owner"))
	runner.SetEnabled(true)
	if _, err := runner.EnableExtension(ext); err != nil {
		t.Fatalf("EnableExtension() error = %v", err)
	}
	rapidJRDeclare(t, runner, ext, key, true, 30, 1)

	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := runner.RunOnce(context.Background())
		done <- result{n: n, err: err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch did not start")
	}
	runner.DisableExtension(ext)
	close(release)
	var res result
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunOnce did not return")
	}
	if res.err != nil {
		t.Fatalf("fenced RunOnce() error = %v, want nil", res.err)
	}
	if calls.Load() != 1 {
		t.Fatalf("target calls = %d, want 1", calls.Load())
	}
	view, ok := store.InspectJob(ext, key, id, base)
	if !ok || view.State != "unknown" || view.Attempts != 1 {
		t.Fatalf("fenced job = (%+v, %v), want unknown with 1 attempt", view, ok)
	}
	if n, err := runner.RunOnce(context.Background()); err != nil || n != 0 {
		t.Fatalf("post-disable RunOnce() = (%d, %v), want (0, nil)", n, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("post-disable target calls = %d, want 1", calls.Load())
	}
}

type rapidJRFenceTarget struct {
	started chan struct{}
	release chan struct{}
	calls   *atomic.Int64
	once    sync.Once
}

func (p *rapidJRFenceTarget) IsHubOnCall(contract.ModuleExtensionID, string) bool { return true }

func (p *rapidJRFenceTarget) DispatchJob(context.Context, jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
	p.calls.Add(1)
	p.once.Do(func() { close(p.started) })
	<-p.release
	return jobrunner.AckOutcome(), nil
}

// TestRapidJobRunnerLeaseExpiryAndFence checks expired leases freeze to unknown without automatic
// replay, FencePreviousRuns freezes another owner's live lease, and pending work stays dispatchable.
func TestRapidJobRunnerLeaseExpiryAndFence(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ext := contract.ModuleExtensionID("rapid-lease")
	const key = "queue/rapid-lease"

	rapid.Check(t, func(rt *rapid.T) {
		leaseSeconds := rapid.IntRange(1, 5).Draw(rt, "leaseSeconds")
		advance := rapid.IntRange(0, leaseSeconds+1).Draw(rt, "advance")
		fence := rapid.Bool().Draw(rt, "fence")
		clock := newRapidJRClock(base)
		store := jobrunner.NewStateStore()

		claimedID, err := store.Enqueue(context.Background(), ext, key, "leased", []byte("leased"), base.Add(-time.Second).UnixMilli(), base)
		if err != nil {
			rt.Fatalf("Enqueue leased error = %v", err)
		}
		pendingID, err := store.Enqueue(context.Background(), ext, key, "pending", []byte("pending"), base.UnixMilli(), base)
		if err != nil {
			rt.Fatalf("Enqueue pending error = %v", err)
		}
		// Another manager claimed the first job and died holding a live lease.
		claimed, ok, err := store.ClaimDue(context.Background(), ext, key, "dead-run", leaseSeconds, base)
		if err != nil || !ok || claimed.Job().ID != claimedID {
			rt.Fatalf("ClaimDue() = (%+v, %v, %v), want %q", claimed.Job(), ok, err, claimedID)
		}
		now := clock.Advance(time.Duration(advance) * time.Second)

		target := newRapidJRTarget(nil)
		runner := jobrunner.NewRunner(store, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner("new-run"))
		runner.SetEnabled(true)
		if _, err := runner.EnableExtension(ext); err != nil {
			rt.Fatalf("EnableExtension error = %v", err)
		}
		rapidJRDeclare(rt, runner, ext, key, true, leaseSeconds, 2)
		if fence {
			if err := runner.FencePreviousRuns(context.Background(), ext); err != nil {
				rt.Fatalf("FencePreviousRuns error = %v", err)
			}
		}
		expired := advance >= leaseSeconds
		n, err := runner.RunOnce(context.Background())
		if err != nil {
			rt.Fatalf("RunOnce error = %v", err)
		}
		// Only the unclaimed pending job may be dispatched; the leased job becomes unknown.
		if n != 1 {
			rt.Fatalf("RunOnce dispatched %d, want 1 (advance=%d lease=%d fence=%v)", n, advance, leaseSeconds, fence)
		}
		if calls := target.callSnapshot(); len(calls) != 1 || calls[0] != pendingID {
			rt.Fatalf("dispatched = %v, want [%s]", calls, pendingID)
		}
		view, ok := store.InspectJob(ext, key, claimedID, now)
		wantLeasedState := "leased"
		if expired || fence {
			wantLeasedState = "unknown"
		}
		if !ok || view.State != wantLeasedState || view.Attempts != 1 {
			rt.Fatalf("previously leased job = (%+v, %v), want %s with 1 attempt (expired=%v fence=%v)",
				view, ok, wantLeasedState, expired, fence)
		}
		pendingView, ok := store.InspectJob(ext, key, pendingID, now)
		if !ok || pendingView.State != "completed" || pendingView.Attempts != 1 {
			rt.Fatalf("pending job = (%+v, %v), want completed with 1 attempt", pendingView, ok)
		}
		// Neither job can be auto-replayed on a later pass.
		if n2, err := runner.RunOnce(context.Background()); err != nil || n2 != 0 {
			rt.Fatalf("second RunOnce = (%d, %v), want (0, nil)", n2, err)
		}
	})
}

// TestRapidJobRunnerSnapshotRestore checks that Snapshot/Restore preserves job states and that
// restored unknown/completed jobs are never replayed while restored pending work is dispatched.
func TestRapidJobRunnerSnapshotRestore(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ext := contract.ModuleExtensionID("rapid-snap")
	const key = "queue/rapid-snap"

	rapid.Check(t, func(rt *rapid.T) {
		states := []string{"pending-due", "pending-future", "completed", "unknown"}
		store := jobrunner.NewStateStore()
		ids := map[string]string{}
		for i, mode := range states {
			notBefore := base.UnixMilli()
			if mode == "pending-future" {
				notBefore = base.Add(30 * time.Second).UnixMilli()
			}
			id, err := store.Enqueue(context.Background(), ext, key, fmt.Sprintf("j%d", i), []byte(mode), notBefore, base)
			if err != nil {
				rt.Fatalf("Enqueue(%s) error = %v", mode, err)
			}
			ids[mode] = id
		}
		// Settle one job completed and one unknown through explicit claims.
		claimOne := func() jobrunner.ClaimedJob {
			claimed, ok, err := store.ClaimDue(context.Background(), ext, key, "snap-run", 30, base)
			if err != nil || !ok {
				rt.Fatalf("ClaimDue error = %v ok=%v", err, ok)
			}
			return claimed
		}
		first := claimOne()
		if err := store.Settle(context.Background(), first, jobrunner.AckOutcome(), base); err != nil {
			rt.Fatalf("Settle ack error = %v", err)
		}
		second := claimOne()
		if err := store.Settle(context.Background(), second, jobrunner.UnknownOutcome(), base); err != nil {
			rt.Fatalf("Settle unknown error = %v", err)
		}
		remainingDueID := ""
		for _, id := range ids {
			view, ok := store.InspectJob(ext, key, id, base)
			if ok && view.State == "pending" && view.NotBefore <= base.UnixMilli() {
				if remainingDueID != "" {
					rt.Fatalf("more than one due pending job remains: %s and %s", remainingDueID, id)
				}
				remainingDueID = id
			}
		}
		if remainingDueID == "" {
			rt.Fatal("no due pending job remains after two claims")
		}

		raw, err := store.Snapshot(ext)
		if err != nil {
			rt.Fatalf("Snapshot error = %v", err)
		}
		restored := jobrunner.NewStateStore()
		if err := restored.Restore(ext, raw); err != nil {
			rt.Fatalf("Restore error = %v", err)
		}
		for _, id := range ids {
			before, okBefore := store.InspectJob(ext, key, id, base)
			after, okAfter := restored.InspectJob(ext, key, id, base)
			if okBefore != okAfter || before != after {
				rt.Fatalf("job %s before = (%+v, %v), after = (%+v, %v)", id, before, okBefore, after, okAfter)
			}
		}

		// A restored runner dispatches only the remaining due pending job.
		target := newRapidJRTarget(nil)
		runner := jobrunner.NewRunner(restored, target, jobrunner.WithClock(func() time.Time { return base }), jobrunner.WithOwner("snap-new"))
		runner.SetEnabled(true)
		if _, err := runner.EnableExtension(ext); err != nil {
			rt.Fatalf("EnableExtension error = %v", err)
		}
		rapidJRDeclare(rt, runner, ext, key, true, 30, 2)
		n, err := runner.RunOnce(context.Background())
		if err != nil || n != 1 {
			rt.Fatalf("restored RunOnce = (%d, %v), want (1, nil)", n, err)
		}
		if calls := target.callSnapshot(); len(calls) != 1 || calls[0] != remainingDueID {
			rt.Fatalf("restored dispatch = %v, want [%s]", calls, remainingDueID)
		}
		wantStates := map[string]string{
			first.Job().ID:        "completed",
			second.Job().ID:       "unknown",
			remainingDueID:        "completed",
			ids["pending-future"]: "pending",
		}
		for id, wantState := range wantStates {
			view, ok := restored.InspectJob(ext, key, id, base)
			if !ok || view.State != wantState {
				rt.Fatalf("job %s = (%+v, %v), want state %s", id, view, ok, wantState)
			}
		}
		if n2, err := runner.RunOnce(context.Background()); err != nil || n2 != 0 {
			rt.Fatalf("second restored RunOnce = (%d, %v), want (0, nil)", n2, err)
		}

		// Corrupt and oversized snapshots are rejected; invalid extension is rejected.
		if err := restored.Restore(ext, raw[:len(raw)/2]); err == nil {
			rt.Fatal("Restore accepted a truncated snapshot")
		}
		if err := restored.Restore(ext, []byte("not-json")); !errors.Is(err, storage.ErrCorrupt) {
			rt.Fatalf("Restore(invalid JSON) error = %v, want ErrCorrupt", err)
		}
		oversized := make([]byte, storage.DocumentMost+1)
		if err := restored.Restore(ext, oversized); !errors.Is(err, storage.ErrCorrupt) {
			rt.Fatalf("Restore(oversized) error = %v, want ErrCorrupt", err)
		}
		var badExt contract.ModuleExtensionID
		if err := restored.Restore(badExt, raw); !errors.Is(err, storage.ErrInvalid) {
			rt.Fatalf("Restore(zero extension) error = %v, want ErrInvalid", err)
		}
	})
}

// rapidJRInterceptStore runs a hook after a successful claim, simulating a disable race, a
// target that becomes ineligible, or a clock jump between claim and dispatch.
type rapidJRInterceptStore struct {
	*jobrunner.StateStore
	onClaim func()
}

func (s *rapidJRInterceptStore) ClaimDue(ctx context.Context, ext contract.ModuleExtensionID, key, ownerRun string, leaseSeconds int, now time.Time) (jobrunner.ClaimedJob, bool, error) {
	claimed, ok, err := s.StateStore.ClaimDue(ctx, ext, key, ownerRun, leaseSeconds, now)
	if ok && s.onClaim != nil {
		s.onClaim()
	}
	return claimed, ok, err
}

type rapidJRFlakyTarget struct {
	calls      int
	dispatched int
}

func (p *rapidJRFlakyTarget) IsHubOnCall(contract.ModuleExtensionID, string) bool {
	p.calls++
	return p.calls == 1
}

func (p *rapidJRFlakyTarget) DispatchJob(context.Context, jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
	p.dispatched++
	return jobrunner.AckOutcome(), nil
}

// TestRapidJobRunnerFencedBeforeStartAndExpiredLease covers the dispatchOne fences after a claim:
// a disable racing ClaimDue releases the unstarted lease, an ineligible target releases it with
// ErrTargetUnavailable, and a lease that expires before target invocation is frozen unknown.
func TestRapidJobRunnerFencedBeforeStartAndExpiredLease(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	rapid.Check(t, func(rt *rapid.T) {
		leaseSeconds := rapid.IntRange(1, jobrunner.MaxLeaseSeconds).Draw(rt, "leaseSeconds")
		advance := time.Duration(leaseSeconds+rapid.IntRange(1, 3).Draw(rt, "advanceDelta")) * time.Second

		// Claim then disable: ReleaseUnstarted returns the job to pending with 0 attempts.
		{
			ext := contract.ModuleExtensionID("rapid-pre-disable")
			const key = "queue/rapid-pre-disable"
			clock := newRapidJRClock(base)
			store := jobrunner.NewStateStore()
			id, err := store.Enqueue(ctx, ext, key, "job", []byte("payload"), base.UnixMilli(), base)
			if err != nil {
				rt.Fatalf("Enqueue error = %v", err)
			}
			var runner *jobrunner.Runner
			intercept := &rapidJRInterceptStore{StateStore: store, onClaim: func() { runner.DisableExtension(ext) }}
			target := newRapidJRTarget(nil)
			runner = jobrunner.NewRunner(intercept, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner("rapid-owner"))
			runner.SetEnabled(true)
			if _, err := runner.EnableExtension(ext); err != nil {
				rt.Fatalf("EnableExtension error = %v", err)
			}
			rapidJRDeclare(rt, runner, ext, key, true, leaseSeconds, 1)
			n, err := runner.RunOnce(ctx)
			if n != 0 || err != nil {
				rt.Fatalf("fenced RunOnce = (%d, %v), want (0, nil)", n, err)
			}
			view, ok := store.InspectJob(ext, key, id, base)
			if !ok || view.State != "pending" || view.Attempts != 0 {
				rt.Fatalf("fenced job = (%+v, %v), want pending with 0 attempts", view, ok)
			}
			if calls := target.callSnapshot(); len(calls) != 0 {
				rt.Fatalf("fenced target dispatched %v, want none", calls)
			}
		}

		// Target becomes ineligible between the candidate check and dispatch.
		{
			ext := contract.ModuleExtensionID("rapid-pre-target")
			const key = "queue/rapid-pre-target"
			clock := newRapidJRClock(base)
			store := jobrunner.NewStateStore()
			id, err := store.Enqueue(ctx, ext, key, "job", []byte("payload"), base.UnixMilli(), base)
			if err != nil {
				rt.Fatalf("Enqueue error = %v", err)
			}
			target := &rapidJRFlakyTarget{}
			runner := jobrunner.NewRunner(store, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner("rapid-owner"))
			runner.SetEnabled(true)
			if _, err := runner.EnableExtension(ext); err != nil {
				rt.Fatalf("EnableExtension error = %v", err)
			}
			rapidJRDeclare(rt, runner, ext, key, true, leaseSeconds, 1)
			n, err := runner.RunOnce(ctx)
			if n != 0 || !errors.Is(err, jobrunner.ErrTargetUnavailable) {
				rt.Fatalf("ineligible-target RunOnce = (%d, %v), want (0, ErrTargetUnavailable)", n, err)
			}
			if target.dispatched != 0 {
				rt.Fatalf("ineligible target dispatched %d jobs, want 0", target.dispatched)
			}
			view, ok := store.InspectJob(ext, key, id, base)
			if !ok || view.State != "pending" || view.Attempts != 0 {
				rt.Fatalf("released job = (%+v, %v), want pending with 0 attempts", view, ok)
			}
		}

		// The lease expires between claim and target invocation: freeze unknown, never dispatch.
		{
			ext := contract.ModuleExtensionID("rapid-pre-expired")
			const key = "queue/rapid-pre-expired"
			clock := newRapidJRClock(base)
			store := jobrunner.NewStateStore()
			id, err := store.Enqueue(ctx, ext, key, "job", []byte("payload"), base.UnixMilli(), base)
			if err != nil {
				rt.Fatalf("Enqueue error = %v", err)
			}
			intercept := &rapidJRInterceptStore{StateStore: store, onClaim: func() { clock.Advance(advance) }}
			target := newRapidJRTarget(nil)
			runner := jobrunner.NewRunner(intercept, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner("rapid-owner"))
			runner.SetEnabled(true)
			if _, err := runner.EnableExtension(ext); err != nil {
				rt.Fatalf("EnableExtension error = %v", err)
			}
			rapidJRDeclare(rt, runner, ext, key, true, leaseSeconds, 1)
			n, err := runner.RunOnce(ctx)
			if n != 0 || !errors.Is(err, storage.ErrStale) {
				rt.Fatalf("expired-lease RunOnce = (%d, %v), want (0, storage.ErrStale)", n, err)
			}
			if calls := target.callSnapshot(); len(calls) != 0 {
				rt.Fatalf("expired-lease target dispatched %v, want none", calls)
			}
			view, ok := store.InspectJob(ext, key, id, clock.Now())
			if !ok || view.State != "unknown" || view.Attempts != 1 {
				rt.Fatalf("expired-lease job = (%+v, %v), want unknown with 1 attempt", view, ok)
			}
		}
	})
}

// rapidJRInjectStore injects a ClaimDue or Settle error to cover the runner error branches.
type rapidJRInjectStore struct {
	*jobrunner.StateStore
	claimErr  error
	settleErr error
}

func (s *rapidJRInjectStore) ClaimDue(ctx context.Context, ext contract.ModuleExtensionID, key, ownerRun string, leaseSeconds int, now time.Time) (jobrunner.ClaimedJob, bool, error) {
	if s.claimErr != nil {
		return jobrunner.ClaimedJob{}, false, s.claimErr
	}
	return s.StateStore.ClaimDue(ctx, ext, key, ownerRun, leaseSeconds, now)
}

func (s *rapidJRInjectStore) Settle(ctx context.Context, claimed jobrunner.ClaimedJob, outcome jobrunner.Outcome, now time.Time) error {
	if s.settleErr != nil {
		return s.settleErr
	}
	return s.StateStore.Settle(ctx, claimed, outcome, now)
}

type rapidJRErrorTarget struct{ calls int }

func (p *rapidJRErrorTarget) IsHubOnCall(contract.ModuleExtensionID, string) bool { return true }

func (p *rapidJRErrorTarget) DispatchJob(context.Context, jobrunner.ClaimedJob) (jobrunner.Outcome, error) {
	p.calls++
	return jobrunner.UnknownOutcome(), errors.New("rapid: dispatch failed")
}

// TestRapidJobRunnerStoreAndTargetErrors covers claim errors, settle errors and target errors:
// each propagates while an invoked dispatch still freezes the lease as unknown.
func TestRapidJobRunnerStoreAndTargetErrors(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.SampledFrom([]string{"claimErr", "settleErr", "targetErr"}).Draw(rt, "mode")
		ext := contract.ModuleExtensionID("rapid-err")
		const key = "queue/rapid-err"
		clock := newRapidJRClock(base)
		state := jobrunner.NewStateStore()
		id, err := state.Enqueue(ctx, ext, key, "job", []byte("payload"), base.UnixMilli(), base)
		if err != nil {
			rt.Fatalf("Enqueue error = %v", err)
		}
		store := &rapidJRInjectStore{StateStore: state}
		var target jobrunner.HubOnCallTarget = newRapidJRTarget(nil)
		var runTarget *rapidJRErrorTarget
		switch mode {
		case "claimErr":
			store.claimErr = errors.New("rapid: claim failed")
		case "settleErr":
			store.settleErr = errors.New("rapid: settle failed")
		case "targetErr":
			runTarget = &rapidJRErrorTarget{}
			target = runTarget
		}
		runner := jobrunner.NewRunner(store, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner("rapid-owner"))
		runner.SetEnabled(true)
		if _, err := runner.EnableExtension(ext); err != nil {
			rt.Fatalf("EnableExtension error = %v", err)
		}
		rapidJRDeclare(rt, runner, ext, key, true, 30, 1)

		n, err := runner.RunOnce(ctx)
		switch mode {
		case "claimErr":
			if n != 0 || !errors.Is(err, store.claimErr) {
				rt.Fatalf("claimErr RunOnce = (%d, %v), want (0, claim error)", n, err)
			}
			view, ok := state.InspectJob(ext, key, id, base)
			if !ok || view.State != "pending" || view.Attempts != 0 {
				rt.Fatalf("claimErr job = (%+v, %v), want pending 0 attempts", view, ok)
			}
		case "settleErr":
			if n != 1 || !errors.Is(err, store.settleErr) {
				rt.Fatalf("settleErr RunOnce = (%d, %v), want (1, settle error)", n, err)
			}
			view, ok := state.InspectJob(ext, key, id, base)
			if !ok || view.State != "leased" || view.Attempts != 1 {
				rt.Fatalf("settleErr job = (%+v, %v), want leased 1 attempt", view, ok)
			}
		default:
			if n != 1 || err == nil {
				rt.Fatalf("targetErr RunOnce = (%d, %v), want (1, error)", n, err)
			}
			if runTarget.calls != 1 {
				rt.Fatalf("targetErr calls = %d, want 1", runTarget.calls)
			}
			view, ok := state.InspectJob(ext, key, id, base)
			if !ok || view.State != "unknown" || view.Attempts != 1 {
				rt.Fatalf("targetErr job = (%+v, %v), want unknown 1 attempt", view, ok)
			}
		}
	})
}

// NewQueueDeclaration accepts only bounded extension/key names and lease and
// concurrency ranges, defaults zero values, rejects non-hub targets fail-closed
// and returns the zero declaration on error.
func TestRapidQueueDeclarationBounds(t *testing.T) {
	validExts := []contract.ModuleExtensionID{"ext-a", "q1", "a-b_c", contract.ModuleExtensionID(strings.Repeat("a", contract.ExtensionIDMost))}
	invalidExts := []contract.ModuleExtensionID{"", "-bad", "Bad", "a b", contract.ModuleExtensionID(strings.Repeat("a", contract.ExtensionIDMost+1))}
	validKeys := []string{"queue/jobs", "a", "A.b-c_1/x", strings.Repeat("k", extension.StorageKeyMost)}
	invalidKeys := []string{"", "/abs", "end/", "a//b", "a/../b", "a b", "/", strings.Repeat("k", extension.StorageKeyMost+1)}
	rapid.Check(t, func(rt *rapid.T) {
		var ext contract.ModuleExtensionID
		if rapid.Bool().Draw(rt, "valid_ext") {
			ext = rapid.SampledFrom(validExts).Draw(rt, "ext")
		} else {
			ext = rapid.SampledFrom(invalidExts).Draw(rt, "bad_ext")
		}
		var key string
		if rapid.Bool().Draw(rt, "valid_key") {
			key = rapid.SampledFrom(validKeys).Draw(rt, "key")
		} else {
			key = rapid.SampledFrom(invalidKeys).Draw(rt, "bad_key")
		}
		dispatch := rapid.Bool().Draw(rt, "dispatch")
		lease := rapid.SampledFrom([]int{-1, 0, 1, jobrunner.DefaultLeaseSeconds, jobrunner.MaxLeaseSeconds, jobrunner.MaxLeaseSeconds + 1, 9999}).Draw(rt, "lease")
		conc := rapid.SampledFrom([]int{-1, 0, 1, jobrunner.DefaultMaxConcurrency, jobrunner.MaxQueueConcurrency, jobrunner.MaxQueueConcurrency + 1, 9}).Draw(rt, "concurrency")
		target := rapid.SampledFrom([]string{"", jobrunner.TargetHubOnCall, "node", "hub_on_call ", "machine"}).Draw(rt, "target")

		decl, err := jobrunner.NewQueueDeclaration(ext, key, dispatch, lease, conc, target)
		var wantErr error
		normalizedTarget := target
		if normalizedTarget == "" {
			normalizedTarget = jobrunner.TargetHubOnCall
		}
		normalizedLease := lease
		if normalizedLease == 0 {
			normalizedLease = jobrunner.DefaultLeaseSeconds
		}
		normalizedConc := conc
		if normalizedConc == 0 {
			normalizedConc = jobrunner.DefaultMaxConcurrency
		}
		switch {
		case !ext.Valid() || !extension.ValidStorageKey(key):
			wantErr = jobrunner.ErrInvalidQueue
		case normalizedTarget != jobrunner.TargetHubOnCall:
			wantErr = jobrunner.ErrUnsupportedTarget
		case normalizedLease < 1 || normalizedLease > jobrunner.MaxLeaseSeconds:
			wantErr = jobrunner.ErrInvalidQueue
		case normalizedConc < 1 || normalizedConc > jobrunner.MaxQueueConcurrency:
			wantErr = jobrunner.ErrInvalidQueue
		}
		if wantErr != nil {
			if !errors.Is(err, wantErr) {
				rt.Fatalf("NewQueueDeclaration(ext=%q,key=%q,lease=%d,conc=%d,target=%q) error = %v, want %v",
					ext, key, lease, conc, target, err, wantErr)
			}
			if decl != (jobrunner.QueueDeclaration{}) {
				rt.Fatalf("failed declaration returned %+v, want zero", decl)
			}
			return
		}
		if err != nil {
			rt.Fatalf("NewQueueDeclaration error = %v, want nil", err)
		}
		if decl.Extension() != ext || decl.Key() != key || decl.Dispatch() != dispatch ||
			decl.LeaseSeconds() != normalizedLease || decl.MaxConcurrency() != normalizedConc || decl.Target() != normalizedTarget {
			rt.Fatalf("declaration = (%q,%q,%v,%d,%d,%q), want normalized values", decl.Extension(), decl.Key(), decl.Dispatch(), decl.LeaseSeconds(), decl.MaxConcurrency(), decl.Target())
		}
	})
}

// Concurrent bursts of SetEnabled, EnableExtension, DisableExtension and
// RemoveExtension must never leave Runner's enabled/generations map out of sync
// with hostmodule.Guard.
func TestRapidLifecycleGuardConsistency(t *testing.T) {
	ext := contract.ModuleExtensionID("rapid-guard-ext")
	const key = "queue/rapid-guard"
	ctx := context.Background()

	rapid.Check(t, func(rt *rapid.T) {
		clock := newRapidJRClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
		store := jobrunner.NewStateStore()
		target := newRapidJRTarget(nil)
		runner := jobrunner.NewRunner(store, target, jobrunner.WithClock(clock.Now), jobrunner.WithOwner("rapid-guard-mgr"))

		hasPending := false
		jobSeq := 0
		rounds := rapid.IntRange(4, 14).Draw(rt, "rounds")
		for round := 0; round < rounds; round++ {
			rapidJRDeclare(rt, runner, ext, key, true, 30, 1)
			if !hasPending {
				now := clock.Advance(time.Second)
				jobSeq++
				if _, err := store.Enqueue(ctx, ext, key, fmt.Sprintf("ack-%d", jobSeq), []byte("ok"), now.UnixMilli(), now); err != nil {
					rt.Fatalf("round %d Enqueue(): %v", round, err)
				}
				hasPending = true
			}

			burst := rapid.IntRange(2, 5).Draw(rt, fmt.Sprintf("burst_%d", round))
			ops := make([]int, burst)
			for j := 0; j < burst; j++ {
				ops[j] = rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("op_%d_%d", round, j))
			}

			start := make(chan struct{})
			var wg sync.WaitGroup
			for _, op := range ops {
				wg.Add(1)
				go func(op int) {
					defer wg.Done()
					<-start
					switch op {
					case 0:
						runner.SetEnabled(true)
					case 1:
						runner.SetEnabled(false)
					case 2:
						_, _ = runner.EnableExtension(ext)
					case 3:
						runner.DisableExtension(ext)
					case 4:
						runner.RemoveExtension(ext)
					}
				}(op)
			}
			close(start)
			wg.Wait()

			_, hasWake, err := runner.NextWake(ctx)
			if err != nil {
				rt.Fatalf("round %d NextWake(): %v", round, err)
			}
			n, err := runner.RunOnce(ctx)
			if err != nil {
				rt.Fatalf("round %d RunOnce(): %v", round, err)
			}
			if !runner.Enabled() {
				if hasWake || n != 0 {
					rt.Fatalf("round %d disabled runner had hasWake=%v dispatched=%d", round, hasWake, n)
				}
				if _, err := runner.EnableExtension(ext); !errors.Is(err, jobrunner.ErrRunnerDisabled) {
					rt.Fatalf("round %d disabled runner EnableExtension() = %v, want ErrRunnerDisabled", round, err)
				}
				continue
			}
			if hasWake {
				if n != 1 {
					rt.Fatalf("round %d runner hasWake=true but RunOnce dispatched %d jobs (guard desync)", round, n)
				}
				hasPending = false
			} else if n != 0 {
				rt.Fatalf("round %d runner hasWake=false but RunOnce dispatched %d jobs", round, n)
			}
			if _, err := runner.EnableExtension(ext); errors.Is(err, hmguard.ErrDisabled) {
				rt.Fatalf("round %d runner.Enabled()==true but EnableExtension returned guard ErrDisabled", round)
			} else if err != nil {
				rt.Fatalf("round %d EnableExtension() error = %v", round, err)
			}
		}
	})
}
