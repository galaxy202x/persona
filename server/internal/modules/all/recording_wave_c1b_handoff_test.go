//go:build !persona_without_recording && !persona_core_only

package all

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestRecordingC7StandaloneHandoffAndMetadataOnly pins the Wave C7 state (Tracking #36339):
// the recording standard extension is enabled by default with controlled official marketplace
// handoff enabled, while the legacy internal/modules/recording and internal/recordinghost
// packages are retired and recordingMetadata preserves the module.recording feature flag.
func TestRecordingC5eHandoffSealedAndLegacyRollbackLinked(t *testing.T) {
	set := moduleswitch.Set{} // zero set: every linked module on

	var desc builtinext.StandardExtension
	found := false
	for _, candidate := range builtinext.StandardExtensions(set) {
		if candidate.Subcommand == "recording" {
			desc = candidate
			found = true
			break
		}
	}
	if !found {
		t.Fatal("recording standard extension is not registered in the full build")
	}
	if !desc.EnabledByDefault {
		t.Error("recording standard extension must be EnabledByDefault=true")
	}
	if desc.DisableBuiltinHandoff {
		t.Error("recording must enable explicit built-in handoff in Wave C6/C7")
	}
	if !desc.AutoHandoff {
		t.Error("recording must opt into controlled AutoHandoff in Wave C6/C7")
	}

	if !meetingbook.RecordingCompiled() {
		t.Fatal("meetingbook.RecordingCompiled is false in the full build")
	}
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if !slices.Contains(ids, "recording") {
		t.Fatalf("recording metadata missing from the linked built-in modules: %v", ids)
	}
}
