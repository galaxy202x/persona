package node

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

var errQueuedModelGone = modelpool.ErrQueuedModelGone
var modelAtRest = modelpool.ModelAtRest

func terminalInputHeld(text string) bool {
	hint, _ := nodekit.SendNowOffer(text)
	return hint != "" || strings.Contains(text, "Press up to edit queued messages") || screen.Choosing(text) || screen.ParseDialog(text) != nil
}

func (updateDeps) TerminalInputHeld(text string) bool { return terminalInputHeld(text) }

type queuedModelRetry struct {
	at, retryAt time.Time
	delay       time.Duration
	status      string
}

func (n *Node) queuedModelOf(id string) *recordwire.QueuedModel {
	if n.state != nil {
		if st, ok := n.state.get(id); ok && st.PendingModel != nil {
			return st.PendingModel
		}
	}
	s := n.switches()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.queuedModels[id]
}

func (n *Node) queuedModelRow(id string) *proto.QueuedModel {
	if q := n.queuedModelOf(id); q != nil && time.Since(q.At) <= switchMaxAge {
		return &q.QueuedModel
	}
	return nil
}

// putQueuedModel is called with typing locked. A new pick replaces a launcher
// switch in the same state write or under the same memory lock.
func (n *Node) putQueuedModel(id string, q *recordwire.QueuedModel) {
	recorded := n.state != nil && n.state.queueModel(id, q)
	s := n.switches()
	s.mu.Lock()
	delete(s.queuedModels, id)
	if !recorded && q != nil {
		if s.queuedModels == nil {
			s.queuedModels = make(map[string]*recordwire.QueuedModel)
		}
		s.queuedModels[id] = q
	}
	if q != nil && q.Error == "" {
		delete(s.pending, id)
	}
	s.mu.Unlock()
}

func (n *Node) clearQueuedModelRetry(id string) {
	s := n.switches()
	s.mu.Lock()
	delete(s.modelRetries, id)
	s.mu.Unlock()
}

func (n *Node) clearQueuedModelMemory(id string) {
	s := n.switches()
	s.mu.Lock()
	delete(s.queuedModels, id)
	delete(s.modelRetries, id)
	s.mu.Unlock()
}

func (n *Node) queuedModelModes(ctx context.Context, id, model, effort string, cancel bool) (any, error) {
	if err := n.state.loaded(ctx); err != nil {
		return nil, err
	}
	defer n.execution().Writes().Take(id)()
	defer n.switches().modesInput.Take(id)()
	result, err := n.terminalEdits().QueueModel(ctx, id, model, effort, cancel)
	if err != nil {
		return nil, err
	}
	if result.Status() == "ok" {
		answer := n.modesAnswer(id, "", result.Applied())
		answer["changed"] = result.Changed()
		return answer, nil
	}
	reply := map[string]any{result.Status(): true}
	if result.Effort() != "" {
		reply["pending_effort"] = result.Effort()
	}
	return reply, nil
}

// atRest checks every list refresh, including rows already at rest when the node
// attached. The input lock also reserves the attempt before starting a goroutine.
func (n *Node) atRest(id, status string) {
	q := n.queuedModelOf(id)
	if q == nil || n.state != nil && n.state.isLoading() {
		return
	}
	expired := time.Since(q.At) > switchMaxAge
	if q.Error != "" && !expired {
		return
	}
	s := n.switches()
	s.mu.Lock()
	retry := s.modelRetries[id]
	if retry.at != q.At {
		retry = queuedModelRetry{at: q.At}
	}
	previous := retry.status
	retry.status = status
	if s.modelRetries == nil {
		s.modelRetries = make(map[string]queuedModelRetry)
	}
	s.modelRetries[id] = retry
	s.mu.Unlock()
	if (previous == proto.StatusWorking || previous == proto.StatusBlocked) &&
		(status == proto.StatusIdle || status == proto.StatusDone) {
		if events, ok := n.watcherSignal(host.ParsePane(q.Pane).Kind); ok {
			events.Poke(true)
		} else {
			n.notifySessionsSoon()
		}
	}
	gone := status == proto.StatusOffline
	if !expired && (n.restarting(id) || n.isDriving(id) || !gone && (!modelAtRest(status) || time.Now().Before(retry.retryAt))) {
		return
	}
	if unlock, ok := n.execution().Writes().TryTake(id); ok {
		parent := n.serveCtx
		if parent == nil {
			parent = context.Background()
		}
		go func() {
			defer unlock()
			n.applyQueuedModelLocked(parent, id)
		}()
	}
}

// Check disappeared sessions even when they have no transcript to list.
func (n *Node) checkMissingQueuedModels(agents map[string]host.Agent) {
	var missing []string
	if n.state != nil {
		for _, id := range n.state.queuedModelIDs() {
			if agents[id].Agent != "claude" {
				missing = append(missing, id)
			}
		}
	}
	s := n.switches()
	s.mu.Lock()
	for id := range s.queuedModels {
		if agents[id].Agent != "claude" {
			missing = append(missing, id)
		}
	}
	s.mu.Unlock()
	for _, id := range missing {
		n.atRest(id, proto.StatusOffline)
	}
}

