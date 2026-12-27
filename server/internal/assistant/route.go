package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Older managers offered to turn new chats into directions. Their stored offers can still be
// read, accepted or dismissed. An ordinary pin never accepts an offer.
const routeOffersKey = "assistant.route_offers"

// routeTimeout is all one routing may take (the proposal's "about 2 s"); tests change it.
var routeTimeout = 2 * time.Second

const (
	// routeMaxTokens: the answer is one small JSON object.
	routeMaxTokens = 400
	// routeOfferKeep: an offer nobody answered in this long is dropped.
	routeOfferKeep = 7 * 24 * time.Hour
	// leadersMost is the hard limit on leaders, the same for every way one is made (setLeaders, the owner's taps).
	leadersMost = 100
)

// routeLeader is a current leader as the model and the rules see it.
type routeLeader struct{ ID, Title, Project string }

// routeOffer is a direction offered for a New chat, waiting for the owner's Start direction or Just a quick chat.
type routeOffer struct {
	MachineID string `json:"machine_id"`
	// Title: the direction's suggested name.
	Title string `json:"title"`
	// Project: the slug of the existing knowledge-base project the sentence names; NewProject: else the name of the
	// project Start direction makes ("" both: none).
	Project    string `json:"project,omitempty"`
	NewProject string `json:"new_project,omitempty"`
	// Closest is the existing leader suggested by the manager that made the offer.
	Closest string    `json:"closest,omitempty"`
	At      time.Time `json:"at"`
}

func (o *routeOffer) current() bool {
	return o != nil && time.Since(o.At) <= routeOfferKeep
}

type routeBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*routeOffer // by conversation id
	// ask is the model call (nil: assistant.route's model); tests set it.
	ask func(ctx context.Context, system, input string, out any) error
}

// askRouteModel asks the model (or the test's stand-in).
func (s *Service) askRouteModel(ctx context.Context, system, input string, out any) error {
	if ask := s.offers.ask; ask != nil {
		return ask(ctx, system, input, out)
	}
	return s.models().PurposeModel("assistant.route").JSONMax(ctx, system, input, routeMaxTokens, out)
}

// routeLeaders lists the conversation-backed directions a new Agent can be assigned to.
func (s *Service) routeLeaders(ctx context.Context) []routeLeader {
	cfg := s.settings(ctx)
	titles, _ := s.conversationTitles()
	var out []routeLeader
	for _, id := range cfg.Leaders {
		if id == "" || id == cfg.Main {
			continue
		}
		d, _, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			return nil
		}
		if d.Outside == nil {
			out = append(out, routeLeader{ID: id, Title: titles[id].title, Project: d.Project})
		}
	}
	return out
}

// ---- the offers ----

func (s *Service) routeOffersLocked(ctx context.Context) bool {
	b := &s.offers
	if b.loaded {
		return true
	}
	m := map[string]*routeOffer{}
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, routeOffersKey, &m); err != nil {
			s.logf("load route offers: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]*routeOffer{}
	}
	b.m, b.loaded = m, true
	return true
}

func (s *Service) saveRouteOffersLocked(ctx context.Context) {
	for id, o := range s.offers.m {
		if !o.current() {
			delete(s.offers.m, id)
		}
	}
	st := s.store()
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(ctx, routeOffersKey, s.offers.m); err != nil {
		s.logf("save route offers: %v", err)
	}
}

// takeRouteOffer removes conversation id's offer and returns it (nil: none). told: the apps hear it is gone.
func (s *Service) takeRouteOffer(ctx context.Context, id string) (*routeOffer, error) {
	b := &s.offers
	b.mu.Lock()
	if !s.routeOffersLocked(ctx) {
		b.mu.Unlock()
		return nil, errors.New("the direction offers could not be read")
	}
	o := b.m[id]
	if !o.current() {
		b.mu.Unlock()
		return nil, nil
	}
	delete(b.m, id)
	s.saveRouteOffersLocked(ctx)
	b.mu.Unlock()
	s.event(context.WithoutCancel(ctx), map[string]any{"type": "direction_offer", "conversation": id, "offer": nil})
	return o, nil
}

// ---- the owner's taps ----

