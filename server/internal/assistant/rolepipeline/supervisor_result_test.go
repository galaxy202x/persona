package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const supervisorID = "conv_lead"

// supervisorHost keeps one pipeline behind a real compare-and-set and counts what a result sets off.
type supervisorHost struct {
	ManagerHost
	*testCASStore
	off         bool
	dispatched  int
	reviews     int
	dispatchErr error
	reviewErr   error
	facts       TaskFacts
	sessions    []proto.Session
	unlisted    bool // the computer does not answer
	replaced    bool // the task has another supervisor by the time the result is written
}

// supervisorDelivery is the task side of supervisorHost: its facts and its Agents.
type supervisorDelivery struct {
	DeliveryHost
	h *supervisorHost
}

func (d supervisorDelivery) TaskFactsFor(context.Context) TaskFacts { return d.h.facts }
func (d supervisorDelivery) StageSessions(context.Context, *assistantwire.RolePipeline) ([]proto.Session, bool) {
	return d.h.sessions, !d.h.unlisted
}

func newSupervisorHost(p *assistantwire.RolePipeline) *supervisorHost {
	return &supervisorHost{testCASStore: newTestCASStore(p)}
}
func (h *supervisorHost) On(context.Context) bool { return !h.off }
func (h *supervisorHost) Load(context.Context, string) (*assistantwire.RolePipeline, error) {
	return h.load()
}
func (h *supervisorHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	return h.save(p, expected, now)
}
func (h *supervisorHost) Logf(string, ...any) {}
func (h *supervisorHost) Dispatch(ctx context.Context, _ string, p *assistantwire.RolePipeline) error {
	h.mu.Lock()
	h.dispatched++
	h.mu.Unlock()
	if h.dispatchErr == nil {
		return nil
	}
	// As HandoffStage does: what kept the stage from starting is on record before the caller hears of it.
	p = Clone(p)
	_, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: h.dispatchErr.Error(),
		NotStarted: assistantwire.RolePipelineStartRefused}, time.Now())
	if err == nil {
		_, err = h.Save(ctx, p, p.Revision, time.Now())
	}
	return errors.Join(h.dispatchErr, err)
}
func (h *supervisorHost) MarkReviewState(context.Context, string, *assistantwire.RolePipeline, time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reviews++
	return h.reviewErr
}
func (h *supervisorHost) Delivery(string) DeliveryHost { return supervisorDelivery{h: h} }

func (h *supervisorHost) hand(in assistantwire.RolePipelineStageResult) (string, error) {
	return SupervisorResult(context.Background(), h, "t1", supervisorID, &in, func() bool { return !h.replaced }, time.Now())
}

