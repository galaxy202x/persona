package node

import (
	"context"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// Visible, reversible model recovery for the main and leader/supervisor conversations (#7824).
//
// The runtime's own refusal fallback is recorded by the runtime itself (ModelRefusal). When the runtime does not
// switch, the node's bounded recovery (assistant_recovery.go) restarts it on the next launcher model. That switch used
// to exist only in memory and was invisible to clients; the records here make it a Session field the apps render,
// persist it through session state so a node restart keeps it, and return the conversation to its configured model as
// soon as that model answers an availability probe again. Worker Agent conversations keep their own cheaper-tier
// behavior and carry no marker.

// ModelRecoveryReason classifies the failure that moved a conversation off its configured model; the pure rule is
// assistantrecovery.Reason. This exported root bridge stays for existing callers.
func ModelRecoveryReason(result string) string { return assistantrecovery.Reason(result) }

// recoveryProtected reports the main/leader conversation owner policy; the pure predicate is W122ProtectedState.
func (n *Node) recoveryProtected(id string) bool {
	if n.state == nil {
		return false
	}
	st, ok := n.state.get(id)
	return nodeassistant.W122ProtectedState(ok, st.IsMain, st.FollowsSetting)
}

// modelRecovery returns the live switch marker, hydrated from persisted session state; treat it as immutable.
func (n *Node) modelRecovery(id string) *proto.ModelRecovery {
	return nodeassistant.W122ModelRecoveryRead(w122ModelDeps{n}, id)
}

// putModelRecovery stores the marker in memory and persists the session state so a node restart keeps it.
func (n *Node) putModelRecovery(id string, r *proto.ModelRecovery) {
	n.mu.Lock()
	n.putModelRecoveryLocked(id, r)
	n.mu.Unlock()
	n.persistModelRecovery(id)
}

// putModelRecoveryLocked updates only the in-memory marker. Caller must hold n.mu.
func (n *Node) putModelRecoveryLocked(id string, r *proto.ModelRecovery) {
	n.recoveryMarks = nodeassistant.W122PutMarker(n.recoveryMarks, id, r)
}

// persistModelRecovery copies the marker into session state; W122PersistMarker owns the persist-mu -> n.mu -> state.mu order.
func (n *Node) persistModelRecovery(id string) {
	nodeassistant.W122PersistMarker(w122ModelDeps{n}, id)
}

// recordRecoverySwitch records the switch marker via W122RecordSwitch.
func (n *Node) recordRecoverySwitch(id, launcher, from, probeFrom, to, reason string, resets *time.Time, tried []string, original ...modelExecution) {
	var e modelswitch.Execution
	hasOriginal := len(original) > 0
	if hasOriginal {
		e = original[0].Execution
	}
	nodeassistant.W122RecordSwitch(w122ModelDeps{n}, id, launcher, from, probeFrom, to, reason, resets, tried, e, hasOriginal)
}

// recordRecoveryExhausted records the exhausted marker via W122RecordExhausted.
func (n *Node) recordRecoveryExhausted(id, reason string, resets *time.Time, tried []string) {
	nodeassistant.W122RecordExhausted(w122ModelDeps{n}, id, reason, resets, tried)
}

// clearModelRecovery clears the marker via W122ClearMarker.
func (n *Node) clearModelRecovery(id string) { nodeassistant.W122ClearMarker(w122ModelDeps{n}, id) }

// modelRecoveryLoop runs the probe ticker; switching happens on the next request, never in a probe.
func (n *Node) modelRecoveryLoop(ctx context.Context) {
	nodeassistant.W122RunProbeLoop(ctx, nodeassistant.ModelRecoveryProbeEvery, n.probeModelRecoveries)
}

func (n *Node) probeModelRecoveries(ctx context.Context) {
	nodeassistant.W122ProbeRecoveries(w122ModelDeps{n}, ctx)
}

// returnToConfiguredAt is W122ReturnToConfigured.
func (n *Node) returnToConfiguredAt(ctx context.Context, id string, at time.Time) bool {
	return nodeassistant.W122ReturnToConfigured(w122ModelDeps{n}, ctx, id, at)
}

// applyModelRecoveryReturn projects the recovery onto the send execution in place; ProbeFrom is never copied.
func (n *Node) applyModelRecoveryReturn(ctx context.Context, id, askedModel string, execution modelExecution, holdExpired bool) modelExecution {
	nodeassistant.W122ApplyReturn(w122ModelDeps{n}, ctx, id, askedModel, &execution.Execution, holdExpired)
	return execution
}

// releaseModelRecovery takes n.mu itself; callers holding n.mu must use releaseModelRecoveryLocked.
func (n *Node) releaseModelRecovery(id, configured string) {
	nodeassistant.W122Release(w122ModelDeps{n}, id, configured)
}

// releaseModelRecoveryLocked is the n.mu-held half; persist and notify only after unlocking (see clearAssistantRecovery).
func (n *Node) releaseModelRecoveryLocked(id, configured string) (dropped bool) {
	return nodeassistant.W122ReleaseLocked(w122ModelDeps{n}, id, configured)
}

// launcherModelAnswers is one availability probe of model through launcher's gateway (assistantModelProbe, replaceable
// in tests): a one-token request whose answer says whether the model is served and has quota right now.
func (n *Node) launcherModelAnswers(ctx context.Context, launcher, model string) bool {
	return assistantModelProbe(ctx, n, launcher, model)
}

// assistantModelProbe is the replaceable real probe; only a 2xx (including a refusal answer) proves availability.
var assistantModelProbe = func(ctx context.Context, n *Node, launcher, model string) bool {
	base, key, headers := n.launcherGateway(ctx, launcher)
	if base == "" || key == "" || model == "" {
		return false
	}
	return probeGateway(ctx, base, key, n.resolvedLauncherModel(ctx, launcher, model), headers)
}

// probeGateway delegates to nodeassistant.ProbeGateway (shared bounded client and custom header parsing).
func probeGateway(ctx context.Context, base, key, model, headers string) bool {
	return nodeassistant.ProbeGateway(ctx, base, key, model, headers)
}

// launcherGateway resolves base/key/headers with --settings env, user settings then process env; the key is never logged.
func (n *Node) launcherGateway(ctx context.Context, launcher string) (base, key, headers string) {
	p, err := n.launcherProbe(ctx, launcher)
	if err != nil {
		return "", "", ""
	}
	flag := map[string]string{}
	if arg := settingsArg(p.Args); arg != "" {
		if s, err := readLauncherSettings(arg, n.home, n.home); err == nil {
			flag = settingsEnv(s)
		}
	}
	dir := nodeassistant.LauncherGatewayConfigDir(p.Env, n.home)
	user := map[string]string{}
	if s, err := readLauncherSettings(filepath.Join(dir, "settings.json"), n.home, n.home); err == nil {
		user = settingsEnv(s)
	}
	return nodeassistant.W122GatewayEnv(p.Env, flag, user)
}

// settingsEnv delegates to assistantrecovery.SettingsEnv for root callers and tests.
func settingsEnv(s map[string]any) map[string]string { return assistantrecovery.SettingsEnv(s) }

// resolvedLauncherModel resolves an alias to its concrete gateway identity via W122ResolvedModel.
func (n *Node) resolvedLauncherModel(ctx context.Context, launcher, model string) string {
	list, err := assistantRecoveryModels(ctx, n, launcher)
	if err != nil {
		return model
	}
	return nodeassistant.W122ResolvedModel(list, model)
}

// decorateModelRecovery projects the marker onto Session.model_fallback via W122Decorate; runtime fallback wins.
func (n *Node) decorateModelRecovery(s *proto.Session) {
	nodeassistant.W122Decorate(w122ModelDeps{n}, s)
}

// w122ModelDeps adapts Node recovery-mark state to the assistant package ports.
type w122ModelDeps struct{ n *Node }

func (d w122ModelDeps) W122Lock()   { d.n.mu.Lock() }
func (d w122ModelDeps) W122Unlock() { d.n.mu.Unlock() }

func (d w122ModelDeps) W122Protected(id string) bool { return d.n.recoveryProtected(id) }
func (d w122ModelDeps) W122ModelRecovery(id string) *proto.ModelRecovery {
	return d.n.modelRecovery(id)
}
func (d w122ModelDeps) W122RecoveryFrom(id string) (modelswitch.Execution, bool) {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	if cur := d.n.recoveryReg().Lookup(id); cur != nil {
		return cur.from.Execution, true
	}
	return modelswitch.Execution{}, false
}
func (d w122ModelDeps) W122Put(id string, r *proto.ModelRecovery) { d.n.putModelRecovery(id, r) }
func (d w122ModelDeps) W122PutLocked(id string, r *proto.ModelRecovery) {
	d.n.putModelRecoveryLocked(id, r)
}
func (d w122ModelDeps) W122Persist(id string) { d.n.persistModelRecovery(id) }
func (d w122ModelDeps) W122PersistLock()      { d.n.assistantState.recoveryPersistMu.Lock() }
func (d w122ModelDeps) W122PersistUnlock() {
	d.n.assistantState.recoveryPersistMu.Unlock()
}
func (d w122ModelDeps) W122MarkSnapshot(id string) *proto.ModelRecovery {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	return d.n.recoveryMarks[id]
}
func (d w122ModelDeps) W122PersistState(id string, r *proto.ModelRecovery) {
	d.n.state.update(id, func(v *sessionState) bool {
		v.ModelRecovery = r
		return true
	})
}
func (d w122ModelDeps) W122Notify() { d.n.notifySessions() }
func (d w122ModelDeps) W122RecoveryMark(id string) *proto.ModelRecovery {
	return d.n.recoveryMarks[id]
}
func (d w122ModelDeps) W122RecoveryMarksAll() map[string]*proto.ModelRecovery {
	return d.n.recoveryMarks
}
func (d w122ModelDeps) W122Unavailable() map[string]time.Time { return d.n.unavailable }
func (d w122ModelDeps) W122DeleteFallback(id string)          { delete(d.n.fallbacks, id) }
func (d w122ModelDeps) W122Release(id, configured string)     { d.n.releaseModelRecovery(id, configured) }
func (d w122ModelDeps) W122Probe(ctx context.Context, launcher, model string) bool {
	return d.n.launcherModelAnswers(ctx, launcher, model)
}
func (d w122ModelDeps) W122StateRecovery(id string) *proto.ModelRecovery {
	st, _ := d.n.state.get(id)
	return st.ModelRecovery
}

func (d w122ModelDeps) W122Session(id string) nodeassistant.W122ModelSession {
	st, ok := d.n.state.get(id)
	return nodeassistant.W122NewModelSession(ok, st.Launcher, st.ModelFromRecovery, st.ModelRecovery)
}

func (d w122ModelDeps) W122ProbeSnapshot() map[string]nodeassistant.W122ModelSession {
	return d.n.state.modelSessions()
}

func (d w122ModelDeps) W122ProbeSession(id string, live *proto.ModelRecovery, fromLive bool) (string, *proto.ModelRecovery) {
	st, _ := d.n.state.get(id)
	r := live
	if r == nil && !fromLive {
		r = st.ModelRecovery
	}
	return st.Launcher, r
}
