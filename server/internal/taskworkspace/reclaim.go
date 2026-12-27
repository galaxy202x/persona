package taskworkspace

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

type Retention = assistantwire.WorkspaceRetention
type RetentionSetting = assistantwire.WorkspaceRetentionSetting
type ReclaimWindow = assistantwire.WorkspaceReclaimWindow
type MergeProof = repositorywire.WorkspaceMergeProof
type ReclaimClaim = repositorywire.WorkspaceReclaimClaim
type ReclaimRequest = repositorywire.WorkspaceReclaimRequest

const (
	RetentionOff          = assistantwire.WorkspaceRetentionOff
	RetentionImmediate    = assistantwire.WorkspaceRetentionImmediate
	RetentionSettingKey   = assistantwire.WorkspaceRetentionSettingKey
	MaxRetentionHours     = assistantwire.MaxWorkspaceRetentionHours
	ReclaimMethod         = "reclaim"
	ReclaimPreviewMethod  = "reclaim-preview"
	ReclaimSelectedMethod = "reclaim-selected"
)

func RetentionFromLegacy(hours *int) Retention {
	return assistantwire.WorkspaceRetentionFromLegacy(hours)
}

// ReclaimCandidate is a workspace revision tied to one completion.
type ReclaimCandidate struct {
	record   Record
	closedAt time.Time
}

func NewReclaimCandidate(record Record, closedAt time.Time) ReclaimCandidate {
	return ReclaimCandidate{record: record, closedAt: closedAt}
}

func (c ReclaimCandidate) Snapshot() (Record, time.Time) { return c.record, c.closedAt }

// StorageTask is the Manager's view of a receipt's workspace and task.
type StorageTask struct {
	record      *Record
	title       string
	closedAt    time.Time
	reopenEpoch int64
	merges      []MergeProof
}

func NewStorageTask(r *Record, title string, closedAt time.Time, reopenEpoch int64, merges []MergeProof) StorageTask {
	return StorageTask{r, title, closedAt, reopenEpoch, merges}
}

func (s StorageTask) Snapshot() (r *Record, title string, closedAt time.Time, reopenEpoch int64, merges []MergeProof) {
	return s.record, s.title, s.closedAt, s.reopenEpoch, s.merges
}

// ClaimAttempt gives both claim modes their positive Node attempt number.
func ClaimAttempt(r Record) int64 {
	return max(r.ReclaimClaim.Attempt, -r.ReclaimClaim.Attempt)
}

// reclaimFailures belongs to one completion. Reopening and closing the task
// starts a new retry budget without changing the workspace lifecycle state.
type reclaimFailures struct {
	ClosedAt      time.Time `json:"closed_at"`
	Count         int       `json:"count"`
	DeadLetter    bool      `json:"dead_letter,omitempty"`
	NextAttemptAt time.Time `json:"next_attempt_at,omitempty"`
	Fingerprint   string    `json:"fingerprint,omitempty"`
}

const (
	reclaimFailureLimit            = 8
	reclaimDriftBusyInitialBackoff = time.Hour
	reclaimDriftBusyMaxBackoff     = 24 * time.Hour
)

func (r Record) ReclaimPaused(closed time.Time) bool {
	f := r.ReclaimFailures
	// Drift-busy refusals carry a receipt fingerprint and stay on capped slow
	// probes rather than dead-lettering, including records persisted before this change.
	return r.ReclaimClaim == nil && f != nil && f.ClosedAt.Equal(closed) && f.DeadLetter && f.Fingerprint == ""
}

// ReclaimDeferred reports whether automatic reclaim is paused or backed off for
// this closure at now. Pending claims always reconcile.
func (r Record) ReclaimDeferred(closed, now time.Time) bool {
	if r.ReclaimPaused(closed) {
		return true
	}
	f := r.ReclaimFailures
	return r.ReclaimClaim == nil && f != nil && f.ClosedAt.Equal(closed) &&
		!f.NextAttemptAt.IsZero() && !now.IsZero() && now.Before(f.NextAttemptAt)
}

