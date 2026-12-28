package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/launchhook"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/proto"
)

func readonlyReportArgs(binary string) []string { return readonlyreport.Args(binary) }

func (n *Node) readonlyReportsReasonOn(goos, launcher string, argv []string, mode string, enforced bool) string {
	managed, _ := n.managedLauncher(launcher)
	return readonlyreport.UnavailableReason(goos, codexModeIsReadOnly(mode) || enforced, n.bin,
		codexOnRemote(argv) || n.codexScriptRemote(launcher, argv), codexOnRemote(managed.Args), launchhook.Configured(os.Environ()))
}

func (n *Node) readonlyRegistryLocked() *readonlyreport.Registry {
	if n.readonlyReports == nil {
		n.readonlyReports = readonlyreport.New()
	}
	return n.readonlyReports
}

// paneGrants is the grant registry as the pane book takes it: made when the book first binds or ends a grant, not on
// every hook, since a node that never made one answers an old token differently.
type paneGrants func() *readonlyreport.Registry

func (n *Node) paneGrantsLocked() paneGrants { return n.readonlyRegistryLocked }

func (g paneGrants) Bind(token, pane, session string, waiting bool) bool {
	return g().Bind(token, pane, session, waiting)
}
func (g paneGrants) RebindPane(pane, from, to string) { g().RebindPane(pane, from, to) }
func (g paneGrants) RevokePane(pane string)           { g().RevokePane(pane) }

func (n *Node) readonlyRegistry() *readonlyreport.Registry {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.readonlyRegistryLocked()
}

func (n *Node) codexPublicForPane(pane, raw string) string {
	return readonlyreport.CodexPanePublicID(pane, raw, n.codices == nil, n.legacyCodexHome(), n.home, n.codexPaneHome, func(id string) (string, string, bool) { src, ok := n.codexSource(id); return src.home, src.thread, ok }, n.codexPublicID, n.codexRolloutHomes, func(home, raw string) bool { return rolloutPath(home, raw) != "" })
}

func (n *Node) readonlyPresenceLocked() readonlyreport.Presence {
	waiting, starting := n.panes.Counts()
	return readonlyreport.BuildPresenceWithWaiting(n.panes.Session, n.panes.AgentsSnapshot(), n.panes.Starting, func(pane string) string { return n.panes.Wait(pane).ID() }, false).WithNodeReadiness(n.state != nil && n.state.isLoading(), n.stateReady, n.hostBook.CommittedGen(),
		waiting, starting, n.hostBook.AgentsMapClone(), n.hosts)
}

// codexSessionOf is the public ID of the session a Codex row runs. It locks the Codex registry and may look for files.
func (n *Node) codexSessionOf(id string, a host.Agent) string {
	return readonlyreport.ResolveCodexSession(id, a, func(pub, raw string) bool { src, ok := n.codexSource(pub); return ok && src.thread == raw }, n.codexPublicForPane)
}

// resolveCodexRows resolves the rows a sweep is about to judge grants by, before the sweep's caller takes n.mu. rows nil
// is the live ones.
func (n *Node) resolveCodexRows(rows map[string]host.Agent) readonlyreport.CodexSessions {
	n.mu.Lock()
	reg := n.readonlyReports
	if rows == nil {
		rows = n.panes.AgentsSnapshot()
	}
	n.mu.Unlock()
	return reg.ResolveCodex(rows, n.codexSessionOf)
}

// issueReadonlyReports sweeps, then issues a grant with n.mu released: that identifies and opens the node's binary.
func (n *Node) issueReadonlyReports() (string, error) {
	resolved := n.resolveCodexRows(nil)
	n.mu.Lock()
	n.revokeExitedReadonlyReportsLocked(resolved)
	reg, bin := n.readonlyRegistryLocked(), n.bin
	n.mu.Unlock()
	return reg.Issue(bin)
}

func (n *Node) bindReadonlyReports(token, pane, session string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.panes.BindGrant(n.paneGrantsLocked(), token, pane, session)
}

