package devices

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// deployIdleCheckTimeout bounds one sessions.list probe while an automatic update waits for idle.
const deployIdleCheckTimeout = 15 * time.Second

// deployIdleTimeoutMaxBackoff caps the retry interval after consecutive per-probe idle-check timeouts.
const deployIdleTimeoutMaxBackoff = 30 * time.Second

// nodeUpdateBusy asks the node once whether it would refuse an update's commit now: the legacy update protocol's wait
// for idle (deploy_legacy.go waitNodeIdle). handoff asks the node to refuse new headless turns meanwhile
// (update_handoff); without it nothing pauses.
func (m *Machine) nodeUpdateBusy(ctx context.Context, handoff bool) (bool, error) {
	list, err := m.listForUpdate(ctx, handoff)
	if err != nil {
		return false, err
	}
	if list.unread || slices.ContainsFunc(list.sessions, uncertainUpdateRow) {
		return true, nil
	}
	if list.ownBusy != nil {
		return *list.ownBusy, nil
	}
	// A node that commits on the old rule refuses while anything works: wait for that here too, rather than
	// transfer the whole build again on every refusal.
	return m.machinePending() || slices.ContainsFunc(list.sessions, sessionAtWork), nil // a question of its agents waits on the phone
}

// stdioRestartHolders asks the node once whether restarting it now, as the automatic update of a node that cannot
// hand over does (deploy.go waitAutoDeployIdle, #23086), would cut work, and what holds it (updateHolders). A node that
// reports its own check (update_busy) is trusted. One that does not (every build since #23899) is judged by
// restartCutsWork rather than by the legacy commit rule, which waits on every Agent at work: a computer with a dozen
// Agents in herdr panes was never idle by it, and its update never went (#24458). A row that does not say whether its
// session is at work holds the update too, except one the node marked as a stopped terminal Agent (stoppedInTerminal).
// So does a start or Resume the node has yet to answer: the restart would cut the call, and a resumed session's row
// still reads as stopped meanwhile.
func (m *Machine) stdioRestartHolders(ctx context.Context) (updateHolders, error) {
	begun, out := m.startsBegun.Load(), m.startsOut.Load()
	list, err := m.listForUpdate(ctx, false)
	if err != nil {
		return updateHolders{}, err
	}
	// Whatever was out when this look began, or began during it, counts even if answered by now: the list may be too old
	// to show it. The next look settles it.
	h := updateHolders{unread: list.unread, starts: int(out + m.startsBegun.Load() - begun)}
	if list.unread {
		return h, nil // its rows are not evidence of anything
	}
	for _, s := range list.sessions {
		switch {
		case stoppedInTerminal(s):
		case uncertainUpdateRow(s) && s.Status == proto.StatusInterrupted:
			h.interrupted++
		case uncertainUpdateRow(s):
			h.unknown++
		case list.ownBusy == nil && restartCutsWork(s):
			h.cuts = append(h.cuts, s)
		}
	}
	h.own = list.ownBusy != nil && *list.ownBusy
	return h, nil
}

// putsAgentUp: method can have the node start an Agent, or bring a stopped session back, before it answers. A branch's
// first message, which starts its Agent too, is a plain session.send and not among them.
func putsAgentUp(method string) bool {
	switch method {
	case "session.a2a.wake", "session.fork", "panes.agent", codexTakeover.commitMethod, proto.ClaudeTakeoverCommit:
		return true
	}
	return devicewire.IsSessionStart(method)
}

// updateHolders is what holds the automatic update of a node that cannot hand over, by kind. The zero value is nothing:
// the update may go. Whatever leaves a doubt is in it and holds the update.
type updateHolders struct {
	cuts        []proto.Session // sessions at work that the restart would cut
	interrupted int             // interrupted sessions that nothing shows to have ended
	unknown     int             // sessions in a state this hub cannot read
	unread      bool            // the node's session list was incomplete, or a newer one superseded it
	own         bool            // the node says itself that a restart would cut work (update_busy)
	starts      int             // sessions being started or resumed that the node has yet to answer for
}

func (h updateHolders) busy() bool {
	return len(h.cuts) > 0 || h.interrupted > 0 || h.unknown > 0 || h.unread || h.own || h.starts > 0
}

// updateList is one look at a node's sessions for an update's idle check.
type updateList struct {
	sessions []proto.Session
	ownBusy  *bool // the node's own check, when it reports one (node_update_idle)
	unread   bool  // the list was incomplete or superseded: the rest of it proves nothing
}

