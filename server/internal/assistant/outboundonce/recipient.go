package outboundonce

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Desktop clients can expose a writable chat even when the owner opened it independently.
// Older node rows may have the thread source but no surface.
func IndependentDesktop(row proto.Session) bool {
	if row.StartedByPersona || row.Assistant || row.IsSubagent {
		return false
	}
	return row.AgentSurface == transcript.SurfaceDesktop || row.SourceKind == proto.SourceClaudeDesktop ||
		row.AgentSurface == "" && (row.SourceKind == "codex_app_server" || row.SourceKind == "codex_history" && !StoppedAgent(row))
}

// The resolved address alone cannot identify a desktop chat after a thread switch.
func SameTarget(before, after proto.Session) bool {
	return before.SessionID == after.SessionID && before.Manager == after.Manager &&
		before.SourceInstanceID == after.SourceInstanceID && before.SourceThreadID == after.SourceThreadID &&
		IndependentDesktop(before) == IndependentDesktop(after)
}

// StoppedAgent identifies a stopped, read-only agent that needs an explicit resume.
func StoppedAgent(c proto.Session) bool {
	if c.SourceKind == "codex_history" {
		return c.Capabilities != nil && !c.Capabilities.Send && c.Capabilities.Read && c.Capabilities.Terminal && !c.IsSubagent
	}
	if c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted {
		return false
	}
	if c.SourceKind == "" {
		return c.Capabilities == nil || !c.Capabilities.Send
	}
	return false
}

// SessionLookup resolves the exact session row, falling back to an archive-only snapshot only for archived resumes.
type SessionLookup struct {
	exact     func(context.Context, string, string) (proto.Session, bool)
	fleet     bool
	decorated func(string, string) (proto.Session, bool)
	list      func(context.Context, string) ([]proto.Session, error)
}

func NewSessionLookup(exact func(context.Context, string, string) (proto.Session, bool), fleet bool, decorated func(string, string) (proto.Session, bool), list func(context.Context, string) ([]proto.Session, error)) SessionLookup {
	return SessionLookup{exact, fleet, decorated, list}
}

func (l SessionLookup) find(ctx context.Context, machine, id string, allowArchived bool) (proto.Session, bool) {
	if l.exact != nil {
		if row, ok := l.exact(ctx, machine, id); ok {
			return row, true
		}
	}
	if !allowArchived {
		return proto.Session{}, false
	}
	if l.fleet && l.decorated != nil {
		if row, ok := l.decorated(machine, id); ok && row.Archived && !row.IsDeleted() {
			return row, true
		}
		return proto.Session{}, false
	}
	if l.list == nil {
		return proto.Session{}, false
	}
	rows, err := l.list(ctx, machine)
	if err != nil {
		return proto.Session{}, false
	}
	for _, row := range rows {
		if row.SessionID == id && row.Archived && !row.IsDeleted() {
			return row, true
		}
	}
	return proto.Session{}, false
}

// Recipient pins an explicit task to the chat and open assignment observed before asking.
type Recipient struct {
	machine       string
	row           proto.Session
	todoID        string
	allowArchived bool
	lookup        SessionLookup
}

// Bind uses the exact session lookup, never the caller's description of the target.
func Bind(ctx context.Context, dev assistantwire.Device, listed proto.Session, todoID string, allowArchived bool, lookup SessionLookup) (*Recipient, error) {
	live, ok := lookup.find(ctx, dev.ID, listed.SessionID, allowArchived)
	if !ok {
		return nil, errRecipient
	}
	archivedResume := allowArchived && (listed.Archived || live.Archived) && StoppedAgent(listed) && StoppedAgent(live)
	r := &Recipient{dev.ID, live, todoID, archivedResume, lookup}
	return r, r.validate(dev, listed, live)
}

var errRecipient = errors.New("the task recipient changed or became unavailable; nothing was sent")

