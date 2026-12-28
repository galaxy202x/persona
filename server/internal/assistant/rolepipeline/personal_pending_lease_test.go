package rolepipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type pendingLeasePersonalHost struct {
	mu              sync.Mutex
	doc             *assistantwire.RolePipeline
	allowBackground bool

	listEntered  chan struct{}
	listRelease  chan struct{}
	loadGateRev  int64
	loadArrived  chan struct{}
	loadRelease  chan struct{}
	settled      chan struct{}
	settledOnce  sync.Once
	resolveCount int
	sendCount    int
	sendDevices  []string
	reclaimSaves int
}

func newPendingLeasePersonalHost(doc *assistantwire.RolePipeline, allowBackground bool) *pendingLeasePersonalHost {
	return &pendingLeasePersonalHost{
		doc:             Clone(doc),
		allowBackground: allowBackground,
		settled:         make(chan struct{}),
	}
}

func (h *pendingLeasePersonalHost) On(context.Context) bool { return true }

func (h *pendingLeasePersonalHost) ConnectorTool(name string) bool {
	return name == ListTool || name == ReadTool || name == SendTool || name == StartTool
}

func (h *pendingLeasePersonalHost) CallTool(ctx context.Context, _, _, name string, _ json.RawMessage, _ bool) (proto.ToolResult, bool) {
	if name == ReadTool {
		return proto.TextResult("{}", false), false
	}
	if name != ListTool {
		return proto.TextResult("", true), false
	}
	h.mu.Lock()
	h.resolveCount++
	entered := h.listEntered
	release := h.listRelease
	allowBG := h.allowBackground
	h.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
			return proto.TextResult("", true), false
		}
	}
	control := "confirm"
	leaseJSON := ""
	if allowBG {
		control = "follow"
		leaseJSON = `,"follow_lease":{"status":"active","remaining_turns":3,"allow_background":true}`
	}
	body := fmt.Sprintf(
		`{"accounts":[{"name":"Research","account_id":"a","status":"active","assistant_control":%q,"can_start":true,"sessions":[{"session_key":"chat","title":"Chat","can_send":true%s}]}]}`,
		control, leaseJSON,
	)
	return proto.TextResult("External data:\n"+body, false), true
}