// makeDirection makes assistant conversation id a leader as the owner chose: filed under project (a slug of an existing
// knowledge-base project), or a new project named newProject, or none; title, when given, names it unless the owner
// named it already. The record says by "user"; leader.changed follows (directionsSync).
func (s *Service) makeDirection(ctx context.Context, id, project, newProject, title string) (*leaderView, error) {
	if err := s.repairDirectionLeaders(ctx); err != nil {
		return nil, err
	}
	cfg := s.settings(ctx)
	if id == cfg.Main {
		return nil, errors.New("the main conversation supervises already: a direction is a side conversation")
	}
	if id == cfg.BackgroundSupervisor {
		return nil, errors.New("the background supervisor is built in: a direction is another side conversation")
	}
	if err := checkNotRouterRole(ctx, s, id, "a direction leader"); err != nil {
		return nil, err
	}
	c, machine, ok := s.leaderCandidateSession(ctx, cfg, id)
	if !ok {
		return nil, fmt.Errorf("%s is not a Persona conversation on any computer of this assistant", id)
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	if project != "" { // checked before anything changes
		slug, err := s.todoProject(ctx, project)
		if err != nil {
			return nil, err
		}
		project = slug
	}
	// The leaders first (the limit is checked again there, against a tap at the same moment): what follows only adds to
	// a direction that exists.
	added := false
	if _, err := s.updateProfile(context.WithoutCancel(ctx), func(v *Settings, write settings.ProfileEdit) error {
		if id == v.Main || id == v.BackgroundSupervisor || isRouterSessionRestricted(ctx, s, id) {
			return convpins.ErrRole
		}
		var err error
		added, err = convpins.Promote(ctx, write, &v.PinnedConversations, &v.Leaders, id, machine, leadersMost, s.sameMachine)
		if err == nil && convpins.DropPlacement(&v.AgentConversations, id) {
			added = true
		}
		return err
	}, profileEditOptions{changed: &added}); err != nil {
		return nil, err
	}
	if added {
		s.settingsChanged(ctx)
	}
	if project == "" && newProject != "" {
		if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
			slug, err := e.Apply(kb.KindProject, newProject, kb.Update{Name: newProject, Kind: "long"})
			if err != nil {
				s.logf("direction %s: project %q: %v (filed under none)", short(id), newProject, err)
			} else {
				project = slug
			}
		}
	}
	var previouslyEndedAt time.Time
	now := time.Now().UTC()
	b := &s.directions
	b.mu.Lock()
	if !s.directionsLocked(ctx) {
		b.mu.Unlock()
		return nil, errors.New("the directions could not be read")
	}
	d := b.m[id]
	if d == nil {
		d = &direction{MachineID: machine, At: now}
		b.m[id] = d
	} else {
		if d.Outside == nil && d.MachineID == "" && machine != "" {
			d.MachineID = machine
		}
		previouslyEndedAt = convpins.ReopenDirectionFence(&d.EndedAt, &d.LastEndedAt, &d.At, now, true)
	}
	d.By, d.ConversationOnly = directionByUser, false
	if project != "" {
		d.Project = project
	}
	if t := clip(oneLine(title), directionNameMost); t != "" && d.Name == "" { // the name the owner accepted or gave (#3679)
		d.Name, d.NameBy = t, directionByUser
	}
	s.saveDirectionsLocked(ctx)
	view := leaderView{By: d.By, At: d.At}
	view.ID, view.Project = id, d.Project
	b.mu.Unlock()
	if added {
		convpins.ClaimPromotedDirectionTodos(context.WithoutCancel(ctx), id, short(id), previouslyEndedAt, time.Time{}, false, s.directionTodoOps())
	}
	s.directionTreeSoon()
	if title = strings.TrimSpace(title); title != "" {
		if by, _ := s.titleOf(id); by != titleByUser {
			s.titleSet(c.MachineID, id, title, titleByAssistant)
		}
	}
	if titles, ok := s.conversationTitles(); ok {
		view.Title = titles[id].title
	}
	if d := s.directionOf(id); d != nil {
		pn, pok := s.projectNames(ctx, d.Project)
		view.Name = nameOf(d, view.Title, pn, pok)
	}
	_, _ = s.takeRouteOffer(ctx, id)
	s.directionsSoon()
	return &view, nil
}

