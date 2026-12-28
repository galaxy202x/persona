package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// AgentFilter says which other agents' sessions (S3) are read: none when Off, otherwise those of the machines (by id)
// in Include (empty: every machine) that are not in Exclude.
type AgentFilter struct {
	Off     bool
	Include []string
	Exclude []string
}

// Allows says whether the sessions of a machine are read.
func (f AgentFilter) Allows(machine string) bool {
	return !f.Off && !slices.Contains(f.Exclude, machine) && (len(f.Include) == 0 || slices.Contains(f.Include, machine))
}

// SetAgents sets which agent sessions the passes read from now on.
func (s *Source) SetAgents(f AgentFilter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents = f
}

// agentEntries lists the agent sessions with activity on the day (S3): not the assistant's own (its words are S1,
// through convsrc); every space's (0.2.0-beta.40), not one started after the day, nor before its first item.
//
// Three lists, merged at the public items address. The hub's live list is what the runtimes
// list, which may be only their recent sessions (enkeep: active in the last 7 days, at most 80). The hub's session
// history (nwverse/persona#11529, 0.2.0-beta.34) has the sessions active from the day's start on, archived, finished
// and offline ones too; scheduled runs are left out. A hub without it, or a source that did not list the window in
// full, is recorded (State.SessionHistory, shown by enkeep_rerun_status), and those sessions are read as far as the
// other two lists have them. The sessions a pass found before are read up to the last day they were known to be
// active (State.SeenSessions): the hub forwards their items to the runtime whether it lists them or not.
//
// Every pass asks the history, the daily one too (decided as recommended): a session that started and was archived
// within the day is in no live list by the next morning, and one request a day costs little.
func (s *Source) agentEntries(ctx context.Context, since, end time.Time) []wire.KBEntry {
	s.mu.Lock()
	filter := s.agents
	s.mu.Unlock()
	if filter.Off {
		s.off(entry.SrcAgent, KindAgents, "sources.agents")
		return nil
	}
	ss, err := s.Hub.Sessions(ctx, since)
	s.note(entry.SrcAgent, KindAgents, err)
	if err != nil {
		s.logf("agent sessions not read: %v", err)
		return nil
	}
	hist := s.history(ctx, since)
	day := since.In(s.Loc).Format("2006-01-02")
	s.mu.Lock()
	ids := make([]string, 0, len(s.seen))
	for id := range s.seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var remembered []hubapi.Session
	for _, id := range ids {
		k := s.seen[id]
		if k.Last == "" || day > k.Last || (!k.Started.IsZero() && !k.Started.Before(end)) {
			continue
		}
		machine, session, _ := strings.Cut(id, "/")
		if !filter.Allows(machine) {
			continue
		}
		remembered = append(remembered, hubapi.Session{Machine: machine, ID: session, Title: k.Title, Agent: k.Agent, Project: k.Project, Cwd: k.Cwd,
			Started: k.Started, Updated: k.Updated, Ended: k.Ended, ByPersona: k.ByPersona})
	}
	s.mu.Unlock()
	rows, aliases := hubapi.SessionSources(ctx, s.Hub, ss, hist, remembered)

	var out []wire.KBEntry
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range aliases {
		s.agentAliases[id] = true
	}
	rules := s.currentProvenanceRules()
	for _, row := range rows {
		se, id := row.Session, row.Ref()
		// A later listing can keep a segment whose root is no longer available for merging.
		delete(s.agentAliases, id)
		if se.Assistant || !filter.Allows(se.Machine) || (!se.Started.IsZero() && !se.Started.Before(end)) {
			continue
		}
		if row.Listed {
			s.listed[id] = seenOfWithRules(se, s.Loc, rules)
			s.fromHist[id] = !row.Live // history reads have a time-limited grant
			s.itemOrigins[id] = row.ItemsOrigin()
		}
		if f := s.seen[id].First; f != "" && day < f {
			continue
		}
		s.sessions[id] = se
		updated := se.Updated
		if !row.Listed && updated.IsZero() {
			updated = since
		}
		out = append(out, wire.KBEntry{Kind: KindAgents, ID: id, Name: sessionName(se, s.Machine), Updated: updated, Source: "persona"})
	}
	return out
}

