package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func init() {
	nodeRPC(repository.MethodReclaimSharedStore, localRPC((*localws.Service).ReclaimSharedStorage))
	nodeRPC(repository.MethodReclaimOwnedWorktree, localRPC((*localws.Service).ReclaimOwnedWorktree))
	nodeRPC(taskworkspace.LocalSourceMethod, localRPC((*localws.Service).WorkspaceLocalSource))
	nodeRPC(proto.MethodMachineGitStorage, localRPC((*localws.Service).MachineGitStorage))
	nodeRPC("worktree.reclaim", (*Node).WorktreeReclaimRPC)
	nodeRPC("workspace.naming.resolve", localRPC((*localws.Service).ResolveWorkspaceNaming))
	nodeRPC(proto.MethodWorktreeReadTracked, localRPC((*localws.Service).WorktreeReadTracked))
	nodeRPC(repository.MethodRepoMirrorEnsure, localRPC((*localws.Service).RepoMirrorEnsureRPC))
	nodeRPC(repository.MethodRepoMirrorStatus, localRPC((*localws.Service).RepoMirrorStatusRPC))
	nodeRPC(repository.MethodRepoMirrorRemove, localRPC((*localws.Service).RepoMirrorRemoveRPC))
	nodeRPC(repository.MethodRepoMirrorRemoveConfirmed, localRPC((*localws.Service).RepoMirrorRemoveConfirmedRPC))
}

func localRPC[P, R any](call func(*localws.Service, context.Context, P) (R, error)) func(*Node, context.Context, P) (R, error) {
	return func(n *Node, ctx context.Context, p P) (R, error) { return call(n.localWorkspace(), ctx, p) }
}

var processCwdsIn = localws.ProcessCwdInside

// worktreeReclaimParams is worktree.reclaim's request: the worktree's folder and the branch it must be on.
type worktreeReclaimParams struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
}

func (n *Node) WorktreeReclaimRPC(ctx context.Context, p worktreeReclaimParams) (proto.WorktreeReclaimed, error) {
	return n.localWorkspace().WorktreeReclaim(ctx, p.Path, p.Branch)
}

func (n *Node) localWorkspace() *localws.Service {
	return localws.New(&n.workspaceState, n.home, n.dir, n.logger, n.sessionScope != nil, localWorkspaceHost{n})
}

type localWorkspaceHost struct{ n *Node }

func (h localWorkspaceHost) RealPath(path string) (string, error) { return h.n.realPath(path) }
func (h localWorkspaceHost) VisiblePath(path string) string       { return h.n.visiblePath(path) }
func (h localWorkspaceHost) OffLimits(path string) error          { return h.n.offLimits(path) }
func (h localWorkspaceHost) OffLimitsResolved(path string) error  { return h.n.offLimitsResolved(path) }
func (h localWorkspaceHost) GuardRepoPath(root, path string) error {
	return gitopsDeps{n: h.n}.GuardRepoPath(root, path)
}
func (h localWorkspaceHost) GitIdentity(ctx context.Context, path string) (proto.RepositoryIdentity, error) {
	return h.n.gitIdentity(ctx, path)
}
func (h localWorkspaceHost) ProcessBusy(ctx context.Context, path string) (bool, error) {
	return processCwdsIn(ctx, path)
}
func (h localWorkspaceHost) AgentRunningIn(path string) (string, string, bool) {
	return h.n.agentRunningIn(path)
}
func (h localWorkspaceHost) WorkspaceTerminalIn(path string) bool {
	return h.n.workspaceTerminalIn(path)
}
func (h localWorkspaceHost) CheckoutOwner(path string) string { return h.n.checkoutOwner(path) }
func (h localWorkspaceHost) Refresh(ctx context.Context) error {
	return h.n.refreshHostInventory(ctx, true)
}
func (h localWorkspaceHost) RuntimeSessions() []proto.Session {
	return h.n.runtimes.appendSessions(nil)
}
func (h localWorkspaceHost) Sessions(ctx context.Context) []proto.Session {
	return h.n.sessionList(ctx, true)
}

func (h localWorkspaceHost) AgentCwd(ctx context.Context, id, pane string) (string, bool) {
	a, live := h.n.agent(id)
	if !live || a.PaneID != pane {
		return "", false
	}
	return h.n.backendAgentCwd(ctx, a, true), true
}

func (localWorkspaceHost) DesktopLauncher(launcher string) bool {
	return isDesktopLauncher(launcher) || isCodexAppLauncher(launcher)
}

func (localWorkspaceHost) StartFailed(err error) bool { return startFailedForSure(err) }
func (h localWorkspaceHost) LaunchStopped(ctx context.Context, root, id string, confirmed, releasingTask bool) bool {
	return h.n.workspaceLaunchStopped(ctx, root, id, confirmed, releasingTask)
}

func (h localWorkspaceHost) GitCall(ctx context.Context, verb string, params json.RawMessage) (any, error) {
	return h.n.handleMethod(ctx, "git."+verb, params)
}

