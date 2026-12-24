package analogy

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
)

type cacheDecisionModel struct {
	requests []model.Request
}

func (m *cacheDecisionModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	m.requests = append(m.requests, req)
	text := `{"skip":true,"skip_reason":"cache decision test"}`
	if req.Step == rulerInduceModelStep {
		text = `{"rulers":[]}`
	}
	return model.Response{Text: text, Model: "gemini-2.5-flash"}, nil
}

func cacheDecisionPosition(id string) *stancev2.Position {
	return &stancev2.Position{
		PositionID:    id,
		Domain:        DomainWork,
		Topic:         "cache batching",
		Proposition:   "Repeat the same static system prefix across independently processed positions.",
		EpistemicAuth: stancev2.AuthVerifiedSelf,
		Commitment:    stancev2.CommitHardDecision,
		Status:        stancev2.PosHeld,
		Projects:      []string{"proj-cache"},
		UpdatedAt:     "2026-12-18T10:00:00Z",
	}
}

func TestFrameExtractCacheSystemFollowsBatchMultiple(t *testing.T) {
	tests := []struct {
		name     string
		multiple bool
		want     bool
	}{
		{name: "single position stays off", multiple: false, want: false},
		{name: "two-position pass opts in", multiple: true, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mdl := &cacheDecisionModel{}
			_, err := ExtractFrameFromPosition(context.Background(), mdl, stance.DefaultNoGPTRoute(),
				cacheDecisionPosition("pos-cache-frame"), FrameExtractOptions{Multiple: tc.multiple})
			if err != nil {
				t.Fatalf("ExtractFrameFromPosition: %v", err)
			}
			if len(mdl.requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(mdl.requests))
			}
			if got := mdl.requests[0].CacheSystem; got != tc.want {
				t.Fatalf("CacheSystem = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRunDailyDerivationPassesFrameBatchMultiple(t *testing.T) {
	dir := t.TempDir()
	mdl := &cacheDecisionModel{}
	positions := map[string]*stancev2.Position{
		"pos-cache-a": cacheDecisionPosition("pos-cache-a"),
		"pos-cache-b": cacheDecisionPosition("pos-cache-b"),
	}

	if _, err := RunDailyDerivationUnlocked(context.Background(), dir, mdl, stance.DefaultNoGPTRoute(),
		positions, DerivationOptions{}); err != nil {
		t.Fatalf("RunDailyDerivationUnlocked: %v", err)
	}

	var frameRequests []model.Request
	for _, req := range mdl.requests {
		if req.Step == frameExtractModelStep {
			frameRequests = append(frameRequests, req)
		}
	}
	if len(frameRequests) != 2 {
		t.Fatalf("frame requests = %d, want 2: %#v", len(frameRequests), mdl.requests)
	}
	for i, req := range frameRequests {
		if !req.CacheSystem {
			t.Fatalf("frame request %d CacheSystem = false, want true for two-position pass", i)
		}
	}
}

func TestTensionBriefMatchAndGateStaySingleShotCacheOff(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	frame := makeSyntheticFrame("frm-cache-decision", "pos-cache-decision", DomainWork,
		"2026-11", "proj-cache", OutcomeHeld, SoftFeatures{})

	rel, err := AcquireFileLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendFrameAndSaveLocked(dir, frame, frame.PositionID, "fp-cache", now); err != nil {
		rel()
		t.Fatal(err)
	}
	rel()

	var requests []model.Request
	mdl := &fakeBriefModel{onCall: func(_ context.Context, req model.Request) (model.Response, error) {
		requests = append(requests, req)
		switch req.Step {
		case analogyMatchModelStep:
			return model.Response{
				Text:  `{"candidates":[{"frame_id":"frm-cache-decision","reason":"same tension"}]}`,
				Model: "gemini-2.5-flash",
			}, nil
		case analogyGateModelStep:
			return model.Response{Text: `{"evaluations":[{
				"frame_id":"frm-cache-decision",
				"pass":true,
				"hard_constraint_conflict":false,
				"shared_structure":"Both compare a fixed system prefix against repeated model calls.",
				"mismatch_risk":"The short prefix remains below the cache break-even threshold.",
				"do_not_transfer_if":"The provider lowers its minimum cacheable prefix."
			}]}`, Model: "gemini-2.5-flash"}, nil
		default:
			t.Fatalf("unexpected step %q", req.Step)
			return model.Response{}, nil
		}
	}}

	_, err = RunTensionBrief(context.Background(), dir, mdl, testNonGPTRoute(), TensionBriefRequest{
		Contribution: "memory",
		Domain:       DomainWork,
		Projects:     []string{"proj-cache"},
		CurrentFork:  "Should repeated short analogy calls pay the cache-write premium?",
	}, EngineOptions{Mode: "on", Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("RunTensionBrief: %v", err)
	}

	steps := map[string]bool{}
	for _, req := range requests {
		if req.CacheSystem {
			t.Fatalf("%s CacheSystem = true, want false for a single brief call", req.Step)
		}
		steps[req.Step] = true
	}
	if !steps[analogyMatchModelStep] || !steps[analogyGateModelStep] {
		t.Fatalf("requests steps = %v, want match and gate", steps)
	}
}

func TestRulerInduceStaysOffEvenWithTwoDomains(t *testing.T) {
	workOne := validSyntheticWorkFrame("ruler-cache-w1", "pos-rw1", "proj-w1", "2026-10", "ref-w1")
	workTwo := validSyntheticWorkFrame("ruler-cache-w2", "pos-rw2", "proj-w2", "2026-10", "ref-w2")
	lifeOne := validSyntheticWorkFrame("ruler-cache-l1", "pos-rl1", "proj-l1", "2026-10", "ref-l1")
	lifeOne.Domain = DomainLife
	lifeOne.OriginSpace = "space-life-one"
	lifeTwo := validSyntheticWorkFrame("ruler-cache-l2", "pos-rl2", "proj-l2", "2026-10", "ref-l2")
	lifeTwo.Domain = DomainLife
	lifeTwo.OriginSpace = "space-life-two"

	mdl := &cacheDecisionModel{}
	if _, err := InduceRulers(context.Background(), mdl, stance.DefaultNoGPTRoute(),
		[]Frame{workOne, workTwo, lifeOne, lifeTwo}, nil, nil, time.Now()); err != nil {
		t.Fatalf("InduceRulers: %v", err)
	}

	var rulerRequests []model.Request
	for _, req := range mdl.requests {
		if req.Step == rulerInduceModelStep {
			rulerRequests = append(rulerRequests, req)
		}
	}
	if len(rulerRequests) != 2 {
		t.Fatalf("ruler requests = %d, want work and life", len(rulerRequests))
	}
	for i, req := range rulerRequests {
		if req.CacheSystem {
			t.Fatalf("ruler request %d CacheSystem = true, want false for short prefix", i)
		}
	}
}