// agentAlias checks an explicit ref that may predate the current listing.
// Callers keep the old ref's identity and leave its items to the root entry.
func (s *Source) agentAlias(ctx context.Context, id string) bool {
	s.mu.Lock()
	superseded := s.agentAliases[id]
	_, listed := s.sessions[id]
	s.mu.Unlock()
	if superseded || listed {
		return superseded
	}
	_, session, ok := strings.Cut(id, "/")
	lookup, hasRoots := s.Hub.(hubapi.SessionRootsHub)
	if !ok || !hasRoots {
		return false
	}
	roots, err := lookup.SessionRoots(ctx, []string{session})
	root := roots[session]
	return err == nil && root != "" && root != session
}

// history is the hub's session history from since to now (nil when the hub has none or it failed), with how fully
// it was listed kept for End.
func (s *Source) history(ctx context.Context, since time.Time) []hubapi.Session {
	hh, ok := s.Hub.(hubapi.HistoryHub)
	read := &store.HistoryRead{At: time.Now().UTC().Format(time.RFC3339)}
	var out []hubapi.Session
	switch {
	case !ok:
		read.Why = "this hub client has no session history"
	default:
		h, err := hh.History(ctx, since, time.Time{})
		switch {
		case err != nil:
			read.Why = "session history not read: " + err.Error()
			s.logf("agent session history not read: %v", err)
		case !h.Offered:
			read.Why = h.Why
		default:
			read.Offered = true
			for _, g := range h.Gaps {
				read.Gaps = append(read.Gaps, store.HistoryGap(g))
			}
			if !h.Complete && len(read.Gaps) == 0 { // the hub said incomplete without naming a source
				read.Gaps = append(read.Gaps, store.HistoryGap{Honored: true, Reason: "incomplete"})
			}
			out = h.Sessions
		}
	}
	s.mu.Lock()
	s.hist, s.histAt = read, since
	s.mu.Unlock()
	return out
}

// relist asks the history again, for a session it listed whose items the hub no longer lets the extension read (the
// hub keeps that for a day, in memory: a restart forgets it). It says whether it was asked.
func (s *Source) relist(ctx context.Context, id string) bool {
	s.mu.Lock()
	again, since := s.fromHist[id], s.histAt
	s.mu.Unlock()
	hh, ok := s.Hub.(hubapi.HistoryHub)
	if !again || !ok {
		return false
	}
	_, err := hh.History(ctx, since, time.Time{})
	return err == nil
}

// Session-class reason codes persisted in SeenSession.SessionClassReason.
// Only strong reason codes may stick across incremental reads; weak heuristics
// never stick and never overwrite an existing class.
const (
	ReasonByPersona                 = "by_persona"
	ReasonPlatformRegistry          = "platform_registry"
	ReasonFirstMsgNotice            = "first_msg_notice"
	ReasonFirstMsgRelayStrong       = "first_msg_relay_strong"
	ReasonScheduledTitle            = "scheduled_title"
	ReasonScheduledLines            = "scheduled_lines"
	ReasonMetaDev                   = "meta_dev"
	ReasonDirectHuman               = "direct_human"
	ReasonCodingAgent               = "coding_agent"
	ReasonWeakRelay                 = "weak_relay"
	ReasonWeakTaskTodoPath          = "weak_task_todo_path"
	ReasonExplicitOverride          = "explicit_override"
	ReasonPlatformAuthoritativeUser = "platform_started_by_persona_false_user_first"
)

