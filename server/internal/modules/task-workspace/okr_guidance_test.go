package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

type guidanceDirectory struct {
	ended   map[string]bool
	missing map[string]bool
}

func (d *guidanceDirectory) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	if d.missing[string(id)] {
		return modapi.WorkspaceDirection{}, errors.New("not visible")
	}
	item := modapi.WorkspaceDirection{ID: id}
	if d.ended[string(id)] {
		item.EndedAt = time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	}
	return item, nil
}

func newGuidanceStore(t *testing.T) (*okrStore, *time.Time, *guidanceDirectory) {
	t.Helper()
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	directory := &guidanceDirectory{ended: map[string]bool{}, missing: map[string]bool{}}
	store := newOKRStore(newMemoryRecords())
	store.now = func() time.Time { return now }
	store.directions = directory
	return store, &now, directory
}

func guidanceProposal(direction, tenure, fingerprint string) okrwire.ProposalRequest {
	cycle := okrCycleRequest("", tenure, "cycle-initial", okrwire.CycleStatusDraft)
	return okrwire.ProposalRequest{
		DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure),
		Kind: okrwire.ProposalInitialDraft, EvidenceFingerprint: fingerprint,
		EvidenceRefs: []string{"measurement-report/" + fingerprint},
		Cycle:        cycle.Cycle, Metrics: cycle.Metrics, Series: cycle.Series,
	}
}

func mustProposeGuidance(t *testing.T, store *okrStore, in okrwire.ProposalRequest) okrwire.ProposalResult {
	t.Helper()
	result, err := store.propose(t.Context(), in)
	if err != nil {
		t.Fatalf("propose %s: %v", in.EvidenceFingerprint, err)
	}
	if result.Suppressed || result.Proposal == nil {
		t.Fatalf("propose %s suppressed: %+v", in.EvidenceFingerprint, result)
	}
	return result
}

func mustDecideGuidance(t *testing.T, store *okrStore, in okrwire.DecisionRequest) okrwire.DecisionResult {
	t.Helper()
	result, err := store.decide(t.Context(), in)
	if err != nil {
		t.Fatalf("decide %s: %v", in.Decision, err)
	}
	return result
}

func guidanceProblemCode(t *testing.T, err error) okrwire.GuidanceReason {
	t.Helper()
	var problem *okrwire.GuidanceProblem
	if !errors.As(err, &problem) {
		t.Fatalf("error %v is not a guidance problem", err)
	}
	return problem.Code
}

func TestGuidanceSilentReadinessAndSingleActiveProposal(t *testing.T) {
	store, _, _ := newGuidanceStore(t)
	ctx := t.Context()

	status, err := store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err != nil {
		t.Fatal(err)
	}
	if status.State != okrwire.GuidanceSilentObserving || status.Readiness.Ready {
		t.Fatalf("new direction = %+v, want silent and unready", status)
	}
	if len(status.Readiness.Missing) != 2 {
		t.Fatalf("readiness missing = %v, want delivery and baseline", status.Readiness.Missing)
	}

	noEvidence := guidanceProposal("dir-1", "tenure-1", "")
	noEvidence.EvidenceRefs = nil
	_, err = store.propose(ctx, noEvidence)
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonEvidenceRequired {
		t.Fatalf("without evidence code = %s", code)
	}

	noBaseline := guidanceProposal("dir-1", "tenure-1", "fp-baseline")
	for i := range noBaseline.Metrics {
		noBaseline.Metrics[i].Baseline = nil
	}
	_, err = store.propose(ctx, noBaseline)
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonBaselineRequired {
		t.Fatalf("without baseline code = %s", code)
	}

	tooMany := guidanceProposal("dir-1", "tenure-1", "fp-many")
	for i := 0; i < 5; i++ {
		metric := tooMany.Metrics[0]
		metric.ID = okrwire.MetricID(fmt.Sprintf("metric-%d", i))
		tooMany.Metrics = append(tooMany.Metrics, metric)
	}
	_, err = store.propose(ctx, tooMany)
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonTooManyKeyResults {
		t.Fatalf("five key results code = %s", code)
	}

	first := mustProposeGuidance(t, store, guidanceProposal("dir-1", "tenure-1", "fp-1"))
	if first.Proposal.Revision != 1 || first.State != okrwire.GuidanceProposed {
		t.Fatalf("first proposal = %+v", first)
	}
	repeat, err := store.propose(ctx, guidanceProposal("dir-1", "tenure-1", "fp-1"))
	if err != nil || !repeat.Replayed || !repeat.Suppressed || repeat.GuidanceRevision != first.GuidanceRevision {
		t.Fatalf("same evidence repeat = %+v, err %v", repeat, err)
	}

	updated := guidanceProposal("dir-1", "tenure-1", "fp-2")
	second := mustProposeGuidance(t, store, updated)
	if second.Proposal.ID != first.Proposal.ID || second.Proposal.Revision != 2 {
		t.Fatalf("new evidence did not update in place: first=%s@%d second=%s@%d",
			first.Proposal.ID, first.Proposal.Revision, second.Proposal.ID, second.Proposal.Revision)
	}
	status, err = store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err != nil {
		t.Fatal(err)
	}
	if status.State != okrwire.GuidanceProposed || status.Proposal == nil || status.Proposal.Revision != 2 || status.Revision != 2 {
		t.Fatalf("guidance after updates = %+v", status)
	}

	// Reading and ignoring the proposal never creates another revision or a reminder.
	for i := 0; i < 5; i++ {
		status, err = store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
		if err != nil {
			t.Fatal(err)
		}
	}
	if status.Revision != 2 || status.Proposal.Revision != 2 || status.State != okrwire.GuidanceProposed {
		t.Fatalf("ignored proposal changed on read: %+v", status)
	}
}

