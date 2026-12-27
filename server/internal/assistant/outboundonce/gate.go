package outboundonce

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistant/sceneuse"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// What leaves a conversation (docs/assistant/health.md "Outbound", #3194, "Using information by scene", #13246): the
// user may share their health with anyone they like (a doctor, a coach, family), so nothing is refused for being
// sensitive. What must not happen is it leaving without them knowing: a push or a channel says only that there is
// news, and a hand-off is confirmed on the phone each time. A text on its way out is judged by its own categories
// and its track's default categories, never by what its conversation said before; a track sensitive by default (the
// health space) asks no model and keeps every switch on.

// Gate decides whether something may leave a conversation, and asks the owner once when it must. It keeps the hand-offs
// in flight and the allowed ones; everything else it asks its collaborators each time.
type Gate struct {
	sessions Sessions
	readers  Readers
	spaces   Spaces
	tasks    Tasks
	custody  Custody
	owner    Owner
	tables   sceneuse.Tables

	once Once
}

// New is the gate on its collaborators; tables read the tracks' own rules.
func New(sessions Sessions, readers Readers, spaces Spaces, tasks Tasks, custody Custody, owner Owner, tables sceneuse.Tables) *Gate {
	return &Gate{sessions: sessions, readers: readers, spaces: spaces, tasks: tasks, custody: custody, owner: owner, tables: tables}
}

// WorkspaceSend says whether an agent_send from self to an Agent stays inside the owner's own workspace, so it goes
// without asking. A desktop chat the owner opened is not part of it.
func (g *Gate) WorkspaceSend(ctx context.Context, machine, self, targetMachine, session string) bool {
	row, ok := g.workspaceAgent(ctx, machine, self, targetMachine, session)
	return ok && !IndependentDesktop(row)
}

// OwnFollowUp says whether self writes to an Agent it follows up: WorkspaceSend's conditions, and the Agent's open task
// is self's. It relies on the task and the live rows, not on the proposed message or a caller's copy of the Agent.
func (g *Gate) OwnFollowUp(ctx context.Context, machine, self, targetMachine, session string) bool {
	row, ok := g.workspaceAgent(ctx, machine, self, targetMachine, session)
	if !ok {
		return false
	}
	target := g.sessions.Canonical(targetMachine)
	follows, open := g.tasks.Follows(self, target, row.SessionID)
	if !open && targetMachine != target {
		follows, open = g.tasks.Follows(self, targetMachine, row.SessionID)
	}
	return open && follows
}

// SpaceAllowed says whether a verified caller in callerSpace may hand work to targetSpace without asking: its own space
// or the main one, when neither keeps its work.
func (g *Gate) SpaceAllowed(ctx context.Context, callerSpace, targetSpace string) bool {
	target, caller := g.spaces.Policy(ctx, targetSpace), g.spaces.Policy(ctx, callerSpace)
	return !target.BlocksTaskTransfer(true) && (targetSpace == callerSpace || targetSpace == "" && !caller.DeniesMainRead())
}

// Plan is the verdict on a task plan of conversation self with words: whether its tasks wait for the owner's
// confirmation, whether its space redacts it, that space, and what the words carry.
func (g *Gate) Plan(ctx context.Context, machine, self, words string, targets []PlanTarget) (confirm, redact bool, space string, info sceneuse.InfoUse) {
	space, known := g.spaces.SelfSpace(ctx, self)
	boundary := privacy.BoundaryOutside()
	if home, ok := g.taskCaller(ctx, machine, self, space, known); ok && g.ownTargets(ctx, home, space, targets) {
		boundary = privacy.BoundaryInside()
	}
	verdict, info := g.decide(ctx, words, self, space, boundary)
	return verdict.RequiresOwnerConfirmation(), g.tables.PolicyOf(info).Redacts(), space, info
}

