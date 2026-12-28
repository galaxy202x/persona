package publicshare

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

const (
	shareDelegationTurnTTL   = 30 * time.Minute
	shareDelegationMaxClaims = 16
	sharePlanGrantTTL        = 5 * time.Minute
	sharePlanMaxGrants       = 64
	turnStartProofTTL        = 60 * time.Second
	turnStartProofMaxEntries = 2048
)

type turnStartProofEntry struct {
	managerID string
	planID    string
	tokenHash string
	caller    devicewire.Caller
	expiresAt time.Time
}

// TurnStartProofBook tracks short-lived, one-time start proofs minted by the
// gateway for delegated conversation-start and plan-start claims. It keeps its
// own mutex independent of sharing-site state.
type TurnStartProofBook struct {
	mu         sync.Mutex
	entries    map[string]turnStartProofEntry
	now        func() time.Time
	ttl        time.Duration
	maxEntries int
}

func (b *TurnStartProofBook) currentTime() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

func (b *TurnStartProofBook) entryTTL() time.Duration {
	if b.ttl > 0 {
		return b.ttl
	}
	return turnStartProofTTL
}

func (b *TurnStartProofBook) capacity() int {
	if b.maxEntries > 0 {
		return b.maxEntries
	}
	return turnStartProofMaxEntries
}

func (b *TurnStartProofBook) mintEntry(managerID, planID, tokenHash string, caller devicewire.Caller) string {
	if managerID == "" || tokenHash == "" || caller.Kind != devicewire.CallerKindDevice || caller.OwnerSubject == "" {
		return ""
	}
	now := b.currentTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[string]turnStartProofEntry{}
	}
	for k, e := range b.entries {
		if !e.expiresAt.After(now) {
			delete(b.entries, k)
		}
	}
	if len(b.entries) >= b.capacity() {
		oldestKey := ""
		var oldestAt time.Time
		for k, e := range b.entries {
			if oldestKey == "" || e.expiresAt.Before(oldestAt) {
				oldestKey, oldestAt = k, e.expiresAt
			}
		}
		if oldestKey != "" {
			delete(b.entries, oldestKey)
		}
	}
	token := rand.Text() + rand.Text()
	b.entries[token] = turnStartProofEntry{
		managerID: managerID,
		planID:    planID,
		tokenHash: tokenHash,
		caller:    caller,
		expiresAt: now.Add(b.entryTTL()),
	}
	return token
}

// Mint issues a one-time conversation-start proof for managerID.
func (b *TurnStartProofBook) Mint(managerID, tokenHash string, caller devicewire.Caller) string {
	return b.mintEntry(managerID, "", tokenHash, caller)
}

// MintPlan issues a one-time plan-start proof bound to managerID and planID.
func (b *TurnStartProofBook) MintPlan(managerID, planID, tokenHash string, caller devicewire.Caller) string {
	if planID == "" {
		return ""
	}
	return b.mintEntry(managerID, planID, tokenHash, caller)
}

func (b *TurnStartProofBook) consume(token, managerID string) (turnStartProofEntry, bool) {
	if token == "" || managerID == "" {
		return turnStartProofEntry{}, false
	}
	now := b.currentTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[token]
	if !ok {
		return turnStartProofEntry{}, false
	}
	if !e.expiresAt.After(now) {
		delete(b.entries, token)
		return turnStartProofEntry{}, false
	}
	if e.managerID != managerID || e.planID != "" {
		return turnStartProofEntry{}, false
	}
	delete(b.entries, token)
	return e, true
}

func (b *TurnStartProofBook) consumePlan(token, managerID, planID string) (turnStartProofEntry, bool) {
	if token == "" || managerID == "" || planID == "" {
		return turnStartProofEntry{}, false
	}
	now := b.currentTime()
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[token]
	if !ok {
		return turnStartProofEntry{}, false
	}
	if !e.expiresAt.After(now) {
		delete(b.entries, token)
		return turnStartProofEntry{}, false
	}
	if e.managerID != managerID || e.planID == "" || e.planID != planID {
		return turnStartProofEntry{}, false
	}
	delete(b.entries, token)
	return e, true
}

// Delete removes an unconsumed proof from the book.
func (b *TurnStartProofBook) Delete(token string) {
	if token == "" {
		return
	}
	b.mu.Lock()
	delete(b.entries, token)
	b.mu.Unlock()
}

// MintTurnStartProof issues a one-time conversation-start proof owned by Sharing.
func (s *Sharing) MintTurnStartProof(managerID, tokenHash string, caller devicewire.Caller) string {
	return s.turnProofs.Mint(managerID, tokenHash, caller)
}

// DeleteTurnStartProof cancels an unconsumed conversation-start proof.
func (s *Sharing) DeleteTurnStartProof(token string) {
	s.turnProofs.Delete(token)
}

// MintPlanStartProof issues a one-time plan-start proof owned by Sharing.
func (s *Sharing) MintPlanStartProof(managerID, planID, tokenHash string, caller devicewire.Caller) string {
	return s.turnProofs.MintPlan(managerID, planID, tokenHash, caller)
}

