package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// An owner's check changes nothing where something else already settles what the pipeline shows (#45410).
func TestUserCheckLeavesEverythingElseAlone(t *testing.T) {
	now := time.Now().UTC()
	running := func(t *testing.T) *assistantwire.RolePipeline { return stoppedStagePipeline(t, now) }
	escalated := func(t *testing.T) *assistantwire.RolePipeline {
		p, _, _ := manualNudgeFixture(t, now)
		return p
	}
	change := func(from func(*testing.T) *assistantwire.RolePipeline, set func(*assistantwire.RolePipeline)) func(*testing.T) *assistantwire.RolePipeline {
		return func(t *testing.T) *assistantwire.RolePipeline {
			p := from(t)
			set(p)
			return p
		}
	}
	working := []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}}
	for name, tc := range map[string]struct {
		facts    TaskFacts
		doc      func(*testing.T) *assistantwire.RolePipeline
		sessions []proto.Session
		want     assistantwire.RolePipelineEffectiveState
	}{
		"done":                {facts: TaskFacts{Done: true}, want: "closed"},
		"cancelled":           {facts: TaskFacts{Cancelled: true}, want: "closed"},
		"taken over":          {facts: TaskFacts{TakenOver: true}, want: "closed"},
		"superseded":          {facts: TaskFacts{Superseded: true}, want: "closed"},
		"closed":              {facts: TaskFacts{Closed: true}, want: "closed"},
		"start failed":        {facts: TaskFacts{StartFailed: true}, want: "failed"},
		"waits outside":       {facts: TaskFacts{Waiting: true}, want: "task_waiting"},
		"decision":            {facts: TaskFacts{DecisionOpen: true}, want: "needs_user"},
		"decision, escalated": {facts: TaskFacts{DecisionOpen: true}, doc: escalated, want: "needs_user"},
		"owner's hold":        {facts: TaskFacts{OwnerHeld: true}, doc: escalated, want: "blocked"},
		"Agent at work":       {sessions: working, want: "running"},
		"escalated, at work":  {doc: escalated, sessions: working, want: "running"},
		"a real block": {doc: change(running, func(p *assistantwire.RolePipeline) {
			if _, err := Decide(p, assistantwire.RolePipelineReceipt{Kind: assistantwire.RoleReceiptBlocked, Summary: "no access"}, now); err != nil {
				t.Fatal(err)
			}
		}), want: "blocked"},
		"last round's reminder": {doc: change(escalated, func(p *assistantwire.RolePipeline) { p.ReworkRounds++ }), want: "blocked"},
		"being handed over": {doc: change(running, func(p *assistantwire.RolePipeline) {
			p.Delivery = &assistantwire.RoleStageDelivery{Key: "k"}
		}), want: "running"},
		"the owner's own turn": {doc: change(running, func(p *assistantwire.RolePipeline) {
			p.PersonalTurn = &assistantwire.RolePersonalTurn{ID: "turn"}
		}), want: "receipt_missing"},
		"passed": {doc: change(running, func(p *assistantwire.RolePipeline) { p.State = assistantwire.RolePipelinePendingReview }), want: "pending_review"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.doc == nil {
				tc.doc = running
			}
			if tc.sessions == nil {
				tc.sessions = idleSession()
			}
			tc.facts.Lang = "en"
			before := SummaryWithFacts(tc.doc(t), tc.sessions, now, tc.facts)
			tc.facts.UserCheck = true
			after := SummaryWithFacts(tc.doc(t), tc.sessions, now, tc.facts)
			if before.EffectiveState != tc.want || after.EffectiveState != tc.want || before.HumanReason != after.HumanReason {
				t.Fatalf("%s (%s) became %s (%s), want %s", before.EffectiveState, before.HumanReason, after.EffectiveState, after.HumanReason, tc.want)
			}
		})
	}
}

// userCheckNode puts the task with its owner at one point of a reminder's way out.
type userCheckNode struct {
	*reminderNode
	atRead int  // on this look at the stage's Agent
	atSave bool // once the reminder is reserved
	atSend bool // while the message is on its way
}

