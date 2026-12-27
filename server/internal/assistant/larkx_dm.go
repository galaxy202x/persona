package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The Lark private-DM guests' side of the root: the component (larkxdm), what it needs of the Service, and the two facts
// it tells about a visitor (visitorGuest, visitorKept). Everything a guest or visitor is whatever its channel is in
// guest.go, which names nothing of Lark's.

// guestBook keeps only the larkx private-DM component. The guest/room ledger itself lives in the one
// resident meetingsessionapp.Service (assistant.guests), reached through Service.meetingSession; there is no second
// map or lock here.
type guestBook struct {
	dm larkxdm.Service
}

func larkxComponent(s *Service) *larkxdm.Service {
	s.guests.dm.Bind(larkxDMHost{s: s}, larkxdm.WithWorkspaceHost(larkxDMHost{s: s}), larkxdm.WithThreadBinder(larkxDMHost{s: s}))
	s.guests.dm.SetUnrestrictedPolicy(larkxdm.SettingsPolicy(s.savedSettings, func(v Settings) *bool { return v.LarkxGuestFullSessionUnrestricted }))
	return &s.guests.dm
}

// visitorGuest says whether a session is an isolated private-DM visitor's own guest; an error when the book cannot tell.
func (s *Service) visitorGuest(ctx context.Context, machine, session string) (bool, error) {
	_, guest, err := larkxdm.GuestKey(ctx, s.meetingSession(), machine, session)
	return guest, err
}

// visitorKept is whose visitor's tree larkx's books keep a session in, or the session it came from while that could not
// be told (requestrole.VisitorTree).
func (s *Service) visitorKept(ctx context.Context, session string) (root, from string, err error) {
	return larkxComponent(s).VisitorSource(ctx, session)
}

// larkxDMHost is the root-side adapter the larkxdm component needs from Service. It stays in the root package
// because it reaches private Service wiring (store, Start, appCall, device call, guest book).
type larkxDMHost struct{ s *Service }

func (h larkxDMHost) Store() larkxdm.Store                 { return h.s.store() }
func (h larkxDMHost) MachineID(ctx context.Context) string { return h.s.settings(ctx).MachineID }
func (h larkxDMHost) KnowledgeDir() string                 { return h.s.knowledge.Dir() }
func (h larkxDMHost) Owner(ctx context.Context) string     { return h.s.owner(ctx) }
func (h larkxDMHost) Locale(ctx context.Context) string    { return h.s.hello(ctx).Locale }
func (h larkxDMHost) Lang(ctx context.Context) i18n.Lang   { return h.s.lang(ctx) }
func (h larkxDMHost) Logf(f string, a ...any)              { h.s.logf(f, a...) }
func (h larkxDMHost) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return h.s.sendOnce(ctx, machine, params)
}
func (h larkxDMHost) AppCall(ctx context.Context, app, method string, p, out any) error {
	return h.s.appCall(ctx, app, method, p, out)
}

func (h larkxDMHost) SessionReusable(ctx context.Context, machine, session string) bool {
	s, eff := h.s, h.s.guestEffectiveSession(ctx, machine, session)
	arch, ok, _ := s.archivedRow(ctx, machine, eff)
	_, deleted, _ := s.deletedConversation(ctx, machine, eff)
	sess, p, err := s.sessionState(ctx, machine, eff)
	return larkxdm.SessionReusableCheck(s.archive().Has(session) || eff != session && s.archive().Has(eff), ok && arch.Archived, deleted, err != nil, p == sessionPresenceMissing, p == sessionPresencePresent, sess.Archived, sess.IsDeleted())
}
func (h larkxDMHost) MemoryContents(ctx context.Context, names []string) (map[string]string, error) {
	return larkxdm.DecodeMemoryList(func(out any) error { return h.s.memory(ctx, map[string]any{"op": "list", "names": names}, out) })
}
func (h larkxDMHost) StartGuest(ctx context.Context, machine, id, key, prompt string, tools []string, purpose string, fullSession, unrestricted bool) (string, error) {
	s, run := h.s, func(p StartParams) (string, error) { sess, err := h.s.Start(ctx, p); return sess.SessionID, err }
	return larkxdm.RunStartGuest(fullSession, tools,
		func() (string, error) {
			visitor, dmVisitor := larkxdm.FullStartVisitor(unrestricted, id)
			return run(StartParams{Text: prompt, MachineID: machine, NewSessionID: id, Origin: OriginChannel, OriginRef: "larkx", Visitor: visitor, Purpose: purpose, DMVisitor: dmVisitor})
		},
		func(t []string) error { return larkxdm.RegisterGuest(ctx, s.meetingSession(), machine, id, key, t) },
		func(t []string) (string, error) {
			return run(StartParams{Text: prompt, MachineID: machine, GuestTools: t, GuestLarkxDM: key, NewSessionID: id, Origin: OriginChannel, OriginRef: "larkx", Purpose: purpose})
		},
		func() { _ = s.guestDrop(context.WithoutCancel(ctx), id) }, machine, key, id, larkxdm.GuestLookup(ctx, s.meetingSession()))
}
func (h larkxDMHost) KnowsSession(ctx context.Context, key, requestSession, session string) bool {
	return larkxdm.KnowsGuestSession(key, requestSession, session, larkxdm.GuestLookup(ctx, h.s.meetingSession()))
}
func (h larkxDMHost) Audit(ctx context.Context, a, reason string, turn assistantwire.LarkxDMGuestTurn, session string) {
	_ = h.s.appCall(ctx, AppPlugins, assistantwire.PluginsLarkxDMAudit, larkxdm.AuditPayload(a, reason, turn, session), nil)
}
func (h larkxDMHost) SendAnswer(ctx context.Context, chatID, requestID, text, class string) error {
	return h.s.appCall(ctx, AppChannels, ChannelsSend, larkxdm.SendPayload(chatID, requestID, text, class), nil)
}
func (h larkxDMHost) BindFullSessionThread(ctx context.Context, chat, root, machine, session string) bool {
	s := h.s
	if !larkxComponent(s).HasFullSession(ctx, session) {
		return false
	}
	v, ok := s.pluginChannel(ctx, larkxdm.Channel)
	if !ok {
		return false
	}
	route := guestThreadRoute{s, v, channelroute.GuestThreadMessage(chat, root)}
	return larkxdm.BindGuardedThread(ctx, h, route.inspect, route.commit, chat, root, machine, session)
}