// IsExplicitOverrideReason reports whether reason represents an explicit
// operator or supervisor override (ReasonExplicitOverride or
// "explicit_override:<detail>").
func IsExplicitOverrideReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return r == ReasonExplicitOverride || strings.HasPrefix(r, ReasonExplicitOverride+":")
}

// IsProtectedCorrectionReason reports whether reason represents an explicit
// override or authoritative platform correction that outranks ordinary strong
// automated signals and must not be reverted by subsequent sync passes.
func IsProtectedCorrectionReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return IsExplicitOverrideReason(r) || r == ReasonPlatformAuthoritativeUser
}

// NormalizeExplicitOverrideReason prefixes custom explicit override reasons
// with ReasonExplicitOverride so protected correction state is always detected.
func NormalizeExplicitOverrideReason(reason string) string {
	r := strings.TrimSpace(reason)
	if r == "" || r == ReasonExplicitOverride {
		return ReasonExplicitOverride
	}
	if strings.HasPrefix(r, ReasonExplicitOverride+":") {
		return r
	}
	return ReasonExplicitOverride + ":" + r
}

// IsWeakSessionReason reports whether reason is a non-sticky secondary heuristic.
func IsWeakSessionReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case ReasonWeakRelay, ReasonWeakTaskTodoPath:
		return true
	}
	return false
}

// AgentSessionClassification holds the full structural classification result of
// one S3 agent session, including first-message provenance and reason code.
type AgentSessionClassification struct {
	Class          entry.SessionClass
	Reason         string
	FirstMsgOrigin string // "user" | "notice" | ""
	FirstMsgRelay  string // "persona_strong" | "persona_weak" | ""
}

func (s *Source) currentProvenanceRules() *entry.SessionProvenanceRules {
	if s == nil || s.ProvenanceRules == nil {
		return nil
	}
	return s.ProvenanceRules.Current()
}

func structuralInputOf(se hubapi.Session, origin, rel string) entry.SessionStructuralInput {
	sid := se.ID
	if se.Machine != "" && se.ID != "" {
		sid = se.Machine + "/" + se.ID
	}
	return entry.SessionStructuralInput{
		SessionID: sid, Title: se.Title, Project: se.Project, Cwd: se.Cwd,
		FirstMsgOrigin: origin, FirstMsgRelay: rel, ByPersona: se.ByPersona,
	}
}

// seenOf is what State.SeenSessions keeps of a listed session.
func seenOf(se hubapi.Session, loc *time.Location) store.SeenSession {
	return seenOfWithRules(se, loc, nil)
}

func seenOfWithRules(se hubapi.Session, loc *time.Location, rules *entry.SessionProvenanceRules) store.SeenSession {
	last := ""
	if !se.Updated.IsZero() {
		last = se.Updated.In(loc).Format("2006-01-02")
	}
	cls, reason := initialSessionClassWithRules(se, rules)
	return store.SeenSession{
		Title:              se.Title,
		Agent:              se.Agent,
		Project:            se.Project,
		Cwd:                se.Cwd,
		Started:            se.Started,
		Updated:            se.Updated,
		Ended:              se.Ended,
		ByPersona:          se.ByPersona,
		Last:               last,
		SessionClass:       cls,
		SessionClassReason: reason,
	}
}

// cursorKey is the State.Cursors key of an agent session.
func cursorKey(id string) string { return entry.SrcAgent + "/" + id }

var (
	agentScheduledTextRe = regexp.MustCompile(`(?i)\bcron(\s+(expression|job|trigger|schedule|task))?\b|\[scheduled\]|\[cron\]|\bscheduled\s+(run|trigger|job|task|patrol|export)\b|定时触发|定时任务触发|定时巡检|批量巡检|每日导出用量|(把|将).{0,24}(摘要|结果|报告|汇总).{0,12}(发给|发送给|推送给)用户`)
	agentMetaDevRe       = regexp.MustCompile(`(?i)\b(persona-extension\.json|SKILL\.md|AGENTS\.md|CLAUDE\.md|daily\.md|daily\.schema\.json|v05_types\.go)\b|prompts/[a-z0-9._-]+\.(md|json)`)
)

