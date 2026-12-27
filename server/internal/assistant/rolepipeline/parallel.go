package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A parallel verification stage (docs/assistant/collaboration-roles.md "Read-only parallel verification group"). It is
// an optional read-only fan-out primitive inside a stage pipeline: a review or verify stage names two to four unique
// @roles, each seat runs in its own read-only session on the exact upstream commit, and the receipts are reduced
// deterministically into either a pass (only when every seat passed the same commit) or one merged rework packet.
const (
	ParallelRolesMin = 2
	ParallelRolesMax = 4
	// SeatTimeout bounds one verification round: a seat still running past it degrades to failed, so a stuck seat
	// never blocks the pipeline or the owner forever.
	SeatTimeout = 30 * time.Minute
)

// ErrConflict says the durable document changed under a compare-and-set write.
var ErrConflict = errors.New("the role pipeline changed; reload and try again")

// ErrNotFound says the to-do has no pipeline document.
var ErrNotFound = errors.New("this to-do has no role pipeline")

// NormalizeParallel validates and normalizes a stage's parallel_roles input. It returns the seat roles in request
// order, or an error when the list is not 2-4 unique valid @role slugs.
func NormalizeParallel(in []assistantwire.CollaborationRoleSlug) ([]assistantwire.CollaborationRoleSlug, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) < ParallelRolesMin || len(in) > ParallelRolesMax {
		return nil, fmt.Errorf("%w: parallel_roles needs %d to %d roles", ErrInvalid, ParallelRolesMin, ParallelRolesMax)
	}
	out := make([]assistantwire.CollaborationRoleSlug, 0, len(in))
	for _, raw := range in {
		slug := assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(raw))))
		if !ValidRoleSlug(string(slug)) {
			return nil, fmt.Errorf("%w: parallel_roles needs roles such as @review", ErrInvalid)
		}
		if slices.Contains(out, slug) {
			return nil, fmt.Errorf("%w: parallel_roles repeats %s", ErrInvalid, slug)
		}
		out = append(out, slug)
	}
	return out, nil
}

// InitialSeats returns the pending seat records for a parallel stage before it is entered.
func InitialSeats(roles []assistantwire.CollaborationRoleSlug) []assistantwire.RolePipelineVerifySeat {
	if len(roles) == 0 {
		return nil
	}
	seats := make([]assistantwire.RolePipelineVerifySeat, len(roles))
	for i, role := range roles {
		seats[i] = assistantwire.RolePipelineVerifySeat{Role: role, State: assistantwire.RolePipelineSeatStatePending}
	}
	return seats
}

// EnterParallelStage resets index's parallel verification seats for a fresh round and locks the upstream exact
// commit head on every seat. A stage without parallel roles is left as it is.
func EnterParallelStage(p *assistantwire.RolePipeline, index int) bool {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return false
	}
	st := &p.Stages[index]
	if len(st.ParallelRoles) == 0 {
		return false
	}
	head := LastProducedHead(p)
	seats := InitialSeats(st.ParallelRoles)
	for i := range seats {
		seats[i].Head = head
	}
	st.VerifySeats = seats
	st.VerifyGeneration++
	return true
}

// Reserve the logical seats in the stage transition itself. A gate or a
// restart before dispatch must leave the pending round visible to polling.
func reserveParallelStage(p *assistantwire.RolePipeline, index int, now time.Time) {
	if !EnterParallelStage(p, index) {
		return
	}
	for i := range p.Stages[index].VerifySeats {
		seat := &p.Stages[index].VerifySeats[i]
		seat.StartKey, seat.StartReservedAt = proto.NewStartIdempotencyKey(now), now.UTC()
	}
}

// Assigned legacy seats can already have a request in flight under StartKey.
func seatTransportKey(seat assistantwire.RolePipelineVerifySeat) proto.StartIdempotencyKey {
	if seat.StartRPCKey == "" && seat.StartReservedAt.IsZero() && seat.MachineID != "" {
		return seat.StartKey
	}
	return seat.StartRPCKey
}