func TestGuidanceSnoozeRequiresFourteenDaysAndNewEvidence(t *testing.T) {
	store, now, _ := newGuidanceStore(t)
	ctx := t.Context()
	first := mustProposeGuidance(t, store, guidanceProposal("dir-1", "tenure-1", "fp-a"))
	mustDecideGuidance(t, store, okrwire.DecisionRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", ProposalID: first.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionSnooze,
	})

	blocked, err := store.propose(ctx, guidanceProposal("dir-1", "tenure-1", "fp-b"))
	if err != nil || !blocked.Suppressed || blocked.Reason != okrwire.ReasonCooldown {
		t.Fatalf("proposal during cooldown = %+v, err %v", blocked, err)
	}

	*now = (*now).Add(14 * 24 * time.Hour)
	same, err := store.propose(ctx, guidanceProposal("dir-1", "tenure-1", "fp-a"))
	if err != nil || !same.Suppressed || same.Reason != okrwire.ReasonNoNewEvidence {
		t.Fatalf("snoozed evidence after cooldown = %+v, err %v", same, err)
	}
	fresh := mustProposeGuidance(t, store, guidanceProposal("dir-1", "tenure-1", "fp-b"))
	if fresh.Proposal.Revision != 2 || fresh.State != okrwire.GuidanceProposed {
		t.Fatalf("new evidence after cooldown = %+v", fresh)
	}
}

