package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type fataler interface{ Fatal(...any) }

// handOverHost is a task whose supervisor can be reached or not. The messages that arrived are kept as the relay keeps
// them: one that is there already, looked for from the time the caller names, is not sent again.
type handOverHost struct {
	recoveryFixture
	told []string // "stage/round supervisor", as they arrived
	logs []string
	has  map[string]time.Time
	down bool // the message does not arrive
	mute bool // it arrives and nobody says so
	off  bool // the task has a supervisor that is not to be told: supervision is off, or it takes no such messages
	read int  // how often the task was read in full
}

func newHandOverHost(p *assistantwire.RolePipeline) *handOverHost {
	store := newTestCASStore(p)
	store.rev, store.doc.Revision = 1, 1 // as saved: 0 asks for no particular revision
	return &handOverHost{recoveryFixture: recoveryFixture{testCASStore: store, lang: "en", facts: TaskFacts{Lang: "en", SupervisorSession: supervisorID}}, has: map[string]time.Time{}}
}

// raw is the saved document itself, to be changed behind the store's back.
func (h *handOverHost) raw() *assistantwire.RolePipeline { return &h.testCASStore.doc }

func (h *handOverHost) Supervisor(ctx context.Context, id string) string {
	if h.off {
		return ""
	}
	return h.recoveryFixture.Supervisor(ctx, id)
}

func (h *handOverHost) TaskFacts(ctx context.Context, id string) TaskFacts {
	h.mu.Lock()
	h.read++
	h.mu.Unlock()
	return h.recoveryFixture.TaskFacts(ctx, id)
}

func (h *handOverHost) NotifySupervisor(ctx context.Context, id string, p *assistantwire.RolePipeline, key, note string, since time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return NotifySupervisorFor(ctx, id, p, key, note, since, "en", func(context.Context, string) (string, string, bool) {
		return h.facts.SupervisorSession, "Title", !h.off
	},
		func(_, sig, _ string, since time.Time) error {
			if sent, ok := h.has[sig+p.Supervisor]; ok && !sent.Before(since) {
				return nil
			}
			if h.down {
				return errors.New("no answer")
			}
			h.has[sig+p.Supervisor] = p.UpdatedAt
			h.told = append(h.told, fmt.Sprintf("%d/%d %s", p.Current, p.ReworkRounds+1, p.Supervisor))
			if h.mute {
				return errors.New("no confirmation")
			}
			return nil
		})
}

// sweep is one pass of the manager's half-minute timer over what the cache says is outstanding.
func (h *handOverHost) sweep(t fataler, now time.Time) {
	PollPending(context.Background(), Outstanding(map[string]*assistantwire.RolePipeline{"t1": h.doc(t)}), now,
		func(string) (TaskFacts, bool) { return h.facts, true },
		func(context.Context, string, *assistantwire.RolePipeline, time.Time) error { return nil },
		func(ctx context.Context, id string, now time.Time) error { return ReconcileRecovery(ctx, h, id, now) },
		func(format string, args ...any) { h.logs = append(h.logs, fmt.Sprintf(format, args...)) })
}

// sweeps passes for as long as d, every half minute, and returns the time after.
func (h *handOverHost) sweeps(t fataler, now time.Time, d time.Duration) time.Time {
	for end := now.Add(d); now.Before(end); now = now.Add(30 * time.Second) {
		h.sweep(t, now)
	}
	return now
}

func (h *handOverHost) doc(t fataler) *assistantwire.RolePipeline {
	p, err := h.load()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (h *handOverHost) put(t fataler, p *assistantwire.RolePipeline, now time.Time) {
	if _, err := h.save(p, p.Revision, now); err != nil {
		t.Fatal(err)
	}
}

// refuse records that the current stage was refused with why.
func (h *handOverHost) refuse(t fataler, why string, now time.Time) {
	p := h.doc(t)
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: "refused", NotStarted: why}, now); err != nil {
		t.Fatal(err)
	}
	h.put(t, p, now)
}

func (h *handOverHost) ownerRetries(t fataler, now time.Time) {
	if _, _, err := Recover(context.Background(), h, "t1", assistantwire.RolePipelineRecoverRequest{
		Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "retry-" + now.String()}, now); err != nil {
		t.Fatal(err)
	}
}

