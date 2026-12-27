package hooks

import "encoding/json"

const (
	verdictDeny  = "deny"
	verdictAllow = "allow"
)

// Decision is what a check says of a tool call before it runs. The zero Decision leaves the call to the CLI and its own
// permission flow; Deny refuses it, Allow and AllowRewritten approve it.
type Decision struct {
	verdict      string
	reason       string
	updatedInput json.RawMessage
}

// Deny refuses the call, with the reason the model is given.
func Deny(reason string) Decision { return Decision{verdict: verdictDeny, reason: reason} }

// Allow approves the call as it is.
func Allow(reason string) Decision { return Decision{verdict: verdictAllow, reason: reason} }

// AllowRewritten approves input, the whole tool input, in place of the call's own. Nothing of the original is approved.
func AllowRewritten(reason string, input json.RawMessage) Decision {
	return Decision{verdict: verdictAllow, reason: reason, updatedInput: input}
}

// ParseDecision reads the "deny" or "allow" a rule answers in; anything else leaves the call to the CLI.
func ParseDecision(verdict, reason string) Decision {
	switch verdict {
	case verdictDeny:
		return Deny(reason)
	case verdictAllow:
		return Allow(reason)
	}
	return Decision{}
}

// IsZero says that the call is left to the CLI.
func (d Decision) IsZero() bool { return d.verdict == "" }

// DecisionVisitor takes a Decision apart where it is put on the wire.
type DecisionVisitor interface {
	VisitDeny(reason string)
	// VisitAllow has no updatedInput when the call is approved as it is.
	VisitAllow(reason string, updatedInput json.RawMessage)
}

// Accept tells v the decision, and nothing when the call is left to the CLI.
func (d Decision) Accept(v DecisionVisitor) {
	switch d.verdict {
	case verdictDeny:
		v.VisitDeny(d.reason)
	case verdictAllow:
		v.VisitAllow(d.reason, d.updatedInput)
	}
}

const verdictAllowForSession = "allow for the session"

// PermissionDecision is what a permission hook answers Claude Code. The zero PermissionDecision leaves the call to the
// terminal's own dialog.
type PermissionDecision struct {
	verdict string
	message string // of a refusal
	tool    string // of an approval for the session
}

// DenyPermission refuses the call, with the message the model is given.
func DenyPermission(message string) PermissionDecision {
	return PermissionDecision{verdict: verdictDeny, message: message}
}

// AllowPermission approves this one call as it is.
func AllowPermission() PermissionDecision { return PermissionDecision{verdict: verdictAllow} }

// AllowPermissionForSession approves the call, and has Claude Code ask no more about tool in this session.
func AllowPermissionForSession(tool string) PermissionDecision {
	return PermissionDecision{verdict: verdictAllowForSession, tool: tool}
}

// PermissionVisitor takes a PermissionDecision apart where it is put on the wire.
type PermissionVisitor interface {
	VisitDeny(message string)
	VisitAllow()
	VisitAllowForSession(tool string)
}

// Accept tells v the decision, and nothing when the call is left to the terminal.
func (d PermissionDecision) Accept(v PermissionVisitor) {
	switch d.verdict {
	case verdictDeny:
		v.VisitDeny(d.message)
	case verdictAllow:
		v.VisitAllow()
	case verdictAllowForSession:
		v.VisitAllowForSession(d.tool)
	}
}