// endDirection takes leader id out of assistant.leaders: its record is ended
// (directionsSync), its open tasks go to the main conversation's supervision as a transfer moves them
// (handBackDirectionTasks), nothing is closed or deleted. Making it a direction again does not take them back. One that is no
// leader is a no-op.
func (s *Service) endDirection(ctx context.Context, id string) (bool, error) {
	defer s.moduleRuntime.CommitWrite()() // fence the seat-ending CAS against ownership record commits
	var ended bool
	if _, err := s.updateSettingsSaveChecked(ctx, func(v *Settings) error {
		ended = convpins.End(&v.Leaders, id)
		return nil
	}, profileEditOptions{changed: &ended}); err != nil {
		return false, err
	}
	if ended {
		s.afterDirectionEnd(context.WithoutCancel(ctx), id)
	}
	return ended, nil
}

func (s *Service) afterDirectionEnd(ctx context.Context, id string) {
	s.finishEndedDirection(ctx, id)
	s.settingsChanged(ctx)
	s.directionsSoon()
}

func (s *Service) finishEndedDirection(ctx context.Context, id string) {
	if s.isLeader(ctx, id) {
		return
	}
	b := &s.directions
	b.mu.Lock()
	var cp *direction
	if s.directionsLocked(ctx) {
		now := b.clock()
		if b.m[id] == nil {
			b.m[id] = &direction{At: now}
		}
		convpins.EndRecord(&b.m[id].EndedAt, &b.m[id].By, directionByUser, now)
		s.saveDirectionsLocked(ctx)
		copy := *b.m[id]
		cp = &copy
	}
	b.mu.Unlock()
	s.preserveDirectionTitleLockedCopy(ctx, s.settings(ctx), id, cp)
	s.handBackDirectionTasks(ctx, id)
}

func (s *Service) preserveDirectionTitle(ctx context.Context, id string) {
	b := &s.directions
	b.mu.Lock()
	var cp *direction
	if s.directionsLocked(ctx) && b.m[id] != nil {
		c := *b.m[id]
		cp = &c
	}
	b.mu.Unlock()
	s.preserveDirectionTitleLockedCopy(ctx, s.settings(ctx), id, cp)
}

func (s *Service) preserveDirectionTitleLockedCopy(ctx context.Context, cfg Settings, id string, cp *direction) {
	if cp == nil || cp.Outside != nil {
		return
	}
	titles, _ := s.conversationTitles()
	curTitle := titles[id].title
	var pnames map[string]string
	var pok bool
	if cp.Project != "" {
		pnames, pok = s.projectNames(ctx, cp.Project)
	}
	convpins.PreserveDirectionTitle(id, curTitle, nameOf(cp, curTitle, pnames, pok), cp.MachineID, cfg.MachineID, cp.Name, cp.NameBy, directionByUser, titleByAssistant,
		func(cid, fallback string) string { return s.conversationMachine(ctx, cid, fallback) }, s.titleSet)
}

func (s *Service) directionTodoOps() convpins.DirectionTodoOps {
	return convpins.NewDirectionTodoOps(
		s.ensureTodosLoaded, s.isLeader,
		func() []tododir.ClaimCandidate {
			all := s.treeTodos()
			owners := s.directionOwners(all)
			out := make([]tododir.ClaimCandidate, 0, len(all))
			for _, item := range all {
				t := item.Todo
				if isAskTodo(t.ID) || isOutsideDecisionTodo(t.ID) || t.closedForGood() || t.Cancelled() {
					continue
				}
				sup := supervisorOf(t)
				if _, _, ref := parseLeaderRef(sup); ref {
					sup = cmp.Or(owners.taskOwner(t), sup)
				}
				out = append(out, tododir.NewClaimCandidate(t.ID, t.PartOf, t.Origin, t.ConversationID, t.DirectionID, sup, t.CreatedAt, t.UpdatedAt))
			}
			return out
		},
		func(id string) []string {
			var ids []string
			s.todos.mu.RLock()
			for _, t := range s.todos.todos {
				if t != nil && !isAskTodo(t.ID) && !t.closedForGood() && supervisorOf(*t) == "" && t.DirectionID == id {
					ids = append(ids, t.ID)
				}
			}
			s.todos.mu.RUnlock()
			return ids
		},
		func(tid, dir string) bool {
			cur, ok := s.todoNow(tid)
			return ok && !cur.closedForGood() && supervisorOf(cur) == "" && cur.DirectionID == dir
		},
		func(ctx context.Context, tid string, edit db.TodoEdit, check func() error) error {
			_, err := s.editTodoChecked(ctx, tid, edit, false, todoBlockerBindings{}, func(Todo) error { return check() })
			return err
		},
		s.logf,
	).WithAfterClaim(func(ctx context.Context, dirID string, claimed []string) {
		cfg, lists := s.settings(ctx), machineSessions{}
		convpins.SuperviseClaimedDirectionTasks(ctx, dirID, claimed,
			s.runtimeWithoutSupervisionPolicy(ctx, s.directionMachine(ctx, cfg, dirID), dirID),
			func(tid string) (bool, bool, bool, bool, bool, bool) {
				cur, ok := s.todoNow(tid)
				_, rep := s.reporterOf(ctx, cur.Origin)
				return cur.Supervision != nil, cur.DoneAt != nil, cur.Cancelled(), slices.ContainsFunc(cur.Agents, func(a TodoAgent) bool { return a.active() }), rep, ok
			},
			func(ctx context.Context, tid, dir string) (bool, error) {
				return s.superviseTodoGuarded(ctx, tid, dir, nil, 0, true, "plan")
			},
			func(ctx context.Context, tid string) {
				if updated, ok := s.todoNow(tid); ok && updated.DoneAt == nil {
					s.watchTurn(ctx, updated, s.taskAgentsIn(ctx, updated, lists))
				}
			})
	})
}