// Retiring the old assignments is part of the very write that ends the
// round. An interrupted start keeps its key for start.status reconciliation.
func retainSeats(p *assistantwire.RolePipeline, seats []assistantwire.RolePipelineVerifySeat) bool {
	before := len(p.RetiredSeats)
	for _, seat := range seats {
		if seat.MachineID == "" || seat.SessionID == "" && (seatTransportKey(seat) == "" || seat.State != assistantwire.RolePipelineSeatStatePending) {
			continue
		}
		if !slices.ContainsFunc(p.RetiredSeats, func(old assistantwire.RolePipelineVerifySeat) bool {
			return old.MachineID == seat.MachineID && old.SessionID == seat.SessionID && old.StartKey == seat.StartKey && old.StartRPCKey == seat.StartRPCKey &&
				old.StartedAt.Equal(seat.StartedAt)
		}) {
			p.RetiredSeats = append(p.RetiredSeats, seat)
		}
	}
	return before != len(p.RetiredSeats)
}

// A plain task reopen has no recovery operation to own a new dispatch. Its
// saved keys let the ordinary pending-start scanner take over after a crash.
func reopenParallel(p *assistantwire.RolePipeline, now time.Time) {
	if !ParallelStageActive(p, p.Current) {
		return
	}
	stage := &p.Stages[p.Current]
	retainSeats(p, stage.VerifySeats)
	reserveParallelStage(p, p.Current, now)
}

// LockParallelHead fills an empty seat head with head, the exact commit an already-entered parallel stage verifies.
// It reports whether the document changed.
func LockParallelHead(p *assistantwire.RolePipeline, index int, head string) bool {
	if p == nil || head == "" || index < 0 || index >= len(p.Stages) {
		return false
	}
	st := &p.Stages[index]
	changed := false
	for i := range st.VerifySeats {
		if st.VerifySeats[i].Head == "" {
			st.VerifySeats[i].Head = head
			changed = true
		}
	}
	return changed
}

// SeatForSession finds the parallel verification seat currently owned by machine/session.
func SeatForSession(st *assistantwire.RolePipelineStage, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) (assistantwire.CollaborationRoleSlug, bool) {
	if st == nil || machine == "" || session == "" {
		return "", false
	}
	for _, seat := range st.VerifySeats {
		if seat.MachineID == machine && seat.SessionID == session {
			return seat.Role, true
		}
	}
	return "", false
}

// ParallelStageActive reports whether p can still mutate the parallel verification stage at stageIndex: the pipeline
// is running or reworking and that stage is both current and parallel. Terminal pipelines (cancelled, needs_user,
// pending_review, completed) refuse further seat writes.
func ParallelStageActive(p *assistantwire.RolePipeline, stageIndex int) bool {
	return p != nil && p.ArchivedAt.IsZero() && !p.HandedOffToSupervisor && (p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework) &&
		p.Current == stageIndex && stageIndex >= 0 && stageIndex < len(p.Stages) && len(p.Stages[stageIndex].ParallelRoles) > 0
}

// A REST caller has no reporting session to prove seat ownership. Bind its
// receipt to a unique start or to the exact document revision it observed.
func checkReceiptRequest(p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceiptRequest) error {
	if p == nil {
		return ErrNotFound
	}
	if !p.ArchivedAt.IsZero() || in.ExpectedRevision != 0 && in.ExpectedRevision != p.Revision {
		return ErrConflict
	}
	index := in.Receipt.StageIndex
	if in.Receipt.SeatRole != "" || in.SeatStartKey != "" || parallelStageOf(p) {
		if !ParallelStageActive(p, index) || in.ExpectedRevision == 0 && in.SeatStartKey == "" {
			return ErrConflict
		}
	}
	if in.SeatStartKey != "" {
		seat := findSeat(p, index, in.Receipt.SeatRole)
		if seat == nil || seat.StartKey != in.SeatStartKey {
			return ErrConflict
		}
	}
	return nil
}

