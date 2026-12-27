package assistant

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// memoryMainEntityMax caps the non-sensitive local memory attached automatically to a main-chat turn when the
// current user message mentions high-discriminability entities (projects, repos, people, machines, tools/services).
const (
	memoryMainEntityMax        = 1536
	memoryMainKBStyleMaxCount  = 2
	memoryMainKBStyleTimeLimit = 100 * time.Millisecond
)

// The entity subject stopwords, high-discriminability matching, whole-word boundaries
// and the matched-candidate ranking/selection core live in the pure memrecall package
// (memrecall/entity.go) with their table-driven tests; this root file keeps the Service
// wiring: authorization, sensitivity/scene filtering, the byte budget and rendering.

// nonSensitiveExtensionEntries returns the entries from b that conversation session may use and that carry no
// sensitive category (strictly non-sensitive and known).
func (s *Service) nonSensitiveExtensionEntries(ctx context.Context, session string, b memoryExtensionBatch, f assembleFor) []memoryExtensionEntry {
	return memoryapp.SelectEntities(b.Entries, memoryAssembly(f), s.memoryExtensionUses(ctx, b.Tagged), memoryUsage)
}

func normalizeMemoryLine(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(oneLine(prompts.ContextBody(text))), " "))
}

// standingTurnDedup returns a TurnDedup seeded with the standing entries for session,
// used when entity or leader project sections are invoked outside a Context() pass.
func (s *Service) standingTurnDedup(ctx context.Context, machine, session string, b memoryExtensionBatch) *memrecall.TurnDedup {
	d := memrecall.NewTurnDedup()
	b.Entries = s.live.standing.Open(machine, session, "").Select(b.Entries)
	if len(b.Entries) == 0 {
		return d
	}
	f := s.assembleForConversation(ctx, session, memoryapp.RoleStanding)
	f.renderStanding = true
	a := s.assembleExtension(ctx, f, b)
	_, selected := memoryapp.Standing(a.Entries, f.MemoryLang, b.standingBudget(s.memoryExtensionStandingBytes(ctx)))
	for _, e := range selected {
		d.Add(string(e.ID), normalizeMemoryLine(e.Text))
	}
	return d
}

// memoryEntityNonMainOn reports the owner switch assistant.memory_entity_non_main. An unset or unreadable
// setting is off, so the default keeps the historical main-conversation-only entity section.
func (s *Service) memoryEntityNonMainOn(ctx context.Context) bool {
	v, ok := s.settingsLastGood(ctx)
	return ok && v.MemoryEntityNonMain != nil && *v.MemoryEntityNonMain
}

func (s *Service) entityMemorySection(ctx context.Context, machine, session, query string) string {
	return s.entityMemorySectionWith(ctx, machine, session, query, nil)
}

func (s *Service) entityMemorySectionWith(ctx context.Context, machine, session, query string, dedup *memrecall.TurnDedup) string {
	if strings.TrimSpace(query) == "" || !s.canReadPersonalMemory(ctx, machine, session) {
		return ""
	}
	f := s.assembleForConversation(ctx, session, memoryapp.RoleRecall)
	f.Scene = f.Scene.WithQuery(query)
	limit, legacyOpen := memoryMainEntityMax, f.Scene.InSpace() || memrecall.EntityRecallOpen(s.memoryEntityNonMainOn(ctx), s.isMain(ctx, session))
	if f.Scene.InSpace() {
		limit = 2560
	}
	if !legacyOpen && !memrecall.MemoryRecallEnabled(os.Getenv) {
		return ""
	}
	b := s.cachedExtensionMemoryBatch(ctx)
	if dedup == nil {
		dedup = s.standingTurnDedup(ctx, machine, session, b)
	}
	recall := s.unifiedRecallForTurn(ctx, machine, session, query, f, dedup)
	if !legacyOpen && len(recall.Lines()) == 0 {
		return ""
	}
	var visible []memoryExtensionEntry
	if f.Scene.InSpace() && legacyOpen && !recall.SuppressLegacy() {
		b = s.sceneBatch(ctx, f.Scene, true, b)
		visible = s.nonSensitiveExtensionEntries(ctx, session, b, f)
	}
	section, delivered := f.Scene.DynamicWithRecall(recall, visible, f.MemoryLang, limit, dedup, normalizeMemoryLine, func(e memoryExtensionEntry) string {
		if !f.MemoryCheck {
			return ""
		}
		return e.Provenance(f.MemoryPlace, f.MemoryMain, f.MemoryLang)
	}, func() []string {
		if !legacyOpen {
			return nil
		}
		return s.mainKBEntityStyleLines(ctx, machine, session, strings.ToLower(query), f.MemoryLang)
	})
	s.journalMemory(ctx, session, "", "entity", delivered)
	return section
}

