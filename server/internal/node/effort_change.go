package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func (n *Node) terminalModesRow(s *proto.Session, m quickMeta) {
	confirmed, at := n.switches().ProjectEffort(s)
	s.PermissionMode, s.Effort = n.currentModesWithEffort(s.SessionID, m, confirmed, at)
}
func (n *Node) wakeEffortChange(s *proto.Session) { n.terminalEdits().WakeEffortChange(s) }
func (n *Node) tryEffortChange(id string)         { n.terminalEdits().TryEffortChange(id) }
func (d updateDeps) ModelArg(launcher, model string) string {
	return d.n.claudeModelArg(launcher, model)
}
func (d updateDeps) ManagedLauncher(launcher string) (proto.ManagedLauncher, bool) {
	return d.n.managedLauncher(launcher)
}
func (d updateDeps) CachedModels(launcher string) (proto.LauncherModels, bool) {
	return d.n.cachedLauncherModels(launcher, "claude")
}
func (d updateDeps) ProcessEffort(pid int) string {
	return managedLauncherProcessEnv(pid)[assistantEffortEnv]
}
func (d updateDeps) CheckEffortPane(ctx context.Context, pane string) error {
	return d.n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true, boxByCaller: true})
}
func (d updateDeps) StrayPicker(ctx context.Context, pane string) (bool, error) {
	return d.n.strayEffortPicker(ctx, pane)
}
func (d updateDeps) ConfirmModelEffort(id, effort string) {
	n := d.n
	if n.state != nil {
		n.state.confirmModelEffort(id, effort)
	}
	if serving := n.switches().serving(); serving != nil && serving != n {
		serving.notifySessionsSoon()
	}
}

func (d updateDeps) NotifyEffortChange() {
	n := d.n
	if serving := n.switches().serving(); serving != nil {
		serving.notifySessionsSoon()
	} else {
		n.notifySessionsSoon()
	}
}

// The terminal's mode controls can look blocked to herdr while the node drives them.
func (n *Node) driveModes(id string) func() {
	n.mu.Lock()
	n.driving[id] = true
	n.mu.Unlock()
	return func() {
		n.mu.Lock()
		delete(n.driving, id)
		n.mu.Unlock()
	}
}

func (d updateDeps) DriveEffort(ctx context.Context, id, pane, effort string) error {
	n := d.n
	defer n.driveModes(id)()
	return n.tuiSetEffort(ctx, pane, effort)
}

// paneDialogRefusal is the dialog_open refusal for a change pane's agent is blocked from: the dialog's first line when
// the screen shows one, the bare refusal when it cannot be read. Nothing was pressed.
func (d updateDeps) PaneDialogRefusal(ctx context.Context, pane string) error {
	n := d.n
	if s, err := n.readPane(ctx, pane, "visible", 60); err == nil && screen.DialogHead(screen.Plain(s)) != "" {
		return dialogRefusal(screen.Plain(s))
	}
	return refusal(screen.DialogOpen, dialogMessage, map[string]any{"delivered": "none"})
}