func (r *Recipient) validate(dev assistantwire.Device, listed, live proto.Session) error {
	if dev.ID != r.machine || !SameTarget(r.row, listed) || !SameTarget(r.row, live) {
		return errRecipient
	}
	if !IndependentDesktop(r.row) {
		return nil
	}
	available := func(row proto.Session) bool {
		if row.Archived && !r.allowArchived || row.IsDeleted() || row.HiddenByDirectory() || row.MachineID != "" && row.MachineID != r.machine ||
			spacework.RunSpace(row) != spacework.RunSpace(r.row) || StoppedAgent(row) != StoppedAgent(r.row) {
			return false
		}
		return StoppedAgent(row) || row.Status != proto.StatusOffline && row.Capabilities != nil && row.Capabilities.Send
	}
	if !dev.Reachable && !dev.Online || !available(listed) || !available(live) {
		return errRecipient
	}
	return nil
}

// Check revalidates the chat before adoption and again after preparing the actual send.
func (r *Recipient) Check(ctx context.Context, dev assistantwire.Device, listed proto.Session) error {
	if r == nil {
		return nil
	}
	live, ok := r.lookup.find(ctx, r.machine, r.row.SessionID, r.allowArchived)
	if !ok {
		return errRecipient
	}
	return r.validate(dev, listed, live)
}

// CheckTask is called on the same open-task lookup used to decide whether to adopt.
func (r *Recipient) CheckTask(current string) error {
	if r == nil {
		return nil
	}
	return r.CheckAssignment(current, r.todoID)
}

// CheckAssignment also protects a newly created task between adoption and delivery.
func (r *Recipient) CheckAssignment(current, expected string) error {
	if IndependentDesktop(r.row) && current != expected {
		return errors.New("the desktop chat's assignment changed; nothing was sent")
	}
	return nil
}

// Desktop returns a forced confirmation only for a new assignment.
func (r *Recipient) Desktop(name, effort, resumeNote, words, summary string) (*proto.Session, string) {
	if r.todoID != "" || !IndependentDesktop(r.row) {
		return nil, summary
	}
	label := cmp.Or(textfmt.Clip(textfmt.OneLine(r.row.Title), 100), r.row.SessionID) + " · " + cmp.Or(name, r.machine)
	if effort != "" {
		label += fmt.Sprintf(" [effort: %s]", effort)
	}
	if resumeNote != "" {
		label = resumeNote + "\n\n" + label
	}
	return &r.row, label + "\n\n" + words
}

// Proposal uses the same target, summary and input to identify a decision and display it.
type Proposal struct {
	self, tool, text, summary string
	input                     json.RawMessage
	desktop                   *proto.Session
}

func NewProposal(self, tool, text, summary string, input json.RawMessage, desktop *proto.Session) Proposal {
	return Proposal{self, tool, text, summary, input, desktop}
}

func (p Proposal) Key(space, machine, session string) string {
	scope := []string{space, string(p.input), machine, session}
	if row := p.desktop; row != nil {
		scope = append(scope, row.Manager, row.SourceInstanceID, row.SourceThreadID)
	}
	return Key(p.self, p.tool, p.text, p.summary, scope...)
}

// ConfirmProposal scopes new desktop agent_send approvals to one assignment attempt so closing the task
// cannot allow an identical later assignment to bypass a fresh owner decision.
func (o *Once) ConfirmProposal(ctx context.Context, p Proposal, space, machine, session string, ask func() (bool, string, error)) (bool, string, error) {
	key := p.Key(space, machine, session)
	if p.desktop != nil && p.tool == "agent_send" {
		return o.ConfirmOnce(ctx, key, ask)
	}
	return o.Confirm(ctx, key, ask)
}

// Permission combines the desktop decision and any mandatory privacy warning on a single owner card.
func (p Proposal) Permission(id, home string, l i18n.Lang, warning string, alwaysConfirm bool) proto.Interaction {
	now := time.Now().UTC()
	ix := proto.Interaction{ID: id, MachineID: home, SessionID: p.self, Kind: proto.IxPermission, ToolName: p.tool,
		Summary: warning, ToolInput: p.input, SessionTitle: "Persona",
		OwnerProposal: true, Reason: "only_owner_knows: authorize sensitive information across this data boundary",
		CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute)}
	if p.desktop != nil {
		// Keep the privacy warning for a space that confirms every outbound hand-off.
		details := p.summary
		if alwaysConfirm {
			details = ix.Summary
		}
		ix.Summary = i18n.T(l, "assistant-health.desktop_assignment", i18n.Args{"what": details})
		ix.Reason = "only_owner_knows: choose whether to send a new task to this existing desktop chat"
	}
	return ix
}
