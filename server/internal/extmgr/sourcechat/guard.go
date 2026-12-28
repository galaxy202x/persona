// Package sourcechat implements the same-source /agent duplicate-send guard
// shared by connector callers. It reads the persisted channel anchor and the
// caller's guest/visitor classification without depending on the extmgr root
// package, so the root keeps only a thin adapter.
//
//persona:layer library
package sourcechat

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	ToolSend   = "larkx_send"
	ToolSendDM = "larkx_send_dm"

	// RefusalKey is the trilingual model-facing instruction
	// (connector-gate.same_source_reply).
	RefusalKey = "connector-gate.same_source_reply"

	// ChannelsStateKey is the shared "channels.state" setting key.
	ChannelsStateKey = "channels.state"
)

// Store is the subset of the root manager's store the guard reads.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
}

// PeerResolver maps a larkx direct-chat id to the peer user id.
type PeerResolver func(ctx context.Context, chatID string) (userID string, found bool, err error)

// target is one source conversation the turn's final answer is posted to.
type target struct {
	chatID     string
	peerUserID string
	replyTo    string
}

// Result is the guard decision. Its fields stay unexported: callers read them
// through methods, keeping the library package free of exported records.
type Result struct {
	blocked bool
	text    string
	name    string
	args    json.RawMessage
}

// Blocked reports whether the send must be refused before PrepareCall.
func (r Result) Blocked() bool { return r.blocked }

// Text is the trilingual model-facing refusal.
func (r Result) Text() string { return r.text }

// Name is the effective tool name after fold unwrapping.
func (r Result) Name() string { return r.name }

// Args are the effective arguments after fold unwrapping and reply_to backfill.
func (r Result) Args() json.RawMessage { return r.args }

// Guard decides whether a connector send duplicates the automatic reply.
type Guard struct {
	store       Store
	resolvePeer PeerResolver
}

// NewGuard builds a guard with the given store and optional peer resolver.
func NewGuard(store Store, resolvePeer PeerResolver) Guard {
	return Guard{store: store, resolvePeer: resolvePeer}
}

// Check returns the refusal when blocked and the effective call name/args.
func (g Guard) Check(ctx context.Context, session, name string, args json.RawMessage) Result {
	tool, callArgs, folded := NormalizeCall(name, args)
	result := Result{name: name, args: args}
	if tool == "" || session == "" || g.store == nil {
		return result
	}
	if folded {
		result.name, result.args = tool, callArgs
	}
	sources := g.targets(ctx, session)
	if len(sources) == 0 {
		return result
	}
	chatID, userID := TargetOf(callArgs)
	mediaOnly := MediaOnly(callArgs)
	guest := CallerIsGuest(ctx)
	for _, src := range sources {
		if !Blocks(tool, chatID, userID, src) {
			continue
		}
		if mediaOnly && !guest {
			if tool == ToolSend {
				if updated, changed := withReplyTo(callArgs, src.replyTo); changed {
					result.args = updated
				}
			}
			return result
		}
		result.blocked = true
		result.text = i18n.T(i18n.From(ctx), RefusalKey)
		return result
	}
	return result
}

// CallerIsGuest reports the assistant-attached guest/visitor classification.
func CallerIsGuest(ctx context.Context) bool {
	if _, guest, marked := connector.ToolCallScopeOf(ctx); marked && guest {
		return true
	}
	return requestrole.Visitor(ctx) != ""
}

// MediaOnly reports a send with no non-blank text and at least one media path.
func MediaOnly(args json.RawMessage) bool {
	var in struct {
		Text  string `json:"text"`
		Image string `json:"image"`
		File  string `json:"file"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return false
	}
	if strings.TrimSpace(in.Text) != "" {
		return false
	}
	return strings.TrimSpace(in.Image) != "" || strings.TrimSpace(in.File) != ""
}

// withReplyTo fills reply_to when omitted; explicit values win.
func withReplyTo(args json.RawMessage, replyTo string) (json.RawMessage, bool) {
	if strings.TrimSpace(replyTo) == "" {
		return args, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
		return args, false
	}
	if raw, ok := fields["reply_to"]; ok {
		var existing string
		if json.Unmarshal(raw, &existing) == nil && strings.TrimSpace(existing) != "" {
			return args, false
		}
	}
	fields["reply_to"], _ = json.Marshal(replyTo)
	updated, err := json.Marshal(fields)
	if err != nil {
		return args, false
	}
	return updated, true
}

// NormalizeCall recognizes the send tools in every runtime wire form.
func NormalizeCall(name string, args json.RawMessage) (tool string, inner json.RawMessage, folded bool) {
	if innerName, innerArgs, ok := compat.FoldInnerCall(name, args); ok {
		name, args = innerName, innerArgs
		folded = true
	}
	name = normalizeToolName(name)
	switch name {
	case ToolSend, ToolSendDM:
		return name, args, folded
	default:
		return "", nil, folded
	}
}

func normalizeToolName(name string) string {
	name = strings.TrimSpace(name)
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		if i := strings.LastIndex(rest, "__"); i > 0 {
			name = rest[i+2:]
		}
	}
	for _, prefix := range []string{"mcp_larkx_", "mcp__larkx__"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			return rest
		}
	}
	return name
}

// TargetOf extracts the destination chat or user id.
func TargetOf(args json.RawMessage) (chatID, userID string) {
	var in struct {
		Chat   string `json:"chat"`
		ChatID string `json:"chat_id"`
		User   string `json:"user"`
		UserID string `json:"user_id"`
	}
	_ = json.Unmarshal(args, &in)
	chatID = firstNonEmpty(in.Chat, in.ChatID)
	userID = firstNonEmpty(in.User, in.UserID)
	return chatID, userID
}

// Blocks reports whether a call targets the source conversation.
func Blocks(tool, chatID, userID string, src target) bool {
	switch tool {
	case ToolSend:
		return src.chatID != "" && chatID == src.chatID
	case ToolSendDM:
		return src.chatID != "" && src.peerUserID != "" && userID != "" && userID == src.peerUserID
	default:
		return false
	}
}

func (g Guard) targets(ctx context.Context, session string) []target {
	var saved map[string]json.RawMessage
	found, err := g.store.Setting(ctx, ChannelsStateKey, &saved)
	if err != nil || !found {
		return nil
	}
	var out []target
	seen := map[string]bool{}
	anchorsRaw, ok := saved["channel_anchor"]
	if !ok {
		return nil
	}
	var anchors map[string]map[string]any
	if err := json.Unmarshal(anchorsRaw, &anchors); err != nil {
		return nil
	}
	for key, entry := range anchors {
		if !anchorKeyNamesSession(key, session) {
			continue
		}
		contribution, _ := entry["contribution"].(string)
		chatID, _ := entry["chat_id"].(string)
		replyTo, _ := entry["reply_to"].(string)
		if contribution != "larkx" || strings.TrimSpace(chatID) == "" || seen[chatID] {
			continue
		}
		seen[chatID] = true
		out = append(out, target{chatID: chatID, replyTo: replyTo})
	}
	if g.resolvePeer != nil {
		for i := range out {
			if peer, found, err := g.resolvePeer(ctx, out[i].chatID); err == nil && found {
				out[i].peerUserID = peer
			}
		}
	}
	return out
}

func anchorKeyNamesSession(key, session string) bool {
	decoded, err := url.PathUnescape(key)
	if err != nil {
		decoded = key
	}
	_, sKey, ok := strings.Cut(decoded, "/")
	if !ok {
		return false
	}
	return sKey == session
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
