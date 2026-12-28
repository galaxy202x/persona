package bgjob

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/bgjob/model/modeladapt"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

const (
	// reconcileEvery is the low-frequency safety net. Startup and wake-driven
	// rounds converge sooner; this also retries after a transient read error.
	reconcileEvery = 2 * time.Minute
	// removedSourceGrace avoids retiring a registration during a short config
	// reload or a temporarily partial source enumeration.
	removedSourceGrace = time.Hour
)

// probeJobStore is optional so existing lightweight Store fixtures and older
// manager implementations keep their current behavior.
type probeJobStore interface {
	SupervisedJobsByProbe(context.Context, string, string) ([]w.Job, error)
}

type ownerProfile struct {
	Main                 string `json:"main"`
	BackgroundSupervisor string `json:"background_supervisor"`
}

type reconcileCoverage struct {
	desired, registered, missing, disabled, duplicate, orphaned, unroutable int
}

// sourceIdentity is the full dedup identity of one source key. It mirrors the
// key modeladapt.Registration stores on every row.
func sourceIdentity(kind, target, source string) string {
	return modeladapt.Registration(w.Job{
		ProbeKind: kind, ProbeTarget: target,
		ProbeSpec: w.ProbeSpec{Source: source},
	}).DedupKey
}

// reconcileSources converges every registered source's keys and its existing
// rows without probing or validating current availability. An unavailable
// first sample is therefore registrable. It never resets an incident,
// acknowledgement, cursor or operator-tuned threshold.
func (m *Module) reconcileSources(ctx context.Context, st Store, now time.Time, forced ...bool) {
	rs, ok := st.(probeJobStore)
	force := len(forced) > 0 && forced[0]
	if !ok || len(m.sources) == 0 || !m.reconcileDue(now, force) {
		return
	}
	var profile ownerProfile
	if found, err := st.Setting(ctx, settings.ProfileKey, &profile); err != nil {
		m.host.Logf("background job reconcile: read ownership settings: %v", err)
		return
	} else if !found {
		profile = ownerProfile{}
	}
	main, _, _, _ := m.host.JobRoute(ctx, "")
	if profile.Main == "" {
		profile.Main = main
	}
	eligible := func(id string) bool {
		if id == "" {
			return false
		}
		if id == profile.Main {
			return true
		}
		_, _, private, _ := m.host.JobRoute(ctx, id)
		return !private
	}

	coverage := reconcileCoverage{}
	readsOK := true
	for _, src := range m.sources {
		kind, target := src.JobIdentity()
		snapshots := m.readSnapshots(ctx, src)
		if snapshots == nil {
			readsOK = false
			continue // A failed asset/extension read is not proof that sources vanished.
		}
		globalStop := len(snapshots) == 1 && snapshots[0].JobKey == "" &&
			snapshots[0].State == w.StateUnavailable && snapshots[0].Expected &&
			snapshots[0].ReasonCode == "intentional_stop"
		if len(snapshots) == 1 && snapshots[0].JobKey == "" && !globalStop {
			readsOK = false
			continue // The provider could not enumerate the configured sources.
		}
		jobs, err := rs.SupervisedJobsByProbe(ctx, kind, target)
		if err != nil {
			m.host.Logf("background job reconcile: read registrations: %v", err)
			readsOK = false
			continue
		}
		coverage.registered += len(jobs)
		m.reconcileOneSource(ctx, st, src, kind, target, snapshots, jobs, now, profile, eligible, globalStop, &coverage)
	}
	// Only complete desired, registration and ownership reads earn the
	// periodic throttle or a coverage log; any failed read retries on the next
	// round without recording partial numbers.
	if readsOK {
		m.reconcileLast = now
		m.logCoverage(coverage)
	}
}