func (h *supervisorHost) doc(t testing.TB) *assistantwire.RolePipeline {
	t.Helper()
	p, err := h.load()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

var devHead = strings.Repeat("b", 40)

// reviewNotStarted is a review that no Agent on the computer could start.
func reviewNotStarted(t *testing.T) *assistantwire.RolePipeline {
	t.Helper()
	p, now := testPipeline(t, 2), time.Now()
	for _, in := range []assistantwire.RolePipelineReceipt{
		{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md", Summary: "found it"},
		{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: devHead},
		{StageIndex: 2, Kind: assistantwire.RoleReceiptBlocked, Summary: "refused", NotStarted: assistantwire.RolePipelineNoReadonlyAgent},
	} {
		if _, err := Decide(p, in, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	return p
}

func pass() assistantwire.RolePipelineStageResult {
	return assistantwire.RolePipelineStageResult{StageIndex: 2, Round: 1, Verdict: "pass", Reviewed: "read the diff, ran the unit tests", Head: devHead}
}

func TestSupervisorPassesAStageThatDidNotStart(t *testing.T) {
	h := newSupervisorHost(reviewNotStarted(t))
	note, err := h.hand(pass())
	if err != nil || !strings.Contains(note, "final stage passed") {
		t.Fatalf("%q, %v", note, err)
	}
	p := h.doc(t)
	last := p.Attempts[len(p.Attempts)-1]
	if p.State != assistantwire.RolePipelinePendingReview || !FinalPassed(p) || h.reviews != 1 || h.dispatched != 0 {
		t.Fatalf("state %s, reviews %d, dispatched %d", p.State, h.reviews, h.dispatched)
	}
	if last.Supervisor != supervisorID || last.Summary != "read the diff, ran the unit tests" || last.Head != devHead || last.Role != "@review" {
		t.Fatalf("the record does not say who reviewed what: %+v", last)
	}
	// The same call again, for example after a lost answer.
	if note, err := h.hand(pass()); err != nil || !strings.Contains(note, "recorded already") || h.dispatched != 0 {
		t.Fatalf("repeated: %q, %v", note, err)
	}
	if got := len(h.doc(t).Attempts); got != len(p.Attempts) {
		t.Fatalf("recorded twice: %d attempts", got)
	}
}

func TestSupervisorSendsAStageBack(t *testing.T) {
	h := newSupervisorHost(reviewNotStarted(t))
	in := pass()
	in.Verdict, in.Findings = "changes", []string{"the retry loop still never resets"}
	if _, err := h.hand(in); err != nil {
		t.Fatal(err)
	}
	p := h.doc(t)
	if p.State != assistantwire.RolePipelineStateRework || p.Current != 1 || p.ReworkRounds != 1 || h.dispatched != 1 ||
		len(p.Reworks) != 1 || p.Reworks[0].Findings[0] != in.Findings[0] {
		t.Fatalf("%+v, dispatched %d", p, h.dispatched)
	}
	// The review comes round again: the first round's answer does not count for the second.
	if _, err := h.hand(pass()); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("a result of the earlier round: %v", err)
	}
}

func TestSupervisorTakesOverAStageHandedToIt(t *testing.T) {
	p := testPipeline(t, 2)
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 0, MachineID: "box", SessionID: "s_look", At: time.Now()}}
	facts := TaskFacts{SupervisorSession: supervisorID, Lang: "en"}
	h := newSupervisorHost(p)
	in := assistantwire.RolePipelineStageResult{StageIndex: 0, Round: 1, Verdict: "pass", Reviewed: "traced it myself", ArtifactRef: "notes.md"}
	if _, err := h.hand(in); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "only that Agent reports it") {
		t.Fatalf("an Agent has the stage: %v", err)
	}
	if held, _ := BlocksReview(h.doc(t)); !held {
		t.Fatal("a running stage does not hold back the review")
	}
	p = h.doc(t)
	if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor}, facts, time.Now()); err != nil {
		t.Fatal(err)
	}
	if held, _ := BlocksReview(p); !held {
		t.Fatal("the supervisor was not told yet")
	}
	p.HandoffNotifiedAt = time.Now()
	if held, why := BlocksReview(p); held {
		t.Fatalf("the supervisor has it, and the task is still held back: %s", why)
	}
	if _, err := h.save(p, h.rev, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.hand(in); err != nil {
		t.Fatal(err)
	}
	p = h.doc(t)
	if p.Current != 1 || p.State != assistantwire.RolePipelineRunning || p.HandedOffToSupervisor || p.Supervisor != "" || h.dispatched != 1 {
		t.Fatalf("the pipeline did not go on by itself: %+v, dispatched %d", p, h.dispatched)
	}
	if held, _ := BlocksReview(p); !held {
		t.Fatal("the next stage does not hold back the review")
	}
	if _, err := Reporter(p, "box", "s_look"); err == nil {
		t.Fatal("the first stage's Agent may still report")
	}
}

func TestSupervisorAnswersAParallelStageAsAWhole(t *testing.T) {
	for _, verdict := range []string{"pass", "changes"} {
		t.Run(verdict, func(t *testing.T) {
			p := parallelPipeline(t, 2, "@review", "@qa")
			head := strings.Repeat("a", 40)
			if !SeatFailed(p, 1, "@review", "it could not start", time.Now()) {
				t.Fatal("the first seat did not fail")
			}
			if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor},
				TaskFacts{SupervisorSession: supervisorID}, time.Now()); err != nil {
				t.Fatal(err)
			}
			h := newSupervisorHost(p)
			in := assistantwire.RolePipelineStageResult{StageIndex: 1, Round: 1, Verdict: verdict, Reviewed: "checked both", Head: head, Findings: []string{"a race"}}
			if _, err := h.hand(in); err != nil {
				t.Fatal(err)
			}
			p = h.doc(t)
			if verdict == "pass" && (p.State != assistantwire.RolePipelinePendingReview || !FinalPassed(p)) {
				t.Fatalf("%s, passed %v", p.State, FinalPassed(p))
			}
			if verdict == "changes" && (p.State != assistantwire.RolePipelineStateRework || p.Current != 0 || p.ReworkRounds != 1) {
				t.Fatalf("%s at %d, round %d", p.State, p.Current, p.ReworkRounds)
			}
			for i, a := range p.Attempts[len(p.Attempts)-2:] {
				if a.Supervisor != supervisorID || a.Role != p.Stages[1].ParallelRoles[i] {
					t.Fatalf("a seat's record: %+v", a)
				}
			}
		})
	}
}