func (h *userCheckNode) ask() {
	h.mu.Lock()
	h.facts.UserCheck = true
	h.mu.Unlock()
}

func (h *userCheckNode) StageSessions(ctx context.Context, p *assistantwire.RolePipeline) ([]proto.Session, bool) {
	sessions, known := h.reminderNode.StageSessions(ctx, p)
	if h.stageSessions == h.atRead {
		h.ask()
	}
	return sessions, known
}

func (h *userCheckNode) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	saved, err := h.reminderNode.Save(ctx, p, expected, now)
	if h.atSave {
		h.ask()
	}
	return saved, err
}

func (h *userCheckNode) Call(ctx context.Context, machine, method string, params, out any) error {
	if h.atSend && method == assistantwire.DeviceSessionSendOnce {
		h.ask()
	}
	return h.reminderNode.Call(ctx, machine, method, params, out)
}

// The supervisor accepts the work while a reminder is on its way: before it is reserved, once it is claimed, and while
// the computer refuses it. Nothing more goes out and nothing goes to the owner, also after a restart; when the check
// ends with the stage still open, the reminder goes on from where it was.
func TestUserCheckDuringAReminder(t *testing.T) {
	for _, tc := range []struct {
		name          string
		atRead        int
		atSave        bool
		atSend        bool
		reserved      bool // it was already written down
		looked        int  // looks at the Agent that were put off
		during, after int  // messages tried by the end of the check, and once it is over
		escalated     bool
	}{
		{name: "before it is reserved", atRead: 1, after: 1},
		{name: "once it is reserved", atSave: true, reserved: true, after: 1},
		{name: "once it is claimed", atRead: 2, reserved: true, looked: 1, after: 1},
		{name: "while it is refused", atSend: true, reserved: true, during: 1, after: 1, escalated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC().Add(time.Hour)
			_, node, _ := manualNode(t, now)
			p := stoppedStagePipeline(t, now)
			node.testCASStore = newTestCASStore(p)
			if tc.atSend {
				node.reply = proto.SessionSendReceipt{Delivered: "none"}
			}
			h := &userCheckNode{reminderNode: node, atRead: tc.atRead, atSave: tc.atSave, atSend: tc.atSend}
			if err := SelfHealReceiptMissing(t.Context(), h, p, now); err != nil {
				t.Fatal(err)
			}
			if !node.facts.UserCheck {
				t.Fatal("the task never reached the owner")
			}
			if cur, _ := node.load(); (cur.ReceiptNudge != nil) != tc.reserved || tc.reserved && cur.ReceiptNudge.DeferredChecks != tc.looked {
				t.Fatalf("left %+v", cur.ReceiptNudge)
			}
			for i := range 6 {
				if i == 3 {
					node.restart(t)
				}
				now = now.Add(time.Hour)
				cur := node.poll(t, now)
				if len(node.keys) != tc.during || cur.State != assistantwire.RolePipelineRunning || cur.ReceiptNudge != nil && cur.ReceiptNudge.Escalated {
					t.Fatalf("while the owner checks: tried %v, %s, %+v", node.keys, cur.State, cur.ReceiptNudge)
				}
				if sum := SummaryWithFacts(cur, idleSession(), now, node.facts); sum.EffectiveState != assistantwire.RolePipelineEffectiveStateTaskWaiting {
					t.Fatalf("while the owner checks: %+v", sum)
				}
			}
			node.facts.UserCheck = false
			cur := node.poll(t, now.Add(time.Hour))
			if len(node.keys) != tc.after || cur.ReceiptNudge == nil || cur.ReceiptNudge.Escalated != tc.escalated || (cur.State == assistantwire.RolePipelineNeedsUser) != tc.escalated {
				t.Fatalf("after the check: tried %v, %s, %+v", node.keys, cur.State, cur.ReceiptNudge)
			}
		})
	}
}

