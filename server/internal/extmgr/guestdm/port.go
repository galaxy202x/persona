// Package guestdm is the domain-neutral port between the extension manager root
// and the host-assembled visitor-DM policies.
//
// The root extmgr package classifies each channel.receive message's owner/guest
// identity and selects the policy assembled for the call's channel contribution;
// it never names a plugin or channel id. Each policy owns its rules and state
// (the larkx component implements Policy/WorkspacePolicy and is registered at
// the composition root, server/internal/assistant/main.go).
//
//persona:layer library
package guestdm

import (
	"context"
	"encoding/json"
	"errors"
	"maps"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// WorkspaceProviderID is the private read-only adapter extension id.
const WorkspaceProviderID = "guest-workspace"

// WorkspaceProviderTool is the MCP tool the read-only adapter exposes.
const WorkspaceProviderTool = "guestworkspace_query"

// ErrWorkspaceUnavailable reports that a workspace read cannot be authorized
// or executed against the live grant revision.
var ErrWorkspaceUnavailable = errors.New("workspace access is unavailable")

// Host is the manager surface one visitor policy needs for a single receive
// call. The root binds it to the exact verified extension installation and
// channel contribution of that call.
type Host interface {
	ConfigRaw() json.RawMessage
	Audit(action, reason string, fields map[string]any)
	CallAssistant(ctx context.Context, turn assistantwire.LarkxDMGuestTurn) error
}

// WorkspaceHost is the manager surface the workspace read/send path needs. The
// root package implements it with its registry, MCP caller and channel sender.
type WorkspaceHost interface {
	Host
	WorkspaceConfigRaw() json.RawMessage
	WorkspaceRevision(ctx context.Context) (revision string, ok bool)
	InvokeWorkspaceRead(ctx context.Context, profile, tool string, q assistantwire.LarkxWorkspaceQuery) (string, error)
	SendWorkspaceAnswer(ctx context.Context, chatID, requestID, text string) error
	NotifyWorkspaceRevoked(ctx context.Context)
}

// Policy is one channel contribution's assembled visitor admission rules.
type Policy interface {
	Receive(ctx context.Context, h Host, channelID string, raw json.RawMessage) (handled bool, err error)
}

// SourceResolver reports the channel contribution a previously admitted request
// was verified against, so later assistant callbacks (audit, reply) use the same
// source instead of a plugin-name default.
type SourceResolver interface {
	RequestSource(requestID string) (channelID string, ok bool)
}

// WorkspacePolicy is a visitor policy that additionally owns the private
// read-only workspace grant and its in-flight operations.
type WorkspacePolicy interface {
	Policy
	SourceResolver
	WorkspaceCall(ctx context.Context, h WorkspaceHost, req assistantwire.LarkxWorkspaceRequest) (assistantwire.LarkxWorkspaceResponse, error)
	// CancelWorkspace cancels in-flight workspace operations for any of the given
	// extension installation ids and reports whether one is a dependency.
	CancelWorkspace(extensionIDs ...string) bool
}

// ErrAmbiguousCallback reports an assistant callback whose request source is no longer in process memory while
// more than one visitor policy is assembled: the channel cannot be guessed.
var ErrAmbiguousCallback = errors.New("visitor callback source is ambiguous")

// Service is the visitor surface the manager root calls. The default Registry
// is the composition root's assembly; the root itself knows no channel ids.
type Service interface {
	Receive(ctx context.Context, h Host, channelID string, raw json.RawMessage) (handled bool, err error)
	WorkspaceCall(ctx context.Context, h WorkspaceHost, req assistantwire.LarkxWorkspaceRequest) (assistantwire.LarkxWorkspaceResponse, error)
	CancelWorkspace(extensionIDs ...string) bool
	RequestSource(requestID string) (channelID string, ok bool)
	// ResolveCallback returns the verified channel for an audit, workspace or reply callback. A request record that
	// survived in memory wins; after a restart or expiry, the sole registered policy owns the callback. With several
	// policies and no record it fails closed instead of guessing.
	ResolveCallback(requestID string) (channelID string, err error)
	ResolveReply(requestID, channelID string) (string, error)
}

// Registry selects the policy assembled for a channel contribution and forwards
// the shared workspace callbacks to the policies that implement them.
type Registry struct {
	policies  map[string]Policy
	workspace []WorkspacePolicy
}

// NewRegistry assembles one policy per channel contribution id.
func NewRegistry(policies map[string]Policy) *Registry {
	r := &Registry{policies: maps.Clone(policies)}
	for _, p := range r.policies {
		if wp, ok := p.(WorkspacePolicy); ok {
			r.workspace = append(r.workspace, wp)
		}
	}
	return r
}

func (r *Registry) Receive(ctx context.Context, h Host, channelID string, raw json.RawMessage) (bool, error) {
	if r == nil {
		return false, nil
	}
	p, ok := r.policies[channelID]
	if !ok {
		return false, nil
	}
	return p.Receive(ctx, h, channelID, raw)
}

func (r *Registry) WorkspaceCall(ctx context.Context, h WorkspaceHost, req assistantwire.LarkxWorkspaceRequest) (assistantwire.LarkxWorkspaceResponse, error) {
	if r == nil || len(r.workspace) == 0 {
		return assistantwire.LarkxWorkspaceResponse{}, ErrWorkspaceUnavailable
	}
	// The private workspace adapter has one owner in the supported assembly.
	return r.workspace[0].WorkspaceCall(ctx, h, req)
}

func (r *Registry) CancelWorkspace(extensionIDs ...string) bool {
	if r == nil {
		return false
	}
	affected := false
	for _, wp := range r.workspace {
		if wp.CancelWorkspace(extensionIDs...) {
			affected = true
		}
	}
	return affected
}

func (r *Registry) RequestSource(requestID string) (string, bool) {
	if r == nil {
		return "", false
	}
	for _, p := range r.policies {
		if resolver, ok := p.(SourceResolver); ok {
			if channelID, found := resolver.RequestSource(requestID); found {
				return channelID, true
			}
		}
	}
	return "", false
}

// ErrReplySourceMismatch reports a guest reply addressed to a channel other than its verified source.
var ErrReplySourceMismatch = errors.New("guest reply source mismatch")

// ResolveReply resolves the channel for a channels.send carrying a guest request id. A known record wins and a
// supplied channel must match it; an omitted channel uses the unique-policy fallback; an explicit channel with no
// guest record is an ordinary owner send and is left untouched.
func (r *Registry) ResolveReply(requestID, channelID string) (string, error) {
	if src, ok := r.RequestSource(requestID); ok {
		if channelID == "" {
			return src, nil
		}
		if channelID != src {
			return "", ErrReplySourceMismatch
		}
		return channelID, nil
	}
	if channelID != "" {
		return channelID, nil
	}
	return r.ResolveCallback(requestID)
}

func (r *Registry) ResolveCallback(requestID string) (string, error) {
	if channelID, ok := r.RequestSource(requestID); ok {
		return channelID, nil
	}
	if r == nil || len(r.policies) != 1 {
		return "", ErrAmbiguousCallback
	}
	for channelID := range r.policies {
		return channelID, nil
	}
	return "", ErrAmbiguousCallback
}

// Identity values classify the owner/guest combination of one channel.receive message.
const (
	// IdentityOwner is an ordinary owner message: no guest descriptor and owner
	// explicitly true or omitted (legacy plugins omit owner).
	IdentityOwner = iota
	// IdentityGuest is an explicit owner:false message carrying a guest descriptor.
	IdentityGuest
	// IdentityInvalid is a missing or contradictory identity that must be rejected.
	IdentityInvalid
)

// ClassifyMessage decides the entry path from the message JSON alone. The
// decision is independent of the channel id; policy availability and descriptor
// validity are checked after selection.
func ClassifyMessage(message json.RawMessage) (int, error) {
	var in struct {
		Owner *bool           `json:"owner"`
		Guest json.RawMessage `json:"guest"`
	}
	if err := json.Unmarshal(message, &in); err != nil {
		return IdentityInvalid, err
	}
	guest := len(in.Guest) > 0 && string(in.Guest) != "null"
	if !guest {
		if in.Owner == nil || *in.Owner {
			return IdentityOwner, nil
		}
		return IdentityInvalid, nil // explicit owner:false without a guest descriptor
	}
	// A guest descriptor must be an object. Field/version validity belongs to the
	// assembled policy; a missing owner or owner:true with a guest is a hard conflict.
	var descriptor map[string]json.RawMessage
	if err := json.Unmarshal(in.Guest, &descriptor); err != nil {
		return IdentityInvalid, nil
	}
	if in.Owner == nil || *in.Owner {
		return IdentityInvalid, nil
	}
	return IdentityGuest, nil
}

// Audit forwards assistant metadata through the source-bound host. No question
// or draft content is accepted.
func Audit(h Host, a assistantwire.LarkxDMGuestAudit) {
	if a.Action == "" || len(a.Action) > 40 {
		return
	}
	h.Audit(a.Action, a.Reason, map[string]any{"chat_id": a.ChatID, "sender_id": a.SenderID,
		"request_id": a.Request, "session_id": a.Session})
}
