package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/agysubagent"
	"github.com/nwverse/persona/server/internal/node/agyswarm"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

type agyPaneBinding struct {
	conversation string
	verified     bool
	// verifiedFor caches the exact (herdr, hook) reporter pair that already resolved
	// definitively to this verified binding, avoiding repeated disk probes while subagents run (#32816).
	verifiedFor panebind.RawReports
}

type agyParentSubagentInfo struct {
	file      os.FileInfo
	path      string
	hasInvoke bool
	children  map[string]bool
}

func (n *Node) agyBindEnv(rootFor func(string) string) panebind.Env {
	return panebind.NewEnv(
		rootFor,
		func(dir, parent string) (bool, map[string]bool) {
			info := n.agyParentSubagents(dir, parent)
			return info.hasInvoke, info.children
		},
		agyBrain,
	)
}

// reportedAgyConversation is the conversation herdr's antigravity-cli integration reports for a pane's row. Persona's own
// hooks report too (agyhooks.go): agyReportedLocked is the two together.
func reportedAgyConversation(a host.Agent) string {
	s := a.AgentSession
	if a.Agent == agyAgent && s != nil && (s.Source == "herdr:antigravity_cli" || s.Source == panebind.PresenceSource) &&
		s.Agent == agyAgent && s.Kind == "id" && uuidRe.MatchString(s.Value) {
		return s.Value
	}
	return ""
}

// agyIsClearedLocked reports whether conversation has been excluded on pane by session.clear.
func (n *Node) agyIsClearedLocked(pane, conversation string) bool {
	return conversation != "" && n.agyCleared[pane][conversation]
}

// addAgyClearedLocked records conversation as excluded on pane after session.clear.
func (n *Node) addAgyClearedLocked(pane, conversation string) {
	if pane == "" || conversation == "" {
		return
	}
	if n.agyCleared == nil {
		n.agyCleared = map[string]map[string]bool{}
	}
	set := n.agyCleared[pane]
	if set == nil {
		set = map[string]bool{}
		n.agyCleared[pane] = set
	}
	set[conversation] = true
}

// removeAgyClearedLocked removes conversation from pane's excluded set.
func (n *Node) removeAgyClearedLocked(pane, conversation string) {
	set := n.agyCleared[pane]
	if len(set) == 0 || conversation == "" {
		return
	}
	delete(set, conversation)
	if len(set) == 0 {
		delete(n.agyCleared, pane)
	}
}

// agyClearedCopyLocked returns a snapshot of pane's excluded conversations for lock-free disk probes.
func (n *Node) agyClearedCopyLocked(pane string) map[string]bool {
	set := n.agyCleared[pane]
	if len(set) == 0 {
		return nil
	}
	cp := make(map[string]bool, len(set))
	for k := range set {
		cp[k] = true
	}
	return cp
}

// agyIsSubagentOfCleared reports whether candidate is a subagent of any cleared parent conversation.
// Callers must NOT hold n.mu (may probe transcripts on disk).
func (n *Node) agyIsSubagentOfCleared(candidate string, cleared map[string]bool) bool {
	return n.agyBindEnv(n.agyRootFor).IsSubagentOfCleared(candidate, cleared)
}

// agyHerdrReportedLocked returns the host-reported Antigravity conversation for a, suppressing any
// previous conversation excluded by session.clear (n.agyCleared).
func (n *Node) agyHerdrReportedLocked(a host.Agent) string {
	conv := reportedAgyConversation(a)
	if n.agyIsClearedLocked(a.PaneID, conv) {
		return ""
	}
	return conv
}

// agyHookReportedLocked returns the hook-reported Antigravity conversation for pane, suppressing any
// previous conversation excluded by session.clear (n.agyCleared).
func (n *Node) agyHookReportedLocked(pane string) string {
	conv := n.agyReports[pane].conversation
	if n.agyIsClearedLocked(pane, conv) {
		return ""
	}
	return conv
}

