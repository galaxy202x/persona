package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Guest conversations (docs/assistant/assistant.md ("Guest conversations"), #5195): a conversation an extension opens to answer someone else
// for the user (the Feishu extension's auto replies) with POST /api/v1/assistant/conversations guest.tools. It runs in
// its own directory (guestDir: no CLAUDE.md, memory or skills of the assistant's), on the node with no built-in tools
// and only Persona's MCP server (node/assistant_guest.go), and here it is listed and may call only the connector tools
// it was given: none of the assistant's own (agents, mail, the knowledge base, conversations…), the phone's, Cua's or
// ego's. It gets no live snapshot either. Which conversations are guests, with their tools, is kept in the resident
// meeting-session service's guest book (settings key assistant.guests); a node's call it cannot tell about (the store
// unreadable) is refused. A group guest (bot_group, bot_guest.go) is a third kind the hub starts itself: one per chat
// and thread, listing the reply tool and the connector tools the owner named.

const guestsKey = "assistant.guests"

// guestDir is where guest conversations run, next to the assistant's directory, spelled as assistantRel is.
var guestDir = compat.StateDir + "/guest"

// maxGuestTools bounds guest.tools.
const maxGuestTools = 8

// GuestSpec is a guest conversation's guest: the connector tools it may use.
type GuestSpec struct {
	Tools []string `json:"tools"`
}

// The historical guest kind literals. They are the frozen meetingsessionwire.GuestKind values and stay named here so
// the root's callers and tests read the domain words; the resident service owns the closed vocabulary.
const (
	// guestKindBotHandoff is a proxy reply's guest (bot_handoff.go): one hub-owned tool, kept for guestKeep like any guest.
	guestKindBotHandoff = string(meetingsessionwire.GuestKindBotHandoff)
	// guestKindBotGroup is a non-owner's @bot the group access policy let through (bot_guest.go): the reply tool plus the
	// read-only connector tools the owner listed, kept for guestKeep like any guest.
	guestKindBotGroup = string(meetingsessionwire.GuestKindBotGroup)
)

// newGuestSessionID is the id the manager registers before asking the node to start. Claude Code lists the
// conversation's tools while it starts, which can be before assistant.send answers, so a node-generated id would leave
// its first list empty.
func newGuestSessionID() string {
	id := randomHex(16)
	return fmt.Sprintf("%s-%s-%s-%s-%s", id[:8], id[8:12], id[12:16], id[16:20], id[20:])
}

func (s *Service) guestBook() meetingbook.Port {
	return meetingbook.NewPort(s.meetingSession, s.defaultRoomTools)
}

// defaultRoomTools is the tool list a new meeting room starts with: the recording module's meeting tools plus the
// host's extra work tools; none of the meeting tools when the module is absent. The meetingbook.Port callback uses the
// same expression so the module's room registration and the root's stay equivalent.
func (s *Service) defaultRoomTools() []string {
	return append(s.meetingRoomToolNames(), meetingtools.WorkToolNames()...)
}

func (s *Service) guestSet(ctx context.Context, machine, id string, tools []string) error {
	return s.guestBook().GuestSet(ctx, machine, id, tools)
}
func (s *Service) guestSetRoom(ctx context.Context, machine, id, recording string, tools ...string) error {
	return s.guestBook().GuestSetRoom(ctx, machine, id, recording, tools...)
}
func (s *Service) guestSetHandoff(ctx context.Context, machine, id, handoff string, tools []string) error {
	return s.guestBook().GuestSetHandoff(ctx, machine, id, handoff, tools)
}
func (s *Service) guestSetGroup(ctx context.Context, machine, id, group string, tools []string) error {
	return s.guestBook().GuestSetGroup(ctx, machine, id, group, tools)
}
func (s *Service) guestAdoptRuntime(ctx context.Context, machine, placeholderID, runtimeID string) error {
	return s.guestBook().GuestAdoptRuntime(ctx, machine, placeholderID, runtimeID)
}
func (s *Service) guestEffectiveSession(ctx context.Context, machine, session string) string {
	return s.guestBook().EffectiveGuestSession(ctx, machine, session)
}
func (s *Service) guestDrop(ctx context.Context, id string) error {
	return s.guestBook().GuestDrop(ctx, id)
}
func (s *Service) roomOf(ctx context.Context, machine, session string) (string, bool, error) {
	return s.guestBook().RoomOf(ctx, machine, session)
}
func (s *Service) isRoom(session string) bool { return s.guestBook().IsRoom(session) }
func (s *Service) guestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return s.guestBook().GuestOf(ctx, machine, session)
}
func (s *Service) guestKindOf(ctx context.Context, machine, session string) (string, bool) {
	kind, ok := s.guestBook().GuestKindOf(ctx, machine, session)
	return string(kind), ok
}