func initialSessionClassWithRules(se hubapi.Session, rules *entry.SessionProvenanceRules) (entry.SessionClass, string) {
	cls, reason, _ := entry.ResolveSessionProvenance("", "", false, structuralInputOf(se, "", ""), rules)
	return cls, reason
}

// ClassifyAgentSession classifies an S3 agent session using universal, structural signals only.
func ClassifyAgentSession(se hubapi.Session, items []hubapi.Item) entry.SessionClass {
	return ClassifyAgentSessionWithRules(se, items, nil).Class
}

// ClassifyAgentSessionDetailed classifies an S3 agent session and returns its SessionClass, reason, and first-message metadata.
func ClassifyAgentSessionDetailed(se hubapi.Session, items []hubapi.Item) AgentSessionClassification {
	return ClassifyAgentSessionWithRules(se, items, nil)
}

// ClassifyAgentSessionWithRules classifies an S3 agent session using the shared structural
// classifier and optional local rules from stateDir. Unmatched sessions stay unverified ("").
func ClassifyAgentSessionWithRules(se hubapi.Session, items []hubapi.Item, rules *entry.SessionProvenanceRules) AgentSessionClassification {
	var out AgentSessionClassification
	var (
		foldCalls       int
		metaDevHits     int
		firstUserSeen   bool
		firstDispatched bool
		firstByNotice   bool
		totalUserLike   int
		scheduledLines  int
	)
	for _, it := range items {
		switch it.Kind {
		case hubapi.KindUser:
			totalUserLike++
			cls, strength := relay.ClassifyStrength(it.Text)
			if !firstUserSeen {
				firstUserSeen = true
				out.FirstMsgOrigin = "user"
				if cls == relay.Persona && strength == relay.StrengthStrong {
					out.FirstMsgRelay = relay.RelayPersonaStrong
					firstDispatched = true
				} else if cls == relay.Persona && strength == relay.StrengthWeak {
					out.FirstMsgRelay = relay.RelayPersonaWeak
				}
			}
			own, _ := relay.SplitPaste(it.Text)
			clean := relay.StripBoilerplate(own)
			if agentScheduledTextRe.MatchString(it.Text) || (clean != "" && agentScheduledTextRe.MatchString(clean)) {
				scheduledLines++
			}
			if agentMetaDevRe.MatchString(it.Text) {
				metaDevHits++
			}
		case hubapi.KindNotice:
			if !firstUserSeen && (it.Notice == "persona" || strings.HasPrefix(it.Notice, "injected:") || strings.HasPrefix(it.Notice, "source:")) {
				cls, strength := relay.ClassifyStrength(it.Text)
				firstUserSeen = true
				out.FirstMsgOrigin = "notice"
				if cls == relay.Persona && strength == relay.StrengthStrong {
					out.FirstMsgRelay = relay.RelayPersonaStrong
					firstDispatched = true
					firstByNotice = true
				} else if it.Notice == "persona" || strings.HasPrefix(it.Notice, "injected:") {
					firstDispatched = true
					firstByNotice = true
				}
			}
			if agentScheduledTextRe.MatchString(it.Text) {
				totalUserLike++
				scheduledLines++
			}
		case hubapi.KindFold:
			if it.Fold != nil {
				foldCalls += it.Fold.Calls
				for _, f := range it.Fold.Files {
					if agentMetaDevRe.MatchString(f) {
						metaDevHits++
					}
				}
			}
		case hubapi.KindToolUse:
			foldCalls++
			if agentMetaDevRe.MatchString(it.Text) {
				metaDevHits++
			}
		case hubapi.KindAgent:
			if agentMetaDevRe.MatchString(it.Text) {
				metaDevHits++
			}
		}
	}
	structCls, structReason := entry.ClassifySessionStructural(structuralInputOf(se, out.FirstMsgOrigin, out.FirstMsgRelay), rules)
	switch {
	case structCls == entry.SessionScheduled || structCls == entry.SessionDispatchedTask || structCls == entry.SessionMetaDev:
		out.Class, out.Reason = structCls, structReason
	case totalUserLike > 0 && scheduledLines == totalUserLike:
		out.Class, out.Reason = entry.SessionScheduled, ReasonScheduledLines
	case firstDispatched:
		out.Class = entry.SessionDispatchedTask
		if firstByNotice {
			out.Reason = ReasonFirstMsgNotice
		} else {
			out.Reason = ReasonFirstMsgRelayStrong
		}
	case structCls == entry.SessionDirectHuman:
		out.Class, out.Reason = structCls, structReason
	case metaDevHits > 0 && foldCalls >= 3:
		out.Class, out.Reason = entry.SessionMetaDev, ReasonMetaDev
	case structCls == entry.SessionCodingAgent:
		out.Class, out.Reason = structCls, structReason
	default:
		out.Class, out.Reason = "", structReason
	}
	return out
}

