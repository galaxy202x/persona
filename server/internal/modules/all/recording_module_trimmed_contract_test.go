//go:build persona_without_recording || persona_core_only

package all

// Wave C1a compile-time contract for the trimmed builds. The recording module's composition-root registration
// (recording.go) is excluded by either tag, so the recordinghost port has no provider and Builtin() omits the module.
// These assertions run ONLY under -tags persona_without_recording or -tags persona_core_only; the matching full-build
// behavior is locked by the untagged and !persona_* suites. They pin that a build without the program has
// recording only from the official package.

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
)

// The recording module id must not be in the linked built-in list in either trimmed build.
func TestWaveC1aRecordingAbsentFromBuiltinUnderTrimTags(t *testing.T) {
	ids := make([]string, 0, len(Builtin()))
	for _, m := range Builtin() {
		ids = append(ids, m.Info().ID)
	}
	if slices.Contains(ids, "recording") {
		t.Fatalf("recording module linked under a trimmed build: %v", ids)
	}
}

// Left out of the build, the module off reads no writer selection. The module on reads it, and recording is there only
// while the official package is: a build without the program no longer means recording is off.
func TestRecordingC5dTrimmed(t *testing.T) {
	store := &trimmedSelectionStore{}
	configured := func(on bool) *meetingbook.RecordingRuntime {
		t.Helper()
		runtime, err := meetingbook.NewConfiguredRecordingRuntime(context.Background(), on, meetingbook.RecordingCompiled(), store, nil)
		if err != nil {
			t.Fatal(err)
		}
		return runtime
	}
	off := configured(false)
	off.SetPackaged(true)
	if off.Enabled() || off.Ready() || store.calls != 0 {
		t.Fatalf("the module is off: enabled=%v ready=%v reads=%d", off.Enabled(), off.Ready(), store.calls)
	}
	on := configured(true)
	if on.Enabled() || on.RoutesControlled() || on.Capture() != nil {
		t.Fatalf("no package: enabled=%v routes controlled=%v capture=%v", on.Enabled(), on.RoutesControlled(), on.Capture())
	}
	on.SetPackaged(true)
	if !on.Enabled() || !on.RoutesControlled() || on.Ready() || on.Selected() != meetingbook.WriterCandidate {
		t.Fatalf("the package is installed: enabled=%v routes controlled=%v ready=%v writer=%q", on.Enabled(), on.RoutesControlled(), on.Ready(), on.Selected())
	}
	on.SetPackaged(false)
	if on.Enabled() {
		t.Fatal("recording outlived its package")
	}
}

type trimmedSelectionStore struct{ calls int }

func (s *trimmedSelectionStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	s.calls++
	*(out.(*meetingbook.WriterSetting)) = meetingbook.WriterSetting{Mode: meetingbook.WriterCandidate}
	return true, nil
}

func TestWaveC1aRecordingHostSeamAbsentUnderTrimTags(t *testing.T) {
	if meetingbook.RecordingCompiled() {
		t.Fatal("meetingbook.RecordingCompiled is true in a trimmed build")
	}
}