func TestGuidanceMuteSurvivesRolloverAndOnlyExplicitUnmuteClearsIt(t *testing.T) {
	store, _, directory := newGuidanceStore(t)
	ctx := t.Context()
	first := mustProposeGuidance(t, store, guidanceProposal("dir-1", "tenure-1", "fp-mute"))
	mustDecideGuidance(t, store, okrwire.DecisionRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", ProposalID: first.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionMute,
	})

	for _, tenure := range []string{"tenure-1", "tenure-2"} {
		status, err := store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: okrwire.TenureID(tenure)})
		if err != nil {
			t.Fatal(err)
		}
		if status.State != okrwire.GuidanceMuted || !status.Muted {
			t.Fatalf("tenure %s state = %s, want muted", tenure, status.State)
		}
	}
	silent, err := store.propose(ctx, guidanceProposal("dir-1", "tenure-1", "fp-new"))
	if err != nil || !silent.Suppressed || silent.Reason != okrwire.ReasonMuted {
		t.Fatalf("proposal while muted = %+v, err %v", silent, err)
	}

	// Completing and archiving a cycle does not clear the direction-level mute.
	okrAuthorize(t, store, "dir-1", "tenure-1")
	cycle := okrCycleRequest("dir-1", "tenure-1", "cycle-old", okrwire.CycleStatusActive)
	if _, err := store.saveCycle(ctx, cycle); err != nil {
		t.Fatal(err)
	}
	if _, err := store.rollover(ctx, okrwire.RolloverRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-old", ExpectedRevision: 1,
		Action: okrwire.RolloverArchiveOnly,
	}); err != nil {
		t.Fatal(err)
	}
	status, err := store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err != nil || status.State != okrwire.GuidanceMuted {
		t.Fatalf("mute after rollover = %+v, err %v", status, err)
	}

	// Merely reading guidance and asking for a proposal never unmutes.
	status, _ = store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if status.State != okrwire.GuidanceMuted {
		t.Fatalf("read unmuted guidance: %+v", status)
	}
	if _, err := store.setControls(ctx, okrwire.ControlsPatch{
		DirectionID: "dir-1", TenureID: "tenure-1", Unmute: okrBool(true),
	}); err != nil {
		t.Fatalf("explicit unmute: %v", err)
	}
	status, err = store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err != nil || status.State != okrwire.GuidanceSilentObserving || status.Muted {
		t.Fatalf("after unmute = %+v, err %v", status, err)
	}
	duplicate, err := store.propose(ctx, guidanceProposal("dir-1", "tenure-1", "fp-mute"))
	if err != nil || !duplicate.Suppressed || duplicate.Reason != okrwire.ReasonDuplicateEvidence {
		t.Fatalf("old evidence after unmute = %+v, err %v", duplicate, err)
	}
	_ = directory
}

func TestGuidanceAdjustKeepsOneProposalAndInvalidatesOldConfirmations(t *testing.T) {
	store, _, _ := newGuidanceStore(t)
	ctx := t.Context()
	first := mustProposeGuidance(t, store, guidanceProposal("dir-1", "tenure-1", "fp-adjust"))
	adjust := okrwire.DecisionRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", ProposalID: first.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionAdjust, Feedback: "focus on compatibility",
	}
	adjusted := mustDecideGuidance(t, store, adjust)
	if adjusted.State != okrwire.GuidanceDraftReady || adjusted.Proposal.Revision != 2 {
		t.Fatalf("adjust = %+v", adjusted)
	}
	retry, err := store.decide(ctx, adjust)
	if err != nil || !retry.Replayed {
		t.Fatalf("same adjust retry = %+v, err %v", retry, err)
	}

	draftUpdate := guidanceProposal("dir-1", "tenure-1", "fp-adjust")
	draftUpdate.ExpectedRevision = 2
	draftUpdate.DraftOnly = true
	draft := mustProposeGuidance(t, store, draftUpdate)
	if draft.Proposal.Revision != 3 || draft.State != okrwire.GuidanceDraftReady {
		t.Fatalf("adjusted draft update = %+v", draft)
	}
	submit := guidanceProposal("dir-1", "tenure-1", "fp-adjust")
	submit.ExpectedRevision = 3
	proposed := mustProposeGuidance(t, store, submit)
	if proposed.Proposal.Revision != 4 || proposed.State != okrwire.GuidanceProposed {
		t.Fatalf("resubmit after adjustment = %+v", proposed)
	}
	if _, err := store.decide(ctx, okrwire.DecisionRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", ProposalID: first.Proposal.ID,
		ExpectedVersion: 2, Decision: okrwire.DecisionAccept,
	}); err == nil {
		t.Fatal("accepting the pre-update adjustment version should fail")
	}
	accepted := mustDecideGuidance(t, store, okrwire.DecisionRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", ProposalID: first.Proposal.ID,
		ExpectedVersion: 4, Decision: okrwire.DecisionAccept,
	})
	if accepted.State != okrwire.GuidanceTracking || accepted.Cycle == nil {
		t.Fatalf("accept current proposal = %+v", accepted)
	}
}

