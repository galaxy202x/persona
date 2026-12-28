package hub

import (
	"context"
	"crypto/rand"
	"net/http"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Clarification/trusted-submission context keys and node-call envelope assembly stay in root (SHARE-1).

type trustedSubmissionKey struct{}
type clarificationRequestProofKey struct{}
type verifiedClarificationKey struct{}
type contentTaintAttestedKey struct{}

func contentTaintAttested(ctx context.Context) bool {
	_, mgr := callerOf(ctx)
	ok, _ := ctx.Value(contentTaintAttestedKey{}).(bool)
	return mgr || ok
}

func withClarificationRequestProof(r *http.Request, token string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), clarificationRequestProofKey{}, token))
}

func clarificationRequestProof(ctx context.Context) string {
	token, _ := ctx.Value(clarificationRequestProofKey{}).(string)
	return token
}

func withVerifiedClarification(ctx context.Context, text string) context.Context {
	return context.WithValue(ctx, verifiedClarificationKey{}, devicewire.Submission{
		ID: devicewire.SubmissionID(rand.Text()), Kind: devicewire.SubmissionApprovalClarification, OriginalText: text,
	})
}

func (h *Hub) humanSubmissionDeps() httpauth.HumanSubmissionDeps {
	return httpauth.HumanSubmissionDeps{
		HubID:    h.hubID,
		IsMember: h.peerComponent().IsMember,
		HasStore: func() bool { return h.store != nil },
		Principal: func(ctx context.Context) (string, string, bool) {
			p, ok := ctx.Value(principalKey{}).(principal)
			return p.ID, p.Role, ok
		},
		DeviceTokenByHash: func(ctx context.Context, hash string) (*db.DeviceToken, error) {
			return h.store.DeviceTokenByHash(ctx, hash)
		},
		OwnerAuth: func() httpauth.ShareOwnerAuthStore {
			if s := h.ownerAuthStore(); s != nil {
				return s
			}
			return nil
		},
		WithSubmission: func(ctx context.Context, s devicewire.Submission) context.Context {
			return context.WithValue(ctx, trustedSubmissionKey{}, s)
		},
		HasSubmission: func(ctx context.Context) bool {
			_, ok := ctx.Value(trustedSubmissionKey{}).(devicewire.Submission)
			return ok
		},
	}
}

func (h *Hub) captureHumanSubmission(r *http.Request, text string) *http.Request {
	return httpauth.CaptureHumanSubmission(r, text, h.humanSubmissionDeps())
}

func (h *Hub) captureOwnerAnswer(r *http.Request) *http.Request {
	return httpauth.CaptureOwnerAnswer(r, h.humanSubmissionDeps())
}

// attachNodeCaller excludes manager-originated device.call, regardless of any
// principal retained on a tool's transport. Reserved fields live in the envelope.
func attachNodeCaller(ctx context.Context, p *devicewire.NodeCall) {
	p.LegacyTodoStart, p.AllowTodoCreationID, p.ContentTaintAttested = isLegacyTodoStart(ctx), isAllowTodoCreationID(ctx), contentTaintAttested(ctx)
	if v, ok := verifiedDelegatedShareOf(ctx); ok && devicewire.IsSessionStart(p.Method) {
		caller, authority := v.Caller, v.Authority
		p.Caller, p.Authority, p.ShareMode, p.Submission = &caller, &authority, v.Mode, nil
		return
	}
	caller := devicewire.Caller{Kind: devicewire.CallerKindSystem}
	if _, manager := callerOf(ctx); !manager {
		if c := devicewire.CallerOf(ctx); c.Kind == devicewire.CallerKindDevice {
			caller = c
		}
	}
	p.Caller = &caller
	if submission, ok := ctx.Value(trustedSubmissionKey{}).(devicewire.Submission); caller.Kind == devicewire.CallerKindDevice && ok {
		p.Submission = &submission
	}
	if submission, ok := ctx.Value(verifiedClarificationKey{}).(devicewire.Submission); ok {
		p.Submission = &submission
	}
}
