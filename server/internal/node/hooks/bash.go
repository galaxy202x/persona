package hooks

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// BashSession is what DecideBash asks about the session a call is made in.
type BashSession interface {
	// AwaitLoaded waits for the sessions' state. Until then a guest or an assistant cannot be told from anyone else.
	AwaitLoaded(ctx context.Context) error
	IsGuest(in hookwire.Input) bool
	IsAssistant(in hookwire.Input) bool
}

// BashChecks are the rules a Bash call may meet. Each says what it makes of the call; DecideBash alone says which are
// asked, in what order, and which answer ends them.
type BashChecks interface {
	// ComputerUse and OnePassword give the reason to refuse command, or "".
	ComputerUse(ctx context.Context, in hookwire.Input, command string) string
	OnePassword(in hookwire.Input, command string) string
	// Taint is the check on a session that has read outside content; a card it raises is ix.
	Taint(ctx context.Context, in hookwire.Input, command string, ix proto.Interaction) (Decision, error)
	// DocumentRedirect refuses a document write that has its own tool, with the reason that names the tool.
	DocumentRedirect(ctx context.Context, in hookwire.Input, command string) (reason string, refused bool)
	// WriteBoundary may give a refusal together with the error that caused it: see DecideBash.
	WriteBoundary(ctx context.Context, in hookwire.Input, ix proto.Interaction) (Decision, error)
	// AssistantBash is the whole rule for an assistant's call: the command gates with the write boundary inside, then
	// content taint, then an edited approval.
	AssistantBash(ctx context.Context, in hookwire.Input, ix proto.Interaction) (Decision, error)
}

// DecideBash decides a Bash call before it runs. The order of the checks is the rule that says what may run, so it is
// written out here and nowhere else. ix is the card a check may raise; writeBoundary says that the hook's conversation
// started with the write boundary.
//
// An error and a decision can come together: the write boundary refuses a call whose card could not be asked, and the
// caller tells a hook that can ask again to do so (ErrDisconnected) or prints the refusal. A failed taint check gives
// the error alone.
func DecideBash(ctx context.Context, s BashSession, c BashChecks, in hookwire.Input, ix proto.Interaction, writeBoundary bool) (Decision, error) {
	var call struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(in.ToolInput, &call) == nil {
		if why := c.ComputerUse(ctx, in, call.Command); why != "" {
			return Deny(why), nil
		}
		if why := c.OnePassword(in, call.Command); why != "" {
			return Deny(why), nil
		}
	}
	if s.AwaitLoaded(ctx) != nil {
		return Deny("Session state unavailable."), nil
	}
	if s.IsGuest(in) {
		return Deny("Bash is not available in guest sessions."), nil
	}
	if s.IsAssistant(in) {
		return c.AssistantBash(ctx, in, ix)
	}
	taint, err := c.Taint(ctx, in, call.Command, ix)
	if err != nil {
		return Decision{}, err
	}
	// The owner's approval of a tainted call answers for that alone: under the write boundary the call goes on to be
	// checked, and the approval is not printed when the boundary has no say.
	if taint.verdict == verdictDeny || (taint.verdict == verdictAllow && !writeBoundary) {
		return taint, nil
	}
	if why, refused := c.DocumentRedirect(ctx, in, call.Command); refused {
		return Deny(why), nil
	}
	if writeBoundary {
		return c.WriteBoundary(ctx, in, SecondCard(ix))
	}
	return Decision{}, nil
}