func (s *Service) handBackDirectionTasks(ctx context.Context, id string) int {
	cfg := s.settings(ctx)
	return convpins.HandBackDirectionTasks(ctx, id, short(id), cfg.Main, cfg.Leaders,
		func(ctx context.Context, main string) error { return s.transferTarget(ctx, cfg, main) },
		func(ctx context.Context, dir string) []Todo {
			return s.todosWhere(ctx, "*", func(t *Todo) bool {
				return !t.closedForGood() && t.Supervision != nil && t.Supervision.Supervisor == dir
			})
		},
		func(t Todo) string { return t.ID },
		func(ctx context.Context, tid, main, dir string) (bool, error) {
			s.supervise.routingMu.Lock()
			defer s.supervise.routingMu.Unlock()
			cur, ok := s.todoNow(tid)
			if !ok || cur.closedForGood() {
				return false, nil
			}
			_, blockedBy, err := s.transferTaskLocked(ctx, cur, main, dir)
			return blockedBy == "", err
		},
		s.directionTodoOps(),
	)
}

func (s *Service) backfillPromotedDirectionTodos(ctx context.Context) {
	leaders, ok := s.directionLeadIDs(ctx)
	if !ok {
		return
	}
	convpins.BackfillPromotedDirectionTodos(ctx, s.settings(ctx).Main, leaders, short, func(ctx context.Context, id string) (time.Time, time.Time, bool) {
		d, known, loaded := s.directionSnapshot(ctx, id)
		return d.At, convpins.DerefTime(d.LastEndedAt), loaded && known && d.Outside == nil && d.EndedAt == nil
	}, s.directionTodoOps())
}