func (m *Module) reconcileOneSource(
	ctx context.Context, st Store, src Source, kind, target string,
	snapshots []w.JobSnapshot, jobs []w.Job, now time.Time,
	profile ownerProfile, eligible func(string) bool, globalStop bool,
	coverage *reconcileCoverage,
) {
	byIdentity := make(map[string][]w.Job)
	for _, j := range jobs {
		key := j.DedupKey
		if key == "" {
			key = sourceIdentity(j.ProbeKind, j.ProbeTarget, j.ProbeSpec.Source)
		}
		byIdentity[key] = append(byIdentity[key], j)
		if !j.Enabled && j.ObservedState != w.StateCompleted {
			coverage.disabled++
		}
	}
	desired := make(map[string]w.JobSnapshot, len(snapshots))
	for _, s := range snapshots {
		if s.JobKey != "" {
			desired[sourceIdentity(kind, target, s.JobKey)] = s
		}
	}
	coverage.desired += len(desired)
	seen := make(map[string]bool, len(desired))

	for key, snapshot := range desired {
		seen[key] = true
		source := snapshot.JobKey
		candidates := byIdentity[key]
		active := make([]w.Job, 0, len(candidates))
		for _, j := range candidates {
			if j.ObservedState != w.StateCompleted {
				active = append(active, j)
			}
		}
		if len(active) > 1 {
			coverage.duplicate++
			continue
		}
		if len(candidates) == 0 {
			coverage.missing++
			owner := resolveJobOwner("", "managed", "", profile.BackgroundSupervisor, profile.Main, eligible)
			if owner == "" {
				coverage.unroutable++
				continue
			}
			if err := m.createSourceJob(ctx, st, src, source, owner, now); err != nil {
				m.host.Logf("background job reconcile: create source registration: %v", err)
			}
			continue
		}
		j := newestJob(candidates)
		if len(active) == 1 {
			j = active[0]
		}
		if j.ObservedState == w.StateCompleted {
			continue // Keep the completed row; never create a fresh row on every pass.
		}
		// The migration default labels pre-existing rows manual; both manual
		// and adopted preserve a valid current owner. adopted is the empty-mode
		// legacy shape seen by rolling managers and test fixtures.
		mode := j.ManagementMode
		if mode == "" {
			mode = "adopted"
		}
		owner := resolveJobOwner(j.OwnerBinding, mode, string(j.SupervisorID),
			profile.BackgroundSupervisor, profile.Main, eligible)
		if owner == "" {
			coverage.unroutable++
			continue
		}
		changed := j.ManagementMode == "" || string(j.SupervisorID) != owner
		if string(j.SupervisorID) != owner {
			m.transferOwner(&j, w.SupervisorID(owner), now)
		}
		if !j.Enabled && j.ReconcileSuspended {
			j.Enabled = true
			j.ReconcileSuspended = false
			j.NextPollAt = now
			changed = true
		} else if j.Enabled && j.ReconcileSuspended {
			j.ReconcileSuspended = false
			changed = true
		}
		if changed {
			j.ManagementMode = mode
			if j.UpdatedAt.IsZero() {
				j.UpdatedAt = now
			}
			if err := st.SaveSupervisedJob(ctx, j); err != nil {
				m.host.Logf("background job reconcile: adopt source registration: %v", err)
			}
		}
	}

	for key, candidates := range byIdentity {
		if seen[key] {
			delete(m.missingSince, key)
			continue
		}
		for _, j := range candidates {
			if j.ManagementMode != "managed" || j.ObservedState == w.StateCompleted {
				if j.ManagementMode != "managed" && j.ObservedState != w.StateCompleted && !globalStop {
					coverage.orphaned++
				}
				continue
			}
			if globalStop {
				m.suspendSourceJob(ctx, st, j, now)
				continue
			}
			first, ok := m.missingSince[key]
			if !ok {
				first = now
				if m.missingSince == nil {
					m.missingSince = map[string]time.Time{}
				}
				m.missingSince[key] = first
			}
			if now.Sub(first) >= removedSourceGrace {
				m.suspendSourceJob(ctx, st, j, now)
			}
		}
	}
}

