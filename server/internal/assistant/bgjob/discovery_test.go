package bgjob

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/bgjob/model/modeladapt"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

type discoveryFleet struct {
	*reconcileFixture
	providers []string
}

func (f *discoveryFleet) JobProviders() []string { return f.providers }

func (f *reconcileFixture) SupervisedJobByDedupKey(_ context.Context, key string) (w.Job, error) {
	for _, j := range f.jobs {
		if j.DedupKey == key {
			return j, nil
		}
	}
	return w.Job{}, pgx.ErrNoRows
}

func discoveryModule(f *reconcileFixture, providers ...string) *Module {
	fleet := &discoveryFleet{reconcileFixture: f, providers: providers}
	var binding Binding
	binding.Bind(fleet)
	m := New(f, f)
	m.extensions = &binding
	return &m
}

func TestLongRunningDiscoveryEnrollsOnceAndPreservesExistingRows(t *testing.T) {
	now := time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC)
	f := newReconcileFixture()
	f.fixture.snapshots = []w.JobSnapshot{
		{JobKey: "job-a", State: w.StateRunning, LongRunning: true},
		{JobKey: "job-b", State: w.StateRunning},
	}
	m := discoveryModule(f, "alpha")
	m.discoverLongRunning(t.Context(), f, now)
	if len(f.jobs) != 1 || f.saves != 1 {
		t.Fatalf("declared line enrollment jobs=%d saves=%d", len(f.jobs), f.saves)
	}
	var created w.Job
	for _, j := range f.jobs {
		created = j
	}
	if created.ProbeKind != "extension_rpc" || created.ProbeTarget != "alpha" ||
		created.ProbeSpec.JobKey != "job-a" || created.SupervisorID != "bg" ||
		!created.Enabled || created.RequireCursorMove || created.ManagementMode != "managed" ||
		created.DedupKey == "" || !created.NextPollAt.Equal(now) {
		t.Fatalf("unexpected managed registration: %+v", created)
	}

	m.discoverNext = time.Time{}
	m.discoverLongRunning(t.Context(), f, now.Add(10*time.Minute))
	if len(f.jobs) != 1 || f.saves != 1 {
		t.Fatalf("duplicate enrollment jobs=%d saves=%d", len(f.jobs), f.saves)
	}

	probe := modeladapt.Registration(w.Job{ProbeKind: "extension_rpc", ProbeTarget: "alpha",
		ProbeSpec: w.ProbeSpec{JobKey: "job-disabled"}})
	disabled := w.Job{ID: "existing", DedupKey: probe.DedupKey, Enabled: false, Revision: 2}
	f.jobs[string(disabled.ID)] = disabled
	m.ensureLongRunningJob(t.Context(), f, f, "alpha", "job-disabled", "bg", now)
	if got := f.jobs[string(disabled.ID)]; got.Enabled || got.Revision != 2 {
		t.Fatalf("existing disabled row was changed: %+v", got)
	}
}

func TestLongRunningDiscoverySkipsUnroutableOwner(t *testing.T) {
	now := time.Date(2030, 2, 3, 11, 0, 0, 0, time.UTC)
	f := newReconcileFixture()
	f.profile = ownerProfile{}
	f.fixture.snapshots = []w.JobSnapshot{{JobKey: "job-a", State: w.StateRunning, LongRunning: true}}
	m := discoveryModule(f, "alpha")
	m.discoverLongRunning(t.Context(), f, now)
	if len(f.jobs) != 0 || f.saves != 0 {
		t.Fatalf("unroutable line was enrolled: jobs=%d saves=%d", len(f.jobs), f.saves)
	}
}

func TestDiscoveryLateBindingAndInvalidKeys(t *testing.T) {
	f := newReconcileFixture()
	var b Binding
	m := WithExtensions(f, &b, f)
	now := time.Now()
	m.discoverLongRunning(t.Context(), f, now)
	if !m.discoverNext.IsZero() || m.rates == nil {
		t.Fatal("unbound scan consumed interval or tracker missing")
	}
	f.fixture.snapshots = []w.JobSnapshot{{JobKey: "bad|key", LongRunning: true}, {JobKey: " padded", LongRunning: true}, {JobKey: "valid", LongRunning: true}}
	b.Bind(&discoveryFleet{reconcileFixture: f, providers: []string{"alpha"}})
	m.discoverLongRunning(t.Context(), f, now.Add(time.Second))
	if len(f.jobs) != 1 {
		t.Fatalf("jobs: %+v", f.jobs)
	}
	for _, j := range f.jobs {
		if j.ProbeSpec.JobKey != "valid" {
			t.Fatal("invalid job key admitted")
		}
	}
}