// Keep the complete session.start reply for the caller. Receipt checks need only the session.
func (h localWorkspaceHost) StartSession(ctx context.Context, params json.RawMessage) (*proto.Session, any, error) {
	var p sessionStartParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, nil, fmt.Errorf("bad params: %w", err)
	}
	ctx, release, err := h.n.prepareSessionStart(ctx, "session.start", &p, params)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	out, err := h.n.startSession(ctx, "session.start", p)
	reply, _ := out.(map[string]any)
	session, _ := reply["session"].(*proto.Session)
	return session, out, err
}

func (h localWorkspaceHost) LocalStatus(ctx context.Context, path string) (proto.WorktreeStatus, error) {
	return h.n.worktreeStatusOn(ctx, "", path, nil, false)
}

func (h localWorkspaceHost) RemoveWorktree(ctx context.Context, path string) (proto.WorktreeRemoved, error) {
	return h.n.worktreeRemove(ctx, "", path, false, false)
}

func (h localWorkspaceHost) WorktreeOpened(ctx context.Context, engine host.Host, c *host.Created) {
	h.n.markWorktreeShell(ctx, engine, c)
	_ = h.n.refreshHosts(ctx, engine)
}

func (localWorkspaceHost) Unsupported(h host.Host) error { return unsupported(h) }
func (localWorkspaceHost) PaneID(pane string) string     { return panePrefix + pane }

func within(path, dir string) bool { return localws.Within(path, dir) }

// Restore directory reporting from the node's existing index, independently
// of the hub version. The index is only needed here, away from inventory polling.
func (n *Node) restoreBackendOrcaStarts(sessions map[string]sessionState) {
	for id, state := range sessions {
		if host.ParsePane(state.Pane).Kind != host.Orca {
			continue
		}
		index, err := n.localWorkspace().BackendSessionIndex(id)
		if err != nil {
			continue
		}
		if info, err := os.Lstat(index); err == nil && info.Mode().IsRegular() {
			state.OrcaBackendWorkspace = true
			sessions[id] = state
		}
	}
}

type launchInventory struct {
	n    *Node
	root string
}

func (n *Node) workspaceLaunchStopped(ctx context.Context, root, id string, confirmedStarted, releasingTask bool) bool {
	e := launchInventory{n, root}
	h, _, known := n.runtimes.belongs(id)
	if !known && !runtimeSessionID(id) {
		return e.terminalLaunchStopped(ctx, id, confirmedStarted, releasingTask)
	}
	if err := n.refreshHostInventory(ctx, true); err != nil && !errors.Is(err, errNoHost) {
		return false
	}
	if _, live := n.agent(id); live || n.runtimeSessionLocallyHeld(id) {
		return false
	}
	if known {
		return e.runtimeLaunchStopped(ctx, h, id, confirmedStarted)
	}
	return e.unregisteredRuntimeLaunchStopped(ctx, id, confirmedStarted)
}

func (e launchInventory) launchMatchesWorkspace(cwd string) bool {
	if cwd == "" {
		return false
	}
	root := e.root
	if managedworkspace.SamePath(cwd, root) {
		return true
	}
	return within(realPath(filepath.Clean(cwd)), realPath(root))
}

func (e launchInventory) runtimeConfirmsStopped(ctx context.Context, h *runtimeConn, id string, stale *proto.Session) bool {
	if h == nil || h.peer == nil {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, runtimeClaimTimeout)
	defer cancel()
	var page struct {
		Closed bool `json:"closed"`
	}
	err := h.peer.Call(cctx, "session.items", map[string]any{"session_id": id, "limit": 1}, &page)
	row, listed := h.row(id)
	if stale != nil {
		// A cached list can outlive session.close across a reconnect. Only an
		// explicit close from the same owner can override an unchanged idle row.
		owner, _, _ := e.n.runtimes.belongs(id)
		return err == nil && page.Closed && owner == h && listed && !row.Starting &&
			row.Status == stale.Status && row.Cwd == stale.Cwd && row.Rev == stale.Rev &&
			row.UpdatedAt.Equal(stale.UpdatedAt) && !e.n.runtimeSessionLocallyHeld(id)
	}
	return !listed && (rpcCode(err) == codeNotFound || err == nil && page.Closed)
}

func (e launchInventory) runtimeLaunchStopped(ctx context.Context, h *runtimeConn, id string, confirmedStarted bool) bool {
	if h == nil {
		return false
	}
	n := e.n
	if row, ok := h.row(id); ok {
		if row.Starting || !e.launchMatchesWorkspace(row.Cwd) {
			return false
		}
		if row.Status == proto.StatusInterrupted {
			return true
		}
		if row.Archived && row.Status != proto.StatusWorking && row.Status != proto.StatusBlocked {
			return true
		}
		if row.Status == proto.StatusIdle || row.Status == proto.StatusDone {
			return h.isClosed(id) || e.runtimeConfirmsStopped(ctx, h, id, &row)
		}
		if row.Status != proto.StatusOffline {
			return false
		}
		if row.Archived || row.StartError != "" || row.ReadOnlyReason == stoppedReason || n.stopCause(id) != proto.StopUnknown {
			return true
		}
		cause, hasCause := h.stopCause(id)
		return hasCause && cause != proto.StopUnknown || e.runtimeConfirmsStopped(ctx, h, id, &row)
	}
	if !h.listedSessions() && !h.isClosed(id) {
		return false
	}
	if cause, hasCause := h.stopCause(id); hasCause && cause != proto.StopUnknown {
		return true
	}
	if n.stopCause(id) != proto.StopUnknown {
		return true
	}
	if !confirmedStarted || !e.runtimeConfirmsStopped(ctx, h, id, nil) {
		return false
	}
	return !n.runtimeSessionLocallyHeld(id)
}

