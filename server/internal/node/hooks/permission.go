package hooks

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// PermissionSession is what DecidePermission asks about the session a call is made in. Every answer is the one of the
// moment it is asked: a session can change while its card is up.
type PermissionSession interface {
	// AwaitLoaded waits for the sessions' state. Until then a guest or an assistant cannot be told from anyone else.
	AwaitLoaded(ctx context.Context) error
	IsAssistant(in hookwire.Input) bool
	// IsInbox says that the assistant's conversation handles what strangers sent.
	IsInbox(in hookwire.Input) bool
	IsGuest(in hookwire.Input) bool
	IsVisitor(in hookwire.Input) bool
	IsReadOnly(in hookwire.Input) bool
	// TaintEnforced says that the session has read outside content and the owner wants that acted on.
	TaintEnforced(in hookwire.Input) bool
}

// PermissionChecks are the rules a call may be answered by without asking the owner. Each says what it makes of the
// call or keeps one thing; DecidePermission alone says which are asked and when.
type PermissionChecks interface {
	// Card fills in ix, the card that asks for the call. folded says that the tool only carries another tool's call;
	// inner is that tool, or "" when what it carries cannot be read.
	Card(ctx context.Context, in hookwire.Input, ix proto.Interaction) (card proto.Interaction, inner string, folded bool)
	// SharedMemory gives the reason to refuse a write to the memory all conversations share, or "".
	SharedMemory(in hookwire.Input) string
	// OwnWorkspace and OutsideRead are the calls an assistant makes without a card.
	OwnWorkspace(in hookwire.Input) bool
	OutsideRead(in hookwire.Input) bool
	// DocumentPreview is a read-only document tool the session may use.
	DocumentPreview(ctx context.Context, in hookwire.Input) bool
	// FoldGranted says that the owner answered "Always" for inner in this session; GrantFold keeps such an answer and
	// ClearFoldGrants drops the session's.
	FoldGranted(in hookwire.Input, inner string) bool
	GrantFold(in hookwire.Input, inner string)
	ClearFoldGrants(in hookwire.Input)
}

// PermissionCard asks the owner, and does what follows an approval.
type PermissionCard interface {
	// Ask waits for the owner. The error is ErrDisconnected when the card can be asked again; without an answer or an
	// error the wait ended for another reason.
	Ask(ctx context.Context, card proto.Interaction) (res proto.Resolution, answered bool, err error)
	// FollowApproval looks whether the session's terminal takes the approval.
	FollowApproval(in hookwire.Input)
	// LeavePlanMode forgets that the session went into plan mode by itself.
	LeavePlanMode(in hookwire.Input)
	SaveReceipt(in hookwire.Input, card proto.Interaction, res proto.Resolution)
}