// A key identifies the exact seat across sibling writes. Revision-only
// requests stay strict, and a replay can compensate only the final ledger.
func applyReceiptRequest(ctx context.Context, h RouteHost, id string, in assistantwire.RolePipelineReceiptRequest, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	var initial *assistantwire.RolePipeline
	var empty assistantwire.RolePipelineDecision
	for range casAttempts {
		p, err := h.Load(ctx, id)
		if err != nil {
			return nil, empty, err
		}
		if in.SeatStartKey != "" && p != nil && p.ArchivedAt.IsZero() && matchesFinalReport(p, in.Receipt) {
			seat := findSeat(p, in.Receipt.StageIndex, in.Receipt.SeatRole)
			if seat != nil && seat.StartKey == in.SeatStartKey && seat.State == assistantwire.RolePipelineSeatStatePassed &&
				in.Receipt.ReworkToStage == nil && in.ExpectedRevision <= p.Revision && (initial == nil || sameParallelRound(initial, p)) {
				return p, assistantwire.RolePipelineDecision{Accepted: true, WaitReview: true, State: p.State, NextStage: p.Current}, nil
			}
		}
		if err := checkReceiptRequest(p, in); err != nil {
			return nil, empty, err
		}
		if initial == nil {
			initial = Clone(p)
		} else if !sameParallelReceiptSeat(initial, p, in.Receipt.SeatRole) {
			return nil, empty, ErrConflict
		}
		saved, decision, err := h.ApplyReceipt(ctx, id, in.Receipt, p, now)
		if !errors.Is(err, ErrConflict) || in.SeatStartKey == "" || in.ExpectedRevision != 0 {
			return saved, decision, err
		}
	}
	return nil, empty, ErrConflict
}

// ActiveSeatForSession finds the seat that still owns machine/session in the active parallel stage at stageIndex.
func ActiveSeatForSession(p *assistantwire.RolePipeline, stageIndex int, machine assistantwire.RolePipelineMachineID,
	session assistantwire.RolePipelineSessionID) (assistantwire.CollaborationRoleSlug, bool) {
	if !ParallelStageActive(p, stageIndex) {
		return "", false
	}
	return SeatForSession(&p.Stages[stageIndex], machine, session)
}

// SeatStarted records the independent read-only session a seat runs on and moves it to running.
func SeatStarted(p *assistantwire.RolePipeline, index int, role assistantwire.CollaborationRoleSlug, machine assistantwire.RolePipelineMachineID,
	session assistantwire.RolePipelineSessionID, now time.Time) bool {
	if !ParallelStageActive(p, index) {
		return false
	}
	seat := findSeat(p, index, role)
	if seat == nil || seat.State != assistantwire.RolePipelineSeatStatePending {
		return false
	}
	seat.State = assistantwire.RolePipelineSeatStateRunning
	seat.MachineID = machine
	seat.SessionID = session
	// LinkedAt is stored by the task ledger at microsecond precision. The
	// release fence must still name this exact assignment after a restart.
	seat.StartedAt = now.UTC().Truncate(time.Microsecond)
	return true
}

// SeatFailed marks one seat failed (its session could not start, or it reported blocked) and records why.
func SeatFailed(p *assistantwire.RolePipeline, index int, role assistantwire.CollaborationRoleSlug, reason string, now time.Time) bool {
	if !ParallelStageActive(p, index) {
		return false
	}
	seat := findSeat(p, index, role)
	if seat == nil || seat.State == assistantwire.RolePipelineSeatStatePassed || seat.State == assistantwire.RolePipelineSeatStateChanges || seat.State == assistantwire.RolePipelineSeatStateFailed {
		return false
	}
	reason = cleanSeatSummary(reason)
	if reason == "" {
		reason = "verification seat did not complete"
	}
	seat.State = assistantwire.RolePipelineSeatStateFailed
	seat.Summary = reason
	if len(seat.Findings) == 0 {
		seat.Findings = []string{reason}
	}
	p.Attempts = appendAttempt(p.Attempts, assistantwire.RolePipelineAttempt{
		StageIndex: index, Role: seat.Role, Kind: assistantwire.RoleReceiptDone, Round: p.ReworkRounds + 1,
		Head: seat.Head, Summary: reason, Findings: slices.Clone(seat.Findings), Accepted: false, Reason: "failed", At: now,
	})
	p.UpdatedAt = now
	return true
}

// SettleSeats reduces the current parallel stage once every seat has a terminal state. It reports false while the
// group still waits or when the current stage is not a parallel verification stage.
func SettleSeats(p *assistantwire.RolePipeline, now time.Time) (assistantwire.RolePipelineDecision, bool) {
	if p == nil || !ParallelStageActive(p, p.Current) {
		return assistantwire.RolePipelineDecision{}, false
	}
	st := &p.Stages[p.Current]
	return settleParallel(p, st, now)
}