// agyPaneHasRawLocked reports whether any unfiltered host snapshot (including pre-enrichment host reports)
// or hook report for pane still carries conversation.
func (n *Node) agyPaneHasRawLocked(pane, conversation string) bool {
	if conversation == "" {
		return false
	}
	if n.agyReports[pane].conversation == conversation {
		return true
	}
	for raw := range n.hostBook.AgyRawForPane(pane) {
		if raw == conversation {
			return true
		}
	}
	for _, agents := range n.hostBook.AllAgents() {
		for _, raw := range agents {
			if raw.PaneID == pane && reportedAgyConversation(raw) == conversation {
				return true
			}
		}
	}
	return false
}

// agyReportedLocked is the conversation the pane's agy row has been reported in, by herdr's integration or by
// Persona's own hook (agyhooks.go). The two must agree: when both speak and differ, nothing is known.
func (n *Node) agyReportedLocked(a host.Agent) string {
	if a.Agent != agyAgent {
		return ""
	}
	herdr := n.agyHerdrReportedLocked(a)
	hook := n.agyHookReportedLocked(a.PaneID)
	if herdr != "" && hook != "" && herdr != hook {
		return ""
	}
	return cmp.Or(herdr, hook)
}

// agyReported is agyReportedLocked for a caller that does not hold n.mu.
func (n *Node) agyReported(a host.Agent) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.agyReportedLocked(a)
}

// rawAgyConversationLocked checks the latest raw snapshots of every engine as well as the pane row.
// The row ID is pane-derived. Cwd and previously bound session IDs cannot identify
// a native conversation, and ambiguous reports do not authorize a read or resume.
func (n *Node) rawAgyConversationLocked(id, pane string) string {
	a := n.panes.Agent(id)
	conversation := n.agyReportedLocked(a)
	if conversation == "" || a.PaneID != pane || id != otherSession(a) {
		return ""
	}
	matches := 0
	for _, agents := range n.hostBook.AllAgents() {
		for _, raw := range agents {
			reported := n.agyReportedLocked(raw)
			if raw.PaneID == pane {
				if reported != conversation {
					return ""
				}
				matches++
			} else if n.agyPaneClaimsLocked(raw, conversation) {
				return ""
			}
		}
	}
	if matches != 1 {
		return ""
	}
	return conversation
}

// rawAgyReportsLocked returns the uncontested per-pane (herdr, hook) report pair for id/pane.
// Unlike rawAgyConversationLocked, it preserves a pair where herdr and hook report different
// UUIDs so agyConversation can reconcile parent and built-in subagent reports off-lock (#32816),
// while still rejecting missing rows, duplicate pane entries, and cross-pane contention.
func (n *Node) rawAgyReportsLocked(id, pane string) (panebind.RawReports, bool) {
	a := n.panes.Agent(id)
	if a.Agent != agyAgent || a.PaneID != pane || id != otherSession(a) {
		return panebind.RawReports{}, false
	}
	rep := panebind.NewRawReports(n.agyHerdrReportedLocked(a), n.agyHookReportedLocked(a.PaneID))
	if rep.Herdr() == "" && rep.Hook() == "" {
		return panebind.RawReports{}, false
	}
	matches := 0
	for _, agents := range n.hostBook.AllAgents() {
		for _, raw := range agents {
			if raw.PaneID == pane {
				if raw.Agent != agyAgent ||
					n.agyHerdrReportedLocked(raw) != rep.Herdr() ||
					n.agyHookReportedLocked(raw.PaneID) != rep.Hook() {
					return panebind.RawReports{}, false
				}
				matches++
			} else {
				if rep.Herdr() != "" && n.agyPaneClaimsLocked(raw, rep.Herdr()) {
					return panebind.RawReports{}, false
				}
				if rep.Hook() != "" && rep.Hook() != rep.Herdr() && n.agyPaneClaimsLocked(raw, rep.Hook()) {
					return panebind.RawReports{}, false
				}
			}
		}
	}
	if matches != 1 {
		return panebind.RawReports{}, false
	}
	return rep, true
}