func (h *handOverHost) wasTold(t *testing.T, want ...string) {
	t.Helper()
	if !slices.Equal(h.told, want) {
		t.Fatalf("told %v, want %v\n%+v", h.told, want, h.doc(t))
	}
}

const first = "2/1 " + supervisorID

func refusedReview(t *testing.T) (*handOverHost, time.Time) {
	t.Helper()
	return newHandOverHost(reviewNotStarted(t)), time.Now().Add(time.Minute)
}

func TestAStageThatDidNotStartGoesToTheSupervisorOnce(t *testing.T) {
	h, now := refusedReview(t)
	h.sweep(t, now)
	h.read = 0
	now = h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t, first)
	p := h.doc(t)
	if !handedOffActive(p) || p.Supervisor != supervisorID || len(h.logs) != 0 || h.read != 0 {
		t.Fatalf("%+v, log %v, read %d times after it was told", p, h.logs, h.read)
	}
	if err := supervisorMaySettle(p, &assistantwire.RolePipelineStageResult{StageIndex: 2, Round: 1}); err != nil {
		t.Fatal(err)
	}
	// The owner starts it again and it is refused again: they know, and the supervisor was told.
	h.ownerRetries(t, now)
	if h.doc(t).HandedOffToSupervisor {
		t.Fatal("the owner's retry did not take it back")
	}
	h.refuse(t, assistantwire.RolePipelineStartRefused, now)
	h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t, first)
	if p = h.doc(t); p.HandedOffToSupervisor || p.State != assistantwire.RolePipelineNeedsUser {
		t.Fatalf("%+v", p)
	}
}

// What the task and the document look like decides whether a stage is handed over now, later or not at all.
func TestWhenAStageIsNotHandedOver(t *testing.T) {
	old := func(h *handOverHost) { // from before the reason was kept, with an Agent on record for the stage before
		p := h.raw()
		p.Attempts[len(p.Attempts)-1].NotStarted = ""
		p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 1, MachineID: "box", SessionID: "s_dev", At: p.CreatedAt}}
	}
	now := time.Now().Add(time.Minute)
	for name, tc := range map[string]struct {
		facts TaskFacts
		doc   func(*handOverHost)
		later bool // handed over once the facts are clear
	}{
		"cannot be read":  {facts: TaskFacts{ReadFailed: true}, later: true},
		"waits":           {facts: TaskFacts{Waiting: true}, later: true},
		"owner decides":   {facts: TaskFacts{DecisionOpen: true}, later: true},
		"owner holds it":  {facts: TaskFacts{OwnerHeld: true}, later: true},
		"owner checks it": {facts: TaskFacts{UserCheck: true}, later: true},
		"start failed":    {facts: TaskFacts{StartFailed: true}, later: true},
		"closed":          {facts: TaskFacts{Closed: true}, later: true},
		"no supervisor":   {facts: TaskFacts{SupervisorSession: "-"}, later: true},
		"supervision off": {doc: func(h *handOverHost) { h.off = true }},
		"archived":        {doc: func(h *handOverHost) { h.raw().ArchivedAt = now }},
		"cancelled":       {doc: func(h *handOverHost) { h.raw().State = assistantwire.RolePipelineCancelled }},
		"being started":   {doc: func(h *handOverHost) { h.raw().Delivery = &assistantwire.RoleStageDelivery{Key: "k"} }},
		"the owner's retry under way": {doc: func(h *handOverHost) {
			h.raw().RecoveryOps = append(h.raw().RecoveryOps, assistantwire.RolePipelineRecoveryOp{Key: "k", Action: assistantwire.RolePipelineRecoveryActionRetryStage,
				Pending: true, ClaimedAt: now, ClaimUntil: now.Add(time.Hour), DocCreatedAt: h.raw().CreatedAt, StageIndex: 2})
		}},
		"Agent not recorded": {doc: func(h *handOverHost) {
			h.raw().Attempts[len(h.raw().Attempts)-1].NotStarted = assistantwire.RolePipelineAgentNotTaken
		}},
		"Agent not recorded, then refused": {doc: func(h *handOverHost) {
			last := h.raw().Attempts[len(h.raw().Attempts)-1]
			last.NotStarted, last.At = assistantwire.RolePipelineAgentNotTaken, last.At.Add(-time.Millisecond)
			h.raw().Attempts = append(h.raw().Attempts[:len(h.raw().Attempts)-1], last, h.raw().Attempts[len(h.raw().Attempts)-1])
		}},
		"its Agent's own block": {doc: func(h *handOverHost) {
			h.raw().Attempts[len(h.raw().Attempts)-1].NotStarted = ""
			BindStageSession(h.raw(), assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "m", SessionID: "reviewer"}, now)
		}},
		// A read-only Agent is not checked after its start, so none can have been started and not recorded.
		"old, a read-only stage": {facts: TaskFacts{Waiting: true}, later: true, doc: func(h *handOverHost) { old(h); h.raw().Stages[2].ReadOnly = true }},
		"old, a writing stage":   {doc: func(h *handOverHost) { old(h); h.raw().Stages[2].ReadOnly = false }},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := refusedReview(t)
			if tc.doc != nil {
				tc.doc(h)
			}
			clear := h.facts
			if tc.facts != (TaskFacts{}) {
				h.facts = tc.facts
				h.facts.SupervisorSession = strings.Trim(cmpOr(tc.facts.SupervisorSession, supervisorID), "-")
			}
			before := h.doc(t)
			h.sweep(t, now)
			h.wasTold(t)
			// Nothing is tried either: a try that is refused would be in the log every half minute.
			if after := h.doc(t); after.Revision != before.Revision || len(h.logs) != 0 {
				t.Fatalf("revision %d to %d, log %v", before.Revision, after.Revision, h.logs)
			}
			h.facts = clear
			h.sweep(t, now.Add(time.Minute))
			if got := len(h.told) == 1; got != tc.later {
				t.Fatalf("told %v once the task is clear", h.told)
			}
		})
	}
}