// A reminder the owner asked for is refused while they check the work, and one still pending from before is dropped,
// whether or not the stage's Agent can be seen.
func TestUserCheckManualReminder(t *testing.T) {
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprint("Agent seen ", known), func(t *testing.T) {
			now := time.Now().UTC()
			_, node, h := manualNode(t, now)
			h.TaskFactsFn = func(ctx context.Context, _ string) TaskFacts { return node.TaskFactsFor(ctx) }
			node.facts.UserCheck = true
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); err == nil || len(node.keys) != 0 {
				t.Fatalf("asked for during the check: %v, sent %v", err, node.keys)
			}
			node.facts.UserCheck, node.writeErr = false, assistantwire.ErrNoDevice
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, assistantwire.ErrNoDevice) {
				t.Fatal(err)
			}
			tried := len(node.keys)
			node.facts.UserCheck, node.writeErr = true, nil
			h.SessionsFn = func(context.Context, string, *assistantwire.RolePipeline) ([]proto.Session, bool) {
				return idleSession(), known
			}
			if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Hour)); err == nil {
				t.Fatal("a reminder dropped without a word")
			}
			if cur, _ := node.load(); len(node.keys) != tried || node.writes != 0 || hasPendingRecovery(cur) {
				t.Fatalf("sent %v (%d before), left %+v", node.keys, tried, cur.RecoveryOps)
			}
		})
	}
}

// The check begins between two looks of one pass at the owner's own reminder, with the Agent's computer gone: the
// reminder is dropped at the next look instead of being kept to try again.
func TestUserCheckBeginsWhileAManualReminderIsTried(t *testing.T) {
	now := time.Now().UTC()
	_, node, h := manualNode(t, now)
	node.writeErr = assistantwire.ErrNoDevice
	if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, assistantwire.ErrNoDevice) {
		t.Fatal(err)
	}
	tried, looks := len(node.keys), 0
	node.writeErr = nil
	h.TaskFactsFn = func(context.Context, string) TaskFacts {
		looks++
		return TaskFacts{UserCheck: looks > 1}
	}
	h.SessionsFn = func(context.Context, string, *assistantwire.RolePipeline) ([]proto.Session, bool) {
		return idleSession(), looks <= 1
	}
	if err := ReconcileRecovery(t.Context(), h, "t1", now.Add(time.Hour)); err == nil || looks < 2 {
		t.Fatalf("%v after %d looks", err, looks)
	}
	if cur, _ := node.load(); len(node.keys) != tried || hasPendingRecovery(cur) {
		t.Fatalf("sent %v (%d before), left %+v", node.keys, tried, cur.RecoveryOps)
	}
}

// A hand-over whose message did not arrive waits while the owner checks the work, and arrives once that is over.
func TestUserCheckHoldsAHandOverUnderWay(t *testing.T) {
	h, now := refusedReview(t)
	h.down = true
	h.sweep(t, now)
	h.down, h.facts.UserCheck = false, true
	now = h.sweeps(t, now.Add(time.Minute), time.Hour)
	h.wasTold(t)
	sum := SummaryWithFacts(h.doc(t), nil, now, h.facts)
	if sum.EffectiveState == assistantwire.RolePipelineEffectiveStateNeedsUser || sum.OwnerActionRequired == nil || *sum.OwnerActionRequired {
		t.Fatalf("%+v", sum)
	}
	h.facts.UserCheck = false
	h.sweeps(t, now, time.Hour)
	h.wasTold(t, first)
}

// A stage no Agent could take waits for nobody while the owner checks the work.
func TestUserCheckOfAStageThatNeverStarted(t *testing.T) {
	sum := SummaryWithFacts(reviewNotStarted(t), nil, time.Now(), TaskFacts{Lang: "en", UserCheck: true, SupervisorSession: supervisorID})
	if sum.EffectiveState != assistantwire.RolePipelineEffectiveStateTaskWaiting || len(sum.SuggestedActions) != 0 || sum.Stages[2].Done ||
		!strings.Contains(sum.HumanReason, "your check") {
		t.Fatalf("%+v", sum)
	}
}