func (m *Module) reconcileDue(now time.Time, force bool) bool {
	if !force && !m.reconcileLast.IsZero() && now.After(m.reconcileLast) && now.Sub(m.reconcileLast) < reconcileEvery {
		return false
	}
	return true
}

func resolveJobOwner(binding, mode, current, background, main string, eligible func(string) bool) string {
	if binding != "" && eligible(binding) {
		return binding
	}
	if mode == "managed" {
		switch {
		case eligible(background):
			return background
		case eligible(main):
			return main
		default:
			return ""
		}
	}
	if current != "" && eligible(current) {
		return current
	}
	if eligible(background) {
		return background
	}
	if eligible(main) {
		return main
	}
	return ""
}

func (m *Module) createSourceJob(ctx context.Context, st Store, src Source, source, owner string, now time.Time) error {
	kind, target := src.JobIdentity()
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	j := w.Job{
		ID: w.JobID("bgj_" + hex.EncodeToString(raw[:])), SupervisorID: w.SupervisorID(owner),
		Title: src.JobTitle(source), ProbeKind: kind, ProbeTarget: target,
		ProbeSpec: w.ProbeSpec{Source: source}, PollIntervalSec: 60, StepTimeoutSec: 900,
		MaxRestSec: 86400, EscalateAfterSec: 1800, RequireCursorMove: true, Enabled: true,
		ObservedState: w.StateUnknown, AlertState: "healthy", NextPollAt: now,
		CreatedAt: now, UpdatedAt: now, ManagementMode: "managed",
	}
	j = modeladapt.Registration(j)
	return st.SaveSupervisedJob(ctx, j)
}

// transferOwner changes routing only. Incident key/sequence/opening time,
// acknowledgement fields and escalation time stay untouched. Resetting the
// reminder count makes the current episode due once to the new recipient; the
// durable digest key includes the recipient, so this is a handover notice, not
// a newly opened incident.
func (m *Module) transferOwner(j *w.Job, owner w.SupervisorID, now time.Time) {
	old := j.SupervisorID
	j.SupervisorID = owner
	j.UpdatedAt = now
	j.NextPollAt = now
	if j.IncidentOpenedAt != nil {
		j.NotifyCount = 0
		j.LastNotifiedAt = nil
	}
	m.host.Logf("background job reconcile: owner changed job=%s old=%s new=%s incident_seq=%d",
		j.ID, old, owner, j.IncidentSeq)
}

func (m *Module) suspendSourceJob(ctx context.Context, st Store, j w.Job, now time.Time) {
	if !j.Enabled || j.ReconcileSuspended {
		return
	}
	j.Enabled = false
	j.ReconcileSuspended = true
	j.UpdatedAt = now
	if err := st.SaveSupervisedJob(ctx, j); err != nil {
		m.host.Logf("background job reconcile: suspend removed source registration: %v", err)
	}
}

func newestJob(jobs []w.Job) w.Job {
	out := jobs[0]
	for _, j := range jobs[1:] {
		if j.CreatedAt.After(out.CreatedAt) || j.CreatedAt.Equal(out.CreatedAt) && j.ID > out.ID {
			out = j
		}
	}
	return out
}

// coverageReport is the main-only read-only coverage view. It reports counts
// and job IDs only, never source labels, probe payloads or summaries.
type coverageReport struct {
	Desired         int            `json:"desired"`
	Registered      int            `json:"registered"`
	HistoryDisabled bool           `json:"history_disabled,omitempty"`
	Missing         int            `json:"missing"`
	Disabled        int            `json:"disabled"`
	Suspended       int            `json:"reconcile_suspended"`
	DuplicateJobs   []w.JobID      `json:"duplicate_jobs,omitempty"`
	OrphanedJobs    []w.JobID      `json:"orphaned_jobs,omitempty"`
	Unroutable      []w.JobID      `json:"unroutable,omitempty"`
	Management      map[string]int `json:"management_mode"`
}