// Whether the message arrived, whether anybody said so, and what the task did meanwhile. The supervisor the task has now
// is told, none twice, and the stage is shown as handed over to that one or as waiting for the owner.
func TestHandOverByWhatBecameOfTheMessage(t *testing.T) {
	type step func(*testing.T, *handOverHost, time.Time)
	to := func(names ...string) step { // for an hour each
		return func(t *testing.T, h *handOverHost, now time.Time) {
			for _, name := range names {
				h.facts.SupervisorSession = name
				now = h.sweeps(t, now, time.Hour)
			}
		}
	}
	retry := func(t *testing.T, h *handOverHost, now time.Time) {
		h.ownerRetries(t, now)
		h.sweep(t, now)
		h.refuse(t, assistantwire.RolePipelineStartRefused, now.Add(time.Second))
	}
	closed := func(t *testing.T, h *handOverHost, now time.Time) {
		h.facts.Closed = true
		h.sweeps(t, now, time.Hour)
		h.facts.Closed = false
	}
	const next, last = "conv_next", "conv_last"
	for name, tc := range map[string]struct {
		down, mute bool // at the first try
		then       step
		told       []string
		has        string // the supervisor that has the stage at the end, "" for the owner
	}{
		"arrived":                            {told: []string{supervisorID}, has: supervisorID},
		"not arrived at first":               {down: true, told: []string{supervisorID}, has: supervisorID},
		"arrived unconfirmed":                {mute: true, told: []string{supervisorID}, has: supervisorID},
		"arrived, another supervisor":        {then: to(next), told: []string{supervisorID, next}, has: next},
		"not arrived, another supervisor":    {down: true, then: to(next), told: []string{next}, has: next},
		"unconfirmed, another supervisor":    {mute: true, then: to(next), told: []string{supervisorID, next}, has: next},
		"arrived, two others in turn":        {then: to(next, last), told: []string{supervisorID, next, last}, has: last},
		"arrived, another one and back":      {then: to(next, supervisorID), told: []string{supervisorID, next}, has: supervisorID},
		"arrived, none any more":             {then: to(""), told: []string{supervisorID}},
		"not arrived, none any more":         {down: true, then: to("")},
		"arrived, none and the same one":     {then: to("", supervisorID), told: []string{supervisorID}, has: supervisorID},
		"not arrived, none and the same one": {down: true, then: to("", supervisorID), told: []string{supervisorID}, has: supervisorID},
		"arrived, none and another one":      {then: to("", next), told: []string{supervisorID, next}, has: next},
		"arrived, the owner's retry refused": {then: retry, told: []string{supervisorID}},
		"not arrived, the owner's retry":     {down: true, then: retry},
		"unconfirmed, the owner's retry":     {mute: true, then: retry, told: []string{supervisorID}},
		"the owner's retry, another one after": {then: func(t *testing.T, h *handOverHost, now time.Time) {
			retry(t, h, now)
			to(next)(t, h, now.Add(time.Minute))
		}, told: []string{supervisorID}},
		"given up, then the owner's retry": {down: true, then: func(t *testing.T, h *handOverHost, now time.Time) {
			h.facts.SupervisorSession = next
			h.sweep(t, now.Add(time.Minute))
			retry(t, h, now.Add(time.Minute))
		}},
		"arrived, closed and reopened":        {then: closed, told: []string{supervisorID}, has: supervisorID},
		"not arrived, closed and reopened":    {down: true, then: closed, told: []string{supervisorID}, has: supervisorID},
		"arrived, supervision turned off":     {then: func(_ *testing.T, h *handOverHost, _ time.Time) { h.off = true }, told: []string{supervisorID}},
		"not arrived, supervision turned off": {down: true, then: func(_ *testing.T, h *handOverHost, _ time.Time) { h.off = true }},
	} {
		t.Run(name, func(t *testing.T) {
			h, now := refusedReview(t)
			h.down, h.mute = tc.down, tc.mute
			h.sweep(t, now)
			now, h.down, h.mute = now.Add(time.Minute), false, false
			if tc.then != nil {
				tc.then(t, h, now)
			}
			now = now.Add(4 * time.Hour)
			now = h.sweeps(t, now, time.Hour)
			var want []string
			for _, supervisor := range tc.told {
				want = append(want, "2/1 "+supervisor)
			}
			h.wasTold(t, want...)
			p := h.doc(t)
			sum := SummaryWithFacts(p, nil, now, h.facts)
			owner := sum.AttentionState == assistantwire.RolePipelineAttentionStateOwnerActionRequired
			if tc.has != "" && (!handedOffActive(p) || p.Supervisor != tc.has || owner) || tc.has == "" && (p.HandedOffToSupervisor || !stageNotStarted(p) || !owner) {
				t.Fatalf("handed over %v to %q, notified %v, state %s, shown as %s; want it with %q", p.HandedOffToSupervisor, p.Supervisor, !p.HandoffNotifiedAt.IsZero(), p.State, sum.AttentionState, tc.has)
			}
			// It is settled: another hour of passes changed nothing more and read nothing.
			h.read, h.logs = 0, nil
			before := p.Revision
			h.sweeps(t, now, time.Hour)
			if p = h.doc(t); p.Revision != before || h.read != 0 || len(h.logs) != 0 {
				t.Fatalf("revision %d to %d, read %d times, log %v", before, p.Revision, h.read, h.logs)
			}
		})
	}
}