// DeletePlanStartProof cancels an unconsumed plan-start proof.
func (s *Sharing) DeletePlanStartProof(token string) {
	s.turnProofs.Delete(token)
}

// MintDelegationTurn persists a short-lived turn delegation token for an
// attended message send and returns the raw token (empty when no delegation
// store is configured or persistence fails).
func (s *Sharing) MintDelegationTurn(ctx context.Context, managerID, machineID, sessionID, clientMsgID string, caller devicewire.Caller) string {
	delStore := s.host.ShareDelegation()
	if delStore == nil {
		return ""
	}
	rawTok := rand.Text() + rand.Text()
	err := delStore.PutShareDelegationTurn(ctx, rawTok, db.ShareDelegationTurn{
		ManagerID:           managerID,
		ConversationMachine: machineID,
		ConversationSession: sessionID,
		ClientMsgID:         clientMsgID,
		Issuer:              caller.Issuer,
		CredentialID:        string(caller.CredentialID),
		OwnerSubject:        caller.OwnerSubject,
		BindingRevision:     caller.BindingRevision,
		AdmissionID:         string(caller.AdmissionID),
		MaxClaims:           shareDelegationMaxClaims,
		ExpiresAt:           s.turnProofs.currentTime().UTC().Add(shareDelegationTurnTTL),
	})
	if err != nil {
		return ""
	}
	return rawTok
}

// RevokeDelegationTurn cancels a previously minted turn delegation token.
func (s *Sharing) RevokeDelegationTurn(ctx context.Context, rawToken string) {
	if rawToken == "" {
		return
	}
	if delStore := s.host.ShareDelegation(); delStore != nil {
		_ = delStore.RevokeShareDelegationTurn(ctx, rawToken)
	}
}

// VerifyDelegation verifies a delegated turn-candidate token or consumes a
// one-time plan-start grant after enforcing center-hub, machine ownership,
// trust, revocation, and local-machine invariants through Host.
func (s *Sharing) VerifyDelegation(ctx context.Context, managerID, machineID string, req devicewire.ShareDelegationRequest) devicewire.ShareVerifyDelegationResult {
	var zero devicewire.ShareVerifyDelegationResult
	if s.host.IsMember() || managerID == "" || machineID == "" ||
		s.host.MachineOwner(machineID) != managerID ||
		s.host.MachineUntrusted(machineID) ||
		s.host.IsMachineRevoked(machineID) ||
		s.host.LocalMachine(machineID) == nil {
		return zero
	}
	delStore := s.host.ShareDelegation()
	routeStore := s.host.ShareRouting()
	issuer := s.host.HubID()
	if delStore == nil || routeStore == nil || issuer == "" || req.Token == "" {
		return zero
	}
	var (
		ident db.ShareDelegationTurnIdentity
		ok    bool
		err   error
		mode  devicewire.ShareCreationMode
	)
	switch req.Kind {
	case devicewire.ShareDelegationTurnCandidate:
		if req.ConversationMachine == "" || req.ConversationSession == "" || req.ClientMsgID == "" {
			return zero
		}
		ident, ok, err = delStore.VerifyShareDelegationTurn(
			ctx,
			req.Token,
			managerID,
			string(req.ConversationMachine),
			string(req.ConversationSession),
			string(req.ClientMsgID),
			issuer,
		)
		mode = devicewire.ShareCreationCandidate
	case devicewire.ShareDelegationPlanStart:
		if !req.PlanID.Valid() || req.TaskIndex < 0 || req.TodoID == "" {
			return zero
		}
		ident, ok, err = delStore.ConsumeSharePlanStartGrant(
			ctx,
			req.Token,
			managerID,
			string(req.PlanID),
			req.TaskIndex,
			string(req.TodoID),
			issuer,
			machineID,
		)
		mode = devicewire.ShareCreationDirect
	default:
		return zero
	}
	if err != nil || !ok {
		return zero
	}
	route, err := routeStore.ShareRouting(ctx, issuer, machineID, managerID)
	if err != nil {
		return zero
	}
	return devicewire.ShareVerifyDelegationResult{
		Verified: true,
		Caller: devicewire.Caller{
			Kind:            devicewire.CallerKindDevice,
			Issuer:          ident.Issuer,
			CredentialID:    devicewire.CredentialID(ident.CredentialID),
			OwnerSubject:    ident.OwnerSubject,
			BindingRevision: ident.BindingRevision,
			AdmissionID:     devicewire.AdmissionID(ident.AdmissionID),
		},
		Authority: route.Authority,
		Mode:      mode,
	}
}