// guestThreadRoute inspects and commits the larkx anchor route under the channel lock.
type guestThreadRoute struct {
	s       *Service
	view    channel.View
	message channel.Message
}

func (r guestThreadRoute) inspect(_, _ string) larkxdm.GuestThreadSnapshot {
	s := r.s
	s.chans.mu.Lock()
	defer s.chans.mu.Unlock()
	s.loadChannelsLocked(context.Background())
	if !s.chans.loaded {
		return larkxdm.GuestThreadSnapshot{}
	}
	p := s.chans.prefsForUpdate(larkxdm.Channel)
	k, ttl := channelroute.For(r.view, p.ThreadMode).Keys(r.message), channelroute.ThreadIdleTTL(p.ThreadIdleHours)
	return channelroute.NewGuestThreadSnapshot(
		true, k.Primary(), s.chans.bindings.Generation(larkxdm.Channel),
		channelroute.GuestOccupants(p.ThreadTopics, k, s.chans.clock().UTC(), ttl),
	)
}

func (r guestThreadRoute) commit(snapshot larkxdm.GuestThreadSnapshot, machine, session string) bool {
	s, id := r.s, larkxdm.Channel
	s.chans.mu.Lock()
	defer s.chans.mu.Unlock()
	s.loadChannelsLocked(context.Background())
	if !s.chans.loaded || s.chans.bindings.Generation(id) != snapshot.Generation() {
		return false
	}
	p := s.chans.prefsForUpdate(id)
	k, ttl := channelroute.For(r.view, p.ThreadMode).Keys(r.message), channelroute.ThreadIdleTTL(p.ThreadIdleHours)
	current := channelroute.GuestOccupants(p.ThreadTopics, k, s.chans.clock().UTC(), ttl)
	if channelroute.GuestOwnershipChanged(snapshot.Owners(), current) {
		return false
	}
	for _, o := range current {
		if o.Known() && s.chans.topicQueued(id, o.TopicID()) {
			return false
		}
	}
	b, err := s.resolveThreadBindingLocked(context.Background(), id, r.message, r.view, s.saveChannelsLocked)
	if err != nil || !b.isThread() {
		return false
	}
	prefs, ok := s.chans.refreshedThreadPrefs(b, machine, session)
	return ok && s.saveChannelsLocked(id, prefs) == nil
}
func (h larkxDMHost) caller() *outsideCaller {
	key, kind := larkxdm.DecisionCaller()
	return &outsideCaller{key: key, kind: kind}
}
func (h larkxDMHost) RaiseDecision(ctx context.Context, req assistantwire.OutsideDecisionRequest) (string, error) {
	d, _, err := h.s.raiseOutsideDecision(ctx, h.caller(), req)
	return d.ID, err
}
func (h larkxDMHost) WithdrawDecision(ctx context.Context, id string) error {
	_, err := h.s.withdrawOutsideDecision(ctx, h.caller(), id)
	return err
}
func (h larkxDMHost) ReviewModel(ctx context.Context, system, question, answer string) (string, string, error) {
	return larkxdm.RunReviewModel(question, answer, func(u string, out any) error {
		return h.s.models().PurposeModel("inbox.triage").JSONMaxNoThinking(ctx, system, u, 300, out)
	})
}

// StopGuestSession stops a revoked research guest; a retired/missing session is success, a transport failure is retried.
func (h larkxDMHost) StopGuestSession(ctx context.Context, machine, session string) bool {
	return larkxdm.StopRevokedGuest(ctx, machine, session, func(c context.Context) error {
		return h.s.call(c, machine, deviceSessionStop, map[string]any{"session_id": session}, nil)
	}, retirementPaneMissing, h.s.logf)
}

var (
	_ larkxdm.Host          = larkxDMHost{}
	_ larkxdm.WorkspaceHost = larkxDMHost{}
)