func fillSessionFromSeen(se hubapi.Session, seen store.SeenSession) hubapi.Session {
	if se.Cwd == "" {
		se.Cwd = seen.Cwd
	}
	if se.Project == "" {
		se.Project = seen.Project
	}
	if se.Title == "" {
		se.Title = seen.Title
	}
	se.ByPersona = se.ByPersona || seen.ByPersona
	return se
}

// folded is a session's folded page from the last seq read on: read once per pass (through ItemsCache, so that a later
// pass asks only for what came after), kept for the days after. A day before the one the cursor was read through (a
// rerun) takes the page from the start.
func (s *Source) folded(ctx context.Context, machine, session, day string) (*ItemsView, error) {
	id := machine + "/" + session
	s.mu.Lock()
	page := s.folds[id]
	curCursor := s.cursors[cursorKey(id)]
	seq, through := cursorOf(curCursor)
	se := fillSessionFromSeen(s.sessions[id], s.seen[id])
	origin := s.itemOrigins[id]
	s.mu.Unlock()
	after := seq
	if through != "" && day <= through {
		after = 0 // read before: the items of that day are behind the cursor
	}
	if page != nil && page.Base <= after {
		retry, err := hubapi.ItemsRetry(s.Hub, machine, session, origin)
		if err != nil {
			return nil, err
		}
		if !retry {
			return page, nil
		}
	}
	read := func() (ItemsView, error) {
		v, err := s.items.Read(ctx, s.Hub, ItemsRead{By: s.reader, Machine: machine, Session: session,
			Origin: origin, Updated: se.Updated, After: after, CursorSeq: seq, Cursor: curCursor})
		s.mu.Lock()
		s.itemsStats.Add(v.Stats)
		s.mu.Unlock()
		return v, err
	}
	v, err := read()
	reason, _ := hubapi.ItemsFailure(err)
	if err != nil && !hubapi.IsItemsOwnershipRefusal(reason) && s.relist(ctx, id) { // refresh a lost history grant
		v, err = read()
	}
	if err != nil {
		if errors.Is(err, hubapi.ErrItemsDeferred) {
			return nil, err
		}
		initCls, initReason := initialSessionClassWithRules(se, s.currentProvenanceRules())
		s.mu.Lock()
		s.diag[id] = sessionDiag{
			sessionClass:       initCls,
			sessionClassReason: initReason,
			readErr:            err.Error(),
			readErrAt:          time.Now().UTC().Format(time.RFC3339),
		}
		s.mu.Unlock()
		return nil, err
	}
	if len(v.Fresh) > 0 {
		raw, _ := json.Marshal(v.Fresh)
		s.addBytes(entry.SrcAgent, KindAgents, len(raw))
	}
	for _, it := range v.Items {
		if it.Kind == hubapi.KindFold && it.Fold != nil && !it.Fold.Known {
			s.partial(entry.SrcAgent, KindAgents, "H3", "折叠的工作里还没有报错数和工具名（等 hub 的 H3），不顺信号只能靠文字和卡片")
			break
		}
	}
	det := ClassifyAgentSessionWithRules(se, v.Items, s.currentProvenanceRules())
	diag := sessionDiag{
		sessionClass:       det.Class,
		sessionClassReason: det.Reason,
		fromStart:          v.Base == 0,
		itemsRead:          len(v.Items),
		hasItemsRead:       true,
		truncated:          v.Truncated,
	}
	if v.Base == 0 {
		diag.firstMsgOrigin = det.FirstMsgOrigin
		diag.firstMsgRelay = det.FirstMsgRelay
		if len(v.Items) == 0 {
			diag.emptyReason = "no_items"
			if se.Archived {
				diag.emptyReason = "archived_empty"
			}
		}
	}
	s.mu.Lock()
	s.folds[id] = &v
	s.diag[id] = diag
	if v.Rewritten {
		ck := cursorKey(id)
		s.rewritten[ck] = true
		if v.RewriteGen > 0 {
			s.rewriteGen[ck] = v.RewriteGen
		}
	}
	s.mu.Unlock()
	return &v, nil
}