// ExpireSeats marks every pending or running seat started at least timeout ago as failed, then reduces the stage
// when no seat remains outstanding. It reports whether the document changed.
func ExpireSeats(p *assistantwire.RolePipeline, now time.Time, timeout time.Duration) (assistantwire.RolePipelineDecision, bool) {
	if p == nil || !ParallelStageActive(p, p.Current) {
		return assistantwire.RolePipelineDecision{}, false
	}
	st := &p.Stages[p.Current]
	changed := false
	for i := range st.VerifySeats {
		seat := &st.VerifySeats[i]
		if seat.State != assistantwire.RolePipelineSeatStatePending && seat.State != assistantwire.RolePipelineSeatStateRunning {
			continue
		}
		started := seatTimeoutStart(p, *seat)
		if started.IsZero() || now.Sub(started) < timeout {
			continue
		}
		reason := "verification seat timed out"
		if seat.SessionID == "" {
			retainSeats(p, []assistantwire.RolePipelineVerifySeat{*seat})
		}
		seat.State = assistantwire.RolePipelineSeatStateFailed
		seat.Summary = reason
		if len(seat.Findings) == 0 {
			seat.Findings = []string{reason}
		}
		p.Attempts = appendAttempt(p.Attempts, assistantwire.RolePipelineAttempt{
			StageIndex: p.Current, Role: seat.Role, Kind: assistantwire.RoleReceiptDone, Round: p.ReworkRounds + 1,
			Head: seat.Head, Summary: reason, Findings: []string{reason}, Accepted: false, Reason: "timeout", At: now,
		})
		changed = true
	}
	if !changed {
		return assistantwire.RolePipelineDecision{}, false
	}
	decision, resolved := settleParallel(p, st, now)
	if !resolved {
		p.UpdatedAt = now
		decision = assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}
	}
	return decision, true
}

// MergeVerifyRework folds every non-passing seat's findings into one deduplicated rework packet prefixed with each
// contributing seat's [@role], in seat order. Identical findings from several seats keep one entry with every role's
// prefix. The second result is a compact summary joined from the seats' summaries.
func MergeVerifyRework(seats []assistantwire.RolePipelineVerifySeat) ([]string, string) {
	type packet struct {
		text  string
		roles []string
	}
	var entries []packet
	index := map[string]int{}
	add := func(role assistantwire.CollaborationRoleSlug, text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		text = clipText(text, 500)
		key := strings.ToLower(text)
		if i, ok := index[key]; ok {
			if !slices.Contains(entries[i].roles, string(role)) {
				entries[i].roles = append(entries[i].roles, string(role))
			}
			return
		}
		if len(entries) >= findingsMost {
			return
		}
		index[key] = len(entries)
		entries = append(entries, packet{text: text, roles: []string{string(role)}})
	}
	var summaries []string
	for _, seat := range seats {
		if seat.State == assistantwire.RolePipelineSeatStatePassed {
			continue
		}
		if len(seat.Findings) > 0 {
			for _, finding := range seat.Findings {
				add(seat.Role, finding)
			}
		} else if strings.TrimSpace(seat.Summary) != "" {
			add(seat.Role, seat.Summary)
		} else if seat.State == assistantwire.RolePipelineSeatStateFailed {
			add(seat.Role, "verification did not complete")
		}
		if summary := strings.TrimSpace(seat.Summary); summary != "" {
			summaries = append(summaries, fmt.Sprintf("[%s] %s", seat.Role, clipText(summary, 500)))
		}
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		var b strings.Builder
		for _, role := range entry.roles {
			b.WriteString("[" + role + "] ")
		}
		b.WriteString(entry.text)
		out = append(out, b.String())
	}
	return out, strings.Join(summaries, "; ")
}