// Every refusal says why and leaves the stored document as it was.
func TestSupervisorResultRefusals(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		doc  func(*assistantwire.RolePipeline)
		in   func(*assistantwire.RolePipelineStageResult)
		want string
	}{
		{"another stage", nil, func(in *assistantwire.RolePipelineStageResult) { in.StageIndex = 1 }, "stage_index 2, round 1"},
		{"another round", nil, func(in *assistantwire.RolePipelineStageResult) { in.Round = 2 }, "stage_index 2, round 1"},
		{"another commit", nil, func(in *assistantwire.RolePipelineStageResult) { in.Head = strings.Repeat("c", 40) }, "exact produced commit " + devHead},
		{"no commit", nil, func(in *assistantwire.RolePipelineStageResult) { in.Head = "" }, "full commit head"},
		{"nothing looked at", nil, func(in *assistantwire.RolePipelineStageResult) { in.Reviewed = " " }, "what you looked at"},
		{"no verdict", nil, func(in *assistantwire.RolePipelineStageResult) { in.Verdict = "" }, "pass or changes"},
		{"changes without findings", nil, func(in *assistantwire.RolePipelineStageResult) { in.Verdict = "changes" }, "needs findings"},
		{"its Agent reported it blocked", func(p *assistantwire.RolePipeline) {
			p.Attempts[len(p.Attempts)-1].NotStarted = ""
			p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 2, MachineID: "box", SessionID: "s_review", At: now.Add(time.Minute)}}
		}, nil, "only that Agent reports it"},
		{"an Agent is being started", func(p *assistantwire.RolePipeline) { p.Delivery = &assistantwire.RoleStageDelivery{Key: "k"} }, nil, "being started"},
		{"a personal Agent reported it blocked", func(p *assistantwire.RolePipeline) {
			p.Stages[2].PersonalAgent = &assistantwire.RolePersonalAgent{}
			p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 1, MachineID: "box", SessionID: "s_dev", At: p.CreatedAt}}
			p.Attempts[len(p.Attempts)-1].NotStarted, p.Attempts[len(p.Attempts)-1].PersonalSession = "", "personal"
		}, nil, "only that Agent reports it"},
		{"a retry was refused while its Agent is there", func(p *assistantwire.RolePipeline) {
			p.StageSessions = append(p.StageSessions, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "s_review", At: now.Add(time.Minute)})
		}, nil, "only that Agent reports it"},
		{"cancelled", func(p *assistantwire.RolePipeline) { p.State = assistantwire.RolePipelineCancelled }, nil, "no stage is waiting"},
		{"archived", func(p *assistantwire.RolePipeline) { p.ArchivedAt = now }, nil, "no stage is waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, in := reviewNotStarted(t), pass()
			if tc.doc != nil {
				tc.doc(p)
			}
			if tc.in != nil {
				tc.in(&in)
			}
			h := newSupervisorHost(p)
			before, _ := json.Marshal(h.doc(t))
			_, err := h.hand(in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q in it", err, tc.want)
			}
			if after, _ := json.Marshal(h.doc(t)); string(after) != string(before) || h.dispatched+h.reviews != 0 {
				t.Fatalf("a refused result changed something:\n%s\n%s", before, after)
			}
		})
	}
	h := newSupervisorHost(reviewNotStarted(t))
	if _, err := SupervisorResult(t.Context(), h, "t1", supervisorID, nil, nil, now); err == nil {
		t.Fatal("no result was taken for one")
	}
	h.off = true
	if _, err := h.hand(pass()); !errors.Is(err, ErrOff) {
		t.Fatalf("collaboration roles are off: %v", err)
	}
}

