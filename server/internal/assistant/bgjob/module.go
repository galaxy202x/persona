// Package bgjob monitors explicitly registered jobs and hands decisions to
// the assistant's durable supervision outbox.
//
//persona:layer application
package bgjob

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/bgjob/model/modeladapt"
	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

const (
	Alert     = "bg_job_alert"
	Escalated = "bg_job_escalated"
	Completed = "bg_job_completed"
)

type Store interface {
	Setting(context.Context, string, any) (bool, error)
	SupervisedJobsWritable(context.Context) error
	DueSupervisedJobs(context.Context, time.Time, string, string, string) ([]w.Job, error)
	SupervisorJobs(context.Context, w.SupervisorID) ([]w.Job, error)
	SupervisedJob(context.Context, w.JobID) (w.Job, error)
	SaveSupervisedJob(context.Context, w.Job) error
}

type Host interface {
	JobStore() Store
	JobReady(context.Context) bool
	JobCaller(context.Context) w.Caller
	JobRoute(context.Context, string) (main, parent string, private, toolAllowed bool)
	JobSignal(string, string, w.Wake) bool
	JobLink(context.Context, string, string) string
	Logf(string, ...any)
}

// Source is a trusted task source registered internally with the watcher.
// The source owns its persisted probe identity, enumerated observations, wake
// stream and the title used for rows the reconciler creates. The watcher runs
// the same observation, identity and reconciliation rules for every source;
// it never names a source itself.
type Source interface {
	JobIdentity() (kind, target string)
	JobSnapshots(context.Context) []w.JobSnapshot
	JobWakes() <-chan string
	JobTitle(key string) string
}

type wakeScope struct {
	kind, target, key string
}

// probeID is the persisted probe identity pair used to index registered
// sources and per-round snapshot caches.
type probeID struct {
	kind, target string
}

type Module struct {
	host        Host
	sources     []Source
	sourceIndex map[probeID]Source
	extensions  *Binding

	// Reconciliation is accessed only by the module loop and its sequential
	// test calls, so it needs no separate lock.
	reconcileLast time.Time
	missingSince  map[string]time.Time
	lastCoverage  string

	rates        *rateTracker
	discoverNext time.Time
}

func New(h Host, sources ...Source) Module {
	return Module{host: h, sources: sources, sourceIndex: indexSources(sources), rates: &rateTracker{}}
}
func (Module) Name() seam.ModuleName { return seam.NewModuleName("background-jobs") }
func (m Module) Register(k seam.Kernel) {
	k.Loop(seam.NewLoopName("bg-job-watch"), m.loop)
	for _, name := range []string{"bgjob_register", "bgjob_update", "bgjob_status", "bgjob_ack"} {
		k.Tool(seam.NewTool(name, func(ctx context.Context, args json.RawMessage) (string, error) { return m.call(ctx, name, args) }))
	}
}

func indexSources(sources []Source) map[probeID]Source {
	index := make(map[probeID]Source, len(sources))
	for _, src := range sources {
		kind, target := src.JobIdentity()
		index[probeID{kind: kind, target: target}] = src
	}
	return index
}

func (m Module) sourceFor(kind, target string) Source {
	return m.sourceIndex[probeID{kind: kind, target: target}]
}

func muted(ctx context.Context, st Store) bool {
	if os.Getenv("PERSONA_BGJOB_OFF") == "1" {
		return true
	}
	var off bool
	_, err := st.Setting(ctx, "assistant.bgjob.kill", &off)
	return err != nil || off
}

func (m *Module) loop(ctx context.Context) {
	start := time.Now()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	wakes := m.wakeEvents(ctx)
	var scope *wakeScope
	for ctx.Err() == nil {
		m.round(ctx, scope, time.Now(), time.Since(start) < 45*time.Second)
		var hints <-chan w.JobHint
		e := m.probes()
		if e != nil {
			hints = e.JobHints()
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			scope = nil
		case event := <-wakes:
			scope = &event
		case hint := <-hints:
			m.drain(ctx, hint, hints, e)
			scope = nil
		}
	}
}

