package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A review stage that stopped without its receipt, in each shape the document can have while its supervisor accepts the
// work and leaves the last look to the owner (#45410).
var stoppedReviewShapes = []struct {
	name  string
	was   assistantwire.RolePipelineEffectiveState // before the supervisor's review
	shape func(*assistantwire.RolePipeline, time.Time)
}{
	{"running", assistantwire.RolePipelineEffectiveStateReceiptMissing, func(*assistantwire.RolePipeline, time.Time) {}},
	{"rework", assistantwire.RolePipelineEffectiveStateReceiptMissing, func(p *assistantwire.RolePipeline, _ time.Time) {
		p.State = assistantwire.RolePipelineStateRework
	}},
	{"running seats", assistantwire.RolePipelineEffectiveStateReceiptMissing, seatStoppedReview},
	{"rework seats", assistantwire.RolePipelineEffectiveStateReceiptMissing, func(p *assistantwire.RolePipeline, now time.Time) {
		seatStoppedReview(p, now)
		p.State = assistantwire.RolePipelineStateRework
	}},
	{"escalated reminders", assistantwire.RolePipelineEffectiveStateBlocked, func(p *assistantwire.RolePipeline, now time.Time) {
		p.State, p.BlockedAt = assistantwire.RolePipelineNeedsUser, now
		p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 2, Round: 1, MachineID: "server", SessionID: "s-review",
			Count: 2, Max: 2, Attempts: 1, LastKey: "last", LastAt: now, SentAt: now, NextAt: now, Escalated: true, EscalatedAt: now,
			PriorState: assistantwire.RolePipelineRunning}
	}},
}

func seatStoppedReview(p *assistantwire.RolePipeline, now time.Time) {
	head := p.Attempts[1].Head
	p.Stages[2].ParallelRoles = []assistantwire.CollaborationRoleSlug{"@review", "@codeinsight"}
	p.Stages[2].VerifySeats = []assistantwire.RolePipelineVerifySeat{
		{Role: "@review", MachineID: "server", SessionID: "s-review", State: assistantwire.RolePipelineSeatStateRunning, Head: head, StartedAt: now},
		{Role: "@codeinsight", MachineID: "server", SessionID: "s-second", State: assistantwire.RolePipelineSeatStateRunning, Head: head, StartedAt: now},
	}
}

func setStoppedSessions(hub *roleTestHub) {
	sessions := []proto.Session{}
	for _, id := range []string{"s-dev", "s-review", "s-second"} {
		sessions = append(sessions, proto.Session{MachineID: "server", SessionID: id, Title: id, Cwd: "/code", Agent: "claude", State: proto.StateIdle, Status: "idle"})
	}
	hub.setSessions(sessions)
}

func pipelineSummaryIn(t *testing.T, todo map[string]any) assistantwire.RolePipelineSummary {
	t.Helper()
	raw, err := json.Marshal(todo["role_pipeline"])
	if err != nil {
		t.Fatal(err)
	}
	var sum assistantwire.RolePipelineSummary
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	return sum
}

// wantUserCheck checks both reads of the pipeline: the list's row and the task's own page.
func wantUserCheck(t *testing.T, svc *assistant.Service, id string) {
	t.Helper()
	const want = assistantwire.RolePipelineEffectiveStateTaskWaiting
	if row := listProjectedTodo(t, svc, id); row.RolePipeline == nil || row.RolePipeline.EffectiveState != string(want) {
		t.Fatalf("list: %+v, want %s", row.RolePipeline, want)
	}
	sum := pipelineSummaryIn(t, todoDetailJSON(t, svc, id))
	if sum.EffectiveState != want || sum.OwnerActionRequired == nil || *sum.OwnerActionRequired || sum.VisibleInDock == nil || *sum.VisibleInDock ||
		len(sum.SuggestedActions) != 0 || !strings.Contains(sum.HumanReason, "your check") {
		t.Fatalf("detail: %+v", sum)
	}
	if sum.Stages[2].Done {
		t.Fatalf("a stage without its receipt counts as done: %+v", sum.Stages[2])
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+id, nil)
	req.Header.Set(assistantwire.ManagerHeader, "assistant")
	w := httptest.NewRecorder()
	svc.ServeHTTP(w, req)
	var core struct{ Task assistantwire.TaskSummary }
	if err := json.Unmarshal(w.Body.Bytes(), &core); err != nil || w.Code != http.StatusOK {
		t.Fatalf("task: status=%d %v body=%s", w.Code, err, w.Body.String())
	}
	if core.Task.RolePipeline == nil || core.Task.RolePipeline.EffectiveState != want || core.Task.Phase == assistantwire.CoreTaskPhaseNeedsYou {
		t.Fatalf("task: phase %s, %+v", core.Task.Phase, core.Task.RolePipeline)
	}
}