// agentDay reads an agent session's day: the user's words ("我"), the agent's (head and tail), what Persona sent it,
// the session's cards with their answers, one line per stretch of work, and how the session ended.
func (s *Source) agentDay(ctx context.Context, id, day string) ([]string, error) {
	machine, session, ok := strings.Cut(id, "/")
	if !ok {
		return nil, nil
	}
	start, end, err := s.bounds(day)
	if err != nil {
		return nil, err
	}
	page, err := s.folded(ctx, machine, session, day)
	if err != nil {
		// Leave the cursor in place so the next eligible attempt can read this day.
		s.note(entry.SrcAgent, KindAgents, err)
		if !errors.Is(err, hubapi.ErrItemsDeferred) {
			s.logf("agent session %s not read for %s: %v", id, day, err)
		}
		return nil, kbsrc.ErrNotFound
	}
	if page.Base == 0 { // read from the start: its first item dates the session (State.SeenSessions' First)
		first := ""
		for _, it := range page.Items {
			if d := it.At.In(s.Loc).Format("2006-01-02"); !it.At.IsZero() && (first == "" || d < first) {
				first = d
			}
		}
		if first != "" {
			s.mu.Lock()
			s.first[id] = first
			s.mu.Unlock()
		}
	}
	type line struct {
		at   time.Time
		text string
	}
	s.mu.Lock()
	seen := s.seen[id]
	se := fillSessionFromSeen(s.sessions[id], seen)
	diagCls := s.diag[id].sessionClass
	s.mu.Unlock()
	_, _, managed := entry.ResolveSessionProvenance(
		seen.SessionClass, seen.SessionClassReason, seen.ByPersona,
		structuralInputOf(se, seen.FirstMsgOrigin, seen.FirstMsgRelay),
		s.currentProvenanceRules(),
	)
	managed = managed || diagCls == entry.SessionDispatchedTask || diagCls == entry.SessionScheduled || diagCls == entry.SessionMetaDev
	var ls []line
	last := -1
	prevAt := time.Time{} // the previous item's valid timestamp, for runtimes that omit ts on some records
	for i, it := range page.Items {
		if page.After > 0 && it.Seq > page.After && (i == 0 || page.Items[i-1].Seq <= page.After) {
			prevAt = time.Time{} // new since the cursor: the days before it were read without it
		}
		at := it.At
		if at.IsZero() {
			// A runtime may omit the timestamp on a record (e.g. a cursor-cli reply without ts): do not
			// silently drop the item. Inherit the previous valid item's timestamp to keep chronological
			// order; for a leading zero-timestamp item fall back to the session's last activity; drop
			// only when neither is available.
			switch {
			case !prevAt.IsZero():
				at = prevAt
			case !se.Updated.IsZero():
				at = se.Updated
			default:
				continue
			}
		} else {
			prevAt = at
		}
		if !at.Before(end) {
			continue
		}
		last = max(last, endSeq(it)) // a day without items moves the cursor too, never past the day's end
		if at.Before(start) {
			continue
		}
		byPersona := managed
		lineItem := it
		lineItem.At = at // the line's HH:MM prefix uses the resolved timestamp for zero-ts records
		if t := s.itemLine(lineItem, byPersona); t != "" {
			ls = append(ls, line{at, t})
		}
		// The user's words a task prompt or a relay says it carries: each as a line of its own, kept only when the
		// day's own lines bear it out (curate's verifyRelays); otherwise dropped, never taken on the relay's word.
		for _, q := range relayQuotes(lineItem, byPersona) {
			ls = append(ls, line{at, hhmm(at, s.Loc) + " " + SpeakerRelayCand + ": " + oneLine(q)})
		}
	}
	for _, c := range s.dayCards(ctx, day) {
		if c.Session == session && (c.Machine == "" || c.Machine == machine) {
			for _, l := range cardLines(c, s.Loc) {
				ls = append(ls, line{c.At, l})
			}
		}
	}
	if se.Ended != "" && !se.Updated.Before(start) && se.Updated.Before(end) {
		ls = append(ls, line{se.Updated, hhmm(se.Updated, s.Loc) + " " + SpeakerEnd + ": " + endText(se.Ended)})
	}
	sort.SliceStable(ls, func(i, j int) bool { return ls[i].at.Before(ls[j].at) })
	var out []string
	for _, l := range ls {
		out = append(out, l.text)
	}
	if last < 0 && page.Rewritten {
		last = 0
	}
	if last >= 0 {
		cur := fmt.Sprintf("%d|%s", last, day)
		s.mu.Lock()
		if later(cur, s.pending[cursorKey(id)]) { // a pass also looks back at the days before its own
			s.pending[cursorKey(id)] = cur
		}
		s.mu.Unlock()
	}
	if len(out) > 0 { // the bytes were counted when the folded page was read
		s.count(entry.SrcAgent, KindAgents, KindAgents+"/"+id, day, len(out), 0)
	} else if !page.Truncated {
		s.mu.Lock()
		s.emptyAgent[KindAgents+"/"+id] = true
		s.mu.Unlock()
	}
	return out, nil
}

