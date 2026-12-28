package publicshare

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type fakeMachineView struct{ id string }

func (m fakeMachineView) ID() string                    { return m.id }
func (m fakeMachineView) KeptSessions() []proto.Session { return nil }

type fakeDelegationStore struct {
	mu           sync.Mutex
	putTurns     map[string]db.ShareDelegationTurn
	revokedTurns []string
	putGrants    []db.SharePlanStartGrant

	putTurnErr    error
	putGrantsErr  error
	verifyTurnFn  func(ctx context.Context, rawToken, managerID, convMachine, convSession, clientMsgID, issuer string) (db.ShareDelegationTurnIdentity, bool, error)
	consumePlanFn func(ctx context.Context, rawToken, managerID, planID string, taskIndex int, todoID, issuer, machineID string) (db.ShareDelegationTurnIdentity, bool, error)

	verifyTurnCalls  atomic.Int32
	consumePlanCalls atomic.Int32
}

func (s *fakeDelegationStore) PutShareDelegationTurn(_ context.Context, rawToken string, turn db.ShareDelegationTurn) error {
	if s.putTurnErr != nil {
		return s.putTurnErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.putTurns == nil {
		s.putTurns = map[string]db.ShareDelegationTurn{}
	}
	s.putTurns[rawToken] = turn
	return nil
}

func (s *fakeDelegationStore) RevokeShareDelegationTurn(_ context.Context, rawToken string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revokedTurns = append(s.revokedTurns, rawToken)
	return nil
}

func (s *fakeDelegationStore) VerifyShareDelegationTurn(ctx context.Context, rawToken, managerID, convMachine, convSession, clientMsgID, issuer string) (db.ShareDelegationTurnIdentity, bool, error) {
	s.verifyTurnCalls.Add(1)
	if s.verifyTurnFn != nil {
		return s.verifyTurnFn(ctx, rawToken, managerID, convMachine, convSession, clientMsgID, issuer)
	}
	return db.ShareDelegationTurnIdentity{}, false, nil
}

func (s *fakeDelegationStore) PutSharePlanStartGrants(_ context.Context, grants []db.SharePlanStartGrant) error {
	if s.putGrantsErr != nil {
		return s.putGrantsErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.putGrants = append(s.putGrants, grants...)
	return nil
}

func (s *fakeDelegationStore) ConsumeSharePlanStartGrant(ctx context.Context, rawToken, managerID, planID string, taskIndex int, todoID, issuer, machineID string) (db.ShareDelegationTurnIdentity, bool, error) {
	s.consumePlanCalls.Add(1)
	if s.consumePlanFn != nil {
		return s.consumePlanFn(ctx, rawToken, managerID, planID, taskIndex, todoID, issuer, machineID)
	}
	return db.ShareDelegationTurnIdentity{}, false, nil
}

type fakeRoutingStore struct {
	calls atomic.Int32
	route db.ShareRoute
	err   error
}

func (s *fakeRoutingStore) ShareRouting(_ context.Context, issuer, machine, manager string) (db.ShareRoute, error) {
	s.calls.Add(1)
	if s.err != nil {
		return db.ShareRoute{}, s.err
	}
	if s.route.Authority.Machine != "" {
		return s.route, nil
	}
	return db.ShareRoute{
		Authority: devicewire.ShareAuthority{
			Issuer:     issuer,
			Machine:    machine,
			Generation: "gen-1",
		},
	}, nil
}

type delegationHost struct {
	Host
	hubID         string
	isMember      bool
	owners        map[string]string
	untrusted     map[string]bool
	revoked       map[string]bool
	localMachines map[string]bool
	verifyOwnerFn func(ctx context.Context, issuer, tokenHash string, caller devicewire.Caller) bool
	delStore      ShareDelegationStore
	routeStore    ShareRoutingStore
}

func (h *delegationHost) HubID() string                  { return h.hubID }
func (h *delegationHost) IsMember() bool                 { return h.isMember }
func (h *delegationHost) MachineOwner(mid string) string { return h.owners[mid] }
func (h *delegationHost) MachineUntrusted(id string) bool {
	return h.untrusted[id]
}
func (h *delegationHost) IsMachineRevoked(id string) bool {
	return h.revoked[id]
}
func (h *delegationHost) LocalMachine(id string) MachineView {
	if h.localMachines[id] {
		return fakeMachineView{id: id}
	}
	return nil
}
func (h *delegationHost) VerifyDelegationOwner(ctx context.Context, issuer, tokenHash string, caller devicewire.Caller) bool {
	if h.verifyOwnerFn != nil {
		return h.verifyOwnerFn(ctx, issuer, tokenHash, caller)
	}
	return false
}
func (h *delegationHost) ShareDelegation() ShareDelegationStore { return h.delStore }
func (h *delegationHost) ShareRouting() ShareRoutingStore       { return h.routeStore }

func testDelegationCaller(issuer, subject string) devicewire.Caller {
	return devicewire.Caller{
		Kind:            devicewire.CallerKindDevice,
		Issuer:          issuer,
		CredentialID:    "cred-1",
		OwnerSubject:    subject,
		BindingRevision: 1,
		AdmissionID:     "adm-1",
	}
}

func TestTurnStartProofBookLifecycleExpiryEvictionAndIsolation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	caller := testDelegationCaller("hub-1", "sub-a")

	t.Run("mint validation rejects incomplete caller or scope", func(t *testing.T) {
		book := TurnStartProofBook{now: clock}
		if tok := book.Mint("", "hash", caller); tok != "" {
			t.Fatalf("empty manager minted %q", tok)
		}
		if tok := book.Mint("mgr-1", "", caller); tok != "" {
			t.Fatalf("empty tokenHash minted %q", tok)
		}
		if tok := book.Mint("mgr-1", "hash", devicewire.Caller{Kind: devicewire.CallerKindSystem, OwnerSubject: "sub-a"}); tok != "" {
			t.Fatalf("non-device caller minted %q", tok)
		}
		if tok := book.Mint("mgr-1", "hash", devicewire.Caller{Kind: devicewire.CallerKindDevice}); tok != "" {
			t.Fatalf("empty owner subject minted %q", tok)
		}
		if tok := book.MintPlan("mgr-1", "", "hash", caller); tok != "" {
			t.Fatalf("empty planID minted %q", tok)
		}
	})

	t.Run("single-use consumption and cross-type isolation", func(t *testing.T) {
		book := TurnStartProofBook{now: clock, ttl: 60 * time.Second}
		turnTok := book.Mint("mgr-1", "hash-turn", caller)
		planTok := book.MintPlan("mgr-1", "plan-1", "hash-plan", caller)
		if turnTok == "" || planTok == "" {
			t.Fatalf("expected non-empty proofs: turn=%q plan=%q", turnTok, planTok)
		}

		// Cross-type and wrong-scope checks must fail WITHOUT deleting the valid proof.
		if _, ok := book.consumePlan(turnTok, "mgr-1", "plan-1"); ok {
			t.Fatal("turn proof consumed by consumePlan")
		}
		if _, ok := book.consume(turnTok, "mgr-other"); ok {
			t.Fatal("turn proof consumed by wrong manager")
		}
		if _, ok := book.consume(planTok, "mgr-1"); ok {
			t.Fatal("plan proof consumed by consume")
		}
		if _, ok := book.consumePlan(planTok, "mgr-1", "plan-other"); ok {
			t.Fatal("plan proof consumed by wrong planID")
		}
		if _, ok := book.consumePlan(planTok, "mgr-other", "plan-1"); ok {
			t.Fatal("plan proof consumed by wrong manager")
		}

		// Correct consumers succeed once, then replay fails.
		entry, ok := book.consume(turnTok, "mgr-1")
		if !ok || entry.tokenHash != "hash-turn" || entry.caller != caller {
			t.Fatalf("consume turn proof failed: ok=%v entry=%+v", ok, entry)
		}
		if _, ok := book.consume(turnTok, "mgr-1"); ok {
			t.Fatal("replayed turn proof succeeded")
		}

		planEntry, ok := book.consumePlan(planTok, "mgr-1", "plan-1")
		if !ok || planEntry.tokenHash != "hash-plan" || planEntry.planID != "plan-1" {
			t.Fatalf("consumePlan failed: ok=%v entry=%+v", ok, planEntry)
		}
		if _, ok := book.consumePlan(planTok, "mgr-1", "plan-1"); ok {
			t.Fatal("replayed plan proof succeeded")
		}

		// Delete cancels an unconsumed proof cleanly.
		delTok := book.Mint("mgr-1", "hash-del", caller)
		book.Delete("")
		book.Delete(delTok)
		if _, ok := book.consume(delTok, "mgr-1"); ok {
			t.Fatal("deleted proof still consumable")
		}
	})

	t.Run("TTL expiration purges expired turn and plan proofs", func(t *testing.T) {
		book := TurnStartProofBook{now: clock, ttl: 30 * time.Second}
		turnTok := book.Mint("mgr-1", "hash-exp-turn", caller)
		planTok := book.MintPlan("mgr-1", "plan-exp", "hash-exp-plan", caller)

		// Advance to exact expiration boundary (!expiresAt.After(now)).
		advance(30 * time.Second)
		if _, ok := book.consume(turnTok, "mgr-1"); ok {
			t.Fatal("expired turn proof was accepted")
		}
		if _, ok := book.consumePlan(planTok, "mgr-1", "plan-exp"); ok {
			t.Fatal("expired plan proof was accepted")
		}
		book.mu.Lock()
		remaining := len(book.entries)
		book.mu.Unlock()
		if remaining != 0 {
			t.Fatalf("expected expired proofs to be deleted, got %d remaining", remaining)
		}
	})

	t.Run("capacity cap evicts oldest live entry and prefers purging expired entries first", func(t *testing.T) {
		book := TurnStartProofBook{now: clock, ttl: 60 * time.Second, maxEntries: 3}
		t1 := book.Mint("mgr-1", "h1", caller)
		advance(5 * time.Second)
		t2 := book.Mint("mgr-1", "h2", caller)
		advance(5 * time.Second)
		t3 := book.Mint("mgr-1", "h3", caller)
		advance(5 * time.Second)

		// Book is at capacity (3); minting t4 must evict oldest (t1).
		t4 := book.Mint("mgr-1", "h4", caller)
		if _, ok := book.consume(t1, "mgr-1"); ok {
			t.Fatal("oldest entry t1 should have been evicted")
		}
		// t2, t3, t4 remain live.
		if _, ok := book.consume(t2, "mgr-1"); !ok {
			t.Fatal("entry t2 should remain live")
		}
		if _, ok := book.consume(t3, "mgr-1"); !ok {
			t.Fatal("entry t3 should remain live")
		}
		if _, ok := book.consume(t4, "mgr-1"); !ok {
			t.Fatal("entry t4 should remain live")
		}

		// Verify expired entries are swept before evicting a live entry.
		exp1 := book.Mint("mgr-1", "hexp1", caller)
		advance(50 * time.Second)
		live1 := book.Mint("mgr-1", "hlive1", caller)
		advance(5 * time.Second)
		live2 := book.Mint("mgr-1", "hlive2", caller)
		advance(10 * time.Second) // exp1 is now expired (65s old); live1 (15s) and live2 (10s) are still live.
		live3 := book.Mint("mgr-1", "hlive3", caller)
		if _, ok := book.consume(exp1, "mgr-1"); ok {
			t.Fatal("expired entry exp1 should have been swept")
		}
		for _, tok := range []string{live1, live2, live3} {
			if _, ok := book.consume(tok, "mgr-1"); !ok {
				t.Fatalf("live entry %q should not be evicted when expired entries free capacity", tok)
			}
		}
	})

	t.Run("concurrent consume allows strictly one winner under race detector", func(t *testing.T) {
		book := TurnStartProofBook{now: clock, ttl: 60 * time.Second}
		turnTok := book.Mint("mgr-1", "hash-race-turn", caller)
		planTok := book.MintPlan("mgr-1", "plan-race", "hash-race-plan", caller)

		const workers = 16
		start := make(chan struct{})
		var turnWins atomic.Int32
		var planWins atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers * 2)
		for range workers {
			go func() {
				defer wg.Done()
				<-start
				if _, ok := book.consume(turnTok, "mgr-1"); ok {
					turnWins.Add(1)
				}
			}()
			go func() {
				defer wg.Done()
				<-start
				if _, ok := book.consumePlan(planTok, "mgr-1", "plan-race"); ok {
					planWins.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if turnWins.Load() != 1 {
			t.Fatalf("turnWins = %d, want 1", turnWins.Load())
		}
		if planWins.Load() != 1 {
			t.Fatalf("planWins = %d, want 1", planWins.Load())
		}
	})
}

func TestSharingVerifyDelegationRefusalsAndHappyPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	validTurnReq := devicewire.ShareDelegationRequest{
		Kind:                devicewire.ShareDelegationTurnCandidate,
		Token:               "turn-tok",
		ConversationMachine: wireids.MachineID("m-1"),
		ConversationSession: wireids.SessionID("conv-1"),
		ClientMsgID:         wireids.ClientMsgID("msg-1"),
	}
	validPlanReq := devicewire.ShareDelegationRequest{
		Kind:      devicewire.ShareDelegationPlanStart,
		Token:     "plan-tok",
		PlanID:    "plan-1",
		TaskIndex: 0,
		TodoID:    "todo_1",
	}

	makeHost := func() (*delegationHost, *fakeDelegationStore, *fakeRoutingStore) {
		delStore := &fakeDelegationStore{
			verifyTurnFn: func(_ context.Context, rawToken, managerID, convMachine, convSession, clientMsgID, issuer string) (db.ShareDelegationTurnIdentity, bool, error) {
				if rawToken != "turn-tok" || managerID != "mgr-1" || issuer != "hub-1" {
					return db.ShareDelegationTurnIdentity{}, false, nil
				}
				return db.ShareDelegationTurnIdentity{
					Issuer: issuer, CredentialID: "cred-1", OwnerSubject: "sub-a", BindingRevision: 2, AdmissionID: "adm-turn",
				}, true, nil
			},
			consumePlanFn: func(_ context.Context, rawToken, managerID, planID string, taskIndex int, todoID, issuer, machineID string) (db.ShareDelegationTurnIdentity, bool, error) {
				if rawToken != "plan-tok" || managerID != "mgr-1" || planID != "plan-1" || taskIndex != 0 || todoID != "todo_1" || issuer != "hub-1" || machineID != "m-1" {
					return db.ShareDelegationTurnIdentity{}, false, nil
				}
				return db.ShareDelegationTurnIdentity{
					Issuer: issuer, CredentialID: "cred-1", OwnerSubject: "sub-a", BindingRevision: 3, AdmissionID: "adm-plan",
				}, true, nil
			},
		}
		routeStore := &fakeRoutingStore{}
		host := &delegationHost{
			hubID:         "hub-1",
			owners:        map[string]string{"m-1": "mgr-1"},
			localMachines: map[string]bool{"m-1": true},
			delStore:      delStore,
			routeStore:    routeStore,
		}
		return host, delStore, routeStore
	}

	t.Run("gateway rejection matrix short-circuits before stores", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(h *delegationHost)
			mgr    string
			mid    string
			req    devicewire.ShareDelegationRequest
		}{
			{
				name:   "member hub refused",
				mutate: func(h *delegationHost) { h.isMember = true },
				mgr:    "mgr-1", mid: "m-1", req: validTurnReq,
			},
			{
				name:   "non-owner manager refused",
				mutate: func(h *delegationHost) { h.owners["m-1"] = "mgr-other" },
				mgr:    "mgr-1", mid: "m-1", req: validTurnReq,
			},
			{
				name:   "untrusted machine refused",
				mutate: func(h *delegationHost) { h.untrusted = map[string]bool{"m-1": true} },
				mgr:    "mgr-1", mid: "m-1", req: validTurnReq,
			},
			{
				name:   "revoked machine refused",
				mutate: func(h *delegationHost) { h.revoked = map[string]bool{"m-1": true} },
				mgr:    "mgr-1", mid: "m-1", req: validPlanReq,
			},
			{
				name:   "missing local machine refused",
				mutate: func(h *delegationHost) { h.localMachines = map[string]bool{} },
				mgr:    "mgr-1", mid: "m-1", req: validTurnReq,
			},
			{
				name:   "empty issuer refused",
				mutate: func(h *delegationHost) { h.hubID = "" },
				mgr:    "mgr-1", mid: "m-1", req: validTurnReq,
			},
			{
				name: "missing delegation store refused",
				mutate: func(h *delegationHost) {
					h.delStore = nil
				},
				mgr: "mgr-1", mid: "m-1", req: validTurnReq,
			},
			{
				name: "missing routing store refused",
				mutate: func(h *delegationHost) {
					h.routeStore = nil
				},
				mgr: "mgr-1", mid: "m-1", req: validTurnReq,
			},
			{
				name: "unknown delegation kind refused",
				mgr:  "mgr-1", mid: "m-1",
				req: devicewire.ShareDelegationRequest{Kind: "bogus", Token: "tok"},
			},
			{
				name: "plan grant negative task index refused",
				mgr:  "mgr-1", mid: "m-1",
				req: devicewire.ShareDelegationRequest{Kind: devicewire.ShareDelegationPlanStart, Token: "plan-tok", PlanID: "plan-1", TaskIndex: -1, TodoID: "todo_1"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				host, delStore, routeStore := makeHost()
				if tc.mutate != nil {
					tc.mutate(host)
				}
				s := NewSharing(host)
				if got := s.VerifyDelegation(ctx, tc.mgr, tc.mid, tc.req); got.Verified {
					t.Fatalf("expected refusal, got %+v", got)
				}
				if delStore.verifyTurnCalls.Load() != 0 || delStore.consumePlanCalls.Load() != 0 || routeStore.calls.Load() != 0 {
					t.Fatalf("gateway gate should short-circuit before store calls (verify=%d consume=%d route=%d)",
						delStore.verifyTurnCalls.Load(), delStore.consumePlanCalls.Load(), routeStore.calls.Load())
				}
			})
		}
	})

	t.Run("turn candidate and plan start happy paths plus routing error refusal", func(t *testing.T) {
		host, _, routeStore := makeHost()
		s := NewSharing(host)

		turnRes := s.VerifyDelegation(ctx, "mgr-1", "m-1", validTurnReq)
		if !turnRes.Verified || turnRes.Mode != devicewire.ShareCreationCandidate ||
			turnRes.Caller.OwnerSubject != "sub-a" || turnRes.Caller.BindingRevision != 2 ||
			turnRes.Authority.Machine != "m-1" || turnRes.Authority.Issuer != "hub-1" {
			t.Fatalf("unexpected turn verification result: %+v", turnRes)
		}

		planRes := s.VerifyDelegation(ctx, "mgr-1", "m-1", validPlanReq)
		if !planRes.Verified || planRes.Mode != devicewire.ShareCreationDirect ||
			planRes.Caller.OwnerSubject != "sub-a" || planRes.Caller.BindingRevision != 3 ||
			planRes.Authority.Machine != "m-1" {
			t.Fatalf("unexpected plan verification result: %+v", planRes)
		}

		routeStore.err = errors.New("route lookup failed")
		if got := s.VerifyDelegation(ctx, "mgr-1", "m-1", validTurnReq); got.Verified {
			t.Fatalf("routing error must refuse verification, got %+v", got)
		}
	})
}