func TestGuidanceConcurrentDecisionAcceptsOnlyFirstConfirmation(t *testing.T) {
	store, _, _ := newGuidanceStore(t)
	ctx := t.Context()
	first := mustProposeGuidance(t, store, guidanceProposal("dir-1", "tenure-1", "fp-concurrent"))
	request := okrwire.DecisionRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", ProposalID: first.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionAccept,
	}

	const callers = 12
	start := make(chan struct{})
	results := make(chan okrwire.DecisionResult, callers)
	errs := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := store.decide(ctx, request)
			if err != nil {
				errs <- err
				return
			}
			results <- result
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent identical decision: %v", err)
	}
	winners, replays := 0, 0
	for result := range results {
		if result.Replayed {
			replays++
		} else {
			winners++
		}
	}
	if winners != 1 || replays != callers-1 {
		t.Fatalf("winners=%d replays=%d, want 1 and %d", winners, replays, callers-1)
	}
	cycle, record, err := store.cycle(ctx, "dir-1", "tenure-1", "cycle-initial")
	if err != nil || record == nil || cycle.Cycle.Status != okrwire.CycleStatusActive {
		t.Fatalf("accepted cycle = %+v, err %v", cycle, err)
	}
	controls, _, err := store.controls(ctx, "dir-1", "tenure-1")
	if err != nil || !controls.TargetAccepted || controls.CollectionAuthorized {
		t.Fatalf("accept controls = %+v, err %v", controls, err)
	}

	different := request
	different.Decision = okrwire.DecisionSnooze
	_, err = store.decide(ctx, different)
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonIdempotencyConflict {
		t.Fatalf("different confirmation code = %s", code)
	}
	stale := request
	stale.ExpectedVersion = 99
	_, err = store.decide(ctx, stale)
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonProposalStale {
		t.Fatalf("stale confirmation code = %s", code)
	}
}

func TestGuidanceRejectsExpiredChangedBaselineEndedAndMissingDirections(t *testing.T) {
	store, now, directory := newGuidanceStore(t)
	ctx := t.Context()

	expiring := guidanceProposal("dir-expire", "tenure-1", "fp-expire")
	expiring.ExpiresAt = now.Add(time.Hour)
	proposal := mustProposeGuidance(t, store, expiring)
	*now = (*now).Add(2 * time.Hour)
	_, err := store.decide(ctx, okrwire.DecisionRequest{
		DirectionID: "dir-expire", TenureID: "tenure-1", ProposalID: proposal.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionAccept,
	})
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonProposalExpired {
		t.Fatalf("expired proposal code = %s", code)
	}

	okrAuthorize(t, store, "dir-base", "tenure-1")
	cycle := okrCycleRequest("dir-base", "tenure-1", "cycle-base", okrwire.CycleStatusActive)
	if _, err := store.saveCycle(ctx, cycle); err != nil {
		t.Fatal(err)
	}
	calibration := guidanceProposal("dir-base", "tenure-1", "fp-calibration")
	calibration.Kind = okrwire.ProposalCalibration
	calibration.Cycle.ID = "cycle-base"
	relaxed := calibration
	relaxed.EvidenceFingerprint = "fp-relaxed"
	relaxed.Metrics[0].Target = okrFloat(90) // Lower-is-better: 90 is weaker than 80.
	_, err = store.propose(ctx, relaxed)
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonTargetRelaxed {
		t.Fatalf("self-relaxed target code = %s", code)
	}
	calibration.Metrics[0].Target = okrFloat(80)
	valid := mustProposeGuidance(t, store, calibration)

	current, _, err := store.cycle(ctx, "dir-base", "tenure-1", "cycle-base")
	if err != nil {
		t.Fatal(err)
	}
	base := 90.0
	current.Metrics[0].Baseline = &base
	changed := okrwire.CycleSaveRequest{
		DirectionID: "dir-base", TenureID: "tenure-1", ExpectedRevision: current.Revision,
		Cycle: current.Cycle, Metrics: current.Metrics, Series: current.Series,
	}
	if _, err := store.saveCycle(ctx, changed); err != nil {
		t.Fatal(err)
	}
	_, err = store.decide(ctx, okrwire.DecisionRequest{
		DirectionID: "dir-base", TenureID: "tenure-1", ProposalID: valid.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionAccept,
	})
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonBaselineChanged {
		t.Fatalf("changed baseline code = %s", code)
	}

	endedProposal := mustProposeGuidance(t, store, guidanceProposal("dir-end", "tenure-1", "fp-end"))
	directory.ended["dir-end"] = true
	status, err := store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-end", TenureID: "tenure-1"})
	if err != nil || !status.DirectionEnded || status.CanPropose {
		t.Fatalf("ended guidance = %+v, err %v", status, err)
	}
	_, err = store.decide(ctx, okrwire.DecisionRequest{
		DirectionID: "dir-end", TenureID: "tenure-1", ProposalID: endedProposal.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionAccept,
	})
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonDirectionEnded {
		t.Fatalf("ended confirmation code = %s", code)
	}

	directory.missing["dir-private"] = true
	_, err = store.guidance(ctx, okrwire.DirectionQuery{DirectionID: "dir-private", TenureID: "tenure-1"})
	if code := guidanceProblemCode(t, err); code != okrwire.ReasonDirectionNotFound {
		t.Fatalf("private direction code = %s", code)
	}
}