// itemLine is one item as a day's line, or "" for what is not read daily (slash commands, notifications).
// byPersona: the session is one Persona started (a task, a relay) and the item is a user-role text Persona typed: its
// first item, or every user-role item while K20 is on (0.2.0-beta.37: a supervisor's or the assistant's later
// messages are not the user's words either). Otherwise a user-role text is still not the user's when it carries a
// task prompt's, a relay's or the hub's marks, or is a test prompt (internal/relay); pasted blocks are material.
func (s *Source) itemLine(it hubapi.Item, byPersona bool) string {
	at := hhmm(it.At, s.Loc)
	switch it.Kind {
	case hubapi.KindUser:
		if byPersona {
			clean := relay.StripBoilerplate(it.Text)
			if clean == "" {
				return ""
			}
			return at + " " + SpeakerPersona + ": " + oneLine(clip(clean, noticeCut))
		}
		switch relay.Classify(it.Text) {
		case relay.Persona:
			clean := relay.StripBoilerplate(it.Text)
			if clean == "" {
				return ""
			}
			return at + " " + SpeakerPersona + ": " + oneLine(clip(clean, noticeCut))
		case relay.Test:
			return at + " " + SpeakerTest + ": " + oneLine(clip(it.Text, noticeCut))
		}
		own, n := relay.SplitPaste(it.Text)
		if own == "" && n > 0 {
			return at + " " + SpeakerPaste + ": " + oneLine(clip(it.Text, noticeCut))
		}
		own = relay.StripBoilerplate(own)
		if own == "" {
			if n > 0 {
				return at + " " + SpeakerPaste + ": " + oneLine(clip(it.Text, noticeCut))
			}
			return ""
		}
		if n > 0 {
			own += " " + relay.PasteMark(n)
		}
		return at + " " + SpeakerUser + ": " + oneLine(own)
	case hubapi.KindAgent:
		return at + " " + SpeakerAgent + ": " + oneLine(headTail(it.Text, agentHead, agentTail))
	case hubapi.KindFold:
		if it.Fold == nil || it.Fold.Calls == 0 {
			return "" // thoughts only: nothing was done
		}
		return at + " " + SpeakerWork + ": " + foldText(it.Fold)
	case hubapi.KindNotice:
		switch {
		case it.Notice == "persona" || strings.HasPrefix(it.Notice, "injected:") || strings.HasPrefix(it.Notice, "source:"):
			clean := relay.StripBoilerplate(it.Text)
			if clean == "" {
				return ""
			}
			return at + " " + SpeakerPersona + ": " + oneLine(clip(clean, noticeCut))
		case it.Notice == "paste":
			return at + " " + SpeakerPaste + ": " + oneLine(clip(it.Text, noticeCut))
		case it.Notice == "peer" || strings.HasPrefix(it.Notice, "from:"):
			return at + " " + SpeakerOther + ": " + oneLine(clip(it.Text, noticeCut))
		}
	}
	return ""
}