// routeRoutes are the owner's taps on a direction (docs/protocol/protocol.md "REST (App → hub)").
func (s *Service) routeRoutes() {
	type offerView struct {
		Conversation string `json:"conversation"`
		routeOffer
	}
	convpins.OfferRoutes(s.handle, func(ctx context.Context) ([]offerView, bool) {
		b := &s.offers
		b.mu.Lock()
		defer b.mu.Unlock()
		if !s.routeOffersLocked(ctx) {
			return nil, false
		}
		list := make([]offerView, 0, len(b.m))
		for id, o := range b.m {
			if o.current() {
				list = append(list, offerView{id, *o})
			}
		}
		slices.SortFunc(list, func(a, b offerView) int { return b.At.Compare(a.At) })
		return list, true
	}, func(ctx context.Context, id string) (bool, error) {
		o, err := s.takeRouteOffer(ctx, id)
		return o != nil, err
	})
	convpins.Directions(s.handle, s.makeDirection, s.endDirection, func(ctx context.Context, id string) (string, string, string, bool, error) {
		s.offers.mu.Lock()
		defer s.offers.mu.Unlock()
		if !s.routeOffersLocked(ctx) {
			return "", "", "", false, convpins.ErrUnavailable
		}
		if offer := s.offers.m[id]; offer.current() {
			return offer.Project, offer.NewProject, offer.Title, true, nil
		}
		return "", "", "", false, nil
	})
	convpins.RegisterAll(s.handle, s.managerIdentity(), validSessionID, s.editPin, func(ctx context.Context, id string, listed bool) (receipt assistantwire.ConversationPlacementReceipt, err error) {
		var touched string
		_, err = s.updateProfile(ctx, func(value *Settings, write settings.ProfileEdit) error {
			value.PinnedConversations = value.normalizedPins()
			value.AgentConversations = convpins.NormalizePlacements(value.AgentConversations, value.Main, value.BackgroundSupervisor, validSessionID)
			receipt, touched, err = convpins.ApplyPlacementWithChannel(ctx, write, &value.AgentConversations, &value.PinnedConversations, s.supervisors(ctx).ActiveIDs(ctx), value.Main, value.BackgroundSupervisor, id, listed, false, s.sameMachine, func(id string) (string, string, string, error) {
				return resolveEditableConversation(ctx, s, *value, id, convpins.ErrPlacementRole, convpins.ErrPlacementRole)
			}, func(ref string) bool {
				v, ok := s.pluginChannel(ctx, ref)
				return ok && (v.Kind == channel.KindMention || v.EffectiveDefaultPurpose() == models.PurposeLarkAgent)
			})
			return err
		}, profileEditOptions{changed: &receipt.Changed})
		if err == nil {
			cctx := context.WithoutCancel(ctx)
			convpins.FinishPlacement(receipt.Changed, touched, func() { s.publishSnapshot(cctx, false) }, s.sessionsChanged)
		}
		return receipt, err
	})
	convpins.DirectionHandoffRoute(s.handle, validSessionID, func(ctx context.Context, id string, req assistantwire.DirectionHandoffRequest) (assistantwire.DirectionHandoffResponse, error) {
		if err := s.repairDirectionLeaders(ctx); err != nil {
			return assistantwire.DirectionHandoffResponse{}, err
		}
		return s.directions.handoffs.Run(ctx, directionHandoffHost{s}, id, req)
	})
}

func resolveEditableConversation(ctx context.Context, s *Service, value Settings, id string, outsideErr, ineligibleErr error) (string, string, string, error) {
	direction, _, loaded := s.directionSnapshot(ctx, id)
	cfg := s.effective(ctx, value)
	readLogical := func() ([]db.LogicalConversation, error) {
		l, _, err := s.logicalHistory().ReadLogicalIndex(false)
		return l, err
	}
	lookup := func(machine string) (proto.Session, bool) {
		if s.devs == nil {
			return s.session(ctx, machine, id)
		}
		session, ok := s.devs.Session(machine, id)
		host, known := s.fleetMachine(machine)
		return convpins.ClassifyAssistant(session, ok && known, func() bool { return host.isAssistant(session) })
	}
	inspect := func(machine string, row proto.Session) (string, string, string, bool, bool, bool) {
		_, guest, guestErr := s.guestOf(ctx, machine, id)
		origin, ref, _, _, recorded, originErr := s.conversationOriginOf(ctx, machine, id)
		origin, ref = convpins.EffectiveOrigin(row, origin, ref, recorded)
		space, known := s.logicalHistory().ConversationRowSpace(ctx, row)
		return origin, ref, space, guest, isMeetingRoomCwd(row.Cwd), known && originErr == nil && guestErr == nil
	}
	return convpins.ResolveConversation(id, cfg.MachineID, direction.MachineID, s.managerIdentity(), loaded, direction.Outside != nil, outsideErr, ineligibleErr, s.assistantMachines(ctx, cfg), readLogical, s.sameMachine, lookup, s.canonical, inspect)
}

func (s *Service) editPin(ctx context.Context, command convpins.Command) (receipt assistantwire.ConversationPinReceipt, err error) {
	_, err = s.updateProfile(ctx, func(value *Settings, write settings.ProfileEdit) error {
		value.PinnedConversations = value.normalizedPins()
		receipt, err = command.Apply(ctx, write, &value.PinnedConversations, &value.Leaders, value.Main, value.BackgroundSupervisor, s.sameMachine, func(id string) (string, error) {
			machine, _, _, err := resolveEditableConversation(ctx, s, *value, id, convpins.ErrRole, convpins.ErrMissing)
			return machine, err
		})
		if err == nil && (receipt.Pinned || command.IsInternal()) && convpins.DropPlacement(&value.AgentConversations, string(receipt.ConversationID)) {
			receipt.Changed = true
		}
		return err
	}, profileEditOptions{changed: &receipt.Changed})
	if err == nil {
		ctx = context.WithoutCancel(ctx)
		command.Finish(receipt, func(id string) { s.afterDirectionEnd(ctx, id) }, func() { s.publishSnapshot(ctx, false) })
	}
	return receipt, err
}