type failCommitRecords struct {
	modapi.RecordsPort
	fail bool
}

func (f *failCommitRecords) Commit(ctx context.Context, batch modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	if f.fail {
		return modapi.RecordCommitResult{}, modapi.ErrRecordBusy
	}
	return f.RecordsPort.Commit(ctx, batch)
}

func TestGuidanceRolloverIsAtomicAndSupportsAllActions(t *testing.T) {
	store, _, _ := newGuidanceStore(t)
	failing := &failCommitRecords{RecordsPort: store.records}
	store.records = failing
	ctx := t.Context()
	okrAuthorize(t, store, "dir-1", "tenure-1")
	if _, err := store.saveCycle(ctx, okrCycleRequest("dir-1", "tenure-1", "cycle-old", okrwire.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.recordObservation(ctx, okrObservationRequest("dir-1", "tenure-1", "cycle-old", "achieve", "head-1", 1, 79)); err != nil {
		t.Fatal(err)
	}

	keep, err := store.rollover(ctx, okrwire.RolloverRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-old", ExpectedRevision: 1,
		Action: okrwire.RolloverKeepObserving,
	})
	if err != nil || keep.Next == nil || keep.Next.Cycle.Status != okrwire.CycleStatusActive {
		t.Fatalf("keep observing = %+v, err %v", keep, err)
	}
	if !keep.Review.Ready || !keep.Review.Achieved {
		t.Fatalf("achieved cycle review = %+v", keep.Review)
	}

	before, beforeRecord, err := store.cycle(ctx, "dir-1", "tenure-1", "cycle-old")
	if err != nil {
		t.Fatal(err)
	}
	nextCycle := okrCycleRequest("", "tenure-1", "cycle-next", okrwire.CycleStatusDraft)
	nextInput := &okrwire.CycleInput{Cycle: nextCycle.Cycle, Metrics: nextCycle.Metrics, Series: nextCycle.Series}
	request := okrwire.RolloverRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-old", ExpectedRevision: 1,
		Action: okrwire.RolloverArchiveAndStartNext, NextCycle: nextInput,
	}
	failing.fail = true
	if _, err := store.rollover(ctx, request); err == nil {
		t.Fatal("expected injected commit failure")
	}
	failing.fail = false
	after, afterRecord, err := store.cycle(ctx, "dir-1", "tenure-1", "cycle-old")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) || revisionOf(beforeRecord) != revisionOf(afterRecord) {
		t.Fatalf("old cycle changed after failed atomic commit: before=%+v after=%+v", before, after)
	}
	if _, record, err := store.cycle(ctx, "dir-1", "tenure-1", "cycle-next"); err != nil || record != nil {
		t.Fatalf("next cycle partially written: record=%v err=%v", record, err)
	}

	rolled, err := store.rollover(ctx, request)
	if err != nil {
		t.Fatalf("atomic rollover: %v", err)
	}
	if rolled.Archived == nil || rolled.Archived.Cycle.Status != okrwire.CycleStatusArchived ||
		rolled.Next == nil || rolled.Next.Cycle.Status != okrwire.CycleStatusActive ||
		rolled.Next.Cycle.PreviousCycleID != "cycle-old" {
		t.Fatalf("rollover result = %+v", rolled)
	}
	board, err := store.board(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err != nil || board.Cycle == nil || board.Cycle.Cycle.ID != "cycle-next" {
		t.Fatalf("active pointer after rollover = %+v, err %v", board.Cycle, err)
	}

	archived, err := store.rollover(ctx, okrwire.RolloverRequest{
		DirectionID: "dir-1", TenureID: "tenure-1", CycleID: "cycle-next", ExpectedRevision: 1,
		Action: okrwire.RolloverArchiveOnly,
	})
	if err != nil || archived.Archived == nil || archived.Next != nil {
		t.Fatalf("archive only = %+v, err %v", archived, err)
	}
	board, err = store.board(ctx, okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err != nil || board.Cycle != nil {
		t.Fatalf("pointer after archive only = %+v, err %v", board.Cycle, err)
	}
}

func runOKRTool(t *testing.T, h *customHost, name string, args any) string {
	t.Helper()
	var tool *modapi.MCPTool
	for i := range h.tools {
		if h.tools[i].Name == name {
			tool = &h.tools[i]
			break
		}
	}
	if tool == nil {
		t.Fatalf("MCP tool %s is not registered", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := tool.Run(t.Context(), okrLeadToolCall(raw))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result.Text
}

func TestOKRGuidanceHTTPAndMCPPaths(t *testing.T) {
	h := newOKRAPIHost(t, newMemoryRecords())
	proposal := guidanceProposal("dir-1", "tenure-1", "fp-http")
	raw, err := json.Marshal(proposal)
	if err != nil {
		t.Fatal(err)
	}
	response := okrHTTP(t, h, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/dir-1/proposals", string(raw))
	if response.Code != http.StatusOK {
		t.Fatalf("propose HTTP = %d %s", response.Code, response.Body.String())
	}
	var proposed okrwire.ProposalResult
	if err := json.Unmarshal(response.Body.Bytes(), &proposed); err != nil {
		t.Fatal(err)
	}

	response = okrHTTP(t, h, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/dir-1?tenure_id=tenure-1", "")
	var board okrwire.Board
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &board) != nil {
		t.Fatalf("board = %d %s", response.Code, response.Body.String())
	}
	response = okrHTTP(t, h, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/dir-1/guidance?tenure_id=tenure-1", "")
	var guidance okrwire.GuidanceStatus
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &guidance) != nil {
		t.Fatalf("guidance = %d %s", response.Code, response.Body.String())
	}
	if !reflect.DeepEqual(guidance.Summary.Board, board) {
		t.Fatalf("guidance summary diverged from board:\nguidance=%+v\nboard=%+v", guidance.Summary.Board, board)
	}

	decision := okrwire.DecisionRequest{
		TenureID: "tenure-1", ProposalID: proposed.Proposal.ID, ExpectedVersion: 1, Decision: okrwire.DecisionAccept,
	}
	raw, _ = json.Marshal(decision)
	response = okrHTTP(t, h, http.MethodPost,
		modapi.TaskWorkspacePath+"/okr/directions/dir-1/proposals/"+string(proposed.Proposal.ID)+"/decide", string(raw))
	if response.Code != http.StatusOK {
		t.Fatalf("decide HTTP = %d %s", response.Code, response.Body.String())
	}

	response = okrHTTP(t, h, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/missing/guidance", "")
	if response.Code != http.StatusNotFound {
		t.Fatalf("missing direction = %d %s, want 404", response.Code, response.Body.String())
	}
	var problem okrwire.GuidanceProblem
	if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil || problem.Code != okrwire.ReasonDirectionNotFound {
		t.Fatalf("missing direction problem = %s, err %v", response.Body.String(), err)
	}

	ended := guidanceProposal("ended", "tenure-1", "fp-ended")
	raw, _ = json.Marshal(ended)
	response = okrHTTP(t, h, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/ended/proposals", string(raw))
	if response.Code != http.StatusConflict {
		t.Fatalf("ended proposal = %d %s, want 409", response.Code, response.Body.String())
	}

	mcpProposal := guidanceProposal("dir-mcp", "tenure-1", "fp-mcp")
	var mcpProposed okrwire.ProposalResult
	if text := runOKRTool(t, h, "workspace_okr_guidance_propose", mcpProposal); json.Unmarshal([]byte(text), &mcpProposed) != nil {
		t.Fatalf("MCP propose result = %s", text)
	}
	var mcpDecided okrwire.DecisionResult
	text := runOKRTool(t, h, "workspace_okr_proposal_decide", okrwire.DecisionRequest{
		DirectionID: "dir-mcp", TenureID: "tenure-1", ProposalID: mcpProposed.Proposal.ID,
		ExpectedVersion: 1, Decision: okrwire.DecisionAccept,
	})
	if err := json.Unmarshal([]byte(text), &mcpDecided); err != nil || mcpDecided.Cycle == nil {
		t.Fatalf("MCP decide = %s, err %v", text, err)
	}
	text = runOKRTool(t, h, "workspace_okr_cycle_rollover", okrwire.RolloverRequest{
		DirectionID: "dir-mcp", TenureID: "tenure-1", CycleID: mcpDecided.Cycle.Cycle.ID,
		ExpectedRevision: 1, Action: okrwire.RolloverArchiveOnly,
	})
	var rolled okrwire.RolloverResult
	if err := json.Unmarshal([]byte(text), &rolled); err != nil || rolled.Archived == nil {
		t.Fatalf("MCP rollover = %s, err %v", text, err)
	}
}

func TestGuidanceReplayedRolloverLeavesNextCycleProposalUntouched(t *testing.T) {
	store, _, _ := newGuidanceStore(t)
	ctx := t.Context()
	okrAuthorize(t, store, "dir-1", "tenure-1")
	if _, err := store.saveCycle(ctx, okrCycleRequest("dir-1", "tenure-1", "cycle-1", okrwire.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}

	cycle2 := okrCycleRequest("", "tenure-1", "cycle-2", okrwire.CycleStatusDraft)
	rolloverReq := okrwire.RolloverRequest{
		DirectionID:      "dir-1",
		TenureID:         "tenure-1",
		CycleID:          "cycle-1",
		ExpectedRevision: 1,
		Action:           okrwire.RolloverArchiveAndStartNext,
		NextCycle:        &okrwire.CycleInput{Cycle: cycle2.Cycle, Metrics: cycle2.Metrics, Series: cycle2.Series},
	}
	first, err := store.rollover(ctx, rolloverReq)
	if err != nil {
		t.Fatalf("initial rollover: %v", err)
	}
	if first.Replayed || first.Next == nil || first.Next.Cycle.ID != "cycle-2" {
		t.Fatalf("initial rollover = %+v", first)
	}

	// Later, while cycle-2 is active, propose a next cycle (cycle-3).
	nextProposal := guidanceProposal("dir-1", "tenure-1", "fp-next-cycle-3")
	nextProposal.Kind = okrwire.ProposalNextCycle
	nextProposal.Cycle.ID = "cycle-3"
	proposed := mustProposeGuidance(t, store, nextProposal)
	before, _, err := store.guidanceRecord(ctx, "dir-1", "tenure-1")
	if err != nil {
		t.Fatalf("guidance before replay: %v", err)
	}
	if before.Proposal == nil || before.Proposal.ID != proposed.Proposal.ID || before.Proposal.Status != okrwire.ProposalProposed {
		t.Fatalf("guidance before replay = %+v", before)
	}

	// Replaying the already-applied cycle-1 -> cycle-2 rollover must be read-only
	// and must not accept or mutate cycle-2's pending ProposalNextCycle.
	replayed, err := store.rollover(ctx, rolloverReq)
	if err != nil {
		t.Fatalf("replayed rollover: %v", err)
	}
	if !replayed.Replayed || replayed.Archived == nil || replayed.Archived.Cycle.ID != "cycle-1" ||
		replayed.Next == nil || replayed.Next.Cycle.ID != "cycle-2" {
		t.Fatalf("replayed rollover = %+v", replayed)
	}

	after, _, err := store.guidanceRecord(ctx, "dir-1", "tenure-1")
	if err != nil {
		t.Fatalf("guidance after replay: %v", err)
	}
	if after.Revision != before.Revision {
		t.Fatalf("guidance revision mutated by replayed rollover: got %d, want %d", after.Revision, before.Revision)
	}
	if after.State != before.State {
		t.Fatalf("guidance state mutated by replayed rollover: got %s, want %s", after.State, before.State)
	}
	if after.Proposal == nil || after.Proposal.Status != okrwire.ProposalProposed {
		t.Fatalf("pending ProposalNextCycle mutated by replayed rollover: %+v", after.Proposal)
	}
	if after.Proposal.AcceptedCycleID != "" {
		t.Fatalf("pending ProposalNextCycle received AcceptedCycleID=%q from replayed rollover", after.Proposal.AcceptedCycleID)
	}
}