func (n *Node) reissueReadonlyReportsFor(ctx context.Context, c net.Conn, req sockRequest) map[string]any {
	if n.guestOrUnloadedAssistantSockCaller(ctx, c) {
		return map[string]any{"error": asideScriptRefusal}
	}
	if refused := n.launchKeyRefusal(req); refused != nil {
		return refused
	}
	var st sessionState
	var ok bool
	if n.state != nil {
		st, ok = n.state.get(req.SessionID)
	}
	argv, _ := n.codexArgv(st.Launcher)
	target := readonlyreport.NewReissueTarget(st.Pane, st.Visitor,
		n.readonlyReportsReasonOn(runtime.GOOS, st.Launcher, argv, st.AppMode, st.DispatchReadonly), n.bin)
	return readonlyreport.HandleHerdrReissue(req.SessionID, n.ownPane(req.Pane), ok, target, n.issueReadonlyReports,
		func(token, pane, session string, grace time.Duration) {
			n.bindPane(pane, session)
			n.readonlyRegistry().BindWithGrace(token, pane, session, false, grace)
		})
}

func (n *Node) releaseReadonlyReports() {
	n.mu.Lock()
	reg := n.readonlyReports
	n.mu.Unlock()
	reg.RevokeAllOwned()
}

// A connection that has ended sweeps nothing: its view is old, and its successor shares the grants (carry.go).
func (n *Node) revokeExitedReadonlyReportsLocked(resolved readonlyreport.CodexSessions) {
	if n.serveCtx == nil || n.serveCtx.Err() == nil {
		n.readonlyReports.Prune(n.readonlyPresenceLocked().WithCodexSessions(resolved))
	}
}

func (n *Node) readonlyReportSocketRPC(ctx context.Context, req sockRequest, peerPID int) any {
	n.mu.Lock()
	reg, bin := n.readonlyReports, n.bin
	n.mu.Unlock()
	if reg == nil || !reg.PeerTrusted(req.ReadonlyReportToken, peerPID, bin, readonlyreport.NodePeer(processExecPath, updateProcessArgv)) {
		return readonlyreport.FailureResult(req.Kind, readonlyreport.PeerRefusalMessage)
	}
	return n.readonlyReportRPC(ctx, req)
}

func (n *Node) readonlyReportRPC(ctx context.Context, req sockRequest) any {
	return readonlyreport.HandleRPC(ctx,
		readonlyreport.NewRPCRequest(req.Kind, req.Name, req.ReadonlyReportToken, req.Args, req.Input, req.Guest, req.OpID),
		readonlyreport.NewHost(
			func(token, kind string) (readonlyreport.GrantView, string, string) {
				n.mu.Lock()
				defer n.mu.Unlock()
				if n.readonlyReports == nil {
					return readonlyreport.GrantView{}, readonlyreport.StatusMissing, "invalid read-only report grant"
				}
				return n.readonlyReports.Access(token, n.readonlyPresenceLocked().WithCodexIdentity(n.codexSessionOf), kind)
			},
			func(token string) { n.readonlyRegistry().MarkVerified(token) },
			func(ctx context.Context, input json.RawMessage, session string, guest bool) (assistantwire.MCPToolsReply, error) {
				params := localext.Query(input, session, false, guest)
				params.ToolSet = assistantwire.ReadonlyReportsToolSet
				return n.discoverMCP(ctx, params)
			},
			func(session string) bool { return n.guestOf(session) != nil },
			func(ctx context.Context, session, pane, opID string, args json.RawMessage, guest bool) any {
				if guest {
					return reportRefused()
				}
				return n.acceptWorkerReport(ctx, session, pane, "", opID, args)
			},
			func(ctx context.Context, name, session string, guest bool, args json.RawMessage) proto.ToolResult {
				var res proto.ToolResult
				tvOwner := n.captureToolViewOwner(session)
				if err := n.peer.Call(ctx, "mcp.call", map[string]any{"name": name, "args": args, "session_id": session, "assistant": false, "guest": guest}, &res); err != nil {
					return proto.TextResult("Persona hub error: "+err.Error(), true)
				}
				n.stripToolViewsForOwner(tvOwner, name, &res)
				return res
			},
		))
}