// BindTurn consumes a one-time conversation-start proof, re-verifies live owner
// admission through Host, and persists a delegated turn token.
func (s *Sharing) BindTurn(ctx context.Context, managerID string, p assistantwire.ShareBindTurnParams) assistantwire.ShareBindTurnResult {
	var zero assistantwire.ShareBindTurnResult
	if s.host.IsMember() || managerID == "" || p.Proof == "" || p.ConversationMachine == "" || p.ConversationSession == "" || p.ClientMsgID == "" {
		return zero
	}
	entry, ok := s.turnProofs.consume(p.Proof, managerID)
	if !ok {
		return zero
	}
	delStore := s.host.ShareDelegation()
	issuer := s.host.HubID()
	if delStore == nil || issuer == "" || entry.caller.Issuer != issuer {
		return zero
	}
	if !s.host.VerifyDelegationOwner(ctx, issuer, entry.tokenHash, entry.caller) {
		return zero
	}
	rawTok := rand.Text() + rand.Text()
	err := delStore.PutShareDelegationTurn(ctx, rawTok, db.ShareDelegationTurn{
		ManagerID:           managerID,
		ConversationMachine: string(p.ConversationMachine),
		ConversationSession: string(p.ConversationSession),
		ClientMsgID:         string(p.ClientMsgID),
		Issuer:              entry.caller.Issuer,
		CredentialID:        string(entry.caller.CredentialID),
		OwnerSubject:        entry.caller.OwnerSubject,
		BindingRevision:     entry.caller.BindingRevision,
		AdmissionID:         string(entry.caller.AdmissionID),
		MaxClaims:           shareDelegationMaxClaims,
		ExpiresAt:           s.turnProofs.currentTime().UTC().Add(shareDelegationTurnTTL),
	})
	if err != nil {
		return zero
	}
	return assistantwire.ShareBindTurnResult{
		Bound:  true,
		Token:  rawTok,
		Caller: entry.caller,
	}
}

// IssuePlanGrants consumes a one-time plan-start proof, re-verifies live owner
// admission and plan-origin ownership, and persists per-item direct start grants.
func (s *Sharing) IssuePlanGrants(ctx context.Context, managerID string, p assistantwire.ShareIssuePlanGrantsParams) assistantwire.ShareIssuePlanGrantsResult {
	var zero assistantwire.ShareIssuePlanGrantsResult
	if s.host.IsMember() || managerID == "" || p.Proof == "" || !p.PlanID.Valid() || len(p.Items) == 0 || len(p.Items) > sharePlanMaxGrants {
		return zero
	}
	entry, ok := s.turnProofs.consumePlan(p.Proof, managerID, string(p.PlanID))
	if !ok {
		return zero
	}
	delStore := s.host.ShareDelegation()
	issuer := s.host.HubID()
	if delStore == nil || issuer == "" || entry.caller.Issuer != issuer {
		return zero
	}
	if !s.host.VerifyDelegationOwner(ctx, issuer, entry.tokenHash, entry.caller) {
		return zero
	}
	// Cross-owner guard (Option B): if the plan recorded an originator and a
	// different owner clicked Start, refuse direct grant issuance without blocking start.
	if (p.OriginIssuer != "" || p.OriginOwnerSubject != "") &&
		(p.OriginIssuer != issuer || p.OriginOwnerSubject != entry.caller.OwnerSubject) {
		return assistantwire.ShareIssuePlanGrantsResult{Issued: false, Reason: "origin_mismatch"}
	}
	expiresAt := s.turnProofs.currentTime().UTC().Add(sharePlanGrantTTL)
	seen := make(map[int]bool, len(p.Items))
	dbGrants := make([]db.SharePlanStartGrant, 0, len(p.Items))
	wireGrants := make([]assistantwire.ShareIssuedPlanGrant, 0, len(p.Items))
	for _, it := range p.Items {
		if it.TaskIndex < 0 || it.TodoID == "" || seen[it.TaskIndex] {
			return zero
		}
		seen[it.TaskIndex] = true
		rawTok := rand.Text() + rand.Text()
		dbGrants = append(dbGrants, db.SharePlanStartGrant{
			RawToken:        rawTok,
			ManagerID:       managerID,
			PlanID:          string(p.PlanID),
			TaskIndex:       it.TaskIndex,
			TodoID:          string(it.TodoID),
			Issuer:          entry.caller.Issuer,
			CredentialID:    string(entry.caller.CredentialID),
			OwnerSubject:    entry.caller.OwnerSubject,
			BindingRevision: entry.caller.BindingRevision,
			AdmissionID:     string(entry.caller.AdmissionID),
			ExpiresAt:       expiresAt,
		})
		wireGrants = append(wireGrants, assistantwire.ShareIssuedPlanGrant{
			TaskIndex: it.TaskIndex,
			TodoID:    it.TodoID,
			Token:     rawTok,
			ExpiresAt: expiresAt,
		})
	}
	if err := delStore.PutSharePlanStartGrants(ctx, dbGrants); err != nil {
		return zero
	}
	return assistantwire.ShareIssuePlanGrantsResult{
		Issued: true,
		Grants: wireGrants,
	}
}

// RawParamsHaveResume reports whether raw JSON object params carry a non-empty
// resume_session_id field (case-insensitively). Malformed or non-object params
// fail closed so delegated share claims are never attached to ambiguous starts.
func RawParamsHaveResume(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return true
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return true
	}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return true
		}
		key, ok := ktok.(string)
		if !ok {
			return true
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return true
		}
		if strings.EqualFold(key, "resume_session_id") {
			var resume string
			if err := json.Unmarshal(val, &resume); err != nil || resume != "" {
				return true
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return true
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
		return true
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return true
	}
	return false
}