func reclaimDriftBusyBackoff(count int) time.Duration {
	if count <= 1 {
		return reclaimDriftBusyInitialBackoff
	}
	delay := reclaimDriftBusyInitialBackoff
	for i := 1; i < count; i++ {
		if delay >= reclaimDriftBusyMaxBackoff/2 {
			return reclaimDriftBusyMaxBackoff
		}
		delay *= 2
	}
	return delay
}

func (r Record) driftBusyFingerprint(reply Record) string {
	type repoState struct {
		RepoID        string
		Path          string
		State         string
		Removed       bool
		Dirty         bool
		CurrentHead   string
		CurrentBranch string
	}
	repos := make([]repoState, len(reply.Repositories))
	for i, repo := range reply.Repositories {
		repos[i] = repoState{
			RepoID:        repo.RepoID,
			Path:          repo.Path,
			State:         repo.State,
			Removed:       repo.Removed,
			Dirty:         repo.Dirty,
			CurrentHead:   repo.CurrentHead,
			CurrentBranch: repo.CurrentBranch,
		}
	}
	replyUses := slices.Clone(reply.Uses)
	slices.Sort(replyUses)
	recordUses := slices.Clone(r.Uses)
	slices.Sort(recordUses)
	var errCode, errStage, errRepo, errPath, errReason string
	if reply.Error != nil {
		errCode = reply.Error.Code
		errStage = reply.Error.Stage
		errRepo = reply.Error.RepoID
		errPath = reply.Error.Path
		errReason = reply.Error.Reason
	}
	var cleanupRemoved *bool
	if reply.Cleanup != nil {
		v := reply.Cleanup.Removed
		cleanupRemoved = &v
	}
	return Hash(struct {
		State          string
		Launch         *Launch
		ReplyUses      []string
		RecordUses     []string
		CleanupRemoved *bool
		Repositories   []repoState
		ErrCode        string
		ErrStage       string
		ErrRepo        string
		ErrPath        string
		ErrReason      string
	}{
		State:          reply.State,
		Launch:         reply.Launch,
		ReplyUses:      replyUses,
		RecordUses:     recordUses,
		CleanupRemoved: cleanupRemoved,
		Repositories:   repos,
		ErrCode:        errCode,
		ErrStage:       errStage,
		ErrRepo:        errRepo,
		ErrPath:        errPath,
		ErrReason:      errReason,
	})
}

// Keep the latest confirmed selection after settling its claim. The existing
// cleanup receipt records cumulative progress across separate selections.
type selectionReceipt struct {
	Attempt   int64                           `json:"attempt"`
	ClosedAt  time.Time                       `json:"closed_at"`
	StartedAt time.Time                       `json:"started_at"`
	Targets   []repositorywire.StorageTarget  `json:"targets"`
	Results   []repositorywire.StorageRemoval `json:"results,omitempty"`
}

// ApplyReclaimReply records skips for diagnosis. Only an acknowledged claim
// can release the fence, while permanent pre-claim inspection failures still
// consume the automatic retry budget so dead worktrees stop retrying hourly.
func (r *Record) ApplyReclaimReply(closed time.Time, reply Record) {
	r.ApplyReclaimReplyAt(closed, time.Time{}, reply, false, false)
}