func (n *Node) agyConversationClaimedElsewhereLocked(pane, conversation string) bool {
	for _, agents := range n.hostBook.AllAgents() {
		for _, raw := range agents {
			if raw.PaneID != pane && n.agyPaneClaimsLocked(raw, conversation) {
				return true
			}
		}
	}
	return false
}

// A disagreement invalidates the reporting pane's own identity. Both reports still count against other panes so
// neither conversation is exposed while ownership is contested. Cleared conversations for this pane are ignored.
func (n *Node) agyPaneClaimsLocked(a host.Agent, conversation string) bool {
	return a.Agent == agyAgent && (n.agyHerdrReportedLocked(a) == conversation ||
		n.agyHookReportedLocked(a.PaneID) == conversation)
}

func agySubagentSteps(steps []agyStep) []agysubagent.Step {
	out := make([]agysubagent.Step, len(steps))
	for i, s := range steps {
		var calls []*agysubagent.ToolCall
		if len(s.ToolCalls()) > 0 {
			calls = make([]*agysubagent.ToolCall, len(s.ToolCalls()))
			for k, tc := range s.ToolCalls() {
				if tc != nil {
					calls[k] = agysubagent.NewToolCall(tc.Name(), tc.Args())
				}
			}
		}
		out[i] = agysubagent.NewStep(s.Seq(), s.Index(), s.Type(), s.Status(), s.CreatedAt(), s.UpdatedAt(), s.Content(), s.Error(), s.Key(), slices.Contains(s.TruncatedFields(), "content"), calls)
	}
	return out
}

func extractAgyParentSubagents(root *os.Root, raw []byte, parent string) (bool, map[string]bool) {
	if !bytes.Contains(raw, []byte("invoke_subagent")) && !bytes.Contains(raw, []byte("send_message")) && !bytes.Contains(raw, []byte("manage_subagents")) {
		return false, nil
	}
	res := agysubagent.Extract(parent, agySubagentSteps(parseAgyStepsMeta(raw, parent)), agysubagent.ExternalReader(root), time.Time{})
	return res.HasInvoke(), res.Children()
}

func (n *Node) agyParentSubagents(dir, parent string) agyParentSubagentInfo {
	info := agy.PaneParentSubagents(n.paneFSMDeps(), dir, parent)
	return agyParentSubagentInfo{
		file:      info.File,
		path:      info.Path,
		hasInvoke: info.HasInvoke,
		children:  info.Children,
	}
}