// decide judges words leaving a conversation of space across boundary with privacy.Decide, from the space's default
// categories and the words' own. A registered space that does not confirm by default, handing on inside the boundary,
// is always allowed, and then the tagging model is not asked.
func (g *Gate) decide(ctx context.Context, words, conversation, space string, boundary privacy.Boundary) (privacy.Verdict, sceneuse.InfoUse) {
	floor, registered := g.spaces.Floor(ctx, space)
	defaults := confirmation(g.spaces.Policy(ctx, space))
	if registered && defaults == privacy.ConfirmNone() && boundary == privacy.BoundaryInside() {
		info := sceneuse.InfoUse{Categories: floor, Known: true, SourceTrack: space, Rules: g.spaces.Rules(ctx, space)}
		return privacy.Decide(privacy.NewText(privacy.TagTagged(), privacy.ConfirmNone()),
			privacy.NewSource(privacy.TrackRegistered(), privacy.ConfirmNone()), boundary), info
	}
	info, tag := g.spaces.Exit(ctx, words, conversation, space)
	track := privacy.TrackUnknown()
	if info.Known {
		track = privacy.TrackRegistered()
	}
	return privacy.Decide(privacy.NewText(tag, confirmation(g.tables.PolicyOf(info))), privacy.NewSource(track, defaults), boundary), info
}

func confirmation(p sceneuse.TrackPolicy) privacy.Confirm {
	if p.ConfirmsOutbound() {
		return privacy.ConfirmRequired()
	}
	return privacy.ConfirmNone()
}

// handoff is one thing on its way out of conversation self.
type handoff struct {
	machine, self                string
	targetMachine, targetSession string
	newDescendant                bool
	tool                         string
	input                        json.RawMessage
}

// screen decides h with words from space: allowed at once, or what the card says it carries.
func (g *Gate) screen(ctx context.Context, h handoff, words, space string, known bool) (allowed bool, info sceneuse.InfoUse) {
	boundary := privacy.BoundaryOutside()
	if g.inside(ctx, h, space, known) {
		boundary = privacy.BoundaryInside()
	}
	verdict, info := g.decide(ctx, words, h.self, space, boundary)
	// A caller whose space is not known may not report to the main conversation unseen, whatever its words carry.
	if !known && h.tool == "conversation_send" && h.targetSession != "" {
		if main, _, _ := g.sessions.Homes(ctx); main == h.targetSession {
			return false, info
		}
	}
	return verdict.Allows(), info
}

// Confirm asks the phone before conversation self hands words (said as summary) to somewhere outside its privacy
// boundary: true when allowed, at once when the gate itself allows it. outcome is how the card ended
// (proto.Resolution.Outcome; "" when none was asked): a refusal is the user's decline only when it is
// proto.OutcomeDeclined, and nobody answering otherwise (expired, withdrawn, cleared, answered for the user), which
// the tool must not report as a decline (NotDone).
func (g *Gate) Confirm(ctx context.Context, machine, self, tool, words, summary string, input json.RawMessage) (allowed bool, outcome string, err error) {
	return g.ConfirmTo(ctx, machine, self, "", "", false, tool, words, summary, input)
}

// ConfirmTo is Confirm with a destination: an existing session, or a new custody descendant being started when
// newDescendant is true. Handing work to one's own custody descendant stays inside the boundary; a source space whose
// default categories require confirmation (such as health) still confirms every time.
func (g *Gate) ConfirmTo(ctx context.Context, machine, self, targetMachine, targetSession string, newDescendant bool, tool, words, summary string, input json.RawMessage) (allowed bool, outcome string, err error) {
	return g.ConfirmDesktop(ctx, machine, self, targetMachine, targetSession, newDescendant, nil, tool, words, summary, input)
}