// The owner's decision or hold comes first: the next stage could not start, and nothing would try it again.
func TestSupervisorResultWaitsForTheOwner(t *testing.T) {
	working := []proto.Session{{MachineID: "box", SessionID: "s_look", State: proto.StateWorking}}
	for _, tc := range []struct {
		name, want string
		set        func(*supervisorHost)
	}{
		{"an open decision", "open decision", func(h *supervisorHost) { h.facts.DecisionOpen = true }},
		{"not what I asked", "not what they asked", func(h *supervisorHost) { h.facts.OwnerHeld = true }},
		{"parked", "waiting for something else", func(h *supervisorHost) { h.facts.Waiting = true }},
		{"closed", "the task is closed", func(h *supervisorHost) { h.facts.Closed = true }},
		{"not started itself", "did not start", func(h *supervisorHost) { h.facts.StartFailed = true }},
		{"unread", ErrTaskFactsUnavailable.Error(), func(h *supervisorHost) { h.facts.ReadFailed = true }},
		{"another supervisor by now", "no longer supervise", func(h *supervisorHost) { h.replaced = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newSupervisorHost(reviewNotStarted(t))
			tc.set(h)
			before, _ := json.Marshal(h.doc(t))
			_, err := h.hand(pass())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q in it", err, tc.want)
			}
			if after, _ := json.Marshal(h.doc(t)); string(after) != string(before) || h.dispatched+h.reviews != 0 {
				t.Fatalf("changed:\n%s\n%s", before, after)
			}
		})
	}
	// Handed over while its Agent works: the next stage would start beside it.
	p := testPipeline(t, 2)
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 0, MachineID: "box", SessionID: "s_look", At: time.Now()}}
	if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor},
		TaskFacts{SupervisorSession: supervisorID}, time.Now()); err != nil {
		t.Fatal(err)
	}
	h := newSupervisorHost(p)
	h.sessions = working
	in := assistantwire.RolePipelineStageResult{StageIndex: 0, Round: 1, Verdict: "pass", Reviewed: "traced it", ArtifactRef: "notes.md"}
	if _, err := h.hand(in); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "still working") {
		t.Fatalf("beside a working Agent: %v", err)
	}
	h.unlisted = true
	if _, err := h.hand(in); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("beside an Agent nobody can see: %v", err)
	}
	h.unlisted = false
	h.sessions[0].State = proto.StateIdle
	if _, err := h.hand(in); err != nil {
		t.Fatal(err)
	}
	// A personal Agent is not among the task's sessions: its turn says that it works, until its answer is in.
	p = testPipeline(t, 2)
	p.Stages[0].PersonalAgent = &assistantwire.RolePersonalAgent{AccountID: "a", SessionKey: "chat"}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "turn", SessionKey: "chat", StartedAt: time.Now()}
	if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor},
		TaskFacts{SupervisorSession: supervisorID}, time.Now()); err != nil {
		t.Fatal(err)
	}
	h = newSupervisorHost(p)
	if _, err := h.hand(in); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "still working") || h.doc(t).PersonalTurn == nil || h.dispatched != 0 {
		t.Fatalf("beside a personal Agent that works: %v", err)
	}
	p = h.doc(t)
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptBlocked, Summary: "it needs a file"}, time.Now()); err != nil || p.PersonalTurn != nil {
		t.Fatalf("its answer did not end the turn: %+v, %v", p.PersonalTurn, err)
	}
	p.PersonalTurn = &assistantwire.RolePersonalTurn{} // not sent: it waits for the owner's tap
	if _, err := newSupervisorHost(p).hand(in); err != nil {
		t.Fatalf("with no turn under way: %v", err)
	}
	// The Agent of the stage before may still be finishing its turn: it is not this stage's.
	h = newSupervisorHost(reviewNotStarted(t))
	h.sessions = []proto.Session{{MachineID: "box", SessionID: "s_dev", State: proto.StateWorking}}
	if _, err := h.hand(pass()); err != nil {
		t.Fatal(err)
	}
}

