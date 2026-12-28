package record

import (
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// QueueLauncherSwitch applies a launcher switch pick (nil cancels it) and clears the model
// queue the new pick replaces. It returns the switch and queued model to store and
// whether the row changed. The pick is copied so the caller keeps its own value.
func QueueLauncherSwitch(currentSwitch *proto.PendingSwitch, currentModel *recordwire.QueuedModel, pick *proto.PendingSwitch) (newSwitch *proto.PendingSwitch, newModel *recordwire.QueuedModel, changed bool) {
	if currentSwitch == nil && pick == nil {
		return currentSwitch, currentModel, false
	}
	if pick != nil {
		copy := *pick
		pick = &copy
		currentModel = nil
	}
	return pick, currentModel, true
}

// QueueModel applies a model queue pick (nil cancels it). An accepted pick without
// an error replaces a waiting launcher switch; a failed pick leaves it. Pointer
// identity is the no-change rule for the same queued instance.
func QueueModel(currentSwitch *proto.PendingSwitch, currentModel *recordwire.QueuedModel, pick *recordwire.QueuedModel) (newSwitch *proto.PendingSwitch, newModel *recordwire.QueuedModel, changed bool) {
	if currentModel == pick {
		return currentSwitch, currentModel, false
	}
	currentModel = pick
	if pick != nil && pick.Error == "" {
		currentSwitch = nil
	}
	return currentSwitch, currentModel, true
}

// ConfirmModelEffort writes a terminal-confirmed effort. AppEffort follows only when
// it already held an effort; a session without app effort keeps it empty.
func ConfirmModelEffort(modelEffort, appEffort, effort string) (newModelEffort, newAppEffort string, changed bool) {
	if modelEffort == effort && (appEffort == "" || appEffort == effort) {
		return modelEffort, appEffort, false
	}
	modelEffort = effort
	if appEffort != "" {
		appEffort = effort
	}
	return modelEffort, appEffort, true
}

// ClaimTerminalModel stores a running terminal's confirmed model and clears its
// fingerprint; changed is false when both already match.
func ClaimTerminalModel(currentModel, fingerprint, model string) (newModel, newFingerprint string, changed bool) {
	changed = currentModel != model || fingerprint != ""
	return model, "", changed
}