// userCheckModel is what the pipeline should be, kept without looking at it.
type userCheckModel struct {
	review  string // the task's review: "", rework, user_check, needs_user, parked, accepted, cancelled, taken_over, start_failed
	session string // the stage's Agents: idle, working, unknown
	stored  string // running, rework, escalated, blocked
	prior   string // stored, before the reminders ran out
	seats   bool   // two review Agents side by side
	stage   int    // 1 produces, 2 reviews
	sent    int    // reminders of this stage in this round
	rounds  int
}

func (m *userCheckModel) facts() TaskFacts {
	return TaskFacts{Lang: "en", UserCheck: m.review == "user_check", DecisionOpen: m.review == "needs_user", Waiting: m.review == "parked",
		Done: m.review == "accepted", Cancelled: m.review == "cancelled", TakenOver: m.review == "taken_over",
		StartFailed: m.review == "start_failed", Reworking: m.review == "rework"}
}

func (m *userCheckModel) shows() string {
	stopped := m.stored == "escalated" || m.stored == "blocked"
	switch m.review {
	case "accepted", "cancelled", "taken_over":
		return "closed"
	case "start_failed":
		return "failed"
	case "parked":
		return "task_waiting"
	case "needs_user":
		return "needs_user"
	case "user_check":
		if m.session != "working" && m.stored != "blocked" {
			return "task_waiting"
		}
	}
	switch {
	case stopped && m.session != "working":
		return "blocked"
	case stopped && m.review == "rework":
		return "rework"
	case stopped:
		return "running"
	case m.session == "idle":
		return "receipt_missing"
	}
	return m.stored
}

// poll is one look of the manager at the stage, long after the one before.
func (m *userCheckModel) poll() {
	if m.review != "" && m.review != "rework" || m.session != "idle" || m.seats && m.stage == 2 || m.stored != "running" && m.stored != "rework" {
		return
	}
	if m.sent < 2 {
		m.sent++
		return
	}
	m.prior, m.stored = m.stored, "escalated"
}

// userCheckRun drives the real pipeline beside the model.
type userCheckRun struct {
	t     fataler
	m     userCheckModel
	node  *reminderNode
	now   time.Time
	wrote int
	said  []string
}

func newUserCheckRun(t *testing.T, ft fataler, seats, rework bool) *userCheckRun {
	r := &userCheckRun{t: ft, now: time.Now().UTC().Add(time.Hour), m: userCheckModel{session: "idle", stored: "running", stage: 2, seats: seats}}
	p := testPipeline(t, 9)
	for _, in := range []assistantwire.RolePipelineReceipt{
		{StageIndex: 0, Kind: assistantwire.RoleReceiptDone, ArtifactRef: "notes.md"},
		{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Head: devHead},
	} {
		if _, err := Decide(p, in, r.now); err != nil {
			t.Fatal(err)
		}
	}
	if rework {
		p.State, r.m.stored = assistantwire.RolePipelineStateRework, "rework"
	}
	if seats {
		p.Stages[2].ParallelRoles = []assistantwire.CollaborationRoleSlug{"@review", "@codeinsight"}
	}
	r.node = &reminderNode{selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p), known: true}, reply: proto.SessionSendReceipt{OK: true}}
	r.edit(func(p *assistantwire.RolePipeline) { r.bind(p) })
	return r
}

// bind gives the current stage its Agents.
func (r *userCheckRun) bind(p *assistantwire.RolePipeline) {
	if r.m.seats && p.Current == 2 {
		p.HandoffPending = false
		p.Stages[2].VerifySeats = []assistantwire.RolePipelineVerifySeat{
			{Role: "@review", MachineID: "box", SessionID: "s1", State: assistantwire.RolePipelineSeatStateRunning, Head: devHead},
			{Role: "@codeinsight", MachineID: "box", SessionID: "s2", State: assistantwire.RolePipelineSeatStateRunning, Head: devHead},
		}
		return
	}
	p.HandoffPending = false
	p.StageSessions = append(p.StageSessions, assistantwire.RolePipelineStageSession{StageIndex: p.Current, MachineID: "box", SessionID: "s1", At: r.now})
}