func stoppedReviewTask(t *testing.T, shape func(*assistantwire.RolePipeline, time.Time)) (*assistant.Service, *platformtest.MemStore, *reviewStore, *roleTestHub, string) {
	t.Helper()
	now := time.Now().UTC()
	hub := &roleTestHub{}
	svc, mem, st := newReviewService(t, hub)
	setStoppedSessions(hub)
	id := createReviewTodo(t, svc, "Reviewed without a receipt")
	for _, session := range []string{"s-second", "s-review", "s-dev"} { // the task's own Agent last
		linkReviewAgent(t, svc, id, "server", session)
	}
	p := pendingReviewPipeline(t, id, now, true)
	p.State, p.Attempts = assistantwire.RolePipelineRunning, p.Attempts[:2]
	shape(p, now)
	st.seedPipeline(t, id, p)
	return svc, mem, st, hub, id
}

func acceptForUserCheck(t *testing.T, svc *assistant.Service, id string) {
	t.Helper()
	if res := reviewTodo(t, svc, id, map[string]any{"verdict": "accepted", "user_check": true, "note": "Ready for the owner"}); res.IsError {
		t.Fatalf("accepted user_check: %s", toolResultText(res))
	}
}

func TestUserCheckQuietsAStageWithoutItsReceipt(t *testing.T) {
	for _, tc := range stoppedReviewShapes {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, st, hub, id := stoppedReviewTask(t, tc.shape)
			if row := listProjectedTodo(t, svc, id); row.RolePipeline == nil || row.RolePipeline.EffectiveState != string(tc.was) {
				t.Fatalf("before the review: %+v, want %s", row.RolePipeline, tc.was)
			}
			before := string(st.pipelineRaw(id))
			acceptForUserCheck(t, svc, id)
			wantUserCheck(t, svc, id)
			if after := string(st.pipelineRaw(id)); after != before {
				t.Fatalf("the review rewrote the pipeline:\n%s\n%s", before, after)
			}
			if sends := hub.sent(); len(sends) != 0 {
				t.Fatalf("sent %+v", sends)
			}
		})
	}
}

// The owner's feedback still sends the work back to the producing stage, and a later stop without a receipt shows again.
func TestUserCheckFeedbackAfterAMissingReceipt(t *testing.T) {
	for _, tc := range stoppedReviewShapes {
		t.Run(tc.name, func(t *testing.T) {
			svc, mem, st, hub, id := stoppedReviewTask(t, tc.shape)
			acceptForUserCheck(t, svc, id)
			round := readAcceptanceAsk(t, mem, id).UTC().Format(time.RFC3339Nano)
			raw, _ := json.Marshal(map[string]any{"todo_id": id, "text": "Please add the missing retry test.", "asked_at": round, "verification": true})
			w := httptest.NewRecorder()
			svc.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/route", strings.NewReader(string(raw))))
			if w.Code != http.StatusOK {
				t.Fatalf("feedback: status=%d body=%s", w.Code, w.Body.String())
			}
			doc := st.pipelineDocument(t, id)
			if doc.State != assistantwire.RolePipelineStateRework || doc.Current != 1 || doc.ReworkRounds != 1 || doc.ReceiptNudge != nil {
				t.Fatalf("after the feedback: state=%s current=%d rounds=%d nudge=%+v", doc.State, doc.Current, doc.ReworkRounds, doc.ReceiptNudge)
			}
			told := false
			for _, sent := range hub.sent() {
				if sent.SessionID != "s-dev" {
					t.Fatalf("the feedback went to %s", sent.SessionID)
				}
				told = told || strings.Contains(sent.Text, "missing retry test")
			}
			if !told {
				t.Fatalf("the producing stage was not told: %+v", hub.sent())
			}
			if row := listProjectedTodo(t, svc, id); doc.Delivery == nil && row.RolePipeline.EffectiveState != string(assistantwire.RolePipelineEffectiveStateReceiptMissing) {
				t.Fatalf("a stop without a receipt after the feedback: %+v", row.RolePipeline)
			}
		})
	}
}

// The owner's Pass still closes a pipeline whose last receipt never came, without calling it passed.
func TestUserCheckPassAfterAMissingReceipt(t *testing.T) {
	for _, tc := range stoppedReviewShapes {
		t.Run(tc.name, func(t *testing.T) {
			svc, mem, st, _, id := stoppedReviewTask(t, tc.shape)
			acceptForUserCheck(t, svc, id)
			raw, _ := json.Marshal(map[string]any{"asked_at": readAcceptanceAsk(t, mem, id).UTC().Format(time.RFC3339Nano)})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+id+"/accept", strings.NewReader(string(raw)))
			req.Header.Set(assistantwire.ManagerHeader, "assistant")
			req.Header.Set(assistantwire.RoleHeader, "full")
			w := httptest.NewRecorder()
			svc.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("pass: status=%d body=%s", w.Code, w.Body.String())
			}
			doc := st.pipelineDocument(t, id)
			if doc.State != assistantwire.RolePipelineCancelled || doc.ClosedReason != assistantwire.RolePipelineClosedTaskAccepted {
				t.Fatalf("after the pass: state=%s reason=%s", doc.State, doc.ClosedReason)
			}
			row := listProjectedTodo(t, svc, id)
			if row.RolePipeline.EffectiveState != string(assistantwire.RolePipelineEffectiveStateClosed) || row.RolePipeline.Stages[2].Done {
				t.Fatalf("after the pass: %+v", row.RolePipeline)
			}
		})
	}
}
