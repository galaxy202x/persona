package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// reviewStartHost is at a review whose Agent is about to be chosen; receipts are applied for real.
type reviewStartHost struct {
	*handoffTestHost
	resolved assistantwire.ResolvedLaunchWire
	refusal  error
	drafts   []assistantwire.LaunchDraftInput
}

func (h *reviewStartHost) Agent(string) (machine, session, agent, cwd string, ok bool) {
	return "box", "s_dev", "agy", "/code", true
}
func (h *reviewStartHost) ResolvedLaunchFor(string, string) (assistantwire.ResolvedLaunchWire, bool) {
	return assistantwire.ResolvedLaunchWire{}, false
}
func (h *reviewStartHost) ObservedMode(string, string) string { return "" }
func (h *reviewStartHost) ResolveLaunch(_ context.Context, _ string, d assistantwire.LaunchDraftInput, _ any) (assistantwire.ResolvedLaunchWire, any, error) {
	h.drafts = append(h.drafts, d)
	return h.resolved, nil, h.refusal
}
func (h *reviewStartHost) ApplyReceipt(_ context.Context, _ string, in assistantwire.RolePipelineReceipt, _ int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	d, err := Decide(h.pipeline, in, now)
	return Clone(h.pipeline), d, err
}

func atReview(t *testing.T) *reviewStartHost {
	p := testPipeline(t, 2)
	p.State, p.Current = assistantwire.RolePipelineRunning, 2
	p.Stages[2].ReadOnly = true
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 1, MachineID: "box", SessionID: "s_dev", Agent: "agy", Cwd: "/code", At: time.Now()}}
	return &reviewStartHost{handoffTestHost: newHandoffTestHost(p)}
}

func reason(p *assistantwire.RolePipeline) string {
	return SummaryWithFacts(p, nil, time.Now(), TaskFacts{Lang: "en"}).HumanReason
}

// The stage's record and what the owner reads say which Agent reviews, and which one it stands in for.
func TestReviewOnAnotherAgentSaysSo(t *testing.T) {
	h := atReview(t)
	h.resolved = assistantwire.ResolvedLaunchWire{Machine: "box", Workdir: "/code", Runtime: "claude", LegacyLauncher: "claude", Capability: "readonly",
		ReadonlyFallback: &assistantwire.ReadonlyFallbackWire{Preferred: "Antigravity", Actual: "Claude Code", Reason: assistantwire.ReadonlyFallbackOutsideRole}}
	p, _ := h.snapshot()
	p.Stages[2].Model = "the-role-s-model"
	plan, err := PlanStageDispatch(t.Context(), h, "t1", p, 2, time.Now())
	if err != nil || plan == nil || plan.Existing || !plan.Target.ReadOnly || plan.Target.InsteadOf != "Antigravity" || plan.Target.Used != "Claude Code" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	session := plan.Target
	session.SessionID = "s_review"
	if !BindStageSession(p, session, time.Now()) {
		t.Fatal("the review was not bound")
	}
	if got, _ := StageSessionFor(p, 2); got.Model != "" {
		t.Fatalf("Claude Code is recorded on the role's model %q", got.Model)
	}
	if got := reason(p); !strings.Contains(got, "with Claude Code") || !strings.Contains(got, "Antigravity cannot be held to read-only") {
		t.Fatalf("reason = %q", got)
	}
	// The role's first candidate, and its second.
	for _, own := range []*assistantwire.ReadonlyFallbackWire{nil, {Preferred: "agy-first", Actual: "claude", Reason: "enforced_readonly_unavailable"}} {
		h.resolved.ReadonlyFallback = own
		if plan, err = PlanStageDispatch(t.Context(), h, "t1", p, 2, time.Now()); err != nil || plan.Target.InsteadOf != "" || plan.Target.Used != "" {
			t.Fatalf("the role's own Agent stands in for nobody: %+v, %v", plan, err)
		}
	}
}