func (r *userCheckRun) edit(change func(*assistantwire.RolePipeline)) {
	p, err := r.node.load()
	if err != nil {
		r.t.Fatal(err)
	}
	change(p)
	if _, err := r.node.save(p, p.Revision, r.now); err != nil {
		r.t.Fatal(err)
	}
}

func (r *userCheckRun) step(op string) {
	r.now = r.now.Add(time.Hour)
	r.said = append(r.said, op)
	kind, value, _ := strings.Cut(op, " ")
	switch kind {
	case "review":
		r.m.review = value
	case "session":
		r.m.session = value
	case "poll":
		r.m.poll()
		p, _ := r.node.load()
		r.node.facts = r.m.facts()
		r.node.sessions, r.node.known = r.sessions(), r.m.session != "unknown"
		if err := ReconcileDelivery(context.Background(), r.node, p, r.now); err != nil {
			r.t.Fatal(err)
		}
	case "restart": // a new process has only what was stored
		p, _ := r.node.load()
		r.node = &reminderNode{selfHealHost: &selfHealHost{testCASStore: &testCASStore{doc: *Clone(p), rev: p.Revision}}, reply: r.node.reply, writes: r.node.writes, keys: r.node.keys}
	case "feedback": // the owner's words on a check, as the task's rework
		if r.m.review != "user_check" || r.m.rounds == 9 || r.m.stage == 1 {
			return
		}
		r.edit(func(p *assistantwire.RolePipeline) {
			if res := SyncTaskReviewWithRequest(p, "rework", "add a test", nil, fmt.Sprint("round ", r.m.rounds), r.now); !res.Changed || !res.Dispatch || p.Current != 1 {
				r.t.Fatal(fmt.Sprintf("feedback after %q: %+v, stage %d", r.said, res, p.Current))
			}
			r.bind(p)
		})
		r.m.review, r.m.stored, r.m.stage, r.m.sent = "rework", "rework", 1, 0
		r.m.rounds++
	case "produced", "stuck": // the Agent's own receipt
		in := assistantwire.RolePipelineReceipt{StageIndex: r.m.stage, Kind: assistantwire.RoleReceiptDone, Head: devHead}
		if r.m.stored != "running" && r.m.stored != "rework" || r.m.stage == 2 && (kind == "produced" || r.m.seats) {
			return
		}
		if kind == "stuck" {
			in = assistantwire.RolePipelineReceipt{StageIndex: r.m.stage, Kind: assistantwire.RoleReceiptBlocked, Summary: "no access"}
		}
		r.edit(func(p *assistantwire.RolePipeline) {
			if _, err := Decide(p, in, r.now); err != nil {
				r.t.Fatal(err)
			}
			if kind == "produced" {
				r.bind(p)
			}
		})
		r.m.stored = "blocked"
		if kind == "produced" {
			r.m.stored, r.m.stage, r.m.sent = "running", 2, 0
		}
	}
}

func (r *userCheckRun) sessions() []proto.Session {
	switch r.m.session {
	case "idle":
		return []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateIdle}, {MachineID: "box", SessionID: "s2", State: proto.StateIdle}}
	case "working":
		return []proto.Session{{MachineID: "box", SessionID: "s1", State: proto.StateWorking}, {MachineID: "box", SessionID: "s2", State: proto.StateIdle}}
	}
	return nil
}