func TestSharingBindTurnAndIssuePlanGrants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 26, 5, 0, 0, 0, time.UTC)
	callerA := testDelegationCaller("hub-1", "sub-a")

	t.Run("BindTurn enforces single-use, live owner check, member refusal, and deterministic TTL", func(t *testing.T) {
		delStore := &fakeDelegationStore{}
		ownerOK := atomic.Bool{}
		ownerOK.Store(true)
		host := &delegationHost{
			hubID:    "hub-1",
			delStore: delStore,
			verifyOwnerFn: func(_ context.Context, issuer, tokenHash string, caller devicewire.Caller) bool {
				return ownerOK.Load() && issuer == "hub-1" && tokenHash == "hash-a" && caller == callerA
			},
		}
		s := NewSharing(host)
		s.turnProofs.now = func() time.Time { return fixedNow }

		// Member hub refuses without consuming proof.
		proof := s.MintTurnStartProof("mgr-1", "hash-a", callerA)
		host.isMember = true
		if res := s.BindTurn(ctx, "mgr-1", assistantwire.ShareBindTurnParams{
			Proof: proof, ConversationMachine: "m-1", ConversationSession: "c-1", ClientMsgID: "msg-1",
		}); res.Bound {
			t.Fatalf("member hub must refuse BindTurn: %+v", res)
		}
		host.isMember = false

		// Concurrent BindTurn calls racing on the same proof yield strictly 1 bound turn.
		const workers = 8
		start := make(chan struct{})
		var wins atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				<-start
				res := s.BindTurn(ctx, "mgr-1", assistantwire.ShareBindTurnParams{
					Proof: proof, ConversationMachine: "m-1", ConversationSession: "c-1", ClientMsgID: "msg-1",
				})
				if res.Bound {
					wins.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if wins.Load() != 1 {
			t.Fatalf("concurrent BindTurn wins = %d, want 1", wins.Load())
		}
		delStore.mu.Lock()
		if len(delStore.putTurns) != 1 {
			t.Fatalf("putTurns count = %d, want 1", len(delStore.putTurns))
		}
		for _, turn := range delStore.putTurns {
			if turn.MaxClaims != shareDelegationMaxClaims || !turn.ExpiresAt.Equal(fixedNow.Add(shareDelegationTurnTTL)) {
				t.Fatalf("unexpected persisted turn: %+v", turn)
			}
		}
		delStore.mu.Unlock()

		// Revoked owner fails live verification.
		ownerOK.Store(false)
		proofRevoked := s.MintTurnStartProof("mgr-1", "hash-a", callerA)
		if res := s.BindTurn(ctx, "mgr-1", assistantwire.ShareBindTurnParams{
			Proof: proofRevoked, ConversationMachine: "m-1", ConversationSession: "c-2", ClientMsgID: "msg-2",
		}); res.Bound {
			t.Fatalf("revoked owner must fail BindTurn: %+v", res)
		}
	})

	t.Run("IssuePlanGrants enforces origin guard, item validation, and single-use", func(t *testing.T) {
		delStore := &fakeDelegationStore{}
		host := &delegationHost{
			hubID:    "hub-1",
			delStore: delStore,
			verifyOwnerFn: func(_ context.Context, issuer, tokenHash string, caller devicewire.Caller) bool {
				return issuer == "hub-1" && tokenHash == "hash-a" && caller == callerA
			},
		}
		s := NewSharing(host)
		s.turnProofs.now = func() time.Time { return fixedNow }

		// Cross-owner guard returns origin_mismatch and persists zero grants.
		pCross := s.MintPlanStartProof("mgr-1", "plan-cross", "hash-a", callerA)
		crossRes := s.IssuePlanGrants(ctx, "mgr-1", assistantwire.ShareIssuePlanGrantsParams{
			Proof: pCross, PlanID: "plan-cross", OriginIssuer: "hub-1", OriginOwnerSubject: "sub-b",
			Items: []assistantwire.SharePlanStartItem{{TaskIndex: 0, TodoID: "todo_1"}},
		})
		if crossRes.Issued || crossRes.Reason != "origin_mismatch" || len(crossRes.Grants) != 0 {
			t.Fatalf("cross-owner result = %+v, want origin_mismatch", crossRes)
		}

		// Duplicate task index refuses without persisting grants.
		pDup := s.MintPlanStartProof("mgr-1", "plan-dup", "hash-a", callerA)
		if dupRes := s.IssuePlanGrants(ctx, "mgr-1", assistantwire.ShareIssuePlanGrantsParams{
			Proof: pDup, PlanID: "plan-dup",
			Items: []assistantwire.SharePlanStartItem{
				{TaskIndex: 0, TodoID: "todo_1"},
				{TaskIndex: 0, TodoID: "todo_2"},
			},
		}); dupRes.Issued {
			t.Fatalf("duplicate task index must refuse: %+v", dupRes)
		}

		// Valid plan proof issues grants once with deterministic ExpiresAt.
		pOK := s.MintPlanStartProof("mgr-1", "plan-ok", "hash-a", callerA)
		okRes := s.IssuePlanGrants(ctx, "mgr-1", assistantwire.ShareIssuePlanGrantsParams{
			Proof: pOK, PlanID: "plan-ok", OriginIssuer: "hub-1", OriginOwnerSubject: "sub-a",
			Items: []assistantwire.SharePlanStartItem{
				{TaskIndex: 0, TodoID: "todo_1"},
				{TaskIndex: 1, TodoID: "todo_2"},
			},
		})
		if !okRes.Issued || len(okRes.Grants) != 2 {
			t.Fatalf("IssuePlanGrants = %+v, want 2 grants", okRes)
		}
		for _, g := range okRes.Grants {
			if g.Token == "" || !g.ExpiresAt.Equal(fixedNow.Add(sharePlanGrantTTL)) {
				t.Fatalf("unexpected grant: %+v", g)
			}
		}
		if replay := s.IssuePlanGrants(ctx, "mgr-1", assistantwire.ShareIssuePlanGrantsParams{
			Proof: pOK, PlanID: "plan-ok",
			Items: []assistantwire.SharePlanStartItem{{TaskIndex: 0, TodoID: "todo_1"}},
		}); replay.Issued {
			t.Fatalf("replayed plan proof must fail: %+v", replay)
		}
	})

	t.Run("MintDelegationTurn persists and RevokeDelegationTurn cancels", func(t *testing.T) {
		delStore := &fakeDelegationStore{}
		host := &delegationHost{hubID: "hub-1", delStore: delStore}
		s := NewSharing(host)
		s.turnProofs.now = func() time.Time { return fixedNow }

		tok := s.MintDelegationTurn(ctx, "mgr-1", "m-1", "conv-1", "msg-1", callerA)
		if tok == "" {
			t.Fatal("MintDelegationTurn returned empty token")
		}
		s.RevokeDelegationTurn(ctx, tok)
		delStore.mu.Lock()
		defer delStore.mu.Unlock()
		if len(delStore.revokedTurns) != 1 || delStore.revokedTurns[0] != tok {
			t.Fatalf("revokedTurns = %v, want [%s]", delStore.revokedTurns, tok)
		}
	})
}