// wakeEvents labels each source key with its source identity and fans every
// source wake stream into one channel the loop selects on.
func (m Module) wakeEvents(ctx context.Context) <-chan wakeScope {
	out := make(chan wakeScope, max(1, len(m.sources)*8))
	for _, src := range m.sources {
		kind, target := src.JobIdentity()
		go func() {
			ch := src.JobWakes()
			for {
				select {
				case <-ctx.Done():
					return
				case key, ok := <-ch:
					if !ok {
						return
					}
					select {
					case out <- wakeScope{kind: kind, target: target, key: key}:
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}
	return out
}

func (m *Module) round(ctx context.Context, scope *wakeScope, now time.Time, grace bool) {
	st := m.host.JobStore()
	if st == nil || !m.host.JobReady(ctx) || st.SupervisedJobsWritable(ctx) != nil {
		return
	}
	m.reconcileSources(ctx, st, now, scope != nil)
	m.discoverLongRunning(ctx, st, now)
	var kind, target, key string
	if scope != nil {
		kind, target, key = scope.kind, scope.target, scope.key
	}
	jobs, err := st.DueSupervisedJobs(ctx, now, kind, target, key)
	if err != nil {
		m.host.Logf("background job scan: %v", err)
		return
	}
	if len(jobs) == 0 {
		return
	}
	batch := newRoundReads(m.probes(), jobs)
	samples := map[probeID][]w.JobSnapshot{}
	for _, j := range jobs {
		if ctx.Err() != nil {
			return
		}
		// A rolling downgrade must leave registrations from a newer probe alone.
		if j.ProbeKind == "extension_rpc" || j.ProbeKind == "extension_read_tool" {
			if batch.provider != nil {
				if err := m.poll(ctx, st, j, nil, nil, now, grace, batch); err != nil {
					m.host.Logf("extension job %s: %v", j.ID, err)
				}
			}
			continue
		}
		src := m.sourceFor(j.ProbeKind, j.ProbeTarget)
		if src == nil {
			continue
		}
		identity := probeID{kind: j.ProbeKind, target: j.ProbeTarget}
		if j.ObservedState != w.StateCompleted {
			if _, ok := samples[identity]; !ok {
				samples[identity] = m.readSnapshots(ctx, src)
			}
		}
		if err := m.poll(ctx, st, j, src, samples[identity], now, grace, batch); err != nil {
			m.host.Logf("background job %s: %v", j.ID, err)
		}
	}
}

func (m Module) readSnapshots(ctx context.Context, src Source) []w.JobSnapshot {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return src.JobSnapshots(ctx)
}

func sample(samples []w.JobSnapshot, source string) (w.JobSnapshot, bool) {
	for _, s := range samples {
		if s.JobKey == source || s.JobKey == "" && s.State == w.StateUnavailable {
			return s, true
		}
	}
	return w.JobSnapshot{}, false
}

// persist before dispatch, then record only durable admissions. A crash
// between the two retries the same episode and reminder fingerprint.
func (m *Module) poll(ctx context.Context, st Store, j w.Job, src Source, samples []w.JobSnapshot, now time.Time, grace bool, batch *roundReads) error {
	if !j.Enabled {
		return nil
	}
	j.UpdatedAt = now
	main, parent, private, toolAllowed := m.host.JobRoute(ctx, string(j.SupervisorID))
	if j.ObservedState != w.StateCompleted {
		if j.ProbeKind == "extension_read_tool" && !toolAllowed {
			j.Enabled = false
			return st.SaveSupervisedJob(ctx, j)
		}
		var readErr error
		observe := func(retry bool) (w.JobSnapshot, bool) {
			if j.ProbeKind != "builtin" {
				var s w.JobSnapshot
				s, readErr = batch.read(ctx, j, retry)
				return s, readErr == nil
			}
			if retry && src != nil {
				samples = m.readSnapshots(ctx, src)
			}
			return sample(samples, j.ProbeSpec.Source)
		}
		s, ok := observe(false)
		// Re-read an unexpected stop immediately under the short deadline.
		// Always re-read before escalation, even on a stop hint.
		urgent := s.State == w.StateWaitingConfirmation || s.State == w.StateFailed || s.State == w.StatePaused
		if ok && (urgent && s.State != j.ObservedState || modeladapt.Plan(j, main, parent, private).Escalate) {
			s, ok = observe(true)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var backoff interface{ RetryAfter() time.Time }
		if !ok {
			if errors.As(readErr, &backoff) {
				// Three extension timeouts affect every job sharing the gate.
				// Preserve an existing episode and allow escalation during cooldown.
				if !grace {
					j.ConsecutiveProbeErr = max(3, j.ConsecutiveProbeErr)
				}
			} else if !grace {
				j.ConsecutiveProbeErr++
			}
			if j.ConsecutiveProbeErr < 3 {
				j.LastPolledAt = &now
				j.NextPollAt = now.Add(time.Duration(j.PollIntervalSec) * time.Second)
				return st.SaveSupervisedJob(ctx, j)
			}
			s = w.JobSnapshot{State: w.StateProbeError, ReasonCode: "probe_error"}
		} else {
			j.ConsecutiveProbeErr = 0
		}
		if s.State == w.StateRunning {
			latched := ok && throughputEpisodeLatched(j)
			var rateDegraded, rateHold, workAdvanced bool
			switch {
			case !ok:
			case grace:
				rateHold = latched
			default:
				if m.rates == nil {
					m.rates = &rateTracker{}
				}
				verdict := m.rates.observeJob(&j, s, now)
				rateDegraded, rateHold, workAdvanced = verdict.degraded, verdict.hold, verdict.advanced
			}
			j = modeladapt.ObserveWithRate(j, s, rateDegraded, rateHold, workAdvanced)
		} else {
			if m.rates != nil {
				m.rates.inactive(j.ID, s.State)
			}
			if grace {
				j = modeladapt.ObserveStartup(j, s)
			} else {
				j = modeladapt.Observe(j, s)
			}
			if !throughputEpisodeLatched(j) {
				j.ProbeSpec.HealthyRate = 0
			}
		}
		if backoff != nil {
			scheduleRetry(&j, backoff.RetryAfter())
		}
	} else {
		j.NextPollAt = now.Add(time.Minute)
	}
	if err := st.SaveSupervisedJob(ctx, j); err != nil {
		return err
	}
	j.Revision++
	if j.Shadow || muted(ctx, st) || !m.host.JobReady(ctx) {
		return nil
	}
	plan := modeladapt.Plan(j, main, parent, private)
	wake := w.Wake{JobID: j.ID, Supervisor: j.SupervisorID, AlertState: j.AlertState, IncidentSeq: j.IncidentSeq, ReasonCode: j.ReasonCode, Reminder: j.NotifyCount}
	send := func(kind, to string) bool {
		if to == "" || st.SupervisedJobsWritable(ctx) != nil {
			return false
		}
		return m.host.JobSignal(kind, to, wake)
	}
	admitted := false
	if j.ObservedState == w.StateCompleted {
		if j.CompletedNotifiedAt == nil && send(Completed, string(j.SupervisorID)) {
			j.CompletedNotifiedAt = &now
			admitted = true
		}
	} else {
		if plan.Notify && send(Alert, string(j.SupervisorID)) {
			j.LastNotifiedAt = &now
			j.NotifyCount++
			admitted = true
		}
		if plan.Escalate {
			if plan.Hidden {
				wake.ReasonCode = ""
			}
			if send(Escalated, plan.Target) {
				j.EscalatedAt = &now
				admitted = true
			}
		}
	}
	if admitted {
		return st.SaveSupervisedJob(ctx, j)
	}
	return nil
}

var errUnavailable = errors.New("job_store_unavailable")
