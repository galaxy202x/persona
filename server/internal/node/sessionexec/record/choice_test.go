package record

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQueueSwitchClearsModelAndCancellationKeepsIt(t *testing.T) {
	switchPick := &proto.PendingSwitch{Launcher: "work"}
	queued := &recordwire.QueuedModel{Model: "opus"}

	sw, model, changed := QueueLauncherSwitch(nil, queued, switchPick)
	if !changed || sw == nil || sw.Launcher != "work" || model != nil {
		t.Fatalf("new switch = %v model=%v changed=%v", sw, model, changed)
	}

	// The stored switch is a copy the caller cannot mutate through its pointer.
	switchPick.Launcher = "other"
	if sw.Launcher != "work" {
		t.Fatalf("switch was not copied: %+v", sw)
	}

	// Cancelling the switch leaves the model queue untouched.
	sw, model, changed = QueueLauncherSwitch(switchPick, queued, nil)
	if !changed || sw != nil || model != queued {
		t.Fatalf("cancel switch = %v model=%v changed=%v", sw, model, changed)
	}

	// Empty switch to empty switch is no change.
	_, _, changed = QueueLauncherSwitch(nil, nil, nil)
	if changed {
		t.Fatal("empty-to-empty switch changed")
	}
}

func TestQueueModelMutex(t *testing.T) {
	waiting := &proto.PendingSwitch{Launcher: "work"}
	queued := &recordwire.QueuedModel{}

	// An accepted model pick replaces the waiting switch.
	sw, model, changed := QueueModel(waiting, nil, queued)
	if !changed || sw != nil || model != queued {
		t.Fatalf("accepted model = %v model=%v changed=%v", sw, model, changed)
	}

	// The same instance is the no-change case.
	_, _, changed = QueueModel(nil, queued, queued)
	if changed {
		t.Fatal("same model instance changed")
	}

	// A failed model keeps the waiting switch.
	failed := queued.Failed("unknown model")
	sw, model, changed = QueueModel(waiting, nil, failed)
	if !changed || sw != waiting || model != failed {
		t.Fatalf("failed model = %v model=%v changed=%v", sw, model, changed)
	}

	// Cancelling the model leaves the switch.
	sw, model, changed = QueueModel(waiting, queued, nil)
	if !changed || sw != waiting || model != nil {
		t.Fatalf("cancel model = %v model=%v changed=%v", sw, model, changed)
	}
}

func TestConfirmModelEffortSyncsAppEffortOnlyWhenSet(t *testing.T) {
	model, app, changed := ConfirmModelEffort("high", "", "low")
	if !changed || model != "low" || app != "" {
		t.Fatalf("terminal effort without app effort = %q %q changed=%v", model, app, changed)
	}

	model, app, changed = ConfirmModelEffort("high", "high", "xhigh")
	if !changed || model != "xhigh" || app != "xhigh" {
		t.Fatalf("terminal effort with app effort = %q %q changed=%v", model, app, changed)
	}

	if _, _, changed = ConfirmModelEffort("high", "high", "high"); changed {
		t.Fatal("same effort changed")
	}
}

func TestClaimTerminalModel(t *testing.T) {
	model, fingerprint, changed := ClaimTerminalModel("old", "fp", "new")
	if !changed || model != "new" || fingerprint != "" {
		t.Fatalf("claim = %q %q changed=%v", model, fingerprint, changed)
	}

	// An empty fingerprint with the same model is a change to clear it.
	_, fingerprint, changed = ClaimTerminalModel("m", "fp", "m")
	if !changed || fingerprint != "" {
		t.Fatalf("fingerprint clear = %q changed=%v", fingerprint, changed)
	}

	_, _, changed = ClaimTerminalModel("m", "", "m")
	if changed {
		t.Fatal("same model without fingerprint changed")
	}
}