// The last stage passed, but the task could not be put up for its review: the same result again tries that, and nothing else.
func TestSupervisorRetriesTheReviewOfAPassedPipeline(t *testing.T) {
	h := newSupervisorHost(reviewNotStarted(t))
	h.reviewErr = errors.New("the store did not answer")
	for try := 1; try <= 2; try++ {
		if note, err := h.hand(pass()); err != nil || !strings.Contains(note, "the store did not answer") || !strings.Contains(note, "same result again") || h.reviews != try {
			t.Fatalf("try %d: %q, %v, asked for the review %d times", try, note, err, h.reviews)
		}
	}
	h.reviewErr = nil
	revision := h.doc(t).Revision
	if note, err := h.hand(pass()); err != nil || !strings.Contains(note, "recorded already") || h.reviews != 3 {
		t.Fatalf("%q, %v, asked for the review %d times", note, err, h.reviews)
	}
	if p := h.doc(t); p.Revision != revision || h.dispatched != 0 || p.State != assistantwire.RolePipelinePendingReview {
		t.Fatalf("%+v, dispatched %d", p, h.dispatched)
	}
	// An earlier stage's result sent again has nothing to do with the review.
	earlier := assistantwire.RolePipelineStageResult{StageIndex: 1, Round: 1, Verdict: "pass", Reviewed: "built it", Head: devHead}
	h.testCASStore.doc.Attempts = append([]assistantwire.RolePipelineAttempt{{StageIndex: 1, Round: 1, Kind: assistantwire.RoleReceiptDone, Accepted: true,
		Supervisor: supervisorID, Summary: "built it", Head: devHead}}, h.testCASStore.doc.Attempts...)
	if note, err := h.hand(earlier); err != nil || !strings.Contains(note, "recorded already") || h.reviews != 3 {
		t.Fatalf("%q, %v, asked for the review %d times", note, err, h.reviews)
	}
	for name, facts := range map[string]TaskFacts{"parked": {Waiting: true}, "closed": {Closed: true}, "held": {OwnerHeld: true}, "deciding": {DecisionOpen: true}} {
		h.facts = facts // a review asked for now would end it
		if note, err := h.hand(pass()); err != nil || !strings.Contains(note, "recorded already") || !strings.Contains(note, "asked for no review") || h.reviews != 3 {
			t.Fatalf("%s: %q, %v, asked for the review %d times", name, note, err, h.reviews)
		}
	}
	h.facts, h.reviewErr = TaskFacts{}, ErrConflict // another write came first, twice
	for try := 4; try <= 5; try++ {
		if note, err := h.hand(pass()); err != nil || !strings.Contains(note, "asked for no review") || !strings.Contains(note, "same result again") || h.reviews != try {
			t.Fatalf("conflict: %q, %v, asked for the review %d times", note, err, h.reviews)
		}
	}
	h.reviewErr = nil
	if note, err := h.hand(pass()); err != nil || strings.Contains(note, "no review") || h.reviews != 6 {
		t.Fatalf("after the conflict: %q, %v, asked for the review %d times", note, err, h.reviews)
	}
	h.facts = TaskFacts{ReadFailed: true}
	if note, err := h.hand(pass()); err != nil || !strings.Contains(note, "same result again") || h.reviews != 6 {
		t.Fatalf("unread: %q, %v, asked for the review %d times", note, err, h.reviews)
	}
	h.facts = TaskFacts{}
	h.replaced = true // somebody else's task by now
	if _, err := h.hand(pass()); !errors.Is(err, ErrNotAllowed) || h.reviews != 6 {
		t.Fatalf("%v, asked for the review %d times", err, h.reviews)
	}
}

// What follows could not start: the supervisor is told, and the same result again starts nothing.
func TestSupervisorIsToldWhenTheNextStageCannotStart(t *testing.T) {
	h := newSupervisorHost(reviewNotStarted(t))
	h.dispatchErr = errors.New("the computer is offline")
	in := pass()
	in.Verdict, in.Findings = "changes", []string{"x"}
	if note, err := h.hand(in); err != nil || !strings.Contains(note, "is recorded") || !strings.Contains(note, "offline") || !strings.Contains(note, "needs_user at stage 2/3 (@dev)") {
		t.Fatalf("%q, %v", note, err)
	}
	if note, err := h.hand(in); err != nil || !strings.Contains(note, "recorded already") || h.dispatched != 1 {
		t.Fatalf("%q, %v, dispatched %d", note, err, h.dispatched)
	}
	// Other words are another result, and the pipeline has gone on.
	in.Findings = append(in.Findings, "y")
	if _, err := h.hand(in); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("added findings were taken for recorded: %v", err)
	}
}

