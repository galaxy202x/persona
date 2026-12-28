package main

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
)

type curationConcurrencyProbe struct {
	inflight atomic.Int32
	peak     atomic.Int32
	entered  chan struct{}
	release  <-chan struct{}
	during   func()
}

func (p *curationConcurrencyProbe) Complete(ctx context.Context, _ model.Request) (model.Response, error) {
	n := p.inflight.Add(1)
	defer p.inflight.Add(-1)
	for {
		old := p.peak.Load()
		if n <= old || p.peak.CompareAndSwap(old, n) {
			break
		}
	}
	if p.entered != nil {
		select {
		case p.entered <- struct{}{}:
		default:
		}
	}
	if p.during != nil {
		p.during()
	}
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	}
	return model.Response{}, nil
}

func newCurationLimitApp(t *testing.T) *app {
	t.Helper()
	a := &app{c: &curate.Curator{Cfg: curate.Defaults()}}
	if err := a.UpdateConfig([]byte(`{"curation_concurrency":1}`)); err != nil {
		t.Fatal(err)
	}
	if got := a.cfg().CurationConcurrency; got != 1 {
		t.Fatalf("updated curation concurrency = %d, want 1", got)
	}
	return a
}

func TestCurationLimitOneIncludesRetriedAttempts(t *testing.T) {
	a := newCurationLimitApp(t)
	shared := &model.Limiter{Concurrent: model.LimitConcurrent}
	entered := make(chan struct{}, 32)
	release := make(chan struct{})
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(release) }) }
	defer unblock()
	probe := &curationConcurrencyProbe{entered: entered, release: release}
	limited := model.Limited{Model: probe, Limit: shared}
	ctx := a.withCurationLimit(context.Background())

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for attempt := 0; attempt < 2; attempt++ { // every failed attempt is another Complete
				if _, err := limited.Complete(ctx, model.Request{}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		unblock()
		wg.Wait()
		t.Fatal("curation call did not start")
	}
	select {
	case <-entered:
		unblock()
		wg.Wait()
		t.Fatal("a second curation call started while the first was still in flight")
	case <-time.After(150 * time.Millisecond):
	}
	unblock()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if peak := probe.peak.Load(); peak != 1 {
		t.Fatalf("peak curation model calls = %d, want 1", peak)
	}
}

func TestFastPathDoesNotInheritCurationGate(t *testing.T) {
	a := newCurationLimitApp(t)
	shared := &model.Limiter{Concurrent: model.LimitConcurrent}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(release) }) }
	defer unblock()
	curationProbe := &curationConcurrencyProbe{entered: entered, release: release}
	curationModel := model.Limited{Model: curationProbe, Limit: shared}
	curationCtx := a.withCurationLimit(context.Background())
	curationDone := make(chan error, 1)
	go func() {
		_, err := curationModel.Complete(curationCtx, model.Request{})
		curationDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		unblock()
		t.Fatal("curation call did not start")
	}

	fastProbe := &curationConcurrencyProbe{}
	fastModel := model.Limited{Model: fastProbe, Limit: shared}
	a.fastRun = func(ctx context.Context) error {
		_, err := fastModel.Complete(ctx, model.Request{})
		return err
	}
	fastCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.executeFast(fastCtx); err != nil {
		unblock()
		<-curationDone
		t.Fatalf("fast path waited behind the curation gate: %v", err)
	}
	unblock()
	if err := <-curationDone; err != nil {
		t.Fatal(err)
	}
}

type startPeakModel struct {
	opsMockModel
	inflight atomic.Int32
	peak     atomic.Int32
	entered  chan struct{}
	release  chan struct{}
}

func (m *startPeakModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	if r.Step != "merge" {
		return m.opsMockModel.Complete(ctx, r)
	}
	n := m.inflight.Add(1)
	defer m.inflight.Add(-1)
	for {
		old := m.peak.Load()
		if n <= old || m.peak.CompareAndSwap(old, n) {
			break
		}
	}
	select {
	case m.entered <- struct{}{}:
	default:
	}
	select {
	case <-m.release:
	case <-ctx.Done():
		return model.Response{}, ctx.Err()
	}
	return m.opsMockModel.Complete(ctx, r)
}