// Something of the owner's that comes up before the message went out holds it back.
func TestHandOverWaitsForTheOwner(t *testing.T) {
	h, now := refusedReview(t)
	h.down = true
	h.sweep(t, now)
	h.down, h.facts.DecisionOpen = false, true
	now = h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t)
	h.facts.DecisionOpen = false
	h.sweeps(t, now, time.Hour)
	h.wasTold(t, first)
}

// A supervisor that cannot be reached for hours is tried now and then, not at every pass, and the owner sees that the
// stage waits.
func TestASupervisorThatCannotBeReached(t *testing.T) {
	h, now := refusedReview(t)
	h.down = true
	before := h.doc(t).Revision
	now = h.sweeps(t, now, 4*time.Hour)
	p := h.doc(t)
	if tries := len(h.logs); tries < 40 || tries > 60 || p.Revision-before > 2*int64(tries)+1 || len(p.RecoveryOps) != 1 {
		t.Fatalf("%d tries, %d saves, %d operations", tries, p.Revision-before, len(p.RecoveryOps))
	}
	if sum := SummaryWithFacts(p, nil, now, h.facts); sum.AttentionState != assistantwire.RolePipelineAttentionStateOwnerActionRequired {
		t.Fatalf("shown as %s, %q", sum.AttentionState, sum.HumanReason)
	}
	h.down = false
	h.sweeps(t, now, autoHandOverWaitMost+time.Minute)
	h.wasTold(t, first)
}