func (m Module) sourceCoverage(ctx context.Context, st Store) (coverageReport, error) {
	rs, ok := st.(probeJobStore)
	if !ok {
		return coverageReport{}, errUnavailable
	}
	r := coverageReport{Management: map[string]int{}}
	allStopped := len(m.sources) > 0
	for _, src := range m.sources {
		kind, target := src.JobIdentity()
		snapshots := m.readSnapshots(ctx, src)
		if snapshots == nil {
			return coverageReport{}, errUnavailable
		}
		globalStop := len(snapshots) == 1 && snapshots[0].JobKey == "" &&
			snapshots[0].Expected && snapshots[0].ReasonCode == "intentional_stop"
		if !globalStop {
			allStopped = false
		}
		jobs, err := rs.SupervisedJobsByProbe(ctx, kind, target)
		if err != nil {
			return coverageReport{}, err
		}
		r.Registered += len(jobs)
		desired := map[string]bool{}
		for _, s := range snapshots {
			if s.JobKey != "" {
				desired[sourceIdentity(kind, target, s.JobKey)] = true
			}
		}
		r.Desired += len(desired)
		byIdentity := map[string][]w.Job{}
		main, _, _, _ := m.host.JobRoute(ctx, "")
		routable := func(id w.SupervisorID) bool {
			if id == "" {
				return false
			}
			if string(id) == main {
				return true
			}
			_, _, private, _ := m.host.JobRoute(ctx, string(id))
			return !private
		}
		for _, j := range jobs {
			key := j.DedupKey
			if key == "" {
				key = sourceIdentity(j.ProbeKind, j.ProbeTarget, j.ProbeSpec.Source)
			}
			byIdentity[key] = append(byIdentity[key], j)
			mode := j.ManagementMode
			if mode == "" {
				mode = "adopted"
			}
			r.Management[mode]++
			if !j.Enabled && j.ObservedState != w.StateCompleted {
				r.Disabled++
			}
			if j.ReconcileSuspended {
				r.Suspended++
			}
			if j.ObservedState != w.StateCompleted && !routable(j.SupervisorID) {
				r.Unroutable = append(r.Unroutable, j.ID)
			}
		}
		for key, candidates := range byIdentity {
			active := 0
			for _, j := range candidates {
				if j.ObservedState != w.StateCompleted {
					active++
				}
			}
			if desired[key] && active > 1 {
				for _, j := range candidates {
					if j.ObservedState != w.StateCompleted {
						r.DuplicateJobs = append(r.DuplicateJobs, j.ID)
					}
				}
			}
			if !desired[key] && !globalStop {
				for _, j := range candidates {
					if j.ObservedState != w.StateCompleted {
						r.OrphanedJobs = append(r.OrphanedJobs, j.ID)
					}
				}
			}
		}
		for key := range desired {
			if len(byIdentity[key]) == 0 {
				r.Missing++
			}
		}
	}
	r.HistoryDisabled = allStopped
	sortJobIDs(r.DuplicateJobs)
	sortJobIDs(r.OrphanedJobs)
	sortJobIDs(r.Unroutable)
	return r, nil
}

func sortJobIDs(ids []w.JobID) {
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
}

func (m *Module) logCoverage(c reconcileCoverage) {
	text := "desired=" + strconv.Itoa(c.desired) + " registered=" + strconv.Itoa(c.registered) +
		" missing=" + strconv.Itoa(c.missing) + " disabled=" + strconv.Itoa(c.disabled) +
		" duplicate=" + strconv.Itoa(c.duplicate) + " orphaned=" + strconv.Itoa(c.orphaned) +
		" unroutable=" + strconv.Itoa(c.unroutable)
	if text == m.lastCoverage {
		return
	}
	m.lastCoverage = text
	if c.missing+c.duplicate+c.orphaned+c.unroutable == 0 {
		return
	}
	m.host.Logf("background job coverage: %s", text)
}