func TestRawParamsHaveResume(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  json.RawMessage
		want bool
	}{
		{name: "empty", raw: nil, want: false},
		{name: "fresh start params", raw: json.RawMessage(`{"cwd":"/w","prompt":"hi"}`), want: false},
		{name: "empty resume_session_id", raw: json.RawMessage(`{"cwd":"/w","resume_session_id":""}`), want: false},
		{name: "non-empty resume_session_id", raw: json.RawMessage(`{"cwd":"/w","resume_session_id":"sess-1"}`), want: true},
		{name: "case-insensitive resume key", raw: json.RawMessage(`{"RESUME_SESSION_ID":"sess-1"}`), want: true},
		{name: "non-string resume fails closed", raw: json.RawMessage(`{"resume_session_id":123}`), want: true},
		{name: "non-object fails closed", raw: json.RawMessage(`["a"]`), want: true},
		{name: "malformed json fails closed", raw: json.RawMessage(`{"cwd":`), want: true},
		{name: "unclosed object fails closed", raw: json.RawMessage(`{"cwd":"/w"`), want: true},
		{name: "missing comma before resume fails closed", raw: json.RawMessage(`{"cwd":"/w" "resume_session_id":"sess-1"}`), want: true},
		{name: "trailing object fails closed", raw: json.RawMessage(`{"cwd":"/w"} {"resume_session_id":"sess-1"}`), want: true},
		{name: "trailing garbage fails closed", raw: json.RawMessage(`{"cwd":"/w"} trailing`), want: true},
		{name: "trailing comma fails closed", raw: json.RawMessage(`{"cwd":"/w",}`), want: true},
		{name: "wrong closing delimiter fails closed", raw: json.RawMessage(`{"cwd":"/w"]`), want: true},
		{name: "duplicate resume key fails closed", raw: json.RawMessage(`{"resume_session_id":"sess-1","resume_session_id":""}`), want: true},
		{name: "nested resume key ignored", raw: json.RawMessage(`{"meta":{"resume_session_id":"sess-1"}}`), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RawParamsHaveResume(tc.raw); got != tc.want {
				t.Fatalf("RawParamsHaveResume(%s) = %v, want %v", string(tc.raw), got, tc.want)
			}
		})
	}
}

func TestRawParamsHaveResumeStrictJSONRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		keyGen := rapid.SampledFrom([]string{"cwd", "prompt", "model", "resume_session_id", "Resume_Session_Id", "RESUME_SESSION_ID"})
		n := rapid.IntRange(0, 6).Draw(t, "fields")

		var b strings.Builder
		b.WriteByte('{')
		wantResume := false
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			k := keyGen.Draw(t, "k")
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			isResume := strings.EqualFold(k, "resume_session_id")
			switch rapid.IntRange(0, 4).Draw(t, "vkind") {
			case 0: // empty string
				b.WriteString(`""`)
			case 1: // non-empty string
				v := rapid.StringMatching(`[a-z0-9_-]{1,8}`).Draw(t, "s")
				vb, _ := json.Marshal(v)
				b.Write(vb)
				if isResume {
					wantResume = true
				}
			case 2: // integer
				b.WriteString(`42`)
				if isResume {
					wantResume = true
				}
			case 3: // nested object containing resume_session_id
				b.WriteString(`{"resume_session_id":"nested"}`)
				if isResume {
					wantResume = true
				}
			case 4: // boolean
				b.WriteString(`true`)
				if isResume {
					wantResume = true
				}
			}
		}
		b.WriteByte('}')
		validObj := b.String()

		if got := RawParamsHaveResume(json.RawMessage(validObj)); got != wantResume {
			t.Fatalf("valid object %s: got %v, want %v", validObj, got, wantResume)
		}
		// Removing the closing brace must always fail closed.
		unclosed := validObj[:len(validObj)-1]
		if !RawParamsHaveResume(json.RawMessage(unclosed)) {
			t.Fatalf("unclosed object %s failed open", unclosed)
		}
		// Appending any trailing JSON value or garbage must always fail closed.
		suffix := rapid.SampledFrom([]string{` {}`, ` {"resume_session_id":"s"}`, ` 123`, ` ,`, ` x`}).Draw(t, "suffix")
		if !RawParamsHaveResume(json.RawMessage(validObj + suffix)) {
			t.Fatalf("object with trailing %q failed open: %s", suffix, validObj+suffix)
		}
	})
}