// paneFSMDeps binds the node-owned state, locks and helpers the extracted
// agy pane state machine needs. Closures read live Node fields, preserving the
// exact lock boundaries of the historical bodies.
func (n *Node) paneFSMDeps() agy.PaneFSMDeps {
	return agy.PaneFSMDeps{
		Lock:   n.mu.Lock,
		Unlock: n.mu.Unlock,

		Conversation:     n.agyConversation,
		RawReportsLocked: n.rawAgyReportsLocked,
		BoundGet: func(pane string) agy.PaneBinding {
			b := n.agyBound[pane]
			return agy.PaneBinding{Conversation: b.conversation, Verified: b.verified, VerifiedFor: b.verifiedFor}
		},
		BoundDelete: func(pane string) { delete(n.agyBound, pane) },
		BoundSet: func(pane string, b agy.PaneBinding) {
			if n.agyBound == nil {
				n.agyBound = map[string]agyPaneBinding{}
			}
			n.agyBound[pane] = agyPaneBinding{conversation: b.Conversation, verified: b.Verified, verifiedFor: b.VerifiedFor}
		},
		ClaimedElsewhereLocked: n.agyConversationClaimedElsewhereLocked,
		IsClearedLocked:        n.agyIsClearedLocked,
		ClearedCopyLocked:      n.agyClearedCopyLocked,
		ClearedSetLocked:       func(pane string) map[string]bool { return n.agyCleared[pane] },
		ReconcileReports: func(rep panebind.RawReports, bound panebind.Binding, cleared map[string]bool) (panebind.Binding, string, bool) {
			return n.agyBindEnv(n.agyRootFor).ReconcileReports(rep, bound, cleared)
		},
		MarkShown: func(id, conversation string) {
			if n.agyShown == nil {
				n.agyShown = make(map[string]agyShown)
			}
			n.agyShown[id] = panebind.NewShownPane(conversation, time.Now())
		},

		RootFor:      n.agyRootFor,
		Brain:        agyBrain,
		Read:         n.agyRead,
		StepsHistory: agyStepsHistory,

		EchoItems: n.agyEchoItems,

		BaselineFor: func(id string) (string, map[int][32]byte, bool, bool) {
			b, ok := n.agyWatchBaselineFor(id)
			return b.history, b.stepHashes, b.fromWatch, ok
		},
		BaselineRecord: n.agyRecordWatchBaseline,

		Peer: func() agy.PaneNotifier {
			if n.peer == nil {
				return nil
			}
			return n.peer
		},
		NotifySessionItems: func(ctx context.Context, id string, items []proto.Item, span transcript.Span) error {
			if n.peer == nil {
				return nil
			}
			return n.peer.NotifyContext(ctx, "session.items", withSpan(map[string]any{"session_id": id, "items": nonNil(items)}, span, true))
		},
		AttachUses:     n.toolViews.attachWithUses,
		AttachUsesLazy: n.toolViews.attachWithUsesLazy,
		ItemSize:       itemSize,

		WatchAgy: func(ctx context.Context, id, pane, fixedConv string, since int, clientHistory string) {
			n.watchAgy(rpc.ConnContext(ctx), id, pane, fixedConv, since, clientHistory)
		},
		OKResult: okResult,

		MediaImage: func(media agyMedia, brain *os.Root) (*proto.Image, error) {
			return agytranscript.MediaImage(media, brain, openNoBlock, openKnowledgeFile)
		},
		ReadVisualization: secgate.ReadAgyBrain,
		ReadFile:          agyReadFile,
		ToolOutput:        agyToolOutput,
		ServeNavigation: func(ctx context.Context, h agyHistory, method string, raw json.RawMessage) (any, error) {
			return serveSessionNavigation(ctx, agyNavHistory{h: h}, method, raw)
		},
		WrapPage: agyWrapPanePage,

		ParentSubsGet: func(key string) (agy.PaneParentSubagentInfo, bool) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.agyParentSubs == nil {
				return agy.PaneParentSubagentInfo{}, false
			}
			cached, ok := n.agyParentSubs.get(key)
			return agy.PaneParentSubagentInfo{
				File:      cached.file,
				Path:      cached.path,
				HasInvoke: cached.hasInvoke,
				Children:  cached.children,
			}, ok
		},
		ParentSubsPut: func(key string, info agy.PaneParentSubagentInfo) {
			n.mu.Lock()
			defer n.mu.Unlock()
			if n.agyParentSubs == nil {
				n.agyParentSubs = newLRU[string, agyParentSubagentInfo](256)
			}
			n.agyParentSubs.put(key, agyParentSubagentInfo{
				file:      info.File,
				path:      info.Path,
				hasInvoke: info.HasInvoke,
				children:  info.Children,
			})
		},
		ExtractParentSubagents: extractAgyParentSubagents,
		ValidUUID:              uuidRe.MatchString,
		SameFile:               sameAgyFile,
	}
}

// agyConversation resolves the pane's active parent agy conversation while ignoring
// built-in subagent conversation IDs reported via inherited HERDR_PANE_ID hooks (#13336, #32816).
func (n *Node) agyConversation(id, pane string) string {
	return agy.PaneConversation(n.paneFSMDeps(), id, pane)
}

type agyWatch struct {
	pane, fixedConv, history, clientHistory, conversation string
	since                                                 int
	file                                                  *agyPaneFiles
	stepHashes                                            map[int][32]byte
}

type agyWatchBaseline struct {
	history    string
	stepHashes map[int][32]byte
	fromWatch  bool
}

func (n *Node) agyWatchBaselineFor(id string) (agyWatchBaseline, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyWatchHashes == nil {
		return agyWatchBaseline{}, false
	}
	return n.agyWatchHashes.get(id)
}