// listForUpdate lists the node's sessions for an update's idle check.
func (m *Machine) listForUpdate(ctx context.Context, handoff bool) (updateList, error) {
	params := map[string]any{}
	if handoff {
		params["update_handoff"] = true
	}
	var list devicewire.SessionsListReply
	snapshot := new(sessionSnapshot)
	check, cancel := context.WithTimeout(ctx, cmp.Or(m.deployIdleCheckTimeout, deployIdleCheckTimeout))
	err := m.callWithSnapshot(check, "sessions.list", params, &list, snapshot)
	cancel()
	if err != nil {
		return updateList{}, explain(i18n.Err("devices-deploy.idle_check_failed", i18n.Args{"err": err.Error()}), err)
	}
	complete := list.Complete()
	_, accepted := m.acceptSessionsListWithCompleteness(snapshot, list.Sessions, complete, false)
	// An event may have superseded the RPC. Only the current complete list
	// on that same connection can stand in for its rows. A peer's own
	// update_busy answer belongs exclusively to the RPC that supplied it.
	m.mu.Lock()
	ownCheck := nodeHas(m.info, nodeproto.NodeUpdateIdle) && list.UpdateBusy != nil
	live := snapshot.peer == m.peer && m.currentConnectionListCompleteLocked(time.Now())
	if ownCheck && (!accepted || snapshot.revision != m.sessionRevision || snapshot.seq != m.appliedListSeq) {
		live = false
	}
	out := updateList{sessions: slices.Clone(m.sessions), unread: !complete || !live}
	m.mu.Unlock()
	if ctx.Err() != nil {
		out.unread = true
	}
	if ownCheck {
		// Only the node knows whether a conversation it runs headless is busy: its rows do not say so (#6364).
		out.ownBusy = list.UpdateBusy
	}
	return out, nil
}

// stoppedInTerminal: s is an interrupted row of an Agent that ran in a terminal host, as the node itself marks it:
// it has no pane any more and the node takes no message for it, only reads it and opens its terminal (node/stopped.go
// markStopped). The node writes no state on such a row, so the planned-switch rule (proto.BlocksPlannedSwitch) can
// never see it as ended, and it held the update for as long as it was listed (#39198).
//
// It may be let past here, and only here, because of what a restart of this node cuts. A terminal host is an app or a
// daemon of its own, whichever one the pane was in (the row no longer says), and the Agent's process is the host's, not
// the node's: the update cuts nothing even if the row is wrong and the Agent still runs. Every other sign of work on the
// row still holds the update, and so does an interrupted row without these marks: a runtime's, a conversation the node
// runs itself, or one the node could not judge.
func stoppedInTerminal(s proto.Session) bool {
	if s.Status != proto.StatusInterrupted || s.State != "" || s.PaneID != "" || s.SourceKind != "" ||
		s.Assistant || s.Host != "" && !terminalHosted(s.Host) {
		return false
	}
	c := s.Capabilities
	if c == nil || !c.Read || !c.Terminal || c.Send || c.Interrupt || c.Approve || c.Attach {
		return false
	}
	s.State = proto.StateOffline
	return !proto.BlocksPlannedSwitch(s) && !sessionAtWork(s)
}

func uncertainUpdateRow(s proto.Session) bool {
	if s.Status == proto.StatusInterrupted {
		return proto.BlocksPlannedSwitch(s)
	}
	// Older providers may supply only one field. Every supplied value has
	// to be understood before the usual restart ownership rules apply.
	switch s.Status {
	case "", proto.StatusIdle, proto.StatusDone, proto.StatusWorking, proto.StatusBlocked, proto.StatusOffline:
	default:
		return true
	}
	switch s.State {
	case "", proto.StateIdle, proto.StateUnread, proto.StateWorking, proto.StateNeedsYou, proto.StateOffline:
	default:
		return true
	}
	return s.SessionID == "" || s.Status == "" && s.State == ""
}

// sessionAtWork: the old commit check (nodes before node_update_idle) refuses while s is at work.
func sessionAtWork(s proto.Session) bool {
	if s.Starting || s.BlocksSteer() || s.State == proto.StateWorking || s.Status == proto.StatusWorking || len(s.Queued) > 0 || len(s.Background) > 0 {
		return true
	}
	return slices.ContainsFunc(s.Subagents, func(sub proto.Subagent) bool { return sub.Running })
}