// A review that asked for changes with no round left stays where it is: its Agent has it still.
func TestReviewerOutOfRoundsKeepsItsStage(t *testing.T) {
	p, now := testPipeline(t, 0), time.Now()
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 1, MachineID: "box", SessionID: "s_dev", At: now}}
	step := func(in assistantwire.RolePipelineReceipt) {
		t.Helper()
		now = now.Add(time.Second)
		if p.State == assistantwire.RolePipelineNeedsUser {
			p.State = assistantwire.RolePipelineRunning // the owner's retry
		}
		if _, err := Decide(p, in, now); err != nil {
			t.Fatal(err)
		}
	}
	step(assistantwire.RolePipelineReceipt{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md"})
	step(assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: devHead})
	if !BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "s_review"}, now.Add(time.Millisecond)) {
		t.Fatal("not bound")
	}
	step(assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Head: devHead, Verdict: "changes", Findings: []string{"a race"}})
	step(assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptBlocked, Summary: "refused", NotStarted: assistantwire.RolePipelineStartRefused})
	if !boundThisRound(p) || stageNotStarted(p) {
		t.Fatal("the reviewer was forgotten")
	}
	if _, err := newSupervisorHost(p).hand(pass()); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("passed over the reviewer's changes: %v", err)
	}
	// The owner gives the stage to another role, which cannot start: the old reviewer has it no more.
	p.State, p.HotSwaps = assistantwire.RolePipelineRunning, []assistantwire.RolePipelineHotSwap{{StageIndex: 2, FromRole: "@review", ToRole: "@core", At: now.Add(time.Second)}}
	now = now.Add(2 * time.Second)
	step(assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptBlocked, Summary: "refused", NotStarted: assistantwire.RolePipelineNoReadonlyAgent})
	if !stageNotStarted(p) {
		t.Fatal("the new role never started")
	}
	h := newSupervisorHost(p)
	h.sessions = []proto.Session{{MachineID: "box", SessionID: "s_review", State: proto.StateWorking}}
	if _, err := h.hand(pass()); err == nil || !strings.Contains(err.Error(), "still working") {
		t.Fatalf("beside the old reviewer: %v", err)
	}
}

func TestSupervisorAnswersAParallelStageNobodyStarted(t *testing.T) {
	p := parallelPipeline(t, 2, "@review", "@qa")
	for _, role := range p.Stages[1].ParallelRoles {
		if !SeatFailed(p, 1, role, "it could not start", time.Now()) {
			t.Fatal("the seat did not fail")
		}
	}
	if _, settled := SettleSeats(p, time.Now()); !settled || p.State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("settled %v, %s", settled, p.State)
	}
	in := assistantwire.RolePipelineStageResult{StageIndex: 1, Round: 1, Verdict: "changes", Reviewed: "checked both", Head: strings.Repeat("a", 40), Findings: []string{"a race"}}
	h := newSupervisorHost(p)
	if _, err := h.hand(in); err != nil {
		t.Fatal(err)
	}
	if got := h.doc(t).Reworks[0].Findings; len(got) != 1 || got[0] != "a race" {
		t.Fatalf("the findings pass for the seats': %q", got)
	}
	p.Stages[1].VerifySeats[0].SessionID = "s_seat"
	if _, err := newSupervisorHost(p).hand(in); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("a seat had an Agent: %v", err)
	}
}