// mainKBEntityStyleLines returns up to memoryMainKBStyleMaxCount compact communication_style lines
// for non-sensitive, visibility-allowed KB contacts/chats explicitly named in queryLower.
func (s *Service) mainKBEntityStyleLines(ctx context.Context, machine, session, queryLower, lang string) []string {
	if s == nil || ctx.Err() != nil {
		return nil
	}
	if s.meetingHooks().JustMeNow(machine, session) || s.sessionSpacePolicyBlocked(ctx, machine, session) || s.outwardReader(ctx, machine, session) {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, memoryMainKBStyleTimeLimit)
	defer cancel()

	e, err := s.knowledge.Get(lookupCtx)
	if err != nil || e == nil || e.Store == nil {
		return nil
	}
	cfg, cfgErr := s.inboxConfigFresh(lookupCtx)
	if cfgErr != nil {
		// Authorization boundary: unknown visibility policy must fail closed.
		return nil
	}
	visCfg := cfg.Visibility
	deadline, hasDeadline := lookupCtx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(memoryMainKBStyleTimeLimit)
	}
	peopleDeadline := deadline
	if rem := time.Until(deadline); rem > 0 {
		peopleDeadline = time.Now().Add(rem / 2)
	}

	var hits []memoryapp.StyleHit

	for _, p := range e.Store.PeopleWithCommunicationStyle(peopleDeadline) {
		if lookupCtx.Err() != nil || time.Now().After(peopleDeadline) {
			break
		}
		if p == nil || p.Status == "ignored" || p.Status == "self" {
			continue
		}
		hitLen, ok := memrecall.MatchEntityInQuery(queryLower, p.Name)
		if !ok {
			continue
		}
		if ownerstyle.PersonSiblingsSensitive(e, p) {
			continue
		}
		style, safe := ownerstyle.ProfileContentSafe(p.CommunicationStyle)
		if !safe {
			continue
		}
		// Enforce visibility/privacy boundaries for the contact, sibling records, and linked chats.
		personTarget := ownerstyle.Target{Source: ownerstyle.PersonConnector(p), Conversation: p.SourceID, ContactID: p.SourceID, IsDirect: true}
		if s.ownerstyle().VisibilityExcluded(lookupCtx, personTarget, nil, ownerstyle.TargetIDs(personTarget, nil), visCfg) {
			continue
		}
		if s.ownerstyle().PersonDMExcluded(lookupCtx, e, p, visCfg) {
			continue
		}
		hits = append(hits, memoryapp.NewStyleHit(kb.KindPerson, p.ID, p.Name, style, hitLen, p.Relevance))
	}

	for _, c := range e.Store.ChatsWithCommunicationStyle(deadline) {
		if lookupCtx.Err() != nil || time.Now().After(deadline) {
			break
		}
		if c == nil || c.Ended() {
			continue
		}
		hitLen, ok := memrecall.MatchEntityInQuery(queryLower, c.Name)
		if !ok {
			continue
		}
		if ownerstyle.EntitySensitive(e, c.Tagging, c.Projects) || ownerstyle.ChatDirectPersonSensitive(e, c) {
			continue
		}
		style, safe := ownerstyle.ProfileContentSafe(c.CommunicationStyle)
		if !safe {
			continue
		}
		ct := ownerstyle.Target{Source: knowledge.ChatConnector(c), Conversation: c.SourceID, KbChat: c.ID, IsDirect: c.Kind != "group"}
		chats, okChats := ownerstyle.ResolveChats(e, ct)
		if !okChats {
			continue
		}
		if len(chats) == 0 {
			chats = []*kb.Chat{c}
		}
		peerBlocked := false
		for _, pc := range chats {
			if ownerstyle.EntitySensitive(e, pc.Tagging, pc.Projects) ||
				ownerstyle.ChatDirectPersonSensitive(e, pc) ||
				s.ownerstyle().ChatDirectPeopleExcluded(lookupCtx, e, pc, visCfg) {
				peerBlocked = true
				break
			}
		}
		if peerBlocked {
			continue
		}
		if s.ownerstyle().VisibilityExcluded(lookupCtx, ct, chats, ownerstyle.TargetIDs(ct, chats), visCfg) {
			continue
		}
		hits = append(hits, memoryapp.NewStyleHit(kb.KindChat, c.ID, c.Name, style, hitLen, c.Relevance))
	}

	return memoryapp.FormatStyleHits(hits, memoryMainKBStyleMaxCount, lang)
}