type directionHandoffHost struct{ s *Service }

var _ convpins.HandoffHost = directionHandoffHost{}

func (h directionHandoffHost) Store() platform.Store                       { return h.s.store() }
func (h directionHandoffHost) Logf(f string, args ...any)                  { h.s.logf(f, args...) }
func (h directionHandoffHost) Lang(ctx context.Context) i18n.Lang          { return h.s.lang(ctx) }
func (h directionHandoffHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }
func (h directionHandoffHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h directionHandoffHost) ValidateSource(ctx context.Context, oldID string) (string, string, string, bool, error) {
	s := h.s
	seat, ok := s.activeSupervisor(ctx, oldID)
	d, _, loaded := s.directionSnapshot(ctx, oldID)
	if err := convpins.CheckHandoffSource(ok && seat.IsDirection(), loaded, d.Outside != nil, d.EndedAt != nil, false, false); err != nil {
		return "", "", "", false, err
	}
	machine := s.directionMachine(ctx, s.settings(ctx), oldID)
	foundMachine, c, found := s.findSession(ctx, oldID, machine)
	if found {
		machine = foundMachine
	}
	busy := c.Status == proto.StatusWorking || (c.Compaction != nil && c.Compaction.State == proto.CompactionRunning)
	if err := convpins.CheckHandoffSource(true, true, false, false, found, busy); err != nil {
		return "", "", "", false, err
	}
	name := d.Name
	if n := s.leaderNames(ctx, []string{oldID})[oldID]; n != "" && n != oldID {
		name = n
	}
	return machine, name, d.Project, found || s.historyKnown(ctx, machine, oldID), nil
}

func (h directionHandoffHost) ReadContext(ctx context.Context, machine, oldID string) (string, []prompts.HandoffTurn, error) {
	s := h.s
	read, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	params := map[string]any{"session_id": oldID}
	if s.settings(ctx).MainHandoffSkipsBackground {
		params["skip_background"] = true // a node from before it ignores the flag and hands over every round
	}
	var raw mainHandoff
	err := s.call(read, machine, DeviceAssistantHandoff, params, &raw)
	raw = boundLogicalHandoff(raw, true)
	return raw.Summary, convpins.HandoffTurns(len(raw.Recent), func(i int) (string, string) { return raw.Recent[i].Role, raw.Recent[i].Text }), err
}

func (h directionHandoffHost) ValidateTarget(ctx context.Context, oldID, targetID string) (string, string, string, error) {
	s, cfg := h.s, h.s.settings(ctx)
	seat, ok := s.activeSupervisor(ctx, targetID)
	if err := convpins.CheckHandoffTargetID(oldID, targetID, cfg.Main, cfg.BackgroundSupervisor, ok && (seat.IsDirection() || seat.IsSpace())); err != nil {
		return "", "", "", err
	}
	c, machine, ok := s.leaderCandidateSession(ctx, cfg, targetID)
	if !ok || s.runtimeWithoutSupervisionPolicy(ctx, machine, targetID) {
		return "", "", "", convpins.ErrHandoffConflict
	}
	return c.SessionID, machine, c.Agent, nil
}

func (h directionHandoffHost) StartReplacement(ctx context.Context, machine, text, launcher, model, effort, runtime, channel string) (string, string, string, error) {
	sess, err := h.s.startConversationOn(context.WithValue(ctx, supervisionStartup{}, supervisionrole.RoleLeader()), StartParams{
		MachineID: machine, Text: text, Launcher: launcher, Model: model, Effort: effort, Runtime: runtime, Channel: channel, Origin: OriginUser,
	}, false)
	if err != nil {
		return "", "", "", err
	}
	if !validSessionID(sess.SessionID) || h.s.runtimeWithoutSupervisionPolicy(ctx, sess.MachineID, sess.SessionID) {
		return "", "", "", convpins.ErrHandoffConflict
	}
	return sess.SessionID, sess.MachineID, sess.Agent, nil
}