// A task that is closed before the message went out, or after the supervisor changed, is left alone, and nothing is tried
// again and again.
func TestHandOverOfATaskThatWasClosed(t *testing.T) {
	h, now := refusedReview(t)
	h.down = true
	h.sweep(t, now)
	h.down, h.facts.Closed, h.logs = false, true, nil
	now = h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t)
	if p := h.doc(t); len(h.logs) > 1 || hasPendingRecovery(p) {
		t.Fatalf("log %v, %+v", h.logs, p.RecoveryOps)
	}
	h.facts.Closed = false
	h.sweeps(t, now, time.Hour)
	h.wasTold(t, first)

	h.raw().State, h.facts.SupervisorSession, h.logs = assistantwire.RolePipelineCancelled, "conv_next", nil
	h.sweeps(t, now.Add(2*time.Hour), time.Hour)
	h.wasTold(t, first)
	if len(h.logs) != 0 {
		t.Fatalf("log %v", h.logs)
	}
}

// Managers that look at the same moment: one of them sends the message.
func TestManagersHandOverOnce(t *testing.T) {
	for range 50 {
		h, now := refusedReview(t)
		var all sync.WaitGroup
		for range 6 {
			all.Go(func() { _ = ReconcileRecovery(context.Background(), h, "t1", now) })
		}
		all.Wait()
		h.sweeps(t, now.Add(time.Hour), time.Hour)
		h.wasTold(t, first)
	}
}

func TestAParallelStageNobodyStartedIsHandedOver(t *testing.T) {
	p, now := parallelPipeline(t, 2, "@review", "@qa"), time.Now().Add(time.Minute)
	for _, role := range p.Stages[1].ParallelRoles {
		if !SeatFailed(p, 1, role, "it could not start", now) {
			t.Fatal("the seat did not fail")
		}
	}
	if _, settled := SettleSeats(p, now); !settled {
		t.Fatal("not settled")
	}
	h := newHandOverHost(p)
	h.sweeps(t, now, time.Hour)
	h.wasTold(t, "1/1 "+supervisorID)
	p.Stages[1].VerifySeats[0].SessionID = "s_seat"
	h = newHandOverHost(p)
	h.sweeps(t, now, time.Hour)
	h.wasTold(t)
}

// The owner handed it over themselves and the supervisor changed before the message arrived: that stays the owner's.
func TestTheOwnersOwnHandOverIsLeftAlone(t *testing.T) {
	h, now := refusedReview(t)
	h.down = true
	_, _, err := Recover(context.Background(), h, "t1", assistantwire.RolePipelineRecoverRequest{
		Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "owner"}, now)
	if err == nil {
		t.Fatal("the message arrived")
	}
	h.down, h.facts.SupervisorSession = false, "conv_next"
	h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t)
	if p := h.doc(t); len(p.RecoveryOps) != 1 || !p.RecoveryOps[0].Stale {
		t.Fatalf("%+v", p.RecoveryOps)
	}
}

// Every stage that does not start is handed over, not only the first one.
func TestTheNextStageIsHandedOverToo(t *testing.T) {
	h, now := newHandOverHost(testPipeline(t, 2)), time.Now().Add(time.Minute)
	h.refuse(t, assistantwire.RolePipelineStartRefused, now)
	h.sweep(t, now)
	p := h.doc(t)
	if _, err := decideForSupervisor(p, supervisorID, &assistantwire.RolePipelineStageResult{Round: 1, Verdict: "pass", Reviewed: "looked", ArtifactRef: "notes.md"}, now); err != nil {
		t.Fatal(err)
	}
	h.put(t, p, now)
	h.refuse(t, assistantwire.RolePipelineStartRefused, now.Add(time.Second))
	h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t, "0/1 "+supervisorID, "1/1 "+supervisorID)
}

// The owner handed it over themselves, took it back and was refused: they know, and so does the supervisor.
func TestAStageTheOwnerHandedOverIsNotHandedOverAgain(t *testing.T) {
	for _, mute := range []bool{false, true} { // confirmed or not
		h, now := refusedReview(t)
		h.mute = mute
		if _, _, err := Recover(context.Background(), h, "t1", assistantwire.RolePipelineRecoverRequest{
			Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor, IdempotencyKey: "owner"}, now); (err != nil) != mute {
			t.Fatal(err)
		}
		h.mute = false
		h.ownerRetries(t, now.Add(time.Minute))
		h.sweep(t, now.Add(time.Minute)) // what is left of the first is given up
		h.refuse(t, assistantwire.RolePipelineStartRefused, now.Add(2*time.Minute))
		h.sweeps(t, now.Add(3*time.Minute), time.Hour)
		h.wasTold(t, first)
		if p := h.doc(t); p.HandedOffToSupervisor || !stageNotStarted(p) {
			t.Fatalf("confirmed %v: %+v", !mute, p)
		}
	}
}