// decideParallel absorbs one seat's receipt. A receipt is accepted only when its seat names an outstanding seat, a
// full commit identical to the exact upstream head, and a pass or changes verdict. The stage resolves only when
// every seat is terminal: all pass advances, any changes merges all non-passing opinions into one rework round, and
// a failure without changes degrades to needs_user.
func decideParallel(p *assistantwire.RolePipeline, st *assistantwire.RolePipelineStage, in assistantwire.RolePipelineReceipt, now time.Time) (assistantwire.RolePipelineDecision, error) {
	decision := assistantwire.RolePipelineDecision{NextStage: p.Current, State: p.State}
	// Revision and start-key callers share this last guard on the document
	// whose revision will protect the write, including after a CAS retry.
	if !ParallelStageActive(p, in.StageIndex) {
		return decision, ErrConflict
	}
	in.Head = strings.ToLower(strings.TrimSpace(in.Head))
	in.ArtifactRef = strings.TrimSpace(in.ArtifactRef)
	in.Summary = strings.TrimSpace(in.Summary)
	in.Verdict = strings.TrimSpace(in.Verdict)
	in.Findings = cleanRoleFindings(append(append([]string{}, in.Findings...), in.Evidence...))
	in.SeatRole = assistantwire.CollaborationRoleSlug(strings.ToLower(strings.TrimSpace(string(in.SeatRole))))
	var seat *assistantwire.RolePipelineVerifySeat
	if in.SeatRole != "" {
		for i := range st.VerifySeats {
			if strings.EqualFold(string(st.VerifySeats[i].Role), string(in.SeatRole)) {
				seat = &st.VerifySeats[i]
				break
			}
		}
		if seat == nil {
			return decision, fmt.Errorf("%w: seat_role must name one of the parallel verification seats", ErrInvalid)
		}
	} else {
		// A receipt that does not name its seat (report_to_supervisor resolves the seat by session; REST callers
		// may omit it) fills the first outstanding seat in order, so concurrent receipts each claim a distinct seat.
		for i := range st.VerifySeats {
			if st.VerifySeats[i].State == assistantwire.RolePipelineSeatStatePending || st.VerifySeats[i].State == assistantwire.RolePipelineSeatStateRunning {
				seat = &st.VerifySeats[i]
				break
			}
		}
		if seat == nil {
			return decision, fmt.Errorf("%w: every parallel verification seat has already reported for this round", ErrInvalid)
		}
	}
	attempt := assistantwire.RolePipelineAttempt{
		StageIndex: p.Current, Role: seat.Role, Kind: in.Kind, Round: p.ReworkRounds + 1,
		Head: in.Head, ArtifactRef: in.ArtifactRef, Verdict: in.Verdict, Summary: in.Summary, Findings: in.Findings, Supervisor: in.Supervisor, At: now,
	}
	refuse := func(reason string) (assistantwire.RolePipelineDecision, error) {
		attempt.Accepted, attempt.Reason = false, reason
		p.Attempts = appendAttempt(p.Attempts, attempt)
		return decision, fmt.Errorf("%w: %s", ErrInvalid, reason)
	}
	if seat.State != assistantwire.RolePipelineSeatStatePending && seat.State != assistantwire.RolePipelineSeatStateRunning {
		return refuse(fmt.Sprintf("verification seat %s has already reported for this round", seat.Role))
	}
	if in.Kind == assistantwire.RoleReceiptBlocked {
		if in.Head != "" && (in.Head != LastProducedHead(p) || seat.Head != "" && seat.Head != in.Head) {
			return refuse("the blocked receipt names a different commit")
		}
		if seat.SessionID == "" {
			retainSeats(p, []assistantwire.RolePipelineVerifySeat{*seat})
		}
		seat.State = assistantwire.RolePipelineSeatStateFailed
		if in.Head != "" {
			seat.Head = in.Head
		}
		seat.Summary = cleanSeatSummary(in.Summary)
		if seat.Summary == "" {
			seat.Summary = "blocked"
		}
		if len(in.Findings) > 0 {
			seat.Findings = in.Findings
		}
		attempt.Accepted, attempt.Reason = true, "blocked"
		p.Attempts = appendAttempt(p.Attempts, attempt)
		return settleOrWait(p, st, now), nil
	}
	want := LastProducedHead(p)
	if want == "" {
		return refuse("there is no upstream commit for the verification seats to check")
	}
	if seat.Head != "" && seat.Head != want {
		return refuse(fmt.Sprintf("the stage's locked commit is %s, not this receipt's", want))
	}
	if !fullCommitID(in.Head) || in.Head != want {
		return refuse(fmt.Sprintf("the seat must name the exact produced commit %s", want))
	}
	if st.Contract.Artifact && in.ArtifactRef == "" {
		return refuse("an artifact_ref is required")
	}
	if st.Contract.Summary || !st.Contract.Commit && !st.Contract.Artifact && !st.Contract.Verdict {
		if in.Summary == "" && in.ArtifactRef == "" {
			return refuse("a summary or artifact_ref is required")
		}
	}
	if in.Verdict != assistantwire.RoleVerdictPass && in.Verdict != assistantwire.RoleVerdictChanges {
		return refuse("verdict must be pass or changes")
	}
	if seat.SessionID == "" {
		retainSeats(p, []assistantwire.RolePipelineVerifySeat{*seat})
	}
	seat.Head = in.Head
	seat.Summary = cleanSeatSummary(in.Summary)
	seat.Findings = in.Findings
	if in.Verdict == assistantwire.RoleVerdictPass {
		seat.State = assistantwire.RolePipelineSeatStatePassed
	} else {
		seat.State = assistantwire.RolePipelineSeatStateChanges
		if len(seat.Findings) == 0 && seat.Summary != "" {
			seat.Findings = []string{seat.Summary}
		}
	}
	attempt.Accepted = true
	p.Attempts = appendAttempt(p.Attempts, attempt)
	return settleOrWait(p, st, now), nil
}