// ConfirmDesktop is ConfirmTo for a destination that may be a desktop chat the owner opened (nil: it is none). A new
// assignment to one needs the owner's decision even for ordinary words, on the same card and with the same checks as
// when privacy also requires it. The source is checked again after the wait: one that moved to another space, or went,
// sends nothing.
func (g *Gate) ConfirmDesktop(ctx context.Context, machine, self, targetMachine, targetSession string, newDescendant bool, desktop *proto.Session, tool, words, summary string, input json.RawMessage) (allowed bool, outcome string, err error) {
	space, known := g.spaces.SelfSpace(ctx, self)
	confirms := g.spaces.Policy(ctx, space).ConfirmsOutbound()
	if ownerConfirmed(ctx) && desktop == nil && known && !confirms {
		return true, "", nil
	}
	readable := NormalizeOutboundText(tool, words, input)
	info := sceneuse.InfoUse{Known: known}
	if desktop == nil {
		h := handoff{machine: machine, self: self, targetMachine: targetMachine, targetSession: targetSession, newDescendant: newDescendant, tool: tool, input: input}
		if allowed, info = g.screen(ctx, h, readable, space, known); allowed {
			return true, "", nil
		}
	}
	home := machine
	if home == "" && self != "" {
		home = g.sessions.HostOf(ctx, self)
	}
	wasPresent := false
	if self != "" && home != "" {
		_, wasPresent = g.sessions.Session(ctx, home, self)
	}
	proposal := NewProposal(self, tool, words, summary, input, desktop)
	return g.once.ConfirmProposal(ctx, proposal, space, targetMachine, targetSession, func() (bool, string, error) {
		l := g.owner.Lang(ctx)
		floor, _ := g.spaces.Floor(ctx, space)
		details := NewCardDetails(tool, g.targetLabel(ctx, targetMachine, targetSession), summary, readable, input, space, known, confirms, slices.Contains(floor, "health"), floor, info.Categories, info.Known)
		reason := ReasonToken(details)
		g.owner.Logf("confirm outbound: tool=%s reason=%s desktop=%t", tool, reason, desktop != nil)
		card := proposal.Permission(g.owner.NewCardID(), home, l, FormatCardSummary(l, details), desktop != nil && (!known || confirms))
		if desktop == nil {
			card.Reason = "only_owner_knows: authorize sensitive information across this data boundary (" + reason + ")"
		}
		if row, ok := g.sessions.Session(ctx, home, self); ok {
			card.Cwd = row.Cwd
		}
		r, err := g.owner.Ask(ctx, card)
		if err != nil {
			return false, "", err
		}
		if !cardpolicy.ValidInternalAnswer(card, r, time.Now()) {
			return false, r.Outcome(), nil
		}
		if self != "" && home != "" {
			if row, present := g.sessions.Session(ctx, home, self); present {
				if spacework.SpaceOf(row) != space {
					return false, proto.OutcomeUnanswered, nil
				}
			} else if wasPresent || known {
				return false, proto.OutcomeUnanswered, nil
			}
		}
		return true, r.Outcome(), nil
	})
}

// targetLabel names a destination by its title and its computer, as they are now.
func (g *Gate) targetLabel(ctx context.Context, machine, session string) string {
	id, title, name := cmp.Or(g.sessions.Canonical(machine), machine), "", ""
	if id != "" && session != "" {
		if row, ok := g.sessions.Session(ctx, id, session); ok {
			title = row.Title
		}
	}
	if id != "" {
		d, _ := g.sessions.Device(ctx, id)
		name = d.Name
	}
	return FormatTargetLabel(title, session, name, machine)
}

// NotDone is what a tool tells the model when a card did not let it go (outcome: how its card ended): declined only
// when the user themselves declined it on a device; otherwise nobody answered it (it expired, was withdrawn or
// cleared, or someone else answered for the user), which is never told as the user declining. nothing says what did not
// happen ("nothing was sent to that agent").
func NotDone(outcome, declined, nothing string) string {
	if outcome == proto.OutcomeDeclined {
		return declined
	}
	return prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{Outcome: outcome, Nothing: nothing})
}

// ownerConfirmedKey marks a tool call carrying words the owner confirmed on the phone just before (an Inbox
// suggestion's instruction): the gate does not ask about them again by what they say.
type ownerConfirmedKey struct{}

// WithOwnerConfirmed is ctx for a tool call whose words the owner just confirmed.
func WithOwnerConfirmed(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerConfirmedKey{}, true)
}

func ownerConfirmed(ctx context.Context) bool {
	ok, _ := ctx.Value(ownerConfirmedKey{}).(bool)
	return ok
}