func (h *pendingLeasePersonalHost) Load(ctx context.Context) (*assistantwire.RolePipeline, error) {
	h.mu.Lock()
	doc := Clone(h.doc)
	gateRev := h.loadGateRev
	arrived := h.loadArrived
	release := h.loadRelease
	h.mu.Unlock()
	if gateRev != 0 && doc != nil && doc.Revision == gateRev && arrived != nil && release != nil {
		select {
		case arrived <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return doc, nil
}

func (h *pendingLeasePersonalHost) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, _ time.Time) (*assistantwire.RolePipeline, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.doc == nil || h.doc.Revision != expected {
		return nil, ErrConflict
	}
	prevTurnID := assistantwire.RoleTurnID("")
	if h.doc.PersonalTurn != nil {
		prevTurnID = h.doc.PersonalTurn.ID
	}
	next := Clone(p)
	next.Revision = h.doc.Revision + 1
	h.doc = next
	if next.PersonalTurn != nil && next.PersonalTurn.SendPending && next.PersonalTurn.ID != "" && next.PersonalTurn.ID != prevTurnID && prevTurnID != "" {
		h.reclaimSaves++
	}
	if next.PersonalTurn != nil && (next.PersonalTurn.SessionKey != "" || next.PersonalTurn.ID == "") {
		h.settledOnce.Do(func() { close(h.settled) })
	}
	return Clone(next), nil
}

func (h *pendingLeasePersonalHost) Title() string { return "Personal task" }

func (h *pendingLeasePersonalHost) Message(context.Context, *assistantwire.RolePipeline) string {
	return "run stage"
}

func (h *pendingLeasePersonalHost) Send(_ context.Context, _ string, _ json.RawMessage, device string) (proto.ToolResult, bool) {
	h.mu.Lock()
	h.sendCount++
	h.sendDevices = append(h.sendDevices, device)
	h.mu.Unlock()
	return proto.TextResult(`{"session_key":"chat"}`, false), true
}

func (h *pendingLeasePersonalHost) Advance(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time) error {
	return nil
}

func (h *pendingLeasePersonalHost) Logf(string, ...any) {}

func (h *pendingLeasePersonalHost) ReleaseSeat(context.Context, assistantwire.RolePipelineVerifySeat) error {
	return nil
}

func (h *pendingLeasePersonalHost) snapshot() *assistantwire.RolePipeline {
	h.mu.Lock()
	defer h.mu.Unlock()
	return Clone(h.doc)
}

func (h *pendingLeasePersonalHost) stats() (resolveCount, sendCount, reclaimSaves int, devices []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.resolveCount, h.sendCount, h.reclaimSaves, append([]string(nil), h.sendDevices...)
}

func (h *pendingLeasePersonalHost) waitSettled(t interface {
	Helper()
	Fatal(...any)
}) {
	t.Helper()
	select {
	case <-h.settled:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for personal sendTurn to settle")
	}
}

func newPersonalStagePipeline(t testing.TB) *assistantwire.RolePipeline {
	t.Helper()
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	p, err := Normalize("todo-personal-lease", "Personal lease test", assistantwire.RolePipelineStartRequest{
		Stages: []assistantwire.RolePipelineStage{
			{
				Role:          "@codeinsight",
				Kind:          assistantwire.RoleStageInvestigate,
				Prompt:        "investigate",
				PersonalAgent: &assistantwire.RolePersonalAgent{AccountID: "a", SessionKey: "chat", Background: true},
			},
		},
	}, 1, base, rulesTestRoles())
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	p.Revision = 1
	return p
}

func TestPollTurnOrdinaryPendingTurnRespectsLease(t *testing.T) {
	baseNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("interactive ClaimTurn during Resolve preserves turn ID and device", func(t *testing.T) {
		p := newPersonalStagePipeline(t)
		// Account no longer has an active background lease at Resolve time; only the
		// interactive owner device ("dev-phone") can deliver this turn.
		h := newPendingLeasePersonalHost(p, false)
		h.listEntered = make(chan struct{}, 4)
		h.listRelease = make(chan struct{})

		saved, err := ClaimTurn(t.Context(), h, p, "dev-phone", "turn-interactive", baseNow)
		if err != nil {
			t.Fatalf("ClaimTurn: %v", err)
		}
		if saved.PersonalTurn == nil || saved.PersonalTurn.ID != "turn-interactive" || !saved.PersonalTurn.SendPending {
			t.Fatalf("unexpected claimed turn: %+v", saved.PersonalTurn)
		}
		select {
		case <-h.listEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("sendTurn did not enter Resolve")
		}

		// Periodic poll fires 15s later while Resolve is still in flight.
		PollTurn(t.Context(), h, baseNow.Add(15*time.Second))

		cur := h.snapshot()
		if cur.PersonalTurn == nil || cur.PersonalTurn.ID != "turn-interactive" || !cur.PersonalTurn.SendPending {
			close(h.listRelease)
			t.Fatalf("PollTurn clobbered live interactive SendPending turn within lease: %+v", cur.PersonalTurn)
		}

		close(h.listRelease)
		h.waitSettled(t)

		cur = h.snapshot()
		resolves, sends, reclaims, devices := h.stats()
		if resolves != 1 || sends != 1 || reclaims != 0 {
			t.Fatalf("got resolves=%d sends=%d reclaims=%d, want 1/1/0", resolves, sends, reclaims)
		}
		if len(devices) != 1 || devices[0] != "dev-phone" {
			t.Fatalf("send devices = %v, want [dev-phone]", devices)
		}
		if cur.PersonalTurn == nil || cur.PersonalTurn.ID != "turn-interactive" || cur.PersonalTurn.SessionKey != "chat" || cur.PersonalTurn.SendPending {
			t.Fatalf("unexpected settled turn: %+v", cur.PersonalTurn)
		}
	})

	t.Run("background ClaimTurn during Resolve is not replaced before lease expiry", func(t *testing.T) {
		p := newPersonalStagePipeline(t)
		h := newPendingLeasePersonalHost(p, true)
		h.listEntered = make(chan struct{}, 4)
		h.listRelease = make(chan struct{})

		if _, err := ClaimTurn(t.Context(), h, p, "", "turn-bg", baseNow); err != nil {
			t.Fatalf("ClaimTurn: %v", err)
		}
		select {
		case <-h.listEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("sendTurn did not enter Resolve")
		}

		PollTurn(t.Context(), h, baseNow.Add(recoveryClaimLease-time.Second))

		cur := h.snapshot()
		if cur.PersonalTurn == nil || cur.PersonalTurn.ID != "turn-bg" || !cur.PersonalTurn.SendPending {
			close(h.listRelease)
			t.Fatalf("PollTurn replaced background turn before lease expiry: %+v", cur.PersonalTurn)
		}

		close(h.listRelease)
		h.waitSettled(t)

		resolves, sends, reclaims, _ := h.stats()
		if resolves != 1 || sends != 1 || reclaims != 0 {
			t.Fatalf("got resolves=%d sends=%d reclaims=%d, want 1/1/0", resolves, sends, reclaims)
		}
	})

	t.Run("expired SendPending turn after lease reclaims and dispatches", func(t *testing.T) {
		p := newPersonalStagePipeline(t)
		p.PersonalTurn = &assistantwire.RolePersonalTurn{
			ID:          "turn-crashed",
			StartedAt:   baseNow,
			SendPending: true,
		}
		h := newPendingLeasePersonalHost(p, true)

		PollTurn(t.Context(), h, baseNow.Add(recoveryClaimLease))
		h.waitSettled(t)

		cur := h.snapshot()
		resolves, sends, reclaims, _ := h.stats()
		if resolves != 1 || sends != 1 || reclaims != 1 {
			t.Fatalf("got resolves=%d sends=%d reclaims=%d, want 1/1/1", resolves, sends, reclaims)
		}
		if cur.PersonalTurn == nil || cur.PersonalTurn.ID == "" || cur.PersonalTurn.ID == "turn-crashed" ||
			cur.PersonalTurn.SessionKey != "chat" || cur.PersonalTurn.SendPending {
			t.Fatalf("unexpected reclaimed turn: %+v", cur.PersonalTurn)
		}
	})

	t.Run("concurrent PollTurn reclaim race after lease expiry dispatches once", func(t *testing.T) {
		p := newPersonalStagePipeline(t)
		p.PersonalTurn = &assistantwire.RolePersonalTurn{
			ID:          "turn-crashed",
			StartedAt:   baseNow,
			SendPending: true,
		}
		h := newPendingLeasePersonalHost(p, true)
		h.loadGateRev = p.Revision
		h.loadArrived = make(chan struct{}, 2)
		h.loadRelease = make(chan struct{})
		h.listRelease = make(chan struct{})

		reclaimAt := baseNow.Add(recoveryClaimLease)
		var wg sync.WaitGroup
		wg.Add(2)
		for range 2 {
			go func() {
				defer wg.Done()
				PollTurn(t.Context(), h, reclaimAt)
			}()
		}
		for range 2 {
			select {
			case <-h.loadArrived:
			case <-time.After(5 * time.Second):
				t.Fatal("concurrent PollTurn callers did not reach Load barrier")
			}
		}
		close(h.loadRelease)
		wg.Wait()

		_, _, reclaims, _ := h.stats()
		if reclaims != 1 {
			close(h.listRelease)
			t.Fatalf("concurrent PollTurn produced %d reclaims, want 1", reclaims)
		}

		close(h.listRelease)
		h.waitSettled(t)

		resolves, sends, reclaims, _ := h.stats()
		if resolves != 1 || sends != 1 || reclaims != 1 {
			t.Fatalf("got resolves=%d sends=%d reclaims=%d, want 1/1/1", resolves, sends, reclaims)
		}
	})

	t.Run("legacy SendPending turn without StartedAt reclaims immediately", func(t *testing.T) {
		p := newPersonalStagePipeline(t)
		p.PersonalTurn = &assistantwire.RolePersonalTurn{
			ID:          "turn-legacy",
			SendPending: true,
		}
		h := newPendingLeasePersonalHost(p, true)

		PollTurn(t.Context(), h, baseNow)
		h.waitSettled(t)

		cur := h.snapshot()
		if cur.PersonalTurn == nil || cur.PersonalTurn.ID == "turn-legacy" || cur.PersonalTurn.SessionKey != "chat" || cur.PersonalTurn.SendPending {
			t.Fatalf("legacy turn did not reclaim cleanly: %+v", cur.PersonalTurn)
		}
	})
}

func TestRapidOrdinaryPendingTurnLeaseProperty(t *testing.T) {
	baseNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	baseDoc := newPersonalStagePipeline(t)
	leaseSec := int(recoveryClaimLease / time.Second)

	rapid.Check(t, func(rt *rapid.T) {
		elapsedSec := rapid.IntRange(-60, 180).Draw(rt, "elapsedSec")
		zeroStartedAt := rapid.Bool().Draw(rt, "zeroStartedAt")
		recoveryOwned := rapid.Bool().Draw(rt, "recoveryOwned")
		hasSessionKey := rapid.Bool().Draw(rt, "hasSessionKey")
		background := rapid.Bool().Draw(rt, "background")
		handedOff := rapid.Bool().Draw(rt, "handedOff")

		doc := Clone(baseDoc)
		doc.Stages[0].PersonalAgent.Background = background
		doc.HandedOffToSupervisor = handedOff
		turn := &assistantwire.RolePersonalTurn{
			ID:          "turn-orig",
			SendPending: true,
		}
		if !zeroStartedAt || hasSessionKey {
			turn.StartedAt = baseNow
		}
		if recoveryOwned {
			turn.RecoveryKey = "recovery-op-1"
		}
		if hasSessionKey {
			turn.SessionKey = "chat"
		}
		doc.PersonalTurn = turn

		h := newPendingLeasePersonalHost(doc, true)
		pollNow := baseNow.Add(time.Duration(elapsedSec) * time.Second)
		PollTurn(context.Background(), h, pollNow)

		wantReclaim := !hasSessionKey && !recoveryOwned && !handedOff && background &&
			(zeroStartedAt || elapsedSec >= leaseSec)

		if wantReclaim {
			h.waitSettled(rt)
			cur := h.snapshot()
			resolves, sends, reclaims, _ := h.stats()
			if reclaims != 1 || resolves != 1 || sends != 1 {
				rt.Fatalf("expected single reclaim (elapsed=%ds zero=%v): reclaims=%d resolves=%d sends=%d",
					elapsedSec, zeroStartedAt, reclaims, resolves, sends)
			}
			if cur.PersonalTurn == nil || cur.PersonalTurn.ID == "turn-orig" || cur.PersonalTurn.SessionKey != "chat" || cur.PersonalTurn.SendPending {
				rt.Fatalf("reclaimed turn did not settle cleanly: %+v", cur.PersonalTurn)
			}
		} else {
			cur := h.snapshot()
			resolves, sends, reclaims, _ := h.stats()
			if reclaims != 0 || resolves != 0 || sends != 0 {
				rt.Fatalf("unexpected reclaim (elapsed=%ds zero=%v rec=%v sess=%v bg=%v handoff=%v): reclaims=%d resolves=%d sends=%d",
					elapsedSec, zeroStartedAt, recoveryOwned, hasSessionKey, background, handedOff, reclaims, resolves, sends)
			}
			if cur.Revision != doc.Revision || cur.PersonalTurn == nil || cur.PersonalTurn.ID != "turn-orig" || !cur.PersonalTurn.SendPending {
				rt.Fatalf("turn mutated when reclaim was forbidden: rev=%d turn=%+v", cur.Revision, cur.PersonalTurn)
			}
		}
	})
}