// isGuest is guestOf's answer alone, for what the node enforces for a guest by itself (no snapshot, the launcher and
// model it started on): a conversation that cannot be told about counts as an ordinary one, so the user's own
// conversations keep their snapshot and picks while the store is unreadable. Tools are refused instead
// (sessionMCPTools, guestRefuses).
func (s *Service) isGuest(ctx context.Context, machine, session string) bool {
	_, guest, err := s.guestOf(ctx, machine, session)
	if err != nil {
		s.logf("assistant: %v", err)
	}
	return guest
}

// checkGuest validates guest.tools: one to maxGuestTools names, each a connector's tool (an extension's), none of the
// assistant's own, the phone's, Cua's or ego's.
func (s *Service) checkGuest(ctx context.Context, g *GuestSpec) error {
	if g == nil {
		return nil
	}
	return meetingbook.ValidateGuestTools(g.Tools, maxGuestTools, func(name string) bool {
		return s.ext != nil && s.ext.ConnectorTool(name) && !s.isOwnTool(ctx, name)
	})
}

func (s *Service) visitorOfNonGuest(ctx context.Context, machine, id string) string {
	if s.isGuest(ctx, machine, id) {
		return ""
	}
	return s.visitor(ctx, machine, id)
}
func (s *Service) isConfirmedVisitor(ctx context.Context, machine, id string) bool {
	root := s.visitorOfNonGuest(ctx, machine, id)
	return root != "" && root != requestrole.UnsureVisitor
}

func (s *Service) nodeSupportsVisitor(machine string) bool {
	nodes, ok := s.logicalHistory().PhysicalDevices().(nodeAnnouncer)
	return !ok || !s.devs.Has(machine) || nodes.NodeAnnounced(machine, nodeproto.VisitorIsolation)
}

// guestPrepare makes a guest conversation's directory on machine and says where it is. A node that does not know
// guest conversations refuses: nothing starts there. workspace marks a scoped research guest that has read tools.
func (s *Service) guestPrepare(ctx context.Context, machine string, workspace bool) (string, error) {
	hello := s.hello(ctx)
	md := prompts.RenderAssistantGuestClaudeMD(prompts.AssistantGuestClaudeMD{Owner: strings.TrimSpace(hello.Owner), Assistant: hello.AssistantName, Language: answerLanguage(hello.Locale), Workspace: workspace})
	var prep struct {
		Cwd string `json:"cwd"`
	}
	if err := s.call(ctx, machine, DeviceAssistantGuestPrepare, map[string]any{"dir": guestDir, "claude_md": md}, &prep); err != nil {
		if strings.Contains(err.Error(), "unknown method") {
			return "", badRequest(i18n.Err("assistant-start.guest_node_too_old"), s.lang(ctx))
		}
		return "", err
	}
	if prep.Cwd == "" {
		return "", errors.New("the node prepared no guest directory")
	}
	return prep.Cwd, nil
}

func (s *Service) handoffOf(ctx context.Context, machine, session string) (string, bool, error) {
	return s.guestBook().GuestTargetOf(ctx, machine, session, meetingsessionwire.GuestKindBotHandoff)
}

func (s *Service) groupGuestOf(ctx context.Context, machine, session string) (string, bool, error) {
	return s.guestBook().GuestTargetOf(ctx, machine, session, meetingsessionwire.GuestKindBotGroup)
}

// Who else hears or holds a conversation, whoever opened it: a guest, one that writes to other people, or a visitor's
// tree. The visitors' channel tells its part through visitorGuest and visitorKept (larkx_dm.go).

// outwardReader says whether conversation session on machine writes to other people (the Inbox's AI twin, Lark /agent,
// one an extension opened) or is a private-DM visitor's, so reads no private part of a person's profile whatever the tool
// (kb.PrivateProfileLine; docs/assistant/knowledge.md "Who reads the private parts"), nor does one whose origin cannot be
// told (unreadable; not noted yet while a start on its machine is under way). A call naming no conversation is not one.
func (s *Service) outwardReader(ctx context.Context, machine, session string) bool {
	if session == "" {
		return false
	}
	if _, pending := s.pendingPageRoutineStartBound(machine, session); pending && s.visitor(ctx, machine, session) == "" {
		// The hub created this exact page-routine start. Its origin is task-internal even before originSet can record it.
		return false
	}
	o, known := s.originOf(ctx, session)
	return !known || outwardOrigin(o) || o == nil && s.startingAssistants.OutwardPendingForContext(ctx, s.canonical(machine), session) || s.visitor(ctx, machine, session) != ""
}