// DecidePermission answers Claude Code's request for permission to make an ordinary call; a plan and a question have
// flows of their own. The order of the steps is the rule that says what runs without the owner, so it is written out
// here and nowhere else. ix is the card before it is filled in.
//
// Another hook may answer the same call first (hookdecided.go). That is looked at before what became of the card: the
// call is decided, so neither an answer nor an error of the card counts any more. A lost hub is an error, and the hook
// asks again; any other wait without an answer leaves the call to the terminal, never refused and never approved.
func DecidePermission(ctx context.Context, auth *Authorizer, s PermissionSession, c PermissionChecks, o PermissionCard, in hookwire.Input, ix proto.Interaction) (PermissionDecision, error) {
	card, inner, folded := c.Card(ctx, in, ix)
	if s.AwaitLoaded(ctx) != nil {
		return DenyPermission("Session state unavailable."), nil
	}
	assistant := s.IsAssistant(in)
	if assistant && s.IsInbox(in) {
		if why := c.SharedMemory(in); why != "" {
			return DenyPermission(why), nil
		}
	}
	if assistant && (c.OwnWorkspace(in) || c.OutsideRead(in)) || c.DocumentPreview(ctx, in) {
		return AllowPermission(), nil
	}
	// Assistant grants live at the hub so revocation applies to the next request. Inbox handling conversations process
	// untrusted external input, so never offer a whole-tool Bash session grant that would auto-approve arbitrary later
	// shell mutations (#15267). Guests never receive hub-remembered Always allow grants.
	guest := s.IsGuest(in)
	if assistant && !guest && !s.IsVisitor(in) && !s.TaintEnforced(in) && !(in.ToolName == "Bash" && s.IsInbox(in)) {
		card.AlwaysKeys = []string{alwaysKey(in)}
	}
	// Another hook may answer it first: then nothing is shown, or what was is withdrawn.
	ctx, answered, stop := auth.Watch(ctx, in)
	defer stop()
	if auth.Grace(ctx, answered) {
		return PermissionDecision{}, nil
	}
	// An Agent session that already chose "Always" for this exact inner original tool gets the meta-call allowed without
	// another card. It never becomes a Claude addRules rule for the meta-tool. Assistant sessions keep their
	// hub-remembered AlwaysKeys path above and are not granted here.
	if inner != "" && mayHoldFoldGrants(s, c, in) && c.FoldGranted(in, inner) {
		return AllowPermission(), nil
	}
	res, ok, err := o.Ask(ctx, card)
	if answered() {
		return PermissionDecision{}, nil
	}
	if err != nil || !ok || res.Allow == nil {
		return PermissionDecision{}, err
	}
	if !*res.Allow {
		return DenyPermission(cmp.Or(res.ReceiptMessage, res.Message, "用户在手机上拒绝了这次调用。")), nil
	}
	d := AllowPermission()
	switch {
	case folded:
		// "Always" on a folded meta-card grants only the unpacked original tool for this session, at the node. Never
		// addRules the meta-tool name: a rule on persona_tool_call would wildcard every folded tool. A malformed envelope
		// grants nothing; the MCP server rejects the call anyway, and the one-shot allow still lets the chain return its
		// validation error.
		if res.Always && inner != "" && !assistant && !guest && mayHoldFoldGrants(s, c, in) {
			c.GrantFold(in, inner)
		}
	case res.Always && !assistant && !guest && mayHoldSessionGrants(s, in):
		d = AllowPermissionForSession(in.ToolName)
	}
	if !assistant { // Claude may not take it: its safety checks keep their dialog (allowwatch.go, #3752)
		o.FollowApproval(in)
	}
	o.LeavePlanMode(in)
	o.SaveReceipt(in, card, res)
	return d, nil
}

// mayHoldSessionGrants reports whether the session may hold a session-wide tool grant right now.
// Every predicate is re-evaluated live because session state can change while the card is up.
func mayHoldSessionGrants(s PermissionSession, in hookwire.Input) bool {
	return !s.IsGuest(in) && !s.IsVisitor(in) && !s.IsAssistant(in) && !s.TaintEnforced(in) && !s.IsReadOnly(in)
}

// mayHoldFoldGrants says whether the session may use and keep grants for folded tools, and drops those of one that may
// not. It is asked again before a grant is kept, because the session can change while the card is up.
func mayHoldFoldGrants(s PermissionSession, c PermissionChecks, in hookwire.Input) bool {
	if !mayHoldSessionGrants(s, in) {
		c.ClearFoldGrants(in)
		return false
	}
	return true
}

// alwaysKey is what the hub remembers an "Always" by. File grants cover only the file's directory. The keys stay
// compatible with grants made by earlier nodes.
func alwaysKey(in hookwire.Input) string {
	scope := FileRuleScope(in.ToolName, json.RawMessage(in.ToolInput))
	switch {
	case scope == "":
		return "tool:" + in.ToolName
	case in.ToolName == "Read":
		return "tool:Read(" + scope + ")"
	}
	// Claude Code matches path rules on Read and Edit only; Edit(path) covers every file-editing tool, a Write(path)
	// rule is never matched.
	return "tool:Edit(" + scope + ")"
}