// ApplyReclaimReplyAt records an automatic reclaim outcome using now for
// backoff scheduling, inspected to indicate whether pre-claim inspection ran
// in this pass, and inspectDrift to identify a missing/drifted checkout that
// repeatedly refused with an unchanged worktree_in_use receipt.
func (r *Record) ApplyReclaimReplyAt(closed, now time.Time, reply Record, inspected, inspectDrift bool) {
	r.ReclaimError = reply.Error
	if r.ReclaimClaim != nil && reply.ReclaimAttempt == ClaimAttempt(*r) &&
		reply.OperationID == r.OperationID && reply.NodeOperationID == r.OperationID && reply.WorkspaceID == r.WorkspaceID &&
		reply.InputDigest == r.InputDigest && reply.Plan.Digest == r.Plan.Digest {
		selected := r.ReclaimClaim.Attempt < 0
		r.State = string(r.ReclaimClaim.PriorState)
		if reply.Cleanup != nil {
			if err := ValidateCleanup(reply); err != nil {
				r.ReclaimError = Failure("result_mismatch", "reclaim", r.OperationID, "", r.Plan.RootPath)
			} else {
				r.Repositories, r.Cleanup = reply.Repositories, reply.Cleanup
				r.State = "cancelled"
				if reply.State == "removed" && reply.Cleanup.Removed {
					r.State = "removed"
				}
			}
		}
		if selected {
			r.LastSelection = &selectionReceipt{
				Attempt: reply.ReclaimAttempt, ClosedAt: closed, StartedAt: r.ReclaimClaim.StartedAt,
				Targets: r.ReclaimClaim.Selected, Results: reply.StorageRemovals,
			}
		}
		if reply.ReconciledAttempt == reply.ReclaimAttempt && reply.ReclaimAttempt > 0 &&
			reply.Launch == nil && len(reply.Uses) == 0 && r.OnlyLaunchUses() && ValidateCleanup(reply) == nil {
			r.Uses, r.Launch = []string{}, nil
			r.ReconciledAttempt = reply.ReclaimAttempt
		}
		r.NodeOperationID, r.ReclaimClaim = reply.NodeOperationID, nil
		r.Revision++
		if !selected || r.ReclaimError == nil {
			r.trackReclaimResultAt(closed, now, &reply, inspected, inspectDrift)
		}
		return
	}
	if r.ReclaimClaim == nil && r.ReclaimError != nil {
		r.trackReclaimResultAt(closed, now, nil, false, false)
	}
}

// trackReclaimResult runs only for a matching Node acknowledgement. A
// temporary refusal or an unknown code must never disable future sweeps.
func (r *Record) trackReclaimResult(closed time.Time) {
	r.trackReclaimResultAt(closed, time.Time{}, nil, false, false)
}

func (r *Record) trackReclaimResultAt(closed, now time.Time, reply *Record, inspected, inspectDrift bool) {
	if r.ReclaimClaim != nil {
		return
	}
	if r.ReclaimError == nil || r.ReclaimError.Code == "reclaim_cancelled" {
		r.ReclaimFailures = nil
		return
	}
	if r.ReclaimError.Code == "worktree_in_use" {
		if reply == nil {
			return
		}
		if inspected && !inspectDrift {
			if r.ReclaimFailures != nil && r.ReclaimFailures.Fingerprint != "" {
				r.ReclaimFailures = nil
			}
			return
		}
		f := r.ReclaimFailures
		priorDrift := f != nil && f.ClosedAt.Equal(closed) && f.Fingerprint != ""
		if !inspected && !priorDrift {
			return
		}
		fp := r.driftBusyFingerprint(*reply)
		if !priorDrift || f.Fingerprint != fp {
			f = &reclaimFailures{ClosedAt: closed, Fingerprint: fp}
		}
		f.DeadLetter = false
		if f.Count < reclaimFailureLimit {
			f.Count++
		}
		if now.IsZero() {
			f.NextAttemptAt = time.Time{}
		} else {
			f.NextAttemptAt = now.UTC().Add(reclaimDriftBusyBackoff(f.Count))
		}
		r.ReclaimFailures = f
		return
	}
	switch r.ReclaimError.Code {
	case "worktree_dirty", "worktree_ignored_files", "worktree_index_unverified",
		"worktree_unmerged", "upstream_unverified", "workspace_drift",
		"identity_mismatch", "git_layout_mismatch", "cleanup_retained":
	case "not_found":
		if r.ReclaimError.Stage != "inspect" {
			return
		}
	case "inspection_failed":
		if r.ReclaimError.Reason == "timeout" || r.ReclaimError.Reason == "cancelled" {
			return
		}
	case "worktree_locked":
		if r.ReclaimError.Reason != "locked" {
			return
		}
	default:
		if reply != nil && r.ReclaimFailures != nil && r.ReclaimFailures.Fingerprint != "" &&
			((inspected && !inspectDrift) || r.ReclaimError.Code == "worktree_terminal_open" || r.ReclaimError.Code == "worktree_busy_process") {
			r.ReclaimFailures = nil
		}
		return
	}
	f := r.ReclaimFailures
	if f == nil || !f.ClosedAt.Equal(closed) || f.Fingerprint != "" {
		f = &reclaimFailures{ClosedAt: closed}
	}
	f.Count++
	f.DeadLetter = f.Count >= reclaimFailureLimit
	r.ReclaimFailures = f
}