// visitor is whose visitor's tree conversation or Agent session is, as its own record (a guest; convOrigin.DM, or its
// task's for a run; what the visitors' channel keeps) or what it came from says (requestrole.VisitorTree);
// requestrole.UnsureVisitor: it cannot be told.
func (s *Service) visitor(ctx context.Context, machine, session string) string {
	return requestrole.VisitorTree(ctx, machine, session, func(m, id string) (root string, unknown bool, from [][2]string) {
		o, known := s.originOf(ctx, id)
		m = s.canonical(cmp.Or(m, cmp.Or(o, &convOrigin{}).MachineID)) // a to-do's origin: a conversation, on its own machine
		guest, err := s.visitorGuest(ctx, m, id)
		if root = cmp.Or(o, &convOrigin{}).DM; guest {
			root = id
		} else if o != nil && o.Origin == OriginTask && root == "" { // a run whose own record lost it: its task's (told once the schedule reads)
			t, _ := s.schedule().ScheduledTask(ctx, o.Ref)
			root, err = t.DMVisitor, cmp.Or(err, s.schedule().ScheduleReadable(ctx))
		}
		if unknown = !known || err != nil; o != nil && (o.Origin == OriginSpawned || o.Origin == OriginAside) { // a side chat: its source's
			from = append(from, [2]string{s.canonical(o.MachineID), o.Ref})
		} else if o == nil { // an Agent: what started it, and the one its computer draws it under (a side chat's, #19005)
			row, _ := s.nodeSession(m, id)
			from = append(from, requestrole.CameFrom(m, row)...) // also the conversation it carries on (an engine switch)
			for _, r := range s.custodyRows(ctx, m, id) {
				from = append(from, [2]string{s.canonical(r.ParentMachine), r.ParentSession})
			}
			if s.ensureTodosLoaded(ctx) != nil {
				unknown = true
			} else if t, ok := s.loadedTaskOf(m, id); ok {
				from = append(from, [2]string{"", t.Origin})
			}
		}
		return root, unknown, from
	}, s.visitorKept)
}

// withVisitorOrigin restores a plan's caller when placement or approval runs
// after the originating tool call. A live caller's tree still takes precedence.
func (s *Service) withVisitorOrigin(ctx context.Context, origin string) context.Context {
	if requestrole.Visitor(ctx) != "" || origin == "" {
		return ctx
	}
	return requestrole.WithVisitor(ctx, s.visitor(ctx, "", origin))
}

// visitorTodo is whose visitor's tree what a call hands an Agent for to-do id is: the call's, or the to-do's origin's.
func (s *Service) visitorTodo(ctx context.Context, id any) string {
	name, _ := id.(string)
	t, _ := s.todoNow(name)
	return cmp.Or(requestrole.Visitor(ctx), s.visitor(ctx, "", t.Origin))
}

// outwardOrigin says whether o is the origin of a conversation that writes to other people: the Inbox's, Lark /agent's,
// an extension's or a meeting's (a channel's is the user's own private chat), or one an extension opened.
func outwardOrigin(o *convOrigin) bool {
	return o != nil && (slices.Contains([]string{OriginInbox, OriginLarkAgent, OriginExtension, OriginMeeting}, o.Origin) || o.Ext != "")
}

// notOwnerSession says whether conversation session is not the owner's, so neither is what it opens or schedules
// (requestrole.NotOwner): one that writes to other people (outwardOrigin, or the call's mark: also one whose start has
// not noted its origin yet), one noted someone else's (convOrigin.Visitor; a routine's run not noted yet is its task's)
// or a visitor's. known is false while that cannot be told (requestrole.UnsureVisitor); the hub's own call is the owner's.
func (s *Service) notOwnerSession(ctx context.Context, machine, session string) (notOwner, known bool) {
	o, known := s.originOf(ctx, session)
	if visitor, starting := s.pageRoutine().StartingVisitor(ctx, machine, session); starting && o == nil {
		o = &convOrigin{Origin: OriginTask, Visitor: visitor}
	}
	return o != nil && o.Visitor || isOutwardReader(ctx) || outwardOrigin(o) || s.visitor(ctx, machine, session) != "", (known || session == "") && s.visitor(ctx, machine, session) != requestrole.UnsureVisitor
}

// withOutwardReader marks the context of a tool call from such a conversation (Tool); isOutwardReader reads the mark.
var withOutwardReader, isOutwardReader = requestrole.WithOutward, requestrole.Outward

// outwardText is text as a tool gives it to the conversation: without the private parts of profiles when outward.
func outwardText(outward bool, text string) string {
	if !outward {
		return text
	}
	return kb.WithoutPrivateProfile(text)
}