// TestStartAppliesCurationLimit enters the real start/RunWeekly path. Workers is
// deliberately wider than the setting so removing the pass gate makes merge
// calls overlap immediately.
func TestStartAppliesCurationLimit(t *testing.T) {
	a, st := toolApp(t)
	now := time.Date(2026, 11, 9, 6, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.UpdateConfig(func(cfg *curate.Config) {
		cfg.DailyAt = ""
		cfg.WeeklyAt = "05:30"
		cfg.FastMinutes = 0
		cfg.BackfillDays = 0
		cfg.CurationConcurrency = 1
	})
	a.c.SetWorkers(model.LimitConcurrent)
	a.c.Live = &curate.Live{}
	a.c.PostWeekly = &curate.PostWeeklyHooks{
		LedgerMap: func(context.Context, string) error { return nil },
		PortraitRefresh: func(context.Context, string) error {
			return nil
		},
	}

	st.Lock()
	for p := 0; p < 7; p++ {
		person := fmt.Sprintf("person:sample-%02d", p)
		for j := 0; j < 2; j++ {
			id := fmt.Sprintf("sample-entry-%d-%d", p, j)
			st.S.Entries[id] = &entry.Entry{
				ID: id, Facet: entry.People, Grain: entry.Class, Type: "collab", Person: person,
				Text: fmt.Sprintf("synthetic weekly note %02d-%d", p, j), Status: entry.Stable, StatusAt: "2026-11-04",
				Origin: entry.Behavior, Count: 3, First: "2026-11-02", Last: "2026-11-04", Updated: "2026-11-04T00:00:00Z",
				ActiveDays: []string{"2026-11-02", "2026-11-03", "2026-11-04"},
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/sample", Day: "2026-11-04",
					Who: entry.WhoSelf, Quote: "synthetic quote",
				}},
			}
		}
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	a.c.Publish()
	st.Unlock()

	release := make(chan struct{})
	probe := &startPeakModel{entered: make(chan struct{}, 32), release: release}
	shared := &model.Limiter{Concurrent: model.LimitConcurrent, PerMinute: 1000}
	a.c.Model = model.Limited{Model: probe, Limit: shared}

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	if !a.start(ctx, "weekly", "2026-W45") {
		t.Fatal("start refused the weekly pass")
	}
	select {
	case <-probe.entered:
	case <-time.After(30 * time.Second):
		close(release)
		cancel()
		t.Fatal("weekly pass did not reach a merge model call")
	}
	parallel := false
	select {
	case <-probe.entered:
		parallel = true
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	waitUntilIdle(t, a, 45*time.Second)
	if parallel {
		t.Fatal("a second merge call started through start() while the first was in flight")
	}
	if peak := probe.peak.Load(); peak != 1 {
		t.Fatalf("peak merge model calls through start() = %d, want 1", peak)
	}
	a.mu.Lock()
	lastErr := a.lastErr
	a.mu.Unlock()
	if lastErr != "" {
		t.Fatalf("weekly pass error: %s", lastErr)
	}
}

func TestNestedModelGatesRemainActive(t *testing.T) {
	first := &model.Limiter{}
	first.SetGateConcurrency(1)
	second := &model.Limiter{}
	second.SetGateConcurrency(1)
	ctx := model.WithGate(context.Background(), first)
	ctx = model.WithGate(ctx, second)
	shared := &model.Limiter{Concurrent: model.LimitConcurrent, PerMinute: 100}
	var firstOut, secondOut int
	probe := &curationConcurrencyProbe{during: func() {
		firstOut, _, _ = first.Stats()
		secondOut, _, _ = second.Stats()
	}}
	if _, err := (model.Limited{Model: probe, Limit: shared}).Complete(ctx, model.Request{}); err != nil {
		t.Fatal(err)
	}
	if firstOut != 1 || secondOut != 1 {
		t.Fatalf("nested gates active during call = (%d, %d), want (1, 1)", firstOut, secondOut)
	}
	for name, lim := range map[string]*model.Limiter{"first": first, "second": second} {
		if out, _, _ := lim.Stats(); out != 0 {
			t.Fatalf("%s gate still holds %d turns after the call", name, out)
		}
	}
}