func settleOrWait(p *assistantwire.RolePipeline, st *assistantwire.RolePipelineStage, now time.Time) assistantwire.RolePipelineDecision {
	if decision, resolved := settleParallel(p, st, now); resolved {
		return decision
	}
	p.UpdatedAt = now
	return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}
}

func settleParallel(p *assistantwire.RolePipeline, st *assistantwire.RolePipelineStage, now time.Time) (assistantwire.RolePipelineDecision, bool) {
	decision := assistantwire.RolePipelineDecision{NextStage: p.Current, State: p.State}
	if len(st.VerifySeats) == 0 {
		return decision, false
	}
	allPassed, anyChanges := true, false
	for _, seat := range st.VerifySeats {
		switch seat.State {
		case assistantwire.RolePipelineSeatStatePassed:
		case assistantwire.RolePipelineSeatStateChanges:
			allPassed, anyChanges = false, true
		case assistantwire.RolePipelineSeatStateFailed:
			allPassed = false
		default:
			return decision, false
		}
	}
	retainSeats(p, st.VerifySeats)
	want := LastProducedHead(p)
	if allPassed {
		for _, seat := range st.VerifySeats {
			if want == "" || seat.Head != want {
				allPassed = false
				break
			}
		}
	}
	p.UpdatedAt = now
	if allPassed {
		decision.Accepted = true
		if p.Current == len(p.Stages)-1 {
			p.State = assistantwire.RolePipelinePendingReview
			p.HandoffPending = false
			decision.State, decision.NextStage, decision.WaitReview = p.State, p.Current, true
			return decision, true
		}
		p.Current++
		p.State = assistantwire.RolePipelineRunning
		p.HandoffPending = len(p.Stages[p.Current].ParallelRoles) == 0
		reserveParallelStage(p, p.Current, now)
		decision.NextStage, decision.State = p.Current, p.State
		return decision, true
	}
	if anyChanges {
		merged, summary := MergeVerifyRework(st.VerifySeats)
		if p.ReworkRounds >= p.MaxReworkRounds {
			p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
			p.HandoffPending = false
			decision.State, decision.Reason = p.State, "rework budget exhausted"
			return decision, true
		}
		to := PreviousProducingStage(p, p.Current)
		p.ReworkRounds++
		p.Reworks = append(p.Reworks, assistantwire.RolePipelineRework{
			FromStage: p.Current, ToStage: to, Round: p.ReworkRounds, Findings: merged,
			Head: want, Summary: summary, At: now,
		})
		p.Current = to
		p.State = assistantwire.RolePipelineStateRework
		p.HandoffPending = len(p.Stages[to].ParallelRoles) == 0
		decision.Accepted, decision.Rework = true, true
		decision.NextStage, decision.State, decision.ReworkRound = to, p.State, p.ReworkRounds
		return decision, true
	}
	p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
	p.HandoffPending = false
	decision.State, decision.Reason = p.State, "verification seat failed or timed out"
	return decision, true
}

func findSeat(p *assistantwire.RolePipeline, index int, role assistantwire.CollaborationRoleSlug) *assistantwire.RolePipelineVerifySeat {
	if p == nil || index < 0 || index >= len(p.Stages) {
		return nil
	}
	for i := range p.Stages[index].VerifySeats {
		seat := &p.Stages[index].VerifySeats[i]
		if strings.EqualFold(string(seat.Role), strings.TrimSpace(string(role))) {
			return seat
		}
	}
	return nil
}

func cleanSeatSummary(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return clipText(s, 500)
}

