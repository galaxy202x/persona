package hub

import (
	"context"
	"crypto/rand"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
)

type shareTurnTokenKey struct{}
type shareTurnStartProofKey struct{}
type sharePlanStartProofKey struct{}
type verifiedDelegatedShareKey struct{}
type legacyTodoStartKey struct{}
type allowTodoCreationIDKey struct{}

type verifiedDelegatedShare struct {
	Caller    devicewire.Caller
	Authority devicewire.ShareAuthority
	Mode      devicewire.ShareCreationMode
}

func withShareTurnToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, shareTurnTokenKey{}, token)
}

func shareTurnTokenOf(ctx context.Context) string {
	tok, _ := ctx.Value(shareTurnTokenKey{}).(string)
	return tok
}

func withShareTurnStartProof(r *http.Request, proof string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), shareTurnStartProofKey{}, proof))
}

func shareTurnStartProofOf(ctx context.Context) string {
	proof, _ := ctx.Value(shareTurnStartProofKey{}).(string)
	return proof
}

func withSharePlanStartProof(r *http.Request, proof string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), sharePlanStartProofKey{}, proof))
}

func sharePlanStartProofOf(ctx context.Context) string {
	proof, _ := ctx.Value(sharePlanStartProofKey{}).(string)
	return proof
}

func withVerifiedDelegatedShare(ctx context.Context, res devicewire.ShareVerifyDelegationResult) context.Context {
	return context.WithValue(ctx, verifiedDelegatedShareKey{}, verifiedDelegatedShare{
		Caller:    res.Caller,
		Authority: res.Authority,
		Mode:      res.Mode,
	})
}

func verifiedDelegatedShareOf(ctx context.Context) (verifiedDelegatedShare, bool) {
	v, ok := ctx.Value(verifiedDelegatedShareKey{}).(verifiedDelegatedShare)
	return v, ok
}

func withLegacyTodoStart(ctx context.Context) context.Context {
	return context.WithValue(ctx, legacyTodoStartKey{}, true)
}

func isLegacyTodoStart(ctx context.Context) bool {
	v, _ := ctx.Value(legacyTodoStartKey{}).(bool)
	return v
}

func withAllowTodoCreationID(ctx context.Context) context.Context {
	return context.WithValue(ctx, allowTodoCreationIDKey{}, true)
}

func isAllowTodoCreationID(ctx context.Context) bool {
	v, _ := ctx.Value(allowTodoCreationIDKey{}).(bool)
	return v
}

func (h *Hub) mintTurnStartProof(managerID, tokenHash string, caller devicewire.Caller) string {
	return h.sharing().MintTurnStartProof(managerID, tokenHash, caller)
}

func (h *Hub) deleteTurnStartProof(token string) {
	h.sharing().DeleteTurnStartProof(token)
}

func (h *Hub) mintPlanStartProof(managerID, planID, tokenHash string, caller devicewire.Caller) string {
	return h.sharing().MintPlanStartProof(managerID, planID, tokenHash, caller)
}

func (h *Hub) deletePlanStartProof(token string) {
	h.sharing().DeletePlanStartProof(token)
}

func isShareClaimRoute(r *http.Request) bool { return publicshare.IsClaimRoute(r) }

func (h *Hub) admitOwnerDevice(r *http.Request) (devicewire.Caller, string, bool) {
	p, ok := r.Context().Value(principalKey{}).(principal)
	if !ok || p.ID == "" || p.Role != roleFull || h.store == nil || h.peerComponent().IsMember() {
		return devicewire.Caller{}, "", false
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 {
		return devicewire.Caller{}, "", false
	}
	hash := hashToken(strings.TrimPrefix(auth, "Bearer "))
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	token, err := h.store.DeviceTokenByHash(ctx, hash)
	if err != nil || token == nil || token.ID != p.ID || token.Role != roleFull || token.Kind == "link" {
		return devicewire.Caller{}, "", false
	}
	s := h.ownerAuthStore()
	if s == nil {
		return devicewire.Caller{}, "", false
	}
	binding, release, err := s.AdmitOwner(ctx, h.hubID(), hash)
	if err != nil || binding.Subject == nil || *binding.Subject == "" || binding.Revision < 1 {
		if release != nil {
			release()
		}
		return devicewire.Caller{}, "", false
	}
	release()
	return devicewire.Caller{
		Kind:            devicewire.CallerKindDevice,
		Issuer:          h.hubID(),
		CredentialID:    devicewire.CredentialID(binding.CredentialID),
		OwnerSubject:    *binding.Subject,
		BindingRevision: binding.Revision,
		AdmissionID:     devicewire.AdmissionID(rand.Text()),
	}, hash, true
}

func (h *Hub) verifyShareDelegation(ctx context.Context, managerID, machineID string, req devicewire.ShareDelegationRequest) devicewire.ShareVerifyDelegationResult {
	return h.sharing().VerifyDelegation(ctx, managerID, machineID, req)
}

func (h *Hub) busShareBindTurn(ctx context.Context, c *busConn, p assistantwire.ShareBindTurnParams) (assistantwire.ShareBindTurnResult, error) {
	if c == nil || c.ident.ID == "" {
		return assistantwire.ShareBindTurnResult{}, nil
	}
	return h.sharing().BindTurn(ctx, c.ident.ID, p), nil
}

func (h *Hub) busShareIssuePlanGrants(ctx context.Context, c *busConn, p assistantwire.ShareIssuePlanGrantsParams) (assistantwire.ShareIssuePlanGrantsResult, error) {
	if c == nil || c.ident.ID == "" {
		return assistantwire.ShareIssuePlanGrantsResult{}, nil
	}
	return h.sharing().IssuePlanGrants(ctx, c.ident.ID, p), nil
}

func (h *Hub) busShareVerifyDelegation(ctx context.Context, c *busConn, p devicewire.ShareVerifyDelegationParams) (devicewire.ShareVerifyDelegationResult, error) {
	if c == nil || c.ident.ID == "" {
		return devicewire.ShareVerifyDelegationResult{}, nil
	}
	return h.sharing().VerifyDelegation(ctx, c.ident.ID, string(p.MachineID), p.Delegation), nil
}

func init() {
	handleTypedBus(assistantwire.ShareBindTurnMethod, "invalid share turn bind: ", (*Hub).busShareBindTurn)
	handleTypedBus(assistantwire.ShareIssuePlanGrantsMethod, "invalid share plan grants issue: ", (*Hub).busShareIssuePlanGrants)
	handleTypedBus(devicewire.ShareVerifyDelegationMethod, "invalid share delegation verify: ", (*Hub).busShareVerifyDelegation)
}
