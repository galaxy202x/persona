package node

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Outside/bg Claude sessions (background daemons, the desktop app, and cli
// claudes in terminals no engine owns) are classified, projected and delivered
// by node/agentexec/claude.BgFlow behind the narrow BgHost port. The placement
// rationale lives with that type. This file keeps the exact node signatures
// callers depend on, the bgw9bPort adapter, and the rpc/map effects.

const claudeAgentsList = "这个标签停在 Claude Code 的 agents 列表上：打开终端，用方向键选中一个会话、回车进去后再发消息"

// parkedClaudeSessions are the sessions only parked claudes have open, each with the background job it went to.
func parkedClaudeSessions(procs []claudeProc) map[string]claude.ParkedJob {
	in := make([]claude.ParkedProcess, 0, len(procs))
	for _, c := range procs {
		in = append(in, claude.NewParkedProcess(c.Kind, c.JobID, c.ParkedJobID, c.SessionID, c.Name))
	}
	return claude.ParkedSessions(in)
}

// agentsListRefusal refuses a message to a parked session whose pane is on the agents list, nil for any other.
func (n *Node) agentsListRefusal(id string) error {
	n.mu.Lock()
	listed := n.panes.OnAgentsList(id)
	n.mu.Unlock()
	if !listed {
		return nil
	}
	return refusal(openElsewhere, claudeAgentsList+"。这次没有发送。", map[string]any{"where": whereAgentsList})
}

// bgw9bToProc maps the node process registry value to the sink DTO.
func bgw9bToProc(c claudeProc) claude.BgProc {
	return claude.NewBgProc(
		c.pid, c.SessionID, c.Entrypoint, c.Cwd, c.Name, c.NameSource, c.Kind, c.Status,
		c.StatusUpdatedAt, c.ParkedJobID, c.JobID, c.Spare, c.StartedAt, c.ProcStart,
		c.MessagingSocketPath, c.PeerProtocol, c.Tmux, c.dir,
	)
}

// bgw9bFromProc maps a sink DTO back to the node process value for host calls.
func bgw9bFromProc(p claude.BgProc) claudeProc {
	return claudeProc{
		pid: p.Pid(), SessionID: p.SessionID(), Entrypoint: p.Entrypoint(), Cwd: p.Cwd(),
		Name: p.Name(), NameSource: p.NameSource(), Kind: p.Kind(), Status: p.Status(),
		StatusUpdatedAt: p.StatusUpdatedAt(), ParkedJobID: p.ParkedJobID(), JobID: p.JobID(),
		Spare: p.Spare(), StartedAt: p.StartedAt(), ProcStart: p.ProcStart(),
		MessagingSocketPath: p.MessagingSocketPath(), PeerProtocol: p.PeerProtocol(),
		Tmux: p.Tmux(), dir: p.Dir(),
	}
}

func bgw9bProcs(ps []claudeProc) []claude.BgProc {
	out := make([]claude.BgProc, len(ps))
	for i, c := range ps {
		out[i] = bgw9bToProc(c)
	}
	return out
}

// quickMeta implements the sink BgMetaView read surface directly; the getters
// live here so the projection sees the same meta value the node builds.
func (m quickMeta) Title() string                      { return m.title }
func (m quickMeta) PromptTitle() (string, bool)        { return m.promptTitle, m.promptTitleSet }
func (m quickMeta) TitleSource() string                { return m.titleSource }
func (m quickMeta) Model() string                      { return m.model }
func (m quickMeta) Surface() string                    { return m.surface }
func (m quickMeta) Cwd() string                        { return m.cwd }
func (m quickMeta) First() string                      { return m.first }
func (m quickMeta) Activity() time.Time                { return m.activity }
func (m quickMeta) Doing() (string, time.Time, string) { return m.doing, m.doingAt, m.doingWords }
func (m quickMeta) TurnError() (string, string, string, time.Time, bool, bool) {
	f := m.turnErr
	return f.text, f.kind, f.code, f.resetsAt, f.resumes, f.afterWork
}
func (m quickMeta) Queue() []string                    { return m.queue }
func (m quickMeta) Wake() bool                         { return m.wake }
func (m quickMeta) Loop() *proto.LoopInfo              { return m.loop }
func (m quickMeta) Goal() *proto.GoalInfo              { return m.goal }
func (m quickMeta) Plan() *proto.PlanInfo              { return m.plan }
func (m quickMeta) ModelFallback() *proto.ModelRefusal { return m.modelFallback }
func (m quickMeta) LastText() string                   { return m.lastText }
func (m quickMeta) AgentIntroduced() bool              { return m.agentIntroduced }
func (m quickMeta) Mode() string                       { return m.mode }
func (m quickMeta) ModeFromHead() bool                 { return m.modeFromHead }
func (m quickMeta) ModeAt() time.Time                  { return m.modeAt }

func bgw9bMetaOf(v claude.BgMetaView) quickMeta {
	m, _ := v.(quickMeta)
	return m
}

// bgw9bPort is the narrow node adapter for claude.BgHost. It carries the
// optional list pass the projection runs under.
type bgw9bPort struct {
	n    *Node
	pass *codexListPass
}

var _ claude.BgHost = bgw9bPort{}

func bgw9bEngineNames() claude.EngineEnvNames {
	return claude.NewEngineEnvNames(herdrCorePaneEnv, orcaPaneEnv, orcaLegacyPaneEnv, botmuxPaneEnv, ternPaneEnv, rexPaneEnv)
}

func (a bgw9bPort) LiveClaudes() []claude.BgProc {
	return bgw9bProcs(a.n.liveClaudesIn(a.pass))
}
func (a bgw9bPort) FindLiveClaudeBySessionID(id string) claude.BgProc {
	// The driven-pane fallback only needs the pid this resolver verified.
	return claude.NewBgProc(a.n.findLiveClaudeBySessionID(id, "", "").pid, "", "", "", "", "", "", "", 0, "", "", false, 0, "", "", 0, "", "")
}
func (a bgw9bPort) LiveClaudeForPID(pid int) (claude.BgProc, bool) {
	c, ok := a.n.liveClaudeForPID(pid)
	return bgw9bToProc(c), ok
}

func (a bgw9bPort) PaneEnvOfPID(pid int) map[string]string {
	if paneEnvOfPID == nil {
		return nil
	}
	return paneEnvOfPID(pid)
}
func (a bgw9bPort) EnginePaneRefs(env map[string]string) []string {
	return claude.EnginePaneRefs(env, a.n.envPane, bgw9bEngineNames())
}
func (a bgw9bPort) HostKindEnabled(kind string) bool {
	return kind != "" && a.n.hosts != nil && a.n.hosts.Get(kind) != nil
}
func (a bgw9bPort) HostPaneReadable(pane string) bool {
	if a.n.hosts == nil {
		return false
	}
	h, _ := a.n.hosts.Pane(pane)
	return h != nil && drivesScreen(h)
}
func (a bgw9bPort) AgentPane(id string) (string, bool, bool) {
	ag, ok := a.n.agent(id)
	return ag.PaneID, ag.Agent == "claude", ok
}
func (a bgw9bPort) PaneCaller(pane string) string { return a.n.paneCaller(pane) }
func (a bgw9bPort) PanePID(pane string) int {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	return a.n.panePIDs[pane].pid
}
func (a bgw9bPort) ClaudeAgentInRefs(refs []string) bool {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	for _, agents := range a.n.hostBook.AllAgents() {
		for _, ag := range agents {
			if ag.Agent == "claude" && slices.Contains(refs, ag.PaneID) {
				return true
			}
		}
	}
	return false
}
func (a bgw9bPort) GraceObserve(pid int, start string, now time.Time, grace, forget time.Duration) bool {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	if a.n.paneClaudes == nil {
		a.n.paneClaudes = map[int]paneClaudeSeen{}
	}
	return claude.ObservePaneGrace(a.n.paneClaudes, pid, start, now, grace, forget)
}
func (a bgw9bPort) LastPane(id string) string {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	return a.n.panes.LastPane(id)
}
func (a bgw9bPort) PaneAgentMaps(id string) (current, otherSession, otherRuntime map[string]bool) {
	current, otherSession, otherRuntime = map[string]bool{}, map[string]bool{}, map[string]bool{}
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	for _, agents := range a.n.hostBook.AllAgents() {
		for _, ag := range agents {
			if ag.PaneID == "" {
				continue
			}
			if sid := ag.SessionID(); sid != "" && sid != id {
				if ag.Agent != "claude" {
					otherRuntime[ag.PaneID] = true
				}
				otherSession[ag.PaneID] = true
				continue
			}
			if ag.Agent == "claude" {
				current[ag.PaneID] = true
			}
		}
	}
	return current, otherSession, otherRuntime
}

func (a bgw9bPort) ReadVisiblePane(ctx context.Context, pane string) (string, error) {
	return a.n.readPane(ctx, pane, "visible", 60)
}
func (a bgw9bPort) MetaNow(path string, st os.FileInfo) claude.BgMetaView {
	return a.n.metaNow(path, st)
}
func (a bgw9bPort) ProcessArgv(pid int) ([]string, error) { return processArgv(pid) }
func (a bgw9bPort) Home() string                          { return a.n.home }
func (a bgw9bPort) SourceDeliveryMode(ctx context.Context) string {
	mode, _ := ctx.Value(sourceDeliveryKey{}).(string)
	return mode
}

func (a bgw9bPort) SaveImages(images []proto.Image) ([]string, error) {
	return a.n.saveImages(images)
}
func (a bgw9bPort) TranscriptPath(id string) string { return a.n.transcriptPath(id) }
func (a bgw9bPort) PendingOutsideAsk(c claude.BgProc) bool {
	return a.n.pendingOutsideAsk(bgw9bFromProc(c)) != nil
}
func (a bgw9bPort) HasOwnerDelivery(ctx context.Context) bool { return ownerDeliveryOf(ctx) != nil }
func (a bgw9bPort) SetOwnerDelivery(ctx context.Context, userInput bool, reason string) {
	o := ownerDeliveryOf(ctx)
	if o == nil {
		return
	}
	if userInput {
		o.as, o.reason = deliveredUserInput, ""
		return
	}
	o.as, o.reason = deliveredRelayed, reason
}
func (a bgw9bPort) CcPluginSend(ctx context.Context, c claude.BgProc, id, text string) (bool, string) {
	return a.n.ccPluginSend(ctx, bgw9bFromProc(c), id, text)
}
func (a bgw9bPort) CcPluginInterrupt(ctx context.Context, c claude.BgProc, id string) bool {
	return a.n.ccPluginInterrupt(ctx, bgw9bFromProc(c), id)
}
func (a bgw9bPort) MarkSendQueued(ctx context.Context) { markSendQueued(ctx) }
func (a bgw9bPort) RelayExecutable() string            { return peer.QuotedExecutable(a.n.bin, a.n.exe) }
func (a bgw9bPort) PeerSendAt(ctx context.Context, p peer.Peer, id, text, priority string) error {
	return peerSendAt(ctx, p, id, text, priority)
}
func (a bgw9bPort) AddHeldSend(ctx context.Context, id, text string, offset int64, at time.Time) {
	path := a.n.transcriptPath(id)
	cause, held := peer.HeldNotice(path, offset)
	a.n.heldSends.add(id, text, peer.RelayFromOf(ctx), cause, held, at, offset)
}

func (a bgw9bPort) SetOutsideListed(listed map[string]bool) {
	a.n.mu.Lock()
	if len(listed) == 0 {
		a.n.outsideListed = nil
	} else {
		a.n.outsideListed = listed
	}
	a.n.mu.Unlock()
}
func (a bgw9bPort) SkipBlockedHerdrSession(id, sess string) bool {
	if !a.n.herdrSessionBlocked(sess) || a.n.isAssistantSessionIn(id, a.pass) || a.n.keptSessions()[id] {
		return false
	}
	a.n.noteHerdrSessionID(id, sess)
	return true
}
func (a bgw9bPort) TranscriptPathIn(id string) string { return a.n.transcriptPathIn(id, a.pass) }
func (a bgw9bPort) PassStat(path string) (os.FileInfo, error) {
	return a.pass.stat(path)
}
func (a bgw9bPort) Meta(path string, st os.FileInfo) claude.BgMetaView {
	return a.n.meta(path, st)
}
func (a bgw9bPort) ReadDesktopIndex() desktop.ClaudeDesktopIndex {
	return desktop.ReadIndex(a.n.home)
}
func (a bgw9bPort) DesktopTurnUnread(id string, idx desktop.ClaudeDesktopIndex) bool {
	return a.n.desktopSeen.TurnUnread(a.n.dir, id, idx, desktop.AttendedNow, func() int64 { return time.Now().UnixMilli() })
}
func (a bgw9bPort) ShownModel(id, model string) string { return a.n.shownModel(id, model) }
func (a bgw9bPort) CcPluginCaps(id string, pid int) claude.BgPluginCaps {
	return claude.NewBgPluginCaps(
		a.n.ccPluginInput(id, pid),
		a.n.ccPluginSettingsCapable(id, pid),
		a.n.ccPluginPermissionsCapable(id, pid),
		a.n.ccPluginClassicPassedOver(id, pid),
		a.n.ccPlugins.interruptCapable(id, pid),
	)
}
func (a bgw9bPort) CanStopOutsideClaude(c claude.BgProc) bool {
	return claude.CanStopOutsideProc(c, takeoverWriterPort{})
}
func (a bgw9bPort) ObservedEffort(id string) (string, int64, int) {
	obs, pid := a.n.ccPlugins.observedEffort(id)
	return obs.Level, obs.AtMS, pid
}
func (a bgw9bPort) DialogOn(id, pane string) string { return a.n.dialogOn(id, pane) }
func (a bgw9bPort) HasActiveCard(id string) bool {
	return a.n.activeAskTable().Active(id) || a.n.ccPlugins.hasActivePermission(id)
}
func (a bgw9bPort) HasOutsideAsk(id string) bool { return a.n.cx.hasOutsideAsk(id) }
func (a bgw9bPort) ReconcileHeldConfirmed(id string, c claude.BgProc, at time.Time) bool {
	if a.n.heldSends.hasRecords(id) {
		a.n.reconcileHeldSends(id, bgw9bFromProc(c))
	}
	return a.n.heldSends.hasConfirmed(id, at)
}
func (a bgw9bPort) SetSessionContext(s *proto.Session, m claude.BgMetaView) {
	a.n.setSessionContext(s, bgw9bMetaOf(m))
}
func (a bgw9bPort) OrcaNote(id, first, path string) { a.n.orcaHeads.note(id, first, path) }
func (a bgw9bPort) CurrentModesWithEffort(id string, m claude.BgMetaView, level string, at time.Time) (string, string) {
	return a.n.currentModesWithEffort(id, bgw9bMetaOf(m), level, at)
}
func (a bgw9bPort) SetBackground(s *proto.Session, m claude.BgMetaView) {
	a.n.setBackground(s, bgw9bMetaOf(m))
}
func (a bgw9bPort) SetBackgroundWait(s *proto.Session) { a.n.setBackgroundWait(s) }
func (a bgw9bPort) SubagentsInPass(id string) []proto.Subagent {
	return a.n.subagentsInPass(id, a.pass)
}
func (a bgw9bPort) DecorateClaudeDesktop(s *proto.Session, idx desktop.ClaudeDesktopIndex, projects map[string]string) {
	a.n.decorateClaudeDesktop(s, idx, projects)
}
func (a bgw9bPort) DecorateIn(s *proto.Session) { a.n.decorateIn(s, a.pass) }

func (n *Node) bgFlow() *claude.BgFlow {
	return claude.NewBgFlow(bgw9bPort{n: n}).WithManagedSettings(
		claudeManagedSettingsFiles(),
		[][]string{claudeManagedSettingsDirs, claudeLinuxManagedSettingsDirs},
	)
}

// bgw9bOutcomeError translates a sink delivery outcome into the node error the
// callers and white-box tests observe, keeping map payload construction here.
func bgw9bOutcomeError(o claude.BgSendOutcome) (bool, error) {
	switch o.Kind() {
	case claude.BgOutcomeOK:
		return o.Handled(), nil
	case claude.BgOutcomeRefusal:
		var data map[string]any
		if o.PidPayload() {
			data = map[string]any{"pid": o.Pid()}
		}
		return true, refusal(o.Code(), o.Message(), data)
	case claude.BgOutcomeUncertain:
		return true, uncertain(o.Err())
	case claude.BgOutcomeHeld:
		b, _ := json.Marshal(map[string]any{"delivered": deliveredUnknown})
		return true, &rpc.Error{Code: peerHeld, Message: peerHeldMsg, Data: b}
	case claude.BgOutcomeUnconfirmed:
		b, _ := json.Marshal(map[string]any{"delivered": deliveredUnknown})
		return true, &rpc.Error{Code: peerUnconfirmed, Message: peerUnconfirmedMsg, Data: b}
	default:
		return o.Handled(), nil
	}
}

// outsideSource is the source a live claude outside Persona's panes lists under.
func (n *Node) outsideSource(c claudeProc) string {
	return n.bgFlow().OutsideSource(bgw9bToProc(c), outsidePaneGrace, paneClaudeForget)
}

// claudeInPane reports whether the claude runs in a pane an enabled engine lists.
func (n *Node) claudeInPane(c claudeProc) bool {
	return n.bgFlow().ClaudeInPane(bgw9bToProc(c), outsidePaneGrace, paneClaudeForget)
}

// claudeSessions lists live claudes outside Persona's panes that are not in seen.
func (n *Node) claudeSessions(procs []claudeProc, seen map[string]bool, livePanes map[string]bool) []proto.Session {
	return n.bgFlow().SessionsIn(bgw9bProcs(procs), nil, seen, livePanes, outsidePaneGrace, paneClaudeForget)
}

// outsidePane is the tmux pane an outside claude runs in, "" when none.
func outsidePane(c claudeProc) string {
	var env map[string]string
	if paneEnvOfPID != nil {
		env = paneEnvOfPID(c.pid)
	}
	return claude.OutsidePane(c.Tmux, env)
}

// outsidePaneOf is the tmux pane a session outside Persona's panes runs in.
func (n *Node) outsidePaneOf(id string) string {
	c, ok := n.outsideClaude(id)
	if !ok {
		return ""
	}
	return outsidePane(c)
}

// outsideClaude is the live claude outside Persona's panes that has id open.
func (n *Node) outsideClaude(id string) (claudeProc, bool) {
	c, ok := n.bgFlow().OutsideClaude(id, outsidePaneGrace, paneClaudeForget)
	if !ok {
		return claudeProc{}, false
	}
	return bgw9bFromProc(c), true
}

// sendOutside sends text to an outside Claude through its plugin or peer inbox.
func (n *Node) sendOutside(ctx context.Context, id, text string, images []proto.Image) (handled bool, err error) {
	return n.sendOutsidePriority(ctx, id, text, images, "")
}

// sendOutsidePriority is sendOutside with an established priority.
func (n *Node) sendOutsidePriority(ctx context.Context, id, text string, images []proto.Image, forced string) (handled bool, err error) {
	return n.sendOutsideOnFlow(ctx, n.bgFlow(), id, text, images, forced)
}

func (n *Node) sendOutsideOnFlow(ctx context.Context, flow *claude.BgFlow, id, text string, images []proto.Image, forced string) (bool, error) {
	if len(images) > 0 {
		text = n.attachOriginalImageNotes(text, images)
	}
	return bgw9bOutcomeError(flow.SendOutsidePriority(
		ctx, id, text, images, forced, peerConfirmWait, outsidePaneGrace, paneClaudeForget,
	))
}

// peerAttest is the from-mode the node states for a message to session id.
func (n *Node) peerAttest(ctx context.Context, c claudeProc, id string) string {
	return n.bgFlow().PeerAttest(ctx, bgw9bToProc(c), id)
}

// peerSessionClass is the classifier without a send context.
func peerSessionClass(n *Node, c claudeProc, id string) string {
	return n.bgFlow().PeerSessionClassAt(context.Background(), bgw9bToProc(c), id)
}

// peerSessionModeAt reads the current permission mode from pane, transcript or argv evidence.
func peerSessionModeAt(ctx context.Context, n *Node, c claudeProc, id string) string {
	return n.bgFlow().PeerSessionModeAt(ctx, bgw9bToProc(c), id)
}

// withComputerWait gives sendOutside somewhere to say the message waits behind a computer-only dialog.
func withComputerWait(ctx context.Context) (context.Context, *bool) {
	return claude.WithComputerWait(ctx)
}

// askTool is Claude Code's question tool.
const askTool = "AskUserQuestion"

func (n *Node) isOutsideListed(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.outsideListed[id]
}

// pokeOutsideSessionsAsync wakes the session watcher and schedules a serialized flush.
func (n *Node) pokeOutsideSessionsAsync() <-chan struct{} {
	if n.events != nil {
		n.events.Poke(true)
	}
	if n.peer == nil || n.botmuxPending() {
		done := make(chan struct{})
		close(done)
		return done
	}
	return n.notifySessionsSoon()
}

// flushOutsideSessions pokes the watcher and waits until the push is written.
func (n *Node) flushOutsideSessions(ctx context.Context) {
	done := n.pokeOutsideSessionsAsync()
	t := time.NewTimer(listPushWait)
	defer t.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-t.C:
	}
}

