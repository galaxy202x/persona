package meetingbook

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/kb"
	"pgregory.net/rapid"
)

// Recording is present only while the module is on and something supplies it, through any order of installs and
// uninstalls; the writer is chosen once and never changes with them.
func TestRapidRecordingSupplied(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		on, compiled := rapid.Bool().Draw(rt, "on"), rapid.Bool().Draw(rt, "compiled")
		r, err := NewConfiguredRecordingRuntime(context.Background(), on, compiled, nil, nil)
		if err != nil {
			rt.Fatal(err)
		}
		writer := r.Selected()
		for i, packaged := range append([]bool{false}, rapid.SliceOfN(rapid.Bool(), 1, 6).Draw(rt, "packaged")...) {
			if i > 0 {
				r.SetPackaged(packaged)
			}
			want := on && (compiled || packaged)
			if r.Enabled() != want || recordingSupplied(on, compiled, packaged) != want || r.RoutesControlled() != want || (r.Capture() != nil) != want {
				rt.Fatalf("on=%v compiled=%v packaged=%v: enabled=%v routes=%v", on, compiled, packaged, r.Enabled(), r.RoutesControlled())
			}
			if r.Ready() || r.Selected() != writer {
				rt.Fatalf("a package alone made recording ready or changed the writer: %q then %q", writer, r.Selected())
			}
		}
	})
}

// The assistant builds the room ports before the package is known, so they ask each time.
func TestRoomMaterialFollowsThePackage(t *testing.T) {
	r, err := NewConfiguredRecordingRuntime(context.Background(), true, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &c5c2Backend{ports: (&Ports{knowledge: c5eKnowledge{engine: &kb.Engine{}}}).WithRoomHost(nil, nil, func() *RecordingRuntime { return r })}
	for _, packaged := range []bool{false, true, false} {
		r.SetPackaged(packaged)
		if _, _, err := b.roomMaterial(t.Context()); (err == nil) != packaged {
			t.Fatalf("packaged=%v: the room's material: %v", packaged, err)
		}
	}
}
