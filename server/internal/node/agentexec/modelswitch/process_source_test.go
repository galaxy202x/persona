package modelswitch_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProcessSourceKeepsOnlyBehaviorFields(t *testing.T) {
	got := modelswitch.ProcessSource(modelhttp.Source{Role: "routine", Routine: "routine-1", Todo: "todo-1", Session: "chat-1", Purpose: "supervise"})
	if want := (modelhttp.Source{Role: "routine", Routine: "routine-1"}); got != want {
		t.Fatalf("ProcessSource = %+v, want %+v", got, want)
	}
	if got := modelswitch.ProcessSource(modelhttp.Source{}); got != (modelhttp.Source{}) {
		t.Fatalf("zero source = %+v, want zero", got)
	}
}

// A same-model, same-effort send whose attribution-only source fields differ must keep the process and turn keys, so
// the live switch is not skipped for a procKey mismatch and the process is not restarted.
func TestSourceAttributionDoesNotChangeProcessIdentity(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "")
	base := modelswitch.Execution{Model: "model-a", Effort: "high", UseEffort: true, Fingerprint: "choice", ProcFingerprint: "provider"}
	base.Source = modelhttp.Source{Role: "task_agent", Todo: "todo-1", Session: "chat-1"}
	for _, turn := range []bool{true, false} {
		want := fingerprintOf(base, turn, proto.ManagedLauncher{}, false)
		same := []modelhttp.Source{
			{Role: "task_agent", Todo: "todo-2", Session: "chat-2"},
			{Role: "task_agent"},
			{Role: "task_agent", Purpose: "supervise"},
		}
		for _, source := range same {
			next := base
			next.Source = source
			if fingerprintOf(next, turn, proto.ManagedLauncher{}, false) != want {
				t.Fatalf("turn=%v: attribution-only change %+v altered the key", turn, source)
			}
		}
		for _, source := range []modelhttp.Source{{Role: "main"}, {Role: "task_agent", Routine: "routine-1"}} {
			next := base
			next.Source = source
			if fingerprintOf(next, turn, proto.ManagedLauncher{}, false) == want {
				t.Fatalf("turn=%v: behavior change %+v kept the key", turn, source)
			}
		}
	}
}

func TestRealModelOrEffortChangeStillChangesTurnKeyOnly(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "")
	base := modelswitch.Execution{Model: "model-a", Effort: "high", UseEffort: true, Fingerprint: "choice", ProcFingerprint: "provider", Source: modelhttp.Source{Role: "main"}}
	processKey, turnKey := fingerprintOf(base, false, proto.ManagedLauncher{}, false), fingerprintOf(base, true, proto.ManagedLauncher{}, false)
	for name, next := range map[string]modelswitch.Execution{
		"model":  {Model: "model-b", Effort: "high", UseEffort: true, Fingerprint: "choice", ProcFingerprint: "provider", Source: base.Source},
		"effort": {Model: "model-a", Effort: "low", UseEffort: true, Fingerprint: "choice", ProcFingerprint: "provider", Source: base.Source},
		"empty":  {Source: base.Source, ProcFingerprint: "provider"},
	} {
		if fingerprintOf(next, true, proto.ManagedLauncher{}, false) == turnKey {
			t.Fatalf("%s change kept the turn key", name)
		}
		if fingerprintOf(next, false, proto.ManagedLauncher{}, false) != processKey {
			t.Fatalf("%s change altered the process key, so a live switch could never apply it", name)
		}
	}
}