// Reviews that run side by side are there to differ, so a seat whose Agent cannot be held to read-only fails as before.
func TestOnlyAStageOfItsOwnRunsElsewhere(t *testing.T) {
	h := atReview(t)
	h.refusal = &rpc.Error{Code: "readonly_unsupported"}
	p, _ := h.snapshot()
	if _, err := PlanStageDispatch(t.Context(), h, "t1", p, 2, time.Now()); err == nil || len(h.drafts) != 1 || !h.drafts[0].ReadonlyElsewhere {
		t.Fatalf("a review: %+v, %v", h.drafts, err)
	}
	p.Stages[2].ReadOnly = false
	if draft, _, _ := HandoffDraft(p, p.Stages[2], assistantwire.RolePipelineStageSession{}, "", "", h.ResolvedLaunchFor); draft.ReadonlyElsewhere {
		t.Fatal("work that writes")
	}
	side := parallelPipeline(t, 2, "@review", "@qa")
	side.State, side.Current = assistantwire.RolePipelineRunning, 1
	reserveParallelStage(side, 1, time.Now())
	for i := range side.Stages[1].VerifySeats {
		side.Stages[1].VerifySeats[i].MachineID = "box"
	}
	h = &reviewStartHost{handoffTestHost: newHandoffTestHost(side), refusal: h.refusal}
	seat := side.Stages[1]
	seat.Role, seat.ReadOnly = "@qa", true
	_, err := StartSeatWorker(t.Context(), h, "t1", side, seat, assistantwire.RolePipelineStageSession{MachineID: "box", Cwd: "/code"}, "head")
	if err == nil || len(h.drafts) != 1 || !h.drafts[0].ReadonlyWork || h.drafts[0].ReadonlyElsewhere {
		t.Fatalf("a seat: %+v, %v", h.drafts, err)
	}
}