// interruptOutside stops an outside Claude's turn through its inbox at priority now.
func (n *Node) interruptOutside(ctx context.Context, id string) (handled bool, err error) {
	o := n.bgFlow().InterruptOutside(
		ctx, id, peerConfirmWait, outsidePaneGrace, paneClaudeForget,
	)
	return bgw9bOutcomeError(o)
}

// paneClaudeSeen is the node alias of the sink grace-book entry; the map field
// in node.go keeps this type.
type paneClaudeSeen = claude.PaneGraceSeen

// outsidePaneGrace: how long a claude in an engine pane no engine lists yet is
// left to its engine (a var: tests set it to 0). paneClaudeForget drops stale entries.
var outsidePaneGrace = 5 * time.Second

const paneClaudeForget = time.Minute

// drivenClaudePane is the pane of an enabled engine whose live claude has the
// session id open and Persona can type into.
func (n *Node) drivenClaudePane(id string) (string, bool) {
	return n.bgFlow().DrivenClaudePane(id)
}

// enginePaneRefs are the panes a process's engine pane variables name, as the hosts write PaneIDs.
func (n *Node) enginePaneRefs(env map[string]string) []string {
	return claude.EnginePaneRefs(env, n.envPane, bgw9bEngineNames())
}

const (
	ternPaneEnv = nodeclient.TernPaneEnv
	rexPaneEnv  = nodeclient.RexPaneEnv
)

// tmuxEnv is tmux's own variable in a pane's processes.
const tmuxEnv = "TMUX"

// paneEnvKeys returns the variables read from a process's environment.
func paneEnvKeys() []string {
	return []string{
		herdrPaneEnv, herdrSessionEnv, herdrSocketEnv, herdrCorePaneEnv,
		orcaPaneEnv, orcaLegacyPaneEnv, botmuxPaneEnv, ternPaneEnv, rexPaneEnv,
		tmuxEnv, "CODEX_THREAD_ID",
	}
}