func (r *userCheckRun) check() {
	fail := func(format string, args ...any) {
		r.t.Fatal(fmt.Sprintf(format, args...) + fmt.Sprintf(" after %q", r.said))
	}
	p, _ := r.node.load()
	sum := SummaryWithFacts(p, r.sessions(), r.now, r.m.facts())
	if want := r.m.shows(); string(sum.EffectiveState) != want {
		fail("shows %s, want %s", sum.EffectiveState, want)
	}
	if escalated := p.State == assistantwire.RolePipelineNeedsUser; escalated != (r.m.stored == "escalated" || r.m.stored == "blocked") || p.Current != r.m.stage {
		fail("stored %s at stage %d, want %s at %d", p.State, p.Current, r.m.stored, r.m.stage)
	}
	if n := currentNudge(p); n != nil && n.Count != r.m.sent || n == nil && r.m.sent != 0 {
		fail("reminders %+v, want %d", n, r.m.sent)
	}
	if r.m.review == "user_check" {
		if r.node.writes != r.wrote {
			fail("reminded while the owner checks")
		}
		if slices.Contains(sum.SuggestedActions, assistantwire.RolePipelineRecoveryActionNudgeReceipt) || *sum.OwnerActionRequired && r.m.stored != "blocked" {
			fail("asks for something: %+v", sum)
		}
	}
	r.wrote = r.node.writes
}

// Whatever order the supervisor, the owner, the Agents and the manager's own passes come in, the pipeline shows a missing
// receipt only while somebody still waits for it, and reminds and escalates only then.
func TestUserCheckAmongOtherWriters(t *testing.T) {
	ops := []string{"poll", "poll", "poll", "poll", "restart", "feedback", "feedback", "produced", "produced", "stuck", "session idle", "session idle",
		"session working", "session unknown", "review user_check", "review user_check", "review user_check", "review ", "review rework",
		"review needs_user", "review parked", "review accepted", "review cancelled", "review taken_over", "review start_failed"}
	rapid.Check(t, func(rt *rapid.T) {
		r := newUserCheckRun(t, rt, rapid.Bool().Draw(rt, "seats"), rapid.Bool().Draw(rt, "rework"))
		r.check()
		for _, op := range rapid.SliceOfN(rapid.SampledFrom(ops), 1, 40).Draw(rt, "ops") {
			r.step(op)
			r.check()
		}
	})
}

// Fixed orders beside the random ones. Each goes wrong when the projection does not know of the owner's check.
func TestUserCheckKnownOrders(t *testing.T) {
	for _, tc := range []struct {
		seats, rework bool
		ops           []string
	}{
		{ops: []string{"review user_check"}},
		{rework: true, ops: []string{"review user_check"}},
		{seats: true, ops: []string{"review user_check"}},
		{seats: true, rework: true, ops: []string{"review user_check", "restart"}},
		{ops: []string{"poll", "poll", "poll", "review user_check"}},
		{ops: []string{"poll", "review user_check", "poll", "poll", "restart", "poll", "review ", "poll", "poll"}},
		{ops: []string{"session unknown", "review user_check", "restart", "session idle"}},
		{ops: []string{"poll", "poll", "poll", "review user_check", "feedback", "poll", "poll", "poll", "produced"}},
		{ops: []string{"review user_check", "feedback", "review user_check", "poll", "produced", "poll"}},
	} {
		t.Run(strings.Join(tc.ops, ","), func(t *testing.T) {
			r := newUserCheckRun(t, t, tc.seats, tc.rework)
			for _, op := range tc.ops {
				r.step(op)
				r.check()
			}
		})
	}
}

// A hub that restarts during the check shows what it showed, with and without its computers back.
func TestUserCheckAcrossARestart(t *testing.T) {
	now := time.Now().UTC().Round(0)
	p, node, _ := manualNode(t, now)
	p.UpdatedAt = now
	node.testCASStore = newTestCASStore(p)
	facts := TaskFacts{Lang: "en", UserCheck: true}
	before := SummaryWithFacts(p, idleSession(), now, facts)
	node.restart(t)
	stored, _ := node.load()
	for _, sessions := range [][]proto.Session{nil, idleSession()} {
		after := SummaryWithFacts(stored, sessions, now, facts)
		after.Revision = before.Revision
		if !reflect.DeepEqual(after, before) || after.EffectiveState != assistantwire.RolePipelineEffectiveStateTaskWaiting {
			t.Fatalf("%+v\n%+v", before, after)
		}
	}
}