func (n *Node) agyRecordWatchBaseline(id, history string, hashes map[int][32]byte, fromWatch bool) {
	if history == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agyWatchHashes == nil {
		n.agyWatchHashes = newLRU[string, agyWatchBaseline](256)
	}
	if !fromWatch {
		if cur, ok := n.agyWatchHashes.get(id); ok && cur.fromWatch && cur.history == history {
			return
		}
	}
	n.agyWatchHashes.put(id, agyWatchBaseline{
		history:    history,
		stepHashes: hashes,
		fromWatch:  fromWatch,
	})
}

func sameAgyFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime() == b.ModTime()
}

// agyPageParams is the node-side name for the extracted history pager parameters;
// the wire tags live on the agy package record.
type agyPageParams = agy.PanePageParams

func agyLightItems(items []proto.Item) []proto.Item {
	return agy.PaneLightItems(items)
}

func agyIndex(items []proto.Item, seq int) int {
	return panebind.Index(items, seq)
}

func agyAfter(items []proto.Item, seq int) int {
	return panebind.After(items, seq)
}

// agyWrapPanePage assembles the node-owned untyped span payload for a typed
// pane page result. User-input index replies pass through verbatim.
func agyWrapPanePage(page agy.PanePage) any {
	if page.Result != nil {
		return page.Result
	}
	m := map[string]any{"items": page.Items}
	if page.More != nil {
		m["more"] = *page.More
	}
	if page.HasMore != nil {
		m["has_more"] = *page.HasMore
	}
	if page.MoreAfter != nil {
		m["more_after"] = *page.MoreAfter
	}
	return withSpan(m, page.Span, page.Continues)
}

func agyHistoryPageWith(h agyHistory, p agyPageParams, id string, tv *toolViewTracker) any {
	return agyHistoryPageWithRoot(h, nil, p, id, tv)
}

func agyHistoryPageWithRoot(h agyHistory, root *os.Root, p agyPageParams, id string, tv *toolViewTracker) any {
	page := agy.PaneHistoryPage(agy.PaneFSMDeps{
		AttachUses:     tv.attachWithUses,
		AttachUsesLazy: tv.attachWithUsesLazy,
	}, h, root, p, id)
	return agyWrapPanePage(page)
}

// agyEchoBase returns the current agy pane transcript sequence before a send is typed so echo matching only claims
// USER_INPUT records written after this send.
func (n *Node) agyEchoBase(id, pane string) echoAfter {
	base := agy.PaneResolveEchoBase(n.paneFSMDeps(), id, pane)
	return echoAfter{seq: base.Seq, in: echoInTranscript, history: base.History}
}

// agyEchoItems matches expected sends against a real agy pane transcript (never placeholder agyNotice items) and
// tags matched lines with their client_msg_id and message source.
func (n *Node) agyEchoItems(id string, items []proto.Item) []proto.Item {
	if !n.echoes.known(id) || len(items) == 0 {
		return items
	}
	if from, ok := n.echoes.waitingFrom(id, echoInTranscript); ok {
		start := agyAfter(items, from)
		if start < len(items) {
			for _, r := range n.echoes.match(id, echoInTranscript, items[start:]) {
				n.notifyEcho(r)
			}
		}
	}
	return n.echoes.tag(id, echoInTranscript, items)
}