// A review that no Agent could be held to read-only for says so on the card and to whoever asked for it, and never in the
// refusal's own words, which are for an Agent that plans tasks. That trying again gives the same answer is said only when
// it is so: not for a time limit or a used up quota, which pass by themselves. What an Agent reports as blocked reads as
// before.
func TestReviewThatCouldNotStartSaysWhy(t *testing.T) {
	refused := &rpc.Error{Code: "readonly_unsupported", Message: "Antigravity cannot enforce read-only access on box. Plan the task writable (readonly false)."}
	const needsYou, again = "is blocked and needs your decision", "Trying again gives the same answer"
	start := func(refusal error) func(h *reviewStartHost, p *assistantwire.RolePipeline) error {
		return func(h *reviewStartHost, p *assistantwire.RolePipeline) error {
			h.refusal = refusal
			return HandoffStage(t.Context(), h, "t1", p, 2)
		}
	}
	// the computer answers only once the stage is on its way there
	delivered := func(session assistantwire.RolePipelineSessionID) func(h *reviewStartHost, p *assistantwire.RolePipeline) error {
		return func(h *reviewStartHost, p *assistantwire.RolePipeline) error {
			if err := PrepareDelivery(p, assistantwire.RolePipelineStageSession{StageIndex: 2, MachineID: "box", ReadOnly: true}, "", time.Now()); err != nil {
				t.Fatal(err)
			}
			h.pipeline = p
			return errors.Join(refused, FinishDelivery(t.Context(), h.Delivery("t1"), p.Delivery, session, "", fmt.Errorf("start: %w", refused), time.Now()))
		}
	}
	for _, tc := range []struct {
		name, want, kind string
		status           int
		lasting          bool
		stop             func(h *reviewStartHost, p *assistantwire.RolePipeline) error
	}{
		{"no Agent can, some for a used up quota", "@review needs an Agent that can be held to read-only", "no_readonly_agent", 409, false, start(&assistantwire.NoReadonlyAgentError{Refusal: refused})},
		{"the Agent chosen for it cannot", "the Agent chosen for @review cannot be held to read-only", "start_refused", 409, true, start(fmt.Errorf("choose the Agent: %w", refused))},
		{"reading the launchers took too long", needsYou, "start_refused", 503, false, start(&assistantwire.ReadonlySearchCutError{Refusal: refused})},
		{"its launcher is over its limit", needsYou, "start_refused", 503, false, start(&assistantwire.LaunchRefusalError{Code: assistantwire.LaunchFailChannelUnavailable, Message: "over its limit"})},
		{"a failure that may pass", needsYou, "start_refused", 503, false, start(errors.New("dial /secret/path: timeout"))},
		{"another Agent refusal", needsYou, "start_refused", 503, false, start(&rpc.Error{Code: "adapter_busy", Message: "busy"})},
		{"the computer refuses it as it starts", "the Agent chosen for @review cannot be held to read-only", "start_refused", 0, true, delivered("")},
		{"an Agent that started is refused", needsYou, assistantwire.RolePipelineAgentNotTaken, 0, false, delivered("s_new")},
		{"the reviewer reports it", needsYou, "", 0, false, func(h *reviewStartHost, _ *assistantwire.RolePipeline) error {
			_, _, err := h.ApplyReceipt(t.Context(), "t1", assistantwire.RolePipelineReceipt{StageIndex: 2, Kind: assistantwire.RoleReceiptBlocked, Summary: refused.Message}, 0, time.Now())
			return errors.Join(err, errors.New("reported"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := atReview(t)
			p, _ := h.snapshot()
			err := tc.stop(h, p)
			if err == nil {
				t.Fatal("the stage went on")
			}
			p, _ = h.snapshot()
			if p.State != assistantwire.RolePipelineNeedsUser || h.startCalls != 0 {
				t.Fatalf("state %s, %d started", p.State, h.startCalls)
			}
			last := p.Attempts[len(p.Attempts)-1]
			got := reason(p)
			if !strings.Contains(got, tc.want) || strings.Contains(got, again) != tc.lasting || strings.Contains(got, "readonly false") || last.Reason != "blocked" || last.NotStarted != tc.kind || (last.StartRefusal == assistantwire.RolePipelineStartRefusalAgentNotReadonly) != tc.lasting {
				t.Fatalf("reason = %q (%s), want %q (%s)", got, last.NotStarted, tc.want, tc.kind)
			}
			if tc.kind != "" && stageNotStarted(p) != (tc.kind != assistantwire.RolePipelineAgentNotTaken) {
				t.Fatalf("its supervisor can hand in the result: %v", stageNotStarted(p))
			}
			if tc.status != 0 {
				rec := httptest.NewRecorder()
				WriteHTTPError(rec, err, "en")
				var body struct{ Code, Error string }
				if e := json.Unmarshal(rec.Body.Bytes(), &body); e != nil || rec.Code != tc.status {
					t.Fatalf("answered %d %s, %v", rec.Code, rec.Body, e)
				}
				if told := body.Code == "pipeline_stage_not_started" && body.Error == got; told != (tc.status == 409) || strings.Contains(body.Error, "/secret/path") {
					t.Fatalf("answered %+v, the card says %q", body, got)
				}
				rec = httptest.NewRecorder()
				WriteHTTPError(rec, err, "zh-Hans")
				if zh := rec.Body.String(); strings.Contains(zh, "阶段 3 没有开始") != (tc.status == 409) || strings.Contains(zh, "再试还会一样") != tc.lasting {
					t.Fatalf("answered %s", zh)
				}
			}
			raw, _ := json.Marshal(p) // as a newer manager may write it
			newer := func(detail string) *assistantwire.RolePipeline {
				doc := strings.ReplaceAll(string(raw), `"start_refusal":"agent_not_readonly"`, `"start_refusal":`+detail)
				if !tc.lasting {
					doc = strings.ReplaceAll(doc, `"not_started":"`, `"start_refusal":`+detail+`,"not_started":"`)
				}
				read := new(assistantwire.RolePipeline)
				if err := json.Unmarshal([]byte(doc), read); err != nil {
					t.Fatalf("start_refusal %s makes the pipeline unreadable: %v", detail, err)
				}
				return read
			}
			for _, detail := range []string{`7`, `{"why":"x"}`, `["x"]`, `true`} {
				if got := newer(detail).Attempts[len(p.Attempts)-1].StartRefusal; tc.kind != "" && got != assistantwire.RolePipelineStartRefusalUnknown {
					t.Fatalf("start_refusal %s is read as %q", detail, got)
				}
			}
			unknown := newer(`"a_reason_of_tomorrow"`)
			if got := unknown.Attempts[len(unknown.Attempts)-1].StartRefusal; tc.kind != "" && got != assistantwire.RolePipelineStartRefusalUnknown {
				t.Fatalf("a refusal this version does not know is read as %q", got)
			}
			if got := reason(unknown); tc.kind != "no_readonly_agent" && !strings.Contains(got, needsYou) || tc.status != 0 && !stageNotStarted(unknown) {
				t.Fatalf("a refusal this version does not know reads %q", got)
			}
			// Blocked again without an attempt of its own: a start that nothing answered.
			later := Clone(p)
			later.BlockedAt = later.BlockedAt.Add(time.Minute)
			if got := reason(later); !strings.Contains(got, needsYou) {
				t.Fatalf("the reason outlived its attempt: %q", got)
			}
			if _, err := PrepareResume(p, time.Now()); err != nil {
				t.Fatalf("it cannot be tried again: %v", err)
			}
		})
	}
}