func (e launchInventory) unregisteredRuntimeLaunchStopped(ctx context.Context, id string, confirmedStarted bool) bool {
	n := e.n
	if _, starting := n.companionStarting(id); starting {
		return false
	}
	if _, pending := n.runtimes.unlistedRuntimeByPrefix(id); pending {
		return false
	}
	if n.stopCause(id) != proto.StopUnknown {
		return true
	}
	if !confirmedStarted {
		return false
	}
	conns := n.runtimes.listedByPrefix(id)
	if len(conns) == 0 {
		return false
	}
	for _, h := range conns {
		if _, ok := h.row(id); ok {
			return e.runtimeLaunchStopped(ctx, h, id, confirmedStarted)
		}
		if !e.runtimeConfirmsStopped(ctx, h, id, nil) {
			return false
		}
	}
	return !n.runtimeSessionLocallyHeld(id)
}

func (e launchInventory) terminalLaunchStopped(ctx context.Context, id string, confirmedStarted, releasingTask bool) bool {
	n := e.n
	if err := n.refreshHostInventory(ctx, true); err != nil {
		return false
	}
	var stoppedAt int64
	if st, ok := n.state.get(id); ok && st.StopCause != proto.StopUnknown {
		stoppedAt = st.StopCauseAt
	}
	held, recent := n.startingSessionAfter(id, stoppedAt)
	if n.restarting(id) || held {
		return false
	}
	if n.stopCause(id) != proto.StopUnknown {
		return !recent
	}
	for _, s := range n.sessionList(ctx, false) {
		if s.SessionID != id {
			continue
		}
		if s.Starting || !e.launchMatchesWorkspace(s.Cwd) {
			return false
		}
		// A short stage can finish inside the initial start window. Require the
		// recorded session, stopped history and a fresh check for another writer.
		if recent {
			return releasingTask && confirmedStarted && s.SourceKind == "codex_history" && s.Status == proto.StatusOffline &&
				s.ReadOnlyReason == stoppedReason && n.execution().ObserveIdle(ctx, id, func(ctx context.Context) bool {
				src, ok := n.codexSource(id)
				if !ok || n.resumePending(id) || !n.codexThreadUnheld(ctx, id, src) {
					return false
				}
				held, _ := n.startingSessionAfter(id, stoppedAt)
				return !held && !n.restarting(id) && n.recordsLoaded() &&
					!n.uncertainResumes.settling(id, time.Now()) && !n.resumePending(id) && n.codexResumable(ctx, id)
			})
		}
		if s.Status == proto.StatusInterrupted {
			return true
		}
		return s.Status == proto.StatusOffline && (s.ReadOnlyReason == stoppedReason || s.Archived || s.StartError != "" ||
			s.SourceKind == "codex_app_server" && !n.codexLoaded(id) && !n.startingSession(id) && !n.restarting(id))
	}
	if recent || !confirmedStarted || !n.recordsLoaded() || n.startingSession(id) ||
		n.runtimes.transcriptOf(id) != "" || n.desktopSession(id) {
		return false
	}
	f, err := n.file(id)
	if err == nil {
		n.refresh(id, f)
		cwd := f.Meta().Cwd
		if cwd == "" && n.state != nil {
			if st, ok := n.state.get(id); ok {
				cwd = st.Cwd
			}
		}
		return e.launchMatchesWorkspace(cwd)
	}
	if _, ok := n.codexSource(id); ok {
		return false
	}
	var missing noTranscript
	if !errors.As(err, &missing) {
		return false
	}
	switch n.readReason(id, missing.id) {
	case proto.NotFoundUnknownSession:
		return true
	case proto.NotFoundNoTranscript:
		if n.state != nil {
			if st, ok := n.state.get(id); ok && !st.StartedAt.IsZero() && (st.Cwd == "" || e.launchMatchesWorkspace(st.Cwd)) {
				return true
			}
		}
	}
	return false
}

func (n *Node) workspaceTerminalIn(root string) bool {
	root = realPath(root)
	var paths []string
	n.mu.Lock()
	for _, layout := range n.hostBook.Layouts() {
		for pane := range layout.Panes() {
			if pane.PaneID != "" {
				paths = append(paths, pane.Cwd, pane.ForegroundCwd)
			}
		}
	}
	n.mu.Unlock()
	for _, path := range paths {
		if path != "" && within(realPath(path), root) {
			return true
		}
	}
	return false
}

func (n *Node) checkoutOwner(at string) string {
	id, _, name := n.workspaceAgent(at)
	if name != "" {
		return name + " (" + id + ")"
	}
	return id
}