func appendSnapshotSection(snapshot, section string) string {
	return textfmt.AppendSection(snapshot, section)
}

// checkDreamStyleOriginBlocked is the memory dreaming's origin isolation (the Host's OriginBlocked: the style pass, and
// the filter of the sources the status and the proposals show, ask it), failing closed: the session must be on the
// owner's own assistant computer and positively verified as personal, not a guest's, an extension's or a Lark agent's,
// not in a space, not Health, not Just me, with no info tag pending, no excluded Inbox item as its origin, no to-do
// tied to it in a space or isolated, and no sensitive conversation category. It reads the settings when it runs.
func (s *Service) checkDreamStyleOriginBlocked(
	ctx context.Context,
	machine, session string,
	visCfg *assistantwire.InboxVisibilityConfig,
	devices []Device,
) bool {
	cfg := s.settings(ctx)
	if !s.sameMachine(machine, cfg.MachineID) {
		return true
	}
	if s.dreamStyleOriginSessionIsGuest(ctx, session) {
		return true
	}
	originKind, originRef, untrusted := s.dreamStyleOriginSessionInfo(ctx, session)
	if untrusted {
		return true
	}
	if originKind == OriginInbox && originRef != "" && s.ownerStyleInboxItemIDExcluded(ctx, originRef, visCfg) {
		return true
	}
	if s.infoTagWaiting.Has(session) {
		return true
	}

	verifiedPersonal := false
	if sp, _ := s.selfSpace(ctx, session); sp != "" {
		return true
	}
	dirMach := s.directionMachine(ctx, cfg, session)
	if cwd := s.callerCwd(ctx, dirMach, session); cwd != "" {
		if runSpace(proto.Session{Cwd: cwd}) != "" {
			return true
		}
		verifiedPersonal = true
	}
	noted, err := s.readNotedSpaces(ctx, []string{session})
	if err != nil {
		return true
	}
	if sp, ok := noted[session]; ok {
		if sp != "" {
			return true
		}
		verifiedPersonal = true
	}

	seenMachines := map[string]bool{}
	checkMachine := func(mid string) bool {
		mid = s.canonical(strings.TrimSpace(mid))
		if mid == "" || seenMachines[mid] {
			return false
		}
		seenMachines[mid] = true
		if s.meetingHooks().JustMeNow(mid, session) {
			return true
		}
		if c, ok := s.session(ctx, mid, session); ok {
			if spaceOf(c) != "" || runSpace(c) != "" {
				return true
			}
			if !(s.logicalHistory().IsLogicalOfflineRow(c) && c.Space == "" && c.Cwd == "") &&
				!(c.Status == proto.StatusOffline && c.Space == "" && c.Cwd == "") {
				verifiedPersonal = true
			}
		}
		if del, ok, delErr := s.deletedConversation(ctx, mid, session); delErr != nil || (ok && del.Space != "") {
			return true
		} else if ok {
			verifiedPersonal = true
		}
		return false
	}
	if checkMachine(machine) || checkMachine(cfg.MachineID) || checkMachine(cfg.mainRouteMachine()) || checkMachine(dirMach) {
		return true
	}
	for _, d := range devices {
		if checkMachine(d.ID) {
			return true
		}
	}
	if !verifiedPersonal {
		// Fail closed whenever no authoritative source confirms personal space "".
		return true
	}

	// If durable conversation categories exist, reject any conversation carrying sensitive categories
	// (or fail closed if the category store cannot be read).
	if st, durable := s.store().(infotag.CategoryStore); durable {
		rctx, cancel := context.WithTimeout(ctx, infotag.StoreTimeout)
		rows, catErr := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{session})
		cancel()
		if catErr != nil {
			return true
		}
		var cats []string
		for _, r := range rows[session] {
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
		if len(cats) > 0 {
			norm, _ := normalCategories(cats)
			if pol := usageTables.PolicyOf(infoUse{Categories: norm, Known: true}); pol.DeniesKBWrite() || pol.Redacts() || pol.ConfirmsOutbound() {
				return true
			}
		}
	}

	// Check every Todo (open or completed) tied to this session so a completed health/isolated
	// task cannot bypass isolation during the daily dream pass.
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return true
	}
	var related []Todo
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		matched := t.Origin == session || (t.Supervision != nil && t.Supervision.Supervisor == session)
		if !matched {
			for _, ag := range t.Agents {
				if ag.SessionID == session {
					matched = true
					break
				}
			}
		}
		if matched {
			related = append(related, *t)
		}
	}
	s.todos.mu.RUnlock()
	for _, t := range related {
		for _, sp := range t.Spaces {
			if strings.TrimSpace(sp.Space) != "" {
				return true
			}
		}
		if s.ownerStyleTodoBlocked(ctx, t) {
			return true
		}
	}
	return false
}