func clipText(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

// Separate revisions from assignment identity: sibling seats may commit concurrently.
func sameStageRound(p, current *assistantwire.RolePipeline) bool {
	return p != nil && current != nil && p.TodoID == current.TodoID && p.CreatedAt.Equal(current.CreatedAt) &&
		p.Current == current.Current && p.ReworkRounds == current.ReworkRounds &&
		p.Current >= 0 && p.Current < len(p.Stages) && p.Current < len(current.Stages) &&
		p.Stages[p.Current].ID == current.Stages[p.Current].ID
}

func sameParallelRound(p, current *assistantwire.RolePipeline) bool {
	return sameStageRound(p, current) && LastProducedHead(p) == LastProducedHead(current) &&
		p.Stages[p.Current].VerifyGeneration == current.Stages[current.Current].VerifyGeneration
}

func sameSeatAssignment(p, current *assistantwire.RolePipeline, seat assistantwire.RolePipelineVerifySeat) bool {
	if !sameParallelRound(p, current) || !ParallelStageActive(current, p.Current) {
		return false
	}
	live := findSeat(current, p.Current, seat.Role)
	return live != nil && live.StartKey == seat.StartKey && live.StartRPCKey == seat.StartRPCKey &&
		live.StartReservedAt.Equal(seat.StartReservedAt) && live.MachineID == seat.MachineID &&
		live.SessionID == seat.SessionID && live.StartedAt.Equal(seat.StartedAt)
}

func sameParallelSeat(p, current *assistantwire.RolePipeline, role assistantwire.CollaborationRoleSlug) bool {
	if !sameParallelRound(p, current) || !ParallelStageActive(current, p.Current) {
		return false
	}
	if role == "" {
		// An unassigned receipt may still claim any open seat in this round.
		return true
	}
	a, b := findSeat(p, p.Current, role), findSeat(current, p.Current, role)
	return a != nil && b != nil && a.Head == b.Head && a.StartKey == b.StartKey && a.StartRPCKey == b.StartRPCKey &&
		a.StartReservedAt.Equal(b.StartReservedAt) && a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.State == b.State
}

// A linked worker can report as soon as task membership is visible. Its
// running confirmation may win the CAS in between receipt reads. Only that
// forward transition on the exact same assignment is transparent to reports.
func sameParallelReceiptSeat(p, current *assistantwire.RolePipeline, role assistantwire.CollaborationRoleSlug) bool {
	if role == "" {
		return sameParallelSeat(p, current, role)
	}
	if !sameParallelRound(p, current) {
		return false
	}
	a := findSeat(p, p.Current, role)
	if a == nil || !sameSeatAssignment(p, current, *a) {
		return false
	}
	b := findSeat(current, current.Current, role)
	return a.Head == b.Head && (a.State == b.State ||
		a.State == assistantwire.RolePipelineSeatStatePending && b.State == assistantwire.RolePipelineSeatStateRunning &&
			a.StartKey != "" && a.MachineID != "" && a.SessionID != "" && !a.StartedAt.IsZero())
}

// ApplyReceipt applies one receipt with compare-and-set retries against the durable document. A conflict reloads
// the document and decides again, so concurrent receipts from several seats never lose an update.
func ApplyReceipt(load func() (*assistantwire.RolePipeline, error),
	save func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error),
	in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	var initial *assistantwire.RolePipeline
	for range casAttempts {
		p, err := load()
		if err != nil {
			return nil, assistantwire.RolePipelineDecision{}, err
		}
		if p == nil {
			return nil, assistantwire.RolePipelineDecision{}, ErrNotFound
		}
		if expected != 0 && p.Revision != expected {
			return nil, assistantwire.RolePipelineDecision{}, ErrConflict
		}
		if initial != nil && !sameParallelReceiptSeat(initial, p, in.SeatRole) {
			return nil, assistantwire.RolePipelineDecision{}, ErrConflict
		}
		if initial == nil && expected == 0 && ParallelStageActive(p, in.StageIndex) {
			initial = Clone(p)
		}
		decision, err := Decide(p, in, now)
		if err != nil {
			return p, decision, err
		}
		saved, err := save(p, p.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return nil, decision, err
		}
		return saved, decision, nil
	}
	return nil, assistantwire.RolePipelineDecision{}, ErrConflict
}