func (n *Node) applyQueuedModelLocked(ctx context.Context, id string) error {
	return n.terminalEdits().ApplyQueuedModelLocked(ctx, id)
}

// Bind the live pane and switch-store effects; the modelpool engine owns
// validation, merging, confirmation, retry decisions and audit outcomes.
type terminalEditPort struct {
	updateDeps
	modePort
}

func (n *Node) terminalEdits() modelpool.TerminalEdits {
	return modelpool.NewTerminalEdits(terminalEditPort{updateDeps{n}, modePort{n}}, &n.switches().TerminalPicks, switchMaxAge)
}

func (p terminalEditPort) NoteModes(id, mode, effort string) {
	p.updateDeps.NoteModes(id, mode, effort)
}
func (p terminalEditPort) ReportModeRestart(id, mode, outcome, reason string) {
	p.modePort.ReportModeRestart(id, mode, outcome, reason)
}
func (d updateDeps) RefreshHost(ctx context.Context, h host.Host) error {
	return d.n.refreshHosts(ctx, h)
}
func (d updateDeps) ModelQueuePane(id, pane, agent string) bool {
	return d.n.modelQueuePane(id, pane, agent)
}
func (d updateDeps) AgentsListRefusal(id string) error { return d.n.agentsListRefusal(id) }
func (d updateDeps) AwaitingInput(id string) bool      { return d.n.terminalAwaitingInput(id) }
func (d updateDeps) DialogRefusal(text string) error   { return dialogRefusal(text) }
func (d updateDeps) PaneGone(err error) bool           { return (modesPaneDriver{n: d.n}).PaneGone(err) }
func (d updateDeps) Finished(err error) bool           { return errors.Is(err, errTerminalFinished) }
func (d updateDeps) UnreadBox() error                  { return unreadBoxRefusal() }
func (d updateDeps) TryWrite(id string) (func(), bool) { return d.n.execution().Writes().TryTake(id) }
func (d updateDeps) TryModesInput(id string) (func(), bool) {
	return d.n.switches().modesInput.TryTake(id)
}
func (d updateDeps) InFlight(id string) bool             { return d.n.switches().inFlight(id) }
func (d updateDeps) Restarting(id string) bool           { return d.n.restarting(id) }
func (d updateDeps) Driving(id string) bool              { return d.n.isDriving(id) }
func (d updateDeps) NeedsRestart(id, mode string) bool   { return d.n.needsModeRestart(id, mode) }
func (d updateDeps) NotifySoon()                         { d.n.notifySessionsSoon() }
func (d updateDeps) HookProcess(id string) (int, string) { return d.n.hooks.Process(id) }
func (d updateDeps) ValidateRoute(ctx context.Context, id, want string) error {
	if route, ok := sessionRouteFrom(ctx); ok {
		if pane, err := d.n.paneForRoute(id, route); err != nil || pane != want {
			return routeUnavailable(route)
		}
	}
	return nil
}
func (d updateDeps) Launcher(id string) string {
	st, _ := d.n.state.get(id)
	return st.Launcher
}
func (d updateDeps) CurrentModel(id string) (string, string) {
	n := d.n
	st, _ := n.state.get(id)
	return st.Launcher, cmp.Or(n.shownModel(id, n.transcriptModel(id)), st.Model)
}
func (d updateDeps) ResolveModel(ctx context.Context, launcher, model string) (string, error) {
	return d.n.resolveClaudeModelArg(ctx, launcher, model)
}
func (d updateDeps) LiveProcess(ctx context.Context, id string) (int, string) {
	return d.n.liveClaudeProcess(ctx, id)
}
func (d updateDeps) QueuedModel(id string) *recordwire.QueuedModel       { return d.n.queuedModelOf(id) }
func (d updateDeps) PutQueuedModel(id string, q *recordwire.QueuedModel) { d.n.putQueuedModel(id, q) }
func (d updateDeps) StartRetry(id string, at time.Time, status string) {
	s := d.n.switches()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.modelRetries == nil {
		s.modelRetries = make(map[string]queuedModelRetry)
	}
	s.modelRetries[id] = queuedModelRetry{at: at, status: status}
}
func (d updateDeps) ClearRetry(id string) { d.n.clearQueuedModelRetry(id) }
func (d updateDeps) ApplyModel(ctx context.Context, id, model, effort string, q *recordwire.QueuedModel) (bool, string, error) {
	_, changed, applied, err := d.n.setModelAndModes(ctx, id, model, "", effort, false, q)
	return changed, applied, err
}

func (d updateDeps) Backoff(id string, q *recordwire.QueuedModel) {
	s := d.n.switches()
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.modelRetries[id]
	if r.at != q.At {
		r = queuedModelRetry{at: q.At}
	}
	r.delay = min(max(2*r.delay, time.Second), time.Minute)
	r.retryAt = time.Now().Add(r.delay)
	if s.modelRetries == nil {
		s.modelRetries = make(map[string]queuedModelRetry)
	}
	s.modelRetries[id] = r
}