// Sent back and refused again, the same stage is a new one to look at.
func TestTheNextRoundIsHandedOverAgain(t *testing.T) {
	h, now := refusedReview(t)
	h.sweep(t, now)
	p := h.doc(t)
	if _, err := decideForSupervisor(p, supervisorID, &assistantwire.RolePipelineStageResult{StageIndex: 2, Round: 1, Verdict: "changes", Reviewed: "read it", Head: devHead, Findings: []string{"fix it"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(p, assistantwire.RolePipelineReceipt{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: strings.Repeat("c", 40)}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	h.put(t, p, now)
	// An Agent that was not recorded in the round before is no reason to leave this one alone.
	h.raw().Attempts[2].NotStarted = assistantwire.RolePipelineAgentNotTaken
	h.refuse(t, assistantwire.RolePipelineNoReadonlyAgent, now.Add(2*time.Second))
	h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t, first, "2/2 "+supervisorID)
}

// Older operations are kept by their key alone; a hand-over among them still counts, and then nothing is looked at.
func TestAHandOverIsRememberedForLong(t *testing.T) {
	h, now := refusedReview(t)
	h.sweep(t, now)
	for range 21 {
		now = now.Add(time.Minute)
		h.ownerRetries(t, now)
		h.refuse(t, assistantwire.RolePipelineStartRefused, now)
	}
	h.read = 0
	h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t, first)
	if p := h.doc(t); len(p.RecoveryReceipts) == 0 || h.read != 0 {
		t.Fatalf("%d kept by key, read %d times", len(p.RecoveryReceipts), h.read)
	}
}

// A stage that goes back to the owner is nobody's, whatever is kept of older hand-overs: the next supervisor is told.
func TestAStageTakenBackForgetsOlderHandOvers(t *testing.T) {
	h, now := refusedReview(t)
	h.sweep(t, now)
	h.raw().RecoveryReceipts = map[string]assistantwire.RolePipelineRecoveryReceipt{
		autoHandOverStage(h.raw()) + "1:conv_before": {Action: assistantwire.RolePipelineRecoveryActionHandoffSupervisor}}
	h.facts.SupervisorSession = ""
	now = h.sweeps(t, now.Add(time.Minute), time.Hour)
	if p := h.doc(t); p.HandedOffToSupervisor || !stageNotStarted(p) {
		t.Fatalf("%+v", p)
	}
	h.facts.SupervisorSession = "conv_next"
	h.sweeps(t, now, time.Hour)
	h.wasTold(t, first, "2/1 conv_next")
}

// The owner's own retry in the same moment and the hand-over: one of them has the stage.
func TestHandOverAgainstTheOwnersRetry(t *testing.T) {
	h, now := refusedReview(t)
	seen := h.doc(t)
	h.ownerRetries(t, now)
	if err := handOverNotStarted(context.Background(), h, "t1", seen, now); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("a hand-over from before the retry: %v", err)
	}
	h.wasTold(t)
	if p := h.doc(t); p.HandedOffToSupervisor || h.redispatch != 1 {
		t.Fatalf("%+v", p)
	}
}

func TestHandOverMessageSaysWhy(t *testing.T) {
	h, now := refusedReview(t)
	h.raw().Attempts[len(h.raw().Attempts)-1].Summary = "nothing here can be held\nto reading"
	_, owner := SupervisorHandoffSignal("t1", "k", "", h.doc(t), "Title", "en")
	h.sweep(t, now)
	_, own := SupervisorHandoffSignal("t1", "k", "", h.doc(t), "Title", "en")
	if !strings.Contains(own, "did not start") || !strings.Contains(own, "not a failed review") || !strings.Contains(own, `"nothing here can be held to reading"`) ||
		strings.Contains(own, "The owner handed you") || !strings.Contains(own, `"round":1`) {
		t.Errorf("the manager's: %s", own)
	}
	if !strings.HasPrefix(owner, "The owner handed you") || strings.Contains(owner, "did not start") || strings.Contains(owner, "can be held") {
		t.Errorf("the owner's: %s", owner)
	}
}

// Stages are refused, run, retried, sent back and settled while the task's facts and supervisor change. A supervisor is
// told of a stage at most once in a round, and only while it supervises the task, no Agent can be at the stage and nothing
// of the owner's is open; and when nothing stands in the way, the supervisor the task has is told.
func TestHandOverAmongEverythingElse(t *testing.T) {
	kinds := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		h, now := newHandOverHost(testPipeline(t, 3)), time.Now()
		at := func(p *assistantwire.RolePipeline) string { return fmt.Sprintf("%d/%d", p.Current, p.ReworkRounds+1) }
		told, loose, had := map[string]bool{}, map[string]bool{}, map[string]bool{} // by stage and round
		owned := map[string]bool{}                                                  // the owner took it back after it was handed over
		free := func() bool {                                                       // a stage waits for somebody to start or do it
			p := h.doc(rt)
			return delivering(p) && !p.HandedOffToSupervisor
		}
		refused := false // the current stage was refused, and neither an Agent nor the owner took it since
		sweep := func(rt *rapid.T) {
			h.sweep(rt, now)
			for _, line := range h.told {
				where, to, _ := strings.Cut(line, " ")
				switch p := h.doc(rt); {
				case told[line]:
					rt.Fatalf("told twice: %s", line)
				case where != at(p) || loose[where] || had[where] || owned[where] || !refused:
					rt.Fatalf("told of %s, at %s, where an Agent or the owner may be: not recorded %v, had it %v, owned %v, refused %v", where, at(p), loose[where], had[where], owned[where], refused)
				case to != h.Supervisor(t.Context(), "t1") || factsBlockAuto(h.facts):
					rt.Fatalf("told %s while %+v", to, h.facts)
				}
				told[line] = true
				kinds["told"]++
			}
			h.told = nil
		}
		actions := map[string]func(*rapid.T){
			"refused": func(rt *rapid.T) {
				if !free() {
					rt.Skip()
				}
				h.refuse(rt, rapid.SampledFrom([]string{assistantwire.RolePipelineNoReadonlyAgent, assistantwire.RolePipelineStartRefused}).Draw(rt, "why"), now)
				refused = true
			},
			"started, not taken": func(rt *rapid.T) {
				if !free() {
					rt.Skip()
				}
				h.refuse(rt, assistantwire.RolePipelineAgentNotTaken, now)
				loose[at(h.doc(rt))], refused = true, true
			},
			"its Agent reports": func(rt *rapid.T) {
				if !free() {
					rt.Skip()
				}
				p := h.doc(rt)
				had[at(p)], refused = true, false
				BindStageSession(p, assistantwire.RolePipelineStageSession{StageIndex: p.Current, MachineID: "m", SessionID: assistantwire.RolePipelineSessionID("s" + now.String())}, now)
				in := assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: "needs an answer"}
				if rapid.Bool().Draw(rt, "done") {
					in.Kind, in.Head, in.ArtifactRef = assistantwire.RoleReceiptDone, devHead, "notes.md"
					if p.Stages[p.Current].Contract.Verdict {
						in.Verdict, in.Findings = "changes", []string{"fix it"}
					}
				}
				if _, err := Decide(p, in, now); err != nil {
					rt.Fatal(err)
				}
				h.put(rt, p, now)
			},
			"owner retries": func(rt *rapid.T) {
				p := h.doc(rt)
				if recoveryActionAllowed(p, assistantwire.RolePipelineRecoveryActionRetryStage, h.facts, "en") != nil {
					rt.Skip()
				}
				owned[at(p)] = owned[at(p)] || p.HandedOffToSupervisor && refused
				h.ownerRetries(rt, now)
				refused = false
			},
			"supervisor settles": func(rt *rapid.T) {
				p := h.doc(rt)
				if !handedOffActive(p) || p.State == assistantwire.RolePipelinePendingReview {
					rt.Skip()
				}
				in := &assistantwire.RolePipelineStageResult{StageIndex: p.Current, Round: p.ReworkRounds + 1, Verdict: "pass", Reviewed: "looked", Head: devHead, ArtifactRef: "notes.md"}
				if p.Stages[p.Current].Contract.Verdict {
					in.Verdict, in.Findings = "changes", []string{"fix it"}
				}
				where := at(p)
				if _, err := decideForSupervisor(p, assistantwire.RolePipelineSessionID(p.Supervisor), in, now); err != nil {
					rt.Fatal(err)
				}
				owned[where] = owned[where] || at(p) == where // out of rework rounds: settled, and still there for the owner
				h.put(rt, p, now)
				refused = false
			},
			"facts change": func(rt *rapid.T) {
				b := func(name string) bool { return rapid.IntRange(0, 9).Draw(rt, name) == 0 }
				h.facts = TaskFacts{Lang: "en", SupervisorSession: rapid.SampledFrom([]string{"", "conv_a", "conv_b", "conv_c"}).Draw(rt, "supervisor"),
					ReadFailed: b("unread"), Waiting: b("waits"), DecisionOpen: b("decision"), OwnerHeld: b("hold"), Closed: b("closed")}
				h.down, h.mute = rapid.IntRange(0, 3).Draw(rt, "down") == 0, rapid.IntRange(0, 3).Draw(rt, "mute") == 0
				h.off = rapid.IntRange(0, 9).Draw(rt, "off") == 0
			},
			"time": sweep,
		}
		// -short halves both checks and steps, so weight the walk toward a clean refusal and its sweep while keeping
		// every other action reachable. The weights only change how often each real transition is drawn.
		weights := []struct {
			name   string
			weight int
		}{
			{"refused", 6},
			{"time", 4},
			{"facts change", 3},
			{"started, not taken", 2},
			{"its Agent reports", 2},
			{"owner retries", 2},
			{"supervisor settles", 2},
		}
		weighted := make([]string, 0)
		for _, w := range weights {
			for range w.weight {
				weighted = append(weighted, w.name)
			}
		}
		rt.Repeat(map[string]func(*rapid.T){
			"weighted action": func(rt *rapid.T) {
				actions[rapid.SampledFrom(weighted).Draw(rt, "action")](rt)
			},
			"": func(*rapid.T) { now = now.Add(time.Minute) },
		})
		// The walk often ends while the stage is still free and nothing was refused. On most iterations take one more
		// legal refusal on the real post-walk state so the terminal sweep reaches a hand-off or owner end; a quarter of
		// iterations keep the untouched end state and still explore the no-wait path. The choice is local to this
		// iteration and changes no earlier action.
		if free() && rapid.IntRange(0, 3).Draw(rt, "end refuse") != 0 {
			h.refuse(rt, rapid.SampledFrom([]string{assistantwire.RolePipelineNoReadonlyAgent, assistantwire.RolePipelineStartRefused}).Draw(rt, "why"), now)
			refused = true
		}
		// Nothing stands in the way any more. Whoever supervises the task has a stage nobody could start, or the owner does.
		p := h.doc(rt)
		h.facts, h.down, h.mute, h.off = TaskFacts{Lang: "en", SupervisorSession: rapid.SampledFrom([]string{"conv_a", "conv_last", "conv_a", "", ""}).Draw(rt, "last")}, false, false, false
		waits := refused && !isTerminalState(p)
		due := waits && !loose[at(p)] && !had[at(p)] && !owned[at(p)] && h.facts.SupervisorSession != ""
		for range 4 {
			now = now.Add(autoHandOverWaitMost)
			sweep(rt)
		}
		switch p := h.doc(rt); {
		case due && (!told[at(p)+" "+h.facts.SupervisorSession] || !handedOffActive(p) || p.Supervisor != h.facts.SupervisorSession):
			rt.Fatalf("%s was refused; told %v, handed over to %q, and the task's supervisor is %q", at(p), told, p.Supervisor, h.facts.SupervisorSession)
		case waits && !due && (p.HandedOffToSupervisor || p.State != assistantwire.RolePipelineNeedsUser):
			rt.Fatalf("%s was refused and is nobody's: %+v", at(p), p)
		}
		if due {
			kinds["due at the end"]++
		} else if waits {
			kinds["the owner's at the end"]++
		}
	})
	if kinds["told"] == 0 || kinds["due at the end"] == 0 || kinds["the owner's at the end"] == 0 {
		t.Errorf("too little happened: %v", kinds)
	}
}