func (h directionHandoffHost) CommitSwap(ctx context.Context, oldID, oldMachine, newID, newMachine string, now time.Time, archiveOld bool, swap convpins.Swap) (string, string, bool, error) {
	s := h.s
	var dirName, project string
	var filed archive.Edit // none while the old conversation is kept
	_, err := s.updateProfile(context.WithoutCancel(ctx), func(v *Settings, write settings.ProfileEdit) error {
		if err := swap.Guard(write); err != nil {
			return err
		}
		if oldID == v.Main || oldID == v.BackgroundSupervisor || newID == v.Main || newID == v.BackgroundSupervisor {
			return convpins.ErrRole
		}
		if err := convpins.CheckLeaders(ctx, write, []string{newID}, s.sameMachine, func(string) string { return newMachine }); err != nil {
			return err
		}
		if !archiveOld {
			return nil
		}
		convpins.DropPin(&v.PinnedConversations, oldID)
		var err error
		filed, err = s.archive().StageEntry(ctx, write, archive.NewEntry(oldMachine, oldID, now, titleByUser))
		return err
	}, profileEditOptions{
		leaders: func(leaders *[]string, _ settings.ProfileEdit) error { return convpins.Replace(leaders, oldID, newID) },
		save: func(ctx context.Context, w settings.ProfileEdit, profile storedSettings) error {
			titles, _ := s.conversationTitles()
			b := &s.directions
			b.mu.Lock()
			defer b.mu.Unlock()
			if !s.directionsLocked(ctx) {
				return convpins.ErrUnavailable
			}
			var nextDirs map[string]*direction
			if err := w.ReadGuarded(ctx, directionsKey, &nextDirs); err != nil {
				return err
			}
			if nextDirs == nil {
				nextDirs = map[string]*direction{}
			}
			for id, d := range nextDirs {
				if d != nil && b.m[id] != nil {
					d.Outside = b.m[id].Outside
				}
			}
			oldRec := nextDirs[oldID]
			if oldRec != nil && (oldRec.Outside != nil || oldRec.EndedAt != nil) {
				return convpins.ErrHandoffNotFound
			}
			oldCopy := direction{MachineID: oldMachine, By: directionByUser, At: now}
			if oldRec != nil {
				oldCopy = *oldRec
			}
			oldCopy.EndedAt = &now
			newDir := &direction{
				MachineID: newMachine, Project: oldCopy.Project, By: cmp.Or(oldCopy.By, directionByUser), At: now,
				Name: oldCopy.Name, NameBy: oldCopy.NameBy, Notes: oldCopy.Notes, NotesAt: oldCopy.NotesAt,
				NotesLastAt: oldCopy.NotesLastAt, AutoReviewPolicy: oldCopy.AutoReviewPolicy,
			}
			if oldCopy.Progress != nil {
				cp := *oldCopy.Progress
				newDir.Progress = &cp
			}
			if newDir.Name == "" && newDir.Project == "" {
				if shown := strings.TrimSpace(directionName(&oldCopy, titles[oldID].title, "")); shown != "" {
					newDir.Name, newDir.NameBy = clip(oneLine(shown), directionNameMost), directionByAssistant
				}
			}
			nextDirs[oldID], nextDirs[newID] = &oldCopy, newDir
			updates := map[string]any{settings.ProfileKey: profile, directionsKey: nextDirs}
			if err := filed.Save(updates, func(rows map[string]any) error {
				return swap.Save(ctx, w, newID, func(pending convpins.Pending) error {
					if pending != nil {
						rows[convpins.DirectionHandoffsKey] = pending
					}
					return w.Put(ctx, rows)
				})
			}); err != nil {
				return err
			}
			b.m, b.loaded = nil, false
			b.seats.Invalidate()
			dirName, project = newDir.Name, newDir.Project
			return nil
		},
	})
	if err != nil {
		return "", "", false, err
	}
	if err := s.models().MigrateDirectionPin(ctx, oldID, newID); err != nil {
		s.logf("direction handoff %s -> %s: migrate model pin: %v", short(oldID), short(newID), err)
	}
	if archiveOld {
		s.archive().Replaced(ctx, oldMachine, oldID)
	}
	return dirName, project, archiveOld, nil
}