// Whatever kept the stage from starting is recorded as that, so that its supervisor can answer for it.
func TestAStageThatCouldNotStartSaysSo(t *testing.T) {
	last := func(p *assistantwire.RolePipeline) string { return p.Attempts[len(p.Attempts)-1].NotStarted }
	h := atReview(t)
	h.refusal = errors.New("the computer is offline")
	p, _ := h.snapshot()
	if err := HandoffStage(t.Context(), h, "t1", p, 2); err == nil {
		t.Fatal("the stage went on")
	}
	if p, _ = h.snapshot(); last(p) != assistantwire.RolePipelineStartRefused || !stageNotStarted(p) {
		t.Fatalf("no route to the computer: %+v", p.Attempts)
	}
	h = atReview(t)
	p, _ = h.snapshot()
	if err := PrepareDelivery(p, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", ReadOnly: true}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	h.pipeline = p
	if err := FinishDelivery(t.Context(), h.Delivery("t1"), p.Delivery, "", "", errors.New("the computer refused"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if p, _ = h.snapshot(); last(p) != assistantwire.RolePipelineStartRefused || !stageNotStarted(p) {
		t.Fatalf("the computer refused: %+v", p.Attempts)
	}
	// An Agent started and only then failed its check: it is there.
	h = atReview(t)
	p, _ = h.snapshot()
	if err := PrepareDelivery(p, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", ReadOnly: true}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	h.pipeline = p
	if err := FinishDelivery(t.Context(), h.Delivery("t1"), p.Delivery, "s_new", "", errors.New("wrong permissions"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if p, _ = h.snapshot(); last(p) != assistantwire.RolePipelineAgentNotTaken || stageNotStarted(p) {
		t.Fatalf("an Agent that started counts as none: %+v", p.Attempts)
	}
	// The message to an Agent that is there was refused.
	h = atReview(t)
	p, _ = h.snapshot()
	if err := PrepareDelivery(p, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "s_dev"}, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	h.pipeline = p
	if err := FinishDelivery(t.Context(), h.Delivery("t1"), p.Delivery, "", "", errors.New("the computer refused"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if p, _ = h.snapshot(); last(p) != assistantwire.RolePipelineAgentNotTaken || stageNotStarted(p) {
		t.Fatalf("an Agent that is there counts as none: %+v", p.Attempts)
	}
}

// A document from before the reason was kept: the stage was blocked and no Agent was ever bound to it in this round.
func TestStageNotStartedWithoutARecordedReason(t *testing.T) {
	p := reviewNotStarted(t)
	p.Attempts[len(p.Attempts)-1].NotStarted = ""
	if stageNotStarted(p) {
		t.Fatal("no Agent of this pipeline was ever recorded, so any may have reported")
	}
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 1, MachineID: "box", SessionID: "s_dev", At: p.CreatedAt}}
	if !stageNotStarted(p) {
		t.Fatal("never bound, and not told")
	}
	entered := p.Attempts[1].At
	p.StageSessions = append(p.StageSessions, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", SessionID: "s_old", At: entered.Add(-time.Hour)})
	if stageNotStarted(p) {
		t.Fatal("without a reason, an Agent of an earlier round may have reported")
	}
	p.Attempts[len(p.Attempts)-1].NotStarted = assistantwire.RolePipelineStartRefused
	if !stageNotStarted(p) {
		t.Fatal("an Agent of an earlier round was taken for this one's")
	}
	p.StageSessions[1].At = entered
	if stageNotStarted(p) {
		t.Fatal("an Agent has the stage")
	}
}

// Whatever the owner, the stage's Agent and the supervisor do in whichever order: a stage passes at most once a round, the supervisor's counts only for a stage nobody had or that was handed to it, and a refusal changes nothing.
func TestSupervisorResultAmongOtherWriters(t *testing.T) {
	facts := TaskFacts{SupervisorSession: supervisorID, Lang: "en"}
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Unix(1_700_000_000, 0).UTC()
		p := testPipeline(t, rapid.IntRange(0, 2).Draw(rt, "rework budget"))
		p.CreatedAt = now
		h := newSupervisorHost(p)
		put := func(p *assistantwire.RolePipeline) {
			if _, err := h.save(p, h.rev, now); err != nil {
				rt.Fatal(err)
			}
		}
		had := map[[2]int]bool{} // an Agent had this stage in this round
		refused := false         // the last thing that happened to the stage is a start that was refused
		for range rapid.IntRange(1, 30).Draw(rt, "steps") {
			now = now.Add(time.Second)
			p := h.doc(t)
			active := p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework
			switch rapid.SampledFrom([]string{"refused start", "bind", "agent", "blocked", "retry", "handoff", "supervisor", "supervisor"}).Draw(rt, "op") {
			case "refused start":
				if active && !p.HandedOffToSupervisor {
					if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: "refused",
						NotStarted: assistantwire.RolePipelineStartRefused}, now); err == nil {
						put(p)
						refused = true
					}
				}
			case "bind":
				if active && !p.HandedOffToSupervisor && BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: p.Current, MachineID: "box",
					SessionID: assistantwire.RolePipelineSessionID("s_" + p.Stages[p.Current].ID)}, now) {
					put(p)
					had[[2]int{p.Current, p.ReworkRounds + 1}] = true
				}
			case "agent", "blocked":
				if session, ok := StageSessionFor(p, p.Current); active && ok {
					if _, err := Reporter(p, "box", string(session.SessionID)); err == nil {
						in := rapidValidReceipt(rt, p)
						if _, err := Decide(p, in, now); err == nil {
							put(p)
							refused = false
						}
					}
				}
			case "retry", "handoff":
				action := assistantwire.RolePipelineRecoveryActionHandoffSupervisor
				if rapid.Bool().Draw(rt, "retry") {
					action = assistantwire.RolePipelineRecoveryActionRetryStage
				}
				if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: action}, facts, now); err == nil {
					put(p)
					refused = false
				}
			case "supervisor":
				in := assistantwire.RolePipelineStageResult{
					StageIndex: p.Current + rapid.SampledFrom([]int{0, 0, 0, 0, -1, 1}).Draw(rt, "stage off by"),
					Round:      p.ReworkRounds + 1 + rapid.SampledFrom([]int{0, 0, 0, 0, -1, 1}).Draw(rt, "round off by"),
					Verdict:    rapid.SampledFrom([]string{"pass", "pass", "changes", ""}).Draw(rt, "verdict"),
					Reviewed:   rapid.SampledFrom([]string{"read it", "read it", ""}).Draw(rt, "reviewed"),
					Head:       rapid.SampledFrom([]string{LastProducedHead(p), LastProducedHead(p), rapidFullHead(40, 'c'), ""}).Draw(rt, "head"),
					Findings:   []string{"fix this"}, ArtifactRef: "doc.md",
				}
				may := p.HandedOffToSupervisor && p.State != assistantwire.RolePipelinePendingReview || refused && !had[[2]int{p.Current, p.ReworkRounds + 1}]
				waiting := may && in.StageIndex == p.Current && in.Round == p.ReworkRounds+1
				repeated := !waiting && supervisorRecorded(p, supervisorID, &in)
				before, _ := json.Marshal(p)
				_, err := SupervisorResult(t.Context(), h, "t1", supervisorID, &in, func() bool { return true }, now)
				after := h.doc(t)
				raw, _ := json.Marshal(after)
				if (err != nil || repeated) && string(raw) != string(before) {
					rt.Fatalf("refused (%v) or repeated, and changed:\n%s\n%s", err, before, raw)
				}
				if st := p.Stages[min(p.Current, len(p.Stages)-1)]; err != nil && may && in.StageIndex == p.Current && in.Round == p.ReworkRounds+1 &&
					in.Reviewed != "" && in.Verdict == "pass" && (!st.Contract.Commit || in.Head != "" && (!st.Contract.Verdict || in.Head == LastProducedHead(p))) {
					rt.Fatalf("refused a good result: %v\n%s", err, before)
				}
				if err == nil && !repeated {
					if !may || in.StageIndex != p.Current || in.Round != p.ReworkRounds+1 {
						rt.Fatalf("took %+v for %s", in, before)
					}
					if last := after.Attempts[len(after.Attempts)-1]; last.Supervisor != supervisorID || last.Summary != in.Reviewed || !last.Accepted {
						rt.Fatalf("recorded as %+v", last)
					}
					if after.HandedOffToSupervisor {
						rt.Fatal("the pipeline is still the supervisor's")
					}
					refused = false
				}
			}
			accepted := map[[2]int]int{}
			for _, a := range h.doc(t).Attempts {
				if a.Accepted && a.Verdict != assistantwire.RoleVerdictChanges {
					accepted[[2]int{a.StageIndex, a.Round}]++
				}
			}
			for at, n := range accepted {
				if n > 1 {
					rt.Fatalf("stage %d passed %d times in round %d", at[0], n, at[1])
				}
			}
		}
	})
}

// The supervisor, twice, and the owner's retry at the same moment: one of them has the stage, and the others are told.
func TestSupervisorResultRacesTheOwnersRetry(t *testing.T) {
	for range 50 {
		h := newSupervisorHost(reviewNotStarted(t))
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { _, _ = h.hand(pass()) })
		}
		wg.Go(func() {
			p, _ := h.load()
			if _, err := ApplyRecovery(p, assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage}, TaskFacts{}, time.Now()); err == nil {
				_, _ = h.save(p, p.Revision, time.Now())
			}
		})
		wg.Wait()
		p := h.doc(t)
		passed := 0
		for _, a := range p.Attempts {
			if a.Accepted && a.StageIndex == 2 {
				passed++
			}
		}
		if retried := p.State == assistantwire.RolePipelineRunning; retried && passed != 0 || !retried && (passed != 1 || h.reviews == 0) {
			t.Fatalf("state %s, %d results, %d reviews", p.State, passed, h.reviews)
		}
	}
}