// Update applies a mutating rule with compare-and-set retries. mutate reports whether it changed the document; an
// unchanged document is returned without a write.
func Update(load func() (*assistantwire.RolePipeline, error),
	save func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error),
	now time.Time,
	mutate func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error),
) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	for range casAttempts {
		p, err := load()
		if err != nil {
			return nil, assistantwire.RolePipelineDecision{}, err
		}
		if p == nil {
			return nil, assistantwire.RolePipelineDecision{}, ErrNotFound
		}
		decision, changed, err := mutate(p)
		if err != nil {
			return p, decision, err
		}
		if !changed {
			return p, decision, nil
		}
		saved, err := save(p, p.Revision, now)
		if errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return nil, decision, err
		}
		return saved, decision, nil
	}
	return nil, assistantwire.RolePipelineDecision{}, ErrConflict
}

const casAttempts = 16

// The key survives a task wait. A reserved seat does not spend its execution
// timeout before it can launch. Legacy assignments without timestamps
// still use the last update unless they are waiting for an initial claim.
func seatTimeoutStart(p *assistantwire.RolePipeline, seat assistantwire.RolePipelineVerifySeat) time.Time {
	if seat.State == assistantwire.RolePipelineSeatStatePending && seat.SessionID == "" &&
		(legacySeatReservation(p, seat) || seat.StartKey != "" && (seatTransportKey(seat) == "" || seat.StartedAt.IsZero())) {
		return time.Time{}
	}
	if !seat.StartedAt.IsZero() {
		return seat.StartedAt
	}
	return p.UpdatedAt
}

// NextSeatDeadline returns the earliest active deadline for an outstanding seat.
func NextSeatDeadline(p *assistantwire.RolePipeline, stageIndex int, timeout time.Duration) (time.Time, bool) {
	if !ParallelStageActive(p, stageIndex) {
		return time.Time{}, false
	}
	var earliest time.Time
	for _, seat := range p.Stages[stageIndex].VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePending && seat.State != assistantwire.RolePipelineSeatStateRunning {
			continue
		}
		started := seatTimeoutStart(p, seat)
		if started.IsZero() {
			continue
		}
		if earliest.IsZero() || started.Before(earliest) {
			earliest = started
		}
	}
	if earliest.IsZero() {
		return time.Time{}, false
	}
	return earliest.Add(timeout), true
}

// SeatStartResult is one concurrent seat start's outcome for ApplySeatStarts: an empty Err is a started session.
type seatStartResult struct {
	Role      assistantwire.CollaborationRoleSlug
	MachineID assistantwire.RolePipelineMachineID
	SessionID assistantwire.RolePipelineSessionID
	Err       string
}

// SeatStartResult is one seat start's outcome shape (an alias keeps the exported-record count at zero).
type SeatStartResult = seatStartResult

// ApplySeatStart records one seat's start outcome on the active parallel stage and settles when every seat is
// terminal. A terminal or cancelled pipeline is left untouched and reported as unchanged.
func ApplySeatStart(p *assistantwire.RolePipeline, stageIndex int, result SeatStartResult, now time.Time) (assistantwire.RolePipelineDecision, bool) {
	if !ParallelStageActive(p, stageIndex) {
		return assistantwire.RolePipelineDecision{}, false
	}
	changed := false
	if result.Err != "" {
		changed = SeatFailed(p, stageIndex, result.Role, "could not start verification seat: "+result.Err, now)
	} else {
		changed = SeatStarted(p, stageIndex, result.Role, result.MachineID, result.SessionID, now)
	}
	if !changed {
		return assistantwire.RolePipelineDecision{}, false
	}
	if dec, resolved := SettleSeats(p, now); resolved {
		return dec, true
	}
	return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true
}

// ApplySeatStarts records a batch of concurrent seat starts on the active parallel stage and settles it when every
// seat is terminal. A terminal or cancelled pipeline rejects the whole batch unchanged.
func ApplySeatStarts(p *assistantwire.RolePipeline, stageIndex int, results []SeatStartResult, now time.Time) (assistantwire.RolePipelineDecision, bool) {
	if !ParallelStageActive(p, stageIndex) {
		return assistantwire.RolePipelineDecision{}, false
	}
	changed := false
	for _, r := range results {
		if r.Err != "" {
			if SeatFailed(p, stageIndex, r.Role, "could not start verification seat: "+r.Err, now) {
				changed = true
			}
			continue
		}
		if SeatStarted(p, stageIndex, r.Role, r.MachineID, r.SessionID, now) {
			changed = true
		}
	}
	if !changed {
		return assistantwire.RolePipelineDecision{}, false
	}
	if dec, resolved := SettleSeats(p, now); resolved {
		return dec, true
	}
	return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true
}