func (s *Service) dreamStyleOriginSessionIsGuest(ctx context.Context, session string) bool {
	if session == "" {
		return true
	}
	isGuest, err := s.meetingSession().GuestExists(ctx, session)
	if err != nil {
		return true
	}
	return isGuest
}

func (s *Service) dreamStyleOriginSessionInfo(ctx context.Context, session string) (origin, ref string, untrusted bool) {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return "", "", true
	}
	o := b.m[session]
	b.mu.Unlock()
	if o == nil {
		return "", "", false
	}
	if o.Origin == OriginLarkAgent || o.Origin == OriginExtension || o.Ext != "" {
		return o.Origin, o.Ref, true
	}
	return o.Origin, strings.TrimSpace(o.Ref), false
}

// memoryDreamStyleKBWriteAllowed is the memory dreaming's check before text may become part of the knowledge base:
// the write check in ctx, the session's pending info tag and space, and the text's own info tag, failing closed.
func (s *Service) memoryDreamStyleKBWriteAllowed(ctx context.Context, text, session string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if check := kb.WriteCheckOf(ctx); check != nil {
		if err := check(text); err != nil {
			return false
		}
	}
	if session != "" {
		if s.infoTagWaiting.Has(session) {
			return false
		}
		if space, _ := s.selfSpace(ctx, session); space != "" {
			return false
		}
	}
	// Background dreaming fails closed when info.tag fails or times out, rather than writing untagged
	// content into the knowledge base.
	info, tagState := s.exitUseTagged(ctx, text, "", "")
	if tagState == privacy.TagTimedOut() {
		return false
	}
	pol := usageTables.PolicyOf(info)
	return !pol.DeniesKBWrite() && !pol.Redacts()
}