// routedFixture routes the background supervisor as the assistant does, which asks the hub's device list whether its
// computer is there: online is the answer (a failed read counts as offline), deviceReads how often it was asked.
type routedFixture struct {
	*reconcileFixture
	online      bool
	deviceReads int
}

func (f *routedFixture) JobRoute(ctx context.Context, id string) (string, string, bool, bool) {
	if id != "" && id != f.profile.Main {
		f.deviceReads++
		f.eligible[id] = f.online
	}
	return f.reconcileFixture.JobRoute(ctx, id)
}

// routedDiscovery is a module on a routedFixture with no provider yet; the jobs its providers declare are apart from
// the history's sources, of which there are none.
func routedDiscovery(t *testing.T) (*Module, *routedFixture, *discoveryFleet) {
	t.Helper()
	f := &routedFixture{reconcileFixture: newReconcileFixture(), online: true}
	fleet := &discoveryFleet{reconcileFixture: f.reconcileFixture}
	var b Binding
	b.Bind(fleet)
	m := WithExtensions(f, &b, &fixture{snapshots: []w.JobSnapshot{}})
	return &m, f, fleet
}

func (f *routedFixture) declare(jobs ...string) {
	f.fixture.snapshots = nil
	for _, key := range jobs {
		f.fixture.snapshots = append(f.fixture.snapshots, w.JobSnapshot{JobKey: key, State: w.StateRunning, LongRunning: true})
	}
}

func (f *routedFixture) owner(jobKey string) string {
	for _, j := range f.jobs {
		if j.ProbeSpec.JobKey == jobKey {
			return string(j.SupervisorID)
		}
	}
	return ""
}

func TestRoundWithoutProvidersNeverAsksForDevices(t *testing.T) {
	m, f, fleet := routedDiscovery(t)
	now := time.Date(2030, 2, 3, 12, 0, 0, 0, time.UTC)
	for range 5 {
		now = now.Add(5 * time.Second)
		m.round(t.Context(), nil, now, false)
	}
	if f.deviceReads != 0 || !m.discoverNext.IsZero() || f.saves != 0 {
		t.Fatalf("idle rounds: %d device reads, next discovery %v, %d saves", f.deviceReads, m.discoverNext, f.saves)
	}

	// Those rounds used up no discovery period: the first provider is looked at in the very next one.
	fleet.providers = []string{"alpha"}
	f.declare("job-a")
	now = now.Add(5 * time.Second)
	m.round(t.Context(), nil, now, false)
	if f.deviceReads != 1 || f.owner("job-a") != "bg" || !m.discoverNext.Equal(now.Add(discoveryInterval)) {
		t.Fatalf("first provider: %d device reads, owner %q, next discovery %v", f.deviceReads, f.owner("job-a"), m.discoverNext)
	}
	m.round(t.Context(), nil, now.Add(5*time.Second), false)
	if f.deviceReads != 1 {
		t.Fatalf("a round within the discovery period asked for devices: %d reads", f.deviceReads)
	}
}

func TestDiscoveryDecidesTheOwnerOnTheDevicesOfItsOwnRound(t *testing.T) {
	m, f, fleet := routedDiscovery(t)
	fleet.providers = []string{"alpha"}
	now := time.Date(2030, 2, 3, 13, 0, 0, 0, time.UTC)
	for i, step := range []struct {
		job    string
		online bool
		owner  string
	}{{"job-a", true, "bg"}, {"job-b", false, "main"}, {"job-c", true, "bg"}} {
		f.online = step.online
		f.declare(step.job)
		m.discoverLongRunning(t.Context(), f, now)
		if got := f.owner(step.job); got != step.owner || f.deviceReads != i+1 {
			t.Fatalf("%s with the supervisor's computer online %t: owner %q, want %q; %d device reads, want %d",
				step.job, step.online, got, step.owner, f.deviceReads, i+1)
		}
		now = now.Add(discoveryInterval)
	}

	// A line nobody can own uses up no discovery period: the next round asks again, and enrolls it once somebody can.
	f.profile.Main, f.online = "", false
	f.declare("job-d")
	next := m.discoverNext
	m.discoverLongRunning(t.Context(), f, now)
	if f.owner("job-d") != "" || !m.discoverNext.Equal(next) || f.deviceReads != 4 {
		t.Fatalf("unroutable line: owner %q, next discovery %v, %d device reads", f.owner("job-d"), m.discoverNext, f.deviceReads)
	}
	f.online = true
	m.discoverLongRunning(t.Context(), f, now.Add(5*time.Second))
	if f.owner("job-d") != "bg" || f.deviceReads != 5 {
		t.Fatalf("routable again: owner %q, %d device reads", f.owner("job-d"), f.deviceReads)
	}
}