func (h directionHandoffHost) TransferSupervision(ctx context.Context, oldID, newID, newMachine string, at time.Time) (int, error) {
	s := h.s
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return 0, err
	}
	var candidates []Todo
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		sup := supervisorOf(*t)
		if !isAskTodo(t.ID) && !t.closedForGood() && !t.Cancelled() &&
			(sup == oldID || (t.Origin == oldID && sup == "") || ((t.DirectionID == oldID || t.ConversationID == oldID) && (sup == "" || s.agentSupervised(*t)))) {
			candidates = append(candidates, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	cardAt := at.Truncate(time.Millisecond).Add(-time.Millisecond)
	transferred := map[string]bool{}
	var pendingReviews [][2]string

	s.supervise.routingMu.Lock()
	for _, t := range candidates {
		cur, ok := s.todoNow(t.ID)
		if !ok || cur.closedForGood() || cur.Cancelled() {
			continue
		}
		moved, supervised := false, false
		if cur.Supervision != nil && (cur.Supervision.Supervisor == oldID || (cur.Supervision.Supervisor == "" && cur.Origin == oldID)) {
			wasPending := false
			v, changed, err := s.updateSupervisionGuarded(ctx, cur.ID, func(live Todo) bool {
				cur = live
				return !live.closedForGood() && !live.Cancelled()
			}, func(v *Supervision) bool {
				if v.Supervisor != oldID && !(v.Supervisor == "" && cur.Origin == oldID) {
					return false
				}
				v.Supervisor, v.SupervisorSource = newID, "explicit"
				wasPending = v.state(cur) == reviewPending
				return true
			}, db.TodoSupervisionGuard{DirectionID: &newID})
			if err != nil {
				s.logf("direction handoff %s -> %s: task %s supervision: %v", short(oldID), short(newID), cur.ID, err)
				continue
			}
			if changed {
				moved, supervised = true, true
				cur.DirectionID, cur.directionStored = newID, true
				if wasPending {
					pendingReviews = append(pendingReviews, [2]string{cur.ID, reviewKey(&v)})
				}
			}
		}
		sup := supervisorOf(cur)
		owned := sup == "" || sup == oldID || sup == newID
		var edit db.TodoEdit
		if cur.Origin == oldID && owned {
			edit.Origin = &newID
		}
		if cur.DirectionID == oldID && (owned || s.agentSupervised(cur)) {
			edit.DirectionID = &newID
		}
		if cur.ConversationID == oldID && owned {
			edit.ConversationID = &newID
		}
		if edit.Origin != nil || edit.DirectionID != nil || edit.ConversationID != nil {
			if _, err := s.editTodo(ctx, cur.ID, edit); err != nil {
				s.logf("direction handoff %s -> %s: task %s metadata: %v", short(oldID), short(newID), cur.ID, err)
			} else {
				if edit.Origin != nil {
					s.todos.mu.Lock()
					if m := s.todos.todos[cur.ID]; m != nil {
						m.Origin = newID
					}
					s.todos.unlockMutated(cur.ID)
					s.todosChanged(ctx)
				}
				moved = true
			}
		}
		if moved {
			transferred[cur.ID] = true
			if supervised {
				if _, err := s.appendFeedAt(ctx, newID, feedTask, cur.ID, taskCardBody{Wake: wakeActive, Reason: "handover"}, cardAt); err != nil {
					s.logf("direction handoff %s -> %s: task %s feed: %v", short(oldID), short(newID), cur.ID, err)
				}
			}
		}
	}
	s.retargetAgentSendWaits(oldID, newID, transferred)
	retargetErr := s.retargetDirectionSignalsLocked(ctx, oldID, newID, transferred)
	s.supervise.routingMu.Unlock()

	for _, pr := range pendingReviews {
		s.signalHandedOverReview(pr[0], newID, pr[1], "方向对话已交接，这个任务转给你验收") // i18n-ignore: the supervision message is the assistant's prompt
	}
	s.handOverScheduledTasks(ctx, oldID, newID, newMachine)
	if len(transferred) > 0 {
		s.logf("direction handoff %s -> %s: transferred %d open task(s)", short(oldID), short(newID), len(transferred))
	}
	return len(transferred), retargetErr
}

func (h directionHandoffHost) FinishHandoff(ctx context.Context, _, _ string) {
	h.s.settingsChanged(ctx)
	h.s.directionsSoon()
	h.s.directionTreeSoon()
	h.s.publish(ctx)
}