// relayQuotes are the user's words a Persona-typed item claims to carry (relay.Quotes): a user-role text Persona
// typed (byPersona, or with a task prompt's or a relay's marks) and the hub's Persona notices. Before 0.2.0-beta.38
// such a text was Persona's as a whole (K20), and the user's real words relayed in it were lost with it.
func relayQuotes(it hubapi.Item, byPersona bool) []string {
	switch it.Kind {
	case hubapi.KindUser:
		if byPersona || relay.Classify(it.Text) == relay.Persona {
			return relay.Quotes(it.Text)
		}
	case hubapi.KindNotice:
		if it.Notice == "persona" || strings.HasPrefix(it.Notice, "injected:") || strings.HasPrefix(it.Notice, "source:") {
			return relay.Quotes(it.Text)
		}
	}
	return nil
}

// foldText is a stretch of work in one line: calls, tool names and errors (when the hub supplies fold metadata; otherwise
// said to be unknown, never "0"), the files changed, and the seq range a dig can open.
func foldText(f *hubapi.Fold) string {
	if f == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d 次工具调用", f.Calls)
	if f.Known {
		if len(f.Tools) > 0 {
			fmt.Fprintf(&b, "（%s）", strings.Join(f.Tools, "、"))
		}
		fmt.Fprintf(&b, "，报错 %d 次", f.Errors)
	} else {
		b.WriteString("，报错数未知")
	}
	if len(f.Files) > 0 {
		files := f.Files
		more := ""
		if len(files) > 6 {
			more = fmt.Sprintf(" 等 %d 个", len(files))
			files = files[:6]
		}
		var short []string
		for _, p := range files {
			short = append(short, shortPath(p))
		}
		fmt.Fprintf(&b, "，改了 %s%s", strings.Join(short, "、"), more)
	}
	fmt.Fprintf(&b, " [seq %d-%d]", f.From, f.To)
	return b.String()
}

// shortPath keeps a path's last two parts: enough to say what was changed, without the home directory.
func shortPath(p string) string {
	parts := strings.Split(strings.TrimRight(p, "/"), "/")
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

func endText(e string) string {
	switch e {
	case "interrupted":
		return "会话被打断"
	case "timeout":
		return "会话超时"
	case "normal":
		return "会话正常结束"
	}
	return e
}