// restartCutsWork: restarting a node that cannot hand over would cut s's work. Only a launch still starting is the
// node's wherever it opens. Past that, a session whose process the node neither runs nor parents (outlivesNode) goes on
// through the restart: its turn, background commands and subagents go on, and only its calls to Persona's tools fail
// for the few seconds the node is away, as the hub's own update already counts it for terminal hosts
// (hub/selfupdate_install.go updateBusy). Any other session at work may be the node's own (a conversation it runs
// headless, a host it does not name) and waits, its question on the phone included.
func restartCutsWork(s proto.Session) bool {
	if s.Starting {
		return true
	}
	return !outlivesNode(s) && sessionAtWork(s)
}

// outlivesNode: s runs in a process the node did not start and is not the parent of, as the node itself says where s
// runs (#24458):
//   - a terminal host's pane (herdr's and the Herdr App's panes, Orca's terminals and chats): that app's process;
//   - a runtime engine's Agent (Paseo, Cindy, T3 Code): the engine's own daemon or app, which the user runs and the
//     node only bridges to;
//   - a Claude Code the node found running outside Persona's terminals (source_kind claude_cli: a tmux pane, screen,
//     any terminal of the user's; claude_desktop: Claude's desktop app), whose process a terminal or the app runs.
//
// A claude the node does run (the assistant's terminal bridge, a `claude -p` its conversation's shell runs) is that
// conversation's work, and the conversation's own row (no host) holds the update while it works. Left out, as not known
// to outlive the node: Claude's own background sessions (claude_bg, run by a daemon some claude started) and sessions
// of the hosts the node does not name here.
func outlivesNode(s proto.Session) bool {
	switch {
	case terminalHosted(s.Host), proto.RuntimeEngine(s.Host):
		return true
	}
	return s.SourceKind == proto.SourceClaudeTerminal || s.SourceKind == proto.SourceClaudeDesktop
}

// terminalHosted: host (proto.Session.Host) is a terminal app whose sessions outlive the node.
func terminalHosted(host string) bool {
	return host == proto.EngineHerdr || host == proto.EngineHerdrCore || host == proto.EngineOrca
}

// deployIdleLogEvery is how often at most the wait for idle logs that what holds it changed (Machine.deployIdleLogEvery).
const deployIdleLogEvery = 10 * time.Minute

// deployIdleLogRepeat is how often a wait whose holders stay the same is logged again (Machine.deployIdleLogRepeat): a
// wait has no time limit, and one line at its start is soon out of sight.
const deployIdleLogRepeat = time.Hour

// idleHoldersNamed is how many holders a line of the wait names; the rest are counted.
const idleHoldersNamed = 8

// idleHolders describes what an update waits for in the hub's log: key compares two looks (every holder), text is
// what a line says.
type idleHolders struct{ key, text string }

// describe names each session the restart would cut by its id's first characters, its agent, where it runs and why it
// holds the update, never by its title, folder or what it says. The rest is counted by kind, without ids.
func (h updateHolders) describe() idleHolders {
	var keys, texts []string
	add := func(key, text string) { keys, texts = append(keys, key), append(texts, text) }
	if len(h.cuts) > 0 {
		names := make([]string, 0, len(h.cuts))
		for _, s := range h.cuts {
			names = append(names, describeHolder(s))
		}
		slices.Sort(names)
		text := strings.Join(names[:min(len(names), idleHoldersNamed)], ", ")
		if more := len(names) - idleHoldersNamed; more > 0 {
			text += fmt.Sprintf(" and %d more", more)
		}
		count := "1 session"
		if len(names) > 1 {
			count = fmt.Sprintf("%d sessions", len(names))
		}
		add(strings.Join(names, ", "), "the restart would cut "+count+": "+text)
	}
	if h.own {
		const own = "the node says a restart would cut work (update_busy)"
		add(own, own)
	}
	if h.starts > 0 {
		text := "1 session is being started or resumed"
		if h.starts > 1 {
			text = fmt.Sprintf("%d sessions are being started or resumed", h.starts)
		}
		add(text, text)
	}
	if h.interrupted > 0 {
		text := "1 interrupted session shows no proof that it ended"
		if h.interrupted > 1 {
			text = fmt.Sprintf("%d interrupted sessions show no proof that they ended", h.interrupted)
		}
		add(text, text)
	}
	if h.unknown > 0 {
		text := "1 session is in a state this hub cannot read"
		if h.unknown > 1 {
			text = fmt.Sprintf("%d sessions are in a state this hub cannot read", h.unknown)
		}
		add(text, text)
	}
	if h.unread {
		const unread = "its session list was incomplete or out of date"
		add(unread, unread)
	}
	return idleHolders{key: strings.Join(keys, "; "), text: strings.Join(texts, "; ")}
}