func (n *Node) agySubagentCall(ctx context.Context, method, id string, raw json.RawMessage) (any, error, bool) {
	parent, sub, ok := agysubagent.SplitID(id)
	if !ok {
		return nil, nil, false
	}
	var parentConv string
	if a, live := n.agent(parent); live && a.Agent == agyAgent {
		parentConv = n.agyConversation(parent, a.PaneID)
	} else if conv, isAgy := n.agyAnyConversationID(parent); isAgy {
		parentConv = conv
	} else {
		if method == "session.unwatch" {
			n.mu.Lock()
			w := n.watches[id]
			isAgyWatch := w != nil && w.agy != nil
			n.mu.Unlock()
			if isAgyWatch {
				n.unwatch(id)
				return okResult(nil), nil, true
			}
		}
		return nil, nil, false
	}
	if method == "session.unwatch" {
		n.unwatch(id)
		return okResult(nil), nil, true
	}
	switch method {
	case "session.info", proto.MethodSessionSwarm, "session.items", "session.item", "session.image", "session.visualization", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	if parentConv == "" || !n.agyParentSubagents(n.agyRootFor(parentConv), parentConv).children[sub] {
		return nil, &rpc.Error{Code: codeNotFound, Message: "subagent not found"}, true
	}
	if method == proto.MethodSessionSwarm {
		q, err := agyswarm.ParseRPCQuery(raw)
		if err != nil {
			return nil, err, true
		}
		return n.agySwarmBoardFor(nil, id, sub, "", n.agyRootFor(sub), q), nil, true
	}
	if method == "session.info" {
		info := map[string]any{"session_id": id, "agent": agyAgent, "is_subagent": true, "parent_session_id": parent}
		if u, ok := n.agyTranscriptMeta(sub); ok {
			if u.Model() != "" {
				info["model"] = u.Model()
			}
			info["turns"], info["context_tokens"], info["output_tokens"] = u.Turns(), u.ContextTokens(), u.OutputTokens()
		}
		return info, nil, true
	}
	return n.agyServeConversation(ctx, method, id, "", sub, raw)
}

func (n *Node) agyPaneCall(ctx context.Context, method, id, pane string, raw json.RawMessage) (any, error, bool) {
	switch method {
	case "session.unwatch":
		n.unwatch(id)
		return okResult(nil), nil, true
	case "session.info":
		return n.agyPaneSessionInfo(id, pane), nil, true
	case proto.MethodSessionSwarm:
		res, err := n.sessionSwarm(ctx, id, raw)
		return res, err, true
	case "session.items", "session.item", "session.image", "session.visualization", "session.watch", proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
	default:
		return nil, nil, false
	}
	return n.agyServeConversation(ctx, method, id, pane, "", raw)
}

func (n *Node) agyServeConversation(ctx context.Context, method, id, pane, fixedConv string, raw json.RawMessage) (any, error, bool) {
	return agy.PaneServeConversation(n.paneFSMDeps(), ctx, method, id, pane, fixedConv, raw)
}

func (n *Node) agyPaneSessionInfo(id, pane string) map[string]any {
	info := map[string]any{
		"session_id": id, "agent": agyAgent,
		"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0,
		"usage_unknown": true,
	}
	if a, ok := n.agent(id); ok {
		info["cwd"] = a.Cwd
		if a.Title != "" {
			info["title"] = a.Title
		}
	}
	if st, ok := n.state.get(id); ok {
		if st.Launcher != "" {
			info["launcher"] = st.Launcher
		}
		if st.Model != "" {
			info["model"] = st.Model
		}
		if st.AppMode != "" {
			info["permission_mode"] = st.AppMode
		}
	}
	if conversation := n.agyConversation(id, pane); conversation != "" {
		if workers, summary := n.agySwarmInfoFor(n.agyRootFor(conversation), conversation); len(workers) > 0 || summary != nil {
			if len(workers) > 0 {
				info["swarm_workers"] = workers
			}
			if summary != nil {
				info["swarm"] = summary
			}
		}
		var breakdown *proto.ContextBreakdown
		if runtimeRow, _, ok := n.runtimes.rowOf(agyAgent + "-" + conversation); ok {
			if runtimeRow.Model != "" {
				info["model"] = runtimeRow.Model
			}
			if _, hasTitle := info["title"]; !hasTitle && runtimeRow.Title != "" {
				info["title"] = runtimeRow.Title
			}
			if runtimeRow.Status != "" {
				info["status"] = runtimeRow.Status
			}
			if runtimeRow.State != "" {
				info["state"] = runtimeRow.State
			}
			if _, hasMode := info["permission_mode"]; !hasMode && runtimeRow.PermissionMode != "" {
				info["permission_mode"] = runtimeRow.PermissionMode
			}
			if runtimeRow.Effort != "" {
				info["effort"] = runtimeRow.Effort
			}
			if runtimeRow.ContextTokens > 0 || runtimeRow.OutputTokensValue() > 0 {
				info["context_tokens"] = int(runtimeRow.ContextTokens)
				info["output_tokens"] = int(runtimeRow.OutputTokensValue())
				delete(info, "usage_unknown")
			}
			n.resolveAgyContext(&runtimeRow, conversation)
			breakdown = runtimeRow.ContextBreakdown()
		} else if u, ok := n.agyTranscriptMeta(conversation); ok {
			if u.Model() != "" {
				info["model"] = u.Model()
			}
			info["compactions"] = u.Compactions()
			info["turns"] = u.Turns()
			if u.HasUsage() {
				info["context_tokens"] = u.ContextTokens()
				info["output_tokens"] = u.OutputTokens()
				delete(info, "usage_unknown")
			}
			row := proto.Session{SessionID: id, Model: u.Model()}
			n.setAgyTranscriptContext(&row, u.agyTranscriptUsage)
			breakdown = row.ContextBreakdown()
		}
		if breakdown != nil {
			info["context_breakdown"] = breakdown
		}
	}
	fromTranscript, _ := info["model"].(string)
	if fromTranscript != "" {
		if shown := n.shownModel(id, fromTranscript); shown != "" {
			info["model"] = shown
		}
	} else if shown := n.shownModel(id, ""); shown != "" {
		info["model"] = shown
	}
	shown, _ := info["model"].(string)
	if shown != "" && !agySameModel(shown, fromTranscript) {
		delete(info, "effort")
	}
	n.mu.Lock()
	m, ok := n.modes[id]
	n.mu.Unlock()
	if ok {
		if m.Mode != "" {
			info["permission_mode"] = m.Mode
		}
		if e := agyShownEffort(m, shown, fromTranscript); e != "" {
			info["effort"] = e
		}
	}
	if info["effort"] == nil && shown != "" {
		if e := agyModelEffort(shown); e != "" {
			info["effort"] = e
		}
	}
	return info
}

func (n *Node) watchAgy(parent context.Context, id, pane, fixedConv string, since int, clientHistory string) {
	n.mu.Lock()
	if cur := n.watches[id]; cur != nil {
		n.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	w := &watch{cancel: cancel, ctx: ctx, parent: parent, id: id, agy: &agyWatch{pane: pane, fixedConv: fixedConv, clientHistory: clientHistory, since: since}}
	n.watches[id] = w
	if !n.pumping {
		n.pumping = true
		go n.watchPump()
	}
	n.mu.Unlock()
	context.AfterFunc(ctx, func() { n.watchEnded(w) })
	n.pollAgyPane(w)
	w.armed.Store(true)
}

// pollAgyPane runs one extracted agy watch tick and copies the mutable watch
// state back into the node-owned record. The per-id push lock is held across
// the whole tick (including both state copies), exactly as before extraction,
// so concurrent pump/test ticks never interleave on the watch record.
func (n *Node) pollAgyPane(w *watch) {
	mu := n.pushLock(w.id)
	mu.Lock()
	defer mu.Unlock()
	if w.ctx.Err() != nil {
		return
	}
	a := w.agy
	state := agy.PaneWatchState{
		Pane:          a.pane,
		FixedConv:     a.fixedConv,
		ClientHistory: a.clientHistory,
		Since:         a.since,
		History:       a.history,
		Conversation:  a.conversation,
		File:          a.file,
		StepHashes:    a.stepHashes,
	}
	agy.PanePollWatch(n.paneFSMDeps(), w.id, w.ctx, &state)
	a.pane = state.Pane
	a.fixedConv = state.FixedConv
	a.clientHistory = state.ClientHistory
	a.since = state.Since
	a.history = state.History
	a.conversation = state.Conversation
	a.file = state.File
	a.stepHashes = state.StepHashes
}