// describeHolder is one session: "01234567 (claude, node, working)".
func describeHolder(s proto.Session) string {
	id := s.SessionID
	if r := []rune(id); len(r) > 8 {
		id = string(r[:8])
	}
	agent := s.Agent
	if agent == "" {
		agent = "claude"
	}
	where := s.Host // "node": neither a host nor a source names it, the node's own (its rows never say Assistant)
	switch {
	case where != "":
	case s.SourceKind != "":
		where = s.SourceKind
	default:
		where = "node"
	}
	return fmt.Sprintf("%s (%s, %s, %s)", id, agent, where, holdReason(s))
}

// holdReason: why s holds the update, in sessionAtWork's order.
func holdReason(s proto.Session) string {
	switch {
	case s.Starting:
		return "starting"
	case s.State == proto.StateWorking || s.Status == proto.StatusWorking:
		return "working"
	case s.State == proto.StateNeedsYou:
		return "needs you"
	case s.PendingInteractions > 0:
		return "asks on the phone"
	case len(s.Background) > 0:
		return "background work"
	default:
		return "subagents"
	}
}

// idleWaitLog writes one wait for idle (waitAutoDeployIdle) to the hub's log, which said nothing of it before (#24458:
// a computer waited hours on end, the wait was cut by every hub restart, and nothing said on whom): what holds it when
// it starts, again when that changes (at most once every Machine.deployIdleLogEvery) or has stayed the same for
// Machine.deployIdleLogRepeat, and how long it waited and on whom when it ends. A wait that finds the machine idle at
// its first look writes nothing.
type idleWaitLog struct {
	m       *Machine
	target  string
	since   time.Time   // the first look that found work; zero while none has
	at      time.Time   // when the last line was written
	written string      // the holders that line named (idleHolders.key)
	last    idleHolders // the holders at the latest look that found work
}

// busy notes a look that found something holding the update.
func (w *idleWaitLog) busy(holders updateHolders, now time.Time) {
	w.last = holders.describe()
	switch {
	case w.since.IsZero():
		w.since = now
		w.m.d.logf("[%s] update to build %s waits for idle: %s", w.m.cfg.ID, w.target, w.last.text)
	case w.last.key != w.written && now.Sub(w.at) >= w.m.deployIdleLogEvery, now.Sub(w.at) >= w.m.deployIdleLogRepeat:
		w.m.d.logf("[%s] update to build %s still waits for idle (%s so far): %s", w.m.cfg.ID, w.target,
			now.Sub(w.since).Round(time.Second), w.last.text)
	default:
		return
	}
	w.at, w.written = now, w.last.key
}

// checkTimedOut notes a transient per-probe sessions.list timeout while the node stays online, rate-limited like busy
// so slow probes neither spam the log nor erase the last known holders.
func (w *idleWaitLog) checkTimedOut(err error, now time.Time) {
	const timeoutKey = "idle check timed out"
	switch {
	case w.since.IsZero():
		w.since = now
		w.last = idleHolders{key: timeoutKey, text: timeoutKey}
		w.m.d.logf("[%s] update to build %s waits for idle: idle check timed out (%v); will retry", w.m.cfg.ID, w.target, err)
		w.at, w.written = now, timeoutKey
	case now.Sub(w.at) >= w.m.deployIdleLogEvery:
		w.m.d.logf("[%s] update to build %s still waits for idle (%s so far): idle check timed out (%v); will retry", w.m.cfg.ID, w.target,
			now.Sub(w.since).Round(time.Second), err)
		w.at = now
	}
}

// goesOn notes that the wait ended and the update goes on (why: "idle", "Redeploy pressed"), if it waited at all.
func (w *idleWaitLog) goesOn(why string, now time.Time) {
	if !w.since.IsZero() {
		w.m.d.logf("[%s] update to build %s goes on: %s after waiting %s; last held because %s", w.m.cfg.ID, w.target, why,
			now.Sub(w.since).Round(time.Second), w.last.text)
	}
}

// stopped notes that the wait ended without the update (err: why), if it waited at all.
func (w *idleWaitLog) stopped(err error, now time.Time) {
	if !w.since.IsZero() {
		w.m.d.logf("[%s] update to build %s stopped waiting for idle after %s (%v); last held because %s", w.m.cfg.ID, w.target,
			now.Sub(w.since).Round(time.Second), err, w.last.text)
	}
}
